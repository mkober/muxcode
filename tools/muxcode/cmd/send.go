package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// sendExit ends a send that did not deliver; tests replace it to observe the
// exit code in-process.
var sendExit = os.Exit

// notSent reports a message the bus did not write and exits 1. A suppressed
// send is not a sent one: it prints no "Sent" line and records no tracked task
// — a task for an undelivered message re-arms the guard and jams every retry —
// and before MUX-155 two such roads printed "Sent response:…" or "already
// tracking" and exited 0.
func notSent(format string, args ...any) {
	fmt.Printf("NOT SENT — "+format+"\n", args...)
	sendExit(1)
}

// Send handles the "muxcode send" subcommand.
// Usage: muxcode send <to> <action> ("<payload>" | - | --payload-file PATH) [--type TYPE] [--reply-to ID] [--no-notify] [--force] [--wait] [--track]
//
// A request matching the sender's own in-flight task for (to, action) is not
// sent again: --track reports NOT SENT naming that task and exits 1, --wait
// reattaches to it. That is the retry after Bash killed a --wait, whose
// duplicate would otherwise be injected into the agent's TUI. Another sender's
// task never matches — keyed on (to, action) alone, watch's unanswered notify
// to edit silently dropped plan's (MUX-155). --force and non-request messages
// skip the check.
//
// The relay-loop guard drops a request once the same (from, to, action) tuple
// has fired relaySuppressLimits' threshold times in its window: the daemon's
// checkLoops only reports a relay spinning with no resolution (run → watch on
// a hard stand-down), so it is stopped here at the source. Edit is exempt, so
// its iterative build/test/review delegations are never suppressed.
//
// Every road on which nothing is written prints "NOT SENT" and exits 1 — never
// a "Sent" line or exit 0 (MUX-155): the in-flight, relay-loop and dedup-window
// guards, the bus's suppression sentinels, and a request whose existing answers
// are printed in its place.
func Send(args []string) {
	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: muxcode send <to> <action> (\"<payload>\" | - | --payload-file PATH) [--type TYPE] [--reply-to ID] [--no-notify] [--force] [--wait] [--track]\n")
		fmt.Fprintf(os.Stderr, "  - (or --payload-file -) reads the payload from stdin; --payload-file sends a file's content — either carries a long or multi-line payload on a one-line command\n")
		fmt.Fprintf(os.Stderr, "  --reply-to on a response must name the request it answers; an id naming no message is attached to your one open request from <to>, else the reply is refused (exit 1) and a reply command printed for each open request\n")
		os.Exit(1)
	}

	to := args[0]
	action := args[1]

	f, err := parseSendFlags(args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	msgType, replyTo, noNotify, force, wait, track := f.msgType, f.replyTo, f.noNotify, f.force, f.wait, f.track

	// Default request sends to async tracking unless --wait is explicitly given.
	// A bare `muxcode send <role> <action> "..."` (request) now creates a
	// tracked task and returns immediately — the daemon wakes the sender when
	// the response lands — instead of fire-and-forget (no result delivered) or
	// a blocking --wait (agent unresponsive, inbox piles up behind it).
	// --wait stays opt-in for short, strictly sequential steps. Responses and
	// events are unaffected — they never await a reply, so they remain
	// fire-and-forget. MUXCODE_SEND_DEFAULT_FIRE_AND_FORGET=1 restores the old
	// no-task default for callers that explicitly want it.
	if defaultsToTrack(msgType, wait, track) {
		track = true
	}

	payload, byRef, err := resolvePayload(f, sendStdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v — nothing sent\n", err)
		os.Exit(1)
	}

	if warnings := validatePayload(payload); !byRef && len(warnings) > 0 {
		fmt.Fprint(os.Stderr, payloadWarningBlock(warnings))
		if sendStrict() {
			notSent("%s %s — %s refuses the payload the warning above names: %s", to, action, sendStrictEnv, strings.Join(warnings, "; "))
			return
		}
	}

	// Validate target role
	if !bus.IsKnownRole(to) {
		fmt.Fprintf(os.Stderr, "Error: unknown role '%s'. Known roles: %s\n", to, strings.Join(bus.KnownRoles, ", "))
		os.Exit(1)
	}

	session := bus.BusSession()
	from := bus.BusRole()

	// Check send policy (hard error)
	if deny := bus.CheckSendPolicy(from, to); deny != "" {
		fmt.Fprintf(os.Stderr, "Error: %s\n", deny)
		os.Exit(1)
	}

	// Git mutations are user-initiated: only the user-facing agent may REQUEST a
	// commit/stage/push/merge/rebase/tag. Checked here rather than left to agent
	// prose, because prose did not hold — the plan agent's own definition handed
	// it the delegation pattern and it produced eight unauthorized commits in a
	// live session. NOT bypassed by --force (which only skips the idle check).
	//
	// Requests only. The inbox reply template is `muxcode send commit <action>
	// ... --type response`, so a role replying TO the commit agent echoes the
	// action label back — gating that would os.Exit(1) on a legitimate response,
	// losing it and hanging commit's tracked task until timeout. Responses are
	// never actionable, so refusing them buys no safety. (bus.sendMessage applies
	// the same request-only rule as the backstop for non-CLI senders.)
	if msgType == "request" {
		if deny := bus.CheckCommitAuthority(from, to, action); deny != "" {
			fmt.Fprintf(os.Stderr, "Error: %s\n", deny)
			os.Exit(1)
		}
		cwd, _ := os.Getwd()
		if deny := bus.CheckCrossTree(session, to, cwd); deny != "" {
			bus.LogLifecycle(session, "warn", "bus", "cross-tree-refused", from+"→"+to+":"+action)
			fmt.Fprintf(os.Stderr, "Error: %s\n", deny)
			os.Exit(1)
		}
	}

	// Relay-loop guard — see doc comment.
	if msgType == "request" && !force && from != "edit" && bus.WindowForRole(from) != "edit" {
		threshold, window := relaySuppressLimits()
		if threshold > 0 {
			if n := bus.CountRecentRequestTuple(session, from, to, action, window); n >= threshold {
				notSent("Suppressed repeated request %s:%s to %s — already sent %dx in last %ds (loop guard)\nRe-send with --force to deliver anyway.",
					msgType, action, to, n, window)
				return
			}
		}
	}

	// Pre-commit safeguard: block sends to commit agent unless all agents are idle
	if to == "commit" && isCommitAction(action) && !force {
		if err := bus.PreCommitCheck(session); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %s\n", err)
			os.Exit(1)
		}
	}

	// Pre-send inbox check: if sending a request, check if the sender already
	// has unread responses from the target role. This prevents redundant requests
	// when hook chains have already produced results (e.g., build→test→review
	// auto-chained, and edit tries to manually send another build request).
	if msgType == "request" && !force {
		if consumed := consumeExistingResponses(session, from, to, action, payload); consumed {
			sendExit(1)
			return
		}
	}

	// Pre-send task dedup on this sender's own in-flight task — see doc comment.
	if msgType == "request" && !force && track {
		if existing, found := bus.FindInFlightTask(session, to, from, action); found {
			notSent("your own %s:%s request %s is already in flight (sent %ds ago); its reply will wake you\nRe-send with --force to deliver anyway.",
				to, action, existing.ID, time.Now().Unix()-existing.SentAt)
			return
		}
	}
	if msgType == "request" && !force && wait {
		if existing, found := bus.FindInFlightTask(session, to, from, action); found {
			fmt.Printf("In-flight task for %s:%s already exists (sent %ds ago) — reattaching --wait\n",
				to, action, time.Now().Unix()-existing.SentAt)
			awaitOrTrack(session, from, to, action, existing.ID)
			return
		}
	}

	if resolved, open, err := bus.ResolveResponseReplyTo(session, from, to, msgType, replyTo); err != nil {
		var cmds strings.Builder
		for _, t := range open {
			fmt.Fprintf(&cmds, "\n  %s", bus.ReplyCommandFor(t))
		}
		if len(open) == 0 {
			cmds.WriteString("\n  (you hold no open request)")
		}
		notSent("%v — re-run the reply for the request you are answering, copying its id exactly:%s", err, cmds.String())
		return
	} else if resolved != replyTo {
		fmt.Fprintf(os.Stderr, "Note: --reply-to %s names no message; attached to %s, your one open request from %s\n", replyTo, resolved, to)
		replyTo = resolved
	}

	msg := bus.NewMessage(from, to, msgType, action, payload, replyTo)

	// Atomic dedup check + send under file lock to avoid TOCTOU race.
	// --force routes through SendForce, bypassing both the window dedup
	// and the in-flight request guard — the explicit-override contract.
	var sent bool
	if force {
		err = bus.SendForce(session, msg)
		sent = err == nil
	} else {
		sent, err = bus.SendIfNotDuplicate(session, msg)
	}
	if err != nil {
		switch {
		case errors.Is(err, bus.ErrSendSuppressed):
			notSent("%v\nRe-send with --force to deliver anyway.", err)
		case errors.Is(err, bus.ErrReplySuppressed):
			notSent("%v; the reply already recorded for it stands", err)
		case errors.Is(err, bus.ErrSelfSendDropped):
			notSent("%v; a message to yourself is never delivered", err)
		case errors.Is(err, bus.ErrNoConsumer):
			notSent("%v; launch the role or stop routing to it", err)
		case errors.Is(err, bus.ErrInboxFull):
			notSent("%v; nothing queued was dropped — send again once its consumer drains it", err)
		case errors.Is(err, bus.ErrResponseSuppressed):
			notSent("%v; a response with nothing new needs no reply", err)
		default:
			fmt.Fprintf(os.Stderr, "Error sending message: %v\n", err)
			sendExit(1)
		}
		return
	}
	if !sent {
		notSent("Suppressed duplicate %s:%s to %s — the same sender, target and action were logged within the %ds dedup window\nRe-send with --force to deliver anyway.",
			msgType, action, to, bus.DedupWindowSecs())
		return
	}

	if !noNotify {
		// For modal roles, auto-open the modal (or spawn headless if no client).
		// The modal agent reads its inbox on startup — no send-keys needed.
		if bus.IsModalRole(to) {
			_ = bus.OpenOrSpawn(session, to, "")
		} else {
			_ = bus.Notify(session, to)
		}
		// Also notify edit when auto-CC fires (message from build/test/review
		// to a non-edit target). The daemon skips edit to prevent duplicates,
		// so cmd/send.go is responsible for all edit notifications.
		if bus.IsAutoCCRole(from) && to != "edit" && bus.WindowForRole(to) != "edit" {
			_ = bus.Notify(session, "edit")
		}
	}

	fmt.Printf("Sent %s:%s to %s\n", msgType, action, to)
	warnRenamedSession(session, to)

	// --track: create a task for tracking but return immediately without blocking.
	// The daemon's checkTrackedTasks() auto-completes the task when the response
	// arrives, and checkInboxes() wakes the sender when the response hits their
	// inbox. This lets the sender continue working on other tasks.
	if track {
		waitTimeout := resolveWaitTimeout()
		_ = bus.CreateTask(session, msg, waitTimeout)
		fmt.Printf("Tracking task %s — response will arrive in inbox\n", msg.ID)
		return
	}

	// --wait: poll own inbox until a response from the target arrives or timeout.
	// Set a waiting marker so Notify() skips send-keys for our role — the
	// --wait loop is already polling and send-keys would interrupt the
	// running Bash tool in Claude Code's TUI.
	if wait {
		// Create task entry for orchestrator tracking, then block for the
		// response — but only up to the degrade cap. If the cap is hit, the
		// send is converted to a tracked task so the agent unblocks and drains
		// its inbox instead of staying wedged-active (see awaitOrTrack).
		_ = bus.CreateTask(session, msg, resolveWaitTimeout())
		awaitOrTrack(session, from, to, action, msg.ID)
	}
}

