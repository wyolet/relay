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
			Usage
			IgnoredTotal json.RawMessage `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil
	}
	if resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0 {
		return nil
	}
	if t := ccUsageToCanonical(&resp.Usage.Usage); t != nil {
		return t
	}
	return usage.Tokens{}
}
