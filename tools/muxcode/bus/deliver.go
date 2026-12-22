package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

// DeliverResult describes the outcome of a ForceDeliver call.
type DeliverResult struct {
	Role      string // resolved (host) role the messages were delivered to
	Delivered int    // number of messages included in the wake-up
	Skipped   string // non-empty when nothing was delivered, explaining why
}

// ForceDeliver pushes an agent's pending inbox messages into its pane via the
// robust wake-up path (text → delay → Enter → verify for hook providers, or the
// provider's SendWakeUp for non-hook), bypassing the daemon's idle-detection.
//
// It exists because pane-scrape idle detection (ClaudeCodeProvider.IsIdle) can
// transiently misread a finished-but-at-prompt agent as "active" — the daemon
// then never delivers, and the inbox piles up un-notified ("active-with-stale-
// messages"). This is the user-facing escape hatch the backlog called for.
//
// Behavior:
//   - Resolves hosted roles to their host (docs/research/pr-read → host pane).
//   - Gathers unnotified messages. With force, if everything is already marked
//     notified but the inbox still has actionable messages (a dropped send-keys
//     left them stuck), the notified markers are cleared so they re-deliver.
//   - Without force, requires the pane to actually show the idle prompt in a
//     wide (200-line) capture. With force, that idle REQUIREMENT is skipped.
//   - Force never buys a pass into a WORKING pane, though: AgentIsWorking is
//     positive evidence of a live turn (Claude's spinner, OpenCode's ▸), and
//     every typed wake-up opens with an Escape, which mid-turn is Claude's
//     interrupt key rather than an overlay dismissal. The check precedes the
//     message gathering because both roads out of here type — the unnotified
//     batch and the in-flight re-drive — and only the re-drive was guarded
//     when this refusal was first added (MUX-171 review). "Cannot read the
//     pane" is not "is working", so a capture failure still delivers: this is
//     the manual escape hatch, and AgentIsWorking answers false when it
//     cannot see.
//   - Clears stale parked input in an unfocused pane before injecting.
func ForceDeliver(session, role string, force bool) (DeliverResult, error) {
	return ForceDeliverFor(session, role, force, "")
}

// ForceDeliverFor is ForceDeliver whose in-flight re-drive puts the task
// firstTaskID first, so a bounded re-drive always holds it. The stall
// watchdog spends a stalled task's retry before it calls here, and a
// role-wide re-drive that cut that task from the tail would spend its
// retries on the leading requests and leave it unanswerable (MUX-232 review).
func ForceDeliverFor(session, role string, force bool, firstTaskID string) (DeliverResult, error) {
	role = WindowForRole(role)
	res := DeliverResult{Role: role}

	if !IsKnownRole(role) {
		return res, fmt.Errorf("unknown role %q", role)
	}
	if !TmuxHasSession(session) {
		if to := CheckSession(session).RenamedTo; to != "" {
			return res, fmt.Errorf("session %q is renamed to %q: its panes cannot be reached by name until it is renamed back (%s)", session, to, RenameRemedy(session, to))
		}
		return res, fmt.Errorf("session %q not found", session)
	}

	provider := ResolveProvider(role)

	if AgentIsWorking(session, role) {
		LogLifecycle(session, "info", "deliver", "deliver-skipped-busy", role)
		res.Skipped = "agent is mid-turn — nothing is typed into a running tool call"
		return res, nil
	}

	// Gather messages to deliver.
	unnotified := UnnotifiedMessages(session, role)
	if len(unnotified) == 0 && force && (HasActionableMessages(session, role) || HasOwedReply(session, role)) {
		// All messages are marked notified but the agent never processed them
		// (a prior send-keys/Enter was dropped). Clear markers and retry.
		ClearNotifiedIDs(session, role)
		unnotified = UnnotifiedMessages(session, role)
	}
	if len(unnotified) == 0 {
		// With force, a role can be wedged on work it already CONSUMED: the
		// inbox row is gone (receipt recorded), an in-flight task remains,
		// and the pane sits at a prompt with parked input — the turn never
		// started (live 2026-08-27: plan consumed a graph verify-spec node,
		// froze for 9m, diagnose reported clean). Re-drive those tasks'
		// requests as a fresh injection so the work restarts — graph runs
		// take delivery priority and must not wait out the task timeout.
		if force {
			if n := redriveInFlightTasks(session, role, provider, firstTaskID); n > 0 {
				res.Delivered = n
				return res, nil
			}
		}
		res.Skipped = "no pending messages"
		return res, nil
	}

	// Idle gate (skipped with --force). A wide capture tolerates the ❯ prompt
	// having scrolled past the 8-line window the daemon's IsIdle uses.
	if !force {
		target := PaneTarget(session, role)
		content, err := TmuxCapturePaneLines(target, 200)
		if err != nil {
			return res, fmt.Errorf("capture pane for %s: %w", role, err)
		}
		if !PaneHasIdlePrompt(content) {
			return res, fmt.Errorf("agent %s does not show an idle prompt — re-run with --force to deliver anyway", role)
		}
	}

	// Clear stale parked input in an unfocused pane so the injection lands clean.
	if HasPendingInput(session, role) && !IsWindowFocused(session, role) {
		target := PaneTarget(session, role)
		if err := TmuxClearInput(target); err == nil {
			time.Sleep(100 * time.Millisecond)
		}
	}

	text := BuildCombinedNotification(unnotified)
	ids := make([]string, 0, len(unnotified))
	for _, m := range unnotified {
		ids = append(ids, m.ID)
	}
	AddNotifiedIDs(session, role, ids)
	if err := SendWakeUpWithText(session, role, provider, text, force); err != nil {
		// Roll back the notified markers so a later attempt can retry.
		ClearNotifiedIDs(session, role)
		return res, fmt.Errorf("deliver to %s: %w", role, err)
	}

	LogLifecycle(session, "info", "deliver", "force-deliver",
		fmt.Sprintf("%s: %d messages", role, len(unnotified)))
	res.Delivered = len(unnotified)
	return res, nil
}

