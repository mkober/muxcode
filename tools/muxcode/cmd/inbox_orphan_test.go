package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// orphanListenerEnv makes this test binary's TestMain run the real
// `muxcode inbox --poll --loop` instead of the tests, so a test can start a
// listener as a separate process under a parent of its choosing.
const orphanListenerEnv = "MUXCODE_TEST_ORPHAN_LISTENER"

// listenerEnv is the environment a listener child needs: helper mode, the
// test's bus through MUXCODE_BUS_BASE, and no tmux server (TMUX_TMPDIR in the
// test's dir), so it can never touch a real session.
func listenerEnv(t *testing.T, dir, session, role string) []string {
	t.Helper()
	tmuxDir := filepath.Join(dir, "tmux")
	if err := os.MkdirAll(tmuxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(), orphanListenerEnv+"=1", "BUS_SESSION="+session, "AGENT_ROLE="+role,
		bus.BusDirBaseEnv+"="+dir, "TMUX=", "TMUX_PANE=", "TMUX_TMPDIR="+tmuxDir)
}

// orphanListenerSession sets up a bus session in a temp dir for these tests.
func orphanListenerSession(t *testing.T) (dir, session string) {
	t.Helper()
	dir = t.TempDir()
	bus.SetBusDirBase(dir)
	t.Cleanup(bus.ResetBusDirBase)
	session = "test-orphan-listener"
	if err := bus.Init(session, filepath.Join(dir, "memory")); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return dir, session
}

// startOrphanedListener starts a listener under a /bin/sh that backgrounds it,
// lingers long enough for the listener to record sh as its parent, then exits.
// It returns the listener's pid once sh is gone. Stdout goes to /dev/null —
// the pipe nobody reads.
func startOrphanedListener(t *testing.T, dir, session, role string) int {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sh := exec.Command("/bin/sh", "-c", `"$0" >/dev/null 2>&1 & echo $!; sleep 2`, self)
	sh.Env = listenerEnv(t, dir, session, role)
	out, err := sh.Output()
	if err != nil {
		t.Fatalf("starting the listener: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("listener pid %q: %v", out, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

// startLiveListener starts a listener whose parent is this test process, which
// outlives it. The returned channel closes once the listener has exited and
// been reaped.
func startLiveListener(t *testing.T, dir, session, role string) (int, <-chan struct{}) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self)
	c.Env = listenerEnv(t, dir, session, role)
	if err := c.Start(); err != nil {
		t.Fatalf("starting the listener: %v", err)
	}
	exited := make(chan struct{})
	go func() { _ = c.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = c.Process.Kill()
		<-exited
	})
	return c.Process.Pid, exited
}

func waitFor(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out after %s waiting for %s", limit, what)
}

// TestOrphanedListenerExitsWithoutConsuming is MUX-156's 2026-09-08 and
// 2026-09-10 orphans fixed: once its parent is gone the listener exits on its
// next tick — before reading the inbox — and releases the polling marker, so a
// message sent to the role after the parent died stays in the inbox with no
// receipt for a live listener to take. Before Phase 2 the orphan stayed alive,
// held IsPolling and acked that message into /dev/null.
func TestOrphanedListenerExitsWithoutConsuming(t *testing.T) {
	dir, session := orphanListenerSession(t)
	pid := startOrphanedListener(t, dir, session, "build")

	m := bus.NewMessage("edit", "build", "request", "build", "run the build", "")
	if err := bus.Send(session, m); err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitFor(t, 10*time.Second, "the orphaned listener to exit", func() bool { return !bus.CheckProcAlive(pid) })

	if bus.IsPolling(session, "build") {
		t.Error("the exited orphan still holds the polling marker")
	}
	if msgs, _ := bus.Peek(session, "build"); len(msgs) != 1 || msgs[0].ID != m.ID {
		t.Errorf("the message must stay in build's inbox for a live listener, got %+v", msgs)
	}
	if ds, _ := bus.ReadDeliveryStatus(session, m.ID); ds.AckedAt != 0 {
		t.Errorf("the orphan acked a message it never handed to a reader: %+v", ds)
	}
}

