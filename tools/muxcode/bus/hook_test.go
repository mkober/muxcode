package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseToolEvent(t *testing.T) {
	raw := `{"tool_input":{"command":"go build .","description":"Build project"},"exit_code":0}`
	ev, err := ParseToolEvent([]byte(raw))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if ev.ToolInput.Command != "go build ." {
		t.Errorf("Command = %q, want %q", ev.ToolInput.Command, "go build .")
	}
	if ev.ToolInput.Description != "Build project" {
		t.Errorf("Description = %q, want %q", ev.ToolInput.Description, "Build project")
	}
}

func TestParseToolEvent_StopHookActive(t *testing.T) {
	// A Stop-hook event carries stop_hook_active; the tool-event parser reuses
	// the same struct so the self-poll hook can read it.
	raw := `{"hook_event_name":"Stop","stop_hook_active":true,"stop_reason":"end_turn"}`
	ev, err := ParseToolEvent([]byte(raw))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if !ev.StopHookActive {
		t.Errorf("StopHookActive = false, want true")
	}

	// Absent field defaults to false (a genuine first stop this turn).
	ev2, err := ParseToolEvent([]byte(`{"hook_event_name":"Stop"}`))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if ev2.StopHookActive {
		t.Errorf("StopHookActive = true for absent field, want false")
	}
}

func TestDecideStopHook(t *testing.T) {
	cases := []struct {
		name           string
		listenerAlive  bool
		stopHookActive bool
		disabled       bool
		inboxPending   bool
		wantBlock      bool
	}{
		// Poll dead, work waiting, first stop this turn → block to re-launch.
		{"relaunch when listener dead and work pending", false, false, false, true, true},
		// A poll/wait listener is already running → nothing to do.
		{"allow when listener alive", true, false, false, true, false},
		// Loop guard: we already blocked once this turn → must allow now.
		{"allow when stop_hook_active", false, true, false, true, false},
		// Loop guard wins even if listener still looks dead.
		{"stop_hook_active beats dead listener", false, true, false, true, false},
		// Kill switch disables the whole self-poll re-launch behavior.
		{"allow when disabled", false, false, true, true, false},
		// Disabled takes precedence over everything.
		{"disabled beats dead listener", false, false, true, true, false},
		// The treadmill case: no listener, but nothing to deliver either.
		// Blocking here buys nothing and burns a turn; the daemon's idle wake
		// covers the window until a message actually arrives.
		{"allow when idle with empty inbox", false, false, false, false, false},
		// An alive listener plus an empty inbox is the ordinary steady state.
		{"allow when listener alive and inbox empty", true, false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DecideStopHook(tc.listenerAlive, tc.stopHookActive, tc.disabled, tc.inboxPending)
			if got.Block != tc.wantBlock {
				t.Errorf("DecideStopHook(alive=%v, active=%v, disabled=%v, pending=%v).Block = %v, want %v",
					tc.listenerAlive, tc.stopHookActive, tc.disabled, tc.inboxPending, got.Block, tc.wantBlock)
			}
			if got.Block && got.Reason == "" {
				t.Errorf("blocking decision must carry a non-empty reason")
			}
			if !got.Block && got.Reason != "" {
				t.Errorf("allowing decision must not carry a reason, got %q", got.Reason)
			}
		})
	}
}

func TestFormatStopBlock(t *testing.T) {
	out := FormatStopBlock(StopHookPollReason)
	var decoded map[string]string
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("FormatStopBlock output is not valid JSON: %v (%q)", err, out)
	}
	if decoded["decision"] != "block" {
		t.Errorf("decision = %q, want block", decoded["decision"])
	}
	if decoded["reason"] != StopHookPollReason {
		t.Errorf("reason = %q, want the poll re-launch instruction", decoded["reason"])
	}
	// The reason is echoed into the agent's context AND must be copy-pasteable
	// as a single-line command hint — no embedded newlines.
	if strings.Contains(StopHookPollReason, "\n") {
		t.Errorf("StopHookPollReason must be single-line")
	}
	if !strings.Contains(StopHookPollReason, "muxcode inbox --poll --loop") {
		t.Errorf("StopHookPollReason must name the poll command")
	}
}

func TestParseToolEvent_FilePath(t *testing.T) {
	raw := `{"tool_input":{"file_path":"/foo/bar.go","new_string":"hello"}}`
	ev, err := ParseToolEvent([]byte(raw))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if ev.ToolInput.FilePath != "/foo/bar.go" {
		t.Errorf("FilePath = %q, want %q", ev.ToolInput.FilePath, "/foo/bar.go")
	}
	if ev.ToolInput.NewString != "hello" {
		t.Errorf("NewString = %q, want %q", ev.ToolInput.NewString, "hello")
	}
}

func TestGetExitCode_TopLevel(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"exit_code":"1"}`
	ev, _ := ParseToolEvent([]byte(raw))
	if got := ev.GetExitCode(); got != "1" {
		t.Errorf("GetExitCode = %q, want %q", got, "1")
	}
}

func TestGetExitCode_NumericTopLevel(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"exit_code":2}`
	ev, _ := ParseToolEvent([]byte(raw))
	if got := ev.GetExitCode(); got != "2" {
		t.Errorf("GetExitCode = %q, want %q", got, "2")
	}
}

func TestGetExitCode_FromResponse(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"tool_response":{"exit_code":"1","stdout":"error"}}`
	ev, _ := ParseToolEvent([]byte(raw))
	if got := ev.GetExitCode(); got != "1" {
		t.Errorf("GetExitCode = %q, want %q", got, "1")
	}
}

func TestGetExitCode_Interrupted(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"tool_response":{"interrupted":true}}`
	ev, _ := ParseToolEvent([]byte(raw))
	if got := ev.GetExitCode(); got != "1" {
		t.Errorf("GetExitCode = %q, want %q", got, "1")
	}
}

func TestGetExitCode_StderrError(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"tool_response":{"stderr":"Error: something failed"}}`
	ev, _ := ParseToolEvent([]byte(raw))
	if got := ev.GetExitCode(); got != "1" {
		t.Errorf("GetExitCode = %q, want %q", got, "1")
	}
}

func TestGetExitCode_Default(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"}}`
	ev, _ := ParseToolEvent([]byte(raw))
	if got := ev.GetExitCode(); got != "0" {
		t.Errorf("GetExitCode = %q, want %q", got, "0")
	}
}

// claudeFailurePayload is a realistic Claude PostToolUseFailure Bash event;
// errorJSON is the raw `error` value, so a test can send a non-string.
func claudeFailurePayload(errorJSON string, interrupt bool) []byte {
	return []byte(fmt.Sprintf(`{"session_id":"s1","transcript_path":"/tmp/claude-transcript.jsonl","cwd":"/repo",`+
		`"hook_event_name":"PostToolUseFailure","tool_name":"Bash",`+
		`"tool_input":{"command":"echo X; exit 3","description":"Fail on purpose"},`+
		`"tool_use_id":"toolu_fail","error":%s,"is_interrupt":%t}`, errorJSON, interrupt))
}

// TestGetExitCode_ClaudeFailureEvent covers MUX-204: a PostToolUseFailure event
// carries its status in `error`, with no tool_response, and must never resolve
// to "0" — the first case is the inverted Phase 1 pin. Every code must also
// parse as a non-zero int, because chain conditions Atoi it and an unparseable
// sentinel would read as exit 0 there (Decision 1).
func TestGetExitCode_ClaudeFailureEvent(t *testing.T) {
	cases := []struct {
		name      string
		errorJSON string
		interrupt bool
		want      string
	}{
		{"exit line", `"Exit code 3\nX"`, false, "3"},
		{"interrupt without exit line", `"Command interrupted"`, true, "1"},
		{"shell never started", `"spawn /bin/bash ENOENT"`, false, "1"},
		{"exit line echoed below a missing status line", `"Error: nope\nExit code 5"`, false, "1"},
		{"contradictory exit code 0", `"Exit code 0\nX"`, false, "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := ParseToolEvent(claudeFailurePayload(tc.errorJSON, tc.interrupt))
			if err != nil {
				t.Fatalf("ParseToolEvent: %v", err)
			}
			got := ev.GetExitCode()
			if got != tc.want {
				t.Errorf("GetExitCode = %q, want %q", got, tc.want)
			}
			if n, err := strconv.Atoi(got); err != nil || n == 0 {
				t.Errorf("GetExitCode = %q, want a non-zero integer", got)
			}
			if outcome := HookOutcome(got); outcome != OutcomeFailure {
				t.Errorf("HookOutcome = %q, want %q", outcome, OutcomeFailure)
			}
		})
	}
}

// A failure event's output is its `error`, and it reaches history through the
// MUX-179 scrub like any other response.
func TestGetOutput_ClaudeFailureEventReadsError(t *testing.T) {
	const secret = "SuperSecret123"
	ev, err := ParseToolEvent(claudeFailurePayload(`"Exit code 1\npassword=`+secret+`\nbuild failed"`, false))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if out := ev.GetOutput(15, 1000); !strings.Contains(out, "build failed") {
		t.Errorf("GetOutput = %q, want the error's output", out)
	}
	out := ev.GetScrubbedOutput("run", 15, 1000)
	if !strings.Contains(out, "build failed") || strings.Contains(out, secret) {
		t.Errorf("GetScrubbedOutput = %q, want the error's output with %q redacted", out, secret)
	}
}

// Every hook returns silently on a parse error, the guard included, so an
// `error` that is not a string — on any event — must still parse.
func TestParseToolEvent_NonStringErrorStillParses(t *testing.T) {
	ev, err := ParseToolEvent([]byte(`{"hook_event_name":"Stop","stop_hook_active":true,"error":{"type":"rate_limit"}}`))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if !ev.StopHookActive {
		t.Errorf("StopHookActive = false, want true")
	}
}

// TestGetExitCode_ClaudeSuccessEventIsZero is the negative control for the
// MUX-204 failure-shape parse: a real Claude PostToolUse payload, carrying the
// same hook_event_name, transcript_path and tool_use_id context as a failure,
// must keep resolving to "0".
func TestGetExitCode_ClaudeSuccessEventIsZero(t *testing.T) {
	raw := `{"session_id":"s1","transcript_path":"/tmp/claude-transcript.jsonl","cwd":"/repo",` +
		`"hook_event_name":"PostToolUse","tool_name":"Bash",` +
		`"tool_input":{"command":"echo X","description":"Succeed"},` +
		`"tool_response":{"stdout":"X","stderr":"","interrupted":false,"isImage":false},` +
		`"tool_use_id":"toolu_ok"}`
	ev, err := ParseToolEvent([]byte(raw))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	if got := ev.GetExitCode(); got != "0" {
		t.Errorf("GetExitCode = %q, want %q", got, "0")
	}
	if got := HookOutcome(ev.GetExitCode()); got != OutcomeSuccess {
		t.Errorf("HookOutcome = %q, want %q", got, OutcomeSuccess)
	}
}

