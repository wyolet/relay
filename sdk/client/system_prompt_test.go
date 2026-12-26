package client

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/wyolet/relay/sdk/catalog"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// systemPromptRequest has instructions and a leading, a hoisted and a later system message.
func systemPromptRequest(model string, more ...v1.Item) *v1.Request {
	message := func(role v1.Role, text string, hoist bool) v1.Item {
		return &v1.Message{Role: role, Hoist: hoist, Content: []v1.Part{&v1.TextPart{Text: text}}}
	}
	input := []v1.Item{message(v1.RoleSystem, "leading", false), message(v1.RoleUser, "hi", false), message(v1.RoleSystem, "hoisted", true), message(v1.RoleSystem, "later", false)}
	return &v1.Request{Model: v1.ModelRefs{model}, Instructions: "base", Input: append(input, more...)}
}

const (
	inputAfterPrompt = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"leading"}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
		`{"type":"message","role":"developer","content":[{"type":"input_text","text":"later"}]}]`
	promptAsMessage      = `"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"base\nhoisted"}]},` + inputAfterPrompt
	promptAsInstructions = `"input":[` + inputAfterPrompt + `,"instructions":"base\nhoisted"`
)

var withPromptAsMessage = WithWireRules(v1.WireRules{InstructionsAsMessage: true})

func TestOpenAIResponses_SystemPromptByModel(t *testing.T) {
	const openaiURL, statelessTail = "https://api.openai.com", `,"store":false,"include":["reasoning.encrypted_content"]}`
	for _, tc := range []struct {
		name, host, baseURL, model string
		opts                       []Option
		want                       string
	}{
		{"gpt-6.2-sol on openai", "openai", openaiURL, "gpt-6.2-sol", nil, promptAsInstructions},
		{"gpt-9 on openai", "openai", openaiURL, "gpt-9", nil, promptAsInstructions},
		{"gpt-6.1-sol on openai", "openai", openaiURL, "gpt-6.1-sol", nil, promptAsInstructions},
		{"gpt-5.6-sol on openai", "openai", openaiURL, "gpt-5.6-sol", nil, promptAsInstructions},
		{"gpt-6.2-sol on chatgpt", "chatgpt", "https://chatgpt.com/backend-api/codex", "gpt-6.2-sol", nil, promptAsInstructions},
		{"gpt-6.2-sol on another host", "my-gateway", "https://gateway.example", "gpt-6.2-sol", nil, promptAsInstructions},
		{"with the rule set", "openai", openaiURL, "gpt-6.2-sol", []Option{withPromptAsMessage}, promptAsMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{{Name: tc.host, BaseURL: tc.baseURL, Models: []catalog.Binding{
				{Name: tc.model, MetadataName: "m", Adapter: "openai_responses", Providers: []string{"openai"}},
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			byName, byURL := &bodyCapture{}, &bodyCapture{}
			fromCatalog, err := ForFrom(cat, "m@"+tc.host, "sk", WithClient(append(tc.opts, WithHTTPClient(&http.Client{Transport: byName}))...))
			if err != nil {
				t.Fatal(err)
			}
			want := `{"model":"` + tc.model + `",` + tc.want + statelessTail
			if got := generateOn(t, fromCatalog, byName, systemPromptRequest(tc.model)); got != want {
				t.Errorf("by catalog name:\n got  %s\n want %s", got, want)
			}
			if got := generateOn(t, OpenAIResponses(tc.baseURL, "sk", append(tc.opts, WithHTTPClient(&http.Client{Transport: byURL}))...), byURL, systemPromptRequest(tc.model)); got != want {
				t.Errorf("by base URL:\n got  %s\n want %s", got, want)
			}
		})
	}
}

func TestOpenAI_SystemPromptStaysOnChatCompletions(t *testing.T) {
	sent := &bodyCapture{}
	req := systemPromptRequest("gpt-6.2-sol")
	if got, want := generateOn(t, OpenAI("https://api.openai.com", "sk", WithHTTPClient(&http.Client{Transport: sent})), sent, req), plainBody(t, req); got != want {
		t.Errorf("sent %s, want %s", got, want)
	}
}

// With the system prompt sent as a message, each turn's body begins with the whole input of the turn before, so the upstream reads it from its cache.
func TestOpenAIResponses_SystemPromptKeepsThePrefix(t *testing.T) {
	var before []json.RawMessage
	var more []v1.Item
	for turn := range 3 {
		sent := &bodyCapture{}
		body := generateOn(t, OpenAIResponses("https://api.openai.com", "sk", withPromptAsMessage, WithHTTPClient(&http.Client{Transport: sent})), sent, systemPromptRequest("gpt-6.2-sol", more...))
		var wire struct{ Input []json.RawMessage }
		if err := json.Unmarshal([]byte(body), &wire); err != nil {
			t.Fatal(err)
		}
		if len(wire.Input) != 4+2*turn || !strings.Contains(string(wire.Input[0]), `base\nhoisted`) {
			t.Fatalf("turn %d: input %s", turn, wire.Input)
		}
		if !slices.EqualFunc(before, wire.Input[:len(before)], func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
			t.Errorf("turn %d begins with %s, want %s", turn, wire.Input[:len(before)], before)
		}
		before = wire.Input
		more = append(more,
			&v1.Message{Role: v1.RoleAssistant, Content: []v1.Part{&v1.OutputTextPart{Text: "Hello."}}},
			&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "go on"}}})
	}
}

// The placeholder is replaced before the system prompt becomes the first message, in the instructions and in a hoisted message.
func TestOpenAIResponses_AsyncToolsPlaceholderInThePromptAsMessage(t *testing.T) {
	const start = "How tool calls work here: a call that ends quickly returns its "
	for asked, paragraph := range map[v1.AsyncTools]string{
		v1.AsyncToolsNative:   start + "result directly.",
		v1.AsyncToolsFallback: start + "output directly.",
	} {
		t.Run(string(asked), func(t *testing.T) {
			sent := &bodyCapture{}
			req := systemPromptRequest("gpt-6.2-sol")
			req.RequestConfig = &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: asked}}
			req.Instructions = "I: " + v1.AsyncToolsPlaceholder
			req.Input[2].(*v1.Message).Content = []v1.Part{&v1.TextPart{Text: "H: " + v1.AsyncToolsPlaceholder}}

			body := generateOn(t, OpenAIResponses("https://api.openai.com", "sk", withPromptAsMessage, WithHTTPClient(&http.Client{Transport: sent})), sent, req)

			var wire struct {
				Instructions string
				Input        []struct {
					Role    string
					Content []struct{ Text string }
				}
			}
			if err := json.Unmarshal([]byte(body), &wire); err != nil {
				t.Fatal(err)
			}
			if wire.Instructions != "" || len(wire.Input) == 0 || wire.Input[0].Role != "developer" || len(wire.Input[0].Content) != 1 {
				t.Fatalf("sent %s, want the system prompt as the first developer message", body)
			}
			text := wire.Input[0].Content[0].Text
			if !strings.HasPrefix(text, "I: "+paragraph) || !strings.Contains(text, "\nH: "+paragraph) || strings.Contains(text, "{{relay.") {
				t.Errorf("first message %q, want %q in both places of the placeholder", text, paragraph)
			}
		})
	}
}
