package anthropic

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/wyolet/relay/sdk/internal/jsonscan"
)

// UsesAsyncTools reports whether a Messages request body uses Anthropic's async tools: it declares the wait tool, or holds a tool result that is running or that follows an earlier result of the same call. A call's first result is an ordinary one when it has completed or failed.
//
// https://platform.claude.com/docs/en/agents-and-tools/tool-use/async-tool-errors#terms
func UsesAsyncTools(body []byte) bool {
	return mayUseAsyncTools(body) && readsAsyncTools(body)
}

// mayUseAsyncTools searches body for what an async request cannot be without: a string that starts with "wait_", the string "running", or two results with the same call id. It is true for a body with one of them anywhere, and for one that could spell one with escapes.
//
// Every request to a model without async tools is searched. Each search looks for a byte that is rare in JSON, which costs a fraction of reading the structure.
func mayUseAsyncTools(body []byte) bool {
	return holdsRunning(body) || mayEscapeLetters(body) || mayWaitOrRepeatResult(body)
}

func holdsRunning(body []byte) bool {
	for at := 0; ; at += len(`g"`) {
		n := bytes.Index(body[at:], []byte(`g"`))
		if n < 0 {
			return false
		}
		if at += n; bytes.HasSuffix(body[:at], []byte(`"runnin`)) {
			return true
		}
	}
}

// mayEscapeLetters reports whether body holds a \u escape of a letter or an underscore, or of ſ, which encoding/json takes for an s in a key. All of them start with a zero.
func mayEscapeLetters(body []byte) bool {
	for at := 0; ; at += len("u0") {
		n := bytes.Index(body[at:], []byte("u0"))
		if n < 0 {
			return false
		}
		if at += n; at == 0 || body[at-1] != '\\' {
			continue
		}
		code, err := strconv.ParseUint(string(body[at+1:min(at+5, len(body))]), 16, 16)
		if err != nil {
			return true
		}
		if r := rune(code); r == '_' || r == 'ſ' || r < utf8.RuneSelf && unicode.IsLetter(r) {
			return true
		}
	}
}

