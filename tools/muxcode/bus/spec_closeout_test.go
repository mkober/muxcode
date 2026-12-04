package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const closeoutSession = "closeouttest"

// closeoutRepo is a scratch checkout holding the given repo-relative spec files.
func closeoutRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	bd := BusDir(closeoutSession)
	if err := os.MkdirAll(bd, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(bd) })
	_ = ClearActiveSpec(closeoutSession)
	return repo
}

const draftBody = "# X\n## Implementation\n### Phase 1: A\n- [x] a\n- [ ] open one\n### Post-merge\n- [ ] verify in prod\n## Status\n\n**In Progress** — 1/3\n"

// MUX-252 Phase 3: the three answers, by filename lookup.
func TestBranchSpecCloseout_Answers(t *testing.T) {
	repo := closeoutRepo(t, map[string]string{
		"docs/requirements/drafts/MUX-7-open.md":      draftBody,
		"docs/requirements/completed/MUX-8-closed.md": "# Y\n- [x] a\n",
	})
	st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-7-open")
	if err != nil || st.Kind != SpecCloseoutDraft || st.Path != "docs/requirements/drafts/MUX-7-open.md" || st.Via != "branch-id" {
		t.Fatalf("draft: %+v, %v", st, err)
	}
	if st.Status != "**In Progress** — 1/3" || strings.Join(st.Open, "|") != "open one" || strings.Join(st.PostMerge, "|") != "verify in prod" {
		t.Errorf("draft details: status %q open %q postMerge %q", st.Status, st.Open, st.PostMerge)
	}
	if st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-8-closed"); err != nil || st.Kind != SpecCloseoutClosed || st.Path != "docs/requirements/completed/MUX-8-closed.md" {
		t.Errorf("closed: %+v, %v", st, err)
	}
	if st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-9-nothing"); err != nil || st.Kind != SpecCloseoutNone {
		t.Errorf("no spec: %+v, %v", st, err)
	}
}

// A draft whose only open boxes are post-merge is still a draft (reading R1).
func TestBranchSpecCloseout_PostMergeOnlyDraftIsADraft(t *testing.T) {
	repo := closeoutRepo(t, map[string]string{
		"docs/requirements/drafts/MUX-7-pm.md": "# X\n## Implementation\n### Phase 1: A\n- [x] a\n### Post-merge\n- [ ] verify\n",
	})
	st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-7-pm")
	if err != nil || st.Kind != SpecCloseoutDraft || len(st.Open) != 0 || len(st.PostMerge) != 1 {
		t.Errorf("%+v, %v", st, err)
	}
}

// SpecFileCloseout is the one classifier: a closed spec reports its open
// post-merge items through it and through BranchSpecCloseout, and the stale
// report's row for the same file carries the same counts.
func TestSpecFileCloseout_SharedByBranchAnswerAndReport(t *testing.T) {
	closed := "docs/requirements/completed/MUX-8-closed.md"
	repo := closeoutRepo(t, map[string]string{
		closed: "# Y\n## Implementation\n### Phase 1: A\n- [x] a\n### Post-merge\n- [ ] Jira to Done\n## Status\n\nComplete (1 post-merge open)\n",
	})
	st, err := SpecFileCloseout(repo, closed)
	if err != nil || st.Kind != SpecCloseoutClosed || len(st.Open) != 0 || strings.Join(st.PostMerge, "|") != "Jira to Done" || st.Status != "Complete (1 post-merge open)" {
		t.Fatalf("SpecFileCloseout: %+v, %v", st, err)
	}
	if b, err := BranchSpecCloseout(closeoutSession, repo, "MUX-8-closed"); err != nil || b.Via != "branch-id" || len(b.PostMerge) != 1 || b.Kind != st.Kind {
		t.Errorf("BranchSpecCloseout: %+v, %v", b, err)
	}
	row, err := staleRow(repo, closed, "post-merge-open")
	if err != nil || row.Open != len(st.Open) || row.PostMerge != len(st.PostMerge) {
		t.Errorf("stale row %+v (%v) disagrees with SpecFileCloseout %+v", row, err, st)
	}
	if _, err := SpecFileCloseout(repo, "docs/requirements/completed/missing.md"); err == nil {
		t.Error("an unreadable spec must be an error, not an answer")
	}
}

