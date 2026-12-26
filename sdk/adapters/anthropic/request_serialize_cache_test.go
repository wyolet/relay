package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/google/go-cmp/cmp"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// repeat returns n items built by item, which gets 1 to n.
func repeat(n int, item func(i int) v1.Item) []v1.Item {
	var out []v1.Item
	for i := range n {
		out = append(out, item(i+1))
	}
	return out
}

func call(i int) v1.Item {
	return &v1.FunctionCall{CallID: fmt.Sprintf("c%d", i), Name: "read", Arguments: `{}`}
}

func result(i int) v1.Item {
	return &v1.FunctionCallOutput{CallID: fmt.Sprintf("c%d", i), Output: "ok"}
}

// breakpoints lists the marked places of a Messages body in prompt order: tools/i, system/i, then message/block.
func breakpoints(t *testing.T, wire []byte) []string {
	t.Helper()
	type block struct {
		CacheControl json.RawMessage `json:"cache_control"`
	}
	var b struct {
		Tools    []block         `json:"tools"`
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(wire, &b); err != nil {
		t.Fatal(err)
	}
	var out []string
	add := func(section string, blocks []block) {
		for i, bl := range blocks {
			if bl.CacheControl != nil {
				out = append(out, fmt.Sprintf("%s/%d", section, i))
			}
		}
	}
	addContent := func(section string, content json.RawMessage) {
		if !bytes.HasPrefix(content, []byte("[")) {
			return
		}
		var blocks []block
		if err := json.Unmarshal(content, &blocks); err != nil {
			t.Fatal(err)
		}
		add(section, blocks)
	}
	add("tools", b.Tools)
	addContent("system", b.System)
	for i, m := range b.Messages {
		addContent(strconv.Itoa(i), m.Content)
	}
	return out
}

func TestSerializeRequest_HistoryMarksTheEndOfThePreviousInput(t *testing.T) {
	imageThenEmptyText := &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "see"}, pngPart, &v1.TextPart{}}}
	for _, tc := range []struct {
		name  string
		input []v1.Item
		rules v1.WireRules
		want  []string
	}{
		{name: "first request", input: []v1.Item{userText("q1")}, want: []string{"0/0"}},
		{name: "first request of several messages", input: []v1.Item{userText("q1"), userText("q2")}, want: []string{"1/0"}},
		{name: "one user message after the reply", input: []v1.Item{userText("q1"), assistantText("a1"), userText("q2")}, want: []string{"0/0", "2/0"}},
		{
			name:  "30 messages after the reply",
			input: append([]v1.Item{userText("q1"), assistantText("a1")}, repeat(30, func(int) v1.Item { return userText("more") })...),
			want:  []string{"0/0", "31/0"},
		},
		{
			name:  "30 tool results after the reply",
			input: slices.Concat([]v1.Item{userText("q1")}, repeat(30, call), repeat(30, result)),
			want:  []string{"0/0", "2/29"},
		},
		{
			name:  "previous input ended in several tool results",
			input: slices.Concat([]v1.Item{userText("q1")}, repeat(3, call), repeat(3, result), []v1.Item{call(4), result(4)}),
			want:  []string{"2/2", "4/0"},
		},
		{name: "fork cut after a reply", input: []v1.Item{userText("q1"), assistantText("a1"), userText("q2"), assistantText("a2")}, want: []string{"2/0", "3/0"}},
		{
			name:  "reply of thinking, text and a call",
			input: []v1.Item{userText("q1"), signedThinking("plan", "SIG"), assistantText("a1"), call(1), result(1)},
			want:  []string{"0/0", "2/0"},
		},
		{
			name:  "system message sent behind the results it interrupted",
			input: []v1.Item{userText("q1"), call(1), systemText("be brief"), result(1), assistantText("a1"), userText("q2")},
			want:  []string{"3/0", "5/0"},
		},
		{
			name:  "system message in place",
			rules: v1.WireRules{SystemInPlace: true},
			input: []v1.Item{userText("q1"), systemText("be brief"), assistantText("a1"), userText("q2")},
			want:  []string{"1/0", "3/0"},
		},
		{
			name:  "unsigned reasoning is not sent, so it is no reply",
			input: []v1.Item{userText("q1"), assistantText("a1"), userText("q2"), &v1.Reasoning{Content: "hm"}, userText("q3")},
			want:  []string{"0/0", "3/0"},
		},
		{name: "empty text block at the end of the previous input", input: []v1.Item{imageThenEmptyText, assistantText("a1"), userText("q2")}, want: []string{"0/1", "2/0"}},
		{
			name:  "previous input ended in an empty message behind a thinking-only turn",
			input: []v1.Item{userText("q1"), signedThinking("plan", "SIG"), userText(""), assistantText("a1"), userText("q2")},
			want:  []string{"0/0", "4/0"},
		},
		{name: "nothing before the reply", input: []v1.Item{assistantText("a1"), userText("q1")}, want: []string{"1/0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request(input(tc.input...))
			req.CacheConfig = &v1.CacheConfig{History: true}
			got, err := AnthropicTranslator{}.SerializeRequestWithRules(req, tc.rules)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, breakpoints(t, got)); diff != "" {
				t.Errorf("breakpoints (-want +got):\n%s\n%s", diff, got)
			}
		})
	}
}

