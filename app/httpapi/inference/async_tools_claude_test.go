package inference

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/httpheader"
	"github.com/wyolet/relay/pkg/lifecycle"
	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	saysBothRun  = `{"type":"text","text":"Both are running."}`
	waits        = `{"type":"tool_use","id":"toolu_w","name":"wait","input":{"timeout_seconds":120}}`
	callsShell   = `{"type":"tool_use","id":"toolu_9","name":"shell","input":{"command":"ls"}}`
	waitDeclared = `{"type":"wait_20261101","name":"wait"}`

	nativeWithShell = `"request_config":{"translation":{"async_tools":"native"}},"tools":{"definitions":[{"type":"function","name":"shell","parameters":{"type":"object"}}]}`
)

var claudeHop = hopFixture{host: "anthropic", adapter: adapters.Anthropic, upstreamName: "claude-opus-5"}

// claudeReply writes the reply of content blocks as Claude sends it, buffered and streamed, and returns its folder.
func claudeReply(t *testing.T, stopReason string, blocks ...string) string {
	t.Helper()
	dir := t.TempDir()
	var stream strings.Builder
	event := func(name, data string) { fmt.Fprintf(&stream, "event: %s\ndata: %s\n\n", name, data) }
	event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`)
	for i, raw := range blocks {
		var block struct {
			Type, Text, ID, Name, Thinking, Signature string
			Input                                     json.RawMessage
		}
		if err := json.Unmarshal([]byte(raw), &block); err != nil {
			t.Fatal(err)
		}
		start := object{"type": "text", "text": ""}
		delta := object{"type": "text_delta", "text": block.Text}
		if block.Type == "tool_use" {
			start = object{"type": "tool_use", "id": block.ID, "name": block.Name, "input": object{}}
			delta = object{"type": "input_json_delta", "partial_json": string(block.Input)}
		}
		if block.Type == "thinking" {
			start = object{"type": "thinking", "thinking": "", "signature": ""}
			delta = object{"type": "thinking_delta", "thinking": block.Thinking}
		}
		event("content_block_start", asJSON(t, object{"type": "content_block_start", "index": i, "content_block": start}))
		event("content_block_delta", asJSON(t, object{"type": "content_block_delta", "index": i, "delta": delta}))
		if block.Type == "thinking" {
			event("content_block_delta", asJSON(t, object{"type": "content_block_delta", "index": i, "delta": object{"type": "signature_delta", "signature": block.Signature}}))
		}
		event("content_block_stop", asJSON(t, object{"type": "content_block_stop", "index": i}))
	}
	event("message_delta", asJSON(t, object{"type": "message_delta", "delta": object{"stop_reason": stopReason}, "usage": object{"output_tokens": 7}}))
	event("message_stop", `{"type":"message_stop"}`)

	buffered := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[` + strings.Join(blocks, ",") + `],"stop_reason":"` + stopReason + `","usage":{"input_tokens":5,"output_tokens":7}}`
	for name, content := range map[string]string{"response.json": buffered, "stream.sse": stream.String()} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A call of the wait tool that relay declared is nowhere in the answer, and the turn ends as it would without it. The usage record names the same reason.
func TestDispatch_ClaudesWaitIsNotInTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, history, stopReason string
		blocks                    []string
		finish                    v1.FinishReason
		// response is the status and the items, as withoutIDs writes them.
		response string
	}{
		{"wait alone", callStillRuns, "tool_use", []string{waits}, v1.FinishReasonWaiting, "completed"},
		{"wait after text", callStillRuns, "tool_use", []string{saysBothRun, waits}, v1.FinishReasonWaiting, "completed\nmessage Both are running."},
		{"wait with nothing running", callFinished, "tool_use", []string{waits}, v1.FinishReasonStop, "completed"},
		{"wait before another call", callStillRuns, "tool_use", []string{waits, callsShell}, v1.FinishReasonToolCalls, "completed\ncall shell {\"command\":\"ls\"}"},
		{"wait after another call", callStillRuns, "tool_use", []string{saysBothRun, callsShell, waits}, v1.FinishReasonToolCalls, "completed\nmessage Both are running.\ncall shell {\"command\":\"ls\"}"},
		{"wait cut off", callStillRuns, "max_tokens", []string{saysBothRun, waits}, v1.FinishReasonLength, "incomplete max_output_tokens\nmessage Both are running."},
		{"no wait, plain end", callStillRuns, "end_turn", []string{saysBothRun}, v1.FinishReasonWaiting, "completed\nmessage Both are running."},
		{"no wait, refused", callStillRuns, "refusal", []string{saysBothRun}, v1.FinishReasonRefusal, "completed\nmessage Both are running."},
		{"no wait, nothing running", callFinished, "end_turn", []string{saysBothRun}, v1.FinishReasonStop, "completed\nmessage Both are running."},
	} {
		dir := claudeReply(t, tc.stopReason, tc.blocks...)
		for mode, stream := range map[string]bool{"buffered": false, "streamed": true} {
			t.Run(tc.name+", "+mode, func(t *testing.T) {
				got, sent := answerFrom(t, claudeHop, dir, "{"+nativeWithShell+","+tc.history[1:], stream)
				if !strings.Contains(sent, waitDeclared) {
					t.Fatalf("not sent in the native form: %s", sent)
				}
				want := answer{response: tc.response, finish: tc.finish, echoed: tc.finish, recorded: string(tc.finish)}
				if diff := cmp.Diff(want, got, cmp.AllowUnexported(answer{})); diff != "" {
					t.Errorf("answer (-want +got):\n%s", diff)
				}
			})
		}
	}
}

