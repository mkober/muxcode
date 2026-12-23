package bus

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// runWorker registers a graph worker of runID at node and returns its role.
func runWorker(t *testing.T, runID, node string) string {
	t.Helper()
	role := "spawn-w0rk3r01"
	if err := WriteSpawnEntries(runTestSession, []SpawnEntry{
		{ID: "1-" + role, SpawnRole: role, RunID: runID, NodeID: node, Status: "running"},
	}); err != nil {
		t.Fatal(err)
	}
	return role
}

// MUX-268 D1: a file a run's worker names in a tool call and changes — any
// path, not only plan's doc scope — is the run's own, labelled with the node.
func TestWorkerToolCallsAreTheRunsOwn(t *testing.T) {
	repo, run := ownWritesFixture(t)
	w := runWorker(t, run.ID, "implement")
	toolCall(t, w, repo, "Write", "pnpm-workspace.yaml", func() { writeRepoFile(t, repo, "pnpm-workspace.yaml", "packages: [app]\n") })
	toolCall(t, w, repo, "Edit", "main.go", func() { writeRepoFile(t, repo, "main.go", "package main\n\nfunc main() {}\n") })
	own, err := RunOwnUncommittedWrites(runTestSession, run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ownWritePaths(own), []string{"main.go", "pnpm-workspace.yaml"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("own = %v, want %v", got, want)
	}
	for _, w := range own {
		if w.Node != "implement" {
			t.Errorf("%s labelled %q, want the worker's node", w.Path, w.Node)
		}
	}
}

// TestWorkerSideEffectIsNotAttributed is Phase 2's negative control: a file
// the worker's command changes without naming it (a reinstall's lockfile), and
// a stranger's file the worker then edits, stay foreign (D1) — so the record
// cannot widen to "whatever changed while the worker ran".
//
// muxcode:control
func TestWorkerSideEffectIsNotAttributed(t *testing.T) {
	repo, run := ownWritesFixture(t)
	w := runWorker(t, run.ID, "implement")
	writeRepoFile(t, repo, "stray.txt", "a person's edit\n")
	toolCall(t, w, repo, "Bash", "pnpm install", func() { writeRepoFile(t, repo, "pnpm-lock.yaml", "lockfileVersion: 9\n") })
	toolCall(t, w, repo, "Write", "stray.txt", func() { writeRepoFile(t, repo, "stray.txt", "and the worker's\n") })
	if got := ownPaths(t, run.ID); len(got) != 0 {
		t.Fatalf("nothing here is the run's own, got %v", got)
	}
}

// A worker writes for its own run only, and an agent that is no run's worker
// records nothing — plan alone writes for every running run.
func TestWorkerWritesOnlyForItsOwnRun(t *testing.T) {
	repo, run := ownWritesFixture(t)
	other, err := CreateGraphRun(runTestSession, linearGraph(), "t2", "other intent")
	if err != nil {
		t.Fatal(err)
	}
	w := runWorker(t, run.ID, "fix")
	toolCall(t, w, repo, "Write", "app.ts", func() { writeRepoFile(t, repo, "app.ts", "export {}\n") })
	toolCall(t, "build", repo, "Write", "build.log", func() { writeRepoFile(t, repo, "build.log", "ok\n") })
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"app.ts"}) {
		t.Errorf("own(run) = %v, want only the worker's file", got)
	}
	if got := ownPaths(t, other.ID); len(got) != 0 {
		t.Errorf("own(other run) = %v, want none", got)
	}
}

// D3: an adopting gate adopts exactly what it listed, at the content it
// showed; a file changed after the listing is not adopted, so the check after
// the gate meets it again instead of carrying unseen content into a commit.
func TestAdoptGateAdoptsOnlyWhatItShowed(t *testing.T) {
	repo, run := ownWritesFixture(t)
	writeRepoFile(t, repo, "a.txt", "a\n")
	writeRepoFile(t, repo, "b.txt", "b\n")
	files, err := snapshotForeignFiles(runTestSession, run.ID, "tree-gate")
	if err != nil || !reflect.DeepEqual(files, []string{"a.txt", "b.txt"}) {
		t.Fatalf("listed %v, %v", files, err)
	}
	if p := adoptGatePrompt("Adopt?", files); !strings.Contains(p, "a.txt, b.txt") {
		t.Errorf("the prompt must name the files it adopts: %q", p)
	}
	writeRepoFile(t, repo, "b.txt", "b, changed after the gate was shown\n")
	if err := adoptForeignFiles(runTestSession, run.ID, "tree-gate", ActorUser); err != nil {
		t.Fatal(err)
	}
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("own = %v, want only the unchanged a.txt", got)
	}
	if out, err := exec.Command("git", "-C", repo, "stash", "list").Output(); err != nil || len(out) != 0 {
		t.Errorf("nothing may be stashed: %q %v", out, err)
	}
}

