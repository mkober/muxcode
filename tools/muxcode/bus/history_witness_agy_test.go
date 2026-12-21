package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agyCall is one tool call in a PLANNER_RESPONSE step; a bare command string
// is a run_command.
type agyCall struct{ name, command string }

func agyPlanner(step int, calls ...agyCall) string {
	var tc []any
	for _, c := range calls {
		tc = append(tc, map[string]any{"name": c.name, "args": map[string]string{"CommandLine": c.command}})
	}
	data, _ := json.Marshal(map[string]any{"step_index": step, "type": "PLANNER_RESPONSE", "status": "DONE", "tool_calls": tc})
	return string(data)
}

// agyResultLine is a GENERIC result step; exit < 0 writes no exit_code.
func agyResultLine(step int, status string, exit int) string {
	rec := map[string]any{"step_index": step, "type": "GENERIC", "status": status,
		"content": "Created At: x Completed At: y Command output: out"}
	if exit >= 0 {
		rec["exit_code"] = exit
	}
	data, _ := json.Marshal(rec)
	return string(data)
}

func agyRun(cmd string) agyCall { return agyCall{"run_command", cmd} }

// agyWitnessTranscript writes lines as an agy transcript under a scratch
// HOME's agy transcript root.
func agyWitnessTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, agyTranscriptRoot, "conv-1", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// agyWitnessFixture is one conversation: the same command twice with
// different exit codes (steps 2 and 4), one response issuing three calls
// (steps 6–8), and results that are running (10) or carry no exit code (12).
func agyWitnessFixture(t *testing.T) string {
	return agyWitnessTranscript(t,
		`{"step_index":0,"type":"USER_INPUT","content":"build it"}`,
		agyPlanner(1, agyRun("./build.sh")), agyResultLine(2, "DONE", 0),
		agyPlanner(3, agyRun("./build.sh")), agyResultLine(4, "DONE", 1),
		agyPlanner(5, agyRun("./test.sh"), agyCall{"read_file", ""}, agyRun("go vet ./...")),
		agyResultLine(6, "DONE", 0), agyResultLine(7, "DONE", 0), agyResultLine(8, "DONE", 2),
		agyPlanner(9, agyRun("./deploy.sh")), agyResultLine(10, "RUNNING", 0),
		agyPlanner(11, agyRun("./lint.sh")), agyResultLine(12, "DONE", -1),
	)
}

func agyRow(path string, step int, cmd, exit string) ConsoleEntry {
	return ConsoleEntry{TS: 1, Command: cmd, ExitCode: json.RawMessage(`"` + exit + `"`), Outcome: HookOutcome(exit),
		Source: SourceHook, TranscriptPath: path, StepIdx: &step}
}

// An agy row is confirmed only by its own result step: the issuing call's
// command and the step's exit code, status DONE.
func TestCorroborateAgyRow_Accepts(t *testing.T) {
	path := agyWitnessFixture(t)
	for name, row := range map[string]ConsoleEntry{
		"first ./build.sh, exit 0":     agyRow(path, 2, "./build.sh", "0"),
		"second ./build.sh, exit 1":    agyRow(path, 4, "./build.sh", "1"),
		"first of three calls":         agyRow(path, 6, "./test.sh", "0"),
		"third of three calls, exit 2": agyRow(path, 8, "go vet ./...", "2"),
	} {
		if r := corroborateHookRow(row); r != "" {
			t.Errorf("%s: refused (%s), want accepted", name, r)
		}
	}
}

// Each way an agy row can disagree with its transcript is refused, naming it.
//
// muxcode:control
func TestCorroborateAgyRow_Refusals(t *testing.T) {
	path := agyWitnessFixture(t)
	relabelled := agyRow(path, 4, "./build.sh", "1")
	relabelled.Outcome = OutcomeSuccess
	cases := []struct {
		name string
		row  ConsoleEntry
		want string
	}{
		{"no step at that index", agyRow(path, 99, "./build.sh", "0"), "step 99 not in transcript"},
		{"a step that is not a result", agyRow(path, 3, "./build.sh", "0"), "PLANNER_RESPONSE step, not a result"},
		{"a different command", agyRow(path, 4, "./deploy.sh", "1"), "command differs"},
		{"a result with no exit_code", agyRow(path, 12, "./lint.sh", "0"), "no exit_code"},
		{"a result not DONE", agyRow(path, 10, "./deploy.sh", "0"), "not DONE"},
		{"a different exit code", agyRow(path, 4, "./build.sh", "0"), "transcript says 1"},
		{"outcome contradicts exit code", relabelled, "outcome success contradicts exit code 1"},
		{"a result whose call is not run_command", agyRow(path, 7, "", "0"), "not the result of a run_command call"},
	}
	for _, tc := range cases {
		if got := corroborateHookRow(tc.row); !strings.Contains(got, tc.want) {
			t.Errorf("%s: reason %q, want one naming %q", tc.name, got, tc.want)
		}
	}
}

