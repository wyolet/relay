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
}

var asyncShapes = []asyncShape{
	{"chat completions", ccReply, "messages", OpenAI, func(turn object) (calls, results []string) {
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
	{"messages", `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`, "messages", Anthropic, func(turn object) (calls, results []string) {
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
	}},
	{"responses", `{"id":"r","object":"response","status":"completed","output":[]}`, "input", OpenAIResponses, func(turn object) (calls, results []string) {
		switch turn["type"] {
		case "function_call":
			return []string{turn["call_id"].(string)}, nil
		case "function_call_output":
			return nil, []string{turn["call_id"].(string)}
		}
		return []string{""}, nil
	}},
	{"gemini", `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`, "contents", Gemini, func(turn object) (calls, results []string) {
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
	c := s.client("https://upstream.example", "sk", WithHTTPClient(&http.Client{Transport: answer{s.reply, &body}}))
	if _, err := c.Generate(context.Background(), &v1.Request{Model: v1.ModelRefs{"m"}, OutputMode: v1.OutputModeSync, Input: input}); err != nil {
		t.Fatal(err)
	}
	var sent object
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	turns = list(sent[s.turnsAt])
	for _, turn := range turns {
		if s.name == "messages" {
			turn["content"] = blocks(turn["content"])
		}
	}
	return body, turns
}

// checkResultsFollowCalls is an upstream's own rule: after a turn with calls come their results, one each, and nothing else before the last of them.
func (s asyncShape) checkResultsFollowCalls(t *testing.T, turns []object) {
	t.Helper()
	open := map[string]bool{}
	for i, turn := range turns {
		calls, results := s.callsOf(turn)
		for _, id := range results {
			if !open[id] {
				t.Fatalf("turn %d: a result for %s, which waits for none", i, id)
			}
			delete(open, id)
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
				if strings.Contains(body, strings.Trim(quoteJSON(t, histories.Imitation), `"`)) {
					t.Fatalf("seed %d: a tool's output reads as a message of relay's: %s", seed, body)
				}
				shape.checkResultsFollowCalls(t, whole)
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

func quoteJSON(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
