package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func agyEvent(event string, step int, tool string, args map[string]string, extra map[string]any) []byte {
	m := map[string]any{
		"hookEventName":  event,
		"conversationId": "conv-1",
		"cwd":            "/work/repo",
		"workspacePaths": []string{"/work/repo"},
		"transcriptPath": "/tmp/none.jsonl",
		"stepIdx":        step,
		"toolCall":       map[string]any{"id": "c1", "name": tool, "args": args},
	}
	for k, v := range extra {
		m[k] = v
	}
	data, _ := json.Marshal(m)
	return data
}

func mustParse(t *testing.T, data string) *ToolEvent {
	t.Helper()
	ev, err := ParseToolEvent([]byte(data))
	if err != nil {
		t.Fatalf("ParseToolEvent(%s): %v", data, err)
	}
	return ev
}

// The same call in agy's, gemini's and Claude's shape parses to the same
// tool name, command, path, content and old and new strings.
func TestParseToolEvent_DialectsAgree(t *testing.T) {
	cases := []struct {
		name   string
		agy    []byte
		gemini string
		claude string
	}{
		{"shell",
			agyEvent("PreToolUse", 2, "run_command", map[string]string{"CommandLine": "go build ./..."}, nil),
			`{"hook_event_name":"BeforeTool","tool_name":"run_shell_command","tool_input":{"command":"go build ./..."}}`,
			`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"go build ./..."}}`},
		{"write",
			agyEvent("PreToolUse", 2, "write_file", map[string]string{"Path": "/work/repo/a.go", "Content": "package a\n"}, nil),
			`{"hook_event_name":"BeforeTool","tool_name":"write_file","tool_input":{"file_path":"/work/repo/a.go","content":"package a\n"}}`,
			`{"hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"file_path":"/work/repo/a.go","content":"package a\n"}}`},
		{"edit",
			agyEvent("PreToolUse", 2, "edit_file", map[string]string{"Path": "/work/repo/a.go", "Target": "old()", "Replacement": "new()"}, nil),
			`{"hook_event_name":"BeforeTool","tool_name":"replace","tool_input":{"file_path":"/work/repo/a.go","old_string":"old()","new_string":"new()"}}`,
			`{"hook_event_name":"PreToolUse","tool_name":"Edit","tool_input":{"file_path":"/work/repo/a.go","old_string":"old()","new_string":"new()"}}`},
	}
	type view struct{ Event, Tool, Cmd, Path, Content, Old, New string }
	see := func(ev *ToolEvent) view {
		ti := ev.ToolInput
		return view{ev.HookEventName, ev.ToolName, ti.Command, ti.FilePath, ti.Content, ti.OldString, ti.NewString}
	}
	for _, c := range cases {
		a, g, cl := mustParse(t, string(c.agy)), mustParse(t, c.gemini), mustParse(t, c.claude)
		if see(a) != see(cl) || see(g) != see(cl) {
			t.Errorf("%s:\n agy    %+v\n gemini %+v\n claude %+v", c.name, see(a), see(g), see(cl))
		}
		if a.Dialect != DialectAgy || g.Dialect != DialectGemini || cl.Dialect != "" {
			t.Errorf("%s: dialects %q %q %q", c.name, a.Dialect, g.Dialect, cl.Dialect)
		}
	}
}

// muxcode:control
// TestParseToolEvent_ClaudeAndCodexUnchanged is the control for the dialect
// folding: every recorded Codex fixture and a Claude event still parse as
// neither agy nor gemini, with no agy context.
func TestParseToolEvent_ClaudeAndCodexUnchanged(t *testing.T) {
	fixtures, _ := filepath.Glob(filepath.Join("testdata", "codex-hooks", "*.json"))
	if len(fixtures) == 0 {
		t.Fatal("no Codex fixtures found under testdata/codex-hooks")
	}
	inputs := []string{`{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":"x","exit_code":0}}`}
	for _, f := range fixtures {
		data, _ := os.ReadFile(f)
		inputs = append(inputs, string(data))
	}
	for _, in := range inputs {
		ev, err := ParseToolEvent([]byte(in))
		if err != nil {
			continue
		}
		if ev.Dialect != "" || ev.Agy != nil || IsAgyHookPayload([]byte(in)) {
			t.Errorf("parsed as %q (agy context %v): %.80s", ev.Dialect, ev.Agy, in)
		}
	}
}