// A tool of the harness's own that is named wait sends the request in the fallback form, and its calls reach the harness.
func TestDispatch_AHarnessesOwnWaitToolIsLeftAlone(t *testing.T) {
	const ownWait = `"request_config":{"translation":{"async_tools":"native"}},"tools":{"definitions":[{"type":"function","name":"wait","parameters":{"type":"object"}}]}`
	dir := claudeReply(t, "tool_use", waits)
	for mode, stream := range map[string]bool{"buffered": false, "streamed": true} {
		t.Run(mode, func(t *testing.T) {
			got, sent := answerFrom(t, claudeHop, dir, "{"+ownWait+","+callStillRuns[1:], stream)
			if strings.Contains(sent, "wait_20261101") || strings.Contains(sent, `"status"`) {
				t.Errorf("sent in the native form: %s", sent)
			}
			const calls = v1.FinishReasonToolCalls
			want := answer{response: "completed\ncall wait {\"timeout_seconds\":120}", finish: calls, echoed: calls, recorded: string(calls)}
			if diff := cmp.Diff(want, got, cmp.AllowUnexported(answer{})); diff != "" {
				t.Errorf("answer (-want +got):\n%s", diff)
			}
		})
	}

	url, _ := answeringUpstream(t, "application/json", readReply(t, dir))
	d, pr := buildHopsDeps(t, hopFixture{host: "anthropic", url: url, adapter: adapters.Anthropic, upstreamName: "claude-opus-5"})
	useSpecs(&d, productionSpecs())
	w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: []byte("{" + ownWait + "," + callStillRuns[1:]), ModelName: "test-model"})
	if got, want := strings.Join(w.Header().Values(httpheader.HeaderWarnings), "\n"), "async_tools=fallback; reason=tool_name_taken"; got != want {
		t.Errorf("warnings %q, want %q", got, want)
	}
}

