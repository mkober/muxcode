package bus

import (
	"strings"
	"time"
)

// Dropped-Enter recovery for non-hook TUIs (OpenCode, scrape-road Codex).
//
// A wake-up injected via tmux send-keys can silently fail to submit: send-keys
// returns no error, but the TUI drops the Enter and the sentence parks unsent in
// the composer. verifyInjectionLanded re-checks the composer and re-sends a
// guarded Enter. Since MUX-262 these roads type only a wake sentence and the
// agent consumes its inbox with `muxcode inbox`, so nothing here consumes or
// writes a receipt.

const (
	// injectVerifyRetries bounds the confirm loop so a genuinely stuck pane
	// (agent mid-render, composer never clears) can never spin forever — after
	// the last attempt we leave the inbox for the daemon's next cycle.
	injectVerifyRetries = 3
	// injectComposerProbeLines is how many bottom lines to capture. The composer
	// input box sits just above the status footer, so a shallow tail captures it
	// while excluding the injected text's echo higher up in the conversation.
	injectComposerProbeLines = 10
	// injectNeedleLen is the rune length of the distinctive tail slice of the
	// injected prompt used to detect it still parked. The tail (not the head) is
	// used because a long prompt wraps and only its final characters sit on the
	// composer's last visible input line.
	injectNeedleLen = 24
)

// injectVerifyDelay is the settle time before each pane re-capture, giving the
// TUI time to process the Enter and clear the composer. A var (not a const) so
// tests can zero it to avoid real sleeps.
var injectVerifyDelay = 250 * time.Millisecond

// injectionNeedle returns a distinctive slice of an injected prompt used to
// detect whether it is still parked in the composer. It uses the TAIL of the
// prompt: a long prompt wraps in the composer and only its final characters sit
// on the last visible input line. Returns "" when the prompt is too short to
// yield a reliable needle — the caller then treats the inject as unverifiable
// and preserves the old drain, so short prompts are never worse than before.
func injectionNeedle(prompt string) string {
	p := strings.TrimSpace(prompt)
	r := []rune(p)
	if len(r) < injectNeedleLen {
		return "" // too short to match reliably
	}
	return strings.TrimSpace(string(r[len(r)-injectNeedleLen:]))
}

// composerHoldsText reports whether needle still appears in captured composer
// content — i.e. the injected prompt is still parked (its Enter was dropped).
// content is a shallow bottom-of-pane capture (the composer box + footer), so a
// present needle means unsubmitted text. Pure, for testability.
func composerHoldsText(content, needle string) bool {
	if needle == "" {
		return false
	}
	return strings.Contains(content, needle)
}

// injectOutcome is the result of verifying whether an injected wake-up submitted.
type injectOutcome int

const (
	injectSubmitted injectOutcome = iota // confirmed: composer no longer holds the text
	injectParked                         // confirmed dropped: text still parked after retries
	injectUnknown                        // could not verify (no needle / pane capture failed)
)

// verifyInjectionLanded confirms an injected wake-up actually submitted in a
// non-hook TUI. It re-captures the composer; if the injected text is still
// parked it re-sends Enter (recovering the dropped keystroke) and retries, up to
// injectVerifyRetries. Returns injectSubmitted once the composer clears,
// injectParked if it never clears, or injectUnknown when it cannot tell (empty
// needle, or every pane capture failed) — the caller treats unknown like the
// old behavior so a capture failure is never worse than before.
//
// A non-nil enterGuard runs on every captured attempt, ahead of both verdicts;
// its error reports injectParked, so the message stays queued and no Enter is
// sent. Codex passes one because its prompts can arrive after the text. Ahead
// of the re-sent Enter it stops a "recovery" that would choose "Update now".
// Ahead of the submitted verdict it stops a false delivery: a prompt drawn over
// the composer hides the needle too, and consuming then would lose a message
// whose Enter may have gone to the prompt rather than the agent.
func verifyInjectionLanded(target, needle string, enterGuard func() error) injectOutcome {
	if needle == "" {
		return injectUnknown
	}
	captured := false
	for attempt := 0; attempt < injectVerifyRetries; attempt++ {
		time.Sleep(injectVerifyDelay)
		content, err := TmuxCapturePaneLines(target, injectComposerProbeLines)
		if err != nil {
			continue // transient capture failure — try again
		}
		captured = true
		if enterGuard != nil && enterGuard() != nil {
			return injectParked
		}
		if !composerHoldsText(content, needle) {
			return injectSubmitted
		}
		_ = TmuxRun("send-keys", "-t", target, "Enter")
	}
	if !captured {
		return injectUnknown
	}
	return injectParked
}
