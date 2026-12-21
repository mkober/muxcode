package cmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// runHookWith runs hook with input on stdin and returns its stdout. The
// working directory is restored after, since an agy hook moves into the
// agent's.
func runHookWith(t *testing.T, hook func(), input string) string {
	t.Helper()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)

	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	origIn, origOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = origIn, origOut }()

	go func() { inW.Write([]byte(input)); inW.Close() }()
	hook()
	outW.Close()
	out, _ := io.ReadAll(outR)
	return string(out)
}

// hookRole puts the test inside an isolated session with role on cli.
func hookRole(t *testing.T, role, cli string) string {
	t.Helper()
	dir := t.TempDir()
	bus.SetBusDirBase(dir)
	t.Cleanup(bus.ResetBusDirBase)
	t.Setenv("BUS_SESSION", "test-agy-hooks")
	t.Setenv("AGENT_ROLE", role)
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_"+strings.ToUpper(role)+"_CLI", cli)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	return dir
}

func agyPayload(t *testing.T, event, tool string, args map[string]string) string {
	t.Helper()
	data, _ := json.Marshal(map[string]any{
		"hookEventName": event, "conversationId": "c", "stepIdx": 1,
		"toolCall": map[string]any{"id": "x", "name": tool, "args": args},
	})
	return string(data)
}

func decision(t *testing.T, out string) string {
	t.Helper()
	var d map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &d); err != nil {
		t.Fatalf("guard output %q is not one JSON object: %v", out, err)
	}
	return d["decision"]
}

// For an agy role, the guard answers every input with one parseable JSON
// decision: allow for malformed, empty or foreign input, deny for a refusal.
func TestHookGuard_AgyAlwaysAnswersJSON(t *testing.T) {
	hookRole(t, "edit", "agy")
	for _, in := range []string{"", "{ nope", "[]", `{"hookEventName":"PreToolUse"}`} {
		if got := decision(t, runHookWith(t, hookGuard, in)); got != "allow" {
			t.Errorf("input %q: decision %q, want allow", in, got)
		}
	}
	deny := runHookWith(t, hookGuard, agyPayload(t, "PreToolUse", "run_command", map[string]string{"CommandLine": "git push origin main"}))
	if decision(t, deny) != "deny" || !strings.Contains(deny, "reason") {
		t.Errorf("prohibited command: %s", deny)
	}
	if got := decision(t, runHookWith(t, hookGuard, agyPayload(t, "PreToolUse", "run_command", map[string]string{"CommandLine": "ls"}))); got != "allow" {
		t.Errorf("permitted command: decision %q", got)
	}
}

// muxcode:control
// TestHookGuard_ClaudeMalformedStaysSilent is the control for agy's always-JSON
// rule: a Claude role's guard still prints nothing for input it cannot parse.
func TestHookGuard_ClaudeMalformedStaysSilent(t *testing.T) {
	hookRole(t, "edit", "claude")
	if out := runHookWith(t, hookGuard, "{ nope"); out != "" {
		t.Errorf("claude guard printed %q for malformed input", out)
	}
}

// agy-resolve answers `{}` for any input, inside a session or not.
func TestHookAgyResolve_AlwaysEmptyObject(t *testing.T) {
	hookRole(t, "build", "agy")
	for _, in := range []string{"", "{ nope", `{"hookEventName":"Stop","conversationId":"c"}`} {
		if out := strings.TrimSpace(runHookWith(t, hookAgyResolve, in)); out != "{}" {
			t.Errorf("input %q: %q, want {}", in, out)
		}
	}
	t.Setenv("BUS_SESSION", "")
	if out := strings.TrimSpace(runHookWith(t, hookAgyResolve, "x")); out != "{}" {
		t.Errorf("outside a session: %q", out)
	}
}

// analyze records the edited file from a file-write event in either dialect.
func TestHookAnalyze_BothDialects(t *testing.T) {
	cases := map[string]string{
		"agy":    agyPayload(t, "PostToolUse", "write_file", map[string]string{"Path": "/work/agy-file.go", "Content": "x"}),
		"gemini": `{"hook_event_name":"AfterTool","tool_name":"write_file","tool_input":{"file_path":"/work/gemini-file.go","content":"x"}}`,
	}
	for cli, in := range cases {
		hookRole(t, "edit", cli)
		runHookWith(t, hookAnalyze, in)
		trigger, _ := os.ReadFile(bus.TriggerFile("test-agy-hooks"))
		if !strings.Contains(string(trigger), filepath.Join("/work", cli+"-file.go")) {
			t.Errorf("%s: trigger file %q lacks the edited path", cli, trigger)
		}
	}
}

// normalize prints an agy edit in the Claude shape the preview script reads.
func TestHookNormalize_AgyToClaudeShape(t *testing.T) {
	out := runHookWith(t, hookNormalize, agyPayload(t, "PreToolUse", "edit_file", map[string]string{"Path": "/w/a.go", "Target": "old", "Replacement": "new"}))
	var ev struct {
		ToolName  string            `json:"tool_name"`
		ToolInput map[string]string `json:"tool_input"`
	}
	if err := json.Unmarshal([]byte(out), &ev); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	if ev.ToolName != "Edit" || ev.ToolInput["file_path"] != "/w/a.go" || ev.ToolInput["old_string"] != "old" || ev.ToolInput["new_string"] != "new" {
		t.Errorf("normalized = %+v", ev)
	}
}
