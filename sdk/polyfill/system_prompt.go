package polyfill

const (
	// SystemPromptInstructions sends it as top-level instructions.
	SystemPromptInstructions Version = "instructions"
	// SystemPromptFirstMessage sends it as a developer message at the start of the input.
	SystemPromptFirstMessage Version = "first_message"
)

// SystemPrompt decides where Responses carries the system prompt: a request's instructions and the text of its hoisted system messages. From GPT-6.2 on OpenAI places top-level instructions after the input, where they are never cached, and says to put lasting ones in a developer message at the beginning of the input. That form has not been tried on OpenAI's API, so no entry chooses it and every model keeps instructions, the default. The list names the older models, which keep instructions under an entry for the whole host too. https://developers.openai.com/api/docs/guides/prompt-caching
var SystemPrompt = mustDefine(definition{
	name:     "system_prompt",
	shapes:   []Shape{Responses},
	versions: []Version{SystemPromptInstructions, SystemPromptFirstMessage},
	def:      SystemPromptInstructions,
	list: []listed{
		{"openai/gpt-3*@openai", SystemPromptInstructions},
		{"openai/gpt-4*@openai", SystemPromptInstructions},
		{"openai/chatgpt-4o*@openai", SystemPromptInstructions},
		{"openai/gpt-5*@openai", SystemPromptInstructions},
		{"openai/gpt-6@openai", SystemPromptInstructions},
		// The dated names of gpt-6, such as gpt-6-2026-08-07.
		{"openai/gpt-6-202*@openai", SystemPromptInstructions},
		{"openai/gpt-6-astra*@openai", SystemPromptInstructions},
		{"openai/gpt-6-cyber*@openai", SystemPromptInstructions},
		{"openai/gpt-6-luna*@openai", SystemPromptInstructions},
		{"openai/gpt-6-sol*@openai", SystemPromptInstructions},
		{"openai/gpt-6-1@openai", SystemPromptInstructions},
		{"openai/gpt-6-1-*@openai", SystemPromptInstructions},
		// Deprecated aliases of GPT-5.6 models: https://developers.openai.com/api/docs/models/gpt-daybreak-blue-latest
		{"openai/gpt-daybreak*@openai", SystemPromptInstructions},
		{"openai/o1*@openai", SystemPromptInstructions},
		{"openai/o3*@openai", SystemPromptInstructions},
		{"openai/o4*@openai", SystemPromptInstructions},
		{"openai/codex-mini*@openai", SystemPromptInstructions},
		{"openai/computer-use-preview*@openai", SystemPromptInstructions},
		// Fine-tuned models, named ft:<base model>.
		{"openai/ft-gpt-3*@openai", SystemPromptInstructions},
		{"openai/ft-gpt-4*@openai", SystemPromptInstructions},
		{"openai/ft-gpt-5*@openai", SystemPromptInstructions},
		{"openai/ft-o4*@openai", SystemPromptInstructions},
	},
})
