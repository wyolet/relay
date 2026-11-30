package apply

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

// DetachedLinks lists the policies a prune takes a link from. The prune is
// allowed only where the policy narrows: it keeps a pruned pool's id and
// reaches nothing through it.
type DetachedLinks struct {
	// Field is the policy field that loses the link.
	Field string `json:"field" doc:"The policy field that loses the link, such as spec.pools."`
	// Policies names the policies the caller may see.
	Policies []string `json:"policies,omitempty" doc:"Slugs of the affected policies the caller may see."`
	// Hidden counts the policies the caller may not see.
	Hidden int `json:"hidden,omitempty" doc:"Affected policies the caller may not see."`
}

// DetachedPolicy is a policy a delete takes a link from, visible or not, so
// the change to it is audited as the control API's delete audits it.
type DetachedPolicy struct {
	ID    string
	Name  string
	Owner meta.Owner
	// Field is the policy field that loses the link, in the audit vocabulary.
	Field string
}

// DetachedPolicies lists every policy the entry's delete takes a link from.
func (e Entry) DetachedPolicies() []DetachedPolicy { return e.detachedFrom }

// linkedBy maps a prunable kind to the policy field linking it (in the
// manifest and in the audit vocabulary), the test for whether a policy
// links an id, and whether a policy that stays linking it refuses the prune:
// losing a rate limit or budget would lift the policy's cap.
var linkedBy = map[string]struct {
	field      string
	auditField string
	links      func(p *policy.Policy, id string) bool
	refuses    bool
}{
	"Pool":   {"spec.pools", "spec.poolIds", func(p *policy.Policy, id string) bool { return slices.Contains(p.Spec.PoolIDs, id) }, false},
	"Budget": {"spec.budgets", "spec.budgets[].budgetId", func(p *policy.Policy, id string) bool { return slices.Contains(p.BudgetIDs(), id) }, true},
	"RateLimit": {"spec.rateLimits", "spec.rateLimits[].rateLimitId", func(p *policy.Policy, id string) bool {
		return slices.ContainsFunc(p.Spec.RateLimits, func(l policy.RateLimitLink) bool { return l.RateLimitID == id })
	}, true},
}

// checkPrunedLinks settles every planned delete of a linked kind against the
// policies as they stand after this run: the bundle's version of a declared
// policy, the stored one otherwise, and none for a pruned one. A rate limit or
// budget such a policy still links refuses the run; a pool fills Detached.
func (b *builder) checkPrunedLinks(ctx context.Context) error {
	pruned := map[string]bool{}
	for _, group := range b.deletes {
		for _, e := range group {
			if e.Kind == "Policy" {
				pruned[e.ID] = true
			}
		}
	}
	var after []*policy.Policy
	for _, stored := range b.rows.Policies {
		id := stored.Meta.ID
		if pruned[id] {
			continue
		}
		if p, ok := b.declared[id].(*policy.Policy); ok {
			after = append(after, p)
			continue
		}
		after = append(after, stored)
	}
	for id, row := range b.declared {
		if p, ok := row.(*policy.Policy); ok && !slices.ContainsFunc(after, func(q *policy.Policy) bool { return q.Meta.ID == id }) {
			after = append(after, p)
		}
	}

	for _, group := range b.deletes {
		for i := range group {
			e := &group[i]
			link, ok := linkedBy[e.Kind]
			if !ok {
				continue
			}
			d := &DetachedLinks{Field: link.field}
			var from []DetachedPolicy
			for _, p := range after {
				if !link.links(p, e.ID) {
					continue
				}
				from = append(from, DetachedPolicy{ID: p.Meta.ID, Name: p.Meta.Name, Owner: p.Meta.Owner, Field: link.auditField})
				if b.visible(ctx, "Policy", p.Meta.ID, p.Meta.Owner) {
					d.Policies = append(d.Policies, p.Meta.Name)
				} else {
					d.Hidden++
				}
			}
			if len(from) == 0 {
				continue
			}
			sort.Strings(d.Policies)
			if link.refuses {
				return &InvalidError{Kind: e.Kind, Name: e.Name, Err: linkedCapError(d)}
			}
			e.detachedFrom = from
			e.Detached = d
		}
	}
	return nil
}

// linkedCapError refuses pruning a rate limit or budget that policies staying after the run still link, as the control API's delete refuses it.
func linkedCapError(d *DetachedLinks) error {
	named := make([]string, len(d.Policies))
	for i, n := range d.Policies {
		named[i] = "Policy/" + n
	}
	who := strings.Join(named, ", ")
	switch {
	case len(named) == 0:
		who = fmt.Sprintf("%d policy(ies) you may not see", d.Hidden)
	case d.Hidden > 0:
		who += fmt.Sprintf(" and %d more", d.Hidden)
	}
	return &refcheck.Error{
		Status: http.StatusConflict, Code: refcheck.CodeInUse,
		Msg: fmt.Sprintf("still linked by %s in %s: remove the link from the policy, or prune the policy, first", who, d.Field),
	}
}
