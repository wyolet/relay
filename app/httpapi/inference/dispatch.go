// Dispatch is the shape-agnostic per-request flow.
// It owns: classification branching (proxy vs normal), routing resolution,
// translator chaining (inbound ↔ canonical ↔ upstream), pipeline invocation,
// and response wrapping.
//
// Per-shape routes (registered via app/adapter.MountRoutes) own only:
//  1. Minimal parse to extract the model name + stream flag.
//  2. The Dispatch call with the inbound shape Name.
//
// This keeps shape-specific files out of app/httpapi/inference/.

package inference

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/app/pipeline"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/clientprofile"
	"github.com/wyolet/relay/pkg/httpheader"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/metrics"
	"github.com/wyolet/relay/pkg/reqid"
	"github.com/wyolet/relay/pkg/sse"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// forwardHeaders returns a copy of the inbound headers safe to send to the
// upstream provider: relay-internal control headers and the relay credential
// (Authorization / X-Api-Key / X-WR-* / Cookie, per httpheader.StripDenylist)
// are removed so they never leak to the provider — the adapter injects the
// real upstream credential afterward. Cloned so the original request headers
// stay intact for logging / post-flight. Mirrors the proxy path's strip.
func forwardHeaders(h http.Header) http.Header {
	out := httpheader.Strip(h.Clone())
	// The relay negotiates its own upstream content-coding; the caller does
	// not get to dictate it. Dropping Accept-Encoding lets Go's transport add
	// gzip transparently and hand us a DECOMPRESSED body (Content-Encoding
	// stripped) — without this, a forwarded "Accept-Encoding: gzip" leaves the
	// upstream body gzipped, which the canonical translate path can't parse and
	// whose stale Content-Encoding header breaks the caller's gunzip.
	out.Del("Accept-Encoding")
	return out
}

// DispatchInput is what a per-shape route passes to Dispatch after its
// own minimal parse. The route knows the inbound shape Name (because it
// owns the URL); Dispatch handles everything from routing onward.
type DispatchInput struct {
	// Inbound is the wire shape the caller spoke (the route's Name).
	Inbound adapters.Name

	// Body is the raw inbound request body, already consumed from r.Body.
	// In proxy mode with ProxyBody set it is only the part held before the
	// forward starts.
	Body []byte

	// Request is Body parsed once by the route, read by every later step
	// instead of the body. Nil when the caller holds only bytes; byte-pass
	// then parses Body itself.
	Request *ParsedRequest

	// ProxyBody forwards a proxy-mode body: Body, then the rest as it
	// streams from the client. Nil means Body is the whole body.
	ProxyBody *scannedBody

	// ModelName is the caller-supplied model identifier extracted by the
	// per-shape minimal parse. Routing resolution uses this.
	ModelName string

	// Stream is the caller-supplied stream flag from the minimal parse.
	// Determines whether the response leg streams chunks or buffers + emits.
	Stream bool
}

