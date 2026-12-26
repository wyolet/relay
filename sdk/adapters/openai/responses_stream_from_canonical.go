package openai

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// NewFromCanonicalStream returns a stateful per-stream function that converts
// one canonical SSE chunk into one or more Responses SSE chunks.
func (ResponsesTranslator) NewFromCanonicalStream() func(chunk []byte) ([]byte, error) {
	s := &canonicalToResponsesStream{}
	return s.translate
}

// NewFromCanonicalStreamFor is NewFromCanonicalStream seeded with the request (v1.RequestAwareStream): a call of a tool the caller defined as `custom` must stream back as a custom_tool_call, and canonical marks no such difference — only the request's tool definitions do.
func (ResponsesTranslator) NewFromCanonicalStreamFor(req *v1.Request) func(chunk []byte) ([]byte, error) {
	s := &canonicalToResponsesStream{custom: newResponsesCustomLowering(req)}
	return s.translate
}

// canonicalToResponsesStream converts canonical SSE frames to Responses SSE frames.
// This is the "from canonical" direction: used when serving Responses inbound callers
// whose upstream was translated through canonical.
type canonicalToResponsesStream struct {
	responseID  string
	model       string
	created     int64
	outputItems map[string]responsesStreamItem // itemID → state
	closedItems []ResponsesItem
	seq         int // next sequence_number; per-stream state, never on the Translator (rule 6)
	custom      *responsesCustomLowering
	terminated  bool // a terminal response.* event was written
}

type responsesStreamItem struct {
	itemType    v1.ItemType
	outputIndex int
	textBuf     []byte
	argsBuf     []byte
	callID      string
	name        string
	custom      bool // this call's tool was defined as `custom` on the request
}

func (s *canonicalToResponsesStream) translate(chunk []byte) ([]byte, error) {
	event, data, ok := v1.ParseSSEChunk(chunk)
	if !ok {
		return nil, nil
	}

	if s.outputItems == nil {
		s.outputItems = make(map[string]responsesStreamItem)
	}

	var frames []ResponsesSSEFrame

	switch event {
	case v1.EventGenerationCreated:
		var ev v1.GenerationCreatedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("responses from_canonical stream: generation.created: %w", err)
		}
		s.responseID = ev.ID
		s.model = ev.Model
		s.created = time.Now().Unix()

		stub := &ResponsesResponse{
			ID:        s.responseID,
			Object:    "response",
			CreatedAt: s.created,
			Model:     s.model,
			Status:    ResponsesStatusInProgress,
			Output:    []ResponsesItem{},
		}
		frames = append(frames, responsesFrame(ResponsesEventCreated, ResponsesCreatedEvent{Response: stub}))
		frames = append(frames, responsesFrame(ResponsesEventInProgress, ResponsesInProgressEvent{Response: stub}))

	case v1.EventItemStarted:
		var ev v1.ItemStartedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("responses from_canonical stream: item.started: %w", err)
		}
		// R-3: capture name and call id from item.started so function call events carry them; the item id stands in only for a producer that sends no call id.
		// Custom-ness is decided here, from the name alone, and kept for the item's whole lifecycle: added and done must describe the same item type, and an upstream that omits the name at item.started leaves nothing else to match on.
		st := responsesStreamItem{
			itemType:    ev.ItemType,
			outputIndex: ev.Index,
			name:        ev.Name,
			callID:      cmp.Or(ev.CallID, ev.ItemID),
			custom:      ev.ItemType == v1.ItemTypeFunctionCall && s.custom.isCustomName(ev.Name),
		}
		s.outputItems[ev.ItemID] = st
		var item ResponsesItem
		switch ev.ItemType {
		case v1.ItemTypeMessage:
			item = &ResponsesMessage{
				ID:     ev.ItemID,
				Role:   ResponsesRoleAssistant,
				Status: ResponsesStatusInProgress,
				Phase:  responsesPhaseFrom(ev.ProviderData),
			}
		case v1.ItemTypeFunctionCall:
			item = &ResponsesFunctionCall{
				ID:     ev.ItemID,
				CallID: ev.CallID,
				Name:   ev.Name,
				Status: ResponsesStatusInProgress,
			}
			if st.custom {
				item = &ResponsesCustomToolCall{
					ID:     ev.ItemID,
					CallID: ev.CallID,
					Name:   ev.Name,
					Status: ResponsesStatusInProgress,
				}
			}
		case v1.ItemTypeReasoning:
			item = &ResponsesReasoning{
				ID:     ev.ItemID,
				Status: ResponsesStatusInProgress,
			}
		default:
			return nil, nil
		}
		frames = append(frames, responsesFrame(ResponsesEventOutputItemAdded, ResponsesItemAddedEvent{OutputIndex: ev.Index, Item: item}))
		if ev.ItemType == v1.ItemTypeMessage {
			frames = append(frames, responsesFrame(ResponsesEventContentPartAdded, ResponsesContentPartAddedEvent{
				ItemID:       ev.ItemID,
				OutputIndex:  ev.Index,
				ContentIndex: 0,
				Part:         &ResponsesOutputTextPart{Text: ""},
			}))
		}

	case v1.EventItemDelta:
		var ev v1.ItemDeltaEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("responses from_canonical stream: item.delta: %w", err)
		}
		st, ok := s.outputItems[ev.ItemID]
		if !ok {
			return nil, nil
		}
		switch ev.Kind {
		case v1.DeltaKindText, v1.DeltaKindReasoning:
			st.textBuf = append(st.textBuf, ev.Delta...)
			s.outputItems[ev.ItemID] = st
			event := ResponsesEventOutputTextDelta
			if ev.Kind == v1.DeltaKindReasoning {
				event = ResponsesEventReasoningTextDelta
			}
			frames = append(frames, responsesFrame(event, ResponsesOutputTextDeltaEvent{
				ItemID:       ev.ItemID,
				OutputIndex:  st.outputIndex,
				ContentIndex: 0,
				Delta:        ev.Delta,
			}))

		case v1.DeltaKindArguments:
			st.argsBuf = append(st.argsBuf, ev.Delta...)
			s.outputItems[ev.ItemID] = st
			if st.custom {
				// A custom tool's input is the freeform string inside the JSON arguments, which only becomes readable once the object closes — so the whole input ships as one delta from itemDoneFrames.
				break
			}
			frames = append(frames, responsesFrame(ResponsesEventFunctionCallArgumentsDelta, ResponsesFunctionCallArgumentsDeltaEvent{
				ItemID:      ev.ItemID,
				OutputIndex: st.outputIndex,
				CallID:      st.callID,
				Delta:       ev.Delta,
			}))

		}

	case v1.EventItemCompleted:
		doneFrames, err := s.itemDoneFrames(data)
		if err != nil {
			return nil, err
		}
		frames = doneFrames

	case v1.EventGenerationCompleted:
		var ev v1.GenerationCompletedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("responses from_canonical stream: generation.completed: %w", err)
		}

		finalResp := s.terminalResponse()
		finalResp.ServiceTier = ev.ServiceTier
		finalResp.Status, finalResp.IncompleteDetails = canonicalResponsesStatus(ev.Status, ev.FinishReason, ev.IncompleteDetails)
		// The refusal text already streamed as output_text deltas; the terminal
		// response is the one place left to type it as a refusal.
		if ev.FinishReason == v1.FinishReasonRefusal {
			responsesMarkRefusal(finalResp.Output)
		}
		if ev.Usage != nil {
			finalResp.Usage = canonicalUsageToResponses(ev.Usage)
		}

		var finalEvent string
		switch finalResp.Status {
		case ResponsesStatusIncomplete:
			finalEvent = ResponsesEventIncomplete
		case ResponsesStatusFailed:
			finalEvent = ResponsesEventFailed
		default:
			finalEvent = ResponsesEventCompleted
		}
		frames = append(frames, responsesFrame(finalEvent, ResponsesCompletedEvent{Response: finalResp}))
		s.terminated = true

	case v1.EventError:
		var ev v1.ErrorEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("responses from_canonical stream: error event: %w", err)
		}
		// A canonical error ends the generation, and Responses ends a failed one with response.failed; only an error after that terminal is left as a bare error event.
		if !s.terminated {
			failedResp := s.terminalResponse()
			failedResp.Status = ResponsesStatusFailed
			failedResp.Error = &ResponsesError{Code: ev.Code, Message: ev.Message}
			frames = append(frames, responsesFrame(ResponsesEventFailed, ResponsesFailedEvent{Response: failedResp}))
			s.terminated = true
			break
		}
		frames = append(frames, responsesFrame(ResponsesEventError, ResponsesErrorEvent{Code: ev.Code, Message: ev.Message}))
	}

	return s.marshalFrames(frames), nil
}

