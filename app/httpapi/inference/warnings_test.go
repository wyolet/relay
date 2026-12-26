package inference

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/client"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// relayServer serves d's canonical routes, HTTP and WebSocket, to pr.
func relayServer(t *testing.T, d Deps, pr *Principal) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/ws", wsHandler(d))
	mux.HandleFunc("/v1/generate", func(w http.ResponseWriter, r *http.Request) {
		handleShape(d.Specs.Spec(adapters.Canonical), d, w, r)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, withNormalContext(r, pr))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// redirectedTo sends every request to the server at base, whatever host it names.
type redirectedTo struct{ base *url.URL }

func (to redirectedTo) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = to.base.Scheme, to.base.Host
	return http.DefaultTransport.RoundTrip(r)
}

// A request that asked for the native form gets the same notice from an SDK client through relay, over HTTP and over the WebSocket, and from one that calls the vendor itself.
func TestAsyncToolsNotice_SameOnEveryPath(t *testing.T) {
	notice := func(reason string) []client.Warning {
		return []client.Warning{{Name: "async_tools", Value: "fallback", Reason: reason, Text: "async_tools=fallback; reason=" + reason}}
	}
	for _, tc := range []struct {
		name, asked string
		host, model string
		shape       adapters.Name
		direct      func(baseURL, apiKey string, opts ...client.Option) *client.Client
		vendorURL   string
		reply       string
		want        []client.Warning
	}{
		{"native, GPT-6 on Responses", "native", "openai", "gpt-6-astra", adapters.OpenAIResponses, client.OpenAIResponses, "https://api.openai.com", "/openai/responses-text", nil},
		{"native, GPT-5 on Responses", "native", "openai", "gpt-5.6-sol", adapters.OpenAIResponses, client.OpenAIResponses, "https://api.openai.com", "/openai/responses-text", notice("unsupported_by_model")},
		{"native, GPT-6 on Chat Completions", "native", "openai", "gpt-6-astra", adapters.OpenAI, client.OpenAI, "https://api.openai.com", "/openai/chat-text", notice("unsupported_by_shape")},
		{"native, Claude", "native", "anthropic", "claude-opus-5", adapters.Anthropic, client.Anthropic, "https://api.anthropic.com", "/anthropic/text", nil},
		{"native, older Claude", "native", "anthropic", "claude-haiku-4-5", adapters.Anthropic, client.Anthropic, "https://api.anthropic.com", "/anthropic/text", notice("unsupported_by_model")},
		{"native, Gemini", "native", "google", "gemini-4-argon", adapters.Gemini, client.Gemini, "https://generativelanguage.googleapis.com", "/gemini/text", notice("unsupported_by_shape")},
		{"auto, Gemini", "auto", "google", "gemini-4-argon", adapters.Gemini, client.Gemini, "https://generativelanguage.googleapis.com", "/gemini/text", nil},
	} {
		upstreamURL, last := answeringUpstream(t, "application/json", readReply(t, sdkRepliesDir+tc.reply))
		upstream, err := url.Parse(upstreamURL)
		if err != nil {
			t.Fatal(err)
		}
		d, pr := buildHopsDeps(t, hopFixture{host: tc.host, url: upstreamURL, adapter: tc.shape, upstreamName: tc.model})
		useSpecs(&d, productionSpecs())
		relayURL := relayServer(t, d, pr)

		for _, path := range []struct {
			name, model string
			client      *client.Client
		}{
			{"HTTP", "test-model", client.Relay(relayURL, "rk-secret")},
			{"WebSocket", "test-model", client.RelayWS(relayURL, "rk-secret")},
			{"direct", tc.model, tc.direct(tc.vendorURL, "sk", client.WithHTTPClient(&http.Client{Transport: redirectedTo{upstream}}))},
		} {
			t.Run(tc.name+"/"+path.name, func(t *testing.T) {
				defer path.client.Close()
				req, err := v1.Parse(askingFor(tc.asked).Body)
				if err != nil {
					t.Fatal(err)
				}
				req.Model = v1.ModelRefs{path.model}

				resp, err := path.client.Generate(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(tc.want, resp.Warnings()); diff != "" {
					t.Errorf("buffered (-want +got):\n%s", diff)
				}
				_, body := last()
				wantForm := "fallback"
				if tc.asked == "native" && tc.want == nil {
					wantForm = "native"
				}
				if got := sentForm(t, body); got != wantForm {
					t.Errorf("%s form sent, want %s", got, wantForm)
				}

				stream, err := path.client.GenerateStream(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				defer stream.Close()
				if diff := cmp.Diff(tc.want, stream.Warnings()); diff != "" {
					t.Errorf("streamed, before the first event (-want +got):\n%s", diff)
				}
				for err == nil {
					_, err = stream.Recv()
				}
				if !errors.Is(err, io.EOF) {
					t.Errorf("stream ended with %v", err)
				}
			})
		}
	}
}

// The notice also comes with a status relay fails over on, and is about the last host called.
func TestAsyncToolsNotice_UpstreamFailure(t *testing.T) {
	native := hopFixture{host: "openai", adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"}
	fallback := hopFixture{host: "gateway", adapter: adapters.OpenAIResponses, upstreamName: "gpt-6-astra"}
	notice := []client.Warning{{Name: "async_tools", Value: "fallback", Reason: "not_known_on_host", Text: "async_tools=fallback; reason=not_known_on_host"}}
	for _, tc := range []struct {
		name   string
		status int
		hops   []hopFixture
		want   []client.Warning
	}{
		{"refused request", http.StatusBadRequest, []hopFixture{fallback}, notice},
		{"refused key", http.StatusUnauthorized, []hopFixture{fallback}, notice},
		{"rate limit", http.StatusTooManyRequests, []hopFixture{fallback}, notice},
		{"server error", http.StatusInternalServerError, []hopFixture{fallback}, notice},
		{"last host got the fallback", http.StatusInternalServerError, []hopFixture{native, fallback}, notice},
		{"last host got the native form", http.StatusInternalServerError, []hopFixture{fallback, native}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"message":"no"}}`)
			}))
			t.Cleanup(upstream.Close)
			hops := slices.Clone(tc.hops)
			for i := range hops {
				hops[i].url = upstream.URL
			}
			d, pr := buildHopsDeps(t, hops...)
			useSpecs(&d, productionSpecs())
			relayURL := relayServer(t, d, pr)

			req, err := v1.Parse(askingFor("native").Body)
			if err != nil {
				t.Fatal(err)
			}
			c := client.Relay(relayURL, "rk-secret")
			defer c.Close()
			_, err = c.Generate(t.Context(), req)
			refused, ok := errors.AsType[*client.APIError](err)
			if !ok || refused.StatusCode != tc.status {
				t.Fatalf("got error %v, want an APIError with status %d", err, tc.status)
			}
			if calls != len(hops) {
				t.Fatalf("%d upstream calls, want %d", calls, len(hops))
			}
			if diff := cmp.Diff(tc.want, refused.Warnings); diff != "" {
				t.Errorf("(-want +got):\n%s", diff)
			}
		})
	}
}
