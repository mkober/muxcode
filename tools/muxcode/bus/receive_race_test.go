package bus

import (
	"fmt"
	"os"
	"sync"
	"testing"
)

// TestTaskRequestQueuedRestoresAStrandedRead: a reader that renamed the inbox
// to `.consuming` and died left the request where neither the listener nor the
// next read sees it, and the next drain's rename overwrote it. The rescue's
// queued check puts it back at the inbox head, newer arrivals after it; with
// nothing stranded the inbox is left exactly as it was.
func TestTaskRequestQueuedRestoresAStrandedRead(t *testing.T) {
	useTempBusDir(t)
	isolateLifecycle(t)
	t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
	session := testSession(t)
	req := NewMessage("edit", "commit", "request", "pr-read", "stranded", "")
	if err := Send(session, req); err != nil {
		t.Fatal(err)
	}
	inbox := InboxPath(session, "commit")
	if err := os.Rename(inbox, inbox+".consuming"); err != nil {
		t.Fatal(err)
	}
	newer := NewMessage("plan", "commit", "request", "notify", "newer", "")
	if err := Send(session, newer); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: req.ID, From: "edit", To: "commit", Action: "pr-read"}

	queued, err := TaskRequestQueued(session, task)
	if err != nil || !queued {
		t.Fatalf("want the stranded request queued, got %v (%v)", queued, err)
	}
	if _, err := os.Stat(inbox + ".consuming"); !os.IsNotExist(err) {
		t.Fatalf("the stranded file must be restored and removed, stat: %v", err)
	}
	msgs, _ := Peek(session, "commit")
	if len(msgs) != 2 || msgs[0].ID != req.ID || msgs[1].ID != newer.ID {
		t.Fatalf("want the stranded request then the newer one, inbox holds %+v", msgs)
	}

	got, _ := Receive(session, "commit")
	if len(got) != 2 {
		t.Fatalf("the agent's read must return both, got %d", len(got))
	}
	queued, err = TaskRequestQueued(session, task)
	if err != nil || queued {
		t.Fatalf("control: a read request is not queued, got %v (%v)", queued, err)
	}
	if left, _ := Peek(session, "commit"); len(left) != 0 {
		t.Fatalf("control: nothing stranded leaves the inbox untouched, holds %+v", left)
	}
}

// strandRead leaves req where a reader that renamed the inbox to `.consuming`
// and died left it, then sends newer, so the inbox holds only newer.
func strandRead(t *testing.T, session string) (req, newer Message) {
	t.Helper()
	req = NewMessage("edit", "commit", "request", "pr-read", "stranded", "")
	if err := Send(session, req); err != nil {
		t.Fatal(err)
	}
	inbox := InboxPath(session, "commit")
	if err := os.Rename(inbox, inbox+".consuming"); err != nil {
		t.Fatal(err)
	}
	newer = NewMessage("plan", "commit", "request", "notify", "newer", "")
	if err := Send(session, newer); err != nil {
		t.Fatal(err)
	}
	return req, newer
}

// An ordinary read is the first to meet a stranded `.consuming` when a new
// arrival wakes the agent before the daemon's rescue looks. Its claim renamed
// the inbox over the stranded file and lost every row in it; every claim now
// restores the file first.
func TestClaimRecoversAStrandedReadFirst(t *testing.T) {
	t.Run("Receive", func(t *testing.T) {
		useTempBusDir(t)
		isolateLifecycle(t)
		t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
		session := testSession(t)
		req, newer := strandRead(t, session)
		got, err := Receive(session, "commit")
		if err != nil || len(got) != 2 || got[0].ID != req.ID || got[1].ID != newer.ID {
			t.Fatalf("want the stranded request then the newer one, got %+v (%v)", got, err)
		}
		if _, err := os.Stat(InboxPath(session, "commit") + ".consuming"); !os.IsNotExist(err) {
			t.Fatalf("no claim file may be left behind, stat: %v", err)
		}
	})
	t.Run("ConsumeByID", func(t *testing.T) {
		useTempBusDir(t)
		isolateLifecycle(t)
		t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
		session := testSession(t)
		req, newer := strandRead(t, session)
		if found, err := ConsumeByID(session, "commit", newer.ID); err != nil || !found {
			t.Fatalf("ConsumeByID: found=%v err=%v", found, err)
		}
		if left, _ := Peek(session, "commit"); len(left) != 1 || left[0].ID != req.ID {
			t.Fatalf("the stranded request must be back in the inbox, holds %+v", left)
		}
	})
}

