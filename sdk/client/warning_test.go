package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// warnedCall is one answer of a target, with the warnings its caller got.
type warnedCall struct {
	name string
	call func(c *Client, req *v1.Request) ([]Warning, error)
}

var warnedCalls = []warnedCall{
	{"buffered", func(c *Client, req *v1.Request) ([]Warning, error) {
		resp, err := c.Generate(context.Background(), req)
		return resp.Warnings(), err
	}},
	{"streamed", func(c *Client, req *v1.Request) ([]Warning, error) {
		s, err := c.GenerateStream(context.Background(), req)
		if err != nil {
			return nil, err
		}
		defer s.Close()
		return s.Warnings(), nil
	}},
}

func TestRelay_Warnings(t *testing.T) {
	const (
		dropped  = "dropped_params=temperature,top_p; reason=unsupported_by_model"
		fallback = "async_tools=fallback; reason=unsupported_by_shape"
		newer    = "something a later relay says"
	)
	for _, tc := range []struct {
		name string
		sent []string
		want []Warning
	}{
		{"none", nil, nil},
		{"several, in the order sent", []string{dropped, fallback}, []Warning{
			{Name: "dropped_params", Value: "temperature,top_p", Reason: "unsupported_by_model", Text: dropped},
			{Name: "async_tools", Value: "fallback", Reason: "unsupported_by_shape", Text: fallback},
		}},
		{"in no known form", []string{newer}, []Warning{{Name: newer, Text: newer}}},
	} {
		overHTTP := func(t *testing.T, status int, body string) *Client {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, text := range tc.sent {
					w.Header().Add("X-WR-Warnings", text)
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(srv.Close)
			return Relay(srv.URL, "rk")
		}
		overWS := func(t *testing.T, status int, body string) *Client {
			m := newWSMock(t, func([]byte) []wsResponseFrame {
				return []wsResponseFrame{{Event: "start", Status: status, Warnings: tc.sent}, {Event: "chunk", Data: body}, {Event: "end", Status: status}}
			})
			c := RelayWS(m.srv.URL, "rk")
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
		for transport, client := range map[string]func(t *testing.T, status int, body string) *Client{"HTTP": overHTTP, "WebSocket": overWS} {
			for _, how := range warnedCalls {
				t.Run(tc.name+"/"+transport+"/"+how.name, func(t *testing.T) {
					got, err := how.call(client(t, http.StatusOK, canonicalReply), sampleReq())
					if err != nil {
						t.Fatal(err)
					}
					if diff := cmp.Diff(tc.want, got); diff != "" {
						t.Errorf("warnings (-want +got):\n%s", diff)
					}
				})
				t.Run(tc.name+"/"+transport+"/"+how.name+", refused", func(t *testing.T) {
					_, err := how.call(client(t, http.StatusBadRequest, `{"error":{"message":"no"}}`), sampleReq())
					apiErr, ok := errors.AsType[*APIError](err)
					if !ok {
						t.Fatalf("err = %v, want an *APIError", err)
					}
					if diff := cmp.Diff(tc.want, apiErr.Warnings); diff != "" {
						t.Errorf("warnings of the error (-want +got):\n%s", diff)
					}
				})
			}
		}
	}
}
