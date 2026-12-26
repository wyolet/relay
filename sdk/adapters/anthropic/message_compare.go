package anthropic

import (
	"encoding/json"

	"github.com/wyolet/relay/sdk/internal/msgtext"
	v1 "github.com/wyolet/relay/sdk/v1"
)

var (
	_ v1.MessageComparer      = AnthropicTranslator{}
	_ v1.UntranslatedReporter = AnthropicTranslator{}
)

// ComparableMessage leaves out the cache_control of the message's blocks, and of the blocks inside a tool result or a document.
func (AnthropicTranslator) ComparableMessage(message any) any {
	if m, ok := message.(map[string]any); ok {
		compareContent(m)
	}
	return message
}

// compareContent works on the content of a message, a block or a document's source. The input of a tool call is not content: a cache_control in it is an argument.
func compareContent(holder map[string]any) {
	content, ok := holder["content"]
	if !ok {
		return
	}
	blocks, _ := content.([]any)
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		delete(block, "cache_control")
		compareContent(block)
		if source, ok := block["source"].(map[string]any); ok {
			compareContent(source)
		}
	}
	holder["content"] = msgtext.Single(content, "text")
}

// HoldsUntranslated reports a block of a type that assistantItems does not read.
func (AnthropicTranslator) HoldsUntranslated(message json.RawMessage) bool {
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(message, &m) != nil || json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		switch block.Type {
		case "text", "tool_use", "thinking", "redacted_thinking":
		default:
			return true
		}
	}
	return false
}
