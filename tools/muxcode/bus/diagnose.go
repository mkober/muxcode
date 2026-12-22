package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// --- Phase 1: Data structures and evidence collection ---

// DiagnosticReport is the top-level result of a diagnose run for a single role.
type DiagnosticReport struct {
	Role        string              `json:"role"`
	Session     string              `json:"session"`
	Timestamp   int64               `json:"timestamp"`
	AgentState  AgentStateEvidence  `json:"agent_state"`
	InboxState  InboxStateEvidence  `json:"inbox_state"`
	NotifyState NotifyStateEvidence `json:"notify_state"`
	DaemonState DaemonStateEvidence `json:"daemon_state"`
	// InFlightTasks is a consumer-visible JSON field (`diagnose --json`).
	InFlightTasks []InFlightTaskEvidence `json:"in_flight_tasks"`
	// RescuedTasks is a consumer-visible JSON field (`diagnose --json`, MUX-255).
	RescuedTasks []RescuedTaskEvidence `json:"rescued_tasks,omitempty"`
	// LiveWork is consumer-visible (`diagnose --json`): see reportLiveWork (MUX-270).
	LiveWork string `json:"live_work,omitempty"`
	// TmuxServer is a consumer-visible JSON field (`diagnose --json`, MUX-254).
	TmuxServer TmuxServerEvidence  `json:"tmux_server"`
	Timeline   []TimelineEvent     `json:"timeline"`
	Findings   []DiagnosticFinding `json:"findings"`
}

// TmuxServerEvidence is the tmux server's open-file load — or why it could
// not be read — against the warning share, and the session's open exhaustion
// episodes, one per ceiling (MUX-254).
type TmuxServerEvidence struct {
	Load       *TmuxLoad     `json:"load,omitempty"`
	Unreadable string        `json:"unreadable,omitempty"`
	WarnPct    int           `json:"warn_pct"`
	Episodes   []TmuxEpisode `json:"episodes,omitempty"`
}

// CollectTmuxServer reads the tmux server's load and the session's episodes.
func CollectTmuxServer(session string) TmuxServerEvidence {
	ev := TmuxServerEvidence{WarnPct: TmuxFilesWarnPct(), Episodes: ReadTmuxEpisodes(session)}
	if load, err := readTmuxLoadFn(); err != nil {
		ev.Unreadable = err.Error()
	} else {
		ev.Load = &load
	}
	return ev
}

// InFlightTaskEvidence is one tracked task still in flight to the diagnosed
// role. AnsweredBy names a response that already answers it — by
// correlation or under another request id — or is empty. BlocksWake is the
// shared wake gate's own decision (wakeBlockedByTask): true only for the task
// that withholds an unforced wake right now. Received is a delivery receipt on
// the request (the role read it); Stalled is TaskStalled's verdict; Redrives
// counts the re-drives the retained lifecycle log attributes to this task, by
// the stall watchdog and the graph executor alike — observed attempts, not a
// budget; WatchdogGaveUp is the running daemon's task-stall-giveup row naming
// it, the one proof its watchdog's re-drive budget is spent (MUX-232).
// LiveWork is the role's live background work (LiveBackgroundWork) — a proc,
// a spawn, or a Claude background shell — that the task is likely waiting on;
// empty when none (MUX-253).
type InFlightTaskEvidence struct {
	ID             string `json:"id"`
	From           string `json:"from"`
	Action         string `json:"action"`
	AgeSecs        int64  `json:"age_secs"`
	AnsweredBy     string `json:"answered_by,omitempty"`
	BlocksWake     bool   `json:"blocks_wake"`
	Received       bool   `json:"received"`
	Stalled        bool   `json:"stalled"`
	Redrives       int    `json:"redrives"`
	WatchdogGaveUp bool   `json:"watchdog_gave_up"`
	LiveWork       string `json:"live_work,omitempty"`
}

// RescuedTaskEvidence is an unanswered request to the diagnosed role that the
// daemon's idle rescue re-queued or gave up on — an idle-task-retry or
// idle-task-rescue row naming it — within diagnoseRescueWindowSecs (MUX-255).
// Rescued is true once a rescue row names it: the task was timed out and the
// requester sent no-answer. Received is a delivery receipt on the request.
type RescuedTaskEvidence struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	Action   string `json:"action"`
	Status   string `json:"status"`
	AgeSecs  int64  `json:"age_secs"`
	Rescued  bool   `json:"rescued"`
	Received bool   `json:"received"`
}

// AgentStateEvidence captures the current state of the agent process and pane.
// ResumeSessionID is the session a dead Claude pane's exit banner offers
// (PaneResumeID); empty while alive, for other providers, or once a relaunch
// has followed the banner.
type AgentStateEvidence struct {
	IsIdle           bool   `json:"is_idle"`
	IsAlive          bool   `json:"is_alive"`
	IsStopped        bool   `json:"is_stopped"`
	IsReloading      bool   `json:"is_reloading"`
	Provider         string `json:"provider"`
	SupportsHooks    bool   `json:"supports_hooks"`
	HasPendingInput  bool   `json:"has_pending_input"`
	IsWindowFocused  bool   `json:"is_window_focused"`
	WiderCaptureIdle bool   `json:"wider_capture_idle"`
	PaneLastLine     string `json:"pane_last_line"`
	ResumeSessionID  string `json:"resume_session_id,omitempty"`
	NoConsumer       bool   `json:"no_consumer"`               // nothing can read the role's inbox (RoleHasConsumer, MUX-145)
	ShellReconcile   string `json:"shell_reconcile,omitempty"` // the pane's "N shells still running" checked against the process tree (MUX-241)

	ReloadMarker *ReloadMarkerState `json:"reload_marker,omitempty"` // the role's reload marker, when one is present (MUX-194)
}

// InboxStateEvidence captures inbox contents and message ages.
type InboxStateEvidence struct {
	MessageCount     int              `json:"message_count"`
	ActionableCount  int              `json:"actionable_count"`
	OldestMessageAge int64            `json:"oldest_message_age_secs"`
	NewestMessageAge int64            `json:"newest_message_age_secs"`
	Messages         []MessageSummary `json:"messages"`
}

// MessageSummary is a compact representation of an inbox message for diagnostics.
type MessageSummary struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	Type    string `json:"type"`
	Action  string `json:"action"`
	AgeSecs int64  `json:"age_secs"`
	Preview string `json:"preview"`
}

// NotifyStateEvidence captures the notification pipeline state for a role.
//
// AckDelivery and the receipt fields describe the delivery model actually in
// force. Without them diagnose read every session through the pre-cutover
// pane-scrape model and mistook its own blind spot for a fault — see
// AckDeliveryActive.
type NotifyStateEvidence struct {
	NotifiedIDCount  int   `json:"notified_id_count"`
	UnnotifiedCount  int   `json:"unnotified_count"`
	MarkerAge        int64 `json:"marker_age_secs"`
	IsMarkerStale    bool  `json:"is_marker_stale"`
	TriggerNotifyAge int64 `json:"trigger_notify_age_secs"`
	IsPolling        bool  `json:"is_polling"`
	IsWaiting        bool  `json:"is_waiting"`
	AckDelivery      bool  `json:"ack_delivery_active"`
	ReceiptGapCount  int   `json:"receipt_gap_count"`
	ReceiptGapAge    int64 `json:"receipt_gap_oldest_secs"`
}

// DaemonStateEvidence captures daemon health from the keepalive file, plus
// the build identity the daemon recorded at startup set against the binary
// running diagnose. DaemonBuild is nil when the daemon never recorded one.
type DaemonStateEvidence struct {
	IsAlive          bool  `json:"is_alive"`
	KeepaliveAge     int64 `json:"keepalive_age_secs"`
	IsKeepaliveStale bool  `json:"is_keepalive_stale"`
	DaemonBuild      *Info `json:"daemon_build,omitempty"`
	InstalledBuild   Info  `json:"installed_build"`
}

// DiagnosticFinding describes a detected issue with severity and remediation.
type DiagnosticFinding struct {
	Severity    string   `json:"severity"` // "critical", "warning", "info"
	FailureMode string   `json:"failure_mode"`
	Summary     string   `json:"summary"`
	Evidence    []string `json:"evidence"`
	Remediation []string `json:"remediation"`
}

// --- Phase 2: Timeline event ---

// TimelineEvent represents a lifecycle event with gap annotation.
type TimelineEvent struct {
	Timestamp int64  `json:"timestamp"`
	Event     string `json:"event"`
	Detail    string `json:"detail"`
	GapSecs   int64  `json:"gap_secs,omitempty"`
	GapNote   string `json:"gap_note,omitempty"`
}

// --- Evidence collectors ---

// CollectAgentState gathers agent process and pane state for a role.
func CollectAgentState(session, role string) AgentStateEvidence {
	provider := ResolveProvider(role)
	ev := AgentStateEvidence{
		IsAlive:         IsAgentAlive(session, role),
		IsStopped:       IsAgentStopped(session, role),
		IsReloading:     IsReloading(session, role),
		ReloadMarker:    reloadMarkerEvidence(session, role),
		Provider:        provider.Name(),
		SupportsHooks:   provider.SupportsHooks(),
		HasPendingInput: HasPendingInput(session, role),
		NoConsumer:      !RoleHasConsumer(session, WindowForRole(role)),
	}

	if ev.IsAlive {
		ev.IsIdle = IsAgentIdle(session, role) // only when alive: false would mislead for a dead agent
	} else if IsClaudeTUI(provider) {
		ev.ResumeSessionID, _ = PaneResumeID(session, role)
	}

	// Check window focus state
	ev.IsWindowFocused = IsWindowFocused(session, role)

	// Capture last pane line for display and idle detection fallback
	target := PaneTarget(session, role)
	content, err := TmuxCapturePaneLines(target, 5)
	if err != nil {
		ev.PaneLastLine = "(pane not accessible)"
	} else {
		lines := strings.Split(strings.TrimSpace(content), "\n")
		if len(lines) > 0 {
			ev.PaneLastLine = strings.TrimSpace(lines[len(lines)-1])
		}
	}

	// Wider capture (full pane) to detect ❯ that the standard 8-line
	// IsAgentIdle check may have missed (e.g. long parked text wrapping the
	// prompt out of the window). Used by checkIdleDetectionFailure to
	// distinguish genuine "active" from narrow-capture false negative.
	if !ev.IsIdle && ev.IsAlive {
		wideContent, err := TmuxCapturePaneLines(target, widePaneCaptureLines)
		if err == nil {
			ev.WiderCaptureIdle = PaneShowsRecoverableIdle(wideContent)
			if IsClaudeTUI(provider) {
				if n, ok := paneShellIndicator(wideContent); ok {
					shells, probeErr := diagnoseClaudeShells(session, role)
					ev.ShellReconcile = reconcileShellIndicator(n, shells, probeErr)
				}
			}
		}
	}

	return ev
}