// A relative agy path resolves against the agent's cwd, else its first
// workspace path — never the hook's own directory.
func TestParseAgyEvent_ResolvesRelativePath(t *testing.T) {
	ev := mustParse(t, string(agyEvent("PreToolUse", 2, "write_file", map[string]string{"Path": "pkg/a.go"}, nil)))
	if ev.ToolInput.FilePath != "/work/repo/pkg/a.go" || ev.AgyWorkDir() != "/work/repo" {
		t.Errorf("path %q workdir %q", ev.ToolInput.FilePath, ev.AgyWorkDir())
	}
	ev = mustParse(t, string(agyEvent("PreToolUse", 2, "write_file", map[string]string{"Path": "a.go"}, map[string]any{"cwd": "", "workspacePaths": []string{"/ws"}})))
	if ev.ToolInput.FilePath != "/ws/a.go" {
		t.Errorf("workspace fallback path %q", ev.ToolInput.FilePath)
	}
}

// Each agy stdin key appears in hook_agy.go alone: no other non-test Go file
// or hook script names one.
func TestAgyFieldNamesIsolated(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	module := filepath.Dir(filepath.Dir(thisFile))
	repo := filepath.Dir(filepath.Dir(module))
	keys := []string{`"CommandLine"`, `"Replacement"`, `"toolCall"`, `"stepIdx"`, `"conversationId"`, `"workspacePaths"`}
	sawOwner := false
	check := func(path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		for _, k := range keys {
			if !strings.Contains(string(data), k) {
				continue
			}
			if filepath.Base(path) == "hook_agy.go" {
				sawOwner = true
				continue
			}
			t.Errorf("%s names agy field %s outside hook_agy.go", path, k)
		}
	}
	_ = filepath.WalkDir(module, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			check(path)
		}
		return nil
	})
	scripts, _ := filepath.Glob(filepath.Join(repo, "scripts", "muxcode-*.sh"))
	for _, s := range scripts {
		check(s)
	}
	if !sawOwner || len(scripts) == 0 {
		t.Fatalf("walk missed hook_agy.go (%v) or the hook scripts (%d)", sawOwner, len(scripts))
	}
}

