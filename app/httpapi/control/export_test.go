package control

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/apply"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/app/overlay"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/meta"
)

type exportScope struct{ authz.AlwaysAllowAuthenticated }

func (exportScope) Visible(_ context.Context, kind, id string, _ meta.Owner) bool {
	return kind != "key" || id != "hidden"
}

func TestExportSelection(t *testing.T) {
	teamID, projectID := meta.NewID(), meta.NewID()
	parent := meta.Owner{Kind: meta.OwnerTeam, ID: teamID}
	owner := meta.Owner{Kind: meta.OwnerProject, ID: projectID}
	rows := &apply.Rows{
		Teams:    []*team.Team{{Meta: meta.Metadata{ID: teamID, Name: "platform", Owner: meta.Global}}},
		Projects: []*project.Project{{Meta: meta.Metadata{ID: projectID, Name: "ml", Owner: parent}, Spec: project.Spec{TeamID: teamID}}},
		Roles:    []*role.Role{{Meta: meta.Metadata{Name: role.BuiltinTeamAdmin, Owner: meta.Global}}},
		Accounts: []*account.Account{
			{Meta: meta.Metadata{ID: "default", Name: "implicit", Owner: owner}},
			{Meta: meta.Metadata{ID: "provider", Name: "paid", Owner: owner}, Spec: account.Spec{HostID: "host"}},
		},
		HostKeys: []*hostkey.HostKey{{Meta: meta.Metadata{Name: "upstream", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Resolved: "do-not-export"}},
		Keys: []*key.Key{
			{Meta: meta.Metadata{ID: "z", Name: "zulu", Owner: owner}, Spec: key.Spec{AccountID: "default", PreviousKeyHash: "old-hash"}},
			{Meta: meta.Metadata{ID: "hidden", Name: "hidden", Owner: owner}},
			{Meta: meta.Metadata{ID: "a", Name: "alpha", Owner: owner}},
		},
		Models:   []*model.Model{{Meta: meta.Metadata{ID: "m", Name: "original"}}},
		Overlays: []*overlay.Overlay{{Kind: overlay.KindModel, ResourceID: "m", Patch: []byte("{}")}},
	}
	for _, tc := range []struct {
		name  string
		query exportInput
		want  []string
	}{
		{"all", exportInput{}, []string{"platform", "ml", "paid", "alpha", "zulu", "original"}},
		{"team", exportInput{Scope: "team:" + teamID}, []string{"platform", "ml", "paid", "alpha", "zulu"}},
		{"project", exportInput{Scope: "project:" + projectID}, []string{"ml", "paid", "alpha", "zulu"}},
		{"kinds", exportInput{Kinds: "keys, , teams,keys"}, []string{"platform", "alpha", "zulu"}},
		{"system", exportInput{IncludeSystem: true}, []string{"platform", "ml", "paid", "upstream", "alpha", "zulu", "original"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := exportRows(Deps{Authz: exportScope{}}, rows, &tc.query)
			if err != nil {
				t.Fatal(err)
			}
			docs, err := e.documents(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, doc := range docs {
				names = append(names, doc.Meta().Name)
				if doc.Key != nil && doc.Key.Metadata.Owner.Name != "ml" {
					t.Fatalf("owner %q", doc.Key.Metadata.Owner.Name)
				}
				if doc.Key != nil && doc.Key.Metadata.Name == "zulu" && doc.Key.Spec.Account != "implicit" {
					t.Fatalf("caller account name = %q", doc.Key.Spec.Account)
				}
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("exported %v, want %v", names, tc.want)
			}
			data, err := manifest.Render(docs, "")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "do-not-export") || strings.Contains(string(data), "old-hash") {
				t.Fatal("export exposed credential material")
			}
		})
	}
	for _, in := range []exportInput{{Kinds: "secrets"}, {Scope: "team:"}, {Scope: "user:one"}} {
		if _, err := exportRows(Deps{}, rows, &in); err == nil {
			t.Errorf("accepted invalid filter %+v", in)
		}
	}
}
