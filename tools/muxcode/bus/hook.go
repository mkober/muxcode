package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// ToolEvent represents the JSON event received from a Claude Code or Codex
// hook. Both dialects share these field names; the differences (Codex's
// bare-string tool_response, its apply_patch payload arriving in
// tool_input.command, the exit code living in the transcript) are folded in
// by ParseToolEvent so every consumer reads one shape — see hook_codex.go.
//
// ToolName is needed to gate MCP tools, which carry no bash command to
// inspect. StopHookActive is set on Stop events when a Stop hook already
// blocked once this turn — the loop guard for the self-poll re-launch hook.
// ToolUseID and TranscriptPath locate a Codex shell command's real exit code.
//
// RawError is the `error` of Claude's PostToolUseFailure event — the event a
// Bash call that exits non-zero arrives on instead of PostToolUse — holding
// both its status line and its output, with no tool_response (MUX-204). It is
// kept raw because every hook returns silently on a parse error, the guard
// included: a non-string `error` on some other event must not fail the parse.
//
// Dialect is DialectAgy or DialectGemini for an event folded in from that
// CLI's shape, "" for Claude and Codex; Agy carries agy's turn context, and
// NativeTool a gemini event's tool name before normalization.
type ToolEvent struct {
	HookEventName string          `json:"hook_event_name,omitempty"`
	ToolName      string          `json:"tool_name,omitempty"`
	ToolInput     ToolInput       `json:"tool_input"`
	ToolResponse  json.RawMessage `json:"tool_response,omitempty"`
	ToolResult    json.RawMessage `json:"tool_result,omitempty"`
	RawExitCode   interface{}     `json:"exit_code,omitempty"`
	RawError      json.RawMessage `json:"error,omitempty"`
	// Codex event context: transcript lookup, UserPromptSubmit and Stop fields.
	ToolUseID            string `json:"tool_use_id,omitempty"`
	TranscriptPath       string `json:"transcript_path,omitempty"`
	Prompt               string `json:"prompt,omitempty"`
	LastAssistantMessage string `json:"last_assistant_message,omitempty"`
	StopHookActive       bool   `json:"stop_hook_active,omitempty"`
	// agy and gemini event context — see the type doc.
	Dialect    string      `json:"-"`
	Agy        *AgyContext `json:"-"`
	NativeTool string      `json:"-"`
	// exitCode memoizes GetExitCode: the Codex path reads the transcript.
	exitCode *string
}

// ToolInput holds the input fields of a tool event.
//
// Content carries Write's whole-file payload where Edit sends NewString, so a
// check that reads only one of the two silently skips half the writes;
// OldString is the text an Edit replaces. Patch
// and PatchPaths are filled for a Codex apply_patch call, and FilePath then
// mirrors the first patched path so file guards and the analyze hook read one
// field for both dialects.
//
// RunInBackground is Claude's run_in_background flag, kept raw so a value of
// an unexpected type still reads as set (backgroundLaunch).
type ToolInput struct {
	Command         string          `json:"command,omitempty"`
	Description     string          `json:"description,omitempty"`
	FilePath        string          `json:"file_path,omitempty"`
	NotebookPath    string          `json:"notebook_path,omitempty"`
	OldString       string          `json:"old_string,omitempty"`
	NewString       string          `json:"new_string,omitempty"`
	Content         string          `json:"content,omitempty"`
	RunInBackground json.RawMessage `json:"-"`
	Patch           string          `json:"-"`
	PatchPaths      []string        `json:"-"`
}

