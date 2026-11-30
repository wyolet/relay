// Scope rules for the policy an account names: a policy of the account owner's scope, an ancestor of it, the organization, a host, or a user who may update accounts there, whose linked pools that scope may use.

package refcheck

import (
	"context"
	"net/http"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

// AccountPolicy checks the policy a names, in the scope of a's owner.
func (c Checker) AccountPolicy(ctx context.Context, a *account.Account) error {
	return c.BindablePolicy(ctx, a.Spec.PolicyID, a.Meta.Owner.AsGlobalScope())
}

// AccountPolicyChange checks the policy next names when the write picks it: on create (prev nil), or when the policy or the owner changes. An edit that keeps both leaves the policy as it was.
func (c Checker) AccountPolicyChange(ctx context.Context, prev, next *account.Account) error {
	if prev != nil && prev.Spec.PolicyID == next.Spec.PolicyID && prev.Meta.Owner == next.Meta.Owner {
		return nil
	}
	return c.AccountPolicy(ctx, next)
}

// BindablePolicy checks the policy an account owned by scope names. A host's tier preset is shared like an organization policy (a team puts the provider's tier on its own account). A personal policy goes on its owner's own accounts, or on accounts of a team or project where its owner may update accounts.
func (c Checker) BindablePolicy(ctx context.Context, policyID string, scope meta.Owner) error {
	if policyID == "" || c.Rows.Policy == nil {
		return nil
	}
	p := c.Rows.Policy(ctx, policyID)
	if p == nil {
		return badRequest("policy %q does not exist", policyID)
	}
	return c.policyBindable(ctx, p, scope)
}

func (c Checker) policyBindable(ctx context.Context, p *policy.Policy, scope meta.Owner) error {
	if !c.sees(ctx, "policy", p.Meta) {
		return notVisible("policy", p.Meta.ID)
	}
	switch {
	case p.Meta.Owner.Kind == meta.OwnerUser:
		if err := c.personalPolicyBindableIn(ctx, p, scope); err != nil {
			return err
		}
	case p.Meta.Owner.Kind != meta.OwnerHost && !c.containsScope(ctx, p.Meta.Owner, scope):
		return badRequest("an account of %s cannot use %s: %s account can use policies of %s, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in %s, or move this one there.",
			c.scopeText(ctx, scope), c.rowText(ctx, "policy", p.Meta), scopeArticle(scope), reachText(scope), homeText(scope))
	}
	return c.linksUsableIn(ctx, p, scope)
}

// personalPolicyBindableIn refuses a user's policy on an account outside what that user controls: their own accounts, or a team or project where they may update accounts. Without a permission lookup (a loader running as the deployment) a team or project may use it; the plans re-check.
func (c Checker) personalPolicyBindableIn(ctx context.Context, p *policy.Policy, scope meta.Owner) error {
	owner := p.Meta.Owner
	switch scope.Kind {
	case meta.OwnerUser:
		if scope.ID == owner.ID {
			return nil
		}
	case meta.OwnerTeam, meta.OwnerProject:
		if c.Rows.UserMayUpdateAccountsIn == nil {
			return nil
		}
		ok, err := c.Rows.UserMayUpdateAccountsIn(ctx, owner.ID, scope)
		if err != nil {
			return &Error{Status: http.StatusInternalServerError, Msg: err.Error(), Err: err}
		}
		if ok {
			return nil
		}
		return badRequest("%s cannot govern accounts of %s: %s may not update accounts there. Use a policy of %s instead.",
			c.rowText(ctx, "policy", p.Meta), c.scopeText(ctx, scope), c.userSubject(ctx, owner.ID), reachText(scope))
	}
	return badRequest("an account of %s cannot use %s: a personal policy governs its owner's own accounts, or accounts of a team or project where its owner may update accounts. Use a policy of %s instead.",
		c.scopeText(ctx, scope), c.rowText(ctx, "policy", p.Meta), reachText(scope))
}

// linksUsableIn refuses a policy linking a pool, or a pool holding a credential or drawing on an account, that scope may not use: naming the policy would hand the scope's accounts another scope's credentials. A missing link is left to the plan, where it narrows.
func (c Checker) linksUsableIn(ctx context.Context, p *policy.Policy, scope meta.Owner) error {
	if c.Rows.Pool == nil {
		return nil
	}
	for _, id := range p.Spec.PoolIDs {
		pl := c.Rows.Pool(ctx, id)
		if pl == nil {
			continue
		}
		poolText := c.rowText(ctx, "pool", pl.Meta)
		if !c.containsScope(ctx, pl.Meta.Owner, scope) {
			return badRequest("policy %q uses %s; an account of %s can use pools of %s. Create the pool in %s, or move this one there.",
				label(p.Meta), poolText, c.scopeText(ctx, scope), reachText(scope), homeText(scope))
		}
		if c.Rows.Account != nil {
			for _, aid := range pl.Spec.AccountIDs {
				a := c.Rows.Account(ctx, aid)
				if a != nil && !c.containsScope(ctx, a.Meta.Owner, scope) {
					return badRequest("policy %q uses %s, which draws on %s; an account of %s can draw on accounts of %s. Take the account out of the pool, or share it with %s.",
						label(p.Meta), poolText, c.rowText(ctx, "account", a.Meta), c.scopeText(ctx, scope), reachText(scope), c.scopeText(ctx, scope))
				}
			}
		}
		if c.Rows.HostKey == nil {
			continue
		}
		for _, kid := range pl.Spec.CredentialIDs {
			k := c.Rows.HostKey(ctx, kid)
			if k != nil && !c.containsScope(ctx, k.Meta.Owner, scope) {
				return badRequest("policy %q uses %s, which holds %s; an account of %s can use host keys of %s. Take the key out of the pool, or move it to %s.",
					label(p.Meta), poolText, c.rowText(ctx, "host-key", k.Meta), c.scopeText(ctx, scope), reachText(scope), homeText(scope))
			}
		}
	}
	return nil
}

// linksOnPolicy checks the accounts already naming p against its links, so a policy in use cannot gain a pool those accounts' scopes may not use.
func (c Checker) linksOnPolicy(ctx context.Context, p *policy.Policy) error {
	if c.Rows.AccountsWithPolicy == nil || p.Meta.ID == "" || len(p.Spec.PoolIDs) == 0 {
		return nil
	}
	accounts, err := c.Rows.AccountsWithPolicy(ctx, p.Meta.ID)
	if err != nil {
		return &Error{Status: http.StatusInternalServerError, Msg: err.Error(), Err: err}
	}
	scopes := map[meta.Owner]bool{}
	for _, a := range accounts {
		scope := a.Meta.Owner.AsGlobalScope()
		if scopes[scope] {
			continue
		}
		scopes[scope] = true
		if err := c.linksUsableIn(ctx, p, scope); err != nil {
			return err
		}
	}
	return nil
}

// containsScope reports whether scope outer holds scope inner: the same scope, the system above everything, or a team above its projects. Without a project lookup a team is taken to hold every project.
func (c Checker) containsScope(ctx context.Context, outer, inner meta.Owner) bool {
	if c.Rows.Project == nil && outer.Kind == meta.OwnerTeam && inner.Kind == meta.OwnerProject {
		return true
	}
	return outer.Holds(inner, func(projectID string) (string, bool) {
		if p := c.Rows.Project(ctx, projectID); p != nil {
			return p.Spec.TeamID, true
		}
		return "", false
	})
}
