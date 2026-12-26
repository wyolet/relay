package usagetest

import (
	"fmt"
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// sessionStatsEvents holds 101 sessions of the policy "pol-stats", numbered 0 to 100 and stored in a mixed order, the odd ones in "acct-1". Session i costs i*1000 and has 100 prompt tokens, i of them read from a cache, and i output tokens. Sessions 0 to 90 have 1 request, 91 to 99 have 2 and session 100 has 5. The sessions 0, 95 and 100 each have one request without a price. Two more sessions of the policy have no request that ran: "refused" and "counted". The only request of the one in "pol-failed" failed at the provider.
func sessionStatsEvents() []usage.Event {
	var events []usage.Event
	add := func(i, request int, edit func(*usage.Event)) {
		ev := sessionEvent(fmt.Sprintf("acct-%d", i%2), fmt.Sprintf("s-%d", i), fmt.Sprintf("s-%d-%d", i, request), at(1).Add(time.Duration(request)*time.Second), edit)
		ev.PolicyID = "pol-stats"
		events = append(events, ev)
	}
	for n := range 101 {
		i := n * 37 % 101
		add(i, 0, func(ev *usage.Event) {
			ev.Tokens = sdkusage.Tokens{"input": int64(100 - i), "cache_read": int64(i), "output": int64(i), "reasoning": int64(i)}
			if i != 0 {
				ev.CostNanos = ptr64(int64(i) * 1000)
			}
		})
		last := 0
		if i > 90 {
			last = 1
		}
		if i == 100 {
			last = 4
		}
		for request := 1; request <= last; request++ {
			add(i, request, func(ev *usage.Event) {
				if unpriced := request == 1 && (i == 95 || i == 100); !unpriced {
					ev.CostNanos = ptr64(0)
				}
			})
		}
	}
	add(50, 1, func(ev *usage.Event) { ev.Source, ev.Tokens = "count", sdkusage.Tokens{"input": 5000} })
	add(50, 2, func(ev *usage.Event) { ev.Status, ev.ErrorKind, ev.Refusal = 429, "rate_limited", "no_capacity" })
	return append(events,
		sessionEvent("acct-1", "refused", "refused-1", at(2), func(ev *usage.Event) {
			ev.PolicyID, ev.Status, ev.ErrorKind, ev.Refusal = "pol-stats", 429, "rate_limited", "no_capacity"
		}),
		sessionEvent("acct-1", "counted", "counted-1", at(2), func(ev *usage.Event) {
			ev.PolicyID, ev.Source, ev.Tokens = "pol-stats", "count", sdkusage.Tokens{"input": 5000}
		}),
		sessionEvent("acct-1", "failed", "failed-1", at(2), func(ev *usage.Event) {
			ev.PolicyID, ev.Status, ev.ErrorKind = "pol-failed", 502, "upstream_error"
		}),
	)
}

func runSessionStats(t *testing.T, open Open) {
	same := func(v float64) usage.SessionFigures { return usage.SessionFigures{Avg: v, P50: v, P95: v, Max: v} }
	r := open(t, append(sessionStatsEvents(), sessionListEvents()...))
	for _, tc := range []struct {
		name string
		edit func(*usage.EventQuery)
		want usage.SessionStats
	}{
		{"101 sessions", func(q *usage.EventQuery) { q.PolicyID = []string{"pol-stats"} }, usage.SessionStats{
			Sessions: 101, UnpricedSessions: 3,
			CostNanos:     usage.SessionFigures{Avg: 50_000, P50: 50_000, P95: 95_000, Max: 100_000},
			Tokens:        usage.SessionFigures{Avg: 150, P50: 150, P95: 195, Max: 200},
			Requests:      usage.SessionFigures{Avg: 114.0 / 101, P50: 1, P95: 2, Max: 5},
			CacheHitShare: &usage.SessionFigures{Avg: 0.5, P50: 0.5, P95: 0.95, Max: 1},
		}},
		{"an even number of them", func(q *usage.EventQuery) { q.PolicyID, q.LaneAccountID = []string{"pol-stats"}, []string{"acct-1"} }, usage.SessionStats{
			Sessions: 50, UnpricedSessions: 1,
			CostNanos:     usage.SessionFigures{Avg: 50_000, P50: 49_000, P95: 95_000, Max: 99_000},
			Tokens:        usage.SessionFigures{Avg: 150, P50: 149, P95: 195, Max: 199},
			Requests:      usage.SessionFigures{Avg: 1.1, P50: 1, P95: 2, Max: 2},
			CacheHitShare: &usage.SessionFigures{Avg: 0.5, P50: 0.49, P95: 0.95, Max: 0.99},
		}},
		{"a session that only counted tokens is left out", func(q *usage.EventQuery) { q.PolicyID = []string{"pol-p"} }, usage.SessionStats{
			Sessions: 2, UnpricedSessions: 1,
			CostNanos:     usage.SessionFigures{Avg: 50.5, P50: 1, P95: 100, Max: 100},
			Tokens:        usage.SessionFigures{Avg: 53.5, P50: 4, P95: 103, Max: 103},
			Requests:      usage.SessionFigures{Avg: 1.5, P50: 1, P95: 2, Max: 2},
			CacheHitShare: &usage.SessionFigures{Avg: 0.15, P50: 0, P95: 0.3, Max: 0.3},
		}},
		{"a session whose request failed at the provider counts", func(q *usage.EventQuery) { q.PolicyID = []string{"pol-failed"} }, usage.SessionStats{
			Sessions: 1, UnpricedSessions: 1, Requests: same(1),
		}},
		{"a filter by refusal counts the refused requests", func(q *usage.EventQuery) { q.PolicyID, q.Refusal = []string{"pol-stats"}, []string{"no_capacity"} }, usage.SessionStats{
			Sessions: 2, UnpricedSessions: 2, Requests: same(1),
		}},
		{"only sessions without a request that ran", func(q *usage.EventQuery) { q.PolicyID, q.Source = []string{"pol-stats"}, []string{"count"} }, usage.SessionStats{}},
		{"a read scope", func(q *usage.EventQuery) { q.ScopePrincipalID = []string{"person"} }, usage.SessionStats{
			Sessions: 1, UnpricedSessions: 1, Tokens: same(62), Requests: same(1), CacheHitShare: new(same(0)),
		}},
		{"a later window, without prompt tokens", func(q *usage.EventQuery) { q.From = at(25) }, usage.SessionStats{
			Sessions: 2, UnpricedSessions: 2, Requests: same(1),
		}},
		{"no match", func(q *usage.EventQuery) { q.PolicyID = []string{"unknown"} }, usage.SessionStats{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := Window()
			q.Limit = 1
			tc.edit(&q)
			got, err := r.SessionStats(t.Context(), q)
			if err != nil {
				t.Fatalf("SessionStats: %v", err)
			}
			assertEqual(t, "stats", got, tc.want)
		})
	}
	t.Run("the list keeps the sessions left out of the figures", func(t *testing.T) {
		q := Window()
		q.PolicyID, q.Limit = []string{"pol-stats"}, 1000
		without := []string{}
		found := listSessions(t, r, usage.SessionQuery{EventQuery: q})
		for _, s := range found {
			if s.Requests == 0 {
				without = append(without, s.AccountID+"/"+s.ID)
			}
		}
		assertEqual(t, "listed sessions", len(found), 103)
		assertEqual(t, "sessions with 0 requests", without, []string{"acct-1/refused", "acct-1/counted"})
	})
}
