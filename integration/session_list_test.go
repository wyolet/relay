//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
	usagefile "github.com/wyolet/relay/pkg/usage/file"
)

const sessionUpstreamAnswer = `{"id":"answer-1","object":"chat.completion","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`

func newSessionStack(t *testing.T, mode string) *stack {
	t.Helper()
	st := newStackAuthz(t, mode)
	st.recordUsage(t)
	st.seedHappyPath(answeringUpstream(t, sessionUpstreamAnswer), "sk-mock-upstream-key")
	return st
}

func answeringUpstream(t *testing.T, answer string) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(upstream.Close)
	return upstream.URL
}

// recordUsage stores the usage records of the stack's requests where its control API reads them.
func (s *stack) recordUsage(t *testing.T) {
	t.Helper()
	sink, err := usagefile.NewSink(s.usageLog)
	if err != nil {
		t.Fatalf("usage sink: %v", err)
	}
	emitter := usagelog.NewEmitter(usagelog.EmitterOptions{Logger: slog.New(slog.DiscardHandler)}, sink)
	t.Cleanup(emitter.Close)
	s.lifecycle.RegisterHook(usagelog.NewUsageHook(nil, ""))
	s.lifecycle.RegisterCollector(usagelog.NewSinkCollector(emitter))
}

// infer sends body to path of the inference listener and fails the test on any answer but a 200.
func (s *stack) infer(t *testing.T, path, body string, headers map[string]string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.inference.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if raw, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = %d: %s", path, resp.StatusCode, raw)
	}
}

func (s *stack) sendTitled(t *testing.T, bearer, session, title string) {
	t.Helper()
	s.infer(t, "/v1/generate", `{"model":"test-model","input":"hi","session_config":{"id":"`+session+`","title":"`+title+`"}}`, map[string]string{"Authorization": "Bearer " + bearer})
}

// newKey creates a key of the principal in accountID, its own account when empty, and returns the key's id and the bearer it answers to.
func (s *stack) newKey(t *testing.T, name, principalKind, principalID, accountID string) (id, bearer string) {
	t.Helper()
	spec := `"principal":{"kind":"` + principalKind + `","id":"` + principalID + `"}`
	if accountID != "" {
		spec += `,"accountId":"` + accountID + `"`
	}
	id, bearer = s.keyAnswer(t, http.StatusCreated, "/api/keys", `{"metadata":{"name":"`+name+`"},"spec":{`+spec+`}}`)
	return id, bearer
}

