package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// Daemon monitors agent inboxes and a trigger file for file-edit events.
type Daemon struct {
	session          string
	pollInterval     time.Duration
	debounceSecs     int
	triggerFile      string
	inboxSizes       map[string]int64
	lastTriggerSize  int64
	pendingSince     int64
	cronEntries      []bus.CronEntry
	lastCronLoad     int64
	lastLoopCheck    int64
	lastCompactCheck int64
	lastAlertKey     map[string]int64
	hasRunningProcs  bool
	hasRunningSpawns bool
	lastProcSize     int64
	lastSpawnSize    int64

	ollamaRoles     []string
	lastOllamaCheck int64
	ollamaFailCount int  // consecutive probe failures
	ollamaWasDown   bool // set while down, so recovery can be announced once
	ollamaRestarts  int  // capped at 3 to prevent restart loops
	ollamaURL       string
	ollamaModel     string

	lastAgentHealthCheck int64
	agentFailCounts      map[string]int  // role → consecutive liveness failures
	agentRestarts        map[string]int  // role → restart count (capped at 3)
	agentWasDown         map[string]bool // set while down, so recovery can be announced once
	lastExitSightedAt    int64           // last Claude agent-down this daemon recorded — see checkMassExit
	lastMassExitAt       int64           // when the last mass-agent-exit was raised (one per window)
	downAlerts           []string        // roles whose agent-down this sweep holds — see flushDownAlerts

	lastCleanupCheck      int64
	lastDiskPressureCheck int64
	diskBackoff           diskPressureBackoff // MUX-160: the ladder held after unclearable cycles
	lastTmuxLoadCheck     int64
	tmuxLoadWatch         bus.TmuxLoadWatch // MUX-254
	lastAutoClearCheck    int64
	lastPromptAgentStart  int64
	childMu               sync.Mutex  // guards starting a child against the shutdown handler
	stopping              bool        // set under childMu once TERM/INT arrives
	harness               *os.Process // the prompt harness this run started, under childMu
	tmuxSocketRecorded    bool
	lastSessionGoneCheck  time.Time
	lastRenameCheck       time.Time
	unlockInstance        func() // releases the instance locks; set by trapShutdown
	ollamaWarmingSince    int64

	lastIdleCheck        int64
	lastNonHookWake      map[string]int64 // role → last non-hook wake time (60s cooldown)
	lastIdleState        map[string]bool  // role → idle state last check, for transition detection
	activeUnnotifiedSeen map[string]int64 // role → when unnotified msgs first seen while "active"
	forceWakeCount       map[string]int   // role → force-deliveries this episode (churn cap)
	churnSuppressed      map[string]bool  // role → force-delivery suppressed until idle / drained

	lastTaskCheck       int64
	taskDeliveredAt     map[string]int64  // msgID → when its wake-up was sent
	taskLastPaneContent map[string]string // role → last pane hash, skips identical re-processing

	lastIdleTaskCheck int64
	idleTaskFirstSeen map[string]int64  // taskID → when first observed idle with in-flight task
	idleTaskRetried   map[string]bool   // taskID → request already re-queued once
	idleTaskDeclined  map[string]string // taskID → why its idle-task-rescue-declined row was written this episode (MUX-240)
	idleTaskWorkBlind map[string]bool   // taskID → its live-work-unknown row is written (MUX-253)
	idleRescueRows    map[string]bool   // taskID → its idle-task-rescue row is logged; read lazily once per sweep, nil until then

	lastHeartbeatCheck int64
	heartbeatInterval  int // seconds; 0 = disabled

	lastEditDiffCheck int64
	lastEditDiffHash  string // last observed `git diff --stat` hash

	lastTrackedTaskCheck int64

	safetyNetRetries map[string]int   // role → consecutive safety-net clears (storm cap)
	safetyNetLast    map[string]int64 // role → last safety-net clear

	lastPaneSweep   int64
	parkedSeen      map[string]string // role → parked prompt text observed last sweep
	lastParkedCheck int64
	parkedResubmits map[string]int // role → consecutive Enter-resubmit attempts

	lastServeCheck    int64
	serveCheckSentFor map[string]int64 // url → last browser-check sent

	lastEventSent map[string]int64 // "action:key" → last send (5-min dedup window)

	specDanglingPath  string    // pointer path last seen dangling; "" when it was not
	specDanglingSince time.Time // first consecutive sighting of specDanglingPath dangling

	editNotifyCount int   // messages sent to edit in the current budget window
	editWindowStart int64 // when the current budget window started

	lastActiveWatchdogCheck int64
	activeSince             map[string]int64 // role → when agent went active (0 = idle)
	lastActiveNudge         map[string]int64 // role → last long-active nudge
	activeNudgeCount        map[string]int   // role → nudges this episode (capped; reset on idle)

	lastStuckCheck  int64
	stuckSeen       map[string]int   // role → consecutive provider-loop sightings (debounce)
	stuckReloads    map[string]int   // role → auto-reload count (capped)
	lastStuckReload map[string]int64 // role → last auto-reload (cooldown)
	stuckGaveUp     map[string]bool  // role → alerted once after hitting the reload cap

	frozen frozenWatch // checkFrozenAgents' per-role memory (MUX-241)

	lastPermBlockCheck     int64
	lastCodexApprovalCheck int64
	permBlockSeen          map[string]int  // role → consecutive permission-block sightings (debounce)
	permBlocked            map[string]bool // role → re-notification suppressed while blocked
	permBlockAlerted       map[string]bool // role → alerted edit once for the current block

	lastDefinitionCheck  int64
	definitionSeen       map[string]int   // role → consecutive definition-less sightings (debounce)
	definitionless       map[string]bool  // role → flagged as running without its definition
	definitionReloads    map[string]int   // role → refuse-reloads so far (capped)
	lastDefinitionReload map[string]int64 // role → last refuse-reload (cooldown)
	definitionGaveUp     map[string]bool  // role → alerted once after hitting the reload cap

	lastAgentDefsCheck int64
	autoReloads        map[string]*autoReload // role → agent-defs reloads issued toward the installed state
	reloadCooldownSecs int64                  // cooldown between those reloads
	sandboxKnown       map[string]string      // role → last sandbox fingerprint the installed binary reported
	graphDeferral      map[string]string      // role → graph deferral last logged for it
	lastPaneSupervise  int64
	paneRecycleDone    bool  // recycle-on-install decided (once per daemon start)
	startedAt          int64 // daemon start time — recycle only panes that predate it

	lastPollHealthCheck int64
	pollGapSince        map[string]int64 // role → when a receipt gap first appeared (0 = none)
	pollGapAlerted      map[string]bool  // role → alerted edit once for the current gap
	pollGapRecovered    map[string]bool  // role → re-drive attempted for the current gap
	pollGapSkipLogged   map[string]bool  // role → delivery-gap-skip already logged for the current gap

	lastStallCheck  int64
	taskStallSeen   map[string]int  // task id → consecutive stall sightings (debounce)
	taskRedrives    map[string]int  // task id → redrive count (capped)
	stallBusyLogged map[string]bool // task id → stall-skipped-busy already logged

	lastForceRespondCheck int64
	frRung                map[string]int      // role → next escalation rung to fire
	frLastFire            map[string]int64    // role → when the last rung fired (cooldown)
	frPostponed           map[string]int      // role → override postponements this episode (capped)
	frHistory             map[string][]string // role → fired-rung history for the final alert

	// Injectable seams — tests drive these without tmux or provider resolution.
	frNotify     func(session, role string) error
	frDeliver    func(session, role string, force bool) error
	frIsIdle     func(session, role string) bool
	frPaneGated  func(role string) bool
	agentAlive   func(session, role string) bool
	windowNames  func(session string) ([]string, error)
	forceDeliver func(session, role string, force bool) (bus.DeliverResult, error)

	probeDefinition   func(session, role string) bus.DefinitionProbe
	capturePane       func(target string, lines int) (string, error)
	denyApproval      func(target string) error
	reserveReload     func(session, role string) (release func(), err error)
	reloadAgent       func(session, role string, release func()) error
	reloadSafe        func(session, role string) (bool, string)
	sandboxPrints     sandboxProbe
	snapshotAgentDown func(session, role string) (string, error)
	restartAgent      func(session, role string, heartbeat func()) error
	agentStarted      func(session, role string) bool
	restartUnstarted  func(session, role string, heartbeat func()) error
	untrustedExit     func(session, role string) bool
	untrustedTrusted  func(session, role string, trust bus.ClaudeTrust) bool
	loadClaudeTrust   func() bus.ClaudeTrust
	paneResumeID      func(session, role string) (string, bool)
	stopAgent         func(session, role string) error
	recordAgentExit   func(session, role string, at int64) error
	recentAgentExits  func(session string, now, window int64) ([]bus.ExitSighting, error)
	pendingWork       func(session string) func(role string) (unread, unanswered []string, err error) // one snapshot per watchdog sweep
	recoverFrozen     func(session, role, evidence string, heartbeat func()) error

	daemonRestarted map[string]bool // role → relaunched by checkAgentHealth, not yet verified
	pendingStop     map[string]bool // role → refused as unrestricted, termination not yet confirmed
	restartFailed   map[string]bool // role → last restart unverified (MUX-008); alive only by bus.AgentStarted

	lastBranchTick      int64
	lastBranch          string // branch the pending seconds belong to
	branchTimePending   int64  // accrued seconds not yet flushed to the ledger
	branchTimeRepoKey   string // cached RepoKey (stable per repo)
	lastBranchFlush     int64
	branchTimeInit      bool // first-tracking lifecycle event already logged
	branchTimeErrLogged bool // current flush-error state already logged
}

// New creates a new Daemon for the given session.
func New(session string, pollSecs, debounceSecs int) *Daemon {
	now := time.Now().Unix()

	// Discover which roles use local LLM. The prompt role is NOT baked in
	// here: its backend is runtime-switchable via the shell config, so
	// its membership is evaluated per tick in effectiveOllamaRoles — a
	// New()-time snapshot went stale the moment the user flipped
	// MUXCODE_PROMPT_BACKEND mid-session (review catch, 2026-08-27).
	ollamaRoles := bus.LocalLLMRoles()

	// Read Ollama config for health probes
	ollamaCfg := bus.DefaultOllamaConfig()

	return &Daemon{
		session:               session,
		pollInterval:          time.Duration(pollSecs) * time.Second,
		debounceSecs:          debounceSecs,
		triggerFile:           bus.TriggerFile(session),
		inboxSizes:            make(map[string]int64),
		lastAlertKey:          make(map[string]int64),
		lastLoopCheck:         now, // skip first interval — avoids stale alerts on startup
		lastCompactCheck:      now, // skip first interval — avoids stale alerts on startup
		lastOllamaCheck:       now, // skip first interval
		ollamaRoles:           ollamaRoles,
		ollamaURL:             ollamaCfg.BaseURL,
		ollamaModel:           ollamaCfg.Model,
		lastAgentHealthCheck:  now, // skip first interval
		agentFailCounts:       make(map[string]int),
		agentRestarts:         make(map[string]int),
		agentWasDown:          make(map[string]bool),
		lastNonHookWake:       make(map[string]int64),
		lastIdleState:         make(map[string]bool),
		activeUnnotifiedSeen:  make(map[string]int64),
		forceWakeCount:        make(map[string]int),
		churnSuppressed:       make(map[string]bool),
		taskDeliveredAt:       make(map[string]int64),
		taskLastPaneContent:   make(map[string]string),
		idleTaskFirstSeen:     make(map[string]int64),
		idleTaskRetried:       make(map[string]bool),
		idleTaskDeclined:      make(map[string]string),
		idleTaskWorkBlind:     make(map[string]bool),
		lastHeartbeatCheck:    now,
		heartbeatInterval:     bus.AgentHeartbeatInterval(),
		lastDiskPressureCheck: now,
		safetyNetRetries:      make(map[string]int),
		safetyNetLast:         make(map[string]int64),
		lastPaneSweep:         now,
		parkedSeen:            make(map[string]string),
		parkedResubmits:       make(map[string]int),
		lastServeCheck:        now,
		serveCheckSentFor:     make(map[string]int64),
		lastEventSent:         make(map[string]int64),
		editWindowStart:       now,
		activeSince:           make(map[string]int64),
		lastActiveNudge:       make(map[string]int64),
		activeNudgeCount:      make(map[string]int),
		stuckSeen:             make(map[string]int),
		stuckReloads:          make(map[string]int),
		lastStuckReload:       make(map[string]int64),
		stuckGaveUp:           make(map[string]bool),
		permBlockSeen:         make(map[string]int),
		permBlocked:           make(map[string]bool),
		permBlockAlerted:      make(map[string]bool),
		lastDefinitionCheck:   now, // skip first interval — launch-time panes are still pre-exec
		definitionSeen:        make(map[string]int),
		definitionless:        make(map[string]bool),
		definitionReloads:     make(map[string]int),
		lastDefinitionReload:  make(map[string]int64),
		definitionGaveUp:      make(map[string]bool),
		lastAgentDefsCheck:    now, // skip first interval — lets stamps settle on startup
		autoReloads:           make(map[string]*autoReload),
		reloadCooldownSecs:    autoReloadCooldownSecs,
		sandboxKnown:          make(map[string]string),
		graphDeferral:         make(map[string]string),
		lastPaneSupervise:     now, // skip first interval — the launcher owns launch-time pane creation; a sweep mid-launch sees half-built windows as pane-less and double-creates
		startedAt:             now,
		pollGapSince:          make(map[string]int64),
		pollGapAlerted:        make(map[string]bool),
		pollGapRecovered:      make(map[string]bool),
		pollGapSkipLogged:     make(map[string]bool),
		taskStallSeen:         make(map[string]int),
		taskRedrives:          make(map[string]int),
		stallBusyLogged:       make(map[string]bool),
		frRung:                make(map[string]int),
		frLastFire:            make(map[string]int64),
		frPostponed:           make(map[string]int),
		frHistory:             make(map[string][]string),
		frNotify:              bus.Notify,
		frDeliver: func(session, role string, force bool) error {
			_, err := bus.ForceDeliver(session, role, force)
			return err
		},
		frIsIdle: func(session, role string) bool {
			return bus.ResolveProvider(role).IsIdle(session, role)
		},
		frPaneGated: func(role string) bool {
			return bus.ResolveProvider(role).SelfPollsInbox()
		},
		agentAlive:        bus.IsAgentAlive,
		windowNames:       bus.TmuxListWindowNames,
		forceDeliver:      bus.ForceDeliver,
		probeDefinition:   bus.ProbeAgentDefinition,
		capturePane:       bus.TmuxCapturePaneLines,
		denyApproval:      bus.DenyCodexApproval,
		reserveReload:     bus.ReserveReload,
		reloadAgent:       bus.ReloadAgentReserved,
		reloadSafe:        bus.AutoReloadSafe,
		sandboxPrints:     backgroundProbe(bus.SandboxFingerprinter(time.Duration(autoReloadCooldownSecs) * time.Second)),
		snapshotAgentDown: bus.SnapshotAgentDown,
		restartAgent:      bus.RestartLocalAgent,
		agentStarted:      bus.AgentStarted,
		restartUnstarted:  bus.RestartNeverStartedAgent,
		untrustedExit:     bus.HoldUntrustedClaudeExit,
		untrustedTrusted:  bus.UntrustedClaudeFolderTrusted,
		loadClaudeTrust:   bus.LoadClaudeTrust,
		paneResumeID:      bus.PaneResumeID,
		recordAgentExit:   bus.RecordAgentExit,
		recentAgentExits:  defaultRecentAgentExits,
		pendingWork: func(session string) func(string) ([]string, []string, error) {
			return bus.NewPendingWork(session).For
		},
		recoverFrozen: func(session, role, evidence string, heartbeat func()) error {
			_, err := bus.KillAgent(session, role, bus.KillOptions{Source: bus.KillSourceDaemon, Evidence: evidence, Heartbeat: heartbeat})
			return err
		},
		stopAgent: func(session, role string) error {
			return stopMarked(session, role, bus.MarkAgentStopped, func(s, r string) error { return bus.GracefulStop(s, r, false) })
		},
		daemonRestarted: make(map[string]bool),
		pendingStop:     make(map[string]bool),
		restartFailed:   make(map[string]bool),
	}
}

// acquireDaemonLock ensures only one daemon runs per session — the flock on
// daemon.lock every version takes — and publishes it as the owner of
// daemon.owner, whose record lock `upgrade-daemons` asks the kernel about when
// ps cannot run (bus.AcquireInstanceLock). Nothing else in the daemon may open
// daemon.owner: closing any descriptor of it releases the record lock.
// Returns an unlock function, or an error if another daemon is already running.
func acquireDaemonLock(session string) (func(), error) {
	unlock, err := bus.AcquireInstanceLock(bus.DaemonLockPath(session), bus.DaemonOwnerPath(session))
	if errors.Is(err, bus.ErrLockHeld) {
		return nil, fmt.Errorf("another daemon is already running for session %s", session)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open daemon lock: %w", err)
	}
	return unlock, nil
}

// Run starts the main daemon loop. It never returns under normal operation.
// Acquires a per-session flock to prevent duplicate daemon processes — stale
// daemons from previous session starts cause duplicate tmux notifications.
func (d *Daemon) Run() error {
	if err := bus.ReportLegacyBusDirConflict(d.session); err != nil {
		fmt.Fprintf(os.Stderr, "  %v\n", err)
		return err
	}
	busDir := bus.BusDir(d.session)
	os.Setenv(bus.BusDirEnv, busDir)
	bus.ExportSessionBusEnv(d.session)

	// Set BUS_SESSION so downstream code (ResolveProviderCLI → BusSession())
	// resolves the correct session. Without this, BusSession() falls through
	// to "default" and runtime overrides (e.g. hot-reload CLI changes) are
	// never read — the daemon resolves stale provider defaults for agents
	// that were hot-reloaded to a different CLI.
	os.Setenv("BUS_SESSION", d.session)

	// Single-instance enforcement: exit immediately if another daemon is running
	unlock, err := acquireDaemonLock(d.session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  %s\n", err)
		bus.LogLifecycle(d.session, "error", "daemon", "lock-failed", err.Error())
		return err
	}
	defer unlock()
	d.trapShutdown(unlock)

	build := bus.BuildInfo()
	bus.LogLifecycleWithPID(d.session, "info", "daemon", "started",
		fmt.Sprintf("Poll: %ds, Debounce: %ds, Version: %s", int(d.pollInterval.Seconds()), d.debounceSecs, build.Version),
		os.Getpid())
	if err := bus.WriteDaemonVersion(d.session, build); err != nil {
		bus.LogLifecycle(d.session, "warn", "daemon", "version-write-failed", err.Error())
	}
	d.sealGateAuthority()

	fmt.Println("  Agent Bus Daemon")
	fmt.Printf("  Version: %s\n", build.Version)
	fmt.Printf("  Session: %s\n", d.session)
	fmt.Printf("  Bus: %s\n", busDir)
	fmt.Printf("  Trigger: %s\n", d.triggerFile)
	fmt.Printf("  Poll: %ds  Debounce: %ds  Msg-check: %ds\n", int(d.pollInterval.Seconds()), d.debounceSecs, msgCheckSecs())
	if len(d.ollamaRoles) > 0 {
		fmt.Printf("  Ollama monitoring: %s (roles: %s)\n", d.ollamaURL, strings.Join(d.ollamaRoles, ", "))
	}
	if d.heartbeatInterval > 0 {
		fmt.Printf("  Agent heartbeat: every %ds\n", d.heartbeatInterval)
	}
	fmt.Println()

	for {
		d.checkRestartRequest()
		d.touchKeepalive()
		d.checkActiveSpec()
		d.checkInboxes()
		d.checkTrigger()
		d.checkCron()
		d.checkProcs()
		d.checkSpawns()
		d.checkLoops()
		d.checkActiveWatchdog()
		d.checkStuckProviders()
		d.checkFrozenAgents()
		d.checkStuckPermissions()
		d.checkCodexApprovals()
		d.checkDefinitionless()
		d.checkAgentDefs()
		d.checkCompaction()
		d.checkOllama()
		d.checkRestartVerifications()
		d.checkAgentHealth()
		d.checkIdleAgents()
		d.checkParkedInput()
		d.checkPaneSweep()
		d.checkPollHealth()
		d.checkForceRespond()
		d.checkControlPanes()
		d.checkWindowFKeyLabels()
		d.checkNonHookTasks()
		d.checkTrackedTasks()
		d.checkGuardDenials()
		d.checkStalledTasks()
		d.checkGraphRuns()
		d.checkNonHookEdits()
		d.checkIdleTaskCompletion()
		d.checkHeartbeat()
		d.checkServeHealth()
		d.checkCleanup()
		d.checkDiskPressure()
		d.checkTmuxLoad()
		d.checkAutoClear()
		d.checkPromptAgent()
		d.checkTmuxSocket()
		d.checkSessionGone()
		d.checkSessionRenamed()
		d.checkBranchTime()
		time.Sleep(d.pollInterval)
	}
}

// shutdownHarnessGrace bounds the harness stop on TERM/INT, inside the 2 s an
// upgrade-daemons rollout or the reaper allows the daemon before KILL.
const shutdownHarnessGrace = 1500 * time.Millisecond

// trapShutdown makes TERM and INT stop this daemon's children before it exits
// (MUX-184 Decision 4): before, the harness it started survived every daemon
// kill, reparented to launchd, and polled forever — sub-defect C, the source
// of 14 orphaned harnesses on 2026-09-14. Its only children are the headless
// harnesses StartPromptAgent launches; procs are started by the CLI, not the
// daemon, and are left alone. The harness this run started is stopped through
// its process handle (bus.StopOwnChild), which covers the moment before it
// takes its owner lock; any other is stopped on the proof of that lock
// (bus.StopSessionHarness), never the pid in its marker file. childMu keeps
// the poll loop from starting one after the stop has begun. An
// upgrade-daemons re-exec sends no signal, so its children carry on across it.
func (d *Daemon) trapShutdown(unlock func()) {
	d.unlockInstance = unlock
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		sig := <-sigCh
		d.childMu.Lock()
		d.stopping = true
		var stopped []string
		if d.harness != nil && bus.StopOwnChild(d.harness, shutdownHarnessGrace) {
			stopped = append(stopped, fmt.Sprintf("prompt pid %d", d.harness.Pid))
		}
		stopped = append(stopped, bus.StopSessionHarness(d.session, shutdownHarnessGrace)...)
		bus.LogLifecycle(d.session, "info", "daemon", "daemon-stopped",
			fmt.Sprintf("%v: stopped %d harness process(es) %v before exit", sig, len(stopped), stopped))
		unlock()
		os.Exit(0)
	}()
}

// checkRestartRequest re-execs this daemon's own executable on an
// `upgrade-daemons` restart request (bus.TakeRestartTarget) — the road by
// which a rollout that cannot run ps cycles it without signalling it. On
// success it does not return; a failed exec is logged and the daemon carries
// on, on the build it has.
func (d *Daemon) checkRestartRequest() {
	binary, ok := bus.TakeRestartTarget(bus.DaemonRestartRequestPath(d.session))
	if !ok {
		return
	}
	bus.LogLifecycle(d.session, "info", "daemon", "daemon-reexec", "re-exec "+binary+" on an upgrade-daemons restart request")
	if err := bus.ReexecForRestart(binary); err != nil {
		bus.LogLifecycle(d.session, "error", "daemon", "daemon-reexec-failed", err.Error())
	}
}

// refreshInboxSizes updates the tracked inbox sizes without sending notifications.
// Call this after programmatically adding messages to prevent checkInboxes from
// re-notifying for messages that were already handled.
func (d *Daemon) refreshInboxSizes() {
	for _, role := range bus.KnownRoles {
		inboxPath := bus.InboxPath(d.session, role)
		info, err := os.Stat(inboxPath)
		if err != nil {
			d.inboxSizes[role] = 0
			continue
		}
		d.inboxSizes[role] = info.Size()
	}
}

// checkInboxes polls all agent inboxes for new messages.
// When inbox growth is detected, writes the trigger file (via Notify) so
// agents running `muxcode inbox --poll` pick up the messages. Also sends
// a display-message for human visibility.
//
// cmd/send.go already calls Notify() for direct recipients. The daemon
// catches messages that arrive without a Notify (e.g. auto-CC, hooks).
func (d *Daemon) checkInboxes() {
	for _, role := range bus.KnownRoles {
		inboxPath := bus.InboxPath(d.session, role)
		info, err := os.Stat(inboxPath)
		if err != nil {
			d.inboxSizes[role] = 0
			continue
		}

		size := info.Size()
		prev := d.inboxSizes[role]

		if size > prev && size > 0 {
			// Reviewed transition: once per review completion (MUX-007) — see WriteReviewedMarker
			if role == "edit" {
				prev := bus.ReadReviewedMarker(d.session)
				if reply, ok := bus.NewestMessageFrom(d.session, "edit", "review"); ok && reply.ID != "" && reply.ID != prev {
					if err := bus.WriteReviewedMarker(d.session, reply.ID); err != nil {
						// fail closed — see WriteReviewedMarker
						fmt.Fprintf(os.Stderr, "  [daemon] reviewed marker write failed — transition withheld: %v\n", err)
					} else {
						bus.TransitionWorkflow(d.session, bus.StateReviewed, "daemon:review-complete",
							bus.WithOutcome("review", "complete"))

						if run, node, why, owned := graphOwnedReview(d.session, reply); owned {
							bus.LogLifecycle(d.session, "info", "daemon", "plan-verify-graph-owned", fmt.Sprintf(
								"review %s answers graph run %s node %s — %s; no daemon verify-spec", reply.ID, run, node, why))
						} else {
							if run != "" {
								bus.LogLifecycle(d.session, "info", "daemon", "plan-verify-graph-unowned", fmt.Sprintf(
									"review %s answers graph run %s node %s, but %s — the daemon verify-spec follows its verdict", reply.ID, run, node, why))
							}
							outcome, evidence := bus.ReviewReplyOutcome(reply)
							d.notifyPlanOnReview(reply.ID, outcome, evidence)
						}
					}
				}
			}

			// Only notify if the inbox has actionable (request-type) messages.
			// Response-only inbox growth (e.g. heartbeat-ack routed to edit
			// via daemon→edit normalization) should not wake agents — responses
			// are informational and get consumed on the next natural wake-up.
			if !bus.HasActionableMessages(d.session, role) {
				d.inboxSizes[role] = size
				continue
			}

			// Notify writes the trigger file and optionally sends a
			// display-message. Dedup is handled inside Notify via
			// file locking + cooldown.
			ts := time.Now().Format("15:04:05")
			fmt.Printf("  %s  New message(s) for %s — notifying\n", ts, role)
			bus.LogLifecycle(d.session, "info", "daemon", "inbox-notify", role)
			_ = bus.Notify(d.session, role)
		}

		d.inboxSizes[role] = size
	}
}

// graphOwnedReview reports whether the graph run that dispatched a review
// owns its verification. The run and node come from the request the reply's
// ReplyTo names, read from the bus log, else from that request's task record;
// a reply with no ReplyTo names no request and is not graph-owned. Ownership
// is the request's stamp, never whether some run is live: a review edit
// requests by hand while a run waits on a gate is the only verification that
// work gets (MUX-219; plan verified each phase of run 1794626267 twice).
//
// A stamped review is owned only when a verify-spec node is reachable from its
// node in the run's frozen graph (Graph.VerifyNodeReachable, MUX-251) — 50 and
// 55 have one, 30, 70, 80 and 90 do not, and before MUX-251 their reviews were
// suppressed with nothing verifying them. An unreadable run is not owned. why
// names the verify node, or the reason a stamped review is not owned; it is
// empty for an unstamped one.
func graphOwnedReview(session string, reply bus.Message) (run, node, why string, owned bool) {
	run, node = graphReviewStamp(session, reply)
	if run == "" {
		return "", "", "", false
	}
	g, err := bus.ReadGraphRunGraph(session, run)
	if err != nil {
		return run, node, fmt.Sprintf("its run is unreadable (%v)", err), false
	}
	if verifier, ok := g.VerifyNodeReachable(node); ok {
		return run, node, "its " + verifier + " node verifies it", true
	}
	return run, node, "no verify-spec node is reachable from it", false
}

