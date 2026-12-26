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

const (
	fixerKey   = "relay-key-0123456789"
	fixerToken = "claude-token-0123456789"
)

type fixerRun struct {
	log, output, summary, transcript string
	env, args                        []string
	err                              error
}

// writeProgram puts an executable shell script called name into dir.
func writeProgram(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func readIfThere(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// runFixer runs fixer-claude.sh with a claude that records its environment and arguments, then runs body.
func runFixer(t *testing.T, body string, env ...string) fixerRun {
	t.Helper()
	dir := t.TempDir()
	writeProgram(t, dir, "claude", `env >"$RUNNER_TEMP/env"; printf '%s\n' "$@" >"$RUNNER_TEMP/args"`+"\n"+body)
	prompt := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(prompt, []byte("find the cause"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "fixer-claude.sh", prompt)
	inherited := slices.DeleteFunc(environ(), func(v string) bool {
		return strings.HasPrefix(v, "ANTHROPIC_") || strings.HasPrefix(v, "CLAUDE_") || strings.HasPrefix(v, "GH_")
	})
	cmd.Env = append(inherited, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "RUNNER_TEMP="+dir,
		"OUT="+filepath.Join(dir, "claude.jsonl"), "GITHUB_OUTPUT="+filepath.Join(dir, "output"),
		"GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"), "MODEL=some-model",
		"ANTHROPIC_BASE_URL=http://relay.invalid/anthropic", "RELAY_API_KEY="+fixerKey, "CLAUDE_CODE_OAUTH_TOKEN=")
	cmd.Env = append(cmd.Env, env...)
	log, err := cmd.CombinedOutput()
	return fixerRun{
		log: string(log), err: err,
		output:     readIfThere(t, filepath.Join(dir, "output")),
		summary:    readIfThere(t, filepath.Join(dir, "summary")),
		transcript: readIfThere(t, filepath.Join(dir, "claude.jsonl")),
		env:        strings.Split(readIfThere(t, filepath.Join(dir, "env")), "\n"),
		args:       strings.Split(readIfThere(t, filepath.Join(dir, "args")), "\n"),
	}
}

const goodResult = `echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`

func TestFixerClaudeShowsWhyItFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, claude, want string
	}{
		{
			"an error of the API",
			`echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key · Fix external API key"}'; exit 1`,
			"claude exited 1: Invalid API key · Fix external API key (API status 401)",
		},
		{
			"a limit",
			`echo '{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["Reached maximum number of turns (80)"]}'; exit 1`,
			"claude exited 1: Reached maximum number of turns (80)",
		},
		{
			"an error result with exit code 0",
			`echo '{"type":"result","subtype":"success","is_error":true,"result":"Overloaded"}'`,
			"claude exited 0: Overloaded",
		},
		{
			"stderr only",
			`printf 'error: unknown option\n  100%% sure\n' >&2; exit 1`,
			"claude exited 1: error: unknown option 100% sure",
		},
		{
			"plain text on stdout only",
			`echo 'Cannot start'; exit 1`,
			"claude exited 1: Cannot start",
		},
		{
			"a transcript without a result",
			`echo '{"type":"system","subtype":"init"}'`,
			"claude exited 0: no result and no error text",
		},
		{
			"no output",
			`exit 3`,
			"claude exited 3: no result and no error text",
		},
		{
			"a good result and a failing exit code",
			goodResult + `; echo 'crashed on exit' >&2; exit 2`,
			"claude exited 2: crashed on exit",
		},
		{
			"out of time",
			`exit 124`,
			"claude was stopped after 30m: no result and no error text",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runFixer(t, tc.claude)
			if run.err == nil {
				t.Error("the step passed")
			}
			if want := "::error title=The fixer itself failed::" + strings.ReplaceAll(tc.want, "%", "%25") + "\n"; !strings.Contains(run.log, want) {
				t.Errorf("log %q lacks %q", run.log, want)
			}
			if !strings.Contains(run.summary, tc.want) {
				t.Errorf("summary %q lacks %q", run.summary, tc.want)
			}
			if want := "reason=" + tc.want + "\n"; run.output != want {
				t.Errorf("got output %q, want %q", run.output, want)
			}
		})
	}
}

func TestFixerClaudeGoodResult(t *testing.T) {
	t.Parallel()
	run := runFixer(t, goodResult)
	if run.err != nil || run.output != "" || run.summary != "" {
		t.Errorf("got error %v, output %q and summary %q; want a pass that reports no failure", run.err, run.output, run.summary)
	}
	if !strings.Contains(run.transcript, `"result":"done"`) {
		t.Errorf("transcript %q lacks the result", run.transcript)
	}
}

func TestFixerClaudePrintsNoCredential(t *testing.T) {
	t.Parallel()
	const other = "sk-ant-other-0123456789"
	run := runFixer(t, `
		say="bad: $ANTHROPIC_CUSTOM_HEADERS $CLAUDE_CODE_OAUTH_TOKEN $GH_TOKEN `+other+`"
		echo "$say" >&2
		jq -nc --arg say "$say" '{type: "result", subtype: "success", is_error: true, result: $say}'
		exit 1`,
		"CLAUDE_CODE_OAUTH_TOKEN="+fixerToken, "GH_TOKEN=github-token-0123456789")
	if !strings.Contains(run.output, "bad: ") {
		t.Fatalf("output %q lacks the reason", run.output)
	}
	for _, credential := range []string{fixerKey, fixerToken, "github-token-0123456789", other} {
		for where, text := range map[string]string{"log": run.log, "output": run.output, "summary": run.summary, "transcript": run.transcript} {
			if strings.Contains(text, credential) {
				t.Errorf("the %s shows %s", where, credential)
			}
		}
	}
}

