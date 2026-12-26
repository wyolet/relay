package usagetest

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

func sessionEvent(account, session, request string, start time.Time, edit func(*usage.Event)) usage.Event {
	ev := usage.Event{RequestID: request, Timestamp: start, Source: "pipeline", Status: 200, Model: "model-a", LaneAccountID: account, SessionID: session}
	if edit != nil {
		edit(&ev)
	}
	return ev
}

func titled(title string) func(*usage.Event) {
	return func(ev *usage.Event) { ev.SessionTitle = &title }
}

// sessionEvents is written in this order, which is not the order the requests started in: a slow request finishes after a faster, later one.
func sessionEvents() []usage.Event {
	return []usage.Event{
		sessionEvent("acct-1", "chat", "fast", at(1), func(ev *usage.Event) {
			ev.SessionTitle, ev.Model = new("B"), "model-b"
			ev.Tokens, ev.CostNanos = sdkusage.Tokens{"input": 20, "cache_read": 60, "output": 5}, ptr64(1000)
		}),
		sessionEvent("acct-2", "chat", "elsewhere", at(9), titled("another account's")),
		sessionEvent("acct-1", "chat", "metadata-only", at(2), func(ev *usage.Event) {
			ev.SessionMetadata = map[string]string{"r": "3"}
			ev.Tokens, ev.CostNanos = sdkusage.Tokens{"input": 10, "cache_creation": 10}, ptr64(0)
		}),
		sessionEvent("", "chat", "no-account", at(9), titled("no account's")),
		sessionEvent("acct-1", "chat", "slow", at(0), func(ev *usage.Event) {
			ev.SessionTitle, ev.SessionParentID, ev.SessionMetadata = new("A"), "parent", map[string]string{"p": "1", "q": "2"}
		}),
		sessionEvent("acct-1", "chat", "failed", at(3), func(ev *usage.Event) {
			ev.Status, ev.ErrorKind = 500, "upstream_error"
		}),
		sessionEvent("acct-1", "chat", "counting", at(4), func(ev *usage.Event) {
			ev.Source, ev.Tokens, ev.Model = "count", sdkusage.Tokens{"input": 999}, "model-count"
		}),
		sessionEvent("acct-1", "chat", "refused", at(5), func(ev *usage.Event) {
			ev.Status, ev.ErrorKind, ev.Refusal, ev.Model = 429, "rate_limited", "no_capacity", "model-refused"
		}),
		sessionEvent("acct-1", "chat", "no-upstream", at(6), func(ev *usage.Event) {
			ev.Status, ev.ErrorKind = 0, "no_keys"
		}),

		sessionEvent("acct-1", "tie", "t-2", at(0), titled("greater request id")),
		sessionEvent("acct-1", "refused/only", "ro-1", at(0), func(ev *usage.Event) {
			ev.Status, ev.ErrorKind, ev.Refusal, ev.SessionTitle = 403, "model_not_allowed", "model_not_allowed", new("Never served")
		}),
		sessionEvent("acct-1", "cleared", "c-2", at(1), func(ev *usage.Event) {
			ev.SessionTitle, ev.SessionMetadata = new(""), map[string]string{}
		}),
		sessionEvent("acct-1", "tie", "t-1", at(0), titled("smaller request id")),
		sessionEvent("acct-1", "nanoseconds", "a", at(0).Add(2), titled("later by a nanosecond")),
		sessionEvent("acct-1", "cleared", "c-1", at(0), func(ev *usage.Event) {
			ev.SessionTitle, ev.SessionMetadata = new("gone"), map[string]string{"k": "v"}
		}),
		sessionEvent("acct-1", "nanoseconds", "b", at(0).Add(1), titled("earlier by a nanosecond")),
	}
}

