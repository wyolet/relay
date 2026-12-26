package polyfill

const (
	// ReasoningNone sends no prior reasoning back.
	ReasoningNone Version = "none"
	// ReasoningContent sends it as reasoning_content.
	ReasoningContent Version = "reasoning_content"
	// ReasoningContentAlways is ReasoningContent with an empty field on an assistant message that has no reasoning.
	ReasoningContentAlways Version = "reasoning_content_always"
	// Reasoning sends it as reasoning.
	Reasoning Version = "reasoning"
)

// ReasoningField decides which field of an assistant message carries prior reasoning back to the upstream. Chat Completions defines none and some upstreams reject one (Mistral answers 422), so the default sends nothing.
var ReasoningField = mustDefine(definition{
	name:     "reasoning_field",
	shapes:   []Shape{ChatCompletions},
	versions: []Version{ReasoningNone, ReasoningContent, ReasoningContentAlways, Reasoning},
	def:      ReasoningNone,
	list: []listed{
		// Thinking mode with tools requires reasoning_content on the assistant messages of the turn in progress: https://api-docs.deepseek.com/guides/thinking_mode
		{"@deepseek", ReasoningContentAlways},
		// Thinking models take the assistant message back with its reasoning_content: https://platform.kimi.ai/docs/guide/use-kimi-k2-thinking-model
		{"@moonshotai", ReasoningContent},
		// Ollama's CC layer returns reasoning as "reasoning" and reads it back from assistant messages as the model's thinking: https://github.com/ollama/ollama/blob/main/openai/openai.go
		{"@ollama-cloud", Reasoning},
		{"@ollama-self", Reasoning},
	},
})