// Only the host that was sent the wait tool has its calls of it left out, and the record of a captured answer says so.
func TestDispatch_WaitIsLeftOutForTheHopThatDeclaredIt(t *testing.T) {
	reply := readReply(t, claudeReply(t, "tool_use", waits))
	for _, tc := range []struct {
		first, second, output, recorded string
	}{
		{"gateway", "anthropic", `"output":[]`, "true"},
		{"anthropic", "gateway", `"name":"wait"`, ""},
	} {
		t.Run(tc.second+" answers", func(t *testing.T) {
			firstURL, firstSent := keepingUpstream(t, http.StatusInternalServerError, downReply)
			secondURL, secondSent := keepingUpstream(t, http.StatusOK, reply)
			d, pr := buildHopsDeps(t,
				hopFixture{host: tc.first, url: firstURL, adapter: adapters.Anthropic, upstreamName: "claude-opus-5"},
				hopFixture{host: tc.second, url: secondURL, adapter: adapters.Anthropic, upstreamName: "claude-opus-5"})
			useSpecs(&d, productionSpecs())
			events := make(usageCapture, 4)
			reg := lifecycle.New()
			reg.RegisterHook(usagelog.NewUsageHook(nil, ""))
			reg.RegisterCollector(events)
			d.Lifecycle, d.Pipeline.Lifecycle = reg, reg

			w := dispatch(d, withPayloadLogging(pr), askingFor("native"))

			first, second := firstSent(), secondSent()
			if w.Code != http.StatusOK || len(first) != 1 || len(second) != 1 {
				t.Fatalf("status %d, %d and %d calls: %s", w.Code, len(first), len(second), w.Body)
			}
			for host, body := range map[string]string{tc.first: first[0], tc.second: second[0]} {
				if got, want := strings.Contains(body, waitDeclared), host == "anthropic"; got != want {
					t.Errorf("%s: wait tool declared %t, want %t: %s", host, got, want, body)
				}
			}
			if got := w.Body.String(); !strings.Contains(got, tc.output) {
				t.Errorf("answer %s, want %s in it", got, tc.output)
			}
			if got := events.next(t).Extras["wait_tool_added"]; got != tc.recorded {
				t.Errorf("wait_tool_added = %q, want %q", got, tc.recorded)
			}
		})
	}
}

