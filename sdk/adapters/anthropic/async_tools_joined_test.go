package anthropic

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// answerFirst is the shipped wording, held literally: a changed word changes messages already sent.
const answerFirst = "Note from the program that runs your tools, not from the user: answer the user's message above in text first, even if you can only say that the work is still running. Do not call wait in that response."

func report(status v1.Status, output string) *v1.FunctionCallOutput {
	return &v1.FunctionCallOutput{CallID: "c1", Status: status, Output: output}
}

func thought() *v1.Reasoning {
	return &v1.Reasoning{ProviderData: json.RawMessage(`{"type":"thinking","thinking":"hm","signature":"s"}`)}
}

func asyncRequest(input ...v1.Item) *v1.Request {
	return &v1.Request{Model: v1.ModelRefs{"claude-opus-5"}, Input: input, Tools: &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{Name: "shell", Parameters: json.RawMessage(`{"type":"object"}`)}}}}
}

// Anthropic refuses two results of one call without a reply between them. A turn that only waited leaves nothing in the history, one that only thought leaves its reasoning.
func TestSerializeRequest_AsyncToolsNative_JoinsResults(t *testing.T) {
	image := &v1.ImagePart{ImageURL: "https://example.com/a.png"}
	const imageBlock = `{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}`
	withImage := func(status v1.Status, text string) *v1.FunctionCallOutput {
		return &v1.FunctionCallOutput{CallID: "c1", Status: status, Content: []v1.Part{&v1.TextPart{Text: text}, image}}
	}
	seconds := func(running int, output string) *v1.FunctionCallOutput {
		out := report(v1.StatusInProgress, output)
		out.RunningSeconds = &running
		return out
	}
	started := report(v1.StatusInProgress, "")
	for _, tc := range []struct {
		name string
		// late says that a result and a visible reply come before the outputs.
		late    bool
		outputs []*v1.FunctionCallOutput
		want    string
	}{
		{"started, final", false, []*v1.FunctionCallOutput{started, report(v1.StatusCompleted, "ok")}, `"content":"ok","status":"completed"`},
		{"started, final without a status", false, []*v1.FunctionCallOutput{started, report("", "ok")}, `"content":"ok"`},
		{"started with output, final", false, []*v1.FunctionCallOutput{report(v1.StatusInProgress, "job 7"), report(v1.StatusCompleted, "ok")}, `"content":"job 7\nok","status":"completed"`},
		{"started, progress", false, []*v1.FunctionCallOutput{started, seconds(60, "half")}, `"content":"c1 has been running for 1 minute and has not finished.\nOutput so far:\nhalf","status":"running"`},
		{"started, progress, final", false, []*v1.FunctionCallOutput{started, seconds(60, "half"), report(v1.StatusFailed, "exit 1")}, `"content":"half\nexit 1","status":"failed"`},
		{"progress, progress", true, []*v1.FunctionCallOutput{seconds(60, "one\n"), seconds(120, "two")}, `"content":"c1 has been running for 2 minutes and has not finished.\nOutput so far:\none\ntwo","status":"running"`},
		{"progress, progress without output", true, []*v1.FunctionCallOutput{seconds(60, "one"), seconds(120, "")}, `"content":"c1 has been running for 2 minutes and has not finished.\nOutput so far:\none","status":"running"`},
		{"progress, final", true, []*v1.FunctionCallOutput{seconds(60, "half"), report(v1.StatusCompleted, "ok")}, `"content":"half\nok","status":"completed"`},
		{"progress, failed without output", true, []*v1.FunctionCallOutput{seconds(60, "half"), report(v1.StatusFailed, "")}, `"content":"half","status":"failed"`},
		{"progress, stopped", true, []*v1.FunctionCallOutput{seconds(60, "half"), report(v1.StatusIncomplete, "more")}, `"content":"c1:\nhalf\nmore\nThis tool call was stopped before it finished. Its outcome is unknown.","status":"failed"`},
		{"progress, final, both without output", true, []*v1.FunctionCallOutput{started, report(v1.StatusCompleted, "")}, `"content":"c1 has finished.","status":"completed"`},
		{"progress with an image, final with one", true, []*v1.FunctionCallOutput{withImage(v1.StatusInProgress, "half"), withImage(v1.StatusCompleted, "ok")}, `"content":[{"type":"text","text":"half\nok"},` + imageBlock + `,` + imageBlock + `],"status":"completed"`},
	} {
		for between, reply := range map[string][]v1.Item{"nothing or a wait": nil, "reasoning": {thought()}} {
			t.Run(tc.name+", "+between+" between", func(t *testing.T) {
				input := []v1.Item{user("go"), shellCall("c1")}
				if tc.late {
					input = append(input, started, said("It runs."))
				}
				for i, out := range tc.outputs {
					if i > 0 {
						input = append(input, reply...)
					}
					input = append(input, out)
				}
				messages, _ := sentNative(t, asyncRequest(input...))
				var sent []json.RawMessage
				if err := json.Unmarshal([]byte(messages), &sent); err != nil {
					t.Fatal(err)
				}
				wantJSON(t, "last message", string(sent[len(sent)-1]), `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1",`+tc.want+`}]}`)
				if want := map[bool]int{false: 3, true: 5}[tc.late]; len(sent) != want {
					t.Errorf("%d messages, want %d: %s", len(sent), want, messages)
				}
			})
		}
	}
}

