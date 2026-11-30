package control

import (
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
)

// The checks of the kinds whose routes registerCRUD builds inline; a delete plan runs the same ones on every row it takes or edits.

func teamChecks(d Deps) kindChecks[team.Team] {
	return kindChecks[team.Team]{plural: "teams", singular: "team", authz: d.Authz, gov: d.Catalog,
		validate: func(t *team.Team) error { return t.Validate() }}
}

func projectChecks(d Deps) kindChecks[project.Project] {
	return kindChecks[project.Project]{plural: "projects", singular: "project", authz: d.Authz, gov: d.Catalog,
		validate: func(p *project.Project) error { return p.Validate() }, guard: guardProject(d)}
}

func groupChecks(d Deps) kindChecks[group.Group] {
	return kindChecks[group.Group]{plural: "groups", singular: "group", authz: d.Authz, gov: d.Catalog,
		validate: func(g *group.Group) error { return g.Validate() }, guard: guardGroup(d)}
}

func roleChecks(d Deps) kindChecks[role.Role] {
	return kindChecks[role.Role]{plural: "roles", singular: "role", authz: d.Authz, gov: d.Catalog,
		validate: func(r *role.Role) error { return r.Validate() }, guard: guardRole(d)}
}

func roleBindingChecks(d Deps) kindChecks[rolebinding.RoleBinding] {
	return kindChecks[rolebinding.RoleBinding]{plural: "role-bindings", singular: "role-binding", authz: d.Authz, gov: d.Catalog,
		// Owner mirrors the scope exactly, so it is re-derived before the
		// row is checked rather than in the guard that runs after.
		validate: func(b *rolebinding.RoleBinding) error { b.StampOwner(); return b.Validate() }, guard: guardRoleBinding(d)}
}

func providerChecks(d Deps) kindChecks[provider.Provider] {
	return kindChecks[provider.Provider]{plural: "providers", singular: "provider", authz: d.Authz, gov: d.Catalog,
		validate: func(p *provider.Provider) error { return p.Validate() }}
}

func hostChecks(d Deps) kindChecks[host.Host] {
	return kindChecks[host.Host]{plural: "hosts", singular: "host", authz: d.Authz, gov: d.Catalog,
		validate: func(h *host.Host) error { return h.Validate() }}
}

func modelChecks(d Deps) kindChecks[model.Model] {
	return kindChecks[model.Model]{plural: "models", singular: "model", authz: d.Authz, gov: d.Catalog,
		validate: func(m *model.Model) error { return m.Validate() }}
}

func pricingChecks(d Deps) kindChecks[pricing.Pricing] {
	return kindChecks[pricing.Pricing]{plural: "pricings", singular: "pricing", authz: d.Authz, gov: d.Catalog,
		validate: func(p *pricing.Pricing) error { return p.Validate() }}
}

func bindingChecks(d Deps) kindChecks[binding.Binding] {
	return kindChecks[binding.Binding]{plural: "host-bindings", singular: "host-binding", authz: d.Authz, gov: d.Catalog,
		validate: func(b *binding.Binding) error { return b.Validate() }}
}
