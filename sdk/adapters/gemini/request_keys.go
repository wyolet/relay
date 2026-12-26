package gemini

import v1 "github.com/wyolet/relay/sdk/v1"

var _ v1.RequestKeysProvider = GeminiTranslator{}

// RequestKeys names no stream member: the URL selects streaming.
func (GeminiTranslator) RequestKeys() v1.RequestKeys { return v1.RequestKeys{Messages: "contents"} }
