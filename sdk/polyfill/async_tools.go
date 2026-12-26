package polyfill

import (
	"fmt"
	"slices"
	"strings"

	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	// AsyncToolsText is the form AsyncToolsFallback writes.
	AsyncToolsText Version = Version(v1.AsyncToolsFallback)
	// AsyncToolsNative is the vendor's own form. No shape has one yet, so it is sent as AsyncToolsText.
	AsyncToolsNative Version = Version(v1.AsyncToolsNative)
)

// AsyncTools decides how the outputs of a call that reported progress are sent. A request can choose, through v1.TranslationConfig.
var AsyncTools = mustDefine(definition{
	name:     "async_tools",
	shapes:   []Shape{ChatCompletions, Responses, Messages, Gemini},
	versions: []Version{AsyncToolsText, AsyncToolsNative},
	def:      AsyncToolsText,
	offered:  true,
})

const (
	// maxArguments is how many characters of a call's arguments a text repeats. Changing it, like changing any wording below, changes messages already sent and so breaks the upstream's prompt cache.
	maxArguments = 300
	// silentLimit is the silence, in seconds, from which a progress text asks whether the call is stuck.
	silentLimit = 60

	fromTools = "From the program that runs your tools, not from the user. "
)

// AsyncToolsFallback returns req with the outputs of running calls in a form every model takes. A call's first output stays its tool result, as a note that the call runs when it is in progress. Every later output becomes a user message with the progress or the final output.
//
// Each text depends only on the items up to its own, so it stays the same in every later request. Outputs before the first one with a status are left alone. req is never modified, and is returned itself when no output has a status.
func AsyncToolsFallback(req *v1.Request) *v1.Request {
	from := slices.IndexFunc(req.Input, func(it v1.Item) bool {
		out, ok := it.(*v1.FunctionCallOutput)
		return ok && out.Status != ""
	})
	if from < 0 {
		return req
	}
	var calls toolCalls
	items := make([]v1.Item, len(req.Input))
	for i, it := range req.Input {
		switch v := it.(type) {
		case *v1.FunctionCall:
			calls.add(v.CallID, describeCall(v))
		case *v1.FunctionCallOutput:
			call, late := calls.report(v)
			if i >= from {
				it = outputItem(v, call, late, &calls)
			}
		}
		items[i] = it
	}
	changed := *req
	changed.Input = items
	return &changed
}

// toolCall is what the history says of one call up to some item.
type toolCall struct {
	id string
	// label names the call in a text: its id, and its name and arguments when the history holds the call.
	label             string
	reported, running bool
}

// toolCalls are the calls of a history in the order they were made.
type toolCalls struct {
	made []*toolCall
	byID map[string]*toolCall
}

// add starts a call. A later call that reuses an id takes the id over.
func (c *toolCalls) add(id, label string) *toolCall {
	if old := c.byID[id]; old != nil {
		old.running = false
	}
	if c.byID == nil {
		c.byID = map[string]*toolCall{}
	}
	call := &toolCall{id: id, label: label}
	c.byID[id] = call
	c.made = append(c.made, call)
	return call
}

// report records an output and says whether its call had one before.
func (c *toolCalls) report(out *v1.FunctionCallOutput) (call *toolCall, late bool) {
	call = c.byID[out.CallID]
	if call == nil {
		call = c.add(out.CallID, out.CallID)
	}
	late = call.reported
	call.reported, call.running = true, out.Status == v1.StatusInProgress
	return call, late
}

func (c *toolCalls) running() []string {
	var ids []string
	for _, call := range c.made {
		if call.running {
			ids = append(ids, call.id)
		}
	}
	return ids
}

