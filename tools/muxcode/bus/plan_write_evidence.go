package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// A graph run's own writes are proven per tool call (MUX-264 review): the
// guard hook saves, as the call starts, the paths the call writes and each
// one's state (ToolWriteStart); the post hook turns the ones it changed into
// the run's records (ToolWriteFinish). Writer identity is that evidence, never
// the directory or the time window.
//
// Two writers are recorded (toolWriterFor): plan, for every running run and
// only within its doc scope (MUX-264); and a graph worker, for its own run only
// and any path in the checkout, labelled with its node (MUX-268 D1). A file a
// worker's command changes without naming it — a lockfile a reinstall
// refreshes — is not attributed: the run meets it as foreign.
//
// Rules a recording follows:
//   - A path is a call's write target only when the call provably writes it:
//     a file tool's target, or an operand a shell command writes
//     (planShellWriteTargets). A read-only or unrecognised shell command owns
//     nothing, so a document another hand edits while plan reads it stays
//     foreign.
//   - A path dirty before the call and not already the run's own stays
//     foreign: plan ticking a file a stranger had edited does not absorb the
//     stranger's edit.
//   - The completed records — after-hash, active spec, time — are fixed once,
//     when the call finishes, and persisted with the evidence before any
//     ledger append. A failed append retries those exact records, never a
//     later tree, and drops each run's records once its append succeeds, so
//     a partial success is not repeated over a newer write.
//   - Evidence that cannot be completed — never finished, or its records
//     not computable — is dropped once stale, with a logged error, rather
//     than inferred from what the tree holds later. Evidence that cannot be
//     saved records nothing. Both read as foreign at the next clean-tree
//     check, which stops naming the file.
//   - A provider whose plan fires no tool hooks records nothing, by the same
//     rule.
type planToolPending struct {
	ID       string                `json:"id"`
	Tool     string                `json:"tool"`
	At       int64                 `json:"at"`
	Runs     []string              `json:"runs"`
	Paths    []planToolPath        `json:"paths"`
	Finished bool                  `json:"finished,omitempty"`
	Records  map[string][]OwnWrite `json:"records,omitempty"`
	Node     string                `json:"node,omitempty"` // a worker's graph node, the records' label; "" for plan
}

type planToolPath struct {
	Path  string   `json:"path"`
	Hash  string   `json:"hash"`
	Dirty bool     `json:"dirty,omitempty"`
	OwnBy []string `json:"own_by,omitempty"`
}

// planToolPendingStale is how long an unfinished call's evidence waits for
// its post hook before a reconcile drops it.
const planToolPendingStale = 30 * time.Minute

var planToolIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func planToolPendingDir(session string) string {
	return filepath.Join(BusDir(session), "plan-write-evidence")
}

func planToolPendingPath(session, id string) string {
	if id == "" {
		id = "no-tool-use-id"
	}
	return filepath.Join(planToolPendingDir(session), planToolIDUnsafe.ReplaceAllString(id, "_")+".json")
}

// planWriteTools are the plan tool calls that can write the checkout.
var planWriteTools = map[string]bool{"Bash": true, "Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true}

// toolWriter is whose writes a tool call's evidence records: the runs, the
// records' node label ("" labels them as plan's), and whether only plan's doc
// scope counts.
type toolWriter struct {
	runs      []string
	node      string
	planScope bool
}

// toolWriterFor resolves role to its writer: plan writes for every running run
// within its scope; a graph worker for its own run while that run is running.
// Any other role records nothing.
func toolWriterFor(session, role string) toolWriter {
	if role == "plan" {
		return toolWriter{runs: runningGraphRunIDs(session), planScope: true}
	}
	runID, nodeID, ok := spawnRunNode(session, role)
	if !ok || !containsString(runningGraphRunIDs(session), runID) {
		return toolWriter{}
	}
	return toolWriter{runs: []string{runID}, node: nodeID}
}

// spawnRunNode is the graph run and node a spawn role works for.
func spawnRunNode(session, role string) (string, string, bool) {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return "", "", false
	}
	for _, e := range entries {
		if e.SpawnRole == role && e.RunID != "" {
			return e.RunID, e.NodeID, true
		}
	}
	return "", "", false
}

