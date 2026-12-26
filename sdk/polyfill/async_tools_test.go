package polyfill

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func seconds(n int) *int { return &n }

func userText(text string) *v1.Message {
	return &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: text}}}
}

func shellCall(id, arguments string) *v1.FunctionCall {
	return &v1.FunctionCall{CallID: id, Name: "shell", Arguments: arguments}
}

func started(id string) *v1.FunctionCallOutput {
	return &v1.FunctionCallOutput{CallID: id, Status: v1.StatusInProgress}
}

const startedC1 = `c1 (shell {"command":"make test"}) has started and is running in the background. That is normal for a call that takes a while: leave it running, and do not start a second copy. It has not finished, so do not start a step that needs its result. When it ends, its real output will come as text in a user message that names c1, not as another tool result; only that message tells how it ended. Now do other work, or say in one short line that it is running and end your turn.`

// Shipped wordings are part of the contract: a changed word breaks the prompt cache of every running conversation.
func TestAsyncToolsFallback_Texts(t *testing.T) {
	const from = "From the program that runs your tools, not from the user. " + `c1 (shell {"command":"make test"}) `
	for _, tc := range []struct {
		name string
		out  v1.FunctionCallOutput
		want string
	}{
		{"progress without numbers", v1.FunctionCallOutput{Status: v1.StatusInProgress},
			`<call_time id="c1">` + "\n" + from + "is still running and has not finished. Leave it running, say so in one short line and end your turn.\n</call_time>"},
		{"progress, silent for 59 seconds", v1.FunctionCallOutput{Status: v1.StatusInProgress, RunningSeconds: seconds(3661), SilentSeconds: seconds(59)},
			`<call_time id="c1">` + "\n" + from + "has been running for 1 hour 1 minute 1 second and has not finished. It printed something 59 seconds ago, so it is still active. Leave it running, say so in one short line and end your turn.\n</call_time>"},
		{"progress, silent for 60 seconds", v1.FunctionCallOutput{Status: v1.StatusInProgress, SilentSeconds: seconds(60)},
			`<call_time id="c1">` + "\n" + from + "is still running and has not finished. It has printed nothing for the last 1 minute. If that fits how long this call should take, leave it running, say so in one short line and end your turn. If it looks stuck and you have a tool that stops a call, stop c1.\n</call_time>"},
		{"progress with output", v1.FunctionCallOutput{Status: v1.StatusInProgress, RunningSeconds: seconds(600), SilentSeconds: seconds(0), Output: "120 of 228 done"},
			`<call_time id="c1">` + "\n" + from + "has been running for 10 minutes and has not finished. It printed something 0 seconds ago, so it is still active. Leave it running, say so in one short line and end your turn.\nOutput so far:\n120 of 228 done\n</call_time>"},
		{"completed", v1.FunctionCallOutput{Status: v1.StatusCompleted, RunningSeconds: seconds(905), Output: "ok"},
			`<call_result id="c1">` + "\n" + from + "finished after 15 minutes 5 seconds. This is the real and final output of the call; nothing more will come for it, so use it now:\nok\n</call_result>"},
		{"no status", v1.FunctionCallOutput{Output: "ok"},
			`<call_result id="c1">` + "\n" + from + "finished. This is the real and final output of the call; nothing more will come for it, so use it now:\nok\n</call_result>"},
		{"failed without output", v1.FunctionCallOutput{Status: v1.StatusFailed},
			`<call_result id="c1">` + "\n" + from + "failed. This is the real and final output of the call; nothing more will come for it, so use it now:\n(no output)\n</call_result>"},
		{"stopped", v1.FunctionCallOutput{Status: v1.StatusIncomplete, RunningSeconds: seconds(7200), Output: "12 of 228 done"},
			`<call_result id="c1">` + "\n" + from + "was stopped after 2 hours. This is the real and final output of the call; nothing more will come for it. Run it again only if its output is still needed. What it printed before it was stopped:\n12 of 228 done\n</call_result>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.out.CallID = "c1"
			call := shellCall("c1", `{"command":"make test"}`)
			got := AsyncToolsFallback(&v1.Request{Input: []v1.Item{call, started("c1"), &tc.out}})
			want := []v1.Item{call, &v1.FunctionCallOutput{CallID: "c1", Output: startedC1}, userText(tc.want)}
			if diff := cmp.Diff(want, got.Input); diff != "" {
				t.Errorf("items (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAsyncToolsFallback_FirstReportWithOutput(t *testing.T) {
	first := &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress, Output: "compiling"}
	got := AsyncToolsFallback(&v1.Request{Input: []v1.Item{shellCall("c1", `{"command":"make test"}`), first}})
	want := &v1.FunctionCallOutput{CallID: "c1", Output: startedC1 + "\nOutput so far:\ncompiling"}
	if diff := cmp.Diff(v1.Item(want), got.Input[1]); diff != "" {
		t.Errorf("result (-want +got):\n%s", diff)
	}
}

// A final text names the calls that run at its place in the history, in the order they were made, and a call that has reported nothing yet is not one of them.
func TestAsyncToolsFallback_NamesTheCallsStillRunning(t *testing.T) {
	history := []v1.Item{
		shellCall("c1", "{}"), shellCall("c2", "{}"), shellCall("c3", "{}"),
		started("c3"), started("c2"), started("c1"),
		&v1.FunctionCallOutput{CallID: "c2", Status: v1.StatusCompleted, Output: "ok"},
		shellCall("c4", "{}"),
		&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Output: "ok"},
		&v1.FunctionCallOutput{CallID: "c3", Status: v1.StatusCompleted, Output: "ok"},
	}
	got := AsyncToolsFallback(&v1.Request{Input: history}).Input
	for i, want := range map[int]string{
		6: "</call_result>\nStill running, output not here yet: c1, c3.",
		8: "</call_result>\nStill running, output not here yet: c3.",
		9: "</call_result>",
	} {
		if text := got[i].(*v1.Message).Content[0].(*v1.TextPart).Text; !strings.HasSuffix(text, want) {
			t.Errorf("item %d ends with %q, want %q", i, text[strings.Index(text, "</call_result>"):], want)
		}
	}
	for n := range history {
		cut := AsyncToolsFallback(&v1.Request{Input: history[:n]}).Input
		if diff := cmp.Diff(got[:n], cut, cmp.Transformer("empty", func(in []v1.Item) []v1.Item { return append([]v1.Item{}, in...) })); n > 0 && diff != "" {
			t.Errorf("the first %d items change with what follows (-whole +cut):\n%s", n, diff)
		}
	}
}

func TestAsyncToolsFallback_ShortensLongArguments(t *testing.T) {
	for _, tc := range []struct{ name, arguments, want string }{
		{"300 characters stay", strings.Repeat("é", 300), strings.Repeat("é", 300)},
		{"301 are cut", strings.Repeat("é", 301), strings.Repeat("é", 300) + "... (shortened)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := AsyncToolsFallback(&v1.Request{Input: []v1.Item{shellCall("c1", tc.arguments), started("c1")}})
			if text := got.Input[1].(*v1.FunctionCallOutput).Output; !strings.HasPrefix(text, "c1 (shell "+tc.want+") has started") {
				t.Errorf("text %q", text)
			}
		})
	}
}

// Images, files and a cache anchor stay on the item an output becomes.
func TestAsyncToolsFallback_KeepsMediaAndAnchor(t *testing.T) {
	image, anchor := &v1.ImagePart{ImageURL: "https://example.com/a.png"}, &v1.ItemCacheConfig{Anchor: true}
	got := AsyncToolsFallback(&v1.Request{Input: []v1.Item{
		shellCall("c1", "{}"),
		&v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusInProgress, Content: []v1.Part{image}, CacheConfig: anchor},
		&v1.FunctionCallOutput{CallID: "c1", Content: []v1.Part{&v1.TextPart{Text: "the plot"}, image}, CacheConfig: anchor},
	}}).Input
	result, message := got[1].(*v1.FunctionCallOutput), got[2].(*v1.Message)
	for name, parts := range map[string][]v1.Part{"result": result.Content, "message": message.Content} {
		if len(parts) != 2 || parts[1] != v1.Part(image) {
			t.Errorf("%s: parts %v, want the text and the image", name, parts)
		}
	}
	if text := message.Content[0].(*v1.TextPart).Text; !strings.Contains(text, "\nthe plot\n") {
		t.Errorf("message %q lacks the output's text", text)
	}
	if result.CacheConfig != anchor || message.CacheConfig != anchor {
		t.Errorf("anchors %v and %v, want both kept", result.CacheConfig, message.CacheConfig)
	}
}

