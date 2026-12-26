package inference

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/clientprofile"
	"github.com/wyolet/relay/pkg/usage"
)

const (
	agentUA     = "claude-cli/2.1.278 (external, sdk-cli)"
	threadUA    = "codex_exec/0.153.4 (Mac OS 27.0.0; arm64)"
	terminalUA  = "opencode/1.17.11 ai-sdk/provider-utils/4.0.23"
	terminal2UA = "opencode/latest/2.6.7/opencode"
)

// headerSession is what a usage record says about a session named by headers: extra is extras.session_id.
type headerSession struct{ id, parent, extra string }

func headerSessionOf(ev usagelog.Event) headerSession {
	return headerSession{ev.SessionID, ev.SessionParentID, ev.Extras["session_id"]}
}

func headersOf(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(pairs); i += 2 {
		h.Set(pairs[i], pairs[i+1])
	}
	return h
}

// clientRequests are the headers of one conversation of each client with its subagents, and a second one with a teammate of the same agent id.
var clientRequests = []struct {
	name    string
	headers http.Header
	want    headerSession
}{
	{"main", headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", "s1"), headerSession{"s1", "", "s1"}},
	{"subagent", headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", "s1", "X-Claude-Code-Agent-Id", "reviewer"), headerSession{"s1/reviewer", "s1", "s1"}},
	{"nested subagent", headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", "s1", "X-Claude-Code-Agent-Id", "a2", "X-Claude-Code-Parent-Agent-Id", "reviewer"), headerSession{"s1/a2", "s1/reviewer", "s1"}},
	{"same teammate, other session", headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", "s2", "X-Claude-Code-Agent-Id", "reviewer"), headerSession{"s2/reviewer", "s2", "s2"}},
	{"thread", headersOf("User-Agent", threadUA, "Session-Id", "c1", "Thread-Id", "c1"), headerSession{"c1", "", "c1"}},
	{"thread's subagent", headersOf("User-Agent", threadUA, "Session-Id", "c1", "Thread-Id", "c2", "X-Codex-Parent-Thread-Id", "c1"), headerSession{"c2", "c1", "c1"}},
	{"terminal", headersOf("User-Agent", terminalUA, "X-Session-Id", "ses_1", "X-Session-Affinity", "ses_1"), headerSession{"ses_1", "", "ses_1"}},
	{"terminal's subagent", headersOf("User-Agent", terminalUA, "X-Session-Id", "ses_2", "X-Session-Affinity", "ses_2", "X-Parent-Session-Id", "ses_1"), headerSession{"ses_2", "ses_1", "ses_2"}},
	{"terminal 2", headersOf("User-Agent", terminal2UA, "X-Opencode-Session-Id", "ses_3", "X-Session-Id", "ses_3", "X-Session-Affinity", "ses_3", "X-Opencode-Session", "ses_3"), headerSession{"ses_3", "", "ses_3"}},
	{"terminal 2's subagent", headersOf("User-Agent", terminal2UA, "X-Opencode-Session-Id", "ses_4", "X-Opencode-Parent-Session-Id", "ses_3", "X-Session-Id", "ses_3", "X-Session-Affinity", "ses_3", "X-Parent-Session-Id", "ses_3", "X-Opencode-Session", "ses_3"), headerSession{"ses_4", "ses_3", "ses_3"}},
	{"terminal 2's fork", headersOf("User-Agent", terminal2UA, "X-Opencode-Session-Id", "ses_5", "X-Session-Id", "ses_3", "X-Session-Affinity", "ses_3", "X-Opencode-Session", "ses_3"), headerSession{"ses_5", "", "ses_3"}},
}

func productionProfiles() *clientprofile.Registry {
	return profileRegistry(clientprofile.ClaudeCode(), clientprofile.Codex(), clientprofile.OpenCode())
}

// sendAs posts body to the route of shape with headers, the client recognised as the mounted middleware does.
func sendAs(d Deps, shape adapters.Name, headers http.Header, body string, classify func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	r := classify(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	r.Header = headers.Clone()
	w := httptest.NewRecorder()
	clientprofile.Middleware(productionProfiles())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleShape(d.Specs.Spec(shape), d, w, r)
	})).ServeHTTP(w, r)
	return w
}

func asProxied(r *http.Request) *http.Request {
	return r.WithContext(WithClassification(r.Context(), Classification{Mode: ModeProxyAnonymous, UpstreamAuth: "Bearer up", UpstreamHost: "upstream"}))
}

func TestClientSession_KnownFromHeadersOnEveryShape(t *testing.T) {
	for shape, body := range inboundBodies {
		for _, mode := range []string{"normal", "proxy"} {
			t.Run(string(shape)+" "+mode, func(t *testing.T) {
				d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
				classify := asProxied
				if mode == "normal" {
					classify = func(r *http.Request) *http.Request { return withNormalContext(r, pr) }
				}
				var records []usagelog.Event
				for _, req := range clientRequests {
					if w := sendAs(d, shape, req.headers, body, classify); w.Code != http.StatusOK {
						t.Fatalf("%s: status %d: %s", req.name, w.Code, w.Body)
					}
					ev := events.next(t)
					if got := headerSessionOf(ev); got != req.want {
						t.Errorf("%s: session = %+v, want %+v", req.name, got, req.want)
					}
					records = append(records, ev)
				}

				summary, err := usage.Summarize(records, "extras.session_id")
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]int64{}
				for _, row := range summary.Rows {
					got[row.Group["extras.session_id"]] = row.Requests
				}
				if diff := cmp.Diff(map[string]int64{"s1": 3, "s2": 1, "c1": 2, "ses_1": 1, "ses_2": 1, "ses_3": 3}, got); diff != "" {
					t.Errorf("requests by extras.session_id (-want +got):\n%s", diff)
				}
			})
		}
	}
}

func TestClientSession_BodyWinsOverHeaders(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	subagent := clientRequests[1].headers
	normal := func(r *http.Request) *http.Request { return withNormalContext(r, pr) }
	for _, tc := range []struct {
		name, session string
		status        int
		want          headerSession
	}{
		{"id and parent", `{"id":"mine","parent_id":"root"}`, http.StatusOK, headerSession{"mine", "root", "s1"}},
		{"id without a parent", `{"id":"mine"}`, http.StatusOK, headerSession{"mine", "", "s1"}},
		{"null", `null`, http.StatusOK, headerSession{"s1/reviewer", "s1", "s1"}},
		{"unusable", `{"id":7}`, http.StatusBadRequest, headerSession{extra: "s1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := sendAs(d, adapters.Canonical, subagent, canonicalBody(tc.session, "sync"), normal); w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if got := headerSessionOf(events.next(t)); got != tc.want {
				t.Errorf("session = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestClientSession_OverWebSocket(t *testing.T) {
	d, pr, events, received := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	snap := d.Catalog.Current()
	srv := httptest.NewServer(clientprofile.Middleware(productionProfiles())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wsHandler(d)(w, r.WithContext(WithSnapshot(withNormalContext(r, pr).Context(), snap)))
	})))
	t.Cleanup(srv.Close)

	for _, upgrade := range []struct {
		name          string
		headers       http.Header
		want          headerSession
		wantUnderBody headerSession
	}{
		{"known client", clientRequests[1].headers, clientRequests[1].want, headerSession{"mine", "", "s1"}},
		{"any other client", withNamedSession(http.Header{}, namedSession, namedParent), headerSession{namedSession, namedParent, ""}, headerSession{id: "mine"}},
	} {
		t.Run(upgrade.name, func(t *testing.T) {
			conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: upgrade.headers})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })

			for session, want := range map[string]headerSession{
				"":              upgrade.want,
				`{"id":"mine"}`: upgrade.wantUnderBody,
			} {
				if status, frame := wsExchange(t, t.Context(), conn, "f", canonicalBody(session, "sync")); status != http.StatusOK {
					t.Fatalf("session_config %q: status %d: %s", session, status, frame)
				}
				if got := headerSessionOf(events.next(t)); got != want {
					t.Errorf("session_config %q: session = %+v, want %+v", session, got, want)
				}
			}
			for _, sent := range received() {
				if sent.Header.Get("X-WR-Session") != "" || sent.Header.Get("X-WR-Parent-Session") != "" {
					t.Errorf("the upstream received the session headers: %v", sent.Header)
				}
			}
		})
	}
}

