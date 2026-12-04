package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/auth/directory"
	"github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/meta"
)

// accountPolicyKey is the foreign key from an account to the policy it names.
const accountPolicyKey = "accounts_policy_id_fkey"

func stampOwnerID(ctx context.Context, o *meta.Owner) error { return refcheck.StampOwnerID(ctx, o) }

func visibleTo(ctx context.Context, a authz.Authorizer, kind, id string, owner meta.Owner) bool {
	return refcheck.Visible(ctx, a, kind, id, owner)
}

// slugTakenFn returns the existence predicate slug.Unique needs to mint a
// non-colliding slug. Walks the store once per create — acceptable for
// catalogs in the hundreds; if it becomes a hotspot, the snapshot grows
// a byName index for the kinds that don't yet have one.
func slugTakenFn[T any](store entityStore[T], metaOf func(*T) *meta.Metadata) func(string) bool {
	taken := map[string]struct{}{}
	if items, err := store.List(context.Background()); err == nil {
		for _, it := range items {
			taken[metaOf(it).Name] = struct{}{}
		}
	}
	return func(candidate string) bool {
		_, ok := taken[candidate]
		return ok
	}
}

// mapGuardErr maps a mutationGuard error to an HTTP response. Guards that
// return a huma.StatusError (e.g. a 400 for an unresolvable ref) keep their
// chosen status; bare errors default to 403, matching the original
// "guard rejects = forbidden" contract.
func mapGuardErr(err error) error {
	var se huma.StatusError
	if errors.As(err, &se) {
		return err
	}
	return huma.Error403Forbidden(err.Error())
}

func mapAuthzErr(err error) error {
	switch {
	case errors.Is(err, authz.ErrUnauthenticated):
		return huma.Error401Unauthorized("unauthenticated")
	case errors.Is(err, authz.ErrForbidden):
		return huma.Error403Forbidden("forbidden")
	default:
		return huma.Error500InternalServerError("authz: " + err.Error())
	}
}

// staleVersionError is the 409 for an update whose metadata.resourceVersion
// no longer matches the stored row. The client refetches; it never retries
// the same body.
func staleVersionError(kind, id string) error {
	return &httpapi.APIError{
		Err: httpapi.APIErrorBody{
			Type:    "invalid_request_error",
			Code:    "stale_resource_version",
			Message: fmt.Sprintf("%s %q changed since you opened it; reload it and apply your change again", kind, id),
		},
		HTTPStatus: http.StatusConflict,
	}
}

// mapWriteErr maps a store write error: a stale resourceVersion or a row a
// provisioning source manages is the caller's 409, a refused oauth value its
// 400, anything else is a 500.
func mapWriteErr(kind, id string, err error) error {
	if errors.Is(err, meta.ErrStaleResourceVersion) {
		return staleVersionError(kind, id)
	}
	if managed := managedError(err); managed != nil {
		return managed
	}
	if refused := grantRefusal(err); refused != nil {
		return refused
	}
	if vr, ok := errors.AsType[*hostkey.ValueRefusedError](err); ok {
		return huma.Error400BadRequest(vr.Error())
	}
	// The save-time checks already refuse these; the foreign key answers the write that raced them.
	if storage.IsForeignKeyViolation(err, accountPolicyKey) {
		if kind == "policy" {
			return &httpapi.APIError{
				Err:        httpapi.APIErrorBody{Type: "invalid_request_error", Code: "resource_in_use", Message: "an account named this policy while it was being deleted; retry"},
				HTTPStatus: http.StatusConflict,
			}
		}
		return huma.Error400BadRequest("spec.policyId names a policy that does not exist")
	}
	return huma.Error500InternalServerError(err.Error())
}

// grantRefusal is the 403 for a write the directory's grant check refused, or nil when err is not one.
func grantRefusal(err error) error {
	if errors.Is(err, authz.ErrForbidden) {
		return huma.Error403Forbidden(err.Error())
	}
	return nil
}

// managedError is the 409 for a write to a row a provisioning source
// manages, or nil when err is not one.
func managedError(err error) error {
	me, ok := errors.AsType[*directory.ManagedError](err)
	if !ok {
		return nil
	}
	return &httpapi.APIError{
		Err: httpapi.APIErrorBody{
			Type:    "invalid_request_error",
			Code:    "managed_by_source",
			Message: managedMessage(me),
		},
		HTTPStatus: http.StatusConflict,
	}
}

func managedMessage(me *directory.ManagedError) string {
	return fmt.Sprintf("%s is managed by %s; apply with force to override", me.Kind, me.Source)
}

// listScanResolver is the slug→id resolver fallback for kinds whose
// snapshot doesn't have a byName index. Linear scan over store.List — OK
// for catalog sizes; revisit if the snapshot grows byName indices.
func listScanResolver[T any](store entityStore[T], metaOf func(*T) *meta.Metadata) func(string) (string, error) {
	return func(s string) (string, error) {
		items, err := store.List(context.Background())
		if err != nil {
			return "", err
		}
		for _, it := range items {
			if metaOf(it).Name == s {
				return metaOf(it).ID, nil
			}
		}
		return "", errSlugNotFound
	}
}
