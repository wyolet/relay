package inference

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/httpheader"
	"github.com/wyolet/relay/pkg/lifecycle"
	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	callStillRuns = `{"model":"test-model","input":[
		{"type":"message","role":"user","content":"Run the tests."},
		{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","status":"in_progress","output":"120 of 228 done"}]}`
	callFinished = `{"model":"test-model","input":[
		{"type":"message","role":"user","content":"Run the tests."},
		{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","status":"in_progress"},
		{"type":"function_call_output","call_id":"c1","status":"completed","output":"ok"}]}`
)

// Whether a call runs decides only how a normal end is named, and the response, the relay_usage block and the usage record name it alike.
func TestDispatch_FinishReasonTellsThatACallRuns(t *testing.T) {
	for _, shape := range []adapters.Name{adapters.OpenAI, adapters.OpenAIResponses, adapters.Anthropic, adapters.Gemini} {
		refusalDir, refusal := pairReplyDir(t, shape, "refusal"), v1.FinishReasonRefusal
		if shape == adapters.Gemini {
			// The recorded safety stream holds text its buffered reply does not.
			refusalDir, refusal = shapePairsDir+"/replies/gemini/blocked", v1.FinishReasonContentFilter
		}
		text := pairReplyDir(t, shape, textReply)
		type exchange struct {
			name, history, replyDir string
			want                    v1.FinishReason
		}
		exchanges := []exchange{
			{"plain end while a call runs", callStillRuns, text, v1.FinishReasonWaiting},
			{"plain end with nothing running", callFinished, text, v1.FinishReasonStop},
			{"new tool call", callStillRuns, pairReplyDir(t, shape, "tool_calls"), v1.FinishReasonToolCalls},
			{"cut off", callStillRuns, pairReplyDir(t, shape, "cut_off"), v1.FinishReasonLength},
			{"refused", callStillRuns, refusalDir, refusal},
		}
		if shape == adapters.OpenAI {
			// OpenAI ends the call of a function that tool_choice forces with stop.
			exchanges = append(exchanges, exchange{"new tool call that was forced", callStillRuns, shapePairsDir + "/replies/openai/forced-call", v1.FinishReasonToolCalls})
		}
		for _, tc := range exchanges {
			t.Run(string(shape)+"/"+tc.name, func(t *testing.T) {
				buffered := canonicalAnswer(t, shape, tc.replyDir, tc.history, false)
				streamed := canonicalAnswer(t, shape, tc.replyDir, tc.history, true)
				for mode, got := range map[string]answer{"buffered": buffered, "streamed": streamed} {
					want := answer{response: got.response, finish: tc.want, echoed: tc.want, recorded: string(tc.want)}
					if diff := cmp.Diff(want, got, cmp.AllowUnexported(answer{})); diff != "" {
						t.Errorf("%s finish reasons (-want +got):\n%s", mode, diff)
					}
				}
				if diff := cmp.Diff(buffered.response, streamed.response); diff != "" {
					t.Errorf("events put together differ from the buffered response (-buffered +streamed):\n%s", diff)
				}
			})
		}
	}
}

