// Package relationship identifies policy links and binding subjects for
// validation and reverse scans. Visibility and delete decisions stay with callers.
package relationship

import (
	"iter"

	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
)

type PolicyField string

const (
	Pools      PolicyField = "spec.poolIds"
	RateLimits PolicyField = "spec.rateLimits[].rateLimitId"
	Budgets    PolicyField = "spec.budgets[].budgetId"
)

// IDs preserves validation order and lets reverse scans stop at the first match.
func (f PolicyField) IDs(p *policy.Policy) iter.Seq[string] {
	return func(yield func(string) bool) {
		switch f {
		case Pools:
			for _, id := range p.Spec.PoolIDs {
				if !yield(id) {
					return
				}
			}
		case RateLimits:
			for _, l := range p.Spec.RateLimits {
				if !yield(l.RateLimitID) {
					return
				}
			}
		case Budgets:
			for _, b := range p.Spec.Budgets {
				if !yield(b.BudgetID) {
					return
				}
			}
		}
	}
}

func MatchesSubject(want rolebinding.Subject) func(rolebinding.Subject) bool {
	key := want.Key()
	return func(s rolebinding.Subject) bool { return s.Key() == key }
}
