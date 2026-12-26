package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

var nativeAsync = v1.WireRules{AsyncToolsNative: true}

func user(text string) *v1.Message {
	return &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: text}}}
}

func said(text string) *v1.Message {
	return &v1.Message{Role: v1.RoleAssistant, Content: []v1.Part{&v1.OutputTextPart{Text: text}}}
}

func shellCall(id string) *v1.FunctionCall {
	return &v1.FunctionCall{CallID: id, Name: "shell", Arguments: "{}"}
}

// sentNative returns the messages and the tools of the body req gets in Anthropic's own form.
func sentNative(t *testing.T, req *v1.Request) (messages, tools string) {
	t.Helper()
	before, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := AnthropicTranslator{}.SerializeRequestWithRules(req, nativeAsync)
	if err != nil {
		t.Fatal(err)
	}
	if after, err := json.Marshal(req); err != nil || string(after) != string(before) {
		t.Errorf("the request changed (%v)\n from %s\n to   %s", err, before, after)
	}
	var sent struct{ Messages, Tools json.RawMessage }
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	return string(sent.Messages), string(sent.Tools)
}

func wantJSON(t *testing.T, label, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("%s: %v in %s", label, err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(w, g); diff != "" {
		t.Errorf("%s (-want +got):\n%s", label, diff)
	}
}

// Each result says what became of its call in Anthropic's own field, with the text the documentation asks for, and never beside is_error.
func TestSerializeRequest_AsyncToolsNative_Results(t *testing.T) {
	ran, silent := 600, 240
	image := &v1.ImagePart{ImageURL: "https://example.com/a.png"}
	const imageBlock = `{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}`
	started := &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress}
	for _, tc := range []struct {
		name string
		out  v1.FunctionCallOutput
		// first is set for the first output of the call; else started and a reply come before it.
		first bool
		want  string
	}{
		{"started", v1.FunctionCallOutput{Status: v1.StatusInProgress}, true, `"content":"c1 is still running.","status":"running"`},
		{"progress", v1.FunctionCallOutput{Status: v1.StatusInProgress, RunningSeconds: &ran, SilentSeconds: &silent, Output: "120 of 228"}, false,
			`"content":"c1 has been running for 10 minutes and has not finished; it last printed something 4 minutes ago.\nOutput so far:\n120 of 228","status":"running"`},
		{"progress with an image", v1.FunctionCallOutput{Status: v1.StatusInProgress, Content: []v1.Part{&v1.TextPart{Text: "half"}, image}}, false,
			`"content":[{"type":"text","text":"c1 is still running.\nOutput so far:\nhalf"},` + imageBlock + `],"status":"running"`},
		{"completed", v1.FunctionCallOutput{Status: v1.StatusCompleted, RunningSeconds: &ran, Output: "ok"}, false, `"content":"ok","status":"completed"`},
		{"completed at once", v1.FunctionCallOutput{Status: v1.StatusCompleted}, true, `"content":"","status":"completed"`},
		{"completed late without output", v1.FunctionCallOutput{Status: v1.StatusCompleted}, false, `"content":"c1 has finished.","status":"completed"`},
		{"no status", v1.FunctionCallOutput{Output: "ok"}, true, `"content":"ok"`},
		{"failed", v1.FunctionCallOutput{Status: v1.StatusFailed, Output: "exit 1"}, false, `"content":"exit 1","status":"failed"`},
		{"failed without output", v1.FunctionCallOutput{Status: v1.StatusFailed}, true, `"content":"This tool call failed.","status":"failed"`},
		{"failed with an image", v1.FunctionCallOutput{Status: v1.StatusFailed, Content: []v1.Part{&v1.TextPart{Text: "exit 1"}, image}}, false,
			`"content":[{"type":"text","text":"This tool call failed."},{"type":"text","text":"exit 1"},` + imageBlock + `]`},
		{"stopped", v1.FunctionCallOutput{Status: v1.StatusIncomplete, Output: "half"}, false,
			`"content":"c1:\nhalf\nThis tool call was stopped before it finished. Its outcome is unknown.","status":"failed"`},
		{"stopped without output", v1.FunctionCallOutput{Status: v1.StatusIncomplete}, true,
			`"content":"c1: This tool call was stopped before it finished. Its outcome is unknown.","status":"failed"`},
		{"stopped with an image", v1.FunctionCallOutput{Status: v1.StatusIncomplete, Content: []v1.Part{image}}, false,
			`"content":[{"type":"text","text":"c1: This tool call was stopped before it finished. Its outcome is unknown."},` + imageBlock + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := []v1.Item{user("go"), shellCall("c1")}
			if !tc.first {
				input = append(input, started, said("It runs."))
			}
			tc.out.CallID = "c1"
			messages, _ := sentNative(t, &v1.Request{Model: v1.ModelRefs{"claude-opus-5"}, Input: append(input, &tc.out)})
			var sent []json.RawMessage
			if err := json.Unmarshal([]byte(messages), &sent); err != nil {
				t.Fatal(err)
			}
			wantJSON(t, "last message", string(sent[len(sent)-1]), `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1",`+tc.want+`}]}`)
		})
	}
}

