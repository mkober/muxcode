package bus

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// ownWritesFixture is a session checkout with one commit and a running run.
func ownWritesFixture(t *testing.T) (string, *GraphRun) {
	t.Helper()
	repo := initGitRepo(t)
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	return repo, createTestRun(t, linearGraph())
}

func writeRepoFile(t *testing.T, repo, rel, content string) {
	t.Helper()
	path := filepath.Join(repo, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func ownPaths(t *testing.T, runID string) []string {
	t.Helper()
	own, err := RunOwnUncommittedWrites(runTestSession, runID, nil)
	if err != nil {
		t.Fatalf("RunOwnUncommittedWrites: %v", err)
	}
	return ownWritePaths(own)
}

var planCallSeq int

// planCall runs write as one plan tool call between its guard and post hooks:
// a Write naming target (repo-relative), or for tool Bash the command target.
// It returns ToolWriteStart's and ToolWriteFinish's errors.
func planCall(t *testing.T, repo, tool, target string, write func()) (startErr, finishErr error) {
	t.Helper()
	return toolCall(t, "plan", repo, tool, target, write)
}

// toolCall is planCall made by role.
func toolCall(t *testing.T, role, repo, tool, target string, write func()) (startErr, finishErr error) {
	t.Helper()
	planCallSeq++
	ev := &ToolEvent{ToolName: tool, ToolUseID: "toolu_" + strings.Repeat("x", planCallSeq)}
	if tool == "Bash" {
		ev.ToolInput.Command = target
	} else {
		ev.ToolInput.FilePath = filepath.Join(repo, target)
	}
	startErr = ToolWriteStart(runTestSession, role, ev)
	write()
	return startErr, ToolWriteFinish(runTestSession, ev)
}

// planWrite is a plan Write of content to rel that must record cleanly.
func planWrite(t *testing.T, repo, rel, content string) {
	t.Helper()
	if s, f := planCall(t, repo, "Write", rel, func() { writeRepoFile(t, repo, rel, content) }); s != nil || f != nil {
		t.Fatalf("plan Write %s: start %v, finish %v", rel, s, f)
	}
}

// MUX-264: what plan writes — a new doc, ticks in a tracked one — is recorded
// as the run's own and stays so while uncommitted and unchanged.
func TestOwnWrites_PlanWritesAreRecorded(t *testing.T) {
	repo, run := ownWritesFixture(t)
	planWrite(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\n")
	planWrite(t, repo, "docs/requirements/drafts/PBP1-1-new.md", "# New\n")
	want := []string{"docs/requirements/drafts/PBP1-1-new.md", "docs/requirements/drafts/spec.md"}
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("own writes %v, want %v", got, want)
	}

	writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\nsomeone else's line\n")
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, want[:1]) {
		t.Errorf("after a later edit by another hand the file is foreign: own %v, want %v", got, want[:1])
	}

	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "ship")
	if got := ownPaths(t, run.ID); len(got) != 0 {
		t.Errorf("a committed write is no longer uncommitted: own %v", got)
	}
}

// MUX-264 review: a document another hand writes while plan's call runs is
// not the run's — writer identity is the call naming the path, not the
// directory or the time window. The same call's own path is the positive
// half.
//
// muxcode:control
func TestOwnWrites_ConcurrentForeignDocIsNotAttributed(t *testing.T) {
	repo, run := ownWritesFixture(t)
	planCall(t, repo, "Write", "docs/requirements/drafts/spec.md", func() {
		writeRepoFile(t, repo, "docs/unrelated.md", "the user's note\n")
		writeRepoFile(t, repo, "main.go", "package main // a worker's edit\n")
		writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\n")
	})
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"docs/requirements/drafts/spec.md"}) {
		t.Errorf("own writes %v — want only the path plan's call named", got)
	}
}

