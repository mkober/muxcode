package bus

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrSendSuppressed reports that a request was intentionally not
// delivered by the duplicate/in-flight guard. It exists because the
// guard's old nil return read as a successful send: the CLI printed
// "Sent", created a tracked task for a message that never dispatched,
// and that phantom task re-armed the guard for the next attempt — a
// self-perpetuating jam observed live on 2026-08-26 (the send-side twin
// of ErrInjectionSkipped). Match with errors.Is.
var ErrSendSuppressed = errors.New("send suppressed as duplicate")

// ErrReplySuppressed reports that a reply was not recorded because the task it
// answers is already answered. Before MUX-155 the path returned nil and the CLI
// printed "Sent response:…" for a message written nowhere, which twice sent
// plan looking for a delivery that never happened. Match with errors.Is.
var ErrReplySuppressed = errors.New("reply suppressed: its task is already answered")

// ErrSelfSendDropped reports that an accidental self-addressed message (see
// isLoopingSelfSend) was dropped undelivered. It is an error for the reason
// ErrReplySuppressed is: a nil return reads as a delivery (MUX-155).
var ErrSelfSendDropped = errors.New("self-addressed message dropped")

// ErrSendChrome reports that a payload was a provider's rendered pane
// furniture and was not delivered.
//
// It must be an error rather than a nil return for the same reason
// ErrSendSuppressed is. The daemon's task-completion path does
// `if err := Send(...); err != nil { continue }` and otherwise calls
// CompleteTask, so a nil return here would drop the status line AND still
// close the tracked task — leaving the exact false completion the drop
// exists to prevent (MUX-154). Match with errors.Is.
var ErrSendChrome = errors.New("send dropped as provider chrome")

// IsAutoCCRole returns true if messages from this role are auto-CC'd to edit.
func IsAutoCCRole(role string) bool {
	return GetAutoCC()[role]
}

// autoCCLastSent tracks the last CC time per role for rate limiting, guarded
// by autoCCMu: concurrent sends in one process share it.
var (
	autoCCLastSent = make(map[string]int64)
	autoCCMu       sync.Mutex
)

// autoCCWindowSecs is the minimum interval between CC messages from the same role.
const autoCCWindowSecs int64 = 60

// shouldAutoCC returns true if a CC from this role should be delivered to edit.
// Rate-limits to one CC per role per 60-second window.
func shouldAutoCC(from string) bool {
	autoCCMu.Lock()
	defer autoCCMu.Unlock()
	now := time.Now().Unix()
	if last, ok := autoCCLastSent[from]; ok && now-last < autoCCWindowSecs {
		return false
	}
	autoCCLastSent[from] = now
	return true
}

// Send appends a message to the recipient's inbox and the session log.
// Messages from build, test, and review are automatically CC'd to edit.
// Nothing undelivered returns nil: a duplicate-suppressed request returns
// ErrSendSuppressed, a reply to an answered task ErrReplySuppressed, an
// accidental self-send ErrSelfSendDropped, provider chrome ErrSendChrome, a
// message nothing can read ErrNoConsumer (RoleHasConsumer, MUX-145) and a
// response repeating the last one on its pair ErrResponseSuppressed (MUX-175)
// and a message to an inbox at its cap ErrInboxFull (MUX-180).
func Send(session string, m Message) error {
	return sendMessage(session, m, true, false, false)
}

// SendNoCC appends a message to the recipient's inbox and the session log
// without auto-CC to edit. Use for chain intermediate messages, analyst
// notifications, and subscription fan-out where CC would be redundant.
func SendNoCC(session string, m Message) error {
	return sendMessage(session, m, false, false, false)
}

// SendForce is Send with the duplicate/in-flight request guard bypassed —
// the explicit-override path behind `muxcode send --force`, for exactly
// the case the guard cannot see: the pending duplicate is stale and the
// human knows it (a stuck request must never block the message that
// would unstick it). It skips the window-dedup flock, so a concurrent
// non-forced send can race it — acceptable for an explicit human
// override.
func SendForce(session string, m Message) error {
	return sendMessage(session, m, true, true, false)
}

// dropsAsProviderChrome reports whether a message is a pane-derived status
// line rather than composed text, and so must never reach an inbox.
//
// Such a payload does two kinds of damage. It closes the sender's tracked
// task on work that never ran (MUX-154), and it lands in the recipient's
// inbox, where an agent woken with nothing actionable left will paraphrase
// it as its own answer. Live 2026-09-08: the build agent answered three
// consecutive build requests by restating the test agent's status line,
// reporting EXIT=0 for a build it never ran.
//
// The test is LooksLikeProviderChrome, not the broader console-history
// predicate. Borrowing that one swallowed the launch-refusal alert, whose
// text ends "relaunch: muxcode agent launch plan" — a real message naming
// a banner phrase (TestRunAgentLaunch_RefusesWithoutDefinition caught it).
// History rejects anything that is not a work result; the inbox may only
// reject what is not composed text.
//
// Requests are exempt: none is generated from a pane scrape, and dropping
// one would starve a sender waiting on it. Dropping a chrome response only
// leaves its task open for the real answer, which is the correct outcome.
func dropsAsProviderChrome(m Message) bool {
	return m.Type != "request" && LooksLikeProviderChrome(m.Payload)
}

