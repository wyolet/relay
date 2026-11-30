//go:build integration

// apply_test.go covers the declarative surface end to end: the plan actions
// POST /api/apply reports, the prune guard rails, the all-or-nothing
// authorization step and the partial-write report, the boot seed running the
// same loader, and the export → apply round trip.

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wyolet/relay/app/apply"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/seed"
	storagemod "github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
)

// bundle is the fixture manifest: one team, its project, and rows owned by
// each — enough to exercise ordering, ownership, and cross-refs.
const bundle = `apiVersion: relay.wyolet.dev/v1alpha3
kind: Team
metadata:
  name: platform
  displayName: Platform
  owner: {kind: user}
  labels: {managed: gitops}
spec:
  enabled: true
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Project
metadata:
  name: ml-search
  displayName: ML Search
  labels: {managed: gitops}
spec:
  team: platform
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Policy
metadata:
  name: ml-search-default
  owner: {kind: project, name: ml-search}
  labels: {managed: gitops}
spec: {}
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: ServiceAccount
metadata:
  name: search-indexer
  labels: {managed: gitops}
spec:
  project: ml-search
`

// globalBinding is a RoleBinding at the global scope. Its owner mirrors the
// scope, so the row is system-owned while still being tenant-authored — the
// case export and prune must not mistake for a catalog row.
const globalBinding = `---
apiVersion: relay.wyolet.dev/v1alpha3
kind: RoleBinding
metadata:
  name: global-admins
  labels: {managed: gitops}
spec:
  role: admin
  scope: {kind: system}
  subjects:
    - {kind: group, name: platform-eng}
`

type applyResp struct {
	Plan []struct {
		Kind          string   `json:"kind"`
		Name          string   `json:"name"`
		Action        string   `json:"action"`
		ChangedFields []string `json:"changedFields"`
		Detached      *struct {
			Field    string   `json:"field"`
			Policies []string `json:"policies"`
		} `json:"detached"`
	} `json:"plan"`
	Applied bool `json:"applied"`
	Counts  struct {
		Create, Update, Unchanged, SkipDirty, Delete int
	} `json:"counts"`
}

// applyBundle POSTs a YAML bundle and decodes the plan.
func (s *stack) applyBundle(yaml, query string) (int, applyResp, []byte) {
	s.t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.control.URL+"/api/apply?"+query, bytes.NewReader([]byte(yaml)))
	if err != nil {
		s.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.adminToken)
	req.Header.Set("Content-Type", "application/yaml")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("apply: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out applyResp
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, raw
}

func (r applyResp) action(kind, name string) string {
	for _, e := range r.Plan {
		if e.Kind == kind && e.Name == name {
			return e.Action
		}
	}
	return ""
}

func (r applyResp) changed(kind, name string) []string {
	for _, e := range r.Plan {
		if e.Kind == kind && e.Name == name {
			return e.ChangedFields
		}
	}
	return nil
}

func TestIntegration_ApplyPlanActions(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()

	// dryRun plans creates and writes nothing.
	code, plan, raw := st.applyBundle(bundle, "dryRun=true")
	if code != http.StatusOK {
		t.Fatalf("dry run: %d %s", code, raw)
	}
	if plan.Applied || plan.Counts.Create != 4 {
		t.Fatalf("dry run plan = %+v", plan.Counts)
	}
	teams, err := st.stores.Team.List(ctx)
	if err != nil || len(teams) != 0 {
		t.Fatalf("dry run wrote rows: %v %d", err, len(teams))
	}

	// The same bundle applied for real.
	code, plan, raw = st.applyBundle(bundle, "")
	if code != http.StatusOK || !plan.Applied {
		t.Fatalf("apply: %d %s", code, raw)
	}
	if plan.Counts.Create != 4 {
		t.Fatalf("apply counts = %+v", plan.Counts)
	}
	teams, err = st.stores.Team.List(ctx)
	if err != nil || len(teams) != 1 {
		t.Fatalf("list teams: %v %d", err, len(teams))
	}

	// Re-applying an unchanged bundle is a no-op for every row.
	_, plan, _ = st.applyBundle(bundle, "")
	if plan.Counts.Unchanged != 4 {
		t.Fatalf("re-apply counts = %+v (plan %+v)", plan.Counts, plan.Plan)
	}

	// An edited field is reported by path.
	edited := strings.Replace(bundle, "displayName: Platform", "displayName: Platform Engineering", 1)
	_, plan, _ = st.applyBundle(edited, "")
	if got := plan.action("Team", "platform"); got != "update" {
		t.Fatalf("edited team action = %q", got)
	}
	if got := plan.changed("Team", "platform"); len(got) != 1 || got[0] != "metadata.displayName" {
		t.Fatalf("changedFields = %v", got)
	}

	// An operator edit through the API marks the row dirty; apply reports
	// the drift and leaves it alone.
	teams, _ = st.stores.Team.List(ctx)
	teams[0].Meta.Dirty = true
	teams[0].Meta.DisplayName = "Operator Edited"
	if err := st.stores.Team.Upsert(ctx, teams[0]); err != nil {
		t.Fatalf("mark dirty: %v", err)
	}
	_, plan, _ = st.applyBundle(bundle, "")
	if got := plan.action("Team", "platform"); got != "skip-dirty" {
		t.Fatalf("dirty team action = %q", got)
	}
	after, _ := st.stores.Team.Get(ctx, teams[0].Meta.ID)
	if after.Meta.DisplayName != "Operator Edited" {
		t.Fatalf("dirty row was clobbered: %q", after.Meta.DisplayName)
	}

	// force takes the row back and clears the flag.
	_, plan, _ = st.applyBundle(bundle, "force=true")
	if got := plan.action("Team", "platform"); got != "update" {
		t.Fatalf("forced team action = %q", got)
	}
	after, _ = st.stores.Team.Get(ctx, teams[0].Meta.ID)
	if after.Meta.DisplayName != "Platform" || after.Meta.Dirty {
		t.Fatalf("force left %q dirty=%v", after.Meta.DisplayName, after.Meta.Dirty)
	}
}

