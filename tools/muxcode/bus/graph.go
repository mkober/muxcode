package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Graph node types. Nodes are the units the daemon executor schedules;
// edges route between them by outcome.
const (
	NodeSend      = "send"       // deliver a bus message to a role
	NodeSpawn     = "spawn"      // start an ephemeral worker (StartSpawn)
	NodeWaitHuman = "wait_human" // block until explicit user approval
	NodeWaitEvent = "wait_event" // block until a named bus event
	NodeJoin      = "join"       // fan-in barrier (all/any/quorum)
	NodeCondition = "condition"  // route by EvaluateConditions() outcome
	NodeMap       = "map"        // dynamic fan-out over an item list
	NodeGraph     = "graph"      // start another graph as a linked child run — see startChildGraphRun
)

// Join barrier policies for join nodes.
const (
	JoinAll    = "all"
	JoinAny    = "any"
	JoinQuorum = "quorum"
)

// Edge outcomes reuse the package-level OutcomeSuccess/OutcomeFailure
// constants (history_provenance.go) — the same vocabulary as chains. An
// empty Edge.Outcome means OutcomeSuccess; custom outcome strings are
// allowed and the executor routes whatever outcome a node produces.

// Node is one vertex of a graph definition. Which fields are required
// depends on Type — see Validate() for the per-type rules.
type Node struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Role       string         `json:"role,omitempty"`       // send/spawn/map: target role
	Action     string         `json:"action,omitempty"`     // send: bus action
	Message    string         `json:"message,omitempty"`    // send/spawn/map: message template (${intent} interpolated at run time)
	Conditions map[string]any `json:"conditions,omitempty"` // condition: same dialect as chains (EvaluateConditions)
	Join       string         `json:"join,omitempty"`       // join: all|any|quorum
	Quorum     int            `json:"quorum,omitempty"`     // join: required count when policy is quorum
	Items      string         `json:"items,omitempty"`      // map: item-list source expression
	Workers    int            `json:"workers,omitempty"`    // map: items in flight at once; 0 or 1 = serial on the run's one worker (MUX-195)
	Event      string         `json:"event,omitempty"`      // wait_event: bus event name to wait for
	Guard      string         `json:"guard,omitempty"`      // send/spawn: dispatch-time predicate evaluated by the daemon (see knownNodeGuards)
	TimeoutSec int            `json:"timeout_secs,omitempty"`

	NeverAutoApprove bool `json:"never_auto_approve,omitempty"` // wait_human: always waits on a person — see autoApproveDenial

	AnswersFor string `json:"answers_for,omitempty"` // wait_human: the spawn node whose question it shows; its approval carries the user's answer — see graph_decision.go

	AdoptsTree         bool `json:"adopts_tree,omitempty"`          // wait_human: its approval makes the files it lists the run's own — see adoptForeignFiles
	RetryKeepsApproval bool `json:"retry_keeps_approval,omitempty"` // wait_human: the user's retry of the same scope keeps its approval — see retryKeepsGate

	TrackerConsent bool   `json:"tracker_consent,omitempty"` // wait_human: its approval is the run's tracker grant — see tracker_grant.go
	TrackerScope   string `json:"tracker_scope,omitempty"`   // tracker_consent: "" for the items the gate names, TrackerScopeDefectIssues for a class

	Advisory bool `json:"advisory,omitempty"` // its failure is recorded, never fatal: with no edge for its outcome it ends quietly — see routeFinishedNodes

	Graph    string `json:"graph,omitempty"`    // graph: template the node starts
	Subgraph *Graph `json:"subgraph,omitempty"` // graph: that template, frozen at run creation — see freezeSubgraphs

	WritesDocs    bool   `json:"writes_docs,omitempty"`    // a plan send whose action is not a doc-writing one still writes the checkout — see validateDocWritesCommitted
	UncommittedOK string `json:"uncommitted_ok,omitempty"` // why doc writes may leave the run uncommitted through this node — see validateDocWritesCommitted

	// MessageNoOpenPhase replaces a Message naming ${current_phase} when the
	// active spec has no open phase (nodeMessage, MUX-130).
	MessageNoOpenPhase string `json:"message_no_open_phase,omitempty"`
}

// knownNodeGuards lists the dispatch-time predicates a send/spawn node may
// declare. GuardSpecComplete blocks dispatch while the active spec has open
// checkbox items — the mechanism is daemon-side (MUX-114) because an
// instruction to the receiving agent is exactly the guard style that defect
// showed fails open. GuardPhaseComplete blocks only while the phase named
// in the run's intent ("Phase 1: …") has open items — a full-spec guard on
// a ship gate would block every legitimate partial-phase ship (user
// decision 2026-08-28); with no phase in the intent it passes through.
// GuardPhaseProgress blocks a per-phase commit whose loop iteration did
// not complete its phase (completed phases must reach iterations+1) —
// the trigger for the multi-phase stuck gate (MUX-121 decision 4).
const (
	GuardSpecComplete  = "spec-complete"
	GuardPhaseComplete = "phase-complete"
	GuardPhaseProgress = "phase-progress"
)

var knownNodeGuards = map[string]bool{
	GuardSpecComplete:  true,
	GuardPhaseComplete: true,
	GuardPhaseProgress: true,
}

