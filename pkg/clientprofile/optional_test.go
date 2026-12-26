package clientprofile

import (
	"bufio"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

type namedSession struct{ ID, Parent string }

func sessionOf(t *testing.T, p Profile, h http.Header) namedSession {
	t.Helper()
	namer, ok := p.(SessionNamer)
	if !ok {
		t.Fatalf("%s must implement SessionNamer", p.Name())
	}
	id, parent := namer.Session(h)
	return namedSession{ID: id, Parent: parent}
}

func TestSessionNamer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		profile Profile
		headers map[string]string
		want    namedSession
	}{
		{"claude code without headers", ClaudeCode(), nil, namedSession{}},
		{"claude code main", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s1"}, namedSession{ID: "s1"}},
		{"claude code subagent", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s1", "X-Claude-Code-Agent-Id": "a1"}, namedSession{"s1/a1", "s1"}},
		{"claude code nested subagent", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s1", "X-Claude-Code-Agent-Id": "a2", "X-Claude-Code-Parent-Agent-Id": "a1"}, namedSession{"s1/a2", "s1/a1"}},
		{"claude code same teammate in another session", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s2", "X-Claude-Code-Agent-Id": "a1"}, namedSession{"s2/a1", "s2"}},
		{"claude code agent without a session", ClaudeCode(), map[string]string{"X-Claude-Code-Agent-Id": "a1", "X-Claude-Code-Parent-Agent-Id": "a0"}, namedSession{}},
		{"claude code parent agent without an agent", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s1", "X-Claude-Code-Parent-Agent-Id": "a0"}, namedSession{ID: "s1"}},
		{"codex without headers", Codex(), nil, namedSession{}},
		{"codex thread", Codex(), map[string]string{"Session-Id": "s1", "Thread-Id": "t1"}, namedSession{ID: "t1"}},
		{"codex session only", Codex(), map[string]string{"Session-Id": "s1"}, namedSession{ID: "s1"}},
		{"codex subagent", Codex(), map[string]string{"Session-Id": "s1", "Thread-Id": "t2", "X-Codex-Parent-Thread-Id": "t1"}, namedSession{"t2", "t1"}},
		{"opencode without headers", OpenCode(), nil, namedSession{}},
		{"opencode", OpenCode(), map[string]string{"X-Session-Id": "ses_1", "X-Session-Affinity": "ses_1"}, namedSession{ID: "ses_1"}},
		{"opencode subagent", OpenCode(), map[string]string{"X-Session-Id": "ses_2", "X-Session-Affinity": "ses_2", "X-Parent-Session-Id": "ses_1"}, namedSession{"ses_2", "ses_1"}},
		{"opencode 2", OpenCode(), map[string]string{"X-Opencode-Session-Id": "ses_1", "X-Session-Id": "ses_1", "X-Session-Affinity": "ses_1", "X-Opencode-Session": "ses_1"}, namedSession{ID: "ses_1"}},
		{"opencode 2 subagent", OpenCode(), map[string]string{"X-Opencode-Session-Id": "ses_2", "X-Opencode-Parent-Session-Id": "ses_1", "X-Session-Id": "ses_1", "X-Session-Affinity": "ses_1", "X-Parent-Session-Id": "ses_1", "X-Opencode-Session": "ses_1"}, namedSession{"ses_2", "ses_1"}},
		{"opencode 2 fork", OpenCode(), map[string]string{"X-Opencode-Session-Id": "ses_3", "X-Session-Id": "ses_1", "X-Session-Affinity": "ses_1", "X-Opencode-Session": "ses_1"}, namedSession{ID: "ses_3"}},
		{"opencode 2 call outside a conversation", OpenCode(), map[string]string{"X-Opencode-Session": "ses_9"}, namedSession{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			if got := sessionOf(t, tc.profile, h); got != tc.want {
				t.Errorf("session = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSessionNamer_RecordedRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		profile Profile
		want    []namedSession
	}{
		{ClaudeCode(), []namedSession{{ID: "fe318fce-bd0e-4355-a928-02190ad1196f"}, {ID: "fe318fce-bd0e-4355-a928-02190ad1196f"}}},
		{Codex(), []namedSession{{ID: "01a0c1d8-3348-7993-ad4c-a8d342ba89c8"}}},
		{OpenCode(), []namedSession{{ID: "ses_f3db8ed8cffeAIJhUlbxDbOx4l"}, {ID: "ses_f3db8ed8cffeAIJhUlbxDbOx4l"}, {ID: "ses_f3db8d075ffe6IQJQ9XEIZ09Kb"}}},
	} {
		t.Run(tc.profile.Name(), func(t *testing.T) {
			t.Parallel()
			var got []namedSession
			for _, h := range recordedPosts(t, "testdata/"+tc.profile.Name()+"/requests.txt") {
				got = append(got, sessionOf(t, tc.profile, h))
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("sessions (-want +got):\n%s", diff)
			}
		})
	}
}

// recordedPosts returns the headers of each POST request in a requests.txt file.
func recordedPosts(t *testing.T, path string) []http.Header {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var posts []http.Header
	var current http.Header
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		line := lines.Text()
		switch request, isRequest := strings.CutPrefix(line, "=== "); {
		case isRequest:
			current = nil
			if strings.HasPrefix(request, "POST ") {
				current = http.Header{}
				posts = append(posts, current)
			}
		case line == "" || strings.HasPrefix(line, "--- body"):
			current = nil
		case current != nil:
			name, value, _ := strings.Cut(line, ": ")
			current.Add(name, value)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return posts
}