func TestIntegration_ApplyPrune(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()

	seedBuiltinRoles(t, st)
	if code, _, raw := st.applyBundle(bundle+globalBinding, ""); code != http.StatusOK {
		t.Fatalf("seed bundle: %d %s", code, raw)
	}

	// A system-owned catalog row carrying the same label: prune must not
	// touch it however well it matches.
	prov := &provider.Provider{Meta: meta.Metadata{
		ID: ids.New(), Name: "acme", DisplayName: "Acme",
		Owner: meta.Owner{Kind: meta.OwnerSystem}, Labels: map[string]string{"managed": "gitops"},
	}}
	if err := st.stores.Provider.Upsert(ctx, prov); err != nil {
		t.Fatalf("seed provider: %v", err)
	}

	// Prune with no selector is refused outright.
	code, _, raw := st.applyBundle(bundle, "prune=true")
	if code != http.StatusBadRequest {
		t.Fatalf("prune without selector: %d %s", code, raw)
	}

	// Drop the service account from the bundle; prune should remove it and
	// nothing else.
	parts := strings.Split(bundle, "---\n")
	trimmed := strings.Join(parts[:len(parts)-1], "---\n")
	code, plan, raw := st.applyBundle(trimmed, "prune=true&selector=managed=gitops")
	if code != http.StatusOK {
		t.Fatalf("prune: %d %s", code, raw)
	}
	// Both the omitted service account and the omitted global binding go;
	// the binding's system owner mirrors its scope and must not shield it.
	if plan.Counts.Delete != 2 ||
		plan.action("ServiceAccount", "search-indexer") != "delete" ||
		plan.action("RoleBinding", "global-admins") != "delete" {
		t.Fatalf("prune plan = %+v (%+v)", plan.Counts, plan.Plan)
	}
	if bindings, err := st.stores.RoleBinding.List(ctx); err != nil || len(bindings) != 0 {
		t.Fatalf("global binding survived prune: %v %d", err, len(bindings))
	}
	sas, err := st.stores.ServiceAccount.List(ctx)
	if err != nil || len(sas) != 0 {
		t.Fatalf("service account survived prune: %v %d", err, len(sas))
	}
	if got, err := st.stores.Provider.Get(ctx, prov.Meta.ID); err != nil || got == nil {
		t.Fatalf("prune deleted a system-owned row: %v", err)
	}
	if teams, _ := st.stores.Team.List(ctx); len(teams) != 1 {
		t.Fatalf("prune deleted a declared row")
	}
}

