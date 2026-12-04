//go:build integration

// delete_references_integration_test.go deletes a row of every kind through
// the real handler against Postgres: a referenced row is refused with its
// blockers and left in place, an unreferenced one is deleted.
// Run with: make test-integration.

package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/budget"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/overlay"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

type wantGroup struct {
	kind, field string
	detachable  bool
	count       int
}

// wantBlockers asserts a 409 whose blocker groups are exactly want, in order.
func wantBlockers(t *testing.T, w *httptest.ResponseRecorder, want ...wantGroup) inUseResponse {
	t.Helper()
	body := decodeInUse(t, w)
	got := make([]wantGroup, len(body.Blockers))
	for i, g := range body.Blockers {
		got[i] = wantGroup{g.Kind, g.Field, g.Detachable, g.Count}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("blockers = %+v, want %+v", got, want)
	}
	return body
}

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("status = %d, want %d: %s", w.Code, code, w.Body.String())
	}
}

func must(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// allowCatalogDeletes turns on the governance sections that otherwise refuse
// every delete of a catalog-managed kind, and loads them into the catalog.
func (f policyDeleteFixture) allowCatalogDeletes(t *testing.T, ctx context.Context, sections ...string) {
	t.Helper()
	for _, s := range sections {
		_, err := f.stores.Settings.Upsert(ctx, s, json.RawMessage(`{"allowEdit":true,"allowDelete":true}`))
		must(t, "upsert "+s, err)
	}
	_, err := f.cat.Hydrate(ctx, f.stores, appcatalog.BootstrapOptions{Pool: f.pool})
	must(t, "hydrate", err)
}

func (f policyDeleteFixture) provider(t *testing.T, ctx context.Context, name string) *provider.Provider {
	t.Helper()
	p := &provider.Provider{Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	must(t, "upsert provider", f.stores.Provider.Upsert(ctx, p))
	return p
}

func (f policyDeleteFixture) model(t *testing.T, ctx context.Context, name, providerID string) *model.Model {
	t.Helper()
	m := &model.Model{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerProvider, ID: providerID}},
		Spec: model.Spec{Snapshots: []model.Snapshot{{Name: name}}, Pointer: name},
	}
	must(t, "upsert model", f.stores.Model.Upsert(ctx, m))
	return m
}

func (f policyDeleteFixture) pricing(t *testing.T, ctx context.Context, name string, modelIDs ...string) *pricing.Pricing {
	t.Helper()
	p := &pricing.Pricing{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerHost, ID: f.host.Meta.ID}},
		Spec: pricing.Spec{
			Currency: "USD", TargetModelIDs: modelIDs,
			Rates: []pricing.Rate{{Meter: pricing.MeterTokensInput, Unit: pricing.UnitPerMillion, Amount: 1}},
		},
	}
	must(t, "upsert pricing", f.stores.Pricing.Upsert(ctx, p))
	return p
}

func (f policyDeleteFixture) hostBinding(t *testing.T, ctx context.Context, name, modelID, pricingID string) *binding.Binding {
	t.Helper()
	b := &binding.Binding{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: binding.Spec{ModelID: modelID, HostID: f.host.Meta.ID, Adapter: adapters.OpenAI, PricingID: pricingID},
	}
	must(t, "upsert host binding", f.stores.Binding.Upsert(ctx, b))
	return b
}

func (f policyDeleteFixture) rateLimit(t *testing.T, ctx context.Context, name string, owner meta.Owner) *ratelimit.RateLimit {
	t.Helper()
	r := &ratelimit.RateLimit{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: owner},
		Spec: ratelimit.Spec{Rules: []ratelimit.Rule{{
			Meter: ratelimit.MeterRequests, Amount: 10,
			Window: ratelimit.Window(time.Minute), Strategy: ratelimit.StrategyFixedWindow,
		}}},
	}
	must(t, "upsert rate limit", f.stores.RateLimit.Upsert(ctx, r))
	return r
}

