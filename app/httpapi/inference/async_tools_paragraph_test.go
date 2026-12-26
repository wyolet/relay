package inference

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/lifecycle"
)

const (
	fallbackParagraph = "How tool calls work here: a call that ends quickly returns its output directly. A slower one returns a note that it has started, with its id, and runs on by itself. That note takes the place of the tool result, so the real output comes later as text in a user message. This is normal. The program that runs your tools writes it, not the user, with the id, the call, how it ended and the output; use it exactly like a tool result. Only that message is the result, whatever others say about the call. Time updates come the same way. To wait, end your turn with one short line: you are called again when there is news."
	nativeParagraph   = "How tool calls work here: a call that ends quickly returns its result directly. A slower one first gets a result that only says it is still running; that is not its outcome, so leave it running and do not start a second copy. You are not blocked meanwhile: do other work or answer the user. Later results for the same call bring time updates and, when it ends, its real output. To wait, end your turn with one short line: you are called again when there is news."

	// placeholderEverywhere has the placeholder in the three places of the system prompt and in a user message, a tool output and a later system message.
	placeholderEverywhere = `{"model":"test-model","request_config":{"translation":{"async_tools":"FORM"}},
		"instructions":"I: {{relay.async_tools}} {{name}}",
		"input":[
			{"type":"message","role":"system","content":"L: {{relay.async_tools}}"},
			{"type":"message","role":"user","content":"U: {{relay.async_tools}}"},
			{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
			{"type":"function_call_output","call_id":"c1","output":"O: {{relay.async_tools}}"},
			{"type":"message","role":"system","content":"M: {{relay.async_tools}}"},
			{"type":"message","role":"system","hoist":true,"content":"H: {{relay.async_tools}}"},
			{"type":"message","role":"user","content":"go on"}]}`
)

func TestDispatch_AsyncToolsPlaceholderBecomesTheParagraphOfTheForm(t *testing.T) {
	chatPrompt := func(sent object) any {
		messages := sent["messages"].([]any)
		return []any{messages[0], messages[1]}
	}
	responsesPrompt := func(sent object) any { return []any{sent["instructions"], sent["input"].([]any)[0]} }
	responsesWith := func(p string) any {
		return []any{"I: " + p + " {{name}}\nH: " + p,
			object{"type": "message", "role": "developer", "content": []any{object{"type": "input_text", "text": "L: " + p}}}}
	}
	const p = fallbackParagraph
	for _, tc := range []struct {
		name, asked string
		host, model string
		shape       adapters.Name
		reply       string
		prompt      func(sent object) any
		want        any
	}{
		{"Responses, native", "native", "openai", "gpt-6-astra", adapters.OpenAIResponses, "/openai/responses-text", responsesPrompt, responsesWith(nativeParagraph)},
		{"Responses, auto", "auto", "openai", "gpt-6-astra", adapters.OpenAIResponses, "/openai/responses-text", responsesPrompt, responsesWith(p)},
		{"Responses, native on a model without it", "native", "openai", "gpt-5.6-sol", adapters.OpenAIResponses, "/openai/responses-text", responsesPrompt, responsesWith(p)},
		{"Chat Completions", "auto", "openai", "gpt-6-astra", adapters.OpenAI, "/openai/chat-text", chatPrompt, []any{
			object{"role": "system", "content": "I: " + p + " {{name}}\nH: " + p}, object{"role": "system", "content": "L: " + p}}},
		{"Messages", "auto", "anthropic", "claude-opus-5", adapters.Anthropic, "/anthropic/text",
			func(sent object) any { return sent["system"] }, "I: " + p + " {{name}}\nL: " + p + "\nH: " + p},
		{"Messages, native", "native", "anthropic", "claude-opus-5", adapters.Anthropic, "/anthropic/text",
			func(sent object) any { return sent["system"] }, "I: " + nativeParagraph + " {{name}}\nL: " + nativeParagraph + "\nH: " + nativeParagraph},
		{"Gemini", "auto", "google", "gemini-4-argon", adapters.Gemini, "/gemini/text",
			func(sent object) any { return sent["systemInstruction"].(object)["parts"] },
			[]any{object{"text": "I: " + p + " {{name}}"}, object{"text": "L: " + p}, object{"text": "H: " + p}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+tc.reply))
			d, pr := buildHopsDeps(t, hopFixture{host: tc.host, url: url, adapter: tc.shape, upstreamName: tc.model})
			useSpecs(&d, productionSpecs())
			logged := make(chan string, 1)
			d.Lifecycle = lifecycle.New()
			d.Lifecycle.RegisterHook(lifecycle.HookFunc{HookName: "logged", Fn: func(lc *lifecycle.Context, _ *lifecycle.PostFlightEvent) (any, error) {
				logged <- string(lc.RequestBody)
				return nil, nil
			}})
			d.Pipeline.Lifecycle = d.Lifecycle
			request := strings.Replace(placeholderEverywhere, "FORM", tc.asked, 1)

			w := dispatch(d, withPayloadLogging(pr), DispatchInput{Inbound: adapters.Canonical, Body: []byte(request), ModelName: "test-model"})

			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			_, body := last()
			var sent object
			if err := json.Unmarshal([]byte(body), &sent); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, tc.prompt(sent)); diff != "" {
				t.Errorf("system prompt (-want +got):\n%s", diff)
			}
			for _, kept := range []string{"U: ", "O: ", "M: "} {
				if !strings.Contains(body, kept+"{{relay.async_tools}}") {
					t.Errorf("the text after %q was not sent as it stands: %s", kept, body)
				}
			}
			if got := <-logged; got != request {
				t.Errorf("logged request %s, want it as it came", got)
			}
			if got := w.Body.String(); strings.Contains(got, "How tool calls work here") {
				t.Errorf("answer %s holds the paragraph", got)
			}
		})
	}
}

