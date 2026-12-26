package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/httpheader"
)

// idFields names the member of each upstream shape's answer that holds its id.
var idFields = map[adapters.Name]string{
	adapters.OpenAI: "id", adapters.OpenAIResponses: "id", adapters.Anthropic: "id", adapters.VertexAnthropic: "id",
	adapters.Gemini: "responseId", adapters.VertexGemini: "responseId",
}

var upstreamIDs = map[adapters.Name]string{
	adapters.OpenAI: "c1", adapters.OpenAIResponses: "r1", adapters.Anthropic: "a1", adapters.VertexAnthropic: "a1",
	adapters.Gemini: "r1", adapters.VertexGemini: "r1",
}

const (
	anthropicIDStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"a1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	chatIDStream = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	responsesIDStream = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"object\":\"response\",\"model\":\"m\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"delta\":\"hello\"}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"hello\",\"annotations\":[]}]}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"object\":\"response\",\"model\":\"m\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"
)

// idStream is a streamed answer in each upstream shape.
var idStream = map[adapters.Name]string{
	adapters.OpenAI: chatIDStream, adapters.OpenAIResponses: responsesIDStream,
	adapters.Anthropic: anthropicIDStream, adapters.VertexAnthropic: anthropicIDStream,
	adapters.Gemini: vertexStream, adapters.VertexGemini: vertexStream,
}

// idRequests is a request in each inbound shape that answers with generated output.
var idRequests = map[adapters.Name]string{
	adapters.OpenAI:          `{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`,
	adapters.OpenAIResponses: `{"model":"test-model","input":"hi"}`,
	adapters.Anthropic:       `{"model":"test-model","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`,
}

func idRequest(shape adapters.Name, stream bool) string {
	if shape == adapters.Canonical {
		return canonicalBody("", map[bool]string{false: "sync", true: "stream"}[stream])
	}
	return strings.TrimSuffix(idRequests[shape], "}") + fmt.Sprintf(`,"stream":%v}`, stream)
}

// receivedID reads the response id a client of shape finds in an answer: the body's own when buffered, the first event that has one when streamed.
func receivedID(t *testing.T, shape adapters.Name, answer string) string {
	t.Helper()
	find := func(data string) string {
		var m struct {
			ID                string
			Message, Response struct{ ID string }
		}
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatalf("answer holds %q: %v", data, err)
		}
		return m.ID + m.Message.ID + m.Response.ID
	}
	if strings.HasPrefix(answer, "{") {
		return find(answer)
	}
	for line := range strings.Lines(answer) {
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if data = strings.TrimSpace(data); !ok || data == "[DONE]" {
			continue
		}
		if id := find(data); id != "" {
			return id
		}
	}
	return ""
}

func anonymousProxyRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	return r.WithContext(WithClassification(r.Context(), Classification{Mode: ModeProxyAnonymous, UpstreamAuth: "Bearer up", UpstreamHost: "upstream"}))
}

// Every inbound shape against every upstream shape, buffered and streamed, whole and cut after the first event, with the upstream's id and without one.
func TestResponseID_IsTheOneTheClientReceived(t *testing.T) {
	inbound := []adapters.Name{adapters.Canonical, adapters.OpenAI, adapters.OpenAIResponses, adapters.Anthropic}
	for _, upstream := range adapters.UpstreamBindingNames() {
		first, _, _ := strings.Cut(strings.ReplaceAll(idStream[upstream], "\r\n", "\n"), "\n\n")
		for _, in := range inbound {
			for _, tc := range []struct {
				name   string
				stream bool
				reply  string
			}{
				{"buffered", false, sessionReply[upstream]},
				{"streamed", true, idStream[upstream]},
				{"cut after the first event", true, first + "\n\n"},
			} {
				for _, sendsID := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s to %s %s id=%v", in, upstream, tc.name, sendsID), func(t *testing.T) {
						reply := tc.reply
						if !sendsID {
							reply = strings.ReplaceAll(reply, `"`+idFields[upstream]+`":"`+upstreamIDs[upstream]+`"`, `"x":0`)
						}
						d, pr, events, _ := sessionDeps(t, upstream, http.StatusOK, reply)
						w := post(d, pr, in, idRequest(in, tc.stream))
						if w.Code != http.StatusOK {
							t.Fatalf("status %d: %s", w.Code, w.Body)
						}
						want := receivedID(t, in, w.Body.String())
						if sendsID && want != upstreamIDs[upstream] {
							t.Fatalf("client received id %q, want the upstream's %q: %s", want, upstreamIDs[upstream], w.Body)
						}
						if got := events.next(t).ResponseID; got != want {
							t.Errorf("response_id = %q, the client received %q", got, want)
						}
					})
				}
			}
		}
	}
}

