package plan

import (
	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/overlay"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/engine"
	"github.com/wyolet/relay/pkg/engine/cell"
)

type controllers struct {
	cells *cell.Registry
	rbac  bool // re-check personal policies on a team's or project's accounts (personal_policy.go)
}

// singleton is the Watch key of a kind with one output, id "".
var singleton = []string{""}

func toSingleton[T any](*T) []string { return singleton }

// all returns the controllers parents first: within a round the engine runs them in this order, so one write settles the whole chain in a single pass.
func (c *controllers) all() []*engine.Controller {
	catalog := engine.NewController("catalog-index", KindCatalogIndex, c.catalogIndex)
	engine.Watch(catalog, toSingleton[provider.Provider])
	engine.Watch(catalog, toSingleton[host.Host])
	engine.Watch(catalog, toSingleton[model.Model])
	engine.Watch(catalog, toSingleton[pricing.Pricing])
	engine.Watch(catalog, toSingleton[binding.Binding])
	engine.Watch(catalog, toSingleton[overlay.Overlay])

	managed := engine.NewController("managed-account", KindManagedAccount, c.managedAccount)
	engine.Watch(managed, func(t *team.Team) []string { return []string{"team:" + t.Meta.ID} })
	engine.Watch(managed, func(p *project.Project) []string { return []string{"project:" + p.Meta.ID} })
	engine.Watch(managed, func(u *user.User) []string { return []string{"personal:" + u.ID} })
	engine.Watch(managed, func(sa *serviceaccount.ServiceAccount) []string { return []string{"service:" + sa.Meta.ID} })
	engine.Watch(managed, managedKeyOf)
	engine.Watch(managed, memberKeys)

	pending := engine.NewController("pending-accounts", KindPendingAccounts, c.pendingAccounts)
	engine.Watch(pending, pendingKey)

	personal := engine.NewController("personal-account", KindPersonalAccount, c.personalAccount)
	engine.Watch(personal, func(u *user.User) []string { return []string{u.ID} })
	engine.Watch(personal, groupMembers)

	expanded := engine.NewController("expanded-policy", KindExpandedPolicy, c.expandedPolicy)
	engine.Watch(expanded, func(p *policy.Policy) []string { return []string{p.Meta.ID} })

	rung := engine.NewController("rung-policy", KindRungPolicy, c.rungPolicy)
	engine.Watch(rung, accountPolicySubject)

	acct := engine.NewController("account-plan", KindAccountPlan, c.accountPlan)
	engine.Watch(acct, func(a *account.Account) []string { return []string{a.Meta.ID} })

	slot := engine.NewController("key-slot", KindKeySlot, c.keySlot)
	engine.Watch(slot, func(k *hostkey.HostKey) []string { return []string{k.Meta.ID} })

	owned := engine.NewController("owned-credentials", KindOwnedCredentials, c.ownedCredentials)
	engine.Watch(owned, ownedCredentialKeys)

	shared := engine.NewController("shared-account", KindSharedAccount, c.sharedAccount)
	engine.Watch(shared, func(a *account.Account) []string {
		if a.IsShared() {
			return []string{a.Meta.ID}
		}
		return nil
	})

	pl := engine.NewController("pool-plan", KindPoolPlan, c.poolPlan)
	engine.Watch(pl, func(p *pool.Pool) []string { return []string{p.Meta.ID} })

	caller := engine.NewController("caller-plan", KindCallerPlan, c.callerPlan)
	engine.Watch(caller, func(a *account.Account) []string { return []string{accountSubject(a.Meta.ID)} })

	lanes := engine.NewController("lane-index", KindLaneIndex, c.laneIndex)
	engine.Watch(lanes, toSingleton[CallerPlan])

	kp := engine.NewController("key-plan", KindKeyPlan, c.keyPlan)
	engine.Watch(kp, func(k *key.Key) []string { return []string{k.Meta.ID} })

	shard := engine.NewController("key-plan-shard", KindKeyPlanShard, c.keyPlanShard)
	engine.Watch(shard, keyShards)

	index := engine.NewController("key-plan-index", KindKeyPlanIndex, c.keyPlanIndex)
	engine.Watch(index, toSingleton[KeyPlanShard])

	up := engine.NewController("user-plan", KindUserPlan, c.userPlan)
	engine.Watch(up, func(u *user.User) []string { return []string{u.ID} })

	users := engine.NewController("user-index", KindUserIndex, c.userIndex)
	engine.Watch(users, toSingleton[UserPlan])

	policyChecks := engine.NewController("policy-check", KindPolicyCheck, c.policyCheck)
	engine.Watch(policyChecks, func(p *policy.Policy) []string { return []string{p.Meta.ID} })
	engine.Watch(policyChecks, policyBound)

	hostChecks := engine.NewController("host-check", KindHostCheck, c.hostCheck)
	engine.Watch(hostChecks, func(h *host.Host) []string { return []string{h.Meta.ID} })
	engine.Watch(hostChecks, poolHost)
	engine.Watch(hostChecks, credentialHost)

	return []*engine.Controller{catalog, managed, pending, personal, expanded, rung, acct, slot, owned, shared, pl, caller, lanes, kp, shard, index, up, users, policyChecks, hostChecks}
}
