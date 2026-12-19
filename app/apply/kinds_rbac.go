package apply

import (
	"context"

	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/license"
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
)

func (b *builder) planGroupsAndRoles(ctx context.Context, grpDocs []*manifest.GroupDTO, roleDocs []*manifest.RoleDTO) error {
	if err := planDirectory(ctx, b, infallible((*group.Group).ToDirectory), kindWiring[manifest.GroupDTO, group.Group]{
		Kind: "Group", Docs: grpDocs, Names: b.idx.Groups, Rows: b.rows.Groups,
		To: manifest.ToGroup, Meta: groupMeta,
		Check: groupChecks(b),
		CheckDelete: func(g *group.Group) error {
			if g.Spec.PersonalAccount != "" && !b.operator {
				return groupPersonalAccountAdminOnly(g.Meta.Name)
			}
			return b.refuseManagedGroup(g.Meta.ID)
		},
		// A Group document cannot carry personalAccount, which an admin sets through the API; re-applying the group keeps it.
		Keep: func(prev, next *group.Group) error {
			next.Spec.PersonalAccount = prev.Spec.PersonalAccount
			return nil
		},
	}); err != nil {
		return err
	}
	return planDirectory(ctx, b, infallible((*role.Role).ToDirectory), kindWiring[manifest.RoleDTO, role.Role]{
		Kind: "Role", Docs: roleDocs, Names: b.idx.Roles, Rows: b.rows.Roles,
		To: manifest.ToRole, Meta: roleMeta,
		Check: refsFor(b, refcheck.Checker.Role),
	})
}

func (b *builder) planRoleBindings(ctx context.Context, rbDocs []*manifest.RoleBindingDTO) error {
	return planDirectory(ctx, b, infallible((*rolebinding.RoleBinding).ToDirectory), kindWiring[manifest.RoleBindingDTO, rolebinding.RoleBinding]{
		Kind: "RoleBinding", Docs: rbDocs, Names: b.idx.RoleBindings, Rows: b.rows.RoleBindings,
		To: manifest.ToRoleBinding, Meta: roleBindingMeta,
		Check: refsFor(b, refcheck.Checker.RoleBinding),
	})
}

// checkRoleDocs refuses Role documents apply must not write: a name the
// built-ins own (which would shadow a system role every binding trusts), and
// a custom role on a deployment that is not licensed for one.
func (b *builder) checkRoleDocs(docs []*manifest.RoleDTO) error {
	for _, d := range docs {
		if role.IsBuiltin(d.Metadata.Name) {
			return &ReservedNameError{Kind: "Role", Name: d.Metadata.Name}
		}
		if b.lic != nil && !b.lic.Has(license.FeatureCustomRoles) {
			return &LicenseError{Kind: "Role", Name: d.Metadata.Name, Feature: license.FeatureCustomRoles}
		}
	}
	return nil
}
