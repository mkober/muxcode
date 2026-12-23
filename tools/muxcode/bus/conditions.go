package bus

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ChainContext holds the evaluation context for condition expressions.
// Built by ProcessBashHook() from ToolEvent fields, or by the CLI from flags.
// When nil is passed to ResolveChain(), conditions are skipped (backward compatible).
type ChainContext struct {
	Session         string    // muxcode session name (for resolving serve state)
	ChangedFiles    []string  // cached from git diff --name-only HEAD
	Branch          string    // current branch (git rev-parse --abbrev-ref HEAD)
	ExitCode        int       // numeric exit code from ToolEvent
	Command         string    // command string from ToolEvent.ToolInput.Command
	Output          string    // stdout/stderr from ToolEvent.ToolResult (for output_contains)
	GraphRun        *GraphRun // set by the executor for condition nodes; nil on every other road
	Graph           *Graph    // set with GraphRun; spec_phase_committable fails closed without both
	freshness       *Freshness
	closeoutOutput  string // spec_closed_out's answer, the gate text on its failure edge
	ownWritesOutput string // own_writes's answer, naming the files it judged
	retriedOutput   string // run_retried's answer, quoting the check that stopped a fresh launch
}

// ConditionResult records per-condition evaluation details for --verbose output.
type ConditionResult struct {
	Type    string // e.g. "files_match", "branch_match"
	Pattern string // the pattern or value being tested
	Passed  bool
	Detail  string // human-readable explanation
}

// knownConditionTypes lists all recognized condition keys for validation.
var knownConditionTypes = map[string]bool{
	"files_match":            true,
	"files_not_match":        true,
	"branch_match":           true,
	"branch_not_match":       true,
	"command_match":          true,
	"command_not_match":      true,
	"first_command_match":    true,
	"grep_files_match":       true,
	"env_set":                true,
	"env_equals":             true,
	"output_contains":        true,
	"exit_code":              true,
	"spec_phases_remaining":  true,
	"spec_phase_committable": true,
	"spec_branch":            true,
	"swiftpm_query":          true,

	CondBranchBehind:             true,
	CondUpstreamTouchesSpecFiles: true,
	CondOutputToken:              true,
	CondSpecClosedOut:            true,
	CondOwnWrites:                true,
	CondRunRetried:               true,
}

// IsKnownCondition returns true if the condition type is recognized.
func IsKnownCondition(condType string) bool {
	return knownConditionTypes[condType]
}

// EvaluateConditions checks all conditions against the given context.
// Returns (allPassed, results). If conditions is nil or empty, returns (true, nil).
func EvaluateConditions(conditions map[string]any, ctx *ChainContext) (bool, []ConditionResult) {
	if len(conditions) == 0 {
		return true, nil
	}
	if ctx == nil {
		// No context — skip condition evaluation (backward compatible)
		return true, nil
	}

	// Populate git info lazily — only when conditions reference git state
	for condType := range conditions {
		if condType == "files_match" || condType == "files_not_match" || condType == "branch_match" {
			ctx.PopulateGitInfo()
			break
		}
	}

	var results []ConditionResult
	allPassed := true

	for condType, value := range conditions {
		result := evaluateCondition(condType, value, ctx)
		results = append(results, result)
		if !result.Passed {
			allPassed = false
		}
	}

	return allPassed, results
}

