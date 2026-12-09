package bus

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const rlimitHelperEnv = "MUXCODE_RLIMIT_HELPER"

// TestRaiseOpenFileLimitHelper is not a test: it is the process the tests
// below re-exec under a 256 soft limit. It optionally calls RaiseOpenFileLimit,
// then reports the limit a child it starts sees — the position a tmux server
// started by muxcode is in.
func TestRaiseOpenFileLimitHelper(t *testing.T) {
	mode := os.Getenv(rlimitHelperEnv)
	if mode == "" {
		t.Skip("helper process for TestRaiseOpenFileLimit*")
	}
	if mode == "raise" {
		var lim syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
			fmt.Println("CHILD=error:", err)
			return
		}
		fmt.Printf("CAP=%d\n", lim.Cur)
		set, err := RaiseOpenFileLimit()
		if err != nil {
			fmt.Println("CHILD=error:", err)
			return
		}
		fmt.Printf("SET=%d\n", set)
	}
	out, err := exec.Command("sh", "-c", "ulimit -S -n").Output()
	if err != nil {
		fmt.Println("CHILD=error:", err)
		return
	}
	fmt.Println("CHILD=" + strings.TrimSpace(string(out)))
}

// runRlimitHelper starts this test binary under a 256 soft limit — a fresh
// macOS shell — and returns its output: CAP (the runtime-raised limit before
// the call) and SET ("raise" mode only), plus the CHILD value, the limit its
// own child reported.
func runRlimitHelper(t *testing.T, mode string) (out, child string) {
	t.Helper()
	c := exec.Command("sh", "-c", `ulimit -S -n 256 || exit 3; exec "$0" -test.run='^TestRaiseOpenFileLimitHelper$'`, os.Args[0])
	c.Env = append(os.Environ(), rlimitHelperEnv+"="+mode)
	b, err := c.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 3 {
		t.Skip("cannot set a 256 soft open-file limit on this host")
	}
	out = string(b)
	m := regexp.MustCompile(`CHILD=(\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("helper reported no limit (err %v):\n%s", err, out)
	}
	return out, m[1]
}

// helperValue returns the number the helper printed as key=<n>.
func helperValue(t *testing.T, out, key string) uint64 {
	t.Helper()
	m := regexp.MustCompile(key + `=(\d+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("helper printed no %s value:\n%s", key, out)
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	return n
}

// The skip is decided from CAP, what the host allows, never from what the
// implementation set — one that always set 256 must fail, not skip.
func TestRaiseOpenFileLimit_ChildInheritsRaisedLimit(t *testing.T) {
	out, got := runRlimitHelper(t, "raise")
	capacity := helperValue(t, out, "CAP")
	if capacity <= 256 {
		t.Skipf("host allows only %d open files — nothing above the shell's 256 to raise to", capacity)
	}
	want := min(capacity, uint64(OpenFileLimitTarget))
	if set := helperValue(t, out, "SET"); set != want {
		t.Fatalf("RaiseOpenFileLimit set %d, want %d (min of host's %d and target %d)", set, want, capacity, OpenFileLimitTarget)
	}
	if got != strconv.FormatUint(want, 10) {
		t.Fatalf("child open-file limit = %s, want %d (the value RaiseOpenFileLimit set)", got, want)
	}
}

// Negative control: without the call, Go hands its children the shell's
// original limit — the defect, and proof the harness can see it.
func TestRaiseOpenFileLimit_WithoutCallChildKeepsShellLimit(t *testing.T) {
	if _, got := runRlimitHelper(t, "none"); got != "256" {
		t.Fatalf("child open-file limit without RaiseOpenFileLimit = %s, want 256", got)
	}
}
