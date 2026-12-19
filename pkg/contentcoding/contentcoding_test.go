package contentcoding

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

var plain = []byte(`{"usage":{"input_tokens":8,"output_tokens":16}}`)

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zstded(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDecode_PerCoding(t *testing.T) {
	var zlibBuf bytes.Buffer
	zw := zlib.NewWriter(&zlibBuf)
	_, _ = zw.Write(plain)
	_ = zw.Close()

	var rawFlateBuf bytes.Buffer
	fw, _ := flate.NewWriter(&rawFlateBuf, flate.DefaultCompression)
	_, _ = fw.Write(plain)
	_ = fw.Close()

	var brBuf bytes.Buffer
	bw := brotli.NewWriter(&brBuf)
	_, _ = bw.Write(plain)
	_ = bw.Close()

	cases := []struct {
		name     string
		body     []byte
		encoding string
	}{
		{"gzip", gzipped(t, plain), "gzip"},
		{"x-gzip", gzipped(t, plain), "x-gzip"},
		{"gzip uppercase", gzipped(t, plain), "GZIP"},
		{"deflate zlib-wrapped", zlibBuf.Bytes(), "deflate"},
		{"deflate raw", rawFlateBuf.Bytes(), "deflate"},
		{"br", brBuf.Bytes(), "br"},
		{"zstd", zstded(t, plain), "zstd"},
		{"chain", zstded(t, gzipped(t, plain)), "gzip, zstd"},
		{"identity", plain, "identity"},
		{"empty encoding plain body", plain, ""},
		{"sniffed gzip no header", gzipped(t, plain), ""},
		{"sniffed zstd no header", zstded(t, plain), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			o := NewObserver(&dst, tc.encoding)
			for i := range tc.body {
				if n, err := o.Write(tc.body[i : i+1]); n != 1 || err != nil {
					t.Fatalf("wire write %d: %d, %v", i, n, err)
				}
			}
			if err := o.Close(); err != nil || !bytes.Equal(dst.Bytes(), plain) {
				t.Fatalf("stream: %q, %v", dst.Bytes(), err)
			}
			got, err := Decode(tc.body, tc.encoding)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("Decode: got %q, want %q", got, plain)
			}
		})
	}
}

func TestDecode_CommaChainAppliedInReverse(t *testing.T) {
	// "gzip, zstd" means gzip applied first, zstd second → undo zstd, then gzip.
	body := zstded(t, gzipped(t, plain))
	got, err := Decode(body, "gzip, zstd")
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("Decode: got %q, want %q", got, plain)
	}
}

func TestDecode_Errors(t *testing.T) {
	if _, err := Decode(plain, "compress"); err == nil {
		t.Fatal("unsupported coding: want error")
	}
	if _, err := Decode([]byte("\x1f\x8bnot really gzip"), "gzip"); err == nil {
		t.Fatal("corrupt gzip: want error")
	}
}

type chunks chan string

func (c chunks) Write(p []byte) (int, error) { c <- string(p); return len(p), nil }

func TestObserverBeforeClose(t *testing.T) {
	dst := make(chunks, 1)
	o := NewObserver(dst, "gzip")
	gz := gzip.NewWriter(o)
	_, _ = gz.Write(plain)
	if err := gz.Flush(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-dst:
		if got != string(plain) {
			t.Errorf("got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("no decoded bytes before close")
	}
	// A client disconnect leaves the gzip footer unread.
	if err := o.Close(); err == nil {
		t.Error("missing truncation error")
	}
}

func TestObserverFailuresStayOffWire(t *testing.T) {
	for _, enc := range []string{"gzip", "br", "zstd", "deflate", "unknown", "gzip,gzip,gzip,gzip,gzip"} {
		var dst bytes.Buffer
		o := NewObserver(&dst, enc)
		for range 3 {
			if n, err := o.Write(plain); n != len(plain) || err != nil {
				t.Fatalf("%s: wire write %d, %v", enc, n, err)
			}
		}
		if err := o.Close(); err == nil {
			t.Errorf("%s: expected decode error", enc)
		}
	}
}