func (f policyDeleteFixture) hostKey(t *testing.T, ctx context.Context, name string) *hostkey.HostKey {
	t.Helper()
	t.Setenv("DEL_HOSTKEY_VALUE", "sk-test-value")
	acct := &account.Account{Meta: meta.Metadata{ID: meta.NewID(), Name: name + "-org", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: account.Spec{HostID: f.host.Meta.ID}}
	must(t, "upsert account", f.stores.Account.Upsert(ctx, acct))
	k := &hostkey.HostKey{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: hostkey.Spec{HostID: f.host.Meta.ID, AccountID: acct.Meta.ID, ValueFrom: hostkey.ValueFrom{Kind: hostkey.ValueKindEnv, Env: "DEL_HOSTKEY_VALUE"}},
	}
	must(t, "upsert host key", f.stores.HostKey.Upsert(ctx, k))
	return k
}

func (f policyDeleteFixture) customRole(t *testing.T, ctx context.Context, name string) *role.Role {
	t.Helper()
	r := &role.Role{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: role.Spec{Rules: []role.Rule{{Kinds: []string{"keys"}, Verbs: []string{"get"}}}},
	}
	must(t, "upsert role", f.stores.Role.Upsert(ctx, r))
	return r
}

func (f policyDeleteFixture) roleBinding(t *testing.T, ctx context.Context, name, roleID string, scope meta.Owner, subjects ...rolebinding.Subject) *rolebinding.RoleBinding {
	t.Helper()
	b := &rolebinding.RoleBinding{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name},
		Spec: rolebinding.Spec{RoleID: roleID, Scope: scope, Subjects: subjects},
	}
	b.StampOwner()
	must(t, "upsert role binding", f.stores.RoleBinding.Upsert(ctx, b))
	return b
}

// namePolicy makes each of the accounts name the policy.
func (f policyDeleteFixture) namePolicy(t *testing.T, ctx context.Context, policyID string, accountIDs ...string) {
	t.Helper()
	for _, id := range accountIDs {
		must(t, "set account policy", f.stores.Account.SetPolicy(ctx, id, policyID))
	}
}

// accountOf is the id of the service account's own account, made as relay makes it.
func (f policyDeleteFixture) accountOf(t *testing.T, ctx context.Context, sa *serviceaccount.ServiceAccount) string {
	t.Helper()
	id, err := f.stores.Account.EnsureManaged(ctx, account.ForServiceAccount(sa.Meta.ID, sa.Meta.Name, "", sa.Meta.Owner))
	must(t, "ensure the service account's account", err)
	return id
}

func (f policyDeleteFixture) projectOwner() meta.Owner {
	return meta.Owner{Kind: meta.OwnerProject, ID: f.proj.Meta.ID}
}

func TestDeleteProvider_OwnedModelsAndRateLimitsBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	prov := f.provider(t, ctx, "vendor")
	m := f.model(t, ctx, "vendor-model", prov.Meta.ID)
	f.rateLimit(t, ctx, "vendor-tier", meta.Owner{Kind: meta.OwnerProvider, ID: prov.Meta.ID})

	wantBlockers(t, f.deleteRow(t, "providers", prov.Meta.ID, false),
		wantGroup{"model", "metadata.owner.id", false, 1},
		wantGroup{"rate-limit", "metadata.owner.id", false, 1},
	)
	if got, err := f.stores.Model.Get(ctx, m.Meta.ID); err != nil || got == nil {
		t.Fatalf("model after refused delete: %v", err)
	}
}

// An unreferenced system row is the admin's to delete; nobody else's.
func TestDeleteProvider_UnreferencedSystemRowIsAdminOnly(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	prov := f.provider(t, ctx, "unused-vendor")

	wantStatus(t, f.deleteRow(t, "providers", prov.Meta.ID, true), http.StatusForbidden)
	wantStatus(t, f.deleteRow(t, "providers", prov.Meta.ID, false), http.StatusNoContent)
	if got, _ := f.stores.Provider.Get(ctx, prov.Meta.ID); got != nil {
		t.Fatal("the provider is still stored")
	}
}