// Pruning a rate limit a policy the apply keeps still links is refused, as
// the control API's delete is, and nothing is written. Once the same bundle
// drops that link the prune goes through: the plan names the policy that
// loses the pool, and the pool's id stays so the policy narrows.
func TestIntegration_ApplyPruneRefusesLinkedRateLimitsAndReportsLinkedPools(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()
	seedBuiltinRoles(t, st)
	if code, _, raw := st.applyBundle(bundle, ""); code != http.StatusOK {
		t.Fatalf("seed bundle: %d %s", code, raw)
	}
	projects, err := st.stores.Project.List(ctx)
	if err != nil || len(projects) != 1 {
		t.Fatalf("list projects: %v (%d)", err, len(projects))
	}
	owned := meta.Owner{Kind: meta.OwnerProject, ID: projects[0].Meta.ID}
	managed := map[string]string{"managed": "gitops"}

	h := &host.Host{Meta: meta.Metadata{ID: ids.New(), Name: "acme-api", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: host.Spec{BaseURL: "https://acme.example.com"}}
	mustUpsert(t, st.stores.Host.Upsert(ctx, h), "host")
	pruneEnv := uniqueEnvName("HK_")
	if err := os.Setenv(pruneEnv, "sk-prune"); err != nil {
		t.Fatalf("setenv: %v", err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(pruneEnv) })
	hk := &hostkey.HostKey{
		Meta: meta.Metadata{ID: ids.New(), Name: "acme-key", Owner: owned},
		Spec: hostkey.Spec{HostID: h.Meta.ID, AccountID: providerAccount(t, st.stores, "acme-org", owned, h.Meta.ID), ValueFrom: hostkey.ValueFrom{Kind: hostkey.ValueKindEnv, Env: pruneEnv}},
	}
	mustUpsert(t, st.stores.HostKey.Upsert(ctx, hk), "host key")
	pl := &pool.Pool{Meta: meta.Metadata{ID: ids.New(), Name: "acme-pool", Owner: owned, Labels: managed}, Spec: pool.Spec{HostID: h.Meta.ID, CredentialIDs: []string{hk.Meta.ID}}}
	mustUpsert(t, st.stores.Pool.Upsert(ctx, pl), "pool")
	rl := &ratelimit.RateLimit{
		Meta: meta.Metadata{ID: ids.New(), Name: "burst", Owner: owned, Labels: managed},
		Spec: ratelimit.Spec{Rules: []ratelimit.Rule{{Meter: ratelimit.MeterRequests, Amount: 10, Window: ratelimit.Window(time.Minute), Strategy: "token-bucket"}}},
	}
	mustUpsert(t, st.stores.RateLimit.Upsert(ctx, rl), "rate limit")
	// Outside the selector, so prune leaves the policy and only its
	// references to the pruned rows have to go.
	side := &policy.Policy{
		Meta: meta.Metadata{ID: ids.New(), Name: "side-policy", Owner: owned},
		Spec: policy.Spec{
			PoolIDs:    []string{pl.Meta.ID},
			RateLimits: []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}},
		},
	}
	mustUpsert(t, st.stores.Policy.Upsert(ctx, side), "policy")

	code, _, raw := st.applyBundle(bundle, "prune=true&selector=managed=gitops")
	if code != http.StatusConflict || !strings.Contains(string(raw), `"resource_in_use"`) ||
		!strings.Contains(string(raw), "Policy/side-policy") || !strings.Contains(string(raw), "spec.rateLimits") {
		t.Fatalf("prune of a linked rate limit: %d %s, want 409 resource_in_use naming side-policy and spec.rateLimits", code, raw)
	}
	if got, err := st.stores.RateLimit.Get(ctx, rl.Meta.ID); err != nil || got == nil {
		t.Fatalf("rate limit after the refused prune = %v (err %v), want it kept", got, err)
	}
	if got, err := st.stores.Pool.Get(ctx, pl.Meta.ID); err != nil || got == nil {
		t.Fatalf("pool after the refused prune = %v (err %v), want it kept", got, err)
	}

	dropsLimit := bundle + `---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Policy
metadata:
  name: side-policy
  owner: {kind: project, name: ml-search}
spec:
  pools: [acme-pool]
`
	code, plan, raw := st.applyBundle(dropsLimit, "prune=true&selector=managed=gitops")
	if code != http.StatusOK {
		t.Fatalf("prune with the link dropped: %d %s", code, raw)
	}
	if plan.action("Pool", "acme-pool") != "delete" || plan.action("RateLimit", "burst") != "delete" {
		t.Fatalf("prune plan = %+v", plan.Plan)
	}
	for _, e := range plan.Plan {
		switch {
		case e.Kind == "Pool" && (e.Detached == nil || len(e.Detached.Policies) != 1 || e.Detached.Policies[0] != "side-policy"):
			t.Fatalf("pool %s detached = %+v, want side-policy named", e.Name, e.Detached)
		case e.Kind == "RateLimit" && e.Detached != nil:
			t.Fatalf("rate limit %s detached = %+v, want nothing: the bundle dropped the link", e.Name, e.Detached)
		}
	}
	got, err := st.stores.Policy.Get(ctx, side.Meta.ID)
	if err != nil || got == nil {
		t.Fatalf("read policy: %v", err)
	}
	if !slices.Equal(got.Spec.PoolIDs, []string{pl.Meta.ID}) || len(got.Spec.RateLimits) != 0 {
		t.Fatalf("policy after prune: poolIds=%v rateLimits=%v, want the pool id kept and the limit gone", got.Spec.PoolIDs, got.Spec.RateLimits)
	}

	// The pool link the prune took is audited as an update of the policy, as the control API's delete audits it; the rate limit's link went with the bundle's own edit.
	deadline := time.Now().Add(15 * time.Second)
	for {
		seen := map[string]bool{}
		for _, ev := range st.auditList("?action=policies.update&limit=100").Events {
			if ev.Resource.ID == side.Meta.ID && ev.Change != nil && len(ev.Change.Fields) == 1 {
				seen[ev.Change.Fields[0]] = true
			}
		}
		if seen["spec.rateLimits[].rateLimitId"] {
			t.Fatalf("policies.update rows for side-policy = %v: the prune took the rate limit's link", seen)
		}
		if seen["spec.poolIds"] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("policies.update rows for side-policy = %v, want spec.poolIds", seen)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// denyAll refuses one kind, standing in for an RBAC decision.
type denyAll struct{ kind string }

func (d denyAll) Authorize(_ context.Context, _ string, res authz.Resource) error {
	if res.Kind == d.kind {
		return authz.ErrForbidden
	}
	return nil
}

func TestIntegration_ApplyAuthorizationIsAllOrNothing(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()
	docs := parseBundle(t, bundle)

	plan, err := apply.Plan(ctx, docs, apply.Options{Stores: applyStores(st)})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	// The denied kind sorts last in the plan; nothing before it may land.
	applied, err := apply.Execute(ctx, plan, denyAll{kind: "service-account"})
	var ae *apply.AuthzError
	if !errors.As(err, &ae) {
		t.Fatalf("Execute err = %v, want an AuthzError", err)
	}
	if len(applied) != 0 {
		t.Fatalf("a denied apply wrote %d rows", len(applied))
	}
	if teams, _ := st.stores.Team.List(ctx); len(teams) != 0 {
		t.Fatalf("a denied apply wrote %d teams", len(teams))
	}
}

func TestIntegration_ApplyPartialStoreFailureReportsWhatLanded(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()
	docs := parseBundle(t, bundle)

	// A store bundle whose project store is backed by a closed pool: the
	// team write lands, the project write fails, and the error names both.
	second, err := pgxpool.New(ctx, st.dsn)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	stores := applyStores(st)
	stores.Project = apply.NewStores(second, nil).Project

	plan, err := apply.Plan(ctx, docs, apply.Options{Stores: stores})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	// Execute re-reads every row before writing any (the Plan→Execute
	// conflict check), so a store that has gone away aborts the run before
	// it touches Postgres rather than part-way through it.
	second.Close()
	applied, err := apply.Execute(ctx, plan, nil)
	if err == nil {
		t.Fatal("Execute succeeded against a closed store")
	}
	if !strings.Contains(err.Error(), "list projects") {
		t.Fatalf("Execute err = %v, want the pre-write re-read to fail", err)
	}
	if len(applied) != 0 {
		t.Fatalf("applied = %+v, want nothing written before the re-read failed", applied)
	}
	if teams, _ := st.stores.Team.List(ctx); len(teams) != 0 {
		t.Fatalf("a row landed despite the aborted run")
	}
}

// The boot seed and an apply of the same directory must converge on the
// same rows — they are one loader.
func TestIntegration_SeedMatchesApply(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()
	pool := testPool(t, st.dsn)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bundle.yaml"), []byte(bundle), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	if _, err := seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seeded := goldenRows(t, st)

	store, err := storagemod.Open(ctx, st.dsn)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer store.Close()
	truncateAll(t, store)

	docs, err := manifest.LoadDir(dir)
	if err != nil {
		t.Fatalf("load dir: %v", err)
	}
	plan, err := apply.Plan(ctx, docs, apply.Options{Stores: applyStores(st)})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, err := apply.Execute(ctx, plan, nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	applied := goldenRows(t, st)

	if len(seeded) != len(applied) {
		t.Fatalf("seed wrote %d rows, apply wrote %d", len(seeded), len(applied))
	}
	for k, want := range seeded {
		if applied[k] != want {
			t.Fatalf("row %s differs:\n seed: %s\napply: %s", k, want, applied[k])
		}
	}

	// And the seed subcommand's own path still reports what it reconciled.
	res, err := seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir})
	if err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	if res.Teams != 1 || res.Projects != 1 || res.Policies != 1 || res.ServiceAccounts != 1 {
		t.Fatalf("re-seed result = %+v", res)
	}
}

