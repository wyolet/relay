package openai

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// ParseResponse decodes a CC non-streaming response body into canonical *v1.Response.
func (CCTranslator) ParseResponse(body []byte) (*v1.Response, error) {
	var cc ChatResponse
	if err := json.Unmarshal(body, &cc); err != nil {
		return nil, fmt.Errorf("cc parse_response: %w", err)
	}

	resp := &v1.Response{
		ID:          cc.ID,
		Object:      "response",
		CreatedAt:   cc.Created,
		Model:       cc.Model,
		ServiceTier: cc.ServiceTier,
	}
	if resp.CreatedAt == 0 {
		resp.CreatedAt = time.Now().Unix()
	}

	if cc.Usage != nil {
		resp.Usage = ccUsageToCanonical(cc.Usage)
	}

	if len(cc.Choices) == 0 {
		resp.Status = v1.StatusCompleted
		resp.FinishReason = v1.FinishReasonStop
		return resp, nil
	}

	ch := &cc.Choices[0]
	resp.Status, resp.FinishReason, resp.IncompleteDetails = ccFinishReasonToCanonical(ch.FinishReason)
	refused := ch.Message.Refusal != nil && *ch.Message.Refusal != ""
	resp.FinishReason = ccLiftStop(resp.FinishReason, refused, len(ch.Message.ToolCalls) > 0)
	resp.Output = ccChoiceToCanonicalOutput(cc.ID, ch)
	ext := map[string]json.RawMessage{}
	if ch.Logprobs != nil {
		if b, err := json.Marshal(ch.Logprobs); err == nil {
			ext[extLogprobs] = b
		}
	}
	if inc := resp.IncompleteDetails; inc != nil && strings.HasPrefix(inc.Reason, ccUnknownFinishPrefix) {
		if b, err := json.Marshal(ch.FinishReason); err == nil {
			ext[extFinishReason] = b
		}
	}
	if len(ext) > 0 {
		resp.Extensions = ext
	}

	return resp, nil
}

