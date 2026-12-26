package v1

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func userSays(text string) *Message {
	return &Message{Role: RoleUser, Content: []Part{&TextPart{Text: text}}}
}

func modelSays(text string) *Message {
	return &Message{Role: RoleAssistant, Content: []Part{&OutputTextPart{Text: text}}}
}

func madeCall(id string) *FunctionCall {
	return &FunctionCall{CallID: id, Name: "shell", Arguments: `{"command":"` + id + `"}`}
}

func reported(id string, status Status, output string) *FunctionCallOutput {
	return &FunctionCallOutput{CallID: id, Status: status, Output: output}
}

func TestRunningCalls(t *testing.T) {
	seconds := 600
	progress := &FunctionCallOutput{CallID: "c1", Status: StatusInProgress, RunningSeconds: &seconds, Output: "120 of 228 done"}
	started := reported("c2", StatusInProgress, "")
	for _, tc := range []struct {
		name    string
		history []Item
		want    []RunningCall
	}{
		{name: "empty history"},
		{name: "nothing running", history: []Item{
			userSays("go"), madeCall("c1"), reported("c1", "", "ok"), madeCall("c2"), reported("c2", StatusInProgress, ""), reported("c2", StatusFailed, "exit 1"),
		}},
		{name: "several running, in the order they were made and with their last report",
			history: []Item{madeCall("c1"), madeCall("c2"), started, reported("c1", StatusInProgress, ""), modelSays("both run"), progress},
			want: []RunningCall{
				{CallID: "c1", Name: "shell", Arguments: `{"command":"c1"}`, LastReport: progress},
				{CallID: "c2", Name: "shell", Arguments: `{"command":"c2"}`, LastReport: started},
			}},
		{name: "finished out of order",
			history: []Item{madeCall("c1"), madeCall("c2"), madeCall("c3"), progress, started, reported("c3", StatusInProgress, ""), reported("c3", StatusCompleted, "ok"), reported("c1", StatusCompleted, "ok")},
			want:    []RunningCall{{CallID: "c2", Name: "shell", Arguments: `{"command":"c2"}`, LastReport: started}}},
		{name: "a call with no output yet is not running", history: []Item{madeCall("c1")}},
		{name: "a lost call reported as incomplete", history: []Item{madeCall("c1"), progress, reported("c1", StatusIncomplete, "")}},
		{name: "an output without its call", history: []Item{progress}},
		{name: "a later call with the same id replaces the earlier one", history: []Item{madeCall("c1"), progress, madeCall("c1"), reported("c1", "", "ok")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, RunningCalls(tc.history)); diff != "" {
				t.Errorf("RunningCalls (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCheckHistory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		history []Item
		want    []HistoryFinding
	}{
		{name: "empty history"},
		{name: "several running", history: []Item{
			userSays("go"), madeCall("c1"), madeCall("c2"), reported("c2", StatusInProgress, ""), userSays("how long?"), reported("c1", StatusInProgress, ""),
			modelSays("a while"), reported("c1", StatusInProgress, "half"),
		}},
		{name: "finished out of order", history: []Item{
			madeCall("c1"), madeCall("c2"), reported("c1", StatusInProgress, ""), reported("c2", StatusInProgress, ""),
			modelSays("both run"), reported("c2", StatusCompleted, "ok"), &Reasoning{}, reported("c1", StatusFailed, "exit 1"),
		}},
		{name: "text of the reply after its call", history: []Item{madeCall("c1"), modelSays("running it"), reported("c1", "", "ok")}},
		{name: "a lost call reported as incomplete", history: []Item{madeCall("c1"), reported("c1", StatusInProgress, ""), modelSays("it runs"), reported("c1", StatusIncomplete, "")}},
		{name: "an id used again by a later reply", history: []Item{madeCall("c1"), reported("c1", "", "ok"), madeCall("c1"), reported("c1", "", "ok")}},
		{name: "a call with no output yet", history: []Item{userSays("go"), madeCall("c1")},
			want: []HistoryFinding{{Rule: CallWithoutOutput, CallID: "c1", Index: 1}}},
		{name: "a call whose output comes after the next reply", history: []Item{madeCall("c1"), userSays("and?"), modelSays("wait"), reported("c1", StatusCompleted, "ok")},
			want: []HistoryFinding{{Rule: CallWithoutOutput, CallID: "c1", Index: 0}}},
		{name: "a system message does not answer a call", history: []Item{madeCall("c1"), &Message{Role: RoleSystem}, &Reasoning{}},
			want: []HistoryFinding{{Rule: CallWithoutOutput, CallID: "c1", Index: 0}}},
		{name: "progress after a final output", history: []Item{madeCall("c1"), reported("c1", StatusIncomplete, ""), reported("c1", StatusInProgress, "half"), reported("c1", StatusCompleted, "ok")},
			want: []HistoryFinding{{Rule: OutputAfterFinal, CallID: "c1", Index: 2}, {Rule: OutputAfterFinal, CallID: "c1", Index: 3}}},
		{name: "a second output after one without a status", history: []Item{madeCall("c1"), reported("c1", "", "ok"), modelSays("done"), reported("c1", "", "ok")},
			want: []HistoryFinding{{Rule: OutputAfterFinal, CallID: "c1", Index: 3}}},
		{name: "an output before its call", history: []Item{reported("c1", StatusInProgress, ""), madeCall("c1"), reported("c1", StatusCompleted, "ok")},
			want: []HistoryFinding{{Rule: OutputWithoutCall, CallID: "c1", Index: 0}}},
		{name: "all three, by position", history: []Item{madeCall("c1"), madeCall("c2"), reported("c2", "", "ok"), reported("c3", StatusFailed, ""), reported("c2", "", "ok"), modelSays("done")},
			want: []HistoryFinding{{Rule: CallWithoutOutput, CallID: "c1", Index: 0}, {Rule: OutputWithoutCall, CallID: "c3", Index: 3}, {Rule: OutputAfterFinal, CallID: "c2", Index: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, CheckHistory(tc.history)); diff != "" {
				t.Errorf("CheckHistory (-want +got):\n%s", diff)
			}
		})
	}
}

// Only a request that uses statuses or sets async_tools has its history checked.
func TestRequest_ValidateHistory(t *testing.T) {
	config := func(form AsyncTools) *RequestConfig {
		return &RequestConfig{Translation: &TranslationConfig{AsyncTools: form}}
	}
	missing := []Item{madeCall("c1"), modelSays("done")}
	for _, tc := range []struct {
		name string
		req  Request
		want string
	}{
		{name: "no status, no async_tools", req: Request{Input: missing, RequestConfig: config("")}},
		{name: "async_tools set", req: Request{Input: missing, RequestConfig: config(AsyncToolsAuto)},
			want: `input[0]: the function_call with call_id "c1" has no output in the turn after it`},
		{name: "a status on another call", req: Request{Input: append(missing[:2:2], madeCall("c2"), reported("c2", StatusInProgress, ""))},
			want: `input[0]: the function_call with call_id "c1" has no output in the turn after it`},
		{name: "output after a final one", req: Request{Input: []Item{madeCall("c1"), reported("c1", "", "ok"), reported("c1", StatusCompleted, "ok")}},
			want: `input[2]: the function_call with call_id "c1" already has a final output`},
		{name: "output without its call", req: Request{Input: []Item{reported("c1", StatusCompleted, "ok")}},
			want: `input[0]: no function_call with call_id "c1" comes before this output`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.Validate()
			wantErr(t, err, tc.want)
			if tc.want == "" {
				return
			}
			finding, ok := errors.AsType[HistoryFinding](err)
			if !ok || finding != CheckHistory(tc.req.Input)[0] {
				t.Errorf("Validate() = %#v, want the first finding of CheckHistory", err)
			}
		})
	}
}
