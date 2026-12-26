// Package scripts tests the repository's shell scripts by running them.
package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The packages of the fixture and what they import:
//
//	lib/core  <-  lib/client  <-  server (in the root module)
//	lib/core  <-  checks (from its test only)
//	lib/core  <-  e2e (from an integration-tagged test only)
//	lib/probe <-  checks (from its external test only)
//	lib/fake  <-  server (from its test only)
//	lib/other
var fixture = map[string]string{
	"go.work":      "go 1.27.0\n\nuse .\nuse ./lib\n",
	"go.mod":       "module example.com/repo\n\ngo 1.27.0\n",
	"lib/go.mod":   "module example.com/repo/lib\n\ngo 1.27.0\n",
	"Makefile":     "all:\n",
	"build.env":    "GOEXPERIMENT=\n",
	"docs/note.md": "note\n",

	"lib/core/core.go":           "package core\n\nfunc One() int { return 1 }\n",
	"lib/core/core_test.go":      "package core\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"One() is not 1\")\n\t}\n}\n",
	"lib/core/testdata/one.json": "1\n",
	"lib/client/client.go":       "package client\n\nimport \"example.com/repo/lib/core\"\n\nfunc Two() int { return core.One() + 1 }\n",
	"lib/other/other.go":         "package other\n",
	"server/server.go":           "package main\n\nimport \"example.com/repo/lib/client\"\n\nfunc main() { println(client.Two()) }\n",
	"checks/checks_test.go":      "package checks\n\nimport (\n\t\"testing\"\n\n\t\"example.com/repo/lib/core\"\n)\n\nfunc TestCore(t *testing.T) { core.One() }\n",
	"lib/probe/probe.go":         "package probe\n",
	"checks/external_test.go":    "package checks_test\n\nimport _ \"example.com/repo/lib/probe\"\n",
	"lib/fake/fake.go":           "package fake\n",
	"server/server_test.go":      "package main\n\nimport _ \"example.com/repo/lib/fake\"\n",
	"e2e/e2e_test.go":            "//go:build integration\n\npackage e2e\n\nimport (\n\t\"testing\"\n\n\t\"example.com/repo/lib/core\"\n)\n\nfunc TestCore(t *testing.T) { t.Fatal(core.One()) }\n",
}

// environ is the test's environment without git's variables: during a rebase
// GIT_DIR names the repository under test, not the fixture.
func environ() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
}

type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) repo {
	t.Helper()
	script, err := os.ReadFile("test-changed.sh")
	if err != nil {
		t.Fatal(err)
	}
	r := repo{t: t, dir: t.TempDir()}
	for name, content := range fixture {
		r.write(name, content)
	}
	r.write("scripts/test-changed.sh", string(script))
	r.write("scripts/check-codebase-rules.sh", "! grep -r forbidden --include=*.go .\n")
	r.git("init", "--quiet", "--initial-branch=dev")
	r.commit()
	r.git("switch", "--quiet", "--create", "topic")
	return r
}

func (r repo) write(name, content string) {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r repo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r repo) commit() {
	r.t.Helper()
	r.git("add", "--all")
	r.git("commit", "--quiet", "--message=change")
}

type result struct {
	output   string
	exitCode int
	tested   []string
	linted   []string
}

// run executes the script against base with a linter that only records the
// directories it was given.
func (r repo) run(base string) result {
	r.t.Helper()
	stub := r.t.TempDir()
	lintLog := filepath.Join(stub, "linted")
	linter := filepath.Join(stub, "linter")
	stubScript := "#!/bin/sh\nshift\nfor d in \"$@\"; do echo \"$(basename \"$PWD\")/${d#./}\" >>'" + lintLog + "'; done\n"
	if err := os.WriteFile(linter, []byte(stubScript), 0o755); err != nil {
		r.t.Fatal(err)
	}

	cmd := exec.Command("bash", filepath.Join(r.dir, "scripts/test-changed.sh"))
	cmd.Dir = r.dir
	cmd.Env = append(environ(), "GOWORK=", "GOFLAGS=", "GO_TEST=go test", "GOLANGCI_LINT="+linter, "CHANGED_FROM="+base)
	out, err := cmd.CombinedOutput()
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		r.t.Fatal(err)
	}

	res := result{output: string(out), exitCode: cmd.ProcessState.ExitCode()}
	for line := range strings.Lines(res.output) {
		if dir, ok := strings.CutPrefix(line, "  ./"); ok {
			res.tested = append(res.tested, strings.TrimSpace(dir))
		}
	}
	slices.Sort(res.tested)
	if logged, err := os.ReadFile(lintLog); err == nil {
		res.linted = strings.Fields(strings.ReplaceAll(string(logged), filepath.Base(r.dir)+"/", ""))
		slices.Sort(res.linted)
	}
	return res
}

