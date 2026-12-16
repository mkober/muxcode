package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// ── Fixtures ───────────────────────────────────────────────

func linearGraph() *bus.Graph {
	return &bus.Graph{
		Name:  "linear",
		Start: "build",
		Nodes: []bus.Node{
			{ID: "build", Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"},
			{ID: "test", Type: bus.NodeSend, Role: "test", Action: "test", Message: "m"},
			{ID: "review", Type: bus.NodeSend, Role: "analyze", Action: "analyze", Message: "m"},
		},
		Edges: []bus.Edge{
			{From: "build", To: "test"},
			{From: "test", To: "review"},
		},
	}
}

func fanOutJoinGraph() *bus.Graph {
	return &bus.Graph{
		Name:  "fanout",
		Start: "start",
		Nodes: []bus.Node{
			{ID: "start", Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"},
			{ID: "worker-a", Type: bus.NodeSend, Role: "test", Action: "test", Message: "m"},
			{ID: "worker-b", Type: bus.NodeSend, Role: "analyze", Action: "analyze", Message: "m"},
			{ID: "barrier", Type: bus.NodeJoin, Join: bus.JoinAll},
		},
		Edges: []bus.Edge{
			{From: "start", To: "worker-a"},
			{From: "start", To: "worker-b"},
			{From: "worker-a", To: "barrier"},
			{From: "worker-b", To: "barrier"},
		},
	}
}

func cappedLoopGraph() *bus.Graph {
	return &bus.Graph{
		Name:  "loop",
		Start: "build",
		Nodes: []bus.Node{
			{ID: "build", Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"},
			{ID: "fix", Type: bus.NodeSend, Role: "edit", Action: "edit", Message: "m"},
			{ID: "ship", Type: bus.NodeSend, Role: "review", Action: "review", Message: "m"},
		},
		Edges: []bus.Edge{
			{From: "build", To: "fix", Outcome: bus.OutcomeFailure},
			{From: "build", To: "ship"},
			{From: "fix", To: "build", MaxIterations: 3},
		},
	}
}

func gateGraph() *bus.Graph {
	return &bus.Graph{
		Name:  "gated",
		Start: "review",
		Nodes: []bus.Node{
			{ID: "review", Type: bus.NodeSend, Role: "review", Action: "review", Message: "m"},
			{ID: "gate", Type: bus.NodeWaitHuman},
			{ID: "ship", Type: bus.NodeSend, Role: "commit", Action: "commit", Message: "m"},
		},
		Edges: []bus.Edge{
			{From: "review", To: "gate"},
			{From: "review", To: "gate", Outcome: bus.OutcomeFailure},
			{From: "gate", To: "ship"},
		},
	}
}

func snapshot(g *bus.Graph, states map[string]string) GraphSnapshot {
	statuses := make(map[string]*bus.GraphNodeStatus, len(g.Nodes))
	for _, n := range g.Nodes {
		st := &bus.GraphNodeStatus{NodeID: n.ID, State: bus.GraphNodePending}
		if s, ok := states[n.ID]; ok {
			st.State = s
		}
		statuses[n.ID] = st
	}
	return GraphSnapshot{
		Run: &bus.GraphRun{
			ID: "run-1", Template: g.Name, State: bus.GraphRunRunning,
			CreatedAt: 1000, UpdatedAt: 1060, EdgeFires: map[string]int{},
		},
		Graph:    g,
		Statuses: statuses,
	}
}

var frameClock = time.Unix(1120, 0)

// ── Layout ─────────────────────────────────────────────────

func TestLayoutGraph_Linear(t *testing.T) {
	grid := LayoutGraph(linearGraph())
	want := [][]string{{"build"}, {"test"}, {"review"}}
	assertLayers(t, grid, want)
}

func TestLayoutGraph_FanOutJoin(t *testing.T) {
	grid := LayoutGraph(fanOutJoinGraph())
	want := [][]string{{"start"}, {"worker-a", "worker-b"}, {"barrier"}}
	assertLayers(t, grid, want)
}

// A capped loop edge must not distort layering — the cycle it closes is
// exempt, exactly as in the validator's DAG rule.
func TestLayoutGraph_CappedLoopExcluded(t *testing.T) {
	grid := LayoutGraph(cappedLoopGraph())
	want := [][]string{{"build"}, {"fix", "ship"}}
	assertLayers(t, grid, want)
	if len(grid.Loops) != 1 || grid.Loops[0].From != "fix" {
		t.Errorf("expected the fix->build loop edge captured, got %+v", grid.Loops)
	}
}

// Layout must never lose nodes, even on an unvalidated cyclic definition.
func TestLayoutGraph_UncappedCycleStillPlacesAll(t *testing.T) {
	g := linearGraph()
	g.Edges = append(g.Edges, bus.Edge{From: "review", To: "build"}) // uncapped cycle
	grid := LayoutGraph(g)
	placed := 0
	for _, l := range grid.Layers {
		placed += len(l)
	}
	if placed != len(g.Nodes) {
		t.Errorf("expected all %d nodes placed, got %d (layers %v)", len(g.Nodes), placed, grid.Layers)
	}
}

func assertLayers(t *testing.T, grid *GraphGrid, want [][]string) {
	t.Helper()
	if len(grid.Layers) != len(want) {
		t.Fatalf("layers = %v, want %v", grid.Layers, want)
	}
	for i := range want {
		if strings.Join(grid.Layers[i], ",") != strings.Join(want[i], ",") {
			t.Errorf("layer %d = %v, want %v", i, grid.Layers[i], want[i])
		}
	}
}

// ── DAG frame ──────────────────────────────────────────────

// A graph node's grid label names the graph it starts — otherwise the
// hand-off to another run is invisible in the DAG. Negative control: a gate,
// which keeps its bare glyph and id.
func TestRenderGraphFrame_GraphNodeNamesItsChild(t *testing.T) {
	g := &bus.Graph{
		Name:  "story",
		Start: "gate",
		Nodes: []bus.Node{
			{ID: "gate", Type: bus.NodeWaitHuman},
			{ID: "start-pr", Type: bus.NodeGraph, Graph: "50-spec-to-pr"},
		},
		Edges: []bus.Edge{{From: "gate", To: "start-pr"}},
	}
	frame := StripAnsi(RenderGraphFrame(snapshot(g, nil), 120, 40, "", frameClock))
	if !strings.Contains(frame, "start-pr starts 50-spec-to-pr") {
		t.Errorf("graph node label does not name its child graph:\n%s", frame)
	}
	if strings.Contains(frame, "gate human gate") {
		t.Errorf("a gate's grid label grew a suffix:\n%s", frame)
	}
}

func TestRenderGraphFrame_ContainsEveryNode(t *testing.T) {
	snap := snapshot(fanOutJoinGraph(), map[string]string{
		"start": bus.GraphNodeDone, "worker-a": bus.GraphNodeRunning,
	})
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	for _, id := range []string{"start", "worker-a", "worker-b", "barrier"} {
		if !strings.Contains(frame, id) {
			t.Errorf("frame missing node %q:\n%s", id, frame)
		}
	}
	// Grid labels name who runs each node — terse ids alone are unreadable.
	for _, who := range []string{"build:build", "test:test", "analyze:analyze"} {
		if !strings.Contains(frame, who) {
			t.Errorf("grid label missing agent:task %q:\n%s", who, frame)
		}
	}
	if strings.Contains(frame, "flat view") {
		t.Errorf("wide pane must render the grid, not the fallback:\n%s", frame)
	}
}

// TestRenderGraphFrame_WrapsWideChain pins the width-overflow behavior
// (user requests 2026-08-28, 2026-09-18): a graph wider than the pane wraps
// left-to-right rather than flattening, so the run order stays readable.
// Height overflow is the negative control — it still falls back, because
// wrapping trades width for height and cannot help there.
func TestRenderGraphFrame_WrapsWideChain(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	frame := StripAnsi(RenderGraphFrame(snap, 40, 40, "", frameClock))
	for _, id := range []string{"build", "test", "review"} {
		if !strings.Contains(frame, id) {
			t.Errorf("wrapped chain missing node %q:\n%s", id, frame)
		}
	}
	if strings.Contains(frame, "flat view") {
		t.Errorf("narrow single-row chain must wrap, not fall back:\n%s", frame)
	}
	if !strings.Contains(frame, "─→\n") && !strings.Contains(frame, "─→ \n") {
		t.Errorf("wrapped line must end with a continuation arrow:\n%s", frame)
	}
}

// A multi-row graph is the case the old renderer flattened. It must now wrap
// too: branching is exactly when following the order matters most.
func TestRenderGraphFrame_WrapsWideMultiRowGraph(t *testing.T) {
	snap := snapshot(fanOutJoinGraph(), map[string]string{})
	frame := StripAnsi(RenderGraphFrame(snap, 30, 40, "", frameClock))

	if strings.Contains(frame, "flat view") {
		t.Errorf("a multi-row graph with room to wrap must not flatten:\n%s", frame)
	}
	for _, id := range []string{"start", "worker-a", "worker-b", "barrier"} {
		if !strings.Contains(frame, id) {
			t.Errorf("wrapped grid missing node %q:\n%s", id, frame)
		}
	}
}

// The negative control: with no vertical room the wrap cannot fit, so the flat
// list is still correct. Without this, a renderer that always wrapped would
// pass the test above.
func TestRenderGraphFrame_ShortPaneStillFlattens(t *testing.T) {
	snap := snapshot(fanOutJoinGraph(), map[string]string{})
	frame := StripAnsi(RenderGraphFrame(snap, 30, 8, "", frameClock))

	if !strings.Contains(frame, "flat view") {
		t.Errorf("a pane too short to wrap must keep the flat list:\n%s", frame)
	}
}

// Wrapping must clamp: the whole point is that nothing runs off the edge.
// Asserted on the renderer rather than the frame, so an overflow elsewhere in
// the chrome cannot pass this off as a wrap defect, or mask one.
func TestRenderWrappedLayers_FitsPaneWidth(t *testing.T) {
	const width = 34
	snap := snapshot(fanOutJoinGraph(), map[string]string{})
	labels := map[string]string{"start": "start", "worker-a": "worker-a", "worker-b": "worker-b", "barrier": "barrier"}
	types := map[string]string{"start": bus.NodeSend, "worker-a": bus.NodeSend, "worker-b": bus.NodeSend, "barrier": bus.NodeJoin}
	layers := [][]string{{"start"}, {"worker-a", "worker-b"}, {"barrier"}}

	out := StripAnsi(renderWrappedLayers(layers, labels, types, snap, "", width))

	for _, line := range strings.Split(out, "\n") {
		if len([]rune(line)) > width {
			t.Errorf("line overflows width %d (%d runes): %q", width, len([]rune(line)), line)
		}
	}
	// Layers stay whole: nodes sharing a layer must appear on separate rows
	// under one column, never spliced into the left-to-right order.
	if !strings.Contains(out, "worker-a") || !strings.Contains(out, "worker-b") {
		t.Errorf("both nodes of a shared layer must render:\n%s", out)
	}
}

// A label wider than the pane is the case the first version of this renderer
// got wrong: it reserved no room for the continuation arrow and never
// truncated, so a selected 30-rune label emitted 37 columns into a 34-column
// pane. Selection is the worst case because the cursor costs two more columns.
func TestRenderWrappedLayers_OversizedLabelsStayInPane(t *testing.T) {
	const width = 34
	long := strings.Repeat("a", 30)
	snap := snapshot(linearGraph(), map[string]string{})
	labels := map[string]string{"build": long, "test": "test"}
	types := map[string]string{"build": bus.NodeSend, "test": bus.NodeSend}
	layers := [][]string{{"build"}, {"test"}}

	for _, sel := range []string{"", "build"} {
		out := StripAnsi(renderWrappedLayers(layers, labels, types, snap, sel, width))
		for _, line := range strings.Split(out, "\n") {
			if len([]rune(line)) > width {
				t.Errorf("selection=%q: line overflows width %d (%d runes): %q",
					sel, width, len([]rune(line)), line)
			}
		}
	}
}

// The negative control for the truncation above: a label that fits must be
// printed whole, or the clamp would be hiding text it never needed to cut.
func TestRenderWrappedLayers_FittingLabelIsNotTruncated(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{})
	labels := map[string]string{"build": "build", "test": "test"}
	types := map[string]string{"build": bus.NodeSend, "test": bus.NodeSend}
	layers := [][]string{{"build"}, {"test"}}

	out := StripAnsi(renderWrappedLayers(layers, labels, types, snap, "build", 60))
	if strings.Contains(out, "…") {
		t.Errorf("a label that fits must not be truncated:\n%s", out)
	}
	if !strings.Contains(out, "build") || !strings.Contains(out, "test") {
		t.Errorf("both labels must render in full:\n%s", out)
	}
}

// TestRunListClampsOverlongRunID pins column alignment: a run id longer
// than the RUN column truncates with … instead of shoving every later
// column right (user catch 2026-08-28 — a 41-rune id broke the row).
func TestRunListClampsOverlongRunID(t *testing.T) {
	rows := []RunListRow{
		{ID: "short-run", State: bus.GraphRunRunning, Template: "t", Total: 1},
		{ID: strings.Repeat("x", 55), State: bus.GraphRunComplete, Template: strings.Repeat("y", 40), Total: 1},
	}
	frame := StripAnsi(RenderRunListFrame(rows, 200, 0))
	var cols []int
	for _, ln := range strings.Split(frame, "\n") {
		for _, marker := range []string{"running", "complete"} {
			if idx := strings.Index(ln, marker); idx >= 0 {
				cols = append(cols, idx)
			}
		}
	}
	if len(cols) != 2 || cols[0] != cols[1] {
		t.Errorf("STATE column misaligned across rows (offsets %v):\n%s", cols, frame)
	}
	if !strings.Contains(frame, "…") {
		t.Errorf("overlong id must truncate with a marker:\n%s", frame)
	}
}

// MUX-151 review: the DAG canvas keeps zero-width runes — a combining accent,
// a variation selector, a joiner — on the cell before them instead of
// dropping them, and they advance no column: a glyph written after them lands
// in the same cell it would after plain text. Control: a plain label is
// unchanged.
func TestCanvasKeepsZeroWidthRunes(t *testing.T) {
	for _, c := range []struct{ name, label string }{
		{"combining acute", "café"},
		{"variation selector after a wide rune", "漢️a"},
		{"joiner", "a‍b"},
		{"control: plain", "plain"},
	} {
		cv := newCanvas(30, 1)
		cv.writeText(2, 0, c.label, "")
		cv.writeText(20, 0, "|", "")
		got := cv.String()
		if !strings.Contains(got, c.label) {
			t.Errorf("%s: canvas %q lost part of %q", c.name, got, c.label)
		}
		if i := strings.Index(got, "|"); i < 0 || VisibleWidth(got[:i]) != 20 {
			t.Errorf("%s: the column after the label is at cell %d, want 20: %q", c.name, VisibleWidth(got[:i]), got)
		}
	}
	snap := snapshot(&bus.Graph{Name: "accents", Start: "café",
		Nodes: []bus.Node{{ID: "café", Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"}}}, nil)
	if frame := RenderGraphFrame(snap, 80, 20, "", time.Unix(1100, 0)); !strings.Contains(frame, "café") {
		t.Errorf("the rendered DAG lost the combining mark of node cafe\\u0301:\n%s", StripAnsi(frame))
	}
}

// MUX-151 review: run-list columns align in terminal cells when the id,
// template and launcher hold wide characters — %-Ns padded by rune count, so a
// CJK template shifted every later column right by its extra cells. The
// STATE and RESULTS columns start at the same cell on a CJK row and an ASCII
// row (the control, laid out as before).
func TestRunListColumnsAlignInCells(t *testing.T) {
	rows := []RunListRow{
		{ID: "run-ascii", State: bus.GraphRunRunning, Template: "spec-to-pr", Total: 1, Results: "RESULT-A", LaunchedBy: "user"},
		{ID: "运行-漢字", State: bus.GraphRunComplete, Template: strings.Repeat("漢", 14), Total: 1, Results: "RESULT-B", LaunchedBy: "代理"},
	}
	frame := StripAnsi(RenderRunListFrame(rows, 300, 0))
	cellCol := func(marker string) []int {
		var cols []int
		for _, ln := range strings.Split(frame, "\n") {
			if idx := strings.Index(ln, marker); idx >= 0 {
				cols = append(cols, VisibleWidth(ln[:idx]))
			}
		}
		return cols
	}
	state := append(cellCol("running"), cellCol("complete")...)
	results := append(cellCol("RESULT-A"), cellCol("RESULT-B")...)
	if len(state) != 2 || state[0] != state[1] || len(results) != 2 || results[0] != results[1] {
		t.Errorf("columns misaligned in cells: STATE %v, RESULTS %v\n%s", state, results, frame)
	}
}

// TestRenderNodeDetails_WrapAndScroll pins the wrapped detail panel: long
// results wrap onto continuation lines instead of clipping, a small
// window hides the tail behind a ↓ marker (negative control), and
// overscroll clamps to the tail behind a ↑ marker without panicking.
func TestRenderNodeDetails_WrapAndScroll(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	snap.Statuses["build"].Output = strings.Repeat("head ", 30) + "TAIL-MARKER"

	full := StripAnsi(RenderNodeDetails(snap, 80, 0, frameClock, 0))
	if !strings.Contains(full, "TAIL-MARKER") {
		t.Errorf("unbounded panel must carry the wrapped tail:\n%s", full)
	}

	top := StripAnsi(RenderNodeDetails(snap, 80, 3, frameClock, 0))
	if strings.Contains(top, "TAIL-MARKER") || !strings.Contains(top, "↓") {
		t.Errorf("scroll 0 must show the head with a ↓ overflow marker:\n%s", top)
	}

	tail := StripAnsi(RenderNodeDetails(snap, 80, 3, frameClock, 5000))
	if !strings.Contains(tail, "TAIL-MARKER") || !strings.Contains(tail, "↑") {
		t.Errorf("overscroll must clamp to the tail with a ↑ marker:\n%s", tail)
	}
}

func TestRenderGraphFrame_StateGlyphs(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{
		"build": bus.GraphNodeDone, "test": bus.GraphNodeFailed, "review": bus.GraphNodePending,
	})
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	for _, want := range []string{"✓ build", "✗ test", "· review"} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame missing %q:\n%s", want, frame)
		}
	}
}

func TestRenderGraphFrame_EdgesDrawn(t *testing.T) {
	snap := snapshot(linearGraph(), nil)
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "─") || !strings.Contains(frame, "▶") {
		t.Errorf("expected box-drawing edges with arrowheads:\n%s", frame)
	}
}

// Fan-out to different rows needs vertical routing in the gutter.
func TestRenderGraphFrame_FanOutRoutesVertically(t *testing.T) {
	snap := snapshot(fanOutJoinGraph(), nil)
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "┐") && !strings.Contains(frame, "└") {
		t.Errorf("expected elbow glyphs for the fan-out:\n%s", frame)
	}
}

func TestRenderGraphFrame_LoopBadge(t *testing.T) {
	snap := snapshot(cappedLoopGraph(), nil)
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "↺ ×3") {
		t.Errorf("expected untraveled loop badge ↺ ×3:\n%s", frame)
	}

	snap.Run.EdgeFires[bus.EdgeFireKey(bus.Edge{From: "fix", To: "build", MaxIterations: 3})] = 2
	frame = StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "↺ 2×3") {
		t.Errorf("expected fired loop badge ↺ 2×3:\n%s", frame)
	}
}