// responseAnswers reports whether m is the answer to the request msgID, sent
// to target with the given action. host carries the hosted-role window so a
// reply from the host agent still counts.
//
// Sender alone is not correlation: until 2026-09-14 any response the target
// emitted satisfied a wait, so a `response:notify` ("Acknowledged file change")
// closed four separate build and test waits, was printed as their result, and
// marked their requests responded against its own unrelated id. A reply naming
// a different request is proof it is not this one; the action check covers
// agents that reply without --reply-to.
func responseAnswers(m bus.Message, target, host, action, msgID string) bool {
	if m.Type != "response" {
		return false
	}
	if m.From != target && m.From != host {
		return false
	}
	if m.ReplyTo != "" {
		return m.ReplyTo == msgID
	}
	return m.Action == action
}

// waitForResponse watches the delivery status file for the sent message,
// waiting for it to transition to "responded". This avoids racing with
// the background --poll loop which also reads the inbox — previously both
// competed for the same inbox file, causing --wait to miss responses.
//
// When a response is detected, attempts to consume the response message
// from the inbox for display. If the background --poll already consumed
// it (and printed it as a task result), prints a short confirmation.
//
// The caller supplies the block timeout in seconds (the --wait path may cap
// this below MUXCODE_INBOX_POLL_TIMEOUT to auto-degrade to a tracked task).
// Returns true if a response was received, false on timeout. The caller is
// responsible for any timeout messaging.
//
// Only a response that correlates counts as the answer — see responseAnswers.
//
// While it waits it prints `still waiting on <target> (<n>s elapsed)` to
// stderr every waitHeartbeatEvery (30 s), checked after each poll's reply
// checks, so a reply landing within the first interval prints none and stdout
// carries only what it always has (MUX-010: a healthy --wait was silent).
func waitForResponse(session, role, target, action, msgID string, timeout int) (bool, string) {
	if timeout <= 0 {
		timeout = resolveWaitTimeout()
	}

	// For hosted roles, also accept responses from the host agent
	host := bus.WindowForRole(target)

	isMyAnswer := func(m bus.Message) bool {
		return responseAnswers(m, target, host, action, msgID)
	}

	// Poll delivery status at 500ms — just stat + read a small JSON file,
	// no inbox locking or contention with --poll.
	const pollMs = 500
	start := time.Now()
	deadline := start.Add(time.Duration(timeout) * time.Second)
	nextHeartbeat := start.Add(waitHeartbeatEvery)

	var polls int
	for ; time.Now().Before(deadline); nextHeartbeat = waitHeartbeat(waitHeartbeatOut, target, start, nextHeartbeat) {
		time.Sleep(time.Duration(pollMs) * time.Millisecond)
		polls++

		// Primary: check delivery status (set by MarkResponded when --reply-to is used)
		ds, err := bus.ReadDeliveryStatus(session, msgID)
		if err == nil && ds.Status == bus.StatusResponded {
			// Response detected — try to consume it from inbox for display.
			// The background --poll may have already consumed it, which is fine.
			if bus.HasMessages(session, role) {
				match := isMyAnswer
				if ds.ResponseID != "" {
					match = func(m bus.Message) bool { return m.ID == ds.ResponseID }
				}
				msgs, err := bus.ReceiveMatchingFunc(session, role, match)
				if err == nil && len(msgs) > 0 {
					fmt.Println()
					var payload string
					for _, m := range msgs {
						fmt.Print(bus.FormatMessage(m))
						fmt.Println()
						if payload == "" {
							payload = m.Payload
						}
					}
					return true, payload
				}
			}

			// Response was already consumed by --poll — print confirmation
			fmt.Printf("\nResponse from %s received (delivered via poll)\n", target)
			return true, ""
		}

		// Fallback: peek inbox for responses without --reply-to (every ~2.5s).
		// This handles agents that send responses without linking them to the
		// original request — the delivery status never transitions, but the
		// response message is in the inbox.
		if polls%5 == 0 {
			if msgs, err := bus.Peek(session, role); err == nil {
				for _, m := range msgs {
					if isMyAnswer(m) {
						consumed, cErr := bus.ReceiveMatchingFunc(session, role, isMyAnswer)
						if cErr == nil && len(consumed) > 0 {
							fmt.Println()
							var payload string
							for _, c := range consumed {
								fmt.Print(bus.FormatMessage(c))
								fmt.Println()
								if payload == "" {
									payload = c.Payload
								}
							}
							// Best-effort: mark the original request as responded
							// so the task lifecycle completes normally.
							bus.MarkResponded(session, msgID, consumed[0].ID)
							return true, payload
						}
						break // already attempted consume
					}
				}
			}
		}
	}

	return false, ""
}

