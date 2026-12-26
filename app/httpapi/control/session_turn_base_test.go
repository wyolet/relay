package control

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/payload"
)

// said is one request of a history: messages and a reply spelled "u:text" (user), "a:text" (assistant), "s:text" (system), "c:name arguments" (tool call) or "r:text" (tool result).
type said struct {
	id       string
	messages []string
	reply    string
	last     string // last_message_id; the response of request x is "resp-x"
	session  string // "s" unless set
	edit     func(*usagelog.Event)
	noReply  bool // the answer was not captured
	noBody   bool // nothing was captured

	want []string
	base string
}

type wireShape struct {
	name    string
	message func(spelled string) string
	request func(messages []string) string
	answer  func(id, reply string) string
}

func quoted(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

var historyShapes = []wireShape{
	{
		name: "canonical",
		message: func(m string) string {
			kind, text, _ := strings.Cut(m, ":")
			switch kind {
			case "a":
				return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":` + quoted(text) + `}]}`
			case "c":
				name, args, _ := strings.Cut(text, " ")
				return `{"type":"function_call","call_id":"c1","name":` + quoted(name) + `,"arguments":` + quoted(args) + `}`
			case "r":
				return `{"type":"function_call_output","call_id":"c1","output":` + quoted(text) + `}`
			}
			role := map[string]string{"u": "user", "s": "system"}[kind]
			return `{"type":"message","role":"` + role + `","content":` + quoted(text) + `}`
		},
		request: func(messages []string) string { return `{"model":"m","input":[` + strings.Join(messages, ",") + `]}` },
		answer: func(id, reply string) string {
			kind, text, _ := strings.Cut(reply, ":")
			item := `{"type":"message","id":"m1","status":"completed","role":"assistant","content":[{"type":"output_text","text":` + quoted(text) + `}]}`
			if kind == "c" {
				name, args, _ := strings.Cut(text, " ")
				item = `{"type":"function_call","id":"f1","call_id":"c1","status":"completed","name":` + quoted(name) + `,"arguments":` + quoted(args) + `}`
			}
			return `{"id":"` + id + `","model":"m","status":"completed","output":[` + item + `]}`
		},
	},
	{
		name: "openai",
		message: func(m string) string {
			kind, text, _ := strings.Cut(m, ":")
			switch kind {
			case "c":
				return chatCall(text)
			case "r":
				return `{"role":"tool","tool_call_id":"c1","content":` + quoted(text) + `}`
			}
			role := map[string]string{"u": "user", "s": "system", "a": "assistant"}[kind]
			return `{"role":"` + role + `","content":` + quoted(text) + `}`
		},
		request: func(messages []string) string {
			return `{"model":"m","messages":[` + strings.Join(messages, ",") + `]}`
		},
		answer: func(id, reply string) string {
			kind, text, _ := strings.Cut(reply, ":")
			message, finish := `{"role":"assistant","content":`+quoted(text)+`}`, "stop"
			if kind == "c" {
				message, finish = chatCall(text), "tool_calls"
			}
			return `{"id":"` + id + `","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"` + finish + `","message":` + message + `}]}`
		},
	},
}

func chatCall(text string) string {
	name, args, _ := strings.Cut(text, " ")
	return `{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":` + quoted(name) + `,"arguments":` + quoted(args) + `}}]}`
}

func (s wireShape) spell(messages []string) []string {
	spelled := []string{}
	for _, m := range messages {
		spelled = append(spelled, s.message(m))
	}
	return spelled
}

// load turns a history into its usage records, a millisecond apart, and the stored bodies.
func (s wireShape) load(history []said) (*fakeUsageReader, *batchPayloads) {
	reader, store := &fakeUsageReader{}, storedBatch()
	for i, h := range history {
		ev := turnEvent(h.id, time.Duration(i)*time.Millisecond, h.edit)
		ev.RequestShape, ev.ResponseID, ev.LastMessageID = s.name, "resp-"+h.id, h.last
		if h.session != "" {
			ev.SessionID = h.session
		}
		reader.events = append(reader.events, ev)
		if h.noBody {
			continue
		}
		rec := payload.Record{RequestID: h.id, ProjectID: ev.ProjectID, PrincipalID: ev.PrincipalID, RequestBody: []byte(s.request(s.spell(h.messages)))}
		if h.reply != "" && !h.noReply {
			rec.ResponseBody = []byte(s.answer(ev.ResponseID, h.reply))
		}
		store.stored[h.id] = payload.BatchResult{Record: rec}
	}
	return reader, store
}

func unrelated(n int) []said {
	var side []said
	for i := range n {
		text := fmt.Sprintf("u:side %d", i)
		side = append(side, said{id: fmt.Sprintf("side-%02d", i), messages: []string{text}, reply: "a:done", want: []string{text}})
	}
	return side
}

// Each history is read in both shapes; want and base are what every turn of session "s" returns.
func TestSessionTurns_OnlyNewMessages(t *testing.T) {
	main := func(second said, between ...said) []said {
		first := said{id: "t1", messages: []string{"u:one"}, reply: "a:first", want: []string{"u:one"}}
		return slices.Concat([]said{first}, between, []said{second})
	}
	for _, tc := range []struct {
		name    string
		history []said
	}{
		{"five turns with a repeated yes", []said{
			{id: "t1", messages: []string{"u:plan"}, reply: "a:go on?", want: []string{"u:plan"}},
			{id: "t2", messages: []string{"u:plan", "a:go on?", "u:yes"}, reply: "a:go on?", want: []string{"u:yes"}, base: "t1"},
			{id: "t3", messages: []string{"u:plan", "a:go on?", "u:yes", "a:go on?", "u:yes"}, reply: "a:done", want: []string{"u:yes"}, base: "t2"},
			{id: "t4", messages: []string{"u:plan", "a:go on?", "u:yes", "a:go on?", "u:yes", "a:done", "u:thanks"}, reply: "a:bye", want: []string{"u:thanks"}, base: "t3"},
			{id: "t5", messages: []string{"u:plan", "a:go on?", "u:yes", "a:go on?", "u:yes", "a:done", "u:thanks", "a:bye", "u:wait"}, reply: "a:yes?", want: []string{"u:wait"}, base: "t4"},
		}},
		{"title and summary requests in between", []said{
			{id: "t1", messages: []string{"s:be brief", "u:plan"}, reply: "a:ok", want: []string{"u:plan"}},
			{id: "title", messages: []string{"s:write a title", "u:plan"}, reply: "a:Plan", want: []string{}, base: "t1"},
			{id: "t2", messages: []string{"s:be brief", "u:plan", "a:ok", "u:yes"}, reply: "a:sure", want: []string{"u:yes"}, base: "t1"},
			{id: "summary", messages: []string{"u:sum this up: plan ok yes sure"}, reply: "a:short", want: []string{"u:sum this up: plan ok yes sure"}},
			{id: "t3", messages: []string{"s:be brief", "u:plan", "a:ok", "u:yes", "a:sure", "u:yes"}, reply: "a:fine", want: []string{"u:yes"}, base: "t2"},
		}},
		{"two parallel requests", main(said{id: "t2", messages: []string{"u:one", "a:first", "u:left", "a:l", "u:right", "a:r", "u:both"}, want: []string{"u:right", "a:r", "u:both"}, base: "left"},
			said{id: "left", messages: []string{"u:one", "a:first", "u:left"}, reply: "a:l", want: []string{"u:left"}, base: "t1"},
			said{id: "right", messages: []string{"u:one", "a:first", "u:right"}, reply: "a:r", want: []string{"u:right"}, base: "left"})},
		{"the same request twice, the older reply kept", []said{
			{id: "t1", messages: []string{"u:one"}, reply: "a:first", want: []string{"u:one"}},
			{id: "again", messages: []string{"u:one"}, reply: "a:other", want: []string{}, base: "t1"},
			{id: "t2", messages: []string{"u:one", "a:first", "u:two"}, want: []string{"u:two"}, base: "t1"},
		}},
		{"a whole list goes before a newer turn that went another way", []said{
			{id: "t1", messages: []string{"u:one", "u:two"}, reply: "a:first", want: []string{"u:one", "u:two"}},
			{id: "aside", messages: []string{"u:one", "u:two", "u:aside"}, reply: "a:x", want: []string{"u:aside"}, base: "t1"},
			{id: "t2", messages: []string{"u:one", "u:two", "a:first", "u:three"}, want: []string{"u:three"}, base: "t1"},
		}},
		{"after a summary", main(said{id: "t2", messages: []string{"u:summary of it all", "u:next"}, want: []string{"u:summary of it all", "u:next"}})},
		{"after a summary, naming the reply before it", main(said{id: "t2", last: "resp-t1", messages: []string{"u:summary of it all", "u:next"}, want: []string{"u:summary of it all", "u:next"}})},
		{"after a rollback", []said{
			{id: "t1", messages: []string{"u:one"}, reply: "a:first", want: []string{"u:one"}},
			{id: "t2", messages: []string{"u:one", "a:first", "u:two"}, reply: "a:second", want: []string{"u:two"}, base: "t1"},
			{id: "t3", messages: []string{"u:one", "a:first", "u:two", "a:second", "u:three"}, reply: "a:third", want: []string{"u:three"}, base: "t2"},
			{id: "back", messages: []string{"u:one", "a:first", "u:other"}, want: []string{"u:other"}, base: "t3"},
		}},
		{"a fork", []said{
			{id: "p1", session: "parent", messages: []string{"u:one"}, reply: "a:first"},
			{id: "p2", session: "parent", messages: []string{"u:one", "a:first", "u:two"}, reply: "a:second"},
			{id: "fork", last: "resp-p1", messages: []string{"u:one", "a:first", "u:another way"}, want: []string{"u:another way"}, base: "p1"},
			{id: "unnamed", session: "s", messages: []string{"u:one", "a:first", "u:two", "a:second"}, want: []string{"u:two", "a:second"}, base: "fork"},
		}},
		{"a response of another account", []said{
			{id: "theirs", session: "x", edit: func(ev *usagelog.Event) { ev.LaneAccountID = "other" }, messages: []string{"u:one"}, reply: "a:first"},
			{id: "t1", last: "resp-theirs", messages: []string{"u:one", "a:first", "u:two"}, want: []string{"u:one", "a:first", "u:two"}},
		}},
		{"19 unrelated requests between", main(said{id: "t2", messages: []string{"u:one", "a:first", "u:two"}, want: []string{"u:two"}, base: "t1"}, unrelated(19)...)},
		{"20 unrelated requests between", main(said{id: "t2", messages: []string{"u:one", "a:first", "u:two"}, want: []string{"u:one", "a:first", "u:two"}}, unrelated(20)...)},
		{"20 unrelated requests between, with last_message_id", main(said{id: "t2", last: "resp-t1", messages: []string{"u:one", "a:first", "u:two"}, want: []string{"u:two"}, base: "t1"}, unrelated(20)...)},
		{"a last_message_id whose request was not captured", main(said{id: "t2", last: "resp-gap", messages: []string{"u:one", "a:first", "u:gap", "a:g", "u:two"}, want: []string{"u:gap", "a:g", "u:two"}, base: "t1"},
			said{id: "gap", messages: []string{"u:one", "a:first", "u:gap"}, reply: "a:g", noBody: true})},
		{"a system prompt that changes", []said{
			{id: "t1", messages: []string{"s:it is 9:00", "u:one"}, reply: "a:first", want: []string{"u:one"}},
			{id: "t2", messages: []string{"s:it is 9:01", "s:and sunny", "u:one", "a:first", "u:two"}, reply: "a:second", want: []string{"u:two"}, base: "t1"},
			{id: "t3", messages: []string{"s:it is 9:02", "u:one", "a:first", "u:two", "a:second", "s:the user left", "u:three"}, want: []string{"s:the user left", "u:three"}, base: "t2"},
		}},
		{"a tool call", []said{
			{id: "t1", messages: []string{"u:one"}, reply: `c:look {"at":1,"to":"x"}`, want: []string{"u:one"}},
			{id: "t2", messages: []string{"u:one", `c:look { "to": "x", "at": 1 }`, "r:seen"}, reply: "a:done", want: []string{"r:seen"}, base: "t1"},
			{id: "t3", messages: []string{"u:one", `c:look { "to": "x", "at": 1 }`, "r:seen", "a:done", "u:more"}, want: []string{"u:more"}, base: "t2"},
		}},
		{"a reply that was not captured", []said{
			{id: "t1", messages: []string{"u:one"}, reply: "a:first", noReply: true, want: []string{"u:one"}},
			{id: "t2", messages: []string{"u:one", "a:first", "u:two"}, want: []string{"a:first", "u:two"}, base: "t1"},
		}},
		{"a reply the client changed", main(said{id: "t2", messages: []string{"u:one", "a:First", "u:two"}, want: []string{"a:First", "u:two"}, base: "t1"})},
		{"a user who repeats the reply", main(said{id: "t2", messages: []string{"u:one", "u:first"}, want: []string{"u:first"}, base: "t1"})},
	} {
		for _, shape := range historyShapes {
			t.Run(tc.name+"/"+shape.name, func(t *testing.T) {
				reader, store := shape.load(tc.history)
				h := turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors)
				var want []said
				for _, s := range tc.history {
					if s.session == "" || s.session == "s" {
						want = append(want, s)
					}
				}
				// Every page size gives the same turns.
				for _, limit := range []int{1, 3, 20, 100} {
					var turns []sessionTurn
					for cursor := ""; ; {
						page := readSessionTurns(t, h, "root", fmt.Sprintf("limit=%d%s", limit, cursor))
						if turns = append(turns, page.turns...); page.NextCursor == "" {
							break
						}
						cursor = "&cursor=" + page.NextCursor
					}
					if len(turns) != len(want) {
						t.Fatalf("limit %d: %d turns, want %d", limit, len(turns), len(want))
					}
					for i, w := range want {
						got := turns[i]
						if got.RequestID != w.id || got.BaseRequestID != w.base {
							t.Errorf("limit %d: turn %s has base %q, want %s with %q", limit, got.RequestID, got.BaseRequestID, w.id, w.base)
						}
						if w.noBody {
							continue
						}
						messages := []string{}
						for _, m := range got.Messages {
							messages = append(messages, string(m))
						}
						if diff := cmp.Diff(shape.spell(w.want), messages); diff != "" {
							t.Errorf("limit %d: messages of %s (-want +got):\n%s", limit, w.id, diff)
						}
					}
				}
			})
		}
	}
}

