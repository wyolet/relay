package anthropic

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// ---- ParseResponse ----

// ParseResponse decodes an Anthropic /v1/messages response body into canonical *v1.Response.
func (AnthropicTranslator) ParseResponse(body []byte) (*v1.Response, error) {
	return parseResponse(body, false)
}

// parseResponse is ParseResponse, without the calls of waitTool when dropWait is set.
func parseResponse(body []byte, dropWait bool) (*v1.Response, error) {
	var ar anthropicFullResp
	if err := json.Unmarshal(body, &ar); err != nil {
		return nil, fmt.Errorf("anthropic parse_response: %w", err)
	}

	resp := &v1.Response{
		ID:        ar.ID,
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     ar.Model,
	}

	// Map stop_reason.
	resp.Status, resp.FinishReason, resp.IncompleteDetails = anthropicStopReasonToCanonical(ar.StopReason)

	// Surface the matched stop_sequence string (rule 7: cross-cutting field that
	// doesn't map cleanly across vendors goes in Extensions).
	if ar.StopSeq != nil && *ar.StopSeq != "" {
		raw, _ := json.Marshal(*ar.StopSeq)
		resp.Extensions = map[string]json.RawMessage{"stop_sequence": raw}
	}
	if inc := resp.IncompleteDetails; inc != nil && strings.HasPrefix(inc.Reason, unknownStopReasonPrefix) {
		raw, _ := json.Marshal(ar.StopReason)
		if resp.Extensions == nil {
			resp.Extensions = map[string]json.RawMessage{}
		}
		resp.Extensions[extStopReason] = raw
	}

	// Build output items from content blocks.
	outputIndex := 0
	var calls callsSeen
	if dropWait {
		resp.Output = []v1.Item{}
	}
	for _, block := range ar.Content {
		switch block.Type {
		case "text":
			part := &v1.OutputTextPart{
				Text:        block.Text,
				Annotations: anthropicCitationsToCanonical(block.Citations),
			}
			msg := &v1.Message{
				ID:      fmt.Sprintf("msg_%d", outputIndex),
				Status:  v1.StatusCompleted,
				Role:    v1.RoleAssistant,
				Content: []v1.Part{part},
			}
			resp.Output = append(resp.Output, msg)
			outputIndex++

		case "tool_use":
			if calls.add(block.Name, dropWait) {
				continue
			}
			args := "{}"
			if len(block.Input) > 0 {
				args = string(block.Input)
			}
			fc := &v1.FunctionCall{
				ID:        fmt.Sprintf("fc_%d", outputIndex),
				CallID:    block.ID,
				Name:      block.Name,
				Arguments: args,
				Status:    v1.StatusCompleted,
			}
			resp.Output = append(resp.Output, fc)
			outputIndex++

		case "thinking":
			// Empty-text blocks are NOT skipped: on the 4.7+/Sonnet 5/Fable 5
			// family display defaults to "omitted", so thinking arrives with empty
			// text but a signature that same-model replay must echo back verbatim.
			// An empty unsigned block stays too: the stream numbers it at its
			// start, and both paths must give later items the same index.
			// Carry the full thinking block (including signature) in ProviderData for
			// same-vendor round-trip. Cross-vendor consumers ignore ProviderData.
			var providerData json.RawMessage
			if block.Signature != "" {
				pd := map[string]string{
					"type":      "thinking",
					"thinking":  block.Thinking,
					"signature": block.Signature,
				}
				providerData, _ = json.Marshal(pd)
			}
			r := &v1.Reasoning{
				ID:           fmt.Sprintf("rs_%d", outputIndex),
				Content:      block.Thinking,
				Status:       v1.StatusCompleted,
				ProviderData: providerData,
			}
			if block.Thinking != "" {
				r.Summary = []v1.SummaryText{{Text: block.Thinking}}
			}
			resp.Output = append(resp.Output, r)
			outputIndex++

		case "redacted_thinking":
			r := redactedThinkingToReasoning(block.Data)
			r.ID, r.Status = fmt.Sprintf("rs_%d", outputIndex), v1.StatusCompleted
			resp.Output = append(resp.Output, r)
			outputIndex++

		case "server_tool_use":
			// server_tool_use blocks (web_search, code_execution) not modeled in v1 output.

		default:
			// Unknown block types dropped for forward compatibility.
		}
	}

	resp.FinishReason = calls.finishReason(resp.FinishReason)

	// Usage: each dimension Anthropic prices distinctly gets its own key;
	// cache_creation_1h is a part of cache_creation (see usage.Tokens).
	resp.Usage = anthropicUsageToCanonical(&ar.Usage)
	resp.ServiceTier = ar.Usage.ServiceTier

	return resp, nil
}
