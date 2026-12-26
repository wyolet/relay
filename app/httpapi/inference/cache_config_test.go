package inference

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/client"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// agentTurnBody is a canonical request whose last reply called a tool. members are added at the top level.
func agentTurnBody(members string) string {
	return `{"model":"test-model","instructions":"be brief","output_mode":"sync",` +
		`"model_config":{"test-model":{"sampling":{"max_tokens":64}}},` +
		`"tools":{"definitions":[{"type":"function","name":"read","parameters":{"type":"object"}}]},` +
		`"input":[{"type":"message","role":"user","content":"q1"},` +
		`{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"r1"}]` + members + `}`
}

// sentThroughRelay returns the body relay sends to an upstream of shape for a canonical request.
func sentThroughRelay(t *testing.T, shape adapters.Name, body string) string {
	t.Helper()
	d, pr, _, received := sessionDeps(t, shape, http.StatusOK, sessionReply[shape])
	if w := post(d, pr, adapters.Canonical, body); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	sent := received()
	if len(sent) != 1 {
		t.Fatalf("%d upstream requests, want 1", len(sent))
	}
	return sent[0].Body
}

func TestCacheConfig_HistoryMarksTheSameThroughRelayAndDirect(t *testing.T) {
	body := agentTurnBody(`,"cache_config":{"history":true}`)
	relayed := sentThroughRelay(t, adapters.Anthropic, body)

	req, err := v1.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	up, received := recordingUpstream(t)
	if _, err := client.Anthropic(up.URL, "sk").Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(string((<-received).body), relayed); diff != "" {
		t.Errorf("body (-direct +relay):\n%s", diff)
	}
	if got := strings.Count(relayed, `"cache_control"`); got != 2 {
		t.Errorf("%d breakpoints, want the end of the input and of the previous one: %s", got, relayed)
	}
}

func TestCacheConfig_SessionAloneTurnsNoCachingOn(t *testing.T) {
	session := `,"session_config":` + fullSessionConfig
	for _, shape := range adapters.UpstreamBindingNames() {
		t.Run(string(shape), func(t *testing.T) {
			if got := sentThroughRelay(t, shape, agentTurnBody(session)); strings.Contains(got, "cache") || strings.Contains(got, "s-2") {
				t.Errorf("the session reached the upstream or turned caching on: %s", got)
			}

			toolsOnly := sentThroughRelay(t, shape, agentTurnBody(session+`,"cache_config":{"tools":true}`))
			const mark = `"cache_control":{"type":"ephemeral"}`
			wantMarks := 0
			if shape == adapters.Anthropic || shape == adapters.VertexAnthropic {
				wantMarks = 1
				if !strings.Contains(toolsOnly, `"input_schema":{"type":"object"},`+mark) {
					t.Errorf("the tools have no breakpoint: %s", toolsOnly)
				}
			}
			if marks, all := strings.Count(toolsOnly, mark), strings.Count(toolsOnly, "cache"); marks != wantMarks || all != wantMarks {
				t.Errorf("%d breakpoints and %d cache fields, want %d of each: %s", marks, all, wantMarks, toolsOnly)
			}
		})
	}
}
