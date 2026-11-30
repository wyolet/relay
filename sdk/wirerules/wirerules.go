// Package wirerules is the table of upstreams that read the Chat Completions shape differently from OpenAI's definition, and the v1.WireRules each one needs, looked up by catalog host name or by the host part of a base URL. Relay's server and the SDK client both read it, so a call made through relay and one made straight to the upstream send the same bytes.
//
// An upstream not listed gets zero rules: no prior reasoning is sent back, since some Chat Completions upstreams reject the field (Mistral answers 422). Out of scope: other wire shapes, applying the rules (a v1.WireRulesSerializer does that), and per-model rules.
package wirerules

import (
	"strings"

	v1 "github.com/wyolet/relay/sdk/v1"
)

type upstream struct {
	hostNames []string
	urlHosts  []string
	rules     v1.WireRules
}

var chatCompletions = []upstream{
	// Thinking mode with tools requires reasoning_content on the assistant messages of the turn in progress: https://api-docs.deepseek.com/guides/thinking_mode
	{hostNames: []string{"deepseek"}, urlHosts: []string{"api.deepseek.com"}, rules: v1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}},
	// Thinking models take the assistant message back with its reasoning_content: https://platform.kimi.ai/docs/guide/use-kimi-k2-thinking-model
	{hostNames: []string{"moonshotai"}, urlHosts: []string{"api.moonshot.ai"}, rules: v1.WireRules{ReasoningField: "reasoning_content"}},
	// Ollama's CC layer returns reasoning as "reasoning" and reads it back from assistant messages as the model's thinking: https://github.com/ollama/ollama/blob/main/openai/openai.go
	{hostNames: []string{"ollama-cloud", "ollama-self"}, urlHosts: []string{"ollama.com"}, rules: v1.WireRules{ReasoningField: "reasoning"}},
}

// ChatCompletionsByHostName returns the Chat Completions wire rules of the catalog host with metadata.name name; zero when the table has no row for it.
func ChatCompletionsByHostName(name string) v1.WireRules {
	for _, u := range chatCompletions {
		for _, n := range u.hostNames {
			if n == name {
				return u.rules
			}
		}
	}
	return v1.WireRules{}
}

// ChatCompletionsByBaseURL returns the Chat Completions wire rules of the upstream whose host baseURL names (case-insensitive, any scheme, port or path); zero when the table has no row for it.
func ChatCompletionsByBaseURL(baseURL string) v1.WireRules {
	h := urlHost(baseURL)
	if h == "" {
		return v1.WireRules{}
	}
	for _, u := range chatCompletions {
		for _, n := range u.urlHosts {
			if strings.EqualFold(n, h) {
				return u.rules
			}
		}
	}
	return v1.WireRules{}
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
