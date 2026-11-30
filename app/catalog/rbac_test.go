package catalog

import (
	"context"
	"slices"
	"testing"

	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

type roleList []*role.Role

func (l roleList) List(context.Context) ([]*role.Role, error) { return l, nil }

type rbList []*rolebinding.RoleBinding

func (l rbList) List(context.Context) ([]*rolebinding.RoleBinding, error) { return l, nil }

// rbacFixture is one team with a live and a disabled project, one role, and
// the bindings that exercise membership, subject indexing, and ordering.
type rbacFixture struct {
	team     *team.Team
	live     *project.Project
	disabled *project.Project
	pol      *policy.Policy
	role     *role.Role

	global    *rolebinding.RoleBinding
	teamWide  *rolebinding.RoleBinding
	inProject *rolebinding.RoleBinding
	noRole    *rolebinding.RoleBinding
	onDead    *rolebinding.RoleBinding
}

func newRBACFixture() rbacFixture {
	disabled := false
	tm := &team.Team{Meta: meta.Metadata{ID: meta.NewID(), Name: "platform", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	live := &project.Project{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "ml-search"},
		Spec: project.Spec{TeamID: tm.Meta.ID},
	}
	live.StampOwner()
	dead := &project.Project{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "retired"},
		Spec: project.Spec{TeamID: tm.Meta.ID, Enabled: &disabled},
	}
	dead.StampOwner()
	pol := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "ml-search-default", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	r := &role.Role{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "viewer", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: role.Spec{Rules: []role.Rule{{Kinds: []string{"keys"}, Verbs: []string{"get"}}}},
	}

	group := func(name string) rolebinding.Subject {
		return rolebinding.Subject{Kind: rolebinding.SubjectGroup, Name: name}
	}
	binding := func(name, roleID string, scope meta.Owner, subs ...rolebinding.Subject) *rolebinding.RoleBinding {
		b := &rolebinding.RoleBinding{
			Meta: meta.Metadata{ID: meta.NewID(), Name: name},
			Spec: rolebinding.Spec{RoleID: roleID, Scope: scope, Subjects: subs},
		}
		b.StampOwner()
		return b
	}

	eng := group("platform-eng")
	return rbacFixture{
		team: tm, live: live, disabled: dead, pol: pol, role: r,

		global:    binding("zeta-global", r.Meta.ID, meta.Owner{Kind: meta.OwnerSystem}, eng),
		teamWide:  binding("alpha-team", r.Meta.ID, meta.Owner{Kind: meta.OwnerTeam, ID: tm.Meta.ID}, eng),
		inProject: binding("mid-project", r.Meta.ID, meta.Owner{Kind: meta.OwnerProject, ID: live.Meta.ID}, eng),
		noRole:    binding("dangling-role", meta.NewID(), meta.Owner{Kind: meta.OwnerSystem}, eng),
		onDead:    binding("on-disabled", r.Meta.ID, meta.Owner{Kind: meta.OwnerProject, ID: dead.Meta.ID}, eng),
	}
}

func (f rbacFixture) catalog(t *testing.T) *Catalog {
	t.Helper()
	c := New(provList{}, hostList{}, polList{f.pol}, modList{}, keyList{}, rlList{}, rkList{}, rcList{}, bndList{})
	c.UseTenancy(teamList{f.team}, projList{f.live, f.disabled}, saList{}, grpList{},
		roleList{f.role},
		rbList{f.global, f.teamWide, f.inProject, f.noRole, f.onDead})
	must(t, c.Reload(context.Background()))
	return c
}

// namesOf lists rows by the name fn reads, in order.
func namesOf[T any](rows []T, name func(T) string) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, name(r))
	}
	return out
}

func bindingNames(bs []*rolebinding.RoleBinding) []string {
	return namesOf(bs, func(b *rolebinding.RoleBinding) string { return b.Meta.Name })
}

func TestBuild_BindingMembership(t *testing.T) {
	f := newRBACFixture()
	s := f.catalog(t).Current()

	if _, ok := s.RoleBinding(f.noRole.Meta.ID); ok {
		t.Error("binding whose role is absent should be dropped")
	}
	if _, ok := s.RoleBinding(f.onDead.Meta.ID); ok {
		t.Error("binding scoped to a disabled project should be dropped")
	}
	if _, ok := s.RoleByName("viewer"); !ok {
		t.Error("role should be indexed by name")
	}
}

func TestSnapshot_RoleBindingsForSubject(t *testing.T) {
	f := newRBACFixture()
	s := f.catalog(t).Current()

	got := bindingNames(s.RoleBindingsForSubject("group:platform-eng"))
	want := []string{"alpha-team", "mid-project", "zeta-global"}
	if !slices.Equal(got, want) {
		t.Errorf("RoleBindingsForSubject = %v, want %v (sorted by name, across scopes)", got, want)
	}
	if got := s.RoleBindingsForSubject("group:nobody"); len(got) != 0 {
		t.Errorf("unknown subject = %v, want none", bindingNames(got))
	}
}

func TestReconcile_RoleDeleteEvictsBindings(t *testing.T) {
	f := newRBACFixture()
	c := f.catalog(t)

	must(t, c.ApplyRoleDelete(f.role.Meta.ID))
	s := c.Current()
	if _, ok := s.Role(f.role.Meta.ID); ok {
		t.Error("role should be gone")
	}
	for _, b := range []*rolebinding.RoleBinding{f.global, f.teamWide, f.inProject} {
		if _, ok := s.RoleBinding(b.Meta.ID); ok {
			t.Errorf("binding %q should be evicted with its role", b.Meta.Name)
		}
	}
	if got := s.RoleBindingsForSubject("group:platform-eng"); len(got) != 0 {
		t.Errorf("subject index still holds %v", bindingNames(got))
	}
}

func TestReconcile_ProjectDeleteEvictsBindings(t *testing.T) {
	f := newRBACFixture()
	c := f.catalog(t)

	must(t, c.ApplyProjectDelete(f.live.Meta.ID))
	s := c.Current()
	if _, ok := s.RoleBinding(f.inProject.Meta.ID); ok {
		t.Error("project-scoped role binding should be evicted with its project")
	}
	if _, ok := s.RoleBinding(f.teamWide.Meta.ID); !ok {
		t.Error("team-scoped binding should survive a project delete")
	}
}

// A binding arrives still enabled but with no subjects once PG cascades its last one away. Validate rejects that shape, so the upsert is a delete: the stale grant leaves the snapshot and its index, and the other bindings stay.
func TestApplyBindingUpsert_EmptySubjectsRemovesIt(t *testing.T) {
	f := newRBACFixture()
	c := f.catalog(t)
	role := *f.teamWide
	role.Spec.Subjects = nil
	must(t, c.ApplyRoleBindingUpsert(&role))

	s := c.Current()
	if _, ok := s.RoleBinding(f.teamWide.Meta.ID); ok {
		t.Error("role binding with no subjects kept in the snapshot")
	}
	if got, want := bindingNames(s.RoleBindingsForSubject("group:platform-eng")), []string{"mid-project", "zeta-global"}; !slices.Equal(got, want) {
		t.Errorf("subject index = %v, want %v", got, want)
	}
}

func TestReconcile_PolicyDeleteKeepsRoleBindings(t *testing.T) {
	f := newRBACFixture()
	c := f.catalog(t)

	must(t, c.ApplyPolicyDelete(f.pol.Meta.ID))
	if _, ok := c.Current().RoleBinding(f.inProject.Meta.ID); !ok {
		t.Error("role bindings should survive a policy delete")
	}
}