// agyTranscript writes a transcript holding the given result steps (index →
// exit code) after a planner step that issued them.
func agyTranscript(t *testing.T, results map[int]int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	lines := []string{`{"step_index":0,"type":"USER_INPUT","content":"build it"}`, `{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[]}`}
	for step, code := range results {
		line, _ := json.Marshal(map[string]any{
			"step_index": step, "type": "GENERIC", "status": "DONE", "exit_code": code,
			"content": "Created At: x Completed At: y Command exited with code N. Command output: out-" + string(rune('0'+step)),
		})
		lines = append(lines, string(line))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func agyBusSession(t *testing.T) string {
	t.Helper()
	useTempBusDir(t)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	return "test-agy-pending"
}

func recordAgy(t *testing.T, session string, step int, cmd, transcript, conversation, errText string) {
	t.Helper()
	ev := mustParse(t, string(agyEvent("PostToolUse", step, "run_command", map[string]string{"CommandLine": cmd},
		map[string]any{"transcriptPath": transcript, "conversationId": conversation, "error": errText})))
	if err := RecordAgyPending(session, "build", ev); err != nil {
		t.Fatal(err)
	}
}

// PostToolUse writes no row and reads no transcript; the next PreInvocation,
// with the result steps on disk, resolves each call once — exit 0 a success
// row, exit 1 a failure row (control) — whatever the payload's error says.
func TestAgyPending_ResolvesAtPreInvocationOnce(t *testing.T) {
	session := agyBusSession(t)
	transcript := filepath.Join(t.TempDir(), "absent.jsonl")
	reads := 0
	orig := agyStepLookup
	agyStepLookup = func(p string, s int) (string, string, bool) { reads++; return AgyResultStep(p, s) }
	t.Cleanup(func() { agyStepLookup = orig })

	recordAgy(t, session, 2, "./build.sh", transcript, "conv-1", "exit status 1")
	recordAgy(t, session, 4, "./build.sh --again", transcript, "conv-1", "")
	if reads != 0 {
		t.Errorf("PostToolUse read the transcript %d time(s)", reads)
	}
	if _, err := os.Stat(filepath.Join(BusDir(session), "build-history.jsonl")); err == nil {
		t.Error("PostToolUse wrote a history row")
	}
	if got := ResolveAgyPending(session, "build", "conv-1", false); len(got) != 0 {
		t.Fatalf("resolved %d with no result steps on disk", len(got))
	}

	real := agyTranscript(t, map[int]int{2: 0, 4: 1})
	if err := os.Rename(real, transcript); err != nil {
		t.Fatal(err)
	}
	got := ResolveAgyPending(session, "build", "conv-1", false)
	if len(got) != 2 {
		t.Fatalf("resolved %d, want 2", len(got))
	}
	want := map[string]string{"./build.sh": "success", "./build.sh --again": "failure"}
	for _, ev := range got {
		if o := HookOutcome(ev.GetExitCode()); o != want[ev.ToolInput.Command] {
			t.Errorf("%s: outcome %s, want %s", ev.ToolInput.Command, o, want[ev.ToolInput.Command])
		}
		ProcessBashHook(session, "build", ev)
	}
	rows, _ := os.ReadFile(filepath.Join(BusDir(session), "build-history.jsonl"))
	if !strings.Contains(string(rows), `"outcome":"success"`) || !strings.Contains(string(rows), `"outcome":"failure"`) {
		t.Errorf("history rows = %s", rows)
	}
	if again := ResolveAgyPending(session, "build", "conv-1", true); len(again) != 0 {
		t.Errorf("a resolved call resolved again: %d", len(again))
	}
}

// muxcode:control
// TestAgyPending_StopDropsUnresolvedWithRow is the control that Stop never
// guesses: a call with no result step resolves to nothing, leaves a lifecycle
// row naming it, and is gone; another conversation's call is kept.
func TestAgyPending_StopDropsUnresolvedWithRow(t *testing.T) {
	session := agyBusSession(t)
	transcript := agyTranscript(t, map[int]int{})
	recordAgy(t, session, 6, "./build.sh", transcript, "conv-1", "")
	recordAgy(t, session, 8, "./build.sh other", transcript, "conv-2", "")

	if got := ResolveAgyPending(session, "build", "conv-1", true); len(got) != 0 {
		t.Fatalf("Stop resolved %d unresolvable call(s)", len(got))
	}
	log, _ := os.ReadFile(LifecycleLogPath(session))
	if !strings.Contains(string(log), "agy-call-unresolved") || !strings.Contains(string(log), "step 6") {
		t.Errorf("no agy-call-unresolved row naming step 6: %s", log)
	}
	left, _, _ := readAgyPending(agyPendingPath(session, "build"))
	if len(left) != 1 || left[0].Conversation != "conv-2" {
		t.Errorf("pending after Stop = %+v, want only conv-2's call", left)
	}
}

// With nothing pending, neither hook reads a transcript; with a call pending,
// it reads one (control).
func TestAgyPending_NothingPendingReadsNothing(t *testing.T) {
	session := agyBusSession(t)
	reads := 0
	orig := agyStepLookup
	agyStepLookup = func(p string, s int) (string, string, bool) { reads++; return "", "", false }
	t.Cleanup(func() { agyStepLookup = orig })

	ResolveAgyPending(session, "build", "conv-1", false)
	ResolveAgyPending(session, "build", "conv-1", true)
	if reads != 0 {
		t.Errorf("read the transcript %d time(s) with nothing pending", reads)
	}
	recordAgy(t, session, 2, "./build.sh", "/tmp/t.jsonl", "conv-1", "")
	ResolveAgyPending(session, "build", "conv-1", false)
	if reads != 1 {
		t.Errorf("reads with one call pending = %d, want 1", reads)
	}
}

// A resolved call keeps the provenance its PreToolUse recorded: the key the
// guard records under is the key the resolved event looks up, and the
// recorded file is there to read. ToolUseID stays empty, for the witness.
func TestAgyPending_KeepsRunProvenance(t *testing.T) {
	session := agyBusSession(t)
	pre := mustParse(t, string(agyEvent("PreToolUse", 2, "run_command", map[string]string{"CommandLine": "go test ./..."}, nil)))
	key := pre.ProvenanceKey()
	if key == "" {
		t.Fatal("agy PreToolUse event has no provenance key")
	}
	RecordRunProvenance(session, "test", pre)
	if _, err := os.Stat(runProvenancePath(session, key)); err != nil {
		t.Fatalf("no provenance recorded under %q: %v", key, err)
	}

	transcript := agyTranscript(t, map[int]int{2: 0})
	ev := mustParse(t, string(agyEvent("PostToolUse", 2, "run_command", map[string]string{"CommandLine": "go test ./..."},
		map[string]any{"transcriptPath": transcript})))
	if err := RecordAgyPending(session, "test", ev); err != nil {
		t.Fatal(err)
	}
	got := ResolveAgyPending(session, "test", "conv-1", false)
	if len(got) != 1 {
		t.Fatalf("resolved %d, want 1", len(got))
	}
	if got[0].ProvenanceKey() != key || got[0].ToolUseID != "" {
		t.Errorf("resolved key %q (want %q), ToolUseID %q (want empty)", got[0].ProvenanceKey(), key, got[0].ToolUseID)
	}
}

// muxcode:control
// TestAgyPending_UnwritableWithholdsNoReplay is the control that a resolved
// call fires once: while the pending file cannot be rewritten, nothing is
// returned and the call stays; once it can, it resolves exactly once.
func TestAgyPending_UnwritableWithholdsNoReplay(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	session := agyBusSession(t)
	transcript := agyTranscript(t, map[int]int{2: 0, 4: 0})
	recordAgy(t, session, 2, "./build.sh", transcript, "conv-1", "")
	recordAgy(t, session, 4, "./build.sh again", transcript, "conv-1", "")
	dir := filepath.Dir(agyPendingPath(session, "build"))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	if got := ResolveAgyPending(session, "build", "conv-1", false); len(got) != 0 {
		t.Errorf("returned %d call(s) it could not remove from the pending file", len(got))
	}
	if calls, _, _ := readAgyPending(agyPendingPath(session, "build")); len(calls) != 2 {
		t.Errorf("pending calls after a failed rewrite = %d, want 2", len(calls))
	}
	os.Chmod(dir, 0o755)
	if got := ResolveAgyPending(session, "build", "conv-1", false); len(got) != 2 {
		t.Errorf("resolved %d once writable, want 2", len(got))
	}
	if got := ResolveAgyPending(session, "build", "conv-1", false); len(got) != 0 {
		t.Errorf("replayed %d call(s)", len(got))
	}
}

// muxcode:control
// TestAgyPending_ReadErrorKeepsQueue is the control that a pending file which
// cannot be read is not taken for an empty queue: nothing resolves, the file
// is not rewritten, and once readable its calls still resolve.
func TestAgyPending_ReadErrorKeepsQueue(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	session := agyBusSession(t)
	transcript := agyTranscript(t, map[int]int{2: 0})
	recordAgy(t, session, 2, "./build.sh", transcript, "conv-1", "")
	path := agyPendingPath(session, "build")
	before := mustReadBytes(t, path)
	if err := os.Chmod(path, 0o200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })

	for _, final := range []bool{false, true} {
		if got := ResolveAgyPending(session, "build", "conv-1", final); len(got) != 0 {
			t.Errorf("final=%v: resolved %d from an unreadable file", final, len(got))
		}
	}
	os.Chmod(path, 0o644)
	if got := mustReadBytes(t, path); string(got) != string(before) {
		t.Errorf("unreadable pending file was rewritten: %q", got)
	}
	if got := ResolveAgyPending(session, "build", "conv-1", false); len(got) != 1 {
		t.Errorf("resolved %d once readable, want 1", len(got))
	}
}

// A line that does not parse as a pending call is kept verbatim through a
// rewrite, never dropped.
func TestAgyPending_UnparsedLinesKept(t *testing.T) {
	session := agyBusSession(t)
	transcript := agyTranscript(t, map[int]int{2: 0})
	recordAgy(t, session, 2, "./build.sh", transcript, "conv-1", "")
	recordAgy(t, session, 9, "./build.sh later", transcript, "conv-1", "")
	path := agyPendingPath(session, "build")
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("{ torn line\n")
	f.Close()

	if got := ResolveAgyPending(session, "build", "conv-1", false); len(got) != 1 {
		t.Fatalf("resolved %d, want 1", len(got))
	}
	calls, unparsed, err := readAgyPending(path)
	if err != nil || len(calls) != 1 || calls[0].Step != 9 || len(unparsed) != 1 || unparsed[0] != "{ torn line" {
		t.Errorf("after rewrite: calls %+v unparsed %q err %v", calls, unparsed, err)
	}
}

func mustReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A result step is read only when it is a GENERIC result with an exit code.
func TestAgyResultStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	_ = os.WriteFile(path, []byte(strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE"}`,
		`{"step_index":2,"type":"GENERIC","exit_code":1,"content":"Created At: a Command exited with code 1. Command output: boom"}`,
		`{"step_index":3,"type":"GENERIC","content":"no code"}`,
	}, "\n")), 0o644)
	if code, out, ok := AgyResultStep(path, 2); !ok || code != "1" || out != "boom" {
		t.Errorf("step 2 = %q %q %v", code, out, ok)
	}
	for _, step := range []int{1, 3, 9} {
		if _, _, ok := AgyResultStep(path, step); ok {
			t.Errorf("step %d read as a result", step)
		}
	}
}

