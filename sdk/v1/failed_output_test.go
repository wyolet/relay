package v1

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestFailureAsText(t *testing.T) {
	const failed = "This tool call failed."
	image, anchor := &ImagePart{ImageURL: "https://example.com/a.png"}, &ItemCacheConfig{Anchor: true}
	for _, tc := range []struct {
		name      string
		out, want FunctionCallOutput
	}{
		{"text", FunctionCallOutput{Output: "exit 1", CacheConfig: anchor}, FunctionCallOutput{Output: failed + "\nexit 1", CacheConfig: anchor}},
		{"no output", FunctionCallOutput{}, FunctionCallOutput{Output: failed}},
		{"blank output", FunctionCallOutput{Output: " \n"}, FunctionCallOutput{Output: failed}},
		{"image alone", FunctionCallOutput{Content: []Part{image}},
			FunctionCallOutput{Output: failed, Content: []Part{&TextPart{Text: failed}, image}}},
		{"text around an image", FunctionCallOutput{Content: []Part{&TextPart{Text: "a"}, image, &TextPart{Text: "b"}}},
			FunctionCallOutput{Output: failed + "\nab", Content: []Part{&TextPart{Text: failed}, &TextPart{Text: "a"}, image, &TextPart{Text: "b"}}}},
		{"text beside an image", FunctionCallOutput{Output: "a", Content: []Part{image}},
			FunctionCallOutput{Output: failed + "\na", Content: []Part{&TextPart{Text: failed + "\na"}, image}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.out.CallID, tc.want.CallID = "c1", "c1"
			tc.out.Status = StatusFailed
			before := tc.out
			if diff := cmp.Diff(&tc.want, FailureAsText(&tc.out)); diff != "" {
				t.Errorf("output (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(before, tc.out); diff != "" {
				t.Errorf("the caller's output changed:\n%s", diff)
			}
		})
	}
}

func TestFailureAsText_LeavesOtherStatuses(t *testing.T) {
	for _, status := range []Status{"", StatusInProgress, StatusCompleted, StatusIncomplete} {
		out := &FunctionCallOutput{CallID: "c1", Status: status, Output: "a"}
		if got := FailureAsText(out); got != out || out.Output != "a" {
			t.Errorf("status %q: got %+v, want the output itself", status, got)
		}
	}
}
