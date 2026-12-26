package adapters_test

import "slices"

// Paths of fullRequest's elements, as flattenRequest names them.
const (
	userMsg   = "input[message:What is in these files?]"
	assistMsg = "input[message:Checking.]"
	devMsg    = "input[message:Answer in English.]"
	hoistMsg  = "input[message:Never name the tools.]"
	call1     = `input[function_call:lookup{"q":"cat"}]`
	call2     = `input[function_call:lookup{"q":"pdf"}]`
	result1   = "input[function_call_output:call_1]"
	result2   = "input[function_call_output:call_2]"
	reasoning = "input[reasoning]"
	tool      = "tools.definitions[function:lookup]"
	opts      = "model_config.*"
)

var (
	hoistedSystem = allowedDrop{
		paths:  []string{hoistMsg + ".*", "instructions"},
		folded: "a hoisted system item merges into instructions (v1.SplitHoistedSystem)",
	}
	developerAsSystem = allowedDrop{
		paths:  []string{devMsg + ".role"},
		folded: "developer and system items share the one marker-wrapped wire form and come back as system",
	}
	toolResultText = allowedDrop{
		paths:  []string{result2 + ".content[input_text].*"},
		folded: "text parts of a tool result flatten into its output string",
	}
	requestConfigDrop = annotated("canonical: RequestConfig dropped — it tells", "request_config.*")
	resultStatusDrop  = annotated("canonical: FunctionCallOutput.Status/RunningSeconds/SilentSeconds dropped —", result1+".status", result1+".running_seconds", result1+".silent_seconds")

	geminiFilenameDrop = annotated("canonical: FilePart.Filename dropped — Gemini API", userMsg+".content[input_file*].filename")
)

func annotated(text string, paths ...string) allowedDrop {
	return allowedDrop{paths: paths, annotation: text}
}

func carriable(why string, paths ...string) allowedDrop {
	return allowedDrop{paths: paths, carriable: why}
}