func graphReviewStamp(session string, reply bus.Message) (run, node string) {
	if reply.ReplyTo == "" {
		return "", ""
	}
	if req, ok := bus.FindRequestByID(session, reply.ReplyTo); ok && req.GraphRun != "" {
		return req.GraphRun, req.GraphNode
	}
	if t, err := bus.ReadTask(session, reply.ReplyTo); err == nil && t.GraphRun != "" {
		return t.GraphRun, t.GraphNode
	}
	return "", ""
}

// notifyPlanOnReview sends a verification request to the plan agent after
// review completion, if an active spec is set and the review chain is
// configured to notify plan (NotifyPlanOn) on this review's outcome. A passing
// review that finds no active spec sends nothing and writes a
// `plan-verify-skipped` row naming it (MUX-251): it once returned silently,
// and three stories' reviews recorded no time with nothing saying why.
//
// The outcome is the review's own verdict, read from the reply's EXIT
// sentinel by bus.ReviewReplyOutcome; "" means none could be established. An unknown
// verdict, or one NotifyPlanOn does not list, withholds the send with a
// `plan-verify-withheld <outcome> <review-id> (<evidence>)` row and leaves the
// movement marker unwritten, so a later passing review still fires. Before
// MUX-172 the gate was asked about a literal "success", so `["success"]` and
// `["*"]` behaved alike and plan was sent to verify against reviews that had
// returned must-fix findings — four times on 2026-09-09.
//
// Three Phase 3 controls then gate the send (MUX-007):
//
//   - The spec pointer is presented only when it provably resolves inside
//     the repo. The pointer is agent-written data like the changed-files
//     list, and the message instructs a read of it — so an unprovable
//     pointer (external path, or repoDir unavailable this tick) withholds
//     the fire rather than passing the raw string through (review
//     must-fix 2026-09-01: the old code only checked resolvABLE pointers,
//     so an absolute external pointer sailed past when repoDir was "").
//     A pointer naming a missing spec likewise withholds — asking plan to
//     verify a file that is not there is the confusing downstream failure
//     checkActiveSpec exists to report properly. The movement marker is
//     not written on a withheld fire, so the next completion retries.
//   - The movement gate suppresses the fire when the state fingerprint is
//     unchanged since the last one: nothing moved, so there is nothing to
//     verify. Suppression requires positive evidence (a non-empty
//     fingerprint) — with none the fire proceeds as before.
//   - The changed-files list is repo-scoped before it is presented, so the
//     message only ever names repo-relative paths and never instructs a
//     read outside the repo (a live echo once named the user's credentials
//     file; the receiving agent declining by judgement was not a control).
//
// Branch active-time recording rides this same pass as one extra sentence
// naming the branch; the procedure it refers to lives in the planner agent
// definition rather than being restated in every message. The sentence is
// omitted for ignored branches (main/master by default), which accrue no time,
// and when the session directory cannot be resolved — falling back to the
// daemon's cwd there would name a foreign repo's branch and have plan record
// time against the wrong one.
//
// Its "Changed files" are the code files whose content differs from the last
// daemon-fired verification's — dirty now, or committed since its HEAD
// (bus.ChangedSinceVerification over bus.CodeChangeState, stored beside the
// movement marker) — every dirty non-docs file when none is on record,
// uncapped. Before MUX-150 it was the workflow's
// LastFiles — the last ≤ 5 paths of whichever write batch ran last — and on
// 2026-09-08 it named plan's own spec write and none of eight dirty Go files.
// A graph-owned review writes neither marker nor state (MUX-219), so the next
// daemon-fired list also covers what that run's own verification saw.
func (d *Daemon) notifyPlanOnReview(reviewID, outcome, evidence string) {
	if outcome == "" {
		bus.LogLifecycle(d.session, "warn", "daemon", "plan-verify-withheld",
			fmt.Sprintf("unknown %s (%s)", reviewID, evidence))
		return
	}
	if !bus.ChainShouldNotifyPlan("review", outcome) {
		bus.LogLifecycle(d.session, "info", "daemon", "plan-verify-withheld",
			fmt.Sprintf("%s %s (%s)", outcome, reviewID, evidence))
		return
	}

	specPath := bus.ReadActiveSpec(d.session)
	if specPath == "" {
		bus.LogLifecycle(d.session, "warn", "daemon", "plan-verify-skipped", "no active spec: review "+reviewID)
		return
	}

	repoDir := bus.SessionRepoDir(d.session)

	resolved := bus.ResolveSpecPath(repoDir, specPath)
	if resolved == "" {
		bus.LogLifecycle(d.session, "warn", "daemon", "plan-verify-skipped",
			"active spec pointer not provably inside the repo: "+specPath)
		return
	}
	if _, err := os.Stat(resolved); err != nil {
		bus.LogLifecycle(d.session, "warn", "daemon", "plan-verify-skipped", "spec missing: "+specPath)
		return
	}

	fp := bus.VerifyMovementFingerprint(d.session, repoDir)
	if fp != "" && fp == bus.ReadVerifyMovementMarker(d.session) {
		bus.LogLifecycle(d.session, "info", "daemon", "plan-verify-suppressed", "nothing moved since last verify-spec")
		return
	}

	state := bus.CodeChangeState(repoDir)
	files := strings.Join(bus.ChangedSinceVerification(repoDir, state, bus.ReadVerifyChangeState(d.session)), ", ")
	if files == "" {
		files = "(none verified in the repo working tree)"
	}

	timeInstruction := bus.BranchTimeInstruction(d.session, repoDir)

	planMsg := fmt.Sprintf(
		"Review complete — verify progress against spec %s. Changed files (repo-relative): %s. "+
			"Read the spec and those repo files — the repo working tree is the source of truth for what changed — "+
			"determine which acceptance criteria and phase steps "+
			"are now satisfied, check them off (- [ ] to - [x]), and update the status field if a phase is complete.%s "+
			"Reply to edit with a summary of what was verified.",
		specPath, files, timeInstruction,
	)

	msg := bus.NewMessage("daemon", "plan", "request", "verify-spec", planMsg, "")
	if err := bus.Send(d.session, msg); err != nil {
		fmt.Fprintf(os.Stderr, "  [daemon] failed to send plan verification: %v\n", err)
		return
	}

	if fp != "" {
		if err := bus.WriteVerifyMovementMarker(d.session, fp); err != nil {
			// fire anyway — see WriteVerifyMovementMarker
			fmt.Fprintf(os.Stderr, "  [daemon] verify-movement marker write failed: %v\n", err)
		}
	}
	if state != nil {
		if err := bus.WriteVerifyChangeState(d.session, state); err != nil {
			fmt.Fprintf(os.Stderr, "  [daemon] verify change-state write failed: %v\n", err)
		}
	}

	ts := time.Now().Format("15:04:05")
	fmt.Printf("  %s  Review complete — notifying plan to verify spec\n", ts)
	bus.LogLifecycle(d.session, "info", "daemon", "plan-verify", specPath)
	_ = bus.Notify(d.session, "plan")
	d.refreshInboxSizes()
}

// checkActiveSpec keeps the active-spec pointer honest (MUX-007 Phase 3):
// the close-out move to completed/ is followed automatically, and a pointer
// whose file is simply gone is reported to edit instead of surfacing later
// as a failed close-spec guard or a verify-spec against a nonexistent path.
// An unset pointer under a live spec-requiring run is reported too
// (alertSpecUnsetLiveRun, MUX-168). shouldSendEvent's per-key cooldown keeps
// a persistent condition from alerting every poll.
//
// A dangling pointer is reported only once it has stayed dangling across
// consecutive checks for specDanglingDebounce (MUX-228): a ship checks out
// main a few seconds before the pull brings a closed-out spec back, and a
// spec parked to backlog/ dangles for the moment before its pointer moves.
// Any other outcome, or a different path, restarts the debounce.
func (d *Daemon) checkActiveSpec() {
	res := bus.ReconcileActiveSpec(d.session, bus.SessionRepoDir(d.session))
	if res.Outcome != bus.SpecPointerDangling {
		d.specDanglingPath = ""
	}
	switch res.Outcome {
	case bus.SpecPointerRepointed:
		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Active spec followed its close-out move: %s\n", ts, res.NewPath)
		bus.LogLifecycle(d.session, "info", "daemon", "spec-repoint",
			fmt.Sprintf("%s -> %s", res.Path, res.NewPath))
	case bus.SpecPointerDangling:
		if d.specDanglingSettled(res.Path) && d.shouldSendEvent("spec-dangling", res.Path) {
			bus.LogLifecycle(d.session, "warn", "daemon", "spec-dangling", res.Path)
			if d.shouldNotifyEdit("event") {
				msg := bus.NewMessage("daemon", "edit", "event", "spec-dangling",
					fmt.Sprintf("Active spec pointer names a missing file: %s — repoint it with 'muxcode spec set <path>' or clear it with 'muxcode spec clear'.", res.Path), "")
				if err := bus.Send(d.session, msg); err == nil {
					d.refreshInboxSizes()
				}
			}
		}
	case bus.SpecPointerUnset:
		d.alertSpecUnsetLiveRun()
	}
}

// specDanglingDebounceDefault is ten times the ~3 s ship gap observed on
// 2026-11-14, and short against a spec file that is really gone.
const specDanglingDebounceDefault = 30 * time.Second

// specDanglingDebounce is how long the active-spec pointer must stay dangling
// before checkActiveSpec reports it: MUXCODE_SPEC_DANGLING_DEBOUNCE_SECS when
// it is a non-negative integer (0 reports on first sighting, as before
// MUX-228), else specDanglingDebounceDefault.
func specDanglingDebounce() time.Duration {
	if v := os.Getenv("MUXCODE_SPEC_DANGLING_DEBOUNCE_SECS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
	}
	return specDanglingDebounceDefault
}

// specDanglingSettled records path as dangling — starting the debounce when
// it differs from the path last seen dangling — and reports whether it has
// now dangled for specDanglingDebounce.
func (d *Daemon) specDanglingSettled(path string) bool {
	now := time.Now()
	if d.specDanglingPath != path {
		d.specDanglingPath, d.specDanglingSince = path, now
	}
	return now.Sub(d.specDanglingSince) >= specDanglingDebounce()
}

// alertSpecUnsetLiveRun reports an unset pointer while a running graph run
// whose template RequiresSpec still reads it: a `spec-unset-live-run` warn
// row and an event to edit naming the run, once per run per
// shouldSendEvent cooldown. An unset pointer with no such run is normal and
// stays silent.
//
// Unset is the one outcome ReconcileActiveSpec cannot repair, and the run
// does not notice it either — spec_phases_remaining reads "no spec" as
// "nothing remaining" and routes a spec-to-pr loop to final-gate with phases
// open. Before MUX-168 a session re-init removed the pointer under a live
// run and nothing looked; a deliberate `spec clear` mid-run is announced
// here for the same reason.
func (d *Daemon) alertSpecUnsetLiveRun() {
	runID := liveRunRequiringSpec(d.session)
	if runID == "" || !d.shouldSendEvent("spec-unset-live-run", runID) {
		return
	}
	bus.LogLifecycle(d.session, "warn", "daemon", "spec-unset-live-run", runID)
	if !d.shouldNotifyEdit("event") {
		return
	}
	msg := bus.NewMessage("daemon", "edit", "event", "spec-unset-live-run",
		fmt.Sprintf("No active spec is set, but graph run %s requires one and is still running — its spec-phase conditions now read as no phases remaining. Re-point it with 'muxcode spec set <path>', or cancel the run.", runID), "")
	if err := bus.Send(d.session, msg); err == nil {
		d.refreshInboxSizes()
	}
}

// liveRunRequiringSpec returns the oldest running graph run whose frozen
// template RequiresSpec, or "" when there is none.
func liveRunRequiringSpec(session string) string {
	for _, run := range bus.ScanInFlightGraphRuns(session) {
		if g, err := bus.ReadGraphRunGraph(session, run.ID); err == nil && g.RequiresSpec {
			return run.ID
		}
	}
	return ""
}

// checkTrigger monitors the trigger file for file-edit events with debouncing.
func (d *Daemon) checkTrigger() {
	info, err := os.Stat(d.triggerFile)
	if err != nil || info.Size() == 0 {
		return
	}

	size := info.Size()
	now := time.Now().Unix()

	if size != d.lastTriggerSize {
		if d.pendingSince == 0 {
			ts := time.Now().Format("15:04:05")
			fmt.Printf("  %s  Claude edits detected, waiting to stabilize...\n", ts)
		}
		d.pendingSince = now
		d.lastTriggerSize = size
	} else if d.pendingSince > 0 {
		elapsed := now - d.pendingSince
		if elapsed >= int64(d.debounceSecs) {
			d.routeTrigger()
			// Truncate the trigger file
			f, err := os.OpenFile(d.triggerFile, os.O_WRONLY|os.O_TRUNC, 0644)
			if err == nil {
				f.Close()
			}
			d.pendingSince = 0
			d.lastTriggerSize = 0
		}
	}
}

// routeTrigger reads the trigger file, extracts unique file paths, and sends
// an aggregate analyze event. Individual file routing (test/deploy/build) is
// handled by claude-teach-hook.sh to avoid duplicate messages.
func (d *Daemon) routeTrigger() {
	f, err := os.Open(d.triggerFile)
	if err != nil {
		return
	}
	defer f.Close()

	// Collect unique file paths
	seen := make(map[string]bool)
	var files []string

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		// Format: "timestamp filepath" — split by first space
		parts := strings.SplitN(line, " ", 2)
		var fp string
		if len(parts) == 2 {
			fp = strings.TrimSpace(parts[1])
		} else {
			fp = parts[0]
		}
		if fp != "" && !seen[fp] {
			seen[fp] = true
			files = append(files, fp)
		}
	}

	if len(files) == 0 {
		return
	}

	ts := time.Now().Format("15:04:05")
	fmt.Printf("  %s  Edits stabilized — routing %d file(s)\n", ts, len(files))
	bus.LogLifecycle(d.session, "info", "daemon", "trigger-route",
		fmt.Sprintf("%d file(s): %s", len(files), strings.Join(files, ", ")))

	if !bus.RouteToRole(d.session, "analyze", "analyze-route") {
		return
	}
	bus.TransitionWorkflow(d.session, bus.StateAnalyzing, "daemon:analyze-route",
		bus.WithFiles(files))

	// Send aggregate event to analyze agent
	fileList := strings.Join(files, ", ")
	analyzePayload := fmt.Sprintf("Claude edited files: %s — Read those files and explain what was changed and why.", fileList)
	msg := bus.NewMessage("daemon", "analyze", "event", "analyze", analyzePayload, "")
	if err := bus.Send(d.session, msg); err != nil {
		if !errors.Is(err, bus.ErrNoConsumer) { // the refusal logs its own send-no-consumer row
			fmt.Fprintf(os.Stderr, "  [route] failed to send analyze event: %v\n", err)
		}
		return
	}

	// Notify the analyze agent
	if err := bus.Notify(d.session, "analyze"); err != nil {
		fmt.Fprintf(os.Stderr, "  [route] failed to notify analyze: %v\n", err)
	}

	// Refresh inbox sizes so checkInboxes doesn't re-notify for the
	// message we just sent (prevents double notification).
	d.refreshInboxSizes()
}

// loadCron reloads cron entries from disk at most once per 10 seconds.
// Skips loading if the cron file is empty or missing.
func (d *Daemon) loadCron() {
	now := time.Now().Unix()
	if now-d.lastCronLoad < 10 {
		return
	}

	// Skip if cron file is empty or missing
	info, err := os.Stat(bus.CronPath(d.session))
	if err != nil || info.Size() == 0 {
		d.cronEntries = nil
		d.lastCronLoad = now
		return
	}

	entries, err := bus.ReadCronEntries(d.session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [cron] failed to read cron entries: %v\n", err)
		return
	}
	d.cronEntries = entries
	d.lastCronLoad = now
}

// checkCron iterates cached cron entries, fires due ones, and updates state.
func (d *Daemon) checkCron() {
	d.loadCron()

	now := time.Now().Unix()
	fired := false
	for _, entry := range d.cronEntries {
		if !bus.CronDue(entry, now) {
			continue
		}

		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Cron firing: %s → %s:%s\n", ts, entry.ID, entry.Target, entry.Action)
		bus.LogLifecycle(d.session, "info", "daemon", "cron-fire",
			fmt.Sprintf("%s → %s:%s", entry.ID, entry.Target, entry.Action))

		msgID, err := bus.ExecuteCron(d.session, entry)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  [cron] failed to execute %s: %v\n", entry.ID, err)
			continue
		}

		fired = true

		// Update last run timestamp
		if err := bus.UpdateLastRun(d.session, entry.ID, now); err != nil {
			fmt.Fprintf(os.Stderr, "  [cron] failed to update last_run for %s: %v\n", entry.ID, err)
		}

		// Append history
		histEntry := bus.CronHistoryEntry{
			CronID:    entry.ID,
			TS:        now,
			MessageID: msgID,
			Target:    entry.Target,
			Action:    entry.Action,
		}
		if err := bus.AppendCronHistory(d.session, histEntry); err != nil {
			fmt.Fprintf(os.Stderr, "  [cron] failed to append history for %s: %v\n", entry.ID, err)
		}

		// Notify target agent (harness panes are skipped inside Notify)
		if err := bus.Notify(d.session, entry.Target); err != nil {
			fmt.Fprintf(os.Stderr, "  [cron] failed to notify %s: %v\n", entry.Target, err)
		}
	}

	if fired {
		// Refresh inbox sizes after cron messages to prevent double notification
		d.refreshInboxSizes()
		// Force cron reload on next cycle so updated last_run_ts values are picked up
		d.lastCronLoad = 0
	}
}

// checkProcs polls running background processes and notifies owners on completion.
// Skips entirely if proc file is empty/missing and no running procs are tracked.
func (d *Daemon) checkProcs() {
	// Skip if proc file is empty/missing and no running procs cached
	info, err := os.Stat(bus.ProcPath(d.session))
	currentSize := int64(0)
	if err == nil {
		currentSize = info.Size()
	}
	if currentSize == 0 && !d.hasRunningProcs {
		return
	}
	// Reset running flag if file size changed (new proc may have been added)
	if currentSize != d.lastProcSize {
		d.hasRunningProcs = true
		d.lastProcSize = currentSize
	}

	completed, err := bus.RefreshProcStatus(d.session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [proc] failed to refresh proc status: %v\n", err)
		return
	}

	// Update running state: check if any procs are still running
	entries, _ := bus.ReadProcEntries(d.session)
	hasRunning := false
	for _, e := range entries {
		if e.Status == "running" {
			hasRunning = true
			break
		}
	}
	d.hasRunningProcs = hasRunning

	if len(completed) == 0 {
		return
	}

	for _, entry := range completed {
		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Process completed: %s (status: %s, exit: %d)\n",
			ts, entry.ID, entry.Status, entry.ExitCode)
		bus.LogLifecycle(d.session, "info", "daemon", "proc-complete",
			fmt.Sprintf("%s status=%s exit=%d", entry.ID, entry.Status, entry.ExitCode))

		payload := fmt.Sprintf("Background process completed: %s\n  Command: %s\n  Status: %s  Exit code: %d\n  Log: %s",
			entry.ID, entry.Command, entry.Status, entry.ExitCode, entry.LogFile)

		msg := bus.NewMessage("proc", entry.Owner, "event", "proc-complete", payload, "")
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [proc] failed to send completion event to %s: %v\n", entry.Owner, err)
			continue
		}

		// Notify uses display-message for all Claude Code panes (safe, non-intrusive).
		// Harness panes are skipped inside Notify() — they poll inbox directly.
		if err := bus.Notify(d.session, entry.Owner); err != nil {
			fmt.Fprintf(os.Stderr, "  [proc] failed to notify %s: %v\n", entry.Owner, err)
		}

		// Mark as notified
		_ = bus.UpdateProcEntry(d.session, entry.ID, func(e *bus.ProcEntry) {
			e.Notified = true
		})
	}

	d.refreshInboxSizes()
}

// checkSpawns polls running spawned agents and notifies owners on completion.
// Skips entirely if spawn file is empty/missing and no running spawns are tracked.
// Notices come from the registry's persisted owed completions
// (bus.NotifySpawnCompletions), not from what this pass's refresh returned:
// another process's refresh, or a failed send, must not lose one.
func (d *Daemon) checkSpawns() {
	// Skip if spawn file is empty/missing and no running spawns cached
	info, err := os.Stat(bus.SpawnPath(d.session))
	currentSize := int64(0)
	if err == nil {
		currentSize = info.Size()
	}
	if currentSize == 0 && !d.hasRunningSpawns {
		return
	}
	// Reset running flag if file size changed (new spawn may have been added)
	if currentSize != d.lastSpawnSize {
		d.hasRunningSpawns = true
		d.lastSpawnSize = currentSize
	}

	if _, err := bus.RefreshSpawnStatus(d.session); err != nil {
		fmt.Fprintf(os.Stderr, "  [spawn] failed to refresh spawn status: %v\n", err)
		return
	}

	// Update running state: check if any spawns are still running
	entries, _ := bus.ReadSpawnEntries(d.session)
	hasRunning := false
	for _, e := range entries {
		if e.Status == "running" {
			hasRunning = true
			break
		}
	}
	d.hasRunningSpawns = hasRunning

	sent := bus.NotifySpawnCompletions(d.session)
	if len(sent) == 0 {
		return
	}
	for _, n := range sent {
		fmt.Printf("  %s  Spawn completed: %s (role: %s, window: %s)\n",
			time.Now().Format("15:04:05"), n.Entry.ID, n.Entry.Role, n.Entry.Window)
	}
	d.refreshInboxSizes()
}

// checkLoops runs loop detection every 60 seconds and sends alerts to the edit agent.
// Deduplicates alerts within a 10-minute cooldown to avoid spamming.
func (d *Daemon) checkLoops() {
	now := time.Now().Unix()
	if now-d.lastLoopCheck < 60 {
		return
	}
	d.lastLoopCheck = now

	alerts := bus.CheckAllLoops(d.session)
	if len(alerts) == 0 {
		return
	}

	// Filter out alerts that were already sent within the cooldown window.
	// Cooldown (600s) must exceed detection window (300s) to prevent
	// loop-detected events from sustaining their own detection window.
	fresh := bus.FilterNewAlerts(alerts, d.lastAlertKey, 600)
	if len(fresh) == 0 {
		return
	}

	for _, alert := range fresh {
		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Loop detected: %s (%s)\n", ts, alert.Role, alert.Type)
		bus.LogLifecycle(d.session, "warn", "daemon", "loop-detected",
			fmt.Sprintf("%s type=%s", alert.Role, alert.Type))

		if !d.shouldSendEvent("loop-detected", alert.Role) {
			continue
		}
		if !d.shouldNotifyEdit("event") {
			continue
		}
		msg := bus.NewMessage("daemon", "edit", "event", "loop-detected", alert.Message, "")
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [guard] failed to send loop alert: %v\n", err)
			continue
		}
		if err := bus.Notify(d.session, "edit"); err != nil {
			fmt.Fprintf(os.Stderr, "  [guard] failed to notify edit: %v\n", err)
		}
	}

	d.refreshInboxSizes()
}

// activeWatchdogSecs returns how long an agent may be continuously active
// before the watchdog nudges it. Configurable via MUXCODE_ACTIVE_WATCHDOG_SECS
// (0 disables). Default 600s (10 minutes).
func activeWatchdogSecs() int64 {
	if v := os.Getenv("MUXCODE_ACTIVE_WATCHDOG_SECS"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return 600
}

// activeWatchdogMaxNudges returns the maximum number of long-active advisories
// the watchdog will queue during a single continuous-active episode before going
// silent (until the agent returns to idle, which resets the count). This bounds
// the inbox pile-up that would otherwise grow one advisory per threshold window
// indefinitely. Configurable via MUXCODE_ACTIVE_WATCHDOG_MAX_NUDGES. Default 2.
func activeWatchdogMaxNudges() int {
	if v := os.Getenv("MUXCODE_ACTIVE_WATCHDOG_MAX_NUDGES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return 2
}

// checkActiveWatchdog detects an agent that has been continuously "active"
// (not at the idle ❯ prompt) for longer than the threshold — e.g. a runaway
// multi-minute think churning over contradictory data — and queues a one-time
// advisory into the agent's own inbox suggesting it summarize and escalate to
// the user rather than re-deriving. The advisory is delivered when the agent
// next becomes idle (combined-notification path), so it never interrupts work.
//
// Scoped to hook providers (IsAgentIdle is unreliable for non-hook TUIs) and
// skips agents legitimately blocked on --wait/--poll, reloading, or harness
// panes. Runs every 60s.
func (d *Daemon) checkActiveWatchdog() {
	threshold := activeWatchdogSecs()
	if threshold <= 0 {
		return
	}
	now := time.Now().Unix()
	if now-d.lastActiveWatchdogCheck < 60 {
		return
	}
	d.lastActiveWatchdogCheck = now

	for _, role := range bus.KnownRoles {
		// Own pane only — hosted roles share their host's pane.
		if bus.WindowForRole(role) != role {
			continue
		}
		if bus.IsReloading(d.session, role) {
			d.activeSince[role] = 0
			d.activeNudgeCount[role] = 0
			continue
		}
		if bus.IsHarnessActive(d.session, role) {
			continue
		}
		// A TUI with no idle prompt glyph reads as active every cycle and would
		// false-positive; only prompt-bearing providers are watched.
		if provider := bus.ResolveProvider(role); provider.IdlePromptChar() == "" {
			continue
		}
		// Legitimate long-running blocks: an agent draining a --wait delegation
		// or actively polling its inbox is "active" by design, not stuck.
		if bus.IsWaiting(d.session, role) || bus.IsPolling(d.session, role) {
			d.activeSince[role] = 0
			d.activeNudgeCount[role] = 0
			continue
		}

		if bus.IsAgentIdle(d.session, role) {
			d.activeSince[role] = 0
			d.activeNudgeCount[role] = 0
			continue
		}

		// Agent is active — track the start of this active spell.
		if d.activeSince[role] == 0 {
			d.activeSince[role] = now
			continue
		}
		dur := now - d.activeSince[role]
		if dur < threshold {
			continue
		}
		// Re-nudge at most once per threshold window while still active.
		if last, ok := d.lastActiveNudge[role]; ok && (now-last) < threshold {
			continue
		}
		// Cap total advisories per active-episode so the inbox doesn't accumulate
		// one long-active message per threshold window indefinitely (the churn the
		// user hit). 0 disables advisories entirely (never nudge). Reset happens
		// when the agent returns to idle above.
		if d.activeNudgeCount[role] >= activeWatchdogMaxNudges() {
			continue
		}
		d.lastActiveNudge[role] = now
		d.activeNudgeCount[role]++

		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Active watchdog: %s active %s with no idle return — nudging to escalate (%d/%d)\n",
			ts, role, formatWatchdogDuration(dur), d.activeNudgeCount[role], activeWatchdogMaxNudges())
		bus.LogLifecycle(d.session, "warn", "daemon", "active-watchdog",
			fmt.Sprintf("%s active %ds", role, dur))

		advisory := fmt.Sprintf(
			"You have been active %s with no return to idle. If you are stuck on contradictory "+
				"or unverifiable data, STOP re-deriving — summarize the conflict and escalate to "+
				"the user with what you know and what you cannot resolve. Note: PII-sensitive "+
				"reads (run/watch/api output) are scrubbed; never measure lengths/sizes/counts "+
				"over scrubbed text — verify via a non-PII aggregation instead.",
			formatWatchdogDuration(dur))
		msg := bus.NewMessage("daemon", role, "event", "long-active", advisory, "")
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [watchdog] failed to queue advisory for %s: %v\n", role, err)
		}
	}
}

