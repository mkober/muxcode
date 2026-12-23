package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Graph executor — the daemon's checkGraphRuns() tick calls StepGraphRuns
// each poll; everything here derives from the persisted run store, so a
// daemon restart resumes runs exactly where the store says they are.
//
// Outcome model (honors the console-history provenance doctrine), in
// precedence order: a response action of "error" or a task timeout is a
// failure; an authoritative history row (real exit code) for the target
// role is the verdict; failing both, an `EXIT=<n>` sentinel in the
// response body is. Anything else is "unknown".
//
// The sentinel exists because only hook-supporting providers write
// authoritative rows: on Codex or OpenCode every send node would
// otherwise derive "unknown" and stall its run on a human approval it
// should never have needed. It is self-reported and so ranks below a
// hook-recorded row, but it is still a real exit code rather than prose
// a reader has to interpret.
//
// An unknown outcome routes an explicit "unknown" edge when one exists,
// and otherwise holds for approval rather than assuming success — except
// where every successor is a human gate, which would ask anyway.

// graphSender is the bus identity graph-originated sends carry.
// NormalizeBusRole maps it to edit for reply routing, same as other
// daemon-originated traffic.
const graphSender = "daemon"

// graphSpawnFn starts a FRESH worker for spawn/map nodes and stamps it
// with its run and node, the ownership reuse reads. Package variable so unit tests can run
// graphs without tmux — StartSpawn creates real tmux windows. Reuse of an
// existing worker is acquireSpawnWorker's job, deliberately outside this
// seam so tests that stub it still exercise the reuse decision. The key
// is stamped after StartSpawn returns so its CLI-shared signature stays
// put; a failed stamp only disables reuse for this one worker, degrading
// to the pre-MUX-131 fresh-start-per-iteration behavior. seedID, when set,
// is the id the seed is sent under (StartSpawnOwned).
var graphSpawnFn = func(session, role, task, owner, runID, nodeID, seedID string) (string, error) {
	// Ownership rides the entry from birth (StartSpawnOwned) — a
	// post-creation stamp had a race window and a swallowed error path.
	entry, err := StartSpawnOwned(session, role, task, owner, false, runID, nodeID, seedID)
	if err != nil {
		return "", err
	}
	return entry.SpawnRole, nil
}

// acquireSpawnWorker is the one road to a graph worker, so a run holds one
// worker for all its spawn and map nodes (MUX-195; MUX-131 Defect B fixed
// the per-iteration case, three workers for one task). In order:
//
//  1. the run's own live worker of the base role is reserved and reseeded —
//     implement and fix share it, and the reservation moves its NodeID with
//     the seed id (reserveRunWorker);
//  2. else the session's idle worker of the base role, released by a
//     finished run or an agent, is adopted (adoptIdleWorker);
//  3. else a fresh worker is launched within SpawnMaxWorkers — the slot is
//     reserved before the launch (StartSpawnOwned); at the cap the error
//     wraps errSpawnCap and the caller waits as for a busy worker.
//
// A run worker another of the run's nodes still holds is never seeded over:
// the error wraps errRunWorkerBusy and the caller defers the dispatch. That
// holds whenever exclude is empty; exclude names workers already holding
// other lanes of the same map, whose template declared workers: N, so an
// extra lane falls through to steps 2 and 3 instead. A reseed or adoption
// failure falls through too — a fresh worker beats a wedged node — but a
// failed reseed first stops the run's worker, already re-reserved for the
// new seed, and reports an error if that stop fails: falling through over a
// live worker would leave the run two. Every cold start skipped is a full
// boot of the agent definition and context saved.
//
// Graph workers are never isolated in their own worktree. Worktrees are
// cut with `git worktree add --detach HEAD`, so a fix node — whose whole
// job is repairing what the previous node just wrote — was handed a tree
// that could not contain that work, the phase commit being several nodes
// downstream. Observed live 2026-09-03: a fix worker found the file it
// was spawned to repair absent from its own worktree, while build ran in
// a third tree again. Workers run in the session checkout instead, the
// one tree build, test, review and commit already operate on, which is
// what removes the need to harvest anything between nodes.
func acquireSpawnWorker(session, runID, nodeID, role, task string, exclude ...string) (string, error) {
	return acquireSeededWorker(session, runID, nodeID, role, task, "", exclude...)
}

// acquireSeededWorker is acquireSpawnWorker with the seed's id chosen by the
// caller (seedID; generated when empty), so a caller that persisted it before
// dispatching can find the worker it went to after a restart — whichever of
// the three roads took it.
func acquireSeededWorker(session, runID, nodeID, role, task, seedID string, exclude ...string) (string, error) {
	if seedID == "" {
		seedID = NewMsgID(graphSender)
	}
	spec := ReadActiveSpec(session)
	prev, err := reserveRunWorker(session, runID, nodeID, role, exclude, func(e *SpawnEntry) {
		e.NodeID, e.SeedMsgID, e.Task, e.Spec = nodeID, seedID, task, spec
		oweNotice(e, seedID)
	})
	switch {
	case err == nil:
		spawnAdvanceWorktreeFn(session, prev)
		msg := NewMessage(graphSender, prev.SpawnRole, "request", "spawn-task", task, "")
		msg.ID = seedID
		if _, err := sendSpawnSeed(session, prev, msg); err != nil {
			if _, stopErr := stopSpawnRole(session, prev.SpawnRole); stopErr != nil {
				LogLifecycle(session, "warn", "daemon", "graph-spawn-reuse-failed",
					fmt.Sprintf("%s: %s reseed of %s failed (%v) and it could not be stopped (%v) — not starting a second worker", runID, nodeID, prev.SpawnRole, err, stopErr))
				return "", fmt.Errorf("reseed of %s failed (%v) and stopping it failed: %w", prev.SpawnRole, err, stopErr)
			}
			LogLifecycle(session, "warn", "daemon", "graph-spawn-reuse-failed",
				fmt.Sprintf("%s: %s reseed of %s failed (%v) — worker stopped, starting fresh", runID, nodeID, prev.SpawnRole, err))
			break
		}
		LogLifecycle(session, "info", "daemon", "graph-spawn-reuse",
			fmt.Sprintf("%s: %s reused worker %s (last node %s)", runID, nodeID, prev.SpawnRole, prev.NodeID))
		return prev.SpawnRole, nil
	case errors.Is(err, errRunWorkerBusy) && len(exclude) == 0:
		return "", err
	case !errors.Is(err, errNoRunWorker) && !errors.Is(err, errRunWorkerBusy):
		LogLifecycle(session, "warn", "daemon", "graph-spawn-reuse-failed",
			fmt.Sprintf("%s: %s run worker lookup failed (%v) — trying the idle pool", runID, nodeID, err))
	}
	id, ok, err := adoptIdleWorker(session, runID, nodeID, role, task, unusedSeedID(session, seedID))
	if err != nil {
		return "", err
	}
	if ok {
		return id, nil
	}
	return graphSpawnFn(session, role, task, graphSender, runID, nodeID, unusedSeedID(session, seedID))
}

// unusedSeedID returns seedID unless a registry entry already carries it —
// a road that failed after reserving it keeps it — and a fresh id then: a
// seed id names one worker's task, and two entries sharing one would read
// each other's answer as their own.
func unusedSeedID(session, seedID string) string {
	entries, _ := ReadSpawnEntries(session)
	for _, e := range entries {
		if e.SeedMsgID == seedID {
			return NewMsgID(graphSender)
		}
	}
	return seedID
}

// adoptIdleWorker hands the session's idle worker of a base role to a run
// and reports the worker it seeded, with adoptWorkerFor's error contract.
// Only a worker without a worktree qualifies: graph workers run in the
// session checkout (MUX-178).
func adoptIdleWorker(session, runID, nodeID, role, task, seedID string) (string, bool, error) {
	cand, ok := findIdleWorker(session, role, false)
	if !ok {
		return "", false, nil
	}
	return adoptWorker(session, cand, runID, nodeID, task, seedID)
}

// adoptWorker is adoptWorkerFor with a run's node as the new owner.
func adoptWorker(session string, cand SpawnEntry, runID, nodeID, task, seedID string) (string, bool, error) {
	return adoptWorkerFor(session, cand, workerOwner{RunID: runID, NodeID: nodeID, Owner: graphSender}, task, seedID, "graph-spawn-adopt")
}

// unverifiedHoldReason marks a pending approval that an unknown outcome
// parked, distinguishing it from a wait_human gate the graph author declared.
const unverifiedHoldReason = "unverified"

// graphApprovalsDir holds wait_human gate markers for a run:
// <node>.pending while the gate blocks, <node>.approved once released.
func graphApprovalsDir(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "approvals")
}

func graphApprovalPath(session, runID, nodeID, state string) string {
	return filepath.Join(graphApprovalsDir(session, runID), nodeID+"."+state)
}

// UnverifiedHold is a node parked by the unverified hold: finished with an
// unknown outcome, no unknown edge, waiting on a person.
type UnverifiedHold struct {
	NodeID  string
	Message string
	Since   int64 // unix time the hold was raised
}

// ListUnverifiedHolds returns the nodes of a run parked by the unverified
// hold, ordered by node id — os.ReadDir sorts by filename, so the caller
// sorts if it wants them by age.
//
// These are ordinary send nodes, not wait_human gates, and they sit in Done
// rather than Waiting. A queue built from node type and state therefore lists
// none of them, which is how the hold shipped unapprovable from the UI: the
// run stalls with nothing on screen to approve. The reason field is what
// separates them from a wait_human pending marker, which carries no reason.
func ListUnverifiedHolds(session, runID string) []UnverifiedHold {
	return listPendingHolds(session, runID, unverifiedHoldReason)
}

// ListHaltHolds returns the send nodes of a run parked at a halt's gate
// (MUX-243), in ListUnverifiedHolds's shape. They sit in Running, not Waiting,
// so like the unverified hold they are found by their marker's reason alone.
func ListHaltHolds(session, runID string) []UnverifiedHold {
	return listPendingHolds(session, runID, haltHoldReason)
}

// listPendingHolds lists a run's pending markers carrying one of reasons that
// no approval has released yet, for people to read: a marker that outlived its
// hold (pendingStale) or cannot be read is left out. Read only. The executor
// never decides on this listing — see conflictHolds.
func listPendingHolds(session, runID string, reasons ...string) []UnverifiedHold {
	entries, err := os.ReadDir(graphApprovalsDir(session, runID))
	if err != nil {
		return nil
	}
	var holds []UnverifiedHold
	for _, e := range entries {
		nodeID := strings.TrimSuffix(e.Name(), ".pending")
		if nodeID == e.Name() {
			continue
		}
		data, err := os.ReadFile(graphApprovalPath(session, runID, nodeID, "pending"))
		if err != nil {
			continue
		}
		m, err := parsePendingMarker(data)
		if err != nil || !slices.Contains(reasons, m.Reason) || pendingStale(session, runID, nodeID, m) {
			continue
		}
		// An approved marker the daemon has not consumed yet is already released.
		if _, err := os.Stat(graphApprovalPath(session, runID, nodeID, "approved")); err == nil {
			continue
		}
		hold := UnverifiedHold{NodeID: nodeID, Message: m.Message}
		if info, err := e.Info(); err == nil {
			hold.Since = info.ModTime().Unix()
		}
		holds = append(holds, hold)
	}
	return holds
}

// runProvenance says who started a run, for the gate requests an agent reads
// before deciding whether to raise an approval with a person — see
// DescribeRunCreator for the vocabulary and why it exists.
func runProvenance(run *GraphRun) string {
	return "launched by: " + DescribeRunCreator(run.CreatedBy)
}

// ApproveGraphGate releases a wait_human gate. The next executor tick
// moves the node from waiting to done.
//
// The grant records who made it and is announced, so a release is attributable
// after the fact rather than appearing as an unexplained state change, and
// CheckGateApprovalAuthority decides whether it may be made at all.
//
// approved_by comes from BusActorVerified, so an agent that strips AGENT_ROLE
// is still recorded by its ancestry rather than promoted to a person. It
// remains forgeable by writing this marker directly, which is why the daemon
// re-reads approved_by before honouring a release (unverifiedHoldReleased)
// instead of trusting that this refusal was the only road in.
//
// A refusal is logged rather than announced to edit. The attribution belongs in
// the lifecycle log either way, and a refused agent that retries would put one
// message in edit's inbox per attempt.
//
// approved_by is additive: gateApprovalTime reads only approved_at, so markers
// written before this field existed still parse.
//
// The audit row is recorded before the marker is published, and both carry one
// clock reading. Order matters because the daemon may consume a marker on its
// very next tick, and a marker seen before its row reads as forged. The single
// reading matters because gateApprovalHolds pairs the two on the second, and a
// bus send and a log rotation pass sit between the writes — with a reading
// each, a genuine approval that straddled a second boundary was refused as
// forged and purged, returning the user to the same race (MUX-144 Phase 2).
//
// A decision gate or hold refuses a plain approval: its release is an answer
// (ApproveGraphGateWith).
func ApproveGraphGate(session, runID, nodeID string) error {
	return ApproveGraphGateWith(session, runID, nodeID, GateApproval{})
}

// writeGateApproval records actor's release of a gate: the audit row first,
// then the marker, on one clock reading — see ApproveGraphGate for why both.
func writeGateApproval(session, runID, nodeID, actor string) error {
	return writeGateApprovalWith(session, runID, nodeID, actor, GateApproval{})
}

// StepGraphRuns advances every in-flight run one tick, then retries tracker
// notices held back behind another request to plan.
func StepGraphRuns(session string) {
	for _, run := range ScanInFlightGraphRuns(session) {
		if err := StepGraphRun(session, run.ID); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-step-error",
				fmt.Sprintf("%s: %v", run.ID, err))
		}
	}
	retryTrackerNotices(session)
}

