// The usable_by list filter: a picker in a team, project or personal context lists only the rows a row of that context may link, by the same refcheck rule a save applies. usable_for picks which linking row asks, where a kind is linked by more than one.

package control

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/pkg/meta"
)

const (
	usableByParam  = "usable_by"
	usableForParam = "usable_for"
)

// usablePurpose is one linking row's rule: check answers whether a row of linker kind owned by by may link t.
type usablePurpose[T any] struct {
	// name is the usable_for value, such as "pool".
	name string
	// linker names the linking row in descriptions, such as "a pool".
	linker string
	// kind is the linking row's singular kind, such as "pool": the caller must be allowed to create or update one in the usable_by scope.
	kind string
	// check is a refcheck.Checker method, such as refcheck.Checker.UsablePool, run on the request's checker.
	check func(c refcheck.Checker, ctx context.Context, t *T, by meta.Owner) error
}

// usableFilter is one kind's usable_by rules over the checker its saves use; the first purpose is the default.
type usableFilter[T any] struct {
	checker  refcheck.Checker
	purposes []usablePurpose[T]
}

// usableFor is a kind's usable_by filter with one purpose per linking kind, the first the default; each is asked for by naming its kind in usable_for.
func usableFor[T any](c refcheck.Checker, kind string, check func(refcheck.Checker, context.Context, *T, meta.Owner) error) *usableFilter[T] {
	return (&usableFilter[T]{checker: c}).or(kind, check)
}

// or adds the purpose of a row of kind linking T.
func (u *usableFilter[T]) or(kind string, check func(refcheck.Checker, context.Context, *T, meta.Owner) error) *usableFilter[T] {
	u.purposes = append(u.purposes, usablePurpose[T]{name: kind, linker: linkerText(kind), kind: kind, check: check})
	return u
}

func linkerText(kind string) string {
	return "a " + strings.ReplaceAll(kind, "-", " ")
}

// mayWriteIn reports whether the caller may create or update a row of kind owned by scope, as a save of that row decides. The probe is not audited: it answers a picker, not a write.
func mayWriteIn(ctx context.Context, az authz.Authorizer, kind string, scope meta.Owner) bool {
	// An organization row of an admin-only kind takes an admin in every mode, as refuseOrganizationOwner has it.
	if scope.Kind == meta.OwnerOrganization && authz.OrganizationAdminOnly(kind) && !authz.Admin(ctx, az) {
		return false
	}
	az = unaudited(az)
	for _, verb := range []string{".create", ".update"} {
		if az.Authorize(ctx, authz.Plural(kind)+verb, authz.Resource{Kind: kind, Owner: &scope}) == nil {
			return true
		}
	}
	return false
}

func (u *usableFilter[T]) params(plural string) []*huma.Param {
	def := u.purposes[0]
	by := &huma.Param{
		Name: usableByParam,
		In:   "query",
		Description: fmt.Sprintf("Only the %s %s owned by this scope may link, by the rule a save of that row applies: system, organization (admins only), user:<id>, team:<id> or project:<id>.",
			plural, def.linker),
		Schema: &huma.Schema{Type: "string", Pattern: `^(system|organization|(user|team|project):[^:]+)$`},
	}
	names := make([]any, len(u.purposes))
	var each []string
	for i, p := range u.purposes {
		names[i] = p.name
		each = append(each, fmt.Sprintf("%s: what %s owned by the usable_by scope may link", p.name, p.linker))
	}
	if len(u.purposes) > 1 {
		by.Description = fmt.Sprintf("Only the %s a row owned by this scope may link, by the rule a save of that row applies; usable_for says which row: system, organization (admins only), user:<id>, team:<id> or project:<id>.", plural)
	}
	return []*huma.Param{by, {
		Name:        usableForParam,
		In:          "query",
		Description: fmt.Sprintf("Which row usable_by asks for (%s). Default %s. Only with usable_by.", strings.Join(each, "; "), def.name),
		Schema:      &huma.Schema{Type: "string", Enum: names, Default: def.name},
	}}
}