// formatWatchdogDuration renders a second count as a compact "Xm" / "Xm Ys".
func formatWatchdogDuration(secs int64) string {
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	m := secs / 60
	s := secs % 60
	if s == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm %ds", m, s)
}

// stuckReloadCap is the max number of automatic reloads the stuck-provider
// watchdog will attempt for a single role before giving up and alerting edit.
const stuckReloadCap = 3

// stuckReloadCooldownSecs is the minimum gap between automatic reloads of the
// same role — long enough for a relaunched agent to settle before re-judging.
const stuckReloadCooldownSecs int64 = 180

// checkStuckProviders auto-reloads non-hook agents (OpenCode/Codex) wedged in
// a provider-side loop or fatal request-validation error. The agent process
// stays alive+active in this state, so checkAgentHealth (dead-process restart)
// and checkIdleAgents (idle wake-up) never fire — the agent would spin forever.
//
// A signature must persist across two consecutive checks (~60s apart) before a
// reload fires, so a transient single error the agent recovers from is ignored.
// Reloads are capped per role and rate-limited to avoid reload storms; on
// hitting the cap the watchdog alerts edit once and stops. Runs every 60s.
func (d *Daemon) checkStuckProviders() {
	if os.Getenv("MUXCODE_STUCK_RELOAD_DISABLE") == "1" {
		return
	}
	now := time.Now().Unix()
	if now-d.lastStuckCheck < 60 {
		return
	}
	d.lastStuckCheck = now

	for _, role := range bus.KnownRoles {
		// Own pane only; skip reloading/harness panes.
		if bus.WindowForRole(role) != role {
			continue
		}
		if bus.IsReloading(d.session, role) || bus.IsHarnessActive(d.session, role) {
			continue
		}
		// Only scrape-road providers exhibit this wedge — the pane is their sole
		// evidence; a hook provider reports through its hooks.
		if !bus.ResolveProvider(role).PaneIsEvidence() {
			continue
		}
		// A dead agent is handled by checkAgentHealth's restart path.
		if !d.agentAlive(d.session, role) {
			delete(d.stuckSeen, role)
			continue
		}

		target := bus.PaneTarget(d.session, role)
		content, err := d.capturePane(target, 60)
		if err != nil {
			continue
		}
		if !bus.PaneShowsProviderLoop(content) {
			delete(d.stuckSeen, role)
			d.stuckGaveUp[role] = false // recovered — re-arm alerting
			continue
		}

		// Two-sighting debounce.
		d.stuckSeen[role]++
		if d.stuckSeen[role] < 2 {
			continue
		}

		// Cap reached — alert edit once, then stop auto-reloading.
		if d.stuckReloads[role] >= stuckReloadCap {
			if !d.stuckGaveUp[role] {
				d.stuckGaveUp[role] = true
				ts := time.Now().Format("15:04:05")
				fmt.Printf("  %s  Stuck-provider watchdog: %s still wedged after %d reloads — giving up\n", ts, role, stuckReloadCap)
				bus.LogLifecycle(d.session, "error", "daemon", "stuck-provider-giveup",
					fmt.Sprintf("%s wedged after %d reloads", role, stuckReloadCap))
				if d.shouldSendEvent("agent-stuck", role) && d.shouldNotifyEdit("event") {
					msg := bus.NewMessage("daemon", "edit", "event", "agent-stuck",
						fmt.Sprintf("%s is wedged in a provider loop and did not recover after %d auto-reloads — manual intervention needed (try: muxcode reload %s --model <other>).", role, stuckReloadCap, role), "")
					if err := bus.Send(d.session, msg); err == nil {
						_ = bus.Notify(d.session, "edit")
					}
				}
			}
			continue
		}

		// Cooldown between reloads.
		if last, ok := d.lastStuckReload[role]; ok && (now-last) < stuckReloadCooldownSecs {
			continue
		}

		d.stuckReloads[role]++
		d.lastStuckReload[role] = now
		delete(d.stuckSeen, role)

		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Stuck-provider watchdog: %s wedged in provider loop — auto-reloading (attempt %d/%d)\n",
			ts, role, d.stuckReloads[role], stuckReloadCap)
		bus.LogLifecycle(d.session, "warn", "daemon", "stuck-provider-reload",
			fmt.Sprintf("%s auto-reload %d/%d", role, d.stuckReloads[role], stuckReloadCap))

		// Reload in a goroutine — GracefulStop + relaunch blocks several
		// seconds; the reload marker (set first by ReloadAgent) makes the next
		// poll cycles skip this role. Reload in place (keep current CLI/model).
		go func(r string) {
			if err := bus.ReloadAgent(d.session, r, "", "", false); err != nil {
				fmt.Fprintf(os.Stderr, "  [watchdog] auto-reload of %s failed: %v\n", r, err)
			}
		}(role)
	}
}

// safetyNetMaxRetries caps safety-net delivery retries within one window, so a
// TUI that genuinely cannot accept input is not stormed with injections.
const safetyNetMaxRetries = 3

// safetyNetRetryWindowSecs is how long a role's exhausted safety-net retry
// budget stays spent before it refills. The budget caps delivery retries at
// safetyNetMaxRetries per window so a genuinely unresponsive TUI can't be
// stormed with injections, while still guaranteeing that a stuck-but-idle agent
// is retried again later instead of being abandoned until someone runs
// `muxcode deliver --force`.
const safetyNetRetryWindowSecs int64 = 60

// safetyNetBudgetAvailable reports whether role may spend a safety-net delivery
// retry now, refilling an exhausted budget once the retry window has elapsed.
//
// The refill is the whole point. The only other reset is the active transition
// in checkIdleAgents (!isIdle && wasIdle), which requires the agent to PROCESS a
// message — the very thing a failed delivery prevents. So an agent whose
// send-keys injections all dropped would burn its budget, never go active, never
// reset, and sit idle with an actionable message indefinitely: the bus looks
// dead, and only a manual `muxcode deliver <role> --force` recovers it. Observed
// live on the review agent, twice. Refilling on a timer bounds the retry rate
// without ever abandoning the agent.
func (d *Daemon) safetyNetBudgetAvailable(role string, now int64) bool {
	if last, ok := d.safetyNetLast[role]; ok && now-last >= safetyNetRetryWindowSecs {
		d.safetyNetRetries[role] = 0
	}
	return d.safetyNetRetries[role] < safetyNetMaxRetries
}

// spendSafetyNetRetry records one safety-net delivery retry for role.
func (d *Daemon) spendSafetyNetRetry(role string, now int64) {
	d.safetyNetRetries[role]++
	d.safetyNetLast[role] = now
	if d.safetyNetRetries[role] >= safetyNetMaxRetries {
		// Budget just ran out — say so. A silently-exhausted budget is exactly
		// what made this failure mode look like a dead bus rather than a stuck
		// agent. It will refill after safetyNetRetryWindowSecs.
		bus.LogLifecycle(d.session, "warn", "daemon", "safety-net-exhausted", role)
	}
}

// permBlockCheckSecs is the polling interval for the permission-block watchdog.
const permBlockCheckSecs int64 = 30

// permBlockDebounce is the number of consecutive sightings of a permission-block
// signature required before the watchdog acts. Avoids reacting to a transient
// live prompt a human is about to approve.
const permBlockDebounce = 2

// checkStuckPermissions breaks the re-notification loop that forms when a
// hook-provider (Claude Code) agent is wedged at a REJECTED permission prompt it
// can never satisfy autonomously — e.g. `./build.sh` denied with no human to
// approve. The agent never sends a response, so its request stays actionable and
// the idle-delivery safety net re-wakes it endlessly (each active→idle flap
// resets the retry counter), while the requester hangs forever waiting.
//
// Unlike checkStuckProviders (non-hook providers, auto-reload), this targets
// hook providers and only ALERTS edit + suppresses re-delivery (d.permBlocked).
// It never reloads and never fabricates a response. Suppression is lifted
// automatically by clearPermBlock once the pane no longer shows a block
// signature (the agent recovered or the user intervened) or the pending request
// drains. Opt out with MUXCODE_PERMBLOCK_WATCHDOG_DISABLE=1.
func (d *Daemon) checkStuckPermissions() {
	if os.Getenv("MUXCODE_PERMBLOCK_WATCHDOG_DISABLE") == "1" {
		return
	}
	now := time.Now().Unix()
	if now-d.lastPermBlockCheck < permBlockCheckSecs {
		return
	}
	d.lastPermBlockCheck = now

	for _, role := range bus.KnownRoles {
		// Own pane only; skip hosted/reloading/harness panes.
		if bus.WindowForRole(role) != role {
			continue
		}
		if bus.IsReloading(d.session, role) || bus.IsHarnessActive(d.session, role) {
			continue
		}
		// Claude only — scrape-road wedges belong to checkStuckProviders, and
		// the permission-prompt model is Claude Code's.
		if !bus.IsClaudeTUI(bus.ResolveProvider(role)) {
			continue
		}
		// A dead agent is handled by checkAgentHealth's restart path.
		if !bus.IsAgentAlive(d.session, role) {
			d.clearPermBlock(role)
			continue
		}
		// Only meaningful while an actionable request is pending and unanswered —
		// that is exactly what the loop re-delivers. With nothing pending, any
		// "permission" text in the pane is harmless scrollback.
		if !bus.HasActionableMessages(d.session, role) {
			d.clearPermBlock(role)
			continue
		}

		target := bus.PaneTarget(d.session, role)
		content, err := bus.TmuxCapturePaneLines(target, 60)
		if err != nil {
			continue
		}
		if !bus.PaneShowsPermissionBlock(content) {
			// Signature gone — block cleared / recovered. Re-arm + resume delivery.
			d.clearPermBlock(role)
			continue
		}

		// Debounce: require consecutive sightings before acting.
		d.permBlockSeen[role]++
		if d.permBlockSeen[role] < permBlockDebounce {
			continue
		}

		// Suppress re-notification so checkIdleAgents stops waking the agent.
		d.permBlocked[role] = true

		// Alert edit once per block.
		if !d.permBlockAlerted[role] {
			d.permBlockAlerted[role] = true
			ts := time.Now().Format("15:04:05")
			fmt.Printf("  %s  Permission-block watchdog: %s wedged at a rejected permission prompt — suppressing re-notification, alerting edit\n", ts, role)
			bus.LogLifecycle(d.session, "warn", "daemon", "permission-blocked", role)
			if d.shouldSendEvent("permission-blocked", role) && d.shouldNotifyEdit("event") {
				msg := bus.NewMessage("daemon", "edit", "event", "permission-blocked",
					fmt.Sprintf("%s is stuck at a rejected permission prompt (a command was denied with no human to approve) and cannot finish its request — re-notification suppressed to stop the loop. Fix the agent's tool permissions or relaunch it with bypass-permissions, then re-send the request.", role), "")
				if err := bus.Send(d.session, msg); err == nil {
					_ = bus.Notify(d.session, "edit")
				}
			}
		}
	}
}

// clearPermBlock re-arms the permission-block watchdog for a role: it resets the
// sighting counter and, if the role was suppressed, lifts the suppression and
// logs that delivery has resumed. Called when the block signature clears, the
// pending request drains, or the agent dies.
func (d *Daemon) clearPermBlock(role string) {
	delete(d.permBlockSeen, role)
	if d.permBlocked[role] {
		d.permBlocked[role] = false
		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Permission-block watchdog: %s recovered — resuming delivery\n", ts, role)
		bus.LogLifecycle(d.session, "info", "daemon", "permission-block-cleared", role)
	}
	d.permBlockAlerted[role] = false
}

// codexApprovalCheckSecs is the polling interval for the approval-prompt
// watchdog. Well inside the 600s task timeout it exists to pre-empt.
const codexApprovalCheckSecs int64 = 15

// codexApprovalRoleEligible reports whether a role's pane can raise a
// command-approval prompt at all. This is what keeps an Escape — Codex's
// interrupt — away from a role running `-a never`, which executes without
// asking and would simply lose its turn's work.
func codexApprovalRoleEligible(role string) bool {
	return bus.WindowForRole(role) == role &&
		bus.CodexRoleIsReadOnly(role) &&
		bus.ResolveProvider(role).Name() == "codex"
}

// checkCodexApprovals answers the escalation prompts `-a on-request` raises for
// review and analyze. That policy is not what stops those roles executing —
// in-sandbox commands still run without asking — so the prompt only appears
// when one tries to reach outside, which their instructions already forbid.
// With no human at the pane the answer can only be no.
//
// Unlike checkStuckPermissions this needs no pending inbox: the agent parks
// mid-turn having already consumed its request, showing neither spinner nor ❯,
// so nothing else in the daemon sees it.
//
// Opt out with MUXCODE_CODEX_APPROVAL_WATCHDOG_DISABLE=1.
func (d *Daemon) checkCodexApprovals() {
	if os.Getenv("MUXCODE_CODEX_APPROVAL_WATCHDOG_DISABLE") == "1" {
		return
	}
	now := time.Now().Unix()
	if now-d.lastCodexApprovalCheck < codexApprovalCheckSecs {
		return
	}
	d.lastCodexApprovalCheck = now

	for _, role := range bus.KnownRoles {
		if !codexApprovalRoleEligible(role) {
			continue
		}
		if bus.IsReloading(d.session, role) || bus.IsHarnessActive(d.session, role) {
			continue
		}
		if !d.agentAlive(d.session, role) {
			continue
		}
		target := bus.PaneTarget(d.session, role)
		content, err := d.capturePane(target, 20)
		if err != nil || !bus.CodexApprovalPromptLive(content) {
			continue
		}
		if err := d.denyApproval(target); err != nil {
			continue
		}
		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Approval watchdog: denied an escalation prompt for %s — no human is at that pane to grant it\n", ts, role)
		bus.LogLifecycle(d.session, "warn", "daemon", "approval-denied", role)
		if d.shouldSendEvent("approval-denied", role) && d.shouldNotifyEdit("event") {
			msg := bus.NewMessage("daemon", "edit", "event", "approval-denied",
				fmt.Sprintf("%s asked to run a command it is not permitted to run and parked at the prompt; the watchdog answered no so the turn could continue. A read-only role should not be attempting execution — check its definition if this repeats.", role), "")
			if err := bus.Send(d.session, msg); err == nil {
				_ = bus.Notify(d.session, "edit")
			}
		}
	}
}

// agentDefsCheckSecs is the polling interval for the agent-definition watchdog.
const agentDefsCheckSecs int64 = 10

// checkAgentDefs auto-reloads a running agent whose launch-time state no longer
// matches what is installed, so reinstalling muxcode reaches agents without a
// manual `muxcode reload`. Two kinds of state are compared, each stamped by
// RunAgentLaunch to a per-session file that survives the daemon restart
// `./build.sh` triggers:
//
//   - the definition file (bus/agentdefs.go) against its current on-disk hash;
//     a missing stamp is seeded as the baseline, not treated as a change
//   - a Codex agent's sandbox flags (bus/launch_sandbox.go) against what the
//     installed binary would launch now; a missing stamp counts as stale, since
//     the launch predates stamping, and a probe that gives no answer leaves the
//     last one standing (installedSandbox); the probe runs off the poll loop
//     (backgroundProbe), so its answer reaches a later check
//
// Every reload toward one installed state — definition hash and sandbox
// fingerprint together — draws on one budget, cooled down and capped
// (reloadDue), whichever change triggered it: a reload that cannot land the new
// stamps never loops. A reload also waits until bus.AutoReloadSafe passes, so a
// running build or test is never interrupted, nor a role a running graph run is
// about to dispatch to (MUX-217) — that deferral is logged once per run and node
// (agent-defs-reload-deferred) and spends no budget, so the reload fires on the
// first check after the run releases the role. The orchestrator (edit) and
// autonomous (auto) agents are never auto-reloaded — they drive everything
// else. A dead agent picks up the new state when checkAgentHealth restarts it.
// Opt out with MUXCODE_AGENTDEFS_WATCH_DISABLE=1.
func (d *Daemon) checkAgentDefs() {
	if os.Getenv("MUXCODE_AGENTDEFS_WATCH_DISABLE") == "1" {
		return
	}
	now := time.Now().Unix()
	if now-d.lastAgentDefsCheck < agentDefsCheckSecs {
		return
	}
	d.lastAgentDefsCheck = now

	roles := d.autoReloadRoles()
	sandboxWant, err := d.sandboxPrints(d.session, roles)
	if err != nil {
		bus.LogLifecycle(d.session, "warn", "daemon", "sandbox-fingerprint-failed", err.Error())
	}

	for _, role := range roles {
		onDisk, defChanged := d.definitionChanged(role)
		want, known := d.installedSandbox(role, sandboxWant)
		sandboxStale := want != "" && bus.ReadLaunchSandbox(d.session, role) != want
		if !defChanged && !sandboxStale {
			continue
		}
		target := reloadTarget{definition: onDisk, sandbox: want, sandboxKnown: known}
		if !d.reloadDue(role, target, now) || !d.agentAlive(d.session, role) {
			continue
		}
		if ok, reason := d.reloadSafe(d.session, role); !ok {
			d.logGraphDeferral(role, reason)
			continue
		}
		release, err := d.reserveReload(d.session, role)
		if err != nil {
			continue
		}
		delete(d.graphDeferral, role)
		d.recordReload(role, target, now)

		event, reason := "agent-defs-reload", "definition changed on disk"
		if sandboxStale {
			if defChanged {
				reason += "; Codex sandbox differs from the installed muxcode"
			} else {
				event, reason = "codex-sandbox-reload", "Codex sandbox differs from the installed muxcode"
			}
		}
		fmt.Printf("  %s  Agent-defs watchdog: %s %s — auto-reloading\n", time.Now().Format("15:04:05"), role, reason)
		bus.LogLifecycle(d.session, "info", "daemon", event, fmt.Sprintf("%s %s — auto-reload", role, reason))

		// The marker is taken here, before this iteration's graph tick, so the
		// executor holds any dispatch to the role until the relaunch is done.
		go func(r string, release func()) {
			if err := d.reloadAgent(d.session, r, release); err != nil {
				fmt.Fprintf(os.Stderr, "  [watchdog] agent-defs auto-reload of %s failed: %v\n", r, err)
			}
		}(role, release)
	}
}

// logGraphDeferral writes one agent-defs-reload-deferred row when a pending
// reload of role waits on a graph run, and again only when the run or node it
// waits on changes; other unsafe reasons are not logged.
func (d *Daemon) logGraphDeferral(role, reason string) {
	if !strings.HasPrefix(reason, bus.GraphReloadDeferralPrefix) || d.graphDeferral[role] == reason {
		return
	}
	d.graphDeferral[role] = reason
	bus.LogLifecycle(d.session, "info", "daemon", "agent-defs-reload-deferred", role+": "+reason)
}

// installedSandbox returns the sandbox fingerprint role would launch with now,
// and whether any probe has answered for role yet: probed's answer for role —
// "" when the installed binary gives it no sandbox — else the last answer any
// probe gave. A probe that failed, is backing off or left role out says nothing
// about the install. Read as "no sandbox", it moved role's reload target, and
// recovery moved it back, each switch resetting the budget, so a reload that
// never lands repeated every cooldown past the cap. Until a probe first answers
// for role, its sandbox is not judged.
func (d *Daemon) installedSandbox(role string, probed map[string]string) (string, bool) {
	if fp, ok := probed[role]; ok {
		d.sandboxKnown[role] = fp
		return fp, true
	}
	fp, ok := d.sandboxKnown[role]
	return fp, ok
}

// sandboxProbe reports each role's installed sandbox fingerprint, nil when it
// has no answer (bus.SandboxFingerprinter).
type sandboxProbe func(session string, roles []string) (map[string]string, error)

// backgroundProbe keeps probe off the poll loop: each call returns the answer
// of the last probe to finish since the previous call — nil when none has — and
// starts the next unless one is still running, so probe is never run twice at
// once. The probe spawns the installed binary under a 30 s timeout, the
// keepalive age at which `muxcode watch --monitor` relaunches a daemon; run
// inline, a slow one stalled inbox delivery and graph dispatch and risked a
// spurious restart.
func backgroundProbe(probe sandboxProbe) sandboxProbe {
	var mu sync.Mutex
	var running bool
	var lastFPs map[string]string
	var lastErr error
	return func(session string, roles []string) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		fps, err := lastFPs, lastErr
		lastFPs, lastErr = nil, nil
		if !running {
			running = true
			go func() {
				f, e := probe(session, roles)
				mu.Lock()
				lastFPs, lastErr, running = f, e, false
				mu.Unlock()
			}()
		}
		return fps, err
	}
}

// autoReloadRoles returns the roles checkAgentDefs may reload: own-window
// agents other than edit and auto, not mid-reload and not on the local harness.
func (d *Daemon) autoReloadRoles() []string {
	var roles []string
	for _, role := range bus.ReloadableRoles() {
		if role == "edit" || role == "auto" || bus.WindowForRole(role) != role {
			continue
		}
		if bus.IsReloading(d.session, role) || bus.IsHarnessActive(d.session, role) {
			continue
		}
		roles = append(roles, role)
	}
	return roles
}

// autoReloadCap and autoReloadCooldownSecs bound the watchdog's reloads toward
// one installed state: a reload that does not land the new stamps — a failed
// stop, or a launch whose environment fingerprints differently — is retried
// after the cooldown and given up on at the cap, so it can never loop.
const (
	autoReloadCap                = 3
	autoReloadCooldownSecs int64 = 300
)

// reloadTarget is the installed state a reload moves a role onto.
type reloadTarget struct {
	definition   string // on-disk definition hash
	sandbox      string // installed Codex sandbox fingerprint, "" for none
	sandboxKnown bool   // a probe has answered for the role
}

// continuedBy reports whether a budget spent toward t still counts toward next:
// the same state, or next only learns the sandbox t was aimed at before any
// probe answered. Learning it is not an install, and the probe answers a check
// late, so every daemon start would otherwise grant a role a second budget.
func (t reloadTarget) continuedBy(next reloadTarget) bool {
	return t == next || (!t.sandboxKnown && t.definition == next.definition)
}

// autoReload counts the reloads issued to move a role onto one installed state.
type autoReload struct {
	target   reloadTarget
	attempts int
	last     int64
	gaveUp   bool
}

// reloadDue reports whether earlier reloads of role toward target leave room
// for another: under the cap and past the cooldown. A new target starts a fresh
// budget; one continuing the budget's target (reloadTarget.continuedBy) keeps
// it and replaces that target. Reaching the cap is logged once.
func (d *Daemon) reloadDue(role string, target reloadTarget, now int64) bool {
	r := d.autoReloads[role]
	if r == nil || !r.target.continuedBy(target) {
		return true
	}
	r.target = target
	if r.attempts >= autoReloadCap {
		if !r.gaveUp {
			r.gaveUp = true
			bus.LogLifecycle(d.session, "warn", "daemon", "agent-defs-reload-gave-up",
				fmt.Sprintf("%s still differs from the installed definition or Codex sandbox after %d reloads — run `muxcode reload %s`", role, r.attempts, role))
		}
		return false
	}
	return now-r.last >= d.reloadCooldownSecs
}

// recordReload counts a reload issued toward target. Called on the daemon's own
// goroutine, never from the reload's.
func (d *Daemon) recordReload(role string, target reloadTarget, now int64) {
	r := d.autoReloads[role]
	if r == nil || !r.target.continuedBy(target) {
		r = &autoReload{}
		d.autoReloads[role] = r
	}
	r.target = target
	r.attempts++
	r.last = now
}

// definitionChanged returns role's on-disk definition hash and whether it
// differs from the one its agent launched with. With no stamp yet it seeds one
// and reports no change.
func (d *Daemon) definitionChanged(role string) (string, bool) {
	onDisk := bus.AgentDefHash(role)
	if onDisk == "" {
		return "", false
	}
	stamp := bus.ReadAgentDefHash(d.session, role)
	if stamp == "" {
		bus.StampAgentDefHash(d.session, role)
		return onDisk, false
	}
	return onDisk, onDisk != stamp
}

// checkCompaction runs compaction checks every 120 seconds and sends recommendations
// to the role itself. Deduplicates alerts within a 10-minute cooldown.
func (d *Daemon) checkCompaction() {
	now := time.Now().Unix()
	if now-d.lastCompactCheck < 120 {
		return
	}
	d.lastCompactCheck = now

	th := bus.DefaultCompactThresholds()
	alerts := bus.CheckCompaction(d.session, th)
	if len(alerts) == 0 {
		return
	}

	// Filter out alerts that were already sent within the cooldown window (600s = 10 min)
	fresh := bus.FilterNewCompactAlerts(alerts, d.lastAlertKey, 600)
	if len(fresh) == 0 {
		return
	}

	for _, alert := range fresh {
		// "Context is high" is a LEVEL signal, not an edge event: while one
		// advisory is still unread, a second tells the agent nothing new. The
		// 600s cooldown only rate-limits — it never caps — and system actions are
		// exempt from inbox dedup, so nothing else bounds this. Left unchecked the
		// advisories accumulate for as long as the agent declines to act on them
		// (observed: 239 copies over ~27h, which then wedged that agent's delivery
		// path entirely). Skip while one is already pending.
		if bus.HasPendingAction(d.session, alert.Role, "daemon", "compact-recommended") {
			continue
		}

		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Compact recommended: %s (total: %s)\n", ts, alert.Role, formatDaemonBytes(alert.TotalBytes))
		bus.LogLifecycle(d.session, "warn", "daemon", "compact-alert",
			fmt.Sprintf("%s total=%s", alert.Role, formatDaemonBytes(alert.TotalBytes)))

		msg := bus.NewMessage("daemon", alert.Role, "event", "compact-recommended", alert.Message, "")
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [compact] failed to send compact alert to %s: %v\n", alert.Role, err)
			continue
		}
		// Notify uses display-message for all Claude Code panes (safe, non-intrusive).
		// Harness panes are skipped inside Notify() — they poll inbox directly.
		if err := bus.Notify(d.session, alert.Role); err != nil {
			fmt.Fprintf(os.Stderr, "  [compact] failed to notify %s: %v\n", alert.Role, err)
		}
	}

	d.refreshInboxSizes()
}

// effectiveOllamaRoles returns the roles under Ollama health right now:
// the launch-time env snapshot plus — evaluated per call — the prompt
// role while its supervision is enabled and its backend is local Ollama.
// The prompt backend is runtime-switchable (PromptBackend reads the
// shell config on every call), so membership must be too. The helper
// only ever ADDS prompt: an explicit MUXCODE_PROMPT_CLI=local in the
// snapshot alongside backend=opencode is contradictory config, and
// removing snapshot entries here would silently mask it.
func (d *Daemon) effectiveOllamaRoles() []string {
	if !bus.PromptAgentEnabled() || bus.PromptBackend(d.session) != "ollama" {
		return d.ollamaRoles
	}
	for _, r := range d.ollamaRoles {
		if r == "prompt" {
			return d.ollamaRoles
		}
	}
	return append(append([]string{}, d.ollamaRoles...), "prompt")
}