// redriveInFlightTasks re-injects the requests behind a role's live
// in-flight tasks — the recovery for consumed-but-never-started work,
// which no inbox-based path can reach (the rows are already drained).
// Returns how many requests went back to the inbox. firstTaskID, when set,
// leads the batch.
// ForceDeliverFor, its only caller, has already refused a working pane. Tasks
// holding a guard denial are left out: the guard road owns their re-drive.
func redriveInFlightTasks(session, role string, provider Provider, firstTaskID string) int {
	tasks, err := ListTasks(session, TaskInFlight)
	if err != nil {
		return 0
	}
	tasks = withoutGuardOwned(session, tasks)
	msgs := redriveFirst(redriveMessages(tasks, role, time.Now().Unix()), firstTaskID)
	if len(msgs) == 0 {
		return 0
	}
	if HasPendingInput(session, role) && !IsWindowFocused(session, role) {
		if err := TmuxClearInput(PaneTarget(session, role)); err == nil {
			time.Sleep(100 * time.Millisecond)
		}
	}
	shown, err := redriveRequests(session, role, provider, msgs)
	if err != nil {
		return 0
	}
	LogLifecycle(session, "info", "deliver", "force-redrive",
		fmt.Sprintf("%s: %d of %d in-flight task(s)", role, shown, len(msgs)))
	return shown
}

// redriveRequests re-drives msgs: it puts them back in role's inbox
// (redriveRequeue) and types InboxPointerSentence, so the agent reads them
// with its own `muxcode inbox` and the pane never receives message text
// (MUX-262, the user's decision of 2026-12-21). Returns how many requests the
// inbox holds for it, and an error when none could be queued or the wake was
// refused — the rows then wait for the daemon's next wake.
//
// Only a provider that polls its own inbox (Claude) is re-driven: the
// listenerless roads run their own wake on the inbox, and a re-drive cannot
// tell them which rows are re-drives, so it refuses rather than report a
// delivery it did not make; the task timeout remains the backstop.
func redriveRequests(session, role string, provider Provider, msgs []Message) (int, error) {
	if !provider.SelfPollsInbox() {
		LogLifecycle(session, "warn", "deliver", "redrive-undeliverable",
			fmt.Sprintf("%s: %s runs its own wake on the inbox; the re-drive is left to it", role, provider.Name()))
		return 0, fmt.Errorf("%s: a re-drive cannot reach a %s pane", role, provider.Name())
	}
	n, err := redriveRequeue(session, role, msgs)
	if n == 0 {
		return 0, fmt.Errorf("%s: no re-driven request could be queued: %v", role, err)
	}
	return n, SendWakeUpWithText(session, role, provider, InboxPointerSentence, true)
}

