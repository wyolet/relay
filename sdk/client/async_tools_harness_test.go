package client_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wyolet/relay/sdk/client"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// outputLog answers the first request with two calls and every other with text, refuses what relay would, and keeps the outputs in the last request.
type outputLog struct {
	requests int
	outputs  []string
}

func (l *outputLog) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	req, err := v1.Parse(body)
	if err != nil {
		return nil, err
	}
	l.outputs = nil
	for _, item := range req.Input {
		if out, ok := item.(*v1.FunctionCallOutput); ok {
			ran := 0
			if out.RunningSeconds != nil {
				ran = *out.RunningSeconds
			}
			l.outputs = append(l.outputs, fmt.Sprintf("%s %s %ds", out.CallID, out.Status, ran))
		}
	}
	l.requests++
	reply := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
	if l.requests == 1 {
		reply = `{"type":"function_call","call_id":"c1","name":"1s","arguments":"{}"},{"type":"function_call","call_id":"c2","name":"12m","arguments":"{}"}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"r","object":"response","model":"m","status":"completed","finish_reason":"stop","output":[` + reply + `]}`)),
	}, nil
}

func TestREADMEHarness_ReportsProgressOnlyBeforeTheFinalOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &outputLog{}
		h := &harness{
			client: client.Relay("http://relay.test", "relay-key", client.WithHTTPClient(&http.Client{Transport: log})),
			model:  "m",
			run: func(_ context.Context, call *v1.FunctionCall) (string, error) {
				d, err := time.ParseDuration(call.Name)
				time.Sleep(d)
				return "done", err
			},
			quick:   3 * time.Second,
			report:  5 * time.Minute,
			news:    make(chan v1.Item, 16),
			history: []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Go."}}}},
		}
		if err := h.converse(t.Context()); err != nil {
			t.Fatal(err)
		}
		want := []string{"c1 completed 1s", "c2 in_progress 0s", "c2 in_progress 303s", "c2 in_progress 603s", "c2 completed 720s"}
		if !slices.Equal(log.outputs, want) {
			t.Errorf("outputs %q, want %q", log.outputs, want)
		}
	})
}
