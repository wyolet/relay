package openai

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/sdk/usage"
)

// Cache writes are prompt tokens whichever vendor reported them: the client-visible prompt count includes them and cache_write_tokens names them. Their split by lifetime goes out only when it is OpenAI's own.
func TestCanonicalUsage_CacheCreationInPromptTokens(t *testing.T) {
	tests := []struct {
		name   string
		tokens usage.Tokens
		writes *CacheWriteDetails
	}{
		{"lifetimes unknown", usage.Tokens{"input": 300, "cache_read": 100, "cache_creation": 200, "output": 50}, nil},
		{"another vendor's 1-hour writes", usage.Tokens{"input": 300, "cache_read": 100, "cache_creation": 200, "cache_creation_1h": 150, "output": 50}, nil},
		{"12-hour writes", usage.Tokens{"input": 300, "cache_read": 100, "cache_creation": 200, "cache_creation_12h": 150, "output": 50}, &CacheWriteDetails{TTL30mTokens: 50, TTL12hTokens: 150}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wantCC := &Usage{PromptTokens: 600, CompletionTokens: 50, TotalTokens: 650, PromptDetails: &PromptTokenDetails{CachedTokens: 100, CacheWriteTokens: 200, CacheWriteDetails: tc.writes}}
			if d := cmp.Diff(wantCC, canonicalUsageToCC(tc.tokens)); d != "" {
				t.Errorf("Chat Completions usage (-want +got):\n%s", d)
			}
			wantResponses := &ResponsesUsage{InputTokens: 600, OutputTokens: 50, TotalTokens: 650, InputTokensDetails: ResponsesInputDeets{CachedTokens: 100, CacheWriteTokens: 200, CacheWriteDetails: tc.writes}}
			if d := cmp.Diff(wantResponses, canonicalUsageToResponses(tc.tokens)); d != "" {
				t.Errorf("Responses usage (-want +got):\n%s", d)
			}
		})
	}
}
