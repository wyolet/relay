package openai

import (
	"encoding/json"

	"github.com/wyolet/relay/sdk/internal/msgtext"
	v1 "github.com/wyolet/relay/sdk/v1"
)

var (
	_ v1.MessageComparer      = CCTranslator{}
	_ v1.MessageComparer      = ResponsesTranslator{}
	_ v1.UntranslatedReporter = CCTranslator{}
)

// ComparableMessage leaves out the cache marks of the message, its parts and its tool calls.
func (CCTranslator) ComparableMessage(message any) any {
	m, ok := message.(map[string]any)
	if !ok {
		return message
	}
	dropCacheMarks(m)
	dropCacheMarksOfEach(m["content"])
	dropCacheMarksOfEach(m["tool_calls"])
	if content, ok := m["content"]; ok {
		m["content"] = msgtext.Single(content, "text")
	}
	return m
}

// HoldsUntranslated reports a tool call that is not a function call, such as a custom one: ParseRequest reads neither its name nor its input.
func (CCTranslator) HoldsUntranslated(message json.RawMessage) bool {
	var m struct {
		ToolCalls []struct {
			Type string `json:"type"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(message, &m) != nil {
		return false
	}
	for _, call := range m.ToolCalls {
		if call.Type != "" && call.Type != "function" {
			return true
		}
	}
	return false
}

// ComparableMessage leaves out the cache marks of the item and its parts, names the type an input message may leave out, and reads a string as the user message it stands for.
func (ResponsesTranslator) ComparableMessage(message any) any {
	if text, ok := message.(string); ok {
		return map[string]any{"type": string(ResponsesItemTypeMessage), "role": string(ResponsesRoleUser), "content": text}
	}
	item, ok := message.(map[string]any)
	if !ok {
		return message
	}
	if _, typed := item["type"]; !typed && item["role"] != nil {
		item["type"] = string(ResponsesItemTypeMessage)
	}
	dropCacheMarks(item)
	for _, member := range []string{"content", "output"} {
		if parts, ok := item[member]; ok {
			dropCacheMarksOfEach(parts)
			item[member] = msgtext.Single(parts, string(ResponsesPartTypeInputText), string(ResponsesPartTypeOutputText))
		}
	}
	return item
}

// dropCacheMarks removes OpenAI's own mark and cache_control, which clients send to a compatible host in front of a vendor that takes it.
func dropCacheMarks(holder map[string]any) {
	delete(holder, "prompt_cache_breakpoint")
	delete(holder, "cache_control")
}

func dropCacheMarksOfEach(list any) {
	entries, _ := list.([]any)
	for _, entry := range entries {
		if holder, ok := entry.(map[string]any); ok {
			dropCacheMarks(holder)
		}
	}
}
