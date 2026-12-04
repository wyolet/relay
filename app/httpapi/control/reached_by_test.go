package control

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/actor"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/plan/plantest"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

func reachedByHarness(t *testing.T, w *plantest.World, az authz.Authorizer) http.Handler {
	t.Helper()
	r, api := testAPI(t, map[string]*actor.Actor{"u": {UserID: meta.NewID(), Username: "u"}})
	registerReachedBy(api, Deps{Authz: az, PlanView: w.Load(t).Engine.View}, nil)
	return r
}

func wantReachedBy(t *testing.T, h http.Handler, path string, want ReachedBy) string {
	t.Helper()
	rec := scopeReq(t, h, "u", http.MethodGet, path, "")
	var got ReachedBy
	wantJSON(t, rec, http.StatusOK, &got)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GET %s (-want +got):\n%s", path, diff)
	}
	return rec.Body.String()
}

func rowHop(kind plan.HopKind, m meta.Metadata) ReachedByHop {
	return ReachedByHop{Kind: kind, ID: m.ID, Name: m.Name}
}

func teamHop(t *team.Team) ReachedByHop {
	return ReachedByHop{Kind: plan.HopOwner, Scope: "team", ID: t.Meta.ID, Name: t.Meta.Name}
}

func projectHop(p *project.Project) ReachedByHop {
	return ReachedByHop{Kind: plan.HopOwner, Scope: "project", ID: p.Meta.ID, Name: p.Meta.Name}
}

var everyCredential = ReachedByHop{Kind: plan.HopEveryCredential}

func providerLane(a *account.Account, path ...ReachedByHop) ReachedByLane {
	return ReachedByLane{Account: limitsAccount(a), Path: append([]ReachedByHop{}, path...), Enabled: true}
}

func saLane(w *plantest.World, sa *serviceaccount.ServiceAccount, path ...ReachedByHop) ReachedByLane {
	return ReachedByLane{
		Account: limitsAccount(w.ServiceAccountAccount(sa)),
		Holder:  &ReachedByHolder{Kind: "service-account", ID: sa.Meta.ID, Name: label(sa.Meta), Label: sa.Meta.Labels[agentTypeLabel]},
		Path:    append([]ReachedByHop{}, path...), Enabled: true,
	}
}

func scopeOwner(kind meta.OwnerKind, id string) meta.Owner { return meta.Owner{Kind: kind, ID: id} }

// A service account whose access is every credential its scope owns uses a host key no pool or policy names.
func TestReachedBy_EveryCredential(t *testing.T) {
	w := &plantest.World{}
	h := w.Host("host-a", "http://a.example")
	p := w.Project(w.Team())
	sa := w.ServiceAccount(p)
	sa.Meta.Labels = map[string]string{agentTypeLabel: "agent"}
	k := w.Credential(h, nil, scopeOwner(meta.OwnerProject, p.Meta.ID), "sk-p")
	hd := reachedByHarness(t, w, authz.AlwaysAllowAuthenticated{})

	for _, ref := range []string{k.Meta.ID, k.Meta.Name} {
		wantReachedBy(t, hd, "/host-keys/"+ref+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
			saLane(w, sa, everyCredential, projectHop(p), rowHop(plan.HopCredential, k.Meta)),
		}})
	}
}

// A provider account a team owns is reached by ownership from the team's project's service account and the team's own, and is its own lane.
func TestReachedBy_OwnershipFromTeam(t *testing.T) {
	w := &plantest.World{}
	h := w.Host("host-a", "http://a.example")
	tm := w.Team()
	teamOwner := scopeOwner(meta.OwnerTeam, tm.Meta.ID)
	a := w.Account(h)
	a.Meta.Owner = teamOwner
	w.Credential(h, a, teamOwner, "sk-t")
	inProject, ofTeam := w.ServiceAccount(w.Project(tm)), w.TeamServiceAccount(tm)
	inProject.Meta.DisplayName, ofTeam.Meta.DisplayName = "a-bot", "b-bot"
	hd := reachedByHarness(t, w, authz.AlwaysAllowAuthenticated{})

	viaTeam := []ReachedByHop{everyCredential, teamHop(tm), rowHop(plan.HopAccount, a.Meta)}
	wantReachedBy(t, hd, "/accounts/"+a.Meta.Name+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		providerLane(a),
		saLane(w, inProject, viaTeam...),
		saLane(w, ofTeam, viaTeam...),
	}})
}

