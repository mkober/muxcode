package bus

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// processTableProbe attempts the read Codex's workspace-write sandbox refuses —
// listing a process with ps — and returns its error. It reads no environment
// variable: MUXCODE_CODEX_SANDBOX names what an agent launches with, not what
// this process may do, so only the probe decides (MUX-250).
var processTableProbe = func() error {
	return exec.Command("ps", "-o", "pid=", "-p", strconv.Itoa(os.Getpid())).Run()
}

// skipIfProcessTableRefused skips t, by name, when its fixture needs the real
// process table and the probe is refused. The reason names the sandbox, so the
// skip is never read as a pass; a test whose fixture only incidentally reads
// the table is fixed instead (pinActor, the reaper's ready markers).
func skipIfProcessTableRefused(t *testing.T) {
	t.Helper()
	if err := processTableProbe(); err != nil {
		t.Skipf("sandbox: the process table is unreadable here (ps: %v), as under Codex's workspace-write sandbox, and this test needs it (MUX-250)", err)
	}
}

// TestPsListRunnerListsThisProcess reads the real process table through the
// production psListRunner — every other test pins it — and finds this process
// and its parent in the "<pid> <ppid> <command>" shape agentRuntimeAncestor
// parses. It needs the table, so it is the suite's test on the sandbox skip
// road.
func TestPsListRunnerListsThisProcess(t *testing.T) {
	skipIfProcessTableRefused(t)
	out, err := psListRunner()
	if err != nil {
		t.Fatalf("psListRunner: %v", err)
	}
	want := fmt.Sprintf("%d %d ", os.Getpid(), os.Getppid())
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.Join(strings.Fields(line), " ")+" ", want) {
			return
		}
	}
	t.Errorf("ps output holds no line starting %q for this process", want)
}