// Dispatch runs the shape-agnostic flow. Called from route handlers after a
// minimal parse to extract ModelName + Stream.
func Dispatch(d Deps, w http.ResponseWriter, r *http.Request, in DispatchInput) {
	ctx := r.Context()

	// Mint the per-request lifecycle Context here, at the inference entry,
	// before routing — so routing failures (and proxy gating) can still
	// fire a usage event, and every downstream phase enriches this one
	// Context rather than minting its own. Routing fills the identity ids
	// later via applyPlanIdentity.
	cls := ClassificationFrom(ctx)
	profile := clientprofile.FromContext(ctx)
	// A profile may hand its client model ids reshaped for that client's own model picker; map them back before anything reads the name — the lifecycle stamp, the host pin and routing (including the alias probe, which matches the caller's raw string) all take it from here. Only ModelName needs it: the body's `model` field is replaced with each hop's upstream name on every path (plan.RouteHop.UpstreamModel: runBytePass rewrites it, the canonical path re-serializes with it, HopBodyFor sets it per hop on failover).
	if namer, ok := profile.(clientprofile.ModelNamer); ok {
		in.ModelName = namer.Inbound(in.ModelName)
	}
	lc := mintLifecycle(ctx, sourceForMode(cls.Mode), cls.ClientIP)
	lc.RequestedModel = in.ModelName
	applyObsHeaders(lc, r.Header, d.TrustEventTime)
	applyProfile(lc, profile, r.Header)
	// The body itself is retained on lc only once payload capture is decided
	// on below (proxy hand-off, or routing success): otherwise nothing past
	// the upstream call needs more than its length.
	lc.RequestBytes = len(in.Body)
	ctx = lifecycle.ContextWith(ctx, lc)
	r = r.WithContext(ctx)

	if !d.runPreFlight(ctx, w, lc, d.Specs.Spec(in.Inbound)) {
		return
	}

	slog.Debug("inference: dispatch entry",
		"request_id", reqid.From(ctx),
		"inbound", string(in.Inbound),
		"model", in.ModelName,
		"stream", in.Stream,
		"mode", cls.Mode,
		"body_bytes", len(in.Body),
	)
	if cls.Mode == ModeProxyAuthed || cls.Mode == ModeProxyAnonymous {
		reqBody := in.ProxyBody
		if reqBody == nil {
			var rej *bodyError
			if reqBody, rej = scannedWhole(in.Body); rej != nil {
				d.fireUsageFailure(ctx, rej.code, rej.msg)
				writeBodyError(w, rej)
				return
			}
		}
		if !reqBody.whole {
			// Exact once the body has been read; until then, what the client declared.
			lc.RequestBytes = max(int(r.ContentLength), 0)
		}
		lc.PayloadLog = PrincipalFrom(ctx).CapturesPayload()
		if lc.PayloadLog {
			lc.RequestBody, lc.RequestBodyTruncated = in.Body, !reqBody.whole
			if !reqBody.whole {
				reqBody.captureRest(in.Body, proxyMaxBodyBuffer)
			}
		}
		r.Body = reqBody
		handleProxy(d, w, r, in.Inbound, in.ModelName)
		return
	}

	principal := PrincipalFrom(ctx)
	if principal == nil {
		d.fireUsageFailure(ctx, "unauthenticated", "missing relay key")
		writeAPIError(w, http.StatusUnauthorized, "invalid_request_error", "unauthenticated", "missing relay key")
		return
	}

	// Fold the X-WR-Upstream-Host header into the model ref as a host pin,
	// unless the ref already pins one with "@host" (explicit pin wins).
	modelRef := in.ModelName
	if uh := r.Header.Get(httpheader.HeaderUpstreamHost); uh != "" && !strings.Contains(modelRef, "@") {
		modelRef = modelRef + "@" + uh
	}

	route, ok := d.resolveRoute(ctx, w, principal, modelRef)
	if !ok {
		return
	}
	first := &route.Hops[0]
	lc.PayloadLog = principal.CapturesPayload()
	if lc.PayloadLog {
		lc.RequestBody = in.Body
	}

	inboundSpec := d.Specs.Spec(in.Inbound)
	if inboundSpec == nil {
		d.fireUsageFailure(ctx, "no_spec", "no adapter spec registered for "+string(in.Inbound))
		writeAPIError(w, http.StatusInternalServerError, "server_error", "no_spec",
			"no adapter spec registered for "+string(in.Inbound))
		return
	}

	// Byte-pass shapes (e.g. Embeddings) skip all translation and use the
	// inbound spec's own adapter regardless of upstream binding.
	if inboundSpec.BytePass {
		upstreamAdapter := d.Specs.PipelineAdapter(in.Inbound)
		if upstreamAdapter == nil {
			d.fireUsageFailure(ctx, "no_adapter", "no adapter registered for "+string(in.Inbound))
			writeAPIError(w, http.StatusInternalServerError, "server_error", "no_adapter",
				"no adapter registered for "+string(in.Inbound))
			return
		}
		// Embeddings inbound requires an OpenAI-compatible upstream adapter.
		// Anthropic hosts don't expose /v1/embeddings. This guard is permanent
		// (Anthropic has no embeddings API to translate to).
		hops := keepHops(route.Hops, func(h *plan.RouteHop) bool { return h.Binding.Spec.Adapter == adapters.OpenAI })
		if len(hops) == 0 {
			d.fireUsageFailure(ctx, "embeddings_unsupported_host", "host does not support OpenAI-compatible embeddings")
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "embeddings_unsupported_host",
				"model "+in.ModelName+" is on host "+first.Host.Meta.Name+
					" (adapter="+string(first.Binding.Spec.Adapter)+") which does not support OpenAI-compatible embeddings")
			return
		}
		runBytePass(d, w, r, in, route, hops, upstreamAdapter, inboundSpec.Translator, inboundSpec, false)
		return
	}

	// Native-path check: does the first hop's host natively speak this inbound
	// shape? If so, byte-pass using the inbound spec's own adapter (which
	// posts to the correct upstream path, e.g. /v1/responses), over the hops
	// that speak it too.
	if native := inboundSpec.IsNativePath; native != nil && native(first.Binding, first.Host) {
		upstreamAdapter := d.Specs.PipelineAdapter(in.Inbound)
		if upstreamAdapter == nil {
			d.fireUsageFailure(ctx, "no_adapter", "no adapter registered for "+string(in.Inbound))
			writeAPIError(w, http.StatusInternalServerError, "server_error", "no_adapter",
				"no adapter registered for "+string(in.Inbound))
			return
		}
		hops := keepHops(route.Hops, func(h *plan.RouteHop) bool { return native(h.Binding, h.Host) })
		runBytePass(d, w, r, in, route, hops, upstreamAdapter, inboundSpec.Translator, inboundSpec, false)
		return
	}

	// Standard dispatch: look up the upstream spec and determine whether
	// this is a same-shape pass (inbound is the upstream's shape or its
	// family) or a cross-shape canonical translation. The body is built
	// once, so failover keeps to the hops that body serves, each called with
	// its own binding's adapter.
	upstreamName := first.Binding.Spec.Adapter
	upstreamSpec := d.Specs.Spec(upstreamName)
	if upstreamSpec == nil {
		d.fireUsageFailure(ctx, "no_spec", "no adapter spec registered for upstream "+string(upstreamName))
		writeAPIError(w, http.StatusInternalServerError, "server_error", "no_spec",
			"no adapter spec registered for upstream "+string(upstreamName))
		return
	}
	upstreamAdapter := d.Specs.PipelineAdapter(upstreamName)
	if upstreamAdapter == nil {
		d.fireUsageFailure(ctx, "no_adapter", "no adapter registered for "+string(upstreamName))
		writeAPIError(w, http.StatusInternalServerError, "server_error", "no_adapter",
			"no adapter registered for "+string(upstreamName))
		return
	}
	specs := d.Specs
	if family := upstreamSpec.FamilyName(); in.Inbound == upstreamName || in.Inbound == family {
		hops := keepHops(route.Hops, func(h *plan.RouteHop) bool {
			return h.Binding.Spec.Adapter == upstreamName || specs.Spec(h.Binding.Spec.Adapter).FamilyName() == family
		})
		runBytePass(d, w, r, in, route, hops, upstreamAdapter, upstreamSpec.Translator, inboundSpec, true)
		return
	}

	// Cross-shape: both sides must have canonical translators.
	inboundV1 := inboundSpec.Translator
	upstreamV1 := upstreamSpec.Translator
	if inboundV1 == nil || upstreamV1 == nil {
		d.fireUsageFailure(ctx, "no_translator", "missing canonical translator for "+string(in.Inbound)+" or "+string(upstreamName))
		writeAPIError(w, http.StatusInternalServerError, "server_error", "no_translator",
			"missing canonical translator for "+string(in.Inbound)+" or "+string(upstreamName))
		return
	}
	group := specs.TranslatorGroup(upstreamName)
	hops := keepHops(route.Hops, func(h *plan.RouteHop) bool {
		return h.Binding.Spec.Adapter == upstreamName || group != 0 && specs.TranslatorGroup(h.Binding.Spec.Adapter) == group
	})

	dispatchCanonical(d, w, r, in, route, hops, upstreamAdapter, inboundV1, upstreamV1)
}