func TestDeleteHost_EveryRowOnTheHostBlocks(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	m := f.model(t, ctx, "host-model", f.provider(t, ctx, "host-vendor").Meta.ID)
	f.policy(t, ctx, "host-tier", meta.Owner{Kind: meta.OwnerHost, ID: f.host.Meta.ID})
	f.hostKey(t, ctx, "host-key")
	f.hostBinding(t, ctx, "host-binding", m.Meta.ID, "")
	f.pricing(t, ctx, "host-pricing", m.Meta.ID)
	f.rateLimit(t, ctx, "host-limit", meta.Owner{Kind: meta.OwnerHost, ID: f.host.Meta.ID})

	// The key joined its owner's default account at the host, which blocks too.
	wantBlockers(t, f.deleteRow(t, "hosts", f.host.Meta.ID, false),
		wantGroup{"account", "spec.hostId", false, 1},
		wantGroup{"host-binding", "spec.hostId", false, 1},
		wantGroup{"host-key", "spec.hostId", false, 1},
		wantGroup{"policy", "metadata.owner.id", false, 1},
		wantGroup{"pricing", "metadata.owner.id", false, 1},
		wantGroup{"rate-limit", "metadata.owner.id", false, 1},
	)

	spare := &host.Host{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "spare-host", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: host.Spec{BaseURL: "https://spare.example.com"},
	}
	must(t, "upsert host", f.stores.Host.Upsert(ctx, spare))
	wantStatus(t, f.deleteRow(t, "hosts", spare.Meta.ID, false), http.StatusNoContent)
}

func TestDeleteModel_PricingsBindingsAndOverlayBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	f.allowCatalogDeletes(t, ctx, "governance:model")
	prov := f.provider(t, ctx, "model-vendor")
	m := f.model(t, ctx, "used-model", prov.Meta.ID)
	other := f.model(t, ctx, "other-model", prov.Meta.ID)

	f.pricing(t, ctx, "shared-pricing", m.Meta.ID, other.Meta.ID)
	f.pricing(t, ctx, "own-pricing", m.Meta.ID)
	f.hostBinding(t, ctx, "model-binding", m.Meta.ID, "")
	must(t, "upsert overlay", f.stores.Overlay.Upsert(ctx, &overlay.Overlay{
		Kind: overlay.KindModel, ResourceID: m.Meta.ID, Patch: json.RawMessage(`{"family":"patched"}`),
	}))

	wantBlockers(t, f.deleteRow(t, "models", m.Meta.ID, false),
		wantGroup{"host-binding", "spec.modelId", false, 1},
		wantGroup{"overlay", "resourceId", false, 1},
		// A pricing can drop this model only while it prices another.
		wantGroup{"pricing", "spec.targetModels", true, 1},
		wantGroup{"pricing", "spec.targetModels", false, 1},
	)

	unused := f.model(t, ctx, "unused-model", prov.Meta.ID)
	wantStatus(t, f.deleteRow(t, "models", unused.Meta.ID, false), http.StatusNoContent)
}

// A pricing is host-owned and no governance section opens its delete, so the
// references are checked below the handler.
func TestPricingBlockers_BindingsCanLetGo(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	m := f.model(t, ctx, "priced-model", f.provider(t, ctx, "pricing-vendor").Meta.ID)
	used := f.pricing(t, ctx, "used-pricing", m.Meta.ID)
	unused := f.pricing(t, ctx, "unused-pricing", m.Meta.ID)
	b := f.hostBinding(t, ctx, "priced-binding", m.Meta.ID, used.Meta.ID)

	d := Deps{Authz: testRBAC(), Stores: f.stores, Users: f.users}
	ctx = visibleCtx(ctx)
	groups, err := blockers(ctx, d, "pricing", used.Meta.ID)
	must(t, "blockers", err)
	if len(groups) != 1 || groups[0].Kind != "host-binding" || groups[0].Field != "spec.pricingId" ||
		!groups[0].Detachable || len(groups[0].Items) != 1 || groups[0].Items[0].ID != b.Meta.ID {
		t.Fatalf("blockers = %+v, want the binding via spec.pricingId, detachable", groups)
	}
	if groups, err := blockers(ctx, d, "pricing", unused.Meta.ID); err != nil || len(groups) != 0 {
		t.Fatalf("unused pricing blockers = %+v (err %v), want none", groups, err)
	}
}

