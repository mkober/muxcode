package bus

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// StaleSpec is one row of the stale-drafts report (MUX-252 Decision 5b).
type StaleSpec struct {
	Path      string `json:"path"`             // repo-relative
	Kind      string `json:"kind"`             // "merged-draft" or "post-merge-open"
	Open      int    `json:"open"`             // open items close-out refuses on
	PostMerge int    `json:"post_merge"`       // open items under ### Post-merge
	Commit    string `json:"commit,omitempty"` // short hash of the origin/main commit naming the id
	Subject   string `json:"subject,omitempty"`
	PR        string `json:"pr,omitempty"` // "#123" when the subject carries one
}

// StaleReport is the stale-drafts report for one checkout.
//
// origin/main's freshness is known only when this run fetched it (Fetched).
// Otherwise LastFetchAny is FETCH_HEAD's age — the last fetch of anything,
// which does not show origin/main was fetched then: FETCH_HEAD rows carry no
// per-row time, and `git fetch --append origin other` keeps an old main row
// while renewing the file's mtime.
type StaleReport struct {
	Repo             string        `json:"repo"`
	Fetched          bool          `json:"fetched"`
	LastFetchAny     time.Duration `json:"-"`                   // -1 when no fetch is recorded
	LastFetchAnySecs int64         `json:"last_fetch_any_secs"` // -1 when no fetch is recorded
	Specs            []StaleSpec   `json:"specs"`
}

// StaleSpecReport lists, for the checkout holding repoDir, each drafts/ spec
// whose id leads a commit subject on origin/main — its PR merged with the spec
// never closed out — and each completed/ spec with post-merge items open
// (reading R3). "Merged" is read from the fetched origin/main, never GitHub
// (reading R6), so a PR merged under another title is missed. It fetches only
// when fetch is set and writes nothing else. Each spec is classified by
// SpecFileCloseout, the check the PR roads use.
func StaleSpecReport(repoDir string, fetch bool) (StaleReport, error) {
	repo := gitOutputIn(repoDir, "rev-parse", "--show-toplevel")
	if repo == "" {
		return StaleReport{}, fmt.Errorf("%s is not inside a git checkout", repoDir)
	}
	r := StaleReport{Repo: repo}
	if fetch {
		if err := fetchOriginMain(repo); err != nil {
			return r, err
		}
		r.Fetched = true
	}
	if gitOutputIn(repo, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main") == "" {
		return r, fmt.Errorf("no origin/main in %s — fetch it (muxcode spec stale --fetch)", repo)
	}
	r.LastFetchAny = lastFetchAge(repo)
	r.LastFetchAnySecs = -1
	if r.LastFetchAny >= 0 {
		r.LastFetchAnySecs = int64(r.LastFetchAny / time.Second)
	}
	subjects, err := originMainSubjects(repo)
	if err != nil {
		return r, err
	}

	drafts, err := specFilesIn(filepath.Join(repo, "docs/requirements/drafts"))
	if err != nil {
		return r, err
	}
	for _, name := range drafts {
		id := branchSpecID(strings.TrimSuffix(name, ".md"))
		if id == "" {
			continue
		}
		hit, ok := subjectLeadingWith(subjects, id)
		if !ok {
			continue
		}
		row, err := staleRow(repo, "docs/requirements/drafts/"+name, "merged-draft")
		if err != nil {
			return r, err
		}
		row.Commit, row.Subject, row.PR = hit.hash, hit.subject, prNumberIn(hit.subject)
		r.Specs = append(r.Specs, row)
	}

	completed, err := specFilesIn(filepath.Join(repo, "docs/requirements/completed"))
	if err != nil {
		return r, err
	}
	for _, name := range completed {
		row, err := staleRow(repo, "docs/requirements/completed/"+name, "post-merge-open")
		if err != nil {
			return r, err
		}
		if row.PostMerge == 0 {
			continue
		}
		if id := branchSpecID(strings.TrimSuffix(name, ".md")); id != "" {
			if hit, ok := subjectLeadingWith(subjects, id); ok {
				row.Commit, row.Subject, row.PR = hit.hash, hit.subject, prNumberIn(hit.subject)
			}
		}
		r.Specs = append(r.Specs, row)
	}
	return r, nil
}

