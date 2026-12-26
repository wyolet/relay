package openai

import (
	"cmp"
	"encoding/json"
	"fmt"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// itemDoneFrames renders the Responses closing events (text/arguments done,
// content-part done, output_item.done) for one canonical item.completed event.
// It renders nothing for an item this stream never started: its item.started
// was already rejected, so there is no opened item to close.
func (s *canonicalToResponsesStream) itemDoneFrames(data []byte) ([]ResponsesSSEFrame, error) {
	// Two-phase parse: extract item_id and index from a flat struct first
	// (the Item field is a v1.Item interface that json.Unmarshal cannot
	// populate without a custom dispatcher — the full item is not needed
	// because per-stream state in s.outputItems already holds type + buffers).
	var evHeader struct {
		ItemID string          `json:"item_id"`
		Index  int             `json:"index"`
		Item   json.RawMessage `json:"item"`
	}
	if err := json.Unmarshal(data, &evHeader); err != nil {
		return nil, fmt.Errorf("responses from_canonical stream: item.completed: %w", err)
	}
	st, ok := s.outputItems[evHeader.ItemID]
	if !ok {
		return nil, nil
	}
	itemID := evHeader.ItemID
	// The completed item's status is passed through as is: an item cut short stays incomplete, and one the source sent without a status gets none.
	var done struct {
		Status       ResponsesStatus `json:"status"`
		Content      string          `json:"content"`
		ProviderData json.RawMessage `json:"provider_data"`
	}
	if len(evHeader.Item) > 0 {
		_ = json.Unmarshal(evHeader.Item, &done)
	}

	var frames []ResponsesSSEFrame
	var item ResponsesItem

	switch st.itemType {
	case v1.ItemTypeMessage:
		text := string(st.textBuf)
		finalPart := &ResponsesOutputTextPart{Text: text}
		frames = append(frames, responsesFrame(ResponsesEventOutputTextDone, ResponsesOutputTextDoneEvent{
			ItemID:       itemID,
			OutputIndex:  st.outputIndex,
			ContentIndex: 0,
			Text:         text,
		}))
		frames = append(frames, responsesFrame(ResponsesEventContentPartDone, ResponsesContentPartDoneEvent{
			ItemID:       itemID,
			OutputIndex:  st.outputIndex,
			ContentIndex: 0,
			Part:         finalPart,
		}))
		item = &ResponsesMessage{
			ID:      itemID,
			Role:    ResponsesRoleAssistant,
			Status:  done.Status,
			Phase:   responsesPhaseFrom(done.ProviderData),
			Content: []ResponsesPart{finalPart},
		}

	case v1.ItemTypeFunctionCall:
		// R-3: patch callID and name from the completed item payload if available,
		// falling back to per-stream state populated from item.started.
		callID := st.callID
		name := st.name
		args := string(st.argsBuf)
		var fcProbe struct {
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}
		if len(evHeader.Item) > 0 && json.Unmarshal(evHeader.Item, &fcProbe) == nil {
			callID = cmp.Or(fcProbe.CallID, callID)
			name = cmp.Or(fcProbe.Name, name)
			args = cmp.Or(fcProbe.Arguments, args)
		}
		if st.custom {
			input := responsesCustomToolInput(args)
			frames = append(frames, responsesFrame(ResponsesEventCustomToolCallInputDelta, ResponsesCustomToolCallInputDeltaEvent{
				ItemID:      itemID,
				OutputIndex: st.outputIndex,
				Delta:       input,
			}))
			frames = append(frames, responsesFrame(ResponsesEventCustomToolCallInputDone, ResponsesCustomToolCallInputDoneEvent{
				ItemID:      itemID,
				OutputIndex: st.outputIndex,
				Input:       input,
			}))
			item = &ResponsesCustomToolCall{
				ID:     itemID,
				CallID: callID,
				Name:   name,
				Input:  input,
				Status: done.Status,
			}
			break
		}
		frames = append(frames, responsesFrame(ResponsesEventFunctionCallArgumentsDone, ResponsesFunctionCallArgumentsDoneEvent{
			ItemID:      itemID,
			OutputIndex: st.outputIndex,
			CallID:      callID,
			Arguments:   args,
		}))
		item = &ResponsesFunctionCall{
			ID:        itemID,
			CallID:    callID,
			Name:      name,
			Arguments: args,
			Status:    done.Status,
		}

	case v1.ItemTypeReasoning:
		text := string(st.textBuf)
		frames = append(frames, responsesFrame(ResponsesEventReasoningTextDone, ResponsesReasoningTextDoneEvent{
			ItemID:       itemID,
			OutputIndex:  st.outputIndex,
			ContentIndex: 0,
			Text:         text,
		}))
		finalR := &ResponsesReasoning{
			ID:      itemID,
			Status:  done.Status,
			Summary: []ResponsesSummaryText{{Text: text}},
		}
		if done.Content != "" {
			finalR.Content = []ResponsesReasoningText{{Text: done.Content}}
		}
		// Same-vendor round trip: encrypted_content rides provider_data, as in responsesItemFromCanonical.
		var pd struct {
			EncryptedContent string `json:"encrypted_content"`
		}
		if json.Unmarshal(done.ProviderData, &pd) == nil {
			finalR.EncryptedContent = pd.EncryptedContent
		}
		item = finalR
	default:
		return nil, nil
	}
	frames = append(frames, responsesFrame(ResponsesEventOutputItemDone, ResponsesOutputItemDoneEvent{OutputIndex: st.outputIndex, Item: item}))
	s.closedItems = append(s.closedItems, item)

	return frames, nil
}