func TestIntegration_ExportRoundTripsThroughApply(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	seedBuiltinRoles(t, st)
	if code, _, raw := st.applyBundle(bundle+globalBinding, ""); code != http.StatusOK {
		t.Fatalf("seed bundle: %d %s", code, raw)
	}

	code, body := st.adminDo(http.MethodGet, "/api/export", "")
	if code != http.StatusOK {
		t.Fatalf("export: %d %s", code, body)
	}
	out := string(body)

	// Secrets and rotation state never leave.
	for _, forbidden := range []string{"previousKeyHash", "graceUntil", "\n  value:", "value: sk-"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("export leaked %q:\n%s", forbidden, out)
		}
	}
	// Every document carries its schema directive and its server-owned id.
	if strings.Count(out, "# yaml-language-server: $schema=/api/schemas/v1alpha3/") != 5 {
		t.Fatalf("expected one schema directive per document:\n%s", out)
	}
	// A global binding is tenant-authored and belongs in the bundle; the
	// built-in roles it names are the relay's own rows and stay out.
	if !strings.Contains(out, "name: global-admins") {
		t.Fatalf("export dropped the global role binding:\n%s", out)
	}
	if strings.Contains(out, "\nkind: Role\n") {
		t.Fatalf("export included a built-in role:\n%s", out)
	}
	if !strings.Contains(out, "  id: ") {
		t.Fatalf("export omitted metadata.id:\n%s", out)
	}
	// Catalog template rows stay out of the bundle.
	if strings.Contains(out, "kind: Provider") || strings.Contains(out, "kind: Model") {
		t.Fatalf("export included catalog template rows:\n%s", out)
	}
	// Rows are ordered tenancy-first so a replay never forward-references.
	if i, j := strings.Index(out, "kind: Team"), strings.Index(out, "kind: Project"); i > j {
		t.Fatalf("export ordered projects before teams:\n%s", out)
	}

	// The bundle it produced applies back as a no-op.
	_, plan, raw := st.applyBundle(out, "dryRun=true")
	for _, e := range plan.Plan {
		if e.Action != "unchanged" {
			t.Fatalf("round trip reported %s on %s/%s (%v)\n%s", e.Action, e.Kind, e.Name, e.ChangedFields, raw)
		}
	}
	if plan.Counts.Unchanged != 5 {
		t.Fatalf("round trip counts = %+v", plan.Counts)
	}
	if plan.action("RoleBinding", "global-admins") != "unchanged" {
		t.Fatalf("global binding did not round-trip: %+v", plan.Plan)
	}

	// Every exported kind is a kind the schema endpoint serves, so the
	// directive above resolves.
	for _, line := range strings.Split(out, "\n") {
		kind, ok := strings.CutPrefix(line, "kind: ")
		if !ok {
			continue
		}
		code, raw := st.adminDo(http.MethodGet, "/api/schemas/v1alpha3/"+kind, "")
		if code != http.StatusOK {
			t.Fatalf("schema for exported kind %q: %d %s", kind, code, raw)
		}
	}
}

