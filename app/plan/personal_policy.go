// A personal policy governs its owner's own accounts, or accounts of a team or project where the owner may update accounts, the rule app/refcheck enforces on save. The plan holds to it as well, so an account whose policy's owner lost that permission (a role binding revoked) has its policy ignored rather than applied. The permission is decided by the RBAC authorizer over the roles, role bindings and groups the engine holds, so a change to them re-folds the rungs that asked.

package plan

import (
	"context"
	"slices"

	"github.com/wyolet/relay/app/actor"
	"github.com/wyolet/relay/app/authz"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/engine"
	"github.com/wyolet/relay/pkg/meta"
)

// personalPolicyRefusal says why an account owned by scope may not use the personal policy p, "" when it may.
func (c *controllers) personalPolicyRefusal(tx *engine.Txn, p *policy.Policy, scope meta.Owner) string {
	switch scope.Kind {
	case meta.OwnerUser:
		if scope.ID == p.Meta.Owner.ID {
			return ""
		}
	case meta.OwnerTeam, meta.OwnerProject:
		if !c.rbac || mayUpdateAccountsIn(tx, p.Meta.Owner.ID, scope) {
			return ""
		}
		return "who may not update accounts in " + ownerKey(scope)
	}
	return "and only that user's accounts, or a team's or project's they manage, use it, not " + ownerKey(scope)
}

// mayUpdateAccountsIn asks the RBAC authorizer, as user userID, whether they may update an account owned by scope. Any refusal, including a missing user, counts as no.
func mayUpdateAccountsIn(tx *engine.Txn, userID string, scope meta.Owner) bool {
	u := engine.Get[user.User](tx, userID)
	if u == nil {
		return false
	}
	rows := &rbacRows{tx: tx}
	a := &actor.Actor{UserID: u.ID, Username: u.Username, Roles: u.Roles, Subjects: appcatalog.UserSubjects(u.ID, rows.groupsOf(u.ID), nil)}
	ctx := actor.WithActor(context.Background(), a)
	return authz.RBAC{Snap: func() authz.Snapshot { return rows }}.Authorize(ctx, "accounts.update", authz.Resource{Kind: "account", Owner: &scope}) == nil
}

// rbacRows is authz.Snapshot over the engine's rows, each read recorded so a change to them re-runs the reconcile that asked. Disabled rows are left out, as the catalog snapshot leaves them out.
type rbacRows struct {
	tx        *engine.Txn
	bySubject map[string][]*rolebinding.RoleBinding
}

// ScopeChainFor resolves from the owner alone: the plans ask only about rows that do not define a scope.
func (r *rbacRows) ScopeChainFor(_, _ string, o *meta.Owner) []meta.Owner {
	global := meta.Global
	if o == nil {
		return []meta.Owner{global}
	}
	switch o.Kind {
	case meta.OwnerProject:
		if p := engine.Get[project.Project](r.tx, o.ID); p != nil && p.IsEnabled() {
			return []meta.Owner{*o, {Kind: meta.OwnerTeam, ID: p.Spec.TeamID}, global}
		}
	case meta.OwnerTeam:
		if t := engine.Get[team.Team](r.tx, o.ID); t != nil && t.IsEnabled() {
			return []meta.Owner{*o, global}
		}
	}
	return []meta.Owner{global}
}

func (r *rbacRows) RoleBindingsForSubject(subject string) []*rolebinding.RoleBinding {
	if r.bySubject == nil {
		r.bySubject = map[string][]*rolebinding.RoleBinding{}
		for b := range engine.All[rolebinding.RoleBinding](r.tx) {
			if !b.IsEnabled() {
				continue
			}
			for i := range b.Spec.Subjects {
				k := b.Spec.Subjects[i].Key()
				r.bySubject[k] = append(r.bySubject[k], b)
			}
		}
	}
	return r.bySubject[subject]
}

func (r *rbacRows) ProjectsInTeam(teamID string) []*project.Project {
	var out []*project.Project
	for p := range engine.All[project.Project](r.tx) {
		if p.Spec.TeamID == teamID && p.IsEnabled() {
			out = append(out, p)
		}
	}
	return out
}

func (r *rbacRows) Role(id string) (*role.Role, bool) {
	ro := engine.Get[role.Role](r.tx, id)
	if ro == nil || !ro.IsEnabled() {
		return nil, false
	}
	return ro, true
}

// groupsOf returns the names of the enabled groups userID is a member of.
func (r *rbacRows) groupsOf(userID string) []string {
	var out []string
	for g := range engine.All[group.Group](r.tx) {
		if g.IsEnabled() && slices.Contains(g.Spec.MemberIDs, userID) {
			out = append(out, g.Meta.Name)
		}
	}
	return out
}
