package bus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// haltSeams replaces the pane reads; interrupted records each role whose turn
// was interrupted.
func haltSeams(t *testing.T) *[]string {
	t.Helper()
	interrupted := &[]string{}
	origInt, origIdle, origWait, origEvidence := haltInterrupt, haltIsIdle, haltIdleWait, haltIdleEvidence
	t.Cleanup(func() {
		haltInterrupt, haltIsIdle, haltIdleWait, haltIdleEvidence = origInt, origIdle, origWait, origEvidence
	})
	haltIdleWait = 50 * time.Millisecond
	haltIdleEvidence = func(string) bool { return true }
	haltInterrupt = func(_, role string) error { *interrupted = append(*interrupted, role); return nil }
	haltIsIdle = func(string, string) bool { return true }
	return interrupted
}

// haltFixture queues an unread request for build and gives it one it read and
// never answered; test is owed one too, which no halt of build may touch.
func haltFixture(t *testing.T, session string) (unread, consumed, other Message) {
	t.Helper()
	injectionTestSession(t, session)
	task := func(to, payload string) Message {
		m := NewMessage("edit", to, "request", to, payload, "")
		if err := CreateTask(session, m, 600); err != nil {
			t.Fatal(err)
		}
		return m
	}
	unread = NewMessage("edit", "build", "request", "build", "queued", "")
	if err := Send(session, unread); err != nil {
		t.Fatal(err)
	}
	if err := CreateTask(session, unread, 600); err != nil {
		t.Fatal(err)
	}
	consumed = task("build", "read, never answered")
	WriteReceipt(session, consumed.ID, "build", ReceiptKindAck)
	other = task("test", "another role's")
	WriteReceipt(session, other.ID, "test", ReceiptKindAck)
	return unread, consumed, other
}

// A halt stops all three things — the tasks the role owes, its inbox and its
// running turn — leaves the agent idle, marks the role halted and writes one
// row naming the actor and what it stopped. Another role's work is untouched.
func TestHaltAgent_StopsTasksInboxAndTurn(t *testing.T) {
	session := "halt-stops"
	interrupted := haltSeams(t)
	unread, consumed, other := haltFixture(t, session)

	res, err := HaltAgent(session, "build", "edit")
	if err != nil {
		t.Fatalf("HaltAgent: %v", err)
	}
	slices.Sort(res.Tasks)
	want := []string{unread.ID, consumed.ID}
	slices.Sort(want)
	if !slices.Equal(res.Tasks, want) || !slices.Equal(res.Inbox, []string{unread.ID}) {
		t.Errorf("stopped tasks %v inbox %v, want tasks %v inbox [%s]", res.Tasks, res.Inbox, want, unread.ID)
	}
	for _, id := range want {
		if tk, _ := ReadTask(session, id); tk.Status != TaskTimedOut || tk.Withdrawn != haltWithdrawnPrefix+"edit" {
			t.Errorf("task %s %+v, want timed out and withdrawn by the halt", id, tk)
		}
	}
	if msgs, _ := Peek(session, "build"); len(msgs) != 0 {
		t.Errorf("build's inbox still holds %d row(s)", len(msgs))
	}
	if !slices.Equal(*interrupted, []string{"build"}) || !res.Interrupted || !res.Idle {
		t.Errorf("interrupted %v, result %+v — want build's turn interrupted and idle", *interrupted, res)
	}
	if u, a, _ := PendingRequests(session, "build"); len(u)+len(a) != 0 {
		t.Errorf("build still owes unread %v unanswered %v", u, a)
	}
	if tk, _ := ReadTask(session, other.ID); tk.Status != TaskInFlight || tk.Withdrawn != "" {
		t.Errorf("another role's task was touched: %+v", tk)
	}
	if rec, ok, err := ReadHaltRecord(session, "build"); !ok || err != nil || rec.By != "edit" || !slices.Equal(rec.Inbox, res.Inbox) {
		t.Errorf("halted marker %+v %v %v, want one naming edit and what it stopped", rec, ok, err)
	}
	rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "agent-halted"})
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "by edit") || !strings.Contains(rows[0].Detail, consumed.ID) {
		t.Errorf("agent-halted rows %+v, want one naming edit and the tasks", rows)
	}
}

// Only the user and edit may halt; another agent is refused, named, and stops
// nothing. Control: the user is accepted.
func TestHaltAgent_RefusesAnyOtherAgent(t *testing.T) {
	for _, actor := range []string{"review", ActorUnknown} {
		t.Run(actor, func(t *testing.T) {
			session := "halt-refused"
			interrupted := haltSeams(t)
			unread, consumed, _ := haltFixture(t, session)
			if _, err := HaltAgent(session, "build", actor); !errors.Is(err, ErrHaltRefused) {
				t.Fatalf("err = %v, want ErrHaltRefused", err)
			}
			if msgs, _ := Peek(session, "build"); len(msgs) != 1 || len(*interrupted) != 0 || IsHalted(session, "build") {
				t.Errorf("a refused halt changed something: inbox %d, interrupted %v, halted %v", len(msgs), *interrupted, IsHalted(session, "build"))
			}
			for _, id := range []string{unread.ID, consumed.ID} {
				if tk, _ := ReadTask(session, id); tk.Status != TaskInFlight {
					t.Errorf("task %s %q after a refused halt, want in flight", id, tk.Status)
				}
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "halt-refused"})
			if len(rows) != 1 || (actor == "review" && !strings.Contains(rows[0].Detail, "review asked")) {
				t.Errorf("halt-refused rows %+v, want one naming who asked", rows)
			}
		})
	}
	session := "halt-user"
	haltSeams(t)
	haltFixture(t, session)
	if _, err := HaltAgent(session, "build", ActorUser); err != nil {
		t.Errorf("control: the user's halt: %v", err)
	}
}

