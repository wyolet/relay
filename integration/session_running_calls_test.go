//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// With capture off, a session shows the one call its newest canonical request reported as running, a request in another shape leaves it, and none once it is reported as finished.
func TestIntegration_SessionRunningCalls(t *testing.T) {
	t.Parallel()
	st := newSessionStack(t, "")
	userID := st.seedUser("running-calls")
	_, bearer := st.keyAnswer(t, http.StatusCreated, "/api/keys", `{"metadata":{"name":"running-calls"},"spec":{"principal":{"kind":"user","id":"`+userID+`"},"payloadLoggingEnabled":false}}`)
	send := func(path, body string, records int) string {
		t.Helper()
		st.infer(t, path, body, map[string]string{"Authorization": "Bearer " + bearer, "X-WR-Session": "chat"})
		return st.waitForRecords(t, records)[0].LaneAccountID
	}
	const input = `{"type":"message","role":"user","content":"go"},
		{"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"command\":\"private\"}"},
		{"type":"function_call","call_id":"c2","name":"shell","arguments":"{\"command\":\"private\"}"},
		{"type":"function_call_output","call_id":"c1","status":"completed","output":"private"},
		{"type":"function_call_output","call_id":"c2","status":"in_progress","running_seconds":600,"silent_seconds":240,"output":"private"}`
	canonical := func(items string) string { return `{"model":"test-model","input":[` + items + `]}` }

	accountID := send("/v1/generate", canonical(input), 1)
	read := func(want string) {
		t.Helper()
		got := getJSON[struct {
			RunningCalls json.RawMessage `json:"running_calls"`
		}](t, st.adminDo, "/api/sessions/"+url.PathEscape(accountID)+"/chat")
		if string(got.RunningCalls) != want {
			t.Errorf("running_calls = %s, want %s", got.RunningCalls, want)
		}
	}
	const running = `[{"call_id":"c2","status":"in_progress","running_seconds":600,"silent_seconds":240}]`
	read(running)
	send("/v1/chat/completions", `{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`, 2)
	read(running)
	send("/v1/generate", canonical(input+`,{"type":"function_call_output","call_id":"c2","status":"completed","output":"private"}`), 3)
	read(`[]`)

	if _, raw := st.adminDo(http.MethodGet, "/api/usage/events", ""); strings.Contains(string(raw), "running_calls") || strings.Contains(string(raw), "private") {
		t.Errorf("usage events tell about calls: %s", raw)
	}
}
