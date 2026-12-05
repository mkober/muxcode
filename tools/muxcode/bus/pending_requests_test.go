package bus

import (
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

	gotUnread, gotUnanswered := PendingRequests(session, "build")
	if !slices.Equal(gotUnread, []string{unread.ID}) {
		t.Errorf("unread = %v, want [%s]", gotUnread, unread.ID)
	}
	if !slices.Equal(gotUnanswered, []string{consumed.ID}) {
		t.Errorf("unanswered = %v, want [%s]", gotUnanswered, consumed.ID)
	}
	if u, a := PendingRequests(session, "review"); len(u)+len(a) != 0 {
		t.Errorf("review owes nothing, got unread %v unanswered %v", u, a)
	}

	snap := NewPendingWork(session)
	if _, a := snap.For("build"); !slices.Equal(a, []string{consumed.ID}) {
		t.Errorf("snapshot unanswered = %v, want [%s]", a, consumed.ID)
	}
	late := task("build", "after the snapshot")
	WriteReceipt(session, late.ID, "build", ReceiptKindAck)
	if _, a := snap.For("build"); !slices.Equal(a, []string{consumed.ID}) {
		t.Errorf("one snapshot answers once: unanswered = %v, want [%s]", a, consumed.ID)
	}
	if _, a := NewPendingWork(session).For("build"); len(a) != 2 {
		t.Errorf("a fresh snapshot sees the new task: unanswered = %v", a)
	}
}
