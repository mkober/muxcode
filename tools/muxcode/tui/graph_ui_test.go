package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// scratchGraphSession creates an isolated bus session for run-store tests
// and removes it afterwards — nothing lands in a real session's store.
func scratchGraphSession(t *testing.T) string {
	t.Helper()
	// TUI actions represent the person at the keyboard, regardless of the
	// agent identity inherited by the test process. Use a named test approver
	// because BusActorVerified checks ancestry for literal "user" claims, and
	// this suite may run under an agent runtime.
	t.Setenv("AGENT_ROLE", "tui-approver")
	// Gate authority is read from fixed config paths — never the environment,
	// and never $MUXCODE_CONFIG, since a caller-chosen path is a caller-chosen
	// answer. So grant the approver by writing a REAL consulted path
	// (`.muxcode/config`, relative to the working directory) inside a scratch
	// directory, which also exercises the resolution production uses.
	// os.Chdir rather than t.Chdir: the module targets go1.22. The directory is
	// process-wide, so these tests must not run in parallel.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("chdir to scratch: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.MkdirAll(".muxcode", 0755); err != nil {
		t.Fatalf("create scratch .muxcode: %v", err)
	}
	if err := os.WriteFile(".muxcode/config", []byte("MUXCODE_GATE_AUTHORITY_ROLES=tui-approver\n"), 0644); err != nil {
		t.Fatalf("seed gate authority config: %v", err)
	}
	session := "tui-graph-" + strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		default:
			return '-'
		}
	}, t.Name())
	t.Cleanup(func() { os.RemoveAll(bus.BusDir(session)) })
	return session
}

func mustCreateRun(t *testing.T, session string, g *bus.Graph) *bus.GraphRun {
	t.Helper()
	oldAgent, hadAgent := os.LookupEnv("AGENT_ROLE")
	os.Setenv("AGENT_ROLE", "tui-fixture")
	defer func() {
		if hadAgent {
			os.Setenv("AGENT_ROLE", oldAgent)
		} else {
			os.Unsetenv("AGENT_ROLE")
		}
	}()
	run, err := bus.CreateGraphRun(session, g, g.Name, "test intent")
	if err != nil {
		t.Fatalf("CreateGraphRun: %v", err)
	}
	return run
}

func mustTransition(t *testing.T, session, runID, nodeID string, states ...string) {
	t.Helper()
	for _, s := range states {
		if err := bus.TransitionGraphNode(session, runID, nodeID, s, nil); err != nil {
			t.Fatalf("transition %s -> %s: %v", nodeID, s, err)
		}
	}
}

// ── Navigation state machine ───────────────────────────────

func TestGraphUI_NavigationStateMachine(t *testing.T) {
	session := scratchGraphSession(t)
	mustCreateRun(t, session, linearGraph())
	mustCreateRun(t, session, fanOutJoinGraph())

	ui := NewGraphUI(session, "")
	ui.refresh()
	if ui.view != viewGraphRuns {
		t.Fatalf("expected run list view, got %d", ui.view)
	}
	if len(ui.rows) != 2 {
		t.Fatalf("expected 2 runs, got %d", len(ui.rows))
	}

	ui.handleKey('j')
	if ui.runIdx != 1 {
		t.Errorf("j should move the run cursor, got %d", ui.runIdx)
	}
	ui.handleKey('k')
	if ui.runIdx != 0 {
		t.Errorf("k should move the run cursor back, got %d", ui.runIdx)
	}

	ui.handleKey(13) // Enter → DAG
	if ui.view != viewGraphDAG {
		t.Fatalf("Enter should open the DAG view, got %d", ui.view)
	}
	if ui.snap == nil || len(ui.order) == 0 {
		t.Fatal("DAG view must load a snapshot and a selection order")
	}

	ui.handleKey('j')
	if ui.nodeIdx != 1 {
		t.Errorf("j should move the node cursor, got %d", ui.nodeIdx)
	}

	ui.handleKey(13) // Enter → node detail
	if ui.view != viewGraphNode {
		t.Fatalf("Enter should open node detail, got %d", ui.view)
	}

	if got := ui.handleKey('q'); got != "" || ui.view != viewGraphDAG {
		t.Errorf("q from detail should return to DAG, got %q view %d", got, ui.view)
	}
	if got := ui.handleKey('q'); got != "" || ui.view != viewGraphRuns {
		t.Errorf("q from DAG should return to run list, got %q view %d", got, ui.view)
	}
	if got := ui.handleKey('q'); got != "quit" {
		t.Errorf("q from run list should quit, got %q", got)
	}
}

// Launched with an explicit run id, the DAG is the top level — q quits.
func TestGraphUI_DirectDAGQuits(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, linearGraph())

	ui := NewGraphUI(session, run.ID)
	ui.refresh()
	if ui.view != viewGraphDAG {
		t.Fatalf("expected DAG view on direct open, got %d", ui.view)
	}
	if got := ui.handleKey('q'); got != "quit" {
		t.Errorf("q from a directly-opened DAG should quit, got %q", got)
	}
}

// ── Tick refresh ───────────────────────────────────────────

// A store change must appear on the next refresh — this is what the 2s
// tick delivers in the live loop.
func TestGraphUI_RefreshPicksUpStoreChange(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, linearGraph())

	ui := NewGraphUI(session, run.ID)
	ui.refresh()
	frame := StripAnsi(RenderGraphFrame(*ui.snap, 120, 40, "", time.Now()))
	if !strings.Contains(frame, "◆ build") {
		t.Fatalf("expected the start node ready before transition:\n%s", frame)
	}

	mustTransition(t, session, run.ID, "build", bus.GraphNodeRunning)

	ui.refresh()
	frame = StripAnsi(RenderGraphFrame(*ui.snap, 120, 40, "", time.Now()))
	if !strings.Contains(frame, "● build") {
		t.Errorf("expected the transition visible after refresh:\n%s", frame)
	}
}

// ── Run list loader ────────────────────────────────────────

func TestLoadRunListRows_ProgressGateBadgeAndOrder(t *testing.T) {
	session := scratchGraphSession(t)
	first := mustCreateRun(t, session, linearGraph())
	second := mustCreateRun(t, session, gateGraph())

	// Runs created within the same second sort ambiguously — pin CreatedAt
	// so newest-first ordering is deterministic.
	first.CreatedAt = 100
	if err := bus.WriteGraphRun(session, first); err != nil {
		t.Fatalf("WriteGraphRun: %v", err)
	}
	second.CreatedAt = 200
	if err := bus.WriteGraphRun(session, second); err != nil {
		t.Fatalf("WriteGraphRun: %v", err)
	}

	// Drive the gated run to a waiting gate with one node done.
	mustTransition(t, session, second.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, second.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	rows := LoadRunListRows(session, time.Now())
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(rows))
	}
	if rows[0].ID != second.ID {
		t.Errorf("expected newest run first, got %s", rows[0].ID)
	}
	gated := rows[0]
	if !gated.GateWaiting {
		t.Error("expected the gate badge on the run holding a waiting gate")
	}
	if gated.Done != 1 || gated.Total != 3 {
		t.Errorf("expected progress 1/3, got %d/%d", gated.Done, gated.Total)
	}
	if rows[1].ID != first.ID || rows[1].GateWaiting {
		t.Errorf("expected the linear run second and unbadged, got %+v", rows[1])
	}
}

// A completed run renders as a post-mortem from persisted state.
func TestLoadGraphSnapshot_PostMortem(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, linearGraph())
	for _, n := range []string{"build", "test", "review"} {
		if n != "build" {
			mustTransition(t, session, run.ID, n, bus.GraphNodeReady)
		}
		mustTransition(t, session, run.ID, n, bus.GraphNodeRunning, bus.GraphNodeDone)
	}
	if err := bus.UpdateGraphRunState(session, run.ID, bus.GraphRunComplete); err != nil {
		t.Fatalf("UpdateGraphRunState: %v", err)
	}

	snap, err := LoadGraphSnapshot(session, run.ID)
	if err != nil {
		t.Fatalf("LoadGraphSnapshot: %v", err)
	}
	frame := StripAnsi(RenderGraphFrame(snap, 120, 40, "", time.Now()))
	for _, want := range []string{"[complete]", "✓ build", "✓ test", "✓ review", "3/3 done"} {
		if !strings.Contains(frame, want) {
			t.Errorf("post-mortem frame missing %q:\n%s", want, frame)
		}
	}
}

// TestPadLines pins the fixed-body invariant behind the pinned footer:
// short frames pad, tall frames truncate, exact frames pass through.
func TestPadLines(t *testing.T) {
	cases := []struct {
		in   string
		h    int
		want int
	}{
		{"a\nb", 5, 5},
		{"a\nb\nc\nd\ne\nf", 4, 4},
		{"a\nb\nc", 3, 3},
		{"a\nb\n\n", 4, 4},
	}
	for _, c := range cases {
		got := strings.Split(padLines(c.in, c.h), "\n")
		if len(got) != c.want {
			t.Errorf("padLines(%q, %d) = %d lines, want %d", c.in, c.h, len(got), c.want)
		}
	}
	if padLines("a\nb", 0) != "" {
		t.Error("h < 1 must return empty")
	}
}

// ── Render-once seam ───────────────────────────────────────

func TestGraphRenderOnce_EmptyRunList(t *testing.T) {
	session := scratchGraphSession(t)
	frame, err := GraphRenderOnce(session, "", 100)
	if err != nil {
		t.Fatalf("GraphRenderOnce: %v", err)
	}
	if !strings.Contains(StripAnsi(frame), "No graph runs") {
		t.Errorf("expected explicit empty state:\n%s", frame)
	}
}

func TestGraphRenderOnce_DAGAndUnknownRun(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, fanOutJoinGraph())

	frame, err := GraphRenderOnce(session, run.ID, 120)
	if err != nil {
		t.Fatalf("GraphRenderOnce: %v", err)
	}
	plain := StripAnsi(frame)
	for _, id := range []string{"start", "worker-a", "worker-b", "barrier"} {
		if !strings.Contains(plain, id) {
			t.Errorf("frame missing node %q:\n%s", id, plain)
		}
	}

	if _, err := GraphRenderOnce(session, "no-such-run", 120); err == nil {
		t.Error("expected an error for an unknown run id")
	}
}

// ── Template launcher ──────────────────────────────────────

func countRunDirs(t *testing.T, session string) int {
	t.Helper()
	entries, err := os.ReadDir(bus.GraphRunsDir(session))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			n++
		}
	}
	return n
}