// One message of the client can hold what the answer had in several items, in the shape of another upstream.
func TestSessionTurns_ReplySentBackInAnotherShape(t *testing.T) {
	answer := `{"id":"a1","type":"message","role":"assistant","model":"m","content":[{"type":"thinking","thinking":"hm","signature":"s"},{"type":"text","text":"let me "},{"type":"text","text":"look"},{"type":"tool_use","id":"toolu_1","name":"look","input":{"at":1}},{"type":"tool_use","id":"toolu_2","name":"look","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	call := func(id, args string) string {
		return `{"id":"` + id + `","type":"function","function":{"name":"look","arguments":` + quoted(args) + `}}`
	}
	for name, tc := range map[string]struct {
		sent string
		want int
	}{
		"as received":           {`{"role":"assistant","content":"let me look","tool_calls":[` + call("toolu_1", `{"at": 1}`) + `,` + call("toolu_2", "{}") + `]}`, 1},
		"with ids of its own":   {`{"role":"assistant","content":"let me look","tool_calls":[` + call("x", `{"at":1}`) + `,` + call("y", "") + `]}`, 1},
		"without the last call": {`{"role":"assistant","content":"let me look","tool_calls":[` + call("toolu_1", `{"at":1}`) + `]}`, 1},
		"with another argument": {`{"role":"assistant","content":"let me look","tool_calls":[` + call("toolu_1", `{"at":2}`) + `]}`, 2},
		"cut short":             {`{"role":"assistant","content":"let me lo"}`, 2},
		"empty":                 {`{"role":"assistant","content":null}`, 2},
	} {
		t.Run(name, func(t *testing.T) {
			chat := func(ev *usagelog.Event) {
				ev.RequestShape, ev.Extras = "openai", map[string]string{"response_shape": "anthropic"}
			}
			reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("t1", 0, chat), turnEvent("t2", time.Millisecond, chat)}}
			store := storedBatch(
				payload.Record{RequestID: "t1", RequestBody: []byte(`{"messages":[{"role":"user","content":"hi"}]}`), ResponseBody: []byte(answer)},
				payload.Record{RequestID: "t2", RequestBody: []byte(`{"messages":[{"content":"hi", "role":"user"},` + tc.sent + `,{"role":"user","content":"and?"}]}`)},
			)
			got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
			if turn := got.turns[1]; len(turn.Messages) != tc.want || turn.BaseRequestID != "t1" {
				t.Errorf("base %q, messages %s, want %d new against t1", turn.BaseRequestID, turn.Messages, tc.want)
			}
		})
	}
}

// A hosted tool call is in no reply, so the turn after it returns the call, and not the rest of the answer around it.
func TestSessionTurns_HostedCallSentBack(t *testing.T) {
	const (
		reasoning = `{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"hm"}]}`
		answer    = `{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"it is out","annotations":[]}]}`
		asked     = `{"role":"user","content":"is it out?"}`
		thanks    = `{"role":"user","content":"thanks"}`
	)
	responses := func(ev *usagelog.Event) { ev.RequestShape = "openai_responses" }
	for _, call := range []string{
		`{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search","query":"out"}}`,
		`{"type":"file_search_call","id":"fs","status":"completed","queries":["out"]}`,
		`{"type":"code_interpreter_call","id":"ci","status":"completed","code":"1","container_id":"c","outputs":[]}`,
		`{"type":"mcp_call","id":"mcp","name":"look","arguments":"{}","server_label":"s","output":"yes"}`,
	} {
		reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("t1", 0, responses), turnEvent("t2", time.Millisecond, responses)}}
		output := reasoning + "," + call + "," + answer
		store := storedBatch(
			payload.Record{RequestID: "t1", RequestBody: []byte(`{"input":[` + asked + `]}`), ResponseBody: []byte(`{"id":"r1","object":"response","status":"completed","model":"m","output":[` + output + `]}`)},
			payload.Record{RequestID: "t2", RequestBody: []byte(`{"input":[` + asked + "," + output + "," + thanks + `]}`)},
		)
		got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
		messages := []string{}
		for _, m := range got.turns[1].Messages {
			messages = append(messages, string(m))
		}
		if diff := cmp.Diff([]string{call, thanks}, messages); diff != "" {
			t.Errorf("messages (-want +got):\n%s", diff)
		}
	}
}

