package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/meta"
	v1 "github.com/wyolet/relay/sdk/v1"
)

const ccReply = `{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

// thinkingHistory is an Anthropic body whose assistant turn carries thinking.
const thinkingHistory = `{"model":"test-model","max_tokens":16,"messages":[
	{"role":"user","content":"hi"},
	{"role":"assistant","content":[{"type":"thinking","thinking":"pondered","signature":"sig"},{"type":"text","text":"Hello."}]},
	{"role":"user","content":"again"}]}`

// laterSystemHistory is an Anthropic body with a system message after a user turn.
const laterSystemHistory = `{"model":"test-model","max_tokens":16,"system":"sys","messages":[
	{"role":"user","content":"hi"},
	{"role":"assistant","content":"Hello."},
	{"role":"user","content":"again"},
	{"role":"system","content":"now in French"}]}`

// bodyUpstream answers every request with status and reply, recording each body's messages.
func bodyUpstream(t *testing.T, status int, reply string) (string, func() []map[string]any) {
	t.Helper()
	got := make(chan []map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct{ Messages []map[string]any }
		_ = json.Unmarshal(raw, &body)
		got <- body.Messages
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []map[string]any {
		if len(got) != 1 {
			t.Fatalf("%d calls, want 1", len(got))
		}
		return <-got
	}
}

// A translated request fails over between hosts that take reasoning back differently: each is sent the body under its own wire rules.
func TestDispatch_CrossShapeFailoverAppliesEachHostsWireRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second string
	}{
		{"the host taking reasoning fails", "deepseek", "mistral"},
		{"the host taking no reasoning fails", "mistral", "deepseek"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			firstURL, firstCalls := bodyUpstream(t, http.StatusInternalServerError, downReply)
			secondURL, secondCalls := bodyUpstream(t, http.StatusOK, ccReply)
			d, pr := buildHopsDeps(t,
				hopFixture{host: tc.first, url: firstURL, adapter: adapters.OpenAI},
				hopFixture{host: tc.second, url: secondURL, adapter: adapters.OpenAI})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, DispatchInput{Inbound: adapters.Anthropic, Body: []byte(thinkingHistory), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			for hostName, msgs := range map[string][]map[string]any{tc.first: firstCalls(), tc.second: secondCalls()} {
				var assistants []map[string]any
				for _, m := range msgs {
					if m["role"] == "assistant" {
						assistants = append(assistants, m)
					}
				}
				if len(assistants) != 1 {
					t.Fatalf("%s: %d assistant messages, want 1", hostName, len(assistants))
				}
				reasoning, sent := assistants[0]["reasoning_content"]
				switch hostName {
				case "deepseek":
					if reasoning != "pondered" {
						t.Errorf("deepseek: reasoning_content = %v (sent %v), want the thinking", reasoning, sent)
					}
				default:
					if sent {
						t.Errorf("%s: reasoning_content sent to a host that takes none: %v", hostName, reasoning)
					}
				}
			}
		})
	}
}

// A translated request fails over between a host that keeps a later system message in place and one that takes it as a wrapped user turn: each is sent its own form.
func TestDispatch_CrossShapeFailoverAppliesEachHostsSystemForm(t *testing.T) {
	inPlace := map[string]any{"role": "system", "content": "now in French"}
	wrapped := map[string]any{"role": "user", "content": v1.WrapSystemMarker("now in French")}
	for _, tc := range []struct {
		first, second string
	}{
		{"deepseek", "mistral"},
		{"mistral", "deepseek"},
	} {
		t.Run(tc.first+" fails", func(t *testing.T) {
			firstURL, firstCalls := bodyUpstream(t, http.StatusInternalServerError, downReply)
			secondURL, secondCalls := bodyUpstream(t, http.StatusOK, ccReply)
			d, pr := buildHopsDeps(t,
				hopFixture{host: tc.first, url: firstURL, adapter: adapters.OpenAI},
				hopFixture{host: tc.second, url: secondURL, adapter: adapters.OpenAI})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, DispatchInput{Inbound: adapters.Anthropic, Body: []byte(laterSystemHistory), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			for hostName, msgs := range map[string][]map[string]any{tc.first: firstCalls(), tc.second: secondCalls()} {
				want := inPlace
				if hostName == "mistral" {
					want = wrapped
				}
				if len(msgs) != 5 {
					t.Fatalf("%s: %d messages, want 5: %v", hostName, len(msgs), msgs)
				}
				if got := msgs[4]; got["role"] != want["role"] || got["content"] != want["content"] {
					t.Errorf("%s: last message %v, want %v", hostName, got, want)
				}
				if got := msgs[0]; got["role"] != "system" || got["content"] != "sys" {
					t.Errorf("%s: first message %v, want the system prompt", hostName, got)
				}
			}
		})
	}
}

// Hops that share their wire rules keep the body the first hop's were serialized under.
func TestHopBodyWithRules_SameRulesKeepTheBody(t *testing.T) {
	cc := &binding.Binding{Spec: binding.Spec{Adapter: adapters.OpenAI}}
	hops := []plan.RouteHop{
		{Binding: cc, Host: &host.Host{Meta: meta.Metadata{Name: "ollama-cloud"}}, UpstreamModel: "m"},
		{Binding: cc, Host: &host.Host{Meta: meta.Metadata{Name: "ollama-self"}}, UpstreamModel: "m"},
	}
	specs := productionSpecs()
	rules := hopWireRules(specs, &hops[0])
	hopBody := hopBodyWithRules(HopBody, specs, hops, rules, productionSpec(adapters.OpenAI).Translator, nil)
	const sent = `{"model":"m"}`
	if got, _ := hopBody(&hops[1], adapters.OpenAI, []byte(sent)); string(got) != sent {
		t.Errorf("body = %s, want %s", got, sent)
	}
}