// A relaunch after a halt keeps, clears and re-sends nothing: the inbox is
// empty and no halted task is in flight. Negative control: with no halt the
// relaunch keeps the unread request in the inbox, as MUX-196 left it.
func TestHaltAgent_RelaunchResurrectsNothing(t *testing.T) {
	session := "halt-relaunch"
	haltSeams(t)
	unread, _, _ := haltFixture(t, session)
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	if n := ClearInFlightTasksForRole(session, "build", "build relaunched (reason=reload)"); n != 0 {
		t.Errorf("the relaunch cleared %d task(s) — a halted task must not be in flight", n)
	}
	if msgs, _ := Peek(session, "build"); len(msgs) != 0 {
		t.Errorf("the relaunched agent would read %d row(s)", len(msgs))
	}

	control := "halt-relaunch-control"
	unread, _, _ = haltFixture(t, control)
	ClearInFlightTasksForRole(control, "build", "build relaunched (reason=reload)")
	if msgs, _ := Peek(control, "build"); len(msgs) != 1 || msgs[0].ID != unread.ID {
		t.Errorf("control: inbox %+v, want the unread request kept", msgs)
	}
	if tk, _ := ReadTask(control, unread.ID); tk.Status != TaskInFlight {
		t.Errorf("control: the unread dispatch %q, want kept in flight", tk.Status)
	}
}

// A halted role relaunches fresh; the halt ends when the role is next given
// work. Controls: a role never halted resumes, and its own startup request
// does not end a halt.
func TestHaltedResume_FreshUntilNextWork(t *testing.T) {
	session := "halt-resume"
	haltSeams(t)
	haltFixture(t, session)
	const id = "3b0c7a52-6f1e-4d8a-9c21-7e5f40a1b2c3"
	if got := HaltedResume(session, "build", id); got != id {
		t.Fatalf("control: an unhalted role resumes %q, got %q", id, got)
	}
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	if got := HaltedResume(session, "build", id); got != "" {
		t.Errorf("a halted role resumed %q, want fresh", got)
	}
	if rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "resume-halted"}); len(rows) != 1 {
		t.Errorf("resume-halted rows %+v, want one", rows)
	}

	startup := Message{ID: NewMsgID("build"), TS: time.Now().Unix(), From: "build", To: "build", Type: "request", Action: "startup", Payload: "restore"}
	_ = SendNoCC(session, startup)
	if !IsHalted(session, "build") {
		t.Fatal("control: the relaunch's own startup request ended the halt")
	}
	if err := Send(session, NewMessage("edit", "build", "request", "build", "new work", "")); err != nil {
		t.Fatal(err)
	}
	if IsHalted(session, "build") {
		t.Error("new work must end the halt")
	}
	if got := HaltedResume(session, "build", id); got != id {
		t.Errorf("after new work: resumes %q, want %q", got, id)
	}
}

// Decision 3: a halt of a role working a graph node parks the run at a gate
// naming the halt — the node neither fails nor finishes, and edit gets one
// approval request. Approving retries the node on a fresh dispatch.
func TestExecHaltedDispatchParksThenRetriesOnApproval(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	halted := sendNodeTaskID(t, run.ID, "a")
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}

	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "a")
	if st.State != GraphNodeRunning || st.TaskID != halted {
		t.Fatalf("node a %q on %s, want still running on the halted dispatch", st.State, st.TaskID)
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "a", "pending")); err != nil {
		t.Errorf("no pending gate: %v", err)
	}
	if p := gateRequestPayloads(t, run.ID); len(p) != 1 || !strings.Contains(p[0], "halted by edit") {
		t.Errorf("approval requests %q, want one naming the halt", p)
	}

	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}
	step(t, runTestSession, run.ID)
	st, _ = ReadNodeStatus(runTestSession, run.ID, "a")
	if st.State != GraphNodeRunning || st.TaskID == halted || slices.Contains(st.ClearedTasks, halted) {
		t.Fatalf("node a %q on %s cleared %v, want running on a re-sent dispatch, the halted one not adoptable", st.State, st.TaskID, st.ClearedTasks)
	}
	if msgs, _ := Peek(runTestSession, "build"); len(msgs) != 1 || msgs[0].ID != st.TaskID {
		t.Errorf("build inbox %+v, want the re-sent dispatch", msgs)
	}
	if IsHalted(runTestSession, "build") {
		t.Error("the retried dispatch is new work and must end the halt")
	}
}

// An interrupt the agent ignores, or a provider with no idle evidence, fails
// the halt as unconfirmed — the work still stopped. Control: an agent that
// reads idle confirms it (TestHaltAgent_StopsTasksInboxAndTurn).
func TestHaltAgent_TurnNotSeenToEndIsUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence bool
	}{{"still working", true}, {"no idle evidence", false}} {
		t.Run(tc.name, func(t *testing.T) {
			session := "halt-unconfirmed"
			haltSeams(t)
			haltIsIdle = func(string, string) bool { return false }
			haltIdleEvidence = func(string) bool { return tc.evidence }
			_, consumed, _ := haltFixture(t, session)
			res, err := HaltAgent(session, "build", "edit")
			if !errors.Is(err, ErrHaltTurnUnconfirmed) || res.Idle {
				t.Fatalf("err %v idle %v, want ErrHaltTurnUnconfirmed and not idle", err, res.Idle)
			}
			if !halted(t, session, consumed.ID) {
				t.Error("an unconfirmed turn must not undo the stopped work")
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "agent-halted"})
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "idle=no; incomplete") {
				t.Errorf("agent-halted rows %+v, want idle=no and incomplete", rows)
			}
		})
	}
}