// An invalid template is refused with the error rendered in place — and
// no run directory is ever created.
func TestGraphUI_InvalidTemplateRefusedBeforeRunDir(t *testing.T) {
	session := scratchGraphSession(t)
	ui := NewGraphLauncherUI(session)

	invalid := linearGraph()
	invalid.Edges = append(invalid.Edges, bus.Edge{From: "review", To: "build"}) // uncapped cycle
	ui.launchGraph(invalid, "broken", "")

	if ui.view != viewGraphTemplates {
		t.Errorf("expected the picker to stay after refusal, got view %d", ui.view)
	}
	if !strings.Contains(ui.tmplErr, "uncapped cycle") {
		t.Errorf("expected the validation error rendered in place, got %q", ui.tmplErr)
	}
	if n := countRunDirs(t, session); n != 0 {
		t.Errorf("expected no run directory created, found %d", n)
	}

	frame := StripAnsi(RenderTemplateListFrame(nil, 100, 0, ui.tmplErr))
	if !strings.Contains(frame, "validation failed") || !strings.Contains(frame, "uncapped cycle") {
		t.Errorf("expected the error in the picker frame:\n%s", frame)
	}
}

// A valid launch creates the run and lands in its DAG view.
func TestGraphUI_LaunchTransitionsToDAG(t *testing.T) {
	session := scratchGraphSession(t)
	ui := NewGraphLauncherUI(session)

	ui.launchGraph(linearGraph(), "linear", "ship it")
	if ui.view != viewGraphDAG {
		t.Fatalf("expected DAG view after launch, got %d", ui.view)
	}
	if ui.snap == nil || ui.snap.Run.Intent != "ship it" {
		t.Fatalf("expected the new run loaded with its intent, got %+v", ui.snap)
	}
	if n := countRunDirs(t, session); n != 1 {
		t.Errorf("expected exactly one run directory, found %d", n)
	}
}

func TestTemplateNeedsIntent(t *testing.T) {
	g := linearGraph()
	if TemplateNeedsIntent(g) {
		t.Error("plain messages must not demand an intent")
	}
	g.Nodes[0].Message = "do ${intent} now"
	if !TemplateNeedsIntent(g) {
		t.Error("${intent} in a message must demand the prompt")
	}
}

// specTemplateGraph is linearGraph carrying the placeholder that sends a
// template down the spec-derivation path. beginIntent is only reached in
// production when a template interpolates one (see the TemplateNeedsIntent
// guard at its call site), so a fixture without it tests an unreachable state.
func specTemplateGraph() *bus.Graph {
	g := linearGraph()
	g.Nodes[0].Message = "implement ${spec}"
	return g
}

// Needing an argument and that argument being a spec are different questions.
// Answering the second with the first is what fed pr-local-review a spec id.
func TestTemplateIntentIsSpec(t *testing.T) {
	g := linearGraph()
	g.Nodes[0].Message = "check out PR #${intent}"
	if !TemplateNeedsIntent(g) {
		t.Error("${intent} must still demand an argument")
	}
	if TemplateIntentIsSpec(g) {
		t.Error("${intent} promises nothing about content — pr-local-review uses it for a PR number")
	}
	g.Nodes[0].Message = "implement ${spec}"
	if !TemplateIntentIsSpec(g) {
		t.Error("${spec} names a spec and must drive derivation")
	}
}

// The intent prompt edits with printable keys and backspace, launches on
// Enter, and cancels back to the picker on Escape.
func TestGraphUI_IntentPromptFlow(t *testing.T) {
	session := scratchGraphSession(t)
	ui := NewGraphLauncherUI(session)
	ui.pendingGraph = linearGraph()
	ui.pendingTemplate = "linear"
	ui.view = viewGraphIntent

	for _, k := range []byte{'a', 'b', 'c', 127, 27} { // type abc, backspace, Escape
		ui.handleKey(k)
	}
	if ui.view != viewGraphTemplates {
		t.Fatalf("Escape should cancel to the picker, got view %d", ui.view)
	}
	if n := countRunDirs(t, session); n != 0 {
		t.Fatalf("cancel must not create a run, found %d", n)
	}

	ui.pendingGraph = linearGraph()
	ui.pendingTemplate = "linear"
	ui.view = viewGraphIntent
	for _, k := range []byte{'g', 'o', 13} { // type go, Enter
		ui.handleKey(k)
	}
	if ui.view != viewGraphDAG {
		t.Fatalf("Enter should launch into the DAG view, got %d", ui.view)
	}
	if ui.snap == nil || ui.snap.Run.Intent != "go" {
		t.Errorf("expected intent 'go' on the run, got %+v", ui.snap.Run)
	}
}

