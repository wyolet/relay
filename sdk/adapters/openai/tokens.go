package openai

import (
	"bytes"
	"encoding/json"

	"github.com/wyolet/relay/sdk/internal/sse"
	"github.com/wyolet/relay/sdk/usage"
)

// ExtractTokens reads OpenAI usage from a response body. It accepts either a
// single non-streaming JSON object or a complete streaming SSE body. For
// streaming (stream_options.include_usage: true) the usage block appears only
// in the final chunk, so we walk every `data:` frame and keep the last one
// that carries usage.
func ExtractTokens(body []byte) usage.Tokens {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' {
		return extractTokensObject(trimmed)
	}
	var last usage.Tokens
	for sc := sse.NewScanner(body); sc.Next(); {
		payload := bytes.TrimSpace(sc.Data())
		if len(payload) == 0 || payload[0] != '{' {
			continue
		}
		if frame := extractTokensObject(payload); frame != nil {
			last = frame
		}
	}
	return last
}

// extractTokensObject reads a usage block out of a single JSON object (a
// non-streaming response or one SSE data frame).
func extractTokensObject(body []byte) usage.Tokens {
	var resp struct {
		Usage struct {
			PromptTokens            int                `json:"prompt_tokens"`
			CompletionTokens        int64              `json:"completion_tokens"`
			PromptTokensDetails     PromptTokenDetails `json:"prompt_tokens_details"`
			CompletionTokensDetails *struct {
				ReasoningTokens          int64 `json:"reasoning_tokens"`
				AudioTokens              int64 `json:"audio_tokens"`
				AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens"`
				RejectedPredictionTokens int64 `json:"rejected_prediction_tokens"`
			} `json:"completion_tokens_details,omitempty"`
		} `json:"usage,omitempty"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil
	}
	if resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0 {
		return nil
	}

	t := usage.Tokens{}
	details := resp.Usage.PromptTokensDetails
	addPromptTokens(t, resp.Usage.PromptTokens, details.CachedTokens, details.CacheWriteTokens, details.CacheWriteDetails)
	if v := resp.Usage.CompletionTokens; v > 0 {
		t["output"] = v
	}
	if details.AudioTokens > 0 {
		t["audio_input"] = int64(details.AudioTokens)
	}
	if d := resp.Usage.CompletionTokensDetails; d != nil {
		if d.ReasoningTokens > 0 {
			t["reasoning"] = d.ReasoningTokens
		}
		if d.AudioTokens > 0 {
			t["audio_output"] = d.AudioTokens
		}
		if d.AcceptedPredictionTokens > 0 {
			t["accepted_prediction"] = d.AcceptedPredictionTokens
		}
		if d.RejectedPredictionTokens > 0 {
			t["rejected_prediction"] = d.RejectedPredictionTokens
		}
	}
	return t
}
