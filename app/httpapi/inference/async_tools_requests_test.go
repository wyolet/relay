package inference

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/httpheader"
)

const (
	waitToolRequest = `{"model":"test-model","max_tokens":64,"tools":[{"name":"run_tests","input_schema":{"type":"object"}},{"type":"wait_20261101","name":"wait","max_wait_seconds":600}],
		"messages":[{"role":"user","content":"Run the tests."}]}`
	runningResultRequest = `{"model":"test-model","max_tokens":64,"tools":[{"name":"run_tests","input_schema":{"type":"object"}}],
		"messages":[{"role":"user","content":"Run the tests."},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"run_tests","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Started job 12.","status":"running"}]}]}`
	lateResultRequest = `{"model":"test-model","max_tokens":64,"tools":[{"name":"run_tests","input_schema":{"type":"object"}}],
		"messages":[{"role":"user","content":"Run the tests."},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"run_tests","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Started job 12."}]},
		{"role":"assistant","content":"They are running."},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"227 passed","status":"completed"}]}]}`
	waitCallReply  = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[{"type":"text","text":"They are running."},{"type":"tool_use","id":"toolu_2","name":"wait","input":{"timeout_seconds":120}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	waitCallStream = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_2\",\"name\":\"wait\",\"input\":{}}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
)

var anthropicAsyncRequests = map[string]string{"wait tool": waitToolRequest, "running result": runningResultRequest, "late result": lateResultRequest}

func messagesRequest(body string) DispatchInput {
	return DispatchInput{Inbound: adapters.Anthropic, Body: []byte(body), ModelName: "test-model"}
}

func TestDispatch_AnthropicAsyncToolsAreRefusedWhereNoHostTakesThem(t *testing.T) {
	const refusal = `{"type":"error","error":{"type":"invalid_request_error","message":"model \"test-model\" does not support async tools"}}`
	for route, hop := range map[string]hopFixture{
		"GPT":                              {host: "openai", adapter: adapters.OpenAI, upstreamName: "gpt-6-astra"},
		"Gemini":                           {host: "google", adapter: adapters.Gemini, upstreamName: "gemini-4-argon"},
		"GPT on an unlisted Messages host": {host: "gateway", adapter: adapters.Anthropic, upstreamName: "gpt-6-astra"},
		"older Claude, listed host":        {host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-haiku-4-5"},
		"older Claude, unlisted host":      {host: "gateway", adapter: adapters.Anthropic, upstreamName: "claude-haiku-4-5"},
		"Claude the platform lacks":        {host: "amazon-bedrock", adapter: adapters.Anthropic, upstreamName: "claude-opus-5-6"},
		"Claude in another shape":          {host: "gateway", adapter: adapters.OpenAI, upstreamName: "claude-opus-5"},
	} {
		for use, body := range anthropicAsyncRequests {
			t.Run(route+"/"+use, func(t *testing.T) {
				url, sent := keepingUpstream(t, http.StatusOK, waitCallReply)
				hop.url = url
				d, pr := buildHopsDeps(t, hop)
				useSpecs(&d, productionSpecs())
				outcomes := watchOutcomes(&d)

				w := dispatch(d, pr, messagesRequest(body))

				if w.Code != http.StatusBadRequest {
					t.Errorf("status %d, want 400", w.Code)
				}
				wantJSON(t, "answer", w.Body.String(), refusal)
				if got := w.Header().Get(HeaderOrigin); got != "relay" {
					t.Errorf("origin %q, want relay", got)
				}
				if got := w.Header().Get(httpheader.HeaderShouldRetry); got != "false" {
					t.Errorf("should-retry %q, want false", got)
				}
				if got := sent(); len(got) != 0 {
					t.Errorf("the upstream was called: %v", got)
				}
				wantOutcome(t, outcomes, outcome{Status: http.StatusBadRequest, Kind: "async_tools_unsupported", Message: `model "test-model" does not support async tools`})
			})
		}
	}
}

func TestDispatch_AnthropicAsyncToolsPassUntouched(t *testing.T) {
	for _, host := range []string{"anthropic", "gateway"} {
		for use, body := range anthropicAsyncRequests {
			for _, reply := range []struct {
				contentType, body string
				stream            bool
			}{{"application/json", waitCallReply, false}, {"text/event-stream", waitCallStream, true}} {
				t.Run(host+"/"+use+"/"+reply.contentType, func(t *testing.T) {
					body := strings.Replace(body, "test-model", "claude-opus-5", 1)
					url, last := answeringUpstream(t, reply.contentType, reply.body)
					d, pr := buildHopsDeps(t, hopFixture{host: host, url: url, adapter: adapters.Anthropic, upstreamName: "claude-opus-5"})
					useSpecs(&d, productionSpecs())
					in := messagesRequest(body)
					in.Stream = reply.stream

					w := dispatch(d, pr, in)

					if w.Code != http.StatusOK || w.Body.String() != reply.body {
						t.Errorf("answer %d %s, want the upstream's", w.Code, w.Body)
					}
					if _, got := last(); got != body {
						t.Errorf("sent %s\nwant %s", got, body)
					}
				})
			}
		}
	}
}

func TestDispatch_AnthropicAsyncToolsReachClaudeOnVertex(t *testing.T) {
	url, last := answeringUpstream(t, "application/json", waitCallReply)
	d, pr := buildHopsDeps(t, hopFixture{host: "google-vertex", url: url, adapter: adapters.VertexAnthropic, upstreamName: "claude-opus-5", backend: map[string]string{"project": "p", "location": "global"}})
	useSpecs(&d, productionSpecs())

	w := dispatch(d, pr, messagesRequest(runningResultRequest))

	if w.Code != http.StatusOK || w.Body.String() != waitCallReply {
		t.Errorf("answer %d %s, want the upstream's", w.Code, w.Body)
	}
	if _, got := last(); !strings.Contains(got, `"status":"running"`) {
		t.Errorf("sent %s, want the running result", got)
	}
}

func TestDispatch_AnthropicAsyncToolsUseOnlyTheHopsThatTakeThem(t *testing.T) {
	claude := hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"}
	for name, other := range map[string]hopFixture{
		"another shape":    {host: "gateway", adapter: adapters.OpenAI, upstreamName: "claude-opus-5"},
		"a platform lacks": {host: "amazon-bedrock", adapter: adapters.Anthropic, upstreamName: "claude-opus-5-6"},
	} {
		for _, claudeFirst := range []bool{true, false} {
			order := map[bool]string{true: "first", false: "second"}[claudeFirst]
			t.Run(name+"/supporting host "+order, func(t *testing.T) {
				claudeURL, claudeSent := keepingUpstream(t, http.StatusInternalServerError, downReply)
				otherURL, otherSent := keepingUpstream(t, http.StatusOK, waitCallReply)
				claude, other := claude, other
				claude.url, other.url = claudeURL, otherURL
				hops := []hopFixture{claude, other}
				if !claudeFirst {
					hops = []hopFixture{other, claude}
				}
				d, pr := buildHopsDeps(t, hops...)
				useSpecs(&d, productionSpecs())

				w := dispatch(d, pr, messagesRequest(runningResultRequest))

				if w.Code != http.StatusInternalServerError {
					t.Errorf("status %d, want the supporting host's 500", w.Code)
				}
				if got := claudeSent(); len(got) != 1 || !strings.Contains(got[0], `"status":"running"`) {
					t.Errorf("the supporting host got %v, want the request once", got)
				}
				if got := otherSent(); len(got) != 0 {
					t.Errorf("the other host was called: %v", got)
				}
			})
		}
	}
}

func TestDispatch_AFinishedFirstResultIsTranslated(t *testing.T) {
	for status, want := range map[string]string{"completed": `"content":"227 passed"`, "failed": `"content":"This tool call failed.\n227 passed"`} {
		t.Run(status, func(t *testing.T) {
			url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+"/openai/chat-text"))
			d, pr := buildHopsDeps(t, hopFixture{host: "openai", url: url, adapter: adapters.OpenAI, upstreamName: "gpt-6-astra"})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, messagesRequest(strings.NewReplacer(`"running"`, `"`+status+`"`, "Started job 12.", "227 passed").Replace(runningResultRequest)))

			if _, got := last(); w.Code != http.StatusOK || !strings.Contains(got, want) {
				t.Errorf("status %d, sent %s, want %s", w.Code, got, want)
			}
		})
	}
}