func TestGetOutput_StringResponse(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"tool_response":"line1\nline2\nline3"}`
	ev, _ := ParseToolEvent([]byte(raw))
	out := ev.GetOutput(10, 1000)
	if !strings.Contains(out, "line1") {
		t.Errorf("GetOutput missing line1: %q", out)
	}
}

func TestGetOutput_ObjectResponse(t *testing.T) {
	raw := `{"tool_input":{"command":"ls"},"tool_response":{"stdout":"output here"}}`
	ev, _ := ParseToolEvent([]byte(raw))
	out := ev.GetOutput(10, 1000)
	if out != "output here" {
		t.Errorf("GetOutput = %q, want %q", out, "output here")
	}
}

func TestGetOutput_Truncation(t *testing.T) {
	long := strings.Repeat("x", 200)
	raw := `{"tool_input":{"command":"ls"},"tool_response":"` + long + `"}`
	ev, _ := ParseToolEvent([]byte(raw))
	out := ev.GetOutput(10, 50)
	if len(out) > 50 {
		t.Errorf("GetOutput length %d > 50", len(out))
	}
	if !strings.HasPrefix(out, "...") {
		t.Errorf("GetOutput should start with ... (the clip keeps the end): %q", out)
	}
}

// MUX-215: ./test.sh names a failing test only in its closing summary, and the
// lines just above it can be long. The clip keeps the end, so the summary
// survives; output under the limit is the negative control, returned whole.
func TestGetOutput_ClipKeepsTheClosingSummary(t *testing.T) {
	stdout := strings.Repeat("=== RUN   TestSomethingVerbose "+strings.Repeat("v", 120)+"\n", 3) +
		"=== Summary ===\nmuxcode: failed (go test)\n  FAIL bus: TestFlaky\nmodules=2 ran=1 passed=0 failed=1 never-executed=1"
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"./test.sh"},"tool_response":{"stdout":%q}}`, stdout)))
	out := ev.GetOutput(15, 300)
	if !strings.Contains(out, "FAIL bus: TestFlaky") || !strings.HasSuffix(out, "never-executed=1") {
		t.Errorf("the clip cut the closing summary: %q", out)
	}
	if !strings.HasPrefix(out, "...") || len(out) > 300 {
		t.Errorf("want a clipped start and at most 300 bytes, got %d: %q", len(out), out)
	}
	short := "=== Summary ===\nmuxcode: passed"
	ev, _ = ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"./test.sh"},"tool_response":{"stdout":%q}}`, short)))
	if out := ev.GetOutput(15, 300); out != short {
		t.Errorf("output under the limit was altered: %q", out)
	}
	multibyte := strings.Repeat("é", 40)
	ev, _ = ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"x"},"tool_response":{"stdout":%q}}`, multibyte)))
	if out := ev.GetOutput(15, 20); !utf8.ValidString(out) {
		t.Errorf("the clip split a rune: %q", out)
	}
}

func TestGetOutput_LastNLines(t *testing.T) {
	lines := "line_01\\nline_02\\nline_03\\nline_04\\nline_05\\nline_06\\nline_07\\nline_08\\nline_09\\nline_10"
	raw := `{"tool_input":{"command":"ls"},"tool_response":"` + lines + `"}`
	ev, err := ParseToolEvent([]byte(raw))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	out := ev.GetOutput(3, 1000)
	if strings.Contains(out, "line_01") {
		t.Errorf("GetOutput(3,...) should not contain line_01: %q", out)
	}
	if !strings.Contains(out, "line_10") {
		t.Errorf("GetOutput(3,...) should contain line_10: %q", out)
	}
}

func TestHookOutcome(t *testing.T) {
	tests := []struct {
		exitCode string
		want     string
	}{
		{"0", "success"},
		{"1", "failure"},
		{"127", "failure"},
		{"", "unknown"},
	}
	for _, tt := range tests {
		if got := HookOutcome(tt.exitCode); got != tt.want {
			t.Errorf("HookOutcome(%q) = %q, want %q", tt.exitCode, got, tt.want)
		}
	}
}

func TestClassifyCommand(t *testing.T) {
	tests := []struct {
		command string
		want    CommandType
	}{
		{"./build.sh", CmdBuild},
		{"go build .", CmdBuild},
		{"pnpm run build", CmdBuild},
		{"make", CmdBuild},
		{"make install", CmdBuild},
		{"cargo build --release", CmdBuild},
		{"./test.sh", CmdTest},
		{"go test ./...", CmdTest},
		{"make test", CmdTest}, // 2026-10-05: recorded as a build, test node held
		{"make test V=1", CmdTest},
		{"go build -o muxcode-test .", CmdBuild}, // longer build pattern wins
		{"make latest", CmdBuild},
		{"jest --watch", CmdTest},
		{"pytest -v", CmdTest},
		{"npx jest", CmdTest},
		// pnpm exec/dlx: the nested runner is the executable. `pnpm exec jest`
		// carries no "test" substring, so `pnpm*test` cannot reach it.
		{"pnpm exec jest --runInBand", CmdTest},
		{"pnpm test", CmdTest}, // the wrapper itself still classifies
		{"pnpm dlx jest", CmdTest},
		// Negative controls. Each of these matches `pnpm*jest*` as a raw
		// substring, so they all classify as test runs if the nested command
		// is not extracted at an executable boundary — and a successful
		// install would then write an authoritative test success over a real
		// failure.
		{"pnpm add jest", CmdUnknown},
		{"pnpm remove jest", CmdUnknown},
		{"pnpm exec eslint jest.config.js", CmdUnknown},
		// The discriminating cases: `jest.config.js` above is matched by no
		// `pnpm*` glob, so it passes even with the nested-runner result
		// falling through. These two are caught by `pnpm*test` and
		// `pnpm*build` and so only pass when the nested verdict is final.
		{"pnpm exec eslint test.config.js", CmdUnknown},
		{"pnpm exec eslint build.config.js", CmdUnknown},
		{"pnpm install", CmdUnknown},
		{"npm test", CmdTest}, // named by agents/test-runner.md's fallback order
		{"npm run test -- --ci", CmdTest},
		{"yarn test", CmdTest},
		{"yarn run test", CmdTest},
		{"npm install @testing-library/react", CmdUnknown}, // fails if npm is globbed like pnpm*test
		{"go vet ./...", CmdTestPrecheck},
		{"cdk diff", CmdDeploy},
		{"cdk synth --all", CmdBuild}, // cdk*synth matches build first; shell script sets both flags
		{"terraform plan", CmdDeploy},
		{"cdk deploy", CmdDeployApply},
		{"terraform apply", CmdDeployApply},
		{"git commit -m 'test'", CmdGit},
		{"git push origin main", CmdGit},
		{"gh pr create --title foo", CmdGit},
		{"muxcode send build build", CmdBus},
		{"agent-bus inbox", CmdBus},
		{"ls -la", CmdUnknown},
		{"echo hello", CmdUnknown},
	}
	for _, tt := range tests {
		if got := ClassifyCommand(tt.command); got != tt.want {
			t.Errorf("ClassifyCommand(%q) = %d, want %d", tt.command, got, tt.want)
		}
	}
}

// TestGitPatternsFireOnTheKeywordNotTheProse pins what MUX-148's re-derivation
// rests on: the git patterns are a head match plus a substring, so they fire
// on a keyword anywhere inside a git-headed command — including inside a
// longer word — and never on a command that merely talks about committing.
//
// Both directions matter. Without the over-fire rows, a reader would assume
// CmdGit means a mutation happened; without the prose rows, the 2026-09-03
// incident reads as prose being parsed, which it never was.
func TestGitPatternsFireOnTheKeywordNotTheProse(t *testing.T) {
	fires := []string{
		"git commit -m 'wip'",
		"git push origin main",
		// Mutates nothing, classified all the same: the keyword is a
		// substring of the command, not a claim about its effect.
		"git commit --dry-run",
		"git diff --stat -- docs/uncommitted-notes.md",
		"git log @{push}..HEAD",
	}
	for _, cmd := range fires {
		if got := ClassifyCommand(cmd); got != CmdGit {
			t.Errorf("ClassifyCommand(%q) = %d, want CmdGit", cmd, got)
		}
	}

	// A keyword-free git command, and prose about git in a command that is
	// not git-headed. An agent's wording is never an input to classification.
	quiet := []string{
		"git status",
		"git log --oneline -5",
		"git diff --stat",
		"echo 'pre-rebase cleanup done'",
		"cat notes-on-commit-hooks.md",
	}
	for _, cmd := range quiet {
		if got := ClassifyCommand(cmd); got == CmdGit {
			t.Errorf("ClassifyCommand(%q) = CmdGit, want anything else", cmd)
		}
	}
}

