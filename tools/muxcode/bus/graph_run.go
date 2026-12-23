package bus

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Graph node run states. Transitions are gated by legalNodeTransitions —
// see TransitionGraphNode.
const (
	GraphNodePending = "pending" // upstream edges not yet satisfied
	GraphNodeReady   = "ready"   // schedulable by the executor
	GraphNodeRunning = "running" // work dispatched, completion pending
	GraphNodeWaiting = "waiting" // blocked on a human gate, event, or join barrier
	GraphNodeDone    = "done"    // finished with an outcome
	GraphNodeFailed  = "failed"  // finished unsuccessfully
	GraphNodeSkipped = "skipped" // branch not taken or run canceled
)

// Graph run states.
const (
	GraphRunRunning   = "running"
	GraphRunComplete  = "complete"
	GraphRunFailed    = "failed"
	GraphRunCanceled  = "canceled"
	GraphRunCanceling = "canceling" // cancel incomplete: a worker survived or cleanup failed — see CancelGraphRun
)

// GraphRun is the persisted metadata for one graph run instance.
// EdgeFires counts how many times each edge has fired (keyed by
// EdgeFireKey) so capped loop edges stop at max_iterations across
// daemon restarts.
//
// RetryNote records the most recent retry's re-targeting decision
// (MUX-132): set when a retry aimed below a satisfied human gate was
// re-armed at the gate instead, cleared by a retry that needed no
// re-target. Surfaced by graph status so the decision stays visible
// after the CLI output scrolls away.
//
// Trigger and TriggerDetail record what set the run in motion, derived once
// at creation and never rewritten — see deriveRunTrigger. TriggerInferred
// marks a trigger that is only the launching agent's last bus request, which
// the bus cannot tie to the run. A run created before the fields existed has
// none of them and renders as unrecorded.
type GraphRun struct {
	ID            string         `json:"id"`
	Template      string         `json:"template"`
	Intent        string         `json:"intent,omitempty"`
	State         string         `json:"state"`
	CreatedBy     string         `json:"created_by,omitempty"` // BusActor at creation — see announceGraphAction
	Trigger       string         `json:"trigger,omitempty"`
	TriggerDetail string         `json:"trigger_detail,omitempty"`
	CreatedAt     int64          `json:"created_at"`
	UpdatedAt     int64          `json:"updated_at"`
	EdgeFires     map[string]int `json:"edge_fires,omitempty"`
	RetryNote     string         `json:"retry_note,omitempty"` // last retry's re-target decision — see GraphRun doc
	Retries       int            `json:"retries,omitempty"`    // how many times the run was retried — the run_retried condition reads it

	TriggerInferred bool `json:"trigger_inferred,omitempty"`
	AutoApprove     bool `json:"auto_approve,omitempty"` // the user launched it with gate auto-approval — see autoApproveDenial

	ParentRun  string `json:"parent_run,omitempty"`  // the run whose graph node started this one — see startChildGraphRun
	ParentNode string `json:"parent_node,omitempty"` // that graph node
}

// TriggeredBy renders the run's trigger in DescribeRunTrigger's words.
func (r GraphRun) TriggeredBy() string {
	return DescribeRunTrigger(r.Trigger, r.TriggerDetail, r.TriggerInferred)
}

// MarshalJSON writes created_by and trigger as recorded plus a derived
// "provenance" in DescribeRunCreator's words and "triggered_by" in
// DescribeRunTrigger's, so run.json and every --json output carry the
// unambiguous forms beside the raw ones. Neither is ever read back: both are
// recomputed from the recorded fields on every write.
func (r GraphRun) MarshalJSON() ([]byte, error) {
	type recorded GraphRun
	return json.Marshal(struct {
		recorded
		Provenance  string `json:"provenance"`
		TriggeredBy string `json:"triggered_by"`
	}{recorded(r), DescribeRunCreator(r.CreatedBy), r.TriggeredBy()})
}

// GraphNodeStatus is the persisted per-node execution state of a run.
// Routed records that a finished node's outgoing edges have been fired,
// so a tick (or a resume after a crash) never routes the same completion
// twice.
type GraphNodeStatus struct {
	NodeID  string `json:"node_id"`
	State   string `json:"state"`
	Outcome string `json:"outcome,omitempty"` // success/failure/custom, set when finished
	Output  string `json:"output,omitempty"`  // harvested response payload
	TaskID  string `json:"task_id,omitempty"` // correlated tracked task or spawn id(s)
	Routed  bool   `json:"routed,omitempty"`
	// Stall-redrive bookkeeping (MUX-123): persisted here so it survives
	// daemon restarts — the watchdog's in-memory debounce reset on every
	// build-triggered restart, which is how live stalls outlived it.
	Redrives    int             `json:"redrives,omitempty"`
	LastRedrive int64           `json:"last_redrive,omitempty"`
	StartedAt   int64           `json:"started_at,omitempty"`
	DoneAt      int64           `json:"done_at,omitempty"`
	UpdatedAt   int64           `json:"updated_at"`
	MapLanes    []int           `json:"map_lanes,omitempty"`   // map work queue (MUX-195): per TaskID lane, the item its worker is on; -1 once retired
	MapNext     int             `json:"map_next,omitempty"`    // map: next unassigned item
	MapResults  []MapItemResult `json:"map_results,omitempty"` // map: each item's recorded result, in item order
	MapPending  []MapDispatch   `json:"map_pending,omitempty"` // map: lane dispatches persisted but not yet confirmed on a worker
	DeferredOn  string          `json:"deferred_on,omitempty"` // ready node held back: a spawn/map node on the run's busy worker (MUX-195), a send node on its role's reload (MUX-217) or on another run's or node's in-flight dispatch (MUX-170)
	// DeferredSince is when the current hold behind another run's or node's
	// dispatch began; the node's timeout bounds that wait from it.
	DeferredSince int64    `json:"deferred_since,omitempty"`
	ClearedTasks  []string `json:"cleared_tasks,omitempty"` // this pass's dispatches a relaunch cleared; a late answer to one still finishes the node (MUX-196)
	// Visit counts the node's re-arms (loop re-entry or retry), so each pass
	// through it has an identity a second-resolution timestamp cannot give.
	Visit int `json:"visit,omitempty"`
	// Branched marks a condition's false branch for JSON consumers —
	// render-time only, never persisted; see ConditionTookBranch.
	Branched bool `json:"branched,omitempty"`
}