// CollectInboxState gathers inbox message counts and ages for a role.
func CollectInboxState(session, role string) InboxStateEvidence {
	msgs, _ := Peek(session, role)
	now := time.Now().Unix()
	ev := InboxStateEvidence{
		MessageCount: len(msgs),
	}

	if len(msgs) == 0 {
		return ev
	}

	var summaries []MessageSummary
	for _, m := range msgs {
		// Self-addressed messages (from == to, non-startup) are filtered from
		// the daemon's wake-up path and never loop — don't count them as
		// actionable here, or diagnose would falsely report a stuck inbox.
		if m.Type == "request" && !isLoopingSelfSend(m) {
			ev.ActionableCount++
		}
		age := now - m.TS
		preview := m.Payload
		if len(preview) > 60 {
			preview = preview[:60] + "..."
		}
		summaries = append(summaries, MessageSummary{
			ID:      m.ID,
			From:    m.From,
			Type:    m.Type,
			Action:  m.Action,
			AgeSecs: age,
			Preview: preview,
		})
	}
	ev.Messages = summaries

	// Oldest and newest message ages
	ev.OldestMessageAge = now - msgs[0].TS
	ev.NewestMessageAge = now - msgs[len(msgs)-1].TS

	return ev
}

// CollectNotifyState gathers notification pipeline state for a role.
func CollectNotifyState(session, role string) NotifyStateEvidence {
	ev := NotifyStateEvidence{
		MarkerAge:        -1,
		TriggerNotifyAge: -1,
	}

	// Count notified IDs
	notifiedIDs := readNotifiedIDs(session, role)
	ev.NotifiedIDCount = len(notifiedIDs)

	// Count unnotified messages
	unnotified := UnnotifiedMessages(session, role)
	ev.UnnotifiedCount = len(unnotified)

	// Check marker age
	markerPath := notifiedIDsPath(session, role)
	if info, err := os.Stat(markerPath); err == nil {
		age := int64(time.Since(info.ModTime()).Seconds())
		ev.MarkerAge = age
		ev.IsMarkerStale = age > 15
	}

	// Check trigger-notify file age
	triggerPath := TriggerNotifyPath(session, role)
	if info, err := os.Stat(triggerPath); err == nil {
		ev.TriggerNotifyAge = int64(time.Since(info.ModTime()).Seconds())
	}

	// Polling and waiting state
	ev.IsPolling = IsPolling(session, role)
	ev.IsWaiting = IsWaiting(session, role)

	// Receipt evidence — the positive delivery signal under the cutover. The
	// notified-IDs marker above only records that the daemon TRIED; a receipt
	// records that the agent actually got it. Reading only the marker is how a
	// notified-but-never-consumed message registered as fully delivered.
	ev.AckDelivery = AckDeliveryActive(session)
	gap := ReceiptGap(session, role, diagnoseReceiptGapSecs*time.Second)
	ev.ReceiptGapCount = len(gap)
	if len(gap) > 0 {
		now := time.Now().Unix()
		for _, m := range gap {
			if age := now - m.TS; age > ev.ReceiptGapAge {
				ev.ReceiptGapAge = age
			}
		}
	}

	return ev
}

// CollectDaemonState gathers daemon health from the keepalive file.
func CollectDaemonState(session string) DaemonStateEvidence {
	ev := DaemonStateEvidence{
		KeepaliveAge: -1,
	}

	ev.IsAlive = IsDaemonAlive(session, 30)

	data, err := os.ReadFile(DaemonKeepalivePath(session))
	if err == nil {
		var ts int64
		fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &ts)
		if ts > 0 {
			ev.KeepaliveAge = time.Now().Unix() - ts
			ev.IsKeepaliveStale = ev.KeepaliveAge > 30
		}
	}

	ev.InstalledBuild = BuildInfo()
	if build, ok := ReadDaemonVersion(session); ok {
		ev.DaemonBuild = &build
	}

	return ev
}

// CollectEvidence orchestrates all evidence collectors for a role.
func CollectEvidence(session, role string) DiagnosticReport {
	return CollectEvidenceWith(session, role, CollectTmuxServer(session))
}

// CollectEvidenceWith is CollectEvidence with the tmux server's evidence
// supplied: it is server-wide, so a batch over many roles (diagnose --all)
// collects it once — an lsof per role, and a probe timeout per role on an
// unresponsive server, otherwise.
func CollectEvidenceWith(session, role string, tmux TmuxServerEvidence) DiagnosticReport {
	liveWork := LiveBackgroundWork(session, role)
	return DiagnosticReport{
		Role:          role,
		Session:       session,
		Timestamp:     time.Now().Unix(),
		AgentState:    CollectAgentState(session, role),
		InboxState:    CollectInboxState(session, role),
		NotifyState:   CollectNotifyState(session, role),
		DaemonState:   CollectDaemonState(session),
		LiveWork:      liveWork,
		InFlightTasks: collectInFlightTasks(session, role, func() string { return liveWork }),
		RescuedTasks:  CollectRescuedTasks(session, role),
		TmuxServer:    tmux,
	}
}

// CollectInFlightTasks lists the tracked tasks still in flight to role, each
// with any answer already found and whether the wake gate blocks on it.
func CollectInFlightTasks(session, role string) []InFlightTaskEvidence {
	return collectInFlightTasks(session, role, func() string { return LiveBackgroundWork(session, role) })
}

// collectInFlightTasks is CollectInFlightTasks with the live-work answer
// supplied, asked only once a task to role is found.
func collectInFlightTasks(session, role string, live func() string) []InFlightTaskEvidence {
	tasks, _ := ListTasks(session, TaskInFlight)
	blocker, _, blocked := wakeBlockedByTask(session, role)
	now := time.Now().Unix()
	lifecycle, _ := ReadLifecycleLog(session)
	var out []InFlightTaskEvidence
	liveWork, workRead := "", false
	for _, t := range tasks {
		if t.To != role {
			continue
		}
		if !workRead {
			liveWork, workRead = live(), true
		}
		ev := InFlightTaskEvidence{
			ID: t.ID, From: t.From, Action: t.Action, AgeSecs: now - t.SentAt,
			BlocksWake:     blocked && blocker.ID == t.ID,
			Stalled:        TaskStalled(t, now, TaskStallSecs()),
			Redrives:       countTaskRedrives(lifecycle, t.ID),
			WatchdogGaveUp: watchdogGaveUp(lifecycle, t.ID),
			LiveWork:       liveWork,
		}
		ds, dsErr := ReadDeliveryStatus(session, t.ID)
		ev.Received = dsErr == nil && ds.AckedAt > 0
		if dsErr == nil && ds.Status == StatusResponded {
			ev.AnsweredBy = ds.ResponseID
		} else if respID, ok := TaskAnsweredElsewhere(session, t); ok {
			ev.AnsweredBy = respID
		}
		out = append(out, ev)
	}
	return out
}

// diagnoseRescueWindowSecs bounds how far back the idle rescue's rows are read:
// a rescue an hour old is history the operator has already seen, not a loss
// still unexplained.
const diagnoseRescueWindowSecs = 3600

// CollectRescuedTasks lists the unanswered requests to role that the idle
// rescue re-queued or gave up on within diagnoseRescueWindowSecs, oldest row
// first. Rows written before the rescue named its task carry no id and are
// skipped.
func CollectRescuedTasks(session, role string) []RescuedTaskEvidence {
	rows, _ := ReadLifecycleLog(session)
	now := time.Now().Unix()
	rescued := map[string]bool{}
	var ids []string
	for _, r := range rows {
		if r.Event != "idle-task-retry" && r.Event != "idle-task-rescue" {
			continue
		}
		if now-r.TS > diagnoseRescueWindowSecs || !strings.HasPrefix(r.Detail, role+" idle ") {
			continue
		}
		id := rescueRowTaskID(r.Detail)
		if id == "" {
			continue
		}
		if _, seen := rescued[id]; !seen {
			ids = append(ids, id)
		}
		rescued[id] = rescued[id] || r.Event == "idle-task-rescue"
	}
	var out []RescuedTaskEvidence
	var roleLog []Message
	logRead := false
	for _, id := range ids {
		t, err := ReadTask(session, id)
		if err != nil || t.Status == TaskCompleted {
			continue
		}
		ds, dsErr := ReadDeliveryStatus(session, id)
		if dsErr == nil && ds.Status == StatusResponded {
			continue
		}
		if !logRead {
			roleLog, logRead = readLogForRole(session, role, 200), true
		}
		if _, answered := taskAnsweredIn(session, t, roleLog); answered {
			continue
		}
		out = append(out, RescuedTaskEvidence{
			ID: id, From: t.From, Action: t.Action, Status: t.Status, AgeSecs: now - t.SentAt,
			Rescued: rescued[id], Received: dsErr == nil && ds.AckedAt > 0,
		})
	}
	return out
}

// IdleRescueRowDetail is the detail of the daemon's idle-task-retry row, or
// its idle-task-rescue row once the retry is exhausted. It ends with the task
// id, which rescueRowTaskID reads back — the two share this one format.
func IdleRescueRowDetail(t Task, idleSecs int64, exhausted bool) string {
	if exhausted {
		return fmt.Sprintf("%s idle with unresponded task %s from %s (idle %ds, retry exhausted, task %s)",
			t.To, t.Action, t.From, idleSecs, t.ID)
	}
	return fmt.Sprintf("%s idle with unresponded task %s from %s — re-queuing (idle %ds, task %s)",
		t.To, t.Action, t.From, idleSecs, t.ID)
}

// IdleRescueRowIDs returns the task IDs the lifecycle log holds an
// idle-task-rescue row for — the terminal evidence CollectRescuedTasks reads —
// in one read. An unreadable log is an error, never "none".
func IdleRescueRowIDs(session string) (map[string]bool, error) {
	rows, err := ReadLifecycleLog(session)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, r := range rows {
		if r.Event == "idle-task-rescue" {
			if id := rescueRowTaskID(r.Detail); id != "" {
				ids[id] = true
			}
		}
	}
	return ids, nil
}

// rescueRowTaskID is the task id an idle-task-retry or idle-task-rescue row
// ends with (", task <id>)"), or "" for a row that names none.
func rescueRowTaskID(detail string) string {
	const marker = ", task "
	i := strings.LastIndex(detail, marker)
	if i < 0 {
		return ""
	}
	return strings.TrimSuffix(detail[i+len(marker):], ")")
}

// --- Phase 2: Lifecycle timeline analysis ---

// roleRelevantEvents lists lifecycle event types that are relevant for
// per-role diagnosis. Events must mention the role in their detail.
//
// Every wake-family name below must be one the code actually emits. The
// original list carried "idle-wake" and "startup-wake" and nothing else from
// that family, which left the successful-delivery events invisible to the
// timeline while the failures stayed visible — the timeline could only ever
// render a delivery pipeline that was losing.
var roleRelevantEvents = map[string]bool{
	"idle-wake":                 true,
	"idle-response-wake":        true,
	"idle-combined-wake":        true,
	"idle-task-retry":           true,
	"idle-transition":           true,
	"inbox-notify":              true,
	"startup-wake":              true,
	"startup-wake-full":         true,
	"startup-wake-enter":        true,
	"startup-wake-provider":     true,
	"startup-wake-failed":       true,
	"wake-full":                 true,
	"wake-enter":                true,
	"wake-provider":             true,
	"wake-failed":               true,
	"watchdog-force-deliver":    true,
	"delivery-gap":              true,
	"idle-task-rescue":          true,
	"idle-task-rescue-declined": true, // not in wakeEvents: a declined rescue wakes nothing
	"agent-down":                true,
	"send-no-consumer":          true,
	"mass-agent-exit":           true,
	"agent-restarting":          true,
	"agent-recovered":           true,
	"compact-inject":            true,
	"reload-start":              true,
	"reload-complete":           true,
	"permission-blocked":        true,
	"permission-block-cleared":  true,
	"agent-definitionless":      true,
	"definition-reload":         true,
	"definition-reload-giveup":  true,
	"definition-restored":       true,
	"launch-refused":            true,
	"agent-down-snapshot":       true,
}

