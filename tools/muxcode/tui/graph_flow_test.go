package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// chainGraph is a linear chain of n send nodes s00, s01, … — long enough at
// n = 80 that its wrapped flow overflows any test pane.
func chainGraph(n int) *bus.Graph {
	g := &bus.Graph{Name: "chain", Start: "s00"}
	for i := 0; i < n; i++ {
		g.Nodes = append(g.Nodes, bus.Node{ID: fmt.Sprintf("s%02d", i), Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"})
		if i > 0 {
			g.Edges = append(g.Edges, bus.Edge{From: fmt.Sprintf("s%02d", i-1), To: fmt.Sprintf("s%02d", i)})
		}
	}
	return g
}

// A graph too tall for the pane keeps its left-to-right flow and scrolls it
// with the selection (user request 2026-12-16), instead of the urgency-sorted
// flat list that hid the epic loop's order. The flat layout is the negative
// control: the same pane under LayoutFlat must still give the list.
func TestTallGraphScrollsTheFlow(t *testing.T) {
	const w, h = 60, 16
	snap := snapshot(chainGraph(80), map[string]string{"s00": bus.GraphNodeDone})

	top := RenderGraphFrameH(snap, w, h, "", frameClock, 0, LayoutFlow)
	plain := StripAnsi(top)
	if !strings.Contains(plain, flowNotice) || strings.Contains(plain, "flat view") {
		t.Fatalf("a tall graph must scroll its flow, not flatten:\n%s", plain)
	}
	if i0, i1 := strings.Index(plain, "s00"), strings.Index(plain, "s01"); i0 < 0 || i1 < 0 || i0 > i1 {
		t.Errorf("the flow must keep step order, s00 before s01:\n%s", plain)
	}
	if !strings.Contains(plain, "↓ +") || strings.Contains(plain, "↑ +") {
		t.Errorf("an unselected flow starts at the top and announces what lies below:\n%s", plain)
	}
	if strings.Contains(plain, "s70") {
		t.Fatalf("fixture must push s70 out of the first window, or following the selection proves nothing:\n%s", plain)
	}
	assertLinesWithin(t, top, w, "flow frame")
	if n := strings.Count(top, "\n"); n > h {
		t.Errorf("flow frame is %d lines in a %d-line pane", n, h)
	}

	deep := StripAnsi(RenderGraphFrameH(snap, w, h, "s70", frameClock, 0, LayoutFlow))
	if !strings.Contains(deep, "▶ · s70") || !strings.Contains(deep, "↑ +") {
		t.Errorf("the flow must scroll to a selection below the window:\n%s", deep)
	}

	flat := StripAnsi(RenderGraphFrameH(snap, w, h, "", frameClock, 0, LayoutFlat))
	if !strings.Contains(flat, "flat view") || strings.Contains(flat, flowNotice) {
		t.Errorf("LayoutFlat must keep the flat list for the same pane:\n%s", flat)
	}
}

// LayoutFlat gives the flat list for a graph that fits too — as a grid in a
// wide pane, or wrapped in a narrow one (user catch 2026-12-16: v did nothing
// on a wrapped 55 run, because only the too-tall branch read the layout).
// LayoutFlow on the same pane is the negative control.
func TestFlatLayoutAppliesToGraphsThatFit(t *testing.T) {
	snap := snapshot(chainGraph(6), map[string]string{"s00": bus.GraphNodeDone})
	for _, tc := range []struct {
		name string
		w    int
	}{{"grid", 400}, {"wrap", 60}} {
		flow := StripAnsi(RenderGraphFrameH(snap, tc.w, 60, "", frameClock, 0, LayoutFlow))
		if strings.Contains(flow, "flat view") || strings.Contains(flow, flowNotice) {
			t.Fatalf("%s: fixture must fit the pane under flow, or it proves nothing:\n%s", tc.name, flow)
		}
		flat := StripAnsi(RenderGraphFrameH(snap, tc.w, 60, "", frameClock, 0, LayoutFlat))
		if !strings.Contains(flat, flatChosenNotice) || strings.Contains(flat, "too tall") {
			t.Errorf("%s: a chosen flat layout must give the flat list, not blame height:\n%s", tc.name, flat)
		}
	}
}

// chainUI is a GraphUI on the 80-node chain's DAG view in a w×h pane, with
// node sel selected.
func chainUI(w, h, sel int) *GraphUI {
	snap := snapshot(chainGraph(80), map[string]string{"s00": bus.GraphNodeDone})
	ui := &GraphUI{view: viewGraphDAG, snap: &snap, nodeIdx: sel,
		size: func() (int, int) { return w, h },
		now:  func() time.Time { return frameClock }}
	for _, n := range snap.Graph.Nodes {
		ui.order = append(ui.order, n.ID)
	}
	return ui
}

// , and . scroll a flow whose selection is set — the DAG view always has one
// (review 2026-12-16: the window snapped back over s00 on every frame). A new
// selection takes the window back.
func TestFlowScrollsAwayFromTheSelection(t *testing.T) {
	ui := chainUI(60, 16, 0)
	if top := StripAnsi(ui.render()); !strings.Contains(top, "s00 build") {
		t.Fatalf("fixture must show s00 before scrolling:\n%s", top)
	}
	ui.handleKey('.')
	ui.handleKey('.')
	down := StripAnsi(ui.render())
	if strings.Contains(down, "s00 build") || !strings.Contains(down, "↑ +") {
		t.Errorf(". must scroll the flow past the selected s00:\n%s", down)
	}
	ui.handleKey(',')
	ui.handleKey(',')
	if back := StripAnsi(ui.render()); !strings.Contains(back, "s00 build") {
		t.Errorf(", must scroll back up to s00:\n%s", back)
	}
	ui.handleKey('.')
	ui.handleKey('.')
	ui.handleKey('j')
	if ui.dagScroll != 0 || !strings.Contains(StripAnsi(ui.render()), "▶ · s01") {
		t.Errorf("moving the selection must bring the window back to it, scroll %d", ui.dagScroll)
	}
}

// Scrolling past an edge banks nothing: the first press back moves the frame
// (review 2026-12-16: three presses up at the top took three presses down
// before anything moved). The detail panel's tail is the same edge, downward.
func TestDAGScrollStopsAtTheFrameEdge(t *testing.T) {
	ui := chainUI(60, 16, 0)
	top := ui.render()
	for i := 0; i < 3; i++ {
		ui.handleKey(',')
	}
	if ui.dagScroll != 0 || ui.render() != top {
		t.Fatalf("scrolling up at the top must not move or bank, scroll %d", ui.dagScroll)
	}
	ui.handleKey('.')
	if ui.render() == top {
		t.Errorf("the first . after overscrolling up must move the flow")
	}

	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	panel := &GraphUI{view: viewGraphDAG, snap: &snap, order: []string{"build", "test", "review"},
		size: func() (int, int) { return 200, 60 }, now: func() time.Time { return frameClock }}
	for i := 0; i < 20; i++ {
		panel.handleKey('.')
	}
	if panel.dagScroll >= 20*dagScrollStep {
		t.Errorf("the detail panel banked every press of overscroll: scroll %d", panel.dagScroll)
	}
}

// The flow is laid out for the rows the footer leaves, so a deep selection —
// drawn at the window's bottom — and the marker below it survive render
// (review 2026-12-16: laid out for the full pane, the last two lines were cut).
func TestFlowSelectionSurvivesTheFooter(t *testing.T) {
	out := StripAnsi(chainUI(60, 16, 70).render())
	if !strings.Contains(out, "▶ · s70") || !strings.Contains(out, "↓ +") {
		t.Errorf("the selected s70 and the marker below it must be on screen:\n%s", out)
	}
	if !strings.Contains(out, "Flow/Flat Layout") {
		t.Errorf("the footer must still be drawn:\n%s", out)
	}
}

// v toggles the DAG view between flow and flat; elsewhere it does nothing.
func TestDAGViewVTogglesLayout(t *testing.T) {
	ui := &GraphUI{view: viewGraphDAG, dagScroll: 9}
	ui.handleKey('v')
	if ui.dagLayout != LayoutFlat || ui.dagScroll != 0 {
		t.Fatalf("v must switch to the flat list and reset the scroll, got layout %d scroll %d", ui.dagLayout, ui.dagScroll)
	}
	ui.handleKey('v')
	if ui.dagLayout != LayoutFlow {
		t.Errorf("a second v must return to the flow, got %d", ui.dagLayout)
	}

	runs := &GraphUI{view: viewGraphRuns}
	runs.handleKey('v')
	if runs.dagLayout != LayoutFlow {
		t.Errorf("v outside the DAG view must not change the layout")
	}
}

// The selected row is painted on the selection background across the whole
// pane, not just marked by a cursor glyph at the edge (user request
// 2026-12-16). Every other row is the negative control.
func TestFlatListHighlightsTheSelectedRow(t *testing.T) {
	const w = 80
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	out := renderGraphFallback(snap, w, 0, "test", 0)
	var sel, others int
	for _, ln := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(StripAnsi(ln), " test "):
			sel++
			if !strings.Contains(ln, SelBG) {
				t.Errorf("the selected row lacks the selection background: %q", ln)
			}
			if VisibleWidth(ln) != w {
				t.Errorf("the selected row's highlight must span the pane: %d cells, want %d", VisibleWidth(ln), w)
			}
		case strings.Contains(ln, SelBG):
			others++
			t.Errorf("an unselected row is highlighted: %q", StripAnsi(ln))
		}
	}
	if sel != 1 {
		t.Errorf("want one selected row, found %d:\n%s", sel, StripAnsi(out))
	}
}