// The client's answer goes out before the usage record is built from the held last frame, and the record still has the id.
func TestResponseID_WithUsageEcho(t *testing.T) {
	oneFrame := strings.ReplaceAll(vertexReply, `"responseId":"r1"`, `"x":0`)
	for name, tc := range map[string]struct {
		stream bool
		reply  string
	}{
		"buffered":                {false, oneFrame},
		"streamed in one frame":   {true, "data: " + oneFrame + "\n\n"},
		"streamed in more frames": {true, strings.ReplaceAll(vertexStream, `"responseId":"r1"`, `"x":0`)},
	} {
		t.Run(name, func(t *testing.T) {
			d, pr, events, _ := sessionDeps(t, adapters.Gemini, http.StatusOK, tc.reply)
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(idRequest(adapters.Canonical, tc.stream)))
			r.Header.Set(httpheader.HeaderUsage, httpheader.UsageValueFull)
			w := httptest.NewRecorder()
			handleShape(d.Specs.Spec(adapters.Canonical), d, w, withNormalContext(r, pr))
			if !strings.Contains(w.Body.String(), `"relay_usage"`) {
				t.Fatalf("no usage echo: %s", w.Body)
			}
			want := receivedID(t, adapters.Canonical, w.Body.String())
			if got := events.next(t).ResponseID; got == "" || got != want {
				t.Errorf("response_id = %q, the client received %q", got, want)
			}
		})
	}
}

// An upstream may open its stream with a chunk whose id is empty. A client of the same shape gets the later chunks' id; a translated one gets the id relay made for the first.
func TestResponseID_FirstChunkWithoutAnID(t *testing.T) {
	stream := "data: {\"id\":\"\",\"object\":\"\",\"created\":0,\"model\":\"\",\"choices\":[],\"prompt_filter_results\":[]}\n\n" + chatIDStream
	for in, upstreams := range map[adapters.Name]bool{adapters.OpenAI: true, adapters.Canonical: false, adapters.Anthropic: false, adapters.OpenAIResponses: false} {
		d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, stream)
		w := post(d, pr, in, idRequest(in, true))
		want := receivedID(t, in, w.Body.String())
		if want == "" || (want == "c1") != upstreams {
			t.Fatalf("%s: client received %q: %s", in, want, w.Body)
		}
		if got := events.next(t).ResponseID; got != want {
			t.Errorf("%s: response_id = %q, the client received %q", in, got, want)
		}
	}
}

// Proxy mode forwards every answer unread.
func TestResponseID_ProxyMode(t *testing.T) {
	for shape := range idRequests {
		first, _, _ := strings.Cut(idStream[shape], "\n\n")
		for name, reply := range map[string]string{"buffered": sessionReply[shape], "streamed": idStream[shape], "cut": first + "\n\n"} {
			d, _, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, reply)
			w := httptest.NewRecorder()
			handleShape(d.Specs.Spec(shape), d, w, anonymousProxyRequest(idRequest(shape, name != "buffered")))
			if w.Code != http.StatusOK || w.Body.String() != reply {
				t.Fatalf("%s %s: status %d: %s", shape, name, w.Code, w.Body)
			}
			if got := events.next(t).ResponseID; got != upstreamIDs[shape] {
				t.Errorf("%s %s: response_id = %q, want %q", shape, name, got, upstreamIDs[shape])
			}
		}
	}
}

func TestResponseID_AbsentWithoutAnAnswer(t *testing.T) {
	const embeddings = `{"model":"test-model","input":"hi"}`
	ok := sessionReply[adapters.OpenAI]
	failed := `{"id":"err-1","error":{"message":"rejected"}}`
	for name, tc := range map[string]struct {
		status      int
		reply       string
		inbound     adapters.Name
		body        string
		wantRefused bool
	}{
		"refused model":                {http.StatusOK, ok, adapters.Canonical, strings.Replace(canonicalBody("", "sync"), "test-model", "missing", 1), true},
		"upstream error, forwarded":    {http.StatusBadRequest, failed, adapters.OpenAI, idRequest(adapters.OpenAI, false), true},
		"upstream error, streamed":     {http.StatusBadRequest, failed, adapters.OpenAI, idRequest(adapters.OpenAI, true), true},
		"upstream error, translated":   {http.StatusBadRequest, failed, adapters.Canonical, canonicalBody("", "sync"), true},
		"upstream error, after a key":  {http.StatusInternalServerError, failed, adapters.Canonical, canonicalBody("", "stream"), true},
		"answer that does not parse":   {http.StatusOK, `{"id":"c1","choices":5}`, adapters.Canonical, canonicalBody("", "sync"), true},
		"embeddings answer with an id": {http.StatusOK, `{"id":"embd-1","object":"list","data":[],"model":"m","usage":{"prompt_tokens":1,"total_tokens":1}}`, adapters.OpenAIEmbeddings, embeddings, false},
	} {
		t.Run(name, func(t *testing.T) {
			d, pr, events, _ := sessionDeps(t, adapters.OpenAI, tc.status, tc.reply)
			w := post(d, pr, tc.inbound, tc.body)
			if (w.Code >= 400) != tc.wantRefused {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if got := events.next(t).ResponseID; got != "" {
				t.Errorf("response_id = %q, want none", got)
			}
		})
	}
}

func TestResponseID_WebSocket(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.Gemini, http.StatusOK, strings.ReplaceAll(vertexStream, `"responseId":"r1"`, `"x":0`))
	conn, ctx := wsConn(t, d, pr)
	status, frames := wsExchange(t, ctx, conn, "f1", idRequest(adapters.Canonical, true))
	want := receivedID(t, adapters.Canonical, frames)
	if status != http.StatusOK || want == "" {
		t.Fatalf("status %d, id %q: %s", status, want, frames)
	}
	if got := events.next(t).ResponseID; got != want {
		t.Errorf("response_id = %q, the client received %q", got, want)
	}
}

