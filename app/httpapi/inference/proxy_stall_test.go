package inference

// Forwards that stop moving, over HTTP/1 and HTTP/2 upstreams: each must end within a few idle periods, its handler returning and leaving no goroutine behind. They run in synctest bubbles over an in-memory network, so time passes only once every goroutine is blocked and a slow machine changes neither the order of events nor how long they take.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// connBuffer is what an in-memory connection holds of the bytes its reader has not taken; the writer waits past it, as on a full TCP window.
const connBuffer = 4 << 10

// memoryDialer starts srv on its in-memory network, its connections holding at most connBuffer unread, and returns the dial to it.
func memoryDialer(srv *httptest.Server) func() (net.Conn, error) {
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		c.(interface{ SetReadBufferSize(int) }).SetReadBufferSize(connBuffer)
		return ctx
	}
	tr := srv.Client().Transport.(*http.Transport)
	return func() (net.Conn, error) { return tr.DialContext(context.Background(), "tcp", "example.com:80") }
}

// failingConn fails every write once armed.
type failingConn struct {
	net.Conn
	armed *atomic.Bool
}

func (c failingConn) Write(p []byte) (int, error) {
	if c.armed.Load() {
		return 0, errors.New("injected write failure")
	}
	return c.Conn.Write(p)
}

// memoryUpstream serves h over HTTP/1, or over HTTP/2 without TLS, and returns a transport to it whose writes fail once armed is set.
func memoryUpstream(t *testing.T, h2 bool, h http.HandlerFunc) (tr *http.Transport, armed *atomic.Bool) {
	t.Helper()
	srv := httptest.NewTestServer(t, h)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!h2)
	protocols.SetUnencryptedHTTP2(h2)
	srv.Config.Protocols = protocols
	dial := memoryDialer(srv)
	armed = new(atomic.Bool)
	tr = &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) {
		c, err := dial()
		if err != nil {
			return nil, err
		}
		return failingConn{c, armed}, nil
	}}
	t.Cleanup(tr.CloseIdleConnections)
	return tr, armed
}

const memoryUpstreamURL = "http://example.com"

// blockingUpstream holds every request until the test ends, never reading its body, answering first when answer is set. The release is registered after the server's own cleanup, so it runs first and the server's Close does not wait on a held handler.
func blockingUpstream(t *testing.T, h2, answer bool) http.RoundTripper {
	t.Helper()
	release := make(chan struct{})
	tr, _ := memoryUpstream(t, h2, func(w http.ResponseWriter, _ *http.Request) {
		if answer {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
		}
		<-release
	})
	t.Cleanup(func() { close(release) })
	return tr
}

// streamingUpstream answers 200 at once and sends an event every 20 ms until the test ends or the request goes away, never reading the request body.
func streamingUpstream(t *testing.T, h2 bool) http.RoundTripper {
	t.Helper()
	release := make(chan struct{})
	tr, _ := memoryUpstream(t, h2, func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for {
			if _, err := w.Write([]byte("data: {}\n\n")); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-release:
				return
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	t.Cleanup(func() { close(release) })
	return tr
}

// readingUpstream reads the whole body and then answers.
func readingUpstream(t *testing.T, h2 bool) http.RoundTripper {
	t.Helper()
	tr, _ := memoryUpstream(t, h2, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	})
	return tr
}

// forwardGoroutines lists the goroutines still in a forward: the handler, its watch, a transport writer parked on flow control, a read of the client.
func forwardGoroutines() []string {
	var buf bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&buf, 2)
	var left []string
	for _, g := range bytes.Split(buf.Bytes(), []byte("\n\n")) {
		for _, mark := range []string{"inference.handleProxy", "inference.watchForward", "awaitFlowControl", "(*scannedBody)"} {
			if bytes.Contains(g, []byte(mark)) {
				left = append(left, string(g))
				break
			}
		}
	}
	return left
}