// TestLiveListenerReturnsWithoutConsuming is the orphan test's negative
// control and MUX-255's fix: a listener whose parent is alive neither exits by
// itself across several ticks nor stops counting for IsPolling; on the role's
// next message it returns and releases the marker, leaving the message in the
// inbox with no receipt. The agent's own read then consumes it with an ack
// receipt by its role, and a second read finds nothing — delivered once. Before
// MUX-255 the listener consumed and acked it, the only copy in its output.
func TestLiveListenerReturnsWithoutConsuming(t *testing.T) {
	dir, session := orphanListenerSession(t)
	pid, exited := startLiveListener(t, dir, session, "build")
	waitFor(t, 10*time.Second, "the listener to claim the polling marker", func() bool {
		return bus.IsPolling(session, "build")
	})

	time.Sleep(5 * time.Second)
	select {
	case <-exited:
		t.Fatalf("a listener with a live parent exited by itself (pid %d)", pid)
	default:
	}
	if !bus.IsPolling(session, "build") {
		t.Error("a live listener no longer counts for IsPolling")
	}

	m := bus.NewMessage("edit", "build", "request", "build", "run the build", "")
	if err := bus.Send(session, m); err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitFor(t, 10*time.Second, "the listener to return on the message", func() bool {
		select {
		case <-exited:
			return true
		default:
			return false
		}
	})
	if bus.IsPolling(session, "build") {
		t.Error("the returned listener still holds the polling marker")
	}
	if msgs, _ := bus.Peek(session, "build"); len(msgs) != 1 || msgs[0].ID != m.ID {
		t.Fatalf("the message must stay in build's inbox for the agent's read, got %+v", msgs)
	}
	if ds, _ := bus.ReadDeliveryStatus(session, m.ID); ds.AckedAt != 0 {
		t.Fatalf("the listener wrote a receipt for a message no agent read: %+v", ds)
	}

	if got := readInbox(session, "build", "", false); len(got) != 1 || got[0].ID != m.ID {
		t.Fatalf("the agent's read must return the message, got %+v", got)
	}
	ds, _ := bus.ReadDeliveryStatus(session, m.ID)
	if ds.AckedBy != "build" || ds.ReceiptKind != bus.ReceiptKindAck || ds.AckedPID != os.Getpid() {
		t.Errorf("want an ack receipt by build naming the reader %d, got %+v", os.Getpid(), ds)
	}
	if again := readInbox(session, "build", "", false); len(again) != 0 {
		t.Errorf("a second read returned the message again: %+v", again)
	}
}

// TestListenerNoticeNamesWithoutPayload pins the notice a returning listener
// prints: every waiting message's id, sender and action, and the read command
// — honouring --from — but no payload, so the notice alone cannot be acted on.
func TestListenerNoticeNamesWithoutPayload(t *testing.T) {
	a := bus.NewMessage("edit", "commit", "request", "commit", "secret-payload-a", "")
	b := bus.NewMessage("daemon", "commit", "request", "spawn-task", "secret-payload-b", "")
	got := listenerNotice([]bus.Message{a, b}, "")
	for _, want := range []string{"2 bus message(s)", "NOT yet read", a.ID + " from edit: request commit",
		b.ID + " from daemon: request spawn-task", "Run `muxcode inbox` now"} {
		if !strings.Contains(got, want) {
			t.Errorf("notice lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "secret-payload") {
		t.Errorf("the notice carries a payload:\n%s", got)
	}
	if got := listenerNotice([]bus.Message{a}, "edit"); !strings.Contains(got, "Run `muxcode inbox --from edit` now") {
		t.Errorf("a --from listener must name the filtered read:\n%s", got)
	}
}
