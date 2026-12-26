package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	maxRunningCalls       = 100
	maxRunningCallIDBytes = 1024
)

// RunningCall is a tool call its harness reported as running, without its name, arguments or output.
type RunningCall struct {
	CallID         string    `json:"call_id"                   doc:"The call's id."`
	Status         v1.Status `json:"status"                    enum:"in_progress" doc:"Always in_progress."`
	RunningSeconds *int      `json:"running_seconds,omitempty" doc:"How long the call had run when it was reported, in seconds; absent when the harness did not say."`
	SilentSeconds  *int      `json:"silent_seconds,omitempty"  doc:"How long before the report the call last printed something, in seconds; absent when the harness did not say."`
}

// RunningCallsOf returns the calls of a request's history that are running, in the order they were made and never nil: the latest 100. A call whose id is longer than 1024 bytes is left out, so a record stays small.
func RunningCallsOf(history []v1.Item) []RunningCall {
	calls := []RunningCall{}
	for _, c := range v1.RunningCalls(history) {
		if len(c.CallID) > maxRunningCallIDBytes {
			continue
		}
		calls = append(calls, RunningCall{
			CallID:         c.CallID,
			Status:         c.LastReport.Status,
			RunningSeconds: c.LastReport.RunningSeconds,
			SilentSeconds:  c.LastReport.SilentSeconds,
		})
	}
	return calls[max(0, len(calls)-maxRunningCalls):]
}

// EncodeRunningCalls returns an event's RunningCalls as a store with columns keeps them: a JSON array, "" for nil.
func EncodeRunningCalls(calls []RunningCall) string {
	if calls == nil {
		return ""
	}
	encoded, _ := json.Marshal(calls) // strings and numbers always encode
	return string(encoded)
}

// DecodeRunningCalls reverses EncodeRunningCalls.
func DecodeRunningCalls(stored string) ([]RunningCall, error) {
	if stored == "" {
		return nil, nil
	}
	var calls []RunningCall
	if err := json.Unmarshal([]byte(stored), &calls); err != nil {
		return nil, fmt.Errorf("usage: stored running calls: %w", err)
	}
	return calls, nil
}

// NewestRunningCalls evaluates Reader.RunningCalls over the events of a scan-style backend.
func NewestRunningCalls(events []Event, q EventQuery) []RunningCall {
	telling := slices.DeleteFunc(FilterEvents(events, q), func(ev Event) bool { return ev.RunningCalls == nil })
	newest := SortAndLimit(telling, EventQuery{Limit: 1})
	if len(newest) == 0 {
		return nil
	}
	return newest[0].RunningCalls
}

// ReadRunningCalls returns the calls that were running in the newest canonical request of the account's session among those matching q, empty when none was or there is no such request.
func ReadRunningCalls(ctx context.Context, r Reader, accountID, id string, q EventQuery) ([]RunningCall, error) {
	q.LaneAccountID, q.SessionID = []string{accountID}, []string{id}
	calls, err := r.RunningCalls(ctx, q)
	if err != nil {
		return nil, err
	}
	if calls == nil {
		calls = []RunningCall{}
	}
	return calls, nil
}
