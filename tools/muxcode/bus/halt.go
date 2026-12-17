package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrHaltRefused wraps every refusal HaltAgent returns before it stops
// anything.
var ErrHaltRefused = errors.New("halt refused")

// ErrHaltTurnUnconfirmed wraps a halt whose work was stopped but whose running
// turn was not seen to end: the agent still read as working after the
// interrupt, or its provider gives no idle evidence to read.
var ErrHaltTurnUnconfirmed = errors.New("halt: the running turn was not confirmed stopped")

// ErrHaltWithdrawn refuses the delivery of a request a halt already stopped.
var ErrHaltWithdrawn = errors.New("request was stopped by a halt")

// haltWithdrawnPrefix opens the Withdrawn reason of every task a halt stops
// ("halt by <actor>"); the graph harvest reads it to park the node
// (haltParked) instead of failing it.
const haltWithdrawnPrefix = "halt by "

// HaltRecord is a role's halted marker, <bus dir>/halted/<role>.json. It
// stands from the halt until the role is next sent work (deliverWork); while
// it stands a relaunch starts the agent fresh (HaltedResume). Nonce tells one
// halt's marker from the next one's.
type HaltRecord struct {
	At    int64    `json:"at"`
	Nonce int64    `json:"nonce"`
	By    string   `json:"by"`
	Tasks []string `json:"tasks,omitempty"`
	Inbox []string `json:"inbox,omitempty"`
}

// HaltResult is what one halt stopped.
type HaltResult struct {
	Tasks       []string // tasks withdrawn
	Inbox       []string // inbox rows removed unread
	Interrupted bool     // the interrupt key reached the pane
	Idle        bool     // the agent read idle within haltIdleWait
}

// The halt's pane reads and waits; tests replace them. Only a Claude TUI gives
// idle evidence: the other providers' IsIdle is constant false.
var (
	haltIdleWait     = 10 * time.Second
	haltIdlePoll     = 250 * time.Millisecond
	haltInterrupt    = func(session, role string) error { return TmuxDismissOverlay(PaneTarget(session, role)) }
	haltIdleEvidence = func(role string) bool { return IsClaudeTUI(ResolveProvider(role)) }
	haltIsIdle       = func(session, role string) bool {
		return ResolveProvider(role).IsIdle(session, role) && !AgentIsWorking(session, role)
	}
)

func haltRecordPath(session, role string) string {
	return filepath.Join(BusDir(session), "halted", role+".json")
}

