package v1

import "strings"

// System-marker wrapping is the canonical downgrade form for a system item
// that a wire shape or model cannot express as a real system turn: the item
// rides as a user turn wholly enclosed in the markers. Adapters restore the
// system role on parse when a user turn is exactly this form, so the marker
// never surfaces as user text on replay. Substring occurrences never unwrap —
// quoted or embedded content must not be promotable to system priority.
const (
	SystemMarkerOpen  = "<system>\n"
	SystemMarkerClose = "\n</system>"
)

// WrapSystemMarker encloses system-item text in the marker form.
func WrapSystemMarker(text string) string {
	return SystemMarkerOpen + text + SystemMarkerClose
}

// UnwrapSystemMarker returns the inner text when the whole string is exactly
// the marker form.
func UnwrapSystemMarker(text string) (string, bool) {
	if len(text) <= len(SystemMarkerOpen)+len(SystemMarkerClose) ||
		!strings.HasPrefix(text, SystemMarkerOpen) || !strings.HasSuffix(text, SystemMarkerClose) {
		return "", false
	}
	return text[len(SystemMarkerOpen) : len(text)-len(SystemMarkerClose)], true
}

// SplitHoistedSystem removes hoist-flagged system/developer messages from
// items and returns their texts joined with "\n". Serializers merge the text
// into the shape's start-of-conversation system form (top-level system,
// systemInstruction, leading system message). The original slice is returned
// untouched when nothing is flagged.
func SplitHoistedSystem(items []Item) ([]Item, string) {
	flagged := false
	for _, it := range items {
		if m, ok := systemMessage(it); ok && m.Hoist {
			flagged = true
			break
		}
	}
	if !flagged {
		return items, ""
	}
	var texts []string
	rest := make([]Item, 0, len(items))
	for _, it := range items {
		if m, ok := systemMessage(it); ok && m.Hoist {
			if s := systemText(m); s != "" {
				texts = append(texts, s)
			}
			continue
		}
		rest = append(rest, it)
	}
	return rest, strings.Join(texts, "\n")
}

// ApplyCanonicalRules applies the rules whose form can be written in canonical, the same way for every shape, and returns the request to serialize with the rules left for the translator. req is never modified, and is returned itself when nothing in it changes.
func ApplyCanonicalRules(req *Request, rules WireRules) (*Request, WireRules) {
	if rules.SystemAsUser {
		req, rules.SystemAsUser = systemAsUser(req), false
	}
	return req, rules
}

// systemAsUser returns req with every system message after the request's first message as a user turn in the WrapSystemMarker form; one with no text is left out. Hoisted messages count as the start of the conversation and move to Instructions.
func systemAsUser(req *Request) *Request {
	items, instructions := SplitHoistedSystem(req.Input)
	switch {
	case instructions == "":
		instructions = req.Instructions
	case req.Instructions != "":
		instructions = req.Instructions + "\n" + instructions
	}

	started := instructions != ""
	var out []Item // nil until an item changes
	for i, it := range items {
		m, ok := systemMessage(it)
		if !ok || !started {
			if it.ItemType() != ItemTypeReasoning {
				started = true
			}
			if out != nil {
				out = append(out, it)
			}
			continue
		}
		if out == nil {
			out = append(make([]Item, 0, len(items)), items[:i]...)
		}
		// canonical: non-text parts of a system message sent as a user turn dropped — the WrapSystemMarker form holds text only.
		text := systemText(m)
		if text == "" {
			// Reasoning belongs to the assistant message right after it; without the message between them it would join a later one.
			for len(out) > 0 && out[len(out)-1].ItemType() == ItemTypeReasoning {
				out = out[:len(out)-1]
			}
			continue
		}
		turn := *m
		turn.Role, turn.Content = RoleUser, []Part{&TextPart{Text: WrapSystemMarker(text)}}
		out = append(out, &turn)
	}
	if out == nil {
		return req
	}
	changed := *req
	changed.Instructions, changed.Input = instructions, out
	return &changed
}

// systemMessage returns it as a message when its role is system or developer.
func systemMessage(it Item) (*Message, bool) {
	m, ok := it.(*Message)
	return m, ok && (m.Role == RoleSystem || m.Role == RoleDeveloper)
}

// systemText is a system message's text parts concatenated.
func systemText(m *Message) string {
	var sb strings.Builder
	for _, p := range m.Content {
		switch tp := p.(type) {
		case *TextPart:
			sb.WriteString(tp.Text)
		case *OutputTextPart:
			sb.WriteString(tp.Text)
		}
	}
	return sb.String()
}
