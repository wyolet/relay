package apply

import (
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/pkg/meta"
)

// index is a mutable name→id map per kind, populated from the existing rows
// plus the ids minted for names the manifest introduces. It satisfies
// manifest.Resolver directly, so translate resolves cross-refs against the
// post-mint state and forward references inside one apply resolve.
type index struct {
	manifest.MapResolver
	// Keys and role bindings are minted by apply but never referenced by other rows.
	Keys, RoleBindings map[string]string
}

func newIndex(r *Rows) *index {
	return &index{
		MapResolver:  r.referenceMaps(byName),
		Keys:         references(r.Keys, keyMeta, byName),
		RoleBindings: references(r.RoleBindings, roleBindingMeta, byName),
	}
}

type referenceOrder func(id, name string) (string, string)

func byName(id, name string) (string, string) { return name, id }
func byID(id, name string) (string, string)   { return id, name }

func references[T any](rows []*T, metaOf func(*T) *meta.Metadata, order referenceOrder) map[string]string {
	refs := make(map[string]string, len(rows))
	for _, row := range rows {
		m := metaOf(row)
		k, v := order(m.ID, m.Name)
		refs[k] = v
	}
	return refs
}

// ReverseResolver builds the export view directly from rows. Inverting
// the apply index would lose distinct IDs that share a name.
func (r *Rows) ReverseResolver() manifest.MapReverseResolver {
	return manifest.MapReverseResolver(r.referenceMaps(byID))
}

// Apply and export must agree on which resource each reference names.
func (r *Rows) referenceMaps(order referenceOrder) manifest.MapResolver {
	users := make(map[string]string, len(r.Users))
	for _, u := range r.Users {
		k, v := order(u.ID, u.Username)
		users[k] = v
	}
	return manifest.MapResolver{
		Users:           users,
		Providers:       references(r.Providers, providerMeta, order),
		Hosts:           references(r.Hosts, hostMeta, order),
		RateLimits:      references(r.RateLimits, rateLimitMeta, order),
		HostKeys:        references(r.HostKeys, hostKeyMeta, order),
		Models:          references(r.Models, modelMeta, order),
		Pricings:        references(r.Pricings, pricingMeta, order),
		Bindings:        references(r.Bindings, hostBindingMeta, order),
		Policies:        references(r.Policies, policyMeta, order),
		Accounts:        references(r.Accounts, accountMeta, order),
		Pools:           references(r.Pools, poolMeta, order),
		Budgets:         references(r.Budgets, budgetMeta, order),
		Teams:           references(r.Teams, teamMeta, order),
		Projects:        references(r.Projects, projectMeta, order),
		ServiceAccounts: references(r.ServiceAccounts, serviceAccountMeta, order),
		Groups:          references(r.Groups, groupMeta, order),
		Roles:           references(r.Roles, roleMeta, order),
	}
}

// mintIDs assigns a fresh UUIDv7 to every manifest name the index doesn't
// know yet, before translate runs, so cross-refs resolve against names this
// same apply introduces.
func mintIDs[T any](into map[string]string, docs []T, name func(T) string) {
	for _, d := range docs {
		n := name(d)
		if _, ok := into[n]; !ok {
			into[n] = meta.NewID()
		}
	}
}