// Edge routes from one node to another when the source node produces the
// given outcome. Multiple edges from the same node with the same outcome
// fan out in parallel. MaxIterations marks an explicit loop edge: it caps
// how many times the edge may fire in one run, and exempts the cycle it
// closes from the DAG check — cycles without a capped edge are invalid.
// MaxIterationsFromSpec derives the cap from the active spec's phase
// count at run creation (MUX-121: a fixed cap silently truncates a long
// spec or over-allows a short one); CreateGraphRun resolves it into
// MaxIterations on the frozen copy, so the executor sees only numbers.
// MaxIterationsFromBacklog does the same with the number of rows in the
// backlog's prioritized Defects table, for a loop that walks the defects one
// per pass. MaxIterationsFromActiveSpec is never frozen: the executor reads
// the phase count of the spec active when the edge fires, for a phase loop in
// a run that switches specs (55-defect-backlog-loop, 57-epic-story-loop), where any number fixed
// at creation would truncate a longer spec. An edge sets at most one cap form.
//
// ResetsIterations names loop edges whose fire counts are cleared each time
// this edge fires — "from->to" for every outcome of that pair, or a full
// "from->to:outcome" key. It scopes an inner cap to one pass of an outer
// loop: 50-spec-to-pr's phase loop-back resets fix->build, so each phase
// gets the full fix budget rather than sharing one across the run (MUX-193).
// Validation keeps every reset bounded: the resetting edge must itself be
// capped, and may name neither itself nor an edge whose own resets lead back
// to it. A chain is allowed: 55-defect-backlog-loop's merge->select resets
// phases-left->refresh, which resets the sync loops for each phase.
//
// ClearsOutputs names nodes whose recorded report is erased when this edge
// fires. A node's output survives until the node runs again, so a loop that
// re-enters upstream of a node it may not run again would hand the previous
// pass's ${output:<id>} to the next: 55-defect-backlog-loop's acceptance
// worker report, carried from one defect into the next defect's verify-spec.
type Edge struct {
	From                        string   `json:"from"`
	To                          string   `json:"to"`
	Outcome                     string   `json:"outcome,omitempty"` // empty means "success"
	MaxIterations               int      `json:"max_iterations,omitempty"`
	MaxIterationsFromSpec       bool     `json:"max_iterations_from_spec,omitempty"`
	MaxIterationsFromBacklog    bool     `json:"max_iterations_from_backlog,omitempty"`
	MaxIterationsFromActiveSpec bool     `json:"max_iterations_from_active_spec,omitempty"`
	ResetsIterations            []string `json:"resets_iterations,omitempty"`
	ClearsOutputs               []string `json:"clears_outputs,omitempty"`
}

// Capped reports whether the edge is a loop edge carrying an iteration bound:
// numeric, derived at run creation, or read when it fires.
func (e Edge) Capped() bool {
	return e.capForms() > 0
}

// capForms counts the cap forms the edge sets.
func (e Edge) capForms() int {
	n := 0
	for _, set := range []bool{e.MaxIterations > 0, e.MaxIterationsFromSpec, e.MaxIterationsFromBacklog, e.MaxIterationsFromActiveSpec} {
		if set {
			n++
		}
	}
	return n
}

// resetTargets resolves one ResetsIterations entry to the edges it names.
func (g *Graph) resetTargets(ref string) []Edge {
	var out []Edge
	for _, e := range g.Edges {
		if ref == EdgeFireKey(e) || ref == e.From+"->"+e.To {
			out = append(out, e)
		}
	}
	return out
}

// Graph is a declarative multi-agent orchestration definition.
type Graph struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// RequiresSpec gates run creation on an active requirements spec
	// (muxcode spec set) — for graphs whose nodes implement against it.
	RequiresSpec bool `json:"requires_spec,omitempty"`
	// RequiresJiraIntent refuses a run whose intent is not one Jira key — the
	// epic 57-epic-story-loop works (MUX-258) — before any node runs.
	RequiresJiraIntent bool   `json:"requires_jira_intent,omitempty"`
	AutoApprovable     bool   `json:"auto_approvable,omitempty"` // runs may be launched with gate auto-approval — see CreateAutoApprovedGraphRun
	TrackerNotice      string `json:"tracker_notice,omitempty"`  // sent under the run's tracker grant when it fails or parks for a person — see sendTrackerNotice
	Start              string `json:"start"`
	Nodes              []Node `json:"nodes"`
	Edges              []Edge `json:"edges"`
}

// GraphValidation collects the outcome of Graph.Validate. Errors block
// execution; warnings are advisory.
type GraphValidation struct {
	Errors   []string
	Warnings []string
}

// OK reports whether the graph is executable (no errors).
func (v *GraphValidation) OK() bool {
	return len(v.Errors) == 0
}

func (v *GraphValidation) errf(format string, a ...any) {
	v.Errors = append(v.Errors, fmt.Sprintf(format, a...))
}

func (v *GraphValidation) warnf(format string, a ...any) {
	v.Warnings = append(v.Warnings, fmt.Sprintf(format, a...))
}

// Format renders the validation result for human-readable CLI output.
func (v *GraphValidation) Format() string {
	var b strings.Builder
	for _, e := range v.Errors {
		fmt.Fprintf(&b, "  ERROR: %s\n", e)
	}
	for _, w := range v.Warnings {
		fmt.Fprintf(&b, "  WARN:  %s\n", w)
	}
	if v.OK() {
		b.WriteString("  OK\n")
	}
	return b.String()
}

// knownNodeTypes lists all recognized node types.
var knownNodeTypes = map[string]bool{
	NodeSend:      true,
	NodeSpawn:     true,
	NodeWaitHuman: true,
	NodeWaitEvent: true,
	NodeJoin:      true,
	NodeCondition: true,
	NodeMap:       true,
	NodeGraph:     true,
}

// gatedTrackerWriteActions are the plan agent's tracker write actions from
// the delegation protocol — Atlassian and GitHub issues (reads like jira-read
// and issue-read stay open). Nodes sending these require an upstream
// wait_human gate, same as git mutations.
var gatedTrackerWriteActions = map[string]bool{
	"jira-write":       true,
	"confluence-write": true,
	"issue-write":      true,
}

