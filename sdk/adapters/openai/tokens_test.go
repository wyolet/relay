package openai

import (
	"maps"
	"testing"

	"github.com/wyolet/relay/sdk/usage"
)

func TestExtractTokens(t *testing.T) {
	cases := []struct {
		name string
		body string
		want usage.Tokens
	}{
		{
			name: "every meter; input excludes cached tokens",
			body: `{"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,
				"prompt_tokens_details":{"cached_tokens":20,"audio_tokens":30},
				"completion_tokens_details":{"reasoning_tokens":10,"audio_tokens":12,"accepted_prediction_tokens":40,"rejected_prediction_tokens":8}}}`,
			want: usage.Tokens{"input": 80, "output": 50, "cache_read": 20, "audio_input": 30, "reasoning": 10, "audio_output": 12, "accepted_prediction": 40, "rejected_prediction": 8},
		},
		{
			name: "zero details stay out",
			body: `{"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},
				"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}}}`,
			want: usage.Tokens{"input": 10, "output": 5},
		},
		{name: "prompt only", body: `{"usage":{"prompt_tokens":5}}`, want: usage.Tokens{"input": 5}},
		{name: "completion only", body: `{"usage":{"completion_tokens":5}}`, want: usage.Tokens{"output": 5}},
		{
			name: "negative counts are dropped",
			body: `{"usage":{"prompt_tokens":-10,"completion_tokens":-1,"prompt_tokens_details":{"cached_tokens":-5,"audio_tokens":-1},
				"completion_tokens_details":{"reasoning_tokens":-1,"audio_tokens":-1,"accepted_prediction_tokens":-1,"rejected_prediction_tokens":-1}}}`,
			want: usage.Tokens{},
		},
		{name: "all cached", body: `{"usage":{"prompt_tokens":9,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":9}}}`, want: usage.Tokens{"output": 1, "cache_read": 9}},
		{
			name: "cache writes leave input, their 12-hour part named",
			body: `{"usage":{"prompt_tokens":12000,"completion_tokens":100,"prompt_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000,
				"cache_write_tokens_details":{"ttl_30m_tokens":3000,"ttl_12h_tokens":4000}}}}`,
			want: usage.Tokens{"input": 1000, "cache_read": 4000, "cache_creation": 7000, "cache_creation_12h": 4000, "output": 100},
		},
		{
			// Counts OpenAI returned for gpt-5.6: https://community.openai.com/t/1386256
			name: "writes overlapping the reads stay within the prompt total",
			body: `{"usage":{"prompt_tokens":4583,"completion_tokens":15,"total_tokens":4598,"prompt_tokens_details":{"cached_tokens":3945,"cache_write_tokens":4580}}}`,
			want: usage.Tokens{"cache_read": 3945, "cache_creation": 638, "output": 15},
		},
		{
			name: "12-hour part larger than the writes",
			body: `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cache_write_tokens":4,"cache_write_tokens_details":{"ttl_12h_tokens":9}}}}`,
			want: usage.Tokens{"input": 6, "cache_creation": 4, "cache_creation_12h": 4},
		},
		{
			name: "negative writes are dropped",
			body: `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cache_write_tokens":-4,"cache_write_tokens_details":{"ttl_12h_tokens":-9}}}}`,
			want: usage.Tokens{"input": 10},
		},
		{name: "zero usage", body: `{"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`},
		{name: "a total that is no count", body: `{"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":"7"}}`, want: usage.Tokens{"input": 5, "output": 2}},
		{name: "no usage", body: `{"id":"c","choices":[{"delta":{"content":"hello"}}]}`},
		{name: "malformed", body: `{bad json`},
		{name: "blank", body: " \n\t"},
		{
			name: "stream: the last usage frame wins; non-JSON frames are skipped",
			body: "data: {\"choices\":[{\"delta\":{\"content\":\"hel\"}}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":42,\"completion_tokens\":7,\"prompt_tokens_details\":{\"cached_tokens\":12},\"completion_tokens_details\":{\"reasoning_tokens\":3}}}\n\n" +
				"data: {\"choices\":[],\"usage\":null}\n\n" +
				"data: [DONE]\n\n",
			want: usage.Tokens{"input": 30, "output": 7, "cache_read": 12, "reasoning": 3},
		},
		{
			name: "stream: one event split over data lines, after a non-JSON frame",
			body: "data: ping\n\ndata: {\"choices\":[],\ndata: \"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n",
			want: usage.Tokens{"input": 3, "output": 5},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractTokens([]byte(tc.body))
			if !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Errorf("tokens = %v, want %v", got, tc.want)
			}
		})
	}
}