// A loop capped by the active spec carries no number in the graph, yet is
// still a loop: badged, never laid out as a cycle edge.
func TestRenderGraphFrame_ActiveSpecLoopBadge(t *testing.T) {
	g := cappedLoopGraph()
	g.Edges[2] = bus.Edge{From: "fix", To: "build", MaxIterationsFromActiveSpec: true}
	frame := StripAnsi(RenderGraphFrame(snapshot(g, nil), 120, 40, "", frameClock))
	if !strings.Contains(frame, "↺ ×phases") {
		t.Errorf("expected the spec-tracking loop badge ↺ ×phases:\n%s", frame)
	}
}

// A waiting wait_human gate must be visually prominent: flag glyph.
func TestRenderGraphFrame_GateProminent(t *testing.T) {
	snap := snapshot(gateGraph(), map[string]string{
		"review": bus.GraphNodeDone, "gate": bus.GraphNodeWaiting,
	})
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "⚑ gate") {
		t.Errorf("expected prominent gate glyph ⚑:\n%s", frame)
	}
}

func TestRenderGraphFrame_SelectionCursor(t *testing.T) {
	snap := snapshot(linearGraph(), nil)
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "test", frameClock))
	if !strings.Contains(frame, "▶") {
		t.Errorf("expected selection cursor ▶:\n%s", frame)
	}
}

