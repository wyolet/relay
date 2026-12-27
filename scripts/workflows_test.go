package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowStep struct {
	ID, If, Run, Uses string
	With              map[string]any
}

type workflowJob struct {
	If, Uses string
	Needs    yaml.Node
	RunsOn   string `yaml:"runs-on"`
	Steps    []workflowStep
}

type workflowFile struct {
	path string
	text string
	On   yaml.Node
	Jobs map[string]workflowJob
}

func (w workflowFile) onPullRequest() bool {
	for _, event := range w.On.Content {
		if event.Value == "pull_request" {
			return true
		}
	}
	return false
}

func readWorkflows(t *testing.T) []workflowFile {
	t.Helper()
	paths, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflows []workflowFile
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		workflow := workflowFile{path: path, text: string(raw)}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		workflows = append(workflows, workflow)
	}
	return workflows
}

// A job without the switch keeps its workflow on GitHub's runners, or waiting where they start none, and
// one that a fork's pull request reaches must not choose the cluster for it.
func TestEveryJobFollowsCIPool(t *testing.T) {
	t.Parallel()
	const sameRepository = "github.event.pull_request.head.repo.full_name == github.repository"
	for _, workflow := range readWorkflows(t) {
		for name, job := range workflow.Jobs {
			t.Run(filepath.Base(workflow.path)+"/"+name, func(t *testing.T) {
				t.Parallel()
				own := strings.Contains(job.RunsOn+job.If, sameRepository)
				if job.Uses != "" {
					// It holds secrets. The gate's plan job fails for a pull request of another repository.
					planned := strings.Contains(job.If, "needs.plan.")
					if strings.HasSuffix(job.Uses, "/review.yml") && !own && !planned {
						t.Errorf("a fork's pull request reaches the reviewers: if %q", job.If)
					}
					return
				}
				direct := strings.Contains(job.RunsOn, "vars.CI_POOL == 'cluster'")
				if !direct && !strings.Contains(job.RunsOn, "needs.") {
					t.Fatalf("runs-on does not follow CI_POOL: %q", job.RunsOn)
				}
				if direct && job.Needs.IsZero() && workflow.onPullRequest() && !own {
					t.Errorf("a fork's pull request reaches the cluster: runs-on %q, if %q", job.RunsOn, job.If)
				}
			})
		}
	}
}