// The token signing key lives in a stored secret; a host key's delete removes
// the secret kept under its id, so a settings ref to that id blocks it.
func TestDeleteHostKey_SigningKeyRefBlocks(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	hk := f.hostKey(t, ctx, "signing-key")
	_, err := f.stores.Settings.Upsert(ctx, "auth:tokens", json.RawMessage(
		`{"enabled":true,"defaultTTL":3600000000000,"maxTTL":86400000000000,"signingKey":{"kind":"stored","id":"`+hk.Meta.ID+`"}}`))
	must(t, "upsert auth:tokens", err)

	wantBlockers(t, f.deleteRow(t, "host-keys", hk.Meta.ID, false),
		wantGroup{"settings", "signingKey", false, 1},
	)

	unused := f.hostKey(t, ctx, "unused-key")
	wantStatus(t, f.deleteRow(t, "host-keys", unused.Meta.ID, false), http.StatusNoContent)
}

// A rate limit or budget a policy links is not deleted: losing the link would widen the policy. The 409 names the policy, detach does not release it, and references mark it blocking.
func TestDeleteLinkedCaps_RefusedWithThePolicies(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	rl := f.rateLimit(t, ctx, "linked-limit", meta.Owner{Kind: meta.OwnerSystem})
	bd := &budget.Budget{Meta: meta.Metadata{ID: meta.NewID(), Name: "linked-budget", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: budget.Spec{AmountUSD: "10", Period: budget.PeriodMonth, Mode: budget.ModeHard}}
	must(t, "upsert budget", f.stores.Budget.Upsert(ctx, bd))
	linking := &policy.Policy{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()},
		Spec: policy.Spec{Budgets: []policy.BudgetLink{{BudgetID: bd.Meta.ID}}, RateLimits: []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}}},
	}
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))

	for _, tc := range []struct{ plural, id, field string }{
		{"rate-limits", rl.Meta.ID, "spec.rateLimits[].rateLimitId"},
		{"budgets", bd.Meta.ID, "spec.budgets[].budgetId"},
	} {
		body := wantBlockers(t, f.deleteRow(t, tc.plural, tc.id, false), wantGroup{"policy", tc.field, false, 1})
		if items := body.Blockers[0].Items; len(items) != 1 || items[0].ID != linking.Meta.ID {
			t.Fatalf("%s blockers name %+v, want the linking policy", tc.plural, items)
		}
		detach := decodeDetach(t, f.detachRow(t, tc.plural, tc.id, false))
		wantGroups(t, tc.plural+" detached", detach.Detached)
		wantGroups(t, tc.plural+" blockers after detach", detach.Blockers, wantGroup{"policy", tc.field, false, 1})
		f.wantReferences(t, tc.plural, tc.id, wantReference{"policy", tc.field, true, false})
	}
	if got, err := f.stores.RateLimit.Get(ctx, rl.Meta.ID); err != nil || got == nil {
		t.Fatalf("rate limit after the refused delete = %v (err %v), want it kept", got, err)
	}
	if got, err := f.stores.Budget.Get(ctx, bd.Meta.ID); err != nil || got == nil {
		t.Fatalf("budget after the refused delete = %v (err %v), want it kept", got, err)
	}
	got, err := f.stores.Policy.Get(ctx, linking.Meta.ID)
	if err != nil || got == nil || len(got.Spec.RateLimits) != 1 || len(got.Spec.Budgets) != 1 {
		t.Fatalf("policy after the refused deletes = %+v (err %v), want both caps kept", got, err)
	}
	wantStatus(t, f.deleteRow(t, "rate-limits", f.rateLimit(t, ctx, "unlinked-limit", meta.Owner{Kind: meta.OwnerSystem}).Meta.ID, false), http.StatusNoContent)
}

