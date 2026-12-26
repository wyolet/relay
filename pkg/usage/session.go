package usage

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// Session is one session as a SessionQuery finds it: the matching usage records with one account and one session id, with the title, metadata and parent any of the session's requests sent. The numbers are worked out from the matching records; requests that only count tokens and requests that never reached an upstream are left out of them.
type Session struct {
	AccountID     string            `json:"account_id"                doc:"Id of the account the session's requests ran in."`
	ID            string            `json:"id"                        doc:"The session's id as the caller sent it, unique within the account."`
	ParentID      string            `json:"parent_id,omitempty"       doc:"Id of the session this one was started from, in the same account. It need not exist."`
	Title         string            `json:"title,omitempty"           doc:"The title the newest request that carried one sent; absent when none did or it was cleared."`
	Metadata      map[string]string `json:"metadata,omitempty"        doc:"The metadata the newest request that carried any sent; absent when none did or it was cleared."`
	FirstSeen     time.Time         `json:"first_seen"                doc:"Start of the earliest of the session's requests this answer covers, refused and token-counting ones included."`
	LastSeen      time.Time         `json:"last_seen"                 doc:"Start of the latest of the session's requests this answer covers, refused and token-counting ones included."`
	Requests      int64             `json:"requests"                  doc:"Requests of the session, without token-counting ones and ones that never reached an upstream."`
	ErrorCount    int64             `json:"error_count"               doc:"Counted requests with status 400 or above."`
	Tokens        map[string]int64  `json:"tokens"                    doc:"Token sums by kind."`
	CacheHitShare *float64          `json:"cache_hit_share,omitempty" doc:"Cache reads divided by all prompt tokens (input, cache_read and cache_creation); absent when there are none."`
	CostNanos     int64             `json:"cost_nanos"                doc:"Cost of the priced requests, in nano-USD."`
	Unpriced      int64             `json:"unpriced"                  doc:"Counted requests with no cost, left out of cost_nanos."`
	Models        []string          `json:"models"                    doc:"Slugs of the models the counted requests used, sorted."`
}

// SessionQuery selects the sessions with a request matching EventQuery, whose Limit caps them as SessionLimit says and whose event cursor is not used. A request without an account or a session id is in no session.
type SessionQuery struct {
	EventQuery
	// After is the last session of the page before; nil reads the first page.
	After *SessionCursor
}

// SessionCursor is a session's place in the order of Reader.Sessions: newest activity first, then the greater account, then the greater id.
type SessionCursor struct {
	LastSeen      time.Time
	AccountID, ID string
}

func (c SessionCursor) compare(o SessionCursor) int {
	return cmp.Or(c.LastSeen.Compare(o.LastSeen), cmp.Compare(c.AccountID, o.AccountID), cmp.Compare(c.ID, o.ID))
}

// Cursor is the session's own place in that order.
func (s Session) Cursor() SessionCursor {
	return SessionCursor{LastSeen: s.LastSeen, AccountID: s.AccountID, ID: s.ID}
}

const (
	defaultSessionLimit = 100
	maxSessionLimit     = 1000
)

// SessionLimit is the page size a limit asks for: 100 when it is not positive, at most 1000.
func SessionLimit(limit int) int {
	if limit <= 0 {
		return defaultSessionLimit
	}
	return min(limit, maxSessionLimit)
}

// SetTokens sets the token sums and the cache hit share that follows from them.
func (s *Session) SetTokens(tokens map[string]int64) {
	s.Tokens = tokens
	if s.Tokens == nil {
		s.Tokens = map[string]int64{}
	}
	s.CacheHitShare = nil
	if prompt := sdkusage.Tokens(tokens).PromptTokens(); prompt > 0 {
		s.CacheHitShare = new(float64(tokens["cache_read"]) / float64(prompt))
	}
}

// SetStored sets the title, metadata and parent from the values of a SessionEntry's fields.
func (s *Session) SetStored(title, metadata, parentID string) error {
	s.Title, s.ParentID, s.Metadata = title, parentID, nil
	if metadata == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(metadata), &s.Metadata); err != nil {
		return fmt.Errorf("usage: stored metadata of session %q: %w", s.ID, err)
	}
	return nil
}

