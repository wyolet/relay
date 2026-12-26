package control

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/payload"
	"github.com/wyolet/relay/pkg/payload/sessiontest"
)

// loadSession returns the usage records and the stored bodies of a session, its turns named t1, t2 and so on.
func loadSession(s sessiontest.Session) (*fakeUsageReader, *batchPayloads) {
	reader, store := &fakeUsageReader{}, storedBatch()
	for i, turn := range s.Turns {
		id := fmt.Sprintf("t%d", i+1)
		reader.events = append(reader.events, turnEvent(id, time.Duration(i)*time.Second, func(ev *usagelog.Event) {
			ev.RequestShape, ev.ResponseID = s.Shape, "resp-"+id
			if s.AnsweredIn != "" {
				ev.Extras = map[string]string{"response_shape": s.AnsweredIn}
			}
		}))
		store.stored[id] = payload.BatchResult{Record: payload.Record{RequestID: id, RequestBody: slices.Clone(turn.Request), ResponseBody: slices.Clone(turn.Answer())}}
	}
	return reader, store
}

func messagesIn(turn sessionTurn) []string {
	messages := []string{}
	for _, m := range turn.Messages {
		messages = append(messages, string(m))
	}
	return messages
}

func TestSessionTurns_EveryShape(t *testing.T) {
	for name, session := range sessiontest.All(t) {
		t.Run(name, func(t *testing.T) {
			reader, store := loadSession(session)
			got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
			for i, turn := range got.turns {
				if diff := cmp.Diff(session.Turns[i].Messages(t, session.Turns[i].New), messagesIn(turn)); diff != "" {
					t.Errorf("messages of %s, base %q (-want +got):\n%s", turn.RequestID, turn.BaseRequestID, diff)
				}
				if turn.Content != "available" || len(turn.Reply) == 0 || turn.ReplyIncomplete {
					t.Errorf("%s: content %q, reply %s, incomplete %v", turn.RequestID, turn.Content, turn.Reply, turn.ReplyIncomplete)
				}
			}

			var records []payload.Record
			for i, turn := range session.Turns {
				record := store.stored[fmt.Sprintf("t%d", i+1)].Record
				if !bytes.Equal(record.RequestBody, turn.Request) || !bytes.Equal(record.ResponseBody, turn.Answer()) {
					t.Errorf("the read changed the stored bodies of %s", record.RequestID)
				}
				records = append(records, record)
			}
			logs := newLogsHarness(t, reader, storedPayloads(t, records...))
			for i, turn := range session.Turns {
				id := fmt.Sprintf("t%d", i+1)
				if code, log := getLog(t, logs, "root", id); code != http.StatusOK || log.Payload == nil || log.Payload.RequestBody != string(turn.Request) {
					t.Errorf("/logs/%s = %d, %+v, want the request as sent", id, code, log.Payload)
				}
			}
		})
	}
}

// The second turn cannot be read: it says why, and the third returns its messages with those of its own.
func TestSessionTurns_MissingBodyInBetween(t *testing.T) {
	cases := map[string]struct {
		lose    func(*batchPayloads)
		content string
	}{
		"not stored": {func(b *batchPayloads) { delete(b.stored, "t2") }, "not_captured"},
		"cut": {func(b *batchPayloads) {
			r := b.stored["t2"]
			r.Record.RequestBody, r.Record.RequestTruncated = r.Record.RequestBody[:200], true
			b.stored["t2"] = r
		}, "truncated"},
		"not rebuilt": {func(b *batchPayloads) {
			r := b.stored["t2"]
			r.Record.RequestBody, r.Err = nil, payload.ErrIntegrity
			b.stored["t2"] = r
		}, "unreadable"},
	}
	for name, session := range sessiontest.All(t) {
		for lost, tc := range cases {
			for _, last := range []string{"", "resp-t2"} {
				t.Run(name+"/"+lost+"/"+last, func(t *testing.T) {
					reader, store := loadSession(session)
					tc.lose(store)
					reader.events[2].LastMessageID = last
					got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
					if second := got.turns[1]; second.Content != tc.content || second.Messages != nil || second.BaseRequestID != "" {
						t.Errorf("second turn = %+v, want %s and no messages", second, tc.content)
					}
					if diff := cmp.Diff(session.Turns[2].Messages(t, session.Turns[2].NewAfterGap), messagesIn(got.turns[2])); diff != "" {
						t.Errorf("messages of the third turn, base %q (-want +got):\n%s", got.turns[2].BaseRequestID, diff)
					}
				})
			}
		}
	}
}

