package tui

import (
	"strings"
	"testing"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

const (
	longRunID    = "1794951239-wide-fixture-532b1801"
	longTemplate = "/tmp/mux210-Ng3xAA/some/deeper/directory/wide.json"
)

func assertLinesWithin(t *testing.T, frame string, width int, what string) {
	t.Helper()
	for i, line := range strings.Split(StripAnsi(frame), "\n") {
		if w := VisibleWidth(line); w > width {
			t.Errorf("%s: line %d is %d cells, over %d: %q", what, i, w, width, line)
		}
	}
}

// lineWith returns the first colour-stripped line of frame containing sub.
func lineWith(frame, sub string) string {
	for _, line := range strings.Split(StripAnsi(frame), "\n") {
		if strings.Contains(line, sub) {
			return line
		}
	}
	return ""
}

// TestRenderGraphHeader_ClampsRunLine pins MUX-210's header clamp: a run line
// over the width — run id, state, graph path, progress; 114 cells here — fits,
// the path giving way first with its file name kept, the id, state and
// progress whole. The sibling whose run line fits is the negative control: it
// is rendered whole, with no ellipsis.
func TestRenderGraphHeader_ClampsRunLine(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	snap.Run.ID, snap.Run.Template = longRunID, longTemplate
	snap.Run.Intent = strings.Repeat("ship the feature ", 6)
	if full := VisibleWidth(lineWith(renderGraphHeader(snap, frameClock, 400), "[running]")); full <= 80 {
		t.Fatalf("precondition: the fixture's run line must overflow 80 cells, is %d", full)
	}
	header := renderGraphHeader(snap, frameClock, 80)
	assertLinesWithin(t, header, 80, "clamped header")
	run := lineWith(header, "[running]")
	for _, want := range []string{longRunID, "[running]", "1/3 done  2m0s", "…", "wide.json"} {
		if !strings.Contains(run, want) {
			t.Errorf("clamped run line lost %q: %q", want, run)
		}
	}

	fits := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	plain := StripAnsi(renderGraphHeader(fits, frameClock, 80))
	if !strings.Contains(plain, "  run-1  [running]  linear  1/3 done  2m0s\n") || strings.Contains(plain, "…") {
		t.Errorf("a run line that fits must be rendered whole:\n%s", plain)
	}
}

// At 60 cells — the width Phase 1 found the run line at 89 — the room left
// by state and progress cannot hold the id and any path, so the path is
// dropped and the id is cut from the right, keeping its timestamp.
func TestRenderGraphHeader_ClampsRunIDWhenPathCannotFit(t *testing.T) {
	snap := snapshot(linearGraph(), nil)
	snap.Run.ID, snap.Run.Template = longRunID, longTemplate
	header := renderGraphHeader(snap, frameClock, 60)
	assertLinesWithin(t, header, 60, "narrow header")
	run := lineWith(header, "[running]")
	if !strings.Contains(run, "1794951239") || !strings.Contains(run, "…") || !strings.Contains(run, "0/3 done") || strings.Contains(run, "wide.json") {
		t.Errorf("narrow run line must keep the id's head, the state and the progress, and drop the path: %q", run)
	}
}

// TestRenderGraphFrame_WrappedFrameFitsWidth is MUX-210's frame-level clamp: a
// graph wider than the pane wraps in step order — done before the failed node
// after it — with no flat-view notice, and no line of the frame, the header
// included, is wider than the pane.
func TestRenderGraphFrame_WrappedFrameFitsWidth(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone, "test": bus.GraphNodeFailed})
	snap.Run.ID, snap.Run.Template = longRunID, longTemplate
	if gridRow := VisibleWidth(lineWith(RenderGraphFrame(snap, 400, 40, "", frameClock), "✓ build")); gridRow <= 40 {
		t.Fatalf("precondition: the grid's node row must overflow 40 cells, is %d", gridRow)
	}
	frame := RenderGraphFrame(snap, 40, 40, "", frameClock)
	plain := StripAnsi(frame)
	if strings.Contains(plain, "flat view") {
		t.Fatalf("a too-wide graph with room to wrap must not fall back:\n%s", plain)
	}
	assertLinesWithin(t, frame, 40, "wrapped frame")
	if iDone, iFailed := strings.Index(plain, "✓ build"), strings.Index(plain, "✗ test"); iDone < 0 || iFailed < 0 || iDone > iFailed {
		t.Errorf("the wrap must keep step order, done before failed:\n%s", plain)
	}
}

// TestRenderGraphFrame_TallWrapFallsBackNamingHeight: a too-wide graph in a
// pane too short to wrap gives the flat list, which leads with the failed
// node, and its notice names height — never "wider", which wrapping answers.
func TestRenderGraphFrame_TallWrapFallsBackNamingHeight(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone, "test": bus.GraphNodeFailed})
	plain := StripAnsi(RenderGraphFrame(snap, 30, 9, "", frameClock))
	if !strings.Contains(plain, "(graph too tall — flat view)") || strings.Contains(plain, "wider") {
		t.Fatalf("a pane too short to wrap must fall back with the height notice:\n%s", plain)
	}
	_, list, _ := strings.Cut(plain, "flat view)\n")
	if first, _, _ := strings.Cut(list, "\n"); !strings.Contains(first, "test") {
		t.Errorf("the flat list must lead with the failed node, got %q:\n%s", first, plain)
	}
	assertLinesWithin(t, plain, 30, "fallback frame")
}
