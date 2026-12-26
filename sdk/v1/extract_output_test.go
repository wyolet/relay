package v1

import (
	"encoding/json"
	"testing"
)

const (
	startedFrame       = "event: item.started\ndata: {\"item_id\":\"i1\",\"item_type\":\"message\",\"index\":0}\n\n"
	itemCompletedFrame = "event: item.completed\ndata: {\"item_id\":\"i1\",\"index\":0,\"item\":{\"type\":\"message\",\"id\":\"i1\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"xy\"}]}}\n\n"
	callFrames         = "event: item.started\ndata: {\"item_id\":\"i2\",\"item_type\":\"function_call\",\"index\":1,\"name\":\"f\",\"call_id\":\"c1\"}\n\n" +
		"event: item.delta\ndata: {\"item_id\":\"i2\",\"index\":1,\"kind\":\"arguments\",\"delta\":\"{\\\"q\\\":\"}\n\n"
	wholeMessage = `{"type":"message","id":"i1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"xy"}]}`
	cutMessage   = `{"type":"message","id":"i1","status":"incomplete","role":"assistant","content":[{"type":"output_text","text":"x"}]}`
	cutCall      = `{"type":"function_call","id":"i2","call_id":"c1","name":"f","arguments":"{\"q\":","status":"incomplete"}`
)

func TestExtractOutput(t *testing.T) {
	stream := createdFrame + startedFrame + deltaFrame + itemCompletedFrame + completedFrame
	sync := `{"id":"r","status":"completed","output":[` + wholeMessage + `]}`
	for _, tc := range []struct {
		name     string
		tr       Translator
		body     string
		want     string
		complete bool
	}{
		{"a buffered answer", IdentityTranslator{}, sync, "[" + wholeMessage + "]", true},
		{"a gzipped answer", IdentityTranslator{}, gzipped(t, sync), "[" + wholeMessage + "]", true},
		{"a stream", IdentityTranslator{}, stream, "[" + wholeMessage + "]", true},
		{"a gzipped stream", IdentityTranslator{}, gzipped(t, stream), "[" + wholeMessage + "]", true},
		{"a stream with a keepalive comment", IdentityTranslator{}, ": ping\n\n" + stream, "[" + wholeMessage + "]", true},
		{"a stream cut inside an item", IdentityTranslator{}, createdFrame + startedFrame + deltaFrame, "[" + cutMessage + "]", false},
		{"a stream cut inside a frame", IdentityTranslator{}, createdFrame + startedFrame + deltaFrame + itemCompletedFrame[:60], "[" + cutMessage + "]", false},
		{"a stream cut inside a tool call", IdentityTranslator{}, startedFrame + deltaFrame + itemCompletedFrame + callFrames, "[" + wholeMessage + "," + cutCall + "]", false},
		{"a delta without its item's start", IdentityTranslator{}, createdFrame + deltaFrame, "[" + cutMessage + "]", false},
		{"a stream that ends in an error", IdentityTranslator{}, createdFrame + startedFrame + itemCompletedFrame + "event: error\ndata: {\"code\":\"overloaded\"}\n\n" + completedFrame, "[" + wholeMessage + "]", false},
		{"a cut buffered answer", IdentityTranslator{}, sync[:40], "[]", false},
		{"a cut gzipped stream", IdentityTranslator{}, gzipped(t, stream)[:len(gzipped(t, stream))-4], "[" + wholeMessage + "]", false},
		{"frames that cannot be translated", failingTranslator{}, stream, "[]", false},
		{"no body", IdentityTranslator{}, "", "[]", false},
		{"no translator", nil, sync, "[]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, complete := ExtractOutput(tc.tr, []byte(tc.body))
			got, err := json.Marshal(append([]Item{}, items...))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want || complete != tc.complete {
				t.Errorf("output = %s, complete %v\nwant %s, complete %v", got, complete, tc.want, tc.complete)
			}
		})
	}
}