// StepGraphRun advances one run a single tick: harvest completions of
// running/waiting nodes, route unrouted finished nodes, dispatch ready
// nodes, then settle the run state if nothing is active. The tick holds
// the run lock throughout (lockGraphRun) and skips while a cancel holds
// it — the next tick reads the run canceling and does nothing. Replies that
// reached a worker's seed after its verdict was recorded are judged first;
// while one that contradicts its verdict is held, nothing is dispatched and the
// run is not settled (MUX-267).
func StepGraphRun(session, runID string) error {
	unlock, err := lockGraphRun(session, runID, 0)
	if errors.Is(err, errGraphRunBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()

	run, err := ReadGraphRun(session, runID)
	if err != nil {
		return err
	}
	if run.State != GraphRunRunning {
		return nil
	}
	g, err := ReadGraphRunGraph(session, runID)
	if err != nil {
		return err
	}
	byID := make(map[string]*Node, len(g.Nodes))
	for i := range g.Nodes {
		byID[g.Nodes[i].ID] = &g.Nodes[i]
	}

	statuses, err := ReadAllNodeStatuses(session, runID)
	if err != nil {
		return err
	}

	retryHoldNotices(session, run.ID)
	unsettled := settleLateReplies(session, run, g)
	for id, st := range statuses {
		n := byID[id]
		if n == nil {
			continue
		}
		switch st.State {
		case GraphNodeRunning:
			harvestRunningNode(session, run, g, n, st)
		case GraphNodeWaiting:
			harvestWaitingNode(session, run, n, st)
		}
	}

	// Re-read after harvest so routing sees fresh terminal states.
	statuses, err = ReadAllNodeStatuses(session, runID)
	if err != nil {
		return err
	}
	routeFinishedNodes(session, run, g, byID, statuses)

	// Routing may have failed the run (failure with no live edge) — a
	// failed run dispatches nothing further.
	if fresh, err := ReadGraphRun(session, runID); err != nil || fresh.State != GraphRunRunning {
		return err
	}

	statuses, err = ReadAllNodeStatuses(session, runID)
	if err != nil {
		return err
	}
	if parked := verdictConflictParked(session, run); parked || unsettled {
		return nil
	}
	for id, st := range statuses {
		if st.State == GraphNodeReady {
			dispatchNode(session, run, g, byID[id], st)
		}
	}

	settleRun(session, run)
	return nil
}

// guardAllowsDispatch evaluates a node's dispatch-time guard: true means
// dispatch proceeds; a decline finishes the node as failed so the run
// stops before any downstream mutation. Why guards are daemon-side: see
// knownNodeGuards.
func guardAllowsDispatch(session string, run *GraphRun, n *Node) bool {
	switch n.Guard {
	case GuardSpecComplete:
		return specCompleteGuardAllows(session, run, n)
	case GuardPhaseComplete:
		return phaseCompleteGuardAllows(session, run, n)
	case GuardPhaseProgress:
		return phaseProgressGuardAllows(session, run, n)
	}
	return true
}

// activeSpecFile resolves the active spec pointer to an absolute path
// through ResolveSpecPath, the single pointer boundary — the pointer is
// agent-written data, and every caller here goes on to read the file it
// names, so a pointer that cannot be proven inside the repo must never
// resolve (review must-fix 2026-09-01: absolute pointers used to be
// followed unconditionally, bypassing the boundary entirely).
//
// The four states are distinct and none may collapse into another:
// ok=true resolves; transient=true means the repo dir was unresolvable
// this tick, so containment is unprovable either way (caller postpones —
// the node stays ready to retry); refused=true means the repo dir IS
// known and the pointer resolves outside it (caller fails loudly — a
// refused pointer reading as "unset" would make the close-spec guard
// pass through and close out against nothing); all-false means no
// active spec is set.
func activeSpecFile(session string) (path string, ok, transient, refused bool) {
	path, _, ok, transient, refused = activeSpecRepo(session)
	return path, ok, transient, refused
}

// activeSpecRepo is activeSpecFile plus the repo dir it resolved against
// (set only when ok or refused), so a caller reading the repo again sees the
// same observation rather than a second tmux lookup.
func activeSpecRepo(session string) (path, repo string, ok, transient, refused bool) {
	specRel := ReadActiveSpec(session)
	if specRel == "" {
		return "", "", false, false, false
	}
	repo = SessionRepoDir(session)
	if repo == "" {
		return "", "", false, true, false
	}
	full := ResolveSpecPath(repo, specRel)
	if full == "" {
		return "", repo, false, false, true
	}
	return full, repo, true, false, false
}

// specCompleteGuardAllows blocks dispatch while the active spec has ANY
// open checkbox items. No active spec passes through — blocking there
// would make the node inert (MUX-114 criterion). A set-but-unreadable
// spec declines loudly: closing out against an unreadable spec is as
// wrong as closing an open one.
func specCompleteGuardAllows(session string, run *GraphRun, n *Node) bool {
	path, ok, transient, refused := activeSpecFile(session)
	if transient {
		return false // node stays ready, retried next tick
	}
	if refused {
		finishNode(session, run, n, OutcomeFailure,
			"spec-complete guard: active spec pointer resolves outside the repo — refusing to read it")
		return false
	}
	if !ok {
		return true
	}
	count, names, err := SpecOpenItems(path)
	if err != nil {
		finishNode(session, run, n, OutcomeFailure,
			fmt.Sprintf("spec-complete guard: cannot read active spec: %v", err))
		return false
	}
	if count > 0 {
		declineGuard(session, run, n, fmt.Sprintf("spec-complete guard declined: %d open items: %s",
			count, summarizeOpenItems(names, 5)))
		return false
	}
	return true
}

// phaseCompleteGuardAllows blocks dispatch while the phase named in the
// run's intent still has open items in the active spec. No phase in the
// intent, or no active spec, passes through — the guard scopes a ship to
// what the run claimed to deliver, nothing more (user decision
// 2026-08-28: a full-spec guard would block every partial-phase ship).
// A pass on the intent's phase while the spec's lowest open phase is
// another is still a pass, but logs graph-guard-phase-mismatch: the worker
// was handed that other phase (MUX-143 Defect B, warn not refuse).
func phaseCompleteGuardAllows(session string, run *GraphRun, n *Node) bool {
	phase, named := intentPhaseNumber(run.Intent)
	if !named {
		return true
	}
	if phase == 0 {
		logPhaseZeroPassThrough(session, run, n)
		return true
	}
	path, ok, transient, refused := activeSpecFile(session)
	if transient {
		return false // node stays ready, retried next tick
	}
	if refused {
		finishNode(session, run, n, OutcomeFailure,
			"phase-complete guard: active spec pointer resolves outside the repo — refusing to read it")
		return false
	}
	if !ok {
		return true
	}
	count, names, err := SpecPhaseOpenItems(path, phase)
	if err != nil {
		finishNode(session, run, n, OutcomeFailure,
			fmt.Sprintf("phase-complete guard: cannot read active spec: %v", err))
		return false
	}
	if count > 0 {
		declineGuard(session, run, n, fmt.Sprintf("phase-complete guard declined: Phase %d has %d open items: %s",
			phase, count, summarizeOpenItems(names, 5)))
		return false
	}
	if current, found, err := SpecCurrentPhase(path); err == nil && found && current.Number != phase {
		LogLifecycle(session, "warn", "daemon", "graph-guard-phase-mismatch",
			fmt.Sprintf("%s: %s — phase-complete guard passed on the intent's Phase %d while the spec's lowest open phase is %q, the phase the worker was given",
				run.ID, n.ID, phase, current.Title))
	}
	return true
}

// logPhaseZeroPassThrough records, as graph-guard-phase-mismatch, a
// phase-complete guard passing a Phase 0 intent through unchecked while the
// spec's lowest open phase is another — the pass-through is the guard's
// policy for Phase 0, so the row claims no item check (MUX-143).
func logPhaseZeroPassThrough(session string, run *GraphRun, n *Node) {
	path, ok, _, _ := activeSpecFile(session)
	if !ok {
		return
	}
	if current, found, err := SpecCurrentPhase(path); err == nil && found && current.Number != 0 {
		LogLifecycle(session, "warn", "daemon", "graph-guard-phase-mismatch",
			fmt.Sprintf("%s: %s — phase-complete guard passed the intent's Phase 0 through unchecked while the spec's lowest open phase is %q, the phase the worker was given",
				run.ID, n.ID, current.Title))
	}
}

// phaseProgressGuardAllows blocks a per-phase commit that would ship no
// newly-completed phase — see phaseCommitReady. The failure edge routes to
// the stuck gate, so a decline is the gate-and-ask trigger, not a dead end
// (MUX-121 decision 4). No active spec declines — never commit blind;
// transient repo-dir postpones.
func phaseProgressGuardAllows(session string, run *GraphRun, n *Node) bool {
	v := phaseCommitReady(session)
	switch {
	case v.transient:
		return false // node stays ready, retried next tick
	case v.refused:
		finishNode(session, run, n, OutcomeFailure,
			"phase-progress guard: active spec pointer resolves outside the repo — refusing to read it")
		return false
	case v.noSpec:
		declineGuard(session, run, n, "phase-progress guard declined: no active spec to verify the phase against")
		return false
	case v.readErr != nil:
		finishNode(session, run, n, OutcomeFailure,
			fmt.Sprintf("phase-progress guard: cannot read active spec: %v", v.readErr))
		return false
	case v.unscoped:
		declineGuard(session, run, n, "phase-progress guard declined: a spec read unscoped is never commit-ready. "+SpecPhasesUnscopedWarning)
		return false
	case !v.ready:
		text := fmt.Sprintf(
			"phase-progress guard declined: %d phases complete in the tree, %d at HEAD — no uncommitted phase is complete, this commit's phase is still open", v.completed, v.atHead)
		if v.hasOpen {
			text += " " + phaseHoldSentence(v.open)
		}
		declineGuard(session, run, n, text)
		return false
	}
	if err := recordCommittedPhase(session, run, n, v.phase); err != nil {
		finishNode(session, run, n, OutcomeFailure,
			fmt.Sprintf("phase-progress guard: cannot record that this commit ships %q: %v — committing would leave a later stage naming another phase", v.phase.Title, err))
		return false
	}
	return true
}

// committedPhase is the phase a phase-progress commit was dispatched to ship,
// recorded as the guard passes. After the commit HEAD holds the phase, so
// phaseCommitReady no longer names it and ${completed_phase} reads "(no
// uncommitted completed phase)"; a stage after the commit names it through
// ${committed_phase}, which reads this record.
//
// The record is bound to the commit node's visit: a record from an earlier lap
// never names the phase of a later one, even if the later write was lost.
type committedPhase struct {
	Node  string `json:"node"`
	Visit int    `json:"visit"`
	Title string `json:"title"`
	At    int64  `json:"at"`
}

func committedPhasePath(session, runID string) string {
	return filepath.Join(filepath.Dir(graphRunPath(session, runID)), "committed-phase.json")
}

// recordCommittedPhase writes the record for n's current visit. A failure is
// returned so the guard withholds the commit rather than ship a phase no later
// stage can name.
func recordCommittedPhase(session string, run *GraphRun, n *Node, phase SpecPhase) error {
	rec := committedPhase{Node: n.ID, Visit: nodeVisit(session, run.ID, n.ID), Title: phase.Title, At: time.Now().Unix()}
	return atomicWriteJSON(committedPhasePath(session, run.ID), rec)
}

// resolveCommittedPhaseText expands ${committed_phase}: the phase the run's
// last phase-progress commit shipped, while that commit's visit is current.
func resolveCommittedPhaseText(session string, run *GraphRun) string {
	unrecorded := "(committed phase unrecorded)"
	if run == nil {
		return unrecorded
	}
	data, err := os.ReadFile(committedPhasePath(session, run.ID))
	var rec committedPhase
	if err != nil || json.Unmarshal(data, &rec) != nil || rec.Title == "" {
		return unrecorded
	}
	if rec.Visit != nodeVisit(session, run.ID, rec.Node) {
		return unrecorded
	}
	return rec.Title
}

// phaseCommitVerdict is the answer to "may this commit ship a phase now?"
// with the spec-pointer states kept distinct (see activeSpecFile) so each
// caller can postpone, fail or decline as its contract demands.
type phaseCommitVerdict struct {
	ready     bool
	transient bool      // repo dir unresolvable this tick — nothing is known
	refused   bool      // spec pointer resolves outside the repo
	noSpec    bool      // no active spec set
	readErr   error     // spec present but unreadable, or HEAD's copy unreadable
	completed int       // phases complete in the working tree
	atHead    int       // phases complete in HEAD's copy of the spec
	phase     SpecPhase // lowest phase complete in the tree but not at HEAD
	unscoped  bool      // the tree's phases were read with no implementation section
	open      SpecPhase // the tree's lowest open phase, when hasOpen
	hasOpen   bool
}

// phaseCommitReady is the one predicate behind the phase-progress guard,
// the spec_phase_committable condition and ${completed_phase}: a phase must
// be complete in the working tree and not complete in HEAD's copy of the
// spec. Sharing it is what keeps the pre-gate check, the guard and the gate's
// wording from ever disagreeing (2026-09-09, run 1788966148: four
// stuck-gates, each preceded by a phase-gate approval the guard withheld).
//
// It once compared the spec's completed-phase count with the commit node's
// fires in this run, two counters in different frames: every fresh run,
// later lap and retry re-credited phases already shipped, and the gate then
// asked to commit "Phase 1" while the run worked on Phase 2 (MUX-183; seen
// again 2026-09-24 on MUX-182 Phase 3). HEAD is the frame that means
// "committed", so the answer needs no run state.
//
// It answers "does a commit ship a phase, and which" — every caller asking
// that must use it, never a phase count. A phase is what parseSpecPhases
// reads — a `### Phase N` under `## Implementation` (MUX-130 decision 2a).
// A spec read unscoped is never commit-ready (the user, 2026-11-27): it is
// still read document-wide for display, but no heading outside an
// implementation section may ship a commit, and the decline gives
// SpecPhasesUnscopedWarning as the reason. A
// phase complete behind an open earlier phase is committable: an
// open box holds the loop through SpecCurrentPhase, not the commit (MUX-130
// decision 1, as MUX-183 left it).
func phaseCommitReady(session string) phaseCommitVerdict {
	var v phaseCommitVerdict
	path, ok, transient, refused := activeSpecFile(session)
	v.transient, v.refused = transient, refused
	if transient || refused {
		return v
	}
	if !ok {
		v.noSpec = true
		return v
	}
	data, err := os.ReadFile(path)
	if err != nil {
		v.readErr = err
		return v
	}
	tree, unscoped := scanSpecPhases(string(data))
	v.unscoped = unscoped
	v.open, v.hasOpen = currentSpecPhase(tree)
	headContent, err := specAtHEADFn(SessionRepoDir(session), path)
	if err != nil {
		v.readErr = fmt.Errorf("read HEAD's copy of the spec: %w", err)
		return v
	}
	head := parseSpecPhases(headContent)
	v.completed, v.atHead = completedPhaseCount(tree), completedPhaseCount(head)
	if v.unscoped {
		return v
	}
	if newly := newlyCompletedPhases(tree, head); len(newly) > 0 {
		v.ready, v.phase = true, newly[0]
	}
	return v
}

// specAtHEADFn returns the spec's content as committed at HEAD. A test seam;
// the default is specAtHEAD.
var specAtHEADFn = specAtHEAD

// specAtHEAD reads the spec as committed at HEAD. It returns "" only when
// nothing of it is verifiably committed: HEAD is unborn, or HEAD holds the
// file under neither its path nor its file name. Every other failure is an
// error, so the gate holds rather than treat an unreadable baseline as an
// empty one and credit every completed phase.
//
// A spec moves through backlog/, drafts/ and completed/ under a stable
// id-bearing file name, so a path absent at HEAD is looked up by file name
// first; without that, moving a committed spec re-credited its shipped
// phases (review must-fix, 2026-09-24). More than one match is ambiguous and
// an error.
func specAtHEAD(repo, path string) (string, error) {
	err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "-q", "HEAD").Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve HEAD: %w", err)
	}
	rel, err := filepath.Rel(repo, path)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	listed, err := exec.Command("git", "-C", repo, "ls-tree", "-r", "--name-only", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("list HEAD: %w", err)
	}
	var byName []string
	for _, f := range strings.Split(strings.TrimSpace(string(listed)), "\n") {
		if f == rel {
			byName = []string{f}
			break
		}
		if pathpkg.Base(f) == pathpkg.Base(rel) {
			byName = append(byName, f)
		}
	}
	switch len(byName) {
	case 0:
		return "", nil
	case 1:
	default:
		return "", fmt.Errorf("spec %s is absent at HEAD and its file name matches %d committed files: %s",
			rel, len(byName), strings.Join(byName, ", "))
	}
	out, err := exec.Command("git", "-C", repo, "show", "HEAD:./"+byName[0]).Output()
	if err != nil {
		return "", fmt.Errorf("read HEAD:%s: %w", byName[0], err)
	}
	return string(out), nil
}

// declineGuard records a guard decline: lifecycle event plus the failed
// node carrying the reason.
func declineGuard(session string, run *GraphRun, n *Node, detail string) {
	LogLifecycle(session, "warn", "daemon", "graph-guard-declined",
		fmt.Sprintf("%s: %s — %s", run.ID, n.ID, detail))
	finishNode(session, run, n, OutcomeFailure, detail)
}

// summarizeOpenItems joins item names for a decline message, truncating
// past limit so the detail line stays bounded.
func summarizeOpenItems(names []string, limit int) string {
	if len(names) <= limit {
		return strings.Join(names, "; ")
	}
	return strings.Join(names[:limit], "; ") + fmt.Sprintf("; … +%d more", len(names)-limit)
}

// interpolateGraphMessage expands run/worker placeholders in a node
// message template. ${current_phase} resolves from the active spec at
// dispatch time, not from the frozen intent — the frozen "Phase N" string
// is what made three runs re-implement a completed phase (MUX-121).
//
// ${spec} is the current name for what the run is driving; ${intent}
// remains accepted so templates written against the old name keep
// working, including any saved outside this repo.
//
// ${output:<node-id>} expands to that node's harvested report. A node's
// findings otherwise reach no one: a worker that records a decision and
// names where it wrote it is answering a dispatch nobody downstream can
// read, so on 2026-09-14 a user's Phase 2 choice reached /tmp and the bus
// but never the plan dispatch that was meant to record it, and the run
// failed on the resulting "not verified". predecessorOutput serves
// conditions, but only across a direct edge — the node that produced the
// finding is usually several edges upstream of the node that needs it.
//
// Like ${current_phase}, this resolves at call time rather than at
// dispatch, so a message carrying it is not stable across a re-run; keep
// it out of nodes whose payload is re-derived for an equality check
// (CheckCommitAuthorityForMessage).
//
// ${committed_phase} is the phase the run's last phase-progress commit shipped
// (recordCommittedPhase), for a stage after that commit — by then
// ${completed_phase} no longer names it.
//
// ${spec_title} is the intent without its launch-time phase (specTitle), for
// whatever names the whole spec — a PR title. ${spec} carried the phase the
// run started on, so PRs #104 and #105 were titled after their Phase 1.
//
// ${tracking_issue} and ${active_story} name the active doc's tracking issue
// and the Jira key its filename starts with, or "none" — never a worker's
// report, which may name items the stage is not about. ${active_subtasks} is
// the comma-joined keys its ## Tracker section maps, or "none".
//
// ${run_id} is the run's id, stable for its life — so a git step can name
// `muxcode graph own-writes ${run_id}` (MUX-264) and its payload still
// re-derives equal, where a list of the run's own writes, which a commit
// changes, would not.
func interpolateGraphMessage(session string, run *GraphRun, msg, item string) string {
	intent := ""
	if run != nil {
		intent = run.Intent
	}
	msg = strings.ReplaceAll(msg, "${spec_title}", specTitle(intent))
	msg = strings.ReplaceAll(msg, "${spec}", intent)
	msg = strings.ReplaceAll(msg, "${intent}", intent)
	if item != "" {
		msg = strings.ReplaceAll(msg, "${item}", item)
	}
	if run != nil {
		msg = strings.ReplaceAll(msg, "${run_id}", run.ID)
	}
	if strings.Contains(msg, "${tracking_issue}") {
		issue := activeDefectIssue(session)
		if issue == "" {
			issue = "none"
		}
		msg = strings.ReplaceAll(msg, "${tracking_issue}", issue)
	}
	if strings.Contains(msg, "${active_story}") {
		story := activeStory(session)
		if story == "" {
			story = "none"
		}
		msg = strings.ReplaceAll(msg, "${active_story}", story)
	}
	if strings.Contains(msg, "${active_subtasks}") {
		subtasks := activeSubtasks(session)
		if subtasks == "" {
			subtasks = "none"
		}
		msg = strings.ReplaceAll(msg, "${active_subtasks}", subtasks)
	}
	namesPhase := strings.Contains(msg, "${current_phase}") || strings.Contains(msg, "${completed_phase}") || strings.Contains(msg, "${phase_hold}")
	if strings.Contains(msg, "${phase_hold}") {
		msg = strings.ReplaceAll(msg, "${phase_hold}", resolvePhaseHoldText(session))
	}
	if strings.Contains(msg, "${current_phase}") {
		msg = strings.ReplaceAll(msg, "${current_phase}", resolveCurrentPhaseText(session))
	}
	if strings.Contains(msg, "${completed_phase}") {
		msg = strings.ReplaceAll(msg, "${completed_phase}", resolveCompletedPhaseText(session))
	}
	if strings.Contains(msg, "${committed_phase}") {
		msg = strings.ReplaceAll(msg, "${committed_phase}", resolveCommittedPhaseText(session, run))
	}
	if strings.Contains(msg, "${output:") {
		msg = expandNodeOutputRefs(session, run, msg)
	}
	if namesPhase && activeSpecUnscoped(session) {
		msg += " " + SpecPhasesUnscopedWarning
	}
	if namesPhase {
		if warning := phaseNumberWarning(session); warning != "" {
			msg += " " + warning
		}
	}
	return msg
}

// activeSpecUnscoped reports whether the active spec's phases are read
// without an implementation section (SpecPhasesUnscoped). A message naming a
// phase then carries SpecPhasesUnscopedWarning as a sentence of its own,
// never spliced into the phase name (MUX-130).
func activeSpecUnscoped(session string) bool {
	path, ok, _, _ := activeSpecFile(session)
	return ok && SpecPhasesUnscoped(path)
}

// expandFailureReport replaces ${failure_report} in a node's message with
// the report of the upstream node whose failure routed here: of the
// predecessors on a failure edge that finished failed, the latest. A fix
// node is entered from build, test or review, so ${output:<id>} of any one
// of them is stale on a lap another failed — and without the report the
// worker is told to fix a failure nobody described to it.
func expandFailureReport(session string, run *GraphRun, g *Graph, n *Node) string {
	msg := nodeMessage(session, n)
	if !strings.Contains(msg, "${failure_report}") {
		return msg
	}
	report := "(no failing upstream node recorded)"
	if statuses, err := ReadAllNodeStatuses(session, run.ID); err != nil {
		report = "(failure report unavailable: " + err.Error() + ")"
	} else {
		var at int64 = -1
		for _, e := range g.Edges {
			if e.To != n.ID || edgeOutcome(e) != OutcomeFailure {
				continue
			}
			st, ok := statuses[e.From]
			if !ok || st.Outcome != OutcomeFailure || st.DoneAt < at {
				continue
			}
			at = st.DoneAt
			report = e.From + " reported: " + truncateAtRune(st.Output, maxInterpolatedOutput)
		}
	}
	return strings.ReplaceAll(msg, "${failure_report}", report)
}

// nodeOutputRefRe matches ${output:<node-id>}. The id is anything up to
// the closing brace because graph validation constrains an id only to
// nonempty and unique (nodeByID) — a narrower charset here would leave a
// reference to a legally named node, say "impl.v2", sitting literal in a
// dispatch. An id that matches no node is reported by expansion, not by
// failing to match.
var nodeOutputRefRe = regexp.MustCompile(`\$\{output:([^}]+)\}`)

// maxInterpolatedOutput bounds one expanded report. A worker's reply can
// run to thousands of characters and several may land in one message, so
// the cap keeps a dispatch readable; the head is kept because a report
// leads with its verdict and the file it wrote.
const maxInterpolatedOutput = 2000

// truncateAtRune caps s at max bytes without splitting a rune. Cutting
// mid-sequence yields invalid UTF-8, which JSON encoding then replaces
// with U+FFFD, so a report ending in any multibyte character — an em
// dash, an arrow, a box-drawing rule — would corrupt at the boundary.
func truncateAtRune(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "… (truncated)"
}

