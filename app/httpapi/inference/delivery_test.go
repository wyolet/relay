package inference

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/httpheader"
	"github.com/wyolet/relay/pkg/lifecycle"
	v1 "github.com/wyolet/relay/sdk/v1"
)

type deliveryHealth chan bool

func (h deliveryHealth) Reachable(context.Context, string)           { h <- true }
func (h deliveryHealth) Unreachable(context.Context, string, string) { h <- false }

type brokenWriter struct {
	*httptest.ResponseRecorder
	writes int
	cancel context.CancelFunc
}

func (w *brokenWriter) Write([]byte) (int, error) {
	w.writes++
	if w.cancel != nil {
		w.cancel()
	}
	return 0, io.ErrClosedPipe
}

func TestDispatchDelivery(t *testing.T) {
	stream := strings.Join(anthropicMultiDeltaStream, "")
	oversize := strings.Replace(stream, "Hel", strings.Repeat("x", 1<<20), 1)
	for _, tc := range []struct {
		name                     string
		inbound                  adapters.Name
		reply                    string
		stream, truncate, broken bool
		status                   int
		kind                     string
		output                   int64
	}{
		{"malformed 200", adapters.OpenAI, "{", false, false, false, 502, "translate_response", 0},
		{"buffer read", adapters.OpenAI, "{", false, true, false, 502, "read_response", 0},
		{"oversize frame", adapters.OpenAI, oversize, true, false, false, 200, "read_response", 3},
		{"stream read", adapters.OpenAI, anthropicMultiDeltaStream[0], true, true, false, 200, "read_response", 0},
		{"caller canceled", adapters.OpenAI, stream, true, false, true, 200, "client_canceled", 3},
		{"stream write", adapters.OpenAI, stream, true, false, true, 200, "write_response", 3},
		{"byte pass read", adapters.Anthropic, "{", false, true, false, 200, "read_response", 0},
		{"byte pass write", adapters.Anthropic, stream, true, false, true, 200, "write_response", 3},
		{"echo", adapters.Canonical, messagesReply, false, false, false, 200, "", 1},
		{"echo oversized frame", adapters.Canonical, oversize, true, false, false, 200, "read_response", 3},
		{"write after echo fill", adapters.Canonical, messagesReply, false, false, true, 200, "write_response", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, finalized atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if tc.truncate {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.reply)+10))
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer up.Close()
			d, pr := buildHopsDeps(t, hopFixture{host: "cloud", url: up.URL, adapter: adapters.VertexAnthropic, upstreamName: cloudModel, backend: cloudBackend})
			useSpecs(&d, productionSpecs())
			events := make(usageCapture, 4)
			reg := lifecycle.New()
			var lc *lifecycle.Context
			reg.RegisterPreFlight(func(_ context.Context, current *lifecycle.Context, _ *lifecycle.PreFlightEvent) error {
				lc = current
				return nil
			})
			reg.RegisterHook(usagelog.NewUsageHook(nil, ""))
			reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, ""))
			reg.RegisterCollector(events)
			reg.SetFinalizeObserver(func(time.Duration) { finalized.Add(1) })
			d.Lifecycle, d.Pipeline.Lifecycle = reg, reg
			health := make(deliveryHealth, 2)
			d.Pipeline.HostHealth = health

			r := withNormalContext(httptest.NewRequest(http.MethodPost, "/", nil), pr)
			body := `{"model":"test-model","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
			if tc.inbound == adapters.Canonical {
				r.Header.Set(httpheader.HeaderUsage, httpheader.UsageValueFull)
				body = `{"model":"test-model","input":"hi"}`
			}
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			broken := &brokenWriter{ResponseRecorder: rec}
			if tc.kind == "client_canceled" {
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				r = r.WithContext(ctx)
				broken.cancel = cancel
			}
			if tc.broken {
				w = broken
			}
			Dispatch(d, w, r, DispatchInput{Inbound: tc.inbound, Stream: tc.stream, Body: []byte(body), ModelName: "test-model"})

			select {
			case reached := <-health:
				if !reached {
					t.Fatal("accepted response marked unreachable")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("post-flight did not finish")
			}
			if calls.Load() != 1 || finalized.Load() != 1 || len(events) != 1 {
				t.Fatalf("calls=%d finalizations=%d usage rows=%d", calls.Load(), finalized.Load(), len(events))
			}
			ev := events.next(t)
			if rec.Code != tc.status || ev.Status != tc.status || ev.ErrorKind != tc.kind || ev.Tokens["output"] != tc.output {
				t.Fatalf("HTTP %d, stored status=%d kind=%s tokens=%v", rec.Code, ev.Status, ev.ErrorKind, ev.Tokens)
			}
			if tc.broken && broken.writes != 1 {
				t.Errorf("writes after failure: %d", broken.writes-1)
			}
			if lc.ResponseStatus != 200 || lc.Timing.End <= 0 {
				t.Fatalf("provider status=%d end=%s", lc.ResponseStatus, lc.Timing.End)
			}
			if tc.kind == "" {
				response, err := v1.ParseResponse(rec.Body.Bytes())
				if err != nil || response.RelayUsage == nil || response.RelayUsage.Timing == nil {
					t.Fatalf("missing echo: %v, %s", err, rec.Body)
				}
				echo := response.RelayUsage
				if echo.Tokens["output"] != ev.Tokens["output"] || echo.Timing.End != lc.Timing.End.Microseconds() || ev.DurationMs != lc.Timing.End.Milliseconds() {
					t.Errorf("echo and sink disagree: %+v, stored duration=%dms end=%s", echo, ev.DurationMs, lc.Timing.End)
				}
			}
			if tc.stream && !tc.broken && tc.inbound == adapters.Canonical && (!strings.Contains(rec.Body.String(), "event: error") || strings.Contains(rec.Body.String(), "relay_usage")) {
				t.Errorf("expected incomplete stream without premature echo: %.512s", rec.Body.String())
			}
			if tc.stream && !tc.broken && tc.inbound == adapters.OpenAI && (!strings.Contains(rec.Body.String(), `"error":`) || !strings.HasSuffix(rec.Body.String(), "data: [DONE]\n\n")) {
				t.Errorf("missing inbound terminal error: %.512s", rec.Body.String())
			}
		})
	}
}
