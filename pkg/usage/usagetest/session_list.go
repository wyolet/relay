package usagetest

import (
	"fmt"
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

func inPolicy(id string, tokens sdkusage.Tokens, cost *int64) func(*usage.Event) {
	return func(ev *usage.Event) { ev.PolicyID, ev.Tokens, ev.CostNanos = id, tokens, cost }
}

// sessionListEvents holds the session "mixed" under two policies with a refusal, a failure and a token count, the id "mixed" in another account and without one, a session whose only request counted tokens, and a request without a session.
func sessionListEvents() []usage.Event {
	policy := func(id string) func(*usage.Event) { return inPolicy(id, nil, nil) }
	return []usage.Event{
		sessionEvent("acct-1", "mixed", "m-1", at(0), func(ev *usage.Event) {
			policy("pol-x")(ev)
			ev.SessionTitle, ev.SessionParentID, ev.SessionMetadata = new("Mixed"), "root", map[string]string{"k": "v"}
		}),
		sessionEvent("acct-1", "mixed", "m-2", at(10), inPolicy("pol-p", sdkusage.Tokens{"input": 10, "cache_read": 30, "output": 1}, ptr64(100))),
		sessionEvent("acct-1", "mixed", "m-3", at(20), func(ev *usage.Event) {
			inPolicy("pol-p", sdkusage.Tokens{"input": 50, "cache_creation": 10, "output": 2}, nil)(ev)
			ev.Status, ev.ErrorKind, ev.Model, ev.PrincipalID = 502, "upstream_error", "model-b", "person"
		}),
		sessionEvent("acct-1", "mixed", "m-count", at(21), func(ev *usage.Event) {
			inPolicy("pol-p", sdkusage.Tokens{"input": 999}, ptr64(7))(ev)
			ev.Source, ev.Model = "count", "model-count"
		}),
		sessionEvent("acct-1", "mixed", "m-refused", at(22), func(ev *usage.Event) {
			policy("pol-p")(ev)
			ev.Status, ev.ErrorKind, ev.Refusal, ev.Model = 429, "rate_limited", "no_capacity", "model-refused"
		}),
		sessionEvent("acct-1", "mixed", "m-late", at(60), policy("pol-x")),
		sessionEvent("acct-2", "mixed", "o-1", at(15), inPolicy("pol-p", sdkusage.Tokens{"input": 4}, ptr64(1))),
		sessionEvent("acct-2", "other-policy", "x-1", at(30), policy("pol-x")),
		sessionEvent("acct-1", "counted-only", "c-1", at(5), func(ev *usage.Event) {
			policy("pol-p")(ev)
			ev.Source = "count"
		}),
		sessionEvent("", "mixed", "no-account", at(50), policy("pol-p")),
		sessionEvent("acct-1", "", "no-session", at(50), policy("pol-p")),
	}
}

func listSessions(t *testing.T, r usage.Reader, q usage.SessionQuery) []usage.Session {
	t.Helper()
	found, err := r.Sessions(t.Context(), q)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	for i := range found {
		found[i].FirstSeen, found[i].LastSeen = normalizeTime(found[i].FirstSeen), normalizeTime(found[i].LastSeen)
	}
	return found
}

func sessionNames(found []usage.Session) []string {
	names := []string{}
	for _, s := range found {
		names = append(names, s.AccountID+"/"+s.ID)
	}
	return names
}

func runSessionList(t *testing.T, open Open) {
	r := open(t, sessionListEvents())
	policyP := Window()
	policyP.PolicyID = []string{"pol-p"}

	t.Run("a row covers the matching requests alone and keeps the session's own title", func(t *testing.T) {
		assertEqual(t, "sessions", listSessions(t, r, usage.SessionQuery{EventQuery: policyP}), []usage.Session{
			{
				AccountID: "acct-1", ID: "mixed", ParentID: "root", Title: "Mixed", Metadata: map[string]string{"k": "v"},
				FirstSeen: at(10), LastSeen: at(22), Requests: 2, ErrorCount: 1,
				Tokens:        map[string]int64{"input": 60, "cache_read": 30, "cache_creation": 10, "output": 3},
				CacheHitShare: new(0.3), CostNanos: 100, Unpriced: 1, Models: []string{"model-a", "model-b"},
			},
			{
				AccountID: "acct-2", ID: "mixed", FirstSeen: at(15), LastSeen: at(15), Requests: 1,
				Tokens: map[string]int64{"input": 4}, CacheHitShare: new(0.0), CostNanos: 1, Models: []string{"model-a"},
			},
			{AccountID: "acct-1", ID: "counted-only", FirstSeen: at(5), LastSeen: at(5), Tokens: map[string]int64{}, Models: []string{}},
		})
	})

	for _, tc := range []struct {
		name string
		edit func(*usage.EventQuery)
		want []string
	}{
		{"every session, newest activity first", func(*usage.EventQuery) {}, []string{"acct-1/mixed", "acct-2/other-policy", "acct-2/mixed", "acct-1/counted-only"}},
		{"the order follows the matching requests", func(q *usage.EventQuery) { q.To = at(12) }, []string{"acct-1/mixed", "acct-1/counted-only"}},
		{"one account", func(q *usage.EventQuery) { q.LaneAccountID = []string{"acct-2"} }, []string{"acct-2/other-policy", "acct-2/mixed"}},
		{"the children of a session", func(q *usage.EventQuery) { q.ParentID = []string{"root"} }, []string{"acct-1/mixed"}},
		{"a read scope", func(q *usage.EventQuery) { q.ScopePrincipalID = []string{"person"} }, []string{"acct-1/mixed"}},
		{"a limit", func(q *usage.EventQuery) { q.Limit = 2 }, []string{"acct-1/mixed", "acct-2/other-policy"}},
		{"no match", func(q *usage.EventQuery) { q.PolicyID = []string{"unknown"} }, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := Window()
			tc.edit(&q)
			assertEqual(t, "sessions", sessionNames(listSessions(t, r, usage.SessionQuery{EventQuery: q})), tc.want)
		})
	}

	t.Run("the numbers are the summary's without the token counts", func(t *testing.T) {
		type numbers struct {
			Requests, ErrorCount, CostNanos, Unpriced int64
			Tokens                                    map[string]int64
		}
		for name, edit := range map[string]func(*usage.EventQuery){
			"no filter":      func(*usage.EventQuery) {},
			"a policy":       func(q *usage.EventQuery) { q.PolicyID = []string{"pol-p"} },
			"a window":       func(q *usage.EventQuery) { q.From, q.To = at(10), at(21) },
			"a refusal":      func(q *usage.EventQuery) { q.Refusal = []string{"no_capacity"} },
			"errors":         func(q *usage.EventQuery) { q.ErrorsOnly = new(true) },
			"a reader's own": func(q *usage.EventQuery) { q.ScopePrincipalID = []string{"person"} },
		} {
			q := Window()
			edit(&q)
			found := listSessions(t, r, usage.SessionQuery{EventQuery: q})
			if len(found) == 0 {
				t.Errorf("%s: no session", name)
			}
			for _, s := range found {
				one := q
				one.LaneAccountID, one.SessionID = []string{s.AccountID}, []string{s.ID}
				want := numbers{Tokens: map[string]int64{}}
				add := func(source []string, sign int64) {
					one.Source = source
					res, err := r.Summary(t.Context(), usage.SummaryQuery{EventQuery: one, GroupBy: usage.GroupByNone})
					if err != nil {
						t.Fatalf("Summary: %v", err)
					}
					for _, row := range res.Rows {
						want.Requests += sign * row.Requests
						want.ErrorCount += sign * row.ErrorCount
						want.CostNanos += sign * row.CostNanos
						want.Unpriced += sign * row.Unpriced
						for kind, n := range row.Tokens {
							if want.Tokens[kind] += sign * n; want.Tokens[kind] == 0 {
								delete(want.Tokens, kind)
							}
						}
					}
				}
				add(nil, 1)
				add([]string{"count"}, -1)
				assertEqual(t, name+": "+s.AccountID+"/"+s.ID, numbers{s.Requests, s.ErrorCount, s.CostNanos, s.Unpriced, s.Tokens}, want)
			}
		}
	})

	t.Run("one session covers what the query matches", func(t *testing.T) {
		s, err := usage.ReadSession(t.Context(), r, "acct-1", "mixed", usage.EventQuery{ScopePrincipalID: []string{"person"}})
		if err != nil || s == nil || s.Requests != 1 || s.Tokens["input"] != 50 || s.Title != "Mixed" {
			t.Errorf("session = %+v, %v, want the one request of the person", s, err)
		}
		if s, err := usage.ReadSession(t.Context(), r, "acct-1", "mixed", usage.EventQuery{ScopePrincipalID: []string{"stranger"}}); err != nil || s != nil {
			t.Errorf("session of a stranger = %+v, %v, want none", s, err)
		}
	})

	t.Run("paging returns each session once", func(t *testing.T) { runSessionPaging(t, open) })
}