// The caller never gets the calls of a wait tool that relay declared, so its session does not show them, also when the stored request was cut. A tool the caller named wait itself stays.
func TestSessionTurns_AddedWaitToolIsNotInTheReply(t *testing.T) {
	for _, tc := range []struct {
		added     string
		truncated bool
		want      string
	}{{"true", false, "shell"}, {"true", true, "shell"}, {"", false, "shell wait"}} {
		reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("t1", 0, func(ev *usagelog.Event) {
			ev.RequestShape, ev.Extras = "canonical", map[string]string{"response_shape": "anthropic"}
			if tc.added != "" {
				ev.Extras["wait_tool_added"] = tc.added
			}
		})}}
		record := payload.Record{
			RequestID:    "t1",
			RequestBody:  []byte(`{"model":"m","input":"go"}`),
			ResponseBody: []byte(`{"id":"m1","type":"message","role":"assistant","content":[{"type":"tool_use","id":"c1","name":"shell","input":{}},{"type":"tool_use","id":"c2","name":"wait","input":{}}],"stop_reason":"tool_use"}`),
		}
		if tc.truncated {
			record.RequestBody, record.RequestTruncated = record.RequestBody[:10], true
		}
		got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: storedBatch(record)}, scopeActors), "root", "")
		var names []string
		for _, raw := range got.turns[0].Reply {
			var call struct{ Name string }
			if err := json.Unmarshal(raw, &call); err != nil {
				t.Fatal(err)
			}
			names = append(names, call.Name)
		}
		if calls := strings.Join(names, " "); calls != tc.want {
			t.Errorf("added %q, request cut %t: the reply calls %q, want %q", tc.added, tc.truncated, calls, tc.want)
		}
	}
}

