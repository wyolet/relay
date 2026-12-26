package otlpreceiver_test

import (
	"context"
	"errors"
	"github.com/wyolet/relay/pkg/payload"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/sdk/client"
	"github.com/wyolet/relay/sdk/telemetry"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// Upstream responses as each provider sends them, with the token breakdowns each adapter maps: cached, reasoning and audio tokens on the Chat Completions shape, cache reads and writes on the Messages shape, thoughts on generateContent.
const (
	chatCompletionsBody = `{"id":"chatcmpl-1","object":"chat.completion","model":"acme-large","choices":[{"index":0,"message":{"role":"assistant","content":"Hello."},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":300,"total_tokens":1500,"prompt_tokens_details":{"cached_tokens":1024,"audio_tokens":40},"completion_tokens_details":{"reasoning_tokens":128,"audio_tokens":16}}}`
	messagesBody        = `{"id":"msg_1","type":"message","role":"assistant","model":"acme-large","content":[{"type":"text","text":"Hello."}],"stop_reason":"end_turn","usage":{"input_tokens":90,"cache_read_input_tokens":2000,"cache_creation_input_tokens":500,"output_tokens":210}}`
	generateBody        = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":800,"cachedContentTokenCount":600,"candidatesTokenCount":150,"thoughtsTokenCount":64,"totalTokenCount":1014},"modelVersion":"acme-large","responseId":"resp-g1"}`
	// messagesStream carries the cache counts only on message_start, as the provider sends them.
	messagesStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"acme-large\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":90,\"cache_read_input_tokens\":2000,\"cache_creation_input_tokens\":500,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello.\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":210}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
)

// serialized makes the receiver fixture safe to serve from an httptest server: the handler and the test's reads take turns.
type serialized struct {
	mu sync.Mutex
	fx *fixture
}

func (s *serialized) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fx.handler.ServeHTTP(w, r)
}