func halted(t *testing.T, session, taskID string) bool {
	t.Helper()
	tk, err := ReadTask(session, taskID)
	return err == nil && strings.HasPrefix(tk.Withdrawn, haltWithdrawnPrefix)
}

// A marker that exists but cannot be read or parsed fails closed: the role
// counts as halted and relaunches fresh. Control: no marker resumes.
func TestHaltedResume_UnreadableMarkerFailsClosed(t *testing.T) {
	const id = "3b0c7a52-6f1e-4d8a-9c21-7e5f40a1b2c3"
	for _, tc := range []struct {
		name  string
		plant func(path string) error
	}{
		{"directory", func(p string) error { return os.MkdirAll(p, 0o755) }},
		{"malformed", func(p string) error {
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			return os.WriteFile(p, []byte("{not json"), 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "halt-marker-" + tc.name
			injectionTestSession(t, session)
			if got := HaltedResume(session, "build", id); got != id {
				t.Fatalf("control: no marker resumes %q, got %q", id, got)
			}
			if err := tc.plant(haltRecordPath(session, "build")); err != nil {
				t.Fatal(err)
			}
			if got := HaltedResume(session, "build", id); got != "" || !IsHalted(session, "build") {
				t.Errorf("unreadable marker: resumes %q, halted %v — want fresh and halted", got, IsHalted(session, "build"))
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "resume-halted"})
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "halted marker") {
				t.Errorf("resume-halted rows %+v, want one naming the unreadable marker", rows)
			}
			if err := Send(session, NewMessage("edit", "build", "request", "build", "new work", "")); err != nil {
				t.Fatal(err)
			}
			if IsHalted(session, "build") {
				t.Error("new work must clear even an unreadable marker")
			}
		})
	}
}

// Work sent while the halt waits for idle lands after the cutoff: it stays in
// the inbox, its task is not withdrawn, it ends the halt, and the halt's late
// marker rewrite does not re-mark the role. A send racing the halt waits out
// the cutoff, interrupt key included, so no new turn is interrupted. A
// request removed by the halt whose task its sender creates only later — in
// the wait or after the halt returns — gets that task born withdrawn.
func TestHaltAgent_WorkDuringTheWaitSurvives(t *testing.T) {
	session := "halt-interleave"
	haltSeams(t)
	injectionTestSession(t, session)
	early := NewMessage("edit", "build", "request", "build", "sent, task not yet created", "")
	earlier := NewMessage("edit", "build", "request", "build", "sent, task created after the halt", "")
	for _, m := range []Message{early, earlier} {
		if err := Send(session, m); err != nil {
			t.Fatal(err)
		}
	}
	racing := NewMessage("edit", "build", "request", "build", "sent while the halt holds its lock", "")
	raced := make(chan error, 1)
	landedBeforeInterrupt := false
	haltInterrupt = func(string, string) error {
		go func() { raced <- Send(session, racing) }()
		time.Sleep(100 * time.Millisecond)
		msgs, _ := Peek(session, "build")
		landedBeforeInterrupt = slices.ContainsFunc(msgs, func(m Message) bool { return m.ID == racing.ID })
		return nil
	}
	late := NewMessage("edit", "build", "request", "build", "sent during the wait", "")
	haltIsIdle = func(string, string) bool {
		if _, err := ReadTask(session, late.ID); err == nil {
			return true
		}
		if err := CreateTask(session, early, 600); err != nil {
			t.Fatal(err)
		}
		if err := Send(session, late); err != nil {
			t.Fatal(err)
		}
		if err := CreateTask(session, late, 600); err != nil {
			t.Fatal(err)
		}
		return true
	}
	res, err := HaltAgent(session, "build", "edit")
	if err != nil {
		t.Fatalf("HaltAgent: %v", err)
	}
	if err := <-raced; err != nil {
		t.Fatal(err)
	}
	if err := CreateTask(session, earlier, 600); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Inbox, []string{early.ID, earlier.ID}) || !halted(t, session, early.ID) || !halted(t, session, earlier.ID) {
		t.Errorf("result %+v — want both early requests removed and their late tasks born withdrawn", res)
	}
	if landedBeforeInterrupt {
		t.Error("a send landed inside the halt's cutoff, before its interrupt key")
	}
	var ids []string
	msgs, _ := Peek(session, "build")
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	want := []string{racing.ID, late.ID}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Errorf("inbox %v, want only the work sent after the cutoff: %s, %s", ids, racing.ID, late.ID)
	}
	if tk, _ := ReadTask(session, late.ID); tk.Status != TaskInFlight || tk.Withdrawn != "" {
		t.Errorf("the late work's task %+v, want untouched", tk)
	}
	if IsHalted(session, "build") {
		t.Error("work sent during the wait ended the halt; the halt must not re-mark the role")
	}
}

// CreateTask overlapping a halt waits for the halt's lock: it cannot read "no
// mark" before the cutoff and publish after it.
func TestCreateTask_SerializedWithTheHalt(t *testing.T) {
	session := "halt-create-overlap"
	injectionTestSession(t, session)
	m := NewMessage("edit", "build", "request", "build", "created across the cutoff", "")
	unlock, err := haltLock(session, "build")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- CreateTask(session, m, 600) }()
	time.Sleep(100 * time.Millisecond)
	if _, err := ReadTask(session, m.ID); err == nil {
		unlock()
		t.Fatal("CreateTask published while a halt held the lock")
	}
	if err := markHaltWithdrawn(session, m.ID, "halt by edit"); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !halted(t, session, m.ID) {
		t.Error("the task created across the cutoff was published live")
	}
}