// expandNodeOutputRefs replaces every ${output:<node-id>} with that node's
// recorded output.
//
// An unknown node and one that has not reported yet both expand to an
// explicit marker rather than to an empty string: a dispatch that silently
// loses the report it was built to carry is the failure this placeholder
// exists to stop, so the gap has to be visible to whoever reads the
// message.
func expandNodeOutputRefs(session string, run *GraphRun, msg string) string {
	if run == nil {
		return msg
	}
	statuses, err := ReadAllNodeStatuses(session, run.ID)
	if err != nil {
		return msg
	}
	return nodeOutputRefRe.ReplaceAllStringFunc(msg, func(ref string) string {
		m := nodeOutputRefRe.FindStringSubmatch(ref)
		if len(m) != 2 {
			return ref
		}
		st, ok := statuses[m[1]]
		if !ok || st.Output == "" {
			return fmt.Sprintf("(no report recorded for node %q)", m[1])
		}
		return truncateAtRune(st.Output, maxInterpolatedOutput)
	})
}

// graphOwnedDelegations lists the send nodes reachable from the worker's node
// as `muxcode send <role> <action>` commands, in node order and de-duplicated,
// so a worker is told which delegations the graph will make on its behalf.
//
// Keyed on role and action, the same key CheckGraphNodeAuthority enforces. A
// role-only list forbade every send to a role the graph touches once: on
// 2026-09-28 (run 1790629144) a docs-only phase's worker was told "no
// `muxcode send plan`" because plan owned verify-spec and the close-out, and
// had no other road to the docs it may not write — the run failed.
//
// Reachability rather than the whole graph: only nodes downstream of this
// worker are its succession. A send on a branch the worker can never reach is
// not work the graph is about to do for it, and naming it would forbid a
// delegation nothing was going to duplicate.
func graphOwnedDelegations(g *Graph, fromNode string) []string {
	if g == nil {
		return nil
	}
	reachable := reachableNodes(g, fromNode)
	seen := map[string]bool{}
	var owned []string
	for _, n := range g.Nodes {
		if n.Type != NodeSend || n.Role == "" || !reachable[n.ID] {
			continue
		}
		cmd := strings.TrimSpace("muxcode send " + n.Role + " " + n.Action)
		if seen[cmd] {
			continue
		}
		seen[cmd] = true
		owned = append(owned, cmd)
	}
	return owned
}

// reachableNodes returns the set of node ids reachable from start by following
// edges, excluding start itself.
func reachableNodes(g *Graph, start string) map[string]bool {
	out := map[string][]string{}
	for _, e := range g.Edges {
		out[e.From] = append(out[e.From], e.To)
	}
	seen := map[string]bool{}
	queue := append([]string{}, out[start]...)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		queue = append(queue, out[id]...)
	}
	return seen
}

// graphWorkerTask prefixes a spawn worker's task with the graph's ownership
// of the surrounding nodes.
//
// A worker launches on its base role's definition, which for "edit" tells it
// to delegate build→test→review after making changes, and nothing in the
// launch says it is a graph node — run ownership lives in the spawn registry,
// which the worker never reads. It therefore drove a second ungated pipeline
// beside the graph's parked nodes (live: run 1788405573-spec-to-pr-8281a147).
// The task message is the only channel into the worker's context, so the
// contradiction is stated there. CheckGraphNodeAuthority enforces it.
func graphWorkerTask(g *Graph, runID, nodeID, msg string) string {
	body := msg + "\n\n" + verdictTokenInstruction
	if n := g.node(nodeID); n != nil && n.Type == NodeSpawn {
		body += " " + decisionVerdictInstruction
	}
	owned := graphOwnedDelegations(g, nodeID)
	if len(owned) == 0 {
		return body
	}
	return fmt.Sprintf(
		"[graph run %s · node %s] The graph owns the rest of this pipeline and dispatches it as separate nodes AFTER you report: `%s`. "+
			"Do NOT send those yourself — a self-delegated chain races the graph and runs in the wrong working directory. "+
			"Any other delegation the work needs is yours to make. "+
			"Do the work below, reply to the requester, and stop.\n\n%s",
		runID, nodeID, strings.Join(owned, "`, `"), body)
}

// verdictTokenInstruction seeds the positive token both roads read —
// spawnGroupOutcome on the spawn road, parseExitSentinel on the send road.
//
// A node whose work no command can evidence is attributed by the agent's own
// verdict and nothing else — and a token nobody was asked for is a token
// nobody emits. It rides the message because that is the one channel into the
// agent's context, and it is appended whether or not the graph owns
// downstream roles: a node with no successors still needs attributing.
//
// The placeholder is written EXIT=<n>, never a literal code: a provider TUI
// that captures request text as the reply (MUX-154) would otherwise hand the
// executor a verdict the agent never gave.
const verdictTokenInstruction = "Finish your reply with the verdict token on its own line: EXIT=<n> — " +
	"zero if the requested state holds or the lookup completed, non-zero only if you could not carry the " +
	"task out at all. It is the only signal that records this node; " +
	"a reply without it cannot be attributed and holds the run for a human."

// decisionVerdictInstruction offers a spawn worker the needs-decision verdict
// (MUX-267). Its token sits mid-sentence, never on a line of its own, so a
// reply that echoes the request carries no verdict.
const decisionVerdictInstruction = "EXIT=<n> zero means the requested work was done — never use it for a pass that stopped on a question. " +
	"If the work waits on a decision only the user can make, state the question in full, then end with the word " + NeedsDecisionToken +
	" alone on the last line and no EXIT token: the run parks at a gate that shows your question and dispatches you again with the user's answer. " +
	"To have the spec changed from inside the run, send it to plan as this run's: muxcode send plan spec-change \"<the change and why>\" --wait."

// seedVerdictToken appends verdictTokenInstruction to a send dispatch whose
// action no command can evidence.
//
// The spawn road has seeded its workers since Phase 3; the send road seeded
// nothing, leaving every such node to whatever its template and role
// definition happened to say. So commit-pr-review-loop's `c` (edit:edit) held
// on every run: actionsWithoutCommandEvidence rules out a command row, and
// code-editor.md carries no EXIT= line, which leaves the node with no signal
// of any kind. Seeding at dispatch closes the class rather than the instance —
// a new template cannot forget what it never had to remember.
//
// Actions an evidencing command exists for are left alone: their row is the
// stronger signal, and asking for a token as well invites the conflict hold
// deriveSendOutcome takes when the two disagree.
//
// A review node is seeded with reviewCountsInstruction instead: its verdict
// is what it found, not whether it finished (see reviewFindingsOutcome).
func seedVerdictToken(action, msg string) string {
	if action == "review" {
		return msg + "\n\n" + reviewCountsInstruction
	}
	if !actionsWithoutCommandEvidence[action] {
		return msg
	}
	return msg + "\n\n" + verdictTokenInstruction
}

// reviewCountsInstruction asks a review node for the line
// reviewFindingsOutcome reads. The counts are written <n>, never digits, so a
// reply that echoes its request (MUX-154) carries no verdict.
const reviewCountsInstruction = "Start your reply with the findings count line: <n> must-fix, <n> should-fix, <n> nits, <n> docs-only. " +
	"It is the only signal that records this node: any must-fix or should-fix routes the run to its fix step with your report, " +
	"all zero lets it proceed, and a reply without the line holds the run for a human. " +
	"docs-only counts the must-fix and should-fix findings that only a change under docs/ can clear — tag each such finding docs-only; " +
	"when every finding is docs-only the run sends them to plan instead of the fix worker."

// reviewCountsRe matches the findings summary line: an optional "Review…:"
// lead-in, then all three counts, adjacent and in order, each at most four
// digits, then an optional fourth, docs-only (decision D5) — a line without it
// reads as zero docs-only.
var reviewCountsRe = regexp.MustCompile(`^(?:Review\b[^:]{0,60}:\s*)?(\d{1,4}) must-fix, (\d{1,4}) should-fix, (\d{1,4}) nits?\b(?:,\s*(\d{1,4}) docs-only\b)?`)

// reviewFindingsOutcome derives a review node's outcome from its findings
// line: any must-fix or should-fix is a failure, all zero a success, and
// findings every one of which only a docs/ change can clear are docs-only. Only the
// reply's first nonblank line is read, and it must be the summary itself. A
// count found anywhere else — a quoted earlier review, a fenced example, a
// partial "0 must-fix so far", the instruction echoed back with its <n>
// placeholders — is not this review's verdict, and the node holds.
//
// A review's EXIT token recorded that the review ran, so every spec-to-pr
// review succeeded whatever it found and review -[failure]-> fix never
// fired: must-fixes went to the spec update and the commit gate instead
// (2026-09-23/24, MUX-182 Phases 2 and 3, six reviews in a row).
//
// docs-only exists because the fix worker may not write docs/: on 2026-12-21 a
// 57 run spent three review passes, and then failed, on one should-fix that only
// a spec update could clear (MUX-267 instance 3).
func reviewFindingsOutcome(payload string) (string, bool) {
	m := reviewCountsRe.FindStringSubmatch(firstNonblankLine(payload))
	if m == nil {
		return "", false
	}
	must, _ := strconv.Atoi(m[1])
	should, _ := strconv.Atoi(m[2])
	docsOnly, _ := strconv.Atoi(m[4])
	switch {
	case must+should == 0:
		return OutcomeSuccess, true
	case docsOnly >= must+should:
		return OutcomeDocsOnly, true
	}
	return OutcomeFailure, true
}

// firstNonblankLine returns the payload's first line with content, trimmed.
func firstNonblankLine(payload string) string {
	for _, line := range strings.Split(payload, "\n") {
		if first := strings.TrimSpace(line); first != "" {
			return first
		}
	}
	return ""
}

// resolveCompletedPhaseText expands ${completed_phase}: the phase the commit
// ships, as phaseCommitReady chose it. ${current_phase} is one ahead by
// commit time, because update-spec closed this phase before the commit.
func resolveCompletedPhaseText(session string) string {
	v := phaseCommitReady(session)
	switch {
	case v.transient:
		return "(completed phase unresolved — repo dir unavailable this tick)"
	case !v.ready:
		return "(no uncommitted completed phase)"
	}
	return v.phase.Title
}

// resolveCurrentPhaseText expands ${current_phase}: the active spec's
// lowest open phase heading, or explicit degradation text — honest words
// beat a leftover placeholder in an agent-facing message, and a transient
// repo-dir failure must not masquerade as "no open phase".
func resolveCurrentPhaseText(session string) string {
	path, ok, transient, _ := activeSpecFile(session)
	if transient {
		return "(current phase unresolved — repo dir unavailable this tick)"
	}
	if !ok {
		// refused folds in: a pointer outside the repo yields no phase text.
		return "(no open phase)"
	}
	p, found, err := SpecCurrentPhase(path)
	if err != nil || !found {
		return "(no open phase)"
	}
	return p.Title
}

// activeSpecHasNoOpenPhase reports, positively, that the active spec was read
// and no phase in it has an open item — false when the pointer is transient,
// refused or unset, or the spec unreadable, so nothing unknown swaps a
// message for its no-phase form.
func activeSpecHasNoOpenPhase(session string) bool {
	path, ok, transient, _ := activeSpecFile(session)
	if transient || !ok {
		return false
	}
	_, found, err := SpecCurrentPhase(path)
	return err == nil && !found
}

// nodeMessage is the message template a node dispatches: its
// message_no_open_phase when it has one, names ${current_phase} and the active
// spec has no open phase, else its message. Chosen before any substitution,
// so the no-phase case gets a sentence of its own rather than a "no phase"
// sentinel interpolated where a phase name belongs (MUX-130 Defect E, as on
// 2026-09-02's "steps of (no open phase)").
func nodeMessage(session string, n *Node) string {
	if n.MessageNoOpenPhase != "" && strings.Contains(n.Message, "${current_phase}") && activeSpecHasNoOpenPhase(session) {
		return n.MessageNoOpenPhase
	}
	return n.Message
}

// phaseHoldSentence says why the loop holds on p (MUX-130 decision 4): the
// phase and its open items, and that an item left open on purpose holds it.
func phaseHoldSentence(p SpecPhase) string {
	return fmt.Sprintf("%s still has %d open item(s): %s — an item left open on purpose holds the loop on this phase until it is ticked or moved under ### Deferred.",
		p.Title, len(p.Items), summarizeOpenItems(p.Items, 5))
}

// resolvePhaseHoldText expands ${phase_hold}: phaseHoldSentence for the
// lowest open phase; with none, whether items remain open outside the phases
// — a message must never imply completeness while SpecOpenItems is non-zero —
// or, honestly, that nothing in the spec is open.
func resolvePhaseHoldText(session string) string {
	path, ok, transient, _ := activeSpecFile(session)
	switch {
	case transient:
		return "(phase hold unresolved — repo dir unavailable this tick)"
	case !ok:
		return "(no active spec to name a phase from)"
	}
	phases, err := SpecPhases(path)
	if err != nil {
		return "(phase hold unresolved — the active spec cannot be read)"
	}
	if p, found := currentSpecPhase(phases); found {
		return phaseHoldSentence(p)
	}
	if n, names, err := SpecOpenItems(path); err == nil && n > 0 {
		return fmt.Sprintf("No implementation phase has an open item, but %d item(s) remain open outside the phases: %s.", n, summarizeOpenItems(names, 5))
	}
	return "Nothing in the spec is open."
}

// phaseNumberWarning is the dispatch line for duplicate or out-of-order phase
// numbers in the active spec (MUX-130 decision 3b: a warning, never a
// refusal), logging one spec-phase-numbers row each time it is produced; ""
// for a clean spec.
func phaseNumberWarning(session string) string {
	path, ok, _, _ := activeSpecFile(session)
	if !ok {
		return ""
	}
	phases, err := SpecPhases(path)
	if err != nil {
		return ""
	}
	issues := phaseNumberIssues(phases)
	if len(issues) == 0 {
		return ""
	}
	nums := make([]string, len(issues))
	for i, n := range issues {
		nums[i] = strconv.Itoa(n)
	}
	LogLifecycle(session, "warn", "daemon", "spec-phase-numbers",
		fmt.Sprintf("%s: phase number(s) %s repeat or are out of order", path, strings.Join(nums, ", ")))
	return fmt.Sprintf("Warning: phase number(s) %s repeat or are out of order in the spec — phases are read in file order and keyed by number.", strings.Join(nums, ", "))
}

