package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/wyolet/relay/app/limits"
	"github.com/wyolet/relay/app/metricslog"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/metrics"
	v1 "github.com/wyolet/relay/sdk/v1"
)

type streamCharge struct {
	limits.Limiter
	settled chan limits.Usage
}

func (c streamCharge) Admit(context.Context, []limits.Counter, limits.Usage) (limits.Reservation, error) {
	return c, nil
}
func (c streamCharge) Release()              {}
func (c streamCharge) Settle(u limits.Usage) { c.settled <- u }

func TestStreamLateRefusal(t *testing.T) {
	const frame = "event: generation.completed\ndata: " + `{"usage":{"input":3},"service_tier":"priority"}` + "\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, frame)
	}))
	defer upstream.Close()
	reg := lifecycle.New()
	events := make(usageCapture, 2)
	reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, ""))
	reg.RegisterStreamObserver(metricslog.New())
	reg.RegisterCollector(events)
	charge := streamCharge{settled: make(chan limits.Usage, 2)}
	p := New(charge, reg, nil)
	req := meteredRequest(upstream.URL, []limits.Counter{{}})
	body := &lateRefusal{Reader: strings.NewReader("{}")}
	req.Body = body
	req.Lifecycle = lifecycle.NewContext("req", "proxy-late", time.Now())
	req.Lifecycle.Translator = v1.IdentityTranslator{}
	req.Pricing = &pricing.Pricing{Spec: pricing.Spec{Rates: []pricing.Rate{
		{Meter: pricing.MeterTokensInput, Unit: pricing.UnitPerMillion, Amount: 4, ServiceTier: "priority"},
		{Meter: pricing.MeterTokensInput, Unit: pricing.UnitPerMillion, Amount: 1},
	}}}
	total := metrics.RequestsTotal.WithLabelValues("proxy-late", "2xx")
	before := testutil.ToFloat64(total)
	res, err := p.Run(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(io.Discard, res.Body); err != nil {
		t.Fatal(err)
	}
	if req.Lifecycle.StreamSession().Frames() != 1 {
		t.Error("plain frame not observed during read")
	}
	body.refused = &BodyError{Kind: "duplicate_model", Err: errors.New("second model key")}
	res.Abort()
	_ = res.Body.Close()
	_ = res.Body.Close()
	select {
	case u := <-charge.settled:
		if u.Tokens["input"] != 3 || u.CostNanos != 12000 {
			t.Errorf("settled %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no settlement")
	}
	select {
	case ev := <-events:
		if ev.ErrorKind != body.refused.Kind || ev.ErrorMessage != body.refused.Error() || ev.Tokens["input"] != 3 {
			t.Errorf("usage %+v", ev)
		}
	default:
		t.Fatal("missing usage before settlement")
	}
	if n := testutil.ToFloat64(total) - before; n != 1 {
		t.Errorf("served count %v", n)
	}
}

func TestStreamAbortDuringGzip(t *testing.T) {
	const frame = "event: generation.completed\ndata: " + `{"usage":{"input":5}}` + "\n\n"
	var wire bytes.Buffer
	gz := gzip.NewWriter(&wire)
	_, _ = io.WriteString(gz, frame)
	if err := gz.Flush(); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(wire.Bytes())
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer up.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reg := lifecycle.New()
	events := make(usageCapture, 1)
	reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, ""))
	reg.RegisterCollector(events)
	req := meteredRequest(up.URL, nil)
	req.Headers.Set("Accept-Encoding", "gzip")
	req.Lifecycle = lifecycle.NewContext("req", "proxy", time.Now())
	req.Lifecycle.Translator = v1.IdentityTranslator{}
	var warnings bytes.Buffer
	log := slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
	res, err := New(nil, reg, log).Run(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, wire.Len())
	if _, err := io.ReadFull(res.Body, got); err != nil || !bytes.Equal(got, wire.Bytes()) {
		t.Fatalf("wire prefix: %x, %v", got, err)
	}
	req.Lifecycle.DeliveryFailure = &lifecycle.PostFlightEvent{Status: 200, ErrorKind: "client_canceled"}
	res.Abort()
	_ = res.Body.Close()
	select {
	case ev := <-events:
		if ev.ErrorKind != "client_canceled" || warnings.Len() != 0 {
			t.Fatalf("outcome=%s warnings=%s", ev.ErrorKind, warnings.String())
		}
		if ev.Tokens["input"] != 5 {
			t.Errorf("lost partial usage: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("decoder did not finish after abort")
	}
}