// In the flow, only the selected node's cell carries the background.
func TestFlowHighlightsTheSelectedNode(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{})
	g := LayoutGraph(snap.Graph)
	labels, types := map[string]string{}, map[string]string{}
	for _, n := range snap.Graph.Nodes {
		labels[n.ID], types[n.ID] = n.ID, n.Type
	}
	lines, sel := wrappedLayerLines(g.Layers, labels, types, snap, "test", 200)
	if sel < 0 || !strings.Contains(lines[sel], SelBG+Yellow+Bold+"▶ test") {
		t.Fatalf("the selected node must sit on the selection background, line %d: %q", sel, strings.Join(lines, "|"))
	}
	if strings.Count(strings.Join(lines, "\n"), SelBG+Yellow) != 1 {
		t.Errorf("only the selected node may be highlighted: %q", strings.Join(lines, "|"))
	}
	if _, none := wrappedLayerLines(g.Layers, labels, types, snap, "", 200); none != -1 {
		t.Errorf("no selection must report line -1, got %d", none)
	}
}

// A color reset inside a highlighted row must not end the highlight there.
func TestHighlightSurvivesInnerResets(t *testing.T) {
	out := Highlight(Red+"a"+RST+" b", 6)
	if !strings.HasPrefix(out, SelBG) || !strings.HasSuffix(out, RST) {
		t.Errorf("the highlight must open with the background and close with a reset: %q", out)
	}
	if !strings.Contains(out, RST+SelBG) {
		t.Errorf("an inner reset must re-apply the background: %q", out)
	}
	if got := StripAnsi(out); got != "a b   " {
		t.Errorf("highlight changed the text or its padding: %q", got)
	}
}