// A body is searched for async tools only when the answer can change where it goes.
func TestDispatch_SearchesForAsyncToolsOnlyWhenItMatters(t *testing.T) {
	claude := hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"}
	for name, tc := range map[string]struct {
		hops     []hopFixture
		searched bool
	}{
		"every hop takes them":           {[]hopFixture{claude, {host: "gateway", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"}}, false},
		"other hops are in other shapes": {[]hopFixture{claude, {host: "google", adapter: adapters.Gemini}}, false},
		"a later hop does not":           {[]hopFixture{claude, {host: "amazon-bedrock", adapter: adapters.Anthropic, upstreamName: "claude-opus-5-6"}}, true},
		"the first hop translates":       {[]hopFixture{{host: "google", adapter: adapters.Gemini}, claude}, true},
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := answeringUpstream(t, "application/json", waitCallReply)
			for i := range tc.hops {
				tc.hops[i].url = url
			}
			d, pr := buildHopsDeps(t, tc.hops...)
			searched := false
			spec := *productionSpec(adapters.Anthropic)
			declared := *spec.AsyncTools
			declared.Used = func([]byte) bool { searched = true; return false }
			spec.AsyncTools = &declared
			useSpecs(&d, adapter.NewRegistry(&spec, productionSpec(adapters.Gemini)))

			_ = dispatch(d, pr, messagesRequest(`{"model":"test-model","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))

			if searched != tc.searched {
				t.Errorf("searched %v, want %v", searched, tc.searched)
			}
		})
	}
}

func TestDispatch_ProxyModeForwardsAsyncToolsToAnyModel(t *testing.T) {
	up, got := recordingUpstream(t)
	d, pr, _ := proxyStreamDeps(t, up.URL)
	useSpecs(&d, productionSpecs())
	for use, body := range anthropicAsyncRequests {
		w := serveProxyShape(d, proxyShapeCall{principal: pr, body: strings.NewReader(body), length: int64(len(body))})
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", use, w.Code, w.Body)
		}
		if g := <-got; string(g.body) != body {
			t.Errorf("%s: sent %s, want the client's bytes", use, g.body)
		}
	}
}

const (
	responsesCallReply  = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-6-astra","output":[{"type":"function_call","id":"fc_1","call_id":"c2","name":"run_tests","arguments":"{}","status":"completed","async":true}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	responsesCallStream = "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c2\",\"name\":\"run_tests\",\"arguments\":\"{}\",\"async\":true}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n"
)

var responsesAsyncRequests = map[string]string{
	"function tool":       `{"model":"test-model","tools":[{"type":"function","name":"run_tests","parameters":{"type":"object"},"async":true}], "input":"Run the tests."}`,
	"custom tool":         `{"model":"test-model","tools":[{"type":"custom","name":"patch","async":true}], "input":"Run the tests."}`,
	"tool in a namespace": `{"model":"test-model","tools":[{"type":"namespace","name":"ci","description":"CI","tools":[{"type":"function","name":"run_tests","parameters":{"type":"object"},"async":true}]}], "input":"Run the tests."}`,
	"call in the input": `{"model":"test-model", "input":[{"role":"user","content":"Run the tests."},
		{"type":"function_call","call_id":"c1","name":"run_tests","arguments":"{}","async":true},
		{"type":"function_call_output","call_id":"c1","output":"227 passed"}]}`,
}

func responsesRequest(body string) DispatchInput {
	return DispatchInput{Inbound: adapters.OpenAIResponses, Body: []byte(body), ModelName: "test-model"}
}

func TestDispatch_ResponsesAsyncToolsAreRefusedWhereNoHostTakesThem(t *testing.T) {
	const refusal = `{"error":{"message":"model \"test-model\" does not support async tools","type":"invalid_request_error","code":"async_tools_unsupported"}}`
	for route, hop := range map[string]hopFixture{
		"Claude":                          {host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"},
		"Gemini":                          {host: "google", adapter: adapters.Gemini, upstreamName: "gemini-4-argon"},
		"older GPT":                       {host: "openai", adapter: adapters.OpenAI, upstreamName: "gpt-5.6-sol"},
		"older GPT, unlisted host":        {host: "gateway", adapter: adapters.OpenAIResponses, upstreamName: "gpt-5.6-sol"},
		"GPT-6 through Chat Completions":  {host: "gateway", adapter: adapters.OpenAI, upstreamName: "gpt-6-astra"},
		"Claude on a host with Responses": {host: "gateway", adapter: adapters.OpenAIResponses, upstreamName: "claude-opus-5"},
	} {
		for use, body := range responsesAsyncRequests {
			t.Run(route+"/"+use, func(t *testing.T) {
				url, sent := keepingUpstream(t, http.StatusOK, responsesCallReply)
				hop.url = url
				d, pr := buildHopsDeps(t, hop)
				useSpecs(&d, productionSpecs())
				outcomes := watchOutcomes(&d)

				w := dispatch(d, pr, responsesRequest(body))

				if w.Code != http.StatusBadRequest {
					t.Errorf("status %d, want 400", w.Code)
				}
				wantJSON(t, "answer", w.Body.String(), refusal)
				if got := sent(); len(got) != 0 {
					t.Errorf("the upstream was called: %v", got)
				}
				wantOutcome(t, outcomes, outcome{Status: http.StatusBadRequest, Kind: "async_tools_unsupported", Message: `model "test-model" does not support async tools`})
			})
		}
	}
}

func TestDispatch_ResponsesAsyncToolsPassUntouched(t *testing.T) {
	for _, hop := range []hopFixture{{host: "openai", adapter: adapters.OpenAI}, {host: "gateway", adapter: adapters.OpenAIResponses}} {
		for use, body := range responsesAsyncRequests {
			for _, reply := range []struct {
				contentType, body string
				stream            bool
			}{{"application/json", responsesCallReply, false}, {"text/event-stream", responsesCallStream, true}} {
				t.Run(hop.host+"/"+use+"/"+reply.contentType, func(t *testing.T) {
					body := strings.Replace(body, "test-model", "gpt-6-astra", 1)
					url, last := answeringUpstream(t, reply.contentType, reply.body)
					hop.url, hop.upstreamName = url, "gpt-6-astra"
					d, pr := buildHopsDeps(t, hop)
					useSpecs(&d, productionSpecs())
					in := responsesRequest(body)
					in.Stream = reply.stream

					w := dispatch(d, pr, in)

					if w.Code != http.StatusOK || w.Body.String() != reply.body {
						t.Errorf("answer %d %s, want the upstream's", w.Code, w.Body)
					}
					if path, got := last(); path != "/v1/responses" || got != body {
						t.Errorf("sent %s to %s\nwant %s", got, path, body)
					}
				})
			}
		}
	}
}

func TestDispatch_ResponsesToolsWithoutAsyncAreNeverRefused(t *testing.T) {
	for route, tc := range map[string]struct {
		hop   hopFixture
		reply string
	}{
		"Claude":                         {hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"}, "/anthropic/text"},
		"older GPT":                      {hopFixture{host: "openai", adapter: adapters.OpenAI, upstreamName: "gpt-5.6-sol"}, "/openai/responses-text"},
		"GPT-6 through Chat Completions": {hopFixture{host: "gateway", adapter: adapters.OpenAI, upstreamName: "gpt-6-astra"}, "/openai/chat-text"},
	} {
		for use, body := range responsesAsyncRequests {
			for flag, body := range map[string]string{"async false": strings.Replace(body, `"async":true`, `"async":false`, 1), "no flag": strings.Replace(body, `,"async":true`, "", 1)} {
				t.Run(route+"/"+use+"/"+flag, func(t *testing.T) {
					url, sent := keepingUpstream(t, http.StatusOK, readReply(t, sdkRepliesDir+tc.reply))
					tc.hop.url = url
					d, pr := buildHopsDeps(t, tc.hop)
					useSpecs(&d, productionSpecs())

					w := dispatch(d, pr, responsesRequest(body))

					if w.Code != http.StatusOK || len(sent()) != 1 {
						t.Errorf("status %d %s after %d upstream calls, want 200 after one", w.Code, w.Body, len(sent()))
					}
				})
			}
		}
	}
}

func TestDispatch_ResponsesAsyncToolsSkipAHopThatTranslates(t *testing.T) {
	gptURL, gptSent := keepingUpstream(t, http.StatusOK, responsesCallReply)
	chatURL, chatSent := keepingUpstream(t, http.StatusOK, responsesCallReply)
	d, pr := buildHopsDeps(t,
		hopFixture{host: "gateway", url: chatURL, adapter: adapters.OpenAI, upstreamName: "gpt-6-astra"},
		hopFixture{host: "openai", url: gptURL, adapter: adapters.OpenAI, upstreamName: "gpt-6-astra"})
	useSpecs(&d, productionSpecs())

	w := dispatch(d, pr, responsesRequest(responsesAsyncRequests["function tool"]))

	if w.Code != http.StatusOK || w.Body.String() != responsesCallReply {
		t.Errorf("answer %d %s, want the upstream's", w.Code, w.Body)
	}
	if got := gptSent(); len(got) != 1 || !strings.Contains(got[0], `"async":true`) {
		t.Errorf("the host with Responses got %v, want the request once", got)
	}
	if got := chatSent(); len(got) != 0 {
		t.Errorf("the Chat Completions host was called: %v", got)
	}
}
