package polyfill

import "testing"

func TestUserTurn(t *testing.T) {
	for _, tc := range []struct {
		host, baseURL string
		shape         Shape
		want          Version
	}{
		{"ollama-cloud", "", ChatCompletions, UserTurnAdded},
		{"ollama-self", "http://localhost:11434", ChatCompletions, UserTurnAdded},
		{"my-ollama", "https://ollama.com", ChatCompletions, UserTurnAdded},
		{"my-ollama", "http://localhost:11434", ChatCompletions, UserTurnNone},
		{"deepseek", "https://ollama.com", ChatCompletions, UserTurnNone},
		{"openai", "https://api.openai.com", ChatCompletions, UserTurnNone},
		{"ollama-self", "http://localhost:11434", Messages, UserTurnNone},
	} {
		if got := UserTurn.Version(tc.shape, Target{Host: tc.host, BaseURL: tc.baseURL, UpstreamModel: "m"}); got != tc.want {
			t.Errorf("%s at %q, %s: %q, want %q", tc.host, tc.baseURL, tc.shape, got, tc.want)
		}
	}
}
