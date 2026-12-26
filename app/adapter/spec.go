// Package adapter provides the generic adapter framework: a Spec type that
// bundles wire-shape metadata (inbound URL paths, upstream URL path, auth
// strategy, canonical translator, token extractor), a generic pipeline.Adapter
// implementation parameterised by path and auth strategy, a Registry of Specs,
// and a generic route mounter that iterates registered specs.
//
// This package is the composition root's extension point: to add a new wire
// shape, add one Spec to internal/adapterspecs. No branching in
// dispatch; no per-shape packages inside app/.
//
// Deliberately out of scope:
//   - Provider-catalog data (lives in wyolet/relay-catalog)
//   - The canonical v1.Translator interface (lives in pkg/relay/v1)
//   - The OLD app/adapters.Translator interface (deleted in PR 5)
package adapter

import (
	"net/http"
	"time"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/sdk/polyfill"
	pkgusage "github.com/wyolet/relay/sdk/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// AuthStrategy configures how an adapter authenticates to the upstream.
type AuthStrategy struct {
	// Header is the HTTP header to set (e.g. "Authorization", "x-api-key").
	Header string

	// Scheme is prepended to the key with a space if non-empty
	// (e.g. "Bearer" → "Bearer sk-..."). Empty means no prefix.
	Scheme string

	// ExtraHeaders are static header key/value pairs added unconditionally
	// (e.g. {"anthropic-version": "2023-06-01"}). Only applied when the
	// header is not already present in the forwarded request headers.
	ExtraHeaders map[string]string
}

// StreamUsageOptIn is how byte-pass asks a stream for its usage on the
// caller's behalf and hides the answer from a caller that did not ask.
type StreamUsageOptIn struct {
	// Request returns the top-level member to set for the opt-in, reading the
	// request's members through member (nil when absent); ok is false when the
	// caller already asked or the request is not streamed.
	Request func(member func(key string) []byte) (key string, value []byte, ok bool)

	// IsUsageFrame reports whether an SSE frame (separator stripped) is the
	// extra usage-only frame the opt-in adds.
	IsUsageFrame func(frame []byte) bool
}

// Spec describes one inbound wire shape and its upstream call semantics.
// One Spec registration = one inbound URL surface + one upstream path.
//
// The three OpenAI shapes (CC, Responses, Embeddings) are three Specs.
// The Anthropic shape is one Spec. A future Gemini shape would be one Spec.
type Spec struct {
	// Name is the wire-protocol identifier, matching adapters.Name values.
	// Used as the key in the Registry and as the DispatchInput.Inbound value.
	Name adapters.Name

	// Family names the registered shape whose body this one sends, for a shape that differs from it only in its envelope (Envelope, the path, the auth). A caller speaking Family byte-passes to this spec, and a route fails over between the specs of one family. Empty when the shape is its own family.
	Family adapters.Name

	// Envelope is the request edits this shape makes to its family's body before it goes upstream; nil when it sends the body as is.
	Envelope *RequestEnvelope

	// InboundPaths is the set of inbound HTTP paths this spec owns.
	// Each entry is registered as a POST route via the generic mounter.
	// Example: ["/v1/chat/completions", "/openai/v1/chat/completions"].
	InboundPaths []InboundPath

	// DefaultPath is the shape-canonical upstream path, used when the host
	// doesn't set its own (Host.Spec.Path, which wins verbatim — including
	// an explicit ""). Example: "/v1/chat/completions", "/v1/responses".
	// Ignored when UpstreamPathFn is set.
	DefaultPath string

	// UpstreamPathFn resolves the upstream path per request from the upstream
	// model name and the sync/stream choice. Set only for shapes that encode
	// the model and/or stream selection in the URL rather than the body —
	// Gemini's "/v1beta/models/{model}:generateContent" vs
	// ":streamGenerateContent". When nil, DefaultPath is used verbatim.
	// upstreamModel arrives escaped as a single path segment.
	UpstreamPathFn func(upstreamModel string, stream bool) string

	// CountPath is the upstream path that counts a request's input tokens without generating, e.g. "/v1/messages/count_tokens". Set only for vendors that expose one: it is what makes this spec's pipeline.Adapter a TokenCounter, and an empty value means relay must estimate instead.
	//
	// Unlike DefaultPath it is not overridable per host — Host.Spec.Path rewrites the generation path only — so on a host that relocates the whole API the count request still goes to the shape's own location, and the mismatch surfaces as an upstream error rather than as a wrong number.
	CountPath string

	// Org is how this shape's upstream names the organization a credential belongs to. Nil when the upstream names none.
	Org *OrgProbe

	// Auth configures how the upstream is authenticated with an API-key
	// credential (the default).
	Auth AuthStrategy

	// OAuthAuth is the alternate auth used when the resolved credential is an
	// OAuth token (HostKey value-kind "oauth") rather than an API key — e.g.
	// Anthropic subscription tokens go out as `Authorization: Bearer …` + the
	// oauth beta header instead of `x-api-key`. A zero value (empty Header)
	// means the spec has no OAuth variant and Auth is used for every credential.
	// Selecting it keeps the binding on the same wire shape (so same-shape
	// byte-pass still applies); only the upstream auth headers differ.
	OAuthAuth AuthStrategy

	// Translator is the canonical v1.Translator for this shape. Used by
	// the standard dispatch chain (inbound→canonical→upstream and back).
	// Nil means this shape has no canonical translator (e.g. byte-pass-only).
	Translator v1.Translator

	// BytePass signals that this shape is always byte-equivalent with its
	// upstream (no cross-shape translation is ever needed). Embeddings is
	// the canonical example: it's a direct passthrough to any OpenAI-compat
	// host and there is no canonical embeddings type.
	//
	// When true, Translator is unused even if set.
	BytePass bool

	// ExtractTokens extracts usage tokens from the upstream response body.
	// If nil, the adapter returns nil tokens (no usage tracking).
	ExtractTokens func(body []byte) pkgusage.Tokens

	// CacheWritesInInput marks an upstream that counts the tokens written to its prompt cache inside its input count: token rate limits on input then count them too.
	CacheWritesInInput bool

	// StreamUsage is set for shapes whose streams report token usage only
	// when the request asks for it. Nil when the stream always carries usage.
	StreamUsage *StreamUsageOptIn

	// UseHTTP1 disables HTTP/2 negotiation on the upstream transport.
	// Necessary for endpoints that trigger Go's HTTP/2 client bugs (e.g.
	// OpenAI /v1/responses sends GOAWAY mid-request over HTTP/2).
	UseHTTP1 bool

	// ParamPaths maps canonical sampling-param names ("temperature",
	// "top_p", "top_k") to their dot-separated location in this shape's
	// request JSON (e.g. "temperature" top-level for the OpenAI/Anthropic
	// shapes, "generationConfig.temperature" for Gemini). Used by the
	// byte-pass dispatch to strip params a routed model declares
	// unsupported without invoking the translator; params absent from the
	// map cannot be stripped on the byte-pass path. Wire-shape knowledge,
	// so it lives here on the Spec literal (composition root), not in
	// dispatch code.
	ParamPaths map[string]string

	// IsNativePath reports whether a route hop's binding and host imply that the
	// upstream host natively speaks this inbound shape — making byte-pass to
	// this spec's UpstreamPath the correct strategy, regardless of whether
	// the host's HostBinding.Adapter matches the inbound shape Name.
	//
	// The canonical use case: OpenAIResponses inbound. The spec's Name is
	// "openai_responses" but the host's HostBinding.Adapter is "openai".
	// OpenAI-proper hosts speak the Responses API natively, so when this
	// predicate returns true (host Name == "openai") the dispatch byte-passes
	// to /v1/responses via this spec's adapter. Non-openai hosts return false
	// and dispatch falls through to the canonical cross-shape chain.
	//
	// For shapes where the inbound Name equals the binding Adapter (CC, Anthropic,
	// Embeddings), this field is nil — the standard Name-equality check handles it.
	IsNativePath func(b *binding.Binding, h *host.Host) bool

	// Shape is the name the polyfill lists have for the body this spec sends upstream; empty when no list covers it.
	Shape polyfill.Shape

	// WireRules returns how target t reads this shape, applied when a request is serialized from canonical for it (v1.WireRulesSerializer); its Translator must implement v1.WireRulesSerializer. Nil applies none to any target.
	WireRules func(t polyfill.Target) v1.WireRules

	// AsyncTools is set for a shape whose vendor has async tool calls of its own, which have no translation: a request that uses them goes only to hosts that get its body untouched and whose model takes them (polyfill.AsyncToolsAccepted for Shape). Nil means a request is never searched for them.
	AsyncTools *AsyncTools

	// Overloaded is how this shape's callers expect to be told the server is overloaded, sent when relay refuses a request for its own lack of capacity (the in-flight cap, an unreachable state store). Nil means 503 in relay's error envelope.
	Overloaded *ErrorResponse

	// client is the shared *http.Client for this spec's pipeline.Adapter.
	// Populated by Build.
	client *http.Client

	// syncTimeout caps a non-streamed call end to end; idleTimeout is the silence budget on a streamed body (0 = none). Both are snapshotted by Build so the hot path reads an immutable field, matching how the transport reads its pooling knob.
	syncTimeout time.Duration
	idleTimeout time.Duration

	// orgHeader and orgNameHeader are Org's header names in canonical form, so a response's header map is indexed without canonicalizing per call; empty without Org.
	orgHeader     string
	orgNameHeader string
}

// AsyncTools is a shape's own form of async tool calls.
type AsyncTools struct {
	// Used reports whether a request body in this shape uses the form.
	Used func(body []byte) bool
	// Refusal is how this shape's callers expect to be told, in msg, that the model does not take the form. code is relay's name for the refusal, for a shape whose errors carry one.
	Refusal func(code, msg string) ErrorResponse
}

// InboundPath describes one inbound HTTP route for a spec.
type InboundPath struct {
	// Path is the URL path, e.g. "/v1/chat/completions".
	Path string

	// OperationID is the huma operation ID, e.g. "chat_completions".
	OperationID string

	// Summary is the huma operation summary.
	Summary string
}

// RequestEnvelope is how a shape's upstream request differs from its family's: applied per hop, on byte-pass and after SerializeRequest alike.
type RequestEnvelope struct {
	// DropMembers are top-level body members removed, e.g. a model the shape names in its URL instead. Only members whose information the shape carries elsewhere belong here, so nothing the caller asked for is lost; that is why a drop is not reported as a dropped param.
	DropMembers []string
	// DefaultMembers are top-level body members set only when the body lacks the key or holds it as null.
	DefaultMembers []BodyMember
	// JoinHeaders are header names whose repeated lines are sent as one comma-joined line.
	JoinHeaders []string
}

// BodyMember is one top-level body member: Key set to the raw JSON Value.
type BodyMember struct {
	Key   string
	Value []byte
}

// FamilyName returns the shape whose body this spec sends: Family, else Name. "" for a nil spec.
func (s *Spec) FamilyName() adapters.Name {
	if s == nil {
		return ""
	}
	if s.Family != "" {
		return s.Family
	}
	return s.Name
}

// RequestKeys returns the top-level request members the shape's translator names, zero for a shape without one.
func (s *Spec) RequestKeys() v1.RequestKeys {
	if p, ok := s.Translator.(v1.RequestKeysProvider); ok {
		return p.RequestKeys()
	}
	return v1.RequestKeys{}
}

// ComparableMessage returns one spelling for every way the shape has to send message, which is decoded from JSON and may be changed in place; for a shape with one way only, message itself.
func (s *Spec) ComparableMessage(message any) any {
	if c, ok := s.Translator.(v1.MessageComparer); ok {
		return c.ComparableMessage(message)
	}
	return message
}

// HoldsUntranslated reports whether message, one of the model's in a request body, holds a block the shape's translator gives no canonical item for.
func (s *Spec) HoldsUntranslated(message []byte) bool {
	r, ok := s.Translator.(v1.UntranslatedReporter)
	return ok && r.HoldsUntranslated(message)
}

// ErrorResponse is a complete error answer, written as is.
type ErrorResponse struct {
	Status int
	Body   []byte
}

// Build finalises the Spec by constructing its shared HTTP client and snapshotting the per-call deadlines. The client pools upstream connections via a tuned transport (per-host idle ceiling from SetUpstreamMaxIdleConnsPerHost).
//
// It carries no Client.Timeout: that is a whole-request cap, which would kill any generation streamed for longer than it — the header wait is bounded by the transport instead, and streamed bodies by the idle deadline.
//
// Must be called once after all fields are set, before the spec is added to a Registry. Returns s for chaining.
func (s *Spec) Build() *Spec {
	s.syncTimeout = defaultTimeout
	s.idleTimeout = streamIdleTimeout
	s.client = &http.Client{Transport: NewUpstreamTransport(s.UseHTTP1)}
	if s.Org != nil {
		s.orgHeader = http.CanonicalHeaderKey(s.Org.OrgHeader)
		s.orgNameHeader = http.CanonicalHeaderKey(s.Org.NameHeader)
	}
	return s
}
