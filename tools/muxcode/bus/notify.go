package bus

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// IsHarnessActive returns true if a local LLM harness is running for the given role.
// It reads the harness PID marker file and validates the process is alive.
// Stale markers (dead PIDs) are cleaned up automatically.
func IsHarnessActive(session, role string) bool {
	path := HarnessMarkerPath(session, role)
	data, err := os.ReadFile(path)
	if err != nil {
		return false // common case: no marker file
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [harness] invalid PID in %s: %q — removing\n", path, strings.TrimSpace(string(data)))
		_ = os.Remove(path)
		return false
	}
	if !CheckProcAlive(pid) {
		fmt.Fprintf(os.Stderr, "  [harness] stale PID %d in %s — removing\n", pid, path)
		_ = os.Remove(path)
		return false
	}
	return true
}

// notifiedIDsPath returns the path to the message-level notification tracker.
// Contains newline-delimited message IDs that the agent has been notified about.
// Replaces the old size-based notified-{role}.size marker.
func notifiedIDsPath(session, role string) string {
	return filepath.Join(BusDir(session), "notified-"+role+".ids")
}

// NotifiedIDsPath is the exported version of notifiedIDsPath, for use in
// daemon tests that need to verify marker file state.
func NotifiedIDsPath(session, role string) string {
	return notifiedIDsPath(session, role)
}

// readNotifiedIDs loads the set of message IDs already notified from the IDs file.
func readNotifiedIDs(session, role string) map[string]bool {
	data, err := os.ReadFile(notifiedIDsPath(session, role))
	if err != nil {
		return make(map[string]bool)
	}
	ids := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		id := strings.TrimSpace(line)
		if id != "" {
			ids[id] = true
		}
	}
	return ids
}

// writeNotifiedIDs persists the notified set to the IDs file.
func writeNotifiedIDs(session, role string, ids map[string]bool) {
	var lines []string
	for id := range ids {
		lines = append(lines, id)
	}
	_ = os.WriteFile(notifiedIDsPath(session, role),
		[]byte(strings.Join(lines, "\n")+"\n"), 0644)
}

// addNotifiedIDs appends new IDs to the notified set.
func addNotifiedIDs(session, role string, newIDs []string) {
	existing := readNotifiedIDs(session, role)
	for _, id := range newIDs {
		existing[id] = true
	}
	writeNotifiedIDs(session, role, existing)
}

// AddNotifiedIDs is the exported version of addNotifiedIDs, for use in the
// daemon when marking messages as notified after combined delivery.
func AddNotifiedIDs(session, role string, newIDs []string) {
	addNotifiedIDs(session, role, newIDs)
}

// clearNotifiedIDs removes the IDs file (agent consumed inbox — clean slate).
func clearNotifiedIDs(session, role string) {
	_ = os.Remove(notifiedIDsPath(session, role))
	// Also remove legacy size-based marker if it exists (migration)
	_ = os.Remove(filepath.Join(BusDir(session), "notified-"+role+".size"))
}

// UnnotifiedMessages returns inbox messages whose IDs are NOT in the notified set.
// These are messages the agent has not been told about yet.
func UnnotifiedMessages(session, role string) []Message {
	msgs, _ := Peek(session, role)
	notified := readNotifiedIDs(session, role)
	var unnotified []Message
	for _, m := range msgs {
		// Skip accidental self-addressed messages — delivering them would wake
		// the sender about its own message, looping every idle cycle. The
		// startup self-send is exempt (see isLoopingSelfSend) so launch-time
		// context restoration still wakes the agent.
		if isLoopingSelfSend(m) {
			continue
		}
		if !notified[m.ID] {
			unnotified = append(unnotified, m)
		}
	}
	return unnotified
}

// notifyMaxSubjects is the largest inbox size for which the combined
// notification enumerates per-message subjects. Above this, the wake-up is a
// short fixed string so a large inbox can't produce a blob that, on a dropped
// Enter, parks in the composer and wraps past the idle-detection window — the
// root of the re-wake token-churn loop.
const notifyMaxSubjects = 3

// notifyMaxLen hard-caps the enumerated (<= notifyMaxSubjects) form so even a
// few long payloads stay short enough never to wrap the idle-detection capture.
const notifyMaxLen = 200

// truncRunes truncates s to at most max runes (not bytes), appending "..." when
// truncated — so multibyte glyphs common in payloads (✓ → ⏱) are never split
// into invalid UTF-8.
func truncRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

