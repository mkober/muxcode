package bus

import (
	"fmt"
	"testing"
)

// MUX-259: a git step of 50, 55 or 57 that finishes with no authoritative
// result parks for a person. With no unknown edge the node takes the generic
// unverified hold, whose release follows the success road — on a 55 or 57
// --auto-approve run, released by the daemon itself.

// unverifiedGitStepProblems lists every git step of g — a commit-role node
// other than a pr-read or a comment — whose unknown outcome does not route
// to exactly one never_auto_approve hold, and returns how many steps it
// checked.
func unverifiedGitStepProblems(g *Graph) (problems []string, steps int) {
	byID := make(map[string]*Node, len(g.Nodes))
	for i := range g.Nodes {
		byID[g.Nodes[i].ID] = &g.Nodes[i]
	}
	for _, n := range g.Nodes {
		if n.Role != "commit" || n.Action == "pr-read" || n.Action == "comment" {
			continue
		}
		steps++
		var targets []string
		for _, e := range g.Edges {
			if e.From == n.ID && edgeOutcome(e) == OutcomeUnknown {
				targets = append(targets, e.To)
			}
		}
		if len(targets) != 1 {
			problems = append(problems, fmt.Sprintf("%s: %s has %d unknown edges %v, want exactly one, to a never_auto_approve hold", g.Name, n.ID, len(targets), targets))
			continue
		}
		if gate := byID[targets[0]]; gate == nil || gate.Type != NodeWaitHuman || !gate.NeverAutoApprove {
			problems = append(problems, fmt.Sprintf("%s: %s's unknown outcome routes to %s, which auto-approve can pass", g.Name, n.ID, targets[0]))
		}
	}
	return problems, steps
}

func TestUnverifiedGitStepsWaitForAPerson(t *testing.T) {
	for _, tc := range []struct {
		template string
		minSteps int
		want     string
	}{
		{"50-spec-to-pr", 4, "create-branch, sync, commit and push-pr"},
		{"55-defect-backlog-loop", 6, "to-main, sync, pr-sync, ship, pr-push and merge"},
		{EpicStoryLoopTemplate, 8, "to-main, adopt-branch, create-branch, sync, pr-sync, ship, pr-push and merge"},
	} {
		g := mustTemplate(t, tc.template)
		problems, steps := unverifiedGitStepProblems(g)
		for _, p := range problems {
			t.Error(p)
		}
		if steps < tc.minSteps {
			t.Errorf("%s: %d git steps checked, want at least %s", tc.template, steps, tc.want)
		}
	}
}

// Stripping a template's unknown edges must surface a problem per git step,
// or the check above could pass a template with none.
//
// muxcode:control
func TestUnverifiedGitStepProblemsCatchesMissingUnknownEdges(t *testing.T) {
	for _, name := range []string{"50-spec-to-pr", "55-defect-backlog-loop"} {
		g := mustTemplate(t, name)
		kept := g.Edges[:0:0]
		for _, e := range g.Edges {
			if edgeOutcome(e) != OutcomeUnknown {
				kept = append(kept, e)
			}
		}
		g.Edges = kept
		problems, steps := unverifiedGitStepProblems(g)
		if steps == 0 || len(problems) != steps {
			t.Errorf("%s with no unknown edges: %d problems over %d git steps, want one per step", name, len(problems), steps)
		}
	}
}

// 50's commit-unverified must go on to the phase's tracker stage and loop
// check, not back through stuck-gate's retry: after a commit that did land,
// a retry would skip tracker-phase-done and re-implement a committed phase.
func TestSpecToPRUnprovenCommitGoesOnToTrackerPhaseDone(t *testing.T) {
	g := mustTemplate(t, "50-spec-to-pr")
	var to []string
	for _, e := range g.Edges {
		if e.From == "commit-unverified" {
			to = append(to, e.To+"/"+edgeOutcome(e))
		}
	}
	if len(to) != 1 || to[0] != "tracker-phase-done/"+OutcomeSuccess {
		t.Errorf("commit-unverified's edges = %v, want only tracker-phase-done on success", to)
	}
	onlyReachedFrom(t, g, "commit-unverified", "commit", OutcomeUnknown)
}

// The defects a 55 run starts are bounded by one budget: the backlog cap on
// activated -> issue-started, which every started defect crosses exactly once
// and nothing resets (MUX-259 review). A cap on each return edge counted one
// budget per road, so alternating a proven and an unproven merge allowed
// twice the backlog.
func TestDefectLoopDefectBudgetIsOneSharedCap(t *testing.T) {
	g := mustTemplate(t, "55-defect-backlog-loop")
	onlyReachedFrom(t, g, "issue-started", "activated", OutcomeSuccess)
	var budget *Edge
	for i, e := range g.Edges {
		if e.From == "activated" && e.To == "issue-started" {
			budget = &g.Edges[i]
		}
	}
	if budget == nil || !budget.MaxIterationsFromBacklog {
		t.Fatalf("activated -> issue-started = %+v, want capped by the backlog", budget)
	}
	for _, e := range g.Edges {
		for _, ref := range e.ResetsIterations {
			for _, target := range g.resetTargets(ref) {
				if EdgeFireKey(target) == EdgeFireKey(*budget) {
					t.Errorf("%s->%s resets the defect budget", e.From, e.To)
				}
			}
		}
	}
}

// 55's unproven merge, approved, takes the next defect the way a proven one
// does, with every per-defect loop reset.
func TestDefectLoopUnprovenMergeStartsTheNextDefectAfresh(t *testing.T) {
	g := mustTemplate(t, "55-defect-backlog-loop")
	var merged, held *Edge
	for i, e := range g.Edges {
		switch {
		case e.From == "merge" && e.To == "select":
			merged = &g.Edges[i]
		case e.From == "merge-unverified" && e.To == "select":
			held = &g.Edges[i]
		}
	}
	if merged == nil || held == nil {
		t.Fatalf("merge -> select = %v, merge-unverified -> select = %v, want both", merged, held)
	}
	if !held.MaxIterationsFromBacklog || fmt.Sprint(held.ResetsIterations) != fmt.Sprint(merged.ResetsIterations) ||
		fmt.Sprint(held.ClearsOutputs) != fmt.Sprint(merged.ClearsOutputs) {
		t.Errorf("merge-unverified -> select = %+v, want merge -> select's cap, resets and cleared outputs %+v", *held, *merged)
	}
}
