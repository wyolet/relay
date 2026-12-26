package inference

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/clientprofile"
	"github.com/wyolet/relay/pkg/clientprofile/clientprofiletest"
	"github.com/wyolet/relay/pkg/usage"
)

const (
	agentUA    = "claude-cli/2.1.278 (external, sdk-cli)"
	threadUA   = "codex_exec/0.153.4 (Mac OS 27.0.0; arm64)"
	terminalUA = "opencode/1.17.11 ai-sdk/provider-utils/4.0.23"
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

// clientRequest is one request of a client and the session its record must name.
type clientRequest struct {
	name    string
	headers http.Header
	want    headerSession
}

// clientRequests are the first request of each conversation the clients were recorded with, and two sessions with a teammate of the same agent id, written by hand.
func clientRequests(t *testing.T) []clientRequest {
	t.Helper()
	const (
		agentMain    = "3fa98182-02ae-4845-bf99-819a75123141"
		threadMain   = "01a2b330-f6cf-7dd3-a40d-80c059697b91"
		threadSub    = "01a2b330-f6fd-7a92-9ef5-cd54c246052b"
		terminalMain = "ses_d4ccda83cffeyiR2FcyZzAoq5T"
		terminalSub  = "ses_d4ccda2bcffesZqqD2hxhJdoCy"
		terminal2    = "ses_d4cd04e79ffeUzpRrFH7VWL9yv"
		terminal2Sub = "ses_d4cd04d19ffeX7K5AifVH1EUsV"
	)
	var requests []clientRequest
	for _, recording := range []struct {
		file string
		want []headerSession
	}{
		{"claude-code/subagents.txt", []headerSession{
			{agentMain, "", agentMain},
			{agentMain + "/aed17870413aa3b7d", agentMain, agentMain},
			{agentMain + "/ad9e43aea2d92e95d", agentMain + "/aed17870413aa3b7d", agentMain},
		}},
		{"codex/subagents.txt", []headerSession{
			{threadMain, "", threadMain},
			{threadSub, threadMain, threadMain},
			{"01a2b330-f70f-7061-95dc-4a5bd47ef31f", threadSub, threadMain},
		}},
		{"opencode/subagents.txt", []headerSession{
			{terminalMain, "", terminalMain},
			{terminalSub, terminalMain, terminalSub},
		}},
		{"opencode/subagents-2.txt", []headerSession{
			{terminal2, "", terminal2},
			{terminal2Sub, terminal2, terminal2},
			{"ses_d4cd04cd8ffeXyD8C5B1d5Ps1P", terminal2Sub, terminal2Sub},
			{"ses_d4cd04b30ffeVqfFNgMaBNF6Nz", "", terminal2},
		}},
	} {
		posts := clientprofiletest.Posts(t, "../../../pkg/clientprofile/testdata/"+recording.file)
		if len(posts) != len(recording.want) {
			t.Fatalf("%s: %d requests, want %d", recording.file, len(posts), len(recording.want))
		}
		for i, headers := range posts {
			requests = append(requests, clientRequest{fmt.Sprintf("%s #%d", recording.file, i), headers, recording.want[i]})
		}
	}
	for _, session := range []string{"s1", "s2"} {
		headers := headersOf("User-Agent", agentUA, "X-Claude-Code-Session-Id", session, "X-Claude-Code-Agent-Id", "reviewer")
		requests = append(requests, clientRequest{"teammate in " + session, headers, headerSession{session + "/reviewer", session, session}})
	}
	return requests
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
	requests := clientRequests(t)
	for shape, body := range inboundBodies {
		for _, mode := range []string{"normal", "proxy"} {
			t.Run(string(shape)+" "+mode, func(t *testing.T) {
				d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
				classify := asProxied
				if mode == "normal" {
					classify = func(r *http.Request) *http.Request { return withNormalContext(r, pr) }
				}
				var records []usagelog.Event
				for _, req := range requests {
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
				if diff := cmp.Diff(map[string]int64{
					"3fa98182-02ae-4845-bf99-819a75123141": 3,
					"01a2b330-f6cf-7dd3-a40d-80c059697b91": 3,
					"ses_d4ccda83cffeyiR2FcyZzAoq5T":       1,
					"ses_d4ccda2bcffesZqqD2hxhJdoCy":       1,
					"ses_d4cd04e79ffeUzpRrFH7VWL9yv":       3,
					"ses_d4cd04d19ffeX7K5AifVH1EUsV":       1,
					"s1":                                   1,
					"s2":                                   1,
				}, got); diff != "" {
					t.Errorf("requests by extras.session_id (-want +got):\n%s", diff)
				}
			})
		}
	}
}

func TestClientSession_BodyWinsOverHeaders(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	subagent := clientRequests(t)[1]
	normal := func(r *http.Request) *http.Request { return withNormalContext(r, pr) }
	for _, tc := range []struct {
		name, session string
		status        int
		want          headerSession
	}{
		{"id and parent", `{"id":"mine","parent_id":"root"}`, http.StatusOK, headerSession{"mine", "root", subagent.want.extra}},
		{"id without a parent", `{"id":"mine"}`, http.StatusOK, headerSession{"mine", "", subagent.want.extra}},
		{"null", `null`, http.StatusOK, subagent.want},
		{"unusable", `{"id":7}`, http.StatusBadRequest, headerSession{extra: subagent.want.extra}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := sendAs(d, adapters.Canonical, subagent.headers, canonicalBody(tc.session, "sync"), normal); w.Code != tc.status {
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
	subagent := clientRequests(t)[1]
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
		{"known client", subagent.headers, subagent.want, headerSession{"mine", "", subagent.want.extra}},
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
	subagent := clientRequests(t)[1]
	body := strings.Replace(inboundBodies[adapters.OpenAI], "test-model", "missing", 1)
	w := sendAs(d, adapters.OpenAI, subagent.headers, body, func(r *http.Request) *http.Request { return withNormalContext(r, pr) })
	if w.Code < 400 {
		t.Fatalf("status %d", w.Code)
	}
	if got := headerSessionOf(events.next(t)); got != subagent.want {
		t.Errorf("session = %+v, want %+v", got, subagent.want)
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
	unknown, subagent := headersOf("User-Agent", "my-agent/1.0"), clientRequests(t)[1]
	long, longer := strings.Repeat("x", 256), strings.Repeat("x", 257)
	emptyHeaders := subagent.headers.Clone()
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
		{"known client", withNamedSession(subagent.headers, namedSession, namedParent), "", headerSession{namedSession, namedParent, subagent.want.extra}},
		{"known client's parent is not taken", withNamedSession(subagent.headers, namedSession, ""), "", headerSession{namedSession, "", subagent.want.extra}},
		{"known client, 257 bytes", withNamedSession(subagent.headers, longer, ""), "", headerSession{extra: subagent.want.extra}},
		{"known client, parent alone", withNamedSession(subagent.headers, "", namedParent), "", subagent.want},
		{"known client, empty headers", emptyHeaders, "", subagent.want},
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
