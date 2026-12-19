package contentcoding

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// Observer accepts wire bytes from a tee. Write always succeeds so a bad
// encoding cannot break forwarding. Close joins the decoder and reports
// observation errors. Only encoded streams need a pipe and a worker.
type Observer struct {
	dst      io.Writer
	encoding string
	started  bool
	pipe     *io.PipeWriter
	done     chan struct{}
	err      error
}

func NewObserver(dst io.Writer, encoding string) *Observer {
	return &Observer{dst: dst, encoding: encoding}
}

func (o *Observer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !o.started {
		o.started = true
		// A lost header can still be sniffed, even across one-byte reads.
		if (o.encoding != "" && !strings.EqualFold(o.encoding, "identity")) || p[0] == 0x1f || p[0] == 0x28 {
			r, w := io.Pipe()
			o.pipe = w
			o.done = make(chan struct{})
			go func() {
				defer close(o.done)
				defer r.Close()
				o.err = decodeStream(o.dst, r, o.encoding)
			}()
		}
	}
	if o.pipe != nil {
		_, _ = o.pipe.Write(p)
	} else {
		_, _ = o.dst.Write(p)
	}
	return len(p), nil
}

func (o *Observer) Close() error {
	if o.pipe == nil {
		return nil
	}
	_ = o.pipe.Close()
	<-o.done
	return o.err
}

func decodeStream(dst io.Writer, src io.Reader, encoding string) (err error) {
	// A panic on the worker has no HTTP handler recovery boundary.
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("contentcoding: stream observer panic: %v", v)
		}
	}()

	codings := parseCodings(encoding)
	if len(codings) == 0 {
		br := bufio.NewReader(src)
		h, _ := br.Peek(4)
		if c := sniff(h); c != "" {
			codings = []string{c}
		}
		src = br
	}
	// Each live coding retains its own decoder window.
	if len(codings) > 4 {
		return fmt.Errorf("contentcoding: too many stacked encodings")
	}
	for i := len(codings) - 1; i >= 0; i-- {
		r, err := decoder(src, codings[i])
		if err != nil {
			return err
		}
		defer r.Close()
		src = r
	}
	n, err := io.Copy(dst, io.LimitReader(src, maxDecodedBytes+1))
	if n > maxDecodedBytes {
		return fmt.Errorf("contentcoding: decoded stream exceeds %d bytes", maxDecodedBytes)
	}
	return err
}
