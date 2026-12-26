package inference

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/wyolet/relay/pkg/adapters"
)

// A captured answer is stored as the upstream sent it, so its usage record names the upstream's shape when that is not the request's own.
func TestResponseShape_RecordedForACapturedTranslation(t *testing.T) {
	for _, tc := range []struct {
		inbound, upstream adapters.Name
		capture           bool
		want              string
	}{
		{adapters.Canonical, adapters.Anthropic, true, "anthropic"},
		{adapters.OpenAI, adapters.Gemini, true, "gemini"},
		{adapters.Anthropic, adapters.OpenAI, true, "openai"},
		{adapters.OpenAI, adapters.OpenAI, true, ""},
		{adapters.Canonical, adapters.Anthropic, false, ""},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s to %s capture=%v stream=%v", tc.inbound, tc.upstream, tc.capture, stream), func(t *testing.T) {
				reply := sessionReply[tc.upstream]
				if stream {
					reply = idStream[tc.upstream]
				}
				d, pr, events, _ := sessionDeps(t, tc.upstream, http.StatusOK, reply)
				if tc.capture {
					pr = withPayloadLogging(pr)
				}
				if w := post(d, pr, tc.inbound, idRequest(tc.inbound, stream)); w.Code != http.StatusOK {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}
				if ev := events.next(t); ev.Extras["response_shape"] != tc.want {
					t.Errorf("response_shape = %q, want %q", ev.Extras["response_shape"], tc.want)
				}
			})
		}
	}
}
