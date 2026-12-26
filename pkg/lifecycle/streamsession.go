package lifecycle

import (
	"bytes"
	"log/slog"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// NewStreamSession builds a fresh observer per registered factory for one
// streamed request. Returns nil when no factories are registered (the
// caller skips driving a session). Feed each upstream frame to Observe,
// then call Finish at end-of-stream.
func (r *Registry) NewStreamSession(lc *Context) *StreamSession {
	r.mu.RLock()
	facs := r.streamFactories
	r.mu.RUnlock()
	if len(facs) == 0 || lc == nil {
		return nil
	}
	obs := make([]namedObserver, 0, len(facs))
	for _, f := range facs {
		obs = append(obs, namedObserver{name: f.Name(), o: f.NewObserver(lc)})
	}
	return &StreamSession{lc: lc, obs: obs, summ: v1.NewStreamSummarizer(lc.Translator)}
}

// StreamSession drives the per-request stream observers for one streamed
// response. Not safe for concurrent use — one stream, one goroutine.
//
// Frames reach the session one of two ways, never both for the same request:
// callers with a frame boundary already in hand call Observe; the runner
// tees the raw upstream body into the session as an io.Writer (Write), which
// reframes on the SSE blank-line separator and Observes each frame. Either
// way the session runs the request's single StreamSummarizer alongside the
// observers; its Summary feeds both the rate-limit commit and usage.
type StreamSession struct {
	lc   *Context
	obs  []namedObserver
	summ *v1.StreamSummarizer

	// buf accumulates tee'd bytes (Write path) until a full SSE frame
	// (blank-line terminated) can be split off. Holds at most one partial
	// frame — this is the bounded state that replaces the old full-stream
	// tee buffer.
	buf      []byte
	finished bool
	frames   int

	// An interrupted stream can report cumulative usage before emitting a
	// completion. Keep only those counters when the runner opts in.
	Fallback TokenExtractor
	partial  map[string]int64
}

// maxPartialFrameBytes bounds the tee reframing buffer. A well-formed SSE
// stream keeps it at one partial frame, but the bound must hold for inputs
// that never produce a separator — a JSON error body on a streamed request,
// an SSE dialect we failed to detect, a hostile upstream. On overflow the
// buffer is fed as a best-effort frame (the translator either parses or
// rejects it) and reset, so memory stays bounded no matter what arrives.
const maxPartialFrameBytes = 1 << 20

// Write is the io.Writer the runner tees the raw upstream body into. It
// reframes the byte stream on the SSE blank-line separator (any of the
// spec-legal CRLF, LF and CR line endings) and feeds each complete frame to
// the observers + summarizer, retaining only the trailing partial frame
// (bounded by maxPartialFrameBytes). Frames are normalized to LF before
// feeding so downstream parsing sees one dialect.
// Never errors (always reports len(p) consumed).
func (s *StreamSession) Write(p []byte) (int, error) {
	if s == nil {
		return len(p), nil
	}
	s.buf = append(s.buf, p...)
	for {
		n, frame, _ := v1.SplitSSEFrames(s.buf, false)
		if n == 0 {
			break
		}
		if len(bytes.TrimSpace(frame)) > 0 {
			s.feed(v1.NormalizeSSELineEnds(frame))
		}
		s.buf = s.buf[n:]
	}
	if len(s.buf) > maxPartialFrameBytes {
		s.feed(v1.NormalizeSSELineEnds(s.buf))
		s.buf = nil
	}
	return len(p), nil
}

// feed hands one raw upstream SSE frame (separator stripped) to every
// observer and the summarizer.
func (s *StreamSession) feed(frame []byte) {
	s.frames++
	s.observeSummary(frame)
	for _, no := range s.obs {
		func() {
			defer recoverLifecycle(s.lc, "stream observer Observe")
			no.o.Observe(frame)
		}()
	}
}

func (s *StreamSession) observeSummary(frame []byte) {
	defer recoverLifecycle(s.lc, "stream summary")
	s.summ.Observe(frame)
	if s.Fallback != nil && bytes.Contains(frame, []byte(`"usage`)) {
		for k, n := range s.Fallback.ExtractTokens(frame) {
			if s.partial == nil {
				s.partial = make(map[string]int64)
			}
			s.partial[k] = max(s.partial[k], n)
		}
	}
}

type namedObserver struct {
	name string
	o    StreamObserver
}

// Observe feeds one upstream frame (separator stripped) to every observer
// and the summarizer. Nil-safe so callers can hold a nil *StreamSession (no
// factories) and call unconditionally. Callers using the Write (tee) path
// must NOT also call Observe — that would double-count frames.
func (s *StreamSession) Observe(frame []byte) {
	if s == nil {
		return
	}
	s.feed(frame)
}

// Frames reports how many frames the session has been fed. Nil-safe.
func (s *StreamSession) Frames() int {
	if s == nil {
		return 0
	}
	return s.frames
}

// ResponseID is the response id in the frames fed so far, empty for none. Nil-safe.
func (s *StreamSession) ResponseID() string {
	if s == nil {
		return ""
	}
	return s.summ.Summary().ResponseID
}

// Finish closes the session: any buffered partial frame is flushed, the
// summarizer's Summary is stashed on the Context (before observers' Result
// runs, so they read it) along with the rate-limit tokens, each observer's
// Result is attached under its name (the Registry is still the sole writer),
// and the request is marked filled so the post-flight Finalize reuses the
// same collection instead of re-producing it. Idempotent — the echo
// response-writer Finishes early to splice usage, then the runner's
// post-flight Finishes again (a no-op). Nil-safe.
func (s *StreamSession) Finish() {
	if s == nil || s.lc == nil || s.finished {
		return
	}
	s.finished = true
	if len(bytes.TrimSpace(s.buf)) > 0 {
		s.feed(v1.NormalizeSSELineEnds(s.buf))
	}
	s.buf = nil
	sum := s.summ.Summary()
	if len(sum.Tokens) == 0 && len(s.partial) > 0 {
		sum.Tokens = s.partial
	}
	s.lc.setStreamSummary(sum)
	for _, no := range s.obs {
		v := safeResult(no, s.lc)
		if v != nil {
			s.lc.attach(no.name, v)
		}
	}
	s.lc.setStreamTokens(map[string]int64(sum.Tokens))
	s.lc.filled = true
}

func safeResult(no namedObserver, lc *Context) (out any) {
	defer func() {
		if v := recover(); v != nil {
			slog.Error("lifecycle: stream observer Result panic recovered",
				"observer", no.name, "request_id", lc.RequestID, "panic", v)
			out = nil
		}
	}()
	v, err := no.o.Result()
	if err != nil {
		slog.Warn("lifecycle: stream observer Result error",
			"observer", no.name, "request_id", lc.RequestID, "err", err)
		return nil
	}
	return v
}
