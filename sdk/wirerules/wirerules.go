// Package wirerules returns the v1.WireRules of upstreams that read the Chat Completions, Responses or Anthropic Messages shape differently from the shape's definition. Each rule comes from a polyfill with its own list: the form of a later system message from polyfill.SystemMessage, the field that carries prior reasoning back from polyfill.ReasoningField, the added user turn from polyfill.UserTurn, the setting of a cache lifetime from polyfill.CacheLifetime, and the place of the system prompt from polyfill.SystemPrompt. Relay's server and the SDK client both read them here, so a call made through relay and one made straight to the upstream send the same bytes.
//
// An upstream not listed gets zero rules. On Chat Completions a system message past the start of the conversation then goes out as a system message where it stands, as OpenAI defines it. On Messages such a system message goes out as a wrapped user turn, which every model accepts, while Anthropic takes a system message in place only on the models it lists. Out of scope: other wire shapes and applying the rules (v1.ApplyCanonicalRules and a v1.WireRulesSerializer do that).
package wirerules

import (
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// For returns the wire rules for a request in shape to t; zero for a shape without rules. A host that is not a known upstream itself takes the rules of the one its base URL points to, see polyfill.ListedHost.
func For(shape polyfill.Shape, t polyfill.Target) v1.WireRules {
	var rules v1.WireRules
	// A version that is what the shape does by itself needs no rule.
	switch version := polyfill.SystemMessage.Version(shape, t); {
	case shape == polyfill.ChatCompletions && version == polyfill.SystemAsUser:
		rules.SystemAsUser = true
	case shape == polyfill.Messages && version == polyfill.SystemInPlace:
		rules.SystemInPlace = true
	}
	switch polyfill.ReasoningField.Version(shape, t) {
	case polyfill.ReasoningContent:
		rules.ReasoningField = "reasoning_content"
	case polyfill.ReasoningContentAlways:
		rules.ReasoningField, rules.EmptyReasoning = "reasoning_content", true
	case polyfill.Reasoning:
		rules.ReasoningField = "reasoning"
	}
	rules.UserTurnRequired = polyfill.UserTurn.Version(shape, t) == polyfill.UserTurnAdded
	switch polyfill.CacheLifetime.Version(shape, t) {
	case polyfill.CacheRetention24h:
		rules.CacheLifetime = v1.CacheLifetimeLongOnly
	case polyfill.CacheOptions:
		rules.CacheLifetime = v1.CacheLifetimeOptions
	}
	rules.InstructionsAsMessage = polyfill.SystemPrompt.Version(shape, t) == polyfill.SystemPromptFirstMessage
	return rules
}

// ChatCompletions is For with the Chat Completions shape and a target known by its catalog host name, its base URL and the upstream model name, each of which may be empty.
func ChatCompletions(hostName, baseURL, upstreamModel string) v1.WireRules {
	return For(polyfill.ChatCompletions, polyfill.Target{Host: hostName, BaseURL: baseURL, UpstreamModel: upstreamModel})
}

// Messages is ChatCompletions for the Anthropic Messages shape.
func Messages(hostName, baseURL, upstreamModel string) v1.WireRules {
	return For(polyfill.Messages, polyfill.Target{Host: hostName, BaseURL: baseURL, UpstreamModel: upstreamModel})
}
