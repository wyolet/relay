package apply

import (
	"context"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/actor"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

// A document declaring a user's service account is applied by that user, the admin token or a loader with no caller; anyone else, whatever rights they hold, is refused as CRUD's create refuses them. A stored one is left to the owner check.
func TestApplyDeclaresAUsersServiceAccountForThatUserOnly(t *testing.T) {
	stored := []*user.User{{ID: "u-alice", Username: "alice"}, {ID: "u-bob", Username: "bob"}}
	doc := docHeader + "kind: ServiceAccount\nmetadata: {name: bob-bot}\nspec: {user: bob}\n"
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"bob", actor.WithActor(context.Background(), &actor.Actor{UserID: "u-bob"}), ""},
		{"the admin token", actor.WithActor(context.Background(), &actor.Actor{AdminToken: true}), ""},
		{"a loader", context.Background(), ""},
		{"alice", actor.WithActor(context.Background(), &actor.Actor{UserID: "u-alice"}), "spec.user: owner.id must be empty or match the calling user"},
	} {
		b := usersBuilder(stored, &builder{admin: true})
		err := b.run(tc.ctx, userDocs(t, doc))
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s declares bob's service account: %v, want %q", tc.name, err, tc.want)
		}
	}
	b := usersBuilder(stored, &builder{admin: true})
	b.rows.ServiceAccounts = []*serviceaccount.ServiceAccount{{Meta: meta.Metadata{ID: meta.NewID(), Name: "bob-bot", Owner: meta.Owner{Kind: meta.OwnerUser, ID: "u-bob"}}, Spec: serviceaccount.Spec{UserID: "u-bob"}}}
	b.idx = newIndex(b.rows)
	if err := b.run(actor.WithActor(context.Background(), &actor.Actor{UserID: "u-alice"}), userDocs(t, doc)); err != nil {
		t.Errorf("alice applies bob's stored service account unchanged: %v", err)
	}
}

// An Account document cannot make an account a user owns and their service account holds: without a host it is a caller account, which relay alone makes, and with one but no sourceAccount it is no share, which no holder fits.
func TestApplyAccountDocumentMakesNoUserServiceAccountAccount(t *testing.T) {
	for name, tc := range map[string]struct{ spec, want string }{
		"no host":   {"{serviceAccount: alice-bot}", "spec.host is required"},
		"no source": {"{host: acme-api, serviceAccount: alice-bot}", "has no holder, except a service account's share"},
	} {
		rows := tenancyRows(false)
		alice := &user.User{ID: meta.NewID(), Username: "alice"}
		bot := &serviceaccount.ServiceAccount{Meta: meta.Metadata{ID: meta.NewID(), Name: "alice-bot", Owner: meta.Owner{Kind: meta.OwnerUser, ID: alice.ID}}}
		bot.StampOwner()
		rows.Users, rows.ServiceAccounts = []*user.User{alice}, append(rows.ServiceAccounts, bot)
		rows.Hosts = []*host.Host{{Meta: meta.Metadata{ID: meta.NewID(), Name: "acme-api", Owner: meta.Owner{Kind: meta.OwnerSystem}}}}
		b := &builder{opts: Options{Stores: &Stores{}}, rows: rows, idx: newIndex(rows), admin: true}
		doc := docHeader + "kind: Account\nmetadata: {name: alice-bot-acct, owner: {kind: user, name: alice}}\nspec: " + tc.spec + "\n"
		if err := b.run(context.Background(), userDocs(t, doc)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want a refusal containing %q", name, err, tc.want)
		}
	}
}

// A document creates provider accounts only, and edits a caller account without moving it.
func TestApplyAccountDocumentsLeaveCallerAccountsToRelay(t *testing.T) {
	rows := tenancyRows(false)
	team := account.ForTeam(rows.Teams[0].Meta.ID, rows.Teams[0].Meta.Name, "")
	team.Meta.ID = meta.NewID()
	rows.Accounts = []*account.Account{team}
	plan := func(doc string) (*builder, error) {
		b := &builder{opts: Options{Stores: &Stores{}}, rows: rows, idx: newIndex(rows), admin: true}
		return b, b.run(context.Background(), userDocs(t, docHeader+doc))
	}

	if _, err := plan("kind: Account\nmetadata: {name: team-new, owner: {kind: team, name: platform}}\nspec: {}\n"); err == nil || !strings.Contains(err.Error(), "spec.host is required") {
		t.Fatalf("a document creating a caller account = %v, want a refusal", err)
	}
	b, err := plan("kind: Account\nmetadata: {name: " + team.Meta.Name + ", displayName: Platform, owner: {kind: system}}\nspec: {payloadLogging: on}\n")
	if err != nil {
		t.Fatalf("a document editing the team account: %v", err)
	}
	got, _ := b.declared[team.Meta.ID].(*account.Account)
	if got == nil || got.Meta.Owner != team.Meta.Owner || got.Spec.PayloadLogging != account.PayloadLoggingOn || got.Meta.DisplayName != "Platform" {
		t.Fatalf("edited team account = %+v, want its owner kept and the edit applied", got)
	}
}

