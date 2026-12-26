package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/client"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// vendorModel is a model with the two clients that reach it: one through relay, one that calls the vendor itself. Both are set to one form of async tool calls.
type vendorModel struct {
	name, host, model, url string
	shape                  adapters.Name
	direct                 func(baseURL, apiKey string, opts ...client.Option) *client.Client
	// text is the folder of a reply that is only text.
	text string
	// hasNative says that the model takes its vendor's own form.
	hasNative bool
	check     func(t *testing.T, native bool, body object)
}

var vendorModels = []vendorModel{
	{"Claude", "anthropic", "claude-opus-5", "https://api.anthropic.com", adapters.Anthropic, client.Anthropic, "/anthropic/text", true, checkMessagesBody},
	{"GPT", "openai", "gpt-6-astra", "https://api.openai.com", adapters.OpenAIResponses, client.OpenAIResponses, "/openai/responses-text", true, checkResponsesBody},
	{"GPT on Chat Completions", "openai", "gpt-6-astra", "https://api.openai.com", adapters.OpenAI, client.OpenAI, "/openai/chat-text", false, checkChatBody},
	{"Gemini", "google", "gemini-4-argon", "https://generativelanguage.googleapis.com", adapters.Gemini, client.Gemini, "/gemini/text", false, checkGeminiBody},
}

// vendorSession sends requests to one model on both paths.
type vendorSession struct {
	vendorModel
	relay, own *client.Client

	mu         sync.Mutex
	reply      string // what the vendor answers next, the text reply when empty
	sent       []string
	buffered   string
	eventsText string
}

func newVendorSession(t *testing.T, vendor vendorModel, form v1.AsyncTools) *vendorSession {
	t.Helper()
	stream, err := os.ReadFile(sdkRepliesDir + vendor.text + "/stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	s := &vendorSession{vendorModel: vendor, buffered: readReply(t, sdkRepliesDir+vendor.text), eventsText: string(stream)}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	upstream, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d, pr := buildHopsDeps(t, hopFixture{host: vendor.host, url: srv.URL, adapter: vendor.shape, upstreamName: vendor.model})
	useSpecs(&d, productionSpecs())
	configured := client.WithAsyncTools(form)
	s.relay = client.Relay(relayServer(t, d, pr), "rk-secret", configured)
	s.own = vendor.direct(vendor.url, "sk", configured, client.WithHTTPClient(&http.Client{Transport: redirectedTo{upstream}}))
	return s
}

func (s *vendorSession) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, string(body))
	streamed := strings.Contains(string(body), `"stream":true`) || strings.Contains(r.URL.Path, "streamGenerateContent")
	contentType, reply := "application/json", s.buffered
	if streamed {
		contentType, reply = "text/event-stream", s.eventsText
	} else if s.reply != "" {
		reply = s.reply
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = io.WriteString(w, reply)
}

func (s *vendorSession) answerNext(reply string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = reply
}

func (s *vendorSession) onlyBody(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sent) != 1 {
		t.Fatalf("%d requests reached %s, want 1", len(s.sent), s.name)
	}
	body := s.sent[0]
	s.sent = nil
	return body
}

// body sends input through c and returns what reached the vendor, after checking that the caller's request stayed as it was.
func (s *vendorSession) body(t *testing.T, c *client.Client, input []v1.Item, stream bool) (string, *client.Response) {
	t.Helper()
	req := sessionRequest(input)
	req.Model = v1.ModelRefs{s.model}
	if c == s.relay {
		req.Model = v1.ModelRefs{"test-model"}
	}
	before := asJSON(t, req)
	var resp *client.Response
	var err error
	if stream {
		var events *client.Stream
		if events, err = c.GenerateStream(context.Background(), req); err == nil {
			defer events.Close()
			for err == nil {
				_, err = events.Recv()
			}
			if errors.Is(err, io.EOF) {
				err = nil
			}
		}
	} else {
		resp, err = c.Generate(context.Background(), req)
	}
	if err != nil {
		t.Fatalf("%s: %v", s.name, err)
	}
	if after := asJSON(t, req); after != before {
		t.Errorf("the caller's request changed from\n%s\nto\n%s", before, after)
	}
	return s.onlyBody(t), resp
}