// runPreFlight runs the lifecycle pre-flight phase (the in-flight cap among it) for a request in inbound's shape whose lc is already on ctx. Every path past a true return must end in a Finalize — success and runner failures fire it themselves; pre-runner rejections go through fireUsageFailure — so pre-flight and post-flight stay paired. A shed is the one false return with no Finalize. On false the response is written.
func (d Deps) runPreFlight(ctx context.Context, w http.ResponseWriter, lc *lifecycle.Context, inbound *adapter.Spec) bool {
	if d.Lifecycle == nil {
		return true
	}
	err := d.Lifecycle.RunPreFlight(ctx, lc, &lifecycle.PreFlightEvent{})
	if err == nil {
		return true
	}
	// In-flight cap reached → shed with the shape's retriable overload answer
	// + Retry-After so clients back off instead of hammering a saturated pod. No Finalize is
	// owed: admission is the first pre-flight middleware, so a shed aborts
	// before any other one marks lc, and the slot was never acquired. Skipping
	// it keeps a flood from turning into one usage event per refusal. Any
	// other abort stays a 500.
	if errors.Is(err, httpapi.ErrShed) {
		writeOverloaded(w, overloadedFor(inbound))
		return false
	}
	d.fireUsageFailure(ctx, "pre_flight_aborted", err.Error())
	writeAPIError(w, http.StatusInternalServerError, "server_error", "pre_flight_aborted", err.Error())
	return false
}