// specBranchRepo builds a git checkout on branch with one spec under
// docs/requirements/<dir>/ and points the session repo dir at it.
func specBranchRepo(t *testing.T, branch, dir, name, content string) string {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		base := []string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false", "-c", "core.hooksPath="}
		if out, err := exec.Command("git", append(base, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("checkout", "-q", "-b", branch)
	specDir := filepath.Join(root, "docs", "requirements", dir)
	if err := os.MkdirAll(specDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, name), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "spec")
	t.Setenv("MUXCODE_SESSION_REPO_DIR", root)
	return root
}

// scratchGraphSessionDir is scratchGraphSession with the bus dir created:
// the spec confirm writes the active-spec pointer there, which a live
// session's init provides but a scratch one must.
func scratchGraphSessionDir(t *testing.T) string {
	t.Helper()
	session := scratchGraphSession(t)
	if err := os.MkdirAll(bus.BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestRenderSpecConfirmFrame_States(t *testing.T) {
	spec := bus.BranchSpec{Branch: "MUX-7-x", Key: "MUX-7", Dir: "backlog",
		Path: "docs/requirements/backlog/MUX-7-x.md", Intent: "MUX-7 Seven — Phase 1: Go"}

	unset := StripAnsi(RenderSpecConfirmFrame("spec-to-pr", spec, bus.ActiveSpecRelation{}, "", 100))
	for _, want := range []string{"spec-to-pr", "MUX-7-x", spec.Path, spec.Intent, "(unset)", "sets it"} {
		if !strings.Contains(unset, want) {
			t.Errorf("unset frame missing %q:\n%s", want, unset)
		}
	}
	for _, absent := range []string{"switch", "completed/", "✗"} {
		if strings.Contains(unset, absent) {
			t.Errorf("unset frame must not show %q:\n%s", absent, unset)
		}
	}

	match := StripAnsi(RenderSpecConfirmFrame("t", spec, bus.ActiveSpecRelation{Current: spec.Path, Matches: true}, "", 100))
	if !strings.Contains(match, "unchanged") || strings.Contains(match, "switch") {
		t.Errorf("matching pointer must read unchanged, never switch:\n%s", match)
	}

	other := "docs/requirements/drafts/MUX-3-y.md"
	diff := StripAnsi(RenderSpecConfirmFrame("t", spec, bus.ActiveSpecRelation{Current: other}, "", 100))
	if !strings.Contains(diff, other) || !strings.Contains(diff, "switch") {
		t.Errorf("differing pointer must name the current spec and say it switches:\n%s", diff)
	}

	done := spec
	done.Dir = "completed"
	if f := StripAnsi(RenderSpecConfirmFrame("t", done, bus.ActiveSpecRelation{}, "", 100)); !strings.Contains(f, "completed/") || !strings.Contains(f, "verify") {
		t.Errorf("completed spec must be flagged:\n%s", f)
	}

	if f := StripAnsi(RenderSpecConfirmFrame("t", spec, bus.ActiveSpecRelation{}, "boom", 100)); !strings.Contains(f, "boom") {
		t.Errorf("error must render:\n%s", f)
	}
}

func TestRenderIntentPromptFrame_Hint(t *testing.T) {
	reason := "no active spec set"
	if f := StripAnsi(RenderIntentPromptFrame("linear", "", reason, true, 100)); !strings.Contains(f, reason) {
		t.Errorf("hint must render:\n%s", f)
	}
	if f := StripAnsi(RenderIntentPromptFrame("linear", "", "", true, 100)); strings.Contains(f, "no active spec") || !strings.Contains(f, "spec:") {
		t.Errorf("no hint means no reason line, prompt intact:\n%s", f)
	}
}

// Every value in the confirm frame is unbounded — a branch name, two
// repo paths, a derived intent — so all of them must wrap inside a
// narrow pane rather than running off the frame.
func TestRenderSpecConfirmFrame_ClampsToWidth(t *testing.T) {
	const width = 46
	spec := bus.BranchSpec{
		Branch: "MUX-144-wait-human-gate-openable-by-any-agent",
		Key:    "MUX-144", Dir: "drafts",
		Path:   "docs/requirements/drafts/MUX-144-wait-human-gate-openable-by-any-agent.md",
		Intent: "MUX-144 A `wait_human` Gate Is Openable by Any Agent, Unaudited — Phase 1: Pin the bypass",
	}
	active := bus.ActiveSpecRelation{Current: "docs/requirements/drafts/MUX-3-some-other-long-spec-name.md"}
	f := StripAnsi(RenderSpecConfirmFrame("spec-to-pr", spec, active, "a fairly long error message about a stale frame", width))
	for _, line := range strings.Split(f, "\n") {
		if len([]rune(line)) > width {
			t.Errorf("line overflows width %d (%d cols): %q", width, len([]rune(line)), line)
		}
	}
	for _, want := range []string{"branch:", "spec:", "derived:", "active:", "switch"} {
		if !strings.Contains(f, want) {
			t.Errorf("clamped frame lost %q:\n%s", want, f)
		}
	}
}

// The footer is appended outside the caller's padding, so "Enter/y Yes"
// survives a clamp that eats the frame. The pointer consequence, the
// completed/ warning and the error must survive it too — a confirm that
// invites a keypress without showing what confirming does is the exact
// surprise this frame exists to prevent.
func TestRenderSpecConfirmFrameH_KeepsConsequenceInShortPane(t *testing.T) {
	const h = 14
	spec := bus.BranchSpec{
		Branch: "MUX-144-wait-human-gate-openable-by-any-agent",
		Key:    "MUX-144", Dir: "completed",
		Path:   "docs/requirements/completed/MUX-144-wait-human-gate-openable-by-any-agent.md",
		Intent: "MUX-144 A `wait_human` Gate Is Openable by Any Agent, Unaudited — Phase 1: Pin the bypass",
	}
	active := bus.ActiveSpecRelation{Current: "docs/requirements/drafts/MUX-3-some-other-long-spec.md"}
	f := RenderSpecConfirmFrameH("spec-to-pr", spec, active, "stale frame — confirm again", 60, h)
	clamped := StripAnsi(padLines(f, h-3))
	for _, want := range []string{"active:", "switch", "completed/", "stale frame"} {
		if !strings.Contains(clamped, want) {
			t.Errorf("height clamp dropped consequence %q:\n%s", want, clamped)
		}
	}
}

// The case review named: at 46x14 the consequence block alone exceeds
// the body, so compacting context is not enough — the consequence must
// compact too rather than be truncated away.
func TestRenderSpecConfirmFrameH_ConsequenceSurvivesNarrowShortPane(t *testing.T) {
	const w, h = 46, 14
	spec := bus.BranchSpec{
		Branch: "MUX-144-wait-human-gate-openable-by-any-agent",
		Key:    "MUX-144", Dir: "completed",
		Path:   "docs/requirements/completed/MUX-144-wait-human-gate-openable-by-any-agent.md",
		Intent: "MUX-144 A `wait_human` Gate Is Openable by Any Agent, Unaudited — Phase 1: Pin the bypass",
	}
	active := bus.ActiveSpecRelation{Current: "docs/requirements/drafts/MUX-3-another-long-spec-name.md"}
	f := RenderSpecConfirmFrameH("spec-to-pr", spec, active, "stale frame — confirm again", w, h)
	clamped := StripAnsi(padLines(f, h-3))
	for _, line := range strings.Split(clamped, "\n") {
		if len([]rune(line)) > w {
			t.Errorf("line overflows width %d: %q", w, line)
		}
	}
	for _, want := range []string{"switches", "completed/", "stale frame"} {
		if !strings.Contains(clamped, want) {
			t.Errorf("consequence %q lost at %dx%d:\n%s", want, w, h, clamped)
		}
	}
}

// When even the compacted consequence cannot fit, the frame must say so
// rather than render a confirm that looks complete — the footer's
// "Enter/y Yes" is drawn outside this frame and stays visible.
func TestRenderSpecConfirmFrameH_TooShortSaysSo(t *testing.T) {
	spec := bus.BranchSpec{Branch: "b", Key: "MUX-7", Dir: "completed",
		Path: "docs/backlog/MUX-7-x.md", Intent: "MUX-7 Seven"}
	f := StripAnsi(RenderSpecConfirmFrameH("t", spec, bus.ActiveSpecRelation{Current: "docs/other.md"},
		"boom", 46, 8))
	if !strings.Contains(f, "too short") {
		t.Errorf("a pane that cannot show the consequence must say so:\n%s", f)
	}
}

// specConfirmUI builds a confirm-view UI at a fixed pane size, with a
// spec whose consequence cannot fit a short pane.
func specConfirmUI(w, h int) *GraphUI {
	return &GraphUI{
		view:            viewGraphSpecConfirm,
		pendingTemplate: "spec-to-pr",
		pendingSpec: bus.BranchSpec{
			Branch: "MUX-144-wait-human-gate-openable-by-any-agent",
			Key:    "MUX-144", Dir: "completed",
			Path:   "docs/requirements/completed/MUX-144-wait-human-gate-openable-by-any-agent.md",
			Intent: "MUX-144 A `wait_human` Gate Is Openable by Any Agent — Phase 1: Pin the bypass",
		},
		pendingActive: bus.ActiveSpecRelation{Current: "docs/requirements/drafts/MUX-3-another-long-spec.md"},
		size:          func() (int, int) { return w, h },
		now:           time.Now,
	}
}

// When the consequence cannot be shown, bare Enter must not launch — it
// is the keystroke already under the finger from the previous frame.
// An explicit y still launches, so a small pane is not a hard block.
func TestSpecConfirmEnterRefusedWhenConsequenceHidden(t *testing.T) {
	ui := specConfirmUI(46, 8)
	if !ui.specConfirmTruncated() {
		t.Fatal("fixture must be too short, or the test proves nothing")
	}
	ui.handleSpecConfirmKey(13)
	if ui.view != viewGraphSpecConfirm {
		t.Errorf("bare Enter must not leave the confirm when the consequence is hidden, view=%v", ui.view)
	}
	if !strings.Contains(ui.specErr, "press y") {
		t.Errorf("refusal must name the way through, got %q", ui.specErr)
	}
}

// Control for the refusal: at a size that shows the consequence, bare
// Enter must still be acted on. Without this, a handler that refused
// Enter always would pass the test above.
//
// The assertion is that the view LEAVES the confirm — a no-op handler
// leaves it in place and fails. The session has no active spec, so
// confirmBranchSpec re-resolves, finds none, and routes to the intent
// prompt; that transition is the observable proof Enter was acted on.
func TestSpecConfirmEnterAcceptedWhenConsequenceVisible(t *testing.T) {
	ui := specConfirmUI(100, 40)
	ui.session = "spec-confirm-control-" + t.Name()
	if ui.specConfirmTruncated() {
		t.Fatal("fixture must fit, or the control proves nothing")
	}
	ui.handleSpecConfirmKey(13)
	if ui.view == viewGraphSpecConfirm {
		t.Errorf("Enter must be acted on when the consequence is visible, view unchanged (specErr=%q)", ui.specErr)
	}
	if ui.view != viewGraphIntent {
		t.Errorf("no active spec must route to the intent prompt, got view=%v", ui.view)
	}
}

// Negative control for the budget: an unbudgeted frame must keep the
// wrapped context rows in full. Without this, a frame that always
// compacted would pass the test above.
func TestRenderSpecConfirmFrameH_UnbudgetedKeepsContext(t *testing.T) {
	spec := bus.BranchSpec{Branch: "MUX-7-x", Key: "MUX-7", Dir: "backlog",
		Path: "docs/backlog/MUX-7-x.md", Intent: "MUX-7 Seven"}
	f := StripAnsi(RenderSpecConfirmFrameH("t", spec, bus.ActiveSpecRelation{}, "", 100, 0))
	if strings.Contains(f, "…") {
		t.Errorf("unbudgeted frame must not compact:\n%s", f)
	}
	if !strings.Contains(f, "names a spec") {
		t.Errorf("unbudgeted frame must keep the question:\n%s", f)
	}
}

// Negative control for the wrap: values that fit must stay on their own
// single row, unbroken. Without this, a frame that wrapped everything to
// a narrow column would pass the clamp test above.
func TestRenderSpecConfirmFrame_ShortValuesDoNotWrap(t *testing.T) {
	spec := bus.BranchSpec{Branch: "MUX-7-x", Key: "MUX-7", Dir: "backlog",
		Path: "docs/backlog/MUX-7-x.md", Intent: "MUX-7 Seven"}
	f := StripAnsi(RenderSpecConfirmFrame("t", spec, bus.ActiveSpecRelation{}, "", 100))
	for _, whole := range []string{spec.Path, spec.Intent, spec.Branch} {
		if !strings.Contains(f, whole) {
			t.Errorf("value that fits must render unbroken, lost %q:\n%s", whole, f)
		}
	}
}

// The hint is built from repo contents, so its length is unbounded. A
// long one must wrap inside the pane and leave the input field intact —
// the live failure was a screen-wide path list running off the frame.
func TestRenderIntentPromptFrame_HintClampsToWidth(t *testing.T) {
	const width = 60
	var long strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&long, "docs/requirements/backlog/MUX-%d-some-slug.md, ", 100+i)
	}
	f := StripAnsi(RenderIntentPromptFrame("spec-to-pr", "", long.String(), true, width))
	for _, line := range strings.Split(f, "\n") {
		if len([]rune(line)) > width {
			t.Errorf("line overflows width %d (%d cols): %q", width, len([]rune(line)), line)
		}
	}
	if !strings.Contains(f, "spec:") {
		t.Errorf("input field must survive a long hint:\n%s", f)
	}
}

// Negative control for the wrap: a hint that fits must stay on one line.
// Without this, a renderer that wrapped everything to a narrow column
// would pass the clamp test above.
func TestRenderIntentPromptFrame_ShortHintDoesNotWrap(t *testing.T) {
	hint := "no active spec set"
	f := StripAnsi(RenderIntentPromptFrame("spec-to-pr", "", hint, true, 100))
	var found int
	for _, line := range strings.Split(f, "\n") {
		if strings.Contains(line, "no active spec") {
			found++
		}
	}
	if found != 1 {
		t.Errorf("short hint must occupy exactly one line, got %d:\n%s", found, f)
	}
	if !strings.Contains(f, hint) {
		t.Errorf("short hint must render unbroken:\n%s", f)
	}
}

// The caller pads from the bottom, so an overlong hint costs the input
// field first — a prompt with no visible way to answer it. The frame is
// clamped exactly as GraphUI.render clamps it.
func TestRenderIntentPromptFrameH_KeepsInputInShortPane(t *testing.T) {
	const h = 14
	var long strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&long, "docs/requirements/backlog/MUX-%d-some-slug.md, ", 100+i)
	}
	f := RenderIntentPromptFrameH("spec-to-pr", "", long.String(), true, 60, h)
	clamped := StripAnsi(padLines(f, h-3))
	if !strings.Contains(clamped, "spec:") {
		t.Errorf("input field must survive the height clamp:\n%s", clamped)
	}
	if !strings.Contains(clamped, "more") {
		t.Errorf("elided hint must name what it dropped:\n%s", clamped)
	}
}

// Negative control for the budget: unbudgeted (height <= 0) must elide
// nothing. Without this, a frame that always elided would pass the
// clamp test above.
func TestRenderIntentPromptFrameH_UnbudgetedKeepsWholeHint(t *testing.T) {
	hint := "in progress: MUX-144\nbacklog: MUX-008  MUX-010"
	f := StripAnsi(RenderIntentPromptFrameH("spec-to-pr", "", hint, true, 100, 0))
	for _, want := range []string{"MUX-144", "MUX-008", "MUX-010"} {
		if !strings.Contains(f, want) {
			t.Errorf("unbudgeted frame dropped %s:\n%s", want, f)
		}
	}
	if strings.Contains(f, "more") {
		t.Errorf("unbudgeted frame must not elide:\n%s", f)
	}
}