// evaluateCondition dispatches to the appropriate evaluator.
func evaluateCondition(condType string, value any, ctx *ChainContext) ConditionResult {
	switch condType {
	case "files_match":
		return evalFilesMatch(value, ctx)
	case "files_not_match":
		return evalFilesNotMatch(value, ctx)
	case "branch_match":
		return evalBranchMatch(value, ctx)
	case "branch_not_match":
		return evalBranchNotMatch(value, ctx)
	case "command_match":
		return evalCommandMatch(value, ctx)
	case "command_not_match":
		return evalCommandNotMatch(value, ctx)
	case "first_command_match":
		return evalFirstCommandMatch(value, ctx)
	case "grep_files_match":
		return evalGrepFilesMatch(value, ctx)
	case "env_set":
		return evalEnvSet(value)
	case "env_equals":
		return evalEnvEquals(value)
	case "output_contains":
		return evalOutputContains(value, ctx)
	case "exit_code":
		return evalExitCode(value, ctx)
	case "spec_phases_remaining":
		return evalSpecPhasesRemaining(value, ctx)
	case "spec_phase_committable":
		return evalSpecPhaseCommittable(value, ctx)
	case "spec_branch":
		return evalSpecBranch(value, ctx)
	case "swiftpm_query":
		return evalSwiftPMQuery(value, ctx)
	case CondBranchBehind:
		return evalBranchBehind(value, ctx)
	case CondUpstreamTouchesSpecFiles:
		return evalUpstreamTouchesSpecFiles(value, ctx)
	case CondOutputToken:
		return evalOutputToken(value, ctx)
	case CondSpecClosedOut:
		return evalSpecClosedOut(value, ctx)
	case CondOwnWrites:
		return evalOwnWrites(value, ctx)
	case CondRunRetried:
		return evalRunRetried(value, ctx)
	default:
		return ConditionResult{
			Type:   condType,
			Passed: false,
			Detail: "unknown condition type",
		}
	}
}

// evalFilesMatch checks if at least one changed file matches the glob pattern.
func evalFilesMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "files_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "files_match", Pattern: pattern}

	for _, f := range ctx.ChangedFiles {
		if fileGlobMatch(pattern, f) {
			result.Passed = true
			result.Detail = fmt.Sprintf("matched: %s", f)
			return result
		}
	}
	result.Detail = fmt.Sprintf("no files matched (checked %d files)", len(ctx.ChangedFiles))
	return result
}

// evalFilesNotMatch checks that no changed file matches the glob pattern.
func evalFilesNotMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "files_not_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "files_not_match", Pattern: pattern, Passed: true}

	for _, f := range ctx.ChangedFiles {
		if fileGlobMatch(pattern, f) {
			result.Passed = false
			result.Detail = fmt.Sprintf("file matched: %s", f)
			return result
		}
	}
	result.Detail = fmt.Sprintf("no files matched (checked %d files)", len(ctx.ChangedFiles))
	return result
}

// evalBranchMatch checks if the current branch matches a regex pattern.
func evalBranchMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "branch_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "branch_match", Pattern: pattern}

	re, err := regexp.Compile(pattern)
	if err != nil {
		result.Detail = fmt.Sprintf("invalid regex: %v", err)
		return result
	}

	result.Passed = re.MatchString(ctx.Branch)
	if result.Passed {
		result.Detail = fmt.Sprintf("branch %q matches", ctx.Branch)
	} else {
		result.Detail = fmt.Sprintf("branch %q does not match", ctx.Branch)
	}
	return result
}

// evalBranchNotMatch checks if the current branch does NOT match a regex pattern.
func evalBranchNotMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "branch_not_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "branch_not_match", Pattern: pattern}

	re, err := regexp.Compile(pattern)
	if err != nil {
		result.Detail = fmt.Sprintf("invalid regex: %v", err)
		return result
	}

	result.Passed = !re.MatchString(ctx.Branch)
	if result.Passed {
		result.Detail = fmt.Sprintf("branch %q does not match", ctx.Branch)
	} else {
		result.Detail = fmt.Sprintf("branch %q matches", ctx.Branch)
	}
	return result
}

// evalEnvSet checks if an environment variable is set and non-empty.
func evalEnvSet(value any) ConditionResult {
	name, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "env_set", Passed: false, Detail: "name must be a string"}
	}
	result := ConditionResult{Type: "env_set", Pattern: name}

	v := os.Getenv(name)
	result.Passed = v != ""
	if result.Passed {
		result.Detail = fmt.Sprintf("%s is set", name)
	} else {
		result.Detail = fmt.Sprintf("%s is not set or empty", name)
	}
	return result
}

