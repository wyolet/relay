package polyfill

const (
	// SystemAsDefined sends it the way the wire shape does by itself.
	SystemAsDefined Version = "as_defined"
	// SystemAsUser sends it as a user turn in the v1.WrapSystemMarker form.
	SystemAsUser Version = "as_user"
	// SystemInPlace sends it as the shape's own system message where it stands.
	SystemInPlace Version = "in_place"
)

// SystemMessage decides how a system message past the start of the conversation is sent. Chat Completions defines a system message in any place; Messages has none, so by itself it sends a user turn in the v1.WrapSystemMarker form, which every model accepts.
var SystemMessage = mustDefine(definition{
	name:     "system_message",
	shapes:   []Shape{ChatCompletions, Messages},
	versions: []Version{SystemAsDefined, SystemAsUser, SystemInPlace},
	def:      SystemAsDefined,
	list: []listed{
		// Qwen 3.5 and 3.6 chat templates raise "System message must be at the beginning." on a later system message: https://huggingface.co/Qwen/Qwen3.5-9B/raw/main/chat_template.jinja
		{"alibaba/qwen*@ollama-cloud", SystemAsUser},
		{"alibaba/qwen*@ollama-self", SystemAsUser},
		// DashScope serves Qwen models, whose chat templates reject a later system message (see Ollama's above): https://www.alibabacloud.com/help/en/model-studio/qwen-api-via-openai-chat-completions
		{"@alibaba", SystemAsUser},
		// Mistral documents the system prompt at the beginning of the conversation only: https://docs.mistral.ai/llms/inference/conversations/chat-completion/prompting/llms.txt
		{"@mistral", SystemAsUser},
		// MiMo documents the system role but not where it may stand: https://mimo.mi.com/docs/en-US/quick-start/faq/api-integration
		{"@xiaomi", SystemAsUser},
		// MiniMax documents no system message past the start of the conversation; its message roles list none: https://platform.minimax.io/docs/api-reference/text-chat-anthropic
		{"@minimax", SystemAsUser},
		// Gemini has no system role in contents ("Must be either 'user' or 'model'"), so its OpenAI layer cannot keep a later system message in place: https://ai.google.dev/api/caching
		{"@google", SystemAsUser},
		// A role "system" message in messages is honoured in place on these models only, and is a 400 on the others: https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages
		{"anthropic/claude-fable-5*@anthropic", SystemInPlace},
		{"anthropic/claude-mythos-5*@anthropic", SystemInPlace},
		{"anthropic/claude-opus-4-8*@anthropic", SystemInPlace},
		{"anthropic/claude-opus-5*@anthropic", SystemInPlace},
		{"anthropic/claude-opus-5-5*@anthropic", SystemInPlace},
		{"anthropic/claude-sonnet-5-5*@anthropic", SystemInPlace},
		{"anthropic/claude-haiku-5-5*@anthropic", SystemInPlace},
	},
})
