package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A retried story or defect loop meets its own uncommitted work (MUX-268).
// Its D1 — a worker's changes are the run's own by the evidence of the
// worker's tool calls — lives with plan's in plan_write_evidence.go. This file
// holds the other two answers:
//
//   - D3: a retry that meets a file the run cannot attribute parks at an
//     adopts_tree gate listing each file. Approving it adopts exactly the
//     listed files at the content shown; cancelling stops with the tree
//     untouched. Nothing is stashed, reset or discarded.
//   - D4: a retry_keeps_approval gate keeps its approval when the user retries
//     the run on the scope it last worked — the same branch and active spec.
//     Any other retry re-arms it, and the gate says why it asks again.

// treeEntry is one dirty path as the tree was read: its content hash, and
// whether it was foreign — dirty and not the run's own.
type treeEntry struct {
	Hash    string `json:"hash"`
	Foreign bool   `json:"foreign,omitempty"`
}

type treeSnapshot struct {
	Taken int64                `json:"taken"`
	Paths map[string]treeEntry `json:"paths"`
}

// readTreeState is the checkout's dirty paths, each with its content and
// whether the run's record owns it. One read of each file decides both, so the
// ownership and the hash an adopt list records describe the same content.
func readTreeState(session, runID string) (treeSnapshot, error) {
	repo := SessionRepoDir(session)
	if repo == "" {
		return treeSnapshot{}, errors.New("session repo dir unavailable")
	}
	dirty, err := DirtyPaths(repo)
	if err != nil {
		return treeSnapshot{}, err
	}
	reconcilePlanToolWrites(session)
	record, err := readOwnWrites(session, runID)
	if err != nil {
		return treeSnapshot{}, err
	}
	hashes := newHashCache(repo)
	own, err := ownAmong(record, dirty, hashes)
	if err != nil {
		return treeSnapshot{}, err
	}
	owned := map[string]bool{}
	for _, w := range own {
		owned[w.Path] = true
	}
	snap := treeSnapshot{Taken: time.Now().Unix(), Paths: map[string]treeEntry{}}
	for _, p := range dirty {
		h, err := hashes.hash(p)
		if err != nil {
			return treeSnapshot{}, err
		}
		snap.Paths[p] = treeEntry{Hash: h, Foreign: !owned[p]}
	}
	return snap, nil
}

// snapshotForeignFiles records, as an adopts_tree gate is raised, the files it
// will adopt — every dirty path the run does not own, at its content now —
// and returns them for the gate's text.
func snapshotForeignFiles(session, runID, nodeID string) ([]string, error) {
	state, err := readTreeState(session, runID)
	if err != nil {
		return nil, err
	}
	foreign := treeSnapshot{Taken: state.Taken, Paths: map[string]treeEntry{}}
	var paths []string
	for p, e := range state.Paths {
		if e.Foreign {
			foreign.Paths[p] = e
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	if err := os.MkdirAll(graphApprovalsDir(session, runID), 0755); err != nil {
		return nil, err
	}
	return paths, atomicWriteJSON(graphApprovalPath(session, runID, nodeID, "adopt"), foreign)
}

// adoptForeignFiles makes the files an approved adopts_tree gate listed the
// run's own, at the content the gate showed: a file changed since is not
// adopted, and the check that follows meets it again as foreign. A missing
// list adopts nothing, with the same result.
func adoptForeignFiles(session, runID, nodeID, by string) error {
	path := graphApprovalPath(session, runID, nodeID, "adopt")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		LogLifecycle(session, "warn", "daemon", "graph-own-work-adopted",
			fmt.Sprintf("%s: %s approved by %s with no file list recorded — nothing adopted", runID, nodeID, by))
		return nil
	}
	if err != nil {
		return err
	}
	var listed treeSnapshot
	if err := json.Unmarshal(data, &listed); err != nil {
		return err
	}
	spec, now := activeSpecStem(session), time.Now().UnixNano()
	var writes []OwnWrite
	for p, e := range listed.Paths {
		writes = append(writes, OwnWrite{Path: p, Hash: e.Hash, Node: nodeID, Spec: spec, At: now})
	}
	if err := appendOwnWrites(session, runID, writes); err != nil {
		return err
	}
	_ = os.Remove(path)
	LogLifecycle(session, "info", by, "graph-own-work-adopted",
		fmt.Sprintf("%s: %s approved by %s — adopted into this run: %s", runID, nodeID, by, strings.Join(ownWritePaths(writes), ", ")))
	return nil
}

// adoptGatePrompt appends to an adopts_tree gate's text the files its approval
// adopts, so the person approves exactly the list the executor records.
func adoptGatePrompt(prompt string, files []string) string {
	if len(files) == 0 {
		return prompt + " The tree now holds no file this run did not write: approving adopts nothing."
	}
	return prompt + " Approving adopts exactly these files, at their content now: " + strings.Join(files, ", ") + "."
}

// runScope is the branch and active spec a run last worked, compared by a
// retry under decision D4.
type runScope struct {
	Branch string `json:"branch"`
	Spec   string `json:"spec,omitempty"`
	At     int64  `json:"at"`
}

func runScopePath(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "scope.json")
}

