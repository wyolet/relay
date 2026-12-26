package control

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/usage"
)

// Values of sessionTurn.Content.
const (
	contentAvailable   = "available"
	contentNotCaptured = "not_captured"
	contentTruncated   = "truncated"
	contentUnreadable  = "unreadable"
	contentNoAccess    = "no_access"
	contentUnsupported = "unsupported"
)

// sessionTurn is one request of a session with its captured messages and the answer to it.
type sessionTurn struct {
	RequestID       string            `json:"request_id"                 doc:"Id of the turn's request."`
	Timestamp       time.Time         `json:"ts"                         doc:"When the request started. Turns are in this order."`
	Status          int               `json:"status"                     doc:"HTTP status the caller received; 0 for a request that failed before any upstream answered."`
	Model           string            `json:"model,omitempty"            doc:"Slug of the model; absent when the request was refused before one was resolved."`
	ResponseID      string            `json:"response_id,omitempty"      doc:"Id of the response the caller received."`
	LastMessageID   string            `json:"last_message_id,omitempty"  doc:"Id of the response the caller said this request continues from. It need not be in the session."`
	Seq             *int64            `json:"seq,omitempty"              doc:"The caller's own number for the request. It does not order the turns."`
	BaseRequestID   string            `json:"base_request_id,omitempty"  doc:"Request id of the earlier turn messages leaves out the common beginning with: the one that received the response last_message_id names, in any session of the account, when the caller may read it and its messages were captured, else the one of the 20 turns before it with the longest common beginning. Absent when there is none and messages holds all the request has."`
	Content         string            `json:"content"                    enum:"available,not_captured,truncated,unreadable,no_access,unsupported" doc:"Whether the request's messages could be read, or why not: not_captured (no body is stored: capture was off, or the body was dropped, erased or has expired), truncated (the stored request is incomplete), unreadable (a body is stored but cannot be read back or understood), no_access (the caller may read the session's usage but not its logs), unsupported (the payload-logging backend cannot return messages; ClickHouse can)."`
	Shape           string            `json:"shape,omitempty"            doc:"Wire shape of messages: the one the client sent, such as canonical, openai, openai_responses or anthropic."`
	Messages        []json.RawMessage `json:"messages,omitzero"          doc:"The messages that are new in this turn, as the client sent them: those after the beginning the request's list has in common with that of base_request_id, without the reply of that turn the client sent back. Cache marks, and text sent as a string or as a single text block, make no difference. A request that continues from messages the provider holds, such as one with previous_response_id, has no base and is returned whole. The system prompt is left out, also where it is a system or developer message at the head of the list. An input sent as one string is one entry. Present when content is available."`
	Reply           []json.RawMessage `json:"reply,omitzero"             doc:"The answer as canonical items, also when it was streamed; empty when the request got none. A call of a tool the provider runs itself, and its result, are not in it, nor is a call of the wait tool Relay declared to Claude for the caller. Present when content is available, and beside another content when the stored answer could be read."`
	ReplyIncomplete bool              `json:"reply_incomplete,omitempty" doc:"The stored answer is not whole: it was cut at the capture size cap, broke off, or a part of it cannot be read. reply holds what could be read."`
}

func turnOf(ev usagelog.Event) sessionTurn {
	return sessionTurn{
		RequestID:     ev.RequestID,
		Timestamp:     ev.Timestamp,
		Status:        ev.Status,
		Model:         ev.Model,
		ResponseID:    ev.ResponseID,
		LastMessageID: ev.LastMessageID,
		Seq:           ev.Seq,
		Shape:         ev.RequestShape,
		Content:       contentNotCaptured,
	}
}

// baseWindow is how many turns before a turn are looked through for its base.
const baseWindow = 20

// turnPage is a page of one session's turns and the query that found it, which holds the reader's usage scope.
type turnPage struct {
	accountID, sessionID string
	query                usagelog.EventQuery
	events               []usagelog.Event
}