type chainFixture struct {
	w    *plantest.World
	tm   *team.Team
	p    *project.Project
	sa   *serviceaccount.ServiceAccount
	h    *host.Host
	real *account.Account
	k    *hostkey.HostKey
	pl   *pool.Pool
	pol  *policy.Policy
}

// newChain is a team-owned key in a system provider account, a system pool listing the account, and a project policy linking the pool, bound to the project's service account.
func newChain(t *testing.T) *chainFixture {
	t.Helper()
	f := &chainFixture{w: &plantest.World{}}
	w := f.w
	f.h = w.Host("host-a", "http://a.example")
	f.tm = w.Team()
	f.p = w.Project(f.tm)
	f.sa = w.ServiceAccount(f.p)
	f.real = w.Account(f.h)
	f.k = w.Credential(f.h, f.real, scopeOwner(meta.OwnerTeam, f.tm.Meta.ID), "sk-a")
	f.pl = w.Pool(f.h)
	f.pl.Spec.AccountIDs = []string{f.real.Meta.ID}
	f.pol = w.Policy("ci", policy.Spec{PoolIDs: []string{f.pl.Meta.ID}})
	f.pol.Meta.Owner = scopeOwner(meta.OwnerProject, f.p.Meta.ID)
	w.BindPolicy(f.pol, w.ServiceAccountAccount(f.sa))
	return f
}

// The path runs from the lane through its policy, the pool, the account the pool lists, to the key.
func TestReachedBy_MultiHopChain(t *testing.T) {
	f := newChain(t)
	hd := reachedByHarness(t, f.w, authz.AlwaysAllowAuthenticated{})
	wantReachedBy(t, hd, "/host-keys/"+f.k.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		providerLane(f.real, everyCredential, rowHop(plan.HopCredential, f.k.Meta)),
		saLane(f.w, f.sa, rowHop(plan.HopPolicy, f.pol.Meta), rowHop(plan.HopPool, f.pl.Meta), rowHop(plan.HopAccount, f.real.Meta), rowHop(plan.HopCredential, f.k.Meta)),
	}})
	wantReachedBy(t, hd, "/pools/"+f.pl.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(f.w, f.sa, rowHop(plan.HopPolicy, f.pol.Meta), rowHop(plan.HopPool, f.pl.Meta)),
	}})
	wantReachedBy(t, hd, "/policies/"+f.pol.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(f.w, f.sa, rowHop(plan.HopPolicy, f.pol.Meta)),
	}})
}

// A key reached through a shared account names the share, then the real account.
func TestReachedBy_Share(t *testing.T) {
	w := &plantest.World{}
	h := w.Host("openai", "http://openai.example")
	real := w.Account(h)
	k := w.Credential(h, real, plantest.System, "sk-real")
	p := w.Project(w.Team())
	sa := w.ServiceAccount(p)
	projOwner := scopeOwner(meta.OwnerProject, p.Meta.ID)
	share := account.Share(real, account.Receiver{Kind: account.ReceiverServiceAccount, ID: sa.Meta.ID}, projOwner, sa.Meta.Name)
	share.Meta.ID = meta.NewID()
	w.Accounts = append(w.Accounts, share)
	pl := w.Pool(h)
	pl.Meta.Owner, pl.Spec.AccountIDs = projOwner, []string{share.Meta.ID}
	pol := w.Policy("web-ci", policy.Spec{PoolIDs: []string{pl.Meta.ID}})
	pol.Meta.Owner = projOwner
	w.BindPolicy(pol, w.ServiceAccountAccount(sa))
	hd := reachedByHarness(t, w, authz.AlwaysAllowAuthenticated{})

	cred := rowHop(plan.HopCredential, k.Meta)
	wantReachedBy(t, hd, "/host-keys/"+k.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		providerLane(real, everyCredential, cred),
		providerLane(share, everyCredential, rowHop(plan.HopAccount, real.Meta), cred),
		saLane(w, sa, rowHop(plan.HopPolicy, pol.Meta), rowHop(plan.HopPool, pl.Meta), rowHop(plan.HopShare, share.Meta), rowHop(plan.HopAccount, real.Meta), cred),
	}})
}