// evalEnvEquals checks if an environment variable equals a specific value.
func evalEnvEquals(value any) ConditionResult {
	result := ConditionResult{Type: "env_equals"}

	m, ok := value.(map[string]any)
	if !ok {
		result.Detail = "value must be {name, value} object"
		return result
	}
	name, _ := m["name"].(string)
	expected, _ := m["value"].(string)
	if name == "" {
		result.Detail = "missing 'name' field"
		return result
	}
	result.Pattern = fmt.Sprintf("%s=%s", name, expected)

	actual := os.Getenv(name)
	result.Passed = actual == expected
	if result.Passed {
		result.Detail = fmt.Sprintf("%s equals %q", name, expected)
	} else {
		result.Detail = fmt.Sprintf("%s is %q, want %q", name, actual, expected)
	}
	return result
}

// evalCommandMatch checks if the command string matches a glob pattern.
func evalCommandMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "command_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "command_match", Pattern: pattern}
	result.Passed = globMatch(pattern, ctx.Command)
	if result.Passed {
		result.Detail = fmt.Sprintf("command %q matches %q", ctx.Command, pattern)
	} else {
		result.Detail = fmt.Sprintf("command %q does not match %q", ctx.Command, pattern)
	}
	return result
}

// evalCommandNotMatch checks that the command string does NOT match a glob
// pattern, read both raw and after stripCommandPrefix: an exclusion such as
// "muxcode *" must also catch `cd dir && muxcode send …`, which ClassifyCommand's
// raw prefix test leaves unclassified and so feeds the run or watch chain
// (MUX-177).
func evalCommandNotMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "command_not_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "command_not_match", Pattern: pattern}
	result.Passed = !globMatch(pattern, ctx.Command) && !globMatch(pattern, stripCommandPrefix(ctx.Command))
	if result.Passed {
		result.Detail = fmt.Sprintf("command %q does not match %q (good)", ctx.Command, pattern)
	} else {
		result.Detail = fmt.Sprintf("command %q matches excluded pattern %q", ctx.Command, pattern)
	}
	return result
}

// firstStatement returns the statement a command leads with, as
// parseShellStatements splits it: a leading `cd <dir> &&` dropped, leading
// NAME=value words stripped, surrounding whitespace trimmed. It never calls
// stripCommandPrefix, whose raw `&&` search reaches past statement and quote
// boundaries: `cd /repo; echo "x && tail app.log"` and `cd "/tmp/x && tail
// app.log"` each read as a tail, and an indented `  tail app.log` stayed
// unanchored (PR #177 review).
func firstStatement(cmd string) string {
	stmts, _ := dropLeadingCd(parseShellStatements(cmd))
	if len(stmts) == 0 {
		return ""
	}
	stmt := strings.TrimSpace(stmts[0])
	for {
		words := shellWords(stmt)
		if len(words) < 2 || !isEnvAssignment(words[0]) || !strings.HasPrefix(stmt, words[0]) {
			return stmt
		}
		stmt = strings.TrimSpace(stmt[len(words[0]):])
	}
}

// evalFirstCommandMatch checks that the command's first statement
// (firstStatement) matches a glob pattern. A raw "cd * && tail *" is not that:
// its first * spans later `&&`s and quoted text, so `cd /repo && echo "x &&
// tail app.log"` read as a log read (MUX-177 review, 2026-11-03).
func evalFirstCommandMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "first_command_match", Passed: false, Detail: "pattern must be a string"}
	}
	first := firstStatement(ctx.Command)
	result := ConditionResult{Type: "first_command_match", Pattern: pattern, Passed: globMatch(pattern, first)}
	if result.Passed {
		result.Detail = fmt.Sprintf("first command %q matches %q", first, pattern)
	} else {
		result.Detail = fmt.Sprintf("first command %q does not match %q", first, pattern)
	}
	return result
}