// purgeStaleApproval removes a gate's approved marker left by a previous
// pass (graph retry --from, or a loop edge re-arming the gate) so a fresh
// pass demands a fresh approval — a surviving marker would let
// harvestWaitingNode release the gate instantly, a retried run sailing
// through its human gate with nobody approving (MUX-132). Fails closed
// like RetryGraphRun's purge: on an unremovable marker the caller must
// fail the node, never arm a gate the stale approval can release.
func purgeStaleApproval(session, runID, nodeID string) error {
	err := os.Remove(graphApprovalPath(session, runID, nodeID, "approved"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// approvalGrantedBy reads an approval marker's recorded approver, returning ""
// when the marker is malformed or predates the field — an unattributable grant,
// which callers gating on identity must treat as not-a-person.
func approvalGrantedBy(data []byte) string {
	var m struct {
		ApprovedBy string `json:"approved_by"`
	}
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	return m.ApprovedBy
}

// approvalHasAudit requires an approval marker to be corroborated by the
// graph-gate-approved row ApproveGraphGate logs beside it — same actor, same
// detail, same second.
//
// It is corroboration and tamper-evidence, NOT authentication, and the
// difference is worth stating because the earlier wording here claimed it
// "proves the marker was emitted by ApproveGraphGate". It does not. Both
// artifacts are ordinary files owned by the same uid, so anything that can
// write one can write the other; no check on this side of the process boundary
// can say otherwise.
//
// What it buys is that forging an approval is no longer a single quiet file
// write. It now takes two consistent artifacts, one of which lands in the
// session lifecycle log — the log an investigator reads, and the one artifact
// here that outlives session cleanup — so a forged release leaves a dated,
// attributed row behind rather than an unexplained state change. That is the
// same standard Phase 3 sets for the control plane: not unforgeable, but never
// unattributable.
//
// What it costs is a liveness dependency on that log, which is why rotation
// preserves these rows (lifecycleAuditEvents). A missing row is read as
// forgery, so an evicted one refuses a legitimate approval.
//
// The control against a shell that can write both remains the tool profile
// denying those paths, not this function.
func approvalHasAudit(session, runID, nodeID, actor string, marker []byte) bool {
	var m struct {
		ApprovedAt int64 `json:"approved_at"`
	}
	if json.Unmarshal(marker, &m) != nil || m.ApprovedAt <= 0 {
		return false
	}
	entries, err := ReadLifecycleLog(session)
	if err != nil {
		return false
	}
	want := fmt.Sprintf("Graph run %s gate %q approved by %s", runID, nodeID, actor)
	for _, entry := range entries {
		if entry.Event == "graph-gate-approved" &&
			NormalizeBusRole(entry.Source) == NormalizeBusRole(actor) &&
			entry.Detail == want && entry.TS == m.ApprovedAt {
			return true
		}
	}
	return false
}

// approvalDenial reports the approver a marker names and why that approval must
// not be honoured, or "" when it holds. Pure: it reads the marker and the audit
// log and changes nothing.
//
// The single definition of a valid gate approval, shared by gateApprovalHolds
// (which purges and logs when it refuses) and the commit backstop (which only
// refuses). Two copies of these three questions would let a future authority fix
// land on one road and not the other, which is the shape of the bypass this
// whole spec is about.
//
// A marker with no approver is read as ActorUnknown rather than skipped, so it
// meets CheckGateApprovalAuthority's explicit refusal of unidentified actors.
// A daemon release (ActorAutoApprove) is judged by autoApproveDenial instead,
// against graphJSON — the caller's frozen-graph snapshot, or nil to read it.
func approvalDenial(session string, run *GraphRun, nodeID string, marker, graphJSON []byte) (string, string) {
	by := approvalGrantedBy(marker)
	if by == "" {
		by = ActorUnknown
	}
	if by == ActorAutoApprove {
		if deny := autoApproveDenial(session, run, nodeID, graphJSON); deny != "" {
			return by, deny
		}
	} else if deny := CheckGateApprovalAuthority(by, run); deny != "" {
		return by, deny
	}
	if !approvalHasAudit(session, run.ID, nodeID, by, marker) {
		return by, "approval marker has no matching graph-gate-approved audit event"
	}
	return by, ""
}

// gateApprovalHolds re-decides a wait_human release inside the daemon, on the
// approver the marker recorded (MUX-144 Phase 2).
//
// ApproveGraphGate already refused an unauthorized approver, but it ran in the
// approver's own process against a list read from files that process chooses
// and can write — $HOME selects the second config path. Re-deciding here is what
// makes the authority a control rather than a courtesy: the daemon sealed its
// list at startup from an environment no agent supplied, so a config the agent
// edited buys nothing, and neither does writing this marker by hand. The CLI
// refusal stays for the immediate, attributable "no"; this one governs whether
// the gate actually opens.
//
// A marker with no approved_by is refused. Such a marker predates the field or
// is malformed, and an unattributable grant cannot be checked against anyone —
// the same reading unverifiedHoldReleased already takes.
//
// A refused grant is spent rather than left: an unpurged marker would be
// re-read every tick, and the node must ask for a fresh approval instead of
// sitting on a rejected one. A purge that fails holds the gate shut.
func gateApprovalHolds(session string, run *GraphRun, nodeID string, marker []byte) bool {
	by, deny := approvalDenial(session, run, nodeID, marker, nil)
	if deny == "" {
		return true
	}
	LogLifecycle(session, "warn", "daemon", "graph-gate-approval-revoked",
		fmt.Sprintf("%s: %s approval by %q refused daemon-side: %s", run.ID, nodeID, by, deny))
	if err := purgeStaleApproval(session, run.ID, nodeID); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-purge-failed",
			fmt.Sprintf("%s: %s: %v", run.ID, nodeID, err))
	}
	return false
}

// unverifiedHoldReleased reports whether an unknown-outcome node may take its
// success edges, parking it for human approval the first time it may not.
//
// Only a person can release one. The hold exists because no authoritative row
// proved the node succeeded, and the agents in a position to approve it are the
// very ones whose unverified output raised it. CheckGateApprovalAuthority now
// refuses them at the CLI too (MUX-144 Phase 2); this stays because the marker
// is the only artifact the daemon sees, so a forged one — or a session that has
// opted an agent into the gate authority — must still not clear a hold.
//
// The approver is resolved by BusActorVerified, so unsetting AGENT_ROLE does
// not launder an agent into a person — ancestry still names it. A process that
// writes the marker file itself defeats this; that is forgery rather than a
// shortcut, and the tool-profile guard is what denies it.
//
// An unknown outcome means no authoritative row proved the node succeeded. On
// non-hook providers (OpenCode, Codex) that is the ordinary case, so it is not
// evidence of failure either — which is why these nodes used to route straight
// down the success edges. That assumption is how a spec-to-pr run shipped a
// commit behind build, test and review nodes that had each recorded nothing
// (2026-09-03): the nodes never claimed success, the router claimed it for
// them, and the human gate downstream was approved on that false signal.
// Holding costs one approval per unverified node, frequent on non-hook
// providers; the alternative is unverified work advancing a pipeline into
// irreversible actions, which is the more expensive mistake.
//
// The release is single-use like a wait_human gate: a node re-entered by a
// loop edge or a retry must be approved again, and a marker that cannot be
// purged holds the node rather than releasing it twice.
//
// The user may extend the release to agents: a role in the sealed
// GateSelfApprovalKey list that also holds the gate authority may release a
// hold too (user decision, 2026-11-13, so an agent-launched defect loop runs
// unattended). The audit row is still required, and ActorUnknown never passes.
// A run the user launched with gate auto-approval has its holds released by the
// daemon like its gates (CreateAutoApprovedGraphRun).
//
// A release may instead send the node back (`graph approve --redo`, MUX-267
// decision D3): the node is dispatched again rather than accepted. A spawn
// node's hold quotes its worker's reply and names the file holding it, since a
// worker's question was otherwise invisible to the person deciding, and every
// hold posts the run's parked notice like a gate. A redo re-arms the node
// before the approval is consumed, and an approval of an earlier hold of the
// node releases nothing (approvalMatchesHold).
func unverifiedHoldReleased(session string, run *GraphRun, g *Graph, nodeID string) bool {
	pending, held := livePending(session, run.ID, nodeID)
	data, aerr := os.ReadFile(graphApprovalPath(session, run.ID, nodeID, "approved"))
	if aerr == nil {
		if _, redo := approvalAnswer(data); !approvalMatchesHold(pending, data) || (redo && !held) {
			if !discardStaleApproval(session, run.ID, nodeID) {
				return false
			}
			aerr = os.ErrNotExist
		}
	}
	if aerr == nil {
		if by := approvalGrantedBy(data); !holdReleaseAllowed(session, run, nodeID, by) || !approvalHasAudit(session, run.ID, nodeID, by, data) {
			LogLifecycle(session, "warn", "daemon", "graph-unverified-self-approval",
				fmt.Sprintf("%s: %s approval by %q refused — an unverified hold needs a person or a role the user opted in (%s), with an audit row", run.ID, nodeID, by, GateSelfApprovalKey))
			return false
		}
		if _, redo := approvalAnswer(data); redo {
			if redoHeldNode(session, run, nodeID, data) {
				releaseHold(session, run.ID, nodeID, pending.Hold)
			}
			return false
		}
		// Consumed, not discarded: the grant is spent here so a re-entry asks again.
		if perr := purgeStaleApproval(session, run.ID, nodeID); perr != nil {
			LogLifecycle(session, "warn", "daemon", "graph-unverified-purge-failed",
				fmt.Sprintf("%s: %s: %v", run.ID, nodeID, perr))
			return false
		}
		releaseHold(session, run.ID, nodeID, pending.Hold)
		LogLifecycle(session, "info", "daemon", "graph-unverified-released",
			fmt.Sprintf("%s: %s approved despite no authoritative result", run.ID, nodeID))
		return true
	}
	if held {
		return false
	}
	prompt := fmt.Sprintf("Node %q finished with no authoritative result — nothing proves it succeeded. Approve to accept it and continue (muxcode graph approve %s %s), or to dispatch it again (muxcode graph approve %s %s --redo)",
		nodeID, run.ID, nodeID, run.ID, nodeID)
	if n := g.node(nodeID); n != nil && (n.Type == NodeSpawn || n.Type == NodeMap) {
		prompt = spawnHoldPrompt(session, run, nodeID)
	}
	notice := fmt.Sprintf("Graph run %s (%s): %s", run.ID, runProvenance(run), prompt)
	if !raiseHold(session, run, nodeID, prompt, unverifiedHoldReason, false, notice) {
		return false
	}
	LogLifecycle(session, "warn", "daemon", "graph-unverified-hold",
		fmt.Sprintf("%s: %s held — unknown outcome, no unknown edge", run.ID, nodeID))
	if autoReleaseGate(session, run, nodeID) {
		return false
	}
	deliverHoldNotice(session, run.ID, nodeID)
	sendTrackerNotice(session, run, g, trackerNoticeEvents[1], nodeID)
	return false
}

// dispatchNode fires a ready node's work and moves it to running/waiting.
//
// A suppressed send means a graph request to the same role and action is
// already queued or in flight. When it is this node's own — the same run and
// node, a loop re-entry or a retry racing the prior pass — the node adopts the
// existing work instead of failing. The adopted task must be keyed to the
// QUEUED duplicate's message ID, not the unsent one — the agent answers the
// queued id, and a task keyed to the unsent id sits in-flight forever (PR #38
// Copilot finding). Every graph dispatch is sent as the daemon, so a duplicate
// from another run or node is not this node's work: adopting it completed the
// node on a reply to a request it never sent (MUX-170). Such a node is held
// instead (deferBehindForeignDispatch). A queued duplicate with no in-flight
// task is still adopted whichever node queued it: nobody else waits on its id,
// and it asks the identical question — 110-pr-merge's recheck-comments repeats
// read-comments' message.
//
// A spawn or map node whose run worker another node still holds, or a send node
// whose role is being reloaded (roleReloading), stays ready (deferDispatch) and
// is retried each tick; its start row is written on the first attempt only, so
// a long wait does not flood the lifecycle log.
func dispatchNode(session string, run *GraphRun, g *Graph, n *Node, st *GraphNodeStatus) {
	if n == nil {
		return
	}
	if !guardAllowsDispatch(session, run, n) {
		return
	}
	if st.DeferredOn == "" {
		LogLifecycle(session, "info", "daemon", "graph-node-start",
			fmt.Sprintf("%s: %s (%s)", run.ID, n.ID, n.Type))
	}

	switch n.Type {
	case NodeSend:
		if foreignHoldExpired(session, run, n, st) {
			return
		}
		if roleReloading(session, n.Role) {
			deferDispatch(session, run, n, st, fmt.Errorf("%w: %s", errRoleReloading, n.Role))
			return
		}
		if trackerWriteUntracked(session, run, g, n) {
			_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, nil)
			finishNode(session, run, n, OutcomeSuccess, "untracked — the run holds no tracker grant, so no tracker update is made")
			return
		}
		m := graphSendMessage(session, run, n)
		if err := SendNoCC(session, m); err != nil {
			if errors.Is(err, ErrSendSuppressed) {
				taskID := m.ID // suppressed = duplicate exists; adopt it only if it is this node's — see doc comment
				if t, found := FindInFlightTask(session, n.Role, m.From, n.Action); found {
					if !t.ownedByNode(run.ID, n.ID) {
						deferBehindForeignDispatch(session, run, n, st, t.ID, t.From, t.To, t.Action)
						return
					}
					taskID = t.ID
				} else if pm, found := FindPendingInboxRequest(session, m.To, m.From, m.Action, m.Payload); found {
					adopted := m // keyed to the queued duplicate's id — see doc comment
					adopted.ID = pm.ID
					adopted.TS = pm.TS
					taskID = pm.ID
					_ = CreateTask(session, adopted, nodeTimeoutSecs(n))
				} else {
					_ = CreateTask(session, m, nodeTimeoutSecs(n))
				}
				_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, func(s *GraphNodeStatus) {
					s.TaskID = taskID
				})
				return
			}
			finishNode(session, run, n, OutcomeFailure, "send failed: "+err.Error())
			return
		}
		_ = CreateTask(session, m, nodeTimeoutSecs(n))
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, func(s *GraphNodeStatus) {
			s.TaskID = m.ID
		})

	case NodeSpawn:
		body := interpolateGraphMessage(session, run, expandFailureReport(session, run, g, n), "")
		answer, answered := pendingDecisionAnswer(session, run.ID, n.ID)
		if answered {
			body += decisionAnswerBlock(answer)
		}
		if recordRunScope(session, run.ID) != nil {
			return
		}
		spawnID, err := acquireSpawnWorker(session, run.ID, n.ID, n.Role, graphWorkerTask(g, run.ID, n.ID, body))
		if errors.Is(err, errRunWorkerBusy) || errors.Is(err, errSpawnCap) {
			deferDispatch(session, run, n, st, err)
			return
		}
		if err != nil {
			finishNode(session, run, n, OutcomeFailure, "spawn failed: "+err.Error())
			return
		}
		if answered {
			consumeDecisionAnswer(session, run, n.ID)
		}
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, func(s *GraphNodeStatus) {
			s.TaskID = spawnID
		})

	case NodeMap:
		items := splitMapItems(n.Items)
		if len(items) == 0 {
			finishNode(session, run, n, OutcomeFailure, "map node has no items")
			return
		}
		lanes := mapLaneCount(n, len(items))
		if recordRunScope(session, run.ID) != nil {
			return
		}
		var ids []string
		laneItems := make([]int, lanes)
		for li := range laneItems {
			spawnID, err := acquireSpawnWorker(session, run.ID, n.ID, n.Role, mapItemTask(session, run, g, n, items[li]), ids...)
			if li == 0 && (errors.Is(err, errRunWorkerBusy) || errors.Is(err, errSpawnCap)) {
				deferDispatch(session, run, n, st, err)
				return
			}
			if errors.Is(err, errSpawnCap) {
				LogLifecycle(session, "warn", "daemon", "spawn-cap-refused",
					fmt.Sprintf("%s: %s runs %d of %d lanes — %v", run.ID, n.ID, li, lanes, err))
				laneItems, lanes = laneItems[:li], li // the queue serves every item on the lanes it has
				break
			}
			if err != nil {
				finishNode(session, run, n, OutcomeFailure, "map spawn failed: "+err.Error())
				return
			}
			ids = append(ids, spawnID)
			laneItems[li] = li
		}
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, func(s *GraphNodeStatus) {
			s.TaskID = strings.Join(ids, ",")
			s.MapLanes, s.MapNext, s.MapResults = laneItems, lanes, make([]MapItemResult, len(items))
			s.MapPending = nil
		})

	case NodeCondition:
		ctx := &ChainContext{Session: session, Output: predecessorOutput(session, run, g, n.ID), GraphRun: run, Graph: g}
		passed, results := EvaluateConditions(n.Conditions, ctx)
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, nil)
		// See unevaluatableCondition: a broken predicate is not a branch.
		if detail := unevaluatableCondition(results); detail != "" {
			finishNode(session, run, n, OutcomeFailure, detail)
			return
		}
		outcome := OutcomeFailure
		if passed {
			outcome = OutcomeSuccess
		}
		// See finishCondition: a branch selection finishes done.
		finishCondition(session, run, n, outcome, ctx.conditionOutput())

	case NodeJoin:
		// The barrier was satisfied at arming — a join completes immediately.
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, nil)
		finishNode(session, run, n, OutcomeSuccess, "")

	case NodeWaitHuman:
		prompt := interpolateGraphMessage(session, run, nodeMessage(session, n), "")
		approveCmd := fmt.Sprintf("approve with: muxcode graph approve %s %s", run.ID, n.ID)
		if n.RetryKeepsApproval {
			prompt = rearmedGatePrompt(session, run.ID, n.ID, prompt)
		}
		if n.AdoptsTree {
			files, err := snapshotForeignFiles(session, run.ID, n.ID)
			if err != nil {
				LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error",
					fmt.Sprintf("%s: %s: the files to adopt could not be listed (%v) — the gate is raised next tick", run.ID, n.ID, err))
				return
			}
			prompt = adoptGatePrompt(prompt, files)
		}
		if n.AnswersFor != "" {
			prompt = decisionGatePrompt(session, run, n, prompt)
			approveCmd = fmt.Sprintf("answer with: muxcode graph approve %s %s --answer \"<your answer>\"", run.ID, n.ID)
		}
		if n.TrackerConsent {
			if cut := consentReportCut(session, run, n); cut != "" {
				finishNode(session, run, n, OutcomeFailure, cut)
				return
			}
			if passed := trackerConsentPassed(session, run, n, prompt); passed != "" {
				_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, nil)
				finishNode(session, run, n, OutcomeSuccess, passed)
				return
			}
		}
		if err := purgeStaleApproval(session, run.ID, n.ID); err != nil {
			finishNode(session, run, n, OutcomeFailure,
				fmt.Sprintf("cannot purge stale approval for gate %q: %v", n.ID, err))
			return
		}
		// Only a decision or adopt gate waits on its marker — see gatePendingMarker.
		notice := fmt.Sprintf("Graph run %s (%s) is waiting at human gate %q: %s — %s",
			run.ID, runProvenance(run), n.ID, prompt, approveCmd)
		markerErr := os.MkdirAll(graphApprovalsDir(session, run.ID), 0755)
		var marker any
		if markerErr == nil {
			marker, markerErr = gatePendingMarker(session, run, n, prompt, notice)
		}
		if markerErr == nil {
			markerErr = atomicWriteJSON(graphApprovalPath(session, run.ID, n.ID, "pending"), marker)
		}
		if markerErr != nil {
			LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error",
				fmt.Sprintf("%s: %s: %v", run.ID, n.ID, markerErr))
			if n.AnswersFor != "" || n.AdoptsTree {
				return
			}
		}
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeWaiting, nil)
		LogLifecycle(session, "info", "daemon", "graph-gate-pending",
			fmt.Sprintf("%s: %s", run.ID, n.ID))
		if autoReleaseGate(session, run, n.ID) {
			return
		}
		if n.AnswersFor != "" || n.AdoptsTree {
			deliverHoldNotice(session, run.ID, n.ID)
		} else {
			_ = SendNoCC(session, NewMessage(graphSender, "edit", "request", "graph-approval", notice, ""))
			_ = Notify(session, "edit")
		}
		sendTrackerNotice(session, run, g, trackerNoticeEvents[1], n.ID)
		// Gate surfacing is the control pane's job (MUX-108) — no modal fallback remains.

	case NodeWaitEvent:
		// Parked — harvestWaitingNode releases it on the node's event action.
		_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeWaiting, nil)

	case NodeGraph:
		childID := NewGraphRunID(n.Graph)
		if err := TransitionGraphNode(session, run.ID, n.ID, GraphNodeRunning, func(s *GraphNodeStatus) {
			s.TaskID = childID
		}); err != nil {
			return
		}
		runGraphNode(session, run, n, childID)
	}
}

// graphSendMessage builds a send node's dispatch, carrying its run and node. A
// verify-spec or close-spec to plan also carries the branch-time request the
// daemon's verify-spec does (BranchTimeInstruction, MUX-251): MUX-219 left a
// run's verification the only one, and the time recording went with the
// daemon's duplicate; close-out is the one step every finished spec passes.
func graphSendMessage(session string, run *GraphRun, n *Node) Message {
	body := interpolateGraphMessage(session, run, nodeMessage(session, n), "")
	if (n.Action == "verify-spec" || n.Action == "close-spec") && isPlanRole(n.Role) {
		body += BranchTimeInstruction(session, SessionRepoDir(session))
	}
	msg := seedVerdictToken(n.Action, body)
	m := NewMessage(graphSender, n.Role, "request", n.Action, msg, "")
	m.GraphRun, m.GraphNode = run.ID, n.ID
	return m
}

// deferDispatch leaves a ready spawn or map node ready while another node of
// its run holds the run's worker (errRunWorkerBusy) — the competing nodes run
// one after the other on the one worker, each harvesting its own seed — or
// while a fresh worker would pass the per-role cap (errSpawnCap), until one
// frees. The graph-spawn-deferred row, and spawn-cap-refused for the cap, is
// written once per reason, not every tick.
func deferDispatch(session string, run *GraphRun, n *Node, st *GraphNodeStatus, err error) {
	reason := err.Error()
	if st.DeferredOn == reason {
		return
	}
	_ = MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		s.DeferredOn, s.DeferredSince = reason, st.DeferredSince
	})
	st.DeferredOn = reason
	if errors.Is(err, errSpawnCap) {
		LogLifecycle(session, "warn", "daemon", "spawn-cap-refused", fmt.Sprintf("%s: %s — %s", run.ID, n.ID, reason))
	}
	event := "graph-spawn-deferred"
	if n.Type == NodeSend {
		event = "graph-dispatch-deferred"
	}
	LogLifecycle(session, "info", "daemon", event, fmt.Sprintf("%s: %s waits — %s", run.ID, n.ID, reason))
}

// deferBehindForeignDispatch holds a send node whose dispatch the bus
// suppressed for another run's or node's request (MUX-170): the node stays
// ready and retries each tick, with one graph-dispatch-deferred row per
// blocking request. The hold's start is stamped when a foreign hold begins —
// a change of blocker keeps it, a reload hold before it does not count — and
// foreignHoldExpired bounds the wait by the node's timeout.
func deferBehindForeignDispatch(session string, run *GraphRun, n *Node, st *GraphNodeStatus, id, from, to, action string) {
	if _, held := foreignHoldBlocker(st.DeferredOn); !held {
		st.DeferredSince = time.Now().Unix()
	}
	deferDispatch(session, run, n, st, fmt.Errorf("%w %s", errForeignDispatch, fmt.Sprintf("in-flight %s %s→%s:%s", id, from, to, action)))
}