// usableQuery is a parsed usable_by: the scope, the purpose it asks for, and the checker that answers it.
type usableQuery[T any] struct {
	by      meta.Owner
	purpose usablePurpose[T]
	checker refcheck.Checker
}

// keep returns the items a row owned by q.by may link for q's purpose, or the scope's own refusal (refcheck.Checker.UsableScope) when it does not exist or the linking kind cannot live there, or 403 when the caller may not write the linking row there. The checker's reads are memoized for this one answer, so checking every row reads each stored row once.
func (q *usableQuery[T]) keep(ctx context.Context, items []*T) ([]*T, error) {
	c := q.checker
	c.Rows = c.Rows.Memoized()
	if err := refuseOrganizationOwner(ctx, c.Authz, q.purpose.kind, q.by); err != nil {
		return nil, err
	}
	if err := c.UsableScope(ctx, q.by); err != nil {
		return nil, refErr(err)
	}
	if !mayWriteIn(ctx, c.Authz, q.purpose.kind, q.by) {
		return nil, huma.Error403Forbidden(fmt.Sprintf("you may not write %s owned by %s", q.purpose.linker, ownerKeyOf(q.by)))
	}
	out := items[:0:0]
	for _, it := range items {
		err := q.purpose.check(c, ctx, it, q.by)
		if err == nil {
			out = append(out, it)
			continue
		}
		var re *refcheck.Error
		if !errors.As(err, &re) || re.Status >= http.StatusInternalServerError {
			return nil, huma.Error500InternalServerError(err.Error())
		}
	}
	return out, nil
}

// take parses usable_by and usable_for out of q, returning the query (nil when usable_by is absent) and q without them, so the filter schema never sees them.
func (u *usableFilter[T]) take(q url.Values) (*usableQuery[T], url.Values, error) {
	byVals, hasBy := q[usableByParam]
	forVals, hasFor := q[usableForParam]
	if !hasBy {
		if hasFor {
			return nil, nil, huma.Error400BadRequest(usableForParam + " applies only with " + usableByParam)
		}
		return nil, q, nil
	}
	if len(byVals) != 1 || len(forVals) > 1 {
		return nil, nil, huma.Error400BadRequest(usableByParam + " and " + usableForParam + " take one value each")
	}
	by, err := parseScope(byVals[0])
	if err != nil {
		return nil, nil, huma.Error400BadRequest(usableByParam + ": " + err.Error())
	}
	out := &usableQuery[T]{by: by, purpose: u.purposes[0], checker: u.checker}
	if hasFor {
		found := false
		for _, p := range u.purposes {
			if p.name == forVals[0] {
				out.purpose, found = p, true
			}
		}
		if !found {
			return nil, nil, huma.Error400BadRequest(fmt.Sprintf("%s: %q is not a purpose of this list", usableForParam, forVals[0]))
		}
	}
	rest := maps.Clone(q)
	delete(rest, usableByParam)
	delete(rest, usableForParam)
	return out, rest, nil
}

// parseScope reads "system", "organization", "user:<id>", "team:<id>" or "project:<id>".
func parseScope(s string) (meta.Owner, error) {
	if k := meta.OwnerKind(s); k == meta.OwnerSystem || k == meta.OwnerOrganization {
		return meta.Owner{Kind: k}, nil
	}
	kind, id, _ := strings.Cut(s, ":")
	switch k := meta.OwnerKind(kind); k {
	case meta.OwnerUser, meta.OwnerTeam, meta.OwnerProject:
		if id == "" || strings.Contains(id, ":") {
			return meta.Owner{}, fmt.Errorf("%q names no %s id", s, kind)
		}
		return meta.Owner{Kind: k, ID: id}, nil
	}
	return meta.Owner{}, fmt.Errorf("%q is not system, organization, user:<id>, team:<id> or project:<id>", s)
}
