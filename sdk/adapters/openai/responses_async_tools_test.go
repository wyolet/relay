package openai

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// Every function tool and every call goes out with async, a custom tool too, and an output says what the wire has no field for. A hosted tool takes no flag.
func TestResponsesSerializeRequest_AsyncToolsNative(t *testing.T) {
	running, silent := 600, 240
	req := &v1.Request{
		Model: v1.ModelRefs{"gpt-6-astra"},
		Tools: &v1.ToolsConfig{Definitions: []v1.Tool{
			&v1.FunctionTool{Name: "shell", Parameters: json.RawMessage(`{"type":"object"}`)},
			&v1.FunctionTool{Name: "patch", ProviderData: json.RawMessage(`{"type":"custom","name":"patch","format":{"type":"text"}}`)},
			&v1.MCPTool{Name: "docs", ServerURL: "https://mcp.example"},
		}},
		Input: []v1.Item{
			&v1.FunctionCall{CallID: "c1", Name: "shell", Arguments: "{}"},
			&v1.FunctionCall{CallID: "c2", Name: "patch", Arguments: `{"input":"x"}`},
			&v1.FunctionCall{CallID: "c3", Name: "shell", Arguments: "{}"},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress},
			&v1.FunctionCallOutput{CallID: "c2", Status: v1.StatusInProgress, Output: "half"},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress, RunningSeconds: &running, SilentSeconds: &silent,
				Content: []v1.Part{&v1.TextPart{Text: "120 of 228"}, &v1.ImagePart{ImageURL: "https://example.com/a.png"}}},
			&v1.FunctionCallOutput{CallID: "c3", Status: v1.StatusFailed, Output: "exit 1"},
			&v1.FunctionCallOutput{CallID: "c2", Status: v1.StatusIncomplete, Output: "half"},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, RunningSeconds: &running, Output: "ok"},
		},
	}
	before, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	body, err := ResponsesTranslator{}.SerializeRequestWithRules(req, v1.WireRules{AsyncToolsNative: true})
	if err != nil {
		t.Fatal(err)
	}

	const rest = " This is not its result: leave it running and do not start a second copy. Its result will come as another output of this call."
	respJSONEq(t, body, `{"model":"gpt-6-astra","store":false,"include":["reasoning.encrypted_content"],
		"tools":[
			{"type":"function","name":"shell","parameters":{"type":"object"},"async":true},
			{"type":"custom","name":"patch","format":{"type":"text"},"async":true},
			{"type":"mcp","server_label":"docs","server_url":"https://mcp.example"}],
		"input":[
			{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}","async":true},
			{"type":"custom_tool_call","call_id":"c2","name":"patch","input":"x","async":true},
			{"type":"function_call","call_id":"c3","name":"shell","arguments":"{}","async":true},
			{"type":"function_call_output","call_id":"c1","output":"c1 is still running.`+rest+`"},
			{"type":"custom_tool_call_output","call_id":"c2","output":"c2 is still running.`+rest+`\nOutput so far:\nhalf"},
			{"type":"function_call_output","call_id":"c3","output":"This tool call failed.\nexit 1"},
			{"type":"function_call_output","call_id":"c1","output":[
				{"type":"input_text","text":"c1 has been running for 10 minutes and has not finished; it last printed something 4 minutes ago.`+rest+`\nOutput so far:\n120 of 228"},
				{"type":"input_image","image_url":"https://example.com/a.png"}]},
			{"type":"custom_tool_call_output","call_id":"c2","output":"This tool call was stopped before it finished.\nOutput before that:\nhalf"},
			{"type":"function_call_output","call_id":"c1","output":"ok"}]}`)
	if after, err := json.Marshal(req); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the request changed (%v)\n from %s\n to   %s", err, before, after)
	}
}

// A custom tool's result keeps the text and the images of its content parts, in the native form and without it.
func TestResponsesSerializeRequest_CustomToolResultOfParts(t *testing.T) {
	req := &v1.Request{
		Model: v1.ModelRefs{"gpt-6-astra"},
		Tools: &v1.ToolsConfig{Definitions: []v1.Tool{&v1.FunctionTool{Name: "patch", ProviderData: json.RawMessage(`{"type":"custom","name":"patch"}`)}}},
		Input: []v1.Item{
			&v1.FunctionCall{CallID: "c1", Name: "patch", Arguments: `{"input":"x"}`},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Content: []v1.Part{&v1.TextPart{Text: "done"}, &v1.ImagePart{ImageURL: "https://example.com/a.png"}}},
		},
	}
	for name, rules := range map[string]v1.WireRules{"native": {AsyncToolsNative: true}, "plain": {}} {
		body, err := ResponsesTranslator{}.SerializeRequestWithRules(req, rules)
		if err != nil {
			t.Fatal(err)
		}
		var sent struct{ Input []json.RawMessage }
		if err := json.Unmarshal(body, &sent); err != nil || len(sent.Input) != 2 {
			t.Fatalf("%s: body %s (%v), want two items", name, body, err)
		}
		respJSONEq(t, sent.Input[1], `{"type":"custom_tool_call_output","call_id":"c1","output":[
			{"type":"input_text","text":"done"},{"type":"input_image","image_url":"https://example.com/a.png"}]}`)
	}
}

func TestSerializeRequestWithRules_RefusesARuleTheShapeCannotApply(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}}
	for name, tc := range map[string]struct {
		t     v1.WireRulesSerializer
		rules v1.WireRules
	}{
		"native async tools on Chat Completions": {CCTranslator{}, v1.WireRules{AsyncToolsNative: true}},
		"a reasoning field on Responses":         {ResponsesTranslator{}, v1.WireRules{ReasoningField: "reasoning"}},
		"a system message in place on Responses": {ResponsesTranslator{}, v1.WireRules{SystemInPlace: true}},
	} {
		if body, err := tc.t.SerializeRequestWithRules(req, tc.rules); err == nil {
			t.Errorf("%s: sent %s, want an error", name, body)
		}
	}
}
