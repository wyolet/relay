package anthropic

import (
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

// asyncToolResults returns req without the replies polyfill.WithoutUnseenReplies leaves out and with its outputs in the order of polyfill.OutputsFirst, each in the form of asyncToolResult. req is never modified.
func asyncToolResults(req *v1.Request) *v1.Request {
	ordered := polyfill.OutputsFirst(polyfill.WithoutUnseenReplies(req))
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
