// Package wirerules returns the v1.WireRules of upstreams that read the Chat Completions or Anthropic Messages shape differently from the shape's definition. Which field carries prior reasoning back comes from polyfill.ReasoningField, the other rules from a table by catalog host name, optionally narrowed to upstream model names. Relay's server and the SDK client both read them here, so a call made through relay and one made straight to the upstream send the same bytes.
//
// An upstream not listed gets zero rules. On Chat Completions a system message past the start of the conversation then goes out as a system message where it stands, as OpenAI defines it. On Messages such a system message goes out as a wrapped user turn, which every model accepts, while Anthropic takes a system message in place only on the models it lists. Out of scope: other wire shapes and applying the rules (a v1.WireRulesSerializer does that).
package wirerules

import (
	"slices"
	"strings"

	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

type upstream struct {
	hostNames []string
	// modelPrefixes narrows the row to upstream model names starting with one of them, compared case-insensitively; empty matches every model.
	modelPrefixes []string
	rules         v1.WireRules
}

var chatCompletions = []upstream{
	// Qwen 3.5 and 3.6 chat templates raise "System message must be at the beginning." on a later system message: https://huggingface.co/Qwen/Qwen3.5-9B/raw/main/chat_template.jinja
	{hostNames: []string{"ollama-cloud", "ollama-self"}, modelPrefixes: []string{"qwen"}, rules: v1.WireRules{SystemAsUser: true, UserTurnRequired: true}},
	// Ollama Cloud answers a request of system messages only with no text and finish_reason "load".
	{hostNames: []string{"ollama-cloud", "ollama-self"}, rules: v1.WireRules{UserTurnRequired: true}},
	// DashScope serves Qwen models, whose chat templates reject a later system message (see the Qwen row above): https://www.alibabacloud.com/help/en/model-studio/qwen-api-via-openai-chat-completions
	{hostNames: []string{"alibaba"}, rules: v1.WireRules{SystemAsUser: true}},
	// Mistral documents the system prompt at the beginning of the conversation only: https://docs.mistral.ai/llms/inference/conversations/chat-completion/prompting/llms.txt
	{hostNames: []string{"mistral"}, rules: v1.WireRules{SystemAsUser: true}},
	// MiMo documents the system role but not where it may stand: https://mimo.mi.com/docs/en-US/quick-start/faq/api-integration
	{hostNames: []string{"xiaomi"}, rules: v1.WireRules{SystemAsUser: true}},
	// MiniMax documents no system message past the start of the conversation; its message roles list none: https://platform.minimax.io/docs/api-reference/text-chat-anthropic
	{hostNames: []string{"minimax"}, rules: v1.WireRules{SystemAsUser: true}},
	// Gemini has no system role in contents ("Must be either 'user' or 'model'"), so its OpenAI layer cannot keep a later system message in place: https://ai.google.dev/api/caching
	{hostNames: []string{"google"}, rules: v1.WireRules{SystemAsUser: true}},
}

var messages = []upstream{
	// A role "system" message in messages is honoured in place on these models only, and is a 400 on the others: https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages
	{hostNames: []string{"anthropic"}, modelPrefixes: []string{"claude-fable-5", "claude-mythos-5", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}, rules: v1.WireRules{SystemInPlace: true}},
}

// For returns the wire rules for a request in shape to t; zero for a shape without rules. A host that is not a known upstream itself takes the rules of the one its base URL points to, see polyfill.ListedHost.
func For(shape polyfill.Shape, t polyfill.Target) v1.WireRules {
	var rules v1.WireRules
	switch shape {
	case polyfill.ChatCompletions:
		rules = lookup(chatCompletions, polyfill.ListedHost(t.Host, t.BaseURL), t.UpstreamModel)
	case polyfill.Messages:
		rules = lookup(messages, polyfill.ListedHost(t.Host, t.BaseURL), t.UpstreamModel)
	}
	switch polyfill.ReasoningField.Version(shape, t) {
	case polyfill.ReasoningContent:
		rules.ReasoningField = "reasoning_content"
	case polyfill.ReasoningContentAlways:
		rules.ReasoningField, rules.EmptyReasoning = "reasoning_content", true
	case polyfill.Reasoning:
		rules.ReasoningField = "reasoning"
	}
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

func lookup(table []upstream, listedHost, upstreamModel string) v1.WireRules {
	for _, u := range table {
		if slices.Contains(u.hostNames, listedHost) && matchesModel(u.modelPrefixes, upstreamModel) {
			return u.rules
		}
	}
	return v1.WireRules{}
}

// matchesModel reports whether model starts with one of prefixes, case-insensitively; true when prefixes is empty.
func matchesModel(prefixes []string, model string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		if len(model) >= len(p) && strings.EqualFold(model[:len(p)], p) {
			return true
		}
	}
	return false
}
