package v1

import (
	"encoding/json"
	"fmt"

	"github.com/wyolet/relay/sdk/internal/jsonunion"
)

// Message is an input or output message item (role + content).
// ProviderData carries vendor-specific opaque payloads for same-vendor
// round-trip fidelity. Customers never construct it.
type Message struct {
	ID          string           `json:"id,omitempty"`
	Status      Status           `json:"status,omitempty"`
	Role        Role             `json:"role"`
	Content     []Part           `json:"-"` // normalized; use MarshalJSON/UnmarshalJSON
	CacheConfig *ItemCacheConfig `json:"cache_config,omitempty"`
	// Hoist opts a system/developer item out of positional delivery: at
	// serialization it merges into the shape's start-of-conversation system
	// form (top-level system / systemInstruction / leading system message).
	// Full system authority on every model, at the cost of invalidating the
	// upstream's cached prefix and losing the item's position. Ignored on
	// other roles.
	Hoist        bool            `json:"hoist,omitempty"`
	ProviderData json.RawMessage `json:"provider_data,omitempty"`
}

func (*Message) isItem()            {}
func (*Message) ItemType() ItemType { return ItemTypeMessage }

func (m *Message) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type         ItemType         `json:"type"`
		ID           string           `json:"id,omitempty"`
		Status       Status           `json:"status,omitempty"`
		Role         Role             `json:"role"`
		Content      []Part           `json:"content"`
		CacheConfig  *ItemCacheConfig `json:"cache_config,omitempty"`
		Hoist        bool             `json:"hoist,omitempty"`
		ProviderData json.RawMessage  `json:"provider_data,omitempty"`
	}
	return json.Marshal(wire{
		Type:         ItemTypeMessage,
		ID:           m.ID,
		Status:       m.Status,
		Role:         m.Role,
		Content:      m.Content,
		CacheConfig:  m.CacheConfig,
		Hoist:        m.Hoist,
		ProviderData: m.ProviderData,
	})
}

func (m *Message) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID           string           `json:"id"`
		Status       Status           `json:"status"`
		Role         Role             `json:"role"`
		Content      json.RawMessage  `json:"content"`
		CacheConfig  *ItemCacheConfig `json:"cache_config"`
		Hoist        bool             `json:"hoist"`
		ProviderData json.RawMessage  `json:"provider_data"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.ID = raw.ID
	m.Status = raw.Status
	m.Role = raw.Role
	m.CacheConfig = raw.CacheConfig
	m.Hoist = raw.Hoist
	m.ProviderData = raw.ProviderData
	parts, err := unmarshalContent(raw.Content)
	if err != nil {
		return err
	}
	m.Content = parts
	return nil
}

// FunctionCall is an output item representing a tool invocation by the model.
// ProviderData carries vendor-specific opaque payloads for same-vendor
// round-trip fidelity. Customers never construct it.
type FunctionCall struct {
	ID           string           `json:"id,omitempty"`
	CallID       string           `json:"call_id"`
	Name         string           `json:"name"`
	Arguments    string           `json:"arguments"` // JSON string
	Status       Status           `json:"status,omitempty"`
	CacheConfig  *ItemCacheConfig `json:"cache_config,omitempty"`
	ProviderData json.RawMessage  `json:"provider_data,omitempty"`
}

func (*FunctionCall) isItem()            {}
func (*FunctionCall) ItemType() ItemType { return ItemTypeFunctionCall }

func (f *FunctionCall) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type         ItemType         `json:"type"`
		ID           string           `json:"id,omitempty"`
		CallID       string           `json:"call_id"`
		Name         string           `json:"name"`
		Arguments    string           `json:"arguments"`
		Status       Status           `json:"status,omitempty"`
		CacheConfig  *ItemCacheConfig `json:"cache_config,omitempty"`
		ProviderData json.RawMessage  `json:"provider_data,omitempty"`
	}
	return json.Marshal(wire{
		Type:         ItemTypeFunctionCall,
		ID:           f.ID,
		CallID:       f.CallID,
		Name:         f.Name,
		Arguments:    f.Arguments,
		Status:       f.Status,
		CacheConfig:  f.CacheConfig,
		ProviderData: f.ProviderData,
	})
}

// FunctionCallOutput is an input item that delivers the result of a tool call.
// At most one of Output (string) or Content ([]Part) is set; a call that still runs, or printed nothing, needs neither.
//
// A call can have several outputs: any number with StatusInProgress while it runs, then one that ends it. Each is a new item at the end of the history; an earlier one is never changed, and all of them stay there with the call while it runs. The first comes before the next request, the others when there is news.
type FunctionCallOutput struct {
	CallID string `json:"call_id"`
	// Status is StatusInProgress while the call runs, with Output holding what it printed so far, if anything. StatusCompleted, StatusFailed and StatusIncomplete (stopped, or lost in a restart) end it; empty means StatusCompleted.
	Status Status `json:"status,omitempty"`
	// RunningSeconds is how long the call has run, 0 or more; nil when not known.
	RunningSeconds *int `json:"running_seconds,omitempty"`
	// SilentSeconds is how long ago the call last printed something, 0 or more; nil when not known. From 60 on, the model is asked whether the call is stuck, in the form of AsyncToolsFallback.
	SilentSeconds *int             `json:"silent_seconds,omitempty"`
	Output        string           `json:"-"` // string form
	Content       []Part           `json:"-"` // array form; mutually exclusive with Output
	CacheConfig   *ItemCacheConfig `json:"cache_config,omitempty"`
}

func (*FunctionCallOutput) isItem()            {}
func (*FunctionCallOutput) ItemType() ItemType { return ItemTypeFunctionCallOutput }

func (f *FunctionCallOutput) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type           ItemType         `json:"type"`
		CallID         string           `json:"call_id"`
		Status         Status           `json:"status,omitempty"`
		RunningSeconds *int             `json:"running_seconds,omitempty"`
		SilentSeconds  *int             `json:"silent_seconds,omitempty"`
		Output         string           `json:"output,omitempty"`
		Content        []Part           `json:"content,omitempty"`
		CacheConfig    *ItemCacheConfig `json:"cache_config,omitempty"`
	}
	return json.Marshal(wire{
		Type:           ItemTypeFunctionCallOutput,
		CallID:         f.CallID,
		Status:         f.Status,
		RunningSeconds: f.RunningSeconds,
		SilentSeconds:  f.SilentSeconds,
		Output:         f.Output,
		Content:        f.Content,
		CacheConfig:    f.CacheConfig,
	})
}

func (f *FunctionCallOutput) UnmarshalJSON(data []byte) error {
	var raw struct {
		CallID         string           `json:"call_id"`
		Status         Status           `json:"status"`
		RunningSeconds *int             `json:"running_seconds"`
		SilentSeconds  *int             `json:"silent_seconds"`
		Output         json.RawMessage  `json:"output"`
		Content        json.RawMessage  `json:"content"`
		CacheConfig    *ItemCacheConfig `json:"cache_config"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	f.CallID = raw.CallID
	f.Status = raw.Status
	f.RunningSeconds = raw.RunningSeconds
	f.SilentSeconds = raw.SilentSeconds
	f.CacheConfig = raw.CacheConfig
	if len(raw.Output) > 0 {
		if err := json.Unmarshal(raw.Output, &f.Output); err != nil {
			return fmt.Errorf("function_call_output.output: %w", err)
		}
	}
	if len(raw.Content) > 0 && string(raw.Content) != "null" {
		parts, err := unmarshalContent(raw.Content)
		if err != nil {
			return err
		}
		f.Content = parts
	}
	return nil
}

