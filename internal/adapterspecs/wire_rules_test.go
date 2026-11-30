package adapterspecs

import (
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/meta"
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
		{"openai", "https://api.openai.com", "m", relayv1.WireRules{}},
		{"my-deepseek", "", "m", relayv1.WireRules{}},
		{"my-deepseek", "https://api.deepseek.com/v1", "m", deepseek},
		{"deepseek", "https://proxy.example", "m", deepseek},
	} {
		h := &host.Host{Meta: meta.Metadata{Name: tc.name}, Spec: host.Spec{BaseURL: tc.baseURL}}
		if got := ChatCompletionsWireRules(h, tc.model); got != tc.want {
			t.Errorf("%s at %q for %q: rules = %+v, want %+v", tc.name, tc.baseURL, tc.model, got, tc.want)
		}
	}
	if got := ChatCompletionsWireRules(nil, "m"); got != (relayv1.WireRules{}) {
		t.Errorf("nil host: rules = %+v, want none", got)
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
		h := &host.Host{Meta: meta.Metadata{Name: tc.name}, Spec: host.Spec{BaseURL: tc.baseURL}}
		if got := MessagesWireRules(h, tc.model); got != tc.want {
			t.Errorf("%s at %q for %q: rules = %+v, want %+v", tc.name, tc.baseURL, tc.model, got, tc.want)
		}
	}
	if got := MessagesWireRules(nil, "claude-opus-5"); got != (relayv1.WireRules{}) {
		t.Errorf("nil host: rules = %+v, want none", got)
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
		if _, err := rs.SerializeRequestWithRules(req, s.WireRules(&host.Host{Meta: meta.Metadata{Name: "anthropic"}}, model)); err != nil {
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
	for _, name := range []string{"deepseek", "moonshotai", "ollama-cloud", "ollama-self", "alibaba", "mistral", "xiaomi", "minimax", "google"} {
		if _, err := rs.SerializeRequestWithRules(req, s.WireRules(&host.Host{Meta: meta.Metadata{Name: name}}, "m")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
