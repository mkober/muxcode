package bus

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// OwnWrite is one file a graph run wrote in the session checkout: by plan's
// tool calls (MUX-264), by a worker node, or adopted at an adopts_tree gate
// (MUX-268, graph_retry_own_work.go). Recorded so a clean-tree check can tell
// the run's own uncommitted work from a stranger's. Hash is the content the write
// left — ownWriteDeleted for a removal — so the file is the run's own only
// while it still holds that content: a later edit by anyone else makes it
// foreign again. Spec is the active spec's filename stem when the write was
// recorded, which names the story or defect the write belongs to. At is the
// recording time in Unix nanoseconds and orders a path's records.
//
// On disk (ownWritesPath) one JSON object per line, appended by plan's tool
// hooks from the evidence of each call (plan_write_evidence.go), by the
// executor as a worker node finishes, and by an adopting gate's release.
type OwnWrite struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Node string `json:"node"`
	Spec string `json:"spec,omitempty"`
	At   int64  `json:"at"`
}

// ownWriteDeleted is the hash of a path the write removed.
const ownWriteDeleted = "deleted"

func ownWritesPath(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "own-writes.jsonl")
}

// inPlanWriteScope reports whether a repo-relative path is one plan may
// write: docs/, or the root CLAUDE.md or README.md. Only these are ever
// attributed to a run.
func inPlanWriteScope(rel string) bool {
	rel = filepath.ToSlash(rel)
	return rel == "CLAUDE.md" || rel == "README.md" || strings.HasPrefix(rel, "docs/")
}

// DirtyPaths lists every path git status reports in repo — staged,
// unstaged and untracked, each untracked file by name, both sides of a
// rename — in repo-relative slash form.
func DirtyPaths(repo string) ([]string, error) {
	out, err := exec.Command("git", "-C", repo, "status", "--porcelain", "-z", "--untracked-files=all").Output()
	if err != nil {
		return nil, fmt.Errorf("git status in %s: %w", repo, err)
	}
	paths := []string{}
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		paths = append(paths, e[3:])
		if e[0] == 'R' || e[0] == 'C' {
			if i+1 < len(entries) && entries[i+1] != "" {
				paths = append(paths, entries[i+1])
			}
			i++
		}
	}
	return paths, nil
}