func TestSerializeRequest_PreviousInputMarkTakesOnlyAFreePlace(t *testing.T) {
	all := v1.CacheConfig{Instructions: true, Tools: true, History: true, TTL: "1h"}
	noTools := v1.CacheConfig{Instructions: true, History: true, TTL: "1h"}
	for _, tc := range []struct {
		name    string
		cache   v1.CacheConfig
		anchors []int
		want    []string
	}{
		{name: "no anchor", cache: all, want: []string{"tools/0", "system/0", "2/0", "4/0"}},
		{name: "one anchor", cache: all, anchors: []int{0}, want: []string{"tools/0", "system/0", "0/0", "4/0"}},
		{name: "anchor at the end of the previous input", cache: all, anchors: []int{2}, want: []string{"tools/0", "system/0", "2/0", "4/0"}},
		{name: "anchor at the end", cache: all, anchors: []int{4}, want: []string{"tools/0", "system/0", "2/0", "4/0"}},
		{name: "two anchors", cache: all, anchors: []int{0, 1}, want: []string{"tools/0", "system/0", "1/0", "4/0"}},
		{name: "tools off, one anchor", cache: noTools, anchors: []int{0}, want: []string{"system/0", "0/0", "2/0", "4/0"}},
		{name: "tools off, two anchors", cache: noTools, anchors: []int{0, 1}, want: []string{"system/0", "0/0", "1/0", "4/0"}},
		{name: "history off", cache: v1.CacheConfig{Instructions: true, Tools: true, TTL: "1h"}, want: []string{"tools/0", "system/0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turns := []*v1.Message{userText("q1"), assistantText("a1"), userText("q2"), assistantText("a2"), userText("q3")}
			for _, i := range tc.anchors {
				anchored(turns[i])
			}
			req := request(func(r *v1.Request, _ *v1.ModelOpts) {
				r.Instructions, r.CacheConfig = "s", &tc.cache
				r.Tools = &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{Name: "read", Parameters: json.RawMessage(`{}`)}}}
				for _, m := range turns {
					r.Input = append(r.Input, m)
				}
			})
			got, err := AnthropicTranslator{}.SerializeRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, breakpoints(t, got)); diff != "" {
				t.Errorf("breakpoints (-want +got):\n%s\n%s", diff, got)
			}
			if long := bytes.Count(got, []byte(`"ttl":"1h"`)); long != len(tc.want) {
				t.Errorf("%d of %d breakpoints have the 1h lifetime: %s", long, len(tc.want), got)
			}
		})
	}
}

// The wanted body was recorded before history marked the previous input too.
func TestSerializeRequest_OneAnchorBesideAllFlagsKeepsItsBody(t *testing.T) {
	const want = `{"model":"claude-test","system":[{"cache_control":{"type":"ephemeral"},"text":"s","type":"text"}],"messages":[{"role":"user","content":[{"cache_control":{"type":"ephemeral"},"text":"q1","type":"text"}]},{"role":"assistant","content":"a1"},{"role":"user","content":"q2"},{"role":"assistant","content":[{"id":"c1","input":{},"name":"read","type":"tool_use"}]},{"role":"user","content":[{"cache_control":{"type":"ephemeral"},"content":"ok","tool_use_id":"c1","type":"tool_result"}]}],"tools":[{"name":"read","input_schema":{},"cache_control":{"type":"ephemeral"}}],"max_tokens":4096}`
	req := request(func(r *v1.Request, _ *v1.ModelOpts) {
		r.Instructions, r.CacheConfig = "s", &v1.CacheConfig{Instructions: true, Tools: true, History: true}
		r.Tools = &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{Name: "read", Parameters: json.RawMessage(`{}`)}}}
		r.Input = []v1.Item{anchored(userText("q1")), assistantText("a1"), userText("q2"), call(1), result(1)}
	})
	got, err := AnthropicTranslator{}.SerializeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
}