// Digits beyond a float's precision still tell two messages apart.
func TestSessionTurns_LargeNumbersDiffer(t *testing.T) {
	reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("t1", 0, nil), turnEvent("t2", time.Millisecond, nil)}}
	store := storedBatch(
		payload.Record{RequestID: "t1", RequestBody: []byte(`{"input":[{"n":9007199254740992}]}`)},
		payload.Record{RequestID: "t2", RequestBody: []byte(`{"input":[{"n":9007199254740993}]}`)},
	)
	got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
	if len(got.turns[1].Messages) != 1 || got.turns[1].BaseRequestID != "" {
		t.Errorf("second turn = %+v, want its message and no base", got.turns[1])
	}
}

// A system message the request asks to be moved to the head is part of the system prompt, wherever it stands in the list.
func TestSessionTurns_HoistedSystemMessage(t *testing.T) {
	canonical := historyShapes[0]
	reader, store := canonical.load([]said{
		{id: "t1", messages: []string{"u:one"}, reply: "a:first"},
		{id: "t2", messages: []string{"u:one", "a:first", "u:two"}},
	})
	hoisted := func(text string) string {
		return `{"type":"message","role":"system","content":` + quoted(text) + `,"hoist":true}`
	}
	one, first, two := canonical.message("u:one"), canonical.message("a:first"), canonical.message("u:two")
	for id, messages := range map[string][]string{
		"t1": {one, hoisted("it is 9:00")},
		"t2": {one, hoisted("it is 9:01"), first, two},
	} {
		found := store.stored[id]
		found.Record.RequestBody = []byte(canonical.request(messages))
		store.stored[id] = found
	}
	got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
	turn := got.turns[1]
	if diff := cmp.Diff([]json.RawMessage{json.RawMessage(two)}, turn.Messages); diff != "" || turn.BaseRequestID != "t1" {
		t.Errorf("base %q, want t1; messages (-want +got):\n%s", turn.BaseRequestID, diff)
	}
}