// readTurns returns the turns of a page with the messages logs lets the caller read. It reads the bodies of the page, of the baseWindow turns before it and of one turn for each last_message_id on it.
func readTurns(ctx context.Context, d Deps, logs readScope, page turnPage) ([]sessionTurn, error) {
	turns := make([]sessionTurn, len(page.events))
	if len(turns) == 0 {
		return turns, nil
	}
	var earlier []usagelog.Event
	if !page.query.CursorTS.IsZero() {
		var err error
		if earlier, err = usage.ReadTurnsBefore(ctx, d.UsageReader, page.accountID, page.sessionID, page.query, page.events[0], baseWindow); err != nil {
			return nil, err
		}
	}
	named, err := namedTurns(ctx, d.UsageReader, logs, page)
	if err != nil {
		return nil, err
	}

	inOrder := slices.Concat(earlier, page.events)
	bodies := map[string]usagelog.Event{}
	for _, ev := range slices.Concat(inOrder, slices.Collect(maps.Values(named))) {
		if logs.allows(ev) {
			bodies[ev.RequestID] = ev
		}
	}
	stored, err := storedBodies(ctx, d.PayloadReader, slices.Sorted(maps.Keys(bodies)))
	unsupported := errors.Is(err, payloadlog.ErrBatchUnsupported)
	if err != nil && !unsupported {
		return nil, err
	}

	// captured holds the turns a body is stored for that the caller may read.
	captured := map[string]*capturedTurn{}
	digests := messageDigests{}
	for id, ev := range bodies {
		if found, ok := stored[id]; ok && payloadBelongsTo(found.Record, ev, logs) {
			captured[id] = readCapturedTurn(d.Adapters, digests, ev, found)
		}
	}
	for i, ev := range page.events {
		t := &turns[i]
		*t = turnOf(ev)
		c := captured[ev.RequestID]
		switch {
		case !logs.allows(ev):
			t.Content = contentNoAccess
		case unsupported:
			t.Content = contentUnsupported
		case c != nil:
			at := len(earlier) + i
			var before []*capturedTurn
			for _, prev := range inOrder[max(0, at-baseWindow):at] {
				before = append(before, captured[prev.RequestID])
			}
			t.addContent(c, captured[named[ev.RequestID].RequestID], before)
		}
	}
	return turns, nil
}

