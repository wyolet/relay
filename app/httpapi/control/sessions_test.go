package control

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/actor"
	"github.com/wyolet/relay/app/authz"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/catalog/catalogtest"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
	usagefile "github.com/wyolet/relay/pkg/usage/file"
)

func sessionsHarness(t *testing.T, authzr authz.Authorizer, reader *fakeUsageReader) http.Handler {
	t.Helper()
	r, api := testAPI(t, scopeActors)
	registerSessions(api, Deps{Authz: authzr, UsageReader: reader}, nil)
	return r
}

func TestSessionGet(t *testing.T) {
	start := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	reader := &fakeUsageReader{events: []usagelog.Event{
		{RequestID: "r-1", Timestamp: start, Status: 200, Model: "model-b", LaneAccountID: "acct", SessionID: "parent/agent%2F1", SessionParentID: "parent",
			SessionTitle: new("Fix the login redirect"), SessionMetadata: map[string]string{"project": "p"},
			Tokens: map[string]int64{"input": 9120, "cache_read": 412800, "cache_creation": 38100, "output": 15230}, CostNanos: new(int64(512300000))},
		{RequestID: "r-2", Timestamp: start.Add(time.Minute), Status: 502, Model: "model-a", LaneAccountID: "acct", SessionID: "parent/agent%2F1",
			RunningCalls: []usagelog.RunningCall{{CallID: "c1", Status: "in_progress", RunningSeconds: new(600), SilentSeconds: new(0)}, {CallID: "c2", Status: "in_progress"}}},
		{RequestID: "r-3", Timestamp: start, Status: 200, LaneAccountID: "acct", SessionID: "plain"},
	}}
	const path = "/sessions/acct/parent%2Fagent%252F1"
	for _, tc := range []struct {
		name, who string
		authzr    authz.Authorizer
	}{
		{"an admin", "root", testRBAC()},
		{"the admin token", "token", testRBAC()},
		{"the single-user authorizer", "alice", authz.AlwaysAllowAuthenticated{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := scopeReq(t, sessionsHarness(t, tc.authzr, reader), tc.who, http.MethodGet, path, "")
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			delete(got, "$schema")
			want := map[string]any{
				"account_id": "acct", "id": "parent/agent%2F1", "parent_id": "parent",
				"title": "Fix the login redirect", "metadata": map[string]any{"project": "p"},
				"first_seen": "2026-12-26T09:00:00Z", "last_seen": "2026-12-26T09:01:00Z",
				"requests": 2.0, "error_count": 1.0,
				"tokens":          map[string]any{"input": 9120.0, "cache_read": 412800.0, "cache_creation": 38100.0, "output": 15230.0},
				"cache_hit_share": 412800.0 / 460020.0, "cost_nanos": 512300000.0, "unpriced": 1.0,
				"models": []any{"model-a", "model-b"},
				"running_calls": []any{
					map[string]any{"call_id": "c1", "status": "in_progress", "running_seconds": 600.0, "silent_seconds": 0.0},
					map[string]any{"call_id": "c2", "status": "in_progress"},
				},
				"turns": []any{
					map[string]any{"request_id": "r-1", "ts": "2026-12-26T09:00:00Z", "status": 200.0, "model": "model-b", "content": "unsupported"},
					map[string]any{"request_id": "r-2", "ts": "2026-12-26T09:01:00Z", "status": 502.0, "model": "model-a", "content": "unsupported"},
				},
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("session (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("fields without a value are absent", func(t *testing.T) {
		w := scopeReq(t, sessionsHarness(t, testRBAC(), reader), "root", http.MethodGet, "/sessions/acct/plain", "")
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		for _, field := range []string{"parent_id", "title", "metadata", "cache_hit_share"} {
			if v, ok := got[field]; ok {
				t.Errorf("%s = %v, want it absent", field, v)
			}
		}
		if diff := cmp.Diff([]any{}, got["running_calls"]); diff != "" {
			t.Errorf("running_calls (-want +got):\n%s", diff)
		}
	})

	t.Run("no such session", func(t *testing.T) {
		h := sessionsHarness(t, testRBAC(), reader)
		for _, path := range []string{"/sessions/acct/unknown", "/sessions/other/plain"} {
			if w := scopeReq(t, h, "root", http.MethodGet, path, ""); w.Code != http.StatusNotFound {
				t.Errorf("%s: status %d: %s", path, w.Code, w.Body)
			}
		}
	})
}

// A caller with no scope at all gets the answer of a session that does not exist, without the store being asked.
func TestSessions_NoScopeNeverReachesTheStore(t *testing.T) {
	reader := &fakeUsageReader{events: []usagelog.Event{{RequestID: "r-1", Timestamp: time.Now(), Status: 200, LaneAccountID: "acct", SessionID: "s"}}}
	h := sessionsHarness(t, testRBAC(), reader)
	wantAPIError(t, scopeReq(t, h, "nobody", http.MethodGet, "/sessions/acct/s", ""), http.StatusNotFound, "", "no session s in account acct")
	if ids, _ := listSessions(t, h, "nobody", ""); len(ids) != 0 {
		t.Errorf("sessions = %v, want none", ids)
	}
	if n := sessionStats(t, h, "nobody", "").Sessions; n != 0 {
		t.Errorf("figures across %d sessions, want none", n)
	}
	if reader.calls != 0 {
		t.Errorf("the store was read %d times", reader.calls)
	}
}

// listSessions reads one page: its sessions as account/id, and the cursor of the next.
func listSessions(t *testing.T, h http.Handler, who, query string) (ids []string, next string) {
	t.Helper()
	w := scopeReq(t, h, who, http.MethodGet, "/sessions?"+query, "")
	var out struct {
		Sessions   []usagelog.Session `json:"sessions"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK || out.Sessions == nil {
		t.Fatalf("%s: GET /sessions?%s = %d (%v): %s", who, query, w.Code, err, w.Body)
	}
	for _, s := range out.Sessions {
		ids = append(ids, s.AccountID+"/"+s.ID)
	}
	return ids, out.NextCursor
}

func sessionStats(t *testing.T, h http.Handler, who, query string) usagelog.SessionStats {
	t.Helper()
	w := scopeReq(t, h, who, http.MethodGet, "/sessions/stats?"+query, "")
	var out usagelog.SessionStats
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%s: GET /sessions/stats?%s = %d (%v): %s", who, query, w.Code, err, w.Body)
	}
	return out
}

// The sessions of a policy in a month: a row counts the matching requests alone.
func TestSessionList(t *testing.T) {
	request := func(id string, day time.Time, policy string, edit func(*usagelog.Event)) usagelog.Event {
		ev := usagelog.Event{RequestID: id, Timestamp: day, Status: 200, PolicyID: policy, Model: "model-a", LaneAccountID: "acct", SessionID: "s", Source: "pipeline"}
		if edit != nil {
			edit(&ev)
		}
		return ev
	}
	december := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	reader := &fakeUsageReader{events: []usagelog.Event{
		request("november", december.AddDate(0, -1, 0), "p", func(ev *usagelog.Event) {
			ev.SessionTitle, ev.SessionParentID = new("Fix the login redirect"), "parent"
		}),
		request("december", december, "p", func(ev *usagelog.Event) {
			ev.Tokens, ev.CostNanos = map[string]int64{"input": 25, "cache_read": 75, "output": 3}, new(int64(500))
		}),
		request("counting", december.Add(time.Minute), "p", func(ev *usagelog.Event) { ev.Source, ev.Tokens = "count", map[string]int64{"input": 1000} }),
		request("other policy", december.Add(time.Hour), "q", nil),
		request("other session", december, "q", func(ev *usagelog.Event) { ev.SessionID = "t" }),
	}}
	h := sessionsHarness(t, testRBAC(), reader)
	const query = "policy_id=p&from=2026-12-01T00:00:00Z&to=2026-12-31T23:59:59Z"

	w := scopeReq(t, h, "root", http.MethodGet, "/sessions?"+query, "")
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	delete(got, "$schema")
	want := map[string]any{"sessions": []any{map[string]any{
		"account_id": "acct", "id": "s", "parent_id": "parent", "title": "Fix the login redirect",
		"first_seen": "2026-12-10T09:00:00Z", "last_seen": "2026-12-10T09:01:00Z",
		"requests": 1.0, "error_count": 0.0, "tokens": map[string]any{"input": 25.0, "cache_read": 75.0, "output": 3.0},
		"cache_hit_share": 0.75, "cost_nanos": 500.0, "unpriced": 0.0, "models": []any{"model-a"},
	}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("sessions (-want +got):\n%s", diff)
	}
}

func TestSessionList_PagesReturnEachSessionOnce(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 0, 0, 123456789, time.UTC)
	reader := &fakeUsageReader{}
	for i := range 250 {
		reader.events = append(reader.events, usagelog.Event{RequestID: fmt.Sprint(i), Timestamp: at, Status: 200, LaneAccountID: fmt.Sprintf("acct-%d", i%3), SessionID: fmt.Sprintf("s/%d:é", i/3)})
	}
	h := sessionsHarness(t, testRBAC(), reader)
	seen := map[string]int{}
	query, sizes := "from=2026-12-01T00:00:00Z", []int{}
	for cursor := "start"; cursor != ""; {
		var ids []string
		ids, cursor = listSessions(t, h, "root", query)
		for _, id := range ids {
			seen[id]++
		}
		sizes = append(sizes, len(ids))
		query = "from=2026-12-01T00:00:00Z&cursor=" + cursor
	}
	if diff := cmp.Diff([]int{100, 100, 50}, sizes); diff != "" {
		t.Errorf("page sizes (-want +got):\n%s", diff)
	}
	if len(seen) != 250 {
		t.Errorf("%d sessions, want 250", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("%s returned %d times", id, n)
		}
	}
}

// What a session of a policy costs in a month, with more sessions than a page of the list holds and two in which no request ran.
func TestSessionStats(t *testing.T) {
	december := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	reader := &fakeUsageReader{}
	request := func(id, policy string, at time.Time, tokens map[string]int64, cost *int64) {
		reader.events = append(reader.events, usagelog.Event{RequestID: fmt.Sprint(len(reader.events)), Timestamp: at, Status: 200, PolicyID: policy,
			LaneAccountID: "acct", SessionID: id, Source: "pipeline", Tokens: tokens, CostNanos: cost})
	}
	for i := range 100 {
		request(fmt.Sprintf("small-%d", i), "p", december, map[string]int64{"input": 6, "cache_read": 2, "output": 2}, new(int64(10)))
	}
	request("large", "p", december, map[string]int64{"input": 25, "cache_read": 75, "output": 920}, new(int64(1030)))
	request("large", "p", december, nil, nil)
	request("large", "q", december, map[string]int64{"input": 1000}, new(int64(5000)))
	request("small-1", "p", december.AddDate(0, -1, 0), nil, new(int64(5000)))
	request("refused", "p", december, nil, nil)
	refused := &reader.events[len(reader.events)-1]
	refused.Status, refused.ErrorKind, refused.Refusal = 429, "rate_limited", "no_capacity"
	request("counted", "p", december, map[string]int64{"input": 1000}, nil)
	reader.events[len(reader.events)-1].Source = "count"
	h := sessionsHarness(t, testRBAC(), reader)

	w := scopeReq(t, h, "root", http.MethodGet, "/sessions/stats?policy_id=p&from=2026-12-01T00:00:00Z&to=2026-12-31T23:59:59Z", "")
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	delete(got, "$schema")
	want := map[string]any{
		"sessions": 101.0, "unpriced_sessions": 1.0,
		"cost_nanos":      map[string]any{"avg": 2030.0 / 101, "p50": 10.0, "p95": 10.0, "max": 1030.0},
		"tokens":          map[string]any{"avg": 20.0, "p50": 10.0, "p95": 10.0, "max": 1020.0},
		"requests":        map[string]any{"avg": 102.0 / 101, "p50": 1.0, "p95": 1.0, "max": 2.0},
		"cache_hit_share": map[string]any{"avg": 25.75 / 101, "p50": 0.25, "p95": 0.25, "max": 0.75},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("stats (-want +got):\n%s", diff)
	}
	if listed, _ := listSessions(t, h, "root", "limit=1000&policy_id=p&from=2026-12-01T00:00:00Z&to=2026-12-31T23:59:59Z"); len(listed) != 103 {
		t.Errorf("%d listed sessions, want 103", len(listed))
	}

	reader.calls = 0
	wantAPIError(t, scopeReq(t, h, "root", http.MethodGet, "/sessions/stats?since=soon", ""), http.StatusBadRequest, "", "invalid `since` value: soon")
	if reader.calls != 0 {
		t.Error("a filter that cannot be read reached the store")
	}
}

func TestSessionList_RefusesWhatItCannotRead(t *testing.T) {
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for query, want := range map[string]string{
		"since=soon":                 "invalid `since` value: soon",
		"cursor=!!":                  "invalid cursor",
		"cursor=" + encode("5:acct"): "invalid cursor",
		"cursor=" + encode(`{"at":5,"account_id":"acct"}`): "invalid cursor",
	} {
		reader := &fakeUsageReader{}
		wantAPIError(t, scopeReq(t, sessionsHarness(t, testRBAC(), reader), "root", http.MethodGet, "/sessions?"+query, ""), http.StatusBadRequest, "", want)
		if reader.calls != 0 {
			t.Errorf("%s: reached the store", query)
		}
	}
}

// Whoever reads a session's usage records reads the session, for every kind of account: the list has the sessions of the records /usage/events shows the same reader, and the read of any other is a 404.
func TestSessions_ReadersOfTheUsageRecords(t *testing.T) {
	builtins, err := role.Builtins()
	if err != nil {
		t.Fatal(err)
	}
	viewer := ""
	for _, r := range builtins {
		r.Meta.ID, r.Spec.Enabled = ids.New(), new(true)
		if r.Meta.Name == "viewer" {
			viewer = r.Meta.ID
		}
	}
	teamID, projectID := ids.New(), ids.New()
	ofTeam, ofProject := meta.Owner{Kind: meta.OwnerTeam, ID: teamID}, meta.Owner{Kind: meta.OwnerProject, ID: projectID}
	proj := &project.Project{Meta: meta.Metadata{ID: projectID, Name: "p1"}, Spec: project.Spec{TeamID: teamID, Enabled: new(true)}}
	proj.StampOwner()
	bot := func(name string, spec serviceaccount.Spec, owner meta.Owner) *serviceaccount.ServiceAccount {
		sa := &serviceaccount.ServiceAccount{Meta: meta.Metadata{ID: ids.New(), Name: name, Owner: owner}, Spec: spec}
		sa.StampOwner()
		return sa
	}
	projectBot := bot("project-bot", serviceaccount.Spec{ProjectID: projectID}, ofProject)
	teamBot := bot("team-bot", serviceaccount.Spec{}, ofTeam)
	userBot := bot("user-bot", serviceaccount.Spec{}, meta.Owner{Kind: meta.OwnerUser, ID: "u-user"})
	bind := func(scope meta.Owner, userID string) *rolebinding.RoleBinding {
		b := &rolebinding.RoleBinding{Meta: meta.Metadata{ID: ids.New(), Name: "viewer-" + userID}}
		b.Spec.RoleID, b.Spec.Scope, b.Spec.Enabled = viewer, scope, new(true)
		b.Spec.Subjects = []rolebinding.Subject{{Kind: rolebinding.SubjectUser, ID: userID}}
		b.StampOwner()
		return b
	}
	cat := catalogtest.Catalog{
		Teams:    []*team.Team{{Meta: meta.Metadata{ID: teamID, Name: "t1", Owner: meta.Global}, Spec: team.Spec{Enabled: new(true)}}},
		Projects: []*project.Project{proj}, ServiceAccounts: []*serviceaccount.ServiceAccount{projectBot, teamBot, userBot},
		Roles: builtins, RoleBindings: []*rolebinding.RoleBinding{bind(ofTeam, "u-team"), bind(ofProject, "u-project")},
	}.Load(t)
	actors := map[string]*actor.Actor{"admin": scopeActors["root"]}
	for _, who := range []string{"user", "project", "team", "stranger"} {
		actors[who] = &actor.Actor{UserID: "u-" + who, Subjects: appcatalog.UserSubjects("u-"+who, nil, nil)}
	}

	path := filepath.Join(t.TempDir(), "usage.jsonl")
	sink, err := usagefile.NewSink(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for account, ev := range map[string]usagelog.Event{
		"member":      {PrincipalID: "u-user", ProjectID: projectID, TeamID: teamID},
		"project-bot": {PrincipalID: projectBot.Meta.ID, ProjectID: projectID, TeamID: teamID},
		"team-bot":    {PrincipalID: teamBot.Meta.ID, TeamID: teamID},
		"user-bot":    {PrincipalID: userBot.Meta.ID},
		"personal":    {PrincipalID: "u-user"},
	} {
		ev.RequestID, ev.Timestamp, ev.Status, ev.LaneAccountID, ev.SessionID = account, now, 200, account, "chat"
		if err := sink.Write(ev); err != nil {
			t.Fatal(err)
		}
	}

	r, api := testAPI(t, actors)
	d := Deps{Authz: authz.RBAC{Snap: func() authz.Snapshot { return cat.Current() }}, Catalog: cat, UsageReader: usagefile.NewReader(path)}
	registerSessions(api, d, nil)
	registerUsage(api, d, nil)
	all := []string{"member", "personal", "project-bot", "team-bot", "user-bot"}
	for who, want := range map[string][]string{
		"user":     {"member", "personal", "user-bot"},
		"project":  {"member", "project-bot"},
		"team":     {"member", "project-bot", "team-bot"},
		"stranger": {},
		"admin":    all,
	} {
		t.Run(who, func(t *testing.T) {
			var records struct{ Events []usagelog.Event }
			w := scopeReq(t, r, who, http.MethodGet, "/usage/events", "")
			if err := json.Unmarshal(w.Body.Bytes(), &records); err != nil || w.Code != http.StatusOK {
				t.Fatalf("usage events: %d (%v): %s", w.Code, err, w.Body)
			}
			ofRecords := []string{}
			for _, ev := range records.Events {
				ofRecords = append(ofRecords, ev.LaneAccountID)
			}
			listed, _ := listSessions(t, r, who, "")
			accounts := []string{}
			for _, id := range listed {
				accounts = append(accounts, strings.TrimSuffix(id, "/chat"))
			}
			slices.Sort(ofRecords)
			slices.Sort(accounts)
			if !slices.Equal(ofRecords, want) || !slices.Equal(accounts, want) {
				t.Errorf("usage records of %v, sessions of %v, want %v for both", ofRecords, accounts, want)
			}
			if n := sessionStats(t, r, who, "").Sessions; n != int64(len(want)) {
				t.Errorf("figures across %d sessions, want %d", n, len(want))
			}
			for _, account := range all {
				code := http.StatusNotFound
				if slices.Contains(want, account) {
					code = http.StatusOK
				}
				if w := scopeReq(t, r, who, http.MethodGet, "/sessions/"+account+"/chat", ""); w.Code != code {
					t.Errorf("session of %s: %d, want %d: %s", account, w.Code, code, w.Body)
				}
			}
		})
	}
}
