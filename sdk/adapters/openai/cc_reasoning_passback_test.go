package openai

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func ccAssistant(text string) *v1.Message {
	return &v1.Message{Role: v1.RoleAssistant, Content: []v1.Part{&v1.OutputTextPart{Text: text}}}
}

// eventRequest is the smallest history a thinking upstream with tools rejects without reasoning on the assistant message: a positional system message follows the answer, with no user turn after it.
func eventRequest(reasoning ...v1.Item) *v1.Request {
	input := []v1.Item{ccUser("hi")}
	input = append(input, reasoning...)
	input = append(input,
		ccAssistant("Hello."),
		&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: `<event source="process" id="p1" exit="0">the build finished</event>`}}},
	)
	return &v1.Request{
		Model:        v1.ModelRefs{"m"},
		Instructions: "Be brief.",
		Tools:        &v1.ToolsConfig{Definitions: []v1.Tool{&v1.FunctionTool{Name: "noop", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}}},
		Input:        input,
	}
}

const eventTools = `"tools":[{"type":"function","function":{"name":"noop","parameters":{"type":"object","properties":{}}}}]`

func eventWire(assistant string) string {
	return `{"model":"m","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"hi"},` + assistant +
		`,{"role":"system","content":"<event source=\"process\" id=\"p1\" exit=\"0\">the build finished</event>"}],` + eventTools + `}`
}

func TestCCSerializeRequestWithRules_Reasoning(t *testing.T) {
	emptyWhenMissing := v1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true}
	thought := &v1.Reasoning{ID: "rs_1", Content: "thought"}
	for _, tc := range []struct {
		name  string
		req   *v1.Request
		rules v1.WireRules
		wire  string
	}{
		{
			name:  "the reasoning goes back on the assistant message",
			req:   eventRequest(thought),
			rules: emptyWhenMissing,
			wire:  eventWire(`{"role":"assistant","content":"Hello.","reasoning_content":"thought"}`),
		},
		{
			name:  "an assistant message without reasoning carries an empty field",
			req:   eventRequest(),
			rules: emptyWhenMissing,
			wire:  eventWire(`{"role":"assistant","content":"Hello.","reasoning_content":""}`),
		},
		{
			name:  "without the empty rule a message without reasoning has no field",
			req:   eventRequest(),
			rules: v1.WireRules{ReasoningField: "reasoning_content"},
			wire:  eventWire(`{"role":"assistant","content":"Hello."}`),
		},
		{
			name:  "the reasoning field is the one the rules name",
			req:   eventRequest(thought),
			rules: v1.WireRules{ReasoningField: "reasoning"},
			wire:  eventWire(`{"role":"assistant","content":"Hello.","reasoning":"thought"}`),
		},
		{
			name: "reasoning items join in order; an encrypted-only one adds nothing; a summary is text",
			req: eventRequest(
				&v1.Reasoning{Content: "first"},
				&v1.Reasoning{ProviderData: json.RawMessage(`{"encrypted_content":"x"}`)},
				&v1.Reasoning{Summary: []v1.SummaryText{{Text: "sum"}, {Text: "mary"}}},
			),
			rules: emptyWhenMissing,
			wire:  eventWire(`{"role":"assistant","content":"Hello.","reasoning_content":"first\nsummary"}`),
		},
		{
			name:  "an encrypted-only reasoning item sends the field empty",
			req:   eventRequest(&v1.Reasoning{ProviderData: json.RawMessage(`{"encrypted_content":"x"}`)}),
			rules: v1.WireRules{ReasoningField: "reasoning_content"},
			wire:  eventWire(`{"role":"assistant","content":"Hello.","reasoning_content":""}`),
		},
		{
			name:  "without rules the reasoning is dropped",
			req:   eventRequest(thought),
			rules: v1.WireRules{},
			wire:  eventWire(`{"role":"assistant","content":"Hello."}`),
		},
		{
			name:  "the empty rule alone sends nothing",
			req:   eventRequest(thought),
			rules: v1.WireRules{EmptyReasoning: true},
			wire:  eventWire(`{"role":"assistant","content":"Hello."}`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CCTranslator{}.SerializeRequestWithRules(tc.req, tc.rules)
			if err != nil {
				t.Fatal(err)
			}
			assertJSON(t, got, tc.wire)
		})
	}
}