// Of the turns that received one response id, the base is the newest that started before the turn.
func TestSessionTurns_RepeatedResponseID(t *testing.T) {
	reader, store := historyShapes[0].load([]said{
		{id: "p1", session: "parent", messages: []string{"u:one"}, reply: "a:first"},
		{id: "p2", session: "parent", messages: []string{"u:one", "a:first", "u:two"}, reply: "a:second"},
		{id: "fork", last: "resp-same", messages: []string{"u:one", "a:first", "u:two", "a:second", "u:three"}},
		{id: "p3", session: "parent", messages: []string{"u:one", "a:first", "u:other"}, reply: "a:third"},
	})
	for i := range reader.events {
		reader.events[i].ResponseID = "resp-same"
	}
	got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
	if turn := got.turns[0]; turn.BaseRequestID != "p2" || len(turn.Messages) != 1 {
		t.Errorf("fork = %+v, want its last message against p2", turn)
	}

	reader, store = historyShapes[0].load([]said{
		{id: "t1", last: "resp-same", messages: []string{"u:one"}, reply: "a:first"},
		{id: "t2", last: "resp-same", messages: []string{"u:one", "a:first", "u:two"}, reply: "a:second"},
		{id: "t3", last: "resp-same", messages: []string{"u:one", "a:first", "u:two", "a:second", "u:three"}},
	})
	for i := range reader.events {
		reader.events[i].ResponseID = "resp-same"
	}
	got = readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
	for i, base := range []string{"", "t1", "t2"} {
		if turn := got.turns[i]; turn.BaseRequestID != base || len(turn.Messages) != 1 {
			t.Errorf("%s has base %q and messages %s, want its last message against %q", turn.RequestID, turn.BaseRequestID, turn.Messages, base)
		}
	}
}