// evalGrepFilesMatch passes when the command's first statement is a grep and
// one of its input-file operands (grepFileOperands) matches the glob. A glob
// over the whole call cannot tell an operand from the search expression, so
// "grep *.log *" read `grep -rn app.log src/` as a log read (PR #177 review).
func evalGrepFilesMatch(value any, ctx *ChainContext) ConditionResult {
	pattern, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "grep_files_match", Passed: false, Detail: "pattern must be a string"}
	}
	result := ConditionResult{Type: "grep_files_match", Pattern: pattern}
	args := commandArgs(firstStatement(ctx.Command))
	if len(args) == 0 || filepath.Base(args[0]) != "grep" {
		result.Detail = fmt.Sprintf("command %q is not a grep", ctx.Command)
		return result
	}
	files := grepFileOperands(args[1:])
	for _, f := range files {
		if globMatch(pattern, f) {
			result.Passed = true
			result.Detail = fmt.Sprintf("grep input %q matches %q", f, pattern)
			return result
		}
	}
	result.Detail = fmt.Sprintf("no grep input of %q matches %q", files, pattern)
	return result
}

// grepShortWithArg are grep's short options that take an operand — attached
// (`-m5`) or as the next word (`-m 5`).
const grepShortWithArg = "ABCDdefm"

// grepLongWithArg are grep's long options whose operand may be the next word.
var grepLongWithArg = map[string]bool{
	"--regexp": true, "--file": true, "--max-count": true, "--after-context": true,
	"--before-context": true, "--context": true, "--label": true, "--include": true,
	"--exclude": true, "--exclude-from": true, "--exclude-dir": true, "--include-dir": true,
	"--binary-files": true, "--devices": true, "--directories": true, "--group-separator": true,
}

// grepFileOperands returns the input files of a grep call's arguments: option
// operands dropped, and the first operand dropped as the search pattern unless
// -e/-f (or their long forms) supplied it. Options may follow operands, as GNU
// grep permutes them; `--` ends option parsing.
func grepFileOperands(args []string) []string {
	var operands []string
	patternGiven := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, _, attached := strings.Cut(a, "=")
			if name == "--regexp" || name == "--file" {
				patternGiven = true
			}
			if grepLongWithArg[name] && !attached {
				i++
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				if a[j] == 'e' || a[j] == 'f' {
					patternGiven = true
				}
				if strings.IndexByte(grepShortWithArg, a[j]) >= 0 {
					if j == len(a)-1 {
						i++
					}
					break
				}
			}
		default:
			operands = append(operands, a)
		}
	}
	if !patternGiven && len(operands) > 0 {
		operands = operands[1:]
	}
	return operands
}

// evalSwiftPMQuery passes when whether the command is a SwiftPM query
// (swiftPMQuery, the predicate ClassifyCommand uses) equals the boolean value.
// It is a predicate, not a glob, because a query is spelled many ways the
// shell treats alike — a quoted `'list'`, a redirection before it.
func evalSwiftPMQuery(value any, ctx *ChainContext) ConditionResult {
	want, ok := value.(bool)
	if !ok {
		return ConditionResult{Type: "swiftpm_query", Passed: false, Detail: "value must be a boolean"}
	}
	got := swiftPMQuery(stripCommandPrefix(ctx.Command))
	return ConditionResult{
		Type:    "swiftpm_query",
		Pattern: fmt.Sprintf("%t", want),
		Passed:  got == want,
		Detail:  fmt.Sprintf("command %q is a SwiftPM query: %t", ctx.Command, got),
	}
}

// evalOutputContains checks if command output contains a substring.
func evalOutputContains(value any, ctx *ChainContext) ConditionResult {
	substr, ok := value.(string)
	if !ok {
		return ConditionResult{Type: "output_contains", Passed: false, Detail: "value must be a string"}
	}
	result := ConditionResult{Type: "output_contains", Pattern: substr}

	result.Passed = strings.Contains(ctx.Output, substr)
	if result.Passed {
		result.Detail = fmt.Sprintf("output contains %q", substr)
	} else {
		result.Detail = fmt.Sprintf("output does not contain %q", substr)
	}
	return result
}

