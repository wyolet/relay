package adapterspecs

import (
	"github.com/wyolet/relay/pkg/catalogkind/host"
	relayv1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// WireRulesFor returns the Chat Completions wire rules for upstreamModel on host h: the row for its catalog name, else the row for the host its base URL names, so an operator-created host pointing at a listed upstream reads it the same way.
func WireRulesFor(h *host.Host, upstreamModel string) relayv1.WireRules {
	if h == nil {
		return relayv1.WireRules{}
	}
	if rules := wirerules.ChatCompletionsByHostName(h.Meta.Name); rules != (relayv1.WireRules{}) {
		return rules
	}
	return wirerules.ChatCompletionsByBaseURL(h.Spec.BaseURL)
}
