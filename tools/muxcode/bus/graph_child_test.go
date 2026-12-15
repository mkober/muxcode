package bus

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// childLaunchGraph starts a one-node child graph, frozen in place.
func childLaunchGraph() *Graph {
	return &Graph{
		Name:  "parent",
		Start: "kick",
		Nodes: []Node{{ID: "kick", Type: NodeGraph, Graph: "child", Subgraph: &Graph{
			Name:  "child",
			Start: "a",
			Nodes: []Node{{ID: "a", Type: NodeSend, Role: "build", Action: "build", Message: "go"}},
		}}},
	}
}

func childRunsOf(t *testing.T, parentID string) []GraphRun {
	t.Helper()
	runs, err := ListGraphRuns(runTestSession)
	if err != nil {
		t.Fatal(err)
	}
	var out []GraphRun
	for _, r := range runs {
		if r.ParentRun == parentID {
			out = append(out, r)
		}
	}
	return out
}

// A graph node starts its frozen graph as a child linked to the parent, with
// the parent's creator — not whoever the daemon happens to run as — and
// finishes on the hand-off. A resumed dispatch of the same pass adopts that
// child instead of starting a second; a new pass starts a new one.
func TestGraphNodeStartsLinkedChild(t *testing.T) {
	for _, tc := range []struct{ launcher, want string }{{"", ActorUser}, {"edit", "edit"}} {
		pinActor(t, tc.launcher)
		run := createTestRun(t, childLaunchGraph())
		pinActor(t, "build")
		step(t, runTestSession, run.ID)

		if s := nodeState(t, runTestSession, run.ID, "kick"); s != GraphNodeDone {
			t.Fatalf("%s: kick state %q, want done", tc.want, s)
		}
		children := childRunsOf(t, run.ID)
		if len(children) != 1 {
			t.Fatalf("%s: %d child runs, want 1", tc.want, len(children))
		}
		c := children[0]
		if c.CreatedBy != tc.want || c.Trigger != RunTriggerGraphEdge || c.TriggerDetail != run.ID {
			t.Errorf("%s: child created_by %q trigger %q/%q, want %q graph-edge/%s", tc.want, c.CreatedBy, c.Trigger, c.TriggerDetail, tc.want, run.ID)
		}
		if c.Template != "child" || c.Intent != run.Intent || c.ParentNode != "kick" {
			t.Errorf("%s: child template %q intent %q node %q", tc.want, c.Template, c.Intent, c.ParentNode)
		}
		if s := nodeState(t, runTestSession, c.ID, "a"); s != GraphNodeReady {
			t.Errorf("%s: child start node %q, want ready", tc.want, s)
		}

		g, err := ReadGraphRunGraph(runTestSession, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		again, err := startChildGraphRun(runTestSession, run, g.node("kick"), c.ID)
		if err != nil || again.ID != c.ID {
			t.Errorf("%s: resumed pass started %v (err %v), want the existing child %s", tc.want, again, err, c.ID)
		}
		if _, err := startChildGraphRun(runTestSession, run, g.node("kick"), NewGraphRunID("child")); err != nil {
			t.Fatal(err)
		}
		if n := len(childRunsOf(t, run.ID)); n != 2 {
			t.Errorf("%s: %d child runs after a second pass, want 2", tc.want, n)
		}
	}
}

// A loop re-entering a graph node within the second its last pass started is
// a new pass and starts a new child — it must not adopt the earlier one.
func TestGraphNodeReentrySameSecondStartsNewChild(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, childLaunchGraph())
	step(t, runTestSession, run.ID)
	if err := TransitionGraphNode(runTestSession, run.ID, "kick", GraphNodeReady, nil); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if n := len(childRunsOf(t, run.ID)); n != 2 {
		t.Errorf("%d child runs after two passes, want 2", n)
	}
}

// Gate auto-approval is consent to one launch: a child of an auto-approved
// run waits on its gates like any other run.
func TestGraphNodeChildNotAutoApproved(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	run := createAutoTestRun(t, childLaunchGraph())
	step(t, runTestSession, run.ID)
	children := childRunsOf(t, run.ID)
	if len(children) != 1 {
		t.Fatalf("%d child runs, want 1", len(children))
	}
	if children[0].AutoApprove {
		t.Error("the child of an auto-approved run inherited gate auto-approval")
	}
}

// A spec-driven child with no active spec is not started, and the node fails
// saying why rather than finishing as a hand-off that never happened.
func TestGraphNodeFailsWhenChildCannotStart(t *testing.T) {
	pinActor(t, "")
	g := childLaunchGraph()
	g.Nodes[0].Subgraph.RequiresSpec = true
	run := createTestRun(t, g)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "kick"); s != GraphNodeFailed {
		t.Errorf("kick state %q, want failed", s)
	}
	if n := len(childRunsOf(t, run.ID)); n != 0 {
		t.Errorf("%d child runs started with no active spec", n)
	}
}