// A lane whose account or holder the caller may not read is counted, not listed; a hop through a row they may not read keeps its kind alone.
func TestReachedBy_HiddenLanesAndHops(t *testing.T) {
	f := newChain(t)
	path := "/host-keys/" + f.k.Meta.ID + "/reached-by"

	body := wantReachedBy(t, reachedByHarness(t, f.w, reachAuthz{hidden: plantest.System}), path, ReachedBy{Hidden: 1, Lanes: []ReachedByLane{
		saLane(f.w, f.sa, rowHop(plan.HopPolicy, f.pol.Meta), ReachedByHop{Kind: plan.HopPool}, ReachedByHop{Kind: plan.HopAccount}, rowHop(plan.HopCredential, f.k.Meta)),
	}})
	for _, name := range []string{f.pl.Meta.Name, f.pl.Meta.ID, f.real.Meta.Name, f.real.Meta.ID} {
		if strings.Contains(body, name) {
			t.Errorf("answer names %s, a row the caller may not read: %s", name, body)
		}
	}

	f2 := newChain(t)
	body = wantReachedBy(t, reachedByHarness(t, f2.w, reachAuthz{hidden: scopeOwner(meta.OwnerProject, f2.p.Meta.ID)}), "/host-keys/"+f2.k.Meta.ID+"/reached-by", ReachedBy{Hidden: 1, Lanes: []ReachedByLane{
		providerLane(f2.real, everyCredential, rowHop(plan.HopCredential, f2.k.Meta)),
	}})
	for _, name := range []string{f2.sa.Meta.Name, f2.w.ServiceAccountAccount(f2.sa).Meta.Name, f2.pol.Meta.Name} {
		if strings.Contains(body, name) {
			t.Errorf("answer names %s, of a lane the caller may not read: %s", name, body)
		}
	}
}

// A lane refused by a disabled policy or a disabled holder is listed with enabled false and the refusal code.
func TestReachedBy_RefusedLanes(t *testing.T) {
	w := &plantest.World{}
	h := w.Host("host-a", "http://a.example")
	p := w.Project(w.Team())
	k := w.Credential(h, nil, scopeOwner(meta.OwnerProject, p.Meta.ID), "sk-p")
	offPolicy, offHolder := w.ServiceAccount(p), w.ServiceAccount(p)
	offPolicy.Meta.DisplayName, offHolder.Meta.DisplayName = "a-bot", "b-bot"
	off := false
	offHolder.Spec.Enabled = &off
	pol := w.Policy("off", policy.Spec{Enabled: &off})
	pol.Meta.Owner = scopeOwner(meta.OwnerProject, p.Meta.ID)
	w.BindPolicy(pol, w.ServiceAccountAccount(offPolicy))
	hd := reachedByHarness(t, w, authz.AlwaysAllowAuthenticated{})

	refused := func(l ReachedByLane, code string) ReachedByLane {
		l.Enabled, l.Refusal = false, code
		return l
	}
	viaProject := []ReachedByHop{everyCredential, projectHop(p), rowHop(plan.HopCredential, k.Meta)}
	wantReachedBy(t, hd, "/host-keys/"+k.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		refused(saLane(w, offPolicy, viaProject...), plan.CodePolicyDisabled),
		refused(saLane(w, offHolder, viaProject...), plan.CodeSubjectDisabled),
	}})
	wantReachedBy(t, hd, "/policies/"+pol.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		refused(saLane(w, offPolicy, rowHop(plan.HopPolicy, pol.Meta)), plan.CodePolicyDisabled),
	}})
}

