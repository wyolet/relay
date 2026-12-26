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
	"github.com/wyolet/relay/pkg/usage"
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
	// A profile may hand its client model ids reshaped for that client's own model picker; map them back before anything reads the name — the lifecycle stamp, the host pin and routing (including the alias probe, which matches the caller's raw string) all take it from here. Only ModelName needs it: the body's `model` field is replaced with each hop's upstream name on every path (plan.RouteHop.UpstreamModel: bytePassBody rewrites it, the canonical path re-serializes with it, HopBodyFor sets it per hop on failover).
	if namer, ok := profile.(clientprofile.ModelNamer); ok {
		in.ModelName = namer.Inbound(in.ModelName)
	}
	lc := mintLifecycle(ctx, sourceForMode(cls.Mode), cls.ClientIP)
	lc.RequestedModel = in.ModelName
	lc.RequestShape = string(in.Inbound)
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

	session, err := sessionConfigOf(in)
	if session != nil || err != nil {
		lc.Session = session
	}
	if err != nil {
		d.fireUsageFailure(ctx, "translate_request", err.Error())
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "translate_request", err.Error())
		return
	}
	if in.Inbound == adapters.Canonical && lc.Session != nil {
		lc.RunningCalls = func() []usage.RunningCall { return runningCallsIn(d.Specs, in.Body) }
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

	candidates := asyncToolsHops(d.Specs, inboundSpec, in.Body, route.Hops)
	if len(candidates) == 0 {
		applyRouteIdentity(lc, route, nil, principal)
		refuseAsyncTools(ctx, d, w, inboundSpec, in.ModelName)
		return
	}
	first := &candidates[0]

	// Native and byte-pass paths use the inbound adapter for every hop.
	// Otherwise each hop uses its binding, within the family or translator
	// group that can serve the same request body.
	native := inboundSpec.IsNativePath
	fixed := inboundSpec.BytePass || native != nil && native(first.Binding, first.Host)
	upstreamName := first.Binding.Spec.Adapter
	if fixed {
		upstreamName = in.Inbound
	}
	specs := d.Specs
	upstreamSpec := specs.Spec(upstreamName)
	if upstreamSpec == nil {
		msg := "no adapter spec registered for upstream " + string(upstreamName)
		d.fireUsageFailure(ctx, "no_spec", msg)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "no_spec", msg)
		return
	}
	upstreamAdapter := specs.PipelineAdapter(upstreamName)
	if upstreamAdapter == nil {
		msg := "no adapter registered for " + string(upstreamName)
		d.fireUsageFailure(ctx, "no_adapter", msg)
		writeAPIError(w, http.StatusInternalServerError, "server_error", "no_adapter", msg)
		return
	}

	shape := in.Inbound
	family := upstreamSpec.FamilyName()
	var hops []plan.RouteHop
	switch {
	case inboundSpec.BytePass:
		hops = keepHops(candidates, func(h *plan.RouteHop) bool { return h.Binding.Spec.Adapter == adapters.OpenAI })
		if len(hops) == 0 {
			d.fireUsageFailure(ctx, "embeddings_unsupported_host", "host does not support OpenAI-compatible embeddings")
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "embeddings_unsupported_host",
				"model "+in.ModelName+" is on host "+first.Host.Meta.Name+
					" (adapter="+string(first.Binding.Spec.Adapter)+") which does not support OpenAI-compatible embeddings")
			return
		}
	case fixed:
		hops = keepHops(candidates, func(h *plan.RouteHop) bool { return native(h.Binding, h.Host) })
	case in.Inbound == upstreamName || in.Inbound == family:
		hops = keepHops(candidates, func(h *plan.RouteHop) bool {
			return h.Binding.Spec.Adapter == upstreamName || specs.Spec(h.Binding.Spec.Adapter).FamilyName() == family
		})
	default:
		if inboundSpec.Translator == nil || upstreamSpec.Translator == nil {
			msg := "missing canonical translator for " + string(in.Inbound) + " or " + string(upstreamName)
			d.fireUsageFailure(ctx, "no_translator", msg)
			writeAPIError(w, http.StatusInternalServerError, "server_error", "no_translator", msg)
			return
		}
		shape = upstreamName
		group := specs.TranslatorGroup(upstreamName)
		hops = keepHops(candidates, func(h *plan.RouteHop) bool {
			return h.Binding.Spec.Adapter == upstreamName || group != 0 && specs.TranslatorGroup(h.Binding.Spec.Adapter) == group
		})
	}

	req := pipelineRequest(r, in, route, hops, upstreamAdapter, shape, lc, specs, !fixed)
	var canon *v1.Request
	var hideUsage bool
	if shape == in.Inbound {
		req.Body, hideUsage = bytePassBody(d, w, in, req, inboundSpec)
	} else {
		canon = prepareCanonical(ctx, d, w, in, req, upstreamSpec.Translator)
		if canon == nil {
			return
		}
		if lc.PayloadLog {
			lc.Metadata[usagelog.ExtrasKeyResponseShape] = string(shape)
		}
	}
	applyRouteIdentity(lc, route, hops, principal)
	lc.Translator = upstreamSpec.Translator
	serveResponse(d, w, r, in, req, canon, hideUsage)
}