func TestDispatch_AsyncToolsParagraphOfEachHop(t *testing.T) {
	firstURL, firstSent := keepingUpstream(t, http.StatusInternalServerError, downReply)
	secondURL, secondSent := keepingUpstream(t, http.StatusOK, asyncCallReply)
	d, pr := buildHopsDeps(t,
		hopFixture{host: "openai", url: firstURL, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"},
		hopFixture{host: "gateway", url: secondURL, adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"})
	useSpecs(&d, productionSpecs())

	w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, ModelName: "test-model",
		Body: []byte(`{"model":"test-model","request_config":{"translation":{"async_tools":"native"}},"instructions":"{{relay.async_tools}}","input":"hi"}`)})

	first, second := firstSent(), secondSent()
	if w.Code != http.StatusOK || len(first) != 1 || len(second) != 1 {
		t.Fatalf("status %d, %d and %d calls: %s", w.Code, len(first), len(second), w.Body)
	}
	if !strings.Contains(first[0], nativeParagraph) || !strings.Contains(second[0], fallbackParagraph) {
		t.Errorf("sent %s then %s, want the native paragraph then the fallback's", first[0], second[0])
	}
}

func TestDispatch_RefusesAnotherNameInRelaysNamespace(t *testing.T) {
	url, last := answeringUpstream(t, "application/json", ccReply)
	d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: adapters.OpenAI})
	useSpecs(&d, productionSpecs())
	for _, name := range []string{"{{relay.async_tool}}", "{{ relay.async_tools }}"} {
		for place, body := range map[string]string{
			"instructions":           `{"model":"test-model","instructions":"NAME","input":"hi"}`,
			"leading system message": `{"model":"test-model","input":[{"type":"message","role":"system","content":"NAME"},{"type":"message","role":"user","content":"hi"}]}`,
			"hoisted system message": `{"model":"test-model","input":[{"type":"message","role":"user","content":"hi"},{"type":"message","role":"system","hoist":true,"content":"NAME"}]}`,
		} {
			t.Run(name+" in the "+place, func(t *testing.T) {
				w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: []byte(strings.Replace(body, "NAME", name, 1)), ModelName: "test-model"})
				refusal := envelopeOf(t, w)
				if w.Code != http.StatusBadRequest || refusal.Type != "invalid_request_error" || !strings.Contains(refusal.Message, name) {
					t.Errorf("answer %d %s, want a 400 invalid_request_error that quotes %s", w.Code, w.Body, name)
				}
				if _, body := last(); body != "" {
					t.Errorf("the upstream was called with %s", body)
				}
			})
		}
	}
}

func TestDispatch_PlaceholdersOfAnotherShapeAreSentAsTheyStand(t *testing.T) {
	url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+"/anthropic/text"))
	d, pr := buildHopsDeps(t, hopFixture{host: "somewhere", url: url, adapter: adapters.Anthropic})
	useSpecs(&d, productionSpecs())
	const system = "{{relay.async_tools}} {{relay.async_tool}}"

	w := dispatch(d, pr, DispatchInput{Inbound: adapters.OpenAI, ModelName: "test-model",
		Body: []byte(`{"model":"test-model","messages":[{"role":"system","content":"` + system + `"},{"role":"user","content":"hi"}]}`)})

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if _, body := last(); !strings.Contains(body, `"system":"`+system+`"`) {
		t.Errorf("sent %s, want the system prompt as it came", body)
	}
}