// A header id no store can hold makes no session, and the request is answered as without one.
func TestClientSession_UnusableHeaderIDs(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	normal := func(r *http.Request) *http.Request { return withNormalContext(r, pr) }
	long, longer := strings.Repeat("x", 256), strings.Repeat("x", 257)
	for _, tc := range []struct {
		name    string
		headers http.Header
		want    headerSession
	}{
		{"256 bytes", headersOf("User-Agent", terminalUA, "X-Session-Id", long), headerSession{long, "", long}},
		{"257 bytes", headersOf("User-Agent", terminalUA, "X-Session-Id", longer), headerSession{extra: long}},
		{"257 bytes joined", headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", long[:200], "X-Claude-Code-Agent-Id", long[:56]), headerSession{extra: long[:200]}},
		{"thread too long, session fits", headersOf("User-Agent", threadUA, "Session-Id", "c1", "Thread-Id", longer), headerSession{extra: "c1"}},
		{"parent too long", headersOf("User-Agent", threadUA, "Session-Id", "c1", "Thread-Id", "c2", "X-Codex-Parent-Thread-Id", longer), headerSession{"c2", "", "c1"}},
		{"not UTF-8", headersOf("User-Agent", terminalUA, "X-Session-Id", "a\xffb"), headerSession{extra: "a\xffb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := sendAs(d, adapters.OpenAI, tc.headers, inboundBodies[adapters.OpenAI], normal); w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if got := headerSessionOf(events.next(t)); got != tc.want {
				t.Errorf("session = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestClientSession_KeptWhenTheModelIsRefused(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	body := strings.Replace(inboundBodies[adapters.OpenAI], "test-model", "missing", 1)
	w := sendAs(d, adapters.OpenAI, clientRequests[1].headers, body, func(r *http.Request) *http.Request { return withNormalContext(r, pr) })
	if w.Code < 400 {
		t.Fatalf("status %d", w.Code)
	}
	if got := headerSessionOf(events.next(t)); got != clientRequests[1].want {
		t.Errorf("session = %+v, want %+v", got, clientRequests[1].want)
	}
}

const (
	namedSession = "01a2b0c4-8f1e-7b52-9c3d-5e6f70819a2b"
	namedParent  = "01a2b073-3cd3-7aaa-b43f-7bed65f0006b"
)

// withNamedSession adds the X-WR- headers that name a session and its parent, each left out when empty.
func withNamedSession(h http.Header, session, parent string) http.Header {
	h = h.Clone()
	if session != "" {
		h.Set("X-WR-Session", session)
	}
	if parent != "" {
		h.Set("X-WR-Parent-Session", parent)
	}
	return h
}

func TestNamedSession_OnEveryShape(t *testing.T) {
	unknown := headersOf("User-Agent", "my-agent/1.0", "X-Custom", "kept")
	for shape, body := range inboundBodies {
		for _, mode := range []string{"normal", "proxy"} {
			t.Run(string(shape)+" "+mode, func(t *testing.T) {
				d, pr, events, received := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
				classify := asProxied
				if mode == "normal" {
					classify = func(r *http.Request) *http.Request { return withNormalContext(r, pr) }
				}
				if w := sendAs(d, shape, withNamedSession(unknown, namedSession, namedParent), body, classify); w.Code != http.StatusOK {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}
				if got, want := headerSessionOf(events.next(t)), (headerSession{namedSession, namedParent, ""}); got != want {
					t.Errorf("session = %+v, want %+v", got, want)
				}
				sent := received()
				if len(sent) != 1 {
					t.Fatalf("%d upstream requests, want 1", len(sent))
				}
				if got := sent[0].Header.Get("X-Custom"); got != "kept" {
					t.Errorf("the upstream received X-Custom %q, want it forwarded", got)
				}
				for name := range sent[0].Header {
					if strings.HasPrefix(strings.ToLower(name), "x-wr-") {
						t.Errorf("the upstream received %s", name)
					}
				}
			})
		}
	}
}

func TestNamedSession_FirstPresentPlaceCounts(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	unknown, subagent := headersOf("User-Agent", "my-agent/1.0"), clientRequests[1].headers
	long, longer := strings.Repeat("x", 256), strings.Repeat("x", 257)
	emptyHeaders := subagent.Clone()
	emptyHeaders.Set("X-WR-Session", "")
	emptyHeaders.Set("X-WR-Parent-Session", "")
	for _, tc := range []struct {
		name    string
		headers http.Header
		session string
		want    headerSession
	}{
		{"id alone", withNamedSession(unknown, namedSession, ""), "", headerSession{id: namedSession}},
		{"parent alone", withNamedSession(unknown, "", namedParent), "", headerSession{}},
		{"256 bytes", withNamedSession(unknown, long, long), "", headerSession{id: long, parent: long}},
		{"257 bytes", withNamedSession(unknown, longer, namedParent), "", headerSession{}},
		{"not UTF-8", withNamedSession(unknown, "a\xffb", namedParent), "", headerSession{}},
		{"parent too long", withNamedSession(unknown, namedSession, longer), "", headerSession{id: namedSession}},
		{"parent not UTF-8", withNamedSession(unknown, namedSession, "a\xffb"), "", headerSession{id: namedSession}},
		{"known client", withNamedSession(subagent, namedSession, namedParent), "", headerSession{namedSession, namedParent, "s1"}},
		{"known client's parent is not taken", withNamedSession(subagent, namedSession, ""), "", headerSession{namedSession, "", "s1"}},
		{"known client, 257 bytes", withNamedSession(subagent, longer, ""), "", headerSession{extra: "s1"}},
		{"known client, parent alone", withNamedSession(subagent, "", namedParent), "", headerSession{"s1/reviewer", "s1", "s1"}},
		{"known client, empty headers", emptyHeaders, "", headerSession{"s1/reviewer", "s1", "s1"}},
		{"body", withNamedSession(unknown, namedSession, namedParent), `{"id":"mine"}`, headerSession{id: "mine"}},
		{"body over an unusable header", withNamedSession(unknown, longer, namedParent), `{"id":"mine","parent_id":"root"}`, headerSession{id: "mine", parent: "root"}},
		{"null body", withNamedSession(unknown, namedSession, namedParent), `null`, headerSession{id: namedSession, parent: namedParent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := sendAs(d, adapters.Canonical, tc.headers, canonicalBody(tc.session, "sync"), func(r *http.Request) *http.Request { return withNormalContext(r, pr) })
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if got := headerSessionOf(events.next(t)); got != tc.want {
				t.Errorf("session = %+v, want %+v", got, tc.want)
			}
		})
	}
}
