package bus

import (
	"strings"
	"testing"
)

// MUX-009 Phase 2: a request whose delivery status records a response stops
// being actionable even while its row is still queued — the row
// MarkResponded's drain did not reach kept the daemon waking build for work it
// had finished. Negative controls: the same request unanswered is actionable,
// and a second, unanswered request beside the answered one still is.
func TestHasActionableMessages_AnsweredRequestDoesNotWake(t *testing.T) {
	useTempBusDir(t)
	session := testSession(t)
	req := NewMessage("edit", "build", "request", "build", "make build", "")
	if err := AppendToInbox(session, "build", req); err != nil {
		t.Fatal(err)
	}
	if err := CreateDeliveryStatus(session, req); err != nil {
		t.Fatal(err)
	}
	if !HasActionableMessages(session, "build") {
		t.Fatal("an unanswered request must be actionable")
	}

	ds, err := ReadDeliveryStatus(session, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	ds.Status, ds.ResponseID = StatusResponded, "resp-1"
	if err := writeDeliveryStatus(session, ds); err != nil {
		t.Fatal(err)
	}
	if msgs := mustPeek(t, session, "build"); len(msgs) != 1 {
		t.Fatalf("fixture: the answered row must still be queued, inbox %+v", msgs)
	}
	if HasActionableMessages(session, "build") {
		t.Error("an answered-but-unconsumed request kept build actionable")
	}

	next := NewMessage("edit", "build", "request", "build", "make build again", "")
	if err := AppendToInbox(session, "build", next); err != nil {
		t.Fatal(err)
	}
	if !HasActionableMessages(session, "build") {
		t.Error("an unanswered request beside the answered one must still be actionable")
	}
}

// wakeSentence is the one literal role's listenerless wake types (MUX-262): the
// scrape road's names the role and its instructions file, every other road's is
// InboxPointerSentence.
func wakeSentence(p Provider, session, role string) string {
	if _, ok := p.(*CodexProvider); ok {
		return codexScrapeSentence(session, role)
	}
	return InboxPointerSentence
}

// assertWakeTyped fails unless the stubbed tmux saw exactly one typed literal,
// the fixed sentence — never message text.
func assertWakeTyped(t *testing.T, calls [][]string, want string) {
	t.Helper()
	if typed := typedLiterals(calls); len(typed) != 1 || typed[0] != want {
		t.Errorf("typed %q, want exactly the fixed sentence %q", typed, want)
	}
}

// queuedIDs maps the ids waiting in role's inbox.
func peekIDs(t *testing.T, session, role string) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, m := range mustPeek(t, session, role) {
		ids[m.ID] = true
	}
	return ids
}

