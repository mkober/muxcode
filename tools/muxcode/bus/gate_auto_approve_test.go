package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// createAutoTestRun launches g as the user with gate auto-approval.
func createAutoTestRun(t *testing.T, g *Graph) *GraphRun {
	t.Helper()
	useTempBusDir(t)
	g.AutoApprovable = true
	run, err := CreateAutoApprovedGraphRun(runTestSession, g, g.Name, "test intent")
	if err != nil {
		t.Fatalf("CreateAutoApprovedGraphRun: %v", err)
	}
	return run
}

// The feature end to end: the daemon approves the gate on its own, records
// itself as the approver, releases the commit node, and the commit backstop
// (checkGraphGatedDispatch) accepts that node's dispatch on the daemon's
// approval. Negative control: the same graph launched without the flag leaves
// the gate shut.
func TestAutoApprovedRunReleasesGate(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")

	run := createAutoTestRun(t, actorGateGraph())
	armGate(t, run.ID)
	if by := gateApprover(t, run.ID, "gate"); by != ActorAutoApprove {
		t.Fatalf("approved_by = %q, want %s", by, ActorAutoApprove)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeDone {
		t.Errorf("gate state %q, want done — the daemon's approval must release it", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "c"); s != GraphNodeRunning {
		t.Errorf("commit node state %q, want running", s)
	}
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deny := CheckCommitAuthorityForMessage(runTestSession, graphSendMessage(runTestSession, run, g.node("c"))); deny != "" {
		t.Errorf("commit backstop refused the auto-approved dispatch: %s", deny)
	}

	plain := createTestRun(t, actorGateGraph())
	armGate(t, plain.ID)
	assertNoApproval(t, plain.ID, "gate")
}

// Only the user may give the up-front consent, only for a graph that allows
// it, and only while the user holds the gate authority. Negative control: the
// user launching an auto_approvable graph with the default authority succeeds.
func TestAutoApproveLaunchRefusals(t *testing.T) {
	pinCompiledAuthorities(t)
	useTempBusDir(t)

	pinActor(t, "edit")
	g := actorGateGraph()
	g.AutoApprovable = true
	if _, err := CreateAutoApprovedGraphRun(runTestSession, g, g.Name, ""); err == nil || !strings.Contains(err.Error(), "edit") {
		t.Errorf("an agent launched an auto-approved run (err %v)", err)
	}

	pinActor(t, "")
	if _, err := CreateAutoApprovedGraphRun(runTestSession, actorGateGraph(), "t", ""); err == nil || !strings.Contains(err.Error(), "auto_approvable") {
		t.Errorf("a graph without auto_approvable launched auto-approved (err %v)", err)
	}

	pinGateAuthorityConfig(t, "")
	if _, err := CreateAutoApprovedGraphRun(runTestSession, g, g.Name, ""); err == nil {
		t.Error("auto-approval launched while the gate authority admits nobody")
	}

	pinCompiledAuthorities(t)
	if _, err := CreateAutoApprovedGraphRun(runTestSession, g, g.Name, ""); err != nil {
		t.Errorf("the user's auto-approved launch was refused: %v", err)
	}
}

// The consent is re-decided at each release, against exactly what the user
// launched: a run flipped to auto_approve without its grant row, a run whose
// frozen graph or intent changed after launch, and a run whose gate authority
// was narrowed mid-run all get no daemon approval. Negative control:
// TestAutoApprovedRunReleasesGate.
func TestAutoApproveRefusedWithoutStandingConsent(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")

	forged := createTestRun(t, actorGateGraph())
	forged.AutoApprove = true
	if err := atomicWriteJSON(graphRunPath(runTestSession, forged.ID), forged); err != nil {
		t.Fatal(err)
	}
	armGate(t, forged.ID)
	assertNoApproval(t, forged.ID, "gate")

	swapped := createAutoTestRun(t, actorGateGraph())
	g := actorGateGraph()
	g.AutoApprovable = true
	g.Nodes[2].Message = "ship something else"
	if err := atomicWriteJSON(graphDefPath(runTestSession, swapped.ID), g); err != nil {
		t.Fatal(err)
	}
	armGate(t, swapped.ID)
	assertNoApproval(t, swapped.ID, "gate")

	retargeted := createAutoTestRun(t, actorGateGraph())
	retargeted.Intent = "another intent"
	if err := atomicWriteJSON(graphRunPath(runTestSession, retargeted.ID), retargeted); err != nil {
		t.Fatal(err)
	}
	armGate(t, retargeted.ID)
	assertNoApproval(t, retargeted.ID, "gate")

	narrowed := createAutoTestRun(t, actorGateGraph())
	pinGateAuthorityConfig(t, "")
	armGate(t, narrowed.ID)
	assertNoApproval(t, narrowed.ID, "gate")
}

// The commit and tracker backstop judges a daemon approval against the graph
// snapshot it matched the dispatch to, not a second read of graph.json: a
// snapshot that differs from the audited graph is refused even while the file
// on disk still matches. Negative control: the audited bytes authorize.
func TestAutoApprovalJudgedAgainstDispatchSnapshot(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	run := createAutoTestRun(t, actorGateGraph())
	armGate(t, run.ID)

	audited, err := os.ReadFile(graphDefPath(runTestSession, run.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !graphGateApprovalAuthorizes(runTestSession, run, "gate", audited) {
		t.Fatal("the daemon's approval was refused against the audited graph")
	}

	g := actorGateGraph()
	g.AutoApprovable = true
	g.Nodes[2].Message = "ship something else"
	swapped, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	if graphGateApprovalAuthorizes(runTestSession, run, "gate", swapped) {
		t.Error("a dispatch snapshot that differs from the audited graph was authorized")
	}
}

// An auto-approved run's metadata and graph copied into a plain run do not
// carry its grant or approvals across: ReadGraphRun refuses a run.json naming
// another run, so the commit backstop refuses the dispatch. Negative control:
// the same dispatch under the auto-approved run's own id is authorized.
func TestAutoApprovalNotBorrowedByAnotherRun(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	auto := createAutoTestRun(t, actorGateGraph())
	plain, err := CreateGraphRun(runTestSession, actorGateGraph(), "t", "test intent")
	if err != nil {
		t.Fatal(err)
	}
	armGate(t, auto.ID)
	for _, path := range []func(string, string) string{graphRunPath, graphDefPath} {
		data, err := os.ReadFile(path(runTestSession, auto.ID))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path(runTestSession, plain.ID), data, 0644); err != nil {
			t.Fatal(err)
		}
	}

	g, err := ReadGraphRunGraph(runTestSession, auto.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := graphSendMessage(runTestSession, auto, g.node("c"))
	if deny := CheckCommitAuthorityForMessage(runTestSession, m); deny != "" {
		t.Fatalf("the auto-approved run's own dispatch was refused: %s", deny)
	}
	if _, err := ReadGraphRun(runTestSession, plain.ID); err == nil {
		t.Error("ReadGraphRun accepted a run.json naming another run")
	}
	m.GraphRun = plain.ID
	if deny := CheckCommitAuthorityForMessage(runTestSession, m); deny == "" {
		t.Error("a plain run borrowed another run's auto-approval for its commit")
	}
}

// A launch whose grant row cannot be recorded fails whole and leaves no run
// behind, rather than starting a run that silently waits on its gates.
func TestAutoApproveLaunchFailsWithoutAuditRow(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	useTempBusDir(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", filepath.Join(blocker, "logs"))

	g := actorGateGraph()
	g.AutoApprovable = true
	if _, err := CreateAutoApprovedGraphRun(runTestSession, g, g.Name, ""); err == nil {
		t.Fatal("an auto-approved run started with no recorded grant")
	}
	if runs := ScanInFlightGraphRuns(runTestSession); len(runs) != 0 {
		t.Errorf("a failed auto-approved launch left %d run(s) behind", len(runs))
	}
}

// A forged daemon approval on a run the user never auto-approved is refused,
// even with its audit row: the approver alone proves nothing.
func TestForgedAutoApprovalRefused(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	run := createTestRun(t, actorGateGraph())
	armGate(t, run.ID)
	forgeAuditedApproval(t, run.ID, "gate", ActorAutoApprove)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeWaiting {
		t.Errorf("gate state %q, want waiting — a forged auto-approval opened a gate", s)
	}
}

// No process may approve as the daemon, whatever the configured list says.
func TestApproveGraphGateRefusesAutoApproveIdentity(t *testing.T) {
	pinCompiledAuthorities(t)
	pinGateAuthorityConfig(t, "user,"+ActorAutoApprove)
	if deny := CheckGateApprovalAuthority(ActorAutoApprove, nil); deny == "" {
		t.Error("the auto-approve identity passed the gate authority check")
	}
	pinActor(t, "")
	run := createTestRun(t, actorGateGraph())
	pinActor(t, ActorAutoApprove)
	if err := ApproveGraphGate(runTestSession, run.ID, "gate"); err == nil {
		t.Error("a process naming itself auto-approve approved a gate")
	}
	assertNoApproval(t, run.ID, "gate")
}

// A never_auto_approve gate waits on a person even on an auto-approved run,
// and a daemon approval forged onto it — audit row and all — is refused where
// it is consumed, not only where it would have been written.
func TestNeverAutoApproveGateWaits(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	g := actorGateGraph()
	g.Nodes[1].NeverAutoApprove = true
	run := createAutoTestRun(t, g)
	armGate(t, run.ID)
	assertNoApproval(t, run.ID, "gate")

	forgeAuditedApproval(t, run.ID, "gate", ActorAutoApprove)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeWaiting {
		t.Errorf("gate state %q, want waiting — a forged daemon approval opened a never_auto_approve gate", s)
	}
}

// An unverified hold on an auto-approved run is released by the daemon, and
// stays held on a plain run.
func TestAutoApprovedRunReleasesUnverifiedHold(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	for _, tc := range []struct {
		auto bool
		want string
	}{{true, GraphNodeRunning}, {false, GraphNodePending}} {
		var run *GraphRun
		if tc.auto {
			run = createAutoTestRun(t, linearGraph())
		} else {
			run = createTestRun(t, linearGraph())
		}
		step(t, runTestSession, run.ID)
		completeSendNode(t, runTestSession, run.ID, "a", "")
		step(t, runTestSession, run.ID)
		step(t, runTestSession, run.ID)
		if s := nodeState(t, runTestSession, run.ID, "b"); s != tc.want {
			t.Errorf("auto=%v: b state %q, want %s", tc.auto, s, tc.want)
		}
	}
}

// The shipped decision: the defect loop may run unattended, and its gates that
// mean "I resolved this by hand" still wait on a person — as do its decision
// gates and fix-stuck-gate (MUX-267): auto-approval cannot answer for the user
// or unblock a fix only a person can.
func TestDefectLoopAutoApproval(t *testing.T) {
	g, _, err := ResolveGraphTemplate("55-defect-backlog-loop")
	if err != nil {
		t.Fatal(err)
	}
	if !g.AutoApprovable {
		t.Error("55-defect-backlog-loop must be auto_approvable")
	}
	for _, n := range g.Nodes {
		if n.Type != NodeWaitHuman {
			continue
		}
		manual := strings.HasSuffix(n.ID, "sync-conflict") || n.ID == "ship-stuck-gate" ||
			n.ID == "to-main-unverified" || n.ID == "pr-push-unverified" || n.ID == "merge-unverified" ||
			n.AnswersFor != "" || n.ID == "fix-stuck-gate"
		if n.NeverAutoApprove != manual {
			t.Errorf("gate %q never_auto_approve = %v, want %v", n.ID, n.NeverAutoApprove, manual)
		}
	}
}
