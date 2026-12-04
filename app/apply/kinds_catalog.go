package apply

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/budget"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/manifest"
	apppool "github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

// catalogDocs are the catalog and upstream documents of one bundle, by kind.
type catalogDocs struct {
	providers  []*manifest.ProviderDTO
	hosts      []*manifest.HostDTO
	accounts   []*manifest.AccountDTO
	rateLimits []*manifest.RateLimitDTO
	budgets    []*manifest.BudgetDTO
	hostKeys   []*manifest.HostKeyDTO
	pools      []*manifest.PoolDTO
	models     []*manifest.ModelDTO
	pricings   []*manifest.PricingDTO
	bindings   []*manifest.HostBindingDTO
	policies   []*manifest.PolicyDTO
}

// planCatalog plans the kinds in the order their references run: a host
// before its accounts, an account before its keys, keys before the pools
// holding them, and every rate limit, budget, pool and key before the
// policies linking them. Prunes flush in the reverse order.
func (b *builder) planCatalog(ctx context.Context, d catalogDocs) error {
	s := b.opts.Stores
	if err := planKind(ctx, b, kindWiring[manifest.ProviderDTO, provider.Provider]{
		Kind: "Provider", Docs: d.providers, Names: b.idx.Providers, Rows: b.rows.Providers,
		To: manifest.ToProvider, Meta: func(p *provider.Provider) *meta.Metadata { return &p.Meta },
		Upsert: s.Provider.Upsert, Delete: s.Provider.Delete,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.HostDTO, host.Host]{
		Kind: "Host", Docs: d.hosts, Names: b.idx.Hosts, Rows: b.rows.Hosts,
		To: manifest.ToHost, Meta: func(h *host.Host) *meta.Metadata { return &h.Meta },
		Upsert: s.Host.Upsert, Delete: s.Host.Delete,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.AccountDTO, account.Account]{
		Kind: "Account", Docs: realAccountsFirst(d.accounts), Names: b.idx.Accounts, Rows: b.documentedCallerAccounts(d.accounts),
		To: manifest.ToAccount, Meta: func(a *account.Account) *meta.Metadata { return &a.Meta },
		Upsert: b.upsertAccount, Delete: b.deleteAccount,
		Check: b.checkAccount(),
		Keep: func(prev, next *account.Account) error {
			if err := keepAccountPlace(prev, next); err != nil {
				return err
			}
			return b.refs().AccountPayloadLogging(ctx, prev, next)
		},
		CheckCreate: refuseCallerAccountCreate,
		CheckDelete: refuseCallerAccountPrune,
	}); err != nil {
		return err
	}
	b.markPlannedAccountsAbsent()
	if err := b.planShareRevokes(ctx, d.accounts); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.RateLimitDTO, ratelimit.RateLimit]{
		Kind: "RateLimit", Docs: d.rateLimits, Names: b.idx.RateLimits, Rows: b.rows.RateLimits,
		To: manifest.ToRateLimit, Meta: func(r *ratelimit.RateLimit) *meta.Metadata { return &r.Meta },
		Upsert: s.RateLimit.Upsert, Delete: s.RateLimit.Delete,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.BudgetDTO, budget.Budget]{
		Kind: "Budget", Docs: d.budgets, Names: b.idx.Budgets, Rows: b.rows.Budgets,
		To: manifest.ToBudget, Meta: func(x *budget.Budget) *meta.Metadata { return &x.Meta },
		Upsert: s.Budget.Upsert, Delete: s.Budget.Delete,
	}); err != nil {
		return err
	}
	// The host-key rule runs in every load, the boot seed included: a key
	// naming an account at another host is refused, as the API refuses it.
	if err := planKind(ctx, b, kindWiring[manifest.HostKeyDTO, hostkey.HostKey]{
		Kind: "HostKey", Docs: d.hostKeys, Names: b.idx.HostKeys, Rows: b.rows.HostKeys,
		To: manifest.ToHostKey, Meta: func(k *hostkey.HostKey) *meta.Metadata { return &k.Meta },
		Upsert: s.HostKey.Upsert, Delete: s.HostKey.Delete,
		Check: b.refs().HostKey, Keep: func(prev, next *hostkey.HostKey) error {
			keepHostKeySecret(prev, next)
			return nil
		},
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.PoolDTO, apppool.Pool]{
		Kind: "Pool", Docs: d.pools, Names: b.idx.Pools, Rows: b.rows.Pools,
		To: manifest.ToPool, Meta: func(p *apppool.Pool) *meta.Metadata { return &p.Meta },
		Upsert: s.Pool.Upsert, Delete: s.Pool.Delete,
		Check: b.refs().Pool,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.ModelDTO, model.Model]{
		Kind: "Model", Docs: d.models, Names: b.idx.Models, Rows: b.rows.Models,
		To: manifest.ToModel, Meta: func(m *model.Model) *meta.Metadata { return &m.Meta },
		Upsert: s.Model.Upsert, Delete: s.Model.Delete,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.PricingDTO, pricing.Pricing]{
		Kind: "Pricing", Docs: d.pricings, Names: b.idx.Pricings, Rows: b.rows.Pricings,
		To: manifest.ToPricing, Meta: func(p *pricing.Pricing) *meta.Metadata { return &p.Meta },
		Upsert: s.Pricing.Upsert, Delete: s.Pricing.Delete,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.HostBindingDTO, binding.Binding]{
		Kind: "HostBinding", Docs: d.bindings, Names: b.idx.Bindings, Rows: b.rows.Bindings,
		To: manifest.ToHostBinding, Meta: func(x *binding.Binding) *meta.Metadata { return &x.Meta },
		Upsert: s.HostBinding.Upsert, Delete: s.HostBinding.Delete,
	}); err != nil {
		return err
	}
	if err := planKind(ctx, b, kindWiring[manifest.PolicyDTO, policy.Policy]{
		Kind: "Policy", Docs: d.policies, Names: b.idx.Policies, Rows: b.rows.Policies,
		To: manifest.ToPolicy, Meta: func(p *policy.Policy) *meta.Metadata { return &p.Meta },
		Upsert: b.upsertPolicy, Delete: b.deletePolicy,
		Check:       b.checkPolicy(),
		CheckDelete: b.refusePolicyInUse,
	}); err != nil {
		return err
	}
	for _, check := range b.accountPolicyChecks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

