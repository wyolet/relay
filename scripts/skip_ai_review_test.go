package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func skipAIReview(t *testing.T, pull any, env ...string) (output, summary string, err error) {
	t.Helper()
	programs, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if pull != nil {
		writeJSON(t, filepath.Join(dir, "pull.json"), pull)
	}
	files := []string{filepath.Join(dir, "output"), filepath.Join(dir, "summary")}
	for _, f := range files {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "skip-ai-review.sh")
	cmd.Env = append(environ(), "PATH="+programs+string(os.PathListSeparator)+os.Getenv("PATH"), "ANSWERS="+dir,
		"GITHUB_REPOSITORY=example/repo", "PR=7", "GITHUB_OUTPUT="+files[0], "GITHUB_STEP_SUMMARY="+files[1])
	cmd.Env = append(cmd.Env, env...)
	runErr := cmd.Run()
	var written [2]string
	for i, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		written[i] = string(raw)
	}
	return written[0], written[1], runErr
}

func pullWithLabels(branch string, names ...string) map[string]any {
	labels := []map[string]string{}
	for _, name := range names {
		labels = append(labels, map[string]string{"name": name})
	}
	return map[string]any{"head": map[string]any{"ref": branch}, "labels": labels}
}

func TestSkipAIReview(t *testing.T) {
	t.Parallel()
	const line = "The AI jobs were skipped: the pull request has the label `skip-ai-review`.\n"
	byHand := []string{"SPEC=true", `REVIEWERS=["bug-reviewer"]`}
	for _, tc := range []struct {
		name        string
		pull        map[string]any
		env         []string
		wantOutput  string
		wantSummary string
	}{
		{"epic without the label", pullWithLabels("epic/x"), nil, "skip=false\n", ""},
		{"epic with the label", pullWithLabels("epic/x", "recheck", "skip-ai-review"), nil, "skip=true\n", line},
		{"batch without the label", pullWithLabels("batch/01.02.26"), nil, "skip=false\n", ""},
		{"batch with the label", pullWithLabels("batch/01.02.26", "skip-ai-review"), nil, "skip=true\n", line},
		{"by hand with inputs and the label", pullWithLabels("epic/x", "skip-ai-review"), byHand, "skip=true\n", line},
		{"a label with a longer name", pullWithLabels("ticket/x", "skip-ai-review-later"), nil, "skip=false\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			output, summary, err := skipAIReview(t, tc.pull, tc.env...)
			if err != nil {
				t.Fatal(err)
			}
			if output != tc.wantOutput || summary != tc.wantSummary {
				t.Errorf("got output %q and summary %q, want %q and %q", output, summary, tc.wantOutput, tc.wantSummary)
			}
		})
	}
}

func TestSkipAIReviewUnreadableLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull any
	}{
		{"the request fails", nil},
		{"the answer has no labels", map[string]any{"message": "Not Found"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			output, summary, err := skipAIReview(t, tc.pull)
			if err == nil || output != "" || summary != "" {
				t.Errorf("got error %v, output %q and summary %q; want a failure that writes nothing", err, output, summary)
			}
		})
	}
}

// TestAIStepsReadTheLabel holds every step that starts an AI job to the label
// read earlier in the same job, so re-running one job reads it again.
func TestAIStepsReadTheLabel(t *testing.T) {
	t.Parallel()
	aiActions := []string{"./.ci-plugin/.github/actions/review", "./.ci-plugin/.github/actions/spec-check"}
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct{ ID, If, Run, Uses string }
			}
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for name, job := range workflow.Jobs {
			read := false
			for _, step := range job.Steps {
				if step.ID == "label" && strings.HasSuffix(step.Run, "scripts/skip-ai-review.sh") {
					read = true
				}
				if !slices.Contains(aiActions, step.Uses) {
					continue
				}
				found[step.Uses] = true
				if !read || step.If != "steps.label.outputs.skip != 'true'" {
					t.Errorf("%s: job %s runs %s whatever the label says", filepath.Base(file), name, step.Uses)
				}
			}
		}
	}
	if len(found) != len(aiActions) {
		t.Errorf("found only %v of %v", found, aiActions)
	}
}