// nodeRequiresGate reports whether a node fires a git mutation or a tracker
// write and therefore must sit downstream of a wait_human gate.
// Applies to every node type that delivers work to a role — send, spawn,
// and map (whose fanned-out workers inherit its role). The commit role's
// only read-shaped action is pr-read; everything else addressed to commit
// is treated as a mutation. Authority gates (CheckCommitAuthority,
// CheckAtlassianAuthority) remain the runtime backstop — this rule catches
// the violation at validate time.
func nodeRequiresGate(n *Node) bool {
	if n.Type != NodeSend && n.Type != NodeSpawn && n.Type != NodeMap {
		return false
	}
	role := NormalizeBusRole(n.Role)
	if role == "commit" && n.Action != "pr-read" {
		return true
	}
	return gatedTrackerWriteActions[n.Action]
}

// NodeRequiresGate reports whether a node fires a git mutation or an
// Atlassian write. Exported for the gate queue (MUX-031), which must flag
// approvals releasing such nodes with the same predicate the validator's
// gate rule applies — a second implementation would drift.
func NodeRequiresGate(n *Node) bool {
	return nodeRequiresGate(n)
}

// ParseGraph decodes a graph definition from JSON.
func ParseGraph(data []byte) (*Graph, error) {
	var g Graph
	if err := json.Unmarshal(data, &g); err != nil {
		return nil, fmt.Errorf("invalid graph JSON: %w", err)
	}
	return &g, nil
}

// LoadGraphFile reads and decodes a graph definition file.
func LoadGraphFile(path string) (*Graph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseGraph(data)
}

// node returns the node with the given id, or nil.
func (g *Graph) node(id string) *Node {
	for i := range g.Nodes {
		if g.Nodes[i].ID == id {
			return &g.Nodes[i]
		}
	}
	return nil
}

// nodeByID returns a lookup map, reporting missing and duplicate ids into v.
func (g *Graph) nodeByID(v *GraphValidation) map[string]*Node {
	byID := make(map[string]*Node, len(g.Nodes))
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.ID == "" {
			v.errf("node %d has no id", i)
			continue
		}
		if _, dup := byID[n.ID]; dup {
			v.errf("duplicate node id %q", n.ID)
			continue
		}
		byID[n.ID] = n
	}
	return byID
}

// outgoing returns edge indices grouped by source node id.
func (g *Graph) outgoing() map[string][]int {
	out := make(map[string][]int)
	for i, e := range g.Edges {
		out[e.From] = append(out[e.From], i)
	}
	return out
}

// incoming returns edge indices grouped by target node id.
func (g *Graph) incoming() map[string][]int {
	in := make(map[string][]int)
	for i, e := range g.Edges {
		in[e.To] = append(in[e.To], i)
	}
	return in
}

// Validate performs full structural validation of a graph definition:
// reference integrity, per-type field rules, reachability from start,
// the capped-cycle DAG rule, join-policy sanity, and the wait_human gate
// rule for git/Atlassian mutations.
func (g *Graph) Validate() *GraphValidation {
	v := &GraphValidation{}

	if g.Name == "" {
		v.errf("graph has no name")
	}
	if len(g.Nodes) == 0 {
		v.errf("graph has no nodes")
		return v
	}

	byID := g.nodeByID(v)

	if g.Start == "" {
		v.errf("graph has no start node")
	} else if _, ok := byID[g.Start]; !ok {
		v.errf("start node %q is not defined", g.Start)
	}

	for i := range g.Nodes {
		g.validateNode(&g.Nodes[i], v)
	}
	g.validateEdges(byID, v)

	// Structural passes need resolvable references to mean anything.
	if !v.OK() {
		return v
	}

	g.validateReachability(v)
	g.validateAcyclic(v)
	g.validateJoins(v)
	g.validateGates(byID, v)
	g.validateGateText(byID, v)
	g.validateFreshness(v)
	g.validateReviewRoutes(v)
	g.validateDocWritesCommitted(byID, v)
	g.validateOwnWritesRefs(byID, v)
	return v
}

// validateReviewRoutes requires every review node — a send to the review role —
// to have an edge taken on failure (MUX-239). A review returning findings is a
// failed node, and a failed node that fires no edge fails its run "with no live
// edge": run 1788195259 died that way on 2026-08-31 with two must-fix findings
// in hand. Any failure edge is a route — to a fix node, a wait_human gate or a
// terminal — since the rule asks for a route, not a repair.
func (g *Graph) validateReviewRoutes(v *GraphValidation) {
	routed := make(map[string]bool)
	for _, e := range g.Edges {
		if edgeOutcome(e) == OutcomeFailure {
			routed[e.From] = true
		}
	}
	for _, n := range g.Nodes {
		if n.Type == NodeSend && n.Role == "review" && !routed[n.ID] {
			v.errf("review node %q has no failure route: add an edge from %q with \"outcome\": \"failure\" (to a fix node, a wait_human gate or a terminal), or a review returning findings fails the run with no live edge", n.ID, n.ID)
		}
	}
}

// isPlanRole reports whether a node's role reaches plan's inbox — plan itself,
// an alias, or the hosted docs role, which delivers to plan.
func isPlanRole(role string) bool {
	return WindowForRole(NormalizeBusRole(role)) == "plan"
}

// VerifyNodeReachable reports a plan verify-spec send node reachable from
// reviewNode along the graph's edges, any outcome and loop edges included — the
// node that owns that review's verification (MUX-251). With none the run
// verifies nothing after the review, so the daemon's own verify-spec must
// fire: 30-build-test-review, 70, 80 and 90 have none, and their reviews were
// once suppressed as graph-owned with no spec ticked and no time recorded.
// Loop edges count, so a loop's pr-review (55, 57), which runs after
// close-out, reaches the next item's update-spec and stays owned: its spec is
// already closed.
func (g *Graph) VerifyNodeReachable(reviewNode string) (string, bool) {
	out := g.outgoing()
	seen := map[string]bool{reviewNode: true}
	queue := []string{reviewNode}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, i := range out[id] {
			to := g.Edges[i].To
			if seen[to] {
				continue
			}
			seen[to] = true
			if n := g.node(to); n != nil && n.Type == NodeSend && n.Action == "verify-spec" && isPlanRole(n.Role) {
				return to, true
			}
			queue = append(queue, to)
		}
	}
	return "", false
}