// A request build consumed before the halt, whose task its sender creates
// only afterwards, is in neither the task scan nor the inbox — its task is
// still born withdrawn, whatever the best-effort delivery status says at the
// halt: a minimal receipt (consumed before the sender wrote "sent"), a "sent"
// status that overwrote the receipt, none, or a corrupt one. Control: another
// role's consumed request is not withdrawn.
func TestHaltAgent_ConsumedBeforeItsTaskIsWithdrawn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status func(session string, m Message)
	}{
		{"minimal receipt", func(s string, m Message) {
			os.Remove(DeliveryPath(s, m.ID))
			WriteReceipt(s, m.ID, m.To, ReceiptKindAck)
		}},
		{"receipt overwritten by sent", func(s string, m Message) {
			WriteReceipt(s, m.ID, m.To, ReceiptKindAck)
			CreateDeliveryStatus(s, m)
		}},
		{"no status", func(s string, m Message) { os.Remove(DeliveryPath(s, m.ID)) }},
		{"corrupt status", func(s string, m Message) { os.WriteFile(DeliveryPath(s, m.ID), []byte("{"), 0o644) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "halt-consumed-" + strings.ReplaceAll(tc.name, " ", "-")
			haltSeams(t)
			injectionTestSession(t, session)
			mine := NewMessage("edit", "build", "request", "build", "consumed, task not yet created", "")
			theirs := NewMessage("edit", "test", "request", "test", "another role's", "")
			for _, m := range []Message{mine, theirs} {
				if err := Send(session, m); err != nil {
					t.Fatal(err)
				}
				if _, err := receiveMatching(session, m.To, "", func(Message) bool { return true }); err != nil {
					t.Fatal(err)
				}
				tc.status(session, m)
			}
			if _, err := HaltAgent(session, "build", "edit"); err != nil {
				t.Fatal(err)
			}
			for _, m := range []Message{mine, theirs} {
				if err := CreateTask(session, m, 600); err != nil {
					t.Fatal(err)
				}
			}
			if !halted(t, session, mine.ID) {
				t.Error("build's consumed request got a live task after the halt")
			}
			if tk, _ := ReadTask(session, theirs.ID); tk.Status != TaskInFlight || tk.Withdrawn != "" {
				t.Errorf("control: test's task %+v, want live", tk)
			}
		})
	}
}

// Work whose ledger entry cannot be written is never exposed: Send fails and
// build's inbox stays empty, so no consumed-before-task request can exist
// without evidence. A row that fails to append (full inbox) takes its ledger
// entry back. Control: a writable ledger delivers and records the id.
func TestDeliverWork_LedgerFailureRefusesDelivery(t *testing.T) {
	session := "halt-ledger-write"
	injectionTestSession(t, session)
	ok := NewMessage("edit", "build", "request", "build", "ledger writable", "")
	if err := SendForce(session, ok); err != nil {
		t.Fatalf("control: %v", err)
	}
	ledger := haltLedgerPath(session, "build")
	if data, _ := os.ReadFile(ledger); !strings.HasPrefix(string(data), ok.ID+" ") {
		t.Fatalf("control: ledger %q lacks %s", data, ok.ID)
	}
	if _, err := receiveMatching(session, "build", "", func(Message) bool { return true }); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(ledger, 0o755); err != nil {
		t.Fatal(err)
	}
	refused := NewMessage("edit", "build", "request", "build", "ledger unwritable", "")
	if err := SendForce(session, refused); err == nil {
		t.Error("Send succeeded with an unwritable delivery ledger")
	}
	if msgs, _ := receiveMatching(session, "build", "", func(Message) bool { return true }); len(msgs) != 0 {
		t.Errorf("work exposed without ledger evidence: %d rows", len(msgs))
	}
	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}

	for i := 0; ; i++ {
		m := NewMessage("edit", "build", "request", "build", fmt.Sprintf("fill %d", i), "")
		err := SendForce(session, m)
		if errors.Is(err, ErrInboxFull) {
			if data, _ := os.ReadFile(ledger); strings.Contains(string(data), m.ID) {
				t.Error("a row that failed to append kept its ledger entry")
			}
			break
		}
		if err != nil || i > 500 {
			t.Fatalf("filling the inbox: %v (after %d)", err, i)
		}
	}
}