// Two identical commands with different exit codes: each row is confirmed only
// by its own step, never by the other's.
//
// muxcode:control
func TestCorroborateAgyRow_IdenticalCommandsTiedToOwnStep(t *testing.T) {
	path := agyWitnessFixture(t)
	if r := corroborateHookRow(agyRow(path, 2, "./build.sh", "1")); !strings.Contains(r, "transcript says 0") {
		t.Errorf("exit 1 claimed on step 2: reason %q, want step 2's exit 0 named", r)
	}
	if r := corroborateHookRow(agyRow(path, 4, "./build.sh", "0")); !strings.Contains(r, "transcript says 1") {
		t.Errorf("exit 0 claimed on step 4: reason %q, want step 4's exit 1 named", r)
	}
}

// Each result of a response issuing several calls is tied to its own call, in
// order: step 8 is go vet's result, not ./test.sh's.
func TestCorroborateAgyRow_SeveralCallsInOrder(t *testing.T) {
	path := agyWitnessFixture(t)
	if r := corroborateHookRow(agyRow(path, 8, "./test.sh", "2")); !strings.Contains(r, "command differs") {
		t.Errorf("./test.sh on go vet's step: reason %q, want command differs", r)
	}
	if r := corroborateHookRow(agyRow(path, 6, "go vet ./...", "0")); !strings.Contains(r, "command differs") {
		t.Errorf("go vet on ./test.sh's step: reason %q, want command differs", r)
	}
}

// An agy transcript outside agy's root is rejected, beside the same file under
// it; and a witness naming the wrong provider's record is refused both ways.
//
// muxcode:control
func TestCorroborateAgyRow_RootAndKind(t *testing.T) {
	path := agyWitnessFixture(t)
	outside := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(outside, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := corroborateHookRow(agyRow(outside, 2, "./build.sh", "0")); !strings.Contains(r, "outside the provider transcript root") {
		t.Errorf("transcript outside agy's root: reason %q", r)
	}
	if r := corroborateHookRow(agyRow(path, 2, "./build.sh", "0")); r != "" {
		t.Errorf("same transcript under agy's root refused: %s", r)
	}
	claude := claudeTranscript(t, callOK)
	if r := corroborateHookRow(agyRow(claude, 2, "./build.sh", "0")); !strings.Contains(r, "step 2 does not name a record") {
		t.Errorf("agy step naming a Claude transcript: reason %q", r)
	}
	tooluse := consoleRow(hookRow(1, path, claudeCall{id: "2", command: "./build.sh"}, "0"))
	if r := corroborateHookRow(tooluse); !strings.Contains(r, "tool_use_id does not name a record") {
		t.Errorf("tool_use_id naming an agy transcript: reason %q", r)
	}
}

// The row a resolved agy call writes carries its transcript and step, and the
// reader accepts it as observed hook evidence.
func TestAgyResolvedRowIsWitnessed(t *testing.T) {
	session := agyBusSession(t)
	path := agyWitnessFixture(t)
	now := time.Now().Unix()
	recordAgy(t, session, 4, "./build.sh", path, "conv-1", "")
	got := ResolveAgyPending(session, "build", "conv-1", false)
	if len(got) != 1 {
		t.Fatalf("resolved %d, want 1", len(got))
	}
	ProcessBashHook(session, "build", got[0])
	row, ok := latestAuthoritativeRow(session, "build", now-1)
	if !ok || row.Source != SourceHook || row.Outcome != OutcomeFailure || row.StepIdx == nil || *row.StepIdx != 4 || row.TranscriptPath != path {
		t.Errorf("row = (%+v, %v), want the witnessed step-4 failure", row, ok)
	}
}

// A gemini event names no witness, even when its payload carries a
// transcript_path and tool_use_id, so its row reads as last resort; a Claude
// event keeps its own (control).
func TestGeminiRowCarriesNoWitness(t *testing.T) {
	gem := mustParse(t, `{"hook_event_name":"AfterTool","tool_name":"run_shell_command","tool_input":{"command":"./build.sh"},`+
		`"tool_use_id":"g1","transcript_path":"/tmp/gemini/chat.json"}`)
	if id, path, step := gem.historyWitness(); id != "" || path != "" || step != nil {
		t.Errorf("gemini witness = (%q, %q, %v), want none", id, path, step)
	}
	claude := mustParse(t, `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"./build.sh"},`+
		`"tool_use_id":"toolu_1","transcript_path":"/tmp/claude/s.jsonl"}`)
	if id, path, _ := claude.historyWitness(); id != "toolu_1" || path != "/tmp/claude/s.jsonl" {
		t.Errorf("Claude witness = (%q, %q), want the payload's", id, path)
	}
	useTempBusDir(t)
	now := time.Now().Unix()
	writeRows(t, "build", HookHistoryEntry{TS: now, Command: "./build.sh", ExitCode: "0", Outcome: OutcomeSuccess})
	row, ok := latestAuthoritativeRow(runTestSession, "build", now-1)
	if !ok || row.Source != SourceSelfReported {
		t.Errorf("row = (%+v, %v), want the unwitnessed row as last resort", row, ok)
	}
}
