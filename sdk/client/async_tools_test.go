package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func runningCallRequest() *v1.Request {
	return &v1.Request{
		Model:         v1.ModelRefs{"m"},
		OutputMode:    v1.OutputModeSync,
		RequestConfig: &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: v1.AsyncToolsAuto}},
		Input: []v1.Item{
			&v1.FunctionCall{CallID: "c1", Name: "shell", Arguments: "{}"},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress},
			&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Output: "ok"},
		},
	}
}

// Relay translates a canonical request itself, so its client sends the statuses and the config as they are.
func TestRelay_SendsRunningCallsUnchanged(t *testing.T) {
	want, err := json.Marshal(runningCallRequest())
	if err != nil {
		t.Fatal(err)
	}
	rec := newRecorder(t, http.StatusOK, canonicalReply)
	if _, err := Relay(rec.srv.URL, "rk").Generate(context.Background(), runningCallRequest()); err != nil {
		t.Fatal(err)
	}
	if got := rec.reqs[0].Body; got != string(want) {
		t.Errorf("sent %s\nwant %s", got, want)
	}
}

func TestDirectClient_RefusesValuesOutsideTheAsyncToolsContract(t *testing.T) {
	sent := &bodyCapture{}
	req := runningCallRequest()
	req.Input[1].(*v1.FunctionCallOutput).Status = "done"
	_, err := OpenAI("https://api.openai.com", "sk", WithHTTPClient(&http.Client{Transport: sent})).Generate(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "input[1].status") {
		t.Errorf("err = %v, want one that names input[1].status", err)
	}
	if len(sent.bodies) != 0 {
		t.Errorf("sent %v", sent.bodies)
	}
}

func TestDirectClient_RefusesABrokenHistoryThatUsesStatuses(t *testing.T) {
	sent := &bodyCapture{}
	c := OpenAI("https://api.openai.com", "sk", WithHTTPClient(&http.Client{Transport: sent}))
	req := runningCallRequest()
	req.Input = append(req.Input, &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Output: "again"})

	_, err := c.Generate(context.Background(), req)
	want := v1.HistoryFinding{Rule: v1.OutputAfterFinal, CallID: "c1", Index: 3}
	if got, ok := errors.AsType[v1.HistoryFinding](err); !ok || got != want {
		t.Errorf("err = %v, want one that holds %v", err, want)
	}
	if len(sent.bodies) != 0 {
		t.Errorf("sent %v", sent.bodies)
	}

	req.RequestConfig = nil
	for _, it := range req.Input[1:] {
		it.(*v1.FunctionCallOutput).Status = ""
	}
	_, _ = c.Generate(context.Background(), req)
	if len(sent.bodies) != 1 {
		t.Errorf("without a status %d requests were sent, want 1", len(sent.bodies))
	}
}

// A direct client has no relay to tell it that a call runs, so it works the finish reason out itself, and reports the one it returned.
func TestDirectClient_FinishReasonTellsThatACallRuns(t *testing.T) {
	stillRuns, finished := runningCallRequest(), runningCallRequest()
	stillRuns.Input = stillRuns.Input[:2]
	for _, tc := range []struct {
		name string
		req  *v1.Request
		want string
	}{{"call runs", stillRuns, "waiting"}, {"call finished", finished, "stop"}} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stream %t", tc.name, stream), func(t *testing.T) {
				sink := newExportSink(t)
				e := sink.emitter(t, false)
				c := reportingClient(t, fakeProvider(t, http.StatusOK).URL, WithTelemetry(e))
				got := ""
				if stream {
					s, err := c.GenerateStream(context.Background(), tc.req)
					if err != nil {
						t.Fatal(err)
					}
					defer s.Close()
					events := recvAll(t, s)
					var last v1.GenerationCompletedEvent
					if err := json.Unmarshal(events[len(events)-1].Data, &last); err != nil {
						t.Fatal(err)
					}
					got = string(last.FinishReason)
				} else {
					resp, err := c.Generate(context.Background(), tc.req)
					if err != nil {
						t.Fatal(err)
					}
					got = string(resp.FinishReason)
				}
				if got != tc.want {
					t.Errorf("finish_reason = %q, want %q", got, tc.want)
				}
				reported := sink.one(t, e)["gen_ai.response.finish_reasons"]
				if want := `{"values":[{"stringValue":"` + tc.want + `"}]}`; reported != want {
					t.Errorf("reported finish reasons %s, want %s", reported, want)
				}
			})
		}
	}
}

