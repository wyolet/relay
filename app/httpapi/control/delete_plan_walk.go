package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/pkg/meta"
)

// Reasons a delete plan blocks on a row.
const (
	blockUsesPolicy        = "uses_policy"
	blockLinksBudget       = "links_budget"
	blockLinksRateLimit    = "links_rate_limit"
	blockLinksPool         = "links_pool"
	blockNamesSecret       = "names_secret"
	blockRequiredReference = "required_reference"
	blockLastEntry         = "last_entry"
	blockNotPermitted      = "not_permitted"
)

// What a delete plan does to a row that stays.
const (
	changeDropsEntry   = "drops_entry"
	changeClearsField  = "clears_field"
	changeMovesAccount = "moves_account"
)

// planKey names one row of a plan.
type planKey struct{ kind, id string }

// planNode is a row the delete takes along: the target, or a row found pointing at one already taken.
type planNode struct {
	item referenceItem
	// parent is the row item points at; the target has none.
	parent   planKey
	implicit bool
	m        *meta.Metadata
	row      any
	// refused is the error the row's own delete checks answered; the row then blocks.
	refused error
}

// refEffect is what deleting a row does to a row pointing at it.
type refEffect int

const (
	effectGoes refEffect = iota
	effectDropsEntry
	effectClearsField
	effectMovesAccount
	effectBlocks
)

// refRule is how one reference is settled.
type refRule struct {
	effect refEffect
	reason string
	// revoked marks a change a share's revoke makes: like the revoke itself, it asks the caller nothing of the row (app/share).
	revoked bool
}

// outsideRef is a reference to a row the delete takes, found on a row that may stay.
type outsideRef struct {
	item referenceItem
	at   planKey
	rule refRule
}

// ruleFor settles a reference the scans found from it to parent. A field the table does not know blocks.
func ruleFor(parent *planNode, it referenceItem) refRule {
	share := false
	if a, ok := parent.row.(*account.Account); ok {
		share = a.IsShared()
	}
	switch it.Via {
	case "metadata.owner.id", "spec.hostId", "spec.teamId", "spec.projectId", "spec.scope",
		"spec.principal.id", "spec.sourceAccountId", "spec.modelId", "spec.holder.id", "resourceId":
		return refRule{effect: effectGoes}
	case "spec.accountId":
		switch {
		case it.Kind == "host-key":
			return refRule{effect: effectBlocks, reason: blockRequiredReference}
		case share:
			return refRule{effect: effectMovesAccount, revoked: true}
		}
		return refRule{effect: effectGoes}
	case "spec.policyId":
		return refRule{effect: effectBlocks, reason: blockUsesPolicy}
	case "spec.subjects", "spec.targetModels", "spec.credentialIds", "roles":
		return refRule{effect: effectDropsEntry}
	case "spec.accountIds":
		return refRule{effect: effectDropsEntry, revoked: share}
	case "spec.pricingId":
		return refRule{effect: effectClearsField}
	case "spec.rateLimits[].rateLimitId":
		return refRule{effect: effectBlocks, reason: blockLinksRateLimit}
	case "spec.poolIds":
		return refRule{effect: effectBlocks, reason: blockLinksPool}
	case "spec.budgets[].budgetId":
		return refRule{effect: effectBlocks, reason: blockLinksBudget}
	}
	if it.Kind == "settings" {
		return refRule{effect: effectBlocks, reason: blockNamesSecret}
	}
	return refRule{effect: effectBlocks, reason: blockRequiredReference}
}

// sharePoolScans are the kinds whose dropped-link scan reports the pools of the shares they received; the walk reaches those pools through the shares.
var sharePoolScans = map[string]bool{"team": true, "project": true, "service-account": true}

// takenRow is a row a delete takes along that no references scan lists.
type takenRow struct {
	item     referenceItem
	implicit bool
}

// takenAlong lists what a team's, project's or service account's delete takes that the references scans leave out: the caller accounts relay keeps for it (implicit), and the shares it received.
func takenAlong(ctx context.Context, d Deps, kind, id string) ([]takenRow, error) {
	if d.Stores.Account == nil {
		return nil, nil
	}
	var mine func(*account.Account) (via string, ok bool)
	switch kind {
	case "team", "project":
		owner := meta.Owner{Kind: meta.OwnerKind(kind), ID: id}
		mine = func(a *account.Account) (string, bool) {
			return "metadata.owner.id", a.Meta.Owner == owner && (a.IsShared() || !a.IsProvider())
		}
	case "service-account":
		mine = func(a *account.Account) (string, bool) {
			h := a.Spec.Holder
			return "spec.holder.id", h != nil && h.Kind == account.HolderServiceAccount && h.ID == id
		}
	default:
		return nil, nil
	}
	accounts, err := d.Stores.Account.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	var out []takenRow
	for _, a := range accounts {
		via, ok := mine(a)
		if !ok {
			continue
		}
		out = append(out, takenRow{
			item:     referenceItem{Kind: "account", ID: a.Meta.ID, Name: a.Meta.Name, Via: via, owner: a.Meta.Owner},
			implicit: !a.IsShared(),
		})
	}
	return out, nil
}