// waitHeartbeatEvery is waitForResponse's heartbeat interval and
// waitHeartbeatOut its writer; tests shorten the one and capture the other.
var (
	waitHeartbeatEvery           = 30 * time.Second
	waitHeartbeatOut   io.Writer = os.Stderr
)

// waitHeartbeat prints the heartbeat once next has passed and returns when
// the following one is due.
func waitHeartbeat(w io.Writer, target string, start, next time.Time) time.Time {
	if now := time.Now(); !now.Before(next) {
		fmt.Fprintf(w, "still waiting on %s (%ds elapsed)\n", target, int(now.Sub(start).Seconds()))
		return now.Add(waitHeartbeatEvery)
	}
	return next
}

// degradeWaitSecs returns the maximum seconds a --wait blocks before degrading
// the send into a tracked task. Configurable via MUXCODE_WAIT_DEGRADE_SECS
// (default 90). A value of 0 disables degradation, restoring full blocking up
// to MUXCODE_INBOX_POLL_TIMEOUT.
func degradeWaitSecs() int {
	v := os.Getenv("MUXCODE_WAIT_DEGRADE_SECS")
	if v == "" {
		return 90
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return n
	}
	return 90
}

// awaitOrTrack blocks for a response to taskID, but only up to the degrade cap.
//
//   - Response arrives in time: complete the task and log to console history.
//   - Cap hit (degradation enabled): LEAVE the task in-flight and clear the
//     waiting marker so the daemon's checkTrackedTasks completes it and wakes
//     the sender when the response lands. The agent unblocks immediately and
//     can drain its inbox instead of staying wedged-active for minutes.
//   - Degradation disabled (cap 0 or >= full timeout): block the full poll
//     timeout, then time the task out as before.
func awaitOrTrack(session, from, to, action, taskID string) {
	waitTimeout := resolveWaitTimeout()
	blockSecs := waitTimeout
	degradable := false
	if cap := degradeWaitSecs(); cap > 0 && cap < waitTimeout {
		blockSecs = cap
		degradable = true
	}

	bus.SetWaiting(session, from)
	responded, payload := waitForResponse(session, from, to, action, taskID, blockSecs)
	if responded {
		ds, err := bus.ReadDeliveryStatus(session, taskID)
		if err == nil && ds.ResponseID != "" {
			bus.CompleteTask(session, taskID, ds.ResponseID)
		} else {
			bus.CompleteTask(session, taskID, "")
		}
		logWaitResponseToHistory(session, to, action, payload)
		go func() {
			time.Sleep(5 * time.Second)
			bus.ClearWaiting(session, from)
		}()
		return
	}

	if degradable {
		// Hand off to the daemon's tracked-task handler immediately — it skips
		// tasks while IsWaiting is set, so clear the marker now (not deferred).
		bus.ClearWaiting(session, from)
		fmt.Printf("No response from %s within %ds — converted to tracked task %s. "+
			"Continue working; you'll be woken when the response arrives (muxcode inbox).\n",
			to, blockSecs, taskID)
		return
	}

	bus.TimeoutTask(session, taskID)
	fmt.Fprintf(os.Stderr, "\nNo response from %s within %ds — check: muxcode inbox --peek\n", to, blockSecs)
	go func() {
		time.Sleep(5 * time.Second)
		bus.ClearWaiting(session, from)
	}()
}