// TestSDKReportsMatchProxiedUsage is the acceptance test of reporting through the SDK: for the same upstream response, the usage event the receiver builds from the SDK's export carries the tokens and cost the proxied path stores, so nothing is counted twice or lost.
func TestSDKReportsMatchProxiedUsage(t *testing.T) {
	type tokens = map[string]int64
	for _, tc := range []struct {
		name   string
		body   string
		stream bool
		build  func(baseURL string, opts ...client.Option) *client.Client
		// What the proxied path stores for body: the canonical counts (input net of its cached part, output including reasoning) and their cost at the fixture's rate sheet.
		tokens tokens
		cost   int64
	}{
		{name: "chat completions: cached, reasoning, audio", body: chatCompletionsBody, build: func(u string, o ...client.Option) *client.Client { return client.OpenAI(u, "sk-test", o...) },
			tokens: tokens{"input": 176, "cache_read": 1024, "audio_input": 40, "output": 300, "reasoning": 128, "audio_output": 16}, cost: 3_863_200},
		{name: "messages: cache read and write", body: messagesBody, build: func(u string, o ...client.Option) *client.Client { return client.Anthropic(u, "sk-test", o...) },
			tokens: tokens{"input": 90, "cache_read": 2000, "cache_creation": 500, "output": 210}, cost: 5_895_000},
		{name: "messages stream: cache counts on message_start", body: messagesStream, stream: true, build: func(u string, o ...client.Option) *client.Client { return client.Anthropic(u, "sk-test", o...) },
			tokens: tokens{"input": 90, "cache_read": 2000, "cache_creation": 500, "output": 210}, cost: 5_895_000},
		{name: "generate content: thoughts", body: generateBody, build: func(u string, o ...client.Option) *client.Client { return client.Gemini(u, "sk-test", o...) },
			tokens: tokens{"input": 200, "cache_read": 600, "output": 214, "reasoning": 64}, cost: 3_254_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixtureWith(t, fixtureOptions{reasoningRate: 3.5})
			fx.captureContent, fx.payloads.enabled = true, true
			if got, _, ok := fx.ownPrice.CostNanos(tc.tokens); !ok || got != tc.cost {
				t.Fatalf("the rate sheet prices %v at %d (priced %v), want %d", tc.tokens, got, ok, tc.cost)
			}

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			receiver := &serialized{fx: fx}
			relay := httptest.NewServer(receiver)
			defer relay.Close()

			emitter := telemetry.New(telemetry.WithEndpoint(relay.URL+"/otlp"), telemetry.WithAPIKey(relayKey), telemetry.WithContent(true))
			defer emitter.Close(context.Background())
			c := tc.build(upstream.URL, client.WithTelemetry(emitter))
			req := &v1.Request{Model: v1.ModelRefs{"acme-large"}, Input: []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Say hello."}}}}}
			if tc.stream {
				s := must(c.GenerateStream(context.Background(), req))(t)
				for {
					if _, err := s.Recv(); err != nil {
						if !errors.Is(err, io.EOF) {
							t.Fatal(err)
						}
						break
					}
				}
				_ = s.Close()
			} else if _, err := c.Generate(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if err := emitter.Flush(context.Background()); err != nil {
				t.Fatal(err)
			}

			receiver.mu.Lock()
			defer receiver.mu.Unlock()
			if len(fx.events) != 1 {
				t.Fatalf("recorded %d usage events, want 1", len(fx.events))
			}
			ev := fx.events[0]
			if diff := cmp.Diff(tc.tokens, map[string]int64(ev.Tokens)); diff != "" {
				t.Errorf("tokens differ from what the proxied path stores (-want +got):\n%s", diff)
			}
			if ev.CostNanos == nil || *ev.CostNanos != tc.cost {
				t.Errorf("cost = %v, proxied path charges %d", ev.CostNanos, tc.cost)
			}
			if ev.FinishReason != "stop" || ev.Streamed != tc.stream || ev.Status != http.StatusOK || ev.ErrorKind != "" {
				t.Errorf("finish %q streamed %v status %d error %q", ev.FinishReason, ev.Streamed, ev.Status, ev.ErrorKind)
			}
			// The content event collapses into the same call and its content is stored, the same bytes whichever provider shape carried it.
			want := []payload.Record{{
				RequestID: ev.RequestID, Timestamp: ev.Timestamp,
				ProjectID: fx.project.Meta.ID, PrincipalID: fx.sa.Meta.ID, RelayKeyHash: fx.keyRow.Spec.KeyHash,
				RequestBody:  []byte(`{"gen_ai.input.messages":[{"parts":[{"content":"Say hello.","type":"text"}],"role":"user"}]}`),
				ResponseBody: []byte(`{"gen_ai.output.messages":[{"finish_reason":"stop","parts":[{"content":"Hello.","type":"text"}],"role":"assistant"}]}`),
			}}
			if diff := cmp.Diff(want, fx.payloads.records); diff != "" {
				t.Errorf("payload records (-want +got):\n%s", diff)
			}
		})
	}
}

// A direct call reported through the SDK is in the session it names, under the account of the key that reported it, and says nothing else about that session.
func TestSDKReportIsInItsSession(t *testing.T) {
	fx := newFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, chatCompletionsBody)
	}))
	defer upstream.Close()
	receiver := &serialized{fx: fx}
	relay := httptest.NewServer(receiver)
	defer relay.Close()
	emitter := telemetry.New(telemetry.WithEndpoint(relay.URL+"/otlp"), telemetry.WithAPIKey(relayKey))
	defer emitter.Close(context.Background())

	id := client.NewSessionID()
	req := &v1.Request{
		Model:         v1.ModelRefs{"acme-large"},
		Input:         []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Say hello."}}}},
		SessionConfig: &v1.SessionConfig{ID: id, ParentID: "parent", LastMessageID: "before", Seq: new(int64(3)), Title: new("A title"), Metadata: map[string]string{"k": "v"}},
	}
	if _, err := client.OpenAI(upstream.URL, "sk-test", client.WithTelemetry(emitter)).Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if err := emitter.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}

	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if len(fx.events) != 1 {
		t.Fatalf("recorded %d usage events, want 1", len(fx.events))
	}
	if ev := fx.events[0]; ev.ResponseID != "chatcmpl-1" || ev.LastMessageID != "" || ev.Seq != nil {
		t.Errorf("response_id %q last_message_id %q seq %v, want chatcmpl-1 alone", ev.ResponseID, ev.LastMessageID, ev.Seq)
	}
	sessions, err := usage.Sessions(fx.events, usage.SessionQuery{})
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v, want one", sessions, err)
	}
	s := sessions[0]
	if s.ID != id || s.AccountID != fx.keyRow.Spec.AccountID || s.Requests != 1 {
		t.Errorf("session %q in account %q with %d requests, want %q in %q with 1", s.ID, s.AccountID, s.Requests, id, fx.keyRow.Spec.AccountID)
	}
	if s.Title != "" || s.ParentID != "" || len(s.Metadata) != 0 {
		t.Errorf("session has title %q, parent %q and metadata %v, want none", s.Title, s.ParentID, s.Metadata)
	}
}