func TestRenderGraphFrame_Header(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	snap.Run.Intent = "ship the feature"
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	for _, want := range []string{"run-1", "[running]", "linear", "1/3 done", "ship the feature"} {
		if !strings.Contains(frame, want) {
			t.Errorf("header missing %q:\n%s", want, frame)
		}
	}
}

// MUX-182: the DAG header and the run list name who launched a run in the
// words the gate messages use, and an agent launch never reads as the user's.
func TestGraphScreensNameProvenance(t *testing.T) {
	for _, tc := range []struct{ actor, want, mustNot string }{
		{bus.ActorUser, "launched by: the user, by hand", "autonomous"},
		{"auto", "launched by: auto (autonomous)", "the user"},
		// An older run with no recorded creator still says so, on every surface.
		{"", "launched by: unrecorded", "the user"},
	} {
		snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
		snap.Run.CreatedBy = tc.actor
		frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
		if !strings.Contains(frame, tc.want) || strings.Contains(frame, tc.mustNot) {
			t.Errorf("DAG header for %q lacks %q (or carries %q):\n%s", tc.actor, tc.want, tc.mustNot, frame)
		}

		row := RunListRow{ID: "run-1", State: bus.GraphRunRunning, Template: "t", Total: 1,
			LaunchedBy: bus.DescribeRunCreator(tc.actor)}
		list := StripAnsi(RenderRunListFrame([]RunListRow{row}, 200, 0))
		cell := strings.TrimPrefix(tc.want, "launched by: ")
		if !strings.Contains(list, "LAUNCHED BY") || !strings.Contains(list, cell) || strings.Contains(list, tc.mustNot) {
			t.Errorf("run list for %q lacks %q (or carries %q):\n%s", tc.actor, cell, tc.mustNot, list)
		}
	}
}