// The catalog prune keeps a rate limit, budget or pool a policy links, whether the link blocks a delete or the delete takes it.
func TestCatalogReferences_CountPolicyLinks(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	rl := f.rateLimit(t, ctx, "pruned-limit", meta.Owner{Kind: meta.OwnerSystem})
	bd := &budget.Budget{Meta: meta.Metadata{ID: meta.NewID(), Name: "pruned-budget", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: budget.Spec{AmountUSD: "10", Period: budget.PeriodMonth, Mode: budget.ModeHard}}
	must(t, "upsert budget", f.stores.Budget.Upsert(ctx, bd))
	pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "pruned-pool", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: pool.Spec{HostID: f.host.Meta.ID}}
	must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
	linking := &policy.Policy{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()},
		Spec: policy.Spec{
			PoolIDs: []string{pl.Meta.ID}, Budgets: []policy.BudgetLink{{BudgetID: bd.Meta.ID}},
			RateLimits: []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}},
		},
	}
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))

	for kind, id := range map[string]string{"rate-limit": rl.Meta.ID, "budget": bd.Meta.ID, "pool": pl.Meta.ID} {
		refs, err := CatalogReferences(ctx, f.stores, kind, id)
		must(t, "catalog references of "+kind, err)
		if len(refs) != 1 || refs[0].Kind != "policy" || refs[0].ID != linking.Meta.ID {
			t.Fatalf("%s catalog references = %+v, want the linking policy", kind, refs)
		}
	}
}

// A pool a policy links is deleted, and the answer and the audit name the policy: it keeps the pool's id, so it narrows rather than widens.
func TestDeleteLinkedPool_ReportsThePolicy(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "linked-pool", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: pool.Spec{HostID: f.host.Meta.ID}}
	must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
	linking := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()}, Spec: policy.Spec{PoolIDs: []string{pl.Meta.ID}}}
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))

	w := f.deleteRow(t, "pools", pl.Meta.ID, false)
	wantStatus(t, w, http.StatusOK)
	var body struct {
		Detached []blockerGroup `json:"detached"`
	}
	must(t, "decode pool delete", json.Unmarshal(w.Body.Bytes(), &body))
	wantGroups(t, "detached", body.Detached, wantGroup{"policy", "spec.poolIds", false, 1})
	if items := body.Detached[0].Items; len(items) != 1 || items[0].Name != linking.Meta.Name {
		t.Fatalf("pool delete answer = %s, want the linking policy", w.Body)
	}

	got, err := f.stores.Policy.Get(ctx, linking.Meta.ID)
	if err != nil || got == nil || !slices.Equal(got.Spec.PoolIDs, []string{pl.Meta.ID}) {
		t.Fatalf("policy after the delete = %+v (err %v), want the pool id kept", got, err)
	}

	f.emitter.Close()
	updates := 0
	for _, ev := range f.sink.all() {
		if ev.Action == "policies.update" && ev.Resource.ID == linking.Meta.ID {
			updates++
		}
	}
	if updates != 1 {
		t.Fatalf("audit rows for the policy's lost link = %d, want 1", updates)
	}
}

type wantReference struct {
	kind, via          string
	blocks, detachable bool
}

// wantReferences asserts GET references as the admin token answers exactly want, in order.
func (f policyDeleteFixture) wantReferences(t *testing.T, plural, id string, want ...wantReference) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/"+plural+"/by-id/"+id+"/references", nil)
	req.Header.Set("Authorization", "Bearer test-admin-token")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	wantStatus(t, w, http.StatusOK)
	var body struct {
		Items []referenceItem `json:"items"`
	}
	must(t, "decode "+plural+" references", json.Unmarshal(w.Body.Bytes(), &body))
	got := make([]wantReference, len(body.Items))
	for i, it := range body.Items {
		got[i] = wantReference{it.Kind, it.Via, it.Blocks, it.Detachable}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s references = %+v, want %+v: %s", plural, got, want, w.Body)
	}
	if strings.Contains(w.Body.String(), `"deleted"`) {
		t.Fatalf("%s references carry deleted for rows that stay: %s", plural, w.Body)
	}
}

// References say which rows refuse a delete: a link the delete takes does not, a blocker detach can release does until detached, and a row that cannot let go always does.
func TestReferences_SayWhichRowsBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)

	pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "linked-pool", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: pool.Spec{HostID: f.host.Meta.ID}}
	must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
	linking := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()}, Spec: policy.Spec{PoolIDs: []string{pl.Meta.ID}}}
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))
	f.wantReferences(t, "pools", pl.Meta.ID, wantReference{"policy", "spec.poolIds", false, false})

	m := f.model(t, ctx, "priced-model", f.provider(t, ctx, "pricing-vendor").Meta.ID)
	used := f.pricing(t, ctx, "used-pricing", m.Meta.ID)
	f.hostBinding(t, ctx, "priced-binding", m.Meta.ID, used.Meta.ID)
	f.wantReferences(t, "pricings", used.Meta.ID, wantReference{"host-binding", "spec.pricingId", true, true})

	f.wantReferences(t, "teams", f.proj.Spec.TeamID, wantReference{"project", "spec.teamId", true, false})
}

