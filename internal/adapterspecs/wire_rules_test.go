package adapterspecs

import (
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/polyfill"
	relayv1 "github.com/wyolet/relay/sdk/v1"
)

func TestChatCompletionsWireRules(t *testing.T) {
	deepseek := relayv1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}
	ollama := relayv1.WireRules{ReasoningField: "reasoning", UserTurnRequired: true}
	for _, tc := range []struct {
		name, baseURL, model string
		want                 relayv1.WireRules
	}{
		{"deepseek", "", "m", deepseek},
		{"moonshotai", "https://api.moonshot.ai", "m", relayv1.WireRules{ReasoningField: "reasoning_content"}},
		{"ollama-cloud", "https://ollama.com", "m", ollama},
		{"ollama-self", "http://localhost:11434", "m", ollama},
		{"ollama-self", "http://localhost:11434", "qwen3.6:27b", relayv1.WireRules{ReasoningField: "reasoning", SystemAsUser: true, UserTurnRequired: true}},
		{"mistral", "https://api.mistral.ai", "m", relayv1.WireRules{SystemAsUser: true}},
		{"openai", "https://api.openai.com", "gpt-5.4", relayv1.WireRules{}},
		{"my-deepseek", "", "m", relayv1.WireRules{}},
		{"my-deepseek", "https://api.deepseek.com/v1", "m", deepseek},
		{"deepseek", "https://proxy.example", "m", deepseek},
	} {
		if got := ChatCompletionsWireRules(polyfill.Target{Host: tc.name, BaseURL: tc.baseURL, UpstreamModel: tc.model}); got != tc.want {
			t.Errorf("%s at %q for %q: rules = %+v, want %+v", tc.name, tc.baseURL, tc.model, got, tc.want)
		}
	}
}

func TestResponsesWireRules(t *testing.T) {
	s := adapter.NewRegistry(Specs()...).Spec(adapters.OpenAIResponses)
	for _, tc := range []struct {
		name, baseURL, model string
		want                 relayv1.WireRules
	}{
		{"openai", "https://api.openai.com", "gpt-5.6-sol", relayv1.WireRules{CacheLifetime: relayv1.CacheLifetimeOptions}},
		{"my-openai", "https://api.openai.com/v1", "gpt-9", relayv1.WireRules{CacheLifetime: relayv1.CacheLifetimeOptions}},
		{"openai", "https://api.openai.com", "gpt-6.2-sol", relayv1.WireRules{CacheLifetime: relayv1.CacheLifetimeOptions}},
		{"openai", "https://api.openai.com", "gpt-5.5", relayv1.WireRules{CacheLifetime: relayv1.CacheLifetimeLongOnly}},
		{"openai", "https://api.openai.com", "gpt-5.4", relayv1.WireRules{}},
		{"my-gateway", "https://gateway.example", "gpt-5.6-sol", relayv1.WireRules{}},
	} {
		if got := s.WireRules(polyfill.Target{Host: tc.name, BaseURL: tc.baseURL, UpstreamModel: tc.model}); got != tc.want {
			t.Errorf("%s at %q for %q: rules = %+v, want %+v", tc.name, tc.baseURL, tc.model, got, tc.want)
		}
	}
}

func TestMessagesWireRules(t *testing.T) {
	inPlace := relayv1.WireRules{SystemInPlace: true}
	for _, tc := range []struct {
		name, baseURL, model string
		want                 relayv1.WireRules
	}{
		{"anthropic", "https://api.anthropic.com", "claude-opus-4-8", inPlace},
		{"anthropic", "https://api.anthropic.com", "claude-sonnet-5-5", inPlace},
		{"anthropic", "https://api.anthropic.com", "claude-opus-4-7", relayv1.WireRules{}},
		{"anthropic", "https://api.anthropic.com", "claude-sonnet-5", relayv1.WireRules{}},
		{"my-gateway", "https://api.anthropic.com/", "claude-fable-5-2", inPlace},
		{"minimax", "https://api.minimax.io/anthropic", "MiniMax-M3", relayv1.WireRules{}},
		{"deepseek", "https://api.deepseek.com/anthropic", "deepseek-flash", relayv1.WireRules{}},
		{"google-vertex", "https://aiplatform.googleapis.com", "claude-opus-4-8", relayv1.WireRules{}},
	} {
		if got := MessagesWireRules(polyfill.Target{Host: tc.name, BaseURL: tc.baseURL, UpstreamModel: tc.model}); got != tc.want {
			t.Errorf("%s at %q for %q: rules = %+v, want %+v", tc.name, tc.baseURL, tc.model, got, tc.want)
		}
	}
}

