package openai

import (
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func TestRequestKeys(t *testing.T) {
	for p, want := range map[v1.RequestKeysProvider]v1.RequestKeys{
		CCTranslator{}:        {Stream: "stream", Messages: "messages"},
		ResponsesTranslator{}: {Stream: "stream", Messages: "input", PreviousResponse: "previous_response_id", StoredConversation: "conversation"},
	} {
		if got := p.RequestKeys(); got != want {
			t.Errorf("%T: RequestKeys = %+v, want %+v", p, got, want)
		}
	}
}
