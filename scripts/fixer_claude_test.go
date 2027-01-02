package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	fixerKey   = "relay-key-0123456789"
	fixerToken = "claude-token-0123456789"

	reasonIsSent    = "the fixer could not run; the reason is in the notification"
	notConfigured   = "the fixer could not run; no notification is configured"
	reasonIsNotSent = "the fixer could not run; the notification with the reason could not be sent"
)

type fixerRun struct {
	dir, log, output, summary, transcript, reason string
	env, args                                     []string
	err                                           error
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
		"OUT="+filepath.Join(dir, "claude.jsonl"), "REASON_FILE="+filepath.Join(dir, "fixer-reason"), "GITHUB_OUTPUT="+filepath.Join(dir, "output"),
		"GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"), "MODEL=some-model",
		"ANTHROPIC_BASE_URL=http://relay.invalid/anthropic", "RELAY_API_KEY="+fixerKey, "CLAUDE_CODE_OAUTH_TOKEN=")
	cmd.Env = append(cmd.Env, env...)
	log, err := cmd.CombinedOutput()
	return fixerRun{
		dir: dir, log: string(log), err: err,
		output:     readIfThere(t, filepath.Join(dir, "output")),
		summary:    readIfThere(t, filepath.Join(dir, "summary")),
		transcript: readIfThere(t, filepath.Join(dir, "claude.jsonl")),
		reason:     readIfThere(t, filepath.Join(dir, "fixer-reason")),
		env:        strings.Split(readIfThere(t, filepath.Join(dir, "env")), "\n"),
		args:       strings.Split(readIfThere(t, filepath.Join(dir, "args")), "\n"),
	}
}

const goodResult = `echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`

func TestFixerClaudeWritesTheReasonToItsFileOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, claude, want string
	}{
		{
			"an error of the API",
			`echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":418,"result":"blue · quolp"}'; exit 1`,
			"claude exited 1: blue · quolp (API status 418)",
		},
		{
			"a limit",
			`echo '{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["quolp (80)"]}'; exit 1`,
			"claude exited 1: quolp (80)",
		},
		{
			"an error result with exit code 0",
			`echo '{"type":"result","subtype":"success","is_error":true,"result":"quolp"}'`,
			"claude exited 0: quolp",
		},
		{
			"stderr only",
			`printf 'quolp:\n  100%% blue\n' >&2; exit 1`,
			"claude exited 1: quolp: 100% blue",
		},
		{
			"plain text on stdout only",
			`echo 'quolp'; exit 1`,
			"claude exited 1: quolp",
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
			goodResult + `; echo 'quolp' >&2; exit 2`,
			"claude exited 2: quolp",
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
			if want := tc.want + "\n"; run.reason != want {
				t.Errorf("got reason %q, want %q", run.reason, want)
			}
			if want := "::error::" + notConfigured + "\n"; run.log != want {
				t.Errorf("got log %q, want %q", run.log, want)
			}
			if want := notConfigured + "\n"; run.summary != want {
				t.Errorf("got summary %q, want %q", run.summary, want)
			}
			if want := "failed=" + notConfigured + "\n"; run.output != want {
				t.Errorf("got output %q, want %q", run.output, want)
			}
		})
	}
}

func TestFixerClaudeGoodResult(t *testing.T) {
	t.Parallel()
	run := runFixer(t, goodResult)
	if run.err != nil || run.log+run.output+run.summary+run.reason != "" {
		t.Errorf("got error %v, log %q, output %q, summary %q and reason %q; want a pass that reports no failure",
			run.err, run.log, run.output, run.summary, run.reason)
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
	if !strings.Contains(run.reason, "bad: ") {
		t.Fatalf("got reason %q, want what claude said", run.reason)
	}
	for _, credential := range []string{fixerKey, fixerToken, "github-token-0123456789", other} {
		for where, text := range map[string]string{"log": run.log, "output": run.output, "summary": run.summary, "reason": run.reason, "transcript": run.transcript} {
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
				"--disallowedTools Agent TaskStop WebFetch WebSearch mcp__* Edit(.github/**) Edit(.claude/**) Edit(.agents/**) Edit(AGENTS.md) " +
					"Bash(gh pr merge *) Bash(gh workflow *) Bash(git push *--force*) Bash(git push * -f*) --",
			} {
				if !strings.Contains(args, limit) {
					t.Errorf("arguments %q lack %s", args, limit)
				}
			}
		})
	}
}

type fixDevStep struct {
	Name, Run string
	Env       map[string]string
}

type fixDevJob struct {
	Outputs map[string]string
	Steps   []fixDevStep
}

