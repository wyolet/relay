package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/wyolet/relay/sdk/adapters/openai"
	"github.com/wyolet/relay/sdk/catalog"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// bodyCapture is an http.RoundTripper that keeps each request body and answers with ccReply, so a client aimed at a real upstream address never dials it.
type bodyCapture struct{ bodies []string }

func (b *bodyCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	b.bodies = append(b.bodies, string(raw))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(ccReply)), Request: r}, nil
}

func (b *bodyCapture) only(t *testing.T) string {
	t.Helper()
	if len(b.bodies) != 1 {
		t.Fatalf("%d requests, want 1", len(b.bodies))
	}
	return b.bodies[0]
}

// thinkingHistory is a thinking-mode history with one tool whose last item is a system message after the assistant's answer: the shape DeepSeek rejects without reasoning_content on the assistant message.
func thinkingHistory(reasoning ...v1.Item) *v1.Request {
	input := []v1.Item{
		&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "Be brief."}}},
		&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}},
	}
	input = append(input, reasoning...)
	input = append(input,
		&v1.Message{Role: v1.RoleAssistant, Content: []v1.Part{&v1.OutputTextPart{Text: "Hello."}}},
		&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "the build finished"}}},
	)
	return &v1.Request{
		Model:       v1.ModelRefs{"deepseek-reasoner"},
		ModelConfig: map[string]*v1.ModelOpts{"deepseek-reasoner": {Reasoning: &v1.ReasoningConfig{Effort: "high"}}},
		Tools:       &v1.ToolsConfig{Definitions: []v1.Tool{&v1.FunctionTool{Name: "noop", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}}},
		Input:       input,
	}
}

// sentAssistant is the one assistant message of a recorded Chat Completions body.
func sentAssistant(t *testing.T, body string) map[string]any {
	t.Helper()
	var wire struct{ Messages []map[string]any }
	if err := json.Unmarshal([]byte(body), &wire); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, m := range wire.Messages {
		if m["role"] == "assistant" {
			out = append(out, m)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%d assistant messages in %s, want 1", len(out), body)
	}
	return out[0]
}

// plainBody is req as the Chat Completions translator renders a Generate call with no wire rules.
func plainBody(t *testing.T, req *v1.Request) string {
	t.Helper()
	r := *req
	r.OutputMode = v1.OutputModeSync
	b, err := openai.CCTranslator{}.SerializeRequest(&r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func generateOn(t *testing.T, c *Client, sent *bodyCapture, req *v1.Request) string {
	t.Helper()
	if _, err := c.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	return sent.only(t)
}

func TestOpenAI_WireRulesByBaseURL(t *testing.T) {
	thought := &v1.Reasoning{ID: "rs_1", Content: "pondered"}
	for _, tc := range []struct {
		name    string
		baseURL string
		req     *v1.Request
		opts    []Option
		field   string
		value   string
	}{
		{name: "deepseek sends an empty field without reasoning", baseURL: "https://api.deepseek.com", req: thinkingHistory(), field: "reasoning_content", value: ""},
		{name: "deepseek sends the reasoning back", baseURL: "https://api.deepseek.com/", req: thinkingHistory(thought), field: "reasoning_content", value: "pondered"},
		{name: "ollama cloud names the field reasoning", baseURL: "https://ollama.com", req: thinkingHistory(thought), field: "reasoning", value: "pondered"},
		{name: "WithWireRules for an address the lists cannot know", baseURL: "http://gpu-box.lan:11434", req: thinkingHistory(thought),
			opts: []Option{WithWireRules(v1.WireRules{ReasoningField: "reasoning"})}, field: "reasoning", value: "pondered"},
		{name: "WithWireRules replaces the lists' answer", baseURL: "https://api.deepseek.com", req: thinkingHistory(thought),
			opts: []Option{WithWireRules(v1.WireRules{ReasoningField: "reasoning"})}, field: "reasoning", value: "pondered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &bodyCapture{}
			c := OpenAI(tc.baseURL, "sk", append([]Option{WithHTTPClient(&http.Client{Transport: sent})}, tc.opts...)...)
			got := sentAssistant(t, generateOn(t, c, sent, tc.req))
			if v, ok := got[tc.field]; !ok || v != tc.value {
				t.Errorf("assistant message %v: %s = %v (present %v), want %q", got, tc.field, v, ok, tc.value)
			}
			for _, other := range []string{"reasoning", "reasoning_content"} {
				if _, ok := got[other]; ok && other != tc.field {
					t.Errorf("assistant message %v also carries %s", got, other)
				}
			}
		})
	}
}

// A base URL the lists do not know, and an explicit zero override of one they do, send the bytes the translator renders without rules.
func TestOpenAI_NoWireRules(t *testing.T) {
	req := thinkingHistory(&v1.Reasoning{Content: "pondered"})
	for name, c := range map[string]func(http.RoundTripper) *Client{
		"unlisted base URL": func(rt http.RoundTripper) *Client {
			return OpenAI("https://example.com", "sk", WithHTTPClient(&http.Client{Transport: rt}))
		},
		"zero WithWireRules on a listed one": func(rt http.RoundTripper) *Client {
			return OpenAI("https://api.deepseek.com", "sk", WithHTTPClient(&http.Client{Transport: rt}), WithWireRules(v1.WireRules{}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			sent := &bodyCapture{}
			if got, want := generateOn(t, c(sent), sent, req), plainBody(t, req); got != want {
				t.Errorf("body\n got  %s\n want %s", got, want)
			}
		})
	}
}

func TestNew_WireRules(t *testing.T) {
	sent := &bodyCapture{}
	c := New(openai.CCTranslator{}, "https://api.moonshot.ai", "/v1/chat/completions", "sk", WithHTTPClient(&http.Client{Transport: sent}))
	if got := sentAssistant(t, generateOn(t, c, sent, thinkingHistory(&v1.Reasoning{Content: "pondered"}))); got["reasoning_content"] != "pondered" {
		t.Errorf("assistant message %v, want the reasoning in reasoning_content", got)
	}

	sent = &bodyCapture{}
	assertSentWithoutRules(t, Anthropic("https://api.deepseek.com/anthropic", "sk", WithHTTPClient(&http.Client{Transport: sent})), sent)

	c = Gemini("https://example.com", "sk", WithHTTPClient(&http.Client{Transport: &bodyCapture{}}), WithWireRules(v1.WireRules{ReasoningField: "reasoning"}))
	if _, err := c.Generate(context.Background(), thinkingHistory()); err == nil || !strings.Contains(err.Error(), "does not apply wire rules") {
		t.Errorf("rules on a translator that cannot apply them: err = %v", err)
	}

	c = Anthropic("https://example.com", "sk", WithHTTPClient(&http.Client{Transport: &bodyCapture{}}), WithWireRules(v1.WireRules{ReasoningField: "reasoning"}))
	if _, err := c.Generate(context.Background(), thinkingHistory()); err == nil || !strings.Contains(err.Error(), "do not apply to Messages") {
		t.Errorf("a rule the Messages shape cannot apply: err = %v", err)
	}
}

// laterSystem is a Messages conversation for model whose last item is a system message after a user turn.
func laterSystem(model string) *v1.Request {
	return &v1.Request{Model: v1.ModelRefs{model}, Instructions: "Be brief.", Input: []v1.Item{
		&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}},
		&v1.Message{Role: v1.RoleAssistant, Content: []v1.Part{&v1.OutputTextPart{Text: "Hello."}}},
		&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "again"}}},
		&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "now in French"}}},
	}}
}