// currentRunScope is the branch and active spec the checkout holds now. An
// active spec that is absent is no spec; one that cannot be read is an error,
// never an empty spec that could match a scope recorded with none.
func currentRunScope(session string) (runScope, error) {
	branch := CurrentBranchIn(SessionRepoDir(session))
	if branch == "" {
		return runScope{}, errors.New("the checkout's branch cannot be read")
	}
	data, err := os.ReadFile(ActiveSpecPath(session))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		data = nil
	case err != nil:
		return runScope{}, fmt.Errorf("the active spec cannot be read: %w", err)
	}
	return runScope{Branch: branch, Spec: strings.TrimSpace(string(data)), At: time.Now().Unix()}, nil
}

// recordRunScope stamps the scope the run works now. It is written when a
// retry_keeps_approval gate is released and as each worker node is dispatched.
//
// It fails closed: the scope the run worked before is removed first, so a
// scope that cannot be read or written leaves none, and a retry then asks for
// its gates again (D4) rather than matching an older scope. An error means
// even that removal failed — the caller must not advance, since a stale scope
// would stand.
func recordRunScope(session, runID string) error {
	path := runScopePath(session, runID)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		LogLifecycle(session, "warn", "daemon", "graph-run-scope-failed",
			fmt.Sprintf("%s: the previous scope cannot be cleared (%v) — the run waits until it can", runID, err))
		return err
	}
	scope, err := currentRunScope(session)
	if err == nil {
		err = atomicWriteJSON(path, scope)
	}
	if err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-run-scope-failed",
			fmt.Sprintf("%s: %v — no scope recorded, so a retry will ask for its gates again", runID, err))
	}
	return nil
}

// retryKeepsGate decides decision D4 for one retry_keeps_approval gate: kept
// only on the user's own retry of the scope the run last worked. reason says
// why, either way — it is what the re-armed gate shows.
func retryKeepsGate(session, runID, actor string) (bool, string) {
	if actor != ActorUser {
		return false, fmt.Sprintf("the retry was made by %s, not by the user", actor)
	}
	data, err := os.ReadFile(runScopePath(session, runID))
	var was runScope
	if err == nil {
		err = json.Unmarshal(data, &was)
	}
	if err != nil {
		return false, "the run recorded no branch or story to compare the retry with"
	}
	now, err := currentRunScope(session)
	switch {
	case err != nil:
		return false, err.Error()
	case now.Branch != was.Branch:
		return false, fmt.Sprintf("the checkout is on %s, but the run worked %s", now.Branch, was.Branch)
	case now.Spec != was.Spec:
		return false, fmt.Sprintf("the active spec is %s, but the run worked %s", orNone(now.Spec), orNone(was.Spec))
	}
	return true, fmt.Sprintf("the user retried the same scope (branch %s, spec %s)", now.Branch, orNone(now.Spec))
}

// rearmReasonPath holds why a retry re-armed a retry_keeps_approval gate,
// shown at the front of its prompt when it is asked again.
func rearmReasonPath(session, runID, nodeID string) string {
	return graphApprovalPath(session, runID, nodeID, "rearmed")
}

func rearmedGatePrompt(session, runID, nodeID, prompt string) string {
	data, err := os.ReadFile(rearmReasonPath(session, runID, nodeID))
	if err != nil || len(data) == 0 {
		return prompt
	}
	return "Asked again after a retry: " + strings.TrimSpace(string(data)) + ". " + prompt
}

// CondRunRetried passes when the run has been retried. Its value names the
// node whose report a fresh launch's failure quotes — the check that stopped it.
const CondRunRetried = "run_retried"

func evalRunRetried(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: CondRunRetried}
	node, ok := value.(string)
	if !ok || node == "" {
		result.Detail = CondRunRetried + " must name the node whose report a fresh launch quotes"
		return result
	}
	result.Pattern = node
	if ctx.GraphRun == nil {
		result.Detail = CondRunRetried + " is a graph condition: no run to read"
		return result
	}
	if ctx.GraphRun.Retries > 0 {
		result.Passed = true
		result.Detail = fmt.Sprintf("the run was retried (%d)", ctx.GraphRun.Retries)
	} else {
		result.Detail = fmt.Sprintf("a fresh launch, not a retry — it stops here. %s reported: %s", node, nodeOutput(ctx, node))
	}
	ctx.retriedOutput = result.Detail
	return result
}