func TestProxyEdge_StalledForwardsEnd(t *testing.T) {
	const idle = 200 * time.Millisecond
	large := proxyTestBody("test-model", 4<<20, false)
	cases := []struct {
		name     string
		upstream func(t *testing.T) http.RoundTripper
		body     []byte
		// leave is when the client gives up and closes its connection; 0 = it waits for the answer.
		leave  time.Duration
		status int // 0 = any outcome
	}{
		{name: "h2, header write fails", status: http.StatusBadGateway, body: proxyTestBody("test-model", 1<<10, false), upstream: func(t *testing.T) http.RoundTripper {
			tr, armed := memoryUpstream(t, true, func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) })
			// A warm connection makes the next request's first write the HEADERS frame.
			res, err := (&http.Client{Transport: tr}).Get(memoryUpstreamURL)
			if err != nil || res.ProtoMajor != 2 {
				t.Fatalf("warm-up: %v %v", res, err)
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			armed.Store(true)
			return tr
		}},
		{name: "h2, early 200 then no window", body: large, upstream: func(t *testing.T) http.RoundTripper { return blockingUpstream(t, true, true) }},
		{name: "h2, silent upstream", status: http.StatusBadGateway, body: large, upstream: func(t *testing.T) http.RoundTripper { return blockingUpstream(t, true, false) }},
		{name: "h1, silent upstream", status: http.StatusBadGateway, body: large, upstream: func(t *testing.T) http.RoundTripper { return blockingUpstream(t, false, false) }},
		{name: "h1, silent upstream, client gone mid-upload", leave: 300 * time.Millisecond, body: large, upstream: func(t *testing.T) http.RoundTripper { return blockingUpstream(t, false, false) }},
		{name: "h2, silent upstream, client gone mid-upload", leave: 300 * time.Millisecond, body: large, upstream: func(t *testing.T) http.RoundTripper { return blockingUpstream(t, true, false) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := proxyEdge(t, memoryUpstreamURL, edgeOptions{idle: idle, transport: tc.upstream(t), memory: true})
				conn, br := e.post(t, len(tc.body))
				start := time.Now()
				go func() { _, _ = conn.Write(tc.body) }()
				if tc.leave > 0 {
					time.Sleep(tc.leave)
					_ = conn.Close()
				} else if res, err := http.ReadResponse(br, nil); err == nil {
					_, _ = io.Copy(io.Discard, res.Body)
					if tc.status != 0 && res.StatusCode != tc.status {
						t.Fatalf("status %d, want %d", res.StatusCode, tc.status)
					}
				} else if tc.status != 0 {
					t.Fatalf("no answer: %v", err)
				}
				assertForwardEnded(t, e, start, 4*idle)
			})
		})
	}
}

// assertForwardEnded wants the handler back within limit of start and no forward goroutine left behind.
func assertForwardEnded(t *testing.T, e edge, start time.Time, limit time.Duration) {
	t.Helper()
	select {
	case <-e.returned:
		if took := time.Since(start); took > limit {
			t.Fatalf("the handler took %v, want at most %v", took, limit)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the handler never returned:\n%s", forwardGoroutines())
	}
	synctest.Wait()
	if left := forwardGoroutines(); len(left) > 0 {
		t.Fatalf("forward goroutines left behind:\n%s", left)
	}
}

// An upstream that answers 200 and keeps streaming while it stops reading the body: the stall ends the stream from the watch's goroutine while the handler still copies it, the caller sees a broken response rather than a clean 200, the request is recorded as the stall, and the upstream having answered, its charge is kept. Meaningful under -race.
func TestProxyEdge_StallMidStream(t *testing.T) {
	const idle = 200 * time.Millisecond
	for _, tc := range []struct {
		name string
		h2   bool
	}{{"h1", false}, {"h2", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := proxyEdge(t, memoryUpstreamURL, edgeOptions{idle: idle, transport: streamingUpstream(t, tc.h2), memory: true})
				body := proxyTestBody("test-model", 4<<20, false)
				before := postFlightsDone(t)
				conn, br := e.post(t, len(body))
				start := time.Now()
				go func() { _, _ = conn.Write(body) }()
				res, err := http.ReadResponse(br, nil)
				if err != nil || res.StatusCode != http.StatusOK {
					t.Fatalf("answer: %v %v", res, err)
				}
				if _, err := io.ReadAll(res.Body); err == nil {
					t.Fatal("a stream the stall cut read as a complete response")
				}
				if s := awaitPostFlight(t, e.seen); s.errorKind != "upstream_stalled" {
					t.Fatalf("recorded as %q, want upstream_stalled", s.errorKind)
				}
				assertChargeKept(t, e.store, before)
				assertForwardEnded(t, e, start, 4*idle)
			})
		})
	}
}

