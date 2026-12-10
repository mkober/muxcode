package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

const workShell = "shell pid 500: gh pr checks 294 --watch"

// stubLiveWork makes the rescue's live-work question answer *answer and *err,
// read on every call, so a test can end the shell between checks.
func stubLiveWork(t *testing.T, answer *string, err *error) {
	t.Helper()
	orig := liveWorkFn
	liveWorkFn = func(string, string) (string, error) { return *answer, *err }
	t.Cleanup(func() { liveWorkFn = orig })
}

// MUX-253: an idle Claude agent with a live background shell of its own is
// not re-queued, gets no notice and keeps its task in flight, with one
// declined row naming the shell; when the shell exits the rescue proceeds a
// full grace period later.
func TestIdleRescueDeclinesForBackgroundShell(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	shell, noErr := workShell, error(nil)
	stubLiveWork(t, &shell, &noErr)

	now := time.Now().Unix() + 120
	for i := int64(0); i < 6; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Errorf("an agent waiting on its own shell was re-queued %d times", n)
	}
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Errorf("the requester got %d no-answer notices", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Errorf("the task must stay in flight, got %q", task.Status)
	}
	rows := lifecycleDetails(t, session, "idle-task-rescue-declined")
	if len(rows) != 1 || !strings.Contains(rows[0], workShell) {
		t.Fatalf("want one declined row naming the shell, got %q", rows)
	}

	shell = ""
	ended := now + 6*idleTaskGracePeriod
	tick(d, ended)
	tick(d, ended+idleTaskGracePeriod-1)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Fatalf("re-queued within a grace period of the shell exiting (%d)", n)
	}
	tick(d, ended+idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Errorf("one grace period after the shell exits the request is re-queued once, got %d", n)
	}
}

// Negative control: with only the listener (the probe answers no work) the
// agent is re-queued and then timed out, as before.
func TestIdleRescueRescuesListenerOnlyAgent(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	for i := int64(0); i < 3; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Errorf("want one re-queue, got %d", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Errorf("want timed-out, got %q", task.Status)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue-live-work-unknown"); n != 0 {
		t.Errorf("a readable tree wrote %d live-work-unknown rows", n)
	}
}

// MUX-255: the retry re-queues a request the agent consumed and never answered
// under the task's own id. Re-queued with a plain Send, the in-flight task
// itself refused it as a duplicate, and the retry put nothing back.
func TestIdleRetryRequeuesUnderTheTaskID(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	if got, err := bus.Receive(session, "commit"); err != nil || len(got) != 1 {
		t.Fatalf("precondition: the agent consumes the request, got %d (%v)", len(got), err)
	}
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Fatalf("want one retry, got %d", n)
	}
	msgs, _ := bus.Peek(session, "commit")
	if len(msgs) != 1 || msgs[0].ID != req.ID || msgs[0].Payload != req.Payload {
		t.Fatalf("want the request re-queued as %s %q, inbox holds %+v", req.ID, req.Payload, msgs)
	}
}

// Negative control: a request still unread is not queued a second time — the
// agent's next read would return both copies and do the work twice.
func TestIdleRetryLeavesAnUnreadRequestSingle(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Fatalf("the wake is still the retry: want one row, got %d", n)
	}
	msgs, _ := bus.Peek(session, "commit")
	if len(msgs) != 1 || msgs[0].ID != req.ID {
		t.Fatalf("want the one unread request, inbox holds %+v", msgs)
	}
}

// A re-queue that fails spends nothing: no retry row, and the next check
// retries rather than going straight to the no-answer notice.
func TestIdleRetryFailureLeavesTheRetryUnspent(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	if _, err := bus.Receive(session, "commit"); err != nil {
		t.Fatal(err)
	}
	inbox := bus.InboxPath(session, "commit")
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)
	tick(d, now+2*idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Fatalf("a failed re-queue wrote %d retry rows", n)
	}
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Fatalf("a failed retry went on to %d no-answer notices", n)
	}
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	tick(d, now+3*idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Fatalf("once the inbox is readable the retry runs: want one row, got %d", n)
	}
	if msgs, _ := bus.Peek(session, "commit"); len(msgs) != 1 || msgs[0].ID != req.ID {
		t.Fatalf("want the request re-queued, inbox holds %+v", msgs)
	}
}

