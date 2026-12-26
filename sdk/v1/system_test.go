package v1

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestSystemMarker(t *testing.T) {
	if got := WrapSystemMarker("rule"); got != "<system>\nrule\n</system>" {
		t.Errorf("WrapSystemMarker = %q", got)
	}
	tests := []struct {
		name, text, want string
		ok               bool
	}{
		{"wrapped", "<system>\nrule\n</system>", "rule", true},
		{"wrapped multi-line", "<system>\na\nb\n</system>", "a\nb", true},
		{"nested marker unwraps one level", "<system>\n<system>\nx\n</system>\n</system>", "<system>\nx\n</system>", true},
		{"text before", "prefix <system>\nrule\n</system>", "", false},
		{"text after", "<system>\nrule\n</system> suffix", "", false},
		{"empty body", "<system>\n\n</system>", "", false},
		{"open and close sharing their newline", "<system>\n</system>", "", false},
		{"no newline after the open tag", "<system>rule\n</system>", "", false},
		{"plain text", "rule", "", false},
		{"empty", "", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := UnwrapSystemMarker(tc.text); got != tc.want || ok != tc.ok {
				t.Errorf("UnwrapSystemMarker = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSplitHoistedSystem(t *testing.T) {
	text := func(role Role, hoist bool, parts ...Part) *Message {
		return &Message{Role: role, Hoist: hoist, Content: parts}
	}
	user := text(RoleUser, true, &TextPart{Text: "u"}) // the flag is ignored on a user message
	positional := text(RoleSystem, false, &TextPart{Text: "keep"})
	call := &FunctionCall{CallID: "c"}

	items := []Item{
		user,
		text(RoleSystem, true, &TextPart{Text: "h1a"}, &ImagePart{ImageURL: "u"}, &OutputTextPart{Text: "h1b"}),
		positional,
		text(RoleDeveloper, true, &TextPart{Text: "h2"}),
		text(RoleSystem, true),
		call,
	}
	rest, hoisted := SplitHoistedSystem(items)
	if hoisted != "h1ah1b\nh2" {
		t.Errorf("hoisted text = %q, want parts concatenated per message and messages joined by a newline", hoisted)
	}
	if diff := cmp.Diff([]Item{user, positional, call}, rest); diff != "" {
		t.Errorf("remaining items (-want +got):\n%s", diff)
	}
	if len(items) != 6 || items[1].(*Message).Role != RoleSystem {
		t.Error("the input slice was modified")
	}

	// Nothing flagged: the very same slice comes back.
	orig := []Item{user, positional}
	same, hoisted := SplitHoistedSystem(orig)
	if hoisted != "" || len(same) != 2 || &same[0] != &orig[0] {
		t.Errorf("no-flag path: text %q, items %v; want the input slice itself", hoisted, same)
	}
	if rest, hoisted := SplitHoistedSystem(nil); rest != nil || hoisted != "" {
		t.Errorf("nil input: %v, %q", rest, hoisted)
	}
}

func TestApplyCanonicalRules_SystemAsUser(t *testing.T) {
	message := func(role Role, texts ...string) *Message {
		m := &Message{Role: role}
		for _, text := range texts {
			m.Content = append(m.Content, &TextPart{Text: text})
		}
		return m
	}
	wrapped := func(text string) *Message { return message(RoleUser, "<system>\n"+text+"\n</system>") }
	system, user, answer := message(RoleSystem, "sys"), message(RoleUser, "hi"), message(RoleAssistant, "hello")
	later := message(RoleSystem, "later")
	image := &ImagePart{ImageURL: "https://example.com/plan.png"}
	hoisted := message(RoleSystem, "first of all")
	hoisted.Hoist = true
	anchored := message(RoleDeveloper, "later")
	anchored.ID, anchored.CacheConfig = "msg_1", &ItemCacheConfig{Anchor: true}
	anchoredTurn := wrapped("later")
	anchoredTurn.ID, anchoredTurn.CacheConfig = "msg_1", &ItemCacheConfig{Anchor: true}
	thought := &Reasoning{Content: "pondered"}

	for _, tc := range []struct {
		name         string
		instructions string
		input        []Item
		want         *Request // nil: the request itself
	}{
		{name: "the first message stays", input: []Item{system, user, answer}},
		{name: "a first message after reasoning stays", input: []Item{thought, system, user}},
		{name: "a later message is wrapped where it stands", input: []Item{system, user, later, answer},
			want: &Request{Input: []Item{system, user, wrapped("later"), answer}}},
		{name: "after instructions the first message is a later one", instructions: "be brief", input: []Item{system, user},
			want: &Request{Instructions: "be brief", Input: []Item{wrapped("sys"), user}}},
		{name: "after a tool call", input: []Item{&FunctionCall{CallID: "c"}, later},
			want: &Request{Input: []Item{&FunctionCall{CallID: "c"}, wrapped("later")}}},
		{name: "a hoisted message goes first", instructions: "be brief", input: []Item{user, hoisted, later},
			want: &Request{Instructions: "be brief\nfirst of all", Input: []Item{user, wrapped("later")}}},
		{name: "a hoisted message alone starts the conversation", input: []Item{system, hoisted},
			want: &Request{Instructions: "first of all", Input: []Item{wrapped("sys")}}},
		{name: "a hoisted message with nothing to wrap is left to the translator", input: []Item{user, hoisted}},
		{name: "the anchor and the id stay on the turn", input: []Item{user, anchored},
			want: &Request{Input: []Item{user, anchoredTurn}}},
		{name: "only the text is kept", input: []Item{user, &Message{Role: RoleSystem, Content: []Part{&TextPart{Text: "a"}, image, &OutputTextPart{Text: "b"}}}},
			want: &Request{Input: []Item{user, wrapped("ab")}}},
		{name: "a message without text goes, with the reasoning before it", input: []Item{user, thought, &Message{Role: RoleSystem, Content: []Part{image}}, answer},
			want: &Request{Input: []Item{user, answer}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &Request{Model: ModelRefs{"m"}, Instructions: tc.instructions, Input: tc.input}
			before, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			got, left := ApplyCanonicalRules(req, WireRules{SystemAsUser: true, ReasoningField: "reasoning"})
			if want := (WireRules{ReasoningField: "reasoning"}); left != want {
				t.Errorf("rules left = %+v, want %+v", left, want)
			}
			if tc.want == nil {
				if got != req {
					t.Errorf("request = %+v, want the one passed in", got)
				}
			} else {
				tc.want.Model = req.Model
				if diff := cmp.Diff(tc.want, got); diff != "" {
					t.Errorf("request (-want +got):\n%s", diff)
				}
			}
			after, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Errorf("the caller's request changed\n from %s\n to   %s", before, after)
			}
		})
	}
}

func TestApplyCanonicalRules_LeavesTheRest(t *testing.T) {
	req := &Request{Input: []Item{
		&Message{Role: RoleUser, Content: []Part{&TextPart{Text: "hi"}}},
		&Message{Role: RoleSystem, Content: []Part{&TextPart{Text: "later"}}},
	}}
	for _, rules := range []WireRules{{}, {SystemInPlace: true}, {ReasoningField: "reasoning", UserTurnRequired: true}} {
		if got, left := ApplyCanonicalRules(req, rules); got != req || left != rules {
			t.Errorf("%+v: request %p with %+v, want %p with the rules unchanged", rules, got, left, req)
		}
	}
}
