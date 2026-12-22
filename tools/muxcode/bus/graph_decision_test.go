package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseSpawnVerdictReadsTheDecisionLine pins decision D1: the token counts
// only as a line of its own, so the instruction quoting it, a negation, or prose
// mentioning it is not a question; a reply with both verdicts is a contradiction.
func TestParseSpawnVerdictReadsTheDecisionLine(t *testing.T) {
	cases := []struct {
		name, reply, want string
		found, conflict   bool
	}{
		{"asks", "Should the cap be 5 or 10?\nNEEDS-DECISION", OutcomeNeedsDecision, true, false},
		{"asks, indented", "Which road?\n  NEEDS-DECISION  \n", OutcomeNeedsDecision, true, false},
		{"mentioned in prose", "I did not need to answer NEEDS-DECISION here. EXIT=0", OutcomeSuccess, true, false},
		{"negated on the line", "no NEEDS-DECISION\nEXIT=0", OutcomeSuccess, true, false},
		{"both verdicts", "Which?\nNEEDS-DECISION\nEXIT=0", OutcomeUnknown, true, true},
		{"neither", "All done.", "", false, false},
		{"could not", "blocked. EXIT=1", OutcomeFailure, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, found, conflict := parseSpawnVerdict(tc.reply)
			if got != tc.want || found != tc.found || (conflict != "") != tc.conflict {
				t.Errorf("parseSpawnVerdict(%q) = (%q, %v, %q), want (%q, %v, conflict=%v)",
					tc.reply, got, found, conflict, tc.want, tc.found, tc.conflict)
			}
		})
	}
}

// TestParseSpawnVerdictExitZeroStillSucceeds is the control for the token: a
// worker that did the work and says so is recorded success, exactly as before.
//
// muxcode:control
func TestParseSpawnVerdictExitZeroStillSucceeds(t *testing.T) {
	if got, found, _ := parseSpawnVerdict("Phase 3 implemented and verified.\nEXIT=0"); got != OutcomeSuccess || !found {
		t.Fatalf("EXIT=0 reply = (%q, %v), want success", got, found)
	}
}