func TestChangedSelectsPackages(t *testing.T) {
	t.Parallel()
	coreAndDependents := []string{"checks", "lib/client", "lib/core", "server"}
	editedCore := "package core\n\n// One is one.\nfunc One() int { return 1 }\n"
	tests := []struct {
		name   string
		change func(repo)
		tested []string
		linted []string
	}{
		{
			name:   "uncommitted edit reaches dependents in every module",
			change: func(r repo) { r.write("lib/core/core.go", editedCore) },
			tested: coreAndDependents,
			linted: []string{"checks", "e2e", "lib/client", "lib/core", "server"},
		},
		{
			name: "committed edit",
			change: func(r repo) {
				r.write("lib/core/core.go", editedCore)
				r.commit()
			},
			tested: coreAndDependents,
			linted: []string{"checks", "e2e", "lib/client", "lib/core", "server"},
		},
		{
			name:   "untracked package",
			change: func(r repo) { r.write("lib/fresh/fresh.go", "package fresh\n") },
			tested: []string{"lib/fresh"},
			linted: []string{"lib/fresh"},
		},
		{
			name:   "test data belongs to the package above it",
			change: func(r repo) { r.write("lib/core/testdata/one.json", "2\n") },
			tested: coreAndDependents,
			linted: []string{"checks", "e2e", "lib/client", "lib/core", "server"},
		},
		{
			name: "commits only the base has do not count",
			change: func(r repo) {
				r.git("switch", "--quiet", "dev")
				r.write("lib/core/core.go", editedCore)
				r.commit()
				r.git("switch", "--quiet", "topic")
				r.write("lib/other/other.go", "package other\n\nvar X = 1\n")
			},
			tested: []string{"lib/other"},
			linted: []string{"lib/other"},
		},
		{
			name:   "integration-tagged test is linted and not run",
			change: func(r repo) { r.write("e2e/e2e_test.go", fixture["e2e/e2e_test.go"]+"\nvar X = 1\n") },
			linted: []string{"e2e"},
		},
		{
			name:   "file outside every package",
			change: func(r repo) { r.write("docs/note.md", "other\n") },
		},
		{
			name:   "nothing",
			change: func(repo) {},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			tt.change(r)
			res := r.run("dev")
			if res.exitCode != 0 {
				t.Fatalf("exit code %d\n%s", res.exitCode, res.output)
			}
			if !slices.Equal(res.tested, tt.tested) {
				t.Errorf("tested %q, want %q\n%s", res.tested, tt.tested, res.output)
			}
			if !slices.Equal(res.linted, tt.linted) {
				t.Errorf("linted %q, want %q\n%s", res.linted, tt.linted, res.output)
			}
		})
	}
}

func TestChangedLeavesTheWholeRunToCI(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"go.mod", "lib/go.mod", "go.sum", "go.work", "go.work.sum", "Makefile", "build.env"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			r.write(name, fixture[name]+"\n")
			r.write("lib/core/core.go", "package core\n\n// One is one.\nfunc One() int { return 1 }\n")
			r.write("server/data.json", "1\n")
			res := r.run("dev")
			if res.exitCode != 0 {
				t.Fatalf("exit code %d\n%s", res.exitCode, res.output)
			}
			if want := []string{"lib/core"}; !slices.Equal(res.tested, want) {
				t.Errorf("tested %q, want %q\n%s", res.tested, want, res.output)
			}
			if !strings.Contains(res.output, "CI") {
				t.Errorf("output does not leave the whole run to CI:\n%s", res.output)
			}
		})
	}
}

func TestChangedRunsEveryPart(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("lib/other/other.go", "package other\n\nimport _ \"example.com/repo/lib/missing\"\n\nvar  forbidden = 1\n")
	r.write("lib/core/core.go", "package core\n\nfunc One() int { return 2 }\n")
	res := r.run("dev")
	if res.exitCode == 0 {
		t.Errorf("exit code 0\n%s", res.output)
	}
	for _, want := range []string{"forbidden", "need gofmt", "example.com/repo/lib/missing", "One() is not 1"} {
		if !strings.Contains(res.output, want) {
			t.Errorf("output does not name %q:\n%s", want, res.output)
		}
	}
	if want := []string{"checks", "lib/client", "lib/core", "lib/other", "server"}; !slices.Equal(res.tested, want) {
		t.Errorf("tested %q, want %q", res.tested, want)
	}
	if !slices.Contains(res.linted, "lib/other") {
		t.Errorf("linted %q, want lib/other among them", res.linted)
	}
}

func TestChangedFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		base   string
		change func(repo)
		output string
	}{
		{
			name:   "unknown base",
			base:   "no-such-branch",
			change: func(repo) {},
			output: "no-such-branch",
		},
		{
			name:   "empty base",
			change: func(repo) {},
			output: "CHANGED_FROM",
		},
		{
			name:   "failing test",
			base:   "dev",
			change: func(r repo) { r.write("lib/core/core.go", "package core\n\nfunc One() int { return 2 }\n") },
			output: "One() is not 1",
		},
		{
			name:   "dependent without tests no longer builds",
			base:   "dev",
			change: func(r repo) { r.write("lib/client/client.go", "package client\n") },
			output: "undefined: client.Two",
		},
		{
			name:   "unformatted file",
			base:   "dev",
			change: func(r repo) { r.write("lib/other/other.go", "package other\n\nvar  X = 1\n") },
			output: "lib/other/other.go",
		},
		{
			name: "import of a deleted package",
			base: "dev",
			change: func(r repo) {
				r.git("rm", "--quiet", "-r", "lib/client")
			},
			output: "example.com/repo/lib/client",
		},
		{
			name:   "deleted package only an external test imports",
			base:   "dev",
			change: func(r repo) { r.git("rm", "--quiet", "-r", "lib/probe") },
			output: "example.com/repo/lib/probe",
		},
		{
			name:   "deleted package only a test imports",
			base:   "dev",
			change: func(r repo) { r.git("rm", "--quiet", "-r", "lib/fake") },
			output: "example.com/repo/lib/fake",
		},
		{
			name: "codebase rule",
			base: "dev",
			change: func(r repo) {
				r.write("lib/other/other.go", "package other\n\nvar forbidden = 1\n")
			},
			output: "forbidden",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			tt.change(r)
			res := r.run(tt.base)
			if res.exitCode == 0 {
				t.Errorf("exit code 0\n%s", res.output)
			}
			if !strings.Contains(res.output, tt.output) {
				t.Errorf("output does not name %q:\n%s", tt.output, res.output)
			}
		})
	}
}
