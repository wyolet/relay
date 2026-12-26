package openai

import (
	"encoding/json"
	"fmt"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// SerializeRequest encodes a canonical *v1.Request to a CC /v1/chat/completions body.
func (t CCTranslator) SerializeRequest(req *v1.Request) ([]byte, error) {
	return t.SerializeRequestWithRules(req, v1.WireRules{})
}

// SerializeRequestWithRules is SerializeRequest for an upstream that reads CC under rules. rules.ReasoningField is "reasoning_content" or "reasoning".
func (CCTranslator) SerializeRequestWithRules(req *v1.Request, rules v1.WireRules) ([]byte, error) {
	switch rules.ReasoningField {
	case "", ccReasoningFieldStd, ccReasoningFieldOllama:
	default:
		return nil, fmt.Errorf("cc serialize_request: unsupported reasoning field %q", rules.ReasoningField)
	}
	if rules.SystemInPlace && rules.SystemAsUser {
		return nil, fmt.Errorf("cc serialize_request: wire rules SystemInPlace and SystemAsUser contradict")
	}
	if len(req.Model) == 0 {
		return nil, fmt.Errorf("cc serialize_request: model is required")
	}
	model := req.Model[0]

	out := &FullChatRequest{
		Model:    model,
		User:     req.User,
		Metadata: req.Metadata,
	}
	if req.CacheConfig != nil {
		out.PromptCacheKey = req.CacheConfig.Key
		out.PromptCacheRetention = openaiCacheRetention(req.CacheConfig)
		// canonical: CacheConfig.Instructions/Tools/History dropped — OpenAI
		// caches prefixes automatically; the breakpoint flags have no wire form.
	}
	// canonical: SessionConfig dropped — it names the session in relay's records and never reaches a provider.
	// canonical: Extensions keys outside the "openai." prefix dropped — rule 7:
	// an adapter ignores keys it does not own.
	if err := ccApplyExtensions(out, req.Extensions); err != nil {
		return nil, fmt.Errorf("cc serialize_request: %w", err)
	}

	// Extract model-specific options.
	if opts := req.ModelOptsFor(model); opts != nil {
		if opts.Sampling != nil {
			s := opts.Sampling
			out.Temperature = s.Temperature
			out.TopP = s.TopP
			out.MaxTokens = s.MaxTokens
			out.FrequencyPenalty = s.FrequencyPenalty
			out.PresencePenalty = s.PresencePenalty
			if s.Seed != nil {
				seed := int64(*s.Seed)
				out.Seed = &seed
			}
			if len(s.Stop) > 0 {
				if b, err := json.Marshal(s.Stop); err == nil {
					out.Stop = b
				}
			}
			// canonical: TopK dropped — Chat Completions has no top_k parameter.
		}
		if opts.Reasoning != nil {
			out.ReasoningEffort = opts.Reasoning.Effort
			// canonical: Reasoning.Summary dropped — Chat Completions returns no
			// reasoning summaries and has no parameter to request one.
			// canonical: Reasoning.BudgetTokens dropped — Chat Completions takes
			// an effort level only, no token budget.
		}
		if opts.Output != nil {
			out.Verbosity = opts.Output.Verbosity
			if opts.Output.Format != nil {
				rf, err := ccFormatToResponseFormat(opts.Output.Format)
				if err != nil {
					return nil, err
				}
				out.ResponseFormat = rf
			}
		}
	}

	// Tools are task-level (req.Tools), shared across models — not per-model.
	if tc := req.Tools; tc != nil {
		for _, tool := range tc.Definitions {
			ft, ok := tool.(*v1.FunctionTool)
			if !ok {
				return nil, fmt.Errorf("cc serialize_request: unsupported tool type %T", tool)
			}
			params := ft.Parameters
			if params == nil {
				params = json.RawMessage(`{}`)
			}
			// canonical: FunctionTool.ProviderData dropped — it holds a
			// Responses-only tool definition; CC gets the lowered function schema.
			out.Tools = append(out.Tools, Tool{
				Type: "function",
				Function: FunctionDef{
					Name:        ft.Name,
					Description: ft.Description,
					Parameters:  params,
					Strict:      ft.Strict,
				},
			})
		}
		out.ParallelToolCalls = tc.Parallel
		if tc.Choice != nil {
			b, err := ccToolChoiceFromCanonical(tc.Choice)
			if err != nil {
				return nil, fmt.Errorf("cc serialize_request: %w", err)
			}
			out.ToolChoice = b
		}
	}

	// Stream flag + include_usage so the terminal chunk carries token counts.
	if req.OutputMode == v1.OutputModeStream {
		t := true
		out.Stream = &t
		out.StreamOptions = &StreamOptions{IncludeUsage: true}
	}

	// Messages: instructions (+ hoist-flagged system items) → leading system
	// message; other items → messages. Non-hoisted system items stay
	// positional — CC supports the system role anywhere natively, and
	// rules.SystemAsUser wraps them for an upstream that does not.
	input, hoistedSys := v1.SplitHoistedSystem(req.Input)
	instructions := req.Instructions
	if hoistedSys != "" {
		if instructions != "" {
			instructions = instructions + "\n" + hoistedSys
		} else {
			instructions = hoistedSys
		}
	}
	msgs, err := canonicalItemsToCC(instructions, input, rules)
	if err != nil {
		return nil, fmt.Errorf("cc serialize_request: %w", err)
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("cc serialize_request: %w: no messages to send", v1.ErrUnsupportedRequest)
	}
	out.Messages = msgs

	return json.Marshal(out)
}

// hasOpts returns true if any field in opts is set.
func hasOpts(opts *v1.ModelOpts) bool {
	return opts.Sampling != nil || opts.Reasoning != nil || opts.Output != nil
}

// canonicalItemsToCC converts canonical items and instructions to CC messages.
//
// Under rules.ReasoningField every assistant message carries the reasoning items before it, never only the latest turn's: a message must render the same in every later request, or the upstream's prefix cache stops matching.
func canonicalItemsToCC(instructions string, items []v1.Item, rules v1.WireRules) ([]ChatMessage, error) {
	var msgs []ChatMessage
	// reasoning holds the text of the reasoning items since the last message, for the assistant message they precede.
	var reasoning []string

	if instructions != "" {
		content, _ := json.Marshal(instructions)
		msgs = append(msgs, ChatMessage{Role: "system", Content: content})
	}

	for _, item := range items {
		switch v := item.(type) {
		case *v1.Message:
			if rules.SystemAsUser && len(msgs) > 0 && (v.Role == v1.RoleSystem || v.Role == v1.RoleDeveloper) {
				// canonical: Message.ID/Status/ProviderData and ItemCacheConfig.Anchor dropped — as for any CC message (canonicalMessageToCC).
				reasoning = reasoning[:0]
				if text := ccSystemText(v); text != "" {
					msgs = append(msgs, ccWrappedSystem(text))
				}
				continue
			}
			msg, err := canonicalMessageToCC(v)
			if err != nil {
				return nil, err
			}
			if v.Role == v1.RoleAssistant {
				ccAttachReasoning(&msg, rules.ReasoningField, reasoning)
			}
			reasoning = reasoning[:0]
			msgs = append(msgs, msg)

		case *v1.FunctionCall:
			// canonical: FunctionCall.ID/Status/ProviderData dropped — a CC tool call carries only its call id, which ParseRequest reuses as the item id.
			// canonical: ItemCacheConfig.Anchor dropped — OpenAI caches prefixes automatically; a per-item breakpoint has no wire form.
			// Attach to the last assistant message if possible; otherwise synthesize.
			tc := ToolCall{
				ID:   v.CallID,
				Type: "function",
				Function: ToolCallFunction{
					Name:      v.Name,
					Arguments: v.Arguments,
				},
			}
			if len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" {
				msgs[len(msgs)-1].ToolCalls = append(msgs[len(msgs)-1].ToolCalls, tc)
			} else {
				nullContent, _ := json.Marshal(nil)
				msgs = append(msgs, ChatMessage{
					Role:      "assistant",
					Content:   nullContent,
					ToolCalls: []ToolCall{tc},
				})
			}
			ccAttachReasoning(&msgs[len(msgs)-1], rules.ReasoningField, reasoning)
			reasoning = reasoning[:0]

		case *v1.FunctionCallOutput:
			// canonical: ItemCacheConfig.Anchor dropped — OpenAI caches prefixes automatically; a per-item breakpoint has no wire form.
			content := ccSerializeFunctionCallOutput(v)
			reasoning = reasoning[:0]
			msgs = append(msgs, ChatMessage{
				Role:       "tool",
				ToolCallID: v.CallID,
				Content:    content,
			})

		case *v1.Reasoning:
			// canonical: reasoning dropped without rules.ReasoningField — CC defines no reasoning input field, and some upstreams reject one.
			// canonical: Reasoning.ProviderData dropped — a CC upstream takes reasoning back as text only.
			// canonical: reasoning not followed by an assistant message dropped — CC carries reasoning only on an assistant message.
			if rules.ReasoningField != "" {
				reasoning = append(reasoning, ccReasoningText(v))
			}
		}
	}

	if rules.ReasoningField != "" && rules.EmptyReasoning {
		empty := ""
		for i := range msgs {
			if slot := ccReasoningSlot(&msgs[i], rules.ReasoningField); msgs[i].Role == "assistant" && *slot == nil {
				*slot = &empty
			}
		}
	}

	if rules.UserTurnRequired && ccOnlySystem(msgs) {
		msgs = append(msgs, ccWrappedSystem(ccContentToText(msgs[len(msgs)-1].Content)))
	}

	return msgs, nil
}