// The first work delivery to a role failing its inbox append (an inbox full
// of non-work rows) leaves no ledger behind, and an empty ledger reads as zero
// entries: the halt succeeds, and a later send and halt succeed too.
func TestHalt_RolledBackFirstDeliveryLeavesAValidLedger(t *testing.T) {
	session := "halt-ledger-empty"
	haltSeams(t)
	injectionTestSession(t, session)
	ledger := haltLedgerPath(session, "build")
	for i := 0; ; i++ {
		err := SendForce(session, NewMessage("edit", "build", "event", "notify", fmt.Sprintf("fill %d", i), ""))
		if errors.Is(err, ErrInboxFull) {
			break
		}
		if err != nil || i > 500 {
			t.Fatalf("filling the inbox: %v (after %d)", err, i)
		}
	}
	if err := SendForce(session, NewMessage("edit", "build", "request", "build", "refused", "")); !errors.Is(err, ErrInboxFull) {
		t.Fatalf("work into a full inbox: %v, want ErrInboxFull", err)
	}
	if _, err := os.Stat(ledger); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rolled-back first delivery left a ledger: %v", err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Fatalf("halt after a rolled-back first delivery: %v", err)
	}
	if err := os.WriteFile(ledger, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SendForce(session, NewMessage("edit", "build", "request", "build", "after", "")); err != nil {
		t.Fatalf("send after the halt: %v", err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Errorf("halt over an emptied-then-appended ledger: %v", err)
	}
	if err := os.WriteFile(ledger, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Errorf("halt over an empty ledger: %v", err)
	}
}

// A delivery ledger the halt cannot parse is never read as "no consumed work":
// the halt reports itself incomplete and keeps the ledger. Control: a clean
// ledger is emptied and the halt succeeds.
func TestHaltAgent_CorruptLedgerIsIncomplete(t *testing.T) {
	session := "halt-ledger-corrupt"
	haltSeams(t)
	injectionTestSession(t, session)
	if err := Send(session, NewMessage("edit", "build", "request", "build", "clean", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Fatalf("control: clean ledger: %v", err)
	}
	if _, err := os.Stat(haltLedgerPath(session, "build")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("control: ledger not emptied by a complete halt: %v", err)
	}
	if err := os.WriteFile(haltLedgerPath(session, "build"), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err == nil {
		t.Error("halt over a corrupt ledger reported complete")
	}
	if _, err := os.Stat(haltLedgerPath(session, "build")); err != nil {
		t.Errorf("corrupt ledger discarded: %v", err)
	}
}

// A withdrawal mark that exists but cannot be read, or holds no halt reason,
// fails closed: CreateTask errors and publishes nothing. Control: no mark
// publishes a live task.
func TestCreateTask_UnreadableWithdrawalMarkFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(path string) error
	}{
		{"directory", func(p string) error { return os.MkdirAll(p, 0o755) }},
		{"empty", func(p string) error { return os.WriteFile(p, nil, 0o644) }},
		{"no halt reason", func(p string) error { return os.WriteFile(p, []byte("garbage"), 0o644) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "halt-mark-" + strings.ReplaceAll(tc.name, " ", "-")
			injectionTestSession(t, session)
			control := NewMessage("edit", "build", "request", "build", "no mark", "")
			if err := CreateTask(session, control, 600); err != nil {
				t.Fatal(err)
			}
			if tk, _ := ReadTask(session, control.ID); tk.Status != TaskInFlight {
				t.Fatalf("control: task %+v, want live", tk)
			}
			m := NewMessage("edit", "build", "request", "build", "bad mark", "")
			path := haltWithdrawnPath(session, m.ID)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := tc.plant(path); err != nil {
				t.Fatal(err)
			}
			if err := CreateTask(session, m, 600); err == nil {
				t.Error("CreateTask succeeded over an unreadable withdrawal mark")
			}
			if _, err := ReadTask(session, m.ID); err == nil {
				t.Error("a task was published over an unreadable withdrawal mark")
			}
		})
	}
}

// edit's approval request is retried until it lands, exactly once: a full
// inbox parks the gate without it, freeing capacity delivers one, and later
// ticks send no more — not even when the record of its delivery was lost.
func TestExecHaltGateRetriesTheApprovalRequest(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		if err := SendNoCC(runTestSession, NewMessage("test", "edit", "request", "fill", fmt.Sprintf("fill %d", i), "")); errors.Is(err, ErrInboxFull) {
			break
		}
	}
	step(t, runTestSession, run.ID)
	if p := gateRequestPayloads(t, run.ID); len(p) != 0 {
		t.Fatalf("a full inbox took %d approval request(s)", len(p))
	}
	if rows, _ := FilterLifecycleLog(runTestSession, LifecycleFilterOpts{Event: "graph-halt-notify-failed"}); len(rows) == 0 {
		t.Error("no graph-halt-notify-failed row for the undelivered request")
	}
	if err := os.Remove(InboxPath(runTestSession, "edit")); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if p := gateRequestPayloads(t, run.ID); len(p) != 1 {
		t.Errorf("approval requests %d after capacity freed, want exactly 1", len(p))
	}

	hold, ok := readHaltHold(runTestSession, run.ID, "a")
	if !ok || !hold.Notified {
		t.Fatalf("pending marker %+v, want notified", hold)
	}
	hold.Notified = false
	if err := writeHaltJSON(runTestSession, run.ID, graphApprovalPath(runTestSession, run.ID, "a", "pending"), hold); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if p := gateRequestPayloads(t, run.ID); len(p) != 1 {
		t.Errorf("approval requests %d after the delivery record was lost, want still 1", len(p))
	}
}

// A retry whose task write or node write fails keeps its approval and resumes
// on a later tick with the same message: exactly one dispatch is delivered,
// and the node and its task both name it.
func TestExecHaltRetrySurvivesFailedWrites(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	halted := sendNodeTaskID(t, run.ID, "a")
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}

	if err := os.Chmod(TaskDir(runTestSession), 0o555); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	_ = os.Chmod(TaskDir(runTestSession), 0o755)
	sent, _ := Peek(runTestSession, "build")
	if len(sent) != 1 {
		t.Fatalf("a retry whose task write failed delivered %d dispatch(es), want 1", len(sent))
	}
	if st, _ := ReadNodeStatus(runTestSession, run.ID, "a"); st.TaskID != halted {
		t.Fatalf("node moved to %s with no task behind it", st.TaskID)
	}

	st, _ := ReadNodeStatus(runTestSession, run.ID, "a")
	if err := os.Chmod(graphNodesDir(runTestSession, run.ID), 0o555); err != nil {
		t.Fatal(err)
	}
	haltParked(runTestSession, run, &linearGraph().Nodes[0], st)
	_ = os.Chmod(graphNodesDir(runTestSession, run.ID), 0o755)
	if st, _ := ReadNodeStatus(runTestSession, run.ID, "a"); st.TaskID != halted {
		t.Fatalf("node moved to %s on a failed write", st.TaskID)
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "a", "approved")); err != nil {
		t.Fatalf("the approval was spent before the node pointed at the retry: %v", err)
	}
	if rows, _ := FilterLifecycleLog(runTestSession, LifecycleFilterOpts{Event: "graph-halt-retry-failed"}); len(rows) < 2 {
		t.Errorf("graph-halt-retry-failed rows %+v, want the task and the node failures", rows)
	}

	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	msgs, _ := Peek(runTestSession, "build")
	st, _ = ReadNodeStatus(runTestSession, run.ID, "a")
	if len(msgs) != 1 || msgs[0].ID != sent[0].ID || st.TaskID != msgs[0].ID {
		t.Fatalf("build inbox %+v, node on %s — want exactly the one dispatch first sent, the node's", msgs, st.TaskID)
	}
	if tk, err := ReadTask(runTestSession, st.TaskID); err != nil || tk.Status != TaskInFlight {
		t.Errorf("the retry's task %+v %v, want in flight", tk, err)
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "a", "approved")); !os.IsNotExist(err) {
		t.Error("the approval was not spent once the retry landed")
	}
}