// wakeEvents are the lifecycle events that count as "the agent was woken" when
// resolving an inbox-notify. Delivery has more than one emitter — the idle
// sweep, the combined deferred delivery, the startup path, the mode-switch
// path, the force-deliver watchdog — and matching only the literal "idle-wake"
// treated every one of the others as a miss.
var wakeEvents = map[string]bool{
	"idle-wake":              true,
	"idle-response-wake":     true,
	"idle-combined-wake":     true,
	"idle-task-retry":        true,
	"idle-task-rescue":       true,
	"startup-wake":           true,
	"startup-wake-full":      true,
	"startup-wake-enter":     true,
	"startup-wake-provider":  true,
	"wake-full":              true,
	"wake-enter":             true,
	"wake-provider":          true,
	"watchdog-force-deliver": true,
}

// isWakeEvent reports whether a timeline event represents a delivery to the
// agent, satisfying a preceding inbox-notify.
func isWakeEvent(event string) bool {
	return wakeEvents[event]
}

// BuildTimeline reads recent lifecycle events for a role and annotates gaps
// in the expected notification chain (inbox-notify -> idle-wake).
// Reads all lifecycle entries (no pre-limit) because role-relevant events
// may be sparse among entries for other roles.
func BuildTimeline(session, role string, limit int) []TimelineEvent {
	entries, err := FilterLifecycleLog(session, LifecycleFilterOpts{})
	if err != nil {
		return nil
	}

	var events []TimelineEvent
	for _, e := range entries {
		// Include events that mention this role or are globally relevant
		if !isRoleRelevantEvent(e, role) {
			continue
		}
		events = append(events, TimelineEvent{
			Timestamp: e.TS,
			Event:     e.Event,
			Detail:    e.Detail,
		})
	}

	// Trim to requested limit (keep most recent)
	if len(events) > limit {
		events = events[len(events)-limit:]
	}

	// Annotate gaps between expected event pairs. Skipped under the delivery-ack
	// cutover: there, no daemon wake is EXPECTED to follow an inbox-notify at
	// all (the agent pulls its own inbox and receipts are the delivery
	// evidence), so every notify would be annotated as a failure on a healthy
	// session. That is precisely the false evidence the report used to render.
	if !AckDeliveryActive(session) {
		annotateGaps(events, role)
	}

	return events
}

// isRoleRelevantEvent returns true if a lifecycle entry is relevant to the
// given role. Checks if the event type is role-relevant and the detail
// mentions the role name.
func isRoleRelevantEvent(e LifecycleEntry, role string) bool {
	if !roleRelevantEvents[e.Event] {
		return false
	}
	return strings.Contains(e.Detail, role)
}

// annotateGaps scans the timeline for missing idle-wake events after
// inbox-notify events. If inbox-notify fires but no idle-wake follows within
// 10 seconds, a gap note is added.
func annotateGaps(events []TimelineEvent, role string) {
	for i := 0; i < len(events); i++ {
		if events[i].Event != "inbox-notify" {
			continue
		}
		notifyTS := events[i].Timestamp

		// Look for a wake within 10 seconds
		foundWake := false
		for j := i + 1; j < len(events); j++ {
			gap := events[j].Timestamp - notifyTS
			if gap > 10 {
				break // past the expected window
			}
			if isWakeEvent(events[j].Event) {
				foundWake = true
				events[j].GapSecs = gap
				break
			}
		}

		if !foundWake {
			// Check if there's a subsequent event to show what happened instead
			if i+1 < len(events) {
				gap := events[i+1].Timestamp - notifyTS
				events[i+1].GapSecs = gap
				events[i+1].GapNote = fmt.Sprintf("expected a wake within 10s of inbox-notify, got %s after %ds", events[i+1].Event, gap)
			} else {
				// No subsequent event at all
				events[i].GapNote = "inbox-notify with no subsequent wake"
			}
		}
	}
}

// CountRepeatedFailures counts inbox-notify events with no following wake in
// the timeline. Used to quantify notification failures.
//
// Only meaningful when a daemon wake is the expected delivery mechanism —
// callers must gate on the delivery model (see checkDaemonNotWaking), or a
// healthy post-cutover session reads as one failure per notify.
func CountRepeatedFailures(events []TimelineEvent) int {
	count := 0
	for i := 0; i < len(events); i++ {
		if events[i].Event != "inbox-notify" {
			continue
		}
		notifyTS := events[i].Timestamp

		foundWake := false
		for j := i + 1; j < len(events); j++ {
			gap := events[j].Timestamp - notifyTS
			if gap > 10 {
				break
			}
			if isWakeEvent(events[j].Event) {
				foundWake = true
				break
			}
		}
		if !foundWake {
			count++
		}
	}
	return count
}

// --- Phase 3: Diagnostic checks ---

// DiagnosticCheck is a function that inspects a report and returns a finding
// if a known failure mode is detected. Returns nil if no issue found.
type DiagnosticCheck func(report *DiagnosticReport) *DiagnosticFinding

// diagnoseReceiptGapSecs is how long an inbox message may sit without a receipt
// before diagnose counts it as un-delivered. Matches the daemon's own
// pollHealthGapSecs so the two agree on what "stuck" means.
const diagnoseReceiptGapSecs = 45

// diagnoseStuckInboxSecs is the age past which an unconsumed actionable message
// is treated as a hard anomaly that the report must explain. Deliberately well
// above the receipt-gap threshold: an agent legitimately mid-turn will consume
// its inbox long before this.
const diagnoseStuckInboxSecs = 120

// diagnosticChecks is the ordered list of failure-mode detectors.
// They run in priority order — most critical first.
//
// checkUnexplainedEvidence MUST stay last: it is the verdict-consistency
// backstop and reads the findings the earlier checks produced.
var diagnosticChecks = []DiagnosticCheck{
	checkDaemonDead,
	checkAgentDown,
	checkResumableSession,
	checkStaleNotifiedIDs,
	checkMissedSendKeys,
	checkIdleDetectionFailure,
	checkNoConsumer,
	checkReceiptGap,
	checkDaemonNotWaking,
	checkPostRestartWakeGap,
	checkProviderMismatch,
	checkReloadMarkerStuck,
	checkPendingInputBlocking,
	checkWakeBlockedByTask,
	checkConsumedUnanswered,
	checkRescuedUnanswered,
	checkActiveWithStaleMessages,
	checkNoActionableMessages,
	checkDaemonVersionMismatch,
	checkTmuxServerLoad,
	checkUnexplainedEvidence,
}

// checkTmuxServerLoad reports a tmux server at or near a ceiling (MUX-254):
// an open exhaustion episode on either ceiling, or a load at or past the
// warning share. New panes, windows and workers fail there, each as an
// unexplained error. Any exhausted ceiling makes it critical and leads the
// summary; each ceiling involved contributes its remedies.
func checkTmuxServerLoad(report *DiagnosticReport) *DiagnosticFinding {
	ts := report.TmuxServer
	near := ts.Load != nil && ts.Load.Pct() >= ts.WarnPct
	if len(ts.Episodes) == 0 && !near {
		return nil
	}
	f := &DiagnosticFinding{Severity: "warning", FailureMode: "tmux-exhaustion"}
	var ceilings []string
	for _, ep := range ts.Episodes {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Episode: %s %s since %s — %s",
			ep.Ceiling, ep.Level, time.Unix(ep.Since, 0).Format("15:04:05"), ep.Detail))
		if ep.Level == TmuxLevelExhausted {
			f.Severity = "critical"
			ceilings = append([]string{ep.Ceiling}, ceilings...)
		} else {
			ceilings = append(ceilings, ep.Ceiling)
		}
	}
	if near && !slices.Contains(ceilings, TmuxCeilingFiles) {
		ceilings = append(ceilings, TmuxCeilingFiles)
	}
	if ts.Load != nil {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Load: %s; warns at %d%%", ts.Load, ts.WarnPct))
	} else {
		f.Evidence = append(f.Evidence, "Load: unreadable — "+ts.Unreadable)
	}
	f.Summary = "tmux is at or near the " + strings.Join(ceilings, " and the ") + " — new panes, windows and workers fail"
	for _, c := range ceilings {
		f.Remediation = append(f.Remediation, strings.Split(TmuxCeilingRemedies(c), "; ")...)
	}
	return f
}

// RunDiagnostics executes all diagnostic checks and populates report.Findings.
//
// While the role has no consumer, a finding that prescribes `muxcode deliver`
// is dropped: it would inject into a pane that does not exist, and its
// evidence is the no-consumer finding's to explain (MUX-145).
func RunDiagnostics(report *DiagnosticReport) {
	for _, check := range diagnosticChecks {
		finding := check(report)
		if finding == nil || (report.AgentState.NoConsumer && prescribesDeliver(finding)) {
			continue
		}
		report.Findings = append(report.Findings, *finding)
	}
}

func prescribesDeliver(f *DiagnosticFinding) bool {
	for _, r := range f.Remediation {
		if strings.Contains(r, "muxcode deliver ") {
			return true
		}
	}
	return false
}

// checkDaemonDead detects when the daemon keepalive is stale (>30s).
func checkDaemonDead(report *DiagnosticReport) *DiagnosticFinding {
	if !report.DaemonState.IsKeepaliveStale {
		return nil
	}
	evidence := []string{
		fmt.Sprintf("Keepalive age: %ds (stale threshold: 30s)", report.DaemonState.KeepaliveAge),
	}
	if report.DaemonState.KeepaliveAge < 0 {
		evidence = []string{"No keepalive file found — daemon may never have started"}
	}
	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "daemon-dead",
		Summary:     "Daemon is not running — no agent will receive notifications",
		Evidence:    evidence,
		Remediation: []string{
			"Restart daemon: muxcode watch &",
			"Check daemon logs: muxcode lifecycle show --event daemon-start",
		},
	}
}

// checkStaleNotifiedIDs detects when the agent is idle with unnotified
// messages and the notification marker is stale (>15s).
func checkStaleNotifiedIDs(report *DiagnosticReport) *DiagnosticFinding {
	if !report.AgentState.IsIdle {
		return nil
	}
	if report.NotifyState.UnnotifiedCount == 0 {
		return nil
	}
	if !report.NotifyState.IsMarkerStale {
		return nil
	}
	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "stale-notified-ids",
		Summary:     "Agent is idle with unnotified messages and stale notification marker",
		Evidence: []string{
			fmt.Sprintf("Agent is idle (at prompt)"),
			fmt.Sprintf("%d unnotified message(s) in inbox", report.NotifyState.UnnotifiedCount),
			fmt.Sprintf("Notification marker age: %ds (stale >15s)", report.NotifyState.MarkerAge),
		},
		Remediation: []string{
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s --force", report.Role),
			fmt.Sprintf("Or clear stale notification state: muxcode notify --clear %s", report.Role),
		},
	}
}

