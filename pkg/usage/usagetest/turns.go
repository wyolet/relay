package usagetest

import (
	"fmt"
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/usage"
)

const turnGap = time.Millisecond

func requestIDs(events []usage.Event) []string {
	ids := []string{}
	for _, ev := range events {
		ids = append(ids, ev.RequestID)
	}
	return ids
}

// runEventsWithinOneSecond pages through and bounds events a millisecond apart, two of them starting at one instant.
func runEventsWithinOneSecond(t *testing.T, open Open) {
	const n = 50
	var events []usage.Event
	newest := []string{}
	for i := range n {
		id := fmt.Sprintf("e-%02d", i)
		newest = append([]string{id}, newest...)
		events = append(events, sessionEvent("acct-1", "s", id, at(1).Add(time.Duration(i/2)*2*turnGap), nil))
	}
	r := open(t, events)

	q := Window()
	q.Limit = 7
	got := []string{}
	for len(got) <= n {
		page, err := r.Events(t.Context(), q)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		got = append(got, requestIDs(page)...)
		if len(page) < q.Limit {
			break
		}
		q.CursorTS, q.CursorID = page[len(page)-1].Timestamp, page[len(page)-1].RequestID
	}
	assertEqual(t, "events over all pages", got, newest)

	bound := at(1).Add(20 * turnGap)
	for name, tc := range map[string]struct {
		edit func(*usage.EventQuery)
		want []string
	}{
		"from":   {func(q *usage.EventQuery) { q.From = bound }, newest[:30]},
		"to":     {func(q *usage.EventQuery) { q.To = bound }, newest[28:]},
		"before": {func(q *usage.EventQuery) { q.Before = bound }, newest[30:]},
	} {
		page, err := r.Events(t.Context(), windowWith(tc.edit))
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		assertEqual(t, name, requestIDs(page), tc.want)
	}
}

// runSessionTurns reads a session of 120 requests a millisecond apart, stored newest first, with token counts between them and the same id in another account.
func runSessionTurns(t *testing.T, open Open) {
	const n = 120
	var events []usage.Event
	turns := []string{}
	for i := range n {
		id := fmt.Sprintf("t-%03d", i)
		turns = append(turns, id)
		start := at(1).Add(time.Duration(i) * turnGap)
		events = append([]usage.Event{
			sessionEvent("acct-1", "chat", id, start, func(ev *usage.Event) {
				ev.Seq, ev.PrincipalID = ptr64(int64(n-i)), "even"
				switch {
				case i%2 == 1:
					ev.PrincipalID = "odd"
				case i == 2:
					ev.Status, ev.ErrorKind = 502, "upstream_error"
				case i == 4:
					ev.Status, ev.ErrorKind, ev.Refusal = 429, "rate_limited", "no_capacity"
				case i == 6:
					ev.Status, ev.ErrorKind = 0, "no_keys"
				}
			}),
		}, events...)
		if i%20 == 0 {
			events = append(events,
				sessionEvent("acct-1", "chat", "count-"+id, start, func(ev *usage.Event) { ev.Source = "count" }),
				sessionEvent("acct-2", "chat", "other-"+id, start, nil))
		}
	}
	// Two that start together are told apart by their ids.
	events = append(events, sessionEvent("acct-1", "tie", "b", at(0), nil), sessionEvent("acct-1", "tie", "a", at(0), nil))
	r := open(t, events)

	read := func(t *testing.T, id string, q usage.EventQuery) (all []string, pages []int) {
		t.Helper()
		for range n {
			page, more, err := usage.ReadTurns(t.Context(), r, "acct-1", id, q)
			if err != nil {
				t.Fatalf("ReadTurns: %v", err)
			}
			all, pages = append(all, requestIDs(page)...), append(pages, len(page))
			if !more {
				return all, pages
			}
			q.CursorTS, q.CursorID = page[len(page)-1].Timestamp, page[len(page)-1].RequestID
		}
		t.Fatal("paging does not end")
		return nil, nil
	}
	odd := []string{}
	for i := 1; i < n; i += 2 {
		odd = append(odd, turns[i])
	}
	for _, tc := range []struct {
		name  string
		id    string
		q     usage.EventQuery
		want  []string
		pages []int
	}{
		{"pages of 20 unless asked", "chat", usage.EventQuery{}, turns, []int{20, 20, 20, 20, 20, 20}},
		{"pages of 50", "chat", usage.EventQuery{Limit: 50}, turns, []int{50, 50, 20}},
		{"at most 100", "chat", usage.EventQuery{Limit: 5000}, turns, []int{100, 20}},
		{"a reader's own", "chat", usage.EventQuery{ScopePrincipalID: []string{"odd"}}, odd, []int{20, 20, 20}},
		{"one start time", "tie", usage.EventQuery{Limit: 1}, []string{"a", "b"}, []int{1, 1}},
		{"no such session", "none", usage.EventQuery{}, []string{}, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, pages := read(t, tc.id, tc.q)
			assertEqual(t, "turns", append([]string{}, got...), tc.want)
			assertEqual(t, "page sizes", pages, tc.pages)
		})
	}
}