// When the request is still unread the wake is the whole retry: a failed wake
// spends nothing, and the retry runs on a later check once the wake works.
func TestIdleRetryFailedWakeLeavesTheRetryUnspent(t *testing.T) {
	d, session, _ := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	wakeErr := errors.New("tmux: no server")
	orig := idleWakeFn
	idleWakeFn = func(string, string) error { return wakeErr }
	t.Cleanup(func() { idleWakeFn = orig })

	now := time.Now().Unix() + 120
	for i := int64(0); i < 3; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Fatalf("a failed wake wrote %d retry rows", n)
	}
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Fatalf("a failed wake went on to %d no-answer notices", n)
	}
	wakeErr = nil
	tick(d, now+3*idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Fatalf("once the wake works the retry runs: want one row, got %d", n)
	}
	if msgs, _ := bus.Peek(session, "commit"); len(msgs) != 1 {
		t.Fatalf("the retries queued no second copy, inbox holds %d", len(msgs))
	}
}

// A timeout write that fails after the notice is retried on the next check,
// with no second notice.
func TestIdleRescueRetriesAFailedTimeoutWrite(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)

	dir := bus.TaskDir(session)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	tick(d, now+2*idleTaskGracePeriod)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Skipf("precondition: a read-only tasks dir must refuse the write (running as root?), got %q", task.Status)
	}
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Fatalf("want the notice sent once, got %d", n)
	}

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tick(d, now+3*idleTaskGracePeriod)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Fatalf("the next check must write the timeout, got %q", task.Status)
	}
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Errorf("the timeout retry sent %d notices, want still one", n)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 1 {
		t.Errorf("want one rescue row, got %d", n)
	}
}

// noticeWithFailedTimeout drives the rescue to a sent notice whose timeout
// write failed, leaving the tasks dir read-only; it skips where that cannot
// fail (root).
func noticeWithFailedTimeout(t *testing.T, d *Daemon, session string, req bus.Message, now int64) string {
	t.Helper()
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)
	dir := bus.TaskDir(session)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	tick(d, now+2*idleTaskGracePeriod)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Skipf("precondition: a read-only tasks dir must refuse the write (running as root?), got %q", task.Status)
	}
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Fatalf("want the notice sent once, got %d", n)
	}
	return dir
}

// assertTimedOutOnce checks the rescue ended in one retry, one notice and the
// timeout, with its notice record cleared.
func assertTimedOutOnce(t *testing.T, session string, req bus.Message) {
	t.Helper()
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Fatalf("the owed timeout must be written on the first check, got %q", task.Status)
	}
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Errorf("want still one notice, got %d", n)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Errorf("the request must not be re-queued again, got %d retry rows", n)
	}
	assertNoticeRecordCleared(t, session, req)
}

func assertNoticeRecordCleared(t *testing.T, session string, req bus.Message) {
	t.Helper()
	if pending, err := pendingNoticeIDs(session); err != nil || pending[req.ID] {
		t.Errorf("the notice record must be cleared once the timeout is written (%v)", err)
	}
}

// A daemon that died after recording the notice and before sending it finds
// the record on restart with no matching event: it sends the recorded notice,
// under the recorded ID, before writing the timeout. A bare marker read as
// "notice sent" timed the request out with no notice at all.
func TestIdleRescueRestartSendsARecordedNotice(t *testing.T) {
	_, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	notice := bus.NewMessage("daemon", "edit", "event", "no-answer", "recorded before the crash", "")
	if err := writePendingNotice(session, req.ID, pendingNotice{IdleSecs: 90, Pane: "❯ ", Notice: notice}); err != nil {
		t.Fatal(err)
	}

	tick(New(session, 5, 8), time.Now().Unix()+120)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Fatalf("want timed-out, got %q", task.Status)
	}
	msgs, _ := bus.Peek(session, "edit")
	if len(msgs) != 1 || msgs[0].ID != notice.ID || msgs[0].Action != "no-answer" {
		t.Fatalf("want the recorded notice sent once under its ID, edit holds %+v", msgs)
	}
	assertNoticeRecordCleared(t, session, req)
}

// A notice whose send fails keeps its task in flight and its record, across a
// restart; once the send works the notice goes out once and the timeout follows.
func TestIdleRescueFailedNoticeSendIsRetriedFromItsRecord(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)

	editInbox := bus.InboxPath(session, "edit")
	_ = os.Remove(editInbox)
	if err := os.Mkdir(editInbox, 0o755); err != nil {
		t.Fatal(err)
	}
	tick(d, now+2*idleTaskGracePeriod)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Fatalf("a notice that was never sent may not time the task out, got %q", task.Status)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 0 {
		t.Fatalf("an unsent notice wrote %d rescue rows", n)
	}

	if err := os.Remove(editInbox); err != nil {
		t.Fatal(err)
	}
	tick(New(session, 5, 8), now+3*idleTaskGracePeriod)
	assertTimedOutOnce(t, session, req)
}