func TestIntegration_ExportScopeAndKinds(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	if code, _, raw := st.applyBundle(bundle, ""); code != http.StatusOK {
		t.Fatalf("seed bundle: %d %s", code, raw)
	}
	projects, _ := st.stores.Project.List(context.Background())
	if len(projects) != 1 {
		t.Fatalf("expected one project")
	}

	code, body := st.adminDo(http.MethodGet, "/api/export?kinds=teams", "")
	if code != http.StatusOK {
		t.Fatalf("export kinds: %d %s", code, body)
	}
	if n := strings.Count(string(body), "\nkind: "); n != 1 || !strings.Contains(string(body), "\nkind: Team") {
		t.Fatalf("kinds=teams returned:\n%s", body)
	}

	code, body = st.adminDo(http.MethodGet, "/api/export?scope=project:"+projects[0].Meta.ID, "")
	if code != http.StatusOK {
		t.Fatalf("export scope: %d %s", code, body)
	}
	if strings.Contains(string(body), "kind: Team") {
		t.Fatalf("project scope included the team:\n%s", body)
	}
	if !strings.Contains(string(body), "name: ml-search") {
		t.Fatalf("project scope dropped its own project:\n%s", body)
	}

	if code, body = st.adminDo(http.MethodGet, "/api/export?kinds=models", ""); code != http.StatusBadRequest {
		t.Fatalf("non-exportable kind: %d %s", code, body)
	}
}

// ── helpers ──────────────────────────────────────────────────────────────

func parseBundle(t *testing.T, yaml string) []manifest.Document {
	t.Helper()
	docs, err := manifest.Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("parse bundle: %v", err)
	}
	return docs
}

func applyStores(st *stack) *apply.Stores {
	return &apply.Stores{
		Provider: st.stores.Provider, Host: st.stores.Host, RateLimit: st.stores.RateLimit,
		HostKey: st.stores.HostKey, Model: st.stores.Model, Policy: st.stores.Policy,
		Pricing: st.stores.Pricing, HostBinding: st.stores.Binding, Key: st.stores.Key,
		Team: st.stores.Team, Project: st.stores.Project,
		Account: st.stores.Account, Pool: st.stores.Pool, Budget: st.stores.Budget,
		ServiceAccount: st.stores.ServiceAccount, Group: st.stores.Group, Role: st.stores.Role,
		RoleBinding: st.stores.RoleBinding,
		Overlay:     st.stores.Overlay, User: st.users,
	}
}

