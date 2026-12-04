package bus

import (
	"path/filepath"
	"strings"
)

// DefectLoopTemplate is the graph that works each backlog defect on main and
// creates the defect's branch only at ship.
const DefectLoopTemplate = "55-defect-backlog-loop"

// BranchTimeTarget answers which ledger row a session's active time on branch
// accrues to (MUX-251 Decision 7). A tracked branch is its own row. On an
// ignored branch (main/master) the row is DefectLoopShipBranch while a
// DefectLoopTemplate run holds an active spec, else "" — time accrues nowhere,
// as before. Without this the 55 loop's implementation time, all of it spent
// on main, was never measured.
func BranchTimeTarget(session, branch string) string {
	if !BranchTimeIgnored(branch) {
		return branch
	}
	if branch == "" {
		return ""
	}
	ship, _ := DefectLoopShipBranch(session)
	return ship
}

// DefectLoopShipBranch is the branch a running DefectLoopTemplate run will
// ship the active spec on — the spec's filename without .md, its <id>-<slug>,
// as the loop's ship node names it — and that run's id. Both are "" when no
// such run is running or no spec is active. A failed, canceled or completed
// run stops the accrual; a run parked on a gate is still running.
func DefectLoopShipBranch(session string) (branch, runID string) {
	spec := strings.TrimSpace(ReadActiveSpec(session))
	if spec == "" {
		return "", ""
	}
	runs, err := ListGraphRuns(session)
	if err != nil {
		return "", ""
	}
	for _, r := range runs {
		if r.Template == DefectLoopTemplate && r.State == GraphRunRunning {
			runID = r.ID
		}
	}
	if runID == "" {
		return "", ""
	}
	ship := strings.TrimSuffix(filepath.Base(spec), ".md")
	if BranchTimeIgnored(ship) {
		return "", ""
	}
	return ship, runID
}