// The form follows the request, not the wire rules: WithWireRules neither turns the native form off nor on.
func TestDirectClient_WireRulesLeaveTheAsyncToolsFormToTheRequest(t *testing.T) {
	for _, tc := range []struct {
		asked v1.AsyncTools
		rules v1.WireRules
		want  bool
	}{
		{v1.AsyncToolsNative, v1.WireRules{}, true},
		{v1.AsyncToolsFallback, v1.WireRules{AsyncToolsNative: true}, false},
	} {
		sent := &bodyCapture{}
		req := runningCallRequest()
		req.Model = v1.ModelRefs{"gpt-6-astra"}
		req.RequestConfig.Translation.AsyncTools = tc.asked
		c := OpenAIResponses("https://api.openai.com", "sk", WithWireRules(tc.rules), WithHTTPClient(&http.Client{Transport: sent}))
		_, _ = c.Generate(context.Background(), req)
		if len(sent.bodies) != 1 || strings.Contains(sent.bodies[0], `"async":true`) != tc.want {
			t.Errorf("%s with %+v: sent %v, want the native form %t", tc.asked, tc.rules, sent.bodies, tc.want)
		}
	}
}

// Without relay the client itself declares Claude's wait tool, and leaves its calls out of what it returns and reports.
func TestDirectClient_ClaudesWaitIsNotInTheAnswer(t *testing.T) {
	const (
		reply  = `{"id":"m","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_w","name":"wait","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":2}}`
		stream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_w\",\"name\":\"wait\",\"input\":{}}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	req := runningCallRequest()
	req.Input = req.Input[:2]
	req.RequestConfig.Translation.AsyncTools = v1.AsyncToolsNative
	req.Model = v1.ModelRefs{"claude-opus-5"}
	req.Tools = &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{Name: "shell", Parameters: json.RawMessage(`{"type":"object"}`)}}}
	var body string
	clientFor := func(reply string) *Client {
		return Anthropic("https://api.anthropic.com", "sk", WithHTTPClient(&http.Client{Transport: answer{reply, &body}}))
	}

	resp, err := clientFor(reply).Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.FinishReason != v1.FinishReasonWaiting || len(resp.Output) != 0 {
		t.Errorf("buffered: %s with %v, want waiting with no items", resp.FinishReason, resp.Output)
	}
	if !strings.Contains(body, `{"type":"wait_20261101","name":"wait"}`) {
		t.Errorf("no wait tool in %s", body)
	}

	s, err := clientFor(stream).GenerateStream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events := recvAll(t, s)
	var names []string
	for _, ev := range events {
		names = append(names, ev.Type)
	}
	if got := strings.Join(names, " "); got != "generation.created generation.completed" {
		t.Fatalf("events %s", got)
	}
	var last v1.GenerationCompletedEvent
	if err := json.Unmarshal(events[1].Data, &last); err != nil {
		t.Fatal(err)
	}
	if last.FinishReason != v1.FinishReasonWaiting {
		t.Errorf("streamed: %s, want waiting", last.FinishReason)
	}
}

func placeholderRequest(asked v1.AsyncTools) *v1.Request {
	return &v1.Request{
		Model:         v1.ModelRefs{"gpt-6-astra"},
		OutputMode:    v1.OutputModeSync,
		RequestConfig: &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: asked}},
		Instructions:  "I: " + v1.AsyncToolsPlaceholder,
		Input: []v1.Item{
			&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "L: " + v1.AsyncToolsPlaceholder}}},
			&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "U: " + v1.AsyncToolsPlaceholder}}},
		},
	}
}

func TestDirectClient_AsyncToolsPlaceholder(t *testing.T) {
	for asked, start := range map[v1.AsyncTools]string{
		v1.AsyncToolsNative:   "How tool calls work here: a call that ends quickly returns its result directly.",
		v1.AsyncToolsFallback: "How tool calls work here: a call that ends quickly returns its output directly.",
	} {
		t.Run(string(asked), func(t *testing.T) {
			sent := &bodyCapture{}
			c := OpenAIResponses("https://api.openai.com", "sk", WithHTTPClient(&http.Client{Transport: sent}))
			req := placeholderRequest(asked)
			_, _ = c.Generate(context.Background(), req)

			body := sent.only(t)
			for _, want := range []string{"I: " + start, "L: " + start, "U: {{relay.async_tools}}"} {
				if !strings.Contains(body, want) {
					t.Errorf("sent %s, want %q in it", body, want)
				}
			}
			if diff := cmp.Diff(placeholderRequest(asked), req); diff != "" {
				t.Errorf("the caller's request changed (-want +got):\n%s", diff)
			}

			req.Instructions = "{{relay.async_tool}}"
			if _, err := c.Generate(context.Background(), req); err == nil || !strings.Contains(err.Error(), `"{{relay.async_tool}}"`) {
				t.Errorf("err = %v, want one that quotes the name", err)
			}
			if len(sent.bodies) != 1 {
				t.Errorf("the misspelled request was sent: %v", sent.bodies)
			}
		})
	}
}

