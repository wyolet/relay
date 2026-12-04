package manifest

import (
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
)

// ---------------------------------------------------------------------------
// Role / RoleBinding
// ---------------------------------------------------------------------------

// ToRole translates through the auth module, which makes every role the organization's: a role is a rule set anyone may be bound to, so ownership is relay's, not the manifest author's.
func ToRole(d RoleDTO, idx Resolver) (*role.Role, error) {
	row, err := AuthManifests.ToRole(roleDoc(d), authRefs{idx})
	if err != nil {
		return nil, fromAuthError(err)
	}
	return role.FromDirectory(row), nil
}

func FromRole(r *role.Role, rev ReverseResolver) RoleDTO {
	d, _ := fromAuthDoc(rendered(AuthManifests.FromRole(r.ToDirectory(), authNames{rev})))
	dto := *d.Role
	dto.APIVersion, dto.Metadata = APIVersion, metaToWire(r.Meta)
	return dto
}

// ToRoleBinding resolves the role name, the scope target, and the subjects
// through the auth module. Owner mirrors spec.scope, so it is re-derived
// rather than read from the wire form.
func ToRoleBinding(d RoleBindingDTO, idx Resolver) (*rolebinding.RoleBinding, error) {
	row, err := AuthManifests.ToRoleBinding(roleBindingDoc(d), authRefs{idx})
	if err != nil {
		return nil, fromAuthError(err)
	}
	return rolebinding.FromDirectory(row), nil
}

func FromRoleBinding(b *rolebinding.RoleBinding, rev ReverseResolver) RoleBindingDTO {
	d, _ := fromAuthDoc(rendered(AuthManifests.FromRoleBinding(b.ToDirectory(), authNames{rev})))
	dto := *d.RoleBinding
	dto.APIVersion, dto.Metadata = APIVersion, metaToWire(b.Meta)
	dto.Metadata.Owner.Name = dto.Spec.Scope.Name
	return dto
}
