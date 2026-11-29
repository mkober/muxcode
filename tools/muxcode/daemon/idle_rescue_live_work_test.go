package daemon

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

func countLifecycleEvent(t *testing.T, session, event string) int {
	t.Helper()
	entries, err := bus.ReadLifecycleLog(session)
	if err != nil {
		t.Fatalf("ReadLifecycleLog: %v", err)
	}
	n := 0
	for _, e := range entries {
		if e.Event == event {
			n++
		}
	}
	return n
}

func countNoAnswer(session, role string) int {
	msgs, _ := bus.Peek(session, role)
	n := 0
	for _, m := range msgs {
		if m.Action == "no-answer" {
			n++
		}
	}
	return n
}

// rescueFixture is an idle Claude-road role holding one in-flight task from
// edit, its pane captured as pane (a plain prompt unless a test says
// otherwise). It returns the daemon and the task.
func rescueFixture(t *testing.T, role, pane string) (*Daemon, string, bus.Message) {
	t.Helper()
	session := testSession(t)
	t.Setenv(bus.RoleCLIEnvVar(role), "claude")
	d := New(session, 5, 8)
	origIdle, origCapture := agentIdleFn, rescuePaneCaptureFn
	agentIdleFn = func(string, string) bool { return true }
	rescuePaneCaptureFn = func(string, int) (string, error) { return pane, nil }
	t.Cleanup(func() { agentIdleFn, rescuePaneCaptureFn = origIdle, origCapture })
	req := bus.NewMessage("edit", role, "request", role, role+" it", "")
	if err := bus.Send(session, req); err != nil {
		t.Fatal(err)
	}
	if err := bus.CreateTask(session, req, 600); err != nil {
		t.Fatal(err)
	}
	return d, session, req
}

// tick runs one rescue check at at, past the 10 s throttle.
func tick(d *Daemon, at int64) {
	d.lastIdleTaskCheck = 0
	d.checkIdleTaskCompletionAt(at)
}

func writeLiveProc(t *testing.T, session, owner string) bus.ProcEntry {
	t.Helper()
	p := bus.ProcEntry{ID: "proc-live", PID: os.Getpid(), Command: "sleep 600", Owner: owner,
		Status: "running", ExitCode: -1, StartedAt: time.Now().Unix()}
	if err := bus.WriteProcEntries(session, []bus.ProcEntry{p}); err != nil {
		t.Fatal(err)
	}
	if !bus.CheckProcAlive(p.PID) {
		t.Fatal("precondition: the proc entry's pid must read as alive")
	}
	return p
}

// TestIdleRescueDeclinesRoleWithLiveProc (MUX-240): an idle role holding an
// in-flight task while its own proc runs is neither re-queued nor noticed nor
// timed out, however many grace periods pass, and writes exactly one
// idle-task-rescue-declined row naming the task and the proc — once per
// episode, not once per 10 s check.
func TestIdleRescueDeclinesRoleWithLiveProc(t *testing.T) {
	d, session, req := rescueFixture(t, "build", "❯ ")
	writeLiveProc(t, session, "build")

	now := time.Now().Unix() + 120
	for i := int64(0); i < 6; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Errorf("a role owning a live proc was re-queued (%d idle-task-retry rows)", n)
	}
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Errorf("the requester was told a role with a live proc never answered (%d notices)", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Errorf("a declined task must stay in flight, its own timeout bounding it; got %q", task.Status)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue-declined"); n != 1 {
		t.Errorf("want exactly one idle-task-rescue-declined row over six checks, got %d", n)
	}
}

// TestDeclinedTaskStillBoundedByItsTimeout: declining the rescue never holds a
// task past its own timeout — the tracked-task expiry times out a task the
// rescue left alone while the role's proc runs, with no no-answer notice from
// the rescue road.
func TestDeclinedTaskStillBoundedByItsTimeout(t *testing.T) {
	session := testSession(t)
	t.Setenv(bus.RoleCLIEnvVar("build"), "claude")
	d := New(session, 5, 8)
	origIdle, origCapture := agentIdleFn, rescuePaneCaptureFn
	agentIdleFn = func(string, string) bool { return true }
	rescuePaneCaptureFn = func(string, int) (string, error) { return "❯ ", nil }
	t.Cleanup(func() { agentIdleFn, rescuePaneCaptureFn = origIdle, origCapture })
	writeLiveProc(t, session, "build")
	req := bus.NewMessage("edit", "build", "request", "build", "build it", "")
	if err := bus.Send(session, req); err != nil {
		t.Fatal(err)
	}
	if err := bus.CreateTask(session, req, 1); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-rescue-declined"); n != 1 {
		t.Fatalf("precondition: the rescue declines the task, got %d declined rows", n)
	}
	time.Sleep(2 * time.Second)
	d.lastTrackedTaskCheck = 0
	d.checkTrackedTasks()
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Errorf("a declined task past its own timeout must time out, got %q", task.Status)
	}
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Errorf("the timeout is the task's own, not the rescue's: want no no-answer notice, got %d", n)
	}
}

