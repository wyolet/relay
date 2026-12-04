package plan

import (
	"testing"

	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

// An account naming another project's policy has it ignored with an issue, however it was written. A policy of the account's team applies to the accounts of the team's projects.
func TestPolicyOutsideTheAccountsScopeNeverApplies(t *testing.T) {
	b := newBasic()
	elsewhere := b.w.project(b.team)
	pol := b.w.policy("only-m1", policy.Spec{Models: []string{"acme/m1"}})
	pol.Meta.Owner = meta.Owner{Kind: meta.OwnerProject, ID: elsewhere.Meta.ID}
	acct := b.w.saAccount(b.sa)
	b.w.bindPolicy(pol, acct)
	h := b.w.start(t)

	if rung := h.keyPlan(b.key).Caller.LaneRung(); rung.Policy != nil {
		t.Fatalf("service account governed by another project's policy: %+v", rung.Policy)
	}
	h.wantIssue(KindAccount, acct.Meta.ID, IssuePolicyOutOfScope, true)

	team := clone(pol)
	team.Meta.Owner = meta.Owner{Kind: meta.OwnerTeam, ID: b.team.Meta.ID}
	apply(h, team)
	if rung := h.keyPlan(b.key).Caller.LaneRung(); rung.Policy == nil || rung.Policy.Policy.Meta.ID != pol.Meta.ID {
		t.Fatalf("service account under its team's policy = %+v, want the policy", rung.Policy)
	}
	h.wantIssue(KindAccount, acct.Meta.ID, IssuePolicyOutOfScope, false)
}

// A policy written around the save check, linking another tenant's pool and a shared pool holding another tenant's key, reaches neither for the account naming it: the pool and the slot are left out with an issue, the account's own scope keeps the rest.
func TestLinksOutsideTheAccountsScopeAreIgnored(t *testing.T) {
	b := newBasic()
	elsewhere := b.w.project(b.w.team())
	theirs := meta.Owner{Kind: meta.OwnerProject, ID: elsewhere.Meta.ID}
	theirKey := b.w.cred(b.hostA, b.acctA, theirs)
	theirPool := b.w.pool(b.hostA, theirKey)
	theirPool.Meta.Owner = theirs
	shared := b.w.pool(b.hostA, theirKey, b.a1)
	pol := b.w.policy("borrows", policy.Spec{PoolIDs: []string{theirPool.Meta.ID, shared.Meta.ID}})
	acct := b.w.saAccount(b.sa)
	b.w.bindPolicy(pol, acct)
	h := b.w.start(t)

	pools := h.keyPlan(b.key).Caller.Pools
	if len(pools) != 1 || pools[0].Pool.Meta.ID != shared.Meta.ID {
		t.Fatalf("pools = %d, want only the shared pool", len(pools))
	}
	if got := ids(slotCreds(pools[0])...); len(got) != 1 || got[0] != b.a1.Meta.ID {
		t.Fatalf("shared pool slots = %v, want only the system key %s", got, b.a1.Meta.ID)
	}
	if r := h.route(b.key, "m1"); r.Refused != nil {
		t.Fatalf("route over the usable key refused: %+v", r.Refused)
	}
	is := h.issues(KindAccount, acct.Meta.ID)
	n := 0
	for _, i := range is {
		if i.Code == IssueLinkOutOfScope {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("issues = %+v, want %s for the pool and the key", is, IssueLinkOutOfScope)
	}
}

func slotCreds(p *PoolPlan) []*hostkey.HostKey {
	out := make([]*hostkey.HostKey, 0, len(p.Slots))
	for _, s := range p.Slots {
		out = append(out, s.Credential)
	}
	return out
}
