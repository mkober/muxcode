package bus

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// MUX-241: the frozen-agent signal's "unread or unanswered" half. An unread
// request is in the inbox; an unanswered one was consumed (a receipt) and
// never answered, so no inbox read shows it. A task answered, one never
// received, and another role's are not owed.
func TestPendingRequests_UnreadAndConsumedUnanswered(t *testing.T) {
	session := "pending-requests"
	injectionTestSession(t, session)

	unread := NewMessage("edit", "build", "request", "build", "queued", "")
	if err := Send(session, unread); err != nil {
		t.Fatal(err)
	}
	task := func(to, payload string) Message {
		m := NewMessage("edit", to, "request", to, payload, "")
		if err := CreateTask(session, m, 600); err != nil {
			t.Fatal(err)
		}
		if err := CreateDeliveryStatus(session, m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	consumed := task("build", "read, never answered")
	WriteReceipt(session, consumed.ID, "build", ReceiptKindAck)
	answered := task("build", "read and answered")
	WriteReceipt(session, answered.ID, "build", ReceiptKindAck)
	MarkResponded(session, answered.ID, "reply-1")
	task("build", "never received")
	other := task("test", "another role's")
	WriteReceipt(session, other.ID, "test", ReceiptKindAck)

	gotUnread, gotUnanswered, err := PendingRequests(session, "build")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gotUnread, []string{unread.ID}) {
		t.Errorf("unread = %v, want [%s]", gotUnread, unread.ID)
	}
	if !slices.Equal(gotUnanswered, []string{consumed.ID}) {
		t.Errorf("unanswered = %v, want [%s]", gotUnanswered, consumed.ID)
	}
	if u, a, _ := PendingRequests(session, "review"); len(u)+len(a) != 0 {
		t.Errorf("review owes nothing, got unread %v unanswered %v", u, a)
	}

	snap := NewPendingWork(session)
	if _, a, _ := snap.For("build"); !slices.Equal(a, []string{consumed.ID}) {
		t.Errorf("snapshot unanswered = %v, want [%s]", a, consumed.ID)
	}
	late := task("build", "after the snapshot")
	WriteReceipt(session, late.ID, "build", ReceiptKindAck)
	if _, a, _ := snap.For("build"); !slices.Equal(a, []string{consumed.ID}) {
		t.Errorf("one snapshot answers once: unanswered = %v, want [%s]", a, consumed.ID)
	}
	if _, a, _ := NewPendingWork(session).For("build"); len(a) != 2 {
		t.Errorf("a fresh snapshot sees the new task: unanswered = %v", a)
	}
}

// A consumed request whose task timed out on its own clock is still owed —
// checkTrackedTasks times out at 600 s while the agent may be frozen on it.
// Controls: one a relaunch cleared, one a graph cancel withdrew, and one that
// timed out over an hour ago are not owed.
func TestPendingRequests_OrdinaryTimeoutStillOwed(t *testing.T) {
	session := "pending-timed-out"
	injectionTestSession(t, session)
	consumedTask := func(payload string, sentAgo int64) Message {
		m := NewMessage("edit", "build", "request", "build", payload, "")
		if err := CreateTask(session, m, 600); err != nil {
			t.Fatal(err)
		}
		if sentAgo > 0 {
			tk, err := ReadTask(session, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			tk.SentAt -= sentAgo
			if err := writeTask(session, tk); err != nil {
				t.Fatal(err)
			}
		}
		WriteReceipt(session, m.ID, "build", ReceiptKindAck)
		return m
	}
	timedOut := consumedTask("timed out on its clock", 700)
	TimeoutTask(session, timedOut.ID)
	cleared := consumedTask("cleared by a relaunch", 0)
	_ = expireTaskBecause(session, cleared.ID, "relaunch")
	cancelled := consumedTask("withdrawn by a cancel", 0)
	_ = cancelTask(session, cancelled.ID)
	stale := consumedTask("timed out long ago", 2*owedAfterTimeoutSecs)
	TimeoutTask(session, stale.ID)
	timedOutThenCancelled := consumedTask("timed out, then its graph cancelled", 700)
	TimeoutTask(session, timedOutThenCancelled.ID)
	if err := cancelTask(session, timedOutThenCancelled.ID); err != nil {
		t.Fatal(err)
	}
	completed := consumedTask("answered", 0)
	CompleteTask(session, completed.ID, "reply-1")
	if err := cancelTask(session, completed.ID); err != nil {
		t.Fatal(err)
	}

	_, unanswered, err := PendingRequests(session, "build")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(unanswered, []string{timedOut.ID}) {
		t.Errorf("unanswered = %v, want only the ordinary timeout %s", unanswered, timedOut.ID)
	}
	if tk, _ := ReadTask(session, completed.ID); tk.Status != TaskCompleted || tk.Withdrawn != "" {
		t.Errorf("control: a cancel must leave a completed task as it is, got %+v", tk)
	}

	ClearInFlightTasksForRole(session, "build", "build relaunched (reason=restart)")
	if _, unanswered, _ := PendingRequests(session, "build"); len(unanswered) != 0 {
		t.Errorf("after a relaunch: unanswered = %v — a timed-out task the previous instance consumed is not owed", unanswered)
	}
	tk, err := ReadTask(session, timedOut.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tk.Status != TaskTimedOut || tk.ClearedBy != "" || tk.Withdrawn == "" {
		t.Errorf("the relaunch must withdraw it without touching what the graph re-drive reads: %+v", tk)
	}
}

// An inbox that cannot be read is an error, never "nothing owed".
// Control: a missing inbox owes nothing and is no error.
func TestPendingRequests_UnreadableInboxIsAnError(t *testing.T) {
	session := "pending-unreadable"
	injectionTestSession(t, session)
	if _, _, err := PendingRequests(session, "build"); err != nil {
		t.Fatalf("control: a missing inbox: %v", err)
	}
	inbox := InboxPath(session, "build")
	if err := os.RemoveAll(inbox); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(inbox, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PendingRequests(session, "build"); err == nil {
		t.Error("an unreadable inbox must be an error")
	}
}
