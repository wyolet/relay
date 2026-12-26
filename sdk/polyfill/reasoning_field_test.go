package polyfill

import "testing"

func TestReasoningField(t *testing.T) {
	for _, tc := range []struct {
		host, baseURL string
		shape         Shape
		want          Version
	}{
		{"deepseek", "https://proxy.example", ChatCompletions, ReasoningContentAlways},
		{"my-deepseek", "https://api.deepseek.com/v1", ChatCompletions, ReasoningContentAlways},
		{"moonshotai", "", ChatCompletions, ReasoningContent},
		{"ollama-cloud", "", ChatCompletions, Reasoning},
		{"ollama-self", "http://localhost:11434", ChatCompletions, Reasoning},
		{"mistral", "https://api.mistral.ai", ChatCompletions, ReasoningNone},
		{"openai", "https://api.openai.com", ChatCompletions, ReasoningNone},
		{"deepseek", "https://api.deepseek.com/anthropic", Messages, ReasoningNone},
	} {
		if got := ReasoningField.Version(tc.shape, Target{Host: tc.host, BaseURL: tc.baseURL, UpstreamModel: "m"}); got != tc.want {
			t.Errorf("%s at %q, %s: %q, want %q", tc.host, tc.baseURL, tc.shape, got, tc.want)
		}
	}
}