func sessionRequest(input []v1.Item) *v1.Request {
	tool := func(name string) v1.Tool {
		return &v1.FunctionTool{Name: name, Description: "Runs " + name, Parameters: json.RawMessage(`{"type":"object"}`)}
	}
	return &v1.Request{
		Instructions: "Be brief. " + v1.AsyncToolsPlaceholder,
		Input:        input,
		Tools:        &v1.ToolsConfig{Definitions: v1.Tools{tool("shell"), tool(trackerTool)}},
	}
}

const trackerTool = "mcp__issue_tracker__search_issues"

// sessionTurns is a session in which Claude starts a call that runs on while GPT and Gemini answer. Each turn holds what the harness adds and what the model of the turn replies.
var sessionTurns = []struct {
	name    string
	harness string
	// outputs are the texts of the tools in harness.
	outputs []string
	by      string
	reply   string
}{
	{"Claude starts a call", `[{"type":"message","role":"system","content":"You are in /src."},{"type":"message","role":"user","content":"Run the tests and lint."}]`, nil, "Claude",
		`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"Tests first.","signature":"sig_claude"},{"type":"text","text":"Starting the tests."},{"type":"tool_use","id":"toolu_1","name":"shell","input":{"command":"make test"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`},
	{"GPT makes a second one", `[{"type":"function_call_output","call_id":"toolu_1","status":"in_progress","output":"compiling 14 packages"}]`, []string{"compiling 14 packages"}, "GPT",
		`{"id":"resp_1","object":"response","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Lint next."}],"encrypted_content":"enc_gpt"},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"{\"command\":\"make lint\"}","status":"completed"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
	{"Claude's call runs and GPT's has finished", `[
		{"type":"function_call_output","call_id":"toolu_1","status":"in_progress","running_seconds":600,"silent_seconds":70,"output":"120 of 228 done"},
		{"type":"message","role":"user","content":"Is there an issue for it?"},
		{"type":"function_call_output","call_id":"call_1","status":"completed","running_seconds":4,"output":"lint is clean"}]`, []string{"120 of 228 done", "lint is clean"}, "Gemini",
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"` + trackerTool + `","args":{"q":"flaky"}},"thoughtSignature":"sig_gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`},
	{"Gemini's call has failed", `[
		{"type":"function_call_output","call_id":"GEMINI","status":"failed","output":"tracker unreachable"},
		{"type":"message","role":"system","content":"Plan mode is on."}]`, []string{"tracker unreachable"}, "GPT on Chat Completions",
		`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"The tracker is down."},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`},
	{"Claude's call has finished", `[{"type":"function_call_output","call_id":"toolu_1","status":"completed","running_seconds":905,"output":"228 passed"}]`, []string{"228 passed"}, "Claude",
		`{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"text","text":"All tests pass."}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`},
	{"nothing runs", `[{"type":"message","role":"user","content":"Thanks."}]`, nil, "Claude",
		`{"id":"msg_3","type":"message","role":"assistant","content":[{"type":"text","text":"You're welcome."}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`},
	{"Claude answered twice in a row", `[{"type":"message","role":"user","content":"And now commit."}]`, nil, "GPT",
		`{"id":"resp_2","object":"response","status":"completed","output":[{"type":"message","id":"msg_9","role":"assistant","content":[{"type":"output_text","text":"Done."}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
}

// A session whose calls run on while it moves from Claude to GPT to Gemini and back: at every turn each model gets a body that is valid for its shape and holds every output, and the SDK sends it the same one directly as through relay. The harness only appends, and sets the form once in the client.
func TestAsyncToolsSession_MovesBetweenModelsOnBothPaths(t *testing.T) {
	for _, form := range []v1.AsyncTools{v1.AsyncToolsNative, v1.AsyncToolsFallback} {
		t.Run(string(form), func(t *testing.T) {
			sessions := map[string]*vendorSession{}
			for _, vendor := range vendorModels {
				sessions[vendor.name] = newVendorSession(t, vendor, form)
			}
			var history []v1.Item
			var outputs []string
			var madeByGemini string
			for _, turn := range sessionTurns {
				added, err := v1.UnmarshalItems([]byte(strings.ReplaceAll(turn.harness, "GEMINI", madeByGemini)))
				if err != nil {
					t.Fatal(err)
				}
				history = append(history, added...)
				outputs = append(outputs, turn.outputs...)
				for _, vendor := range vendorModels {
					s := sessions[vendor.name]
					t.Run(turn.name+"/"+vendor.name, func(t *testing.T) {
						body, _ := s.body(t, s.relay, history, false)
						checkSessionBody(t, vendor, form, body, outputs)
						direct, _ := s.body(t, s.own, history, false)
						sameBody(t, "buffered", body, direct)

						streamed, _ := s.body(t, s.relay, history, true)
						checkSessionBody(t, vendor, form, streamed, outputs)
						direct, _ = s.body(t, s.own, history, true)
						sameBody(t, "streamed", streamed, direct)
					})
				}

				s := sessions[turn.by]
				s.answerNext(turn.reply)
				_, resp := s.body(t, s.relay, history, false)
				s.answerNext("")
				history = append(history, resp.Output...)
				if turn.by == "Gemini" {
					madeByGemini = resp.Output[len(resp.Output)-1].(*v1.FunctionCall).CallID
				}
			}
		})
	}
}

func sameBody(t *testing.T, mode, throughRelay, direct string) {
	t.Helper()
	if diff := cmp.Diff(decoded(t, throughRelay), decoded(t, direct)); diff != "" {
		t.Errorf("%s (-through relay +direct):\n%s", mode, diff)
	}
}

func decoded(t *testing.T, body string) object {
	t.Helper()
	var sent object
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return sent
}

func checkSessionBody(t *testing.T, vendor vendorModel, form v1.AsyncTools, body string, outputs []string) {
	t.Helper()
	native := form == v1.AsyncToolsNative && vendor.hasNative
	paragraph := fallbackParagraph
	if native {
		paragraph = nativeParagraph
		if vendor.shape == adapters.Anthropic {
			paragraph = waitParagraph
		}
	}
	if !strings.Contains(body, "Be brief. "+paragraph) {
		t.Errorf("the system prompt has not the paragraph of the form: %s", body)
	}
	for _, output := range outputs {
		if n := strings.Count(body, output); n != 1 {
			t.Errorf("the output %q is sent %d times: %s", output, n, body)
		}
	}
	vendor.check(t, native, decoded(t, body))
	if t.Failed() {
		t.Logf("sent %s", body)
	}
}

// sessionEvent is a call, a result, or anything else of a conversation.
type sessionEvent struct {
	kind string
	id   string
}

// checkResultsRightAfterCalls checks what every vendor asks for: the results of a reply's calls come before anything else, one for each. In a native form later results of an answered call may follow.
func checkResultsRightAfterCalls(t *testing.T, native bool, events []sessionEvent) {
	t.Helper()
	open, answered := map[string]bool{}, map[string]bool{}
	for i, ev := range events {
		switch {
		case ev.kind == "call":
			if open[ev.id] || answered[ev.id] {
				t.Errorf("event %d: the call id %s is used twice", i, ev.id)
			}
			open[ev.id] = true
		case ev.kind == "result" && open[ev.id]:
			delete(open, ev.id)
			answered[ev.id] = true
		case ev.kind == "result" && !(native && answered[ev.id]):
			t.Errorf("event %d: a result of %s, which waits for none", i, ev.id)
		case len(open) > 0:
			t.Errorf("event %d (%s) stands between the calls %v and their results", i, ev.kind, open)
		}
	}
	if len(open) > 0 {
		t.Errorf("the calls %v have no result", open)
	}
}

func objects(v any) []object {
	items, _ := v.([]any)
	out := make([]object, len(items))
	for i := range items {
		out[i], _ = items[i].(object)
	}
	return out
}

var anthropicCallID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// checkMessagesBody checks the errors of https://platform.claude.com/docs/en/agents-and-tools/tool-use/async-tool-errors beside checkAnthropicsRules, and that only thinking Claude signed is sent.
func checkMessagesBody(t *testing.T, native bool, body object) {
	t.Helper()
	checkAnthropicsRules(t, 0, body["messages"].([]any))
	waits := 0
	for _, tool := range objects(body["tools"]) {
		if tool["type"] == "wait_20261101" {
			waits++
		}
	}
	if native != (waits == 1) {
		t.Errorf("%d wait tools, native %t", waits, native)
	}
	for _, m := range objects(body["messages"]) {
		for _, block := range objects(m["content"]) {
			switch block["type"] {
			case "tool_use":
				if id := block["id"].(string); !anthropicCallID.MatchString(id) {
					t.Errorf("tool_use id %q", id)
				}
			case "thinking":
				if block["signature"] != "sig_claude" {
					t.Errorf("thinking Claude did not sign: %v", block)
				}
			case "tool_result":
				status := block["status"]
				if _, set := block["status"]; set && (!native || status != "running" && status != "completed" && status != "failed") {
					t.Errorf("status %v, native %t", status, native)
				}
				if failed := status == "failed" || block["is_error"] == true; failed && block["content"] == "" {
					t.Errorf("a failed result without text: %v", block)
				}
			}
		}
	}
}

// checkResponsesBody checks the rules of https://developers.openai.com/api/docs/guides/async-tool-calling, OpenAI's limit of 64 characters for a call_id, that no item id repeats, and, for a request that is not stored, that reasoning comes back encrypted: https://developers.openai.com/api/docs/guides/reasoning.
func checkResponsesBody(t *testing.T, native bool, body object) {
	t.Helper()
	var events []sessionEvent
	itemIDs := map[string]bool{}
	for _, item := range objects(body["input"]) {
		if id, set := item["id"].(string); set {
			if itemIDs[id] {
				t.Errorf("two items with the id %s", id)
			}
			itemIDs[id] = true
		}
		id, _ := item["call_id"].(string)
		if len(id) > 64 {
			t.Errorf("call_id %q has more than 64 characters", id)
		}
		switch item["type"] {
		case "function_call":
			events = append(events, sessionEvent{"call", id})
			if async := item["async"] == true; async != native {
				t.Errorf("async %t on the call %s, native %t", async, id, native)
			}
			if itemID, set := item["id"].(string); set && !strings.HasPrefix(itemID, "fc_") {
				t.Errorf("function_call id %q", itemID)
			}
		case "function_call_output":
			events = append(events, sessionEvent{"result", id})
		case "reasoning":
			content, _ := item["content"].([]any)
			if item["encrypted_content"] != "enc_gpt" || item["id"] != "rs_1" || len(content) > 0 {
				t.Errorf("reasoning OpenAI did not encrypt: %v", item)
			}
		default:
			events = append(events, sessionEvent{kind: "message"})
		}
	}
	for _, tool := range objects(body["tools"]) {
		if async := tool["async"] == true; async != native {
			t.Errorf("async %t on the tool %v, native %t", async, tool["name"], native)
		}
	}
	checkResultsRightAfterCalls(t, native, events)
}

// checkChatBody checks that tool messages answer the calls before them, and OpenAI's limit of 40 characters for a call's id.
func checkChatBody(t *testing.T, _ bool, body object) {
	t.Helper()
	var events []sessionEvent
	for _, m := range objects(body["messages"]) {
		if id, ok := m["tool_call_id"].(string); ok {
			events = append(events, sessionEvent{"result", id})
			continue
		}
		events = append(events, sessionEvent{kind: "message"})
		for _, call := range objects(m["tool_calls"]) {
			id := call["id"].(string)
			if len(id) > 40 {
				t.Errorf("tool call id %q has more than 40 characters", id)
			}
			events = append(events, sessionEvent{"call", id})
		}
	}
	checkResultsRightAfterCalls(t, false, events)
}

// checkGeminiBody checks that the turn after one with function calls starts with a response to each, by name and in order, and that the first call of a turn has a thought signature. Consecutive contents of one role count as one turn.
func checkGeminiBody(t *testing.T, _ bool, body object) {
	t.Helper()
	var calls []string
	role, signed := "", false
	for i, content := range objects(body["contents"]) {
		if content["role"] != role {
			signed = false
		}
		role, _ = content["role"].(string)
		if i == 0 && role != "user" {
			t.Errorf("the conversation starts with %v", content)
		}
		for _, part := range objects(content["parts"]) {
			call, isCall := part["functionCall"].(object)
			response, isResponse := part["functionResponse"].(object)
			switch {
			case isCall:
				if signature, _ := part["thoughtSignature"].(string); !signed && signature == "" {
					t.Errorf("content %d: a call without a thought signature: %v", i, part)
				}
				signed = true
				calls = append(calls, call["name"].(string))
			case isResponse:
				if len(calls) == 0 || response["name"] != calls[0] {
					t.Fatalf("content %d: a response of %v to the calls %v", i, response["name"], calls)
				}
				if _, ok := response["response"].(object); !ok {
					t.Errorf("content %d: the response is no object: %v", i, response)
				}
				calls = calls[1:]
			case len(calls) > 0 && role == "user":
				t.Errorf("content %d stands before the responses to %v: %v", i, calls, part)
			}
		}
	}
	if len(calls) > 0 {
		t.Errorf("the calls %v have no response", calls)
	}
}
