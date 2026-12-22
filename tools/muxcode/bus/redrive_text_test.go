package bus

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// redrivePayload is 300 characters, its 80th rune the end of
// `--show-current` as in the 2026-11-17 tibo preflight dispatch.
var redrivePayload = func() string {
	head := "Preflight check, read-only: git status --porcelain and git branch --show-current"
	return head + strings.Repeat(" and report the tree, branch, upstream and any untracked files", 4)[:300-len(head)]
}()

// redriveSession is a scratch session with the consumer guard off, so a
// request can be logged to any role.
func redriveSession(t *testing.T) string {
	t.Helper()
	useTempBusDir(t)
	t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
	return testSession(t)
}

// loggedTask sends m (so its log line, with any ReplyRole, exists) and returns
// the in-flight task a re-drive is rebuilt from.
func loggedTask(t *testing.T, session string, m Message) Task {
	t.Helper()
	if err := SendForce(session, m); err != nil {
		t.Fatal(err)
	}
	return Task{ID: m.ID, From: m.From, To: m.To, Action: m.Action, Payload: m.Payload,
		Status: TaskInFlight, SentAt: time.Now().Unix(), Timeout: 600}
}

// consumeInbox drains role's inbox, the state a re-drive recovers: the request
// was read once (receipt recorded) and never answered.
func consumeInbox(t *testing.T, session, role string) {
	t.Helper()
	if _, err := Receive(session, role); err != nil {
		t.Fatal(err)
	}
}

// MUX-232 and MUX-262. A graph dispatch commit consumed with a receipt and
// never answered goes back in the inbox whole: the logged original with its
// full payload, its id and a reply command to edit — a `daemon` dispatch's reply
// target — so the agent's reply correlates and closes the node. Before MUX-232
// the re-drive was the wake notification: the payload cut at 80 runes (after
// `--show-current`), the sender named as `daemon`, no id and no reply command;
// on 2026-11-17 that failed two defect-loop runs in the tibo session at 600 s
// each. Since MUX-262 the agent reads the row with `muxcode inbox`, so nothing
// of it is typed.
func TestRedriveRequeue_CarriesPayloadIDAndReplyRoute(t *testing.T) {
	if utf8.RuneCountInString(redrivePayload) != 300 ||
		!strings.HasSuffix(string([]rune(redrivePayload)[:80]), "--show-current") {
		t.Fatal("fixture: want 300 runes with the 80th ending --show-current")
	}
	session := redriveSession(t)
	task := loggedTask(t, session, NewMessage("daemon", "commit", "request", "pr-read", redrivePayload, ""))
	consumeInbox(t, session, "commit")
	msgs := redriveMessages([]Task{task}, "commit", time.Now().Unix())

	if n, err := redriveRequeue(session, "commit", msgs); err != nil || n != 1 {
		t.Fatalf("redriveRequeue = %d, want the one request queued", n)
	}
	rows, err := Peek(session, "commit")
	if err != nil || len(rows) != 1 {
		t.Fatalf("inbox rows = %d (%v), want the re-driven request", len(rows), err)
	}
	if rows[0].ID != task.ID {
		t.Errorf("the re-driven row is %s, want the original %s so the reply correlates", rows[0].ID, task.ID)
	}
	if !strings.HasPrefix(rows[0].Payload, "Re-drive (consumed but never completed)") {
		t.Errorf("lost the re-drive lead: %q", rows[0].Payload)
	}
	if !strings.Contains(rows[0].Payload, redrivePayload) {
		t.Errorf("the whole 300-character payload is not in the re-driven row: %q", rows[0].Payload)
	}
	text := FormatMessage(rows[0])
	if !strings.Contains(text, "To reply: muxcode send edit ") || !strings.Contains(text, "--reply-to "+task.ID) {
		t.Errorf("want the reply command to edit naming %s in %q", task.ID, text)
	}
	if strings.Contains(text, "muxcode send daemon") {
		t.Errorf("the reply command addresses daemon, which is no bus role: %q", text)
	}
}

