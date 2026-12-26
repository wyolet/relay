package inference

import (
	"net/http"
	"testing"

	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/usage"
)

func sessionsOf(t *testing.T, events []usage.Event) []usage.Session {
	t.Helper()
	found, err := usage.Sessions(events, usage.SessionQuery{})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// Requests that name no session leave records with a response id and no session: relay makes up no id and takes none from the answer.
func TestSessions_NoneWithoutAnIDFromTheClient(t *testing.T) {
	var events []usage.Event
	for _, shape := range []adapters.Name{adapters.Canonical, adapters.OpenAI, adapters.OpenAIResponses, adapters.Anthropic} {
		d, pr, recorded, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
		if w := post(d, pr, shape, idRequest(shape, false)); w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", shape, w.Code, w.Body)
		}
		ev := recorded.next(t)
		if ev.ResponseID == "" || ev.SessionID != "" || ev.LaneAccountID == "" {
			t.Errorf("%s: response_id %q, session_id %q, account %q, want a response id and an account alone", shape, ev.ResponseID, ev.SessionID, ev.LaneAccountID)
		}
		events = append(events, ev)
	}
	if found := sessionsOf(t, events); len(found) != 0 {
		t.Errorf("sessions = %+v, want none", found)
	}
}

// An anonymous proxied request keeps its session id on the record and is in no session, for it ran in no account.
func TestSessions_NoneForAnAnonymousRequest(t *testing.T) {
	d, _, recorded, _ := sessionDeps(t, adapters.Anthropic, http.StatusOK, sessionReply[adapters.Anthropic])
	headers := headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", "s1")
	w := sendAs(d, adapters.Anthropic, headers, idRequest(adapters.Anthropic, false), asProxied)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	ev := recorded.next(t)
	if ev.SessionID != "s1" || ev.LaneAccountID != "" {
		t.Errorf("session_id %q in account %q, want s1 and no account", ev.SessionID, ev.LaneAccountID)
	}
	if found := sessionsOf(t, []usage.Event{ev}); len(found) != 0 {
		t.Errorf("sessions = %+v, want none", found)
	}
}