// evalExitCode checks if the numeric exit code matches.
func evalExitCode(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: "exit_code"}

	var expected int
	switch v := value.(type) {
	case float64:
		expected = int(v) // JSON numbers decode as float64
	case int:
		expected = v
	case string:
		var err error
		expected, err = strconv.Atoi(v)
		if err != nil {
			result.Detail = fmt.Sprintf("invalid exit code: %q", v)
			return result
		}
	default:
		result.Detail = fmt.Sprintf("exit_code must be a number, got %T", value)
		return result
	}
	result.Pattern = strconv.Itoa(expected)

	result.Passed = ctx.ExitCode == expected
	if result.Passed {
		result.Detail = fmt.Sprintf("exit code %d matches", ctx.ExitCode)
	} else {
		result.Detail = fmt.Sprintf("exit code %d, want %d", ctx.ExitCode, expected)
	}
	return result
}

// evalSpecPhasesRemaining tests whether the active spec still has a phase
// with open checkbox items (MUX-121 loop termination — the predicate the
// close-spec guard already uses, exposed to the one condition dialect).
// Value true passes while a phase remains (the loop-continue edge); false
// passes when none do (the termination edge). No active spec, or an
// unreadable one, counts as nothing remaining — a loop must terminate,
// not spin, when its spec disappears. A transiently unresolvable repo dir
// counts as remaining: wrongly terminating loses work, wrongly continuing
// costs one bounded iteration.
func evalSpecPhasesRemaining(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: "spec_phases_remaining"}
	want, ok := value.(bool)
	if !ok {
		result.Detail = fmt.Sprintf("spec_phases_remaining must be true or false, got %T", value)
		return result
	}
	result.Pattern = strconv.FormatBool(want)

	// A refused pointer (outside the repo) counts as nothing remaining,
	// same as an unreadable spec — the loop terminates rather than spins.
	path, okSpec, transient, _ := activeSpecFile(ctx.Session)
	has := transient
	if okSpec {
		if _, found, err := SpecCurrentPhase(path); err == nil && found {
			has = true
		}
	}
	result.Passed = has == want
	result.Detail = fmt.Sprintf("open phase remaining=%v", has)
	return result
}

// evalSpecPhaseCommittable asks, before a commit gate, the question the
// phase-progress guard will ask after it — through the same predicate
// (phaseCommitReady), so the two never disagree. The value names the
// guarded commit node, which validation holds to the phase-progress guard.
// It passes when a phase is complete in the tree and not at HEAD; every
// other state —
// open phase, no spec, unreadable spec, a repo dir unresolvable this tick,
// or no graph-run context — fails closed, which in 50-spec-to-pr routes to
// the stuck gate: wrongly asking a human costs one gate, wrongly passing
// asks them to approve a commit the guard then declines (the 2026-09-09
// double-prompt this condition exists to remove).
func evalSpecPhaseCommittable(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: "spec_phase_committable"}
	nodeID, ok := value.(string)
	if !ok || nodeID == "" {
		result.Detail = fmt.Sprintf("spec_phase_committable must name the guarded commit node, got %T", value)
		return result
	}
	result.Pattern = nodeID
	if ctx.GraphRun == nil || ctx.Graph == nil {
		result.Detail = "spec_phase_committable needs a graph-run context"
		return result
	}
	if ctx.Graph.node(nodeID) == nil {
		result.Detail = fmt.Sprintf("spec_phase_committable names no node %q", nodeID)
		return result
	}
	v := phaseCommitReady(ctx.Session)
	switch {
	case v.transient:
		result.Detail = "repo dir unavailable this tick — phase completeness unknown"
	case v.refused:
		result.Detail = "active spec pointer resolves outside the repo"
	case v.noSpec:
		result.Detail = "no active spec to verify the phase against"
	case v.readErr != nil:
		result.Detail = fmt.Sprintf("cannot read active spec: %v", v.readErr)
	case v.unscoped:
		result.Detail = "a spec read unscoped is never commit-ready — " + SpecPhasesUnscopedWarning
	default:
		result.Passed = v.ready
		result.Detail = fmt.Sprintf("%d phases complete in the tree, %d at HEAD — guarded commit %s", v.completed, v.atHead, nodeID)
	}
	return result
}

