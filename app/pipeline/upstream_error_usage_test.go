package pipeline_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/keypool"
	"github.com/wyolet/relay/app/pipeline"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/internal/adapterspecs"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// usageCapture is a lifecycle.Collector handing each finalized request's usage event to the test.
type usageCapture chan usagelog.Event

func (c usageCapture) Collect(lc *lifecycle.Context) {
	if v, ok := lc.Collected(usagelog.Namespace); ok {
		c <- *v.(*usagelog.Event)
	}
}

func (c usageCapture) next(t *testing.T) usagelog.Event {
	t.Helper()
	select {
	case ev := <-c:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no usage event emitted")
		return usagelog.Event{}
	}
}

// usageRegistry wires the usage producers the composition root registers, plus the capture.
func usageRegistry() (*lifecycle.Registry, usageCapture) {
	events := make(usageCapture, 4)
	reg := lifecycle.New()
	reg.RegisterHook(usagelog.NewUsageHook(nil, ""))
	reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, ""))
	reg.RegisterCollector(events)
	return reg, events
}

func errorResp(status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rejected"}}`)),
	}
}

// answering is an adapter answering every call with resp(); with retry set it reports every answer as a retryable server error.
func answering(resp func() *http.Response, retry bool) *fakeAdapter {
	adp := &fakeAdapter{callFn: func(context.Context, string, string, []byte, http.Header) (*http.Response, error) { return resp(), nil }}
	if retry {
		adp.retryFn = func(*http.Response) (bool, keypool.FailureKind, time.Duration) {
			return true, keypool.FailureServerError, 0
		}
	}
	return adp
}

// runForUsage runs one request on the key "key-hash" with the usage producers wired, drains the result, and returns it with the usage event the request emitted.
func runForUsage(t *testing.T, adp pipeline.Adapter, stream bool) (*pipeline.Result, usagelog.Event, error) {
	t.Helper()
	reg, events := usageRegistry()
	p := newPipeline()
	p.Lifecycle = reg
	lc := lifecycle.NewContext("req", "pipeline", time.Now())
	lc.Translator = identityTranslator{}
	res, err := p.Run(context.Background(), &pipeline.Request{Adapter: adp, Hops: hopOf([]*hostkey.HostKey{makeKey("key-hash", "sk")}), Stream: stream, Lifecycle: lc})
	if res != nil {
		drainResult(t, res)
	}
	return res, events.next(t), err
}

// An error status the pipeline hands back to the caller is stored with that status and the upstream-error kind, buffered and streamed alike.
func TestRun_PassedThroughErrorStatusIsAnUpstreamError(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusServiceUnavailable} {
		for _, stream := range []bool{false, true} {
			// The adapter retries nothing, so every status is passed through.
			res, ev, err := runForUsage(t, answering(func() *http.Response { return errorResp(status) }, false), stream)
			if err != nil || res.Status != status {
				t.Fatalf("status %d stream=%v: result %+v, err %v; want the status passed through", status, stream, res, err)
			}
			if ev.Status != status || ev.ErrorKind != usage.ErrorKindUpstream || ev.Streamed != stream {
				t.Errorf("status %d stream=%v: event status=%d kind=%q streamed=%v", status, stream, ev.Status, ev.ErrorKind, ev.Streamed)
			}
		}
	}
}

// A retryable error status that exhausts the keys reaches the usage log through the failure path with the same kind and status.
func TestRun_ExhaustedErrorStatusIsAnUpstreamError(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError} {
		_, ev, err := runForUsage(t, answering(func() *http.Response { return errorResp(status) }, true), false)
		var failure *pipeline.UpstreamFailureError
		if !errors.As(err, &failure) || failure.Status != status || string(failure.Body) != `{"error":{"message":"rejected"}}` {
			t.Fatalf("status %d: Run err = %v, want the upstream failure carrying the status and body", status, err)
		}
		if ev.Status != status || ev.ErrorKind != usage.ErrorKindUpstream || ev.ErrorMessage != fmt.Sprintf("upstream returned %d", status) {
			t.Errorf("status %d: event status=%d kind=%q message=%q", status, ev.Status, ev.ErrorKind, ev.ErrorMessage)
		}
	}
}

