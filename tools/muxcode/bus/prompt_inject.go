package bus

import (
	"fmt"
	"time"
)

// injectEnterDelay separates the literal text write from the Enter
// keystroke: both in one pty write is the documented dropped-Enter
// pitfall — the text lands in the composer and never submits.
const injectEnterDelay = 150 * time.Millisecond

// InjectPromptText delivers text typed in the Prompt surface to the
// window's ACTIVE main agent (MUX-109 Phase 6). Mode cycling swaps
// panes, so the active agent always sits in the host window's agent
// pane — resolved by identity (MUX-117) — and ActiveModeRole names who
// is actually there (a window cycled to another mode must not have the
// text land as if the default role were on screen).
//
// Pane identity is not liveness, so the capture guard runs before the first
// keystroke: a window keeps its agent tag after the agent exits, and this
// road typed straight into whatever was there until 2026-09-11 — a prompt
// written for an agent then ran as a shell command. Delivery is
// captureInjectionTarget (refusing a shell or an unreadable pane) →
// TmuxDismissOverlay (Escape + absorber, so the payload's first character
// is not fused into a Meta chord — MUX-163) → TmuxSendLiteral (-l --, the
// MUX-104-safe form, so a dash-leading prompt arrives intact) → delay →
// separate Enter, with paneStillAgent before each step (MUX-262). The prompt
// itself is never typed: it is stored and a fixed pointer to it is typed
// (promptPointer); a prompt that cannot be stored losslessly is an error, and
// nothing reaches the pane. Returns the role that received the text.
func InjectPromptText(session, window, text string) (string, error) {
	if text == "" {
		return "", fmt.Errorf("nothing to inject")
	}
	role := window
	if active, err := ActiveModeRole(session, window); err == nil && active != "" {
		role = active
	}
	target, err := ResolvePane(session, window, PaneTagAgent)
	if err != nil {
		return role, fmt.Errorf("resolving agent pane for %s: %w", window, err)
	}
	if _, err := captureInjectionTarget(session, target, role); err != nil {
		return role, err
	}
	if err := paneStillAgent(session, target, role, "before first key"); err != nil {
		return role, err
	}
	pointer, err := promptPointer(session, role, text)
	if err != nil {
		return role, fmt.Errorf("injecting into %s: %w", target, err)
	}
	if err := TmuxDismissOverlay(target); err != nil {
		return role, fmt.Errorf("injecting into %s: %w", target, err)
	}
	if err := paneStillAgent(session, target, role, "after preamble"); err != nil {
		return role, err
	}
	if err := TmuxSendLiteral(target, pointer); err != nil {
		return role, fmt.Errorf("injecting into %s: %w", target, err)
	}
	time.Sleep(injectEnterDelay)
	if err := paneStillAgent(session, target, role, "before Enter"); err != nil {
		return role, err
	}
	if err := TmuxSendEnter(target); err != nil {
		return role, fmt.Errorf("submitting into %s: %w", target, err)
	}
	return role, nil
}