// MUX-182 review should-fix: a spawned or long actor keeps its "(autonomous)"
// category in the LAUNCHED BY cell, and at pane widths that clip the column
// away the selected run's provenance still renders whole on its own line.
func TestRunListKeepsProvenanceCategory(t *testing.T) {
	for _, tc := range []struct{ actor, cell, mustNot string }{
		{"spawn-abcd1234", "spawn-abcd… (autonomous)", "the user"},
		{"research", "research (autonomous)", "the user"},
		{bus.ActorUnknown, "could not be established", "the user"},
		{bus.ActorUser, "the user, by hand", "autonomous"},
	} {
		desc := bus.DescribeRunCreator(tc.actor)
		if got := clampLaunchedBy(desc, launchedByWidth); got != tc.cell {
			t.Errorf("cell for %q = %q, want %q", tc.actor, got, tc.cell)
		}
		rows := []RunListRow{
			{ID: "other-run", State: bus.GraphRunComplete, Template: "t", Total: 1, LaunchedBy: bus.DescribeRunCreator(bus.ActorUser)},
			{ID: "1790262549-spec-to-pr-00360289", State: bus.GraphRunRunning, Template: "spec-to-pr", Total: 9, LaunchedBy: desc},
		}
		for _, w := range []int{80, 100, 120, 200} {
			frame := StripAnsi(RenderRunListFrame(rows, w, 1))
			if !strings.Contains(frame, "▸ launched by: "+desc) {
				t.Errorf("width %d: selected run for %q lacks its full provenance line:\n%s", w, tc.actor, frame)
			}
			for _, ln := range strings.Split(frame, "\n") {
				if strings.Contains(ln, "launched by:") && strings.Contains(ln, tc.mustNot) {
					t.Errorf("width %d: provenance line for %q carries %q: %q", w, tc.actor, tc.mustNot, ln)
				}
			}
		}
		if wide := StripAnsi(RenderRunListFrame(rows, 200, 1)); !strings.Contains(wide, tc.cell) {
			t.Errorf("width 200: LAUNCHED BY cell %q missing:\n%s", tc.cell, wide)
		}
	}
}