// checkOllama runs Ollama health probes every 30 seconds for roles using local LLM.
// Detection timeline: 30s first probe, 60s alert, 90s restart attempt.
// Caps automatic restarts at 3 to prevent restart loops.
func (d *Daemon) checkOllama() {
	roles := d.effectiveOllamaRoles()
	if len(roles) == 0 {
		return
	}

	now := time.Now().Unix()
	if now-d.lastOllamaCheck < 30 {
		return
	}
	d.lastOllamaCheck = now

	// Run inference probe (0 = env-configurable default, MUXCODE_OLLAMA_PROBE_SECS)
	err := bus.CheckOllamaInference(d.ollamaURL, d.ollamaModel, 0)

	// Also check for agent failure sentinels
	hasSentinels := bus.HasOllamaFailSentinel(d.session)

	ts := time.Now().Format("15:04:05")

	if err == nil && !hasSentinels {
		// Healthy
		d.ollamaWarmingSince = 0
		if d.ollamaWasDown {
			// Recovery detected
			fmt.Printf("  %s  Ollama recovered — inference probe healthy\n", ts)
			bus.LogLifecycle(d.session, "info", "daemon", "ollama-recovered", "")
			d.ollamaWasDown = false
			d.ollamaFailCount = 0

			alert := bus.FormatOllamaAlert("recovered", roles, "Ollama is responsive again")
			msg := bus.NewMessage("daemon", "edit", "event", "ollama-recovered", alert, "")
			if sendErr := bus.Send(d.session, msg); sendErr != nil {
				fmt.Fprintf(os.Stderr, "  [ollama] failed to send recovery alert: %v\n", sendErr)
			}
			d.refreshInboxSizes()
		}
		return
	}

	// Not-confirmed-dead grace (MUX-109): a probe timeout against a server
	// that still answers /api/ps is not proof of a wedge. Two live states
	// produce it — WARMING (model not in memory yet; a restart discards
	// the load in progress and the ladder kills every attempt in a loop)
	// and STRAINED (model loaded, single completion slot saturated by
	// long thinking completions; observed live 2026-08-27 when the ladder
	// killed Ollama twice under the integration script's load, destroying
	// in-flight work each time). Both get the same bounded grace before
	// failures count; a truly dead or hung server fails the /api/ps probe
	// and walks the ladder immediately, and agent fail sentinels always
	// count. The cost is a real loaded-but-wedged inference waiting out
	// the grace before recovery — minutes of delay against the false
	// kill's guaranteed destruction of live work.
	if err != nil && !hasSentinels {
		if responsive, loaded := bus.OllamaModelLoaded(d.ollamaURL, d.ollamaModel, 3*time.Second); responsive {
			state, detail := "warming", "model loading"
			if loaded {
				state, detail = "strained", "model loaded, completion queue saturated"
			}
			if d.ollamaWarmingSince == 0 {
				d.ollamaWarmingSince = now
			}
			graceFor := now - d.ollamaWarmingSince
			if graceFor < bus.OllamaWarmupGraceSecs() {
				fmt.Printf("  %s  Ollama %s: %s (%s, %ds) — probe failure not counted\n", ts, state, d.ollamaModel, detail, graceFor)
				bus.LogLifecycle(d.session, "info", "daemon", "ollama-"+state,
					fmt.Sprintf("model %s: %s for %ds", d.ollamaModel, detail, graceFor))
				return
			}
		}
	}

	// Unhealthy
	d.ollamaFailCount++
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	if hasSentinels {
		if errMsg != "" {
			errMsg += "; agent failure sentinels detected"
		} else {
			errMsg = "agent failure sentinels detected"
		}
	}

	fmt.Printf("  %s  Ollama probe failure #%d: %s\n", ts, d.ollamaFailCount, errMsg)
	bus.LogLifecycle(d.session, "warn", "daemon", "ollama-probe-fail",
		fmt.Sprintf("failure #%d: %s", d.ollamaFailCount, errMsg))

	// Second consecutive failure (60s) — send ollama-down alert
	if d.ollamaFailCount == 2 && !d.ollamaWasDown {
		d.ollamaWasDown = true

		// Dedup via lastAlertKey with 600s cooldown
		alertKey := bus.OllamaHealthAlertKey("down")
		if lastTS, ok := d.lastAlertKey[alertKey]; !ok || (now-lastTS) >= 600 {
			d.lastAlertKey[alertKey] = now
			alert := bus.FormatOllamaAlert("down", roles, errMsg)
			msg := bus.NewMessage("daemon", "edit", "event", "ollama-down", alert, "")
			if sendErr := bus.Send(d.session, msg); sendErr != nil {
				fmt.Fprintf(os.Stderr, "  [ollama] failed to send down alert: %v\n", sendErr)
			}
			d.refreshInboxSizes()
		}
	}

	// Third consecutive failure (90s) — attempt restart
	if d.ollamaFailCount == 3 {
		if d.ollamaRestarts >= 3 {
			// Cap reached — periodic alerts only
			alertKey := bus.OllamaHealthAlertKey("down")
			if lastTS, ok := d.lastAlertKey[alertKey]; !ok || (now-lastTS) >= 600 {
				d.lastAlertKey[alertKey] = now
				alert := bus.FormatOllamaAlert("down", roles,
					fmt.Sprintf("Restart cap (3) reached. %s. Manual intervention required.", errMsg))
				msg := bus.NewMessage("daemon", "edit", "event", "ollama-down", alert, "")
				_ = bus.Send(d.session, msg)
				d.refreshInboxSizes()
			}
			return
		}

		fmt.Printf("  %s  Attempting Ollama restart (#%d)...\n", ts, d.ollamaRestarts+1)
		bus.LogLifecycle(d.session, "warn", "daemon", "ollama-restart",
			fmt.Sprintf("attempt %d/3", d.ollamaRestarts+1))
		d.ollamaRestarts++

		// Send restarting alert
		alert := bus.FormatOllamaAlert("restarting", roles,
			fmt.Sprintf("Attempt %d/3 — killing and restarting ollama serve", d.ollamaRestarts))
		msg := bus.NewMessage("daemon", "edit", "event", "ollama-restarting", alert, "")
		_ = bus.Send(d.session, msg)
		d.refreshInboxSizes()

		// Attempt restart with 30s timeout
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		restartErr := bus.RestartOllama(ctx, d.ollamaURL)
		cancel()

		if restartErr != nil {
			fmt.Fprintf(os.Stderr, "  [ollama] restart failed: %v\n", restartErr)
			return
		}

		fmt.Printf("  %s  Ollama restarted successfully, relaunching agents...\n", ts)

		// Relaunch affected agents
		for _, role := range roles {
			if role == "prompt" {
				// Headless (MUX-109) — no pane to send-keys into; bounce the
				// process and let checkPromptAgent relaunch it this cycle.
				_ = bus.StopPromptAgent(d.session)
				d.lastPromptAgentStart = 0
				fmt.Printf("  %s  Restarting headless prompt-agent\n", ts)
				continue
			}
			if restartErr := bus.RestartLocalAgent(d.session, role, func() { bus.TouchKeepaliveDaemon(d.session) }); restartErr != nil {
				fmt.Fprintf(os.Stderr, "  [ollama] failed to restart agent %s: %v\n", role, restartErr)
			} else {
				fmt.Printf("  %s  Relaunched agent: %s\n", ts, role)
				// Clear notified-size so checkIdleAgents re-notifies the
				// new agent about any pending inbox messages.
				bus.ClearNotifiedIDs(d.session, role)
			}
		}

		// Reset fail count to let the next probe cycle detect recovery, and
		// the warming clock with it — the restarted server cold-loads the
		// model again, and a stale warmingSince would burn the fresh load's
		// grace window before it started, reviving the kill loop for exactly
		// the recovery path.
		d.ollamaFailCount = 0
		d.ollamaWarmingSince = 0
	}
}

// touchKeepalive writes the current timestamp to the daemon keepalive file.
// Called at the top of each poll loop iteration so the daemon monitor can
// detect if the daemon process has died or become stuck. It also refreshes
// the Codex hook markers, which would otherwise age out of /tmp (see
// bus.RefreshCodexHooksMarkers).
func (d *Daemon) touchKeepalive() {
	bus.TouchKeepaliveDaemon(d.session)
	bus.RefreshCodexHooksMarkers(d.session)
}