// A budget or rate limit is used by every lane under a rung whose policy links it.
func TestReachedBy_BudgetAndRateLimit(t *testing.T) {
	w := &plantest.World{}
	tm := w.Team()
	p := w.Project(tm)
	inProject, ofTeam := w.ServiceAccount(p), w.TeamServiceAccount(tm)
	inProject.Meta.DisplayName, ofTeam.Meta.DisplayName = "a-bot", "b-bot"
	u := w.User()
	member := w.Member(u, scopeOwner(meta.OwnerTeam, tm.Meta.ID))
	b, rl := w.Budget("10"), w.RateLimit()
	teamPol := w.Policy("team", policy.Spec{Budgets: []policy.BudgetLink{{BudgetID: b.Meta.ID}}})
	teamPol.Meta.Owner = scopeOwner(meta.OwnerTeam, tm.Meta.ID)
	w.BindPolicy(teamPol, w.TeamAccount(tm))
	projPol := w.Policy("project", policy.Spec{RateLimits: []policy.RateLimitLink{{RateLimitID: rl.Meta.ID}}})
	projPol.Meta.Owner = scopeOwner(meta.OwnerProject, p.Meta.ID)
	w.BindPolicy(projPol, w.ProjectAccount(p))
	hd := reachedByHarness(t, w, authz.AlwaysAllowAuthenticated{})

	viaTeam := []ReachedByHop{teamHop(tm), rowHop(plan.HopPolicy, teamPol.Meta), rowHop(plan.HopBudget, b.Meta)}
	wantReachedBy(t, hd, "/budgets/"+b.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(w, inProject, viaTeam...),
		saLane(w, ofTeam, viaTeam...),
		{Account: limitsAccount(member), Holder: &ReachedByHolder{Kind: "user", ID: u.ID, Name: u.Username}, Path: viaTeam, Enabled: true},
	}})
	wantReachedBy(t, hd, "/rate-limits/"+rl.Meta.Name+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(w, inProject, projectHop(p), rowHop(plan.HopPolicy, projPol.Meta), rowHop(plan.HopRateLimit, rl.Meta)),
	}})
	wantReachedBy(t, hd, "/accounts/"+w.TeamAccount(tm).Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(w, inProject, teamHop(tm), rowHop(plan.HopAccount, w.TeamAccount(tm).Meta)),
		saLane(w, ofTeam, teamHop(tm), rowHop(plan.HopAccount, w.TeamAccount(tm).Meta)),
		{Account: limitsAccount(member), Holder: &ReachedByHolder{Kind: "user", ID: u.ID, Name: u.Username}, Path: []ReachedByHop{teamHop(tm), rowHop(plan.HopAccount, w.TeamAccount(tm).Meta)}, Enabled: true},
	}})
}

// A lane reaching a keyless host through its pool's anonymous slot is not listed for a key elsewhere, and is for the pool.
func TestReachedBy_KeylessHost(t *testing.T) {
	w := &plantest.World{}
	h, keyless := w.Host("host-a", "http://a.example"), w.Host("ollama", "http://ollama.example")
	keyless.Spec.NoAuth = true
	p := w.Project(w.Team())
	viaPool, byOwnership := w.ServiceAccount(p), w.ServiceAccount(p)
	viaPool.Meta.DisplayName, byOwnership.Meta.DisplayName = "a-bot", "b-bot"
	k := w.Credential(h, nil, scopeOwner(meta.OwnerProject, p.Meta.ID), "sk-p")
	pl := w.Pool(keyless)
	pl.Meta.Owner = scopeOwner(meta.OwnerProject, p.Meta.ID)
	pol := w.Policy("local", policy.Spec{PoolIDs: []string{pl.Meta.ID}})
	pol.Meta.Owner = pl.Meta.Owner
	w.BindPolicy(pol, w.ServiceAccountAccount(viaPool))
	hd := reachedByHarness(t, w, authz.AlwaysAllowAuthenticated{})

	wantReachedBy(t, hd, "/host-keys/"+k.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(w, byOwnership, everyCredential, projectHop(p), rowHop(plan.HopCredential, k.Meta)),
	}})
	wantReachedBy(t, hd, "/pools/"+pl.Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{
		saLane(w, viaPool, rowHop(plan.HopPolicy, pol.Meta), rowHop(plan.HopPool, pl.Meta)),
	}})
	wantReachedBy(t, hd, "/accounts/"+w.ServiceAccountAccount(viaPool).Meta.ID+"/reached-by", ReachedBy{Lanes: []ReachedByLane{saLane(w, viaPool)}})
}

func TestReachedBy_UnknownRefAndEmptyLists(t *testing.T) {
	f := newChain(t)
	hd := reachedByHarness(t, f.w, reachAuthz{hidden: scopeOwner(meta.OwnerTeam, f.tm.Meta.ID)})
	for _, plural := range []string{"host-keys", "accounts", "pools", "policies", "budgets", "rate-limits"} {
		wantAPIError(t, scopeReq(t, hd, "u", http.MethodGet, "/"+plural+"/nope/reached-by", ""), http.StatusNotFound, "", authz.Singular(plural)+` "nope" not found`)
	}
	wantAPIError(t, scopeReq(t, hd, "u", http.MethodGet, "/host-keys/"+f.k.Meta.ID+"/reached-by", ""), http.StatusNotFound, "", `host-key "`+f.k.Meta.ID+`" not found`)
	rl := f.w.RateLimit()
	hd = reachedByHarness(t, f.w, authz.AlwaysAllowAuthenticated{})
	if body := scopeReq(t, hd, "u", http.MethodGet, "/rate-limits/"+rl.Meta.ID+"/reached-by", "").Body.String(); !strings.Contains(body, `"lanes":[],"hidden":0`) {
		t.Errorf("a rate limit nothing links answers %s", body)
	}
}