// MUX-207: tibo's Swift and Xcode build and test calls wrote no history row
// and fired no chain. Each Unknown row is a negative control a looser rule
// (a `swift*` or `xcodebuild*test` glob, any path basename) would misclassify.
func TestClassifyCommand_SwiftAndXcode(t *testing.T) {
	tests := []struct {
		command string
		want    CommandType
	}{
		{"swift build", CmdBuild},
		{"swift build -c release --disable-sandbox", CmdBuild},
		{"cd packages/TiboKit && swift build", CmdBuild},
		{"swift test", CmdTest},
		{"swift test --filter ProbeKitTests", CmdTest},
		{"xcodegen generate", CmdBuildPrecheck},
		{"cd apps/ios && xcodegen generate --spec project.yml", CmdBuildPrecheck},
		{"xcodebuild -project A.xcodeproj -scheme A -destination 'generic/platform=iOS Simulator' -derivedDataPath build/DerivedData build", CmdBuild},
		{"xcodebuild test -scheme A -derivedDataPath build/DerivedData", CmdTest},
		{"xcodebuild -scheme A clean build test", CmdTest},
		{"xcrun xcodebuild build-for-testing -scheme A", CmdBuild},
		{"xcodebuild test-without-building -xctestrun A.xctestrun", CmdTest},
		{"xcodebuild -scheme test -configuration test build", CmdBuild},
		{"xcodebuild archive -scheme A -archivePath build/A.xcarchive", CmdBuild},
		// Operands that spell an action word (review, 2026-10-29): each was
		// read as a test run, recording test success for a call that ran none.
		{`xcodebuild -scheme "My test App" build`, CmdBuild},
		{"xcodebuild archive -archivePath test", CmdBuild},
		{"xcodebuild -resultBundlePath test -scheme A build", CmdBuild},
		{"xcodebuild -scheme A build > test", CmdBuild},
		{"xcodebuild -scheme A build; ls test", CmdBuild},
		// Switches and inline values consume no operand; a pipe ends the call.
		{"xcodebuild -quiet test -scheme A", CmdTest},
		{"xcodebuild -only-testing:AppTests/Foo test -scheme A", CmdTest},
		{"xcodebuild -IDEPackageSupportDisableManifestSandbox=YES -scheme A test", CmdTest},
		{"xcodebuild -scheme A test | xcpretty", CmdTest},
		{"xcodebuild -showBuildSettings -scheme A test", CmdUnknown},
		// A redirection and its target are skipped, not an end (review,
		// 2026-11-02): a mode option after one still decides the call.
		{"xcodebuild test > /tmp/log -showBuildSettings", CmdUnknown},
		{"xcodebuild -scheme A >/tmp/log test", CmdTest},
		{"xcodebuild -scheme A 2>&1 test", CmdTest},
		// SwiftPM queries match the swift build/test patterns but run nothing
		// (review, 2026-11-02); an option operand spelling `list` is no query.
		{"swift test --list-tests", CmdUnknown},
		{"swift test list", CmdUnknown},
		{"cd packages/Kit && swift test -l", CmdUnknown},
		{"swift test --show-codecov-path", CmdUnknown},
		{"swift build --show-bin-path", CmdUnknown},
		{"swift test --filter list", CmdTest},
		{"swift test > -l", CmdTest},
		// Shell-equivalent spellings of a query (review, 2026-11-02): the
		// `list` subcommand after a redirection, quoted arguments.
		{"swift test >/tmp/log list", CmdUnknown},
		{"swift test 'list'", CmdUnknown},
		{`swift test "--list-tests"`, CmdUnknown},
		{"swift test >/tmp/log", CmdTest},
		{"xcodebuild 'test' -scheme A", CmdTest},
		{"scripts/test.sh", CmdTest},
		// An attached redirection is not part of the script path (review,
		// 2026-11-02): it was read as basename `log`, or as a redirect target's.
		{"scripts/test.sh>/tmp/log", CmdTest},
		{"scripts/run.sh>/tmp/test.sh", CmdUnknown},
		{"./scripts/test.sh --verbose", CmdTest},
		{"bash scripts/test.sh", CmdTest},
		{"scripts/build-ios.sh", CmdBuild},
		{"bash scripts/build-tvos.sh", CmdBuild},

		{"swift --version", CmdUnknown},
		{"swift package resolve", CmdUnknown},
		{"swift run probe", CmdUnknown},
		{"xcodebuild -version", CmdUnknown},
		{"xcodebuild -list -project A.xcodeproj", CmdUnknown},
		{"xcodebuild -showBuildSettings -scheme A -derivedDataPath build/test", CmdUnknown},
		{"xcodebuild -scheme A -destination generic/platform=iOS", CmdUnknown},
		{"xcodebuild clean", CmdUnknown},
		{"xcodegen dump --type json", CmdUnknown},
		{"scripts/test-all.sh", CmdUnknown},
		{"scripts/rebuild-cache.sh", CmdUnknown},
		{"cat scripts/test.sh", CmdUnknown},
	}
	for _, tt := range tests {
		if got := ClassifyCommand(tt.command); got != tt.want {
			t.Errorf("ClassifyCommand(%q) = %d, want %d", tt.command, got, tt.want)
		}
	}
}

// A passing `xcodegen generate` only writes the project; the build is the
// `xcodebuild` after it, so only that row and its chain are the verdict.
func TestProcessBashHook_XcodeBuildStage(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-xcode"
	t.Setenv("BUS_SESSION", session)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)
	histPath := filepath.Join(busDir, "build-history.jsonl")
	event := func(command string, exit int) *ToolEvent {
		ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":%q},"exit_code":%d,"tool_response":{"stdout":"out"}}`, command, exit)))
		return ev
	}

	genPass := ProcessBashHook(session, "build", event("cd apps/ios && xcodegen generate", 0))
	if genPass.CommandType != CmdBuildPrecheck || genPass.Chain != "" || genPass.Logged {
		t.Fatalf("passing xcodegen = %+v, want CmdBuildPrecheck, no chain, not logged", genPass)
	}
	if _, err := os.Stat(histPath); !os.IsNotExist(err) {
		t.Error("passing xcodegen wrote a build-history row")
	}

	build := ProcessBashHook(session, "build", event("cd apps/ios && xcodebuild -scheme App -derivedDataPath build/DD build", 0))
	if build.CommandType != CmdBuild || build.Chain != "build" || !build.Logged {
		t.Fatalf("xcodebuild build = %+v, want CmdBuild, build chain, logged", build)
	}

	genFail := ProcessBashHook(session, "build", event("xcodegen generate", 1))
	if genFail.CommandType != CmdBuildPrecheck || genFail.Chain != "build" || !genFail.Logged {
		t.Fatalf("failing xcodegen = %+v, want CmdBuildPrecheck, build chain, logged", genFail)
	}
	data, _ := os.ReadFile(histPath)
	if strings.Count(string(data), "\n") != 2 || !strings.Contains(string(data), `"command":"xcodegen generate","exit_code":"1","outcome":"failure"`) {
		t.Errorf("build-history = %q, want the xcodebuild row and the failing xcodegen row", data)
	}

	test := ProcessBashHook(session, "test", event("cd packages/Kit && swift test", 0))
	if test.CommandType != CmdTest || test.Chain != "test" || !test.Logged {
		t.Errorf("swift test = %+v, want CmdTest, test chain, logged", test)
	}
}

// On the run role a call ClassifyCommand leaves unknown takes the run chain,
// whose success requests watch only for a verification shape. An action-first
// xcodebuild mode call runs no tests and must request nothing; a real
// xcodebuild test takes the test chain instead (review, 2026-10-29).
func TestRunRoleXcodebuildChain(t *testing.T) {
	useTempBusDir(t)
	session := "test-run-xcode"
	t.Setenv("BUS_SESSION", session)
	os.MkdirAll(BusDir(session), 0755)
	SetConfig(DefaultConfig())
	defer SetConfig(nil)

	chainOf := func(command string) (string, *ChainAction) {
		ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":%q},"exit_code":0,"tool_response":{"stdout":"out"}}`, command)))
		res := ProcessBashHook(session, "run", ev)
		if res.Chain == "" {
			return "", nil
		}
		return res.Chain, ResolveChain(res.Chain, OutcomeSuccess, &ChainContext{Command: command, ExitCode: 0})
	}

	for _, cmd := range []string{
		"xcodebuild test -showBuildSettings -scheme App",
		"cd apps/ios && xcodebuild test -enumerate-tests -scheme App",
		"xcodebuild test-without-building -list",
	} {
		if chain, action := chainOf(cmd); chain != "run" || action != nil {
			t.Errorf("%q on run: chain %q, action %+v — want the run chain and no watch request", cmd, chain, action)
		}
	}

	if chain, action := chainOf("cd apps/ios && xcodebuild test -scheme App"); chain != "test" || action == nil {
		t.Errorf("real xcodebuild test on run: chain %q, action %+v — want the test chain to fire", chain, action)
	}
	if chain, action := chainOf("bash scripts/verify.sh"); chain != "run" || action == nil || action.SendTo != "watch" {
		t.Errorf("verification script on run: chain %q, action %+v — want a watch request", chain, action)
	}
}

// TestWatchRoleChainGate drives watch-role calls through ProcessBashHook and
// BuildChainContext (MUX-177): a prefixed bus call and a scratch read reach the
// watch chain unclassified and must resolve no notify, while a log read — the
// negative control — still notifies edit on success and on failure.
func TestWatchRoleChainGate(t *testing.T) {
	useTempBusDir(t)
	session := "test-watch-gate"
	t.Setenv("BUS_SESSION", session)
	os.MkdirAll(BusDir(session), 0755)
	SetConfig(DefaultConfig())
	defer SetConfig(nil)

	edgeOf := func(command string, code int) (string, *ChainAction) {
		ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":%q},"exit_code":%d,"tool_response":{"stdout":"out"}}`, command, code)))
		res := ProcessBashHook(session, "watch", ev)
		if res.Chain == "" {
			return "", nil
		}
		return res.Chain, ResolveChain(res.Chain, HookOutcome(strconv.Itoa(code)), BuildChainContext(ev))
	}

	for _, cmd := range []string{
		"nohup muxcode inbox --poll --loop > /tmp/l.log 2>&1 & disown",
		"cd /repo && muxcode send edit notify done",
		"ps -o pid,ppid,stat,command -p 42",
	} {
		if chain, edge := edgeOf(cmd, 0); chain != "watch" || edge != nil {
			t.Errorf("%q on watch: chain %q, edge %+v — want the watch chain and no notify", cmd, chain, edge)
		}
	}

	for _, code := range []int{0, 1} {
		if chain, edge := edgeOf("tail -n 200 /var/log/app.log", code); chain != "watch" || edge == nil || edge.SendTo != "edit" {
			t.Errorf("log read on watch exit %d: chain %q, edge %+v — want an edit notify", code, chain, edge)
		}
	}
}

func TestClassifyCommand_CdPrefix(t *testing.T) {
	if got := ClassifyCommand("cd /foo && go build ."); got != CmdBuild {
		t.Errorf("ClassifyCommand with cd prefix = %d, want CmdBuild", got)
	}
}

func TestClassifyCommand_EnvPrefix(t *testing.T) {
	if got := ClassifyCommand("FOO=bar go test ./..."); got != CmdTest {
		t.Errorf("ClassifyCommand with env prefix = %d, want CmdTest", got)
	}
}

func TestClassifyCommand_BashWrapper(t *testing.T) {
	if got := ClassifyCommand("bash ./build.sh"); got != CmdBuild {
		t.Errorf("ClassifyCommand bash wrapper = %d, want CmdBuild", got)
	}
}

