package apply

import (
	"context"
	"errors"
	"fmt"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/refcheck"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/auth/directory"
	authmanifest "github.com/wyolet/relay/auth/manifest"
)

// The auth module's kinds (Team, Project, ServiceAccount, Group, Role, RoleBinding, User) are written through its directory, so the module's validation and grant checks hold apply's rows to the same rules as every other write path. Relay's own plan, authorization, governance and prune rules still run first.

var errNoDirectory = errors.New("apply: the account, tenancy and RBAC stores are not all wired")

// directoryFor is opts.Directory, or a directory over opts.Stores whose grant check probes opts.Authz. A forced apply also writes over groups a provisioning source manages.
func directoryFor(opts Options) (*directory.Directory, error) {
	dir, err := newDirectory(opts)
	if err != nil || !opts.Force {
		return dir, err
	}
	return dir.WithWriter(directory.Writer{Force: true}), nil
}

func newDirectory(opts Options) (*directory.Directory, error) {
	if opts.Directory != nil {
		return opts.Directory, nil
	}
	s := opts.Stores
	if s.Team == nil || s.Project == nil || s.ServiceAccount == nil || s.Group == nil ||
		s.Role == nil || s.RoleBinding == nil || s.User == nil {
		return nil, errNoDirectory
	}
	return directory.New(directory.Config{
		Stores: directory.Stores{
			Users: s.User.Directory(), Groups: s.Group.Directory(), Teams: s.Team.Directory(),
			Projects: s.Project.Directory(), ServiceAccounts: s.ServiceAccount.Directory(),
			Roles: s.Role.Directory(), RoleBindings: s.RoleBinding.Directory(),
		},
		Grants: refcheck.Grants{Authz: opts.Authz},
		Kinds:  role.Kinds,
		Verbs:  role.Verbs,
	})
}

func planDirectory[D, T any](ctx context.Context, b *builder, toRow func(*T) (any, error), k kindWiring[D, T]) error {
	k.Upsert = throughDirectory(b, toRow)
	k.Delete = deleteThroughDirectory(b, k.Kind)
	return planKind(ctx, b, k)
}

// throughDirectory is a kind's Upsert: the relay row converted to the directory's and written as the caller in ctx.
func throughDirectory[T any](b *builder, toRow func(*T) (any, error)) func(context.Context, *T) error {
	return func(ctx context.Context, row *T) error {
		if b.dirErr != nil {
			return b.dirErr
		}
		r, err := toRow(row)
		if err != nil {
			return err
		}
		return authmanifest.Write(ctx, b.dir, refcheck.Principal(ctx, b.opts.Authz), r)
	}
}

// groupChecks is the Group kind's Check: the managed-group rule, relay's reference rules, then the directory's membership grant check, so a refused group fails the plan before anything is written. The check probes through the directory's own grant checker, which the handlers build over the unaudited authorizer; the write runs it again.
func groupChecks(b *builder) func(context.Context, *group.Group) error {
	refs := refsFor(b, refcheck.Checker.Group)
	return func(ctx context.Context, g *group.Group) error {
		if err := b.refuseManagedGroup(g.Meta.ID); err != nil {
			return err
		}
		if err := b.groupPersonalAccountRule(g); err != nil {
			return err
		}
		if refs == nil {
			return nil
		}
		if err := refs(ctx, g); err != nil {
			return err
		}
		// Without a directory the write itself fails; there is nothing to probe through.
		if b.dir == nil {
			return nil
		}
		return b.dir.CheckMembershipGrants(ctx, refcheck.Principal(ctx, b.opts.Authz), g.ToDirectory())
	}
}

// groupPersonalAccountRule applies the control API's rules for a group that turns personal accounts on or off (the document carries the stored value, see Keep): it stays system-owned, and only an admin changes or deletes it (g nil with id).
func (b *builder) groupPersonalAccountRule(g *group.Group) error {
	if err := g.PersonalAccountOwnerRule(); err != nil {
		return err
	}
	if b.operator {
		return nil
	}
	for _, prev := range b.rows.Groups {
		if prev.Meta.ID == g.Meta.ID && prev.Spec.PersonalAccount != "" && !group.SameExceptPersonalAccount(prev, g) {
			return groupPersonalAccountAdminOnly(prev.Meta.Name)
		}
	}
	return nil
}

func groupPersonalAccountAdminOnly(name string) error {
	return fmt.Errorf("%w: group %q turns its members' personal accounts on or off, so only an admin edits or deletes it", authz.ErrForbidden, name)
}

// refuseManagedGroup is the directory's managed-group rule run while planning: a stored group a provisioning source manages is written only by a forced apply, and refusing it here keeps the rest of the bundle from being written first.
func (b *builder) refuseManagedGroup(id string) error {
	if b.opts.Force {
		return nil
	}
	for _, g := range b.rows.Groups {
		if g.Meta.ID == id && g.External != nil && g.External.Source != "" {
			return &directory.ManagedError{Kind: "group", Name: g.Meta.Name, Source: g.External.Source}
		}
	}
	return nil
}

// deleteThroughDirectory is a kind's Delete.
func deleteThroughDirectory(b *builder, kind string) func(context.Context, string) error {
	return func(ctx context.Context, id string) error {
		if b.dirErr != nil {
			return b.dirErr
		}
		return authmanifest.Delete(ctx, b.dir, kind, id)
	}
}

// converted adapts a fallible ToDirectory to throughDirectory.
func converted[T, D any](to func(*T) (*D, error)) func(*T) (any, error) {
	return func(t *T) (any, error) {
		d, err := to(t)
		if err != nil {
			return nil, err
		}
		return d, nil
	}
}

// infallible adapts a ToDirectory that cannot fail.
func infallible[T, D any](to func(*T) *D) func(*T) (any, error) {
	return func(t *T) (any, error) { return to(t), nil }
}