// isLoopingSelfSend reports whether a message is an accidental self-addressed
// message (from == to) that would create a notification loop. Such a message
// lands in the sender's own inbox as an "actionable" request, the daemon wakes
// the agent to act on it, the agent can't meaningfully complete its own
// request, and it re-surfaces on every idle cycle.
//
// The startup bootstrap REQUEST is EXEMPT: PreLaunchSetup intentionally seeds
// each agent's inbox with a self-addressed startup request and relies on the
// daemon's re-wake (HasActionableMessages) to keep waking the agent until it
// consumes the message and restores context. That is the one legitimate
// self-send; everything else is an addressing mistake — including the agent's
// own reply to that request, which is self-addressed too. Until 2026-09-09
// the exemption keyed on the action alone, so a `response:startup` rode it
// into the sender's own inbox: a codex test agent acknowledged its own
// acknowledgement every five seconds until the binary was replaced, while
// DetectMessageLoop — alert-only — logged `loop-detected` and stopped
// nothing. Keyed on type as well, the reply
// takes the recordUndeliveredReply branch in sendMessage — correlated, never
// delivered, never CC'd.
func isLoopingSelfSend(m Message) bool {
	return m.From != "" && m.From == m.To && !isStartupBootstrap(m)
}

// isStartupBootstrap reports whether m is the self-addressed request
// PreLaunchSetup seeds at launch — the only self-send the bus delivers.
func isStartupBootstrap(m Message) bool {
	return m.Type == "request" && m.Action == "startup"
}

// FilterLoopingSelfSends drops from an already-read batch the rows Send
// refuses — the consume-side line for a row an older binary delivered or a
// hand-edited inbox holds, so `muxcode inbox` never shows an agent its own
// reply. ConsumeInboxForHook applies the same rule on the codex road.
func FilterLoopingSelfSends(msgs []Message) []Message {
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if !isLoopingSelfSend(m) {
			out = append(out, m)
		}
	}
	return out
}

// acceptReply is the duplicate-reply guard shared by both reply paths. record
// is the caller's write of reply m; it runs unless m is suppressed — a late
// reply to an answered task must not overwrite the recorded outcome.
//
// A task completed by provider chrome is completed but unanswered (MUX-154), so
// suppressing the genuine reply that follows would leave the task's only exit
// its expiry. Such a task is claimed by the first genuine response from its own
// target: under a session-wide claim lock, the reply is stored first and only
// then recorded on the task, so a failed write never points the task at a
// message that does not exist, and a second, contradicting reply is suppressed
// rather than racing the graph's next tick, returning ErrReplySuppressed. The
// claim error is returned — a caller told "sent" must be able to trust the
// task moved. Only a task that
// does not exist is read as "not a tracked reply"; any other read error fails
// closed, since an unreadable task could be an answered one.
func acceptReply(session string, m Message, record func() error) error {
	t, err := ReadTask(session, m.ReplyTo)
	if errors.Is(err, fs.ErrNotExist) {
		return record()
	}
	if err != nil {
		return fmt.Errorf("reply to %s: read task: %w", m.ReplyTo, err)
	}
	if t.Status != TaskCompleted {
		return record()
	}
	unlock, err := lockReplyClaims(session)
	if err != nil {
		return err
	}
	defer unlock()

	t, err = ReadTask(session, m.ReplyTo)
	if err != nil {
		return fmt.Errorf("reply to %s: read task: %w", m.ReplyTo, err)
	}
	if !sendResponseIsNonResult(session, t) || m.Type != "response" ||
		NormalizeBusRole(m.From) != NormalizeBusRole(t.To) {
		fmt.Fprintf(os.Stderr, "  [send] suppressing duplicate reply to already-completed task %s from %s\n", m.ReplyTo, m.From)
		return fmt.Errorf("%s→%s reply to %s: %w", m.From, m.To, m.ReplyTo, ErrReplySuppressed)
	}
	if err := record(); err != nil {
		return err
	}
	if LooksLikeNonResult(m.Payload) {
		return nil
	}
	t.ResponseID = m.ID
	t.ResponseAt = time.Now().Unix()
	return writeTask(session, t)
}

