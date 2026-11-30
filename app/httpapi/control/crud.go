// CRUD handlers for the eight catalog kinds. Wired uniformly via
// registerKind[T]; per-kind glue (metaOf, slug resolver) lives in the
// registerCRUD block.
//
// Route surface per kind (no /control/ prefix — admin plane runs on its
// own listener):
//
//   GET    /{plural}                 list
//   GET    /{plural}/{ref}           read by slug or id (UUID form prefers id)
//   POST   /{plural}                 create  (server stamps id+slug)
//   PUT    /{plural}/by-id/{id}      update  (id-routed)
//   DELETE /{plural}/by-id/{id}      delete  (id-routed)

package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/auth/directory"
	"github.com/wyolet/relay/pkg/filter"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
	"github.com/wyolet/relay/pkg/slug"
)

// entityStore is the slice of methods the CRUD factory needs from any
// app/X.Store. Each store satisfies this generic interface with T being
// its concrete entity type.
type entityStore[T any] interface {
	List(ctx context.Context) ([]*T, error)
	Get(ctx context.Context, id string) (*T, error)
	Upsert(ctx context.Context, t *T) error
	Delete(ctx context.Context, id string) error
}

// Generic input / output shapes for the CRUD ops. Declared at package
// level (not inside registerKind) so each generic instantiation is a
// distinct named type that huma's schema registry can resolve from
// $refs in the generated OpenAPI spec. An anonymous struct declared
// inside the generic function produces local types whose Name() is
// unstable, breaking $ref resolution for downstream codegen tools.
type listBody[T any] struct {
	Items []*T `json:"items" doc:"The page of matching rows the caller may see."`
	// Total is the match count before any limit/offset window — for "N of M"
	// displays. Equals len(Items) when the list isn't paginated.
	Total int `json:"total" doc:"Matching rows before limit and offset apply."`
}
type listResponse[T any] struct {
	Body listBody[T]
}
type itemResponse[T any] struct {
	Body *T `json:"body"`
}
type createRequest[T any] struct {
	Body T `json:"body"`
}
type updateRequest[T any] struct {
	ID   string `path:"id" doc:"Resource id (UUIDv7)."`
	Body T      `json:"body"`
}

// Non-generic shared path-param inputs and the empty success body.
type refInput struct {
	Ref string `path:"ref" doc:"Resource slug or UUIDv7 id."`
}
type idInput struct {
	ID string `path:"id" doc:"Resource id (UUIDv7)."`
}
type deleteInput struct {
	ID   string `path:"id" doc:"Resource id (UUIDv7)."`
	Plan string `query:"plan" doc:"The fingerprint of the plan GET …/delete-plan answered. Given, the delete takes every row the plan lists, edits every row it changes, and answers the plan as applied; see the 409 codes. Omitted, the delete refuses while any row references the target."`
}

var errSlugNotFound = errors.New("not found")

// refuseTenantOwner answers 400 when a body names a user, team or project
// owner for a shared catalog kind.
func refuseTenantOwner(singular string, o meta.Owner) error {
	if !authz.SharedCatalogKind(singular) || !o.Tenant() {
		return nil
	}
	return huma.Error400BadRequest(fmt.Sprintf("%s is shared catalog data and cannot be owned by a %s; omit metadata.owner", singular, o.Kind))
}

// readSystemAsGlobal reads a system owner as the organization on the kinds
// whose system rows moved there (authz.SystemMeansOrganization); stored is the
// owner of the row being written, empty on create.
func readSystemAsGlobal(singular string, o *meta.Owner, stored meta.Owner) {
	if o.Kind == meta.OwnerSystem && authz.SystemMeansOrganization(singular, stored) {
		*o = meta.Global
	}
}

// refuseNonGlobalScopeOwner answers 400 for a team or group owned by anything
// but the organization: they only ever name a shared scope. Roles stay
// authorable as personal rows (license-gated).
func refuseNonGlobalScopeOwner(singular string, o meta.Owner) error {
	if (singular == "team" || singular == "group") && o != meta.Global {
		return huma.Error400BadRequest(singular + " owner.kind must be organization; omit metadata.owner")
	}
	return nil
}