// checkMissedSendKeys detects when idle-wake was logged but the agent is
// still idle with unconsumed inbox messages.
func checkMissedSendKeys(report *DiagnosticReport) *DiagnosticFinding {
	if !report.AgentState.IsIdle {
		return nil
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}

	// Look for a recent wake in the timeline
	hasRecentWake := false
	for _, ev := range report.Timeline {
		if isWakeEvent(ev.Event) {
			hasRecentWake = true
			break
		}
	}
	if !hasRecentWake {
		return nil
	}

	return &DiagnosticFinding{
		Severity:    "warning",
		FailureMode: "missed-send-keys",
		Summary:     "Send-keys injection was logged but agent did not process it (TUI redraw race)",
		Evidence: []string{
			"idle-wake event found in timeline",
			fmt.Sprintf("Agent is still idle with %d actionable message(s)", report.InboxState.ActionableCount),
			"Send-keys may have been dropped by Claude Code TUI redraw",
		},
		Remediation: []string{
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s --force", report.Role),
			"Retry will happen automatically after 15s (notifyRetryInterval)",
		},
	}
}

// PaneShowsRecoverableIdle reports whether captured pane content shows an agent
// genuinely parked at a prompt the daemon could deliver to — not a prompt
// rendered mid-turn.
//
// The thinking check is the load-bearing half, and omitting it is not a
// cosmetic gap. Claude Code renders ❯ in its input box at ALL times, including
// while a turn runs, so a bare prompt scan reports every WORKING agent as
// "likely idle". That fired a false critical idle-detection-failure whose own
// remediation — `muxcode deliver <role> --force` — injects into the running
// turn and kills it ("Interrupted · What should Claude do instead?"). The
// diagnostic thus manufactured the breakage it claimed to have found, and the
// wreckage read as fresh evidence for the phantom.
//
// Mirrors ClaudeCodeProvider.IsIdle's order (thinking first, then prompt scan)
// so diagnose and the daemon share one definition of "idle" instead of
// diagnose re-implementing half of it and drifting.
//
// Prompt scan runs over the FULL content (the ❯ may have scrolled past the live
// region after a big tool-output block), but the thinking check runs only over
// the live TAIL. "Thinking" is a CURRENT-STATE property: Claude Code's live
// activity — the "✻ Fermenting…" spinner and its "· esc to interrupt ·" counter
// — always renders in the bottom few lines, just above the composer and footer.
// Judging it over the whole capture false-positived on scrollback: a completed
// turn, a quoted footer, or the agent's own output literally discussing "esc to
// interrupt" (the plan agent writing about idle detection did exactly this) all
// match the thinking signatures even though the agent is idle NOW. That made the
// daemon's recoverable-idle watchdog never fire on the very parked-input wedge it
// exists to rescue — the wide capture that let it find a scrolled ❯ also swept up
// stale thinking text. Anchoring the thinking check to the tail keeps the
// scrolled-prompt reach without letting history masquerade as the present.
func PaneShowsRecoverableIdle(content string) bool {
	return PaneHasIdlePrompt(content) && !isClaudeThinking(paneLiveTail(content))
}

// recoverableIdleTailLines bounds how much of the pane bottom the thinking check
// in PaneShowsRecoverableIdle considers. Claude Code's persistent bottom UI —
// live spinner, composer, footer — spans only a handful of lines; a genuinely
// working agent's spinner sits ~5-6 lines above the footer. Ten lines covers
// that live region with margin while excluding the scrollback above it.
const recoverableIdleTailLines = 10

// paneLiveTail returns the last recoverableIdleTailLines non-blank-trimmed lines
// of content — the live bottom region of the pane — after dropping trailing
// blank padding that tmux capture-pane appends. Used to scope the thinking check
// to the current state rather than the full scrollback.
func paneLiveTail(content string) string {
	lines := strings.Split(content, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > recoverableIdleTailLines {
		lines = lines[len(lines)-recoverableIdleTailLines:]
	}
	return strings.Join(lines, "\n")
}

// checkIdleDetectionFailure detects when the pane shows the idle prompt
// but IsAgentIdle returned false.
func checkIdleDetectionFailure(report *DiagnosticReport) *DiagnosticFinding {
	if report.AgentState.IsIdle {
		return nil // idle detection is working
	}
	if !report.AgentState.IsAlive {
		return nil // agent is dead, not an idle detection issue
	}

	// Fire ONLY on the wide capture, which now applies the provider's own
	// thinking check (PaneShowsRecoverableIdle). The old second trigger —
	// strings.Contains(PaneLastLine, "❯") — was a bare substring scan of a
	// single line with no thinking check at all, so it re-opened the same false
	// positive through the back door. It is kept below purely as evidence: the
	// 200-line capture already subsumes the last line, so it adds no signal of
	// its own, only noise that could fire on a ❯ appearing mid-line in tool
	// output.
	widerFound := report.AgentState.WiderCaptureIdle
	lastLineFound := strings.Contains(report.AgentState.PaneLastLine, idlePromptChar)

	if !widerFound {
		return nil
	}

	evidence := []string{
		fmt.Sprintf("IsAgentIdle (8-line): false, IsAlive: true"),
		fmt.Sprintf("Provider: %s", report.AgentState.Provider),
	}
	evidence = append(evidence, fmt.Sprintf(
		"Wider capture (%d lines) found an idle prompt with no thinking indicator — narrow capture missed it",
		widePaneCaptureLines))
	if lastLineFound {
		evidence = append(evidence, fmt.Sprintf("Pane last line: %q", report.AgentState.PaneLastLine))
	}

	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "idle-detection-failure",
		Summary:     "Agent pane shows idle prompt but IsAgentIdle() returned false — daemon cannot deliver messages",
		Evidence:    evidence,
		Remediation: []string{
			"Daemon watchdog (15s) will force delivery via wider capture",
			fmt.Sprintf("Force-deliver now: muxcode deliver %s --force", report.Role),
		},
	}
}

// checkDaemonNotWaking detects when inbox-notify fires but no idle-wake
// follows within 10 seconds, and the agent is currently idle.
func checkDaemonNotWaking(report *DiagnosticReport) *DiagnosticFinding {
	// Under the delivery-ack cutover the daemon does not wake idle agents at
	// all — they pull their own inboxes — so "inbox-notify with no wake after
	// it" is the normal shape, not a fault. checkReceiptGap covers this model.
	if report.NotifyState.AckDelivery {
		return nil
	}
	if !report.AgentState.IsIdle {
		return nil
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}

	failures := CountRepeatedFailures(report.Timeline)
	if failures == 0 {
		return nil
	}

	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "daemon-not-waking",
		Summary:     fmt.Sprintf("Daemon logged inbox-notify but never fired idle-wake (%d time(s))", failures),
		Evidence: []string{
			fmt.Sprintf("inbox-notify without idle-wake: %d occurrence(s) in timeline", failures),
			"Agent is idle with actionable messages",
			fmt.Sprintf("%d actionable message(s) in inbox", report.InboxState.ActionableCount),
		},
		Remediation: []string{
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s", report.Role),
			fmt.Sprintf("Clear notification state: muxcode notify --clear %s", report.Role),
			"Restart daemon: muxcode watch &",
		},
	}
}

// checkPostRestartWakeGap detects when idle-transition is logged after a
// restart but no subsequent idle-wake fires for pending messages.
func checkPostRestartWakeGap(report *DiagnosticReport) *DiagnosticFinding {
	// Same delivery-model gate as checkDaemonNotWaking: idle-transition is
	// emitted only by the pane-scrape idle sweep, which the cutover bypasses.
	if report.NotifyState.AckDelivery {
		return nil
	}
	if !report.AgentState.IsIdle {
		return nil
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}

	// Look for idle-transition without a subsequent wake. Matching only the
	// literal "idle-wake" here fails the opposite way to checkMissedSendKeys:
	// a delivery under any other name reads as "no wake followed", so the check
	// reports a gap that did not happen.
	hasIdleTransition := false
	hasSubsequentWake := false
	for _, ev := range report.Timeline {
		if ev.Event == "idle-transition" {
			hasIdleTransition = true
			hasSubsequentWake = false // reset — look for wake after this transition
		}
		if hasIdleTransition && isWakeEvent(ev.Event) {
			hasSubsequentWake = true
		}
	}

	if !hasIdleTransition || hasSubsequentWake {
		return nil
	}

	return &DiagnosticFinding{
		Severity:    "warning",
		FailureMode: "post-restart-wake-gap",
		Summary:     "Agent transitioned to idle after restart but was never woken for pending messages",
		Evidence: []string{
			"idle-transition logged but no idle-wake followed",
			fmt.Sprintf("Agent is idle with %d actionable message(s)", report.InboxState.ActionableCount),
		},
		Remediation: []string{
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s", report.Role),
			fmt.Sprintf("Clear notification state: muxcode notify --clear %s", report.Role),
		},
	}
}

// checkProviderMismatch detects when a non-hook provider agent has messages
// but the daemon may be skipping wake-up due to provider-specific cooldown.
func checkProviderMismatch(report *DiagnosticReport) *DiagnosticFinding {
	if report.AgentState.SupportsHooks {
		return nil // hook providers don't have this issue
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}

	// Non-hook provider with pending messages — check if notification marker
	// is present (daemon did try) vs absent (daemon skipped)
	if report.NotifyState.MarkerAge >= 0 {
		return nil // daemon did notify — issue is elsewhere
	}

	return &DiagnosticFinding{
		Severity:    "warning",
		FailureMode: "provider-mismatch",
		Summary:     fmt.Sprintf("Non-hook provider (%s) has pending messages but no notification was attempted", report.AgentState.Provider),
		Evidence: []string{
			fmt.Sprintf("Provider: %s (hooks: false)", report.AgentState.Provider),
			fmt.Sprintf("%d actionable message(s) in inbox", report.InboxState.ActionableCount),
			"No notification marker found — daemon may not have attempted wake-up",
		},
		Remediation: []string{
			fmt.Sprintf("Check daemon provider handling for %s", report.AgentState.Provider),
			fmt.Sprintf("Manual wake via provider: muxcode notify %s", report.Role),
		},
	}
}

// reloadMarkerEvidence is the role's marker state for the report, nil when
// there is none.
func reloadMarkerEvidence(session, role string) *ReloadMarkerState {
	st, ok := ReadReloadMarker(session, role)
	if !ok {
		return nil
	}
	return &st
}

