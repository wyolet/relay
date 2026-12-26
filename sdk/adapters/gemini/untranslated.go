package gemini

import (
	"encoding/json"

	v1 "github.com/wyolet/relay/sdk/v1"
)

var _ v1.UntranslatedReporter = GeminiTranslator{}

// HoldsUntranslated reports a part that is neither text, a thought nor a function call: generated media, or code the model ran.
func (GeminiTranslator) HoldsUntranslated(message json.RawMessage) bool {
	var m struct {
		Parts []map[string]json.RawMessage `json:"parts"`
	}
	if json.Unmarshal(message, &m) != nil {
		return false
	}
	for _, part := range m.Parts {
		for member := range part {
			switch member {
			case "text", "thought", "thoughtSignature", "thought_signature", "functionCall", "function_call":
			default:
				return true
			}
		}
	}
	return false
}
