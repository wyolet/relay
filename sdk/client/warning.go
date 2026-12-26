package client

import "strings"

const headerWarnings = "X-WR-Warnings"

// Warning is a change made to a request that was sent all the same: a parameter the model does not take was dropped, or the fallback was used where the native form of async tool calls was asked for. Relay reports its changes; a client that calls a vendor directly reports what it changed itself, in the same words.
type Warning struct {
	Name   string // what the change is about, such as "async_tools" or "dropped_params"
	Value  string // what was used or dropped, such as "fallback" or "temperature,top_p"
	Reason string // why, such as "unsupported_by_shape"; for async_tools a polyfill.NoNativeReason
	Text   string // the whole warning as it was reported
}

// parseWarnings reads texts of the form "name=value; reason=why". Text keeps one of any other form.
func parseWarnings(texts []string) []Warning {
	if len(texts) == 0 {
		return nil
	}
	out := make([]Warning, len(texts))
	for i, text := range texts {
		change, reason, _ := strings.Cut(text, "; reason=")
		name, value, _ := strings.Cut(change, "=")
		out[i] = Warning{Name: name, Value: value, Reason: reason, Text: text}
	}
	return out
}