// SessionField is one stored field of a session with the start time and id of the request that sent it. The zero value was never sent, which is not the same as sent empty.
type SessionField struct {
	Value     string
	At        time.Time
	RequestID string
}

// AtNanos is At in Unix nanoseconds, 0 for a field that was never sent.
func (f SessionField) AtNanos() int64 {
	if f.At.IsZero() {
		return 0
	}
	return f.At.UnixNano()
}

// replaceWith keeps the value of the request that started last, and of the greater request id when both started at once, so the result does not depend on the order requests are written in.
func (f *SessionField) replaceWith(value string, ev *Event) {
	if cmp.Or(ev.Timestamp.Compare(f.At), cmp.Compare(ev.RequestID, f.RequestID)) > 0 {
		*f = SessionField{Value: value, At: ev.Timestamp, RequestID: ev.RequestID}
	}
}

// SessionEntry is what a store keeps of a session beside its usage records, so a title outlives the record that brought it. LastSeen is the start of the latest of all its records: once that is past the retention, no record is left and the entry goes too.
type SessionEntry struct {
	AccountID, ID string
	LastSeen      time.Time
	// Metadata's value is a JSON object.
	Title, Metadata, ParentID SessionField
}

// SessionEntries merges what events say about their sessions into one entry per session, ordered by account and id. An event without an account is in no session.
func SessionEntries(events []Event) []SessionEntry {
	type key struct{ account, id string }
	index := map[key]int{}
	var entries []SessionEntry
	for i := range events {
		ev := &events[i]
		if ev.SessionID == "" || ev.LaneAccountID == "" {
			continue
		}
		k := key{ev.LaneAccountID, ev.SessionID}
		at, ok := index[k]
		if !ok {
			at = len(entries)
			index[k] = at
			entries = append(entries, SessionEntry{AccountID: k.account, ID: k.id})
		}
		e := &entries[at]
		if ev.Timestamp.After(e.LastSeen) {
			e.LastSeen = ev.Timestamp
		}
		if ev.SessionTitle != nil {
			e.Title.replaceWith(*ev.SessionTitle, ev)
		}
		if ev.SessionMetadata != nil {
			metadata, _ := json.Marshal(ev.SessionMetadata) // a map of strings always encodes
			e.Metadata.replaceWith(string(metadata), ev)
		}
		if ev.SessionParentID != "" {
			e.ParentID.replaceWith(ev.SessionParentID, ev)
		}
	}
	slices.SortFunc(entries, func(a, b SessionEntry) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.ID, b.ID))
	})
	return entries
}