func runSessions(t *testing.T, open Open) {
	r := open(t, sessionEvents())
	read := func(t *testing.T, account, id string) *usage.Session {
		t.Helper()
		s, err := usage.ReadSession(t.Context(), r, account, id, usage.EventQuery{})
		if err != nil {
			t.Fatalf("Session(%q, %q): %v", account, id, err)
		}
		if s != nil {
			s.FirstSeen, s.LastSeen = normalizeTime(s.FirstSeen), normalizeTime(s.LastSeen)
		}
		return s
	}

	t.Run("newest value by start time, and the numbers of served requests", func(t *testing.T) {
		assertEqual(t, "session", read(t, "acct-1", "chat"), &usage.Session{
			AccountID: "acct-1", ID: "chat", ParentID: "parent", Title: "B", Metadata: map[string]string{"r": "3"},
			FirstSeen: at(0), LastSeen: at(6), Requests: 4, ErrorCount: 1,
			Tokens:        map[string]int64{"input": 30, "cache_read": 60, "cache_creation": 10, "output": 5},
			CacheHitShare: new(0.6), CostNanos: 1000, Unpriced: 2, Models: []string{"model-a", "model-b"},
		})
	})
	t.Run("a session of refused requests only", func(t *testing.T) {
		assertEqual(t, "session", read(t, "acct-1", "refused/only"), &usage.Session{
			AccountID: "acct-1", ID: "refused/only", Title: "Never served", FirstSeen: at(0), LastSeen: at(0),
			Tokens: map[string]int64{}, Models: []string{},
		})
	})
	t.Run("which value stays", func(t *testing.T) {
		for _, tc := range []struct{ account, id, title string }{
			{"acct-2", "chat", "another account's"},
			{"acct-1", "tie", "greater request id"},
			{"acct-1", "nanoseconds", "later by a nanosecond"},
			{"acct-1", "cleared", ""},
		} {
			s := read(t, tc.account, tc.id)
			if s == nil {
				t.Errorf("no session %s of %s", tc.id, tc.account)
				continue
			}
			if s.Title != tc.title || len(s.Metadata) != 0 {
				t.Errorf("session %s of %s: title %q metadata %v, want %q and none", tc.id, tc.account, s.Title, s.Metadata, tc.title)
			}
		}
	})
	t.Run("no session", func(t *testing.T) {
		for _, key := range [][2]string{{"acct-3", "chat"}, {"acct-1", "unknown"}, {"", "chat"}, {"acct-1", ""}} {
			if s := read(t, key[0], key[1]); s != nil {
				t.Errorf("Session(%q, %q) = %+v, want none", key[0], key[1], s)
			}
		}
	})
	t.Run("events do not carry title, metadata or parent", func(t *testing.T) {
		q := Window()
		q.RequestID = "slow"
		events, err := r.Events(t.Context(), q)
		if err != nil || len(events) != 1 {
			t.Fatalf("Events: %d events, %v", len(events), err)
		}
		if ev := events[0]; ev.SessionID != "chat" || ev.SessionTitle != nil || ev.SessionMetadata != nil || ev.SessionParentID != "" {
			t.Errorf("event = %+v, want its session id alone", ev)
		}
	})
}

// RunSessionRetention checks a store that keeps records for one day: a title outlives the record that brought it while the session is in use, and goes with the session's last record. write stores events, and expire deletes what is past the retention.
func RunSessionRetention(t *testing.T, r usage.Reader, write func([]usage.Event), expire func()) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	old := now.AddDate(0, 0, -3)
	write([]usage.Event{
		sessionEvent("acct-1", "used", "u-1", old, titled("Sent once")),
		sessionEvent("acct-1", "ended", "e-1", old, titled("Ended")),
	})
	write([]usage.Event{sessionEvent("acct-1", "used", "u-2", now, nil)})
	expire()

	read := func(id string) *usage.Session {
		t.Helper()
		s, err := usage.ReadSession(t.Context(), r, "acct-1", id, usage.EventQuery{})
		if err != nil {
			t.Fatalf("Session(%q): %v", id, err)
		}
		return s
	}
	if s := read("used"); s == nil || s.Title != "Sent once" || s.Requests != 1 {
		t.Errorf("session still in use = %+v, want its one kept request and the title", s)
	}
	if s := read("ended"); s != nil {
		t.Errorf("session without records = %+v, want none", s)
	}
	write([]usage.Event{sessionEvent("acct-1", "ended", "e-2", now, nil)})
	if s := read("ended"); s == nil || s.Title != "" {
		t.Errorf("id used again after its session was gone = %+v, want no title", s)
	}
}

