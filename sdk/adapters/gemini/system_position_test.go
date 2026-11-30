package gemini

import (
	"bytes"
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// Contents have no system role, so a later system message is a wrapped user turn wherever it stands. Its bytes, and those of every turn before it, stay the same as the conversation grows, so the implicit prefix cache keeps matching.
func TestSerializeRequest_LaterSystemKeepsItsBytes(t *testing.T) {
	steps := [][]v1.Item{
		{textMsg(v1.RoleUser, "a"), textMsg(v1.RoleSystem, "after a user turn")},
		{textMsg(v1.RoleUser, "a"), textMsg(v1.RoleSystem, "after a user turn"), textMsg(v1.RoleAssistant, "b"), textMsg(v1.RoleDeveloper, "after a model turn")},
		{textMsg(v1.RoleUser, "a"), textMsg(v1.RoleSystem, "after a user turn"), textMsg(v1.RoleAssistant, "b"), textMsg(v1.RoleDeveloper, "after a model turn"), textMsg(v1.RoleUser, "c")},
	}
	var prev []json.RawMessage
	for i, input := range steps {
		var contents []json.RawMessage
		if err := json.Unmarshal(serializeWire(t, &v1.Request{Model: v1.ModelRefs{"gemini-test"}, Instructions: "sys", Input: input})["contents"], &contents); err != nil {
			t.Fatal(err)
		}
		if len(contents) < len(prev) {
			t.Fatalf("step %d: %d contents, fewer than the %d before", i, len(contents), len(prev))
		}
		for j := range prev {
			if !bytes.Equal(prev[j], contents[j]) {
				t.Errorf("step %d: content %d changed:\n%s\nwant\n%s", i, j, contents[j], prev[j])
			}
		}
		prev = contents
	}
	for j, text := range map[int]string{1: "after a user turn", 3: "after a model turn"} {
		text, _ := json.Marshal(v1.WrapSystemMarker(text))
		if want := `{"role":"user","parts":[{"text":` + string(text) + `}]}`; string(prev[j]) != want {
			t.Errorf("content %d = %s, want %s", j, prev[j], want)
		}
	}
}
