package usagelog

import (
	"strconv"
	"time"

	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// Namespace is the key under which UsageHook attaches its Event to the
// lifecycle Context. SinkCollector (store side) and any pre-send reader
// (usage echo) read it back via lc.Collected(Namespace).
const Namespace = "usage"

// UsageHook is the usage producer: a lifecycle.Hook that builds the
// canonical per-request Event from the Context's identity/timing and the
// PostFlightEvent's outcome. Pure — it never touches the Context; the
// Registry attaches the returned *Event under Namespace. Storing happens
// later, in SinkCollector.
//
// Canonical-first: token counts + finish reason come from the response
// Summary the runner decoded once (lifecycle.Context.ResponseSummary), or
// from v1.ExtractSummary on the buffered body using the per-request
// Translator — no vendor-specific JSON/SSE branching at this layer.
type UsageHook struct {
	pricer   *Pricer
	instance string
}

// NewUsageHook constructs the usage producer. pricer may be nil (events
// stay unpriced); instanceID may be empty (no instance stamp).
func NewUsageHook(pricer *Pricer, instanceID string) *UsageHook {
	return &UsageHook{pricer: pricer, instance: instanceID}
}

func (*UsageHook) Name() string { return Namespace }

// Fill builds the Event. Always returns one (error rows are valid usage
// records), so every finalized request yields exactly one row.
func (h *UsageHook) Fill(lc *lifecycle.Context, ev *lifecycle.PostFlightEvent) (any, error) {
	out := buildEvent(lc, ev.Status, ev.ErrorKind, ev.ErrorMessage, ev.ResponseBody, h.pricer)
	out.Refusal = ev.Refusal
	stampInstance(out, h.instance)
	return out, nil
}

// ExtrasKeyInstance is the Extras key carrying the emitting relay's
// RELAY_INSTANCE_ID — relay-stamped provenance, so it lives in Extras, not
// the caller-owned Tags.
const ExtrasKeyInstance = "instance"

// ExtrasKeyClientRequestID carries the caller's own X-Request-ID. It is
// correlation only; RequestID is always relay-minted.
const ExtrasKeyClientRequestID = "client_request_id"

// ExtrasKeyServiceTier carries the service tier the upstream reported
// serving, the one the cost was priced at. Absent when the upstream names none.
const ExtrasKeyServiceTier = "service_tier"

// ExtrasKeyResponseShape carries the wire shape the upstream answered in,
// which is the shape a captured response body is stored in. Recorded for a
// captured request only, and absent when it is the request's own shape.
const ExtrasKeyResponseShape = "response_shape"

// ExtrasKeyWaitToolAdded is "true" when relay declared its own wait tool
// (polyfill.WaitTool) to the upstream, whose calls of it the caller never got:
// the captured response body still holds them. Recorded for a captured request
// only.
const ExtrasKeyWaitToolAdded = "wait_tool_added"

// stampInstance records which relay instance emitted the event. Stamped
// here rather than per runner so every source (pipeline/proxy/ws)
// carries it without each runner knowing the config.
func stampInstance(ev *Event, instance string) {
	if instance == "" {
		return
	}
	if ev.Extras == nil {
		ev.Extras = map[string]string{}
	}
	ev.Extras[ExtrasKeyInstance] = instance
}

// buildEvent assembles the canonical usage Event from the per-request
// Context plus this-request outcome (status/error/body). Used by the
// post-flight UsageHook (buffered path): it takes the Summary the runner
// recorded on the Context, decoding the body via v1.ExtractSummary only
// when none was. The streaming observer instead harvests the Summary
// incrementally and calls buildEventWithSummary — same Event, same
// Namespace, no retained body.
func buildEvent(lc *lifecycle.Context, status int, errKind, errMsg string, body []byte, pricer *Pricer) *Event {
	sum, ok := lc.ResponseSummary()
	if !ok && lc.Translator != nil && len(body) > 0 {
		if s, err := v1.ExtractSummary(lc.Translator, body); err == nil {
			sum = s
		}
	}
	return buildEventWithSummary(lc, status, errKind, errMsg, sum, pricer)
}

// buildEventWithSummary assembles the Event from an already-extracted
// Summary. Shared by buildEvent (buffered) and the streaming observer (which
// harvests the Summary frame-by-frame) so both land the identical Event
// regardless of stream vs buffered.
func buildEventWithSummary(lc *lifecycle.Context, status int, errKind, errMsg string, sum v1.Summary, pricer *Pricer) *Event {
	// A runner that passes a provider's error response through to the caller reports only the status. The body is not summarized into the message: a validation error can quote the request, and the usage log is not gated by the payload-logging opt-in.
	if errKind == "" && status >= 400 {
		errKind = usage.ErrorKindUpstream
		if errMsg == "" {
			errMsg = "upstream returned " + strconv.Itoa(status)
		}
	}
	out := Event{
		RequestID:      lc.RequestID,
		Source:         lc.Source,
		Timestamp:      lc.Timing.Start,
		Status:         status,
		DurationMs:     lc.Timing.End.Milliseconds(),
		Streamed:       lc.Streamed,
		Attempts:       lc.Attempts,
		ErrorKind:      errKind,
		ErrorMessage:   errMsg,
		RelayKeyHash:   lc.RelayKeyHash,
		PolicyID:       lc.PolicyID,
		ModelID:        lc.ModelID,
		RequestedModel: lc.RequestedModel,
		HostID:         lc.HostID,
		HostKeyID:      lc.HostKeyID,
		PoolID:         lc.PoolID,
		AccountID:      lc.AccountID,
		ViaAccountID:   lc.ViaAccountID,
		ProjectID:      lc.ProjectID,
		Project:        lc.ProjectName,
		TeamID:         lc.TeamID,
		Team:           lc.TeamName,
		PrincipalKind:  lc.PrincipalKind,
		PrincipalID:    lc.PrincipalID,
		Principal:      lc.PrincipalName,
		CredentialKind: lc.CredentialKind,
		CredentialID:   lc.CredentialID,
		LaneAccountID:  lc.LaneAccountID,
		Model:          lc.ModelName,
		Host:           lc.HostName,
		Policy:         lc.PolicyName,
		Provider:       lc.ProviderName,
		RelayKey:       lc.RelayKeyName,
		Pricing:        lc.PricingName,
		RequestShape:   lc.RequestShape,
	}
	if s := lc.Session; s != nil {
		out.SessionID, out.LastMessageID, out.Seq = s.ID, s.LastMessageID, s.Seq
		out.SessionParentID, out.SessionTitle, out.SessionMetadata = s.ParentID, s.Title, s.Metadata
	}
	if lc.RunningCalls != nil {
		out.RunningCalls = lc.RunningCalls()
	}
	if !lc.EventTime.IsZero() {
		out.Timestamp = lc.EventTime
	}
	if out.Timestamp.IsZero() {
		out.Timestamp = time.Now()
	}

	// Upstream-leg breakdown, microseconds from start. Present only when
	// the request actually reached upstream (Start mark stamped).
	if up := lc.Timing.Upstream; up.Start > 0 {
		out.Upstream = &UpstreamTiming{
			Start:         up.Start.Microseconds(),
			ResponseStart: up.ResponseStart.Microseconds(),
			ResponseEnd:   up.ResponseEnd.Microseconds(),
		}
	}

	// Reasoning span, microseconds from start. Present only when a
	// reasoning frame was observed on the canonical stream.
	if rz := lc.Timing.Reasoning; rz.Start > 0 {
		out.Reasoning = &ReasoningTiming{
			Start: rz.Start.Microseconds(),
			End:   rz.End.Microseconds(),
		}
	}

	out.Tokens = sum.Tokens
	out.FinishReason = string(sum.FinishReason)
	if lc.ClientResponseID != nil {
		sum.ResponseID = *lc.ClientResponseID
	}
	// An error body may carry an id of its own; it names no response.
	if status < 400 {
		out.SetResponseID(sum.ResponseID)
	}

	// Emit-time cost: priced only when a rate sheet was stamped AND tokens
	// matched its meters — anything else stays unpriced (CostNanos nil),
	// never a fabricated $0. The Pricing slug above is stamped regardless,
	// recording which sheet covered the route.
	if nanos, breakdown, ok := pricer.Price(lc.PricingID, out.Tokens, sum.ServiceTier); ok {
		out.CostNanos = &nanos
		out.CostBreakdown = breakdown
	}

	if len(lc.Metadata) > 0 {
		extras := make(map[string]string, len(lc.Metadata))
		for k, v := range lc.Metadata {
			if k == MetadataKeyRequestTags {
				continue // caller tags land on Event.Tags, not relay-stamped Extras
			}
			if str, ok := v.(string); ok {
				extras[k] = str
			}
		}
		if len(extras) > 0 {
			out.Extras = extras
		}
	}
	if sum.ServiceTier != "" {
		if out.Extras == nil {
			out.Extras = map[string]string{}
		}
		out.Extras[ExtrasKeyServiceTier] = sum.ServiceTier
	}

	if raw, ok := lc.Metadata[MetadataKeyRequestTags].(string); ok {
		if tags, ok := ParseTags(raw); ok {
			out.Tags = tags
		}
	}

	return &out
}