func by(principal, project, title string) func(*usage.Event) {
	return func(ev *usage.Event) {
		ev.PrincipalID, ev.ProjectID = principal, project
		if title != "" {
			ev.SessionTitle, ev.SessionMetadata = &title, map[string]string{"from": title}
		}
	}
}

// eraseEvents are sessions of two principals in two projects.
func eraseEvents() []usage.Event {
	return []usage.Event{
		sessionEvent("acct-1", "mine", "m-1", at(0), func(ev *usage.Event) {
			by("u-1", "p-1", "Mine")(ev)
			ev.SessionParentID, ev.Tokens, ev.CostNanos = "parent", sdkusage.Tokens{"input": 7}, ptr64(70)
		}),
		sessionEvent("acct-1", "metadata", "d-1", at(0), func(ev *usage.Event) {
			by("u-1", "p-2", "")(ev)
			ev.SessionMetadata = map[string]string{"k": "v"}
		}),
		sessionEvent("acct-1", "shared", "s-1", at(0), by("u-1", "p-2", "")),
		sessionEvent("acct-1", "shared", "s-2", at(1), by("u-2", "p-2", "Shared")),
		sessionEvent("acct-1", "untitled", "n-1", at(0), by("u-1", "p-2", "")),
		sessionEvent("acct-1", "emptied", "e-1", at(0), func(ev *usage.Event) {
			by("u-1", "p-2", "")(ev)
			ev.SessionTitle, ev.SessionMetadata = new(""), map[string]string{}
		}),
		sessionEvent("acct-1", "theirs", "t-1", at(0), func(ev *usage.Event) {
			by("u-2", "p-1", "Theirs")(ev)
			ev.SessionParentID = "mine"
		}),
		sessionEvent("acct-2", "mine", "o-1", at(0), by("u-2", "p-2", "Another account's")),
	}
}