// BuildCombinedNotification produces a single-line notification string from
// unnotified messages. For a single message, shows sender, type:action, and
// payload preview. For a small handful, combines compact per-message summaries
// so the agent can triage inline. For many messages it degrades to a short,
// fixed wake-up (no subject concatenation) that is bounded in length.
//
// Every form is shell-inert (MUX-262): each message-derived field passes
// through shellInert and the fixed text uses only its allowed characters, so
// text that lands in a shell rather than a composer is one command named "New"
// or "You" that does not exist. The forms are
//
//	New message from <from>, <type>:<action>: <payload, 80 runes>
//	You have N new messages: <from>/<action>: <payload, 50 runes> - <from>/<action>: …
//	You have N new messages. Run: muxcode inbox
func BuildCombinedNotification(msgs []Message) string {
	if len(msgs) == 0 {
		return "You have new messages"
	}
	if len(msgs) == 1 {
		m := msgs[0]
		return fmt.Sprintf("New message from %s, %s:%s: %s",
			shellInert(m.From), shellInert(m.Type), shellInert(m.Action), truncRunes(shellInert(m.Payload), 80))
	}

	// Many messages — short fixed wake-up. Enumerating every subject produces a
	// large blob; a dropped Enter then parks it in the composer where long
	// wrapped text reads as "active", driving the re-wake loop. Keep it tiny.
	if len(msgs) > notifyMaxSubjects {
		return fmt.Sprintf("You have %d new messages. Run: muxcode inbox", len(msgs))
	}

	// A handful of messages — enumerate compact subjects, hard-capped in length.
	var parts []string
	totalLen := 0
	shown := 0
	for _, m := range msgs {
		part := fmt.Sprintf("%s/%s: %s", shellInert(m.From), shellInert(m.Action), truncRunes(shellInert(m.Payload), 50))
		if totalLen+len(part) > notifyMaxLen && shown > 0 {
			// Cap reached — show "and N more"
			remaining := len(msgs) - shown
			parts = append(parts, fmt.Sprintf("and %d more", remaining))
			break
		}
		parts = append(parts, part)
		totalLen += len(part) + 3 // " - " separator
		shown++
	}
	return fmt.Sprintf("You have %d new messages: %s", len(msgs), strings.Join(parts, " - "))
}

// Non-hook providers (OpenCode/Codex) cannot run `muxcode inbox`, so their
// wake-up IS the delivery: every pending payload is concatenated into a single
// tmux send-keys argument. Unbounded, that argv grows with the inbox until the
// exec fails outright ("command too long") — and because the inbox is only
// consumed after a *confirmed* inject, a failed send leaves every message
// pending, so the next cycle rebuilds the same oversized argv and fails
// identically. That is a closed loop with no exit: one agent accumulated 239
// advisory messages and became permanently undeliverable.
//
// Bounding the BATCH rather than truncating the string is what makes it
// converge. Each cycle delivers and consumes a prefix, so a backlog drains
// monotonically across cycles instead of being silently discarded — the
// "so none are dropped" intent of the original concatenation, actually achieved.
const (
	wakeUpMaxMessages = 10
	wakeUpMaxBytes    = 4000
)

// BoundWakeUpBatch returns the leading run of msgs that fits within a single
// wake-up injection. The remainder stays in the inbox for the next cycle.
//
// The first message is always included, even when it alone exceeds the byte
// budget: a single oversized payload must still make progress, or it wedges the
// queue behind it forever — the exact failure this bound exists to prevent.
func BoundWakeUpBatch(msgs []Message) []Message {
	total := 0
	for i, m := range msgs {
		if i > 0 && (i >= wakeUpMaxMessages || total+len(m.Payload) > wakeUpMaxBytes) {
			return msgs[:i]
		}
		total += len(m.Payload)
	}
	return msgs
}

