package inference

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/lifecycle"
)

const (
	runningCallHistory = `{"model":"test-model","input":[
		{"type":"message","role":"user","content":"Run the tests."},
		{"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"command\":\"make test\"}"},
		{"type":"function_call_output","call_id":"c1","status":"in_progress"},
		{"type":"function_call_output","call_id":"c1","status":"in_progress","running_seconds":600,"silent_seconds":59,"output":"120 of 228 done"},
		{"type":"function_call_output","call_id":"c1","status":"completed","running_seconds":905,"output":"ok"}]}`

	runningCallStarted  = `c1 (shell {"command":"make test"}) has started and is running in the background. That is normal for a call that takes a while: leave it running, and do not start a second copy. It has not finished, so do not start a step that needs its result. When it ends, its real output will come as text in a user message that names c1, not as another tool result; only that message tells how it ended. Now do other work, or say in one short line that it is running and end your turn.`
	runningCallProgress = "<call_time id=\"c1\">\nFrom the program that runs your tools, not from the user. c1 (shell {\"command\":\"make test\"}) has been running for 10 minutes and has not finished. It printed something 59 seconds ago, so it is still active. Leave it running, say so in one short line and end your turn.\nOutput so far:\n120 of 228 done\n</call_time>"
	runningCallFinal    = "<call_result id=\"c1\">\nFrom the program that runs your tools, not from the user. c1 (shell {\"command\":\"make test\"}) finished after 15 minutes 5 seconds. This is the real and final output of the call; nothing more will come for it, so use it now:\nok\n</call_result>"
)

type object = map[string]any

// A canonical history with a call that started, reported progress and finished reaches every shape as one tool result and two user messages; the logged request stays as it came.
func TestDispatch_RunningCallReachesEveryShapeAsText(t *testing.T) {
	command := object{"command": "make test"}
	for _, tc := range []struct {
		shape          adapters.Name
		reply, turnsAt string
		turns          []any
	}{
		{adapters.OpenAI, sdkRepliesDir + "/openai/chat-text", "messages", []any{
			object{"role": "user", "content": "Run the tests."},
			object{"role": "assistant", "content": nil, "tool_calls": []any{object{"id": "c1", "type": "function", "function": object{"name": "shell", "arguments": `{"command":"make test"}`}}}},
			object{"role": "tool", "tool_call_id": "c1", "content": runningCallStarted},
			object{"role": "user", "content": runningCallProgress},
			object{"role": "user", "content": runningCallFinal},
		}},
		{adapters.Anthropic, sdkRepliesDir + "/anthropic/text", "messages", []any{
			object{"role": "user", "content": "Run the tests."},
			object{"role": "assistant", "content": []any{object{"type": "tool_use", "id": "c1", "name": "shell", "input": command}}},
			object{"role": "user", "content": []any{object{"type": "tool_result", "tool_use_id": "c1", "content": runningCallStarted}}},
			object{"role": "user", "content": runningCallProgress},
			object{"role": "user", "content": runningCallFinal},
		}},
		{adapters.OpenAIResponses, sdkRepliesDir + "/openai/responses-text", "input", []any{
			object{"type": "message", "role": "user", "content": []any{object{"type": "input_text", "text": "Run the tests."}}},
			object{"type": "function_call", "call_id": "c1", "name": "shell", "arguments": `{"command":"make test"}`},
			object{"type": "function_call_output", "call_id": "c1", "output": runningCallStarted},
			object{"type": "message", "role": "user", "content": []any{object{"type": "input_text", "text": runningCallProgress}}},
			object{"type": "message", "role": "user", "content": []any{object{"type": "input_text", "text": runningCallFinal}}},
		}},
		{adapters.Gemini, sdkRepliesDir + "/gemini/text", "contents", []any{
			object{"role": "user", "parts": []any{object{"text": "Run the tests."}}},
			object{"role": "model", "parts": []any{object{"functionCall": object{"id": "c1", "name": "shell", "args": command}, "thoughtSignature": "skip_thought_signature_validator"}}},
			object{"role": "user", "parts": []any{object{"functionResponse": object{"id": "c1", "name": "shell", "response": object{"output": runningCallStarted}}}}},
			object{"role": "user", "parts": []any{object{"text": runningCallProgress}}},
			object{"role": "user", "parts": []any{object{"text": runningCallFinal}}},
		}},
	} {
		t.Run(string(tc.shape), func(t *testing.T) {
			url, last := answeringUpstream(t, "application/json", readReply(t, tc.reply))
			d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: tc.shape})
			useSpecs(&d, productionSpecs())
			logged := make(chan string, 1)
			d.Lifecycle = lifecycle.New()
			d.Lifecycle.RegisterHook(lifecycle.HookFunc{HookName: "logged", Fn: func(lc *lifecycle.Context, _ *lifecycle.PostFlightEvent) (any, error) {
				logged <- string(lc.RequestBody)
				return nil, nil
			}})
			d.Pipeline.Lifecycle = d.Lifecycle

			w := dispatch(d, withPayloadLogging(pr), DispatchInput{Inbound: adapters.Canonical, Body: []byte(runningCallHistory), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			_, body := last()
			var sent object
			if err := json.Unmarshal([]byte(body), &sent); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.turns, sent[tc.turnsAt]); diff != "" {
				t.Errorf("%s sent upstream (-want +got):\n%s", tc.turnsAt, diff)
			}
			for _, system := range []string{"system", "instructions", "systemInstruction"} {
				if v, ok := sent[system]; ok {
					t.Errorf("%s = %v was added", system, v)
				}
			}
			if got := <-logged; got != runningCallHistory {
				t.Errorf("logged request %s, want it as it came", got)
			}
		})
	}
}

