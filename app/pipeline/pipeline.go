// Package pipeline orchestrates one inference request over a route the plans already resolved: hold the caller's counters, walk the route's hops in order, pick a credential inside a hop with the key pool's selection and breakers, hold that credential's upstream counters, call the adapter, stream back, and settle in post-flight.
//
// The pipeline is ignorant of the catalog, wire shapes and the policy ladder: which counters apply and which credentials may serve come from the route (app/plan), counting from a limits.Limiter.
//
// Expected store calls per request: one round trip carrying the caller's hold and the first pick's breaker reads when the limiter is a limits.BatchAdmitter (else one each), then one per credential tried for its upstream counters (none for a side with no counters) and one per later pick. A pick whose selector holds the records fresh in a keypool.PickState reads nothing, and a hold or admit the hybrid limiter answers from memory sends nothing, so a request can reach the upstream with no store call. Post-flight: the held reservations' commits and, only when the picked record changes on success, the breaker's success write; with a settle queue they ride one round trip shared with other requests' settles, else one settle per held reservation and the write on its own.
package pipeline

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wyolet/relay/app/keypool"
	"github.com/wyolet/relay/app/limits"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/settle"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/httpheader"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/metrics"
	pkgratelimit "github.com/wyolet/relay/pkg/ratelimit"
	sdkusage "github.com/wyolet/relay/sdk/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// Adapter is the wire-shape seam, implemented by app/adapter.specAdapter.
//
// upstreamModel is the model name the hop is sent (plan.RouteHop.UpstreamModel);
// stream reports whether the caller requested a streamed response. Most
// shapes ignore both (model + stream live in the request body), but shapes
// that encode them in the URL path — Gemini's generateContent vs
// streamGenerateContent — need them to build the upstream URL.
type Adapter interface {
	Call(ctx context.Context, up Upstream, apiKey string, body []byte, hdr http.Header, upstreamModel string, stream, oauth bool) (*http.Response, error)
	ExtractTokens(body []byte) sdkusage.Tokens
	Retryable(resp *http.Response) (retry bool, kind keypool.FailureKind, retryAfter time.Duration)
}

// Upstream is the host's settings an Adapter.Call is addressed with.
type Upstream struct {
	BaseURL string
	// Path is the host's upstream-path override (Host.Spec.PathFor): used when non-nil (explicit "" appends nothing to BaseURL); nil keeps the adapter's shape default.
	Path *string
	// Backend fills the {key} placeholders of the upstream path (Host.Spec.Backend).
	Backend map[string]string
}

// PathPlaceholderError is an upstream path with a placeholder the host's backend does not fill, or a malformed one. No request was sent: the fault is the hop's configuration, not its credential or its reachability.
type PathPlaceholderError struct {
	// Host is the host's name, set by the caller that knows the host.
	Host string
	Path string
	// Key is the placeholder's key; empty when the placeholder is malformed.
	Key string
}

func (e *PathPlaceholderError) Error() string {
	if e.Key == "" {
		return fmt.Sprintf("upstream path %q has a malformed placeholder", e.Path)
	}
	return fmt.Sprintf("upstream path %q: host backend sets no value for {%s}", e.Path, e.Key)
}

// CallTimeouter is the optional capability of an Adapter that caps one call end to end, body read included; 0 means no cap. The runner sets that cap on the call context it derives anyway, so the adapter need not derive a second one.
type CallTimeouter interface {
	CallTimeout(stream bool) time.Duration
}

// OrgReader is the optional capability of an Adapter whose upstream names, on every response, the organization the calling credential belongs to.
type OrgReader interface {
	// OrgID returns the organization h names, "" when it names none.
	OrgID(h http.Header) string
}

// OrgObserver is told the organization each served response named for its credential, to notice an account whose credentials belong to different organizations. Called on the request path: it must return at once.
type OrgObserver interface {
	ObserveOrg(accountID, credentialID, orgID string)
}

// HopBody returns the body to send to hop: body itself unless the hop's host, its model or the shape the hop is called with needs another one, plus the top-level keys a host rename dropped. It must not modify body. Run calls it on the first attempt at each hop, so a failover sends each host its own form. An error means that this hop cannot be sent the request: Run passes the hop over.
type HopBody func(hop *plan.RouteHop, shape adapters.Name, body []byte) ([]byte, []string, error)

