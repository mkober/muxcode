package bus

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Builtins are numbered in tens, so a plain string sort would put
// 100-docs-sync ahead of 20-defect-to-spec. Listings order by the stage
// number; a name without one sorts after every staged name.
func TestGraphTemplateLessOrdersByStage(t *testing.T) {
	names := []string{"zeta", "100-docs-sync", "20-defect-to-spec", "alpha", "120-deploy-verify", "10-story-to-spec", "9x-odd"}
	sort.Slice(names, func(i, j int) bool { return graphTemplateLess(names[i], names[j]) })
	want := []string{"10-story-to-spec", "20-defect-to-spec", "100-docs-sync", "120-deploy-verify", "9x-odd", "alpha", "zeta"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want %v", names, want)
	}
}

// The builtin listing reads top-down as the dev workflow.
func TestBuiltinTemplatesListInWorkflowOrder(t *testing.T) {
	var names []string
	for name := range builtinGraphJSON {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return graphTemplateLess(names[i], names[j]) })
	want := []string{"10-story-to-spec", "15-story-to-pr", "20-defect-to-spec", "30-build-test-review", "40-sync-main", "50-spec-to-pr", "55-defect-backlog-loop", "57-epic-story-loop",
		"60-integration-suite", "70-pr-local-review", "80-pr-review-fix", "90-ci-fix", "100-docs-sync", "110-pr-merge", "120-deploy-verify"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("builtins = %v, want %v", names, want)
	}
}