// TestWorseOutcomePrecedence pins the group fold: failure > needs-decision >
// unknown > success, and nothing unrecognised passes as success.
func TestWorseOutcomePrecedence(t *testing.T) {
	cases := []struct{ a, b, want string }{
		{OutcomeSuccess, OutcomeSuccess, OutcomeSuccess},
		{OutcomeSuccess, OutcomeUnknown, OutcomeUnknown},
		{OutcomeUnknown, OutcomeNeedsDecision, OutcomeNeedsDecision},
		{OutcomeNeedsDecision, OutcomeFailure, OutcomeFailure},
		{OutcomeFailure, OutcomeSuccess, OutcomeFailure},
		{OutcomeSuccess, "made-up", OutcomeUnknown},
	}
	for _, tc := range cases {
		if got := worseOutcome(tc.a, tc.b); got != tc.want {
			t.Errorf("worseOutcome(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
		if got := worseOutcome(tc.b, tc.a); got != tc.want {
			t.Errorf("worseOutcome(%q, %q) = %q, want %q (order must not matter)", tc.b, tc.a, got, tc.want)
		}
	}
}

// replyTwice answers a worker's seed with two replies in turn, as the double
// reply of MUX-267 instance 2 did.
func replyTwice(t *testing.T, first, second string) string {
	t.Helper()
	useTempBusDir(t)
	fakeLiveSpawns(t)
	id, err := graphSpawnFn(runTestSession, "edit", "implement", graphSender, "run1", "implement", "")
	if err != nil {
		t.Fatal(err)
	}
	answerSpawnWith(t, runTestSession, id, first)
	answerSpawnWith(t, runTestSession, id, second)
	return id
}

// TestSpawnGroupOutcomeFirstVerdictStands pins Phase 4: the bus overwrites a
// seed's ResponseID per reply, so the old reading took the last reply and a
// worker could reverse its own recorded verdict by answering again. Both orders
// are checked, so neither reply wins merely by position.
func TestSpawnGroupOutcomeFirstVerdictStands(t *testing.T) {
	cases := []struct{ name, first, second, want string }{
		{"agreeing repeat", "done. EXIT=0", "still done. EXIT=0", OutcomeSuccess},
		{"success then failure", "done. EXIT=0", "actually not. EXIT=1", OutcomeUnknown},
		{"failure then success", "blocked. EXIT=1", "fixed it. EXIT=0", OutcomeUnknown},
		{"question then done", "Which?\nNEEDS-DECISION", "done. EXIT=0", OutcomeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := replyTwice(t, tc.first, tc.second)
			outcome, done := spawnGroupOutcome(runTestSession, id)
			if !done || outcome != tc.want {
				t.Fatalf("outcome = (%q, %v), want %q", outcome, done, tc.want)
			}
			e, _ := GetSpawnEntry(runTestSession, id)
			if payload := spawnReplyPayload(runTestSession, e.SeedMsgID); !strings.HasPrefix(payload, tc.first) || !strings.Contains(payload, tc.second) {
				t.Errorf("reply payload must lead with the first reply and keep the later one: %q", payload)
			}
		})
	}
}

// TestLastReplyReadingChangesTheOutcome is Phase 4's negative control: the
// reading the rule replaced — the seed's ResponseID, which the bus overwrites
// per reply — turns the Phase 1 double reply (a question, then "done") into
// success, the very outcome that closed instance 2's node. The first-verdict
// rule is therefore what holds it, not the fixture.
//
// muxcode:control
func TestLastReplyReadingChangesTheOutcome(t *testing.T) {
	id := replyTwice(t, "Which?\nNEEDS-DECISION", "done. EXIT=0")
	e, _ := GetSpawnEntry(runTestSession, id)
	ds, err := ReadDeliveryStatus(runTestSession, e.SeedMsgID)
	if err != nil {
		t.Fatal(err)
	}
	last, found := FindMessageByID(runTestSession, ds.ResponseID)
	if !found {
		t.Fatal("the seed's ResponseID names no reply")
	}
	removed, _ := replyVerdict(last)
	kept, _ := spawnGroupOutcome(runTestSession, id)
	if removed != OutcomeSuccess || kept == removed {
		t.Fatalf("without the rule the outcome is %q, with it %q — want success changed to something else", removed, kept)
	}
}

// TestReviewFindingsOutcomeDocsOnly pins decision D5. A review whose blocking
// findings are all docs-only routes to plan; any code finding still goes to
// fix, and the three-count line of before keeps its meaning.
func TestReviewFindingsOutcomeDocsOnly(t *testing.T) {
	cases := []struct{ line, want string }{
		{"0 must-fix, 0 should-fix, 2 nits, 0 docs-only", OutcomeSuccess},
		{"1 must-fix, 1 should-fix, 0 nits, 2 docs-only", OutcomeDocsOnly},
		{"1 must-fix, 0 should-fix, 0 nits", OutcomeFailure},
	}
	for _, tc := range cases {
		if got, ok := reviewFindingsOutcome(tc.line + "\n\nfindings…"); !ok || got != tc.want {
			t.Errorf("reviewFindingsOutcome(%q) = (%q, %v), want %q", tc.line, got, ok, tc.want)
		}
	}
}

// TestReviewFindingsOutcomeCodeFindingStillFixes is the control: one code
// must-fix beside docs-only ones still goes to the fix worker.
//
// muxcode:control
func TestReviewFindingsOutcomeCodeFindingStillFixes(t *testing.T) {
	if got, _ := reviewFindingsOutcome("2 must-fix, 0 should-fix, 0 nits, 1 docs-only"); got != OutcomeFailure {
		t.Fatalf("a code must-fix beside a docs-only one = %q, want failure", got)
	}
}

// TestRoutableReviewOutcome keeps docs-only routable on graphs that predate it.
func TestRoutableReviewOutcome(t *testing.T) {
	g := &Graph{Edges: []Edge{{From: "review", To: "fix", Outcome: OutcomeFailure}}}
	if got := routableReviewOutcome(g, "review", OutcomeDocsOnly); got != OutcomeFailure {
		t.Errorf("no docs-only edge: %q, want failure", got)
	}
	g.Edges = append(g.Edges, Edge{From: "review", To: "docs-fix", Outcome: OutcomeDocsOnly})
	if got := routableReviewOutcome(g, "review", OutcomeDocsOnly); got != OutcomeDocsOnly {
		t.Errorf("with a docs-only edge: %q, want docs-only", got)
	}
}

// decisionGraph is a spawn node with a decision gate answering for it, the plan
// node recording the answer, and a successor.
func decisionGraph() *Graph {
	return &Graph{
		Name:  "decision",
		Start: "w",
		Nodes: []Node{
			{ID: "w", Type: NodeSpawn, Role: "edit", Message: "implement"},
			{ID: "gate", Type: NodeWaitHuman, NeverAutoApprove: true, AnswersFor: "w", Message: "Question."},
			{ID: "rec", Type: NodeSend, Role: "plan", Action: "record-decision", Message: "record ${output:gate}", UncommittedOK: "test graph"},
			{ID: "after", Type: NodeSend, Role: "build", Action: "build", Message: "go"},
		},
		Edges: []Edge{
			{From: "w", To: "after"},
			{From: "w", To: "gate", Outcome: OutcomeNeedsDecision, MaxIterations: 5},
			{From: "gate", To: "rec"},
			{From: "rec", To: "w"},
		},
	}
}

// TestValidateDecisionGate pins what the executor relies on in a decision gate.
func TestValidateDecisionGate(t *testing.T) {
	if v := decisionGraph().Validate(); !v.OK() {
		t.Fatalf("the decision graph must validate: %v", v.Errors)
	}
	cases := []struct {
		name   string
		mutate func(g *Graph)
		want   string
	}{
		{"auto-approvable", func(g *Graph) { g.Nodes[1].NeverAutoApprove = false }, "never_auto_approve"},
		{"asker not spawn", func(g *Graph) { g.Nodes[1].AnswersFor = "after" }, "not a spawn node"},
		{"not a gate", func(g *Graph) { g.Nodes[3].AnswersFor = "w" }, "only a wait_human gate"},
		{"no needs-decision edge", func(g *Graph) { g.Edges[1].Outcome = OutcomeFailure }, "no edge routes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := decisionGraph()
			tc.mutate(g)
			v := g.Validate()
			if v.OK() || !strings.Contains(strings.Join(v.Errors, "\n"), tc.want) {
				t.Fatalf("want an error naming %q, got %v", tc.want, v.Errors)
			}
		})
	}
}