// checkReloadMarkerStuck reads the role's reload marker — a renewed lease,
// not a flag — by the daemon cleanup's own predicate (ReloadMarkerState.Stale,
// IsReloadMarkerStale). A fresh marker is a relaunch in progress: info, no
// removal, the exit code untouched — before MUX-194 it was reported critical
// with an `rm`, which would break a live holder's lock. A stale one is
// `reload-marker-stuck`, critical, and its remediation re-checks before any
// removal, since a new holder may acquire between the report and the
// keypress. The hold time is printed because a renewal proves only that the
// holder's process lives, not that the relaunch progresses.
func checkReloadMarkerStuck(report *DiagnosticReport) *DiagnosticFinding {
	m := report.AgentState.ReloadMarker
	if !report.AgentState.IsReloading || m == nil {
		return nil
	}
	path := ReloadMarkerPath(report.Session, report.Role)
	held := "unknown (a legacy marker carries no acquisition time)"
	if m.HeldSecs >= 0 {
		held = fmt.Sprintf("%ds", m.HeldSecs)
	}
	evidence := []string{
		fmt.Sprintf("Marker %s holds %q", path, m.Content),
		fmt.Sprintf("Last renewed %ds ago; held for %s", m.RenewedSecs, held),
		"Daemon excludes reloading roles from health monitoring",
	}
	if !m.Stale {
		return &DiagnosticFinding{
			Severity:    "info",
			FailureMode: "relaunch-in-progress",
			Summary:     "A relaunch holds the reload marker and is renewing it — health checks for this agent resume when it releases",
			Evidence:    evidence,
			Remediation: []string{
				fmt.Sprintf("Wait for the relaunch to finish, then re-run: muxcode diagnose %s", report.Role),
				"A hold time that keeps growing across runs far apart is a holder hung inside a live process — restart the daemon",
			},
		}
	}
	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "reload-marker-stuck",
		Summary:     "Reload marker is stale — its holder stopped renewing it, and the daemon is skipping health checks for this agent",
		Evidence:    append(evidence, "Past the 60s stale threshold: the holder died or never renewed (a legacy marker)"),
		Remediation: []string{
			"Let the daemon's cleanup reclaim it — it runs every 300s and re-checks the age before removing",
			fmt.Sprintf("To remove it now, re-check first: muxcode diagnose %s — only if it still reports reload-marker-stuck: rm %s", report.Role, path),
			"If the agent is down once the marker is gone: " + relaunchCommand(report, false),
		},
	}
}

// checkPendingInputBlocking detects when HasPendingInput is true, which
// prevents notification injection to avoid corrupting user input.
func checkPendingInputBlocking(report *DiagnosticReport) *DiagnosticFinding {
	if !report.AgentState.HasPendingInput {
		return nil
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}

	return &DiagnosticFinding{
		Severity:    "warning",
		FailureMode: "pending-input-blocking",
		Summary:     "Text in input buffer is blocking notification injection",
		Evidence: []string{
			fmt.Sprintf("HasPendingInput: true"),
			fmt.Sprintf("Pane last line: %q", report.AgentState.PaneLastLine),
			fmt.Sprintf("%d actionable message(s) waiting", report.InboxState.ActionableCount),
		},
		Remediation: []string{
			"If user is typing: wait for them to submit (press Enter)",
			fmt.Sprintf("Force-deliver (clears parked input first): muxcode deliver %s --force", report.Role),
		},
	}
}

// checkNoActionableMessages detects when inbox has messages but none are
// requests. This is informational — not a bug.
func checkNoActionableMessages(report *DiagnosticReport) *DiagnosticFinding {
	if report.InboxState.MessageCount == 0 {
		return nil
	}
	if report.InboxState.ActionableCount > 0 {
		return nil
	}

	return &DiagnosticFinding{
		Severity:    "info",
		FailureMode: "no-actionable-messages",
		Summary:     "Inbox has messages but none are actionable requests (all response/event type)",
		Evidence: []string{
			fmt.Sprintf("%d message(s) in inbox, 0 actionable", report.InboxState.MessageCount),
			"Only response and event messages present — no wake-up needed",
		},
		Remediation: []string{
			"No action needed — this is expected behavior",
			fmt.Sprintf("Consume stale inbox: muxcode inbox --role %s", report.Role),
		},
	}
}

// idleProbeConstant reports whether a provider's IsIdle is a constant rather
// than a pane reading — Codex and OpenCode return false unconditionally, so
// "not idle" is no evidence about them. They are listenerless: delivery is
// Notify → SendWakeUp injection, never a self-poll listener.
func idleProbeConstant(provider string) bool {
	return provider == "codex" || provider == "opencode"
}

// checkWakeBlockedByTask names the in-flight task standing between a
// listenerless agent and its stale inbox. On 2026-09-25 diagnose reported the
// constant IsIdle instead and never named task 1790347799-edit-dfae26e9, the
// actual blocker (MUX-192). It fires only on the wake gate's own decision
// (InFlightTaskEvidence.BlocksWake): a stale, answered or still-pending task
// no longer withholds a wake, and naming one as the cause would send the
// operator to bypass something that is not in the way. Other tasks are kept
// as context.
func checkWakeBlockedByTask(report *DiagnosticReport) *DiagnosticFinding {
	if !idleProbeConstant(report.AgentState.Provider) || !report.AgentState.IsAlive {
		return nil
	}
	if report.InboxState.ActionableCount == 0 || report.InboxState.OldestMessageAge < 60 {
		return nil
	}
	var first InFlightTaskEvidence
	found := false
	for _, t := range report.InFlightTasks {
		if t.BlocksWake {
			first, found = t, true
			break
		}
	}
	if !found {
		return nil
	}

	severity := "warning"
	if report.NotifyState.ReceiptGapCount > 0 {
		severity = "critical"
	}
	evidence := []string{
		fmt.Sprintf("Listenerless provider (%s): delivery is Notify → SendWakeUp pane injection; its IsIdle is a constant and not evidence", report.AgentState.Provider),
		fmt.Sprintf("%d actionable message(s) waiting, oldest %ds", report.InboxState.ActionableCount, report.InboxState.OldestMessageAge),
	}
	for _, t := range report.InFlightTasks {
		state := "unanswered"
		if t.AnsweredBy != "" {
			state = "already answered by " + t.AnsweredBy
		}
		gate := "does not block the wake"
		if t.BlocksWake {
			gate = "blocks the wake"
		}
		evidence = append(evidence, fmt.Sprintf("In-flight task %s (%s→%s:%s, %ds old) — %s, %s",
			t.ID, t.From, report.Role, t.Action, t.AgeSecs, state, gate))
	}
	if report.NotifyState.ReceiptGapCount > 0 {
		evidence = append(evidence, fmt.Sprintf("%d message(s) carry no delivery receipt (oldest %ds)",
			report.NotifyState.ReceiptGapCount, report.NotifyState.ReceiptGapAge))
	}

	return &DiagnosticFinding{
		Severity:    severity,
		FailureMode: "wake-blocked-by-task",
		Summary: fmt.Sprintf("Wake to %s held behind in-flight task %s (%ds old) — %d message(s) undelivered for %ds",
			report.Role, first.ID, first.AgeSecs, report.InboxState.ActionableCount, report.InboxState.OldestMessageAge),
		Evidence: evidence,
		Remediation: []string{
			fmt.Sprintf("Force-deliver past the in-flight task %s: muxcode deliver %s --force (still refuses a mid-turn pane)", first.ID, report.Role),
			fmt.Sprintf("Inspect the task: muxcode tasks — %s clears when its answer is found, else at its timeout", first.ID),
		},
	}
}

// countTaskRedrives counts the re-drives the retained lifecycle log attributes
// to task id: the stall watchdog's task-stall-redrive rows and the graph
// executor's targeted force-redrive rows both name it. A role-wide
// force-redrive row names no task and is not counted, so no re-drive is
// counted twice. The two roads keep separate budgets, the log rotates, and the
// watchdog's budget resets with the daemon, so the count is what was observed,
// never what remains.
func countTaskRedrives(rows []LifecycleEntry, id string) int {
	n := 0
	for _, r := range rows {
		if (r.Event == "task-stall-redrive" || r.Event == "force-redrive") && strings.Contains(r.Detail, "task "+id) {
			n++
		}
	}
	return n
}

// watchdogGaveUp reports the stall watchdog's own task-stall-giveup row naming
// task id, written by the running daemon: its re-drive budget lives in daemon
// memory and starts afresh on every daemon start, so a give-up before the
// latest `started` row proves nothing about the retries left now.
func watchdogGaveUp(rows []LifecycleEntry, id string) bool {
	gaveUp := false
	for _, r := range rows {
		switch {
		case r.Source == "daemon" && r.Event == "started":
			gaveUp = false
		case r.Event == "task-stall-giveup" && strings.Contains(r.Detail, "task "+id):
			gaveUp = true
		}
	}
	return gaveUp
}

// checkConsumedUnanswered reports a request the role read and never answered,
// past the stall threshold (MUX-232). Its inbox row is consumed, so no inbox
// check sees it; on 2026-11-17 three such requests in the tibo session left
// commit idle, two graph runs failed at 600 s, and diagnose said "No issues
// detected". Critical only on proof the watchdog has given up on the task (its
// task-stall-giveup row) — only the task timeout is left to end it; a count of
// observed re-drives, however high, stays a warning, since another road or a
// restarted daemon may still have attempts left.
func checkConsumedUnanswered(report *DiagnosticReport) *DiagnosticFinding {
	var stuck []InFlightTaskEvidence
	for _, t := range report.InFlightTasks {
		if t.Received && t.Stalled && t.AnsweredBy == "" {
			stuck = append(stuck, t)
		}
	}
	if len(stuck) == 0 {
		return nil
	}
	first := stuck[0]
	severity := "warning"
	evidence := []string{}
	for _, t := range stuck {
		gaveUp := ""
		if t.WatchdogGaveUp {
			severity = "critical"
			gaveUp = "; the stall watchdog has given up on it"
		}
		evidence = append(evidence, fmt.Sprintf("In-flight request %s (%s→%s:%s, %ds old) — read by %s (receipt), never answered, %d re-drive(s) observed in the lifecycle log%s",
			t.ID, t.From, report.Role, t.Action, t.AgeSecs, report.Role, t.Redrives, gaveUp))
	}
	return &DiagnosticFinding{
		Severity:    severity,
		FailureMode: "consumed-unanswered",
		Summary: fmt.Sprintf("%s read request %s %ds ago and never answered it — %d re-drive(s) observed; its inbox row is consumed, so `muxcode inbox` shows nothing",
			report.Role, first.ID, first.AgeSecs, first.Redrives),
		Evidence: evidence,
		Remediation: []string{
			fmt.Sprintf("Re-drive it with its full text, id and reply command: muxcode deliver %s --force (refuses a mid-turn pane)", report.Role),
			fmt.Sprintf("Look at the %s pane: did a turn start? An agent that did the work replies with the re-drive's `To reply:` command", report.Role),
			fmt.Sprintf("Inspect the task: muxcode tasks — %s otherwise ends at its timeout", first.ID),
		},
	}
}