// Negative control: with no selection (--render-once passes -1) no
// provenance line renders, and a selection's line fits the height budget.
func TestRunListProvenanceLineOnlyForSelection(t *testing.T) {
	var rows []RunListRow
	for i := 0; i < 20; i++ {
		rows = append(rows, RunListRow{ID: fmt.Sprintf("run-%02d", i), Template: "t", State: bus.GraphRunComplete,
			LaunchedBy: bus.DescribeRunCreator("auto")})
	}
	if frame := StripAnsi(RenderRunListFrameH(rows, 200, 30, -1)); strings.Contains(frame, "▸ launched by:") {
		t.Errorf("no selection must render no provenance line:\n%s", frame)
	}
	for h := 12; h <= 30; h++ {
		plain := RenderRunListFrameH(rows, 200, h, -1)
		sel := RenderRunListFrameH(rows, 200, h, 10)
		if strings.Count(sel, "\n") > max(h, strings.Count(plain, "\n")) {
			t.Errorf("height %d: selected frame grew to %d lines (unselected %d)", h, strings.Count(sel, "\n"), strings.Count(plain, "\n"))
		}
	}
}

// The provenance line is counted in the header budget: a frame never grows
// past its height because of it.
func TestGraphHeaderProvenanceFitsHeight(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	snap.Run.Intent = "ship it"
	snap.Run.CreatedBy = "auto"
	for h := 10; h <= 30; h++ {
		frame := RenderGraphFrame(snap, 120, h, "", frameClock)
		if n := strings.Count(frame, "\n"); n > h {
			t.Errorf("height %d rendered %d lines", h, n)
		}
	}
}

// A finished run's elapsed time freezes at UpdatedAt — post-mortem frames
// must not keep counting.
func TestRenderGraphFrame_PostMortemElapsedFrozen(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{
		"build": bus.GraphNodeDone, "test": bus.GraphNodeDone, "review": bus.GraphNodeDone,
	})
	snap.Run.State = bus.GraphRunComplete // CreatedAt 1000, UpdatedAt 1060
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "1m0s") {
		t.Errorf("expected elapsed frozen at 1m0s (not %s):\n%s", frameClock.Sub(time.Unix(1000, 0)), frame)
	}
	if !strings.Contains(frame, "[complete]") {
		t.Errorf("expected complete state in header:\n%s", frame)
	}
}

// ── Fallback flat list ─────────────────────────────────────