// validateNode enforces per-type required fields and flags fields that
// have no meaning for the node's type.
func (g *Graph) validateNode(n *Node, v *GraphValidation) {
	if n.ID == "" {
		return // already reported by nodeByID
	}
	if !knownNodeTypes[n.Type] {
		v.errf("node %q has unknown type %q", n.ID, n.Type)
		return
	}

	requireRole := func() {
		if n.Role == "" {
			v.errf("%s node %q requires a role", n.Type, n.ID)
		} else if !IsKnownRole(NormalizeBusRole(n.Role)) {
			v.errf("%s node %q references unknown role %q", n.Type, n.ID, n.Role)
		} else if NormalizeBusRole(n.Role) == "prompt" {
			// Prompt requests carry a human's typed words — the approve
			// guard trusts them as such — so a graph cannot dispatch one.
			// CheckPromptAuthority also refuses at runtime; failing here
			// beats a run dying mid-flight (see bus/prompt_authority.go).
			v.errf("%s node %q targets the prompt role — prompt requests are human-initiated and cannot be dispatched by a graph", n.Type, n.ID)
		}
	}
	requireMessage := func() {
		if n.Message == "" {
			v.errf("%s node %q requires a message", n.Type, n.ID)
		}
	}

	switch n.Type {
	case NodeSend:
		requireRole()
		requireMessage()
		if n.Action == "" {
			v.errf("send node %q requires an action", n.ID)
		}
	case NodeSpawn:
		requireRole()
		requireMessage()
	case NodeMap:
		requireRole()
		requireMessage()
		if n.Items == "" {
			v.errf("map node %q requires an items source", n.ID)
		}
		if n.Workers < 0 {
			v.errf("map node %q: workers must not be negative", n.ID)
		}
	case NodeCondition:
		if len(n.Conditions) == 0 {
			v.errf("condition node %q has no conditions", n.ID)
		}
		for _, w := range ValidateConditions(n.Conditions) {
			// Errors here, not chain warnings: a typo would silently route failure.
			v.errf("condition node %q: %s", n.ID, w)
		}
		if raw, has := n.Conditions["spec_phase_committable"]; has {
			id, isStr := raw.(string)
			switch target := g.node(id); {
			case !isStr || id == "":
				v.errf("condition node %q: spec_phase_committable must name the guarded commit node", n.ID)
			case target == nil:
				v.errf("condition node %q: spec_phase_committable names unknown node %q", n.ID, id)
			case target.Guard != GuardPhaseProgress:
				v.errf("condition node %q: spec_phase_committable names %q, which lacks the %s guard the check mirrors", n.ID, id, GuardPhaseProgress)
			}
		}
	case NodeJoin:
		if n.Join == "" {
			v.errf("join node %q requires a join policy (all|any|quorum)", n.ID)
		}
	case NodeWaitEvent:
		if n.Event == "" {
			v.errf("wait_event node %q requires an event name", n.ID)
		}
	case NodeWaitHuman:
		// No required fields; Message is an optional approval prompt.
	case NodeGraph:
		if n.Graph == "" {
			v.errf("graph node %q requires a graph template name", n.ID)
		}
	}
	if (n.Graph != "" || n.Subgraph != nil) && n.Type != NodeGraph {
		v.errf("node %q names a graph but type %q — only graph nodes start one", n.ID, n.Type)
	}

	if n.Join != "" && n.Type != NodeJoin {
		v.errf("node %q has a join policy but type %q", n.ID, n.Type)
	}
	if n.Guard != "" {
		if !knownNodeGuards[n.Guard] {
			v.errf("node %q has unknown guard %q (known: %s, %s, %s)", n.ID, n.Guard, GuardSpecComplete, GuardPhaseComplete, GuardPhaseProgress)
		}
		if n.Type != NodeSend && n.Type != NodeSpawn {
			v.errf("node %q has a guard but type %q — guards are dispatch-time and only apply to send/spawn nodes", n.ID, n.Type)
		}
	}
	if n.NeverAutoApprove && n.Type != NodeWaitHuman {
		v.errf("node %q sets never_auto_approve but type %q — it only applies to wait_human gates", n.ID, n.Type)
	}
	g.validateDecisionGate(n, v)
	if n.AdoptsTree && (n.Type != NodeWaitHuman || !n.NeverAutoApprove) {
		v.errf("node %q sets adopts_tree — only a never_auto_approve wait_human gate may adopt files into a run", n.ID)
	}
	if n.RetryKeepsApproval && (n.Type != NodeWaitHuman || n.TrackerConsent || n.AnswersFor != "") {
		v.errf("node %q sets retry_keeps_approval — only an ordinary wait_human gate keeps its approval across a retry", n.ID)
	}
	if n.TrackerConsent && n.Type != NodeWaitHuman {
		v.errf("node %q sets tracker_consent but type %q — only a wait_human gate gives the tracker consent", n.ID, n.Type)
	}
	switch {
	case n.TrackerScope != "" && !n.TrackerConsent:
		v.errf("node %q sets tracker_scope without tracker_consent", n.ID)
	case n.TrackerScope != "" && n.TrackerScope != TrackerScopeDefectIssues:
		v.errf("node %q has unknown tracker_scope %q (known: %s)", n.ID, n.TrackerScope, TrackerScopeDefectIssues)
	}
	if len(n.Conditions) > 0 && n.Type != NodeCondition {
		v.warnf("node %q has conditions but type %q — they are ignored", n.ID, n.Type)
	}
	if n.TimeoutSec < 0 {
		v.errf("node %q has negative timeout_secs", n.ID)
	}
}

