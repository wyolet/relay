package catalogserver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

const orphanProbeEnv = "CATALOGSERVER_ORPHAN_PROBE_MIRROR"

// The probe runs in its own process: it adopts orphans the way a container's
// PID 1 does, and other tests' git children must not be counted.
func TestMirror_FetchLeavesNoOrphanedProcess(t *testing.T) {
	if mirrorDir := os.Getenv(orphanProbeEnv); mirrorDir != "" {
		fmt.Print(fetchAndListChildren(t, mirrorDir, os.Getenv(orphanProbeEnv+"_URL")))
		return
	}
	src := newSourceRepo(t)
	src.commit(catalogTree(fixtureAPIVersion, "Rocket"), oldCommit)

	probe := exec.Command(os.Args[0], "-test.run=^TestMirror_FetchLeavesNoOrphanedProcess$")
	probe.Env = append(os.Environ(), orphanProbeEnv+"="+t.TempDir()+"/mirror", orphanProbeEnv+"_URL="+src.dir)
	out, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("probe: %v\n%s", err, out)
	}
	children, _, _ := strings.Cut(string(out), "PASS")
	if strings.TrimSpace(children) != "" {
		t.Fatalf("processes left under the fetching process:\n%s", children)
	}
}

func fetchAndListChildren(t *testing.T, mirrorDir, url string) string {
	const prSetChildSubreaper = 36
	if _, _, errno := syscall.Syscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
		t.Fatalf("prctl: %v", errno)
	}
	m := &Mirror{Repo: Repo{Dir: mirrorDir}, URL: url}
	ctx := context.Background()
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	stats, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var children strings.Builder
	for _, e := range stats {
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...
		_, afterComm, ok := strings.Cut(string(stat), ") ")
		if !ok {
			continue
		}
		if f := strings.Fields(afterComm); len(f) > 1 && f[1] == fmt.Sprint(os.Getpid()) {
			fmt.Fprintf(&children, "pid %s state %s\n", e.Name(), f[0])
		}
	}
	return children.String()
}
