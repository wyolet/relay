package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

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
