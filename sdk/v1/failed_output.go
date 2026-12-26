package v1

import "strings"

// failedCallText is part of messages already sent: a changed word breaks the upstream's prompt cache.
const failedCallText = "This tool call failed."

// FailureAsText returns an output with StatusFailed as one without a status whose text starts with a line saying that the call failed, for a wire shape with no field for it. Images and files stay. out is never modified, and is returned itself when it has another status.
//
// Content is set when out has it, and Output then holds its text too, for a shape that takes only a string.
func FailureAsText(out *FunctionCallOutput) *FunctionCallOutput {
	if out.Status != StatusFailed {
		return out
	}
	var contentText strings.Builder
	hasText := false
	for _, p := range out.Content {
		switch p := p.(type) {
		case *TextPart:
			contentText.WriteString(p.Text)
			hasText = true
		case *OutputTextPart:
			contentText.WriteString(p.Text)
			hasText = true
		}
	}
	text := out.Output
	if text == "" {
		text = contentText.String()
	}
	stated := *out
	stated.Status = ""
	stated.Output = failedCallText
	if strings.TrimSpace(text) != "" {
		stated.Output += "\n" + text
	}
	if len(out.Content) > 0 {
		first := failedCallText
		if !hasText {
			first = stated.Output
		}
		stated.Content = append([]Part{&TextPart{Text: first}}, out.Content...)
	}
	return &stated
}
