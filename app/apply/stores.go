package apply

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/budget"
	"github.com/wyolet/relay/app/catalogstore"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/overlay"
	apppool "github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	appsecret "github.com/wyolet/relay/app/secret"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

// Stores bundles every store a plan reads or writes. Declared here rather
// than reused from app/catalog: app/catalog depends on the boot seed, which
// depends on this package.
type Stores struct {
	Provider    *catalogstore.ProviderStore
	Host        *catalogstore.HostStore
	RateLimit   *catalogstore.RateLimitStore
	HostKey     *hostkey.Store
	Model       *catalogstore.ModelStore
	Policy      *catalogstore.PolicyStore
	Pricing     *catalogstore.PricingStore
	HostBinding *catalogstore.BindingStore
	Key         *key.Store
	Team        *team.Store
	Project     *project.Store
	Account     *account.Store
	Pool        *apppool.Store
	Budget      *budget.Store

	ServiceAccount *serviceaccount.Store
	Group          *group.Store
	Role           *role.Store
	RoleBinding    *rolebinding.Store
	Overlay        *overlay.Store

	// User resolves the usernames group members, subjects and user-principal
	// keys name, and holds the accounts User documents write.
	User *user.Store
}

// NewStores wires every store against pool. sec writes stored-mode HostKey
// values through the same secret stack the server uses, and its OAuth, when
// set, checks new oauth values; nil wires one with no master key, so
// stored-mode rows fail loudly.
func NewStores(pool *pgxpool.Pool, sec *appsecret.Secrets) *Stores {
	q := gen.New(pool)
	if sec == nil {
		// Without master keys Wire has nothing to refuse.
		sec, _ = appsecret.Wire(pool, nil)
	}
	hostKeys := hostkey.NewStore(pool, sec.Registry, sec.Stored)
	if sec.OAuth != nil {
		hostKeys.UseOAuth(sec.OAuth)
	}
	return &Stores{
		Provider:    catalogstore.NewProviderStore(q),
		Host:        catalogstore.NewHostStore(q),
		RateLimit:   catalogstore.NewRateLimitStore(q),
		HostKey:     hostKeys,
		Model:       catalogstore.NewModelStore(q),
		Policy:      catalogstore.NewPolicyStore(pool),
		Pricing:     catalogstore.NewPricingStore(pool),
		HostBinding: catalogstore.NewBindingStore(pool),
		Key:         key.NewStore(q),
		Team:        team.NewStore(pool),
		Project:     project.NewStore(pool),
		Account:     account.NewStore(q),
		Pool:        apppool.NewStore(pool),
		Budget:      budget.NewStore(q),

		ServiceAccount: serviceaccount.NewStore(pool),
		Group:          group.NewStore(pool),
		Role:           role.NewStore(pool),
		RoleBinding:    rolebinding.NewStore(pool),
		Overlay:        overlay.NewStore(q),

		User: user.NewStore(pool),
	}
}

// Rows is every existing row of every kind, loaded once so planning,
// pruning, and export share a single read of Postgres.
type Rows struct {
	Providers  []*provider.Provider
	Hosts      []*host.Host
	RateLimits []*ratelimit.RateLimit
	HostKeys   []*hostkey.HostKey
	Models     []*model.Model
	Pricings   []*pricing.Pricing
	Bindings   []*binding.Binding
	Policies   []*policy.Policy
	Keys       []*key.Key
	Teams      []*team.Team
	Projects   []*project.Project
	Accounts   []*account.Account
	Pools      []*apppool.Pool
	Budgets    []*budget.Budget

	ServiceAccounts []*serviceaccount.ServiceAccount
	Groups          []*group.Group
	Roles           []*role.Role
	RoleBindings    []*rolebinding.RoleBinding
	Overlays        []*overlay.Overlay

	Users []*user.User
}

// rowState is the provenance one planned write is conditional on: the row
// either was absent, or carried exactly this (dirty, updatedAt) pair when
// the plan was built.
type rowState struct {
	present   bool
	dirty     bool
	updatedAt time.Time
}

func providerMeta(row *provider.Provider) *meta.Metadata                   { return &row.Meta }
func hostMeta(row *host.Host) *meta.Metadata                               { return &row.Meta }
func rateLimitMeta(row *ratelimit.RateLimit) *meta.Metadata                { return &row.Meta }
func hostKeyMeta(row *hostkey.HostKey) *meta.Metadata                      { return &row.Meta }
func modelMeta(row *model.Model) *meta.Metadata                            { return &row.Meta }
func pricingMeta(row *pricing.Pricing) *meta.Metadata                      { return &row.Meta }
func hostBindingMeta(row *binding.Binding) *meta.Metadata                  { return &row.Meta }
func policyMeta(row *policy.Policy) *meta.Metadata                         { return &row.Meta }
func accountMeta(row *account.Account) *meta.Metadata                      { return &row.Meta }
func poolMeta(row *apppool.Pool) *meta.Metadata                            { return &row.Meta }
func budgetMeta(row *budget.Budget) *meta.Metadata                         { return &row.Meta }
func keyMeta(row *key.Key) *meta.Metadata                                  { return &row.Meta }
func teamMeta(row *team.Team) *meta.Metadata                               { return &row.Meta }
func projectMeta(row *project.Project) *meta.Metadata                      { return &row.Meta }
func serviceAccountMeta(row *serviceaccount.ServiceAccount) *meta.Metadata { return &row.Meta }
func groupMeta(row *group.Group) *meta.Metadata                            { return &row.Meta }
func roleMeta(row *role.Role) *meta.Metadata                               { return &row.Meta }
func roleBindingMeta(row *rolebinding.RoleBinding) *meta.Metadata          { return &row.Meta }

