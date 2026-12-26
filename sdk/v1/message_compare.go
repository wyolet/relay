package v1

import (
	"encoding/json"

	"github.com/wyolet/relay/sdk/internal/msgtext"
)

// MessageComparer is an optional companion to Translator for wire shapes that can spell one message in several ways: with or without a cache mark, its text as a string or as a single text block.
type MessageComparer interface {
	// ComparableMessage returns one spelling for all of them, for a message of a request body decoded from JSON, or for the whole conversation where the shape takes it as one string. It may change message in place. Two messages are the same when the results are equal.
	ComparableMessage(message any) any
}

// UntranslatedReporter is an optional companion to Translator for wire shapes in which one message of the model can hold blocks that ParseRequest gives no item for, such as a hosted tool call.
type UntranslatedReporter interface {
	// HoldsUntranslated reports whether message, one of the model's in a request body, holds such a block.
	HoldsUntranslated(message json.RawMessage) bool
}

// ComparableMessage leaves out the item's cache_config and reads a string as the user message it stands for.
func (IdentityTranslator) ComparableMessage(message any) any {
	if text, ok := message.(string); ok {
		return map[string]any{"type": string(ItemTypeMessage), "role": string(RoleUser), "content": text}
	}
	item, ok := message.(map[string]any)
	if !ok {
		return message
	}
	delete(item, "cache_config")
	content, ok := item["content"]
	if !ok {
		return item
	}
	content = msgtext.Single(content, string(PartTypeInputText), string(PartTypeOutputText))
	item["content"] = content
	// A result carries its text in output, and blocks in content.
	if _, isText := content.(string); isText && item["type"] == string(ItemTypeFunctionCallOutput) && item["output"] == nil {
		delete(item, "content")
		item["output"] = content
	}
	return item
}