// RunSessionErase checks a store that can clear titles and metadata. r is empty, and write stores events.
func RunSessionErase(t *testing.T, r usage.Reader, write func([]usage.Event)) {
	t.Helper()
	write(eraseEvents())
	read := func(account, id string) usage.Session {
		t.Helper()
		s, err := usage.ReadSession(t.Context(), r, account, id, usage.EventQuery{})
		if err != nil || s == nil {
			t.Fatalf("Session(%q, %q) = %v, %v", account, id, s, err)
		}
		s.FirstSeen, s.LastSeen = normalizeTime(s.FirstSeen), normalizeTime(s.LastSeen)
		return *s
	}
	erase := func(e usage.SessionErase, want int64) {
		t.Helper()
		if n, err := r.EraseSessions(t.Context(), e); err != nil || n != want {
			t.Fatalf("EraseSessions(%+v) = %d, %v, want %d", e, n, err, want)
		}
	}
	title := func(id, want string) {
		t.Helper()
		if s := read("acct-1", id); s.Title != want || s.Metadata["from"] != want {
			t.Errorf("session %s: title %q metadata %v, want %q in both", id, s.Title, s.Metadata, want)
		}
	}

	keys := [][2]string{{"acct-1", "mine"}, {"acct-1", "metadata"}, {"acct-1", "shared"}, {"acct-1", "untitled"}, {"acct-1", "emptied"}, {"acct-1", "theirs"}, {"acct-2", "mine"}}
	want := map[[2]string]usage.Session{}
	for _, k := range keys {
		s := read(k[0], k[1])
		if s.ID != "theirs" && s.AccountID != "acct-2" {
			s.Title, s.Metadata = "", nil
		}
		want[k] = s
	}
	if _, err := r.EraseSessions(t.Context(), usage.SessionErase{At: at(10)}); err == nil {
		t.Error("an erase without a selection was accepted")
	}
	erase(usage.SessionErase{PrincipalID: "u-1", ProjectID: "p-3", At: at(10)}, 0)
	erase(usage.SessionErase{PrincipalID: "u-1", At: at(10)}, 3)
	for _, k := range keys {
		assertEqual(t, "session "+k[1]+" of "+k[0]+" after the erase", read(k[0], k[1]), want[k])
	}
	for name, q := range map[string]usage.EventQuery{
		"parent":     {ParentID: []string{"parent"}},
		"session id": {SessionID: []string{"mine"}, PrincipalID: []string{"u-1"}},
	} {
		if n, err := r.Count(t.Context(), q, 0); err != nil || n != 1 {
			t.Errorf("records found by %s after the erase = %d, %v, want 1", name, n, err)
		}
	}

	write([]usage.Event{
		sessionEvent("acct-1", "mine", "m-2", at(9), by("u-1", "p-1", "Started before")),
		sessionEvent("acct-1", "untitled", "n-2", at(9), by("u-1", "p-2", "Started before")),
	})
	title("mine", "")
	title("untitled", "")
	write([]usage.Event{sessionEvent("acct-1", "mine", "m-3", at(11), by("u-1", "p-1", "Started after"))})
	title("mine", "Started after")
	erase(usage.SessionErase{PrincipalID: "u-1", At: at(10)}, 0)
	title("mine", "Started after")

	erase(usage.SessionErase{ProjectID: "p-1", At: at(20)}, 2)
	title("mine", "")
	title("theirs", "")
	if s := read("acct-2", "mine"); s.Title != "Another account's" {
		t.Errorf("another project's session: title %q", s.Title)
	}
}

// RunSessionEraseRefused checks a store that keeps titles and metadata on its records: it refuses only when a reached session has one.
func RunSessionEraseRefused(t *testing.T, open Open) {
	t.Helper()
	r := open(t, append(eraseEvents(), sessionEvent("acct-1", "plain", "p-1", at(0), by("u-3", "p-3", ""))))
	for _, tc := range []struct {
		name  string
		erase usage.SessionErase
		left  string
	}{
		{"a principal with titles", usage.SessionErase{PrincipalID: "u-1"}, "for 3 sessions"},
		{"a project with titles", usage.SessionErase{ProjectID: "p-1"}, "for 2 sessions"},
		{"a principal without any", usage.SessionErase{PrincipalID: "u-3"}, ""},
		{"nothing selected", usage.SessionErase{PrincipalID: "u-1", ProjectID: "p-3"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := r.EraseSessions(t.Context(), tc.erase)
			if n != 0 {
				t.Errorf("cleared %d", n)
			}
			if tc.left == "" && err != nil {
				t.Errorf("err = %v, want none", err)
			}
			if tc.left != "" && (!errors.Is(err, usage.ErrSessionEraseUnsupported) || !strings.Contains(err.Error(), tc.left)) {
				t.Errorf("err = %v, want ErrSessionEraseUnsupported with %q", err, tc.left)
			}
		})
	}
	if s, err := usage.ReadSession(t.Context(), r, "acct-1", "mine", usage.EventQuery{}); err != nil || s == nil || s.Title != "Mine" {
		t.Errorf("session after the refusal = %+v, %v, want it unchanged", s, err)
	}
}

// WriteInPairs stores events two at a time, so a store's merging is exercised within one write and across writes.
func WriteInPairs(t *testing.T, events []usage.Event, write func([]usage.Event) error) {
	t.Helper()
	for pair := range slices.Chunk(events, 2) {
		if err := write(pair); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
}
