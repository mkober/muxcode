package bus

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// MUX-258 Phase 3: 57-epic-story-loop's shape — what its gates release, where
// its failures lead, and what its loop edge resets.

func storyLoop(t *testing.T) (*Graph, map[string]*Node) {
	t.Helper()
	g := mustTemplate(t, EpicStoryLoopTemplate)
	byID := make(map[string]*Node, len(g.Nodes))
	for i := range g.Nodes {
		byID[g.Nodes[i].ID] = &g.Nodes[i]
	}
	return g, byID
}

// reachedFrom is every node reachable from the targets of from's edges on
// outcome, along edges of any outcome.
func reachedFrom(g *Graph, from, outcome string) map[string]bool {
	seen := map[string]bool{}
	var queue []string
	for _, e := range g.Edges {
		if e.From == from && edgeOutcome(e) == outcome {
			queue = append(queue, e.To)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		for _, e := range g.Edges {
			if e.From == id {
				queue = append(queue, e.To)
			}
		}
	}
	return seen
}

func TestEpicStoryLoopTemplate(t *testing.T) {
	g, byID := storyLoop(t)
	if !g.AutoApprovable || !g.RequiresJiraIntent || g.Start != "tracker-resolve" {
		t.Fatalf("auto_approvable %v, requires_jira_intent %v, start %q", g.AutoApprovable, g.RequiresJiraIntent, g.Start)
	}

	consent := ""
	var hold []string
	for _, n := range g.Nodes {
		if n.TrackerConsent {
			consent = n.ID
		}
		if n.NeverAutoApprove {
			hold = append(hold, n.ID)
		}
	}
	sort.Strings(hold)
	if want := "merge-stuck-gate,pr-sync-conflict,ship-stuck-gate,sync-conflict"; strings.Join(hold, ",") != want {
		t.Errorf("never_auto_approve gates %v, want exactly %s", hold, want)
	}

	beforeConsent := g.territoryStoppingAt(byID, g.Start, func(n *Node) bool { return n.TrackerConsent })
	beforeOrdinaryGate := g.territoryStoppingAt(byID, g.Start, func(n *Node) bool { return n.Type == NodeWaitHuman && !n.TrackerConsent })
	commits, writes := 0, 0
	for _, n := range g.Nodes {
		if !NodeRequiresGate(&n) {
			continue
		}
		if gatedTrackerWriteActions[n.Action] {
			writes++
			if beforeConsent[n.ID] {
				t.Errorf("tracker write %s is reachable without the tracker consent", n.ID)
			}
			continue
		}
		commits++
		if beforeOrdinaryGate[n.ID] {
			t.Errorf("commit node %s is reachable without an ordinary gate", n.ID)
		}
		if g.commitTerritory(byID, consent)[n.ID] {
			t.Errorf("the tracker consent releases commit node %s", n.ID)
		}
	}
	if commits == 0 || writes == 0 {
		t.Errorf("%d commit and %d tracker nodes checked — the template lost its mutations", commits, writes)
	}
}

// A failed or untracked resolve has no road to select, and a failed branch
// switch none to draft; the success roads are the negative controls.
func TestEpicStoryLoopFailuresStopTheLoop(t *testing.T) {
	g, _ := storyLoop(t)
	for _, tc := range []struct{ from, outcome, target string }{
		{"tracker-resolve", OutcomeFailure, "select"},
		{"tracker-resolve", "unknown", "select"},
		{"tracked", OutcomeFailure, "select"},
		{"adopt-branch", OutcomeFailure, "draft"},
		{"to-main", OutcomeFailure, "select"},
	} {
		if reachedFrom(g, tc.from, tc.outcome)[tc.target] {
			t.Errorf("a %s %s has a road to %s", tc.from, tc.outcome, tc.target)
		}
	}
	for _, tc := range []struct{ from, target string }{
		{"tracked", "select"}, {"adopt-branch", "draft"}, {"to-main", "select"},
	} {
		if !reachedFrom(g, tc.from, OutcomeSuccess)[tc.target] {
			t.Errorf("control: a %s success does not reach %s", tc.from, tc.target)
		}
	}
}

// Every outcome of the advisory tracker-done stage loops to select, capped,
// resetting every inner loop's budget for the next story.
func TestEpicStoryLoopNextStoryEdges(t *testing.T) {
	g, _ := storyLoop(t)
	var outer []Edge
	for _, e := range g.Edges {
		if e.From == "tracker-done" {
			outer = append(outer, e)
		}
	}
	if len(outer) != 3 {
		t.Fatalf("tracker-done has %d edges, want one per outcome", len(outer))
	}
	for _, e := range outer {
		if e.To != "select" || e.MaxIterations != 30 || !slices.Contains(e.ClearsOutputs, "criteria") {
			t.Errorf("tracker-done edge %+v: want select, capped at 30, clearing criteria", e)
		}
		reset := map[string]bool{}
		for _, ref := range e.ResetsIterations {
			reset[ref] = true
			for _, inner := range g.resetTargets(ref) {
				for _, r := range inner.ResetsIterations {
					reset[r] = true
				}
			}
		}
		for _, inner := range g.Edges {
			if inner.Capped() && inner.From != "tracker-done" && !reset[inner.From+"->"+inner.To] {
				t.Errorf("tracker-done -%s-> select leaves %s->%s's budget spent for the next story", edgeOutcome(e), inner.From, inner.To)
			}
		}
	}
}

// Each tracker message names the one story the active doc is for, never the
// selection's report, which names the epic's other stories.
func TestEpicStoryLoopStagesNameOneStory(t *testing.T) {
	g, byID := storyLoop(t)
	if !strings.Contains(byID["finish"].Message, "${output:select}") {
		t.Fatal("control: finish no longer carries the selection's report — the check below could never fail")
	}
	messages := map[string]string{"tracker_notice": g.TrackerNotice}
	for _, n := range g.Nodes {
		if gatedTrackerWriteActions[n.Action] {
			messages[n.ID] = n.Message
		}
	}
	for id, msg := range messages {
		if strings.Contains(msg, "${output:select}") || strings.Contains(msg, "${output:tracker-resolve}") {
			t.Errorf("%s interpolates a report naming other stories", id)
		}
		if !strings.Contains(msg, "story=${active_story}") {
			t.Errorf("%s does not name story=${active_story}", id)
		}
	}
}

// The skip rules and the clean-tree rule live only in message text, which the
// stubbed integration test cannot exercise, so they are pinned here.
func TestEpicStoryLoopMessagesCarryTheRules(t *testing.T) {
	_, byID := storyLoop(t)
	for id, wants := range map[string][]string{
		"select":       {"In Progress story first", "is blocked by", "names a repository other than this one", "more than one branch", "completed/", "STORY-HAS-BRANCH", "NO-STORIES-REMAINING", "Write no doc"},
		"to-main":      {cleanTreeCheck},
		"adopt-branch": {cleanTreeCheck},
		"draft":        {"one implementation phase per existing subtask", "Phase <n>: <subtask key>", "never create a subtask", "rather than overwrite"},
		"close-spec":   {"a repo without that file needs nothing there"},
		"ship":         {"stay on it", "reuse it", "--force-with-lease", "no Closes line"},
	} {
		for _, want := range wants {
			if !strings.Contains(byID[id].Message, want) {
				t.Errorf("%s lacks %q", id, want)
			}
		}
	}
}

// An intent that is not one Jira key is refused at launch; an epic key starts
// the run.
func TestEpicStoryLoopRequiresAJiraKey(t *testing.T) {
	g, _ := storyLoop(t)
	useTempBusDir(t)
	for _, intent := range []string{"", "work the epic", "PBP1-5337 PBP1-5338", "pbp1-5337"} {
		if _, err := CreateGraphRun(runTestSession, g, g.Name, intent); err == nil || !strings.Contains(err.Error(), "Jira key") {
			t.Errorf("intent %q: err = %v, want a refusal naming a Jira key", intent, err)
		}
	}
	if _, err := CreateGraphRun(runTestSession, g, g.Name, "PBP1-5337"); err != nil {
		t.Errorf("an epic key was refused: %v", err)
	}
}

// driveStoryLoopToPreflight starts a run, resolves one story, has a person
// approve the consent and steps until preflight is dispatched.
func driveStoryLoopToPreflight(t *testing.T) *GraphRun {
	t.Helper()
	pinCompiledAuthorities(t)
	pinActor(t, "auto")
	g, _ := storyLoop(t)
	useTempBusDir(t)
	run, err := CreateGraphRun(runTestSession, g, g.Name, "PBP1-5337")
	if err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	completeSendNodeWithReply(t, runTestSession, run.ID, "tracker-resolve", "plan", "TRACKED epic=PBP1-5337 stories=PBP1-5367 subtasks=none\nEXIT=0")
	for i := 0; i < 3 && nodeState(t, runTestSession, run.ID, "tracker-consent") != GraphNodeWaiting; i++ {
		step(t, runTestSession, run.ID)
	}
	pinActor(t, "")
	if err := ApproveGraphGate(runTestSession, run.ID, "tracker-consent"); err != nil {
		t.Fatalf("approving the consent: %v", err)
	}
	for i := 0; i < 3 && nodeState(t, runTestSession, run.ID, "preflight") != GraphNodeRunning; i++ {
		step(t, runTestSession, run.ID)
	}
	return run
}

// A dirty main stops the loop at preflight — before select, so no story is
// drafted over unrelated edits or shipped with them. A clean main is the
// control: it reaches select.
func TestEpicStoryLoopDirtyMainStopsBeforeSelect(t *testing.T) {
	for _, tc := range []struct {
		name, reply, selectState, state string
	}{
		{"clean main", "ON-MAIN — the tree is clean\nEXIT=0", GraphNodeRunning, GraphRunRunning},
		{"dirty main", "ON-MAIN\n?? stray.txt\n M lib/app.ts\nEXIT=1", GraphNodePending, GraphRunFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := driveStoryLoopToPreflight(t)
			completeSendNodeWithReply(t, runTestSession, run.ID, "preflight", "commit", tc.reply)
			for i := 0; i < 3 && nodeState(t, runTestSession, run.ID, "select") == GraphNodePending; i++ {
				step(t, runTestSession, run.ID)
			}
			if s := nodeState(t, runTestSession, run.ID, "select"); s != tc.selectState {
				t.Errorf("select %q, want %q", s, tc.selectState)
			}
			r, err := ReadGraphRun(runTestSession, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if r.State != tc.state {
				t.Errorf("run %q, want %q", r.State, tc.state)
			}
		})
	}
	if !strings.Contains(mustTemplate(t, EpicStoryLoopTemplate).node("preflight").Message, dirtyTreeStops) {
		t.Error("preflight no longer tells the commit agent to fail on a dirty tree")
	}
}

// An adopted branch whose name does not start with the key —
// feature-PBP1-5367-auth — still yields a doc named for the key, so every
// stage names the story and a later selection finds its completed doc. A doc
// named after that branch is the negative control: it names no story.
func TestEpicStoryLoopAdoptedBranchKeepsStoryIdentity(t *testing.T) {
	g, byID := storyLoop(t)
	draft := byID["draft"].Message
	for _, want := range []string{"<key>-<kebab-case slug of the summary>.md, on main and on an adopted branch alike", "the filename must start with the key"} {
		if !strings.Contains(draft, want) {
			t.Errorf("draft lacks %q", want)
		}
	}
	if strings.Contains(draft, "is the current branch") {
		t.Error("draft still names a new doc after the current branch")
	}
	if !strings.Contains(byID["select"].Message, "holds a doc whose filename starts with its key") {
		t.Error("select's completed-doc skip no longer reads the key prefix draft writes")
	}

	useTempBusDir(t)
	if err := os.MkdirAll(BusDir(runTestSession), 0755); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	run := &GraphRun{ID: "r", Intent: "PBP1-5337"}
	for file, want := range map[string]string{
		"PBP1-5367-auth.md":         "story=PBP1-5367",
		"feature-PBP1-5367-auth.md": "story=none",
	} {
		spec := filepath.Join(repo, file)
		if err := os.WriteFile(spec, []byte("# doc\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := WriteActiveSpec(runTestSession, spec); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"tracker-started", "tracker-done"} {
			if got := interpolateGraphMessage(runTestSession, run, g.node(id).Message, ""); !strings.Contains(got, want) {
				t.Errorf("%s with active doc %s does not name %s", id, file, want)
			}
		}
	}
}

// An untracked resolve fails the run through resolve-failed; select is never
// dispatched.
func TestEpicStoryLoopUntrackedResolveFailsTheRun(t *testing.T) {
	pinCompiledAuthorities(t)
	g, _ := storyLoop(t)
	useTempBusDir(t)
	run, err := CreateGraphRun(runTestSession, g, g.Name, "PBP1-5337")
	if err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	completeSendNodeWithReply(t, runTestSession, run.ID, "tracker-resolve", "plan", "UNTRACKED EXIT=0")
	for i := 0; i < 3 && nodeState(t, runTestSession, run.ID, "resolve-failed") != GraphNodeRunning; i++ {
		step(t, runTestSession, run.ID)
	}
	completeSendNodeWithReply(t, runTestSession, run.ID, "resolve-failed", "plan", "The resolve reported UNTRACKED.\nEXIT=1")
	for i := 0; i < 3; i++ {
		step(t, runTestSession, run.ID)
	}
	r, err := ReadGraphRun(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != GraphRunFailed {
		t.Errorf("run %q, want failed", r.State)
	}
	if s := nodeState(t, runTestSession, run.ID, "select"); s != GraphNodePending {
		t.Errorf("select %q, want never dispatched", s)
	}
}
