package openai

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestResponsesUsesAsyncTools(t *testing.T) {
	for _, tc := range []struct {
		name, members string
		want          bool
	}{
		{"function tool", `"tools":[{"type":"function","name":"f"},{"type":"function","name":"g","async":true}]`, true},
		{"custom tool", `"tools":[{"async":true,"type":"custom","name":"patch"}]`, true},
		{"tool in a namespace", `"tools":[{"type":"namespace","name":"crm","tools":[{"type":"function","name":"f"},{"type":"custom","name":"g","async":true}]}]`, true},
		{"function call", `"input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c1","name":"f","arguments":"{}","async":true}]`, true},
		{"custom tool call", `"input":[{"type":"custom_tool_call","call_id":"c1","name":"patch","input":"x","async":true}]`, true},
		{"tool added in the input", `"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"function","name":"f","async":true}]}]`, true},
		{"tool in a namespace found by tool search", `"input":[{"type":"tool_search_output","tools":[{"type":"namespace","name":"crm","tools":[{"type":"function","name":"f","async":true}]}]}]`, true},
		{"async false", `"tools":[{"type":"function","name":"f","async":false},{"type":"namespace","tools":[{"type":"custom","name":"g","async":false}]}],"input":[{"type":"function_call","call_id":"c1","async":false}]`, false},
		{"no flag", `"tools":[{"type":"function","name":"f"}],"input":[{"type":"function_call","call_id":"c1"},{"type":"function_call_output","call_id":"c1","output":"ok"}]`, false},
		{"null", `"tools":[{"type":"function","name":"f","async":null}]`, false},
		{"parameter named async", `"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{"async":{"const":true}},"async":true}}]`, false},
		{"words of the feature in text", `"input":[{"role":"user","content":[{"type":"input_text","text":"\"async\":true","async":true}]}],"metadata":{"async":true}`, false},
		{"escaped key on a tool", `"input":"hi","tools":[{"type":"function","name":"f","\u0061sync":true}]`, true},
		{"escaped key on a call", `"input":[null,5,{"type":"function_call","call_id":"c1","\u0061sync":true}]`, true},
		{"escaped value", `"tools":[{"type":"f\u0075nction","name":"f","async":true}]`, true},
		{"escaped key, not async", `"input":[{"role":"user","c\u006fntent":"hi"}]`, false},
		{"members of other types", `"tools":{},"input":[null,5,"x",{"type":5,"async":true},{"tools":"x"},{"type":"function_call","async":"true"}]`, false},
		{"text input", `"input":"hi"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"m",` + tc.members + `}`)
			if !json.Valid(body) {
				t.Fatalf("the test's body is not JSON: %s", body)
			}
			if got := ResponsesUsesAsyncTools(body); got != tc.want {
				t.Errorf("ResponsesUsesAsyncTools = %v, want %v: %s", got, tc.want, body)
			}
		})
	}
	if ResponsesUsesAsyncTools([]byte(`{"tools":[`)) || ResponsesUsesAsyncTools([]byte(`null`)) {
		t.Error("a body that is not a JSON object uses async tools")
	}
}

func BenchmarkResponsesUsesAsyncTools(b *testing.B) {
	prose := strings.Repeat("the router picks a binding and selects a key. ", 40)
	var tools, input []string
	for i := range 20 {
		tools = append(tools, fmt.Sprintf(`{"type":"function","name":"tool_%d","description":%q,"parameters":{"type":"object"}}`, i, prose))
	}
	for i := range 100 {
		input = append(input,
			fmt.Sprintf(`{"type":"function_call","call_id":"c%d","name":"tool_1","arguments":"{}"}`, i),
			fmt.Sprintf(`{"type":"function_call_output","call_id":"c%d","output":%q}`, i, prose+prose))
	}
	body := []byte(`{"model":"m","tools":[` + strings.Join(tools, ",") + `],"input":[` + strings.Join(input, ",") + `]}`)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if ResponsesUsesAsyncTools(body) {
			b.Fatal("found async tools in a body without them")
		}
	}
}
