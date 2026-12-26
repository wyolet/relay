package gemini

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// ---- ParseResponse ----

// ParseResponse decodes a Gemini generateContent response body into canonical *v1.Response.
func (GeminiTranslator) ParseResponse(body []byte) (*v1.Response, error) {
	var gr geminiResponse
	if err := json.Unmarshal(body, &gr); err != nil {
		return nil, fmt.Errorf("gemini parse_response: %w", err)
	}

	resp := &v1.Response{
		ID:        gr.ResponseID,
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     gr.ModelVersion,
	}
	if resp.ID == "" {
		resp.ID = fmt.Sprintf("gemini-%d", time.Now().UnixNano())
	}

	if len(gr.Candidates) > 0 {
		cand := gr.Candidates[0]

		// Check for function calls in parts before mapping finish reason,
		// because the presence of a functionCall part overrides finishReason.
		hasFunctionCall := false
		if cand.Content != nil {
			for _, p := range cand.Content.Parts {
				if p.FunctionCall != nil {
					hasFunctionCall = true
					break
				}
			}
		}

		resp.Status, resp.FinishReason, resp.IncompleteDetails = geminiFinishReasonToCanonical(cand.FinishReason, hasFunctionCall)

		if cand.Content != nil {
			outputIndex := 0
			for _, p := range cand.Content.Parts {
				if p.FunctionCall != nil {
					args := "{}"
					if len(p.FunctionCall.Args) > 0 {
						args = string(p.FunctionCall.Args)
					}
					callID := p.FunctionCall.ID
					if callID == "" {
						callID = newGeminiCallID(p.FunctionCall.Name)
					}
					fc := &v1.FunctionCall{
						ID:        fmt.Sprintf("fc_%d", outputIndex),
						CallID:    callID,
						Name:      p.FunctionCall.Name,
						Arguments: args,
						Status:    v1.StatusCompleted,
					}
					if p.ThoughtSignature != "" {
						fc.ProviderData = thoughtSignatureJSON(p.ThoughtSignature)
					}
					resp.Output = append(resp.Output, fc)
					outputIndex++
				} else if p.Thought && (p.Text != "" || p.ThoughtSignature != "") {
					r := &v1.Reasoning{
						ID:      fmt.Sprintf("rs_%d", outputIndex),
						Content: p.Text,
						Status:  v1.StatusCompleted,
					}
					if p.Text != "" {
						r.Summary = []v1.SummaryText{{Text: p.Text}}
					}
					if p.ThoughtSignature != "" {
						r.ProviderData = thoughtSignatureJSON(p.ThoughtSignature)
					}
					resp.Output = append(resp.Output, r)
					outputIndex++
				} else if !p.Thought && p.Text == "" && p.ThoughtSignature != "" && p.InlineData == nil && p.FileData == nil {
					if signLastItem(resp.Output, p.ThoughtSignature) {
						continue
					}
					resp.Output = append(resp.Output, &v1.Reasoning{
						ID:           fmt.Sprintf("rs_%d", outputIndex),
						Status:       v1.StatusCompleted,
						ProviderData: emptyPartSignatureJSON(p.ThoughtSignature),
					})
					outputIndex++
				} else if !p.Thought && p.Text != "" {
					msg := &v1.Message{
						ID:      fmt.Sprintf("msg_%d", outputIndex),
						Status:  v1.StatusCompleted,
						Role:    v1.RoleAssistant,
						Content: []v1.Part{&v1.OutputTextPart{Text: p.Text}},
					}
					if p.ThoughtSignature != "" {
						msg.ProviderData = thoughtSignatureJSON(p.ThoughtSignature)
					}
					resp.Output = append(resp.Output, msg)
					outputIndex++
				}
			}
		}
	} else if promptBlockReason(gr.PromptFeedback) != "" {
		resp.Status, resp.FinishReason, resp.IncompleteDetails = promptBlocked()
	}

	resp.Usage = geminiUsageToTokens(gr.UsageMetadata)
	resp.Extensions = safetyExtensions(&gr)

	return resp, nil
}

// ---- SerializeResponse ----