// MUX-009, restated for MUX-262: a response reaching a listenerless agent's
// prompt reads as an instruction — build re-fired request:test five times on
// 2026-08-17 for answers to its own delegation. The wake now types one fixed
// sentence and no message text, and what the agent reads with `muxcode inbox`
// is decided by the settling that still runs ahead of it: for a
// non-orchestrator a response-only batch types nothing and is consumed with no
// receipt and one wake-response-dropped row, and in a mixed batch the response
// is dropped and the request stays queued, unconsumed. edit's results stay
// queued as data too, and a result alone is enough to type the sentence, or a
// listenerless edit would never wake for one.
func TestSendWakeUp_ResponsesNeverTypedAsPrompts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex-scrape", &CodexProvider{}, codexIdleReviewFrame},
	} {
		t.Run(tc.name+"/response-only", func(t *testing.T) {
			session := "mux009-ro-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)
			resp := NewMessage("test", "build", "response", "test", "All 4 packages passed RESP-ONLY", "")
			if err := SendNoCC(session, resp); err != nil {
				t.Fatal(err)
			}
			if err := tc.provider.SendWakeUp(session, "build", true); err != nil {
				t.Fatalf("SendWakeUp: %v", err)
			}
			if keys := sentKeys(*calls); len(keys) != 0 {
				t.Errorf("a response-only batch was typed into the pane: %v", keys)
			}
			if msgs, _ := Peek(session, "build"); len(msgs) != 0 {
				t.Errorf("the dropped response is still queued: %+v", msgs)
			}
			if _, acked := ReadReceipt(session, resp.ID); acked {
				t.Error("a receipt was written for a response the agent never saw")
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "wake-response-dropped"})
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "build: 1 response(s)") || !strings.Contains(rows[0].Detail, "test>test") {
				t.Errorf("wake-response-dropped rows = %+v, want one naming test>test", rows)
			}
		})

		t.Run(tc.name+"/mixed", func(t *testing.T) {
			session := "mux009-mixed-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)
			req := NewMessage("edit", "build", "request", "build", "Run the build MIXED-REQUEST", "")
			resp := NewMessage("test", "build", "response", "test", "All tests passed MIXED-RESPONSE", "")
			for _, m := range []Message{req, resp} {
				if err := SendNoCC(session, m); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.provider.SendWakeUp(session, "build", true); err != nil {
				t.Fatalf("SendWakeUp: %v", err)
			}
			assertWakeTyped(t, *calls, wakeSentence(tc.provider, session, "build"))
			typed := strings.Join(sentKeys(*calls), "\n")
			if strings.Contains(typed, "MIXED-REQUEST") || strings.Contains(typed, "MIXED-RESPONSE") {
				t.Errorf("message text was typed into the pane: %q", typed)
			}
			queued := peekIDs(t, session, "build")
			if !queued[req.ID] {
				t.Error("the request was consumed by the wake; the agent's own `muxcode inbox` must read and receipt it")
			}
			if queued[resp.ID] {
				t.Error("the response was left queued beside the request")
			}
			if _, acked := ReadReceipt(session, req.ID); acked {
				t.Error("the wake wrote a delivery receipt for a request the agent has not read")
			}
		})

		t.Run(tc.name+"/orchestrator", func(t *testing.T) {
			session := "mux009-edit-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)
			resp := NewMessage("test", "edit", "response", "test", "All tests passed EDIT-RESPONSE", "")
			if err := SendNoCC(session, resp); err != nil {
				t.Fatal(err)
			}
			if err := tc.provider.SendWakeUp(session, "edit", true); err != nil {
				t.Fatalf("SendWakeUp: %v", err)
			}
			want := wakeSentence(tc.provider, session, "edit")
			assertWakeTyped(t, *calls, want)
			if strings.Contains(strings.Join(sentKeys(*calls), "\n"), "EDIT-RESPONSE") {
				t.Errorf("edit's result text was typed in: %v", sentKeys(*calls))
			}
			*calls = nil
			if !peekIDs(t, session, "edit")[resp.ID] {
				t.Error("edit's delegated result was consumed instead of kept for `muxcode inbox`")
			}
			if rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "wake-response-dropped"}); len(rows) != 0 {
				t.Errorf("edit's result was logged as dropped: %+v", rows)
			}

			req := NewMessage("plan", "edit", "request", "review-spec", "Review the spec EDIT-REQUEST", "")
			if err := SendNoCC(session, req); err != nil {
				t.Fatal(err)
			}
			if err := tc.provider.SendWakeUp(session, "edit", true); err != nil {
				t.Fatalf("SendWakeUp: %v", err)
			}
			assertWakeTyped(t, *calls, want)
			if typed := strings.Join(sentKeys(*calls), "\n"); strings.Contains(typed, "EDIT-REQUEST") || strings.Contains(typed, "EDIT-RESPONSE") {
				t.Errorf("message text was typed in as a prompt: %q", typed)
			}
			queued := peekIDs(t, session, "edit")
			if !queued[req.ID] || !queued[resp.ID] {
				t.Errorf("edit's request and its result must both wait for `muxcode inbox`: %v", queued)
			}
		})
	}
}

// MUX-220 review must-fix, restated for MUX-262: an idle listenerless sender
// whose inbox holds only its own --track result is still woken — it has no
// poll, so without a wake it never learns the result arrived — by the fixed
// sentence, never the result's text or a count notice, and the result stays
// queued for its `muxcode inbox`. The MUX-009 response-only case (an
// uncorrelated response) still types nothing; see
// TestSendWakeUp_ResponsesNeverTypedAsPrompts.
func TestSendWakeUp_OwnResultOnlyTypesSentence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex-scrape", &CodexProvider{}, codexIdleReviewFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "mux220-notice-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)
			own := NewMessage("build", "test", "request", "test", "Run tests", "")
			if err := CreateTask(session, own, 600); err != nil {
				t.Fatal(err)
			}
			reply := NewMessage("test", "build", "response", "test", "All tests passed OWN-RESULT", own.ID)
			if err := SendNoCC(session, reply); err != nil {
				t.Fatal(err)
			}
			if err := tc.provider.SendWakeUp(session, "build", true); err != nil {
				t.Fatalf("SendWakeUp: %v", err)
			}
			assertWakeTyped(t, *calls, wakeSentence(tc.provider, session, "build"))
			typed := strings.Join(sentKeys(*calls), "\n")
			if strings.Contains(typed, "OWN-RESULT") || strings.Contains(typed, "--reply-to") {
				t.Errorf("the result's text or a reply instruction was typed: %q", typed)
			}
			if msgs := mustPeek(t, session, "build"); len(msgs) != 1 || msgs[0].ID != reply.ID {
				t.Errorf("build's inbox %+v, want its own result still queued", msgs)
			}
		})
	}
}

