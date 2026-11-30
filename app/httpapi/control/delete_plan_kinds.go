package control

import (
	"context"
	"time"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/budget"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/overlay"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/share"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

// planKind is how a delete plan reads, checks and deletes a row of one kind, through what the kind's own routes run.
type planKind struct {
	// deleteAction is the audited action of the row's delete; "" is <plural>.delete.
	deleteAction string
	read         func(ctx context.Context, d Deps, id string) (*meta.Metadata, any, error)
	// mayDelete runs the grant, governance and guard of the row's own delete.
	mayDelete func(ctx context.Context, d Deps, m *meta.Metadata, row any) error
	// mayUpdate runs the grant and governance of the row's own update.
	mayUpdate func(ctx context.Context, d Deps, m *meta.Metadata) error
	remove    func(ctx context.Context, d Deps, id string) error
}

func planKindOf[T any](store func(*appcatalog.Stores) entityStore[T], metaOf func(*T) *meta.Metadata, checks func(Deps) kindChecks[T], remove func(Deps, string) func(context.Context) error) planKind {
	return planKind{
		read: func(ctx context.Context, d Deps, id string) (*meta.Metadata, any, error) {
			v, err := store(d.Stores).Get(ctx, id)
			if err != nil || v == nil {
				return nil, nil, err
			}
			return metaOf(v), v, nil
		},
		mayDelete: func(ctx context.Context, d Deps, m *meta.Metadata, row any) error {
			return mayDeleteRow(ctx, checks(d), m, row.(*T))
		},
		mayUpdate: func(ctx context.Context, d Deps, m *meta.Metadata) error {
			return checks(d).mayUpdate(ctx, m.ID, m)
		},
		remove: func(ctx context.Context, d Deps, id string) error {
			if remove != nil {
				return remove(d, id)(ctx)
			}
			return store(d.Stores).Delete(ctx, id)
		},
	}
}

// throughDirectory deletes a row of a kind the directory owns, as its delete route does.
func throughDirectory(pick func(directoryKinds) func(context.Context, string) error) func(Deps, string) func(context.Context) error {
	return func(d Deps, id string) func(context.Context) error {
		return func(ctx context.Context) error {
			return pick(newDirectoryKinds(d, newDirectoryOps(d)))(ctx, id)
		}
	}
}

// removeAccount revokes a share as its delete route does, moving the relay keys running in it; any other account is deleted.
func removeAccount(d Deps, id string) func(context.Context) error {
	return func(ctx context.Context) error {
		a, err := d.Stores.Account.Get(ctx, id)
		if err != nil || a == nil {
			return err
		}
		if a.IsShared() {
			_, err := share.Revoke(ctx, d.shareStores(), id)
			return err
		}
		return d.Stores.Account.Delete(ctx, id)
	}
}

// planKinds are the kinds a delete plan takes along or edits, by API singular.
var planKinds = map[string]planKind{
	"key": planKindOf(func(s *appcatalog.Stores) entityStore[key.Key] { return s.Key },
		func(v *key.Key) *meta.Metadata { return &v.Meta }, keyChecks, nil),
	"role-binding": planKindOf(func(s *appcatalog.Stores) entityStore[rolebinding.RoleBinding] { return s.RoleBinding },
		func(v *rolebinding.RoleBinding) *meta.Metadata { return &v.Meta }, roleBindingChecks,
		throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.roleBindings.Delete })),
	"pool": planKindOf(func(s *appcatalog.Stores) entityStore[pool.Pool] { return s.Pool },
		func(v *pool.Pool) *meta.Metadata { return &v.Meta }, poolChecks, nil),
	"account": planKindOf(func(s *appcatalog.Stores) entityStore[account.Account] { return s.Account },
		func(v *account.Account) *meta.Metadata { return &v.Meta }, accountChecks, removeAccount),
	"host-key": planKindOf(func(s *appcatalog.Stores) entityStore[hostkey.HostKey] { return s.HostKey },
		func(v *hostkey.HostKey) *meta.Metadata { return &v.Meta }, hostKeyChecks, nil),
	"service-account": planKindOf(func(s *appcatalog.Stores) entityStore[serviceaccount.ServiceAccount] { return s.ServiceAccount },
		func(v *serviceaccount.ServiceAccount) *meta.Metadata { return &v.Meta }, serviceAccountChecks,
		throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.serviceAccounts.Delete })),
	"project": planKindOf(func(s *appcatalog.Stores) entityStore[project.Project] { return s.Project },
		func(v *project.Project) *meta.Metadata { return &v.Meta }, projectChecks,
		throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.projects.Delete })),
	"team": planKindOf(func(s *appcatalog.Stores) entityStore[team.Team] { return s.Team },
		func(v *team.Team) *meta.Metadata { return &v.Meta }, teamChecks,
		throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.teams.Delete })),
	"policy": planKindOf(func(s *appcatalog.Stores) entityStore[policy.Policy] { return s.Policy },
		func(v *policy.Policy) *meta.Metadata { return &v.Meta }, policyChecks, nil),
	"budget": planKindOf(func(s *appcatalog.Stores) entityStore[budget.Budget] { return s.Budget },
		func(v *budget.Budget) *meta.Metadata { return &v.Meta }, budgetChecks, nil),
	"rate-limit": planKindOf(func(s *appcatalog.Stores) entityStore[ratelimit.RateLimit] { return s.RateLimit },
		func(v *ratelimit.RateLimit) *meta.Metadata { return &v.Meta }, rateLimitChecks, nil),
	"host-binding": planKindOf(func(s *appcatalog.Stores) entityStore[binding.Binding] { return s.Binding },
		func(v *binding.Binding) *meta.Metadata { return &v.Meta }, bindingChecks, nil),
	"pricing": planKindOf(func(s *appcatalog.Stores) entityStore[pricing.Pricing] { return s.Pricing },
		func(v *pricing.Pricing) *meta.Metadata { return &v.Meta }, pricingChecks, nil),
	"model": planKindOf(func(s *appcatalog.Stores) entityStore[model.Model] { return s.Model },
		func(v *model.Model) *meta.Metadata { return &v.Meta }, modelChecks, nil),
	"provider": planKindOf(func(s *appcatalog.Stores) entityStore[provider.Provider] { return s.Provider },
		func(v *provider.Provider) *meta.Metadata { return &v.Meta }, providerChecks, nil),
	"host": planKindOf(func(s *appcatalog.Stores) entityStore[host.Host] { return s.Host },
		func(v *host.Host) *meta.Metadata { return &v.Meta }, hostChecks, nil),
	"group": planKindOf(func(s *appcatalog.Stores) entityStore[group.Group] { return s.Group },
		func(v *group.Group) *meta.Metadata { return &v.Meta }, groupChecks,
		throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.groups.Delete })),
	"role": planKindOf(func(s *appcatalog.Stores) entityStore[role.Role] { return s.Role },
		func(v *role.Role) *meta.Metadata { return &v.Meta }, roleChecks,
		throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.roles.Delete })),
	"overlay": overlayPlanKind,
	"user":    userPlanKind,
}

