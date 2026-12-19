// Package contentcoding decodes HTTP entity bodies by their
// Content-Encoding. One concern: turning the compressed bytes a
// transparent forwarder captured into the plaintext every post-flight
// consumer (usage extraction, payload capture) needs.
//
// The pipeline runner never needs this — it strips the caller's
// Accept-Encoding so Go's transport hands it decompressed bodies. The
// proxy runner forwards Accept-Encoding verbatim (transparency is its
// contract), so its tee'd copy arrives however the upstream compressed
// it. Streams decode incrementally on the observation side only.
//
// Deliberately server-side (pkg/, not sdk/): brotli and zstd pull in
// third-party decoders the vendorable SDK must not carry. The SDK's
// extractors keep their stdlib gzip sniff for standalone use; server
// runners decode here first so the extractor input is already plain.
package contentcoding

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// maxDecodedBytes bounds a single decoded body. A hostile or broken
// upstream could otherwise expand a small captured body into gigabytes
// (zip-bomb) inside the post-flight goroutine.
const maxDecodedBytes = 512 << 20

// Decode returns body decoded per encoding (a Content-Encoding header
// value; comma-separated codings are applied in reverse order, per RFC
// 9110). An empty or identity encoding falls back to magic-byte
// sniffing for gzip/zstd — a forwarder that lost the header still gets
// its capture decoded. Unknown codings and corrupt data return an
// error; callers keep the raw bytes in that case.
func Decode(body []byte, encoding string) ([]byte, error) {
	codings := parseCodings(encoding)
	if len(codings) == 0 {
		if c := sniff(body); c != "" {
			codings = []string{c}
		} else {
			return body, nil
		}
	}
	var err error
	for i := len(codings) - 1; i >= 0; i-- {
		body, err = decodeOne(body, codings[i])
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func parseCodings(encoding string) []string {
	var out []string
	for _, c := range strings.Split(encoding, ",") {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" || c == "identity" {
			continue
		}
		out = append(out, c)
	}
	return out
}

func sniff(body []byte) string {
	switch {
	case len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b:
		return "gzip"
	case len(body) >= 4 && body[0] == 0x28 && body[1] == 0xb5 && body[2] == 0x2f && body[3] == 0xfd:
		return "zstd"
	}
	return ""
}

func decodeOne(body []byte, coding string) ([]byte, error) {
	r, err := decoder(bytes.NewReader(body), coding)
	if err != nil {
		return nil, fmt.Errorf("contentcoding: %s: %w", coding, err)
	}
	defer r.Close()
	return readAll(r, coding)
}

func decoder(src io.Reader, coding string) (io.ReadCloser, error) {
	switch coding {
	case "gzip", "x-gzip":
		return gzip.NewReader(src)
	case "deflate":
		// Peek before consuming: raw deflate senders omit the RFC 1950 header.
		br := bufio.NewReader(src)
		h, err := br.Peek(2)
		if err == nil && h[0]&15 == 8 && h[0]>>4 <= 7 && (int(h[0])<<8|int(h[1]))%31 == 0 {
			return zlib.NewReader(br)
		}
		return flate.NewReader(br), nil
	case "br":
		return io.NopCloser(brotli.NewReader(src)), nil
	case "zstd":
		zr, err := zstd.NewReader(src, zstd.WithDecoderMaxMemory(maxDecodedBytes), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		return zr.IOReadCloser(), nil
	default:
		return nil, fmt.Errorf("contentcoding: unsupported coding %q", coding)
	}
}

func readAll(r io.Reader, coding string) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, maxDecodedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("contentcoding: %s: %w", coding, err)
	}
	if len(out) > maxDecodedBytes {
		return nil, fmt.Errorf("contentcoding: %s: decoded body exceeds %d bytes", coding, maxDecodedBytes)
	}
	return out, nil
}