func fixDevJobs(t *testing.T) map[string]fixDevJob {
	t.Helper()
	raw, err := os.ReadFile("../.github/workflows/fix-dev.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct{ Jobs map[string]fixDevJob }
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow.Jobs
}

func (j fixDevJob) step(t *testing.T, name string) fixDevStep {
	t.Helper()
	i := slices.IndexFunc(j.Steps, func(s fixDevStep) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("fix-dev.yml has no step %q", name)
	}
	return j.Steps[i]
}

var expression = regexp.MustCompile(`\$\{\{ *(.*?) *\}\}`)

// expand replaces the workflow expressions in text by their values.
func expand(t *testing.T, text string, values map[string]string) string {
	t.Helper()
	return expression.ReplaceAllStringFunc(text, func(match string) string {
		name := expression.FindStringSubmatch(match)[1]
		value, ok := values[name]
		if !ok {
			t.Errorf("the test has no value for the expression %q", name)
		}
		return value
	})
}

// addOutputs adds the outputs a step wrote to values, under the names later steps read them by.
func addOutputs(values map[string]string, step, output string) {
	for line := range strings.Lines(output) {
		if name, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "="); ok {
			values["steps."+step+".outputs."+name] = value
		}
	}
}

type stepRun struct{ log, output, summary, sent string }

// runStep runs a script of fix-dev.yml in dir. Its gh finds no branch, and a pull request only at
// PR_URL and an issue only at ISSUE_URL; its curl records the message it is given and fails when CURL_FAILS is set.
func runStep(t *testing.T, dir, script string, env ...string) stepRun {
	t.Helper()
	files := t.TempDir()
	writeProgram(t, files, "gh", `case "$1 $2" in
		"api repos/example/repo/git/ref/"*) exit 1 ;;
		"pr list") [ -z "${PR_URL:-}" ] || { echo "$PR_URL"; exit; }; [[ $* != *length* ]] || echo 0 ;;
		"issue list") [ -z "${ISSUE_URL:-}" ] || { echo "$ISSUE_URL"; exit; }; [[ $* != *length* ]] || echo 0 ;;
	esac`)
	writeProgram(t, files, "curl", `[ -z "${CURL_FAILS:-}" ] || { echo "curl: (22) error" >&2; exit 22; }
		for arg; do [[ $arg != text=* ]] || printf '%s\n' "${arg#text=}" >>"$SENT"; done`)
	cmd := exec.Command("bash", "-e", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(environ(), "PATH="+files+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_REPOSITORY=example/repo",
		"RUNNER_TEMP="+dir, "SHA=0123456789abcdef", "SHORT=0123456789ab", "RUN_URL=https://example.com/run",
		"TELEGRAM_TOKEN=", "TELEGRAM_CHAT=", "SENT="+filepath.Join(files, "sent"),
		"GITHUB_OUTPUT="+filepath.Join(files, "output"), "GITHUB_STEP_SUMMARY="+filepath.Join(files, "summary"))
	cmd.Env = append(cmd.Env, env...)
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	return stepRun{
		log:     string(log),
		output:  readIfThere(t, filepath.Join(files, "output")),
		summary: readIfThere(t, filepath.Join(files, "summary")),
		sent:    readIfThere(t, filepath.Join(files, "sent")),
	}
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
			run := runStep(t, t.TempDir(), fixDevJobs(t)["guard"].Steps[0].Run, "HAS_KEY="+tc.key, "HAS_BASE_URL="+tc.url)
			if want := "short=0123456789ab\n" + tc.want; run.output != want {
				t.Errorf("got %q, want %q", run.output, want)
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
		{"skipped", []string{"GUARD_OUTCOME=skipped: why", "FIX_RESULT=skipped"}, "skipped: why"},
		{"nothing opened", []string{"FIX_RESULT=success"}, "no PR or issue"},
		{"another step failed", []string{"FIX_RESULT=failure"}, "no PR or issue; the fixer itself failed: see the run"},
		{"the guard failed", []string{"FIX_RESULT=skipped", "SHORT="}, "no PR or issue; the fixer itself failed: see the run"},
		{"a fix", []string{"FIX_RESULT=success", "PR_URL=https://example.com/1"}, "fix PR opened: https://example.com/1"},
		{"an issue", []string{"FIX_RESULT=success", "ISSUE_URL=https://example.com/2"}, "needs-decision issue opened: https://example.com/2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runStep(t, "..", fixDevJobs(t)["notify"].step(t, "Notify").Run, append(tc.env, "TELEGRAM_TOKEN=some-token", "TELEGRAM_CHAT=1")...)
			if want := tc.want + "\n"; run.log != want || run.summary != want {
				t.Errorf("got log %q and summary %q, want %q", run.log, run.summary, want)
			}
			if want := "relay dev 0123456789ab red: " + tc.want + "\nhttps://example.com/run\n"; run.sent != want {
				t.Errorf("sent %q, want %q", run.sent, want)
			}
		})
	}
}