// workerTask returns the latest spawn-task request sent to a run's worker.
func latestSeedPayload(t *testing.T) string {
	t.Helper()
	msgs, err := readMessages(LogPath(runTestSession))
	if err != nil {
		t.Fatal(err)
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Type == "request" && msgs[i].Action == "spawn-task" {
			return msgs[i].Payload
		}
	}
	t.Fatal("no spawn-task seed on the bus")
	return ""
}

// TestExecDecisionGateRoundTrip drives Phase 2 end to end in the executor: the
// question parks the run at the gate, an approval without an answer is refused,
// the answer reaches the recording node, and the worker is dispatched again
// with the answer in its task.
func TestExecDecisionGateRoundTrip(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, decisionGraph())
	fakeLiveSpawns(t)

	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "Should retries cap at 3 or 5?\nNEEDS-DECISION")
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)

	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeWaiting {
		t.Fatalf("gate %q, want waiting — a question must park the run at its gate", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "after"); s != GraphNodePending {
		t.Fatalf("after %q, want pending — a question is not success", s)
	}
	if p, _ := readPendingMarker(runTestSession, run.ID, "gate"); !p.AnswerRequired || !strings.Contains(p.Message, "cap at 3 or 5") {
		t.Fatalf("the gate must show the question and require an answer: %+v", p)
	}

	if err := ApproveGraphGate(runTestSession, run.ID, "gate"); !errors.Is(err, ErrAnswerRequired) {
		t.Fatalf("approving without an answer = %v, want ErrAnswerRequired", err)
	}
	if err := ApproveGraphGateWith(runTestSession, run.ID, "gate", GateApproval{Answer: "cap at 5"}); err != nil {
		t.Fatalf("answering: %v", err)
	}
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)

	rec, _ := ReadNodeStatus(runTestSession, run.ID, "rec")
	if rec.State != GraphNodeRunning {
		t.Fatalf("rec %q, want running", rec.State)
	}
	if m, ok := FindMessageByID(runTestSession, rec.TaskID); !ok || !strings.Contains(m.Payload, "cap at 5") || !strings.Contains(m.Payload, "cap at 3 or 5") {
		t.Fatalf("the recording node must carry the question and the answer: %q", m.Payload)
	}

	completeSendNodeSentinel(t, runTestSession, run.ID, "rec", "recorded under ### Decisions. EXIT=0")
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)

	if s := nodeState(t, runTestSession, run.ID, "w"); s != GraphNodeRunning {
		t.Fatalf("w %q, want running — the answer dispatches the asker again", s)
	}
	if payload := latestSeedPayload(t); !strings.Contains(payload, "THE USER ANSWERED") || !strings.Contains(payload, "cap at 5") {
		t.Fatalf("the re-dispatched task must carry the answer: %q", payload)
	}
	if _, ok := pendingDecisionAnswer(runTestSession, run.ID, "w"); ok {
		t.Error("the answer must be consumed by the dispatch that carried it")
	}
}

// questionGraph is a spawn node with no decision route at all.
func questionGraph() *Graph {
	return &Graph{
		Name:  "nodecision",
		Start: "w",
		Nodes: []Node{
			{ID: "w", Type: NodeSpawn, Role: "edit", Message: "implement"},
			{ID: "after", Type: NodeSend, Role: "build", Action: "build", Message: "go"},
		},
		Edges: []Edge{{From: "w", To: "after"}},
	}
}

// TestExecNeedsDecisionWithNoEdgeParks pins the defect itself: with no route for
// the question, the old executor held it as unknown and an approval took the
// success edge, past the question. Now it parks on a decision hold whose only
// release is an answer, and the answer re-dispatches the node.
func TestExecNeedsDecisionWithNoEdgeParks(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, questionGraph())
	fakeLiveSpawns(t)

	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "Keep the old flag or drop it?\nNEEDS-DECISION")
	step(t, runTestSession, run.ID)

	if holds := ListDecisionHolds(runTestSession, run.ID); len(holds) != 1 || holds[0].NodeID != "w" {
		t.Fatalf("decision holds = %+v, want w", holds)
	}
	if err := ApproveGraphGate(runTestSession, run.ID, "w"); !errors.Is(err, ErrAnswerRequired) {
		t.Fatalf("plain approval = %v, want ErrAnswerRequired", err)
	}
	if err := ApproveGraphGateWith(runTestSession, run.ID, "w", GateApproval{Answer: "drop it"}); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)

	if s := nodeState(t, runTestSession, run.ID, "after"); s != GraphNodePending {
		t.Fatalf("after %q, want pending — an answer never takes the success edge", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "w"); s != GraphNodeRunning {
		t.Fatalf("w %q, want running with the answer", s)
	}
	if payload := latestSeedPayload(t); !strings.Contains(payload, "drop it") {
		t.Fatalf("the re-dispatched task must carry the answer: %q", payload)
	}
}

// TestExecSpawnExitZeroStillAdvances is the executor control: a worker that did
// the work goes on down the success edge, untouched by the decision road.
//
// muxcode:control
func TestExecSpawnExitZeroStillAdvances(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, questionGraph())
	fakeLiveSpawns(t)

	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "implemented. EXIT=0")
	step(t, runTestSession, run.ID)

	if s := nodeState(t, runTestSession, run.ID, "after"); s != GraphNodeRunning {
		t.Fatalf("after %q, want running", s)
	}
	if holds := ListPersonHolds(runTestSession, run.ID); len(holds) != 0 {
		t.Fatalf("no hold expected: %+v", holds)
	}
}