// mayWaitOrRepeatResult reports whether a string of body starts with "wait_", or two of its tool_use_id members can hold the same id.
func mayWaitOrRepeatResult(body []byte) bool {
	var ids [][]byte
	for at := 0; ; at++ {
		n := bytes.IndexByte(body[at:], '_')
		if n < 0 {
			break
		}
		at += n
		before, after := body[:at], body[at+1:]
		if start, ok := bytes.CutSuffix(before, []byte(`"wait`)); ok && !bytes.HasSuffix(start, []byte(`\`)) {
			return true
		}
		if len(after) < len(`id"`) || after[2] != '"' {
			continue
		}
		key := body[max(0, at-len(`"tool_uſe`)) : at+len("_id")]
		if !jsonscan.KeyIs(key[bytes.LastIndexByte(key, '"')+1:], "tool_use_id") {
			continue
		}
		id, ok := plainStringMember(after[len(`id"`):])
		if !ok {
			return true
		}
		if len(id) > 0 {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, bytes.Compare)
	for i := 1; i < len(ids); i++ {
		if bytes.Equal(ids[i-1], ids[i]) {
			return true
		}
	}
	return false
}

// plainStringMember returns the string after a key and its colon, nil when there is none. ok is false for one with an escape or outside ASCII, which can equal a string with other bytes.
func plainStringMember(rest []byte) (value []byte, ok bool) {
	const space = " \t\r\n"
	rest, isKey := bytes.CutPrefix(bytes.TrimLeft(rest, space), []byte(":"))
	rest, isString := bytes.CutPrefix(bytes.TrimLeft(rest, space), []byte(`"`))
	if !isKey || !isString {
		return nil, true
	}
	value, _, _ = bytes.Cut(rest, []byte(`"`))
	for _, c := range value {
		if c == '\\' || c >= utf8.RuneSelf {
			return nil, false
		}
	}
	return value, true
}

// readsAsyncTools is UsesAsyncTools by the structure of body alone.
func readsAsyncTools(body []byte) bool {
	uses, ok := findAsyncTools(body)
	if ok {
		return uses
	}
	// The scan reads no escaped key. Encoding the body anew writes keys without escapes.
	var decoded any
	if json.Unmarshal(body, &decoded) != nil {
		return false
	}
	plain, err := json.Marshal(decoded)
	if err != nil {
		return false
	}
	uses, _ = findAsyncTools(plain)
	return uses
}

// findAsyncTools is UsesAsyncTools for a body jsonscan can read; ok is false when it cannot.
func findAsyncTools(body []byte) (uses, ok bool) {
	var history []callEvent
	top := jsonscan.Object(body)
	for top.Next() {
		switch key := top.Key(); {
		case jsonscan.KeyIs(key, "tools"):
			if uses, ok := declaresWaitTool(top.Value()); uses || !ok {
				return uses, ok
			}
		case jsonscan.KeyIs(key, "messages"):
			var running, ok bool
			if history, running, ok = appendCallEvents(history, top.Value()); running || !ok {
				return running, ok
			}
		}
	}
	return hasLateResult(history), !top.Err()
}

func declaresWaitTool(tools []byte) (declares, ok bool) {
	if !isArray(tools) {
		return false, true
	}
	els := jsonscan.Array(tools)
	for els.Next() {
		if !isObject(els.Value()) {
			continue
		}
		var typ []byte
		m := jsonscan.Object(els.Value())
		for m.Next() {
			if jsonscan.KeyIs(m.Key(), "type") {
				typ = m.Value()
			}
		}
		if m.Err() {
			return false, false
		}
		// The type ends in the version of the tool, as in wait_20261101.
		if bytes.HasPrefix(stringValue(typ), []byte("wait_")) {
			return true, true
		}
	}
	return false, !els.Err()
}

// callEvent is a tool_use block, or a tool_result block for one.
type callEvent struct {
	callID []byte
	result bool
}

// appendCallEvents appends the calls and results of messages in the order they came, and stops at a running result.
func appendCallEvents(history []callEvent, messages []byte) (_ []callEvent, running, ok bool) {
	if !isArray(messages) {
		return history, false, true
	}
	els := jsonscan.Array(messages)
	for els.Next() {
		if !isObject(els.Value()) {
			continue
		}
		var content []byte
		m := jsonscan.Object(els.Value())
		for m.Next() {
			if jsonscan.KeyIs(m.Key(), "content") {
				content = m.Value()
			}
		}
		if m.Err() {
			return history, false, false
		}
		if !isArray(content) {
			continue
		}
		blocks := jsonscan.Array(content)
		for blocks.Next() {
			if !isObject(blocks.Value()) {
				continue
			}
			var event callEvent
			if event, running, ok = readCallEvent(blocks.Value()); running || !ok {
				return history, running, ok
			}
			if len(event.callID) > 0 {
				history = append(history, event)
			}
		}
		if blocks.Err() {
			return history, false, false
		}
	}
	return history, false, !els.Err()
}

// readCallEvent returns the event of a content block, one without a call id for a block of another type.
func readCallEvent(block []byte) (event callEvent, running, ok bool) {
	var typ, id, toolUseID, status []byte
	m := jsonscan.Object(block)
	for m.Next() {
		switch key := m.Key(); {
		case jsonscan.KeyIs(key, "type"):
			typ = m.Value()
		case jsonscan.KeyIs(key, "id"):
			id = m.Value()
		case jsonscan.KeyIs(key, "tool_use_id"):
			toolUseID = m.Value()
		case jsonscan.KeyIs(key, "status"):
			status = m.Value()
		}
	}
	if m.Err() {
		return callEvent{}, false, false
	}
	switch string(stringValue(typ)) {
	case "tool_use":
		return callEvent{callID: stringValue(id)}, false, true
	case "tool_result":
		return callEvent{callID: stringValue(toolUseID), result: true}, string(stringValue(status)) == "running", true
	}
	return callEvent{}, false, true
}

// hasLateResult reports whether a result follows another of the same call. A call that takes over the id of an earlier one starts anew. It reorders history.
func hasLateResult(history []callEvent) bool {
	slices.SortStableFunc(history, func(a, b callEvent) int { return bytes.Compare(a.callID, b.callID) })
	for i := 1; i < len(history); i++ {
		previous, event := history[i-1], history[i]
		if previous.result && event.result && bytes.Equal(previous.callID, event.callID) {
			return true
		}
	}
	return false
}

// stringValue returns the text of a raw JSON string, nil for any other value. It allocates only for a string with an escape.
func stringValue(raw []byte) []byte {
	if len(raw) < 2 || raw[0] != '"' {
		return nil
	}
	if bytes.IndexByte(raw, '\\') >= 0 {
		return []byte(unquote(raw))
	}
	return raw[1 : len(raw)-1]
}

func isArray(raw []byte) bool { return len(raw) > 0 && raw[0] == '[' }

func isObject(raw []byte) bool { return len(raw) > 0 && raw[0] == '{' }
