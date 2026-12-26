package anthropic

import (
	"encoding/json"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// anthropicMessagesToCanonical converts Anthropic messages to canonical []v1.Item.
// Each message role maps directly. Content blocks within each message are parsed.
func anthropicMessagesToCanonical(raws []json.RawMessage, breakpoints *cacheBreakpoints) ([]v1.Item, error) {
	var items []v1.Item
	for _, raw := range raws {
		var msg struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}

		switch msg.Role {
		case "user":
			parts, err := anthropicContentToCanonicalParts(msg.Content)
			if err != nil {
				return nil, err
			}
			// tool_result blocks inside user messages become FunctionCallOutput items.
			toolResults, textParts := splitToolResults(parts, msg.Content, breakpoints)
			for _, tr := range toolResults {
				items = append(items, tr)
			}
			anchor := breakpoints.contentAnchor(msg.Content)
			if sysItem := unwrapSystemUserTurn(toolResults, textParts); sysItem != nil {
				sysItem.CacheConfig = anchor
				items = append(items, sysItem)
			} else if len(textParts) > 0 {
				items = append(items, &v1.Message{Role: v1.RoleUser, Content: textParts, CacheConfig: anchor})
			}

		case "system":
			// Mid-conversation system message (role:system inside the messages
			// array, distinct from the top-level system field) — kept positional.
			// canonical: per-message output_config dropped — canonical effort is
			// request-level only; an effort-only system message parses to nothing.
			parts, err := anthropicContentToCanonicalParts(msg.Content)
			if err != nil {
				return nil, err
			}
			if len(parts) > 0 {
				items = append(items, &v1.Message{Role: v1.RoleSystem, Content: parts, CacheConfig: breakpoints.contentAnchor(msg.Content)})
			}

		case "assistant":
			msgItem, assistantItems, err := anthropicAssistantContentToItems(msg.Content, breakpoints)
			if err != nil {
				return nil, err
			}
			if msgItem != nil {
				msgItem.CacheConfig = breakpoints.contentAnchor(msg.Content)
			}
			items = append(items, assistantItems...)

		default:
			// Unknown roles become user messages.
			parts, _ := anthropicContentToCanonicalParts(msg.Content)
			if len(parts) > 0 {
				items = append(items, &v1.Message{Role: v1.RoleUser, Content: parts, CacheConfig: breakpoints.contentAnchor(msg.Content)})
			}
		}
	}
	return items, nil
}

// anthropicContentToCanonicalParts converts Anthropic content (string or []block) to canonical []Part.
func anthropicContentToCanonicalParts(raw json.RawMessage) ([]v1.Part, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	// Plain string
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []v1.Part{&v1.TextPart{Text: s}}, nil
	}
	// Array of blocks
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, err
	}
	var parts []v1.Part
	for _, b := range blocks {
		var probe struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(b, &probe); err != nil {
			continue
		}
		// tool_result blocks are handled separately in splitToolResults.
		if p := anthropicBlockToPart(b, probe.Type); p != nil {
			parts = append(parts, p)
		}
	}
	return parts, nil
}

// anthropicBlockToPart maps a text, image or document content block to a canonical part.
// Any other block type (or an image or document with no usable source) yields nil.
func anthropicBlockToPart(raw json.RawMessage, blockType string) v1.Part {
	switch blockType {
	case "text":
		var block struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &block)
		return &v1.TextPart{Text: block.Text}
	case "image":
		if url := anthropicImageBlockToURL(raw); url != "" {
			return &v1.ImagePart{ImageURL: url}
		}
	case "document":
		if p := anthropicDocumentBlockToPart(raw); p != nil {
			return p
		}
	}
	return nil
}