// lastSentMessage sends req through c and returns the last message of the recorded Messages body; the Chat Completions reply bodyCapture answers with need not parse.
func lastSentMessage(t *testing.T, c *Client, sent *bodyCapture, req *v1.Request) map[string]any {
	t.Helper()
	if _, err := c.Generate(context.Background(), req); err != nil && strings.Contains(err.Error(), "serialize") {
		t.Fatalf("Generate: %v", err)
	}
	var wire struct{ Messages []map[string]any }
	if err := json.Unmarshal([]byte(sent.only(t)), &wire); err != nil {
		t.Fatal(err)
	}
	return wire.Messages[len(wire.Messages)-1]
}

// An Anthropic client looks its Messages rules up per request by its model: a model Anthropic lists takes a later system message in place, another takes it as a wrapped user turn.
func TestAnthropic_WireRulesByModel(t *testing.T) {
	inPlace := map[string]any{"role": "system", "content": "now in French"}
	wrapped := map[string]any{"role": "user", "content": v1.WrapSystemMarker("now in French")}
	for _, tc := range []struct {
		name, baseURL, model string
		opts                 []Option
		want                 map[string]any
	}{
		{name: "listed model", baseURL: "https://api.anthropic.com", model: "claude-opus-5", want: inPlace},
		{name: "unlisted model", baseURL: "https://api.anthropic.com", model: "claude-opus-4-7", want: wrapped},
		{name: "another Messages upstream", baseURL: "https://api.minimax.io/anthropic", model: "claude-opus-5", want: wrapped},
		{name: "WithWireRules for a gateway the lists cannot know", baseURL: "https://gateway.example", model: "claude-opus-5",
			opts: []Option{WithWireRules(v1.WireRules{SystemInPlace: true})}, want: inPlace},
		{name: "zero WithWireRules on a listed model", baseURL: "https://api.anthropic.com", model: "claude-opus-5",
			opts: []Option{WithWireRules(v1.WireRules{})}, want: wrapped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &bodyCapture{}
			c := Anthropic(tc.baseURL, "sk", append([]Option{WithHTTPClient(&http.Client{Transport: sent})}, tc.opts...)...)
			if got := lastSentMessage(t, c, sent, laterSystem(tc.model)); got["role"] != tc.want["role"] || got["content"] != tc.want["content"] {
				t.Errorf("last message %v, want %v", got, tc.want)
			}
		})
	}
}

