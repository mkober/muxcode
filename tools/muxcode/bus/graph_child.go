package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// freezeSubgraphs returns g with every graph node's template resolved into the
// node's Subgraph, recursively, or g itself when it has none to resolve.
//
// It runs at run creation, in the launching process: the template tiers
// resolve against its working directory (.muxcode/graphs is project-relative),
// which the daemon starting the child later does not share. Freezing also
// makes a child immune to template edits while its parent is in flight, the
// same promise the parent's own frozen copy makes, and surfaces a missing or
// invalid child template at launch instead of at the end of the parent.
//
// chain holds the template names from the launched one down to g's, since a
// graph node names a template. Template names alone identify a graph here: a
// declared graph name need not match its file, and two distinct templates may
// declare the same one. A graph that would start a template already above it is
// refused — each child would start the next forever.
func freezeSubgraphs(g *Graph, chain []string) (*Graph, error) {
	var frozen *Graph
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Type != NodeGraph {
			continue
		}
		if slices.Contains(chain, n.Graph) {
			return nil, fmt.Errorf("graph node %q starts %q, which is already starting it (%v)", n.ID, n.Graph, chain)
		}
		sub := n.Subgraph
		if sub == nil {
			resolved, _, err := ResolveGraphTemplate(n.Graph)
			if err != nil {
				return nil, fmt.Errorf("graph node %q: %w", n.ID, err)
			}
			sub = resolved
		}
		if v := sub.Validate(); !v.OK() {
			return nil, fmt.Errorf("graph node %q: graph %q is invalid: %v", n.ID, n.Graph, v.Errors)
		}
		sub, err := freezeSubgraphs(sub, append(slices.Clip(chain), n.Graph))
		if err != nil {
			return nil, err
		}
		if frozen == nil {
			cp := *g
			cp.Nodes = slices.Clone(g.Nodes)
			frozen = &cp
		}
		frozen.Nodes[i].Subgraph = sub
	}
	if frozen == nil {
		return g, nil
	}
	return frozen, nil
}

// runGraphNode starts node n's child run under childID — the id dispatch chose
// for this pass and stored as the node's TaskID — and finishes the node:
// success names the child, failure says why none started. The node does not
// wait for the child — it hands off, and the child runs, gates and fails on its
// own.
//
// A child whose existence cannot be checked is left alone, logged, and retried
// on the next tick: starting it blind could start a second one.
func runGraphNode(session string, run *GraphRun, n *Node, childID string) {
	child, err := startChildGraphRun(session, run, n, childID)
	if errors.Is(err, errChildLookup) {
		LogLifecycle(session, "warn", "daemon", "graph-child-lookup-failed",
			fmt.Sprintf("%s: %s: %v — retrying next tick", run.ID, n.ID, err))
		return
	}
	if err != nil {
		finishNode(session, run, n, OutcomeFailure, fmt.Sprintf("could not start graph %s: %v", n.Graph, err))
		return
	}
	finishNode(session, run, n, OutcomeSuccess, fmt.Sprintf(
		"Started graph run %s (%s) — follow it with: muxcode graph status %s", child.ID, n.Graph, child.ID))
}