// contentHash is the sha256 of repo/rel, or ownWriteDeleted when it is gone.
func contentHash(repo, rel string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if errors.Is(err, fs.ErrNotExist) {
		return ownWriteDeleted, nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func activeSpecStem(session string) string {
	return strings.TrimSuffix(filepath.Base(ReadActiveSpec(session)), ".md")
}

func appendOwnWrites(session, runID string, writes []OwnWrite) error {
	if len(writes) == 0 {
		return nil
	}
	sort.Slice(writes, func(i, j int) bool { return writes[i].Path < writes[j].Path })
	var buf strings.Builder
	for _, w := range writes {
		line, err := json.Marshal(w)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	f, err := os.OpenFile(ownWritesPath(session, runID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(buf.String())
	return err
}

// repoRelative is filePath relative to repo in slash form, false when it lies
// outside. Both sides are resolved through symlinks first: macOS reaches /tmp
// as /private/tmp. The deepest existing ancestor is what resolves, so a path
// whose directories do not exist yet — a write about to create them — still
// lands inside the repo.
func repoRelative(repo, filePath string) (string, bool) {
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return "", false
	}
	abs = resolveExistingAncestor(abs)
	if r, err := filepath.EvalSymlinks(repo); err == nil {
		repo = r
	}
	rel, err := filepath.Rel(repo, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func resolveExistingAncestor(abs string) string {
	rest := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return abs
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// readOwnWrites is the run's record, the latest write per path by its At — a
// retried record appended after a newer one never overrides it.
func readOwnWrites(session, runID string) (map[string]OwnWrite, error) {
	f, err := os.Open(ownWritesPath(session, runID))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]OwnWrite{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	latest := map[string]OwnWrite{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var w OwnWrite
		if json.Unmarshal(sc.Bytes(), &w) == nil && w.Path != "" {
			if prev, ok := latest[w.Path]; !ok || w.At >= prev.At {
				latest[w.Path] = w
			}
		}
	}
	return latest, sc.Err()
}

// RunOwnUncommittedWrites lists the run's own writes still uncommitted in the
// session checkout: recorded, dirty, and holding the content the run left.
// dirty is the checkout's DirtyPaths, passed in so a caller judging the
// whole tree reads git status once. Plan-call evidence whose recording
// failed is retried first, so a transient failure costs a run nothing.
func RunOwnUncommittedWrites(session, runID string, dirty []string) ([]OwnWrite, error) {
	repo := SessionRepoDir(session)
	if repo == "" {
		return nil, errors.New("session repo dir unavailable")
	}
	reconcilePlanToolWrites(session)
	if dirty == nil {
		var err error
		if dirty, err = DirtyPaths(repo); err != nil {
			return nil, err
		}
	}
	record, err := readOwnWrites(session, runID)
	if err != nil {
		return nil, err
	}
	return ownAmong(record, dirty, newHashCache(repo))
}

// ownAmong is the record's writes still dirty and still holding the content
// recorded — a later edit by another hand leaves the file foreign.
func ownAmong(record map[string]OwnWrite, dirty []string, hashes *hashCache) ([]OwnWrite, error) {
	var own []OwnWrite
	for _, p := range dirty {
		w, ok := record[p]
		if !ok {
			continue
		}
		if h, err := hashes.hash(p); err == nil && h == w.Hash {
			own = append(own, w)
		}
	}
	sort.Slice(own, func(i, j int) bool { return own[i].Path < own[j].Path })
	return own, nil
}

func ownWritePaths(ws []OwnWrite) []string {
	paths := make([]string, len(ws))
	for i, w := range ws {
		paths[i] = w.Path
	}
	return paths
}

// CondOwnWrites routes on the run's own uncommitted writes (MUX-264). Its
// value is an object with exactly one mode:
//
//	{"tree_only": true}       every dirty path is the run's own
//	{"pending": true}         the run has an own write uncommitted
//	{"story_from": "<node>"}  every own write belongs to the story the node's
//	                          report selected (STORY-SELECTED <KEY>)
const CondOwnWrites = "own_writes"

var storySelectedKeyRe = regexp.MustCompile(`STORY-SELECTED\s+([A-Z][A-Z0-9]*-[0-9]+)`)

func evalOwnWrites(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: CondOwnWrites}
	mode, arg, err := ownWritesMode(value)
	if err != nil {
		result.Detail = err.Error()
		ctx.ownWritesOutput = result.Detail
		return result
	}
	result.Pattern = mode
	if ctx.GraphRun == nil {
		result.Detail = CondOwnWrites + " is a graph condition: no run to read a record of"
		ctx.ownWritesOutput = result.Detail
		return result
	}
	repo := SessionRepoDir(ctx.Session)
	if repo == "" {
		result.Detail = "repo dir unavailable — cannot read the working tree"
		ctx.ownWritesOutput = result.Detail
		return result
	}
	dirty, err := DirtyPaths(repo)
	if err == nil {
		var own []OwnWrite
		if own, err = RunOwnUncommittedWrites(ctx.Session, ctx.GraphRun.ID, dirty); err == nil {
			result.Passed, result.Detail = judgeOwnWrites(ctx, mode, arg, dirty, own)
		}
	}
	if err != nil {
		result.Detail = "cannot read the run's own writes: " + err.Error()
	}
	ctx.ownWritesOutput = result.Detail
	return result
}

func judgeOwnWrites(ctx *ChainContext, mode, arg string, dirty []string, own []OwnWrite) (bool, string) {
	ownPaths := ownWritePaths(own)
	switch mode {
	case "tree_only":
		ownSet := map[string]bool{}
		for _, p := range ownPaths {
			ownSet[p] = true
		}
		var foreign []string
		for _, p := range dirty {
			if !ownSet[p] {
				foreign = append(foreign, p)
			}
		}
		switch {
		case len(foreign) > 0:
			return false, "files this run did not write: " + strings.Join(foreign, ", ")
		case len(own) > 0:
			return true, "only this run's own uncommitted writes: " + strings.Join(ownPaths, ", ")
		}
		return true, "working tree clean"
	case "pending":
		if len(own) == 0 {
			return false, "no uncommitted write of this run"
		}
		return true, "this run's own uncommitted writes: " + strings.Join(ownPaths, ", ")
	default:
		m := storySelectedKeyRe.FindStringSubmatch(nodeOutput(ctx, arg))
		if m == nil {
			return false, fmt.Sprintf("node %s's report names no STORY-SELECTED key — cannot tell whose writes these are", arg)
		}
		var others []string
		for _, w := range own {
			if !ownWriteBelongsTo(w, m[1]) {
				others = append(others, w.Path)
			}
		}
		if len(others) > 0 {
			return false, fmt.Sprintf("this run's own uncommitted writes for another spec than %s: %s", m[1], strings.Join(others, ", "))
		}
		return true, fmt.Sprintf("no uncommitted write of this run belongs to another spec than %s", m[1])
	}
}

// ownWriteBelongsTo reports whether a write is the story key's: its spec, or
// the file itself, is named for the key.
func ownWriteBelongsTo(w OwnWrite, key string) bool {
	for _, name := range []string{w.Spec, strings.TrimSuffix(filepath.Base(w.Path), ".md")} {
		if name == key || strings.HasPrefix(name, key+"-") {
			return true
		}
	}
	return false
}

func nodeOutput(ctx *ChainContext, nodeID string) string {
	statuses, err := ReadAllNodeStatuses(ctx.Session, ctx.GraphRun.ID)
	if err != nil {
		return ""
	}
	if st, ok := statuses[nodeID]; ok {
		return st.Output
	}
	return ""
}

// ownWritesMode parses CondOwnWrites's value.
func ownWritesMode(value any) (mode, arg string, err error) {
	obj, ok := value.(map[string]any)
	if !ok || len(obj) != 1 {
		return "", "", fmt.Errorf(`%s must be one of {"tree_only": true}, {"pending": true} or {"story_from": "<node>"}, got %v`, CondOwnWrites, value)
	}
	for k, v := range obj {
		switch k {
		case "tree_only", "pending":
			if b, ok := v.(bool); ok && b {
				return k, "", nil
			}
		case "story_from":
			if s, ok := v.(string); ok && s != "" {
				return k, s, nil
			}
		}
	}
	return "", "", fmt.Errorf(`%s must be one of {"tree_only": true}, {"pending": true} or {"story_from": "<node>"}, got %v`, CondOwnWrites, value)
}
