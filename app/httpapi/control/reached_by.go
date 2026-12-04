// GET /{plural}/{ref}/reached-by: the lanes whose plans use a row, read from the loaded caller plans, so reach by ownership and every hop between a lane and the row count, where /references sees one field link.

package control

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/budget"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/engine"
	"github.com/wyolet/relay/pkg/meta"
)

// agentTypeLabel is the service account label the UI's agent form writes.
const agentTypeLabel = "sa-type"

// ReachedBy is the lanes whose plans use one row.
type ReachedBy struct {
	Lanes  []ReachedByLane `json:"lanes"  doc:"Lanes whose plan uses the row, by holder kind, holder name, then account name."`
	Hidden int             `json:"hidden" doc:"Lanes using the row whose account or holder the caller may not read: counted, not listed."`
}

// ReachedByLane is one lane using the row and one way it gets there.
type ReachedByLane struct {
	Account LimitsAccount    `json:"account"           doc:"The lane's account."`
	Holder  *ReachedByHolder `json:"holder,omitempty"  doc:"Who acts in the lane; omitted for a provider account used as a lane."`
	Path    []ReachedByHop   `json:"path"              doc:"The first way found from the lane to the row, lane first and ending at the row: the lane's rungs inner first, then its pools in failover order. Empty when the row is the lane's own account."`
	Enabled bool             `json:"enabled"           doc:"False when the lane refuses every request: a disabled policy, holder, team or project on its ladder, a closed account, or personal accounts turned off."`
	Refusal string           `json:"refusal,omitempty" doc:"The code a request in the lane is refused with, when enabled is false."`
}

// ReachedByHolder is the service account or user acting in a lane.
type ReachedByHolder struct {
	Kind  string `json:"kind"            enum:"service-account,user" doc:"A service account, or a user for a personal or member account."`
	ID    string `json:"id"              doc:"Id of the service account or user."`
	Name  string `json:"name"            doc:"The service account's display name (its slug when it has none), or the user's username."`
	Label string `json:"label,omitempty" doc:"The service account's sa-type label, agent for one the agent form made."`
}

// ReachedByHop is one step from a lane toward the row.
type ReachedByHop struct {
	Kind  plan.HopKind `json:"kind"            enum:"owner,policy,pool,share,everyCredential,credential,account,budget,rateLimit" doc:"owner: a team, project or user rung the lane climbs, or the scope owning a credential reached by ownership; policy: a policy bound to the account before it; pool: a pool the policy links; everyCredential: no rung links pools, so the lane reaches every credential its scopes own; share: a shared account the credential is reached through; account: a provider account or a team's, project's or personal account; credential: a host key; budget, rateLimit: what the policy before it links."`
	Scope string       `json:"scope,omitempty" enum:"team,project,user,organization,system" doc:"The scope an owner hop stands for."`
	ID    string       `json:"id,omitempty"    doc:"Id of the row or scope; omitted when the caller may not read it."`
	Name  string       `json:"name,omitempty"  doc:"Slug of the row or scope, a user's username; omitted when the caller may not read it."`
}

type reachedByOut struct {
	Body ReachedBy
}

// findRow resolves a ref to a row the caller may read; nil when there is none.
type findRow func(ctx context.Context, az authz.Authorizer, v *engine.View, ref string) *meta.Metadata

func readableRow[T any](singular string, metaOf func(*T) *meta.Metadata) findRow {
	return func(ctx context.Context, az authz.Authorizer, v *engine.View, ref string) *meta.Metadata {
		row := byRef[T](v, ref)
		if row == nil {
			return nil
		}
		if m := metaOf(row); visibleTo(ctx, az, singular, m.ID, m.Owner) {
			return m
		}
		return nil
	}
}

func readableAccount(ctx context.Context, az authz.Authorizer, v *engine.View, ref string) *meta.Metadata {
	if a := byRef[account.Account](v, ref); a != nil && mayReadAccount(ctx, az, a, ref) {
		return &a.Meta
	}
	return nil
}

var reachedByKinds = []struct {
	plural string
	kind   engine.Kind
	find   findRow
}{
	{"host-keys", plan.KindCredential, readableRow("host-key", func(r *hostkey.HostKey) *meta.Metadata { return &r.Meta })},
	{"accounts", plan.KindAccount, readableAccount},
	{"pools", plan.KindPool, readableRow("pool", func(r *pool.Pool) *meta.Metadata { return &r.Meta })},
	{"policies", plan.KindPolicy, readableRow("policy", func(r *policy.Policy) *meta.Metadata { return &r.Meta })},
	{"budgets", plan.KindBudget, readableRow("budget", func(r *budget.Budget) *meta.Metadata { return &r.Meta })},
	{"rate-limits", plan.KindRateLimit, readableRow("rate-limit", func(r *ratelimit.RateLimit) *meta.Metadata { return &r.Meta })},
}