// deletePlanner walks what deleting one row takes along, edits and is blocked by. Its Deps ask with the unaudited authorizer: its checks are probes, not the request's decision.
type deletePlanner struct {
	d       Deps
	nodes   map[planKey]*planNode
	order   []planKey
	outside []outsideRef
}

// planDelete computes the plan of deleting target, whose own delete checks the caller already passed.
func (d Deps) planDelete(ctx context.Context, target *planNode) (*deletePlan, error) {
	pd := d
	pd.Authz = unaudited(d.Authz)
	p := &deletePlanner{d: pd, nodes: map[planKey]*planNode{}}
	k := planKey{target.item.Kind, target.item.ID}
	p.nodes[k] = target
	p.order = append(p.order, k)
	if err := p.walk(ctx); err != nil {
		return nil, err
	}
	return p.settle(ctx)
}

// walk adds every row each taken row takes along, and keeps every other reference to it for settle.
func (p *deletePlanner) walk(ctx context.Context) error {
	for i := 0; i < len(p.order); i++ {
		k := p.order[i]
		n := p.nodes[k]
		taken, err := takenAlong(ctx, p.d, k.kind, k.id)
		if err != nil {
			return err
		}
		for _, t := range taken {
			if err := p.add(ctx, t.item, k, t.implicit); err != nil {
				return err
			}
		}
		items, err := p.referencesTo(ctx, k)
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.Kind == k.kind && it.ID == k.id {
				continue
			}
			r := ruleFor(n, it)
			if r.effect == effectGoes {
				if err := p.add(ctx, it, k, false); err != nil {
					return err
				}
				continue
			}
			p.outside = append(p.outside, outsideRef{item: it, at: k, rule: r})
		}
	}
	return nil
}

// referencesTo runs the references and dropped-link scans of k.
func (p *deletePlanner) referencesTo(ctx context.Context, k planKey) ([]referenceItem, error) {
	var items []referenceItem
	if scan, ok := referenceScans[k.kind]; ok {
		more, err := scan(ctx, p.d, k.id)
		if err != nil {
			return nil, err
		}
		items = append(items, more...)
	}
	if scan, ok := droppedLinkScans[k.kind]; ok && !sharePoolScans[k.kind] {
		more, err := scan(ctx, p.d, k.id)
		if err != nil {
			return nil, err
		}
		items = append(items, more...)
	}
	return items, nil
}

// add takes it along with parent, reading it as stored; a row already taken, or no longer stored, is left.
func (p *deletePlanner) add(ctx context.Context, it referenceItem, parent planKey, implicit bool) error {
	k := planKey{it.Kind, it.ID}
	if _, ok := p.nodes[k]; ok {
		return nil
	}
	pk, ok := planKinds[it.Kind]
	if !ok || pk.remove == nil {
		return fmt.Errorf("delete plan: no delete for a %s row", it.Kind)
	}
	m, row, err := pk.read(ctx, p.d, it.ID)
	if err != nil {
		return fmt.Errorf("read %s %s: %w", it.Kind, it.ID, err)
	}
	if m == nil {
		return nil
	}
	p.nodes[k] = &planNode{item: it, parent: parent, implicit: implicit, m: m, row: row}
	p.order = append(p.order, k)
	return nil
}

func (p *deletePlanner) has(kind, id string) bool {
	_, ok := p.nodes[planKey{kind, id}]
	return ok
}

// gone matches the rows the delete takes, as references name them.
func (p *deletePlanner) gone() goneRows {
	ids, groups, roles := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for k, n := range p.nodes {
		switch k.kind {
		case "overlay":
			continue
		case "group":
			groups[n.m.Name] = true
		case "role":
			roles[n.m.Name] = true
		}
		ids[k.id] = true
	}
	return goneRows{
		id: func(id string) bool { return ids[id] },
		subject: func(s rolebinding.Subject) bool {
			switch s.Kind {
			case rolebinding.SubjectServiceAccount:
				return p.has("service-account", s.ID)
			case rolebinding.SubjectGroup:
				return groups[s.Name]
			}
			return false
		},
		role: func(name string) bool { return roles[name] },
	}
}

// planChange is a row that stays and loses its references to the rows the delete takes, through one field.
type planChange struct {
	item   referenceItem
	at     planKey
	effect refEffect
	// checked: some reference is not a share revoke's, so the row's update checks run.
	checked bool
	m       *meta.Metadata
}