// ToolWriteStart saves the evidence for a tool call of role about to run,
// when role writes for a running graph run (toolWriterFor). The repo, git
// status and every hash are read once for the call, whatever the number of
// runs. It returns an error only when the evidence could not be saved.
func ToolWriteStart(session, role string, ev *ToolEvent) error {
	if ev == nil || !planWriteTools[ev.ToolName] {
		return nil
	}
	repo := SessionRepoDir(session)
	if repo == "" {
		return nil
	}
	writer := toolWriterFor(session, role)
	runs := writer.runs
	if role == "plan" || len(runs) > 0 {
		reconcilePlanToolWrites(session)
	}
	if len(runs) == 0 {
		return nil
	}
	cwd, _ := os.Getwd()
	named := planToolNamedPaths(repo, cwd, ev, writer.planScope)
	if len(named) == 0 {
		return nil
	}
	dirty, err := DirtyPaths(repo)
	if err != nil {
		return planToolEvidenceFailed(session, named, err)
	}
	hashes := newHashCache(repo)
	owned := map[string][]string{}
	for _, run := range runs {
		record, err := readOwnWrites(session, run)
		if err != nil {
			return planToolEvidenceFailed(session, named, err)
		}
		own, err := ownAmong(record, dirty, hashes)
		if err != nil {
			return planToolEvidenceFailed(session, named, err)
		}
		for _, w := range own {
			owned[w.Path] = append(owned[w.Path], run)
		}
	}
	dirtySet := map[string]bool{}
	for _, p := range dirty {
		dirtySet[p] = true
	}
	pending := planToolPending{ID: ev.ToolUseID, Tool: ev.ToolName, At: time.Now().Unix(), Runs: runs, Node: writer.node}
	for _, p := range named {
		h, err := hashes.hash(p)
		if err != nil {
			return planToolEvidenceFailed(session, named, err)
		}
		pending.Paths = append(pending.Paths, planToolPath{Path: p, Hash: h, Dirty: dirtySet[p], OwnBy: owned[p]})
	}
	if err := os.MkdirAll(planToolPendingDir(session), 0755); err != nil {
		return planToolEvidenceFailed(session, named, err)
	}
	if err := atomicWriteJSON(planToolPendingPath(session, ev.ToolUseID), pending); err != nil {
		return planToolEvidenceFailed(session, named, err)
	}
	return nil
}

func planToolEvidenceFailed(session string, named []string, err error) error {
	err = fmt.Errorf("evidence for %s not saved, so the write is not recorded as the run's own: %w", strings.Join(named, ", "), err)
	LogLifecycle(session, "error", "hook", "graph-own-writes-unrecorded", err.Error())
	return err
}

// ToolWriteFinish fixes the call's records — the named paths it changed, with
// their content now — persists them with the evidence, then appends them to
// the ledger of every run its start recorded. A call with no saved evidence
// records nothing. It returns the recording's error; persisted records stay
// for a later retry.
func ToolWriteFinish(session string, ev *ToolEvent) error {
	if ev == nil || !planWriteTools[ev.ToolName] {
		return nil
	}
	path := planToolPendingPath(session, ev.ToolUseID)
	pending, err := readPlanToolPending(path)
	if err != nil || pending == nil || pending.Finished {
		return err
	}
	records, err := completedPlanToolWrites(session, pending)
	if err != nil {
		LogLifecycle(session, "error", "hook", "graph-own-writes-unrecorded",
			fmt.Sprintf("plan %s %s: its writes could not be read: %v — they read as foreign; the evidence is dropped once stale", pending.Tool, pending.ID, err))
		return err
	}
	pending.Finished, pending.Records = true, records
	persistErr := atomicWriteJSON(path, pending)
	if persistErr != nil {
		persistErr = fmt.Errorf("plan %s %s: completed records not persisted before the append: %w", pending.Tool, pending.ID, persistErr)
		LogLifecycle(session, "error", "hook", "graph-own-writes-unrecorded", persistErr.Error())
	}
	return errors.Join(persistErr, appendPendingRecords(session, path, pending))
}

