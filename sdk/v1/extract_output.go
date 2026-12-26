package v1

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// ExtractOutput decodes a vendor wire response body, sync JSON or SSE stream, optionally gzipped, into the canonical items it carries. complete is false when the body holds less than the whole answer: it was cut, a part of it cannot be decoded, or its stream never finished. The items read so far are returned then, one the stream left open with the text and arguments that arrived and status incomplete.
func ExtractOutput(tr Translator, body []byte) (items []Item, complete bool) {
	if tr == nil || len(body) == 0 {
		return nil, false
	}
	body, gzipErr := maybeUngzip(body)
	if looksLikeSSE(body) {
		items, complete = outputFromSSE(tr, body)
		return items, complete && gzipErr == nil
	}
	resp, err := tr.ParseResponse(body)
	if err != nil || resp == nil {
		return nil, false
	}
	return resp.Output, gzipErr == nil
}

func outputFromSSE(tr Translator, body []byte) ([]Item, bool) {
	toCanon := tr.NewToCanonicalStream()
	out := streamedOutput{open: map[int]*openItem{}, done: map[int]Item{}}
	intact := true
	for rest := body; len(rest) > 0; {
		n, raw, _ := SplitSSEFrames(rest, true)
		if n == 0 {
			break
		}
		rest = rest[n:]
		frame := NormalizeSSELineEnds(raw)
		if _, _, ok := ParseSSEChunk(frame); !ok {
			continue
		}
		canon := frame
		if toCanon != nil {
			var err error
			if canon, err = toCanon(slices.Concat(frame, []byte("\n\n"))); err != nil {
				intact = false
				continue
			}
		}
		intact = out.addFrames(canon) && intact
	}
	return out.items(), intact && out.finished
}

// streamedOutput assembles the items of a canonical stream, keyed by their place in the answer.
type streamedOutput struct {
	open     map[int]*openItem
	done     map[int]Item
	finished bool
}

type openItem struct {
	started ItemStartedEvent
	text    strings.Builder
}

var itemTypeOfDelta = map[DeltaKind]ItemType{
	DeltaKindText:      ItemTypeMessage,
	DeltaKindArguments: ItemTypeFunctionCall,
	DeltaKindReasoning: ItemTypeReasoning,
}

// openAt returns the item ev adds to; one whose start never arrived takes its type from the delta.
func (o *streamedOutput) openAt(ev ItemDeltaEvent) *openItem {
	item, ok := o.open[ev.Index]
	if !ok {
		item = &openItem{started: ItemStartedEvent{ItemID: ev.ItemID, Index: ev.Index, ItemType: itemTypeOfDelta[ev.Kind]}}
		o.open[ev.Index] = item
	}
	return item
}

// addFrames reports whether every event in canon could be decoded and none was an error.
func (o *streamedOutput) addFrames(canon []byte) bool {
	intact := true
	for len(canon) > 0 {
		n, frame, _ := SplitSSEFrames(canon, true)
		if n == 0 {
			break
		}
		canon = canon[n:]
		if event, data, ok := ParseSSEChunk(frame); ok {
			intact = o.add(event, data) && intact
		}
	}
	return intact
}

func (o *streamedOutput) add(event string, data []byte) bool {
	switch event {
	case EventItemStarted:
		item := &openItem{}
		if json.Unmarshal(data, &item.started) != nil {
			return false
		}
		o.open[item.started.Index] = item
	case EventItemDelta:
		var ev ItemDeltaEvent
		if json.Unmarshal(data, &ev) != nil {
			return false
		}
		if o.done[ev.Index] == nil {
			o.openAt(ev).text.WriteString(ev.Delta)
		}
	case EventItemCompleted:
		var ev ItemCompletedEvent
		if json.Unmarshal(data, &ev) != nil || ev.Item == nil {
			return false
		}
		o.done[ev.Index] = ev.Item
		delete(o.open, ev.Index)
	case EventGenerationCompleted:
		o.finished = true
	case EventError:
		return false
	}
	return true
}

func (o *streamedOutput) items() []Item {
	for index, item := range o.open {
		if left := item.incomplete(); left != nil {
			o.done[index] = left
		}
	}
	items := make([]Item, 0, len(o.done))
	for _, index := range slices.Sorted(maps.Keys(o.done)) {
		items = append(items, o.done[index])
	}
	return items
}

// incomplete returns the item as far as its deltas brought it.
func (i *openItem) incomplete() Item {
	switch s := i.started; s.ItemType {
	case ItemTypeMessage:
		m := &Message{ID: s.ItemID, Role: RoleAssistant, Status: StatusIncomplete, ProviderData: s.ProviderData}
		if i.text.Len() > 0 {
			m.Content = []Part{&OutputTextPart{Text: i.text.String()}}
		}
		return m
	case ItemTypeFunctionCall:
		return &FunctionCall{ID: s.ItemID, CallID: s.CallID, Name: s.Name, Arguments: i.text.String(), Status: StatusIncomplete, ProviderData: s.ProviderData}
	case ItemTypeReasoning:
		return &Reasoning{ID: s.ItemID, Content: i.text.String(), Status: StatusIncomplete, ProviderData: s.ProviderData}
	}
	return nil
}
