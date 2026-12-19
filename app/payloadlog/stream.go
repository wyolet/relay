package payloadlog

import (
	"bytes"

	"github.com/wyolet/relay/pkg/lifecycle"
)

// StreamPayloadFactory is the streamed-path counterpart to PayloadHook.
// Its observer accumulates the raw upstream SSE frames and builds the
// Record at end-of-stream (the buffered hook is too late — it runs after
// the stream is written). When capture is disabled for the request it
// returns a no-op observer so non-logged streams never buffer.
type StreamPayloadFactory struct {
	c *Controller
}

// NewStreamPayloadFactory constructs the factory bound to the Controller.
func NewStreamPayloadFactory(c *Controller) *StreamPayloadFactory {
	return &StreamPayloadFactory{c: c}
}

func (*StreamPayloadFactory) Name() string { return Namespace }

func (f *StreamPayloadFactory) NewObserver(lc *lifecycle.Context) lifecycle.StreamObserver {
	if lc == nil || !lc.PayloadLog || !f.c.Enabled() {
		return noopObserver{}
	}
	return &streamPayloadObserver{lc: lc, max: f.c.MaxBytes()}
}

// streamPayloadObserver accumulates upstream frames for one opted-in
// streamed request. A streamed response that began is a success (200).
type streamPayloadObserver struct {
	lc  *lifecycle.Context
	max int
	buf bytes.Buffer
}

// Keep one byte beyond the limit so buildRecord can distinguish a body
// ending exactly at the cap from one followed by another frame.
func (o *streamPayloadObserver) Observe(frame []byte) {
	if o.max > 0 && o.buf.Len() > o.max {
		return
	}
	for _, part := range [][]byte{frame, []byte("\n\n")} {
		if o.max > 0 && len(part) > o.max-o.buf.Len() {
			o.buf.Write(part[:o.max-o.buf.Len()+1])
			return
		}
		o.buf.Write(part)
	}
}

func (o *streamPayloadObserver) Result() (any, error) {
	return buildRecord(o.lc, o.buf.Bytes(), o.max), nil
}

// noopObserver is returned for non-opted-in streams: it ignores frames
// and attaches nothing, so the collector skips the request.
type noopObserver struct{}

func (noopObserver) Observe([]byte)       {}
func (noopObserver) Result() (any, error) { return nil, nil }