// terminalResponse is the response object a terminal event carries, holding every item closed so far.
func (s *canonicalToResponsesStream) terminalResponse() *ResponsesResponse {
	return &ResponsesResponse{
		ID:        s.responseID,
		Object:    "response",
		CreatedAt: s.created,
		Model:     s.model,
		Output:    append([]ResponsesItem{}, s.closedItems...),
	}
}

// marshalFrames stamps the stream envelope onto each frame and serializes them to wire bytes.
func (s *canonicalToResponsesStream) marshalFrames(frames []ResponsesSSEFrame) []byte {
	var buf []byte
	for _, f := range frames {
		f.Data = s.stampEnvelope(f.Event, f.Data)
		if buf == nil {
			buf = f.Bytes()
		} else {
			buf = append(buf, f.Bytes()...)
		}
	}
	return buf
}

// stampEnvelope prefixes the two fields every Responses event carries: "type", which repeats the event: line because clients dispatch on the JSON and not the SSE field, and "sequence_number", a per-stream counter from 0 that lets a consumer order events and spot a gap.
//
// Prefixing rather than re-marshaling keeps the rest of the payload byte-identical to what the event structs produced.
func (s *canonicalToResponsesStream) stampEnvelope(event string, data []byte) []byte {
	body := bytes.TrimSpace(data)
	if len(body) < 2 || body[0] != '{' || body[len(body)-1] != '}' {
		return data
	}
	head := fmt.Sprintf(`{"type":%q,"sequence_number":%d`, event, s.seq)
	s.seq++
	if len(body) == 2 { // "{}" — nothing to join onto
		return []byte(head + "}")
	}
	out := make([]byte, 0, len(head)+len(body))
	out = append(out, head...)
	out = append(out, ',')
	return append(out, body[1:]...)
}

func responsesFrame(event string, payload any) ResponsesSSEFrame {
	data, _ := json.Marshal(payload)
	return ResponsesSSEFrame{Event: event, Data: data}
}