// agentHealthCheckSecs is the liveness sweep interval. The env override
// exists for hermetic tests that compress supervisor time
// (scripts/test-restart-definition.sh walks the full 3-strike restart).
func agentHealthCheckSecs() int64 {
	if v := os.Getenv("MUXCODE_AGENT_HEALTH_CHECK_SECS"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 30
}

// checkAgentHealth probes agent liveness every 30 seconds using a 3-strike
// escalation pattern: log → alert edit → restart (capped at 3 restarts).
// Excludes edit and webhook roles. Respects intentional stop markers.
//
// The sweep is two passes: every role is probed and marked first, then the
// mass-exit check and the held agent-down alerts go out (flushDownAlerts),
// and only then are the dead restarted — so deaths seen in one sweep can fold
// into one mass-agent-exit, and no alert waits behind a slow relaunch.
//
// A role whose last restart was unverified (restartFailed, MUX-008) counts as
// alive only when its pane shows a started agent (agentStarted), not by the
// liveness heuristic: that reads a launch line left unexecuted at the prompt
// as alive, which once recorded agent-recovered for a pane with no agent.
//
// A Claude agent that exited at the folder-trust prompt (untrustedExit) is
// reported once and takes no strike (MUX-261). It is held — not relaunched —
// until Claude records its folder trusted (untrustedTrusted, against one read
// of Claude's state file per sweep, taken only when a role is held), since a
// relaunch before then meets the same prompt; once trusted it joins this
// sweep's restarts as a fresh start, verified and capped like any other, with
// no session restart — edit included, as it has no conversation to resume. It is
// probed ahead of the liveness check, which must not get the chance to read
// the exited pane alive and announce a recovery.
func (d *Daemon) checkAgentHealth() {
	now := time.Now().Unix()
	if now-d.lastAgentHealthCheck < agentHealthCheckSecs() {
		return
	}
	d.lastAgentHealthCheck = now

	ts := time.Now().Format("15:04:05")

	// One tmux call for the whole sweep — read after the time gate above so an
	// inert cycle spawns no process at all.
	windows := d.sessionWindows()
	var restarts []deadAgent
	claudeTrust := sync.OnceValue(d.loadClaudeTrust)

	for _, role := range bus.KnownRoles {
		// Skip excluded roles and spawn roles
		if bus.IsAgentHealthExcluded(d.session, role) || bus.IsSpawnRole(role) {
			continue
		}

		// Hosted roles share their host's pane — the host's own probe covers
		// them. Probing them separately is not just redundant here, it is
		// destructive: RestartLocalAgent resolves PaneTarget by role, so
		// restarting "pr-read" sends C-c into the *commit* window's pane and
		// kills a healthy agent. It also doubles the effective restart budget
		// for that pane, since a hosted role's counters are independent of its
		// host's.
		if bus.WindowForRole(role) != role {
			continue
		}

		// A role with no tmux window in this session was never launched.
		// provider.IsAlive fail-safes to "alive" when it cannot capture a pane,
		// so this is the only signal that can definitively say "not here" —
		// and restarting such a role would target a pane it does not own.
		if !roleHasWindow(windows, role) {
			continue
		}

		if bus.RestartVerificationActive(d.session, role) {
			continue // owned by checkRestartVerifications until its check closes
		}

		if d.pendingStop[role] { // ahead of the stop-marker skip — see retryUnrestrictedStop
			d.retryUnrestrictedStop(role)
			continue
		}

		// Skip intentionally stopped agents
		if bus.IsAgentStopped(d.session, role) {
			continue
		}

		if d.untrustedExit(d.session, role) { // see checkAgentHealth's doc comment
			if d.untrustedTrusted(d.session, role, claudeTrust()) {
				bus.LogLifecycle(d.session, "info", "daemon", "claude-untrusted-relaunch", role+": folder now trusted")
				d.agentWasDown[role] = true
				restarts = append(restarts, deadAgent{role: role, neverStarted: true})
			}
			continue
		}

		alive := d.agentAlive(d.session, role)
		if alive && d.restartFailed[role] {
			alive = d.agentStarted(d.session, role) // see checkAgentHealth's doc comment
		}

		if alive {
			delete(d.restartFailed, role)
			// Recovery detection
			if d.agentWasDown[role] {
				if d.daemonRestarted[role] && !d.verifyRestricted(role) {
					continue
				}
				if !d.definitionApplied(role) {
					continue // alive, but not with its definition — see definitionApplied
				}
				delete(d.daemonRestarted, role)
				fmt.Printf("  %s  Agent %s recovered\n", ts, role)
				bus.LogLifecycle(d.session, "info", "daemon", "agent-recovered", role)
				d.agentWasDown[role] = false
				d.agentFailCounts[role] = 0

				if d.shouldSendEvent("agent-health", role) {
					alert := bus.FormatAgentHealthAlert("recovered", role, "Agent is responsive again")
					msg := bus.NewMessage("daemon", "edit", "event", "agent-recovered", alert, "")
					_ = bus.Send(d.session, msg)
					d.refreshInboxSizes()
				}
			}
			continue
		}

		// Agent appears dead — increment fail count
		d.agentFailCounts[role]++
		count := d.agentFailCounts[role]

		fmt.Printf("  %s  Agent %s health check failure #%d\n", ts, role, count)
		bus.LogLifecycle(d.session, "warn", "daemon", "agent-health-fail",
			fmt.Sprintf("%s failure #%d", role, count))

		hinted := false
		if count < 3 && bus.ResumeFirstSighting() && bus.IsClaudeTUI(bus.ResolveProvider(role)) {
			_, hinted = d.paneResumeID(d.session, role)
		}
		if count == 2 || (hinted && !d.agentWasDown[role]) {
			d.markAgentDown(role, now)
		}
		if count == 3 || hinted {
			restarts = append(restarts, deadAgent{role: role, hinted: hinted})
		}
	}

	var mass *bus.MassExit
	if d.lastExitSightedAt > 0 && now-d.lastExitSightedAt < bus.MassExitWindowSecs() {
		mass = d.checkMassExit(now)
	}
	d.flushDownAlerts(mass)
	for _, r := range restarts {
		d.restartDeadAgent(r, now, ts)
	}
}

// deadAgent is a restart checkAgentHealth's probe pass decided on. neverStarted
// marks an agent proven never to have started (an untrusted exit, MUX-261).
type deadAgent struct {
	role         string
	hinted       bool
	neverStarted bool
}

// flushDownAlerts sends the agent-down alerts markAgentDown held this sweep,
// folding into mass any role it names in this session: the mass-agent-exit
// event stands in for their per-role alerts, so a burst reaches edit as one
// event rather than one per agent (MUX-139 Phase 4). A role the event does not
// name — a non-Claude death, or a straggler after this window's event — keeps
// its own alert.
func (d *Daemon) flushDownAlerts(mass *bus.MassExit) {
	roles := d.downAlerts
	d.downAlerts = nil
	sent := false
	for _, role := range roles {
		if mass != nil && mass.Names(d.session, role) {
			bus.LogLifecycle(d.session, "info", "daemon", "agent-down-folded", role+": reported in mass-agent-exit")
			continue
		}
		alert := bus.FormatAgentHealthAlert("down", role, "Agent pane shows bare shell prompt")
		if err := bus.Send(d.session, bus.NewMessage("daemon", "edit", "event", "agent-down", alert, "")); err != nil {
			fmt.Fprintf(os.Stderr, "  [agent-health] failed to send down alert for %s: %v\n", role, err)
		}
		sent = true
	}
	if sent {
		d.refreshInboxSizes()
	}
}

// markAgentDown is strike 2 (or a first sighting with a resume banner): the
// pane is snapshotted before any relaunch types over its exit message (MUX-136
// Phase 4), and an agent-down alert to edit is queued at most once per 600s
// for flushDownAlerts to send at the end of the probe pass. A Claude
// role's exit is recorded for cross-session mass-exit correlation only on the
// transition into a new down episode: a persistently dead agent is re-marked
// every few sweeps as restartDeadAgent resets its strike count, and recording
// each re-mark would refresh an old outage into a fresh timestamp that an
// unrelated death minutes later falsely correlates with.
func (d *Daemon) markAgentDown(role string, now int64) {
	newEpisode := !d.agentWasDown[role]
	d.agentWasDown[role] = true

	if newEpisode && bus.IsClaudeTUI(bus.ResolveProvider(role)) {
		if err := d.recordAgentExit(d.session, role, now); err != nil {
			bus.LogLifecycle(d.session, "warn", "daemon", "agent-exit-record-failed", role+": "+err.Error())
		} else {
			d.lastExitSightedAt = now
		}
	}

	if dir, err := d.snapshotAgentDown(d.session, role); err == nil {
		bus.LogLifecycle(d.session, "info", "daemon", "agent-down-snapshot", role+": "+dir)
	} else {
		bus.LogLifecycle(d.session, "warn", "daemon", "agent-down-snapshot", role+": "+err.Error())
	}

	alertKey := bus.AgentHealthAlertKey(role, "down")
	if lastTS, ok := d.lastAlertKey[alertKey]; !ok || (now-lastTS) >= 600 {
		d.lastAlertKey[alertKey] = now
		d.downAlerts = append(d.downAlerts, role)
	}
}

// restartDeadAgent is strike 3, or the first sighting of a resumable exit
// banner (hinted — bus.ResumeFirstSighting: the banner is proof of exit, so
// the strikes add nothing). The 3-restart cap holds on both roads, after which
// it alerts every 600s and resets the count so the alert can recur.
//
// A resume-only role (bus.ResumeOnlyRole: edit) with no resumable session is
// left down and alerted rather than relaunched: a fresh edit discards the
// conversation the user was in. That costs no restart attempt. An agent that
// never started (neverStarted) has no conversation to discard, so it is
// relaunched fresh (restartUnstarted) whatever its role — edit included.
//
// A restart that returns an error is logged `agent-restart-failed` with its
// attempt and reason and marks the role restartFailed, so no agent-recovered
// follows it on the liveness heuristic alone (MUX-008). The waits inside the
// restart beat the daemon's keepalive, so a sweep spent verifying restarts is
// never read as a stalled daemon.
func (d *Daemon) restartDeadAgent(dead deadAgent, now int64, ts string) {
	role, hinted := dead.role, dead.hinted
	defer func() { d.agentFailCounts[role] = 0 }()

	if d.agentRestarts[role] >= 3 {
		alertKey := bus.AgentHealthAlertKey(role, "down")
		if lastTS, ok := d.lastAlertKey[alertKey]; !ok || (now-lastTS) >= 600 {
			d.lastAlertKey[alertKey] = now
			alert := bus.FormatAgentHealthAlert("down", role,
				fmt.Sprintf("Restart cap (3) reached. Manual intervention required."))
			msg := bus.NewMessage("daemon", "edit", "event", "agent-down", alert, "")
			_ = bus.Send(d.session, msg)
			d.refreshInboxSizes()
		}
		return
	}

	if !dead.neverStarted && bus.ResumeOnlyRole(role) {
		if !hinted {
			_, hinted = d.paneResumeID(d.session, role)
		}
		if !hinted {
			bus.LogLifecycle(d.session, "warn", "daemon", "agent-resume-unavailable",
				role+": resume-only, no resumable session — left down")
			d.alertResumeUnavailable(role, now)
			return
		}
	}

	d.agentRestarts[role]++
	attempt := d.agentRestarts[role]
	fmt.Printf("  %s  Restarting agent %s (attempt %d/3)...\n", ts, role, attempt)
	bus.LogLifecycle(d.session, "warn", "daemon", "agent-restart",
		fmt.Sprintf("%s attempt %d/3", role, attempt))

	// Deduped with recovery — at most one per 5-min window
	if d.shouldSendEvent("agent-health", role) {
		alert := bus.FormatAgentHealthAlert("restarting", role,
			fmt.Sprintf("Attempt %d/3 — relaunching agent", attempt))
		msg := bus.NewMessage("daemon", "edit", "event", "agent-restarting", alert, "")
		_ = bus.Send(d.session, msg)
		d.refreshInboxSizes()
	}

	restart := d.restartAgent
	if dead.neverStarted {
		restart = d.restartUnstarted
	}
	err := restart(d.session, role, func() { bus.TouchKeepaliveDaemon(d.session) })
	switch {
	case errors.Is(err, bus.ErrResumeUnavailable):
		d.alertResumeUnavailable(role, now)
	case err != nil:
		fmt.Fprintf(os.Stderr, "  [agent-health] failed to restart %s: %v\n", role, err)
		bus.LogLifecycle(d.session, "warn", "daemon", "agent-restart-failed",
			fmt.Sprintf("%s attempt %d/3: %v", role, attempt, err))
		d.restartFailed[role] = true
		if errors.Is(err, bus.ErrRestartUnverified) {
			d.daemonRestarted[role] = true // a late start still passes verifyRestricted
		}
	default:
		fmt.Printf("  %s  Agent %s restarted successfully\n", ts, role)
		delete(d.restartFailed, role)
		d.daemonRestarted[role] = true
		// checkIdleAgents re-notifies the new agent about pending messages.
		bus.ClearNotifiedIDs(d.session, role)
	}
}

// alertResumeUnavailable tells edit, at most once per 600s, that a
// resume-only role was left down for want of a session to resume.
func (d *Daemon) alertResumeUnavailable(role string, now int64) {
	alertKey := bus.AgentHealthAlertKey(role, "resume-unavailable")
	if lastTS, ok := d.lastAlertKey[alertKey]; ok && now-lastTS < 600 {
		return
	}
	d.lastAlertKey[alertKey] = now
	alert := bus.FormatAgentHealthAlert("down", role, fmt.Sprintf(
		"%s is resume-only and its pane offers no resumable session, so it was left down — a fresh launch would discard the conversation. Relaunch it by hand: muxcode resume %s.", role, role))
	_ = bus.Send(d.session, bus.NewMessage("daemon", "edit", "event", "agent-down", alert, ""))
	d.refreshInboxSizes()
}

// defaultRecentAgentExits is the cross-session scan every New daemon starts
// with. It reads every muxcode bus directory on the machine, so the package
// tests swap it (TestMain) for a scan confined to the test's own session.
var defaultRecentAgentExits = bus.RecentAgentExits

// checkMassExit runs on every sweep within one window of this daemon's own
// last Claude agent-down sighting. When the sightings across every visible
// session's exit log name two or more agents inside bus.MassExitWindowSecs,
// edit gets one mass-agent-exit event and a lifecycle row naming the roles
// and sessions — at most one per window, so deaths straggling across sweeps
// never raise a second. It returns the event it raised, or nil: the sweep's
// held agent-down alerts for the roles it names are folded into it
// (flushDownAlerts), while per-role restarts proceed unchanged.
//
// Re-evaluating for a window, not only on the sighting sweep, is what lets a
// session whose deaths were recorded before a peer session's still learn of
// the burst: each daemon raises one event to its own edit, so the 2026-09-02
// three-session exit yields one event per session rather than one per agent.
func (d *Daemon) checkMassExit(now int64) *bus.MassExit {
	window := bus.MassExitWindowSecs()
	if d.lastMassExitAt > 0 && now-d.lastMassExitAt < window {
		return nil
	}
	sightings, err := d.recentAgentExits(d.session, now, window)
	if err != nil {
		bus.LogLifecycle(d.session, "warn", "daemon", "mass-exit-scan-failed", err.Error())
		return nil
	}
	m, ok := bus.DetectMassExit(sightings, window)
	if !ok {
		return nil
	}
	d.lastMassExitAt = now
	fmt.Printf("  %s  Mass agent exit: %s\n", time.Unix(now, 0).Format("15:04:05"), m.Detail())
	bus.LogLifecycle(d.session, "warn", "daemon", "mass-agent-exit", m.Detail())
	_ = bus.Send(d.session, bus.NewMessage("daemon", "edit", "event", "mass-agent-exit", bus.FormatMassExitAlert(m), ""))
	d.refreshInboxSizes()
	return &m
}

// resumedUnrestricted reports whether a role checkAgentHealth relaunched shows
// Claude Code's definition-less resume banner since its last exit. The argv
// probe cannot see this case: the launcher passed --agent/--agents and Claude
// still came back with default tools, the MUX-136 shape the definition-carrying
// resume exists to prevent. A failed capture is an error, never a clean pane.
func (d *Daemon) resumedUnrestricted(role string) (bool, error) {
	content, err := d.capturePane(bus.PaneTarget(d.session, role), definitionBannerLines)
	if err != nil {
		return false, err
	}
	return bus.PaneShowsDefinitionlessAgent(bus.SinceLastAgentExit(content)), nil
}

// verifyRestricted gates the recovery of a role checkAgentHealth relaunched:
// true only on a capture showing no definition-less banner. A failed capture
// defers recovery with the verification still pending, so the next sweep
// retries it — recovering on an unread pane would clear the one check that
// sees this case. An unrestricted pane is refused (refuseUnrestricted).
func (d *Daemon) verifyRestricted(role string) bool {
	unrestricted, err := d.resumedUnrestricted(role)
	if err != nil {
		bus.LogLifecycle(d.session, "warn", "daemon", "agent-resume-verify-deferred", role+": capture failed: "+err.Error())
		return false
	}
	if unrestricted {
		d.refuseUnrestricted(role)
		return false
	}
	return true
}

// refuseUnrestricted stops a relaunched agent running without its definition.
// Stopped, not reloaded: the definition watchdog's reload is a fresh launch,
// which for edit would discard the conversation, and a stop marker keeps
// checkAgentHealth from resuming it straight back. The role stays pendingStop
// until termination is confirmed, so edit is told it was stopped only once it
// has been, and told truthfully when the stop fails.
func (d *Daemon) refuseUnrestricted(role string) {
	delete(d.daemonRestarted, role)
	d.pendingStop[role] = true
	fmt.Printf("  %s  Agent %s came back without its agent definition — stopping it\n", time.Now().Format("15:04:05"), role)
	bus.LogLifecycle(d.session, "error", "daemon", "agent-resume-unrestricted", role)
	if err := d.stopUnrestricted(role); err != nil {
		bus.LogLifecycle(d.session, "error", "daemon", "agent-resume-stop-failed", role+": "+err.Error())
		d.alertUnrestricted(role, fmt.Sprintf(
			"%s was relaunched by the daemon but Claude Code reports its agent definition unavailable — default tools, no role restrictions. Stopping it FAILED (%v): it may still be running unrestricted. The daemon retries the stop every health sweep and will not restart it; if this persists, end it by hand (/exit in its pane, or kill its process).", role, err))
		return
	}
	d.confirmUnrestrictedStopped(role)
}

// retryUnrestrictedStop runs each sweep while a refused role's stop is
// unconfirmed. It is checked before the stop-marker skip because the marker is
// written before the stop that may fail: honouring it would hide an agent
// still running unrestricted from every later sweep. Pending, the role is
// neither recovered nor restarted.
func (d *Daemon) retryUnrestrictedStop(role string) {
	if err := d.stopUnrestricted(role); err != nil {
		bus.LogLifecycle(d.session, "error", "daemon", "agent-resume-stop-failed", role+": retry: "+err.Error())
		return
	}
	d.confirmUnrestrictedStopped(role)
}

// stopUnrestricted ends a refused agent and leaves its stop marker. An agent
// already dead needs only the marker — typing an exit sequence into its shell
// would run it as a command.
func (d *Daemon) stopUnrestricted(role string) error {
	if !d.agentAlive(d.session, role) {
		return bus.MarkAgentStopped(d.session, role)
	}
	return d.stopAgent(d.session, role)
}

func (d *Daemon) confirmUnrestrictedStopped(role string) {
	delete(d.pendingStop, role)
	bus.LogLifecycle(d.session, "info", "daemon", "agent-resume-unrestricted-stopped", role)
	d.alertUnrestricted(role, fmt.Sprintf(
		"%s was relaunched by the daemon but Claude Code reports its agent definition unavailable — default tools, no role restrictions. It has been stopped and will not be auto-restarted. Check the definition (make install), then: muxcode agent-health --start %s.", role, role))
}

func (d *Daemon) alertUnrestricted(role, text string) {
	_ = bus.Send(d.session, bus.NewMessage("daemon", "edit", "event", "agent-resume-unrestricted", text, ""))
	d.refreshInboxSizes()
}

// msgCheckSecs returns how often (in seconds) the daemon scans for messages to
// deliver — idle-agent wake-ups (checkIdleAgents) and tracked-task completions
// (checkTrackedTasks). Lower = snappier delivery, at the cost of more frequent
// tmux pane captures. Configurable via MUXCODE_MSG_CHECK_SECS (default 2, was
// 5). The effective floor is the daemon poll interval (--poll, default 2s);
// to go below that, also lower --poll.
func msgCheckSecs() int64 {
	if v := os.Getenv("MUXCODE_MSG_CHECK_SECS"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 1 {
			return n
		}
	}
	return 2
}

// shouldWakeIdleOrActionable decides whether checkIdleAgents should proceed to
// deliver an agent's unnotified messages. Actionable (request-type) messages
// always warrant a wake-up. Non-actionable (response/event) messages warrant a
// wake-up ONLY when the agent is idle — so an idle agent still receives a
// stranded response (e.g. a completed tracked task whose one-shot Notify() was
// missed) while an active agent is never interrupted for a mere response.
func shouldWakeIdleOrActionable(hasActionable, isIdle bool) bool {
	return hasActionable || isIdle
}

// checkIdleAgents wakes agents that are idle with unread messages.
// Runs every 5 seconds. For each agent that has unread inbox messages
// and is sitting at the idle prompt (not polling or waiting), triggers a
// wake-up via the provider. Hook providers (Claude Code) get "You have new
// messages" via send-keys; non-hook providers (Codex, OpenCode) get the actual
// message content injected via provider.SendWakeUp(). The edit agent is
// included, but its event-type notifications are capped per 5-minute window by
// the notification budget (see editNotifyBudget); request-type messages to edit
// are never throttled.
// pollHealth timing: how often the backstop runs, how stale an un-receipted
// message must be before it counts as a gap, and how long a gap must persist
// before alerting edit that the poll loop / sidecar is likely down.
const (
	pollHealthIntervalSecs = 15
	pollHealthGapSecs      = 45
	pollHealthAlertSecs    = 120
	// pollHealthListenerlessGapSecs applies to self-poll-capable agents that
	// currently have no listener (see Daemon.listenerless). The generous 45s
	// default exists to avoid mistaking a busy agent for a broken one; when we
	// can see there is no consumer at all, that caution is unnecessary and only
	// delays delivery. Still above the 15s poll interval so a message always
	// gets at least one sweep to be consumed normally first.
	pollHealthListenerlessGapSecs = 20
)

// ackDeliveryActive reports whether the receipt-based delivery cutover is active.
// Default is TRUE: receipt-based delivery (per-message receipts + agent self-poll)
// is the default delivery path, replacing pane-scrape wedge inference. Rollback
// valves, in precedence order:
//   - MUXCODE_DELIVERY_ACK_DISABLE (env) — hard kill switch, forces the old
//     pane-scrape path. Read from the daemon's own process, so it needs a daemon
//     restart to change.
//   - MUXCODE_DELIVERY_ACK=off|0|false|no (env) — explicit startup opt-out;
//     =on|1|true|yes pins it on (redundant with the default, kept for symmetry).
//   - runtime OFF marker (`muxcode delivery-ack off`) — instant, restart-free
//     rollback to the old path for a single session.
//
// Absent all of these, the cutover is ON.
func (d *Daemon) ackDeliveryActive() bool {
	return bus.AckDeliveryActive(d.session)
}

// checkPollHealth is the receipt-gap backstop that replaces pane-scrape wedge
// detection under the delivery-ack cutover. For each agent it looks for inbox
// messages carrying no receipt past pollHealthGapSecs — a positive signal the
// agent's self-poll loop (Claude/harness) or verified-inject sidecar
// (OpenCode/Codex) stopped consuming. It re-drives delivery (ForceDeliver for
// self-pollers, SendWakeUp for non-hook TUIs) and alerts edit once the gap
// persists past pollHealthAlertSecs.
//
// Inert unless the cutover is active: with the old machinery in charge, agents
// are not self-polling and a receipt gap is normal, so running this would
// false-alarm.
// sessionWindows returns the session's tmux window names, or nil if the list
// could not be read. Callers pass the result to roleHasWindow; fetch it once
// per sweep so a multi-role pass costs a single tmux call.
func (d *Daemon) sessionWindows() []string {
	names, err := d.windowNames(d.session)
	if err != nil {
		return nil
	}
	return names
}

// roleHasWindow reports whether role has a tmux window among names. A nil
// names slice means the window list could not be read: a tmux failure is
// session-wide rather than role-specific, so that is treated as indeterminate
// (true) rather than mass-suppressing every role at once.
func roleHasWindow(names []string, role string) bool {
	if names == nil {
		return true
	}
	return bus.RoleHasWindow(names, role)
}

// checkPollHealth is the delivery-ack receipt-gap backstop — the
// positive-signal replacement for pane-scrape wedge detection. A growing
// receipt gap (actionable inbox messages with no receipt past a
// threshold) means the agent's self-poll or delivery sidecar stopped
// consuming; the backstop re-drives delivery once per gap episode, then
// alerts edit if the gap persists. Inert unless the receipt-based cutover
// is active, and gated to live roles that have a window in this session.
//
// Every provider recovers through ForceDeliver with force: it refuses a
// mid-turn pane (MUX-171) and bypasses the in-flight task skip. Listenerless
// TUIs used an unforced SendWakeUp here — the same call that had just
// refused — so a stale in-flight task was refused every poll until the 600s
// task timeout (MUX-192). A skipped re-drive (busy pane, ErrInjectionSkipped)
// does not count as attempted, so later polls retry (MUX-105), but its
// delivery-gap-skip row is written once per episode, not per poll.
//
// Only a LIVE agent with genuinely stuck work is backstopped, mirroring the
// checkInboxes delivery gate; a skipped role has its gap state reset so a
// later real gap starts clean:
//   - roleHasWindow: a role with no window in this session can never consume,
//     so every message to it ages into a gap no recovery can clear. agentAlive
//     cannot stand in — provider.IsAlive fail-safes to "alive" without a pane.
//   - agentAlive: an agent crashed to a shell is checkAgentHealth's to restart.
//   - HasActionableMessages / HasOwedReply: informational growth (CCs, events)
//     is not a delivery failure; an un-consumed request, or a reply the role is
//     waiting on, past the threshold is.
//
// A live agent that simply hasn't consumed yet is covered by the recover-once
// guard.
func (d *Daemon) checkPollHealth() {
	if !d.ackDeliveryActive() {
		return
	}
	now := time.Now().Unix()
	if now-d.lastPollHealthCheck < pollHealthIntervalSecs {
		return
	}
	d.lastPollHealthCheck = now

	// One tmux call for the whole sweep — read after the gates above so an
	// inert cycle spawns no process at all.
	windows := d.sessionWindows()

	for _, role := range d.pollHealthRoles() {
		// Hosted roles share their host's pane/inbox — the host covers them.
		if bus.WindowForRole(role) != role {
			continue
		}
		// Skip agents mid-reload (intentionally down) and permission-blocked ones.
		if bus.IsReloading(d.session, role) || d.permBlocked[role] {
			continue
		}

		// Live agent with a stuck request or owed reply only — see doc comment.
		if !roleHasWindow(windows, role) || !d.agentAlive(d.session, role) ||
			(!bus.HasActionableMessages(d.session, role) && !bus.HasOwedReply(d.session, role)) {
			d.pollGapSince[role] = 0
			d.pollGapAlerted[role] = false
			d.pollGapRecovered[role] = false
			d.pollGapSkipLogged[role] = false
			continue
		}

		// A self-poll-capable agent with no listener at all has nothing pulling
		// its inbox right now, so waiting the full threshold just adds latency
		// to a gap we can already explain. Recovery is identical (ForceDeliver
		// below); only the patience differs.
		gapThreshold := pollHealthGapSecs * time.Second
		if d.listenerless(role) {
			gapThreshold = pollHealthListenerlessGapSecs * time.Second
		}

		gap := bus.ReceiptGap(d.session, role, gapThreshold)
		if len(gap) == 0 {
			d.pollGapSince[role] = 0
			d.pollGapAlerted[role] = false
			d.pollGapRecovered[role] = false
			d.pollGapSkipLogged[role] = false
			continue
		}
		if d.pollGapSince[role] == 0 {
			d.pollGapSince[role] = now
		}

		// One re-drive per gap episode; a receipt clears the gap and re-arms it.
		if !d.pollGapRecovered[role] {
			d.pollGapRecovered[role] = true
			res, err := d.forceDeliver(d.session, role, true)
			skipped := res.Skipped != "" && res.Delivered == 0
			if err != nil && errors.Is(err, bus.ErrInjectionSkipped) {
				skipped = true
			} else if err != nil {
				bus.LogLifecycle(d.session, "warn", "daemon", "delivery-gap",
					fmt.Sprintf("%s: force-deliver failed during receipt-gap recovery: %v", role, err))
			}
			if skipped {
				d.pollGapRecovered[role] = false
				if !d.pollGapSkipLogged[role] {
					d.pollGapSkipLogged[role] = true
					reason := res.Skipped
					if err != nil {
						reason = err.Error()
					}
					bus.LogLifecycle(d.session, "warn", "daemon", "delivery-gap-skip",
						fmt.Sprintf("%s: recovery skipped, will retry: %s", role, reason))
				}
			}
		}

		// Alert edit once if the gap persists well past recovery attempts.
		if now-d.pollGapSince[role] >= pollHealthAlertSecs && !d.pollGapAlerted[role] {
			d.pollGapAlerted[role] = true
			bus.LogLifecycle(d.session, "warn", "daemon", "delivery-gap",
				fmt.Sprintf("%s: %d un-receipted msg(s) for %ds — poll/sidecar may be down",
					role, len(gap), now-d.pollGapSince[role]))
			msg := bus.NewMessage("daemon", "edit", "event", "delivery-gap",
				fmt.Sprintf("%s has %d un-receipted message(s) for %ds — self-poll or delivery sidecar may be down",
					role, len(gap), now-d.pollGapSince[role]), "")
			_ = bus.SendNoCC(d.session, msg)
		}
	}
}

// pollHealthRoles is KnownRoles plus the session's running spawn workers. A
// graph worker is a Claude agent with no listener; a reply it is owed strands
// like any fixed role's, and before this it was outside the sweep entirely.
func (d *Daemon) pollHealthRoles() []string {
	roles := append([]string(nil), bus.KnownRoles...)
	entries, err := bus.ReadSpawnEntries(d.session)
	if err != nil {
		return roles
	}
	for _, e := range entries {
		if e.Status == "running" && e.SpawnRole != "" {
			roles = append(roles, e.SpawnRole)
		}
	}
	return roles
}

// listenerless reports whether a self-poll-capable agent currently has no
// listener waiting on its inbox.
//
// Under the cutover a hook agent's inbox is normally read by the agent itself
// each time its `muxcode inbox --poll --loop` returns, and the receipt-gap
// backstop only needs to
// notice the rare case where that has broken. But there is a routine window
// where no listener exists at all: the runtime reclaims the listener's
// background task while the session is quiet, and the Stop hook relaunches one
// only on the agent's next turn. A message arriving inside that window has
// nothing pulling it, so it waits for the full gap threshold.
//
// Reported so checkPollHealth can shorten its threshold for exactly those roles
// rather than making every role twitchy. Recovery still runs through
// ForceDeliver, so this never resurrects pane-scrape delivery.
//
// Non-hook TUIs (OpenCode, Codex) are excluded: they can never run a listener,
// so "no listener" is their steady state, not a gap — treating it as one is what
// produced the delivery-gap false positives already on record. The local harness
// consumes in-process and is likewise excluded.
func (d *Daemon) listenerless(role string) bool {
	if !bus.ResolveProvider(role).SelfPollsInbox() {
		return false
	}
	if bus.IsHarnessActive(d.session, role) {
		return false
	}
	return !bus.IsPolling(d.session, role) && !bus.IsWaiting(d.session, role)
}

func (d *Daemon) checkIdleAgents() {
	// Delivery-ack cutover: when receipt-based delivery is active, agents pull
	// their own inboxes (Claude self-poll, harness in-process) and non-hook TUIs
	// are served by checkInboxes->Notify plus the checkPollHealth backstop. The
	// pane-scrape idle-delivery machinery below is bypassed. Default (cutover off)
	// keeps it as the delivery path.
	//
	if d.ackDeliveryActive() {
		return
	}
	now := time.Now().Unix()
	if now-d.lastIdleCheck < msgCheckSecs() {
		return
	}
	d.lastIdleCheck = now

	for _, role := range bus.KnownRoles {
		// Skip hosted roles — they share a pane with their host
		if bus.WindowForRole(role) != role {
			continue
		}
		// Skip roles being reloaded — agent is intentionally down during
		// the stop→reconfigure→relaunch cycle
		if bus.IsReloading(d.session, role) {
			continue
		}

		// Skip roles the permission-block watchdog has suppressed. The agent is
		// wedged at a rejected permission prompt it cannot satisfy autonomously;
		// re-waking it just restarts the loop. checkStuckPermissions lifts this
		// the moment the block signature clears (recovery / user intervention).
		if d.permBlocked[role] {
			continue
		}

		// Detect idle transitions: when an agent goes from not-idle to idle
		// (e.g. after restart, hot reload, or startup), clear stale notification
		// markers and deliver any pending messages as a combined notification.
		//
		// Guard: skip if the notified IDs marker was updated within the last 10s.
		// A send-keys injection causes a brief active→idle transition as the TUI
		// processes the injected text. Without this guard, the idle transition
		// clears the notified IDs and re-delivers the same messages, creating a
		// notification storm (inject → echo → idle → clear → re-inject → ...).
		isIdle := bus.IsAgentIdle(d.session, role)
		wasIdle := d.lastIdleState[role]
		// Reset safety-net retry counter when agent becomes active (processing messages)
		if !isIdle && wasIdle {
			d.safetyNetRetries[role] = 0
		}
		// Reset edit notification budget when edit becomes idle (finished processing)
		if isIdle && !wasIdle && role == "edit" {
			d.resetEditBudget()
		}
		if isIdle && !wasIdle {
			recentlyNotified := bus.IsNotifiedRecently(d.session, role, 10*time.Second)
			if !recentlyNotified {
				// Do NOT clear notified IDs here. Clearing on every active→idle
				// transition re-marks already-delivered-but-unconsumed messages
				// as "new" and re-delivers them on each idle cycle — a
				// re-notification loop for any agent doing many sequential
				// operations (the same handful of build/test/review results and
				// stale notifies re-surfacing endlessly). Restart, reload, and
				// mode-switch clear notified IDs at their own events, and the
				// stale-marker safety-net below handles dropped injections, so
				// clearing here is both redundant and the loop's root cause.
				// UnnotifiedMessages already returns only genuinely-new messages.
				d.lastNonHookWake[role] = 0 // reset non-hook cooldown too
				ts := time.Now().Format("15:04:05")
				fmt.Printf("  %s  Agent %s became idle — delivering newly-arrived messages\n", ts, role)
				bus.LogLifecycle(d.session, "info", "daemon", "idle-transition", role)

				// Deliver combined notification for any accumulated messages.
				// This is the primary deferred delivery mechanism — messages that
				// arrived while the agent was busy are combined into a single
				// notification the moment the agent becomes idle.
				//
				// Hold if the user is mid-typing — injecting would corrupt input.
				// If the window isn't focused, any pending input is stale agent
				// output — clear it with C-u and proceed.
				unnotified := bus.UnnotifiedMessages(d.session, role)
				hasPending := bus.HasPendingInput(d.session, role)
				if hasPending && !bus.IsWindowFocused(d.session, role) {
					target := bus.PaneTarget(d.session, role)
					if err := bus.TmuxClearInput(target); err == nil {
						hasPending = false
						time.Sleep(100 * time.Millisecond)
					}
				}
				if len(unnotified) > 0 && !hasPending {
					provider := bus.ResolveProvider(role)
					text := bus.BuildCombinedNotification(unnotified)
					ids := make([]string, 0, len(unnotified))
					for _, m := range unnotified {
						ids = append(ids, m.ID)
					}
					bus.AddNotifiedIDs(d.session, role, ids)
					_ = bus.SendWakeUpWithText(d.session, role, provider, text, false)
					fmt.Printf("  %s  Delivered combined notification to %s (%d messages)\n", ts, role, len(unnotified))
					bus.LogLifecycle(d.session, "info", "daemon", "idle-combined-wake",
						fmt.Sprintf("%s: %d messages", role, len(unnotified)))
				}
			}
		}
		d.lastIdleState[role] = isIdle

		// Skip if no unnotified messages (content-aware, not size-based).
		unnotified := bus.UnnotifiedMessages(d.session, role)
		if len(unnotified) == 0 {
			// Inbox drained (nothing unnotified) — the churn episode resolved, so
			// reset the force-wake budget and lift any suppression. Without this
			// the reset in the idle branch below is unreachable when the inbox is
			// empty, so a suppressed role would stay permanently undeliverable.
			d.resetChurnGuard(role)
			// Safety net: if the agent has actionable messages but all are
			// marked as notified with a stale marker (>15s), a previous
			// send-keys injection was likely dropped by the TUI. Clear the
			// notified IDs so the next cycle retries delivery. Without this,
			// the agent stays stuck at ❯ until idle-task-rescue fires a
			// no-answer notice 30s later.
			//
			// Not gated on isIdle alone: a dropped-Enter injection leaves its
			// text PARKED at the prompt, and long parked text wraps past
			// IsIdle's 8-line capture — the agent reads as "active" while the
			// watchdog branch is also unreachable (it requires unnotified>0).
			// A wider capture showing ❯ proves the agent is deliverable; clear
			// the parked text so the retried injection lands clean.
			//
			// Capped at 3 retries to prevent notification storms when the agent
			// looks idle but can't process input (e.g. during Claude Code's
			// Ideating/Thinking phase where ❯ is visible but the LLM is working).
			//
			// The retry budget REFILLS after safetyNetRetryWindowSecs. It must not
			// be permanently exhaustible: the only other reset is the active
			// transition above, which requires the agent to PROCESS a message — the
			// very thing a failed delivery prevents. An agent whose injections all
			// dropped would burn its 3 retries, never go active, never refill, and
			// sit idle with an actionable message forever, deliverable only by hand
			// via `muxcode deliver <role> --force`. Refilling on a timer preserves
			// the storm cap (3 attempts per window) while letting a stuck agent
			// self-heal once the TUI is ready to accept input again.
			if bus.HasActionableMessages(d.session, role) &&
				!bus.IsNotifiedRecently(d.session, role, 15*time.Second) &&
				d.safetyNetBudgetAvailable(role, now) {
				deliverable := isIdle
				if !deliverable {
					if bus.ClearParkedInput(d.session, role) {
						deliverable = true
						ts := time.Now().Format("15:04:05")
						fmt.Printf("  %s  Safety net: cleared parked input on %s (notified-but-unconsumed) — retrying delivery\n", ts, role)
						bus.LogLifecycle(d.session, "info", "daemon", "parked-input-cleared", role)
					}
				}
				if deliverable {
					bus.ClearNotifiedIDs(d.session, role)
					d.spendSafetyNetRetry(role, now)
				}
			}
			continue
		}
		// Request-type messages always justify a wake-up. Response/event
		// messages do NOT justify interrupting an ACTIVE agent — but an IDLE
		// agent must still receive them. A completed tracked task fires only a
		// single Notify(); if that wake-up is missed (parked input, dropped
		// send-keys), nothing re-delivers a response/event and it strands in
		// the idle inbox forever. Delivering to idle agents (and marking them
		// notified) closes that gap and self-retries until the wake-up lands.
		hasActionable := false
		for _, m := range unnotified {
			// Only requests whose primary destination is this role justify a
			// forced wake-up. Auto-CC'd requests addressed to another agent
			// (e.g. test→review copied into edit's inbox with To="review") are
			// informational — treating them as actionable re-woke edit endlessly
			// for work it can never complete. WindowForRole mirrors delivery
			// routing so genuine and hosted requests still count.
			if m.Type == "request" && bus.WindowForRole(m.To) == role {
				hasActionable = true
				break
			}
		}
		if !shouldWakeIdleOrActionable(hasActionable, isIdle) {
			continue
		}
		// Skip if agent is polling or waiting (already watching inbox)
		if bus.IsPolling(d.session, role) || bus.IsWaiting(d.session, role) {
			continue
		}
		// Skip harness panes — they poll inbox directly
		if bus.IsHarnessActive(d.session, role) {
			continue
		}
		// No self-poll listener (OpenCode, Codex, local LLM): the provider's own
		// SendWakeUp decides what to inject; IsIdle is false for them anyway.
		provider := bus.ResolveProvider(role)
		if !provider.SelfPollsInbox() {
			// Best-effort: send wake-up with combined text.
			// Cooldown: once per 60s per role to avoid spam.
			if now-d.lastNonHookWake[role] >= 60 {
				d.lastNonHookWake[role] = now
				_ = provider.SendWakeUp(d.session, role, false)
			}
			continue
		}
		// Only wake idle agents (at ❯ prompt) — don't interrupt active ones.
		// The idle transition above handles deferred delivery when the agent
		// finishes its current work.
		if !isIdle {
			// Watchdog: track how long messages have been pending while the
			// agent appears "active". If >30s, IsAgentIdle may be wrong
			// (e.g. ❯ scrolled beyond the 8-line capture window after hot
			// reload). Do a wider capture to check and deliver if found.
			if _, seen := d.activeUnnotifiedSeen[role]; !seen {
				d.activeUnnotifiedSeen[role] = now
			}
			if now-d.activeUnnotifiedSeen[role] >= watchdogActiveSecs {
				// Churn cap: once we've force-delivered this role churnForceWakeCap
				// times without it draining, stop. Re-injecting every poll burns a
				// full agent turn each time. Back off until the agent genuinely
				// idles or the inbox drains (reset below).
				if d.churnSuppressed[role] {
					continue
				}
				// Gate on PaneShowsRecoverableIdle, NOT PaneHasIdlePrompt: the ❯
				// composer renders even mid-turn, so PaneHasIdlePrompt is true for a
				// genuinely-working agent — force-delivering there interrupts live
				// work and burns a turn (the churn this cap was papering over).
				// PaneShowsRecoverableIdle is true only for a finished-at-prompt
				// agent (❯ present AND not thinking), which is exactly the
				// "active-with-stale-messages" wedge that stranded the message.
				target := bus.PaneTarget(d.session, role)
				content, err := bus.TmuxCapturePaneLines(target, 200)
				if err != nil || !bus.PaneShowsRecoverableIdle(content) {
					// Genuinely working (or capture failed) — nothing at rest to
					// deliver to. Leave the timer past-threshold so the next 5s poll
					// re-checks cheaply once the agent finishes.
					continue
				}
				ts := time.Now().Format("15:04:05")
				if d.forceWakeCount[role] >= churnForceWakeCap {
					// Recoverable-idle yet still not draining after several
					// force-deliveries — a genuinely stuck agent. Suppress to stop
					// the churn and alert edit once (deduped) for human eyes.
					d.churnSuppressed[role] = true
					fmt.Printf("  %s  Churn guard: %s force-delivered %d× without draining — suppressing until idle\n",
						ts, role, d.forceWakeCount[role])
					bus.LogLifecycle(d.session, "warn", "daemon", "churn-suppress",
						fmt.Sprintf("%s: %d force-deliveries, suppressing", role, d.forceWakeCount[role]))
					alert := bus.NewMessage("daemon", "edit", "event", "churn-suppressed",
						fmt.Sprintf("%s force-delivered %d× without draining its inbox — delivery suppressed until it idles. If stuck: muxcode deliver %s --force",
							role, d.forceWakeCount[role], role), "")
					_, _ = bus.SendIfNotDuplicate(d.session, alert)
					d.refreshInboxSizes()
					continue
				}
				// Robust delivery: ForceDeliver runs the hardened text→delay→Enter→
				// verify path, clears stale parked input in an unfocused pane, and
				// rolls back its notified markers if the injection fails — the same
				// escape hatch `muxcode deliver --force` uses, now fired automatically
				// so no human has to notice the wedge and run it by hand.
				d.forceWakeCount[role]++
				fmt.Printf("  %s  Watchdog: %s idle-at-prompt but read active — force-delivering (%d/%d)\n",
					ts, role, d.forceWakeCount[role], churnForceWakeCap)
				bus.LogLifecycle(d.session, "info", "daemon", "watchdog-force-deliver", role)
				if res, derr := bus.ForceDeliver(d.session, role, true); derr == nil && res.Delivered > 0 {
					delete(d.activeUnnotifiedSeen, role)
				}
				continue
			}
			continue
		}
		// Agent is idle — clear watchdog + churn-guard state for the episode.
		delete(d.activeUnnotifiedSeen, role)
		d.resetChurnGuard(role)

		// Hold if the user is mid-typing at the prompt — injecting via
		// send-keys would corrupt their input. If the window isn't focused,
		// any pending input is stale agent output — clear it with C-u and
		// proceed with delivery.
		if bus.HasPendingInput(d.session, role) {
			if bus.IsWindowFocused(d.session, role) {
				continue // user is typing — hold for next cycle
			}
			// Stale input in unfocused window — clear it
			target := bus.PaneTarget(d.session, role)
			if err := bus.TmuxClearInput(target); err != nil {
				continue // can't clear — hold for next cycle
			}
			time.Sleep(100 * time.Millisecond)
		}

		// Agent is already idle with unnotified messages — deliver combined
		// notification immediately.
		ts := time.Now().Format("15:04:05")
		text := bus.BuildCombinedNotification(unnotified)
		ids := make([]string, 0, len(unnotified))
		for _, m := range unnotified {
			ids = append(ids, m.ID)
		}
		bus.AddNotifiedIDs(d.session, role, ids)
		// Distinguish a "stranded response/event" delivery (no actionable
		// request — delivered solely because the agent is idle) from a normal
		// request wake, so it can be observed/monitored. This is the path that
		// rescues a response orphaned by a missed one-shot tracked-task Notify.
		event := "idle-wake"
		if !hasActionable {
			event = "idle-response-wake"
		}
		fmt.Printf("  %s  Waking idle agent %s (%d unnotified messages, %s)\n", ts, role, len(unnotified), event)
		bus.LogLifecycle(d.session, "info", "daemon", event, role)
		_ = bus.SendWakeUpWithText(d.session, role, provider, text, false)
	}
}

// parkedResubmitMax is the number of fast Enter-resubmit attempts the
// parked-input watchdog makes before escalating to clear + re-deliver.
const parkedResubmitMax = 2

// checkParkedInput is the fast, default recovery for a dropped wake-up: when the
// daemon injected a notification but the Enter was eaten by a TUI redraw or an
// overlay (the "How is Claude doing this session?" survey, an autocomplete
// popup), the text parks unsent in the composer and the agent never processes
// it. Rather than wait for the slow 30s checkPaneSweep, this runs on the fast
// poll cycle and re-sends Enter to submit the parked text immediately.
//
// Scope is deliberately narrow so it only ever acts on a genuine dropped
// wake-up, never on live work or user input:
//   - hook providers (Claude Code) only — OpenCode/Codex manage their own input
//   - the agent must be at an idle prompt with text parked in the composer
//   - there must be actionable messages waiting (so the parked text is a
//     notification to submit, not unrelated residue — that stays with the sweep)
//   - never when the window is focused in an attached client (user may be typing)
//
// After parkedResubmitMax resubmits that don't take (overlay keeps eating the
// Enter), it escalates: clear the composer and clear notified IDs so the next
// checkIdleAgents cycle re-delivers the message fresh.
func (d *Daemon) checkParkedInput() {
	// Delivery-ack cutover: parked-input recovery is a pane-scrape delivery
	// mechanism. Under the receipt model Claude self-polls (no send-keys to drop)
	// and non-hook injection recovers its own Enter in confirmInjectionAndConsume,
	// so this is bypassed. Default (cutover off) keeps it.
	if d.ackDeliveryActive() {
		return
	}
	now := time.Now().Unix()
	if now-d.lastParkedCheck < msgCheckSecs() {
		return
	}
	d.lastParkedCheck = now

	for _, role := range bus.KnownRoles {
		// Own pane only; skip panes mid-reload or running the local harness.
		if bus.WindowForRole(role) != role {
			continue
		}
		if bus.IsReloading(d.session, role) || bus.IsHarnessActive(d.session, role) {
			continue
		}
		// Claude Code only — OpenCode/Codex TUIs manage their own input.
		if !bus.IsClaudeTUI(bus.ResolveProvider(role)) {
			continue
		}
		// Only act when there are messages to process; otherwise any parked text
		// is unrelated residue owned by the slower checkPaneSweep.
		if !bus.HasActionableMessages(d.session, role) {
			delete(d.parkedResubmits, role)
			continue
		}

		target := bus.PaneTarget(d.session, role)
		content, err := bus.TmuxCapturePaneLines(target, 200)
		if err != nil {
			continue
		}
		// Must be at an idle prompt with text parked in the composer — and NOT
		// mid-turn. PaneHasIdlePrompt alone is true WHILE Claude works (❯ renders
		// in the input box at all times), and the resubmit path below sends
		// Escape, which INTERRUPTS a running turn. Gating on the prompt alone
		// Escape-looped healthy agents every ~2s:
		//
		//	⏺ Starting up — checking my inbox for pending messages.
		//	  ⎿  Interrupted · What should Claude do instead?
		//
		// killing the very turn the wake-up had just started, forever.
		if !bus.PaneShowsRecoverableIdle(content) {
			delete(d.parkedResubmits, role)
			continue
		}
		parked := bus.ParkedInputText(content)
		if parked == "" {
			delete(d.parkedResubmits, role)
			continue
		}
		// Never touch input while the user is viewing/typing in this window —
		// UNLESS the parked text is provably our own wake-up. Focus cannot see
		// authorship: it asks "might a human be here?", never "did a human write
		// this?". Our own dropped-Enter residue will never be submitted by the
		// user because they did not write it, so holding for their Enter holds
		// forever. That is the focused-pane wedge, and it is why an editor's
		// delegation silently stalls with the payload sitting in the target's
		// composer. Text we cannot prove is ours is still left strictly alone.
		if bus.IsWindowFocused(d.session, role) && !bus.IsOwnWakeUpText(parked) {
			continue
		}

		if d.parkedResubmits[role] < parkedResubmitMax {
			if err := bus.ResubmitParkedWakeUp(d.session, role); err != nil {
				continue // refused (MUX-262): the pane is no longer an agent; nothing was submitted
			}
			d.parkedResubmits[role]++
			ts := time.Now().Format("15:04:05")
			fmt.Printf("  %s  Parked-input watchdog: resubmitting dropped wake-up on %s (attempt %d/%d)\n",
				ts, role, d.parkedResubmits[role], parkedResubmitMax)
			bus.LogLifecycle(d.session, "info", "daemon", "parked-resubmit",
				fmt.Sprintf("%s resubmit %d/%d", role, d.parkedResubmits[role], parkedResubmitMax))
			continue
		}

		// Resubmit didn't take — clear the composer and re-deliver fresh on the
		// next checkIdleAgents cycle.
		if err := bus.TmuxClearInput(target); err != nil {
			continue
		}
		bus.ClearNotifiedIDs(d.session, role)
		delete(d.parkedResubmits, role)
		ts := time.Now().Format("15:04:05")
		preview := parked
		if len(preview) > 60 {
			preview = preview[:60] + "..."
		}
		fmt.Printf("  %s  Parked-input watchdog: resubmit failed on %s — cleared + re-delivering (%q)\n",
			ts, role, preview)
		bus.LogLifecycle(d.session, "warn", "daemon", "parked-escalate-clear",
			fmt.Sprintf("%s: %s", role, preview))
	}
}

// checkPaneSweep proactively inspects every agent pane via a wide tmux
// capture-pane and self-heals stale parked input — the residue of a
// dropped-Enter injection or an abandoned manual prompt. Parked text is the
// root of the delegation-wedge family: it blocks the next injection from
// landing clean, and long text wraps past IsIdle's 8-line window so the agent
// reads as "active" and every reactive delivery path holds. The sweep runs
// unconditionally — it does not require pending messages — so panes are clean
// BEFORE the next delegation arrives.
//
// Runs every 30 seconds. Two-sighting rule: the same parked text must be
// observed in two consecutive sweeps before clearing — a single sighting may
// be an in-flight injection caught between its text write and Enter keystroke,
// or a notification the agent is about to process.
//
// Never clears under a user's cursor: skipped when the window is focused in an
// attached client. Detached sessions are always fair game (nobody is typing).
func (d *Daemon) checkPaneSweep() {
	// Delivery-ack cutover: the pane sweep is pane-scrape delivery (dropped-Enter
	// resubmit across panes). Bypassed under the receipt model; default keeps it.
	if d.ackDeliveryActive() {
		return
	}
	now := time.Now().Unix()
	if now-d.lastPaneSweep < 30 {
		return
	}
	d.lastPaneSweep = now

	for _, role := range bus.KnownRoles {
		// Skip hosted roles — they share a pane with their host
		if bus.WindowForRole(role) != role {
			continue
		}
		if bus.IsReloading(d.session, role) {
			continue
		}
		// Claude Code only — OpenCode/Codex TUIs manage their own input and
		// have different prompt semantics.
		provider := bus.ResolveProvider(role)
		if !bus.IsClaudeTUI(provider) {
			continue
		}
		if bus.IsHarnessActive(d.session, role) {
			continue
		}
		// The fast checkParkedInput owns roles with actionable messages — it
		// resubmits the dropped wake-up immediately. This sweep only clears
		// unrelated stale residue, so skip roles that have messages waiting.
		if bus.HasActionableMessages(d.session, role) {
			delete(d.parkedSeen, role)
			continue
		}

		target := bus.PaneTarget(d.session, role)
		content, err := bus.TmuxCapturePaneLines(target, 200)
		if err != nil {
			delete(d.parkedSeen, role)
			continue
		}
		parked := ""
		if bus.PaneHasIdlePrompt(content) {
			parked = bus.ParkedInputText(content)
		}
		if parked == "" {
			delete(d.parkedSeen, role)
			continue
		}

		// First sighting of this exact text — remember it and wait one sweep.
		if d.parkedSeen[role] != parked {
			d.parkedSeen[role] = parked
			continue
		}

		// Same text parked across two consecutive sweeps — stale residue.
		if bus.IsWindowFocused(d.session, role) {
			continue // user is viewing this window — never clear under them
		}
		if err := bus.TmuxClearInput(target); err != nil {
			continue
		}
		delete(d.parkedSeen, role)

		ts := time.Now().Format("15:04:05")
		preview := parked
		if len(preview) > 60 {
			preview = preview[:60] + "..."
		}
		fmt.Printf("  %s  Pane sweep: cleared stale parked input on %s (%q)\n", ts, role, preview)
		bus.LogLifecycle(d.session, "info", "daemon", "pane-sweep-clear",
			fmt.Sprintf("%s: %s", role, preview))

		// With the prompt clean, force pending messages through: clearing the
		// notified markers lets the next checkIdleAgents cycle re-deliver.
		if bus.HasActionableMessages(d.session, role) {
			bus.ClearNotifiedIDs(d.session, role)
		}
	}
}

// checkTrackedTasks auto-completes in-flight tasks whose delivery status has
// reached "responded". This handles --track sends where no --wait polling loop
// is running to call CompleteTask. Also logs the response to console history
// so left-pane views update for non-hook providers.
//
// Timed-out tasks are scanned too: when a response arrives AFTER the sender's
// --wait gave up (TimeoutTask already fired), the reply sits in the sender's
// inbox as a non-actionable response-type message — checkIdleAgents never wakes
// for response-only inboxes, so without this rescue the sender idles forever
// and the user has to prompt for status manually.
//
// An in-flight task answered under another request id for the same
// (from, to, action) — bus.TaskAnsweredElsewhere — is marked responded (which
// drains its request from the recipient's inbox, so the answered work is never
// dispatched again) and completed with that response, logged
// task-answered-elsewhere, rather than left in flight to the timeout (MUX-192).
// The sender already holds the reply, so no wake.
//
// Runs every 5 seconds. Skips tasks where --wait is active for the sender
// (IsWaiting), since --wait handles its own completion.
func (d *Daemon) checkTrackedTasks() {
	now := time.Now().Unix()
	if now-d.lastTrackedTaskCheck < msgCheckSecs() {
		return
	}
	d.lastTrackedTaskCheck = now

	tasks, err := bus.ListTasks(d.session, bus.TaskInFlight)
	if err != nil {
		return
	}
	// Late responses: tasks --wait already marked timed-out can still get a
	// reply. Their delivery status flips to "responded" when it lands.
	if timedOut, toErr := bus.ListTasks(d.session, bus.TaskTimedOut); toErr == nil {
		tasks = append(tasks, timedOut...)
	}
	if len(tasks) == 0 {
		return
	}

	for _, task := range tasks {
		// Skip if the sender has an active --wait (it handles its own completion)
		if bus.IsWaiting(d.session, task.From) {
			continue
		}

		// Check delivery status — if "responded", the target agent already
		// sent a reply and MarkResponded fired. Complete the task.
		ds, err := bus.ReadDeliveryStatus(d.session, task.ID)
		if err != nil || ds.Status != bus.StatusResponded {
			if task.Status == bus.TaskInFlight {
				if respID, ok := bus.TaskAnsweredElsewhere(d.session, task); ok {
					bus.MarkResponded(d.session, task.ID, respID)
					bus.CompleteTask(d.session, task.ID, respID)
					bus.LogLifecycle(d.session, "info", "daemon", "task-answered-elsewhere",
						fmt.Sprintf("%s→%s:%s task %s completed by response %s", task.From, task.To, task.Action, task.ID, respID))
					continue
				}
			}
			// Not responded. Time out tasks stuck in-flight past their timeout
			// (delivered while the agent was busy, then never acted on) so they
			// stop blocking new requests via the in-flight dedup suppression.
			if task.Status == bus.TaskInFlight && bus.TaskExpired(task, now) {
				waitingOn := ""
				if work, _ := liveWorkFn(d.session, task.To); work != "" {
					waitingOn = " — " + task.To + " was still waiting on its live background work: " + work
				}
				bus.TimeoutTask(d.session, task.ID)
				ts := time.Now().Format("15:04:05")
				fmt.Printf("  %s  Tracked task %s→%s:%s timed out (no response within %ds) — unblocking new requests%s\n",
					ts, task.From, task.To, task.Action, task.Timeout, waitingOn)
				bus.LogLifecycle(d.session, "warn", "daemon", "task-timeout",
					fmt.Sprintf("%s→%s:%s expired in-flight%s", task.From, task.To, task.Action, waitingOn))
			}
			continue
		}

		late := task.Status == bus.TaskTimedOut
		bus.CompleteTask(d.session, task.ID, ds.ResponseID)

		ts := time.Now().Format("15:04:05")
		suffix := ""
		if late {
			suffix = " [late — response arrived after --wait timeout]"
			bus.LogLifecycle(d.session, "info", "daemon", "task-late-response",
				fmt.Sprintf("%s→%s:%s completed after timeout (response: %s)",
					task.From, task.To, task.Action, ds.ResponseID))
		}
		fmt.Printf("  %s  Tracked task %s→%s:%s completed (response: %s)%s\n",
			ts, task.From, task.To, task.Action, ds.ResponseID, suffix)

		// Log to console history for the target role's left-pane view.
		// Shares logTaskToConsoleHistory with the other completion paths rather
		// than mirroring it: this used to be a hand-copy, and every defect in
		// the original lived here too until both were fixed at once.
		if ds.ResponseID != "" {
			if msg, ok := bus.FindMessageByID(d.session, ds.ResponseID); ok {
				logTaskToConsoleHistory(d.session, task.To, task.Action, msg.Payload, false)
			}
		}

		// Wake the sender so it picks up the response. Response-type messages
		// are non-actionable for checkIdleAgents, so without an explicit wake
		// an already-idle sender would never see the reply.
		_ = bus.Notify(d.session, task.From)
	}
}

// checkWindowFKeyLabels keeps status-bar F-key labels honest as spawn
// windows come and go — see bus.RefreshWindowFKeyLabels. One list-windows
// per poll; set-option fires only on drift, so a stable layout costs a
// single read.
func (d *Daemon) checkWindowFKeyLabels() {
	if n, err := bus.RefreshWindowFKeyLabels(d.session); err == nil && n > 0 {
		bus.LogLifecycle(d.session, "info", "daemon", "fkey-labels",
			fmt.Sprintf("%d window label(s) updated", n))
	}
}

// checkNonHookTasks monitors in-flight tasks targeting non-hook providers
// (OpenCode TUI, local LLM) by capturing their tmux pane content and detecting
// task completion or errors. When a task completes, sends a synthetic response
// message back to the requesting agent so --wait unblocks and the delivery
// lifecycle completes normally.
//
// Runs every 5 seconds. Only processes tasks that have been in-flight for at
// least 5 seconds (grace period for the agent to start working).
func (d *Daemon) checkNonHookTasks() {
	now := time.Now().Unix()
	if now-d.lastTaskCheck < 5 {
		return
	}
	d.lastTaskCheck = now

	// Find in-flight tasks targeting non-hook providers
	tasks, err := bus.ListTasks(d.session, bus.TaskInFlight)
	if err != nil || len(tasks) == 0 {
		return
	}

	for _, task := range tasks {
		provider := bus.ResolveProvider(task.To)
		if !provider.PaneIsEvidence() {
			continue // hook providers report completion through their hooks
		}

		// Grace period: wait at least 5s after the task was sent before checking.
		// This avoids false positives from the previous task's stop marker still
		// being visible when a new task starts.
		if now-task.SentAt < 5 {
			continue
		}

		// Track when we first saw this task delivered (wake-up was sent).
		// The grace period starts from delivery, not from our first observation.
		if _, ok := d.taskDeliveredAt[task.ID]; !ok {
			d.taskDeliveredAt[task.ID] = now
		}

		// Require at least 3s since we started tracking this task
		if now-d.taskDeliveredAt[task.ID] < 3 {
			continue
		}

		// The agent may have already answered for itself. OpenCode/Codex
		// agents send their own replies, and the stop marker this check looks
		// for is just the tail of that same turn — so "pane looks complete"
		// does not mean a response is missing. Synthesizing one anyway
		// delivers a second, pane-scraped response that the loop detector
		// reports as a ping-pong between the two roles.
		if respID, ok := bus.FindResponseSince(d.session, task.To, task.From, task.SentAt); ok {
			bus.CompleteTask(d.session, task.ID, respID)
			delete(d.taskDeliveredAt, task.ID)
			delete(d.taskLastPaneContent, task.To+":"+task.ID)
			continue
		}

		// Never fabricate a completion for an agent that is not running. A dead
		// pane still shows the stop marker from its previous task, and the text
		// around it is just whatever the shell left on screen — that is how a
		// macOS "run chsh -s /bin/zsh" login banner was once recorded as a
		// successful build. checkAgentHealth restarts the agent, and the task
		// is re-delivered then.
		if !d.agentAlive(d.session, task.To) {
			continue
		}

		// Capture the agent's pane (30 lines for context)
		target := bus.PaneTarget(d.session, task.To)
		paneContent, err := d.capturePane(target, 30)
		if err != nil {
			continue
		}

		// Skip if pane content hasn't changed since last check —
		// avoids re-analyzing the same static output.
		contentKey := task.To + ":" + task.ID
		if paneContent == d.taskLastPaneContent[contentKey] {
			continue
		}
		d.taskLastPaneContent[contentKey] = paneContent

		// Ask the provider to analyze the pane content
		completed, errored, summary := provider.DetectTaskCompletion(d.session, task.To, paneContent)
		if !completed {
			continue
		}

		if bus.LooksLikeNonResult(summary) {
			// Second layer: the pane heuristic will always be a heuristic.
			bus.LogLifecycle(d.session, "info", "daemon", "task-nonresult-ignored",
				fmt.Sprintf("%s task %s from %s: pane held no result, task left in flight", task.To, task.Action, task.From))
			continue
		}

		// Task completed — send synthetic response to the requester
		ts := time.Now().Format("15:04:05")
		status := "succeeded"
		action := "response"
		if errored {
			status = "completed with errors"
			action = "error"
		}
		fmt.Printf("  %s  Detected %s task %s (%s)\n", ts, task.To, status, task.Action)
		bus.LogLifecycle(d.session, "info", "daemon", "task-detected",
			fmt.Sprintf("%s task %s from %s: %s", task.To, task.Action, task.From, status))

		// Truncate summary for the message payload (keep it reasonable)
		payload := summary
		if len(payload) > 2000 {
			payload = payload[:1997] + "..."
		}

		// Send response back to the original requester
		msg := bus.NewMessage(task.To, task.From, "response", action, payload, task.ID)
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [task-detect] failed to send response for %s: %v\n", task.ID, err)
			continue
		}

		// Mark the task as completed so it's not re-detected on next check.
		// Send() already called MarkResponded() on the delivery status (via
		// ReplyTo), so waitForResponse() in --wait will also unblock.
		bus.CompleteTask(d.session, task.ID, msg.ID)

		// Log to console history so the left-pane console view updates.
		// Non-hook providers don't have PostToolUse hooks to write history,
		// so the daemon writes it when it detects task completion.
		logTaskToConsoleHistory(d.session, task.To, task.Action, payload, errored)

		// Clean up tracking state for this task
		delete(d.taskDeliveredAt, task.ID)
		delete(d.taskLastPaneContent, contentKey)

		// Notify the requester so they pick up the response
		_ = bus.Notify(d.session, task.From)
	}
}

