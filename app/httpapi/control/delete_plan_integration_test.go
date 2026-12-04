//go:build integration

// delete_plan_integration_test.go plans and applies deletes through the real handlers against Postgres: what a delete takes along, changes and is blocked by, and that applying the plan deletes exactly that in one transaction.
// Run with: make test-integration.

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/budget"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

// planSummary is a plan reduced to what a case asserts: each row as kind:name, plus the field and what happens to it.
type planSummary struct {
	Deletes, Changes, Blocks                   []string
	DeletesHidden, ChangesHidden, BlocksHidden int
	Implicit                                   int
}

func summarize(p DeletePlan) planSummary {
	s := planSummary{DeletesHidden: p.DeletesHidden, ChangesHidden: p.ChangesHidden, BlocksHidden: p.BlocksHidden, Implicit: p.Implicit}
	for _, d := range p.Deletes {
		row := fmt.Sprintf("%s:%s via %s", d.Kind, d.Name, d.Via)
		if d.OtherScope {
			row += " (other scope)"
		}
		s.Deletes = append(s.Deletes, row)
	}
	for _, c := range p.Changes {
		s.Changes = append(s.Changes, fmt.Sprintf("%s:%s %s %s", c.Kind, c.Name, c.Field, c.Change))
	}
	for _, b := range p.Blocks {
		s.Blocks = append(s.Blocks, fmt.Sprintf("%s:%s %s %s -> %s:%s", b.Kind, b.Name, b.Field, b.Reason, b.Target.Kind, b.Target.Name))
	}
	for _, l := range [][]string{s.Deletes, s.Changes, s.Blocks} {
		slices.Sort(l)
	}
	return s
}