// lockReplyClaims takes the session's reply-claim lock. It lives beside the
// tasks directory, never in it: scanTasks parses every file there as a task.
func lockReplyClaims(session string) (func(), error) {
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(BusDir(session), "reply-claim.lock"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// recordUndeliveredReply logs a self-addressed reply and fires its
// correlation — delivery status plus MarkResponded, exactly what a
// delivered reply triggers — without writing to any inbox. The
// completion record for edit answering a graph node whose reply path
// normalizes back to edit.
func recordUndeliveredReply(session string, m Message) error {
	return acceptReply(session, m, func() error {
		data, err := EncodeMessage(m)
		if err != nil {
			return err
		}
		line := append(data[:len(data):len(data)], '\n')
		if err := CreateDeliveryStatus(session, m); err != nil {
			fmt.Fprintf(os.Stderr, "warning: delivery status creation failed: %v\n", err)
		}
		MarkResponded(session, m.ReplyTo, m.ID)
		logDir := filepath.Dir(LogPath(session))
		if err := os.MkdirAll(logDir, 0755); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "  [send] self-addressed reply recorded for correlation %s (not delivered)\n", m.ReplyTo)
		return appendToFile(LogPath(session), line)
	})
}

// sendMessage is the shared implementation for Send, SendNoCC,
// SendForce, and SendHumanPrompt. humanPrompt marks the one sanctioned
// origin for prompt-role requests — the Prompt surface's own process.
func sendMessage(session string, m Message, autoCC, bypassDupGuard, humanPrompt bool) error {
	// Drop accidental self-addressed messages at the source so the loop is
	// impossible for all providers (non-hook providers already discarded these
	// at wake-up time; Claude/hook agents had no such guard). The startup
	// bootstrap self-send is exempt — see isLoopingSelfSend.
	if isLoopingSelfSend(m) {
		// A self-addressed RESPONSE carrying a correlation id is not a
		// loop — it is a completion record. This happens legitimately
		// when edit answers a daemon-dispatched graph node: the reply
		// target (daemon) normalizes to edit, so the reply comes back
		// self-addressed. Fully dropping it lost the correlation and the
		// node sat "running" until its task timed out (live 2026-08-27:
		// commit-pr-review-loop node c). Record the reply — log line,
		// delivery status, MarkResponded — but deliver nothing: no inbox
		// row, no CC, no wake.
		if m.Type == "response" && m.ReplyTo != "" {
			return recordUndeliveredReply(session, m)
		}
		fmt.Fprintf(os.Stderr, "  [send] dropping self-addressed message %s→%s:%s (self-sends are not delivered)\n",
			m.From, m.To, m.Action)
		return fmt.Errorf("%s→%s:%s: %w", m.From, m.To, m.Action, ErrSelfSendDropped)
	}

	if dropsAsProviderChrome(m) {
		fmt.Fprintf(os.Stderr, "  [send] dropping provider chrome %s→%s:%s (not a message)\n",
			m.From, m.To, m.Action)
		LogLifecycle(session, "info", "bus", "chrome-send-dropped", m.From)
		return fmt.Errorf("%s→%s:%s is provider chrome, not a reply: %w", m.From, m.To, m.Action, ErrSendChrome)
	}

	// Git mutations are user-initiated — enforced HERE, at the one function every
	// send funnels through, not only at the `muxcode send` CLI. The CLI is just
	// one of 30+ callers: daemon event chains, subscriptions, hooks, and the
	// webhook HTTP endpoint all reach the inbox through this path and would
	// otherwise sail straight past a CLI-only gate. The webhook is the sharpest
	// of them — an HTTP POST could order a commit and a push.
	//
	// No legitimate chain or subscription sends a `commit` action (verified in
	// DefaultConfig), so nothing routine is broken by refusing them here.
	// Requests only: a response echoing the action label back to the commit agent
	// (the reply template does exactly that) is not actionable, and refusing it
	// would strand commit's tracked task.
	if m.Type == "request" {
		// Graph dispatches are judged on their gate — see CheckCommitAuthorityForMessage.
		if deny := CheckCommitAuthorityForMessage(session, m); deny != "" {
			fmt.Fprintf(os.Stderr, "  [send] REFUSED %s→%s:%s — %s\n", m.From, m.To, m.Action, deny)
			LogLifecycle(session, "warn", "bus", "commit-authority-refused", m.From)
			return fmt.Errorf("%s", deny)
		}
		if deny := CheckTrackerWriteForMessage(session, m); deny != "" {
			fmt.Fprintf(os.Stderr, "  [send] REFUSED %s→%s:%s — %s\n", m.From, m.To, m.Action, deny)
			LogLifecycle(session, "warn", "bus", "tracker-write-refused",
				fmt.Sprintf("run=%s node=%s %s→%s:%s — %s", m.GraphRun, m.GraphNode, m.From, m.To, m.Action, deny))
			return fmt.Errorf("%s", deny)
		}
	}

	// Prompt requests are human-initiated for the same reason commits are
	// user-initiated — see prompt_authority.go. Enforced here so every
	// send path is covered; only SendHumanPrompt (the surface's own
	// process) carries the humanPrompt mark. Self-sends surviving the
	// loop guard above are the prompt role's own startup bootstrap.
	if m.Type == "request" && !humanPrompt && m.From != m.To {
		if deny := CheckPromptAuthority(m.From, m.To); deny != "" {
			fmt.Fprintf(os.Stderr, "  [send] REFUSED %s→%s:%s — %s\n", m.From, m.To, m.Action, deny)
			LogLifecycle(session, "warn", "bus", "prompt-authority-refused", m.From)
			return fmt.Errorf("%s", deny)
		}
	}

	// Requests only — a worker's response to its requester is its job.
	if m.Type == "request" {
		if deny := CheckGraphNodeAuthority(session, m.From, m.To, m.Action); deny != "" {
			fmt.Fprintf(os.Stderr, "  [send] REFUSED %s→%s:%s — %s\n", m.From, m.To, m.Action, deny)
			LogLifecycle(session, "warn", "bus", "graph-authority-refused", m.From)
			return fmt.Errorf("%s", deny)
		}
	}

	stampMessageOrigin(session, &m, humanPrompt)
	data, err := EncodeMessage(m)
	if err != nil {
		return err
	}
	line := append(data[:len(data):len(data)], '\n')

	// Resolve hosted roles: deliver to the host agent's inbox.
	// The message retains the original To field so the host knows the context.
	inboxRole := WindowForRole(m.To)
	if err := refuseWithoutConsumer(session, m, inboxRole); err != nil {
		return err
	}

	// Ensure inbox directory exists
	inboxDir := filepath.Dir(InboxPath(session, inboxRole))
	if err := os.MkdirAll(inboxDir, 0755); err != nil {
		return err
	}

	// Guard against duplicate requests: prevent identical requests from
	// stacking in the agent's inbox. This is the primary dedup gate and
	// covers ALL send paths (CLI, daemon, chains, subscriptions).
	//
	// Two checks:
	// 1. Inbox check: is the same (from, action) request already pending?
	// 2. Task check: is the agent already working on this sender's task with
	//    the same (to, action)? Another sender's task never counts (MUX-155).
	//
	// Skipped for system actions (loop-detected, compact-recommended, etc.)
	// which naturally repeat and should never be suppressed.
	// Suppressions return ErrSendSuppressed, never nil — a silent skip
	// reads as a delivery to every caller (see the sentinel's doc).
	if m.Type == "request" && !isSystemAction(m.Action) && !bypassDupGuard {
		if HasPendingInboxRequest(session, m.To, m.From, m.Action, m.Payload) {
			fmt.Fprintf(os.Stderr, "  [send] suppressing duplicate request %s→%s:%s (identical request already in inbox)\n",
				m.From, m.To, m.Action)
			return fmt.Errorf("%s→%s:%s identical request already in inbox: %w", m.From, m.To, m.Action, ErrSendSuppressed)
		}
		if HasInFlightTaskForRole(session, m.To, m.From, m.Action) {
			fmt.Fprintf(os.Stderr, "  [send] suppressing duplicate request %s→%s:%s (in-flight task exists)\n",
				m.From, m.To, m.Action)
			return fmt.Errorf("%s→%s:%s in-flight task exists: %w", m.From, m.To, m.Action, ErrSendSuppressed)
		}
	}

	deliver := func() error { return deliverMessage(session, m, line, inboxRole, autoCC) }
	if m.ReplyTo != "" {
		record := deliver
		deliver = func() error { return acceptReply(session, m, record) }
	}
	return withResponseBrake(session, m, deliver)
}

// deliverMessage writes an accepted message everywhere it goes: the recipient
// inbox, the auto-CC copy, delivery tracking, and the session log.
func deliverMessage(session string, m Message, line []byte, inboxRole string, autoCC bool) error {
	// Append to recipient inbox (host inbox for hosted roles), bounded by its cap
	if err := deliverWork(session, inboxRole, m, func() error { return appendCapped(session, inboxRole, line) }); err != nil {
		return fmt.Errorf("%s→%s:%s: %w", m.From, m.To, m.Action, err)
	}

	// Auto-CC to edit: copy messages from auto-CC roles when not already going to edit.
	// Rate-limited to 1 CC per role per 60s to prevent context pressure on edit.
	if autoCC && IsAutoCCRole(m.From) && m.To != "edit" && inboxRole != "edit" && shouldAutoCC(m.From) {
		if err := appendCapped(session, "edit", line); err != nil && !errors.Is(err, ErrInboxFull) {
			fmt.Fprintf(os.Stderr, "warning: auto-CC to edit failed: %v\n", err)
		}
	}

	// Delivery tracking: create "sent" status, mark original as "responded" on reply
	if err := CreateDeliveryStatus(session, m); err != nil {
		fmt.Fprintf(os.Stderr, "warning: delivery status creation failed: %v\n", err)
	}
	if m.ReplyTo != "" {
		// MarkResponded also drains the answered request from the recipient's
		// inbox — replying does not consume it, and a row left actionable gets
		// the agent re-woken for finished work. The drain deliberately lives in
		// MarkResponded rather than here, so the --wait correlation path (which
		// marks a request responded without any reply message) gets it too.
		MarkResponded(session, m.ReplyTo, m.ID)
	}

	// Append to log
	logDir := filepath.Dir(LogPath(session))
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return err
	}
	return appendToFile(LogPath(session), line)
}