// namedTurns returns, by the request id of each turn of the page with a last_message_id, the turn that received that response: the newest one that started before it, when a provider repeated the id. A turn whose messages the caller may not read, or that never held any, is not returned.
func namedTurns(ctx context.Context, r usagelog.Reader, logs readScope, page turnPage) (map[string]usagelog.Event, error) {
	var ids []string
	var last usagelog.Event
	for _, ev := range page.events {
		if ev.LastMessageID != "" && logs.allows(ev) {
			ids, last = append(ids, ev.LastMessageID), ev
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.Sort(ids)
	answered, err := usage.ReadTurnsAnswered(ctx, r, page.accountID, page.query, last, slices.Compact(ids))
	if err != nil {
		return nil, err
	}
	named := map[string]usagelog.Event{}
	for _, ev := range page.events {
		if ev.LastMessageID == "" {
			continue
		}
		at := slices.IndexFunc(answered, func(a usagelog.Event) bool {
			startedBefore := cmp.Or(a.Timestamp.Compare(ev.Timestamp), cmp.Compare(a.RequestID, ev.RequestID)) < 0
			return a.ResponseID == ev.LastMessageID && startedBefore && a.RequestShape != "" && logs.allows(a)
		})
		if at >= 0 {
			named[ev.RequestID] = answered[at]
		}
	}
	return named, nil
}

func storedBodies(ctx context.Context, r payloadlog.Reader, requestIDs []string) (map[string]payloadlog.BatchResult, error) {
	if len(requestIDs) == 0 {
		return nil, nil
	}
	batch, ok := r.(payloadlog.BatchReader)
	if !ok {
		return nil, payloadlog.ErrBatchUnsupported
	}
	return batch.GetBatch(ctx, requestIDs)
}

// addContent fills in what c holds. named is the turn c's last_message_id names and before are the turns before it, the oldest first; nil stands for one that cannot be read.
func (t *sessionTurn) addContent(c, named *capturedTurn, before []*capturedTurn) {
	t.Content = c.content
	t.addReply(c)
	if c.content != contentAvailable {
		return
	}
	var base *capturedTurn
	base, t.Messages = c.newMessages(named, before)
	if base != nil {
		t.BaseRequestID = base.event.RequestID
	}
	if t.Reply == nil {
		t.Reply = []json.RawMessage{}
	}
}

func (t *sessionTurn) addReply(c *capturedTurn) {
	reply := c.reply()
	if !reply.decodable {
		return
	}
	complete := reply.complete
	for _, item := range reply.items {
		raw, err := json.Marshal(item)
		if err != nil {
			complete = false
			continue
		}
		t.Reply = append(t.Reply, raw)
	}
	answered := c.event.Status > 0 && c.event.Status < 400
	t.ReplyIncomplete = (answered || len(reply.items) > 0) && (!complete || c.record.ResponseTruncated)
}

// capturedRequest is the conversation in a request body, each message as sent.
type capturedRequest struct {
	messages []json.RawMessage
	// continuesStored is true when the request names messages the provider holds and sends only those after them.
	continuesStored bool
}

// requestOf reads a request body in spec's shape. A request without the messages member holds none.
func requestOf(spec *adapter.Spec, body []byte) (capturedRequest, error) {
	if spec == nil {
		return capturedRequest{}, errors.New("unknown request shape")
	}
	keys := spec.RequestKeys()
	if keys.Messages == "" {
		return capturedRequest{}, fmt.Errorf("requests of shape %s hold no messages", spec.Name)
	}
	// The messages are most of the body, so it is read in one pass. What json.Unmarshal accepts is accepted here too.
	dec := jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	open, err := dec.ReadToken()
	switch {
	case err != nil:
		return capturedRequest{}, err
	case open.Kind() != '{' && open.Kind() != 'n':
		return capturedRequest{}, errors.New("not a JSON object")
	}
	messages, continued := []json.RawMessage{}, map[string]bool{}
	for open.Kind() == '{' && dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return capturedRequest{}, err
		}
		switch key := name.String(); key {
		case keys.Messages:
			messages, err = readMessages(dec)
		case keys.PreviousResponse, keys.StoredConversation:
			var value jsontext.Value
			value, err = dec.ReadValue()
			continued[key] = key != "" && isSet(json.RawMessage(value))
		default:
			err = dec.SkipValue()
		}
		if err != nil {
			return capturedRequest{}, err
		}
	}
	if open.Kind() == '{' {
		if _, err := dec.ReadToken(); err != nil {
			return capturedRequest{}, err
		}
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return capturedRequest{}, errors.New("more than one JSON value")
	}
	if messages == nil {
		return capturedRequest{}, fmt.Errorf("%s holds no list", keys.Messages)
	}
	return capturedRequest{messages: messages, continuesStored: continued[keys.PreviousResponse] || continued[keys.StoredConversation]}, nil
}

// readMessages reads the messages member dec is at: the entries of a list, a string as one entry, none for null, and nil for any other value.
func readMessages(dec *jsontext.Decoder) ([]json.RawMessage, error) {
	messages := []json.RawMessage{}
	if dec.PeekKind() != '[' {
		value, err := dec.ReadValue()
		switch {
		case err != nil:
			return nil, err
		case value.Kind() == '"':
			return append(messages, json.RawMessage(value.Clone())), nil
		case value.Kind() == 'n':
			return messages, nil
		}
		return nil, nil
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	for dec.PeekKind() != ']' {
		message, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		messages = append(messages, json.RawMessage(message.Clone()))
	}
	_, err := dec.ReadToken()
	return messages, err
}

func isSet(member json.RawMessage) bool {
	return len(member) > 0 && string(member) != "null" && string(member) != `""`
}
