package polyfill

import (
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func TestAsyncToolsSupport(t *testing.T) {
	const offered, notOffered, unknown = "offered", "not_offered", "unknown"
	for _, tc := range []struct {
		shape          Shape
		provider, host string
		want           Version
		models         []string
	}{
		{Responses, "openai", "openai", offered, []string{"gpt-6-astra", "gpt-6.1-sol", "gpt-6-luna-2026-11-01", "gpt-7"}},
		{Responses, "openai", "openai", notOffered, []string{"gpt-3.5-turbo", "gpt-4o-mini", "gpt-4.1-2025-04-14", "gpt-5", "gpt-5.6-sol", "gpt-oss-120b", "gpt-audio-1.5", "gpt-realtime-2", "o3"}},
		{Responses, "openai", "chatgpt", unknown, []string{"gpt-6-astra", "gpt-5"}},
		{Responses, "openai", "my-gateway", unknown, []string{"gpt-6-astra"}},
		{Messages, "anthropic", "anthropic", offered, []string{"claude-opus-4-8", "claude-opus-4-8-20260528", "claude-opus-5[1m]", "claude-sonnet-5", "claude-haiku-5-5", "claude-fable-5-2", "claude-mythos-6"}},
		{Messages, "anthropic", "anthropic", notOffered, []string{"claude-3-7-sonnet-20250219", "claude-opus-4-20250514", "claude-opus-4-7", "claude-sonnet-4-6", "claude-haiku-4-5-20251001"}},
		{Messages, "anthropic", "google-vertex", offered, []string{"claude-opus-4-8", "claude-fable-5-2", "claude-opus-5-6"}},
		{Messages, "anthropic", "google-vertex", notOffered, []string{"claude-opus-4-5@20251101", "claude-haiku-4-5@20251001"}},
		{Messages, "anthropic", "amazon-bedrock", offered, []string{"claude-opus-4-8", "claude-opus-5", "claude-opus-5-20260901", "claude-opus-5-5", "claude-sonnet-5-5", "claude-fable-5-1", "claude-haiku-5-5"}},
		{Messages, "anthropic", "amazon-bedrock", notOffered, []string{"claude-opus-5-6", "claude-sonnet-5-6", "claude-fable-5-2", "claude-opus-4-7"}},
		{Messages, "anthropic", "my-gateway", unknown, []string{"claude-opus-5"}},
	} {
		for _, model := range tc.models {
			t.Run(model+"@"+tc.host, func(t *testing.T) {
				if got := AsyncToolsSupport.Version(tc.shape, Target{Providers: []string{tc.provider}, Model: model, UpstreamModel: model, Host: tc.host}); got != tc.want {
					t.Errorf("version %q, want %q", got, tc.want)
				}
			})
		}
	}
}

func TestAsyncToolsForm(t *testing.T) {
	gpt6 := Target{UpstreamModel: "gpt-6-astra", BaseURL: "https://api.openai.com"}
	at := func(host, model string) Target { return Target{UpstreamModel: model, Host: host} }
	for _, tc := range []struct {
		name   string
		shape  Shape
		target Target
		asked  v1.AsyncTools
		form   Version
		reason NoNativeReason
	}{
		{"nothing asked", Responses, gpt6, "", "fallback", ""},
		{"auto", Responses, gpt6, v1.AsyncToolsAuto, "fallback", ""},
		{"fallback", Responses, gpt6, v1.AsyncToolsFallback, "fallback", ""},
		{"native", Responses, gpt6, v1.AsyncToolsNative, "native", ""},
		{"native on an older GPT", Responses, at("openai", "gpt-5.6-sol"), v1.AsyncToolsNative, "fallback", "unsupported_by_model"},
		{"native on a host without an entry", Responses, at("chatgpt", "gpt-6-astra"), v1.AsyncToolsNative, "fallback", "not_known_on_host"},
		{"native on Chat Completions", ChatCompletions, gpt6, v1.AsyncToolsNative, "fallback", "unsupported_by_shape"},
		{"native on Gemini", Gemini, at("google", "gemini-4-argon"), v1.AsyncToolsNative, "fallback", "unsupported_by_shape"},
		{"native on Claude", Messages, at("anthropic", "claude-opus-5"), v1.AsyncToolsNative, "native", ""},
		{"native on an older Claude", Messages, at("anthropic", "claude-opus-4-7"), v1.AsyncToolsNative, "fallback", "unsupported_by_model"},
		{"auto on Claude", Messages, at("anthropic", "claude-opus-5"), v1.AsyncToolsAuto, "fallback", ""},
		{"native on a shape no list knows", "", gpt6, v1.AsyncToolsNative, "fallback", "unsupported_by_shape"},
		{"auto on a shape no list knows", "", gpt6, v1.AsyncToolsAuto, "fallback", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &v1.Request{RequestConfig: &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: tc.asked}}}
			if form, reason := AsyncToolsForm(tc.shape, tc.target, req); form != tc.form || reason != tc.reason {
				t.Errorf("form %q, reason %q, want %q, %q", form, reason, tc.form, tc.reason)
			}
		})
	}
	if form, reason := AsyncToolsForm(Responses, gpt6, &v1.Request{}); form != "fallback" || reason != "" {
		t.Errorf("without a config: form %q, reason %q", form, reason)
	}
}

