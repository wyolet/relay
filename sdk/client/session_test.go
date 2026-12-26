package client

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/sdk/telemetry"
	v1 "github.com/wyolet/relay/sdk/v1"
)

func TestNewSessionID_Unique(t *testing.T) {
	const n = 1_000_000
	seen := make(map[string]struct{}, n)
	for range n {
		id := NewSessionID()
		if id == "" || len(id) > v1.MaxSessionIDBytes {
			t.Fatalf("id %q has %d bytes, want 1 to %d", id, len(id), v1.MaxSessionIDBytes)
		}
		seen[id] = struct{}{}
	}
	if len(seen) != n {
		t.Errorf("%d different ids of %d", len(seen), n)
	}
}

func fullSession() *v1.SessionConfig {
	return &v1.SessionConfig{ID: "s-2", ParentID: "s-1", LastMessageID: "msg_1", Seq: new(int64(21)), Title: new("A title"), Metadata: map[string]string{"project": "p"}}
}

func TestGenerate_SessionConfigStaysOutOfDirectCalls(t *testing.T) {
	for _, k := range []string{EnvUsage, EnvHeaders, EnvTimeout} {
		t.Setenv(k, "")
	}
	for name, build := range map[string]func(url string) *Client{
		"chat completions": func(u string) *Client { return OpenAI(u, "sk") },
		"responses":        func(u string) *Client { return OpenAIResponses(u, "sk") },
		"messages":         func(u string) *Client { return Anthropic(u, "sk") },
		"generateContent":  func(u string) *Client { return Gemini(u, "sk") },
	} {
		for _, stream := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				rec := newRecorder(t, http.StatusNoContent, "")
				c := build(rec.srv.URL)
				for _, session := range []*v1.SessionConfig{nil, fullSession()} {
					req := sampleReq()
					req.SessionConfig = session
					if stream {
						if s, err := c.GenerateStream(t.Context(), req); err == nil {
							_ = s.Close()
						}
					} else {
						_, _ = c.Generate(t.Context(), req)
					}
				}
				rec.mu.Lock()
				defer rec.mu.Unlock()
				if len(rec.reqs) != 2 {
					t.Fatalf("%d requests sent, want 2", len(rec.reqs))
				}
				if diff := cmp.Diff(rec.reqs[0], rec.reqs[1]); diff != "" {
					t.Errorf("stream=%v: session_config changed the request (-without +with):\n%s", stream, diff)
				}
			})
		}
	}
}

func TestGenerate_SessionConfigReachesRelay(t *testing.T) {
	rec := newRecorder(t, http.StatusOK, canonicalReply)
	req := sampleReq()
	req.SessionConfig = fullSession()
	if _, err := Relay(rec.srv.URL, "rk").Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	const want = `"session_config":{"id":"s-2","parent_id":"s-1","last_message_id":"msg_1","seq":21,"title":"A title","metadata":{"project":"p"}}`
	if got := rec.only(t).Body; !strings.Contains(got, want) {
		t.Errorf("relay received %s, want it to hold %s", got, want)
	}
}

func TestGenerate_NoSessionConfigOfItsOwn(t *testing.T) {
	rec := newRecorder(t, http.StatusOK, canonicalReply)
	if _, err := Relay(rec.srv.URL, "rk").Generate(t.Context(), sampleReq()); err != nil {
		t.Fatal(err)
	}
	if got, want := rec.only(t).Body, sampleWire("sync"); got != want {
		t.Errorf("relay received %s, want %s", got, want)
	}
}

// Of session_config only the id is reported: a call with a full one reports what a call with that conversation id in its context does.
func TestTelemetry_SessionIDIsTheConversationID(t *testing.T) {
	provider := fakeProvider(t, http.StatusOK)
	for name, stream := range map[string]bool{"sync": false, "stream": true} {
		t.Run(name, func(t *testing.T) {
			report := func(conversation string, session *v1.SessionConfig) []map[string]string {
				t.Helper()
				sink := newExportSink(t)
				e := sink.emitter(t, true)
				c := reportingClient(t, provider.URL, WithTelemetry(e))
				ctx := telemetry.ContextWithConversation(t.Context(), conversation)
				req := sampleReq()
				req.SessionConfig = session
				if stream {
					s, err := c.GenerateStream(ctx, req)
					if err != nil {
						t.Fatal(err)
					}
					recvAll(t, s)
					_ = s.Close()
				} else if _, err := c.Generate(ctx, req); err != nil {
					t.Fatal(err)
				}
				sink.one(t, e)
				sink.mu.Lock()
				defer sink.mu.Unlock()
				records := append(sink.spans, sink.events...)
				for _, attrs := range records {
					delete(attrs, "gen_ai.response.time_to_first_chunk")
				}
				return records
			}

			got := report("from-context", fullSession())
			if len(got) != 2 {
				t.Fatalf("%d records, want the span and the content event", len(got))
			}
			for _, attrs := range got {
				if id := attrs["gen_ai.conversation.id"]; id != "s-2" {
					t.Errorf("conversation id = %q, want s-2", id)
				}
			}
			if diff := cmp.Diff(report("s-2", nil), got); diff != "" {
				t.Errorf("session_config reports more than its id (-id in context +full session_config):\n%s", diff)
			}
			if kept := report("from-context", nil)[0]["gen_ai.conversation.id"]; kept != "from-context" {
				t.Errorf("without session_config the conversation id = %q, want the context's", kept)
			}
		})
	}
}