// TestExecUnverifiedHoldRedo pins decision D3: --redo sends a held worker back to
// work instead of accepting it, and the hold's prompt quotes what it said.
func TestExecUnverifiedHoldRedo(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, questionGraph())
	fakeLiveSpawns(t)

	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "I stopped: the spec and the code disagree on the cap.")
	step(t, runTestSession, run.ID)

	holds := ListUnverifiedHolds(runTestSession, run.ID)
	if len(holds) != 1 || !strings.Contains(holds[0].Message, "disagree on the cap") || !strings.Contains(holds[0].Message, "--redo") {
		t.Fatalf("the hold must quote the worker and offer --redo: %+v", holds)
	}
	if err := ApproveGraphGateWith(runTestSession, run.ID, "w", GateApproval{Redo: true, Answer: "the spec is right"}); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)

	if s := nodeState(t, runTestSession, run.ID, "after"); s != GraphNodePending {
		t.Fatalf("after %q, want pending — --redo must not accept the work", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "w"); s != GraphNodeRunning {
		t.Fatalf("w %q, want running again", s)
	}
	if payload := latestSeedPayload(t); !strings.Contains(payload, "the spec is right") {
		t.Fatalf("a --redo answer must reach the worker: %q", payload)
	}
}

// TestApproveRefusesMisplacedChoices keeps each choice to the hold it belongs
// to, so an answer is never silently dropped and --redo never accepts instead.
func TestApproveRefusesMisplacedChoices(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, linearGraph())
	step(t, runTestSession, run.ID)
	completeSendNode(t, runTestSession, run.ID, "a", OutcomeSuccess)

	if err := ApproveGraphGateWith(runTestSession, run.ID, "a", GateApproval{Redo: true}); err == nil {
		t.Error("--redo on a node not held unverified must be refused")
	}
	if err := ApproveGraphGateWith(runTestSession, run.ID, "a", GateApproval{Answer: "x"}); err == nil {
		t.Error("--answer where nothing asks must be refused")
	}
}

// TestExecLateContradictingReplyParksTheRun pins Phase 4's late reply: once a
// verdict is recorded the run may have acted on it, so a contradiction parks
// dispatch until a person confirms the first verdict stands.
func TestExecLateContradictingReplyParksTheRun(t *testing.T) {
	for _, tc := range []struct {
		name, late string
		parks      bool
	}{
		{"contradicting", "wait, it failed. EXIT=1", true},
		{"agreeing", "confirming. EXIT=0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinActor(t, "")
			g := questionGraph()
			g.Nodes = append(g.Nodes, Node{ID: "last", Type: NodeSend, Role: "test", Action: "test", Message: "go"})
			g.Edges = append(g.Edges, Edge{From: "after", To: "last"})
			run := createTestRun(t, g)
			fakeLiveSpawns(t)

			step(t, runTestSession, run.ID)
			st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
			answerSpawnWith(t, runTestSession, st.TaskID, "done. EXIT=0")
			step(t, runTestSession, run.ID)
			answerSpawnWith(t, runTestSession, st.TaskID, tc.late)

			completeSendNode(t, runTestSession, run.ID, "after", OutcomeSuccess)
			step(t, runTestSession, run.ID)

			parked := len(ListVerdictConflictHolds(runTestSession, run.ID)) == 1
			last := nodeState(t, runTestSession, run.ID, "last")
			if parked != tc.parks || (last == GraphNodeRunning) == tc.parks {
				t.Fatalf("parked=%v last=%q, want parked=%v", parked, last, tc.parks)
			}
			if !tc.parks {
				return
			}
			if err := ApproveGraphGate(runTestSession, run.ID, "w"); err != nil {
				t.Fatal(err)
			}
			step(t, runTestSession, run.ID)
			if s := nodeState(t, runTestSession, run.ID, "last"); s != GraphNodeRunning {
				t.Fatalf("last %q, want running once the conflict is confirmed", s)
			}
		})
	}
}

// TestSpecChangeIsNeverOwned pins Phase 6: a worker's spec change reaches plan
// even when the run owns plan's doc nodes, and a refused send to plan names it.
func TestSpecChangeIsNeverOwned(t *testing.T) {
	g := &Graph{
		Name:  "owned",
		Start: "impl",
		Nodes: []Node{
			{ID: "impl", Type: NodeSpawn, Role: "edit", Message: "work"},
			{ID: "docs", Type: NodeSend, Role: "plan", Action: "update-docs", Message: "go"},
		},
		Edges: []Edge{{From: "impl", To: "docs"}},
	}
	run := createTestRun(t, g)
	worker := "spawn-owned02"
	if err := appendSpawnEntry(runTestSession, SpawnEntry{ID: worker, Role: "edit", SpawnRole: worker, Owner: graphSender,
		Status: "running", RunID: run.ID, NodeID: "impl"}); err != nil {
		t.Fatal(err)
	}
	if deny := CheckGraphNodeAuthority(runTestSession, worker, "plan", SpecChangeAction); deny != "" {
		t.Fatalf("spec-change must pass: %q", deny)
	}
	deny := CheckGraphNodeAuthority(runTestSession, worker, "plan", "update-docs")
	if deny == "" || !strings.Contains(deny, "muxcode send plan "+SpecChangeAction) {
		t.Fatalf("the owned update-docs must be refused naming the road: %q", deny)
	}
}

