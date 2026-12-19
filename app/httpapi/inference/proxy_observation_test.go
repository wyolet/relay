package inference

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wyolet/relay/app/metricslog"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/app/settings/settingstest"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/lifecycle"
)

type proxyResults chan *lifecycle.Context

func (c proxyResults) Collect(lc *lifecycle.Context) { c <- lc }

func TestProxyStreamObservation(t *testing.T) {
	const start = "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"id","usage":{"input_tokens":19,"service_tier":"priority"}}}` + "\n\n"
	const delta = "event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}` + "\n\n"
	const stop = "event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"
	const ping = "event: ping\ndata: {}\n\n"
	const count = 50000
	plain := start + strings.Repeat(ping, count) + delta
	src := settingstest.Sections(map[string]any{settings.SectionPayloadLogging: &settings.PayloadLogging{Enabled: true, MaxBytes: 256}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctl := payloadlog.NewController(src, func(context.Context, settings.PayloadLogging) (payloadlog.Sink, error) {
		cancel() // Leave Run after the initial settings have been applied.
		return nil, nil
	}, payloadlog.EmitterOptions{}, nil)
	defer ctl.Close()
	ctl.Run(ctx)
	for _, tc := range []struct{ name, encoding, end string }{
		{"plain", "", stop}, {"compressed", "gzip", stop}, {"interrupted", "gzip", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := []byte(plain + tc.end)
			if tc.encoding != "" {
				var buf bytes.Buffer
				gz := gzip.NewWriter(&buf)
				_, _ = gz.Write(wire)
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
				wire = buf.Bytes()
			}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(wire)
			}))
			defer up.Close()
			d, pr, _ := proxyStreamDeps(t, up.URL)
			useSpecs(&d, productionSpecs())
			reg := lifecycle.New()
			d.Proxy.Lifecycle, d.Lifecycle = reg, reg
			seen := make(proxyResults, 1)
			reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, "instance"))
			reg.RegisterStreamObserver(payloadlog.NewStreamPayloadFactory(ctl))
			reg.RegisterStreamObserver(metricslog.New())
			reg.RegisterCollector(seen)
			body := proxyTestBody("test-model", 2048, false)
			r := proxyShapeCall{principal: withPayloadLogging(pr), body: bytes.NewReader(body), length: int64(len(body))}.request(d)
			r.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			handleShape(d.Specs.Spec(adapters.Anthropic), d, w, r)
			if w.Code != http.StatusCreated || w.Header().Get("Content-Encoding") != tc.encoding || !bytes.Equal(w.Body.Bytes(), wire) {
				t.Fatalf("forwarded status %d, encoding %q, bytes %d", w.Code, w.Header().Get("Content-Encoding"), w.Body.Len())
			}
			select {
			case lc := <-seen:
				if lc.Translator == nil || lc.StreamSession().Frames() < count+2 {
					t.Fatal("missing production translator or stream session")
				}
				u, _ := lc.Collected(usagelog.Namespace)
				ev := u.(*usagelog.Event)
				if ev.Status != http.StatusCreated || !ev.Streamed || ev.Tokens["input"] != 19 || ev.Tokens["output"] != 7 {
					t.Fatalf("usage %+v", ev)
				}
				if tc.end != "" && (ev.FinishReason != "stop" || ev.Extras[usagelog.ExtrasKeyServiceTier] != "priority") {
					t.Fatalf("missing translated summary %+v", ev)
				}
				p, _ := lc.Collected(payloadlog.Namespace)
				rec, ok := p.(*payloadlog.Record)
				if !ok {
					t.Fatal("missing captured payload")
				}
				if !rec.ResponseTruncated || !rec.RequestTruncated || string(rec.ResponseBody) != plain[:256] || !bytes.Equal(rec.RequestBody, body[:256]) {
					t.Fatalf("capture %+v", rec)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no post-flight")
			}
		})
	}
}