func readPlanToolPending(path string) (*planToolPending, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p planToolPending
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &p, nil
}

// completedPlanToolWrites is, per run, the records of the named paths the
// call changed — skipping, for a run, a path that was a stranger's before the
// call.
func completedPlanToolWrites(session string, pending *planToolPending) (map[string][]OwnWrite, error) {
	repo := SessionRepoDir(session)
	if repo == "" {
		return nil, errors.New("session repo dir unavailable")
	}
	spec := activeSpecStem(session)
	now := time.Now().UnixNano()
	label := pending.Node
	if label == "" {
		label = "plan " + pending.Tool
	}
	records := map[string][]OwnWrite{}
	for _, p := range pending.Paths {
		after, err := contentHash(repo, p.Path)
		if err != nil {
			return nil, err
		}
		if after == p.Hash {
			continue
		}
		for _, run := range pending.Runs {
			if p.Dirty && !containsString(p.OwnBy, run) {
				LogLifecycle(session, "info", "hook", "graph-own-writes-foreign-kept",
					fmt.Sprintf("%s: %s was dirty before %s's %s and not the run's own — left foreign", run, p.Path, label, pending.Tool))
				continue
			}
			records[run] = append(records[run], OwnWrite{Path: p.Path, Hash: after, Node: label, Spec: spec, At: now})
		}
	}
	return records, nil
}

// appendPendingRecords appends each run's persisted records, dropping a run's
// once its append succeeds, and removes the evidence when none are left. A
// lost progress update re-appends identical records, which is harmless.
func appendPendingRecords(session, path string, pending *planToolPending) error {
	runs := make([]string, 0, len(pending.Records))
	for run := range pending.Records {
		runs = append(runs, run)
	}
	sort.Strings(runs)
	var errs []error
	for _, run := range runs {
		if err := appendOwnWrites(session, run, pending.Records[run]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", run, err))
			continue
		}
		delete(pending.Records, run)
	}
	if len(pending.Records) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := atomicWriteJSON(path, pending); err != nil {
		errs = append(errs, fmt.Errorf("progress not persisted, a retry repeats the records already appended: %w", err))
	}
	err := errors.Join(errs...)
	LogLifecycle(session, "error", "hook", "graph-own-writes-unrecorded",
		fmt.Sprintf("plan %s %s: %v — the records are kept and retried at the next plan call or record read", pending.Tool, pending.ID, err))
	return err
}

// reconcilePlanToolWrites retries the persisted records of every finished
// call, and drops — logged, never inferred from the tree — the evidence of a
// call that did not finish within planToolPendingStale.
func reconcilePlanToolWrites(session string) {
	entries, err := os.ReadDir(planToolPendingDir(session))
	if err != nil {
		return
	}
	stale := time.Now().Add(-planToolPendingStale).Unix()
	for _, e := range entries {
		path := filepath.Join(planToolPendingDir(session), e.Name())
		pending, err := readPlanToolPending(path)
		switch {
		case err != nil || pending == nil:
		case pending.Finished:
			_ = appendPendingRecords(session, path, pending)
		case pending.At <= stale:
			LogLifecycle(session, "error", "hook", "graph-own-writes-unrecorded",
				fmt.Sprintf("plan %s %s never completed its recording — its writes are not inferred from the tree and read as foreign", pending.Tool, pending.ID))
			_ = os.Remove(path)
		}
	}
}

