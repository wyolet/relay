package inference

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/kv"
	"github.com/wyolet/relay/pkg/lifecycle"
	usagefile "github.com/wyolet/relay/pkg/usage/file"
	usagevalkey "github.com/wyolet/relay/pkg/usage/valkey"
)

const fullSessionConfig = `{"id":"s-2","parent_id":"s-1","last_message_id":"msg_1","seq":21,"title":"A title","metadata":{"project":"p"}}`

// sentUpstream is one request as the fake upstream received it.
type sentUpstream struct {
	URL    string
	Header http.Header
	Body   string
}

// sessionReply is a buffered answer in each upstream shape.
var sessionReply = map[adapters.Name]string{
	adapters.OpenAI:          `{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
	adapters.OpenAIResponses: `{"id":"r1","object":"response","status":"completed","model":"m","output":[{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`,
	adapters.Anthropic:       `{"id":"a1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
	adapters.VertexAnthropic: `{"id":"a1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
	adapters.Gemini:          vertexReply,
	adapters.VertexGemini:    vertexReply,
}

// sessionDeps is the dispatch fixture with the production shapes: test-model bound through shape to an upstream that records what it receives, and the usage producers the composition root registers.
func sessionDeps(t *testing.T, shape adapters.Name, status int, reply string) (Deps, *Principal, usageCapture, func() []sentUpstream) {
	t.Helper()
	got := make(chan sentUpstream, 16)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- sentUpstream{r.URL.String(), r.Header, string(b)}
		contentType := "text/event-stream"
		if strings.HasPrefix(reply, "{") {
			contentType = "application/json"
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(up.Close)

	cat, pr := buildDispatchCatalog(t, "upstream", shape)
	setHostSpec(t, cat, host.Spec{BaseURL: up.URL, Backend: vertexBackend})
	d := buildRunnableDeps(t, cat)
	useSpecs(&d, productionSpecs())
	events := make(usageCapture, 16)
	reg := lifecycle.New()
	reg.RegisterHook(usagelog.NewUsageHook(nil, ""))
	reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, ""))
	reg.RegisterCollector(events)
	d.Lifecycle, d.Pipeline.Lifecycle, d.Proxy.Lifecycle = reg, reg, reg
	return d, pr, events, func() []sentUpstream {
		var out []sentUpstream
		for len(got) > 0 {
			out = append(out, <-got)
		}
		return out
	}
}

// post sends body to the route of shape as pr.
func post(d Deps, pr *Principal, shape adapters.Name, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	handleShape(d.Specs.Spec(shape), d, w, withNormalContext(r, pr))
	return w
}

func canonicalBody(session, mode string) string {
	body := `{"model":"test-model","input":"hi","instructions":"be brief","output_mode":"` + mode + `"`
	if session != "" {
		body += `,"session_config":` + session
	}
	return body + `}`
}

// sessionFields is what a usage record says about its session.
type sessionFields struct {
	ID, Last string
	Seq      *int64
	Shape    string
}

func sessionOf(ev usagelog.Event) sessionFields {
	return sessionFields{ev.SessionID, ev.LastMessageID, ev.Seq, ev.RequestShape}
}

var fullSessionFields = sessionFields{ID: "s-2", Last: "msg_1", Seq: new(int64(21)), Shape: "canonical"}

// session_config reaches the usage record and nothing else: the upstream receives the same request with it and without it.
func TestSessionConfig_RecordedAndKeptFromTheUpstream(t *testing.T) {
	for _, shape := range adapters.UpstreamBindingNames() {
		for _, mode := range []string{"sync", "stream"} {
			for _, capture := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s capture=%v", shape, mode, capture), func(t *testing.T) {
					d, pr, events, received := sessionDeps(t, shape, http.StatusOK, sessionReply[shape])
					rekey(t, d.Catalog, func(k *key.Key) { k.Spec.PayloadLoggingEnabled = capture })

					var records []sessionFields
					for _, session := range []string{"", fullSessionConfig} {
						if w := post(d, pr, adapters.Canonical, canonicalBody(session, mode)); w.Code != http.StatusOK {
							t.Fatalf("status %d: %s", w.Code, w.Body)
						}
						records = append(records, sessionOf(events.next(t)))
					}
					if diff := cmp.Diff([]sessionFields{{Shape: "canonical"}, fullSessionFields}, records); diff != "" {
						t.Errorf("records (-want +got):\n%s", diff)
					}
					sent := received()
					if len(sent) != 2 {
						t.Fatalf("%d upstream requests, want 2", len(sent))
					}
					if diff := cmp.Diff(sent[0], sent[1]); diff != "" {
						t.Errorf("upstream request (-without +with session_config):\n%s", diff)
					}
				})
			}
		}
	}
}

func TestSessionConfig_BadValueIsRefusedBeforeTheUpstream(t *testing.T) {
	d, pr, _, received := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	conn, ctx := wsConn(t, d, pr)
	for field, session := range map[string]string{
		"session_config.id":        `{"id":"` + strings.Repeat("x", 257) + `"}`,
		"session_config.parent_id": `{"id":"s","parent_id":7}`,
		"session_config.title":     `{"id":"s","title":["t"]}`,
		"session_config.metadata":  `{"id":"s","metadata":{"a":1}}`,
	} {
		t.Run(field, func(t *testing.T) {
			body := canonicalBody(session, "sync")
			w := post(d, pr, adapters.Canonical, body)
			if env := envelopeOf(t, w); w.Code != http.StatusBadRequest || !strings.Contains(env.Message, field+":") {
				t.Errorf("HTTP answered %d %q, want 400 naming %s", w.Code, env.Message, field)
			}
			status, frame := wsExchange(t, ctx, conn, field, body)
			if status != http.StatusBadRequest || !strings.Contains(frame, field+":") {
				t.Errorf("WebSocket answered %d %s, want 400 naming %s", status, frame, field)
			}
		})
	}
	if sent := received(); len(sent) != 0 {
		t.Errorf("the upstream was called: %+v", sent)
	}
}

func TestSessionConfig_BadPointersAreLeftOffTheRecord(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	conn, ctx := wsConn(t, d, pr)
	for name, session := range map[string]string{
		"numeric last_message_id": `{"id":"s","last_message_id":7}`,
		"negative seq":            `{"id":"s","seq":-1}`,
		"string seq":              `{"id":"s","seq":"x"}`,
	} {
		body := canonicalBody(session, "sync")
		want := sessionFields{ID: "s", Shape: "canonical"}
		if w := post(d, pr, adapters.Canonical, body); w.Code != http.StatusOK {
			t.Fatalf("%s: HTTP status %d: %s", name, w.Code, w.Body)
		}
		if diff := cmp.Diff(want, sessionOf(events.next(t))); diff != "" {
			t.Errorf("%s: HTTP record (-want +got):\n%s", name, diff)
		}
		if status, frame := wsExchange(t, ctx, conn, name, body); status != http.StatusOK {
			t.Fatalf("%s: WebSocket status %d: %s", name, status, frame)
		}
		if diff := cmp.Diff(want, sessionOf(events.next(t))); diff != "" {
			t.Errorf("%s: WebSocket record (-want +got):\n%s", name, diff)
		}
	}
}

func TestSessionConfig_KeptWhenTheRequestFails(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusBadRequest, upstreamErrorBody)
	body := canonicalBody(fullSessionConfig, "sync")
	for name, body := range map[string]string{
		"upstream error":           body,
		"refused model":            strings.Replace(body, "test-model", "missing", 1),
		"bad translation":          strings.Replace(body, `"input":"hi"`, `"input":5`, 1),
		"key in other letter case": strings.Replace(body, "session_config", "Session_Config", 1),
	} {
		if w := post(d, pr, adapters.Canonical, body); w.Code < 400 {
			t.Fatalf("%s: status %d", name, w.Code)
		}
		if diff := cmp.Diff(fullSessionFields, sessionOf(events.next(t))); diff != "" {
			t.Errorf("%s: record (-want +got):\n%s", name, diff)
		}
	}
}

// inboundBodies is a small request in each inbound shape.
var inboundBodies = map[adapters.Name]string{
	adapters.Canonical:        `{"model":"test-model","input":"hi"}`,
	adapters.OpenAI:           `{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`,
	adapters.OpenAIResponses:  `{"model":"test-model","input":"hi"}`,
	adapters.OpenAIEmbeddings: `{"model":"test-model","input":"hi"}`,
	adapters.Anthropic:        `{"model":"test-model","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`,
}

func TestUsageEvent_RequestShapeIsTheClients(t *testing.T) {
	for _, spec := range productionSpecs().Specs() {
		if _, ok := inboundBodies[spec.Name]; !ok && len(spec.InboundPaths) > 0 {
			t.Errorf("no request for inbound shape %s", spec.Name)
		}
	}
	for shape, body := range inboundBodies {
		t.Run(string(shape), func(t *testing.T) {
			d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
			if w := post(d, pr, shape, body); w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if got := events.next(t).RequestShape; got != string(shape) {
				t.Errorf("request_shape = %q, want %q", got, shape)
			}

			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			r = r.WithContext(WithClassification(r.Context(), Classification{Mode: ModeProxyAnonymous, UpstreamAuth: "Bearer up", UpstreamHost: "upstream"}))
			w := httptest.NewRecorder()
			handleShape(d.Specs.Spec(shape), d, w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("proxy mode: status %d: %s", w.Code, w.Body)
			}
			if got := events.next(t).RequestShape; got != string(shape) {
				t.Errorf("proxy mode: request_shape = %q, want %q", got, shape)
			}
		})
	}
}

// With capture off no text of a request or its answer is stored: not in the usage file, nor in a key or value of the Valkey store. The other two backends store columns of the same record.
func TestUsageEvent_HoldsNoRequestText(t *testing.T) {
	const marker = "MARKER-7f3a"
	answer := `{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"` + marker + `","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"q\":\"` + marker + `\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	input := `[{"type":"message","role":"user","content":"` + marker + `"},{"type":"function_call","call_id":"call_1","name":"f","arguments":"{\"q\":\"` + marker + `\"}"},{"type":"function_call_output","call_id":"call_1","output":"` + marker + `"}]`
	good := strings.Replace(canonicalBody(fullSessionConfig, "sync"), `"hi"`, input, 1)
	for name, tc := range map[string]struct {
		status      int
		reply, body string
	}{
		"answered":            {http.StatusOK, answer, good},
		"upstream error":      {http.StatusBadRequest, `{"error":{"message":"` + marker + `"}}`, good},
		"refused session":     {http.StatusOK, answer, strings.Replace(good, `"A title"`, `["`+marker+`"]`, 1)},
		"refused model":       {http.StatusOK, answer, strings.Replace(good, "test-model", "missing", 1)},
		"unusable tool input": {http.StatusOK, answer, strings.Replace(good, `"output":"`, `"output":5,"x":"`, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			d, pr, events, _ := sessionDeps(t, adapters.OpenAI, tc.status, tc.reply)
			post(d, pr, adapters.Canonical, tc.body)
			ev := events.next(t)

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
}
