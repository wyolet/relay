package inference

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/catalog/catalogtest"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/plan/plantest"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/revocation"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/crypto"
	"github.com/wyolet/relay/pkg/kv"
	"github.com/wyolet/relay/pkg/meta"
)

// principalStack wires a catalog holding one team → project → service
// account plus the supplied keys and groups, and returns a handler that
// records the principal the middleware resolved.
type principalStack struct {
	cat     *catalog.Catalog
	plans   *plantest.Plans
	auth    *Auth
	revoked *revocation.List
	handler http.Handler
	seen    *Principal
}

type principalFixture struct {
	team    *team.Team
	project *project.Project
	sa      *serviceaccount.ServiceAccount
	group   *group.Group
	user    string

	// saPol, keyPol and boundPol are project policies a test can set on the
	// service account's, the key principal's or the project's account.
	saPol, keyPol, boundPol *policy.Policy
	accountPolicies         []accountPolicy
	versions                stubVersions

	// The accounts relay keeps for the team, the project, the service account, and the user's personal and member (in the project) places.
	teamAcct, projAcct, saAcct, personalAcct, memberAcct *account.Account
	extraAccounts                                        []*account.Account

	tokens *TokenVerifier
	signer ed25519.PrivateKey
}

// stubVersions is the catalog's token-version source in tests.
type stubVersions map[string]int

func (v stubVersions) TokenVersionsAndDisabled(context.Context) (map[string]int, map[string]struct{}, error) {
	return v, nil, nil
}

func testPolicy(name string, projectID string) *policy.Policy {
	return &policy.Policy{
		Meta: meta.Metadata{ID: meta.NewID(), Name: name, Owner: meta.Owner{Kind: meta.OwnerProject, ID: projectID}},
	}
}

func newPrincipalFixture() principalFixture {
	tm := &team.Team{Meta: meta.Metadata{ID: meta.NewID(), Name: "platform", Owner: meta.Owner{Kind: meta.OwnerSystem}}}
	proj := &project.Project{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "ml-search"},
		Spec: project.Spec{TeamID: tm.Meta.ID},
	}
	proj.StampOwner()
	sa := &serviceaccount.ServiceAccount{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "indexer"},
		Spec: serviceaccount.Spec{ProjectID: proj.Meta.ID},
	}
	sa.StampOwner()
	user := meta.NewID()
	g := &group.Group{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "data-science", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: group.Spec{MemberIDs: []string{user}},
	}
	saPol := testPolicy("sa-pol", proj.Meta.ID)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(err)
	}
	verifier := &TokenVerifier{}
	verifier.SetKey(pub)
	withID := func(a *account.Account) *account.Account { a.Meta.ID = meta.NewID(); return a }
	return principalFixture{
		team: tm, project: proj, sa: sa, group: g, user: user,
		saPol:        saPol,
		keyPol:       testPolicy("key-pol", proj.Meta.ID),
		boundPol:     testPolicy("bound-pol", proj.Meta.ID),
		versions:     stubVersions{user: 1},
		tokens:       verifier,
		signer:       priv,
		teamAcct:     withID(account.ForTeam(tm.Meta.ID, tm.Meta.Name, "")),
		projAcct:     withID(account.ForProject(proj.Meta.ID, proj.Meta.Name, "")),
		saAcct:       withID(account.ForServiceAccount(sa.Meta.ID, sa.Meta.Name, "", meta.Owner{Kind: meta.OwnerProject, ID: proj.Meta.ID})),
		personalAcct: withID(account.Personal(user, "u-"+user)),
		memberAcct:   withID(account.Member(user, "u-"+user, meta.Owner{Kind: meta.OwnerProject, ID: proj.Meta.ID}, proj.Meta.Name, "")),
	}
}

func (f principalFixture) accounts() []*account.Account {
	return append([]*account.Account{f.teamAcct, f.projAcct, f.saAcct, f.personalAcct, f.memberAcct}, f.extraAccounts...)
}

// mint signs a token for this fixture's user + project with the claims a
// mint would produce, letting a test mutate them first.
func (f principalFixture) mint(t testing.TB, mutate func(*crypto.TokenClaims)) string {
	t.Helper()
	return mintToken(t, f.signer, "", f.user, f.project.Meta.ID, mutate)
}

