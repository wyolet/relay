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
	for name, want := range map[string]relayv1.WireRules{
		"deepseek":     {ReasoningField: "reasoning_content", EmptyReasoning: true},
		"moonshotai":   {ReasoningField: "reasoning_content"},
		"ollama-cloud": {ReasoningField: "reasoning"},
		"ollama-self":  {ReasoningField: "reasoning"},
		"mistral":      {},
		"openai":       {},
		"my-deepseek":  {},
	} {
		if got := WireRulesFor(&host.Host{Meta: meta.Metadata{Name: name}}, "m"); got != want {
			t.Errorf("%s: rules = %+v, want %+v", name, got, want)
		}
	}
	if got := WireRulesFor(nil, "m"); got != (relayv1.WireRules{}) {
		t.Errorf("nil host: rules = %+v, want none", got)
	}
}

// Every row is one the Chat Completions translator applies, so a re-serialization for a failover hop cannot fail on its rules.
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
	for name, rules := range ccWireRules {
		if _, err := rs.SerializeRequestWithRules(req, rules); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