func TestStripCommandPrefix(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"cd /foo && go build .", "go build ."},
		{"FOO=bar go test", "go test"},
		{"FOO=bar BAZ=1 go test", "go test"},
		{"go build .", "go build ."},
	}
	for _, tt := range tests {
		if got := stripCommandPrefix(tt.input); got != tt.want {
			t.Errorf("stripCommandPrefix(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestExtractErrors(t *testing.T) {
	output := "line1\nerror: something failed\nline3\nFAIL: test_foo\nline5"
	result := ExtractErrors(output, 10, 1000)
	if !strings.Contains(result, "error: something failed") {
		t.Errorf("ExtractErrors missing error line: %q", result)
	}
	if !strings.Contains(result, "FAIL: test_foo") {
		t.Errorf("ExtractErrors missing FAIL line: %q", result)
	}
	if strings.Contains(result, "line1") {
		t.Errorf("ExtractErrors should not contain non-error line: %q", result)
	}
}

func TestExtractErrors_SkipsExitCode(t *testing.T) {
	output := "Exit code: 1\nerror: real error"
	result := ExtractErrors(output, 10, 1000)
	if strings.Contains(result, "Exit code:") {
		t.Errorf("ExtractErrors should skip 'Exit code:' lines: %q", result)
	}
	if !strings.Contains(result, "real error") {
		t.Errorf("ExtractErrors missing real error: %q", result)
	}
}

func TestExtractErrors_MaxLines(t *testing.T) {
	output := "error: 1\nerror: 2\nerror: 3\nerror: 4\nerror: 5"
	result := ExtractErrors(output, 2, 1000)
	lines := strings.Split(result, "\n")
	if len(lines) > 2 {
		t.Errorf("ExtractErrors(maxLines=2) returned %d lines", len(lines))
	}
}

func TestExtractGitSummary(t *testing.T) {
	tests := []struct {
		cmd    string
		output string
		want   string
	}{
		{"git commit -m test", "[main abc1234] test commit", "[main abc1234] test commit"},
		{"git push origin main", "origin/main..abc1234f", "origin/main..abc1234f"},
		{"git push", "no match here", "push"},
		{"gh pr create --title test", "https://github.com/foo/bar/pull/42", "https://github.com/foo/bar/pull/42"},
		{"gh pr merge 42", "", "pr merge"},
		{"gh pr close 42", "", "pr close"},
		{"gh release create v1.0", "", "release create"},
		{"ls -la", "whatever", ""},
	}
	for _, tt := range tests {
		if got := ExtractGitSummary(tt.cmd, tt.output); got != tt.want {
			t.Errorf("ExtractGitSummary(%q, %q) = %q, want %q", tt.cmd, tt.output, got, tt.want)
		}
	}
}

func TestCheckEditGuard_Blocked(t *testing.T) {
	tests := []struct {
		command  string
		contains string
	}{
		{"git status", "git commands are prohibited"},
		{"git commit -m test", "git commands are prohibited"},
		{"gh pr view", "PR read commands"},
		{"gh pr create --title foo", "PR/release mutations"},
		{"gh release create v1", "PR/release mutations"},
		{"gh issue list", "gh commands are prohibited"},
		{"./build.sh", "Build commands"},
		{"go build .", "Build commands"},
		{"make", "Build commands"},
		{"make install", "Build commands"},
		{"pnpm build", "Build commands"},
		{"jest --watch", "Test commands"},
		{"go test ./...", "Test commands"},
		{"pytest -v", "Test commands"},
		{"swift build", "Swift and Xcode"},
		{"cd packages/TiboKit && swift test", "Swift and Xcode"},
		{"xcodebuild -scheme Tibo -destination 'generic/platform=iOS Simulator' build", "Swift and Xcode"},
		{"xcodebuild test -scheme Tibo", "Swift and Xcode"},
		{"xcrun xcodebuild build", "Swift and Xcode"},
		{"cdk diff", "Deploy commands"},
		{"npx cdk synth", "Deploy commands"},
		{"terraform plan", "Deploy commands"},
		{"aws logs tail", "Log tailing"},
		{"tail -f /var/log/app.log", "Log tailing"},
		{"kubectl logs pod-1", "Log tailing"},
		{"until tmux capture-pane -t mux:commit.1 -p | grep -q '❯$'; do sleep 3; done", "Polling loops"},
		{"while true; do sleep 5; done", "Polling loops"},
		{"while :; do muxcode inbox; sleep 2; done", "Polling loops"},
	}
	for _, tt := range tests {
		d := CheckEditGuard(tt.command)
		if d == nil {
			t.Errorf("CheckEditGuard(%q) = nil, want blocked", tt.command)
			continue
		}
		if !d.Blocked {
			t.Errorf("CheckEditGuard(%q).Blocked = false", tt.command)
		}
		if !strings.Contains(d.Reason, tt.contains) {
			t.Errorf("CheckEditGuard(%q).Reason missing %q: %q", tt.command, tt.contains, d.Reason)
		}
	}
}

func TestCheckEditGuard_Allowed(t *testing.T) {
	allowed := []string{
		"ls -la",
		"echo hello",
		"muxcode send build build test",
		"cat /tmp/foo",
		"which node",
		"swift --version",
		"which xcodebuild",
	}
	for _, cmd := range allowed {
		if d := CheckEditGuard(cmd); d != nil {
			t.Errorf("CheckEditGuard(%q) = blocked, want allowed", cmd)
		}
	}
}

func TestCheckEditGuard_CdPrefix(t *testing.T) {
	d := CheckEditGuard("cd /foo && go build .")
	if d == nil || !d.Blocked {
		t.Error("CheckEditGuard with cd prefix should block go build")
	}
}

func TestCheckDocFileGuard_Blocked(t *testing.T) {
	blocked := []string{
		"docs/architecture.md",
		"docs/requirements/drafts/foo.md",
		"docs/requirements/completed/bar.md",
		"/Users/me/repo/docs/hooks.md",
		"docs/nested/deep/Spec.MD",
	}
	for _, fp := range blocked {
		d := CheckDocFileGuard("edit", fp)
		if d == nil || !d.Blocked {
			t.Errorf("CheckDocFileGuard(edit, %q) = allowed, want blocked", fp)
			continue
		}
		if !strings.Contains(d.Reason, "plan") {
			t.Errorf("CheckDocFileGuard(edit, %q).Reason should point to plan agent: %q", fp, d.Reason)
		}
	}
}

func TestCheckDocFileGuard_Allowed(t *testing.T) {
	// CLAUDE.md/README.md are repo-root (not under docs/); code files, non-.md
	// files under docs/, .md outside docs/, and non-segment "mydocs/" are allowed.
	allowed := []string{
		"CLAUDE.md",
		"README.md",
		"tools/muxcode/bus/hook.go",
		"lib/thing_spec.md",
		"docs/config.json",
		"mydocs/foo.md",
	}
	for _, fp := range allowed {
		if d := CheckDocFileGuard("edit", fp); d != nil {
			t.Errorf("CheckDocFileGuard(edit, %q) = blocked, want allowed", fp)
		}
	}
}

func TestCheckDocFileGuard_PlanExempt(t *testing.T) {
	// The plan agent owns the docs tree and must be able to write it.
	if d := CheckDocFileGuard("plan", "docs/requirements/drafts/foo.md"); d != nil {
		t.Error("CheckDocFileGuard(plan, docs/...) should be allowed — plan owns docs")
	}
}

func TestCheckEditGuard_EnvPrefix(t *testing.T) {
	d := CheckEditGuard("envName=prod cdk diff")
	if d == nil || !d.Blocked {
		t.Error("CheckEditGuard with env prefix should block cdk")
	}
}

func TestCheckGuard_PlanBlocked(t *testing.T) {
	tests := []struct {
		command  string
		contains string
	}{
		{"git commit -m 'test'", "Git mutations are prohibited in the plan window"},
		{"git push origin main", "Git mutations are prohibited in the plan window"},
		{"git pull origin main", "Git mutations are prohibited in the plan window"},
		{"git rebase main", "Git mutations are prohibited in the plan window"},
		{"git checkout feature", "Git mutations are prohibited in the plan window"},
		{"git switch feature", "Git mutations are prohibited in the plan window"},
		{"git branch -d old", "Git mutations are prohibited in the plan window"},
		{"git branch PBP1-1-new", "Git mutations are prohibited in the plan window"},
		{"git branch --show-current && git branch -D main", "Git mutations are prohibited in the plan window"},
		{"git branch --list; git branch -m main old", "Git mutations are prohibited in the plan window"},
		{"git merge feature", "Git mutations are prohibited in the plan window"},
		{"git stash", "Git mutations are prohibited in the plan window"},
		{"git tag v1.0", "Git mutations are prohibited in the plan window"},
		{"git reset --hard", "Git mutations are prohibited in the plan window"},
		{"git clean -fd", "Git mutations are prohibited in the plan window"},
		{"git revert HEAD", "Git mutations are prohibited in the plan window"},
		{"git cherry-pick abc123", "Git mutations are prohibited in the plan window"},
		{"git add .", "Git mutations are prohibited in the plan window"},
		{"git add file.go", "Git mutations are prohibited in the plan window"},
		{"git add.", "Git mutations are prohibited in the plan window"},
		{"git mv old.go new.go", "Git mutations are prohibited in the plan window"},
		{"git rm file.go", "Git mutations are prohibited in the plan window"},
		{"gh pr create --title foo", "are prohibited in the plan window"},
		{"gh pr view 123", "are prohibited in the plan window"},
		{"gh api repos/o/r/issues", "are prohibited in the plan window"},
		{"gh release create v1.0.0", "are prohibited in the plan window"},
		{"gh issue transfer 12 other/repo", "are prohibited in the plan window"},
		{"gh issue list; gh pr merge 1", "are prohibited in the plan window"},
		{"gh issue view 12 && gh pr merge 1", "are prohibited in the plan window"},
		{"gh issue list | gh pr merge 1", "are prohibited in the plan window"},
		{"gh issue list <(gh pr merge 123 --merge)", "are prohibited in the plan window"},
		{"gh issue view $(gh pr merge 1)", "are prohibited in the plan window"},
		{`cd "$(gh pr merge 123 --merge)" && gh issue list`, "are prohibited in the plan window"},
		{"cd `gh pr merge 1` && gh issue list", "are prohibited in the plan window"},
		{"gh issue list > /tmp/x; gh pr merge 1", "are prohibited in the plan window"},
		{`gh issue view 12 --repo "${R}"`, "are prohibited in the plan window"},
		{"gh issue view $GH_ISSUE", "are prohibited in the plan window"},
		{"gh issue list\t--state open", "are prohibited in the plan window"},
		{"gh issue list\r\ngh pr merge 1", "are prohibited in the plan window"},
		{"cd /repo) && gh issue list", "are prohibited in the plan window"},
		{"./build.sh", "Build commands are prohibited in the plan window"},
		{"make install", "Build commands are prohibited in the plan window"},
		{"go test ./...", "Test commands are prohibited in the plan window"},
		{"cdk diff", "Deploy commands are prohibited in the plan window"},
	}
	for _, tt := range tests {
		d := CheckGuard("plan", tt.command)
		if d == nil {
			t.Errorf("CheckGuard(plan, %q) = nil, want blocked", tt.command)
			continue
		}
		if !d.Blocked {
			t.Errorf("CheckGuard(plan, %q).Blocked = false", tt.command)
		}
		if !strings.Contains(d.Reason, tt.contains) {
			t.Errorf("CheckGuard(plan, %q).Reason missing %q: %q", tt.command, tt.contains, d.Reason)
		}
	}
}

func TestCheckGuard_PlanAllowed(t *testing.T) {
	// Read-only git commands should be allowed for the plan agent
	allowed := []string{
		"git status",
		"git log --oneline -10",
		"git diff HEAD",
		"git diff --name-only",
		"git show HEAD:file.go",
		"git rev-parse --abbrev-ref HEAD",
		"git branch --show-current",
		"git branch --list 'PBP1-5367*'",
		"git branch --all --list '*PBP1-5367*'",
		"cd /repo && git branch -a --list '*PBP1-5367*'",
		"ls -la",
		"echo hello",
		"muxcode send commit commit test",
		"cat /tmp/foo",
	}
	for _, cmd := range allowed {
		if d := CheckGuard("plan", cmd); d != nil {
			t.Errorf("CheckGuard(plan, %q) = blocked, want allowed", cmd)
		}
	}
}

// TestCheckGuard_PlanGitHubIssues pins plan's GitHub issue ownership: every
// carved-out verb passes, including behind a cd prefix. The negative controls
// (other gh verbs, a chained issue command, an uncarved issue verb) live in
// TestCheckGuard_PlanBlocked.
func TestCheckGuard_PlanGitHubIssues(t *testing.T) {
	allowed := []string{
		"gh issue create --title 'MUX-196 x' --body-file /tmp/b.md",
		"gh issue edit 12 --add-label docs",
		"gh issue delete 12 --yes",
		"gh issue close 12",
		"gh issue reopen 12",
		"gh issue comment 12 --body-file /tmp/c.md",
		"gh issue view 12",
		"gh issue list --state open",
		"gh issue status",
		"cd /repo && gh issue view 12",
	}
	for _, cmd := range allowed {
		if d := CheckGuard("plan", cmd); d != nil {
			t.Errorf("CheckGuard(plan, %q) = blocked (%s), want allowed", cmd, d.Reason)
		}
	}
	if d := CheckGuard("edit", "gh issue create --title x"); d == nil {
		t.Error("the carve-out is plan's: edit must still be blocked from gh issue")
	}
}

func TestCheckGuard_PlanCdPrefix(t *testing.T) {
	d := CheckGuard("plan", "cd /foo && git commit -m 'test'")
	if d == nil || !d.Blocked {
		t.Error("CheckGuard(plan) with cd prefix should block git commit")
	}
}

func TestCheckGuard_PlanEnvPrefix(t *testing.T) {
	d := CheckGuard("plan", "envName=prod cdk diff")
	if d == nil || !d.Blocked {
		t.Error("CheckGuard(plan) with env prefix should block cdk")
	}
}

func TestCheckGuard_UnknownRole(t *testing.T) {
	// Roles without guard rules should always return nil
	if d := CheckGuard("build", "git commit -m test"); d != nil {
		t.Error("CheckGuard(build) should return nil — build has no guard rules")
	}
	if d := CheckGuard("commit", "git push"); d != nil {
		t.Error("CheckGuard(commit) should return nil — commit has no guard rules")
	}
}

func TestHasGuardRules(t *testing.T) {
	if !HasGuardRules("edit") {
		t.Error("edit should have guard rules")
	}
	if !HasGuardRules("plan") {
		t.Error("plan should have guard rules")
	}
	if HasGuardRules("build") {
		t.Error("build should not have guard rules")
	}
	if HasGuardRules("commit") {
		t.Error("commit should not have guard rules")
	}
	if HasGuardRules("test") {
		t.Error("test should not have guard rules")
	}
}

func TestFormatGuardBlock(t *testing.T) {
	result := FormatGuardBlock("test reason")
	var obj map[string]string
	if err := json.Unmarshal([]byte(result), &obj); err != nil {
		t.Fatalf("FormatGuardBlock output is not valid JSON: %v", err)
	}
	if obj["decision"] != "block" {
		t.Errorf("decision = %q, want %q", obj["decision"], "block")
	}
	if obj["reason"] != "test reason" {
		t.Errorf("reason = %q, want %q", obj["reason"], "test reason")
	}
}

func TestShouldPollInbox(t *testing.T) {
	tests := []struct {
		command string
		want    bool
	}{
		{"muxcode send build build test", true},
		{"agent-bus send test test run", true},
		{"muxcode send edit notify hello", false},        // self
		{"muxcode send build build --type event", false}, // fire-and-forget
		{"muxcode send build build --no-notify", false},  // no-notify
		{"muxcode inbox", false},                         // not a send
		{"ls -la", false},
		{"echo hello", false},
	}
	for _, tt := range tests {
		if got := ShouldPollInbox(tt.command); got != tt.want {
			t.Errorf("ShouldPollInbox(%q) = %v, want %v", tt.command, got, tt.want)
		}
	}
}

func TestWriteHookHistory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test-history.jsonl")

	entry := HookHistoryEntry{
		TS:       1000,
		Command:  "go build .",
		ExitCode: "0",
		Outcome:  "success",
	}

	if err := WriteHookHistory(path, entry, 100); err != nil {
		t.Fatalf("WriteHookHistory: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	if !strings.Contains(string(data), `"command":"go build ."`) {
		t.Errorf("history file missing command: %s", data)
	}
}

func TestWriteHookHistory_Rotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test-history.jsonl")

	// Write 5 entries, rotate at 3
	for i := 0; i < 5; i++ {
		entry := HookHistoryEntry{
			TS:       int64(1000 + i),
			Command:  "cmd",
			ExitCode: "0",
			Outcome:  "success",
		}
		if err := WriteHookHistory(path, entry, 3); err != nil {
			t.Fatalf("WriteHookHistory %d: %v", i, err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Errorf("expected 3 lines after rotation, got %d", len(lines))
	}

	// Should contain the last 3 entries (ts: 1002, 1003, 1004)
	if !strings.Contains(string(data), `"ts":1002`) {
		t.Error("missing ts:1002 after rotation")
	}
	if strings.Contains(string(data), `"ts":1000`) {
		t.Error("ts:1000 should have been rotated out")
	}
}

func TestProcessBashHook_Build(t *testing.T) {
	useTempBusDir(t)

	session := "test-bash-build"
	t.Setenv("BUS_SESSION", session)

	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)

	raw := `{"tool_input":{"command":"./build.sh","description":"Build"},"exit_code":0,"tool_response":{"stdout":"Build OK"}}`
	ev, _ := ParseToolEvent([]byte(raw))

	result := ProcessBashHook(session, "build", ev)
	if result.CommandType != CmdBuild {
		t.Errorf("CommandType = %d, want CmdBuild", result.CommandType)
	}
	if !result.Logged {
		t.Error("expected Logged = true")
	}

	histPath := filepath.Join(busDir, "build-history.jsonl")
	data, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatalf("build history not written: %v", err)
	}
	if !strings.Contains(string(data), "./build.sh") {
		t.Error("build history missing command")
	}
}

func TestProcessBashHook_BusCommand(t *testing.T) {
	raw := `{"tool_input":{"command":"muxcode send build build test"},"exit_code":0}`
	ev, _ := ParseToolEvent([]byte(raw))

	result := ProcessBashHook("test-session", "edit", ev)
	// Bus commands are skipped early — CommandType stays at zero (CmdUnknown)
	if result.Logged {
		t.Error("bus commands should not be logged")
	}
	// Verify ClassifyCommand itself returns CmdBus
	if got := ClassifyCommand("muxcode send build build test"); got != CmdBus {
		t.Errorf("ClassifyCommand for bus command = %d, want CmdBus", got)
	}
}

func TestProcessBashHook_Runner(t *testing.T) {
	useTempBusDir(t)

	session := "test-bash-runner"
	t.Setenv("BUS_SESSION", session)

	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)

	raw := `{"tool_input":{"command":"curl http://example.com"},"exit_code":0,"tool_response":{"stdout":"OK"}}`
	ev, _ := ParseToolEvent([]byte(raw))

	// Unknown command on non-run role: not logged
	result := ProcessBashHook(session, "edit", ev)
	if result.Logged {
		t.Error("unknown command on edit role should not be logged")
	}

	// Unknown command on run role: logged
	result = ProcessBashHook(session, "run", ev)
	if !result.Logged {
		t.Error("unknown command on run role should be logged")
	}

	histPath := filepath.Join(busDir, "run-history.jsonl")
	if _, err := os.Stat(histPath); os.IsNotExist(err) {
		t.Error("run history file not created")
	}
}