// Width overflow now wraps at every shape (2026-09-18), so the fallback's
// state-ordering is pinned on the renderer directly rather than through a pane
// size that no longer reaches it.
func TestRenderGraphFrame_NarrowPaneFallsBack(t *testing.T) {
	snap := snapshot(fanOutJoinGraph(), map[string]string{
		"start": bus.GraphNodeDone, "worker-a": bus.GraphNodeFailed, "worker-b": bus.GraphNodeWaiting,
	})
	frame := StripAnsi(renderGraphFallback(snap, 30, 0, "", 0))
	if !strings.Contains(frame, "flat view") {
		t.Fatalf("expected fallback marker:\n%s", frame)
	}
	// Failed and waiting nodes must list before done ones.
	iFailed := strings.Index(frame, "worker-a")
	iWaiting := strings.Index(frame, "worker-b")
	iDone := strings.Index(frame, "start")
	if iFailed > iDone || iWaiting > iDone {
		t.Errorf("expected failed/waiting before done in fallback order:\n%s", frame)
	}
}

// A graph deeper than the pane (tall fan-out) must not render the grid — it
// has no scroll, so height overflow would clip. It scrolls the flow, and falls
// back to the flat list only when the pane is too short to scroll it.
func TestRenderGraphFrame_DeepGraphFallsBack(t *testing.T) {
	g := &bus.Graph{Name: "deep", Start: "start"}
	g.Nodes = append(g.Nodes, bus.Node{ID: "start", Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"})
	for _, id := range []string{"w1", "w2", "w3", "w4", "w5", "w6", "w7", "w8"} {
		g.Nodes = append(g.Nodes, bus.Node{ID: id, Type: bus.NodeSend, Role: "test", Action: "test", Message: "m"})
		g.Edges = append(g.Edges, bus.Edge{From: "start", To: id})
	}
	snap := snapshot(g, nil)

	frame := StripAnsi(RenderGraphFrame(snap, 200, 12, "", frameClock))
	if !strings.Contains(frame, flowNotice) || !strings.Contains(frame, "↓ +") {
		t.Fatalf("expected the flow to scroll on a short pane:\n%s", frame)
	}

	frame = StripAnsi(RenderGraphFrame(snap, 200, 6+flowMinRows-1, "", frameClock))
	if !strings.Contains(frame, "flat view") {
		t.Fatalf("expected fallback on a pane too short to scroll the flow:\n%s", frame)
	}

	frame = StripAnsi(RenderGraphFrame(snap, 200, 40, "", frameClock))
	if strings.Contains(frame, "flat view") {
		t.Errorf("tall pane must render the grid:\n%s", frame)
	}
}

func TestRenderGraphFrame_FallbackContainsEveryNode(t *testing.T) {
	snap := snapshot(fanOutJoinGraph(), nil)
	frame := StripAnsi(RenderGraphFrame(snap, 25, 40, "", frameClock))
	for _, id := range []string{"start", "worker-a", "worker-b", "barrier"} {
		if !strings.Contains(frame, id) {
			t.Errorf("fallback missing node %q:\n%s", id, frame)
		}
	}
}

// Missing status files (store mid-creation) must render as pending, not
// crash or vanish.
// TestRenderGraphFrame_NodeDetails pins the "what is actually being
// done" panel under the grid: a running node shows its dispatched
// instruction (intent expanded), a done node the FIRST line of its
// harvested result with its duration, every row names who runs it —
// and a pane too short for the panel drops it while the grid still
// renders (negative control).
func TestRenderGraphFrame_NodeDetails(t *testing.T) {
	g := linearGraph()
	g.Nodes[0].Message = "Run ./build.sh and report results"
	g.Nodes[1].Message = "Run tests for ${intent}"
	snap := snapshot(g, map[string]string{
		"build": bus.GraphNodeDone, "test": bus.GraphNodeRunning,
	})
	snap.Run.Intent = "MUX-109"
	snap.Statuses["build"].Output = "Build succeeded: exit 0\nnoise"
	snap.Statuses["build"].StartedAt = 1000
	snap.Statuses["build"].DoneAt = 1038
	snap.Statuses["test"].StartedAt = 1050

	frame := StripAnsi(RenderGraphFrame(snap, 160, 40, "", frameClock))
	if !strings.Contains(frame, "Build succeeded: exit 0") || strings.Contains(frame, "noise") {
		t.Errorf("done node must show its result's first line only:\n%s", frame)
	}
	if !strings.Contains(frame, "Run tests for MUX-109") {
		t.Errorf("running node must show its dispatched instruction, intent expanded:\n%s", frame)
	}
	if !strings.Contains(frame, "build:build") || !strings.Contains(frame, "test:test") {
		t.Errorf("each detail row must name who runs the node:\n%s", frame)
	}
	if !strings.Contains(frame, "38s") {
		t.Errorf("done node must show its duration:\n%s", frame)
	}

	// Wrap+scroll contract: a tight pane windows the panel instead of
	// dropping it; only under a 3-line budget does it drop entirely. Heights
	// are one row taller than before: the header always carries its
	// launched-by line now.
	windowed := StripAnsi(RenderGraphFrame(snap, 160, 13, "", frameClock))
	if !strings.Contains(windowed, "Build succeeded: exit 0") {
		t.Errorf("a tight pane must window the panel, not drop it:\n%s", windowed)
	}
	short := StripAnsi(RenderGraphFrame(snap, 160, 10, "", frameClock))
	if strings.Contains(short, "Run tests for MUX-109") {
		t.Error("panel must be dropped when fewer than 3 lines remain")
	}
	if !strings.Contains(short, "build") {
		t.Errorf("grid must still render without the panel:\n%s", short)
	}
}

// TestRenderGraphFrame_GateApproveHint pins the waiting gate's detail
// row: it hands the user the exact approve command.
func TestRenderGraphFrame_GateApproveHint(t *testing.T) {
	snap := snapshot(gateGraph(), map[string]string{
		"review": bus.GraphNodeDone, "gate": bus.GraphNodeWaiting,
	})
	frame := StripAnsi(RenderGraphFrame(snap, 160, 40, "", frameClock))
	if !strings.Contains(frame, "muxcode graph approve run-1 gate") {
		t.Errorf("waiting gate must show its approve command:\n%s", frame)
	}
}

func TestRenderGraphFrame_MissingStatusIsPending(t *testing.T) {
	snap := snapshot(linearGraph(), nil)
	snap.Statuses = map[string]*bus.GraphNodeStatus{} // no files at all
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	if !strings.Contains(frame, "· build") {
		t.Errorf("expected missing statuses to render pending:\n%s", frame)
	}
}

// TestRenderGraphFrame_ConditionBranchGlyph pins the DAG half of the
// MUX-133 rule. Three readings must stay distinct in one vocabulary: a
// condition that chose its false branch (done + failure outcome) draws
// the neutral ◇, a condition that could not be evaluated at all (failed)
// keeps the ✗ every broken node wears, and a condition that passed draws
// the ordinary ✓. Asserted on the stripped frame so the distinction
// survives without colour.
func TestRenderGraphFrame_ConditionBranchGlyph(t *testing.T) {
	condGraph := func() *bus.Graph {
		return &bus.Graph{
			Name: "cond-graph", Start: "cond",
			Nodes: []bus.Node{
				{ID: "cond", Type: bus.NodeCondition, Conditions: map[string]any{"env_set": "X"}},
				{ID: "after", Type: bus.NodeSend, Role: "test", Action: "test", Message: "go"},
			},
			Edges: []bus.Edge{{From: "cond", To: "after", Outcome: bus.OutcomeFailure}},
		}
	}

	frameWith := func(state, outcome string) string {
		snap := snapshot(condGraph(), map[string]string{"cond": state})
		snap.Statuses["cond"].Outcome = outcome
		return StripAnsi(RenderGraphFrame(snap, 120, 40, "", frameClock))
	}

	branched := frameWith(bus.GraphNodeDone, bus.OutcomeFailure)
	if !strings.Contains(branched, "◇ cond") {
		t.Errorf("false branch missing the ◇ branch glyph:\n%s", branched)
	}
	if strings.Contains(branched, "✗ cond") {
		t.Errorf("false branch still wears the failure glyph — the MUX-133 defect:\n%s", branched)
	}

	// Negative control: a condition that genuinely failed to evaluate is
	// a broken node and must stay readable as one.
	broken := frameWith(bus.GraphNodeFailed, bus.OutcomeFailure)
	if !strings.Contains(broken, "✗ cond") {
		t.Errorf("unevaluatable condition lost its failure glyph:\n%s", broken)
	}
	if strings.Contains(broken, "◇ cond") {
		t.Errorf("unevaluatable condition drawn as a branch — a broken predicate must not read as control flow:\n%s", broken)
	}

	// Negative control: the true branch is an ordinary success.
	passed := frameWith(bus.GraphNodeDone, bus.OutcomeSuccess)
	if !strings.Contains(passed, "✓ cond") {
		t.Errorf("passing condition lost its success glyph:\n%s", passed)
	}
	if strings.Contains(passed, "◇ cond") {
		t.Errorf("passing condition drawn as a branch — ◇ marks the false branch only:\n%s", passed)
	}
}

// Completed nodes rank last, so a short pane dropped them with no way
// back: the flat branch never received the scroll offset the DAG view
// already had (user report 2026-09-08). Scrolling must reach them.
func TestRenderGraphFallback_ScrollReachesCompletedNodes(t *testing.T) {
	g := fanOutJoinGraph()
	done := g.Nodes[0].ID
	snap := snapshot(g, map[string]string{done: bus.GraphNodeDone})

	const budget = 3 // header + a row + a notice: far fewer than the nodes
	top := StripAnsi(renderGraphFallback(snap, 120, budget, "", 0))
	if strings.Contains(top, done) {
		t.Fatalf("fixture must push the done node out of view, or scrolling proves nothing:\n%s", top)
	}
	if !strings.Contains(top, "↓") {
		t.Errorf("rows below the window must be announced:\n%s", top)
	}

	var reached bool
	for scroll := 1; scroll < len(g.Nodes)+2; scroll++ {
		f := StripAnsi(renderGraphFallback(snap, 120, budget, "", scroll))
		if strings.Contains(f, done) {
			reached = true
			if !strings.Contains(f, "↑") {
				t.Errorf("rows above the window must be announced at scroll %d:\n%s", scroll, f)
			}
			break
		}
	}
	if !reached {
		t.Errorf("no scroll offset revealed the completed node %q", done)
	}
}

// The window must follow the cursor: a selection outside it pulls it
// back, so moving the cursor never hides the row it points at.
func TestFlatWindowFollowsSelection(t *testing.T) {
	rows := make([]fallbackRow, 8)
	for i := range rows {
		rows[i] = fallbackRow{id: fmt.Sprintf("n%d", i), defIdx: i}
	}
	win, above, _ := flatWindow(rows, 3, 0, "n7")
	if len(win) == 0 {
		t.Fatal("window must not be empty")
	}
	if rowIndexOf(win, "n7") < 0 {
		t.Errorf("selection must be pulled into view, window=%v above=%d", win, above)
	}

	// Negative control: with no selection the window stays at the offset.
	win2, above2, _ := flatWindow(rows, 3, 0, "")
	if above2 != 0 || rowIndexOf(win2, "n0") < 0 {
		t.Errorf("unselected window must start at the top, got above=%d window=%v", above2, win2)
	}
}

// A held node is Done, so state alone paints the run's blocker as its most
// finished node: green tick, ranked below every pending row, clipped off a
// short pane. The user could not find what stopped the run (2026-09-04).
func TestRenderGraphFallback_HeldNodeLeadsAndIsMarked(t *testing.T) {
	g := fanOutJoinGraph()
	held := g.Nodes[len(g.Nodes)-1].ID // last in definition order: ranking alone must lift it

	plain := snapshot(g, map[string]string{held: bus.GraphNodeDone})
	base := StripAnsi(renderGraphFallback(plain, 120, 0, "", 0))
	if strings.Contains(base, "held") {
		t.Errorf("negative control: an unheld done node must not read as held:\n%s", base)
	}
	if rows := flatRows(base); len(rows) == 0 || strings.Contains(rows[0], held) {
		t.Errorf("negative control: a done node must not lead the list:\n%s", base)
	}

	snap := snapshot(g, map[string]string{held: bus.GraphNodeDone})
	snap.Held = map[string]bool{held: true}
	frame := StripAnsi(renderGraphFallback(snap, 120, 0, "", 0))
	if !strings.Contains(frame, "held") {
		t.Errorf("a held node must say so, not read as done:\n%s", frame)
	}
	rows := flatRows(frame)
	if len(rows) == 0 || !strings.Contains(rows[0], held) {
		t.Errorf("held node must lead the list, first row was %q:\n%s", firstRowOr(rows), frame)
	}
}

// The renderer took no height at all, so a graph taller than the pane spilled
// and the terminal kept whichever rows fit — the bottom ones, which the sort
// has already ranked least urgent.
func TestRenderGraphFallback_ClampsToBudgetKeepingBlocker(t *testing.T) {
	g := fanOutJoinGraph()
	held := g.Nodes[len(g.Nodes)-1].ID

	snap := snapshot(g, map[string]string{held: bus.GraphNodeDone})
	snap.Held = map[string]bool{held: true}

	const budget = 4 // header + 2 rows + notice: fewer than the 4 nodes, so it must truncate
	frame := StripAnsi(renderGraphFallback(snap, 120, budget, "", 0))

	if n := strings.Count(frame, "\n"); n > budget {
		t.Errorf("emitted %d lines on a budget of %d:\n%s", n, budget, frame)
	}
	if !strings.Contains(frame, "+2 more") {
		t.Errorf("a truncated list must name how many rows were dropped:\n%s", frame)
	}
	if !strings.Contains(frame, held) {
		t.Errorf("truncation dropped the blocker %q — the sort must keep it:\n%s", held, frame)
	}

	full := StripAnsi(renderGraphFallback(snap, 120, 0, "", 0))
	if strings.Contains(full, "more") {
		t.Errorf("negative control: an unbudgeted list must not claim truncation:\n%s", full)
	}
}

// Truncation keeps the most urgent rows, so a selection ranked below the cut
// vanished while staying selected — the confirm then named a node the list did
// not show, and you approved something off-screen (review catch 2026-09-04).
func TestRenderGraphFallback_KeepsSelectionVisible(t *testing.T) {
	g := fanOutJoinGraph()
	sel := g.Nodes[len(g.Nodes)-1].ID // ranks last: pending, latest defIdx

	snap := snapshot(g, map[string]string{g.Nodes[0].ID: bus.GraphNodeRunning})
	const budget = 4

	cut := StripAnsi(renderGraphFallback(snap, 120, budget, "", 0))
	if strings.Contains(cut, sel) {
		t.Fatalf("fixture must drop %q when unselected, else nothing here is tested:\n%s", sel, cut)
	}

	frame := StripAnsi(renderGraphFallback(snap, 120, budget, sel, 0))
	if !strings.Contains(frame, sel) {
		t.Errorf("selected row %q was truncated away — the cursor must stay on screen:\n%s", sel, frame)
	}
	if n := strings.Count(frame, "\n"); n > budget {
		t.Errorf("keeping the selection blew the budget: %d lines > %d:\n%s", n, budget, frame)
	}
	if !strings.Contains(frame, "more") {
		t.Errorf("rows were still dropped, so the notice must remain:\n%s", frame)
	}
}

// The smallest budget that shows anything leaves room for one line. Reserving
// it for the "+N more" count dropped every node row, hiding the cursor again at
// the boundary — the first fix guarded on shown>0 (review catch 2026-09-04).
func TestRenderGraphFallback_KeepsSelectionAtMinimumBudget(t *testing.T) {
	g := fanOutJoinGraph()
	sel := g.Nodes[len(g.Nodes)-1].ID

	snap := snapshot(g, map[string]string{g.Nodes[0].ID: bus.GraphNodeRunning})
	const budget = 2 // header + exactly one more line
	frame := StripAnsi(renderGraphFallback(snap, 120, budget, sel, 0))

	if !strings.Contains(frame, sel) {
		t.Errorf("selected row %q lost at the minimum budget:\n%s", sel, frame)
	}
	if n := strings.Count(frame, "\n"); n > budget {
		t.Errorf("emitted %d lines on a budget of %d:\n%s", n, budget, frame)
	}
	if strings.Contains(frame, "more") {
		t.Errorf("the notice must yield its line to the cursor, not share it:\n%s", frame)
	}
}

// flatRows returns the node rows of a flat-view frame, in render order.
func flatRows(frame string) []string {
	var rows []string
	seen := false
	for _, line := range strings.Split(frame, "\n") {
		if strings.Contains(line, "flat view") {
			seen = true
			continue
		}
		if seen && strings.TrimSpace(line) != "" {
			rows = append(rows, line)
		}
	}
	return rows
}

func firstRowOr(rows []string) string {
	if len(rows) == 0 {
		return "<none>"
	}
	return rows[0]
}
