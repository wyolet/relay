package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyolet/relay/pkg/catalogkind/policy/policytest"
)

const runAsCommand = "CATALOG_VALIDATE_TEST_RUN_MAIN"

// TestMain runs the command itself when a test starts this binary with runAsCommand set.
func TestMain(m *testing.M) {
	if os.Getenv(runAsCommand) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestRefusesPolicyModelRefs(t *testing.T) {
	for _, tc := range policytest.Refused() {
		t.Run(tc.Ref, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "policy.yaml"), []byte(policytest.Manifest(t, tc.Ref)), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], dir)
			cmd.Env = append(os.Environ(), runAsCommand+"=1")
			out, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("exit = %v, want 1; output:\n%s", err, out)
			}
			if want := `apply: Policy "p": policy "p": ` + tc.Err + "\n"; !strings.Contains(string(out), want) {
				t.Errorf("output does not hold %q:\n%s", want, out)
			}
		})
	}
}