func TestSessionTurns_BodiesRead(t *testing.T) {
	const n = 1000
	for name, tc := range map[string]struct {
		last func(i int) string
		max  int
	}{
		"without last_message_id": {func(int) string { return "" }, 40},
		"with last_message_id":    {func(i int) string { return fmt.Sprintf("resp-r-%04d", i-400) }, 60},
		"with a repeated id":      {func(int) string { return "resp-same" }, 60},
	} {
		t.Run(name, func(t *testing.T) {
			var history []said
			for i := range n {
				history = append(history, said{id: fmt.Sprintf("r-%04d", i), messages: []string{"u:hi"}, last: tc.last(i)})
			}
			reader, store := historyShapes[0].load(history)
			if name == "with a repeated id" {
				for i := range reader.events {
					reader.events[i].ResponseID = "resp-same"
				}
			}
			h := turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors)
			before := reader.events[499]
			page := readSessionTurns(t, h, "root", "cursor="+encodeCursor(before.Timestamp, before.RequestID))
			if len(page.turns) != 20 || page.turns[0].RequestID != "r-0500" {
				t.Fatalf("page = %v", page.ids())
			}
			if len(store.asked) > tc.max || len(store.asked) < 40 {
				t.Errorf("%d bodies read, want at most %d", len(store.asked), tc.max)
			}
		})
	}
}

