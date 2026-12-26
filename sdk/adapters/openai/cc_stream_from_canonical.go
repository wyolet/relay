package openai

import (
	"encoding/json"
	"fmt"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// NewFromCanonicalStream returns a stateful per-stream function that converts
// one canonical SSE chunk into one or more CC chat.completion.chunk SSE frames.
// This path is live whenever an inbound /v1/chat/completions caller is routed to
// a non-OpenAI upstream (e.g. Anthropic) — the pipeline composes
// anthropic.NewToCanonicalStream → this function.
func (CCTranslator) NewFromCanonicalStream() func(chunk []byte) ([]byte, error) {
	s := &canonicalToCCStream{}
	return s.translate
}

// --- helpers ---

// canonicalToCCStream converts canonical SSE frames to OpenAI chat.completion.chunk
// SSE frames. Used by NewFromCanonicalStream when a CC inbound caller is served by
// a non-CC upstream (e.g. Anthropic → canonical → CC).
type canonicalToCCStream struct {
	responseID string
	model      string
	created    int64
	toolItems  map[string]ccFromCanonicalToolItem // itemID → per-item state
}

type ccFromCanonicalToolItem struct {
	index  int // sequential index within this response's tool_calls array
	callID string
	name   string
}

func (s *canonicalToCCStream) translate(chunk []byte) ([]byte, error) {
	event, data, ok := v1.ParseSSEChunk(chunk)
	if !ok {
		return nil, nil
	}

	if s.toolItems == nil {
		s.toolItems = make(map[string]ccFromCanonicalToolItem)
	}

	var out []byte

	switch event {
	case v1.EventGenerationCreated:
		var ev v1.GenerationCreatedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("cc from_canonical stream: created: %w", err)
		}
		s.responseID = ev.ID
		s.model = ev.Model
		if s.created == 0 {
			s.created = time.Now().Unix()
		}
		// Role-bearing first chunk; no content yet.
		role := "assistant"
		b, _ := json.Marshal(ChatStreamChunk{
			ID:      s.responseID,
			Object:  "chat.completion.chunk",
			Created: s.created,
			Model:   s.model,
			Choices: []StreamChoice{{
				Index:        0,
				Delta:        StreamDelta{Role: role},
				FinishReason: nil,
			}},
		})
		out = append(out, ccSSEDataFrame(b)...)

	case v1.EventItemStarted:
		var ev v1.ItemStartedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("cc from_canonical stream: item.started: %w", err)
		}
		if ev.ItemType == v1.ItemTypeFunctionCall {
			idx := len(s.toolItems)
			// Emit the id+name header chunk for this tool call immediately:
			// CC streaming convention is id+type+name on the first chunk, then
			// arguments-only deltas follow.
			callID := ev.CallID
			if callID == "" {
				callID = ev.ItemID
			}
			s.toolItems[ev.ItemID] = ccFromCanonicalToolItem{index: idx, callID: callID, name: ev.Name}
			b, _ := json.Marshal(ChatStreamChunk{
				ID:      s.responseID,
				Object:  "chat.completion.chunk",
				Created: s.created,
				Model:   s.model,
				Choices: []StreamChoice{{
					Index: 0,
					Delta: StreamDelta{
						ToolCalls: []ToolCallChunk{{
							Index: idx,
							ID:    callID,
							Type:  "function",
							Function: &ToolCallFunctionChunk{
								Name: ev.Name,
							},
						}},
					},
					FinishReason: nil,
				}},
			})
			out = append(out, ccSSEDataFrame(b)...)
		}

	case v1.EventItemDelta:
		var ev v1.ItemDeltaEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("cc from_canonical stream: item.delta: %w", err)
		}
		switch ev.Kind {
		case v1.DeltaKindText:
			b, _ := json.Marshal(ChatStreamChunk{
				ID:      s.responseID,
				Object:  "chat.completion.chunk",
				Created: s.created,
				Model:   s.model,
				Choices: []StreamChoice{{
					Index:        0,
					Delta:        StreamDelta{Content: &ev.Delta},
					FinishReason: nil,
				}},
			})
			out = append(out, ccSSEDataFrame(b)...)

		case v1.DeltaKindArguments:
			ti, ok := s.toolItems[ev.ItemID]
			if !ok {
				break
			}
			b, _ := json.Marshal(ChatStreamChunk{
				ID:      s.responseID,
				Object:  "chat.completion.chunk",
				Created: s.created,
				Model:   s.model,
				Choices: []StreamChoice{{
					Index: 0,
					Delta: StreamDelta{
						ToolCalls: []ToolCallChunk{{
							Index:    ti.index,
							Function: &ToolCallFunctionChunk{Arguments: ev.Delta},
						}},
					},
					FinishReason: nil,
				}},
			})
			out = append(out, ccSSEDataFrame(b)...)

		case v1.DeltaKindReasoning:
			// Emits the "reasoning_content" field. Unlike the non-stream path,
			// the canonical Reasoning item's provider_data (which records the
			// original Ollama-vs-OpenAI field) only arrives at item.completed —
			// after these deltas have already flushed — so the wire field can't
			// be preserved here without buffering. reasoning_content is the safe
			// default; clients that don't understand it skip it.
			b, _ := ccMarshalReasoningChunk(s.responseID, s.model, s.created, ev.Delta)
			out = append(out, ccSSEDataFrame(b)...)
		}

	case v1.EventItemCompleted:
		// item.completed carries the full assembled item; use it to patch in the
		// real call_id for any tool call whose id we only know now.
		var evHeader struct {
			ItemID string `json:"item_id"`
			Item   struct {
				CallID string `json:"call_id"`
				Name   string `json:"name"`
			} `json:"item"`
		}
		if err := json.Unmarshal(data, &evHeader); err != nil {
			return nil, fmt.Errorf("cc from_canonical stream: item.completed: %w", err)
		}
		if ti, ok := s.toolItems[evHeader.ItemID]; ok {
			if evHeader.Item.CallID != "" && ti.callID != evHeader.Item.CallID {
				ti.callID = evHeader.Item.CallID
				s.toolItems[evHeader.ItemID] = ti
			}
		}

	case v1.EventGenerationCompleted:
		var ev v1.GenerationCompletedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("cc from_canonical stream: generation.completed: %w", err)
		}
		fr := canonicalFinishReasonToCC(ev.FinishReason, ev.IncompleteDetails)
		if ev.FinishReason == "" && (ev.Status == v1.StatusFailed || ev.Status == v1.StatusIncomplete) {
			// canonical: status=failed/incomplete with no finish_reason must not surface
			// as a clean stop (rule 11); content_filter is CC's nearest non-success signal.
			fr = "content_filter"
		}
		finalChunk := ChatStreamChunk{
			ID:          s.responseID,
			Object:      "chat.completion.chunk",
			Created:     s.created,
			Model:       s.model,
			ServiceTier: ev.ServiceTier,
			Choices: []StreamChoice{{
				Index:        0,
				Delta:        StreamDelta{},
				FinishReason: &fr,
			}},
		}
		if len(ev.Usage) > 0 {
			finalChunk.Usage = canonicalUsageToCC(ev.Usage)
		}
		b, _ := json.Marshal(finalChunk)
		out = append(out, ccSSEDataFrame(b)...)
		out = append(out, []byte("data: [DONE]\n\n")...)

	case v1.EventError:
		var ev v1.ErrorEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("cc from_canonical stream: error event: %w", err)
		}
		errBody := map[string]any{
			"error": map[string]string{
				"message": ev.Message,
				"type":    ev.Code,
				"code":    ev.Code,
			},
		}
		b, _ := json.Marshal(errBody)
		out = append(out, ccSSEDataFrame(b)...)
		out = append(out, []byte("data: [DONE]\n\n")...)
	}

	return out, nil
}

