package usage

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// Session is what is kept of one session: the usage records with one account and one session id, with the title, metadata and parent their requests sent. The numbers are worked out from the records; requests that only count tokens and requests that never reached an upstream are left out of them.
type Session struct {
	AccountID     string            `json:"account_id"                doc:"Id of the account the session's requests ran in."`
	ID            string            `json:"id"                        doc:"The session's id as the caller sent it, unique within the account."`
	ParentID      string            `json:"parent_id,omitempty"       doc:"Id of the session this one was started from, in the same account. It need not exist."`
	Title         string            `json:"title,omitempty"           doc:"The title the newest request that carried one sent; absent when none did or it was cleared."`
	Metadata      map[string]string `json:"metadata,omitempty"        doc:"The metadata the newest request that carried any sent; absent when none did or it was cleared."`
	FirstSeen     time.Time         `json:"first_seen"                doc:"Start of the session's earliest request still kept, refused and token-counting ones included."`
	LastSeen      time.Time         `json:"last_seen"                 doc:"Start of the session's latest request, refused and token-counting ones included."`
	Requests      int64             `json:"requests"                  doc:"Requests of the session, without token-counting ones and ones that never reached an upstream."`
	ErrorCount    int64             `json:"error_count"               doc:"Counted requests with status 400 or above."`
	Tokens        map[string]int64  `json:"tokens"                    doc:"Token sums by kind."`
	CacheHitShare *float64          `json:"cache_hit_share,omitempty" doc:"Cache reads divided by all prompt tokens (input, cache_read and cache_creation); absent when there are none."`
	CostNanos     int64             `json:"cost_nanos"                doc:"Cost of the priced requests, in nano-USD."`
	Unpriced      int64             `json:"unpriced"                  doc:"Counted requests with no cost, left out of cost_nanos."`
	Models        []string          `json:"models"                    doc:"Slugs of the models the counted requests used, sorted."`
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

// SessionOf builds one session from the events of a scan-style backend, nil when none of them is in it.
func SessionOf(events []Event, accountID, id string) (*Session, error) {
	var kept []Event
	for _, ev := range events {
		if ev.LaneAccountID == accountID && ev.SessionID == id {
			kept = append(kept, ev)
		}
	}
	entries := SessionEntries(kept)
	if len(entries) == 0 {
		return nil, nil
	}
	s := &Session{AccountID: accountID, ID: id, FirstSeen: kept[0].Timestamp, LastSeen: entries[0].LastSeen, Models: []string{}}
	tokens := sdkusage.Tokens{}
	for _, ev := range kept {
		if ev.Timestamp.Before(s.FirstSeen) {
			s.FirstSeen = ev.Timestamp
		}
		if ev.LogOnly() || ev.Source == sourceCount {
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
	e := entries[0]
	return s, s.SetStored(e.Title.Value, e.Metadata.Value, e.ParentID.Value)
}

// WithoutSessionFields clears the fields an event only carries to storage, so a backend that keeps whole events lists the same records as one that keeps the fields apart.
func WithoutSessionFields(events []Event) []Event {
	for i := range events {
		events[i].SessionParentID, events[i].SessionTitle, events[i].SessionMetadata = "", nil, nil
	}
	return events
}