// UnmarshalJSON accepts a shell command given as an argv array (a Codex
// unified-exec shape) as well as the plain string both CLIs normally send.
func (ti *ToolInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		Command         json.RawMessage `json:"command"`
		Description     string          `json:"description"`
		FilePath        string          `json:"file_path"`
		NotebookPath    string          `json:"notebook_path"`
		OldString       string          `json:"old_string"`
		NewString       string          `json:"new_string"`
		Content         string          `json:"content"`
		RunInBackground json.RawMessage `json:"run_in_background"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*ti = ToolInput{
		Command:         commandFromRaw(raw.Command),
		Description:     raw.Description,
		FilePath:        raw.FilePath,
		NotebookPath:    raw.NotebookPath,
		OldString:       raw.OldString,
		NewString:       raw.NewString,
		Content:         raw.Content,
		RunInBackground: raw.RunInBackground,
	}
	return nil
}

// commandFromRaw reads a command that is a string, or an argv array — a
// `sh -c <script>` wrapper collapses to the script, anything else joins.
func commandFromRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var argv []string
	if json.Unmarshal(raw, &argv) != nil || len(argv) == 0 {
		return ""
	}
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") && isShellBinary(argv[0]) {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

func isShellBinary(p string) bool {
	switch filepath.Base(p) {
	case "bash", "sh", "zsh", "dash":
		return true
	}
	return false
}

// ParseToolEvent parses a JSON tool event from raw bytes in any dialect —
// Claude, Codex, agy (parseAgyEvent) or gemini (normalizeGemini) — into the
// Claude shape: Claude tool names and Claude input fields.
func ParseToolEvent(data []byte) (*ToolEvent, error) {
	if IsAgyHookPayload(data) {
		return parseAgyEvent(data)
	}
	var ev ToolEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, err
	}
	ev.normalizeGemini()
	ev.normalizeCodex()
	return &ev, nil
}

// GetExitCode extracts the exit code from a tool event.
// A Claude PostToolUseFailure event resolves through failureExitCode and is
// never "0". Otherwise: top-level exit_code, then tool_response/tool_result
// exit_code, then interrupted flag, then stderr prefix; a Codex event resolves
// through the transcript instead (hook_codex.go) and yields "" — unknown —
// rather than the Claude default when nothing recorded a status.
func (ev *ToolEvent) GetExitCode() string {
	if ev.exitCode != nil {
		return *ev.exitCode
	}
	code := ev.resolveExitCode()
	ev.exitCode = &code
	return code
}

// claudeFailureEvent is the hook event Claude Code fires instead of
// PostToolUse for a tool call that fails — for Bash, a non-zero exit.
const claudeFailureEvent = "PostToolUseFailure"

// postToolUseEvent is the hook event both CLIs fire after a tool call returns.
const postToolUseEvent = "PostToolUse"

// failureExitLineRe matches the status line Claude puts first in a
// PostToolUseFailure error. Anchored to the start of the text: with no status
// line (the shell never started), a later "Exit code N" is command output.
var failureExitLineRe = regexp.MustCompile(`\A\s*Exit code (\d+)\b`)

// failureExitCode resolves a PostToolUseFailure event: the code on error's
// leading "Exit code N" line, else "1" — for an interrupt or a shell that never
// started, neither of which names a code, and for a contradictory "Exit code 0".
// "1" rather than an "unknown" sentinel (MUX-204 Decision 1): HookOutcome would
// call either a failure, but chain conditions parse the code with Atoi, and an
// unparseable one leaves ChainContext.ExitCode at 0, matching `exit_code: 0`.
// It is also what an interrupted tool_response already records.
func (ev *ToolEvent) failureExitCode() string {
	if m := failureExitLineRe.FindStringSubmatch(ev.errorText()); m != nil && m[1] != "0" {
		return m[1]
	}
	return "1"
}

// errorText is RawError when it is a JSON string, else "".
func (ev *ToolEvent) errorText() string {
	var s string
	_ = json.Unmarshal(ev.RawError, &s)
	return s
}

func (ev *ToolEvent) resolveExitCode() string {
	if ev.HookEventName == claudeFailureEvent {
		return ev.failureExitCode()
	}
	if code := interfaceToString(ev.RawExitCode); code != "" {
		return code
	}
	for _, raw := range []json.RawMessage{ev.ToolResponse, ev.ToolResult} {
		if len(raw) == 0 {
			continue
		}
		var obj map[string]interface{}
		if err := json.Unmarshal(raw, &obj); err != nil {
			continue
		}
		if code := interfaceToString(obj["exit_code"]); code != "" {
			return code
		}
		if interrupted, ok := obj["interrupted"].(bool); ok && interrupted {
			return "1"
		}
		if stderr, ok := obj["stderr"].(string); ok && strings.HasPrefix(stderr, "Error:") {
			return "1"
		}
	}
	if code, handled := ev.codexExitCode(); handled {
		return code
	}
	return "0"
}

// backgroundLaunch reports whether a Bash event's result describes a call that
// had not finished when its hook fired, with the background task id its
// response names, if any.
//
// Claude completes a run_in_background call at dispatch, and moves a
// foreground call that outlives its timeout to the background; either way it
// fires PostToolUse then, with a tool_response holding backgroundTaskId and no
// exit status, and fires no hook when the task ends. resolveExitCode's "0"
// default read that as success, so the run chain told watch a script had
// passed minutes before it exited 1 (MUX-176, measured 2026-10-22). A timed-out
// call carries the id without the flag, so either signal counts.
//
// Completion that cannot be read fails closed: a run_in_background of any
// value but false, a backgroundTaskId of any value, and a PostToolUse with
// neither an object tool_response nor an exit_code all count as unfinished. A
// PostToolUseFailure is a finished call, and a Codex event resolves its status
// from the transcript.
func (ev *ToolEvent) backgroundLaunch() (taskID string, unfinished bool) {
	if ev.HookEventName == claudeFailureEvent || ev.codexShaped() {
		return "", false
	}
	switch strings.TrimSpace(string(ev.ToolInput.RunInBackground)) {
	case "", "false":
	default:
		unfinished = true
	}
	var resp map[string]json.RawMessage
	if err := json.Unmarshal(ev.ToolResponse, &resp); err != nil || resp == nil {
		statusRead := interfaceToString(ev.RawExitCode) != ""
		return "", unfinished || (ev.HookEventName == postToolUseEvent && !statusRead)
	}
	raw, ok := resp["backgroundTaskId"]
	if !ok {
		return "", unfinished
	}
	if json.Unmarshal(raw, &taskID) != nil {
		taskID = string(raw)
	}
	return taskID, true
}

// GetOutput extracts the command output from a tool event's response.
// Returns the last maxLines lines with ANSI codes stripped, truncated to maxChars.
func (ev *ToolEvent) GetOutput(maxLines, maxChars int) string {
	return clipOutput(StripANSI(ev.responseText()), maxLines, maxChars)
}

// GetScrubbedOutput is GetOutput redacted for role by ScrubForRole —
// credentials for every role, PII as well for a PII-sensitive one. The scrub
// runs on the whole ANSI-stripped response, before either limit, because each
// limit can split a secret from what identifies it: the line tail can drop a
// label whose value sits on a kept line (`password=`, newline,
// `SuperSecret123` — the generic pattern spans the newline), and the maxChars
// clip can cut a key into a prefix too short to match. The PIIScrubNotice
// banner goes on after both limits so neither can drop it, and counts every
// redaction in the response, kept lines or not. Output with nothing to redact
// is byte-identical to GetOutput's.
func (ev *ToolEvent) GetScrubbedOutput(role string, maxLines, maxChars int) string {
	scrubbed, n := ScrubForRole(role, ev.responseText())
	out := clipOutput(scrubbed, maxLines, maxChars)
	if n > 0 {
		out = PIIScrubNotice(n) + out
	}
	return out
}

// clipOutput keeps text's last maxLines lines, then the last maxChars bytes of
// those ("..." marking the cut, never inside a rune), and abbreviates HOME to
// ~. Both cuts keep the end, where a command prints its verdict: keeping the
// first maxChars of the tail cut ./test.sh's closing summary — the one place a
// failing test is named — whenever long output lines preceded it (MUX-215).
func clipOutput(text string, maxLines, maxChars int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxChars {
		cut := len(out) - (maxChars - 3)
		for cut < len(out) && !utf8.RuneStart(out[cut]) {
			cut++
		}
		out = "..." + out[cut:]
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = strings.ReplaceAll(out, home, "~")
	}
	return out
}

// responseText extracts the text content from tool_response or tool_result —
// or, for a Claude PostToolUseFailure event, which carries neither, from error.
func (ev *ToolEvent) responseText() string {
	if ev.HookEventName == claudeFailureEvent {
		return ev.errorText()
	}
	for _, raw := range []json.RawMessage{ev.ToolResponse, ev.ToolResult} {
		if len(raw) == 0 {
			continue
		}
		// Try as string
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
		// Try as object with stdout/content/output
		var obj map[string]interface{}
		if json.Unmarshal(raw, &obj) == nil {
			for _, key := range []string{"stdout", "content", "output"} {
				if v, ok := obj[key].(string); ok && v != "" {
					return v
				}
			}
		}
	}
	return ""
}

// HookOutcome returns "success", "failure", or "unknown" based on the exit code.
// An absent exit code is "unknown", never "success" — a command that reported
// no status is not a command that reported success.
func HookOutcome(exitCode string) string {
	switch {
	case exitCode == "":
		return OutcomeUnknown
	case exitCode == "0":
		return OutcomeSuccess
	default:
		return OutcomeFailure
	}
}

// CommandType represents the classification of a bash command.
//
// CmdTestPrecheck is a test-stage gate such as `go vet`: failing it fails the
// stage, passing it proves nothing about the suite, so only its failure is
// evidence (ChainEvent). CmdBuildPrecheck is the build stage's counterpart,
// such as `xcodegen generate`, which writes the project `xcodebuild` then
// compiles.
type CommandType int

const (
	CmdUnknown CommandType = iota
	CmdBuild
	CmdBuildPrecheck
	CmdTest
	CmdTestPrecheck
	CmdDeploy
	CmdDeployApply
	CmdGit
	CmdBus
)

// DefaultBuildPatterns are the default patterns for detecting build commands.
//
// `./build-*.sh` names per-target build scripts such as tibo's
// scripts/build-ios.sh (MUX-207); like every pattern carrying a path, it also
// matches the script by basename under another directory (matchPatterns).
// `xcodebuild` is classified by its action, not by pattern (xcodebuildAction).
var DefaultBuildPatterns = []string{
	"./build.sh", "pnpm*build", "go*build", "make", "cargo*build", "cdk*synth", "tsc",
	"swift build", "./build-*.sh",
}

// DefaultBuildPrecheckPatterns name the build-stage steps whose success is not
// the build's verdict: `xcodegen generate` only writes the .xcodeproj the
// build compiles, so its passing must not fire build→test before `xcodebuild`
// has run — the go vet hazard of DefaultTestPrecheckPatterns, one stage up.
var DefaultBuildPrecheckPatterns = []string{"xcodegen generate"}

// DefaultTestPatterns are the default patterns for detecting test commands.
//
// `make test` is listed because a test agent chooses its own command: on
// 2026-10-05 a Codex test agent ran `make test` green, no verdict was recorded,
// and the graph's test node held for a human approval it never needed. The
// npm and yarn forms are spelled out for the same reason — agents/test-runner.md
// names them — and not globbed: `npm*test` would also classify
// `npm install @testing-library/react` as a suite run.
var DefaultTestPatterns = []string{
	"./test.sh", "jest", "pnpm*test", "pytest", "go*test", "cargo*test", "vitest", "make test",
	"npm test", "npm run test", "yarn test", "yarn run test", "swift test",
}

// DefaultTestPrecheckPatterns name the test-stage gates whose success is not
// the suite's verdict. `./test.sh` runs vet and the suite as one call whose
// exit code is the verdict; `go vet` run as its own call used to sit in
// DefaultTestPatterns, so on 2026-09-09 each passing vet fired test→review
// before the suite had started and the suite's own success was then dropped
// by the Reviewing guard in the chain.
var DefaultTestPrecheckPatterns = []string{"go*vet"}

// DefaultDeployPatterns are the default patterns for detecting deploy commands.
var DefaultDeployPatterns = []string{
	"cdk*diff", "cdk*deploy", "cdk*destroy", "cdk*synth*--all",
	"terraform*plan", "terraform*apply", "terraform*destroy",
	"pulumi*up", "pulumi*destroy", "pulumi*preview",
	"sam*deploy", "sam*package",
	"cloudformation*deploy", "cloudformation*create-stack", "cloudformation*update-stack",
}

// DefaultDeployApplyPatterns are the patterns for deploy commands that trigger verify chains.
var DefaultDeployApplyPatterns = []string{
	"cdk*deploy", "cdk*destroy",
	"terraform*apply", "terraform*destroy",
	"pulumi*up", "pulumi*destroy",
	"sam*deploy",
	"cloudformation*deploy", "cloudformation*create-stack", "cloudformation*update-stack",
}

// DefaultGitPatterns are the default patterns for detecting git commands.
// Branch-changing commands are here so a checkout leaves an observable row:
// without one, a graph `checkout`/`pr-checkout` node has no evidence it could
// ever be attributed by and holds forever (70-pr-local-review's prepare and
// restore nodes). They are mutations like the rest — this list stays
// mutating-only, so a read-only `git status`/`git log` still writes nothing.
var DefaultGitPatterns = []string{
	"git*commit", "git*push", "git*merge", "git*rebase", "git*tag", "git*cherry-pick",
	"git*checkout", "git*switch",
	"gh*pr*create", "gh*pr*merge", "gh*pr*close", "gh*pr*checkout", "gh*release*create",
}

// ClassifyCommand detects the type of a bash command.
// Returns the most specific match (deploy-apply > deploy, etc). The test
// patterns are consulted before the precheck ones, so a command a user lists
// in MUXCODE_TEST_PATTERNS is a full test run even if it is also a precheck.
// A command matching both a build and a test pattern takes the longer
// pattern, ties to build: `make test` is a test run although bare `make` is a
// build pattern, while `go build -o x-test` stays a build. A SwiftPM query
// (swiftPMQuery) is unclassified whatever the patterns say.
func ClassifyCommand(command string) CommandType {
	// Skip bus commands
	if strings.HasPrefix(command, "muxcode") || strings.HasPrefix(command, "agent-bus") {
		return CmdBus
	}

	// Strip cd prefix and env vars to get the first real command
	firstCmd := stripCommandPrefix(command)
	if swiftPMQuery(firstCmd) {
		return CmdUnknown
	}

	patterns := loadPatterns()

	build, test := longestMatch(firstCmd, patterns.build), longestMatch(firstCmd, patterns.test)
	if build > 0 && build >= test {
		return CmdBuild
	}
	if test > 0 {
		return CmdTest
	}
	if action := xcodebuildAction(firstCmd); action != CmdUnknown {
		return action
	}
	if matchPatterns(firstCmd, patterns.buildPrecheck, true) {
		return CmdBuildPrecheck
	}
	if matchPatterns(firstCmd, patterns.testPrecheck, true) {
		return CmdTestPrecheck
	}
	if matchPatterns(firstCmd, patterns.deploy, true) {
		if matchPatterns(firstCmd, patterns.deployApply, true) {
			return CmdDeployApply
		}
		return CmdDeploy
	}
	if matchPatterns(firstCmd, patterns.git, false) {
		return CmdGit
	}
	return CmdUnknown
}

// commandPatterns holds all loaded command patterns.
type commandPatterns struct {
	build         []string
	buildPrecheck []string
	test          []string
	testPrecheck  []string
	deploy        []string
	deployApply   []string
	git           []string
}

// loadPatterns loads command patterns from env vars or defaults.
func loadPatterns() commandPatterns {
	return commandPatterns{
		build:         envOrDefault("MUXCODE_BUILD_PATTERNS", DefaultBuildPatterns),
		buildPrecheck: envOrDefault("MUXCODE_BUILD_PRECHECK_PATTERNS", DefaultBuildPrecheckPatterns),
		test:          envOrDefault("MUXCODE_TEST_PATTERNS", DefaultTestPatterns),
		testPrecheck:  envOrDefault("MUXCODE_TEST_PRECHECK_PATTERNS", DefaultTestPrecheckPatterns),
		deploy:        envOrDefault("MUXCODE_DEPLOY_PATTERNS", DefaultDeployPatterns),
		deployApply:   envOrDefault("MUXCODE_DEPLOY_APPLY_PATTERNS", DefaultDeployApplyPatterns),
		git:           envOrDefault("MUXCODE_GIT_PATTERNS", DefaultGitPatterns),
	}
}

// xcodebuildActions maps xcodebuild's action words to the stage each reports.
// clean, docbuild, installsrc and the -list/-show* modes report neither.
var xcodebuildActions = map[string]CommandType{
	"build":                 CmdBuild,
	"build-for-testing":     CmdBuild,
	"archive":               CmdBuild,
	"test":                  CmdTest,
	"test-without-building": CmdTest,
}

// xcodebuildSwitches are the xcodebuild options that take no operand (from
// `xcodebuild -help`, Xcode 27). Every other `-option` consumes the next word.
var xcodebuildSwitches = map[string]bool{
	"-verbose": true, "-quiet": true, "-json": true, "-alltargets": true,
	"-parallelizeTargets": true, "-hideShellScriptEnvironment": true,
	"-allowProvisioningUpdates": true, "-allowProvisioningDeviceRegistration": true,
	"-skipUnavailableActions": true, "-disableAutomaticPackageResolution": true,
	"-onlyUsePackageVersionsFromResolvedFile": true, "-skipPackageUpdates": true,
	"-disablePackageRepositoryCache": true, "-skipPackagePluginValidation": true,
	"-skipMacroValidation": true, "-skipPackageSignatureValidation": true,
	"-showBuildTimingSummary": true, "-retry-tests-on-failure": true,
	"-run-tests-until-failure": true,
}

// xcodebuildModes are the options that turn a call into something other than
// running its actions — listing, showing settings, exporting, resolving
// packages — so the call neither builds nor tests whatever action it names.
var xcodebuildModes = map[string]bool{
	"-usage": true, "-help": true, "-license": true, "-version": true, "-list": true,
	"-showsdks": true, "-showdestinations": true, "-showTestPlans": true,
	"-showBuildSettings": true, "-showBuildSettingsForIndex": true,
	"-checkFirstLaunchStatus": true, "-runFirstLaunch": true,
	"-downloadAllPlatforms": true, "-downloadPlatform": true, "-importPlatform": true,
	"-prepareDeviceSupport": true, "-downloadComponent": true, "-importComponent": true,
	"-deleteComponent": true, "-showComponent": true, "-convert-project": true,
	"-find-executable": true, "-find-library": true, "-exportArchive": true,
	"-exportNotarizedApp": true, "-exportLocalizations": true, "-importLocalizations": true,
	"-enumerate-tests": true, "-resolvePackageDependencies": true, "-create-xcframework": true,
}

// xcodebuildAction classifies an `xcodebuild` (or `xcrun xcodebuild`) call by
// the action words among its arguments: CmdTest when any is a test action,
// CmdBuild when any is a build action, CmdUnknown otherwise — including no
// action at all, xcodebuild's implicit build, and any mode option. A glob
// cannot do this: an action is a bare word anywhere in the call, and operands
// such as `-derivedDataPath build/DerivedData` or `-archivePath test` spell
// the same words.
//
// Arguments come from commandArgs, so a quoted operand (`-scheme "My test App"`)
// stays one argument and a redirection is no argument at all — a mode option
// after one (`xcodebuild test > log -showBuildSettings`) still decides the
// call. An option consumes the next argument unless it is a known switch or
// carries its value inline (`-only-testing:X`, `-key=YES`), so the
// unrecognized case errs toward losing an action — no row — never toward
// inventing a test run from an operand, which would record test success for
// a call that only compiled.
func xcodebuildAction(cmd string) CommandType {
	words := commandArgs(cmd)
	if len(words) == 0 || path.Base(words[0]) != "xcodebuild" {
		return CmdUnknown
	}
	found := CmdUnknown
	for i := 1; i < len(words); i++ {
		w := words[i]
		switch {
		case xcodebuildModes[w]:
			return CmdUnknown
		case strings.HasPrefix(w, "-"):
			if !xcodebuildSwitches[w] && !strings.ContainsAny(w, "=:") {
				i++
			}
		case xcodebuildActions[w] == CmdTest:
			found = CmdTest
		case xcodebuildActions[w] == CmdBuild && found == CmdUnknown:
			found = CmdBuild
		}
	}
	return found
}

// isShellOperatorWord reports a shellWords word that is a redirection
// operator (`>`, `2>&`, `<`) rather than an argument. shellWords splits every
// operator from its target, so the next word is always that target.
func isShellOperatorWord(w string) bool {
	return strings.ContainsAny(w, "&<>") && strings.Trim(w, "0123456789|&<>") == ""
}

// commandArgs returns the words cmd's first statement passes to its
// executable, as the shell would: redirection operators and their targets
// dropped, outer quotes removed, and a leading `xcrun` skipped so the tool it
// runs comes first. xcodebuildAction, swiftPMQuery and through it the run
// chain's swiftpm_query condition all read a call through it, so `'list'` and
// `> log list` mean `list` to each of them (review, 2026-11-02).
func commandArgs(cmd string) []string {
	stmts, _ := parseShellStatements(cmd)
	if len(stmts) == 0 {
		return nil
	}
	words := shellWords(stmts[0])
	var args []string
	for i := 0; i < len(words); i++ {
		if isShellOperatorWord(words[i]) {
			i++
			continue
		}
		args = append(args, unquote(words[i]))
	}
	if len(args) > 0 && args[0] == "xcrun" {
		args = args[1:]
	}
	return args
}

// swiftPMQueryArgs are, per `swift` subcommand, the arguments that make the
// call print something — a test list, a path, help — instead of building or
// testing. `list` is a subcommand (`swift test list`), so it counts only as
// the first argument; an option's operand may spell it (`--filter list`).
var swiftPMQueryArgs = map[string]map[string]bool{
	"build": {
		"--show-bin-path": true, "--print-manifest-job-graph": true, "--print-pif-manifest-graph": true,
		"--help": true, "-h": true, "--version": true,
	},
	"test": {
		"--list-tests": true, "-l": true, "--show-codecov-path": true, "--show-code-coverage-path": true,
		"--show-coverage-path": true, "--help": true, "-h": true, "--version": true,
	},
}

// swiftPMQuery reports a `swift build` or `swift test` call (bare or through
// xcrun) that only queries SwiftPM. Such a call matches the build and test
// patterns, and its success would be recorded as a passing build or suite
// that never ran (review, 2026-11-02). It reads the call through commandArgs,
// and the run chain's swiftpm_query condition is this same predicate.
func swiftPMQuery(cmd string) bool {
	args := commandArgs(cmd)
	if len(args) < 2 || path.Base(args[0]) != "swift" {
		return false
	}
	queries := swiftPMQueryArgs[args[1]]
	if queries == nil {
		return false
	}
	if args[1] == "test" && len(args) > 2 && args[2] == "list" {
		return true
	}
	for _, a := range args[2:] {
		if queries[a] {
			return true
		}
	}
	return false
}

// envOrDefault returns patterns from a pipe-delimited env var, or defaults.
func envOrDefault(envVar string, defaults []string) []string {
	if v := os.Getenv(envVar); v != "" {
		return strings.Split(v, "|")
	}
	return defaults
}

// stripCommandPrefix strips cd prefixes and env var assignments from a command.
func stripCommandPrefix(cmd string) string {
	// Strip cd prefix (e.g. "cd /foo && actual-cmd")
	if idx := strings.Index(cmd, "&&"); idx >= 0 {
		prefix := strings.TrimSpace(cmd[:idx])
		if strings.HasPrefix(prefix, "cd ") {
			cmd = strings.TrimSpace(cmd[idx+2:])
		}
	}
	// Strip env var assignments (e.g. "FOO=bar actual-cmd")
	for {
		trimmed := strings.TrimSpace(cmd)
		if len(trimmed) == 0 {
			break
		}
		eqIdx := strings.Index(trimmed, "=")
		spIdx := strings.Index(trimmed, " ")
		if eqIdx > 0 && (spIdx < 0 || eqIdx < spIdx) {
			key := trimmed[:eqIdx]
			if isEnvVarName(key) && spIdx > 0 {
				cmd = strings.TrimSpace(trimmed[spIdx+1:])
				continue
			}
		}
		break
	}
	return cmd
}

// isEnvVarName returns true if s looks like an env var name (letters, digits, _).
// Accepts both uppercase (FOO_BAR) and camelCase (envName) for CDK compatibility.
func isEnvVarName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// matchPatterns checks if a command matches any of the glob-style patterns.
// If withWrappers is true, also matches bash/sh/npx wrapper prefixes and the
// pnpm exec/dlx forms, whose nested runner is matched as the executable
// rather than as a substring of the arguments (see MUX-148 Defect 4).
// Uses globMatch from tools.go for pattern matching.
//
// A pattern's literal head — the text before its first `*` — must end at an
// executable boundary in the command, not inside a word: `go*test` names
// `go test ./...`, never `gofmt -l x_test.go`. On 2026-09-09 that gofmt was
// classified as a passing test run, which fired the test→review chain and a
// review of a tree whose suite had not run. The boundary is a character
// check rather than a token comparison so a multiword literal override such
// as `go test` and an adjacent operator such as `./build.sh>log` both still
// match.
//
// When the command is a nested runner (`pnpm exec …`, `npx …`), what it runs
// decides, and that decision is final. Falling through to the pattern loop let
// the outer `pnpm*test` glob match the wrapper itself, so `pnpm exec eslint
// test.config.js` classified as a test run and fired the test→review chain off
// a lint (PR #86 review, 2026-09-18).
// longestMatch returns the length of the longest pattern matching cmd (with
// wrappers), or 0 when none does.
func longestMatch(cmd string, patterns []string) int {
	best := 0
	for _, p := range patterns {
		if len(p) > best && matchPatterns(cmd, []string{p}, true) {
			best = len(p)
		}
	}
	return best
}

func matchPatterns(cmd string, patterns []string, withWrappers bool) bool {
	// A nested runner's verdict is final — see the doc comment.
	if withWrappers {
		if nested, ok := nestedRunnerCommand(cmd); ok {
			return matchPatterns(nested, patterns, false)
		}
	}
	for _, pat := range patterns {
		if headAtBoundary(cmd, patternHead(pat)) && globMatch(pat+"*", cmd) {
			return true
		}
		if withWrappers {
			base := pat
			if idx := strings.LastIndex(pat, "/"); idx >= 0 {
				base = pat[idx+1:]
			}
			for _, w := range []string{"bash", "sh", "npx"} {
				if headAtBoundary(cmd, w) && globMatch(w+"*"+base+"*", cmd) {
					return true
				}
			}
			if scriptPathMatches(cmd, base) {
				return true
			}
		}
	}
	return false
}

// scriptPathMatches reports whether cmd executes a path — a first token
// containing `/` — whose basename matches base, a pattern's last path element.
// It gives a bare `scripts/test.sh` the verdict `bash scripts/test.sh` already
// had: tibo's CONTRIBUTING documents the bare form, and it classified as
// nothing (MUX-207). A multiword base never names one executable. The first
// word comes from shellWords, so an attached redirection
// (`scripts/test.sh>/tmp/log`) is not read as part of the path.
func scriptPathMatches(cmd, base string) bool {
	if strings.ContainsAny(base, " \t") {
		return false
	}
	words := shellWords(cmd)
	if len(words) == 0 {
		return false
	}
	exe := words[0]
	return strings.Contains(exe, "/") && globMatch(base, path.Base(exe))
}

// runnerPrefixes are wrapper forms whose nested argument is the command
// actually executed. Bare `pnpm` is deliberately absent: `pnpm add jest`
// installs Jest and `pnpm exec eslint jest.config.js` lints a config file —
// matching a runner name anywhere in the arguments would classify both as
// test runs and let a successful install overwrite a real suite failure.
var runnerPrefixes = []string{"pnpm exec ", "pnpm dlx "}

// nestedRunnerCommand returns the command a runner prefix wraps, so callers
// match the nested executable at its own boundary instead of searching the
// argument text for a runner's name.
func nestedRunnerCommand(cmd string) (string, bool) {
	for _, p := range runnerPrefixes {
		if strings.HasPrefix(cmd, p) {
			nested := strings.TrimLeft(cmd[len(p):], " \t")
			return nested, nested != ""
		}
	}
	return "", false
}

// patternHead is the literal text before a pattern's first `*` — empty for
// a pattern that starts with one.
func patternHead(pat string) string {
	if i := strings.Index(pat, "*"); i >= 0 {
		return pat[:i]
	}
	return pat
}

// headAtBoundary reports whether cmd starts with head and the head ends at
// an executable boundary: end of string, whitespace, or a shell operator.
func headAtBoundary(cmd, head string) bool {
	if head == "" {
		return true
	}
	if !strings.HasPrefix(cmd, head) {
		return false
	}
	if len(cmd) == len(head) {
		return true
	}
	return strings.IndexByte(" \t\n><|;&()", cmd[len(head)]) >= 0
}

// errorPatterns matches error-relevant lines in command output.
var errorPatterns = regexp.MustCompile(
	`(?i)(error[:\[ (]|ERR!|failed|fatal|cannot |unable to |not found|no such|undefined|unresolved|exception|panic|FAIL[: ]|segfault|permission denied|syntax error|type.?error|reference.?error|assert|expect)`,
)

// ExtractErrors extracts error-relevant lines from output.
// Returns at most maxLines lines, truncated to maxChars.
func ExtractErrors(output string, maxLines, maxChars int) string {
	if output == "" {
		return ""
	}
	var matches []string
	for _, line := range strings.Split(output, "\n") {
		if errorPatterns.MatchString(line) && !strings.HasPrefix(line, "Exit code:") {
			matches = append(matches, line)
			if len(matches) >= maxLines {
				break
			}
		}
	}
	result := strings.Join(matches, "\n")
	if len(result) > maxChars {
		result = result[:maxChars-3] + "..."
	}
	return result
}

// ExtractGitSummary extracts a short summary from git command output.
func ExtractGitSummary(firstCmd, output string) string {
	switch {
	case strings.Contains(firstCmd, "commit"):
		re := regexp.MustCompile(`\[[^ ]+ [a-f0-9]+\] .+`)
		if m := re.FindString(output); m != "" {
			return m
		}
		re = regexp.MustCompile(`[a-f0-9]{7,}`)
		if m := re.FindString(output); m != "" {
			return m
		}
	case strings.Contains(firstCmd, "push"):
		re := regexp.MustCompile(`[a-z]+/[^ ]+\.\.[a-f0-9]+`)
		if m := re.FindString(output); m != "" {
			return m
		}
		return "push"
	case strings.Contains(firstCmd, "pr") && strings.Contains(firstCmd, "create"):
		re := regexp.MustCompile(`https://github\.com/[^ ]+/pull/[0-9]+`)
		if m := re.FindString(output); m != "" {
			return m
		}
		return "pr create"
	case strings.Contains(firstCmd, "pr") && strings.Contains(firstCmd, "merge"):
		return "pr merge"
	case strings.Contains(firstCmd, "pr") && strings.Contains(firstCmd, "close"):
		return "pr close"
	case strings.Contains(firstCmd, "release") && strings.Contains(firstCmd, "create"):
		return "release create"
	}
	return ""
}

// ExtractBuildChanges captures a short change summary from git.
func ExtractBuildChanges() string {
	if err := exec.Command("git", "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		return ""
	}

	var files []string
	out, err := exec.Command("git", "diff", "--name-only", "HEAD").Output()
	if err == nil {
		files = nonEmptyLines(string(out))
	}
	if len(files) == 0 {
		out, err = exec.Command("git", "diff", "--name-only", "--cached", "HEAD").Output()
		if err == nil {
			files = nonEmptyLines(string(out))
		}
	}
	if len(files) == 0 {
		return ""
	}

	count := len(files)
	maxShow := 3
	if maxShow > count {
		maxShow = count
	}
	var names []string
	for _, f := range files[:maxShow] {
		names = append(names, filepath.Base(f))
	}
	result := fmt.Sprintf("%d files: %s", count, strings.Join(names, ", "))
	if count > 3 {
		result += fmt.Sprintf(", +%d more", count-3)
	}
	return result
}

// nonEmptyLines splits a string into non-empty trimmed lines.
func nonEmptyLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// HookHistoryEntry represents a JSONL history entry written by the bash hook.
// Extends the base HistoryEntry from guard.go with additional hook-specific fields.
//
// Actor is BusActorVerified at write time and proves person versus agent,
// nothing more: a hook and the agent's own Bash shell share one runtime
// ancestor, so it never tells an observed row from a forged one (MUX-185 D4).
// ToolUseID and TranscriptPath are copied from the hook payload where it
// supplies them (Claude, hook-road Codex) and name the provider transcript
// record a reader corroborates a hook row against; an agy row names its
// record by TranscriptPath and StepIdx instead (ToolEvent.historyWitness).
type HookHistoryEntry struct {
	TS          int64  `json:"ts"`
	Command     string `json:"command"`
	Description string `json:"description,omitempty"`
	ExitCode    string `json:"exit_code"`
	Outcome     string `json:"outcome"`
	Output      string `json:"output,omitempty"`
	Errors      string `json:"errors,omitempty"`
	Changes     string `json:"changes,omitempty"`
	Summary     string `json:"summary,omitempty"`
	// Action carries the bus action for synthesized entries. It exists so those
	// entries can identify themselves without borrowing Command, which is
	// reserved for shell commands that actually ran.
	Action string `json:"action,omitempty"`
	// Source is the entry's provenance — empty for the authoritative hook /
	// self-logged path, SourceBusResponse for entries synthesized from a bus
	// response payload. See history_provenance.go.
	Source string `json:"source,omitempty"`
	// Actor: person versus agent only — see the type doc.
	Actor string `json:"actor,omitempty"`
	// The transcript witness — see the type doc.
	ToolUseID      string `json:"tool_use_id,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	StepIdx        *int   `json:"step_idx,omitempty"`
}

// WriteHookHistory appends a history entry to a JSONL file with file-level locking
// and rotation to keep the last maxEntries entries.
//
// An entry arriving with no Source is stamped SourceHook: this function is the
// runtime-observed road, and its callers that are NOT observations — the
// synthesized bus-response rows, and `muxcode log`'s self-reports — say so
// explicitly. Stamping here rather than at each construction site keeps the
// five hook call sites from drifting apart, and makes "went through
// WriteHookHistory without declaring itself" mean exactly one thing.
func WriteHookHistory(path string, entry HookHistoryEntry, maxEntries int) error {
	if entry.Source == "" {
		entry.Source = SourceHook
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}

	// File-level locking (non-blocking, best-effort)
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)

	_, writeErr := f.Write(append(data, '\n'))
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()

	if writeErr != nil {
		return writeErr
	}

	rotateHookHistory(path, maxEntries)
	return nil
}

// rotateHookHistory truncates a JSONL file to keep only the last maxEntries lines.
func rotateHookHistory(path string, maxEntries int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}

	var lines [][]byte
	start := 0
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			if i > start {
				lines = append(lines, data[start:i])
			}
			start = i + 1
		}
	}
	if start < len(data) && len(data[start:]) > 0 {
		lines = append(lines, data[start:])
	}

	if len(lines) <= maxEntries {
		return
	}

	keep := lines[len(lines)-maxEntries:]
	var out []byte
	for _, line := range keep {
		out = append(out, line...)
		out = append(out, '\n')
	}
	_ = os.WriteFile(path, out, 0644)
}

// HookBashResult holds the result of processing a bash tool event. Chain is
// the event chain the call feeds, "" when the call is not evidence — see
// ChainEvent; hookBash fires exactly that chain.
type HookBashResult struct {
	CommandType CommandType
	Logged      bool
	Chain       string
}

// ChainEvent names the chain a classified call feeds — "build", "test",
// "deploy", or "run"/"watch" for an unclassified call in those roles — and ""
// when the call is not evidence of any stage's outcome: a bus command, a git
// or deploy-diff call, or a passing precheck. That last gap is the point of
// the precheck classes: `go vet` failing is the test stage failing, `go vet`
// passing says nothing about a suite that has not run, so it writes no row and
// fires no chain, and the suite's own row is the verdict. `xcodegen generate`
// stands in the same place before `xcodebuild`.
func ChainEvent(role string, cmdType CommandType, outcome string) string {
	if precheckPassed(cmdType, outcome) {
		return ""
	}
	switch cmdType {
	case CmdBuild, CmdBuildPrecheck:
		return "build"
	case CmdTest, CmdTestPrecheck:
		return "test"
	case CmdDeployApply:
		return "deploy"
	case CmdUnknown:
		switch role {
		case "run", "runner":
			return "run"
		case "watch":
			return "watch"
		}
	}
	return ""
}

// StageForRole files a test precheck the build agent runs as a build
// precheck. ClassifyCommand reads the command alone, so the build agent's lint
// `go vet` was a test precheck: a failure wrote a test-history row, moved the
// workflow to testing and test-failed mid-build, and sent edit "Tests FAILED …
// check test window" for a run that tested nothing — ten times on 2026-11-13,
// each about a root that is not a Go module (MUX-214). As a build precheck it
// keeps the precheck rule (a pass writes nothing and fires nothing) and fails
// on the build chain, naming the build window. Every other role keeps the
// command's own classification. The stage follows the base role, so a spawned
// build worker (AGENT_ROLE=spawn-<id>, SpawnBaseRole build) is the build agent
// here too.
func StageForRole(session, role string, t CommandType) CommandType {
	if t == CmdTestPrecheck && WindowForRole(SpawnBaseRole(session, role)) == "build" {
		return CmdBuildPrecheck
	}
	return t
}

// precheckPassed reports the classified calls that are not evidence: a build
// or test precheck that succeeded. See ChainEvent.
func precheckPassed(cmdType CommandType, outcome string) bool {
	return (cmdType == CmdBuildPrecheck || cmdType == CmdTestPrecheck) && outcome == OutcomeSuccess
}

// ProcessBashHook processes a PostToolUse or PostToolUseFailure Bash event
// (GetExitCode and GetScrubbedOutput read either shape): classifies the command,
// transitions the workflow and writes the history row. Chain firing is the
// caller's (cmd/hook.go) — it reads result.Chain.
//
// Output is captured through GetScrubbedOutput, redacted for role by
// ScrubForRole — the bus road's counterpart of the harness executor's
// IsPIISensitiveRole gate (loop.go). It protects the history row and the
// errors extracted from it, not the conversation: PostToolUse fires after the
// agent has already been shown the raw output (MUX-179).
//
// A call that had not finished when its hook fired (backgroundLaunch) is not
// evidence of an outcome: it still transitions the workflow, since the work is
// under way, but writes no row and names no chain, and an edge it would have
// fed is logged as chain-withheld (MUX-176).
func ProcessBashHook(session, role string, ev *ToolEvent) HookBashResult {
	command := ev.ToolInput.Command
	if command == "" {
		return HookBashResult{}
	}

	cmdType := StageForRole(session, role, ClassifyCommand(command))
	if cmdType == CmdBus {
		return HookBashResult{}
	}

	exitCode := ev.GetExitCode()
	outcome := HookOutcome(exitCode)
	firstCmd := stripCommandPrefix(command)
	ts := time.Now().Unix()
	maxHistory := 100

	// Use larger capture limits for deploy commands (long output)
	maxLines, maxChars := 15, 1000
	switch cmdType {
	case CmdDeploy, CmdDeployApply:
		maxLines, maxChars = 50, 4000
	}
	output := ev.GetScrubbedOutput(role, maxLines, maxChars)

	result := HookBashResult{CommandType: cmdType, Chain: ChainEvent(role, cmdType, outcome)}

	// Workflow: transition on command detection
	switch cmdType {
	case CmdBuild, CmdBuildPrecheck:
		TransitionWorkflow(session, StateBuilding, "hook:bash:build")
	case CmdTest, CmdTestPrecheck:
		TransitionWorkflow(session, StateTesting, "hook:bash:test")
	case CmdDeployApply:
		TransitionWorkflow(session, StateDeploying, "hook:bash:deploy")
	}

	if taskID, unfinished := ev.backgroundLaunch(); unfinished {
		logChainWithheld(session, role, command, taskID, result.Chain)
		return HookBashResult{CommandType: cmdType}
	}

	if precheckPassed(cmdType, outcome) {
		return result
	}

	observed := func() HookHistoryEntry {
		toolUseID, transcript, step := ev.historyWitness()
		return HookHistoryEntry{
			TS:             ts,
			Command:        command,
			Description:    ev.ToolInput.Description,
			ExitCode:       exitCode,
			Outcome:        outcome,
			Output:         output,
			Actor:          BusActorVerified(),
			ToolUseID:      toolUseID,
			TranscriptPath: transcript,
			StepIdx:        step,
		}
	}

	switch cmdType {
	case CmdBuild, CmdBuildPrecheck:
		entry := observed()
		entry.Errors = ExtractErrors(output, 20, 1000)
		entry.Changes = ExtractBuildChanges()
		_ = WriteHookHistory(filepath.Join(BusDir(session), "build-history.jsonl"), entry, maxHistory)
		result.Logged = true

	case CmdTest, CmdTestPrecheck:
		entry := observed()
		entry.Errors = ExtractErrors(output, 20, 1000)
		_ = WriteHookHistory(filepath.Join(BusDir(session), "test-history.jsonl"), entry, maxHistory)
		result.Logged = true

	case CmdDeploy, CmdDeployApply:
		entry := observed()
		entry.Errors = ExtractErrors(output, 20, 2000)
		_ = WriteHookHistory(filepath.Join(BusDir(session), "deploy-history.jsonl"), entry, maxHistory)
		result.Logged = true

	case CmdGit:
		entry := observed()
		entry.Summary = ExtractGitSummary(firstCmd, output)
		_ = WriteHookHistory(filepath.Join(BusDir(session), "commit-history.jsonl"), entry, maxHistory)
		result.Logged = true

	case CmdUnknown:
		if role == "run" || role == "runner" || role == "watch" {
			_ = WriteHookHistory(filepath.Join(BusDir(session), role+"-history.jsonl"), observed(), maxHistory)
			result.Logged = true
		}
	}

	return result
}

// logChainWithheld records that chain did not fire for an unfinished call, so
// a chain that stayed silent is visible rather than indistinguishable from one
// that never applied. A call feeding no chain logs nothing. The command is
// scrubbed for role and clipped: the lifecycle log is persistent, and no other
// scrub road reaches it.
func logChainWithheld(session, role, command, taskID, chain string) {
	if chain == "" {
		return
	}
	if taskID == "" {
		taskID = "unknown"
	}
	cmd, _ := ScrubForRole(role, command)
	LogLifecycle(session, "info", "hook", "chain-withheld",
		fmt.Sprintf("%s chain not fired for %s — the call had not finished when its hook fired (background task %s): %s",
			chain, role, taskID, truncateAtRune(cmd, 160)))
}

// GuardDecision represents the result of an edit guard check.
type GuardDecision struct {
	Blocked bool   `json:"blocked"`
	Reason  string `json:"reason,omitempty"`
	// Path is set by the never-author guard (CheckSourceWriteGuard,
	// CheckSourceShellWriteGuard): the write it refused, for role-write-refused.
	Path string `json:"path,omitempty"`
}

// guardRule maps a command pattern to a block reason. A command matching one
// of except is carved out of the rule and falls through to later rules.
type guardRule struct {
	prefixes []string
	except   []string
	reason   string
}

// editGuardRules defines all prohibited commands for the edit window.
var editGuardRules = []guardRule{
	{
		prefixes: []string{"gh pr view", "gh pr checks", "gh pr diff", "gh pr status", "gh pr list", "gh api repos/"},
		reason:   `BLOCKED: PR read commands are prohibited in the edit window. Delegate to the commit agent. Run this command: muxcode send commit pr-read "Read the PR on the current branch and report review feedback, CI failures, and suggested fixes" --wait`,
	},
	{
		prefixes: []string{"gh pr create", "gh pr merge", "gh pr close", "gh pr reopen", "gh pr edit", "gh release"},
		reason:   `BLOCKED: PR/release mutations are prohibited in the edit window. Delegate to the commit agent. Run: muxcode send commit commit "<describe the PR/release operation>" --wait`,
	},
	{
		prefixes: []string{"gh "},
		reason:   `BLOCKED: gh commands are prohibited in the edit window. Delegate to the commit agent. Run: muxcode send commit commit "<describe the operation>" --wait`,
	},
	{
		prefixes: []string{"git ", "muxcode sync-main"},
		reason:   `BLOCKED: All git commands are prohibited in the edit window. Delegate to the commit agent. Run: muxcode send commit commit "<describe the git operation>" --wait`,
	},
	{
		prefixes: []string{"./build.sh", "pnpm build", "pnpm run build", "npm run build", "go build", "cargo build", "tsc "},
		reason:   `BLOCKED: Build commands are prohibited in the edit window. Delegate to the build agent. Run: muxcode send build build "Run ./build.sh and report results" --wait`,
	},
	{
		prefixes: []string{"make ", "make"},
		reason:   `BLOCKED: Build commands are prohibited in the edit window. Delegate to the build agent. Run: muxcode send build build "Run ./build.sh and report results" --wait`,
	},
	{
		prefixes: []string{
			"./test.sh", "pnpm test", "pnpm run test", "npm test", "npm run test",
			"jest", "npx jest", "npx vitest", "pytest", "python -m pytest",
			"go test", "cargo test",
		},
		reason: `BLOCKED: Test commands are prohibited in the edit window. Delegate to the test agent. Run: muxcode send test test "Run tests and report results" --wait`,
	},
	{
		prefixes: []string{"swift build", "swift test", "xcodebuild", "xcrun xcodebuild"},
		reason:   `BLOCKED: Swift and Xcode builds and tests are prohibited in the edit window. Delegate builds to the build agent and tests to the test agent. Run: muxcode send build build "Run the Swift/Xcode build and report results" --wait (or muxcode send test test "Run the Swift/Xcode tests and report results" --wait)`,
	},
	{
		prefixes: []string{"cdk ", "npx cdk ", "terraform ", "pulumi ", "sam "},
		reason:   `BLOCKED: Deploy commands are prohibited in the edit window. Delegate to the deploy agent. Run: muxcode send deploy deploy "<describe the deploy operation>" --wait`,
	},
	{
		prefixes: []string{"aws logs", "tail -f", "tail -F", "kubectl logs", "docker logs", "docker-compose logs", "stern "},
		reason:   `BLOCKED: Log tailing commands are prohibited in the edit window. Delegate to the watch agent. Run: muxcode send watch watch "<describe what logs to tail>" --wait`,
	},
	{
		prefixes: []string{"aws s3 ", "aws s3api ", "aws lambda ", "aws stepfunctions "},
		reason:   `BLOCKED: AWS commands are prohibited in the edit window. Delegate to the run agent. Run: muxcode send run run "<describe the AWS operation>" --wait`,
	},
	{
		prefixes: []string{"until ", "while true", "while :"},
		reason:   `BLOCKED: Polling loops are prohibited in the edit window. Use --wait for delegation: muxcode send <target> <action> "<message>" --wait`,
	},
}

// planGuardRules defines prohibited commands for the plan window.
// The plan agent has read-only git access — mutations must be delegated.
// Read-only git commands (status, log, diff, show, rev-parse) are allowed.
//
// GitHub issues are the one gh surface plan owns, as it owns Jira: it files,
// edits and deletes the issues that track specs. The carve-out is an explicit
// verb list, so transfer, lock, pin and develop stay blocked, and every other
// gh command (PRs, releases, api) stays with the commit agent. Writes are
// user-initiated only — that rule lives in agents/planner.md, since a guard
// cannot tell who asked.
var planGitHubIssueVerbs = []string{
	"gh issue create", "gh issue edit", "gh issue delete",
	"gh issue close", "gh issue reopen", "gh issue comment",
	"gh issue view", "gh issue list", "gh issue status",
}

// planGitBranchReads are the git branch forms plan may run: graph templates
// ask plan for the current branch and a story's branches. --list and
// --show-current are git branch modes, and git refuses a second mode beside
// one (-d, -m, -c), so none of these forms can also mutate a branch.
var planGitBranchReads = []string{
	"git branch --show-current", "git branch --list",
	"git branch --all --list", "git branch -a --list",
}

var planGuardRules = []guardRule{
	{
		prefixes: []string{
			"git commit", "git push", "git pull", "git rebase",
			"git checkout", "git switch",
			"git branch", "git merge", "git stash", "git tag",
			"git reset", "git clean", "git revert", "git cherry-pick",
			"git am", "git apply", "git mv", "git rm",
			"git add", "muxcode sync-main",
		},
		except: planGitBranchReads,
		reason: `BLOCKED: Git mutations are prohibited in the plan window. Delegate to the commit agent. Run: muxcode send commit commit "<describe the git operation>" --force --wait`,
	},
	{
		prefixes: []string{"gh "},
		except:   planGitHubIssueVerbs,
		reason:   `BLOCKED: GitHub CLI commands other than gh issue create/edit/delete/close/reopen/comment/view/list/status are prohibited in the plan window. Delegate to the commit agent. Run: muxcode send commit commit "<describe the operation>" --force --wait`,
	},
	{
		prefixes: []string{"./build.sh", "pnpm build", "pnpm run build", "npm run build", "go build", "cargo build", "tsc "},
		reason:   `BLOCKED: Build commands are prohibited in the plan window. Delegate to the build agent. Run: muxcode send build build "Run ./build.sh and report results" --wait`,
	},
	{
		prefixes: []string{"make ", "make"},
		reason:   `BLOCKED: Build commands are prohibited in the plan window. Delegate to the build agent. Run: muxcode send build build "Run ./build.sh and report results" --wait`,
	},
	{
		prefixes: []string{
			"./test.sh", "pnpm test", "pnpm run test", "npm test", "npm run test",
			"jest", "npx jest", "npx vitest", "pytest", "python -m pytest",
			"go test", "cargo test",
		},
		reason: `BLOCKED: Test commands are prohibited in the plan window. Delegate to the test agent. Run: muxcode send test test "Run tests and report results" --wait`,
	},
	{
		prefixes: []string{"cdk ", "npx cdk ", "terraform ", "pulumi ", "sam "},
		reason:   `BLOCKED: Deploy commands are prohibited in the plan window. Delegate to the deploy agent. Run: muxcode send deploy deploy "<describe the deploy operation>" --wait`,
	},
	{
		prefixes: []string{"aws logs", "tail -f", "tail -F", "kubectl logs", "docker logs", "docker-compose logs", "stern "},
		reason:   `BLOCKED: Log tailing commands are prohibited in the plan window. Delegate to the watch agent. Run: muxcode send watch watch "<describe what logs to tail>" --wait`,
	},
	{
		prefixes: []string{"aws s3 ", "aws s3api ", "aws lambda ", "aws stepfunctions "},
		reason:   `BLOCKED: AWS commands are prohibited in the plan window. Delegate to the run agent. Run: muxcode send run run "<describe the AWS operation>" --wait`,
	},
	{
		prefixes: []string{"until ", "while true", "while :"},
		reason:   `BLOCKED: Polling loops are prohibited in the plan window. Use --wait for delegation: muxcode send <target> <action> "<message>" --wait`,
	},
}

// guardRulesForRole returns the guard rules for a given role.
// Returns nil if the role has no guard enforcement.
func guardRulesForRole(role string) []guardRule {
	switch role {
	case "edit":
		return editGuardRules
	case "plan":
		return planGuardRules
	default:
		return nil
	}
}

// HasGuardRules returns true if a role has guard enforcement rules.
func HasGuardRules(role string) bool {
	return guardRulesForRole(role) != nil
}

// CheckGuard checks if a command should be blocked for a given role.
// Returns nil if the command is allowed or the role has no guard rules.
func CheckGuard(role, command string) *GuardDecision {
	rules := guardRulesForRole(role)
	if rules == nil {
		return nil
	}
	if d := checkAgainstRules(command, rules); d != nil {
		return d
	}
	// Checked after the delegation rules so a prohibited command still reports
	// which agent owns it rather than the generic file-write reason.
	return CheckBashFileWriteGuard(role, command)
}

// CheckEditGuard checks if a command should be blocked in the edit window.
// Returns nil if the command is allowed.
func CheckEditGuard(command string) *GuardDecision {
	return CheckGuard("edit", command)
}

// GuardDecisionFor is the provider-agnostic core of the PreToolUse guard: one
// rule set, evaluated in the order hookGuard applies it, for every provider on
// the hook road — the provider decides only the dialect the denial is emitted
// in (FormatGuardBlockFor). Returns nil when the call is allowed.
//
// Order matters twice. Atlassian write authority is checked first and for
// EVERY role, because roles with no delegation rules (docs, api, pr-read)
// still inherit `Bash(muxcode *)`; a shell command is then checked against
// the delegation rules before the hook-road evidence rule, so a prohibited
// command names the agent that owns it. A file tool is checked path by path —
// one Claude path, or every path a Codex apply_patch names — so a docs file
// patched second is refused as surely as one patched first. Both roads carry
// the never-author rule for build, test and review (MUX-157): a file-tool path
// through CheckSourceWriteGuard, a shell write through CheckSourceShellWriteGuard.
// A gemini call those rules pass is then held to the role's tool profile
// (CheckGeminiToolProfile) — last, so a refusal a named rule makes keeps its
// reason and its role-write-refused path.
func GuardDecisionFor(role string, ev *ToolEvent) *GuardDecision {
	d := guardRuleDecision(role, ev)
	if d != nil && d.Blocked {
		return d
	}
	if p := CheckGeminiToolProfile(role, ev); p != nil {
		return p
	}
	return d
}

func guardRuleDecision(role string, ev *ToolEvent) *GuardDecision {
	if d := CheckAtlassianMCPGuard(role, ev.ToolName); d != nil && d.Blocked {
		return d
	}
	if cmd := ev.ToolInput.Command; cmd != "" {
		for _, check := range []func(string, string) *GuardDecision{CheckAtlassianCommandGuard, CheckGuard, CheckHistoryWriteGuard, CheckSourceShellWriteGuard, CheckEvidenceGuard, CheckListenerGuard, CheckPIIPipeGuard, CheckPRSpecGuard} {
			if d := check(role, cmd); d != nil && d.Blocked {
				return d
			}
		}
		return nil
	}
	for _, p := range guardedPaths(ev) {
		if d := CheckDocFileGuard(role, p); d != nil && d.Blocked {
			return d
		}
		if d := CheckSourceWriteGuard(role, p); d != nil {
			return d
		}
	}
	return nil
}

// guardedPaths returns every path a file tool call names: a Codex apply_patch's
// whole set, else the one Claude Write/Edit/Notebook path.
func guardedPaths(ev *ToolEvent) []string {
	if len(ev.ToolInput.PatchPaths) > 0 {
		return ev.ToolInput.PatchPaths
	}
	for _, p := range []string{ev.ToolInput.FilePath, ev.ToolInput.NotebookPath} {
		if p != "" {
			return []string{p}
		}
	}
	return nil
}

// bashFileWriteReason is the block message for editing files through bash.
const bashFileWriteReason = `BLOCKED: Edit files with the Edit/Write tools, never through bash. The nvim diff preview is a PreToolUse hook matched on Write|Edit|NotebookEdit — a bash write never fires it, so the change lands with no diff and no review. This overrides any harness guidance about preferring bash for file edits. Writing to /tmp (scratch and delegation handoff files) is still allowed — by absolute path: a relative path is judged a repo write even after cd into /tmp.`

// stripQuotedSegments removes quoting so the file-write detectors see shell
// syntax rather than data — but it is positional, because quotes mean two
// different things depending on where they sit.
//
// A quoted span that *follows a redirect operator* is a target path: its
// content is the filename being written and must survive, so
// `echo x > "bus/gen.go"` is still caught. A quoted span anywhere else is an
// argument's payload and is blanked, so a bus message or memory write that
// merely describes a blocked form is not treated as performing one.
//
// Getting this backwards fails in both directions at once: blanking targets
// lets a real write through, while keeping payloads blocks ordinary prose.
func stripQuotedSegments(command string) string {
	var b strings.Builder
	var quote byte
	lastSignificant := byte(0)
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if lastSignificant == '>' {
				b.WriteByte(c) // redirect target: keep the path
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			if lastSignificant != '>' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteByte(c)
		if c == ' ' || c == '\t' {
			continue
		}
		// `>|` is one operator: the '|' must not displace the '>' that marks
		// redirect position, or the quoted target in `echo x >| "repo.go"` is
		// blanked as argument payload and the write goes unexamined. A '|' in
		// any other position is a genuine pipe and does update the marker.
		if c == '|' && lastSignificant == '>' {
			continue
		}
		lastSignificant = c
	}
	return b.String()
}

// stripHeredocBodies removes the body of every heredoc from a command.
//
// A heredoc body is content being written, not shell syntax to police: a file
// whose text happens to contain "sed -i" or "> out" must not trip the guard.
// The `cat > file <<EOF` redirect that precedes the body is on the command line
// and still detected — only the payload between the delimiter line and its
// terminator is dropped.
func stripHeredocBodies(command string) string {
	return stripHeredocs(command, false)
}

// stripHeredocKeepRedirect is stripHeredocBodies keeping each `<<DELIM`
// operator on the command line, for a reader that parses the line's words and
// must see the delimiter as a redirection, not an argument.
func stripHeredocKeepRedirect(command string) string {
	return stripHeredocs(command, true)
}

func stripHeredocs(command string, keepOp bool) string {
	from := 0
	for {
		rel := strings.Index(command[from:], "<<")
		if rel < 0 {
			return command
		}
		idx := from + rel
		prefix := command[:idx]
		rest := command[idx+2:]
		if keepOp {
			prefix += "<<"
			if strings.HasPrefix(rest, "-") {
				prefix += "-"
			}
		}
		rest = strings.TrimPrefix(rest, "-")
		nl := strings.Index(rest, "\n")
		if nl < 0 {
			// No body present (single-line command); keep what precedes it.
			if keepOp {
				return command
			}
			return command[:idx]
		}
		// Only the FIRST token is the delimiter. Taking the whole line broke the
		// `cat <<EOF > out` ordering: the delimiter became "EOF > out", no body
		// line ever matched it, and every command after the real terminator was
		// swallowed as body — so a trailing `sed -i` on a repo file passed.
		var delim string
		if f := strings.Fields(rest[:nl]); len(f) > 0 {
			delim = strings.Trim(f[0], `"'`)
		}
		head := prefix + rest[:nl]
		if delim == "" {
			return head
		}
		body := rest[nl+1:]
		end := len(body)
		// Running offset, not strings.Index: searching for the terminator by
		// content matched the delimiter as a *substring* of an earlier body line
		// ("mentions EOF here"), cutting mid-body and leaking the remainder back
		// into the command to be scanned as syntax.
		off := 0
		for _, line := range strings.SplitAfter(body, "\n") {
			if strings.TrimSpace(line) == delim {
				end = off + len(line)
				break
			}
			off += len(line)
		}
		// Rejoin with a newline: the terminator line was consumed, so splicing
		// directly would fuse the last token of the head onto the first token of
		// the next command ("/tmp/plan.md" + "sed" -> "/tmp/plan.mdsed"). That
		// single missing byte defeated both detectors at once — the fused path
		// still looked /tmp-scratch, and sed was no longer segment-initial.
		command = head + "\n" + body[end:]
		if keepOp {
			from = len(head) // the kept operator is not searched again
		}
	}
}

