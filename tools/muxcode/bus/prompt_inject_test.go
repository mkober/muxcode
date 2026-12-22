package bus

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// captureTmux records every tmux call's argv and presents a resting agent pane.
func captureTmux(t *testing.T) *[][]string {
	t.Helper()
	return captureTmuxWithPane(t, "  no messages\n\n❯\n")
}

// captureTmuxWithPane records send-keys argv and answers the injection guard's
// capture with `pane`. Every inject road captures before typing, so a fixture
// that cannot be captured refuses rather than injecting — the pane has to look
// like an agent, never a bare shell. Calls other than capture-pane fall through
// to the real runner so pane resolution keeps its existing behaviour.
func captureTmuxWithPane(t *testing.T, pane string) *[][]string {
	t.Helper()
	var calls [][]string
	origRun, origOut := tmuxRunner, tmuxOutputRunner
	tmuxRunner = func(args ...string) error {
		calls = append(calls, args)
		return nil
	}
	tmuxOutputRunner = func(args ...string) (string, error) {
		if len(args) > 0 && args[0] == "capture-pane" {
			return pane, nil
		}
		if strings.Contains(strings.Join(args, " "), "pane_current_command") {
			return "", nil // the foreground probe (MUX-262) reads no shell, never a real tmux
		}
		return origOut(args...)
	}
	t.Cleanup(func() { tmuxRunner, tmuxOutputRunner = origRun, origOut })
	return &calls
}

// The guard exists because a window keeps its agent tag after the agent dies.
// Both controls assert ZERO send-keys: a refusal that still typed would be the
// defect wearing a passing test.
func TestInjectPromptText_RefusesDeadShellPane(t *testing.T) {
	SetBusDirBase(t.TempDir())
	defer ResetBusDirBase()
	calls := captureTmuxWithPane(t, "❯ muxcode inbox\n  no messages\n\nroot@host:/repo#\n")

	if _, err := InjectPromptText("s", "edit", "deploy to prod"); err == nil {
		t.Fatal("expected a refusal for a pane resting at a root shell prompt")
	}
	for _, c := range *calls {
		if len(c) > 0 && c[0] == "send-keys" {
			t.Fatalf("refused injection still sent keys: %v", c)
		}
	}
}

func TestInjectPromptText_RefusesUncapturablePane(t *testing.T) {
	SetBusDirBase(t.TempDir())
	defer ResetBusDirBase()
	var calls [][]string
	origRun, origOut := tmuxRunner, tmuxOutputRunner
	tmuxRunner = func(args ...string) error { calls = append(calls, args); return nil }
	tmuxOutputRunner = func(args ...string) (string, error) {
		if len(args) > 0 && args[0] == "capture-pane" {
			return "", fmt.Errorf("no such pane")
		}
		return origOut(args...)
	}
	t.Cleanup(func() { tmuxRunner, tmuxOutputRunner = origRun, origOut })

	if _, err := InjectPromptText("s", "edit", "deploy to prod"); err == nil {
		t.Fatal("expected a refusal when the pane cannot be captured")
	}
	for _, c := range calls {
		if len(c) > 0 && c[0] == "send-keys" {
			t.Fatalf("refused injection still sent keys: %v", c)
		}
	}
}

// MUX-262: a pane whose foreground process is a shell is refused whatever its
// screen shows — here a composer the agent drew before it exited — before any
// key, and when the shell takes the pane mid-sequence the next key is withheld
// and the typed line erased. Control: the same pane with the agent in the
// foreground is typed into and submitted.
//
// muxcode:control
func TestInjectPromptText_RefusesShellForeground(t *testing.T) {
	SetBusDirBase(t.TempDir())
	defer ResetBusDirBase()
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	t.Setenv("SHELL", "/bin/bash")
	const composer = "❯ \n  ⏵⏵ bypass permissions on (shift+tab to cycle)"

	calls := stubPaneAndForeground(t, composer, "bash")
	if _, err := InjectPromptText("s", "edit", "deploy to prod"); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a shell foreground must refuse with ErrInjectionSkipped, got %v", err)
	}
	for _, k := range sentKeys(*calls) {
		if strings.HasSuffix(k, " Escape") || strings.Contains(k, " -l ") || strings.HasSuffix(k, " Enter") {
			t.Errorf("no key may reach a shell, sent %q", k)
		}
	}

	calls = stubPaneAndForeground(t, composer, "claude", "claude", "bash") // before the first key, after the preamble, before the Enter
	if _, err := InjectPromptText("s", "edit", "deploy to prod"); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a shell taking the pane before the Enter must refuse, got %v", err)
	}
	typed := false
	for _, k := range sentKeys(*calls) {
		typed = typed || strings.Contains(k, " -l -- deploy to prod") // sentKeys expands the pointer
		if strings.HasSuffix(k, " Enter") {
			t.Errorf("Enter reached a shell: %q", k)
		}
	}
	if !typed {
		t.Error("fixture: the text was never typed, so the Enter refusal proves nothing")
	}

	calls = stubPaneAndForeground(t, composer, "claude")
	if _, err := InjectPromptText("s", "edit", "deploy to prod"); err != nil {
		t.Fatalf("an agent in the foreground must be typed into, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) == 0 || !strings.HasSuffix(keys[len(keys)-1], " Enter") {
		t.Errorf("expected the prompt submitted, sent %v", keys)
	}
}

