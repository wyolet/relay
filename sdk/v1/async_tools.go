package v1

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// RequestConfig tells whoever translates the request how to do it. It is never sent to a vendor. A setting it does not have is refused, not ignored.
type RequestConfig struct {
	Translation *TranslationConfig `json:"translation,omitempty"`
}

// TranslationConfig chooses between the forms a feature can take in an upstream's request.
type TranslationConfig struct {
	AsyncTools AsyncTools `json:"async_tools,omitempty"`
}

// AsyncTools is the form in which the outputs of a call that reported StatusInProgress reach the model. Empty means AsyncToolsAuto, the recommended setting. It holds for whichever model the request reaches.
//
// Keep one form for a whole session: another one changes what was already sent, which is then paid for once more.
type AsyncTools string

const (
	// AsyncToolsAuto follows the default of the model the request reaches: AsyncToolsFallback for every model today.
	AsyncToolsAuto AsyncTools = "auto"
	// AsyncToolsNative asks for the vendor's own form: tool results with a status, and Anthropic's wait tool, for the Claude models that take them on Messages; async calls with several outputs for GPT-6 and later on Responses. Where there is none the request gets AsyncToolsFallback and the response a warning.
	//
	// Its wording and quality were not measured. On OpenAI, a second output of a call was accepted in a small probe, and a smaller model may start a running command again. On Claude, neither the paragraph for AsyncToolsPlaceholder, with what it says about waiting, nor the line that asks for an answer to the user first was measured.
	//
	// With Claude a request that requires a tool call can end with FinishReasonWaiting and no call, because Claude can choose to wait, and a tool has to stay in the request once a call of it was reported as running. It is not for organizations that Anthropic has configured for HIPAA, which cannot use async tools.
	AsyncToolsNative AsyncTools = "native"
	// AsyncToolsFallback answers the call with a note that it runs and sends every later output as a user message that names the call and says that it does not come from the user. It works on every model.
	AsyncToolsFallback AsyncTools = "fallback"
)

func (c *RequestConfig) UnmarshalJSON(data []byte) error {
	type fields RequestConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f fields
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("request_config: %w", err)
	}
	*c = RequestConfig(f)
	return nil
}

// Validate checks the values that the types of RequestConfig and FunctionCallOutput leave open, and names the field of the first wrong one. It refuses a name in the system prompt that looks like AsyncToolsPlaceholder and is another. When an output has a status or async_tools is set, it also returns the first HistoryFinding of CheckHistory. Parse runs it; call it on a request built in code. It does not look at the rest of the request.
func (r *Request) Validate() error {
	if err := r.checkPlaceholders(); err != nil {
		return err
	}
	checkHistory := false
	if r.RequestConfig != nil && r.RequestConfig.Translation != nil {
		switch v := r.RequestConfig.Translation.AsyncTools; v {
		case "", AsyncToolsAuto, AsyncToolsNative, AsyncToolsFallback:
		default:
			return fmt.Errorf("request_config.translation.async_tools: %q is not one of auto, native, fallback", v)
		}
		checkHistory = r.RequestConfig.Translation.AsyncTools != ""
	}
	for i, it := range r.Input {
		out, ok := it.(*FunctionCallOutput)
		if !ok {
			continue
		}
		switch out.Status {
		case "", StatusInProgress, StatusCompleted, StatusFailed, StatusIncomplete:
		default:
			return fmt.Errorf("input[%d].status: %q is not one of in_progress, completed, failed, incomplete", i, out.Status)
		}
		if s := out.RunningSeconds; s != nil && *s < 0 {
			return fmt.Errorf("input[%d].running_seconds: %d is negative", i, *s)
		}
		if s := out.SilentSeconds; s != nil && *s < 0 {
			return fmt.Errorf("input[%d].silent_seconds: %d is negative", i, *s)
		}
		checkHistory = checkHistory || out.Status != ""
	}
	if checkHistory {
		if findings := CheckHistory(r.Input); len(findings) > 0 {
			return findings[0]
		}
	}
	return nil
}