// ccSystemText is a system message's text parts concatenated.
func ccSystemText(m *v1.Message) string {
	// canonical: non-text parts of a system message sent as a user turn dropped — the WrapSystemMarker form holds text only.
	var text string
	for _, p := range m.Content {
		switch tp := p.(type) {
		case *v1.TextPart:
			text += tp.Text
		case *v1.OutputTextPart:
			text += tp.Text
		}
	}
	return text
}

// ccWrappedSystem is the user turn carrying system text in the WrapSystemMarker form.
func ccWrappedSystem(text string) ChatMessage {
	content, _ := json.Marshal(v1.WrapSystemMarker(text))
	return ChatMessage{Role: "user", Content: content}
}

// ccOnlySystem reports whether msgs holds messages and every one is a system message.
func ccOnlySystem(msgs []ChatMessage) bool {
	for _, m := range msgs {
		if m.Role != "system" {
			return false
		}
	}
	return len(msgs) > 0
}

// ccAttachReasoning adds the reasoning texts to msg under field, after any it already carries, joined in order by newlines. A text-less reasoning item still sets the field, to "". No-op when field is empty or there is no reasoning.
func ccAttachReasoning(msg *ChatMessage, field string, texts []string) {
	if field == "" || len(texts) == 0 {
		return
	}
	slot := ccReasoningSlot(msg, field)
	var joined string
	if *slot != nil {
		joined = **slot
	}
	for _, t := range texts {
		if t == "" {
			continue
		}
		if joined != "" {
			joined += "\n"
		}
		joined += t
	}
	*slot = &joined
}