// FindMessageByID searches the session log for a message with the given ID.
// Scans the log in reverse for efficiency since recent messages are at the end.
// Returns the message and true if found, or an empty message and false if not.
func FindMessageByID(session, msgID string) (Message, bool) {
	m, ok, _ := LookupMessageByID(session, msgID)
	return m, ok
}

// MessageReached reports whether message id already reached role, wherever a
// send interrupted part-way leaves its trace: role's queue (written first, by
// deliverMessage), its delivery status (written next, and by any consume's
// receipt), or the session log (written last). Queue and status are read under
// role's inbox capacity lock, the one every consume removes a message and
// writes its receipt under, so a consume is wholly before or after the check.
// Any read that fails for a reason other than absence is an error, never "not
// reached": a caller resending on a guess would deliver twice.
func MessageReached(session, role, id string) (bool, error) {
	inboxRole := WindowForRole(role)
	reached := false
	var readErr error
	if err := withInboxCapLock(session, inboxRole, func() error {
		ids, err := queuedIDs(session, inboxRole)
		if err != nil {
			readErr = err
			return nil
		}
		if ids[id] {
			reached = true
			return nil
		}
		switch _, err := os.Stat(DeliveryPath(session, id)); {
		case err == nil:
			reached = true
		case !errors.Is(err, fs.ErrNotExist):
			readErr = err
		}
		return nil
	}); err != nil {
		return false, err
	}
	if reached || readErr != nil {
		return reached, readErr
	}
	_, logged, err := LookupMessageByID(session, id)
	return logged, err
}

// LookupMessageByID is FindMessageByID with the log's read error returned: a
// missing log is no row, an unreadable one is an error, never "not logged".
func LookupMessageByID(session, msgID string) (Message, bool, error) {
	data, err := os.ReadFile(LogPath(session))
	if errors.Is(err, fs.ErrNotExist) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, err
	}
	// Scan lines in reverse (most recent first)
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		// Quick check before full parse
		if !bytes.Contains(line, []byte(msgID)) {
			continue
		}
		msg, err := DecodeMessage(line)
		if err != nil {
			continue
		}
		if msg.ID == msgID {
			return msg, true, nil
		}
	}
	return Message{}, false, nil
}

// EnsureMessageLogged appends m's session-log row unless the log already
// holds its ID: the reconciliation for a send whose inbox write landed and
// whose final log append failed (deliverMessage).
func EnsureMessageLogged(session string, m Message) error {
	if _, ok, err := LookupMessageByID(session, m.ID); err != nil || ok {
		return err
	}
	stampMessageOrigin(session, &m, false)
	data, err := EncodeMessage(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(LogPath(session)), 0755); err != nil {
		return err
	}
	return appendToFile(LogPath(session), append(data, '\n'))
}

