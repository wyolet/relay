package polyfill

import "testing"

// The lists that ship hold at least these entries, each with its default. An entry that another one covers is left out here.
func TestShippedLists(t *testing.T) {
	for _, tc := range []struct {
		p       *Polyfill
		name    string
		def     Version
		entries map[string]Version
	}{
		{SystemMessage, "system_message", "as_defined", map[string]Version{
			"@alibaba":                               "as_user",
			"@mistral":                               "as_user",
			"@xiaomi":                                "as_user",
			"@minimax":                               "as_user",
			"@google":                                "as_user",
			"alibaba/qwen*@ollama-cloud":             "as_user",
			"alibaba/qwen*@ollama-self":              "as_user",
			"anthropic/claude-fable-5*@anthropic":    "in_place",
			"anthropic/claude-mythos-5*@anthropic":   "in_place",
			"anthropic/claude-opus-4-8*@anthropic":   "in_place",
			"anthropic/claude-opus-5*@anthropic":     "in_place",
			"anthropic/claude-sonnet-5-5*@anthropic": "in_place",
			"anthropic/claude-haiku-5-5*@anthropic":  "in_place",
		}},
		{ReasoningField, "reasoning_field", "none", map[string]Version{
			"@deepseek":     "reasoning_content_always",
			"@moonshotai":   "reasoning_content",
			"@ollama-cloud": "reasoning",
			"@ollama-self":  "reasoning",
		}},
		{UserTurn, "user_turn", "none", map[string]Version{
			"@ollama-cloud": "added",
			"@ollama-self":  "added",
		}},
		{CacheLifetime, "cache_lifetime", "retention", map[string]Version{
			"@openai":                "options",
			"openai/gpt-5-5*@openai": "retention_24h",
			"openai/gpt-5-4*@openai": "retention",
			"openai/gpt-5@openai":    "retention",
			"openai/gpt-4*@openai":   "retention",
		}},
		{SystemPrompt, "system_prompt", "instructions", map[string]Version{
			"@openai":                  "first_message",
			"openai/gpt-6-1-*@openai":  "instructions",
			"openai/gpt-6-sol*@openai": "instructions",
			"openai/gpt-5*@openai":     "instructions",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := map[string]Version{}
			for _, e := range tc.p.entries {
				got[e.ref.Raw] = e.version
			}
			if tc.p.name != tc.name || tc.p.def != tc.def {
				t.Errorf("%s, default %q, want %s, default %q", tc.p.name, tc.p.def, tc.name, tc.def)
			}
			for ref, want := range tc.entries {
				if got[ref] != want {
					t.Errorf("entry %s: version %q, want %q", ref, got[ref], want)
				}
			}
		})
	}
}

// What one list answers never depends on another: with the entries of any one gone, the others answer as before.
func TestShippedLists_Independent(t *testing.T) {
	shipped := []*Polyfill{SystemMessage, ReasoningField, UserTurn, CacheLifetime, SystemPrompt}
	for model, want := range map[string][]Version{
		"qwen3.6:27b": {SystemAsUser, Reasoning, UserTurnAdded, CacheRetention, SystemPromptInstructions},
		"gemma4:31b":  {SystemAsDefined, Reasoning, UserTurnAdded, CacheRetention, SystemPromptInstructions},
	} {
		target := Target{Host: "ollama-self", UpstreamModel: model}
		for i, p := range shipped {
			if got := p.Version(ChatCompletions, target); got != want[i] {
				t.Errorf("%s: %s %q, want %q", model, p.name, got, want[i])
			}
		}
		for i, emptied := range shipped {
			entries := emptied.entries
			emptied.entries = nil
			for j, p := range shipped {
				want := want[j]
				if j == i {
					want = p.def
				}
				if got := p.Version(ChatCompletions, target); got != want {
					t.Errorf("%s without the entries of %s: %s %q, want %q", model, emptied.name, p.name, got, want)
				}
			}
			emptied.entries = entries
		}
	}
}