// runBytePass handles same-shape or byte-pass dispatch: forward the body
// (with model field rewritten to the upstream model name) to the upstream
// and stream or buffer the response back. paramPaths is the inbound spec's
// param→JSON-path map (the body stays inbound-shaped on every byte-pass
// variant), used to strip params the routed model declares unsupported.
// With perHop set each hop is called with its own binding's adapter.
func runBytePass(d Deps, w http.ResponseWriter, r *http.Request, in DispatchInput, route *plan.Route, hops []plan.RouteHop, upstreamAdapter pipeline.Adapter, upstreamV1 v1.Translator, inboundSpec *adapter.Spec, perHop bool) {
	ctx := r.Context()

	wireBody, usageRequested := in.Body, false
	req := in.Request
	if req == nil {
		// Unparseable bytes are forwarded as they came.
		req, _ = parseRequest(in.Body, inboundSpec.RequestKeys())
	}
	if req != nil {
		var edits []memberEdit
		if d.RequestStreamUsage && in.Stream && inboundSpec.StreamUsage != nil {
			if key, value, ok := inboundSpec.StreamUsage.Request(req.Member); ok {
				edits = append(edits, memberEdit{key: key, value: value})
				usageRequested = true
			}
		}
		if u := route.Model.Spec.Capabilities.UnsupportedParams; len(u) > 0 {
			var dropped []string
			edits, dropped = req.stripParams(edits, u, inboundSpec.ParamPaths)
			surfaceDroppedParams(w, route.Model.Meta.Name, dropped, metrics.DropUnsupportedByModel)
		}
		wireBody = req.upstreamBody(hops[0].UpstreamModel, edits)
	}

	lc := lifecycle.FromContext(ctx)
	applyRouteIdentity(lc, route, hops, PrincipalFrom(ctx))
	if lc != nil {
		lc.Translator = upstreamV1
	}
	result, err := d.Pipeline.Run(ctx, pipelineRequest(r, in, route, hops, upstreamAdapter, wireBody, in.Inbound, lc, d.Specs, perHop))
	if err != nil {
		mapRunErr(w, inboundSpec, err)
		return
	}
	defer result.Body.Close()

	ForwardUpstreamHeaders(w.Header(), result.Headers)
	surfaceDroppedParams(w, route.Model.Meta.Name, result.BodyDropped, metrics.DropSupersededByRename)
	w.WriteHeader(result.Status)
	// Byte-pass is same-shape / vendor-native — relay_usage is canonical-only,
	// so nothing is injected here; the upstream body streams through verbatim.
	dst, stop := keepAliveWriter(d, w, r, in)
	defer stop()
	if !usageRequested {
		_, _ = streamCopy(dst, result.Body)
		return
	}
	// Relay asked for the usage frame, not the caller: keep it out of the
	// caller's stream (the pipeline tee has already counted it).
	filter := &frameDropWriter{w: dst, drop: inboundSpec.StreamUsage.IsUsageFrame}
	if _, err := streamCopy(filter, result.Body); err == nil {
		_ = filter.writeHeld()
	}
}

// keepAliveWriter wraps w so relay emits the inbound shape's no-op frame while the upstream is silent, returning the writer to stream through and the stop func the caller must defer.
//
// A no-op (w unchanged) unless this is a stream, a keepalive interval is configured, and the inbound shape has a canonical translator — byte-pass-only shapes (embeddings) are not SSE at all and must never have frames spliced into them.
func keepAliveWriter(d Deps, w http.ResponseWriter, r *http.Request, in DispatchInput) (io.Writer, func()) {
	if !in.Stream || d.StreamKeepAlive <= 0 {
		return w, func() {}
	}
	spec := d.Specs.Spec(in.Inbound)
	if spec == nil || spec.BytePass || spec.Translator == nil {
		return w, func() {}
	}
	ka := sse.NewKeepAlive(w, v1.KeepAliveFrameFor(spec.Translator), d.StreamKeepAlive)
	ka.Start(r.Context())
	return ka, ka.Stop
}