// Turns without a body count among the 20 that are searched for a base.
func TestSessionTurns_UnreadableTurnsCount(t *testing.T) {
	for missing, want := range map[int][]string{
		19: {"u:two"},
		20: {"u:one", "a:first", "u:two"},
	} {
		history := []said{{id: "t1", messages: []string{"u:one"}, reply: "a:first"}}
		for i := range missing {
			history = append(history, said{id: fmt.Sprintf("gap-%02d", i), noBody: true})
		}
		history = append(history, said{id: "t2", messages: []string{"u:one", "a:first", "u:two"}})
		reader, store := historyShapes[0].load(history)
		got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "limit=100")
		if diff := cmp.Diff(historyShapes[0].spell(want), messagesIn(got.turns[missing+1])); diff != "" {
			t.Errorf("%d turns without a body in between (-want +got):\n%s", missing, diff)
		}
	}
}

func TestSessionTurns_NothingCaptured(t *testing.T) {
	for name, session := range sessiontest.All(t) {
		t.Run(name, func(t *testing.T) {
			reader, _ := loadSession(session)
			for i := range reader.events {
				reader.events[i].Tokens = map[string]int64{"input": 100}
			}
			got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: storedBatch()}, scopeActors), "root", "")
			if n := len(session.Turns); len(got.turns) != n || got.Requests != int64(n) || !strings.Contains(got.raw, fmt.Sprintf(`"input":%d`, 100*n)) {
				t.Errorf("%d turns of %d: %s", len(got.turns), n, got.raw)
			}
			for _, turn := range got.turns {
				if turn.Content != "not_captured" || turn.Messages != nil || turn.Reply != nil || turn.Status != 200 || turn.ResponseID != "resp-"+turn.RequestID {
					t.Errorf("turn = %+v, want not_captured with its status and response id", turn)
				}
			}
		})
	}
}

// The stored answer of a turn ends in the middle of its text: the turn says so, and the next one returns the whole answer the client sent back.
func TestSessionTurns_CutReply(t *testing.T) {
	for name, session := range sessiontest.All(t) {
		t.Run(name, func(t *testing.T) {
			reader, store := loadSession(session)
			r := store.stored["t2"]
			r.Record.ResponseBody, r.Record.ResponseTruncated = r.Record.ResponseBody[:bytes.Index(r.Record.ResponseBody, []byte("Shall"))], true
			store.stored["t2"] = r
			got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
			second, third := got.turns[1], got.turns[2]
			if second.Content != "available" || !second.ReplyIncomplete {
				t.Errorf("second turn: content %q, incomplete %v", second.Content, second.ReplyIncomplete)
			}
			if diff := cmp.Diff(session.Turns[1].Messages(t, session.Turns[1].New), messagesIn(second)); diff != "" {
				t.Errorf("messages of the turn whose reply was cut (-want +got):\n%s", diff)
			}
			if third.BaseRequestID == "" { // the provider holds the history
				return
			}
			own := session.Turns[2].New[0]
			if diff := cmp.Diff(session.Turns[2].Messages(t, []int{own - 1, own}), messagesIn(third)); diff != "" {
				t.Errorf("messages after a cut reply (-want +got):\n%s", diff)
			}
		})
	}
}