// D4: a gate's approval is kept only on the user's retry of the scope the run
// last worked; each other case says why it asks again.
func TestRetryKeepsGateOnlyForTheUsersSameScope(t *testing.T) {
	repo, run := ownWritesFixture(t)
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); keep || !strings.Contains(why, "no branch or story") {
		t.Errorf("no recorded scope: keep=%v %q", keep, why)
	}
	if err := WriteActiveSpec(runTestSession, "docs/requirements/drafts/PBP1-1-a.md"); err != nil {
		t.Fatal(err)
	}
	recordRunScope(runTestSession, run.ID)
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); !keep {
		t.Errorf("the user's same-scope retry must keep the gate: %q", why)
	}
	if keep, why := retryKeepsGate(runTestSession, run.ID, "edit"); keep || !strings.Contains(why, "edit") {
		t.Errorf("a retry by edit must ask again, saying so: keep=%v %q", keep, why)
	}
	if err := WriteActiveSpec(runTestSession, "docs/requirements/drafts/PBP1-2-b.md"); err != nil {
		t.Fatal(err)
	}
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); keep || !strings.Contains(why, "PBP1-2-b") {
		t.Errorf("another story must ask again, naming it: keep=%v %q", keep, why)
	}
	if err := WriteActiveSpec(runTestSession, "docs/requirements/drafts/PBP1-1-a.md"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "switch", "-q", "-c", "other").CombinedOutput(); err != nil {
		t.Fatalf("git switch: %v %s", err, out)
	}
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); keep || !strings.Contains(why, "other") {
		t.Errorf("another branch must ask again, naming it: keep=%v %q", keep, why)
	}
}

// unreadableActiveSpec puts a directory where the active spec goes, so reading
// it fails with an error rather than finding nothing.
func unreadableActiveSpec(t *testing.T) func() {
	t.Helper()
	path := ActiveSpecPath(runTestSession)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// TestUnreadableScopeIsNeverKept is D4's fail-closed control: a scope that
// cannot be read when recorded removes the one before it — work on story B
// that could not be stamped never lets a retry back on story A keep the gate —
// and an active spec that cannot be read never equals a scope with none.
//
// muxcode:control
func TestUnreadableScopeIsNeverKept(t *testing.T) {
	_, run := ownWritesFixture(t)
	spec := "docs/requirements/drafts/PBP1-1-a.md"
	if err := WriteActiveSpec(runTestSession, spec); err != nil {
		t.Fatal(err)
	}
	if err := recordRunScope(runTestSession, run.ID); err != nil {
		t.Fatal(err)
	}
	restore := unreadableActiveSpec(t)
	if err := recordRunScope(runTestSession, run.ID); err != nil {
		t.Fatalf("an unreadable scope is recorded as none, not an error: %v", err)
	}
	restore()
	if err := WriteActiveSpec(runTestSession, spec); err != nil {
		t.Fatal(err)
	}
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); keep {
		t.Errorf("the scope before an unrecorded one must not be kept: %q", why)
	}

	if err := ClearActiveSpec(runTestSession); err != nil {
		t.Fatal(err)
	}
	if err := recordRunScope(runTestSession, run.ID); err != nil {
		t.Fatal(err)
	}
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); !keep {
		t.Fatalf("control: the same scope with no spec must be kept: %q", why)
	}
	defer unreadableActiveSpec(t)()
	if keep, why := retryKeepsGate(runTestSession, run.ID, ActorUser); keep || !strings.Contains(why, "cannot be read") {
		t.Errorf("an unreadable spec must not match a scope with none: keep=%v %q", keep, why)
	}
}

// A scope that cannot even be cleared would leave the old one standing, so
// the gate that records it stays shut until it can.
func TestUnclearableScopeHoldsTheGate(t *testing.T) {
	pinActor(t, "")
	t.Setenv("MUXCODE_SESSION_REPO_DIR", initGitRepo(t))
	run := createTestRun(t, retryKeepsGraph())
	step(t, runTestSession, run.ID)
	completeSendNode(t, runTestSession, run.ID, "a", OutcomeSuccess)
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "gate"); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(runScopePath(runTestSession, run.ID), "x")
	if err := os.MkdirAll(blocker, 0755); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeWaiting {
		t.Fatalf("gate %q, want waiting while the old scope cannot be cleared", s)
	}
	if err := os.RemoveAll(runScopePath(runTestSession, run.ID)); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "gate"); s != GraphNodeDone {
		t.Fatalf("gate %q, want released once the scope is recorded", s)
	}
}