// overlayPlanKind reads a model's overlay as a row of its own, named and owned as its model, versioned by its last write.
var overlayPlanKind = planKind{
	deleteAction: "models.overlay.delete",
	read: func(ctx context.Context, d Deps, id string) (*meta.Metadata, any, error) {
		o, err := d.Stores.Overlay.Get(ctx, overlay.KindModel, id)
		if err != nil || o == nil {
			return nil, nil, err
		}
		m, err := d.Stores.Model.Get(ctx, id)
		if err != nil || m == nil {
			return nil, nil, err
		}
		return &meta.Metadata{ID: id, Name: m.Meta.Name, Owner: m.Meta.Owner, ResourceVersion: o.UpdatedAt.UTC().Format(time.RFC3339Nano)}, o, nil
	},
	mayDelete: func(ctx context.Context, d Deps, m *meta.Metadata, _ any) error {
		if err := d.Authz.Authorize(ctx, "models.overlay.delete", authz.Resource{Kind: "model", ID: m.ID, Owner: &m.Owner}); err != nil {
			return mapAuthzErr(err)
		}
		return nil
	},
	remove: func(ctx context.Context, d Deps, id string) error {
		_, err := d.Stores.Overlay.Delete(ctx, overlay.KindModel, id)
		return err
	},
}

// userPlanKind reads an account a plan may take a role from; a plan never deletes one.
var userPlanKind = planKind{
	read: func(ctx context.Context, d Deps, id string) (*meta.Metadata, any, error) {
		if d.Users == nil {
			return nil, nil, nil
		}
		u, err := d.Users.Get(ctx, id)
		if err != nil || u == nil {
			return nil, nil, err
		}
		return &meta.Metadata{ID: u.ID, Name: u.Username, Owner: meta.Global, ResourceVersion: u.ResourceVersion}, u, nil
	},
}

// deleteRanks order a plan's deletes so each one leaves the foreign keys of the rows still stored satisfied: relay keys and bindings before what they name, shares before the account they share, accounts before the policies they name (accounts.policy_id is checked at statement end), service accounts before their team, pricings before their models.
var deleteRanks = map[string]int{
	"key": 0, "role-binding": 1, "overlay": 2, "pool": 3, "account": 5, "host-key": 6,
	"service-account": 7, "project": 8, "team": 9, "policy": 10, "budget": 11, "rate-limit": 12,
	"host-binding": 13, "pricing": 14, "model": 15, "provider": 16, "host": 17, "group": 18, "role": 19,
}

// deleteRank is n's place in the delete order; a share goes before every other account.
func deleteRank(kind string, row any) int {
	if a, ok := row.(*account.Account); ok && a.IsShared() {
		return 4
	}
	return deleteRanks[kind]
}