// A graph that would start itself, directly or through a child, is refused at
// launch: each run would start the next forever.
func TestGraphNodeCycleRefused(t *testing.T) {
	pinActor(t, "")
	useTempBusDir(t)
	self := childLaunchGraph()
	self.Nodes[0].Graph, self.Nodes[0].Subgraph = "parent", nil
	indirect := childLaunchGraph()
	indirect.Nodes[0].Subgraph.Start = "back"
	indirect.Nodes[0].Subgraph.Nodes = []Node{{ID: "back", Type: NodeGraph, Graph: "parent"}}
	byTemplate := childLaunchGraph()
	byTemplate.Nodes[0].Subgraph.Start = "back"
	byTemplate.Nodes[0].Subgraph.Nodes = []Node{{ID: "back", Type: NodeGraph, Graph: "parent-template"}}
	for name, tc := range map[string]struct {
		g        *Graph
		template string
	}{"self": {self, "parent"}, "indirect": {indirect, "parent"}, "by template name": {byTemplate, "parent-template"}} {
		if _, err := CreateGraphRun(runTestSession, tc.g, tc.template, ""); err == nil || !strings.Contains(err.Error(), "already starting it") {
			t.Errorf("%s: a graph that starts itself launched (err %v)", name, err)
		}
	}

	distinct := childLaunchGraph()
	distinct.Nodes[0].Subgraph.Name = distinct.Name
	if _, err := CreateGraphRun(runTestSession, distinct, "outer", ""); err != nil {
		t.Errorf("two distinct templates declaring one graph name were refused as a cycle: %v", err)
	}
}

// Recovery neither adopts a child whose run record exists but cannot be read —
// the daemon cannot run it, so success would be a hand-off that never happens —
// nor starts a second one beside it: the node fails naming the child.
func TestGraphNodeRecoveryRefusesUnreadableChild(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, childLaunchGraph())
	step(t, runTestSession, run.ID)
	children := childRunsOf(t, run.ID)
	if len(children) != 1 {
		t.Fatalf("%d child runs, want 1", len(children))
	}
	childID := children[0].ID
	if err := os.WriteFile(graphRunPath(runTestSession, childID), []byte("{corrupt"), 0644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadDir(GraphRunsDir(runTestSession))

	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := startChildGraphRun(runTestSession, run, g.node("kick"), childID); err == nil || !strings.Contains(err.Error(), childID) {
		t.Errorf("recovery returned %v (err %v), want an error naming the unreadable child %s", got, err, childID)
	}
	if after, _ := os.ReadDir(GraphRunsDir(runTestSession)); len(after) != len(before) {
		t.Errorf("recovery started another run beside an unreadable child (%d runs, was %d)", len(after), len(before))
	}
}

// Recovery adopts the run at the child id only when it names this parent run
// and node; a readable run there belonging to anything else fails the node.
// Negative control: TestGraphNodeStartsLinkedChild's resume adopts its own.
func TestGraphNodeRecoveryRefusesForeignChild(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, childLaunchGraph())
	other, err := CreateGraphRun(runTestSession, linearGraph(), "t", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := startChildGraphRun(runTestSession, run, g.node("kick"), other.ID); err == nil || !strings.Contains(err.Error(), "refusing to adopt") {
		t.Errorf("recovery adopted %v (err %v), a run another launch owns", got, err)
	}

	for name, mutate := range map[string]func(*GraphRun){
		"other parent run, same node": func(r *GraphRun) { r.ParentRun = "some-other-run" },
		"same parent run, other node": func(r *GraphRun) { r.ParentNode = "some-other-node" },
	} {
		foreign, err := CreateGraphRun(runTestSession, linearGraph(), "t", "")
		if err != nil {
			t.Fatal(err)
		}
		foreign.ParentRun, foreign.ParentNode = run.ID, "kick"
		mutate(foreign)
		if err := WriteGraphRun(runTestSession, foreign); err != nil {
			t.Fatal(err)
		}
		if got, err := startChildGraphRun(runTestSession, run, g.node("kick"), foreign.ID); err == nil || !strings.Contains(err.Error(), "refusing to adopt") {
			t.Errorf("%s: recovery adopted %v (err %v)", name, got, err)
		}
	}
}

// A pass whose child cannot be checked starts no child — that could be a
// second one — and stays running; the next tick, with the store readable,
// starts exactly one.
func TestGraphNodeChildLookupFailureRetries(t *testing.T) {
	pinActor(t, "")
	run := createTestRun(t, childLaunchGraph())
	t.Cleanup(func() { statRunFn = os.Stat })
	statRunFn = func(string) (os.FileInfo, error) { return nil, errors.New("store unreadable") }
	step(t, runTestSession, run.ID)
	statRunFn = os.Stat
	if s := nodeState(t, runTestSession, run.ID, "kick"); s != GraphNodeRunning {
		t.Fatalf("kick state %q after a failed lookup, want running", s)
	}
	if n := len(childRunsOf(t, run.ID)); n != 0 {
		t.Fatalf("%d child runs started without the lookup", n)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "kick"); s != GraphNodeDone {
		t.Errorf("kick state %q after the retry, want done", s)
	}
	if n := len(childRunsOf(t, run.ID)); n != 1 {
		t.Errorf("%d child runs after the retry, want 1", n)
	}
}

func TestGraphNodeValidation(t *testing.T) {
	g := childLaunchGraph()
	g.Nodes[0].Graph = ""
	assertErrorContains(t, g.Validate(), "requires a graph template name")

	g = linearGraph()
	g.Nodes[0].Graph = "50-spec-to-pr"
	assertErrorContains(t, g.Validate(), "only graph nodes start one")
}

// The shipped story-to-PR template hands off to 50-spec-to-pr, which freezes
// into the run at launch.
func TestStoryToPRStartsSpecToPR(t *testing.T) {
	g, _, err := ResolveGraphTemplate("15-story-to-pr")
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := freezeSubgraphs(g, nil)
	if err != nil {
		t.Fatal(err)
	}
	n := frozen.node("start-pr")
	if n == nil || n.Type != NodeGraph || n.Subgraph == nil || n.Subgraph.Name != "50-spec-to-pr" {
		t.Fatalf("start-pr = %+v, want a graph node carrying a frozen 50-spec-to-pr", n)
	}
	if g.node("start-pr").Subgraph != nil {
		t.Error("freezing mutated the template it was given")
	}
}