// ownWakeUpPatterns match every string BuildCombinedNotification can produce:
// the single-message form, and the "You have ..." family (empty, hard-capped,
// and enumerated — the last wraps its "from/action: ..." subjects in the same
// prefix). Keep these in lockstep with BuildCombinedNotification: a wake-up
// shape no pattern here matches is one that can deadlock a focused pane. The
// bracketed single form predates MUX-262 and stays recognised, so residue
// parked by a daemon running the older binary is still cleared.
var ownWakeUpPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^New message from \S+, \S+:\S+: `),
	regexp.MustCompile(`^New message from \S+ \[`),
	regexp.MustCompile(`^You have (\d+ )?new messages?`),
}

// IsOwnWakeUpText reports whether text parked at a composer prompt is a wake-up
// string WE injected — BuildCombinedNotification output whose Enter was dropped
// — rather than something a human typed.
//
// Why authorship matters: the only thing separating "the user is mid-typing"
// from "our own dropped-Enter residue" was window focus, which cannot see who
// wrote the text. When our own injection parks under a focused window, the
// clear is held pending a submit from a user who will never press Enter —
// they did not write it — so delivery deadlocks until someone runs
// `muxcode deliver --force` by hand. We know exactly what we inject, so
// recognise it rather than inferring authorship from window state.
//
// Conservative by construction: only shapes BuildCombinedNotification can emit
// match, and the patterns are anchored. Anything unrecognised — including a
// user who happens to be typing — is left untouched, because clearing a
// human's unsent text is by far the worse failure.
func IsOwnWakeUpText(s string) bool {
	s = strings.TrimSpace(s)
	for _, re := range ownWakeUpPatterns {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// notifyRetryInterval is the maximum time before re-notifying an agent whose
// inbox still has unnotified messages. Handles the case where a previous
// send-keys injection was missed (e.g., Claude Code TUI redraw race). Without
// this, the agent could be stuck at the idle prompt if the IDs marker was
// written but send-keys didn't land.
const notifyRetryInterval = 15 * time.Second

// lockNotify acquires a per-role file lock for notification deduplication.
// Returns an unlock function. If lock acquisition fails, returns a no-op
// (graceful degradation — old behavior without locking).
func lockNotify(session, role string) func() {
	lockPath := filepath.Join(BusDir(session), "lock", "notify-"+role+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return func() {}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return func() {}
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}

// alreadyNotified returns true if all current inbox messages have been notified
// about (their IDs are in the notified set). Content-aware: compares message IDs,
// not file size.
//
// Key behavior: if all messages are in the notified set AND the marker is older
// than notifyRetryInterval, returns false to allow a retry. This handles missed
// send-keys injections (TUI redraw race) where the agent remains idle with
// unread messages after a notification was "sent" but not received.
func alreadyNotified(session, role string) bool {
	unnotified := UnnotifiedMessages(session, role)
	if len(unnotified) == 0 {
		// All messages already notified (or inbox empty) — check for retry
		markerPath := notifiedIDsPath(session, role)
		markerInfo, err := os.Stat(markerPath)
		if err != nil {
			// No marker file → no prior notification → check if inbox is empty
			inboxPath := InboxPath(session, role)
			info, err := os.Stat(inboxPath)
			if err != nil || info.Size() == 0 {
				return true // nothing to notify about
			}
			return false // inbox has content but no marker → not notified
		}
		// Marker exists and all IDs are notified. Allow retry if marker is stale
		// (send-keys may have been dropped by TUI redraw race).
		if time.Since(markerInfo.ModTime()) >= notifyRetryInterval {
			return false // allow re-notification
		}
		return true // recently notified
	}
	return false // has unnotified messages
}

// SetWaiting creates a marker file indicating that a --wait polling loop is
// active for the given role. While the marker exists, Notify() skips
// display-message notifications since the --wait loop is already polling.
// Unlike SetPolling this claim is not exclusive: --wait runs in the
// foreground of the command that issued it, so it cannot accumulate the way a
// backgrounded --poll loop can. It still writes atomically to avoid exposing a
// truncated marker to a concurrent IsWaiting.
func SetWaiting(session, role string) {
	writeMarkerAtomic(WaitingMarkerPath(session, role), os.Getpid())
}

// ClearWaiting removes the --wait marker for a role, if this process owns it.
func ClearWaiting(session, role string) {
	releaseMarker(WaitingMarkerPath(session, role))
}

// IsWaiting returns true if the given role has an active --wait polling loop.
// Validates that the PID in the marker is still alive to prevent stale markers
// from permanently suppressing notifications.
func IsWaiting(session, role string) bool {
	data, err := os.ReadFile(WaitingMarkerPath(session, role))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		_ = os.Remove(WaitingMarkerPath(session, role))
		return false
	}
	if !CheckProcAlive(pid) {
		_ = os.Remove(WaitingMarkerPath(session, role))
		return false
	}
	return true
}

// IsNotifiedRecently returns true if the notified IDs marker for a role was
// updated within the given duration. Used by the daemon's idle transition
// logic to avoid clearing IDs when a recent notification caused the
// active→idle transition (send-keys echo, not genuine task completion).
func IsNotifiedRecently(session, role string, within time.Duration) bool {
	info, err := os.Stat(notifiedIDsPath(session, role))
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) < within
}

// ClearNotifiedIDs removes the notified IDs marker for a role, forcing the
// next Notify() call to treat the inbox as unnotified. Called during agent
// hot reload so the daemon re-notifies the new agent about pending messages
// that the old (pre-reload) agent was already notified about.
func ClearNotifiedIDs(session, role string) {
	clearNotifiedIDs(session, role)
}

// ClearNotifiedSize is a legacy alias for ClearNotifiedIDs.
// Retained for backward compatibility during migration.
func ClearNotifiedSize(session, role string) {
	ClearNotifiedIDs(session, role)
}

// markNotified records the current inbox message IDs as notified.
func markNotified(session, role string) {
	msgs, _ := Peek(session, role)
	if len(msgs) == 0 {
		return
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	addNotifiedIDs(session, role, ids)
}

// idlePromptChar is the Unicode prompt character (❯) used by Claude Code
// when idle and waiting for input. Used to detect whether an agent pane is
// at the idle prompt vs actively executing.
const idlePromptChar = "\u276f"

// widePaneCaptureLines is the capture depth used when the standard 8-line probe
// is too narrow \u2014 long parked text wraps in the composer and pushes the \u276f line
// out of an 8-line window. Shared so the depth and the depth REPORTED in
// diagnostics cannot drift apart (diagnose's evidence claimed "30 lines" while
// the code captured 200).
const widePaneCaptureLines = 200

// HasPendingInput returns true if the agent's tmux pane has text in the input
// buffer after the idle prompt. This indicates the user is mid-typing and
// send-keys injection would corrupt their input. Notifications are held until
// the user submits (presses Enter) or clears the input.
//
// Only meaningful for hook providers (Claude Code) \u2014 non-hook providers return
// false (safe to inject). Returns false on any error (graceful degradation).
func HasPendingInput(session, role string) bool {
	provider := ResolveProvider(role)
	if !IsClaudeTUI(provider) {
		return false
	}
	target := PaneTarget(session, role)
	content, err := TmuxCapturePaneLines(target, 8)
	if err != nil {
		return false
	}
	return paneHasPendingInput(content)
}

// IsWindowFocused returns true if the user is currently viewing the window
// for the given role. Used to distinguish user-typed input (window focused)
// from stale agent output left at the prompt (window not focused).
//
// A detached session always reports false: tmux tracks an "active window"
// even with no client attached, but nobody can be typing into a detached
// session — treating its active window as focused would hold parked-input
// clearing forever (the plan-agent wedge in background subsessions).
func IsWindowFocused(session, role string) bool {
	if !TmuxSessionAttached(session) {
		return false
	}
	window := WindowForRole(role)
	return TmuxIsWindowActive(session, window)
}

// ClearParkedInput peeks the agent's pane with a wide capture and clears any
// text parked at the ❯ prompt, returning true if it cleared something.
//
// Parked text is the residue of a dropped-Enter injection (or an abandoned
// manual prompt). It is doubly toxic: long parked text WRAPS in the input box
// and pushes the ❯ line above IsIdle's 8-line capture window, so the agent
// reads as "active" and every delivery path holds — while the text itself
// blocks the next injection from landing clean. Callers invoke this before
// delivering (or delegating) to guarantee the injection lands on an empty
// prompt.
//
// The wide capture is used for BOTH checks: the 8-line HasPendingInput misses
// wrapped parked text for the same reason IsIdle does.
//
// Skipped when the user is actually viewing the window in an attached client
// (they may be mid-typing) and when the pane shows no prompt at all (agent
// genuinely busy — nothing is parked, keys would land in a live composer).
func ClearParkedInput(session, role string) bool {
	provider := ResolveProvider(role)
	if !IsClaudeTUI(provider) {
		return false // other TUIs manage their own input
	}
	target := PaneTarget(session, role)
	content, err := TmuxCapturePaneLines(target, widePaneCaptureLines)
	if err != nil {
		return false
	}
	if !PaneHasIdlePrompt(content) || !paneHasPendingInput(content) {
		return false
	}
	// A focused window means the user MIGHT be typing, so we never clear under
	// their cursor — UNLESS the parked text is provably our own wake-up whose
	// Enter was dropped. Focus cannot see authorship, and treating our own
	// residue as "the user is typing" waits forever on a submit that will never
	// come: the user did not write it, so they have no reason to press Enter.
	// That is the plan-agent wedge, and it is why `deliver --force` was the only
	// way out. Text we cannot prove is ours is still left strictly alone.
	if IsWindowFocused(session, role) && !IsOwnWakeUpText(ParkedInputText(content)) {
		return false
	}
	if err := TmuxClearInput(target); err != nil {
		return false
	}
	time.Sleep(100 * time.Millisecond)
	return true
}

// PaneHasIdlePrompt checks whether captured pane content contains the idle
// prompt character (\u276f) as a line prefix. Uses the same matching logic as
// ClaudeCodeProvider.IsIdle but operates on pre-captured content, allowing
// callers to use a wider capture window (e.g. 30 lines) than the standard
// 8-line IsIdle check. Exported for use by the daemon watchdog.
func PaneHasIdlePrompt(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == idlePromptChar || strings.HasPrefix(trimmed, idlePromptChar+" ") {
			return true
		}
	}
	return false
}

// ParkedInputText returns the text parked after the \u276f prompt in captured pane
// content, or "" when the prompt is empty or absent. Used by the daemon's pane
// sweep to distinguish text that persists across sweeps (dropped-Enter residue)
// from a transient in-flight injection.
//
// A pane showing Claude's folder-trust dialog, or the shell after an untrusted
// exit, has no composer: its "❯ No, exit" row is a menu highlight, and reading
// it as parked text sent `deliver --force`'s clearing keys into the dialog
// (MUX-261 integration test).
func ParkedInputText(content string) string {
	if claudeTrustPromptLive(content) || claudeTrustMenuDrawing(content) || claudeUntrustedExit(content) {
		return ""
	}
	promptPrefix := idlePromptChar + " "
	lines := strings.Split(content, "\n")
	// Scan BACKWARD. The live composer is the LAST ❯ in the pane; every earlier
	// one is scrollback — the echo of a prompt that was already submitted.
	//
	// Scanning forward returned the OLDEST echo in a 200-line capture and
	// reported it as parked text, so the daemon's sweep "found" a dropped Enter
	// that never happened and Escape-resubmitted into a healthy running turn,
	// killing it every ~2s ("⎿ Interrupted · What should Claude do instead?").
	// The wake-up it was trying to rescue was the very text it kept re-reading.
	//
	// A bare ❯ means the composer is empty: return "" immediately rather than
	// walking further back into scrollback and resurrecting an old echo.
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == idlePromptChar {
			return ""
		}
		if strings.HasPrefix(trimmed, promptPrefix) {
			return strings.TrimSpace(trimmed[len(promptPrefix):])
		}
	}
	return ""
}

// paneHasPendingInput checks captured pane content for text after the idle
// prompt character (\u276f). Extracted for testability (no tmux dependency).
func paneHasPendingInput(content string) bool {
	// Delegates to ParkedInputText so both answer from the LIVE composer (the
	// last \u276f in the pane). This used to walk forward independently and answer
	// from the oldest scrollback echo, reporting pending input on a pane whose
	// composer was empty.
	return ParkedInputText(content) != ""
}

// IsAgentIdle returns true if the agent's tmux pane is sitting at the idle
// prompt. Delegates to the role's resolved Provider for CLI-specific idle
// detection (e.g. ❯ for Claude Code, API status check for OpenCode).
//
// Returns false on any error (no tmux, session doesn't exist, etc.) — safe
// to call unconditionally.
//
// Used by agent-health detection and compact command. Not used in the
// notification path — agents use trigger-file polling instead.
func IsAgentIdle(session, role string) bool {
	provider := ResolveProvider(role)
	return provider.IsIdle(session, role)
}

// Notify sends a notification to an agent that new messages are available.
//
// Strategy:
//   - A role nothing can read for (RoleHasConsumer) is not notified at all: no
//     trigger file, no injection attempt, one notify-no-consumer row per
//     episode — a windowless analyze was refused every ~51 s for 28 h (MUX-180)
//   - Otherwise always writes the trigger file — agents running `muxcode inbox
//     --poll` detect this via stat() polling. The primary notification mechanism.
//   - Harness panes: skipped (they poll inbox directly)
//   - Waiting/polling roles: trigger file only (already polling)
//   - All other agents: trigger file + display-message (visual indicator)
//
// Deduplicates: skips if the inbox hasn't changed since the last notification.
func Notify(session, role string) error {
	// Hosted roles (docs, research, pr-read) resolve to their host agent.
	// The message is already in the host's inbox; notify the host's pane.
	role = WindowForRole(role)
	if !RoleHasConsumer(session, role) {
		NoteEpisode(session, role, "notify-no-consumer", fmt.Sprintf(
			"%s: no window, inbox listener or headless agent — not notified until one exists", role))
		return nil
	}
	EndEpisode(session, role, "notify-no-consumer")

	// Always write the trigger file — safe, non-intrusive, no tmux dependency.
	// Agents running `muxcode inbox --poll` detect this via stat() polling.
	// Written before the has-session guard because it's a pure file write that
	// works regardless of tmux state.
	writeTriggerNotify(session, role)

	if !CheckSession(session).Present {
		return nil // no pane by this name: tmux would fall through to the caller's own pane
	}

	// Skip harness panes — the harness polls inbox directly
	if IsHarnessActive(session, role) {
		return nil
	}

	// Skip display-message when the role has an active --wait polling loop.
	// The --wait already polls the inbox every 2s, so display-message is
	// redundant noise.
	if IsWaiting(session, role) {
		return nil
	}

	// Skip display-message when the role has an active --poll loop.
	// The poll loop watches the trigger file we just wrote.
	if IsPolling(session, role) {
		return nil
	}

	// Non-hook providers (OpenCode TUI, local LLM) have no inbox polling or
	// hook-driven message consumption. The only way to deliver a message is
	// to inject it directly into the TUI input via send-keys. Do this
	// immediately — don't gate on IsIdle (which returns false for OpenCode).
	provider := ResolveProvider(role)
	if !provider.SelfPollsInbox() {
		return notifySendKeys(session, role)
	}

	// Peek the target pane and clear any text parked at its prompt BEFORE the
	// idle check. Long parked text (a dropped-Enter injection) wraps in the
	// input box and pushes the ❯ line above IsIdle's 8-line capture, making a
	// deliverable agent read as busy — without this clear, a delegation to a
	// wedged agent silently stalls until manual recovery.
	ClearParkedInput(session, role)

	// If the agent is idle (at ❯ prompt) and not polling/waiting, inject
	// combined notification via send-keys. This covers agents that launched
	// but never started their polling loop.
	if IsAgentIdle(session, role) {
		return notifySendKeys(session, role)
	}

	// Agent is busy — do NOT inject send-keys or display-message.
	// The daemon's checkIdleAgents() detects idle transitions and delivers
	// a combined notification with all accumulated messages at that point.
	// Injecting into a busy agent wastes context tokens and interrupts work.
	return nil
}

// writeTriggerNotify writes the current unix timestamp to the role's trigger
// file. This is always safe — no pane interaction, no TOCTOU race. Agents
// running `muxcode inbox --poll` detect the mtime change and read their inbox.
func writeTriggerNotify(session, role string) {
	ts := strconv.FormatInt(time.Now().UnixNano(), 10)
	_ = os.WriteFile(TriggerNotifyPath(session, role), []byte(ts), 0644)
}

// readMarkerPID returns the PID recorded in a marker file. The second result
// is false when the marker is missing, empty, or unparseable.
func readMarkerPID(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, false
	}
	return pid, true
}