func TestRelay_SendsThePlaceholderUnchanged(t *testing.T) {
	rec := newRecorder(t, http.StatusOK, canonicalReply)
	if _, err := Relay(rec.srv.URL, "rk").Generate(context.Background(), placeholderRequest(v1.AsyncToolsAuto)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(rec.reqs[0].Body, "{{relay.async_tools}}"); got != 3 {
		t.Errorf("sent %s, want all three placeholders", rec.reqs[0].Body)
	}
}

// Without relay the client itself refuses what Anthropic would, and names the tool.
func TestDirectClient_ToolOfARunningCallStaysDefined(t *testing.T) {
	sent := &bodyCapture{}
	c := Anthropic("https://api.anthropic.com", "sk", WithHTTPClient(&http.Client{Transport: sent}))
	req := runningCallRequest()
	req.Model, req.Input = v1.ModelRefs{"claude-opus-5"}, req.Input[:2]
	req.RequestConfig.Translation.AsyncTools = v1.AsyncToolsNative

	_, err := c.Generate(context.Background(), req)
	if !errors.Is(err, v1.ErrUnsupportedRequest) || !strings.Contains(err.Error(), `"shell"`) || len(sent.bodies) != 0 {
		t.Errorf("err = %v after %d requests, want one that names the tool and no request", err, len(sent.bodies))
	}

	req.RequestConfig.Translation.AsyncTools = v1.AsyncToolsFallback
	_, _ = c.Generate(context.Background(), req)
	if len(sent.bodies) != 1 {
		t.Errorf("%d requests with fallback, want 1", len(sent.bodies))
	}
}

// The client's async_tools goes on every request that names none, through relay in the request and directly in the form of the body. The caller's request stays as it was.
func TestWithAsyncTools(t *testing.T) {
	inTranslation := func(form v1.AsyncTools) func() *v1.RequestConfig {
		return func() *v1.RequestConfig {
			return &v1.RequestConfig{Translation: &v1.TranslationConfig{AsyncTools: form}}
		}
	}
	none := func() *v1.RequestConfig { return nil }
	for _, tc := range []struct {
		name       string
		configured v1.AsyncTools
		asked      func() *v1.RequestConfig
		want       v1.AsyncTools
	}{
		{"request without a config", v1.AsyncToolsNative, none, v1.AsyncToolsNative},
		{"request with an empty config", v1.AsyncToolsNative, func() *v1.RequestConfig { return &v1.RequestConfig{} }, v1.AsyncToolsNative},
		{"request that names no form", v1.AsyncToolsNative, inTranslation(""), v1.AsyncToolsNative},
		{"request that asks for the fallback", v1.AsyncToolsNative, inTranslation(v1.AsyncToolsFallback), v1.AsyncToolsFallback},
		{"request that asks for auto", v1.AsyncToolsNative, inTranslation(v1.AsyncToolsAuto), v1.AsyncToolsAuto},
		{"request that asks for native", v1.AsyncToolsFallback, inTranslation(v1.AsyncToolsNative), v1.AsyncToolsNative},
		{"neither", "", none, ""},
	} {
		request := func() *v1.Request {
			req := runningCallRequest()
			req.Model, req.RequestConfig = v1.ModelRefs{"gpt-6-astra"}, tc.asked()
			return req
		}
		t.Run(tc.name+", relay", func(t *testing.T) {
			rec := newRecorder(t, http.StatusOK, canonicalReply)
			req := request()
			if _, err := Relay(rec.srv.URL, "rk", WithAsyncTools(tc.configured)).Generate(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			sent, err := v1.Parse([]byte(rec.reqs[0].Body))
			if err != nil {
				t.Fatal(err)
			}
			want := inTranslation(tc.want)()
			if tc.want == "" {
				want = nil
			}
			if diff := cmp.Diff(want, sent.RequestConfig); diff != "" {
				t.Errorf("request_config sent (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(request(), req); diff != "" {
				t.Errorf("the caller's request changed (-want +got):\n%s", diff)
			}
		})
		t.Run(tc.name+", direct", func(t *testing.T) {
			sent := &bodyCapture{}
			req := request()
			c, err := For("gpt-6-astra@openai", "sk", WithAdapterName("openai_responses"), WithClient(WithAsyncTools(tc.configured), WithHTTPClient(&http.Client{Transport: sent})))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = c.Generate(context.Background(), req)
			if got, want := strings.Contains(sent.only(t), `"async":true`), tc.want == v1.AsyncToolsNative; got != want {
				t.Errorf("native form sent %t, want %t: %s", got, want, sent.bodies[0])
			}
			if diff := cmp.Diff(request(), req); diff != "" {
				t.Errorf("the caller's request changed (-want +got):\n%s", diff)
			}
		})
	}
}

func TestWithAsyncTools_UnknownFormIsRefused(t *testing.T) {
	sent := &bodyCapture{}
	c := OpenAI("https://api.openai.com", "sk", WithAsyncTools("fast"), WithHTTPClient(&http.Client{Transport: sent}))
	_, err := c.Generate(context.Background(), &v1.Request{Model: v1.ModelRefs{"m"}})
	if err == nil || !strings.Contains(err.Error(), `"fast"`) || len(sent.bodies) != 0 {
		t.Errorf("err = %v after %d requests, want one that quotes the form and no request", err, len(sent.bodies))
	}
}