// specGroupLine must name the elided count: a truncated list that looks
// complete sends the reader hunting for an id that is not shown.
func TestSpecGroupLineCapsAndNamesRemainder(t *testing.T) {
	keys := make([]string, specSuggestLimit+5)
	for i := range keys {
		keys[i] = fmt.Sprintf("MUX-%d", 100+i)
	}
	line := specGroupLine("backlog", keys)
	if !strings.Contains(line, "(+5 more)") {
		t.Errorf("elided count must be named: %q", line)
	}
	if strings.Contains(line, keys[specSuggestLimit]) {
		t.Errorf("capped list must not render past the limit: %q", line)
	}
	if !strings.Contains(line, keys[0]) || !strings.Contains(line, "backlog:") {
		t.Errorf("group must render its label and first id: %q", line)
	}
	if specGroupLine("backlog", nil) != "" {
		t.Errorf("empty group must render nothing")
	}
}

// A template whose argument is a PR number must not be asked for a spec by
// name. The negative half is the point: the spec wording has to be absent,
// not merely the generic wording present.
func TestRenderIntentPromptFrame_NonSpecWording(t *testing.T) {
	f := StripAnsi(RenderIntentPromptFrame("pr-local-review", "", "", false, 100))
	if !strings.Contains(f, "argument:") {
		t.Errorf("non-spec prompt must label the field generically:\n%s", f)
	}
	if strings.Contains(f, "spec:") || strings.Contains(f, "needs a spec") {
		t.Errorf("non-spec prompt must not ask for a spec:\n%s", f)
	}
}

// No active spec → the free-text prompt opens WITH the reason. A blank
// fallback would leave the user guessing why nothing was derived.
func TestGraphUI_BeginIntentFallsBackWithReason(t *testing.T) {
	t.Setenv("MUXCODE_SESSION_REPO_DIR", t.TempDir()) // no specs, no pointer
	session := scratchGraphSession(t)
	ui := NewGraphLauncherUI(session)
	ui.beginIntent("linear", specTemplateGraph())
	if ui.view != viewGraphIntent {
		t.Fatalf("expected the spec prompt, got view %d", ui.view)
	}
	if ui.intentHint == "" {
		t.Error("fallback must say why nothing was derived")
	}
	if n := countRunDirs(t, session); n != 0 {
		t.Errorf("beginIntent must not create a run, found %d", n)
	}
}

// A template whose argument is not a spec must never be offered the active spec
// to confirm: accepting there runs `gh pr checkout` on a spec id. The pointer is
// deliberately set, so a fix that only fell back when none existed fails here.
func TestGraphUI_BeginIntentSkipsSpecConfirmForNonSpecTemplate(t *testing.T) {
	specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	session := scratchGraphSessionDir(t)
	if err := bus.WriteActiveSpec(session, filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")); err != nil {
		t.Fatal(err)
	}
	g := linearGraph()
	g.Nodes[0].Message = "check out PR #${intent}"

	ui := NewGraphLauncherUI(session)
	ui.beginIntent("pr-local-review", g)

	if ui.view != viewGraphIntent {
		t.Fatalf("view %d, want the argument prompt — a non-spec template must not confirm the active spec", ui.view)
	}
	if ui.intentHint != "" {
		t.Errorf("hint %q — nothing failed to derive, so there is nothing to explain", ui.intentHint)
	}
}

// Negative control for the skip: the same pointer, and a spec-driven template
// still derives and confirms it.
func TestGraphUI_BeginIntentConfirmsSpecForSpecTemplate(t *testing.T) {
	specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	session := scratchGraphSessionDir(t)
	if err := bus.WriteActiveSpec(session, filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")); err != nil {
		t.Fatal(err)
	}
	g := linearGraph()
	g.Nodes[0].Message = "implement ${spec}"

	ui := NewGraphLauncherUI(session)
	ui.beginIntent("spec-to-pr", g)

	if ui.view != viewGraphSpecConfirm {
		t.Fatalf("view %d, want the spec confirm — spec templates must still derive", ui.view)
	}
}

// A spec confirm abandoned mid-launch must not arm the next one. pendingSpec.Path
// gates the prompt's launch path, so a leftover would hand a spec id to a template
// whose argument is a PR number — the early return skips the assignment that used
// to overwrite it.
func TestGraphUI_BeginIntentClearsStaleSpecOnNonSpecTemplate(t *testing.T) {
	specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	session := scratchGraphSessionDir(t)
	if err := bus.WriteActiveSpec(session, filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")); err != nil {
		t.Fatal(err)
	}
	ui := NewGraphLauncherUI(session)

	ui.beginIntent("spec-to-pr", specTemplateGraph())
	if ui.pendingSpec.Path == "" {
		t.Fatal("fixture never armed a spec confirm — the staleness this pins cannot arise")
	}

	g := linearGraph()
	g.Nodes[0].Message = "check out PR #${intent}"
	ui.beginIntent("pr-local-review", g)

	if ui.pendingSpec.Path != "" {
		t.Errorf("pendingSpec %q survived into a non-spec launch", ui.pendingSpec.Path)
	}
	if ui.pendingActive.Current != "" {
		t.Errorf("pendingActive %q survived into a non-spec launch", ui.pendingActive.Current)
	}
}

// The active spec supplies the launch: Escape cancels without touching
// anything, e edits the derived text, Enter launches with it. The branch
// is not consulted — the fixture's branch names MUX-7 while the pointer
// names MUX-3, and the run must follow the pointer.
func TestGraphUI_SpecConfirmFlow(t *testing.T) {
	specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	session := scratchGraphSessionDir(t)
	ui := NewGraphLauncherUI(session)
	want := filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")
	if err := bus.WriteActiveSpec(session, want); err != nil {
		t.Fatal(err)
	}

	ui.beginIntent("linear", specTemplateGraph())
	if ui.view != viewGraphSpecConfirm || ui.pendingSpec.Path != want {
		t.Fatalf("expected the spec confirm for %s, got view %d spec %+v", want, ui.view, ui.pendingSpec)
	}

	ui.handleKey(27) // Escape
	if ui.view != viewGraphTemplates || countRunDirs(t, session) != 0 || bus.ReadActiveSpec(session) != want {
		t.Fatalf("cancel must return to the picker, create no run, leave the pointer alone (view %d, pointer %q)", ui.view, bus.ReadActiveSpec(session))
	}

	ui.beginIntent("linear", specTemplateGraph())
	ui.handleKey('e')
	if ui.view != viewGraphIntent || !strings.Contains(string(ui.intentInput), "MUX-7 Seven") || !strings.Contains(string(ui.intentInput), "Phase 1") {
		t.Fatalf("e must open the editor pre-filled with the derived text, got view %d input %q", ui.view, string(ui.intentInput))
	}

	ui.beginIntent("linear", specTemplateGraph())
	ui.handleKey(13) // Enter
	if ui.view != viewGraphDAG {
		t.Fatalf("Enter must launch, got view %d", ui.view)
	}
	if ui.snap == nil || !strings.Contains(ui.snap.Run.Intent, "MUX-7 Seven — Phase 1: Go") {
		t.Fatalf("run must carry the spec-derived text, got %+v", ui.snap)
	}
	if got := bus.ReadActiveSpec(session); got != want {
		t.Fatalf("launching must leave the pointer as-is, got %q", got)
	}
}

// The pointer, not the branch, decides. The fixture's branch names MUX-7
// throughout; pointing the session at a different spec must move the run
// with it — the branch-derived launcher could not do this, and refused
// instead (MUX-143).
func TestGraphUI_SpecConfirmFollowsPointerNotBranch(t *testing.T) {
	root := specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	other := filepath.Join("docs", "requirements", "drafts", "MUX-3-y.md")
	if err := os.MkdirAll(filepath.Join(root, "docs", "requirements", "drafts"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, other), []byte("# Three\n### Phase 2: Other\n- [ ] step\n"), 0644); err != nil {
		t.Fatal(err)
	}
	session := scratchGraphSessionDir(t)
	if err := bus.WriteActiveSpec(session, other); err != nil {
		t.Fatal(err)
	}
	ui := NewGraphLauncherUI(session)
	ui.beginIntent("linear", specTemplateGraph())
	if ui.view != viewGraphSpecConfirm || ui.pendingSpec.Path != other {
		t.Fatalf("confirm must name the pointer's spec %s, got view %d spec %+v", other, ui.view, ui.pendingSpec)
	}
	ui.handleKey(13)
	if ui.snap == nil || !strings.Contains(ui.snap.Run.Intent, "MUX-3 Three — Phase 2: Other") {
		t.Fatalf("run must follow the pointer, not the branch, got %+v", ui.snap)
	}
}

// The edit key must not be a bypass: an intent edited after the branch
// confirm still sets the active spec the frame promised, and the editor
// says so. Escape from the editor drops the branch spec, so a later plain
// launch sets nothing (negative control).
func TestGraphUI_SpecConfirmEditPathKeepsPointer(t *testing.T) {
	specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	session := scratchGraphSessionDir(t)
	ui := NewGraphLauncherUI(session)
	want := filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")
	if err := bus.WriteActiveSpec(session, want); err != nil {
		t.Fatal(err)
	}

	ui.beginIntent("linear", specTemplateGraph())
	ui.handleKey('e')
	for _, k := range []byte(" plus") {
		ui.handleKey(k)
	}
	ui.handleKey(13)
	if ui.view != viewGraphDAG || ui.snap == nil || !strings.HasSuffix(ui.snap.Run.Intent, "Phase 1: Go plus") {
		t.Fatalf("edited text must launch, got view %d run %+v", ui.view, ui.snap)
	}
	if got := bus.ReadActiveSpec(session); got != want {
		t.Fatalf("edit path must leave the active spec intact, got %q", got)
	}

	// Negative control: with the pointer cleared there is nothing to
	// confirm, so the launcher must fall to the prompt rather than
	// resurrecting the branch spec.
	if err := bus.ClearActiveSpec(session); err != nil {
		t.Fatal(err)
	}
	ui.beginIntent("linear", specTemplateGraph())
	if ui.view != viewGraphIntent || ui.pendingSpec.Path != "" {
		t.Fatalf("a cleared pointer must drop to the prompt with no spec, got view %d spec %+v", ui.view, ui.pendingSpec)
	}
	for _, k := range []byte{'g', 'o', 13} {
		ui.handleKey(k)
	}
	if ui.view != viewGraphDAG || bus.ReadActiveSpec(session) != "" {
		t.Fatalf("a plain launch must set nothing, got view %d pointer %q", ui.view, bus.ReadActiveSpec(session))
	}
}

