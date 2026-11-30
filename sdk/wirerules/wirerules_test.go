package wirerules

import (
	"testing"

	"github.com/wyolet/relay/sdk/adapters/openai"
	v1 "github.com/wyolet/relay/sdk/v1"
)

var (
	deepseek = v1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}
	moonshot = v1.WireRules{ReasoningField: "reasoning_content"}
	ollama   = v1.WireRules{ReasoningField: "reasoning"}
)

func TestChatCompletionsByHostName(t *testing.T) {
	for name, want := range map[string]v1.WireRules{
		"deepseek":     deepseek,
		"moonshotai":   moonshot,
		"ollama-cloud": ollama,
		"ollama-self":  ollama,
		"mistral":      {},
		"openai":       {},
		"my-deepseek":  {},
		"":             {},
	} {
		if got := ChatCompletionsByHostName(name); got != want {
			t.Errorf("%q: rules = %+v, want %+v", name, got, want)
		}
	}
}

func TestChatCompletionsByBaseURL(t *testing.T) {
	for url, want := range map[string]v1.WireRules{
		"https://api.deepseek.com":               deepseek,
		"https://api.deepseek.com/":              deepseek,
		"https://API.DeepSeek.com/v1":            deepseek,
		"http://api.deepseek.com:443/beta":       deepseek,
		"https://user:pw@api.deepseek.com":       deepseek,
		"api.deepseek.com":                       deepseek,
		"https://api.moonshot.ai/v1":             moonshot,
		"https://ollama.com":                     ollama,
		"https://api.deepseek.com.example":       {},
		"https://proxy.example/api.deepseek.com": {},
		"https://example.com":                    {},
		"http://localhost:11434":                 {},
		"http://[::1]:11434":                     {},
		"":                                       {},
	} {
		if got := ChatCompletionsByBaseURL(url); got != want {
			t.Errorf("%q: rules = %+v, want %+v", url, got, want)
		}
	}
}

// The server looks a host's base URL up on every request it serializes from canonical.
func TestChatCompletionsByBaseURL_NoAllocs(t *testing.T) {
	if n := testing.AllocsPerRun(100, func() { ChatCompletionsByBaseURL("https://api.openai.com/v1") }); n != 0 {
		t.Errorf("%v allocations per lookup, want 0", n)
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
