package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMaskPluginRepository(t *testing.T) {
	t.Parallel()
	const (
		key     = "-----BEGIN KEY-----\nabc\n-----END KEY-----"
		hello   = "Hi example/plugin! You've successfully authenticated, but GitHub does not provide shell access."
		masks   = "::add-mask::example/plugin\n::add-mask::example\n::add-mask::plugin\n"
		failure = "::error::GitHub did not name the repository of CI_PLUGIN_KEY\n"
	)
	for _, tc := range []struct {
		name       string
		key        string
		greeting   string
		wantLog    string
		wantOutput string
		wantFail   bool
	}{
		{"deploy key", key, hello, masks, "repository=example/plugin\n", false},
		{"key of a person", key, "Hi example! You've successfully authenticated, but GitHub does not provide shell access.", failure, "", true},
		{"key GitHub does not know", "other", hello, failure, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			programs, err := filepath.Abs("testdata")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			writeJSON(t, filepath.Join(dir, "meta.json"), map[string]any{"ssh_keys": []string{"ssh-ed25519 AAAA"}})
			output := filepath.Join(dir, "output")
			if err := os.WriteFile(output, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "mask-plugin-repository.sh")
			cmd.Env = append(environ(), "PATH="+programs+string(os.PathListSeparator)+os.Getenv("PATH"), "ANSWERS="+dir,
				"DEPLOY_KEY="+key, "GREETING="+tc.greeting, "CI_PLUGIN_KEY="+tc.key, "GITHUB_OUTPUT="+output)
			log, err := cmd.CombinedOutput()
			if (err != nil) != tc.wantFail {
				t.Fatalf("error %v, want failure %t; log:\n%s", err, tc.wantFail, log)
			}
			written, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if string(log) != tc.wantLog || string(written) != tc.wantOutput {
				t.Errorf("got log %q and output %q, want %q and %q", log, written, tc.wantLog, tc.wantOutput)
			}
		})
	}
}

func TestPluginCheckoutsUseTheMaskedRepository(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	checkouts := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "vars.CI_PLUGIN_REPOSITORY") {
			t.Errorf("%s: a step that reads the variable prints it", file)
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					ID   string
					Run  string
					With map[string]any
				}
			}
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatal(err)
		}
		for name, job := range workflow.Jobs {
			masked := false
			for _, step := range job.Steps {
				if step.ID == "plugin" && strings.HasSuffix(step.Run, "scripts/mask-plugin-repository.sh") {
					masked = true
				}
				if step.With["path"] != ".ci-plugin" {
					continue
				}
				checkouts++
				if !masked || step.With["repository"] != "${{ steps.plugin.outputs.repository }}" {
					t.Errorf("%s: job %s checks the plugin out without masking its repository first", file, name)
				}
			}
		}
	}
	if checkouts != 3 {
		t.Errorf("found %d checkouts of the plugin, want 3", checkouts)
	}
}
