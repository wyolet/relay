package polyfill

import "testing"

func TestListedHost(t *testing.T) {
	for _, tc := range []struct{ host, baseURL, want string }{
		{"deepseek", "https://proxy.example", "deepseek"},
		{"deepseek", "https://api.moonshot.ai", "deepseek"},
		{"ollama-self", "http://localhost:11434", "ollama-self"},
		{"my-deepseek", "https://API.DeepSeek.com/v1", "deepseek"},
		{"google-ai-studio", "https://generativelanguage.googleapis.com", "google"},
		{"", "https://dashscope-intl.aliyuncs.com/compatible-mode", "alibaba"},
		{"", "https://dashscope.aliyuncs.com/compatible-mode", "alibaba"},
		{"", "http://api.deepseek.com:443/beta", "deepseek"},
		{"", "https://user:pw@api.deepseek.com", "deepseek"},
		{"", "api.deepseek.com", "deepseek"},
		{"", "https://api.openai.com/v1", "openai"},
		{"my-openai", "https://api.openai.com/v1", "openai"},
		{"", "https://eu.api.openai.com", "openai"},
		{"", "https://api.deepseek.com.example", ""},
		{"", "https://proxy.example/api.deepseek.com", ""},
		{"", "http://[::1]:11434", ""},
		{"my-deepseek", "", ""},
		{"", "", ""},
	} {
		if got := ListedHost(tc.host, tc.baseURL); got != tc.want {
			t.Errorf("ListedHost(%q, %q) = %q, want %q", tc.host, tc.baseURL, got, tc.want)
		}
	}
}
