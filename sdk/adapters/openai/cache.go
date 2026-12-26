package openai

import (
	"fmt"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	shortCacheOption = "30m"
	longCacheOption  = "12h" // Responses only
)

// openaiCacheLifetime maps cfg.TTL to the one setting that carries it in form: prompt_cache_retention, which has the tiers "in_memory" (5 to 10 minutes) and "24h", or prompt_cache_options, whose longest TTL in the shape is longestOption. A TTL that is unset or does not parse sends neither.
func openaiCacheLifetime(cfg *v1.CacheConfig, form v1.CacheLifetimeForm, longestOption string) (retention string, options *PromptCacheOptions, err error) {
	d, ok := cfg.TTLDuration()
	switch form {
	case "", v1.CacheLifetimeLongOnly:
		switch {
		case !ok:
		case d > 10*time.Minute:
			retention = "24h"
		case form == "":
			retention = "in_memory"
			// canonical: CacheConfig.TTL up to 10 minutes dropped under CacheLifetimeLongOnly — the model takes "24h" only.
		}
	case v1.CacheLifetimeOptions:
		switch {
		case !ok:
		case d > time.Hour:
			options = &PromptCacheOptions{TTL: longestOption}
		default:
			options = &PromptCacheOptions{TTL: shortCacheOption}
		}
	default:
		return "", nil, fmt.Errorf("unsupported cache lifetime %q", form)
	}
	return retention, options, nil
}

// openaiRetentionTTL maps an inbound prompt_cache_retention value to the
// canonical TTL hint. "in_memory" becomes "5m" (round-trips back to
// "in_memory" and lands on other vendors' short tier); unknown values map
// to unset.
func openaiRetentionTTL(retention string) string {
	switch retention {
	case "24h":
		return "24h"
	case "in_memory":
		return "5m"
	default:
		return ""
	}
}

// openaiCacheConfigFromWire builds the canonical CacheConfig for an inbound
// OpenAI-shaped request from its cache fields, or nil when both are unset.
func openaiCacheConfigFromWire(promptCacheKey, promptCacheRetention string) *v1.CacheConfig {
	ttl := openaiRetentionTTL(promptCacheRetention)
	if promptCacheKey == "" && ttl == "" {
		return nil
	}
	return &v1.CacheConfig{Key: promptCacheKey, TTL: ttl}
}
