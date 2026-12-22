package bus

import (
	"sort"
	"strings"
)

// docWritingPlanActions are the plan actions that write the checkout: specs,
// ticks, time rows, close-out moves and backlog rows. A plan send with any
// other action — a read, a tracker write — writes no file unless it says so
// with writes_docs.
var docWritingPlanActions = map[string]bool{
	"update-docs":     true,
	"verify-spec":     true,
	"close-spec":      true,
	"defect-select":   true,
	"record-decision": true,
	"docs-fix":        true,
	SpecChangeAction:  true,
}

// writesDocs reports whether a node is a plan send that writes the checkout.
func writesDocs(n *Node) bool {
	return n.Type == NodeSend && NormalizeBusRole(n.Role) == "plan" && (docWritingPlanActions[n.Action] || n.WritesDocs)
}

// carriesCommit reports whether a node commits the checkout: a send to the
// commit agent with the commit action.
func carriesCommit(n *Node) bool {
	return n.Type == NodeSend && NormalizeBusRole(n.Role) == "commit" && n.Action == "commit"
}

// validateDocWritesCommitted refuses a graph in which a doc-writing plan node
// can reach the end of the run — a node with no outgoing edge — without
// passing a commit node (MUX-264): its files would outlive the run
// uncommitted, and the next run's clean-tree check would stop on them. A walk
// ends at a commit node, and at a node carrying uncommitted_ok, whose text
// states why the writes may stay uncommitted there — a draft left for the
// user by design, a child run that commits it, a branch on which the writing
// node wrote nothing. A writing node carrying uncommitted_ok is exempt.
//
// A failure with no edge is not an end: it fails the run, which a retry
// resumes, and a check between the write and the commit lets the run's own
// writes through (D1).
//
// A graph with no commit node at all is warned, not refused: it commits
// nothing by construction, so its writes are left to the user as every other
// change it makes is — the defect is a run that commits and misses its own.
func (g *Graph) validateDocWritesCommitted(byID map[string]*Node, v *GraphValidation) {
	out := map[string][]string{}
	commits := false
	for _, e := range g.Edges {
		out[e.From] = append(out[e.From], e.To)
	}
	for i := range g.Nodes {
		commits = commits || carriesCommit(&g.Nodes[i])
	}
	report := v.warnf
	if commits {
		report = v.errf
	}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if !writesDocs(n) || n.UncommittedOK != "" {
			continue
		}
		if end := uncommittedEnd(n.ID, byID, out); end != "" {
			report("node %q writes the checkout and can reach the end of the run at %q with no commit node after it — add a commit, or state why the writes may stay uncommitted with uncommitted_ok", n.ID, end)
		}
	}
}

// uncommittedEnd returns a terminal node reachable from start along a path
// with no commit node and no uncommitted_ok node, or "".
func uncommittedEnd(start string, byID map[string]*Node, out map[string][]string) string {
	seen := map[string]bool{}
	stack := []string{start}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		n := byID[id]
		if n == nil {
			continue
		}
		if id != start && (carriesCommit(n) || n.UncommittedOK != "") {
			continue
		}
		next := out[id]
		if len(next) == 0 {
			return id
		}
		sorted := append([]string(nil), next...)
		sort.Sort(sort.Reverse(sort.StringSlice(sorted)))
		stack = append(stack, sorted...)
	}
	return ""
}

// validateOwnWritesRefs requires an own_writes story_from to name a node of
// the graph, whose report the condition reads.
func (g *Graph) validateOwnWritesRefs(byID map[string]*Node, v *GraphValidation) {
	for _, n := range g.Nodes {
		val, ok := n.Conditions[CondOwnWrites]
		if !ok {
			continue
		}
		mode, arg, err := ownWritesMode(val)
		if err != nil || mode != "story_from" {
			continue
		}
		if _, ok := byID[arg]; !ok {
			v.errf("node %q: %s story_from names %q, which is not a node of this graph", n.ID, CondOwnWrites, strings.TrimSpace(arg))
		}
	}
}