// planBlock is a row the delete would leave broken, and the taken row it points at.
type planBlock struct {
	item   referenceItem
	reason string
	at     planKey
}

// deletePlan is a computed plan: the rows it deletes in delete order (the target first among its rank), the changes, the blocks, and the body answered.
type deletePlan struct {
	target  *planNode
	deletes []*planNode
	changes []*planChange
	blocks  []planBlock
	gone    goneRows
	body    DeletePlan
}

// settle checks every taken row's delete, settles every reference from a row that stays, and builds the answer.
func (p *deletePlanner) settle(ctx context.Context) (*deletePlan, error) {
	plan := &deletePlan{target: p.nodes[p.order[0]], gone: p.gone()}
	for _, k := range p.order[1:] {
		n := p.nodes[k]
		if !n.implicit {
			err := planKinds[k.kind].mayDelete(ctx, p.d, n.m, n.row)
			if ok, ferr := probeAllowed(err); ferr != nil {
				return nil, ferr
			} else if !ok {
				n.refused = err
				plan.blocks = append(plan.blocks, planBlock{item: n.item, reason: blockNotPermitted, at: n.parent})
				continue
			}
		}
		plan.deletes = append(plan.deletes, n)
	}
	changes := map[string]*planChange{}
	var changeOrder []string
	for _, ref := range p.outside {
		if p.has(ref.item.Kind, ref.item.ID) {
			continue
		}
		if ref.rule.effect == effectBlocks {
			plan.blocks = append(plan.blocks, planBlock{item: ref.item, reason: ref.rule.reason, at: ref.at})
			continue
		}
		key := ref.item.Kind + "\x00" + ref.item.ID + "\x00" + ref.item.Via
		c, ok := changes[key]
		if !ok {
			c = &planChange{item: ref.item, at: ref.at, effect: ref.rule.effect}
			changes[key] = c
			changeOrder = append(changeOrder, key)
		}
		c.checked = c.checked || !ref.rule.revoked
	}
	for _, key := range changeOrder {
		c := changes[key]
		reason, err := p.changeRefusal(ctx, c, plan.gone)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			plan.blocks = append(plan.blocks, planBlock{item: c.item, reason: reason, at: c.at})
			continue
		}
		pk, ok := planKinds[c.item.Kind]
		if !ok {
			return nil, fmt.Errorf("delete plan: no read for a %s row", c.item.Kind)
		}
		if c.m, _, err = pk.read(ctx, p.d, c.item.ID); err != nil {
			return nil, err
		}
		if c.m == nil {
			continue
		}
		plan.changes = append(plan.changes, c)
	}
	plan.body = p.answer(ctx, plan)
	return plan, nil
}

// changeRefusal is why c cannot be made, "" when it can: a list left empty, or a caller who may not make the row's update.
func (p *deletePlanner) changeRefusal(ctx context.Context, c *planChange, gone goneRows) (string, error) {
	if e := p.d.referenceEdit(c.item.Kind, gone); e != nil {
		refused, err := e.refusal(ctx, p.d, c.item)
		switch {
		case err != nil:
			return "", err
		case refused == editLeftEmpty:
			return blockLastEntry, nil
		case refused == editNotPermitted:
			return blockNotPermitted, nil
		}
		return "", nil
	}
	if !c.checked {
		return "", nil
	}
	pk, ok := planKinds[c.item.Kind]
	if !ok || pk.mayUpdate == nil {
		return blockNotPermitted, nil
	}
	m, _, err := pk.read(ctx, p.d, c.item.ID)
	if err != nil || m == nil {
		return "", err
	}
	if !visibleTo(ctx, p.d.Authz, c.item.Kind, c.item.ID, m.Owner) {
		return blockNotPermitted, nil
	}
	ok, err = probeAllowed(pk.mayUpdate(ctx, p.d, m))
	if err != nil || ok {
		return "", err
	}
	return blockNotPermitted, nil
}

// otherScope reports whether n is a share received by a scope the delete leaves.
func (p *deletePlanner) otherScope(n *planNode) bool {
	a, ok := n.row.(*account.Account)
	if !ok || !a.IsShared() {
		return false
	}
	r := a.Receiver()
	kind := string(r.Kind)
	if r.Kind == account.ReceiverServiceAccount {
		kind = "service-account"
	}
	return !p.has(kind, r.ID)
}