// Request is the pre-resolved input. Built by the handler/router.
type Request struct {
	// Body is the upstream wire body. Run sets it to nil once an upstream response is accepted: no retry can follow, and a long stream must not pin it.
	Body    []byte
	Headers http.Header

	// Adapter calls every hop, unless HopAdapters is set.
	Adapter Adapter

	// HopAdapters, when set, gives each hop the adapter of its binding's shape (plan.RouteHop.Binding.Spec.Adapter), which calls the hop, reads its response in post-flight (its TranslatorProvider's translator replacing Lifecycle.Translator once it serves), and names the shape handed to HopBody and Host.Spec.PathFor in place of BodyShape. Nil calls every hop with Adapter.
	HopAdapters interface {
		PipelineAdapter(adapters.Name) Adapter
	}

	Model    *model.Model
	Provider string

	// Hops are the route's pools in failover order, each with the credentials that may serve and the counters each one's request must fit. No slot in any hop → ErrNoKeys. Body is built once, so every hop must accept it in the shape it is called with, after HopBody.
	Hops []plan.RouteHop

	// HopBody, when set, writes each hop's body from Body.
	HopBody HopBody
	// BodyShape is the wire shape every hop is called with when HopAdapters is nil, handed to HopBody. It also picks each hop's upstream path (Host.Spec.PathFor).
	BodyShape adapters.Name

	// ReaderFor returns the translator that reads the response of hop, given the one of the shape hop was called in: a response can depend on the request and on the form hop was sent it in. Nil when Body is in the caller's own shape. Run sets it to nil together with Body.
	ReaderFor func(hop *plan.RouteHop, tr v1.Translator) v1.Translator

	ModelName string

	// UpstreamModel is the model name Body carries. Adapter.Call, for
	// shapes that put the model in the URL path, gets the hop's own
	// plan.RouteHop.UpstreamModel instead when the hop has one.
	UpstreamModel string

	// Stream reports whether the caller requested a streamed response, passed
	// to Adapter.Call for shapes that select a distinct stream URL.
	Stream bool

	// MaxAttempts caps the credentials called upstream (0 → defaultMaxAttempts).
	MaxAttempts int

	// Lifecycle is the per-request shared context, constructed by the
	// handler before Run. Post-flight observers see it via the registered
	// lifecycle observers (Finalize). Optional — when nil, post-flight skips
	// dispatch (legacy callers / tests).
	Lifecycle *lifecycle.Context
}

// Result is what the handler streams back. Caller MUST Close Body —
// that triggers post-flight.
type Result struct {
	Status  int
	Headers http.Header
	Body    io.ReadCloser
	KeyHash string
	// Hop is the hop that served.
	Hop *plan.RouteHop
	// BodyDropped are the keys Request.HopBody dropped from the body the serving hop was sent.
	BodyDropped []string
}

// Pipeline orchestrates requests. Construct once at boot.
type Pipeline struct {
	// Limiter holds and settles the route's counters. Nil refuses every request (ErrLimiterMissing): limits fail closed.
	Limiter limits.Limiter
	// Selector picks a credential inside a hop and reads its breaker; nil takes the first candidate.
	Selector *keypool.Selector
	// PostSelector writes breaker transitions after an attempt, on a store admission never waits on; nil uses Selector.
	PostSelector *keypool.Selector

	Lifecycle *lifecycle.Registry
	Logger    *slog.Logger

	// KeyAgent decides what to do when an upstream key fails (fail over /
	// retry-with-refreshed-secret / stop). Nil = legacy behavior. The loop
	// only consults it for retryable failures.
	KeyAgent KeyAgent

	// HostHealth records observed upstream reachability for the admin UI.
	// Written only from the detached post-flight goroutines, never on the
	// latency path. Nil disables health recording.
	HostHealth HostHealth

	// Orgs is told the organization a served response names, when the adapter reads one; nil skips the read.
	Orgs OrgObserver

	// Settles shares a served request's post-flight writes (its commits and the key's success write) with other requests' in one round trip on the post-flight store; nil sends each request's on round trips of its own.
	Settles *settle.Queue
}

