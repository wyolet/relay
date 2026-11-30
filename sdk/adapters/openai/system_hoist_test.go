package openai

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func TestResponsesSerialize_HoistMergesInstructions(t *testing.T) {
	body, err := (ResponsesTranslator{}).SerializeRequest(&v1.Request{
		Model:        v1.ModelRefs{"m"},
		Instructions: "base",
		Input: []v1.Item{
			ccUser("a"),
			&v1.Message{Role: v1.RoleSystem, Hoist: true, Content: []v1.Part{&v1.TextPart{Text: "typed"}}},
			&v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "positional"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, body, `{"model":"m","input":[
		{"type":"message","role":"developer","content":[{"type":"input_text","text":"base\ntyped"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"a"}]},
		{"type":"message","role":"developer","content":[{"type":"input_text","text":"positional"}]}],
		"store":false,"include":["reasoning.encrypted_content"]}`)
}

// A conversation that grows by turns, a system message among them, renders its earlier input items to the same bytes, the instructions first.
func TestResponsesSerialize_EarlierItemsKeepTheirBytes(t *testing.T) {
	history := []v1.Item{ccUser("a"), ccAssistant("b"), &v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: "now in French"}}}}
	grown := append(append([]v1.Item(nil), history...), ccAssistant("c"), &v1.Message{Role: v1.RoleDeveloper, Content: []v1.Part{&v1.TextPart{Text: "shorter"}}}, ccUser("d"))
	before := responsesInput(t, &v1.Request{Model: v1.ModelRefs{"m"}, Instructions: "sys", Input: history})
	after := responsesInput(t, &v1.Request{Model: v1.ModelRefs{"m"}, Instructions: "sys", Input: grown})
	if len(before) != 4 || len(after) != 7 {
		t.Fatalf("%d input items before and %d after, want 4 and 7", len(before), len(after))
	}
	for i := range before {
		if !bytes.Equal(before[i], after[i]) {
			t.Errorf("item %d changed when turns were added:\n%s\nwant\n%s", i, after[i], before[i])
		}
	}
	assertJSON(t, after[0], `{"type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]}`)
}

// The inbound parse still reads top-level instructions as the request's instructions and a developer item as a positional message.
func TestResponsesParseRequest_InstructionsStayInstructions(t *testing.T) {
	req, err := (ResponsesTranslator{}).ParseRequest([]byte(`{"model":"m","instructions":"sys","input":[
		{"type":"message","role":"user","content":"a"},
		{"type":"message","role":"developer","content":"later"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.Instructions != "sys" || len(req.Input) != 2 {
		t.Fatalf("instructions %q, %d items; want sys and 2", req.Instructions, len(req.Input))
	}
	if m, ok := req.Input[1].(*v1.Message); !ok || m.Role != v1.RoleDeveloper {
		t.Errorf("second item = %#v, want a developer message", req.Input[1])
	}
}

func responsesInput(t *testing.T, req *v1.Request) []json.RawMessage {
	t.Helper()
	body, err := (ResponsesTranslator{}).SerializeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Instructions *string `json:"instructions"`
		Input        []json.RawMessage
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Instructions != nil {
		t.Errorf("top-level instructions sent: %q", *wire.Instructions)
	}
	return wire.Input
}
