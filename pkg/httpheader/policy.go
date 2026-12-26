// Package httpheader holds the header sets applied at relay's HTTP edges: what is stripped from inbound requests before forwarding, what is removed from upstream responses, and what an upstream failure may carry onto the error relay writes.
package httpheader

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var (
	reIP = regexp.MustCompile(`\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(:\d+)?`)
	// Full eight-group form or any "::" compression; a clock time like 12:30:45 matches neither.
	reIPv6 = regexp.MustCompile(`(?i)(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}|[0-9a-f]{0,4}(?::[0-9a-f]{1,4})*::`)
	reURL  = regexp.MustCompile(`https?://[^\s]+`)
)

// Relay-internal control headers. Read at the inference edge by the
// mode classifier; never forwarded upstream. Spelled in canonical form
// so Header.Get/Set/Del skip re-canonicalizing into a fresh string.
const (
	HeaderRelayAPIKey   = "X-Wr-Api-Key"
	HeaderProxyMode     = "X-Wr-Proxy-Mode"
	HeaderUpstreamHost  = "X-Wr-Upstream-Host"
	ProxyModeValueProxy = "Proxy"

	// HeaderUsage opts the caller into an inline relay_usage block on the
	// response ("full"). Relay-internal; stripped from the upstream
	// request by the X-WR-* denylist.
	HeaderUsage    = "X-Wr-Usage"
	UsageValueFull = "full"

	// HeaderEventTime overrides the usage Event timestamp (RFC3339).
	// Honored only under RELAY_DEV_TRUST_EVENT_TIME=1 — dev/replay
	// tooling. Stripped from the upstream request by the X-WR-* denylist.
	HeaderEventTime = "X-Wr-Event-Time"

	// HeaderRequestTags carries caller-supplied observability tags as a
	// flat JSON object (string→string). Validated post-flight and landed
	// on the usage Event's tags field. Stripped from the upstream request
	// by the X-WR-* denylist.
	HeaderRequestTags = "X-Wr-Request-Tags"

	// HeaderClient names the calling client profile (e.g. "claude-code")
	// explicitly, ahead of path-prefix and User-Agent detection. Stripped
	// from the upstream request by the X-WR-* denylist.
	HeaderClient = "X-Wr-Client"

	// HeaderAccount names the account (id or name) a request runs in and is charged to, instead of the credential's default. Stripped from the upstream request by the X-WR-* denylist.
	HeaderAccount = "X-Wr-Account"

	// HeaderSession names the session a request belongs to, ahead of the client's own session header; HeaderParentSession names the session that one was started from and counts only beside it. Stripped from the upstream request by the X-WR-* denylist.
	HeaderSession       = "X-Wr-Session"
	HeaderParentSession = "X-Wr-Parent-Session"

	// HeaderWarnings is a response header carrying non-fatal request
	// adjustments the relay made (e.g. params stripped because the routed
	// model declares them unsupported) so drops are surfaced, never silent.
	HeaderWarnings = "X-Wr-Warnings"

	// HeaderTokenCount is a response header naming how an input-token count was arrived at: "exact" from the upstream's own counter, "calibrated" from the ratio relay measured on this session's or model's traffic, "estimated" from bytes alone. A caller that cares about precision can tell the three apart.
	HeaderTokenCount = "X-Wr-Token-Count"

	// HeaderContentCapture is the OTLP receiver's response header saying whether it stores the message content of this credential's calls, so a reporting client neither withholds what a policy wants nor uploads what relay drops.
	HeaderContentCapture = "X-Wr-Content-Capture"
	ContentCaptureStore  = "store"  // the governing policy stores content
	ContentCaptureDrop   = "drop"   // the governing policy or an operator switch does not
	ContentCaptureClient = "client" // no policy governs; the client's opt-in decides

	// HeaderShouldRetry tells the caller whether retrying this exact request can succeed. Some SDKs trust it over their own status heuristics, so relay emits it on every error it writes rather than leaving a forwarded upstream error as the only response that carries one.
	HeaderShouldRetry = "X-Should-Retry"
)