// Without rules the body is byte for byte what SerializeRequest sent before wire rules existed.
func TestCCSerializeRequestWithRules_ZeroRulesKeepBytes(t *testing.T) {
	const before = `{"model":"m","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"hi"},{"role":"assistant","content":"Hello."},{"role":"system","content":"the build finished"}],"tools":[{"type":"function","function":{"name":"noop","parameters":{"type":"object","properties":{}}}}]}`
	req := eventRequest(&v1.Reasoning{Content: "thought"})
	req.Input[len(req.Input)-1] = &v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "the build finished"}}}
	plain, err := CCTranslator{}.SerializeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	ruled, err := CCTranslator{}.SerializeRequestWithRules(req, v1.WireRules{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, ruled) {
		t.Errorf("zero rules changed the body:\n%s\nwant\n%s", ruled, plain)
	}
	if string(plain) != before {
		t.Errorf("body = %s, want %s", plain, before)
	}
}

// Reasoning goes on every assistant message that has it, tool-call turns included, not only on those after the last user message.
func TestCCSerializeRequestWithRules_EveryAssistantMessage(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}, Input: []v1.Item{
		ccUser("a"),
		&v1.Reasoning{Content: "r1"},
		&v1.FunctionCall{CallID: "c1", Name: "f", Arguments: `{}`},
		&v1.FunctionCallOutput{CallID: "c1", Output: "ok"},
		&v1.Reasoning{Content: "r2"},
		ccAssistant("done"),
		&v1.Reasoning{Content: "orphan"},
		ccUser("b"),
		ccAssistant("plain"),
		ccUser("c"),
		&v1.Reasoning{Content: "trailing"},
	}}
	got, err := CCTranslator{}.SerializeRequestWithRules(req, v1.WireRules{ReasoningField: "reasoning_content", EmptyReasoning: true})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, got, `{"model":"m","messages":[
		{"role":"user","content":"a"},
		{"role":"assistant","content":null,"reasoning_content":"r1","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"ok"},
		{"role":"assistant","content":"done","reasoning_content":"r2"},
		{"role":"user","content":"b"},
		{"role":"assistant","content":"plain","reasoning_content":""},
		{"role":"user","content":"c"}]}`)
}

// A conversation that grows by a turn renders its earlier messages to the same bytes, so an upstream prefix cache keeps matching.
func TestCCSerializeRequestWithRules_EarlierMessagesKeepTheirBytes(t *testing.T) {
	history := []v1.Item{
		ccUser("a"),
		&v1.Reasoning{Content: "r1"},
		&v1.FunctionCall{CallID: "c1", Name: "f", Arguments: `{}`},
		&v1.FunctionCallOutput{CallID: "c1", Output: "ok"},
		ccAssistant("no reasoning here"),
		&v1.Reasoning{Content: "r2"},
		ccAssistant("done"),
	}
	grown := append(append([]v1.Item(nil), history...), ccUser("b"), &v1.Reasoning{Content: "r3"}, ccAssistant("again"))
	for _, rules := range []v1.WireRules{
		{ReasoningField: "reasoning_content", EmptyReasoning: true},
		{ReasoningField: "reasoning_content"},
		{ReasoningField: "reasoning"},
		{},
	} {
		before := ccMessages(t, &v1.Request{Model: v1.ModelRefs{"m"}, Instructions: "sys", Input: history}, rules)
		after := ccMessages(t, &v1.Request{Model: v1.ModelRefs{"m"}, Instructions: "sys", Input: grown}, rules)
		if len(after) <= len(before) {
			t.Fatalf("%+v: %d messages after a new turn, %d before", rules, len(after), len(before))
		}
		for i := range before {
			if !bytes.Equal(before[i], after[i]) {
				t.Errorf("%+v: message %d changed when a turn was added:\n%s\nwant\n%s", rules, i, after[i], before[i])
			}
		}
	}
}

func TestCCSerializeRequestWithRules_UnsupportedField(t *testing.T) {
	if _, err := (CCTranslator{}).SerializeRequestWithRules(eventRequest(), v1.WireRules{ReasoningField: "thinking"}); err == nil {
		t.Fatal("want an error for a reasoning field CC does not define")
	}
	if _, err := (CCTranslator{}).SerializeRequestWithRules(eventRequest(), v1.WireRules{SystemInPlace: true, SystemAsUser: true}); err == nil {
		t.Fatal("want an error for contradicting system rules")
	}
	if _, err := (CCTranslator{}).SerializeRequestWithRules(eventRequest(), v1.WireRules{CacheLifetime: "forever"}); err == nil {
		t.Fatal("want an error for an unknown cache lifetime")
	}
	if _, err := (CCTranslator{}).SerializeRequestWithRules(eventRequest(), v1.WireRules{InstructionsAsMessage: true}); err == nil {
		t.Fatal("want an error for a rule of the Responses shape")
	}
}

func ccMessages(t *testing.T, req *v1.Request, rules v1.WireRules) []json.RawMessage {
	t.Helper()
	body, err := CCTranslator{}.SerializeRequestWithRules(req, rules)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct{ Messages []json.RawMessage }
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	return wire.Messages
}
