package bus

import (
	"path/filepath"
	"slices"
	"strings"
)

// DefectLoopTemplate is the graph that works each backlog defect on main and
// creates the defect's branch only at ship.
const DefectLoopTemplate = "55-defect-backlog-loop"

// EpicStoryLoopTemplate is the graph that works each story of an epic on main
// — or on the story's adopted branch — and creates a new story's branch only
// at ship (MUX-258).
const EpicStoryLoopTemplate = "57-epic-story-loop"

// mainLoopTemplates are the loops that implement on main and branch at ship.
var mainLoopTemplates = []string{DefectLoopTemplate, EpicStoryLoopTemplate}

// BranchTimeTarget answers which ledger row a session's active time on branch
// accrues to (MUX-251 Decision 7). A tracked branch is its own row — an
// adopted story branch included. On an ignored branch (main/master) the row is
// LoopShipBranch while a main-working loop holds an active spec, else "" —
// time accrues nowhere, as before. Without this a loop's implementation time,
// all of it spent on main, was never measured.
func BranchTimeTarget(session, branch string) string {
	if !BranchTimeIgnored(branch) {
		return branch
	}
	if branch == "" {
		return ""
	}
	ship, _, _ := LoopShipBranch(session)
	return ship
}

// LoopShipBranch is the branch a running main-working loop will ship the
// active spec on — the spec's filename without .md, as the loop's ship node
// names it — with that run's id and template. All are "" when no such run is
// running or no spec is active. A failed, canceled or completed run stops the
// accrual; a run parked on a gate is still running.
func LoopShipBranch(session string) (branch, runID, template string) {
	spec := strings.TrimSpace(ReadActiveSpec(session))
	if spec == "" {
		return "", "", ""
	}
	runs, err := ListGraphRuns(session)
	if err != nil {
		return "", "", ""
	}
	for _, r := range runs {
		if slices.Contains(mainLoopTemplates, r.Template) && r.State == GraphRunRunning {
			runID, template = r.ID, r.Template
		}
	}
	if runID == "" {
		return "", "", ""
	}
	ship := strings.TrimSuffix(filepath.Base(spec), ".md")
	if BranchTimeIgnored(ship) {
		return "", "", ""
	}
	return ship, runID, template
}
