package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// checkout is a clone as shallow as a workflow's, of an origin with the history the test writes.
type checkout struct {
	origin repo
	dir    string
}

func newCheckout(t *testing.T) checkout {
	t.Helper()
	origin := repo{t: t, dir: t.TempDir()}
	origin.git("init", "--quiet", "--initial-branch=dev")
	origin.write("main.go", "package main\n")
	origin.write("README.md", "relay\n")
	origin.write("docs/guide.mdx", "guide\n")
	origin.commit()
	origin.git("switch", "--quiet", "--create", "topic")

	return checkout{origin: origin, dir: t.TempDir()}
}

func (c checkout) push(files ...string) string {
	c.origin.t.Helper()
	for _, name := range files {
		c.origin.write(name, c.sha("HEAD")+"\n")
	}
	c.origin.commit()
	return c.sha("HEAD")
}

func (c checkout) sha(rev string) string {
	c.origin.t.Helper()
	cmd := exec.Command("git", "rev-parse", rev)
	cmd.Dir = c.origin.dir
	cmd.Env = environ()
	out, err := cmd.Output()
	if err != nil {
		c.origin.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// checkoutMerge leaves the clone on the merge of topic into dev, two commits deep.
func (c checkout) checkoutMerge() {
	c.origin.t.Helper()
	c.origin.git("switch", "--quiet", "--detach", "dev")
	c.origin.git("merge", "--quiet", "--no-ff", "--message=merge", "topic")
	c.origin.git("branch", "--force", "merge")
	c.origin.git("switch", "--quiet", "topic")

	clone := repo{t: c.origin.t, dir: c.dir}
	clone.git("init", "--quiet")
	clone.git("remote", "add", "origin", "file://"+c.origin.dir)
	clone.git("fetch", "--quiet", "--depth=2", "origin", "merge")
	clone.git("checkout", "--quiet", "--detach", "FETCH_HEAD")
}

func (c checkout) run(script, answers string, env ...string) (string, error) {
	c.origin.t.Helper()
	scripts, err := filepath.Abs(".")
	if err != nil {
		c.origin.t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(scripts, script))
	cmd.Dir = c.dir
	cmd.Env = append(environ(), "PATH="+filepath.Join(scripts, "testdata")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"ANSWERS="+answers, "GITHUB_REPOSITORY=example/repo")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	return string(out), err
}

func TestDocsOnly(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs("docs-only.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(repo)
		want   bool
	}{
		{"a page", func(r repo) { r.write("docs/guide.mdx", "new\n") }, true},
		{"any ending under docs", func(r repo) { r.write("docs/images/a b.svg", "x"); r.write("docs/tool.go", "package docs\n") }, true},
		{"a deleted page", func(r repo) { r.git("rm", "--quiet", "docs/guide.mdx") }, true},
		{"markdown outside docs", func(r repo) { r.write("README.md", "new\n") }, false},
		{"the agents' instructions", func(r repo) { r.write(".claude/ci.md", "x\n") }, false},
		{"a docs folder deeper in the tree", func(r repo) { r.write("sdk/docs/a.mdx", "x\n") }, false},
		{"a comment in a Go file", func(r repo) { r.write("main.go", "// Package main runs.\npackage main\n") }, false},
		{"a page and code", func(r repo) { r.write("docs/guide.mdx", "new\n"); r.write("a.go", "package main\n") }, false},
		{"code moved into docs", func(r repo) { r.git("mv", "main.go", "docs/main.go") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCheckout(t).origin
			tc.change(r)
			r.commit()
			cmd := exec.Command("bash", script, "dev", "topic")
			cmd.Dir = r.dir
			cmd.Env = environ()
			if got := cmd.Run() == nil; got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDocsOnlyUnknownCommit(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs("docs-only.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, "dev", "missing")
	cmd.Dir = newCheckout(t).origin.dir
	cmd.Env = environ()
	if cmd.Run() == nil {
		t.Error("an unknown commit counted as documentation")
	}
}

const thisRun = 100

// opened is when the pull request of these tests was; its runs follow a minute apart.
var opened = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

type workflowRun struct {
	commit     string
	conclusion any
	repo       string
	minute     int
}

func passed(commit string) workflowRun { return workflowRun{commit: commit, conclusion: "success"} }

type push struct {
	action  string
	attempt string
	// runs are the workflow's earlier ones, newest first.
	runs        []workflowRun
	baseChanged int
	unreadable  bool
}

func (c checkout) checksDue(p push) string {
	t := c.origin.t
	t.Helper()
	answers := t.TempDir()
	at := func(minute int) string { return opened.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339) }

	writeJSON(t, filepath.Join(answers, "event.json"), map[string]any{
		"action": p.action,
		"number": 7,
		"pull_request": map[string]any{
			"created_at": at(0),
			"head":       map[string]any{"ref": "topic", "sha": c.sha("topic"), "repo": map[string]any{"full_name": "example/repo"}},
		},
	})
	events := []map[string]any{{"event": "labeled", "created_at": at(50)}}
	if p.baseChanged > 0 {
		events = append(events, map[string]any{"event": "base_ref_changed", "created_at": at(p.baseChanged)})
	}
	writeJSON(t, filepath.Join(answers, "events.json"), events)

	runs := []map[string]any{{"id": thisRun, "head_sha": c.sha("topic"), "conclusion": nil, "created_at": at(40), "head_repository": map[string]any{"full_name": "example/repo"}}}
	for i, r := range p.runs {
		if r.repo == "" {
			r.repo = "example/repo"
		}
		if r.minute == 0 {
			r.minute = 30 - i
		}
		runs = append(runs, map[string]any{"id": thisRun - 1 - i, "head_sha": r.commit, "conclusion": r.conclusion, "created_at": at(r.minute), "head_repository": map[string]any{"full_name": r.repo}})
	}
	if !p.unreadable {
		writeJSON(t, filepath.Join(answers, "runs.json"), map[string]any{"workflow_runs": runs})
	}

	if p.attempt == "" {
		p.attempt = "1"
	}
	c.checkoutMerge()
	out, err := c.run("checks-due.sh", answers, "GITHUB_EVENT_PATH="+filepath.Join(answers, "event.json"),
		"GITHUB_WORKFLOW_REF=example/repo/.github/workflows/ci-dev.yml@refs/pull/7/merge", "GITHUB_RUN_ID=100", "GITHUB_RUN_ATTEMPT="+p.attempt)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestChecksDue(t *testing.T) {
	t.Parallel()
	const (
		due  = "due=true\n"
		kept = "due=false\n"
	)
	for _, tc := range []struct {
		name string
		push func(c checkout) push
		want string
	}{
		{"opened with code", func(c checkout) push {
			c.push("main.go")
			return push{action: "opened"}
		}, due},
		{"opened with only documentation", func(c checkout) push {
			c.push("docs/guide.mdx")
			return push{action: "opened"}
		}, kept},
		{"opened with only documentation behind its base", func(c checkout) push {
			c.push("docs/guide.mdx")
			c.origin.git("switch", "--quiet", "dev")
			c.push("other.go")
			c.origin.git("switch", "--quiet", "topic")
			return push{action: "opened"}
		}, kept},
		{"documentation after a pass", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{passed(code)}}
		}, kept},
		{"documentation after a kept pass", func(c checkout) push {
			code := c.push("main.go")
			docs := c.push("docs/guide.mdx")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{passed(docs), passed(code)}}
		}, kept},
		{"documentation and code after a pass", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx", "main.go")
			return push{action: "synchronize", runs: []workflowRun{passed(code)}}
		}, due},
		{"documentation after a failure", func(c checkout) push {
			first := c.push("main.go")
			second := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{{commit: second, conclusion: "failure"}, passed(first)}}
		}, due},
		{"documentation after a pass whose repeat failed", func(c checkout) push {
			code := c.push("main.go")
			docs := c.push("docs/guide.mdx")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{{commit: docs, conclusion: "failure"}, passed(code)}}
		}, due},
		{"documentation after code whose run was cancelled", func(c checkout) push {
			first := c.push("main.go")
			second := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{{commit: second, conclusion: "cancelled"}, passed(first)}}
		}, due},
		{"documentation after documentation whose run was cancelled", func(c checkout) push {
			code := c.push("main.go")
			docs := c.push("docs/guide.mdx")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{{commit: docs, conclusion: "cancelled"}, passed(code)}}
		}, kept},
		{"documentation never checked", func(c checkout) push {
			c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize"}
		}, due},
		{"documentation after a pass on another base", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{passed(code)}, baseChanged: 35}
		}, due},
		{"documentation after a pass on the new base", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{passed(code)}, baseChanged: 20}
		}, kept},
		{"documentation after a pass before the pull request", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{{commit: code, conclusion: "success", minute: -5}}}
		}, due},
		{"documentation after a pass of a fork's branch of that name", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{{commit: code, conclusion: "success", repo: "someone/repo"}}}
		}, due},
		{"documentation after a pass, run again by hand", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", attempt: "2", runs: []workflowRun{passed(code)}}
		}, due},
		{"documentation after a pass, reopened", func(c checkout) push {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "reopened", runs: []workflowRun{passed(code)}}
		}, due},
		{"documentation when the runs cannot be read", func(c checkout) push {
			c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", unreadable: true}
		}, due},
		{"documentation after a pass whose commit is gone", func(c checkout) push {
			c.push("main.go")
			c.push("docs/guide.mdx")
			return push{action: "synchronize", runs: []workflowRun{passed(strings.Repeat("1", 40))}}
		}, due},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t)
			if got := c.checksDue(tc.push(c)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestApprovalStands(t *testing.T) {
	t.Parallel()
	const bugReviewer = "### Bug reviewer\n\nVERDICT: pass"
	type report struct {
		CommitID string `json:"commit_id"`
		review
	}
	approval := func(commit, state, author, body string) report {
		r := report{CommitID: commit, review: review{State: state, Body: body}}
		r.User.Type = author
		return r
	}
	for _, tc := range []struct {
		name    string
		reports func(c checkout) []report
		want    string
	}{
		{"documentation since the approval", func(c checkout) []report {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			c.push("docs/guide.mdx")
			return []report{approval(code, "APPROVED", "Bot", bugReviewer)}
		}, "stands=true\n"},
		{"code since the approval", func(c checkout) []report {
			code := c.push("main.go")
			c.push("main.go")
			c.push("docs/guide.mdx")
			return []report{approval(code, "APPROVED", "Bot", bugReviewer)}
		}, "stands=false\n"},
		{"documentation since the newest of two approvals", func(c checkout) []report {
			first := c.push("main.go")
			second := c.push("main.go")
			c.push("docs/guide.mdx")
			return []report{approval(first, "APPROVED", "Bot", bugReviewer), approval(second, "APPROVED", "Bot", bugReviewer)}
		}, "stands=true\n"},
		{"no approval of the bug-reviewer", func(c checkout) []report {
			code := c.push("main.go")
			c.push("docs/guide.mdx")
			return []report{
				approval(code, "DISMISSED", "Bot", bugReviewer),
				approval(code, "APPROVED", "User", bugReviewer),
				approval(code, "APPROVED", "Bot", "### Test reviewer"),
			}
		}, "stands=false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t)
			answers := t.TempDir()
			writeJSON(t, filepath.Join(answers, "reviews.json"), tc.reports(c))
			c.checkoutMerge()
			got, err := c.run("approval-stands.sh", answers, "PR=7", "HEAD="+c.sha("topic"))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