// specIDPrefix is a spec filename's leading id — `MUX-178` in
// `MUX-178-spawn-node-cuts-no-worktree.md`.
var specIDPrefix = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+`)

// specBranchID returns the id a spec's branch must start with: the spec
// filename's leading id, or the whole filename (without .md) when it has none.
func specBranchID(specPath string) string {
	base := strings.TrimSuffix(filepath.Base(specPath), ".md")
	if id := specIDPrefix.FindString(base); id != "" {
		return id
	}
	return base
}

// evalSpecBranch tests whether the session repo's current branch belongs to
// the active spec: it is the spec's id, or starts with the id and a dash
// (`MUX-178-<slug>`, the `<id>-<slug>` convention). Value true passes on the
// spec's branch; false passes off it.
//
// The branch is read from the session repo, never ctx.Branch: on the graph
// road the evaluating process is the daemon, whose working directory is not
// the checkout the run commits to. No active spec, a refused pointer, a
// repo dir unresolvable this tick, or an unknown branch (detached HEAD, git
// failure) all fail for either value — so a spec-to-pr run routes to its
// branch gate and a human sees why. Unknown is never "off the branch":
// that would let spec_branch:false pass on a state nobody can name.
func evalSpecBranch(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: "spec_branch"}
	want, ok := value.(bool)
	if !ok {
		result.Detail = fmt.Sprintf("spec_branch must be true or false, got %T", value)
		return result
	}
	result.Pattern = strconv.FormatBool(want)

	path, repo, okSpec, transient, refused := activeSpecRepo(ctx.Session)
	switch {
	case transient:
		result.Detail = "repo dir unavailable this tick — branch unknown"
		return result
	case refused:
		result.Detail = "active spec pointer resolves outside the repo"
		return result
	case !okSpec:
		result.Detail = "no active spec to derive a branch from"
		return result
	}
	id := specBranchID(path)
	branch := CurrentBranchIn(repo)
	if branch == "" {
		result.Detail = "branch unknown (detached HEAD or git failure)"
		return result
	}
	on := branch == id || strings.HasPrefix(branch, id+"-")
	result.Passed = on == want
	result.Detail = fmt.Sprintf("branch %q, spec id %q, on spec branch=%v", branch, id, on)
	return result
}

// fileGlobMatch matches a file path against a glob pattern using filepath.Match
// semantics with ** support. Unlike globMatch() in tools.go (which treats * as
// crossing directory separators for tool permission patterns), this function uses
// standard file glob semantics: * matches within a single directory, ** crosses
// directory boundaries. Converts the glob pattern to a regex for reliable matching.
func fileGlobMatch(pattern, path string) bool {
	// No ** — use filepath.Match directly (fast path)
	if !strings.Contains(pattern, "**") {
		matched, err := filepath.Match(pattern, path)
		return err == nil && matched
	}

	// Convert glob pattern to regex:
	//   **  → match any path segments (including empty)
	//   *   → match within a single segment (no /)
	//   ?   → match single non-/ char
	//   .   → literal dot
	var re strings.Builder
	re.WriteString("^")

	i := 0
	for i < len(pattern) {
		switch {
		case i+1 < len(pattern) && pattern[i] == '*' && pattern[i+1] == '*':
			// ** — match anything including /
			i += 2
			if i >= len(pattern) {
				// ** at end of pattern — match everything remaining
				re.WriteString(".*")
			} else {
				// consume optional separator after **
				if pattern[i] == '/' {
					i++
				}
				re.WriteString("(?:.+/)?")
			}
		case pattern[i] == '*':
			re.WriteString("[^/]*")
			i++
		case pattern[i] == '?':
			re.WriteString("[^/]")
			i++
		case pattern[i] == '.':
			re.WriteString(`\.`)
			i++
		default:
			// Escape other regex metacharacters
			c := pattern[i]
			if strings.ContainsRune(`+{}()[]|^$\`, rune(c)) {
				re.WriteByte('\\')
			}
			re.WriteByte(c)
			i++
		}
	}

	re.WriteString("$")
	rx, err := regexp.Compile(re.String())
	if err != nil {
		return false
	}
	return rx.MatchString(path)
}

// changedFiles returns the list of changed files from git diff.
// Returns nil on error (git unavailable, not a repo, etc.).
func changedFiles() []string {
	out, err := exec.Command("git", "diff", "--name-only", "HEAD").Output()
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var files []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	return files
}

// branchName returns the current git branch name.
// Returns "" on error.
func branchName() string {
	out, err := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// BuildChainContext creates a ChainContext from ToolEvent fields.
// Git info (branch, changed files) is populated lazily via PopulateGitInfo()
// and only called when conditions actually reference them.
func BuildChainContext(ev *ToolEvent) *ChainContext {
	exitCode := 0
	if s := ev.GetExitCode(); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			exitCode = n
		}
	}
	return &ChainContext{
		Session:  BusSession(),
		ExitCode: exitCode,
		Command:  ev.ToolInput.Command,
		Output:   ev.GetOutput(50, 4000),
	}
}

// PopulateGitInfo fills in git-derived fields (ChangedFiles, Branch).
// Called only when condition evaluation needs them, avoiding unnecessary
// git subprocess calls when no conditions reference git state.
func (ctx *ChainContext) PopulateGitInfo() {
	if ctx == nil {
		return
	}
	if ctx.ChangedFiles == nil {
		ctx.ChangedFiles = changedFiles()
	}
	if ctx.Branch == "" {
		ctx.Branch = branchName()
	}
}

// BuildChainContextFromFlags creates a ChainContext from CLI flags for testing.
func BuildChainContextFromFlags(files, branch, output, exitCode string) *ChainContext {
	ctx := &ChainContext{
		Session: BusSession(),
	}

	if files != "" {
		for _, f := range strings.Split(files, ",") {
			f = strings.TrimSpace(f)
			if f != "" {
				ctx.ChangedFiles = append(ctx.ChangedFiles, f)
			}
		}
	} else {
		ctx.ChangedFiles = changedFiles()
	}

	if branch != "" {
		ctx.Branch = branch
	} else {
		ctx.Branch = branchName()
	}

	if output != "" {
		ctx.Output = output
	}

	if exitCode != "" {
		if n, err := strconv.Atoi(exitCode); err == nil {
			ctx.ExitCode = n
		}
	}

	return ctx
}

// FormatConditionResults formats ConditionResult slice for human-readable output.
func FormatConditionResults(results []ConditionResult) string {
	if len(results) == 0 {
		return "  (no conditions)"
	}
	var b strings.Builder
	for _, r := range results {
		status := "PASS"
		if !r.Passed {
			status = "FAIL"
		}
		if r.Pattern != "" {
			fmt.Fprintf(&b, "  [%s] %s %q: %s\n", status, r.Type, r.Pattern, r.Detail)
		} else {
			fmt.Fprintf(&b, "  [%s] %s: %s\n", status, r.Type, r.Detail)
		}
	}
	return b.String()
}

// ValidateConditions checks condition keys against known types.
// Returns warnings for unknown keys (not errors — forward compatibility).
func ValidateConditions(conditions map[string]any) []string {
	var warnings []string
	for key := range conditions {
		if !knownConditionTypes[key] {
			warnings = append(warnings, fmt.Sprintf("unknown condition type: %q", key))
		}
	}
	if v, has := conditions[CondOwnWrites]; has {
		if _, _, err := ownWritesMode(v); err != nil {
			warnings = append(warnings, err.Error())
		}
	}
	return append(warnings, freshnessValueWarnings(conditions)...)
}