// writeMarkerAtomic replaces a marker's contents via a temp file + rename, so a
// concurrent reader never observes a partially-written file.
//
// This matters because os.WriteFile truncates in place, leaving a window where
// the marker is zero bytes. IsPolling/IsWaiting treat an unparseable marker as
// garbage and delete it — so a reader landing in that window permanently
// un-registers a live listener, and nothing ever re-writes the marker.
func writeMarkerAtomic(path string, pid int) bool {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return false
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(strconv.Itoa(pid)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return false
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return false
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return false
	}
	return true
}

// claimMarker takes exclusive ownership of a PID marker for the calling
// process, returning false when another live process already holds it.
func claimMarker(path string) bool {
	// Fast path: an exclusive create means we are unambiguously the owner.
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644); err == nil {
		_, werr := f.WriteString(strconv.Itoa(os.Getpid()))
		cerr := f.Close()
		if werr == nil && cerr == nil {
			return true
		}
		_ = os.Remove(path)
		return false
	}

	// Someone else holds a live claim — leave it alone.
	if pid, ok := readMarkerPID(path); ok && pid != os.Getpid() && CheckProcAlive(pid) {
		return false
	}

	// Marker is stale, corrupt, or already ours: take it over atomically.
	if !writeMarkerAtomic(path, os.Getpid()) {
		return false
	}
	// Two processes can reach the takeover path together; only the one whose
	// rename landed last actually owns the marker.
	pid, ok := readMarkerPID(path)
	return ok && pid == os.Getpid()
}