// Anthropic takes nothing before a result, so all results of a harness turn come before its messages, the direct ones first.
func TestSerializeRequest_AsyncToolsNative_ResultsBeforeText(t *testing.T) {
	messages, _ := sentNative(t, &v1.Request{Model: v1.ModelRefs{"claude-opus-5"}, Input: []v1.Item{
		user("go"), shellCall("c1"), &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress},
		said("It runs."), shellCall("c2"),
		user("and?"),
		&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Output: "late"},
		&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "be brief"}}},
		&v1.FunctionCallOutput{CallID: "c2", Output: "direct"},
	}})
	wantJSON(t, "messages", messages, `[
		{"role":"user","content":"go"},
		{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"shell","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"c1 is still running.","status":"running"}]},
		{"role":"assistant","content":[{"type":"text","text":"It runs."},{"type":"tool_use","id":"c2","name":"shell","input":{}}]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"c2","content":"direct"},
			{"type":"tool_result","tool_use_id":"c1","content":"late","status":"completed"}]},
		{"role":"user","content":"and?"},
		{"role":"user","content":`+quoted(t, v1.WrapSystemMarker("be brief"))+`}]`)
}

func quoted(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The wait tool stands first and unchanged whatever else the request says about tools; a request without tools gets none.
func TestSerializeRequest_AsyncToolsNative_WaitTool(t *testing.T) {
	const wait = `{"type":"wait_20261101","name":"wait"}`
	shell := &v1.FunctionTool{Name: "shell", Parameters: json.RawMessage(`{"type":"object"}`)}
	read := &v1.FunctionTool{Name: "read", Parameters: json.RawMessage(`{"type":"object"}`)}
	for _, tc := range []struct {
		name  string
		tools *v1.ToolsConfig
		cache *v1.CacheConfig
		want  string
	}{
		{"one tool", &v1.ToolsConfig{Definitions: v1.Tools{shell}}, nil, `[` + wait + `,{"name":"shell","input_schema":{"type":"object"}}]`},
		{"another tool added", &v1.ToolsConfig{Definitions: v1.Tools{shell, read}}, nil,
			`[` + wait + `,{"name":"shell","input_schema":{"type":"object"}},{"name":"read","input_schema":{"type":"object"}}]`},
		{"one allowed", &v1.ToolsConfig{Definitions: v1.Tools{shell, read}, Choice: &v1.ToolChoice{Mode: "auto", Allowed: []string{"read"}}}, nil,
			`[` + wait + `,{"name":"read","input_schema":{"type":"object"}}]`},
		{"cached tools", &v1.ToolsConfig{Definitions: v1.Tools{shell}}, &v1.CacheConfig{Tools: true},
			`[` + wait + `,{"name":"shell","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}]`},
		{"no tools", nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, tools := sentNative(t, &v1.Request{Model: v1.ModelRefs{"claude-opus-5"}, Input: []v1.Item{user("go")}, Tools: tc.tools, CacheConfig: tc.cache})
			if tc.want == "" {
				if tools != "" {
					t.Errorf("tools %s, want none", tools)
				}
				return
			}
			wantJSON(t, "tools", tools, tc.want)
			if !strings.HasPrefix(tools, `[`+wait) {
				t.Errorf("tools %s do not start with %s", tools, wait)
			}
		})
	}
}

// The API takes a system message only before a reply or at the end, and a reply that only waited is not sent.
func TestSerializeRequest_AsyncToolsNative_SystemBeforeAUserMessage(t *testing.T) {
	const wrapped = `{"role":"user","content":"<system>\nrule\n</system>"}`
	rule := &v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "rule"}}}
	for _, tc := range []struct {
		name  string
		after []v1.Item
		want  string
	}{
		{"at the end", []v1.Item{rule}, `{"role":"system","content":"rule"}`},
		{"before a reply", []v1.Item{rule, said("ok")}, `{"role":"system","content":"rule"},{"role":"assistant","content":"ok"}`},
		{"before a user message", []v1.Item{rule, user("go")}, wrapped + `,{"role":"user","content":"go"}`},
		{"two of them", []v1.Item{rule, rule, user("go")}, wrapped + `,` + wrapped + `,{"role":"user","content":"go"}`},
		{"after a reply with thinking only", []v1.Item{rule, &v1.Reasoning{ProviderData: json.RawMessage(`{"type":"thinking","thinking":"","signature":"s"}`)}, user("go")}, wrapped + `,{"role":"user","content":"go"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := AnthropicTranslator{}.SerializeRequestWithRules(&v1.Request{Model: v1.ModelRefs{"claude-opus-5"}, Input: append([]v1.Item{user("hi")}, tc.after...)}, v1.WireRules{AsyncToolsNative: true, SystemInPlace: true})
			if err != nil {
				t.Fatal(err)
			}
			var sent struct{ Messages json.RawMessage }
			if err := json.Unmarshal(body, &sent); err != nil {
				t.Fatal(err)
			}
			wantJSON(t, "messages", string(sent.Messages), `[{"role":"user","content":"hi"},`+tc.want+`]`)
		})
	}
}