// answer builds the body: rows the caller may see named, the others counted, and the fingerprint over all of them.
func (p *deletePlanner) answer(ctx context.Context, plan *deletePlan) DeletePlan {
	t := plan.target
	body := DeletePlan{
		Target:  DeletePlanRef{Kind: t.item.Kind, ID: t.item.ID, Name: t.m.Name},
		Deletes: []DeletePlanDelete{}, Changes: []DeletePlanChange{}, Blocks: []DeletePlanBlock{},
	}
	lines := []string{planLine("delete", t.item.Kind, t.item.ID, t.m.ResourceVersion)}
	for _, n := range plan.deletes {
		lines = append(lines, planLine("delete", n.item.Kind, n.item.ID, n.m.ResourceVersion))
		switch {
		case n.implicit:
			body.Implicit++
		case !n.item.listedTo(ctx, p.d.Authz):
			body.DeletesHidden++
		default:
			body.Deletes = append(body.Deletes, DeletePlanDelete{Kind: n.item.Kind, ID: n.item.ID, Name: n.m.Name, Via: n.item.Via, OtherScope: p.otherScope(n)})
		}
	}
	for _, c := range plan.changes {
		lines = append(lines, planLine("change", c.item.Kind, c.item.ID, c.m.ResourceVersion, c.item.Via))
		if !c.item.listedTo(ctx, p.d.Authz) {
			body.ChangesHidden++
			continue
		}
		body.Changes = append(body.Changes, DeletePlanChange{Kind: c.item.Kind, ID: c.item.ID, Name: c.m.Name, Field: c.item.Via, Change: changeName(c.effect)})
	}
	for _, b := range plan.blocks {
		lines = append(lines, planLine("block", b.item.Kind, b.item.ID, b.item.Via, b.reason, b.at.kind, b.at.id))
		if !b.item.listedTo(ctx, p.d.Authz) {
			body.BlocksHidden++
			continue
		}
		at := DeletePlanRef{Kind: b.at.kind}
		if n := p.nodes[b.at]; n != nil && (n == t || n.item.listedTo(ctx, p.d.Authz)) {
			at.ID, at.Name = b.at.id, n.m.Name
		}
		body.Blocks = append(body.Blocks, DeletePlanBlock{Kind: b.item.Kind, ID: b.item.ID, Name: b.item.Name, Field: b.item.Via, Reason: b.reason, Target: at})
	}
	sortPlanBody(&body)
	body.Fingerprint = planFingerprint(lines)
	return body
}

func changeName(e refEffect) string {
	switch e {
	case effectClearsField:
		return changeClearsField
	case effectMovesAccount:
		return changeMovesAccount
	}
	return changeDropsEntry
}

func planLine(fields ...string) string { return strings.Join(fields, "\x00") }

// planFingerprint hashes a plan's lines in sorted order, so the same plan always answers the same fingerprint.
func planFingerprint(lines []string) string {
	sorted := slices.Clone(lines)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func sortPlanBody(b *DeletePlan) {
	slices.SortFunc(b.Deletes, func(x, y DeletePlanDelete) int {
		return strings.Compare(x.Kind+"\x00"+x.Name+"\x00"+x.ID, y.Kind+"\x00"+y.Name+"\x00"+y.ID)
	})
	slices.SortFunc(b.Changes, func(x, y DeletePlanChange) int {
		return strings.Compare(x.Kind+"\x00"+x.Name+"\x00"+x.ID+"\x00"+x.Field, y.Kind+"\x00"+y.Name+"\x00"+y.ID+"\x00"+y.Field)
	})
	slices.SortFunc(b.Blocks, func(x, y DeletePlanBlock) int {
		return strings.Compare(x.Kind+"\x00"+x.Name+"\x00"+x.ID+"\x00"+x.Field+"\x00"+x.Target.ID, y.Kind+"\x00"+y.Name+"\x00"+y.ID+"\x00"+y.Field+"\x00"+y.Target.ID)
	})
}

// planTarget reads kind's row id for a delete plan and runs its own delete checks under d's authorizer: 404 for a row the caller may not see, the check's answer for one they may not delete.
func (d Deps) planTarget(ctx context.Context, kind, id string) (*planNode, error) {
	notFound := huma.Error404NotFound(fmt.Sprintf("%s with id %q not found", kind, id))
	pk, ok := planKinds[kind]
	if !ok || pk.remove == nil || d.Stores == nil {
		return nil, notFound
	}
	m, row, err := pk.read(ctx, d, id)
	if err != nil {
		return nil, huma.Error500InternalServerError(err.Error())
	}
	a := d.Authz
	if kind == "account" {
		a = sharerAuthz{Authorizer: d.Authz, d: d}
	}
	if m == nil || !visibleTo(ctx, a, kind, id, m.Owner) {
		return nil, notFound
	}
	if err := pk.mayDelete(ctx, d, m, row); err != nil {
		return nil, err
	}
	return &planNode{item: referenceItem{Kind: kind, ID: id, Name: m.Name, owner: m.Owner}, m: m, row: row}, nil
}