// releaseMarker removes a marker only while it still records the caller's PID.
//
// An unconditional remove lets the first of several listeners to exit
// un-register every survivor: IsPolling then reports false even though a live
// listener is still waiting, and the Stop hook launches yet another one —
// a self-amplifying leak of duplicate listeners.
func releaseMarker(path string) {
	if pid, ok := readMarkerPID(path); ok && pid != os.Getpid() {
		return
	}
	_ = os.Remove(path)
}

// terminateMarkerHolder asks the process holding a marker to exit, and waits
// briefly for it to do so.
//
// SIGTERM rather than SIGKILL so the incumbent runs its deferred ClearPolling.
// Either ordering is safe regardless: releaseMarker only removes a marker that
// still records the caller's PID, so a late-exiting incumbent cannot delete the
// successor's claim.
func terminateMarkerHolder(pid int) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = p.Signal(syscall.SIGTERM)
	for i := 0; i < 20; i++ {
		if !CheckProcAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// SetPolling claims the --poll marker for the given role on behalf of the
// calling process, taking it over from any incumbent listener.
//
// Exactly one listener per role holds the marker, so IsPolling — read by the
// Stop hook, Notify and the daemon's receipt-gap threshold — describes the
// listener the agent runtime is actually reading. Since MUX-255 a listener
// never consumes: it returns a notice and the agent's own `muxcode inbox`
// reads. Before that each listener consumed destructively, and an abandoned
// one — its background task reclaimed by the runtime, its process alive —
// printed each message into a pipe with no reader while an "acked" receipt
// kept the receipt-gap backstop quiet. An abandoned listener now costs only a
// notice nobody reads; the message stays in the inbox, unreceipted, for the
// backstop to see.
//
// This used to be incumbent-wins — a newcomer found a live holder and exited.
// Newest-wins is right because a listener is only useful if something is
// reading it, and the newest claimant is by construction the one the agent
// runtime is reading right now — the Stop hook just launched it. Any incumbent
// is either that same agent's previous listener, which should already have
// exited, or an abandoned orphan, so we terminate the incumbent and take over.
func SetPolling(session, role string) bool {
	path := PollingMarkerPath(session, role)
	if pid, ok := readMarkerPID(path); ok && pid != os.Getpid() && CheckProcAlive(pid) {
		terminateMarkerHolder(pid)
	}
	if !claimMarker(path) {
		return false
	}
	_ = os.WriteFile(PollingParentPath(session, role), []byte(fmt.Sprintf("%d %d", os.Getpid(), os.Getppid())), 0644)
	return true
}

// ClearPolling removes the --poll marker for a role, and its parent sidecar,
// if this process owns them.
func ClearPolling(session, role string) {
	releaseMarker(PollingMarkerPath(session, role))
	if pid, _, ok := readPollingParent(session, role); ok && pid == os.Getpid() {
		_ = os.Remove(PollingParentPath(session, role))
	}
}

// readPollingParent returns the listener and parent pids SetPolling recorded.
func readPollingParent(session, role string) (pid, parent int, ok bool) {
	data, err := os.ReadFile(PollingParentPath(session, role))
	if err != nil {
		return 0, 0, false
	}
	if n, _ := fmt.Sscanf(string(data), "%d %d", &pid, &parent); n != 2 {
		return 0, 0, false
	}
	return pid, parent, true
}

// pollerOrphaned reports whether the marker holder pid lost the parent it
// claimed under: its sidecar names it and records a parent that is pid 1 or no
// longer exists. A marker with no sidecar, or one naming another pid, is not
// judged — the holder counts as before.
func pollerOrphaned(session, role string, pid int) bool {
	holder, parent, ok := readPollingParent(session, role)
	if !ok || holder != pid {
		return false
	}
	return parent == 1 || !procExists(parent)
}

// procExists is CheckProcAlive that also counts a process this one may not
// signal (EPERM) as existing.
func procExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// IsPolling returns true if the given role has an active --poll loop.
// Validates that the PID in the marker is still alive to prevent stale markers
// from permanently suppressing notifications, and that it has not lost its
// parent (pollerOrphaned): an orphaned listener once satisfied the Stop hook's
// liveness question, so the agent's own listener was never relaunched while the
// orphan consumed its messages (MUX-156). The orphan's marker is left in place
// — the holder is alive, exits on its own next tick, and a newcomer's
// SetPolling terminates it.
func IsPolling(session, role string) bool {
	data, err := os.ReadFile(PollingMarkerPath(session, role))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		_ = os.Remove(PollingMarkerPath(session, role))
		return false
	}
	if !CheckProcAlive(pid) {
		_ = os.Remove(PollingMarkerPath(session, role))
		return false
	}
	return !pollerOrphaned(session, role, pid)
}

