package usage

import (
	"errors"
	"fmt"
	"time"
)

// ErrSessionEraseUnsupported is returned by a backend that keeps titles and metadata on its usage records and cannot take them off again.
var ErrSessionEraseUnsupported = errors.New("usage: backend cannot erase session titles and metadata")

// ErrEmptySessionErase refuses an erase without a selection, which would reach every session.
var ErrEmptySessionErase = errors.New("usage: a session erase needs a project or a principal")

// SessionErase clears the title and metadata of every session that has a kept record of the project and the principal; at least one is set. At is the start time the cleared values are stored with, so a request that started earlier cannot bring its own back.
type SessionErase struct {
	ProjectID   string
	PrincipalID string
	At          time.Time
}

// Records selects the usage records whose sessions e reaches.
func (e SessionErase) Records() (EventQuery, error) {
	var q EventQuery
	if e.ProjectID != "" {
		q.ProjectID = []string{e.ProjectID}
	}
	if e.PrincipalID != "" {
		q.PrincipalID = []string{e.PrincipalID}
	}
	if e.ProjectID == "" && e.PrincipalID == "" {
		return q, ErrEmptySessionErase
	}
	return q, nil
}

// RefuseSessionErase answers EraseSessions for a scan-style backend over all its events: ErrSessionEraseUnsupported with the number of reached sessions that still have a title or metadata on a record, nil when none has.
func RefuseSessionErase(events []Event, e SessionErase) error {
	q, err := e.Records()
	if err != nil {
		return err
	}
	type key struct{ account, id string }
	reached := map[key]bool{}
	for _, ev := range FilterEvents(events, q) {
		if ev.LaneAccountID != "" && ev.SessionID != "" {
			reached[key{ev.LaneAccountID, ev.SessionID}] = true
		}
	}
	left := map[key]bool{}
	for _, ev := range events {
		k := key{ev.LaneAccountID, ev.SessionID}
		titled := ev.SessionTitle != nil && *ev.SessionTitle != ""
		if reached[k] && (titled || len(ev.SessionMetadata) > 0) {
			left[k] = true
		}
	}
	if len(left) == 0 {
		return nil
	}
	return fmt.Errorf("%w: still stored for %d sessions", ErrSessionEraseUnsupported, len(left))
}
