package anthropic

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// A later system message is a wrapped user turn wherever it stands: after a user turn, a tool result or an assistant turn, and whatever follows it. Its bytes, and those of every message before it, stay the same as the conversation grows, so the cached prefix and the signed thinking after it stay valid.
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
