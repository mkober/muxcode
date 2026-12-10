package bus

import (
	"strings"
	"testing"
)

// diagnoseRescued runs checkRescuedUnanswered over commit's collected evidence.
func diagnoseRescued(t *testing.T, session string) *DiagnosticFinding {
	t.Helper()
	inbox, _ := Peek(session, "commit")
	report := DiagnosticReport{
		Role: "commit", Session: session,
		InboxState:    InboxStateEvidence{MessageCount: len(inbox)},
		InFlightTasks: CollectInFlightTasks(session, "commit"),
		RescuedTasks:  CollectRescuedTasks(session, "commit"),
	}
	return checkRescuedUnanswered(&report)
}

// logRescue writes the daemon's own rows for task id: the retry, then, when
// exhausted, the rescue — which times the task out, as the daemon does.
func logRescue(t *testing.T, session, id string, exhausted bool) {
	t.Helper()
	task, err := ReadTask(session, id)
	if err != nil {
		t.Fatal(err)
	}
	LogLifecycle(session, "info", "daemon", "idle-task-retry", IdleRescueRowDetail(task, 33, false))
	if exhausted {
		LogLifecycle(session, "warn", "daemon", "idle-task-rescue", IdleRescueRowDetail(task, 66, true))
		TimeoutTask(session, id)
	}
}

// MUX-255 Phase 3, the 2026-12-08 shape: commit's listener consumed a request
// (a receipt), commit never answered it, the idle rescue retried and gave up —
// timing the task out of the in-flight list — and the inbox reads 0. Diagnose
// read commit healthy; now it names the lost request as critical.
func TestCheckRescuedUnanswered_ReportsTheLostRequest(t *testing.T) {
	useTempBusDir(t)
	isolateLifecycle(t)
	session := testSession(t)
	id := consumedTask(t, session, 90, true)
	logRescue(t, session, id, true)

	f := diagnoseRescued(t, session)
	if f == nil {
		t.Fatal("a rescued, unanswered request on an empty inbox raised no finding — the 2026-12-08 'healthy'")
	}
	if f.FailureMode != "rescued-unanswered" || f.Severity != "critical" {
		t.Errorf("finding %s/%s, want rescued-unanswered/critical once the rescue gave up", f.FailureMode, f.Severity)
	}
	if !strings.Contains(f.Summary, id) {
		t.Errorf("summary must name the lost request %s: %q", id, f.Summary)
	}
	if !strings.Contains(strings.Join(f.Remediation, "\n"), "Re-send") {
		t.Errorf("remediation must say to re-send it: %v", f.Remediation)
	}
	ev := CollectRescuedTasks(session, "commit")
	if len(ev) != 1 || ev[0].ID != id || !ev[0].Rescued || !ev[0].Received || ev[0].Status != TaskTimedOut {
		t.Errorf("rescued_tasks evidence %+v, want %s rescued, received, timed-out", ev, id)
	}
}

// A retry alone — the task still in flight, below the stall threshold that
// checkConsumedUnanswered waits for (45 s for a graph dispatch) — is a
// warning: the rescue may still see it answered.
func TestCheckRescuedUnanswered_RetryOnlyWarns(t *testing.T) {
	useTempBusDir(t)
	isolateLifecycle(t)
	session := testSession(t)
	id := consumedTask(t, session, 20, true)
	logRescue(t, session, id, false)
	if f := diagnoseRescued(t, session); f == nil || f.Severity != "warning" || !strings.Contains(f.Summary, id) {
		t.Errorf("want a warning naming %s, got %+v", id, f)
	}
}

// Negative controls: no pending work, an answered request, a re-queued message
// still waiting in the inbox, a rescue of another role, a row that names no
// task, and a task checkConsumedUnanswered already reports raise nothing here.
func TestCheckRescuedUnanswered_NegativeControls(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, session string)
	}{
		{"no pending work", func(t *testing.T, session string) {}},
		{"answered", func(t *testing.T, session string) {
			id := consumedTask(t, session, 90, true)
			logRescue(t, session, id, false)
			MarkResponded(session, id, "1796755999-commit-0000aaaa")
		}},
		{"re-queued message still in the inbox", func(t *testing.T, session string) {
			id := consumedTask(t, session, 90, true)
			logRescue(t, session, id, false)
			if err := Send(session, NewMessage("edit", "commit", "request", "commit", "retry", "")); err != nil {
				t.Fatal(err)
			}
		}},
		{"another role's rescue", func(t *testing.T, session string) {
			m := NewMessage("edit", "build", "request", "build", "run the build", "")
			if err := CreateTask(session, m, 600); err != nil {
				t.Fatal(err)
			}
			logRescue(t, session, m.ID, true)
		}},
		{"a row naming no task", func(t *testing.T, session string) {
			consumedTask(t, session, 90, true)
			LogLifecycle(session, "warn", "daemon", "idle-task-rescue",
				"commit idle with unresponded task pr-read from daemon (idle 66s, retry exhausted)")
		}},
		{"reported as consumed-unanswered", func(t *testing.T, session string) {
			id := consumedTask(t, session, 400, true)
			logRescue(t, session, id, false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useTempBusDir(t)
			isolateLifecycle(t)
			t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
			session := testSession(t)
			tc.setup(t, session)
			if f := diagnoseRescued(t, session); f != nil {
				t.Errorf("raised %s: %s", f.FailureMode, f.Summary)
			}
		})
	}
}

// The row format and its parser are one contract: every id the daemon writes
// reads back, and a pre-MUX-255 row reads as none.
func TestIdleRescueRowDetailRoundTrips(t *testing.T) {
	task := Task{ID: "1796755121-edit-dfeada3a", From: "edit", To: "commit", Action: "commit"}
	for _, exhausted := range []bool{false, true} {
		if got := rescueRowTaskID(IdleRescueRowDetail(task, 33, exhausted)); got != task.ID {
			t.Errorf("exhausted=%v: read back %q, want %q", exhausted, got, task.ID)
		}
	}
	if got := rescueRowTaskID("commit idle with unresponded task commit from edit — re-queuing (idle 33s)"); got != "" {
		t.Errorf("a row naming no task read as %q", got)
	}
}