// TestIdleRescueResumesWhenWorkEnds: once the proc exits and the role is still
// idle and unanswered, the rescue proceeds as before — from a fresh grace
// period, not from the first idle sighting — re-queuing once, then noticing and
// timing out.
func TestIdleRescueResumesWhenWorkEnds(t *testing.T) {
	d, session, req := rescueFixture(t, "build", "❯ ")
	p := writeLiveProc(t, session, "build")

	now := time.Now().Unix() + 120
	tick(d, now)
	tick(d, now+idleTaskGracePeriod)
	p.Status = "exited"
	if err := bus.WriteProcEntries(session, []bus.ProcEntry{p}); err != nil {
		t.Fatal(err)
	}
	ended := now + 2*idleTaskGracePeriod
	tick(d, ended)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Fatalf("the first check after the work ends starts a fresh grace period, re-queued %d times", n)
	}
	tick(d, ended+idleTaskGracePeriod)
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 1 {
		t.Errorf("one grace period after the work ends the request is re-queued once, got %d", n)
	}
	tick(d, ended+2*idleTaskGracePeriod)
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskTimedOut {
		t.Errorf("unanswered after the retry, the task times out; got %q", task.Status)
	}
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Errorf("want one no-answer notice, got %d", n)
	}
}

// TestIdleRescueStillRescuesRoleWithNoWork is the negative control: with no
// proc or spawn the rescue re-queues once and then notices and times out, as
// before MUX-240 — so a gate that declined everything cannot pass the tests
// above.
func TestIdleRescueStillRescuesRoleWithNoWork(t *testing.T) {
	d, session, req := rescueFixture(t, "build", "❯ ")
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
	if n := countNoAnswer(session, "edit"); n != 1 {
		t.Errorf("want one no-answer notice, got %d", n)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue-declined"); n != 0 {
		t.Errorf("nothing to decline for, got %d declined rows", n)
	}
}

// TestIdleRescueDeclinesNoticeOnDeadPane: a pane showing an agent exit banner
// gets no no-answer notice from the idle rescue — the agent-health road
// reports a dead agent — and the task is left to its own timeout; a failed
// capture still notices, as before.
func TestIdleRescueDeclinesNoticeOnDeadPane(t *testing.T) {
	dead := "❯ \n\nResume this session with:\nclaude --resume 8a744341-11bf-440f-b5d2-49248447a9c0\n$ "
	d, session, req := rescueFixture(t, "build", dead)
	now := time.Now().Unix() + 120
	for i := int64(0); i < 4; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countNoAnswer(session, "edit"); n != 0 {
		t.Errorf("a dead pane produced %d no-answer notices", n)
	}
	if task, _ := bus.ReadTask(session, req.ID); task.Status != bus.TaskInFlight {
		t.Errorf("a dead pane's task is left to its own timeout, got %q", task.Status)
	}
	if n := countLifecycleEvent(t, session, "idle-task-rescue-declined"); n != 1 {
		t.Errorf("want one declined row for the dead pane, got %d", n)
	}

	d2, session2, _ := rescueFixture(t, "build", "")
	rescuePaneCaptureFn = func(string, int) (string, error) { return "", errors.New("no pane") }
	for i := int64(0); i < 3; i++ {
		tick(d2, now+i*idleTaskGracePeriod)
	}
	if n := countNoAnswer(session2, "edit"); n != 1 {
		t.Errorf("control: a failed capture is not a dead pane and still notices, got %d", n)
	}
}

// TestIdleRescueRunExclusionUnchanged: run is excluded by default and
// MUXCODE_IDLE_RESCUE_EXCLUDE still overrides the list.
func TestIdleRescueRunExclusionUnchanged(t *testing.T) {
	d, session, _ := rescueFixture(t, "run", "❯ ")
	now := time.Now().Unix() + 120
	for i := int64(0); i < 3; i++ {
		tick(d, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session, "idle-task-retry"); n != 0 {
		t.Errorf("run is excluded by default, yet it was re-queued %d times", n)
	}

	t.Setenv("MUXCODE_IDLE_RESCUE_EXCLUDE", "")
	d2, session2, _ := rescueFixture(t, "run", "❯ ")
	for i := int64(0); i < 2; i++ {
		tick(d2, now+i*idleTaskGracePeriod)
	}
	if n := countLifecycleEvent(t, session2, "idle-task-retry"); n != 1 {
		t.Errorf("with the exclusion list emptied, run is rescued: want one re-queue, got %d", n)
	}
}