// HostHealth records observed host reachability. Implemented by
// app/hosthealth.Recorder; wired in the composition root.
type HostHealth interface {
	// Reachable marks the host as having answered (any HTTP response).
	Reachable(ctx context.Context, hostID string)
	// Unreachable marks the host as having failed to connect, with an error excerpt.
	Unreachable(ctx context.Context, hostID, errMsg string)
}

const defaultMaxAttempts = 3

// maxConnAttempts bounds how many times the pipeline re-dials the SAME host
// after a connection-establishment failure (dial refused / DNS / TLS). A dial
// failure is host-level, not key-level, so failing over to other keys is
// pointless (they share the baseURL). We absorb a transient blip with a short
// backoff, then report the host unreachable.
const maxConnAttempts = 3

var (
	ErrNoKeys           = errors.New("pipeline: no candidate keys")
	ErrAllKeysExhausted = errors.New("pipeline: all keys exhausted")
	ErrAdapterMissing   = errors.New("pipeline: adapter is nil")
	ErrLimiterMissing   = errors.New("pipeline: limiter is nil")
)

// UpstreamLimitedError means no credential of the route had room: every one tried was refused by an upstream counter (a host, account or credential limit) or sat in its account's cooldown. RetryAfter is the earliest any of them frees up.
type UpstreamLimitedError struct {
	RetryAfter time.Duration
	// Refused is the last upstream counter that refused, nil when only cooldowns stood in the way.
	Refused *limits.Refused
}

func (e *UpstreamLimitedError) Error() string {
	return "pipeline: every credential for this model is over an upstream limit"
}

// CallerLimitedError is a refusal on one of the caller's own counters: the request ends there, naming the rung and policy that refused.
type CallerLimitedError struct{ Refused *limits.Refused }

func (e *CallerLimitedError) Error() string { return e.Refused.Error() }

func (e *CallerLimitedError) Unwrap() error { return e.Refused }

// maxUpstreamErrorBody bounds the retained upstream error body. Generous enough that no provider's error JSON is truncated (they run to a few KiB at most with a validation trace), bounded because this buffer outlives the response and a hostile upstream must not be able to pin arbitrary memory per failed request.
const maxUpstreamErrorBody = 64 << 10

// maxTeePresize caps the response buffer sized up front from Content-Length. The header is the upstream's claim, not bytes received, so a larger one grows the buffer as the body arrives instead.
const maxTeePresize = 64 << 10

// newTeeBuffer returns the buffer a buffered response is copied into, sized up front when contentLength is known and at most maxTeePresize.
func newTeeBuffer(contentLength int64) *bytes.Buffer {
	b := &bytes.Buffer{}
	if contentLength > 0 && contentLength <= maxTeePresize {
		b.Grow(int(contentLength))
	}
	return b
}

// errorExcerpt bounds how much of the retained body reaches a log line or an error string.
const errorExcerpt = 512

// UpstreamFailureError wraps ErrAllKeysExhausted with the last upstream response — status, headers and body — so handlers can relay what actually went wrong instead of a generic "all upstream keys failed". Only the LAST attempt is kept: the earlier candidates failed the same way, and the caller acts on one verdict.
type UpstreamFailureError struct {
	Status int
	Header http.Header
	Body   []byte
	// BodyTruncated is set when the upstream sent more than Body retains.
	BodyTruncated bool
	Hop           *plan.RouteHop // the hop whose upstream answered
	Cause         error
}

// Error quotes the upstream's body, which can quote the request: it is for logs, never for a stored record.
func (e *UpstreamFailureError) Error() string {
	body := bodyExcerpt(e.Body, errorExcerpt)
	if body == "" {
		body = "(empty body)"
	}
	return e.statusText() + ": " + body
}

func (e *UpstreamFailureError) statusText() string {
	return fmt.Sprintf("upstream returned %d", e.Status)
}

func (e *UpstreamFailureError) Unwrap() error { return e.Cause }

// UnwritableBodyRecord is what a stored record says of a request that could not be written for its upstream. The cause can quote values of the request, so it is for the caller and the log only.
const UnwritableBodyRecord = "the request could not be written in the upstream's wire shape"

// UnwritableBodyError ends a Run that called no upstream because HopBody failed for the hops it could have called.
type UnwritableBodyError struct{ Cause error }

func (e *UnwritableBodyError) Error() string { return e.Cause.Error() }

