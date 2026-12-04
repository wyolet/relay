// GET /{plural}/by-id/{id}/delete-plan answers what deleting a row takes along, changes and is blocked by; POST to the same path with that plan's fingerprint applies it in one transaction while it is still the same.
//
// The plan is the target plus every row it owns or that means nothing without it, recursively; references from rows that stay become changes (a list entry dropped, an optional field cleared) or blocks. Each row taken or changed passes the caller's own delete or update checks, else it blocks. It is computed from the references scans over the stores.

package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/authz"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/auth/directory"
	"github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/meta"
)

// DeletePlan is what deleting a row takes along, changes and is blocked by.
type DeletePlan struct {
	Target        DeletePlanRef      `json:"target"        doc:"The row the plan deletes."`
	Deletes       []DeletePlanDelete `json:"deletes"       doc:"Rows deleted with the target that the caller may see, besides the implicit ones."`
	DeletesHidden int                `json:"deletesHidden" doc:"Rows deleted with the target that the caller may not see: counted, not named."`
	Changes       []DeletePlanChange `json:"changes"       doc:"Rows that stay and lose a reference to a deleted row, that the caller may see."`
	ChangesHidden int                `json:"changesHidden" doc:"Rows changed that the caller may not see: counted, not named."`
	Blocks        []DeletePlanBlock  `json:"blocks"        doc:"Rows the delete would leave broken or may not touch, that the caller may see. The delete is refused while any block exists, hidden ones included."`
	BlocksHidden  int                `json:"blocksHidden"  doc:"Blocks on rows the caller may not see: counted, not named."`
	Implicit      int                `json:"implicit"      doc:"Rows relay keeps for a deleted team, project or service account, such as its own account and with it that account's policy link, deleted with it and not listed."`
	Fingerprint   string             `json:"fingerprint"   doc:"sha256 over every row deleted and changed (kind, id, resource version, action) and every block, hidden ones included. Send it to POST …/delete-plan to apply this plan."`
}

// DeletePlanRef names a row.
type DeletePlanRef struct {
	Kind string `json:"kind"           doc:"Kind of the row, as an API singular."`
	ID   string `json:"id,omitempty"   doc:"Id of the row; empty on a block's target the caller may not see."`
	Name string `json:"name,omitempty" doc:"Slug of the row."`
}

// DeletePlanDelete is a row deleted with the target.
type DeletePlanDelete struct {
	Kind       string `json:"kind"       doc:"Kind of the row, as an API singular."`
	ID         string `json:"id"         doc:"Id of the row."`
	Name       string `json:"name"       doc:"Slug of the row."`
	Via        string `json:"via"        doc:"Field on the row that points at the deleted row it goes with, such as metadata.owner.id or spec.principal.id."`
	OtherScope bool   `json:"otherScope" doc:"The row is a share of a deleted account received by a scope the delete leaves: that scope loses access."`
}

// DeletePlanChange is a row that stays and loses a reference to a deleted row.
type DeletePlanChange struct {
	Kind   string `json:"kind"   doc:"Kind of the row, as an API singular."`
	ID     string `json:"id"     doc:"Id of the row."`
	Name   string `json:"name"   doc:"Slug of the row."`
	Field  string `json:"field"  doc:"The field that changes."`
	Change string `json:"change" enum:"drops_entry,clears_field,moves_account" doc:"drops_entry: the list loses the entries naming deleted rows; a policy keeps a deleted pool's id and reaches nothing through it. clears_field: the field is emptied. moves_account: a relay key whose account was a deleted share moves to its principal's own account."`
}

// DeletePlanBlock is a row that refuses the delete until it is fixed.
type DeletePlanBlock struct {
	Kind   string        `json:"kind"   doc:"Kind of the row, as an API singular, or settings."`
	ID     string        `json:"id"     doc:"Id of the row; a settings section's name."`
	Name   string        `json:"name"   doc:"Slug of the row."`
	Field  string        `json:"field"  doc:"The field on the row that names the target."`
	Reason string        `json:"reason" enum:"uses_policy,links_budget,links_rate_limit,names_secret,required_reference,last_entry,not_permitted" doc:"uses_policy: an account names a deleted policy. links_budget, links_rate_limit: a policy links a deleted budget or rate limit; remove the link from the policy first. names_secret: a settings section names a deleted host key's stored secret. required_reference: the row means nothing without the deleted row. last_entry: the deleted row is the last entry of a list the row needs. not_permitted: the caller may not delete or update the row, which the delete would."`
	Target DeletePlanRef `json:"target" doc:"The deleted row the block points at; it may be deep in what the delete takes."`
}

