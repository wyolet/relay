package control

import (
	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/budget"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/pool"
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

type crudMount struct {
	api     huma.API
	d       Deps
	protect huma.Middlewares
	rows    kindIndex
}

func (r resource[T]) mount(m crudMount, opts routeOptions[T]) {
	opts.refuseInUse = m.d.refuseInUse
	m.rows.add(registerKind(m.api, m.protect, r.checks(m.d), r.store(m.d.Stores), r.metaOf, opts))
}

func registerCRUD(api huma.API, d Deps, protect huma.Middlewares) kindIndex {
	m := crudMount{api, d, protect, kindIndex{}}
	dk := newDirectoryKinds(d, newDirectoryOps(d))
	c := refs(d)
	teamResource.mount(m, routeOptions[team.Team]{
		filter: &teamFilter, store: dk.teams, defaultOwner: meta.OwnerOrganization,
	})
	projectResource.mount(m, routeOptions[project.Project]{
		filter: &projectFilter, store: dk.projects, defaultOwner: meta.OwnerTeam,
	})
	serviceAccountResource.mount(m, routeOptions[serviceaccount.ServiceAccount]{
		filter: &serviceAccountFilter, store: dk.serviceAccounts, defaultOwner: meta.OwnerProject,
	})
	groupResource.mount(m, routeOptions[group.Group]{
		filter: &groupFilter, store: dk.groups, defaultOwner: meta.OwnerOrganization,
	})
	roleResource.mount(m, routeOptions[role.Role]{
		filter: &roleFilter, store: dk.roles, defaultOwner: meta.OwnerOrganization,
	})
	roleBindingResource.mount(m, routeOptions[rolebinding.RoleBinding]{
		filter: &roleBindingFilter, store: dk.roleBindings,
	})
	providerResource.mount(m, routeOptions[provider.Provider]{filter: &providerFilter})
	hostResource.mount(m, routeOptions[host.Host]{
		filter: &hostFilter, enrich: enrichHostStatus(d), enrichList: enrichHostStatusAll(d),
	})
	modelResource.mount(m, routeOptions[model.Model]{filter: &modelFilter})
	hostKeyResource.mount(m, routeOptions[hostkey.HostKey]{
		filter: &hostKeyFilter, defaultOwner: meta.OwnerUser,
		enrich: enrichHostKeyPolicies(d), enrichList: enrichHostKeyPoliciesAll(d),
		mergeUpdate: mergeHostKeyPreserveValue, usable: usableFor(c, "pool", refcheck.Checker.UsableHostKey),
	})
	rateLimitResource.mount(m, routeOptions[ratelimit.RateLimit]{
		filter: &rateLimitFilter, defaultOwner: meta.OwnerUser,
		usable: usableFor(c, "policy", refcheck.Checker.UsableRateLimit),
	})
	policyResource.mount(m, routeOptions[policy.Policy]{
		filter: &policyFilter, defaultOwner: meta.OwnerUser,
		enrich: enrichPolicyEditable(d), enrichList: skipPolicyListEnrich,
		usable: &usableFilter[policy.Policy]{checker: c, purposes: []usablePurpose[policy.Policy]{
			{name: "account", linker: "an account", kind: "account", check: refcheck.Checker.UsablePolicy},
		}},
	})
	pricingResource.mount(m, routeOptions[pricing.Pricing]{filter: &pricingFilter})
	bindingResource.mount(m, routeOptions[binding.Binding]{filter: &bindingFilter})
	keyResource.mount(m, routeOptions[key.Key]{
		filter: &keyFilter, defaultOwner: meta.OwnerProject,
		enrich: enrichKey(d), enrichList: enrichKeys(d), mergeUpdate: mergeKey,
		skipCreate: true, // Only registerKeyCreate returns the generated bearer.
	})

	registerKeyCreate(api, d, protect)

	// Direct account edits must also enforce the policy subresource rule.
	ac := accountResource.checks(d)
	ac.guard = guardAccountRoute(d)
	m.rows.add(registerKind(api, protect, ac, d.Stores.Account, accountResource.metaOf, routeOptions[account.Account]{
		store: accountRows{Store: d.Stores.Account, d: d}, defaultOwner: meta.OwnerUser, filter: &accountFilter,
		enrich: d.enrichAccount, enrichList: d.enrichAccounts, refuseInUse: d.accountInUse,
		mergeUpdate: mergeAccountServerFields,
		usable:      usableFor(c, "pool", refcheck.Checker.UsablePoolAccount).or("host-key", refcheck.Checker.UsableHostKeyAccount),
	}))
	poolResource.mount(m, routeOptions[pool.Pool]{
		filter: &poolFilter, defaultOwner: meta.OwnerUser, usable: usableFor(c, "policy", refcheck.Checker.UsablePool),
	})
	budgetResource.mount(m, routeOptions[budget.Budget]{
		filter: &budgetFilter, defaultOwner: meta.OwnerUser, usable: usableFor(c, "policy", refcheck.Checker.UsableBudget),
	})
	return m.rows
}

// Credential material is server-managed: PUT can neither wipe nor
// overwrite it. Rotation goes through POST /keys/by-id/{id}/rotate.
// An omitted accountId keeps the key's lane.
func mergeKey(existing, incoming *key.Key) {
	incoming.Spec.KeyHash = existing.Spec.KeyHash
	incoming.Spec.Prefix = existing.Spec.Prefix
	incoming.Spec.PreviousKeyHash = existing.Spec.PreviousKeyHash
	incoming.Spec.GraceUntil = existing.Spec.GraceUntil
	incoming.Spec.Principal = existing.Spec.Principal
	if incoming.Spec.AccountID == "" {
		incoming.Spec.AccountID = existing.Spec.AccountID
	}
}
