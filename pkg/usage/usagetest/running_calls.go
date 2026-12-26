package usagetest

import (
	"testing"

	"github.com/wyolet/relay/pkg/usage"
)

func running(ids ...string) func(*usage.Event) {
	return func(ev *usage.Event) {
		ev.RunningCalls = []usage.RunningCall{}
		for _, id := range ids {
			ev.RunningCalls = append(ev.RunningCalls, usage.RunningCall{CallID: id, Status: "in_progress"})
		}
	}
}

// runRunningCalls reads the calls of sessions whose requests are stored in another order than they started in.
func runRunningCalls(t *testing.T, open Open) {
	const oddID = "c\x00'\"é"
	r := open(t, []usage.Event{
		sessionEvent("acct-1", "chat", "newest", at(2), func(ev *usage.Event) {
			running(oddID, "c2")(ev)
			ev.RunningCalls[0].RunningSeconds, ev.RunningCalls[0].SilentSeconds = new(600), new(0)
			ev.PrincipalID, ev.Status, ev.ErrorKind = "u-1", 500, "upstream_error"
		}),
		sessionEvent("acct-1", "chat", "slow", at(1), func(ev *usage.Event) {
			running("c1")(ev)
			ev.PrincipalID = "u-2"
		}),
		sessionEvent("acct-1", "chat", "another-shape", at(3), nil),
		sessionEvent("acct-2", "chat", "another-account", at(4), running("theirs")),
		sessionEvent("acct-1", "ended", "e-2", at(2), running()),
		sessionEvent("acct-1", "ended", "e-1", at(1), running("c1")),
		sessionEvent("acct-1", "tie", "t-2", at(0), running("greater")),
		sessionEvent("acct-1", "tie", "t-1", at(0), running("smaller")),
		sessionEvent("acct-1", "untold", "n-1", at(0), nil),
	})
	for _, tc := range []struct {
		name, id string
		q        usage.EventQuery
		want     []usage.RunningCall
	}{
		{"the newest request that tells", "chat", usage.EventQuery{}, []usage.RunningCall{
			{CallID: oddID, Status: "in_progress", RunningSeconds: new(600), SilentSeconds: new(0)}, {CallID: "c2", Status: "in_progress"}}},
		{"a reader's own", "chat", usage.EventQuery{ScopePrincipalID: []string{"u-2"}}, []usage.RunningCall{{CallID: "c1", Status: "in_progress"}}},
		{"reported as finished", "ended", usage.EventQuery{}, []usage.RunningCall{}},
		{"one start time", "tie", usage.EventQuery{}, []usage.RunningCall{{CallID: "greater", Status: "in_progress"}}},
		{"no request tells", "untold", usage.EventQuery{}, []usage.RunningCall{}},
		{"no such session", "none", usage.EventQuery{}, []usage.RunningCall{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := usage.ReadRunningCalls(t.Context(), r, "acct-1", tc.id, tc.q)
			if err != nil {
				t.Fatalf("ReadRunningCalls: %v", err)
			}
			assertEqual(t, "running calls", got, tc.want)
		})
	}

	q := Window()
	q.RequestID = "newest"
	events, err := r.Events(t.Context(), q)
	if err != nil || len(events) != 1 {
		t.Fatalf("Events: %d events, %v", len(events), err)
	}
	if events[0].RunningCalls != nil {
		t.Errorf("listed event has running calls %+v, want none", events[0].RunningCalls)
	}
}