// RedriveTask re-injects ONE consumed-but-never-started task's request
// into its role's pane — the graph executor's per-dispatch redrive.
// ForceDeliver's force path redrives every in-flight task for the role,
// which would duplicate unrelated work the agent legitimately holds; a
// graph node owns only its own dispatch. A task holding a guard denial is
// refused: the guard road owns its re-drive (GuardDenialOwns, MUX-190).
func RedriveTask(session string, t Task) bool {
	if GuardDenialOwns(session, t.ID) {
		LogLifecycle(session, "info", "deliver", "redrive-withheld-guard-denied",
			fmt.Sprintf("%s: task %s — the guard road owns its re-drive", WindowForRole(t.To), t.ID))
		return false
	}
	return redriveTask(session, t)
}

// redriveTask is RedriveTask without the guard-ownership refusal — the guard
// road's own re-drive.
func redriveTask(session string, t Task) bool {
	role := WindowForRole(t.To)
	provider := ResolveProvider(role)
	msgs := redriveMessages([]Task{t}, role, time.Now().Unix())
	if len(msgs) == 0 {
		return false
	}
	if AgentIsWorking(session, role) {
		LogLifecycle(session, "info", "deliver", "redrive-skipped-busy",
			fmt.Sprintf("%s: working — task %s left alone", role, t.ID))
		return false
	}
	if HasPendingInput(session, role) && !IsWindowFocused(session, role) {
		if err := TmuxClearInput(PaneTarget(session, role)); err == nil {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if _, err := redriveRequests(session, role, provider, msgs); err != nil {
		return false
	}
	LogLifecycle(session, "info", "deliver", "force-redrive",
		fmt.Sprintf("%s: task %s (targeted)", role, t.ID))
	return true
}

// TaskStallSecs is how long an in-flight task may sit un-responded
// before the daemon's stall watchdog suspects a consumed-but-never-
// started turn. Graph-dispatched tasks (From == "daemon") use half this
// — graph runs take delivery priority (user rule, 2026-08-27).
func TaskStallSecs() int {
	if v := os.Getenv("MUXCODE_TASK_STALL_SECS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 90
}

// TaskStallDisabled reports the stall watchdog opt-out.
func TaskStallDisabled() bool {
	return os.Getenv("MUXCODE_TASK_STALL_DISABLE") == "1"
}

// TaskStalled reports whether an in-flight task is old enough to suspect
// a stall. Expired tasks are the timeout path's business, not a stall's;
// graph-dispatched tasks stall at half the threshold (priority rule).
func TaskStalled(t Task, now int64, stallSecs int) bool {
	if t.Status != TaskInFlight || TaskExpired(t, now) {
		return false
	}
	if t.From == "daemon" {
		// Clamp: integer halving of a small configured threshold can hit
		// 0, which would make every graph task stall instantly
		// (Copilot review catch, PR #40).
		if stallSecs /= 2; stallSecs < 1 {
			stallSecs = 1
		}
	}
	return now-t.SentAt >= int64(stallSecs)
}

// redriveNote leads a re-queued request's payload, so the agent reading it
// with `muxcode inbox` knows it was read once before and never finished.
const redriveNote = "Re-drive (consumed but never completed): you read this request before and did not finish it — do it now and reply as its To reply line says. "

// redriveRequeue puts each re-driven request back in role's inbox, so the
// agent reads it — id, full payload and reply line to its reply target — with
// its own `muxcode inbox` (MUX-262: no message-derived text is typed into a
// pane). The row is the logged original, so ReplyTarget (reply_role, `daemon`
// answering edit) renders as it did the first time; a request the log no
// longer holds is rebuilt from its task. Its payload is led by redriveNote
// and, for a request the guard refused a command on, ends with the guard's
// reason (MUX-190). Returns how many requests the inbox holds for the
// re-drive, and the first error that stopped it.
//
// The originals come from one read of the session log; a log that cannot be
// read stops the re-drive rather than queue rows without their reply route. A
// request already queued (or mid-consume) is not added twice: the check and
// the append run under role's capacity lock, the lock every send and consume
// takes, so two concurrent re-drives cannot both find it absent. An unreadable
// queue is an error, never an empty one.
//
// Before MUX-232 the re-drive was the wake notification — the payload cut at
// 80 runes, no id, no reply route — and on 2026-11-17 the commit agent could
// do the work and not answer it, failing two graph runs at 600 s each.
func redriveRequeue(session, role string, msgs []Message) (int, error) {
	ids := make(map[string]bool, len(msgs))
	for _, m := range msgs {
		ids[m.ID] = true
	}
	originals, err := lookupMessagesByID(session, ids)
	if err != nil {
		return 0, fmt.Errorf("%s: re-drive originals unreadable: %w", role, err)
	}
	n, full := 0, 0
	err = withInboxCapLock(session, role, func() error {
		queued, err := queuedIDs(session, role)
		if err != nil {
			return fmt.Errorf("%s's queue unreadable: %w", role, err)
		}
		count := InboxCount(session, role)
		for _, m := range msgs {
			if queued[m.ID] {
				n++
				continue
			}
			if logged, ok := originals[m.ID]; ok {
				m = logged
			}
			m.Payload = redriveNote + m.Payload + guardDenialRedriveText(session, m.ID)
			line, err := json.Marshal(m)
			if err != nil {
				return fmt.Errorf("%s: encode %s: %w", role, m.ID, err)
			}
			var opened bool
			count, opened, err = appendAtCount(session, role, append(line, '\n'), count)
			if opened {
				full = count
			}
			if err != nil {
				return fmt.Errorf("%s: requeue %s: %w", role, m.ID, err)
			}
			queued[m.ID] = true
			n++
		}
		return nil
	})
	if full > 0 {
		alertEditInboxFull(session, role, full)
	}
	if err != nil {
		LogLifecycle(session, "warn", "deliver", "redrive-requeue-failed", err.Error())
	}
	return n, err
}

// lookupMessagesByID returns the session-log rows for ids from one read of
// the log, the most recent row per id. An absent log holds none; any other
// read failure is an error, so a caller never mistakes it for absent originals.
func lookupMessagesByID(session string, ids map[string]bool) (map[string]Message, error) {
	found := make(map[string]Message, len(ids))
	data, err := os.ReadFile(LogPath(session))
	if errors.Is(err, fs.ErrNotExist) {
		return found, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		msg, err := DecodeMessage(line)
		if err != nil || !ids[msg.ID] {
			continue
		}
		found[msg.ID] = msg
	}
	return found, nil
}

// redriveFirst moves the request with id to the front of msgs, so a bounded
// re-drive always holds it: the first request is never cut.
func redriveFirst(msgs []Message, id string) []Message {
	for i, m := range msgs {
		if m.ID == id && i > 0 {
			out := append([]Message{m}, msgs[:i]...)
			return append(out, msgs[i+1:]...)
		}
	}
	return msgs
}

// redriveNewlines flattens text to one line, for the guard-denial reason a
// node record and a re-queued request carry.
var redriveNewlines = strings.NewReplacer("\r\n", " ⏎ ", "\n", " ⏎ ", "\r", " ⏎ ")

// redriveMessages maps a role's live in-flight tasks back to injectable
// request messages — the pure seam under redriveInFlightTasks.
func redriveMessages(tasks []Task, role string, now int64) []Message {
	var msgs []Message
	for _, t := range tasks {
		if WindowForRole(t.To) != role || TaskExpired(t, now) {
			continue
		}
		msgs = append(msgs, Message{
			ID: t.ID, TS: t.SentAt, From: t.From, To: t.To,
			Type: "request", Action: t.Action, Payload: t.Payload,
		})
	}
	return msgs
}