// Anthropic fixes the name of its wait tool, so a caller's tool of that name takes the native form away; OpenAI has no such tool.
func TestAsyncToolsForm_ToolNamedWait(t *testing.T) {
	claude, gpt := Target{Host: "anthropic", UpstreamModel: "claude-opus-5"}, Target{Host: "openai", UpstreamModel: "gpt-6-astra"}
	for _, tc := range []struct {
		name   string
		shape  Shape
		target Target
		asked  v1.AsyncTools
		form   Version
		reason NoNativeReason
	}{
		{"native on Claude", Messages, claude, v1.AsyncToolsNative, "fallback", "tool_name_taken"},
		{"auto on Claude", Messages, claude, v1.AsyncToolsAuto, "fallback", ""},
		{"native on GPT", Responses, gpt, v1.AsyncToolsNative, "native", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &v1.Request{
				RequestConfig: &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: tc.asked}},
				Tools:         &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{Name: "shell"}, &v1.FunctionTool{Name: "wait"}}},
			}
			if form, reason := AsyncToolsForm(tc.shape, tc.target, req); form != tc.form || reason != tc.reason {
				t.Errorf("form %q, reason %q, want %q, %q", form, reason, tc.form, tc.reason)
			}
		})
	}
}

func TestAsyncToolsAccepted(t *testing.T) {
	for _, tc := range []struct {
		name            string
		shape           Shape
		provider, model string
		host            string
		want            bool
	}{
		{"listed host that offers it", Messages, "anthropic", "claude-opus-5", "anthropic", true},
		{"older model, listed host", Messages, "anthropic", "claude-haiku-4-5", "anthropic", false},
		{"unlisted host", Messages, "anthropic", "claude-opus-5", "my-gateway", true},
		{"older model, unlisted host", Messages, "anthropic", "claude-haiku-4-5", "my-gateway", false},
		{"platform that has it", Messages, "anthropic", "claude-opus-5-6", "google-vertex", true},
		{"platform without it", Messages, "anthropic", "claude-opus-5-6", "amazon-bedrock", false},
		{"another vendor's model", Messages, "openai", "gpt-6-astra", "my-gateway", false},
		{"another vendor's model on its own host", Messages, "openai", "gpt-6-astra", "openai", false},
		{"GPT on an unlisted host", Responses, "openai", "gpt-6-astra", "chatgpt", true},
		{"shape without the form", ChatCompletions, "openai", "gpt-6-astra", "openai", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := Target{Providers: []string{tc.provider}, Model: tc.model, Host: tc.host, BaseURL: "https://upstream.example"}
			if got := AsyncToolsAccepted(tc.shape, target); got != tc.want {
				t.Errorf("AsyncToolsAccepted = %v, want %v", got, tc.want)
			}
		})
	}
}

func BenchmarkAsyncToolsAccepted(b *testing.B) {
	target := Target{Providers: []string{"anthropic"}, Model: "claude-opus-5", UpstreamModel: "claude-opus-5", Host: "anthropic", BaseURL: "https://api.anthropic.com"}
	b.ReportAllocs()
	for b.Loop() {
		if !AsyncToolsAccepted(Messages, target) {
			b.Fatal("refused")
		}
	}
}