// MUX-264 review: plan ticking a file a stranger had already edited does not
// absorb the stranger's edit — the file stays foreign. Re-editing a file that
// is already the run's own keeps it own.
//
// muxcode:control
func TestOwnWrites_ForeignEditIsNotAbsorbed(t *testing.T) {
	repo, run := ownWritesFixture(t)
	writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\na user's uncommitted line\n")
	planWrite(t, repo, "docs/requirements/drafts/spec.md", "# Spec\na user's uncommitted line\n- [x] ticked\n")
	if got := ownPaths(t, run.ID); len(got) != 0 {
		t.Errorf("a stranger's dirty file became the run's own: %v", got)
	}

	planWrite(t, repo, "docs/requirements/drafts/PBP1-1-new.md", "# New\n")
	planWrite(t, repo, "docs/requirements/drafts/PBP1-1-new.md", "# New\n- [x] ticked\n")
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"docs/requirements/drafts/PBP1-1-new.md"}) {
		t.Errorf("re-editing the run's own file: own %v", got)
	}
}

// MUX-264: a plan write that creates its directory is recorded — the path is
// resolved through its deepest existing ancestor, since on macOS the temp
// repo is reached through the /var → /private/var symlink and the new
// directory cannot be resolved itself.
func TestOwnWrites_WriteIntoNewDirectoryIsRecorded(t *testing.T) {
	repo, run := ownWritesFixture(t)
	planWrite(t, repo, "docs/requirements/backlog/backlog.md", "| row |\n")
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"docs/requirements/backlog/backlog.md"}) {
		t.Errorf("own writes %v — a write creating its directory was not recorded", got)
	}
}

// MUX-264: a shell move plan names records both sides — the moved-away path
// and the destination a directory argument names.
func TestOwnWrites_PlanShellMoveIsRecorded(t *testing.T) {
	repo, run := ownWritesFixture(t)
	planWrite(t, repo, "docs/requirements/drafts/PBP1-1-new.md", "# New\n")
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "draft")
	if err := os.MkdirAll(filepath.Join(repo, "docs/requirements/completed"), 0755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(repo, "docs/requirements/drafts/PBP1-1-new.md")
	dst := filepath.Join(repo, "docs/requirements/completed")
	planCall(t, repo, "Bash", "mv "+src+" "+dst+"/", func() {
		if err := os.Rename(src, filepath.Join(dst, "PBP1-1-new.md")); err != nil {
			t.Fatal(err)
		}
	})
	want := []string{"docs/requirements/completed/PBP1-1-new.md", "docs/requirements/drafts/PBP1-1-new.md"}
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("own writes %v, want %v", got, want)
	}
}

// MUX-264 D3: plan's writes join every running run's record; a write outside
// plan's scope, or to a finished run, does not.
func TestOwnWrites_PlanWritesJoinOnlyRunningRuns(t *testing.T) {
	repo, run := ownWritesFixture(t)
	done, err := CreateGraphRun(runTestSession, linearGraph(), "t", "other")
	if err != nil {
		t.Fatal(err)
	}
	if err := UpdateGraphRunState(runTestSession, done.ID, GraphRunComplete); err != nil {
		t.Fatal(err)
	}
	planWrite(t, repo, "CLAUDE.md", "# rules\n")
	planWrite(t, repo, "main.go", "package main // not plan's\n")
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"CLAUDE.md"}) {
		t.Errorf("running run's own writes %v, want [CLAUDE.md]", got)
	}
	if got := ownPaths(t, done.ID); len(got) != 0 {
		t.Errorf("a finished run took plan's write: %v", got)
	}
}

// MUX-264 review: a shell command that only reads a doc owns nothing, so a
// user's edit to that doc while plan reads it stays foreign. A shell write to
// the same doc is the positive half.
//
// muxcode:control
func TestOwnWrites_ReadOnlyShellDoesNotClaimAConcurrentEdit(t *testing.T) {
	repo, run := ownWritesFixture(t)
	writeRepoFile(t, repo, "docs/guide.md", "# Guide\n")
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "guide")
	guide := filepath.Join(repo, "docs/guide.md")

	planCall(t, repo, "Bash", "cat "+guide+" && grep -c x "+guide+" 2>&1 | head -1", func() {
		writeRepoFile(t, repo, "docs/guide.md", "# Guide\nthe user's edit\n")
	})
	if got := ownPaths(t, run.ID); len(got) != 0 {
		t.Fatalf("a read-only shell call claimed the user's concurrent edit: %v", got)
	}

	gitIn(t, repo, "checkout", "--", "docs/guide.md")
	planCall(t, repo, "Bash", "echo line >> "+guide, func() {
		writeRepoFile(t, repo, "docs/guide.md", "# Guide\nline\n")
	})
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"docs/guide.md"}) {
		t.Errorf("a shell append to the doc: own %v, want [docs/guide.md]", got)
	}
}