// foreignHoldExpired fails a send node whose hold behind another run's or
// node's dispatch has outlived the node's timeout, naming the blocker the hold
// recorded, and reports whether it did. It runs before any send: a blocker
// that clears after the deadline — a missed tick, or the blocker finishing
// between ticks — must fail the node, not release it into fresh work. Reload
// holds carry no such deadline.
func foreignHoldExpired(session string, run *GraphRun, n *Node, st *GraphNodeStatus) bool {
	blocker, held := foreignHoldBlocker(st.DeferredOn)
	limit := nodeTimeoutSecs(n)
	if !held || st.DeferredSince == 0 || time.Now().Unix()-st.DeferredSince < int64(limit) {
		return false
	}
	finishNode(session, run, n, OutcomeFailure,
		fmt.Sprintf("timed out after %ds deferred behind %s, another run's or node's request", limit, blocker))
	return true
}

// foreignHoldBlocker returns the blocker a foreign-dispatch hold's reason
// names, and whether the reason is one.
func foreignHoldBlocker(deferredOn string) (string, bool) {
	return strings.CutPrefix(deferredOn, errForeignDispatch.Error()+" ")
}

// errForeignDispatch defers a send node behind another run's or node's
// in-flight request to the same role and action.
var errForeignDispatch = errors.New("waiting for")

// taskEndReason is a failed send node's output for a task that ended without
// an answer. A task a relaunch cleared names that relaunch and how far into
// its allowance it came: on 2026-11-13 a node read a bare "task timed-out"
// three seconds into 600, hiding the reload that cleared it (MUX-217).
func taskEndReason(task Task, now int64) string {
	if task.ClearedBy == "" {
		return "task " + task.Status
	}
	return fmt.Sprintf("dispatch cleared by a relaunch — %s, %ds into its %ds allowance, before any answer",
		task.ClearedBy, now-task.SentAt, task.Timeout)
}

// explicitTimeoutReason is the output of a node failed at its explicit
// timeout_secs. A send node whose current dispatch a relaunch cleared — a
// mutation held for a late answer that never came — names that relaunch, as
// the implicit deadline does through continueAfterRelaunch; otherwise the
// explicit deadline, checked first in harvestRunningNode, would hide it behind
// a bare "node timeout" (MUX-196 review).
func explicitTimeoutReason(session string, n *Node, st *GraphNodeStatus, now int64) string {
	if n.Type == NodeSend {
		if task, err := ReadTask(session, st.TaskID); err == nil && task.ClearedBy != "" {
			return taskEndReason(task, now)
		}
	}
	return "node timeout"
}

// continueAfterRelaunch keeps a send node whose dispatch a relaunch cleared
// running while the node's own allowance lasts, and reports whether it did;
// false leaves the node to fail naming the relaunch. A launch clears only a
// dispatch no longer waiting in the inbox — consumed by the prior instance, or
// gone unread (ClearInFlightTasksForRole) — so the relaunched agent will never
// see it: the node re-sends it on a task holding what is left of the
// allowance (graph-dispatch-resent). A mutation — a node the gate rule guards
// (nodeRequiresGate: git, tracker writes) or a deploy — is held for a late
// answer instead (graph-dispatch-held): the dead instance may have half-run
// it, and a second send could repeat it with no human asked. Before MUX-196
// every cleared dispatch failed its node on the spot, 250 s into a 3600 s
// ci-watch.
func continueAfterRelaunch(session string, run *GraphRun, n *Node, st *GraphNodeStatus, task Task, now int64) bool {
	started := st.StartedAt
	if started == 0 {
		started = task.SentAt
	}
	limit := int64(nodeTimeoutSecs(n))
	if now-started >= limit {
		return false
	}
	if nodeRequiresGate(n) || isDeployNode(n) {
		if !slices.Contains(st.ClearedTasks, task.ID) {
			_ = MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) { s.ClearedTasks = append(s.ClearedTasks, task.ID) })
			st.ClearedTasks = append(st.ClearedTasks, task.ID)
			LogLifecycle(session, "warn", "daemon", "graph-dispatch-held", fmt.Sprintf(
				"%s: %s — agent relaunched: %s; its %s dispatch %s is a mutation the dead instance may have half-run, not re-sent — waiting up to %ds for its answer",
				run.ID, n.ID, task.ClearedBy, n.Action, task.ID, limit-(now-started)))
		}
		return true
	}
	if roleReloading(session, n.Role) {
		return true
	}
	m := graphSendMessage(session, run, n)
	m.redriveOf = task.ID
	if err := SendNoCC(session, m); err != nil {
		if errors.Is(err, ErrSendSuppressed) {
			return true // another request holds (to, action); retried each tick within the allowance
		}
		if errors.Is(err, ErrHaltWithdrawn) {
			return true // a halt stopped this dispatch since it was read; haltParked parks it next tick
		}
		finishNode(session, run, n, OutcomeFailure, fmt.Sprintf("re-send after %s failed: %v", task.ClearedBy, err))
		return true
	}
	_ = CreateTask(session, m, int(limit-(now-started)))
	_ = MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		s.TaskID = m.ID
		s.ClearedTasks = append(s.ClearedTasks, task.ID)
		s.Redrives, s.LastRedrive = 0, 0
	})
	LogLifecycle(session, "info", "daemon", "graph-dispatch-resent", fmt.Sprintf(
		"%s: %s — agent relaunched: %s; dispatch %s cleared %ds into its %ds allowance, re-sent as %s",
		run.ID, n.ID, task.ClearedBy, task.ID, now-started, limit, m.ID))
	return true
}

// adoptLateAnswerToCleared finishes a send node on a late answer to a
// dispatch a relaunch cleared — a resumed agent can still answer what its
// prior instance consumed — and reports whether it did. The node's current
// dispatch is expired, and withdrawn from the inbox if not yet read, so it is
// not worked twice. It is asked whether the current dispatch is in flight or
// itself cleared: after a second relaunch the re-send may be held (a reload
// marker, a suppressed send) while the first dispatch's answer has arrived,
// and the node must finish on it rather than time out or send a third. A
// dispatch a halt withdrew is never adopted: its work was stopped, and a late
// answer to it must not finish the node the halt's gate retried (MUX-243).
func adoptLateAnswerToCleared(session string, run *GraphRun, n *Node, st *GraphNodeStatus, current Task) bool {
	for _, id := range st.ClearedTasks {
		old, err := ReadTask(session, id)
		if err != nil || old.Status != TaskCompleted || sendResponseIsNonResult(session, old) || strings.HasPrefix(old.Withdrawn, haltWithdrawnPrefix) {
			continue
		}
		if _, read := ReadReceipt(session, current.ID); !read {
			_, _ = ConsumeByID(session, WindowForRole(current.To), current.ID)
		}
		_ = expireTaskBecause(session, current.ID, "superseded by the late answer to "+old.ID)
		outcome, output := deriveSendOutcome(session, n, st, old)
		finishNode(session, run, n, outcome, output)
		return true
	}
	return false
}

// errRoleReloading defers a send node while its role's agent is being reloaded.
var errRoleReloading = errors.New("agent reload in progress")

// roleReloading reports a live reload marker on role or its host window. A
// dispatch sent between a reload's stop and its relaunch is cleared by the
// relaunch with the node failing on it (MUX-217, MUX-196), so the executor
// waits. A stale marker — a reload that died without cleaning up — never
// holds a dispatch.
func roleReloading(session, role string) bool {
	for _, r := range []string{role, WindowForRole(role)} {
		if IsReloading(session, r) && !IsReloadMarkerStale(session, r) {
			return true
		}
	}
	return false
}

// splitMapItems parses a map node's item list (comma-separated literal).
func splitMapItems(items string) []string {
	var out []string
	for _, it := range strings.Split(items, ",") {
		if it = strings.TrimSpace(it); it != "" {
			out = append(out, it)
		}
	}
	return out
}

// nodeTimeoutSecs returns a node's task timeout, defaulting to the task
// store's own 600s default.
func nodeTimeoutSecs(n *Node) int {
	if n.TimeoutSec > 0 {
		return n.TimeoutSec
	}
	return 600
}

// finishNode records a terminal transition with an outcome. The outcome
// must never be empty — an empty outcome matches no edge in
// routeFinishedNodes, which would stall the subtree.
// predecessorOutput joins the harvested outputs of a node's direct
// predecessors so a condition node can branch on what the prior step
// actually reported (output_contains). Without it a condition sees an
// empty context and a pipeline sails past a step that answered
// "nothing happened" — live incident 2026-08-31: the commit agent
// declined PR creation, pr-read reported no PR, and the run still
// reached its close gate.
func predecessorOutput(session string, run *GraphRun, g *Graph, nodeID string) string {
	statuses, err := ReadAllNodeStatuses(session, run.ID)
	if err != nil {
		return ""
	}
	var parts []string
	for _, e := range g.Edges {
		if e.To != nodeID {
			continue
		}
		if st, ok := statuses[e.From]; ok && st.Output != "" {
			parts = append(parts, st.Output)
		}
	}
	return strings.Join(parts, "\n")
}

// unevaluatableCondition returns a detail string when a predicate could
// not be interpreted, or "" when every predicate was genuinely tested.
// EvaluateConditions has no error return: an uninterpretable predicate
// arrives as a ConditionResult carrying "unknown condition type" and
// Passed false, otherwise identical to an honest false. That is the only
// error signal available, so it bounds what any caller can distinguish.
func unevaluatableCondition(results []ConditionResult) string {
	for _, r := range results {
		if r.Detail == "unknown condition type" {
			return "condition evaluation error: unknown condition type " + r.Type
		}
	}
	return ""
}

// finishCondition finishes a condition node that evaluated cleanly. It
// always lands on GraphNodeDone — a condition is a branch selector, and
// choosing the false branch is not a failure — while still recording the
// outcome that edge matching keys on. Genuine evaluation errors go
// through finishNode instead and keep the failed state (MUX-133). output is
// recorded only when non-empty — a freshness check's measurement, which
// ${output:<id>} carries into its sync gate's text; other conditions record
// none, so a downstream output_contains never matches a predicate's detail.
func finishCondition(session string, run *GraphRun, n *Node, outcome, output string) {
	_ = TransitionGraphNode(session, run.ID, n.ID, GraphNodeDone, func(s *GraphNodeStatus) {
		s.Outcome = outcome
		if output != "" {
			s.Output = output
		}
	})
	LogLifecycle(session, "info", "daemon", "graph-node-done",
		fmt.Sprintf("%s: %s -> %s", run.ID, n.ID, outcome))
}

func finishNode(session string, run *GraphRun, n *Node, outcome, output string) {
	terminal := GraphNodeDone
	if outcome == OutcomeFailure {
		terminal = GraphNodeFailed
	}
	_ = TransitionGraphNode(session, run.ID, n.ID, terminal, func(s *GraphNodeStatus) {
		s.Outcome = outcome
		if output != "" {
			s.Output = output
		}
	})
	LogLifecycle(session, "info", "daemon", "graph-node-done",
		fmt.Sprintf("%s: %s -> %s", run.ID, n.ID, outcome))
}

// harvestRunningNode checks whether a dispatched node's work completed
// and, if so, finishes the node with a derived outcome. A spawn or map
// success is finished only after portSpawnGroup lands the worktree
// output uncommitted into the checkout working tree (MUX-131 Defect A,
// graph_port.go) — a port failure fails the node here, before any
// downstream node runs, and no porting path ever creates a commit. A
// worker that ended without answering its seed is replaced rather than
// harvested — see replaceLostWorkers. A worker whose stop is still owed
// (retryPendingStops) outranks every other road, the node timeout included:
// any of them finishing or replacing first would orphan a live worker. A
// map node advances its work queue here (advanceMapLanes) and finishes once
// every item is recorded. Its pending dispatches are settled ahead of the
// replace and resume roads, so those roads only ever act on settled lanes:
// replaced first, a lane's replacement was then pointed back at the dead
// worker its interrupted dispatch had reached (MUX-195 review must-fix). A
// send node's output, success or failure, is prefixed with any guard denial
// its task received (GuardDenialNote, MUX-190).
func harvestRunningNode(session string, run *GraphRun, g *Graph, n *Node, st *GraphNodeStatus) {
	now := time.Now().Unix()
	if (n.Type == NodeSpawn || n.Type == NodeMap) && retryPendingStops(session, run, n, st.TaskID) {
		return
	}
	if n.Type == NodeSend && haltParked(session, run, n, st) {
		return
	}
	if n.TimeoutSec > 0 && st.StartedAt > 0 && now-st.StartedAt > int64(n.TimeoutSec) {
		reason := explicitTimeoutReason(session, n, st, now)
		if n.Type == NodeSend {
			reason = GuardDenialNote(session, st.TaskID, reason)
		}
		finishNode(session, run, n, OutcomeFailure, reason)
		return
	}

	switch n.Type {
	case NodeGraph:
		runGraphNode(session, run, n, st.TaskID) // only after a dispatch the daemon died inside

	case NodeSend:
		task, err := ReadTask(session, st.TaskID)
		if err != nil {
			// Task file gone (expired GC) — nothing left to correlate.
			finishNode(session, run, n, OutcomeFailure, "task record lost")
			return
		}
		denied := func(output string) string { return GuardDenialNote(session, task.ID, output) }
		switch task.Status {
		case TaskCompleted:
			if sendResponseIsNonResult(session, task) {
				if TaskExpired(task, now) {
					finishNode(session, run, n, OutcomeFailure, denied("task expired"))
				}
				return
			}
			outcome, output := deriveSendOutcome(session, n, st, task)
			finishNode(session, run, n, routableReviewOutcome(g, n.ID, outcome), denied(output))
		case TaskTimedOut, TaskFailed:
			if adoptLateAnswerToCleared(session, run, n, st, task) {
				return
			}
			if task.Status == TaskTimedOut && task.ClearedBy != "" && continueAfterRelaunch(session, run, n, st, task, now) {
				return
			}
			finishNode(session, run, n, OutcomeFailure, denied(taskEndReason(task, now)))
		default:
			if adoptLateAnswerToCleared(session, run, n, st, task) {
				return
			}
			if TaskExpired(task, now) {
				finishNode(session, run, n, OutcomeFailure, denied("task expired"))
				return
			}
			redriveStalledDispatch(session, run, n, st, task, now)
		}

	case NodeSpawn, NodeMap:
		_, _ = RefreshSpawnStatus(session)
		if err := settleMapDispatches(session, run, g, n, st); err != nil {
			finishNode(session, run, n, OutcomeFailure, "map: "+err.Error())
			return
		}
		if replaceLostWorkers(session, run, n, st, now) || resumeDeadWorkers(session, run, n, st, now) {
			return
		}
		var outcome, output string
		mapQueue := n.Type == NodeMap && len(st.MapLanes) > 0
		if mapQueue {
			done, err := advanceMapLanes(session, run, g, n, st)
			if err != nil {
				finishNode(session, run, n, OutcomeFailure, "map: "+err.Error())
				return
			}
			if !done {
				redriveStalledSpawns(session, run, n, st, now)
				return
			}
			outcome, output = mapResult(st.MapResults)
		} else {
			var done bool
			if outcome, done = spawnGroupOutcome(session, st.TaskID); !done {
				redriveStalledSpawns(session, run, n, st, now)
				return
			}
			if err := recordSeedVerdicts(session, run, n, st.TaskID); err != nil {
				LogLifecycle(session, "warn", "daemon", "graph-verdict-record-failed",
					fmt.Sprintf("%s: %s: %v — harvest retried next tick", run.ID, n.ID, err))
				return
			}
			output = spawnGroupReports(session, st.TaskID)
		}
		// Ported on anything but failure: a held node's work must reach the
		// checkout uncommitted, or the human asked to judge it cannot see it.
		if outcome != OutcomeFailure {
			summary, perr := portSpawnGroup(session, st.TaskID)
			if errors.Is(perr, errPortTransient) {
				return // node stays running, harvest retried next tick
			}
			if perr != nil {
				finishNode(session, run, n, OutcomeFailure, "harvest: "+perr.Error())
				return
			}
			if output == "" {
				output = summary
			} else {
				output += "\n" + summary
			}
			LogLifecycle(session, "info", "daemon", "graph-harvest",
				fmt.Sprintf("%s: %s — %s", run.ID, n.ID, summary))
		}
		if !mapQueue {
			output += spawnAnnotations(session, run, n, st.TaskID) // a map annotates per item
		}
		finishNode(session, run, n, outcome, output)
	}
}

// spawnAnnotations names the workers of a group whose answer established no
// outcome — replied without a verdict token, or ended without answering —
// logs a lifecycle row for each kind, and returns the note the node's output
// carries. A sentinel road only works if omitting the sentinel is loud: the
// hold is the alarm, and the note tells the human which worker to ask.
func spawnAnnotations(session string, run *GraphRun, n *Node, taskIDs string) string {
	var note string
	if silent := unattributedWorkers(session, taskIDs); len(silent) > 0 {
		LogLifecycle(session, "warn", "daemon", "graph-outcome-unattributed",
			fmt.Sprintf("%s: %s answered without a verdict token: %s",
				run.ID, n.ID, strings.Join(silent, ",")))
		note += fmt.Sprintf("\n[no verdict token from %s — outcome not established]",
			strings.Join(silent, ","))
	}
	if ended := unansweredWorkers(session, taskIDs); len(ended) > 0 {
		LogLifecycle(session, "warn", "daemon", "graph-spawn-unanswered",
			fmt.Sprintf("%s: %s worker ended without answering its seed: %s",
				run.ID, n.ID, strings.Join(ended, ", ")))
		note += fmt.Sprintf("\n[worker ended without answering its seed: %s — outcome not established]",
			strings.Join(ended, ", "))
	}
	return note + replyCountAnnotations(session, run, n, taskIDs)
}

// replyCountAnnotations logs and notes the workers of a group that replied
// more than once to their seed: an agreeing later reply is ignored
// (graph-reply-after-verdict), and a contradiction — between replies, or
// within one — is why the node holds (graph-reply-conflict).
func replyCountAnnotations(session string, run *GraphRun, n *Node, taskIDs string) string {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return ""
	}
	var note string
	for _, id := range strings.Split(taskIDs, ",") {
		for _, e := range entries {
			if e.SpawnRole != id || e.SeedMsgID == "" {
				continue
			}
			v := readSeedVerdict(session, e.SeedMsgID)
			switch {
			case v.Note != "":
				LogLifecycle(session, "warn", "daemon", "graph-reply-conflict",
					fmt.Sprintf("%s: %s worker %s: %s", run.ID, n.ID, e.SpawnRole, v.Note))
				note += fmt.Sprintf("\n[worker %s: %s — outcome held]", e.SpawnRole, v.Note)
			case len(v.Later) > 0:
				LogLifecycle(session, "info", "daemon", "graph-reply-after-verdict",
					fmt.Sprintf("%s: %s worker %s replied %d more time(s), agreeing with its first verdict (%s) — ignored",
						run.ID, n.ID, e.SpawnRole, len(v.Later), v.Outcome))
			}
		}
	}
	return note
}

// mapLaneCount is how many of a map node's items are in flight at once: one,
// on the run's single worker, unless the template sets workers (Decision 3),
// and never more than there are items.
func mapLaneCount(n *Node, items int) int {
	return min(max(n.Workers, 1), items)
}