// defaultsToTrack reports whether a send with no explicit --wait/--track should
// default to async tracking. Request-type sends default to tracked so the
// sender stays responsive and is woken when the result lands; responses and
// events never await a reply, so they stay fire-and-forget. Setting
// MUXCODE_SEND_DEFAULT_FIRE_AND_FORGET=1 restores the old no-task default.
func defaultsToTrack(msgType string, wait, track bool) bool {
	if msgType != "request" || wait || track {
		return false
	}
	return os.Getenv("MUXCODE_SEND_DEFAULT_FIRE_AND_FORGET") != "1"
}

// relaySuppressLimits returns the (threshold, windowSecs) for agent-to-agent
// relay loop suppression. Configurable via MUXCODE_RELAY_SUPPRESS_THRESHOLD
// (default 4; 0 disables suppression) and MUXCODE_RELAY_SUPPRESS_WINDOW
// (default 300). The default threshold matches the daemon's loop-detection
// threshold so suppression kicks in exactly when a loop would be flagged.
func relaySuppressLimits() (threshold int, windowSecs int64) {
	threshold = 4
	windowSecs = 300
	if v := os.Getenv("MUXCODE_RELAY_SUPPRESS_THRESHOLD"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			threshold = n
		}
	}
	if v := os.Getenv("MUXCODE_RELAY_SUPPRESS_WINDOW"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			windowSecs = n
		}
	}
	return threshold, windowSecs
}