// A document names a caller account's policy by name; one the account's scope may not use is refused, the seed included.
func TestApplyAccountDocumentSetsTheAccountsPolicy(t *testing.T) {
	rows := tenancyRows(false)
	team := account.ForTeam(rows.Teams[0].Meta.ID, rows.Teams[0].Meta.Name, "")
	team.Meta.ID = meta.NewID()
	rows.Accounts = []*account.Account{team}
	own := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "platform-default", Owner: team.Meta.Owner}}
	project := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "search-only", Owner: rows.Projects[0].Meta.Owner}}
	project.Meta.Owner = meta.Owner{Kind: meta.OwnerProject, ID: rows.Projects[0].Meta.ID}
	rows.Policies = []*policy.Policy{own, project}
	plan := func(name string) (*builder, error) {
		b := &builder{opts: Options{Stores: &Stores{}}, rows: rows, idx: newIndex(rows), admin: true}
		doc := "kind: Account\nmetadata: {name: " + team.Meta.Name + "}\nspec: {policy: " + name + "}\n"
		return b, b.run(context.Background(), userDocs(t, docHeader+doc))
	}
	b, err := plan(own.Meta.Name)
	if err != nil {
		t.Fatalf("the team's own policy: %v", err)
	}
	if got, _ := b.declared[team.Meta.ID].(*account.Account); got == nil || got.Spec.PolicyID != own.Meta.ID {
		t.Fatalf("team account = %+v, want it to name %s", got, own.Meta.ID)
	}
	if _, err := plan(project.Meta.Name); err == nil || !strings.Contains(err.Error(), "cannot use") {
		t.Fatalf("a project's policy on the team account = %v, want a refusal", err)
	}
}

// An Account document names the caller account a team declared in the same bundle will get: it plans as that account, keeping relay's owner, and names the team's policy; the same name with no team declared is a create, which is refused.
func TestApplyAccountDocumentNamesACallerAccountOfTheBundle(t *testing.T) {
	bundle := "kind: Team\nmetadata: {name: research}\nspec: {}\n---\n" + docHeader +
		"kind: Policy\nmetadata: {name: research-default, owner: {kind: team, name: research}}\nspec: {}\n---\n" + docHeader +
		"kind: Account\nmetadata: {name: team-research}\nspec: {policy: research-default}\n"
	rows := tenancyRows(false)
	b := &builder{opts: Options{Stores: &Stores{}}, rows: rows, idx: newIndex(rows), admin: true}
	if err := b.run(context.Background(), userDocs(t, docHeader+bundle)); err != nil {
		t.Fatalf("plan: %v", err)
	}
	id := b.idx.Accounts["team-research"]
	got, _ := b.declared[id].(*account.Account)
	if got == nil || b.callerAccounts[id] == nil || got.Meta.Owner != (meta.Owner{Kind: meta.OwnerTeam, ID: b.idx.Teams["research"]}) || got.Spec.PolicyID != b.idx.Policies["research-default"] {
		t.Fatalf("account = %+v, want the planned team account naming research-default", got)
	}
	for _, e := range b.entries {
		if e.Kind == "Account" && e.Name == "team-research" && e.prev.present {
			t.Fatal("the planned account's entry is conditional on a stored row; Execute would skip it as changed")
		}
	}
	b = &builder{opts: Options{Stores: &Stores{}}, rows: rows, idx: newIndex(rows), admin: true}
	if err := b.run(context.Background(), userDocs(t, docHeader+"kind: Account\nmetadata: {name: team-research}\nspec: {}\n")); err == nil || !strings.Contains(err.Error(), "spec.host is required") {
		t.Fatalf("the account alone = %v, want the create refused", err)
	}
}

// A policy an account still names is not pruned, as its delete is refused; pruned with the account, it goes.
func TestPruneRefusesAPolicyAnAccountNames(t *testing.T) {
	h := &host.Host{Meta: meta.Metadata{ID: meta.NewID(), Name: "acme-api", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	pol := &policy.Policy{Meta: meta.Metadata{ID: meta.NewID(), Name: "tier", Owner: meta.Global, Labels: pruneLabels}}
	acct := &account.Account{Meta: meta.Metadata{ID: meta.NewID(), Name: "acme-org", Owner: meta.Global}, Spec: account.Spec{HostID: h.Meta.ID, PolicyID: pol.Meta.ID}}
	rows := &Rows{Hosts: []*host.Host{h}, Policies: []*policy.Policy{pol}, Accounts: []*account.Account{acct}}
	if err := pruneAll(rows).run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "still names it") {
		t.Fatalf("pruning a policy an account names = %v, want a refusal", err)
	}
	acct.Meta.Labels = pruneLabels
	if err := pruneAll(rows).run(context.Background(), nil); err != nil {
		t.Fatalf("pruning the policy with the account: %v", err)
	}
}