// SerializeResponse encodes a canonical *v1.Response to a CC response body.
// req is unused (CC doesn't require request-echo). May be nil.
// SerializeResponse encodes a canonical *v1.Response to a CC response body.
// req is unused (CC doesn't require request-echo). May be nil.
func (CCTranslator) SerializeResponse(resp *v1.Response, _ *v1.Request) ([]byte, error) {
	// CC-5: surface errors as an OpenAI error body instead of a silent empty choices response.
	if resp.Error != nil {
		type ccError struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		}
		type ccErrorBody struct {
			Error ccError `json:"error"`
		}
		return json.Marshal(ccErrorBody{Error: ccError{
			Message: resp.Error.Message,
			Type:    resp.Error.Code,
			Code:    resp.Error.Code,
		}})
	}

	cc := ChatResponse{
		ID:          resp.ID,
		Object:      "chat.completion",
		Created:     resp.CreatedAt,
		Model:       resp.Model,
		ServiceTier: resp.ServiceTier,
	}
	if len(resp.Usage) > 0 {
		cc.Usage = canonicalUsageToCC(resp.Usage)
	}

	// Build choices from output items.
	var msg ChatResponseMessage
	msg.Role = "assistant"
	var toolCalls []ToolCall
	var finishReason string

	switch resp.FinishReason {
	case v1.FinishReasonStop, v1.FinishReasonWaiting:
		finishReason = "stop"
	case v1.FinishReasonLength:
		finishReason = "length"
	case v1.FinishReasonToolCalls:
		finishReason = "tool_calls"
	case v1.FinishReasonContentFilter:
		finishReason = "content_filter"
	case v1.FinishReasonRefusal:
		// CC has no refusal finish_reason: the wire signals it with
		// message.refusal + "stop", set below.
		finishReason = "stop"
	case v1.FinishReasonOther:
		finishReason = ccFinishReasonForOther(resp.IncompleteDetails)
	default:
		finishReason = "stop"
	}

	var textBuf []byte
	var refusalText string

	for _, item := range resp.Output {
		switch v := item.(type) {
		case *v1.Message:
			for _, p := range v.Content {
				switch tp := p.(type) {
				case *v1.OutputTextPart:
					textBuf = append(textBuf, tp.Text...)
				case *v1.TextPart:
					textBuf = append(textBuf, tp.Text...)
				}
			}
			// If finish_reason was refusal, the refusal text is the message content.
			if resp.FinishReason == v1.FinishReasonRefusal {
				refusalText += string(textBuf)
				textBuf = nil
			}
		case *v1.FunctionCall:
			toolCalls = append(toolCalls, ToolCall{
				ID:   v.CallID,
				Type: "function",
				Function: ToolCallFunction{
					Name:      v.Name,
					Arguments: v.Arguments,
				},
			})
		case *v1.Reasoning:
			// Echo reasoning under its original wire field, preserved in
			// provider_data (Ollama "reasoning" / o-series "reasoning_content").
			if rt := ccReasoningText(v); rt != "" {
				if ccReasoningField(v.ProviderData) == ccReasoningFieldOllama {
					msg.Reasoning = rt
				} else {
					msg.ReasoningContent = rt
				}
			}
		}
	}

	switch {
	case refusalText != "":
		msg.Refusal = &refusalText
	case len(textBuf) > 0:
		s := string(textBuf)
		msg.Content = &s
	case len(toolCalls) == 0:
		s := ""
		msg.Content = &s
	}
	if resp.FinishReason == v1.FinishReasonRefusal && refusalText == "" {
		// A refusal with no text has nothing to put in message.refusal; "stop"
		// alone would read as success, so fall back to the CC block signal.
		finishReason = "content_filter"
	}
	msg.ToolCalls = toolCalls

	if raw, ok := resp.Extensions[extFinishReason]; ok && (resp.FinishReason == "" || resp.FinishReason == v1.FinishReasonOther) {
		// An unrecognised upstream finish_reason goes back out verbatim rather
		// than defaulting to "stop".
		var s string
		if err := json.Unmarshal(raw, &s); err == nil && s != "" {
			finishReason = s
		}
	}
	if resp.FinishReason == "" && (resp.Status == v1.StatusFailed || resp.Status == v1.StatusIncomplete) && finishReason == "stop" {
		// canonical: status=failed/incomplete with no finish_reason must not surface as
		// a clean stop (rule 11); content_filter is CC's nearest non-success signal.
		finishReason = "content_filter"
	}
	choice := Choice{
		Index:        0,
		Message:      msg,
		FinishReason: finishReason,
	}
	if raw, ok := resp.Extensions[extLogprobs]; ok {
		var lp ChoiceLogprobs
		if err := json.Unmarshal(raw, &lp); err == nil {
			choice.Logprobs = &lp
		}
	}
	// canonical: Response.Extensions keys other than openai.logprobs and
	// openai.finish_reason dropped —
	// rule 7: an adapter ignores keys it does not own.
	cc.Choices = []Choice{choice}

	return json.Marshal(cc)
}

// ccUnknownFinishPrefix marks incomplete_details.reason for a finish_reason
// this adapter does not recognise.
const ccUnknownFinishPrefix = "openai:"

// ccFinishReasonToCanonical maps a CC finish_reason string to canonical status/finish/incomplete.
func ccFinishReasonToCanonical(reason string) (v1.Status, v1.FinishReason, *v1.IncompleteDetails) {
	switch reason {
	case "stop", "":
		return v1.StatusCompleted, v1.FinishReasonStop, nil
	case "length":
		return v1.StatusIncomplete, v1.FinishReasonLength, &v1.IncompleteDetails{Reason: "max_output_tokens"}
	case "tool_calls", "function_call": // function_call: legacy spelling of tool_calls
		return v1.StatusCompleted, v1.FinishReasonToolCalls, nil
	case "content_filter":
		return v1.StatusCompleted, v1.FinishReasonContentFilter, nil
	default:
		return v1.StatusIncomplete, v1.FinishReasonOther, &v1.IncompleteDetails{Reason: ccUnknownFinishPrefix + reason}
	}
}