func runningGraphRunIDs(session string) []string {
	runs, err := ListGraphRuns(session)
	if err != nil {
		return nil
	}
	var ids []string
	for _, r := range runs {
		if r.State == GraphRunRunning {
			ids = append(ids, r.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// hashCache hashes each repo path once per plan call.
type hashCache struct {
	repo string
	seen map[string]string
}

func newHashCache(repo string) *hashCache { return &hashCache{repo: repo, seen: map[string]string{}} }

func (c *hashCache) hash(rel string) (string, error) {
	if h, ok := c.seen[rel]; ok {
		return h, nil
	}
	h, err := contentHash(c.repo, rel)
	if err == nil {
		c.seen[rel] = h
	}
	return h, err
}

// planToolNamedPaths is the checkout paths a call writes — only plan's doc
// scope when planScope — as a file tool's target or the write operands of a
// shell command (planShellWriteTargets).
func planToolNamedPaths(repo, cwd string, ev *ToolEvent, planScope bool) []string {
	var targets []string
	if ev.ToolName == "Bash" {
		targets = planShellWriteTargets(ev.ToolInput.Command, cwd)
	} else {
		targets = append([]string{ev.ToolInput.FilePath, ev.ToolInput.NotebookPath}, ev.ToolInput.PatchPaths...)
	}
	seen := map[string]bool{}
	var files []string
	for _, t := range targets {
		if t == "" {
			continue
		}
		rel, ok := repoRelative(repo, absUnder(cwd, t))
		if ok && (!planScope || inPlanWriteScope(rel)) && !seen[rel] {
			seen[rel] = true
			files = append(files, rel)
		}
	}
	sort.Strings(files)
	return files
}

// planShellWriteTargets is every path a shell command provably writes,
// absolute: the operands of mv (sources and destination), cp (destination),
// rm, touch and tee, the files of an in-place perl -i or sed -i, and each
// output redirection's file. A destination directory of mv or cp names each
// of the statement's sources inside it. `cd DIR` moves the working directory
// for the statements after it. Any other command — cat, grep, git, a script —
// writes nothing as far as attribution goes, and a path that is not literal
// (a variable, glob, ~ or substitution) is dropped, as is a relative path
// after a cd that is not: an unrecognised write is left foreign rather than
// guessed.
func planShellWriteTargets(command, cwd string) []string {
	var out []string
	add := func(p string) {
		if literalShellPath(p) && (filepath.IsAbs(p) || cwd != "") {
			out = append(out, absUnder(cwd, p))
		}
	}
	stmts, _ := parseShellStatements(stripHeredocBodies(command))
	for _, stmt := range stmts {
		words := shellWords(stmt)
		args := make([]string, 0, len(words))
		for i := 0; i < len(words); i++ {
			w := words[i]
			switch {
			case w == "(" || w == ")":
			case isOutputRedirect(w):
				if i+1 < len(words) {
					add(unquote(words[i+1]))
					i++
				}
			case isRedirectWord(w):
				i++
			case len(args) == 0 && isEnvAssignment(w):
			default:
				args = append(args, unquote(w))
			}
		}
		if len(args) == 0 {
			continue
		}
		name, operands := filepath.Base(args[0]), args[1:]
		if name == "cd" {
			if len(operands) == 1 && literalShellPath(operands[0]) && (filepath.IsAbs(operands[0]) || cwd != "") {
				cwd = absUnder(cwd, operands[0])
			} else {
				cwd = ""
			}
			continue
		}
		for _, p := range commandWriteOperands(name, operands, cwd) {
			add(p)
		}
	}
	return out
}

// isOutputRedirect reports a redirection word that writes a file: one with a
// '>' that does not duplicate a descriptor (2>&, >&).
func isOutputRedirect(w string) bool {
	return strings.Contains(w, ">") && !strings.HasSuffix(w, "&") && strings.Trim(w, "0123456789&>|") == ""
}

func literalShellPath(p string) bool {
	return p != "" && !strings.ContainsAny(p, "$`*?[~{\\\"'")
}

// plainFileOptions are, per file-writing command, the options that take no
// value — the only ones a statement may carry for its operands to be
// attributed. Any other option, one taking a value (touch -r, cp -t, mv -S)
// or one not listed, refuses attribution for the statement: its operands may
// be files it only reads, and guessing is how a stranger's edit to one would
// become the run's own.
var plainFileOptions = map[string]struct {
	short string
	long  []string
}{
	"rm":    {"dfiIrRv", []string{"force", "recursive", "verbose", "dir"}},
	"touch": {"acfhm", []string{"no-create", "no-dereference"}},
	"tee":   {"aip", []string{"append", "ignore-interrupts"}},
	"mv":    {"fhinv", []string{"force", "no-clobber", "verbose", "interactive"}},
	"cp":    {"aRrfHiLnPpvX", []string{"force", "recursive", "archive", "verbose", "no-clobber", "interactive"}},
}

// plainOperands is the operands of a command whose options are all listed in
// plainFileOptions, false when one is not.
func plainOperands(name string, args []string) ([]string, bool) {
	opts := plainFileOptions[name]
	var ops []string
	endOpts := false
	for _, a := range args {
		switch {
		case a == "" || a == "-":
		case endOpts || !strings.HasPrefix(a, "-"):
			ops = append(ops, a)
		case a == "--":
			endOpts = true
		case strings.HasPrefix(a, "--"):
			if !containsString(opts.long, a[2:]) {
				return nil, false
			}
		default:
			for _, c := range a[1:] {
				if !strings.ContainsRune(opts.short, c) {
					return nil, false
				}
			}
		}
	}
	return ops, true
}

// inPlaceEditFiles is the files an in-place sed or perl rewrites: none
// without an in-place flag, and none when an option is not one this parser
// knows — the statement is refused, never guessed. The script (the first
// operand unless -e/-f gave one) and a -f script file are read, not written.
func inPlaceEditFiles(name string, args []string) []string {
	plain, scriptFlags := "Enrsuz", "ef"
	if name == "perl" {
		plain, scriptFlags = "0123456789aflnpsw", "eE"
	}
	inPlace, script, endOpts := false, false, false
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case endOpts || !strings.HasPrefix(a, "-") || a == "-":
			if !script {
				script = true
			} else if a != "" {
				files = append(files, a)
			}
		case a == "--":
			endOpts = true
		case name == "sed" && (a == "--in-place" || strings.HasPrefix(a, "--in-place=")):
			inPlace = true
		case name == "sed" && (a == "--expression" || a == "--file"):
			script = true
			i++
		case name == "sed" && (strings.HasPrefix(a, "--expression=") || strings.HasPrefix(a, "--file=")):
			script = true
		case strings.HasPrefix(a, "--"):
			return nil
		default:
			flags := a[1:]
			for j, c := range flags {
				switch {
				case c == 'i':
					inPlace = true
					if name == "sed" && j == len(flags)-1 && i+1 < len(args) && args[i+1] == "" {
						i++
					}
				case strings.ContainsRune(scriptFlags, c) && j == len(flags)-1:
					script = true
					i++
				case strings.ContainsRune(plain, c):
					continue
				default:
					return nil
				}
				break
			}
		}
	}
	if !inPlace {
		return nil
	}
	return files
}

func commandWriteOperands(name string, args []string, cwd string) []string {
	switch name {
	case "sed", "perl":
		return inPlaceEditFiles(name, args)
	case "rm", "touch", "tee":
		ops, _ := plainOperands(name, args)
		return ops
	case "mv", "cp":
		ops, ok := plainOperands(name, args)
		if !ok || len(ops) < 2 {
			return nil
		}
		dest, srcs := ops[len(ops)-1], ops[:len(ops)-1]
		var out []string
		if name == "mv" {
			out = append(out, srcs...)
		}
		if strings.HasSuffix(dest, "/") || (cwd != "" && isDir(absUnder(cwd, dest))) || len(srcs) > 1 {
			for _, s := range srcs {
				out = append(out, filepath.Join(dest, filepath.Base(s)))
			}
		} else {
			out = append(out, dest)
		}
		return out
	}
	return nil
}