// resolveWaitTimeout returns the --wait timeout in seconds.
func resolveWaitTimeout() int {
	timeout := 600
	if v := os.Getenv("MUXCODE_INBOX_POLL_TIMEOUT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			timeout = n
		}
	}
	return timeout
}

// logWaitResponseToHistory writes a console history entry for the target role
// when --wait receives a response. Non-hook providers don't have PostToolUse
// hooks to log history, and the daemon's checkNonHookTasks skips tasks that
// are already completed by --wait. Without this, left-pane console views for
// non-hook agents (e.g. review on Codex) remain empty.
//
// The entry records that a reply arrived — nothing more. It is not a verdict:
// the payload reaching this function is the agent's reply text, which for a TUI
// provider is often a launch banner or partial reasoning rather than a result.
// See bus.NewBusResponseEntry for the invariants that keeps it from rendering
// as a pass.
func logWaitResponseToHistory(session, role, action, payload string) {
	// Skip research — the research agent self-logs findings via `muxcode log`
	// with richer metadata. The daemon also skips research in logTaskToConsoleHistory.
	if role == "research" {
		return
	}

	// If payload wasn't captured (consumed by --poll), try to recover it
	// from the session log via the delivery status.
	if payload == "" {
		tasks, err := bus.ListTasks(session, bus.TaskCompleted)
		if err == nil {
			for _, t := range tasks {
				if t.To == role && t.ResponseID != "" {
					if msg, ok := bus.FindMessageByID(session, t.ResponseID); ok {
						payload = msg.Payload
					}
					break
				}
			}
		}
	}
	if payload == "" {
		return
	}

	// A response payload is not evidence that a command ran, so the entry is
	// built as an unverified activity row: no exit code, no success verdict,
	// and the action kept out of the command field. bus.NewBusResponseEntry is
	// the single constructor for every synthesized path.
	entry, ok := bus.NewBusResponseEntry(role, action, payload, false)
	if !ok {
		return
	}
	entry.Actor = bus.BusActorVerified()

	historyPath := bus.HistoryPath(session, role)
	_ = bus.WriteHookHistory(historyPath, entry, 100)
}

