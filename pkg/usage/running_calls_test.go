package usage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// reported is a call and one output of it with status.
func reported(id string, status v1.Status) []v1.Item {
	return []v1.Item{
		&v1.FunctionCall{CallID: id, Name: "shell", Arguments: `{"command":"make test"}`},
		&v1.FunctionCallOutput{CallID: id, Status: status, Output: "secret"},
	}
}

func TestRunningCallsOf(t *testing.T) {
	timed := append(reported("done", v1.StatusCompleted), &v1.FunctionCall{CallID: "c1", Name: "shell"},
		&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress, RunningSeconds: new(600), SilentSeconds: new(0), Output: "secret"})
	var many []v1.Item
	var last100 []RunningCall
	for i := range 101 {
		id := fmt.Sprintf("c%d", i)
		many = append(many, reported(id, v1.StatusInProgress)...)
		if i > 0 {
			last100 = append(last100, RunningCall{CallID: id, Status: "in_progress"})
		}
	}
	for _, tc := range []struct {
		name    string
		history []v1.Item
		want    []RunningCall
	}{
		{"one finished, one running", timed, []RunningCall{{CallID: "c1", Status: "in_progress", RunningSeconds: new(600), SilentSeconds: new(0)}}},
		{"finished later", append(timed[:len(timed):len(timed)], &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted}), []RunningCall{}},
		{"no calls", nil, []RunningCall{}},
		{"101 running", many, last100},
		{"an id over 1024 bytes", append(reported(strings.Repeat("x", 1025), v1.StatusInProgress), reported("c2", v1.StatusInProgress)...), []RunningCall{{CallID: "c2", Status: "in_progress"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, RunningCallsOf(tc.history)); diff != "" {
				t.Errorf("running calls (-want +got):\n%s", diff)
			}
		})
	}
}