// The confirm re-checks the branch at the keypress: a checkout that moved
// after the frame was drawn must not launch against the stale spec.
func TestGraphUI_SpecConfirmRechecksPointerClearedAtKeypress(t *testing.T) {
	specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	session := scratchGraphSessionDir(t)
	want := filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")
	if err := bus.WriteActiveSpec(session, want); err != nil {
		t.Fatal(err)
	}
	ui := NewGraphLauncherUI(session)
	ui.beginIntent("linear", specTemplateGraph())
	if ui.view != viewGraphSpecConfirm {
		t.Fatalf("expected the spec confirm, got view %d", ui.view)
	}

	if err := bus.ClearActiveSpec(session); err != nil {
		t.Fatal(err)
	}
	ui.handleKey(13)
	if ui.view != viewGraphIntent || ui.intentHint == "" {
		t.Fatalf("a pointer cleared under the frame must drop to the prompt with a reason, got view %d hint %q", ui.view, ui.intentHint)
	}
	if countRunDirs(t, session) != 0 || bus.ReadActiveSpec(session) != "" {
		t.Error("stale confirm must neither launch nor re-set the pointer")
	}
}

// The confirm also re-checks the active pointer: one that changed under
// the frame re-renders with the new consequence and asks again — the
// stale "(unset) → sets it" must not silently become a switch.
func TestGraphUI_SpecConfirmRechecksPointerAtKeypress(t *testing.T) {
	root := specBranchRepo(t, "MUX-7-x", "backlog", "MUX-7-x.md", "# Seven\n### Phase 1: Go\n- [ ] step\n")
	first := filepath.Join("docs", "requirements", "backlog", "MUX-7-x.md")
	other := filepath.Join("docs", "requirements", "drafts", "MUX-3-y.md")
	if err := os.MkdirAll(filepath.Join(root, "docs", "requirements", "drafts"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, other), []byte("# Three\n### Phase 2: Other\n- [ ] step\n"), 0644); err != nil {
		t.Fatal(err)
	}
	session := scratchGraphSessionDir(t)
	if err := bus.WriteActiveSpec(session, first); err != nil {
		t.Fatal(err)
	}
	ui := NewGraphLauncherUI(session)
	ui.beginIntent("linear", specTemplateGraph())

	if err := bus.WriteActiveSpec(session, other); err != nil {
		t.Fatal(err)
	}
	ui.handleKey(13)
	if ui.view != viewGraphSpecConfirm || ui.specErr == "" || ui.pendingSpec.Path != other {
		t.Fatalf("changed pointer must re-render the confirm against the new spec, got view %d err %q spec %+v", ui.view, ui.specErr, ui.pendingSpec)
	}
	if countRunDirs(t, session) != 0 || bus.ReadActiveSpec(session) != other {
		t.Fatal("stale confirm must neither launch nor rewrite the pointer")
	}

	ui.handleKey(13) // the frame now holds — proceeds against the new spec
	if ui.view != viewGraphDAG || bus.ReadActiveSpec(session) != other {
		t.Fatalf("re-confirm must launch and leave the pointer, got view %d pointer %q", ui.view, bus.ReadActiveSpec(session))
	}
	if ui.snap == nil || !strings.Contains(ui.snap.Run.Intent, "MUX-3 Three") {
		t.Fatalf("re-confirm must launch against the NEW spec, got %+v", ui.snap)
	}
}

func TestRenderTemplateListFrame_TiersAndEmpty(t *testing.T) {
	infos := []bus.GraphTemplateInfo{
		{Name: "coding-pr", Source: "builtin", Description: "code, test, PR"},
		{Name: "custom", Source: "project", Description: "local flow"},
	}
	frame := StripAnsi(RenderTemplateListFrame(infos, 100, 1, ""))
	for _, want := range []string{"coding-pr", "builtin", "code, test, PR", "custom", "project", "▸"} {
		if !strings.Contains(frame, want) {
			t.Errorf("picker frame missing %q:\n%s", want, frame)
		}
	}

	empty := StripAnsi(RenderTemplateListFrame(nil, 100, 0, ""))
	if !strings.Contains(empty, "No graph templates") {
		t.Errorf("expected explicit empty state:\n%s", empty)
	}
}

// ── Gate queue and actions ─────────────────────────────────

// nonMutatingGateGraph gates only ordinary sends — no commit/Atlassian
// node downstream, so its approval must not carry the mutation flag.
func nonMutatingGateGraph() *bus.Graph {
	return &bus.Graph{
		Name:  "gated-benign",
		Start: "start",
		Nodes: []bus.Node{
			{ID: "start", Type: bus.NodeSend, Role: "test", Action: "test", Message: "m"},
			{ID: "gate", Type: bus.NodeWaitHuman, Message: "release the verify step?"},
			{ID: "after", Type: bus.NodeSend, Role: "analyze", Action: "analyze", Message: "m"},
		},
		Edges: []bus.Edge{
			{From: "start", To: "gate"},
			{From: "gate", To: "after"},
		},
	}
}

func approvalMarkerPath(session, runID string) string {
	return nodeApprovalMarkerPath(session, runID, "gate")
}

func nodeApprovalMarkerPath(session, runID, nodeID string) string {
	return bus.GraphRunDir(session, runID) + "/approvals/" + nodeID + ".approved"
}

func TestGateDownstream_ImpactAndMutationFlag(t *testing.T) {
	impacts, mutating := GateDownstream(gateGraph(), "gate")
	if !mutating {
		t.Error("commit node downstream must set the mutation flag")
	}
	if len(impacts) != 1 || impacts[0].NodeID != "ship" || !impacts[0].Mutating {
		t.Errorf("expected the ship node flagged mutating, got %+v", impacts)
	}

	impacts, mutating = GateDownstream(nonMutatingGateGraph(), "gate")
	if mutating {
		t.Error("plain sends downstream must not set the mutation flag")
	}
	if len(impacts) != 1 || impacts[0].NodeID != "after" || impacts[0].Mutating {
		t.Errorf("expected one benign impact, got %+v", impacts)
	}
}

// A halt gate's approval re-sends the halted node itself, so a halted terminal
// commit node must list itself and warn — GateDownstream alone lists nothing.
// Control: a halted plain send lists itself without the mutation flag.
func TestHaltGateImpact_IncludesTheRetriedNode(t *testing.T) {
	if impacts, mutating := GateDownstream(gateGraph(), "ship"); len(impacts) != 0 || mutating {
		t.Fatalf("fixture: ship must be terminal, got %+v %v", impacts, mutating)
	}
	impacts, mutating := HaltGateImpact(gateGraph(), "ship")
	if !mutating || len(impacts) != 1 || impacts[0].NodeID != "ship" || !impacts[0].Mutating {
		t.Errorf("halted commit node: %+v mutating=%v, want ship flagged mutating", impacts, mutating)
	}
	impacts, mutating = HaltGateImpact(nonMutatingGateGraph(), "after")
	if mutating || len(impacts) != 1 || impacts[0].NodeID != "after" || impacts[0].Mutating {
		t.Errorf("halted plain send: %+v mutating=%v, want after listed, not mutating", impacts, mutating)
	}
}

func TestGatesRearmedByRetry(t *testing.T) {
	g := gateGraph()
	if got := GatesRearmedByRetry(g, "review"); len(got) != 1 || got[0] != "gate" {
		t.Errorf("retry upstream of the gate must re-arm it, got %v", got)
	}
	if got := GatesRearmedByRetry(g, "gate"); len(got) != 1 || got[0] != "gate" {
		t.Errorf("retry at the gate must re-arm it, got %v", got)
	}
	if got := GatesRearmedByRetry(g, "ship"); len(got) != 0 {
		t.Errorf("retry downstream of the gate must not re-arm it, got %v", got)
	}
}

