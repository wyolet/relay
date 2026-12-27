package scripts

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	noPulls  = `[]`
	openPull = `[{"number":7}]`
)

type released struct {
	output string
	pulls  string
	err    error
}

// newReleaseRepo is on dev, one commit past the release and past release/next.
func newReleaseRepo(t *testing.T) checkout {
	t.Helper()
	r := repo{t: t, dir: t.TempDir()}
	r.git("init", "--quiet", "--initial-branch=main")
	r.write("main.go", "package main\n")
	r.commit()
	r.git("tag", "v0.1.0")
	r.git("branch", "release/next")
	r.git("switch", "--quiet", "--create", "dev")
	c := checkout{origin: r, dir: r.dir}
	c.push("main.go")
	return c
}

func (c checkout) releasePR(openPulls string, env ...string) released {
	t := c.origin.t
	t.Helper()
	script, err := filepath.Abs("release-pr.sh")
	if err != nil {
		t.Fatal(err)
	}
	pullLog := filepath.Join(t.TempDir(), "pulls")
	cmd := exec.Command("bash", script, c.sha("dev"), "https://example.com/run")
	cmd.Dir = c.dir
	cmd.Env = append(environ(),
		"PATH="+filepath.Join(filepath.Dir(script), "testdata", "release")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GITHUB_REPOSITORY=example/repo", "SINCE=", "DRY_RUN=", "OPEN_PULLS="+openPulls, "PULL_LOG="+pullLog)
	cmd.Env = append(cmd.Env, env...)
	output, runErr := cmd.CombinedOutput()
	pulls, err := os.ReadFile(pullLog)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return released{output: string(output), pulls: string(pulls), err: runErr}
}

func TestReleasePR(t *testing.T) {
	t.Parallel()
	mergeIntoMain := func(c checkout) {
		c.origin.git("switch", "--quiet", "main")
		c.origin.git("merge", "--quiet", "--no-ff", "--message=merge", "dev")
	}
	for _, tc := range []struct {
		name       string
		arrange    func(checkout)
		openPulls  string
		wantPulls  string
		wantOutput string
	}{
		{"new commits", func(checkout) {}, noPulls, "create\n", ""},
		{"new commits with the pull request open", func(checkout) {}, openPull, "edit 7\n", ""},
		{"new commits without the branch", func(c checkout) { c.origin.git("branch", "-D", "release/next") }, noPulls, "create\n", ""},
		{"a commit main already has", mergeIntoMain, noPulls, "", "nothing to release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newReleaseRepo(t)
			tc.arrange(c)
			got := c.releasePR(tc.openPulls)
			if got.err != nil {
				t.Fatalf("%v\n%s", got.err, got.output)
			}
			if got.pulls != tc.wantPulls {
				t.Errorf("pull request calls %q, want %q", got.pulls, tc.wantPulls)
			}
			if next, want := c.sha("release/next"), c.sha("dev"); next != want {
				t.Errorf("release/next is at %s, want %s", next, want)
			}
			if !strings.Contains(got.output, tc.wantOutput) {
				t.Errorf("output does not say %q:\n%s", tc.wantOutput, got.output)
			}
		})
	}
}

func TestReleasePRFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  string
	}{
		{"the pull request is refused", "CREATE_ERROR=HTTP 403: Resource not accessible by integration"},
		{"main cannot be compared", "COMPARE_ERROR=HTTP 502: Bad Gateway"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := newReleaseRepo(t).releasePR(noPulls, tc.env)
			_, message, _ := strings.Cut(tc.env, "=")
			if got.err == nil || got.pulls != "" || !strings.Contains(got.output, message) {
				t.Errorf("got error %v, pull request calls %q and output %q; want a failure that names %q", got.err, got.pulls, got.output, message)
			}
		})
	}
}
