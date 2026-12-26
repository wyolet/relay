//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/app/settings/settingstest"
	"github.com/wyolet/relay/pkg/payload"
	"github.com/wyolet/relay/pkg/payload/sessiontest"
)

// payloadMemory is the payload store of a stack: request capture writes to it and the control API reads several records at once from it.
type payloadMemory struct {
	mu      sync.Mutex
	records map[string]payload.Record
}

func (m *payloadMemory) Write(r payload.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[r.RequestID] = r
	return nil
}

func (m *payloadMemory) Get(_ context.Context, requestID string) (payload.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.records[requestID]
	if !ok {
		return payload.Record{}, payload.ErrNotFound
	}
	return r, nil
}

func (m *payloadMemory) GetBatch(_ context.Context, requestIDs []string) (map[string]payload.BatchResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := map[string]payload.BatchResult{}
	for _, id := range requestIDs {
		if r, ok := m.records[id]; ok {
			found[id] = payload.BatchResult{Record: r}
		}
	}
	return found, nil
}

// capturePayloads stores the bodies of the stack's requests whose account or key asks for it.
func (s *stack) capturePayloads(t *testing.T) {
	t.Helper()
	src := settingstest.Sections(map[string]any{settings.SectionPayloadLogging: &settings.PayloadLogging{Enabled: true, MaxBytes: 1 << 20}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctl := payloadlog.NewController(src, func(context.Context, settings.PayloadLogging) (payloadlog.Sink, error) {
		cancel() // Run returns once these settings are applied.
		return s.payloads, nil
	}, payloadlog.EmitterOptions{}, slog.New(slog.DiscardHandler))
	t.Cleanup(ctl.Close)
	ctl.Run(ctx)
	s.lifecycle.RegisterHook(payloadlog.NewPayloadHook(ctl))
	s.lifecycle.RegisterStreamObserver(payloadlog.NewStreamPayloadFactory(ctl))
	s.lifecycle.RegisterCollector(payloadlog.NewSinkCollector(ctl.Emitter()))
}

func (m *payloadMemory) waitFor(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		m.mu.Lock()
		stored := len(m.records)
		m.mu.Unlock()
		if stored == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d captured records, want %d", stored, n)
		}
	}
}

type readTurn struct {
	Content, Shape string
	Seq            int64
	Messages       []json.RawMessage
	Reply          []struct {
		Type    string
		Content []struct{ Text string }
	}
}

