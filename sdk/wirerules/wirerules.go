// Package wirerules is the table of upstreams that read the Chat Completions or Anthropic Messages shape differently from the shape's definition, and the v1.WireRules each one needs, looked up by catalog host name or by the host part of a base URL, optionally narrowed to upstream model names. Relay's server and the SDK client both read it, so a call made through relay and one made straight to the upstream send the same bytes.
//
// An upstream not listed gets zero rules. On Chat Completions no prior reasoning is sent back, since some upstreams reject the field (Mistral answers 422), and a system message past the start of the conversation goes out as a system message where it stands, as OpenAI defines it. On Messages such a system message goes out as a wrapped user turn, which every model accepts, while Anthropic takes a system message in place only on the models it lists. Out of scope: other wire shapes and applying the rules (a v1.WireRulesSerializer does that).
package wirerules

import (
	"strings"

	v1 "github.com/wyolet/relay/sdk/v1"
)

type upstream struct {
	hostNames []string
	urlHosts  []string
	// modelPrefixes narrows the row to upstream model names starting with one of them, compared case-insensitively; empty matches every model.
	modelPrefixes []string
	rules         v1.WireRules
}

var chatCompletions = []upstream{
	// Thinking mode with tools requires reasoning_content on the assistant messages of the turn in progress: https://api-docs.deepseek.com/guides/thinking_mode
	{hostNames: []string{"deepseek"}, urlHosts: []string{"api.deepseek.com"}, rules: v1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}},
	// Thinking models take the assistant message back with its reasoning_content: https://platform.kimi.ai/docs/guide/use-kimi-k2-thinking-model
	{hostNames: []string{"moonshotai"}, urlHosts: []string{"api.moonshot.ai"}, rules: v1.WireRules{ReasoningField: "reasoning_content"}},
	// Qwen 3.5 and 3.6 chat templates raise "System message must be at the beginning." on a later system message: https://huggingface.co/Qwen/Qwen3.5-9B/raw/main/chat_template.jinja
	{hostNames: []string{"ollama-cloud", "ollama-self"}, urlHosts: []string{"ollama.com"}, modelPrefixes: []string{"qwen"}, rules: v1.WireRules{ReasoningField: "reasoning", SystemAsUser: true, UserTurnRequired: true}},
	// Ollama's CC layer returns reasoning as "reasoning" and reads it back from assistant messages as the model's thinking: https://github.com/ollama/ollama/blob/main/openai/openai.go. Ollama Cloud answers a request of system messages only with no text and finish_reason "load".
	{hostNames: []string{"ollama-cloud", "ollama-self"}, urlHosts: []string{"ollama.com"}, rules: v1.WireRules{ReasoningField: "reasoning", UserTurnRequired: true}},
	// DashScope serves Qwen models, whose chat templates reject a later system message (see the Qwen row above): https://www.alibabacloud.com/help/en/model-studio/qwen-api-via-openai-chat-completions
	{hostNames: []string{"alibaba"}, urlHosts: []string{"dashscope-intl.aliyuncs.com", "dashscope.aliyuncs.com"}, rules: v1.WireRules{SystemAsUser: true}},
	// Mistral documents the system prompt at the beginning of the conversation only: https://docs.mistral.ai/llms/inference/conversations/chat-completion/prompting/llms.txt
	{hostNames: []string{"mistral"}, urlHosts: []string{"api.mistral.ai"}, rules: v1.WireRules{SystemAsUser: true}},
	// MiMo documents the system role but not where it may stand: https://mimo.mi.com/docs/en-US/quick-start/faq/api-integration
	{hostNames: []string{"xiaomi"}, urlHosts: []string{"api.xiaomimimo.com"}, rules: v1.WireRules{SystemAsUser: true}},
	// MiniMax documents no system message past the start of the conversation; its message roles list none: https://platform.minimax.io/docs/api-reference/text-chat-anthropic
	{hostNames: []string{"minimax"}, urlHosts: []string{"api.minimax.io"}, rules: v1.WireRules{SystemAsUser: true}},
	// Gemini has no system role in contents ("Must be either 'user' or 'model'"), so its OpenAI layer cannot keep a later system message in place: https://ai.google.dev/api/caching
	{hostNames: []string{"google"}, urlHosts: []string{"generativelanguage.googleapis.com"}, rules: v1.WireRules{SystemAsUser: true}},
}

var messages = []upstream{
	// A role "system" message in messages is honoured in place on these models only, and is a 400 on the others: https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages
	{hostNames: []string{"anthropic"}, urlHosts: []string{"api.anthropic.com"}, modelPrefixes: []string{"claude-fable-5", "claude-mythos-5", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}, rules: v1.WireRules{SystemInPlace: true}},
}

// ChatCompletions returns the Chat Completions wire rules for upstreamModel at the catalog host with metadata.name hostName, else at the host baseURL names (case-insensitive, any scheme, port or path), so an operator-created host pointing at a listed upstream reads it the same way; zero when the table has no row for either.
func ChatCompletions(hostName, baseURL, upstreamModel string) v1.WireRules {
	return lookup(chatCompletions, hostName, baseURL, upstreamModel)
}

// Messages is ChatCompletions for the Anthropic Messages shape.
func Messages(hostName, baseURL, upstreamModel string) v1.WireRules {
	return lookup(messages, hostName, baseURL, upstreamModel)
}

func lookup(table []upstream, hostName, baseURL, upstreamModel string) v1.WireRules {
	if hostName != "" {
		for _, u := range table {
			if containsExact(u.hostNames, hostName) && matchesModel(u.modelPrefixes, upstreamModel) {
				return u.rules
			}
		}
	}
	if h := urlHost(baseURL); h != "" {
		for _, u := range table {
			if containsFold(u.urlHosts, h) && matchesModel(u.modelPrefixes, upstreamModel) {
				return u.rules
			}
		}
	}
	return v1.WireRules{}
}

func containsExact(list []string, s string) bool {
	for _, n := range list {
		if n == s {
			return true
		}
	}
	return false
}

func containsFold(list []string, s string) bool {
	for _, n := range list {
		if strings.EqualFold(n, s) {
			return true
		}
	}
	return false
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

// urlHost returns the host of rawURL without its port or userinfo, by slicing rather than url.Parse: the server looks it up on every request.
func urlHost(rawURL string) string {
	_, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		rest = rawURL
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	if i := strings.LastIndexByte(rest, ':'); i >= 0 && !strings.Contains(rest[i:], "]") {
		rest = rest[:i]
	}
	return rest
}