func registerReachedBy(api huma.API, d Deps, protect huma.Middlewares) {
	for _, k := range reachedByKinds {
		singular := authz.Singular(k.plural)
		huma.Register(api, huma.Operation{
			OperationID: singular + "_reached_by", Method: http.MethodGet, Path: "/" + k.plural + "/{ref}/reached-by",
			Summary:     "List the lanes that use this " + singular,
			Description: "Every lane (an account requests run in) whose plan uses the " + singular + ", worked out from the plans loaded now, refused lanes included: reach by ownership, shares and every hop between the lane and the row count, where references sees one field link. Lanes whose account or holder the caller may not read are counted in hidden, and a hop through a row the caller may not read carries no id or name. {ref} is a slug or id.",
			Tags:        []string{k.plural}, Middlewares: protect, Errors: []int{401, 404, 503},
		}, func(ctx context.Context, in *refInput) (*reachedByOut, error) {
			v, err := planView(d)
			if err != nil {
				return nil, err
			}
			row := k.find(ctx, d.Authz, v, in.Ref)
			if row == nil {
				return nil, huma.Error404NotFound(singular + " " + strconv.Quote(in.Ref) + " not found")
			}
			uses, err := plan.ReachedBy(ctx, v, k.kind, row)
			if err != nil {
				return nil, err
			}
			return &reachedByOut{Body: reachedByView{ctx, d.Authz, v}.project(uses)}, nil
		})
	}
}

// reachedByView projects lane uses for a caller, naming only rows they may read.
type reachedByView struct {
	ctx context.Context
	az  authz.Authorizer
	v   *engine.View
}

func (rv reachedByView) project(uses []plan.LaneUse) ReachedBy {
	out := ReachedBy{Lanes: []ReachedByLane{}}
	for _, u := range uses {
		lane := u.Plan.Lane
		holder, seen := rv.holder(lane)
		if !seen || !rv.laneReadable(lane) {
			out.Hidden++
			continue
		}
		l := ReachedByLane{Account: limitsAccount(lane), Holder: holder, Path: make([]ReachedByHop, 0, len(u.Path)), Enabled: u.Plan.Refused == nil}
		if r := u.Plan.Refused; r != nil {
			l.Refusal = r.Code
		}
		for _, h := range u.Path {
			l.Path = append(l.Path, rv.hop(lane, h))
		}
		out.Lanes = append(out.Lanes, l)
	}
	slices.SortFunc(out.Lanes, func(a, b ReachedByLane) int {
		var ha, hb ReachedByHolder
		if a.Holder != nil {
			ha = *a.Holder
		}
		if b.Holder != nil {
			hb = *b.Holder
		}
		if c := strings.Compare(ha.Kind, hb.Kind); c != 0 {
			return c
		}
		if c := strings.Compare(ha.Name, hb.Name); c != 0 {
			return c
		}
		if c := strings.Compare(a.Account.Name, b.Account.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Account.ID, b.Account.ID)
	})
	return out
}

func (rv reachedByView) laneReadable(lane *account.Account) bool {
	if h := lane.Spec.Holder; h != nil && h.Kind == account.HolderUser && isCaller(rv.ctx, h.ID) {
		return true
	}
	return visibleTo(rv.ctx, rv.az, "account", lane.Meta.ID, lane.Meta.Owner)
}

// holder is who acts in lane, and whether the caller may read them. A user is named to whoever reads the lane, as an account read names its holder.
func (rv reachedByView) holder(lane *account.Account) (*ReachedByHolder, bool) {
	h := lane.Spec.Holder
	if lane.IsProvider() || h == nil {
		return nil, true
	}
	switch h.Kind {
	case account.HolderServiceAccount:
		sa := engine.Get[serviceaccount.ServiceAccount](rv.v, h.ID)
		if sa == nil || !visibleTo(rv.ctx, rv.az, "service-account", sa.Meta.ID, sa.Meta.Owner) {
			return nil, false
		}
		return &ReachedByHolder{Kind: "service-account", ID: sa.Meta.ID, Name: label(sa.Meta), Label: sa.Meta.Labels[agentTypeLabel]}, true
	case account.HolderUser:
		out := &ReachedByHolder{Kind: "user", ID: h.ID}
		if u := engine.Get[user.User](rv.v, h.ID); u != nil {
			out.Name = u.Username
		}
		return out, true
	}
	return nil, false
}

// hopKinds are the API kinds of the rows a hop goes through, for the read check.
var hopKinds = map[plan.HopKind]string{
	plan.HopPolicy: "policy", plan.HopPool: "pool", plan.HopShare: "account", plan.HopAccount: "account",
	plan.HopCredential: "host-key", plan.HopBudget: "budget", plan.HopRateLimit: "rate-limit",
}

func (rv reachedByView) hop(lane *account.Account, h plan.Hop) ReachedByHop {
	out := ReachedByHop{Kind: h.Kind}
	if h.Kind == plan.HopOwner {
		out.Scope = string(h.Scope.Kind)
		out.ID, out.Name = rv.scopeName(lane, h.Scope)
		return out
	}
	if r := h.Row; r != nil && visibleTo(rv.ctx, rv.az, hopKinds[h.Kind], r.ID, r.Owner) {
		out.ID, out.Name = r.ID, r.Name
	}
	return out
}

// scopeName is the id and name of a team, project or user scope the caller may read; a user is read with the lane they own.
func (rv reachedByView) scopeName(lane *account.Account, o meta.Owner) (id, name string) {
	switch o.Kind {
	case meta.OwnerTeam:
		if t := engine.Get[team.Team](rv.v, o.ID); t != nil && visibleTo(rv.ctx, rv.az, "team", t.Meta.ID, t.Meta.Owner) {
			return t.Meta.ID, t.Meta.Name
		}
	case meta.OwnerProject:
		if p := engine.Get[project.Project](rv.v, o.ID); p != nil && visibleTo(rv.ctx, rv.az, "project", p.Meta.ID, p.Meta.Owner) {
			return p.Meta.ID, p.Meta.Name
		}
	case meta.OwnerUser:
		if u := engine.Get[user.User](rv.v, o.ID); u != nil && lane.Meta.Owner == o {
			return u.ID, u.Username
		}
	}
	return "", ""
}
