package usagetest

import (
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/usage"
)

type eventsCase struct {
	name string
	q    usage.EventQuery
	want []string // request ids, newest first
}

var eventsCases = []eventsCase{
	{
		name: "listing keeps log-only events, newest first",
		q:    Window(),
		want: []string{"r11", "r10", "r09", "r08", "r07", "r06", "r05", "r04", "r03", "r02", "r01", "r00"},
	},
	{
		name: "limit keeps the newest",
		q: func() usage.EventQuery {
			q := Window()
			q.Limit = 3
			return q
		}(),
		want: []string{"r11", "r10", "r09"},
	},
	{
		name: "status filter matches a refusal by the status relay answered",
		q: func() usage.EventQuery {
			q := Window()
			q.Status = []int{429}
			return q
		}(),
		want: []string{"r11", "r08", "r03"},
	},
	{
		name: "relay_key filter",
		q: func() usage.EventQuery {
			q := Window()
			q.RelayKey = []string{"key-a"}
			return q
		}(),
		want: []string{"r03", "r02", "r01", "r00"},
	},
	{
		name: "lane_account_id filter",
		q: func() usage.EventQuery {
			q := Window()
			q.LaneAccountID = []string{"lane-b"}
			return q
		}(),
		want: []string{"r03"},
	},
	{
		name: "refusal filter",
		q: func() usage.EventQuery {
			q := Window()
			q.Refusal = []string{"no_capacity", "model_not_allowed"}
			return q
		}(),
		want: []string{"r11"},
	},
	{
		name: "pool_id filter",
		q: func() usage.EventQuery {
			q := Window()
			q.PoolID = []string{"pool-a"}
			return q
		}(),
		want: []string{"r02", "r01"},
	},
	{
		name: "account_id filter",
		q: func() usage.EventQuery {
			q := Window()
			q.AccountID = []string{"acct-b"}
			return q
		}(),
		want: []string{"r03"},
	},
	{
		name: "via_account_id filter",
		q: func() usage.EventQuery {
			q := Window()
			q.ViaAccountID = []string{"via-a"}
			return q
		}(),
		want: []string{"r02"},
	},
	{
		name: "before is an exclusive upper bound",
		q: func() usage.EventQuery {
			q := Window()
			q.Before = at(45)
			return q
		}(),
		want: []string{"r04", "r03", "r02", "r01", "r00"},
	},
}

func runEvents(t *testing.T, r usage.Reader) {
	for _, tc := range eventsCases {
		t.Run(tc.name, func(t *testing.T) {
			events, err := r.Events(t.Context(), tc.q)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			got := make([]string, len(events))
			for i, ev := range events {
				got[i] = ev.RequestID
			}
			assertEqual(t, "events", got, tc.want)
		})
	}
	t.Run("pool and account ids read back", func(t *testing.T) {
		q := Window()
		q.RequestID = "r03"
		events, err := r.Events(t.Context(), q)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("Events: got %d events, want 1", len(events))
		}
		assertEqual(t, "pool, account and lane", [3]string{events[0].PoolID, events[0].AccountID, events[0].LaneAccountID}, [3]string{"pool-b", "acct-b", "lane-b"})
	})
	t.Run("real and shared account ids read back", func(t *testing.T) {
		q := Window()
		q.RequestID = "r02"
		events, err := r.Events(t.Context(), q)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("Events: got %d events, want 1", len(events))
		}
		assertEqual(t, "account and via", [2]string{events[0].AccountID, events[0].ViaAccountID}, [2]string{"acct-a", "via-a"})
	})
	t.Run("session fields read back", func(t *testing.T) {
		type fields struct {
			SessionID, ResponseID, LastMessageID, RequestShape string
			Seq                                                *int64
		}
		for id, want := range map[string]fields{
			"r01": {SessionID: "sess-a", ResponseID: "resp-1", RequestShape: "canonical", Seq: ptr64(0)},
			"r02": {SessionID: "sess-a", ResponseID: "resp-2", LastMessageID: "resp-1", RequestShape: "canonical", Seq: ptr64(21)},
			"r04": {},
		} {
			q := Window()
			q.RequestID = id
			events, err := r.Events(t.Context(), q)
			if err != nil || len(events) != 1 {
				t.Fatalf("Events for %s: %d events, %v", id, len(events), err)
			}
			ev := events[0]
			assertEqual(t, id, fields{ev.SessionID, ev.ResponseID, ev.LastMessageID, ev.RequestShape, ev.Seq}, want)
		}
	})
	t.Run("refusal reads back", func(t *testing.T) {
		q := Window()
		q.RequestID = "r11"
		events, err := r.Events(t.Context(), q)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("Events: got %d events, want 1", len(events))
		}
		assertEqual(t, "refusal and status", [2]any{events[0].Refusal, events[0].Status}, [2]any{"no_capacity", 429})
	})
}

// Project and bearer grants overlap on r01/r02. The bearer also adds r03,
// the principal adds r06/r11, and the status filter removes r00. Log
// listings retain r11 but usage aggregates exclude that refusal.
func runScopedReads(t *testing.T, r usage.Reader) {
	ctx := t.Context()
	q := Window()
	q.ScopeProjectID = []string{"project-a"}
	q.ScopeRelayKeyHash = []string{"hash-a"}
	q.ScopePrincipalID = []string{"principal-a"}
	q.Status = []int{200, 429}
	events, err := r.Events(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range events {
		ids = append(ids, e.RequestID)
	}
	assertEqual(t, "visible events", ids, []string{"r11", "r06", "r03", "r02", "r01"})
	n, err := r.Count(ctx, q, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, "visible count", n, int64(5))
	summary, err := r.Summary(ctx, usage.SummaryQuery{EventQuery: q, GroupBy: usage.GroupByNone, Distinct: "host_id"})
	if err != nil || len(summary.Rows) != 1 {
		t.Fatalf("summary: %+v (%v)", summary, err)
	}
	total := summary.Rows[0]
	assertEqual(t, "served", total.Requests, int64(4))
	assertEqual(t, "distinct hosts", total.Distinct, new(int64(2)))
	assertEqual(t, "input tokens", total.Tokens["input"], int64(60))
	series, err := r.TimeSeries(ctx, usage.TimeSeriesQuery{EventQuery: q, Interval: time.Hour, Distinct: "host_id"})
	if err != nil || len(series.Rows) != 1 || len(series.Rows[0].Points) != 2 {
		t.Fatalf("series: %+v (%v)", series, err)
	}
	points := series.Rows[0].Points
	for i, want := range []int64{2, 1} {
		assertEqual(t, "distinct hosts in bucket", points[i].Distinct, new(want))
	}
	assertEqual(t, "first bucket cache", points[0].Tokens["cache_read"], int64(7))
	assertEqual(t, "second bucket cache", points[1].Tokens["cache_read"], int64(0))
	facets, err := r.Facet(ctx, usage.FacetQuery{EventQuery: q, Dim: "host_id"})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, "visible hosts", facets, []usage.FacetValue{fv("hid-1", "host-new", 3), fv("hid-2", "host-b", 1)})
}