// SummaryText is one element of a Reasoning item's summary array.
type SummaryText struct {
	Text string `json:"text"`
}

// Reasoning is an output item representing the model's reasoning steps.
// ProviderData carries vendor-specific opaque payloads (e.g. Anthropic thinking
// signatures, OpenAI encrypted_content) for same-vendor round-trip fidelity.
// Customers never construct it.
type Reasoning struct {
	ID           string          `json:"id,omitempty"`
	Summary      []SummaryText   `json:"summary,omitempty"`
	Content      string          `json:"content,omitempty"` // optional raw reasoning text
	Status       Status          `json:"status,omitempty"`
	ProviderData json.RawMessage `json:"provider_data,omitempty"`
}

func (*Reasoning) isItem()            {}
func (*Reasoning) ItemType() ItemType { return ItemTypeReasoning }

func (r *Reasoning) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type         ItemType        `json:"type"`
		ID           string          `json:"id,omitempty"`
		Summary      []SummaryText   `json:"summary,omitempty"`
		Content      string          `json:"content,omitempty"`
		Status       Status          `json:"status,omitempty"`
		ProviderData json.RawMessage `json:"provider_data,omitempty"`
	}
	return json.Marshal(wire{
		Type:         ItemTypeReasoning,
		ID:           r.ID,
		Summary:      r.Summary,
		Content:      r.Content,
		Status:       r.Status,
		ProviderData: r.ProviderData,
	})
}

// UnmarshalItem decodes a single item from its wire JSON, dispatching on the
// "type" discriminator to the concrete Item type. Returns an explicit error
// for unsupported item types — consumers persisting or re-parsing items should
// use this instead of probing the type tag themselves, so a new item type
// fails loudly rather than being silently dropped.
func UnmarshalItem(data []byte) (Item, error) {
	typ, err := jsonunion.Type[ItemType](data, "item")
	if err != nil {
		return nil, err
	}
	switch typ {
	case ItemTypeMessage:
		return jsonunion.Decode[Item](data, &Message{}, "message item")
	case ItemTypeFunctionCall:
		return jsonunion.Decode[Item](data, &FunctionCall{}, "function_call item")
	case ItemTypeFunctionCallOutput:
		return jsonunion.Decode[Item](data, &FunctionCallOutput{}, "function_call_output item")
	case ItemTypeReasoning:
		return jsonunion.Decode[Item](data, &Reasoning{}, "reasoning item")
	default:
		return nil, fmt.Errorf("unsupported item type %q", typ)
	}
}

// UnmarshalItems decodes a JSON array of items via UnmarshalItem.
func UnmarshalItems(data []byte) ([]Item, error) {
	return jsonunion.Array(data, "input", UnmarshalItem)
}