// codeDeletePlanChanged refuses a delete whose plan is no longer the one the caller saw.
const codeDeletePlanChanged = "delete_plan_changed"

// deletePlanError is a 409 a delete by plan answers: the error and the plan as it is now.
type deletePlanError struct {
	httpapi.APIError
	Plan DeletePlan `json:"plan"`
}

func planRefusal(code, msg string, plan DeletePlan) *deletePlanError {
	return &deletePlanError{
		APIError: httpapi.APIError{Err: httpapi.APIErrorBody{Type: "invalid_request_error", Code: code, Message: msg}, HTTPStatus: http.StatusConflict},
		Plan:     plan,
	}
}

// deletePlanConflictBody documents the 409 of applying a delete plan.
type deletePlanConflictBody struct {
	Err  httpapi.APIErrorBody `json:"error" doc:"The error. code delete_plan_changed: the plan is no longer the one the fingerprint names. resource_in_use: the plan has blocks. conflict: another change touched the same rows at the same time; read the plan again. managed_by_source: a provisioning source owns a row the delete would remove. Nothing was deleted."`
	Plan *DeletePlan          `json:"plan,omitempty" doc:"With delete_plan_changed or resource_in_use: the plan as it is now."`
}

type deletePlanOutput struct {
	Body DeletePlan
}

type applyDeletePlanInput struct {
	ID   string `path:"id" doc:"Resource id (UUIDv7)."`
	Body struct {
		Fingerprint string `json:"fingerprint" minLength:"1" doc:"The fingerprint GET …/delete-plan answered."`
	}
}

// deletePlanPlurals are the kinds a delete plan answers for: every kind with a references scan, and the kinds no row points at.
var deletePlanPlurals = append(append([]string{}, referencedPlurals...), "keys", "host-bindings", "role-bindings")

func registerDeletePlans(api huma.API, d Deps, protect huma.Middlewares) {
	for _, plural := range deletePlanPlurals {
		singular := authz.Singular(plural)
		huma.Register(api, huma.Operation{
			OperationID: "apply_" + singular + "_delete_plan",
			Method:      http.MethodPost,
			Path:        "/" + plural + "/by-id/{id}/delete-plan",
			Summary:     "Delete this " + singular + " by its delete plan",
			Description: "In one transaction, computes the plan GET …/delete-plan answers again and, while its fingerprint is the one sent and it has no blocks, edits every row in changes, deletes the " + singular + " and every row in deletes, and answers the plan as applied. Otherwise answers 409 with the plan as it is now and deletes nothing. Each row deleted or changed is audited as its own delete or update, under this request. A row the caller may not see answers 404; one they may not delete, the answer its delete would give.",
			Tags:        []string{plural},
			Middlewares: protect,
			Errors:      []int{401, 403, 404, 422, 500},
			Responses:   map[string]*huma.Response{"409": jsonResponse(api, "The plan changed or has blocks, or another change raced it; nothing was deleted.", deletePlanConflictBody{})},
		}, func(ctx context.Context, in *applyDeletePlanInput) (*deletePlanOutput, error) {
			return d.deleteByPlan(ctx, singular, in.ID, in.Body.Fingerprint)
		})
		huma.Register(api, huma.Operation{
			OperationID: "get_" + singular + "_delete_plan",
			Method:      http.MethodGet,
			Path:        "/" + plural + "/by-id/{id}/delete-plan",
			Summary:     "Plan the delete of this " + singular,
			Description: "Answers what POST /" + plural + "/by-id/{id}/delete-plan with this fingerprint would do: the rows it deletes with the " + singular + ", the rows that stay and lose a reference, and the blocks that refuse it. Writes nothing. A row the caller may not see answers 404; one they may not delete, the answer its delete would give.",
			Tags:        []string{plural},
			Middlewares: protect,
			Errors:      []int{401, 403, 404, 500},
		}, func(ctx context.Context, in *idInput) (*deletePlanOutput, error) {
			probe := d
			probe.Authz = unaudited(d.Authz)
			t, err := probe.planTarget(ctx, singular, in.ID)
			if err != nil {
				return nil, err
			}
			plan, err := d.planDelete(ctx, t)
			// A read: the checks the plan probes are not the request's decisions.
			audit.Discard(ctx)
			if err != nil {
				return nil, huma.Error500InternalServerError(err.Error())
			}
			return &deletePlanOutput{Body: plan.body}, nil
		})
	}
}