// An approval left standing after its retry landed — a purge that failed, a
// crash after the node moved — releases nothing when the node is halted
// again: it belongs to the earlier dispatch, so it is purged and the gate
// raised anew for the new one.
func TestExecStaleApprovalDoesNotReleaseASecondHalt(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}
	approved := graphApprovalPath(runTestSession, run.ID, "a", "approved")
	stale, err := os.ReadFile(approved)
	if err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	retried := sendNodeTaskID(t, run.ID, "a")
	if err := os.WriteFile(approved, stale, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if got := sendNodeTaskID(t, run.ID, "a"); got != retried {
		t.Fatalf("the stale approval re-dispatched the node as %s", got)
	}
	if msgs, _ := Peek(runTestSession, "build"); len(msgs) != 0 {
		t.Errorf("build inbox %+v after the second halt, want nothing re-sent", msgs)
	}
	if _, err := os.Stat(approved); !os.IsNotExist(err) {
		t.Error("the stale approval was not purged")
	}
	if hold, ok := readHaltHold(runTestSession, run.ID, "a"); !ok || hold.Halted != retried {
		t.Errorf("pending marker %+v, want a gate for the second halted dispatch %s", hold, retried)
	}
	if p := gateRequestPayloads(t, run.ID); len(p) != 2 {
		t.Errorf("approval requests %d, want one per halt", len(p))
	}
}

// A retry that resumes after its task was created, but before that was
// recorded, keeps the task as it now stands — a withdrawal (or completion)
// since is not overwritten with a fresh in-flight task.
func TestExecHaltRetryKeepsAnExistingTask(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	halted := sendNodeTaskID(t, run.ID, "a")
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}
	m := graphSendMessage(runTestSession, run, &linearGraph().Nodes[0])
	if err := CreateTask(runTestSession, m, 600); err != nil {
		t.Fatal(err)
	}
	if err := stopTask(runTestSession, m.ID, "halt by edit"); err != nil {
		t.Fatal(err)
	}
	r := haltRetry{Halted: halted, Message: m, Sent: true}
	if err := writeHaltJSON(runTestSession, run.ID, graphApprovalPath(runTestSession, run.ID, "a", "retry"), r); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if tk, err := ReadTask(runTestSession, m.ID); err != nil || tk.Status != TaskTimedOut || tk.Withdrawn != "halt by edit" {
		t.Errorf("task %+v %v, want the withdrawal kept, not reset to in flight", tk, err)
	}
	if got := sendNodeTaskID(t, run.ID, "a"); got != m.ID {
		t.Errorf("node on %s, want the recorded retry %s", got, m.ID)
	}
}

// Negative control for the gate: a dispatch that timed out with no halt fails
// its node as before, with no gate raised.
func TestExecUnhaltedTimeoutStillFails(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	TimeoutTask(runTestSession, sendNodeTaskID(t, run.ID, "a"))
	step(t, runTestSession, run.ID)
	if st, _ := ReadNodeStatus(runTestSession, run.ID, "a"); st.Outcome != OutcomeFailure {
		t.Errorf("node a %q/%q, want failed", st.State, st.Outcome)
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "a", "pending")); err == nil {
		t.Error("an unhalted timeout raised a halt gate")
	}
}

// PR #317 4955349589: a parked node outlives its task file — the hourly
// collection removes it — and still parks on its gate's marker, and approval
// still retries it. Control: before the gate is raised, a missing task fails
// the node as before (TestExecUnhaltedTimeoutStillFails covers the unhalted road).
func TestExecHaltGateSurvivesTaskCollection(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	halted := sendNodeTaskID(t, run.ID, "a")
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if err := os.Remove(TaskPath(runTestSession, halted)); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "a")
	if st.State != GraphNodeRunning || st.TaskID != halted {
		t.Fatalf("node a %q/%q on %s after its task was collected, want still parked on %s", st.State, st.Outcome, st.TaskID, halted)
	}
	// PR #317 4955349823: the approval queue finds the halt gate, and only as one.
	if h := ListHaltHolds(runTestSession, run.ID); len(h) != 1 || h[0].NodeID != "a" {
		t.Errorf("ListHaltHolds %+v, want node a", h)
	}
	if h := ListUnverifiedHolds(runTestSession, run.ID); len(h) != 0 {
		t.Errorf("ListUnverifiedHolds %+v, want none — a halt gate is not an unverified hold", h)
	}
	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}
	step(t, runTestSession, run.ID)
	if got := sendNodeTaskID(t, run.ID, "a"); got == halted {
		t.Error("approval did not retry a node whose halted task was collected")
	}
}

// PR #317 4955349632: after halt, approve and retry, a late answer to the
// withdrawn dispatch does not finish the node — it stays on the retry.
func TestExecLateAnswerToHaltedDispatchIsNotAdopted(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	halted := sendNodeTaskID(t, run.ID, "a")
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}
	step(t, runTestSession, run.ID)
	retry := sendNodeTaskID(t, run.ID, "a")
	late := NewMessage("build", "daemon", "response", "build", "late answer to the halted dispatch. EXIT=0", halted)
	CompleteTask(runTestSession, halted, late.ID)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "a")
	if st.State != GraphNodeRunning || st.TaskID != retry {
		t.Errorf("node a %q/%q on %s, want still running on the retry %s", st.State, st.Outcome, st.TaskID, retry)
	}
}

