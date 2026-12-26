package inference

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/internal/adapterspecs"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/client"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

const systemPromptBody = `{"model":"gpt","instructions":"base","input":[
	{"type":"message","role":"system","content":"leading"},
	{"type":"message","role":"user","content":"hi"},
	{"type":"message","role":"system","content":"hoisted","hoist":true},
	{"type":"message","role":"system","content":"later"}]}`

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// specsWithPromptAsMessage is the production registry with the system prompt sent as a message to the host openai.
func specsWithPromptAsMessage() *adapter.Registry {
	specs := adapterspecs.Specs()
	for _, s := range specs {
		if s.Name != adapters.OpenAIResponses {
			continue
		}
		shipped := s.WireRules
		s.WireRules = func(t polyfill.Target) v1.WireRules {
			rules := shipped(t)
			rules.InstructionsAsMessage = t.Host == "openai"
			return rules
		}
	}
	return adapter.NewRegistry(specs...)
}

// directBody is what an SDK client that knows only baseURL sends for body to model.
func directBody(t *testing.T, baseURL, model, body string, opts ...client.Option) string {
	t.Helper()
	req, err := v1.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Model = v1.ModelRefs{model}
	notSent := errors.New("kept, not sent")
	var sent []byte
	c := client.OpenAIResponses(baseURL, "sk", append(opts, client.WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent, _ = io.ReadAll(r.Body)
		return nil, notSent
	})}))...)
	if _, err := c.Generate(context.Background(), req); !errors.Is(err, notSent) {
		t.Fatal(err)
	}
	return string(sent)
}

// A canonical request that fails over between OpenAI and another host is sent to each with the system prompt where that host takes it, byte for byte as a direct SDK client sends it.
func TestDispatch_SystemPromptByHost(t *testing.T) {
	const (
		rest = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"leading"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
			`{"type":"message","role":"developer","content":[{"type":"input_text","text":"later"}]}]`
		asMessage      = `"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"base\nhoisted"}]},` + rest
		asInstructions = `"input":[` + rest + `,"instructions":"base\nhoisted"`
		tail           = `,"store":false,"include":["reasoning.encrypted_content"]}`
		openaiURL      = "https://api.openai.com"
		gatewayURL     = "https://gateway.example"
	)
	promptAsMessage := specsWithPromptAsMessage()
	for _, tc := range []struct {
		model, first, second string
		specs                *adapter.Registry
	}{
		{"gpt-6.2-sol", "openai", "chatgpt", productionSpecs()},
		{"gpt-6.2-sol", "my-gateway", "openai", productionSpecs()},
		{"gpt-9", "openai", "my-gateway", productionSpecs()},
		{"gpt-6.1-sol", "openai", "my-gateway", productionSpecs()},
		{"gpt-6.2-sol", "openai", "chatgpt", promptAsMessage},
		{"gpt-9", "my-gateway", "openai", promptAsMessage},
	} {
		t.Run(fmt.Sprintf("%s, %s first, as message %t", tc.model, tc.first, tc.specs == promptAsMessage), func(t *testing.T) {
			sent := map[string]string{}
			var hops []hopFixture
			for _, name := range []string{tc.first, tc.second} {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					sent[name] = string(raw)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				t.Cleanup(srv.Close)
				hops = append(hops, hopFixture{host: name, url: srv.URL, adapter: adapters.OpenAIResponses, upstreamName: tc.model})
			}
			d, pr := buildModelHopsDeps(t, "openai", "gpt", nil, hops...)
			useSpecs(&d, tc.specs)

			dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, ModelName: "gpt", Body: []byte(systemPromptBody)})

			for _, name := range []string{tc.first, tc.second} {
				form, address := asInstructions, gatewayURL
				if name == "openai" {
					address = openaiURL
				}
				var opts []client.Option
				if name == "openai" && tc.specs == promptAsMessage {
					form = asMessage
					opts = append(opts, client.WithWireRules(v1.WireRules{InstructionsAsMessage: true}))
				}
				want := `{"model":"` + tc.model + `",` + form + tail
				if sent[name] != want {
					t.Errorf("%s was sent\n %s, want\n %s", name, sent[name], want)
				}
				if direct := directBody(t, address, tc.model, systemPromptBody, opts...); direct != want {
					t.Errorf("a direct client sends %s\n %s, want\n %s", name, direct, want)
				}
			}
		})
	}
}

// A Responses request forwarded in its own shape keeps its instructions, whatever the model.
func TestDispatch_ForwardedResponsesKeepsInstructions(t *testing.T) {
	const body = `{ "model":"gpt-6-2-sol", "instructions":"base","input":[ {"role":"user","content":"hi"}] }`
	for _, binding := range []adapters.Name{adapters.OpenAIResponses, adapters.OpenAI} {
		url, last := answeringUpstream(t, "application/json", responsesBufferedReply)
		d, pr := buildModelHopsDeps(t, "openai", "gpt-6-2-sol", nil, hopFixture{host: "openai", url: url, adapter: binding})
		useSpecs(&d, productionSpecs())

		w := dispatch(d, pr, DispatchInput{Inbound: adapters.OpenAIResponses, ModelName: "gpt-6-2-sol", Body: []byte(body)})

		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", binding, w.Code, w.Body)
		}
		if _, sent := last(); sent != body {
			t.Errorf("%s: upstream got %s, want %s", binding, sent, body)
		}
	}
}
