package usagetest

import (
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// sessionGroupEvents holds the id "shared" in two accounts and in a record without an account, a session "child" that named its parent with its first request alone, a session of the same id in the other account that has no parent, a session that changed its parent, and a request without a session.
func sessionGroupEvents() []usage.Event {
	input := func(n int64) func(*usage.Event) {
		return func(ev *usage.Event) { ev.Tokens = sdkusage.Tokens{"input": n} }
	}
	parent := func(id string) func(*usage.Event) { return func(ev *usage.Event) { ev.SessionParentID = id } }
	return []usage.Event{
		sessionEvent("acct-1", "shared", "a-1", at(0), input(1)),
		sessionEvent("acct-2", "shared", "b-1", at(5), input(10)),
		sessionEvent("acct-1", "child", "c-1", at(10), parent("shared")),
		sessionEvent("acct-1", "child", "c-2", at(20), nil),
		sessionEvent("acct-2", "child", "other-child", at(25), nil),
		sessionEvent("acct-1", "moved", "m-1", at(30), parent("shared")),
		sessionEvent("acct-1", "moved", "m-2", at(31), parent("elsewhere")),
		sessionEvent("acct-1", "", "no-session", at(40), nil),
		sessionEvent("", "shared", "no-account", at(45), nil),
		sessionEvent("acct-1", "child", "refused", at(50), func(ev *usage.Event) {
			ev.Status, ev.ErrorKind, ev.Refusal = 429, "rate_limited", "no_capacity"
		}),
		sessionEvent("acct-1", "shared", "a-2", at(70), input(2)),
	}
}

func sessionGroup(account, id string) map[string]string {
	return map[string]string{"lane_account_id": account, "session_id": id}
}

func runSessionGroups(t *testing.T, open Open) {
	r := open(t, sessionGroupEvents())
	window := func(edit func(*usage.EventQuery)) usage.EventQuery {
		q := Window()
		if edit != nil {
			edit(&q)
		}
		return q
	}

	for _, tc := range []struct {
		name string
		q    usage.EventQuery
		want []string
	}{
		{"session_id finds the id in every account and without one", window(func(q *usage.EventQuery) { q.SessionID = []string{"shared"} }),
			[]string{"a-2", "no-account", "b-1", "a-1"}},
		{"session_id and lane_account_id name one session", window(func(q *usage.EventQuery) { q.SessionID, q.LaneAccountID = []string{"shared"}, []string{"acct-1"} }),
			[]string{"a-2", "a-1"}},
		{"parent_id finds the requests that did not repeat it", window(func(q *usage.EventQuery) { q.ParentID = []string{"shared"} }),
			[]string{"refused", "c-2", "c-1"}},
		{"parent_id finds them when the one that named it is outside the window", window(func(q *usage.EventQuery) { q.ParentID, q.From = []string{"shared"}, at(15) }),
			[]string{"refused", "c-2"}},
		{"parent_id is the newest one sent", window(func(q *usage.EventQuery) { q.ParentID = []string{"elsewhere", "unknown"} }),
			[]string{"m-2", "m-1"}},
		{"parent_id keeps the other filters", window(func(q *usage.EventQuery) { q.ParentID, q.LaneAccountID = []string{"shared"}, []string{"acct-2"} }),
			[]string{}},
		{"an empty parent_id finds the sessions without one", window(func(q *usage.EventQuery) { q.ParentID = []string{""} }),
			[]string{"a-2", "other-child", "b-1", "a-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, err := r.Events(t.Context(), tc.q)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			got := []string{}
			for _, ev := range events {
				got = append(got, ev.RequestID)
			}
			assertEqual(t, "events", got, tc.want)
			n, err := r.Count(t.Context(), tc.q, 0)
			if err != nil || n != int64(len(tc.want)) {
				t.Errorf("Count = %d, %v, want %d", n, err, len(tc.want))
			}
		})
	}

	type row struct {
		Group    map[string]string
		Requests int64
		Input    int64
	}
	summary := func(t *testing.T, q usage.SummaryQuery) []row {
		t.Helper()
		res, err := r.Summary(t.Context(), q)
		if err != nil {
			t.Fatalf("Summary: %v", err)
		}
		var rows []row
		for _, s := range res.Rows {
			rows = append(rows, row{s.Group, s.Requests, s.Tokens["input"]})
		}
		return rows
	}
	t.Run("summary has a row per account and session, busiest first, then by id and account", func(t *testing.T) {
		assertEqual(t, "rows", summary(t, usage.SummaryQuery{EventQuery: Window(), GroupBy: "session_id"}), []row{
			{sessionGroup("acct-1", "child"), 2, 0},
			{sessionGroup("acct-1", "moved"), 2, 0},
			{sessionGroup("acct-1", "shared"), 2, 3},
			{sessionGroup("acct-2", "child"), 1, 0},
			{sessionGroup("acct-2", "shared"), 1, 10},
		})
	})
	t.Run("summary of one id in two accounts is two rows", func(t *testing.T) {
		q := window(func(q *usage.EventQuery) { q.SessionID = []string{"shared"} })
		assertEqual(t, "rows", summary(t, usage.SummaryQuery{EventQuery: q, GroupBy: "session_id"}), []row{
			{sessionGroup("acct-1", "shared"), 2, 3},
			{sessionGroup("acct-2", "shared"), 1, 10},
		})
	})
	t.Run("summary of a parent's children", func(t *testing.T) {
		q := window(func(q *usage.EventQuery) { q.ParentID = []string{"shared"} })
		assertEqual(t, "rows", summary(t, usage.SummaryQuery{EventQuery: q, GroupBy: "session_id"}), []row{{sessionGroup("acct-1", "child"), 2, 0}})
	})
	t.Run("summary compares a session with itself in the previous window", func(t *testing.T) {
		q := usage.SummaryQuery{EventQuery: usage.EventQuery{From: at(60), To: at(120)}, GroupBy: "session_id"}
		res, err := usage.SummaryWithPrecedingWindow(t.Context(), r, q)
		if err != nil || len(res.Rows) != 1 || res.Rows[0].Previous == nil {
			t.Fatalf("SummaryWithPrecedingWindow: %+v, %v", res, err)
		}
		assertEqual(t, "previous input", res.Rows[0].Previous.Tokens["input"], int64(1))
	})

	t.Run("timeseries has a series per account and session", func(t *testing.T) {
		q := window(func(q *usage.EventQuery) { q.SessionID = []string{"shared"} })
		res, err := r.TimeSeries(t.Context(), usage.TimeSeriesQuery{EventQuery: q, Interval: time.Hour, GroupBy: "session_id"})
		if err != nil {
			t.Fatalf("TimeSeries: %v", err)
		}
		type point struct {
			Group  map[string]string
			Bucket time.Time
			Input  int64
		}
		var points []point
		for _, s := range res.Rows {
			for _, p := range s.Points {
				points = append(points, point{s.Group, normalizeTime(p.Bucket), p.Tokens["input"]})
			}
		}
		assertEqual(t, "points", points, []point{
			{sessionGroup("acct-1", "shared"), at(0), 1},
			{sessionGroup("acct-1", "shared"), at(60), 2},
			{sessionGroup("acct-2", "shared"), at(0), 10},
		})
	})

	t.Run("distinct counts an id once per account", func(t *testing.T) {
		res, err := r.Summary(t.Context(), usage.SummaryQuery{EventQuery: Window(), GroupBy: "lane_account_id", Distinct: "session_id"})
		if err != nil {
			t.Fatalf("Summary: %v", err)
		}
		got := map[string]int64{}
		for _, s := range res.Rows {
			got[s.Group["lane_account_id"]] = *s.Distinct
		}
		assertEqual(t, "sessions per account", got, map[string]int64{"acct-1": 3, "acct-2": 2, "": 0})

		res, err = r.Summary(t.Context(), usage.SummaryQuery{EventQuery: Window(), GroupBy: usage.GroupByNone, Distinct: "session_id"})
		if err != nil || len(res.Rows) != 1 {
			t.Fatalf("Summary: %+v, %v", res, err)
		}
		assertEqual(t, "requests", res.Rows[0].Requests, int64(10))
		assertEqual(t, "sessions", res.Rows[0].Distinct, ptr64(5))
	})
	t.Run("distinct sessions per bucket", func(t *testing.T) {
		res, err := r.TimeSeries(t.Context(), usage.TimeSeriesQuery{EventQuery: Window(), Interval: time.Hour, Distinct: "session_id"})
		if err != nil || len(res.Rows) != 1 {
			t.Fatalf("TimeSeries: %+v, %v", res, err)
		}
		var got []int64
		for _, p := range res.Rows[0].Points {
			got = append(got, *p.Distinct)
		}
		assertEqual(t, "sessions", got, []int64{5, 1})
	})

	t.Run("a facet counts what the filter on its value finds", func(t *testing.T) {
		q := window(func(q *usage.EventQuery) { q.SessionID = []string{"moved"} })
		got, err := usage.Facets(t.Context(), r, q, []string{"session_id"}, 0)
		if err != nil {
			t.Fatalf("Facets: %v", err)
		}
		assertEqual(t, "facet", got["session_id"], []usage.FacetValue{fv("shared", "", 4), fv("child", "", 3), fv("moved", "", 2), fv("", "", 1)})
	})
}