// Receive reads and consumes all messages from a role's inbox, writing a true
// consume-ack receipt for each — the agent's OWN runtime read them (Claude via
// `muxcode inbox`, the local harness's AgentLoop, or a caller draining its own
// inbox). Uses atomic rename to avoid losing messages.
//
// A full drain is by definition an in-process read, so the receipt is always
// ReceiptKindAck. A daemon pane injection is NOT an in-process read and must not
// drain the inbox here: it consumes the bounded batch it actually delivered via
// ReceiveDeliveredIDs, which records the weaker `delivered` kind.
//
// The claim-and-read runs under role's inbox capacity lock, like every partial
// consume: all of them share the one `.consuming` path, and two unlocked
// drains — two `muxcode inbox` reads racing — let the second rename the
// emptied inbox over the first's unread `.consuming`, losing its messages.
// MUX-255's integration race read one of five requests exactly once before
// this lock.
func Receive(session, role string) (msgs []Message, err error) {
	claimed := false
	if lockErr := withInboxCapLock(session, role, func() error {
		msgs, claimed, err = drainInboxLocked(session, role)
		return nil
	}); lockErr != nil {
		return nil, lockErr
	}
	if err != nil || !claimed {
		return msgs, err
	}

	// Clear notification state — agent has consumed all messages, start fresh.
	clearNotifiedIDs(session, role)

	return msgs, err
}

// claimInboxLocked takes role's inbox by renaming it to claim, leaving an
// empty inbox for new arrivals; the caller holds role's inbox capacity lock.
// claimed is false when there was no inbox to take.
//
// Any claim file already beside the inbox is first restored to its head
// (recoverStrandedConsuming): every consumer holds this lock while its file
// exists, so one seen here was stranded by a reader that died mid-read, and
// the rename would overwrite it, losing every row it held. A stranded file
// that cannot be restored fails the claim rather than be overwritten.
func claimInboxLocked(session, role, claim string) (claimed bool, err error) {
	if err := recoverStrandedConsuming(session, role); err != nil {
		return false, err
	}
	inbox := InboxPath(session, role)
	if err := os.Rename(inbox, claim); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	_ = touchFile(inbox) // a failure is recovered by the next send recreating it
	return true, nil
}

// drainInboxLocked is Receive's claim, read and receipt; the caller holds
// role's inbox capacity lock. claimed is false when there was no inbox to
// take. The rename makes `.consuming` the only copy, so a read error puts it
// back, and a message whose receipt fails stays queued (receiptConsume).
func drainInboxLocked(session, role string) (msgs []Message, claimed bool, err error) {
	inbox := InboxPath(session, role)
	consuming := inbox + ".consuming"
	if claimed, err = claimInboxLocked(session, role, consuming); !claimed || err != nil {
		return nil, false, err
	}
	all, err := readMessages(consuming)
	if err != nil {
		_ = restoreConsuming(inbox, consuming)
		return nil, true, err
	}
	take := make([]bool, len(all))
	for i := range take {
		take[i] = true
	}
	msgs, err = commitReceiptedClaim(session, role, ReceiptKindAck, inbox, consuming, all, take)
	if err != nil {
		return nil, true, err // the claim stays; the next one restores it whole
	}
	return msgs, true, nil
}

// ReceiveFrom reads and consumes only messages from a specific sender,
// leaving messages from other senders in the inbox.
//
// Delegates to ReceiveFromFunc rather than duplicating the consume/restore
// logic. The two used to be independent copies, which is how the same
// oversized-message bug came to live in both.
func ReceiveFrom(session, role, fromRole string) ([]Message, error) {
	return ReceiveFromFunc(session, role, func(f string) bool {
		return f == fromRole
	})
}

// ReceiveFromFunc reads and consumes only messages where matchFn(m.From)
// returns true, leaving other messages in the inbox. Used by --wait to
// accept responses from both a hosted role and its host agent.
func ReceiveFromFunc(session, role string, matchFn func(string) bool) ([]Message, error) {
	return receiveMatching(session, role, ReceiptKindAck, func(m Message) bool {
		return matchFn(m.From)
	})
}

// ReceiveMatchingFunc consumes only the messages match selects, leaving every
// other message in the inbox, and records the same `acked` receipt as Receive:
// the caller's own runtime is reading them.
//
// ReceiveFromFunc matches on the sender alone, which is too coarse for a
// caller waiting on one specific answer — every response from that role looks
// alike, including provider chrome. This is the seam for "consume exactly the
// message I am waiting for".
func ReceiveMatchingFunc(session, role string, match func(Message) bool) ([]Message, error) {
	return receiveMatching(session, role, ReceiptKindAck, match)
}

// ReceiveDeliveredIDs consumes only the messages whose IDs are in ids, leaving
// every other message in the inbox, and records a verified-inject `delivered`
// receipt for each: the agent's runtime never read them, the daemon just
// confirmed they landed in its TUI.
//
// The daemon's non-hook (OpenCode/Codex) wake-up injects a bounded batch per
// cycle (see BoundWakeUpBatch), so it must consume exactly the batch it
// delivered: draining the whole inbox here would discard the remainder it never
// showed the agent.
func ReceiveDeliveredIDs(session, role string, ids map[string]bool) ([]Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return receiveMatching(session, role, ReceiptKindDelivered, func(m Message) bool {
		return ids[m.ID]
	})
}

// receiveMatching is the shared partial-consume core: it atomically claims the
// inbox, consumes the messages match selects — writing a receipt of the given
// kind for each — and writes the unmatched remainder back.
//
// The receipt kind is the caller's assertion of HOW the message was received:
// ReceiptKindAck for a genuine in-process read (a --wait sender draining its
// reply), ReceiptKindDelivered for the daemon's verified pane injection. An
// empty kind writes no receipt: a retraction removes rows nobody received.
//
// Both partial-consume callers share this core deliberately. They were once
// independent copies, which is exactly how a single oversized-message bug came
// to live in two places and get fixed in only one.
//
// It runs under role's inbox capacity lock (withInboxCapLock): between taking
// the inbox and writing the rest back the inbox reads empty, and a send
// admitted then would take it past InboxCap once the rest returns (MUX-180).
func receiveMatching(session, role, kind string, match func(Message) bool) (msgs []Message, err error) {
	if lockErr := withInboxCapLock(session, role, func() error {
		msgs, err = receiveMatchingLocked(session, role, kind, match)
		return nil
	}); lockErr != nil {
		return nil, lockErr
	}
	return msgs, err
}

