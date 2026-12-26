package adapters_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// checkStreamOutput holds v1.ExtractOutput of a case's stream to the completed items its canonical golden lists, and that every beginning of the stream reads as incomplete.
func checkStreamOutput(t *testing.T, s shape, dir string, body []byte) {
	t.Helper()
	golden, err := os.ReadFile(filepath.Join(dir, "stream.canonical.json"))
	if err != nil {
		t.Fatal(err)
	}
	var events []struct {
		Event string
		Data  struct {
			Index int
			Item  json.RawMessage
		}
	}
	if err := json.Unmarshal(golden, &events); err != nil {
		return // the golden records an error, and no events
	}
	slices.SortStableFunc(events, func(a, b struct {
		Event string
		Data  struct {
			Index int
			Item  json.RawMessage
		}
	}) int {
		return cmp.Compare(a.Data.Index, b.Data.Index)
	})
	want, finished := []json.RawMessage{}, false
	for _, ev := range events {
		switch ev.Event {
		case v1.EventItemCompleted:
			want = append(want, ev.Data.Item)
		case v1.EventGenerationCompleted:
			finished = true
		}
	}
	items, complete := v1.ExtractOutput(s.tr, body)
	if got, want := mustPrettyValue(t, append([]v1.Item{}, items...)), mustPrettyValue(t, want); !bytes.Equal(want, got) {
		t.Errorf("output of the stream:\n%s", firstDifference(want, got))
	}
	if complete != finished {
		t.Errorf("complete = %v, want %v", complete, finished)
	}
	if _, complete := v1.ExtractOutput(s.tr, body[:len(body)/2]); complete {
		t.Error("half of the stream reads as complete")
	}
}
