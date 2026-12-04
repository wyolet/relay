package adapterspecs

import (
	"github.com/wyolet/relay/pkg/catalogkind/host"
	relayv1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// ChatCompletionsWireRules returns the Chat Completions wire rules for upstreamModel on host h: the row for its catalog name, else the row for the host its base URL names, so an operator-created host pointing at a listed upstream reads it the same way.
func ChatCompletionsWireRules(h *host.Host, upstreamModel string) relayv1.WireRules {
	if h == nil {
		return relayv1.WireRules{}
	}
	return wirerules.ChatCompletions(h.Meta.Name, h.Spec.BaseURL, upstreamModel)
}

// MessagesWireRules is ChatCompletionsWireRules for the Anthropic Messages shape.
func MessagesWireRules(h *host.Host, upstreamModel string) relayv1.WireRules {
	if h == nil {
		return relayv1.WireRules{}
	}
	return wirerules.Messages(h.Meta.Name, h.Spec.BaseURL, upstreamModel)
}