// TestBuiltinTemplatesCarryTheDecisionRoads pins that 50, 55 and 57 route a
// question, a docs-only review and a stuck fix to a person or plan rather than
// failing or advancing.
func TestBuiltinTemplatesCarryTheDecisionRoads(t *testing.T) {
	want := []Edge{
		{From: "implement", To: "decision-gate", Outcome: OutcomeNeedsDecision},
		{From: "fix", To: "fix-decision-gate", Outcome: OutcomeNeedsDecision},
		{From: "review", To: "docs-fix", Outcome: OutcomeDocsOnly},
		{From: "fix", To: "fix-stuck-gate", Outcome: OutcomeFailure},
	}
	for _, name := range []string{"50-spec-to-pr", "55-defect-backlog-loop", "57-epic-story-loop"} {
		g, err := ParseGraph([]byte(builtinGraphJSON[name]))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, w := range want {
			if !hasEdge(g, w) {
				t.Errorf("%s lacks %s -[%s]-> %s", name, w.From, w.Outcome, w.To)
			}
		}
		for _, id := range []string{"decision-gate", "fix-decision-gate", "fix-stuck-gate"} {
			if n := g.node(id); n == nil || !n.NeverAutoApprove {
				t.Errorf("%s: %s must exist and never be auto-approved", name, id)
			}
		}
	}
}

func hasEdge(g *Graph, w Edge) bool {
	for _, e := range g.Edges {
		if e.From == w.From && e.To == w.To && edgeOutcome(e) == w.Outcome {
			return true
		}
	}
	return false
}

// TestDecisionGateWithoutItsEdgeFailsValidation is the template control: drop the
// needs-decision edge from 55 and the template no longer validates, so the
// road cannot be removed quietly.
//
// muxcode:control
func TestDecisionGateWithoutItsEdgeFailsValidation(t *testing.T) {
	g, err := ParseGraph([]byte(builtinGraphJSON["55-defect-backlog-loop"]))
	if err != nil {
		t.Fatal(err)
	}
	var kept []Edge
	for _, e := range g.Edges {
		if !(e.From == "implement" && e.Outcome == OutcomeNeedsDecision) {
			kept = append(kept, e)
		}
	}
	g.Edges = kept
	if v := g.Validate(); v.OK() {
		t.Fatal("55 without implement's needs-decision edge must fail validation")
	}
}

// blockPath puts a file where a run directory is created, so every write under
// it fails until the returned func removes the file.
func blockPath(t *testing.T, path string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// heldOnQuestion runs questionGraph until w parks on a decision hold.
func heldOnQuestion(t *testing.T, reply string) *GraphRun {
	t.Helper()
	pinActor(t, "")
	run := createTestRun(t, questionGraph())
	fakeLiveSpawns(t)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, reply)
	step(t, runTestSession, run.ID)
	return run
}

// TestAnsweredHoldSurvivesAFailedWrite pins the review's must-fix 1: an answer
// that cannot be stored leaves the approval in place and the node unarmed, and
// the next tick delivers the same answer. Covers the decision hold and --redo.
func TestAnsweredHoldSurvivesAFailedWrite(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		approval    GateApproval
	}{
		{"decision hold", "Keep the flag?\nNEEDS-DECISION", GateApproval{Answer: "drop it"}},
		{"redo", "I stopped: unsure.", GateApproval{Redo: true, Answer: "drop it"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := heldOnQuestion(t, tc.reply)
			unblock := blockPath(t, filepath.Join(GraphRunDir(runTestSession, run.ID), "decisions"))
			if err := ApproveGraphGateWith(runTestSession, run.ID, "w", tc.approval); err != nil {
				t.Fatal(err)
			}
			step(t, runTestSession, run.ID)
			if s := nodeState(t, runTestSession, run.ID, "w"); s == GraphNodeRunning || s == GraphNodeReady {
				t.Fatalf("w %q — re-armed without its answer stored", s)
			}
			if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "w", "approved")); err != nil {
				t.Fatalf("the approval must survive the failed write: %v", err)
			}

			unblock()
			step(t, runTestSession, run.ID)
			step(t, runTestSession, run.ID)
			if s := nodeState(t, runTestSession, run.ID, "w"); s != GraphNodeRunning {
				t.Fatalf("w %q, want running once the answer is stored", s)
			}
			if payload := latestSeedPayload(t); !strings.Contains(payload, "drop it") {
				t.Fatalf("the retried release must deliver the answer: %q", payload)
			}
		})
	}
}

// TestApprovalMatchesHold pins the hold id: an approval of an earlier hold of
// the node releases nothing, while one with no hold id (a gate, an
// auto-release) is matched by the node alone.
func TestApprovalMatchesHold(t *testing.T) {
	held := pendingMarker{Hold: "h2"}
	for _, tc := range []struct {
		marker string
		want   bool
	}{
		{`{"hold":"h2"}`, true},
		{`{"hold":"h1"}`, false},
		{`{"approved_by":"user"}`, true},
	} {
		if got := approvalMatchesHold(held, []byte(tc.marker)); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.marker, got, tc.want)
		}
	}
	if !approvalMatchesHold(pendingMarker{}, []byte(`{"hold":"h1"}`)) {
		t.Error("a hold with no id is matched by the node alone")
	}
}

