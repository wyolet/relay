package openai

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func ccSystem(text string) *v1.Message {
	return &v1.Message{Role: v1.RoleSystem, Content: []v1.Part{&v1.TextPart{Text: text}}}
}

func ccDeveloper(text string) *v1.Message {
	return &v1.Message{Role: v1.RoleDeveloper, Content: []v1.Part{&v1.TextPart{Text: text}}}
}

func wrappedUser(text string) string {
	b, _ := json.Marshal(v1.WrapSystemMarker(text))
	return `{"role":"user","content":` + string(b) + `}`
}

func TestCCSerializeRequestWithRules_SystemPlacement(t *testing.T) {
	asUser := v1.WireRules{SystemAsUser: true}
	userTurn := v1.WireRules{UserTurnRequired: true}
	for _, tc := range []struct {
		name         string
		instructions string
		input        []v1.Item
		rules        v1.WireRules
		want         string
	}{
		{
			name:         "a later system message stays a system message where it stands",
			instructions: "sys",
			input:        []v1.Item{ccUser("a"), ccAssistant("b"), ccDeveloper("now in French")},
			want:         `[{"role":"system","content":"sys"},{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"system","content":"now in French"}]`,
		},
		{
			name:         "every system message after the first is a wrapped user turn",
			instructions: "sys",
			input:        []v1.Item{ccSystem("more"), ccUser("a"), ccAssistant("b"), ccDeveloper("now in French")},
			rules:        asUser,
			want:         `[{"role":"system","content":"sys"},` + wrappedUser("more") + `,{"role":"user","content":"a"},{"role":"assistant","content":"b"},` + wrappedUser("now in French") + `]`,
		},
		{
			name:         "SystemInPlace keeps the shape's own form",
			instructions: "sys",
			input:        []v1.Item{ccUser("a"), ccAssistant("b"), ccDeveloper("now in French")},
			rules:        v1.WireRules{SystemInPlace: true},
			want:         `[{"role":"system","content":"sys"},{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"system","content":"now in French"}]`,
		},
		{
			name:  "a first system item without instructions stays a system message",
			input: []v1.Item{ccSystem("sys"), ccUser("a"), ccSystem("later")},
			rules: asUser,
			want:  `[{"role":"system","content":"sys"},{"role":"user","content":"a"},` + wrappedUser("later") + `]`,
		},
		{
			name:  "a wrapped system message with no text is not sent",
			input: []v1.Item{ccUser("a"), &v1.Message{Role: v1.RoleSystem}},
			rules: asUser,
			want:  `[{"role":"user","content":"a"}]`,
		},
		{
			name:         "instructions alone are repeated as a user turn",
			instructions: "sys",
			rules:        userTurn,
			want:         `[{"role":"system","content":"sys"},` + wrappedUser("sys") + `]`,
		},
		{
			name:         "system messages alone end with the last one as a user turn",
			instructions: "sys",
			input:        []v1.Item{ccSystem("go")},
			rules:        userTurn,
			want:         `[{"role":"system","content":"sys"},{"role":"system","content":"go"},` + wrappedUser("go") + `]`,
		},
		{
			name:         "a conversation with a turn of its own gets no added turn",
			instructions: "sys",
			input:        []v1.Item{ccUser("a")},
			rules:        userTurn,
			want:         `[{"role":"system","content":"sys"},{"role":"user","content":"a"}]`,
		},
		{
			name:         "system messages wrapped after the first already give the conversation a turn",
			instructions: "sys",
			input:        []v1.Item{ccSystem("go")},
			rules:        v1.WireRules{SystemAsUser: true, UserTurnRequired: true},
			want:         `[{"role":"system","content":"sys"},` + wrappedUser("go") + `]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := ccMessages(t, &v1.Request{Model: v1.ModelRefs{"m"}, Instructions: tc.instructions, Input: tc.input}, tc.rules)
			got, _ := json.Marshal(msgs)
			assertJSON(t, got, tc.want)
		})
	}
}

// Wrapped system messages and the added user turn never change how an earlier message renders as the conversation grows, so an upstream prefix cache keeps matching. The added turn is the one message allowed to go: it exists only while nothing else follows the system messages.
func TestCCSerializeRequestWithRules_SystemRenderingKeepsEarlierBytes(t *testing.T) {
	steps := [][]v1.Item{
		{ccSystem("sys")},
		{ccSystem("sys"), ccSystem("event")},
		{ccSystem("sys"), ccSystem("event"), ccAssistant("ok")},
		{ccSystem("sys"), ccSystem("event"), ccAssistant("ok"), ccUser("a"), ccDeveloper("now in French")},
		{ccSystem("sys"), ccSystem("event"), ccAssistant("ok"), ccUser("a"), ccDeveloper("now in French"), ccAssistant("bien"), ccUser("b")},
	}
	for _, rules := range []v1.WireRules{
		{},
		{SystemAsUser: true},
		{UserTurnRequired: true},
		{SystemAsUser: true, UserTurnRequired: true},
		{ReasoningField: "reasoning", UserTurnRequired: true},
	} {
		withoutAddedTurn := rules
		withoutAddedTurn.UserTurnRequired = false
		var kept []json.RawMessage
		for i, input := range steps {
			req := &v1.Request{Model: v1.ModelRefs{"m"}, Input: input}
			msgs := ccMessages(t, req, rules)
			own := len(ccMessages(t, req, withoutAddedTurn))
			if len(msgs) < len(kept) {
				t.Fatalf("%+v step %d: %d messages, fewer than the %d kept from before", rules, i, len(msgs), len(kept))
			}
			for j := range kept {
				if !bytes.Equal(kept[j], msgs[j]) {
					t.Errorf("%+v step %d: message %d changed:\n%s\nwant\n%s", rules, i, j, msgs[j], kept[j])
				}
			}
			kept = msgs[:own]
		}
	}
}
