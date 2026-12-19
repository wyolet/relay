package control

import (
	"context"
	"time"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/overlay"
	"github.com/wyolet/relay/app/share"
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

func (r resource[T]) plan(remove func(Deps, string) func(context.Context) error) planKind {
	return planKind{
		read: func(ctx context.Context, d Deps, id string) (*meta.Metadata, any, error) {
			v, err := r.store(d.Stores).Get(ctx, id)
			if err != nil || v == nil {
				return nil, nil, err
			}
			return r.metaOf(v), v, nil
		},
		mayDelete: func(ctx context.Context, d Deps, m *meta.Metadata, row any) error {
			return mayDeleteRow(ctx, r.checks(d), m, row.(*T))
		},
		mayUpdate: func(ctx context.Context, d Deps, m *meta.Metadata) error {
			return r.checks(d).mayUpdate(ctx, m.ID, m)
		},
		remove: func(ctx context.Context, d Deps, id string) error {
			if remove != nil {
				return remove(d, id)(ctx)
			}
			return r.store(d.Stores).Delete(ctx, id)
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
	"key":             keyResource.plan(nil),
	"role-binding":    roleBindingResource.plan(throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.roleBindings.Delete })),
	"pool":            poolResource.plan(nil),
	"account":         accountResource.plan(removeAccount),
	"host-key":        hostKeyResource.plan(nil),
	"service-account": serviceAccountResource.plan(throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.serviceAccounts.Delete })),
	"project":         projectResource.plan(throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.projects.Delete })),
	"team":            teamResource.plan(throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.teams.Delete })),
	"policy":          policyResource.plan(nil),
	"budget":          budgetResource.plan(nil),
	"rate-limit":      rateLimitResource.plan(nil),
	"host-binding":    bindingResource.plan(nil),
	"pricing":         pricingResource.plan(nil),
	"model":           modelResource.plan(nil),
	"provider":        providerResource.plan(nil),
	"host":            hostResource.plan(nil),
	"group":           groupResource.plan(throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.groups.Delete })),
	"role":            roleResource.plan(throughDirectory(func(k directoryKinds) func(context.Context, string) error { return k.roles.Delete })),
	"overlay":         overlayPlanKind,
	"user":            userPlanKind,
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
