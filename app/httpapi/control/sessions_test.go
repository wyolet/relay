package control

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/usagelog"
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
		{RequestID: "r-2", Timestamp: start.Add(time.Minute), Status: 502, Model: "model-a", LaneAccountID: "acct", SessionID: "parent/agent%2F1"},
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

// A reader of a part of the usage gets the answer of a session that does not exist, without the store being asked.
func TestSessionGet_ScopedReaderFindsNone(t *testing.T) {
	reader := &fakeUsageReader{events: []usagelog.Event{{RequestID: "r-1", Timestamp: time.Now(), Status: 200, PrincipalID: "u-alice", LaneAccountID: "acct", SessionID: "s"}}}
	for _, who := range []string{"alice", "nobody"} {
		w := scopeReq(t, sessionsHarness(t, testRBAC(), reader), who, http.MethodGet, "/sessions/acct/s", "")
		wantAPIError(t, w, http.StatusNotFound, "", "no session s in account acct")
	}
	if reader.calls != 0 {
		t.Errorf("the store was read %d times", reader.calls)
	}
}
