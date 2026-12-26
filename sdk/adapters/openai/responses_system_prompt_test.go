package openai

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

var instructionsAsMessage = v1.WireRules{InstructionsAsMessage: true}

func respSystem(text string, hoist bool) *v1.Message {
	return &v1.Message{Role: v1.RoleSystem, Hoist: hoist, Content: []v1.Part{&v1.TextPart{Text: text}}}
}

func TestResponsesSerializeRequest_InstructionsAsMessage(t *testing.T) {
	const developer = `{"type":"message","role":"developer","content":[{"type":"input_text","text":%s}]}`
	message := func(text string) string {
		quoted, _ := json.Marshal(text)
		return string(bytes.Replace([]byte(developer), []byte("%s"), quoted, 1))
	}
	const hi = `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`
	for _, tc := range []struct {
		name         string
		instructions string
		input        []v1.Item
		rules        v1.WireRules
		want         string
	}{
		{
			name: "instructions, then hoisted text; other system messages stay in place", instructions: "base",
			input: []v1.Item{respSystem("leading", false), respUserText("hi"), respSystem("hoisted", true), respSystem("later", false)},
			want:  `[` + message("base\nhoisted") + `,` + message("leading") + `,` + hi + `,` + message("later") + `]`,
		},
		{name: "hoisted alone", input: []v1.Item{respUserText("hi"), respSystem("hoisted", true)}, want: `[` + message("hoisted") + `,` + hi + `]`},
		{name: "instructions alone", instructions: "base", input: []v1.Item{respUserText("hi")}, want: `[` + message("base") + `,` + hi + `]`},
		{name: "no system prompt", input: []v1.Item{respUserText("hi"), respSystem("later", false)}, want: `[` + hi + `,` + message("later") + `]`},
		{name: "hoisted without text", input: []v1.Item{respUserText("hi"), respSystem("", true)}, want: `[` + hi + `]`},
		{
			name: "with later system messages as user turns", instructions: "base", rules: v1.WireRules{SystemAsUser: true},
			input: []v1.Item{respUserText("hi"), respSystem("later", false)},
			want:  `[` + message("base") + `,` + hi + `,{"type":"message","role":"user","content":[{"type":"input_text","text":"<system>\nlater\n</system>"}]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.rules.InstructionsAsMessage = true
			got, err := ResponsesTranslator{}.SerializeRequestWithRules(&v1.Request{Model: v1.ModelRefs{"m"}, Instructions: tc.instructions, Input: tc.input}, tc.rules)
			if err != nil {
				t.Fatal(err)
			}
			respJSONEq(t, got, `{"model":"m","input":`+tc.want+`,"store":false,"include":["reasoning.encrypted_content"]}`)
		})
	}
}

// What the caller gets back does not depend on where the system prompt was sent: a buffered answer repeats it as instructions, a streamed one leaves it out.
func TestResponsesAnswer_InstructionsAsMessage(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}, Instructions: "base", Input: []v1.Item{respUserText("hi"), respSystem("hoisted", true)}}
	if _, err := (ResponsesTranslator{}).SerializeRequestWithRules(req, instructionsAsMessage); err != nil {
		t.Fatal(err)
	}
	buffered, err := ResponsesTranslator{}.SerializeResponse(&v1.Response{ID: "r", Model: "m", FinishReason: v1.FinishReasonStop}, req)
	if err != nil {
		t.Fatal(err)
	}
	respJSONEq(t, respMember(t, buffered, "instructions"), `"base\nhoisted"`)

	frames := respStream(t, ResponsesTranslator{}.NewFromCanonicalStreamFor(req),
		canonicalChunk(v1.EventGenerationCreated, v1.GenerationCreatedEvent{ID: "gen_1", Model: "m"}),
		canonicalChunk(v1.EventGenerationCompleted, v1.GenerationCompletedEvent{ID: "gen_1", Status: v1.StatusCompleted, FinishReason: v1.FinishReasonStop}))
	if got, ok := respTerminal(t, respData(t, frames, ResponsesEventCompleted))["instructions"]; !ok || got != nil {
		t.Errorf("streamed instructions = %v (present: %v), want null", got, ok)
	}
}