func lastHookHistoryEntry(t *testing.T, path string) HookHistoryEntry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("history not written: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var entry HookHistoryEntry
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &entry); err != nil {
		t.Fatalf("history row unparseable: %v", err)
	}
	return entry
}

// MUX-204: a red integration script on a Claude run agent arrives as
// PostToolUseFailure. Its row must carry the real code and its chain resolve
// to the failure edge, which names that code to edit. The same script's
// PostToolUse success is the negative control: "0", and only the watch edge.
func TestProcessBashHook_ClaudeFailureEventFiresFailureChain(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-failure-event"
	t.Setenv("BUS_SESSION", session)
	SetConfig(DefaultConfig())
	defer SetConfig(nil)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)

	const command = "bash scripts/test-demo.sh"
	envelope := `{"session_id":"s1","transcript_path":"/tmp/claude-transcript.jsonl","cwd":"/repo",` +
		`"tool_name":"Bash","tool_input":{"command":%q},"tool_use_id":"toolu_1",%s}`
	cases := []struct {
		name, fields            string
		wantCode, wantOutcome   string
		wantSendTo, wantMessage string
	}{
		{"failure", `"hook_event_name":"PostToolUseFailure","error":"Exit code 3\nFAIL: 2 of 9 checks","is_interrupt":false`,
			"3", OutcomeFailure, "edit", "Run FAILED (exit 3): " + command},
		{"success", `"hook_event_name":"PostToolUse","tool_response":{"stdout":"PASS: 9 of 9 checks","stderr":"","interrupted":false,"isImage":false}`,
			"0", OutcomeSuccess, "watch", "Run succeeded (" + command + ")"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := ParseToolEvent([]byte(fmt.Sprintf(envelope, command, tc.fields)))
			if err != nil {
				t.Fatalf("ParseToolEvent: %v", err)
			}
			res := ProcessBashHook(session, "run", ev)
			if !res.Logged || res.Chain != "run" {
				t.Fatalf("ProcessBashHook = %+v, want a logged row and the run chain", res)
			}
			entry := lastHookHistoryEntry(t, filepath.Join(busDir, "run-history.jsonl"))
			if entry.ExitCode != tc.wantCode || entry.Outcome != tc.wantOutcome {
				t.Errorf("row exit=%q outcome=%q, want %q/%q", entry.ExitCode, entry.Outcome, tc.wantCode, tc.wantOutcome)
			}
			code := ev.GetExitCode()
			action := ResolveChain(res.Chain, HookOutcome(code), BuildChainContext(ev))
			if action == nil {
				t.Fatalf("ResolveChain(run, %s) = nil, want the %s edge", HookOutcome(code), tc.wantSendTo)
			}
			if action.SendTo != tc.wantSendTo {
				t.Errorf("chain sends to %q, want %q", action.SendTo, tc.wantSendTo)
			}
			if msg := ExpandMessage(action.Message, code, command); !strings.Contains(msg, tc.wantMessage) {
				t.Errorf("chain message = %q, want it to contain %q", msg, tc.wantMessage)
			}
		})
	}
}