// MUX-220 Phase 3: cmd/send.go writes a request's task after Notify, so a fast
// reply can reach the wake before its task exists; the request Send already
// logged then decides, and the reply is kept. Negative controls: an id that was
// minted but never sent, a response's id, and another role's sent request are
// not build's.
func TestAnswersOwnDelegation_BeforeTaskWritten(t *testing.T) {
	useTempBusDir(t)
	session := testSession(t)
	send := func(m Message) string {
		t.Helper()
		if err := SendNoCC(session, m); err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	for _, tc := range []struct {
		name, replyTo string
		want          bool
	}{
		{"sent, task not yet written", send(NewMessage("build", "test", "request", "test", "go", "")), true},
		{"minted, never sent", NewMessage("build", "test", "request", "test", "go", "").ID, false},
		{"a response's id", send(NewMessage("build", "test", "response", "test", "done", "")), false},
		{"another role's request", send(NewMessage("review", "test", "request", "test", "go", "")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := NewMessage("test", "build", "response", "test", "done", tc.replyTo)
			if got := answersOwnDelegation(session, "build", reply); got != tc.want {
				t.Errorf("answersOwnDelegation(%s) = %v, want %v", tc.replyTo, got, tc.want)
			}
		})
	}
}

// MUX-220 Phase 2: MarkResponded drains an answered row only when it finds the
// request in the bus log; a row queued without one (AppendToInbox writes no
// log line) outlives its answer. Reproduced through the real MarkResponded:
// the row stays queued and responded. Neither listenerless wake leaves it for
// the agent — it is consumed with one wake-answered-dropped row — while an open
// request beside it stays queued and is the work the typed sentence points at
// (negative control, MUX-262).
func TestSendWakeUp_AnsweredRequestNotReinjected(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex-scrape", &CodexProvider{}, codexIdleReviewFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "mux220-answered-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)

			done := NewMessage("edit", "build", "request", "build", "Run the build ANSWERED-REQUEST", "")
			if err := AppendToInbox(session, "build", done); err != nil {
				t.Fatal(err)
			}
			if err := CreateDeliveryStatus(session, done); err != nil {
				t.Fatal(err)
			}
			MarkResponded(session, done.ID, "resp-1")
			queued := false
			for _, m := range mustPeek(t, session, "build") {
				queued = queued || m.ID == done.ID
			}
			if !queued || !IsResponded(session, done.ID) {
				t.Fatalf("reproduction: the answered row must survive MarkResponded (queued=%v responded=%v)", queued, IsResponded(session, done.ID))
			}
			open := NewMessage("edit", "build", "request", "build", "Run it again OPEN-REQUEST", "")
			if err := SendNoCC(session, open); err != nil {
				t.Fatal(err)
			}

			_ = tc.provider.SendWakeUp(session, "build", true)
			typed := strings.Join(sentKeys(*calls), "\n")
			if strings.Contains(typed, "ANSWERED-REQUEST") || strings.Contains(typed, "OPEN-REQUEST") {
				t.Errorf("message text was typed into the pane: %q", typed)
			}
			assertWakeTyped(t, *calls, wakeSentence(tc.provider, session, "build"))
			waiting := peekIDs(t, session, "build")
			if waiting[done.ID] {
				t.Error("the answered row was left queued for a later wake")
			}
			if !waiting[open.ID] {
				t.Error("the open request beside it must stay queued for the agent's own `muxcode inbox`")
			}
			if ds, _ := ReadReceipt(session, done.ID); ds.AckedAt != 0 {
				t.Error("a receipt was written for an answered row the agent never saw")
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "wake-answered-dropped"})
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "build: 1 answered request(s)") {
				t.Errorf("wake-answered-dropped rows = %+v, want one for build", rows)
			}
		})
	}
}