// anthropicDocumentBlockToPart inverts the FilePart → document mapping of canonicalPartToAnthropicBlock.
func anthropicDocumentBlockToPart(raw json.RawMessage) *v1.FilePart {
	// canonical: document title/context/citations dropped — FilePart has no slot for them.
	var block struct {
		Source struct {
			Type      string `json:"type"`
			URL       string `json:"url"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
			FileID    string `json:"file_id"`
		} `json:"source"`
	}
	if err := json.Unmarshal(raw, &block); err != nil {
		return nil
	}
	return documentSourceToPart(blockSource(block.Source))
}

// splitToolResults extracts tool_result blocks from raw content and returns them as
// FunctionCallOutput items + remaining text/image parts.
func splitToolResults(parts []v1.Part, raw json.RawMessage, breakpoints *cacheBreakpoints) ([]*v1.FunctionCallOutput, []v1.Part) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, parts
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, parts
	}
	var toolResults []*v1.FunctionCallOutput
	var textParts []v1.Part
	for _, b := range blocks {
		var probe struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   json.RawMessage `json:"is_error"`
			Status    json.RawMessage `json:"status"`
		}
		if err := json.Unmarshal(b, &probe); err != nil {
			continue
		}
		if probe.Type == "tool_result" {
			output := ""
			var mediaParts []v1.Part
			if len(probe.Content) > 0 {
				// content can be string or array of blocks
				if probe.Content[0] == '"' {
					_ = json.Unmarshal(probe.Content, &output)
				} else {
					var contentParts []v1.Part
					contentParts, _ = anthropicContentToCanonicalParts(probe.Content)
					hasMedia := false
					for _, p := range contentParts {
						if tp, ok := p.(*v1.TextPart); ok {
							output += tp.Text
						} else {
							hasMedia = true
						}
					}
					// Media-carrying tool results (image blocks — e.g. a file
					// read returning a PNG) keep the full part list on Content
					// so downstream serializers can emit it; text-only results
					// stay on the plain Output string as before.
					if hasMedia {
						mediaParts = contentParts
					}
				}
			}
			toolResults = append(toolResults, &v1.FunctionCallOutput{
				CallID:      probe.ToolUseID,
				Status:      toolResultStatus(probe.IsError, probe.Status),
				Output:      output,
				Content:     mediaParts,
				CacheConfig: breakpoints.blockAnchor(b),
			})
		} else if p := anthropicBlockToPart(b, probe.Type); p != nil {
			textParts = append(textParts, p)
		}
	}
	return toolResults, textParts
}

// toolResultStatus maps a tool_result's raw is_error and status, which say that the call failed in two ways. Anything else means nothing was reported, so a history without failures stays one without statuses.
//
// canonical: status "running" dropped — a request with async tools is not translated, see UsesAsyncTools.
func toolResultStatus(isError, status []byte) v1.Status {
	if string(isError) == "true" || string(stringValue(status)) == "failed" {
		return v1.StatusFailed
	}
	return ""
}

// anthropicAssistantContentToItems converts an assistant message content to canonical items in wire order.
// All text blocks join one Message, placed where the first one sits; the Message is also returned on its own (nil when there is none).
func anthropicAssistantContentToItems(raw json.RawMessage, breakpoints *cacheBreakpoints) (*v1.Message, []v1.Item, error) {
	if len(raw) == 0 || string(raw) == "null" {
		msg := &v1.Message{Role: v1.RoleAssistant}
		return msg, []v1.Item{msg}, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, nil, err
		}
		msg := &v1.Message{
			Role:    v1.RoleAssistant,
			Content: []v1.Part{&v1.OutputTextPart{Text: s}},
		}
		return msg, []v1.Item{msg}, nil
	}

	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, nil, err
	}

	var msgItem *v1.Message
	var items []v1.Item
	for _, b := range blocks {
		var probe struct {
			Type      string          `json:"type"`
			Text      string          `json:"text,omitempty"`
			ID        string          `json:"id,omitempty"`
			Name      string          `json:"name,omitempty"`
			Input     json.RawMessage `json:"input,omitempty"`
			Thinking  string          `json:"thinking,omitempty"`
			Signature string          `json:"signature,omitempty"`
			Data      string          `json:"data,omitempty"`
		}
		if err := json.Unmarshal(b, &probe); err != nil {
			continue
		}
		switch probe.Type {
		case "text":
			if msgItem == nil {
				msgItem = &v1.Message{Role: v1.RoleAssistant}
				items = append(items, msgItem)
			}
			msgItem.Content = append(msgItem.Content, &v1.OutputTextPart{Text: probe.Text})
		case "tool_use":
			args := "{}"
			if len(probe.Input) > 0 {
				args = string(probe.Input)
			}
			items = append(items, &v1.FunctionCall{
				ID:          probe.ID,
				CallID:      probe.ID,
				Name:        probe.Name,
				Arguments:   args,
				CacheConfig: breakpoints.blockAnchor(b),
			})
		case "thinking":
			items = append(items, thinkingToReasoning(probe.Thinking, probe.Signature))
		case "redacted_thinking":
			items = append(items, redactedThinkingToReasoning(probe.Data))
		}
	}

	if len(items) == 0 {
		msgItem = &v1.Message{Role: v1.RoleAssistant}
		items = append(items, msgItem)
	}
	return msgItem, items, nil
}

// anthropicImageBlockToURL converts an Anthropic image content block to a URL string.
func anthropicImageBlockToURL(raw json.RawMessage) string {
	var block struct {
		Source struct {
			Type      string `json:"type"`
			URL       string `json:"url,omitempty"`
			MediaType string `json:"media_type,omitempty"`
			Data      string `json:"data,omitempty"`
		} `json:"source"`
	}
	if err := json.Unmarshal(raw, &block); err != nil {
		return ""
	}
	return imageSourceToURL(blockSource{Type: block.Source.Type, URL: block.Source.URL, MediaType: block.Source.MediaType, Data: block.Source.Data})
}
