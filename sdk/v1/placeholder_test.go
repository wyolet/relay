package v1

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func textMessage(role Role, hoist bool, text string) *Message {
	return &Message{Role: role, Hoist: hoist, Content: []Part{&TextPart{Text: text}}}
}

func TestReplaceAsyncToolsPlaceholder(t *testing.T) {
	conversation := func(text string) *Request {
		return &Request{
			Instructions: "A " + text + " B " + text,
			Input: []Item{
				textMessage(RoleSystem, false, "Leading: "+text),
				textMessage(RoleDeveloper, false, text),
				textMessage(RoleUser, false, "{{relay.async_tools}}"),
				&FunctionCall{CallID: "c1", Name: "f", Arguments: `{"a":"{{relay.async_tools}}"}`},
				&FunctionCallOutput{CallID: "c1", Output: "{{relay.async_tools}}"},
				textMessage(RoleSystem, false, "{{relay.async_tools}} {{relay.other}}"),
				textMessage(RoleAssistant, false, "{{relay.async_tools}}"),
				textMessage(RoleUser, true, "{{relay.async_tools}}"),
				&Message{Role: RoleSystem, Hoist: true, Content: []Part{&OutputTextPart{Text: "Hoisted: " + text}, &TextPart{Text: text}}},
			},
		}
	}
	req := conversation("{{relay.async_tools}}")

	if diff := cmp.Diff(conversation("TEXT"), req.ReplaceAsyncToolsPlaceholder("TEXT")); diff != "" {
		t.Errorf("replaced (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(conversation("{{relay.async_tools}}"), req); diff != "" {
		t.Errorf("the request itself changed (-want +got):\n%s", diff)
	}
}

func TestReplaceAsyncToolsPlaceholder_NothingToReplace(t *testing.T) {
	req := &Request{Instructions: "{{name}}", Input: []Item{textMessage(RoleSystem, false, "Be brief."), textMessage(RoleUser, false, "{{relay.async_tools}}")}}
	allocs := testing.AllocsPerRun(10, func() {
		if req.ReplaceAsyncToolsPlaceholder("TEXT") != req {
			t.Error("another request was returned")
		}
	})
	if allocs != 0 {
		t.Errorf("%v allocations, want none", allocs)
	}
}

func TestRequest_Validate_Placeholders(t *testing.T) {
	user := textMessage(RoleUser, false, "hi")
	inInstructions := func(text string) *Request { return &Request{Instructions: text, Input: []Item{user}} }
	for _, tc := range []struct {
		name string
		req  *Request
		// want are parts of the error, none when the request is valid.
		want []string
	}{
		{"the placeholder", inInstructions("a {{relay.async_tools}} b"), nil},
		{"the harness's own braces", inInstructions("{{name}} {{ relays.x }} {{my.relay.x}} {{relay}} {relay.x}"), nil},
		{"misspelled", inInstructions("{{relay.async_tools}} {{relay.async_tool}}"), []string{"instructions", `"{{relay.async_tool}}"`}},
		{"spaces", inInstructions("a {{ relay.async_tools }} b"), []string{"instructions", `"{{ relay.async_tools }}"`}},
		{"space after the dot", inInstructions("{{relay. async_tools}}"), []string{`"{{relay. async_tools}}"`}},
		{"no name", inInstructions("{{relay.}}"), []string{`"{{relay.}}"`}},
		{"in a leading system message", &Request{Input: []Item{textMessage(RoleSystem, false, "x"), textMessage(RoleDeveloper, false, "{{relay.x}}"), user}}, []string{"input[1]", `"{{relay.x}}"`}},
		{"in a hoisted system message", &Request{Input: []Item{user, textMessage(RoleSystem, true, "{{relay.x}}")}}, []string{"input[1]", `"{{relay.x}}"`}},
		{"in a later system message", &Request{Input: []Item{user, textMessage(RoleSystem, false, "{{relay.x}}")}}, nil},
		{"in a user message", &Request{Input: []Item{textMessage(RoleUser, false, "{{relay.x}}")}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.Validate()
			if (err != nil) != (tc.want != nil) {
				t.Fatalf("Validate() = %v, want an error: %t", err, tc.want != nil)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Validate() = %v, want %s in it", err, want)
				}
			}
		})
	}
}