// The queue spans all in-flight runs, reads the frozen run definitions
// (no template file for these graphs exists anywhere on disk), and flags
// only the gate whose downstream mutates.
func TestLoadPendingGates_CrossRunAndFlags(t *testing.T) {
	session := scratchGraphSession(t)
	mutRun := mustCreateRun(t, session, gateGraph())
	benignRun := mustCreateRun(t, session, nonMutatingGateGraph())

	mustTransition(t, session, mutRun.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, mutRun.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)
	mustTransition(t, session, benignRun.ID, "start", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, benignRun.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	gates := LoadPendingGates(session, time.Now().Add(30*time.Second))
	if len(gates) != 2 {
		t.Fatalf("expected 2 gates across runs, got %d", len(gates))
	}
	byRun := map[string]PendingGate{}
	for _, g := range gates {
		byRun[g.RunID] = g
		if g.Waiting <= 0 {
			t.Errorf("expected a positive elapsed wait, got %v", g.Waiting)
		}
	}
	if !byRun[mutRun.ID].Mutating {
		t.Error("the commit-downstream gate must carry the mutation flag")
	}
	if byRun[benignRun.ID].Mutating {
		t.Error("the benign gate must not carry the mutation flag")
	}
	if byRun[benignRun.ID].Prompt != "release the verify step?" {
		t.Errorf("expected the node's approval prompt, got %q", byRun[benignRun.ID].Prompt)
	}

	frame := StripAnsi(RenderGateQueueFrame(gates, nil, 120, 0))
	for _, want := range []string{"gate", "⚠ mutates", "approval releases:"} {
		if !strings.Contains(frame, want) {
			t.Errorf("queue frame missing %q:\n%s", want, frame)
		}
	}
}

// writeUnverifiedHold plants the marker the executor writes when it parks a
// node. The shape is pinned against production by bus.TestListUnverifiedHolds,
// which drives a real hold; this only needs one to exist.
func writeUnverifiedHold(t *testing.T, session, runID, nodeID string) {
	t.Helper()
	dir := filepath.Join(bus.GraphRunDir(session, runID), "approvals")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	body := `{"message":"Node ` + nodeID + ` finished with no authoritative result","reason":"unverified"}`
	if err := os.WriteFile(filepath.Join(dir, nodeID+".pending"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

// A node parked by the unverified hold must reach the queue. It is a send node
// sitting in Done, so the wait_human type and state tests both skip it, and the
// run stalls with an empty approval surface — pressing Approve does nothing
// because there is no row to act on (user-reported 2026-09-03).
func TestLoadPendingGates_IncludesUnverifiedHold(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)

	// Negative control: Done alone must not queue the node.
	if gates := LoadPendingGates(session, time.Now()); len(gates) != 0 {
		t.Fatalf("gates = %+v before the hold, want none", gates)
	}

	writeUnverifiedHold(t, session, run.ID, "review")

	gates := LoadPendingGates(session, time.Now().Add(30*time.Second))
	if len(gates) != 1 {
		t.Fatalf("gates = %+v, want the held node", gates)
	}
	if gates[0].NodeID != "review" || !gates[0].Unverified {
		t.Errorf("gate = %+v, want node review flagged unverified", gates[0])
	}
	frame := StripAnsi(RenderGateQueueFrame(gates, nil, 120, 0))
	if !strings.Contains(frame, "unverified") {
		t.Errorf("frame must name the hold kind so the two are told apart:\n%s", frame)
	}
}

// The confirm's re-check must accept both approvable shapes. Testing only for
// Waiting refused every unverified hold, which is Done by construction: the
// queue offered the row and the confirm then answered "not waiting — nothing to
// approve" (user-reported 2026-09-03, with the row on screen).
func TestApprovableNow(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)

	st, err := bus.ReadNodeStatus(session, run.ID, "review")
	if err != nil {
		t.Fatal(err)
	}
	if approvableNow(session, run.ID, "review", st) {
		t.Error("a done node with nothing pending must not be approvable")
	}

	writeUnverifiedHold(t, session, run.ID, "review")
	if !approvableNow(session, run.ID, "review", st) {
		t.Error("a held node must be approvable despite being Done")
	}

	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)
	gst, err := bus.ReadNodeStatus(session, run.ID, "gate")
	if err != nil {
		t.Fatal(err)
	}
	if !approvableNow(session, run.ID, "gate", gst) {
		t.Error("a waiting wait_human gate must stay approvable")
	}
}

// A row the queue offers must be approvable by pressing the key, not merely by
// the helper returning true. The refusal that blocked these rows lived in
// executeAction, so a test that stops at approvableNow would have passed
// throughout the window the UI was refusing every hold on screen.
func TestGraphUI_ApproveUnverifiedHoldFromQueue(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	writeUnverifiedHold(t, session, run.ID, "review")

	ui := NewGraphGatesUI(session)
	ui.refresh()
	ui.confirm(&GraphAction{Kind: "approve", RunID: run.ID, NodeID: "review"})
	ui.handleKey('y')

	if ui.actionErr != "" {
		t.Fatalf("approving a queued hold failed: %s", ui.actionErr)
	}
	if _, err := os.Stat(nodeApprovalMarkerPath(session, run.ID, "review")); err != nil {
		t.Errorf("a confirmed approve must write the marker the daemon reads: %v", err)
	}
}

// A completed run's gates never appear — the queue scans in-flight only.
func TestLoadPendingGates_IgnoresFinishedRuns(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, nonMutatingGateGraph())
	mustTransition(t, session, run.ID, "start", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)
	if err := bus.CancelGraphRun(session, run.ID); err != nil {
		t.Fatalf("CancelGraphRun: %v", err)
	}

	if gates := LoadPendingGates(session, time.Now()); len(gates) != 0 {
		t.Errorf("canceled run must not list gates, got %+v", gates)
	}
}

func TestRenderGateQueueFrame_EmptyState(t *testing.T) {
	frame := StripAnsi(RenderGateQueueFrame(nil, nil, 100, 0))
	if !strings.Contains(frame, "No approvals waiting") {
		t.Errorf("expected explicit empty state:\n%s", frame)
	}
}

// Resolved gates stay visible as history — approved and skipped alike —
// even when nothing is currently waiting.
func TestGateQueue_ResolvedHistoryVisible(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting, bus.GraphNodeDone)

	canceled := mustCreateRun(t, session, nonMutatingGateGraph())
	mustTransition(t, session, canceled.ID, "gate", bus.GraphNodeReady, bus.GraphNodeSkipped)

	resolved := LoadResolvedGates(session, time.Now().Add(30*time.Second), 10)
	if len(resolved) != 2 {
		t.Fatalf("expected 2 resolved gates, got %+v", resolved)
	}

	frame := StripAnsi(RenderGateQueueFrame(nil, resolved, 140, 0))
	for _, want := range []string{"recent gates", "✓ approved", "○ skipped", "No approvals waiting"} {
		if !strings.Contains(frame, want) {
			t.Errorf("history frame missing %q:\n%s", want, frame)
		}
	}
}

// TestGateQueue_HistoryScrolls pins vertical scrolling of the resolved
// history: a height budget windows the rows with ↑/↓ indicators, the
// scroll offset moves the window, and height 0 renders everything.
func TestGateQueue_HistoryScrolls(t *testing.T) {
	resolved := make([]ResolvedGate, 20)
	for i := range resolved {
		resolved[i] = ResolvedGate{
			RunID:  fmt.Sprintf("run-%02d", i),
			NodeID: fmt.Sprintf("gate-%02d", i),
			State:  bus.GraphNodeDone,
			Age:    time.Duration(i) * time.Minute,
		}
	}

	frame := StripAnsi(RenderGateQueueFrameH(nil, resolved, 140, 18, 0, 0))
	if !strings.Contains(frame, "↓") || !strings.Contains(frame, "more") {
		t.Errorf("budgeted frame missing overflow indicator:\n%s", frame)
	}
	if strings.Contains(frame, "gate-19") {
		t.Errorf("tail row must be windowed out at scroll 0:\n%s", frame)
	}

	// Over-scrolling clamps to the last full window — the tail row shows.
	scrolled := StripAnsi(RenderGateQueueFrameH(nil, resolved, 140, 18, 0, 99))
	if !strings.Contains(scrolled, "↑") {
		t.Errorf("scrolled frame missing ↑ indicator:\n%s", scrolled)
	}
	if !strings.Contains(scrolled, "gate-19") {
		t.Errorf("scrolling must reach the tail rows:\n%s", scrolled)
	}

	full := StripAnsi(RenderGateQueueFrameH(nil, resolved, 140, 0, 0, 0))
	for i := range resolved {
		if !strings.Contains(full, fmt.Sprintf("gate-%02d", i)) {
			t.Fatalf("unbudgeted frame missing row %d:\n%s", i, full)
		}
	}
}

// TestGraphUI_CursorFollowsRunProgress pins the DAG auto-advance: the
// cursor tracks the active node of a running run (waiting > running >
// ready), a manual move pauses following, the pause re-arms when the
// parked live node settles, a park on an already-done node holds, and
// a run that stops running freezes the cursor for post-mortem browsing.
func TestGraphUI_CursorFollowsRunProgress(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	ui := NewGraphUI(session, run.ID)
	ui.refresh()
	if got := ui.selectedNode(); got != "gate" {
		t.Fatalf("follow should land on the waiting gate, got %q", got)
	}

	ui.moveSelection(-1) // park on review (already done)
	ui.refresh()
	if got := ui.selectedNode(); got != "review" {
		t.Fatalf("a park on a settled node must hold, got %q", got)
	}

	ui.moveSelection(1) // park on gate while it is live (waiting)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "ship", bus.GraphNodeReady)
	ui.refresh()
	if got := ui.selectedNode(); got != "ship" {
		t.Fatalf("follow must re-arm when the parked live node settles, got %q", got)
	}

	if err := bus.CancelGraphRun(session, run.ID); err != nil {
		t.Fatalf("CancelGraphRun: %v", err)
	}
	ui.refresh()
	if got := ui.selectedNode(); got != "ship" {
		t.Fatalf("a non-running run must not move the cursor, got %q", got)
	}
}

// TestGraphUI_CancelFromRunList pins the run-list cancel: 'c' on a
// running run parks a confirm, 'y' cancels it; a completed run is inert.
func TestGraphUI_CancelFromRunList(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())

	ui := NewGraphUI(session, "")
	ui.refresh()
	if len(ui.rows) != 1 {
		t.Fatalf("expected 1 run row, got %d", len(ui.rows))
	}

	ui.handleKey('c')
	if ui.view != viewGraphConfirm || ui.pending == nil || ui.pending.Kind != "cancel" || ui.pending.RunID != run.ID {
		t.Fatalf("c should park a cancel confirm for the selected run, got view %d pending %+v", ui.view, ui.pending)
	}
	ui.handleKey('y')
	if ui.view != viewGraphRuns {
		t.Fatalf("confirmed cancel should return to the run list, got view %d", ui.view)
	}
	st, err := bus.ReadGraphRun(session, run.ID)
	if err != nil {
		t.Fatalf("ReadGraphRun: %v", err)
	}
	if st.State != bus.GraphRunCanceled {
		t.Fatalf("run state = %s, want canceled", st.State)
	}

	// Negative control: 'c' on a non-running run parks nothing.
	ui.refresh()
	ui.handleKey('c')
	if ui.view == viewGraphConfirm || ui.pending != nil {
		t.Fatal("c on a canceled run must be inert")
	}
}

// Nothing dispatches without the confirm keypress: 'a' only parks the
// action, 'n' abandons it, and only 'y' writes the approval marker.
func TestGraphUI_ApproveGatedOnConfirm(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	ui := NewGraphGatesUI(session)
	ui.refresh()
	if len(ui.gates) != 1 {
		t.Fatalf("expected 1 pending gate, got %d", len(ui.gates))
	}

	ui.handleKey('a')
	if ui.view != viewGraphConfirm || ui.pending == nil || ui.pending.Kind != "approve" {
		t.Fatalf("a should park an approve behind the confirm, got view %d pending %+v", ui.view, ui.pending)
	}
	if !ui.pending.Mutating {
		t.Error("the confirm must carry the mutation flag")
	}
	frame := StripAnsi(RenderConfirmFrame(*ui.pending, 100, ""))
	for _, want := range []string{"Approve gate gate", "ship", "git/Atlassian mutation"} {
		if !strings.Contains(frame, want) {
			t.Errorf("confirm frame missing %q:\n%s", want, frame)
		}
	}
	if _, err := os.Stat(approvalMarkerPath(session, run.ID)); err == nil {
		t.Fatal("no approval may be written before the confirm keypress")
	}

	ui.handleKey('n')
	if ui.view != viewGraphGates || ui.pending != nil {
		t.Fatalf("n should abandon the action, got view %d", ui.view)
	}
	if _, err := os.Stat(approvalMarkerPath(session, run.ID)); err == nil {
		t.Fatal("an abandoned confirm must not write an approval")
	}

	ui.handleKey('a')
	ui.handleKey('y')
	if _, err := os.Stat(approvalMarkerPath(session, run.ID)); err != nil {
		t.Fatalf("confirmed approve must write the approval marker: %v", err)
	}
	if ui.view != viewGraphGates {
		t.Errorf("expected return to the queue after approval, got view %d", ui.view)
	}
}

