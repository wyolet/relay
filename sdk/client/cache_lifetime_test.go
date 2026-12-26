package client

import (
	"encoding/json"
	"net/http"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// cacheSettings are the members of a sent body that carry cache_config.
func cacheSettings(t *testing.T, body string) string {
	t.Helper()
	var wire struct {
		Key       json.RawMessage `json:"prompt_cache_key,omitempty"`
		Options   json.RawMessage `json:"prompt_cache_options,omitempty"`
		Retention json.RawMessage `json:"prompt_cache_retention,omitempty"`
	}
	if err := json.Unmarshal([]byte(body), &wire); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOpenAI_CacheLifetimeByModel(t *testing.T) {
	const (
		nothing   = `{}`
		halfHour  = `{"prompt_cache_options":{"ttl":"30m"}}`
		twelve    = `{"prompt_cache_options":{"ttl":"12h"}}`
		day       = `{"prompt_cache_retention":"24h"}`
		inMemory  = `{"prompt_cache_retention":"in_memory"}`
		openaiURL = "https://api.openai.com"
		otherURL  = "https://gateway.example"
	)
	for _, tc := range []struct {
		name, baseURL, model, ttl string
		responses, chat           string
	}{
		{"gpt-5.6, short", openaiURL, "gpt-5.6-sol", "5m", halfHour, halfHour},
		{"gpt-5.6, one hour", openaiURL, "gpt-5.6-sol", "1h", halfHour, halfHour},
		{"gpt-5.6, longer", openaiURL, "gpt-5.6-sol", "61m", twelve, halfHour},
		{"gpt-5.6, no ttl", openaiURL, "gpt-5.6-sol", "", nothing, nothing},
		{"gpt-5.6, unreadable ttl", openaiURL, "gpt-5.6-sol", "soon", nothing, nothing},
		{"gpt-6", openaiURL, "gpt-6.1-terra", "24h", twelve, halfHour},
		{"unknown model, one hour", openaiURL, "gpt-9", "1h", halfHour, halfHour},
		{"unknown model, longer", openaiURL, "gpt-9", "2h", twelve, halfHour},
		{"unknown model, regional address", "https://eu.api.openai.com", "gpt-9", "2h", twelve, halfHour},
		{"gpt-5.5, over 10 minutes", openaiURL, "gpt-5.5", "11m", day, day},
		{"gpt-5.5, 10 minutes", openaiURL, "gpt-5.5", "10m", nothing, nothing},
		{"dated gpt-5.5", openaiURL, "gpt-5.5-2026-04-23", "1h", day, day},
		{"earlier, over 10 minutes", openaiURL, "gpt-5.4", "11m", day, day},
		{"earlier, 10 minutes", openaiURL, "gpt-5.4", "10m", inMemory, inMemory},
		{"earlier, no ttl", openaiURL, "gpt-5.4", "", nothing, nothing},
		{"gpt-5.6 elsewhere, longer", otherURL, "gpt-5.6-sol", "2h", day, day},
		{"gpt-5.6 elsewhere, short", otherURL, "gpt-5.6-sol", "5m", inMemory, inMemory},
		{"gpt-5.5 elsewhere, short", otherURL, "gpt-5.5", "10m", inMemory, inMemory},
		{"unknown model elsewhere", otherURL, "gpt-9", "2h", day, day},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for shape, build := range map[string]struct {
				client func(string, string, ...Option) *Client
				want   string
			}{"responses": {OpenAIResponses, tc.responses}, "chat completions": {OpenAI, tc.chat}} {
				sent := &bodyCapture{}
				c := build.client(tc.baseURL, "sk", WithHTTPClient(&http.Client{Transport: sent}))
				req := &v1.Request{
					Model:       v1.ModelRefs{tc.model},
					CacheConfig: &v1.CacheConfig{TTL: tc.ttl, History: true},
					Input:       []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}}},
				}
				if got := cacheSettings(t, generateOn(t, c, sent, req)); got != build.want {
					t.Errorf("%s: %s, want %s", shape, got, build.want)
				}
			}
		})
	}
}

// The key goes out as set, beside either setting and on its own.
func TestOpenAI_CacheKeyBesideLifetime(t *testing.T) {
	for _, tc := range []struct{ model, ttl, want string }{
		{"gpt-5.6", "1h", `{"prompt_cache_key":"conv-1","prompt_cache_options":{"ttl":"30m"}}`},
		{"gpt-5.5", "1h", `{"prompt_cache_key":"conv-1","prompt_cache_retention":"24h"}`},
		{"gpt-5.5", "5m", `{"prompt_cache_key":"conv-1"}`},
		{"gpt-5.6", "", `{"prompt_cache_key":"conv-1"}`},
	} {
		sent := &bodyCapture{}
		c := OpenAIResponses("https://api.openai.com", "sk", WithHTTPClient(&http.Client{Transport: sent}))
		req := &v1.Request{
			Model:       v1.ModelRefs{tc.model},
			CacheConfig: &v1.CacheConfig{TTL: tc.ttl, Key: "conv-1"},
			Input:       []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "hi"}}}},
		}
		if got := cacheSettings(t, generateOn(t, c, sent, req)); got != tc.want {
			t.Errorf("%s, ttl %q: %s, want %s", tc.model, tc.ttl, got, tc.want)
		}
	}
}
