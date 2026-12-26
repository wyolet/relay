package adapterspecs

import (
	"github.com/wyolet/relay/sdk/polyfill"
	relayv1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// ChatCompletionsWireRules returns the Chat Completions wire rules for a request to t.
func ChatCompletionsWireRules(t polyfill.Target) relayv1.WireRules {
	return wirerules.For(polyfill.ChatCompletions, t)
}

// MessagesWireRules is ChatCompletionsWireRules for the Anthropic Messages shape.
func MessagesWireRules(t polyfill.Target) relayv1.WireRules {
	return wirerules.For(polyfill.Messages, t)
}
