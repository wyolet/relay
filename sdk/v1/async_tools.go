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

// AsyncTools is the form in which the outputs of a call that reported StatusInProgress reach the model. Empty means AsyncToolsAuto.
type AsyncTools string

const (
	// AsyncToolsAuto follows the default of the model the request reaches.
	AsyncToolsAuto AsyncTools = "auto"
	// AsyncToolsNative asks for the vendor's own form. Where there is none the request gets AsyncToolsFallback.
	AsyncToolsNative AsyncTools = "native"
	// AsyncToolsFallback answers the call with a note that it runs and sends every later output as a user message, which every model accepts.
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
