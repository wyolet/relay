package anthropic

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

var inPlace = v1.WireRules{SystemInPlace: true}

func serializeInPlace(t *testing.T, req *v1.Request) []byte {
	t.Helper()
	b, err := AnthropicTranslator{}.SerializeRequestWithRules(req, inPlace)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Under SystemInPlace a later system message goes out as a role "system" message exactly where it stands, with no look at its neighbours: a position the API refuses (after an assistant turn, inside an open tool round) is sent as is, for the upstream to reject.
func TestSerializeRequestWithRules_SystemInPlace(t *testing.T) {
	call := &v1.FunctionCall{CallID: "t1", Name: "f", Arguments: `{}`}
	result := &v1.FunctionCallOutput{CallID: "t1", Output: "ok"}
	const (
		toolUse    = `{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]}`
		toolResult = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}`
	)
	for _, tc := range []struct {
		name  string
		input []v1.Item
		want  string
	}{
		{"after a user turn", []v1.Item{userText("a"), systemText("s")},
			`[{"role":"user","content":"a"},{"role":"system","content":"s"}]`},
		{"before an assistant turn", []v1.Item{userText("a"), systemText("s"), assistantText("b")},
			`[{"role":"user","content":"a"},{"role":"system","content":"s"},{"role":"assistant","content":"b"}]`},
		{"developer role", []v1.Item{userText("a"), &v1.Message{Role: v1.RoleDeveloper, Content: []v1.Part{&v1.TextPart{Text: "d"}}}},
			`[{"role":"user","content":"a"},{"role":"system","content":"d"}]`},
		{"after a tool result", []v1.Item{userText("a"), call, result, systemText("s")},
			`[{"role":"user","content":"a"},` + toolUse + `,` + toolResult + `,{"role":"system","content":"s"}]`},
		{"after an assistant turn", []v1.Item{userText("a"), assistantText("b"), systemText("s")},
			`[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"system","content":"s"}]`},
		{"before a user turn", []v1.Item{userText("a"), systemText("s"), userText("c")},
			`[{"role":"user","content":"a"},{"role":"system","content":"s"},{"role":"user","content":"c"}]`},
		{"inside an open tool round", []v1.Item{userText("a"), call, systemText("s"), result},
			`[{"role":"user","content":"a"},` + toolUse + `,{"role":"system","content":"s"},` + toolResult + `]`},
		{"anchored", []v1.Item{userText("a"), anchored(systemText("s"))},
			`[{"role":"user","content":"a"},{"role":"system","content":[{"type":"text","text":"s",` + ccBlock + `}]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wire struct {
				System   string
				Messages json.RawMessage
			}
			if err := json.Unmarshal(serializeInPlace(t, &v1.Request{Model: v1.ModelRefs{testModel}, Input: append([]v1.Item{systemText("lead")}, tc.input...)}), &wire); err != nil {
				t.Fatal(err)
			}
			if wire.System != "lead" {
				t.Errorf("system = %q, want the leading system message", wire.System)
			}
			assertJSONEqual(t, wire.Messages, tc.want)
		})
	}
}

// Under SystemInPlace the bytes of every message already sent stay the same as the conversation grows, so the cached prefix and the signed thinking after a system message stay valid.
func TestSerializeRequestWithRules_SystemInPlaceKeepsItsBytes(t *testing.T) {
	thinking := &v1.Reasoning{ProviderData: json.RawMessage(`{"type":"thinking","thinking":"plan","signature":"sig"}`)}
	call := &v1.FunctionCall{CallID: "t1", Name: "f", Arguments: `{}`}
	history := []v1.Item{userText("a"), systemText("after a user turn"), assistantText("b"), userText("c"), thinking, call,
		&v1.FunctionCallOutput{CallID: "t1", Output: "ok"}, systemText("after a tool result"), assistantText("done"), userText("d"), systemText("at the end")}
	var prev []json.RawMessage
	for n := 2; n <= len(history); n++ {
		var wire struct{ Messages []json.RawMessage }
		if err := json.Unmarshal(serializeInPlace(t, &v1.Request{Model: v1.ModelRefs{testModel}, Instructions: "sys", Input: history[:n]}), &wire); err != nil {
			t.Fatal(err)
		}
		if len(wire.Messages) < len(prev) {
			t.Fatalf("%d items: %d messages, fewer than the %d before", n, len(wire.Messages), len(prev))
		}
		for j := range prev {
			if !bytes.Equal(prev[j], wire.Messages[j]) {
				t.Errorf("%d items: message %d changed:\n%s\nwant\n%s", n, j, wire.Messages[j], prev[j])
			}
		}
		prev = wire.Messages
	}
	systems := 0
	for _, m := range prev {
		if bytes.HasPrefix(m, []byte(`{"role":"system"`)) {
			systems++
		}
	}
	if systems != 3 {
		t.Errorf("%d system messages in %s, want 3", systems, prev)
	}
}