// policyPlannedLater reports whether id is a policy this run declares and has not planned yet: accounts plan before pools and pools before policies, so an account naming such a policy is checked once the policies are planned.
func (b *builder) policyPlannedLater(id string) bool {
	if id == "" || b.declared[id] != nil || slices.ContainsFunc(b.rows.Policies, func(p *policy.Policy) bool { return p.Meta.ID == id }) {
		return false
	}
	for _, minted := range b.idx.Policies {
		if minted == id {
			return true
		}
	}
	return false
}

// documentedCallerAccounts is the stored accounts and the caller accounts this run plans that an Account document names, so the document plans as an edit of the account relay makes.
func (b *builder) documentedCallerAccounts(docs []*manifest.AccountDTO) []*account.Account {
	rows := b.rows.Accounts
	for _, d := range docs {
		if planned := b.callerAccounts[b.idx.Accounts[d.Metadata.Name]]; planned != nil {
			rows = append(slices.Clip(rows), planned)
		}
	}
	return rows
}

// markPlannedAccountsAbsent records the caller accounts this run plans as absent when planned, as they are, so Execute does not read their not being stored as a change since the plan.
func (b *builder) markPlannedAccountsAbsent() {
	for i := range b.entries {
		if e := &b.entries[i]; e.Kind == "Account" && b.callerAccounts[e.ID] != nil {
			e.prev = rowState{}
		}
	}
}

