package v1

// Translator converts between a vendor's wire shape and canonical.
// All methods are stateless — a single Translator value is reused across
// requests. Per-stream state lives in the closures returned by the two
// stream factories.
type Translator interface {
	// ParseRequest reads a vendor's wire request body and returns canonical.
	ParseRequest(body []byte) (*Request, error)

	// SerializeRequest emits a vendor's wire request body from canonical.
	SerializeRequest(req *Request) ([]byte, error)

	// ParseResponse reads a vendor's wire response body and returns canonical.
	ParseResponse(body []byte) (*Response, error)

	// SerializeResponse emits a vendor's wire response body from canonical.
	// req is the original canonical request, passed for wire shapes that
	// require request-echo on the response (e.g. OpenAI Responses). May
	// be nil if the caller doesn't have it or the adapter doesn't need it.
	SerializeResponse(resp *Response, req *Request) ([]byte, error)

	// NewToCanonicalStream returns a stateful per-stream function that
	// converts one SSE chunk from the vendor's stream shape into one or
	// more canonical SSE chunks. Returns nil if no transform is needed
	// (identity, e.g. when the wire IS canonical).
	NewToCanonicalStream() func(chunk []byte) ([]byte, error)

	// NewFromCanonicalStream returns a stateful per-stream function that
	// converts one SSE chunk from canonical into one or more chunks of
	// the vendor's stream shape. Returns nil for identity.
	NewFromCanonicalStream() func(chunk []byte) ([]byte, error)
}

// WireRules are how one upstream reads a wire shape differently from the shape's own definition, for the parts a Translator renders into a request. The zero value renders the shape as defined.
type WireRules struct {
	// ReasoningField is the assistant-message field, spelled as the shape names it, that carries prior reasoning back to the upstream. Empty sends no reasoning.
	ReasoningField string
	// EmptyReasoning sends ReasoningField with an empty value on an assistant message that has no reasoning. Ignored when ReasoningField is empty.
	EmptyReasoning bool
	// SystemAsUser sends every system or developer message other than the request's first message as a user turn holding its text in the WrapSystemMarker form, for an upstream that rejects or ignores a system message past the start of the conversation. Whether a message is wrapped depends only on what precedes it, so it renders the same in every later request.
	SystemAsUser bool
	// UserTurnRequired ends a request made of system messages only with a user turn repeating the last one in the WrapSystemMarker form, for an upstream that answers such a request with nothing. The system messages keep their form; the added turn is dropped once the conversation has a turn of its own, so the prefix before it still matches.
	UserTurnRequired bool
	// SystemInPlace sends every system or developer message past the start of the conversation as the shape's own system message where it stands, for an upstream model that takes one in a shape whose definition has none: Anthropic Messages without it sends the message as a user turn in the WrapSystemMarker form. The form depends only on the upstream model, so it never changes for a message already sent; a position the upstream refuses is its error to return. The exception is AsyncToolsNative on Anthropic Messages, where a reply that only waited is left out: a system message then followed by a user message is a user turn. Chat Completions keeps such a message in place without it. Contradicts SystemAsUser.
	SystemInPlace bool
	// AsyncToolsNative writes tool calls and their outputs in the vendor's own form for calls that run in the background. A shape without one refuses it. Unlike the other rules it can follow from the request (TranslationConfig.AsyncTools) and not only from the upstream.
	AsyncToolsNative bool
	// CacheLifetime is the form CacheConfig.TTL is sent in, for an upstream model that does not take the one the shape's translator uses by itself. Empty keeps that one.
	CacheLifetime CacheLifetimeForm
	// InstructionsAsMessage sends Request.Instructions, with the text of the hoisted messages after them, as a developer message at the start of the input instead of in the shape's top-level field, for an upstream model that does not cache that field. Only a shape that has both forms takes it: OpenAI Responses.
	InstructionsAsMessage bool
}

// CacheLifetimeForm is a value of WireRules.CacheLifetime.
type CacheLifetimeForm string

const (
	// CacheLifetimeLongOnly is the translator's own form for a model that takes only its longest lifetime: a shorter TTL is not sent.
	CacheLifetimeLongOnly CacheLifetimeForm = "long_only"
	// CacheLifetimeOptions sends the TTL inside the shape's object of cache options.
	CacheLifetimeOptions CacheLifetimeForm = "options"
)

// WireRulesSerializer is an optional companion to Translator for shapes whose request rendering depends on WireRules. A rule the shape cannot apply is an error, never ignored. SerializeRequestWithRules with zero rules equals SerializeRequest.
type WireRulesSerializer interface {
	SerializeRequestWithRules(req *Request, rules WireRules) ([]byte, error)
}

// WireRulesReader is an optional companion to WireRulesSerializer for a shape whose response can hold what only the rules put into the request, and the caller must not see. ReaderFor returns the Translator that reads the response to req as SerializeRequestWithRules wrote it under rules: the receiver itself when that reads it already. Like it, the result holds no per-stream state.
type WireRulesReader interface {
	ReaderFor(req *Request, rules WireRules) Translator
}

// RequestAwareStream is an optional companion to Translator for wire shapes whose outbound stream cannot be rendered from the canonical events alone — the shape of an item can depend on how the matching tool was DEFINED on the request. Callers holding the canonical request should prefer it; the seed becomes per-stream closure state, so the Translator value stays stateless.
type RequestAwareStream interface {
	NewFromCanonicalStreamFor(req *Request) func(chunk []byte) ([]byte, error)
}

// SummaryStream is an optional companion to Translator for callers that read only a stream's Summary (StreamSummarizer, ExtractSummary). NewSummaryStream returns the same to-canonical transform as NewToCanonicalStream plus a cheap predicate over each raw vendor frame (one event, separator stripped), called before the frame is translated: false means translating it cannot change the Summary, so the caller skips it. The predicate may read the transform's per-stream state, which is why one call returns both; the Translator value stays stateless.
type SummaryStream interface {
	NewSummaryStream() (toCanon func(chunk []byte) ([]byte, error), affectsSummary func(frame []byte) bool)
}

// StreamResponseID is an optional companion to Translator: StreamResponseID returns the response id the events in chunk, one or more events of the vendor's stream, carry on the wire, the first when several do and "" when none does. NewToCanonicalStream may make an id up for a stream that has none; this never does.
type StreamResponseID interface {
	StreamResponseID(chunk []byte) string
}