// dispatchCanonical handles cross-shape dispatch via the canonical v1 chain.
// inboundV1 parses the inbound body and serializes the response back to the
// inbound wire shape. upstreamV1 serializes the canonical request and parses
// the upstream response.
// applyOutputDefaults seeds the canonical request's max-output-tokens from the
// catalog model when the caller left it unset. Vendor-neutral and rule-4 clean:
// Anthropic *requires* max_tokens on the wire (its adapter otherwise falls back
// to a fixed 4096 that silently caps high-output models), and for OpenAI/Gemini
// the published model max is a harmless ceiling the model can't exceed anyway.
// No-op when the catalog has no max or the caller already set one.
func applyOutputDefaults(req *v1.Request, modelMaxOutput int) {
	if modelMaxOutput <= 0 || len(req.ModelConfig) > 1 {
		return
	}
	opts := effectiveModelOpts(req)
	if opts.Sampling == nil {
		opts.Sampling = &v1.SamplingParams{}
	}
	if opts.Sampling.MaxTokens == nil {
		m := modelMaxOutput
		opts.Sampling.MaxTokens = &m
	}
}

// effectiveModelOpts returns the *ModelOpts a vendor SerializeRequest will
// resolve for req (v1.Request.ModelOptsFor). Creates one keyed by the model if
// none exists. Caller guarantees len(ModelConfig) <= 1.
func effectiveModelOpts(req *v1.Request) *v1.ModelOpts {
	key := ""
	if len(req.Model) > 0 {
		key = req.Model[0]
	}
	if o := req.ModelOptsFor(key); o != nil {
		return o
	}
	if req.ModelConfig == nil {
		req.ModelConfig = map[string]*v1.ModelOpts{}
	}
	// Parse keeps a JSON-null entry as a nil value; it is replaced in place so the
	// serializer still resolves the entry that gets seeded.
	for k := range req.ModelConfig {
		key = k
	}
	o := &v1.ModelOpts{}
	req.ModelConfig[key] = o
	return o
}

func dispatchCanonical(d Deps, w http.ResponseWriter, r *http.Request, in DispatchInput, route *plan.Route, hops []plan.RouteHop, upstreamAdapter pipeline.Adapter, inboundV1, upstreamV1 v1.Translator) {
	ctx := r.Context()

	canonReq, err := inboundV1.ParseRequest(in.Body)
	if err != nil {
		d.fireUsageFailure(ctx, "translate_request", err.Error())
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "translate_request", err.Error())
		return
	}
	canonReq.Model = v1.ModelRefs{hops[0].UpstreamModel}
	applyOutputDefaults(canonReq, route.Model.Spec.MaxOutputTokens)
	if u := route.Model.Spec.Capabilities.UnsupportedParams; len(u) > 0 {
		surfaceDroppedParams(w, route.Model.Meta.Name, stripCanonicalParams(canonReq, u), metrics.DropUnsupportedByModel)
	}

	rules := hopWireRules(d.Specs, &hops[0])
	wireBody, err := serializeWithRules(upstreamV1, canonReq, rules)
	if err != nil {
		d.fireUsageFailure(ctx, "marshal_request", err.Error())
		if errors.Is(err, v1.ErrUnsupportedRequest) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_request", err.Error())
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "server_error", "marshal_request", err.Error())
		return
	}

	lc := lifecycle.FromContext(ctx)
	applyRouteIdentity(lc, route, hops, PrincipalFrom(ctx))
	if lc != nil {
		lc.Translator = upstreamV1
	}
	preq := pipelineRequest(r, in, route, hops, upstreamAdapter, wireBody, hops[0].Binding.Spec.Adapter, lc, d.Specs, true)
	preq.HopBody = hopBodyWithRules(preq.HopBody, d.Specs, hops, rules, upstreamV1, canonReq)
	result, pErr := d.Pipeline.Run(ctx, preq)
	if pErr != nil {
		mapRunErr(w, d.Specs.Spec(in.Inbound), pErr)
		return
	}
	defer result.Body.Close()
	surfaceDroppedParams(w, route.Model.Meta.Name, result.BodyDropped, metrics.DropSupersededByRename)

	ForwardUpstreamHeaders(w.Header(), result.Headers)

	// Upstream rejected pre-first-byte (4xx/5xx). Forward its error body
	// verbatim with the upstream status, mirroring the byte-pass path. The
	// provider's message (e.g. "...use /v1/responses instead") is the
	// actionable signal; running the success-shaped ParseResponse/SSE-scan on
	// an error body discards it and emits a generic translate failure or an
	// empty body — the bug this guards against. Errors are exempt from the
	// canonical-only output rule: the diagnostic beats the shape, and this is
	// the same uniform handling stream and buffered both need (no mid-stream
	// failover concern since no bytes have flowed yet).
	if result.Status >= 400 {
		forwardUpstreamError(w, result.Body, result.Status)
		return
	}
	// The body is re-serialized by the canonical chain (and may be
	// usage-injected), so any upstream content coding/length no longer
	// describes what we emit. Drop them — leaving Content-Encoding: gzip on a
	// plain translated body makes the caller's gunzip fail ("invalid header").
	// Byte-pass forwards the encoded body verbatim and keeps these (runBytePass).
	w.Header().Del("Content-Encoding")
	w.Header().Del("Content-Length")
	// relay_usage echo is canonical-only: a vendor-shaped response (openai/
	// anthropic) never carries it — those callers get a clean vendor body.
	// Only a canonical caller (/v1/*, adapters.Canonical) gets relay's usage,
	// on the typed field (buffered) or the terminal event (stream).
	echo := usageEchoRequested(r) && in.Inbound == adapters.Canonical
	// Reasoning timing is stamped from canonical events, so it's only
	// available when the caller speaks canonical (input shape canonical,
	// any upstream); vendor-inbound and non-stream get no reasoning span.
	trackReasoning := in.Inbound == adapters.Canonical
	if in.Stream {
		w.WriteHeader(result.Status)
		dst, stop := keepAliveWriter(d, w, r, in)
		defer stop()
		shapes := streamShapes{upstream: hops[0].Binding.Spec.Adapter, inbound: in.Inbound}
		streamCanonical(d, dst, r, result.Body, echo, trackReasoning, shapes, upstreamV1.NewToCanonicalStream(), fromCanonicalStream(inboundV1, canonReq))
		return
	}
	bufferCanonical(d, w, r, result.Body, result.Status, echo, canonReq, upstreamV1, inboundV1)
}