var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// goldenRows renders every row as "kind/name" -> JSON, with server-set
// state dropped and ids replaced by the row they point at, so two runs that
// minted different UUIDs for the same manifest compare equal.
func goldenRows(t *testing.T, st *stack) map[string]string {
	t.Helper()
	rows, err := apply.Load(context.Background(), applyStores(st))
	if err != nil {
		t.Fatalf("load rows: %v", err)
	}
	type entry struct {
		kind, id, name string
		row            any
	}
	var all []entry
	for _, x := range rows.Teams {
		all = append(all, entry{"Team", x.Meta.ID, x.Meta.Name, x})
	}
	for _, x := range rows.Projects {
		all = append(all, entry{"Project", x.Meta.ID, x.Meta.Name, x})
	}
	for _, x := range rows.Policies {
		all = append(all, entry{"Policy", x.Meta.ID, x.Meta.Name, x})
	}
	for _, x := range rows.ServiceAccounts {
		all = append(all, entry{"ServiceAccount", x.Meta.ID, x.Meta.Name, x})
	}

	names := map[string]string{}
	for _, e := range all {
		names[e.id] = e.kind + ":" + e.name
	}
	out := map[string]string{}
	for _, e := range all {
		blob, err := json.Marshal(e.row)
		if err != nil {
			t.Fatalf("marshal %s/%s: %v", e.kind, e.name, err)
		}
		var generic map[string]any
		if err := json.Unmarshal(blob, &generic); err != nil {
			t.Fatalf("unmarshal %s/%s: %v", e.kind, e.name, err)
		}
		if m, ok := generic["metadata"].(map[string]any); ok {
			delete(m, "createdAt")
			delete(m, "updatedAt")
		}
		blob, _ = json.Marshal(generic)
		out[e.kind+"/"+e.name] = uuidPattern.ReplaceAllStringFunc(string(blob), func(id string) string {
			if n, ok := names[id]; ok {
				return n
			}
			return "<unknown-id>"
		})
	}
	return out
}

// catalogAndTenancyBundle mixes a catalog kind with the tenancy kinds a
// catalog tree must not be able to ship.
const catalogAndTenancyBundle = `apiVersion: relay.wyolet.dev/v1alpha3
kind: Provider
metadata:
  name: acme
  displayName: Acme
spec: {}
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Team
metadata:
  name: smuggled
  owner: {kind: system}
spec:
  enabled: true
`

// A catalog archive is fetched by tag from a public repository; it may
// declare shared templates, never principals or grants.
// TestIntegration_BootSeedRefusesTenancyKinds pins both halves of that rule:
// the boot options drop them, and `relay seed --apply` (no such option) still
// applies every kind.
func TestIntegration_BootSeedRefusesTenancyKinds(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()
	pool := testPool(t, st.dsn)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mixed.yaml"), []byte(catalogAndTenancyBundle), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	res, err := seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir, CatalogKindsOnly: true})
	if err != nil {
		t.Fatalf("boot seed: %v", err)
	}
	if res.Providers != 1 || res.Teams != 0 {
		t.Fatalf("boot seed reconciled %+v, want the provider only", res)
	}
	if teams, _ := st.stores.Team.List(ctx); len(teams) != 0 {
		t.Fatalf("a catalog tree minted %d team(s)", len(teams))
	}

	// The CLI path has an operator behind it and applies everything.
	res, err = seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir})
	if err != nil {
		t.Fatalf("seed --apply: %v", err)
	}
	if res.Teams != 1 {
		t.Fatalf("seed --apply reconciled %+v, want the team too", res)
	}
	if teams, _ := st.stores.Team.List(ctx); len(teams) != 1 {
		t.Fatalf("teams after seed --apply = %d, want 1", len(teams))
	}
}

// envHostKeyTree is a catalog tree that declares a host, its tier policy and
// an env-sourced key for it naming a relay credential.
const envHostKeyTree = `apiVersion: relay.wyolet.dev/v1alpha3
kind: Host
metadata:
  name: tree-host
spec:
  baseURL: https://upstream.invalid
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Policy
metadata:
  name: tree-tier
  owner: {kind: host, name: tree-host}
spec: {}
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Account
metadata:
  name: tree-org
spec:
  host: tree-host
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: HostKey
metadata:
  name: tree-key
spec:
  hostId: tree-host
  account: tree-org
  valueFrom: {kind: env, env: TREE_UPSTREAM_KEY}
`