// receiveMatchingLocked is receiveMatching's body; the caller holds the lock.
func receiveMatchingLocked(session, role, kind string, match func(Message) bool) ([]Message, error) {
	inbox := InboxPath(session, role)
	consuming := inbox + ".consuming"

	if claimed, err := claimInboxLocked(session, role, consuming); !claimed || err != nil {
		return nil, err
	}

	all, err := readMessages(consuming)
	if err != nil {
		// Restore rather than remove: a read error here would otherwise
		// destroy both matched and unmatched messages.
		_ = restoreConsuming(inbox, consuming)
		return nil, err
	}

	take := make([]bool, len(all))
	for i, m := range all {
		take[i] = match(m)
	}
	matched, err := commitReceiptedClaim(session, role, kind, inbox, consuming, all, take)
	if err != nil {
		return nil, err
	}

	// Mark consumed message IDs as notified (partial consumption —
	// only these messages are consumed, not the entire inbox).
	if len(matched) > 0 {
		ids := make([]string, 0, len(matched))
		for _, m := range matched {
			ids = append(ids, m.ID)
		}
		addNotifiedIDs(session, role, ids)
	}

	return matched, nil
}

// commitPartialClaim ends a partial consume: rest, the rows it did not take,
// go back to the inbox head (prependToInbox), and only then is the claim
// removed. Until both succeed the claim is the only safe copy, so a failure
// keeps it and is returned — the caller then receipts nothing, and the next
// claim restores every row (recoverStrandedConsuming, merging by ID).
// Unlinking the claim first, with write errors swallowed, lost unrelated
// requests on any crash or failed write.
func commitPartialClaim(inbox, consuming string, rest []Message) error {
	if err := writeBackRows(inbox, rest); err != nil {
		return err
	}
	return os.Remove(consuming)
}

// writeBackRows prepends rows to the inbox head, merging by ID, so writing the
// same rows again is a no-op.
func writeBackRows(inbox string, rows []Message) error {
	if len(rows) == 0 {
		return nil
	}
	var buf []byte
	for _, m := range rows {
		data, err := EncodeMessage(m)
		if err != nil {
			return err
		}
		buf = append(buf, data...)
		buf = append(buf, '\n')
	}
	return prependToInbox(inbox, buf)
}

// commitReceiptedClaim ends a consume that takes msgs from a claim: the rows
// it leaves go back first, so a failed write-back receipts nothing; then each
// taken row is receipted; then the claim commits with every row whose `ack`
// receipt failed kept queued beside the rest, in claim order (receiptConsume).
// A `delivered` receipt that fails keeps nothing — the daemon has already
// injected that batch into the agent's pane, and a kept row is re-injected —
// but ensures the row's session-log entry, the trace MessageReached reads. A
// failure after receipting leaves the claim, and the next claim restores
// every row — a receipted one is read again, never lost without a trace.
func commitReceiptedClaim(session, role, kind, inbox, consuming string, all []Message, take []bool) ([]Message, error) {
	var rest, matched []Message
	for i, m := range all {
		if take[i] {
			matched = append(matched, m)
		} else {
			rest = append(rest, m)
		}
	}
	if err := writeBackRows(inbox, rest); err != nil {
		return nil, err
	}
	if kind == "" {
		return matched, os.Remove(consuming)
	}
	taken, failed := receiptConsume(session, role, kind, matched)
	if kind != ReceiptKindAck {
		for _, m := range failed {
			if err := EnsureMessageLogged(session, m); err != nil {
				LogLifecycle(session, "warn", "bus", "receipt-write-failed",
					fmt.Sprintf("%s: %s injected with no receipt and no log row: %v", role, m.ID, err))
			}
		}
		taken, failed = matched, nil
	}
	if len(failed) == 0 {
		return taken, os.Remove(consuming)
	}
	kept := make(map[string]bool, len(failed))
	for _, m := range failed {
		kept[m.ID] = true
	}
	var stay []Message
	for i, m := range all {
		if !take[i] || kept[m.ID] {
			stay = append(stay, m)
		}
	}
	if err := commitPartialClaim(inbox, consuming, stay); err != nil {
		return nil, err
	}
	return taken, nil
}

// ConsumeByID removes a single message from a role's inbox by message ID,
// leaving every other message untouched, and writes a true consume-ack receipt
// for it. Returns whether the message was found and removed.
//
// Used by Send() to drain a request the agent has just ANSWERED: replying does
// not otherwise consume the request row, so it stays actionable forever, the
// daemon keeps waking the agent for work it already finished, and the agent
// answers again (the duplicate-response echo).
//
// Keying on message ID (rather than sender/action) is deliberate: an auto-CC
// copy of a request addressed to another agent lives in edit's inbox with the
// same From/Action, and must never be collaterally removed. Missing message,
// missing inbox, and an already-consumed row are all ordinary no-ops, not errors.
// Like receiveMatching it holds role's inbox capacity lock across taking the
// inbox and writing the rest back. Unlike the reads, it drops the row even when
// its receipt fails (logged): every caller removes a message already answered
// or withdrawn, whose status already records it, and a kept row would stay
// actionable.
func ConsumeByID(session, role, msgID string) (found bool, err error) {
	if msgID == "" {
		return false, nil
	}
	if lockErr := withInboxCapLock(session, role, func() error {
		found, err = consumeByIDLocked(session, role, msgID)
		return nil
	}); lockErr != nil {
		return false, lockErr
	}
	return found, err
}

