package control

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

// refuseStrandingMove returns the 409 for moving kind's row to owner while a
// row referencing it could not reference it from there; stays answers for one
// referencing row. Counted like delete blockers: rows the caller can't see
// still refuse the move, unnamed.
func refuseStrandingMove(ctx context.Context, d Deps, kind, id, name string, owner meta.Owner, stays func(referenceItem) bool) error {
	if d.Stores == nil {
		return nil
	}
	// A link a delete would take still strands on a move: the policy keeps
	// pointing at a row it may no longer draw on.
	items, err := referencesOf(ctx, d, kind, id)
	if err != nil {
		return huma.Error500InternalServerError(err.Error())
	}
	var stranded []referenceItem
	for _, it := range items {
		if !stays(it) {
			stranded = append(stranded, it)
		}
	}
	if len(stranded) == 0 {
		return nil
	}
	return &resourceInUseError{
		APIError: httpapi.APIError{
			Err: httpapi.APIErrorBody{
				Type:    "invalid_request_error",
				Code:    "resource_in_use",
				Message: fmt.Sprintf("%s %q cannot move to owner %s: %d referencing row(s) could not reference it from there; see blockers", kind, name, owner.Kind, len(stranded)),
			},
			HTTPStatus: http.StatusConflict,
		},
		Blockers: groupBlockers(ctx, d.Authz, stranded),
	}
}

// refusePolicyMove keeps the accounts naming a policy on one they may still use.
// Hosts list only their own tier policies, so any move strands them.
func refusePolicyMove(ctx context.Context, d Deps, moved *policy.Policy) error {
	c := refs(d)
	c.Rows.Policy = func(context.Context, string) *policy.Policy { return moved }
	return refuseStrandingMove(ctx, d, "policy", moved.Meta.ID, moved.Meta.Name, moved.Meta.Owner, func(it referenceItem) bool {
		return it.Kind == "account" && c.BindablePolicy(ctx, moved.Meta.ID, it.owner.AsGlobalScope()) == nil
	})
}

func refuseRateLimitMove(ctx context.Context, d Deps, moved *ratelimit.RateLimit) error {
	c := refs(d)
	c.Rows.RateLimit = func(context.Context, string) *ratelimit.RateLimit { return moved }
	return refuseStrandingMove(ctx, d, "rate-limit", moved.Meta.ID, moved.Meta.Name, moved.Meta.Owner, func(it referenceItem) bool {
		return it.Kind == "policy" && c.RateLimitRef(ctx, moved.Meta.ID, it.owner) == nil
	})
}

// refuseHostKeyMove keeps policies on a host key they may still spend. A
// settings section names the stored secret by id, whoever owns the key.
func refuseHostKeyMove(ctx context.Context, d Deps, moved *hostkey.HostKey) error {
	c := refs(d)
	c.Rows.HostKey = func(context.Context, string) *hostkey.HostKey { return moved }
	return refuseStrandingMove(ctx, d, "host-key", moved.Meta.ID, moved.Meta.Name, moved.Meta.Owner, func(it referenceItem) bool {
		switch it.Kind {
		case "policy", "pool":
			return c.CredentialRefs(ctx, []string{moved.Meta.ID}, it.owner) == nil
		case "settings":
			return true
		}
		return false
	})
}

// refuseServiceAccountMove refuses moving a service account to another owner, a project, a team or a user: its account, its keys and the bindings on them all sit with the owner it was made under.
func refuseServiceAccountMove(existing *serviceaccount.ServiceAccount) error {
	return &httpapi.APIError{
		Err: httpapi.APIErrorBody{Type: "invalid_request_error", Code: "resource_in_use", Message: fmt.Sprintf(
			"service account %q stays with the %s it was made under: its account and keys belong there; create a new service account for the other owner", existing.Meta.Name, existing.Meta.Owner.Kind)},
		HTTPStatus: http.StatusConflict,
	}
}

// guardRateLimitUpdate refuses an update that reaches an account whose policy
// the caller may not set, or that moves a rate limit away from the policies
// using it.
func guardRateLimitUpdate(d Deps) mutationGuard[ratelimit.RateLimit] {
	return func(ctx context.Context, action string, existing, incoming *ratelimit.RateLimit) error {
		if action != "update" {
			return nil
		}
		if err := refuseLinkedEdit(ctx, d, "rate-limit", existing.Meta.ID); err != nil {
			return err
		}
		if existing.Meta.Owner == incoming.Meta.Owner {
			return nil
		}
		return refuseRateLimitMove(ctx, d, incoming)
	}
}