// MapItemResult is one map item's recorded outcome and worker report.
type MapItemResult struct {
	Done    bool   `json:"done,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Report  string `json:"report,omitempty"`
}

// MapDispatch is a map lane's next item, persisted with the id its seed will
// carry before any worker is touched, so a restart mid-dispatch can find the
// worker that took it — or learn none did — instead of reading the lane's
// previous answer as this item's (MUX-195).
type MapDispatch struct {
	Lane int    `json:"lane"`
	Item int    `json:"item"`
	Seed string `json:"seed"`
}

// legalNodeTransitions defines the allowed node state machine. done/failed/
// skipped → ready re-arms a node for loop edges and retry --from; every
// other terminal-to-anything move is rejected so a crashed executor cannot
// corrupt run history on resume. ready → failed is a dispatch-time guard
// decline (MUX-114): the node fails without ever running, so routing it
// through running would stamp a start that never happened.
var legalNodeTransitions = map[string]map[string]bool{
	GraphNodePending: {GraphNodeReady: true, GraphNodeSkipped: true},
	GraphNodeReady:   {GraphNodeRunning: true, GraphNodeWaiting: true, GraphNodeSkipped: true, GraphNodeFailed: true},
	GraphNodeRunning: {GraphNodeDone: true, GraphNodeFailed: true, GraphNodeSkipped: true},
	GraphNodeWaiting: {GraphNodeRunning: true, GraphNodeDone: true, GraphNodeFailed: true, GraphNodeSkipped: true},
	GraphNodeDone:    {GraphNodeReady: true},
	GraphNodeFailed:  {GraphNodeReady: true},
	GraphNodeSkipped: {GraphNodeReady: true},
}

// GraphRunsDir returns the per-session root of all graph run stores.
func GraphRunsDir(session string) string {
	return filepath.Join(BusDir(session), "graphs")
}

// GraphRunDir returns the store directory for one run.
func GraphRunDir(session, runID string) string {
	return filepath.Join(GraphRunsDir(session), runID)
}

func graphRunPath(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "run.json")
}

func graphDefPath(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "graph.json")
}

func graphNodesDir(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "nodes")
}

func graphNodePath(session, runID, nodeID string) string {
	return filepath.Join(graphNodesDir(session, runID), nodeID+".json")
}

// NewGraphRunID generates a unique run id: <unix>-<name>-<hex4>. The name
// becomes part of a directory path under BusDir, so it is reduced to
// [a-zA-Z0-9_-] — a graph file named "../x" must not escape the run store.
func NewGraphRunID(name string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, name)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%d-%s-%s", time.Now().Unix(), clean, hex.EncodeToString(b))
}

// EdgeFireKey identifies an edge in GraphRun.EdgeFires.
func EdgeFireKey(e Edge) string {
	return e.From + "->" + e.To + ":" + edgeOutcome(e)
}

// atomicWriteJSON marshals v and writes it via tmp-file + rename so a
// crash mid-write can never leave a half-written status behind — run
// state must survive daemon restarts intact (resume reads it as truth).
func atomicWriteJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicWriteFile(path, data)
}

// atomicWriteFile writes data via tmp-file + rename. Shared by the run
// store and the template write path (WriteGraphDefinition), so both get
// the same crash-safety guarantee from one implementation.
func atomicWriteFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// CreateGraphRun validates the graph, freezes its definition into the run
// store, and initializes node statuses: the start node ready, all others
// pending. The frozen copy makes the run immune to template edits while
// in flight.
func CreateGraphRun(session string, g *Graph, template, intent string) (*GraphRun, error) {
	return createGraphRun(session, g, template, intent, false)
}

func createGraphRun(session string, g *Graph, template, intent string, autoApprove bool) (*GraphRun, error) {
	actor := BusActorVerified()
	if autoApprove {
		if why := autoApproveLaunchDenial(g, actor); why != "" {
			return nil, errors.New(why)
		}
	}
	trigger, triggerDetail, triggerInferred := deriveRunTrigger(session, actor)
	return createGraphRunAs(session, g, template, intent, &GraphRun{
		CreatedBy:       actor,
		Trigger:         trigger,
		TriggerDetail:   triggerDetail,
		TriggerInferred: triggerInferred,
		AutoApprove:     autoApprove,
	})
}

// createGraphRunAs creates a run whose provenance — creator, trigger,
// auto-approval and parent link — the caller has already decided and set on
// launch, under launch.ID when the caller chose one (a graph node's child, see
// startChildGraphRun); every other field is filled here.
//
// It is the run-creation chokepoint for every launch road (CLI, launcher
// surface, prompt-agent, a graph node's child run): a spec-driven graph must
// not start against nothing (50-spec-to-pr implements per the active
// requirements spec; with none set its implement node would freewheel), and a
// graph node's template is frozen here, so a child starts from the definition
// its parent launched with.
func createGraphRunAs(session string, g *Graph, template, intent string, launch *GraphRun) (*GraphRun, error) {
	if v := g.Validate(); !v.OK() {
		return nil, fmt.Errorf("graph %q is invalid: %s", g.Name, strings.Join(v.Errors, "; "))
	}
	if g.RequiresSpec && strings.TrimSpace(ReadActiveSpec(session)) == "" {
		return nil, fmt.Errorf("graph %q requires an active requirements spec — set one first: muxcode spec set <path>", g.Name)
	}
	if g.RequiresJiraIntent && !jiraKeyOnlyRe.MatchString(intent) {
		return nil, fmt.Errorf("graph %q takes one Jira key as its intent (muxcode graph run %s <KEY>), not %q", g.Name, g.Name, intent)
	}
	g, err := freezeSubgraphs(g, []string{template})
	if err != nil {
		return nil, err
	}
	if g, err = resolveDerivedLoopCaps(session, g); err != nil {
		return nil, err
	}

	run := launch
	if run.ID == "" {
		run.ID = NewGraphRunID(g.Name)
	}
	run.Template = template
	run.Intent = intent
	run.State = GraphRunRunning
	run.CreatedAt = time.Now().Unix()
	run.UpdatedAt = run.CreatedAt
	run.EdgeFires = map[string]int{}
	actor, autoApprove := run.CreatedBy, run.AutoApprove

	graphJSON, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	if autoApprove {
		if err := recordAutoApproveGrant(session, run, graphJSON); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(graphNodesDir(session, run.ID), 0755); err != nil {
		return nil, err
	}
	if err := atomicWriteFile(graphDefPath(session, run.ID), graphJSON); err != nil {
		return nil, err
	}
	for _, n := range g.Nodes {
		st := &GraphNodeStatus{NodeID: n.ID, State: GraphNodePending, UpdatedAt: time.Now().Unix()}
		if n.ID == g.Start {
			st.State = GraphNodeReady
		}
		if err := atomicWriteJSON(graphNodePath(session, run.ID, n.ID), st); err != nil {
			return nil, err
		}
	}
	if err := atomicWriteJSON(graphRunPath(session, run.ID), run); err != nil {
		return nil, err
	}
	announceGraphAction(session, actor, "graph-run-created",
		fmt.Sprintf("Graph run %s (%s) %s · triggered by: %s", run.ID, template, runProvenance(run),
			run.TriggeredBy()))
	if w := PhaseIdentityWarning(session, intent); w != "" {
		LogLifecycle(session, "warn", "graph", "graph-phase-identity-mismatch", run.ID+": "+w)
	}
	return run, nil
}

// announceGraphAction records a control-plane action and tells edit about it
// unless edit is the one that took it.
//
// Edit is the only agent in conversation with the user, so it is the agent that
// has to reconcile "a run is doing things" against "did anyone ask for this?".
// With nothing announced it can only infer intent from timing, which makes a
// manual approval indistinguishable from an unauthorized gate release — that is
// how a legitimate user-started run was cancelled as a suspected exploit on
// 2026-09-03, its gate having gone from pending to done in two seconds with no
// approver recorded anywhere. Edit's own actions are deliberately not
// announced: it already knows, and echoing them would put noise in the inbox on
// every run it starts itself.
func announceGraphAction(session, actor, event, detail string) {
	announceGraphActionAt(session, actor, event, detail, time.Now().Unix())
}

// announceGraphActionAt records the action at a caller-supplied second, for an
// action whose marker must carry the same instant as its audit row.
func announceGraphActionAt(session, actor, event, detail string, ts int64) {
	LogLifecycleAt(session, "info", actor, event, detail, ts)
	if NormalizeBusRole(actor) == "edit" {
		return
	}
	_ = SendNoCC(session, NewMessage(graphSender, "edit", "event", event, detail, ""))
}

// resolveDerivedLoopCaps rewrites derived-cap edges into concrete caps on a
// copy of the graph before it is frozen: max_iterations_from_spec takes the
// active spec's phase count (MUX-121 decision 2 — a fixed cap silently
// truncates a long spec), max_iterations_from_backlog the number of ranked
// defects in the backlog index. A derived cap that cannot be computed is a
// creation error, not a silent default: a loop with a guessed bound is the
// failure the derivation exists to prevent. The cap resolution is logged so
// the bound is visible before the run ever loops.
func resolveDerivedLoopCaps(session string, g *Graph) (*Graph, error) {
	var fromSpec, fromBacklog bool
	for _, e := range g.Edges {
		fromSpec = fromSpec || e.MaxIterationsFromSpec
		fromBacklog = fromBacklog || e.MaxIterationsFromBacklog
	}
	if !fromSpec && !fromBacklog {
		return g, nil
	}
	var specCap, backlogCap int
	var err error
	if fromSpec {
		if specCap, err = specPhaseLoopCap(session, g); err != nil {
			return nil, err
		}
	}
	if fromBacklog {
		if backlogCap, err = backlogDefectLoopCap(session, g); err != nil {
			return nil, err
		}
	}
	resolved := *g
	resolved.Edges = append([]Edge(nil), g.Edges...)
	for i := range resolved.Edges {
		e := &resolved.Edges[i]
		capped, source := 0, ""
		switch {
		case e.MaxIterationsFromSpec:
			capped, source = specCap, "spec phase count"
		case e.MaxIterationsFromBacklog:
			capped, source = backlogCap, "backlog defect count"
		default:
			continue
		}
		e.MaxIterations = capped
		e.MaxIterationsFromSpec, e.MaxIterationsFromBacklog = false, false // frozen copy carries only the number
		LogLifecycle(session, "info", "daemon", "graph-loop-cap-derived",
			fmt.Sprintf("%s: edge %s->%s capped at %d (%s)", g.Name, e.From, e.To, capped, source))
	}
	return &resolved, nil
}

// specPhaseLoopCap is the active spec's phase count, for
// max_iterations_from_spec.
func specPhaseLoopCap(session string, g *Graph) (int, error) {
	path, ok, transient, refused := activeSpecFile(session)
	if refused {
		return 0, fmt.Errorf("graph %q: active spec pointer resolves outside the repo — refusing to read it for a loop cap", g.Name)
	}
	if transient {
		return 0, fmt.Errorf("graph %q derives a loop cap from the spec but the repo dir is unresolvable — retry", g.Name)
	}
	if !ok {
		return 0, fmt.Errorf("graph %q derives a loop cap from the spec but no active spec is set", g.Name)
	}
	phases, err := SpecPhases(path)
	if err != nil {
		return 0, fmt.Errorf("graph %q: cannot read active spec for loop cap: %v", g.Name, err)
	}
	if len(phases) == 0 {
		return 0, fmt.Errorf("graph %q derives a loop cap but the active spec has no phase sections", g.Name)
	}
	return len(phases), nil
}

// backlogDefectLoopCap is the session repo's ranked defect count, for
// max_iterations_from_backlog.
func backlogDefectLoopCap(session string, g *Graph) (int, error) {
	repo := SessionRepoDir(session)
	if repo == "" {
		return 0, fmt.Errorf("graph %q derives a loop cap from the backlog but the repo dir is unresolvable — retry", g.Name)
	}
	n, err := BacklogDefectCount(repo)
	if err != nil {
		return 0, fmt.Errorf("graph %q: cannot derive a loop cap from the backlog: %v", g.Name, err)
	}
	return n, nil
}

// ReadGraphRun reads a run's metadata.
//
// A run.json whose id is not the run it was read for is refused: every
// approval, grant and audit check keys on run.ID, so a copy of another run's
// metadata would otherwise carry that run's approvals — an auto-approval
// grant among them — into this one.
func ReadGraphRun(session, runID string) (*GraphRun, error) {
	data, err := os.ReadFile(graphRunPath(session, runID))
	if err != nil {
		return nil, err
	}
	var run GraphRun
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, err
	}
	if run.ID != runID {
		return nil, fmt.Errorf("graph run %s: run.json names run %q", runID, run.ID)
	}
	return &run, nil
}

// WriteGraphRun persists run metadata, refreshing UpdatedAt.
func WriteGraphRun(session string, run *GraphRun) error {
	run.UpdatedAt = time.Now().Unix()
	return atomicWriteJSON(graphRunPath(session, run.ID), run)
}

// UpdateGraphRunState sets the run state and persists.
func UpdateGraphRunState(session, runID, state string) error {
	run, err := ReadGraphRun(session, runID)
	if err != nil {
		return err
	}
	run.State = state
	return WriteGraphRun(session, run)
}

// ReadGraphRunGraph reads the frozen graph definition of a run.
func ReadGraphRunGraph(session, runID string) (*Graph, error) {
	return LoadGraphFile(graphDefPath(session, runID))
}

// ListGraphRuns returns all runs for a session, oldest first.
func ListGraphRuns(session string) ([]GraphRun, error) {
	entries, err := os.ReadDir(GraphRunsDir(session))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var runs []GraphRun
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		run, err := ReadGraphRun(session, e.Name())
		if err != nil {
			continue
		}
		runs = append(runs, *run)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt < runs[j].CreatedAt })
	return runs, nil
}

// ScanInFlightGraphRuns returns runs still in the running state — the
// daemon calls this on start to resume execution from persisted state.
func ScanInFlightGraphRuns(session string) []GraphRun {
	runs, err := ListGraphRuns(session)
	if err != nil {
		return nil
	}
	var inflight []GraphRun
	for _, r := range runs {
		if r.State == GraphRunRunning {
			inflight = append(inflight, r)
		}
	}
	return inflight
}

// GraphOwnsRunningSendNode reports whether an in-flight run is currently
// driving this role through one of its own send nodes, naming the run and
// node when it is.
//
// It is the provenance test the hook-driven EventChain lacked. The chain
// fires build→test→review off the bash exit code alone, blind to who asked,
// so a graph's own build node detonated a second ungated pipeline beside the
// graph's parked test and review nodes — the chain's test run executing in
// whatever tree the build agent sat in rather than the run's worktree.
// Keying on the *firing* role rather than the chain's target is deliberate:
// it asks "was this work graph-dispatched", so a graph that owns build but
// declares no test node correctly gets no test, and an ordinary build while
// some unrelated run holds a test node still chains normally.
func GraphOwnsRunningSendNode(session, role string) (runID, nodeID string, ok bool) {
	if role == "" {
		return "", "", false
	}
	for _, run := range ScanInFlightGraphRuns(session) {
		g, err := ReadGraphRunGraph(session, run.ID)
		if err != nil {
			continue
		}
		statuses, err := ReadAllNodeStatuses(session, run.ID)
		if err != nil {
			continue
		}
		for _, n := range g.Nodes {
			if n.Type != NodeSend || n.Role != role {
				continue
			}
			st, found := statuses[n.ID]
			if found && st.State == GraphNodeRunning && nodeWorkStillInFlight(session, st) {
				return run.ID, n.ID, true
			}
		}
	}
	return "", "", false
}

// GraphNeedsRole reports a running graph run's send node about to use role's
// agent: one it owns now (GraphOwnsRunningSendNode), one ready to dispatch, or
// one fed by a node that is ready or running, looking through condition and
// join nodes, which resolve within a tick. The last is MUX-217's window: the
// agent-defs watchdog reloaded test while build ran, the executor dispatched
// test in the same poll iteration, and the relaunch cleared the dispatch. The
// fed node's own state is not consulted, since a loop re-entering build leaves
// test done from its last iteration. A feeder waiting on a human gate does not
// count, so a parked run never defers a reload for hours. It defers reloads
// (AutoReloadSafe); it never suppresses a chain.
func GraphNeedsRole(session, role string) (runID, nodeID string, ok bool) {
	if runID, nodeID, ok := GraphOwnsRunningSendNode(session, role); ok {
		return runID, nodeID, true
	}
	if role == "" {
		return "", "", false
	}
	for _, run := range ScanInFlightGraphRuns(session) {
		g, err := ReadGraphRunGraph(session, run.ID)
		if err != nil {
			continue
		}
		statuses, err := ReadAllNodeStatuses(session, run.ID)
		if err != nil {
			continue
		}
		types := make(map[string]string, len(g.Nodes))
		for _, n := range g.Nodes {
			types[n.ID] = n.Type
		}
		for _, n := range g.Nodes {
			if n.Type != NodeSend || n.Role != role {
				continue
			}
			if st := statuses[n.ID]; st != nil && st.State == GraphNodeReady {
				return run.ID, n.ID, true
			}
			if feederActive(g, types, statuses, n.ID, map[string]bool{}) {
				return run.ID, n.ID, true
			}
		}
	}
	return "", "", false
}

// feederActive reports whether a node feeding id is ready, running, or
// finished with its edges not yet routed, looking through condition and join
// nodes. Unrouted counts because the executor routes finished nodes at the top
// of its next tick: build→condition→test sits with both feeders done and test
// pending for a whole poll iteration, and test dispatches in the one after.
func feederActive(g *Graph, types map[string]string, statuses map[string]*GraphNodeStatus, id string, seen map[string]bool) bool {
	for _, e := range g.Edges {
		if e.To != id || seen[e.From] {
			continue
		}
		seen[e.From] = true
		if st := statuses[e.From]; st != nil && feederLive(st) {
			return true
		}
		if t := types[e.From]; (t == NodeCondition || t == NodeJoin) && feederActive(g, types, statuses, e.From, seen) {
			return true
		}
	}
	return false
}

// feederLive excludes an unrouted unknown outcome: one held for approval stays
// unrouted until a human acts, and must not defer a reload that long.
func feederLive(st *GraphNodeStatus) bool {
	switch st.State {
	case GraphNodeReady, GraphNodeRunning:
		return true
	case GraphNodeDone, GraphNodeFailed:
		return !st.Routed && st.Outcome != OutcomeUnknown
	}
	return false
}

// nodeWorkStillInFlight reports whether the dispatch a running node is waiting
// on is genuinely outstanding, narrowing ownership from "a node is running" to
// "the agent is busy with this node right now".
//
// The node state alone lingers: it stays running from dispatch until the
// executor correlates the reply on a later tick, and in that window an
// ordinary build the human asked for would have its chain suppressed by a run
// that is already finished with the agent. A node whose task record is gone is
// still treated as owned — losing the record is not evidence the work ended.
func nodeWorkStillInFlight(session string, st *GraphNodeStatus) bool {
	if st.TaskID == "" {
		return true
	}
	task, err := ReadTask(session, st.TaskID)
	if err != nil {
		return true
	}
	return task.Status == TaskInFlight && !TaskExpired(task, time.Now().Unix())
}

// ReadNodeStatus reads one node's persisted status.
func ReadNodeStatus(session, runID, nodeID string) (*GraphNodeStatus, error) {
	data, err := os.ReadFile(graphNodePath(session, runID, nodeID))
	if err != nil {
		return nil, err
	}
	var st GraphNodeStatus
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// ReadAllNodeStatuses reads every node status of a run, keyed by node id.
func ReadAllNodeStatuses(session, runID string) (map[string]*GraphNodeStatus, error) {
	entries, err := os.ReadDir(graphNodesDir(session, runID))
	if err != nil {
		return nil, err
	}
	statuses := make(map[string]*GraphNodeStatus, len(entries))
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		nodeID := strings.TrimSuffix(e.Name(), ".json")
		st, err := ReadNodeStatus(session, runID, nodeID)
		if err != nil {
			continue
		}
		statuses[nodeID] = st
	}
	return statuses, nil
}

// TransitionGraphNode moves a node to newState after checking legality
// against the persisted current state, applies the optional mutate hook
// (outcome, output, task correlation), stamps timestamps, and persists
// atomically. Returns an error on an illegal transition.
func TransitionGraphNode(session, runID, nodeID, newState string, mutate func(*GraphNodeStatus)) error {
	st, err := ReadNodeStatus(session, runID, nodeID)
	if err != nil {
		return err
	}
	if !legalNodeTransitions[st.State][newState] {
		return fmt.Errorf("illegal node transition %s: %s -> %s", nodeID, st.State, newState)
	}

	st.State = newState
	now := time.Now().Unix()
	st.UpdatedAt = now
	switch newState {
	case GraphNodeRunning:
		st.StartedAt = now
		st.DeferredOn = ""
		st.DeferredSince = 0
	case GraphNodeDone, GraphNodeFailed:
		st.DoneAt = now
	case GraphNodeReady:
		// Re-arm for a loop iteration or retry: clear the previous pass.
		st.Visit++
		st.Outcome = ""
		st.Output = ""
		st.TaskID = ""
		st.Routed = false
		st.StartedAt = 0
		st.DoneAt = 0
		st.Redrives = 0
		st.LastRedrive = 0
		st.DeferredOn = ""
		st.DeferredSince = 0
		st.ClearedTasks = nil
	}
	if mutate != nil {
		mutate(st)
	}
	return atomicWriteJSON(graphNodePath(session, runID, nodeID), st)
}

// MutateNodeStatus applies a mutation that is not a state change (e.g.
// setting the Routed flag on an already-terminal node) and persists
// atomically. State changes must go through TransitionGraphNode so the
// legality gate holds.
func MutateNodeStatus(session, runID, nodeID string, mutate func(*GraphNodeStatus)) error {
	st, err := ReadNodeStatus(session, runID, nodeID)
	if err != nil {
		return err
	}
	mutate(st)
	st.UpdatedAt = time.Now().Unix()
	return atomicWriteJSON(graphNodePath(session, runID, nodeID), st)
}

// GraphRetryResult reports what a retry actually did: the node the
// caller asked to resume from, where the run actually resumes, and —
// when the two differ — the satisfied wait_human gate(s) whose stale
// approvals forced the re-target, each with its original approval time.
type GraphRetryResult struct {
	Requested string      // --from node the caller named
	From      string      // where the run actually resumes (comma-joined when several gates re-arm)
	Rearmed   []GateRearm // the re-armed gates, empty on a plain retry
}

// GateRearm is one re-armed gate: its id and the purged approval's
// original grant time (unix; 0 when unreadable).
type GateRearm struct {
	Gate       string
	ApprovedAt int64
}

// RetryGraphRun re-executes a run from the named node: the node re-arms
// to ready, every node downstream of it resets to pending with its
// previous pass cleared, and edge-fire counts inside the retried subtree
// reset so capped loops get a fresh budget. Upstream results are kept —
// they are exactly what retry promises not to re-run. Statuses are reset
// by direct write rather than TransitionGraphNode: retry is an
// administrative reset spanning states the legality gate rightly forbids
// during execution.
//
// Stale-approval cut (MUX-132): a target covered by satisfied wait_human
// gates outside the reset set does not start there — the retry re-targets
// to those gates, purges their stale approvals, and normal dispatch
// demands fresh ones before anything downstream fires. Without this,
// retry --from below a gate consumed an approval granted for different
// content (observed 2026-08-31: the tree changed between approval and
// retry). Re-arming beats refusing because the safe path is then the
// default path, not a second command; the re-target is never silent —
// it is named in the result, a lifecycle event, and the run's RetryNote.
// The re-arm set is the NEAREST-GATE CUT — every satisfied gate whose
// gate-free territory contains the target (gateTerritory, the walk
// validateGateText shares). Single-dominator selection is not enough:
// on parallel gated branches no one gate dominates every path, yet each
// branch's approval covers the target — skipping the cut leaves every
// one of those stale approvals usable (review finding, 2026-08-31).
// Territory membership makes each re-armed gate the last gate on some
// path to the target, so nearer gates never hide behind outer ones and
// outer gates never re-run work an inner approval already covers. Nodes
// between a gate and the original target reset with everything else
// downstream of the gate: they are territory the purged approval
// covered, and routing re-arms finished targets when the gate's edges
// re-fire regardless — preserving them would take a cached-result node
// semantic that does not exist. In shipped templates gates sit directly
// before their mutations and expensive spawns sit above the gates, so
// nothing costly re-runs.
//
// A running run must be canceled first — resetting nodes under a live
// executor would race it. The whole retry holds the run lock, the one
// CancelGraphRun and StopSpawnAuthorized decide authority under: their
// decision depends on the run being canceled, so a retry landing between
// that decision and the stop would let an agent stop resumed human work.
//
// Purging a stale gate approval fails CLOSED (PR #56 review): claiming
// "purged" while os.Remove failed would leave the marker to satisfy the
// re-armed gate — the laundered approval MUX-132 closed. The purge runs
// before any store write, so refusing leaves the run untouched.
func RetryGraphRun(session, runID, fromNode string) (*GraphRetryResult, error) {
	unlock, err := lockExistingGraphRun(session, runID, "retried")
	if err != nil {
		return nil, err
	}
	defer unlock()

	run, err := ReadGraphRun(session, runID)
	if err != nil {
		return nil, err
	}
	if run.State == GraphRunRunning {
		return nil, fmt.Errorf("run %s is still running — cancel it before retrying", runID)
	}
	if run.State == GraphRunCanceling {
		return nil, fmt.Errorf("run %s has an incomplete cancel (a worker survived or a cleanup step failed) — re-run `muxcode graph cancel %s` until it reports canceled, then retry", runID, runID)
	}
	g, err := ReadGraphRunGraph(session, runID)
	if err != nil {
		return nil, err
	}
	if _, err := ReadNodeStatus(session, runID, fromNode); err != nil {
		return nil, fmt.Errorf("unknown node %q: %w", fromNode, err)
	}

	res := &GraphRetryResult{Requested: fromNode, From: fromNode}
	byID := make(map[string]*Node, len(g.Nodes))
	for i := range g.Nodes {
		byID[g.Nodes[i].ID] = &g.Nodes[i]
	}
	downstream := retryDownstream(g, fromNode)

	run.Retries++
	resume := map[string]bool{fromNode: true}
	rearms, err := keepRetryGates(session, runID, byID, res.Requested, staleApprovalGates(session, runID, g, byID, fromNode, downstream))
	if err != nil {
		return nil, err
	}
	if len(rearms) > 0 {
		res.Rearmed = rearms
		resume = map[string]bool{}
		var names, noted []string
		for _, r := range rearms {
			if !consentBehindRearmedGate(g, byID, r.Gate, rearms) {
				resume[r.Gate] = true
			}
			names = append(names, r.Gate)
			noted = append(noted, fmt.Sprintf("%q (approved %s)", r.Gate, FormatApprovalTime(r.ApprovedAt)))
			for id := range retryDownstream(g, r.Gate) {
				downstream[id] = true
			}
			// Purge must fail closed — see the doc comment.
			if err := os.Remove(graphApprovalPath(session, runID, r.Gate, "approved")); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("retry --from %s: cannot purge stale approval for gate %q: %w", fromNode, r.Gate, err)
			}
			LogLifecycle(session, "warn", "daemon", "graph-retry-regated",
				fmt.Sprintf("%s: --from %s is covered by satisfied gate %s (approved %s) — re-armed the gate, stale approval purged",
					runID, res.Requested, r.Gate, FormatApprovalTime(r.ApprovedAt)))
		}
		res.From = strings.Join(names, ",")
		run.RetryNote = fmt.Sprintf("retry --from %s re-armed at gate(s) %s — the approvals predate the retry; fresh approval required",
			res.Requested, strings.Join(noted, ", "))
	} else {
		run.RetryNote = ""
	}

	now := time.Now().Unix()
	for id := range downstream {
		state := GraphNodePending
		visit := 0
		if prev, err := ReadNodeStatus(session, runID, id); err == nil {
			visit = prev.Visit
		}
		if resume[id] {
			state = GraphNodeReady
			visit++
		}
		st := &GraphNodeStatus{NodeID: id, State: state, UpdatedAt: now, Visit: visit}
		if err := atomicWriteJSON(graphNodePath(session, runID, id), st); err != nil {
			return nil, err
		}
	}
	for _, e := range g.Edges {
		if downstream[e.From] {
			delete(run.EdgeFires, EdgeFireKey(e))
		}
	}
	run.State = GraphRunRunning
	return res, WriteGraphRun(session, run)
}

// keepRetryGates drops from rearms each retry_keeps_approval gate the retry
// may keep under MUX-268 decision D4 (retryKeepsGate) and returns the rest.
// A flagged gate that is re-armed has its reason saved for its prompt; a
// reason that cannot be saved fails the retry before anything is purged, so a
// gate is never asked again without saying why (D4). The retry can be made
// again once the reason can be written.
func keepRetryGates(session, runID string, byID map[string]*Node, requested string, rearms []GateRearm) ([]GateRearm, error) {
	var actor, reason string
	var keep, decided bool
	var rest []GateRearm
	for _, r := range rearms {
		if n := byID[r.Gate]; n == nil || !n.RetryKeepsApproval {
			rest = append(rest, r)
			continue
		}
		if !decided {
			actor = BusActorVerified()
			keep, reason = retryKeepsGate(session, runID, actor)
			decided = true
		}
		if keep {
			LogLifecycle(session, "info", actor, "graph-retry-gate-kept",
				fmt.Sprintf("%s: --from %s keeps gate %s's approval — %s", runID, requested, r.Gate, reason))
			continue
		}
		if err := atomicWriteFile(rearmReasonPath(session, runID, r.Gate), []byte(reason)); err != nil {
			return nil, fmt.Errorf("retry --from %s: cannot save why gate %q asks again: %w", requested, r.Gate, err)
		}
		LogLifecycle(session, "info", actor, "graph-retry-gate-asked",
			fmt.Sprintf("%s: --from %s asks gate %s again — %s", runID, requested, r.Gate, reason))
		rest = append(rest, r)
	}
	return rest, nil
}

// retryDownstream returns everything reachable from fromNode, itself
// included — the reset set of a retry.
func retryDownstream(g *Graph, fromNode string) map[string]bool {
	out := g.outgoing()
	downstream := map[string]bool{fromNode: true}
	queue := []string{fromNode}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, i := range out[cur] {
			to := g.Edges[i].To
			if !downstream[to] {
				downstream[to] = true
				queue = append(queue, to)
			}
		}
	}
	return downstream
}

// staleApprovalGates finds every wait_human gate whose prior approval a
// retry from target would silently consume: satisfied (done/success),
// outside the reset set (a gate inside it re-arms naturally), and with
// the target inside its gate-free territory — the nearest-gate cut.
// Territory membership, not single-gate dominance: on parallel gated
// branches no one gate dominates every path, yet each branch's stale
// approval covers the target — see RetryGraphRun.
//
// An ordinary gate's territory crosses tracker_consent gates (commitTerritory),
// the reach its approval has at the commit backstop, so retrying a commit
// behind gate → consent re-arms the gate whose approval releases it, not only
// the consent.
func staleApprovalGates(session, runID string, g *Graph, byID map[string]*Node, target string, reset map[string]bool) []GateRearm {
	var rearms []GateRearm
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if !releasesWork(n) || reset[n.ID] {
			continue
		}
		st, err := ReadNodeStatus(session, runID, n.ID)
		if err != nil || st.State != GraphNodeDone || st.Outcome != OutcomeSuccess {
			continue
		}
		territory := g.commitTerritory(byID, n.ID)
		if n.TrackerConsent {
			territory = g.gateTerritory(byID, n.ID)
		}
		if territory[target] {
			rearms = append(rearms, GateRearm{Gate: n.ID, ApprovedAt: gateApprovalTime(session, runID, n.ID)})
		}
	}
	return rearms
}

// consentBehindRearmedGate reports whether gateID is a tracker_consent gate in
// the commit territory of another re-armed, ordinary gate. It is reset and
// reached again once that gate is approved; resuming it as well would open
// the consent while the gate before it still waits.
func consentBehindRearmedGate(g *Graph, byID map[string]*Node, gateID string, rearms []GateRearm) bool {
	if n := byID[gateID]; n == nil || !n.TrackerConsent {
		return false
	}
	for _, r := range rearms {
		if o := byID[r.Gate]; r.Gate != gateID && o != nil && !o.TrackerConsent && g.commitTerritory(byID, r.Gate)[gateID] {
			return true
		}
	}
	return false
}

// gateApprovalTime reads a satisfied gate's original approval time: the
// approved marker's grant timestamp, falling back to the node's DoneAt
// when the marker is unreadable.
func gateApprovalTime(session, runID, gateID string) int64 {
	if data, err := os.ReadFile(graphApprovalPath(session, runID, gateID, "approved")); err == nil {
		var m struct {
			ApprovedAt int64 `json:"approved_at"`
		}
		if json.Unmarshal(data, &m) == nil && m.ApprovedAt > 0 {
			return m.ApprovedAt
		}
	}
	if st, err := ReadNodeStatus(session, runID, gateID); err == nil {
		return st.DoneAt
	}
	return 0
}

// FormatApprovalTime renders an approval unix time for user-facing
// retry output, degrading honestly when the time is unknown. Exported
// for the retry CLI and TUI notices, which state the re-target with
// the same wording the run store logs.
func FormatApprovalTime(t int64) string {
	if t <= 0 {
		return "unknown time"
	}
	return time.Unix(t, 0).Format("2006-01-02 15:04:05")
}

// ConditionTookBranch reports whether a node finished by selecting its
// false branch. A condition's failure OUTCOME is the routing key that
// edgeOutcome matches, so it is retained; what distinguishes a branch
// from a break is the terminal STATE, which a branch-taking condition
// leaves as done (MUX-133 option B). Keying on outcome alone would
// re-classify a genuine evaluation error as a branch, and keying on
// state alone would match every completed condition including the true
// branch — both halves are load-bearing. Shared by the CLI formatter,
// the TUI and the JSON surface so they cannot drift.
func ConditionTookBranch(nodeType, state, outcome string) bool {
	return nodeType == NodeCondition && state == GraphNodeDone && outcome == OutcomeFailure
}

// GraphNodeStateColor returns the Dracula color for a node run state,
// matching the console palette.
func GraphNodeStateColor(state string) string {
	switch state {
	case GraphNodeDone:
		return ColorGreen
	case GraphNodeFailed:
		return ColorRed
	case GraphNodeRunning:
		return ColorCyan
	case GraphNodeWaiting:
		return ColorYellow
	case GraphNodeReady:
		return ColorPurple
	case GraphNodeSkipped:
		return ColorDim
	default: // pending
		return ColorDim
	}
}

// FormatGraphRun renders a run for `muxcode graph status`: header line
// plus one row per node in definition order. Colored adds Dracula state
// colors for terminal display; plain output stays machine-greppable.
func FormatGraphRun(run *GraphRun, g *Graph, statuses map[string]*GraphNodeStatus) string {
	return formatGraphRun(run, g, statuses, false)
}

// FormatGraphRunColored is FormatGraphRun with Dracula state colors.
func FormatGraphRunColored(run *GraphRun, g *Graph, statuses map[string]*GraphNodeStatus) string {
	return formatGraphRun(run, g, statuses, true)
}

func formatGraphRun(run *GraphRun, g *Graph, statuses map[string]*GraphNodeStatus, colored bool) string {
	var b strings.Builder
	elapsed := time.Since(time.Unix(run.CreatedAt, 0)).Round(time.Second)
	fmt.Fprintf(&b, "Run %s  [%s]  template=%s  elapsed=%s\n", run.ID, run.State, run.Template, elapsed)
	fmt.Fprintf(&b, "Launched by: %s\n", DescribeRunCreator(run.CreatedBy))
	fmt.Fprintf(&b, "Triggered by: %s\n", run.TriggeredBy())
	if run.ParentRun != "" {
		fmt.Fprintf(&b, "Started by: graph run %s, node %s\n", run.ParentRun, run.ParentNode)
	}
	if run.AutoApprove {
		b.WriteString("Gates: auto-approved by the daemon, except never_auto_approve gates\n")
	}
	if run.Intent != "" {
		fmt.Fprintf(&b, "Intent: %s\n", run.Intent)
	}
	if run.RetryNote != "" {
		fmt.Fprintf(&b, "Retry: %s\n", run.RetryNote)
	}
	for _, n := range g.Nodes {
		st := statuses[n.ID]
		if st == nil {
			fmt.Fprintf(&b, "  %-16s %-10s (no status)\n", n.ID, "?")
			continue
		}
		stateWord, stateColor := st.State, GraphNodeStateColor(st.State)
		if ConditionTookBranch(n.Type, st.State, st.Outcome) {
			stateWord, stateColor = "branched", ColorDim
		}
		state := fmt.Sprintf("%-10s", stateWord)
		if colored {
			state = stateColor + state + ColorReset
		}
		row := fmt.Sprintf("  %-16s %s %s", n.ID, state, n.Type)
		if st.Outcome != "" {
			row += "  outcome=" + st.Outcome
		}
		if st.DoneAt > 0 && st.StartedAt > 0 {
			row += fmt.Sprintf("  took=%ds", st.DoneAt-st.StartedAt)
		}
		b.WriteString(row + "\n")
		if st.State == GraphNodeFailed && st.Output != "" {
			// a decline's count+names must be operator-visible (MUX-114)
			fmt.Fprintf(&b, "  %-16s ↳ %s\n", "", truncate(st.Output, 200))
		}
	}
	return b.String()
}