// A client that leaves before it received the id has none on its record, although relay reads the rest of the upstream's answer; one that leaves after the first event keeps it.
func TestResponseID_ClientLeaves(t *testing.T) {
	for _, upstream := range []adapters.Name{adapters.OpenAI, adapters.OpenAIResponses, adapters.Anthropic, adapters.Gemini} {
		for _, in := range []adapters.Name{adapters.Canonical, adapters.OpenAI, adapters.OpenAIResponses, adapters.Anthropic} {
			for _, tc := range []struct {
				name               string
				stream, echo       bool
				receivesFirstEvent bool
			}{
				{"buffered, before the answer", false, false, false},
				{"streamed, before the first event", true, false, false},
				{"streamed, after the first event", true, false, true},
				{"buffered with usage echo, before the answer", false, true, false},
				{"streamed with usage echo, before the first event", true, true, false},
			} {
				t.Run(fmt.Sprintf("%s to %s %s", in, upstream, tc.name), func(t *testing.T) {
					d, pr, events, _ := sessionDeps(t, upstream, http.StatusOK, "")
					first, rest := "", sessionReply[upstream]
					if tc.stream {
						first, rest, _ = strings.Cut(strings.ReplaceAll(idStream[upstream], "\r\n", "\n"), "\n\n")
						first += "\n\n"
					}
					if !tc.receivesFirstEvent {
						first, rest = "", first+rest
					}
					left := make(chan struct{})
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						w.Header().Set("Content-Type", map[bool]string{false: "application/json", true: "text/event-stream"}[tc.stream])
						_, _ = io.WriteString(w, first)
						w.(http.Flusher).Flush()
						<-left
						_, _ = io.WriteString(w, rest)
					}))
					t.Cleanup(up.Close)
					setHostSpec(t, d.Catalog, host.Spec{BaseURL: up.URL, Backend: vertexBackend})

					ctx, leave := context.WithCancel(t.Context())
					r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(idRequest(in, tc.stream))).WithContext(ctx)
					if tc.echo {
						r.Header.Set(httpheader.HeaderUsage, httpheader.UsageValueFull)
					}
					w := &leavingWriter{ResponseRecorder: httptest.NewRecorder(), leave: func() { leave(); close(left) }, afterBody: tc.receivesFirstEvent}
					if !tc.receivesFirstEvent {
						time.AfterFunc(20*time.Millisecond, func() { leave(); close(left) })
					}
					handleShape(d.Specs.Spec(in), d, w, withNormalContext(r, pr))
					want := ""
					if tc.receivesFirstEvent {
						want = receivedID(t, in, w.atLeave)
					}
					ev := events.next(t)
					if ev.ResponseID != want {
						t.Errorf("response_id = %q, the client received %q before it left", ev.ResponseID, want)
					}
				})
			}
		}
	}
}

// leavingWriter is a client that leaves once it has received the first part of the body.
type leavingWriter struct {
	*httptest.ResponseRecorder
	leave     func()
	afterBody bool
	atLeave   string
}

func (w *leavingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if w.afterBody && w.atLeave == "" {
		w.atLeave = w.Body.String()
		w.leave()
	}
	return n, err
}

// refusingWriter is a client whose connection fails on the first byte of the body.
type refusingWriter struct{ *httptest.ResponseRecorder }

func (refusingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestResponseID_FailedWrite(t *testing.T) {
	for _, stream := range []bool{false, true} {
		reply := sessionReply[adapters.OpenAI]
		if stream {
			reply = idStream[adapters.OpenAI]
		}
		for name, in := range map[string]adapters.Name{"translated": adapters.Anthropic, "unread": adapters.OpenAI, "proxy mode": adapters.OpenAI} {
			t.Run(fmt.Sprintf("%s stream=%v", name, stream), func(t *testing.T) {
				d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, reply)
				body := idRequest(in, stream)
				r := withNormalContext(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), pr)
				if name == "proxy mode" {
					r = anonymousProxyRequest(body)
				}
				handleShape(d.Specs.Spec(in), d, refusingWriter{httptest.NewRecorder()}, r)
				if got := events.next(t).ResponseID; got != "" {
					t.Errorf("response_id = %q, the client received nothing", got)
				}
			})
		}
	}
}