func (e *UnwritableBodyError) Unwrap() error { return e.Cause }

// bodyExcerpt trims b to a short summary for logs and error strings, leaving the retained body itself untouched so it can still be forwarded verbatim.
func bodyExcerpt(b []byte, max int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > max {
		s = s[:max]
	}
	return s
}

// readBodyCapped reads up to max bytes from resp.Body, drains the rest, and returns them and whether there was more. Honors Content-Encoding: gzip (some providers compress error bodies) so the retained bytes are the decoded payload — which is also why the encoding header must not be forwarded alongside them.
func readBodyCapped(resp *http.Response, max int64) (body []byte, truncated bool) {
	if resp == nil || resp.Body == nil {
		return nil, false
	}
	defer resp.Body.Close()
	var src io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		// Sniff the magic without consuming it, so a body mislabelled as gzip is kept as sent.
		br := bufio.NewReader(resp.Body)
		src = br
		if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
			if gr, err := gzip.NewReader(br); err == nil {
				defer gr.Close()
				src = gr
			}
		}
	}
	body, _ = io.ReadAll(io.LimitReader(src, max))
	if len(body) == 0 {
		return nil, false
	}
	rest, _ := io.Copy(io.Discard, src)
	return body, rest > 0
}

func shouldRetry(a Adapter, resp *http.Response) bool {
	if resp == nil {
		return false
	}
	retry, _, _ := a.Retryable(resp)
	return retry
}

func classify(a Adapter, resp *http.Response, callErr error) (bool, keypool.FailureKind, time.Duration) {
	if callErr != nil {
		if errors.Is(callErr, context.Canceled) || errors.Is(callErr, context.DeadlineExceeded) {
			return false, keypool.FailureNetwork, 0 // caller went away — not the key's fault
		}
		if isConnError(callErr) {
			return true, keypool.FailureUpstreamUnreachable, 0
		}
		return true, keypool.FailureNetwork, 0
	}
	return a.Retryable(resp)
}

// isConnError reports whether err is a connection-establishment failure — the
// upstream was never reached (connection refused, no route, DNS failure, TLS
// handshake). Such errors are host/baseURL problems, not key problems. A
// post-connect read timeout is NOT a conn error (it falls back to
// FailureNetwork) since the host was reachable.
func isConnError(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		// Op=="dial" covers refused/no-route/TLS-handshake — the connect phase.
		return opErr.Op == "dial"
	}
	return false
}

// connBackoff returns the wait before re-dialing the host. attempt is the
// 1-based count of consecutive dial failures: 100ms, 200ms, capped at 2s.
func connBackoff(attempt int) time.Duration {
	d := 100 * time.Millisecond << (attempt - 1)
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	return d
}

// sleepCtx waits d or until ctx is cancelled, returning ctx.Err() on cancel.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// UpstreamUnreachableError signals every attempt to reach the host failed at
// the connection-establishment phase — a likely baseURL misconfiguration or a
// down upstream, NOT a bad key. Distinct from UpstreamFailureError (which
// carries an actual upstream HTTP status the keys were rejected with).
type UpstreamUnreachableError struct {
	Host     string
	Attempts int
	Cause    error
	// NoneConnected is set when no candidate of the request accepted a connection: a later hop that answered leaves this, the last dial failure, as the error.
	NoneConnected bool
}

func (e *UpstreamUnreachableError) Error() string {
	return fmt.Sprintf("upstream host %q unreachable after %d attempt(s): %v", e.Host, e.Attempts, e.Cause)
}

func (e *UpstreamUnreachableError) Unwrap() error { return e.Cause }

