package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/sdk/internal/histories"
	v1 "github.com/wyolet/relay/sdk/v1"
)

type object = map[string]any

// asyncShape is a wire shape as its upstream reads it.
type asyncShape struct {
	name, reply, turnsAt string
	client               func(baseURL, apiKey string, opts ...Option) *Client
	// callsOf returns the ids of the calls and of the results that one turn holds, in order, with "" for anything else.
	callsOf func(turn object) (calls, results []string)
	// native asks for the vendor's own form, which model takes, instead of the fallback; the late outputs of a call are results too.
	native         bool
	baseURL, model string
	// checkNative checks what was sent in the vendor's own form for items.
	checkNative func(t *testing.T, items []v1.Item, turns []object)
}

var asyncShapes = []asyncShape{
	{name: "chat completions", reply: ccReply, turnsAt: "messages", client: OpenAI, callsOf: func(turn object) (calls, results []string) {
		for _, call := range list(turn["tool_calls"]) {
			calls = append(calls, call["id"].(string))
		}
		if turn["role"] == "tool" {
			return nil, []string{turn["tool_call_id"].(string)}
		}
		if calls == nil {
			calls = []string{""}
		}
		return calls, nil
	}},
	{name: "messages", reply: messagesOKReply, turnsAt: "messages", client: Anthropic, callsOf: messagesCallsOf},
	{name: "messages, native", reply: messagesOKReply, turnsAt: "messages", client: Anthropic, callsOf: messagesCallsOf, native: true, baseURL: "https://api.anthropic.com", model: "claude-opus-5", checkNative: checkClaudesForm},
	{name: "responses", reply: responsesOKReply, turnsAt: "input", client: OpenAIResponses, callsOf: responsesCallsOf},
	{name: "responses, native", reply: responsesOKReply, turnsAt: "input", client: OpenAIResponses, callsOf: responsesCallsOf, native: true, baseURL: "https://api.openai.com", model: "gpt-6-astra", checkNative: checkOutputsInOrder},
	{name: "gemini", reply: `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`, turnsAt: "contents", client: Gemini, callsOf: func(turn object) (calls, results []string) {
		for _, part := range list(turn["parts"]) {
			switch {
			case part["functionCall"] != nil:
				calls = append(calls, part["functionCall"].(object)["id"].(string))
			case part["functionResponse"] != nil:
				results = append(results, part["functionResponse"].(object)["id"].(string))
			default:
				calls = append(calls, "")
			}
		}
		return calls, results
	}},
}

const messagesOKReply = `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`

func messagesCallsOf(turn object) (calls, results []string) {
	for _, block := range turn["content"].([]object) {
		switch block["type"] {
		case "tool_use":
			calls = append(calls, block["id"].(string))
		case "tool_result":
			results = append(results, block["tool_use_id"].(string))
		default:
			calls = append(calls, "")
		}
	}
	return calls, results
}

const responsesOKReply = `{"id":"r","object":"response","status":"completed","output":[]}`

func responsesCallsOf(turn object) (calls, results []string) {
	switch turn["type"] {
	case "function_call":
		return []string{turn["call_id"].(string)}, nil
	case "function_call_output":
		return nil, []string{turn["call_id"].(string)}
	}
	return []string{""}, nil
}

func list(v any) []object {
	items, _ := v.([]any)
	out := make([]object, len(items))
	for i := range items {
		out[i] = items[i].(object)
	}
	return out
}

// blocks reads Anthropic content without its cache breakpoints, which turn a text into a block.
func blocks(content any) []object {
	if text, ok := content.(string); ok {
		return []object{{"type": "text", "text": text}}
	}
	out := list(content)
	for _, b := range out {
		delete(b, "cache_control")
	}
	return out
}

type answer struct {
	reply string
	body  *string
}

func (a answer) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	*a.body = string(raw)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(a.reply)), Request: r}, nil
}

// sent returns the body a direct client sends for input and the turns in it.
func (s asyncShape) sent(t *testing.T, input []v1.Item) (body string, turns []object) {
	t.Helper()
	baseURL, req := "https://upstream.example", &v1.Request{Model: v1.ModelRefs{"m"}, OutputMode: v1.OutputModeSync, Input: input}
	if s.native {
		baseURL, req.Model = s.baseURL, v1.ModelRefs{s.model}
		req.Tools = &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{Name: "shell", Parameters: json.RawMessage(`{"type":"object"}`)}}}
		req.RequestConfig = &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: v1.AsyncToolsNative}}
	}
	c := s.client(baseURL, "sk", WithHTTPClient(&http.Client{Transport: answer{s.reply, &body}}))
	if _, err := c.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	var sent object
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	turns = list(sent[s.turnsAt])
	for _, turn := range turns {
		if strings.HasPrefix(s.name, "messages") {
			turn["content"] = blocks(turn["content"])
		}
	}
	return body, turns
}

// checkResultsFollowCalls is an upstream's own rule: after a turn with calls come their results, one each, and nothing else before the last of them. In a native form more results of an answered call follow later.
func (s asyncShape) checkResultsFollowCalls(t *testing.T, turns []object) {
	t.Helper()
	open, answered := map[string]bool{}, map[string]bool{}
	for i, turn := range turns {
		calls, results := s.callsOf(turn)
		for _, id := range results {
			late := s.native && answered[id]
			if !open[id] && !late {
				t.Fatalf("turn %d: a result for %s, which waits for none", i, id)
			}
			if late && len(open) > 0 {
				t.Fatalf("turn %d: a late result for %s stands between the calls %v and their results", i, id, open)
			}
			delete(open, id)
			answered[id] = true
		}
		for _, id := range calls {
			if id != "" {
				open[id] = true
			} else if len(open) > 0 {
				t.Fatalf("turn %d stands between the calls %v and their results: %v", i, open, turn)
			}
		}
	}
	if len(open) > 0 {
		t.Fatalf("the calls %v have no result", open)
	}
}

