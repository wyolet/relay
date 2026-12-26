package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wyolet/relay/pkg/adapters"
)

// A request with a cache lifetime fails over between OpenAI and another host of the same shape: each is sent the lifetime in the setting it takes, and never both settings.
func TestDispatch_FailoverSendsEachHostItsCacheLifetime(t *testing.T) {
	const retention = `{"prompt_cache_retention":"24h"}`
	for _, tc := range []struct {
		shape adapters.Name
		first string
		other string
		want  map[string]string
	}{
		{adapters.OpenAIResponses, "openai", "my-gateway", map[string]string{"openai": `{"prompt_cache_options":{"ttl":"12h"}}`, "my-gateway": retention}},
		{adapters.OpenAIResponses, "my-gateway", "openai", map[string]string{"openai": `{"prompt_cache_options":{"ttl":"12h"}}`, "my-gateway": retention}},
		{adapters.OpenAI, "openai", "my-gateway", map[string]string{"openai": `{"prompt_cache_options":{"ttl":"30m"}}`, "my-gateway": retention}},
		{adapters.OpenAI, "my-gateway", "openai", map[string]string{"openai": `{"prompt_cache_options":{"ttl":"30m"}}`, "my-gateway": retention}},
	} {
		t.Run(string(tc.shape)+", "+tc.first+" first", func(t *testing.T) {
			sent := map[string]string{}
			var hops []hopFixture
			for _, name := range []string{tc.first, tc.other} {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					var settings struct {
						Options   json.RawMessage `json:"prompt_cache_options,omitempty"`
						Retention json.RawMessage `json:"prompt_cache_retention,omitempty"`
					}
					_ = json.Unmarshal(raw, &settings)
					b, _ := json.Marshal(settings)
					sent[name] = string(b)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				t.Cleanup(srv.Close)
				hops = append(hops, hopFixture{host: name, url: srv.URL, adapter: tc.shape, upstreamName: "gpt-9"})
			}
			d, pr := buildModelHopsDeps(t, "openai", "gpt-9", nil, hops...)
			useSpecs(&d, productionSpecs())

			dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, ModelName: "gpt-9", Body: []byte(`{"model":"gpt-9","input":"hi","cache_config":{"ttl":"2h"}}`)})

			for name, want := range tc.want {
				if sent[name] != want {
					t.Errorf("%s was sent %s, want %s", name, sent[name], want)
				}
			}
		})
	}
}