func (p *Pipeline) makeResult(req *Request, st *runState, resp *http.Response, call *upstreamCall) *Result {
	status := resp.StatusCode
	requestBytes := len(req.Body)
	req.Body, st.body = nil, nil
	if req.Lifecycle != nil {
		req.Lifecycle.Streamed = req.Stream
		// Stamp the outcome so the metrics stream observer (whose Fill fan-out
		// a stream session skips) can read it at end-of-stream.
		req.Lifecycle.ResponseStatus = status
		// Hops called with their own adapters may read their wire differently: the stream session and the usage hook decode with the one that served.
		if tp, ok := st.adapter.(TranslatorProvider); ok && req.HopAdapters != nil {
			req.Lifecycle.Translator = tp.Translator()
		}
		if req.ReaderFor != nil {
			req.Lifecycle.Translator = req.ReaderFor(st.cur.hop, req.Lifecycle.Translator)
		}
	}
	req.ReaderFor = nil

	// The first-byte reader stamps the upstream TTFT + response-end marks as
	// the caller drains the tee. What the tee feeds differs by mode:
	//
	//   - streamed: tee into a StreamSession, which frames the SSE bytes and
	//     extracts usage/payload/tokens INCREMENTALLY, retaining only the
	//     current partial frame — never the whole stream. This is the memory
	//     fix: a 1000-frame stream no longer sits buffered until post-flight.
	//   - buffered (non-streamed, or streamed with no observers registered):
	//     tee into a full bytes.Buffer that post-flight re-parses. The buffer
	//     escapes into the post-flight goroutine, so it stays unpooled.
	var (
		collected *bytes.Buffer
		teeDst    io.Writer
		sess      *lifecycle.StreamSession
	)
	if req.Stream && p.Lifecycle != nil {
		sess = p.Lifecycle.NewStreamSession(req.Lifecycle) // nil when no factories
	}
	if sess != nil {
		req.Lifecycle.SetStreamSession(sess)
		teeDst = sess
	} else {
		collected = newTeeBuffer(resp.ContentLength)
		teeDst = collected
	}
	read := &readState{r: io.TeeReader(resp.Body, teeDst)}

	// Finish attaches usage/payload and stashes rate-limit tokens on the
	// Context. Idempotent: the echo response-writer finishes it early (to
	// splice usage into the terminal frame); this is a no-op then.
	finish := func() (body []byte, sessFrames int) {
		if sess != nil {
			sess.Finish()
			return nil, sess.Frames()
		}
		return collected.Bytes(), 0
	}

	body := req.Lifecycle.ResponseBody(read, func() error {
		if read.done {
			data, frames := finish()
			p.Lifecycle.PostFlight(func() { p.runPostFlight(req, st, data, frames, requestBytes, status, read.eof) })
			err := resp.Body.Close()
			call.release()
			return err
		}
		// The caller stopped early. Drain the usage tail off the client path.
		p.Lifecycle.PostFlight(func() {
			complete := drainTail(read, call)
			data, frames := finish()
			_ = resp.Body.Close()
			call.release()
			p.runPostFlight(req, st, data, frames, requestBytes, status, complete)
		})
		return nil
	})

	return &Result{
		Status:      status,
		Headers:     resp.Header,
		Body:        body,
		KeyHash:     st.cur.slot.Credential.KeyHash,
		Hop:         st.cur.hop,
		BodyDropped: st.bodyDropped,
	}
}