// upsertAccount writes a; a policy this run creates has no row yet, so a keeps the policy it had until upsertPolicy writes that one and sets it. A caller account this run plans is made by the account writer, then given its policy.
func (b *builder) upsertAccount(ctx context.Context, a *account.Account) error {
	id := a.Spec.PolicyID
	policyStored := id == "" || slices.ContainsFunc(b.rows.Policies, func(p *policy.Policy) bool { return p.Meta.ID == id })
	if b.callerAccounts[a.Meta.ID] != nil {
		made, err := b.ensureCallerAccounts(ctx, []string{a.Meta.ID})
		if err != nil {
			return err
		}
		if policyStored {
			return b.opts.Stores.Account.SetPolicy(ctx, made[0], id)
		}
		if b.policyWaiters == nil {
			b.policyWaiters = map[string][]string{}
		}
		b.policyWaiters[id] = append(b.policyWaiters[id], made[0])
		return nil
	}
	if policyStored {
		return b.opts.Stores.Account.Upsert(ctx, a)
	}
	held := *a
	held.Spec.PolicyID = ""
	if prev := storedByID(b.rows.Accounts, func(x *account.Account) *meta.Metadata { return &x.Meta })[a.Meta.ID]; prev != nil {
		held.Spec.PolicyID = prev.Spec.PolicyID
	}
	if b.policyWaiters == nil {
		b.policyWaiters = map[string][]string{}
	}
	b.policyWaiters[id] = append(b.policyWaiters[id], a.Meta.ID)
	return b.opts.Stores.Account.Upsert(ctx, &held)
}

// upsertPolicy writes p, then sets it on the accounts upsertAccount held it back from.
func (b *builder) upsertPolicy(ctx context.Context, p *policy.Policy) error {
	if err := b.opts.Stores.Policy.Upsert(ctx, p); err != nil {
		return err
	}
	for _, id := range b.policyWaiters[p.Meta.ID] {
		if err := b.opts.Stores.Account.SetPolicy(ctx, id, p.Meta.ID); err != nil {
			return err
		}
	}
	return nil
}

// deletePolicy deletes policy id once the accounts this run prunes let go of it: prunes flush policies before accounts, and an account naming a policy holds it.
func (b *builder) deletePolicy(ctx context.Context, id string) error {
	pruned := b.prunedIDs("Account")
	for _, a := range b.rows.Accounts {
		if a.Spec.PolicyID == id && pruned[a.Meta.ID] {
			if err := b.opts.Stores.Account.SetPolicy(ctx, a.Meta.ID, ""); err != nil {
				return err
			}
		}
	}
	return b.opts.Stores.Policy.Delete(ctx, id)
}

// refusePolicyInUse refuses pruning a policy an account still names after this run, as the control API's delete refuses it.
func (b *builder) refusePolicyInUse(p *policy.Policy) error {
	pruned := b.prunedIDs("Account")
	for _, a := range afterRun(b, b.rows.Accounts, func(x *account.Account) *meta.Metadata { return &x.Meta }) {
		if a.Spec.PolicyID == p.Meta.ID && !pruned[a.Meta.ID] {
			return fmt.Errorf("account %q still names it in spec.policy: set another policy on the account, or prune the account too", a.Meta.Name)
		}
	}
	return nil
}

// prunedIDs is the ids of the rows of kind this run prunes.
func (b *builder) prunedIDs(kind string) map[string]bool {
	out := map[string]bool{}
	for _, entries := range b.deletes {
		for _, e := range entries {
			if e.Kind == kind {
				out[e.ID] = true
			}
		}
	}
	return out
}

// checkPolicy is refcheck's policy rules, with the links the stored row already holds under the same owner kept (refcheck.Checker.Held).
func (b *builder) checkPolicy() func(context.Context, *policy.Policy) error {
	if b.opts.Authz == nil {
		return nil
	}
	c := b.refs()
	stored := storedByID(b.rows.Policies, func(p *policy.Policy) *meta.Metadata { return &p.Meta })
	return func(ctx context.Context, p *policy.Policy) error {
		c := c
		if prev := stored[p.Meta.ID]; prev != nil && prev.Meta.Owner == p.Meta.Owner {
			c.Held = refcheck.PolicyLinks(prev)
		}
		return c.Policy(ctx, p)
	}
}

