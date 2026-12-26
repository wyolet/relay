package client

import (
	"context"
	"encoding/json"
	"errors"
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