func (s *stack) keyAnswer(t *testing.T, want int, path, body string) (id, bearer string) {
	t.Helper()
	code, raw := s.adminDo(http.MethodPost, path, body)
	var out struct {
		Key       tenancyRow `json:"key"`
		Plaintext string     `json:"plaintext"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || code != want || out.Plaintext == "" {
		t.Fatalf("POST %s = %d (%v): %s", path, code, err, raw)
	}
	if err := s.reload(context.Background()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	return out.Key.Metadata.ID, out.Plaintext
}

type apiGet func(method, path, body string) (int, []byte)

func getJSON[T any](t *testing.T, get apiGet, path string) T {
	t.Helper()
	code, raw := get(http.MethodGet, path, "")
	var out T
	if err := json.Unmarshal(raw, &out); err != nil || code != http.StatusOK {
		t.Fatalf("GET %s = %d (%v): %s", path, code, err, raw)
	}
	return out
}

func usageRecords(t *testing.T, get apiGet, query string) []usagelog.Event {
	t.Helper()
	return getJSON[struct{ Events []usagelog.Event }](t, get, "/api/usage/events?"+query).Events
}

func sessionList(t *testing.T, get apiGet) []usagelog.Session {
	t.Helper()
	return getJSON[struct{ Sessions []usagelog.Session }](t, get, "/api/sessions").Sessions
}

// waitForRecords returns once n usage records are stored: they are written after the answer.
func (s *stack) waitForRecords(t *testing.T, n int) []usagelog.Event {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if records := usageRecords(t, s.adminDo, ""); len(records) == n {
			return records
		} else if time.Now().After(deadline) {
			t.Fatalf("%d usage records, want %d", len(records), n)
		}
	}
}

// Requests that name no session, in the canonical and in each vendor shape, leave records with a response id and no session.
func TestIntegration_NoSessionWithoutAnIDFromTheClient(t *testing.T) {
	t.Parallel()
	st := newSessionStack(t, "")
	_, bearer := st.newKey(t, "no-session", "user", st.seedUser("no-session"), "")
	requests := map[string]string{
		"/v1/generate":         `{"model":"test-model","input":"hi"}`,
		"/v1/chat/completions": `{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`,
		"/v1/responses":        `{"model":"test-model","input":"hi"}`,
		"/v1/messages":         `{"model":"test-model","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`,
	}
	for path, body := range requests {
		st.infer(t, path, body, map[string]string{"Authorization": "Bearer " + bearer})
	}
	for _, ev := range st.waitForRecords(t, len(requests)) {
		if ev.ResponseID == "" || ev.SessionID != "" {
			t.Errorf("%s: response_id %q, session_id %q, want a response id alone", ev.RequestShape, ev.ResponseID, ev.SessionID)
		}
	}
	if found := sessionList(t, st.adminDo); len(found) != 0 {
		t.Errorf("sessions = %+v, want none", found)
	}
}

// One id in four accounts is four sessions. Another key of an account and a rotated one continue its session, and an anonymous request with the id is in none.
func TestIntegration_OneSessionIDInFourAccounts(t *testing.T) {
	t.Parallel()
	st := newSessionStack(t, "")
	ctx := context.Background()
	roles := seedBuiltinRoles(t, st)
	teamID := st.mkTeam(t, "sessions")
	projectID := st.mkProject(t, "sessions-project", teamID)
	userID := st.seedUser("sessions-user")
	st.bindRole(t, "sessions-dev", roles["developer"].Meta.ID, userID, "project", projectID)
	botID := st.mkServiceAccount(t, "sessions-bot", projectID)
	hosts, err := st.stores.Host.List(ctx)
	if err != nil || len(hosts) == 0 {
		t.Fatalf("list hosts: %d, %v", len(hosts), err)
	}
	ownedByUser := meta.Owner{Kind: meta.OwnerUser, ID: userID}
	ownAccount := providerAccount(t, st.stores, "sessions-own", ownedByUser, hosts[0].Meta.ID)
	// A request in a provider account runs on that account's own credentials.
	env := uniqueEnvName("HK_")
	if err := os.Setenv(env, "sk-own"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(env) })
	mustUpsert(t, st.stores.HostKey.Upsert(ctx, &hostkey.HostKey{
		Meta: meta.Metadata{ID: ids.New(), Name: "sessions-own-key", Owner: ownedByUser},
		Spec: hostkey.Spec{HostID: hosts[0].Meta.ID, AccountID: ownAccount, ValueFrom: hostkey.ValueFrom{Kind: hostkey.ValueKindEnv, Env: env}},
	}), "hostkey")
	if err := st.reload(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}

	const session = "one/id"
	want := map[string]string{}
	var personalKey, personalBearer string
	for _, lane := range []struct{ title, kind, principal, account string }{
		{"personal", "user", userID, st.accountAt(t, "personal:"+userID)},
		{"member", "user", userID, st.accountAt(t, "member:project:"+projectID+":"+userID)},
		{"bot", "serviceaccount", botID, st.accountAt(t, "service:"+botID)},
		{"own", "user", userID, ownAccount},
	} {
		keyID, bearer := st.newKey(t, "sessions-"+lane.title, lane.kind, lane.principal, lane.account)
		st.sendTitled(t, bearer, session, lane.title)
		want[lane.account] = lane.title
		if lane.title == "personal" {
			personalKey, personalBearer = keyID, bearer
		}
	}
	titles := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, s := range sessionList(t, st.adminDo) {
			if s.ID != session {
				t.Errorf("session %q, want %q alone", s.ID, session)
			}
			got[s.AccountID] = s.Title
		}
		return got
	}
	same := func(when string) {
		t.Helper()
		got := titles()
		if len(got) != len(want) {
			t.Errorf("%s: %d sessions %v, want %v", when, len(got), got, want)
		}
		for id, title := range want {
			if got[id] != title {
				t.Errorf("%s: session of account %s has title %q, want %q", when, id, got[id], title)
			}
		}
	}
	st.waitForRecords(t, 4)
	same("one request per account")

	_, rotated := st.keyAnswer(t, http.StatusOK, "/api/keys/by-id/"+personalKey+"/rotate", "")
	if rotated == personalBearer {
		t.Fatal("the rotation kept the bearer")
	}
	st.sendTitled(t, rotated, session, "personal")
	_, second := st.newKey(t, "sessions-second", "user", userID, st.accountAt(t, "personal:"+userID))
	st.sendTitled(t, second, session, "personal")
	st.waitForRecords(t, 6)
	same("after a rotation and with a second key")

	hostSlug, _ := st.seedProxyHost(answeringUpstream(t, `{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":7,"output_tokens":2}}`))
	st.enableProxyMode(true)
	st.infer(t, "/v1/messages", `{"model":"claude-opus-4-7","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`, map[string]string{
		"X-WR-Proxy-Mode": "Proxy", "X-WR-Upstream-Host": hostSlug, "Authorization": "Bearer caller-upstream-key",
		"User-Agent": "claude-cli/2.1.278 (external, sdk-cli)", "X-Claude-Code-Session-Id": "anonymous",
	})
	st.waitForRecords(t, 7)
	same("after an anonymous request")
	records := usageRecords(t, st.adminDo, "session_id=anonymous")
	if len(records) != 1 || records[0].LaneAccountID != "" {
		t.Errorf("records of the anonymous request = %+v, want one without an account", records)
	}
}