// The confirm promised something approvable — a node that is neither a waiting
// gate nor a pending hold refuses.
func TestGraphUI_ApproveRefusedOnNonWaitingNode(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph()) // gate still pending

	ui := NewGraphGatesUI(session)
	ui.refresh()
	ui.confirm(&GraphAction{Kind: "approve", RunID: run.ID, NodeID: "gate"})
	ui.handleKey('y')

	if !strings.Contains(ui.actionErr, "nothing to approve") {
		t.Errorf("expected a nothing-to-approve refusal, got %q", ui.actionErr)
	}
	if ui.view != viewGraphConfirm {
		t.Errorf("a failed action must stay on the confirm with its error, got view %d", ui.view)
	}
	if _, err := os.Stat(approvalMarkerPath(session, run.ID)); err == nil {
		t.Fatal("a refused approve must not write an approval marker")
	}
}

// DAG-view 'a' opens the same confirm — but only on a waiting gate.
func TestGraphUI_DAGApproveOnlyOnWaitingGate(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	ui := NewGraphUI(session, run.ID)
	ui.refresh()

	ui.nodeIdx = 2 // ship — not a gate
	ui.handleKey('a')
	if ui.view != viewGraphDAG {
		t.Fatalf("a on a non-gate node must be a no-op, got view %d", ui.view)
	}

	ui.nodeIdx = 1 // the waiting gate
	ui.handleKey('a')
	if ui.view != viewGraphConfirm || ui.pending == nil || ui.pending.NodeID != "gate" {
		t.Fatalf("a on a waiting gate must open the approve confirm, got view %d", ui.view)
	}
}

// The DAG view's approve tested for a waiting wait_human node, so pressing a on
// a held node — a send in Done — did nothing at all, on the one node stopping
// the run (user report 2026-09-04, with the row visible on screen).
func TestGraphUI_DAGApproveAcceptsHeldNode(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)

	ui := NewGraphUI(session, run.ID)
	ui.refresh()
	ui.nodeIdx = 0 // review: done, and not a gate

	ui.handleKey('a')
	if ui.view == viewGraphConfirm {
		t.Fatalf("negative control: a done node with no hold must not be approvable")
	}

	writeUnverifiedHold(t, session, run.ID, "review")
	ui.refresh()
	ui.nodeIdx = 0
	ui.handleKey('a')
	if ui.view != viewGraphConfirm || ui.pending == nil || ui.pending.NodeID != "review" {
		t.Fatalf("a on a held node must open the approve confirm, got view %d", ui.view)
	}
}

// Cancel and retry run behind confirms and call the MUX-014 paths.
func TestGraphUI_CancelAndRetryFlow(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, linearGraph())

	ui := NewGraphUI(session, run.ID)
	ui.refresh()

	ui.handleKey('c')
	if ui.view != viewGraphConfirm || ui.pending.Kind != "cancel" {
		t.Fatalf("c should park a cancel confirm, got view %d", ui.view)
	}
	ui.handleKey('y')
	got, err := bus.ReadGraphRun(session, run.ID)
	if err != nil || got.State != bus.GraphRunCanceled {
		t.Fatalf("confirmed cancel must cancel the run, got %+v err %v", got, err)
	}

	ui.nodeIdx = 0 // build
	ui.handleKey('r')
	if ui.view != viewGraphConfirm || ui.pending.Kind != "retry" {
		t.Fatalf("r should park a retry confirm, got view %d", ui.view)
	}
	ui.handleKey('y')
	got, err = bus.ReadGraphRun(session, run.ID)
	if err != nil || got.State != bus.GraphRunRunning {
		t.Fatalf("confirmed retry must restart the run, got %+v err %v", got, err)
	}

	// The retry confirm warns when it re-arms a gate.
	frame := StripAnsi(RenderConfirmFrame(GraphAction{
		Kind: "retry", RunID: "r", NodeID: "review", Rearms: []string{"gate"},
	}, 100, ""))
	if !strings.Contains(frame, "re-arms gate gate") || !strings.Contains(frame, "fresh approval") {
		t.Errorf("retry confirm must warn about re-armed gates:\n%s", frame)
	}
}

// TestRenderConfirmFrameH_ConfirmKeysSurviveShortPane pins the clamp
// rule for the approval confirm: in a short pane the impact LIST is what
// truncates ("… +N more"), never the y/n line — a question with no
// visible way to answer it is how the live incident looked (2026-08-27).
// A tall pane keeps the full list (negative control).
func TestRenderConfirmFrameH_ConfirmKeysSurviveShortPane(t *testing.T) {
	act := GraphAction{
		Kind: "approve", RunID: "r1", NodeID: "gate1", Mutating: true,
		Releases: []GateImpact{
			{NodeID: "a", Type: "send", Role: "commit", Action: "commit", Mutating: true},
			{NodeID: "b", Type: "send", Role: "commit", Action: "pr-read"},
			{NodeID: "gate2", Type: "wait_human"},
			{NodeID: "c", Type: "send", Role: "edit", Action: "edit"},
			{NodeID: "d", Type: "send", Role: "commit", Action: "comment", Mutating: true},
		},
	}

	short := StripAnsi(RenderConfirmFrameH(act, 100, 17, ""))
	if !strings.Contains(short, "y") || !strings.Contains(short, "Confirm") {
		t.Errorf("the confirm keys must survive a short pane:\n%s", short)
	}
	if !strings.Contains(short, "more") {
		t.Errorf("a truncated impact list must say how much is hidden:\n%s", short)
	}
	if lines := strings.Count(short, "\n"); lines > 14 {
		t.Errorf("short-pane confirm must fit its budget, got %d lines:\n%s", lines, short)
	}

	tall := StripAnsi(RenderConfirmFrameH(act, 100, 40, ""))
	for _, id := range []string{"a", "b", "gate2", "c", "d"} {
		if !strings.Contains(tall, id) {
			t.Errorf("tall pane must list every released node, missing %q:\n%s", id, tall)
		}
	}
	if strings.Contains(tall, "more") {
		t.Error("tall pane must not truncate (negative control)")
	}
}

// TestGraphUI_TabBacksOutOfDrillIn pins the one-Tab exit: from a DAG
// drill-in, Tab backs out to the run list's slot and advances — no Esc
// needed. The confirm view stays inert (negative control).
func TestGraphUI_TabBacksOutOfDrillIn(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, linearGraph())

	ui := NewGraphUI(session, run.ID)
	ui.refresh()
	if ui.view != viewGraphDAG {
		t.Fatalf("expected DAG drill-in, got %d", ui.view)
	}
	ui.handleKey(9)
	if ui.view != viewGraphGates {
		t.Errorf("Tab from a drill-in must advance past the run list's slot, got %d", ui.view)
	}
	if ui.runID != "" {
		t.Error("backing out must clear the drilled run")
	}

	ui.view = viewGraphConfirm
	ui.handleKey(9)
	if ui.view != viewGraphConfirm {
		t.Error("Tab must stay inert mid-confirm (negative control)")
	}
}

// ── Surface cycling (MUX-105 Phases 6–7) ───────────────────

func TestGraphUI_TabCyclesSurfacesForwardAndBack(t *testing.T) {
	session := scratchGraphSession(t)
	mustCreateRun(t, session, linearGraph())

	ui := NewGraphUI(session, "")
	ui.refresh()

	want := []graphView{viewGraphGates, viewGraphPrompt, viewGraphTemplates, viewGraphRuns}
	for _, w := range want {
		ui.handleKey(9) // Tab
		if ui.view != w {
			t.Fatalf("Tab should cycle to view %d, got %d", w, ui.view)
		}
	}

	ui.cycleSurface(-1) // Shift-Tab path
	if ui.view != viewGraphTemplates {
		t.Errorf("backward cycle from runs should reach the launcher, got %d", ui.view)
	}
}

// Tab is inert in every drill-in view — cycling out mid-task would
// discard context.
// Tab stays inert only where the user is mid-input; drill-ins back out
// and advance (see TestGraphUI_TabBacksOutOfDrillIn).
func TestGraphUI_TabInertInGuardedViews(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, linearGraph())

	ui := NewGraphUI(session, run.ID)
	ui.refresh()

	guarded := []graphView{viewGraphIntent, viewGraphConfirm}
	for _, v := range guarded {
		ui.view = v
		if v == viewGraphConfirm {
			ui.pending = &GraphAction{Kind: "cancel", RunID: run.ID}
		}
		ui.handleKey(9)
		if ui.view != v {
			t.Errorf("Tab must be inert in view %d, moved to %d", v, ui.view)
		}
	}
}

func TestGraphUI_SelectionSurvivesFullCycle(t *testing.T) {
	session := scratchGraphSession(t)
	first := mustCreateRun(t, session, linearGraph())
	second := mustCreateRun(t, session, fanOutJoinGraph())
	first.CreatedAt = 100
	second.CreatedAt = 200
	for _, r := range []*bus.GraphRun{first, second} {
		if err := bus.WriteGraphRun(session, r); err != nil {
			t.Fatalf("WriteGraphRun: %v", err)
		}
	}

	ui := NewGraphUI(session, "")
	ui.refresh()
	ui.runIdx = 1 // the older run (newest lists first)
	selected := ui.rows[1].ID

	for i := 0; i < len(graphSurfaces); i++ {
		ui.handleKey(9)
	}
	if ui.view != viewGraphRuns {
		t.Fatalf("expected a full cycle back to runs, got %d", ui.view)
	}
	if ui.rows[ui.runIdx].ID != selected {
		t.Errorf("selection must survive a full cycle: want %s, got %s", selected, ui.rows[ui.runIdx].ID)
	}
}

func TestGraphUI_RemovedSelectionFallsBackToFirstRow(t *testing.T) {
	session := scratchGraphSession(t)
	first := mustCreateRun(t, session, linearGraph())
	second := mustCreateRun(t, session, fanOutJoinGraph())
	first.CreatedAt = 100
	second.CreatedAt = 200
	for _, r := range []*bus.GraphRun{first, second} {
		if err := bus.WriteGraphRun(session, r); err != nil {
			t.Fatalf("WriteGraphRun: %v", err)
		}
	}

	ui := NewGraphUI(session, "")
	ui.refresh()
	ui.runIdx = 1 // select the older run, then delete it mid-cycle
	os.RemoveAll(bus.GraphRunDir(session, ui.rows[1].ID))

	for i := 0; i < len(graphSurfaces); i++ {
		ui.handleKey(9)
	}
	if ui.runIdx != 0 {
		t.Errorf("a removed selection must degrade to the first row, got idx %d", ui.runIdx)
	}
}

