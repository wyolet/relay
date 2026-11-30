package adapterspecs

import (
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/meta"
	relayv1 "github.com/wyolet/relay/sdk/v1"
)

func TestWireRulesFor(t *testing.T) {
	deepseek := relayv1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}
	for _, tc := range []struct {
		name, baseURL string
		want          relayv1.WireRules
	}{
		{"deepseek", "", deepseek},
		{"moonshotai", "https://api.moonshot.ai", relayv1.WireRules{ReasoningField: "reasoning_content"}},
		{"ollama-cloud", "https://ollama.com", relayv1.WireRules{ReasoningField: "reasoning"}},
		{"ollama-self", "http://localhost:11434", relayv1.WireRules{ReasoningField: "reasoning"}},
		{"mistral", "https://api.mistral.ai", relayv1.WireRules{}},
		{"openai", "https://api.openai.com", relayv1.WireRules{}},
		{"my-deepseek", "", relayv1.WireRules{}},
		{"my-deepseek", "https://api.deepseek.com/v1", deepseek},
		{"deepseek", "https://proxy.example", deepseek},
	} {
		h := &host.Host{Meta: meta.Metadata{Name: tc.name}, Spec: host.Spec{BaseURL: tc.baseURL}}
		if got := WireRulesFor(h, "m"); got != tc.want {
			t.Errorf("%s at %q: rules = %+v, want %+v", tc.name, tc.baseURL, got, tc.want)
		}
	}
	if got := WireRulesFor(nil, "m"); got != (relayv1.WireRules{}) {
		t.Errorf("nil host: rules = %+v, want none", got)
	}
}

// The openai spec's translator applies the rules its WireRules returns, so a re-serialization for a failover hop cannot fail on them.
func TestCCWireRulesSerialize(t *testing.T) {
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
	for _, name := range []string{"deepseek", "moonshotai", "ollama-cloud", "ollama-self"} {
		if _, err := rs.SerializeRequestWithRules(req, s.WireRules(&host.Host{Meta: meta.Metadata{Name: name}}, "m")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
