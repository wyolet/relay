package inference

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/usage"
)

// runningCallsBody is a canonical request that reports c1 as finished and c2 with status.
func runningCallsBody(status string) string {
	return `{"model":"test-model","session_config":{"id":"s"},"input":[
		{"type":"message","role":"user","content":"go"},
		{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
		{"type":"function_call","call_id":"c2","name":"shell","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","status":"completed","output":"ok"},
		{"type":"function_call_output","call_id":"c2","status":"` + status + `","running_seconds":600,"silent_seconds":240,"output":"42 of 228 done"}]}`
}

var c2Running = []usage.RunningCall{{CallID: "c2", Status: "in_progress", RunningSeconds: new(600), SilentSeconds: new(240)}}

// What a canonical request with a session says about its calls reaches the record, whatever becomes of the request and with capture off or on.
func TestRunningCalls_Recorded(t *testing.T) {
	inProgress := runningCallsBody("in_progress")
	bySession := strings.Replace(inProgress, `"session_config":{"id":"s"},`, "", 1)
	for _, tc := range []struct {
		name, body string
		header     http.Header
		want       []usage.RunningCall
	}{
		{"running", inProgress, nil, c2Running},
		{"streamed", strings.Replace(inProgress, `"model"`, `"output_mode":"stream","model"`, 1), nil, c2Running},
		{"finished", runningCallsBody("completed"), nil, []usage.RunningCall{}},
		{"refused model", strings.Replace(inProgress, "test-model", "missing", 1), nil, c2Running},
		{"broken history", strings.Replace(inProgress, `"call_id":"c2","name"`, `"call_id":"c3","name"`, 1), nil, nil},
		{"session from a header", bySession, headersOf("X-WR-Session", "s"), c2Running},
		{"no session", bySession, nil, nil},
	} {
		for _, capture := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
				rekey(t, d.Catalog, func(k *key.Key) { k.Spec.PayloadLoggingEnabled = capture })
				sendAs(d, adapters.Canonical, tc.header, tc.body, func(r *http.Request) *http.Request { return withNormalContext(r, pr) })
				if diff := cmp.Diff(tc.want, events.next(t).RunningCalls); diff != "" {
					t.Errorf("capture %v: running calls (-want +got):\n%s", capture, diff)
				}
			})
		}
	}
}

func TestRunningCalls_RecordedOverTheWebSocket(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	conn, ctx := wsConn(t, d, pr)
	if status, frame := wsExchange(t, ctx, conn, "1", strings.Join(strings.Fields(runningCallsBody("in_progress")), " ")); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, frame)
	}
	if diff := cmp.Diff(c2Running, events.next(t).RunningCalls); diff != "" {
		t.Errorf("running calls (-want +got):\n%s", diff)
	}
}

// Another shape cannot say which calls run, so its record does not either.
func TestRunningCalls_NoneFromOtherShapes(t *testing.T) {
	for shape, body := range inboundBodies {
		if shape == adapters.Canonical {
			continue
		}
		t.Run(string(shape), func(t *testing.T) {
			d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
			sendAs(d, shape, headersOf("X-WR-Session", "s"), body, func(r *http.Request) *http.Request { return withNormalContext(r, pr) })
			if ev := events.next(t); ev.SessionID != "s" || ev.RunningCalls != nil {
				t.Errorf("session %q, running calls %v, want session s and nil", ev.SessionID, ev.RunningCalls)
			}
		})
	}
}
