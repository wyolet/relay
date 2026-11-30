package control

import (
	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/serviceaccount"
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

// registerCRUD wires the CRUD kinds onto api and returns how each finds its rows. metaOf closures + slug resolvers are supplied per kind.
func registerCRUD(api huma.API, d Deps, protect huma.Middlewares) kindIndex {
	rows := kindIndex{}
	pmeta := func(p *provider.Provider) *meta.Metadata { return &p.Meta }
	hmeta := func(h *host.Host) *meta.Metadata { return &h.Meta }
	mmeta := func(m *model.Model) *meta.Metadata { return &m.Meta }
	kmeta := func(k *hostkey.HostKey) *meta.Metadata { return &k.Meta }
	rlmeta := func(r *ratelimit.RateLimit) *meta.Metadata { return &r.Meta }
	polmeta := func(p *policy.Policy) *meta.Metadata { return &p.Meta }
	prmeta := func(p *pricing.Pricing) *meta.Metadata { return &p.Meta }
	bmeta := func(b *binding.Binding) *meta.Metadata { return &b.Meta }
	rkmeta := func(k *key.Key) *meta.Metadata { return &k.Meta }
	tmeta := func(t *team.Team) *meta.Metadata { return &t.Meta }
	projmeta := func(p *project.Project) *meta.Metadata { return &p.Meta }
	sameta := func(sa *serviceaccount.ServiceAccount) *meta.Metadata { return &sa.Meta }
	gmeta := func(g *group.Group) *meta.Metadata { return &g.Meta }
	rolemeta := func(r *role.Role) *meta.Metadata { return &r.Meta }
	rbmeta := func(b *rolebinding.RoleBinding) *meta.Metadata { return &b.Meta }
	dk := newDirectoryKinds(d, newDirectoryOps(d))
	c := refs(d)

	tc := teamChecks(d)
	rows.add(registerKind[team.Team](
		api, tc.plural, tc.singular, dk.teams, d.Authz, tmeta,
		tc.validate,
		meta.OwnerOrganization,
		listScanResolver(d.Stores.Team, tmeta),
		tc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&teamFilter,
		nil,
		d.deleteByPlan,
	))

	projc := projectChecks(d)
	rows.add(registerKind[project.Project](
		api, projc.plural, projc.singular, dk.projects, d.Authz, projmeta,
		projc.validate,
		meta.OwnerTeam,
		listScanResolver(d.Stores.Project, projmeta),
		projc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&projectFilter,
		nil,
		d.deleteByPlan,
	))

	sac := serviceAccountChecks(d)
	rows.add(registerKind[serviceaccount.ServiceAccount](
		api, sac.plural, sac.singular, dk.serviceAccounts, d.Authz, sameta,
		sac.validate,
		meta.OwnerProject,
		listScanResolver(d.Stores.ServiceAccount, sameta),
		sac.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&serviceAccountFilter,
		nil,
		d.deleteByPlan,
	))

	gc := groupChecks(d)
	rows.add(registerKind[group.Group](
		api, gc.plural, gc.singular, dk.groups, d.Authz, gmeta,
		gc.validate,
		meta.OwnerOrganization,
		listScanResolver(d.Stores.Group, gmeta),
		gc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&groupFilter,
		nil,
		d.deleteByPlan,
	))

	rc := roleChecks(d)
	rows.add(registerKind[role.Role](
		api, rc.plural, rc.singular, dk.roles, d.Authz, rolemeta,
		rc.validate,
		meta.OwnerOrganization,
		listScanResolver(d.Stores.Role, rolemeta),
		rc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&roleFilter,
		nil,
		d.deleteByPlan,
	))

	rbc := roleBindingChecks(d)
	rows.add(registerKind[rolebinding.RoleBinding](
		api, rbc.plural, rbc.singular, dk.roleBindings, d.Authz, rbmeta,
		rbc.validate,
		"",
		listScanResolver(d.Stores.RoleBinding, rbmeta),
		rbc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&roleBindingFilter,
		nil,
		d.deleteByPlan,
	))

	pvc := providerChecks(d)
	rows.add(registerKind[provider.Provider](
		api, pvc.plural, pvc.singular, d.Stores.Provider, d.Authz, pmeta,
		pvc.validate,
		"",
		listScanResolver(d.Stores.Provider, pmeta),
		pvc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&providerFilter,
		nil,
		d.deleteByPlan,
	))

	hc := hostChecks(d)
	rows.add(registerKind[host.Host](
		api, hc.plural, hc.singular, d.Stores.Host, d.Authz, hmeta,
		hc.validate,
		"",
		listScanResolver(d.Stores.Host, hmeta),
		hc.guard,
		enrichHostStatus(d),
		enrichHostStatusAll(d),
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&hostFilter,
		nil,
		d.deleteByPlan,
	))

	mc := modelChecks(d)
	rows.add(registerKind[model.Model](
		api, mc.plural, mc.singular, d.Stores.Model, d.Authz, mmeta,
		mc.validate,
		"",
		listScanResolver(d.Stores.Model, mmeta),
		mc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&modelFilter,
		nil,
		d.deleteByPlan,
	))

	hkc := hostKeyChecks(d)
	rows.add(registerKind[hostkey.HostKey](
		api, hkc.plural, hkc.singular, d.Stores.HostKey, d.Authz, kmeta,
		hkc.validate,
		meta.OwnerUser,
		listScanResolver(d.Stores.HostKey, kmeta),
		hkc.guard,
		enrichHostKeyPolicies(d),
		enrichHostKeyPoliciesAll(d),
		d.refuseInUse,
		mergeHostKeyPreserveValue,
		d.Catalog,
		false,
		protect,
		&hostKeyFilter,
		usableFor(c, "pool", refcheck.Checker.UsableHostKey),
		d.deleteByPlan,
	))

	rlc := rateLimitChecks(d)
	rows.add(registerKind[ratelimit.RateLimit](
		api, rlc.plural, rlc.singular, d.Stores.RateLimit, d.Authz, rlmeta,
		rlc.validate,
		meta.OwnerUser,
		listScanResolver(d.Stores.RateLimit, rlmeta),
		rlc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&rateLimitFilter,
		usableFor(c, "policy", refcheck.Checker.UsableRateLimit),
		d.deleteByPlan,
	))

	pc := policyChecks(d)
	rows.add(registerKind[policy.Policy](
		api, pc.plural, pc.singular, d.Stores.Policy, d.Authz, polmeta,
		pc.validate,
		meta.OwnerUser,
		listScanResolver(d.Stores.Policy, polmeta),
		pc.guard,
		enrichPolicyEditable(d),
		skipPolicyListEnrich,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&policyFilter,
		&usableFilter[policy.Policy]{checker: c, purposes: []usablePurpose[policy.Policy]{
			{name: "account", linker: "an account", kind: "account", check: refcheck.Checker.UsablePolicy},
		}},
		d.deleteByPlan,
	))

	prc := pricingChecks(d)
	rows.add(registerKind[pricing.Pricing](
		api, prc.plural, prc.singular, d.Stores.Pricing, d.Authz, prmeta,
		prc.validate,
		"",
		listScanResolver(d.Stores.Pricing, prmeta),
		prc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&pricingFilter,
		nil,
		d.deleteByPlan,
	))

	bc := bindingChecks(d)
	rows.add(registerKind[binding.Binding](
		api, bc.plural, bc.singular, d.Stores.Binding, d.Authz, bmeta,
		bc.validate,
		"",
		listScanResolver(d.Stores.Binding, bmeta),
		bc.guard,
		nil,
		nil,
		d.refuseInUse,
		nil,
		d.Catalog,
		false,
		protect,
		&bindingFilter,
		nil,
		d.deleteByPlan,
	))

	// keys uses a custom POST handler (registerKeyCreate) that
	// generates the bearer plaintext server-side and returns it once. The
	// generic CRUD POST is therefore skipped here.
	kc := keyChecks(d)
	rows.add(registerKind[key.Key](
		api, kc.plural, kc.singular, d.Stores.Key, d.Authz, rkmeta,
		kc.validate,
		meta.OwnerProject,
		listScanResolver(d.Stores.Key, rkmeta),
		kc.guard,
		enrichKey(d),
		enrichKeys(d),
		d.refuseInUse,
		// Credential material is server-managed: PUT can neither wipe nor
		// overwrite it. Rotation goes through POST /keys/by-id/{id}/rotate.
		// An omitted accountId keeps the key's lane.
		func(existing, incoming *key.Key) {
			incoming.Spec.KeyHash = existing.Spec.KeyHash
			incoming.Spec.Prefix = existing.Spec.Prefix
			incoming.Spec.PreviousKeyHash = existing.Spec.PreviousKeyHash
			incoming.Spec.GraceUntil = existing.Spec.GraceUntil
			incoming.Spec.Principal = existing.Spec.Principal
			if incoming.Spec.AccountID == "" {
				incoming.Spec.AccountID = existing.Spec.AccountID
			}
		},
		d.Catalog,
		true, // skipCreate
		protect,
		&keyFilter,
		nil,
		d.deleteByPlan,
	))
	registerKeyCreate(api, d, protect)
	registerUpstreamCRUD(api, d, protect, rows)
	return rows
}