func adoptGraph() *Graph {
	return &Graph{
		Name:  "t",
		Start: "a",
		Nodes: []Node{
			{ID: "a", Type: NodeSend, Role: "build", Action: "build", Message: "go"},
			{ID: "tree", Type: NodeWaitHuman, AdoptsTree: true, NeverAutoApprove: true, Message: "Adopt?"},
			{ID: "c", Type: NodeSend, Role: "commit", Action: "commit", Message: "ship it"},
		},
		Edges: []Edge{{From: "a", To: "tree"}, {From: "tree", To: "c"}},
	}
}

// TestAdoptGateShowsItsListBeforeWaiting pins the review's notice must-fix: an
// adopting gate whose marker cannot be written does not wait; its notice,
// once a send fails, is retried until edit holds it; and the approval adopts
// exactly the list that notice showed.
func TestAdoptGateShowsItsListBeforeWaiting(t *testing.T) {
	pinActor(t, "")
	repo := initGitRepo(t)
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	run := createTestRun(t, adoptGraph())
	writeRepoFile(t, repo, "stray.txt", "a person's edit\n")
	step(t, runTestSession, run.ID)
	completeSendNode(t, runTestSession, run.ID, "a", OutcomeSuccess)

	pending := graphApprovalPath(runTestSession, run.ID, "tree", "pending")
	if err := os.MkdirAll(pending, 0755); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "tree"); s == GraphNodeWaiting {
		t.Fatal("the gate waits with no marker recording the list it shows")
	}
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}

	unblock := blockEditInbox(t)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "tree"); s != GraphNodeWaiting {
		t.Fatalf("gate %q, want waiting once its marker is written", s)
	}
	unblock()
	step(t, runTestSession, run.ID)
	const listed = "adopts exactly these files, at their content now: stray.txt."
	if n := strings.Count(editInbox(t), listed); n != 1 {
		t.Fatalf("edit received the gate's list %d times, want once after the failed send", n)
	}

	if err := ApproveGraphGate(runTestSession, run.ID, "tree"); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"stray.txt"}) {
		t.Fatalf("own = %v, want exactly the shown list", got)
	}
	if s := nodeState(t, runTestSession, run.ID, "tree"); s != GraphNodeDone {
		t.Errorf("gate %q, want done", s)
	}
}

// retryKeepsGraph is a gate that keeps its approval across a retry, guarding
// the worker below it.
func retryKeepsGraph() *Graph {
	return &Graph{
		Name:  "t",
		Start: "a",
		Nodes: []Node{
			{ID: "a", Type: NodeSend, Role: "build", Action: "build", Message: "go"},
			{ID: "gate", Type: NodeWaitHuman, RetryKeepsApproval: true, Message: "approve"},
			{ID: "c", Type: NodeSend, Role: "commit", Action: "commit", Message: "ship it"},
		},
		Edges: []Edge{{From: "a", To: "gate"}, {From: "gate", To: "c"}},
	}
}

// failedBelowKeptGate runs retryKeepsGraph to a failure below its approved gate.
func failedBelowKeptGate(t *testing.T) *GraphRun {
	t.Helper()
	pinActor(t, "")
	repo := initGitRepo(t)
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	run := createTestRun(t, retryKeepsGraph())
	step(t, runTestSession, run.ID)
	completeSendNode(t, runTestSession, run.ID, "a", OutcomeSuccess)
	step(t, runTestSession, run.ID)
	if err := ApproveGraphGate(runTestSession, run.ID, "gate"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	step(t, runTestSession, run.ID)
	completeSendNode(t, runTestSession, run.ID, "c", OutcomeFailure)
	step(t, runTestSession, run.ID)
	return run
}

// The user's own retry below a retry_keeps_approval gate starts at the node it
// names: the approval stands and nothing is asked again.
func TestUserRetryOfSameScopeKeepsTheGate(t *testing.T) {
	run := failedBelowKeptGate(t)
	res, err := RetryGraphRun(runTestSession, run.ID, "c")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rearmed) != 0 || res.From != "c" {
		t.Fatalf("rearmed %v from %q, want the retry to start at c", res.Rearmed, res.From)
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "gate", "approved")); err != nil {
		t.Errorf("the approval must be kept: %v", err)
	}
	if got, _ := ReadGraphRun(runTestSession, run.ID); got.Retries != 1 {
		t.Errorf("retries = %d, want 1", got.Retries)
	}
}

