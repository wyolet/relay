package apply

import (
	"context"
	"fmt"
	"log/slog"
	"sort"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/pkg/meta"
)

// kindWiring is the per-kind glue planKind needs: the documents, the name→id
// map they mint into, the stored rows, and the translate/store calls.
type kindWiring[D any, T any] struct {
	Kind   string
	Docs   []*D
	Names  map[string]string
	Rows   []*T
	To     func(D, manifest.Resolver) (*T, error)
	Meta   func(*T) *meta.Metadata
	Upsert func(context.Context, *T) error
	Delete func(context.Context, string) error
	// Check is a cross-entity rule the row's own Validate cannot see (it
	// reads one row, not the plan). Runs on create and update only, and
	// reports the same error the API's guard for that rule reports.
	Check func(context.Context, *T) error
	// CheckDelete refuses a prune of a stored row before anything is written, as Check does a write.
	CheckDelete func(*T) error
	// Keep copies server-managed state from the stored row onto the declared
	// one before the diff, so neither the diff nor an update touches it. An
	// error refuses a document that tries to change such state.
	Keep func(prev, next *T) error
	// CheckCreate refuses a create the control API would not let this caller make.
	CheckCreate func(*T) error
}

func planKind[D any, T any](ctx context.Context, b *builder, k kindWiring[D, T]) error {
	route := KindRoutes[k.Kind]
	existing := make(map[string]*T, len(k.Rows))
	for _, row := range k.Rows {
		existing[k.Meta(row).Name] = row
	}

	declared := make(map[string]bool, len(k.Docs))
	for _, d := range k.Docs {
		wm := manifest.PayloadMeta(d)
		name := wm.Name
		if declared[name] {
			return &DuplicateError{Kind: k.Kind, Name: name}
		}
		declared[name] = true

		obj, err := k.To(*d, b.idx)
		if err != nil {
			return fmt.Errorf("apply: %s %q: %w", k.Kind, name, err)
		}
		m := k.Meta(obj)
		m.ID = k.Names[name]
		// A declared row is owned by apply, so it is not hand-edited.
		m.Dirty = false
		shared := authz.SharedCatalogKind(route.Singular)
		// A document written before the organization owner names the moved rows system; the catalog seed keeps its own owners.
		if m.Owner.Kind == meta.OwnerSystem && !b.opts.CatalogSeed {
			var stored meta.Owner
			if prev, ok := existing[name]; ok {
				stored = k.Meta(prev).Owner
			}
			if authz.SystemMeansOrganization(route.Singular, stored) {
				m.Owner = meta.Global
			}
		}
		switch {
		case shared && m.Owner == (meta.Owner{Kind: meta.OwnerUser}):
			// Catalog documents written before the shared-kind rule use an
			// id-less user owner to mean "the operator's"; whoever applies
			// them, that is the deployment.
			m.Owner = meta.Owner{Kind: meta.OwnerSystem}
		case shared && m.Owner.Tenant():
			return &InvalidError{Kind: k.Kind, Name: name, Err: fmt.Errorf("%s is shared catalog data and cannot be owned by a %s", route.Singular, m.Owner.Kind)}
		case m.Owner.Kind == meta.OwnerOrganization && !authz.OrganizationKind(route.Singular):
			return &InvalidError{Kind: k.Kind, Name: name, Err: fmt.Errorf("%s cannot be owned by the organization", route.Singular)}
		case m.Owner.Kind == meta.OwnerUser && m.Owner.ID == "":
			// A user owner with no id names nobody; resolve it the way CRUD
			// create does. Cannot fail: only a supplied id is checked.
			_ = refcheck.StampOwnerID(ctx, &m.Owner)
		}

		e := Entry{Kind: k.Kind, Name: name, ID: m.ID, plural: route.Plural, owner: m.Owner}
		if wm.ID != "" && wm.ID != m.ID {
			e.IDMismatch = wm.ID
		}

		prev, found := existing[name]
		// A user's service account is declared by that user, as CRUD's create allows: its keys run under the user's personal account.
		if !found && route.Singular == "service-account" && m.Owner.Kind == meta.OwnerUser {
			if err := refcheck.StampOwnerID(ctx, &m.Owner); err != nil {
				return &InvalidError{Kind: k.Kind, Name: name, Err: fmt.Errorf("spec.user: %w", err)}
			}
		}
		if found && b.opts.CatalogSeed {
			if po := k.Meta(prev).Owner; po.Kind == meta.OwnerOrganization || po.Tenant() {
				slog.Warn("seed: a stored row of this name is not the catalog's; left alone",
					"kind", k.Kind, "name", name, "owner_kind", po.Kind)
				e.ID, e.owner, e.Action = k.Meta(prev).ID, po, ActionConflict
				b.entries = append(b.entries, e)
				continue
			}
		}
		if found {
			pm := k.Meta(prev)
			e.prev = rowState{present: true, dirty: pm.Dirty, updatedAt: pm.UpdatedAt}
			// Only the versioned catalog reseed moves the marker; an apply
			// carries it over and the diff never sees it.
			m.CatalogDetachedAt = pm.CatalogDetachedAt
		}
		if !found {
			e.Action = ActionCreate
			if k.CheckCreate != nil {
				if err := k.CheckCreate(obj); err != nil {
					return &InvalidError{Kind: k.Kind, Name: name, Err: err}
				}
			}
		} else {
			// The stored owner wins: a document must not move a row into
			// another tenant's scope. An operator may still re-parent.
			if !b.admin {
				m.Owner = k.Meta(prev).Owner
			}
			e.owner = m.Owner
			// The organization's rows are never the catalog's, so one moved there sheds the detach mark the catalog gave it.
			if m.Owner.Kind == meta.OwnerOrganization {
				m.CatalogDetachedAt = nil
			}
			if k.Keep != nil {
				if err := k.Keep(prev, obj); err != nil {
					return &InvalidError{Kind: k.Kind, Name: name, Err: err}
				}
			}
			fields := changedFields(viewOf(k.Kind, prev, k.Meta(prev)), viewOf(k.Kind, obj, m))
			switch {
			case len(fields) == 0:
				// A dirty row the document already matches is not drift: an exported operator edit applies back as a no-op.
				e.Action = ActionUnchanged
			case k.Meta(prev).Dirty && !b.opts.Force:
				e.Action = ActionSkipDirty
				e.ChangedFields = fields
			default:
				e.Action = ActionUpdate
				e.ChangedFields = fields
			}
		}
		if e.Action == ActionCreate || e.Action == ActionUpdate {
			// Validation and the reference checks describe the stored row; one
			// the caller may not see is refused before they run.
			if found && !b.visible(ctx, k.Kind, k.Meta(prev).ID, k.Meta(prev).Owner) {
				return &AuthzError{Entry: Entry{Kind: k.Kind, Name: name, plural: route.Plural}, Err: authz.ErrForbidden}
			}
			if err := validateRow(obj); err != nil {
				return &InvalidError{Kind: k.Kind, Name: name, Err: err}
			}
			if k.Check != nil {
				if err := k.Check(ctx, obj); err != nil {
					return &InvalidError{Kind: k.Kind, Name: name, Err: err}
				}
				// The check re-derives owners that mirror a spec field; a
				// document must not move a row into another scope that way.
				if found && !b.admin && m.Owner != k.Meta(prev).Owner {
					return &InvalidError{Kind: k.Kind, Name: name, Err: fmt.Errorf("owner is derived from the spec and cannot move from %s/%s", k.Meta(prev).Owner.Kind, k.Meta(prev).Owner.ID)}
				}
				e.owner = m.Owner
			}
			if b.declared == nil {
				b.declared = map[string]any{}
			}
			b.declared[m.ID] = obj
			if err := b.governs(settings.OpEdit, route.Singular, m); err != nil {
				return &GovernanceError{Kind: k.Kind, Name: name, Err: err}
			}
			row := obj
			e.write = func(ctx context.Context) error { return k.Upsert(ctx, row) }
		}
		b.entries = append(b.entries, e)
	}

	var pruned []Entry
	if b.opts.Prune {
		for _, row := range k.Rows {
			m := k.Meta(row)
			// A row the caller may not see is not theirs to prune, nor to
			// learn about from the checks a prune runs.
			if declared[m.Name] || !prunable(k.Kind, m.Name, m.Owner) || !b.selector.matches(m.Labels) ||
				!b.visible(ctx, k.Kind, m.ID, m.Owner) {
				continue
			}
			if err := b.governs(settings.OpDelete, route.Singular, m); err != nil {
				return &GovernanceError{Kind: k.Kind, Name: m.Name, Err: err}
			}
			if k.CheckDelete != nil {
				if err := k.CheckDelete(row); err != nil {
					return &InvalidError{Kind: k.Kind, Name: m.Name, Err: err}
				}
			}
			id := m.ID
			pruned = append(pruned, Entry{
				Kind: k.Kind, Name: m.Name, ID: id, Action: ActionDelete,
				plural: route.Plural, owner: m.Owner,
				prev:  rowState{present: true, dirty: m.Dirty, updatedAt: m.UpdatedAt},
				write: func(ctx context.Context) error { return k.Delete(ctx, id) },
			})
		}
		sort.Slice(pruned, func(i, j int) bool { return pruned[i].Name < pruned[j].Name })
	}
	b.deletes = append(b.deletes, pruned)
	return nil
}

// validateRow runs the kind's own Validate when it has one. Every catalog
// kind does; the assertion keeps planKind free of a per-kind wiring field.
func validateRow(row any) error {
	v, ok := row.(interface{ Validate() error })
	if !ok {
		return nil
	}
	return v.Validate()
}

// visible reports whether the caller may see a stored row of the manifest
// kind. Loaders and admins see every row.
func (b *builder) visible(ctx context.Context, kind, id string, owner meta.Owner) bool {
	return b.admin || refcheck.Visible(ctx, b.opts.Authz, KindRoutes[kind].Singular, id, owner)
}

// governs applies the governance:<kind> settings to a planned mutation. The
// system and organization tiers of settings.Governs are rules about generic
// CRUD; apply is the declarative loader that owns the deployment's rows
// (providers, hosts, built-in roles, teams, credentials), so those rows are
// exempt here.
func (b *builder) governs(op settings.Op, kind string, m *meta.Metadata) error {
	ownerKind := m.GovernedOwnerKind()
	if b.opts.Gov == nil || (meta.Owner{Kind: ownerKind}).DeploymentWide() {
		return nil
	}
	return settings.Governs(b.opts.Gov, op, kind, string(ownerKind), b.admin)
}