// MUX-220 review must-fix: a hosted role's delegation is its host's inbox's.
// docs's request and its reply both route to plan's inbox, so plan's wake
// keeps the reply, untyped, beside a dropped unrelated response. Negative
// control: a reply to docs correlated to a task another inbox (build) sent is
// not plan's and is dropped.
func TestSendWakeUp_KeepsHostedRoleDelegationReply(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex-scrape", &CodexProvider{}, codexIdleReviewFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "mux220-hosted-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)

			own := NewMessage("docs", "research", "request", "research", "Find references", "")
			foreign := NewMessage("build", "research", "request", "research", "Look this up", "")
			for _, m := range []Message{own, foreign} {
				if err := CreateTask(session, m, 600); err != nil {
					t.Fatal(err)
				}
			}
			reply := NewMessage("research", "docs", "response", "research", "Found three HOSTED-REPLY", own.ID)
			misrouted := NewMessage("research", "docs", "response", "research", "Not yours FOREIGN-REPLY", foreign.ID)
			stray := NewMessage("review", "docs", "response", "review", "LGTM STRAY-RESPONSE", "")
			for _, m := range []Message{reply, misrouted, stray} {
				if err := SendNoCC(session, m); err != nil {
					t.Fatal(err)
				}
			}
			if msgs := mustPeek(t, session, "plan"); len(msgs) != 3 {
				t.Fatalf("fixture: docs's mail must route to plan's inbox, got %+v", msgs)
			}

			_ = tc.provider.SendWakeUp(session, "plan", true)
			assertWakeTyped(t, *calls, wakeSentence(tc.provider, session, "plan"))
			typed := strings.Join(sentKeys(*calls), "\n")
			for _, text := range []string{"HOSTED-REPLY", "FOREIGN-REPLY", "STRAY-RESPONSE"} {
				if strings.Contains(typed, text) {
					t.Errorf("response %s was typed into plan's pane: %q", text, typed)
				}
			}
			queued := map[string]bool{}
			for _, m := range mustPeek(t, session, "plan") {
				queued[m.ID] = true
			}
			if !queued[reply.ID] {
				t.Error("the reply to docs's own request was consumed from plan's inbox")
			}
			if queued[misrouted.ID] || queued[stray.ID] {
				t.Errorf("a reply plan's inbox does not own was left queued: %v", queued)
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "wake-response-dropped"})
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "plan: 2 response(s)") || !strings.Contains(rows[0].Detail, "1 kept") {
				t.Errorf("wake-response-dropped rows = %+v, want one dropping 2 and keeping 1", rows)
			}
		})
	}
}

// MUX-220: a reply to a request build itself sent survives the wake, untyped,
// for build's own poll, while an uncorrelated response in the same batch is
// still consumed and logged (negative control) and the open request stays
// queued behind the fixed sentence (MUX-262: no text of any of them is typed).
// Consuming the reply had left build's --wait to degrade to a task never
// answered. A second wake neither types the kept reply nor logs it again.
func TestSendWakeUp_KeepsReplyToOwnDelegation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex-scrape", &CodexProvider{}, codexIdleReviewFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "mux220-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)

			own := NewMessage("build", "test", "request", "test", "Run tests", "")
			if err := CreateTask(session, own, 600); err != nil {
				t.Fatal(err)
			}
			open := NewMessage("edit", "build", "request", "build", "Run the build OPEN-REQUEST", "")
			reply := NewMessage("test", "build", "response", "test", "All tests passed OWN-REPLY", own.ID)
			stray := NewMessage("review", "build", "response", "review", "LGTM STRAY-RESPONSE", "")
			for _, m := range []Message{open, reply, stray} {
				if err := SendNoCC(session, m); err != nil {
					t.Fatal(err)
				}
			}

			_ = tc.provider.SendWakeUp(session, "build", true)
			assertWakeTyped(t, *calls, wakeSentence(tc.provider, session, "build"))
			typed := strings.Join(sentKeys(*calls), "\n")
			for _, text := range []string{"OPEN-REQUEST", "OWN-REPLY", "STRAY-RESPONSE"} {
				if strings.Contains(typed, text) {
					t.Errorf("message text %s was typed into the pane: %q", text, typed)
				}
			}
			var kept, strayQueued, openQueued bool
			for _, m := range mustPeek(t, session, "build") {
				kept = kept || (m.ID == reply.ID && m.ReplyTo == own.ID)
				strayQueued = strayQueued || m.ID == stray.ID
				openQueued = openQueued || m.ID == open.ID
			}
			if !openQueued {
				t.Error("the open request was consumed by the wake instead of waiting for the agent's own `muxcode inbox`")
			}
			if !kept {
				t.Error("the reply to build's own request was consumed before its poll could find it")
			}
			if strayQueued {
				t.Error("the uncorrelated response was left queued")
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "wake-response-dropped"})
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "build: 1 response(s)") ||
				!strings.Contains(rows[0].Detail, "1 kept") || !strings.Contains(rows[0].Detail, "review>review") ||
				strings.Contains(rows[0].Detail, "test>test") {
				t.Errorf("wake-response-dropped rows = %+v, want one dropping review>review and counting 1 kept", rows)
			}

			*calls = nil
			_ = tc.provider.SendWakeUp(session, "build", true)
			if typed := strings.Join(sentKeys(*calls), "\n"); strings.Contains(typed, "OWN-REPLY") {
				t.Errorf("a later wake typed the kept reply: %q", typed)
			}
			if rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "wake-response-dropped"}); len(rows) != 1 {
				t.Errorf("a later wake logged the kept reply as dropped: %+v", rows)
			}
		})
	}
}