// deleteByPlan deletes kind's row id by the plan whose fingerprint the caller saw: in one transaction it computes the plan again and, when it is the same and blocks nothing, makes every change and every delete; the answer is the plan as applied.
func (d Deps) deleteByPlan(ctx context.Context, kind, id, fingerprint string) (*deletePlanOutput, error) {
	target, err := d.planTarget(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	plural := authz.Plural(kind)
	targetRes := d.auditResource(kind, id, target.m.Name, target.m.Owner)
	var plan *deletePlan
	var applied []audit.Row
	var users []releasedRow
	err = d.Stores.InTx(ctx, func(ctx context.Context, tx *appcatalog.Stores) error {
		td := d.boundTo(tx)
		t, err := td.planTarget(ctx, kind, id)
		if err != nil {
			return err
		}
		if plan, err = td.planDelete(ctx, t); err != nil {
			return err
		}
		if plan.body.Fingerprint != fingerprint {
			return planRefusal(codeDeletePlanChanged, "the delete plan changed since it was read; nothing was deleted. plan is the plan as it is now", plan.body)
		}
		if n := len(plan.blocks); n > 0 {
			return planRefusal("resource_in_use", fmt.Sprintf("%s %q: %d row(s) block the delete; see plan.blocks", kind, target.m.Name, n), plan.body)
		}
		applied, users, err = plan.apply(ctx, td)
		return err
	})
	if err != nil {
		status := audit.StatusError
		if _, refused := errors.AsType[*deletePlanError](err); refused {
			status = ""
		}
		audit.RecordEach(ctx, []audit.Row{{Action: plural + ".delete", Resource: targetRes, Status: status}})
		return nil, deleteByPlanError(err)
	}
	audit.RecordEach(ctx, append([]audit.Row{{Action: plural + ".delete", Resource: targetRes, Fields: []string{audit.AnyField}}}, applied...))
	if err := d.endSessions(ctx, users); err != nil {
		return nil, err
	}
	return &deletePlanOutput{Body: plan.body}, nil
}

// deleteByPlanError maps what rolled the delete back to its answer.
func deleteByPlanError(err error) error {
	var se huma.StatusError
	switch {
	case errors.As(err, &se):
		return err
	case managedError(err) != nil:
		return managedError(err)
	case storage.IsConflict(err), errors.Is(err, meta.ErrStaleResourceVersion), errors.Is(err, directory.ErrInvalid), storage.IsAnyForeignKeyViolation(err):
		return conflictError("another change touched these rows at the same time; nothing was deleted, read the plan again")
	}
	return huma.Error500InternalServerError("delete rolled back: " + err.Error())
}

// apply makes the plan's changes, then its deletes in delete order, and returns an audit row per row written and the accounts that lost a role, whose sessions end once it commits.
func (p *deletePlan) apply(ctx context.Context, d Deps) ([]audit.Row, []releasedRow, error) {
	var rows []audit.Row
	var users []releasedRow
	for _, c := range p.changes {
		res := d.auditResource(c.item.Kind, c.item.ID, c.m.Name, c.item.owner)
		e := d.referenceEdit(c.item.Kind, p.gone)
		if e == nil {
			// A pool loses a deleted account or host key, a policy narrows past a deleted pool, and a key in a revoked share moves, through the delete itself.
			rows = append(rows, audit.Row{Action: authz.Plural(c.item.Kind) + ".update", Resource: res, Fields: []string{c.item.Via}})
			continue
		}
		r, err := e.apply(ctx, d, c.item)
		if err != nil {
			return nil, nil, err
		}
		if r == nil {
			return nil, nil, conflictError(fmt.Sprintf("%s %q could no longer let go of the deleted rows; nothing was deleted, read the plan again", c.item.Kind, c.m.Name))
		}
		rows = append(rows, audit.Row{Action: r.action, Resource: res, Fields: r.fields})
		if c.item.Kind == "user" {
			users = append(users, *r)
		}
	}
	deletes := append([]*planNode{p.target}, p.deletes...)
	slices.SortStableFunc(deletes, func(a, b *planNode) int { return deleteRank(a.item.Kind, a.row) - deleteRank(b.item.Kind, b.row) })
	for _, n := range deletes {
		pk := planKinds[n.item.Kind]
		if err := pk.remove(ctx, d, n.item.ID); err != nil {
			if managed := managedError(err); managed != nil {
				return nil, nil, managed
			}
			return nil, nil, fmt.Errorf("delete %s %q: %w", n.item.Kind, n.m.Name, err)
		}
		if n == p.target {
			continue
		}
		action := pk.deleteAction
		if action == "" {
			action = authz.Plural(n.item.Kind) + ".delete"
		}
		rows = append(rows, audit.Row{Action: action, Resource: d.auditResource(n.item.Kind, n.item.ID, n.m.Name, n.m.Owner), Fields: []string{audit.AnyField}})
	}
	return rows, users, nil
}