// startChildGraphRun starts node n's frozen subgraph as a child of run under
// childID, or adopts the child already there — a daemon that died between
// creating the child and finishing the node resumes here, and must not start a
// second one. The id is chosen at dispatch, so recovery checks one path rather
// than searching every run: a search skips a record it cannot read, and would
// start a duplicate beside an unreadable child. Only run.json, written last,
// marks a child as started; a directory without one is a creation the daemon
// died inside, and is completed under the same id. A child whose run.json
// exists but cannot be loaded is neither adopted nor replaced: the daemon
// cannot run it, so the node fails naming it — as it does for a readable run
// at that id that names another parent run or node. A loop that re-enters the node
// gets a new id, and starts a new child.
//
// The child inherits its parent's creator rather than taking the daemon's: the
// daemon only carries out a hand-off the parent's launcher set up, so a
// user-launched chain stays one a peer may not cancel, and an agent-launched
// one stays one whose gates that agent may not approve (CheckCancelAuthority,
// CheckGateApprovalAuthority). Gate auto-approval is never inherited: it is the
// user's consent to one launch of one graph.
//
// The child's intent is the node's interpolated message; with none, the active
// spec's intent for a spec-driven child, else the parent's intent.
func startChildGraphRun(session string, run *GraphRun, n *Node, childID string) (*GraphRun, error) {
	if childID == "" {
		return nil, fmt.Errorf("node %q has no child run id", n.ID)
	}
	switch _, err := statRunFn(graphRunPath(session, childID)); {
	case err == nil:
		child, rerr := ReadGraphRun(session, childID)
		if rerr != nil {
			return nil, fmt.Errorf("child run %s exists but cannot be loaded, so it will not run — inspect or cancel it: %v", childID, rerr)
		}
		if child.ParentRun != run.ID || child.ParentNode != n.ID {
			return nil, fmt.Errorf("run %s at this pass's child id belongs to run %q node %q, not %s node %s — refusing to adopt it",
				childID, child.ParentRun, child.ParentNode, run.ID, n.ID)
		}
		return child, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("%w: %v", errChildLookup, err)
	}
	if n.Subgraph == nil {
		return nil, fmt.Errorf("node %q carries no frozen graph", n.ID)
	}
	intent := run.Intent
	switch {
	case n.Message != "":
		intent = interpolateGraphMessage(session, run, n.Message, "")
	case n.Subgraph.RequiresSpec:
		spec, err := ActiveSpecIntent(session)
		if err != nil {
			return nil, err
		}
		intent = spec.Intent
	}
	if err := recordChildHandoff(session, run.ID, n.ID, childID); err != nil {
		return nil, err
	}
	return createGraphRunAs(session, n.Subgraph, n.Graph, intent, &GraphRun{
		ID:            childID,
		CreatedBy:     run.CreatedBy,
		Trigger:       RunTriggerGraphEdge,
		TriggerDetail: run.ID,
		ParentRun:     run.ID,
		ParentNode:    n.ID,
	})
}

// childHandoffEvent is the audit row corroborating a child handoff record;
// rotation preserves it (lifecycleAuditEvents).
const childHandoffEvent = "graph-child-handoff"

// childHandoff is the parent's own record that its graph node started a child
// run. One is written per child and never changed, so a loop that re-enters
// the node and starts another child leaves earlier links intact.
type childHandoff struct {
	Node  string `json:"node"`
	Child string `json:"child"`
	At    int64  `json:"at"`
}

func childHandoffPath(session, parentID, childID string) string {
	return filepath.Join(filepath.Dir(graphRunPath(session, parentID)), "children", childID+".json")
}

func childHandoffDetail(parentID string, h childHandoff) string {
	return fmt.Sprintf("Graph run %s node %q started child run %s", parentID, h.Node, h.Child)
}

// recordChildHandoff writes the parent's handoff record for childID and its
// audit row, before the child exists.
func recordChildHandoff(session, parentID, nodeID, childID string) error {
	h := childHandoff{Node: nodeID, Child: childID, At: time.Now().Unix()}
	path := childHandoffPath(session, parentID, childID)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := atomicWriteJSON(path, h); err != nil {
		return err
	}
	if err := writeAuditRow(session, "daemon", childHandoffEvent, childHandoffDetail(parentID, h), h.At); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// childHandoffDenial reports why parent's own records do not show its node
// childNode starting childID, or "" when they do: the handoff record, its
// audit row, and a graph node of that id in the parent's frozen graph.
func childHandoffDenial(session, parentID, childNode, childID string) string {
	var h childHandoff
	data, err := os.ReadFile(childHandoffPath(session, parentID, childID))
	if err != nil || json.Unmarshal(data, &h) != nil || h.Child != childID || h.Node != childNode {
		return fmt.Sprintf("parent run %s holds no record of node %q starting run %s", parentID, childNode, childID)
	}
	pg, err := ReadGraphRunGraph(session, parentID)
	if err != nil {
		return fmt.Sprintf("parent run %s's frozen graph cannot be read", parentID)
	}
	if n := pg.node(childNode); n == nil || n.Type != NodeGraph {
		return fmt.Sprintf("parent run %s has no graph node %q", parentID, childNode)
	}
	if auditRowExists(session, childHandoffEvent, "daemon", childHandoffDetail(parentID, h), h.At) {
		return ""
	}
	return fmt.Sprintf("no %s audit event matches parent run %s's record of starting run %s", childHandoffEvent, parentID, childID)
}

// errChildLookup marks a child run whose existence could not be checked.
var errChildLookup = errors.New("cannot check whether this pass's child run exists")

// statRunFn is os.Stat, replaceable by tests that need the run store unreadable.
var statRunFn = os.Stat