// TestInjectPromptText_DashLeadingIntact pins the MUX-104 regression
// shape on the inject path: a dash-leading prompt must go through the
// `-l --` literal form (a bare or -l-only send-keys rejects it as an
// invalid flag), and Enter must arrive as its own separate call — text
// and Enter in one write is the dropped-Enter pitfall.
func TestInjectPromptText_DashLeadingIntact(t *testing.T) {
	SetBusDirBase(t.TempDir()) // no mode state → role falls back to the window
	defer ResetBusDirBase()
	calls := captureTmux(t)
	text := "- fix the flaky test, then rerun"

	role, err := InjectPromptText("s", "edit", text)
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if role != "edit" {
		t.Errorf("role = %q, want edit (no mode state)", role)
	}

	var literal, enter []string
	for _, c := range *calls {
		if len(c) > 0 && c[0] == "send-keys" {
			switch {
			case argvContains(c, "-l"):
				literal = c
			case c[len(c)-1] == "Enter":
				enter = c
			}
		}
	}
	if literal == nil {
		t.Fatal("no literal send-keys call captured")
	}
	if !argvContains(literal, "--") {
		t.Errorf("literal call must use -- (MUX-104): %v", literal)
	}
	if got := expandPointer(literal[len(literal)-1]); got != text {
		t.Errorf("the prompt must arrive intact by reference, got %q", got)
	}
	if !argvContains(literal, "s:edit.1") {
		t.Errorf("literal call must target the window's agent pane: %v", literal)
	}
	if enter == nil {
		t.Error("Enter must be sent as its own call, never with the text")
	}
}

// TestInjectPromptText_ModeCycledWindowReportsActiveAgent pins the
// active-agent rule: with the edit window cycled to its second mode, the
// text is reported as delivered to that agent — and the pane target
// stays the HOST window's pane 1, because mode cycling swaps panes (the
// active agent is on screen there; the hold window holds the parked one).
func TestInjectPromptText_ModeCycledWindowReportsActiveAgent(t *testing.T) {
	SetBusDirBase(t.TempDir())
	defer ResetBusDirBase()
	session := "test-inject-mode"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	state := DefaultModeCycleState()
	state.Current = 1 // cycled: the auto agent is on screen in the edit window
	if err := WriteModeCycleState(session, state); err != nil {
		t.Fatalf("WriteModeCycleState: %v", err)
	}

	calls := captureTmux(t)
	role, err := InjectPromptText(session, "edit", "summarize the last build")
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if role != "auto" {
		t.Errorf("role = %q, want the ACTIVE agent auto, not the default edit", role)
	}
	for _, c := range *calls {
		for _, a := range c {
			if strings.Contains(a, ":auto.") {
				t.Errorf("target must stay the host window's pane (swap semantics), got %v", c)
			}
		}
	}
}

func TestInjectPromptText_EmptyRefused(t *testing.T) {
	calls := captureTmux(t)
	if _, err := InjectPromptText("s", "edit", ""); err == nil {
		t.Error("empty text must be refused")
	}
	if len(*calls) != 0 {
		t.Errorf("nothing may be sent for empty text: %v", *calls)
	}
}

// argvContains reports whether an argv slice carries an exact argument.
func argvContains(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}