// A request carrying reply_role is answered there, not to its sender: test's
// chain review request names edit (NewChainRequest, MUX-213), so the re-driven
// row's reply command to review's agent targets edit, not test.
func TestRedriveRequeue_HonoursReplyRole(t *testing.T) {
	session := redriveSession(t)
	req := NewChainRequest("test", "test", &ChainAction{SendTo: "review", Type: "request", Action: "review"}, "review the tree")
	task := loggedTask(t, session, req)
	consumeInbox(t, session, "review")

	if n, err := redriveRequeue(session, "review", redriveMessages([]Task{task}, "review", time.Now().Unix())); err != nil || n != 1 {
		t.Fatalf("redriveRequeue = %d, want 1", n)
	}
	rows, _ := Peek(session, "review")
	if len(rows) != 1 {
		t.Fatalf("inbox rows = %d, want the re-driven request", len(rows))
	}
	text := FormatMessage(rows[0])
	if !strings.Contains(text, "To reply: muxcode send edit ") || strings.Contains(text, "muxcode send test ") {
		t.Errorf("the chain request's re-drive must reply to edit, its reply_role: %q", text)
	}
}

// MUX-262 review: a targeted and a role-wide re-drive can run at once. The
// absence check and the append share the capacity lock, so concurrent
// re-drives of one consumed request queue it exactly once.
func TestRedriveRequeue_ConcurrentRedrivesQueueOnce(t *testing.T) {
	session := redriveSession(t)
	task := loggedTask(t, session, NewMessage("edit", "build", "request", "build", "race me", ""))
	consumeInbox(t, session, "build")
	msgs := redriveMessages([]Task{task}, "build", time.Now().Unix())

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n, err := redriveRequeue(session, "build", msgs); err != nil || n != 1 {
				errs <- fmt.Errorf("n=%d err=%v", n, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a concurrent re-drive must count the one request: %v", err)
	}
	rows, err := Peek(session, "build")
	if err != nil {
		t.Fatalf("the inbox must stay readable: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("concurrent re-drives queued %d rows, want exactly 1", len(rows))
	}
}

// MUX-262 review: an unreadable session log stops the re-drive with an error
// and queues nothing, rather than rows that silently lost their reply route.
func TestRedriveRequeue_UnreadableLogIsAnErrorNotAbsence(t *testing.T) {
	session := redriveSession(t)
	task := loggedTask(t, session, NewMessage("edit", "build", "request", "build", "needs its route", ""))
	consumeInbox(t, session, "build")
	if err := os.Remove(LogPath(session)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(LogPath(session), 0o755); err != nil {
		t.Fatal(err)
	}
	n, err := redriveRequeue(session, "build", redriveMessages([]Task{task}, "build", time.Now().Unix()))
	if err == nil || n != 0 {
		t.Errorf("an unreadable log must fail the re-drive, got n=%d err=%v", n, err)
	}
	if rows, _ := Peek(session, "build"); len(rows) != 0 {
		t.Errorf("nothing may be queued without its original, have %d rows", len(rows))
	}
}

// MUX-262 removed the bound: the agent reads its inbox, so every in-flight
// request is put back — the 80-rune preview, the wakeUpMaxMessages cut and the
// byte budget all belonged to text typed into a composer. A payload keeps its
// newlines (no composer to submit early) and an oversized request is queued
// whole. Control: a request still in the inbox is counted, not added twice, and
// keeps its original payload.
func TestRedriveRequeue_QueuesEveryRequestWholeAndNeverTwice(t *testing.T) {
	session := redriveSession(t)
	var tasks []Task
	for i := 0; i < wakeUpMaxMessages+3; i++ {
		tasks = append(tasks, loggedTask(t, session,
			NewMessage("edit", "build", "request", fmt.Sprintf("build-%d", i), fmt.Sprintf("job %d\nsecond line", i), "")))
	}
	consumeInbox(t, session, "build")
	msgs := redriveMessages(tasks, "build", time.Now().Unix())

	if n, err := redriveRequeue(session, "build", msgs); err != nil || n != len(tasks) {
		t.Fatalf("redriveRequeue = %d, want all %d requests", n, len(tasks))
	}
	rows, _ := Peek(session, "build")
	if len(rows) != len(tasks) {
		t.Fatalf("inbox rows = %d, want %d: none left out", len(rows), len(tasks))
	}
	for i, r := range rows {
		if r.ID != tasks[i].ID || !strings.HasSuffix(r.Payload, fmt.Sprintf("job %d\nsecond line", i)) {
			t.Errorf("row %d = %s %q, want %s with its payload and newline intact", i, r.ID, r.Payload, tasks[i].ID)
		}
	}
	if n, err := redriveRequeue(session, "build", msgs); err != nil || n != len(tasks) {
		t.Errorf("a second re-drive counted %d, want the %d still queued", n, len(tasks))
	}
	if rows, _ = Peek(session, "build"); len(rows) != len(tasks) {
		t.Errorf("a request still queued was added twice: %d rows, want %d", len(rows), len(tasks))
	}

	consumeInbox(t, session, "build")
	huge := strings.Repeat("x", wakeUpMaxBytes+500)
	big := loggedTask(t, session, NewMessage("edit", "build", "request", "huge", huge, ""))
	consumeInbox(t, session, "build")
	if n, err := redriveRequeue(session, "build", redriveMessages([]Task{big}, "build", time.Now().Unix())); err != nil || n != 1 {
		t.Fatalf("an oversized lone request must still be queued, got %d", n)
	}
	if rows, _ = Peek(session, "build"); len(rows) != 1 || !strings.Contains(rows[0].Payload, huge) {
		t.Errorf("an oversized request must be queued whole, rows %d", len(rows))
	}

	still := loggedTask(t, session, NewMessage("edit", "build", "request", "queued", "still unread", ""))
	if n, err := redriveRequeue(session, "build", redriveMessages([]Task{still}, "build", time.Now().Unix())); err != nil || n != 1 {
		t.Fatalf("a request still queued must be counted, got %d", n)
	}
	rows, _ = Peek(session, "build")
	var seen int
	for _, r := range rows {
		if r.ID == still.ID {
			seen++
			if strings.Contains(r.Payload, "Re-drive") {
				t.Errorf("an unread request must keep its original payload, got %q", r.Payload)
			}
		}
	}
	if seen != 1 {
		t.Errorf("the still-queued request appears %d times, want 1", seen)
	}
}

// seedRedriveTask records an in-flight request to run with the given payload,
// consumed and unanswered — what the stall watchdog re-drives.
func seedRedriveTask(t *testing.T, session, id, payload string) {
	t.Helper()
	m := Message{ID: id, TS: time.Now().Unix(), From: "edit", To: "run", Type: "request", Action: "run", Payload: payload}
	if err := CreateTask(session, m, 600); err != nil {
		t.Fatal(err)
	}
}

// typedText joins every literal send-keys payload the stubbed tmux saw, each
// pointer expanded (sentKeys).
func typedText(calls [][]string) string {
	var b strings.Builder
	for _, j := range sentKeys(calls) {
		if strings.Contains(j, " -l ") {
			b.WriteString(j)
		}
	}
	return b.String()
}

// MUX-232 review must-fix, through the delivery bookkeeping the stall watchdog
// reads, restated for MUX-262. There is no count cap any more: ForceDeliverFor
// puts every in-flight request back in the role's inbox and reports them all,
// and the stalled task it names still leads however late it sorts — the
// watchdog spends that task's retry before calling, so it is the first row the
// agent reads. What is typed is the fixed InboxPointerSentence and nothing of
// any request.
func TestForceDeliverFor_RequeuesEveryRequestAndLeadsWithTheTask(t *testing.T) {
	session := "deliver-test-redrive-countcap"
	isolateLifecycle(t)
	calls := deliverTestSetup(t, session, claudeRestFrame)
	n := wakeUpMaxMessages + 2
	for i := 0; i < n; i++ {
		seedRedriveTask(t, session, fmt.Sprintf("TASK-%02d", i), fmt.Sprintf("job %d", i))
	}
	last := fmt.Sprintf("TASK-%02d", n-1)

	res, err := ForceDeliverFor(session, "run", true, last)
	if err != nil {
		t.Fatal(err)
	}
	if res.Delivered != n {
		t.Errorf("Delivered = %d, want all %d in-flight requests requeued", res.Delivered, n)
	}
	rows, _ := Peek(session, "run")
	if len(rows) != n {
		t.Fatalf("inbox rows = %d, want %d", len(rows), n)
	}
	if rows[0].ID != last {
		t.Errorf("the stalled task %s sorts last but must lead the inbox, first row is %s", last, rows[0].ID)
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.Payload, "Re-drive (consumed but never completed)") {
			t.Errorf("row %s lost the re-drive lead: %q", r.ID, r.Payload)
		}
	}
	if typed := typedLiterals(*calls); len(typed) != 1 || typed[0] != InboxPointerSentence {
		t.Errorf("typed %q, want exactly the one fixed sentence %q", typed, InboxPointerSentence)
	}
	if got := typedText(*calls); strings.Contains(got, "job ") || strings.Contains(got, "TASK-") {
		t.Errorf("message text reached the pane: %q", got)
	}
	if !strings.Contains(lifecycleText(t), fmt.Sprintf("%d of %d in-flight task(s)", n, n)) {
		t.Errorf("force-redrive row must count the requeued of in flight:\n%s", lifecycleText(t))
	}
}

// Two requests whose payloads once crossed the byte cap: the role's whole
// in-flight set goes back on the first attempt, each payload whole, and a
// second watchdog attempt adds nothing — the rows are already queued, so the
// agent is never handed the same request twice.
func TestForceDeliverFor_LargeRequestsQueueWholeAndAnAttemptNeverDuplicates(t *testing.T) {
	session := "deliver-test-redrive-bytecap"
	deliverTestSetup(t, session, claudeRestFrame)
	seedRedriveTask(t, session, "BIG-1", strings.Repeat("a", 3000))
	seedRedriveTask(t, session, "BIG-2", strings.Repeat("b", 3000))

	for _, id := range []string{"BIG-2", "BIG-1"} {
		res, err := ForceDeliverFor(session, "run", true, id)
		if err != nil {
			t.Fatal(err)
		}
		if res.Delivered != 2 {
			t.Errorf("attempt for %s: Delivered %d, want both requests counted", id, res.Delivered)
		}
		rows, _ := Peek(session, "run")
		if len(rows) != 2 {
			t.Fatalf("attempt for %s: %d inbox rows, want 2 and no duplicate", id, len(rows))
		}
	}
	rows, _ := Peek(session, "run")
	for _, r := range rows {
		want := strings.Repeat(map[string]string{"BIG-1": "a", "BIG-2": "b"}[r.ID], 3000)
		if !strings.Contains(r.Payload, want) {
			t.Errorf("row %s did not keep its 3000-character payload whole", r.ID)
		}
	}
}

// MUX-232 negative control, green before and after: a wake notification for
// an unconsumed message is still the short preview — the agent reads the rest
// from its inbox — bounded in length whatever the payload.
func TestWakeNotification_StaysAShortPreview(t *testing.T) {
	m := NewMessage("edit", "build", "request", "build", redrivePayload, "")
	text := BuildCombinedNotification([]Message{m})
	want := "New message from edit, request:build: " + string([]rune(redrivePayload)[:80]) + "..."
	if text != want {
		t.Errorf("wake notification\n got: %q\nwant: %q", text, want)
	}
	if strings.Contains(text, m.ID) || strings.Contains(text, "--reply-to") {
		t.Errorf("the wake notification grew a reply route: %q", text)
	}
	if n := utf8.RuneCountInString(text); n > 130 {
		t.Errorf("wake notification is %d runes, want a bounded preview", n)
	}
}