// ccReasoningSlot returns msg's field for the reasoning field name, reasoning_content unless it is the "reasoning" field.
func ccReasoningSlot(msg *ChatMessage, field string) **string {
	if field == ccReasoningFieldOllama {
		return &msg.Reasoning
	}
	return &msg.ReasoningContent
}

// ccReasoningText is a reasoning item's text: its raw content, else its summaries concatenated; "" for an item with neither (encrypted only).
func ccReasoningText(r *v1.Reasoning) string {
	if r.Content != "" {
		return r.Content
	}
	var text string
	for _, s := range r.Summary {
		text += s.Text
	}
	return text
}

// ccToolChoice is the CC forced-function form; it nests the name under
// "function", unlike the flat canonical/Responses {type, name} object.
type ccToolChoice struct {
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

func ccToolChoiceFromCanonical(c *v1.ToolChoice) (json.RawMessage, error) {
	if hasAllowedList(c) {
		return ccAllowedChoiceFromCanonical(c)
	}
	if c.Mode != "function" {
		return json.Marshal(c)
	}
	w := ccToolChoice{Type: "function"}
	w.Function.Name = c.FunctionName
	return json.Marshal(w)
}

// ccToolChoiceToCanonical reads the CC form; the flat form is accepted too
// since lenient clients send it.
func ccToolChoiceToCanonical(raw json.RawMessage) (*v1.ToolChoice, error) {
	if len(raw) > 0 && raw[0] == '{' {
		var w ccAllowedChoice
		if err := json.Unmarshal(raw, &w); err == nil && w.Type == "allowed_tools" {
			return ccAllowedChoiceToCanonical(&w)
		}
	}
	choice := &v1.ToolChoice{}
	if err := json.Unmarshal(raw, choice); err != nil {
		return nil, err
	}
	if choice.Mode == "function" && choice.FunctionName == "" {
		var w ccToolChoice
		if err := json.Unmarshal(raw, &w); err == nil {
			choice.FunctionName = w.Function.Name
		}
	}
	return choice, nil
}

// defaultSchemaName fills the name OpenAI requires on a json_schema format; nameless schemas come from shapes without one (Anthropic output_config.format).
const defaultSchemaName = "response"

// jsonSchemaName returns the format's name, or defaultSchemaName when it has none.
func jsonSchemaName(f *v1.Format) string {
	if f.Name == "" {
		return defaultSchemaName
	}
	return f.Name
}

// ccFormatToResponseFormat converts a canonical v1.Format to a CC ResponseFormat.
func ccFormatToResponseFormat(f *v1.Format) (*ResponseFormat, error) {
	switch f.Type {
	case "text":
		return nil, nil
	case "json_object":
		return &ResponseFormat{Type: "json_object"}, nil
	case "json_schema":
		inner := map[string]any{
			"name":   jsonSchemaName(f),
			"schema": f.Schema,
		}
		if f.Description != "" {
			inner["description"] = f.Description
		}
		if f.Strict != nil {
			inner["strict"] = *f.Strict
		}
		b, err := json.Marshal(inner)
		if err != nil {
			return nil, fmt.Errorf("cc serialize_request: json_schema format: %w", err)
		}
		return &ResponseFormat{Type: "json_schema", JSONSchema: b}, nil
	default:
		return &ResponseFormat{Type: f.Type}, nil
	}
}

// --- CC → canonical stream ---