func outputItem(out *v1.FunctionCallOutput, call *toolCall, late bool, calls *toolCalls) v1.Item {
	text, media := splitOutput(out)
	switch {
	case !late && !call.running:
		// canonical: Status, RunningSeconds and SilentSeconds of a call's only output dropped — the translators write a tool result from its output and, when it failed, say so (v1.FailureAsText).
		return out
	case !late:
		// canonical: RunningSeconds and SilentSeconds of a call's first output dropped — the note only says that the call runs; how long follows with the progress.
		result := &v1.FunctionCallOutput{CallID: out.CallID, CacheConfig: out.CacheConfig}
		if note := startedText(call, text); len(media) == 0 {
			result.Output = note
		} else {
			result.Content = withText(note, media)
		}
		return result
	}
	var message string
	if call.running {
		message = progressText(call, out, text)
	} else {
		message = finalText(call, out, text, calls.running())
	}
	return &v1.Message{Role: v1.RoleUser, Content: withText(message, media), CacheConfig: out.CacheConfig}
}

func startedText(call *toolCall, output string) string {
	text := call.label + " has started and is running in the background. That is normal for a call that takes a while: leave it running, and do not start a second copy. It has not finished, so do not start a step that needs its result. When it ends, its real output will come as text in a user message that names " + call.id + ", not as another tool result; only that message tells how it ended. Now do other work, or say in one short line that it is running and end your turn."
	return text + outputSoFar(output)
}

func progressText(call *toolCall, out *v1.FunctionCallOutput, output string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<call_time id=\"%s\">\n%s%s ", call.id, fromTools, call.label)
	if out.RunningSeconds != nil {
		b.WriteString("has been running for " + duration(*out.RunningSeconds) + " and has not finished. ")
	} else {
		b.WriteString("is still running and has not finished. ")
	}
	switch silent := out.SilentSeconds; {
	case silent == nil:
		b.WriteString("Leave it running, say so in one short line and end your turn.")
	case *silent < silentLimit:
		b.WriteString("It printed something " + duration(*silent) + " ago, so it is still active. Leave it running, say so in one short line and end your turn.")
	default:
		b.WriteString("It has printed nothing for the last " + duration(*silent) + ". If that fits how long this call should take, leave it running, say so in one short line and end your turn. If it looks stuck and you have a tool that stops a call, stop " + call.id + ".")
	}
	b.WriteString(outputSoFar(output) + "\n</call_time>")
	return b.String()
}

func finalText(call *toolCall, out *v1.FunctionCallOutput, output string, running []string) string {
	ended, use := "finished", ", so use it now:"
	switch out.Status {
	case v1.StatusFailed:
		ended = "failed"
	case v1.StatusIncomplete:
		ended, use = "was stopped", ". Run it again only if its output is still needed. What it printed before it was stopped:"
	}
	if out.RunningSeconds != nil {
		ended += " after " + duration(*out.RunningSeconds)
	}
	if output == "" {
		output = "(no output)"
	}
	// canonical: SilentSeconds of a late final output dropped — the call has ended, so its silence says nothing.
	text := fmt.Sprintf("<call_result id=\"%s\">\n%s%s %s. This is the real and final output of the call; nothing more will come for it%s\n%s\n</call_result>", call.id, fromTools, call.label, ended, use, output)
	if len(running) > 0 {
		text += "\nStill running, output not here yet: " + strings.Join(running, ", ") + "."
	}
	return text
}

func outputSoFar(output string) string {
	if output == "" {
		return ""
	}
	return "\nOutput so far:\n" + output
}

// describeCall names call by its id, name and arguments, the arguments cut after maxArguments characters.
func describeCall(call *v1.FunctionCall) string {
	arguments, n := call.Arguments, 0
	for i := range arguments {
		if n == maxArguments {
			arguments = arguments[:i] + "... (shortened)"
			break
		}
		n++
	}
	return call.CallID + " (" + strings.TrimSpace(call.Name+" "+arguments) + ")"
}

// splitOutput returns out's text and its other parts.
func splitOutput(out *v1.FunctionCallOutput) (text string, media []v1.Part) {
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

func withText(text string, media []v1.Part) []v1.Part {
	return append([]v1.Part{&v1.TextPart{Text: text}}, media...)
}

// duration writes seconds in whole units, leaving out those that are zero.
func duration(seconds int) string {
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
