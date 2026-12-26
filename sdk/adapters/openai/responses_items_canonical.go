package openai

import (
	"encoding/json"
	"fmt"
	"strings"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// responsesMessageProviderData is the ProviderData of a message that came from Responses.
type responsesMessageProviderData struct {
	Phase string `json:"phase"`
}

func responsesPhaseJSON(phase string) json.RawMessage {
	if phase == "" {
		return nil
	}
	b, _ := json.Marshal(responsesMessageProviderData{Phase: phase})
	return b
}

func responsesPhaseFrom(providerData json.RawMessage) string {
	if len(providerData) == 0 {
		return ""
	}
	var pd responsesMessageProviderData
	if json.Unmarshal(providerData, &pd) != nil {
		return ""
	}
	return pd.Phase
}

// responsesItemToCanonical converts a ResponsesItem to a canonical v1.Item.
func responsesItemToCanonical(item ResponsesItem) (v1.Item, error) {
	switch v := item.(type) {
	case *ResponsesMessage:
		parts := make([]v1.Part, 0, len(v.Content))
		for _, p := range v.Content {
			cp, err := responsesPartToCanonical(p)
			if err != nil {
				return nil, err
			}
			if cp != nil {
				parts = append(parts, cp)
			}
		}
		return &v1.Message{
			ID:           v.ID,
			Status:       v1.Status(v.Status),
			Role:         v1.Role(v.Role),
			Content:      parts,
			ProviderData: responsesPhaseJSON(v.Phase),
		}, nil

	case *ResponsesFunctionCall:
		// canonical: async dropped, here and on a custom_tool_call — any canonical call can run in the background, and whoever runs it says so with the status of its outputs.
		return &v1.FunctionCall{
			ID:        v.ID,
			CallID:    v.CallID,
			Name:      v.Name,
			Arguments: v.Arguments,
			Status:    v1.Status(v.Status),
		}, nil

	case *ResponsesFunctionCallOutput:
		out := &v1.FunctionCallOutput{CallID: v.CallID, Output: v.Output}
		for _, p := range v.Content {
			cp, err := responsesPartToCanonical(p)
			if err != nil {
				return nil, err
			}
			if cp != nil {
				out.Content = append(out.Content, cp)
			}
		}
		return out, nil

	case *ResponsesReasoning:
		r := &v1.Reasoning{
			ID:     v.ID,
			Status: v1.Status(v.Status),
		}
		for _, s := range v.Summary {
			r.Summary = append(r.Summary, v1.SummaryText{Text: s.Text})
		}
		// Canonical content is one string, so parts concatenate the same way the stream's reasoning_text deltas do across content_index.
		for _, c := range v.Content {
			r.Content += c.Text
		}
		// R-1: store encrypted_content + item id in ProviderData for same-vendor round-trip.
		if v.EncryptedContent != "" {
			type reasoningProviderData struct {
				EncryptedContent string `json:"encrypted_content"`
				ID               string `json:"id,omitempty"`
			}
			if b, err := json.Marshal(reasoningProviderData{
				EncryptedContent: v.EncryptedContent,
				ID:               v.ID,
			}); err == nil {
				r.ProviderData = b
			}
		}
		return r, nil

	case *ResponsesCustomToolCall:
		// The freeform input becomes the lowered `input` argument, so a non-OpenAI upstream sees an ordinary tool call; the marker keeps the custom shape recoverable on a same-vendor round-trip (rule 8).
		args, err := json.Marshal(map[string]string{responsesCustomInputArg: v.Input})
		if err != nil {
			return nil, fmt.Errorf("custom_tool_call arguments: %w", err)
		}
		return &v1.FunctionCall{
			ID:           v.ID,
			CallID:       v.CallID,
			Name:         v.Name,
			Arguments:    string(args),
			Status:       v1.Status(v.Status),
			ProviderData: responsesCustomCallMarker,
		}, nil

	case *ResponsesCustomToolCallOutput:
		return &v1.FunctionCallOutput{CallID: v.CallID, Output: v.Output}, nil

	case *ResponsesRawItem:
		// canonical: hosted-tool item (web_search_call, mcp_call, …) dropped —
		// no canonical representation. Round-trips only within Responses, which
		// is byte-pass and never reaches this translator. Returning (nil, nil)
		// drops it without failing the parse (rule 11: annotated, not silent).
		return nil, nil

	default:
		return nil, fmt.Errorf("unsupported item type %T", item)
	}
}

// responsesInputItemFromCanonical converts a canonical item for the request
// input array. Input differs from output in one load-bearing way: the
// Responses API treats input[N].id as a reference to an object IT minted and
// 400s on foreign ids ("Invalid 'input[5].id': 't_0'. Expected an ID that
// begins with 'rs'"). Canonical item ids are relay-scoped — adapters mint them
// when translating other vendors' streams — so they must never go upstream:
//
//   - message / function_call: id kept only with the OpenAI per-type prefix
//     (msg_/fc_ — same-vendor round-trip), stripped otherwise; tool linkage
//     rides call_id, which the API treats as an opaque client string.
//   - reasoning: forwarded only when ProviderData restored OpenAI's own
//     encrypted_content blob (same-vendor stateless round-trip), where the
//     original rs_ id pairs it with its function_call sibling.
//     canonical: foreign reasoning items dropped on Responses input — they
//     are provider-signed (e.g. Anthropic thinking signatures) and cannot
//     round-trip cross-vendor (rule 8); their relay-minted id would 400.
//
// canonical: item Status dropped on Responses input — the API sets it on output items only and rejects it on input items ("Unknown parameter: 'input[N].status'").
func responsesInputItemFromCanonical(item v1.Item, custom *responsesCustomLowering) ResponsesItem {
	ritem := responsesItemFromCanonical(item, custom)
	switch v := ritem.(type) {
	case *ResponsesMessage:
		v.Status = ""
		if !strings.HasPrefix(v.ID, "msg_") {
			v.ID = ""
		}
		// OpenAI's form for instructions that change mid-conversation is a developer message where they apply: https://developers.openai.com/api/docs/guides/keep-prefix-unchanged
		if v.Role == ResponsesRoleSystem {
			v.Role = ResponsesRoleDeveloper
		}
	case *ResponsesFunctionCall:
		v.Status = ""
		if !strings.HasPrefix(v.ID, "fc_") {
			v.ID = ""
		}
	case *ResponsesCustomToolCall:
		v.Status = ""
		if !strings.HasPrefix(v.ID, "ctc_") {
			v.ID = ""
		}
	case *ResponsesReasoning:
		v.Status = ""
		if v.EncryptedContent == "" {
			return nil
		}
	}
	return ritem
}

// responsesDropRepeatedID takes the id off a message or a call when an earlier item, noted in sent, has it. The other adapters number the items of each response from 0, so their ids repeat within a conversation, and the API refuses a request with two items of one id. The first keeps it, so what was sent before stays the same.
//
// canonical: a repeated item id dropped — ids are optional on input, and call_id links a call to its outputs.
func responsesDropRepeatedID(item ResponsesItem, sent map[string]bool) {
	var id *string
	switch v := item.(type) {
	case *ResponsesMessage:
		id = &v.ID
	case *ResponsesFunctionCall:
		id = &v.ID
	case *ResponsesCustomToolCall:
		id = &v.ID
	default:
		return
	}
	if sent[*id] {
		*id = ""
	}
	if *id != "" {
		sent[*id] = true
	}
}

// responsesItemFromCanonical converts a canonical v1.Item to a ResponsesItem.
// custom decides which function calls go back out as freeform custom_tool_call items; it may be nil when the caller has no request to read tool definitions from, in which case every call stays a function_call.
func responsesItemFromCanonical(item v1.Item, custom *responsesCustomLowering) ResponsesItem {
	switch v := item.(type) {
	case *v1.Message:
		// The Responses API ties content-part type to role: assistant content
		// must be output_text (or refusal), user/system content input_text.
		// Honor the role here rather than the canonical part type — inbound
		// parsers (and canonical clients) don't always carry an assistant turn
		// as an OutputTextPart, and emitting input_text on an assistant message
		// is a hard 400 ("Invalid value: 'input_text'").
		asOutput := v.Role == v1.RoleAssistant
		// canonical: Message.ProviderData dropped unless it holds a phase — a Responses message has no field for another vendor's blob.
		// canonical: ItemCacheConfig.Anchor dropped — OpenAI caches prefixes automatically; a per-item breakpoint has no wire form.
		parts := make([]ResponsesPart, 0, len(v.Content))
		for _, p := range v.Content {
			rp := responsesPartFromCanonical(p, asOutput)
			if rp != nil {
				parts = append(parts, rp)
			}
		}
		return &ResponsesMessage{
			ID:      v.ID,
			Status:  ResponsesStatus(v.Status),
			Role:    ResponsesRole(v.Role),
			Phase:   responsesPhaseFrom(v.ProviderData),
			Content: parts,
		}

	case *v1.FunctionCall:
		// canonical: FunctionCall.ProviderData dropped unless it is the custom-call marker — a Responses function_call has no field for another vendor's blob.
		// canonical: ItemCacheConfig.Anchor dropped — OpenAI caches prefixes automatically; a per-item breakpoint has no wire form.
		if custom.noteCall(v) {
			return &ResponsesCustomToolCall{
				ID:     v.ID,
				CallID: v.CallID,
				Name:   v.Name,
				Input:  responsesCustomToolInput(v.Arguments),
				Status: ResponsesStatus(v.Status),
			}
		}
		return &ResponsesFunctionCall{
			ID:        v.ID,
			CallID:    v.CallID,
			Name:      v.Name,
			Arguments: v.Arguments,
			Status:    ResponsesStatus(v.Status),
		}

	case *v1.FunctionCallOutput:
		// canonical: FunctionCallOutput.Status/RunningSeconds/SilentSeconds dropped — a Responses function_call_output has no field for them; v1.FailureAsText writes StatusFailed out as text, polyfill.AsyncToolsFallback or responsesOutputWithState the others.
		// canonical: ItemCacheConfig.Anchor dropped — OpenAI caches prefixes automatically; a per-item breakpoint has no wire form.
		v = v1.FailureAsText(v)
		var content []ResponsesPart
		for _, p := range v.Content {
			rp := responsesPartFromCanonical(p, false) // tool result is model input
			if rp != nil {
				content = append(content, rp)
			}
		}
		// A tool result carries neither name nor provider data, so its call id — recorded when the matching call was emitted just above — is the only thing that pairs it with a custom tool.
		if custom.isCustomOutput(v.CallID) {
			return &ResponsesCustomToolCallOutput{CallID: v.CallID, Output: v.Output, Content: content}
		}
		return &ResponsesFunctionCallOutput{CallID: v.CallID, Output: v.Output, Content: content}

	case *v1.Reasoning:
		r := &ResponsesReasoning{
			ID:     v.ID,
			Status: ResponsesStatus(v.Status),
		}
		for _, s := range v.Summary {
			r.Summary = append(r.Summary, ResponsesSummaryText{Text: s.Text})
		}
		if v.Content != "" {
			r.Content = []ResponsesReasoningText{{Text: v.Content}}
		}
		// R-1: restore encrypted_content from ProviderData for same-vendor round-trip.
		if len(v.ProviderData) > 0 {
			var pd struct {
				EncryptedContent string `json:"encrypted_content"`
			}
			if json.Unmarshal(v.ProviderData, &pd) == nil {
				r.EncryptedContent = pd.EncryptedContent
			}
		}
		return r

	default:
		// canonical: unknown canonical item type dropped — no Responses wire
		// representation. Latent: canonical carries only the four modeled types
		// (hosted-tool items are dropped at responsesItemToCanonical, never
		// reaching canonical), so this is unreachable today (rule 11: annotated).
		return nil
	}
}