// Why a body cannot be written can quote the request, so the caller gets the reason and the usage log only the step.
func TestRun_UnwritableBodyIsNotQuoted(t *testing.T) {
	reg, events := usageRegistry()
	p := newPipeline()
	p.Lifecycle = reg
	_, err := p.Run(context.Background(), &pipeline.Request{
		Adapter:   answering(func() *http.Response { return errorResp(http.StatusOK) }, false),
		Hops:      hopOf([]*hostkey.HostKey{makeKey("key-hash", "sk")}),
		Lifecycle: lifecycle.NewContext("req", "pipeline", time.Now()),
		HopBody: func(*plan.RouteHop, adapters.Name, []byte) ([]byte, []string, error) {
			return nil, nil, fmt.Errorf("%w: %q", v1.ErrUnsupportedRequest, "secret")
		},
	})
	if !errors.Is(err, v1.ErrUnsupportedRequest) || !strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v, want the reason", err)
	}
	if ev := events.next(t); ev.ErrorKind != "marshal_request" || ev.ErrorMessage != "the request could not be written in the upstream's wire shape" {
		t.Errorf("recorded kind %q, message %q", ev.ErrorKind, ev.ErrorMessage)
	}
}

// The error answer that exhausted the keys reaches the observers as the response body, flagged when it was longer than what is retained, and adds nothing else to the usage event: an error answer is not a response that finished.
func TestRun_ExhaustedErrorAnswerIsTheResponseBody(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		cut  bool
	}{
		"whole":     {body: `{"error":{"message":"rejected"},"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":3},"service_tier":"flex"}`},
		"oversized": {body: strings.Repeat("x", 64<<10+1), cut: true},
	} {
		t.Run(name, func(t *testing.T) {
			reg, events := usageRegistry()
			bodies := make(chan lifecycle.PostFlightEvent, 1)
			reg.RegisterHook(lifecycle.HookFunc{HookName: "body", Fn: func(_ *lifecycle.Context, ev *lifecycle.PostFlightEvent) (any, error) {
				bodies <- *ev
				return nil, nil
			}})
			p := newPipeline()
			p.Lifecycle = reg
			lc := lifecycle.NewContext("req", "pipeline", time.Now())
			lc.Translator = adapter.NewRegistry(adapterspecs.Specs()...).Spec(adapters.OpenAI).Translator
			adp := answering(func() *http.Response {
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
			}, true)
			if _, err := p.Run(t.Context(), &pipeline.Request{Adapter: adp, Hops: hopOf([]*hostkey.HostKey{makeKey("key-hash", "sk")}), Lifecycle: lc}); err == nil {
				t.Fatal("Run succeeded")
			}
			if ev := events.next(t); ev.FinishReason != "" || len(ev.Tokens) != 0 || ev.Extras != nil {
				t.Errorf("event finish_reason=%q tokens=%v extras=%v, want none", ev.FinishReason, ev.Tokens, ev.Extras)
			}
			got := <-bodies
			if want := tc.body[:min(len(tc.body), 64<<10)]; string(got.ResponseBody) != want || got.ResponseBodyTruncated != tc.cut {
				t.Errorf("response body of %d bytes, truncated %v; want %d, %v", len(got.ResponseBody), got.ResponseBodyTruncated, len(want), tc.cut)
			}
		})
	}
}

// The usage event names the key the request used on every path: a stream session builds its row before post-flight runs, and a failure never reaches it.
func TestRun_UsageRecordsTheHostKeyOnEveryPath(t *testing.T) {
	completed := string(v1.SSEFrame{Event: v1.EventGenerationCompleted, Data: []byte(`{"id":"r","usage":{"input":3,"output":2}}`)}.Bytes())
	streamOK := func() *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(completed))}
	}
	badRequest := func() *http.Response { return errorResp(http.StatusBadRequest) }
	for _, tc := range []struct {
		name    string
		stream  bool
		resp    func() *http.Response
		retry   bool
		wantErr bool
	}{
		{name: "streamed success", stream: true, resp: streamOK},
		{name: "streamed upstream error", stream: true, resp: badRequest},
		{name: "buffered upstream error", resp: badRequest},
		{name: "keys exhausted", resp: func() *http.Response { return errorResp(http.StatusInternalServerError) }, retry: true, wantErr: true},
	} {
		_, ev, err := runForUsage(t, answering(tc.resp, tc.retry), tc.stream)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: Run err = %v, want error %v", tc.name, err, tc.wantErr)
		}
		if ev.HostKeyID != "key-hash" {
			t.Errorf("%s: host_key_id = %q, want key-hash", tc.name, ev.HostKeyID)
		}
	}
}