// haltLock serializes a role's halt with the delivery of work to it
// (deliverWork): while held, no request lands in the role's inbox and no
// halted marker is written or cleared.
func haltLock(session, role string) (unlock func(), err error) {
	path := filepath.Join(BusDir(session), "halted", role+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// wakeHaltLock is the halt lock a listenerless provider's wake (Codex off the
// hook road, OpenCode) holds from reading its inbox batch until the batch is
// typed and consumed. Without it a halt could drain the inbox and type its
// interrupt between the wake's Peek and its send-keys, and the wake would then
// type the withdrawn requests into the pane after the halt.
func wakeHaltLock(session, role string) (unlock func(), err error) {
	unlock, err = haltLock(session, WindowForRole(role))
	if err != nil {
		return nil, fmt.Errorf("halt lock: %w", err)
	}
	return unlock, nil
}

// CheckHaltAuthority returns a deny message unless actor is the user or edit
// (user decision, 2026-12-04). ActorUnknown is neither.
func CheckHaltAuthority(actor string) string {
	if actor == ActorUser || actor == "edit" {
		return ""
	}
	who := actor
	if actor == ActorUnknown || actor == "" {
		who = "an actor that could not be identified"
	}
	return fmt.Sprintf("only the user and edit may halt an agent; %s asked", who)
}

// HaltAgent stops role's work and leaves the agent alive and idle (MUX-243):
// it marks the role halted, withdraws every task the role owes — in flight or
// timed out on its own clock — as "halt by <actor>", removes every row in its
// inbox unread (withdrawing each removed request's task too), and types the
// interrupt key into its pane, then waits up to haltIdleWait for it to read
// idle.
//
// The marker, the withdrawals, the inbox removal and the interrupt key happen
// under haltLock, so they are one cutoff against delivery: work sent before it
// is stopped, work sent after it lands untouched, ends the halt, and starts no
// turn the interrupt could hit. Each removed request is marked withdrawn by id
// (haltWithdrawnFor), so a task its sender creates only after the cutoff is
// born withdrawn. The idle wait runs outside the lock; the final marker
// rewrite happens only while this halt's own marker (its Nonce) still stands,
// so work that ended the halt during the wait is not re-marked.
//
// What it leaves behind is what keeps the work stopped: a relaunch finds no
// inbox row to keep and no task it may re-send (a halted task carries no
// ClearedBy), a graph node whose dispatch it withdrew parks at a gate
// (haltParked), and the launcher drops --resume while the marker stands.
//
// Refused, wrapping ErrHaltRefused and before anything changes: an actor
// other than the user or edit (CheckHaltAuthority, halt-refused row naming
// who asked), an unknown, hosted or spawn role. A turn that did not read idle
// after the interrupt — or a provider with no idle evidence — returns
// ErrHaltTurnUnconfirmed with the work already stopped. The agent-halted row
// names the actor, the role, the tasks and inbox rows stopped, and whether the
// turn was interrupted and the agent read idle.
func HaltAgent(session, role, actor string) (HaltResult, error) {
	if deny := CheckHaltAuthority(actor); deny != "" {
		LogLifecycle(session, "warn", actor, "halt-refused", fmt.Sprintf("%s: %s", role, deny))
		return HaltResult{}, fmt.Errorf("%w: %s", ErrHaltRefused, deny)
	}
	if !IsKnownRole(role) || IsSpawnRole(role) {
		return HaltResult{}, fmt.Errorf("%w: unknown role %q", ErrHaltRefused, role)
	}
	if err := hostedRoleRefusal(role, "halt"); err != nil {
		return HaltResult{}, fmt.Errorf("%w: %v", ErrHaltRefused, err)
	}

	now := time.Now()
	rec := HaltRecord{At: now.Unix(), Nonce: now.UnixNano(), By: actor}
	reason := haltWithdrawnPrefix + actor
	unlock, err := haltLock(session, role)
	if err != nil {
		return HaltResult{}, fmt.Errorf("halt lock: %w", err)
	}
	if err := writeHaltRecord(session, role, rec); err != nil {
		unlock()
		return HaltResult{}, fmt.Errorf("halted marker: %w", err)
	}
	var res HaltResult
	errs := stopOwedWork(session, role, reason, &res)
	interruptErr := haltInterrupt(session, role)
	unlock()

	errs = append(errs, awaitIdle(session, role, interruptErr, &res)...)
	rec.Tasks, rec.Inbox = res.Tasks, res.Inbox
	if err := rewriteOwnHaltRecord(session, role, rec); err != nil {
		errs = append(errs, err)
	}
	detail := fmt.Sprintf("%s: by %s; tasks withdrawn [%s]; inbox removed [%s]; turn interrupted=%s, idle=%s",
		role, actor, strings.Join(res.Tasks, ", "), strings.Join(res.Inbox, ", "), yesNo(res.Interrupted), yesNo(res.Idle))
	if len(errs) > 0 {
		detail += fmt.Sprintf("; incomplete: %v", errors.Join(errs...))
	}
	LogLifecycle(session, "warn", actor, "agent-halted", detail)
	return res, errors.Join(errs...)
}

// stopOwedWork withdraws every task role owes and removes its inbox, each
// removed request marked withdrawn and its task, if any, withdrawn too; a
// request it already consumed whose task is not yet created is marked as well
// (markUntaskedDeliveries). The caller holds haltLock, which CreateTask also
// takes, so a task is published wholly before the cutoff (and withdrawn here)
// or after it (and born withdrawn).
//
// The delivery ledger is the only evidence left of a removed request once its
// inbox row is gone, so it is emptied only when every withdrawal mark in this
// halt was written: a mark that failed leaves the id in the ledger, and the
// next halt marks it (a failed mark is never counted as removed).
func stopOwedWork(session, role, reason string, res *HaltResult) []error {
	var errs []error
	tasks, unreadable, err := scanTasks(session, "")
	if err != nil {
		errs = append(errs, fmt.Errorf("list tasks: %w", err))
	}
	errs = append(errs, unreadable...)
	now := time.Now().Unix()
	withdrawn := map[string]bool{}
	known := make(map[string]Task, len(tasks))
	for _, t := range tasks {
		known[t.ID] = t
	}
	for _, t := range tasks {
		if WindowForRole(t.To) != role {
			continue
		}
		var err error
		switch {
		case owedTask(t, now):
			err = stopTask(session, t.ID, reason)
		case clearedDispatchAwaitingResend(session, t):
			err = withdrawClearedDispatch(session, t.ID, reason)
		default:
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("withdraw task %s: %w", t.ID, err))
			continue
		}
		withdrawn[t.ID] = true
		res.Tasks = append(res.Tasks, t.ID)
	}
	msgs, err := receiveMatching(session, role, "", func(Message) bool { return true })
	if err != nil {
		errs = append(errs, fmt.Errorf("empty inbox: %w", err))
	}
	removed := map[string]bool{}
	markFailed := false
	for _, m := range msgs {
		if err := markHaltWithdrawn(session, m.ID, reason); err != nil {
			errs = append(errs, fmt.Errorf("mark %s withdrawn: %w", m.ID, err))
			markFailed = true
		} else {
			removed[m.ID] = true
		}
		markDeliveryExpired(session, m.ID)
		res.Inbox = append(res.Inbox, m.ID)
		if t, ok := known[m.ID]; ok && !withdrawn[m.ID] && owedTask(t, now) {
			if err := stopTask(session, m.ID, reason); err != nil {
				errs = append(errs, fmt.Errorf("withdraw task %s: %w", m.ID, err))
				continue
			}
			res.Tasks = append(res.Tasks, m.ID)
		}
	}
	return append(errs, markUntaskedDeliveries(session, role, reason, known, removed, markFailed)...)
}

// markUntaskedDeliveries marks withdrawn each request the role's delivery
// ledger holds from the last owedAfterTimeoutSecs that has no task yet and was
// not already marked from the inbox — one the role consumed before the halt,
// whose sender (send --wait, a graph dispatch) is still about to create its
// task. Then, unless keep is set or a mark failed, the ledger is emptied:
// everything in it is now before a cutoff. known is the task scan the caller
// already made under the same lock. An unreadable ledger is an error, never
// "no such work".
func markUntaskedDeliveries(session, role, reason string, known map[string]Task, removed map[string]bool, keep bool) []error {
	path := haltLedgerPath(session, role)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []error{fmt.Errorf("delivery ledger unreadable: %w", err)}
	}
	var errs []error
	since := time.Now().Unix() - owedAfterTimeoutSecs
	for _, line := range ledgerLines(data) {
		id, ts, ok := parseLedgerLine(line)
		if !ok {
			errs = append(errs, fmt.Errorf("delivery ledger line malformed: %q", line))
			continue
		}
		if _, tasked := known[id]; tasked || removed[id] || ts < since {
			continue
		}
		if err := markHaltWithdrawn(session, id, reason); err != nil {
			errs = append(errs, fmt.Errorf("mark %s withdrawn: %w", id, err))
		}
	}
	if len(errs) == 0 && !keep {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("empty delivery ledger: %w", err))
		}
	}
	return errs
}