// A request the reader may not see is never a base: its turn is compared with those the reader may see, and nothing names it.
func TestSessionTurns_BaseIsReadable(t *testing.T) {
	in := func(projectID string) func(*usagelog.Event) {
		return func(ev *usagelog.Event) { ev.ProjectID, ev.PrincipalID = projectID, "u-other" }
	}
	history := []said{
		{id: "seen-1", edit: in("p-1"), messages: []string{"u:one"}, reply: "a:first"},
		{id: "hidden", edit: in("p-2"), messages: []string{"u:one", "a:first", "u:secret"}, reply: "a:hush"},
		{id: "seen-2", edit: in("p-1"), last: "resp-hidden", messages: []string{"u:one", "a:first", "u:secret", "a:hush", "u:two"}},
	}
	reader, store := historyShapes[0].load(history)
	cat, actors := projectReaders(t)
	h := turnsAPI(t, Deps{Authz: catalogRBAC(cat), Catalog: cat, UsageReader: reader, PayloadReader: store}, actors)
	for who, base := range map[string]string{"root": "hidden", "one": "seen-1", "mixed": "seen-1"} {
		t.Run(who, func(t *testing.T) {
			store.asked = nil
			got := readSessionTurns(t, h, who, "")
			turn := got.turns[len(got.turns)-1]
			want := map[string][]string{"hidden": {"u:two"}, "seen-1": {"u:secret", "a:hush", "u:two"}}[base]
			var messages []string
			for _, m := range turn.Messages {
				messages = append(messages, string(m))
			}
			if diff := cmp.Diff(historyShapes[0].spell(want), messages); diff != "" || turn.BaseRequestID != base {
				t.Errorf("base %q, want %q; messages (-want +got):\n%s", turn.BaseRequestID, base, diff)
			}
			if who != "root" && slices.Contains(store.asked, "hidden") {
				t.Error("the body of the hidden request was read")
			}
			if who == "one" && strings.Contains(got.raw, `"hidden"`) {
				t.Errorf("the answer names the hidden request: %s", got.raw)
			}
		})
	}
}