// A policy in a project alice can't see that links her rate limit blocks its
// delete too; the answer counts it but never names it.
func TestDeleteRateLimit_HiddenLinkIsCountedWithoutItsName(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	rl := f.rateLimit(t, ctx, "alice-limit", meta.Owner{Kind: meta.OwnerUser, ID: f.alice.ID})
	link := []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}}
	own := &policy.Policy{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "alice-flat", Owner: meta.Owner{Kind: meta.OwnerUser, ID: f.alice.ID}},
		Spec: policy.Spec{RateLimits: link},
	}
	hidden := &policy.Policy{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "hidden-flat", Owner: f.projectOwner()},
		Spec: policy.Spec{RateLimits: link},
	}
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, own))
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, hidden))

	w := f.deleteRow(t, "rate-limits", rl.Meta.ID, true)
	if strings.Contains(w.Body.String(), hidden.Meta.Name) || strings.Contains(w.Body.String(), hidden.Meta.ID) {
		t.Fatalf("delete answer names a row the caller may not see: %s", w.Body.String())
	}
	body := wantBlockers(t, w, wantGroup{"policy", "spec.rateLimits[].rateLimitId", false, 2})
	if g := body.Blockers[0]; g.Hidden != 1 || len(g.Items) != 1 || g.Items[0].ID != own.Meta.ID {
		t.Fatalf("blockers = %+v, want alice's policy listed and one hidden", body.Blockers)
	}
}

func TestDeleteKey_Unreferenced(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	k := f.projectKey(t, ctx, "key-e")
	wantStatus(t, f.deleteRow(t, "keys", k.Meta.ID, false), http.StatusNoContent)
}