// A whole conversation of a harness that appends what it gets: every body follows Anthropic's rules, declares the same tools and starts with the messages of the one before it.
func TestDispatch_WholeConversationInClaudesOwnForm(t *testing.T) {
	const (
		callsBoth = `{"type":"tool_use","id":"toolu_1","name":"shell","input":{"command":"make test"}}`
		// Claude signs its thinking together with everything sent before it, so thinking that a body leaves out once stays out.
		thinksAndWaits = `{"type":"thinking","thinking":"Nothing to say yet.","signature":"sig_waited"}`
		thinksAndSays  = `{"type":"thinking","thinking":"Lint is done.","signature":"sig_said"}`

		planMode = `{"type":"message","role":"system","content":"Plan mode is on."}`

		callsLint = `{"type":"tool_use","id":"toolu_2","name":"shell","input":{"command":"make lint"}}`
	)
	turns := []struct {
		harness    []string
		stopReason string
		reply      []string
		finish     v1.FinishReason
		items      int
	}{
		{[]string{`{"type":"message","role":"user","content":"Test and lint."}`}, "tool_use", []string{callsBoth, callsLint}, v1.FinishReasonToolCalls, 2},
		{[]string{
			`{"type":"function_call_output","call_id":"toolu_1","status":"in_progress"}`,
			`{"type":"function_call_output","call_id":"toolu_2","status":"in_progress"}`,
		}, "tool_use", []string{saysBothRun, waits}, v1.FinishReasonWaiting, 1},
		{[]string{`{"type":"function_call_output","call_id":"toolu_1","status":"in_progress","running_seconds":600,"output":"120 of 228"}`, planMode}, "tool_use", []string{thinksAndWaits, waits}, v1.FinishReasonWaiting, 1},
		{[]string{`{"type":"function_call_output","call_id":"toolu_2","status":"failed","output":"2 findings"}`}, "end_turn", []string{thinksAndSays, `{"type":"text","text":"Lint failed."}`}, v1.FinishReasonWaiting, 2},
		{[]string{
			`{"type":"message","role":"user","content":"And the tests?"}`,
			`{"type":"function_call_output","call_id":"toolu_1","status":"completed","output":"228 passed"}`,
		}, "end_turn", []string{`{"type":"text","text":"They passed."}`}, v1.FinishReasonStop, 1},
		{[]string{`{"type":"message","role":"user","content":"Wait a little."}`, planMode}, "tool_use", []string{waits}, v1.FinishReasonStop, 0},
		{[]string{`{"type":"message","role":"user","content":"Thanks."}`}, "end_turn", []string{`{"type":"text","text":"Sure."}`}, v1.FinishReasonStop, 1},
	}
	for mode, stream := range map[string]bool{"buffered": false, "streamed": true} {
		t.Run(mode, func(t *testing.T) {
			var history []string
			var messages []any
			for i, turn := range turns {
				history = append(history, turn.harness...)
				file, contentType, outputMode := "response.json", "application/json", "sync"
				if stream {
					file, contentType, outputMode = "stream.sse", "text/event-stream", "stream"
				}
				reply, err := os.ReadFile(filepath.Join(claudeReply(t, turn.stopReason, turn.reply...), file))
				if err != nil {
					t.Fatal(err)
				}
				url, last := answeringUpstream(t, contentType, string(reply))
				hop := claudeHop
				hop.url = url
				d, pr := buildHopsDeps(t, hop)
				useSpecs(&d, productionSpecs())

				w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, ModelName: "test-model", Stream: stream,
					Body: []byte(`{` + nativeWithShell + `,"model":"test-model","output_mode":"` + outputMode + `","input":[` + strings.Join(history, ",") + `]}`)})

				if w.Code != http.StatusOK {
					t.Fatalf("turn %d: status %d: %s", i, w.Code, w.Body)
				}
				_, body := last()
				var sent struct {
					Tools    json.RawMessage
					Messages []any
				}
				if err := json.Unmarshal([]byte(body), &sent); err != nil {
					t.Fatal(err)
				}
				wantTools := `[` + waitDeclared + `,{"name":"shell","input_schema":{"type":"object"}}]`
				if stream {
					wantTools = `[` + waitDeclared + `,{"name":"shell","input_schema":{"type":"object"},"eager_input_streaming":true}]`
				}
				if got := string(sent.Tools); got != wantTools {
					t.Errorf("turn %d: tools %s, want %s", i, got, wantTools)
				}
				checkAnthropicsRules(t, i, sent.Messages)
				if n := len(messages); len(sent.Messages) < n {
					t.Fatalf("turn %d: %d messages after %d", i, len(sent.Messages), n)
				} else if diff := cmp.Diff(messages, sent.Messages[:n]); n > 0 && diff != "" {
					t.Errorf("turn %d: the messages sent before changed (-before +after):\n%s", i, diff)
				}
				if strings.Contains(body, "sig_waited") {
					t.Errorf("turn %d: the thinking of a turn that only waited is sent: %s", i, body)
				}
				if said, sent := i > 3, strings.Contains(body, "sig_said"); said != sent {
					t.Errorf("turn %d: the thinking before a text is sent %t, want %t: %s", i, sent, said, body)
				}
				// The message before a turn that only waited may still get the next result.
				if turn.reply[len(turn.reply)-1] != waits || slices.Contains(turn.reply, saysBothRun) {
					messages = sent.Messages
				}

				if got := w.Body.String(); strings.Contains(got, "wait\"") || strings.Contains(got, "toolu_w") {
					t.Errorf("turn %d: the wait is in the answer %s", i, got)
				}
				var resp *v1.Response
				if stream {
					resp = assembleStream(t, w.Body.Bytes())
				} else if resp, err = v1.ParseResponse(w.Body.Bytes()); err != nil {
					t.Fatal(err)
				}
				if resp.FinishReason != turn.finish || len(resp.Output) != turn.items {
					t.Errorf("turn %d: %s with %d items, want %s with %d: %s", i, resp.FinishReason, len(resp.Output), turn.finish, turn.items, w.Body)
				}
				if !stream && turn.items == 0 && !strings.Contains(w.Body.String(), `"output":[]`) {
					t.Errorf("turn %d: no empty output in %s", i, w.Body)
				}
				for _, it := range resp.Output {
					history = append(history, asJSON(t, it))
				}
			}
		})
	}
}