// Two captured requests and one that is not: the turns are in the order they were started, and only a reader of the logs gets the messages.
func TestIntegration_SessionTurns(t *testing.T) {
	t.Parallel()
	st := newSessionStack(t, "rbac")
	st.capturePayloads(t)
	roles := seedBuiltinRoles(t, st)
	projectID := st.mkProject(t, "turns-project", st.mkTeam(t, "turns"))
	users := map[string]string{}
	for _, name := range []string{"asker", "viewer", "stranger"} {
		users[name] = st.seedLogin(t, "turns-"+name, "pw-"+name)
	}
	st.bindRole(t, "turns-asker", roles["developer"].Meta.ID, users["asker"], "project", projectID)
	st.bindRole(t, "turns-viewer", roles["viewer"].Meta.ID, users["viewer"], "project", projectID)
	if err := st.reload(context.Background()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	accountID := st.accountAt(t, "member:project:"+projectID+":"+users["asker"])
	key := func(name, capture string) string {
		_, bearer := st.keyAnswer(t, http.StatusCreated, "/api/keys", `{"metadata":{"name":"`+name+`"},"spec":{"principal":{"kind":"user","id":"`+users["asker"]+`"},"accountId":"`+accountID+`","payloadLoggingEnabled":`+capture+`}}`)
		return bearer
	}
	captured, uncaptured := key("turns-captured", "true"), key("turns-uncaptured", "false")

	st.infer(t, "/v1/generate", `{"model":"test-model","input":"one","session_config":{"id":"chat","seq":5}}`, map[string]string{"Authorization": "Bearer " + captured})
	st.infer(t, "/v1/generate", `{"model":"test-model","input":[{"type":"message","role":"user","content":"one"},{"type":"message","role":"user","content":"two"}],"session_config":{"id":"chat","seq":3}}`, map[string]string{"Authorization": "Bearer " + captured})
	st.infer(t, "/v1/generate", `{"model":"test-model","input":"three","session_config":{"id":"chat","seq":3}}`, map[string]string{"Authorization": "Bearer " + uncaptured})
	st.waitForRecords(t, 3)
	st.payloads.waitFor(t, 2)

	path := "/api/sessions/" + url.PathEscape(accountID) + "/chat"
	readers := map[string]apiGet{"admin": st.adminDo}
	for name := range users {
		readers[name] = st.login(t, "turns-"+name, "pw-"+name).do
	}
	for who, want := range map[string][]string{
		"admin":  {"available", "available", "not_captured"},
		"asker":  {"available", "available", "not_captured"},
		"viewer": {"no_access", "no_access", "no_access"},
	} {
		t.Run(who, func(t *testing.T) {
			got := getJSON[struct {
				Requests int64
				Turns    []readTurn
			}](t, readers[who], path)
			if got.Requests != 3 || len(got.Turns) != 3 {
				t.Fatalf("%d requests and %d turns, want 3 of both", got.Requests, len(got.Turns))
			}
			for i, turn := range got.Turns {
				if turn.Content != want[i] || turn.Seq != []int64{5, 3, 3}[i] || turn.Shape != "canonical" {
					t.Errorf("turn %d: content %q, seq %d, shape %q, want %q", i, turn.Content, turn.Seq, turn.Shape, want[i])
				}
				if turn.Content != "available" {
					if turn.Messages != nil || turn.Reply != nil {
						t.Errorf("turn %d says %s and has messages %s, reply %+v", i, turn.Content, turn.Messages, turn.Reply)
					}
					continue
				}
				if len(turn.Messages) != i+1 || len(turn.Reply) != 1 || turn.Reply[0].Type != "message" || turn.Reply[0].Content[0].Text != "hi" {
					t.Errorf("turn %d: messages %s, reply %+v, want %d messages and the answer", i, turn.Messages, turn.Reply, i+1)
				}
			}
		})
	}
	if code, raw := readers["stranger"](http.MethodGet, path, ""); code != http.StatusNotFound {
		t.Errorf("stranger: %d: %s", code, raw)
	}
}

// A session of five turns with a repeated "yes", a title request in between and a fork, all captured: each message is returned once, and the fork returns what it added.
func TestIntegration_SessionTurnsReturnOnlyNewMessages(t *testing.T) {
	t.Parallel()
	st := newSessionStack(t, "")
	st.capturePayloads(t)
	userID := st.seedUser("only-new")
	_, bearer := st.keyAnswer(t, http.StatusCreated, "/api/keys", `{"metadata":{"name":"only-new"},"spec":{"principal":{"kind":"user","id":"`+userID+`"},"payloadLoggingEnabled":true}}`)

	user := func(text string) string { return `{"type":"message","role":"user","content":"` + text + `"}` }
	const reply = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}`
	sent := 0
	send := func(session, last string, messages ...string) {
		t.Helper()
		st.infer(t, "/v1/generate", `{"model":"test-model","input":[`+strings.Join(messages, ",")+`],"session_config":{"id":"`+session+`","last_message_id":"`+last+`"}}`, map[string]string{"Authorization": "Bearer " + bearer})
		sent++
		st.waitForRecords(t, sent)
	}
	history := []string{user("plan")}
	send("chat", "", history...)
	send("chat", "", user("write a title for: plan"))
	for _, text := range []string{"yes", "yes", "thanks", "wait"} {
		history = append(history, reply, user(text))
		send("chat", "", history...)
	}
	records := st.waitForRecords(t, sent)
	st.payloads.waitFor(t, sent)
	newest := records[0]
	send("fork", newest.ResponseID, append(slices.Clone(history), reply, user("another way"))...)
	st.payloads.waitFor(t, sent)

	read := func(session string) (messages, bases []string) {
		t.Helper()
		got := getJSON[struct {
			Turns []struct {
				BaseRequestID string `json:"base_request_id"`
				Messages      []struct{ Content json.RawMessage }
			}
		}](t, st.adminDo, "/api/sessions/"+url.PathEscape(newest.LaneAccountID)+"/"+session)
		for _, turn := range got.Turns {
			bases = append(bases, turn.BaseRequestID)
			for _, m := range turn.Messages {
				messages = append(messages, string(m.Content))
			}
		}
		return messages, bases
	}
	messages, _ := read("chat")
	if want := []string{`"plan"`, `"write a title for: plan"`, `"yes"`, `"yes"`, `"thanks"`, `"wait"`}; !slices.Equal(messages, want) {
		t.Errorf("messages of the session = %s, want %s", messages, want)
	}
	messages, bases := read("fork")
	if !slices.Equal(messages, []string{`"another way"`}) || !slices.Equal(bases, []string{newest.RequestID}) {
		t.Errorf("fork: messages %s against %v, want what it added against %s", messages, bases, newest.RequestID)
	}
}

// A recorded session whose marks move, its second turn not captured: every message is returned once, and the captured requests are kept as they were sent.
func TestIntegration_SessionTurnsAcrossAGap(t *testing.T) {
	t.Parallel()
	session := sessiontest.All(t)["canonical"]
	st := newStackAuthz(t, "")
	st.recordUsage(t)
	st.capturePayloads(t)
	var answered atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(session.Turns[answered.Add(1)-1].Answer())
	}))
	t.Cleanup(upstream.Close)
	st.seedHappyPath(upstream.URL, "sk-mock-upstream-key")
	userID := st.seedUser("gap")
	key := func(name, capture string) string {
		_, bearer := st.keyAnswer(t, http.StatusCreated, "/api/keys", `{"metadata":{"name":"`+name+`"},"spec":{"principal":{"kind":"user","id":"`+userID+`"},"payloadLoggingEnabled":`+capture+`}}`)
		return bearer
	}
	captured, uncaptured := key("gap-captured", "true"), key("gap-uncaptured", "false")

	var requests []string
	for i, turn := range session.Turns {
		requests = append(requests, `{"session_config":{"id":"chat"},`+strings.TrimPrefix(string(turn.Request), "{"))
		st.infer(t, session.Path, requests[i], map[string]string{"Authorization": "Bearer " + []string{captured, uncaptured, captured}[i]})
		st.waitForRecords(t, i+1)
	}
	st.payloads.waitFor(t, 2)

	accountID := st.waitForRecords(t, 3)[0].LaneAccountID
	got := getJSON[struct {
		Turns []struct {
			RequestID string `json:"request_id"`
			Content   string
			Messages  []json.RawMessage
		}
	}](t, st.adminDo, "/api/sessions/"+url.PathEscape(accountID)+"/chat")
	if len(got.Turns) != 3 {
		t.Fatalf("%d turns, want 3", len(got.Turns))
	}
	for i, turn := range got.Turns {
		if i == 1 {
			if turn.Content != "not_captured" || turn.Messages != nil {
				t.Errorf("second turn = %+v, want not_captured without messages", turn)
			}
			continue
		}
		var messages []string
		for _, m := range turn.Messages {
			messages = append(messages, string(m))
		}
		if want := session.Turns[i].Messages(t, session.Turns[i].NewAfterGap); !slices.Equal(messages, want) {
			t.Errorf("messages of turn %d = %s, want %s", i+1, messages, want)
		}
		log := getJSON[struct {
			Payload struct {
				RequestBody string `json:"request_body"`
			}
		}](t, st.adminDo, "/api/logs/"+turn.RequestID)
		if log.Payload.RequestBody != requests[i] {
			t.Errorf("/logs of turn %d = %s, want the request as sent", i+1, log.Payload.RequestBody)
		}
	}
}