// notifySendKeys injects a wake-up message into the agent's tmux pane.
// Uses combined notification text from unnotified messages so the agent
// can triage inline without running `muxcode inbox`.
//
// Dedup: marks message IDs as notified to prevent re-injection. If the
// send-keys injection is dropped (TUI redraw race), the notifyRetryInterval
// (15s) in alreadyNotified() eventually allows a retry on a subsequent call.
//
// Marking happens before the send so concurrent cycles cannot double-inject,
// and is rolled back when the send fails — as ForceDeliver does. A refusal (a
// shell pane, a provider's ErrInjectionSkipped) typed nothing at all, so
// leaving the IDs marked withholds them for the retry interval on the strength
// of a delivery that never happened.
func notifySendKeys(session, role string) error {
	unlock := lockNotify(session, role)
	defer unlock()

	if alreadyNotified(session, role) {
		return nil
	}

	// Check for text in the input buffer after the prompt.
	// If the user has the window focused, they may be actively typing —
	// hold the notification to avoid corrupting their input.
	// If the window is NOT focused, the text is stale agent output (e.g.
	// Claude printing a partial response that landed in the input buffer).
	// Clear it with C-u and proceed with injection.
	if HasPendingInput(session, role) {
		if IsWindowFocused(session, role) {
			// User might be typing — hold notification for next cycle (5s)
			return nil
		}
		// Stale agent output — clear it before injecting
		target := PaneTarget(session, role)
		if err := TmuxClearInput(target); err != nil {
			fmt.Fprintf(os.Stderr, "  [notify] clear input for %s failed: %v\n", role, err)
			return nil // can't clear stale input — hold for next cycle
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Build combined notification from unnotified messages
	unnotified := UnnotifiedMessages(session, role)
	text := BuildCombinedNotification(unnotified)

	markNotified(session, role)

	provider := ResolveProvider(role)
	err := SendWakeUpWithText(session, role, provider, text, false)
	if err != nil {
		ClearNotifiedIDs(session, role) // nothing was typed — see doc comment
	}

	// No in-line delivery verification. Claude Code's TUI takes 1-3 seconds
	// to process send-keys input — the old 500ms verifySendKeysDelivery()
	// falsely concluded the injection was dropped, cleared notified IDs, and
	// let subsequent daemon cycles (checkInboxes, checkIdleAgents) re-inject
	// the same message 3-5 times. Instead, rely on notifyRetryInterval (15s)
	// in alreadyNotified() as the safety net for truly dropped injections.

	return err
}

// SendWakeUpWithText injects custom notification text into an agent's tmux pane.
// For hook providers (Claude Code), injects the text directly via send-keys.
// For non-hook providers, delegates to the provider's SendWakeUp (which reads
// the inbox and builds its own message). force propagates to the provider's
// suppression guards — recovery paths pass true, routine wake-ups false.
//
// Before typing, the composer is cleaned: Claude Code periodically pops an
// overlay (the feedback survey, autocomplete popups) that eats the next Enter,
// so the text would park unsent. TmuxDismissOverlay dismisses it with an
// absorber key — without which the pending ESC fuses with the payload's first
// character into a Meta chord (MUX-163) — and TmuxClearInput then removes any
// dropped-Enter residue. Both are prerequisites, not best-effort: either
// failure returns before a payload is typed, because a half-run preamble is
// how the first character goes missing or lands appended to composer residue.
// This runs only for agents at their prompt (the daemon's idle paths and
// force-deliver), so Escape never interrupts generation.
//
// The pane is checked at every step (MUX-262): before any key, the guard and
// claudeComposerDrawn — no typing until the agent's own composer is drawn —
// then paneStillAgent before the first key, after the preamble, before the
// Enter, and around each dropped-Enter retry. The Escape is what closes a trust
// dialog drawn after the first check and lets Claude exit to the shell. What is
// typed is shellInert(text): every caller passes a summary or
// InboxPointerSentence, both already inert, so this only guarantees it.
func SendWakeUpWithText(session, role string, provider Provider, text string, force bool) error {
	if !provider.SelfPollsInbox() {
		// Listenerless providers build their own injection from inbox content
		return provider.SendWakeUp(session, role, force)
	}

	target := PaneTarget(session, role)
	if _, err := captureInjectionTarget(session, target, role); err != nil {
		return err
	}
	if err := claudeComposerDrawn(session, target, role); err != nil {
		return err
	}
	guard := func(stage string) func() error {
		return func() error { return paneStillAgent(session, target, role, stage) }
	}
	if err := guard("before first key")(); err != nil {
		return err
	}

	if err := TmuxDismissOverlay(target); err != nil {
		return fmt.Errorf("dismiss overlay for %s: %w", role, err)
	}
	if err := TmuxClearInput(target); err != nil {
		return fmt.Errorf("clear input for %s: %w", role, err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := guard("after preamble")(); err != nil {
		return err
	}

	// TmuxSendLiteral carries both -l (key-name interpretation) and the --
	// separator — -l alone still fails on a dash-leading payload (MUX-104).
	if err := TmuxSendLiteral(target, shellInert(text)); err != nil {
		fmt.Fprintf(os.Stderr, "  [notify] send-keys text for %s failed: %v\n", role, err)
		return err
	}
	// 200ms delay gives Claude Code's TUI time to register the text
	time.Sleep(200 * time.Millisecond)
	if err := guard("before Enter")(); err != nil {
		return err
	}
	// Send Enter separately (not literal — Enter is a tmux key name)
	if err := TmuxSendKeys(target, "Enter"); err != nil {
		fmt.Fprintf(os.Stderr, "  [notify] send-keys Enter for %s failed: %v\n", role, err)
		return err
	}

	// A dropped Enter leaves the text parked: re-send it, guarded like the first.
	return verifyEnterDelivery(target, guard("Enter retry"))
}

// verifyEnterDelivery re-checks the pane after a wake-up injection and re-sends
// Enter if the injected text is still parked at the prompt (dropped-Enter race).
// Claude Code's TUI can drop an Enter that lands in the same redraw window as
// the text before it, and the agent then idles with the message unsent.
// Best-effort and bounded: on capture failure it returns nil and relies on the
// 15s notifyRetryInterval safety net; submitting an empty prompt is a no-op, so
// a redundant Enter is harmless.
//
// Uses a wide (200-line) capture and inspects only the LIVE composer line (the
// last ❯ prompt in the pane). A narrow 8-line capture can miss the composer when
// an overlay (feedback survey) inflates the layout, and a naive any-line scan
// would false-positive on stale "❯ <submitted text>" scrollback. If the composer
// is still occupied across retries, an overlay is likely re-eating the Enter, so
// each retry re-dismisses with Escape (TmuxDismissOverlay, so the Enter is not
// fused into Meta-Enter, MUX-163) before re-sending Enter.
//
// A non-nil guard runs before each retry's Escape and again before its Enter
// (MUX-262): the retry's Escape can end an agent just as the first one could,
// and an agent that exited after the first Enter must not have its parked text
// submitted to the shell. Its error is returned, so the caller does not record
// a delivery.
func verifyEnterDelivery(target string, guard func() error) error {
	for attempt := 0; attempt < 3; attempt++ {
		time.Sleep(250 * time.Millisecond)
		content, err := TmuxCapturePaneLines(target, 200)
		if err != nil {
			return nil
		}
		if !composerHasText(content) {
			return nil
		}
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		_ = TmuxDismissOverlay(target)
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		_ = TmuxSendKeys(target, "Enter")
	}
	return nil
}

// ResubmitParkedWakeUp re-submits role's composer whose Enter was dropped or
// eaten by an overlay — the daemon's parked-input watchdog. It dismisses the
// overlay through TmuxDismissOverlay, so the re-sent Enter is not fused into a
// Meta-Enter chord (MUX-163), then sends Enter, with paneStillAgent before each
// step (MUX-262): parked text must never be submitted to a shell the agent left
// behind. A refusal is returned, and nothing was re-submitted.
func ResubmitParkedWakeUp(session, role string) error {
	target := PaneTarget(session, role)
	if err := paneStillAgent(session, target, role, "parked resubmit"); err != nil {
		return err
	}
	_ = TmuxDismissOverlay(target)
	if err := paneStillAgent(session, target, role, "parked resubmit"); err != nil {
		return err
	}
	return TmuxSendKeys(target, "Enter")
}

// composerHasText reports whether the LIVE input composer holds text, by
// inspecting only the last ❯ prompt line in the captured pane content. The live
// composer is always the last prompt occurrence — everything below it is the box
// border and status hints. This avoids the false positive paneHasPendingInput
// hits when earlier "❯ <submitted text>" scrollback lines are in view.
func composerHasText(content string) bool {
	promptPrefix := idlePromptChar + " "
	last := ""
	found := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == idlePromptChar || strings.HasPrefix(trimmed, promptPrefix) {
			last = trimmed
			found = true
		}
	}
	if !found || last == idlePromptChar {
		return false
	}
	return strings.TrimSpace(last[len(promptPrefix):]) != ""
}

// notifyDisplayMessage sends a passive notification via tmux display-message
// (status bar flash). Used as a visual indicator for humans — the trigger
// file is the primary mechanism for agent notification.
//
// Best-effort: errors are logged but not returned, since the message is
// already in the inbox and will be seen on the next inbox read or poll.
func notifyDisplayMessage(session, role string) error {
	if !CheckSession(session).Present {
		return nil
	}

	unlock := lockNotify(session, role)
	defer unlock()

	if alreadyNotified(session, role) {
		return nil
	}

	markNotified(session, role)

	// Passive: display-message shows in the tmux status bar.
	// -d 5000 keeps it visible for 5 seconds (default is often too brief).
	// Target the window (session:role) so the message appears on the correct pane.
	// This does NOT inject text into the pane — safe at all times.
	msg := notifyText(session, role)
	target := fmt.Sprintf("%s:%s", session, WindowForRole(role))
	cmd := exec.Command("tmux", "display-message", "-t", target, "-d", "5000",
		fmt.Sprintf("\U0001f4ec %s [%s] %s", session, role, msg))
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "  [notify] display-message for %s failed: %v\n", role, err)
	}
	return nil
}

// notifyText builds the notification string, including a summary of the
// most recent unread message when available.
func notifyText(session, role string) string {
	msgs, err := Peek(session, role)
	if err != nil || len(msgs) == 0 {
		return "You have new messages. Run: muxcode inbox"
	}

	last := msgs[len(msgs)-1]
	payload := last.Payload
	if len(payload) > 100 {
		payload = payload[:100] + "\u2026"
	}

	return fmt.Sprintf("[%s \u2192 %s] %s \u2192 Run: muxcode inbox", last.From, last.Action, payload)
}