// MUX-264 review: a file an option's value names — touch's -r reference,
// cp's -t source list — is read, not written, so a user's edit to it while
// plan's call runs stays foreign. A plain copy into a directory is the
// positive half.
//
// muxcode:control
func TestOwnWrites_OptionValueFileIsNotClaimed(t *testing.T) {
	repo, run := ownWritesFixture(t)
	writeRepoFile(t, repo, "docs/ref.md", "# Ref\n")
	writeRepoFile(t, repo, "docs/source.md", "# Source\n")
	writeRepoFile(t, repo, "docs/out/keep.md", "")
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "fixtures")
	abs := func(rel string) string { return filepath.Join(repo, rel) }

	planCall(t, repo, "Bash", "touch -r "+abs("docs/ref.md")+" "+abs("docs/new.md"), func() {
		writeRepoFile(t, repo, "docs/ref.md", "# Ref\nthe user's edit\n")
		writeRepoFile(t, repo, "docs/new.md", "")
	})
	planCall(t, repo, "Bash", "cp -t "+abs("docs/out")+" "+abs("docs/source.md"), func() {
		writeRepoFile(t, repo, "docs/source.md", "# Source\nthe user's edit\n")
		writeRepoFile(t, repo, "docs/out/source.md", "# Source\n")
	})
	for _, p := range ownPaths(t, run.ID) {
		if p == "docs/ref.md" || p == "docs/source.md" {
			t.Errorf("a file an option's value names was claimed with the user's edit: %s", p)
		}
	}

	planCall(t, repo, "Bash", "cp "+abs("docs/requirements/drafts/spec.md")+" "+abs("docs/out")+"/", func() {
		writeRepoFile(t, repo, "docs/out/spec.md", "copied\n")
	})
	if got := ownPaths(t, run.ID); !containsString(got, "docs/out/spec.md") {
		t.Errorf("a plain copy into a directory was not recorded: own %v", got)
	}
}

// The shell write operands attribution accepts — and the ones it refuses,
// which stay foreign rather than guessed.
func TestPlanShellWriteTargets(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{"cat docs/a.md", nil},
		{"grep -n x docs/a.md | head; wc -l docs/b.md", nil},
		{"git diff -- docs/a.md", nil},
		{"echo x > docs/a.md 2>&1", []string{"/w/docs/a.md"}},
		{"printf y >> docs/a.md", []string{"/w/docs/a.md"}},
		{"cat docs/a.md | tee docs/b.md", []string{"/w/docs/b.md"}},
		{"cp docs/a.md docs/b.md docs/out/", []string{"/w/docs/out/a.md", "/w/docs/out/b.md"}},
		{"cp docs/a.md docs/c.md", []string{"/w/docs/c.md"}},
		{"mv docs/a.md docs/out/", []string{"/w/docs/a.md", "/w/docs/out/a.md"}},
		{"rm -f docs/a.md", []string{"/w/docs/a.md"}},
		{"perl -0pi -e 's/a/b/' docs/a.md", []string{"/w/docs/a.md"}},
		{"sed -i '' 's/a/b/' docs/a.md", []string{"/w/docs/a.md"}},
		{"sed 's/a/b/' docs/a.md", nil},
		{"cd docs && touch new.md", []string{"/w/docs/new.md"}},
		{"cd $DIR && touch new.md", nil},
		{"mv $SPEC docs/out/", nil},
		{"rm docs/*.md", nil},
		{"FOO=1 touch /abs/x.md", []string{"/abs/x.md"}},
		{"touch -r docs/ref.md docs/out.md", nil},
		{"touch -c docs/out.md", []string{"/w/docs/out.md"}},
		{"cp -t docs/out docs/a.md", nil},
		{"cp --target-directory=docs/out docs/a.md", nil},
		{"mv -S .bak docs/a.md docs/b.md", nil},
		{"cp -Rv docs/a.md docs/out/", []string{"/w/docs/out/a.md"}},
		{"cp -- docs/a.md docs/c.md", []string{"/w/docs/c.md"}},
		{"rm -rf docs/x", []string{"/w/docs/x"}},
		{"tee -a docs/log.md", []string{"/w/docs/log.md"}},
		{"sed -i 's/a/b/' docs/a.md", []string{"/w/docs/a.md"}},
		{"sed -i.bak -E -e 's/a/b/' docs/a.md", []string{"/w/docs/a.md"}},
		{"sed -i -f docs/edit.sed docs/a.md", []string{"/w/docs/a.md"}},
		{"sed -n -e p docs/a.md", nil},
		{"sed -i --debug 's/a/b/' docs/a.md", nil},
		{"perl -i.bak -pe 's/a/b/' docs/a.md", []string{"/w/docs/a.md"}},
		{"perl -pe 's/a/b/' docs/a.md", nil},
		{"perl -I docs/lib -pi -e 1 docs/a.md", nil},
	} {
		if got := planShellWriteTargets(tc.command, "/w"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.command, got, tc.want)
		}
	}
}