// validateDecisionGate keeps a decision gate (answers_for) what the executor
// relies on: a wait_human gate, never auto-approved, naming a spawn node that
// routes its needs-decision outcome to it. Auto-approval cannot answer for the
// user, and a gate its asker never reaches would ask nobody's question.
func (g *Graph) validateDecisionGate(n *Node, v *GraphValidation) {
	if n.AnswersFor == "" {
		return
	}
	if n.Type != NodeWaitHuman {
		v.errf("node %q sets answers_for but type %q — only a wait_human gate takes an answer", n.ID, n.Type)
		return
	}
	if !n.NeverAutoApprove {
		v.errf("decision gate %q must set never_auto_approve — auto-approval never answers for the user", n.ID)
	}
	asker := g.node(n.AnswersFor)
	if asker == nil || asker.Type != NodeSpawn {
		v.errf("decision gate %q answers for %q, which is not a spawn node", n.ID, n.AnswersFor)
		return
	}
	for _, e := range g.Edges {
		if e.From == asker.ID && e.To == n.ID && edgeOutcome(e) == OutcomeNeedsDecision {
			return
		}
	}
	v.errf("decision gate %q answers for %q, but no edge routes %q's %q outcome to it", n.ID, asker.ID, asker.ID, OutcomeNeedsDecision)
}

// validateEdges checks reference integrity and duplicate edges.
func (g *Graph) validateEdges(byID map[string]*Node, v *GraphValidation) {
	seen := make(map[string]bool)
	for i, e := range g.Edges {
		if e.From == "" || e.To == "" {
			v.errf("edge %d is missing from/to", i)
			continue
		}
		if _, ok := byID[e.From]; !ok {
			v.errf("edge %d references undefined node %q", i, e.From)
		}
		if _, ok := byID[e.To]; !ok {
			v.errf("edge %d references undefined node %q", i, e.To)
		}
		if e.MaxIterations < 0 {
			v.errf("edge %s->%s has negative max_iterations", e.From, e.To)
		}
		if e.capForms() > 1 {
			v.errf("edge %s->%s sets more than one of max_iterations, max_iterations_from_spec, max_iterations_from_backlog and max_iterations_from_active_spec — choose one", e.From, e.To)
		}
		key := e.From + "\x00" + e.To + "\x00" + edgeOutcome(e)
		if seen[key] {
			v.errf("duplicate edge %s->%s on outcome %q", e.From, e.To, edgeOutcome(e))
		}
		seen[key] = true
		g.validateResets(e, v)
	}
}

// validateResets keeps a resets_iterations declaration bounded. An uncapped
// resetting edge in the reset edge's cycle would refill its budget forever,
// as would an edge resetting itself or two edges resetting each other.
func (g *Graph) validateResets(e Edge, v *GraphValidation) {
	known := map[string]bool{}
	for _, n := range g.Nodes {
		known[n.ID] = true
	}
	for _, id := range e.ClearsOutputs {
		if !known[id] {
			v.errf("edge %s->%s clears the output of %q, which names no node", e.From, e.To, id)
		}
	}
	if len(e.ResetsIterations) == 0 {
		return
	}
	if !e.Capped() {
		v.errf("edge %s->%s resets iterations but has no cap of its own — the budget it refreshes would be unbounded", e.From, e.To)
	}
	for _, ref := range e.ResetsIterations {
		targets := g.resetTargets(ref)
		if len(targets) == 0 {
			v.errf("edge %s->%s resets %q, which names no edge", e.From, e.To, ref)
		}
		for _, t := range targets {
			switch {
			case EdgeFireKey(t) == EdgeFireKey(e):
				v.errf("edge %s->%s resets its own iterations", e.From, e.To)
			case g.resetsReach(t, EdgeFireKey(e)):
				v.errf("edge %s->%s resets %q, whose own resets lead back to it — chained resets around a cycle are unbounded", e.From, e.To, ref)
			}
		}
	}
}

// resetsReach reports whether following resets_iterations from edge from
// reaches the edge keyed target. A reset chain of capped edges is bounded —
// each count is capped by those above it — so only a cycle is refused.
func (g *Graph) resetsReach(from Edge, target string) bool {
	seen := map[string]bool{}
	queue := []Edge{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		key := EdgeFireKey(cur)
		if seen[key] {
			continue
		}
		seen[key] = true
		for _, ref := range cur.ResetsIterations {
			for _, t := range g.resetTargets(ref) {
				if EdgeFireKey(t) == target {
					return true
				}
				queue = append(queue, t)
			}
		}
	}
	return false
}

// edgeOutcome resolves the effective outcome of an edge (empty = success).
func edgeOutcome(e Edge) string {
	if e.Outcome == "" {
		return OutcomeSuccess
	}
	return e.Outcome
}

// validateReachability requires every node to be reachable from start.
func (g *Graph) validateReachability(v *GraphValidation) {
	out := g.outgoing()
	reached := map[string]bool{g.Start: true}
	queue := []string{g.Start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, i := range out[cur] {
			to := g.Edges[i].To
			if !reached[to] {
				reached[to] = true
				queue = append(queue, to)
			}
		}
	}
	for _, n := range g.Nodes {
		if !reached[n.ID] {
			v.errf("node %q is unreachable from start", n.ID)
		}
	}
}

// validateAcyclic runs a DFS cycle check over the graph with capped loop
// edges removed — explicitly capped (max_iterations > 0), derived from the
// spec or backlog at run creation, or read from the active spec when fired.
// Any cycle that survives has no iteration bound and would run forever, so it
// is an error.
func (g *Graph) validateAcyclic(v *GraphValidation) {
	out := make(map[string][]string)
	for _, e := range g.Edges {
		if e.Capped() {
			continue
		}
		out[e.From] = append(out[e.From], e.To)
	}

	const (
		white = 0 // unvisited
		gray  = 1 // on the current DFS path
		black = 2 // fully explored
	)
	color := make(map[string]int)

	var visit func(id string) string
	visit = func(id string) string {
		color[id] = gray
		for _, to := range out[id] {
			switch color[to] {
			case gray:
				return to
			case white:
				if c := visit(to); c != "" {
					return c
				}
			}
		}
		color[id] = black
		return ""
	}

	for _, n := range g.Nodes {
		if color[n.ID] == white {
			if c := visit(n.ID); c != "" {
				v.errf("uncapped cycle through node %q — loops require max_iterations on a loop edge", c)
				return
			}
		}
	}
}