// checkRescuedUnanswered reports requests the idle rescue retried or gave up
// on, never answered, while the role's inbox reads 0: the role consumed them
// and acted on none (MUX-255). On 2026-12-08 commit lost two requests this
// way — its listener consumed each into an output file the agent never read —
// and diagnose read commit healthy: the listener's receipt satisfied the
// receipt-gap check, the empty inbox every inbox check, and the rescue had
// already timed each task out of checkConsumedUnanswered's in-flight list.
// Critical once a rescue gave up (the requester holds a no-answer, the request
// is lost); a retry alone is a warning. A task checkConsumedUnanswered already
// reports is not repeated.
func checkRescuedUnanswered(report *DiagnosticReport) *DiagnosticFinding {
	if report.InboxState.MessageCount != 0 {
		return nil
	}
	reported := map[string]bool{}
	for _, t := range report.InFlightTasks {
		if t.Received && t.Stalled && t.AnsweredBy == "" {
			reported[t.ID] = true
		}
	}
	var lost []RescuedTaskEvidence
	for _, t := range report.RescuedTasks {
		if !reported[t.ID] {
			lost = append(lost, t)
		}
	}
	if len(lost) == 0 {
		return nil
	}
	severity := "warning"
	var ids, evidence []string
	for _, t := range lost {
		ids = append(ids, t.ID)
		what := "re-queued by idle-task-retry"
		if t.Rescued {
			severity = "critical"
			what = "given up by idle-task-rescue, the requester sent no-answer"
		}
		receipt := "no receipt"
		if t.Received {
			receipt = "receipted, so consumed"
		}
		evidence = append(evidence, fmt.Sprintf("Request %s (%s→%s:%s, %ds old, task %s) — %s; %s; never answered",
			t.ID, t.From, report.Role, t.Action, t.AgeSecs, t.Status, what, receipt))
	}
	evidence = append(evidence, fmt.Sprintf("%s's inbox reads 0: nothing is left for it to read", report.Role))
	return &DiagnosticFinding{
		Severity:    severity,
		FailureMode: "rescued-unanswered",
		Summary: fmt.Sprintf("%s consumed %d request(s) it never answered (%s) — its inbox reads 0, so `muxcode inbox` shows nothing",
			report.Role, len(lost), strings.Join(ids, ", ")),
		Evidence: evidence,
		Remediation: []string{
			fmt.Sprintf("Re-send each lost request to %s; its text is the task's payload (muxcode tasks)", report.Role),
			fmt.Sprintf("Check %s runs a listener that only waits (MUX-255): muxcode version, then muxcode upgrade-daemons and muxcode reload %s if it is older", report.Role, report.Role),
			fmt.Sprintf("Look at the %s pane: after its listener completed, did it run `muxcode inbox`?", report.Role),
		},
	}
}

// checkActiveWithStaleMessages detects when an agent appears "active" (not idle)
// but has unnotified actionable messages for a long time. Neither Notify() nor
// the daemon's checkIdleAgents delivers to non-idle agents, so messages pile up.
// This catches cases where IsAgentIdle is wrong and the wider capture also missed.
// Silent for a provider whose IsIdle is constant (idleProbeConstant): "not
// idle" says nothing there, and checkWakeBlockedByTask or checkReceiptGap
// explain its stale inbox instead (MUX-192).
func checkActiveWithStaleMessages(report *DiagnosticReport) *DiagnosticFinding {
	if report.AgentState.IsIdle || idleProbeConstant(report.AgentState.Provider) {
		return nil
	}
	if !report.AgentState.IsAlive {
		return nil
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}
	if report.InboxState.OldestMessageAge < 60 {
		return nil
	}
	// Skip if the idle detection failure check already caught it
	if report.AgentState.WiderCaptureIdle {
		return nil
	}

	// Notified-but-still-queued is the STRONGER signature, not a reason to stay
	// quiet. This check used to require UnnotifiedCount > 0, which excluded
	// exactly the wedge it exists to catch: once the daemon records a notify,
	// the message leaves the unnotified set, so an agent that was notified and
	// then never consumed the message scored zero and the check returned nil.
	// The report rendered a stale marker in red and an "active" agent sitting on
	// old messages, and still printed "No issues detected".
	notified := report.InboxState.ActionableCount - report.NotifyState.UnnotifiedCount
	if notified < 0 {
		notified = 0
	}

	severity := "warning"
	summary := fmt.Sprintf("Agent appears active with %d actionable message(s) unconsumed for %ds — delivery blocked",
		report.InboxState.ActionableCount, report.InboxState.OldestMessageAge)
	evidence := []string{
		"IsAgentIdle: false (8-line and wide capture)",
		fmt.Sprintf("%d actionable, %d unnotified, %d notified-but-unconsumed, oldest: %ds ago",
			report.InboxState.ActionableCount, report.NotifyState.UnnotifiedCount, notified, report.InboxState.OldestMessageAge),
		"Neither Notify() nor daemon checkIdleAgents delivers to non-idle agents",
	}
	if notified > 0 {
		// The daemon believes it delivered; the inbox says otherwise.
		severity = "critical"
		evidence = append(evidence,
			fmt.Sprintf("%d message(s) marked notified but still queued — the wake was recorded, not received", notified))
		if report.NotifyState.IsMarkerStale {
			evidence = append(evidence,
				fmt.Sprintf("Notified-IDs marker is stale (%ds) — no delivery attempt since", report.NotifyState.MarkerAge))
		}
	}
	if report.NotifyState.ReceiptGapCount > 0 {
		severity = "critical"
		evidence = append(evidence,
			fmt.Sprintf("%d message(s) carry no delivery receipt (oldest %ds)",
				report.NotifyState.ReceiptGapCount, report.NotifyState.ReceiptGapAge))
	}

	if report.AgentState.ShellReconcile != "" {
		evidence = append(evidence, report.AgentState.ShellReconcile)
	}

	return &DiagnosticFinding{
		Severity:    severity,
		FailureMode: "active-with-stale-messages",
		Summary:     summary,
		Evidence:    evidence,
		Remediation: []string{
			"Agent may be genuinely busy — check the pane before forcing",
			"If stuck, check pane for permission prompts or errors",
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s --force", report.Role),
			wedgedRemedy(report),
		},
	}
}

// wedgedRemedy is the last road for an active agent that will not drain: for
// Claude, `muxcode kill` — a frozen TUI ignores every keystroke, so the
// send-keys roads (deliver, reload, resume --force) cannot reach it (MUX-241).
// An agent waiting on its own live background work is a long job, not a
// frozen one — the frozen-agent watchdog holds off it (MUX-270) — so diagnose
// says so rather than offer the kill.
func wedgedRemedy(report *DiagnosticReport) string {
	if work := reportLiveWork(report); work != "" {
		return fmt.Sprintf("A long job, not a frozen agent: it is waiting on its own live background work (%s), "+
			"and the frozen-agent watchdog leaves it alone — let the work finish; kill only if the work itself is hung", work)
	}
	if report.AgentState.Provider == "claude" && !IsHostedRole(report.Role) {
		return fmt.Sprintf("If the pane ignores keystrokes (a frozen TUI), kill and relaunch it resume-first: muxcode kill %s "+
			"(add --force over a live spinner) — deliver, reload and resume all type into the pane and cannot reach it", report.Role)
	}
	if report.AgentState.Provider == "claude" {
		return fmt.Sprintf("If the pane ignores keystrokes (a frozen TUI), kill and relaunch its host: muxcode kill %s", WindowForRole(report.Role))
	}
	return "If wedged, restart it: " + relaunchCommand(report, true)
}

// reportLiveWork is the role's live background work — the report's own
// LiveWork, read once per report whether or not a task is in flight, else any
// in-flight task's — or "". It is the frozen-agent watchdog's own question,
// so diagnose and the watchdog agree even after a task has expired (MUX-270).
func reportLiveWork(report *DiagnosticReport) string {
	if report.LiveWork != "" {
		return report.LiveWork
	}
	for _, t := range report.InFlightTasks {
		if t.LiveWork != "" {
			return t.LiveWork
		}
	}
	return ""
}

// checkAgentDown detects an agent whose process is gone without an intentional
// stop or an in-flight reload explaining it.
//
// There was no such check at all: every other detector either required IsIdle
// (never true for a dead agent, since CollectAgentState only probes idle when
// alive) or bailed out on !IsAlive. So `muxcode diagnose <role>` on a crashed
// agent rendered "Health: dead" in red and then reported no issues, exit 0.
func checkAgentDown(report *DiagnosticReport) *DiagnosticFinding {
	if report.AgentState.IsAlive {
		return nil
	}
	if report.AgentState.IsStopped {
		return nil // intentionally stopped — not a fault
	}
	if report.AgentState.IsReloading {
		return nil // expected gap in the stop→reconfigure→relaunch cycle
	}

	evidence := []string{
		fmt.Sprintf("Agent process for %q is not running", report.Role),
		fmt.Sprintf("Provider: %s", report.AgentState.Provider),
	}
	if report.InboxState.ActionableCount > 0 {
		evidence = append(evidence, fmt.Sprintf(
			"%d actionable message(s) waiting — undeliverable until the agent is back",
			report.InboxState.ActionableCount))
	}
	if report.AgentState.PaneLastLine != "" {
		evidence = append(evidence, fmt.Sprintf("Pane last line: %q", report.AgentState.PaneLastLine))
	}

	remediation := []string{"Relaunch: " + relaunchCommand(report, false)}
	if report.Role != "edit" {
		remediation = append(remediation,
			"Or wait: the daemon's health sweep relaunches a dead agent itself (third strike, at most 3 restarts)")
	}
	remediation = append(remediation,
		"Check why it exited: muxcode lifecycle show --event agent-down",
		"Inbox is on disk and survives — messages redeliver after restart")

	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "agent-down",
		Summary:     "Agent is dead: its process is not running and it was not stopped or reloaded",
		Evidence:    evidence,
		Remediation: remediation,
	}
}

// relaunchCommand names the command that actually brings the role's agent
// back: `muxcode resume` for Claude — into the session its exit banner offers,
// else a fresh flagged launch, and edit's only road — with --force when the
// agent is live, and `muxcode reload` for every other provider, which resume
// refuses. Never `agent-health --start`: it clears a stop marker and launches
// nothing, and a crashed agent carries no marker.
//
// A hosted role (docs, pr-read) runs in its host's pane, so the command names
// the host and branches on the host's provider: `muxcode resume docs` refuses,
// and `muxcode reload docs` would relaunch plan's pane as the doc-writer agent
// (MUX-221).
// diagnoseClaudeShells is the process-tree probe CollectAgentState reconciles
// the shell indicator against; tests replace it.
var diagnoseClaudeShells = ClaudeShells

var shellIndicatorPattern = regexp.MustCompile(`\b(\d+) (?:background )?shells? (?:still )?running\b`)

// paneShellIndicator reads the count from Claude's "N shell(s) still running"
// indicator in a pane capture — the last one shown.
func paneShellIndicator(content string) (int, bool) {
	m := shellIndicatorPattern.FindAllStringSubmatch(content, -1)
	if len(m) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(m[len(m)-1][1])
	return n, err == nil && n > 0
}

// reconcileShellIndicator states the pane's shell count against the shells
// that run under its claude process (ClaudeShells), so a stale indicator is
// not read as a live hang: on 2026-11 the commit pane said "1 shell still
// running" with no `gh` process left anywhere.
func reconcileShellIndicator(shown int, live []string, probeErr error) string {
	switch {
	case probeErr != nil:
		return fmt.Sprintf("Pane says %d shell(s) still running; the process tree could not be read (%v)", shown, probeErr)
	case len(live) == 0:
		return fmt.Sprintf("Pane says %d shell(s) still running, but no shell runs under its claude process — the indicator is stale, not a live hang", shown)
	case len(live) < shown:
		return fmt.Sprintf("Pane says %d shell(s) still running, but only %d run under its claude process (%s) — the indicator is partly stale", shown, len(live), strings.Join(live, "; "))
	}
	return fmt.Sprintf("Pane says %d shell(s) still running; %d run under its claude process (%s)", shown, len(live), strings.Join(live, "; "))
}