// readOnlyLedger makes run's ledger unwritable, skipping where that cannot
// hold.
func readOnlyLedger(t *testing.T, runID string) string {
	t.Helper()
	ledger := ownWritesPath(runTestSession, runID)
	if err := os.WriteFile(ledger, nil, 0444); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(ledger, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Skip("a read-only file is writable here (running as root)")
	}
	return ledger
}

// MUX-264 review: a ledger append that fails keeps the call's completed
// records — the content plan wrote and the spec active then — and the next
// read retries exactly those. A foreign edit and a spec change in between are
// not taken into the record: the edited file stays foreign.
func TestOwnWrites_FailedAppendIsKeptAndRetried(t *testing.T) {
	repo, run := ownWritesFixture(t)
	if err := WriteActiveSpec(runTestSession, "docs/requirements/drafts/MUX-1-first.md"); err != nil {
		t.Fatal(err)
	}
	ledger := readOnlyLedger(t, run.ID)
	_, finishErr := planCall(t, repo, "Write", "docs/requirements/drafts/spec.md", func() {
		writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\n")
	})
	if finishErr == nil {
		t.Fatal("a failed append reported no error")
	}
	if entries, _ := os.ReadDir(planToolPendingDir(runTestSession)); len(entries) != 1 {
		t.Fatalf("the evidence was not kept after the failed append: %d entries", len(entries))
	}
	planHash, _ := contentHash(repo, "docs/requirements/drafts/spec.md")

	writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\nthe user's line\n")
	if err := WriteActiveSpec(runTestSession, "docs/requirements/drafts/MUX-2-second.md"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ledger, 0644); err != nil {
		t.Fatal(err)
	}
	if got := ownPaths(t, run.ID); len(got) != 0 {
		t.Errorf("after a foreign edit the retry made the file own: %v", got)
	}
	record, err := readOwnWrites(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := record["docs/requirements/drafts/spec.md"]
	if w.Hash != planHash || w.Spec != "MUX-1-first" {
		t.Errorf("retried record %+v — want plan's content hash %s and the spec active at the write", w, planHash)
	}
	if entries, _ := os.ReadDir(planToolPendingDir(runTestSession)); len(entries) != 0 {
		t.Errorf("evidence left after a successful retry: %d entries", len(entries))
	}

	writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\n")
	if got := ownPaths(t, run.ID); !reflect.DeepEqual(got, []string{"docs/requirements/drafts/spec.md"}) {
		t.Errorf("the retried record does not match plan's own content: own %v", got)
	}
}

// MUX-264 review: when one run's append fails and another's succeeds, the
// retry appends only for the failed run: the succeeded run's ledger holds
// each of plan's writes once, and both runs own the latest content.
func TestOwnWrites_PartialAppendRetriesOnlyTheFailedRun(t *testing.T) {
	repo, run := ownWritesFixture(t)
	other, err := CreateGraphRun(runTestSession, linearGraph(), "t", "other")
	if err != nil {
		t.Fatal(err)
	}
	ledger := readOnlyLedger(t, other.ID)
	rel := "docs/requirements/drafts/spec.md"
	if _, f := planCall(t, repo, "Write", rel, func() { writeRepoFile(t, repo, rel, "first\n") }); f == nil {
		t.Fatal("the failed run's append reported no error")
	}
	if err := os.Chmod(ledger, 0644); err != nil {
		t.Fatal(err)
	}
	planWrite(t, repo, rel, "second\n")
	for _, id := range []string{run.ID, other.ID} {
		if got := ownPaths(t, id); !reflect.DeepEqual(got, []string{rel}) {
			t.Errorf("run %s own %v, want [%s]", id, got, rel)
		}
	}
	data, err := os.ReadFile(ownWritesPath(runTestSession, run.ID))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 2 {
		t.Errorf("the succeeded run's ledger holds %d records, want 2 — the retry repeated its append", n)
	}
}

// A record appended after a newer one — a retry repeating an append whose
// progress was lost — never outranks it: a path's latest record is the one
// recorded last.
func TestOwnWrites_LateRetryDoesNotOutrankANewerRecord(t *testing.T) {
	_, run := ownWritesFixture(t)
	rel := "docs/requirements/drafts/spec.md"
	newer := OwnWrite{Path: rel, Hash: "newer", Node: "plan Write", At: 2}
	older := OwnWrite{Path: rel, Hash: "older", Node: "plan Write", At: 1}
	for _, w := range []OwnWrite{newer, older} {
		if err := appendOwnWrites(runTestSession, run.ID, []OwnWrite{w}); err != nil {
			t.Fatal(err)
		}
	}
	record, err := readOwnWrites(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := record[rel].Hash; got != "newer" {
		t.Errorf("latest record %q, want the newer one", got)
	}
}

// MUX-264 review: evidence that cannot be saved is reported and records
// nothing — the write reads as foreign rather than guessed own.
func TestOwnWrites_UnsavedEvidenceFailsClosed(t *testing.T) {
	repo, run := ownWritesFixture(t)
	if err := os.MkdirAll(BusDir(runTestSession), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planToolPendingDir(runTestSession), []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	startErr, _ := planCall(t, repo, "Write", "docs/requirements/drafts/spec.md", func() {
		writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\n")
	})
	if startErr == nil || !strings.Contains(startErr.Error(), "docs/requirements/drafts/spec.md") {
		t.Errorf("unsaved evidence: error %v — want one naming the path", startErr)
	}
	if got := ownPaths(t, run.ID); len(got) != 0 {
		t.Errorf("a write with no evidence was recorded: %v", got)
	}
}

func ownWritesCond(t *testing.T, run *GraphRun, value any) ConditionResult {
	t.Helper()
	ctx := &ChainContext{Session: runTestSession, GraphRun: run}
	return evalOwnWrites(value, ctx)
}

// MUX-264 D1: tree_only passes a tree holding only the run's own writes and
// stops on a stranger's file, naming it.
func TestOwnWritesCondition_TreeOnly(t *testing.T) {
	repo, run := ownWritesFixture(t)
	tree := map[string]any{"tree_only": true}
	if r := ownWritesCond(t, run, tree); !r.Passed || r.Detail != "working tree clean" {
		t.Errorf("clean tree: %+v", r)
	}
	planWrite(t, repo, "docs/requirements/drafts/spec.md", "# Spec\n- [x] ticked\n")
	if r := ownWritesCond(t, run, tree); !r.Passed || !strings.Contains(r.Detail, "spec.md") {
		t.Errorf("own writes only must pass, naming them: %+v", r)
	}
	writeRepoFile(t, repo, "stray.txt", "x\n")
	if r := ownWritesCond(t, run, tree); r.Passed || !strings.Contains(r.Detail, "stray.txt") || strings.Contains(r.Detail, "spec.md") {
		t.Errorf("a stranger's file must stop it, naming only that file: %+v", r)
	}
}

// MUX-264: pending passes only while an own write is uncommitted.
func TestOwnWritesCondition_Pending(t *testing.T) {
	repo, run := ownWritesFixture(t)
	pending := map[string]any{"pending": true}
	writeRepoFile(t, repo, "docs/requirements/drafts/spec.md", "not the run's\n")
	if r := ownWritesCond(t, run, pending); r.Passed {
		t.Errorf("a stranger's write is not pending work of the run: %+v", r)
	}
	planWrite(t, repo, "docs/requirements/drafts/PBP1-1-new.md", "# New\n")
	if r := ownWritesCond(t, run, pending); !r.Passed {
		t.Errorf("an own uncommitted write is pending: %+v", r)
	}
}

// MUX-264 D1: story_from passes when the run's writes belong to the selected
// story and fails, naming them, when they belong to another.
func TestOwnWritesCondition_StoryFrom(t *testing.T) {
	repo := initGitRepo(t)
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	g, err := ParseGraph([]byte(`{"name":"s","start":"select","nodes":[
		{"id":"select","type":"send","role":"plan","action":"story-select","message":"pick"},
		{"id":"story-writes","type":"condition","conditions":{"own_writes":{"story_from":"select"}}}],
		"edges":[{"from":"select","to":"story-writes"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	run := createTestRun(t, g)
	doc := filepath.Join(repo, "docs/requirements/drafts/PBP1-5376-auth.md")
	if err := WriteActiveSpec(runTestSession, doc); err != nil {
		t.Fatal(err)
	}
	planWrite(t, repo, "docs/requirements/drafts/PBP1-5376-auth.md", "# Auth\n")
	planWrite(t, repo, "docs/requirements/backlog/backlog.md", "| row |\n")
	cond := map[string]any{"story_from": "select"}
	selected := func(out string) {
		t.Helper()
		if err := MutateNodeStatus(runTestSession, run.ID, "select", func(s *GraphNodeStatus) { s.Output = out }); err != nil {
			t.Fatal(err)
		}
	}
	selected("STORY-SELECTED PBP1-5376 Auth STORY-HAS-BRANCH PBP1-5376-auth")
	if r := ownWritesCond(t, run, cond); !r.Passed {
		t.Errorf("the same story's writes must pass: %+v", r)
	}
	selected("STORY-SELECTED PBP1-5380 Billing")
	if r := ownWritesCond(t, run, cond); r.Passed || !strings.Contains(r.Detail, "PBP1-5376-auth.md") || !strings.Contains(r.Detail, "backlog.md") {
		t.Errorf("another story's writes must fail, naming them: %+v", r)
	}
	selected("NO-STORIES-REMAINING")
	if r := ownWritesCond(t, run, cond); r.Passed {
		t.Errorf("no selected key must fail closed: %+v", r)
	}
}

func TestOwnWritesCondition_BadValueIsRefused(t *testing.T) {
	for _, v := range []any{true, map[string]any{}, map[string]any{"tree_only": false}, map[string]any{"story_from": ""}, map[string]any{"pending": true, "tree_only": true}} {
		if w := ValidateConditions(map[string]any{CondOwnWrites: v}); len(w) == 0 {
			t.Errorf("value %v validated", v)
		}
	}
	if w := ValidateConditions(map[string]any{CondOwnWrites: map[string]any{"pending": true}}); len(w) != 0 {
		t.Errorf("a well-formed value warned: %v", w)
	}
}

func docWriteGraph(t *testing.T, nodes, edges string) *GraphValidation {
	t.Helper()
	g, err := ParseGraph([]byte(`{"name":"d","start":"gate","nodes":[` + nodes + `],"edges":[` + edges + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return g.Validate()
}

// MUX-264: Validate refuses a committing graph whose doc-writing plan node
// can reach the end with no commit after it. The same graph with the commit
// after the write is the control that shows the rule can pass.
func TestValidate_DocWritesMustReachACommit(t *testing.T) {
	const nodes = `{"id":"gate","type":"wait_human","message":"Approve the commit"},
		{"id":"c","type":"send","role":"commit","action":"commit","message":"Stage and commit"},
		{"id":"docs","type":"send","role":"plan","action":"update-docs","message":"Update the docs"}`
	v := docWriteGraph(t, nodes, `{"from":"gate","to":"c"},{"from":"c","to":"docs"}`)
	assertErrorContains(t, v, `node "docs" writes the checkout`)

	if v := docWriteGraph(t, nodes, `{"from":"gate","to":"docs"},{"from":"docs","to":"c"}`); !v.OK() {
		t.Errorf("control: a write the commit follows must validate: %v", v.Errors)
	}

	exempt := strings.Replace(nodes, `"action":"update-docs",`, `"action":"update-docs","uncommitted_ok":"left for the user",`, 1)
	if v := docWriteGraph(t, exempt, `{"from":"gate","to":"c"},{"from":"c","to":"docs"}`); !v.OK() {
		t.Errorf("uncommitted_ok must exempt the node: %v", v.Errors)
	}

	marked := `{"id":"gate","type":"wait_human","message":"Approve the commit"},
		{"id":"c","type":"send","role":"commit","action":"commit","message":"Stage and commit"},
		{"id":"j","type":"send","role":"plan","action":"jira-write","writes_docs":true,"message":"Record the mapping in the doc"}`
	assertErrorContains(t, docWriteGraph(t, marked, `{"from":"gate","to":"c"},{"from":"c","to":"j"}`), `node "j" writes the checkout`)
}

// MUX-264: a graph with no commit node is warned, not refused — it commits
// nothing by construction.
func TestValidate_DocWritesInAGraphThatNeverCommitsWarn(t *testing.T) {
	v := docWriteGraph(t, `{"id":"gate","type":"wait_human","message":"Go"},
		{"id":"docs","type":"send","role":"plan","action":"update-docs","message":"Update the docs"}`, `{"from":"gate","to":"docs"}`)
	if !v.OK() || len(v.Warnings) == 0 || !strings.Contains(strings.Join(v.Warnings, "\n"), `node "docs" writes the checkout`) {
		t.Errorf("errors %v, warnings %v — want only a warning", v.Errors, v.Warnings)
	}
}

func TestValidate_OwnWritesStoryFromMustNameANode(t *testing.T) {
	v := docWriteGraph(t, `{"id":"gate","type":"wait_human","message":"Go"},
		{"id":"w","type":"condition","conditions":{"own_writes":{"story_from":"nowhere"}}}`, `{"from":"gate","to":"w"}`)
	assertErrorContains(t, v, `story_from names "nowhere"`)
}

// MUX-264 D4: 55 and 57 make one commit per defect or story, at ship — no
// commit node is reachable from the item's first doc write before ship.
func TestLoopsCommitOnlyAtShip(t *testing.T) {
	for _, tc := range []struct{ template, from string }{
		{"55-defect-backlog-loop", "select"},
		{EpicStoryLoopTemplate, "draft"},
	} {
		g := mustTemplate(t, tc.template)
		out := g.outgoing()
		seen := map[string]bool{tc.from: true}
		queue := []string{tc.from}
		shipReached := false
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			if id == "ship" {
				shipReached = true
				continue
			}
			if n := g.node(id); n != nil && carriesCommit(n) {
				t.Errorf("%s: commit node %s is reachable from %s before ship", tc.template, id, tc.from)
			}
			for _, ei := range out[id] {
				if to := g.Edges[ei].To; !seen[to] {
					seen[to] = true
					queue = append(queue, to)
				}
			}
		}
		if !shipReached {
			t.Errorf("%s: control — ship is not reachable from %s", tc.template, tc.from)
		}
	}
}

// The contract phrases each rule must put in a message, written out here
// rather than read from the production constants, so emptying or rewording a
// constant fails the test instead of matching itself.
var (
	reportsOwnWrites   = []string{"muxcode graph own-writes ${run_id}", "name each file it lists"}
	passesOwnWrites    = []string{"muxcode graph own-writes ${run_id}", "those pass, uncommitted"}
	writesNothingAfter = []string{"Write nothing to the checkout", "instead of ticking it"}
)

// missingPhrases is every phrase msg lacks.
func missingPhrases(msg string, phrases []string) []string {
	var missing []string
	for _, p := range phrases {
		if !strings.Contains(msg, p) {
			missing = append(missing, p)
		}
	}
	return missing
}

// MUX-264 D2/D3: every git step that commits for a looping or PR-opening run
// names the run's own writes it carries, by the run id; every clean-tree check
// of 57 lets them through; every plan step after a template's last commit
// writes nothing to the checkout.
func TestTemplatesCarryOwnWritesRules(t *testing.T) {
	for _, tc := range []struct {
		template, node string
		rule           []string
	}{
		{"50-spec-to-pr", "push-pr", reportsOwnWrites},
		{"55-defect-backlog-loop", "ship", reportsOwnWrites},
		{"55-defect-backlog-loop", "pr-push", reportsOwnWrites},
		{EpicStoryLoopTemplate, "ship", reportsOwnWrites},
		{EpicStoryLoopTemplate, "pr-push", reportsOwnWrites},
		{EpicStoryLoopTemplate, "preflight", passesOwnWrites},
		{EpicStoryLoopTemplate, "to-main", passesOwnWrites},
		{EpicStoryLoopTemplate, "adopt-branch", passesOwnWrites},
		{EpicStoryLoopTemplate, "create-branch", passesOwnWrites},
		{"50-spec-to-pr", "tracker-pr-opened", writesNothingAfter},
		{"55-defect-backlog-loop", "issue-pr-opened", writesNothingAfter},
		{EpicStoryLoopTemplate, "tracker-pr-opened", writesNothingAfter},
		{EpicStoryLoopTemplate, "tracker-done", writesNothingAfter},
		{"80-pr-review-fix", "tracker-review-fixed", writesNothingAfter},
		{"90-ci-fix", "tracker-ci-fixed", writesNothingAfter},
		{"110-pr-merge", "tracker-merged", writesNothingAfter},
	} {
		n := mustTemplate(t, tc.template).node(tc.node)
		if n == nil {
			t.Errorf("%s has no node %s", tc.template, tc.node)
			continue
		}
		if missing := missingPhrases(n.Message, tc.rule); len(missing) > 0 {
			t.Errorf("%s %s lacks %q", tc.template, tc.node, missing)
		}
	}
}

// The deletion control for TestTemplatesCarryOwnWritesRules: each rule
// removed from a message that carries it is caught.
//
// muxcode:control
func TestTemplatesCarryOwnWritesRules_DeletionIsCaught(t *testing.T) {
	for _, tc := range []struct {
		template, node string
		rule           []string
	}{
		{EpicStoryLoopTemplate, "ship", reportsOwnWrites},
		{EpicStoryLoopTemplate, "preflight", passesOwnWrites},
		{EpicStoryLoopTemplate, "tracker-done", writesNothingAfter},
	} {
		msg := mustTemplate(t, tc.template).node(tc.node).Message
		for _, p := range tc.rule {
			if stripped := strings.ReplaceAll(msg, p, ""); len(missingPhrases(stripped, tc.rule)) == 0 {
				t.Errorf("%s %s with %q removed still passes", tc.template, tc.node, p)
			}
		}
	}
}

// MUX-264: ${run_id} expands to the run's id.
func TestInterpolateRunID(t *testing.T) {
	run := &GraphRun{ID: "r-1"}
	if got := interpolateGraphMessage(runTestSession, run, "muxcode graph own-writes ${run_id}", ""); got != "muxcode graph own-writes r-1" {
		t.Errorf("got %q", got)
	}
}

// MUX-264 D1: in 57, a run on a story branch holding its own writes goes to
// select without switching to main; one with none goes to to-main as before;
// and the branch steps are reached only past the story-writes check.
func TestEpicStoryLoopRoutesOwnWrites(t *testing.T) {
	g, byID := storyLoop(t)
	onlyReachedFrom(t, g, "stay-check", "on-main", OutcomeFailure)
	onlyReachedFrom(t, g, "to-main", "stay-check", OutcomeFailure)
	if !reachedFrom(g, "stay-check", OutcomeSuccess)["select"] {
		t.Error("stay-check success must reach select")
	}
	if c := byID["stay-check"].Conditions[CondOwnWrites]; !reflect.DeepEqual(c, map[string]any{"pending": true}) {
		t.Errorf("stay-check condition %v", c)
	}
	for _, e := range g.Edges {
		if e.To == "branch-lookup" && e.From != "story-writes" && e.From != "switch-gate" {
			t.Errorf("branch-lookup reachable from %s without the story-writes check", e.From)
		}
	}
	if gate := byID["switch-gate"]; gate == nil || !gate.NeverAutoApprove {
		t.Error("switch-gate must be a resolve-by-hand gate auto-approve never passes")
	}
}

func gitIn(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
