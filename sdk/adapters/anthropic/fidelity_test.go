package anthropic

import (
	"testing"

	"github.com/wyolet/relay/sdk/internal/fidelity"
)

// Every canonical request field reaches the Messages wire or is a listed,
// annotated drop (rule 11). A new canonical field fails here until it is
// mapped or annotated.
func TestSerializeRequest_CanonicalFieldFidelity(t *testing.T) {
	body, err := (AnthropicTranslator{}).SerializeRequest(fidelity.Request())
	if err != nil {
		t.Fatal(err)
	}
	fidelity.Check(t, body,
		map[string]string{
			"ModelConfig.Reasoning.BudgetTokens": `"budget_tokens":2345`,
			"ModelConfig.Reasoning.Effort":       `"output_config":{"effort":"medium"`,
			"ModelConfig.Output.Format.Type":     `"format":{"type":"json_schema"`,
			"ModelConfig.Output.Format.Schema":   `"fidelity_field":{"type":"string"}`,
			"Tools.Choice.Mode":                  `"type":"tool"`,
			"Tools.Choice.FunctionName":          `"name":"fidelity_tool"`,
			"Tools.Parallel":                     `"disable_parallel_tool_use":true`,
			"CacheConfig.Instructions":           `"system":[{"cache_control":{"ttl":"1h","type":"ephemeral"},"text":"fidelity-instructions"`,
			"CacheConfig.Tools":                  `"fidelity_param":{"type":"string"}}},"cache_control"`,
			"CacheConfig.TTL":                    `"ttl":"1h"`,
			"CacheConfig.History":                `"content":[{"cache_control":{"ttl":"1h","type":"ephemeral"},"text":"hello"`,
			"OutputMode":                         `"stream":true`,
			"User":                               `"user_id":"fidelity-user"`,
		},
		map[string]string{
			"ModelConfig.Sampling.Temperature":      "custom sampling rejected alongside thinking",
			"ModelConfig.Sampling.TopP":             "custom sampling rejected alongside thinking",
			"ModelConfig.Sampling.TopK":             "custom sampling rejected alongside thinking",
			"ModelConfig.Sampling.Seed":             "no seed parameter",
			"ModelConfig.Sampling.FrequencyPenalty": "no frequency penalty",
			"ModelConfig.Sampling.PresencePenalty":  "no presence penalty",
			"ModelConfig.Reasoning.Summary":         "display is set only for adaptive thinking",
			"ModelConfig.Output.Format.Name":        "output_config.format takes only a schema",
			"ModelConfig.Output.Format.Description": "output_config.format takes only a schema",
			"ModelConfig.Output.Format.Strict":      "output_config.format is always constrained",
			"ModelConfig.Output.Verbosity":          "no verbosity control",
			"Tools.Definitions.Strict":              "tools take no strict flag",
			"Tools.Definitions.ProviderData":        "another vendor's tool definition",
			"Tools.Choice.Allowed":                  "moot: the fixture's choice forces one tool",
			"CacheConfig.Key":                       "deterministic breakpoints need no routing key",
			"Metadata":                              "metadata accepts user_id only",
			"RequestConfig.Translation.AsyncTools":  "an instruction to the translating side",
			"SessionConfig.ID":                      "relay's own record of the session",
			"SessionConfig.ParentID":                "relay's own record of the session",
			"SessionConfig.LastMessageID":           "relay's own record of the session",
			"SessionConfig.Seq":                     "relay's own record of the session",
			"SessionConfig.Title":                   "relay's own record of the session",
			"SessionConfig.Metadata":                "relay's own record of the session",
			"Extensions":                            "no Anthropic-owned keys (rule 7)",
		},
	)
}
