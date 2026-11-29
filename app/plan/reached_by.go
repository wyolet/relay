// Which lanes use one row, read from the caller plans a view holds: the plans the request path routes by, so the answer cannot drift from routing. Each lane is listed once, with the first way found from it to the row: its own rungs inner first, then its pools in failover order.

package plan

import (
	"context"

	"github.com/wyolet/relay/app/limits"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/engine"
	"github.com/wyolet/relay/pkg/meta"
)

// HopKind names one step of the way from a lane to a row.
type HopKind string

const (
	// HopOwner is a scope the lane climbs or whose credentials it reaches by ownership; Scope names it.
	HopOwner  HopKind = "owner"
	HopPolicy HopKind = "policy"
	HopPool   HopKind = "pool"
	// HopShare is a shared account the credentials are reached through.
	HopShare HopKind = "share"
	// HopEveryCredential is reach with no rung linking pools: every credential the lane's scopes own.
	HopEveryCredential HopKind = "everyCredential"
	HopCredential      HopKind = "credential"
	HopAccount         HopKind = "account"
	HopBudget          HopKind = "budget"
	HopRateLimit       HopKind = "rateLimit"
)

// Hop is one step from a lane toward a row. Row is the row it goes through; nil for HopEveryCredential and HopOwner, whose Scope names the scope.
type Hop struct {
	Kind  HopKind
	Row   *meta.Metadata
	Scope meta.Owner
}

// LaneUse is one lane whose plan uses a row, and a way from the lane to it, lane first and ending at the row; empty when the row is the lane's own account.
type LaneUse struct {
	Plan *CallerPlan
	Path []Hop
}

// ReachedBy lists the lanes in v whose caller plans use row, of kind KindCredential, KindAccount, KindPool, KindPolicy, KindBudget or KindRateLimit: a credential a reached pool holds; an account that is the lane, a rung above it, or one a reached credential draws on, shared or real; a pool the lane reaches; a policy on one of its rungs or bound to an account it draws on; a budget or rate limit such a policy links, disabled or not. Refused lanes are listed too. It stops with ctx's error once ctx ends.
func ReachedBy(ctx context.Context, v *engine.View, kind engine.Kind, row *meta.Metadata) ([]LaneUse, error) {
	t := usedRow{kind: kind, id: row.ID, row: row}
	var out []LaneUse
	for cp := range engine.All[CallerPlan](v) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if cp.Lane == nil {
			continue
		}
		if path, ok := t.pathFrom(cp); ok {
			out = append(out, LaneUse{Plan: cp, Path: path})
		}
	}
	return out, nil
}

type usedRow struct {
	kind engine.Kind
	id   string
	row  *meta.Metadata
}

func (t usedRow) pathFrom(cp *CallerPlan) ([]Hop, bool) {
	if t.kind == KindAccount && cp.Lane.Meta.ID == t.id {
		return []Hop{}, true
	}
	for i := len(cp.Rungs) - 1; i >= 0; i-- {
		r := &cp.Rungs[i]
		at := rungHops(cp, i)
		if t.kind == KindAccount && i != rungLane && r.Account != nil && r.Account.Meta.ID == t.id {
			return append(at, Hop{Kind: HopAccount, Row: &r.Account.Meta}), true
		}
		if r.Policy != nil {
			if path, ok := t.viaPolicy(at, r.Policy.Policy); ok {
				return path, true
			}
		}
	}
	for _, p := range cp.Pools {
		at := poolHops(cp, p)
		if t.kind == KindPool && p.Pool != nil && p.Pool.Meta.ID == t.id {
			return at, true
		}
		for _, s := range p.Slots {
			if path, ok := t.viaSlot(cp, at, s); ok {
				return path, true
			}
		}
	}
	return nil, false
}

// viaPolicy is the way through p to the row when p is it or links it.
func (t usedRow) viaPolicy(at []Hop, p *policy.Policy) ([]Hop, bool) {
	path := append(at[:len(at):len(at)], Hop{Kind: HopPolicy, Row: &p.Meta})
	switch t.kind {
	case KindPolicy:
		if p.Meta.ID == t.id {
			return path, true
		}
	case KindBudget:
		for _, l := range p.Spec.Budgets {
			if l.BudgetID == t.id {
				return append(path, Hop{Kind: HopBudget, Row: t.row}), true
			}
		}
	case KindRateLimit:
		for _, l := range p.Spec.RateLimits {
			if l.RateLimitID == t.id {
				return append(path, Hop{Kind: HopRateLimit, Row: t.row}), true
			}
		}
	}
	return nil, false
}

// viaSlot is the way through one reached credential to the row: the shared account it is reached through and the provider account it draws on, the lane's own left out, then the credential; or the policy either account is bound to.
func (t usedRow) viaSlot(cp *CallerPlan, at []Hop, s *KeySlot) ([]Hop, bool) {
	path := at[:len(at):len(at)]
	for _, up := range []struct {
		kind HopKind
		rung *Rung
	}{{HopShare, &s.Via}, {HopAccount, &s.Upstream}} {
		a := up.rung.Account
		if a == nil {
			continue
		}
		if a.Meta.ID != cp.Lane.Meta.ID {
			path = append(path, Hop{Kind: up.kind, Row: &a.Meta})
		}
		if t.kind == KindAccount && a.Meta.ID == t.id {
			return path, true
		}
		if ep := up.rung.Policy; ep != nil {
			if out, ok := t.viaPolicy(path, ep.Policy); ok {
				return out, true
			}
		}
	}
	if t.kind == KindCredential && s.Credential.Meta.ID == t.id {
		return append(path, Hop{Kind: HopCredential, Row: &s.Credential.Meta}), true
	}
	return nil, false
}

// rungHops is the way from the lane to rung i: the scope it stands for, none for the lane's own.
func rungHops(cp *CallerPlan, i int) []Hop {
	r := &cp.Rungs[i]
	switch {
	case i == rungLane:
		return nil
	case r.Kind == limits.RungPersonal:
		return []Hop{{Kind: HopOwner, Scope: meta.Owner{Kind: meta.OwnerUser, ID: cp.Lane.Meta.Owner.ID}}}
	case r.Kind == limits.RungProject:
		return []Hop{{Kind: HopOwner, Scope: meta.Owner{Kind: meta.OwnerProject, ID: r.ScopeID}}}
	}
	return []Hop{{Kind: HopOwner, Scope: meta.Owner{Kind: meta.OwnerTeam, ID: r.ScopeID}}}
}

// poolHops is the way from the lane to a pool it reaches: the policy of the rung that links it, then the pool; for a credential reached by ownership, everyCredential and the scope owning it.
func poolHops(cp *CallerPlan, p *PoolPlan) []Hop {
	if p.Pool == nil {
		hops := []Hop{{Kind: HopEveryCredential}}
		if !cp.Lane.IsProvider() && len(p.Slots) > 0 {
			hops = append(hops, Hop{Kind: HopOwner, Scope: p.Slots[0].Credential.Meta.Owner})
		}
		return hops
	}
	var hops []Hop
	if cp.linkedAt >= 0 {
		hops = append(rungHops(cp, cp.linkedAt), Hop{Kind: HopPolicy, Row: &cp.Rungs[cp.linkedAt].Policy.Policy.Meta})
	}
	return append(hops, Hop{Kind: HopPool, Row: &p.Pool.Meta})
}
