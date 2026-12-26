package polyfill

const (
	// CacheRetention sends it as prompt_cache_retention, "in_memory" or "24h".
	CacheRetention Version = "retention"
	// CacheRetention24h is CacheRetention for a model that takes only "24h": a lifetime "in_memory" would cover is not sent.
	CacheRetention24h Version = "retention_24h"
	// CacheOptions sends it as prompt_cache_options.ttl.
	CacheOptions Version = "options"
)

// CacheLifetime decides the setting that carries the cache lifetime a request asks for. OpenAI replaced prompt_cache_retention with prompt_cache_options.ttl from GPT-5.6 on, so its host gets the new setting and the list names the older models; a compatible server may not know the new one and keeps the old, the default. Which model takes which: https://developers.openai.com/api/docs/guides/prompt-caching
var CacheLifetime = mustDefine(definition{
	name:     "cache_lifetime",
	shapes:   []Shape{ChatCompletions, Responses},
	versions: []Version{CacheRetention, CacheRetention24h, CacheOptions},
	def:      CacheRetention,
	list: []listed{
		{"@openai", CacheOptions},
		{"openai/gpt-5-5*@openai", CacheRetention24h},
		{"openai/gpt-3*@openai", CacheRetention},
		{"openai/gpt-4*@openai", CacheRetention},
		{"openai/chatgpt-4o*@openai", CacheRetention},
		{"openai/gpt-5@openai", CacheRetention},
		{"openai/gpt-5-1*@openai", CacheRetention},
		// Also the dated names of gpt-5, such as gpt-5-2025-08-07.
		{"openai/gpt-5-2*@openai", CacheRetention},
		{"openai/gpt-5-3*@openai", CacheRetention},
		{"openai/gpt-5-4*@openai", CacheRetention},
		{"openai/gpt-5-chat*@openai", CacheRetention},
		{"openai/gpt-5-codex*@openai", CacheRetention},
		{"openai/gpt-5-mini*@openai", CacheRetention},
		{"openai/gpt-5-nano*@openai", CacheRetention},
		{"openai/gpt-5-pro*@openai", CacheRetention},
		{"openai/gpt-5-search*@openai", CacheRetention},
		{"openai/o1*@openai", CacheRetention},
		{"openai/o3*@openai", CacheRetention},
		{"openai/o4*@openai", CacheRetention},
		{"openai/codex-mini*@openai", CacheRetention},
		{"openai/computer-use-preview*@openai", CacheRetention},
		{"openai/gpt-audio@openai", CacheRetention},
		{"openai/gpt-audio-1*@openai", CacheRetention},
		{"openai/gpt-audio-2025*@openai", CacheRetention},
		{"openai/gpt-audio-mini*@openai", CacheRetention},
		{"openai/gpt-realtime@openai", CacheRetention},
		{"openai/gpt-realtime-1*@openai", CacheRetention},
		{"openai/gpt-realtime-2*@openai", CacheRetention},
		{"openai/gpt-realtime-mini*@openai", CacheRetention},
		// Fine-tuned models, named ft:<base model>.
		{"openai/ft-gpt-3*@openai", CacheRetention},
		{"openai/ft-gpt-4*@openai", CacheRetention},
		{"openai/ft-o4*@openai", CacheRetention},
	},
})
