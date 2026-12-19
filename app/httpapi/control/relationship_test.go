package control

import (
	"context"
	"slices"
	"testing"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/internal/relationship"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

func TestReferenceTargets(t *testing.T) {
	if len(referenceKinds) != len(referencedPlurals) {
		t.Fatal("references and detach routes disagree with scans")
	}
	for _, plural := range referencedPlurals {
		kind := authz.Singular(plural)
		if referenceKinds[kind].blocking == nil || planKinds[kind].read == nil || planKinds[kind].remove == nil {
			t.Errorf("%s lacks a scan, target lookup, or delete", plural)
		}
	}
}

func TestPolicyLinkParity(t *testing.T) {
	p := &policy.Policy{Spec: policy.Spec{
		PoolIDs:    []string{"pool"},
		RateLimits: []policy.RateLimitLink{{RateLimitID: "limit"}},
		Budgets:    []policy.BudgetLink{{BudgetID: "budget"}},
	}}
	held := refcheck.PolicyLinks(p)
	for _, tc := range []struct {
		field   relationship.PolicyField
		id, via string
		want    refRule
	}{
		{relationship.Pools, "pool", "spec.poolIds", refRule{effect: effectDropsEntry}},
		{relationship.RateLimits, "limit", "spec.rateLimits[].rateLimitId", refRule{effect: effectBlocks, reason: blockLinksRateLimit}},
		{relationship.Budgets, "budget", "spec.budgets[].budgetId", refRule{effect: effectBlocks, reason: blockLinksBudget}},
	} {
		for id := range held {
			rows := policyReferences([]*policy.Policy{p}, tc.field, id)
			if id != tc.id {
				if len(rows) != 0 {
					t.Errorf("%s matched %s", tc.field, id)
				}
				continue
			}
			if len(rows) != 1 || rows[0].Via != tc.via {
				t.Fatalf("%s scan: %+v", id, rows)
			}
			rule := ruleFor(&planNode{}, rows[0])
			if rule != tc.want {
				t.Errorf("%s plan: %+v", id, rule)
			}
		}
		if !held[tc.id] {
			t.Errorf("refcheck lost %s", tc.id)
		}
	}
}

func TestBindingSubjectParity(t *testing.T) {
	group := rolebinding.Subject{Kind: rolebinding.SubjectGroup, Name: "same"}
	sa := rolebinding.Subject{Kind: rolebinding.SubjectServiceAccount, ID: "same"}
	user := rolebinding.Subject{Kind: rolebinding.SubjectUser, ID: "same"}
	for _, tc := range []struct {
		target  detachTarget
		subject rolebinding.Subject
	}{
		{detachTarget{kind: "group", id: "group-id", name: "same"}, group},
		{detachTarget{kind: "service-account", id: "same", name: "sa-name"}, sa},
	} {
		target := tc.target
		planner := deletePlanner{nodes: map[planKey]*planNode{{target.kind, target.id}: {m: &meta.Metadata{Name: target.name}}}}
		for _, gone := range []goneRows{target.gone(), planner.gone()} {
			for _, s := range []rolebinding.Subject{group, sa, user} {
				scan := relationship.MatchesSubject(bindingSubject(target.kind, target.id, target.name))(s)
				if scan != (s == tc.subject) || gone.subject(s) != scan {
					t.Errorf("%s mismatched %+v", target.kind, s)
				}
			}
			last := []rolebinding.Subject{tc.subject}
			if dropKeepingOne(&last, gone.subject) {
				t.Error("dropped last subject")
			}
			both := []rolebinding.Subject{tc.subject, user}
			if !dropKeepingOne(&both, gone.subject) || !slices.Equal(both, []rolebinding.Subject{user}) {
				t.Errorf("remaining subjects: %+v", both)
			}
		}
	}
}

func TestReferenceScanBoundaries(t *testing.T) {
	scan := func(_ context.Context, _ Deps, id string) ([]referenceItem, error) {
		return []referenceItem{{ID: id}}, nil
	}
	items, err := (referenceKind{blocking: scan, dropped: scan}).all(t.Context(), Deps{}, "id")
	if err != nil || len(items) != 2 || !items[0].Blocks || items[1].Blocks {
		t.Fatalf("combined scan: %+v, %v", items, err)
	}
	for _, kind := range []string{"team", "project", "service-account"} {
		if scansFor(kind, "id").dropped == nil || referenceKinds[kind].dropped != nil {
			t.Errorf("%s: indirect pool links should be walked only through shares", kind)
		}
	}
}