// A client built by For takes the Messages rules of its catalog host, whatever base URL it is sent to.
func TestForFrom_MessagesWireRules(t *testing.T) {
	cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{
		{Name: "anthropic", BaseURL: "https://api.anthropic.com", Models: []catalog.Binding{
			{MetadataName: "claude-sonnet-5-5", Adapter: "anthropic", Name: "claude-sonnet-5-5"},
			{MetadataName: "claude-sonnet-5", Adapter: "anthropic", Name: "claude-sonnet-5"},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for ref, wantRole := range map[string]string{"claude-sonnet-5-5": "system", "claude-sonnet-5": "user"} {
		t.Run(ref, func(t *testing.T) {
			sent := &bodyCapture{}
			c, err := ForFrom(cat, ref, "sk", WithBaseURL("https://proxy.example"), WithClient(WithHTTPClient(&http.Client{Transport: sent})))
			if err != nil {
				t.Fatal(err)
			}
			if got := lastSentMessage(t, c, sent, laterSystem(ref)); got["role"] != wantRole {
				t.Errorf("last message %v, want role %s", got, wantRole)
			}
		})
	}
}

func TestForFrom_WireRules(t *testing.T) {
	cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{
		{Name: "deepseek", BaseURL: "https://api.deepseek.com", Models: []catalog.Binding{
			{MetadataName: "deepseek-reasoner", Adapter: "openai", Name: "deepseek-reasoner"},
			{MetadataName: "deepseek-reasoner-messages", Adapter: "anthropic", Name: "deepseek-reasoner-messages"},
		}},
		{Name: "my-gateway", BaseURL: "https://api.deepseek.com/v1", Models: []catalog.Binding{
			{MetadataName: "gateway-reasoner", Adapter: "openai", Name: "deepseek-reasoner"},
		}},
		{Name: "elsewhere", BaseURL: "https://example.com", Models: []catalog.Binding{
			{MetadataName: "other-reasoner", Adapter: "openai", Name: "deepseek-reasoner"},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		ref  string
		opts []TargetOption
		want any
	}{
		{name: "the catalog host's rules", ref: "deepseek-reasoner@deepseek", want: ""},
		{name: "the catalog host's rules behind WithBaseURL", ref: "deepseek-reasoner@deepseek", opts: []TargetOption{WithBaseURL("https://proxy.example")}, want: ""},
		{name: "an unlisted host at a listed address", ref: "gateway-reasoner", want: ""},
		{name: "an unlisted host and address", ref: "other-reasoner", want: nil},
		{name: "WithWireRules through WithClient", ref: "deepseek-reasoner@deepseek", opts: []TargetOption{WithClient(WithWireRules(v1.WireRules{}))}, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &bodyCapture{}
			c, err := ForFrom(cat, tc.ref, "sk", append(tc.opts, WithClient(WithHTTPClient(&http.Client{Transport: sent})))...)
			if err != nil {
				t.Fatal(err)
			}
			if got := sentAssistant(t, generateOn(t, c, sent, thinkingHistory()))["reasoning_content"]; got != tc.want {
				t.Errorf("reasoning_content = %#v, want %#v", got, tc.want)
			}
		})
	}

	sent := &bodyCapture{}
	c, err := ForFrom(cat, "deepseek-reasoner-messages", "sk", WithClient(WithHTTPClient(&http.Client{Transport: sent})))
	if err != nil {
		t.Fatal(err)
	}
	assertSentWithoutRules(t, c, sent)
}

// assertSentWithoutRules checks that c, a client of a shape other than Chat Completions, sends its request rather than failing on wire rules; the Chat Completions reply bodyCapture answers with need not parse.
func assertSentWithoutRules(t *testing.T, c *Client, sent *bodyCapture) {
	t.Helper()
	if _, err := c.Generate(context.Background(), thinkingHistory()); err != nil && strings.Contains(err.Error(), "wire rules") {
		t.Fatalf("Generate: %v", err)
	}
	if len(sent.bodies) != 1 {
		t.Errorf("%d requests sent, want 1", len(sent.bodies))
	}
}

// The rules are looked up per request by its model: at the same address a Qwen model takes a later system message as a wrapped user turn, another model as a system message.
func TestOpenAI_WireRulesByModel(t *testing.T) {
	for model, want := range map[string]map[string]any{
		"qwen3.6:27b": {"role": "user", "content": v1.WrapSystemMarker("the build finished")},
		"Qwen3.5:9b":  {"role": "user", "content": v1.WrapSystemMarker("the build finished")},
		"gemma4:31b":  {"role": "system", "content": "the build finished"},
		"kimi-k3":     {"role": "system", "content": "the build finished"},
	} {
		t.Run(model, func(t *testing.T) {
			sent := &bodyCapture{}
			c := OpenAI("https://ollama.com", "sk", WithHTTPClient(&http.Client{Transport: sent}))
			req := thinkingHistory()
			req.Model = v1.ModelRefs{model}
			var wire struct{ Messages []map[string]any }
			if err := json.Unmarshal([]byte(generateOn(t, c, sent, req)), &wire); err != nil {
				t.Fatal(err)
			}
			last := wire.Messages[len(wire.Messages)-1]
			if last["role"] != want["role"] || last["content"] != want["content"] {
				t.Errorf("last message %v, want %v", last, want)
			}
		})
	}
}

// The catalog's names for the model a client was built for say nothing about another upstream name.
func TestForFrom_TargetNamesTheModelSent(t *testing.T) {
	cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{{Name: "bedrock", BaseURL: "https://bedrock.example", Models: []catalog.Binding{
		{MetadataName: "claude-opus-5", Name: "anthropic.claude-opus-5-v1:0", Adapter: "anthropic", Providers: []string{"anthropic"}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := ForFrom(cat, "claude-opus-5", "sk")
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]polyfill.Target{
		"anthropic.claude-opus-5-v1:0": {Providers: []string{"anthropic"}, Model: "claude-opus-5", UpstreamModel: "anthropic.claude-opus-5-v1:0", Host: "bedrock", BaseURL: "https://bedrock.example"},
		"another-model":                {UpstreamModel: "another-model", Host: "bedrock", BaseURL: "https://bedrock.example"},
	} {
		if got := c.targetFor(model); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: target = %+v, want %+v", model, got, want)
		}
	}
}

// Replacing the upstream name of a client built from the catalog leaves nothing of the catalog model: the form is the one the new name gets.
func TestForFrom_ReplacedUpstreamModelPicksTheSystemForm(t *testing.T) {
	cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{{Name: "anthropic", BaseURL: "https://api.anthropic.com", Models: []catalog.Binding{
		{MetadataName: "claude-opus-5", Name: "claude-opus-5", Adapter: "anthropic", Providers: []string{"anthropic"}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		opts []TargetOption
		role string
	}{
		{"catalog model", nil, "system"},
		{"replaced by an unlisted one", []TargetOption{WithUpstreamModel("claude-opus-4-7")}, "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &bodyCapture{}
			c, err := ForFrom(cat, "claude-opus-5", "sk", append(tc.opts, WithClient(WithHTTPClient(&http.Client{Transport: sent})))...)
			if err != nil {
				t.Fatal(err)
			}
			if got := lastSentMessage(t, c, sent, laterSystem("claude-opus-5")); got["role"] != tc.role {
				t.Errorf("last message %v, want role %s", got, tc.role)
			}
		})
	}
}

// Rules a caller sets go to the translator as they are: SystemAsUser is what Messages does by itself, and Gemini's translator takes no rules.
func TestWithWireRules_SystemAsUser(t *testing.T) {
	rules := WithWireRules(v1.WireRules{SystemAsUser: true})
	body := func(opts ...Option) string {
		sent := &bodyCapture{}
		c := Anthropic("https://gateway.example", "sk", append(opts, WithHTTPClient(&http.Client{Transport: sent}))...)
		lastSentMessage(t, c, sent, laterSystem("claude-opus-5"))
		return sent.bodies[0]
	}
	if got, want := body(rules), body(); got != want {
		t.Errorf("Messages body\n got  %s\n want %s", got, want)
	}
	c := Gemini("https://example.com", "sk", WithHTTPClient(&http.Client{Transport: &bodyCapture{}}), rules)
	if _, err := c.Generate(context.Background(), laterSystem("m")); err == nil || !strings.Contains(err.Error(), "does not apply wire rules") {
		t.Errorf("Gemini: err = %v, want the rules refused", err)
	}
}