// TestAgentRetryAsksTheGateAgain is D4's control: the same retry made by an
// agent re-arms the gate as before MUX-268, and the gate says why.
//
// muxcode:control
func TestAgentRetryAsksTheGateAgain(t *testing.T) {
	run := failedBelowKeptGate(t)
	pinActor(t, "edit")
	res, err := RetryGraphRun(runTestSession, run.ID, "c")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rearmed) != 1 || res.Rearmed[0].Gate != "gate" {
		t.Fatalf("rearmed %v, want the gate", res.Rearmed)
	}
	step(t, runTestSession, run.ID)
	data, err := os.ReadFile(graphApprovalPath(runTestSession, run.ID, "gate", "pending"))
	if err != nil || !strings.Contains(string(data), "Asked again after a retry: the retry was made by edit") {
		t.Errorf("the re-armed gate must say why it asks again: %s %v", data, err)
	}
}

// A retry that cannot save why its gate asks again fails before purging the
// approval or resuming the run; once the reason can be saved, the retry goes
// through and the re-armed gate shows it.
func TestRetryReasonIsSavedBeforeTheRetry(t *testing.T) {
	run := failedBelowKeptGate(t)
	pinActor(t, "edit")
	blocker := filepath.Join(rearmReasonPath(runTestSession, run.ID, "gate"), "x")
	if err := os.MkdirAll(blocker, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := RetryGraphRun(runTestSession, run.ID, "c"); err == nil {
		t.Fatal("a retry whose reason cannot be saved must fail")
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "gate", "approved")); err != nil {
		t.Errorf("the failed retry must not purge the approval: %v", err)
	}
	if got, _ := ReadGraphRun(runTestSession, run.ID); got.State != GraphRunFailed || got.Retries != 0 {
		t.Errorf("the failed retry must leave the run as it was: state %q, retries %d", got.State, got.Retries)
	}

	if err := os.RemoveAll(rearmReasonPath(runTestSession, run.ID, "gate")); err != nil {
		t.Fatal(err)
	}
	if _, err := RetryGraphRun(runTestSession, run.ID, "c"); err != nil {
		t.Fatalf("retry once the reason can be saved: %v", err)
	}
	step(t, runTestSession, run.ID)
	data, err := os.ReadFile(graphApprovalPath(runTestSession, run.ID, "gate", "pending"))
	if err != nil || !strings.Contains(string(data), "Asked again after a retry: the retry was made by edit") {
		t.Errorf("the re-armed gate must show the saved reason: %s %v", data, err)
	}
}

// A fresh launch is not a retry: run_retried fails, quoting the check that
// stopped the launch, and passes once the run has been retried.
func TestRunRetriedCondition(t *testing.T) {
	_, run := ownWritesFixture(t)
	if err := MutateNodeStatus(runTestSession, run.ID, "a", func(s *GraphNodeStatus) {
		s.Output = "stray.txt is not this run's"
	}); err != nil {
		t.Fatal(err)
	}
	ctx := &ChainContext{Session: runTestSession, GraphRun: run}
	if r := evalRunRetried("a", ctx); r.Passed || !strings.Contains(r.Detail, "stray.txt") {
		t.Errorf("fresh launch: %+v", r)
	}
	run.Retries = 1
	if r := evalRunRetried("a", ctx); !r.Passed {
		t.Errorf("retried run: %+v", r)
	}
	if r := evalRunRetried(true, ctx); r.Passed {
		t.Errorf("a value naming no node must not pass: %+v", r)
	}
}

// An adopting gate must be one auto-approval never passes; a kept approval
// is only for an ordinary gate.
func TestValidate_AdoptAndKeepGateFlags(t *testing.T) {
	g := &Graph{Name: "t", Start: "g", Nodes: []Node{
		{ID: "g", Type: NodeWaitHuman, AdoptsTree: true, Message: "adopt?"},
		{ID: "k", Type: NodeWaitHuman, RetryKeepsApproval: true, TrackerConsent: true, Message: "consent"},
	}, Edges: []Edge{{From: "g", To: "k"}}}
	errs := strings.Join(g.Validate().Errors, "\n")
	for _, want := range []string{`"g" sets adopts_tree`, `"k" sets retry_keeps_approval`} {
		if !strings.Contains(errs, want) {
			t.Errorf("validation must refuse %s; got:\n%s", want, errs)
		}
	}
}