// sessionConfigOf reads session_config from a canonical request, nil when it carries none. No other shape has the field.
func sessionConfigOf(in DispatchInput) (*v1.SessionConfig, error) {
	if in.Inbound != adapters.Canonical {
		return nil, nil
	}
	req := in.Request
	if req == nil {
		// Unparseable bytes are left for the translation to refuse.
		if req, _ = parseRequest(in.Body, v1.RequestKeys{}); req == nil {
			return nil, nil
		}
	}
	raw := req.memberFold("session_config")
	if raw == nil {
		return nil, nil
	}
	return v1.ParseSessionConfig(raw)
}

// runningCallsIn returns the calls a canonical body reports as running, nil when it cannot be parsed.
func runningCallsIn(specs *adapter.Registry, body []byte) []usage.RunningCall {
	req, err := specs.Spec(adapters.Canonical).Translator.ParseRequest(body)
	if err != nil {
		return nil
	}
	return usage.RunningCallsOf(req.Input)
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

// bytePassBody reports whether relay requested a usage frame the caller didn't.
func bytePassBody(d Deps, w http.ResponseWriter, in DispatchInput, upstream *pipeline.Request, inboundSpec *adapter.Spec) ([]byte, bool) {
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
		if u := upstream.Model.Spec.Capabilities.UnsupportedParams; len(u) > 0 {
			var dropped []string
			edits, dropped = req.stripParams(edits, u, inboundSpec.ParamPaths)
			surfaceDroppedParams(w, upstream.Model.Meta.Name, dropped, metrics.DropUnsupportedByModel)
		}
		wireBody = req.upstreamBody(upstream.UpstreamModel, edits)
	}

	return wireBody, usageRequested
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

// What a usage record says when a translation fails. A translator's own error can quote values of the body it read, so only the caller and the server log get that one.
const (
	recordRequestUnparsed      = "the request could not be read in its wire shape"
	recordRequestUnserialized  = pipeline.UnwritableBodyRecord
	recordResponseUnparsed     = "the upstream response could not be read in its wire shape"
	recordResponseUnserialized = "the response could not be written in the caller's wire shape"
)

// prepareCanonical parses in's body, makes req.Body of it in the upstream's shape and returns the parsed request, which keeps what the caller sent. Only a canonical request has the outputs of running calls written in a form of their own (hopBodies).
func prepareCanonical(ctx context.Context, d Deps, w http.ResponseWriter, in DispatchInput, req *pipeline.Request, upstreamV1 v1.Translator) *v1.Request {
	canonReq, err := d.Specs.Spec(in.Inbound).Translator.ParseRequest(in.Body)
	if err != nil {
		d.fireUsageFailure(ctx, "translate_request", recordRequestUnparsed)
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "translate_request", err.Error())
		return nil
	}
	if lc := req.Lifecycle; lc.RunningCalls != nil {
		// Replaces the function that keeps the body.
		calls := usage.RunningCallsOf(canonReq.Input)
		lc.RunningCalls = func() []usage.RunningCall { return calls }
	}
	canonReq.Model = v1.ModelRefs{req.UpstreamModel}
	applyOutputDefaults(canonReq, req.Model.Spec.MaxOutputTokens)
	if u := req.Model.Spec.Capabilities.UnsupportedParams; len(u) > 0 {
		surfaceDroppedParams(w, req.Model.Meta.Name, stripCanonicalParams(canonReq, u), metrics.DropUnsupportedByModel)
	}

	bodies := hopBodies{specs: d.Specs, to: upstreamV1, shape: hopShape(d.Specs, &req.Hops[0]), req: canonReq, canonical: in.Inbound == adapters.Canonical}
	rules := bodies.rules(&req.Hops[0])
	wireBody, err := bodies.serialize(rules)
	if err != nil {
		d.fireUsageFailure(ctx, "marshal_request", recordRequestUnserialized)
		if errors.Is(err, v1.ErrUnsupportedRequest) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_request", err.Error())
			return nil
		}
		writeAPIError(w, http.StatusInternalServerError, "server_error", "marshal_request", err.Error())
		return nil
	}

	req.Body = wireBody
	req.ReaderFor = bodies.readerFor
	req.HopBody = bodies.forHops(req.HopBody, req.Hops, rules)
	return canonReq
}