func relaunchCommand(report *DiagnosticReport, live bool) string {
	role, provider := report.Role, report.AgentState.Provider
	if IsHostedRole(role) {
		role = WindowForRole(role)
		provider = ResolveProvider(role).Name()
	}
	if provider != "claude" {
		return fmt.Sprintf("muxcode reload %s", role)
	}
	if live {
		return fmt.Sprintf("muxcode resume %s --force", role)
	}
	return fmt.Sprintf("muxcode resume %s", role)
}

// checkResumableSession reports, as info, that a dead agent's pane still
// offers the session its exit banner named (MUX-139), so the operator resumes
// the conversation instead of starting it over. Silent while alive or
// mid-reload, and once a relaunch has typed over the banner.
func checkResumableSession(report *DiagnosticReport) *DiagnosticFinding {
	st := report.AgentState
	if st.IsAlive || st.IsReloading || st.ResumeSessionID == "" {
		return nil
	}
	return &DiagnosticFinding{
		Severity:    "info",
		FailureMode: "resumable-session",
		Summary:     "Dead agent's pane offers a resumable Claude session",
		Evidence: []string{
			fmt.Sprintf("Exit banner names session %s", st.ResumeSessionID),
		},
		Remediation: []string{
			fmt.Sprintf("Resume with its definition carried: muxcode resume %s", report.Role),
			fmt.Sprintf("Or explicitly: muxcode agent launch %s --resume %s", report.Role, st.ResumeSessionID),
		},
	}
}

// checkNoConsumer reports a role nothing can read for — no window, no inbox
// listener, no running headless agent (RoleHasConsumer, MUX-145) — which
// receipt-gap used to misread as a delivery failure, prescribing a
// force-deliver into a pane that does not exist. It does not key on the
// inbox: an empty one is the falsely clean verdict of 2026-09-08, reported
// as a warning; stranded messages make it critical.
func checkNoConsumer(report *DiagnosticReport) *DiagnosticFinding {
	if !report.AgentState.NoConsumer {
		return nil
	}
	severity := "warning"
	evidence := []string{
		"No tmux window for the role, no `muxcode inbox --poll`/`--wait` listener and no running headless agent",
		"Sends to it are refused NOT SENT, logged once as send-no-consumer",
	}
	remediation := []string{
		fmt.Sprintf("Launch the role: add %s to MUXCODE_WINDOWS and relaunch the session, or run its agent headless", report.Role),
		fmt.Sprintf("Or stop routing to it: remove the chain, subscription or cron entry that targets %s", report.Role),
	}
	if n := report.InboxState.MessageCount; n > 0 {
		severity = "critical"
		evidence = append(evidence, fmt.Sprintf(
			"%d message(s) stranded in its inbox — sent before the refusal or with MUXCODE_CONSUMER_GUARD=0; nothing will read them", n))
		remediation = append(remediation, fmt.Sprintf("Discard the stranded messages: muxcode inbox --role %s", report.Role))
	}
	return &DiagnosticFinding{
		Severity:    severity,
		FailureMode: "no-consumer",
		Summary:     fmt.Sprintf("%s has no consumer — nothing can read its inbox", report.Role),
		Evidence:    evidence,
		Remediation: remediation,
	}
}

// checkReceiptGap detects messages sitting in the inbox with no delivery
// receipt under the delivery-ack cutover. This is the positive-signal
// counterpart to the old wake-event timeline analysis: instead of inferring
// delivery from a daemon log line, it reports what the agent actually
// acknowledged. Mirrors the daemon's own checkPollHealth backstop.
func checkReceiptGap(report *DiagnosticReport) *DiagnosticFinding {
	if !report.NotifyState.AckDelivery {
		return nil // receipts are not the delivery evidence in this mode
	}
	if report.NotifyState.ReceiptGapCount == 0 {
		return nil
	}
	if !report.AgentState.IsAlive {
		return nil // checkAgentDown owns this — a dead agent receipts nothing
	}

	severity := "warning"
	if report.NotifyState.ReceiptGapAge >= diagnoseStuckInboxSecs {
		severity = "critical"
	}

	evidence := []string{
		fmt.Sprintf("%d message(s) un-receipted for over %ds (oldest: %ds)",
			report.NotifyState.ReceiptGapCount, diagnoseReceiptGapSecs, report.NotifyState.ReceiptGapAge),
		"A receipt records that the agent read the message — not that the daemon sent it",
	}
	if report.AgentState.SupportsHooks {
		evidence = append(evidence,
			"Hook provider: the agent's own `muxcode inbox`, run when its `--poll --loop` listener returns, should have acked this")
	} else {
		evidence = append(evidence, fmt.Sprintf(
			"Non-hook provider (%s): delivery relies on verified pane injection",
			report.AgentState.Provider))
	}

	return &DiagnosticFinding{
		Severity:    severity,
		FailureMode: "receipt-gap",
		Summary: fmt.Sprintf("%d message(s) carry no delivery receipt — self-poll or delivery sidecar may be down",
			report.NotifyState.ReceiptGapCount),
		Evidence: evidence,
		Remediation: []string{
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s --force", report.Role),
			"Check the agent's background inbox listener is running",
			"Inspect a specific message's receipt: muxcode track <msg-id>",
		},
	}
}

// failureModeVersionMismatch names the finding raised when the session
// daemon runs a different build from the binary diagnosing it.
const failureModeVersionMismatch = "binary-daemon-version-mismatch"

// checkDaemonVersionMismatch detects a live daemon running a different build
// from this binary — the state every session is in between `make install`
// and `upgrade-daemons`, and the one a session stays in when that rollout
// fails or is skipped: fixes in the installed binary are not live for it. A
// daemon that recorded no identity predates the stamp and is reported the
// same way. Warning, not critical — the daemon is running, just old. Silent
// when the daemon is down (daemon-dead owns that) or when no installed
// identity was collected (a report built without CollectDaemonState).
func checkDaemonVersionMismatch(report *DiagnosticReport) *DiagnosticFinding {
	ds := report.DaemonState
	if !ds.IsAlive || ds.InstalledBuild.Version == "" {
		return nil
	}
	if ds.DaemonBuild != nil && ds.DaemonBuild.SameBuild(ds.InstalledBuild) {
		return nil
	}

	installed := ds.InstalledBuild
	evidence := []string{
		fmt.Sprintf("Installed binary: %s (%s, built %s)", installed.Version, installed.Commit, installed.Date),
	}
	var summary string
	switch {
	case ds.DaemonBuild == nil:
		summary = fmt.Sprintf("Daemon recorded no version — it predates the stamped binary %s", installed.Version)
		evidence = append(evidence, "No daemon.version file — the daemon was launched from a binary older than the version stamp")
	case ds.DaemonBuild.Version == installed.Version:
		summary = fmt.Sprintf("Daemon runs a different build of %s than the installed binary", installed.Version)
		evidence = append(evidence, fmt.Sprintf("Daemon build: %s (%s, built %s)", ds.DaemonBuild.Version, ds.DaemonBuild.Commit, ds.DaemonBuild.Date))
	default:
		summary = fmt.Sprintf("Daemon runs %s but the installed binary is %s — this session is not on the current code", ds.DaemonBuild.Version, installed.Version)
		evidence = append(evidence, fmt.Sprintf("Daemon build: %s (%s, built %s)", ds.DaemonBuild.Version, ds.DaemonBuild.Commit, ds.DaemonBuild.Date))
	}

	return &DiagnosticFinding{
		Severity:    "warning",
		FailureMode: failureModeVersionMismatch,
		Summary:     summary,
		Evidence:    evidence,
		Remediation: []string{
			"Roll the installed binary out to running daemons: muxcode upgrade-daemons",
			"Or rebuild and roll out in one step: ./build.sh",
		},
	}
}

// checkUnexplainedEvidence is the verdict-consistency backstop, and it is the
// reason this file can no longer produce a clean verdict over a broken agent.
//
// Every other check answers "is this specific failure mode present?". None
// answered "does the state I just rendered actually add up to healthy?", so a
// report could gather red evidence, print it, match no known pattern, and
// conclude "No issues detected" with exit 0. That happened three sessions
// running, each time from a different missing detector — which is the tell that
// the bug was structural rather than one absent pattern.
//
// So this asserts the invariant directly: if the agent is holding actionable
// work it has not consumed, SOMETHING is wrong, and diagnose must say so even
// when it cannot name the mode. An honest "unexplained" beats a false clean —
// the caller is asking whether to trust this agent, and "I don't know" and "all
// good" are not the same answer.
//
// Deliberately narrow to stay quiet on healthy sessions: it fires only on
// unconsumed actionable messages past diagnoseStuckInboxSecs, well beyond any
// legitimate mid-turn window, and only when no earlier check spoke.
//
// A version-mismatch warning does not count as having spoken. It is true of
// every session between an install and its rollout, so letting it satisfy
// this check would reopen the false-clean hole for exactly the window in
// which stale daemon code is the likeliest cause of a stuck inbox.
func checkUnexplainedEvidence(report *DiagnosticReport) *DiagnosticFinding {
	for _, f := range report.Findings {
		if f.FailureMode == failureModeVersionMismatch {
			continue
		}
		if f.Severity == "critical" || f.Severity == "warning" {
			return nil // the state is already explained
		}
	}
	if report.InboxState.ActionableCount == 0 {
		return nil
	}
	if report.InboxState.OldestMessageAge < diagnoseStuckInboxSecs {
		return nil
	}

	evidence := []string{
		fmt.Sprintf("%d actionable message(s) unconsumed, oldest %ds ago (threshold %ds)",
			report.InboxState.ActionableCount, report.InboxState.OldestMessageAge, diagnoseStuckInboxSecs),
		fmt.Sprintf("Agent state: alive=%s idle=%s provider=%s",
			boolYesNo(report.AgentState.IsAlive), boolYesNo(report.AgentState.IsIdle),
			report.AgentState.Provider),
		"No known failure mode matched — diagnose cannot explain why these are still queued",
	}
	if report.NotifyState.ReceiptGapCount > 0 {
		evidence = append(evidence, fmt.Sprintf("%d message(s) un-receipted", report.NotifyState.ReceiptGapCount))
	}
	if report.NotifyState.IsMarkerStale {
		evidence = append(evidence, fmt.Sprintf("Notified-IDs marker stale (%ds)", report.NotifyState.MarkerAge))
	}

	return &DiagnosticFinding{
		Severity:    "critical",
		FailureMode: "unexplained-stuck-inbox",
		Summary:     "Messages are stuck with no matching failure mode — diagnose has a coverage gap here",
		Evidence:    evidence,
		Remediation: []string{
			fmt.Sprintf("Force-deliver pending inbox: muxcode deliver %s --force", report.Role),
			fmt.Sprintf("Inspect raw evidence: muxcode diagnose %s --json", report.Role),
			"Please report this state — a new detector is needed for it",
		},
	}
}

// --- Phase 4: Output formatting ---

// Dracula color codes for terminal output.
const (
	diagColorReset   = "\033[0m"
	diagColorRed     = "\033[38;2;255;85;85m"   // Dracula red
	diagColorYellow  = "\033[38;2;241;250;140m" // Dracula yellow
	diagColorGreen   = "\033[38;2;80;250;123m"  // Dracula green
	diagColorCyan    = "\033[38;2;139;233;253m" // Dracula cyan
	diagColorPurple  = "\033[38;2;189;147;249m" // Dracula purple
	diagColorComment = "\033[38;2;98;114;164m"  // Dracula comment
	diagColorOrange  = "\033[38;2;255;184;108m" // Dracula orange
	diagColorBold    = "\033[1m"
	diagColorDim     = "\033[2m"
)

