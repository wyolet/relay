package v1

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func requestWithSession(session string) []byte {
	return []byte(`{"model":"x","input":"hi","session_config":` + session + `}`)
}

func TestSessionConfig_RoundTrip(t *testing.T) {
	const wire = `{"id":"01a2b073-3cd3-7aaa-b43f-7bed65f0006b","parent_id":"01a2a9f0-51c8-7e02-9d1a-3f0c4be27a10","last_message_id":"msg_01XFDUDYJgAACzvnptvVoYEL","seq":21,"title":"Fix the login redirect","metadata":{"project":"scarlet"}}`
	want := &SessionConfig{
		ID: "01a2b073-3cd3-7aaa-b43f-7bed65f0006b", ParentID: "01a2a9f0-51c8-7e02-9d1a-3f0c4be27a10",
		LastMessageID: "msg_01XFDUDYJgAACzvnptvVoYEL", Seq: new(int64(21)),
		Title: new("Fix the login redirect"), Metadata: map[string]string{"project": "scarlet"},
	}
	first, err := Parse(requestWithSession(wire))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, first.SessionConfig); diff != "" {
		t.Errorf("parsed (-want +got):\n%s", diff)
	}
	body, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(first, second); diff != "" {
		t.Errorf("read again (-first +second):\n%s", diff)
	}

	var decoded SessionConfig
	if err := json.Unmarshal([]byte(wire), &decoded); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(*want, decoded); diff != "" {
		t.Errorf("json.Unmarshal (-want +got):\n%s", diff)
	}
}

func TestParse_SessionConfig(t *testing.T) {
	long := strings.Repeat("x", 1024)
	keys := make([]string, 16)
	metadata := map[string]string{}
	for i := range keys {
		k, v := fmt.Sprintf("%02d%s", i, strings.Repeat("k", 62)), strings.Repeat("v", 256)
		keys[i], metadata[k] = fmt.Sprintf("%q:%q", k, v), v
	}
	for _, tc := range []struct {
		name, session string
		want          *SessionConfig
	}{
		{"null", `null`, nil},
		{"null fields count as left out", `{"id":"s","parent_id":null,"last_message_id":null,"seq":null,"title":null,"metadata":null}`, &SessionConfig{ID: "s"}},
		{"an empty title and empty metadata are kept", `{"id":"s","title":"","metadata":{}}`, &SessionConfig{ID: "s", Title: new(""), Metadata: map[string]string{}}},
		{"unknown fields are ignored", `{"id":"s","later":1}`, &SessionConfig{ID: "s"}},
		{"seq 0 is a value", `{"id":"s","seq":0}`, &SessionConfig{ID: "s", Seq: new(int64(0))}},
		{"negative seq", `{"id":"s","seq":-1}`, &SessionConfig{ID: "s"}},
		{"fractional seq", `{"id":"s","seq":1.5}`, &SessionConfig{ID: "s"}},
		{"string seq", `{"id":"s","seq":"x"}`, &SessionConfig{ID: "s"}},
		{"seq past int64", `{"id":"s","seq":9223372036854775808}`, &SessionConfig{ID: "s"}},
		{"numeric last_message_id", `{"id":"s","last_message_id":7}`, &SessionConfig{ID: "s"}},
		{"empty last_message_id", `{"id":"s","last_message_id":""}`, &SessionConfig{ID: "s"}},
		{"NUL in last_message_id", `{"id":"s","last_message_id":"a\u0000"}`, &SessionConfig{ID: "s"}},
		{"longest last_message_id", `{"id":"s","last_message_id":"` + long + `"}`, &SessionConfig{ID: "s", LastMessageID: long}},
		{"last_message_id over the limit", `{"id":"s","last_message_id":"` + long + `x"}`, &SessionConfig{ID: "s"}},
		{
			"every string at its limit", `{"id":"` + long[:256] + `","parent_id":"` + long[:256] + `","title":"` + long[:512] + `","metadata":{` + strings.Join(keys, ",") + `}}`,
			&SessionConfig{ID: long[:256], ParentID: long[:256], Title: new(long[:512]), Metadata: metadata},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(requestWithSession(tc.session))
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, got.SessionConfig); diff != "" {
				t.Errorf("session_config (-want +got):\n%s", diff)
			}
		})
	}
}

func TestParse_SessionConfigErrors(t *testing.T) {
	long := strings.Repeat("x", 513)
	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf(`"k%d":""`, i)
	}
	for _, tc := range []struct{ name, session, field string }{
		{"a string", `"s"`, "session_config:"},
		{"an array", `[]`, "session_config:"},
		{"no id", `{}`, "session_config.id:"},
		{"null id", `{"id":null}`, "session_config.id:"},
		{"empty id", `{"id":""}`, "session_config.id:"},
		{"numeric id", `{"id":5}`, "session_config.id:"},
		{"long id", `{"id":"` + long[:257] + `"}`, "session_config.id:"},
		{"long id in multi-byte characters", `{"id":"` + strings.Repeat("é", 129) + `"}`, "session_config.id:"},
		{"NUL in id", `{"id":"a\u0000b"}`, "session_config.id:"},
		{"empty parent_id", `{"id":"s","parent_id":""}`, "session_config.parent_id:"},
		{"numeric parent_id", `{"id":"s","parent_id":5}`, "session_config.parent_id:"},
		{"long parent_id", `{"id":"s","parent_id":"` + long[:257] + `"}`, "session_config.parent_id:"},
		{"numeric title", `{"id":"s","title":5}`, "session_config.title:"},
		{"long title", `{"id":"s","title":"` + long + `"}`, "session_config.title:"},
		{"metadata string", `{"id":"s","metadata":"m"}`, "session_config.metadata:"},
		{"metadata number value", `{"id":"s","metadata":{"a":1}}`, "session_config.metadata:"},
		{"metadata null value", `{"id":"s","metadata":{"a":null}}`, "session_config.metadata:"},
		{"too many metadata keys", `{"id":"s","metadata":{` + strings.Join(many, ",") + `}}`, "session_config.metadata:"},
		{"long metadata key", `{"id":"s","metadata":{"` + long[:65] + `":""}}`, "session_config.metadata:"},
		{"long metadata value", `{"id":"s","metadata":{"a":"` + long[:257] + `"}}`, "session_config.metadata:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(requestWithSession(tc.session))
			if got != nil || err == nil {
				t.Fatalf("Parse = %+v, %v; want an error", got, err)
			}
			if !strings.HasPrefix(err.Error(), tc.field) || strings.Contains(err.Error(), "xxx") {
				t.Errorf("error %q; want it to name %q and quote no value", err, tc.field)
			}
		})
	}
}