// second is how the next request spells first; same says whether it is the same message.
func TestSessionTurns_SameMessage(t *testing.T) {
	const (
		eph      = `"cache_control":{"type":"ephemeral"}`
		explicit = `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}`
		anchor   = `"cache_config":{"anchor":true}`
	)
	member := map[string]string{"canonical": "input", "openai": "messages", "openai_responses": "input", "anthropic": "messages", "gemini": "contents"}
	next := map[string]string{
		"canonical": `{"type":"message","role":"user","content":"next"}`, "openai": `{"role":"user","content":"next"}`, "openai_responses": `{"role":"user","content":"next"}`,
		"anthropic": `{"role":"user","content":"next"}`, "gemini": `{"role":"user","parts":[{"text":"next"}]}`,
	}
	for _, tc := range []struct {
		shape, name, first, second string
		same                       bool
	}{
		{"canonical", "mark on a message", `{"type":"message","role":"user","content":"hi",` + anchor + `}`, `{"type":"message","role":"user","content":"hi"}`, true},
		{"canonical", "mark on a call", `{"type":"function_call","call_id":"c","name":"f","arguments":"{}",` + anchor + `}`, `{"type":"function_call","call_id":"c","name":"f","arguments":"{}"}`, true},
		{"canonical", "mark on a result", `{"type":"function_call_output","call_id":"c","output":"x"}`, `{"type":"function_call_output","call_id":"c","output":"x",` + anchor + `}`, true},
		{"canonical", "string or text block", `{"type":"message","role":"user","content":"hi"}`, `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`, true},
		{"canonical", "result as string or text block", `{"type":"function_call_output","call_id":"c","output":"x"}`, `{"type":"function_call_output","call_id":"c","content":[{"type":"input_text","text":"x"}]}`, true},
		{"canonical", "two text blocks", `{"type":"message","role":"user","content":"hi there"}`, `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi "},{"type":"input_text","text":"there"}]}`, false},
		{"canonical", "changed character", `{"type":"message","role":"user","content":"hi",` + anchor + `}`, `{"type":"message","role":"user","content":"hI"}`, false},
		{"canonical", "another id", `{"type":"message","id":"a","role":"user","content":"hi"}`, `{"type":"message","id":"b","role":"user","content":"hi"}`, false},

		{"openai", "mark on a message", `{"role":"user","content":"hi",` + eph + `}`, `{"role":"user","content":"hi"}`, true},
		{"openai", "mark on a part", `{"role":"user","content":[{"type":"text","text":"hi",` + eph + `}]}`, `{"role":"user","content":"hi"}`, true},
		{"openai", "explicit breakpoint", `{"role":"user","content":[{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"hi",` + explicit + `}]}`, `{"role":"user","content":[{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"hi"}]}`, true},
		{"openai", "mark on a call", `{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"},` + eph + `}]}`, `{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}`, true},
		{"openai", "mark on a result", `{"role":"tool","tool_call_id":"c","content":"x",` + eph + `}`, `{"role":"tool","tool_call_id":"c","content":[{"type":"text","text":"x"}]}`, true},
		{"openai", "a name beside the text", `{"role":"user","content":"hi"}`, `{"role":"user","name":"ann","content":"hi"}`, false},
		{"openai", "changed character", `{"role":"user","content":"hi",` + eph + `}`, `{"role":"user","content":"hi."}`, false},

		{"openai_responses", "explicit breakpoint", `{"role":"user","content":[{"type":"input_text","text":"hi",` + explicit + `}]}`, `{"role":"user","content":"hi"}`, true},
		{"openai_responses", "breakpoint in a result", `{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"x",` + explicit + `}]}`, `{"type":"function_call_output","call_id":"c","output":"x"}`, true},
		{"openai_responses", "type left out", `{"role":"user","content":"hi"}`, `{"type":"message","role":"user","content":"hi"}`, true},
		{"openai_responses", "annotated text", `{"role":"assistant","content":"hi"}`, `{"role":"assistant","content":[{"type":"output_text","text":"hi","annotations":[{"type":"url_citation","url":"u"}]}]}`, false},
		{"openai_responses", "changed character", `{"type":"function_call_output","call_id":"c","output":"x"}`, `{"type":"function_call_output","call_id":"c","output":"y"}`, false},

		{"anthropic", "mark on text", `{"role":"user","content":[{"type":"text","text":"hi",` + eph + `}]}`, `{"role":"user","content":"hi"}`, true},
		{"anthropic", "mark with a lifetime", `{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`, `{"role":"user","content":[{"type":"text","text":"a","cache_control":null},{"type":"text","text":"b"}]}`, true},
		{"anthropic", "mark on a document and an image", `{"role":"user","content":[{"type":"document","source":{"type":"text","data":"d"},` + eph + `},{"type":"image","source":{"type":"url","url":"u"},` + eph + `}]}`, `{"role":"user","content":[{"type":"document","source":{"type":"text","data":"d"}},{"type":"image","source":{"type":"url","url":"u"}}]}`, true},
		{"anthropic", "mark inside a document", `{"role":"user","content":[{"type":"document","source":{"type":"content","content":[{"type":"text","text":"d",` + eph + `}]}}]}`, `{"role":"user","content":[{"type":"document","source":{"type":"content","content":"d"}}]}`, true},
		{"anthropic", "mark on a call", `{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{},` + eph + `}]}`, `{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{}}]}`, true},
		{"anthropic", "mark on a result", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"x",` + eph + `}]}`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":"x"}]}]}`, true},
		{"anthropic", "mark inside a result", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":"x",` + eph + `}]}]}`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"x"}]}`, true},
		{"anthropic", "an argument named like a mark", `{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{"cache_control":"a"}}]}`, `{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{"cache_control":"b"}}]}`, false},
		{"anthropic", "changed character", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"x",` + eph + `}]}`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"X"}]}`, false},

		{"gemini", "changed character", `{"role":"user","parts":[{"text":"hi"}]}`, `{"role":"user","parts":[{"text":"hi "}]}`, false},
		{"gemini", "an argument named like a mark", `{"role":"model","parts":[{"functionCall":{"name":"f","args":{"cache_control":"a"}}}]}`, `{"role":"model","parts":[{"functionCall":{"name":"f","args":{"cache_control":"b"}}}]}`, false},
	} {
		t.Run(tc.shape+"/"+tc.name, func(t *testing.T) {
			spell := func(messages ...string) []byte {
				return []byte(`{"` + member[tc.shape] + `":[` + strings.Join(messages, ",") + `]}`)
			}
			want := []string{tc.second, next[tc.shape]}
			if tc.same {
				want = want[1:]
			}
			if diff := cmp.Diff(want, newInSecond(t, tc.shape, spell(tc.first), spell(tc.second, next[tc.shape]))); diff != "" {
				t.Errorf("messages of the second turn (-want +got):\n%s", diff)
			}
		})
	}
}