// lateReplyRun harvests w on EXIT=0, sends the late reply, and finishes after,
// so last is ready to dispatch on the next tick.
func lateReplyRun(t *testing.T, late string) *GraphRun {
	t.Helper()
	pinActor(t, "")
	g := questionGraph()
	g.Nodes = append(g.Nodes, Node{ID: "last", Type: NodeSend, Role: "test", Action: "test", Message: "go"})
	g.Edges = append(g.Edges, Edge{From: "after", To: "last"})
	run := createTestRun(t, g)
	fakeLiveSpawns(t)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "done. EXIT=0")
	step(t, runTestSession, run.ID)
	answerSpawnWith(t, runTestSession, st.TaskID, late)
	completeSendNode(t, runTestSession, run.ID, "after", OutcomeSuccess)
	return run
}

// TestLateReplyBlocksDispatchUntilItsHoldIsDurable pins must-fix 2: a
// contradicting late reply whose hold cannot be written is judged again next
// tick, and the run dispatches nothing meanwhile.
func TestLateReplyBlocksDispatchUntilItsHoldIsDurable(t *testing.T) {
	run := lateReplyRun(t, "wait, it failed. EXIT=1")
	pending := graphApprovalPath(runTestSession, run.ID, "w", "pending")
	if err := os.MkdirAll(pending, 0755); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s == GraphNodeRunning {
		t.Fatal("last dispatched while the contradiction had no hold")
	}

	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	holds := ListVerdictConflictHolds(runTestSession, run.ID)
	if len(holds) != 1 || strings.Count(holds[0].Message, "a later reply") != 1 {
		t.Fatalf("want one conflict hold naming the reply once: %+v", holds)
	}
	if s := nodeState(t, runTestSession, run.ID, "last"); s == GraphNodeRunning {
		t.Fatal("last dispatched past the conflict hold")
	}
	if err := ApproveGraphGate(runTestSession, run.ID, "w"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s != GraphNodeRunning {
		t.Fatalf("last %q, want running once the conflict is confirmed", s)
	}
}

// TestAgreeingLateReplyDispatchesWithNoHold is the control for the blocking
// above: a late reply that agrees is settled at once and holds nothing back.
//
// muxcode:control
func TestAgreeingLateReplyDispatchesWithNoHold(t *testing.T) {
	run := lateReplyRun(t, "confirming. EXIT=0")
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s != GraphNodeRunning {
		t.Fatalf("last %q, want running", s)
	}
	if holds := ListPersonHolds(runTestSession, run.ID); len(holds) != 0 {
		t.Fatalf("no hold expected: %+v", holds)
	}
}

// TestVerdictRecordFailureHoldsTheHarvest pins must-fix 2's prerequisite: a
// verdict the run cannot record is not acted on, and the harvest is retried.
func TestVerdictRecordFailureHoldsTheHarvest(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, questionGraph())
	fakeLiveSpawns(t)
	step(t, runTestSession, run.ID)
	unblock := blockPath(t, seedVerdictsDir(runTestSession, run.ID))
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "done. EXIT=0")
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "after"); s != GraphNodePending {
		t.Fatalf("after %q — the run acted on a verdict it could not record", s)
	}

	unblock()
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "after"); s != GraphNodeRunning {
		t.Fatalf("after %q, want running once the verdict is recorded", s)
	}
}

// answeredRow answers w's decision hold and returns the run's answer audit row
// and the approval marker.
func answeredRow(t *testing.T, answer string) (row, marker string) {
	t.Helper()
	run := heldOnQuestion(t, "Keep the flag?\nNEEDS-DECISION")
	if err := ApproveGraphGateWith(runTestSession, run.ID, "w", GateApproval{Answer: answer}); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(LifecycleLogPath(runTestSession))
	for _, line := range strings.Split(string(log), "\n") {
		if strings.Contains(line, decisionAnsweredEvent) && strings.Contains(line, run.ID) {
			row = line
		}
	}
	if row == "" {
		t.Fatal("the answer must have its audit row")
	}
	data, _ := os.ReadFile(graphApprovalPath(runTestSession, run.ID, "w", "approved"))
	return row, string(data)
}

// TestDecisionAnswerIsScrubbedInTheLog pins must-fix 3: the audit row, which
// rotation keeps, does not keep a credential the answer carries; the marker the
// worker's dispatch reads keeps the answer as given.
func TestDecisionAnswerIsScrubbedInTheLog(t *testing.T) {
	row, marker := answeredRow(t, "use password=hunter2secret9 for the fixture")
	if strings.Contains(row, "hunter2secret9") {
		t.Fatalf("the audit row leaks the credential: %s", row)
	}
	if !strings.Contains(marker, "hunter2secret9") {
		t.Fatalf("the marker must carry the answer as given: %s", marker)
	}
}