// consumeByIDLocked is ConsumeByID's body; the caller holds the lock.
func consumeByIDLocked(session, role, msgID string) (bool, error) {
	inbox := InboxPath(session, role)
	consuming := inbox + ".consuming-id"

	if claimed, err := claimInboxLocked(session, role, consuming); !claimed || err != nil {
		return false, err
	}

	all, err := readMessages(consuming)
	if err != nil {
		// The rename made .consuming-id the only copy — restore rather than
		// drop the whole inbox on a transient read error.
		_ = restoreConsuming(inbox, consuming)
		return false, err
	}

	// Drop EVERY copy of the target ID, not just the first. IDs are unique in
	// practice, but if a row were ever duplicated, keeping one back would leave
	// the request actionable — precisely the lingering-row bug this exists to fix.
	var found bool
	var target Message
	rest := make([]Message, 0, len(all))
	for _, m := range all {
		if m.ID == msgID {
			found, target = true, m
			continue
		}
		rest = append(rest, m)
	}

	if err := commitPartialClaim(inbox, consuming, rest); err != nil {
		return false, err
	}
	if found {
		receiptConsume(session, role, ReceiptKindAck, []Message{target})
	}
	return found, nil
}

// Peek reads messages from a role's inbox without consuming them.
func Peek(session, role string) ([]Message, error) {
	return readMessages(InboxPath(session, role))
}

// HasMessages returns true if the role's inbox has messages.
func HasMessages(session, role string) bool {
	info, err := os.Stat(InboxPath(session, role))
	if err != nil {
		return false
	}
	return info.Size() > 0
}

// HasActionableMessages returns true if the role's inbox contains at least one
// request the role still owes work on. Response and event messages are
// informational — they don't require the agent to do anything. Use this
// instead of HasMessages() for wake-up decisions to prevent echo loops where
// agents keep acknowledging each other's responses.
//
// A request does not count when:
//   - it is accidentally self-addressed: the agent can't complete its own
//     request, so a wake would loop forever (the startup self-send is exempt —
//     see isLoopingSelfSend);
//   - role is not its primary destination: auto-CC copies a request addressed
//     to another agent verbatim into edit's inbox (To stays "review"), and
//     counting it made the daemon re-wake edit indefinitely for a request it
//     can never answer. WindowForRole matches sendMessage's routing, so a
//     hosted request still counts;
//   - it is already answered (IsResponded). MarkResponded drains an answered
//     row, but a row it could not reach kept the daemon waking the agent for
//     finished work — on 2026-08-17 each such wake re-fired build's chain
//     (MUX-009).
func HasActionableMessages(session, role string) bool {
	ids, _ := actionableRequestIDs(session, role)
	return len(ids) > 0
}

// actionableRequestIDs lists the requests HasActionableMessages counts, in
// inbox order. A missing inbox lists none; an unreadable one is an error.
func actionableRequestIDs(session, role string) ([]string, error) {
	msgs, err := Peek(session, role)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range msgs {
		if m.Type != "request" || isLoopingSelfSend(m) || WindowForRole(m.To) != role || IsResponded(session, m.ID) {
			continue
		}
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// PendingRequests is the work role owes: unread, the actionable requests
// still in its inbox (HasActionableMessages), and unanswered, the tasks
// addressed to it that it consumed — a receipt proves it — and never
// answered, which no inbox read shows (diagnose's consumed-unanswered).
// The frozen-agent watchdog needs one or the other before it calls a static
// pane frozen (MUX-241). An inbox or task list that cannot be read is an
// error, never "nothing owed".
func PendingRequests(session, role string) (unread, unanswered []string, err error) {
	return NewPendingWork(session).For(role)
}

// owedAfterTimeoutSecs is how long a task that timed out unanswered still
// counts as owed. checkTrackedTasks times a task out at its allowance (600 s
// by default) whether or not the addressee is still on it, so an agent that
// froze several minutes into a consumed request would otherwise lose its
// pending-work signal before the freeze threshold elapsed.
const owedAfterTimeoutSecs = 3600

// owedTask reports whether t is still owed by its addressee: in flight, or
// timed out on its own clock within owedAfterTimeoutSecs of its send. A task
// a relaunch cleared (ClearedBy) or that a relaunch or graph cancel withdrew
// (Withdrawn, whether before or after it timed out) is not owed: the fresh
// instance never saw it, or nobody wants the answer.
func owedTask(t Task, now int64) bool {
	switch {
	case t.Status == TaskInFlight:
		return true
	case t.Status != TaskTimedOut, t.ClearedBy != "", t.Withdrawn != "":
		return false
	}
	return now-t.SentAt < owedAfterTimeoutSecs
}

// PendingWork answers PendingRequests for many roles from one snapshot: the
// tasks are listed once, on first use, and indexed by destination window, and
// each role's answer is computed once. A watchdog sweep asking for every
// role, then again for its drain checks, reads the task files once instead of
// once per question. Not safe for concurrent use.
type PendingWork struct {
	session string
	byRole  map[string][]Task
	loaded  bool
	listErr error
	answers map[string]pendingAnswer
}

type pendingAnswer struct {
	unread, unanswered []string
	err                error
}

// NewPendingWork starts an empty snapshot for session.
func NewPendingWork(session string) *PendingWork {
	return &PendingWork{session: session, answers: map[string]pendingAnswer{}}
}

// For is PendingRequests for role, from the snapshot.
func (p *PendingWork) For(role string) (unread, unanswered []string, err error) {
	if a, ok := p.answers[role]; ok {
		return a.unread, a.unanswered, a.err
	}
	if !p.loaded {
		p.loaded = true
		p.byRole = map[string][]Task{}
		tasks, unreadable, err := scanTasks(p.session, "")
		if err == nil && len(unreadable) > 0 {
			err = unreadable[0]
		}
		p.listErr = err
		now := time.Now().Unix()
		for _, t := range tasks {
			if owedTask(t, now) {
				w := WindowForRole(t.To)
				p.byRole[w] = append(p.byRole[w], t)
			}
		}
	}
	a := pendingAnswer{err: p.listErr}
	unread, err = actionableRequestIDs(p.session, role)
	if err != nil {
		a.err = fmt.Errorf("inbox of %s: %w", role, err)
	} else if a.err != nil {
		a.err = fmt.Errorf("task list: %w", a.err)
	}
	queued := map[string]bool{}
	for _, id := range unread {
		queued[id] = true
	}
	for _, t := range p.byRole[role] {
		if queued[t.ID] || IsResponded(p.session, t.ID) {
			continue
		}
		if _, received := ReadReceipt(p.session, t.ID); received {
			unanswered = append(unanswered, t.ID)
		}
	}
	a.unread, a.unanswered = unread, unanswered
	p.answers[role] = a
	return a.unread, a.unanswered, a.err
}

// HasOwedReply reports whether role's inbox holds a response to a request
// role itself sent. Unlike a CC or an event, the sender is waiting on it: a
// graph worker that delegates and ends its turn makes progress only when that
// reply is read, so an unread one is a delivery failure, not noise.
func HasOwedReply(session, role string) bool {
	msgs, err := Peek(session, role)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if m.Type == "response" && m.ReplyTo != "" && MessageIDSender(m.ReplyTo) == role {
			return true
		}
	}
	return false
}

// MessageIDSender returns the sender embedded in a message id
// ("<unix>-<from>-<hex>"), or "" when id does not have that shape. Roles may
// contain hyphens ("spawn-a4928558", "pr-read"), so only the first and last
// segments are cut.
func MessageIDSender(id string) string {
	first := strings.Index(id, "-")
	last := strings.LastIndex(id, "-")
	if first < 0 || last <= first+1 {
		return ""
	}
	return id[first+1 : last]
}

// InboxCount returns the number of messages in a role's inbox.
func InboxCount(session, role string) int {
	data, err := os.ReadFile(InboxPath(session, role))
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) > 0 {
			count++
		}
	}
	return count
}