// An Anthropic-shape caller's role "system" message parses to a positional canonical system item and goes back out unchanged under SystemInPlace.
func TestSystemInPlace_RoundTrip(t *testing.T) {
	const messages = `[{"role":"user","content":"a"},{"role":"system","content":"mid"},{"role":"assistant","content":"b"},{"role":"user","content":"c"},{"role":"system","content":[{"type":"text","text":"anchored",` + ccBlock + `}]}]`
	req, err := AnthropicTranslator{}.ParseRequest([]byte(body(`"system":"sys","messages":` + messages)))
	if err != nil {
		t.Fatal(err)
	}
	var positional int
	for _, item := range req.Input {
		if m, ok := item.(*v1.Message); ok && m.Role == v1.RoleSystem && !m.Hoist {
			positional++
		}
	}
	if positional != 2 {
		t.Fatalf("%d positional system items in %+v, want 2", positional, req.Input)
	}
	var wire struct {
		System   string
		Messages json.RawMessage
	}
	if err := json.Unmarshal(serializeInPlace(t, req), &wire); err != nil {
		t.Fatal(err)
	}
	if wire.System != "sys" {
		t.Errorf("system = %q, want sys", wire.System)
	}
	assertJSONEqual(t, wire.Messages, messages)
}

func TestSerializeRequestWithRules_Rules(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{testModel}, Input: []v1.Item{userText("a"), systemText("s")}}
	plain, err := AnthropicTranslator{}.SerializeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, rules := range []v1.WireRules{{}, {SystemAsUser: true}} {
		got, err := AnthropicTranslator{}.SerializeRequestWithRules(req, rules)
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%+v: body %s, err %v; want %s", rules, got, err, plain)
		}
	}
	for _, rules := range []v1.WireRules{
		{ReasoningField: "reasoning_content"},
		{EmptyReasoning: true},
		{UserTurnRequired: true},
		{CacheLifetime: v1.CacheLifetimeOptions},
		{InstructionsAsMessage: true},
		{SystemInPlace: true, SystemAsUser: true},
	} {
		if _, err := (AnthropicTranslator{}).SerializeRequestWithRules(req, rules); err == nil {
			t.Errorf("%+v: no error", rules)
		}
	}
}

// Without SystemInPlace a later system message is a wrapped user turn wherever it stands: after a user turn, a tool result or an assistant turn, and whatever follows it. Its bytes, and those of every message before it, stay the same as the conversation grows, so the cached prefix and the signed thinking after it stay valid.
func TestSerializeRequest_LaterSystemKeepsItsBytes(t *testing.T) {
	thinking := &v1.Reasoning{ProviderData: json.RawMessage(`{"type":"thinking","thinking":"plan","signature":"sig"}`)}
	steps := [][]v1.Item{
		{userText("a"), systemText("after a user turn")},
		{userText("a"), systemText("after a user turn"), userText("b")},
		{userText("a"), systemText("after a user turn"), userText("b"), thinking, &v1.FunctionCall{CallID: "t1", Name: "f", Arguments: `{}`}},
		{userText("a"), systemText("after a user turn"), userText("b"), thinking, &v1.FunctionCall{CallID: "t1", Name: "f", Arguments: `{}`}, &v1.FunctionCallOutput{CallID: "t1", Output: "ok"}, systemText("after a tool result")},
		{userText("a"), systemText("after a user turn"), userText("b"), thinking, &v1.FunctionCall{CallID: "t1", Name: "f", Arguments: `{}`}, &v1.FunctionCallOutput{CallID: "t1", Output: "ok"}, systemText("after a tool result"), assistantText("done"), systemText("after an assistant turn")},
		{userText("a"), systemText("after a user turn"), userText("b"), thinking, &v1.FunctionCall{CallID: "t1", Name: "f", Arguments: `{}`}, &v1.FunctionCallOutput{CallID: "t1", Output: "ok"}, systemText("after a tool result"), assistantText("done"), systemText("after an assistant turn"), userText("c")},
	}
	var prev []json.RawMessage
	for i, input := range steps {
		body, err := AnthropicTranslator{}.SerializeRequest(&v1.Request{Model: v1.ModelRefs{testModel}, Instructions: "sys", Input: input})
		if err != nil {
			t.Fatal(err)
		}
		var wire struct{ Messages []json.RawMessage }
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		if len(wire.Messages) < len(prev) {
			t.Fatalf("step %d: %d messages, fewer than the %d before", i, len(wire.Messages), len(prev))
		}
		for j := range prev {
			if !bytes.Equal(prev[j], wire.Messages[j]) {
				t.Errorf("step %d: message %d changed:\n%s\nwant\n%s", i, j, wire.Messages[j], prev[j])
			}
		}
		prev = wire.Messages
	}
	for _, text := range []string{"after a user turn", "after a tool result", "after an assistant turn"} {
		want := `"role":"user","content":` + string(mustJSON(v1.WrapSystemMarker(text)))
		found := false
		for _, m := range prev {
			found = found || bytes.Contains(m, []byte(want))
		}
		if !found {
			t.Errorf("no wrapped user turn for %q in %s", text, prev)
		}
	}
}
