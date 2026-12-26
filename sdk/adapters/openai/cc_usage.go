package openai

import (
	"github.com/wyolet/relay/sdk/usage"
)

// ccUsageToCanonical maps CC's Usage block to the canonical
// orthogonal-meter Tokens map.
//
// The prompt side is split by addPromptTokens. Note the output side is NOT fully
// orthogonal: reasoning/audio_output/predictions are sub-breakdowns of
// completion, so Tokens.Sum() over this map double-counts them. The
// honest request total is input + cache_read + cache_creation + output
// (== prompt + completion), never Sum() — see canonicalUsageToCC.
func ccUsageToCanonical(u *Usage) usage.Tokens {
	if u == nil {
		return nil
	}
	t := usage.Tokens{}
	var details PromptTokenDetails
	if u.PromptDetails != nil {
		details = *u.PromptDetails
	}
	addPromptTokens(t, u.PromptTokens, details.CachedTokens, details.CacheWriteTokens, details.CacheWriteDetails)
	if u.CompletionTokens > 0 {
		t["output"] = int64(u.CompletionTokens)
	}
	if details.AudioTokens > 0 {
		t["audio_input"] = int64(details.AudioTokens)
	}
	if u.CompletionDetails != nil {
		if u.CompletionDetails.ReasoningTokens > 0 {
			t["reasoning"] = int64(u.CompletionDetails.ReasoningTokens)
		}
		if u.CompletionDetails.AudioTokens > 0 {
			t["audio_output"] = int64(u.CompletionDetails.AudioTokens)
		}
		if u.CompletionDetails.AcceptedPredictionTokens > 0 {
			t["accepted_prediction"] = int64(u.CompletionDetails.AcceptedPredictionTokens)
		}
		if u.CompletionDetails.RejectedPredictionTokens > 0 {
			t["rejected_prediction"] = int64(u.CompletionDetails.RejectedPredictionTokens)
		}
	}
	if len(t) == 0 {
		return nil
	}
	return t
}

// addPromptTokens splits OpenAI's prompt total, which includes the tokens read from and written to the cache, into the disjoint input, cache_read and cache_creation. Some answers report writes that overlap the reads, so writes are capped at what the reads leave: the three never exceed the prompt.
func addPromptTokens(t usage.Tokens, prompt, cached, written int, writes *CacheWriteDetails) {
	uncached := max(prompt-cached, 0)
	written = min(max(written, 0), uncached)
	if v := uncached - written; v > 0 {
		t["input"] = int64(v)
	}
	if cached > 0 {
		t["cache_read"] = int64(cached)
	}
	if written > 0 {
		t["cache_creation"] = int64(written)
	}
	if writes == nil {
		return
	}
	if v := min(writes.TTL12hTokens, written); v > 0 {
		t["cache_creation_12h"] = int64(v)
	}
}

// canonicalCacheWrites returns cache_write_tokens and, when 12-hour writes were reported, their split by lifetime; without them the lifetimes are unknown (another vendor's writes have others).
func canonicalCacheWrites(t usage.Tokens) (int, *CacheWriteDetails) {
	written, long := int(t["cache_creation"]), int(t["cache_creation_12h"])
	if long <= 0 {
		// canonical: cache_creation_1h dropped — OpenAI has no 1-hour lifetime; the tokens stay counted in cache_write_tokens.
		return written, nil
	}
	return written, &CacheWriteDetails{TTL30mTokens: max(written-long, 0), TTL12hTokens: long}
}

// canonicalUsageToCC maps a canonical orthogonal-meter map back to
// CC's Usage block. prompt_tokens counts every input token (input +
// cache_read + cache_creation), as OpenAI's does. total_tokens is prompt + completion —
// NOT Tokens.Sum(): reasoning/audio are sub-breakdowns already inside
// completion, so summing the whole map double-counts them (OpenAI's own
// total_tokens is just input_tokens + output_tokens).
func canonicalUsageToCC(t usage.Tokens) *Usage {
	if len(t) == 0 {
		return nil
	}
	cached := int(t["cache_read"])
	prompt := int(t.PromptTokens())
	completion := int(t["output"])
	cu := &Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      prompt + completion,
	}
	written, writes := canonicalCacheWrites(t)
	if pd := (PromptTokenDetails{CachedTokens: cached, CacheWriteTokens: written, CacheWriteDetails: writes, AudioTokens: int(t["audio_input"])}); pd != (PromptTokenDetails{}) {
		cu.PromptDetails = &pd
	}
	cd := CompletionTokenDetails{
		ReasoningTokens:          int(t["reasoning"]),
		AudioTokens:              int(t["audio_output"]),
		AcceptedPredictionTokens: int(t["accepted_prediction"]),
		RejectedPredictionTokens: int(t["rejected_prediction"]),
	}
	if cd != (CompletionTokenDetails{}) {
		cu.CompletionDetails = &cd
	}
	return cu
}
