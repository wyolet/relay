package pipeline

import (
	"testing"

	sdkusage "github.com/wyolet/relay/sdk/usage"
)

func TestCountSSEFrames(t *testing.T) {
	for in, want := range map[string]int{
		"data: a\n\ndata: b\n\n":         2,
		"data: a\r\n\r\ndata: b\r\n\r\n": 2,
		"data: a\r\rdata: b\r\r":         2,
		"data: a\n\ndata: cut":           1,
		`{"id":"x","choices":[]}`:        0,
	} {
		if got := countSSEFrames([]byte(in)); got != want {
			t.Errorf("countSSEFrames(%q) = %d, want %d", in, got, want)
		}
	}
}

// Input is estimated only when no prompt count was reported: a prompt read from or written to a cache whole has input 0.
func TestWithUnreportedFloor_CachedPromptIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		reported  sdkusage.Tokens
		wantInput int64
	}{
		"written whole":    {sdkusage.Tokens{"cache_creation": 1000}, 0},
		"read whole":       {sdkusage.Tokens{"cache_read": 1000}, 0},
		"nothing reported": {nil, 4000 / bytesPerEstimatedToken},
	} {
		if got := withUnreportedFloor(tc.reported, 4000, 3); got["input"] != tc.wantInput || got["output"] != 3 {
			t.Errorf("%s: %v, want input %d and output 3", name, got, tc.wantInput)
		}
	}
}