// PR #317 4955349730: a dispatch a reload cleared, whose node still runs on
// it, is withdrawn by the halt — the node parks at the gate instead of being
// re-sent by continueAfterRelaunch, and the halt stands.
func TestHaltAgent_WithdrawsAReloadClearedDispatch(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	cleared := sendNodeTaskID(t, run.ID, "a")
	WriteReceipt(runTestSession, cleared, "build", ReceiptKindAck)
	if _, err := ConsumeByID(runTestSession, "build", cleared); err != nil {
		t.Fatal(err)
	}
	ClearInFlightTasksForRole(runTestSession, "build", "build relaunched (reason=reload)")
	if tk, _ := ReadTask(runTestSession, cleared); tk.ClearedBy == "" {
		t.Fatalf("fixture: dispatch not cleared: %+v", tk)
	}
	res, err := HaltAgent(runTestSession, "build", "edit")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.Tasks, cleared) {
		t.Errorf("halt stopped %v, want the cleared dispatch %s", res.Tasks, cleared)
	}
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if got := sendNodeTaskID(t, run.ID, "a"); got != cleared {
		t.Errorf("node re-sent as %s, want parked on the cleared dispatch", got)
	}
	if msgs, _ := Peek(runTestSession, "build"); len(msgs) != 0 {
		t.Errorf("build inbox %+v, want nothing re-sent", msgs)
	}
	if p := gateRequestPayloads(t, run.ID); len(p) != 1 || !IsHalted(runTestSession, "build") {
		t.Errorf("approval requests %d, halted %v — want one gate and the halt standing", len(p), IsHalted(runTestSession, "build"))
	}
}

// PR #317 review: a relaunch re-drive that read its cleared task before a halt
// and publishes after it — under a new id — is refused at delivery, and the
// node parks at the halt gate. Deterministic: the stale snapshot is handed to
// continueAfterRelaunch once the halt has completed. The un-halted re-send
// road stays covered by the graph-dispatch-resent test in graph_exec_test.go.
func TestHaltAgent_RefusesAStaleRelaunchRedrive(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	cleared := sendNodeTaskID(t, run.ID, "a")
	WriteReceipt(runTestSession, cleared, "build", ReceiptKindAck)
	if _, err := ConsumeByID(runTestSession, "build", cleared); err != nil {
		t.Fatal(err)
	}
	ClearInFlightTasksForRole(runTestSession, "build", "build relaunched (reason=reload)")
	snapshot, err := ReadTask(runTestSession, cleared)
	if err != nil || snapshot.ClearedBy == "" {
		t.Fatalf("fixture: dispatch not cleared: %+v %v", snapshot, err)
	}
	st, _ := ReadNodeStatus(runTestSession, run.ID, "a")
	n := &linearGraph().Nodes[0]

	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	if !continueAfterRelaunch(runTestSession, run, n, st, snapshot, time.Now().Unix()) {
		t.Fatal("a refused re-drive must keep the node running for the halt to park it")
	}
	if msgs, _ := Peek(runTestSession, "build"); len(msgs) != 0 || !IsHalted(runTestSession, "build") {
		t.Errorf("inbox %+v, halted %v — want the re-drive refused and the halt standing", msgs, IsHalted(runTestSession, "build"))
	}
	if got := sendNodeTaskID(t, run.ID, "a"); got != cleared {
		t.Errorf("node moved to %s, want still on the halted dispatch", got)
	}
	step(t, runTestSession, run.ID)
	if h := ListHaltHolds(runTestSession, run.ID); len(h) != 1 {
		t.Errorf("halt holds %+v, want the node parked at its gate", h)
	}
}

// PR #317 4955349774: re-sending a request the halt stopped under its own id —
// the idle-task rescue's requeue — is refused and does not end the halt.
// Control: new work is delivered and ends it.
func TestDeliverWork_RefusesAHaltStoppedRequest(t *testing.T) {
	session := "halt-redeliver"
	haltSeams(t)
	unread, consumed, _ := haltFixture(t, session)
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []Message{unread, consumed} {
		if err := SendForce(session, m); !errors.Is(err, ErrHaltWithdrawn) {
			t.Errorf("re-send of %s: %v, want ErrHaltWithdrawn", m.ID, err)
		}
	}
	if msgs, _ := Peek(session, "build"); len(msgs) != 0 || !IsHalted(session, "build") {
		t.Errorf("inbox %d row(s), halted %v — want nothing requeued and the halt standing", len(msgs), IsHalted(session, "build"))
	}
	if rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "halt-redelivery-refused"}); len(rows) != 2 {
		t.Errorf("halt-redelivery-refused rows %d, want 2", len(rows))
	}
	if err := Send(session, NewMessage("edit", "build", "request", "build", "new work", "")); err != nil {
		t.Fatalf("control: new work: %v", err)
	}
	if IsHalted(session, "build") {
		t.Error("control: new work must still end the halt")
	}
}

