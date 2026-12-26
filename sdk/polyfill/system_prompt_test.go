package polyfill

import (
	"slices"
	"testing"
)

// newestModels are OpenAI models the list has no name for.
var newestModels = []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.2", "gpt-6.2-sol-2026-11-01", "gpt-6.3-astra", "gpt-6.2-cyber", "chat-latest", "gpt-6.10", "gpt-7", "gpt-9", "ft:gpt-9:org::id"}

func TestSystemPrompt(t *testing.T) {
	for _, e := range SystemPrompt.entries {
		if e.version != SystemPromptInstructions {
			t.Errorf("entry %s: %q, want %q", e.ref.Raw, e.version, SystemPromptInstructions)
		}
	}
	for _, model := range newestModels {
		for _, target := range []Target{{Host: "openai", UpstreamModel: model}, {BaseURL: "https://api.openai.com", UpstreamModel: model}} {
			if got := SystemPrompt.Version(Responses, target); got != SystemPromptInstructions {
				t.Errorf("%+v: %q, want %q", target, got, SystemPromptInstructions)
			}
		}
	}
}

// With an entry for OpenAI's whole host, the models the shipped list names and every other host keep instructions.
func TestSystemPrompt_WithOpenAIListed(t *testing.T) {
	host, err := define(definition{name: "host", versions: SystemPrompt.versions, def: SystemPrompt.def, list: []listed{{"@openai", SystemPromptFirstMessage}}})
	if err != nil {
		t.Fatal(err)
	}
	withHost := *SystemPrompt
	withHost.entries = slices.Concat(host.entries, SystemPrompt.entries)

	for want, models := range map[Version][]string{
		SystemPromptFirstMessage: newestModels,
		SystemPromptInstructions: {
			"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6.1", "gpt-6.1-sol-2026-09-01", "gpt-6", "gpt-6-2026-08-07", "gpt-6-astra", "gpt-6-cyber", "gpt-daybreak-blue-latest", "gpt-daybreak-red-latest", "gpt-6-luna", "gpt-6-sol",
			"gpt-5.6-sol", "gpt-5.5-pro", "gpt-5", "gpt-5-2025-08-07", "gpt-4.1-mini", "gpt-4o", "chatgpt-4o-latest", "gpt-3.5-turbo",
			"o1-pro", "o3-2025-04-16", "o4-mini", "codex-mini-latest", "ft:gpt-4.1-mini-2025-04-14:org::id", "ft:o4-mini-2025-04-16",
		},
	} {
		for _, model := range models {
			if got := withHost.Version(Responses, Target{BaseURL: "https://api.openai.com", UpstreamModel: model}); got != want {
				t.Errorf("%q: %q, want %q", model, got, want)
			}
		}
	}

	for _, target := range []Target{
		{Providers: []string{"openai"}, Model: "gpt-6-2-sol", UpstreamModel: "gpt-6.2-sol", Host: "chatgpt", BaseURL: "https://chatgpt.com/backend-api/codex"},
		{Host: "azure", UpstreamModel: "gpt-6.2-sol"},
		{Host: "my-gateway", BaseURL: "https://gateway.example", UpstreamModel: "gpt-9"},
	} {
		if got := withHost.Version(Responses, target); got != SystemPromptInstructions {
			t.Errorf("%+v: %q, want %q", target, got, SystemPromptInstructions)
		}
	}
	if got := withHost.Version(ChatCompletions, Target{Host: "openai", UpstreamModel: "gpt-6.2-sol"}); got != SystemPromptInstructions {
		t.Errorf("chat completions: %q, want %q", got, SystemPromptInstructions)
	}
}
