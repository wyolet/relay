package client

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

func fullSession() *v1.SessionConfig {
	return &v1.SessionConfig{ID: "s-2", ParentID: "s-1", LastMessageID: "msg_1", Seq: new(int64(21)), Title: new("A title"), Metadata: map[string]string{"project": "p"}}
}

func TestGenerate_SessionConfigStaysOutOfDirectCalls(t *testing.T) {
	for _, k := range []string{EnvUsage, EnvHeaders, EnvTimeout} {
		t.Setenv(k, "")
	}
	for name, build := range map[string]func(url string) *Client{
		"chat completions": func(u string) *Client { return OpenAI(u, "sk") },
		"responses":        func(u string) *Client { return OpenAIResponses(u, "sk") },
		"messages":         func(u string) *Client { return Anthropic(u, "sk") },
		"generateContent":  func(u string) *Client { return Gemini(u, "sk") },
	} {
		for _, stream := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				rec := newRecorder(t, http.StatusNoContent, "")
				c := build(rec.srv.URL)
				for _, session := range []*v1.SessionConfig{nil, fullSession()} {
					req := sampleReq()
					req.SessionConfig = session
					if stream {
						if s, err := c.GenerateStream(t.Context(), req); err == nil {
							_ = s.Close()
						}
					} else {
						_, _ = c.Generate(t.Context(), req)
					}
				}
				rec.mu.Lock()
				defer rec.mu.Unlock()
				if len(rec.reqs) != 2 {
					t.Fatalf("%d requests sent, want 2", len(rec.reqs))
				}
				if diff := cmp.Diff(rec.reqs[0], rec.reqs[1]); diff != "" {
					t.Errorf("stream=%v: session_config changed the request (-without +with):\n%s", stream, diff)
				}
			})
		}
	}
}

func TestGenerate_SessionConfigReachesRelay(t *testing.T) {
	rec := newRecorder(t, http.StatusOK, canonicalReply)
	req := sampleReq()
	req.SessionConfig = fullSession()
	if _, err := Relay(rec.srv.URL, "rk").Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	const want = `"session_config":{"id":"s-2","parent_id":"s-1","last_message_id":"msg_1","seq":21,"title":"A title","metadata":{"project":"p"}}`
	if got := rec.only(t).Body; !strings.Contains(got, want) {
		t.Errorf("relay received %s, want it to hold %s", got, want)
	}
}