// validateJoins enforces join-policy sanity against actual incoming edges.
func (g *Graph) validateJoins(v *GraphValidation) {
	in := g.incoming()
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Type != NodeJoin {
			if n.Quorum != 0 {
				v.warnf("node %q has quorum but is not a join node", n.ID)
			}
			continue
		}
		inCount := len(in[n.ID])
		switch n.Join {
		case JoinAll, JoinAny:
			if n.Quorum != 0 {
				v.warnf("join node %q has quorum but policy %q", n.ID, n.Join)
			}
		case JoinQuorum:
			if n.Quorum < 1 || n.Quorum > inCount {
				v.errf("join node %q quorum %d out of range (1..%d incoming edges)", n.ID, n.Quorum, inCount)
			}
		case "":
			// reported by validateNode
		default:
			v.errf("join node %q has unknown policy %q (want all|any|quorum)", n.ID, n.Join)
		}
		if inCount < 2 {
			v.warnf("join node %q has %d incoming edge(s) — barrier has nothing to join", n.ID, inCount)
		}
	}
}

// reachableStoppingAt returns the node ids reachable from start without
// crossing any node for which stop returns true. Stopped nodes are
// entered (present in the set) but their outgoing edges are not
// followed — territory beyond them is unreachable by this walk. Backs
// the validate-time gate rule; the retry re-arm cut uses the per-gate walks
// (gateTerritory, commitTerritory) for the same stop-at-gates semantics.
func (g *Graph) reachableStoppingAt(byID map[string]*Node, stop func(*Node) bool) map[string]bool {
	out := g.outgoing()
	seen := map[string]bool{g.Start: true}
	queue := []string{g.Start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if n, ok := byID[cur]; ok && stop(n) {
			continue
		}
		for _, i := range out[cur] {
			to := g.Edges[i].To
			if !seen[to] {
				seen[to] = true
				queue = append(queue, to)
			}
		}
	}
	return seen
}

// gateTerritory returns the set of nodes a gate releases: everything
// reachable from gateID without crossing another wait_human node, with
// only success edges followed on the first hop (a gate only produces
// success — its other edges never fire; PR #49 Copilot). Shared by
// validateGateText and, for consent gates, the retry re-arm cut
// (staleApprovalGates, MUX-132): a node in a gate's territory has that gate
// as the LAST gate on at least one path, so the gate's approval is one of
// the consents that released it. An ordinary gate's commit reach is
// commitTerritory.
func (g *Graph) gateTerritory(byID map[string]*Node, gateID string) map[string]bool {
	return g.territoryStoppingAt(byID, gateID, releasesWork)
}

// releasesWork reports whether a node is a gate whose approval releases the
// work after it. A decision gate (answers_for) is not: its approval is the
// user's answer to a worker's question, so it neither gates a mutation nor ends
// another gate's territory (MUX-267).
func releasesWork(n *Node) bool {
	return n.Type == NodeWaitHuman && n.AnswersFor == ""
}

// commitTerritory is the territory whose git mutations an ordinary gate's
// approval releases: gateTerritory, except that a tracker_consent gate is
// crossed rather than stopped at. A consent never releases a commit, so the
// validator's git rule looks through it (validateGates' ungatedForGit), and
// the commit backstop and the retry re-arm cut must agree — otherwise gate →
// consent → commit validates, then its commit is refused after approval.
func (g *Graph) commitTerritory(byID map[string]*Node, gateID string) map[string]bool {
	return g.territoryStoppingAt(byID, gateID, func(n *Node) bool { return releasesWork(n) && !n.TrackerConsent })
}

// territoryStoppingAt walks from gateID without crossing a node stop reports.
// A gate produces only success, so from gateID and from any gate crossed only
// success edges are followed.
func (g *Graph) territoryStoppingAt(byID map[string]*Node, gateID string, stop func(*Node) bool) map[string]bool {
	out := g.outgoing()
	seen := map[string]bool{gateID: true}
	queue := []string{gateID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		n := byID[cur]
		if cur != gateID && n != nil && stop(n) {
			continue
		}
		successOnly := cur == gateID || (n != nil && n.Type == NodeWaitHuman)
		for _, ei := range out[cur] {
			e := g.Edges[ei]
			if successOnly && edgeOutcome(e) != OutcomeSuccess {
				continue
			}
			if !seen[e.To] {
				seen[e.To] = true
				queue = append(queue, e.To)
			}
		}
	}
	return seen
}