// PR #317 4955349672: a listenerless provider's wake holds the halt lock from
// reading its batch until it is typed, so a wake cannot read a request, lose
// the race to a halt's drain, and type it afterwards. While a halt holds the
// lock the wake waits; once the drain empties the inbox it types nothing.
func TestWakeUp_WaitsOutAHalt(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Provider
	}{{"codex", &CodexProvider{}}, {"opencode", &OpenCodeProvider{}}} {
		t.Run(tc.name, func(t *testing.T) {
			session := "halt-wake-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, codexComposerPane, nil)
			if err := Send(session, NewMessage("edit", "build", "request", "build", "queued before the halt", "")); err != nil {
				t.Fatal(err)
			}
			unlock, err := haltLock(session, "build")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.p.SendWakeUp(session, "build", true) }()
			select {
			case err := <-done:
				unlock()
				t.Fatalf("the wake ran while a halt held the lock: %v", err)
			case <-time.After(150 * time.Millisecond):
			}
			if _, err := receiveMatching(session, "build", "", func(Message) bool { return true }); err != nil {
				t.Fatal(err)
			}
			unlock()
			if err := <-done; err != nil {
				t.Errorf("the wake after the drain: %v, want nothing to type", err)
			}
			if keys := sentKeys(*calls); len(keys) != 0 {
				t.Errorf("the wake typed %v after the halt drained the inbox", keys)
			}
		})
	}
}

// A queued request whose withdrawal mark fails to write keeps its ledger
// entry, so once the filesystem is repaired the next halt marks it and the
// task its sender creates afterwards is born withdrawn. Control: a halt whose
// marks all land empties the ledger (TestHaltAgent_CorruptLedgerIsIncomplete).
func TestHaltAgent_FailedWithdrawalMarkIsRepairedByTheNextHalt(t *testing.T) {
	session := "halt-mark-repair"
	haltSeams(t)
	injectionTestSession(t, session)
	m := NewMessage("edit", "build", "request", "build", "queued, task not yet created", "")
	if err := Send(session, m); err != nil {
		t.Fatal(err)
	}
	block := filepath.Dir(haltWithdrawnPath(session, m.ID))
	if err := os.WriteFile(block, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err == nil {
		t.Fatal("a halt whose withdrawal mark failed reported complete")
	}
	if _, err := os.Stat(haltLedgerPath(session, "build")); err != nil {
		t.Fatalf("the ledger was discarded with a withdrawal mark unwritten: %v", err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	if _, err := HaltAgent(session, "build", "edit"); err != nil {
		t.Fatalf("the repairing halt: %v", err)
	}
	if err := CreateTask(session, m, 600); err != nil {
		t.Fatal(err)
	}
	if !halted(t, session, m.ID) {
		t.Error("the request whose mark first failed got a live task after the repairing halt")
	}
}

// edit's approval request is not sent twice when a send was interrupted
// part-way: a queued copy with no delivery status, or one already consumed
// with only its log row left, counts as delivered. Evidence that cannot be
// read sends nothing and leaves the notice to a later tick.
func TestExecHaltNoticeRecoversAPartialSend(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	pending := graphApprovalPath(runTestSession, run.ID, "a", "pending")
	unnotify := func() haltHold {
		hold, ok := readHaltHold(runTestSession, run.ID, "a")
		if !ok {
			t.Fatal("no pending marker")
		}
		hold.Notified = false
		if err := writeHaltJSON(runTestSession, run.ID, pending, hold); err != nil {
			t.Fatal(err)
		}
		return hold
	}
	notified := func() bool { h, _ := readHaltHold(runTestSession, run.ID, "a"); return h.Notified }

	hold := unnotify()
	_ = os.Remove(DeliveryPath(runTestSession, hold.Notice.ID))
	step(t, runTestSession, run.ID)
	if p := gateRequestPayloads(t, run.ID); len(p) != 1 || !notified() {
		t.Errorf("queued copy, status lost: %d request(s), notified %v — want the one copy, notified", len(p), notified())
	}

	hold = unnotify()
	_ = os.Remove(InboxPath(runTestSession, "edit"))
	_ = os.Remove(DeliveryPath(runTestSession, hold.Notice.ID))
	step(t, runTestSession, run.ID)
	if p := gateRequestPayloads(t, run.ID); len(p) != 0 || !notified() {
		t.Errorf("consumed copy, only the log left: %d re-sent, notified %v — want none re-sent, notified", len(p), notified())
	}

	unnotify()
	dir := filepath.Dir(DeliveryPath(runTestSession, hold.Notice.ID))
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	_ = os.Chmod(dir, 0o755)
	if p := gateRequestPayloads(t, run.ID); len(p) != 0 || notified() {
		t.Errorf("unreadable evidence: %d sent, notified %v — want nothing sent, not notified", len(p), notified())
	}
	if rows, _ := FilterLifecycleLog(runTestSession, LifecycleFilterOpts{Event: "graph-halt-notify-failed"}); len(rows) == 0 {
		t.Error("no graph-halt-notify-failed row for unreadable delivery evidence")
	}
}

// A retry whose dispatch reached build before its send was recorded — queued,
// its delivery status lost — is not sent again: the node moves onto that one
// copy.
func TestExecHaltRetryRecoversAPartialSend(t *testing.T) {
	pinActor(t, "")
	haltSeams(t)
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	halted := sendNodeTaskID(t, run.ID, "a")
	if _, err := HaltAgent(runTestSession, "build", "edit"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "a"); err != nil {
		t.Fatalf("ApproveGraphGate: %v", err)
	}
	m := graphSendMessage(runTestSession, run, &linearGraph().Nodes[0])
	if err := SendNoCC(runTestSession, m); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(DeliveryPath(runTestSession, m.ID))
	if err := writeHaltJSON(runTestSession, run.ID, graphApprovalPath(runTestSession, run.ID, "a", "retry"), haltRetry{Halted: halted, Message: m}); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	msgs, _ := Peek(runTestSession, "build")
	if len(msgs) != 1 || msgs[0].ID != m.ID {
		t.Errorf("build inbox %+v, want the one interrupted copy of %s", msgs, m.ID)
	}
	if got := sendNodeTaskID(t, run.ID, "a"); got != m.ID {
		t.Errorf("node on %s, want it moved onto the delivered retry %s", got, m.ID)
	}
}