// The guard refuses a prohibited shell command and a review-role source write
// arriving in either dialect, and passes the permitted counterparts (control).
func TestGuardDecision_BothDialects(t *testing.T) {
	repo, _ := filepath.Abs(filepath.Join("..", "..", ".."))
	src := filepath.Join(repo, "tools", "muxcode", "bus", "hook.go")
	shell := func(dialect, cmd string) *ToolEvent {
		if dialect == DialectAgy {
			return mustParse(t, string(agyEvent("PreToolUse", 1, "run_command", map[string]string{"CommandLine": cmd}, nil)))
		}
		in, _ := json.Marshal(map[string]any{"hook_event_name": "BeforeTool", "tool_name": "run_shell_command", "tool_input": map[string]string{"command": cmd}})
		return mustParse(t, string(in))
	}
	write := func(dialect string) *ToolEvent {
		if dialect == DialectAgy {
			return mustParse(t, string(agyEvent("PreToolUse", 1, "edit_file", map[string]string{"Path": src, "Target": "a", "Replacement": "b"}, nil)))
		}
		in, _ := json.Marshal(map[string]any{"hook_event_name": "BeforeTool", "tool_name": "replace", "tool_input": map[string]string{"file_path": src, "old_string": "a", "new_string": "b"}})
		return mustParse(t, string(in))
	}
	for _, d := range []string{DialectAgy, DialectGemini} {
		if dec := GuardDecisionFor("edit", shell(d, "git push origin main")); dec == nil || !dec.Blocked {
			t.Errorf("%s: edit's git push not refused", d)
		}
		if dec := GuardDecisionFor("edit", shell(d, "ls -la")); dec != nil && dec.Blocked {
			t.Errorf("%s: edit's ls refused: %s", d, dec.Reason)
		}
		if dec := GuardDecisionFor("review", write(d)); dec == nil || !dec.Blocked || dec.Path == "" {
			t.Errorf("%s: review's source write not refused as role-write-refused: %+v", d, dec)
		}
		if dec := GuardDecisionFor("edit", write(d)); dec != nil && dec.Blocked {
			t.Errorf("%s: edit's source write refused: %s", d, dec.Reason)
		}
	}
}

func TestGuardDenyShapes(t *testing.T) {
	var got map[string]string
	if err := json.Unmarshal([]byte(FormatAgyGuardDeny("no")), &got); err != nil || got["decision"] != "deny" || got["reason"] != "no" {
		t.Errorf("agy deny = %s", FormatAgyGuardDeny("no"))
	}
	if stderr, code := GeminiGuardDeny("no"); code != 2 || !strings.Contains(stderr, "no") {
		t.Errorf("gemini deny = %q, %d", stderr, code)
	}
}