// validateGates enforces the wait_human gate rule: no git-mutation or
// Atlassian-write node may be reachable from start without crossing a
// wait_human node. Traversal stops at wait_human nodes — everything
// beyond them is gated territory.
//
// A tracker_consent gate counts only for tracker writes: its approval is a
// consent to tracker updates, so a git mutation still needs an ordinary gate
// on every path to it. A tracker_notice needs a consent gate whose grant it is
// sent under.
//
// In a graph with a tracker_consent gate, a tracker write is released only by
// the run's grant (CheckTrackerWriteForMessage), so it needs a consent gate on
// every path to it — an ordinary gate alone would validate, then the write
// would be refused at the send. A graph without one keeps the plain gate rule.
func (g *Graph) validateGates(byID map[string]*Node, v *GraphValidation) {
	ungated := g.reachableStoppingAt(byID, releasesWork)
	ungatedForGit := g.reachableStoppingAt(byID, func(n *Node) bool { return releasesWork(n) && !n.TrackerConsent })
	hasConsent := graphHasTrackerConsent(g)
	unconsented := g.reachableStoppingAt(byID, func(n *Node) bool { return n.TrackerConsent })

	for i := range g.Nodes {
		n := &g.Nodes[i]
		tracker := gatedTrackerWriteActions[n.Action]
		switch {
		case nodeRequiresGate(n) && ungated[n.ID]:
			v.errf("node %q fires a git/Atlassian mutation without an upstream wait_human gate", n.ID)
		case nodeRequiresGate(n) && !tracker && ungatedForGit[n.ID]:
			v.errf("node %q fires a git mutation that only a tracker_consent gate stands before — a tracker consent never releases a commit", n.ID)
		case nodeRequiresGate(n) && tracker && hasConsent && unconsented[n.ID]:
			v.errf("node %q fires a tracker write with a path that crosses no tracker_consent gate — in a graph with tracker consent only the run's grant releases a tracker write", n.ID)
		}
		if isDeployNode(n) && ungated[n.ID] {
			v.warnf("deploy node %q has no upstream wait_human gate — launching the run is its only approval", n.ID)
		}
	}
	if g.TrackerNotice != "" && !hasConsent {
		v.errf("graph %q has a tracker_notice but no tracker_consent gate to send it under", g.Name)
	}
}

// isDeployNode reports whether a node delivers work to the deploy role —
// an infrastructure mutation outside the git/Atlassian gate rule, flagged
// as a warning rather than gated (MUX-114 Phase 3).
func isDeployNode(n *Node) bool {
	if n.Type != NodeSend && n.Type != NodeSpawn && n.Type != NodeMap {
		return false
	}
	return NormalizeBusRole(n.Role) == "deploy"
}

// Gate-text keyword classes (MUX-114 Phase 3). A gate message "names" a
// dominated mutation when it carries at least one term of the mutation's
// class, matched on word boundaries — plain substring would let "Approve"
// satisfy "pr". Prefix matching covers inflections (commit/committing,
// push/pushing, reply/replying). A heuristic, so violations are warnings:
// user graphs must not be blocked by vocabulary, while the builtin pin
// test holds shipped templates to zero warnings.
var gateTextGitExact = map[string]bool{"pr": true, "gh": true, "git": true}

var gateTextGitPrefixes = []string{
	"commit", "push", "stag", "checkout", "branch", "rebase",
	"merge", "tag", "release", "issue", "comment", "repl",
}

var gateTextAtlassianPrefixes = []string{
	"jira", "confluence", "tracker", "story", "issue", "comment",
}

// gateNamesMutation reports whether a gate message names the mutation
// class of a dominated node.
func gateNamesMutation(msg string, n *Node) bool {
	tokens := strings.FieldsFunc(strings.ToLower(msg), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	git := NormalizeBusRole(n.Role) == "commit"
	prefixes := gateTextAtlassianPrefixes
	if git {
		prefixes = gateTextGitPrefixes
	}
	for _, t := range tokens {
		if git && gateTextGitExact[t] {
			return true
		}
		for _, p := range prefixes {
			if strings.HasPrefix(t, p) {
				return true
			}
		}
	}
	return false
}

// validateGateText warns when a wait_human gate's message fails to name a
// mutation its approval releases. The territory a gate releases is
// everything reachable from it without crossing another gate — the
// nearest-gate principle: a later gate re-states what it dominates, so an
// earlier one need not (MUX-114: gate2 said "review feedback" while three
// nodes later a spec move was pushed).
//
// In a graph with a tracker_consent gate a tracker write is released by the
// run's grant, never by the ordinary gate whose territory it sits in
// (CheckTrackerWriteForMessage), so only the consent gate need name it. A git
// mutation is released by the ordinary gate before it, across any consent gate
// between (commitTerritory), and never by a consent gate, so the ordinary gate
// is the one that must name it.
func (g *Graph) validateGateText(byID map[string]*Node, v *GraphValidation) {
	consent := graphHasTrackerConsent(g)
	for i := range g.Nodes {
		gate := &g.Nodes[i]
		if !releasesWork(gate) {
			continue
		}
		seen := g.gateTerritory(byID, gate.ID)
		gitSeen := map[string]bool{}
		if !gate.TrackerConsent {
			gitSeen = g.commitTerritory(byID, gate.ID)
		}
		for j := range g.Nodes {
			n := &g.Nodes[j]
			if n.ID == gate.ID || !nodeRequiresGate(n) {
				continue
			}
			tracker := gatedTrackerWriteActions[n.Action]
			switch {
			case tracker && (!seen[n.ID] || consent && !gate.TrackerConsent):
				continue
			case !tracker && !gitSeen[n.ID]:
				continue
			}
			if !gateNamesMutation(gate.Message, n) {
				v.warnf("gate %q releases mutation node %q but its message does not name the mutation — the approval must state its consequence", gate.ID, n.ID)
			}
		}
	}
}

// GraphTemplateInfo describes one resolvable template for graph list.
type GraphTemplateInfo struct {
	Name        string
	Source      string // "project", "user", or "builtin"
	Description string
}

// Writable graph template scopes. Builtins are read-only — there is
// deliberately no scope naming them.
const (
	GraphScopeProject = "project"
	GraphScopeUser    = "user"
)

// projectGraphDir is the project-local template directory (tier 1).
const projectGraphDir = ".muxcode/graphs"

// userGraphDir returns the user-level template directory (tier 2).
func userGraphDir() string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "muxcode", "graphs")
}

// ResolveGraphTemplate finds a graph template by name using the same
// 3-tier precedence as agent files: project > user > builtin. Returns
// the parsed graph and its source tier.
func ResolveGraphTemplate(name string) (*Graph, string, error) {
	p := filepath.Join(projectGraphDir, name+".json")
	if _, err := os.Stat(p); err == nil {
		g, err := LoadGraphFile(p)
		return g, "project", err
	}

	if dir := userGraphDir(); dir != "" {
		p = filepath.Join(dir, name+".json")
		if _, err := os.Stat(p); err == nil {
			g, err := LoadGraphFile(p)
			return g, "user", err
		}
	}

	if data, ok := builtinGraphJSON[name]; ok {
		g, err := ParseGraph([]byte(data))
		return g, "builtin", err
	}

	if current, ok := renamedGraphTemplates[name]; ok {
		return nil, "", fmt.Errorf("unknown graph template: %q (renamed to %q)", name, current)
	}
	return nil, "", fmt.Errorf("unknown graph template: %q", name)
}

