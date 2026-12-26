package openai

import v1 "github.com/wyolet/relay/sdk/v1"

var (
	_ v1.RequestKeysProvider = CCTranslator{}
	_ v1.RequestKeysProvider = ResponsesTranslator{}
)

// RequestKeys names Chat Completions' stream bool and message list.
func (CCTranslator) RequestKeys() v1.RequestKeys {
	return v1.RequestKeys{Stream: "stream", Messages: "messages"}
}

// RequestKeys names the Responses API's stream bool, its input, and the two ways to continue what OpenAI has stored.
func (ResponsesTranslator) RequestKeys() v1.RequestKeys {
	return v1.RequestKeys{Stream: "stream", Messages: "input", PreviousResponse: "previous_response_id", StoredConversation: "conversation"}
}