func TestFixerClaudeSignIn(t *testing.T) {
	t.Parallel()
	signIn := []string{"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "CLAUDE_CODE_OAUTH_TOKEN=", "ANTHROPIC_CUSTOM_HEADERS=", "RELAY_API_KEY=", "X-WR-"}
	for _, tc := range []struct {
		name          string
		env           []string
		wantEnv       []string
		mode, notMode string
	}{
		{"with the relay key", nil, []string{"ANTHROPIC_API_KEY=" + fixerKey}, "--bare", "--safe-mode"},
		{
			"with the token",
			[]string{"CLAUDE_CODE_OAUTH_TOKEN=" + fixerToken},
			[]string{"ANTHROPIC_CUSTOM_HEADERS=X-WR-API-Key: " + fixerKey, "CLAUDE_CODE_OAUTH_TOKEN=" + fixerToken, "X-WR-Proxy-Mode: Proxy"},
			"--safe-mode", "--bare",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runFixer(t, goodResult, tc.env...)
			if run.err != nil {
				t.Fatal(run.err, run.log)
			}
			var got []string
			for _, line := range run.env {
				if slices.ContainsFunc(signIn, func(name string) bool { return strings.HasPrefix(line, name) }) {
					got = append(got, line)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.wantEnv) {
				t.Errorf("claude signs in with %q, want %q", got, tc.wantEnv)
			}
			if !slices.Contains(run.args, tc.mode) || slices.Contains(run.args, tc.notMode) {
				t.Errorf("arguments %q, want %s and not %s", run.args, tc.mode, tc.notMode)
			}
			args := strings.Join(run.args, " ")
			for _, limit := range []string{
				"--setting-sources user", "--tools Bash,Read,Edit", "--strict-mcp-config", "--permission-mode dontAsk",
				"--max-turns 80", "--max-budget-usd 5", "--model some-model", `"availableModels":["some-model"]`,
			} {
				if !strings.Contains(args, limit) {
					t.Errorf("arguments %q lack %s", args, limit)
				}
			}
		})
	}
}

// fixDevStep runs the only step of a job of fix-dev.yml, with a gh that finds no branch, pull request or issue.
func fixDevStep(t *testing.T, job string, env ...string) (output string) {
	t.Helper()
	raw, err := os.ReadFile("../.github/workflows/fix-dev.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct{ Steps []struct{ Run string } }
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeProgram(t, dir, "gh", `case "$1 $2" in
		"api repos/example/repo/git/ref/"*) exit 1 ;;
		"pr list") [ -z "${PR_URL:-}" ] || { echo "$PR_URL"; exit; }; [[ $* != *length* ]] || echo 0 ;;
		"issue list") [[ $* != *length* ]] || echo 0 ;;
	esac`)
	cmd := exec.Command("bash", "-e", "-c", workflow.Jobs[job].Steps[0].Run)
	cmd.Env = append(environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_REPOSITORY=example/repo",
		"SHA=0123456789abcdef", "TELEGRAM_TOKEN=", "GITHUB_OUTPUT="+filepath.Join(dir, "output"), "GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"))
	cmd.Env = append(cmd.Env, env...)
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	return readIfThere(t, filepath.Join(dir, "output")) + readIfThere(t, filepath.Join(dir, "summary"))
}

func TestFixDevGuardNeedsTheSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, url, want string
	}{
		{"both set", "true", "true", "run=true\n"},
		{"no key", "false", "true", "run=false\noutcome=skipped: DEV_FIXER_RELAY_KEY is not set, so the fixer cannot sign in\n"},
		{"no address", "true", "false", "run=false\noutcome=skipped: DEV_FIXER_BASE_URL is not set, so the fixer cannot sign in\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := fixDevStep(t, "guard", "DEV_FIXER_RELAY_KEY="+tc.key, "DEV_FIXER_BASE_URL="+tc.url)
			if want := "short=0123456789ab\n" + tc.want; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestFixDevOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"skipped", []string{"GUARD_OUTCOME=skipped: why", "FIX_RESULT=skipped"}, "skipped: why\n"},
		{"nothing opened", []string{"FIX_RESULT=success"}, "no PR or issue\n"},
		{"claude failed", []string{"FIX_RESULT=failure", "REASON=claude exited 1: Overloaded"}, "no PR or issue; the fixer itself failed: claude exited 1: Overloaded\n"},
		{"another step failed", []string{"FIX_RESULT=failure"}, "no PR or issue; the fixer itself failed: see the run\n"},
		{"the guard failed", []string{"FIX_RESULT=skipped"}, "no PR or issue; the fixer itself failed: see the run\n"},
		{"a fix", []string{"FIX_RESULT=success", "PR_URL=https://example.com/1"}, "fix PR opened: https://example.com/1\n"},
		{"a fix, then a failure", []string{"FIX_RESULT=failure", "REASON=why", "PR_URL=https://example.com/1"}, "fix PR opened: https://example.com/1; the fixer itself failed: why\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := fixDevStep(t, "notify", tc.env...); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
