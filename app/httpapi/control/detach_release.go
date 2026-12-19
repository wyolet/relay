package control

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/internal/relationship"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/app/share"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/meta"
)

// release makes the referencing row it let go of t, mirroring the detachable
// fields the references scan reports. It returns nil, leaving the row as it
// was, when the caller may not update the row or the row would not be valid
// without t; an error aborts the whole detach.
func (d Deps) release(ctx context.Context, it referenceItem, t detachTarget) (*releasedRow, error) {
	e := d.referenceEdit(it.Kind, t.gone())
	if e == nil {
		return nil, nil
	}
	return e.apply(ctx, d, it)
}

// goneRows matches the rows a referencing row lets go of: by id, as a role binding subject, and as a role an account holds by name.
type goneRows struct {
	id      func(string) bool
	subject func(rolebinding.Subject) bool
	role    func(name string) bool
}

func (t detachTarget) gone() goneRows {
	want := bindingSubject(t.kind, t.id, t.name)
	return goneRows{id: is(t.id), subject: relationship.MatchesSubject(want), role: is(t.name)}
}

// editRefusal is why a referencing row cannot let go: "" when it can.
type editRefusal string

const (
	// editLeftEmpty: the row would hold no entry, or not be valid, without what it lets go of.
	editLeftEmpty editRefusal = "left_empty"
	// editNotPermitted: the caller may not see or update the row, or its update's guard refuses.
	editNotPermitted editRefusal = "not_permitted"
)

// referenceEditor lets one referencing row go of what it was built for, through the checks the row's own update runs.
type referenceEditor interface {
	apply(ctx context.Context, d Deps, it referenceItem) (*releasedRow, error)
	// refusal runs every check apply runs and writes nothing.
	refusal(ctx context.Context, d Deps, it referenceItem) (editRefusal, error)
}

// referenceEdit is the edit that lets a row of kind go of the rows gone matches; nil for a kind whose references are not edited away.
func (d Deps) referenceEdit(kind string, gone goneRows) referenceEditor {
	s := d.Stores
	switch kind {
	case "pricing":
		return rowEdit[pricing.Pricing]{
			plural: "pricings", store: s.Pricing, validate: (*pricing.Pricing).Validate,
			metaOf: func(p *pricing.Pricing) *meta.Metadata { return &p.Meta },
			drop:   func(p *pricing.Pricing) bool { return dropKeepingOne(&p.Spec.TargetModelIDs, gone.id) },
		}
	case "host-binding":
		return rowEdit[binding.Binding]{
			plural: "host-bindings", store: s.Binding, validate: (*binding.Binding).Validate,
			metaOf: func(b *binding.Binding) *meta.Metadata { return &b.Meta },
			drop:   func(b *binding.Binding) bool { return clearMatching(&b.Spec.PricingID, gone.id) },
		}
	case "role-binding":
		return rowEdit[rolebinding.RoleBinding]{
			plural: "role-bindings", store: s.RoleBinding, guard: guardRoleBinding(d),
			validate: func(b *rolebinding.RoleBinding) error { b.StampOwner(); return b.Validate() },
			metaOf:   func(b *rolebinding.RoleBinding) *meta.Metadata { return &b.Meta },
			drop:     func(b *rolebinding.RoleBinding) bool { return dropKeepingOne(&b.Spec.Subjects, gone.subject) },
		}
	case "user":
		return roleEdit{gone: gone.role}
	}
	return nil
}

// releaseShare revokes an account shared from the target, as its own delete does: by a caller who may share the real account or delete in the receiver's scope, always going through. It returns the share and every row the revoke changed.
func (d Deps) releaseShare(ctx context.Context, it referenceItem) ([]releasedRow, error) {
	a, err := d.Stores.Account.Get(ctx, it.ID)
	if err != nil || a == nil || !a.IsShared() {
		return nil, err
	}
	src, err := d.Stores.Account.Get(ctx, a.Spec.SourceAccountID)
	if err != nil {
		return nil, err
	}
	if src == nil || refs(d).MayShare(ctx, src) != nil {
		if err := d.Authz.Authorize(ctx, "accounts.delete", authz.Resource{Kind: "account", ID: a.Meta.ID, Owner: &a.Meta.Owner}); err != nil {
			return nil, failOrKeep(mapAuthzErr(err))
		}
	}
	changes, err := share.Revoke(ctx, d.shareStores(), a.Meta.ID)
	if err != nil {
		return nil, err
	}
	out := []releasedRow{{item: it, action: "accounts.delete", fields: []string{audit.AnyField}}}
	for _, c := range revokeItems(changes) {
		out = append(out, releasedRow{item: c, action: authz.Plural(c.Kind) + ".update", fields: []string{c.Via}})
	}
	return out, nil
}

// rowEdit lets one referencing row of type T go of the target through the
// checks the row's PUT runs: visibility, the update grant, governance,
// Validate, and the kind's reference guard.
type rowEdit[T any] struct {
	plural   string
	store    entityStore[T]
	metaOf   func(*T) *meta.Metadata
	validate func(*T) error
	guard    mutationGuard[T]
	// drop removes the target from the row, false when the row cannot let go.
	drop func(*T) bool
}

// editAllowed reports whether governance permits an edit of kind under ownerKind.
func editAllowed(snap settings.Reader, kind string, ownerKind meta.OwnerKind, isAdmin bool) bool {
	return settings.Governs(snap, settings.OpEdit, kind, string(ownerKind), isAdmin) == nil
}

// valid reports whether v passes the row's validate check.
func (e rowEdit[T]) valid(v *T) bool {
	return e.validate(v) == nil
}