// newInSecond returns the messages of the second of two unanswered requests.
func newInSecond(t *testing.T, shape string, first, second []byte) []string {
	t.Helper()
	inShape := func(ev *usagelog.Event) { ev.RequestShape = shape }
	reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("t1", 0, inShape), turnEvent("t2", time.Second, inShape)}}
	store := storedBatch(payload.Record{RequestID: "t1", RequestBody: first}, payload.Record{RequestID: "t2", RequestBody: second})
	got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
	return messagesIn(got.turns[1])
}

// An input sent as one string is the user message it stands for.
func TestSessionTurns_InputAsString(t *testing.T) {
	const next = `{"type":"message","role":"user","content":"next"}`
	for shape, spellings := range map[string][]string{
		"canonical":        {`{"type":"message","role":"user","content":"hi"}`, `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`},
		"openai_responses": {`{"role":"user","content":"hi"}`, `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`},
	} {
		for _, spelled := range spellings {
			if diff := cmp.Diff([]string{next}, newInSecond(t, shape, []byte(`{"input":"hi"}`), []byte(`{"input":[`+spelled+`,`+next+`]}`))); diff != "" {
				t.Errorf("%s: messages after an input \"hi\" sent back as %s (-want +got):\n%s", shape, spelled, diff)
			}
		}
	}
}

// Only a request that names stored messages is returned whole, and it is no base of a request that holds its history itself.
func TestSessionTurns_HistoryKeptByProvider(t *testing.T) {
	const yes, no = `{"role":"user","content":"yes"}`, `{"role":"user","content":"no"}`
	for member, whole := range map[string]bool{
		`"previous_response_id":"resp_1",`:    true,
		`"conversation":"conv_1",`:            true,
		`"conversation":{"id":"conv_1"},`:     true,
		``:                                    false,
		`"previous_response_id":null,`:        false,
		`"previous_response_id":"",`:          false,
		`"metadata":{"conversation":"mine"},`: false,
	} {
		first, second := []byte(`{"input":[`+yes+`]}`), []byte(`{`+member+`"input":[`+yes+`,`+no+`]}`)
		want := []string{no}
		if whole {
			want = []string{yes, no}
		}
		if diff := cmp.Diff(want, newInSecond(t, "openai_responses", first, second)); diff != "" {
			t.Errorf("a request with %s (-want +got):\n%s", member, diff)
		}
		if diff := cmp.Diff(want, newInSecond(t, "openai_responses", []byte(`{`+member+`"input":[`+yes+`]}`), []byte(`{"input":[`+yes+`,`+no+`]}`))); diff != "" {
			t.Errorf("a request after one with %s (-want +got):\n%s", member, diff)
		}
	}
}

