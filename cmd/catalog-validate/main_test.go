package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/manifest"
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
	refused := policytest.NamingAHost()
	for _, r := range policytest.Malformed() {
		refused = append(refused, policytest.RefusedRef{Ref: r.Ref, Err: "models: " + r.Err})
	}
	for _, tc := range refused {
		t.Run(tc.Ref, func(t *testing.T) {
			t.Parallel()
			ref, err := json.Marshal(tc.Ref)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			doc := "apiVersion: " + manifest.APIVersion + "\nkind: Policy\nmetadata:\n  name: p\n  owner: {kind: system}\nspec:\n  models: [" + string(ref) + "]\n"
			if err := os.WriteFile(filepath.Join(dir, "policy.yaml"), []byte(doc), 0o600); err != nil {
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
