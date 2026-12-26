package control

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	v1 "github.com/wyolet/relay/sdk/v1"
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
	Content         string            `json:"content"                    enum:"available,not_captured,truncated,unreadable,no_access,unsupported" doc:"Whether messages holds the request's messages, or why it does not: not_captured (no body is stored: capture was off, or the body was dropped, erased or has expired), truncated (the stored request is incomplete), unreadable (a body is stored but cannot be read back or understood), no_access (the caller may read the session's usage but not its logs), unsupported (the payload-logging backend cannot return messages; ClickHouse can)."`
	Shape           string            `json:"shape,omitempty"            doc:"Wire shape of messages: the one the client sent, such as canonical, openai, openai_responses or anthropic."`
	Messages        []json.RawMessage `json:"messages,omitzero"          doc:"The request's message list as the client sent it; an input sent as one string is one entry. Present when content is available."`
	Reply           []json.RawMessage `json:"reply,omitzero"             doc:"The answer as canonical items, also when it was streamed; empty when the request got none. Present when content is available, and beside another content when the stored answer could be read."`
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

// readTurns returns the turns of events with the messages logs lets the caller read. It reads the bodies of these events alone.
func readTurns(ctx context.Context, d Deps, logs readScope, events []usagelog.Event) ([]sessionTurn, error) {
	turns := make([]sessionTurn, len(events))
	var readable []string
	for i, ev := range events {
		turns[i] = turnOf(ev)
		if logs.allows(ev) {
			readable = append(readable, ev.RequestID)
		} else {
			turns[i].Content = contentNoAccess
		}
	}
	stored, err := storedBodies(ctx, d.PayloadReader, readable)
	unsupported := errors.Is(err, payloadlog.ErrBatchUnsupported)
	if err != nil && !unsupported {
		return nil, err
	}
	for i, ev := range events {
		t := &turns[i]
		if t.Content == contentNoAccess {
			continue
		}
		if unsupported {
			t.Content = contentUnsupported
			continue
		}
		if found, ok := stored[ev.RequestID]; ok && payloadBelongsTo(found.Record, ev, logs) {
			t.addContent(d.Adapters, ev, found)
		}
	}
	return turns, nil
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

func (t *sessionTurn) addContent(specs *adapter.Registry, ev usagelog.Event, stored payloadlog.BatchResult) {
	t.addReply(specs, ev, stored.Record)
	switch {
	case stored.Err != nil:
		t.Content = contentUnreadable
	case stored.Record.RequestTruncated:
		t.Content = contentTruncated
	case len(stored.Record.RequestBody) == 0:
		t.Content = contentNotCaptured
	default:
		messages, err := messagesOf(specs.Spec(adapters.Name(ev.RequestShape)), stored.Record.RequestBody)
		if err != nil {
			t.Content = contentUnreadable
			return
		}
		t.Content, t.Messages = contentAvailable, messages
		if t.Reply == nil {
			t.Reply = []json.RawMessage{}
		}
	}
}

func (t *sessionTurn) addReply(specs *adapter.Registry, ev usagelog.Event, rec payloadlog.Record) {
	// The answer is stored as the upstream sent it.
	spec := specs.Spec(adapters.Name(cmp.Or(ev.Extras[usagelog.ExtrasKeyResponseShape], ev.RequestShape)))
	if spec == nil || spec.Translator == nil {
		return
	}
	items, complete := v1.ExtractOutput(spec.Translator, rec.ResponseBody)
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			complete = false
			continue
		}
		t.Reply = append(t.Reply, raw)
	}
	answered := ev.Status > 0 && ev.Status < 400
	t.ReplyIncomplete = (answered || len(items) > 0) && (!complete || rec.ResponseTruncated)
}

// messagesOf returns the message list of a request body in spec's shape, each message as sent. A request without the member holds none.
func messagesOf(spec *adapter.Spec, body []byte) ([]json.RawMessage, error) {
	if spec == nil {
		return nil, errors.New("unknown request shape")
	}
	member := spec.RequestKeys().Messages
	if member == "" {
		return nil, fmt.Errorf("requests of shape %s hold no messages", spec.Name)
	}
	var request map[string]json.RawMessage
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	raw := request[member]
	if len(raw) > 0 && raw[0] == '"' {
		return []json.RawMessage{raw}, nil
	}
	messages := []json.RawMessage{}
	if len(raw) == 0 || string(raw) == "null" {
		return messages, nil
	}
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, fmt.Errorf("%s: %w", member, err)
	}
	return messages, nil
}