// ReadSession returns the account's session over the records matching q, nil when it has none.
func ReadSession(ctx context.Context, r Reader, accountID, id string, q EventQuery) (*Session, error) {
	q.LaneAccountID, q.SessionID, q.Limit = []string{accountID}, []string{id}, 1
	found, err := r.Sessions(ctx, SessionQuery{EventQuery: q})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

const (
	defaultTurnLimit = 20
	maxTurnLimit     = 100
)

// TurnLimit is the page size a limit asks for: 20 when it is not positive, at most 100.
func TurnLimit(limit int) int {
	if limit <= 0 {
		return defaultTurnLimit
	}
	return min(limit, maxTurnLimit)
}

// ReadTurns returns a page of the account's session: its requests matching q by start time, the oldest first, failed and refused ones included and token-counting ones left out. q.Limit caps it as TurnLimit says, q's event cursor names the last turn of the page before, and more tells whether turns are left after the page.
func ReadTurns(ctx context.Context, r Reader, accountID, id string, q EventQuery) (turns []Event, more bool, err error) {
	limit := TurnLimit(q.Limit)
	q.LaneAccountID, q.SessionID, q.NotSource = []string{accountID}, []string{id}, []string{sourceCount}
	q.OldestFirst, q.Limit = true, limit+1
	turns, err = r.Events(ctx, q)
	if err != nil || len(turns) <= limit {
		return turns, false, err
	}
	return turns[:limit], true, nil
}

// ReadTurnsBefore returns the up to n turns of the account's session right before the turn first among those matching q, the oldest first.
func ReadTurnsBefore(ctx context.Context, r Reader, accountID, id string, q EventQuery, first Event, n int) ([]Event, error) {
	q.LaneAccountID, q.SessionID, q.NotSource = []string{accountID}, []string{id}, []string{sourceCount}
	q.CursorTS, q.CursorID, q.OldestFirst, q.Limit = first.Timestamp, first.RequestID, false, n
	turns, err := r.Events(ctx, q)
	slices.Reverse(turns)
	return turns, err
}

// ReadTurnsAnswered returns the turns of any of the account's sessions matching q that started before the turn last and received one of the responses, the newest first. A response id a provider repeats can bring several.
func ReadTurnsAnswered(ctx context.Context, r Reader, accountID string, q EventQuery, last Event, responseIDs []string) ([]Event, error) {
	q.LaneAccountID, q.ResponseID, q.NotSource = []string{accountID}, responseIDs, []string{sourceCount}
	q.CursorTS, q.CursorID, q.OldestFirst, q.Limit = last.Timestamp, last.RequestID, false, MaxEventLimit
	turns, err := r.Events(ctx, q)
	return slices.DeleteFunc(turns, func(ev Event) bool { return ev.SessionID == "" }), err
}

// Sessions evaluates q over the events of a scan-style backend. events must be everything the store holds: a session's title may come from an event q itself leaves out.
func Sessions(events []Event, q SessionQuery) ([]Session, error) {
	matching := matchingSessions(events, q.EventQuery)
	refusals := CountsRefused(q.EventQuery, sessionDim)
	var out []Session
	for _, e := range SessionEntries(events) {
		evs := matching[GroupKey{Value: e.ID, Account: e.AccountID}]
		if len(evs) == 0 {
			continue
		}
		s := sessionOf(evs, refusals)
		if q.After != nil && s.Cursor().compare(*q.After) >= 0 {
			continue
		}
		if err := s.SetStored(e.Title.Value, e.Metadata.Value, e.ParentID.Value); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Session) int { return b.Cursor().compare(a.Cursor()) })
	return out[:min(len(out), SessionLimit(q.Limit))], nil
}

// matchingSessions returns the events that match q by the session they are in.
func matchingSessions(events []Event, q EventQuery) map[GroupKey][]Event {
	matching := map[GroupKey][]Event{}
	for _, ev := range FilterEvents(events, q) {
		if key, ok := groupOf(ev, sessionDim); ok {
			matching[key] = append(matching[key], ev)
		}
	}
	return matching
}

// sessionOf works out the numbers of one session from its matching events, of which there is at least one.
func sessionOf(events []Event, refusals bool) Session {
	first := events[0]
	s := Session{AccountID: first.LaneAccountID, ID: first.SessionID, FirstSeen: first.Timestamp, LastSeen: first.Timestamp, Models: []string{}}
	tokens := sdkusage.Tokens{}
	for _, ev := range events {
		if ev.Timestamp.Before(s.FirstSeen) {
			s.FirstSeen = ev.Timestamp
		}
		if ev.Timestamp.After(s.LastSeen) {
			s.LastSeen = ev.Timestamp
		}
		if !ev.Aggregated(refusals) || ev.Source == sourceCount {
			continue
		}
		s.Requests++
		if ev.Status >= 400 {
			s.ErrorCount++
		}
		tokens.Add(ev.Tokens)
		if ev.CostNanos != nil {
			s.CostNanos += *ev.CostNanos
		} else {
			s.Unpriced++
		}
		if ev.Model != "" {
			s.Models = append(s.Models, ev.Model)
		}
	}
	s.SetTokens(tokens)
	slices.Sort(s.Models)
	s.Models = slices.Compact(s.Models)
	return s
}

// WithoutSessionFields clears the fields an event only carries to storage, so a backend that keeps whole events lists the same records as one that keeps the fields apart.
func WithoutSessionFields(events []Event) []Event {
	for i := range events {
		events[i].SessionParentID, events[i].SessionTitle, events[i].SessionMetadata = "", nil, nil
	}
	return events
}