// sealGateAuthority freezes who may release a wait_human gate for this daemon's
// lifetime and records the answer (MUX-144 Phase 2).
//
// It runs once, at startup, because every input to the list is a file the agents
// can write: sealing here is what stops one from widening the authority
// mid-session and then approving its own gate. Narrowing still takes effect
// live; widening waits for the next daemon start, which this event dates.
func (d *Daemon) sealGateAuthority() {
	sealed := "no actor"
	if roles := bus.SealGateAuthority(); len(roles) > 0 {
		sealed = strings.Join(roles, ", ")
	}
	bus.LogLifecycle(d.session, "info", "daemon", "gate-authority-sealed",
		"wait_human gates may be released by: "+sealed)
}

// checkGuardDenials acts on the guard denials the hook filed: one re-drive or
// alert per interrupted task (bus.ProcessGuardDenials, MUX-190). It runs
// before the stall watchdog, which then leaves every denied task to it
// (bus.GuardDenialOwns).
func (d *Daemon) checkGuardDenials() {
	bus.ProcessGuardDenials(d.session)
}

// checkGraphRuns advances every in-flight graph run one executor tick
// (MUX-014). Runs right after checkTrackedTasks so completions correlated
// this poll route their edges on the same tick. All state lives in the
// per-run store under BusDir()/graphs — the first tick after a daemon
// restart IS the resume scan, no separate recovery path needed.
func (d *Daemon) checkGraphRuns() {
	bus.ProcessCancelRequests(d.session)
	bus.StepGraphRuns(d.session)
}

// checkStalledTasks is the automatic form of the graph-priority rule
// (user, 2026-08-27): an agent that CONSUMED a request (receipt written)
// but whose turn never started owes a response no other watchdog sees —
// the receipt-gap backstop trusts the receipt, and the task timeout
// waits out its full 600s. Detection: an in-flight task past the stall
// threshold (graph-dispatched tasks stall at half of it) while the
// target pane shows RECOVERABLE idle. Two sightings → ForceDeliver with
// force, whose redrive path re-injects the consumed request. Two
// redrives per task, then one give-up log — the task timeout owns final
// failure. Opt out with MUXCODE_TASK_STALL_DISABLE=1; threshold via
// MUXCODE_TASK_STALL_SECS. A task holding a guard denial is skipped before any
// sighting: the guard road owns its one re-drive (MUX-190).
//
// Two questions, in order, because they are not each other's negation.
// AgentIsWorking is POSITIVE evidence of a live turn and is provider-aware
// (Claude's spinner, OpenCode's ▸); it resets the sighting and logs
// stall-skipped-busy once per task. PaneShowsRecoverableIdle then confirms
// the pane is genuinely at rest before a sighting counts — a dead or
// unreadable pane is neither working nor deliverable. Asking only the
// second question mislabels every idle non-Claude agent as working, since
// its ❯ test is Claude-shaped (MUX-171 review).
//
// PaneHasIdlePrompt alone is never enough: Claude renders ❯ in its
// composer while a tool call runs, so the weaker test reads every working
// agent as stalled, and the re-drive's Escape preamble is Claude's
// interrupt key. This comment claimed the spinner cleared the sighting
// long before the code asked a question that could see a spinner — on
// 2026-09-09 the watchdog killed the run agent's integration script twice,
// 61 seconds apart, the second re-drive killing the restart the first had
// provoked (MUX-171). The two sibling checks above already gate this way.
//
// The capture is 200 lines for the same reason those siblings use it: the
// ❯ can scroll past a short window after a large tool-output block, while
// the thinking check inside PaneShowsRecoverableIdle stays tail-anchored,
// so the wider view costs no false "busy".
func (d *Daemon) checkStalledTasks() {
	if bus.TaskStallDisabled() {
		return
	}
	now := time.Now().Unix()
	if now-d.lastStallCheck < 30 {
		return
	}
	d.lastStallCheck = now

	tasks, err := bus.ListTasks(d.session, bus.TaskInFlight)
	if err != nil {
		return
	}
	live := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		live[t.ID] = true
		if !bus.TaskStalled(t, now, bus.TaskStallSecs()) || bus.GuardDenialOwns(d.session, t.ID) {
			continue
		}
		role := bus.WindowForRole(t.To)
		// Harness consumes in-process; a reload is mid-cycle by design.
		if bus.IsHarnessActive(d.session, role) || bus.IsReloading(d.session, role) {
			d.noteStallSighting(t.ID, stallUnknown)
			continue
		}
		content, err := bus.TmuxCapturePaneLines(bus.PaneTarget(d.session, role), 200)
		if err != nil {
			d.noteStallSighting(t.ID, stallUnknown)
			continue
		}
		verdict := stallAtRest
		if bus.AgentIsWorking(d.session, role) {
			verdict = stallWorking
		} else if !bus.PaneShowsRecoverableIdle(content) {
			verdict = stallNotAtRest
		}

		switch d.noteStallSighting(t.ID, verdict) {
		case stallLogBusy:
			bus.LogLifecycle(d.session, "info", "daemon", "stall-skipped-busy",
				fmt.Sprintf("%s→%s:%s working — re-drive withheld", t.From, t.To, t.Action))
		case stallGiveUp:
			bus.LogLifecycle(d.session, "warn", "daemon", "task-stall-giveup",
				fmt.Sprintf("%s→%s:%s still stalled after 2 redrives — task timeout owns it (task %s)", t.From, t.To, t.Action, t.ID))
		case stallRedrive:
			if res, err := bus.ForceDeliverFor(d.session, role, true, t.ID); err == nil && res.Delivered > 0 {
				ts := time.Now().Format("15:04:05")
				fmt.Printf("  %s  Task %s→%s:%s stalled (consumed, agent idle) — re-driven (%d/2)\n",
					ts, t.From, t.To, t.Action, d.taskRedrives[t.ID])
				bus.LogLifecycle(d.session, "info", "daemon", "task-stall-redrive",
					fmt.Sprintf("%s→%s:%s redrive %d/2 (task %s)", t.From, t.To, t.Action, d.taskRedrives[t.ID], t.ID))
			}
		}
	}
	d.forgetCompletedTasks(live)
}

// stallVerdict is what one poll saw in a stalled task's target pane. Working and
// at-rest are not each other's negation — a dead or unreadable pane is neither —
// so the third case is named rather than folded into either.
//
// stallUnknown covers the polls that observe nothing at all: a harness role
// with no pane, a reload mid-cycle, a capture that failed. It resets the
// debounce exactly as stallNotAtRest does, because not seeing an agent is not
// evidence that it is resting — and letting a prior at-rest sighting stand
// across such a gap would leave a single fresh reading enough to fire the
// interrupting re-drive, which is the whole failure MUX-171 exists to stop.
type stallVerdict int

const (
	stallWorking stallVerdict = iota
	stallNotAtRest
	stallAtRest
	stallUnknown // pane not observable: harness role, reload, failed capture
)

// stallDecision is what the bookkeeping concluded from a sighting.
type stallDecision int

const (
	stallHold stallDecision = iota
	stallLogBusy
	stallGiveUp
	stallRedrive
)

// noteStallSighting folds one pane verdict into a task's stall bookkeeping and
// reports what the caller should do about it.
//
// Split out from checkStalledTasks because the behaviour that matters here is a
// SEQUENCE — reset, debounce, cap — and the caller's own path is unreachable in
// a test: it reads real panes through tmux, so a unit test sees only a capture
// error. That left the debounce reset, the once-per-task busy log and the cap
// with no coverage at all, and reverting any of them still passed the suite.
//
// Any sighting that is not at-rest RESETS the debounce, so an agent that stirs
// between polls must be seen at rest twice again before its work is re-driven.
// That is the load-bearing half: a single stale at-rest reading next to a live
// turn must not be enough to fire the interrupting Escape (MUX-171). Polls that
// observed nothing (stallUnknown) reset it too — the caller routes its skip
// branches through here rather than returning early, so the rule holds for
// every path out of one poll, not just the ones that read a pane.
func (d *Daemon) noteStallSighting(id string, v stallVerdict) stallDecision {
	switch v {
	case stallWorking:
		delete(d.taskStallSeen, id)
		if d.stallBusyLogged[id] {
			return stallHold
		}
		d.stallBusyLogged[id] = true
		return stallLogBusy
	case stallNotAtRest, stallUnknown:
		delete(d.taskStallSeen, id)
		return stallHold
	}

	d.taskStallSeen[id]++
	if d.taskStallSeen[id] < 2 {
		return stallHold
	}
	delete(d.taskStallSeen, id)

	if d.taskRedrives[id] >= 2 {
		if d.taskRedrives[id] == 2 {
			d.taskRedrives[id]++ // log the give-up exactly once
			return stallGiveUp
		}
		return stallHold
	}
	d.taskRedrives[id]++
	return stallRedrive
}

// forgetCompletedTasks drops stall bookkeeping for tasks no longer in flight,
// so a task id that is reused or retried starts from a clean count.
func (d *Daemon) forgetCompletedTasks(live map[string]bool) {
	for _, counts := range []map[string]int{d.taskStallSeen, d.taskRedrives} {
		for id := range counts {
			if !live[id] {
				delete(counts, id)
			}
		}
	}
	for id := range d.stallBusyLogged {
		if !live[id] {
			delete(d.stallBusyLogged, id)
		}
	}
}

