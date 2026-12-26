package anthropic

import (
	"strings"
	"testing"
)

type asyncToolsCase struct {
	name, members string
	want          bool
}

func (tc asyncToolsCase) body() []byte { return []byte(`{"model":"m",` + tc.members + `}`) }

func asyncToolsCases() []asyncToolsCase {
	const (
		call    = `{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]}`
		first   = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a"}]}`
		again   = `{"role":"user","content":[{"type":"text","text":"x"},{"type":"tool_result","tool_use_id":"t1","content":"b"}]}`
		reply   = `{"role":"assistant","content":"ok"}`
		spaced  = `{"role":"user","content":[{"Type":"tool_result", "Tool_Use_ID" : "t1","content":"a"}]}`
		withTag = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a","status":"STATUS"}]}`
	)
	status := func(s string) string {
		return `"messages":[` + call + `,` + withTag[:len(withTag)-len(`STATUS"}]}`)] + s + `"}]}]`
	}
	return []asyncToolsCase{
		{"wait tool", `"tools":[{"name":"f"},{"type":"wait_20261101","name":"wait"}]`, true},
		{"wait tool of a later version", `"tools":[{"type":"wait_20280101","name":"wait"}]`, true},
		{"custom tool named wait", `"tools":[{"name":"wait"},{"type":"custom","name":"wait"}]`, false},
		{"other vendor tool", `"tools":[{"type":"bash_20250124","name":"bash"}]`, false},
		{"running result", status("running"), true},
		{"first result completed", status("completed"), false},
		{"first result failed", status("failed"), false},
		{"late result", `"messages":[` + call + `,` + first + `,` + reply + `,` + again + `]`, true},
		{"late result after a completed one", status("completed")[:len(status("completed"))-1] + `,` + reply + `,` + again + `]`, true},
		{"one result per call", `"messages":[` + call + `,` + first + `,{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2"}]}]`, false},
		{"id used by a second call", `"messages":[` + call + `,` + first + `,` + call + `,` + again + `]`, false},
		{"results without an id", `"messages":[{"role":"user","content":[{"type":"tool_result"},{"type":"tool_result"}]}]`, false},
		{"words of the feature in text", `"messages":[{"role":"user","content":[{"type":"text","text":"\"status\":\"running\" wait_20261101","status":"running"}]}]`, false},
		{"a result quoted inside a result", `"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"tool_result","tool_use_id":"t1","status":"running"}]}]}]`, false},
		{"escaped key", `"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","st\u0061tus":"running"}]}]`, true},
		{"escaped values", `"messages":[{"role":"user","content":[{"type":"tool\u005fresult","tool_use_id":"t1","status":"r\u0075nning"}]}]`, true},
		{"escaped key, not async", `"messages":[{"role":"user","content":[{"type":"text","t\u0065xt":"hi"}]}]`, false},
		{"members of other types", `"tools":{},"messages":[null,5,{"content":null},{"content":[null,"x",{"type":5}]}]`, false},
		{"no tools", `"messages":[{"role":"user","content":"hi"}]`, false},
		{"late result with spaces and keys in another case", `"messages":[` + call + `,` + spaced + `,` + reply + `,` + again + `]`, true},
		{"late result with a long s in the key", `"messages":[` + call + `,` + strings.Replace(first, "tool_use_id", "tool_u\u017fe_id", 1) + `,` + reply + `,` + again + `]`, true},
		{"late result with an escaped long s in the key", `"messages":[` + call + `,` + strings.Replace(first, "tool_use_id", `tool_u\u017fe_id`, 1) + `,` + reply + `,` + again + `]`, true},
		{"late result with an escaped key", `"messages":[` + call + `,` + strings.Replace(first, "tool_use_id", `tool\u005fuse_id`, 1) + `,` + reply + `,` + again + `]`, true},
		{"late result with an escaped id", `"messages":[` + call + `,` + strings.Replace(first, `:"t1"`, `:"t\u0031"`, 1) + `,` + reply + `,` + again + `]`, true},
		{"escaped wait tool", `"tools":[{"type":"w\u0061it_20261101","name":"wait"}]`, true},
		{"escapes of other characters", `"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"\u003cb\u003e \u001b[0m \u0416"}]}]`, false},
		{"marks quoted in text", `"messages":[{"role":"user","content":"{\"status\":\"running\",\"type\":\"wait_20261101\"}"}]`, false},
	}
}

func TestUsesAsyncTools(t *testing.T) {
	for _, tc := range asyncToolsCases() {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body()
			if got := UsesAsyncTools(body); got != tc.want {
				t.Errorf("UsesAsyncTools = %v, want %v: %s", got, tc.want, body)
			}
		})
	}
	if UsesAsyncTools([]byte(`{"tools":[`)) || UsesAsyncTools([]byte(`null`)) {
		t.Error("a body that is not a JSON object uses async tools")
	}
}

// FuzzUsesAsyncTools checks that the plain search in front of the structural read changes no answer.
func FuzzUsesAsyncTools(f *testing.F) {
	for _, tc := range asyncToolsCases() {
		f.Add(tc.body())
	}
	f.Add(claudeCodeRequest(16 << 10))
	f.Fuzz(func(t *testing.T, body []byte) {
		if got, want := UsesAsyncTools(body), readsAsyncTools(body); got != want {
			t.Errorf("UsesAsyncTools = %v, want %v as its structure says: %q", got, want, body)
		}
	})
}

func BenchmarkUsesAsyncTools(b *testing.B) {
	body := claudeCodeRequest(400 << 10)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if UsesAsyncTools(body) {
			b.Fatal("found async tools in a body without them")
		}
	}
}
