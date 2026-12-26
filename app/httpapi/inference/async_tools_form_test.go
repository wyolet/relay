package inference

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/httpheader"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// claudesCallHistory is a call Claude made that started, reported progress and finished, sent with a tool and with FORM as async_tools.
const claudesCallHistory = `{"model":"test-model","request_config":{"translation":{"async_tools":"FORM"}},
	"tools":{"definitions":[{"type":"function","name":"shell","parameters":{"type":"object"}}]},
	"input":[
		{"type":"message","role":"user","content":"Run the tests."},
		{"type":"function_call","id":"toolu_1","call_id":"toolu_1","name":"shell","arguments":"{\"command\":\"make test\"}"},
		{"type":"function_call_output","call_id":"toolu_1","status":"in_progress"},
		{"type":"message","role":"assistant","content":"They are running."},
		{"type":"function_call_output","call_id":"toolu_1","status":"in_progress","running_seconds":600,"silent_seconds":59,"output":"120 of 228 done"},
		{"type":"message","role":"assistant","content":"Halfway."},
		{"type":"function_call_output","call_id":"toolu_1","status":"completed","running_seconds":905,"output":"ok"}]}`

func askingFor(form string) DispatchInput {
	return DispatchInput{Inbound: adapters.Canonical, Body: []byte(strings.Replace(claudesCallHistory, "FORM", form, 1)), ModelName: "test-model"}
}

// sentForm says which form a body has: "native" with three results and either async on the tool and on the call or Anthropic's wait tool, "fallback" with one result, two marked user messages and no async.
func sentForm(t *testing.T, body string) string {
	t.Helper()
	count := func(s string) int { return strings.Count(body, s) }
	results := count(`"type":"function_call_output"`) + count(`"role":"tool"`) + count(`"functionResponse":`) + count(`"type":"tool_result"`)
	marked := count(`call_time id=`) + count(`call_result id=`)
	switch {
	case (count(`"async":true`) == 2 || count(`"wait_20261101"`) == 1) && results == 3 && marked == 0:
		return "native"
	case count(`"async"`) == 0 && count(`"wait_20261101"`) == 0 && results == 1 && marked == 2:
		return "fallback"
	}
	t.Fatalf("body in neither form: %s", body)
	return ""
}

