package polyfill

import "testing"

func TestCacheLifetime(t *testing.T) {
	for want, models := range map[Version][]string{
		CacheOptions:      {"gpt-5.6", "gpt-5.6-sol", "gpt-5.7", "gpt-6-luna", "gpt-6.1-sol", "gpt-9", "gpt-9-mini", "o5", "chat-latest", "ft:gpt-9:org::id", ""},
		CacheRetention24h: {"gpt-5.5", "gpt-5.5-pro", "gpt-5.5-2026-04-23"},
		CacheRetention: {
			"gpt-3.5-turbo", "gpt-4", "gpt-4.1-mini", "gpt-4o-2024-08-06", "chatgpt-4o-latest", "o1-pro", "o3", "o4-mini",
			"gpt-5", "gpt-5-2025-08-07", "gpt-5-mini", "gpt-5-nano-2025-08-07", "gpt-5-pro", "gpt-5-codex", "gpt-5-chat-latest", "gpt-5-search-api",
			"gpt-5.1", "gpt-5.1-codex-max", "gpt-5.2-pro", "gpt-5.3-codex", "gpt-5.4", "gpt-5.4-nano-2026-03-17",
			"codex-mini-latest", "gpt-audio", "gpt-audio-1.5", "gpt-realtime-2", "ft:gpt-4.1-mini-2025-04-14:org::id", "ft:o4-mini-2025-04-16",
		},
	} {
		for _, model := range models {
			for _, shape := range []Shape{ChatCompletions, Responses} {
				if got := CacheLifetime.Version(shape, Target{Host: "openai", UpstreamModel: model}); got != want {
					t.Errorf("%q, %s: %q, want %q", model, shape, got, want)
				}
			}
		}
	}

	for _, target := range []Target{
		{Host: "azure", UpstreamModel: "gpt-5.6"},
		{Host: "my-gateway", BaseURL: "https://gateway.example", UpstreamModel: "gpt-5.5"},
		{Providers: []string{"openai"}, Model: "gpt-5-6", UpstreamModel: "gpt-5.6", Host: "opencode-zen"},
	} {
		if got := CacheLifetime.Version(Responses, target); got != CacheRetention {
			t.Errorf("%+v: %q, want %q", target, got, CacheRetention)
		}
	}
}
