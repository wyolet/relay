package adapters_test

import (
	"bytes"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// whileRunning is tr as it reads the response to a request with a running call.
func whileRunning(tr v1.Translator) v1.Translator {
	return v1.TranslatorFor(tr, &v1.Request{Input: []v1.Item{
		&v1.FunctionCall{CallID: "c1", Name: "shell", Arguments: "{}"},
		&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress},
	}}, v1.WireRules{})
}

const malformedGeminiCall = `{"candidates":[{"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"MALFORMED_FUNCTION_CALL","index":0}]}`

// Gemini reports a broken call as failed with the reason stop, which is not a normal end.
func TestTranslatorFor_AFailedTurnIsNotWaiting(t *testing.T) {
	tr := whileRunning(shapeByName("gemini").tr)
	resp, err := tr.ParseResponse([]byte(malformedGeminiCall))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != v1.StatusFailed || resp.FinishReason != v1.FinishReasonStop {
		t.Errorf("buffered: %s/%s, want failed/stop", resp.Status, resp.FinishReason)
	}
	for name, body := range map[string]string{"buffered": malformedGeminiCall, "streamed": "data: " + malformedGeminiCall + "\n\n"} {
		sum, err := v1.ExtractSummary(tr, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if sum.FinishReason != v1.FinishReasonStop {
			t.Errorf("%s summary: %s, want stop", name, sum.FinishReason)
		}
	}
}

// The usage of a response that does not parse is still recorded and charged.
func TestTranslatorFor_KeepsTheUsageOfAnUnreadableResponse(t *testing.T) {
	tr := shapeByName("openai-responses").tr
	body := []byte(`{"id":"r1","object":"response","status":"completed","model":7,"output":[],"usage":{"input_tokens":3,"output_tokens":2}}`)
	if _, err := tr.ParseResponse(body); err == nil {
		t.Fatal("the response parses")
	}
	sum, err := v1.ExtractSummary(whileRunning(tr), body)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Tokens["input"] != 3 || sum.Tokens["output"] != 2 {
		t.Errorf("tokens = %v, want input 3 and output 2", sum.Tokens)
	}
}

// No vendor's client knows waiting, so every shape writes it as a normal end.
func TestWaitingIsANormalEndInEveryShape(t *testing.T) {
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			buffered := func(reason v1.FinishReason) string {
				out, err := s.tr.SerializeResponse(&v1.Response{ID: "r1", Object: "response", CreatedAt: 1, Model: "m", Status: v1.StatusCompleted, FinishReason: reason}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return string(out)
			}
			streamed := func(reason v1.FinishReason) string {
				out, err := s.tr.NewFromCanonicalStream()(v1.SSEFrame{Event: v1.EventGenerationCompleted, Data: []byte(`{"id":"r1","status":"completed","finish_reason":"` + string(reason) + `"}`)}.Bytes())
				if err != nil {
					t.Fatal(err)
				}
				return string(out)
			}
			for mode, write := range map[string]func(v1.FinishReason) string{"buffered": buffered, "streamed": streamed} {
				if diff := cmp.Diff(write(v1.FinishReasonStop), write(v1.FinishReasonWaiting)); diff != "" {
					t.Errorf("%s: waiting is not written as stop (-stop +waiting):\n%s", mode, diff)
				}
				if bytes.Contains([]byte(write(v1.FinishReasonWaiting)), []byte("waiting")) {
					t.Errorf("%s: waiting reaches the client", mode)
				}
			}
		})
	}
}
