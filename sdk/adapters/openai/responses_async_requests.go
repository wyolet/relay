package openai

import (
	"encoding/json"

	"github.com/wyolet/relay/sdk/internal/jsonscan"
)

// responsesToolDepth is how many `tools` arrays a tool can be inside of: that of an input item (tool_search_output, additional_tools) and that of a namespace.
const responsesToolDepth = 2

// ResponsesUsesAsyncTools reports whether a Responses request body has `async: true` on a function or custom tool, also one in a namespace or in an input item that adds tools, or on a call in its input.
//
// https://developers.openai.com/api/docs/guides/async-tool-calling
func ResponsesUsesAsyncTools(body []byte) bool {
	uses, ok := findResponsesAsync(body)
	if ok {
		return uses
	}
	// The scan reads no escaped key. Decoding goes on after a value of another type, so its error does not matter.
	var decoded struct{ Tools, Input []responsesAsyncProbe }
	_ = json.Unmarshal(body, &decoded)
	return anyResponsesAsync(decoded.Tools) || anyResponsesAsync(decoded.Input)
}

// responsesAsyncProbe is what a tool and an input item say about async.
type responsesAsyncProbe struct {
	Type  string
	Async bool
	Tools []responsesAsyncProbe
}

func anyResponsesAsync(probes []responsesAsyncProbe) bool {
	for _, p := range probes {
		if p.Async && responsesTakesAsync(p.Type) || anyResponsesAsync(p.Tools) {
			return true
		}
	}
	return false
}

// responsesTakesAsync reports whether typ is a tool that the caller runs, or a call of one.
func responsesTakesAsync(typ string) bool {
	switch typ {
	case string(ResponsesToolTypeFunction), string(ResponsesToolTypeCustom),
		string(ResponsesItemTypeFunctionCall), string(ResponsesItemTypeCustomToolCall):
		return true
	}
	return false
}

// findResponsesAsync is ResponsesUsesAsyncTools for a body jsonscan can read; ok is false when it cannot.
func findResponsesAsync(body []byte) (uses, ok bool) {
	top := jsonscan.Object(body)
	for top.Next() {
		if !jsonscan.KeyIs(top.Key(), "tools") && !jsonscan.KeyIs(top.Key(), "input") {
			continue
		}
		if uses, ok := findAsyncElement(top.Value(), responsesToolDepth); uses || !ok {
			return uses, ok
		}
	}
	return false, !top.Err()
}

// findAsyncElement searches an array of tools or input items, and the `tools` of its elements down to depth.
func findAsyncElement(array []byte, depth int) (uses, ok bool) {
	if len(array) == 0 || array[0] != '[' {
		return false, true
	}
	els := jsonscan.Array(array)
	for els.Next() {
		if els.Value()[0] != '{' {
			continue
		}
		var typ, async, tools []byte
		m := jsonscan.Object(els.Value())
		for m.Next() {
			switch key := m.Key(); {
			case jsonscan.KeyIs(key, "type"):
				typ = m.Value()
			case jsonscan.KeyIs(key, "async"):
				async = m.Value()
			case jsonscan.KeyIs(key, "tools"):
				tools = m.Value()
			}
		}
		if m.Err() {
			return false, false
		}
		if string(async) == "true" {
			var name string
			if json.Unmarshal(typ, &name) == nil && responsesTakesAsync(name) {
				return true, true
			}
		}
		if depth > 0 {
			if uses, ok := findAsyncElement(tools, depth-1); uses || !ok {
				return uses, ok
			}
		}
	}
	return false, !els.Err()
}