// commandSegments splits a command on shell separators so each detector sees
// one simple command at a time.
//
// Without this, flag scanning bleeds across a pipeline: `sed -n '1p' f | grep -i x`
// matched grep's -i and blocked a read as though it were an in-place edit.
// Splitting on single '&' covers '&&' for free and also catches backgrounding
// (`sed ... & grep -i x`), which is the same bleed in a rarer shape. Segments
// feed only the flag and tee scanners — never redirect extraction — so tearing
// "2>&1" into "2>" and "1" here is harmless.
func commandSegments(command string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(command, func(r rune) bool {
		return r == '|' || r == ';' || r == '\n' || r == '&'
	}) {
		if s := strings.TrimSpace(f); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// isScratchPath reports whether a redirect target is throwaway output rather
// than a file anyone reviews: temp dirs and the /dev pseudo-files. Writes there
// bypass no review, so they stay allowed.
func isScratchPath(p string) bool {
	p = strings.Trim(p, `"'`)
	// An empty target is a parse artifact, not a filename. Treating it as a
	// real path made a bare quote block the command that contained it.
	if p == "" {
		return true
	}
	switch {
	case strings.HasPrefix(p, "/dev/"):
		return true
	case strings.HasPrefix(p, "/tmp/"), strings.HasPrefix(p, "/private/tmp/"):
		return true
	case strings.HasPrefix(p, "/var/folders/"): // macOS mktemp
		return true
	case strings.HasPrefix(p, "$TMPDIR"), strings.HasPrefix(p, "${TMPDIR}"):
		return true
	}
	return false
}

// redirectTargets extracts the file paths a command redirects into with > or >>.
//
// File-descriptor duplications (2>&1, >&2) are skipped: they redirect between
// streams and never create a file. Both spaced and attached forms are handled
// (`> f`, `>f`, `>>f`), because a heredoc write — the shape that motivated this
// guard — arrives as `cat > path <<EOF`.
func redirectTargets(command string) []string {
	var targets []string
	for i := 0; i < len(command); i++ {
		if command[i] != '>' {
			continue
		}
		j := i + 1
		if j < len(command) && command[j] == '>' {
			j++
		}
		if j < len(command) && command[j] == '&' {
			continue // fd duplication, not a file
		}
		// `>|` is the noclobber override — still a file redirect. Without this
		// the '|' lands in the terminator set, the target scan advances zero
		// bytes, and no target is extracted at all: `echo x >| repo.go` wrote a
		// repo file and the guard saw nothing to check.
		if j < len(command) && command[j] == '|' {
			j++
		}
		for j < len(command) && (command[j] == ' ' || command[j] == '\t') {
			j++
		}
		start := j
		for j < len(command) && !strings.ContainsRune(" \t;|&\n", rune(command[j])) {
			j++
		}
		if start < j {
			targets = append(targets, command[start:j])
		}
	}
	return targets
}

// hasInPlaceEdit reports whether a command edits a file in place via sed or
// perl. These have no non-mutating use, so they are blocked outright.
func hasInPlaceEdit(command string) bool {
	for _, seg := range commandSegments(command) {
		fields := strings.Fields(seg)
		for i, f := range fields {
			base := filepath.Base(f)
			if base != "sed" && base != "perl" {
				continue
			}
			// Only this segment's own arguments — a later command's flags in a
			// pipeline are not sed's.
			for _, arg := range fields[i+1:] {
				if strings.HasPrefix(arg, "--in-place") || arg == "-i" || strings.HasPrefix(arg, "-i.") {
					return true
				}
				// Clustered short flags (perl -pi, sed -ni). Bounded length so a
				// long word starting with '-' that merely contains an 'i' — an
				// operand, not a flag cluster — does not match.
				if len(arg) > 1 && len(arg) <= 5 && arg[0] == '-' && arg[1] != '-' && strings.Contains(arg, "i") {
					return true
				}
			}
			break // the segment's command is resolved; don't rescan its operands
		}
	}
	return false
}

// CheckBashFileWriteGuard blocks editing repository files through bash in roles
// that own an editor pane.
//
// The rule exists because the nvim diff split is a PreToolUse hook matched on
// Write|Edit|NotebookEdit. A bash write — `sed -i`, a `cat > file <<EOF`
// heredoc — matches no such tool, so the hook never fires and the edit reaches
// disk with no diff shown and no chance to review it. Claude Code's
// bypass-permissions mode actively suggests exactly those bash forms, so
// instruction alone has already proven insufficient: this is the enforcement
// that makes the preference stick.
//
// Scratch writes under /tmp stay allowed — the file-handoff delegation pattern
// depends on them, and nobody reviews a handoff file — by absolute path only.
// A relative target is a repo write even after `cd <scratch> &&`: an exception
// for that shape was tried and reverted (2026-12-16) because the working
// directory at a write cannot be proven from text — quoted (`"cd" /repo`),
// escaped (`c\d`), grouped and backgrounded cds each slipped past it.
//
// KNOWN GAP: only writes visible as shell syntax are detected — redirects, tee,
// and in-place sed/perl. A write performed *inside* an interpreter, such as
// `python3 -c 'open("x.go","w").write(...)'`, carries no such syntax and passes.
// Detecting that would mean interpreting the script, so the agent-definition
// ban in agents/code-editor.md is the only cover there. Stated explicitly
// because a guard whose comment promises more than it enforces is worse than a
// narrow one: it invites reliance the code cannot support.
func CheckBashFileWriteGuard(role, command string) *GuardDecision {
	if !HasGuardRules(role) {
		return nil
	}
	// Detection runs on shell syntax only, never on quoted data. A bus message,
	// memory write, or commit message that merely *describes* a blocked form
	// ("never use sed -i") must not be blocked as though it performed one —
	// observed immediately on this guard's first real use, where
	// `muxcode memory write "... sed -i ..."` was rejected.
	// Order matters: drop heredoc bodies before anything else, or an unbalanced
	// quote inside a written file would desynchronise the quote scanner and
	// corrupt every check downstream.
	command = stripQuotedSegments(stripHeredocBodies(command))
	if hasInPlaceEdit(command) {
		return &GuardDecision{Blocked: true, Reason: bashFileWriteReason}
	}
	for _, t := range redirectTargets(command) {
		if !isScratchPath(t) {
			return &GuardDecision{Blocked: true, Reason: bashFileWriteReason}
		}
	}
	// tee writes its file arguments without any '>', so redirectTargets misses
	// it entirely — a hole big enough to drive the whole guard through.
	for _, t := range teeTargets(command) {
		if !isScratchPath(t) {
			return &GuardDecision{Blocked: true, Reason: bashFileWriteReason}
		}
	}
	return nil
}

// teeTargets returns every file argument passed to a tee invocation.
//
// All of them, not just the first: `tee /tmp/a.log config/settings.json` writes
// both, so stopping at the first scratch path would wave the repo file through.
// Scanning is per-segment, so the `|` in `echo x | tee | wc -l` is a separator
// rather than a filename.
func teeTargets(command string) []string {
	var targets []string
	for _, seg := range commandSegments(command) {
		fields := strings.Fields(seg)
		for i, f := range fields {
			if filepath.Base(f) != "tee" {
				continue
			}
			for _, arg := range fields[i+1:] {
				// Stop at the redirect region: `tee /tmp/c.log > /dev/null`
				// otherwise collects ">" itself as a filename, which is not a
				// scratch path and blocked a legitimate scratch write.
				// redirectTargets already polices what follows.
				if strings.ContainsRune(arg, '>') {
					break
				}
				if strings.HasPrefix(arg, "-") {
					continue
				}
				targets = append(targets, arg)
			}
			break
		}
	}
	return targets
}

// isDocsMarkdown reports whether filePath is a Markdown file under a docs/
// directory (relative or absolute). CLAUDE.md and README.md at the repo root
// are NOT docs/ files and therefore not matched.
func isDocsMarkdown(filePath string) bool {
	p := filepath.ToSlash(filePath)
	if !strings.HasSuffix(strings.ToLower(p), ".md") {
		return false
	}
	return strings.HasPrefix(p, "docs/") || strings.Contains(p, "/docs/")
}

// CheckDocFileGuard blocks a role from directly writing documentation that must
// be authored by the plan agent instead. All Markdown under docs/ — specs,
// requirements, architecture — is delegated: the plan agent owns the docs tree.
// The plan agent is exempt (it is the delegation target). Returns nil when the
// write is allowed (the plan agent, or any non-docs/*.md file). Only roles with
// guard enforcement reach this via hookGuard, so in practice this gates edit.
func CheckDocFileGuard(role, filePath string) *GuardDecision {
	if role == "plan" {
		return nil
	}
	if !isDocsMarkdown(filePath) {
		return nil
	}
	return &GuardDecision{
		Blocked: true,
		Reason:  `BLOCKED: Documentation under docs/ (specs, requirements, architecture) must be authored by the plan agent, not edited directly in the edit window. Delegate to the plan agent. Run: muxcode send plan update-docs "<describe the doc change>" --wait`,
	}
}

// atlassianCommandTarget extracts the (service, action) pair from a bash command
// that invokes `muxcode atlassian ...`, returning ("", "") when the command is
// not an Atlassian call.
//
// Scans tokens rather than matching a prefix, so it survives the shapes these
// commands actually arrive in: `cd /repo && muxcode atlassian jira update ...`,
// `MUXCODE_CONFIG=x muxcode atlassian ...`, and `./bin/muxcode atlassian ...`.
// A prefix match would miss all three.
func atlassianCommandTarget(command string) (string, string) {
	fields := strings.Fields(command)
	for i := 1; i+2 < len(fields); i++ {
		if fields[i] != "atlassian" {
			continue
		}
		if filepath.Base(fields[i-1]) != "muxcode" {
			continue
		}
		return fields[i+1], fields[i+2]
	}
	return "", ""
}

// CheckAtlassianCommandGuard blocks an unauthorized role from running a
// mutating `muxcode atlassian` command, before the command executes.
//
// This is defence in depth, not the enforcement itself: CheckAtlassianAuthority
// in cmd/atlassian.go is the load-bearing gate and covers every provider,
// including the OpenCode and Codex agents that never run PreToolUse hooks at
// all. The value of blocking here too is that the agent is stopped at the tool
// layer with an actionable reason instead of discovering a non-zero exit, and
// the tool profile cannot be relied on for this — the "bus" include group grants
// `Bash(muxcode *)`, which already covers every atlassian subcommand for every
// role that includes it.
//
// Deliberately delegates the mutating/read-only decision to
// IsAtlassianMutatingAction rather than restating it as guard-rule prefixes.
// A second copy of that list is how this incident happened: the agent
// definition and the edit agent's definition each described a different owner
// for Jira, and the model followed whichever it read last.
func CheckAtlassianCommandGuard(role, command string) *GuardDecision {
	service, action := atlassianCommandTarget(command)
	if service == "" {
		return nil
	}
	deny := CheckAtlassianAuthority(role, service, action)
	if deny == "" {
		return nil
	}
	return &GuardDecision{Blocked: true, Reason: "BLOCKED: " + deny}
}

// checkAgainstRules normalizes a command and checks it against a set of guard rules.
func checkAgainstRules(command string, rules []guardRule) *GuardDecision {
	cmd := strings.TrimSpace(command)
	if idx := strings.Index(cmd, "&&"); idx >= 0 {
		prefix := strings.TrimSpace(cmd[:idx])
		if strings.HasPrefix(prefix, "cd ") {
			cmd = strings.TrimSpace(cmd[idx+2:])
		}
	}

	// Handle env var prefixes (e.g. "envName=prod cdk diff")
	stripped := cmd
	for {
		eqIdx := strings.Index(stripped, "=")
		spIdx := strings.Index(stripped, " ")
		if eqIdx > 0 && (spIdx < 0 || eqIdx < spIdx) {
			key := stripped[:eqIdx]
			if isEnvVarName(key) && spIdx > 0 {
				stripped = strings.TrimSpace(stripped[spIdx+1:])
				continue
			}
		}
		break
	}

	for _, rule := range rules {
		if exceptApplies(command, rule.except) {
			continue
		}
		for _, prefix := range rule.prefixes {
			if strings.HasPrefix(cmd, prefix) || strings.HasPrefix(stripped, prefix) {
				return &GuardDecision{Blocked: true, Reason: rule.reason}
			}
			if prefix == "make" && cmd == "make" {
				return &GuardDecision{Blocked: true, Reason: rule.reason}
			}
		}
	}
	return nil
}

// exceptApplies reports whether a rule's carve-out covers the command, judged
// on the original text rather than the cd-stripped form the prefix match uses.
// Only a plain line (plainRest) whose remainder starts with the carve-out's own
// words qualifies; anything else falls through to the rule, so a carved-out
// verb can never carry another command past the block
// (`gh issue list; gh pr merge 1`, `cd "$(gh pr merge 1)" && gh issue list`).
func exceptApplies(original string, except []string) bool {
	if len(except) == 0 {
		return false
	}
	rest, ok := plainRest(original)
	return ok && hasPrefixIn(rest, except)
}

// plainRest reports whether a command line is plain and returns it with any
// leading `cd <path> &&` removed. Plain means one statement, optionally behind
// a quote- and metacharacter-free `cd <path> &&`, carrying no chain, redirect,
// substitution or expansion character and no whitespace but a space — quoted
// or not, since nothing here interprets shell. It is the one plain test both
// the guard's carve-outs and the local-LLM allowlist (isBashAllowed) apply;
// the harness module carries its own copy, held to the same table by
// testdata/plain-commands.txt (MUX-197).
func plainRest(original string) (string, bool) {
	const unplain = ";|&`$<>\n\r\t\v\f"
	rest := strings.TrimSpace(original)
	if strings.HasPrefix(rest, "cd ") {
		cd, after, ok := strings.Cut(rest, "&&")
		if !ok || strings.ContainsAny(cd, unplain+`'"\()`) {
			return "", false
		}
		rest = strings.TrimSpace(after)
	}
	if strings.ContainsAny(rest, unplain) {
		return "", false
	}
	return rest, true
}

func hasPrefixIn(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// FormatGuardBlock returns the JSON block decision for a hook response.
func FormatGuardBlock(reason string) string {
	result := map[string]string{
		"decision": "block",
		"reason":   reason,
	}
	data, _ := json.Marshal(result)
	return string(data)
}

// FormatStopBlock returns the JSON a Stop hook prints (exit 0) to prevent the
// agent from stopping and feed reason back into its context. Shares the
// {"decision":"block","reason":...} shape with FormatGuardBlock today, but is
// named separately because a Stop-block and a tool-guard-block are distinct
// hook responses that may diverge (e.g. hookSpecificOutput) later.
func FormatStopBlock(reason string) string {
	return FormatGuardBlock(reason)
}

// StopHookPollReason is the instruction fed back to a Claude agent that is
// ending a turn with unread requests and no listener (DecideStopHook blocks
// only then). It names the read before the relaunch: the listener only waits,
// so one relaunched over an unread inbox returns at once and the agent would
// cycle relaunches without reading anything (MUX-255). Kept as a single line:
// it is echoed into the agent's context, and both commands must be
// copy-pasteable.
const StopHookPollReason = "Your background inbox listener is not running and you have unread bus messages. " +
	"Run `muxcode inbox` now to read them and act on every one. Then re-launch the listener so you keep " +
	"receiving delegated work: run `muxcode inbox --poll --loop` as a background Bash command " +
	"(run_in_background=true). It blocks until a bus message arrives, then returns WITHOUT reading it — " +
	"it only names what is waiting, so run `muxcode inbox` each time it completes. Start it before ending your turn."

// StopHookAction is the decision computed by the Stop-hook self-poll logic.
type StopHookAction struct {
	Block  bool
	Reason string
}

// DecideStopHook computes whether a Claude Stop hook should block the agent
// from stopping in order to re-launch its self-poll listener.
//
// It blocks — forcing the agent to continue and restart the poll — only when a
// listener is genuinely absent AND we are not already inside a stop-hook
// continuation (stopHookActive). Gating on stopHookActive guarantees at most one
// block per real stop, so the hook can never loop even if the re-launch keeps
// failing. When a poll/wait listener is already alive, or the delivery-ack
// feature is disabled via kill switch, it allows the stop.
//
// inboxPending is the escape from a treadmill. A listener blocks until a message
// arrives, so on a quiet session it just sits there — and a runtime that reclaims
// idle background tasks will eventually kill it. The agent then stops, this hook
// finds no listener, blocks to demand a relaunch, the replacement sits idle and
// is reclaimed in turn: a loop that burns a turn per cycle and delivers nothing,
// because there was never a message to deliver. Blocking is only worth its cost
// when something is actually waiting, or when a message could arrive and find
// nobody home — and the latter is covered: the daemon's checkIdleAgents keeps
// waking self-poll-capable agents that have no listener (see needsIdleFallback),
// so an agent that stops empty-handed still gets its next message promptly and
// relaunches the listener then.
//
// Pure and side-effect-free for testability; callers supply the observed state.
func DecideStopHook(listenerAlive, stopHookActive, disabled, inboxPending bool) StopHookAction {
	if disabled {
		return StopHookAction{Block: false}
	}
	if stopHookActive {
		return StopHookAction{Block: false} // loop guard: already blocked this turn
	}
	if listenerAlive {
		return StopHookAction{Block: false} // a poll/wait listener is running
	}
	if !inboxPending {
		// Nothing to deliver: let the agent rest. The daemon's idle wake covers
		// the window until it launches a listener again.
		return StopHookAction{Block: false}
	}
	return StopHookAction{Block: true, Reason: StopHookPollReason}
}

// ShouldPollInbox checks if a command is a bus send that warrants inbox polling.
// Returns false for sends to self, fire-and-forget types, and non-send commands.
func ShouldPollInbox(command string) bool {
	if !strings.HasPrefix(command, "muxcode send ") && !strings.HasPrefix(command, "agent-bus send ") {
		return false
	}
	if strings.Contains(command, " send edit ") {
		return false
	}
	if strings.Contains(command, "--type event") ||
		strings.Contains(command, "--type notification") ||
		strings.Contains(command, "--no-notify") {
		return false
	}
	return true
}

// PollInbox polls the edit inbox every pollInterval until messages arrive or timeout.
// Returns consumed messages or a timeout message.
func PollInbox(session string, timeout, pollInterval time.Duration) string {
	SetWaiting(session, "edit")
	defer ClearWaiting(session, "edit")

	deadline := time.Now().Add(timeout)

	for time.Now().Before(deadline) {
		time.Sleep(pollInterval)

		if !HasMessages(session, "edit") {
			continue
		}

		msgs, err := Receive(session, "edit")
		if err != nil || len(msgs) == 0 {
			continue
		}

		var lines []string
		for _, m := range msgs {
			lines = append(lines, FormatMessage(m))
		}
		return strings.Join(lines, "\n")
	}

	return fmt.Sprintf("No response received within %ds. Check manually: muxcode inbox --peek", int(timeout.Seconds()))
}

// AnalyzeHookResult holds the results of processing an analyze (Write/Edit) hook event.
type AnalyzeHookResult struct {
	FilePath       string
	TriggerWritten bool
	DiffCleaned    bool
	DocsSkipped    bool // a docs/ write: no trigger and no workflow transition
}

// ProcessAnalyzeHook handles a PostToolUse Write/Edit event: writes the trigger file,
// cleans up nvim diff preview, and routes file-change events.
//
// A write under its checkout's docs/ (inCheckoutDocs) writes no trigger and
// moves no workflow state, whichever window made it (MUX-150): plan writes docs
// on every verification — ticks, status, time tracking — and each such write
// regressed reviewed → editing and became the next verify-spec's "changed
// files". The edit window's diff preview is still cleaned up.
func ProcessAnalyzeHook(session, windowName string, ev *ToolEvent) AnalyzeHookResult {
	result := AnalyzeHookResult{}

	filePath := ev.ToolInput.FilePath
	if filePath == "" {
		filePath = ev.ToolInput.NotebookPath
	}
	if filePath == "" {
		return result
	}
	result.FilePath = filePath

	// Skip agent state files
	if strings.Contains(filePath, "/.claude/") || strings.Contains(filePath, "/.muxcode/") {
		return result
	}

	result.DocsSkipped = inCheckoutDocs(filePath)
	if !result.DocsSkipped {
		triggerLine := fmt.Sprintf("%d %s\n", time.Now().Unix(), filePath)
		if f, err := os.OpenFile(TriggerFile(session), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
			f.WriteString(triggerLine)
			f.Close()
			result.TriggerWritten = true
		}
		TransitionWorkflow(session, StateEditing, "hook:analyze:edit",
			WithFiles([]string{filePath}))
	}

	// Clean up nvim diff preview (edit window only)
	if windowName == "edit" {
		cleanupDiffPreview(session, ev, filePath)
		result.DiffCleaned = true
	}

	// File-change routing goes exclusively to the analyze agent via the
	// trigger file + daemon's routeTrigger(). Build, test, and deploy
	// agents are only triggered by explicit bus messages, not file changes.

	return result
}

// inCheckoutDocs reports whether filePath is under the docs/ directory at the
// root of its own git checkout — the prefix the verify-spec change set and the
// movement fingerprint skip (MUX-150). A relative path reads as repo-relative,
// cleaned first so ./docs/x is docs and docs/../bus/x.go is not. An absolute one is resolved against the checkout git reports for its
// directory, so a code directory that merely happens to be named docs deeper
// in a tree is not docs; a path no checkout contains is not docs. The
// "/docs/" pre-check keeps every ordinary code write free of the git call.
func inCheckoutDocs(filePath string) bool {
	p := filepath.ToSlash(filepath.Clean(filePath))
	if !filepath.IsAbs(filePath) {
		return strings.HasPrefix(p, "docs/")
	}
	if !strings.Contains(p, "/docs/") {
		return false
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(filePath))
	if err != nil {
		return false
	}
	top := gitOutputIn(dir, "rev-parse", "--show-toplevel")
	if top == "" {
		return false
	}
	rel, err := filepath.Rel(top, filepath.Join(dir, filepath.Base(filePath)))
	if err != nil {
		return false
	}
	return strings.HasPrefix(filepath.ToSlash(rel), "docs/")
}

// cleanupDiffPreview sends tmux commands to clean up the nvim diff preview.
func cleanupDiffPreview(session string, ev *ToolEvent, filePath string) {
	tempFile := fmt.Sprintf("/tmp/muxcode-preview-%s.tmp", session)
	paneTarget := PaneTargetForWindow(session, "edit", PaneTagLeft)

	line := "1"
	if needle := firstNonEmptyLine(ev.ToolInput.NewString); needle != "" {
		if out, err := exec.Command("grep", "-nF", "--", needle, filePath).Output(); err == nil {
			parts := strings.SplitN(string(out), "\n", 2)
			if len(parts) > 0 {
				if cols := strings.SplitN(parts[0], ":", 2); len(cols) > 0 && cols[0] != "" {
					line = cols[0]
				}
			}
		}
	}

	escapedPath := strings.ReplaceAll(filePath, " ", "\\ ")

	// Wait for async PreToolUse preview hook to finish setting up the diff
	time.Sleep(1 * time.Second)

	// Send Escape to ensure normal mode
	exec.Command("tmux", "send-keys", "-t", paneTarget, "Escape", "Escape").Run() // nvim-pane: normal mode, not a composer
	time.Sleep(100 * time.Millisecond)

	if _, err := os.Stat(tempFile); err == nil {
		vimCmd := fmt.Sprintf(":sil! set shortmess+=AF | sil! exe 'b!'.get(g:,'_mux_buf',bufnr()) | sil! diffoff! | sil! only | sil! exe 'e! +%s %s' | sil! set number | sil! setlocal foldlevel=99", line, escapedPath)
		exec.Command("tmux", "send-keys", "-t", paneTarget, vimCmd, "Enter").Run()
		os.Remove(tempFile)
	} else {
		vimCmd := fmt.Sprintf(":sil! set shortmess+=AF | sil! exe 'e! +%s %s' | sil! setlocal foldlevel=99 | sil! set number | sil! filetype detect", line, escapedPath)
		exec.Command("tmux", "send-keys", "-t", paneTarget, vimCmd, "Enter").Run()
	}
}

// firstNonEmptyLine returns the first non-blank line from a string.
func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// interfaceToString converts an interface{} to a string representation.
func interfaceToString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case float64:
		return fmt.Sprintf("%d", int(val))
	case int:
		return fmt.Sprintf("%d", val)
	case json.Number:
		return val.String()
	default:
		return fmt.Sprintf("%v", val)
	}
}
