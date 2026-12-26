package polyfill

import "testing"

func TestSystemMessage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shape  Shape
		target Target
		want   Version
	}{
		{"qwen by address and upstream name", ChatCompletions, Target{BaseURL: "https://ollama.com", UpstreamModel: "Qwen3.5:9b"}, SystemAsUser},
		{"another model there", ChatCompletions, Target{BaseURL: "https://ollama.com", UpstreamModel: "gemma4:31b"}, SystemAsDefined},
		{"qwen under an operator's provider", ChatCompletions,
			Target{Providers: []string{"acme"}, Model: "house-model", UpstreamModel: "qwen3.6:27b", Host: "ollama-self"}, SystemAsUser},
		{"qwen elsewhere", ChatCompletions, Target{Providers: []string{"alibaba"}, Model: "qwen3-6-27b", UpstreamModel: "qwen3.6:27b", Host: "openrouter"}, SystemAsDefined},
		{"alibaba", ChatCompletions, Target{Host: "alibaba", UpstreamModel: "m"}, SystemAsUser},
		{"mistral", ChatCompletions, Target{Host: "mistral", UpstreamModel: "m"}, SystemAsUser},
		{"xiaomi", ChatCompletions, Target{Host: "xiaomi", UpstreamModel: "m"}, SystemAsUser},
		{"minimax", ChatCompletions, Target{Host: "minimax", UpstreamModel: "m"}, SystemAsUser},
		{"google by address", ChatCompletions, Target{Host: "google-ai-studio", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", UpstreamModel: "m"}, SystemAsUser},
		{"openai", ChatCompletions, Target{Host: "openai", UpstreamModel: "gpt-5"}, SystemAsDefined},
		{"dated claude", Messages, Target{Providers: []string{"anthropic"}, Model: "claude-opus-4-8-20260528", UpstreamModel: "claude-opus-4-8-20260528", Host: "anthropic"}, SystemInPlace},
		{"claude by address", Messages, Target{BaseURL: "https://api.anthropic.com", UpstreamModel: "claude-haiku-5-5"}, SystemInPlace},
		{"unlisted claude", Messages, Target{Host: "anthropic", UpstreamModel: "claude-opus-4-7"}, SystemAsDefined},
		{"claude on another host", Messages, Target{Providers: []string{"anthropic"}, Model: "claude-opus-5", UpstreamModel: "claude-opus-5", Host: "google-vertex"}, SystemAsDefined},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SystemMessage.Version(tc.shape, tc.target); got != tc.want {
				t.Errorf("version %q, want %q", got, tc.want)
			}
		})
	}
}