// refuseOrganizationOwner answers 400 for an organization owner on a kind the organization owns no rows of, and 403 for a caller who is no admin (authz.Admin), under every authorization mode, on a kind whose organization rows are the admins' own.
func refuseOrganizationOwner(ctx context.Context, a authz.Authorizer, singular string, o meta.Owner) error {
	if o.Kind != meta.OwnerOrganization {
		return nil
	}
	if !authz.OrganizationKind(singular) {
		return huma.Error400BadRequest(singular + " cannot be owned by the organization")
	}
	if !authz.OrganizationAdminOnly(singular) {
		return nil
	}
	if !authz.Admin(ctx, a) {
		return huma.Error403Forbidden("an organization-owned " + singular + " requires an admin")
	}
	return nil
}

// settleCreateOwner settles the owner of a new row of checks' kind as checkCreate does before its guard: the system read as the organization where it names it, defaultOwnerKind for an omitted kind, the owners the kind refuses, and the caller's id stamped.
func settleCreateOwner[T any](ctx context.Context, checks kindChecks[T], defaultOwnerKind meta.OwnerKind, o *meta.Owner) error {
	singular := checks.singular
	// system is reserved for seed paths; where it names the global scope
	// it is read as the organization.
	readSystemAsGlobal(singular, o, meta.Owner{})
	if o.Kind == meta.OwnerSystem {
		return huma.Error400BadRequest("owner.kind=system is reserved for seed; omit owner.kind on create")
	}
	if o.Kind == "" && defaultOwnerKind != "" {
		o.Kind = defaultOwnerKind
	}
	if err := refuseTenantOwner(singular, *o); err != nil {
		return err
	}
	if err := refuseNonGlobalScopeOwner(singular, *o); err != nil {
		return err
	}
	if err := refuseOrganizationOwner(ctx, checks.authz, singular, *o); err != nil {
		return err
	}
	if err := stampOwnerID(ctx, o); err != nil {
		return huma.Error400BadRequest(err.Error())
	}
	return nil
}

// checkCreate settles a new row's owner and runs the create checks on it, as the generic create route does once the row has its id and name: m is v's metadata, defaultOwnerKind fills an omitted owner kind ("" for none).
func checkCreate[T any](ctx context.Context, checks kindChecks[T], defaultOwnerKind meta.OwnerKind, m *meta.Metadata, v *T) error {
	if err := settleCreateOwner(ctx, checks, defaultOwnerKind, &m.Owner); err != nil {
		return err
	}
	// The guard runs first: on kinds whose owner mirrors a spec field
	// (Project, ServiceAccount) it is what re-derives or completes
	// the owner, and the owner is what the decision below turns on.
	if err := checks.guarded(ctx, "create", nil, v); err != nil {
		return err
	}
	// Authorize AFTER owner stamping so an owner-aware Authorizer can
	// decide on the row's final provenance (user-owned rows are open to
	// any authenticated caller; anything else needs a binding).
	if err := checks.mayCreate(ctx, &m.Owner); err != nil {
		return err
	}
	// Validate AFTER stamping id+slug so the entity's Validate() sees
	// the same shape the store will persist. Rejecting here keeps bad
	// rows out of PG (which would otherwise break Bootstrap).
	return checks.valid(v)
}

// insertRow writes a new row through the store's create when it has one, else its upsert.
func insertRow[T any](ctx context.Context, store entityStore[T], v *T) error {
	create := store.Upsert
	if w, ok := store.(kindWriter[T]); ok {
		create = w.Create
	}
	return create(ctx, v)
}