// A restore whose inbox write landed but whose unlink did not leaves the same
// rows in both files; the retry merges by message ID and delivers each once.
func TestRestoreRetriedAfterItsWriteDuplicatesNothing(t *testing.T) {
	useTempBusDir(t)
	isolateLifecycle(t)
	t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
	session := testSession(t)
	restored := NewMessage("edit", "commit", "request", "pr-read", "restored", "")
	newer := NewMessage("plan", "commit", "request", "notify", "newer", "")
	for _, m := range []Message{restored, newer} {
		if err := Send(session, m); err != nil {
			t.Fatal(err)
		}
	}
	line, err := EncodeMessage(restored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(InboxPath(session, "commit")+".consuming", append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Receive(session, "commit")
	if err != nil || len(got) != 2 || got[0].ID != restored.ID || got[1].ID != newer.ID {
		t.Fatalf("want each row once, restored first, got %+v (%v)", got, err)
	}
}

// An inbox that cannot be read is not proof it is empty: the restore fails,
// keeps its source, and leaves the newer arrivals where they were. Read as
// empty, the rewrite replaced them with the restored rows alone.
func TestRestoreKeepsItsSourceWhenTheInboxCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a write-only file")
	}
	useTempBusDir(t)
	isolateLifecycle(t)
	t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
	session := testSession(t)
	req, newer := strandRead(t, session)
	inbox := InboxPath(session, "commit")
	if err := os.Chmod(inbox, 0o200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inbox, 0o644) })
	if err := restoreConsuming(inbox, inbox+".consuming"); err == nil {
		t.Fatal("want the unreadable inbox reported")
	}
	if err := os.Chmod(inbox, 0o644); err != nil {
		t.Fatal(err)
	}
	if left, _ := Peek(session, "commit"); len(left) != 1 || left[0].ID != newer.ID {
		t.Fatalf("the newer arrival must be untouched, inbox holds %+v", left)
	}
	if stranded, _ := readMessages(inbox + ".consuming"); len(stranded) != 1 || stranded[0].ID != req.ID {
		t.Fatalf("the source must be kept, holds %+v", stranded)
	}
}

// A partial consume whose write-back of the unmatched rows fails keeps its
// claim, reports the error and receipts nothing; the next claim restores every
// row. It used to unlink the claim first and swallow the write errors, so a
// crash or failed write lost the unrelated requests.
func TestPartialConsumeKeepsItsClaimUntilTheRestIsWritten(t *testing.T) {
	for _, c := range []struct {
		name, claim string
		consume     func(session string, target Message) error
	}{
		{"ConsumeByID", ".consuming-id", func(session string, target Message) error {
			_, err := ConsumeByID(session, "commit", target.ID)
			return err
		}},
		{"ReceiveMatchingFunc", ".consuming", func(session string, target Message) error {
			_, err := ReceiveMatchingFunc(session, "commit", func(m Message) bool { return m.ID == target.ID })
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			useTempBusDir(t)
			isolateLifecycle(t)
			t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
			session := testSession(t)
			target := NewMessage("edit", "commit", "request", "pr-read", "target", "")
			other := NewMessage("plan", "commit", "request", "notify", "unrelated", "")
			for _, m := range []Message{target, other} {
				if err := Send(session, m); err != nil {
					t.Fatal(err)
				}
			}
			inbox := InboxPath(session, "commit")
			if err := os.Mkdir(inbox+".tmp", 0o755); err != nil {
				t.Fatal(err) // the atomic write-back's temp path, taken
			}
			if err := c.consume(session, target); err == nil {
				t.Fatal("want the failed write-back reported")
			}
			if kept, _ := readMessages(inbox + c.claim); len(kept) != 2 {
				t.Fatalf("the claim must keep every row, holds %+v", kept)
			}
			if _, ok := ReadReceipt(session, target.ID); ok {
				t.Fatal("nothing may be receipted before the rest is written")
			}

			if err := os.Remove(inbox + ".tmp"); err != nil {
				t.Fatal(err)
			}
			if err := c.consume(session, target); err != nil {
				t.Fatalf("once the write works the consume succeeds: %v", err)
			}
			if left, _ := Peek(session, "commit"); len(left) != 1 || left[0].ID != other.ID {
				t.Fatalf("want only the unrelated request left, inbox holds %+v", left)
			}
		})
	}
}

// TestConcurrentReceiveDeliversEachMessageOnce is MUX-255's race: two
// `muxcode inbox` reads draining one inbox at once. Unlocked, both renamed the
// inbox to the one shared `.consuming` path, and the second could rename the
// emptied inbox over the first's unread file — the integration race read one
// of five requests exactly once. Every round sends a batch and drains it from
// four goroutines; across all of them each message arrives exactly once and the
// inbox ends empty. Flock conflicts between separate opens even in one process,
// so goroutines exercise the real lock.
func TestConcurrentReceiveDeliversEachMessageOnce(t *testing.T) {
	useTempBusDir(t)
	t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
	session := testSession(t)
	const rounds, perRound, readers = 40, 3, 4
	for r := 0; r < rounds; r++ {
		want := map[string]bool{}
		for i := 0; i < perRound; i++ {
			m := NewMessage("edit", "commit", "request", "pr-read", fmt.Sprintf("round %d msg %d", r, i), "")
			if err := Send(session, m); err != nil {
				t.Fatalf("Send: %v", err)
			}
			want[m.ID] = true
		}
		got := map[string]int{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for g := 0; g < readers; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				msgs, err := Receive(session, "commit")
				if err != nil {
					t.Errorf("Receive: %v", err)
					return
				}
				mu.Lock()
				for _, m := range msgs {
					got[m.ID]++
				}
				mu.Unlock()
			}()
		}
		wg.Wait()
		for id := range want {
			if got[id] != 1 {
				t.Fatalf("round %d: message %s delivered %d times, want exactly once (got %v)", r, id, got[id], got)
			}
		}
		if left, _ := Peek(session, "commit"); len(left) != 0 {
			t.Fatalf("round %d: %d message(s) left in the inbox", r, len(left))
		}
	}
}