// runSessionPaging walks 250 sessions whose activity ended at the same time and, before them, ones that ended a millisecond apart within one second.
func runSessionPaging(t *testing.T, open Open) {
	var events []usage.Event
	want := map[string]bool{}
	add := func(account, id string, ts time.Time) {
		want[account+"/"+id] = true
		events = append(events, sessionEvent(account, id, account+id, ts, titled("Title of "+account+id)))
	}
	for i := range 125 {
		add("acct-1", fmt.Sprintf("s/%03d'?", i), at(0))
		add("acct-2", fmt.Sprintf("s/%03d'?", i), at(0))
	}
	for i := range 20 {
		add("acct-1", fmt.Sprintf("ms-%02d", i), at(1).Add(time.Duration(i)*time.Millisecond))
	}
	r := open(t, events)

	q := usage.SessionQuery{EventQuery: Window()}
	q.Limit = 7
	seen := map[string]bool{}
	var previous *usage.Session
	for pages := 0; ; pages++ {
		if pages > len(want) {
			t.Fatal("paging does not end")
		}
		found := listSessions(t, r, q)
		for _, s := range found {
			name := s.AccountID + "/" + s.ID
			if seen[name] {
				t.Errorf("%s returned twice", name)
			}
			seen[name] = true
			if s.Title != "Title of "+s.AccountID+s.ID || s.Requests != 1 {
				t.Errorf("%s = %+v, want its own title and request", name, s)
			}
			if previous != nil && s.LastSeen.After(previous.LastSeen) {
				t.Errorf("%s is newer than the session before it", name)
			}
			previous = &s
		}
		if len(found) < q.Limit {
			break
		}
		q.After = new(found[len(found)-1].Cursor())
	}
	assertEqual(t, "sessions", seen, want)

	q.After, q.Limit = nil, 0
	if n := len(listSessions(t, r, q)); n != 100 {
		t.Errorf("%d sessions without a limit, want 100", n)
	}
	q.Limit = 1_000_000
	if n := len(listSessions(t, r, q)); n != len(want) {
		t.Errorf("%d sessions with a limit past the cap, want %d", n, len(want))
	}
}