// checkUpdate settles v's id and owner and runs the update checks on it, as the generic update route does once it found existing, the stored row v replaces.
func checkUpdate[T any](ctx context.Context, checks kindChecks[T], metaOf func(*T) *meta.Metadata, mergeUpdate mergeOnUpdateFn[T], id string, existing, v *T) error {
	singular := checks.singular
	if !visibleTo(ctx, checks.authz, singular, metaOf(existing).ID, metaOf(existing).Owner) {
		return huma.Error404NotFound(fmt.Sprintf("%s with id %q not found", singular, id))
	}
	// Authorize with the fetched row's owner so an owner-aware Authorizer
	// can enforce owner.id == caller for user-owned rows.
	if err := checks.mayUpdate(ctx, id, metaOf(existing)); err != nil {
		return err
	}
	m := metaOf(v)
	m.ID = id // path id wins over body id
	// Early answer for a stale body; the store re-checks atomically.
	if m.ResourceVersion != "" && m.ResourceVersion != metaOf(existing).ResourceVersion {
		return staleVersionError(singular, id)
	}
	if err := refuseTenantOwner(singular, m.Owner); err != nil {
		return err
	}
	if mergeUpdate != nil {
		mergeUpdate(existing, v)
	}
	readSystemAsGlobal(singular, &m.Owner, metaOf(existing).Owner)
	// An omitted owner, or the stored kind without an id, keeps the stored
	// owner: a body echoing {kind: user} must not chown a row to its editor.
	if stored := metaOf(existing).Owner; m.Owner == (meta.Owner{}) || (m.Owner.Kind == stored.Kind && (m.Owner.ID == "" || m.Owner.ID == stored.ID)) {
		m.Owner = stored
	} else {
		if err := stampOwnerID(ctx, &m.Owner); err != nil {
			return huma.Error400BadRequest(err.Error())
		}
		if err := refuseNonGlobalScopeOwner(singular, m.Owner); err != nil {
			return err
		}
		if err := refuseOrganizationOwner(ctx, checks.authz, singular, m.Owner); err != nil {
			return err
		}
	}
	m.CatalogDetachedAt = metaOf(existing).CatalogDetachedAt
	// The organization's rows are never the catalog's, so one moved there sheds the detach mark.
	if m.Owner.Kind == meta.OwnerOrganization {
		m.CatalogDetachedAt = nil
	}
	if err := checks.valid(v); err != nil {
		return err
	}
	if err := checks.guarded(ctx, "update", existing, v); err != nil {
		return err
	}
	// A row moved by metadata.owner, or by the spec field its owner mirrors
	// (re-derived in validate or the guard), lands in a new scope, which
	// takes the create grant there, as POST of the same body would.
	if m.Owner != metaOf(existing).Owner {
		if err := checks.mayCreate(ctx, &m.Owner); err != nil {
			return err
		}
	}
	return nil
}

// updateRow writes v, whose metadata is m, over its stored row through the store's update when it has one, else its upsert.
func updateRow[T any](ctx context.Context, store entityStore[T], m *meta.Metadata, v *T) error {
	m.Dirty = true // operator-edited; seed must not clobber it on re-seed
	update := store.Upsert
	if w, ok := store.(kindWriter[T]); ok {
		update = w.Update
	}
	return update(ctx, v)
}

// checkDelete runs the delete checks on existing, the stored row whose metadata is m, as the generic delete route does once it found it, and returns the links the delete takes from rows that stay.
func checkDelete[T any](ctx context.Context, checks kindChecks[T], refuseInUse inUseFn, m *meta.Metadata, existing *T) (*droppedLinks, error) {
	if !visibleTo(ctx, checks.authz, checks.singular, m.ID, m.Owner) {
		return nil, huma.Error404NotFound(fmt.Sprintf("%s with id %q not found", checks.singular, m.ID))
	}
	if err := checks.mayDelete(ctx, m.ID, m); err != nil {
		return nil, err
	}
	if err := checks.guarded(ctx, "delete", existing, nil); err != nil {
		return nil, err
	}
	if refuseInUse == nil {
		return nil, nil
	}
	return refuseInUse(ctx, checks.singular, m.ID, m.Name)
}

