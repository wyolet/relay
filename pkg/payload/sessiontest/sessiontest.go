// Package sessiontest holds one coding session per wire shape for the tests of what stores captured bodies and what reads a session back from them. It reads nothing itself: what a session read returns is written down with each turn.
package sessiontest

import (
	"bytes"
	"embed"
	"encoding/json"
	"path"
	"strings"
	"testing"
)

//go:embed testdata/*.json
var files embed.FS

// Session is one session of a client: its requests in order, with the answer to each.
type Session struct {
	// Path is where the client sends the requests, and Shape the wire shape they are in. AnsweredIn is the shape of the answers when it is another one.
	Path       string `json:"path"`
	Shape      string `json:"shape"`
	AnsweredIn string `json:"answered_in"`
	// Headers are those the client sends; the ones that carry the session id are empty.
	Headers map[string]string `json:"headers"`
	Turns   []Turn            `json:"turns"`
}

// Turn is one request and its answer.
type Turn struct {
	Request  json.RawMessage `json:"request"`
	Response json.RawMessage `json:"response"`
	Stream   string          `json:"stream"`
	// New are the places of the messages a session read returns for the turn, NewAfterGap those when the second turn cannot be read.
	New         []int `json:"new"`
	NewAfterGap []int `json:"new_after_gap"`
}

// Answer is the body of the answer.
func (t Turn) Answer() []byte {
	if t.Response != nil {
		return t.Response
	}
	return []byte(t.Stream)
}

// All returns every session by name.
func All(t *testing.T) map[string]Session {
	t.Helper()
	entries, err := files.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]Session{}
	for _, entry := range entries {
		raw, err := files.ReadFile(path.Join("testdata", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var s Session
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		for i := range s.Turns {
			s.Turns[i].Request, s.Turns[i].Response = compact(t, s.Turns[i].Request), compact(t, s.Turns[i].Response)
		}
		sessions[strings.TrimSuffix(entry.Name(), ".json")] = s
	}
	return sessions
}

func compact(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	if raw == nil {
		return nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Messages returns the messages of the request at the given places, as sent. An input that is one string is its only message.
func (t Turn) Messages(tb testing.TB, places []int) []string {
	tb.Helper()
	var body struct {
		Messages, Contents, Input json.RawMessage
	}
	if err := json.Unmarshal(t.Request, &body); err != nil {
		tb.Fatal(err)
	}
	list := body.Input
	for _, other := range []json.RawMessage{body.Messages, body.Contents} {
		if other != nil {
			list = other
		}
	}
	messages := []json.RawMessage{list}
	if list[0] == '[' {
		if err := json.Unmarshal(list, &messages); err != nil {
			tb.Fatal(err)
		}
	}
	picked := []string{}
	for _, at := range places {
		picked = append(picked, string(messages[at]))
	}
	return picked
}
