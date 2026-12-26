package control

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// capturedTurn is one request with its stored bodies as far as they can be read.
type capturedTurn struct {
	event   usagelog.Event
	record  payloadlog.Record
	spec    *adapter.Spec
	content string

	// messages is the request's list without its system prompt, digests one per message; both are empty unless content is available.
	messages []json.RawMessage
	digests  []messageDigest
	// continuesStored says that the provider holds the messages before these, so the list does not begin where the conversation does.
	continuesStored bool

	reply func() capturedReply
}

type capturedReply struct {
	items []v1.Item
	// complete is false when the items are less than the whole answer.
	complete bool
	// decodable is false when nothing reads the shape of the answer.
	decodable bool
}

func readCapturedTurn(specs *adapter.Registry, digests messageDigests, ev usagelog.Event, stored payloadlog.BatchResult) *capturedTurn {
	c := &capturedTurn{event: ev, record: stored.Record, spec: specs.Spec(adapters.Name(ev.RequestShape))}
	c.reply = sync.OnceValue(func() capturedReply { return replyOf(specs, ev, stored.Record) })
	switch {
	case stored.Err != nil:
		c.content = contentUnreadable
	case stored.Record.RequestTruncated:
		c.content = contentTruncated
	case len(stored.Record.RequestBody) == 0:
		c.content = contentNotCaptured
	default:
		request, err := requestOf(c.spec, stored.Record.RequestBody)
		if err != nil {
			c.content = contentUnreadable
			return c
		}
		c.content, c.messages, c.continuesStored = contentAvailable, request.messages, request.continuesStored
		if !c.continuesStored {
			c.messages = withoutSystemPrompt(c.messages)
		}
		for _, m := range c.messages {
			c.digests = append(c.digests, digests.of(c.spec, m))
		}
	}
	return c
}

func replyOf(specs *adapter.Registry, ev usagelog.Event, stored payloadlog.Record) capturedReply {
	// The answer is stored as the upstream sent it.
	spec := specs.Spec(adapters.Name(cmp.Or(ev.Extras[usagelog.ExtrasKeyResponseShape], ev.RequestShape)))
	if spec == nil || spec.Translator == nil {
		return capturedReply{}
	}
	items, complete := v1.ExtractOutput(spec.Translator, stored.ResponseBody)
	if ev.RequestShape == string(adapters.Canonical) && spec.Shape == polyfill.Messages {
		items = withoutWaitCalls(items, stored.RequestBody)
	}
	return capturedReply{items: items, complete: complete, decodable: true}
}

// withoutWaitCalls drops the calls of the wait tool that relay added to a canonical request, which its caller never got. A tool of that name in the request is the caller's own, and relay adds none beside it.
func withoutWaitCalls(items []v1.Item, request []byte) []v1.Item {
	isWait := func(item v1.Item) bool {
		call, ok := item.(*v1.FunctionCall)
		return ok && call.Name == polyfill.WaitTool
	}
	if !slices.ContainsFunc(items, isWait) {
		return items
	}
	var sent struct {
		Tools struct {
			Definitions []struct {
				Name string `json:"name"`
			} `json:"definitions"`
		} `json:"tools"`
	}
	if json.Unmarshal(request, &sent) != nil {
		return items
	}
	for _, tool := range sent.Tools.Definitions {
		if tool.Name == polyfill.WaitTool {
			return items
		}
	}
	return slices.DeleteFunc(items, isWait)
}

// withoutSystemPrompt drops the system and developer messages at the head of the list, and those a request asks to be moved there.
func withoutSystemPrompt(messages []json.RawMessage) []json.RawMessage {
	rest, head := []json.RawMessage{}, true
	for _, raw := range messages {
		if !head && !bytes.Contains(raw, []byte(`"hoist"`)) {
			rest = append(rest, raw)
			continue
		}
		var m struct {
			Role  v1.Role `json:"role"`
			Hoist bool    `json:"hoist"`
		}
		system := json.Unmarshal(raw, &m) == nil && (m.Role == v1.RoleSystem || m.Role == v1.RoleDeveloper)
		head = head && system
		if head || system && m.Hoist {
			continue
		}
		rest = append(rest, raw)
	}
	return rest
}

// newMessages returns the turn c continues from and those of c's messages that turn did not return, as messages or as its reply; nil and all of them when c has nothing in common with any, or holds only what is new itself. The turn named by last_message_id is the only candidate when it can be read.
func (c *capturedTurn) newMessages(named *capturedTurn, before []*capturedTurn) (*capturedTurn, []json.RawMessage) {
	if c.continuesStored {
		return nil, c.messages
	}
	candidates := slices.Clone(before)
	if named.canBeBase() {
		candidates = []*capturedTurn{named}
	}
	var closest []*capturedTurn
	shared, whole := 0, false
	for _, b := range slices.Backward(candidates) {
		if !b.canBeBase() {
			continue
		}
		n := commonMessages(c.digests, b.digests)
		all := n == len(b.digests)
		switch {
		case n > shared, n == shared && all && !whole:
			closest, shared, whole = []*capturedTurn{b}, n, all
		case n == shared && all == whole:
			closest = append(closest, b)
		}
	}
	// A title request often sends the same first message as the conversation. Of turns that share the same, the one whose reply was sent back is the one continued.
	var base *capturedTurn
	fresh, sentBack := c.messages[shared:], 0
	for _, b := range closest {
		left, matched := c.messages[shared:], 0
		if whole {
			left, matched = c.withoutReply(left, b.reply().items)
		}
		if matched > sentBack || base == nil && shared > 0 {
			base, fresh, sentBack = b, left, matched
		}
	}
	return base, fresh
}

