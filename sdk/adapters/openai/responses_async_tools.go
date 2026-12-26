package openai

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/wyolet/relay/sdk/internal/calltext"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// OpenAI's own form for calls that run in the background: async on every tool and every call, and any number of outputs for one call_id. https://developers.openai.com/api/docs/guides/async-tool-calling

// responsesStoppedText is the first line of the output of a call that was stopped. Changing it, like changing the text of responsesRunningText or of responsesOutputWithState, changes messages already sent and so breaks the upstream's prompt cache.
const responsesStoppedText = "This tool call was stopped before it finished."

// responsesAsyncOutputs returns req with its outputs in the order of polyfill.DirectOutputsFirst, each in the form of responsesOutputWithState. req is never modified.
func responsesAsyncOutputs(req *v1.Request) *v1.Request {
	changed := *polyfill.DirectOutputsFirst(req)
	changed.Input = slices.Clone(changed.Input)
	for i, it := range changed.Input {
		if out, ok := it.(*v1.FunctionCallOutput); ok {
			changed.Input[i] = responsesOutputWithState(out)
		}
	}
	return &changed
}

// responsesOutputWithState returns the output of a running or a stopped call as one without a status whose text says so first, because the wire has no field for it and the model would read it as the result. Any other output is returned as it is; v1.FailureAsText does the same for a failed one.
//
// canonical: RunningSeconds and SilentSeconds of a final output dropped — the call has ended, so they ask nothing of the model.
func responsesOutputWithState(out *v1.FunctionCallOutput) *v1.FunctionCallOutput {
	var state, before string
	switch out.Status {
	case v1.StatusInProgress:
		state, before = responsesRunningText(out), "\nOutput so far:\n"
	case v1.StatusIncomplete:
		state, before = responsesStoppedText, "\nOutput before that:\n"
	default:
		return out
	}
	text, media := calltext.Split(out)
	if text != "" {
		state += before + text
	}
	stated := *out
	stated.Status = ""
	calltext.Set(&stated, state, media)
	return &stated
}

func responsesRunningText(out *v1.FunctionCallOutput) string {
	text := out.CallID + " is still running"
	if out.RunningSeconds != nil {
		text = out.CallID + " has been running for " + calltext.Seconds(*out.RunningSeconds) + " and has not finished"
	}
	if out.SilentSeconds != nil {
		text += "; it last printed something " + calltext.Seconds(*out.SilentSeconds) + " ago"
	}
	return text + ". This is not its result: leave it running and do not start a second copy. Its result will come as another output of this call."
}

// responsesMarkToolsAsync sets async on the function and custom tools, the ones the caller runs.
func responsesMarkToolsAsync(tools ResponsesTools) error {
	for i, tool := range tools {
		switch t := tool.(type) {
		case *ResponsesFunctionTool:
			t.Async = true
		case *ResponsesRawTool:
			if t.Type != ResponsesToolTypeCustom {
				continue
			}
			var definition map[string]json.RawMessage
			if err := json.Unmarshal(t.Raw, &definition); err != nil {
				return fmt.Errorf("responses serialize_request: custom tool: %w", err)
			}
			definition["async"] = json.RawMessage("true")
			raw, err := json.Marshal(definition)
			if err != nil {
				return fmt.Errorf("responses serialize_request: custom tool: %w", err)
			}
			tools[i] = &ResponsesRawTool{Type: t.Type, Raw: raw}
		}
	}
	return nil
}

// responsesMarkCallAsync sets async on item when it is a call. Without it the API refuses a call that has no result yet.
func responsesMarkCallAsync(item ResponsesItem) {
	switch call := item.(type) {
	case *ResponsesFunctionCall:
		call.Async = true
	case *ResponsesCustomToolCall:
		call.Async = true
	}
}