// Once Run accepts a response, Close alone completes the request. Record
// delivery failures before handing the body and lifecycle to post-flight.
func serveResponse(d Deps, w http.ResponseWriter, r *http.Request, in DispatchInput, req *pipeline.Request, canon *v1.Request, hideUsage bool) {
	spec := d.Specs.Spec(in.Inbound)
	result, err := d.Pipeline.Run(r.Context(), req)
	if err != nil {
		if refused, ok := errors.AsType[*pipeline.UpstreamFailureError](err); ok && in.Inbound == adapters.Canonical {
			surfaceAsyncToolsFallback(w, d.Specs, refused.Hop, canon)
		}
		mapRunErr(w, spec, err)
		return
	}
	defer result.Body.Close()
	ForwardUpstreamHeaders(w.Header(), result.Headers)
	surfaceDroppedParams(w, req.ModelName, result.BodyDropped, metrics.DropSupersededByRename)
	if in.Inbound == adapters.Canonical {
		surfaceAsyncToolsFallback(w, d.Specs, result.Hop, canon)
	}

	lc := req.Lifecycle
	if lc.PayloadLog && in.Inbound == adapters.Canonical && waitToolAdded(d.Specs, result.Hop, canon) {
		lc.Metadata[usagelog.ExtrasKeyWaitToolAdded] = "true"
	}
	var failure *lifecycle.PostFlightEvent
	if canon == nil {
		w.WriteHeader(result.Status)
		dst, stop := keepAliveWriter(d, w, r, in)
		defer stop()
		sess := lc.StreamSession()
		received := &receivedIDWriter{w: dst, ctx: r.Context(), readID: func([]byte) string { return sess.ResponseID() }}
		dst = received
		var filter *frameDropWriter
		if hideUsage {
			// The pipeline tee has already counted the relay-requested usage.
			filter = &frameDropWriter{w: dst, drop: spec.StreamUsage.IsUsageFrame}
			dst = filter
		}
		if _, kind, err := copyResponse(dst, result.Body); err != nil {
			failure = &lifecycle.PostFlightEvent{ErrorKind: kind, ErrorMessage: err.Error()}
		} else if filter != nil {
			failure = writeFailure(filter.writeHeld())
		}
		if received.cutOff {
			lc.SetClientResponseID(received.id)
		}
	} else if result.Status >= 400 {
		// Preserve the provider's diagnostic, even for translated streams.
		failure = forwardUpstreamError(w, result.Body, result.Status)
	} else {
		w.Header().Del("Content-Encoding")
		w.Header().Del("Content-Length")
		lc.SetClientResponseID("")
		canonical := in.Inbound == adapters.Canonical
		echo := canonical && usageEchoRequested(r)
		if in.Stream {
			w.WriteHeader(result.Status)
			dst, stop := keepAliveWriter(d, w, r, in)
			defer stop()
			shapes := streamShapes{upstream: req.BodyShape, inbound: in.Inbound}
			received := &receivedIDWriter{w: dst, ctx: r.Context(), readID: wireResponseID(spec.Translator)}
			failure = streamCanonical(d, received, r, result.Body, echo, canonical, shapes, lc.Translator.NewToCanonicalStream(), fromCanonicalStream(spec.Translator, canon))
			lc.SetClientResponseID(received.id)
		} else {
			failure = bufferCanonical(d, w, r, result.Body, result.Status, echo, canon, lc.Translator, spec.Translator)
		}
	}
	recordDelivery(lc, r.Context(), result.Status, failure)
}

// A client leaving can interrupt either side of the copy. Only the
// inbound context distinguishes that from a failure reading the provider.
func recordDelivery(lc *lifecycle.Context, ctx context.Context, status int, failure *lifecycle.PostFlightEvent) {
	if lc == nil || failure == nil {
		return
	}
	if failure.Status == 0 {
		failure.Status = status
	}
	if (failure.ErrorKind == "read_response" || failure.ErrorKind == "write_response") && errors.Is(ctx.Err(), context.Canceled) {
		failure.ErrorKind = "client_canceled"
		failure.ErrorMessage = context.Canceled.Error()
	}
	lc.DeliveryFailure = failure
}

