package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func reviewDue(t *testing.T, base string, pull any) string {
	t.Helper()
	programs, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	answers := t.TempDir()
	if pull != nil {
		writeJSON(t, filepath.Join(answers, "pull.json"), pull)
	}
	cmd := exec.Command("bash", "review-due.sh")
	cmd.Env = append(environ(), "PATH="+programs+string(os.PathListSeparator)+os.Getenv("PATH"), "ANSWERS="+answers,
		"GITHUB_REPOSITORY=example/repo", "PR=7", "BASE="+base)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestReviewDue(t *testing.T) {
	t.Parallel()
	const (
		due    = "review=true\n"
		notDue = "review=false\n"
	)
	pull := func(additions, deletions int, labels ...string) map[string]any {
		p := pullWithLabels("ticket/x", labels...)
		p["additions"], p["deletions"] = additions, deletions
		return p
	}
	for _, tc := range []struct {
		name string
		base string
		pull any
		want string
	}{
		{"into a batch, one line", "batch/01.02.26", pull(1, 0), notDue},
		{"into a batch, 1000 lines", "batch/01.02.26", pull(600, 400), notDue},
		{"into a batch, 1001 lines", "batch/01.02.26", pull(600, 401), due},
		{"into a batch, with the label", "batch/01.02.26", pull(1, 0, "bug", "review"), due},
		{"into a batch, with a label of a longer name", "batch/01.02.26", pull(1, 0, "skip-ai-review"), notDue},
		{"into a batch, unreadable", "batch/01.02.26", nil, due},
		{"into a batch, an answer without the pull request", "batch/01.02.26", map[string]any{"message": "Not Found"}, due},
		{"into an epic", "epic/x", pull(1, 0), due},
		{"into dev", "dev", pull(1, 0), due},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := reviewDue(t, tc.base, tc.pull); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
