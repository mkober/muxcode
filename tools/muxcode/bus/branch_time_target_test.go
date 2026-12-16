package bus

import (
	"strings"
	"testing"
)

const shipSpec = "docs/requirements/drafts/MUX-251-measured-branch-time.md"

// loopRun freezes a one-node graph named template as a run in
// runTestSession, in state, with spec as the active spec when non-empty.
func loopRun(t *testing.T, template, state, spec string) *GraphRun {
	t.Helper()
	run := createTestRun(t, &Graph{Name: template, Start: "a",
		Nodes: []Node{{ID: "a", Type: NodeSend, Role: "plan", Action: "update-docs", Message: "a"}}})
	if state != GraphRunRunning {
		if err := UpdateGraphRunState(runTestSession, run.ID, state); err != nil {
			t.Fatal(err)
		}
	}
	if spec != "" {
		if err := WriteActiveSpec(runTestSession, spec); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

// MUX-251 Decision 7: on main, time accrues to the active spec's ship branch
// only while a 55-defect-backlog-loop or 57-epic-story-loop run is running
// (MUX-258); with no spec, a finished run, or another template's run, it
// accrues nowhere, as before. A tracked branch — an adopted story branch
// included — is always its own row.
func TestBranchTimeTarget(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	const ship = "MUX-251-measured-branch-time"
	for _, tc := range []struct {
		name, template, state, spec, branch, want string
	}{
		{"live 55 run with an active spec", DefectLoopTemplate, GraphRunRunning, shipSpec, "main", ship},
		{"live 55 run, no active spec", DefectLoopTemplate, GraphRunRunning, "", "main", ""},
		{"failed 55 run", DefectLoopTemplate, GraphRunFailed, shipSpec, "main", ""},
		{"canceled 55 run", DefectLoopTemplate, GraphRunCanceled, shipSpec, "main", ""},
		{"another template's run on main", "50-spec-to-pr", GraphRunRunning, shipSpec, "main", ""},
		{"tracked branch during a live 55 run", DefectLoopTemplate, GraphRunRunning, shipSpec, "MUX-9-other", "MUX-9-other"},
		{"detached HEAD during a live 55 run", DefectLoopTemplate, GraphRunRunning, shipSpec, "", ""},
		{"live 57 run with an active spec", EpicStoryLoopTemplate, GraphRunRunning, shipSpec, "main", ship},
		{"completed 57 run", EpicStoryLoopTemplate, GraphRunComplete, shipSpec, "main", ""},
		{"failed 57 run", EpicStoryLoopTemplate, GraphRunFailed, shipSpec, "main", ""},
		{"adopted story branch during a live 57 run", EpicStoryLoopTemplate, GraphRunRunning, shipSpec, "PBP1-5367-web-app-foundation", "PBP1-5367-web-app-foundation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loopRun(t, tc.template, tc.state, tc.spec)
			if got := BranchTimeTarget(runTestSession, tc.branch); got != tc.want {
				t.Errorf("BranchTimeTarget(%q) = %q, want %q", tc.branch, got, tc.want)
			}
		})
	}
}

// branch-time show names the running loop's template, so time accruing on main
// is attributed to the loop that is actually running.
func TestLoopShipBranchNamesItsTemplate(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	for _, template := range []string{DefectLoopTemplate, EpicStoryLoopTemplate} {
		run := loopRun(t, template, GraphRunRunning, shipSpec)
		ship, runID, got := LoopShipBranch(runTestSession)
		if ship != "MUX-251-measured-branch-time" || runID != run.ID || got != template {
			t.Errorf("%s: LoopShipBranch = %q, %q, %q", template, ship, runID, got)
		}
	}
}

// The 55 loop's verify-spec and close-spec on main name the ship branch
// through the shared instruction; with the run failed they name nothing.
func TestBranchTimeInstruction_MainDuringDefectLoop(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	run := loopRun(t, DefectLoopTemplate, GraphRunRunning, shipSpec)
	repo := branchRepo(t, "main")
	if got := BranchTimeInstruction(runTestSession, repo); !strings.Contains(got, "record active time for branch MUX-251-measured-branch-time") {
		t.Errorf("on main during a live 55 run: %q", got)
	}
	if err := UpdateGraphRunState(runTestSession, run.ID, GraphRunFailed); err != nil {
		t.Fatal(err)
	}
	if got := BranchTimeInstruction(runTestSession, repo); got != "" {
		t.Errorf("on main after the 55 run failed: %q", got)
	}
}