// fromCanonicalStream builds the inbound shape's per-stream serializer, handing it the request when the shape needs it (v1.RequestAwareStream) — the buffered path already gets it via SerializeResponse.
func fromCanonicalStream(inboundV1 v1.Translator, canonReq *v1.Request) func([]byte) ([]byte, error) {
	if aware, ok := inboundV1.(v1.RequestAwareStream); ok && canonReq != nil {
		return aware.NewFromCanonicalStreamFor(canonReq)
	}
	return inboundV1.NewFromCanonicalStream()
}

// streamCanonical chains upstream→canonical→inbound per-chunk transforms.
// toCanon converts upstream SSE chunks to canonical SSE.
// fromCanon converts canonical SSE chunks to inbound SSE.
//
// When echo is set (canonical caller + X-WR-Usage: full), it drives a
// lifecycle StreamSession over the raw upstream frames and, at end-of-stream,
// splices relay_usage into the terminal frame (the canonical
// generation.completed event) — never as a standalone frame, so the canonical
// client reads it off the event it already parses. One-frame lookahead lets
// us reach "the last frame" before flushing it.
// w is an io.Writer (not the ResponseWriter) so the keepalive wrapper can sit in between; the status line is already written by the caller.
//
// A frame either translator rejects is skipped and counted (streamDrops); if the stream then ends without a terminal event, a canonical error closes it.
func streamCanonical(d Deps, w io.Writer, r *http.Request, body io.ReadCloser, echo, trackReasoning bool, shapes streamShapes, toCanon, fromCanon func([]byte) ([]byte, error)) {
	flusher, _ := w.(http.Flusher)
	scanner := bufio.NewScanner(body)
	sbufp := scannerBufPool.Get().(*[]byte)
	defer scannerBufPool.Put(sbufp)
	scanner.Buffer(*sbufp, 1024*1024)
	scanner.Split(v1.SplitSSEFrames)

	var sess *lifecycle.StreamSession
	var lc *lifecycle.Context
	if (echo || trackReasoning) && d.Lifecycle != nil {
		lc = lifecycle.FromContext(r.Context())
	}
	// The pipeline already created the stream session and tees the raw
	// upstream frames into it (incremental usage/payload/token extraction),
	// so this path does NOT observe frames itself — it only Finishes the
	// session early, before the terminal frame is written, so relay_usage can
	// be spliced in. Double-observing would double-count.
	if echo && lc != nil {
		sess = lc.StreamSession()
	}

	// One Write per frame, separator included: each Write through the keepalive wrapper is its own flush, i.e. a chunk and a syscall. The writer copies the bytes before returning, so buf is reused across frames.
	var buf []byte
	writeFrame := func(f []byte) {
		buf = append(append(buf[:0], f...), '\n', '\n')
		_, _ = w.Write(buf)
		if flusher != nil {
			flusher.Flush()
		}
	}

	var held []byte // one-frame lookahead so the terminal frame can carry relay_usage
	emit := func(out []byte) {
		out = bytes.TrimRight(out, "\n")
		if sess != nil {
			if held != nil {
				writeFrame(held)
			}
			held = out
			return
		}
		writeFrame(out)
	}

	drops := streamDrops{ctx: r.Context(), shapes: shapes}
	var lastCanon []byte // last canonical bytes passed on; read only when frames were dropped
	for scanner.Scan() {
		// The raw upstream frame is observed via the pipeline tee (into the
		// session), not here — see above. We only translate + forward it.
		frame := v1.NormalizeSSELineEnds(scanner.Bytes())
		chunk := append(append(make([]byte, 0, len(frame)+2), frame...), '\n', '\n')

		var out []byte
		if toCanon != nil {
			translated, err := toCanon(chunk)
			if err != nil {
				drops.record(directionToCanonical, err)
				continue
			}
			out = translated
		} else {
			out = chunk
		}

		// out is canonical here (toCanon ran). Time the reasoning span off
		// the canonical reasoning events the adapter emitted — start on the
		// first reasoning frame, end on the last.
		if trackReasoning && lc != nil && toCanon != nil {
			for _, f := range splitCanonFrames(out) {
				if v1.IsReasoningFrame(f) {
					lc.MarkReasoningStart()
					lc.MarkReasoningEnd()
				}
			}
		}

		if fromCanon != nil && len(out) > 0 {
			frames := splitCanonFrames(out)
			out = nil
			for _, f := range frames {
				translated, err := fromCanon(f)
				if err != nil {
					drops.record(directionFromCanonical, err)
					continue
				}
				lastCanon = f
				out = append(out, translated...)
			}
		} else if len(out) > 0 {
			lastCanon = out
		}

		if len(out) == 0 {
			continue
		}
		emit(out)
	}

	if drops.count > 0 {
		drops.logTotal()
		if !endsWithTerminalEvent(lastCanon) {
			closing := incompleteStreamFrame()
			if fromCanon != nil {
				translated, err := fromCanon(closing)
				if err != nil {
					drops.record(directionFromCanonical, err)
				}
				closing = translated
			}
			if len(closing) > 0 {
				emit(closing)
			}
		}
	}

	if sess == nil {
		return
	}
	lc.MarkEnd()
	sess.Finish()
	if held != nil {
		if ru := usagelog.EchoFromContext(lc); ru != nil {
			held = injectRelayUsageSSE(held, ru)
		}
		writeFrame(held)
	}
}