func (f principalFixture) stack(t testing.TB, keys ...*key.Key) *principalStack {
	t.Helper()
	for _, ap := range f.accountPolicies {
		for _, a := range ap.accounts {
			a.Spec.PolicyID = ap.policyID
		}
	}
	c := catalogtest.Catalog{
		Policies:        []*policy.Policy{f.saPol, f.keyPol, f.boundPol},
		Keys:            keys,
		Teams:           []*team.Team{f.team},
		Projects:        []*project.Project{f.project},
		ServiceAccounts: []*serviceaccount.ServiceAccount{f.sa},
		Groups:          []*group.Group{f.group},
	}.New()
	c.UseTokenVersions(f.versions)
	if err := c.Reload(context.Background()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	w := plantest.World{
		Policies:        []*policy.Policy{f.saPol, f.keyPol, f.boundPol},
		Accounts:        f.accounts(),
		Teams:           []*team.Team{f.team},
		Projects:        []*project.Project{f.project},
		ServiceAccounts: []*serviceaccount.ServiceAccount{f.sa},
		Keys:            keys,
	}
	for id, ver := range f.versions {
		w.Users = append(w.Users, &user.User{ID: id, Username: "u-" + id, TokenVersion: ver})
	}
	mem := kv.NewMem()
	t.Cleanup(func() { _ = mem.Close() })
	st := &principalStack{cat: c, plans: w.Load(t), revoked: revocation.New(mem)}
	st.auth = &Auth{Catalog: c, Plans: st.plans.Holder, Revoked: st.revoked.Set(), Tokens: f.tokens}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.seen = PrincipalFrom(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	st.handler = ClassifyMiddleware()(PrincipalMiddleware(st.auth)(inner))
	return st
}

func (st *principalStack) do(plaintext string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer "+plaintext)
	w := httptest.NewRecorder()
	st.handler.ServeHTTP(w, r)
	return w
}

func sha(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// unauthenticated is the envelope of a 401 for a bad or missing credential.
func unauthenticated(msg string) httpapi.APIErrorBody {
	return httpapi.APIErrorBody{Type: "invalid_request_error", Code: "unauthenticated", Message: msg}
}

func wantUnauthenticated(t *testing.T, w *httptest.ResponseRecorder, msg string) {
	t.Helper()
	if diff := cmp.Diff(unauthenticated(msg), envelopeOf(t, w)); diff != "" || w.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401; envelope (-want +got):\n%s", w.Code, diff)
	}
}

func saKey(f principalFixture, plaintext string) *key.Key {
	return &key.Key{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "indexer-prod", Owner: meta.Owner{Kind: meta.OwnerProject, ID: f.project.Meta.ID}},
		Spec: key.Spec{
			Principal: key.Principal{Kind: key.PrincipalServiceAccount, ID: f.sa.Meta.ID},
			KeyHash:   sha(plaintext),
		},
	}
}

// A disabled or revoked key has no plan and an expired one is not looked up, so each is rejected as unknown: the answer does not tell a guesser which keys exist.
func TestPrincipalMiddleware_Rejections(t *testing.T) {
	f := newPrincipalFixture()
	past := time.Now().Add(-time.Hour)
	fls := false
	for name, tc := range map[string]struct {
		mutate func(*key.Key)
		bearer string
	}{
		"disabled":    {func(k *key.Key) { k.Spec.Enabled = &fls }, "sk-wr-live"},
		"revoked":     {func(k *key.Key) { k.Spec.RevokedAt = &past }, "sk-wr-live"},
		"expired":     {func(k *key.Key) { k.Spec.ExpiresAt = &past }, "sk-wr-live"},
		"unknown key": {func(*key.Key) {}, "sk-wr-other"},
	} {
		t.Run(name, func(t *testing.T) {
			k := saKey(f, "sk-wr-live")
			tc.mutate(k)
			st := f.stack(t, k)
			wantUnauthenticated(t, st.do(tc.bearer), "invalid api key")
			if st.seen != nil {
				t.Error("the request reached the handler")
			}
		})
	}
}

// A service account's key acts as the account: disabling the account refuses the key, whether the disable is in the plans' first load or arrives as a write.
func TestPrincipalMiddleware_DisabledServiceAccountKey(t *testing.T) {
	fls := false
	wantRefused := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		wantUnauthenticated(t, w, "api key disabled")
	}

	t.Run("first load", func(t *testing.T) {
		f := newPrincipalFixture()
		disabled := *f.sa
		disabled.Spec.Enabled = &fls
		f.sa = &disabled
		wantRefused(t, f.stack(t, saKey(f, "sk-wr-live")).do("sk-wr-live"))
	})

	t.Run("write", func(t *testing.T) {
		f := newPrincipalFixture()
		st := f.stack(t, saKey(f, "sk-wr-live"))
		if w := st.do("sk-wr-live"); w.Code != http.StatusOK {
			t.Fatalf("status before disable = %d: %s", w.Code, w.Body)
		}
		disabled := *f.sa
		disabled.Spec.Enabled = &fls
		plantest.Apply(t, st.plans, &disabled)
		wantRefused(t, st.do("sk-wr-live"))
	})
}

