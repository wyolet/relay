package refcheck

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/wyolet/relay/app/internal/relationship"
	"github.com/wyolet/relay/app/rolebinding"
)

// CodeInUse is the error code of a write refused because other rows still
// name the row, as a refused delete of a referenced row answers.
const CodeInUse = "resource_in_use"

// maxNamedBindings caps how many bindings a refusal lists by name.
const maxNamedBindings = 10

// GroupRename refuses changing a group's name while a role binding
// names the old one. Group subjects match by name, so the rename would
// silently detach every such binding from the group's members.
func (c Checker) GroupRename(ctx context.Context, oldName, newName string) error {
	if oldName == newName || c.Rows.RoleBindings == nil {
		return nil
	}
	rbs, err := c.Rows.RoleBindings(ctx)
	if err != nil {
		return &Error{Status: http.StatusInternalServerError, Msg: err.Error(), Err: err}
	}
	matches := relationship.MatchesSubject(rolebinding.Subject{Kind: rolebinding.SubjectGroup, Name: oldName})
	var named []string
	total := 0
	for _, rb := range rbs {
		if !slices.ContainsFunc(rb.Spec.Subjects, matches) {
			continue
		}
		total++
		// A binding the caller may not see still blocks, but is only counted.
		if len(named) < maxNamedBindings && Visible(ctx, c.Authz, "role-binding", rb.Meta.ID, rb.Meta.Owner) {
			named = append(named, fmt.Sprintf("role-binding %q", rb.Meta.Name))
		}
	}
	if total == 0 {
		return nil
	}
	list := strings.Join(named, ", ")
	if rest := total - len(named); rest > 0 {
		if list != "" {
			list += ", "
		}
		list += fmt.Sprintf("and %d more", rest)
	}
	noun := "bindings"
	if total == 1 {
		noun = "binding"
	}
	return &Error{
		Status: http.StatusConflict,
		Code:   CodeInUse,
		Msg: fmt.Sprintf("group %q is named by %d %s (%s); remove the group from them or point them at the new name first",
			oldName, total, noun, list),
	}
}