// isCommitAction returns true for actions that trigger actual git commits.
// Read-only operations (status, log, diff, pr-read) are not blocked.
// isCommitAction reports whether an action mutates git state. Delegates to
// bus.IsGitMutatingAction so the pre-commit check and the authority gate can
// never drift apart — a label on one list but not the other is a bypass.
func isCommitAction(action string) bool {
	return bus.IsGitMutatingAction("commit", action)
}

// consumeExistingResponses checks if the sender's inbox already holds an unread
// response answering *this exact request*. If so it consumes and prints it,
// returning true (caller should skip sending). This prevents redundant requests
// when hook-driven chains have already delivered results (e.g., build→test→
// review auto-chains).
//
// Correlation is by ReplyTo, not by action alone. A response's payload is the
// answer rather than the question, so the only way to know whether it addresses
// the request being sent is to resolve ReplyTo back to the originating request
// and compare that request's payload. Matching on (sender, action) alone
// silently swallowed sends: any unread update-docs reply made the next —
// entirely different — update-docs request look redundant, and because the
// stale reply was printed, the drop read like a successful round-trip.
//
// Unresolvable correlation (empty ReplyTo, or a request aged out of the log)
// counts as NOT redundant, so the message is sent. That direction is
// deliberate: a suppressed send is unrecoverable, a redundant one costs tokens.
//
// Only the answers are consumed. Draining every message from the sender and
// re-appending the non-matches moved unrelated messages to the tail and lost
// them outright whenever the append failed, since that error was discarded
// (PR #86 review, 2026-09-18).
//
// TOCTOU note: the peek→consume sequence is not atomic. If another process
// consumes the response between peek and the receive, the function returns
// false and falls through to normal send — a benign race.
func consumeExistingResponses(session, from, to, action, payload string) bool {
	msgs, err := bus.Peek(session, from)
	if err != nil || len(msgs) == 0 {
		return false
	}

	// Also accept responses from the host agent for hosted roles
	host := bus.WindowForRole(to)

	// Applied identically when detecting a match and when classifying consumed
	// messages below. A looser second pass would consume and discard a response
	// that this predicate deliberately declined to match.
	answersThisRequest := func(m bus.Message) bool {
		if m.Type != "response" || m.Action != action {
			return false
		}
		if m.From != to && m.From != host {
			return false
		}
		orig, ok := bus.FindRequestByID(session, m.ReplyTo)
		return ok && orig.Payload == payload
	}

	hasMatch := false
	for _, m := range msgs {
		if answersThisRequest(m) {
			hasMatch = true
			break
		}
	}

	if !hasMatch {
		return false
	}

	// Consume only the answers — see the doc comment.
	matching, err := bus.ReceiveMatchingFunc(session, from, answersThisRequest)
	if err != nil {
		return false
	}

	// The match can be consumed by another process between peek and receive,
	// leaving only non-matching messages. With nothing to show, sending is the
	// correct outcome — never return true with an empty result.
	if len(matching) == 0 {
		return false
	}

	fmt.Printf("NOT SENT — %d existing %s response(s) from %s already answer this exact request:\n",
		len(matching), action, to)
	for _, m := range matching {
		fmt.Println()
		fmt.Print(bus.FormatMessage(m))
	}
	fmt.Printf("\nRe-send with --force to deliver anyway.\n")
	return true
}

