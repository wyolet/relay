package v1_test

import (
	"errors"
	"fmt"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// After a restart the calls that the stored history has as running are compared with the processes that are alive. One that is gone is reported as stopped, with all that is known of it.
func ExampleRunningCalls() {
	history := []v1.Item{
		&v1.FunctionCall{CallID: "c1", Name: "test", Arguments: "{}"},
		&v1.FunctionCall{CallID: "c2", Name: "deploy", Arguments: "{}"},
		&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress},
		&v1.FunctionCallOutput{CallID: "c2", Status: v1.StatusInProgress},
	}
	alive := map[string]bool{"c2": true}

	for _, call := range v1.RunningCalls(history) {
		if alive[call.CallID] {
			continue
		}
		history = append(history, &v1.FunctionCallOutput{
			CallID: call.CallID,
			Status: v1.StatusIncomplete,
			Output: "The process was gone after a restart.",
		})
	}

	for _, call := range v1.RunningCalls(history) {
		fmt.Println("still running:", call.CallID, call.Name)
	}
	// Output: still running: c2 deploy
}

// Validate finds what relay would refuse, before the request is sent.
func ExampleRequest_Validate() {
	req := &v1.Request{
		Model: v1.ModelRefs{"claude-sonnet-5-5"},
		Input: []v1.Item{
			&v1.FunctionCall{CallID: "c1", Name: "test", Arguments: "{}"},
			&v1.FunctionCall{CallID: "c2", Name: "lint", Arguments: "{}"},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress},
		},
	}
	var finding v1.HistoryFinding
	if err := req.Validate(); errors.As(err, &finding) {
		fmt.Println(finding.Rule, finding.CallID)
	}
	// Output: call_without_output c2
}
