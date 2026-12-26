package v1

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRequest_AsyncToolsRoundTrip(t *testing.T) {
	running, silent, zero := 600, 240, 0
	for _, form := range []AsyncTools{"", AsyncToolsAuto, AsyncToolsNative, AsyncToolsFallback} {
		req := &Request{
			Model:         ModelRefs{"m"},
			RequestConfig: &RequestConfig{Translation: &TranslationConfig{AsyncTools: form}},
			Input: []Item{
				madeCall("c1"), madeCall("c2"), madeCall("c3"), madeCall("c4"),
				&FunctionCallOutput{CallID: "c1", Status: StatusInProgress, RunningSeconds: &running, SilentSeconds: &silent, Output: "120 of 228 done"},
				&FunctionCallOutput{CallID: "c1", Status: StatusInProgress, RunningSeconds: &zero, SilentSeconds: &zero},
				&FunctionCallOutput{CallID: "c1", Status: StatusCompleted, Output: "ok"},
				&FunctionCallOutput{CallID: "c2", Status: StatusFailed, Output: "exit 1"},
				&FunctionCallOutput{CallID: "c3", Status: StatusIncomplete},
				&FunctionCallOutput{CallID: "c4", Output: "4 C"},
			},
		}
		wire, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		back, err := Parse(wire)
		if err != nil {
			t.Fatalf("async_tools %q: %v", form, err)
		}
		if diff := cmp.Diff(req, back); diff != "" {
			t.Errorf("async_tools %q: Parse(Marshal(req)) (-want +got):\n%s", form, diff)
		}
	}
}

func TestFunctionCallOutput_MarshalStatus(t *testing.T) {
	running, silent := 600, 0
	wantJSON(t, &FunctionCallOutput{CallID: "c1", Status: StatusInProgress, RunningSeconds: &running, SilentSeconds: &silent, Output: "120 of 228 done"},
		`{"type":"function_call_output","call_id":"c1","status":"in_progress","running_seconds":600,"silent_seconds":0,"output":"120 of 228 done"}`)
}

func TestRequest_Validate(t *testing.T) {
	minus := -1
	for _, tc := range []struct {
		name string
		req  Request
		want string
	}{
		{name: "nothing set"},
		{name: "empty request_config", req: Request{RequestConfig: &RequestConfig{}}},
		{name: "unknown async_tools", req: Request{RequestConfig: &RequestConfig{Translation: &TranslationConfig{AsyncTools: "text"}}},
			want: `request_config.translation.async_tools: "text" is not one of auto, native, fallback`},
		{name: "unknown status", req: Request{Input: []Item{&Message{Role: RoleUser}, &FunctionCallOutput{CallID: "c1", Status: "done"}}},
			want: `input[1].status: "done" is not one of in_progress, completed, failed, incomplete`},
		{name: "negative running_seconds", req: Request{Input: []Item{&FunctionCallOutput{CallID: "c1", RunningSeconds: &minus}}},
			want: "input[0].running_seconds: -1 is negative"},
		{name: "negative silent_seconds", req: Request{Input: []Item{&FunctionCallOutput{CallID: "c1", SilentSeconds: &minus}}},
			want: "input[0].silent_seconds: -1 is negative"},
	} {
		t.Run(tc.name, func(t *testing.T) { wantErr(t, tc.req.Validate(), tc.want) })
	}
}