// The form the history is sent in does not change how the turn's end is named.
func TestDispatch_FinishReasonInOpenAIsOwnForm(t *testing.T) {
	const native = `{"request_config":{"translation":{"async_tools":"native"}},"tools":{"definitions":[{"type":"function","name":"shell","parameters":{"type":"object"}}]},`
	hop := hopFixture{host: "openai", adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"}
	for _, tc := range []struct {
		name, history, reply string
		want                 v1.FinishReason
	}{
		{"plain end while a call runs", callStillRuns, textReply, v1.FinishReasonWaiting},
		{"plain end with nothing running", callFinished, textReply, v1.FinishReasonStop},
		{"new tool call", callStillRuns, "tool_calls", v1.FinishReasonToolCalls},
	} {
		for mode, stream := range map[string]bool{"buffered": false, "streamed": true} {
			t.Run(tc.name+", "+mode, func(t *testing.T) {
				got, sent := answerFrom(t, hop, pairReplyDir(t, hop.adapter, tc.reply), native+tc.history[1:], stream)
				if !strings.Contains(sent, `"async":true`) {
					t.Fatalf("not sent in the native form: %s", sent)
				}
				want := answer{response: got.response, finish: tc.want, echoed: tc.want, recorded: string(tc.want)}
				if diff := cmp.Diff(want, got, cmp.AllowUnexported(answer{})); diff != "" {
					t.Errorf("finish reasons (-want +got):\n%s", diff)
				}
			})
		}
	}
}

// answer is what one request's finish reason was in the response, in its relay_usage block and in the usage record. response is the rest of the response, without the ids.
type answer struct {
	response string
	finish   v1.FinishReason
	echoed   v1.FinishReason
	recorded string
}

func canonicalAnswer(t *testing.T, shape adapters.Name, replyDir, body string, stream bool) answer {
	t.Helper()
	got, _ := answerFrom(t, hopFixture{host: "somewhere", adapter: shape}, replyDir, body, stream)
	return got
}

// answerFrom sends body to a host that answers with the recorded reply, and returns the answer and what the host was sent.
func answerFrom(t *testing.T, hop hopFixture, replyDir, body string, stream bool) (got answer, sent string) {
	t.Helper()
	file, contentType := "response.json", "application/json"
	if stream {
		file, contentType = "stream.sse", "text/event-stream"
	}
	reply, err := os.ReadFile(filepath.Join(replyDir, file))
	if err != nil {
		t.Fatal(err)
	}
	url, last := answeringUpstream(t, contentType, string(reply))
	hop.url = url
	d, pr := buildHopsDeps(t, hop)
	useSpecs(&d, productionSpecs())
	events := make(usageCapture, 1)
	reg := lifecycle.New()
	reg.RegisterHook(usagelog.NewUsageHook(nil, ""))
	reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(nil, ""))
	reg.RegisterCollector(events)
	d.Lifecycle, d.Pipeline.Lifecycle = reg, reg

	r := withNormalContext(httptest.NewRequest(http.MethodPost, "/", nil), pr)
	r.Header.Set(httpheader.HeaderUsage, httpheader.UsageValueFull)
	w := httptest.NewRecorder()
	Dispatch(d, w, r, DispatchInput{Inbound: adapters.Canonical, Body: []byte(body), ModelName: "test-model", Stream: stream})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}

	var resp *v1.Response
	if stream {
		resp = assembleStream(t, w.Body.Bytes())
	} else if resp, err = v1.ParseResponse(w.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if resp.RelayUsage == nil {
		t.Fatalf("no relay_usage block in %s", w.Body)
	}
	_, sent = last()
	return answer{
		response: withoutIDs(t, resp),
		finish:   resp.FinishReason,
		echoed:   resp.RelayUsage.FinishReason,
		recorded: events.next(t).FinishReason,
	}, sent
}

func pairReplyDir(t *testing.T, shape adapters.Name, name string) string {
	t.Helper()
	for _, r := range pairReplies[shape] {
		if r.name == name {
			return r.dir
		}
	}
	t.Fatalf("no reply %s in shape %s", name, shape)
	return ""
}

func assembleStream(t *testing.T, body []byte) *v1.Response {
	t.Helper()
	resp := &v1.Response{}
	for _, frame := range splitCanonFrames(body) {
		event, data, _ := v1.ParseSSEChunk(frame)
		switch event {
		case v1.EventItemCompleted:
			var ev v1.ItemCompletedEvent
			if err := json.Unmarshal(data, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Index != len(resp.Output) {
				t.Errorf("item %d has index %d", len(resp.Output), ev.Index)
			}
			resp.Output = append(resp.Output, ev.Item)
		case v1.EventGenerationCompleted:
			var ev v1.GenerationCompletedEvent
			if err := json.Unmarshal(data, &ev); err != nil {
				t.Fatal(err)
			}
			resp.Status, resp.FinishReason, resp.IncompleteDetails, resp.RelayUsage = ev.Status, ev.FinishReason, ev.IncompleteDetails, ev.RelayUsage
		}
	}
	return resp
}

// withoutIDs renders the status and the output of resp. The recorded replies of a shape carry other ids streamed than buffered.
func withoutIDs(t *testing.T, resp *v1.Response) string {
	t.Helper()
	var out strings.Builder
	out.WriteString(string(resp.Status))
	if resp.IncompleteDetails != nil {
		out.WriteString(" " + resp.IncompleteDetails.Reason)
	}
	for _, it := range resp.Output {
		switch v := it.(type) {
		case *v1.Message:
			out.WriteString("\nmessage")
			for _, p := range v.Content {
				if text, ok := p.(*v1.OutputTextPart); ok {
					out.WriteString(" " + text.Text)
				}
			}
		case *v1.FunctionCall:
			out.WriteString("\ncall " + v.Name + " " + v.Arguments)
		default:
			t.Errorf("unexpected item %T", it)
		}
	}
	return out.String()
}
