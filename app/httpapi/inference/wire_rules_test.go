package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/meta"
	"github.com/wyolet/relay/sdk/polyfill"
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

// ccLaterSystem is a Chat Completions body with a system message after a user turn.
const ccLaterSystem = `{"model":"test-model","messages":[
	{"role":"system","content":"sys"},
	{"role":"user","content":"hi"},
	{"role":"assistant","content":"Hello."},
	{"role":"user","content":"again"},
	{"role":"system","content":"now in French"}]}`

// A request translated to Messages takes a later system message in place on a model Anthropic lists and as a wrapped user turn on any other; on failover each hop is sent its own form, and Claude on Vertex keeps the wrapped one.
func TestDispatch_MessagesSystemFormByModel(t *testing.T) {
	inPlace := map[string]any{"role": "system", "content": "now in French"}
	wrapped := map[string]any{"role": "user", "content": v1.WrapSystemMarker("now in French")}
	type hop struct {
		fixture hopFixture
		want    map[string]any
	}
	for _, tc := range []struct {
		name string
		hops []hop
	}{
		{"listed model", []hop{{hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"}, inPlace}}},
		{"unlisted model", []hop{{hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-4-7"}, wrapped}}},
		{"another Messages upstream after a listed model fails", []hop{
			{hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-sonnet-5-5"}, inPlace},
			{hopFixture{host: "minimax", adapter: adapters.Anthropic, upstreamName: "MiniMax-M3"}, wrapped}}},
		{"Vertex after a listed model fails", []hop{
			{hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-4-8"}, inPlace},
			{hopFixture{host: "google-vertex", adapter: adapters.VertexAnthropic, upstreamName: "claude-opus-4-8", backend: cloudBackend}, wrapped}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixtures := make([]hopFixture, len(tc.hops))
			calls := make([]func() []map[string]any, len(tc.hops))
			for i, h := range tc.hops {
				status, reply := http.StatusOK, messagesReply
				if i < len(tc.hops)-1 {
					status, reply = http.StatusInternalServerError, downReply
				}
				h.fixture.url, calls[i] = bodyUpstream(t, status, reply)
				fixtures[i] = h.fixture
			}
			d, pr := buildHopsDeps(t, fixtures...)
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, DispatchInput{Inbound: adapters.OpenAI, Body: []byte(ccLaterSystem), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			for i, h := range tc.hops {
				msgs := calls[i]()
				if len(msgs) != 4 {
					t.Fatalf("%s: %d messages, want 4: %v", h.fixture.host, len(msgs), msgs)
				}
				if got := msgs[3]; got["role"] != h.want["role"] || got["content"] != h.want["content"] {
					t.Errorf("%s: last message %v, want %v", h.fixture.host, got, h.want)
				}
			}
		})
	}
}

// An Anthropic-shape caller's own role "system" message reaches a Messages upstream as sent, on a listed model or not: same-shape dispatch never re-renders it.
func TestDispatch_MessagesBytePassKeepsSystemMessages(t *testing.T) {
	for _, model := range []string{"claude-opus-5", "claude-opus-4-7"} {
		t.Run(model, func(t *testing.T) {
			url, calls := bodyUpstream(t, http.StatusOK, messagesReply)
			d, pr := buildHopsDeps(t, hopFixture{host: "anthropic", url: url, adapter: adapters.Anthropic, upstreamName: model})
			useSpecs(&d, productionSpecs())

			w := dispatch(d, pr, DispatchInput{Inbound: adapters.Anthropic, Body: []byte(laterSystemHistory), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			msgs := calls()
			if len(msgs) != 4 {
				t.Fatalf("%d messages, want 4: %v", len(msgs), msgs)
			}
			if got := msgs[3]; got["role"] != "system" || got["content"] != "now in French" {
				t.Errorf("last message %v, want the caller's system message", got)
			}
		})
	}
}

// A version looked up while a request is passed on in its own shape leaves the body byte for byte as sent, also when the list has one for the host.
func TestDispatch_LookupLeavesAPassedOnBodyAsSent(t *testing.T) {
	const history = `{ "model" : "test-model","messages":[ {"role":"user","content":"hi"},  {"role":"assistant","content":"Hello.","reasoning_content":"pondered"},{"content":"\u0061gain","role":"user"}],"max_tokens":16 }`
	const responses = `{ "model" : "test-model","input":[ {"role":"user","content":"hi"},  {"content":"\u0061gain","role":"user"}] }`
	const responsesReply = `{"id":"r1","object":"response","status":"completed","model":"m","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	for _, tc := range []struct {
		inbound     adapters.Name
		shape       polyfill.Shape
		host        string
		binding     adapters.Name
		body, reply string
		want        polyfill.Version
	}{
		{adapters.OpenAI, polyfill.ChatCompletions, "deepseek", adapters.OpenAI, history, ccReply, polyfill.ReasoningContentAlways},
		{adapters.OpenAIResponses, polyfill.Responses, "openai", adapters.OpenAI, responses, responsesReply, polyfill.ReasoningNone},
		{adapters.Anthropic, polyfill.Messages, "anthropic", adapters.Anthropic, history, messagesReply, polyfill.ReasoningNone},
	} {
		t.Run(string(tc.shape), func(t *testing.T) {
			sent := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				sent <- string(raw)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.reply))
			}))
			t.Cleanup(srv.Close)
			d, pr := buildHopsDeps(t, hopFixture{host: tc.host, url: srv.URL, adapter: tc.binding})
			spec := *productionSpec(tc.inbound)
			native := spec.IsNativePath
			var got polyfill.Version
			spec.IsNativePath = func(b *binding.Binding, h *host.Host) bool {
				got = polyfill.ReasoningField.Version(tc.shape, hopTarget(&plan.RouteHop{Binding: b, Host: h, UpstreamModel: "test-model"}))
				return native != nil && native(b, h)
			}
			specs := []*adapter.Spec{&spec}
			if tc.binding != tc.inbound {
				specs = append(specs, productionSpec(tc.binding))
			}
			useSpecs(&d, adapter.NewRegistry(specs...))

			w := dispatch(d, pr, DispatchInput{Inbound: tc.inbound, Body: []byte(tc.body), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if body := <-sent; body != tc.body {
				t.Errorf("upstream got %s, want %s", body, tc.body)
			}
			if got != tc.want {
				t.Errorf("version %q, want %q", got, tc.want)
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

// The rules of each hop are looked up by the catalog's names for the model as well as by its upstream name, also when the caller asked by an alias.
func TestDispatch_WireRulesTarget(t *testing.T) {
	url, _ := bodyUpstream(t, http.StatusOK, ccReply)
	d, pr := buildAliasedHopsDeps(t, []string{"test-model[1m]"}, hopFixture{host: "my-host", url: url, adapter: adapters.OpenAI})
	var got polyfill.Target
	spec := *productionSpec(adapters.OpenAI)
	spec.WireRules = func(t polyfill.Target) v1.WireRules {
		got = t
		return v1.WireRules{}
	}
	useSpecs(&d, adapter.NewRegistry(&spec, productionSpec(adapters.Anthropic)))

	w := dispatch(d, pr, DispatchInput{Inbound: adapters.Anthropic, Body: []byte(thinkingHistory), ModelName: "test-model[1m]"})

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	want := polyfill.Target{Providers: []string{"acme"}, Model: "test-model", UpstreamModel: "test-model[1m]", Host: "my-host", BaseURL: url}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("target = %+v, want %+v", got, want)
	}
}

func TestHopWireRules_NoAllocs(t *testing.T) {
	specs := productionSpecs()
	hop := &plan.RouteHop{
		Binding:   &binding.Binding{Spec: binding.Spec{Adapter: adapters.OpenAI}},
		Host:      &host.Host{Meta: meta.Metadata{Name: "my-ollama"}, Spec: host.Spec{BaseURL: "https://ollama.com"}},
		Providers: []string{"alibaba"}, Snapshot: "qwen3-5-9b", UpstreamModel: "Qwen3.5:9b",
	}
	if n := testing.AllocsPerRun(100, func() { hopWireRules(specs, hop) }); n != 0 {
		t.Errorf("%v allocations per lookup, want 0", n)
	}
}
