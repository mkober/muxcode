package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// A notice whose Send landed in the inbox and failed at the bus-log append is
// completed, not abandoned: the record holds the task in flight, and once the
// log is writable the next check logs the notice, writes the one rescue row,
// wakes the requester and times the task out — sending no second copy. The
// failed send used to return early, and the next check read the delivery
// status as "done", timing out with no rescue row and no wake.
func TestIdleRescueReconcilesASendThatFailedAtTheLog(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)

	logPath := bus.LogPath(session)
	denyAppend(t, logPath)
	tick(d, now+2*idleTaskGracePeriod)
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Fatalf("the notice must reach the inbox exactly once while the log refuses the append, got %d", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Fatalf("a notice with an unwritten log row may not time the task out yet, got %q", task.Status)
	}

	if err := os.Chmod(logPath, 0o644); err != nil {
		t.Fatal(err)
	}
	tick(d, now+3*idleTaskGracePeriod)
	assertTimedOutOnce(t, session, req)
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 1 {
		t.Errorf("want the one rescue row diagnose reads, got %d", n)
	}
	msgs, _ := bus.Peek(session, "edit")
	if len(msgs) != 1 {
		t.Fatalf("want the one notice in edit's inbox, got %d", len(msgs))
	}
	if _, ok := bus.FindMessageByID(session, msgs[0].ID); !ok {
		t.Errorf("the notice's bus-log row was never reconciled")
	}
}

// A requester wake that fails keeps the task in flight; the next check wakes
// again without a second notice or rescue row, then times the task out.
func TestIdleRescueRetriesAFailedRequesterWake(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	wakeErr, wakes := errors.New("tmux: no server"), 0
	orig := requesterWakeFn
	requesterWakeFn = func(string, string) error { wakes++; return wakeErr }
	t.Cleanup(func() { requesterWakeFn = orig })

	now := time.Now().Unix() + 120
	for i := int64(0); i < 3; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Fatalf("an unwoken requester may not have its task timed out, got %q", task.Status)
	}

	wakeErr = nil
	tick(d, now+3*idleTaskGracePeriod)
	assertTimedOutOnce(t, session, req)
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 1 {
		t.Errorf("the retried wake wrote %d rescue rows, want one", n)
	}
	if wakes != 2 {
		t.Errorf("want the failed wake and its retry, got %d wakes", wakes)
	}
}

// A notice stranded in a `.consuming` claim — a reader died mid-read before
// the send wrote its delivery status or log row — is found under the inbox
// lock and restored, never sent again. A peek missed it, and the resend under
// the same ID left two copies for the requester. TestIdleRescueRestartSendsA
// RecordedNotice is the negative control: with no trace, the notice is sent.
func TestIdleRescueFindsANoticeInAStrandedClaim(t *testing.T) {
	_, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	notice := bus.NewMessage("daemon", "edit", "event", "no-answer", "stranded mid-read", "")
	if err := writePendingNotice(session, req.ID, pendingNotice{IdleSecs: 90, Pane: "❯ ", Notice: notice}); err != nil {
		t.Fatal(err)
	}
	line, err := bus.EncodeMessage(notice)
	if err != nil {
		t.Fatal(err)
	}
	inbox := bus.InboxPath(session, "edit")
	_ = os.Remove(inbox)
	if err := os.WriteFile(inbox+".consuming", append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	tick(New(session, 5, 8), time.Now().Unix()+120)
	if n := copiesOf(t, inbox, notice.ID); n != 1 {
		t.Fatalf("want the stranded notice alone, restored once, got %d copies", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Fatalf("want timed-out, got %q", task.Status)
	}
}

// A delivery status that cannot be read says nothing about the notice, so
// nothing is sent while it is unknown; once it reads as absent the notice
// goes out once. The read error used to count as "not sent".
func TestIdleRescueSendsNothingWhileDeliveryIsUnknown(t *testing.T) {
	_, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	notice := bus.NewMessage("daemon", "edit", "event", "no-answer", "status unreadable", "")
	if err := writePendingNotice(session, req.ID, pendingNotice{IdleSecs: 90, Pane: "❯ ", Notice: notice}); err != nil {
		t.Fatal(err)
	}
	status := bus.DeliveryPath(session, notice.ID)
	if err := os.MkdirAll(status, 0o755); err != nil {
		t.Fatal(err)
	}

	d := New(session, 5, 8)
	now := time.Now().Unix() + 120
	tick(d, now)
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Fatalf("an unknown delivery state sent %d notices", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Fatalf("want in flight while unknown, got %q", task.Status)
	}

	if err := os.Remove(status); err != nil {
		t.Fatal(err)
	}
	tick(d, now+idleTaskGracePeriod)
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Fatalf("want the notice sent once, got %d", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Fatalf("want timed-out, got %q", task.Status)
	}
}

// An ordinary rescue wakes the requester once: recording the notice sends
// nothing, and the one delivery belongs to finishIdleRescue. Both used to
// deliver, waking the requester twice for one notice.
func TestIdleRescueWakesTheRequesterOnce(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	wakes := 0
	orig := requesterWakeFn
	requesterWakeFn = func(string, string) error { wakes++; return nil }
	t.Cleanup(func() { requesterWakeFn = orig })

	now := time.Now().Unix() + 120
	for i := int64(0); i < 4; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	assertTimedOutOnce(t, session, req)
	if wakes != 1 {
		t.Errorf("want one requester wake, got %d", wakes)
	}
}

// A rescue row the lifecycle log refuses holds the task in flight — diagnose
// would lose its terminal evidence — and the next check writes the one row,
// keyed by task ID, then times out. LogLifecycle dropped the error and the
// task timed out with no row.
func TestIdleRescueRetriesAFailedRescueRow(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)

	lifecycle := bus.LifecycleLogPath(session)
	denyAppend(t, lifecycle)
	tick(d, now+2*idleTaskGracePeriod)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Fatalf("an unwritten rescue row may not time the task out, got %q", task.Status)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 0 {
		t.Fatalf("precondition: the refused write left %d rescue rows", n)
	}

	if err := os.Chmod(lifecycle, 0o644); err != nil {
		t.Fatal(err)
	}
	tick(d, now+3*idleTaskGracePeriod)
	assertTimedOutOnce(t, session, req)
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 1 {
		t.Errorf("want one rescue row, got %d", n)
	}
}

// denyAppend makes path read-only and proves an append is refused before the
// daemon runs, skipping where it is not (root); permissions restore on cleanup.
func denyAppend(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Skip("precondition: a read-only file must refuse an append (running as root?)")
	}
}

// copiesOf counts the rows carrying id in inbox and any `.consuming` beside it.
func copiesOf(t *testing.T, inbox, id string) int {
	t.Helper()
	n := 0
	for _, path := range []string{inbox, inbox + ".consuming"} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		n += strings.Count(string(data), id)
	}
	return n
}