// SerializeResponse encodes a canonical *v1.Response to a Gemini generateContent response body.
// req is unused — Gemini does not require request echo.
func (GeminiTranslator) SerializeResponse(resp *v1.Response, _ *v1.Request) ([]byte, error) {
	var parts []geminiPart
	finishReason := canonicalFinishReasonToGemini(resp.Status, resp.FinishReason, resp.IncompleteDetails)

	for _, item := range resp.Output {
		switch v := item.(type) {
		case *v1.Message:
			start := len(parts)
			for _, p := range v.Content {
				switch tp := p.(type) {
				case *v1.OutputTextPart:
					parts = append(parts, geminiPart{Text: tp.Text})
				case *v1.TextPart:
					parts = append(parts, geminiPart{Text: tp.Text})
				}
			}
			parts = signItemParts(parts, start, v.ProviderData)
		case *v1.FunctionCall:
			var argsObj json.RawMessage
			if v.Arguments != "" {
				argsObj = json.RawMessage(v.Arguments)
			} else {
				argsObj = json.RawMessage(`{}`)
			}
			parts = append(parts, geminiPart{
				FunctionCall:     &geminiFC{ID: geminiWireCallID(v.CallID, v.Name), Name: v.Name, Args: argsObj},
				ThoughtSignature: thoughtSignatureFrom(v.ProviderData),
			})
		case *v1.Reasoning:
			parts = append(parts, reasoningParts(v)...)
		}
	}

	cand := map[string]any{
		"content":      map[string]any{"role": "model", "parts": parts},
		"finishReason": finishReason,
		"index":        0,
	}
	if r, ok := resp.Extensions[extSafetyRatings]; ok {
		cand["safetyRatings"] = r
	}

	out := map[string]any{
		"candidates": []any{cand},
	}
	if pf, ok := resp.Extensions[extPromptFeedback]; ok {
		out["promptFeedback"] = pf
		if promptBlockReason(pf) != "" && len(parts) == 0 {
			// A blocked prompt has no candidate on the Gemini wire.
			delete(out, "candidates")
		}
	}
	// canonical: Response.Extensions keys outside the "gemini." prefix dropped
	// — rule 7: an adapter ignores keys it does not own.

	if len(resp.Usage) > 0 {
		out["usageMetadata"] = canonicalUsageToGemini(resp.Usage)
	}
	// canonical: service_tier dropped — generateContent has no field naming the
	// lane that served a response.

	if resp.Model != "" {
		out["modelVersion"] = resp.Model
	}
	if resp.ID != "" {
		out["responseId"] = resp.ID
	}

	return json.Marshal(out)
}

// geminiFinishReasonToCanonical maps a Gemini finishReason string to canonical status/finish/incomplete.
func geminiFinishReasonToCanonical(reason string, hasFunctionCall bool) (v1.Status, v1.FinishReason, *v1.IncompleteDetails) {
	// hasFunctionCall promotes a neutral stop to tool_calls. Safety-relevant and
	// truncation reasons must not be overridden: a function call emitted before a
	// SAFETY block does not make the blocked output safe (rule 11).
	if hasFunctionCall && (reason == "STOP" || reason == "") {
		return v1.StatusCompleted, v1.FinishReasonToolCalls, nil
	}
	switch reason {
	case "STOP", "":
		return v1.StatusCompleted, v1.FinishReasonStop, nil
	case "MAX_TOKENS":
		return v1.StatusIncomplete, v1.FinishReasonLength, &v1.IncompleteDetails{Reason: "max_output_tokens"}
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		// Content blocked by Gemini's safety/policy filters. Must NOT look like
		// a normal STOP — safety auditing, retry, and billing classification
		// downstream branch on content_filter.
		return v1.StatusIncomplete, v1.FinishReasonContentFilter, &v1.IncompleteDetails{Reason: "content_filter"}
	case "MALFORMED_FUNCTION_CALL":
		// Gemini failed to emit a valid function call — a generation failure,
		// not a clean stop.
		return v1.StatusFailed, v1.FinishReasonStop, &v1.IncompleteDetails{Reason: "malformed_function_call"}
	case "LANGUAGE":
		// Unsupported language — treated as a content filter (output withheld).
		return v1.StatusIncomplete, v1.FinishReasonContentFilter, &v1.IncompleteDetails{Reason: "unsupported_language"}
	default:
		return v1.StatusIncomplete, v1.FinishReasonOther, &v1.IncompleteDetails{Reason: unknownFinishReasonPrefix + reason}
	}
}

// unknownFinishReasonPrefix marks incomplete_details.reason for a finishReason
// this adapter does not recognise.
const unknownFinishReasonPrefix = "gemini:"

// canonicalFinishReasonToGemini maps canonical status + finish_reason + incomplete_details
// back to a Gemini finishReason string.
func canonicalFinishReasonToGemini(status v1.Status, reason v1.FinishReason, incomplete *v1.IncompleteDetails) string {
	// A non-success status with no specific finish_reason must not look like a
	// clean generation stop (rule 11). Gemini's OTHER is the nearest non-STOP value.
	if reason == "" && status != v1.StatusCompleted && status != "" {
		// canonical: status=failed/incomplete empty finish_reason → OTHER, not STOP
		return "OTHER"
	}
	if incomplete != nil && incomplete.Reason == "max_output_tokens" {
		return "MAX_TOKENS"
	}
	if reason == v1.FinishReasonOther {
		if incomplete != nil {
			if raw, ok := strings.CutPrefix(incomplete.Reason, unknownFinishReasonPrefix); ok && raw != "" {
				return raw
			}
		}
		return "OTHER"
	}
	switch reason {
	case v1.FinishReasonStop, v1.FinishReasonWaiting:
		return "STOP"
	case v1.FinishReasonLength:
		return "MAX_TOKENS"
	case v1.FinishReasonContentFilter:
		return "SAFETY"
	case v1.FinishReasonToolCalls:
		return "STOP" // Gemini uses STOP even when the last action was a function call
	case v1.FinishReasonRefusal:
		// Gemini has no refusal finishReason; SAFETY is the one clients treat
		// as a blocked completion. The refusal text stays the candidate content.
		return "SAFETY"
	default:
		return "STOP"
	}
}
