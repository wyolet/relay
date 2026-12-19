package inference

import (
	"io"
	"net/http"
	"sync"
)

// copyResponseBufPool recycles the per-request 32 KB copy buffer. The buffer
// never escapes copyResponse (bytes are written straight to the caller and not
// retained), so it is safe to pool — unlike the pipeline's non-streamed tee
// buffer, which escapes into the post-flight goroutine.
var copyResponseBufPool = sync.Pool{
	New: func() any { b := make([]byte, 32*1024); return &b },
}

// scannerBufPool recycles the 64 KB initial buffer for streamCanonical's
// bufio.Scanner. Frame bytes are copied out of the scanner before the buffer
// is returned, so nothing aliases it after reuse. If a single frame exceeds
// 64 KB the scanner allocates its own larger buffer (up to the 1 MB cap) and
// abandons this one — we still recycle the original 64 KB slice.
var scannerBufPool = sync.Pool{
	New: func() any { b := make([]byte, 64*1024); return &b },
}

// copyResponse flushes each chunk and distinguishes upstream read errors
// from downstream write errors for both proxy and native responses.
func copyResponse(dst io.Writer, src io.Reader) (int64, string, error) {
	flusher, _ := dst.(http.Flusher)
	bufp := copyResponseBufPool.Get().(*[]byte)
	defer copyResponseBufPool.Put(bufp)
	buf := *bufp
	var written int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			written += int64(wn)
			if flusher != nil {
				flusher.Flush()
			}
			if werr != nil {
				return written, "write_response", werr
			}
			if wn < n {
				return written, "write_response", io.ErrShortWrite
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return written, "", nil
			}
			return written, "read_response", rerr
		}
	}
}
