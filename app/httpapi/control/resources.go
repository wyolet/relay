package control

import (
	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/budget"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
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

// A resource ties reads and write checks to the same kind for CRUD,
// delete plans and export. The store is selected at call time because a
// delete plan runs with transaction-bound stores.
type resource[T any] struct {
	store  func(*appcatalog.Stores) entityStore[T]
	metaOf func(*T) *meta.Metadata
	checks func(Deps) kindChecks[T]
}

var (
	keyResource = resource[key.Key]{
		func(s *appcatalog.Stores) entityStore[key.Key] { return s.Key },
		func(row *key.Key) *meta.Metadata { return &row.Meta }, keyChecks,
	}
	roleBindingResource = resource[rolebinding.RoleBinding]{
		func(s *appcatalog.Stores) entityStore[rolebinding.RoleBinding] { return s.RoleBinding },
		func(row *rolebinding.RoleBinding) *meta.Metadata { return &row.Meta }, roleBindingChecks,
	}
	poolResource = resource[pool.Pool]{
		func(s *appcatalog.Stores) entityStore[pool.Pool] { return s.Pool },
		func(row *pool.Pool) *meta.Metadata { return &row.Meta }, poolChecks,
	}
	accountResource = resource[account.Account]{
		func(s *appcatalog.Stores) entityStore[account.Account] { return s.Account },
		func(row *account.Account) *meta.Metadata { return &row.Meta }, accountChecks,
	}
	hostKeyResource = resource[hostkey.HostKey]{
		func(s *appcatalog.Stores) entityStore[hostkey.HostKey] { return s.HostKey },
		func(row *hostkey.HostKey) *meta.Metadata { return &row.Meta }, hostKeyChecks,
	}
	serviceAccountResource = resource[serviceaccount.ServiceAccount]{
		func(s *appcatalog.Stores) entityStore[serviceaccount.ServiceAccount] { return s.ServiceAccount },
		func(row *serviceaccount.ServiceAccount) *meta.Metadata { return &row.Meta }, serviceAccountChecks,
	}
	projectResource = resource[project.Project]{
		func(s *appcatalog.Stores) entityStore[project.Project] { return s.Project },
		func(row *project.Project) *meta.Metadata { return &row.Meta }, projectChecks,
	}
	teamResource = resource[team.Team]{
		func(s *appcatalog.Stores) entityStore[team.Team] { return s.Team },
		func(row *team.Team) *meta.Metadata { return &row.Meta }, teamChecks,
	}
	policyResource = resource[policy.Policy]{
		func(s *appcatalog.Stores) entityStore[policy.Policy] { return s.Policy },
		func(row *policy.Policy) *meta.Metadata { return &row.Meta }, policyChecks,
	}
	budgetResource = resource[budget.Budget]{
		func(s *appcatalog.Stores) entityStore[budget.Budget] { return s.Budget },
		func(row *budget.Budget) *meta.Metadata { return &row.Meta }, budgetChecks,
	}
	rateLimitResource = resource[ratelimit.RateLimit]{
		func(s *appcatalog.Stores) entityStore[ratelimit.RateLimit] { return s.RateLimit },
		func(row *ratelimit.RateLimit) *meta.Metadata { return &row.Meta }, rateLimitChecks,
	}
	bindingResource = resource[binding.Binding]{
		func(s *appcatalog.Stores) entityStore[binding.Binding] { return s.Binding },
		func(row *binding.Binding) *meta.Metadata { return &row.Meta }, bindingChecks,
	}
	pricingResource = resource[pricing.Pricing]{
		func(s *appcatalog.Stores) entityStore[pricing.Pricing] { return s.Pricing },
		func(row *pricing.Pricing) *meta.Metadata { return &row.Meta }, pricingChecks,
	}
	modelResource = resource[model.Model]{
		func(s *appcatalog.Stores) entityStore[model.Model] { return s.Model },
		func(row *model.Model) *meta.Metadata { return &row.Meta }, modelChecks,
	}
	providerResource = resource[provider.Provider]{
		func(s *appcatalog.Stores) entityStore[provider.Provider] { return s.Provider },
		func(row *provider.Provider) *meta.Metadata { return &row.Meta }, providerChecks,
	}
	hostResource = resource[host.Host]{
		func(s *appcatalog.Stores) entityStore[host.Host] { return s.Host },
		func(row *host.Host) *meta.Metadata { return &row.Meta }, hostChecks,
	}
	groupResource = resource[group.Group]{
		func(s *appcatalog.Stores) entityStore[group.Group] { return s.Group },
		func(row *group.Group) *meta.Metadata { return &row.Meta }, groupChecks,
	}
	roleResource = resource[role.Role]{
		func(s *appcatalog.Stores) entityStore[role.Role] { return s.Role },
		func(row *role.Role) *meta.Metadata { return &row.Meta }, roleChecks,
	}
)
