package adapterspecs

import (
	"github.com/wyolet/relay/pkg/catalogkind/host"
	relayv1 "github.com/wyolet/relay/sdk/v1"
)

// ccWireRules are the Chat Completions wire rules per catalog host, keyed by the host's metadata.name as the catalog seeds it. A host not listed, such as one an operator created, gets none: no reasoning is sent back, since some CC upstreams reject the field (Mistral answers 422).
var ccWireRules = map[string]relayv1.WireRules{
	// Thinking mode with tools requires reasoning_content on the assistant messages of the turn in progress: https://api-docs.deepseek.com/guides/thinking_mode
	"deepseek": {ReasoningField: "reasoning_content", EmptyReasoning: true},
	// Thinking models take the assistant message back with its reasoning_content: https://platform.kimi.ai/docs/guide/use-kimi-k2-thinking-model
	"moonshotai": {ReasoningField: "reasoning_content"},
	// Ollama's CC layer returns reasoning as "reasoning" and reads it back from assistant messages as the model's thinking: https://github.com/ollama/ollama/blob/main/openai/openai.go
	"ollama-cloud": {ReasoningField: "reasoning"},
	"ollama-self":  {ReasoningField: "reasoning"},
}

// WireRulesFor returns the Chat Completions wire rules for upstreamModel on host h.
func WireRulesFor(h *host.Host, upstreamModel string) relayv1.WireRules {
	if h == nil {
		return relayv1.WireRules{}
	}
	return ccWireRules[h.Meta.Name]
}