// keepAccountPlace keeps what relay decides about a caller account (its owner, holder, closed mark and kind), so a document edits only its display fields, payload logging and policy; a document cannot give it a host or turn a provider account into one. A share keeps the account it was shared from and its receiver.
func keepAccountPlace(prev, next *account.Account) error {
	if prev.IsProvider() != next.IsProvider() {
		return fmt.Errorf("spec.host cannot be added to or removed from an account; a caller account has none and a provider account keeps its own")
	}
	if prev.Spec.SourceAccountID != next.Spec.SourceAccountID || (prev.IsShared() && prev.Receiver() != next.Receiver()) {
		return fmt.Errorf("spec.sourceAccount and the receiver of a share are fixed: delete the share and share the account again")
	}
	if !prev.IsProvider() {
		next.Meta.Owner, next.Spec.Holder = prev.Meta.Owner, prev.Spec.Holder
		next.Spec.Closed, next.FollowsRoleBindings = prev.Spec.Closed, prev.FollowsRoleBindings
	}
	next.Spec.Kind = next.DerivedKind()
	return nil
}

// realAccountsFirst orders the documents so a real account is planned, and written, before the shares naming it.
func realAccountsFirst(docs []*manifest.AccountDTO) []*manifest.AccountDTO {
	out := slices.Clone(docs)
	slices.SortStableFunc(out, func(a, b *manifest.AccountDTO) int {
		return cmp.Compare(boolRank(a.Spec.SourceAccount != ""), boolRank(b.Spec.SourceAccount != ""))
	})
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// checkAccount runs the account rules and, for a share this run creates, the rules POST /accounts/{ref}/shares runs: who shares, and a receiver the caller sees that does not already reach the account. Which policy an account may name is a rule of the rows, not of the caller, so the seed and the CLI run that one too.
func (b *builder) checkAccount() func(context.Context, *account.Account) error {
	policyRefs := b.refs()
	check := refsFor(b, refcheck.Checker.Account)
	stored := storedByID(b.rows.Accounts, func(x *account.Account) *meta.Metadata { return &x.Meta })
	return func(ctx context.Context, a *account.Account) error {
		prev := stored[a.Meta.ID]
		if b.policyPlannedLater(a.Spec.PolicyID) {
			name := a.Meta.Name
			b.accountPolicyChecks = append(b.accountPolicyChecks, func() error {
				if err := policyRefs.AccountPolicyChange(ctx, prev, a); err != nil {
					return &InvalidError{Kind: "Account", Name: name, Err: err}
				}
				return nil
			})
		} else if err := policyRefs.AccountPolicyChange(ctx, prev, a); err != nil {
			return err
		}
		if check == nil {
			return nil
		}
		if err := check(ctx, a); err != nil {
			return err
		}
		ok := prev != nil
		var owner meta.Owner
		if ok {
			owner = prev.Meta.Owner
		}
		if !a.IsShared() {
			// A new provider account of a user, or one moved to a user, must find that user's personal account on, as the control API requires.
			if !ok || owner != a.Meta.Owner {
				return b.refs().PersonalProviderAccount(ctx, a)
			}
			return nil
		}
		if ok {
			return nil
		}
		c := b.refs()
		if src := c.Rows.Account(ctx, a.Spec.SourceAccountID); src != nil {
			return c.Share(ctx, src, a)
		}
		return nil
	}
}

// refuseCallerAccountCreate leaves caller accounts to relay, as the control API does: a document creates provider accounts only.
func refuseCallerAccountCreate(a *account.Account) error {
	if a.IsProvider() {
		return nil
	}
	return fmt.Errorf("spec.host is required: relay keeps the team, project, personal, member and service accounts itself")
}

// refuseCallerAccountPrune deletes a caller account only once it is a closed member account, as the control API does; the rest go with the row they stand for.
func refuseCallerAccountPrune(a *account.Account) error {
	if a.IsProvider() || (a.DerivedKind() == account.KindMember && a.Spec.Closed) {
		return nil
	}
	return fmt.Errorf("relay keeps this account while its %s exists", a.Meta.Owner.Kind)
}

// keepHostKeySecret keeps the stored secret of a stored or oauth host key
// whose document carries no value, as an export does; Store.Upsert leaves
// the ciphertext untouched when it sees KeepStoredValue and no Value.
func keepHostKeySecret(prev, next *hostkey.HostKey) {
	kind := next.Spec.ValueFrom.Kind
	if next.Spec.Value != "" || kind != prev.Spec.ValueFrom.Kind ||
		(kind != hostkey.ValueKindStored && kind != hostkey.ValueKindOAuth) {
		return
	}
	next.Resolved = prev.Resolved
	next.KeepStoredValue = true
}