// TestOrdinaryDecisionAnswerIsLoggedVerbatim is the scrub's control: an answer
// with nothing secret in it is the audit row's record of what was answered.
//
// muxcode:control
func TestOrdinaryDecisionAnswerIsLoggedVerbatim(t *testing.T) {
	if row, _ := answeredRow(t, "drop the old flag"); !strings.Contains(row, "drop the old flag") {
		t.Fatalf("the audit row must name the answer: %s", row)
	}
}

// TestHoldNoticeRetriedUntilDelivered pins must-fix 4: a hold whose notice to
// edit cannot be sent keeps it, delivers it once edit's inbox can take it, and
// never sends it twice.
func TestHoldNoticeRetriedUntilDelivered(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, questionGraph())
	fakeLiveSpawns(t)
	unblock := blockEditInbox(t)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "Keep the flag?\nNEEDS-DECISION")
	step(t, runTestSession, run.ID)
	if len(ListDecisionHolds(runTestSession, run.ID)) != 1 {
		t.Fatal("w must be held on its question")
	}

	unblock()
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	data := editInbox(t)
	if n := strings.Count(data, `"graph-approval"`); n != 1 {
		t.Fatalf("edit received the hold's notice %d times, want once", n)
	}
	if !strings.Contains(data, "Keep the flag?") {
		t.Fatalf("the notice must carry the question: %s", data)
	}
}

// blockEditInbox puts a directory where edit's inbox file goes, so every send
// to edit fails until the returned func restores the file.
func blockEditInbox(t *testing.T) func() {
	t.Helper()
	inbox := InboxPath(runTestSession, "edit")
	if err := os.Rename(inbox, inbox+".aside"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(inbox, 0755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(inbox); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(inbox+".aside", inbox); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func editInbox(t *testing.T) string {
	t.Helper()
	data, _ := os.ReadFile(InboxPath(runTestSession, "edit"))
	return string(data)
}

// TestDecisionGateAsksDespiteFailedMarkerAndSend pins the re-review's must-fix
// 3 on the gates 50, 55 and 57 use: a gate whose marker cannot be written stays
// ready and asks once it can, and its question reaches edit exactly once after
// the inbox recovers.
func TestDecisionGateAsksDespiteFailedMarkerAndSend(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, decisionGraph())
	fakeLiveSpawns(t)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "Cap at 3 or 5?\nNEEDS-DECISION")

	pending := graphApprovalPath(runTestSession, run.ID, "gate", "pending")
	if err := os.MkdirAll(pending, 0755); err != nil {
		t.Fatal(err)
	}
	unblock := blockEditInbox(t)
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s == GraphNodeWaiting {
		t.Fatal("the gate waits with no marker — --answer would be refused as asking nothing")
	}

	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeWaiting {
		t.Fatalf("gate %q, want waiting once its marker is written", s)
	}
	if err := ApproveGraphGate(runTestSession, run.ID, "gate"); !errors.Is(err, ErrAnswerRequired) {
		t.Fatalf("plain approval = %v, want ErrAnswerRequired", err)
	}

	unblock()
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if n := strings.Count(editInbox(t), "Cap at 3 or 5?"); n != 1 {
		t.Fatalf("edit received the gate's question %d times, want once", n)
	}
}

// TestVerdictConflictApprovalIsValidatedAndConsumed pins must-fix 1: an
// approval of a conflict hold releases the run only once validated, is
// consumed by the release, and a second contradiction needs a fresh one.
func TestVerdictConflictApprovalIsValidatedAndConsumed(t *testing.T) {
	run := lateReplyRun(t, "wait, it failed. EXIT=1")
	step(t, runTestSession, run.ID)
	first, held := readPendingMarker(runTestSession, run.ID, "w")
	if !held || first.Hold == "" {
		t.Fatalf("want a conflict hold with an id: %+v", first)
	}
	approved := graphApprovalPath(runTestSession, run.ID, "w", "approved")
	if err := atomicWriteJSON(approved, map[string]any{"approved_at": 1, "approved_by": "user", "hold": first.Hold}); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s == GraphNodeRunning {
		t.Fatal("an unaudited approval released the conflict")
	}
	if _, err := os.Stat(approved); err == nil {
		t.Fatal("the refused approval must be consumed")
	}

	if err := ApproveGraphGate(runTestSession, run.ID, "w"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s != GraphNodeRunning {
		t.Fatalf("last %q, want running once a valid approval is given", s)
	}
	for _, state := range []string{"approved", "pending"} {
		if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "w", state)); err == nil {
			t.Fatalf("the release must consume the %s marker", state)
		}
	}

	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "no, really: EXIT=1")
	step(t, runTestSession, run.ID)
	second, held := readPendingMarker(runTestSession, run.ID, "w")
	if !held || second.Hold == first.Hold {
		t.Fatalf("a second contradiction needs a hold of its own: first %q, second %+v", first.Hold, second)
	}
	if len(ListVerdictConflictHolds(runTestSession, run.ID)) != 1 {
		t.Fatal("the second contradiction must hold the run for a fresh approval")
	}
}