func mustTemplate(t *testing.T, name string) *Graph {
	t.Helper()
	g, _, err := ResolveGraphTemplate(name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if v := g.Validate(); !v.OK() || len(v.Warnings) > 0 {
		t.Fatalf("%s must validate without warnings: %v %v", name, v.Errors, v.Warnings)
	}
	return g
}

// conflictReachedOnlyByAnUnfinishedSync asserts a sync's conflict hold is
// entered from that sync alone, both when it failed and when nothing proved
// its outcome (MUX-259) — an unproven sync with no edge of its own would take
// the unverified hold, which auto-approve releases onto the success road.
func conflictReachedOnlyByAnUnfinishedSync(t *testing.T, g *Graph, conflict, sync string) {
	t.Helper()
	seen := map[string]bool{}
	for _, e := range g.Edges {
		if e.To != conflict {
			continue
		}
		if o := edgeOutcome(e); e.From != sync || (o != OutcomeFailure && o != OutcomeUnknown) {
			t.Errorf("%s: %s reachable from %s (%s) — only %s's failure or unknown outcome may reach it", g.Name, conflict, e.From, o, sync)
		} else {
			seen[o] = true
		}
	}
	if !seen[OutcomeFailure] || !seen[OutcomeUnknown] {
		t.Errorf("%s: %s must be reached from %s on both failure and unknown, got %v", g.Name, conflict, sync, seen)
	}
}

// onlyReachedFrom asserts every edge into node comes from `from` on outcome.
func onlyReachedFrom(t *testing.T, g *Graph, node, from, outcome string) {
	t.Helper()
	found := false
	for _, e := range g.Edges {
		if e.To != node {
			continue
		}
		if e.From != from || edgeOutcome(e) != outcome {
			t.Errorf("%s: %s reachable from %s (%s) — only %s -[%s]-> may reach it", g.Name, node, e.From, edgeOutcome(e), from, outcome)
		}
		found = true
	}
	if !found {
		t.Errorf("%s: nothing reaches %s", g.Name, node)
	}
}

// Evidence is gathered read-only before anything is written, and the spec
// commit and the issue both sit behind the one gate. The issue has exactly
// one creation point: plan's pre-gate draft is told to leave it to the gated
// node, or plan's standing defect-issue rule files it twice.
func TestDefectToSpecTemplate(t *testing.T) {
	g := mustTemplate(t, "20-defect-to-spec")
	if g.Start != "evidence" || !strings.Contains(g.node("evidence").Message, "WITHOUT changing anything") {
		t.Error("the run must start by gathering evidence read-only")
	}
	if !strings.Contains(g.node("draft").Message, "${output:evidence}") {
		t.Error("the draft must be grounded in the evidence node's report")
	}
	if !strings.Contains(g.node("draft").Message, "Do NOT search for or create its GitHub issue") {
		t.Error("the pre-gate draft must leave issue creation to the gated issue node")
	}
	issue := g.node("issue")
	if issue.Role != "plan" || issue.Action != "issue-write" {
		t.Errorf("issue node = %s/%s, want plan/issue-write", issue.Role, issue.Action)
	}
	onlyReachedFrom(t, g, "issue", "gate", OutcomeSuccess)
	onlyReachedFrom(t, g, "commit-spec", "issue", OutcomeSuccess)
}

// 50-spec-to-pr checks the branch before any work: on the spec's branch it
// goes to the freshness check; off it, a human approves creating the branch
// before anything is implemented or committed, so phase commits never land on
// main. Only the tracker steps (MUX-256) run ahead of the check.
func TestSpecToPRStartsOnSpecBranch(t *testing.T) {
	g := mustTemplate(t, "50-spec-to-pr")
	if g.Start != "tracker-resolve" || g.node("branch-check").Conditions["spec_branch"] != true {
		t.Fatalf("start = %q, want the tracker resolve ahead of the spec_branch check", g.Start)
	}
	for _, e := range g.Edges {
		if e.To == "branch-check" && e.From != "tracker-subtasks" {
			t.Errorf("branch-check reached from %s — only the last tracker step may precede it", e.From)
		}
	}
	onlyReachedFrom(t, g, "branch-gate", "branch-check", OutcomeFailure)
	onlyReachedFrom(t, g, "create-branch", "branch-gate", OutcomeSuccess)
	cb := g.node("create-branch")
	if cb.Role != "commit" || cb.Action != "checkout" || !NodeRequiresGate(cb) {
		t.Errorf("create-branch = %s/%s (gated %v), want a gated commit/checkout", cb.Role, cb.Action, NodeRequiresGate(cb))
	}
	for _, from := range []string{"branch-check", "create-branch"} {
		found := false
		for _, e := range g.Edges {
			if e.From == from && e.To == "refresh" && edgeOutcome(e) == OutcomeSuccess {
				found = true
			}
		}
		if !found {
			t.Errorf("%s must reach the refresh freshness check on success", from)
		}
	}
}

// MUX-166: implement is entered only through refresh — fresh goes on, stale
// parks at sync-gate, whose approval releases a gated commit/rebase that loops
// back to refresh; a failed sync parks at sync-conflict.
func TestSpecToPRImplementsOnlyAfterFreshnessCheck(t *testing.T) {
	g := mustTemplate(t, "50-spec-to-pr")
	if r := g.node("refresh"); r == nil || !isFreshnessCheck(r) {
		t.Fatalf("refresh must be a freshness condition, got %+v", r)
	}
	for _, e := range g.Edges {
		if e.To == "implement" && e.From != "refresh" {
			t.Errorf("implement is entered from %q — only refresh may enter it", e.From)
		}
	}
	onlyReachedFrom(t, g, "sync-gate", "refresh", OutcomeFailure)
	onlyReachedFrom(t, g, "sync", "sync-gate", OutcomeSuccess)
	conflictReachedOnlyByAnUnfinishedSync(t, g, "sync-conflict", "sync")
	if s := g.node("sync"); s.Role != "commit" || s.Action != "rebase" || !NodeRequiresGate(s) ||
		!strings.Contains(s.Message, "muxcode sync-main") {
		t.Errorf("sync = %s/%s (gated %v), want a gated commit/rebase running muxcode sync-main", s.Role, s.Action, NodeRequiresGate(s))
	}
	if !strings.Contains(g.node("sync-gate").Message, "${output:refresh}") {
		t.Error("sync-gate must carry the measurement through ${output:refresh}")
	}
	for _, from := range []string{"sync", "sync-conflict"} {
		if !templateEdge(g, from, "refresh") {
			t.Errorf("%s must loop back to refresh", from)
		}
	}
}

// MUX-166 widened: 55's implement and pr-fix, and the fix of 60, 80 and 90,
// are each entered only through their own freshness check, wired as 50's:
// stale parks at a gate carrying the numbers, whose gated sync runs
// muxcode sync-main and loops back, a failed sync parking at its conflict
// hold. A PR branch a sync rebased is pushed with --force-with-lease.
func TestWidenedTemplatesWorkOnlyAfterFreshnessCheck(t *testing.T) {
	for _, c := range []struct{ name, prefix, work, push string }{
		{"55-defect-backlog-loop", "", "implement", ""},
		{"55-defect-backlog-loop", "pr-", "pr-fix", "pr-push"},
		{"60-integration-suite", "", "fix", ""},
		{"80-pr-review-fix", "", "fix", "push-fixes"},
		{"90-ci-fix", "", "fix", "push-fixes"},
	} {
		g := mustTemplate(t, c.name)
		check, gate, sync, conflict := c.prefix+"refresh", c.prefix+"sync-gate", c.prefix+"sync", c.prefix+"sync-conflict"
		if r := g.node(check); r == nil || !isFreshnessCheck(r) {
			t.Fatalf("%s: %s must be a freshness condition, got %+v", c.name, check, r)
		}
		if !templateEdgeOn(g, check, c.work, OutcomeSuccess) {
			t.Errorf("%s: %s must enter %s when fresh", c.name, check, c.work)
		}
		for _, e := range g.Edges {
			if e.To == c.work && edgeOutcome(e) == OutcomeSuccess && e.From != check {
				t.Errorf("%s: %s entered from %s on success — only %s may; failures inside its own lap may", c.name, c.work, e.From, check)
			}
		}
		onlyReachedFrom(t, g, gate, check, OutcomeFailure)
		onlyReachedFrom(t, g, sync, gate, OutcomeSuccess)
		conflictReachedOnlyByAnUnfinishedSync(t, g, conflict, sync)
		if s := g.node(sync); s.Role != "commit" || s.Action != "rebase" || !NodeRequiresGate(s) ||
			!strings.Contains(s.Message, "muxcode sync-main") {
			t.Errorf("%s: %s = %s/%s, want a gated commit/rebase running muxcode sync-main", c.name, sync, s.Role, s.Action)
		}
		if !strings.Contains(g.node(gate).Message, "${output:"+check+"}") {
			t.Errorf("%s: %s must carry the measurement through ${output:%s}", c.name, gate, check)
		}
		for _, from := range []string{sync, conflict} {
			if !templateEdge(g, from, check) {
				t.Errorf("%s: %s must loop back to %s", c.name, from, check)
			}
		}
		if c.push != "" && !strings.Contains(g.node(c.push).Message, "--force-with-lease") {
			t.Errorf("%s: %s must push a rebased branch with --force-with-lease", c.name, c.push)
		}
	}
}

// 55's sync loops are per phase, as 50's are: phases-left -> refresh clears
// an exhausted sync budget for the next phase, while a fourth sync inside one
// phase still exhausts. Routed by the executor with the real template; the
// session repo is no checkout, so refresh parks at sync-gate and nothing else
// moves the counts.
func TestDefectLoopSyncBudgetIsPerPhase(t *testing.T) {
	g := mustTemplate(t, "55-defect-backlog-loop")
	key := func(from, to string) string {
		for _, e := range g.Edges {
			if e.From == from && e.To == to && edgeOutcome(e) == OutcomeSuccess {
				return EdgeFireKey(e)
			}
		}
		t.Fatalf("no %s->%s success edge", from, to)
		return ""
	}
	syncKey, conflictKey := key("sync", "refresh"), key("sync-conflict", "refresh")
	setup := func(t *testing.T, spent int) *GraphRun {
		repo := t.TempDir()
		t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
		writeFile(t, filepath.Join(repo, BacklogIndexPath), "### Defects — prioritized\n\n| # | ID |\n|---|----|\n| 1 | MUX-001 |\n")
		run := createTestRun(t, g)
		spec := filepath.Join(repo, "MUX-001-x.md")
		writeFile(t, spec, "### Phase 1: A\n- [x] a\n### Phase 2: B\n- [ ] b\n")
		if err := WriteActiveSpec(runTestSession, spec); err != nil {
			t.Fatal(err)
		}
		r, err := ReadGraphRun(runTestSession, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		r.EdgeFires = map[string]int{syncKey: spent, conflictKey: spent}
		if err := WriteGraphRun(runTestSession, r); err != nil {
			t.Fatal(err)
		}
		return run
	}
	fires := func(t *testing.T, runID, k string) int {
		r, err := ReadGraphRun(runTestSession, runID)
		if err != nil {
			t.Fatal(err)
		}
		return r.EdgeFires[k]
	}

	t.Run("a fourth sync in one phase exhausts", func(t *testing.T) {
		run := setup(t, 3)
		finish(t, run.ID, "sync", GraphNodeDone, OutcomeSuccess)
		step(t, runTestSession, run.ID)
		if n := fires(t, run.ID, syncKey); n != 3 {
			t.Errorf("%s fired %d times, want the cap of 3 held", syncKey, n)
		}
		rows := cancelEvents(t, "graph-loop-exhausted", run.ID)
		if len(rows) == 0 || !strings.Contains(rows[0].Detail, syncKey) {
			t.Errorf("want a graph-loop-exhausted row naming %s, got %+v", syncKey, rows)
		}
	})

	t.Run("the next phase starts with a full sync budget", func(t *testing.T) {
		run := setup(t, 3)
		finish(t, run.ID, "phases-left", GraphNodeDone, OutcomeSuccess)
		step(t, runTestSession, run.ID)
		if a, b := fires(t, run.ID, syncKey), fires(t, run.ID, conflictKey); a != 0 || b != 0 {
			t.Fatalf("phase entry left %s=%d, %s=%d — want both cleared", syncKey, a, conflictKey, b)
		}
		resets := cancelEvents(t, "graph-loop-budget-reset", run.ID)
		if len(resets) != 1 || !strings.Contains(resets[0].Detail, syncKey+" (was 3)") {
			t.Errorf("want one reset row naming %s (was 3), got %+v", syncKey, resets)
		}
		finish(t, run.ID, "sync", GraphNodeDone, OutcomeSuccess)
		step(t, runTestSession, run.ID)
		if n := fires(t, run.ID, syncKey); n != 1 {
			t.Errorf("the next phase's first sync fired %s %d times, want 1", syncKey, n)
		}
		if rows := cancelEvents(t, "graph-loop-exhausted", run.ID); len(rows) != 0 {
			t.Errorf("the next phase's first sync must not exhaust: %+v", rows)
		}
	})
}

// No builtin request carries a verdict of its own (MUX-198): parseExitSentinel
// reads the last EXIT=<digits> in a reply, so a request echoed back as its
// reply (MUX-154) would otherwise route on an outcome nobody reported. Checked
// as dispatched, with the verdict instruction a send node is seeded with.
func TestBuiltinRequestsCarryNoVerdict(t *testing.T) {
	for name, raw := range builtinGraphJSON {
		g, err := ParseGraph([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, n := range g.Nodes {
			msg := seedVerdictToken(n.Action, n.Message)
			if _, found := parseExitSentinel(msg); found {
				t.Errorf("%s: node %s request carries a parseable verdict: %q", name, n.ID, msg)
			}
		}
	}
}

// Plan owns GitHub issues: no builtin template may hand a gh issue command to
// another role, and every issue write sits behind a gate (the validator's
// gatedTrackerWriteActions rule, exercised here by mustTemplate).
func TestTemplatesRouteGitHubIssuesToPlan(t *testing.T) {
	for name, raw := range builtinGraphJSON {
		g, err := ParseGraph([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, n := range g.Nodes {
			if strings.Contains(n.Message, "gh issue") && NormalizeBusRole(n.Role) != "plan" {
				t.Errorf("%s: node %s sends a gh issue command to %q, want plan", name, n.ID, n.Role)
			}
		}
	}
	story := mustTemplate(t, "10-story-to-spec")
	if n := story.node("fetch"); n.Action != "issue-read" {
		t.Errorf("10-story-to-spec fetch action = %q, want issue-read", n.Action)
	}
	if n := story.node("issue-update"); n.Action != "issue-write" || !NodeRequiresGate(n) {
		t.Errorf("10-story-to-spec issue-update = %q (gated %v), want a gated issue-write", n.Action, NodeRequiresGate(n))
	}
}

// Nothing is rebased or pushed without the gate, and the push waits on a
// green build and test of the rebased tree.
func TestSyncMainTemplate(t *testing.T) {
	g := mustTemplate(t, "40-sync-main")
	if g.Start != "gate" || g.node("gate").Type != NodeWaitHuman {
		t.Error("the rebase must be gated before anything runs")
	}
	if !strings.Contains(g.node("push").Message, "--force-with-lease") {
		t.Error("a rebased branch must be pushed with --force-with-lease, never a bare --force")
	}
	if !strings.Contains(g.node("rebase").Message, "rebase --abort") {
		t.Error("a conflict must abort the rebase, not leave it half-applied")
	}
	onlyReachedFrom(t, g, "push", "test", OutcomeSuccess)
}

// A failing suite loops through a capped fix and rebuild back into the suite.
func TestIntegrationSuiteTemplate(t *testing.T) {
	g := mustTemplate(t, "60-integration-suite")
	if !strings.Contains(g.node("suite").Message, "scripts/test-all.sh") {
		t.Error("the suite node must run the serial runner")
	}
	if !templateEdgeOn(g, "suite", "suite-failed", OutcomeFailure) || !templateEdgeOn(g, "build", "suite", OutcomeSuccess) {
		t.Error("a failing suite must loop suite-failed -> fix -> build -> suite")
	}
	if templateEdge(g, "suite", "fix") {
		t.Error("the suite must not reach fix directly — only a reported failure (SUITE-FAILED) may")
	}
	capped := false
	for _, e := range g.Edges {
		if e.From == "fix" && e.To == "build" && e.MaxIterations > 0 {
			capped = true
		}
	}
	if !capped {
		t.Error("the fix loop must be capped")
	}
	if fix := g.node("fix").Message; !strings.Contains(fix, "${output:suite}") || !strings.Contains(fix, "${failure_report}") {
		t.Error("the fix worker must get the suite's report and any rebuild failure")
	}
}

// Green CI ends the run; failing CI goes through the gate into the fix loop,
// and only a clean review reaches the push.
func TestCIFixTemplate(t *testing.T) {
	g := mustTemplate(t, "90-ci-fix")
	for _, e := range g.Edges {
		if e.From == "ci-green" && edgeOutcome(e) == OutcomeSuccess {
			t.Errorf("green CI must end the run, not route to %s", e.To)
		}
	}
	onlyReachedFrom(t, g, "fix-gate", "ci-green", OutcomeFailure)
	onlyReachedFrom(t, g, "push-fixes", "review", OutcomeSuccess)
	if !templateEdgeOn(g, "review", "fix", OutcomeFailure) {
		t.Error("review findings must loop back to fix")
	}
	fix := g.node("fix")
	if !strings.Contains(fix.Message, "${output:read-ci}") || !strings.Contains(fix.Message, "${failure_report}") {
		t.Error("the fix worker must get the CI read and the failure report")
	}
}

// Nothing merges before the review is clear, CI is green and a human approves;
// the tracker moves only after the merge. Open comments end at a hold that
// lists them and routes nowhere (MUX-187).
func TestPRMergeTemplate(t *testing.T) {
	g := mustTemplate(t, "110-pr-merge")
	onlyReachedFrom(t, g, "read-comments", "pr-exists", OutcomeSuccess)
	onlyReachedFrom(t, g, "ci-watch", "no-comments", OutcomeSuccess)
	onlyReachedFrom(t, g, "open-comments", "no-comments", OutcomeFailure)
	for _, e := range g.Edges {
		if e.From == "open-comments" {
			t.Errorf("open-comments must end the run, not route to %s", e.To)
		}
	}
	if hold := g.node("open-comments"); hold == nil || !strings.Contains(hold.Message, "${output:read-comments}") {
		t.Error("the open-comments hold must list the comments the read found")
	}
	if gate := g.node("merge-gate").Message; !strings.Contains(gate, "CI is green") || !strings.Contains(gate, "no unresolved review comments") {
		t.Errorf("merge-gate must state both checks it was reached on, got %q", gate)
	}
	onlyReachedFrom(t, g, "spec-closed", "ci-green", OutcomeSuccess)
	onlyReachedFrom(t, g, "merge-gate", "spec-closed", OutcomeSuccess)
	onlyReachedFrom(t, g, "spec-gate", "spec-closed", OutcomeFailure)
	var recheckFrom []string
	for _, e := range g.Edges {
		if e.To == "recheck-comments" {
			recheckFrom = append(recheckFrom, e.From+"/"+e.Outcome)
		}
	}
	if got := strings.Join(recheckFrom, ","); got != "merge-gate/,spec-gate/" {
		t.Errorf("recheck-comments must be reached only on the success of merge-gate or spec-gate (MUX-252), got %s", got)
	}
	onlyReachedFrom(t, g, "merge", "still-clear", OutcomeSuccess)
	onlyReachedFrom(t, g, "new-comments", "still-clear", OutcomeFailure)
	for _, e := range g.Edges {
		if e.From == "new-comments" {
			t.Errorf("new-comments must end the run, not route to %s", e.To)
		}
	}
	if hold := g.node("new-comments"); hold == nil || !strings.Contains(hold.Message, "${output:recheck-comments}") {
		t.Error("the new-comments hold must list the comments the recheck found")
	}
	if r := g.node("recheck-comments"); r == nil || r.Message != g.node("read-comments").Message {
		t.Error("the pre-merge recheck must be the same review read as read-comments")
	}
	onlyReachedFrom(t, g, "tracker-merged", "merge", OutcomeSuccess)
	if w := g.node("ci-watch"); w == nil || NormalizeBusRole(w.Role) != "watch" {
		t.Error("waiting on CI is a blocking watch — it belongs to the watch role, never an agent's own pane")
	}
}

// The defect loop runs dry into a terminal success, ships each defect only
// through its gate and a green, comment-free PR, and gives every defect the
// full budget of every inner loop. Its spec changes each pass, so no node may
// name the run's launch-time text. A phase's completion is read from the spec
// file: on 2026-11-13 plan answered verify-spec in its own format without the
// PHASE-COMPLETE token the loop then branched on, and a finished Phase 1
// parked at a stuck gate.
func TestDefectBacklogLoopTemplate(t *testing.T) {
	g := mustTemplate(t, "55-defect-backlog-loop")

	onlyReachedFrom(t, g, "finish", "activated", OutcomeFailure)
	for _, e := range g.Edges {
		if e.From == "finish" {
			t.Errorf("finish must end the run — a success with no edges completes it — not route to %s", e.To)
		}
	}

	for _, e := range g.Edges {
		if e.From == "update-spec" && e.To != "phases-left" {
			t.Errorf("update-spec routes to %s — a phase's completion is read from the spec, never from the reply", e.To)
		}
	}
	if c := g.node("phases-left"); c == nil || c.Conditions["spec_phases_remaining"] != true {
		t.Error("phases-left must branch on the spec file (spec_phases_remaining)")
	}

	onlyReachedFrom(t, g, "criteria", "close-spec", OutcomeFailure)
	onlyReachedFrom(t, g, "ship-gate", "close-spec", OutcomeSuccess)
	onlyReachedFrom(t, g, "merge", "no-comments", OutcomeSuccess)
	for _, e := range g.Edges {
		if e.To == "ship" && !(e.From == "ship-gate" || e.From == "ship-stuck-gate") {
			t.Errorf("ship reachable from %s — only its gates may release it", e.From)
		}
	}

	var outer *Edge
	for i := range g.Edges {
		if g.Edges[i].From == "merge" && g.Edges[i].To == "select" {
			outer = &g.Edges[i]
		}
	}
	if outer == nil || !outer.MaxIterationsFromBacklog {
		t.Fatal("merge->select must loop to the next defect, capped at the backlog's defect count")
	}
	if !templateEdgeOn(g, "phases-left", "refresh", OutcomeSuccess) {
		t.Error("the phase loop must re-enter implement through the freshness check")
	}
	for _, e := range g.Edges {
		if e.From == "phases-left" && e.To == "refresh" && !e.MaxIterationsFromActiveSpec {
			t.Error("the phase loop must be capped by the active spec when it fires — each defect's spec differs, so any fixed number truncates a longer one")
		}
	}
	resets := map[string]bool{}
	for _, r := range outer.ResetsIterations {
		resets[r] = true
	}
	runWide := map[string]bool{"merge->select": true, "merge-unverified->select": true, "activated->issue-started": true} // MUX-259: the roads to the next defect, and the budget
	for _, e := range g.Edges {
		if e.Capped() && !runWide[e.From+"->"+e.To] && !resets[e.From+"->"+e.To] {
			t.Errorf("merge->select does not reset %s->%s — the next defect would start on this one's spent budget", e.From, e.To)
		}
	}

	for _, n := range g.Nodes {
		for _, frozen := range []string{"${spec}", "${spec_title}", "${intent}"} {
			if strings.Contains(n.Message, frozen) {
				t.Errorf("node %s names %s, the run's launch text — the loop's spec changes every pass", n.ID, frozen)
			}
		}
	}

	if w, m := g.node("ci-watch"), mustTemplate(t, "110-pr-merge").node("ci-watch"); w == nil || m == nil || w.Message != m.Message || w.Role != m.Role {
		t.Error("the loop's CI watch must be 110-pr-merge's — one definition of green")
	}
}

// Driven through the executor with the real template: a selection that runs
// dry completes the run, one that broke fails it instead of reading as
// finished, and an activated defect starts the implement worker without
// reaching finish.
func TestDefectBacklogLoopEndsOnlyWhenTheBacklogRunsDry(t *testing.T) {
	for _, c := range []struct {
		name, selectReply, finishReply string
		wantRun                        string
		wantImplement                  bool
	}{
		{"backlog worked through", "Every remaining row is parked. NO-DEFECTS-REMAINING\nEXIT=0", "Confirmed.\nEXIT=0", GraphRunComplete, false},
		{"selection broke", "backlog.md could not be read\nEXIT=0", "The selection broke.\nEXIT=1", GraphRunFailed, false},
		{"defect activated", "DEFECT-ACTIVATED MUX-001 x docs/requirements/drafts/MUX-001-x.md\nEXIT=0", "", GraphRunRunning, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
			backlog := filepath.Join(repo, BacklogIndexPath)
			if err := os.MkdirAll(filepath.Dir(backlog), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(backlog, []byte("### Defects — prioritized\n\n| # | ID |\n|---|----|\n| 1 | MUX-001 |\n"), 0644); err != nil {
				t.Fatal(err)
			}
			freshSessionCheckout(t, repo)
			g, err := ParseGraph([]byte(builtinGraphJSON["55-defect-backlog-loop"]))
			if err != nil {
				t.Fatal(err)
			}
			run := createTestRun(t, g)
			fakeLiveSpawns(t)
			settle := func() {
				for i := 0; i < 6; i++ {
					step(t, runTestSession, run.ID)
				}
			}

			approveDefectLoopConsent(t, run)
			settle()
			completeSendNodeSentinel(t, runTestSession, run.ID, "preflight", "Branch main, tree clean. ON-MAIN\nEXIT=0")
			settle()
			completeSendNodeSentinel(t, runTestSession, run.ID, "select", c.selectReply)
			settle()
			if c.wantImplement {
				answerTrackerStage(t, run, "issue-started")
				settle()
			}
			if c.finishReply != "" {
				completeSendNodeSentinel(t, runTestSession, run.ID, "finish", c.finishReply)
				settle()
			}

			if impl := nodeState(t, runTestSession, run.ID, "implement"); (impl != GraphNodePending) != c.wantImplement {
				t.Errorf("implement %q, want started=%v", impl, c.wantImplement)
			}
			if c.wantImplement {
				if f := nodeState(t, runTestSession, run.ID, "finish"); f != GraphNodePending {
					t.Errorf("finish %q — an activated defect must not reach the loop's end", f)
				}
			}
			if r, _ := ReadGraphRun(runTestSession, run.ID); r.State != c.wantRun {
				t.Errorf("run %q, want %q", r.State, c.wantRun)
			}
		})
	}
}

// Driven through the executor with the real template: whatever plan's spec
// check says — a reply without a completion token, a failure verdict, no
// verdict at all — the loop reads the next phase from the spec and returns to
// implement, never parking at a gate or failing the run. Run 1794591418
// (2026-11-13) stopped at a stuck gate after every finished phase because
// plan's reply decided the routing.
func TestDefectBacklogLoopPhaseRoutingIgnoresTheVerdict(t *testing.T) {
	for _, c := range []struct{ name, reply string }{
		{"no completion token", "Phase 1 verified, 1/1. Phase 2 NOT complete: 0/1\nEXIT=0"},
		{"failure verdict", "Phase 2 NOT complete: 0/1\nEXIT=1"},
		{"no verdict", "Phase 1 verified, 1/1 checked."},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, run := driveDefectLoopToSpecCheck(t, "### Phase 1: A\n- [x] a\n### Phase 2: B\n- [ ] b\n", c.reply)
			assertDefectLoopFired(t, g, run, "phases-left", "refresh", OutcomeSuccess)
		})
	}
}

// With every phase done but an acceptance criterion open, the refused
// close-out sends a worker after the open items rather than parking at a
// gate: run 1794598296 (2026-11-13) parked on close-stuck-gate with three
// open criteria no phase step covered.
func TestDefectBacklogLoopRefusedCloseOutGoesToAWorker(t *testing.T) {
	spec := "### Phase 1: A\n- [x] a\n\n## Acceptance criteria\n\n- [ ] every script passes\n"
	g, run := driveDefectLoopToSpecCheck(t, spec, "Phase 1 verified, 1/1.\nEXIT=0")
	assertDefectLoopFired(t, g, run, "close-spec", "criteria", OutcomeFailure)
	if st := nodeState(t, runTestSession, run.ID, "criteria"); st == GraphNodePending {
		t.Errorf("criteria worker %q — the open acceptance item must be worked", st)
	}
}

// closeOutFixture is 50-spec-to-pr from close-spec on: the template's own
// close-out nodes and edges, with close-spec and the criteria worker as plain
// sends — close-spec unguarded — so a test's reply alone decides each.
func closeOutFixture(t *testing.T) *Graph {
	t.Helper()
	tmpl := mustTemplate(t, "50-spec-to-pr")
	g := &Graph{Name: "close-out", Start: "close-spec", Nodes: []Node{
		{ID: "close-spec", Type: NodeSend, Role: "plan", Action: "update-docs", Message: "close out"},
		{ID: "criteria", Type: NodeSend, Role: "edit", Action: "criteria", Message: "work the open items"},
	}}
	for _, id := range []string{"close-build", "close-test", "close-review", "close-verify", "final-gate"} {
		n := tmpl.node(id)
		if n == nil {
			t.Fatalf("50-spec-to-pr has no %s node", id)
		}
		g.Nodes = append(g.Nodes, *n)
	}
	for _, e := range tmpl.Edges {
		if g.node(e.From) != nil && g.node(e.To) != nil {
			g.Edges = append(g.Edges, e)
		}
	}
	return g
}

// answerCloseOut completes a running close-out node: build and test by
// history row, the rest by the verdict in their reply.
func answerCloseOut(t *testing.T, runID, nodeID, reply string) {
	t.Helper()
	switch nodeID {
	case "close-build", "close-test":
		completeSendNode(t, runTestSession, runID, nodeID, OutcomeSuccess)
	default:
		completeSendNodeSentinel(t, runTestSession, runID, nodeID, reply)
	}
	step(t, runTestSession, runID)
	step(t, runTestSession, runID)
}

func workRefusedCloseOut(t *testing.T, runID string) {
	t.Helper()
	answerCloseOut(t, runID, "close-spec", "REFUSED: 1 acceptance criterion open. EXIT=1")
	if s := nodeState(t, runTestSession, runID, "criteria"); s != GraphNodeRunning {
		t.Fatalf("criteria %q after a refused close-out, want running", s)
	}
	answerCloseOut(t, runID, "criteria", "Ran scripts/test-x.sh: 12 passed. EXIT=0")
	answerCloseOut(t, runID, "close-build", "")
	answerCloseOut(t, runID, "close-test", "")
	answerCloseOut(t, runID, "close-review", reviewClean)
	answerCloseOut(t, runID, "close-verify", "Ticked 1 criterion. EXIT=0")
}

// 50-spec-to-pr carried the close-stuck-gate that parked run 1794598296
// (2026-11-13) twice: a refused close-out is now worked, rebuilt, retested,
// reviewed and re-verified, and a retry that succeeds reaches final-gate with
// no human asked on the way.
func TestSpecToPRRefusedCloseOutIsWorkedNotGated(t *testing.T) {
	run := createTestRun(t, closeOutFixture(t))
	step(t, runTestSession, run.ID)

	workRefusedCloseOut(t, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "final-gate"); s != GraphNodePending {
		t.Fatalf("final-gate %q before the retried close-out answered, want pending", s)
	}
	answerCloseOut(t, run.ID, "close-spec", "Closed out. EXIT=0")
	if s := nodeState(t, runTestSession, run.ID, "final-gate"); s != GraphNodeWaiting {
		t.Errorf("final-gate %q after a successful retry, want waiting", s)
	}
}

// Past the cap the run fails rather than parking or looping: two refusals are
// worked, a third has no live edge.
func TestSpecToPRCloseOutWorkerIsCapped(t *testing.T) {
	run := createTestRun(t, closeOutFixture(t))
	step(t, runTestSession, run.ID)

	workRefusedCloseOut(t, run.ID)
	workRefusedCloseOut(t, run.ID)
	answerCloseOut(t, run.ID, "close-spec", "REFUSED: still open. EXIT=1")
	if !runFailed(t, run.ID) {
		t.Errorf("run not failed after a third refusal; criteria state %q", nodeState(t, runTestSession, run.ID, "criteria"))
	}
	if s := nodeState(t, runTestSession, run.ID, "final-gate"); s == GraphNodeWaiting {
		t.Error("a refused close-out past the cap must never reach final-gate")
	}
}

// approveDefectLoopConsent parks a fresh defect-loop run at its launch
// tracker consent and approves it as a person would (MUX-256).
func approveDefectLoopConsent(t *testing.T, run *GraphRun) {
	t.Helper()
	step(t, runTestSession, run.ID)
	pinActor(t, "")
	if err := ApproveGraphGate(runTestSession, run.ID, "tracker-consent"); err != nil {
		t.Fatalf("approving the tracker consent: %v", err)
	}
}

// answerTrackerStage completes a running tracker stage node as plan would; a
// stage already done was skipped — the fixture's defect has no tracking issue.
func answerTrackerStage(t *testing.T, run *GraphRun, id string) {
	t.Helper()
	if nodeState(t, runTestSession, run.ID, id) == GraphNodeDone {
		return
	}
	if nodeState(t, runTestSession, run.ID, id) != GraphNodeRunning {
		t.Fatalf("tracker stage %s is %q, want running", id, nodeState(t, runTestSession, run.ID, id))
	}
	completeSendNodeWithReply(t, runTestSession, run.ID, id, "plan", "Commented on the issue. EXIT=0")
}

// driveDefectLoopToSpecCheck runs the real 55-defect-backlog-loop through one
// pass of a defect whose active spec is specBody — preflight, select, a fake
// implement worker, build, test, review — and answers the spec check with
// reply, so callers can assert where the loop goes next.
func driveDefectLoopToSpecCheck(t *testing.T, specBody, reply string) (*Graph, *GraphRun) {
	t.Helper()
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	backlog := filepath.Join(repo, BacklogIndexPath)
	if err := os.MkdirAll(filepath.Dir(backlog), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backlog, []byte("### Defects — prioritized\n\n| # | ID |\n|---|----|\n| 1 | MUX-001 |\n"), 0644); err != nil {
		t.Fatal(err)
	}
	freshSessionCheckout(t, repo)
	g, err := ParseGraph([]byte(builtinGraphJSON["55-defect-backlog-loop"]))
	if err != nil {
		t.Fatal(err)
	}
	run := createTestRun(t, g)
	spec := filepath.Join(repo, "MUX-001-x.md")
	if err := os.WriteFile(spec, []byte(specBody), 0644); err != nil {
		t.Fatal(err)
	}
	if err := WriteActiveSpec(runTestSession, spec); err != nil {
		t.Fatal(err)
	}
	fakeSpawns(t, runTestSession)
	settle := func() {
		for i := 0; i < 8; i++ {
			step(t, runTestSession, run.ID)
		}
	}

	approveDefectLoopConsent(t, run)
	settle()
	completeSendNodeSentinel(t, runTestSession, run.ID, "preflight", "Branch main. ON-MAIN\nEXIT=0")
	settle()
	completeSendNodeSentinel(t, runTestSession, run.ID, "select", "DEFECT-ACTIVATED MUX-001 x "+spec+"\nEXIT=0")
	settle()
	answerTrackerStage(t, run, "issue-started")
	settle()
	completeSendNode(t, runTestSession, run.ID, "build", OutcomeSuccess)
	settle()
	completeSendNode(t, runTestSession, run.ID, "test", OutcomeSuccess)
	settle()
	completeSendNodeWithReply(t, runTestSession, run.ID, "review", "review", "0 must-fix, 0 should-fix, 0 nits. Approved.")
	settle()
	completeSendNodeWithReply(t, runTestSession, run.ID, "update-spec", "plan", reply)
	settle()
	return g, run
}

// assertDefectLoopFired asserts the run is still going, fired from->to once
// on outcome, and has no gate waiting.
func assertDefectLoopFired(t *testing.T, g *Graph, run *GraphRun, from, to, outcome string) {
	t.Helper()
	r, _ := ReadGraphRun(runTestSession, run.ID)
	if r.State != GraphRunRunning {
		t.Fatalf("run %q, want running", r.State)
	}
	if fires := r.EdgeFires[EdgeFireKey(Edge{From: from, To: to, Outcome: outcome})]; fires != 1 {
		var where []string
		for _, id := range []string{"implement", "build", "test", "review", "update-spec", "phases-left", "close-spec"} {
			where = append(where, id+"="+nodeState(t, runTestSession, run.ID, id))
		}
		t.Errorf("%s->%s fired %d times, want 1; nodes %v, fires %v", from, to, fires, where, r.EdgeFires)
	}
	for _, n := range g.Nodes {
		if n.Type == NodeWaitHuman && nodeState(t, runTestSession, run.ID, n.ID) == GraphNodeWaiting {
			t.Errorf("gate %s is waiting — the loop must not ask a human here", n.ID)
		}
	}
}

// A suite that outlives its budget may still be running, so the timeout must
// stop the run rather than start a fix worker beside it; a suite that reports
// its failures (SUITE-FAILED) is what releases the fix. Driven through the
// executor with the real template.
func TestIntegrationSuiteTimeoutNeverReleasesFix(t *testing.T) {
	for _, c := range []struct {
		name        string
		timeout     bool
		fixStarted  bool
		wantRunDone string
	}{
		{"timed out mid-run", true, false, GraphRunFailed},
		{"reported failing checks", false, true, GraphRunRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, err := ParseGraph([]byte(builtinGraphJSON["60-integration-suite"]))
			if err != nil {
				t.Fatal(err)
			}
			freshSessionCheckout(t, "")
			run := createTestRun(t, g)
			fakeLiveSpawns(t)
			step(t, runTestSession, run.ID)
			if s := nodeState(t, runTestSession, run.ID, "suite"); s != GraphNodeRunning {
				t.Fatalf("suite %q, want running", s)
			}
			if c.timeout {
				past := time.Now().Unix() - int64(nodeTimeoutSecs(g.node("suite"))) - 60
				if err := MutateNodeStatus(runTestSession, run.ID, "suite", func(s *GraphNodeStatus) { s.StartedAt = past }); err != nil {
					t.Fatal(err)
				}
			} else {
				completeSendNodeSentinel(t, runTestSession, run.ID, "suite", "2 scripts ran. SUITE-FAILED: test-x (check y)\nEXIT=1")
			}
			for i := 0; i < 5; i++ {
				step(t, runTestSession, run.ID)
			}

			fix := nodeState(t, runTestSession, run.ID, "fix")
			if started := fix != GraphNodePending && fix != GraphNodeSkipped; started != c.fixStarted {
				t.Errorf("fix state %q, want started=%v", fix, c.fixStarted)
			}
			if c.fixStarted {
				st, _ := ReadNodeStatus(runTestSession, run.ID, "fix")
				e, ok := findSpawnByRole(runTestSession, st.TaskID)
				if !ok || !strings.Contains(e.Task, "SUITE-FAILED: test-x (check y)") {
					t.Errorf("the fix worker must be told which checks failed — the condition hop drops ${failure_report}; got task %q", e.Task)
				}
			}
			if r, _ := ReadGraphRun(runTestSession, run.ID); r.State != c.wantRunDone {
				t.Errorf("run %q, want %q", r.State, c.wantRunDone)
			}
		})
	}
}

// A node that waits on long work gets a budget beyond the 600s default: an
// expired task fails the node, so the full serial suite would route to its fix
// worker while still running, and a CI wait would fail a green run.
func TestLongRunningNodesOutlastTheDefaultBudget(t *testing.T) {
	for _, c := range []struct{ tpl, node string }{
		{"60-integration-suite", "suite"},
		{"110-pr-merge", "ci-watch"},
		{"55-defect-backlog-loop", "ci-watch"},
	} {
		n := mustTemplate(t, c.tpl).node(c.node)
		if got := nodeTimeoutSecs(n); got < 3600 {
			t.Errorf("%s %s budget = %ds, want at least an hour — the default 600s expires mid-run", c.tpl, c.node, got)
		}
	}
	if got := nodeTimeoutSecs(&Node{}); got != 600 {
		t.Errorf("default budget = %d, want 600 (control: the override is what raises it)", got)
	}
}

// boundedSendDelegations lists the role:action pairs a builtin send may target
// on the 600s default cap: delegations that answer well inside it. Adding a
// pair claims that; work that can outrun the cap sets timeout_secs, and
// open-ended agent work is a spawn, which carries no task clock (MUX-162).
var boundedSendDelegations = map[string]bool{
	"build:build": true, "test:test": true, "review:review": true,
	"commit:checkout": true, "commit:commit": true, "commit:pr-read": true, "commit:comment": true,
	"commit:pr-checkout": true, "commit:pr-diff": true, "commit:rebase": true, "commit:push": true,
	"plan:verify-spec": true, "plan:close-spec": true, "plan:defect-select": true, "plan:defect-loop-done": true,
	"plan:story-select": true, "plan:story-loop-done": true,
	"plan:story-read": true, "plan:issue-read": true, "plan:update-docs": true,
	"plan:jira-write": true, "plan:issue-write": true,
	"plan:record-decision": true, "plan:docs-fix": true,
	"deploy:deploy": true, "run:run": true, "watch:watch": true,
}

// unboundedSend reports whether n is a send left on the default cap that is not
// a bounded delegation.
func unboundedSend(n Node) bool {
	return n.Type == NodeSend && n.TimeoutSec == 0 && !boundedSendDelegations[n.Role+":"+n.Action]
}

// On 2026-09-09 commit-pr-review-loop's fix step was a send to edit on the
// default cap; it expired at 602s mid-fix and failed a run whose fix shipped.
// Every builtin send is a bounded delegation or carries its own cap, and the
// review fix is a clock-free spawn. The old shape is the negative control.
func TestBuiltinSendNodesAreBoundedDelegations(t *testing.T) {
	old := Node{ID: "c", Type: NodeSend, Role: "edit", Action: "edit", Message: "Address the PR review comments"}
	if !unboundedSend(old) {
		t.Fatal("the 2026-09-09 fix shape must read as unbounded — the rule below could never fail")
	}
	for name, src := range builtinGraphJSON {
		g, err := ParseGraph([]byte(src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, n := range g.Nodes {
			if unboundedSend(n) {
				t.Errorf("%s %s sends %s:%s on the 600s default — set timeout_secs, make it a spawn, or list it as bounded",
					name, n.ID, n.Role, n.Action)
			}
		}
	}
	if fix := mustTemplate(t, "80-pr-review-fix").node("fix"); fix == nil || fix.Type != NodeSpawn || fix.TimeoutSec != 0 {
		t.Errorf("80-pr-review-fix fix must be a spawn with no timeout_secs — it ends on its reply, not a clock; got %+v", fix)
	}
}

// loopFixesFoundDefects is the sentence every 55-defect-backlog-loop worker
// carries: the loop exists to work the backlog down, so a defect a worker
// finds is fixed in the run rather than filed (user rule, 2026-12-04).
const loopFixesFoundDefects = "never filed as a new spec or issue: this loop works through the backlog, it does not grow it"

// TestDefectLoopWorkersFixFoundDefectsInPlace requires the sentence in every
// spawn message of 55-defect-backlog-loop, both forms. Another template's
// spawn is the negative control: the check must be able to fail.
// TestDefectLoopOneCyclePerDefect pins the 2026-12-04 speed-up: across four
// defects a build, test and review after every phase cost 49 test runs and
// 42 reviews, and Copilot then raised classes the local review had passed.
// implement asks for every open phase in one pass, and both review nodes
// carry the Copilot-class checklist; 30-build-test-review's review is the
// negative control, so the check can fail.
func TestDefectLoopOneCyclePerDefect(t *testing.T) {
	g := mustTemplate(t, "55-defect-backlog-loop")
	if msg := g.node("implement").Message; !strings.Contains(msg, "EVERY later open phase") || !strings.Contains(msg, "${current_phase}") {
		t.Errorf("implement does not ask for every open phase in one pass from ${current_phase}: %q", msg)
	}
	for _, id := range []string{"review", "pr-review"} {
		if !strings.Contains(g.node(id).Message, prRiskChecklist) {
			t.Errorf("55-defect-backlog-loop %s lacks the Copilot-class checklist", id)
		}
	}
	if strings.Contains(mustTemplate(t, "30-build-test-review").node("review").Message, prRiskChecklist) {
		t.Fatal("negative control: 30-build-test-review's review carries the checklist — the check above could never fail")
	}
	if strings.ContainsAny(prRiskChecklist, "\"\\") {
		t.Error("prRiskChecklist is spliced into JSON and must carry no double quote or backslash")
	}
	if c := g.node("phases-left"); c == nil || c.Conditions["spec_phases_remaining"] != true {
		t.Error("the per-phase safety net is gone: a phase the pass left open must still loop back")
	}
}

func TestDefectLoopWorkersFixFoundDefectsInPlace(t *testing.T) {
	if strings.Contains(mustTemplate(t, "80-pr-review-fix").node("fix").Message, loopFixesFoundDefects) {
		t.Fatal("negative control: 80-pr-review-fix's fix carries the sentence — the check below could never fail")
	}
	spawns := 0
	for _, n := range mustTemplate(t, "55-defect-backlog-loop").Nodes {
		if n.Type != NodeSpawn {
			continue
		}
		spawns++
		for form, msg := range map[string]string{"message": n.Message, "message_no_open_phase": n.MessageNoOpenPhase} {
			if msg != "" && !strings.Contains(msg, loopFixesFoundDefects) {
				t.Errorf("55-defect-backlog-loop %s %s does not tell the worker to fix found defects in place", n.ID, form)
			}
		}
	}
	if spawns < 3 {
		t.Errorf("found %d spawn nodes in 55-defect-backlog-loop, want implement, fix and pr-fix at least", spawns)
	}
}

// TestCIWatchAsksForTheExitLine pins the 2026-12-04 hold: watch answered PR
// #301's ci-watch "CI-GREEN — …" with no EXIT= line, the node resolved unknown
// and the loop parked for a manual approval though CI was green. Every
// ci-watch must ask for the line, and a reply that follows it must decide.
func TestCIWatchAsksForTheExitLine(t *testing.T) {
	watches := 0
	for _, name := range []string{"55-defect-backlog-loop", "80-pr-review-fix", "90-ci-fix", "110-pr-merge"} {
		for _, n := range mustTemplate(t, name).Nodes {
			if n.ID != "ci-watch" {
				continue
			}
			watches++
			if !strings.Contains(n.Message, "End the reply with the verdict line EXIT=<n>") {
				t.Errorf("%s ci-watch does not ask watch for an EXIT= line", name)
			}
		}
	}
	if watches == 0 {
		t.Fatal("no ci-watch node found — the check above never ran")
	}
	if outcome, ok := parseExitSentinel("CI-GREEN — PR #301 head 35485d7: test pass\nEXIT=0"); !ok || outcome != OutcomeSuccess {
		t.Errorf("a reply following the instruction resolves %q (found=%v), want success", outcome, ok)
	}
	if _, ok := parseExitSentinel("CI-GREEN — PR #301 head 35485d7: test pass"); ok {
		t.Error("negative control: the 2026-12-04 reply carried no EXIT= line, yet a sentinel was found")
	}
}

// TestReviewFixOutlivesTheSendCap replays the 2026-09-09 timeline (MUX-162): a
// review fix answered 700s after dispatch. The old send-on-the-default-cap
// shape expires first and fails its run; 80-pr-review-fix's spawn has no clock,
// so the same late reply completes it and dispatches build.
func TestReviewFixOutlivesTheSendCap(t *testing.T) {
	const fixSecs = 700

	t.Run("a send on the default cap expires mid-fix", func(t *testing.T) {
		g := &Graph{Name: "old-fix", Start: "c",
			Nodes: []Node{{ID: "c", Type: NodeSend, Role: "edit", Action: "edit", Message: "Address the PR review comments"}}}
		run := createTestRun(t, g)
		step(t, runTestSession, run.ID)
		st, err := ReadNodeStatus(runTestSession, run.ID, "c")
		if err != nil || st.State != GraphNodeRunning {
			t.Fatalf("c state %+v (%v), want running", st, err)
		}
		task, err := ReadTask(runTestSession, st.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		task.SentAt -= fixSecs
		if err := writeTask(runTestSession, task); err != nil {
			t.Fatal(err)
		}
		step(t, runTestSession, run.ID)

		if st, _ = ReadNodeStatus(runTestSession, run.ID, "c"); st.Outcome != OutcomeFailure {
			t.Errorf("c at %ds: state %q outcome %q, want failure — the default cap must expire", fixSecs, st.State, st.Outcome)
		}
		if r, _ := ReadGraphRun(runTestSession, run.ID); r.State != GraphRunFailed {
			t.Errorf("run %q, want failed", r.State)
		}
	})

	t.Run("the 80-pr-review-fix worker completes on its reply", func(t *testing.T) {
		pinActor(t, "")
		freshSessionCheckout(t, "")
		run := createTestRun(t, mustTemplate(t, "80-pr-review-fix"))
		fakeLiveSpawns(t)
		origAlive := spawnWorkerAliveFn
		spawnWorkerAliveFn = func(string, SpawnEntry) bool { return true }
		t.Cleanup(func() { spawnWorkerAliveFn = origAlive })

		settle := func() {
			for i := 0; i < 3; i++ {
				step(t, runTestSession, run.ID)
			}
		}
		stepPastTrackerResolve(t, run.ID, "find-pr")
		completeSendNodeWithReply(t, runTestSession, run.ID, "find-pr", "commit", "PR-CONFIRMED #78 https://example.test/pull/78 EXIT=0")
		settle()
		completeSendNodeWithReply(t, runTestSession, run.ID, "read-comments", "commit",
			"Unresolved: comment 2987 at bus/graph_exec.go:412 asks to stream the rollout scan EXIT=0")
		settle()
		if s := nodeState(t, runTestSession, run.ID, "fix-gate"); s != GraphNodeWaiting {
			t.Fatalf("fix-gate state %q, want waiting", s)
		}
		if err := ApproveGraphGate(runTestSession, run.ID, "fix-gate"); err != nil {
			t.Fatalf("approve: %v", err)
		}
		settle()
		settle() // fix-gate -> refresh -> fix

		st, _ := ReadNodeStatus(runTestSession, run.ID, "fix")
		if st.State != GraphNodeRunning {
			t.Fatalf("fix state %q, want running", st.State)
		}
		e, ok := findSpawnByRole(runTestSession, st.TaskID)
		if !ok {
			t.Fatalf("no worker for fix (%s)", st.TaskID)
		}
		if _, err := ConsumeByID(runTestSession, st.TaskID, e.SeedMsgID); err != nil {
			t.Fatalf("worker reads its seed: %v", err)
		}
		if err := MutateNodeStatus(runTestSession, run.ID, "fix", func(s *GraphNodeStatus) {
			s.StartedAt = time.Now().Unix() - fixSecs
		}); err != nil {
			t.Fatal(err)
		}
		settle()
		if s := nodeState(t, runTestSession, run.ID, "fix"); s != GraphNodeRunning {
			t.Fatalf("fix %q at %ds, want running — a worker mid-fix has no clock to expire on", s, fixSecs)
		}

		answerSpawnWith(t, runTestSession, st.TaskID, "Comment 2987: streamed the rollout scan (bus/graph_exec.go:412). EXIT=0")
		settle()
		if st, _ = ReadNodeStatus(runTestSession, run.ID, "fix"); st.State != GraphNodeDone || st.Outcome != OutcomeSuccess {
			t.Errorf("fix state %q outcome %q, want done/success on the reply", st.State, st.Outcome)
		}
		if s := nodeState(t, runTestSession, run.ID, "build"); s != GraphNodeRunning {
			t.Errorf("build state %q, want running — the fix's reply proceeds to the build", s)
		}
	})
}

// Every PR-lookup node declares the EXIT convention and names the token its
// condition branches on (see TestPRReviewFixQuestionNodesDeclareExitConvention).
func TestWorkflowQuestionNodesDeclareExitConvention(t *testing.T) {
	for _, name := range []string{"90-ci-fix", "110-pr-merge"} {
		n := mustTemplate(t, name).node("find-pr")
		if n == nil || !strings.Contains(n.Message, "exits zero EITHER WAY") || !strings.Contains(n.Message, "NO-PR-FOUND") {
			t.Errorf("%s find-pr must declare a zero exit either way and name NO-PR-FOUND", name)
		}
	}
}