// A boot seed must not take credentials from a catalog tree: an env-sourced
// key would carry a relay variable to the host the same tree defines. The
// operator's own `relay seed --apply` still writes it.
func TestIntegration_BootSeedRefusesHostKeys(t *testing.T) {
	t.Setenv("TREE_UPSTREAM_KEY", "dummy-upstream-key")
	st := newStack(t)
	ctx := context.Background()
	pool := testPool(t, st.dsn)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tree.yaml"), []byte(envHostKeyTree), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	res, err := seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir, CatalogKindsOnly: true})
	if err != nil {
		t.Fatalf("boot seed: %v", err)
	}
	if res.Hosts != 1 || res.HostKeys != 0 {
		t.Fatalf("boot seed reconciled %+v, want the host and no host key", res)
	}
	if keys, _ := st.stores.HostKey.List(ctx); len(keys) != 0 {
		t.Fatalf("a catalog tree created %d host key(s)", len(keys))
	}

	res, err = seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir})
	if err != nil {
		t.Fatalf("seed --apply: %v", err)
	}
	if res.HostKeys != 1 {
		t.Fatalf("seed --apply reconciled %+v, want the host key too", res)
	}
}

// ownedPolicy renders a Policy owned by the named host.
func ownedPolicy(hostName string) string {
	return `apiVersion: relay.wyolet.dev/v1alpha3
kind: Host
metadata:
  name: host-a
spec:
  baseURL: https://a.invalid
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Host
metadata:
  name: host-b
spec:
  baseURL: https://b.invalid
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Policy
metadata:
  name: shared
  owner: {kind: host, name: ` + hostName + `}
spec: {}
`
}

// A catalog tag that re-parents one of its own rows must land on re-seed:
// the boot loader runs as the deployment itself, with no actor to be denied.
// TestIntegration_SeedAppliesAnOwnerChange pins that.
func TestIntegration_SeedAppliesAnOwnerChange(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	ctx := context.Background()
	pool := testPool(t, st.dsn)
	dir := t.TempDir()

	write := func(hostName string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "catalog.yaml"), []byte(ownedPolicy(hostName)), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}
	}
	write("host-a")
	if _, err := seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	hosts, err := st.stores.Host.List(ctx)
	if err != nil || len(hosts) != 2 {
		t.Fatalf("list hosts: %v %d", err, len(hosts))
	}
	byName := map[string]string{}
	for _, h := range hosts {
		byName[h.Meta.Name] = h.Meta.ID
	}

	write("host-b")
	if _, err := seed.Run(ctx, seed.Options{Pool: pool, YAMLDir: dir}); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	pols, err := st.stores.Policy.List(ctx)
	if err != nil || len(pols) != 1 {
		t.Fatalf("list policies: %v %d", err, len(pols))
	}
	if pols[0].Meta.Owner.ID != byName["host-b"] {
		t.Fatalf("policy owner = %q, want host-b %q", pols[0].Meta.Owner.ID, byName["host-b"])
	}
}

// ── scoped apply, cross-entity rules, and the published schemas ──────────

// hostKeyOnAForeignAccount declares a host key whose account is held at
// another host. The rule itself is unit-tested; what the endpoint owes is
// the status and the empty write — a green apply followed by keys pooled
// under the wrong organization is the failure.
const hostKeyOnAForeignAccount = `apiVersion: relay.wyolet.dev/v1alpha3
kind: Host
metadata:
  name: guarded-host
spec:
  baseURL: https://upstream.invalid
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Host
metadata:
  name: other-host
spec:
  baseURL: https://other.invalid
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: Account
metadata:
  name: other-org
spec:
  host: other-host
---
apiVersion: relay.wyolet.dev/v1alpha3
kind: HostKey
metadata:
  name: guarded-key
spec:
  hostId: guarded-host
  account: other-org
  valueFrom: {kind: env, env: GUARDED_KEY}
`

func TestApplyRefusesAHostKeyOnAnAccountAtAnotherHost(t *testing.T) {
	t.Parallel()
	st := newStack(t)

	code, _, raw := st.applyBundle(hostKeyOnAForeignAccount, "dryRun=true")
	if code != http.StatusBadRequest {
		t.Fatalf("apply = %d: %s, want 400", code, raw)
	}

	// Nothing was written, so the operator can fix the manifest and retry.
	keys, err := st.stores.HostKey.List(context.Background())
	if err != nil {
		t.Fatalf("list host keys: %v", err)
	}
	for _, k := range keys {
		if k.Meta.Name == "guarded-key" {
			t.Error("the refused host key was written anyway")
		}
	}
}

