package inference

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/app/settings/settingstest"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/kv"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/payload"
	usagefile "github.com/wyolet/relay/pkg/usage/file"
	usagevalkey "github.com/wyolet/relay/pkg/usage/valkey"
)

const marker = "MARKER-7f3a"

type payloadCapture chan payload.Record

func (c payloadCapture) Write(r payload.Record) error { c <- r; return nil }

// capturePayloads registers request capture on reg as the composition root does. The returned function waits for reg's finished requests and returns what was captured.
func capturePayloads(t *testing.T, reg *lifecycle.Registry) func() []payload.Record {
	t.Helper()
	sink := make(payloadCapture, 16)
	src := settingstest.Sections(map[string]any{settings.SectionPayloadLogging: &settings.PayloadLogging{Enabled: true}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctl := payloadlog.NewController(src, func(context.Context, settings.PayloadLogging) (payloadlog.Sink, error) {
		cancel() // Run returns once these settings are applied.
		return sink, nil
	}, payloadlog.EmitterOptions{}, slog.New(slog.DiscardHandler))
	t.Cleanup(ctl.Close)
	ctl.Run(ctx)
	reg.RegisterHook(payloadlog.NewPayloadHook(ctl))
	reg.RegisterStreamObserver(payloadlog.NewStreamPayloadFactory(ctl))
	reg.RegisterCollector(payloadlog.NewSinkCollector(ctl.Emitter()))
	return func() []payload.Record {
		if err := reg.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctl.Close()
		var out []payload.Record
		for len(sink) > 0 {
			out = append(out, <-sink)
		}
		return out
	}
}

// eachMarkedRequest sends requests whose messages, arguments, output and answers hold marker, each with capture off and on, and hands the usage record each one leaves to check.
func eachMarkedRequest(t *testing.T, check func(t *testing.T, ev usagelog.Event)) {
	answer := `{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"` + marker + `","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"q\":\"` + marker + `\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	rejection := `{"error":{"message":"` + marker + `"}}`
	input := `[{"type":"message","role":"user","content":"` + marker + `"},{"type":"function_call","call_id":"call_1","name":"f","arguments":"{\"q\":\"` + marker + `\"}"},{"type":"function_call_output","call_id":"call_1","output":"` + marker + `"}]`
	good := strings.Replace(canonicalBody(fullSessionConfig, "sync"), `"hi"`, input, 1)
	for name, tc := range map[string]struct {
		status      int
		reply, body string
		message     string // error_message, when it is checked
		called      bool   // the upstream answered: its reply is the captured response
	}{
		"answered":             {status: http.StatusOK, reply: answer, body: good, called: true},
		"error passed on":      {status: http.StatusBadRequest, reply: rejection, body: good, message: "upstream returned 400", called: true},
		"every key failed":     {status: http.StatusInternalServerError, reply: rejection, body: good, message: "upstream returned 500", called: true},
		"every key refused":    {status: http.StatusUnauthorized, reply: rejection, body: good, message: "upstream returned 401", called: true},
		"stream, keys failed":  {status: http.StatusInternalServerError, reply: rejection, body: strings.Replace(good, `"sync"`, `"stream"`, 1), message: "upstream returned 500", called: true},
		"untranslatable reply": {status: http.StatusOK, reply: `{"usage":"` + marker + `"}`, body: good, message: recordResponseUnparsed, called: true},
		"refused session":      {status: http.StatusOK, reply: answer, body: strings.Replace(good, `"A title"`, `["`+marker+`"]`, 1)},
		"refused model":        {status: http.StatusOK, reply: answer, body: strings.Replace(good, "test-model", "missing", 1)},
		"unusable tool input":  {status: http.StatusOK, reply: answer, body: strings.Replace(good, `"output":"`, `"output":5,"x":"`, 1), message: recordRequestUnparsed},
		"unknown part type":    {status: http.StatusOK, reply: answer, body: strings.Replace(good, `"content":"`+marker+`"`, `"content":[{"type":"`+marker+`"}]`, 1), message: recordRequestUnparsed},
	} {
		for _, capture := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s capture=%v", name, capture), func(t *testing.T) {
				d, pr, events, _ := sessionDeps(t, adapters.OpenAI, tc.status, tc.reply)
				rekey(t, d.Catalog, func(k *key.Key) { k.Spec.PayloadLoggingEnabled = capture })
				captured := capturePayloads(t, d.Lifecycle)
				post(d, pr, adapters.Canonical, tc.body)
				ev := events.next(t)
				if tc.message != "" && ev.ErrorMessage != tc.message {
					t.Errorf("error_message = %q, want %q", ev.ErrorMessage, tc.message)
				}
				records := captured()
				switch {
				case !capture && len(records) != 0:
					t.Errorf("captured %d bodies with capture off", len(records))
				case capture && tc.called && (len(records) != 1 || string(records[0].ResponseBody) != tc.reply || records[0].ResponseTruncated):
					t.Errorf("captured %+v, want the upstream's answer whole", records)
				}
				check(t, ev)
			})
		}
	}
}

// No text of a request or its answer is stored outside a captured body: not in the usage file, nor in a key or value of the Valkey store.
func TestUsageEvent_HoldsNoRequestText(t *testing.T) {
	eachMarkedRequest(t, func(t *testing.T, ev usagelog.Event) {
		path := filepath.Join(t.TempDir(), "usage.jsonl")
		sink, err := usagefile.NewSink(path)
		if err != nil {
			t.Fatal(err)
		}
		mem := kv.NewMem()
		t.Cleanup(func() { _ = mem.Close() })
		if err := sink.Write(ev); err != nil {
			t.Fatal(err)
		}
		if err := usagevalkey.New(mem, usagevalkey.Config{}).Write(ev); err != nil {
			t.Fatal(err)
		}
		stored, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := mem.Range(t.Context(), "")
		if err != nil || len(entries) == 0 || len(stored) == 0 {
			t.Fatalf("nothing stored: %d bytes, %d entries, %v", len(stored), len(entries), err)
		}
		if strings.Contains(string(stored), marker) {
			t.Errorf("usage file holds request text: %s", stored)
		}
		for _, e := range entries {
			if strings.Contains(e.Key+string(e.Value), marker) {
				t.Errorf("Valkey holds request text: %s %s", e.Key, e.Value)
			}
		}
	})
}