// UpstreamErrorAllowlist is the set copied from a failed upstream response onto the error relay writes in its place: backoff timing, quota counters, the provider's request id for support tickets, and the content type describing the forwarded bytes. Deliberately narrow — Content-Length would misdescribe what relay writes, Set-Cookie and hop-by-hop headers leak provider transport state into a relay response.
var UpstreamErrorAllowlist = []string{
	"Retry-After",
	HeaderShouldRetry,
	"X-Request-Id",
	"Content-Type",
	// Per-vendor rate-limit families: Anthropic's unified counters and the x-ratelimit-* convention OpenAI and its compatibles emit.
	"Anthropic-Ratelimit-*",
	"X-Ratelimit-*",
}

// SafeUpstreamError returns a user-safe error message for an upstream failure,
// redacting URLs, IP addresses, and other internal details.
// providerName is the public provider identifier (e.g. "openai").
func SafeUpstreamError(providerName string, err error) string {
	msg := err.Error()
	if reURL.MatchString(msg) || reIP.MatchString(msg) || reIPv6.MatchString(msg) {
		return providerName + ": upstream connection failed"
	}
	return providerName + ": " + msg
}

// UnquotedError is err's text for a stored record. net/http quotes an answer it cannot parse in the error it returns, and such an answer can hold the request's text, so a failed upstream call's cause is cut at its first quote.
func UnquotedError(err error) string {
	msg := err.Error()
	call, ok := errors.AsType[*url.Error](err)
	if !ok {
		return msg
	}
	cause := call.Err.Error()
	before, _, quoted := strings.Cut(cause, `"`)
	if !quoted {
		return msg
	}
	return strings.Replace(msg, cause, strings.TrimSpace(before), 1)
}

// HopByHop is the canonical RFC 7230 hop-by-hop header set.
var HopByHop = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer", // "trailers" is a TE value, not a header (RFC 7230 errata 4522)
	"Transfer-Encoding",
	"Upgrade",
}

// StripDenylist is the negative strip set applied at the inference edge
// after the mode classifier has captured the relay-internal headers it
// needs. Everything else passes through to upstream — the relay does
// not police which vendor-specific headers callers send.
//
// Authorization is denylisted at the edge for both modes:
//   - Normal mode: relay-key value, consumed by auth; adapter injects
//     the upstream key on the outbound request.
//   - Proxy mode: caller's upstream key, captured by the classifier;
//     the proxy forwarder re-attaches it on the outbound request.
//
// Either way, ctx is the source of truth post-strip; nothing reads the
// raw inbound Authorization downstream.
//
// Matching is case-insensitive. Trailing "*" is a prefix match.
var StripDenylist = []string{
	"Authorization",
	"X-Api-Key", // Anthropic-SDK convention also carries the relay key here
	"Cookie",
	"X-WR-*",
}

// Strip removes relay-internal control headers and hop-by-hop headers
// from h. Applied once at the inference edge, after the mode classifier
// has captured what it needs into ctx. Returns the same map for chaining.
func Strip(h http.Header) http.Header {
	// RFC 7230: remove headers named in Connection value.
	for _, conn := range h["Connection"] {
		for _, tok := range strings.Split(conn, ",") {
			h.Del(strings.TrimSpace(tok))
		}
	}
	for _, name := range HopByHop {
		h.Del(name)
	}
	for name := range h {
		if Match(name, StripDenylist) {
			h.Del(name)
		}
	}
	return h
}

// SanitizeUpstreamResponse strips hop-by-hop headers from the
// upstream response before they are propagated back to the caller.
// Modifies h in place. Returns the same map.
func SanitizeUpstreamResponse(h http.Header) http.Header {
	for _, conn := range h["Connection"] {
		for _, tok := range strings.Split(conn, ",") {
			h.Del(strings.TrimSpace(tok))
		}
	}
	for _, name := range HopByHop {
		h.Del(name)
	}
	return h
}

// Match reports whether name matches any pattern in patterns,
// case-insensitively. Patterns may be exact (e.g., "Authorization")
// or prefix-style with a trailing "*" (e.g., "X-WR-*").
func Match(name string, patterns []string) bool {
	for _, p := range patterns {
		if prefix, ok := strings.CutSuffix(p, "*"); ok {
			if len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
				return true
			}
		} else if strings.EqualFold(name, p) {
			return true
		}
	}
	return false
}