// Every surface header names itself and carries the cycle hint — the
// scriptable seam Phase 7 asserts on.
func TestSurfaceHeadersCarryCycleHint(t *testing.T) {
	frames := map[string]string{
		"Graph Runs":    StripAnsi(RenderRunListFrame(nil, 100, -1)),
		"Launch Graph":  StripAnsi(RenderTemplateListFrame(nil, 100, 0, "")),
		"Pending Gates": StripAnsi(RenderGateQueueFrame(nil, nil, 100, 0)),
	}
	for name, frame := range frames {
		if !strings.Contains(frame, name) || !strings.Contains(frame, "Tab: next surface") {
			t.Errorf("%s header must carry the surface name and cycle hint:\n%s", name, frame)
		}
	}
}

// ── Gate ambient switch (MUX-108) ──────────────────────────

// A newly-waiting gate switches the UI to the gates surface — once per
// gate, and never out of a drill-in view.
func TestGraphUI_NewGateSwitchesToGatesSurface(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())

	ui := NewGraphUI(session, "")
	ui.refresh()
	ui.checkGateSwitch() // no gate waiting yet — no switch
	if ui.view != viewGraphRuns {
		t.Fatalf("no gate: view must stay runs, got %d", ui.view)
	}

	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	ui.checkGateSwitch()
	if ui.view != viewGraphGates {
		t.Fatalf("new gate must switch to the gates surface, got %d", ui.view)
	}
	if !strings.Contains(ui.notice, "new gate") {
		t.Errorf("expected a new-gate notice, got %q", ui.notice)
	}

	// The same gate on the next tick must not re-switch after the user
	// navigates away.
	ui.view = viewGraphRuns
	ui.checkGateSwitch()
	if ui.view != viewGraphRuns {
		t.Errorf("a known gate must not re-switch, got view %d", ui.view)
	}
}

func TestGraphUI_GateSwitchNeverYanksDrillIns(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, gateGraph())
	mustTransition(t, session, run.ID, "review", bus.GraphNodeRunning, bus.GraphNodeDone)
	mustTransition(t, session, run.ID, "gate", bus.GraphNodeReady, bus.GraphNodeWaiting)

	ui := NewGraphUI(session, run.ID) // DAG drill-in
	ui.refresh()
	ui.checkGateSwitch()
	if ui.view != viewGraphDAG {
		t.Errorf("a drill-in must never be yanked to gates, got %d", ui.view)
	}
}

// ── Shared surface (MUX-108) ───────────────────────────────

// The full navigation state is shared: one pane's switch — drill-ins
// included — is adopted by every other pane on its tick, so a tmux
// window change lands on the same frame everywhere (user catch,
// 2026-08-27). Confirm/intent input flows are never adopted away from.
func TestGraphUI_SurfaceSharedAcrossPanes(t *testing.T) {
	session := scratchGraphSession(t)
	mustCreateRun(t, session, linearGraph())

	a := NewGraphUI(session, "")
	a.refresh()
	b := NewGraphUI(session, "")
	b.refresh()

	a.cycleSurface(1) // runs → gates (writes the shared selection)
	if a.view != viewGraphGates {
		t.Fatalf("cycle order: expected gates, got %d", a.view)
	}
	b.syncSharedSurface()
	if b.view != viewGraphGates {
		t.Errorf("pane B must adopt pane A's surface, got %d", b.view)
	}

	// A drill-in adopts too — that IS the window-switch fix: the pane on
	// another window converges to the run DAG the user is studying.
	run := mustCreateRun(t, session, fanOutJoinGraph())
	c := NewGraphUI(session, run.ID) // DAG drill-in, local state
	c.refresh()
	c.syncSharedSurface()
	if c.view != viewGraphGates {
		t.Errorf("an unfocused drill-in must converge to the shared surface, got %d", c.view)
	}

	// And a shared drill-in propagates: B follows into the run's DAG.
	bus.WriteControlPaneSurface(session, "run:"+run.ID)
	b.syncSharedSurface()
	if b.view != viewGraphDAG || b.runID != run.ID {
		t.Errorf("pane B must adopt the shared drill-in, got view %d run %q", b.view, b.runID)
	}

	// Mid-input views are never adopted away from.
	b.view = viewGraphConfirm
	bus.WriteControlPaneSurface(session, "gates")
	b.syncSharedSurface()
	if b.view != viewGraphConfirm {
		t.Errorf("confirm must never be adopted away from, got %d", b.view)
	}

	// Adoption is one-way: adopting panes never rewrite the file.
	k, ok := bus.ReadControlPaneSurface(session)
	if !ok || k != "gates" {
		t.Errorf("shared selection must remain gates, got %q ok=%v", k, ok)
	}
}

// ── Node detail ────────────────────────────────────────────

func TestRenderNodeDetailFrame_FieldsAndWorktree(t *testing.T) {
	snap := snapshot(linearGraph(), map[string]string{"build": bus.GraphNodeDone})
	snap.Statuses["build"].Outcome = bus.OutcomeSuccess
	snap.Statuses["build"].Output = "line-1\nline-2"
	snap.Statuses["build"].TaskID = "spawn-abc"
	snap.Statuses["build"].StartedAt = 1000
	snap.Statuses["build"].DoneAt = 1042
	snap.Worktrees = map[string]string{"spawn-abc": "/tmp/wt/spawn-abc"}

	frame := StripAnsi(RenderNodeDetailFrame(snap, "build", 100))
	for _, want := range []string{"build", "send", "outcome", "success", "spawn-abc", "/tmp/wt/spawn-abc", "line-1", "took", "42s"} {
		if !strings.Contains(frame, want) {
			t.Errorf("detail frame missing %q:\n%s", want, frame)
		}
	}
}

func TestRenderNodeDetailFrame_UnknownNode(t *testing.T) {
	snap := snapshot(linearGraph(), nil)
	frame := StripAnsi(RenderNodeDetailFrame(snap, "nope", 100))
	if !strings.Contains(frame, "unknown node") {
		t.Errorf("expected unknown-node message:\n%s", frame)
	}
}

// condBranchGraph is a linear run whose middle node is a condition, used
// to check how a branch-taker is summarized in the run list.
func condBranchGraph() *bus.Graph {
	return &bus.Graph{
		Name: "cond-branch", Start: "a",
		Nodes: []bus.Node{
			{ID: "a", Type: bus.NodeSend, Role: "build", Action: "build", Message: "m"},
			{ID: "cond", Type: bus.NodeCondition, Conditions: map[string]any{"env_set": "X"}},
			{ID: "b", Type: bus.NodeSend, Role: "test", Action: "test", Message: "m"},
		},
		Edges: []bus.Edge{
			{From: "a", To: "cond"},
			{From: "cond", To: "b", Outcome: bus.OutcomeFailure},
		},
	}
}

// TestLoadRunListRows_BranchedConditionIsNotAFailureCell pins the run-list
// half of MUX-133. The run list has no per-node glyph: SummarizeRunResults
// renders "✗ <node>" when anything failed and "✓ <done chain>" otherwise.
// Before option B a branch-taking condition was state=failed, so a run
// that completed exactly as designed summarized as "✗ cond" — a green run
// wearing a failure in the list. The branch-taker must land in the done
// chain instead, while a condition that genuinely failed still fills the
// failure cell.
func TestLoadRunListRows_BranchedConditionIsNotAFailureCell(t *testing.T) {
	session := scratchGraphSession(t)
	run := mustCreateRun(t, session, condBranchGraph())

	finish := func(nodeID, outcome string) {
		t.Helper()
		if cur, err := bus.ReadNodeStatus(session, run.ID, nodeID); err == nil && cur.State == bus.GraphNodePending {
			mustTransition(t, session, run.ID, nodeID, bus.GraphNodeReady)
		}
		mustTransition(t, session, run.ID, nodeID, bus.GraphNodeRunning)
		state := bus.GraphNodeDone
		if outcome == bus.OutcomeFailure && nodeID != "cond" {
			state = bus.GraphNodeFailed
		}
		if err := bus.TransitionGraphNode(session, run.ID, nodeID, state,
			func(s *bus.GraphNodeStatus) { s.Outcome = outcome }); err != nil {
			t.Fatalf("finish %s: %v", nodeID, err)
		}
	}
	finish("a", bus.OutcomeSuccess)
	finish("cond", bus.OutcomeFailure) // branch taken: done + failure outcome
	finish("b", bus.OutcomeSuccess)

	run.State = bus.GraphRunComplete
	if err := bus.WriteGraphRun(session, run); err != nil {
		t.Fatalf("WriteGraphRun: %v", err)
	}

	rowByID := func(sess, id string) RunListRow {
		t.Helper()
		for _, r := range LoadRunListRows(sess, time.Now()) {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("run %s missing from the run list", id)
		return RunListRow{}
	}
	got := rowByID(session, run.ID)
	if strings.Contains(got.Results, "✗") {
		t.Errorf("completed run with a branched condition summarized as a failure: %q", got.Results)
	}
	if !strings.Contains(got.Results, "cond") {
		t.Errorf("branched condition missing from the done chain: %q", got.Results)
	}
	if got.Done != 3 {
		t.Errorf("done count %d, want 3 — a branch-taker counts as done", got.Done)
	}

	// Negative control: a condition that genuinely failed to evaluate must
	// still fill the failure cell, or real breakage becomes invisible.
	session2 := session
	run2 := mustCreateRun(t, session2, condBranchGraph())
	if cur, err := bus.ReadNodeStatus(session2, run2.ID, "cond"); err == nil && cur.State == bus.GraphNodePending {
		mustTransition(t, session2, run2.ID, "cond", bus.GraphNodeReady)
	}
	mustTransition(t, session2, run2.ID, "cond", bus.GraphNodeRunning)
	if err := bus.TransitionGraphNode(session2, run2.ID, "cond", bus.GraphNodeFailed,
		func(s *bus.GraphNodeStatus) {
			s.Outcome = bus.OutcomeFailure
			s.Output = "condition evaluation error: unknown condition type bogus"
		}); err != nil {
		t.Fatalf("fail cond: %v", err)
	}
	if res := rowByID(session2, run2.ID).Results; !strings.Contains(res, "✗ cond") {
		t.Errorf("unevaluatable condition lost its failure cell: %q", res)
	}
}
