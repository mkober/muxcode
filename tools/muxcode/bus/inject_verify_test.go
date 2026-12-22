package bus

import (
	"fmt"
	"strings"
	"testing"
)

// injectMock programs a sequence of pane-capture results and counts the Enter
// re-sends (tmuxRunner calls) the verify loop issues. captures are returned in
// order, one per capture-pane call; captErr (parallel) forces a capture error;
// sendKeys records every TmuxRun call (the Enter re-sends).
type injectMock struct {
	captures []string
	captErr  []bool
	capIdx   int
	sendKeys [][]string
}

func setupInjectMock(t *testing.T, m *injectMock) {
	t.Helper()
	origOut := tmuxOutputRunner
	origRun := tmuxRunner
	origDelay := injectVerifyDelay
	injectVerifyDelay = 0 // no real sleeps in tests
	tmuxOutputRunner = func(args ...string) (string, error) {
		if len(args) > 0 && args[0] == "list-windows" {
			return "edit\nreview", nil // the review pane these tests inject into, read by Send's consumer check (MUX-145)
		}
		i := m.capIdx
		m.capIdx++
		if i < len(m.captErr) && m.captErr[i] {
			return "", fmt.Errorf("capture failed")
		}
		if i < len(m.captures) {
			return m.captures[i], nil
		}
		return "", nil
	}
	tmuxRunner = func(args ...string) error {
		m.sendKeys = append(m.sendKeys, args)
		return nil
	}
	t.Cleanup(func() {
		tmuxOutputRunner = origOut
		tmuxRunner = origRun
		injectVerifyDelay = origDelay
	})
}

func TestInjectionNeedle(t *testing.T) {
	if n := injectionNeedle("hi"); n != "" {
		t.Errorf("short prompt needle = %q, want empty", n)
	}
	prompt := "IMPORTANT: run the reply then do the actual review work right now"
	n := injectionNeedle(prompt)
	if n == "" {
		t.Fatal("long prompt yielded empty needle")
	}
	if len([]rune(n)) > injectNeedleLen {
		t.Errorf("needle rune len = %d, want <= %d", len([]rune(n)), injectNeedleLen)
	}
	if !strings.HasSuffix(strings.TrimSpace(prompt), n) {
		t.Errorf("needle %q must be the tail of the prompt", n)
	}
}

func TestComposerHoldsText(t *testing.T) {
	if !composerHoldsText("... the review work right now\n│ footer", "the review work right now") {
		t.Error("should detect parked needle in composer capture")
	}
	if composerHoldsText("│    │\n footer only", "the review work right now") {
		t.Error("should not detect an absent needle")
	}
	if composerHoldsText("anything at all", "") {
		t.Error("empty needle must never match")
	}
}

func TestVerifyInjectionLanded_Submitted(t *testing.T) {
	m := &injectMock{captures: []string{"│   │\n footer"}} // composer empty -> submitted
	setupInjectMock(t, m)
	if got := verifyInjectionLanded("s:review", "needle-xyz", nil); got != injectSubmitted {
		t.Errorf("outcome = %v, want injectSubmitted", got)
	}
	if len(m.sendKeys) != 0 {
		t.Errorf("first-try submit must not re-send Enter, got %d", len(m.sendKeys))
	}
}

func TestVerifyInjectionLanded_ParkedThenSubmitted(t *testing.T) {
	m := &injectMock{captures: []string{
		"parked: needle-xyz still in composer", // attempt 0: parked -> re-send Enter
		"│   │\n footer",                       // attempt 1: cleared -> submitted
	}}
	setupInjectMock(t, m)
	if got := verifyInjectionLanded("s:review", "needle-xyz", nil); got != injectSubmitted {
		t.Errorf("outcome = %v, want injectSubmitted", got)
	}
	if len(m.sendKeys) != 1 {
		t.Errorf("expected exactly 1 Enter re-send, got %d", len(m.sendKeys))
	}
}

func TestVerifyInjectionLanded_Parked(t *testing.T) {
	m := &injectMock{captures: []string{"needle-xyz", "needle-xyz", "needle-xyz"}}
	setupInjectMock(t, m)
	if got := verifyInjectionLanded("s:review", "needle-xyz", nil); got != injectParked {
		t.Errorf("outcome = %v, want injectParked", got)
	}
	if len(m.sendKeys) != injectVerifyRetries {
		t.Errorf("expected %d Enter re-sends, got %d", injectVerifyRetries, len(m.sendKeys))
	}
}