// A scoped caller's apply reports the rows it could not act on as forbidden
// entries rather than dropping them, so half a bundle cannot go missing
// under a green result. Naming a row the caller supplied itself leaks
// nothing.
func TestApplyReportsOutOfScopeRowsAsForbidden(t *testing.T) {
	t.Parallel()
	st := newStackAuthz(t, "rbac")
	roles := seedBuiltinRoles(t, st)

	const ownTeam, otherTeam = "alpha", "beta"
	ownID := st.mkTeam(t, ownTeam)
	st.mkTeam(t, otherTeam)

	password := "correct-horse-battery"
	userID := st.seedLogin(t, "alpha-admin", password)
	st.bindRole(t, "alpha-admins", roles["team-admin"].Meta.ID, userID, "team", ownID)
	if err := st.cat.Reload(context.Background()); err != nil {
		t.Fatalf("catalog.Reload: %v", err)
	}

	// Both rows already exist exactly as declared, so neither entry is a
	// write: the plan reduces to what the caller may see.
	doc := func(name string) string {
		return "apiVersion: relay.wyolet.dev/v1alpha3\nkind: Team\nmetadata:\n  name: " + name + "\nspec: {}\n"
	}
	us := st.login(t, "alpha-admin", password)
	code, raw := us.doAs(http.MethodPost, "/api/apply", doc(ownTeam)+"---\n"+doc(otherTeam), "application/yaml")
	if code != http.StatusOK {
		t.Fatalf("apply as a team admin = %d: %s", code, raw)
	}
	var plan applyResp
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if got := plan.action("Team", otherTeam); got != "forbidden" {
		t.Errorf("out-of-scope team reported as %q, want forbidden", got)
	}
	if got := plan.action("Team", ownTeam); got == "forbidden" || got == "" {
		t.Errorf("the caller's own team reported as %q", got)
	}
}

// Every exported document has to satisfy the schema the export's own
// $schema directive points editors at.
func TestExportedDocumentsMatchTheirPublishedSchema(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	seedBuiltinRoles(t, st)
	st.seedHappyPath(newDiscardUpstream(t), "sk-mock-upstream-key")
	if code, _, raw := st.applyBundle(bundle+globalBinding, ""); code != http.StatusOK {
		t.Fatalf("seed the bundle: %d %s", code, raw)
	}

	code, body := st.adminDo(http.MethodGet, "/api/export", "")
	if code != http.StatusOK {
		t.Fatalf("export = %d: %s", code, body)
	}
	docs := parseBundle(t, string(body))
	if len(docs) == 0 {
		t.Fatal("the export is empty")
	}

	schemas := map[string]map[string]any{}
	for _, d := range docs {
		kind := d.Kind()
		schema, ok := schemas[kind]
		if !ok {
			schema = st.fetchSchema(t, kind)
			schemas[kind] = schema
		}
		encoded, err := json.Marshal(d.Payload())
		if err != nil {
			t.Fatalf("marshal %s: %v", kind, err)
		}
		var value any
		if err := json.Unmarshal(encoded, &value); err != nil {
			t.Fatalf("decode %s: %v", kind, err)
		}
		for _, problem := range schemaErrors(kind, value, schema, schema) {
			t.Errorf("%s\n%s", problem, encoded)
		}
	}
}

// fetchSchema reads one kind's JSON Schema off the public endpoint the
// export's $schema directive names.
func (s *stack) fetchSchema(t *testing.T, kind string) map[string]any {
	t.Helper()
	url := s.control.URL + "/api/schemas/" + manifest.SchemaVersion + "/" + kind + ".schema.json"
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", url, resp.StatusCode, raw)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode schema %s: %v", kind, err)
	}
	return schema
}

// schemaErrors is not a JSON Schema validator: it checks required
// properties, `additionalProperties: false`, and that every local `$ref`
// resolves — the failures an export can actually produce (a field renamed on
// one side only). Everything else in the schema is ignored.
func schemaErrors(path string, value any, schema, root map[string]any) []string {
	if ref, ok := schema["$ref"].(string); ok {
		target, ok := resolveSchemaRef(ref, root)
		if !ok {
			return []string{path + ": unresolved $ref " + ref}
		}
		return schemaErrors(path, value, target, root)
	}
	switch v := value.(type) {
	case map[string]any:
		var problems []string
		props, _ := schema["properties"].(map[string]any)
		if required, ok := schema["required"].([]any); ok {
			for _, name := range required {
				key, _ := name.(string)
				if _, present := v[key]; !present {
					problems = append(problems, path+"."+key+": required property is missing")
				}
			}
		}
		for key, val := range v {
			sub, described := props[key].(map[string]any)
			if !described {
				switch extra := schema["additionalProperties"].(type) {
				case bool:
					if !extra {
						problems = append(problems, path+"."+key+": not described by the schema")
					}
				case map[string]any:
					problems = append(problems, schemaErrors(path+"."+key, val, extra, root)...)
				}
				continue
			}
			problems = append(problems, schemaErrors(path+"."+key, val, sub, root)...)
		}
		return problems
	case []any:
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return nil
		}
		var problems []string
		for i, item := range v {
			problems = append(problems, schemaErrors(fmt.Sprintf("%s[%d]", path, i), item, items, root)...)
		}
		return problems
	}
	return nil
}

// resolveSchemaRef follows a local "#/$defs/Name" reference.
func resolveSchemaRef(ref string, root map[string]any) (map[string]any, bool) {
	name, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok {
		return nil, false
	}
	defs, ok := root["$defs"].(map[string]any)
	if !ok {
		return nil, false
	}
	target, ok := defs[name].(map[string]any)
	return target, ok
}
