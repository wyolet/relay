package plan_test

import (
	"testing"

	"github.com/wyolet/relay/app/limits"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/plan/plantest"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

// A project's policy on a user's member account there governs that lane only: not the user's personal key, and not the user's lane in another project of the same team.
func TestAccountPolicy_MemberAccountGovernsThatLane(t *testing.T) {
	o := newOrg()
	o.w.Credential(o.host, nil, plantest.System, "sk-system")
	other := o.w.Project(o.team)
	u := o.w.User()
	inProject := o.w.Member(u, ownedBy(meta.OwnerProject, o.proj.Meta.ID))
	o.w.Member(u, ownedBy(meta.OwnerProject, other.Meta.ID))
	k := o.w.UserKey(u, "sk-alice")
	pol := o.w.Policy("eval-only-m1", policy.Spec{Models: []string{"prov/m1"}})
	pol.Meta.Owner = ownedBy(meta.OwnerProject, o.proj.Meta.ID)
	o.w.BindPolicy(pol, inProject)
	plans := o.w.Load(t)

	lane := tokenCaller(t, plans, u.ID, o.proj.Meta.ID)
	mustRoute(t, lane, "m1")
	wantRefusal(t, lane.Routes.Get("m2"), plan.CodeModelNotAllowed, limits.RungLane, pol.Meta.ID)

	mustRoute(t, keyCaller(t, plans, k), "m2")
	mustRoute(t, tokenCaller(t, plans, u.ID, other.Meta.ID), "m2")
}

// A team's policy on the team's own account governs every lane under the team, and nowhere else.
func TestAccountPolicy_TeamAccountGovernsEveryLaneUnderIt(t *testing.T) {
	o := newOrg()
	o.w.Credential(o.host, nil, plantest.System, "sk-system")
	sibling := o.w.Project(o.team)
	elsewhere := o.w.Project(o.w.Team())
	u := o.w.User()
	for _, p := range []meta.Owner{ownedBy(meta.OwnerProject, o.proj.Meta.ID), ownedBy(meta.OwnerProject, sibling.Meta.ID), ownedBy(meta.OwnerProject, elsewhere.Meta.ID)} {
		o.w.Member(u, p)
	}
	k := o.w.UserKey(u, "sk-alice")
	pol := o.w.Policy("team-only-m1", policy.Spec{Models: []string{"prov/m1"}})
	pol.Meta.Owner = ownedBy(meta.OwnerTeam, o.team.Meta.ID)
	o.w.BindPolicy(pol, o.teamAcct())
	plans := o.w.Load(t)

	for _, p := range []string{o.proj.Meta.ID, sibling.Meta.ID} {
		wantRefusal(t, tokenCaller(t, plans, u.ID, p).Routes.Get("m2"), plan.CodeModelNotAllowed, limits.RungTeam, pol.Meta.ID)
	}
	wantRefusal(t, keyCaller(t, plans, o.saKey).Routes.Get("m2"), plan.CodeModelNotAllowed, limits.RungTeam, pol.Meta.ID)
	mustRoute(t, tokenCaller(t, plans, u.ID, elsewhere.Meta.ID), "m2")
	mustRoute(t, keyCaller(t, plans, k), "m2")
}

// A policy on a user's personal account governs the personal lane alone.
func TestAccountPolicy_PersonalAccountGovernsThePersonalLane(t *testing.T) {
	o := newOrg()
	o.w.Credential(o.host, nil, plantest.System, "sk-system")
	u := o.w.User()
	o.w.Member(u, ownedBy(meta.OwnerProject, o.proj.Meta.ID))
	k := o.w.UserKey(u, "sk-alice")
	pol := o.w.Policy("only-m1", policy.Spec{Models: []string{"prov/m1"}})
	o.w.BindPolicy(pol, o.w.PersonalAccount(u))
	plans := o.w.Load(t)

	wantRefusal(t, keyCaller(t, plans, k).Routes.Get("m2"), plan.CodeModelNotAllowed, limits.RungLane, pol.Meta.ID)
	mustRoute(t, tokenCaller(t, plans, u.ID, o.proj.Meta.ID), "m2")
}

// A tier preset is a host-owned policy any account may name: the team's provider account names it and it narrows that account's credentials.
func TestAccountPolicy_HostOwnedTierPresetOnATeamsProviderAccount(t *testing.T) {
	o := newOrg()
	acct := o.w.Account(o.host)
	acct.Meta.Owner = ownedBy(meta.OwnerTeam, o.team.Meta.ID)
	o.w.Credential(o.host, acct, ownedBy(meta.OwnerTeam, o.team.Meta.ID), "sk-team")
	tier := o.w.Policy("tier-1", policy.Spec{Models: []string{"prov/m1"}})
	tier.Meta.Owner = ownedBy(meta.OwnerHost, o.host.Meta.ID)
	o.w.BindPolicy(tier, acct)
	cp := keyCaller(t, o.w.Load(t), o.saKey)

	mustRoute(t, cp, "m1")
	wantRefusal(t, cp.Routes.Get("m2"), plan.CodeModelNotAllowed, limits.RungAccount, tier.Meta.ID)
}