func TestDispatch_AsyncToolsForm(t *testing.T) {
	const (
		byShape = "async_tools=fallback; reason=unsupported_by_shape"
		byModel = "async_tools=fallback; reason=unsupported_by_model"
		byHost  = "async_tools=fallback; reason=not_known_on_host"
	)
	for _, tc := range []struct {
		name, asked   string
		host, model   string
		shape         adapters.Name
		reply         string
		form, warning string
	}{
		{"native, GPT-6 on Responses", "native", "openai", "gpt-6-astra", adapters.OpenAIResponses, "/openai/responses-text", "native", ""},
		{"auto, GPT-6 on Responses", "auto", "openai", "gpt-6-astra", adapters.OpenAIResponses, "/openai/responses-text", "fallback", ""},
		{"fallback, GPT-6 on Responses", "fallback", "openai", "gpt-6-astra", adapters.OpenAIResponses, "/openai/responses-text", "fallback", ""},
		{"native, GPT-5 on Responses", "native", "openai", "gpt-5.6-sol", adapters.OpenAIResponses, "/openai/responses-text", "fallback", byModel},
		{"native, GPT-6 on an unlisted host", "native", "gateway", "gpt-6-astra", adapters.OpenAIResponses, "/openai/responses-text", "fallback", byHost},
		{"native, GPT-6 on Chat Completions", "native", "openai", "gpt-6-astra", adapters.OpenAI, "/openai/chat-text", "fallback", byShape},
		{"native, Gemini", "native", "google", "gemini-4-argon", adapters.Gemini, "/gemini/text", "fallback", byShape},
		{"native, Claude", "native", "anthropic", "claude-opus-5", adapters.Anthropic, "/anthropic/text", "native", ""},
		{"native, Claude on Google Cloud", "native", "google-vertex", "claude-opus-5", adapters.VertexAnthropic, "/anthropic/text", "native", ""},
		{"auto, Claude", "auto", "anthropic", "claude-opus-5", adapters.Anthropic, "/anthropic/text", "fallback", ""},
		{"native, older Claude", "native", "anthropic", "claude-sonnet-4-6", adapters.Anthropic, "/anthropic/text", "fallback", byModel},
		{"native, Claude on an unlisted host", "native", "gateway", "claude-opus-5", adapters.Anthropic, "/anthropic/text", "fallback", byHost},
		{"fallback, Gemini", "fallback", "google", "gemini-4-argon", adapters.Gemini, "/gemini/text", "fallback", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+tc.reply))
			d, pr := buildHopsDeps(t, hopFixture{host: tc.host, url: url, adapter: tc.shape, upstreamName: tc.model, backend: map[string]string{"project": "p", "location": "l"}})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, askingFor(tc.asked))

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			_, body := last()
			if got := sentForm(t, body); got != tc.form {
				t.Errorf("%s form sent, want %s: %s", got, tc.form, body)
			}
			if got := strings.Join(w.Header().Values(httpheader.HeaderWarnings), "\n"); got != tc.warning {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

const asyncCallReply = `{"id":"r1","object":"response","status":"completed","model":"gpt-6-astra","output":[
	{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"{}","status":"completed","async":true}],
	"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`

const asyncCallStream = `event: response.created
data: {"type":"response.created","response":{"id":"r1","object":"response","status":"in_progress","model":"gpt-6-astra","output":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"","status":"in_progress","async":true}}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{}"}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"{}","status":"completed","async":true}}

event: response.completed
data: {"type":"response.completed","response":{"id":"r1","object":"response","status":"completed","model":"gpt-6-astra","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"{}","status":"completed","async":true}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}

`

// OpenAI's own form is what the model reads and writes; the harness sends and gets canonical, without the flag.
func TestDispatch_AsyncToolsNativeOnResponses(t *testing.T) {
	const rest = " This is not its result: leave it running and do not start a second copy. Its result will come as another output of this call."
	for _, tc := range []struct {
		name, contentType, reply string
		stream                   bool
	}{
		{"buffered", "application/json", asyncCallReply, false},
		{"streamed", "text/event-stream", asyncCallStream, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, last := answeringUpstream(t, tc.contentType, tc.reply)
			d, pr := buildHopsDeps(t, hopFixture{host: "openai", url: url, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"})
			useSpecs(&d, productionSpecs())
			in := askingFor("native")
			in.Stream = tc.stream

			w := dispatch(d, pr, in)

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			_, body := last()
			var sent struct{ Tools, Input any }
			if err := json.Unmarshal([]byte(body), &sent); err != nil {
				t.Fatal(err)
			}
			said := func(text string) object {
				return object{"type": "message", "role": "assistant", "content": []any{object{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": []any{}}}}
			}
			result := func(output string) object {
				return object{"type": "function_call_output", "call_id": "toolu_1", "output": output}
			}
			if diff := cmp.Diff(any([]any{object{"type": "function", "name": "shell", "parameters": object{"type": "object"}, "async": true}}), sent.Tools); diff != "" {
				t.Errorf("tools (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(any([]any{
				object{"type": "message", "role": "user", "content": []any{object{"type": "input_text", "text": "Run the tests."}}},
				object{"type": "function_call", "call_id": "toolu_1", "name": "shell", "arguments": `{"command":"make test"}`, "async": true},
				result("toolu_1 is still running." + rest),
				said("They are running."),
				result("toolu_1 has been running for 10 minutes and has not finished; it last printed something 59 seconds ago." + rest + "\nOutput so far:\n120 of 228 done"),
				said("Halfway."),
				result("ok"),
			}), sent.Input); diff != "" {
				t.Errorf("input (-want +got):\n%s", diff)
			}
			if got := w.Body.String(); !strings.Contains(got, `"call_id":"call_1"`) || strings.Contains(got, "async") {
				t.Errorf("answer %s, want the call without async", got)
			}
		})
	}
}

func TestDispatch_AsyncToolsNative_NothingStandsBetweenACallAndItsDirectOutput(t *testing.T) {
	const (
		late    = `{"type":"function_call_output","call_id":"c1","output":"LATE"}`
		direct  = `{"type":"function_call_output","call_id":"c2","output":"DIRECT"}`
		message = `{"type":"message","role":"user","content":"MESSAGE"}`
	)
	url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+"/openai/responses-text"))
	d, pr := buildHopsDeps(t, hopFixture{host: "openai", url: url, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"})
	useSpecs(&d, productionSpecs())
	for _, tc := range []struct {
		name string
		turn []string
		want [2]string
	}{
		{"late direct message", []string{late, direct, message}, [2]string{"LATE", "MESSAGE"}},
		{"late message direct", []string{late, message, direct}, [2]string{"LATE", "MESSAGE"}},
		{"direct late message", []string{direct, late, message}, [2]string{"LATE", "MESSAGE"}},
		{"direct message late", []string{direct, message, late}, [2]string{"MESSAGE", "LATE"}},
		{"message late direct", []string{message, late, direct}, [2]string{"MESSAGE", "LATE"}},
		{"message direct late", []string{message, direct, late}, [2]string{"MESSAGE", "LATE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := canonicalHistory(tc.turn...)
			in.ModelName = "test-model"
			in.Body = []byte(strings.Replace(string(in.Body), `{"model"`, `{"request_config":{"translation":{"async_tools":"native"}},"model"`, 1))
			if w := dispatch(d, pr, in); w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			_, body := last()
			var sent struct{ Input []json.RawMessage }
			if err := json.Unmarshal([]byte(body), &sent); err != nil {
				t.Fatal(err)
			}
			if len(sent.Input) != 7 {
				t.Fatalf("%d items, want 7: %s", len(sent.Input), body)
			}
			if got := strings.Count(body, `"async":true`); got != 2 {
				t.Errorf("%d calls with async, want both: %s", got, body)
			}
			for i, want := range []string{`"c2"`, "DIRECT", tc.want[0], tc.want[1]} {
				if got := string(sent.Input[3+i]); !strings.Contains(got, want) {
					t.Errorf("item %d = %s, want the one with %s", 3+i, got, want)
				}
			}
		})
	}
}

// keepingUpstream answers every request with status and reply; sent returns the bodies it got.
func keepingUpstream(t *testing.T, status int, reply string) (url string, sent func() []string) {
	t.Helper()
	bodies := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		var all []string
		for len(bodies) > 0 {
			all = append(all, <-bodies)
		}
		return all
	}
}

// Each host of a failover is sent the form meant for it, and the warning is about the host that answered.
func TestDispatch_AsyncToolsFormOfEachHop(t *testing.T) {
	const warning = "async_tools=fallback; reason=not_known_on_host"
	for _, tc := range []struct {
		first, second         string
		firstForm, secondForm string
		warning               string
	}{
		{"openai", "gateway", "native", "fallback", warning},
		{"gateway", "openai", "fallback", "native", ""},
	} {
		t.Run(tc.first+" fails", func(t *testing.T) {
			firstURL, firstSent := keepingUpstream(t, http.StatusInternalServerError, downReply)
			secondURL, secondSent := keepingUpstream(t, http.StatusOK, asyncCallReply)
			d, pr := buildHopsDeps(t,
				hopFixture{host: tc.first, url: firstURL, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"},
				hopFixture{host: tc.second, url: secondURL, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, askingFor("native"))

			first, second := firstSent(), secondSent()
			if w.Code != http.StatusOK || len(first) != 1 || len(second) != 1 {
				t.Fatalf("status %d, %d and %d calls: %s", w.Code, len(first), len(second), w.Body)
			}
			if got := [2]string{sentForm(t, first[0]), sentForm(t, second[0])}; got != [2]string{tc.firstForm, tc.secondForm} {
				t.Errorf("forms %v, want %s then %s", got, tc.firstForm, tc.secondForm)
			}
			if got := strings.Join(w.Header().Values(httpheader.HeaderWarnings), "\n"); got != tc.warning {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
			if got := w.Body.String(); !strings.Contains(got, `"call_id":"call_1"`) || strings.Contains(got, "async") {
				t.Errorf("answer %s, want the call without async", got)
			}
		})
	}
}

// unwritableNative is a translator that cannot write the native form.
type unwritableNative struct{ v1.Translator }

func (unwritableNative) SerializeRequestWithRules(*v1.Request, v1.WireRules) ([]byte, error) {
	return nil, errors.New("not writable")
}

func TestDispatch_AHopWhoseFormCannotBeWrittenIsNotCalled(t *testing.T) {
	firstURL, firstSent := keepingUpstream(t, http.StatusInternalServerError, downReply)
	secondURL, secondSent := keepingUpstream(t, http.StatusOK, asyncCallReply)
	d, pr := buildHopsDeps(t,
		hopFixture{host: "gateway", url: firstURL, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"},
		hopFixture{host: "openai", url: secondURL, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"})
	spec := *productionSpec(adapters.OpenAIResponses)
	spec.Translator = unwritableNative{spec.Translator}
	useSpecs(&d, adapter.NewRegistry(&spec, productionSpec(adapters.Canonical)))

	w := dispatch(d, pr, askingFor("native"))

	if first, second := firstSent(), secondSent(); len(first) != 1 || len(second) != 0 {
		t.Errorf("%d and %d calls, want 1 and 0: %v", len(first), len(second), second)
	}
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), strings.TrimSpace(downReply)) {
		t.Errorf("answer %d %s, want the first host's", w.Code, w.Body)
	}
}