// Each reader lists the sessions of the usage records they may read, for every kind of account, and any other session does not exist for them.
func TestIntegration_SessionReaders(t *testing.T) {
	t.Parallel()
	st := newSessionStack(t, "rbac")
	roles := seedBuiltinRoles(t, st)
	teamID := st.mkTeam(t, "readers")
	projectID := st.mkProject(t, "readers-project", teamID)
	users := map[string]string{}
	for _, name := range []string{"user", "project", "team", "stranger"} {
		users[name] = st.seedLogin(t, "readers-"+name, "pw-"+name)
	}
	st.bindRole(t, "readers-user", roles["developer"].Meta.ID, users["user"], "project", projectID)
	st.bindRole(t, "readers-project", roles["viewer"].Meta.ID, users["project"], "project", projectID)
	st.bindRole(t, "readers-team", roles["viewer"].Meta.ID, users["team"], "team", teamID)
	ownedBot := func(name, ownerKind, ownerID string) string {
		code, raw := st.adminDo(http.MethodPost, "/api/service-accounts", `{"metadata":{"name":"`+name+`","owner":{"kind":"`+ownerKind+`","id":"`+ownerID+`"}},"spec":{}}`)
		var row tenancyRow
		if err := json.Unmarshal(raw, &row); err != nil || code != http.StatusCreated {
			t.Fatalf("create service account %s = %d (%v): %s", name, code, err, raw)
		}
		return row.Metadata.ID
	}
	projectBot := st.mkServiceAccount(t, "readers-project-bot", projectID)
	teamBot, userBot := ownedBot("readers-team-bot", "team", teamID), ownedBot("readers-user-bot", "user", users["user"])
	if err := st.reload(context.Background()); err != nil {
		t.Fatalf("reload: %v", err)
	}

	accountOf := map[string]string{}
	for _, lane := range []struct{ name, kind, principal, place string }{
		{"member", "user", users["user"], "member:project:" + projectID + ":" + users["user"]},
		{"personal", "user", users["user"], "personal:" + users["user"]},
		{"project-bot", "serviceaccount", projectBot, "service:" + projectBot},
		{"team-bot", "serviceaccount", teamBot, "service:" + teamBot},
		{"user-bot", "serviceaccount", userBot, "service:" + userBot},
	} {
		accountOf[lane.name] = st.accountAt(t, lane.place)
		_, bearer := st.newKey(t, "readers-key-"+lane.name, lane.kind, lane.principal, accountOf[lane.name])
		st.sendTitled(t, bearer, "chat", lane.name)
	}
	st.waitForRecords(t, len(accountOf))

	readers := map[string]apiGet{"admin": st.adminDo}
	for name := range users {
		readers[name] = st.login(t, "readers-"+name, "pw-"+name).do
	}
	for who, want := range map[string][]string{
		"user":     {"member", "personal", "project-bot", "user-bot"}, // the developer role reads the project's usage
		"project":  {"member", "project-bot"},
		"team":     {"member", "project-bot", "team-bot"},
		"stranger": {},
		"admin":    {"member", "personal", "project-bot", "team-bot", "user-bot"},
	} {
		t.Run(who, func(t *testing.T) {
			var wantIDs, ofRecords, ofSessions []string
			for _, name := range want {
				wantIDs = append(wantIDs, accountOf[name])
			}
			for _, ev := range usageRecords(t, readers[who], "") {
				ofRecords = append(ofRecords, ev.LaneAccountID)
			}
			for _, s := range sessionList(t, readers[who]) {
				ofSessions = append(ofSessions, s.AccountID)
			}
			for _, ids := range [][]string{wantIDs, ofRecords, ofSessions} {
				slices.Sort(ids)
			}
			if !slices.Equal(ofRecords, wantIDs) || !slices.Equal(ofSessions, wantIDs) {
				t.Errorf("usage records of %v, sessions of %v, want %v for both", ofRecords, ofSessions, wantIDs)
			}
			if n := getJSON[usagelog.SessionStats](t, readers[who], "/api/sessions/stats").Sessions; n != int64(len(want)) {
				t.Errorf("figures across %d sessions, want %d", n, len(want))
			}
			for name, accountID := range accountOf {
				code := http.StatusNotFound
				if slices.Contains(want, name) {
					code = http.StatusOK
				}
				if got, raw := readers[who](http.MethodGet, "/api/sessions/"+url.PathEscape(accountID)+"/chat", ""); got != code {
					t.Errorf("session of %s = %d, want %d: %s", name, got, code, raw)
				}
			}
		})
	}
}