// clearedDispatchAwaitingResend reports a graph dispatch a relaunch cleared
// (ClearedBy) whose node still runs on it. owedTask counts it as not owed, yet
// continueAfterRelaunch would re-send it — and that new work would end the
// halt with no gate — so a halt withdraws it as well, and haltParked, which the
// harvest asks first, parks the node on it instead.
func clearedDispatchAwaitingResend(session string, t Task) bool {
	if t.Status != TaskTimedOut || t.ClearedBy == "" || t.Withdrawn != "" || t.GraphRun == "" {
		return false
	}
	st, err := ReadNodeStatus(session, t.GraphRun, t.GraphNode)
	return err == nil && st.State == GraphNodeRunning && st.TaskID == t.ID
}

// withdrawClearedDispatch records reason as the Withdrawn of a cleared
// dispatch, overriding the re-send eligibility its ClearedBy gave it.
func withdrawClearedDispatch(session, taskID, reason string) error {
	t, err := ReadTask(session, taskID)
	if err != nil {
		return err
	}
	t.Withdrawn = reason
	return writeTask(session, t)
}

// haltStoppedRequest reports whether a halt stopped request msgID: a
// withdrawal mark for it (an inbox row the halt removed) or a task it
// withdrew. Evidence that cannot be read is an error.
func haltStoppedRequest(session, msgID string) (bool, error) {
	if _, marked, err := haltWithdrawnFor(session, msgID); marked || err != nil {
		return marked, err
	}
	t, err := ReadTask(session, msgID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strings.HasPrefix(t.Withdrawn, haltWithdrawnPrefix), nil
}

func haltLedgerPath(session, role string) string {
	return filepath.Join(BusDir(session), "halted", role+".ledger")
}

// ledgerTrimBytes bounds a role's delivery ledger between halts: past it, an
// append first drops the entries older than owedAfterTimeoutSecs.
const ledgerTrimBytes = 256 << 10

// appendDeliveryLedger records that work msgID is being delivered to role, as
// "<id> <unix>" — the evidence a halt needs of a request consumed before its
// task exists. undo restores the ledger to before the entry — absent if it
// was absent. The caller
// holds haltLock.
func appendDeliveryLedger(session, role, msgID string) (undo func() error, err error) {
	path := haltLedgerPath(session, role)
	size := int64(-1)
	if info, err := os.Stat(path); err == nil {
		if info.Size() > ledgerTrimBytes {
			if err := trimDeliveryLedger(path); err != nil {
				return nil, err
			}
			if info, err = os.Stat(path); err != nil {
				return nil, err
			}
		}
		size = info.Size()
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	_, err = fmt.Fprintf(f, "%s %d\n", msgID, time.Now().Unix())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	undo = func() error {
		if size < 0 {
			return os.Remove(path)
		}
		return os.Truncate(path, size)
	}
	if err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

func trimDeliveryLedger(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	since := time.Now().Unix() - owedAfterTimeoutSecs
	var kept strings.Builder
	for _, line := range ledgerLines(data) {
		if _, ts, ok := parseLedgerLine(line); !ok || ts >= since {
			kept.WriteString(line + "\n")
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(kept.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ledgerLines splits a ledger into its entries; an empty ledger — one a
// rolled-back first delivery truncated to nothing — has none.
func ledgerLines(data []byte) []string {
	if s := strings.TrimSpace(string(data)); s != "" {
		return strings.Split(s, "\n")
	}
	return nil
}

func parseLedgerLine(line string) (id string, ts int64, ok bool) {
	id, rest, found := strings.Cut(line, " ")
	if !found || id == "" {
		return "", 0, false
	}
	ts, err := strconv.ParseInt(rest, 10, 64)
	return id, ts, err == nil
}

func haltWithdrawnPath(session, msgID string) string {
	return filepath.Join(BusDir(session), "halted", "withdrawn", msgID)
}

// markHaltWithdrawn records that a halt stopped request msgID, for CreateTask.
func markHaltWithdrawn(session, msgID, reason string) error {
	path := haltWithdrawnPath(session, msgID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(reason), 0o644)
}

// haltWithdrawnFor returns the reason a halt stopped request msgID; ok is
// false only when no mark exists. A mark that exists but cannot be read, or
// holds no "halt by " reason, is an error — the caller fails closed.
func haltWithdrawnFor(session, msgID string) (reason string, ok bool, err error) {
	data, err := os.ReadFile(haltWithdrawnPath(session, msgID))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, fmt.Errorf("halt withdrawal mark for %s unreadable: %w", msgID, err)
	}
	if reason = string(data); !strings.HasPrefix(reason, haltWithdrawnPrefix) || reason == haltWithdrawnPrefix {
		return "", true, fmt.Errorf("halt withdrawal mark for %s malformed: %q", msgID, reason)
	}
	return reason, true, nil
}

// awaitIdle waits for role to read idle after the interrupt key (interruptErr
// is the key's send error).
func awaitIdle(session, role string, interruptErr error, res *HaltResult) []error {
	if interruptErr != nil {
		return []error{fmt.Errorf("%w: interrupt: %v", ErrHaltTurnUnconfirmed, interruptErr)}
	}
	res.Interrupted = true
	if !haltIdleEvidence(role) {
		return []error{fmt.Errorf("%w: the interrupt was sent, but %s's provider gives no idle evidence to confirm the turn ended", ErrHaltTurnUnconfirmed, role)}
	}
	for deadline := time.Now().Add(haltIdleWait); ; time.Sleep(haltIdlePoll) {
		if res.Idle = haltIsIdle(session, role); res.Idle {
			return nil
		}
		if time.Now().After(deadline) {
			return []error{fmt.Errorf("%w: %s still read as working %s after the interrupt", ErrHaltTurnUnconfirmed, role, haltIdleWait)}
		}
	}
}

// rewriteOwnHaltRecord records what the halt stopped, only while the marker
// standing is this halt's own — work delivered since may have ended it.
func rewriteOwnHaltRecord(session, role string, rec HaltRecord) error {
	unlock, err := haltLock(session, role)
	if err != nil {
		return fmt.Errorf("halt lock: %w", err)
	}
	defer unlock()
	cur, halted, err := ReadHaltRecord(session, role)
	if err != nil || !halted || cur.Nonce != rec.Nonce {
		return nil
	}
	if err := writeHaltRecord(session, role, rec); err != nil {
		return fmt.Errorf("halted marker: %w", err)
	}
	return nil
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func writeHaltRecord(session, role string, rec HaltRecord) error {
	path := haltRecordPath(session, role)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadHaltRecord returns role's halted marker. halted is false only when no
// marker exists. A marker that exists but cannot be read or parsed fails
// closed: halted is true and err says why, since it can only mean a halt.
func ReadHaltRecord(session, role string) (rec HaltRecord, halted bool, err error) {
	data, err := os.ReadFile(haltRecordPath(session, WindowForRole(role)))
	if errors.Is(err, os.ErrNotExist) {
		return HaltRecord{}, false, nil
	}
	if err != nil {
		return HaltRecord{By: ActorUnknown}, true, fmt.Errorf("halted marker unreadable: %w", err)
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return HaltRecord{By: ActorUnknown}, true, fmt.Errorf("halted marker malformed: %w", err)
	}
	return rec, true, nil
}

// IsHalted reports whether role (or the window hosting it) stands halted,
// failing closed on a marker it cannot read.
func IsHalted(session, role string) bool {
	_, halted, _ := ReadHaltRecord(session, role)
	return halted
}

// HaltedResume is the session a launch of role may resume: sessionID, or ""
// while role stands halted (Decision 5) — written as resume-halted. Every
// relaunch road (reload, health restart, resume, kill, the frozen-agent
// watchdog) ends in `muxcode agent launch`, so this one check covers them all.
func HaltedResume(session, role, sessionID string) string {
	if sessionID == "" {
		return ""
	}
	rec, halted, err := ReadHaltRecord(session, role)
	if !halted {
		return sessionID
	}
	detail := fmt.Sprintf("%s: halted by %s — launching fresh, not resuming", role, rec.By)
	if err != nil {
		detail += fmt.Sprintf(" (%v)", err)
	}
	LogLifecycle(session, "info", "launch", "resume-halted", detail)
	return ""
}

// givesWork reports whether m ends a halt of its recipient: a request other
// than the role's own startup or a system action.
func givesWork(m Message) bool {
	return m.Type == "request" && m.Action != "startup" && !isSystemAction(m.Action)
}

// deliverWork appends m's inbox row and, when m gives the role work, records
// it in the role's delivery ledger and ends its halt — all under haltLock, so
// a delivery lands wholly before or wholly after a halt's cutoff. The ledger
// entry is written before the row is exposed: a lock or ledger write that
// fails refuses the delivery (halt-lock-failed, halt-ledger-failed) rather than expose work a
// later halt could not see, and a row that fails to append takes its ledger
// entry back, so a retry is clean.
//
// A request a halt already stopped is refused under the same lock
// (ErrHaltWithdrawn, halt-redelivery-refused): a road that re-sends a request
// under its own id — the idle-task rescue's requeue read its task before the
// halt — would otherwise land it again and end the halt. So is a re-drive
// under a new id (redriveOf) of a dispatch the halt stopped: the graph's
// relaunch re-send reads its cleared task before the halt and sends after.
func deliverWork(session, inboxRole string, m Message, appendRow func() error) error {
	if !givesWork(m) {
		return appendRow()
	}
	unlock, err := haltLock(session, inboxRole)
	if err != nil {
		LogLifecycle(session, "warn", "bus", "halt-lock-failed", fmt.Sprintf("%s: %s (%s): %v", inboxRole, m.Action, m.ID, err))
		return fmt.Errorf("halt lock: %w", err)
	}
	defer unlock()
	for _, id := range []string{m.ID, m.redriveOf} {
		if id == "" {
			continue
		}
		if stopped, err := haltStoppedRequest(session, id); stopped || err != nil {
			LogLifecycle(session, "warn", "bus", "halt-redelivery-refused", fmt.Sprintf("%s: %s (%s) — %s was stopped by a halt (%v)", inboxRole, m.Action, m.ID, id, err))
			return fmt.Errorf("%w: %s", ErrHaltWithdrawn, id)
		}
	}
	undo, err := appendDeliveryLedger(session, inboxRole, m.ID)
	if err != nil {
		LogLifecycle(session, "warn", "bus", "halt-ledger-failed", fmt.Sprintf("%s: %s (%s): %v", inboxRole, m.Action, m.ID, err))
		return fmt.Errorf("delivery ledger: %w", err)
	}
	if err := appendRow(); err != nil {
		if uerr := undo(); uerr != nil {
			LogLifecycle(session, "warn", "bus", "halt-ledger-failed", fmt.Sprintf("%s: %s (%s): undo: %v", inboxRole, m.Action, m.ID, uerr))
		}
		return err
	}
	clearHalt(session, inboxRole, m)
	return nil
}

// clearHalt removes inboxRole's halted marker for the work m; the caller holds
// haltLock.
func clearHalt(session, inboxRole string, m Message) {
	rec, halted, readErr := ReadHaltRecord(session, inboxRole)
	if !halted {
		return
	}
	if err := os.RemoveAll(haltRecordPath(session, inboxRole)); err != nil {
		LogLifecycle(session, "warn", "bus", "halt-clear-failed", fmt.Sprintf("%s: %v", inboxRole, err))
		return
	}
	detail := fmt.Sprintf("%s: halted by %s, now given work: %s→%s:%s (%s)", inboxRole, rec.By, m.From, m.To, m.Action, m.ID)
	if readErr != nil {
		detail += fmt.Sprintf(" (%v)", readErr)
	}
	LogLifecycle(session, "info", "bus", "halt-cleared", detail)
}
