package v1

// RequestKeys names the top-level members of a wire shape's request body that are read from a body without translating it.
type RequestKeys struct {
	// Stream is the member that selects streaming. Empty when the shape selects it outside the body (the URL).
	Stream string

	// StreamOn is the string value of Stream that selects streaming. Empty when Stream holds a bool.
	StreamOn string

	// Messages is the member that holds the conversation: an array of messages, or in some shapes one string.
	Messages string

	// PreviousResponse and StoredConversation are the members that name messages the provider has stored; a request with one of them set holds only what comes after those. Empty for a shape that always sends the whole conversation.
	PreviousResponse, StoredConversation string
}

// RequestKeysProvider is an optional companion to Translator for wire shapes whose request bodies are read without being translated.
type RequestKeysProvider interface {
	RequestKeys() RequestKeys
}

// RequestKeys names output_mode as the canonical stream selector and input as the conversation.
func (IdentityTranslator) RequestKeys() RequestKeys {
	return RequestKeys{Stream: "output_mode", StreamOn: OutputModeStream, Messages: "input"}
}