// forwardUpstreamError relays an upstream error response (4xx/5xx) to the
// caller verbatim. The upstream Content-Type was already copied by
// ForwardUpstreamHeaders; the stale upstream Content-Length/Encoding are
// dropped so the write reflects the bytes we actually emit. If the upstream
// sent no body (or it can't be read), a structured relay error envelope is
// synthesized so the caller never receives a bodiless status — the exact
// failure this guards against.
func forwardUpstreamError(w http.ResponseWriter, body io.ReadCloser, status int) {
	raw, err := io.ReadAll(body)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		writeAPIError(w, status, "upstream_error", "upstream_error",
			fmt.Sprintf("upstream returned status %d with no body", status))
		return
	}
	w.Header().Del("Content-Encoding")
	w.Header().Del("Content-Length")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// bufferCanonical handles the sync (non-streaming) canonical cross-shape
// response. It owns the status write so it can drop the upstream
// Content-Length (the translated — and optionally usage-injected — body
// differs in length) and optionally inject the relay_usage echo block.
// Upstream non-2xx responses never reach here — dispatchCanonical forwards
// them verbatim via forwardUpstreamError — so status is always a success.
func bufferCanonical(d Deps, w http.ResponseWriter, r *http.Request, body io.ReadCloser, status int, echo bool, canonReq *v1.Request, upstreamV1, inboundV1 v1.Translator) {
	ctx := r.Context()
	raw, err := io.ReadAll(body)
	if err != nil {
		d.fireUsageFailure(ctx, "read_response", err.Error())
		writeAPIError(w, http.StatusBadGateway, "upstream_error", "read_response", err.Error())
		return
	}

	// Canonical contract: this caller asked for canonical and must receive
	// canonical — never the raw upstream vendor body. A parse/serialize
	// failure on a SUCCESS body is surfaced as a canonical error, not masked
	// by forwarding vendor bytes (which would leak vendor-shaped usage/output a
	// canonical client can't decode). See codebase rule 11.
	canResp, perr := upstreamV1.ParseResponse(raw)
	if perr != nil {
		d.fireUsageFailure(ctx, "translate_response", perr.Error())
		writeAPIError(w, http.StatusBadGateway, "upstream_error", "translate_response", perr.Error())
		return
	}
	// The translation already decoded raw in full; post-flight reuses its Summary instead of reading the tee'd copy again.
	lifecycle.FromContext(ctx).SetResponseSummary(v1.Summary{Tokens: canResp.Usage, FinishReason: canResp.FinishReason, ServiceTier: canResp.ServiceTier})
	if echo {
		setRelayUsage(d, r, status, raw, canResp)
	}
	// Canonical inbound serializes via the identity translator, so a set
	// canResp.RelayUsage lands as the typed relay_usage field. echo is
	// only ever true for canonical callers (see Dispatch).
	out, serr := inboundV1.SerializeResponse(canResp, canonReq)
	if serr != nil {
		d.fireUsageFailure(ctx, "serialize_response", serr.Error())
		writeAPIError(w, http.StatusInternalServerError, "server_error", "serialize_response", serr.Error())
		return
	}

	w.Header().Del("Content-Length") // body length changed by translation
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

// usageEchoRequested reports whether the caller opted into the inline
// relay_usage echo block via X-WR-Usage: full.
func usageEchoRequested(r *http.Request) bool {
	return r.Header.Get(httpheader.HeaderUsage) == httpheader.UsageValueFull
}

// setRelayUsage fills the lifecycle hooks pre-send (idempotent — the
// post-flight Finalize won't refill) and sets the collected usage blob on
// the canonical response as the typed relay_usage field. No-op when no
// lifecycle is wired or no usage was collected. raw is the untranslated
// upstream body, used for token extraction.
func setRelayUsage(d Deps, r *http.Request, status int, raw []byte, canResp *v1.Response) {
	if d.Lifecycle == nil || canResp == nil {
		return
	}
	lc := lifecycle.FromContext(r.Context())
	if lc == nil {
		return
	}
	lc.MarkEnd()
	d.Lifecycle.Fill(lc, &lifecycle.PostFlightEvent{Status: status, ResponseBody: raw})
	if ru := usagelog.EchoFromContext(lc); ru != nil {
		canResp.RelayUsage = ru
	}
}

// injectRelayUsageSSE splices relay_usage into the JSON of an SSE frame's
// `data:` line (the canonical generation.completed terminal event). No-op
// when the frame has no JSON-object data line.
func injectRelayUsageSSE(frame []byte, ru *v1.RelayUsage) []byte {
	const marker = "data: "
	idx := bytes.Index(frame, []byte(marker))
	if idx < 0 {
		return frame
	}
	start := idx + len(marker)
	dataJSON := frame[start:]
	var tail []byte
	if nl := bytes.IndexByte(dataJSON, '\n'); nl >= 0 {
		dataJSON, tail = dataJSON[:nl], dataJSON[nl:]
	}
	spliced := injectRelayUsage(dataJSON, ru)
	out := make([]byte, 0, start+len(spliced)+len(tail))
	out = append(out, frame[:start]...)
	out = append(out, spliced...)
	out = append(out, tail...)
	return out
}

// injectRelayUsage splices a top-level "relay_usage" key into a JSON object
// body, preserving key order and avoiding a full re-marshal. Returns body
// unchanged when it isn't a JSON object.
func injectRelayUsage(body []byte, ru *v1.RelayUsage) []byte {
	val, err := json.Marshal(ru)
	if err != nil {
		return body
	}
	t := bytes.TrimRight(body, " \t\r\n")
	if len(t) == 0 || t[len(t)-1] != '}' {
		return body
	}
	prefix := bytes.TrimRight(t[:len(t)-1], " \t\r\n")
	var b bytes.Buffer
	b.Grow(len(prefix) + len(val) + 16)
	b.Write(prefix)
	if len(prefix) > 0 && prefix[len(prefix)-1] != '{' {
		b.WriteByte(',')
	}
	b.WriteString(`"relay_usage":`)
	b.Write(val)
	b.WriteByte('}')
	return b.Bytes()
}

// splitCanonFrames splits concatenated canonical SSE bytes into individual frames.
func splitCanonFrames(b []byte) [][]byte {
	var frames [][]byte
	for len(b) > 0 {
		idx := bytes.Index(b, []byte("\n\n"))
		if idx < 0 {
			trimmed := bytes.TrimSpace(b)
			if len(trimmed) > 0 {
				frames = append(frames, append(b, '\n', '\n'))
			}
			break
		}
		frame := b[:idx+2]
		if len(bytes.TrimSpace(b[:idx])) > 0 {
			frames = append(frames, frame)
		}
		b = b[idx+2:]
	}
	return frames
}