// slowConnect is a transport that reaches the upstream only after wait.
type slowConnect struct {
	http.RoundTripper
	wait time.Duration
}

func (s slowConnect) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-time.After(s.wait):
		return s.RoundTripper.RoundTrip(r)
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// stopsReading is an upstream that takes the first n bytes of the body and no more, and never answers.
type stopsReading struct{ n int }

func (s stopsReading) RoundTrip(r *http.Request) (*http.Response, error) {
	if _, err := io.ReadFull(r.Body, make([]byte, s.n)); err != nil {
		return nil, err
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// answersLate is an upstream that answers 200 after the first n bytes of the body, asks for more after resume, and ends its answer after end.
type answersLate struct {
	n           int
	resume, end time.Duration
	resumed     chan error // what the read after resume returned
}

func (a answersLate) RoundTrip(r *http.Request) (*http.Response, error) {
	if _, err := io.ReadFull(r.Body, make([]byte, a.n)); err != nil {
		return nil, err
	}
	go func() {
		time.Sleep(a.resume)
		_, err := r.Body.Read(make([]byte, 1))
		a.resumed <- err
	}()
	answer, w := io.Pipe()
	go func() {
		time.Sleep(a.end)
		_, _ = io.WriteString(w, "{}")
		_ = w.Close()
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: answer}, nil
}

// lateError hands over the error that ended a body a moment after the server saw it and cancelled the request.
type lateError struct{ io.ReadCloser }

func (b lateError) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		time.Sleep(time.Millisecond)
	}
	return n, err
}

// A client that stops sending is answered 408 and recorded as the timeout, whichever comes first: its own silence, or the upstream's failure to take what relay already holds.
func TestProxyEdge_ClientStallIsATimeout(t *testing.T) {
	const idle = 100 * time.Millisecond
	late := func(b io.ReadCloser) io.ReadCloser { return lateError{b} }
	for _, tc := range []struct {
		name       string
		upstream   func(t *testing.T) http.RoundTripper
		sent       int // body bytes the client sends before it stops
		clientBody func(io.ReadCloser) io.ReadCloser
	}{
		{name: "h1, upstream reads", sent: 1 << 10, upstream: func(t *testing.T) http.RoundTripper { return readingUpstream(t, false) }},
		{name: "h2, upstream reads", sent: 1 << 10, upstream: func(t *testing.T) http.RoundTripper { return readingUpstream(t, true) }},
		{name: "h1, request cancelled before the timeout is recorded", sent: 1 << 10, clientBody: late, upstream: func(t *testing.T) http.RoundTripper { return readingUpstream(t, false) }},
		{name: "h2, request cancelled before the timeout is recorded", sent: 1 << 10, clientBody: late, upstream: func(t *testing.T) http.RoundTripper { return readingUpstream(t, true) }},
		{name: "upstream not reached yet", sent: 1 << 10, upstream: func(t *testing.T) http.RoundTripper { return slowConnect{readingUpstream(t, false), 5 * idle} }},
		{name: "upstream reached while the client is checked", sent: 1 << 10, upstream: func(t *testing.T) http.RoundTripper { return slowConnect{readingUpstream(t, false), 3 * idle / 2} }},
		{name: "upstream not reached yet, cancelled before the timeout is recorded", sent: 1 << 10, clientBody: late, upstream: func(t *testing.T) http.RoundTripper { return slowConnect{readingUpstream(t, false), 5 * idle} }},
		{name: "upstream stopped reading", sent: 1 << 10, upstream: func(*testing.T) http.RoundTripper { return stopsReading{1 << 10} }},
		{name: "upstream stopped reading, cancelled before the timeout is recorded", sent: 1 << 10, clientBody: late, upstream: func(*testing.T) http.RoundTripper { return stopsReading{1 << 10} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := proxyEdge(t, memoryUpstreamURL, edgeOptions{idle: idle, transport: tc.upstream(t), memory: true, clientBody: tc.clientBody})
				body := proxyTestBody("test-model", 64<<10, false)
				conn, br := e.post(t, len(body))
				start := time.Now()
				go func() { _, _ = conn.Write(body[:tc.sent]) }()
				res, msg := readStatus(t, br)
				if res.StatusCode != http.StatusRequestTimeout || errCode(t, []byte(msg)) != "request_timeout" {
					t.Errorf("status %d %s, want 408 request_timeout", res.StatusCode, msg)
				}
				if s := awaitPostFlight(t, e.seen); s.errorKind != "request_timeout" {
					t.Errorf("recorded as %q, want request_timeout", s.errorKind)
				}
				assertForwardEnded(t, e, start, 4*idle)
				waitForFreeSlot(t, e.adm)
			})
		})
	}
}

