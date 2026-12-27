package scripts

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowStep struct {
	ID, If, Run, Uses string
	With              map[string]any
}

// jobNames is a job's needs, which a workflow writes as one name or a list.
type jobNames []string

func (n *jobNames) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*n = jobNames{node.Value}
		return nil
	}
	return node.Decode((*[]string)(n))
}

type workflowJob struct {
	If, Uses string
	Needs    jobNames
	RunsOn   string `yaml:"runs-on"`
	Outputs  map[string]string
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

const sameRepository = "github.event.pull_request.head.repo.full_name == github.repository"

var (
	neededOutput = regexp.MustCompile(`needs\.([\w-]+)\.outputs\.([\w-]+)`)
	guardedPool  = regexp.MustCompile(`^\$\{\{ (?:\$\{\{ )?\(github\.event_name != 'pull_request' \|\| ` + regexp.QuoteMeta(sameRepository) +
		`\) && vars\.CI_POOL == 'cluster'(?: \}\} == 'true')? && (?:'[\w-]+'|\([^()]*\)) \|\| 'ubuntu-latest' \}\}$`)
	parentheses = regexp.MustCompile(`\([^()]*\)`)
	// A job whose condition calls one of these runs even when a job it needs was skipped.
	statusFunction = regexp.MustCompile(`\b(always|cancelled|failure)\(\)`)
)

// runner is the job's runs-on with the outputs it reads replaced by their expressions.
func (w workflowFile) runner(name string) string {
	return neededOutput.ReplaceAllStringFunc(w.Jobs[name].RunsOn, func(output string) string {
		parts := neededOutput.FindStringSubmatch(output)
		return w.Jobs[parts[1]].Outputs[parts[2]]
	})
}

// requires reports whether the condition holds only when the term does: the term is one of its parts
// joined by &&, with no || beside them. A run started by hand may be let through before those parts.
func requires(condition, term string) bool {
	condition = strings.Join(strings.Fields(condition), " ")
	if rest, ok := strings.CutPrefix(condition, "github.event_name == 'workflow_dispatch' || ("); ok {
		condition = strings.TrimSuffix(rest, ")")
	}
	for shorter := ""; shorter != condition; {
		shorter, condition = condition, parentheses.ReplaceAllString(condition, "")
	}
	return !strings.Contains(condition, "||") && slices.Contains(strings.Split(condition, " && "), term)
}

// skipsForks reports whether the job never starts for a fork's pull request: by its own condition, or
// because a job it needs does not.
func (w workflowFile) skipsForks(name string) bool {
	job := w.Jobs[name]
	if requires(job.If, sameRepository) {
		return true
	}
	return slices.ContainsFunc(job.Needs, func(needed string) bool {
		waits := !statusFunction.MatchString(job.If) || requires(job.If, "needs."+needed+".result == 'success'")
		return waits && w.skipsForks(needed)
	})
}

// keepsForksOffCluster reports whether the job, and for a call every job it calls, runs for a fork's
// pull request on GitHub's runners or not at all.
func (w workflowFile) keepsForksOffCluster(name string, workflows []workflowFile) bool {
	if w.skipsForks(name) || guardedPool.MatchString(w.runner(name)) {
		return true
	}
	called := slices.IndexFunc(workflows, func(other workflowFile) bool {
		return w.Jobs[name].Uses != "" && filepath.Base(other.path) == filepath.Base(w.Jobs[name].Uses)
	})
	if called < 0 {
		return false
	}
	for job := range workflows[called].Jobs {
		if !workflows[called].keepsForksOffCluster(job, workflows) {
			return false
		}
	}
	return true
}

// A job without the switch keeps its workflow on GitHub's runners, or waiting where they start none, and
// one that a fork's pull request reaches must not choose the cluster for it.
func TestEveryJobFollowsCIPool(t *testing.T) {
	t.Parallel()
	workflows := readWorkflows(t)
	for _, workflow := range workflows {
		for name, job := range workflow.Jobs {
			t.Run(filepath.Base(workflow.path)+"/"+name, func(t *testing.T) {
				t.Parallel()
				runner := workflow.runner(name)
				if job.Uses == "" && !strings.Contains(runner, "vars.CI_POOL") {
					t.Errorf("runs-on does not follow CI_POOL: %q", runner)
				}
				if workflow.onPullRequest() && !workflow.keepsForksOffCluster(name, workflows) {
					t.Errorf("a fork's pull request reaches the cluster: runs-on %q, if %q", runner, job.If)
				}
			})
		}
	}
}