func TestDispatch_RefusesValuesOutsideTheAsyncToolsContract(t *testing.T) {
	url, last := answeringUpstream(t, "application/json", ccReply)
	d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: adapters.OpenAI})
	useSpecs(&d, productionSpecs())
	output := func(field string) string {
		return `{"model":"test-model","input":[{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1",` + field + `}]}`
	}
	config := func(v string) string {
		return `{"model":"test-model","input":"hi","request_config":` + v + `}`
	}
	for _, tc := range []struct{ name, body, field string }{
		{"unknown status", output(`"status":"done"`), "status"},
		{"negative running_seconds", output(`"running_seconds":-1`), "running_seconds"},
		{"fractional running_seconds", output(`"running_seconds":1.5`), "running_seconds"},
		{"negative silent_seconds", output(`"silent_seconds":-1`), "silent_seconds"},
		{"unknown async_tools", config(`{"translation":{"async_tools":"text"}}`), "async_tools"},
		{"unknown setting", config(`{"retries":2}`), "retries"},
		{"unknown translation setting", config(`{"translation":{"async_tool":"auto"}}`), "async_tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: []byte(tc.body), ModelName: "test-model"})
			refusal := envelopeOf(t, w)
			if w.Code != http.StatusBadRequest || refusal.Type != "invalid_request_error" || !strings.Contains(refusal.Message, tc.field) {
				t.Errorf("answer %d %s, want a 400 invalid_request_error that names %s", w.Code, w.Body, tc.field)
			}
			if _, body := last(); body != "" {
				t.Errorf("the upstream was called with %s", body)
			}
		})
	}
}

// brokenHistories holds one history per rule of v1.CheckHistory and what that says of it.
var brokenHistories = []struct{ name, input, finding string }{
	{"call without an output", `{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call","call_id":"c2","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c2","status":"in_progress"},{"type":"message","role":"assistant","content":"running"}`,
		`input[0]: the function_call with call_id "c1" has no output in the turn after it`},
	{"output after a final one", `{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","status":"completed","output":"ok"},{"type":"function_call_output","call_id":"c1","status":"in_progress","output":"half"}`,
		`input[2]: the function_call with call_id "c1" already has a final output`},
	{"output without its call", `{"type":"message","role":"user","content":"hi"},{"type":"function_call_output","call_id":"c1","status":"completed","output":"ok"}`,
		`input[1]: no function_call with call_id "c1" comes before this output`},
}

var statusField = regexp.MustCompile(`"status":"[a-z_]+",?`)

func TestDispatch_RefusesABrokenHistoryThatUsesStatuses(t *testing.T) {
	for _, tc := range brokenHistories {
		t.Run(tc.name, func(t *testing.T) {
			url, last := answeringUpstream(t, "application/json", ccReply)
			d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: adapters.OpenAI})
			useSpecs(&d, productionSpecs())
			post := func(input, more string) *httptest.ResponseRecorder {
				body := `{"model":"test-model","input":[` + input + `]` + more + `}`
				return dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: []byte(body), ModelName: "test-model"})
			}
			plain := strings.ReplaceAll(statusField.ReplaceAllString(tc.input, ""), ",}", "}")
			want := httpapi.APIErrorBody{Type: "invalid_request_error", Code: "translate_request", Message: tc.finding}

			wantAnswer(t, post(tc.input, ""), http.StatusBadRequest, want, nil)
			wantAnswer(t, post(plain, `,"request_config":{"translation":{"async_tools":"auto"}}`), http.StatusBadRequest, want, nil)
			if _, body := last(); body != "" {
				t.Errorf("the upstream was called with %s", body)
			}

			if w := post(plain, ""); w.Code != http.StatusOK {
				t.Errorf("without a status: answer %d %s, want 200", w.Code, w.Body)
			}
			if _, body := last(); body == "" {
				t.Error("without a status: the upstream was not called")
			}
		})
	}
}

// A client of another shape did not ask for the check, so its history is forwarded as it is, also when it reaches the upstream through canonical.
func TestDispatch_ForwardsABrokenHistoryInAnotherShape(t *testing.T) {
	url, last := answeringUpstream(t, "application/json", ccReply)
	d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: adapters.OpenAI})
	useSpecs(&d, productionSpecs())
	w := dispatch(d, pr, DispatchInput{Inbound: adapters.Anthropic, ModelName: "test-model",
		Body: []byte(`{"model":"test-model","max_tokens":9,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","is_error":true,"content":"exit 1"}]}]}`)})
	if w.Code != http.StatusOK {
		t.Errorf("answer %d %s, want 200", w.Code, w.Body)
	}
	if _, body := last(); !strings.Contains(body, `"tool_call_id":"c1"`) {
		t.Errorf("sent upstream %q, want the result of c1", body)
	}
}