// Found by pointer; with both a pointer and a branch-id draft, the pointer wins.
func TestBranchSpecCloseout_PointerWins(t *testing.T) {
	repo := closeoutRepo(t, map[string]string{
		"docs/requirements/drafts/MUX-7-branch.md":   draftBody,
		"docs/requirements/completed/MUX-5-other.md": "# Z\n",
	})
	if err := WriteActiveSpec(closeoutSession, "docs/requirements/completed/MUX-5-other.md"); err != nil {
		t.Fatal(err)
	}
	st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-7-branch")
	if err != nil || st.Via != "pointer" || st.Kind != SpecCloseoutClosed || st.Path != "docs/requirements/completed/MUX-5-other.md" {
		t.Errorf("pointer and draft both present: %+v, %v", st, err)
	}
	if st, _ := BranchSpecCloseout("", repo, "MUX-7-branch"); st.Via != "branch-id" || st.Kind != SpecCloseoutDraft {
		t.Errorf("control, no session: %+v — the branch-id draft must be found", st)
	}
	if err := WriteActiveSpec(closeoutSession, "docs/requirements/drafts/MUX-7-branch.md"); err != nil {
		t.Fatal(err)
	}
	if st, _ := BranchSpecCloseout(closeoutSession, repo, "main"); st.Via != "pointer" || st.Kind != SpecCloseoutDraft {
		t.Errorf("pointer on a branch with no id: %+v", st)
	}
}

// A pointer naming a moved file falls back to the branch id; one resolving
// outside the checkout is an error.
func TestBranchSpecCloseout_PointerEdges(t *testing.T) {
	repo := closeoutRepo(t, map[string]string{"docs/requirements/completed/MUX-7-x.md": "# X\n"})
	if err := WriteActiveSpec(closeoutSession, "docs/requirements/drafts/MUX-7-x.md"); err != nil {
		t.Fatal(err)
	}
	if st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-7-x"); err != nil || st.Kind != SpecCloseoutClosed || st.Via != "branch-id" {
		t.Errorf("stale pointer after the move: %+v, %v", st, err)
	}
	if err := WriteActiveSpec(closeoutSession, "/etc/passwd"); err != nil {
		t.Fatal(err)
	}
	if _, err := BranchSpecCloseout(closeoutSession, repo, "MUX-7-x"); err == nil {
		t.Error("a pointer outside the checkout must be an error")
	}
}

// A branch with no leading id, or whose id runs on, has no spec; MUX-25 never
// matches MUX-252's file.
func TestBranchSpecCloseout_BranchIDs(t *testing.T) {
	repo := closeoutRepo(t, map[string]string{"docs/requirements/drafts/MUX-252-x.md": draftBody})
	for _, b := range []string{"main", "feature/foo", "MUX-25-other", "MUX-252x", ""} {
		if st, err := BranchSpecCloseout(closeoutSession, repo, b); err != nil || st.Kind != SpecCloseoutNone {
			t.Errorf("branch %q: %+v, %v — want no spec", b, st, err)
		}
	}
	for _, b := range []string{"MUX-252", "MUX-252-anything"} {
		if st, _ := BranchSpecCloseout(closeoutSession, repo, b); st.Kind != SpecCloseoutDraft {
			t.Errorf("branch %q: %+v — want the draft", b, st)
		}
	}
}

// A lookup that cannot read fails closed: drafts/ replaced by a regular file
// (ENOTDIR) is an error even with a completed/ match beside it, and so is a
// pointer whose path runs through a file. A missing directory or a stale
// pointer are the absent-file controls already above.
func TestBranchSpecCloseout_UnreadableLookupIsAnError(t *testing.T) {
	repo := closeoutRepo(t, map[string]string{
		"docs/requirements/drafts":               "not a directory",
		"docs/requirements/completed/MUX-7-x.md": "# X\n",
	})
	if st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-7-x"); err == nil {
		t.Errorf("drafts/ unreadable: %+v with no error — it must not answer closed", st)
	}
	if st, err := BranchSpecCloseout(closeoutSession, repo, "MUX-9-none"); err == nil {
		t.Errorf("drafts/ unreadable, no match anywhere: %+v with no error — it must not answer none", st)
	}
	if err := WriteActiveSpec(closeoutSession, "docs/requirements/drafts/MUX-7-x.md"); err != nil {
		t.Fatal(err)
	}
	if st, err := BranchSpecCloseout(closeoutSession, repo, "main"); err == nil {
		t.Errorf("pointer through a file: %+v with no error — it must not read as stale", st)
	}
}