func TestFixDevReportsAGoodRun(t *testing.T) {
	t.Parallel()
	claude := runFixer(t, `echo '{"type":"assistant","message":{"content":[{"type":"text","text":"opened it"}]}}'; `+goodResult)
	run := runStep(t, claude.dir, fixDevJobs(t)["fix"].step(t, "Report the run").Run,
		"OUT="+filepath.Join(claude.dir, "claude.jsonl"), "OUTCOME=success", "FAILED=")
	result := `{"subtype":"success","is_error":false,"num_turns":null,"total_cost_usd":null}` + "\n"
	if want := "opened it\n\n" + result + "permission denials:\nfailed tool results:\n"; run.log != want {
		t.Errorf("got log %q, want %q", run.log, want)
	}
	if run.summary != result {
		t.Errorf("got summary %q, want %q", run.summary, result)
	}
}

// Runs what follows a failed Claude in fix-dev.yml, each step with the environment the workflow gives it.
func TestFixDevGivesTheReasonOnlyToTheNotification(t *testing.T) {
	t.Parallel()
	const marker = "quolp"
	const pr = "https://example.com/1"
	ends := []struct{ name, claude, reason string }{
		{
			"an error result",
			`echo '{"type":"assistant","message":{"content":[{"type":"text","text":"quolp"}]}}'
			echo '{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"quolp"}]}}'
			echo '{"type":"result","subtype":"success","is_error":true,"result":"quolp","permission_denials":[{"tool_name":"quolp"}]}'; exit 1`,
			"claude exited 1: quolp",
		},
		{"stderr only", `echo quolp >&2; exit 1`, "claude exited 1: quolp"},
		{"plain output", `echo quolp; exit 1`, "claude exited 1: quolp"},
	}
	notifications := []struct {
		name, token, curlFails, line, outcome string
		sent                                  func(reason string) string
	}{
		{"sent", "some-token", "", reasonIsSent, reasonIsSent, func(reason string) string { return "the fixer could not run: " + reason }},
		{"not configured", "", "", notConfigured, notConfigured, nil},
		{"not sent at first", "some-token", "1", reasonIsSent, reasonIsNotSent, func(string) string { return reasonIsNotSent }},
	}
	for _, end := range ends {
		for _, notification := range notifications {
			t.Run(end.name+", "+notification.name, func(t *testing.T) {
				t.Parallel()
				jobs := fixDevJobs(t)
				configured := notification.token != ""
				claude := runFixer(t, end.claude, "HAS_NOTIFICATION="+strconv.FormatBool(configured))
				values := map[string]string{
					"runner.temp": claude.dir, "github.token": "", "github.run_id": "1", "github.server_url": "https://example.com",
					"github.repository": "example/repo", "secrets.RELEASE_TELEGRAM_TOKEN": notification.token, "vars.RELEASE_TELEGRAM_CHAT": "1",
					"needs.guard.outputs.outcome": "", "needs.guard.outputs.short": "0123456789ab", "needs.fix.result": "failure",
					"steps.claude.outcome": "failure", "steps.claude.outputs.failed": "", "steps.notify.outputs.notified": "",
				}
				addOutputs(values, "claude", claude.output)
				public := []string{claude.log, claude.output, claude.summary}
				var sent string
				run := func(dir string, step fixDevStep, env ...string) stepRun {
					for name, value := range step.Env {
						env = append(env, name+"="+expand(t, value, values))
					}
					got := runStep(t, dir, step.Run, append(env, "PR_URL="+pr)...)
					public = append(public, got.log, got.output, got.summary)
					public = append(public, env...)
					sent += got.sent
					return got
				}

				if got := run(claude.dir, jobs["fix"].step(t, "Report the run")); got.log != notification.line+"\n" {
					t.Errorf("the report prints %q, want %q", got.log, notification.line)
				}
				if configured {
					script, err := os.ReadFile("fixer-notify.sh")
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(claude.dir, "fixer-notify.sh"), script, 0o700); err != nil {
						t.Fatal(err)
					}
					got := run(claude.dir, jobs["fix"].step(t, "Notify why Claude could not run"), "CURL_FAILS="+notification.curlFails)
					addOutputs(values, "notify", got.output)
				}
				for name, value := range jobs["fix"].Outputs {
					values["needs.fix.outputs."+name] = expand(t, value, values)
					public = append(public, values["needs.fix.outputs."+name])
				}
				if got, want := run("..", jobs["notify"].step(t, "Notify")), "fix PR opened: "+pr+"; "+notification.outcome+"\n"; got.log != want || got.summary != want {
					t.Errorf("got log %q and summary %q, want %q", got.log, got.summary, want)
				}

				var want string
				if notification.sent != nil {
					want = "relay dev 0123456789ab red: fix PR opened: " + pr + "; " + notification.sent(end.reason) + "\nhttps://example.com/example/repo/actions/runs/1\n"
				}
				if sent != want {
					t.Errorf("sent %q, want %q", sent, want)
				}
				for _, text := range public {
					if strings.Contains(text, marker) {
						t.Errorf("%q shows what claude said", text)
					}
				}
			})
		}
	}
}