func TestDeleteTeam_ProjectsAndScopedBindingsBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	tm := &team.Team{Meta: meta.Metadata{ID: meta.NewID(), Name: "busy-team", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	must(t, "upsert team", f.stores.Team.Upsert(ctx, tm))
	p := &project.Project{Meta: meta.Metadata{ID: meta.NewID(), Name: "busy-project"}, Spec: project.Spec{TeamID: tm.Meta.ID}}
	p.StampOwner()
	must(t, "upsert project", f.stores.Project.Upsert(ctx, p))
	r := f.customRole(t, ctx, "team-reader")
	f.roleBinding(t, ctx, "team-readers", r.Meta.ID, meta.Owner{Kind: meta.OwnerTeam, ID: tm.Meta.ID},
		rolebinding.Subject{Kind: rolebinding.SubjectUser, ID: f.alice.ID})

	wantBlockers(t, f.deleteRow(t, "teams", tm.Meta.ID, false),
		wantGroup{"project", "spec.teamId", false, 1},
		wantGroup{"role-binding", "spec.scope", false, 1},
	)
	if got, err := f.stores.Project.Get(ctx, p.Meta.ID); err != nil || got == nil {
		t.Fatalf("project after refused delete: %v", err)
	}

	empty := &team.Team{Meta: meta.Metadata{ID: meta.NewID(), Name: "empty-team", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	must(t, "upsert team", f.stores.Team.Upsert(ctx, empty))
	wantStatus(t, f.deleteRow(t, "teams", empty.Meta.ID, false), http.StatusNoContent)
}

// A service account a team owns blocks the team's delete as its projects do; without the references scan the store refuses it too.
func TestDeleteTeam_ItsServiceAccountsBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	tm := &team.Team{Meta: meta.Metadata{ID: meta.NewID(), Name: "bot-team", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	must(t, "upsert team", f.stores.Team.Upsert(ctx, tm))
	bot := &serviceaccount.ServiceAccount{Meta: meta.Metadata{ID: meta.NewID(), Name: "team-bot", Owner: meta.Owner{Kind: meta.OwnerTeam, ID: tm.Meta.ID}}}
	must(t, "upsert service account", f.stores.ServiceAccount.Upsert(ctx, bot))

	wantBlockers(t, f.deleteRow(t, "teams", tm.Meta.ID, false),
		wantGroup{"service-account", "metadata.owner.id", false, 1},
	)
	if err := f.stores.Team.Delete(ctx, tm.Meta.ID); err == nil {
		t.Fatal("store deleted a team that owns a service account")
	}
	if got, err := f.stores.ServiceAccount.Get(ctx, bot.Meta.ID); err != nil || got == nil || got.Spec.TeamID != tm.Meta.ID || got.Meta.Owner != bot.Meta.Owner {
		t.Fatalf("service account after refused deletes = %+v, %v", got, err)
	}

	must(t, "delete service account", f.stores.ServiceAccount.Delete(ctx, bot.Meta.ID))
	wantStatus(t, f.deleteRow(t, "teams", tm.Meta.ID, false), http.StatusNoContent)
}

// A key's row stays with its principal's owner: an update naming another project or team is refused, even from a caller who may create keys there, and the stored owner is kept.
func TestUpdateKey_OwnerStaysWithItsPrincipal(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	k := f.projectKey(t, ctx, "key-c")
	other := &project.Project{Meta: meta.Metadata{ID: meta.NewID(), Name: "other-project"}, Spec: project.Spec{TeamID: f.proj.Spec.TeamID}}
	other.StampOwner()
	must(t, "upsert project", f.stores.Project.Upsert(ctx, other))
	put := func(owner string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/keys/by-id/"+k.Meta.ID, strings.NewReader(`{"metadata":{"name":"key-c"`+owner+`},"spec":{"principal":{"kind":"serviceaccount","id":"`+f.account.Meta.ID+`"}}}`))
		req.Header.Set("Authorization", "Bearer test-admin-token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		return w
	}
	for name, owner := range map[string]string{
		"another project": `,"owner":{"kind":"project","id":"` + other.Meta.ID + `"}`,
		"the team":        `,"owner":{"kind":"team","id":"` + f.proj.Spec.TeamID + `"}`,
	} {
		if w := put(owner); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "a key is owned by its principal's scope") {
			t.Errorf("move to %s = %d %s, want 400", name, w.Code, w.Body)
		}
	}
	if got, err := f.stores.Key.Get(ctx, k.Meta.ID); err != nil || got.Meta.Owner != k.Meta.Owner {
		t.Fatalf("key after refused moves = %+v, %v; want owner %+v", got, err, k.Meta.Owner)
	}
	wantStatus(t, put(""), http.StatusOK)
}

func TestDeleteProject_RowsUnderItBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	f.policy(t, ctx, "project-policy", f.projectOwner())

	wantBlockers(t, f.deleteRow(t, "projects", f.proj.Meta.ID, false),
		wantGroup{"policy", "metadata.owner.id", false, 1},
		wantGroup{"service-account", "spec.projectId", false, 1},
	)

	empty := &project.Project{Meta: meta.Metadata{ID: meta.NewID(), Name: "empty-project"}, Spec: project.Spec{TeamID: f.proj.Spec.TeamID}}
	empty.StampOwner()
	must(t, "upsert project", f.stores.Project.Upsert(ctx, empty))
	wantStatus(t, f.deleteRow(t, "projects", empty.Meta.ID, false), http.StatusNoContent)
}

// A role binding can let go of a subject only while it names another; the service account's account goes with it, policy and all.
func TestDeleteServiceAccount_KeysAndBindingsBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	f.projectKey(t, ctx, "key-d")
	r := f.customRole(t, ctx, "indexer-role")
	sa := rolebinding.Subject{Kind: rolebinding.SubjectServiceAccount, ID: f.account.Meta.ID}
	f.roleBinding(t, ctx, "shared-grant", r.Meta.ID, f.projectOwner(),
		sa, rolebinding.Subject{Kind: rolebinding.SubjectUser, ID: f.alice.ID})
	f.namePolicy(t, ctx, f.policy(t, ctx, "bound", f.projectOwner()).Meta.ID, f.accountOf(t, ctx, f.account))

	wantBlockers(t, f.deleteRow(t, "service-accounts", f.account.Meta.ID, false),
		wantGroup{"key", "spec.principal.id", false, 1},
		wantGroup{"role-binding", "spec.subjects", true, 1},
	)
}

func TestDeleteGroup_BindingsNamingItBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	g := &group.Group{Meta: meta.Metadata{ID: meta.NewID(), Name: "data-science", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	must(t, "upsert group", f.stores.Group.Upsert(ctx, g))
	subject := rolebinding.Subject{Kind: rolebinding.SubjectGroup, Name: g.Meta.Name}
	f.roleBinding(t, ctx, "group-grant", f.customRole(t, ctx, "group-role").Meta.ID, f.projectOwner(), subject)

	wantBlockers(t, f.deleteRow(t, "groups", g.Meta.ID, false),
		wantGroup{"role-binding", "spec.subjects", false, 1},
	)

	unused := &group.Group{Meta: meta.Metadata{ID: meta.NewID(), Name: "unused-group", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	must(t, "upsert group", f.stores.Group.Upsert(ctx, unused))
	wantStatus(t, f.deleteRow(t, "groups", unused.Meta.ID, false), http.StatusNoContent)
}

func builtinRole(t *testing.T, ctx context.Context, f policyDeleteFixture, name string) *role.Role {
	t.Helper()
	roles, err := f.stores.Role.List(ctx)
	must(t, "list roles", err)
	for _, r := range roles {
		if r.Meta.Name == name {
			return r
		}
	}
	t.Fatalf("no built-in role %q", name)
	return nil
}

// The admin role is held by its admins, so it can't be deleted while any
// account carries it.
func TestDeleteRole_AdminRoleHeldByAUserBlocks(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	must(t, "seed roles", role.SeedBuiltins(ctx, f.stores.Role, nil, nil))
	root := &user.User{ID: meta.NewID(), Username: "root-" + meta.NewID()[:8], Roles: []string{user.RoleAdmin}}
	must(t, "upsert user", f.users.Upsert(ctx, root))

	body := wantBlockers(t, f.deleteRow(t, "roles", builtinRole(t, ctx, f, "admin").Meta.ID, false),
		wantGroup{"user", "roles", true, 1},
	)
	if items := body.Blockers[0].Items; len(items) != 1 || items[0].ID != root.ID {
		t.Fatalf("items = %+v, want the admin account", items)
	}
}

func TestDeleteRole_BindingsBlock(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	r := f.customRole(t, ctx, "release-manager")
	f.roleBinding(t, ctx, "releases", r.Meta.ID, f.projectOwner(), rolebinding.Subject{Kind: rolebinding.SubjectUser, ID: f.alice.ID})

	wantBlockers(t, f.deleteRow(t, "roles", r.Meta.ID, false),
		wantGroup{"role-binding", "spec.roleId", false, 1},
	)
}

// An unreferenced built-in role is the admin's to delete, and the next boot
// seeds it again.
func TestDeleteRole_UnreferencedBuiltinIsAdminOnlyAndReseeded(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	must(t, "seed roles", role.SeedBuiltins(ctx, f.stores.Role, nil, nil))
	viewer := builtinRole(t, ctx, f, "viewer")

	wantStatus(t, f.deleteRow(t, "roles", viewer.Meta.ID, true), http.StatusForbidden)
	wantStatus(t, f.deleteRow(t, "roles", viewer.Meta.ID, false), http.StatusNoContent)

	must(t, "reseed roles", role.SeedBuiltins(ctx, f.stores.Role, nil, nil))
	builtinRole(t, ctx, f, "viewer")
}

func TestDeleteBindings_Unreferenced(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	m := f.model(t, ctx, "bound-model", f.provider(t, ctx, "binding-vendor").Meta.ID)
	hb := f.hostBinding(t, ctx, "lone-binding", m.Meta.ID, "")
	rb := f.roleBinding(t, ctx, "lone-grant", f.customRole(t, ctx, "lone-role").Meta.ID, f.projectOwner(),
		rolebinding.Subject{Kind: rolebinding.SubjectUser, ID: f.alice.ID})

	wantStatus(t, f.deleteRow(t, "host-bindings", hb.Meta.ID, false), http.StatusNoContent)
	wantStatus(t, f.deleteRow(t, "role-bindings", rb.Meta.ID, false), http.StatusNoContent)
}