// ccLiftStop names what a "stop" leaves to the message: OpenAI ends a refusal with it, and also a call of the function tool_choice forces.
func ccLiftStop(reason v1.FinishReason, refused, calls bool) v1.FinishReason {
	switch {
	case reason != v1.FinishReasonStop:
		return reason
	case refused:
		return v1.FinishReasonRefusal
	case calls:
		return v1.FinishReasonToolCalls
	}
	return reason
}

// ccFinishReasonForOther writes a CC upstream's own unknown finish_reason back
// verbatim. Any other upstream's gets content_filter: CC's enum has no
// "other", and content_filter is its one non-success value that does not
// claim truncation.
func ccFinishReasonForOther(inc *v1.IncompleteDetails) string {
	if inc != nil {
		if raw, ok := strings.CutPrefix(inc.Reason, ccUnknownFinishPrefix); ok && raw != "" {
			return raw
		}
	}
	return "content_filter"
}

// ccChoiceToCanonicalOutput converts a CC Choice to canonical []v1.Item.
// ccChoiceToCanonicalOutput converts a CC Choice to canonical []v1.Item.
// CC-2: map message-level annotations to OutputTextPart.Annotations.
func ccChoiceToCanonicalOutput(ccID string, ch *Choice) []v1.Item {
	var items []v1.Item
	msg := ch.Message

	var textContent string
	if msg.Content != nil {
		textContent = *msg.Content
	}
	refusal := ""
	if msg.Refusal != nil {
		refusal = *msg.Refusal
	}

	// Reasoning leads the output. Ollama emits "reasoning", o-series/DeepSeek
	// emit "reasoning_content"; canonical maps both to one Reasoning.Content
	// and provider_data preserves which field carried it.
	rtext, rfield := msg.ReasoningContent, ccReasoningFieldStd
	if rtext == "" && msg.Reasoning != "" {
		rtext, rfield = msg.Reasoning, ccReasoningFieldOllama
	}
	if rtext != "" {
		items = append(items, &v1.Reasoning{
			ID:           "rs_" + ccID,
			Content:      rtext,
			Summary:      []v1.SummaryText{{Text: rtext}},
			Status:       v1.StatusCompleted,
			ProviderData: ccReasoningProviderDataJSON(rfield),
		})
	}

	// Emit message item if there is text or refusal content, or no tool calls.
	if textContent != "" || refusal != "" || len(msg.ToolCalls) == 0 {
		msgItem := &v1.Message{
			ID:     "msg_" + ccID,
			Role:   v1.RoleAssistant,
			Status: v1.StatusCompleted,
		}
		if textContent != "" {
			part := &v1.OutputTextPart{Text: textContent}
			for _, ann := range msg.Annotations {
				if ann.Type == "url_citation" {
					part.Annotations = append(part.Annotations, &v1.URLCitationAnnotation{
						StartIndex: ann.URLCitation.StartIndex,
						EndIndex:   ann.URLCitation.EndIndex,
						URL:        ann.URLCitation.URL,
						Title:      ann.URLCitation.Title,
					})
				}
			}
			msgItem.Content = []v1.Part{part}
		}
		// Canonical rule 9: refusal text is in normal message content with finish_reason="refusal".
		if refusal != "" {
			msgItem.Content = append(msgItem.Content, &v1.OutputTextPart{Text: refusal})
		}
		items = append(items, msgItem)
	}

	// FunctionCall items.
	for _, tc := range msg.ToolCalls {
		items = append(items, &v1.FunctionCall{
			ID:        tc.ID,
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
			Status:    v1.StatusCompleted,
		})
	}

	return items
}