// AppendToInbox writes a message directly to a role's inbox without
// delivery tracking, auto-CC, or notify. Used to restore unconsumed
// messages after filtered consumption.
func AppendToInbox(session, role string, m Message) error {
	data, err := EncodeMessage(m)
	if err != nil {
		return err
	}
	line := append(data[:len(data):len(data)], '\n')
	return appendToFile(InboxPath(session, role), line)
}

// appendToFile appends data to a file, creating it if necessary.
func appendToFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(data)
	return err
}

// touchFile creates an empty file if it doesn't exist.
func touchFile(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	return f.Close()
}

// readMessages reads and parses all JSONL messages from a file.
// decodeMessageLines parses newline-delimited JSON messages from data,
// skipping blank and malformed lines.
//
// Deliberately splits on newlines directly instead of using bufio.Scanner.
// Scanner caps a single token at bufio.MaxScanTokenSize (64KB) and returns
// ErrTooLong for anything larger, which aborts the entire scan — not just the
// oversized line. Agent replies carrying build logs or test output routinely
// exceed 64KB, and that error caused callers to discard the whole inbox.
// data is already fully in memory here, so splitting adds no allocation
// overhead (the lines are views into data) and imposes no length limit.
func decodeMessageLines(data []byte) []Message {
	var msgs []Message
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		m, err := DecodeMessage(line)
		if err != nil {
			continue // skip malformed lines
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func readMessages(path string) ([]Message, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return decodeMessageLines(data), nil
}

// restoreConsuming puts an unread .consuming file back into the inbox after a
// failed read. The Receive* functions rename the inbox to .consuming before
// parsing, which makes .consuming the only copy of those messages — removing
// it on a read error silently loses them (the caller reports an error and the
// agent never sees the message again). Any messages that arrived during the
// read are preserved and ordered after the restored ones.
//
// Any failure is returned and .consuming is kept: it stays the source until
// the inbox holds its rows. A restore that wrote the inbox but could not
// remove .consuming is safe to repeat — prependToInbox merges by message ID.
func restoreConsuming(inbox, consuming string) error {
	data, err := os.ReadFile(consuming)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := prependToInbox(inbox, data); err != nil {
		return err
	}
	return os.Remove(consuming)
}

// prependToInbox writes data at the head of the inbox, preserving any messages
// that arrived after the caller renamed the inbox away. Callers snapshot the
// inbox via rename, so anything already written back is a new arrival and must
// stay ordered after the messages being restored. The caller holds the inbox
// capacity lock, which every inbox writer takes.
//
// Rows merge by message ID (mergeMessageLines), so a row the inbox already
// holds — a restore retried after its write landed — is not written twice.
// The merge replaces the inbox atomically: an in-place rewrite cut short
// destroyed the newer arrivals. A failed read of the inbox is returned with
// nothing written; read as empty, it would have replaced those arrivals.
func prependToInbox(inbox string, data []byte) error {
	current, err := os.ReadFile(inbox)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return atomicWriteFile(inbox, mergeMessageLines(data, current))
}

// mergeMessageLines returns head's lines then tail's, dropping a line whose
// message ID an earlier line carried. Blank lines are dropped; a line that
// does not decode is kept as it is.
func mergeMessageLines(head, tail []byte) []byte {
	seen := map[string]bool{}
	var out []byte
	for _, chunk := range [][]byte{head, tail} {
		for _, line := range bytes.Split(chunk, []byte{'\n'}) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if m, err := DecodeMessage(line); err == nil && m.ID != "" {
				if seen[m.ID] {
					continue
				}
				seen[m.ID] = true
			}
			out = append(out, line...)
			out = append(out, '\n')
		}
	}
	return out
}