// A daemon restarted between the notice and its timeout write reads the
// durable notice record and writes the timeout first, ahead of the idle and
// retry gates. Held in memory alone, the record died with the daemon, which
// re-queued the request and sent a second notice.
func TestIdleRescueNoticeSurvivesARestart(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	dir := noticeWithFailedTimeout(t, d, session, req, now)

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tick(New(session, 5, 8), now+3*idleTaskGracePeriod)
	assertTimedOutOnce(t, session, req)
}

// A task scan that fails proves no task left flight, so the pending timeout
// survives it. The failed scan used to prune every task's bookkeeping.
func TestIdleRescueNoticeSurvivesAFailedTaskScan(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	dir := noticeWithFailedTimeout(t, d, session, req, now)

	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.ListTasks(session, bus.TaskInFlight); err == nil {
		t.Skip("precondition: an unreadable tasks dir must fail the scan")
	}
	tick(d, now+3*idleTaskGracePeriod)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tick(d, now+4*idleTaskGracePeriod)
	assertTimedOutOnce(t, session, req)
}

// The no-answer notice carries a scrubbed capture: the pane is raw terminal
// text and the notice lands in the bus log.
func TestIdleRescueScrubsThePane(t *testing.T) {
	const key = "AKIAIOSFODNN7EXAMPLE"
	d, session, _ := rescueFixture(t, "commit", "export AWS_ACCESS_KEY_ID="+key+"\n❯ ")
	none, noErr := "", error(nil)
	stubLiveWork(t, &none, &noErr)
	now := time.Now().Unix() + 120
	for i := int64(0); i < 3; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	msgs, _ := bus.Peek(session, "edit")
	var notice string
	for _, m := range msgs {
		if m.Action == "no-answer" {
			notice = m.Payload
		}
	}
	if notice == "" {
		t.Fatalf("want a no-answer notice, edit holds %+v", msgs)
	}
	if strings.Contains(notice, key) || !strings.Contains(notice, "[AWS_KEY_REDACTED]") {
		t.Errorf("the notice must carry the capture scrubbed, got %q", notice)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue"); n != 1 {
		t.Errorf("want one rescue row once the notice is sent, got %d", n)
	}
}

// Where the tree cannot be read the rescue behaves as before and says so once
// per task, however many checks pass.
func TestIdleRescueUnreadableShellsSaysSoOnce(t *testing.T) {
	d, session, req := rescueFixture(t, "commit", "❯ ")
	none, unreadable := "", errors.New("process table: ps failed")
	stubLiveWork(t, &none, &unreadable)
	now := time.Now().Unix() + 120
	for i := int64(0); i < 3; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Errorf("an unreadable tree must rescue as before: want one re-queue, got %d", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Errorf("want timed-out, got %q", task.Status)
	}
	rows := lifecycleDetails(t, session, "idle-task-rescue-live-work-unknown")
	if len(rows) != 1 || !strings.Contains(rows[0], "ps failed") {
		t.Errorf("want exactly one live-work-unknown row naming why, got %q", rows)
	}
}

// An agent that never answers is still ended by its task's own expiry, and the
// timeout row names the shell it was waiting on; with no shell it does not.
func TestTaskExpiryNamesTheShell(t *testing.T) {
	for _, c := range []struct {
		name, work string
	}{{"with a shell", workShell}, {"without", ""}} {
		session := testSession(t)
		d := New(session, 5, 8)
		work, noErr := c.work, error(nil)
		stubLiveWork(t, &work, &noErr)
		req := bus.NewMessage("edit", "commit", "request", "commit", "ship it", "")
		if err := bus.Send(session, req); err != nil {
			t.Fatal(err)
		}
		if err := bus.CreateTask(session, req, 1); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		d.lastTrackedTaskCheck = 0
		d.checkTrackedTasks()
		if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
			t.Fatalf("%s: want timed-out, got %q", c.name, task.Status)
		}
		rows := lifecycleDetails(t, session, "task-timeout")
		named := len(rows) == 1 && strings.Contains(rows[0], "shell pid 500")
		if len(rows) != 1 || named != (c.work != "") {
			t.Errorf("%s: task-timeout rows %q", c.name, rows)
		}
	}
}
