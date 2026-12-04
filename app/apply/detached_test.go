package apply

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/wyolet/relay/app/budget"
	apppool "github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

// linkedRows holds a system policy linking a pool, a rate limit and a
// budget, each user-owned and labelled for the prune.
func linkedRows() (*Rows, *policy.Policy) {
	owner := meta.Owner{Kind: meta.OwnerUser, ID: meta.NewID()}
	row := func(name string) meta.Metadata {
		return meta.Metadata{ID: meta.NewID(), Name: name, Owner: owner, Labels: pruneLabels}
	}
	pl := &apppool.Pool{Meta: row("pool")}
	rl := &ratelimit.RateLimit{Meta: row("limit")}
	bd := &budget.Budget{Meta: row("cap")}
	pol := &policy.Policy{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "team-gate", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: policy.Spec{
			PoolIDs:    []string{pl.Meta.ID},
			RateLimits: []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}}, Budgets: []policy.BudgetLink{{BudgetID: bd.Meta.ID}},
		},
	}
	return &Rows{
		Pools: []*apppool.Pool{pl}, RateLimits: []*ratelimit.RateLimit{rl},
		Budgets: []*budget.Budget{bd}, Policies: []*policy.Policy{pol},
	}, pol
}

// Pruning a pool a policy links is allowed: the policy narrows. The plan
// names the policy and the field that loses the link, like the API's delete
// answer, and the entry keeps the policy in the field vocabulary the delete
// is audited with.
func TestPruneReportsThePoliciesThatLoseAPool(t *testing.T) {
	rows, pol := linkedRows()
	pol.Spec.RateLimits, pol.Spec.Budgets = nil, nil
	b := pruneAll(rows)
	if err := b.run(context.Background(), nil); err != nil {
		t.Fatalf("plan: %v", err)
	}
	type report struct {
		Kind     string
		Detached *DetachedLinks
		Audit    []DetachedPolicy
	}
	want := []report{
		{"Pool", &DetachedLinks{Field: "spec.pools", Policies: []string{"team-gate"}}, []DetachedPolicy{{ID: pol.Meta.ID, Name: "team-gate", Owner: pol.Meta.Owner, Field: "spec.poolIds"}}},
		{"Budget", nil, nil},
		{"RateLimit", nil, nil},
	}
	var got []report
	for _, e := range b.entries {
		if e.Action != ActionDelete {
			t.Fatalf("entry %s %q = %s, want a delete", e.Kind, e.Name, e.Action)
		}
		got = append(got, report{e.Kind, e.Detached, e.DetachedPolicies()})
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("deletes (-want +got):\n%s", diff)
	}
}

// Pruning a rate limit or budget a policy that stays still links is refused
// before anything is planned, naming the policy and the field, as the
// control API's delete refuses it: losing the link would lift the cap.
func TestPruneRefusesACapAPolicyStillLinks(t *testing.T) {
	for _, tc := range []struct{ kind, name, field string }{
		{"RateLimit", "limit", "spec.rateLimits"},
		{"Budget", "cap", "spec.budgets"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			rows, pol := linkedRows()
			pol.Spec.PoolIDs = nil
			if tc.kind == "RateLimit" {
				pol.Spec.Budgets = nil
			} else {
				pol.Spec.RateLimits = nil
			}
			b := pruneAll(rows)
			err := b.run(context.Background(), nil)
			var invalid *InvalidError
			var re *refcheck.Error
			if !errors.As(err, &invalid) || invalid.Kind != tc.kind || invalid.Name != tc.name ||
				!errors.As(err, &re) || re.Code != refcheck.CodeInUse {
				t.Fatalf("err = %v, want %s/%s refused with %s", err, tc.kind, tc.name, refcheck.CodeInUse)
			}
			if msg := err.Error(); !strings.Contains(msg, "Policy/team-gate") || !strings.Contains(msg, tc.field) {
				t.Fatalf("err = %q, want it to name Policy/team-gate and %s", msg, tc.field)
			}
			if len(b.entries) != 0 {
				t.Fatalf("a refused prune planned %d entries", len(b.entries))
			}
		})
	}
}

// A policy the same bundle rewrites without the links loses nothing to the
// prune, so every row goes and nothing is reported.
func TestPruneReportsAgainstThePolicyTheBundleDeclares(t *testing.T) {
	rows, pol := linkedRows()
	b := pruneAll(rows)
	doc := "kind: Policy\nmetadata: {name: " + pol.Meta.Name + ", owner: {kind: system}}\nspec: {}\n"
	if err := b.run(context.Background(), userDocs(t, docHeader+doc)); err != nil {
		t.Fatalf("plan: %v", err)
	}
	var deletes []string
	for _, e := range b.entries {
		if e.Action != ActionDelete {
			continue
		}
		deletes = append(deletes, e.Kind)
		if e.Detached != nil || e.DetachedPolicies() != nil {
			t.Errorf("%s %s reported %+v though the declared policy no longer links it", e.Kind, e.Name, e.Detached)
		}
	}
	if want := []string{"Pool", "Budget", "RateLimit"}; !slices.Equal(deletes, want) {
		t.Fatalf("deletes = %v, want %v", deletes, want)
	}
}

// A policy the same run prunes no longer links anything, so its caps go with it.
func TestPruneTakesCapsWithThePrunedPolicy(t *testing.T) {
	rows, pol := linkedRows()
	pol.Meta.Owner, pol.Meta.Labels = rows.Budgets[0].Meta.Owner, pruneLabels
	b := pruneAll(rows)
	if err := b.run(context.Background(), nil); err != nil {
		t.Fatalf("plan: %v", err)
	}
	var deletes []string
	for _, e := range b.entries {
		if e.Action == ActionDelete {
			deletes = append(deletes, e.Kind)
		}
	}
	slices.Sort(deletes)
	if want := []string{"Budget", "Policy", "Pool", "RateLimit"}; !slices.Equal(deletes, want) {
		t.Fatalf("deletes = %v, want %v", deletes, want)
	}
}