// staleRow classifies one spec through SpecFileCloseout, the check the PR
// roads use, so the report and the roads cannot disagree about a spec.
func staleRow(repo, rel, kind string) (StaleSpec, error) {
	st, err := SpecFileCloseout(repo, rel)
	if err != nil {
		return StaleSpec{}, fmt.Errorf("reading %s: %w", rel, err)
	}
	return StaleSpec{Path: rel, Kind: kind, Open: len(st.Open), PostMerge: len(st.PostMerge)}, nil
}

// specFilesIn lists dir's .md files by name; a missing dir holds none, and
// any other read failure is an error.
func specFilesIn(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") && e.Name() != "README.md" {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

type mainSubject struct{ hash, subject string }

// originMainSubjects is origin/main's history, newest first. A history git
// cannot read is an error, never an empty one: an empty answer would report
// no stale specs.
func originMainSubjects(repo string) ([]mainSubject, error) {
	cmd := exec.Command("git", "log", "--format=%h%x00%s", "refs/remotes/origin/main")
	cmd.Dir = repo
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading origin/main's history: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var subjects []mainSubject
	for _, line := range strings.Split(string(out), "\n") {
		if h, s, ok := strings.Cut(line, "\x00"); ok {
			subjects = append(subjects, mainSubject{hash: h, subject: s})
		}
	}
	return subjects, nil
}

// subjectLeadingWith returns the newest subject that starts with id followed
// by a non-alphanumeric character, so MUX-25 never matches a MUX-252 commit.
func subjectLeadingWith(subjects []mainSubject, id string) (mainSubject, bool) {
	for _, s := range subjects {
		if !strings.HasPrefix(s.subject, id) {
			continue
		}
		if rest := s.subject[len(id):]; rest == "" || !isAlnum(rest[0]) {
			return s, true
		}
	}
	return mainSubject{}, false
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var prNumberRe = regexp.MustCompile(`\(#(\d+)\)\s*$`)

// prNumberIn is the "(#123)" a squash merge appends to a subject, as "#123".
func prNumberIn(subject string) string {
	if m := prNumberRe.FindStringSubmatch(subject); m != nil {
		return "#" + m[1]
	}
	return ""
}

// FormatStaleReport renders the report for a terminal: origin/main's
// freshness first, then one line per spec, or a sentence saying there is none.
func FormatStaleReport(r StaleReport) string {
	var b strings.Builder
	switch {
	case r.Fetched:
		b.WriteString("origin/main: fetched just now\n")
	case r.LastFetchAny < 0:
		b.WriteString("origin/main: freshness unknown, no fetch recorded — run with --fetch for a current answer\n")
	default:
		fmt.Fprintf(&b, "origin/main: freshness unknown — the last fetch of anything was %s ago, which does not show origin/main was fetched then; run with --fetch for a current answer\n", r.LastFetchAny.Round(time.Second))
	}
	if len(r.Specs) == 0 {
		b.WriteString("No stale specs: no draft's id leads an origin/main commit, and no completed spec has post-merge items open.\n")
		return b.String()
	}
	for _, s := range r.Specs {
		switch s.Kind {
		case "merged-draft":
			pr := s.PR
			if pr == "" {
				pr = "no PR number"
			}
			fmt.Fprintf(&b, "merged, still in drafts/  %s  %d open, %d post-merge  %s %s (%s)\n", s.Path, s.Open, s.PostMerge, s.Commit, pr, s.Subject)
		default:
			fmt.Fprintf(&b, "post-merge items open     %s  %d post-merge", s.Path, s.PostMerge)
			if s.Commit != "" {
				fmt.Fprintf(&b, "  %s %s", s.Commit, s.PR)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
