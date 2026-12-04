package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// staleRepo is a scratch checkout whose origin/main holds the given commit
// subjects (oldest first) and whose working tree holds files.
func staleRepo(t *testing.T, subjects []string, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	runTestGit(t, repo, nil, "init", "-b", "main")
	for _, s := range subjects {
		runTestGit(t, repo, nil, "commit", "--allow-empty", "-m", s)
	}
	runTestGit(t, repo, nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	for rel, body := range files {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

const postMergeOpen = "# Z\n## Implementation\n### Phase 1: A\n- [x] a\n### Post-merge\n- [ ] Jira to Done\n## Status\n\nComplete (1 post-merge open)\n"

func TestStaleSpecReport(t *testing.T) {
	repo := staleRepo(t,
		[]string{"seed", "MUX-25 Unrelated (#10)", "MUX-7 Ship the thing (#42)", "MUX-71x not an id"},
		map[string]string{
			"docs/requirements/drafts/MUX-7-thing.md":       openDraft,
			"docs/requirements/drafts/MUX-8-unmerged.md":    openDraft,
			"docs/requirements/drafts/MUX-252-prefix.md":    openDraft,
			"docs/requirements/completed/MUX-9-done.md":     postMergeOpen,
			"docs/requirements/completed/MUX-10-closed.md":  "# C\n## Implementation\n### Phase 1: A\n- [x] a\n",
			"docs/requirements/completed/MUX-25-earlier.md": postMergeOpen,
		})
	r, err := StaleSpecReport(repo, false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]StaleSpec{}
	for _, s := range r.Specs {
		got[s.Path] = s
	}
	merged, ok := got["docs/requirements/drafts/MUX-7-thing.md"]
	if !ok || merged.Kind != "merged-draft" || merged.PR != "#42" || merged.Open != 1 || !strings.HasPrefix(merged.Subject, "MUX-7 ") || merged.Commit == "" {
		t.Errorf("merged draft row = %+v (present %v), want kind merged-draft, PR #42, 1 open, its subject and commit", merged, ok)
	}
	for _, p := range []string{"docs/requirements/drafts/MUX-8-unmerged.md", "docs/requirements/drafts/MUX-252-prefix.md", "docs/requirements/completed/MUX-10-closed.md"} {
		if _, listed := got[p]; listed {
			t.Errorf("%s listed — no origin/main subject leads with its id, or nothing is open", p)
		}
	}
	post, ok := got["docs/requirements/completed/MUX-9-done.md"]
	if !ok || post.Kind != "post-merge-open" || post.PostMerge != 1 || post.Open != 0 {
		t.Errorf("completed spec with a post-merge item = %+v (present %v)", post, ok)
	}
	if early := got["docs/requirements/completed/MUX-25-earlier.md"]; early.PR != "#10" {
		t.Errorf("a completed spec's merge commit and PR should be named when found, got %+v", early)
	}
	if len(r.Specs) != 3 {
		t.Errorf("%d rows, want 3: %+v", len(r.Specs), r.Specs)
	}
	out := FormatStaleReport(r)
	if !strings.Contains(out, "MUX-7-thing.md") || !strings.Contains(out, "#42") || !strings.Contains(out, "origin/main:") {
		t.Errorf("report text missing the merged draft, its PR or the origin/main age:\n%s", out)
	}
}

func TestStaleSpecReport_EmptySaysSo(t *testing.T) {
	repo := staleRepo(t, []string{"seed"}, map[string]string{"docs/requirements/drafts/MUX-8-unmerged.md": openDraft})
	r, err := StaleSpecReport(repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Specs) != 0 {
		t.Fatalf("rows on a repo with nothing stale: %+v", r.Specs)
	}
	out := FormatStaleReport(r)
	if !strings.Contains(out, "No stale specs") || !strings.Contains(out, "freshness unknown, no fetch recorded") || r.LastFetchAnySecs != -1 {
		t.Errorf("an empty report must say so and that origin/main's freshness is unknown with no fetch recorded (secs %d):\n%s", r.LastFetchAnySecs, out)
	}
}

// Only this run's own fetch establishes origin/main's freshness. A later
// fetch of another branch — appended, so FETCH_HEAD keeps the old main row
// under a new mtime, or replacing it — is reported as the last fetch of
// anything and never as origin/main fetched.
func TestStaleSpecReport_FreshnessKnownOnlyWhenThisRunFetched(t *testing.T) {
	repo := staleRepo(t, []string{"seed"}, nil)
	origin := t.TempDir()
	runTestGit(t, origin, nil, "init", "--bare", "-b", "main")
	runTestGit(t, repo, nil, "remote", "add", "origin", origin)
	runTestGit(t, repo, nil, "push", "origin", "HEAD:main", "HEAD:other")
	runTestGit(t, repo, nil, "fetch", "origin", "main")

	for _, fetchArgs := range [][]string{
		{"fetch", "--append", "origin", "other"},
		{"fetch", "origin", "other"},
	} {
		runTestGit(t, repo, nil, fetchArgs...)
		r, err := StaleSpecReport(repo, false)
		if err != nil {
			t.Fatal(err)
		}
		out := FormatStaleReport(r)
		if r.Fetched || r.LastFetchAnySecs < 0 || r.LastFetchAnySecs > 60 ||
			!strings.Contains(out, "freshness unknown — the last fetch of anything was") ||
			strings.Contains(out, "origin/main: fetched just now") || strings.Contains(out, "origin/main: as fetched") {
			t.Errorf("after git %s: fetched=%v secs=%d, want freshness unknown with a recent last fetch of anything:\n%s", strings.Join(fetchArgs, " "), r.Fetched, r.LastFetchAnySecs, out)
		}
	}

	r, err := StaleSpecReport(repo, true)
	if err != nil {
		t.Fatal(err)
	}
	if out := FormatStaleReport(r); !r.Fetched || !strings.Contains(out, "origin/main: fetched just now") {
		t.Errorf("with fetch: fetched=%v, want origin/main fetched just now:\n%s", r.Fetched, out)
	}
}

// A history git cannot read fails the report rather than reading as clean.
func TestStaleSpecReport_UnreadableHistoryIsAnError(t *testing.T) {
	repo := staleRepo(t, []string{"seed", "MUX-7 x (#1)", "tip"}, map[string]string{"docs/requirements/drafts/MUX-7-thing.md": openDraft})
	parent := gitOutputIn(repo, "rev-parse", "HEAD~1")
	if err := os.Remove(filepath.Join(repo, ".git/objects", parent[:2], parent[2:])); err != nil {
		t.Fatalf("removing the parent commit object: %v", err)
	}
	r, err := StaleSpecReport(repo, false)
	if err == nil || !strings.Contains(err.Error(), "origin/main's history") {
		t.Errorf("want an error naming origin/main's history, got %v with rows %+v", err, r.Specs)
	}
}

// The report reads and writes nothing: the tree and refs are unchanged, and
// with no origin/main it fails naming the remedy rather than reporting none.
func TestStaleSpecReport_WritesNothingAndNeedsOriginMain(t *testing.T) {
	repo := staleRepo(t, []string{"seed", "MUX-7 x (#1)"}, map[string]string{"docs/requirements/drafts/MUX-7-thing.md": openDraft})
	before := gitOutputIn(repo, "status", "--porcelain", "--untracked-files=all") + gitOutputIn(repo, "for-each-ref")
	if _, err := StaleSpecReport(repo, false); err != nil {
		t.Fatal(err)
	}
	if after := gitOutputIn(repo, "status", "--porcelain", "--untracked-files=all") + gitOutputIn(repo, "for-each-ref"); after != before {
		t.Errorf("the report changed the checkout:\nbefore %q\nafter  %q", before, after)
	}
	runTestGit(t, repo, nil, "update-ref", "-d", "refs/remotes/origin/main")
	if _, err := StaleSpecReport(repo, false); err == nil || !strings.Contains(err.Error(), "--fetch") {
		t.Errorf("no origin/main: want an error naming --fetch, got %v", err)
	}
}