// TestSecondQuestionGetsItsOwnHold pins must-fix 2: a hold whose markers
// survived its release — a failed cleanup, or a daemon stopped between re-arm
// and cleanup — neither hides the worker's next question nor answers it.
func TestSecondQuestionGetsItsOwnHold(t *testing.T) {
	run := heldOnQuestion(t, "First question?\nNEEDS-DECISION")
	if err := ApproveGraphGateWith(runTestSession, run.ID, "w", GateApproval{Answer: "first answer"}); err != nil {
		t.Fatal(err)
	}
	pendingPath := graphApprovalPath(runTestSession, run.ID, "w", "pending")
	approvedPath := graphApprovalPath(runTestSession, run.ID, "w", "approved")
	oldPending, _ := os.ReadFile(pendingPath)
	oldApproved, _ := os.ReadFile(approvedPath)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "w"); s != GraphNodeRunning {
		t.Fatalf("w %q, want running with the first answer", s)
	}

	for path, data := range map[string][]byte{pendingPath: oldPending, approvedPath: oldApproved} {
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(graphApprovalPath(runTestSession, run.ID, "w", "released"))
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "Second question?\nNEEDS-DECISION")
	step(t, runTestSession, run.ID)

	holds := ListDecisionHolds(runTestSession, run.ID)
	if len(holds) != 1 || !strings.Contains(holds[0].Message, "Second question?") {
		t.Fatalf("the second question must be surfaced: %+v", holds)
	}
	if s := nodeState(t, runTestSession, run.ID, "w"); s == GraphNodeRunning {
		t.Fatal("the first grant answered the second question")
	}
	if _, err := os.Stat(approvedPath); err == nil {
		t.Fatal("the first grant must not survive as an approval of the second hold")
	}
}

// TestVerdictConflictSurvivesALoopReArm pins the re-review's must-fix: a
// conflict hold parks the run, not one pass of its node, so a loop that re-arms
// the node in the same tick never releases it — only an approval does.
func TestVerdictConflictSurvivesALoopReArm(t *testing.T) {
	pinActor(t, "")
	g := &Graph{
		Name:  "loop",
		Start: "w",
		Nodes: []Node{
			{ID: "w", Type: NodeSpawn, Role: "edit", Message: "implement"},
			{ID: "after", Type: NodeSend, Role: "build", Action: "build", Message: "go"},
		},
		Edges: []Edge{{From: "w", To: "after"}, {From: "after", To: "w", MaxIterations: 2}},
	}
	run := createTestRun(t, g)
	fakeLiveSpawns(t)
	step(t, runTestSession, run.ID)
	st, _ := ReadNodeStatus(runTestSession, run.ID, "w")
	answerSpawnWith(t, runTestSession, st.TaskID, "done. EXIT=0")
	step(t, runTestSession, run.ID)
	answerSpawnWith(t, runTestSession, st.TaskID, "wait, it failed. EXIT=1")
	completeSendNode(t, runTestSession, run.ID, "after", OutcomeSuccess)

	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "w"); s == GraphNodeRunning {
		t.Fatal("the loop re-armed w past an unanswered conflict")
	}
	if len(ListVerdictConflictHolds(runTestSession, run.ID)) != 1 {
		t.Fatal("the conflict hold must stand after its node is re-armed")
	}

	if err := ApproveGraphGate(runTestSession, run.ID, "w"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "w"); s != GraphNodeRunning {
		t.Fatalf("w %q, want running once the conflict is approved", s)
	}
}

// TestUnreadableConflictHoldKeepsTheRunParked pins the re-review's must-fix: a
// conflict hold whose marker cannot be read this tick is not a release — the
// reply is already judged, so nothing would raise it again. Readable again, the
// hold still needs its approval. TestAgreeingLateReplyDispatchesWithNoHold is
// the no-conflict control.
func TestUnreadableConflictHoldKeepsTheRunParked(t *testing.T) {
	run := lateReplyRun(t, "wait, it failed. EXIT=1")
	step(t, runTestSession, run.ID)
	pending := graphApprovalPath(runTestSession, run.ID, "w", "pending")
	marker, err := os.ReadFile(pending)
	if err != nil {
		t.Fatalf("want a conflict hold: %v", err)
	}
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pending, 0755); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s == GraphNodeRunning {
		t.Fatal("last dispatched past a conflict hold that could not be read")
	}

	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pending, marker, 0644); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s == GraphNodeRunning {
		t.Fatal("last dispatched without the conflict's approval")
	}
	if err := ApproveGraphGate(runTestSession, run.ID, "w"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "last"); s != GraphNodeRunning {
		t.Fatalf("last %q, want running once the conflict is approved", s)
	}
}

// TestHoldStandsWhenItsNodeCannotBeRead pins the read-failure half: a node
// status that cannot be read proves no re-arm, so the hold is neither cleared
// nor hidden, and it is still there once the status reads again.
func TestHoldStandsWhenItsNodeCannotBeRead(t *testing.T) {
	run := heldOnQuestion(t, "Keep the flag?\nNEEDS-DECISION")
	path := graphNodePath(runTestSession, run.ID, "w")
	status, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, held := livePending(runTestSession, run.ID, "w"); !held {
		t.Fatal("an unreadable status cleared the hold")
	}
	if len(ListDecisionHolds(runTestSession, run.ID)) != 1 {
		t.Fatal("an unreadable status hid the hold")
	}

	if err := os.WriteFile(path, status, 0644); err != nil {
		t.Fatal(err)
	}
	if holds := ListDecisionHolds(runTestSession, run.ID); len(holds) != 1 || !strings.Contains(holds[0].Message, "Keep the flag?") {
		t.Fatalf("the hold must survive the failed read: %+v", holds)
	}
}