// renamedGraphTemplates maps retired builtin names to their current ones.
// A retired name fails loudly naming its successor rather than resolving
// as an alias — the rename exists so the name says what the template
// does, and an alias would keep the old one in circulation.
//
// Builtins carry a workflow-stage prefix in tens (10-story-to-spec …
// 120-deploy-verify) so every listing reads top-down as the dev workflow
// and a new stage fits between two others without renaming either; see
// graphTemplateLess for the order.
var renamedGraphTemplates = map[string]string{
	"story-to-spec":         "10-story-to-spec",
	"build-test-review":     "30-build-test-review",
	"spec-to-pr":            "50-spec-to-pr",
	"req-code-pr":           "50-spec-to-pr",
	"story-lifecycle":       "50-spec-to-pr", // removed — 50-spec-to-pr covers the same arc
	"pr-local-review":       "70-pr-local-review",
	"commit-pr-review-loop": "80-pr-review-fix", // removed — 50-spec-to-pr opens the PR, 80-pr-review-fix answers its review
	"update-spec-docs":      "100-docs-sync",
	"deploy-verify":         "120-deploy-verify",
}

// graphTemplateLess orders templates by workflow stage number, then name;
// a name with no stage prefix sorts after every staged one. Plain string
// order would put 100-docs-sync ahead of 20-defect-to-spec.
func graphTemplateLess(a, b string) bool {
	sa, oka := graphTemplateStage(a)
	sb, okb := graphTemplateStage(b)
	switch {
	case oka && okb && sa != sb:
		return sa < sb
	case oka != okb:
		return oka
	}
	return a < b
}

// graphTemplateStage returns the leading workflow-stage number of a
// template name ("50-spec-to-pr" → 50).
func graphTemplateStage(name string) (int, bool) {
	digits, rest, ok := strings.Cut(name, "-")
	if !ok || digits == "" || rest == "" {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0, false
	}
	return n, true
}

// ListGraphTemplates enumerates all resolvable templates across the three
// tiers. A name appearing in multiple tiers is listed once at its highest
// precedence, matching what ResolveGraphTemplate would load.
func ListGraphTemplates() []GraphTemplateInfo {
	seen := make(map[string]bool)
	var infos []GraphTemplateInfo

	addDir := func(dir, source string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), ".json")
			if seen[name] {
				continue
			}
			seen[name] = true
			desc := ""
			if g, err := LoadGraphFile(filepath.Join(dir, e.Name())); err == nil {
				desc = g.Description
			}
			infos = append(infos, GraphTemplateInfo{Name: name, Source: source, Description: desc})
		}
	}

	addDir(projectGraphDir, "project")
	if dir := userGraphDir(); dir != "" {
		addDir(dir, "user")
	}
	for name, data := range builtinGraphJSON {
		if seen[name] {
			continue
		}
		seen[name] = true
		desc := ""
		if g, err := ParseGraph([]byte(data)); err == nil {
			desc = g.Description
		}
		infos = append(infos, GraphTemplateInfo{Name: name, Source: "builtin", Description: desc})
	}

	sort.Slice(infos, func(i, j int) bool { return graphTemplateLess(infos[i].Name, infos[j].Name) })
	return infos
}

// graphScopeDir maps a writable scope to its template directory.
func graphScopeDir(scope string) (string, error) {
	switch scope {
	case GraphScopeProject:
		return projectGraphDir, nil
	case GraphScopeUser:
		dir := userGraphDir()
		if dir == "" {
			return "", fmt.Errorf("cannot resolve user graph directory: no home directory")
		}
		return dir, nil
	}
	return "", fmt.Errorf("unknown graph scope %q (want %q or %q)", scope, GraphScopeProject, GraphScopeUser)
}

// WriteGraphDefinition validates g and writes it as <name>.json into the
// scope's template directory, creating the directory on first write so a
// fresh checkout with no .muxcode/graphs/ works. Validation runs before
// anything touches the filesystem: a failing definition leaves no file
// and no directory behind, and the returned GraphValidation carries the
// errors for the caller to report. The write itself is atomic (tmp +
// rename, like the run store) so a crash cannot leave a half-written
// template that ResolveGraphTemplate would later load. The graph name
// doubles as the filename, so names that would escape the directory or
// hide the file are rejected.
func WriteGraphDefinition(g *Graph, scope string) (string, *GraphValidation, error) {
	dir, err := graphScopeDir(scope)
	if err != nil {
		return "", nil, err
	}
	v := g.Validate()
	if !v.OK() {
		return "", v, fmt.Errorf("graph %q failed validation; not written", g.Name)
	}
	if strings.ContainsAny(g.Name, `/\`) || strings.HasPrefix(g.Name, ".") {
		return "", v, fmt.Errorf("graph name %q is not usable as a template filename", g.Name)
	}
	// Required at the creation chokepoint only — not in Validate(), which
	// also gates RUNNING existing description-less template files. The
	// launcher lists every template with its description; a new graph
	// without one is an unlabeled row nobody can tell apart later.
	if strings.TrimSpace(g.Description) == "" {
		return "", v, fmt.Errorf("graph %q has no description — add a one-line \"description\" field; the launcher lists templates by it", g.Name)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", v, err
	}
	data, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return "", v, err
	}
	path := filepath.Join(dir, g.Name+".json")
	if err := atomicWriteFile(path, append(data, '\n')); err != nil {
		return "", v, err
	}
	return path, v, nil
}