// The parked case above re-sends Enter on every attempt; a refusing guard must
// withhold every one of them and report parked.
func TestVerifyInjectionLanded_GuardWithholdsEnter(t *testing.T) {
	m := &injectMock{captures: []string{"needle-xyz", "needle-xyz", "needle-xyz"}}
	setupInjectMock(t, m)
	refuse := func() error { return ErrInjectionSkipped }
	if got := verifyInjectionLanded("s:review", "needle-xyz", refuse); got != injectParked {
		t.Errorf("outcome = %v, want injectParked", got)
	}
	if len(m.sendKeys) != 0 {
		t.Errorf("a refusing guard must withhold Enter, sent %d", len(m.sendKeys))
	}
}

// A prompt drawn over the composer hides the needle as surely as a submit
// does; a refusing guard must keep that from reading as delivered. The passing
// guard is the control: a cleared composer is still a submit.
func TestVerifyInjectionLanded_GuardVetoesHiddenNeedle(t *testing.T) {
	for _, c := range []struct {
		name  string
		guard error
		want  injectOutcome
	}{
		{"guard refuses", ErrInjectionSkipped, injectParked},
		{"guard passes", nil, injectSubmitted},
	} {
		m := &injectMock{captures: []string{"│   │\n footer"}}
		setupInjectMock(t, m)
		guard := func() error { return c.guard }
		if got := verifyInjectionLanded("s:review", "needle-xyz", guard); got != c.want {
			t.Errorf("%s: outcome = %v, want %v", c.name, got, c.want)
		}
		if len(m.sendKeys) != 0 {
			t.Errorf("%s: no Enter may be sent, got %d", c.name, len(m.sendKeys))
		}
	}
}

func TestVerifyInjectionLanded_CaptureFails(t *testing.T) {
	m := &injectMock{captErr: []bool{true, true, true}}
	setupInjectMock(t, m)
	if got := verifyInjectionLanded("s:review", "needle-xyz", nil); got != injectUnknown {
		t.Errorf("outcome = %v, want injectUnknown (unverifiable)", got)
	}
}

func TestVerifyInjectionLanded_EmptyNeedle(t *testing.T) {
	m := &injectMock{}
	setupInjectMock(t, m)
	if got := verifyInjectionLanded("s:review", "", nil); got != injectUnknown {
		t.Errorf("outcome = %v, want injectUnknown", got)
	}
	if m.capIdx != 0 {
		t.Errorf("empty needle must not capture the pane, captured %d times", m.capIdx)
	}
}

// enterCalls counts the Enter keys the mocked tmux received.
func enterCalls(m *injectMock) int {
	n := 0
	for _, c := range m.sendKeys {
		if len(c) > 0 && c[0] == "send-keys" && c[len(c)-1] == "Enter" {
			n++
		}
	}
	return n
}

// MUX-262, replacing the confirm-and-consume pair this file held: the wake
// roads consume nothing and write no receipt on any outcome, because the agent
// reads and receipts its messages with its own `muxcode inbox`. A sentence that
// left the composer is one Enter, no receipt and no unconfirmed row; one parked
// to the end re-sends Enter up to the bound, logs wake-unconfirmed once, and
// either way the request stays queued — a parked wake loses nothing.
func TestTypeInboxPointer_NeverConsumesAndLogsAnUnlandedWake(t *testing.T) {
	needle := injectionNeedle(InboxPointerSentence)
	for _, c := range []struct {
		name        string
		captures    []string
		wantEnters  int
		wantUnconf  int
		description string
	}{
		{"submitted", []string{"│  │\n footer"}, 1, 0, "the composer cleared on the first look"},
		{"parked", []string{needle, needle, needle}, 1 + injectVerifyRetries, 1, "the composer never cleared"},
	} {
		t.Run(c.name, func(t *testing.T) {
			useTempBusDir(t)
			t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
			session := testSession(t)
			m := &injectMock{captures: c.captures}
			setupInjectMock(t, m)
			msg := NewMessage("edit", "review", "request", "review", "review it", "")
			if err := Send(session, msg); err != nil {
				t.Fatalf("Send: %v", err)
			}
			m.capIdx, m.sendKeys = 0, nil

			if err := typeInboxPointer(session, "s:review", "review", InboxPointerSentence, func() error { return nil }); err != nil {
				t.Fatalf("typeInboxPointer: %v", err)
			}

			if got := enterCalls(m); got != c.wantEnters {
				t.Errorf("Enter sent %d times, want %d (%s)", got, c.wantEnters, c.description)
			}
			if rows, _ := Peek(session, "review"); len(rows) != 1 || rows[0].ID != msg.ID {
				t.Errorf("the request must stay queued for the agent's own read, inbox %+v", rows)
			}
			if _, acked := ReadReceipt(session, msg.ID); acked {
				t.Error("the wake wrote a receipt for a request the agent has not read")
			}
			if n := countLifecycleEvents(t, session, "wake-unconfirmed"); n != c.wantUnconf {
				t.Errorf("wake-unconfirmed rows = %d, want %d", n, c.wantUnconf)
			}
		})
	}
}