// sendStdin is where `muxcode send <to> <action> -` reads its payload; tests
// replace it.
var sendStdin io.Reader = os.Stdin

// sendFlags is `muxcode send`'s parsed command line after <to> <action>.
type sendFlags struct {
	inline         string
	inlineSet      bool
	payloadFile    string
	payloadFileSet bool
	msgType        string
	replyTo        string
	noNotify       bool
	force          bool
	wait           bool
	track          bool
}

// parseSendFlags parses everything after <to> <action>. Each error is the
// line Send prints before exiting 1, so a refused command line reaches no
// send. --payload-file may be given once, with a non-empty path: a repeat
// silently kept the last path, and an empty one vanished beside an inline
// payload (MUX-010 review).
func parseSendFlags(remaining []string) (sendFlags, error) {
	f := sendFlags{msgType: "request"}
	value := func(i int, flag, what string) (string, error) {
		if i+1 >= len(remaining) {
			return "", fmt.Errorf("Error: %s requires %s", flag, what)
		}
		return remaining[i+1], nil
	}
	for i := 0; i < len(remaining); i++ {
		var err error
		switch remaining[i] {
		case "--type":
			f.msgType, err = value(i, "--type", "a value")
			i++
		case "--reply-to":
			f.replyTo, err = value(i, "--reply-to", "a value")
			i++
		case "--no-notify":
			f.noNotify = true
		case "--force":
			f.force = true
		case "--wait":
			f.wait = true
		case "--track":
			f.track = true
		case "--payload-file":
			if f.payloadFileSet {
				return f, errors.New("Error: --payload-file given twice — give the payload once — nothing sent")
			}
			f.payloadFile, err = value(i, "--payload-file", "a path")
			if err == nil && f.payloadFile == "" {
				err = errors.New("Error: --payload-file requires a non-empty path — nothing sent")
			}
			f.payloadFileSet = true
			i++
		default:
			switch {
			case strings.HasPrefix(remaining[i], "--"):
				err = fmt.Errorf("Unknown flag: %s", remaining[i])
			case f.inlineSet:
				err = fmt.Errorf("Unexpected argument: %s", remaining[i])
			default:
				f.inline, f.inlineSet = remaining[i], true
			}
		}
		if err != nil {
			return f, err
		}
	}
	if f.wait && f.track {
		return f, errors.New("Error: --wait and --track are mutually exclusive")
	}
	return f, nil
}