// The catalog's names decide where the address or the upstream name says otherwise: an operator's own Qwen model sent under another name, and a host named after one upstream at the address of another.
func TestWireRules_CatalogNames(t *testing.T) {
	qwen := polyfill.Target{Providers: []string{"alibaba"}, Model: "qwen3-8b", UpstreamModel: "hf.co/Qwen/Qwen3-8B-GGUF", Host: "ollama-self", BaseURL: "http://localhost:11434"}
	if got, want := ChatCompletionsWireRules(qwen), (relayv1.WireRules{ReasoningField: "reasoning", SystemAsUser: true, UserTurnRequired: true}); got != want {
		t.Errorf("qwen3-8b sent as %q: rules = %+v, want %+v", qwen.UpstreamModel, got, want)
	}
	named := polyfill.Target{Host: "anthropic", BaseURL: "https://api.deepseek.com", UpstreamModel: "deepseek-flash"}
	if got := ChatCompletionsWireRules(named); got != (relayv1.WireRules{}) {
		t.Errorf("host anthropic at %s: rules = %+v, want none", named.BaseURL, got)
	}
}

// The anthropic spec's translator applies the rules its WireRules returns, so a re-serialization for a failover hop cannot fail on them; the vertex_anthropic spec has none, so Claude on Vertex keeps the wrapped form.
func TestMessagesWireRulesSerialize(t *testing.T) {
	reg := adapter.NewRegistry(Specs()...)
	s := reg.Spec(adapters.Anthropic)
	if s.WireRules == nil {
		t.Fatal("the anthropic spec has no wire rules")
	}
	rs, ok := s.Translator.(relayv1.WireRulesSerializer)
	if !ok {
		t.Fatalf("translator %T does not apply wire rules", s.Translator)
	}
	req := &relayv1.Request{Model: relayv1.ModelRefs{"claude-opus-5"}, Input: []relayv1.Item{
		&relayv1.Message{Role: relayv1.RoleUser, Content: []relayv1.Part{&relayv1.TextPart{Text: "hi"}}},
	}}
	for _, model := range []string{"claude-opus-5", "claude-opus-4-7"} {
		if _, err := rs.SerializeRequestWithRules(req, s.WireRules(polyfill.Target{Host: "anthropic", UpstreamModel: model})); err != nil {
			t.Errorf("%s: %v", model, err)
		}
	}
	if reg.Spec(adapters.VertexAnthropic).WireRules != nil {
		t.Error("the vertex_anthropic spec has wire rules")
	}
}

// The openai spec's translator applies the rules its WireRules returns, so a re-serialization for a failover hop cannot fail on them.
func TestChatCompletionsWireRulesSerialize(t *testing.T) {
	s := adapter.NewRegistry(Specs()...).Spec(adapters.OpenAI)
	if s.WireRules == nil {
		t.Fatal("the openai spec has no wire rules")
	}
	rs, ok := s.Translator.(relayv1.WireRulesSerializer)
	if !ok {
		t.Fatalf("translator %T does not apply wire rules", s.Translator)
	}
	req := &relayv1.Request{Model: relayv1.ModelRefs{"m"}, Input: []relayv1.Item{
		&relayv1.Message{Role: relayv1.RoleUser, Content: []relayv1.Part{&relayv1.TextPart{Text: "hi"}}},
	}}
	for _, name := range []string{"deepseek", "moonshotai", "ollama-cloud", "ollama-self", "alibaba", "mistral", "xiaomi", "minimax", "google", "openai"} {
		if _, err := rs.SerializeRequestWithRules(req, s.WireRules(polyfill.Target{Host: name, UpstreamModel: "m"})); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