func TestAsyncToolsFallback_LeavesOtherOutputsAlone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input []v1.Item
	}{
		{"no status, one call answered twice", []v1.Item{shellCall("c1", "{}"), &v1.FunctionCallOutput{CallID: "c1", Output: "a"}, &v1.FunctionCallOutput{CallID: "c1", Output: "b"}}},
		{"first output is final", []v1.Item{shellCall("c1", "{}"), &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, RunningSeconds: seconds(2), Output: "a"}}},
		{"call id used again for a new call", []v1.Item{
			shellCall("c1", "{}"), &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Output: "a"},
			shellCall("c1", "{}"), &v1.FunctionCallOutput{CallID: "c1", Status: v1.StatusCompleted, Output: "b"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.input, AsyncToolsFallback(&v1.Request{Input: tc.input}).Input); diff != "" {
				t.Errorf("items (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAsyncToolsFallback_KeepsTheCallersRequest(t *testing.T) {
	req := &v1.Request{Model: v1.ModelRefs{"m"}, Input: []v1.Item{shellCall("c1", "{}"), started("c1"), started("c1"), &v1.FunctionCallOutput{CallID: "c1", Output: "ok"}}}
	before, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	AsyncToolsFallback(req)
	after, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("the request changed\n from %s\n to   %s", before, after)
	}
}

// A request may name either form; every model gets the fallback by default, on every shape.
func TestAsyncTools_Choice(t *testing.T) {
	for _, shape := range []Shape{ChatCompletions, Responses, Messages, Gemini} {
		for asked, want := range map[v1.AsyncTools]Version{"": "fallback", v1.AsyncToolsAuto: "fallback", v1.AsyncToolsFallback: "fallback", v1.AsyncToolsNative: "native"} {
			got, err := AsyncTools.Choose(shape, Target{Providers: []string{"anthropic"}, Model: "claude-opus-5-5", Host: "anthropic"}, Version(asked))
			if err != nil || got != want {
				t.Errorf("%s, asked for %q: %q, %v; want %q", shape, asked, got, err, want)
			}
		}
	}
}
