package control

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/usage/file"
)

// One id in two accounts, a child that sent its parent only with its first request, two hours ago, and requests without a session or an account.
func TestUsageBySession(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	sink, err := file.NewSink(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range []usagelog.Event{
		{RequestID: "child-1", Timestamp: now.Add(-2 * time.Hour), LaneAccountID: "acct-1", SessionID: "child", SessionParentID: "chat"},
		{RequestID: "child-2", Timestamp: now.Add(-1 * time.Minute), LaneAccountID: "acct-1", SessionID: "child"},
		{RequestID: "one-1", Timestamp: now.Add(-6 * time.Minute), LaneAccountID: "acct-1", SessionID: "chat"},
		{RequestID: "one-2", Timestamp: now.Add(-5 * time.Minute), LaneAccountID: "acct-1", SessionID: "chat"},
		{RequestID: "two-1", Timestamp: now.Add(-4 * time.Minute), LaneAccountID: "acct-2", SessionID: "chat"},
		{RequestID: "no-session", Timestamp: now.Add(-3 * time.Minute), LaneAccountID: "acct-1"},
		{RequestID: "no-account", Timestamp: now.Add(-2 * time.Minute), SessionID: "chat"},
	} {
		ev.Status = 200
		if err := sink.Write(ev); err != nil {
			t.Fatal(err)
		}
	}
	r, api := testAPI(t, scopeActors)
	d := Deps{Authz: testRBAC(), UsageReader: file.NewReader(path)}
	registerUsage(api, d, nil)
	registerLogs(api, d, nil)
	get := func(t *testing.T, path string, out any) {
		t.Helper()
		w := scopeReq(t, r, "root", http.MethodGet, path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("filters", func(t *testing.T) {
		for query, want := range map[string][]string{
			"session_id=chat":                         {"no-account", "two-1", "one-2", "one-1"},
			"session_id=chat&lane_account_id=acct-1":  {"one-2", "one-1"},
			"parent_id=chat":                          {"child-2"},
			"parent_id=chat&since=3h":                 {"child-2", "child-1"},
			"parent_id=chat&lane_account_id=acct-2":   {},
			"parent_id=unknown&parent_id=chat":        {"child-2"},
			"session_id=child&session_id=unknown":     {"child-2"},
			"session_id=chat&parent_id=chat&since=3h": {},
		} {
			for _, endpoint := range []string{"/usage/events", "/logs"} {
				var body struct{ Events, Logs []usagelog.Event }
				get(t, endpoint+"?"+query, &body)
				got := []string{}
				for _, ev := range slices.Concat(body.Events, body.Logs) {
					got = append(got, ev.RequestID)
				}
				if diff := cmp.Diff(want, got); diff != "" {
					t.Errorf("%s?%s (-want +got):\n%s", endpoint, query, diff)
				}
			}
		}
	})

	type row struct {
		Group    map[string]string
		Requests int
		Distinct *int
	}
	t.Run("groups", func(t *testing.T) {
		var body struct{ Rows []row }
		get(t, "/usage/summary?group_by=session_id&since=3h", &body)
		want := []row{
			{Group: map[string]string{"lane_account_id": "acct-1", "session_id": "chat"}, Requests: 2},
			{Group: map[string]string{"lane_account_id": "acct-1", "session_id": "child"}, Requests: 2},
			{Group: map[string]string{"lane_account_id": "acct-2", "session_id": "chat"}, Requests: 1},
		}
		if diff := cmp.Diff(want, body.Rows); diff != "" {
			t.Errorf("rows (-want +got):\n%s", diff)
		}
	})
	t.Run("distinct", func(t *testing.T) {
		var body struct{ Rows []row }
		get(t, "/usage/summary?group_by=none&distinct=session_id", &body)
		if diff := cmp.Diff([]row{{Group: map[string]string{}, Requests: 6, Distinct: new(3)}}, body.Rows); diff != "" {
			t.Errorf("rows (-want +got):\n%s", diff)
		}
	})
}