// allowedDrops lists, per shape, every field fullRequest loses on
// canonical → wire → canonical. Entries match in order.
var allowedDrops = map[string][]allowedDrop{
	"openai-chat": {
		hoistedSystem,
		requestConfigDrop,
		resultStatusDrop,
		toolResultText,
		annotated("canonical: SessionConfig dropped", "session_config.*"),
		annotated("canonical: CacheConfig.Instructions/Tools/History dropped", "cache_config.instructions", "cache_config.tools", "cache_config.history"),
		annotated("canonical: ItemCacheConfig.Anchor dropped — OpenAI", userMsg+".cache_config.anchor", call1+".cache_config.anchor", result1+".cache_config.anchor"),
		annotated(`canonical: Extensions keys outside the "openai." prefix dropped`, "extensions.acme.trace"),
		annotated("canonical: FunctionCall.ID/Status/ProviderData dropped — a CC tool call", call1+".id", call1+".status", call1+".provider_data"),
		annotated("canonical: non-text tool-result parts (images, files) dropped", result2+".content[input_image].*"),
		annotated("canonical: OutputTextPart.Annotations dropped — CC", assistMsg+".content[output_text].annotations*"),
		annotated("canonical: Message.ID/Status/ProviderData dropped — CC", "input[message:*].id", "input[message:*].status", "input[message:*].provider_data"),
		annotated("canonical: FilePart.FileURL dropped — a CC", userMsg+".content[input_file].file_url"),
		annotated("canonical: FilePart.MediaType dropped — a CC", userMsg+".content[input_file*].media_type"),
		annotated("canonical: reasoning dropped without rules.ReasoningField — CC", reasoning+".*"),
		annotated("canonical: Reasoning.BudgetTokens dropped — Chat Completions", opts+".reasoning.budget_tokens"),
		annotated("canonical: Reasoning.Summary dropped — Chat Completions", opts+".reasoning.summary"),
		annotated("canonical: TopK dropped — Chat Completions", opts+".sampling.top_k"),
		annotated("canonical: FunctionTool.ProviderData dropped — it holds a", tool+".provider_data"),
	},
	"openai-responses": {
		hoistedSystem,
		requestConfigDrop,
		resultStatusDrop,
		annotated("canonical: SessionConfig dropped", "session_config.*"),
		annotated("canonical: CacheConfig.Instructions/Tools/History dropped", "cache_config.instructions", "cache_config.tools", "cache_config.history"),
		annotated("canonical: ItemCacheConfig.Anchor dropped — OpenAI", userMsg+".cache_config.anchor", call1+".cache_config.anchor", result1+".cache_config.anchor"),
		annotated("canonical: Extensions keys other than openai.service_tier dropped", "extensions.acme.trace", "extensions.openai.logit_bias", "extensions.openai.logprobs", "extensions.openai.store", "extensions.openai.top_logprobs"),
		annotated("canonical: item Status dropped on Responses input", "input[*].status"),
		annotated("canonical: FunctionCall.ProviderData dropped unless it is the custom-call marker", call1+".provider_data"),
		annotated("canonical: Message.ProviderData dropped unless it holds a phase", userMsg+".provider_data", assistMsg+".provider_data"),
		annotated("canonical: text_citation annotations dropped", assistMsg+".content[output_text].annotations[text_citation].*"),
		annotated("canonical: FilePart.MediaType dropped — a Responses", userMsg+".content[input_file*].media_type"),
		annotated("canonical: BudgetTokens has no Responses wire equivalent", opts+".reasoning.budget_tokens"),
		annotated("canonical: Seed has no Responses wire equivalent", opts+".sampling.seed"),
		annotated("canonical: FrequencyPenalty has no Responses wire equivalent", opts+".sampling.frequency_penalty"),
		annotated("canonical: PresencePenalty has no Responses wire equivalent", opts+".sampling.presence_penalty"),
		annotated("canonical: stop_sequences dropped — the Responses API", opts+".sampling.stop"),
		annotated("canonical: TopK dropped — the Responses API", opts+".sampling.top_k"),
		annotated("canonical: FunctionTool.ProviderData dropped unless it holds a Responses custom tool", tool+".provider_data"),
	},
	"anthropic": {
		hoistedSystem,
		requestConfigDrop,
		resultStatusDrop,
		developerAsSystem,
		{paths: []string{"cache_config.ttl"}, folded: "a TTL over 5m rounds to Anthropic's 1h tier"},
		{paths: []string{"cache_config.history"}, folded: "History's breakpoint parses back as an anchor on the last input item"},
		annotated("canonical: oldest ItemCacheConfig anchors dropped — Anthropic caps", userMsg+".cache_config.anchor", call1+".cache_config.anchor"),
		annotated("canonical: SessionConfig dropped", "session_config.*"),
		annotated("canonical: CacheConfig.Key dropped — Anthropic", "cache_config.key"),
		annotated("canonical: Extensions dropped — no Anthropic-owned", "extensions.*"),
		annotated("canonical: Metadata dropped — Anthropic metadata", "metadata.*"),
		annotated("canonical: FunctionCall.ID/Status/ProviderData dropped — a tool_use block", call1+".id", call1+".status", call1+".provider_data"),
		annotated("canonical: OutputTextPart.Annotations dropped — Anthropic", assistMsg+".content[output_text].annotations*"),
		annotated("canonical: Message.ID/Status/ProviderData dropped — Anthropic", "input[message:*].id", "input[message:*].status", "input[message:*].provider_data"),
		annotated("canonical: ImagePart.Detail dropped — Anthropic", userMsg+".content[input_image].detail"),
		carriable("SerializeRequest writes no document title, the wire home for FilePart.Filename", userMsg+".content[input_file*].filename"),
		annotated("canonical: Reasoning.ID/Status/Summary dropped — a thinking block", reasoning+".id", reasoning+".status", reasoning+".summary*"),
		annotated("canonical: Format.Name/Description/Strict dropped — output_config.format", opts+".output.format.name", opts+".output.format.description", opts+".output.format.strict"),
		annotated("canonical: Output.Verbosity dropped — the Messages API", opts+".output.verbosity"),
		annotated("canonical: Reasoning.Summary dropped on the budget path", opts+".reasoning.summary"),
		annotated("canonical: Seed dropped — the Messages API", opts+".sampling.seed"),
		annotated("canonical: FrequencyPenalty dropped — the Messages API", opts+".sampling.frequency_penalty"),
		annotated("canonical: PresencePenalty dropped — the Messages API", opts+".sampling.presence_penalty"),
		annotated("canonical: Temperature/TopP/TopK dropped when reasoning is set", opts+".sampling.temperature", opts+".sampling.top_p", opts+".sampling.top_k"),
		annotated("canonical: FunctionTool.Strict dropped — Anthropic", tool+".strict"),
		annotated("canonical: FunctionTool.ProviderData dropped — it holds another", tool+".provider_data"),
	},
	"gemini": {
		hoistedSystem,
		requestConfigDrop,
		resultStatusDrop,
		developerAsSystem,
		toolResultText,
		{paths: []string{"model", "output_mode"}, folded: "the model and stream mode ride the generateContent URL, not the body"},
		annotated("canonical: SessionConfig dropped", "session_config.*"),
		annotated("canonical: CacheConfig dropped — Gemini", "cache_config.*"),
		annotated("canonical: ItemCacheConfig.Anchor dropped — Gemini", userMsg+".cache_config.anchor", call1+".cache_config.anchor", result1+".cache_config.anchor"),
		annotated("canonical: Extensions dropped — no Gemini-owned", "extensions.*"),
		annotated("canonical: User dropped — generateContent", "user"),
		annotated("canonical: Metadata dropped — generateContent", "metadata.*"),
		annotated("canonical: FunctionCall.ID/Status dropped — a Gemini functionCall", call1+".id", call1+".status"),
		annotated("canonical: non-text tool-result parts dropped — functionResponse.parts", result2+".content[input_image].*"),
		annotated("canonical: OutputTextPart.Annotations dropped — a Gemini", assistMsg+".content[output_text].annotations*"),
		annotated("canonical: Message.ID/Status dropped — Gemini", "input[message:*].id", "input[message:*].status", userMsg+".provider_data"),
		annotated("canonical: ImagePart.Detail dropped — per-part mediaResolution", userMsg+".content[input_image].detail"),
		geminiFilenameDrop,
		carriable("SerializeRequest sends an image URL as fileData, which ParseRequest reads back as a file",
			userMsg+".content[*"),
		annotated("canonical: Reasoning.ID/Status dropped — a thought part", reasoning+".id", reasoning+".status"),
		annotated("canonical: Reasoning.Summary dropped when Content is set", reasoning+".summary*"),
		annotated("canonical: Format.Name/Description/Strict dropped — responseJsonSchema", opts+".output.format.name", opts+".output.format.description", opts+".output.format.strict"),
		annotated("canonical: Output.Verbosity dropped — generateContent", opts+".output.verbosity"),
		annotated("canonical: Reasoning.Effort dropped — thinkingLevel", opts+".reasoning.effort"),
		annotated("canonical: Reasoning.Summary dropped — Gemini only toggles", opts+".reasoning.summary"),
		annotated("canonical: FunctionTool.Strict dropped — function declarations", tool+".strict"),
		annotated("canonical: FunctionTool.ProviderData dropped — it holds another", tool+".provider_data"),
		annotated("canonical: Tools.Parallel dropped — Gemini", "tools.parallel"),
	},
}

// The Vertex variant loses what the Gemini API form loses, except that its wire has a home for FilePart.Filename (displayName) it does not fill yet.
func init() {
	drops := slices.Clone(allowedDrops["gemini"])
	drops[slices.IndexFunc(drops, func(d allowedDrop) bool { return d.annotation == geminiFilenameDrop.annotation })] =
		carriable("Vertex parts take a displayName on inlineData and fileData, which the Vertex variant does not send yet", geminiFilenameDrop.paths...)
	allowedDrops["gemini-vertex"] = drops
}

// silentFeatureDrops are rejectedFeatures a shape serializes without an
// error while losing them; each is a skipped subtest until fixed.
var silentFeatureDrops = map[string]map[string]string{}
