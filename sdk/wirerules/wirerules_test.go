package wirerules

import (
	"testing"

	"github.com/wyolet/relay/sdk/adapters/openai"
	v1 "github.com/wyolet/relay/sdk/v1"
)

var (
	deepseek   = v1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}
	moonshot   = v1.WireRules{ReasoningField: "reasoning_content"}
	ollama     = v1.WireRules{ReasoningField: "reasoning", UserTurnRequired: true}
	ollamaQwen = v1.WireRules{ReasoningField: "reasoning", SystemAsUser: true, UserTurnRequired: true}
	systemUser = v1.WireRules{SystemAsUser: true}
)

func TestChatCompletions_ByHostName(t *testing.T) {
	for _, tc := range []struct {
		host, model string
		want        v1.WireRules
	}{
		{"deepseek", "deepseek-flash", deepseek},
		{"moonshotai", "kimi-k3", moonshot},
		{"ollama-cloud", "deepseek-v4.1-flash:cloud", ollama},
		{"ollama-self", "gemma4:31b", ollama},
		{"ollama-self", "qwen3.6:27b", ollamaQwen},
		{"ollama-self", "Qwen3-Coder-Next:latest", ollamaQwen},
		{"ollama-cloud", "", ollama},
		{"alibaba", "qwen3.6-plus", systemUser},
		{"mistral", "mistral-medium", systemUser},
		{"xiaomi", "mimo-v2.6-flash", systemUser},
		{"minimax", "MiniMax-M3", systemUser},
		{"google", "gemini-3.6-flash", systemUser},
		{"meta", "muse-spark-1.3", v1.WireRules{}},
		{"opencode-zen", "muse-spark-1.3", v1.WireRules{}},
		{"openai", "gpt-5-search-api", v1.WireRules{}},
		{"my-deepseek", "deepseek-flash", v1.WireRules{}},
		{"", "m", v1.WireRules{}},
	} {
		if got := ChatCompletions(tc.host, "", tc.model); got != tc.want {
			t.Errorf("%q %q: rules = %+v, want %+v", tc.host, tc.model, got, tc.want)
		}
	}
}

func TestChatCompletions_ByBaseURL(t *testing.T) {
	for url, want := range map[string]v1.WireRules{
		"https://api.deepseek.com":                            deepseek,
		"https://api.deepseek.com/":                           deepseek,
		"https://API.DeepSeek.com/v1":                         deepseek,
		"http://api.deepseek.com:443/beta":                    deepseek,
		"https://user:pw@api.deepseek.com":                    deepseek,
		"api.deepseek.com":                                    deepseek,
		"https://api.moonshot.ai/v1":                          moonshot,
		"https://ollama.com":                                  ollama,
		"https://dashscope-intl.aliyuncs.com/compatible-mode": systemUser,
		"https://generativelanguage.googleapis.com":           systemUser,
		"https://api.deepseek.com.example":                    {},
		"https://proxy.example/api.deepseek.com":              {},
		"https://example.com":                                 {},
		"http://localhost:11434":                              {},
		"http://[::1]:11434":                                  {},
		"":                                                    {},
	} {
		if got := ChatCompletions("", url, "m"); got != want {
			t.Errorf("%q: rules = %+v, want %+v", url, got, want)
		}
	}
	if got := ChatCompletions("", "https://ollama.com", "qwen3.5:9b"); got != ollamaQwen {
		t.Errorf("qwen at ollama.com: rules = %+v, want %+v", got, ollamaQwen)
	}
}

// A catalog name the table lists wins over the base URL; an unlisted one falls back to it.
func TestChatCompletions_HostNameBeforeBaseURL(t *testing.T) {
	if got := ChatCompletions("deepseek", "https://proxy.example", "m"); got != deepseek {
		t.Errorf("listed name at another URL: rules = %+v, want %+v", got, deepseek)
	}
	if got := ChatCompletions("my-deepseek", "https://api.deepseek.com/v1", "m"); got != deepseek {
		t.Errorf("unlisted name at a listed URL: rules = %+v, want %+v", got, deepseek)
	}
}

// The server looks a host up on every request it serializes from canonical.
func TestChatCompletions_NoAllocs(t *testing.T) {
	for _, args := range [][3]string{
		{"openai", "https://api.openai.com/v1", "gpt-5"},
		{"ollama-self", "http://localhost:11434", "qwen3.6:27b"},
		{"my-ollama", "https://ollama.com", "Qwen3.5:9b"},
	} {
		if n := testing.AllocsPerRun(100, func() { ChatCompletions(args[0], args[1], args[2]) }); n != 0 {
			t.Errorf("%v: %v allocations per lookup, want 0", args, n)
		}
	}
}

// Every row is one the Chat Completions translator applies, so no lookup can hand a caller rules that fail to serialize.
func TestChatCompletionsRowsSerialize(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}, Input: []v1.Item{
		&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}},
	}}
	for _, u := range chatCompletions {
		if _, err := (openai.CCTranslator{}).SerializeRequestWithRules(req, u.rules); err != nil {
			t.Errorf("%v: %v", u.hostNames, err)
		}
	}
}
