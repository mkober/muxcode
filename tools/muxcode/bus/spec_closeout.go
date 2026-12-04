package bus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SpecCloseoutKind is the answer to "is this branch's spec closed out?".
type SpecCloseoutKind string

const (
	// SpecCloseoutNone: no spec belongs to the branch.
	SpecCloseoutNone SpecCloseoutKind = "none"
	// SpecCloseoutClosed: the branch's spec is outside drafts/.
	SpecCloseoutClosed SpecCloseoutKind = "closed"
	// SpecCloseoutDraft: the branch's spec is still in drafts/.
	SpecCloseoutDraft SpecCloseoutKind = "draft"
)

// SpecCloseoutState is SpecFileCloseout's answer, which BranchSpecCloseout
// returns with Via set. Path is repo-relative and Via names how the spec was
// found ("pointer" or "branch-id"; empty when the caller named the file).
type SpecCloseoutState struct {
	Kind      SpecCloseoutKind
	Path      string
	Via       string
	Status    string
	Open      []string
	PostMerge []string
}

const specDraftsDir = "docs/requirements/drafts"

// BranchSpecCloseout answers, for a checkout and branch, whether the branch's
// spec is closed out (MUX-252): it finds the spec and classifies it with
// SpecFileCloseout. The spec is the session's active pointer when it names a
// file that exists, else the drafts/ file whose name is the branch's leading id
// or starts with it and a dash (Decision 3), else the same in completed/. A
// branch with no leading id and no pointer has no spec. An empty session skips
// the pointer. A pointer resolving outside repoDir is an error rather than an
// answer.
func BranchSpecCloseout(session, repoDir, branch string) (SpecCloseoutState, error) {
	rel, via, err := branchSpecPath(session, repoDir, branch)
	if err != nil || rel == "" {
		return SpecCloseoutState{Kind: SpecCloseoutNone}, err
	}
	st, err := SpecFileCloseout(repoDir, rel)
	st.Via = via
	return st, err
}

// SpecFileCloseout classifies one spec file, named repo-relative — the one
// check the PR hand road and 110-pr-merge (through BranchSpecCloseout) and the
// stale report (per file) share. Closed out means not in drafts/ (reading R1):
// a draft whose only open boxes are post-merge still answers SpecCloseoutDraft,
// since one close-out fixes it. Status, Open and PostMerge are read for either
// kind, so a closed spec reports its open post-merge items (reading R3). A file
// that cannot be read is an error rather than an answer.
func SpecFileCloseout(repoDir, rel string) (SpecCloseoutState, error) {
	data, err := os.ReadFile(filepath.Join(repoDir, rel))
	if err != nil {
		return SpecCloseoutState{Kind: SpecCloseoutNone}, err
	}
	st := SpecCloseoutState{Kind: SpecCloseoutClosed, Path: rel, Status: specStatusLine(string(data))}
	if filepath.Base(filepath.Dir(rel)) == "drafts" {
		st.Kind = SpecCloseoutDraft
	}
	st.Open, st.PostMerge = splitOpenItems(string(data))
	return st, nil
}

// branchSpecPath returns the branch's spec as a repo-relative path and how it
// was found, or "" when no spec belongs to the branch.
func branchSpecPath(session, repoDir, branch string) (rel, via string, err error) {
	if repoDir == "" {
		return "", "", fmt.Errorf("no checkout to read the spec from")
	}
	if session != "" {
		if ptr := ReadActiveSpec(session); ptr != "" {
			full := ResolveSpecPath(repoDir, ptr)
			if full == "" {
				return "", "", fmt.Errorf("active spec pointer %q resolves outside %s", ptr, repoDir)
			}
			_, statErr := os.Stat(full)
			if statErr == nil {
				r, relErr := filepath.Rel(repoDir, full)
				if relErr != nil {
					return "", "", relErr
				}
				return filepath.ToSlash(r), "pointer", nil
			}
			if !os.IsNotExist(statErr) {
				return "", "", fmt.Errorf("active spec %s: %w", ptr, statErr)
			}
		}
	}
	id := branchSpecID(branch)
	if id == "" {
		return "", "", nil
	}
	for _, dir := range []string{specDraftsDir, "docs/requirements/completed"} {
		name, err := specFileForID(filepath.Join(repoDir, dir), id)
		if err != nil {
			return "", "", err
		}
		if name != "" {
			return dir + "/" + name, "branch-id", nil
		}
	}
	return "", "", nil
}

// branchSpecID is the branch's leading id (`MUX-252` in
// `MUX-252-pr-created-with-spec-still-in-drafts`), or "" when it has none or
// the id runs on into more than a dash-separated slug (`MUX-252x`).
func branchSpecID(branch string) string {
	id := specIDPrefix.FindString(branch)
	if id == "" || (len(branch) > len(id) && branch[len(id)] != '-') {
		return ""
	}
	return id
}

// specFileForID returns the first file in dir, by name, that is id.md or
// starts with id and a dash — so MUX-25 never matches MUX-252's spec. A
// missing dir has no match; any other read failure is an error, since a
// directory that cannot be read must never answer as one holding no draft.
func specFileForID(dir, id string) (string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", dir, err)
	}
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && strings.HasSuffix(n, ".md") && (n == id+".md" || strings.HasPrefix(n, id+"-")) {
			return n, nil
		}
	}
	return "", nil
}

// specStatusLine is the first non-blank line of a spec's `## Status` section,
// outside any code fence, or "" when it has none.
func specStatusLine(content string) string {
	inFence, inStatus := false, false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if boundary, _ := sectionBoundary(trimmed); boundary {
			inStatus = trimmed == "## Status"
			continue
		}
		if inStatus && trimmed != "" {
			return trimmed
		}
	}
	return ""
}