func (p *Pipeline) runPostFlight(
	req *Request,
	st *runState,
	body []byte,
	sessFrames int,
	requestBytes int,
	status int,
	complete bool,
) {
	// post_flight_seconds spans this whole goroutine — extraction, observer
	// fan-out, and the commit RTTs below — not just the Finalize fan-out.
	pfStart := time.Now()
	defer func() { metrics.RecordPostFlightTotal(time.Since(pfStart)) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tokens := lifecycle.ChargedTokens(req.Lifecycle, st.adapter, body)
	// A response cut short before its end may never have reported usage;
	// the upstream still did the work, so the budgets are charged a floor
	// rather than nothing. Usage records keep only what was reported.
	limitTokens := tokens
	if !complete {
		frames := sessFrames
		if body != nil {
			frames = countSSEFrames(body)
		}
		limitTokens = withUnreportedFloor(tokens, requestBytes, frames)
	}

	// Finalize before the commits: usage/payload hooks need the response body.
	// lc carries persistent identity; the event carries this-request's outcome.
	if p.Lifecycle != nil && req.Lifecycle != nil {
		p.Lifecycle.Finalize(ctx, req.Lifecycle, &lifecycle.PostFlightEvent{Status: status, ResponseBody: body})
	}

	// Body consumed. Drop the reference so the buffered response is GC-eligible
	// during the slower Valkey commit RTTs below — before this reorder it
	// survived all of them. Commits run after Finalize: post-flight is off the
	// client path, so ordering them last is safe.
	body = nil

	u := limits.Usage{Tokens: lifecycle.LimitTokens(st.adapter, limitTokens), CostNanos: st.cost(req.Lifecycle, limitTokens)}
	if !p.settleQueued(ctx, st, u) {
		st.settle(u)
		if st.cur.cand.SuccessNeedsWrite() {
			if sel := p.postSelector(); sel != nil {
				sel.RecordSuccess(ctx, st.cur.slot.Credential.KeyHash)
			}
		}
	}

	// The host answered — record reachability (off the latency path).
	if p.HostHealth != nil {
		p.HostHealth.Reachable(ctx, st.cur.hop.Host.Meta.ID)
	}
}

// TranslatorProvider is the optional capability of an Adapter that reads its wire shape through a canonical translator; nil when the shape has none.
type TranslatorProvider interface {
	Translator() v1.Translator
}

type ResponseSummarizer = lifecycle.ResponseSummarizer

// fireFailure emits a post-flight observer event for a request that
// served no response. An upstream's error answer goes to the observers as
// the response body and never into the message. Runs in its own goroutine (the caller
// is about to write an error response — telemetry must not block it).
// No rate-limit commit / RecordSuccess: there was no success.
func (p *Pipeline) fireFailure(req *Request, h *host.Host, runErr error) {
	// Record host reachability regardless of lifecycle wiring: a dial failure
	// means unreachable; an upstream-status failure means the host answered
	// (the keys/quota are the problem, not connectivity).
	if p.HostHealth != nil && h != nil {
		var unreachable *UpstreamUnreachableError
		var upstream *UpstreamFailureError
		switch {
		case errors.As(runErr, &unreachable):
			p.HostHealth.Unreachable(context.Background(), h.Meta.ID, runErr.Error())
		case errors.As(runErr, &upstream):
			p.HostHealth.Reachable(context.Background(), h.Meta.ID)
		}
	}

	if p.Lifecycle == nil || req.Lifecycle == nil {
		return
	}
	kind, status := classifyFailure(runErr)
	ev := &lifecycle.PostFlightEvent{Status: status, ErrorKind: kind, ErrorMessage: httpheader.UnquotedError(runErr)}
	if upstream, ok := errors.AsType[*UpstreamFailureError](runErr); ok {
		ev.ErrorMessage, ev.ResponseBody, ev.ResponseBodyTruncated = upstream.statusText(), upstream.Body, upstream.BodyTruncated
		// An error answer has no usage or finish reason; without a summary the usage hook would decode one from it.
		req.Lifecycle.SetResponseSummary(v1.Summary{})
	}
	if _, ok := errors.AsType[*UnwritableBodyError](runErr); ok {
		ev.ErrorMessage = UnwritableBodyRecord
	}
	if a, ok := AnswerOf(runErr); ok && a.Kind != "" {
		// A refusal's row records what the caller was answered, not the internal error (which names counter keys).
		ev.Status, ev.Refusal, ev.ErrorMessage = a.Status, string(a.Kind), a.Message
	}
	req.Lifecycle.MarkEnd()
	p.Lifecycle.Finalize(context.Background(), req.Lifecycle, ev)
}

// RefusalOf is the refusal class of a Run error relay decided before any upstream call; "" for every other error.
func RefusalOf(err error) plan.RefusalKind {
	a, _ := AnswerOf(err)
	return a.Kind
}

// AnswerOf is relay's answer to a Run error it decided before any upstream call, or to a dial failure; ok is false for every other error. Kind is set only for a refusal: a dial failure is one only when no candidate connected.
func AnswerOf(err error) (a plan.Answer, ok bool) {
	var refused *limits.Refused
	var limited *UpstreamLimitedError
	var unreachable *UpstreamUnreachableError
	var unfilled *PathPlaceholderError
	switch {
	case errors.As(err, &limited):
		// The caller's own limits had room; the upstream rules are the host's configuration and stay out of the message.
		secs := plan.RetryAfterSeconds(limited.RetryAfter)
		return plan.Answer{
			Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: plan.CodeRateLimitExceeded, Kind: plan.KindOf(plan.CodeUpstreamLimited),
			Message:    fmt.Sprintf("every credential for this model is over its upstream rate limit; try again in %ds", secs),
			RetryAfter: secs,
		}, true
	case errors.As(err, &refused):
		return plan.LimitAnswer(refused), true
	case errors.Is(err, keypool.ErrNoHealthyKeys):
		return plan.Answer{
			Status: http.StatusServiceUnavailable, Type: "server_error", Code: plan.CodeNoHealthyKeys, Kind: plan.KindOf(plan.CodeNoHealthyKeys),
			Message: "every host key for this model is out of rotation after failing; retry later",
		}, true
	case errors.As(err, &unreachable):
		a := plan.Answer{
			Status: http.StatusBadGateway, Type: "server_error", Code: plan.CodeUpstreamUnreachable,
			Message: fmt.Sprintf("upstream host %q unreachable after %d attempt(s)", unreachable.Host, unreachable.Attempts),
		}
		if unreachable.NoneConnected {
			a.Kind = plan.KindOf(plan.CodeUpstreamUnreachable)
		}
		return a, true
	case errors.As(err, &unfilled):
		// Like the dial target, the path template stays in the error; the caller is told the host by name and the key it lacks.
		msg := fmt.Sprintf("upstream host %q is misconfigured: its upstream path has a malformed placeholder", unfilled.Host)
		if unfilled.Key != "" {
			msg = fmt.Sprintf("upstream host %q is misconfigured: its backend sets no value for the path placeholder {%s}", unfilled.Host, unfilled.Key)
		}
		return plan.Answer{
			Status: http.StatusBadGateway, Type: "server_error", Code: plan.CodeHostMisconfigured, Kind: plan.KindOf(plan.CodeHostMisconfigured),
			Message: msg,
		}, true
	case errors.Is(err, ErrNoKeys):
		// No credential speaks the request's shape: as unreachable as a route with none.
		return plan.Answer{
			Status: http.StatusServiceUnavailable, Type: "server_error", Code: "no_keys", Kind: plan.KindOf(plan.CodeNoCredentials),
			Message: "no host keys",
		}, true
	}
	return plan.Answer{}, false
}

// classifyFailure maps a Run error to a machine-readable category and the
// upstream status to record (0 when upstream was never reached). Kinds are
// telemetry categories for slicing — they don't mirror HTTP status codes.
func classifyFailure(err error) (kind string, status int) {
	var upstream *UpstreamFailureError
	var unreachable *UpstreamUnreachableError
	var unfilled *PathPlaceholderError
	var refused *limits.Refused
	var limited *UpstreamLimitedError
	var unwritable *UnwritableBodyError
	switch {
	case errors.As(err, &unwritable):
		return "marshal_request", 0
	case errors.As(err, &unreachable):
		return plan.CodeUpstreamUnreachable, 0
	case errors.As(err, &unfilled):
		return plan.CodeHostMisconfigured, 0
	case errors.As(err, &upstream):
		return "upstream_error", upstream.Status
	case errors.As(err, &refused) && plan.LimitCode(refused) == plan.CodeBudgetExceeded:
		return plan.CodeBudgetExceeded, 0
	case errors.As(err, &refused), errors.As(err, &limited):
		// Refused before any upstream call → status 0
		// (the kind carries the 429 meaning; Status is the upstream status).
		return "rate_limited", 0
	case errors.Is(err, pkgratelimit.ErrUnavailable):
		return "kv_unavailable", 0
	case errors.Is(err, ErrNoKeys):
		return "no_keys", 0
	case errors.Is(err, keypool.ErrNoHealthyKeys):
		return plan.CodeNoHealthyKeys, 0
	case errors.Is(err, ErrAllKeysExhausted):
		return "keys_exhausted", 0
	case errors.Is(err, ErrAdapterMissing):
		return "adapter_missing", 0
	case errors.Is(err, ErrLimiterMissing):
		return "limiter_missing", 0
	case errors.Is(err, context.Canceled):
		return "client_canceled", 0
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", 0
	default:
		return "error", 0
	}
}

// RetryAfterHeader parses a Retry-After header. Exported for adapters.
func RetryAfterHeader(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		d := time.Until(t)
		if d > 0 {
			return d
		}
	}
	return 0
}

func (r *Request) String() string {
	return fmt.Sprintf("pipeline.Request{model=%q hops=%d}", r.ModelName, len(r.Hops))
}
