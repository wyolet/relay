package clientprofile

import (
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/clientprofile/clientprofiletest"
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
		{"claude code same teammate in another session", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s2", "X-Claude-Code-Agent-Id": "a1"}, namedSession{"s2/a1", "s2"}},
		{"claude code agent without a session", ClaudeCode(), map[string]string{"X-Claude-Code-Agent-Id": "a1", "X-Claude-Code-Parent-Agent-Id": "a0"}, namedSession{}},
		{"claude code parent agent without an agent", ClaudeCode(), map[string]string{"X-Claude-Code-Session-Id": "s1", "X-Claude-Code-Parent-Agent-Id": "a0"}, namedSession{ID: "s1"}},
		{"codex without headers", Codex(), nil, namedSession{}},
		{"codex session only", Codex(), map[string]string{"Session-Id": "s1"}, namedSession{ID: "s1"}},
		{"opencode without headers", OpenCode(), nil, namedSession{}},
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
		recording string
		profile   Profile
		want      []namedSession
	}{
		{"claude-code/requests.txt", ClaudeCode(), []namedSession{{ID: "fe318fce-bd0e-4355-a928-02190ad1196f"}, {ID: "fe318fce-bd0e-4355-a928-02190ad1196f"}}},
		{"claude-code/subagents.txt", ClaudeCode(), []namedSession{
			{ID: "3fa98182-02ae-4845-bf99-819a75123141"},
			{ID: "3fa98182-02ae-4845-bf99-819a75123141/aed17870413aa3b7d", Parent: "3fa98182-02ae-4845-bf99-819a75123141"},
			{ID: "3fa98182-02ae-4845-bf99-819a75123141/ad9e43aea2d92e95d", Parent: "3fa98182-02ae-4845-bf99-819a75123141/aed17870413aa3b7d"},
		}},
		{"codex/requests.txt", Codex(), []namedSession{{ID: "01a0c1d8-3348-7993-ad4c-a8d342ba89c8"}}},
		{"codex/subagents.txt", Codex(), []namedSession{
			{ID: "01a2b330-f6cf-7dd3-a40d-80c059697b91"},
			{ID: "01a2b330-f6fd-7a92-9ef5-cd54c246052b", Parent: "01a2b330-f6cf-7dd3-a40d-80c059697b91"},
			{ID: "01a2b330-f70f-7061-95dc-4a5bd47ef31f", Parent: "01a2b330-f6fd-7a92-9ef5-cd54c246052b"},
		}},
		{"opencode/requests.txt", OpenCode(), []namedSession{{ID: "ses_f3db8ed8cffeAIJhUlbxDbOx4l"}, {ID: "ses_f3db8ed8cffeAIJhUlbxDbOx4l"}, {ID: "ses_f3db8d075ffe6IQJQ9XEIZ09Kb"}}},
		{"opencode/subagents.txt", OpenCode(), []namedSession{
			{ID: "ses_d4ccda83cffeyiR2FcyZzAoq5T"},
			{ID: "ses_d4ccda2bcffesZqqD2hxhJdoCy", Parent: "ses_d4ccda83cffeyiR2FcyZzAoq5T"},
		}},
		{"opencode/subagents-2.txt", OpenCode(), []namedSession{
			{ID: "ses_d4cd04e79ffeUzpRrFH7VWL9yv"},
			{ID: "ses_d4cd04d19ffeX7K5AifVH1EUsV", Parent: "ses_d4cd04e79ffeUzpRrFH7VWL9yv"},
			{ID: "ses_d4cd04cd8ffeXyD8C5B1d5Ps1P", Parent: "ses_d4cd04d19ffeX7K5AifVH1EUsV"},
			{ID: "ses_d4cd04b30ffeVqfFNgMaBNF6Nz"},
		}},
	} {
		t.Run(tc.recording, func(t *testing.T) {
			t.Parallel()
			var got []namedSession
			for _, h := range clientprofiletest.Posts(t, "testdata/"+tc.recording) {
				if !tc.profile.Match(&http.Request{Header: h}) {
					t.Errorf("%s does not recognise User-Agent %q", tc.profile.Name(), h.Get("User-Agent"))
				}
				got = append(got, sessionOf(t, tc.profile, h))
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("sessions (-want +got):\n%s", diff)
			}
		})
	}
}