// Calls that progress and end in any order beside messages give every upstream a history it accepts, and what was sent before a visible reply is never changed by what comes after it.
func TestDirectClient_GeneratedHistoriesOfRunningCalls(t *testing.T) {
	for _, shape := range asyncShapes {
		t.Run(shape.name, func(t *testing.T) {
			for seed := range uint64(150) {
				h := histories.New(seed)
				body, whole := shape.sent(t, h.Items)
				if again, _ := shape.sent(t, histories.New(seed).Items); again != body {
					t.Fatalf("seed %d: the same history gave two bodies\n%s\n%s", seed, body, again)
				}
				// Natively relay writes no such message, so there is none to pass for.
				imitation := strings.Trim(quoteJSON(t, histories.Imitation), `"`)
				if got, want := strings.Count(body, imitation), strings.Count(quoteJSON(t, h.Items[:h.Plain]), imitation); !shape.native && got != want {
					t.Fatalf("seed %d: %d outputs read as a message of relay's, want only the %d sent before the first status: %s", seed, got, want, body)
				}
				shape.checkResultsFollowCalls(t, whole)
				if shape.native {
					shape.checkNative(t, h.Items, whole)
				}
				for _, end := range h.Ends {
					_, turns := shape.sent(t, h.Items[:end])
					if len(turns) > len(whole) {
						t.Fatalf("seed %d: %d turns for the first %d items, %d for all", seed, len(turns), end, len(whole))
					}
					if diff := cmp.Diff(turns, whole[:len(turns)]); diff != "" {
						t.Fatalf("seed %d: what was sent for the first %d items changed (-before +after):\n%s", seed, end, diff)
					}
				}
			}
		})
	}
}

// checkOutputsInOrder checks that each call got as many results as it has outputs, that each result holds the text of its output, and that the outputs of one call kept their order.
func checkOutputsInOrder(t *testing.T, items []v1.Item, turns []object) {
	t.Helper()
	results := map[string][]string{}
	for _, turn := range turns {
		if turn["type"] == "function_call_output" {
			id := turn["call_id"].(string)
			results[id] = append(results[id], quoteJSON(t, turn["output"]))
		}
	}
	for _, it := range items {
		out, ok := it.(*v1.FunctionCallOutput)
		if !ok {
			continue
		}
		if len(results[out.CallID]) == 0 {
			t.Fatalf("an output of %s was not sent as its result", out.CallID)
		}
		if got, want := results[out.CallID][0], strings.Trim(quoteJSON(t, out.Output), `"`); !strings.Contains(got, want) {
			t.Fatalf("a result of %s = %s, want it to hold %s", out.CallID, got, want)
		}
		results[out.CallID] = results[out.CallID][1:]
	}
	for id, more := range results {
		if len(more) > 0 {
			t.Fatalf("%s has results without an output: %v", id, more)
		}
	}
}

// checkClaudesForm checks Anthropic's own rules and relay's line: between two replies a call has one result and all results come before other content, the results of a call hold all its outputs in order, and the line follows exactly the user's messages of the harness turns that ended while a call ran.
func checkClaudesForm(t *testing.T, items []v1.Item, turns []object) {
	t.Helper()
	const line = "Do not call wait in that response."
	results, images := map[string]string{}, 0
	inTurn, other := map[string]bool{}, false
	asked := map[string]bool{}
	for i, turn := range turns {
		if turn["role"] == "assistant" {
			inTurn, other = map[string]bool{}, false
			continue
		}
		for _, block := range turn["content"].([]object) {
			if block["type"] != "tool_result" {
				other = true
				if text := block["text"].(string); strings.HasPrefix(text, "message ") {
					message, _, _ := strings.Cut(text, "\n")
					asked[message] = strings.Contains(text, line)
				}
				continue
			}
			id := block["tool_use_id"].(string)
			if other || inTurn[id] {
				t.Fatalf("turn %d: a result of %s after another one or after other content: %v", i, id, turn)
			}
			inTurn[id] = true
			images += strings.Count(quoteJSON(t, block["content"]), `"type":"image"`)
			results[id] += quoteJSON(t, block["content"])
		}
	}
	for i, it := range items {
		switch v := it.(type) {
		case *v1.FunctionCallOutput:
			text := v.Output
			for _, p := range v.Content {
				switch p := p.(type) {
				case *v1.TextPart:
					text = p.Text
				case *v1.ImagePart:
					images--
				}
			}
			_, after, found := strings.Cut(results[v.CallID], strings.Trim(quoteJSON(t, text), `"`))
			if !found {
				t.Fatalf("the output %q of %s is not in its results, or not in order", text, v.CallID)
			}
			results[v.CallID] = after
		case *v1.Message:
			if v.Role != v1.RoleUser {
				continue
			}
			end := i
			for end < len(items) && !fromModel(items[end]) {
				end++
			}
			text := v.Content[0].(*v1.TextPart).Text
			got, sent := asked[text]
			if want := len(v1.RunningCalls(items[:end])) > 0; !sent || got != want {
				t.Fatalf("%q sent %t with relay's line %t, want the line %t", text, sent, got, want)
			}
		}
	}
	if images != 0 {
		t.Fatalf("%d more images sent than the outputs have", images)
	}
}

func fromModel(it v1.Item) bool {
	switch v := it.(type) {
	case *v1.FunctionCallOutput:
		return false
	case *v1.Message:
		return v.Role == v1.RoleAssistant
	}
	return true
}

func quoteJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