// idleTaskGracePeriod is how long a hook-provider agent must be idle with an
// in-flight task before the daemon re-queues it, then sends a no-answer notice. This gives the
// agent time to send its own response via the Bash tool before the safety net
// kicks in. 30 seconds covers normal response composition time while catching
// the case where the agent output the send command as text instead of executing it.
// checkNonHookEdits detects file changes made by the edit agent on a non-hook
// provider (e.g. OpenCode). Since PostToolUse Write/Edit hooks don't fire,
// the daemon polls git diff --stat every 10 seconds to detect new changes.
// On new changes: transitions workflow to StateEditing and writes the analyze
// trigger file so the analyze agent picks up the changed files.
// Skips entirely when the edit agent runs on Claude Code (hooks handle it).
func (d *Daemon) checkNonHookEdits() {
	now := time.Now().Unix()
	if now-d.lastEditDiffCheck < 10 {
		return
	}
	d.lastEditDiffCheck = now

	// Only run where the pane is the sole evidence of edits
	provider := bus.ResolveProvider("edit")
	if !provider.PaneIsEvidence() {
		return
	}

	// Run git diff --stat with a short timeout
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "diff", "--stat")
	out, err := cmd.Output()
	if err != nil {
		return // git not available or not in a repo — skip silently
	}

	diffOutput := strings.TrimSpace(string(out))
	if diffOutput == "" {
		return // no changes
	}

	// Hash the diff output to detect changes
	h := sha256.Sum256(out)
	hash := hex.EncodeToString(h[:8]) // short hash is sufficient for change detection

	if hash == d.lastEditDiffHash {
		return // no new changes since last check
	}
	d.lastEditDiffHash = hash

	// Persist hash to state file for cross-restart consistency
	_ = os.WriteFile(bus.EditDiffHashPath(d.session), []byte(hash), 0644)

	// Transition workflow to StateEditing
	bus.TransitionWorkflow(d.session, bus.StateEditing, "daemon:edit-diff",
		bus.WithFiles(extractDiffFiles(diffOutput)))

	// Write analyze trigger file with changed file paths
	triggerPath := bus.TriggerFile(d.session)
	var triggerLines []string
	ts := fmt.Sprintf("%d", now)
	for _, f := range extractDiffFiles(diffOutput) {
		triggerLines = append(triggerLines, ts+" "+f)
	}
	if len(triggerLines) > 0 {
		_ = os.WriteFile(triggerPath, []byte(strings.Join(triggerLines, "\n")+"\n"), 0644)
	}

	// Show changed files in Neovim (pane 0) so the user can see what
	// the non-hook edit agent (e.g. OpenCode) changed. The first file
	// opens with a git diff split (HEAD vs current); subsequent files
	// are just reloaded in the background.
	if files := extractDiffFiles(diffOutput); len(files) > 0 {
		showEditInNeovim(d.session, files[0], true) // diff split for first file
		for _, f := range files[1:] {
			time.Sleep(200 * time.Millisecond)
			showEditInNeovim(d.session, f, false) // reload only for remaining files
		}
	}
}

// showEditInNeovim reloads a changed file in the Neovim edit pane (the
// edit window's left pane, resolved by identity) so the user can see
// what a non-hook edit agent (OpenCode, Codex) changed. When withDiff
// is true, it opens a git diff split showing HEAD vs current.
func showEditInNeovim(session, file string, withDiff bool) {
	pane := bus.PaneTargetForWindow(session, "edit", bus.PaneTagLeft)

	// Escape single quotes for vimscript single-quoted strings.
	// fnameescape() handles all other special chars (%, #, |, spaces, etc).
	nvimFile := strings.ReplaceAll(file, "'", "''")
	// Shell-quote the file path for git commands inside :0r!
	shellFile := "'" + strings.ReplaceAll(file, "'", "'\\''") + "'"

	// Dismiss any pending "Press ENTER" prompts
	exec.Command("tmux", "send-keys", "-t", pane, "Escape").Run() // nvim-pane: normal mode, not a composer
	time.Sleep(50 * time.Millisecond)
	exec.Command("tmux", "send-keys", "-t", pane, "Escape").Run() // nvim-pane: second Escape absorbs the first
	time.Sleep(50 * time.Millisecond)

	if withDiff {
		// Clean up any stale diff from a previous file
		exec.Command("tmux", "send-keys", "-t", pane,
			":sil! exe 'b!'.get(g:,'_mux_buf',bufnr()) | sil! diffoff! | sil! only | sil! set number",
			"Enter").Run()
		time.Sleep(200 * time.Millisecond)

		// Open file and create diff split with git HEAD version:
		//   Left (original): HEAD version from git
		//   Right (current): working tree version
		// Uses fnameescape() for safe vim path handling (spaces, %, #, etc.)
		// and shell-quoting for the git show command.
		cmd := fmt.Sprintf(":sil! exe 'e! ' . fnameescape('%s') | sil! setlocal foldlevel=99 | sil! set number | sil! diffthis | sil! new | sil! setlocal buftype=nofile bufhidden=wipe number | sil! exe '0r! git show HEAD:%s 2>/dev/null' | sil! 0delete _ | sil! diffthis | sil! setlocal foldlevel=99 | sil! norm! zR | sil! wincmd p | sil! setlocal foldlevel=99 | sil! norm! zR",
			nvimFile, shellFile)
		exec.Command("tmux", "send-keys", "-t", pane, cmd, "Enter").Run()
	} else {
		// Just reload the file without diff split
		exec.Command("tmux", "send-keys", "-t", pane,
			fmt.Sprintf(":sil! exe 'e! ' . fnameescape('%s') | sil! set number | sil! nohlsearch", nvimFile),
			"Enter").Run()
	}
}

// extractDiffFiles parses git diff --stat output to extract changed file paths.
// Each line has the format: " path/to/file | N ++--"
func extractDiffFiles(diffStat string) []string {
	var files []string
	for _, line := range strings.Split(diffStat, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "---") || strings.Contains(line, "files changed") || strings.Contains(line, "file changed") {
			continue
		}
		// Split on " | " to get the file path
		parts := strings.SplitN(line, " | ", 2)
		if len(parts) >= 1 {
			f := strings.TrimSpace(parts[0])
			if f != "" {
				files = append(files, f)
			}
		}
	}
	return files
}

const idleTaskGracePeriod int64 = 30

// watchdogActiveSecs is how long an agent may appear "active" with pending
// unnotified messages before the watchdog does a wider pane capture and
// force-delivers if a real ❯ prompt is found. Kept short so a finished agent
// that pane-scrape idle-detection misreads as busy recovers quickly; once past
// this threshold the wider check runs every poll (every 5s), not once.
const watchdogActiveSecs int64 = 15

// churnForceWakeCap bounds how many times the "read active but pane shows
// recoverable-idle" branch will force-deliver to a role before giving up for the
// episode. Past this, the daemon suppresses further force-deliveries
// (churnSuppressed) until the agent genuinely idles or its inbox drains —
// preventing the re-inject-every-poll loop that burns a full agent turn each
// time. Reset on idle transition.
const churnForceWakeCap int = 3

// resetChurnGuard clears the force-wake budget and lifts any delivery
// suppression for a role — called when the episode resolves (agent idles or its
// inbox drains) so a suppressed role becomes deliverable again.
func (d *Daemon) resetChurnGuard(role string) {
	delete(d.forceWakeCount, role)
	delete(d.churnSuppressed, role)
}

// idleRescueExcluded reports roles exempt from the idle-task rescue.
// The run role is excluded by default: its job is long scripts driven
// from background shells, so its pane legitimately rests at the prompt
// mid-work and the pane-scrape idle read is guaranteed wrong there —
// the rescue fabricated nine reports that way (MUX-112). Excluded tasks
// still resolve via the task timeout. Override the list with
// MUXCODE_IDLE_RESCUE_EXCLUDE (comma-separated; empty disables).
func idleRescueExcluded(role string) bool {
	list := "run"
	if v, ok := os.LookupEnv("MUXCODE_IDLE_RESCUE_EXCLUDE"); ok {
		list = v
	}
	for _, r := range strings.Split(list, ",") {
		if strings.TrimSpace(r) == role {
			return true
		}
	}
	return false
}

// checkIdleTaskCompletion is a safety net for hook-provider agents (Claude Code)
// that go idle without having responded to an in-flight task. This catches the
// failure mode where an agent composes a `muxcode send` command as text output
// in the TUI instead of executing it via the Bash tool — the response silently
// vanishes and the requester's --wait hangs forever.
//
// Two-phase approach:
//  1. First idle detection (after grace period): re-queue the original request
//     into the agent's inbox and re-notify. This handles the common case where
//     the agent consumed the message but went idle without processing it (e.g.,
//     after a compaction or restart where context was lost). The re-queue
//     (requeueIdleTask) carries the task's own id and is sent past the
//     duplicate guard: a plain Send is refused by this very in-flight task, so
//     the retry once re-queued nothing (MUX-255), and a fresh id would leave
//     the agent's reply unable to close the task. A request still unread is
//     not queued twice — the wake alone is its retry. A failed re-queue or
//     wake (retryIdleTask) leaves the retry unspent and writes no row, so the
//     next check tries again and diagnose never counts a retry that did not
//     happen. A request a dead reader stranded in `.consuming` is put back
//     first (bus.TaskRequestQueued).
//  2. Second idle detection (after another grace period): the agent had a second
//     chance and still didn't respond. Capture the pane and send the requester
//     an `event:no-answer` notice from `daemon`, and time the task out. Once
//     the notice is sent a failed timeout write is retried on the next check,
//     never forgotten and never re-noticed (noticeIdleTask).
//
// The scrape is never a response. It once went out as a `response` from the
// agent, correlated to the task, and completed it — so "the agent never
// answered" read as "the agent answered", and plan had to recognise the
// non-answer from its text (MUX-182 defect 4b). A notice cannot satisfy a
// --wait (responseAnswers requires Type response) or mark the request
// responded, and a timed-out task still completes on a late real reply
// (checkTrackedTasks). The scrape is scrubbed (bus.ScrubForRole) before it is
// truncated or sent: it is raw terminal text, and the notice lands in the bus
// log. The idle-task-rescue row is written only once the notice is sent.
//
// Graph dispatches are exempt: the executor's own stall path (force-redrive,
// capped, loud failure) owns them — see bus.GraphOwnsTask for the hold this
// watchdog caused by acting first.
//
// A role that owns live background work — a running proc, or a spawn worker
// it started (bus.LiveBackgroundWork) — is waiting on it, not ignoring the
// request, and a pane showing an agent exit banner is dead, the agent-health
// road's to report: either declines the rescue (declineIdleRescue), and a
// rescue resumed after live work ends starts a fresh grace period (MUX-240).
//
// An active interval resets only idleTaskFirstSeen; idleTaskRetried
// deliberately survives it. The re-queue is one per task: an agent that
// consumes each re-queue (going active), then idles again without
// answering, would otherwise be re-queued forever, and the rescue that
// ends that loop would never fire (PR #78 review question, 2026-09-09).
//
// Runs every 10 seconds to avoid excessive tmux capture-pane calls.
func (d *Daemon) checkIdleTaskCompletion() {
	d.checkIdleTaskCompletionAt(time.Now().Unix())
}

// agentIdleFn is the watchdog's idle probe, a seam so its regression runs
// without tmux, where IsAgentIdle reads every agent as active.
var agentIdleFn = bus.IsAgentIdle

// rescuePaneCaptureFn captures the idle role's pane for the no-answer notice
// and the dead-pane check; a seam for the same reason as agentIdleFn.
var rescuePaneCaptureFn = bus.TmuxCapturePaneLines

// liveWorkFn is the rescue's and the expiry notice's live-work question; a
// seam so a Claude background shell can be stood in without a process tree.
var liveWorkFn = bus.LiveBackgroundWorkDetail

// requeueIdleTask puts t's request back in its role's inbox under t's own id,
// unless it still waits there unread — then nothing is queued, so the agent's
// next read never returns two copies of one request.
func requeueIdleTask(session string, t bus.Task) error {
	queued, err := bus.TaskRequestQueued(session, t)
	if err != nil || queued {
		return err
	}
	m := bus.NewMessage(t.From, t.To, "request", t.Action, t.Payload, "")
	m.ID = t.ID
	return bus.SendForce(session, m)
}

func (d *Daemon) checkIdleTaskCompletionAt(now int64) {
	if now-d.lastIdleTaskCheck < 10 {
		return
	}
	d.lastIdleTaskCheck = now
	d.idleRescueRows = nil

	// Find in-flight tasks
	tasks, err := bus.ListTasks(d.session, bus.TaskInFlight)
	if err != nil {
		return // a failed scan proves no task left flight — keep the bookkeeping
	}
	pending, err := pendingNoticeIDs(d.session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [idle-task-rescue] notice records unreadable, skipping this check: %v\n", err)
		return
	}
	if len(tasks) == 0 {
		d.pruneIdleTasks(nil, pending)
		return
	}

	for _, task := range tasks {
		provider := bus.ResolveProvider(task.To)
		// Scrape-road providers are covered by checkNonHookTasks
		if provider.PaneIsEvidence() {
			continue
		}

		if idleRescueExcluded(bus.WindowForRole(task.To)) {
			continue
		}
		if _, _, owned := bus.GraphOwnsTask(d.session, task.ID); owned {
			d.forgetIdleTask(task.ID)
			continue // executor-owned — see doc comment
		}
		if pending[task.ID] {
			d.finishIdleRescue(task) // ahead of every gate — see noticeIdleTask
			continue
		}

		// Skip tasks that are too fresh (< 10s) — agent may still be working
		if now-task.SentAt < 10 {
			continue
		}

		// Check if the target agent is idle (at ❯ prompt)
		if !agentIdleFn(d.session, task.To) {
			// Agent is active — reset tracking for this task
			delete(d.idleTaskFirstSeen, task.ID)
			continue
		}
		work, unreadable := liveWorkFn(d.session, task.To)
		if work != "" {
			d.declineIdleRescue(task, declinedLiveWork, "it owns live background work: "+work)
			continue
		}
		if unreadable != nil {
			d.noteLiveWorkUnknown(task, unreadable)
		}
		if d.idleTaskDeclined[task.ID] == declinedLiveWork {
			delete(d.idleTaskDeclined, task.ID) // the work ended: a later decline is a new episode
		}

		// Agent is idle with an in-flight task — track grace period
		firstSeen, tracked := d.idleTaskFirstSeen[task.ID]
		if !tracked {
			d.idleTaskFirstSeen[task.ID] = now
			continue // start grace period
		}

		// Wait for grace period before acting
		if now-firstSeen < idleTaskGracePeriod {
			continue
		}

		// Grace period elapsed — re-read the task to confirm it's still in-flight.
		// The real agent may have responded during the grace period, in which
		// case CompleteTask already flipped the status.
		freshTask, freshErr := bus.ReadTask(d.session, task.ID)
		if freshErr != nil || freshTask.Status != bus.TaskInFlight {
			d.forgetIdleTask(task.ID)
			continue
		}

		ts := time.Now().Format("15:04:05")

		// Phase 1: Re-queue the original request and re-notify the agent.
		// This handles the common case where the agent consumed the inbox
		// message but went idle without processing it (e.g., after compaction
		// or restart where context was lost, or when the agent processed a
		// startup message and missed the actual work request).
		if !d.idleTaskRetried[task.ID] {
			if err := d.retryIdleTask(task); err != nil {
				fmt.Fprintf(os.Stderr, "  [idle-task-retry] retry failed for %s: %v\n", task.ID, err)
				continue // the retry stays unspent — see doc comment
			}
			d.idleTaskRetried[task.ID] = true
			// Reset grace period timer for the retry phase
			d.idleTaskFirstSeen[task.ID] = now

			fmt.Printf("  %s  Detected idle %s with unresponded task %s (idle %ds) — re-queuing request\n",
				ts, task.To, task.Action, now-firstSeen)
			bus.LogLifecycle(d.session, "info", "daemon", "idle-task-retry",
				bus.IdleRescueRowDetail(task, now-firstSeen, false))
			continue
		}

		// Phase 2: retry exhausted — a no-answer notice, never a response.
		if d.noticeIdleTask(task, now-firstSeen, ts) {
			d.finishIdleRescue(task)
		}
	}
	d.pruneIdleTasks(tasks, pending)
}

// finishIdleRescue completes task's recorded no-answer notice
// (deliverIdleNotice), then writes the timeout and forgets the task. Either
// failure is retried on the next check from the same record.
func (d *Daemon) finishIdleRescue(task bus.Task) {
	p, err := readPendingNotice(d.session, task.ID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [idle-task-rescue] notice record for %s unreadable, retrying next check: %v\n", task.ID, err)
		return
	}
	if !d.deliverIdleNotice(task, p) {
		return
	}
	if err := bus.TimeoutTask(d.session, task.ID); err != nil {
		fmt.Fprintf(os.Stderr, "  [idle-task-rescue] failed to time out %s, retrying next check: %v\n", task.ID, err)
		return
	}
	d.forgetIdleTask(task.ID)
}

// noticeIdleTask records task's no-answer notice, reporting whether the
// record was written; it sends nothing — finishIdleRescue alone delivers, so
// a first delivery wakes the requester once.
//
// The notice is recorded durably, under the ID it is sent with, before it is
// sent (writePendingNotice), and the check loop reads that record ahead of
// the idle, live-work and retry gates (finishIdleRescue). A send that fails,
// or a restart before or after it, therefore resumes from the record: the
// notice is sent unless the bus already holds that ID, and only then is the
// timeout written — never a re-queue, a second notice or a timeout with no
// notice. A record that cannot be written sends nothing this check.
func (d *Daemon) noticeIdleTask(task bus.Task, idleSecs int64, ts string) bool {
	paneContent, err := rescuePaneCaptureFn(bus.PaneTarget(d.session, task.To), 50)
	if err != nil {
		paneContent = "(pane capture failed)"
	}
	if bus.PaneShowsExitBanner(paneContent) {
		d.declineIdleRescue(task, declinedDeadPane, "its pane shows an agent exit banner — a dead agent is the agent-health road's to report")
		return false
	}
	fmt.Printf("  %s  Detected idle %s with unresponded task %s (idle %ds, retried) — sending no-answer notice\n",
		ts, task.To, task.Action, idleSecs)

	payload, _ := bus.ScrubForRole(task.To, paneContent)
	if len(payload) > 2000 {
		payload = payload[:1997] + "..."
	}
	msg := bus.NewMessage("daemon", task.From, "event", "no-answer",
		fmt.Sprintf("[daemon — NOT A RESPONSE: %s went idle without answering task %s (%s) after one retry; "+
			"the task is timed-out, not completed. Raw pane follows — terminal state, not %s's conclusion]\n%s",
			task.To, task.ID, task.Action, task.To, payload),
		"")
	p := pendingNotice{IdleSecs: idleSecs, Pane: payload, Notice: msg}
	if err := writePendingNotice(d.session, task.ID, p); err != nil {
		fmt.Fprintf(os.Stderr, "  [idle-task-rescue] cannot record the notice for %s, retrying next check: %v\n", task.ID, err)
		return false
	}
	return true
}

// deliverIdleNotice brings p's notice to delivered and reports whether every
// step holds; a false return keeps the record, and the next check resumes it.
// It is safe to repeat from any point:
//
//   - the notice is sent only when the bus holds no trace of it
//     (noticeAccepted), and a Send that errors after its inbox write is
//     re-checked rather than read as unsent — the stable ID is never enqueued
//     twice, and an unknown answer sends nothing
//   - its session-log row is reconciled on a resumed or partly failed send —
//     a Send that failed at the log append still put it in the inbox; a clean
//     Send wrote the row itself
//   - the idle-task-rescue row — diagnose's terminal evidence — is written
//     unless the lifecycle log already holds one for the task ID, read once per
//     sweep into idleRescueRows; a write or read that fails fails the step, and
//     the console entry follows the row once
//   - the requester is woken; a failed wake fails the step, so the timeout that
//     clears the record is never written ahead of it
func (d *Daemon) deliverIdleNotice(task bus.Task, p pendingNotice) bool {
	accepted, err := noticeAccepted(d.session, p.Notice)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [idle-task-rescue] cannot tell whether the notice for %s was sent, retrying next check: %v\n", task.ID, err)
		return false
	}
	sentClean := false
	if !accepted {
		sendErr := bus.Send(d.session, p.Notice)
		sentClean = sendErr == nil
		if sendErr != nil {
			if accepted, err = noticeAccepted(d.session, p.Notice); err != nil || !accepted {
				fmt.Fprintf(os.Stderr, "  [idle-task-rescue] failed to send no-answer notice for %s, retrying next check: %v\n", task.ID, sendErr)
				return false
			}
		}
	}
	if !sentClean {
		if err := bus.EnsureMessageLogged(d.session, p.Notice); err != nil {
			fmt.Fprintf(os.Stderr, "  [idle-task-rescue] notice for %s unlogged, retrying next check: %v\n", task.ID, err)
			return false
		}
	}
	if d.idleRescueRows == nil {
		rows, err := bus.IdleRescueRowIDs(d.session)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  [idle-task-rescue] cannot read the rescue rows for %s, retrying next check: %v\n", task.ID, err)
			return false
		}
		d.idleRescueRows = rows
	}
	if !d.idleRescueRows[task.ID] {
		if err := bus.LogLifecycleChecked(d.session, "warn", "daemon", "idle-task-rescue",
			bus.IdleRescueRowDetail(task, p.IdleSecs, true)); err != nil {
			fmt.Fprintf(os.Stderr, "  [idle-task-rescue] cannot write the rescue row for %s, retrying next check: %v\n", task.ID, err)
			return false
		}
		d.idleRescueRows[task.ID] = true
		logTaskToConsoleHistory(d.session, task.To, task.Action, p.Pane, false)
	}
	if err := requesterWakeFn(d.session, task.From); err != nil {
		fmt.Fprintf(os.Stderr, "  [idle-task-rescue] failed to wake %s for %s, retrying next check: %v\n", task.From, task.ID, err)
		return false
	}
	return true
}

// requesterWakeFn wakes the requester a no-answer notice is for; a seam over
// the pane boundary, like idleWakeFn.
var requesterWakeFn = bus.Notify

// retryIdleTask re-queues task's request (requeueIdleTask) and wakes its
// agent. When the request is still unread the wake is the whole retry, so a
// failed wake fails the retry and leaves it unspent.
func (d *Daemon) retryIdleTask(task bus.Task) error {
	if err := requeueIdleTask(d.session, task); err != nil {
		return err
	}
	bus.ClearNotifiedIDs(d.session, task.To)
	return idleWakeFn(d.session, task.To)
}

// idleWakeFn is the retry's wake; a seam over the pane boundary.
var idleWakeFn = bus.Notify

// pruneIdleTasks forgets the idle rescue's bookkeeping, durable notice records
// included, for every task that provably left flight (idleTaskSettled): a
// listing skips a task file it cannot read, and that is no proof. pending is
// the sweep's one read of the notice records.
func (d *Daemon) pruneIdleTasks(inFlight []bus.Task, pending map[string]bool) {
	live := make(map[string]bool, len(inFlight))
	for _, t := range inFlight {
		live[t.ID] = true
	}
	var gone []string
	for _, m := range []map[string]bool{d.idleTaskRetried, d.idleTaskWorkBlind, pending} {
		for id := range m {
			gone = append(gone, id)
		}
	}
	for id := range d.idleTaskFirstSeen {
		gone = append(gone, id)
	}
	for id := range d.idleTaskDeclined {
		gone = append(gone, id)
	}
	for _, id := range gone {
		if !live[id] && idleTaskSettled(d.session, id) {
			d.forgetIdleTask(id)
		}
	}
}

// forgetIdleTask drops every piece of the idle rescue's bookkeeping for one task.
func (d *Daemon) forgetIdleTask(id string) {
	delete(d.idleTaskFirstSeen, id)
	delete(d.idleTaskRetried, id)
	delete(d.idleTaskDeclined, id)
	delete(d.idleTaskWorkBlind, id)
	clearIdleNotice(d.session, id)
}

// noteLiveWorkUnknown writes one idle-task-rescue-live-work-unknown row per
// task when the role's process tree cannot be read (MUX-253): the rescue then
// proceeds as it did before the shell probe, and says so once.
func (d *Daemon) noteLiveWorkUnknown(task bus.Task, why error) {
	if d.idleTaskWorkBlind[task.ID] {
		return
	}
	d.idleTaskWorkBlind[task.ID] = true
	bus.LogLifecycle(d.session, "info", "daemon", "idle-task-rescue-live-work-unknown",
		fmt.Sprintf("%s idle with unresponded task %s (%s) from %s — background shells unreadable (%v); rescuing as before", task.To, task.ID, task.Action, task.From, why))
}

// The two reasons the idle rescue declines a task (MUX-240).
const (
	declinedLiveWork = "live-work"
	declinedDeadPane = "dead-pane"
)

// declineIdleRescue holds the idle rescue off one task (MUX-240): no re-queue,
// no no-answer notice, no timeout from this road — the task's own timeout still
// bounds it. The grace period restarts, so a rescue that later proceeds waits a
// full grace period from the moment the reason ends. One
// idle-task-rescue-declined row per task per episode, not one per 10 s check;
// an episode is one kind of reason, so a dead pane that stays dead is not
// re-reported each grace cycle, and live work ending opens a new one.
func (d *Daemon) declineIdleRescue(task bus.Task, kind, reason string) {
	delete(d.idleTaskFirstSeen, task.ID)
	if d.idleTaskDeclined[task.ID] == kind {
		return
	}
	d.idleTaskDeclined[task.ID] = kind
	bus.LogLifecycle(d.session, "info", "daemon", "idle-task-rescue-declined",
		fmt.Sprintf("%s idle with unresponded task %s (%s) from %s — not rescued: %s", task.To, task.ID, task.Action, task.From, reason))
}

// logTaskToConsoleHistory writes a history entry to the role's console history
// JSONL file when the daemon detects task completion for a non-hook provider.
// This replaces the PostToolUse hook logging that hook-based providers use —
// without it, left-pane console views for non-hook agents remain empty.
func logTaskToConsoleHistory(session, role, action, output string, errored bool) {
	// Skip research — the research agent self-logs findings via `muxcode log`
	// with richer metadata (output-file content, structured fields) that
	// renderResearch expects.
	if role == "research" {
		return
	}

	// Detected task completion is not a verdict — the "output" here is scraped
	// pane content, so it may be a launch banner or partial reasoning rather
	// than a result. bus.NewBusResponseEntry records it as unverified activity
	// and drops payloads that are plainly TUI chrome.
	entry, ok := bus.NewBusResponseEntry(role, action, output, errored)
	if !ok {
		return
	}
	entry.Actor = "daemon"

	historyPath := bus.HistoryPath(session, role)
	if err := bus.WriteHookHistory(historyPath, entry, 100); err != nil {
		fmt.Fprintf(os.Stderr, "  [console-log] failed to write %s history: %v\n", role, err)
	}
}

// checkHeartbeat fires a heartbeat message to the agent role at the configured
// interval. The heartbeat triggers the agent to check for higher-priority stories,
// PR status updates, and stale delegations. Only fires if the agent role is active
// (has a running process in its pane). Writes the last heartbeat timestamp to
// the agent-last-heartbeat state file.
func (d *Daemon) checkHeartbeat() {
	if d.heartbeatInterval <= 0 {
		return
	}
	now := time.Now().Unix()
	if now-d.lastHeartbeatCheck < int64(d.heartbeatInterval) {
		return
	}
	d.lastHeartbeatCheck = now

	// Only fire if an auto agent actually exists in this session. The default
	// window set does not include auto, so in most sessions there is nothing
	// to heartbeat: the message would sit un-consumed in auto's inbox, trip the
	// receipt-gap backstop (delivery-gap alerts), and draw a force-deliver
	// retry that cannot succeed against a window that isn't there.
	//
	// A window check is required here — bus.IsAgentAlive reports a phantom role
	// as alive because it cannot capture its pane.
	if !roleHasWindow(d.sessionWindows(), "auto") {
		return
	}

	// Write heartbeat timestamp to state file
	heartbeatPath := bus.AgentHeartbeatPath(d.session)
	_ = os.WriteFile(heartbeatPath, []byte(fmt.Sprintf("%d", now)), 0644)

	// Send heartbeat message to auto inbox
	msg := bus.NewMessage("daemon", "auto", "request", "heartbeat",
		"Heartbeat tick — check for higher-priority stories, PR status on open PRs, and stale delegations", "")
	if err := bus.Send(d.session, msg); err != nil {
		fmt.Fprintf(os.Stderr, "  [heartbeat] failed to send to auto: %v\n", err)
		return
	}

	ts := time.Now().Format("15:04:05")
	fmt.Printf("  %s  Heartbeat fired to auto\n", ts)
	bus.LogLifecycle(d.session, "info", "daemon", "heartbeat", "auto")

	// Notify the auto agent
	_ = bus.Notify(d.session, "auto")
	d.refreshInboxSizes()
}