func (e rowEdit[T]) apply(ctx context.Context, d Deps, it referenceItem) (*releasedRow, error) {
	existing, next, refused, err := e.prepare(ctx, d, it)
	if err != nil || refused != "" || existing == nil {
		return nil, err // a refused row is left in place: reported as a remaining blocker
	}
	e.metaOf(next).Dirty = true
	if err := e.store.Upsert(ctx, next); err != nil {
		return nil, err
	}
	return &releasedRow{item: it, action: e.plural + ".update", fields: audit.DiffFields(existing, next)}, nil
}

func (e rowEdit[T]) refusal(ctx context.Context, d Deps, it referenceItem) (editRefusal, error) {
	_, _, refused, err := e.prepare(ctx, d, it)
	return refused, err
}

// prepare reads the row twice, so existing stays the before-image for the audit diff, and returns next with the target dropped once every check passed; existing is nil for a row no longer stored.
func (e rowEdit[T]) prepare(ctx context.Context, d Deps, it referenceItem) (existing, next *T, refused editRefusal, err error) {
	existing, err = e.store.Get(ctx, it.ID)
	if err != nil || existing == nil {
		return nil, nil, "", err
	}
	next, err = e.store.Get(ctx, it.ID)
	if err != nil || next == nil {
		return nil, nil, "", err
	}
	if !e.drop(next) || !e.valid(next) {
		return existing, nil, editLeftEmpty, nil
	}
	m := e.metaOf(existing)
	if !visibleTo(ctx, d.Authz, it.Kind, it.ID, m.Owner) {
		return existing, nil, editNotPermitted, nil
	}
	if err := d.Authz.Authorize(ctx, e.plural+".update", authz.Resource{Kind: it.Kind, ID: it.ID, Owner: &m.Owner}); err != nil {
		return existing, nil, editNotPermitted, failOrKeep(mapAuthzErr(err))
	}
	if !editAllowed(d.Catalog, it.Kind, m.GovernedOwnerKind(), authz.IsAdmin(ctx)) {
		return existing, nil, editNotPermitted, nil
	}
	if e.guard != nil {
		if err := e.guard(ctx, "update", existing, next); err != nil {
			return existing, nil, editNotPermitted, failOrKeep(mapGuardErr(err))
		}
	}
	return existing, next, "", nil
}

// roleEdit drops the roles gone matches from an account.
type roleEdit struct {
	gone func(name string) bool
}

func (e roleEdit) apply(ctx context.Context, d Deps, it referenceItem) (*releasedRow, error) {
	return d.releaseRole(ctx, it, e.gone)
}

// refusal asks what updateUser asks before it writes a change of roles: the update grant and an admin.
func (e roleEdit) refusal(ctx context.Context, d Deps, it referenceItem) (editRefusal, error) {
	if err := d.Authz.Authorize(ctx, "users.update", userResource(it.ID)); err != nil {
		return editNotPermitted, failOrKeep(mapAuthzErr(err))
	}
	if admin := refcheck.RequireAdmin(ctx, d.Authz, "changing roles") == nil; admin {
		return "", nil
	}
	return editNotPermitted, nil
}

// releaseRole drops the roles gone matches from an account through the
// account's own update, so its admin-only and last-admin guards decide.
// Sessions are ended by the caller once the transaction commits.
func (d Deps) releaseRole(ctx context.Context, it referenceItem, gone func(name string) bool) (*releasedRow, error) {
	u, err := d.Users.Get(ctx, it.ID)
	if err != nil || u == nil {
		return nil, err
	}
	roles := u.Roles
	if !dropEntries(&roles, gone) {
		return nil, nil
	}
	in := &userUpdateInput{ID: u.ID}
	in.Body.Roles = &roles
	// No revoker: ending a session cannot roll back with the transaction.
	inTx := d
	inTx.Sessions = nil
	users := directoryUsers{Store: d.Users, ops: newDirectoryOps(inTx)}
	if _, err := updateUser(ctx, users, d.Authz, in); err != nil {
		return nil, failOrKeep(err)
	}
	return &releasedRow{item: it, action: "users.update", fields: []string{"roles"}}, nil
}

// failOrKeep returns nil when err only refuses the one row — the caller may
// not edit it, or the edit would break a rule — so detach leaves the row and
// goes on. A server-side failure comes back to abort the transaction.
func failOrKeep(err error) error {
	var se huma.StatusError
	if errors.As(err, &se) && se.GetStatus() < http.StatusInternalServerError {
		return nil
	}
	return err
}

// Groups are named by slug, service accounts by id.
func bindingSubject(kind, id, name string) rolebinding.Subject {
	if kind == "group" {
		return rolebinding.Subject{Kind: rolebinding.SubjectGroup, Name: name}
	}
	return rolebinding.Subject{Kind: rolebinding.SubjectServiceAccount, ID: id}
}

// clearMatching empties ref when match selects it.
func clearMatching(ref *string, match func(string) bool) bool {
	if *ref == "" || !match(*ref) {
		return false
	}
	*ref = ""
	return true
}

func is(id string) func(string) bool {
	return func(s string) bool { return s == id }
}

// dropEntries removes the entries match selects, reporting whether there
// were any. A list left empty becomes nil.
func dropEntries[E any](list *[]E, match func(E) bool) bool {
	left := slices.DeleteFunc(slices.Clone(*list), match)
	if len(left) == len(*list) {
		return false
	}
	if len(left) == 0 {
		left = nil
	}
	*list = left
	return true
}

// dropKeepingOne is dropEntries for a list that needs an entry: the row lets
// go only while the list holds another.
func dropKeepingOne[E any](list *[]E, match func(E) bool) bool {
	if !slices.ContainsFunc(*list, func(e E) bool { return !match(e) }) {
		return false
	}
	return dropEntries(list, match)
}