// FormatDiagnosticReport renders a human-readable diagnostic report with
// Dracula-themed colors and clear section headers.
func FormatDiagnosticReport(report *DiagnosticReport) string {
	var b strings.Builder

	// Agent state header
	b.WriteString(fmt.Sprintf("\n  %sAgent:%s %s%s%s (%s, hooks: %s)\n",
		diagColorComment, diagColorReset,
		diagColorCyan, report.Role, diagColorReset,
		report.AgentState.Provider,
		boolYesNo(report.AgentState.SupportsHooks)))

	// State line
	stateStr := "unknown"
	if report.AgentState.IsStopped {
		stateStr = fmt.Sprintf("%sstopped%s", diagColorRed, diagColorReset)
	} else if !report.AgentState.IsAlive {
		stateStr = fmt.Sprintf("%sdead%s", diagColorRed, diagColorReset)
	} else if report.AgentState.IsReloading {
		stateStr = fmt.Sprintf("%sreloading%s", diagColorYellow, diagColorReset)
	} else if report.AgentState.IsIdle {
		stateStr = fmt.Sprintf("%sidle%s (at %s prompt)", diagColorGreen, diagColorReset, idlePromptChar)
	} else if report.AgentState.WiderCaptureIdle {
		stateStr = fmt.Sprintf("%sactive%s (%sidle prompt in wider capture, not thinking — likely stuck%s)",
			diagColorPurple, diagColorReset, diagColorYellow, diagColorReset)
	} else {
		stateStr = fmt.Sprintf("%sactive%s", diagColorPurple, diagColorReset)
	}
	b.WriteString(fmt.Sprintf("  %sState:%s %s\n", diagColorComment, diagColorReset, stateStr))

	healthStr := fmt.Sprintf("%salive%s", diagColorGreen, diagColorReset)
	if !report.AgentState.IsAlive {
		healthStr = fmt.Sprintf("%sdead%s", diagColorRed, diagColorReset)
	}
	b.WriteString(fmt.Sprintf("  %sHealth:%s %s\n", diagColorComment, diagColorReset, healthStr))

	// Inbox section
	b.WriteString(fmt.Sprintf("\n  %sInbox:%s %d message(s) (%d actionable)\n",
		diagColorComment, diagColorReset,
		report.InboxState.MessageCount, report.InboxState.ActionableCount))
	for _, m := range report.InboxState.Messages {
		b.WriteString(fmt.Sprintf("    %s[%s→%s]%s %s  %s(%ds ago)%s\n",
			diagColorPurple, m.From, m.Action, diagColorReset,
			m.Preview,
			diagColorComment, m.AgeSecs, diagColorReset))
	}
	if report.LiveWork != "" {
		b.WriteString(fmt.Sprintf("\n  %sLive background work:%s %s\n", diagColorComment, diagColorReset, report.LiveWork))
	}
	if len(report.InFlightTasks) > 0 {
		b.WriteString(fmt.Sprintf("\n  %sIn-flight tasks:%s %d\n", diagColorComment, diagColorReset, len(report.InFlightTasks)))
		for _, t := range report.InFlightTasks {
			b.WriteString(fmt.Sprintf("    %s[%s→%s]%s %s  %s(%ds old)%s\n",
				diagColorPurple, t.From, t.Action, diagColorReset, t.ID, diagColorComment, t.AgeSecs, diagColorReset))
			if t.LiveWork != "" {
				b.WriteString(fmt.Sprintf("      waiting on live background work: %s\n", t.LiveWork))
			}
		}
	}

	// Notification state
	b.WriteString(fmt.Sprintf("\n  %sNotification state:%s\n", diagColorComment, diagColorReset))
	deliveryModel := "pane-scrape (delivery-ack rolled back)"
	if report.NotifyState.AckDelivery {
		deliveryModel = "receipt-ack + agent self-poll"
	}
	b.WriteString(fmt.Sprintf("    Delivery model: %s\n", deliveryModel))
	markerAgeStr := "no marker"
	if report.NotifyState.MarkerAge >= 0 {
		markerAgeStr = fmt.Sprintf("%ds", report.NotifyState.MarkerAge)
		// Only red when staleness has a consequence. An old marker on a drained
		// inbox just means nothing has needed delivering lately; painting that
		// red taught readers to discount the colour on the reports where it
		// mattered.
		if report.NotifyState.IsMarkerStale && report.InboxState.ActionableCount > 0 {
			markerAgeStr += fmt.Sprintf(" %s— STALE%s", diagColorRed, diagColorReset)
		} else if report.NotifyState.IsMarkerStale {
			markerAgeStr += fmt.Sprintf(" %s(stale, inbox drained)%s", diagColorComment, diagColorReset)
		}
	}
	b.WriteString(fmt.Sprintf("    Notified IDs: %d (marker age: %s)\n",
		report.NotifyState.NotifiedIDCount, markerAgeStr))
	b.WriteString(fmt.Sprintf("    Unnotified: %d message(s)\n", report.NotifyState.UnnotifiedCount))
	if report.NotifyState.ReceiptGapCount > 0 {
		b.WriteString(fmt.Sprintf("    %sUn-receipted: %d message(s) (oldest %ds)%s\n",
			diagColorRed, report.NotifyState.ReceiptGapCount, report.NotifyState.ReceiptGapAge, diagColorReset))
	}
	if report.NotifyState.TriggerNotifyAge >= 0 {
		b.WriteString(fmt.Sprintf("    Trigger file: %ds ago\n", report.NotifyState.TriggerNotifyAge))
	}
	if report.NotifyState.IsPolling {
		b.WriteString(fmt.Sprintf("    %sPolling: active%s\n", diagColorGreen, diagColorReset))
	}
	if report.NotifyState.IsWaiting {
		b.WriteString(fmt.Sprintf("    %sWaiting: active%s\n", diagColorGreen, diagColorReset))
	}

	// Daemon state
	daemonStr := fmt.Sprintf("%salive%s", diagColorGreen, diagColorReset)
	if !report.DaemonState.IsAlive {
		daemonStr = fmt.Sprintf("%sdead%s", diagColorRed, diagColorReset)
	}
	keepaliveStr := "unknown"
	if report.DaemonState.KeepaliveAge >= 0 {
		keepaliveStr = fmt.Sprintf("%ds ago", report.DaemonState.KeepaliveAge)
	}
	versionStr := ""
	if report.DaemonState.DaemonBuild != nil {
		versionStr = ", version: " + report.DaemonState.DaemonBuild.Version
	}
	b.WriteString(fmt.Sprintf("\n  %sDaemon:%s %s (keepalive: %s%s)\n",
		diagColorComment, diagColorReset, daemonStr, keepaliveStr, versionStr))

	// Timeline section
	if len(report.Timeline) > 0 {
		b.WriteString(fmt.Sprintf("\n  %sTimeline (last %d events):%s\n",
			diagColorComment, len(report.Timeline), diagColorReset))
		for _, ev := range report.Timeline {
			ts := time.Unix(ev.Timestamp, 0).Format("15:04:05")
			line := fmt.Sprintf("    %s%s%s  %-18s  %s",
				diagColorDim, ts, diagColorReset,
				ev.Event, ev.Detail)
			if ev.GapSecs > 0 {
				line += fmt.Sprintf("  %s(%ds gap)%s", diagColorYellow, ev.GapSecs, diagColorReset)
			}
			b.WriteString(line + "\n")
			if ev.GapNote != "" {
				b.WriteString(fmt.Sprintf("    %s--- %s ---%s\n",
					diagColorRed, ev.GapNote, diagColorReset))
			}
		}
	}

	// Findings section
	if len(report.Findings) == 0 {
		b.WriteString(fmt.Sprintf("\n  %s✅ No issues detected%s\n\n",
			diagColorGreen, diagColorReset))
	} else {
		for _, f := range report.Findings {
			icon, color := findingSeverityStyle(f.Severity)
			b.WriteString(fmt.Sprintf("\n  %s%s FINDING: %s (%s)%s\n",
				color, icon, f.Summary, f.Severity, diagColorReset))
			b.WriteString(fmt.Sprintf("     Failure mode: %s\n", f.FailureMode))
			if len(f.Evidence) > 0 {
				b.WriteString("     Evidence:\n")
				for _, e := range f.Evidence {
					b.WriteString(fmt.Sprintf("     %s- %s%s\n", diagColorComment, e, diagColorReset))
				}
			}
			if len(f.Remediation) > 0 {
				b.WriteString("     Remediation:\n")
				for i, r := range f.Remediation {
					b.WriteString(fmt.Sprintf("     %s%d. %s%s\n", diagColorCyan, i+1, r, diagColorReset))
				}
			}
		}
		b.WriteString("\n")
	}

	return b.String()
}

// FormatDiagnosticJSON serializes a report as indented JSON.
func FormatDiagnosticJSON(report *DiagnosticReport) string {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"error": %q}`, err.Error())
	}
	return string(data)
}

// FormatDiagnosticSummary produces a one-line summary for --all mode.
func FormatDiagnosticSummary(report *DiagnosticReport) string {
	status := fmt.Sprintf("%s✅%s", diagColorGreen, diagColorReset)
	detail := "healthy"

	criticalCount := 0
	warningCount := 0
	for _, f := range report.Findings {
		switch f.Severity {
		case "critical":
			criticalCount++
		case "warning":
			warningCount++
		}
	}

	if criticalCount > 0 {
		status = fmt.Sprintf("%s❌%s", diagColorRed, diagColorReset)
		detail = fmt.Sprintf("%d critical", criticalCount)
		if warningCount > 0 {
			detail += fmt.Sprintf(", %d warning", warningCount)
		}
	} else if warningCount > 0 {
		status = fmt.Sprintf("%s⚠%s", diagColorYellow, diagColorReset)
		detail = fmt.Sprintf("%d warning", warningCount)
	}

	aliveStr := "alive"
	if !report.AgentState.IsAlive {
		aliveStr = "dead"
	} else if report.AgentState.IsIdle {
		aliveStr = "idle"
	} else {
		aliveStr = "active"
	}

	return fmt.Sprintf("  %s  %-10s  %-8s  inbox:%-3d  %s",
		status, report.Role, aliveStr, report.InboxState.MessageCount, detail)
}

// DiagnosableRoles returns the list of roles that can be diagnosed.
// Excludes non-agent roles (webhook, api) that don't have tmux panes.
func DiagnosableRoles() []string {
	exclude := map[string]bool{
		"webhook": true,
		"api":     true,
		"auto":    true,
	}
	var roles []string
	for _, r := range KnownRoles {
		if !exclude[r] && !IsHostedRole(r) && !IsModeRole(r) {
			roles = append(roles, r)
		}
	}
	sort.Strings(roles)
	return roles
}

// --- Helpers ---

func boolYesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func findingSeverityStyle(severity string) (icon, color string) {
	switch severity {
	case "critical":
		return "❌", diagColorRed
	case "warning":
		return "⚠ ", diagColorYellow
	case "info":
		return "ℹ️ ", diagColorCyan
	default:
		return "?", diagColorReset
	}
}
