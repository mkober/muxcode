package daemon

import (
	"errors"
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