// ccSSEDataFrame wraps JSON bytes in a CC SSE data frame (no event: line — CC
// uses bare data: lines, not event: lines).
func ccSSEDataFrame(data []byte) []byte {
	frame := make([]byte, 0, len(data)+8)
	frame = append(frame, []byte("data: ")...)
	frame = append(frame, data...)
	frame = append(frame, '\n', '\n')
	return frame
}

// canonicalFinishReasonToCC maps a streamed canonical FinishReason to a CC
// finish_reason string.
func canonicalFinishReasonToCC(fr v1.FinishReason, inc *v1.IncompleteDetails) string {
	switch fr {
	case v1.FinishReasonStop, v1.FinishReasonWaiting:
		return "stop"
	case v1.FinishReasonLength:
		return "length"
	case v1.FinishReasonToolCalls:
		return "tool_calls"
	case v1.FinishReasonContentFilter:
		return "content_filter"
	case v1.FinishReasonRefusal:
		// The refusal is only known at the terminal event, after its text already
		// went out as content deltas, so delta.refusal is no longer available.
		// "stop" would read as success; content_filter is CC's block signal.
		return "content_filter"
	case v1.FinishReasonOther:
		return ccFinishReasonForOther(inc)
	default:
		return "stop"
	}
}

// ccMarshalReasoningChunk builds a CC chunk carrying a reasoning_content delta.
func ccMarshalReasoningChunk(id, model string, created int64, delta string) ([]byte, error) {
	type reasoningDelta struct {
		ReasoningContent string `json:"reasoning_content"`
	}
	type reasoningChoice struct {
		Index        int            `json:"index"`
		Delta        reasoningDelta `json:"delta"`
		FinishReason *string        `json:"finish_reason"`
	}
	type reasoningChunk struct {
		ID      string            `json:"id"`
		Object  string            `json:"object"`
		Created int64             `json:"created"`
		Model   string            `json:"model"`
		Choices []reasoningChoice `json:"choices"`
	}
	return json.Marshal(reasoningChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []reasoningChoice{{
			Index: 0,
			Delta: reasoningDelta{ReasoningContent: delta},
		}},
	})
}

// marshalCanonicalFrames writes each frame as v1.SSEFrame.Bytes does, into
// one buffer sized up front; no frames gives nil.
func marshalCanonicalFrames(frames []v1.SSEFrame) []byte {
	if len(frames) == 0 {
		return nil
	}
	n := 0
	for _, f := range frames {
		n += len("event: \ndata: \n\n") + len(f.Event) + len(f.Data)
	}
	buf := make([]byte, 0, n)
	for _, f := range frames {
		if f.Event != "" {
			buf = append(buf, "event: "...)
			buf = append(buf, f.Event...)
			buf = append(buf, '\n')
		}
		buf = append(buf, "data: "...)
		buf = append(buf, f.Data...)
		buf = append(buf, "\n\n"...)
	}
	return buf
}