func addRowStates[T any](out map[string]map[string]rowState, kind string, rows []*T, metaOf func(*T) *meta.Metadata) {
	if len(rows) == 0 {
		return
	}
	states := make(map[string]rowState, len(rows))
	for _, row := range rows {
		m := metaOf(row)
		states[m.Name] = rowState{present: true, dirty: m.Dirty, updatedAt: m.UpdatedAt}
	}
	out[kind] = states
}

// rowStates indexes every loaded row's provenance by kind and name, so
// Execute can tell whether the rows it is about to write still look the way
// Plan saw them.
func rowStates(r *Rows) map[string]map[string]rowState {
	out := make(map[string]map[string]rowState)
	addRowStates(out, "Provider", r.Providers, providerMeta)
	addRowStates(out, "Host", r.Hosts, hostMeta)
	addRowStates(out, "RateLimit", r.RateLimits, rateLimitMeta)
	addRowStates(out, "HostKey", r.HostKeys, hostKeyMeta)
	addRowStates(out, "Model", r.Models, modelMeta)
	addRowStates(out, "Pricing", r.Pricings, pricingMeta)
	addRowStates(out, "HostBinding", r.Bindings, hostBindingMeta)
	addRowStates(out, "Policy", r.Policies, policyMeta)
	addRowStates(out, "Account", r.Accounts, accountMeta)
	addRowStates(out, "Pool", r.Pools, poolMeta)
	addRowStates(out, "Budget", r.Budgets, budgetMeta)
	addRowStates(out, "Key", r.Keys, keyMeta)
	addRowStates(out, "Team", r.Teams, teamMeta)
	addRowStates(out, "Project", r.Projects, projectMeta)
	addRowStates(out, "ServiceAccount", r.ServiceAccounts, serviceAccountMeta)
	addRowStates(out, "Group", r.Groups, groupMeta)
	addRowStates(out, "Role", r.Roles, roleMeta)
	addRowStates(out, "RoleBinding", r.RoleBindings, roleBindingMeta)
	// Users have no metadata envelope.
	if len(r.Users) > 0 {
		users := make(map[string]rowState, len(r.Users))
		for _, u := range r.Users {
			users[u.Username] = rowState{present: true, updatedAt: u.UpdatedAt}
		}
		out["User"] = users
	}
	return out
}

// Load lists every kind once.
func Load(ctx context.Context, s *Stores) (*Rows, error) {
	r := &Rows{}
	var err error
	if r.Teams, err = s.Team.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list teams: %w", err)
	}
	if r.Projects, err = s.Project.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list projects: %w", err)
	}
	if r.Providers, err = s.Provider.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list providers: %w", err)
	}
	if r.Hosts, err = s.Host.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list hosts: %w", err)
	}
	if r.RateLimits, err = s.RateLimit.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list ratelimits: %w", err)
	}
	if r.HostKeys, err = s.HostKey.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list hostkeys: %w", err)
	}
	if r.Models, err = s.Model.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list models: %w", err)
	}
	if r.Pricings, err = s.Pricing.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list pricings: %w", err)
	}
	if r.Bindings, err = s.HostBinding.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list hostbindings: %w", err)
	}
	if r.Policies, err = s.Policy.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list policies: %w", err)
	}
	if r.Keys, err = s.Key.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list keys: %w", err)
	}
	if r.Accounts, err = s.Account.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list accounts: %w", err)
	}
	if r.Pools, err = s.Pool.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list pools: %w", err)
	}
	if r.Budgets, err = s.Budget.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list budgets: %w", err)
	}
	if r.ServiceAccounts, err = s.ServiceAccount.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list serviceaccounts: %w", err)
	}
	if r.Groups, err = s.Group.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list groups: %w", err)
	}
	if r.Roles, err = s.Role.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list roles: %w", err)
	}
	if r.RoleBindings, err = s.RoleBinding.List(ctx); err != nil {
		return nil, fmt.Errorf("apply: list rolebindings: %w", err)
	}
	if s.Overlay != nil {
		if r.Overlays, err = s.Overlay.List(ctx); err != nil {
			return nil, fmt.Errorf("apply: list overlays: %w", err)
		}
	}
	if s.User != nil {
		if r.Users, err = s.User.List(ctx); err != nil {
			return nil, fmt.Errorf("apply: list users: %w", err)
		}
	}
	return r, nil
}