func mapItemTask(session string, run *GraphRun, g *Graph, n *Node, item string) string {
	return graphWorkerTask(g, run.ID, n.ID, interpolateGraphMessage(session, run, nodeMessage(session, n), item))
}

// advanceMapLanes runs a map node's work queue (MUX-195 Decision 3): each
// lane whose worker has finished its item records the result and takes the
// next unassigned item — acquireSpawnWorker hands it the run's live worker,
// which for a serial map is the same one — and a lane with nothing left
// retires. It reports whether every lane has retired.
//
// Nothing moves a worker on before it is persisted: finished items' results,
// each lane's next item and the id its seed will carry (MapPending) are
// written first, and settleMapDispatches then carries the pending dispatches
// onto workers. Recorded after the reseed instead, a restart in between left
// the lane on its old item while the worker carried the next one's seed: the
// next harvest recorded item two's answer as item one's, lost item one's
// verdict, and could run item two twice (MUX-195 review must-fix). A lane
// with a dispatch pending is never harvested — its worker still carries the
// previous item's answer.
func advanceMapLanes(session string, run *GraphRun, g *Graph, n *Node, st *GraphNodeStatus) (bool, error) {
	items := splitMapItems(n.Items)
	lanes := strings.Split(st.TaskID, ",")
	if len(lanes) != len(st.MapLanes) || len(st.MapResults) != len(items) {
		return false, fmt.Errorf("queue state names %d lanes and %d results for %d workers and %d items",
			len(st.MapLanes), len(st.MapResults), len(lanes), len(items))
	}
	changed := false
	for li, role := range lanes {
		item := st.MapLanes[li]
		if item < 0 || slices.ContainsFunc(st.MapPending, func(d MapDispatch) bool { return d.Lane == li }) {
			continue
		}
		outcome, done := spawnGroupOutcome(session, role)
		if !done {
			continue
		}
		report := strings.TrimPrefix(spawnGroupReports(session, role)+spawnAnnotations(session, run, n, role), "\n")
		st.MapResults[item] = MapItemResult{Done: true, Outcome: outcome, Report: report}
		st.MapLanes[li] = -1
		changed = true
		if st.MapNext < len(items) {
			st.MapLanes[li] = st.MapNext
			st.MapPending = append(st.MapPending, MapDispatch{Lane: li, Item: st.MapNext, Seed: NewMsgID(graphSender)})
			st.MapNext++
		}
	}
	if changed {
		if err := persistMapQueue(session, run, n, st, lanes); err != nil {
			return false, err
		}
	}
	if err := settleMapDispatches(session, run, g, n, st); err != nil {
		return false, err
	}
	for _, item := range st.MapLanes {
		if item >= 0 {
			return false, nil
		}
	}
	return true, nil
}

// persistMapQueue writes a map node's queue state — lanes, results and
// pending dispatches — in one node-status write.
func persistMapQueue(session string, run *GraphRun, n *Node, st *GraphNodeStatus, lanes []string) error {
	st.TaskID = strings.Join(lanes, ",")
	return MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		s.TaskID, s.MapLanes, s.MapNext, s.MapResults, s.MapPending = st.TaskID, st.MapLanes, st.MapNext, st.MapResults, st.MapPending
	})
}

// settleMapDispatches carries each persisted lane dispatch (MapPending) onto
// a worker and points its lane there, persisting each as it lands — the one
// road from a pending dispatch to a lane. A worker already carrying the
// dispatch's seed id took it before a restart, and the lane is pointed at it
// whatever became of it since: answered, its result is harvested like any
// other; lost, replaceLostWorkers replaces it once, holding the window-gone
// precondition and the redrive cap. Its seed is re-sent only while it runs
// and only if the seed never reached the bus, so a restart never runs an
// item twice. With no such worker the item is dispatched now under that id.
// A dispatch whose run worker another node holds stays pending for a later
// tick. Seed identity implies ownership: a worker handed to another owner
// carries that owner's seed.
func settleMapDispatches(session string, run *GraphRun, g *Graph, n *Node, st *GraphNodeStatus) error {
	if len(st.MapPending) == 0 {
		return nil
	}
	items := splitMapItems(n.Items)
	lanes := strings.Split(st.TaskID, ",")
	if len(lanes) != len(st.MapLanes) {
		return fmt.Errorf("queue state names %d lanes for %d workers", len(st.MapLanes), len(lanes))
	}
	for _, d := range slices.Clone(st.MapPending) {
		if d.Lane < 0 || d.Lane >= len(lanes) || d.Item < 0 || d.Item >= len(items) {
			return fmt.Errorf("pending dispatch names lane %d item %d of %d lanes and %d items", d.Lane, d.Item, len(lanes), len(items))
		}
		w, ok := workerCarryingSeed(session, d.Seed)
		if ok {
			if w.Status == "running" {
				if err := resendMissingSeed(session, w, d.Seed); err != nil {
					return fmt.Errorf("item %d: %v", d.Item, err)
				}
			}
			LogLifecycle(session, "warn", "daemon", "graph-map-dispatch-recovered",
				fmt.Sprintf("%s: %s item %d found on %s (%s) under seed %s after an interrupted dispatch",
					run.ID, n.ID, d.Item, w.SpawnRole, w.Status, d.Seed))
		} else {
			role, err := acquireSeededWorker(session, run.ID, n.ID, n.Role, mapItemTask(session, run, g, n, items[d.Item]), d.Seed,
				activeLaneWorkers(lanes, st.MapLanes, d.Lane)...)
			if errors.Is(err, errRunWorkerBusy) || errors.Is(err, errSpawnCap) {
				continue
			}
			if err != nil {
				return fmt.Errorf("item %d: %v", d.Item, err)
			}
			w.SpawnRole = role
		}
		lanes[d.Lane] = w.SpawnRole
		st.MapPending = slices.DeleteFunc(st.MapPending, func(p MapDispatch) bool { return p.Seed == d.Seed })
		if err := persistMapQueue(session, run, n, st, lanes); err != nil {
			return err
		}
	}
	return nil
}

// workerCarryingSeed returns the newest worker whose current seed id is
// seedID.
func workerCarryingSeed(session, seedID string) (SpawnEntry, bool) {
	entries, _ := ReadSpawnEntries(session)
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].SeedMsgID == seedID {
			return entries[i], true
		}
	}
	return SpawnEntry{}, false
}

// resendMissingSeed sends w its reserved seed under seedID unless the seed
// already reached the bus — Send appends to the inbox, then the log — which
// is the case for every interruption but one between reservation and send.
func resendMissingSeed(session string, w SpawnEntry, seedID string) error {
	if _, found := FindMessageByID(session, seedID); found {
		return nil
	}
	if pending, _ := Peek(session, w.SpawnRole); slices.ContainsFunc(pending, func(m Message) bool { return m.ID == seedID }) {
		return nil
	}
	msg := NewMessage(graphSender, w.SpawnRole, "request", "spawn-task", w.Task, "")
	msg.ID = seedID
	_, err := sendSpawnSeed(session, w, msg)
	return err
}

// activeLaneWorkers lists the workers holding items on a map's other lanes.
func activeLaneWorkers(lanes []string, laneItems []int, skip int) []string {
	var busy []string
	for i, role := range lanes {
		if i != skip && laneItems[i] >= 0 {
			busy = append(busy, role)
		}
	}
	return busy
}

// mapResult folds a finished map's items into the node's outcome — failure
// over unknown over success, as for a spawn group — and its reports in item
// order.
func mapResult(results []MapItemResult) (string, string) {
	outcome := OutcomeSuccess
	var reports []string
	for _, r := range results {
		if !r.Done {
			r.Outcome = OutcomeUnknown
		}
		outcome = worseOutcome(outcome, r.Outcome)
		if r.Report != "" {
			reports = append(reports, r.Report)
		}
	}
	return outcome, strings.Join(reports, "\n")
}

// redriveStalledSpawns is the spawn/map side of executor stall
// resolution: a worker whose seeded task sits unconsumed past the stall
// threshold while its pane is idle is re-woken, with the same persisted
// bookkeeping, cap and busy rule as the send path. Cap exhaustion with
// workers still stalled fails the node — default spawn nodes carry no
// timeout, so a never-waking worker would otherwise run forever.
func redriveStalledSpawns(session string, run *GraphRun, n *Node, st *GraphNodeStatus, now int64) {
	stall := int64(TaskStallSecs() / 2)
	if st.StartedAt == 0 || now-st.StartedAt < stall || now-st.LastRedrive < 60 {
		return
	}
	stalled := idleWorkers(session, stalledSpawnWorkers(session, st.TaskID))
	if len(stalled) == 0 {
		return
	}
	if st.Redrives >= graphRedriveMax {
		finishNode(session, run, n, OutcomeFailure, fmt.Sprintf(
			"undeliverable: spawn worker(s) %s never consumed their task after %d redrives",
			strings.Join(stalled, ","), graphRedriveMax))
		return
	}
	for _, id := range stalled {
		graphSpawnWakeFn(session, id)
	}
	_ = MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		s.Redrives++
		s.LastRedrive = now
	})
	st.Redrives++
	st.LastRedrive = now
	LogLifecycle(session, "warn", "daemon", "graph-stall-redrive",
		fmt.Sprintf("%s: %s re-woke %d stalled spawn worker(s) — redrive %d/%d",
			run.ID, n.ID, len(stalled), st.Redrives, graphRedriveMax))
}

// graphSpawnWakeFn re-wakes one stalled spawn worker; a seam so tests
// observe wake attempts instead of spinning prompt-wait goroutines
// against a session that does not exist.
var graphSpawnWakeFn = func(session, spawnRole string) {
	go wakeSpawnedAgent(session, spawnRole)
}

// idleWorkers keeps the spawn roles whose pane is at its prompt: an
// unconsumed seed behind a running turn is a worker still booting or
// finishing, not a stalled one, and a wake typed into it interrupts it.
func idleWorkers(session string, roles []string) []string {
	var out []string
	for _, r := range roles {
		if graphAgentIdleFn(session, r) {
			out = append(out, r)
		}
	}
	return out
}

// stalledSpawnWorkers lists the spawn roles whose seeded task still sits
// unconsumed in their inbox.
func stalledSpawnWorkers(session, taskIDs string) []string {
	var out []string
	for _, id := range strings.Split(taskIDs, ",") {
		if HasActionableMessages(session, id) {
			out = append(out, id)
		}
	}
	return out
}

// graphRedriveMax caps executor stall redrives per dispatch before the
// node fails as undeliverable — waiting out the 600s task timeout would
// disguise a delivery failure as slowness.
const graphRedriveMax = 3

// redriveStalledDispatch is the executor-owned form of the graph-priority
// rule (MUX-123): a dispatch in flight with NO delivery receipt past the
// stall threshold is redriven via ForceDeliver from the harvest tick
// itself. Receipt absence is the trigger — a positive signal, not a pane
// scrape — and the bookkeeping lives in the node status, so it survives
// the daemon restarts that reset the watchdog's in-memory debounce (the
// suspected cause of the three live stalls this design replaces). After
// graphRedriveMax attempts the node fails loudly as undeliverable.
//
// A busy pane is never redriven, receipt or not. A Claude agent that has not
// read its inbox acks nothing, so its dispatch stays un-receipted while
// it works, and on 2026-09-09 the redrive was typed straight into the
// running commit turn — "Interrupted · What should Claude do instead?" —
// twice. Only an agent at its prompt can be stalled; a working one is
// left to the task timeout.
func redriveStalledDispatch(session string, run *GraphRun, n *Node, st *GraphNodeStatus, task Task, now int64) {
	if !TaskStalled(task, now, TaskStallSecs()) {
		return
	}
	if _, received := ReadReceipt(session, task.ID); received {
		return // the agent has it — genuinely working, not stalled
	}
	role := NormalizeBusRole(n.Role)
	if !graphAgentIdleFn(session, role) {
		return // mid-turn — see doc comment
	}
	if now-st.LastRedrive < 60 {
		return
	}
	if st.Redrives >= graphRedriveMax {
		finishNode(session, run, n, OutcomeFailure, fmt.Sprintf(
			"undeliverable: %s never received the dispatch after %d redrives", role, graphRedriveMax))
		return
	}
	_ = MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		s.Redrives++
		s.LastRedrive = now
	})
	st.Redrives++
	st.LastRedrive = now
	delivered := graphRedriveFn(session, role, task)
	LogLifecycle(session, "warn", "daemon", "graph-stall-redrive",
		fmt.Sprintf("%s: %s dispatch to %s un-receipted %ds — redrive %d/%d (delivered %d)",
			run.ID, n.ID, role, now-task.SentAt, st.Redrives, graphRedriveMax, delivered))
}

// graphRedriveFn performs the redelivery for one stalled dispatch:
// pending inbox rows deliver in bulk (undelivered work duplicates
// nothing), while the consumed case uses the TARGETED RedriveTask — the
// role-wide redrive re-injected unrelated in-flight work (review
// must-fix 2026-08-28). Package variable so tests observe delivery
// attempts rather than just bookkeeping counters.
var graphRedriveFn = func(session, role string, task Task) int {
	if HasActionableMessages(session, role) {
		if res, err := ForceDeliver(session, role, true); err == nil {
			return res.Delivered
		}
		return 0
	}
	if RedriveTask(session, task) {
		return 1
	}
	return 0
}

// graphAgentIdleFn answers whether a role's pane is at its prompt. A seam
// because IsAgentIdle reads every agent as busy where tmux is absent, which
// would silence both redrive paths under test.
var graphAgentIdleFn = IsAgentIdle

// GraphOwnsTask reports the running graph run and node whose dispatch
// created taskID. The daemon's idle-task watchdog defers to the executor
// for these: on 2026-09-09 it re-queued a duplicate of a run's commit
// dispatch and then synthesized the reply from the pane at 75s — ahead of
// the executor's own 90s force-redrive, the one path that clears a parked
// prompt — so the node finished unknown, parked on an unverified hold,
// with no commit made.
func GraphOwnsTask(session, taskID string) (runID, nodeID string, ok bool) {
	runs, err := ListGraphRuns(session)
	if err != nil {
		return "", "", false
	}
	for _, r := range runs {
		if r.State != GraphRunRunning {
			continue
		}
		statuses, err := ReadAllNodeStatuses(session, r.ID)
		if err != nil {
			continue
		}
		for id, st := range statuses {
			if st.State != GraphNodeRunning {
				continue
			}
			for _, t := range strings.Split(st.TaskID, ",") {
				if t == taskID {
					return r.ID, id, true
				}
			}
		}
	}
	return "", "", false
}

// spawnGroupOutcome inspects the comma-separated spawn ids of a spawn or
// map node. done is true when no worker is still running; the outcome is
// success only when every worker reported doing the work. An answered
// CURRENT seed is this iteration's completion whatever the entry's status
// says: a persistent (graph-keyed) worker is never reaped while its run is
// in flight, so it stays running; and a worker stopped or reaped after it
// answered has still delivered — the verdict is the answer, not the
// window (review must-fix 2026-09-09). ReseedSpawn moves SeedMsgID before
// the next iteration starts, so a prior pass's reply can never satisfy a
// new dispatch.
//
// What an answer means is read from the reply's verdict token, not from the
// fact of replying. The answered branch was a bare continue, so any reply
// yielded success and a decline was indistinguishable from work: on
// 2026-09-14 this spec's own implement worker replied "Phase 2 is a decision
// phase … No code change, no spec edit" and the node recorded success
// (Defect 3). A reply carrying no token attributes to nothing and resolves
// unknown, which holds for a human rather than advancing the pipeline.
//
// A completed worker with no answered seed is unknown, not success: the
// process ended without reporting, which is no evidence the work was done.
// It read as success, so on 2026-09-11 an implement node recorded
// "nothing to port" / success two seconds after start for a worker that
// never answered, and build dispatched on a checkout that received nothing
// (MUX-178). replaceLostWorkers usually catches a seeded worker first; what
// reaches here is a worker with no seed recorded, the same absence.
//
// Group precedence is failure > needs-decision > unknown > success: one
// worker's hold must not mask another's failure, and a mixed group fails
// rather than asking a human to approve work already known to have failed. A
// question outranks a hold because both wait on a person, and only the question
// can be answered — the answer re-dispatches the whole node either way.
func spawnGroupOutcome(session, taskIDs string) (string, bool) {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return OutcomeFailure, false
	}
	byRole := make(map[string]SpawnEntry, len(entries))
	for _, e := range entries {
		byRole[e.SpawnRole] = e
	}

	outcome := OutcomeSuccess
	for _, id := range strings.Split(taskIDs, ",") {
		e, ok := byRole[id]
		if !ok {
			outcome = OutcomeFailure
			continue
		}
		if e.SeedMsgID != "" && spawnHasResponded(session, e) {
			outcome = worseOutcome(outcome, spawnWorkerVerdict(session, e))
			continue // iteration answered — see doc comment
		}
		switch e.Status {
		case "running":
			return "", false
		case "completed":
			outcome = worseOutcome(outcome, OutcomeUnknown) // ended unanswered — see doc comment
		default: // stopped or anything else
			outcome = OutcomeFailure
		}
	}
	return outcome, true
}

// spawnWorkerVerdict reads an answered worker's own verdict token, the
// spawn road's only positive evidence that the seeded work was done.
//
// Absence is unknown, never success: the whole point is that a reply which
// says nothing about the outcome has not established one. The first reply's
// verdict stands (readSeedVerdict).
func spawnWorkerVerdict(session string, e SpawnEntry) string {
	return readSeedVerdict(session, e.SeedMsgID).Outcome
}

// outcomeRank orders the outcomes a group folds, worst first.
var outcomeRank = map[string]int{OutcomeFailure: 0, OutcomeNeedsDecision: 1, OutcomeUnknown: 2, OutcomeSuccess: 3}

// worseOutcome folds one worker's verdict into a group's: failure, then
// needs-decision, then unknown, then success. An outcome outside that list
// ranks as unknown, so nothing unrecognised can pass as success.
func worseOutcome(a, b string) string {
	rank := func(o string) int {
		if r, ok := outcomeRank[o]; ok {
			return r
		}
		return outcomeRank[OutcomeUnknown]
	}
	worst := a
	if rank(b) < rank(a) {
		worst = b
	}
	if _, known := outcomeRank[worst]; !known {
		return OutcomeUnknown
	}
	return worst
}

// unattributedWorkers names the answered workers of a group whose replies
// carried no verdict token.
//
// A sentinel road only works if omitting the sentinel is loud. The hold
// itself is the alarm, and this is what tells the human reading it which
// worker to go and ask.
func unattributedWorkers(session, taskIDs string) []string {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return nil
	}
	byRole := make(map[string]SpawnEntry, len(entries))
	for _, e := range entries {
		byRole[e.SpawnRole] = e
	}
	var silent []string
	for _, id := range strings.Split(taskIDs, ",") {
		e, ok := byRole[id]
		if !ok || e.SeedMsgID == "" || !spawnHasResponded(session, e) {
			continue
		}
		if !readSeedVerdict(session, e.SeedMsgID).Found {
			silent = append(silent, e.SpawnRole)
		}
	}
	return silent
}