// checkAnthropicsRules checks the rules Anthropic documents for tool results: right after a reply come the results of its calls, all results before other content, each call one in a message, none after its final one, and never both status and is_error. A system message stands after a user message, and before a reply or at the end. Consecutive user messages count as one.
func checkAnthropicsRules(t *testing.T, turn int, messages []any) {
	t.Helper()
	unanswered, running, inMessage := map[string]bool{}, map[string]bool{}, map[string]bool{}
	textSeen := false
	for i, m := range messages {
		msg := m.(object)
		content, _ := msg["content"].([]any)
		if text, ok := msg["content"].(string); ok {
			content = []any{object{"type": "text", "text": text}}
		}
		if msg["role"] == "system" {
			if i == 0 || messages[i-1].(object)["role"] != "user" || i+1 < len(messages) && messages[i+1].(object)["role"] != "assistant" {
				t.Errorf("turn %d, message %d: a system message that is not between a user message and a reply or the end", turn, i)
			}
			continue
		}
		if msg["role"] == "assistant" {
			if len(unanswered) > 0 {
				t.Errorf("turn %d, message %d: a reply while %v have no result", turn, i, unanswered)
			}
			inMessage, textSeen = map[string]bool{}, false
			for _, b := range content {
				if block := b.(object); block["type"] == "tool_use" {
					unanswered[block["id"].(string)] = true
				}
			}
			continue
		}
		for _, b := range content {
			block := b.(object)
			if block["type"] != "tool_result" {
				textSeen = true
				if len(unanswered) > 0 {
					t.Errorf("turn %d, message %d: text before the results of %v", turn, i, unanswered)
				}
				continue
			}
			id := block["tool_use_id"].(string)
			_, hasError := block["is_error"]
			switch {
			case textSeen:
				t.Errorf("turn %d, message %d: a result of %s after text", turn, i, id)
			case inMessage[id]:
				t.Errorf("turn %d, message %d: two results of %s with no reply between them", turn, i, id)
			case !unanswered[id] && !running[id]:
				t.Errorf("turn %d, message %d: a result of %s, which has ended", turn, i, id)
			case hasError && block["status"] != nil:
				t.Errorf("turn %d, message %d: status beside is_error for %s", turn, i, id)
			}
			delete(unanswered, id)
			inMessage[id], running[id] = true, block["status"] == "running"
		}
	}
	if len(unanswered) > 0 {
		t.Errorf("turn %d: %v have no result", turn, unanswered)
	}
}

// A tool whose call has a running or late result cannot leave a request in Claude's own form: the request is refused before the upstream sees it, and goes through in the fallback form.
func TestDispatch_ToolOfARunningCallStaysDefined(t *testing.T) {
	const (
		shell = `{"type":"function","name":"shell","parameters":{"type":"object"}}`
		read  = `{"type":"function","name":"read","parameters":{"type":"object"}}`

		endedLater = `{"model":"test-model","input":[
			{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
			{"type":"function_call_output","call_id":"c1","status":"in_progress"},
			{"type":"message","role":"assistant","content":"It runs."},
			{"type":"function_call_output","call_id":"c1","status":"completed","output":"ok"}]}`
	)
	for name, tools := range map[string]string{
		"no longer defined": `{"definitions":[` + read + `]}`,
		"not allowed":       `{"definitions":[` + shell + `,` + read + `],"choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"read"}]}}`,
	} {
		for state, history := range map[string]string{"running": callStillRuns, "ended": endedLater} {
			for form, want := range map[string]int{"native": http.StatusBadRequest, "fallback": http.StatusOK} {
				t.Run(name+", "+state+", "+form, func(t *testing.T) {
					url, sent := keepingUpstream(t, http.StatusOK, readReply(t, sdkRepliesDir+"/anthropic/text"))
					hop := claudeHop
					hop.url = url
					d, pr := buildHopsDeps(t, hop)
					useSpecs(&d, productionSpecs())
					body := `{"request_config":{"translation":{"async_tools":"` + form + `"}},"tools":` + tools + `,` + history[1:]

					w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: []byte(body), ModelName: "test-model"})

					if w.Code != want {
						t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
					}
					if calls := len(sent()); calls != map[int]int{http.StatusBadRequest: 0, http.StatusOK: 1}[want] {
						t.Errorf("%d upstream calls with status %d", calls, w.Code)
					}
					if want == http.StatusBadRequest && (!strings.Contains(w.Body.String(), `\"shell\"`) || !strings.Contains(w.Body.String(), "invalid_request_error")) {
						t.Errorf("answer %s, want an invalid_request_error that names the tool", w.Body)
					}
				})
			}
		}
	}
}