func TestPrincipalMiddleware_RotationGrace(t *testing.T) {
	f := newPrincipalFixture()

	t.Run("old plaintext accepted inside the window", func(t *testing.T) {
		k := saKey(f, "sk-wr-new")
		until := time.Now().Add(time.Hour)
		k.Spec.PreviousKeyHash = sha("sk-wr-old")
		k.Spec.GraceUntil = &until
		st := f.stack(t, k)
		if w := st.do("sk-wr-old"); w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
		}
		if w := st.do("sk-wr-new"); w.Code != http.StatusOK {
			t.Fatalf("new plaintext status = %d, want 200", w.Code)
		}
	})

	t.Run("old plaintext rejected once the window closes", func(t *testing.T) {
		k := saKey(f, "sk-wr-new")
		// The snapshot indexes the previous hash because the window is open
		// at build time; it closes before the request, with no reconcile in
		// between, so the middleware is what has to reject it.
		until := time.Now().Add(30 * time.Millisecond)
		k.Spec.PreviousKeyHash = sha("sk-wr-old")
		k.Spec.GraceUntil = &until
		st := f.stack(t, k)
		time.Sleep(60 * time.Millisecond)

		wantUnauthenticated(t, st.do("sk-wr-old"), "invalid api key")
		if w := st.do("sk-wr-new"); w.Code != http.StatusOK {
			t.Errorf("new plaintext status = %d, want 200 after the window closed", w.Code)
		}
	})
}

func TestPrincipalFrom_ServiceAccountKey(t *testing.T) {
	f := newPrincipalFixture()
	st := f.stack(t, saKey(f, "sk-wr-live"))
	if w := st.do("sk-wr-live"); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}
	p := st.seen
	if p == nil {
		t.Fatal("no principal on ctx")
	}
	if p.ServiceAccountID != f.sa.Meta.ID || p.UserID != "" {
		t.Errorf("principal ids = (%q, %q), want service account only", p.ServiceAccountID, p.UserID)
	}
	if p.ProjectID != f.project.Meta.ID || p.TeamID != f.team.Meta.ID {
		t.Errorf("tenancy = (%q, %q), want (%q, %q)", p.ProjectID, p.TeamID, f.project.Meta.ID, f.team.Meta.ID)
	}
	if p.CredentialKind != "key" || p.CredentialID == "" || p.KeyHash != sha("sk-wr-live") {
		t.Errorf("credential = %+v", p)
	}
	if p.Key == nil || p.Key.Meta.ID != p.CredentialID {
		t.Errorf("key = %+v, want the credential row", p.Key)
	}
}

func TestPrincipalFrom_UserKey(t *testing.T) {
	f := newPrincipalFixture()
	k := &key.Key{
		Meta: meta.Metadata{ID: meta.NewID(), Name: "alice-personal", Owner: meta.Owner{Kind: meta.OwnerUser, ID: f.user}},
		Spec: key.Spec{
			Principal: key.Principal{Kind: key.PrincipalUser, ID: f.user},
			KeyHash:   sha("sk-wr-personal"),
		},
	}
	st := f.stack(t, k)
	if w := st.do("sk-wr-personal"); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}
	p := st.seen
	if p == nil {
		t.Fatal("no principal on ctx")
	}
	if p.UserID != f.user || p.ServiceAccountID != "" {
		t.Errorf("principal ids = (%q, %q), want user only", p.UserID, p.ServiceAccountID)
	}
	if p.ProjectID != "" || p.TeamID != "" {
		t.Errorf("personal key should carry no tenancy, got (%q, %q)", p.ProjectID, p.TeamID)
	}
	if p.CredentialKind != "key" || p.KeyHash != sha("sk-wr-personal") {
		t.Errorf("credential = %+v", p)
	}
}
