package inference

import (
	"context"
	"io"
	"net/http"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// receivedIDWriter writes a response to the client and keeps the first response id the client received. Relay goes on reading a response its client has left, so an id relay has read is not always one the client has.
type receivedIDWriter struct {
	w   io.Writer
	ctx context.Context
	// readID returns the response id known once p is written, "" for none. Nil when none can be known before the response ends.
	readID func(p []byte) string

	id string
	// received: the client got a write. cutOff: it missed one.
	received, cutOff bool
}

func (r *receivedIDWriter) Write(p []byte) (int, error) {
	// Checked before the write: a client may leave as soon as it has the last byte.
	gone := r.ctx.Err() != nil
	n, err := r.w.Write(p)
	switch {
	case gone || err != nil || n < len(p):
		r.cutOff = true
	case !r.cutOff:
		r.received = true
		if r.id == "" && r.readID != nil {
			r.id = r.readID(p)
		}
	}
	return n, err
}

func (r *receivedIDWriter) Flush() {
	if f, ok := r.w.(http.Flusher); ok {
		f.Flush()
	}
}

// wireResponseID reads the response id out of a stream in tr's shape, nil when tr cannot.
func wireResponseID(tr v1.Translator) func([]byte) string {
	if reader, ok := tr.(v1.StreamResponseID); ok {
		return reader.StreamResponseID
	}
	return nil
}