// A joined result keeps the place of the call's first one, apart from other calls and from results before a visible reply.
func TestSerializeRequest_AsyncToolsNative_JoinsOnlyWithinATurn(t *testing.T) {
	other := &v1.FunctionCallOutput{CallID: "c2", Status: v1.StatusCompleted, Output: "other"}
	messages, _ := sentNative(t, asyncRequest(
		user("go"), shellCall("c1"), shellCall("c2"),
		report(v1.StatusInProgress, ""), other, said("One is done."),
		report(v1.StatusInProgress, "a"), said("a"),
		report(v1.StatusInProgress, "b"), report(v1.StatusCompleted, "c"),
	))
	wantJSON(t, "messages", messages, `[
		{"role":"user","content":"go"},
		{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"shell","input":{}},{"type":"tool_use","id":"c2","name":"shell","input":{}}]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"c1","content":"c1 is still running.","status":"running"},
			{"type":"tool_result","tool_use_id":"c2","content":"other","status":"completed"}]},
		{"role":"assistant","content":"One is done."},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"c1 is still running.\nOutput so far:\na","status":"running"}]},
		{"role":"assistant","content":"a"},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"b\nc","status":"completed"}]}]`)
}

func TestSerializeRequest_AsyncToolsNative_AnswerTheUserFirst(t *testing.T) {
	image := &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.ImagePart{ImageURL: "https://example.com/a.png"}}}
	started, done := report(v1.StatusInProgress, ""), report(v1.StatusCompleted, "ok")
	line := quoted(t, "and?\n\n"+answerFirst)
	for _, tc := range []struct {
		name  string
		input []v1.Item
		// want are the contents of the user's messages after the first.
		want []string
	}{
		{"while the call runs", []v1.Item{started, said("It runs."), user("and?")}, []string{line}},
		{"two messages", []v1.Item{started, said("It runs."), user("and?"), user("and?")}, []string{line, line}},
		{"in the turn that starts the call", []v1.Item{user("and?"), started}, []string{line}},
		{"an image", []v1.Item{started, said("It runs."), image},
			[]string{`[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}},{"type":"text","text":` + quoted(t, answerFirst) + `}]`}},
		{"stays after the answer and the final result", []v1.Item{started, said("It runs."), user("and?"), said("Halfway."), done, said("Done."), user("thanks")}, []string{line, `"thanks"`}},
		{"stays after a reply of reasoning only", []v1.Item{started, said("It runs."), user("and?"), thought(), done}, []string{line}},
		{"the call ends in the same turn", []v1.Item{started, said("It runs."), user("and?"), done}, []string{`"and?"`}},
		{"nothing runs", []v1.Item{done, user("and?")}, []string{`"and?"`}},
		{"the id of a running call is taken over", []v1.Item{started, shellCall("c1"), done, user("and?")}, []string{`"and?"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages, _ := sentNative(t, asyncRequest(append([]v1.Item{user("go"), shellCall("c1")}, tc.input...)...))
			var sent []struct {
				Role    string
				Content json.RawMessage
			}
			if err := json.Unmarshal([]byte(messages), &sent); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range sent[1:] {
				if m.Role == "user" && !strings.Contains(string(m.Content), "tool_result") {
					got = append(got, string(m.Content))
				}
			}
			wantJSON(t, "user messages", "["+strings.Join(got, ",")+"]", "["+strings.Join(tc.want, ",")+"]")
		})
	}
}

// Anthropic refuses a running or late result whose tool the request does not define, also after the call ended.
func TestSerializeRequest_AsyncToolsNative_ToolsOfAsyncCallsStayDefined(t *testing.T) {
	read := &v1.FunctionTool{Name: "read", Parameters: json.RawMessage(`{"type":"object"}`)}
	shell := &v1.FunctionTool{Name: "shell", Parameters: json.RawMessage(`{"type":"object"}`)}
	started, done := report(v1.StatusInProgress, ""), report(v1.StatusCompleted, "ok")
	only := func(names ...string) *v1.ToolChoice { return &v1.ToolChoice{Mode: "auto", Allowed: names} }
	for _, tc := range []struct {
		name    string
		tools   *v1.ToolsConfig
		outputs []v1.Item
		refused bool
	}{
		{"removed while it runs", &v1.ToolsConfig{Definitions: v1.Tools{read}}, []v1.Item{started}, true},
		{"removed after a late result", &v1.ToolsConfig{Definitions: v1.Tools{read}}, []v1.Item{started, said("It runs."), done}, true},
		{"not allowed", &v1.ToolsConfig{Definitions: v1.Tools{read, shell}, Choice: only("read")}, []v1.Item{started}, true},
		{"no tools at all", nil, []v1.Item{started}, true},
		{"allowed", &v1.ToolsConfig{Definitions: v1.Tools{read, shell}, Choice: only("shell")}, []v1.Item{started}, false},
		{"no tool may be called", &v1.ToolsConfig{Definitions: v1.Tools{shell}, Choice: &v1.ToolChoice{Mode: "none"}}, []v1.Item{started}, false},
		{"removed after a call that ended at once", &v1.ToolsConfig{Definitions: v1.Tools{read}}, []v1.Item{done}, false},
		{"removed, started and ended in one turn", &v1.ToolsConfig{Definitions: v1.Tools{read}}, []v1.Item{started, done}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := asyncRequest(append([]v1.Item{user("go"), shellCall("c1")}, tc.outputs...)...)
			req.Tools = tc.tools
			_, err := AnthropicTranslator{}.SerializeRequestWithRules(req, nativeAsync)
			if refused := errors.Is(err, v1.ErrUnsupportedRequest) && strings.Contains(err.Error(), `"shell"`); refused != tc.refused || !tc.refused && err != nil {
				t.Errorf("err = %v, want it refused with the tool's name: %t", err, tc.refused)
			}
		})
	}
}

// The mark before the last reply stands before the last one that is sent, and the marks never pass four.
func TestSerializeRequest_AsyncToolsNative_HistoryMarks(t *testing.T) {
	anchoredReport := func(status v1.Status, output string) *v1.FunctionCallOutput {
		out := report(status, output)
		out.CacheConfig = &v1.ItemCacheConfig{Anchor: true}
		return out
	}
	begin := []v1.Item{user("go"), shellCall("c1"), report(v1.StatusInProgress, "")}
	for _, tc := range []struct {
		name  string
		input []v1.Item
		cache v1.CacheConfig
		want  []string
	}{
		{"results joined", []v1.Item{said("It runs."), report(v1.StatusInProgress, "a"), report(v1.StatusCompleted, "b")}, v1.CacheConfig{History: true}, []string{"2/0", "4/0"}},
		{"a reply left out", []v1.Item{said("It runs."), report(v1.StatusInProgress, "a"), thought(), report(v1.StatusCompleted, "b")}, v1.CacheConfig{History: true}, []string{"2/0", "4/0"}},
		{"a reply left out before a message", []v1.Item{said("It runs."), report(v1.StatusInProgress, "a"), thought(), user("and?")}, v1.CacheConfig{History: true}, []string{"2/0", "5/0"}},
		{"joined before the last reply", []v1.Item{said("It runs."), report(v1.StatusInProgress, "a"), thought(), report(v1.StatusInProgress, "b"), said("b"), report(v1.StatusCompleted, "c")}, v1.CacheConfig{History: true}, []string{"4/0", "6/0"}},
		{"an anchor on a replaced result", []v1.Item{said("It runs."), anchoredReport(v1.StatusInProgress, "a"), report(v1.StatusInProgress, "b"), said("b"), user("and?")}, v1.CacheConfig{}, []string{"4/0"}},
		{"all four places taken", []v1.Item{said("It runs."), anchoredReport(v1.StatusInProgress, "a"), anchoredReport(v1.StatusInProgress, "b"), said("b"), anchoredReport(v1.StatusInProgress, "c"), said("c"), report(v1.StatusCompleted, "d")},
			v1.CacheConfig{History: true, Tools: true, Instructions: true}, []string{"tools/1", "system/0", "6/0", "8/0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := asyncRequest(append(append([]v1.Item{}, begin...), tc.input...)...)
			req.Instructions, req.CacheConfig = "s", &tc.cache
			body, err := AnthropicTranslator{}.SerializeRequestWithRules(req, nativeAsync)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, breakpoints(t, body)); diff != "" {
				t.Errorf("breakpoints (-want +got):\n%s\n%s", diff, body)
			}
		})
	}
}
