// An account names a policy its owner's scope may use, whose links reach only pools and credentials that scope may use: the rules app/refcheck enforces on save. The plan holds to them as well, so a row written around the save check (or left behind when an account's owner moved) is ignored or narrowed for that account rather than applied.

package plan

import (
	"fmt"
	"slices"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/engine"
	"github.com/wyolet/relay/pkg/meta"
)

// policyUsable reports whether acc's owner may use the policy it names, filing an issue on the account when not: the policy's scope must hold the account's, unless the policy is a host's tier preset or a personal policy its owner may put there. A missing policy is accountRung's to report.
func (c *controllers) policyUsable(tx *engine.Txn, acc *account.Account) bool {
	p := engine.Get[policy.Policy](tx, acc.Spec.PolicyID)
	if p == nil {
		return true
	}
	scope := acc.Meta.Owner.AsGlobalScope()
	switch {
	case p.Meta.Owner.Kind == meta.OwnerHost:
		return true
	case p.Meta.Owner.Kind == meta.OwnerUser:
		why := c.personalPolicyRefusal(tx, p, scope)
		if why == "" {
			return true
		}
		tx.Issue(engine.Issue{
			Severity: engine.SeverityError, Code: IssuePolicyNotBindable, Source: engine.Ref{Kind: KindAccount, ID: acc.Meta.ID}, Target: engine.Ref{Kind: KindPolicy, ID: p.Meta.ID}, Field: "spec.policyId",
			Message: fmt.Sprintf("policy %s is owned by %s, %s; the account's policy is ignored", p.Meta.Name, ownerKey(p.Meta.Owner), why),
		})
		return false
	case scopeHolds(tx, p.Meta.Owner, scope):
		return true
	}
	tx.Issue(engine.Issue{
		Severity: engine.SeverityError, Code: IssuePolicyOutOfScope, Source: engine.Ref{Kind: KindAccount, ID: acc.Meta.ID}, Target: engine.Ref{Kind: KindPolicy, ID: p.Meta.ID}, Field: "spec.policyId",
		Message: fmt.Sprintf("account %s is owned by %s, outside the scope of policy %s (%s); the account's policy is ignored", acc.Meta.Name, ownerKey(acc.Meta.Owner), p.Meta.Name, ownerKey(p.Meta.Owner)),
	})
	return false
}

// scopeHolds reports whether scope outer holds inner: the system holds everything, a scope itself, a team its projects.
func scopeHolds[R *engine.Txn | *engine.View](r R, outer, inner meta.Owner) bool {
	return outer.Holds(inner, func(projectID string) (string, bool) {
		if p := engine.Get[project.Project](r, projectID); p != nil {
			return p.Spec.TeamID, true
		}
		return "", false
	})
}

// unusableLinks returns the ids of the pools p links, and of the credentials and accounts inside them, that acc's scope cannot use, sorted, and files an issue on the account for each. The save check refuses such a policy; a row written around it narrows instead of reaching another scope's credentials.
func unusableLinks(tx *engine.Txn, p *policy.Policy, acc *account.Account) []string {
	scope := acc.Meta.Owner
	return unusableIDs(tx, p, scope, func(kind engine.Kind, id string, owner meta.Owner) {
		tx.Issue(engine.Issue{
			Severity: engine.SeverityError, Code: IssueLinkOutOfScope, Source: engine.Ref{Kind: KindAccount, ID: acc.Meta.ID}, Target: engine.Ref{Kind: kind, ID: id}, Field: "spec.policyId",
			Message: fmt.Sprintf("policy %s links %s %s owned by %s, which %s cannot use; the link is ignored for it", p.Meta.Name, kind, id, ownerKey(owner), ownerKey(scope)),
		})
	})
}

// unusableIDs returns the ids of the pools p links, and of the credentials and accounts inside them, that scope cannot use, sorted, calling refuse for each.
func unusableIDs[R *engine.Txn | *engine.View](r R, p *policy.Policy, scope meta.Owner, refuse func(kind engine.Kind, id string, owner meta.Owner)) []string {
	var out []string
	drop := func(kind engine.Kind, id string, owner meta.Owner) {
		out = append(out, id)
		refuse(kind, id, owner)
	}
	for _, id := range p.Spec.PoolIDs {
		pl := engine.Get[pool.Pool](r, id)
		switch {
		case pl == nil:
		case !scopeHolds(r, pl.Meta.Owner, scope):
			drop(KindPool, id, pl.Meta.Owner)
		default:
			for _, aid := range pl.Spec.AccountIDs {
				if a := engine.Get[account.Account](r, aid); a != nil && !scopeHolds(r, a.Meta.Owner, scope) {
					drop(KindAccount, aid, a.Meta.Owner)
				}
			}
			for _, cid := range pl.Spec.CredentialIDs {
				if k := engine.Get[hostkey.HostKey](r, cid); k != nil && !scopeHolds(r, k.Meta.Owner, scope) {
					drop(KindCredential, cid, k.Meta.Owner)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func ownerKey(o meta.Owner) string {
	if o.ID == "" {
		return string(o.Kind)
	}
	return string(o.Kind) + ":" + o.ID
}