// shouldSendEvent returns true if this event should be delivered to edit.
// Suppresses duplicate events with the same action and key within a 5-minute
// window to prevent notification storms from filling the edit context window.
func (d *Daemon) shouldSendEvent(action, key string) bool {
	now := time.Now().Unix()
	dedupKey := action + ":" + key
	if last, ok := d.lastEventSent[dedupKey]; ok && now-last < 300 {
		return false
	}
	d.lastEventSent[dedupKey] = now
	return true
}

// editNotifyBudget is the max number of event-type messages the daemon will
// deliver to edit's inbox per 5-minute window. Request-type messages (direct
// asks) are never throttled. Configurable via MUXCODE_EDIT_NOTIFY_BUDGET.
const editNotifyBudgetDefault = 15

func editNotifyBudget() int {
	if v := os.Getenv("MUXCODE_EDIT_NOTIFY_BUDGET"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return editNotifyBudgetDefault
}

// shouldNotifyEdit returns true if an event-type message should be delivered
// to edit. Enforces a per-window budget to prevent context exhaustion.
// Request-type messages bypass the budget — the edit agent always receives
// direct asks. The window resets every 5 minutes or on edit idle transition.
func (d *Daemon) shouldNotifyEdit(msgType string) bool {
	if msgType == "request" {
		return true
	}
	now := time.Now().Unix()
	if now-d.editWindowStart >= 300 {
		d.editNotifyCount = 0
		d.editWindowStart = now
	}
	budget := editNotifyBudget()
	if d.editNotifyCount >= budget {
		return false
	}
	d.editNotifyCount++
	return true
}

// resetEditBudget resets the notification budget window. Called when
// the edit agent transitions to idle (processing complete).
func (d *Daemon) resetEditBudget() {
	d.editNotifyCount = 0
	d.editWindowStart = time.Now().Unix()
}

// checkServeHealth reads the serve-state.json file every 60 seconds and
// triggers the watch agent to run a Playwright browser check when a Vite
// dev server is detected as running. Each URL is only triggered once per
// 5-minute window to avoid spamming the watch agent.
func (d *Daemon) checkServeHealth() {
	now := time.Now().Unix()
	if now-d.lastServeCheck < 60 {
		return
	}
	d.lastServeCheck = now

	state := bus.ReadServeState(d.session)
	if state == nil {
		return
	}

	running := state.RunningServers()
	if len(running) == 0 {
		return
	}

	for _, srv := range running {
		if !srv.IsViteServer() {
			continue
		}
		url := srv.URL
		if url == "" {
			url = fmt.Sprintf("http://localhost:%d/", srv.Port)
		}

		// Deduplicate: only send once per 5-minute window per URL
		if lastSent, ok := d.serveCheckSentFor[url]; ok && now-lastSent < 300 {
			continue
		}

		// Check if the watch agent is alive before sending
		if !bus.IsAgentAlive(d.session, "watch") {
			continue
		}

		payload := fmt.Sprintf("Dev server %q is running at %s — run a Playwright browser check for console errors and warnings: node scripts/playwright-check.js %s",
			srv.Name, url, url)

		msg := bus.NewMessage("daemon", "watch", "request", "browser-check", payload, "")
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [serve] failed to send browser-check to watch: %v\n", err)
			continue
		}
		if err := bus.Notify(d.session, "watch"); err != nil {
			fmt.Fprintf(os.Stderr, "  [serve] failed to notify watch agent: %v\n", err)
		}
		d.serveCheckSentFor[url] = now
		d.refreshInboxSizes()

		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Serve health: triggered browser check for %s (%s)\n", ts, url, srv.Name)
		bus.LogLifecycle(d.session, "info", "daemon", "serve-browser-check",
			fmt.Sprintf("url=%s name=%s port=%d", url, srv.Name, srv.Port))
	}
}

// checkCleanup removes expired delivery status and task files every 5 minutes.
// Delivery and task files accumulate from --wait send operations; without
// periodic cleanup they grow unbounded over long sessions.
func (d *Daemon) checkCleanup() {
	now := time.Now().Unix()
	if now-d.lastCleanupCheck < 300 {
		return
	}
	d.lastCleanupCheck = now

	// Clean delivery status files older than 1 hour
	deliveryCleaned := bus.CleanExpiredDeliveries(d.session, 1*time.Hour)
	// Clean task files older than 1 hour
	tasksCleaned := bus.CleanExpiredTasks(d.session, 1*time.Hour)
	// Clean stale reload markers (>60s — reload crashed or timed out)
	reloadCleaned := bus.CleanStaleReloadMarkers(d.session)

	if deliveryCleaned > 0 || tasksCleaned > 0 || reloadCleaned > 0 {
		ts := time.Now().Format("15:04:05")
		fmt.Printf("  %s  Cleanup: %d delivery, %d task, %d reload marker files removed\n",
			ts, deliveryCleaned, tasksCleaned, reloadCleaned)
		bus.LogLifecycle(d.session, "info", "daemon", "cleanup",
			fmt.Sprintf("delivery=%d tasks=%d reload-markers=%d", deliveryCleaned, tasksCleaned, reloadCleaned))
	}
}

// Disk-pressure alert cooldowns, in seconds.
//
// The two differ because an alert nobody can act on is pure noise: when cleanup
// freed something, the condition is actionable and worth repeating sooner; when
// it freed nothing, the operator can do nothing with a repeat, so it is held
// back six times longer. Before any cooldown existed, an unactionable repeat
// every 60s produced 813 of the last 1000 lifecycle entries and evicted the
// history needed to diagnose overnight incidents.
const (
	diskPressureCooldownEffective   int64 = 600  // cleanup freed something
	diskPressureCooldownIneffective int64 = 3600 // cleanup freed nothing
)

// shouldAlertDiskPressure decides whether a disk-pressure alert fires now.
//
// Extracted as a pure function so "alerts once, not every cycle" is testable
// without calling CheckDiskPressure — which runs CleanupStale and would delete
// other muxcode sessions' /tmp artifacts on the machine running the test.
//
// seen distinguishes "never alerted" from "alerted at epoch 0": with lastTS
// defaulting to 0, an unseen key and a 1970 timestamp are indistinguishable,
// and the first alert for a role must always fire.
func shouldAlertDiskPressure(lastTS, now int64, seen, ineffective bool) bool {
	if !seen {
		return true
	}
	cooldown := diskPressureCooldownEffective
	if ineffective {
		cooldown = diskPressureCooldownIneffective
	}
	return now-lastTS >= cooldown
}

// checkDiskPressure checks /tmp for genuine pressure every 60 seconds and, when
// found, runs progressive cleanup and alerts the edit agent.
//
// Pressure is decided by bus.TmpPressure — absolute free headroom and muxcode's
// own footprint — not by the volume's percent-used.
// MUXCODE_TMP_CLEANUP_THRESHOLD is now only an on/off switch (0 disables).
//
// A cycle is ineffective when it freed no byte, the stale stage's included
// (diskPressureFreed); its row names the three largest counted paths. Three
// such cycles in a row log `disk-pressure-unclearable` once and hold the
// ladder — no cleanup, row or alert — until the footprint moves or
// MUXCODE_DISK_PRESSURE_BACKOFF passes (diskPressureBackoff, MUX-160).
func (d *Daemon) checkDiskPressure() {
	if bus.TmpCleanupThreshold() == 0 {
		return
	}

	now := time.Now().Unix()
	if now-d.lastDiskPressureCheck < 60 {
		return
	}
	d.lastDiskPressureCheck = now

	ceiling := bus.DiskPressureBackoffSecs()
	if d.diskBackoff.active {
		pressured, _, footprint := tmpPressureFn()
		if !pressured {
			d.diskBackoff = diskPressureBackoff{}
			return
		}
		if d.diskBackoff.holds(footprint, now, ceiling) {
			return
		}
	}

	result, err := checkDiskPressureFn(d.session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [disk] check failed: %v\n", err)
	}
	if result == nil {
		if err == nil {
			d.diskBackoff = diskPressureBackoff{}
		}
		return
	}
	d.handleDiskPressureResult(result, now, ceiling)
}

// handleDiskPressureResult accounts one pressure cycle — row, back-off,
// unclearable event, alert. It takes a partial result too: a stage that fails
// to remove something returns what it did alongside its error, and dropping
// that cycle let a persistent removal error retry every 60 s without ever
// reading as unclearable (MUX-160 review).
func (d *Daemon) handleDiskPressureResult(result *bus.DiskPressureResult, now, ceiling int64) {
	ts := time.Now().Format("15:04:05")

	staleCleaned := 0
	if result.StaleResult != nil {
		staleCleaned = result.StaleResult.TotalItems()
	}
	claudeCleaned := 0
	if result.ClaudeResult != nil {
		claudeCleaned = len(result.ClaudeResult.Sessions)
	}
	artifactCleaned := 0
	if result.ArtifactResult != nil {
		artifactCleaned = len(result.ArtifactResult.Paths)
	}
	goCacheCleaned := 0
	if result.GoCacheResult != nil {
		goCacheCleaned = len(result.GoCacheResult.Paths)
	}
	totalFreed := diskPressureFreed(result)
	top := bus.FormatFootprintEntries(result.TopPaths)

	fmt.Printf("  %s  Disk pressure: /tmp free %s, muxcode footprint %s (volume %d%%) — cleaned %d stale, %d Claude sessions, %d build artifact(s), %d Go cache (%s)\n",
		ts, formatDaemonBytes(result.FreeBytes), formatDaemonBytes(result.FootprintBytes),
		result.UsagePct, staleCleaned, claudeCleaned, artifactCleaned, goCacheCleaned,
		formatDaemonBytes(totalFreed))

	alertKey := "disk-pressure:/tmp"
	ineffective := totalFreed == 0
	lastTS, seen := d.lastAlertKey[alertKey]
	alerting := shouldAlertDiskPressure(lastTS, now, seen, ineffective)

	// Write the lifecycle warn only when the condition is actionable or newly
	// alerted. An unactionable repeat every 60s produced 813 of the last 1000
	// lifecycle entries, and since the log rotates at 1000, that spam evicted
	// the very history needed to diagnose overnight incidents.
	if alerting || !ineffective {
		bus.LogLifecycle(d.session, "warn", "daemon", "disk-pressure",
			fmt.Sprintf("/tmp free=%s footprint=%s volume=%d%% stale=%d claude=%d artifacts=%d gocache=%d freed=%s top=%s",
				formatDaemonBytes(result.FreeBytes), formatDaemonBytes(result.FootprintBytes),
				result.UsagePct, staleCleaned, claudeCleaned, artifactCleaned, goCacheCleaned,
				formatDaemonBytes(totalFreed), top))
	}
	if d.diskBackoff.record(totalFreed, result.FootprintBytes, now) {
		bus.LogLifecycle(d.session, "warn", "daemon", "disk-pressure-unclearable",
			fmt.Sprintf("%d cycles under pressure freed 0 B; footprint=%s top=%s — cleanup held until the footprint moves, re-checked every %ds",
				unclearableCycles, formatDaemonBytes(result.FootprintBytes), top, ceiling))
	}

	if alerting {
		d.lastAlertKey[alertKey] = now

		payload := fmt.Sprintf(
			"/tmp disk pressure: %s free, muxcode footprint %s (volume %d%% used). Cleaned: %d muxcode artifact(s), %d Claude Code session(s), %d build artifact dir(s), %d Go build cache (%s freed).",
			formatDaemonBytes(result.FreeBytes), formatDaemonBytes(result.FootprintBytes),
			result.UsagePct, staleCleaned, claudeCleaned, artifactCleaned, goCacheCleaned,
			formatDaemonBytes(totalFreed),
		)
		msg := bus.NewMessage("daemon", "edit", "event", "disk-pressure", payload, "")
		if err := bus.Send(d.session, msg); err != nil {
			fmt.Fprintf(os.Stderr, "  [disk] failed to send alert: %v\n", err)
			return
		}
		// Don't Notify() — disk-pressure is an event, not a request. The agent
		// will see it next time it checks inbox. Notifying directly force-wakes
		// the agent for something it can't fix, burning context repeatedly.
		d.refreshInboxSizes()
	}
}

// tmuxLoadCheckSecs paces the tmux server load check: an lsof of the server
// per pass, and panes accrue over minutes, not seconds.
const tmuxLoadCheckSecs int64 = 60

// checkTmuxLoad warns edit before the tmux server runs out of open files and
// ends an exhaustion episode once the load falls back (bus.TmuxLoadWatch,
// MUX-254). The server is shared by every session on it, so each session's
// daemon tells its own edit.
func (d *Daemon) checkTmuxLoad() {
	now := time.Now().Unix()
	if now-d.lastTmuxLoadCheck < tmuxLoadCheckSecs {
		return
	}
	d.lastTmuxLoadCheck = now
	d.tmuxLoadWatch.Check(d.session, now)
}

// autoClearCheckSecs throttles the auto-clear scan; with a default 60s quiet
// window, finer-grained checks buy nothing.
const autoClearCheckSecs int64 = 15

// checkAutoClear injects /clear into enrolled episodic agents once their work
// completes (MUX-103). Enrollment is explicit via MUXCODE_AUTO_CLEAR_ROLES
// (default empty = off). A clear fires exactly once per completed task: the
// per-role marker written by ClearAgent gates re-fire across poll cycles, and
// a failing guard in AutoClearEligible (pending inbox, in-flight task, reload,
// busy pane) postpones to a later cycle rather than cancelling — the trigger
// stays armed until the marker records a clear.
func (d *Daemon) checkAutoClear() {
	roles := bus.AutoClearRoles()
	if len(roles) == 0 {
		return
	}
	now := time.Now().Unix()
	if now-d.lastAutoClearCheck < autoClearCheckSecs {
		return
	}
	d.lastAutoClearCheck = now

	quiet := bus.AutoClearQuietSecs()
	for _, role := range roles {
		due, completed := bus.AutoClearDue(d.session, role, now, quiet)
		if !due {
			continue
		}
		if ok, _ := bus.AutoClearEligible(d.session, role); !ok {
			continue
		}
		trigger := fmt.Sprintf("task-completed-%ds-ago", now-completed)
		if err := bus.ClearAgent(d.session, role, "daemon", trigger); err != nil {
			fmt.Fprintf(os.Stderr, "  [auto-clear] %s: %v\n", role, err)
			continue
		}
		fmt.Printf("  %s  Auto-clear: %s (%s)\n", time.Now().Format("15:04:05"), role, trigger)
	}
}

// promptAgentRestartCoolSecs gates prompt-agent (re)starts. The harness
// writes its own PID marker only once its loop is up, so a liveness probe
// right after a start reads "dead" and would double-launch; the cooldown
// covers that gap, and also stops a crash loop (e.g. Ollama down) from
// spawning a fresh process every poll tick.
const promptAgentRestartCoolSecs int64 = 60

// checkPromptAgent supervises the headless prompt-agent (MUX-109). No
// pane hosts it, so none of the pane-based machinery sees it — the daemon
// owns start and restart. Alert-free by design: start failures go to the
// lifecycle log and retry after the cooldown instead of paging edit every
// tick; a persistent failure surfaces through Ollama health, not here.
// checkTmuxSocket records the session's tmux server once per daemon run
// (bus.RecordTmuxSocket), retrying each poll until the session exists.
// sessionGoneCheckInterval paces checkSessionGone, which bounds how long a
// closed session's processes outlive it.
const sessionGoneCheckInterval = 10 * time.Second

// checkSessionGone ends this daemon once its own session is positively gone
// from the tmux server it recorded (bus.SessionPositivelyGone), first reaping
// the session's other processes — monitor, listeners, harness, webhook, proc
// groups — on the reaper's proofs (MUX-184). It is the road for a session
// closed with no close hook to run: the tmux server killed or crashed, where
// before the daemon and its harness ran on until some later launch's sweep.
// Checked only once this run has seen the session (tmuxSocketRecorded) — at a
// launch the daemon starts before its session exists. MUXCODE_ORPHAN_REAP=0
// turns it off with the launch sweep.
func (d *Daemon) checkSessionGone() {
	if bus.OrphanReapDisabled() || !d.tmuxSocketRecorded || time.Since(d.lastSessionGoneCheck) < sessionGoneCheckInterval {
		return
	}
	d.lastSessionGoneCheck = time.Now()
	if !bus.SessionPositivelyGone(d.session) {
		return
	}
	d.childMu.Lock()
	d.stopping = true
	bus.StopOwnChild(d.harness, shutdownHarnessGrace)
	rep := bus.ReapOrphans(bus.ReapOptions{LogSession: d.session, Sessions: []string{d.session}})
	bus.LogLifecycle(d.session, "info", "daemon", "daemon-session-gone",
		fmt.Sprintf("tmux session gone from its server: reaped %d process(es), %d failed, %d unproven; exiting", len(rep.Reaped), len(rep.Failed), len(rep.Unproven)))
	if d.unlockInstance != nil {
		d.unlockInstance()
	}
	os.Exit(0)
}

// checkSessionRenamed reports a `tmux rename-session` of this daemon's own
// session (MUX-231): its recorded session id listed under a new name. The
// daemon is the one process that survives a rename, so detection is its poll
// — no tmux hook to install. It needs no recording from this run: CheckSession
// reads the session id preserved in tmux.socket, which a daemon started while
// the session is renamed cannot re-record under the old name. A rename writes
// one session-renamed row and sends edit one alert with the remedy, once per
// rename — the reported name is kept on disk (ReadRenamedState), so a restart
// mid-rename neither repeats the alert nor loses the rename back: pane targets,
// Notify and deliver still address the old name, so the session is supervised
// but not deliverable until renamed back. A rename back writes
// session-renamed-back and clears every role's notified markers, so
// checkIdleAgents re-wakes what queued meanwhile — it was marked notified
// when the wake-up could not reach the pane.
func (d *Daemon) checkSessionRenamed() {
	if time.Since(d.lastRenameCheck) < sessionGoneCheckInterval {
		return
	}
	d.lastRenameCheck = time.Now()
	live := bus.CheckSession(d.session)
	reported := bus.ReadRenamedState(d.session)
	switch {
	case live.RenamedTo != "" && live.RenamedTo != reported:
		if err := bus.WriteRenamedState(d.session, live.RenamedTo); err != nil {
			bus.LogLifecycle(d.session, "warn", "daemon", "session-renamed-state-failed", err.Error())
		}
		remedy := bus.RenameRemedy(d.session, live.RenamedTo)
		bus.LogLifecycle(d.session, "warn", "daemon", "session-renamed",
			fmt.Sprintf("%s → %s; wake-ups and deliver wait on: %s", d.session, live.RenamedTo, remedy))
		alert := fmt.Sprintf("tmux session %s was renamed to %s. Its panes, bus directory and pane targets still carry %s, so agents are not woken and deliver cannot reach them until it is renamed back: %s",
			d.session, live.RenamedTo, d.session, remedy)
		_ = bus.SendNoCC(d.session, bus.NewMessage("daemon", "edit", "event", "session-renamed", alert, ""))
	case live.Present && reported != "":
		bus.LogLifecycle(d.session, "info", "daemon", "session-renamed-back",
			fmt.Sprintf("%s → %s; re-waking queued messages", reported, d.session))
		if err := bus.WriteRenamedState(d.session, ""); err != nil {
			bus.LogLifecycle(d.session, "warn", "daemon", "session-renamed-state-failed", err.Error())
		}
		for _, role := range bus.KnownRoles {
			bus.ClearNotifiedIDs(d.session, role)
			bus.ClearNotifiedSize(d.session, role)
		}
	}
}

func (d *Daemon) checkTmuxSocket() {
	if !d.tmuxSocketRecorded {
		d.tmuxSocketRecorded = bus.RecordTmuxSocket(d.session)
	}
}

func (d *Daemon) checkPromptAgent() {
	if !bus.PromptAgentEnabled() {
		return
	}
	now := time.Now().Unix()
	if now-d.lastPromptAgentStart < promptAgentRestartCoolSecs {
		return
	}
	if bus.PromptAgentAlive(d.session) {
		return
	}
	d.childMu.Lock()
	defer d.childMu.Unlock()
	if d.stopping {
		return
	}
	d.lastPromptAgentStart = now
	p, err := bus.StartPromptAgentProcess(d.session)
	if err != nil {
		bus.LogLifecycle(d.session, "warn", "daemon", "prompt-agent-start-failed", err.Error())
		return
	}
	d.harness = p
	bus.LogLifecycle(d.session, "info", "daemon", "prompt-agent-start",
		fmt.Sprintf("headless prompt-agent started (pid %d)", p.Pid))
	fmt.Printf("  %s  Prompt-agent started (pid %d)\n", time.Now().Format("15:04:05"), p.Pid)
}

// branchTimeFlushSecs is how often accrued in-memory branch time is written to
// the ledger (also flushed on branch change and on pause).
const branchTimeFlushSecs int64 = 60

// branchTimeIdleSecs returns how long the session may go without user input
// (tmux client activity) before branch-time treats it as idle and pauses
// accumulation — so time spent away from the keyboard is not counted even while
// the session stays attached. Configurable via MUXCODE_BRANCH_TIME_IDLE_SECS;
// 0 disables idle detection (revert to attach-only). Default 300s (5 minutes).
func branchTimeIdleSecs() int64 {
	if v := os.Getenv("MUXCODE_BRANCH_TIME_IDLE_SECS"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return 300
}

// checkBranchTime accumulates active working time onto the current git branch.
// It runs every poll (reusing the daemon cadence, no separate ticker). Time
// accrues while the user is active (attached and typing within branchTimeIdleSecs)
// OR a worker agent is producing output — an agent working on the branch is
// productive time even when the user is only watching, is away while agents run,
// or has detached a background session whose agents keep working. When neither is
// true (idle at the keyboard with idle agents, or detached with idle agents) the
// clock pauses. Time is only tracked on feature branches: shared integration
// branches (main/master by default, configurable via MUXCODE_BRANCH_TIME_IGNORE)
// are skipped — except while a main-working loop run (55 or 57) holds an active spec,
// when they accrue to that spec's ship branch (bus.BranchTimeTarget, MUX-251).
// A failed or cancelled run, or a cleared spec, ends that on the next tick.
//
// To keep the hot path cheap, per-tick deltas are accrued in memory and flushed
// to the ledger at most once per branchTimeFlushSecs (or on a branch change /
// pause). The per-tick delta is capped at 2× the poll interval so a laptop sleep
// or clock change cannot inject spurious hours, and a branch change flushes the
// prior branch before resetting the baseline so time never bleeds across branches.
//
// Git state is resolved from the session's own directory, never the daemon's
// process working directory: `muxcode upgrade-daemons` relaunches daemons with a
// detached exec that inherits the caller's cwd, so a build run in another repo
// leaves this daemon sitting in a foreign checkout — attributing time to the
// wrong repo, or silently stopping when that checkout is on main. A tick is
// skipped outright when the session directory cannot be resolved, rather than
// falling back to cwd; pending time survives and the next delta stays bounded by
// the clock-jump cap.
//
// Disable with MUXCODE_BRANCH_TIME_DISABLE=1.
func (d *Daemon) checkBranchTime() {
	if os.Getenv("MUXCODE_BRANCH_TIME_DISABLE") == "1" {
		return
	}

	now := time.Now().Unix()

	// Time accrues while the user is active (a client is attached and they've
	// typed within the idle window) OR a worker agent is producing output — work
	// on the branch counts even when the user is only watching, is away while
	// agents run, or has detached a background session with agents still working.
	// When neither is true the session is genuinely idle: flush and reset the
	// baseline so the paused gap isn't back-counted on return.
	// SessionIdleSeconds returns -1 when no client is attached (detached).
	idle := bus.SessionIdleSeconds(d.session)
	idleMax := branchTimeIdleSecs()
	if !bus.BranchTimeUserActive(idle, idleMax) && !bus.AnyAgentWorking(d.session) {
		d.flushBranchTime()
		d.lastBranchTick = 0
		return
	}

	repoDir := bus.SessionRepoDir(d.session)
	if repoDir == "" {
		return // unresolvable session dir — never fall back to cwd, see doc comment
	}
	branch := bus.BranchTimeTarget(d.session, bus.CurrentBranchIn(repoDir))
	if branch == "" {
		d.flushBranchTime()
		d.lastBranchTick = 0
		d.lastBranch = ""
		return
	}

	// First observation, or a branch switch: flush the prior branch's pending
	// time, then (re)set the baseline. We only count time between two consecutive
	// same-branch observations.
	if d.lastBranchTick == 0 || branch != d.lastBranch {
		d.flushBranchTime()
		d.lastBranchTick = now
		d.lastBranch = branch
		d.lastBranchFlush = now
		return
	}

	delta := now - d.lastBranchTick
	d.lastBranchTick = now
	if delta > 0 {
		maxDelta := int64(d.pollInterval.Seconds()) * 2
		if maxDelta <= 0 {
			maxDelta = 2
		}
		if delta > maxDelta {
			delta = maxDelta // clock-jump guard
		}
		d.branchTimePending += delta
	}

	// Flush periodically.
	if now-d.lastBranchFlush >= branchTimeFlushSecs {
		d.flushBranchTime()
		d.lastBranchFlush = now
	}
}

// flushBranchTime writes the accrued in-memory branch time to the ledger,
// attributing it to d.lastBranch, and resets the pending counter. A no-op when
// nothing is pending.
//
// The repo key is resolved once and cached, and only ever from an explicitly
// resolved session directory. RepoKeyIn("") would fall back to the process
// working directory, and because the key is cached for the daemon's lifetime,
// a single transient tmux failure would pin a foreign repo key permanently —
// writing this session's time into an unrelated repo's ledger with no way to
// self-correct. An unresolved key leaves the time pending for a later flush.
func (d *Daemon) flushBranchTime() {
	if d.branchTimePending <= 0 || d.lastBranch == "" {
		d.branchTimePending = 0
		return
	}
	if d.branchTimeRepoKey == "" {
		if dir := bus.SessionRepoDir(d.session); dir != "" {
			d.branchTimeRepoKey = bus.RepoKeyIn(dir)
		}
	}
	if d.branchTimeRepoKey == "" {
		return // not resolvable as a repo — keep pending for a later flush
	}
	pending := d.branchTimePending
	// Per-tick deltas were already capped; the sum is trusted, so no extra cap.
	total, err := bus.AccumulateBranchTime(d.branchTimeRepoKey, d.lastBranch, pending, 0)
	if err != nil {
		if !d.branchTimeErrLogged {
			d.branchTimeErrLogged = true
			fmt.Fprintf(os.Stderr, "  [branch-time] flush failed: %v\n", err)
		}
		return // keep pending; retry next flush
	}
	d.branchTimeErrLogged = false
	d.branchTimePending = 0
	if !d.branchTimeInit {
		d.branchTimeInit = true
		bus.LogLifecycle(d.session, "info", "daemon", "branch-time",
			fmt.Sprintf("tracking %s (%s)", d.lastBranch, bus.FormatDuration(total)))
	}
}

// formatDaemonBytes is a simple bytes formatter for daemon log lines.
func formatDaemonBytes(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	kb := float64(b) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.0f KB", kb)
	}
	mb := kb / 1024
	return fmt.Sprintf("%.1f MB", mb)
}