// claudeBashEvent parses a Claude Bash hook payload for command. flag is the
// raw run_in_background JSON value, "" to leave the key out; fields are the
// event's own top-level keys.
func claudeBashEvent(t *testing.T, command, flag, fields string) *ToolEvent {
	t.Helper()
	input := fmt.Sprintf(`{"command":%q`, command)
	if flag != "" {
		input += `,"run_in_background":` + flag
	}
	ev, err := ParseToolEvent([]byte(`{"session_id":"s1","cwd":"/repo","tool_name":"Bash","tool_use_id":"toolu_1","tool_input":` + input + `},` + fields + `}`))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}
	return ev
}

func chainWithheldRows(t *testing.T, session string) []LifecycleEntry {
	t.Helper()
	rows, err := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "chain-withheld"})
	if err != nil {
		t.Fatalf("FilterLifecycleLog: %v", err)
	}
	return rows
}

// MUX-176: Claude completes a backgrounded Bash call at dispatch and fires
// PostToolUse with no exit status, which the "0" default read as success — the
// run chain told watch a script had passed while it was still running, and it
// then exited 1. Every payload here reaches the watch edge without the
// backgroundLaunch guard (checked first), so deleting the guard fails each
// case. An unfinished call writes no row, names no chain, and logs one
// chain-withheld row naming the task and the role-scrubbed command; a call
// feeding no chain logs nothing. The first payload is the one measured on
// 2026-10-22, the second a foreground call Claude moved to the background on
// timeout (a task id, no flag), the rest shapes that must fail closed.
//
// Negative controls: TestProcessBashHook_ClaudeFailureEventFiresFailureChain
// (an ordinary foreground success still fires watch) and
// TestProcessBashHook_FinishedCallStillFiresChain.
func TestProcessBashHook_UnfinishedCallWithholdsChain(t *testing.T) {
	useTempBusDir(t)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	SetConfig(DefaultConfig())
	defer SetConfig(nil)

	const (
		script  = "bash scripts/test-demo.sh"
		secret  = "ghp_FAKE0123456789abcdefghij"
		started = `"hook_event_name":"PostToolUse","tool_response":{"stdout":"","stderr":"","interrupted":false,"isImage":false}`
	)
	cases := []struct {
		name, command, flag, fields, wantTask, wantCmd string
	}{
		{"measured background dispatch", script, "true",
			`"hook_event_name":"PostToolUse","tool_response":{"stdout":"","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false,"backgroundTaskId":"bueqav7cd"},"duration_ms":374`,
			"bueqav7cd", script},
		{"timed-out call moved to background", script, "",
			`"hook_event_name":"PostToolUse","tool_response":{"stdout":"","stderr":"","interrupted":false,"isImage":false,"backgroundTaskId":"b7k2m9x1q","timedOutAfterMs":120000}`,
			"b7k2m9x1q", script},
		{"flag without a task id", script, "true", started, "unknown", script},
		{"flag of unexpected type", script, `"true"`, started, "unknown", script},
		{"explicit null flag", script, "null", started, "unknown", script},
		{"task id of unexpected type", script, "", `"hook_event_name":"PostToolUse","tool_response":{"stdout":"","backgroundTaskId":42}`, "42", script},
		{"no tool_response and no exit code", script, "", `"hook_event_name":"PostToolUse"`, "unknown", script},
		{"non-object tool_response", script, "", `"hook_event_name":"PostToolUse","tool_response":["started"]`, "unknown", script},
		{"null tool_response beside a success exit code", script, "true", `"hook_event_name":"PostToolUse","tool_response":null,"exit_code":0`, "unknown", script},
		{"null tool_response and no exit code", script, "", `"hook_event_name":"PostToolUse","tool_response":null`, "unknown", script},
		{"credential in the command", "bash scripts/smoke.sh GITHUB_TOKEN=" + secret, "true",
			`"hook_event_name":"PostToolUse","tool_response":{"stdout":"","backgroundTaskId":"bsecret01"}`,
			"bsecret01", "bash scripts/smoke.sh GITHUB_TOKEN= [SECRET_REDACTED]"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("test-bash-unfinished-%d", i)
			t.Setenv("BUS_SESSION", session)
			ev := claudeBashEvent(t, tc.command, tc.flag, tc.fields)

			code := ev.GetExitCode()
			edge := ResolveChain(ChainEvent("run", ClassifyCommand(tc.command), HookOutcome(code)), HookOutcome(code), BuildChainContext(ev))
			if edge == nil || edge.SendTo != "watch" {
				t.Fatalf("fixture must reach the watch success edge without the guard, got %+v", edge)
			}

			if res := ProcessBashHook(session, "run", ev); res.Chain != "" || res.Logged {
				t.Errorf("ProcessBashHook = %+v, want no chain and no row", res)
			}
			if _, err := os.Stat(filepath.Join(BusDir(session), "run-history.jsonl")); !os.IsNotExist(err) {
				t.Errorf("unfinished call wrote a run-history row (stat: %v)", err)
			}
			rows := chainWithheldRows(t, session)
			if len(rows) != 1 {
				t.Fatalf("chain-withheld rows = %+v, want exactly one", rows)
			}
			detail := rows[0].Detail
			if rows[0].Source != "hook" || !strings.HasPrefix(detail, "run chain not fired for run") ||
				!strings.Contains(detail, "(background task "+tc.wantTask+")") || !strings.HasSuffix(detail, ": "+tc.wantCmd) {
				t.Errorf("chain-withheld row = %s %q, want hook naming the run chain, task %s and %q", rows[0].Source, detail, tc.wantTask, tc.wantCmd)
			}
		})
	}

	t.Run("call feeding no chain", func(t *testing.T) {
		session := "test-bash-unfinished-edit"
		t.Setenv("BUS_SESSION", session)
		if res := ProcessBashHook(session, "edit", claudeBashEvent(t, script, "true", started)); res.Chain != "" || res.Logged {
			t.Errorf("ProcessBashHook = %+v, want no chain and no row", res)
		}
		if rows := chainWithheldRows(t, session); len(rows) != 0 {
			t.Errorf("a call feeding no chain logged chain-withheld: %+v", rows)
		}
	})
}

// Negative control for TestProcessBashHook_UnfinishedCallWithholdsChain: a
// finished call keeps its row and its edge and logs no chain-withheld row. The
// ordinary foreground success is pinned by
// TestProcessBashHook_ClaudeFailureEventFiresFailureChain; these are the
// finished shapes beside the guard's signals — an explicit false flag; a
// failure event, finished whatever its flag says, since withholding it would
// hide a failure; a top-level exit_code with no tool_response; and a Codex
// event, whose string response must not read as unreadable completion.
func TestProcessBashHook_FinishedCallStillFiresChain(t *testing.T) {
	useTempBusDir(t)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	fastTranscript(t)
	SetConfig(DefaultConfig())
	defer SetConfig(nil)

	const script = "bash scripts/test-demo.sh"
	codex := codexEventWith(t, "post-tool-use-bash-ok.json", "", script)
	codex.TranscriptPath = codexTranscriptPath(t)
	cases := []struct {
		name                 string
		ev                   *ToolEvent
		wantCode, wantSendTo string
	}{
		{"explicit false flag", claudeBashEvent(t, script, "false",
			`"hook_event_name":"PostToolUse","tool_response":{"stdout":"PASS","stderr":"","interrupted":false,"isImage":false}`), "0", "watch"},
		{"failure event carrying the flag", claudeBashEvent(t, script, "true",
			`"hook_event_name":"PostToolUseFailure","error":"Exit code 127\nbash: scripts/test-demo.sh: No such file or directory","is_interrupt":false`), "127", "edit"},
		{"exit_code with no tool_response", claudeBashEvent(t, script, "", `"hook_event_name":"PostToolUse","exit_code":0`), "0", "watch"},
		{"codex event", codex, "0", "watch"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("test-bash-finished-%d", i)
			t.Setenv("BUS_SESSION", session)
			res := ProcessBashHook(session, "run", tc.ev)
			if !res.Logged || res.Chain != "run" {
				t.Fatalf("ProcessBashHook = %+v, want a logged row and the run chain", res)
			}
			entry := lastHookHistoryEntry(t, filepath.Join(BusDir(session), "run-history.jsonl"))
			if entry.ExitCode != tc.wantCode {
				t.Errorf("row exit code = %q, want %q", entry.ExitCode, tc.wantCode)
			}
			if edge := ResolveChain(res.Chain, HookOutcome(entry.ExitCode), BuildChainContext(tc.ev)); edge == nil || edge.SendTo != tc.wantSendTo {
				t.Errorf("chain edge = %+v, want one to %s", edge, tc.wantSendTo)
			}
			if rows := chainWithheldRows(t, session); len(rows) != 0 {
				t.Errorf("finished call logged chain-withheld: %+v", rows)
			}
		})
	}
}

// MUX-179: a PII-sensitive role's history row holds the redacted output under
// the notice banner, never the secret — the shape of plan's `ps eww` leak of a
// real API key. Fails if ProcessBashHook's IsPIISensitiveRole gate is removed.
func TestProcessBashHook_SensitiveRoleRedactsSecret(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-pii"
	t.Setenv("BUS_SESSION", session)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)

	const secret = "sk-fake-0123456789abcdef"
	stdout := "PID TT STAT TIME COMMAND\n21146 s001 S 0:00.01 muxcode inbox --poll MUXCODE_OPENCODE_API_KEY=" + secret + " PATH=/usr/bin"
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"ps eww -p 21146"},"exit_code":0,"tool_response":{"stdout":%q}}`, stdout)))

	if res := ProcessBashHook(session, "run", ev); !res.Logged {
		t.Fatal("expected the run role's row to be logged")
	}
	entry := lastHookHistoryEntry(t, filepath.Join(busDir, "run-history.jsonl"))
	if strings.Contains(entry.Output, secret) {
		t.Errorf("secret reached run-history: %q", entry.Output)
	}
	if !strings.HasPrefix(entry.Output, "[muxcode pii-scrub:") {
		t.Errorf("redacted row lacks the notice banner: %q", entry.Output)
	}
	if !strings.Contains(entry.Output, "MUXCODE_OPENCODE_API_KEY= [SECRET_REDACTED]") {
		t.Errorf("redacted row lacks the placeholder: %q", entry.Output)
	}
}

// The label sits on the one line the 15-line tail discards and the value on
// the first line it keeps: scrubbing only the tail would see a bare
// "SuperSecret123" and store it.
func TestProcessBashHook_SensitiveRoleRedactsSecretAcrossTail(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-pii-tail"
	t.Setenv("BUS_SESSION", session)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)

	const secret = "SuperSecret123"
	stdout := "password=\n" + secret
	for i := 1; i <= 14; i++ {
		stdout += fmt.Sprintf("\nline_%02d", i)
	}
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"cat creds.txt"},"exit_code":0,"tool_response":{"stdout":%q}}`, stdout)))

	if tail := ev.GetOutput(15, 1000); strings.Contains(tail, "password=") || !strings.Contains(tail, secret) {
		t.Fatalf("fixture must drop the label and keep the value, tail = %q", tail)
	}
	if res := ProcessBashHook(session, "run", ev); !res.Logged {
		t.Fatal("expected the run role's row to be logged")
	}
	entry := lastHookHistoryEntry(t, filepath.Join(busDir, "run-history.jsonl"))
	if strings.Contains(entry.Output, secret) {
		t.Errorf("secret reached run-history across the tail boundary: %q", entry.Output)
	}
	if !strings.HasPrefix(entry.Output, "[muxcode pii-scrub:") {
		t.Errorf("redacted row lacks the notice banner: %q", entry.Output)
	}
}

