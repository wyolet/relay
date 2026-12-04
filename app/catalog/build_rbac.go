package catalog

import (
	"sort"

	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/pkg/meta"
)

// addRoles folds Roles into the snapshot. Roles have no outbound refs, so
// there is nothing to sanitize.
func (s *Snapshot) addRoles(roles []*role.Role) {
	for _, r := range roles {
		s.rolesByID[r.Meta.ID] = r
		s.rolesByName[r.Meta.Name] = r
	}
}

// addRoleBindings folds RoleBindings into the snapshot.
//
// Indexes: roleBindingsByID and roleBindingsBySubject (subject key → the
// bindings naming it, sorted by binding name).
func (s *Snapshot) addRoleBindings(bindings []*rolebinding.RoleBinding, roles, teams, projects idSet) {
	for _, b := range bindings {
		clean, keep := sanitizeRoleBinding(b, roles, teams, projects)
		if !keep {
			continue
		}
		s.roleBindingsByID[clean.Meta.ID] = clean
		for i := range clean.Spec.Subjects {
			key := clean.Spec.Subjects[i].Key()
			s.roleBindingsBySubject[key] = append(s.roleBindingsBySubject[key], clean)
		}
		s.registerRefs(refKey{Kind: refRoleBinding, ID: clean.Meta.ID}, outboundRoleBindingRefs(clean))
	}
	for key := range s.roleBindingsBySubject {
		sortRoleBindings(s.roleBindingsBySubject[key])
	}
}

// sanitizeRoleBinding drops the binding when its Role is missing or its
// scope names a team/project that is not in the snapshot — with no scope
// target there is nothing for the grant to apply to. A system scope is
// indexed as the global one it names.
func sanitizeRoleBinding(b *rolebinding.RoleBinding, roles, teams, projects idSet) (*rolebinding.RoleBinding, bool) {
	if !roles(b.Spec.RoleID) {
		return nil, false
	}
	switch b.Spec.Scope.Kind {
	case meta.OwnerTeam:
		if !teams(b.Spec.Scope.ID) {
			return nil, false
		}
	case meta.OwnerProject:
		if !projects(b.Spec.Scope.ID) {
			return nil, false
		}
	}
	clean := *b
	clean.StampOwner()
	return &clean, true
}

func sortRoleBindings(list []*rolebinding.RoleBinding) {
	sort.Slice(list, func(i, j int) bool { return list[i].Meta.Name < list[j].Meta.Name })
}