func writeResponse(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func writeFailure(err error) *lifecycle.PostFlightEvent {
	if err == nil {
		return nil
	}
	return &lifecycle.PostFlightEvent{ErrorKind: "write_response", ErrorMessage: err.Error()}
}

// fromCanonicalStream builds the inbound shape's per-stream serializer, handing it the request when the shape needs it (v1.RequestAwareStream) — the buffered path already gets it via SerializeResponse.
func fromCanonicalStream(inboundV1 v1.Translator, canonReq *v1.Request) func([]byte) ([]byte, error) {
	if aware, ok := inboundV1.(v1.RequestAwareStream); ok && canonReq != nil {
		return aware.NewFromCanonicalStreamFor(canonReq)
	}
	return inboundV1.NewFromCanonicalStream()
}

// streamCanonical translates raw frames into the caller's shape. The pipeline
// tee owns observation. Echo holds one frame to splice usage into the terminal
// event, and may finish the session early only after a successful scan.
func streamCanonical(d Deps, w io.Writer, r *http.Request, body io.ReadCloser, echo, trackReasoning bool, shapes streamShapes, toCanon, fromCanon func([]byte) ([]byte, error)) *lifecycle.PostFlightEvent {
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
	if echo && lc != nil {
		sess = lc.StreamSession()
	}

	// One Write per frame, separator included: each Write through the keepalive wrapper is its own flush, i.e. a chunk and a syscall. The writer copies the bytes before returning, so buf is reused across frames.
	var buf []byte
	writeFrame := func(f []byte) error {
		buf = append(append(buf[:0], f...), '\n', '\n')
		if err := writeResponse(w, buf); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	var held []byte
	emit := func(out []byte) error {
		out = bytes.TrimRight(out, "\n")
		if sess != nil {
			out, held = held, out
			if out == nil {
				return nil
			}
		}
		return writeFrame(out)
	}

	drops := streamDrops{ctx: r.Context(), shapes: shapes}
	var lastCanon []byte // detect an existing terminal event on failure
	for scanner.Scan() {
		// The raw upstream frame is observed via the pipeline tee (into the
		// session), not here — see above. We only translate + forward it.
		frame := v1.NormalizeSSELineEnds(scanner.Bytes())
		chunk := append(append(make([]byte, 0, len(frame)+2), frame...), '\n', '\n')

		out := chunk
		if toCanon != nil {
			translated, err := toCanon(chunk)
			if err != nil {
				drops.record(directionToCanonical, err)
				continue
			}
			out = translated
		}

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
		if err := emit(out); err != nil {
			return writeFailure(err)
		}
	}

	drops.logTotal()
	var failure *lifecycle.PostFlightEvent
	if err := scanner.Err(); err != nil {
		failure = &lifecycle.PostFlightEvent{ErrorKind: "read_response", ErrorMessage: err.Error()}
	} else if drops.count > 0 && !endsWithTerminalEvent(lastCanon) {
		failure = &lifecycle.PostFlightEvent{ErrorKind: "translate_stream", ErrorMessage: "incomplete upstream stream"}
	}
	if failure != nil && !endsWithTerminalEvent(lastCanon) {
		closing := incompleteStreamFrame(failure.ErrorKind)
		if fromCanon != nil {
			translated, err := fromCanon(closing)
			if err != nil {
				drops.record(directionFromCanonical, err)
				translated = nil
			}
			closing = translated
		}
		if len(closing) > 0 {
			if err := emit(closing); err != nil {
				return writeFailure(err)
			}
		}
	}

	if held != nil {
		// A failed scan can leave usage in the unread tail. Close will
		// drain it before finishing the session.
		if failure == nil {
			lc.MarkEnd()
			sess.Finish()
			if ru := usagelog.EchoFromContext(lc); ru != nil {
				held = injectRelayUsageSSE(held, ru)
			}
		}
		if err := writeFrame(held); err != nil {
			return writeFailure(err)
		}
	}
	return failure
}

// forwardUpstreamError relays an upstream error response (4xx/5xx) to the
// caller verbatim. The upstream Content-Type was already copied by
// ForwardUpstreamHeaders; the stale upstream Content-Length/Encoding are
// dropped so the write reflects the bytes we actually emit. If the upstream
// sent no body (or it can't be read), a structured relay error envelope is
// synthesized so the caller never receives a bodiless status — the exact
// failure this guards against.
func forwardUpstreamError(w http.ResponseWriter, body io.ReadCloser, status int) *lifecycle.PostFlightEvent {
	raw, err := io.ReadAll(body)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		writeAPIError(w, status, "upstream_error", "upstream_error",
			fmt.Sprintf("upstream returned status %d with no body", status))
		if err != nil {
			return &lifecycle.PostFlightEvent{ErrorKind: "read_response", ErrorMessage: err.Error()}
		}
		return nil
	}
	w.Header().Del("Content-Encoding")
	w.Header().Del("Content-Length")
	w.WriteHeader(status)
	return writeFailure(writeResponse(w, raw))
}

// bufferCanonical handles the sync (non-streaming) canonical cross-shape
// response. It owns the status write so it can drop the upstream
// Content-Length (the translated — and optionally usage-injected — body
// differs in length) and optionally inject the relay_usage echo block.
// Upstream non-2xx responses never reach here — serveResponse forwards
// them verbatim via forwardUpstreamError — so status is always a success.
func bufferCanonical(d Deps, w http.ResponseWriter, r *http.Request, body io.ReadCloser, status int, echo bool, canonReq *v1.Request, upstreamV1, inboundV1 v1.Translator) *lifecycle.PostFlightEvent {
	ctx := r.Context()
	raw, err := io.ReadAll(body)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "upstream_error", "read_response", err.Error())
		return &lifecycle.PostFlightEvent{Status: http.StatusBadGateway, ErrorKind: "read_response", ErrorMessage: err.Error()}
	}

	// Canonical contract: this caller asked for canonical and must receive
	// canonical — never the raw upstream vendor body. A parse/serialize
	// failure on a SUCCESS body is surfaced as a canonical error, not masked
	// by forwarding vendor bytes (which would leak vendor-shaped usage/output a
	// canonical client can't decode). See codebase rule 11.
	canResp, perr := upstreamV1.ParseResponse(raw)
	if perr != nil {
		writeAPIError(w, http.StatusBadGateway, "upstream_error", "translate_response", perr.Error())
		return &lifecycle.PostFlightEvent{Status: http.StatusBadGateway, ErrorKind: "translate_response", ErrorMessage: recordResponseUnparsed}
	}
	// The translation already decoded raw in full; post-flight reuses its Summary instead of reading the tee'd copy again.
	lifecycle.FromContext(ctx).SetResponseSummary(v1.Summary{Tokens: canResp.Usage, FinishReason: canResp.FinishReason, ServiceTier: canResp.ServiceTier, ResponseID: canResp.ID})
	if echo {
		setRelayUsage(d, r, status, raw, canResp)
	}
	// Canonical inbound serializes via the identity translator, so a set
	// canResp.RelayUsage lands as the typed relay_usage field. echo is
	// only ever true for canonical callers (see Dispatch).
	out, serr := inboundV1.SerializeResponse(canResp, canonReq)
	if serr != nil {
		writeAPIError(w, http.StatusInternalServerError, "server_error", "serialize_response", serr.Error())
		return &lifecycle.PostFlightEvent{Status: http.StatusInternalServerError, ErrorKind: "serialize_response", ErrorMessage: recordResponseUnserialized}
	}

	w.Header().Del("Content-Length") // body length changed by translation
	w.WriteHeader(status)
	gone := ctx.Err() != nil
	if err := writeResponse(w, out); err != nil {
		return writeFailure(err)
	}
	if !gone {
		lifecycle.FromContext(ctx).SetClientResponseID(canResp.ID)
	}
	return nil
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

// injectRelayUsageSSE splices relay_usage into the last event of frames, the
// canonical generation.completed: one upstream frame can end an item and the
// generation at once. No-op when that event has no JSON-object data line.
func injectRelayUsageSSE(frames []byte, ru *v1.RelayUsage) []byte {
	const marker = "data: "
	idx := bytes.LastIndex(frames, []byte("\n"+marker)) + 1
	if idx == 0 && !bytes.HasPrefix(frames, []byte(marker)) {
		return frames
	}
	start := idx + len(marker)
	dataJSON := frames[start:]
	var tail []byte
	if nl := bytes.IndexByte(dataJSON, '\n'); nl >= 0 {
		dataJSON, tail = dataJSON[:nl], dataJSON[nl:]
	}
	spliced := injectRelayUsage(dataJSON, ru)
	out := make([]byte, 0, start+len(spliced)+len(tail))
	out = append(out, frames[:start]...)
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
