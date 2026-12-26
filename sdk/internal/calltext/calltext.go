// Package calltext holds what writing the state of a tool call into its output takes, whatever the words and the upstream: the text of an output apart from its images and files, and a length of time in words. Which words are written, and when, is up to the caller.
package calltext

import (
	"fmt"
	"strings"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// Split returns out's text and its other parts.
func Split(out *v1.FunctionCallOutput) (text string, media []v1.Part) {
	var b strings.Builder
	for _, p := range out.Content {
		switch p := p.(type) {
		case *v1.TextPart:
			b.WriteString(p.Text)
		case *v1.OutputTextPart:
			b.WriteString(p.Text)
		default:
			media = append(media, p)
		}
	}
	if out.Output != "" {
		return out.Output, media
	}
	return b.String(), media
}

// WithText returns the content of a message or an output that holds text and media.
func WithText(text string, media []v1.Part) []v1.Part {
	return append([]v1.Part{&v1.TextPart{Text: text}}, media...)
}

// Set replaces out's output with text and media. With media the text stands in both forms, because some shapes' results take a string only.
func Set(out *v1.FunctionCallOutput, text string, media []v1.Part) {
	out.Output, out.Content = text, nil
	if len(media) > 0 {
		out.Content = WithText(text, media)
	}
}

// Seconds writes seconds in whole units, leaving out those that are zero.
func Seconds(seconds int) string {
	var parts []string
	for _, unit := range []struct {
		name    string
		seconds int
	}{{"hour", 3600}, {"minute", 60}, {"second", 1}} {
		n := seconds / unit.seconds
		seconds %= unit.seconds
		switch {
		case n == 1:
			parts = append(parts, "1 "+unit.name)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", n, unit.name))
		}
	}
	if len(parts) == 0 {
		return "0 seconds"
	}
	return strings.Join(parts, " ")
}

// StillRunning says of a running call how long it has run and been silent, as far as out tells, without a full stop.
func StillRunning(out *v1.FunctionCallOutput) string {
	text := out.CallID + " is still running"
	if out.RunningSeconds != nil {
		text = out.CallID + " has been running for " + Seconds(*out.RunningSeconds) + " and has not finished"
	}
	if out.SilentSeconds != nil {
		text += "; it last printed something " + Seconds(*out.SilentSeconds) + " ago"
	}
	return text
}
