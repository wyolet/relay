package anthropic

import (
	"fmt"
	"slices"
	"strings"

	"github.com/wyolet/relay/sdk/internal/calltext"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// Anthropic's own form for calls that run in the background: every output is a tool result with a status, and the model waits with a tool of Anthropic's. https://platform.claude.com/docs/en/agents-and-tools/tool-use/async-tools

// stoppedCallText ends the result of a call that was stopped, in the words of Anthropic's documentation. Changing it, like changing the other texts of asyncToolResult, changes messages already sent and so breaks the upstream's prompt cache.
const stoppedCallText = "This tool call was stopped before it finished. Its outcome is unknown."

// waitTool goes first in tools, so it keeps its place when the caller adds tools. It names no longest wait: how long to wait is up to the caller.
var waitTool = anthropicCanonTool{Type: "wait_20261101", Name: polyfill.WaitTool}

// addsWaitTool reports whether req is sent with waitTool.
func addsWaitTool(req *v1.Request, rules v1.WireRules) bool {
	return rules.AsyncToolsNative && polyfill.DeclaresWaitTool(polyfill.Messages, req)
}

// answerFirstText follows every message of the user that arrived while a call ran. Claude could otherwise wait without answering: text it writes before a wait may not reach the user.
const answerFirstText = "Note from the program that runs your tools, not from the user: answer the user's message above in text first, even if you can only say that the work is still running. Do not call wait in that response."

// asyncToolResults returns req in the form Anthropic accepts: the user's messages as askForAnswers writes them, without the replies polyfill.WithoutUnseenReplies leaves out, and with its outputs in the order of polyfill.OutputsFirst, joined by joinOutputs and each in the form of asyncToolResult. req is never modified.
func asyncToolResults(req *v1.Request) *v1.Request {
	ordered := polyfill.OutputsFirst(polyfill.WithoutUnseenReplies(askForAnswers(req)))
	ordered.Input = joinOutputs(ordered.Input)
	reported := map[string]bool{}
	for i, it := range ordered.Input {
		switch v := it.(type) {
		case *v1.FunctionCall:
			delete(reported, v.CallID)
		case *v1.FunctionCallOutput:
			ordered.Input[i] = asyncToolResult(v, reported[v.CallID])
			reported[v.CallID] = true
		}
	}
	return ordered
}

// askForAnswers returns req with answerFirstText after each message of the user in a harness turn that ended while a call ran. A reply that is not sent ends a turn too, so the text stays once such a reply is in the history.
func askForAnswers(req *v1.Request) *v1.Request {
	changed := *req
	changed.Input = slices.Clone(req.Input)
	running := map[string]bool{}
	var asked []int
	endTurn := func() {
		if len(running) > 0 {
			for _, i := range asked {
				changed.Input[i] = withAnswerFirst(changed.Input[i].(*v1.Message))
			}
		}
		asked = asked[:0]
	}
	for i, it := range req.Input {
		switch v := it.(type) {
		case *v1.FunctionCallOutput:
			if v.Status == v1.StatusInProgress {
				running[v.CallID] = true
			} else {
				delete(running, v.CallID)
			}
			continue
		case *v1.Message:
			if v.Role == v1.RoleUser {
				asked = append(asked, i)
			}
			if v.Role != v1.RoleAssistant {
				continue
			}
		}
		endTurn()
		if call, ok := it.(*v1.FunctionCall); ok {
			delete(running, call.CallID)
		}
	}
	endTurn()
	return &changed
}

func withAnswerFirst(m *v1.Message) *v1.Message {
	text := answerFirstText
	if n := len(m.Content); n > 0 {
		switch m.Content[n-1].(type) {
		case *v1.TextPart, *v1.OutputTextPart:
			text = "\n\n" + text
		}
	}
	asked := *m
	asked.Content = append(slices.Clone(m.Content), &v1.TextPart{Text: text})
	return &asked
}

// joinOutputs joins the outputs of one call that stand in one run of outputs, at the place of the first: Anthropic takes one result of a call between two replies. It reuses the array of items, which must hold the outputs of each harness turn together (polyfill.OutputsFirst).
func joinOutputs(items []v1.Item) []v1.Item {
	joined := items[:0]
	// at is where the outputs of a call in the current run go in joined, and same all of them where there are several.
	at := map[string]int{}
	same := map[int][]*v1.FunctionCallOutput{}
	for _, it := range items {
		out, ok := it.(*v1.FunctionCallOutput)
		if !ok {
			clear(at)
			joined = append(joined, it)
			continue
		}
		i, again := at[out.CallID]
		if !again {
			at[out.CallID] = len(joined)
			joined = append(joined, out)
			continue
		}
		if same[i] == nil {
			same[i] = []*v1.FunctionCallOutput{joined[i].(*v1.FunctionCallOutput)}
		}
		same[i] = append(same[i], out)
	}
	for i, outs := range same {
		joined[i] = joinedOutput(outs)
	}
	return joined
}

// joinedOutput returns the newest of outs with the texts, images and files of all of them, and with the cache anchor any of them has.
//
// canonical: Status, RunningSeconds and SilentSeconds of the earlier outputs dropped — the newest one's say how the call stands.
func joinedOutput(outs []*v1.FunctionCallOutput) *v1.FunctionCallOutput {
	joined := *outs[len(outs)-1]
	var printed strings.Builder
	var media []v1.Part
	endsLine := true
	for _, out := range outs {
		text, more := calltext.Split(out)
		media = append(media, more...)
		if text != "" {
			if !endsLine {
				printed.WriteByte('\n')
			}
			printed.WriteString(text)
			endsLine = strings.HasSuffix(text, "\n")
		}
		if out.CacheConfig != nil && out.CacheConfig.Anchor {
			joined.CacheConfig = out.CacheConfig
		}
	}
	calltext.Set(&joined, printed.String(), media)
	return &joined
}

// checkAsyncToolsDefined returns an error that names the tool when a call in items, the result of asyncToolResults, has a running or a late result and its tool is not one of the caller's in tools, those the request is sent with. Anthropic refuses such a request, also after the call has ended.
func checkAsyncToolsDefined(items []v1.Item, tools []anthropicCanonTool) error {
	defined := map[string]bool{}
	for _, tool := range tools {
		if tool.Type == "" {
			defined[tool.Name] = true
		}
	}
	type call struct {
		tool     string
		reported bool
	}
	calls := map[string]*call{}
	for _, it := range items {
		switch v := it.(type) {
		case *v1.FunctionCall:
			calls[v.CallID] = &call{tool: v.Name}
		case *v1.FunctionCallOutput:
			c := calls[v.CallID]
			if c == nil {
				continue
			}
			if (c.reported || v.Status == v1.StatusInProgress) && !defined[c.tool] {
				return fmt.Errorf("%w: the tool %q has to stay defined and allowed, because its call %q has a running or a late output; async_tools \"fallback\" does not need it", v1.ErrUnsupportedRequest, c.tool, v.CallID)
			}
			c.reported = true
		}
	}
	return nil
}

// asyncToolResult returns out with the text and the Status (asyncResultStatus) of its tool result. The result of a running or a stopped call names the call and says so. A late one that ends its call is never empty: the model could wait for more.
//
// canonical: RunningSeconds and SilentSeconds of a final output dropped — the call has ended, so they ask nothing of the model.
func asyncToolResult(out *v1.FunctionCallOutput, late bool) *v1.FunctionCallOutput {
	text, media := calltext.Split(out)
	result := *out
	switch out.Status {
	case v1.StatusFailed:
	case v1.StatusInProgress:
		state := calltext.StillRunning(out) + "."
		if text != "" {
			state += "\nOutput so far:\n" + text
		}
		calltext.Set(&result, state, media)
	case v1.StatusIncomplete:
		state := out.CallID + ": " + stoppedCallText
		if text != "" {
			state = out.CallID + ":\n" + text + "\n" + stoppedCallText
		}
		calltext.Set(&result, state, media)
		result.Status = v1.StatusFailed
		if len(media) > 0 {
			// The API refuses a failed result that holds anything but text, so only the text says it here.
			result.Status = ""
		}
	default:
		if late && text == "" && len(media) == 0 {
			calltext.Set(&result, out.CallID+" has finished.", nil)
		}
	}
	return &result
}

// asyncResultStatus returns the status of a tool_result block, "" for none, which means completed.
func asyncResultStatus(s v1.Status) string {
	switch s {
	case v1.StatusInProgress:
		return "running"
	case v1.StatusCompleted, v1.StatusFailed:
		return string(s)
	}
	return ""
}

// ReaderFor implements v1.WireRulesReader: where the request declares waitTool, the model's calls of it are left out of the response. A caller's own tool of that name is never sent beside it (polyfill.NoNativeToolName).
func (t AnthropicTranslator) ReaderFor(req *v1.Request, rules v1.WireRules) v1.Translator {
	if !addsWaitTool(req, rules) {
		return t
	}
	return waitToolReader{t}
}

type waitToolReader struct{ AnthropicTranslator }

func (waitToolReader) ParseResponse(body []byte) (*v1.Response, error) {
	return parseResponse(body, true)
}

func (waitToolReader) NewToCanonicalStream() func(chunk []byte) ([]byte, error) {
	return (&anthropicToCanonicalStream{dropWait: true}).translate
}

func (waitToolReader) NewSummaryStream() (func([]byte) ([]byte, error), func([]byte) bool) {
	return (&anthropicToCanonicalStream{dropWait: true}).translate, anthropicAffectsSummary
}

// DecodeSummary parses the whole response, because the finish reason depends on which tools were called.
func (r waitToolReader) DecodeSummary(body []byte) (v1.Summary, error) {
	resp, err := r.ParseResponse(body)
	if err != nil {
		return r.AnthropicTranslator.DecodeSummary(body)
	}
	return v1.Summary{Tokens: resp.Usage, FinishReason: resp.FinishReason, ServiceTier: resp.ServiceTier, ResponseID: resp.ID}, nil
}

// callsSeen are the tool calls of one response.
type callsSeen struct{ wait, other bool }

// add notes a call of the tool name and reports whether to leave it out: it is one of waitTool and dropWait is set.
func (c *callsSeen) add(name string, dropWait bool) bool {
	if dropWait && name == polyfill.WaitTool {
		c.wait = true
		return true
	}
	c.other = true
	return false
}

// finishReason returns reason, the response's own, as it is without the calls left out: a turn that only waited ended normally.
func (c *callsSeen) finishReason(reason v1.FinishReason) v1.FinishReason {
	if reason == v1.FinishReasonToolCalls && c.wait && !c.other {
		return v1.FinishReasonStop
	}
	return reason
}
