// PUT /accounts/{ref}/policy sets the policy an account names: an update of the account's spec.policyId alone, with the checks PUT /accounts/by-id/{id} runs.

package control

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/audit"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/meta"
)

type setAccountPolicyInput struct {
	Ref  string `path:"ref" doc:"Slug or id of the account."`
	Body struct {
		PolicyID *string `json:"policyId" doc:"Id of the policy the account names; null clears it. An empty string is refused."`
	}
}

type accountPolicyOutput struct {
	Body *account.Account
}

func registerAccountPolicy(api huma.API, d Deps, protect huma.Middlewares) {
	huma.Register(api, huma.Operation{
		OperationID: "set_account_policy",
		Method:      http.MethodPut,
		Path:        "/accounts/{ref}/policy",
		Summary:     "Set the policy an account names",
		Description: "Sets the account's spec.policyId, or clears it for a null policyId, and answers the account as written. It is the only route that changes an account's policy (POST and PUT /accounts keep it as stored) and an update of the account: it needs update on the account and runs the account's checks, the policy's scope rules included. When the account already names the policy, nothing is written and the account is answered. A concurrent change to the account answers 409 conflict; nothing was written.",
		Tags:        []string{"accounts"},
		Middlewares: protect,
		Errors:      []int{400, 401, 403, 404, 500},
		Responses:   map[string]*huma.Response{"409": conflictResponse(api, "conflict: another change touched the account at the same time, retry.")},
	}, func(ctx context.Context, in *setAccountPolicyInput) (*accountPolicyOutput, error) {
		if in.Body.PolicyID != nil && *in.Body.PolicyID == "" {
			return nil, huma.Error400BadRequest("policyId is empty: send a policy id, or null to clear the account's policy")
		}
		policyID := ""
		if in.Body.PolicyID != nil {
			policyID = *in.Body.PolicyID
		}
		return d.setAccountPolicy(ctx, in.Ref, policyID)
	})
}

func (d Deps) setAccountPolicy(ctx context.Context, ref, policyID string) (*accountPolicyOutput, error) {
	acc, err := d.findAccount(ctx, ref)
	if err != nil {
		return nil, err
	}
	var out *account.Account
	var row *audit.Row
	err = d.Stores.InTx(ctx, func(ctx context.Context, tx *appcatalog.Stores) error {
		var err error
		out, row, err = d.boundTo(tx).applyAccountPolicy(ctx, acc.Meta.ID, policyID)
		return err
	})
	if err != nil {
		if storage.IsConflict(err) || errors.Is(err, meta.ErrStaleResourceVersion) {
			return nil, &httpapi.APIError{
				Err: httpapi.APIErrorBody{
					Type:    "invalid_request_error",
					Code:    "conflict",
					Message: "another change touched this account at the same time; nothing was changed, retry the request",
				},
				HTTPStatus: http.StatusConflict,
			}
		}
		var se huma.StatusError
		if errors.As(err, &se) {
			return nil, err
		}
		return nil, mapWriteErr("account", acc.Meta.Name, err)
	}
	if row != nil {
		audit.RecordEach(ctx, []audit.Row{*row})
	}
	d.enrichAccount(ctx, out)
	return &accountPolicyOutput{Body: out}, nil
}

// applyAccountPolicy sets the policy of the account with id accountID as PUT /accounts/by-id/{id} would, and returns the account as stored and the audit row of the update, nil when the account named the policy already. d is bound to the transaction.
func (d Deps) applyAccountPolicy(ctx context.Context, accountID, policyID string) (*account.Account, *audit.Row, error) {
	stored, err := d.Stores.Account.Get(ctx, accountID)
	if err != nil {
		return nil, nil, huma.Error500InternalServerError(err.Error())
	}
	if stored == nil {
		return nil, nil, huma.Error404NotFound("account " + accountID + " not found")
	}
	if stored.Spec.PolicyID == policyID {
		return stored, nil, nil
	}
	next := *stored
	next.Spec.PolicyID = policyID
	fields, err := updateStep(ctx, d.Stores.Account, accountChecks(d), func(a *account.Account) *meta.Metadata { return &a.Meta }, &next)
	if err != nil {
		return nil, nil, err
	}
	written, err := d.Stores.Account.Get(ctx, accountID)
	if err != nil || written == nil {
		return nil, nil, huma.Error500InternalServerError("set the account's policy but could not read it back")
	}
	return written, &audit.Row{Action: "accounts.update", Resource: d.auditResource("account", written.Meta.ID, written.Meta.Name, written.Meta.Owner), Fields: fields}, nil
}