// unansweredWorkers describes each completed worker of a group that ended
// without answering its seed — the workers spawnGroupOutcome holds as
// unknown — naming the seed, or its absence, so the human reading the hold
// knows which worker never reported.
func unansweredWorkers(session, taskIDs string) []string {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return nil
	}
	byRole := make(map[string]SpawnEntry, len(entries))
	for _, e := range entries {
		byRole[e.SpawnRole] = e
	}
	var ended []string
	for _, id := range strings.Split(taskIDs, ",") {
		e, ok := byRole[id]
		if !ok || e.Status != "completed" || spawnHasResponded(session, e) {
			continue
		}
		if e.SeedMsgID == "" {
			ended = append(ended, e.SpawnRole+" (no seed recorded)")
		} else {
			ended = append(ended, e.SpawnRole+" (seed "+e.SeedMsgID+" never answered)")
		}
	}
	return ended
}

// spawnGroupReports joins the reply payloads of a spawn group's workers.
//
// A spawn node's recorded output was the port summary alone, so what the
// worker actually said reached no one: a worker whose job is to decide or
// investigate ports no files, and "nothing to port" is the whole record of
// an iteration that may have produced a report someone downstream needs.
// Reports lead the node's output and the summary trails it, because the
// summary is short, also carried on the graph-harvest lifecycle row, and
// the report is what a reader and ${output:<node-id>} are after.
//
// Keyed on the entry's CURRENT SeedMsgID, which ReseedSpawn moves before
// the next iteration starts, so a prior pass's reply can never be read as
// this dispatch's report.
func spawnGroupReports(session, taskIDs string) string {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return ""
	}
	byRole := make(map[string]SpawnEntry, len(entries))
	for _, e := range entries {
		byRole[e.SpawnRole] = e
	}
	var parts []string
	for _, id := range strings.Split(taskIDs, ",") {
		e, ok := byRole[id]
		if !ok || e.SeedMsgID == "" {
			continue
		}
		if payload := spawnReplyPayload(session, e.SeedMsgID); payload != "" {
			parts = append(parts, payload)
		}
	}
	return strings.Join(parts, "\n")
}

// spawnReplyPayload returns the worker's reply to a seed message: the first,
// whose verdict stands, followed by any later replies, each labelled, so the
// person reading a held node sees everything the worker said.
//
// The bus log is read rather than the delivery status alone: MarkResponded
// overwrites the seed's ResponseID on every reply, so the status names only the
// last, and records it only onto an existing status file (seedReplies).
func spawnReplyPayload(session, seedID string) string {
	replies := seedReplies(session, seedID)
	if len(replies) == 0 {
		return ""
	}
	payload := replies[0].Payload
	for _, r := range replies[1:] {
		payload += fmt.Sprintf("\n[later reply %s]: %s", r.ID, r.Payload)
	}
	return payload
}

// lostSpawnWorkers lists a node's workers whose entry is terminal —
// stopped by hand, or completed because the window vanished — while
// their current seed is unanswered: work that ended without a result.
// Entries that predate SeedMsgID keep the window-gone-only lifecycle,
// where a gone window is the completion.
func lostSpawnWorkers(session, taskIDs string) []SpawnEntry {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return nil
	}
	byRole := make(map[string]SpawnEntry, len(entries))
	for _, e := range entries {
		byRole[e.SpawnRole] = e
	}
	var lost []SpawnEntry
	for _, id := range strings.Split(taskIDs, ",") {
		e, ok := byRole[id]
		if !ok || e.Status == "running" || e.SeedMsgID == "" || spawnHasResponded(session, e) {
			continue
		}
		lost = append(lost, e)
	}
	return lost
}

// replaceLostWorkers re-dispatches a spawn or map node's lost workers
// (lostSpawnWorkers) with the same current task, and reports whether it
// acted. The replacement comes from acquireSpawnWorker — another live worker
// of the run, the session's idle worker, or a fresh one — and only once
// lostWindowsGone has seen the lost window gone, so a redrive never leaves
// the run two live workers (MUX-195); a run worker another node holds is
// waited for the same way. A lost worker is a delivery failure, not
// a verdict: on 2026-09-09 the parked implement worker of a spec-to-pr run
// was stopped as a leftover seconds after the loop re-seeded it for the
// next phase, spawnGroupOutcome read the stopped entry as failure, and
// the run died on "no live edge" with the phase untouched. Replacement
// shares the redrive cap and bookkeeping with the stall paths, so a
// worker that keeps disappearing fails the node loudly after
// graphRedriveMax; cancelling the run is how work is stopped on purpose.
//
// Each replacement is recorded on the node before the next is started,
// and a start or record failure stops every replacement this call
// launched before failing the node: a map node whose second replacement
// failed would otherwise leave the first editing the shared checkout
// under a node that no longer names it (review must-fix 2026-09-09). A
// replacement that could not be stopped is named in the node's output
// as still live, so the failure never implies a cleanup it could not
// verify. launched holds spawn roles (acquireSpawnWorker's return), so the
// stop goes through stopSpawnRole: StopSpawn keys on the entry ID, and
// every role handed to it once failed "spawn not found" while the
// replacement kept running (MUX-182 Phase 1).
func replaceLostWorkers(session string, run *GraphRun, n *Node, st *GraphNodeStatus, now int64) bool {
	lost := lostSpawnWorkers(session, st.TaskID)
	if len(lost) == 0 {
		return false
	}
	names := make([]string, 0, len(lost))
	for _, e := range lost {
		names = append(names, e.SpawnRole)
	}
	if st.Redrives >= graphRedriveMax {
		finishNode(session, run, n, OutcomeFailure, fmt.Sprintf(
			"worker lost: %s ended before answering, %d replacements exhausted", strings.Join(names, ","), graphRedriveMax))
		return true
	}
	if !lostWindowsGone(session, run, n, lost) {
		return true
	}
	ids := strings.Split(st.TaskID, ",")
	var launched []string
	failClosed := func(reason string) bool {
		var live []string
		for _, role := range launched {
			if _, err := stopSpawnRole(session, role); err != nil {
				live = append(live, role+" ("+err.Error()+")")
			}
		}
		msg := fmt.Sprintf("worker replacement failed after %d of %d: %s", len(launched), len(lost), reason)
		if len(live) > 0 {
			msg += "; still live: " + strings.Join(live, ", ")
		}
		finishNode(session, run, n, OutcomeFailure, msg)
		return true
	}
	for _, e := range lost {
		others := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == e.SpawnRole })
		fresh, err := acquireSpawnWorker(session, run.ID, n.ID, e.Role, e.Task, others...)
		if (errors.Is(err, errRunWorkerBusy) || errors.Is(err, errSpawnCap)) && len(launched) == 0 {
			LogLifecycle(session, "warn", "daemon", "graph-spawn-replace-held",
				fmt.Sprintf("%s: %s lost worker %s: replacement waits — %v", run.ID, n.ID, e.SpawnRole, err))
			return true
		}
		if err != nil {
			return failClosed(err.Error())
		}
		launched = append(launched, fresh)
		for i := range ids {
			if ids[i] == e.SpawnRole {
				ids[i] = fresh
			}
		}
		taskID := strings.Join(ids, ",")
		if err := MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
			s.TaskID = taskID
		}); err != nil {
			return failClosed("record " + fresh + ": " + err.Error())
		}
		st.TaskID = taskID
		LogLifecycle(session, "warn", "daemon", "graph-spawn-replaced",
			fmt.Sprintf("%s: %s worker %s %s before answering — replaced by %s (%d/%d)",
				run.ID, n.ID, e.SpawnRole, e.Status, fresh, st.Redrives+1, graphRedriveMax))
	}
	_ = MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		s.Redrives++
		s.LastRedrive = now
	})
	st.Redrives++
	st.LastRedrive = now
	return true
}

// lostWindowsGone reports whether every lost worker's window is proven gone,
// the precondition for replacing it (MUX-195): a replacement launched beside
// a window still live would give the run a second worker. A live window is
// killed and the replacement waits for a later tick to see it gone; a lookup
// that fails proves nothing and waits too. The wait spends no replacement.
func lostWindowsGone(session string, run *GraphRun, n *Node, lost []SpawnEntry) bool {
	gone := true
	for _, e := range lost {
		live, err := spawnWindowLookupFn(session, e.Window)
		if err == nil && !live {
			continue
		}
		gone = false
		state := "unconfirmed (" + fmt.Sprint(err) + ")"
		if err == nil {
			state = "still live — killed"
			if kerr := spawnKillWindowFn(session, e.Window); kerr != nil {
				state = "still live — kill failed: " + kerr.Error()
			}
		}
		LogLifecycle(session, "warn", "daemon", "graph-spawn-replace-held",
			fmt.Sprintf("%s: %s lost worker %s (%s): window %s; replacement waits until it is gone",
				run.ID, n.ID, e.SpawnRole, e.Status, state))
	}
	return gone
}

// sendResponseIsNonResult reports whether a completed task's recorded response
// is provider chrome rather than an answer the agent composed.
//
// Such a task is completed but unanswered, so the node must neither succeed nor
// hold on it: an unknown outcome raises a human gate, and asking a user to
// approve a horizontal rule is how three spec-to-pr runs stalled on 2026-09-08.
// The node stays running until a genuine reply re-completes the task (acceptReply,
// at Send) or the task expires. The harvester checks that expiry itself: every
// other timeout road lists only in-flight or timed-out tasks, so a task
// completed by chrome is never revisited by them, and a node with no
// TimeoutSec would otherwise run forever.
//
// This is the graph's own guard, not the primary one. Chrome should never reach
// an inbox (dropsAsProviderChrome) nor be synthesized by the daemon
// (task-nonresult-ignored); this is the layer that makes their inevitable
// misses harmless rather than gate-raising.
//
// A response that echoes its own request (echoesRequest) is a non-result too
// (MUX-198): request text names the verdict and routing tokens it asks for
// (`NO-ACTIONABLE-COMMENTS`, `CI-GREEN`), so a captured echo (MUX-154) would
// otherwise route a node on a report nobody gave — 110-pr-merge's
// recheck-comments straight to merge.
func sendResponseIsNonResult(session string, task Task) bool {
	resp, ok := FindMessageByID(session, task.ResponseID)
	if !ok {
		return false
	}
	return LooksLikeNonResult(resp.Payload) || echoesRequest(resp.Payload, task.Payload)
}

// echoWindowWords is how many consecutive request words a response must
// reproduce, at the request's opening or close, to count as an echo of it.
const echoWindowWords = 20

// echoFragmentMinWords is the shortest response that counts as an echo when it
// is nothing but a slice of its request.
const echoFragmentMinWords = 6

// echoesRequest reports whether a response is an echo of its request, on
// either of two shapes:
//
//   - it contains the opening or closing echoWindowWords words of a request at
//     least that long — a whole or scrolled echo, possibly with chrome around it;
//   - it consists solely of a run of at least echoFragmentMinWords consecutive
//     request words, ignoring a trailing `EXIT n` — a wrapped or truncated
//     fragment such as Codex's lastComposedLine, which can carry a routing token
//     (`token CI-GREEN; if any failed`) in far fewer than echoWindowWords words.
//
// Words are compared case-folded and stripped of punctuation, so a TUI's line
// wrapping, borders and quote markers cannot hide an echo. A window is probed
// only at the ends: a request's middle often carries upstream output
// (`${output:…}`) that a genuine reply may legitimately quote, whereas its
// opening is the template's own instruction and its close, on every seeded
// node, the fixed verdictTokenInstruction. The fragment shape needs no such
// restriction because a genuine reply adds words of its own; one that is
// wholly a request slice holds the node rather than routing it.
func echoesRequest(response, request string) bool {
	req := echoWords(request)
	respWords := echoWords(response)
	if isRequestFragment(respWords, req) {
		return true
	}
	if len(req) < echoWindowWords {
		return false
	}
	resp := joinWords(respWords)
	return strings.Contains(resp, joinWords(req[:echoWindowWords])) ||
		strings.Contains(resp, joinWords(req[len(req)-echoWindowWords:]))
}

// isRequestFragment reports whether resp, less a trailing `exit <digits>`
// sentinel, is at least echoFragmentMinWords words long and appears verbatim
// as a contiguous run of req.
func isRequestFragment(resp, req []string) bool {
	if n := len(resp); n >= 2 && resp[n-2] == "exit" && isDigits(resp[n-1]) {
		resp = resp[:n-2]
	}
	if len(resp) < echoFragmentMinWords {
		return false
	}
	return strings.Contains(joinWords(req), joinWords(resp))
}

func joinWords(words []string) string {
	return " " + strings.Join(words, " ") + " "
}

func echoWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// deriveSendOutcome maps a completed task to an outcome per the
// provenance doctrine: an authoritative history row for the target role
// newer than dispatch is the verdict; a response with action "error" is
// a failure; everything else is unknown.
//
// A row only counts for a node whose action it could testify for
// (rowAttributesTo). Recency and a role were the whole test before, so any
// command the role happened to run stood in for the dispatched work — the
// 2026-09-03 shape, where "a git command ran" answered "reply to the PR
// comments". An unattributable row is not demoted to a weaker signal; it is
// not evidence, and the node falls through to the agent's own token.
//
// Two independent signals that disagree establish nothing, so an attributable
// row and a sentinel that contradict each other resolve unknown and hold. The
// row describes a command, not the task, and that is wrong in both
// directions: on 2026-09-14 a `pnpm test` typo failed, the unclassified
// `pnpm exec jest` re-run passed, and the node recorded failure — three fix
// iterations and eight stuck-gates repairing a suite that was green
// (Defect 4). Trusting the sentinel over the row instead would reopen the
// forgery road the provenance work closed, and holding costs one approval
// where the mirror cost eight.
//
// A review node is decided by its findings counts alone — see
// reviewFindingsOutcome.
func deriveSendOutcome(session string, n *Node, st *GraphNodeStatus, task Task) (string, string) {
	output := ""
	if resp, ok := FindMessageByID(session, task.ResponseID); ok {
		output = resp.Payload
		if resp.Action == "error" {
			return OutcomeFailure, output
		}
	}
	if n.Action == "review" {
		if outcome, ok := reviewFindingsOutcome(output); ok {
			return outcome, output
		}
		LogLifecycle(session, "warn", "daemon", "graph-review-uncounted",
			fmt.Sprintf("%s: the review reply carries no findings count line — holding", n.ID))
		return OutcomeUnknown, output
	}

	claimed, claimFound := parseExitSentinel(output)
	role := NormalizeBusRole(n.Role)

	attributable := func(e ConsoleEntry) bool { return rowAttributesTo(session, role, n.Action, e) }
	if row, ok := latestAuthoritativeRowFunc(session, role, st.StartedAt, attributable); ok {
		if row.Outcome == OutcomeSuccess || row.Outcome == OutcomeFailure {
			if claimFound && claimed != row.Outcome {
				LogLifecycle(session, "warn", "daemon", "graph-outcome-conflict",
					fmt.Sprintf("%s: observed %s (%s) contradicts the agent's %s — holding",
						n.ID, row.Outcome, row.Command, claimed))
				return OutcomeUnknown, output
			}
			return row.Outcome, output
		}
	}
	if claimFound {
		return claimed, output
	}
	if row, ok := latestAuthoritativeRow(session, role, st.StartedAt); ok {
		LogLifecycle(session, "warn", "daemon", "graph-outcome-untied",
			fmt.Sprintf("%s: a %s row (%s) cannot testify for action %q — holding",
				n.ID, row.Outcome, row.Command, n.Action))
	}
	return OutcomeUnknown, output
}

// actionEvidenceTypes maps a node action to the command types whose rows can
// testify that the action was carried out.
//
// An action listed here is evidenced by a command, so a row of any other type
// is another command's verdict wearing this node's name.
var actionEvidenceTypes = map[string][]CommandType{
	"build":  {CmdBuild, CmdBuildPrecheck},
	"test":   {CmdTest, CmdTestPrecheck},
	"deploy": {CmdDeploy, CmdDeployApply},
}

// actionEvidenceCommands narrows the actions one CommandType cannot separate.
//
// CmdGit covers commit, push, merge, rebase, tag and `gh pr create` alike, so
// the type alone cannot tell "the commit was made" from "some git command
// ran" — the 2026-09-03 shape this spec exists to close, one level down. A
// commit node downstream of a human gate is the worst place to accept another
// command's verdict, so these actions are matched on the command itself.
var actionEvidenceCommands = map[string][]string{
	"commit":      {"git*commit"},
	"checkout":    {"git*checkout", "git*switch"},
	"pr-checkout": {"gh*pr*checkout", "git*checkout", "git*switch"},
}

// actionsWithoutCommandEvidence are the actions no command can evidence.
//
// Reviewing a diff, updating a doc, reading a PR or posting a comment leave
// no classified command behind, so any row found in their window belongs to
// something else the agent happened to run. This is the 2026-09-03 shape: a
// node asked to reply to PR comments was recorded success because the commit
// role had run a git command after dispatch — "a git command ran" standing in
// for "the comments were answered". These nodes are attributed by the agent's
// own token instead, which is why option 3 and option 4 were both needed.
var actionsWithoutCommandEvidence = map[string]bool{
	"review": true, "update-docs": true, "verify-spec": true, "close-spec": true,
	"record-decision": true, "docs-fix": true, SpecChangeAction: true,
	"pr-read": true, "pr-diff": true, "pr-review": true,
	"comment": true, "story-read": true, "story-select": true, "story-loop-done": true,
	"jira-write": true, "jira-read": true, "issue-update": true,
	"issue-read": true, "issue-write": true,
	"edit": true, "spawn-task": true,
}

// rowAttributesTo reports whether an authoritative row, read from role's
// history, can testify that a node's dispatched action was carried out.
//
// Actions are matched on the command where a CommandType is too coarse to
// separate them, on the type otherwise. The type is staged for role through
// StageForRole — the rule the hook used to choose the history file the row
// sits in — so a build agent's failing `go vet`, filed as a build precheck,
// testifies for its build node. Classified without the role it read as a test
// precheck and was refused, leaving the node to the agent's claim even where
// the row contradicted it (MUX-218).
//
// An action in neither table keeps the pre-attribution behaviour — the row
// decides. That is deliberate: `run` and `watch` mint a row for ANY command
// their role executes (the CmdUnknown branch), so refusing those rows would
// convert every such node into a permanent hold, and their agents are not
// instructed to emit a token to hold onto instead. A fix that holds
// everything is not a fix; the residual is recorded rather than closed here.
func rowAttributesTo(session, role, action string, row ConsoleEntry) bool {
	if globs, ok := actionEvidenceCommands[action]; ok {
		return matchPatterns(stripCommandPrefix(row.Command), globs, true)
	}
	if types, ok := actionEvidenceTypes[action]; ok {
		got := StageForRole(session, role, ClassifyCommand(row.Command))
		for _, t := range types {
			if t == got {
				return true
			}
		}
		return false
	}
	return !actionsWithoutCommandEvidence[action]
}

// exitSentinelRe matches a self-reported exit code such as "EXIT=0",
// anchored at a word boundary so it cannot fire inside a longer token.
var exitSentinelRe = regexp.MustCompile(`(?:^|\s)EXIT=(\d{1,5})\b`)