// Progress twice around a turn that only waited, then a user's message, then the final result: one result per call and message, no output lost, and relay's line stays behind the message.
func TestDispatch_JoinedResultsAndAnAnswerForTheUserInClaudesOwnForm(t *testing.T) {
	const (
		progress = `{"type":"function_call_output","call_id":"toolu_1","status":"in_progress","output":"%s"}`
		says     = `{"type":"message","role":"assistant","content":"%s"}`
		line     = `Note from the program that runs your tools, not from the user: answer the user's message above in text first, even if you can only say that the work is still running. Do not call wait in that response.`
	)
	history := []string{
		`{"type":"message","role":"user","content":"Run the tests."}`,
		`{"type":"function_call","id":"toolu_1","call_id":"toolu_1","name":"shell","arguments":"{}"}`,
		`{"type":"function_call_output","call_id":"toolu_1","status":"in_progress"}`,
		fmt.Sprintf(says, "They run."),
	}
	want := []string{
		`{"role":"user","content":"Run the tests."}`,
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"shell","input":{}}]}`,
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","status":"running","content":"toolu_1 is still running."}]}`,
		`{"role":"assistant","content":"They run."}`,
	}
	result := func(status, content string) string {
		return `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","status":"` + status + `","content":"` + content + `"}]}`
	}
	const soFar = `toolu_1 is still running.\nOutput so far:\n`
	asked := `{"role":"user","content":"How far?\n\n` + line + `"}`
	for _, step := range []struct {
		name string
		add  []string
		// from is how many messages stay from the step before, and then what follows them.
		from int
		then []string
	}{
		{"progress", []string{fmt.Sprintf(progress, "one")}, 4, []string{result("running", soFar+"one")}},
		{"progress after a wait", []string{fmt.Sprintf(progress, "two")}, 4, []string{result("running", soFar+`one\ntwo`)}},
		{"a message after a wait", []string{`{"type":"message","role":"user","content":"How far?"}`}, 5, []string{asked}},
		{"the final result after an answer", []string{fmt.Sprintf(says, "Halfway."), `{"type":"function_call_output","call_id":"toolu_1","status":"completed","output":"three"}`}, 6,
			[]string{`{"role":"assistant","content":"Halfway."}`, result("completed", "three")}},
	} {
		history = append(history, step.add...)
		want = append(want[:step.from:step.from], step.then...)
		url, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+"/anthropic/text"))
		hop := claudeHop
		hop.url = url
		d, pr := buildHopsDeps(t, hop)
		useSpecs(&d, productionSpecs())

		w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, ModelName: "test-model", Body: []byte(`{` + nativeWithShell + `,"model":"test-model","input":[` + strings.Join(history, ",") + `]}`)})

		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", step.name, w.Code, w.Body)
		}
		_, body := last()
		var sent, expected struct{ Messages []any }
		if err := json.Unmarshal([]byte(body), &sent); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(`{"messages":[`+strings.Join(want, ",")+`]}`), &expected); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(expected.Messages, sent.Messages); diff != "" {
			t.Errorf("%s: messages (-want +got):\n%s", step.name, diff)
		}
	}
}