// resolvePayload returns the payload from its one source — the inline
// argument, `--payload-file <path>`, or stdin when the inline argument or the
// path is `-` (the Unix convention: on 2026-12-04 watch wrote
// `--payload-file -` and was refused "open -: no such file") — and whether it came by reference (file or stdin), which skips
// validatePayload's newline and length warnings: passing it by reference is
// the remedy those warnings ask for, and the command line stays one line the
// `Bash(muxcode *)` glob matches (MUX-010). A by-reference payload is sent
// byte for byte, trailing newline included, and is still the same message to
// every later check — the inbox cap, the authority guards. No source, more
// than one, or a file that cannot be read is an error, and nothing is sent.
func resolvePayload(f sendFlags, stdin io.Reader) (payload string, byRef bool, err error) {
	switch {
	case f.payloadFileSet && f.inlineSet:
		return "", false, fmt.Errorf("give the payload once: --payload-file %s and an inline payload (%q) were both given", f.payloadFile, f.inline)
	case (f.payloadFileSet && f.payloadFile == "-") || (f.inlineSet && f.inline == "-"):
		data, err := io.ReadAll(stdin)
		if err != nil {
			return "", false, fmt.Errorf("reading the payload from stdin: %w", err)
		}
		return string(data), true, nil
	case f.payloadFileSet:
		data, err := os.ReadFile(f.payloadFile)
		if err != nil {
			return "", false, fmt.Errorf("--payload-file %s: %w", f.payloadFile, err)
		}
		return string(data), true, nil
	case f.inlineSet:
		return f.inline, false, nil
	}
	return "", false, errors.New("payload is required (inline, --payload-file <path>, or - for stdin)")
}

// sendStrictEnv opts a session into refusing what payloadWarningBlock warns
// about (MUX-010).
const sendStrictEnv = "MUXCODE_SEND_STRICT"

// sendStrict reports MUXCODE_SEND_STRICT on: any value but empty, 0, false,
// no or off (trimmed, any case) — so `MUXCODE_SEND_STRICT=false` reads as off,
// as a reader would expect, rather than as a set variable.
func sendStrict() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(sendStrictEnv))) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// payloadWarningBlock renders validatePayload's causes as one block on
// stderr, every line prefixed so it cannot be read past: the cause, the
// consequence — a command line holding such a payload misses the
// `Bash(muxcode *)` permission glob, so the agent is shown a permission prompt
// instead of the send running — and the two remedies. Before MUX-010 it was
// one plain "Warning:" line per cause, and senders went on ignoring it.
func payloadWarningBlock(warnings []string) string {
	var b strings.Builder
	b.WriteString("!! muxcode send: WARNING — this payload is unfit for a delegation\n")
	for _, w := range warnings {
		b.WriteString("!!   cause: " + w + "\n")
	}
	b.WriteString("!!   consequence: a command line carrying it misses the Bash(muxcode *) permission glob — the agent gets a permission prompt instead of the send\n")
	b.WriteString("!!   remedy: send it by reference — muxcode send <to> <action> --payload-file <path>  (or - to read stdin)\n")
	b.WriteString("!!   remedy: or write it to /tmp/<name>.md and send a one-line pointer to that file\n")
	b.WriteString("!!   " + sendStrictEnv + "=1 refuses such payloads instead of sending them\n")
	return b.String()
}

// validatePayload returns warning strings for payload issues.
func validatePayload(payload string) []string {
	var warnings []string
	if strings.Contains(payload, "\n") {
		warnings = append(warnings, "payload contains newlines — this may break allowedTools glob matching")
	}
	if len(payload) > 500 {
		warnings = append(warnings, fmt.Sprintf("payload is %d chars (>500) — consider using shorter messages", len(payload)))
	}
	return warnings
}

// warnRenamedSession tells the sender, on stderr, that the message it just
// queued will not reach to's pane: the session was renamed, and wake-ups and
// deliver address panes by the old name (MUX-231). The send itself stands —
// the message is in the inbox, and an agent's own inbox listener still reads
// it — so the exit status is unchanged.
func warnRenamedSession(session, to string) {
	live := bus.CheckSession(session)
	if live.RenamedTo == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "Note: tmux session %s is renamed to %s — the message is queued for %s, but its pane is not woken and deliver cannot reach it until the session is renamed back: %s\n",
		session, live.RenamedTo, to, bus.RenameRemedy(session, live.RenamedTo))
}