// The bus road scrubs exactly the IsPIISensitiveRole set. It replaces a
// membership-only check that stayed green while the gate had no call site
// (MUX-179): this fails if the call site goes, if a member drops out, or if a
// non-member is scrubbed — the commit agent's own row must keep the author
// email it committed with.
func TestProcessBashHook_ScrubsExactlyTheSensitiveRoles(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-pii-roles"
	t.Setenv("BUS_SESSION", session)
	histPath := filepath.Join(BusDir(session), "commit-history.jsonl")

	const email = "jane.doe@example.com"
	stdout := "[MUX-179 3107fbb] gofmt the bus package\n Author: Jane Doe <" + email + ">\n 1 file changed, 2 insertions(+)"
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"git commit -m gofmt"},"exit_code":0,"tool_response":{"stdout":%q}}`, stdout)))

	for _, role := range []string{"api", "run", "runner", "watch"} {
		if res := ProcessBashHook(session, role, ev); !res.Logged {
			t.Fatalf("%s: git commit row not logged", role)
		}
		entry := lastHookHistoryEntry(t, histPath)
		if strings.Contains(entry.Output, email) || !strings.HasPrefix(entry.Output, "[muxcode pii-scrub:") {
			t.Errorf("%s: sensitive role's row not redacted: %q", role, entry.Output)
		}
	}
	for _, role := range []string{"build", "test", "edit", "review", "commit"} {
		ProcessBashHook(session, role, ev)
		if entry := lastHookHistoryEntry(t, histPath); entry.Output != stdout {
			t.Errorf("%s: non-sensitive role's row altered: got %q, want %q", role, entry.Output, stdout)
		}
	}
}

// Credentials are scrubbed on the hook road for every role, not only the PII
// set (MUX-179 Phase 3) — plan, where the leak came from, included. The PII
// gating beside it is pinned by the test above.
func TestProcessBashHook_ScrubsCredentialsForEveryRole(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-creds"
	t.Setenv("BUS_SESSION", session)
	histPath := filepath.Join(BusDir(session), "commit-history.jsonl")

	const key = "ghp_FAKE0123456789abcdefghij"
	stdout := "remote: GITHUB_TOKEN=" + key + "\nTo github.com:mkober/muxcode.git\n   872f4b0..d573410  main -> main"
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"git push"},"exit_code":0,"tool_response":{"stdout":%q}}`, stdout)))

	for _, role := range []string{"plan", "edit", "build", "test", "review", "commit", "api", "run", "runner", "watch"} {
		if res := ProcessBashHook(session, role, ev); !res.Logged {
			t.Fatalf("%s: git push row not logged", role)
		}
		entry := lastHookHistoryEntry(t, histPath)
		if strings.Contains(entry.Output, key) || !strings.HasPrefix(entry.Output, "[muxcode pii-scrub:") {
			t.Errorf("%s: credential not redacted: %q", role, entry.Output)
		}
	}
}

// Negative control for the gate above: clean output on a PII-sensitive role is
// stored byte-identical — no banner, no truncation, exit code untouched.
func TestProcessBashHook_SensitiveRoleCleanOutputUnchanged(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-pii-clean"
	t.Setenv("BUS_SESSION", session)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)

	stdout := "total 3\nfile_a.go\nfile_b.go"
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"ls -la"},"exit_code":3,"tool_response":{"stdout":%q}}`, stdout)))

	if res := ProcessBashHook(session, "run", ev); !res.Logged {
		t.Fatal("expected the run role's row to be logged")
	}
	entry := lastHookHistoryEntry(t, filepath.Join(busDir, "run-history.jsonl"))
	if entry.Output != stdout {
		t.Errorf("clean output altered: got %q, want %q", entry.Output, stdout)
	}
	if entry.ExitCode != "3" || entry.Outcome != OutcomeFailure {
		t.Errorf("exit code/outcome altered: %q/%q, want 3/%s", entry.ExitCode, entry.Outcome, OutcomeFailure)
	}
}

// A key straddling the maxChars clip is redacted whole: scrubbing after the
// clip would leave "...NN7EXAMPLE" — the tail of the key id, too short to match.
func TestGetScrubbedOutput_RedactsBeforeClip(t *testing.T) {
	stdout := "leading AKIAIOSFODNN7EXAMPLE " + strings.Repeat("a", 30)
	ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":"env"},"tool_response":%q}`, stdout)))

	if raw := ev.GetOutput(10, 44); !strings.HasPrefix(raw, "...NN7EXAMPLE ") {
		t.Fatalf("fixture must straddle the clip, GetOutput = %q", raw)
	}
	out := ev.GetScrubbedOutput("run", 10, 44)
	if strings.Contains(out, "NN7EXAMPLE") {
		t.Errorf("key suffix survived the clip: %q", out)
	}
	if !strings.HasPrefix(out, "[muxcode pii-scrub:") {
		t.Errorf("clip dropped the notice banner: %q", out)
	}
}

// Negative control: clean output that is tailed and clipped comes back from
// GetScrubbedOutput exactly as GetOutput returns it.
func TestGetScrubbedOutput_CleanMatchesGetOutput(t *testing.T) {
	stdout, _ := json.Marshal("line_01\nline_02\n\x1b[31mline_03\x1b[0m\n" + strings.Repeat("b", 80))
	ev, err := ParseToolEvent([]byte(`{"tool_input":{"command":"env"},"tool_response":` + string(stdout) + `}`))
	if err != nil {
		t.Fatalf("ParseToolEvent: %v", err)
	}

	want := ev.GetOutput(2, 44)
	if !strings.HasPrefix(want, "...") || strings.Contains(want, "line_01") {
		t.Fatalf("fixture must exercise both tail and clip, GetOutput = %q", want)
	}
	if got := ev.GetScrubbedOutput("run", 2, 44); got != want {
		t.Errorf("clean output altered: got %q, want %q", got, want)
	}
}

// A passing test precheck is not the suite's verdict: no row, no chain, and
// the workflow stays in Testing so the suite's own success that follows is
// not swallowed by the chain's Reviewing guard. A failing precheck is the
// stage failing — a row and the test chain — and is the negative control.
func TestProcessBashHook_TestPrecheck(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-precheck"
	t.Setenv("BUS_SESSION", session)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)
	histPath := filepath.Join(busDir, "test-history.jsonl")
	event := func(command string, exit int) *ToolEvent {
		ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":%q},"exit_code":%d,"tool_response":{"stdout":"out"}}`, command, exit)))
		return ev
	}

	vetPass := ProcessBashHook(session, "test", event("go vet ./...", 0))
	if vetPass.CommandType != CmdTestPrecheck || vetPass.Chain != "" || vetPass.Logged {
		t.Fatalf("passing vet = %+v, want CmdTestPrecheck, no chain, not logged", vetPass)
	}
	if _, err := os.Stat(histPath); !os.IsNotExist(err) {
		t.Error("passing vet wrote a test-history row")
	}
	if st := ReadWorkflowState(session).State; st != StateTesting {
		t.Errorf("state after passing vet = %v, want StateTesting", st)
	}

	suitePass := ProcessBashHook(session, "test", event("go test ./...", 0))
	if suitePass.CommandType != CmdTest || suitePass.Chain != "test" || !suitePass.Logged {
		t.Fatalf("suite after passing vet = %+v, want CmdTest, test chain, logged", suitePass)
	}
	data, _ := os.ReadFile(histPath)
	if strings.Count(string(data), "\n") != 1 || !strings.Contains(string(data), `"command":"go test ./...","exit_code":"0","outcome":"success"`) {
		t.Errorf("test-history after vet+suite = %q, want the one suite row", data)
	}

	suiteFail := ProcessBashHook(session, "test", event("go test ./...", 1))
	if suiteFail.Chain != "test" || !suiteFail.Logged {
		t.Errorf("failing suite after passing vet = %+v, want test chain, logged", suiteFail)
	}

	vetFail := ProcessBashHook(session, "test", event("go vet ./...", 2))
	if vetFail.CommandType != CmdTestPrecheck || vetFail.Chain != "test" || !vetFail.Logged {
		t.Fatalf("failing vet = %+v, want CmdTestPrecheck, test chain, logged", vetFail)
	}
	data, _ = os.ReadFile(histPath)
	if !strings.Contains(string(data), `"command":"go vet ./...","exit_code":"2","outcome":"failure"`) {
		t.Errorf("failing vet row missing from test-history: %q", data)
	}
}

// MUX-214: the build agent's lint `go vet` failing in the build pane told edit
// "Tests FAILED … check test window", wrote a test-history row and moved the
// workflow to test-failed mid-build. Run by build, a vet is a build precheck:
// a failure is a build-history row naming the module and the build chain; a
// pass is nothing. The test agent's own vet is the negative control.
func TestProcessBashHook_BuildRoleVetIsABuildPrecheck(t *testing.T) {
	useTempBusDir(t)
	session := "test-bash-build-vet"
	t.Setenv("BUS_SESSION", session)
	busDir := BusDir(session)
	os.MkdirAll(busDir, 0755)
	event := func(command string, exit int) *ToolEvent {
		ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":%q},"exit_code":%d,"tool_response":{"stdout":"out"}}`, command, exit)))
		return ev
	}
	vet := "go -C tools/muxcode vet ./..."

	pass := ProcessBashHook(session, "build", event(vet, 0))
	if pass.CommandType != CmdBuildPrecheck || pass.Chain != "" || pass.Logged {
		t.Fatalf("passing build vet = %+v, want CmdBuildPrecheck, no chain, not logged", pass)
	}

	fail := ProcessBashHook(session, "build", event(vet, 1))
	if fail.CommandType != CmdBuildPrecheck || fail.Chain != "build" || !fail.Logged {
		t.Fatalf("failing build vet = %+v, want CmdBuildPrecheck, build chain, logged", fail)
	}
	if st := ReadWorkflowState(session).State; st != StateBuilding {
		t.Errorf("state after a build-pane vet = %v, want StateBuilding", st)
	}
	build, _ := os.ReadFile(filepath.Join(busDir, "build-history.jsonl"))
	if !strings.Contains(string(build), `"command":"go -C tools/muxcode vet ./...","exit_code":"1","outcome":"failure"`) {
		t.Errorf("build-history lacks the failing vet naming its module: %q", build)
	}
	if _, err := os.Stat(filepath.Join(busDir, "test-history.jsonl")); !os.IsNotExist(err) {
		t.Error("a build-pane vet wrote a test-history row")
	}

	testVet := ProcessBashHook(session, "test", event("go vet ./...", 1))
	if testVet.CommandType != CmdTestPrecheck || testVet.Chain != "test" {
		t.Errorf("the test agent's failing vet = %+v, want CmdTestPrecheck and the test chain", testVet)
	}
}