// canBeBase reports whether c can be the base of a turn.
func (c *capturedTurn) canBeBase() bool {
	return c != nil && c.content == contentAvailable && !c.continuesStored
}

func commonMessages(a, b []messageDigest) int {
	n := 0
	for n < min(len(a), len(b)) && a[n] == b[n] {
		n++
	}
	return n
}

// withoutReply drops the messages at the head of the list that repeat reply, which the client sends in its own shape, and counts those that repeat it. One that canonical has no item for, such as a hosted tool call, is not in reply: it stays, and the reply can go on after it. So does one with a part like that, whole, since a message is returned as it was sent; it counts.
func (c *capturedTurn) withoutReply(messages []json.RawMessage, reply []v1.Item) (rest []json.RawMessage, matched int) {
	left := replyTextsOf(reply)
	rest = []json.RawMessage{}
	for i, raw := range messages {
		items, err := c.itemsOf(raw)
		if err != nil || len(items) > 0 && !left.take(items) {
			return append(rest, messages[i:]...), matched
		}
		if len(items) > 0 {
			matched++
		}
		if len(items) == 0 || c.spec.HoldsUntranslated(raw) {
			rest = append(rest, raw)
		}
	}
	return rest, matched
}

// itemsOf reads one message as canonical items.
func (c *capturedTurn) itemsOf(message json.RawMessage) ([]v1.Item, error) {
	body, err := json.Marshal(map[string]any{"model": "any", c.spec.RequestKeys().Messages: []json.RawMessage{message}})
	if err != nil {
		return nil, err
	}
	req, err := c.spec.Translator.ParseRequest(body)
	if err != nil {
		return nil, err
	}
	return req.Input, nil
}

func isModelItem(item v1.Item) bool {
	switch i := item.(type) {
	case *v1.Message:
		return i.Role == v1.RoleAssistant
	case *v1.FunctionCall, *v1.Reasoning:
		return true
	}
	return false
}

// replyTexts is what a reply says, by kind and in order. Item ids, call ids, statuses and signatures are not part of it: a shape without them, or with ids of its own, loses them on the way to the client and back.
type replyTexts struct {
	messages, reasoning, calls []string
}

func replyTextsOf(items []v1.Item) replyTexts {
	var r replyTexts
	for _, item := range items {
		switch i := item.(type) {
		case *v1.Message:
			r.messages = append(r.messages, textOf(i.Content))
		case *v1.FunctionCall:
			args := normalizeJSON([]byte(cmp.Or(i.Arguments, "{}")), nil)
			r.calls = append(r.calls, jsonText([]string{i.Name, string(args)}))
		case *v1.Reasoning:
			text := i.Content
			for _, s := range i.Summary {
				text += s.Text
			}
			r.reasoning = append(r.reasoning, text)
		}
	}
	return r
}

func textOf(parts []v1.Part) string {
	var text strings.Builder
	for _, part := range parts {
		switch p := part.(type) {
		case *v1.OutputTextPart:
			text.WriteString(p.Text)
		case *v1.TextPart:
			text.WriteString(p.Text)
		default:
			text.WriteString(jsonText(p))
		}
	}
	return text.String()
}

func jsonText(v any) string {
	raw, _ := json.Marshal(v) // strings and canonical parts always encode
	return string(raw)
}

// take removes what items say from r and reports whether all of it was there. One message can hold several items of a reply, and a client may leave some out.
func (r *replyTexts) take(items []v1.Item) bool {
	for _, item := range items {
		if !isModelItem(item) {
			return false
		}
	}
	sent, left := replyTextsOf(items), *r
	if !takeRun(&left.messages, sent.messages) || !takeRun(&left.reasoning, sent.reasoning) || !takeRun(&left.calls, sent.calls) {
		return false
	}
	*r = left
	return true
}

// takeRun drops from left everything up to the end of the first run of entries that joined read like sent joined. It reports false when there is none.
func takeRun(left *[]string, sent []string) bool {
	if len(sent) == 0 {
		return true
	}
	for start := range *left {
		rest := strings.Join(sent, "")
		for end, text := range (*left)[start:] {
			var ok bool
			if rest, ok = strings.CutPrefix(rest, text); !ok {
				break
			}
			if rest == "" {
				*left = (*left)[start+end+1:]
				return true
			}
		}
	}
	return false
}

type messageDigest [sha256.Size]byte

// messageDigests maps the digest of a message's bytes in a shape to that of the message they spell, since a session repeats its messages in every request.
type messageDigests map[spelledMessage]messageDigest

type spelledMessage struct {
	shape adapters.Name
	raw   messageDigest
}

func (d messageDigests) of(spec *adapter.Spec, message json.RawMessage) messageDigest {
	spelled := spelledMessage{shape: spec.Name, raw: sha256.Sum256(message)}
	value, ok := d[spelled]
	if !ok {
		value = sha256.Sum256(normalizeJSON(message, spec.ComparableMessage))
		d[spelled] = value
	}
	return value
}

// normalizeJSON spells a JSON value in one way, whatever its spacing and the order of its members, after edit has changed it; what is not JSON stays as it is. Numbers keep their digits, so two large ones never become equal.
func normalizeJSON(raw []byte, edit func(any) any) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return raw
	}
	if edit != nil {
		v = edit(v)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}
