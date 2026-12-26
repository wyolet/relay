package lifecycle

import (
	"time"

	"github.com/wyolet/relay/pkg/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// Context is the persistent lifecycle state for one request. Created
// once at request entry, threaded through every phase, mutable by
// middleware to enrich routing identity and free-form metadata.
//
// Fields fall into three layers:
//
//   - Identity: set at entry, never changes after.
//   - Routing identity: filled during routing / pre-flight middleware
//     once the (model, host, binding, keys) tuple is resolved.
//   - Metadata: free-form cross-hook channel for facts that don't
//     deserve first-class fields. Middlewares scribble; observers read.
//
// Middlewares may mutate any field; observers must treat fields as
// read-only (see package doc — concurrent map writes on Metadata are a
// race). A field being empty means "not yet known" or "not applicable
// for this runner" (e.g. HostKeyID stays empty in proxy mode where the
// caller brought their own credential).
type Context struct {
	// Identity (immutable after construction).

	RequestID string
	Source    string // runner label: "pipeline" | "proxy" | "ws"

	// Timing carries the per-request checkpoints. Timing.Start is the
	// absolute anchor (set at construction); the runner stamps the
	// upstream + end marks as the request progresses. See timing.go.
	Timing Timing

	// EventTime is a caller-asserted event timestamp (X-WR-Event-Time,
	// honored only under the dev trust flag). Zero = unset. It overrides
	// the usage Event's Timestamp only — never Timing.Start, which every
	// duration derives from and must stay real.
	EventTime time.Time

	// Streamed reports whether the response was streamed back to the
	// caller. Set by the runner once known (request flag in pipeline,
	// upstream Content-Type in proxy).
	Streamed bool

	// RequestedModel is the model identifier the caller asked for, as it
	// arrived on the wire — before resolution to the catalog Model id
	// (ModelID). Set at the inference entry.
	RequestedModel string

	// RequestShape is the wire shape the client sent the request in, whichever shape the upstream is sent. Set at the inference entry.
	RequestShape string

	// Session is the request's session_config, else the session its client's headers name, nil when neither names one. Set at the inference entry, before routing, so a refused request keeps it.
	Session *v1.SessionConfig

	// RunningCalls returns the calls a canonical request with a session reports as running, nil when its history cannot be read. Nil itself for every other request. Set at the inference entry, before routing; until the request is translated it parses the body, so only post-flight may call it.
	RunningCalls func() []usage.RunningCall

	// Attempts is the number of upstream tries the pipeline made (1 when
	// the first key succeeded; >1 on failover). Pipeline-only; stays 0 in
	// proxy mode, which is single-shot by design.
	Attempts int

	// Routing identity (filled during routing / pre-flight).

	RelayKeyHash string
	// PolicyID is the innermost caller policy: the one bound closest to the principal.
	PolicyID string
	ModelID  string
	HostID   string
	// HostKeyID is the value hash of the upstream credential last tried,
	// not the HostKey row id.
	HostKeyID string
	// HostKeyRowID is the HostKey row id of that credential; empty until an upstream call is attempted.
	HostKeyRowID string
	// PoolID and AccountID are the pool and provider account of the credential last tried; empty for a credential linked on its own or held in no account.
	PoolID    string
	AccountID string
	// ViaAccountID is the shared account the credential last tried was reached through; AccountID stays the real account that pays. Empty when none was.
	ViaAccountID string

	// PolicyName / ModelName / HostName carry the entities' slugs
	// (metadata.name) as resolved at request time — denormalized onto the
	// usage event so it stays self-describing after catalog churn. Filled
	// at the same sites as the ids, by copying what routing already
	// resolved; never by an extra lookup.
	PolicyName string
	ModelName  string
	HostName   string

	// ProviderName is the model's owning provider slug as resolved at
	// request time — same denormalization rationale as the slugs above.
	ProviderName string

	// Tenancy + principal attribution, copied at the inference entry from
	// the resolved Principal and the project/team/service-account rows the
	// snapshot already holds. Names are event-time slugs (same
	// denormalization rationale as PolicyName/ModelName/HostName above);
	// nothing here is re-resolved post-flight.
	ProjectID      string
	ProjectName    string
	TeamID         string
	TeamName       string
	PrincipalKind  string // "user" | "serviceaccount"
	PrincipalID    string
	PrincipalName  string
	CredentialKind string // "key" | "token"
	CredentialID   string
	RelayKeyName   string // the key's slug; empty for a token
	// LaneAccountID is the account the request ran in and is charged to, distinct from AccountID, the serving credential's provider account.
	LaneAccountID string

	// PricingID / PricingName identify the rate sheet billing this request,
	// stamped at plan-fill from what routing already resolved. The post-
	// flight usage observer prices the token counts against PricingID; the
	// slug lands on the usage event for audit. Empty = unpriced route.
	PricingID   string
	PricingName string

	// PayloadLog opts this request into full request/response body capture
	// by the payloadlog observer. Set at the inference entry: the governing
	// policy's flag, else the credential's own. When false, the payload
	// observer skips the request and its stream observer does not buffer.
	PayloadLog bool

	// RequestBytes is the length of the whole inbound request body, set at
	// the inference entry whether or not the body itself is retained.
	RequestBytes int

	// RequestBody is the raw inbound request bytes, retained for the
	// payloadlog observer. Set at the inference entry (pipeline: the
	// dispatched body; proxy: a capped tee of the request stream). Nil
	// when payload logging is off or the body wasn't retained. It is a
	// reference to the dispatch buffer, not a copy — never mutated.
	RequestBody []byte

	// RequestBodyTruncated marks RequestBody as an incomplete prefix of a
	// larger streamed body — set on the proxy peek-then-stream path when
	// the remainder wasn't captured (the tee capture hit its cap, or
	// upstream answered before draining the request) — so
	// payload records never pretend the stored bytes were the whole
	// request. False whenever RequestBody holds the complete body.
	RequestBodyTruncated bool

	// Cross-hook channel. Middleware writes; observers read.
	// Concurrent map writes during post-flight are a panic — keep
	// writes to the pre-flight phase only, or wrap with your own lock
	// if you really must.
	Metadata map[string]any

	// collected holds each Hook's filled result keyed by the hook's
	// Name(). Written ONLY by the Registry (attach), serially — hooks
	// never touch it, so it can't race or be left inconsistent. Read by
	// Collectors (store) and by pre-send readers (e.g. usage echo).
	collected map[string]any

	// filled records that the Registry already ran the hooks for this
	// request. Set by Registry.Fill so a pre-send fill (echo) isn't
	// repeated by the post-send Finalize. Registry-only.
	filled bool

	// streamSession is the active stream session for a streamed request,
	// created by the runner (pipeline.makeResult) and driven by feeding the
	// tee'd upstream bytes into it. Stored here so the response-writer's echo
	// path can Finish it early — before the terminal frame is written — to
	// splice relay_usage; the runner's post-flight Finishes it too
	// (idempotent). nil for non-streamed requests. Set/read via
	// SetStreamSession / StreamSession.
	streamSession *StreamSession

	// streamTokens carries the rate-limit token counts the StreamSession
	// extracted incrementally from the upstream SSE stream, so the runner's
	// post-flight commits them without re-parsing a buffered body. Set by
	// StreamSession.Finish (streamed requests only); read by the runner via
	// StreamTokens. streamTokensSet distinguishes "extracted, zero tokens"
	// from "not extracted".
	streamTokens    map[string]int64
	streamTokensSet bool

	// streamSummary is the session summarizer's result, set by Finish before
	// stream observers' Result runs so they reuse it instead of translating
	// every frame a second time.
	streamSummary    v1.Summary
	streamSummarySet bool

	// responseSummary is a buffered response's Summary, decoded once by whichever reaches the body first (the handler translating it, or the runner's post-flight) and reused by the rate-limit commit and the usage hook.
	responseSummary    v1.Summary
	responseSummarySet bool

	// ClientResponseID is the response id the client received, empty for none. Nil when the client received the whole of the upstream's own bytes, whose Summary has the id. The handler sets it, before it closes the body, for a response relay translated, where relay may have made the id up, and for one the client left early.
	ClientResponseID *string

	// ResponseStatus is the upstream HTTP status the runner stamps at
	// post-flight, so an observer that runs when the post-flight Hook fan-out
	// is skipped (a streamed request pre-fills the collected set) can still
	// read the outcome. 0 until stamped.
	ResponseStatus int

	// DeliveryFailure records a failure serving an accepted response. The handler
	// sets it before closing the body. ResponseStatus remains the provider status.
	DeliveryFailure *PostFlightEvent

	// Translator is the per-request vendor adapter, set by the runner
	// when routing decides the upstream. Observers that want a
	// canonical view of the response (usage, finish reason, output
	// items) call v1.ExtractUsage / Translator.ParseResponse on
	// ev.ResponseBody. nil for runners that can't expose one (e.g.
	// anonymous proxy without resolved binding).
	Translator v1.Translator
}

// NewContext returns a Context with required identity fields set, the
// timing anchor stamped, and a fresh Metadata map. The runner fills
// routing identity and the remaining timing marks later, as the request
// progresses.
func NewContext(requestID, source string, startTime time.Time) *Context {
	return &Context{
		RequestID: requestID,
		Source:    source,
		Timing:    Timing{Start: startTime},
		Metadata:  map[string]any{},
		collected: map[string]any{},
	}
}

// attach records a Hook's filled result under name. Unexported on
// purpose: only the Registry (same package) writes the collected set,
// and only serially — that's what guarantees hooks can't race it.
func (c *Context) attach(name string, v any) {
	if c == nil || v == nil {
		return
	}
	if c.collected == nil {
		c.collected = map[string]any{}
	}
	c.collected[name] = v
}

// Collected returns the result a Hook attached under name, or (nil,
// false) if none. Read-only access for Collectors (store side) and
// pre-send readers (e.g. usage echo). Nil-safe.
func (c *Context) Collected(name string) (any, bool) {
	if c == nil {
		return nil, false
	}
	v, ok := c.collected[name]
	return v, ok
}

// SetStreamSession records the active stream session so the response-writer
// (echo path) can Finish it early. Nil-safe.
func (c *Context) SetStreamSession(s *StreamSession) {
	if c != nil {
		c.streamSession = s
	}
}

// StreamSession returns the active stream session, or nil for a
// non-streamed request (or when no stream observers are registered).
// Nil-safe.
func (c *Context) StreamSession() *StreamSession {
	if c == nil {
		return nil
	}
	return c.streamSession
}

// StreamTokens returns the rate-limit token counts the StreamSession
// extracted, and whether extraction ran at all. When ok is false the runner
// falls back to parsing the buffered body (non-streamed path). Nil-safe.
func (c *Context) StreamTokens() (map[string]int64, bool) {
	if c == nil {
		return nil, false
	}
	return c.streamTokens, c.streamTokensSet
}

// setStreamTokens records the incrementally-extracted rate-limit tokens.
// Package-private: only StreamSession.Finish writes it.
func (c *Context) setStreamTokens(t map[string]int64) {
	if c == nil {
		return
	}
	c.streamTokens = t
	c.streamTokensSet = true
}

// StreamSummary returns the usage Summary the StreamSession harvested from
// the upstream stream, and whether the session has finished. Nil-safe.
func (c *Context) StreamSummary() (v1.Summary, bool) {
	if c == nil {
		return v1.Summary{}, false
	}
	return c.streamSummary, c.streamSummarySet
}

// SetClientResponseID records the response id the client received. Nil-safe.
func (c *Context) SetClientResponseID(id string) {
	if c != nil {
		c.ClientResponseID = &id
	}
}

// ResponseSummary returns the buffered response's Summary, and whether one was recorded. Nil-safe.
func (c *Context) ResponseSummary() (v1.Summary, bool) {
	if c == nil {
		return v1.Summary{}, false
	}
	return c.responseSummary, c.responseSummarySet
}

// SetResponseSummary records the buffered response's Summary. It is not locked: set it on the post-flight goroutine, or before that goroutine starts. Nil-safe.
func (c *Context) SetResponseSummary(s v1.Summary) {
	if c == nil {
		return
	}
	c.responseSummary = s
	c.responseSummarySet = true
}

// setStreamSummary records the session's Summary. Package-private: only
// StreamSession.Finish writes it.
func (c *Context) setStreamSummary(s v1.Summary) {
	if c == nil {
		return
	}
	c.streamSummary = s
	c.streamSummarySet = true
}