func TestStageForRole(t *testing.T) {
	cases := []struct {
		role string
		in   CommandType
		want CommandType
	}{
		{"build", CmdTestPrecheck, CmdBuildPrecheck},
		{"test", CmdTestPrecheck, CmdTestPrecheck},
		{"edit", CmdTestPrecheck, CmdTestPrecheck},
		{"build", CmdTest, CmdTest},
		{"build", CmdBuild, CmdBuild},
	}
	for _, c := range cases {
		if got := StageForRole("", c.role, c.in); got != c.want {
			t.Errorf("StageForRole(%q, %d) = %d, want %d", c.role, c.in, got, c.want)
		}
	}
}

// A spawned worker runs as spawn-<id>; its stage must follow its base role, or
// a spawned build worker's module vet is a test precheck again (review
// must-fix). A spawned test worker is the control: its vet stays a test check.
func TestProcessBashHook_SpawnedWorkerVetFollowsBaseRole(t *testing.T) {
	session := testSession(t)
	t.Setenv("BUS_SESSION", session)
	entries := []SpawnEntry{
		{ID: "1-spawn-b1d00001", Role: "build", SpawnRole: "spawn-b1d00001", Window: "spawn-b1d00001", Status: "running"},
		{ID: "1-spawn-7e570001", Role: "test", SpawnRole: "spawn-7e570001", Window: "spawn-7e570001", Status: "running"},
	}
	if err := WriteSpawnEntries(session, entries); err != nil {
		t.Fatalf("WriteSpawnEntries: %v", err)
	}
	event := func(command string, exit int) *ToolEvent {
		ev, _ := ParseToolEvent([]byte(fmt.Sprintf(`{"tool_input":{"command":%q},"exit_code":%d,"tool_response":{"stdout":"out"}}`, command, exit)))
		return ev
	}

	build := ProcessBashHook(session, "spawn-b1d00001", event("go -C tools/muxcode vet ./...", 1))
	if build.CommandType != CmdBuildPrecheck || build.Chain != "build" {
		t.Errorf("spawned build worker's failing vet = %+v, want CmdBuildPrecheck and the build chain", build)
	}
	test := ProcessBashHook(session, "spawn-7e570001", event("go vet ./...", 1))
	if test.CommandType != CmdTestPrecheck || test.Chain != "test" {
		t.Errorf("spawned test worker's failing vet = %+v, want CmdTestPrecheck and the test chain", test)
	}
}

func TestChainEvent(t *testing.T) {
	cases := []struct {
		role    string
		cmdType CommandType
		outcome string
		want    string
	}{
		{"build", CmdBuild, OutcomeSuccess, "build"},
		{"build", CmdBuild, OutcomeFailure, "build"},
		{"test", CmdTest, OutcomeSuccess, "test"},
		{"test", CmdTest, OutcomeFailure, "test"},
		{"test", CmdTestPrecheck, OutcomeSuccess, ""},
		{"test", CmdTestPrecheck, OutcomeFailure, "test"},
		{"test", CmdTestPrecheck, OutcomeUnknown, "test"},
		{"build", CmdBuildPrecheck, OutcomeSuccess, ""},
		{"build", CmdBuildPrecheck, OutcomeFailure, "build"},
		{"build", CmdBuildPrecheck, OutcomeUnknown, "build"},
		{"deploy", CmdDeployApply, OutcomeSuccess, "deploy"},
		{"deploy", CmdDeploy, OutcomeSuccess, ""},
		{"commit", CmdGit, OutcomeSuccess, ""},
		{"run", CmdBus, OutcomeFailure, ""},
		{"build", CmdUnknown, OutcomeSuccess, ""},
		{"run", CmdUnknown, OutcomeFailure, "run"},
		{"runner", CmdUnknown, OutcomeSuccess, "run"},
		{"watch", CmdUnknown, OutcomeSuccess, "watch"},
	}
	for _, c := range cases {
		if got := ChainEvent(c.role, c.cmdType, c.outcome); got != c.want {
			t.Errorf("ChainEvent(%s, %d, %s) = %q, want %q", c.role, c.cmdType, c.outcome, got, c.want)
		}
	}
}

// A command listed in MUXCODE_TEST_PATTERNS is a full test run even when the
// precheck list also names it, and the precheck list has its own override.
func TestClassifyCommand_TestPrecheckOverrides(t *testing.T) {
	if got := ClassifyCommand("go vet ./..."); got != CmdTestPrecheck {
		t.Fatalf("default go vet = %d, want CmdTestPrecheck", got)
	}
	t.Setenv("MUXCODE_TEST_PATTERNS", "go test|go vet")
	if got := ClassifyCommand("go vet ./..."); got != CmdTest {
		t.Errorf("go vet listed in MUXCODE_TEST_PATTERNS = %d, want CmdTest", got)
	}
	t.Setenv("MUXCODE_TEST_PATTERNS", "")
	t.Setenv("MUXCODE_TEST_PRECHECK_PATTERNS", "golangci-lint*run")
	if got := ClassifyCommand("golangci-lint run ./..."); got != CmdTestPrecheck {
		t.Errorf("overridden precheck = %d, want CmdTestPrecheck", got)
	}
	if got := ClassifyCommand("go vet ./..."); got != CmdUnknown {
		t.Errorf("go vet with the precheck list overridden = %d, want CmdUnknown", got)
	}
}

// TestProcessAnalyzeHook_TriggerFile reads the trigger from the test's own bus
// directory, which starts empty, and requires exactly the one line this call
// wrote. At the old fixed /tmp path a line an earlier suite run left satisfied
// the assertion with the hook's write disabled (MUX-248).
func TestProcessAnalyzeHook_TriggerFile(t *testing.T) {
	dir := useTempBusDir(t)

	session := "test-analyze-trigger"

	busDir := BusDir(session)
	os.MkdirAll(filepath.Join(busDir, "inbox"), 0755)

	raw := `{"tool_input":{"file_path":"/foo/bar.go","new_string":"hello world"}}`
	ev, _ := ParseToolEvent([]byte(raw))

	result := ProcessAnalyzeHook(session, "build", ev)
	if result.FilePath != "/foo/bar.go" {
		t.Errorf("FilePath = %q, want /foo/bar.go", result.FilePath)
	}
	if !result.TriggerWritten {
		t.Error("expected TriggerWritten = true")
	}

	triggerPath := TriggerFile(session)
	if filepath.Dir(triggerPath) != dir {
		t.Fatalf("trigger at %s, want inside the test's bus directory %s — not the real /tmp", triggerPath, dir)
	}
	data, _ := os.ReadFile(triggerPath)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || !strings.HasSuffix(lines[0], " /foo/bar.go") {
		t.Errorf("trigger file = %q, want exactly the one line this call wrote", data)
	}
}

// TriggerFile follows a test's bus-directory override and is the fixed /tmp
// path without one — the path production's hooks and daemon agree on.
func TestTriggerFile_FollowsTheBusDirOverride(t *testing.T) {
	ResetBusDirBase()
	if got := TriggerFile("s"); got != "/tmp/muxcode-analyze-s.trigger" {
		t.Errorf("no override: %s, want /tmp/muxcode-analyze-s.trigger", got)
	}
	dir := useTempBusDir(t)
	if got := TriggerFile("s"); got != filepath.Join(dir, "muxcode-analyze-s.trigger") {
		t.Errorf("under the override: %s, want inside %s", got, dir)
	}
}

func TestProcessAnalyzeHook_SkipsAgentFiles(t *testing.T) {
	raw := `{"tool_input":{"file_path":"/foo/.claude/settings.json"}}`
	ev, _ := ParseToolEvent([]byte(raw))

	result := ProcessAnalyzeHook("test-session", "edit", ev)
	if result.TriggerWritten {
		t.Error(".claude/ files should be skipped")
	}
}

func TestProcessAnalyzeHook_SkipsMuxcodeFiles(t *testing.T) {
	raw := `{"tool_input":{"file_path":"/foo/.muxcode/config"}}`
	ev, _ := ParseToolEvent([]byte(raw))

	result := ProcessAnalyzeHook("test-session", "edit", ev)
	if result.TriggerWritten {
		t.Error(".muxcode/ files should be skipped")
	}
}

func TestProcessAnalyzeHook_EmptyPath(t *testing.T) {
	raw := `{"tool_input":{}}`
	ev, _ := ParseToolEvent([]byte(raw))

	result := ProcessAnalyzeHook("test-session", "edit", ev)
	if result.FilePath != "" {
		t.Errorf("empty input should have empty FilePath, got %q", result.FilePath)
	}
}

func TestIsEnvVarName(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"FOO", true},
		{"FOO_BAR", true},
		{"A1", true},
		{"envName", true}, // camelCase for CDK compatibility
		{"Foo", true},
		{"foo", true},
		{"", false},
		{"FOO-BAR", false},
		{"FOO BAR", false},
	}
	for _, tt := range tests {
		if got := isEnvVarName(tt.input); got != tt.want {
			t.Errorf("isEnvVarName(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestFirstNonEmptyLine(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello\nworld", "hello"},
		{"\n\nhello", "hello"},
		{"  \n  \nhello", "hello"},
		{"", ""},
		{"\n\n", ""},
	}
	for _, tt := range tests {
		if got := firstNonEmptyLine(tt.input); got != tt.want {
			t.Errorf("firstNonEmptyLine(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestInterfaceToString(t *testing.T) {
	tests := []struct {
		input interface{}
		want  string
	}{
		{nil, ""},
		{"hello", "hello"},
		{float64(42), "42"},
		{1, "1"},
	}
	for _, tt := range tests {
		if got := interfaceToString(tt.input); got != tt.want {
			t.Errorf("interfaceToString(%v) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