// A block that canonical has no item for is not in the reply, so the message that brings it back is returned. The turn it answers stays the base, also with a title request in between that sent the same messages.
func TestSessionTurns_HostedBlockSentBack(t *testing.T) {
	type wire struct {
		member, asked, next string
		message, answer     string // %s stands for the model's blocks
	}
	messages := wire{
		"messages", `{"role":"user","content":"is it out?"}`, `{"role":"user","content":"thanks"}`,
		`{"role":"assistant","content":[%s]}`, `{"id":"m","type":"message","role":"assistant","model":"m","content":[%s],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
	}
	gemini := wire{
		"contents", `{"role":"user","parts":[{"text":"is it out?"}]}`, `{"role":"user","parts":[{"text":"thanks"}]}`,
		`{"role":"model","parts":[%s]}`, `{"candidates":[{"content":{"role":"model","parts":[%s]},"finishReason":"STOP","index":0}]}`,
	}
	chat := wire{
		"messages", `{"role":"user","content":"is it out?"}`, `{"role":"user","content":"thanks"}`,
		`{"role":"assistant","content":"Let me look.","tool_calls":[%s]}`, `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"Let me look.","tool_calls":[%s]}}]}`,
	}
	for name, tc := range map[string]struct {
		shape string
		wire
		blocks, title string
		returned      bool
	}{
		"messages, hosted search": {"anthropic", messages, `{"type":"text","text":"Let me search."},{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"out"}},{"type":"web_search_tool_result","tool_use_id":"s","content":[{"type":"web_search_result","url":"u","title":"t","encrypted_content":"e"}]},{"type":"text","text":"It is out."}`, `{"type":"text","text":"Release"}`, true},
		"messages, text":          {"anthropic", messages, `{"type":"text","text":"Let me search."},{"type":"text","text":""},{"type":"text","text":"It is out."}`, `{"type":"text","text":"Release"}`, false},
		"gemini, code":            {"gemini", gemini, `{"text":"Let me count."},{"executableCode":{"language":"PYTHON","code":"1"}},{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1"}},{"text":"It is out."}`, `{"text":"Release"}`, true},
		"gemini, text":            {"gemini", gemini, `{"text":"Let me count."},{"text":""},{"text":"It is out."}`, `{"text":"Release"}`, false},
		"chat, custom tool":       {"openai", chat, `{"id":"c1","type":"custom","custom":{"name":"shell","input":"ls -la"}}`, `{"id":"c2","type":"function","function":{"name":"title","arguments":"{}"}}`, true},
		"chat, function":          {"openai", chat, `{"id":"c1","type":"function","function":{"name":"shell","arguments":"{}"}}`, `{"id":"c2","type":"function","function":{"name":"title","arguments":"{}"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			back := fmt.Sprintf(tc.message, tc.blocks)
			request := func(messages ...string) []byte {
				return []byte(`{"` + tc.member + `":[` + strings.Join(messages, ",") + `]}`)
			}
			inShape := func(ev *usagelog.Event) { ev.RequestShape = tc.shape }
			reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("t1", 0, inShape), turnEvent("title", time.Second, inShape), turnEvent("t2", 2*time.Second, inShape)}}
			store := storedBatch(
				payload.Record{RequestID: "t1", RequestBody: request(tc.asked), ResponseBody: fmt.Appendf(nil, tc.answer, tc.blocks)},
				payload.Record{RequestID: "title", RequestBody: request(tc.asked), ResponseBody: fmt.Appendf(nil, tc.answer, tc.title)},
				payload.Record{RequestID: "t2", RequestBody: request(tc.asked, back, tc.next)},
			)
			got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
			want := []string{tc.next}
			if tc.returned {
				want = []string{back, tc.next}
			}
			if diff := cmp.Diff(want, messagesIn(got.turns[2])); diff != "" || got.turns[2].BaseRequestID != "t1" {
				t.Errorf("base %q, want t1; messages (-want +got):\n%s", got.turns[2].BaseRequestID, diff)
			}
		})
	}
}
