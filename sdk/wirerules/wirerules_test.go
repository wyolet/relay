package wirerules

import (
	"testing"

	"github.com/wyolet/relay/sdk/adapters/anthropic"
	"github.com/wyolet/relay/sdk/adapters/openai"
	"github.com/wyolet/relay/sdk/polyfill"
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

// Two answers outside the catalog that go by the catalog's names: a model of the operator's own matches by its catalog name whatever it is sent as, and a host named after a listed upstream is that upstream at any address, in every shape.
func TestFor_CatalogNames(t *testing.T) {
	houseQwen := polyfill.Target{Providers: []string{"alibaba"}, Model: "qwen3-8b", UpstreamModel: "hf.co/Qwen/Qwen3-8B-GGUF", Host: "ollama-self"}
	for _, tc := range []struct {
		name   string
		shape  polyfill.Shape
		target polyfill.Target
		want   v1.WireRules
	}{
		{"a qwen model sent under another name", polyfill.ChatCompletions, houseQwen, ollamaQwen},
		{"the name it is sent under alone", polyfill.ChatCompletions, polyfill.Target{UpstreamModel: houseQwen.UpstreamModel, Host: "ollama-self"}, ollama},
		{"a host named anthropic at deepseek's address", polyfill.ChatCompletions, polyfill.Target{Host: "anthropic", BaseURL: "https://api.deepseek.com", UpstreamModel: "deepseek-flash"}, v1.WireRules{}},
		{"a host named deepseek at anthropic's address", polyfill.Messages, polyfill.Target{Host: "deepseek", BaseURL: "https://api.anthropic.com", UpstreamModel: "claude-opus-5"}, v1.WireRules{}},
	} {
		if got := For(tc.shape, tc.target); got != tc.want {
			t.Errorf("%s: rules = %+v, want %+v", tc.name, got, tc.want)
		}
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

// The Messages row is picked by upstream model: the models Anthropic lists take a system message in place, every other Claude model, dated or not, and every other Anthropic-shape upstream get none.
func TestMessages_ByModel(t *testing.T) {
	inPlace := v1.WireRules{SystemInPlace: true}
	for _, tc := range []struct {
		host, baseURL, model string
		want                 v1.WireRules
	}{
		{"anthropic", "", "claude-fable-5", inPlace},
		{"anthropic", "", "claude-fable-5-1", inPlace},
		{"anthropic", "", "claude-fable-5-2", inPlace},
		{"anthropic", "", "claude-mythos-5", inPlace},
		{"anthropic", "", "claude-mythos-5-2", inPlace},
		{"anthropic", "", "claude-opus-4-8", inPlace},
		{"anthropic", "", "claude-opus-5", inPlace},
		{"anthropic", "", "claude-opus-5-5", inPlace},
		{"anthropic", "", "claude-sonnet-5-5", inPlace},
		{"anthropic", "", "claude-haiku-5-5", inPlace},
		{"anthropic", "", "Claude-Opus-4-8-20260115", inPlace},
		{"anthropic", "", "claude-opus-5[1m]", inPlace},
		{"anthropic", "", "claude-opus-4-5", v1.WireRules{}},
		{"anthropic", "", "claude-opus-4-6", v1.WireRules{}},
		{"anthropic", "", "claude-opus-4-7", v1.WireRules{}},
		{"anthropic", "", "claude-sonnet-4-6", v1.WireRules{}},
		{"anthropic", "", "claude-sonnet-5", v1.WireRules{}},
		{"anthropic", "", "claude-haiku-4-5", v1.WireRules{}},
		{"anthropic", "", "", v1.WireRules{}},
		{"", "https://api.anthropic.com", "claude-sonnet-5-5", inPlace},
		{"my-gateway", "https://API.anthropic.com/v1", "claude-haiku-5-5", inPlace},
		{"", "https://api.anthropic.com", "claude-sonnet-5", v1.WireRules{}},
		{"minimax", "https://api.minimax.io/anthropic", "MiniMax-M3", v1.WireRules{}},
		{"deepseek", "https://api.deepseek.com/anthropic", "deepseek-flash", v1.WireRules{}},
		{"google-vertex", "https://aiplatform.googleapis.com", "claude-opus-4-8", v1.WireRules{}},
	} {
		if got := Messages(tc.host, tc.baseURL, tc.model); got != tc.want {
			t.Errorf("%q %q %q: rules = %+v, want %+v", tc.host, tc.baseURL, tc.model, got, tc.want)
		}
	}
}

// The Messages table is separate from the Chat Completions one: a host listed in one reads the other shape as defined.
func TestMessages_ShapesDoNotMix(t *testing.T) {
	if got := Messages("deepseek", "https://api.deepseek.com", "m"); got != (v1.WireRules{}) {
		t.Errorf("deepseek on Messages: rules = %+v, want none", got)
	}
	if got := ChatCompletions("anthropic", "https://api.anthropic.com", "claude-opus-5"); got != (v1.WireRules{}) {
		t.Errorf("anthropic on Chat Completions: rules = %+v, want none", got)
	}
}

func TestMessages_NoAllocs(t *testing.T) {
	for _, args := range [][3]string{
		{"anthropic", "https://api.anthropic.com", "claude-opus-5"},
		{"anthropic", "https://api.anthropic.com", "claude-sonnet-5"},
		{"minimax", "https://api.minimax.io/anthropic", "MiniMax-M3"},
	} {
		if n := testing.AllocsPerRun(100, func() { Messages(args[0], args[1], args[2]) }); n != 0 {
			t.Errorf("%v: %v allocations per lookup, want 0", args, n)
		}
	}
}

// The Messages translator applies the rules of every kind of upstream, so no lookup can hand a caller rules that fail to serialize.
func TestMessagesRulesSerialize(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}, Input: []v1.Item{
		&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}},
	}}
	for host, model := range map[string]string{"anthropic": "claude-opus-5", "minimax": "MiniMax-M3", "deepseek": "deepseek-flash"} {
		if _, err := (anthropic.AnthropicTranslator{}).SerializeRequestWithRules(req, Messages(host, "", model)); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// The Chat Completions translator applies the rules of every listed host, so no lookup can hand a caller rules that fail to serialize.
func TestChatCompletionsRulesSerialize(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}, Input: []v1.Item{
		&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}},
	}}
	for _, host := range []string{"deepseek", "moonshotai", "ollama-cloud", "ollama-self", "alibaba", "mistral", "xiaomi", "minimax", "google", "anthropic"} {
		for _, model := range []string{"m", "qwen3.6:27b", "claude-opus-5"} {
			if _, err := (openai.CCTranslator{}).SerializeRequestWithRules(req, ChatCompletions(host, "", model)); err != nil {
				t.Errorf("%s, %s: %v", model, host, err)
			}
		}
	}
}