// An upstream that finishes its answer without reading the body, while relay is checking whether the client is still there: the answer stands.
func TestProxyEdge_AnswerDuringTheClientCheckStands(t *testing.T) {
	const idle = 200 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		const sent = 1 << 10
		up := answersLate{n: sent, resume: 5 * idle / 4, end: 3 * idle / 2, resumed: make(chan error, 1)}
		e := proxyEdge(t, memoryUpstreamURL, edgeOptions{idle: idle, transport: up, memory: true})
		body := proxyTestBody("test-model", 64<<10, false)
		conn, br := e.post(t, len(body))
		start := time.Now()
		go func() { _, _ = conn.Write(body[:sent]) }()
		if res, msg := readStatus(t, br); res.StatusCode != http.StatusOK || msg != "{}" {
			t.Fatalf("answer %d %s, want the upstream's 200", res.StatusCode, msg)
		}
		if s := awaitPostFlight(t, e.seen); s.errorKind != "" {
			t.Fatalf("recorded as %q, want a success", s.errorKind)
		}
		if err := <-up.resumed; err == nil {
			t.Fatal("the upstream read on after the forward ended")
		}
		assertForwardEnded(t, e, start, 2*idle)
	})
}

// A client still sending is never taken for the side that stalled, even when its next bytes come only while relay checks it.
func TestProxyEdge_UpstreamStallWithALiveClient(t *testing.T) {
	const idle = 200 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		const sent = 1 << 10
		e := proxyEdge(t, memoryUpstreamURL, edgeOptions{idle: idle, transport: stopsReading{sent}, memory: true})
		body := proxyTestBody("test-model", 64<<10, false)
		conn, br := e.post(t, len(body))
		start := time.Now()
		go func() {
			_, _ = conn.Write(body[:sent])
			time.Sleep(3 * idle / 2)
			_, _ = conn.Write(body[sent:])
		}()
		if res, msg := readStatus(t, br); res.StatusCode != http.StatusBadGateway || errCode(t, []byte(msg)) != "upstream_stalled" {
			t.Fatalf("answer %d %s, want 502 upstream_stalled", res.StatusCode, msg)
		}
		if s := awaitPostFlight(t, e.seen); s.errorKind != "upstream_stalled" {
			t.Fatalf("recorded as %q, want upstream_stalled", s.errorKind)
		}
		assertForwardEnded(t, e, start, 2*idle)
	})
}