// send runs method on path as the admin token, or as alice when asAlice.
func (f policyDeleteFixture) send(t *testing.T, method, path string, asAlice bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if asAlice {
		req.Header.Set("X-Test-User", "alice")
	} else {
		req.Header.Set("Authorization", "Bearer test-admin-token")
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

// applyPlan posts fingerprint to the row's delete-plan route, as the admin token or as alice.
func (f policyDeleteFixture) applyPlan(t *testing.T, plural, id, fingerprint string, asAlice bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/"+plural+"/by-id/"+id+"/delete-plan", strings.NewReader(`{"fingerprint":"`+fingerprint+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if asAlice {
		req.Header.Set("X-Test-User", "alice")
	} else {
		req.Header.Set("Authorization", "Bearer test-admin-token")
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

func (f policyDeleteFixture) readPlan(t *testing.T, plural, id string, asAlice bool) (DeletePlan, string) {
	t.Helper()
	w := f.send(t, http.MethodGet, "/"+plural+"/by-id/"+id+"/delete-plan", asAlice)
	wantStatus(t, w, http.StatusOK)
	var p DeletePlan
	must(t, "decode the plan", json.Unmarshal(w.Body.Bytes(), &p))
	return p, w.Body.String()
}

// planRefusalOf decodes a 409 applying a plan answered, wanting code.
func planRefusalOf(t *testing.T, w *httptest.ResponseRecorder, code string) DeletePlan {
	t.Helper()
	wantStatus(t, w, http.StatusConflict)
	var body struct {
		Error struct{ Code string } `json:"error"`
		Plan  DeletePlan            `json:"plan"`
	}
	must(t, "decode the 409", json.Unmarshal(w.Body.Bytes(), &body))
	if body.Error.Code != code {
		t.Fatalf("error.code = %q, want %q: %s", body.Error.Code, code, w.Body.String())
	}
	return body.Plan
}

func (f policyDeleteFixture) providerAccount(t *testing.T, ctx context.Context, name string, owner meta.Owner) *account.Account {
	t.Helper()
	a := &account.Account{Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: owner}, Spec: account.Spec{HostID: f.host.Meta.ID}}
	must(t, "upsert account "+name, f.stores.Account.Upsert(ctx, a))
	return a
}

func (f policyDeleteFixture) budget(t *testing.T, ctx context.Context, name string, owner meta.Owner) *budget.Budget {
	t.Helper()
	b := &budget.Budget{Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: owner}, Spec: budget.Spec{AmountUSD: "10", Period: budget.PeriodMonth, Mode: budget.ModeHard}}
	must(t, "upsert budget "+name, f.stores.Budget.Upsert(ctx, b))
	return b
}

func (f policyDeleteFixture) accountName(t *testing.T, ctx context.Context, id string) string {
	t.Helper()
	a, err := f.stores.Account.Get(ctx, id)
	must(t, "get account", err)
	return a.Meta.Name
}

func TestDeletePlan(t *testing.T) {
	type target struct {
		plural, id string
		asAlice    bool
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary)
		// notNamed are names the answer must not carry.
		notNamed []string
	}{
		{
			name: "a service account takes its keys, listed, and its own account, implicit",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				f.projectKey(t, ctx, "plan-key-a")
				f.projectKey(t, ctx, "plan-key-b")
				f.namePolicy(t, ctx, f.policy(t, ctx, "sa-tier", f.projectOwner()).Meta.ID, f.accountOf(t, ctx, f.account))
				return target{"service-accounts", f.account.Meta.ID, false}, planSummary{
					Deletes:  []string{"key:plan-key-a via spec.principal.id", "key:plan-key-b via spec.principal.id"},
					Implicit: 1,
				}
			},
		},
		{
			name: "a project takes its service accounts and everything they hold",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				f.projectKey(t, ctx, "proj-key-a")
				pol := f.policy(t, ctx, "proj-policy", f.projectOwner())
				f.namePolicy(t, ctx, pol.Meta.ID, f.accountOf(t, ctx, f.account))
				_, err := f.stores.Account.EnsureManaged(ctx, account.ForProject(f.proj.Meta.ID, f.proj.Meta.Name, ""))
				must(t, "ensure the project's account", err)
				return target{"projects", f.proj.Meta.ID, false}, planSummary{
					Deletes: []string{
						"key:proj-key-a via metadata.owner.id",
						"policy:proj-policy via metadata.owner.id",
						"service-account:del-account via spec.projectId",
					},
					Implicit: 2,
				}
			},
		},
		{
			name: "a policy an account outside names blocks",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				pol := f.policy(t, ctx, "shared-tier", meta.Owner{Kind: meta.OwnerSystem})
				acct := f.accountOf(t, ctx, f.account)
				f.namePolicy(t, ctx, pol.Meta.ID, acct)
				return target{"policies", pol.Meta.ID, false}, planSummary{
					Blocks: []string{"account:" + f.accountName(t, ctx, acct) + " spec.policyId uses_policy -> policy:shared-tier"},
				}
			},
		},
		{
			name: "a budget a policy links blocks",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				bd := f.budget(t, ctx, "linked-budget", meta.Owner{Kind: meta.OwnerSystem})
				linking := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()}, Spec: policy.Spec{Budgets: []policy.BudgetLink{{BudgetID: bd.Meta.ID}}}}
				must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))
				return target{"budgets", bd.Meta.ID, false}, planSummary{
					Blocks: []string{"policy:linking spec.budgets[].budgetId links_budget -> budget:linked-budget"},
				}
			},
		},
		{
			name: "a rate limit a policy links blocks",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				rl := f.rateLimit(t, ctx, "linked-limit", meta.Owner{Kind: meta.OwnerSystem})
				linking := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()}, Spec: policy.Spec{RateLimits: []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}}}}
				must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))
				return target{"rate-limits", rl.Meta.ID, false}, planSummary{
					Blocks: []string{"policy:linking spec.rateLimits[].rateLimitId links_rate_limit -> rate-limit:linked-limit"},
				}
			},
		},
		{
			name: "a policy linking a deleted pool drops it",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "linked-pool", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: pool.Spec{HostID: f.host.Meta.ID}}
				must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
				linking := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "linking", Owner: f.projectOwner()}, Spec: policy.Spec{PoolIDs: []string{pl.Meta.ID}}}
				must(t, "upsert policy", f.stores.Policy.Upsert(ctx, linking))
				return target{"pools", pl.Meta.ID, false}, planSummary{
					Changes: []string{"policy:linking spec.poolIds drops_entry"},
				}
			},
		},
		{
			name: "a pool listing other accounts too drops the deleted one",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				gone := f.providerAccount(t, ctx, "gone-org", meta.Owner{Kind: meta.OwnerSystem})
				kept := f.providerAccount(t, ctx, "kept-org", meta.Owner{Kind: meta.OwnerSystem})
				pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "two-orgs", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: pool.Spec{HostID: f.host.Meta.ID, AccountIDs: []string{gone.Meta.ID, kept.Meta.ID}}}
				must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
				return target{"accounts", gone.Meta.ID, false}, planSummary{
					Changes: []string{"pool:two-orgs spec.accountIds drops_entry"},
				}
			},
		},
		{
			name: "an account takes its shares, another scope's, and the pools drawing on them drop them",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				src := f.providerAccount(t, ctx, "shared-org", meta.Owner{Kind: meta.OwnerSystem})
				team := meta.Owner{Kind: meta.OwnerTeam, ID: f.proj.Spec.TeamID}
				shared := &account.Account{Meta: meta.Metadata{ID: meta.NewID(), Name: "team-share", Owner: team}, Spec: account.Spec{HostID: f.host.Meta.ID, SourceAccountID: src.Meta.ID}}
				must(t, "upsert share", f.stores.Account.Upsert(ctx, shared))
				pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "team-pool", Owner: team}, Spec: pool.Spec{HostID: f.host.Meta.ID, AccountIDs: []string{shared.Meta.ID}}}
				must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
				return target{"accounts", src.Meta.ID, false}, planSummary{
					Deletes: []string{"account:" + shared.Meta.Name + " via spec.sourceAccountId (other scope)"},
					Changes: []string{"pool:team-pool spec.accountIds drops_entry"},
				}
			},
		},
		{
			name: "a role binding naming others too drops the subject; one naming only it blocks",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				second := f.secondAccount(t, ctx)
				sa := rolebinding.Subject{Kind: rolebinding.SubjectServiceAccount, ID: f.account.Meta.ID}
				other := rolebinding.Subject{Kind: rolebinding.SubjectServiceAccount, ID: second.Meta.ID}
				r := f.customRole(t, ctx, "plan-reader")
				f.roleBinding(t, ctx, "pair", r.Meta.ID, f.projectOwner(), sa, other)
				f.roleBinding(t, ctx, "sole", r.Meta.ID, f.projectOwner(), sa)
				return target{"service-accounts", f.account.Meta.ID, false}, planSummary{
					Changes: []string{"role-binding:pair spec.subjects drops_entry"},
					Blocks:  []string{"role-binding:sole spec.subjects last_entry -> service-account:del-account"},
				}
			},
		},
		{
			name: "a settings section naming a host key's secret blocks",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				hk := f.hostKey(t, ctx, "signing-key")
				_, err := f.stores.Settings.Upsert(ctx, "auth:tokens", json.RawMessage(
					`{"enabled":true,"defaultTTL":3600000000000,"maxTTL":86400000000000,"signingKey":{"kind":"stored","id":"`+hk.Meta.ID+`"}}`))
				must(t, "upsert auth:tokens", err)
				return target{"host-keys", hk.Meta.ID, false}, planSummary{
					Blocks: []string{"settings:auth:tokens signingKey names_secret -> host-key:signing-key"},
				}
			},
		},
		{
			name: "a block on a row the caller may not see is counted, not named",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				bd := f.budget(t, ctx, "alice-budget", meta.Owner{Kind: meta.OwnerUser, ID: f.alice.ID})
				hidden := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "hidden-capped", Owner: f.projectOwner()}, Spec: policy.Spec{Budgets: []policy.BudgetLink{{BudgetID: bd.Meta.ID}}}}
				must(t, "upsert policy", f.stores.Policy.Upsert(ctx, hidden))
				return target{"budgets", bd.Meta.ID, true}, planSummary{BlocksHidden: 1}
			},
			notNamed: []string{"hidden-capped"},
		},
		{
			name: "a pool the caller may not update blocks the account it lists",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				mine := f.providerAccount(t, ctx, "alice-org", meta.Owner{Kind: meta.OwnerUser, ID: f.alice.ID})
				theirs := f.providerAccount(t, ctx, "their-org", f.projectOwner())
				pl := &pool.Pool{Meta: meta.Metadata{ID: meta.NewID(), Name: "their-pool", Owner: f.projectOwner()}, Spec: pool.Spec{HostID: f.host.Meta.ID, AccountIDs: []string{mine.Meta.ID, theirs.Meta.ID}}}
				must(t, "upsert pool", f.stores.Pool.Upsert(ctx, pl))
				return target{"accounts", mine.Meta.ID, true}, planSummary{BlocksHidden: 1}
			},
			notNamed: []string{"their-pool"},
		},
		{
			name: "a row taken along whose own delete the caller may not make blocks",
			setup: func(t *testing.T, f policyDeleteFixture, ctx context.Context) (target, planSummary) {
				prov := f.provider(t, ctx, "plan-vendor")
				f.model(t, ctx, "plan-vendor-model", prov.Meta.ID)
				f.allowCatalogDeletes(t, ctx, "governance:provider")
				return target{"providers", prov.Meta.ID, false}, planSummary{
					Blocks: []string{"model:plan-vendor-model metadata.owner.id not_permitted -> provider:plan-vendor"},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ctx := newPolicyDeleteFixture(t)
			tg, want := tc.setup(t, f, ctx)
			plan, raw := f.readPlan(t, tg.plural, tg.id, tg.asAlice)
			if diff := cmp.Diff(want, summarize(plan)); diff != "" {
				t.Fatalf("plan (-want +got):\n%s\n%s", diff, raw)
			}
			for _, name := range tc.notNamed {
				if strings.Contains(raw, name) {
					t.Fatalf("the plan names %q, a row the caller may not see: %s", name, raw)
				}
			}
			again, _ := f.readPlan(t, tg.plural, tg.id, tg.asAlice)
			if again.Fingerprint != plan.Fingerprint {
				t.Fatalf("the same plan read twice answered %s then %s", plan.Fingerprint, again.Fingerprint)
			}
			del := f.applyPlan(t, tg.plural, tg.id, plan.Fingerprint, tg.asAlice)
			if len(plan.Blocks)+plan.BlocksHidden > 0 {
				got := planRefusalOf(t, del, "resource_in_use")
				if got.Fingerprint != plan.Fingerprint {
					t.Fatalf("the refusal's plan is %s, want the one read, %s", got.Fingerprint, plan.Fingerprint)
				}
				wantStatus(t, f.send(t, http.MethodGet, "/"+tg.plural+"/by-id/"+tg.id+"/delete-plan", tg.asAlice), http.StatusOK)
				return
			}
			wantStatus(t, del, http.StatusOK)
			wantStatus(t, f.send(t, http.MethodGet, "/"+tg.plural+"/by-id/"+tg.id+"/delete-plan", tg.asAlice), http.StatusNotFound)
		})
	}
}

// A plan read before another key was made no longer applies: the delete answers the fresh plan and deletes nothing; the fresh fingerprint applies it.
func TestDeletePlan_ChangedFingerprintRefuses(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	f.projectKey(t, ctx, "early-key-a")
	stale, _ := f.readPlan(t, "service-accounts", f.account.Meta.ID, false)
	f.projectKey(t, ctx, "late-key-b")

	fresh := planRefusalOf(t, f.applyPlan(t, "service-accounts", f.account.Meta.ID, stale.Fingerprint, false), codeDeletePlanChanged)
	if got := summarize(fresh).Deletes; !slices.Equal(got, []string{"key:early-key-a via spec.principal.id", "key:late-key-b via spec.principal.id"}) {
		t.Fatalf("fresh plan deletes %v, want both keys", got)
	}
	if sa, err := f.stores.ServiceAccount.Get(ctx, f.account.Meta.ID); err != nil || sa == nil {
		t.Fatalf("service account after the refused delete = %v (err %v), want it kept", sa, err)
	}
	w := f.applyPlan(t, "service-accounts", f.account.Meta.ID, fresh.Fingerprint, false)
	wantStatus(t, w, http.StatusOK)
	if sa, err := f.stores.ServiceAccount.Get(ctx, f.account.Meta.ID); err != nil || sa != nil {
		t.Fatalf("service account after the delete = %v (err %v), want it gone", sa, err)
	}
}

// Deleting a project by its plan deletes, in one transaction, its service account with the account and keys it holds, its own account, its policy, and edits the role binding outside that named the service account beside another; each row is audited under the project's delete.
func TestDeletePlan_AppliesARecursiveProjectDelete(t *testing.T) {
	f, ctx := newPolicyDeleteFixture(t)
	key := f.projectKey(t, ctx, "e2e-key-a")
	bd := f.budget(t, ctx, "e2e-budget", f.projectOwner())
	pol := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "e2e-policy", Owner: f.projectOwner()}, Spec: policy.Spec{Budgets: []policy.BudgetLink{{BudgetID: bd.Meta.ID}}}}
	must(t, "upsert policy", f.stores.Policy.Upsert(ctx, pol))
	saAccount := f.accountOf(t, ctx, f.account)
	f.namePolicy(t, ctx, pol.Meta.ID, saAccount)
	projAccount, err := f.stores.Account.EnsureManaged(ctx, account.ForProject(f.proj.Meta.ID, f.proj.Meta.Name, ""))
	must(t, "ensure the project's account", err)
	f.namePolicy(t, ctx, pol.Meta.ID, projAccount)
	elsewhere := meta.Owner{Kind: meta.OwnerTeam, ID: f.proj.Spec.TeamID}
	outsider := f.policy(t, ctx, "outside-policy", elsewhere)
	r := f.customRole(t, ctx, "e2e-reader")
	user := rolebinding.Subject{Kind: rolebinding.SubjectUser, ID: f.alice.ID}
	sa := rolebinding.Subject{Kind: rolebinding.SubjectServiceAccount, ID: f.account.Meta.ID}
	binding := f.roleBinding(t, ctx, "team-pair", r.Meta.ID, elsewhere, sa, user)

	plan, raw := f.readPlan(t, "projects", f.proj.Meta.ID, false)
	want := planSummary{
		Deletes: []string{
			"budget:e2e-budget via metadata.owner.id",
			"key:e2e-key-a via metadata.owner.id",
			"policy:e2e-policy via metadata.owner.id",
			"service-account:del-account via spec.projectId",
		},
		Changes:  []string{"role-binding:team-pair spec.subjects drops_entry"},
		Implicit: 2,
	}
	if diff := cmp.Diff(want, summarize(plan)); diff != "" {
		t.Fatalf("plan (-want +got):\n%s\n%s", diff, raw)
	}

	w := f.applyPlan(t, "projects", f.proj.Meta.ID, plan.Fingerprint, false)
	wantStatus(t, w, http.StatusOK)
	var applied DeletePlan
	must(t, "decode the applied plan", json.Unmarshal(w.Body.Bytes(), &applied))
	if applied.Fingerprint != plan.Fingerprint {
		t.Fatalf("applied plan %s, want %s", applied.Fingerprint, plan.Fingerprint)
	}

	for _, gone := range []struct {
		what string
		get  func() (bool, error)
	}{
		{"project", func() (bool, error) { v, err := f.stores.Project.Get(ctx, f.proj.Meta.ID); return v != nil, err }},
		{"service account", func() (bool, error) {
			v, err := f.stores.ServiceAccount.Get(ctx, f.account.Meta.ID)
			return v != nil, err
		}},
		{"key", func() (bool, error) { v, err := f.stores.Key.Get(ctx, key.Meta.ID); return v != nil, err }},
		{"policy", func() (bool, error) { v, err := f.stores.Policy.Get(ctx, pol.Meta.ID); return v != nil, err }},
		{"budget", func() (bool, error) { v, err := f.stores.Budget.Get(ctx, bd.Meta.ID); return v != nil, err }},
		{"service account's account", func() (bool, error) { v, err := f.stores.Account.Get(ctx, saAccount); return v != nil, err }},
		{"project's account", func() (bool, error) { v, err := f.stores.Account.Get(ctx, projAccount); return v != nil, err }},
	} {
		if there, err := gone.get(); err != nil || there {
			t.Errorf("%s is still stored (err %v)", gone.what, err)
		}
	}
	if !f.policyExists(t, ctx, outsider.Meta.ID) {
		t.Error("the policy outside the project was deleted")
	}
	rb, err := f.stores.RoleBinding.Get(ctx, binding.Meta.ID)
	must(t, "get role binding", err)
	if rb == nil || len(rb.Spec.Subjects) != 1 || rb.Spec.Subjects[0].Key() != user.Key() {
		t.Fatalf("role binding after the delete = %+v, want only the user left", rb)
	}

	f.emitter.Close()
	var got []string
	for _, ev := range f.sink.all() {
		if ev.Request.Method != http.MethodPost {
			continue
		}
		if ev.Request.Path != "/projects/by-id/"+f.proj.Meta.ID+"/delete-plan" {
			t.Errorf("audit row %s %s names request %s, want the project's delete plan", ev.Action, ev.Resource.Name, ev.Request.Path)
		}
		got = append(got, ev.Action+" "+ev.Resource.Kind)
	}
	slices.Sort(got)
	wantRows := []string{
		"accounts.delete account", "accounts.delete account",
		"budgets.delete budget", "keys.delete key", "policies.delete policy",
		"projects.delete project", "role-bindings.update role-binding", "service-accounts.delete service-account",
	}
	if !slices.Equal(got, wantRows) {
		t.Fatalf("audit rows = %v, want %v", got, wantRows)
	}
}