func readReply(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "response.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const toolCallFailed = "This tool call failed."

// failedResults is a history in Anthropic's shape with a failed text result, an empty one, one with an image, and one for a call the history no longer holds.
const failedResults = `{"model":"test-model","max_tokens":64,"messages":[
	{"role":"user","content":[{"type":"tool_result","tool_use_id":"gone","content":"lost","is_error":true}]},
	{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"shell","input":{}},{"type":"tool_use","id":"c2","name":"shell","input":{}},{"type":"tool_use","id":"c3","name":"shell","input":{}}]},
	{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"c1","content":"{\"code\":1}","is_error":true},
		{"type":"tool_result","tool_use_id":"c2","is_error":true},
		{"type":"tool_result","tool_use_id":"c3","content":[{"type":"text","text":"see"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QQ=="}}],"is_error":true}]}]}`

// A client of Anthropic's shape never asked for the checks on statuses: its failed results reach every other shape as failed and are not refused.
func TestDispatch_FailedToolResultReachesOtherShapes(t *testing.T) {
	for _, tc := range []struct {
		shape          adapters.Name
		reply, turnsAt string
		results        func(turns []any) []any
		want           []any
	}{
		{adapters.OpenAI, sdkRepliesDir + "/openai/chat-text", "messages",
			func(turns []any) (out []any) {
				for _, turn := range turns {
					if m := turn.(object); m["role"] == "tool" {
						out = append(out, m["content"])
					}
				}
				return out
			},
			[]any{toolCallFailed + "\nlost", toolCallFailed + "\n{\"code\":1}", toolCallFailed, toolCallFailed + "\nsee"}},
		{adapters.OpenAIResponses, sdkRepliesDir + "/openai/responses-text", "input",
			func(turns []any) (out []any) {
				for _, turn := range turns {
					if m := turn.(object); m["type"] == "function_call_output" {
						out = append(out, m["output"])
					}
				}
				return out
			},
			[]any{toolCallFailed + "\nlost", toolCallFailed + "\n{\"code\":1}", toolCallFailed, []any{
				object{"type": "input_text", "text": toolCallFailed},
				object{"type": "input_text", "text": "see"},
				object{"type": "input_image", "image_url": "data:image/png;base64,QQ=="},
			}}},
		{adapters.Gemini, sdkRepliesDir + "/gemini/text", "contents",
			func(turns []any) (out []any) {
				for _, turn := range turns {
					for _, part := range turn.(object)["parts"].([]any) {
						if fr, ok := part.(object)["functionResponse"].(object); ok {
							out = append(out, fr["response"])
						}
					}
				}
				return out
			},
			[]any{object{"output": toolCallFailed + "\nlost"}, object{"output": toolCallFailed + "\n{\"code\":1}"}, object{"output": toolCallFailed}, object{"output": toolCallFailed + "\nsee"}}},
	} {
		t.Run(string(tc.shape), func(t *testing.T) {
			url, last := answeringUpstream(t, "application/json", readReply(t, tc.reply))
			d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: tc.shape})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, DispatchInput{Inbound: adapters.Anthropic, Body: []byte(failedResults), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			_, body := last()
			var sent object
			if err := json.Unmarshal([]byte(body), &sent); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, tc.results(sent[tc.turnsAt].([]any))); diff != "" {
				t.Errorf("tool results sent upstream (-want +got):\n%s", diff)
			}
		})
	}
}

// Anthropic refuses is_error with empty content or with anything but text.
func TestDispatch_FailedOutputUsesTheMessagesField(t *testing.T) {
	const history = `{"model":"test-model","input":[
		{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
		{"type":"function_call","call_id":"c2","name":"shell","arguments":"{}"},
		{"type":"function_call","call_id":"c3","name":"shell","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","status":"failed","output":"exit 1"},
		{"type":"function_call_output","call_id":"c2","status":"failed","output":" \n"},
		{"type":"function_call_output","call_id":"c3","status":"failed","content":[{"type":"input_image","image_url":"https://example.com/a.png"}]}]}`
	url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+"/anthropic/text"))
	d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: adapters.Anthropic})
	useSpecs(&d, productionSpecs())

	w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: []byte(history), ModelName: "test-model"})

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	_, body := last()
	var sent struct{ Messages []object }
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	want := []any{
		object{"type": "tool_result", "tool_use_id": "c1", "content": "exit 1", "is_error": true},
		object{"type": "tool_result", "tool_use_id": "c2", "content": toolCallFailed, "is_error": true},
		object{"type": "tool_result", "tool_use_id": "c3", "content": []any{
			object{"type": "text", "text": toolCallFailed},
			object{"type": "image", "source": object{"type": "url", "url": "https://example.com/a.png"}},
		}},
	}
	if diff := cmp.Diff(any(want), sent.Messages[len(sent.Messages)-1]["content"]); diff != "" {
		t.Errorf("tool results sent upstream (-want +got):\n%s", diff)
	}
}