// registerKind installs the five CRUD operations for kind T on api and returns how they find a row. The metaOf, validate, defaultOwnerKind, and resolveSlug closures supply the kind-specific glue.
//
// defaultOwnerKind is stamped on Create when the caller omits
// metadata.owner.kind. Pass "" for kinds where the caller must always
// supply owner.kind explicitly (e.g. Model needs Owner.Kind=provider
// with a specific Owner.ID; the API can't default it).
// mutationGuard runs before create/update/delete. action is "create",
// "update", or "delete". For create, existing is nil. For delete,
// incoming is nil. Return a non-nil error to block the mutation with 403.
type mutationGuard[T any] func(ctx context.Context, action string, existing, incoming *T) error

// enrichFn populates derived (non-stored) fields on a freshly-loaded entity
// before it's returned by list/get/create/update. Per the derived-field
// convention, target fields must carry `yaml:"-"` and a `// Derived:` doc
// comment at the field site (see app/hostkey/hostkey.go for the canonical
// example). Nil enrichFn is a no-op.
type enrichFn[T any] func(ctx context.Context, t *T)

// enrichListFn is the batch counterpart of enrichFn for list responses.
// When non-nil it replaces the per-item enrich loop on GET /{plural}, so
// derived fields that need a backend read (kv, another store) cost one
// batched read per request instead of one per row.
type enrichListFn[T any] func(ctx context.Context, items []*T)

// inUseFn refuses deleting a row anything still references (see
// Deps.refuseInUse), and otherwise returns the links the delete takes from
// rows that stay, nil for none. It runs last before store.Delete, once the
// caller is known to be allowed to delete the row.
type inUseFn func(ctx context.Context, kind, id, name string) (*droppedLinks, error)

// mergeOnUpdateFn copies fields the API allows to be omitted on update from
// the existing row onto the incoming body, before validate/upsert run.
// Used for write-only secrets where "no value shipped" means "keep
// existing" (e.g. hostkey stored-mode value); without this they'd fail
// Validate. Nil is a no-op.
type mergeOnUpdateFn[T any] func(existing, incoming *T)

// deletePlanFn deletes kind's row id by the plan whose fingerprint the caller saw (see Deps.deleteByPlan).
type deletePlanFn func(ctx context.Context, kind, id, fingerprint string) (*deleteOutput, error)