// parseExitSentinel reports the outcome carried by an `EXIT=<n>` sentinel
// in a bus response body, zero being success.
//
// The last sentinel wins: an agent's report ends with its verdict, whereas
// a copy of the instruction that asked for the sentinel precedes it. That
// ordering is the only defence against a response that echoes its own
// request — a live defect (MUX-154) in which a provider's TUI status line
// or prompt text is captured as the reply — so a request whose text
// contains a literal exit code can still be misread as a result. Requests
// should say "EXIT=<n>", never "EXIT=0".
func parseExitSentinel(payload string) (string, bool) {
	matches := exitSentinelRe.FindAllStringSubmatch(payload, -1)
	if len(matches) == 0 {
		return "", false
	}
	code, err := strconv.Atoi(matches[len(matches)-1][1])
	if err != nil {
		return "", false
	}
	if code == 0 {
		return OutcomeSuccess, true
	}
	return OutcomeFailure, true
}

// latestAuthoritativeRow returns the newest console-history entry for a
// role with a real verdict (non-unknown outcome) recorded at or after since.
//
// An observed row outranks a self-report. Both were once "the authoritative
// path", so a `muxcode log --exit-code 0` sat level with what a hook watched
// happen and, being newer, won — an agent could overwrite a real failure by
// describing itself. A self-report is still returned when nothing observed the
// work, because the non-hook providers have no other road and holding every
// one of their nodes is not a fix.
//
// A `hook` row is observed evidence only when its transcript witness confirms
// it (corroborateHookRow, MUX-185): the label is written by the writer, so a
// line appended by hand, or a crafted payload piped into `muxcode hook bash`,
// could otherwise claim it. Every refusal is logged once as
// history-row-rejected. A row its own witness contradicts — wrong exit code or
// outcome, another command, a background or unfinished call, a transcript
// outside the provider's root — is no evidence at all. A row naming no
// witness (a legacy row inside the node's window, or a witness-less road) is
// returned relabelled self-reported, ranked below every genuine self-report:
// evidence of last resort only. Genuine hook rows come only from roads that
// always supply a witness (Claude, hook-road Codex, agy), so this costs no road its
// observed evidence.
func latestAuthoritativeRow(session, role string, since int64) (ConsoleEntry, bool) {
	return latestAuthoritativeRowFunc(session, role, since, nil)
}

// latestAuthoritativeRowFunc is latestAuthoritativeRow with an extra
// acceptance test applied to each candidate, so a caller can require a row to
// be attributable to its own dispatch without duplicating the source
// precedence above. A nil accept takes any row.
func latestAuthoritativeRowFunc(session, role string, since int64, accept func(ConsoleEntry) bool) (ConsoleEntry, bool) {
	entries := ReadConsoleEntries(HistoryPath(session, role), 0)
	var selfReported, unwitnessed ConsoleEntry
	var haveSelfReported, haveUnwitnessed bool
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.TS < since || e.Outcome == OutcomeUnknown || e.Outcome == "" {
			continue
		}
		if accept != nil && !accept(e) {
			continue
		}
		switch e.Source {
		case SourceHook:
			reason := corroborateHookRow(e)
			if reason == "" {
				return e, true
			}
			logHistoryRowRejected(session, role, e, reason)
			if reason == reasonNoWitness && !haveUnwitnessed {
				e.Source = SourceSelfReported
				unwitnessed, haveUnwitnessed = e, true
			}
		case SourceSelfReported:
			if !haveSelfReported {
				selfReported, haveSelfReported = e, true
			}
		}
		// Any other source — synthesized, legacy, or unrecognised — is not evidence.
	}
	if haveSelfReported {
		return selfReported, true
	}
	return unwitnessed, haveUnwitnessed
}

// harvestWaitingNode releases human gates whose approval marker has
// appeared and wait_event nodes whose event has been observed on the bus.
func harvestWaitingNode(session string, run *GraphRun, n *Node, st *GraphNodeStatus) {
	switch n.Type {
	case NodeWaitHuman:
		marker, err := os.ReadFile(graphApprovalPath(session, run.ID, n.ID, "approved"))
		if err != nil {
			return
		}
		if !gateApprovalHolds(session, run, n.ID, marker) {
			return
		}
		if n.TrackerConsent {
			prompt, shown := gatePrompt(session, run, n)
			if !shown {
				reshowConsentGate(session, run, n)
				return
			}
			if err := recordTrackerGrant(session, run, n, approvalGrantedBy(marker), prompt); err != nil {
				LogLifecycle(session, "warn", "daemon", "graph-tracker-grant-failed",
					fmt.Sprintf("%s: %s: %v — the gate stays shut", run.ID, n.ID, err))
				return
			}
		}
		output := "approved"
		if n.AnswersFor != "" {
			record, ok := releaseDecisionGate(session, run, n, marker)
			if !ok {
				return
			}
			output = record
		}
		if n.RetryKeepsApproval {
			if recordRunScope(session, run.ID) != nil {
				return
			}
			_ = os.Remove(rearmReasonPath(session, run.ID, n.ID))
		}
		if n.AdoptsTree {
			if pending, held := readPendingMarker(session, run.ID, n.ID); held && !approvalMatchesHold(pending, marker) {
				discardStaleApproval(session, run.ID, n.ID)
				return
			}
			if err := adoptForeignFiles(session, run.ID, n.ID, approvalGrantedBy(marker)); err != nil {
				LogLifecycle(session, "warn", "daemon", "graph-own-work-record-failed",
					fmt.Sprintf("%s: %s: the approved files could not be adopted (%v) — the gate stays shut", run.ID, n.ID, err))
				return
			}
			for _, state := range []string{"notified", "notice-failed"} {
				_ = os.Remove(graphApprovalPath(session, run.ID, n.ID, state))
			}
		}
		_ = os.Remove(graphApprovalPath(session, run.ID, n.ID, "pending"))
		finishNode(session, run, n, OutcomeSuccess, output)

	case NodeWaitEvent:
		// Released by any bus message whose action equals the node's event
		// name, sent at or after the node began waiting (UpdatedAt stamps
		// the waiting transition).
		if eventObservedSince(session, n.Event, st.UpdatedAt) {
			finishNode(session, run, n, OutcomeSuccess, "event "+n.Event)
		}
	}
}

// gatePrompt is the text a gate showed the person — its pending marker — and
// whether that marker could be read. It is never rebuilt from current outputs:
// a tracker consent binds only the items the person saw (MUX-256 review).
func gatePrompt(session string, run *GraphRun, n *Node) (string, bool) {
	var p struct {
		Message string `json:"message"`
	}
	if data, err := os.ReadFile(graphApprovalPath(session, run.ID, n.ID, "pending")); err == nil &&
		json.Unmarshal(data, &p) == nil && p.Message != "" {
		return p.Message, true
	}
	return "", false
}

// reshowConsentGate handles a tracker consent approved while its displayed
// prompt is unreadable: the approval cannot be bound to what the person saw,
// so it is discarded and the gate shown again with its current text, for a
// fresh approval.
func reshowConsentGate(session string, run *GraphRun, n *Node) {
	_ = os.Remove(graphApprovalPath(session, run.ID, n.ID, "approved"))
	prompt := interpolateGraphMessage(session, run, nodeMessage(session, n), "")
	err := atomicWriteJSON(graphApprovalPath(session, run.ID, n.ID, "pending"), map[string]string{"message": prompt})
	LogLifecycle(session, "warn", "daemon", "graph-tracker-grant-failed",
		fmt.Sprintf("%s: %s: the consent's displayed prompt could not be read — approval discarded, gate re-shown for a fresh approval (%v)", run.ID, n.ID, err))
}

// eventObservedSince scans the bus log (newest first) for a message with
// the given action at or after since.
func eventObservedSince(session, action string, since int64) bool {
	msgs, err := readMessages(LogPath(session))
	if err != nil {
		return false
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].TS < since {
			return false
		}
		if msgs[i].Action == action {
			return true
		}
	}
	return false
}

// successorsAllHumanGates reports whether every success edge out of nodeID
// lands on a wait_human node, there being at least one such edge.
//
// It exempts a node from the unverified hold. The hold exists to stop unproven
// work advancing a pipeline into irreversible actions; when every success edge
// lands on a human gate, that person is already the next step, so holding
// charges a second approval to reach the first and both carry the same
// decision. Nothing mutates in between, so the guarantee is unchanged.
//
// A node with no success edge is not exempt: releasing it would route nothing,
// and ending the run silently is worse than asking.
func successorsAllHumanGates(g *Graph, byID map[string]*Node, nodeID string) bool {
	found := false
	for _, e := range g.Edges {
		if e.From != nodeID || edgeOutcome(e) != OutcomeSuccess {
			continue
		}
		n, ok := byID[e.To]
		if !ok || n.Type != NodeWaitHuman {
			return false
		}
		found = true
	}
	return found
}

// routeFinishedNodes fires the outgoing edges of every finished node not
// yet routed, arming targets (and re-arming finished loop targets). A
// failure outcome with no live edge fails the whole run — except at an
// advisory node, which ends where it stands on any outcome its edges do not
// name, neither failing the run nor holding it for approval: a tracker update
// that could not be made is reported in its output, and the run goes on
// (MUX-256). A needs-decision outcome with no edge that may still fire parks
// the node for the user's answer (parkOnDecision): it neither advances nor
// fails the run, even at a spent cap (MUX-267 decision D4).
func routeFinishedNodes(session string, run *GraphRun, g *Graph, byID map[string]*Node, statuses map[string]*GraphNodeStatus) {
	for id, st := range statuses {
		if st.Routed || (st.State != GraphNodeDone && st.State != GraphNodeFailed) {
			continue
		}

		var matching []Edge
		for _, e := range g.Edges {
			if e.From == id && edgeOutcome(e) == st.Outcome {
				matching = append(matching, e)
			}
		}
		if n := byID[id]; len(matching) == 0 && n != nil && n.Advisory {
			_ = MutateNodeStatus(session, run.ID, id, func(s *GraphNodeStatus) { s.Routed = true })
			continue
		}
		// Unknown outcome with no explicit unknown edge: held for approval
		// rather than assumed successful, unless a human gate is next anyway.
		if len(matching) == 0 && st.Outcome == OutcomeUnknown {
			if !successorsAllHumanGates(g, byID, id) && !unverifiedHoldReleased(session, run, g, id) {
				continue
			}
			for _, e := range g.Edges {
				if e.From == id && edgeOutcome(e) == OutcomeSuccess {
					matching = append(matching, e)
				}
			}
		}

		limits, ok := edgeIterationLimits(session, matching)
		if !ok {
			continue
		}
		if st.Outcome == OutcomeNeedsDecision && !edgeLive(run, matching, limits) {
			parkOnDecision(session, run, g, id)
			continue
		}
		fired, exhausted := 0, 0
		for i, e := range matching {
			key := EdgeFireKey(e)
			if (e.MaxIterations > 0 || e.MaxIterationsFromActiveSpec) && run.EdgeFires[key] >= limits[i] {
				exhausted++
				LogLifecycle(session, "warn", "daemon", "graph-loop-exhausted",
					fmt.Sprintf("%s: edge %s exhausted after %d iterations", run.ID, key, limits[i]))
				continue
			}
			if run.EdgeFires == nil {
				run.EdgeFires = map[string]int{}
			}
			run.EdgeFires[key]++
			resetLoopBudgets(session, run, g, e)
			clearEdgeOutputs(session, run, e)
			fired++
			armTarget(session, run, g, byID, e.To)
		}
		_ = WriteGraphRun(session, run)

		// A failure with nowhere to route fails the run; a success with no
		// edges is a normal terminal path — UNLESS an exhausted cap is what
		// suppressed the route. A cap shortfall must be a loud failure,
		// never a run that looks complete with work unattempted (MUX-121
		// plan finding: gate-retries silently costing the last phase).
		if fired == 0 && (st.Outcome == OutcomeFailure || exhausted > 0) {
			firstFailure := run.State != GraphRunFailed
			run.State = GraphRunFailed
			_ = WriteGraphRun(session, run)
			PurgeSessionArtifacts(session, "graph run "+run.ID+" failed")
			reason := "failed with no live edge"
			if st.Outcome != OutcomeFailure {
				reason = "loop cap exhausted with its edge suppressed — remaining work never attempted"
			}
			LogLifecycle(session, "warn", "daemon", "graph-run-failed",
				fmt.Sprintf("%s: node %s %s", run.ID, id, reason))
			if firstFailure {
				notifyRunFailed(session, run, id, reason)
				sendTrackerNotice(session, run, g, trackerNoticeEvents[0], id)
			}
		}

		_ = MutateNodeStatus(session, run.ID, id, func(s *GraphNodeStatus) {
			s.Routed = true
		})
	}
}

// notifyRunFailed sends edit one graph-failed request naming the node, the
// reason and the retry command, and wakes it — the failure counterpart of
// settleRun's graph-complete. Sent once per run: when parallel nodes fail in
// one tick, only the first to fail the run is named. On 2026-12-04 a 55-defect-backlog-loop run failed
// on an exhausted fix cap with only a lifecycle row, and sat unnoticed for 30
// minutes until the user asked for status.
func notifyRunFailed(session string, run *GraphRun, nodeID, reason string) {
	msg := NewMessage(graphSender, "edit", "request", "graph-failed",
		fmt.Sprintf("Graph run %s (%s) FAILED at node %s: %s. Status: muxcode graph status %s. Resume once fixed: muxcode graph retry %s --from <node>",
			run.ID, run.Template, nodeID, reason, run.ID, run.ID), "")
	_ = SendNoCC(session, msg)
	_ = Notify(session, "edit")
}

// edgeIterationLimits returns the cap each edge enforces as it fires. A
// max_iterations_from_active_spec edge reads the phase count of the spec
// active now; with no readable spec its limit is 0, so a fire is refused and
// the run fails loudly rather than loops on nothing. ok is false when the repo
// dir is unresolvable this tick: the caller leaves the node unrouted and asks
// again next tick, since routing on a guess would either loop or fail a run.
func edgeIterationLimits(session string, edges []Edge) (limits []int, ok bool) {
	limits = make([]int, len(edges))
	for i, e := range edges {
		if !e.MaxIterationsFromActiveSpec {
			limits[i] = e.MaxIterations
			continue
		}
		path, specOK, transient, _ := activeSpecFile(session)
		if transient {
			return nil, false
		}
		if !specOK {
			continue
		}
		if phases, err := SpecPhases(path); err == nil {
			limits[i] = len(phases)
		}
	}
	return limits, true
}

// resetLoopBudgets clears the fire counts of the edges a firing edge names in
// ResetsIterations and logs graph-loop-budget-reset with the phase entered.
// It mutates only run: the caller persists it in the same WriteGraphRun as
// the fire itself, so a restarted daemon can never read the fire without the
// reset — the counter it resumes on is always the current pass's.
func resetLoopBudgets(session string, run *GraphRun, g *Graph, e Edge) {
	if len(e.ResetsIterations) == 0 {
		return
	}
	var cleared []string
	for _, ref := range e.ResetsIterations {
		for _, t := range g.resetTargets(ref) {
			key := EdgeFireKey(t)
			cleared = append(cleared, fmt.Sprintf("%s (was %d)", key, run.EdgeFires[key]))
			delete(run.EdgeFires, key)
		}
	}
	LogLifecycle(session, "info", "daemon", "graph-loop-budget-reset",
		fmt.Sprintf("%s: edge %s entering %s cleared %s",
			run.ID, EdgeFireKey(e), resolveCurrentPhaseText(session), strings.Join(cleared, ", ")))
}

// clearEdgeOutputs erases the recorded report of every node a firing edge names
// in ClearsOutputs, so ${output:<id>} reads as "no report recorded" until the
// node runs again instead of replaying the previous pass.
func clearEdgeOutputs(session string, run *GraphRun, e Edge) {
	for _, id := range e.ClearsOutputs {
		if err := MutateNodeStatus(session, run.ID, id, func(st *GraphNodeStatus) { st.Output = "" }); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-output-clear-failed",
				fmt.Sprintf("%s: edge %s could not clear the output of %s: %v", run.ID, EdgeFireKey(e), id, err))
		}
	}
}

// armTarget moves an edge's target toward ready: pending targets arm
// directly (joins only once their barrier policy is met), and finished
// targets re-arm for a fresh loop iteration.
func armTarget(session string, run *GraphRun, g *Graph, byID map[string]*Node, targetID string) {
	st, err := ReadNodeStatus(session, run.ID, targetID)
	if err != nil {
		return
	}
	n := byID[targetID]
	if n == nil {
		return
	}

	switch st.State {
	case GraphNodePending:
		if n.Type == NodeJoin && !joinBarrierMet(run, g, n) {
			return
		}
		_ = TransitionGraphNode(session, run.ID, targetID, GraphNodeReady, nil)
	case GraphNodeDone, GraphNodeFailed, GraphNodeSkipped:
		_ = TransitionGraphNode(session, run.ID, targetID, GraphNodeReady, nil)
	}
}

// joinBarrierMet counts incoming edges that have fired against the join
// policy. Fires are the routing layer's own decision record (EdgeFires,
// persisted per run), so the barrier inherits every routing rule —
// including the unknown→success fallback — instead of re-deriving
// outcomes and drifting. Re-deriving is exactly how the barrier once
// deadlocked: a branch finishing with outcome "unknown" fired its edge
// via the fallback, but an outcome-equality re-check refused to count
// it, and fan-in never released on hookless providers.
func joinBarrierMet(run *GraphRun, g *Graph, n *Node) bool {
	total, delivered := 0, 0
	for _, e := range g.Edges {
		if e.To != n.ID {
			continue
		}
		total++
		if run.EdgeFires[EdgeFireKey(e)] > 0 {
			delivered++
		}
	}
	switch n.Join {
	case JoinAll:
		return delivered == total
	case JoinAny:
		return delivered >= 1
	case JoinQuorum:
		return delivered >= n.Quorum
	}
	return false
}

// settleRun completes the run when nothing is active or armable. Called
// at the end of every tick; a run already failed or canceled is left
// alone.
func settleRun(session string, run *GraphRun) {
	fresh, err := ReadGraphRun(session, run.ID)
	if err != nil || fresh.State != GraphRunRunning {
		return
	}
	statuses, err := ReadAllNodeStatuses(session, run.ID)
	if err != nil {
		return
	}
	for _, st := range statuses {
		switch st.State {
		case GraphNodeReady, GraphNodeRunning, GraphNodeWaiting:
			return
		case GraphNodeDone, GraphNodeFailed:
			if !st.Routed {
				return
			}
		}
	}

	fresh.State = GraphRunComplete
	_ = WriteGraphRun(session, fresh)
	LogLifecycle(session, "info", "daemon", "graph-run-complete", run.ID)
	PurgeSessionArtifacts(session, "graph run "+run.ID+" complete")

	// The single completion wake the acceptance criteria promise edit.
	done := NewMessage(graphSender, "edit", "request", "graph-complete",
		fmt.Sprintf("Graph run %s (%s) completed. Status: muxcode graph status %s", run.ID, run.Template, run.ID), "")
	_ = SendNoCC(session, done)
	_ = Notify(session, "edit")
}
