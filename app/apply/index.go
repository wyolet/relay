package apply

import (
	"github.com/wyolet/relay/pkg/meta"
)

// index is a mutable name→id map per kind, populated from the existing rows
// plus the ids minted for names the manifest introduces. It satisfies
// manifest.Resolver directly, so translate resolves cross-refs against the
// post-mint state and forward references inside one apply resolve.
type index struct {
	Providers  map[string]string
	Hosts      map[string]string
	RateLimits map[string]string
	HostKeys   map[string]string
	Models     map[string]string
	Pricings   map[string]string
	Bindings   map[string]string
	Policies   map[string]string
	Keys       map[string]string
	Teams      map[string]string
	Projects   map[string]string

	ServiceAccounts map[string]string
	Groups          map[string]string
	Roles           map[string]string
	RoleBindings    map[string]string
	Users           map[string]string
	Accounts        map[string]string
	Pools           map[string]string
	Budgets         map[string]string
}

func nameIDs[T any](rows []*T, metaOf func(*T) *meta.Metadata) map[string]string {
	ids := make(map[string]string, len(rows))
	for _, row := range rows {
		m := metaOf(row)
		ids[m.Name] = m.ID
	}
	return ids
}

func newIndex(r *Rows) *index {
	i := &index{
		Providers:       nameIDs(r.Providers, providerMeta),
		Hosts:           nameIDs(r.Hosts, hostMeta),
		RateLimits:      nameIDs(r.RateLimits, rateLimitMeta),
		HostKeys:        nameIDs(r.HostKeys, hostKeyMeta),
		Models:          nameIDs(r.Models, modelMeta),
		Pricings:        nameIDs(r.Pricings, pricingMeta),
		Bindings:        nameIDs(r.Bindings, hostBindingMeta),
		Policies:        nameIDs(r.Policies, policyMeta),
		Accounts:        nameIDs(r.Accounts, accountMeta),
		Pools:           nameIDs(r.Pools, poolMeta),
		Budgets:         nameIDs(r.Budgets, budgetMeta),
		Keys:            nameIDs(r.Keys, keyMeta),
		Teams:           nameIDs(r.Teams, teamMeta),
		Projects:        nameIDs(r.Projects, projectMeta),
		ServiceAccounts: nameIDs(r.ServiceAccounts, serviceAccountMeta),
		Groups:          nameIDs(r.Groups, groupMeta),
		Roles:           nameIDs(r.Roles, roleMeta),
		RoleBindings:    nameIDs(r.RoleBindings, roleBindingMeta),
		Users:           make(map[string]string, len(r.Users)),
	}
	for _, u := range r.Users {
		i.Users[u.Username] = u.ID
	}
	return i
}

func (i *index) ProviderID(n string) (string, bool)  { v, ok := i.Providers[n]; return v, ok }
func (i *index) HostID(n string) (string, bool)      { v, ok := i.Hosts[n]; return v, ok }
func (i *index) PolicyID(n string) (string, bool)    { v, ok := i.Policies[n]; return v, ok }
func (i *index) ModelID(n string) (string, bool)     { v, ok := i.Models[n]; return v, ok }
func (i *index) HostKeyID(n string) (string, bool)   { v, ok := i.HostKeys[n]; return v, ok }
func (i *index) RateLimitID(n string) (string, bool) { v, ok := i.RateLimits[n]; return v, ok }
func (i *index) PricingID(n string) (string, bool)   { v, ok := i.Pricings[n]; return v, ok }
func (i *index) BindingID(n string) (string, bool)   { v, ok := i.Bindings[n]; return v, ok }
func (i *index) TeamID(n string) (string, bool)      { v, ok := i.Teams[n]; return v, ok }
func (i *index) ProjectID(n string) (string, bool)   { v, ok := i.Projects[n]; return v, ok }
func (i *index) ServiceAccountID(n string) (string, bool) {
	v, ok := i.ServiceAccounts[n]
	return v, ok
}
func (i *index) GroupID(n string) (string, bool) { v, ok := i.Groups[n]; return v, ok }
func (i *index) RoleID(n string) (string, bool)  { v, ok := i.Roles[n]; return v, ok }
func (i *index) UserID(n string) (string, bool)  { v, ok := i.Users[n]; return v, ok }

func (i *index) AccountID(n string) (string, bool) { v, ok := i.Accounts[n]; return v, ok }
func (i *index) PoolID(n string) (string, bool)    { v, ok := i.Pools[n]; return v, ok }
func (i *index) BudgetID(n string) (string, bool)  { v, ok := i.Budgets[n]; return v, ok }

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