func registerKind[T any](
	api huma.API,
	plural, singular string,
	store entityStore[T],
	authzr authz.Authorizer,
	metaOf func(*T) *meta.Metadata,
	validate func(*T) error,
	defaultOwnerKind meta.OwnerKind,
	resolveSlug func(slug string) (string, error),
	guard mutationGuard[T],
	enrich enrichFn[T],
	enrichList enrichListFn[T],
	refuseInUse inUseFn,
	mergeUpdate mergeOnUpdateFn[T],
	gov settings.Reader,
	skipCreate bool,
	protect huma.Middlewares,
	filterSchema *filter.Schema[T],
	usable *usableFilter[T],
	byPlan deletePlanFn,
) kindRows {
	base := "/" + plural
	tag := plural
	checks := kindChecks[T]{plural: plural, singular: singular, authz: authzr, gov: gov, validate: validate, guard: guard}

	findRow := func(ctx context.Context, ref string) (*T, authz.Resource, error) {
		id := ref
		if !ids.Valid(id) {
			resolved, err := resolveSlug(id)
			if err != nil {
				return nil, authz.Resource{}, err
			}
			id = resolved
		}
		v, err := store.Get(ctx, id)
		if err != nil {
			return nil, authz.Resource{}, err
		}
		if v == nil {
			return nil, authz.Resource{}, errSlugNotFound
		}
		return v, authz.Resource{Kind: singular, ID: id, Name: ref, Owner: &metaOf(v).Owner}, nil
	}

	// List. When a filterSchema is supplied the route also parses the raw
	// query (stashed by withRawQuery) into a validated filter/sort/window;
	// unknown or malformed params become a 400 rather than silently matching
	// everything.
	listErrors := []int{401, 500}
	listMW := protect
	var listParams []*huma.Param
	if filterSchema != nil || usable != nil {
		listErrors = []int{400, 401, 500}
		listMW = withRawQuery(protect)
	}
	if filterSchema != nil {
		listParams = filterParams(filterSchema)
	}
	if usable != nil {
		listParams = append(listParams, usable.params(plural)...)
		// A usable_by scope that is not there, or not the caller's to see, answers as a save naming it would.
		listErrors = []int{400, 401, 404, 500}
	}
	huma.Register(api, huma.Operation{
		OperationID: "list_" + plural,
		Method:      http.MethodGet,
		Path:        base,
		Summary:     "List " + plural,
		Description: "Lists the " + plural + " the caller may see. The query parameters filter, sort and page the list; an unknown or malformed parameter answers 400. total counts the matches before limit and offset.",
		Tags:        []string{tag},
		Middlewares: listMW,
		Parameters:  listParams,
		Errors:      listErrors,
	}, func(ctx context.Context, _ *struct{}) (*listResponse[T], error) {
		if err := authzr.Authorize(ctx, plural+".list", authz.Resource{Kind: singular}); err != nil {
			return nil, mapAuthzErr(err)
		}
		query := rawQueryFrom(ctx)
		var usableBy *usableQuery[T]
		if usable != nil {
			var err error
			if usableBy, query, err = usable.take(query); err != nil {
				return nil, err
			}
		}
		items, err := store.List(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if items == nil {
			items = []*T{}
		}
		// Owner-scope BEFORE pagination so Total reflects the set the caller
		// may see, and before enrich so hidden rows aren't enriched.
		if s, ok := authzr.(authz.Scoper); ok {
			visible := items[:0:0]
			for _, it := range items {
				if s.Visible(ctx, singular, metaOf(it).ID, metaOf(it).Owner) {
					visible = append(visible, it)
				}
			}
			items = visible
		}
		if usableBy != nil {
			if items, err = usableBy.keep(ctx, items); err != nil {
				return nil, err
			}
		}
		if enrichList != nil {
			enrichList(ctx, items)
		} else if enrich != nil {
			for _, it := range items {
				enrich(ctx, it)
			}
		}
		out := &listResponse[T]{}
		if filterSchema != nil {
			q, err := filterSchema.Parse(query)
			if err != nil {
				var fe *filter.Error
				if errors.As(err, &fe) {
					return nil, huma.Error400BadRequest(fe.Error())
				}
				return nil, huma.Error400BadRequest(err.Error())
			}
			page, total := q.Apply(items)
			if page == nil {
				page = []*T{}
			}
			out.Body.Items = page
			out.Body.Total = total
		} else {
			out.Body.Items = items
			out.Body.Total = len(items)
		}
		return out, nil
	})

	// Get by slug-or-id
	huma.Register(api, huma.Operation{
		OperationID: "get_" + singular,
		Method:      http.MethodGet,
		Path:        base + "/{ref}",
		Summary:     "Get " + singular + " by slug or id",
		Description: "Reads one " + singular + " by metadata.name or metadata.id; a UUID matches the id first. A row the caller may not see answers 404, as a missing one does.",
		Tags:        []string{tag},
		Middlewares: protect,
		Errors:      []int{401, 404, 500},
	}, func(ctx context.Context, in *refInput) (*itemResponse[T], error) {
		v, res, err := findRow(ctx, in.Ref)
		if err != nil {
			return nil, huma.Error404NotFound(fmt.Sprintf("%s %q not found", singular, in.Ref))
		}
		// Authorized on the fetched row: the decision needs its owner. 404,
		// not 403 — a row the caller may not see must not confirm its
		// existence.
		if err := authzr.Authorize(ctx, plural+".get", res); err != nil {
			if errors.Is(err, authz.ErrUnauthenticated) {
				return nil, mapAuthzErr(err)
			}
			return nil, huma.Error404NotFound(fmt.Sprintf("%s %q not found", singular, in.Ref))
		}
		if enrich != nil {
			enrich(ctx, v)
		}
		return &itemResponse[T]{Body: v}, nil
	})

	// Create — skipped for kinds whose creation requires custom logic
	// (e.g. keys, which generate plaintext server-side and return
	// it once in the response body).
	if !skipCreate {
		huma.Register(api, huma.Operation{
			OperationID:   "create_" + singular,
			Method:        http.MethodPost,
			Path:          base,
			Summary:       "Create " + singular,
			Description:   "Creates a " + singular + ". The server stamps metadata.id and, when metadata.name is omitted, derives it from displayName. An omitted metadata.owner takes the kind's default scope. A referenced row the caller may not see answers 404; a body that breaks a cross-row rule answers 400.",
			Tags:          []string{tag},
			Middlewares:   protect,
			DefaultStatus: http.StatusCreated,
			Errors:        []int{400, 401, 403, 404, 500},
			Responses:     map[string]*huma.Response{"409": conflictResponse(api, createConflicts)},
			RequestBody:   createRequestBody[T](api, singular),
		}, func(ctx context.Context, in *createRequest[T]) (*itemResponse[T], error) {
			v := &in.Body
			m := metaOf(v)
			// Server stamps id+slug. Client-supplied id is discarded so id
			// provenance is auditable.
			m.ID = ids.New()
			m.ResourceVersion = ""
			m.CatalogDetachedAt = nil
			if m.Name == "" {
				base := slug.From(m.DisplayName)
				if base == "" {
					base = singular
				}
				m.Name = slug.Unique(base, slugTakenFn(store, metaOf))
			}
			if err := checkCreate(ctx, checks, defaultOwnerKind, m, v); err != nil {
				return nil, err
			}
			audit.Changed(ctx, []string{audit.AnyField})
			if err := insertRow(ctx, store, v); err != nil {
				return nil, mapWriteErr(singular, m.ID, err)
			}
			created, err := store.Get(ctx, m.ID)
			if err != nil {
				return nil, huma.Error500InternalServerError("created but could not read back: " + err.Error())
			}
			if enrich != nil {
				enrich(ctx, created)
			}
			return &itemResponse[T]{Body: created}, nil
		})
	}

	// Update by id
	huma.Register(api, huma.Operation{
		OperationID: "update_" + singular,
		Method:      http.MethodPut,
		Path:        base + "/by-id/{id}",
		Summary:     "Update " + singular + " by id",
		Description: "Replaces the " + singular + ". When metadata.resourceVersion is set, the update applies only while the stored row still has that version; otherwise it fails with 409 and error code stale_resource_version. Without it the update is unconditional. A metadata.owner different from the stored one moves the row to that scope: it needs create permission there, and fails with 409 resource_in_use while rows that reference it could not do so from the new scope. An omitted owner keeps the stored one; kinds whose owner follows a spec field (spec.teamId on a project, spec.scope on a role binding) take it from that field. A service account keeps the project, team or user it was made under: a spec.projectId that contradicts its owner answers 400, a new owner 409 resource_in_use.",
		Tags:        []string{tag},
		Middlewares: protect,
		Errors:      []int{400, 401, 403, 404, 500},
		Responses:   map[string]*huma.Response{"409": conflictResponse(api, updateConflicts)},
	}, func(ctx context.Context, in *updateRequest[T]) (*itemResponse[T], error) {
		existing, err := store.Get(ctx, in.ID)
		if err != nil || existing == nil {
			return nil, huma.Error404NotFound(fmt.Sprintf("%s with id %q not found", singular, in.ID))
		}
		v := &in.Body
		if err := checkUpdate(ctx, checks, metaOf, mergeUpdate, in.ID, existing, v); err != nil {
			return nil, err
		}
		audit.Changed(ctx, audit.DiffFields(existing, v))
		if err := updateRow(ctx, store, metaOf(v), v); err != nil {
			return nil, mapWriteErr(singular, in.ID, err)
		}
		updated, err := store.Get(ctx, in.ID)
		if err != nil {
			return nil, huma.Error500InternalServerError("updated but could not read back: " + err.Error())
		}
		if enrich != nil {
			enrich(ctx, updated)
		}
		return &itemResponse[T]{Body: updated}, nil
	})

	// Delete by id. The route is always registered so the OpenAPI doc
	// advertises it for every kind (no `delete?: never` gaps in the
	// generated client); whether a delete actually succeeds is decided at
	// request time by the Authorizer, settings.Governs and the row's
	// references, not the spec shape.
	huma.Register(api, huma.Operation{
		OperationID:   "delete_" + singular,
		Method:        http.MethodDelete,
		Path:          base + "/by-id/{id}",
		Summary:       "Delete " + singular + " by id",
		Description:   "Deletes the " + singular + ". Without plan: answers 204, or 200 with {\"detached\": [...]} grouped like blockers when the delete took links from rows that stay: a policy that loses a rate limit or budget, or narrows to the pools and credentials it still links. While other rows still reference it, answers 409 resource_in_use with the blockers. With plan (the fingerprint GET …/delete-plan answered): in one transaction, computes the plan again, and when it is unchanged and has no blocks, deletes the target and every row in deletes, edits every row in changes, and answers 200 with the plan as applied.",
		Tags:          []string{tag},
		Middlewares:   protect,
		DefaultStatus: http.StatusNoContent,
		Errors:        []int{400, 401, 403, 404, 500},
		Responses: map[string]*huma.Response{
			"204": {Description: "The row is deleted and no other row lost a link."},
			"200": oneOfResponse(api, "The row is deleted. Without plan, the body lists the links it took from rows that stay (deleteDetachedBody); with plan, it is the plan as applied (DeletePlan).", deleteDetachedBody{}, DeletePlan{}),
			"409": conflictResponse(api, deleteConflicts),
		},
	}, func(ctx context.Context, in *deleteInput) (*deleteOutput, error) {
		if in.Plan != "" {
			if byPlan == nil {
				return nil, huma.Error400BadRequest(singular + " takes no delete plan; delete it without plan")
			}
			return byPlan(ctx, singular, in.ID, in.Plan)
		}
		existing, err := store.Get(ctx, in.ID)
		if err != nil || existing == nil {
			return nil, huma.Error404NotFound(fmt.Sprintf("%s with id %q not found", singular, in.ID))
		}
		dropped, err := checkDelete(ctx, checks, refuseInUse, metaOf(existing), existing)
		if err != nil {
			return nil, err
		}
		audit.Changed(ctx, []string{audit.AnyField})
		if err := store.Delete(ctx, in.ID); err != nil {
			if managed := managedError(err); managed != nil {
				return nil, managed
			}
			// A store that answers in HTTP terms (a race the references scan lost) is passed through.
			var se huma.StatusError
			if errors.As(err, &se) {
				return nil, err
			}
			// The directory's foreign keys refused it: a row the scan above missed references it now, and the scan answers with that row.
			if errors.Is(err, directory.ErrInvalid) && refuseInUse != nil {
				if _, inUse := refuseInUse(ctx, singular, in.ID, metaOf(existing).Name); inUse != nil {
					return nil, inUse
				}
			}
			return nil, huma.Error404NotFound(fmt.Sprintf("%s with id %q not found: %s", singular, in.ID, err.Error()))
		}
		return dropped.answer(ctx), nil
	})

	return kindRows{
		plural: plural, singular: singular, defaultOwner: defaultOwnerKind,
		find: func(ctx context.Context, ref string) (authz.Resource, error) {
			v, res, err := findRow(ctx, ref)
			if err != nil {
				return authz.Resource{}, err
			}
			res.Name = metaOf(v).Name
			return res, nil
		},
	}
}
