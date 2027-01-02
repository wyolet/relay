package scripts

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type review struct {
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	State string `json:"state"`
	Body  string `json:"body"`
}

// recordedReviews returns the reviews at the given positions of testdata/epic-reviews.json, the API's
// answer for a pull request whose gate ran twice: spec, cleanup, bug (dismissed), perf, test, bug.
func recordedReviews(t *testing.T, positions ...int) []review {
	t.Helper()
	raw, err := os.ReadFile("testdata/epic-reviews.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []review
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	picked := []review{}
	for _, i := range positions {
		picked = append(picked, all[i])
	}
	return picked
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func gatePlan(t *testing.T, branch, headRepo string, reviews []review, env ...string) (string, error) {
	t.Helper()
	programs, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	answers := t.TempDir()
	writeJSON(t, filepath.Join(answers, "pull.json"), map[string]any{
		"head": map[string]any{"ref": branch, "repo": map[string]any{"full_name": headRepo}},
	})
	writeJSON(t, filepath.Join(answers, "reviews.json"), append([]review{}, reviews...))

	cmd := exec.Command("bash", "gate-plan.sh")
	cmd.Env = append(environ(), "PATH="+programs+string(os.PathListSeparator)+os.Getenv("PATH"), "ANSWERS="+answers,
		"GITHUB_REPOSITORY=example/repo", "PR=7", "BRANCH="+branch, "RECHECK=", "SPEC=", "REVIEWERS=", "DOCS_ONLY=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	return string(out), err
}

func TestGatePlan(t *testing.T) {
	t.Parallel()
	const (
		everythingOnEpic  = "spec=true\nreviewers=[\"bug-reviewer\",\"test-reviewer\",\"perf-reviewer\",\"cleanup-reviewer\"]\n"
		everythingOnBatch = "spec=false\nreviewers=[\"bug-reviewer\",\"test-reviewer\",\"cleanup-reviewer\"]\n"
		bugReviewerOnly   = "spec=false\nreviewers=[\"bug-reviewer\"]\n"
		fullTierOnly      = "spec=false\nreviewers=[]\n"
	)
	byPerson := recordedReviews(t, 5)
	byPerson[0].User.Type = "User"
	quoted := recordedReviews(t, 0)
	quoted[0].Body += "\n### Bug reviewer"

	for _, tc := range []struct {
		name    string
		branch  string
		reviews []review
		env     []string
		want    string
	}{
		{"epic leaving draft", "epic/x", nil, nil, everythingOnEpic},
		{"epic leaving draft again", "epic/x", recordedReviews(t, 0, 1, 2, 3, 4, 5), nil, everythingOnEpic},
		{"epic recheck after a dismissed bug report", "epic/x", recordedReviews(t, 0, 1, 2, 3, 4), []string{"RECHECK=true"}, bugReviewerOnly},
		{"epic recheck after an approval", "epic/x", recordedReviews(t, 0, 1, 3, 4, 5), []string{"RECHECK=true"}, bugReviewerOnly},
		{"epic recheck without the perf report", "epic/x", recordedReviews(t, 0, 1, 2, 4), []string{"RECHECK=true"}, "spec=false\nreviewers=[\"bug-reviewer\",\"perf-reviewer\"]\n"},
		{"epic recheck after the bug report only", "epic/x", recordedReviews(t, 5), []string{"RECHECK=true"}, "spec=false\nreviewers=[\"bug-reviewer\",\"test-reviewer\",\"perf-reviewer\",\"cleanup-reviewer\"]\n"},
		{"epic recheck without the bug report", "epic/x", recordedReviews(t, 0, 1, 3, 4), []string{"RECHECK=true"}, "spec=true\nreviewers=[\"bug-reviewer\"]\n"},
		{"epic recheck without any report", "epic/x", nil, []string{"RECHECK=true"}, everythingOnEpic},
		{"epic recheck after the spec check only", "epic/x", recordedReviews(t, 0), []string{"RECHECK=true"}, everythingOnEpic},
		{"epic recheck after a person's report", "epic/x", byPerson, []string{"RECHECK=true"}, everythingOnEpic},
		{"epic recheck after a report quoting the heading", "epic/x", quoted, []string{"RECHECK=true"}, everythingOnEpic},
		{"batch leaving draft", "batch/01.02.26", nil, nil, everythingOnBatch},
		{"batch leaving draft again", "batch/01.02.26", recordedReviews(t, 1, 2, 4), nil, everythingOnBatch},
		{"batch recheck after a failed full tier", "batch/01.02.26", nil, []string{"RECHECK=true"}, everythingOnBatch},
		{"batch recheck after every report", "batch/01.02.26", recordedReviews(t, 1, 2, 4), []string{"RECHECK=true"}, bugReviewerOnly},
		{"batch recheck without the cleanup report", "batch/01.02.26", recordedReviews(t, 2, 4), []string{"RECHECK=true"}, "spec=false\nreviewers=[\"bug-reviewer\",\"cleanup-reviewer\"]\n"},
		{"batch recheck without the bug report", "batch/01.02.26", recordedReviews(t, 1, 4), []string{"RECHECK=true"}, bugReviewerOnly},
		{"epic of documentation leaving draft", "epic/x", nil, []string{"DOCS_ONLY=true"}, fullTierOnly},
		{"batch of documentation leaving draft", "batch/01.02.26", nil, []string{"DOCS_ONLY=true"}, fullTierOnly},
		{"by hand with the default", "epic/x", nil, []string{"SPEC=auto"}, everythingOnEpic},
		{"by hand asking for the spec check", "epic/x", recordedReviews(t, 0, 1, 2, 3, 4, 5), []string{"SPEC=true"}, everythingOnEpic},
		{"by hand asking for the spec check of a batch", "batch/01.02.26", nil, []string{"SPEC=true"}, everythingOnBatch},
		{"by hand with inputs", "epic/x", nil, []string{"SPEC=false", `REVIEWERS=["bug-reviewer"]`}, bugReviewerOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := gatePlan(t, tc.branch, "example/repo", tc.reviews, tc.env...)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got\n%swant\n%s", got, tc.want)
			}
		})
	}
}

func TestGatePlanRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, branch, headRepo string }{
		{"another kind of branch", "ticket/x", "example/repo"},
		{"a fork's pull request", "epic/x", "someone/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if out, err := gatePlan(t, tc.branch, tc.headRepo, nil); err == nil {
				t.Errorf("planned %q", out)
			}
		})
	}
}

func TestGatePlanRefusesAnUnknownSpecChoice(t *testing.T) {
	t.Parallel()
	if out, err := gatePlan(t, "epic/x", "example/repo", nil, "SPEC=yes"); err == nil {
		t.Errorf("planned %q", out)
	}
}
