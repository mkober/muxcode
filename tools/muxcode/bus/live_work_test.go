package bus

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLiveBackgroundWork pins what counts as a role's live work for the idle
// rescue's gate (MUX-240): its own running proc whose pid is alive, and a spawn
// worker it started that is starting or running. A graph worker (RunID set) is
// the executor's and does not count, nor does a finished worker, a dead proc,
// or work another role owns — the negative controls, so a gate that counted
// everything cannot pass.
func TestLiveBackgroundWork(t *testing.T) {
	useTempBusDir(t)
	stubShellProbe(t, false, 0, nil, "", nil)
	const session = "live-work"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	if got := LiveBackgroundWork(session, "build"); got != "" {
		t.Fatalf("no registries: got %q", got)
	}

	spawns := func(entries ...SpawnEntry) {
		t.Helper()
		if err := WriteSpawnEntries(session, entries); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name  string
		entry SpawnEntry
		live  bool
	}{
		{"a running spawn the role started", SpawnEntry{ID: "s1", SpawnRole: "spawn-s1", Owner: "build", Status: "running"}, true},
		{"a starting spawn the role started", SpawnEntry{ID: "s2", SpawnRole: "spawn-s2", Owner: "build", Status: "starting"}, true},
		{"a graph worker (RunID set)", SpawnEntry{ID: "s3", SpawnRole: "spawn-s3", Owner: "build", Status: "running", RunID: "run-1"}, false},
		{"a completed spawn", SpawnEntry{ID: "s4", SpawnRole: "spawn-s4", Owner: "build", Status: "completed"}, false},
		{"another role's spawn", SpawnEntry{ID: "s5", SpawnRole: "spawn-s5", Owner: "test", Status: "running"}, false},
	} {
		spawns(c.entry)
		got := LiveBackgroundWork(session, "build")
		if (got != "") != c.live || (c.live && !strings.Contains(got, "spawn "+c.entry.ID)) {
			t.Errorf("%s: LiveBackgroundWork = %q, want live=%v", c.name, got, c.live)
		}
	}
	spawns()

	procs := func(entries ...ProcEntry) {
		t.Helper()
		if err := WriteProcEntries(session, entries); err != nil {
			t.Fatal(err)
		}
	}
	alive := ProcEntry{ID: "p1", PID: os.Getpid(), Command: "sleep 600", Owner: "build", Status: "running", StartedAt: time.Now().Unix()}
	procs(alive)
	if got := LiveBackgroundWork(session, "build"); !strings.Contains(got, "proc p1") || !strings.Contains(got, "sleep 600") {
		t.Errorf("a running proc with a live pid: got %q", got)
	}
	secretProc := alive
	secretProc.Command = "curl -H 'Authorization: Bearer sk-live-4f9a8b7c6d5e' https://x"
	procs(secretProc)
	if got := LiveBackgroundWork(session, "build"); !strings.Contains(got, "proc p1") || strings.Contains(got, "sk-live-4f9a8b7c6d5e") {
		t.Errorf("a proc's credentials must be scrubbed: got %q", got)
	}
	exited := alive
	exited.Status = "exited"
	dead := alive
	dead.PID = 0
	other := alive
	other.Owner = "test"
	for name, p := range map[string]ProcEntry{"an exited proc": exited, "a proc whose pid is dead": dead, "another role's proc": other} {
		procs(p)
		if got := LiveBackgroundWork(session, "build"); got != "" {
			t.Errorf("%s counted as live work: %q", name, got)
		}
	}
}

// snapshotShell is a Claude Bash-call shell as ps lists it (MUX-253 Phase 1),
// running cmd through its eval.
func snapshotShell(pid, ppid int, cmd string) string {
	return fmt.Sprintf("%d %d /bin/bash -c source /home/u/.claude/shell-snapshots/snapshot-bash-1-abc.sh 2>/dev/null || true && \\builtin shopt -u extglob 2>/dev/null || true && { \\builtin unalias -- 'which'; } >/dev/null 2>&1 || true && eval %s < /dev/null && pwd -P >| /tmp/claude-d572-cwd", pid, ppid, cmd)
}

// shellTree is a pane (pid 100) running claude (200) with its MCP servers and
// caffeinate — children that are not work — plus the given extra lines.
func shellTree(extra ...string) string {
	lines := []string{
		"100 1 -bash",
		"200 100 claude --agent git-manager --agents {}",
		"300 200 /opt/homebrew/bin/uv tool uvx mcp-proxy-for-aws-cli==1.7.0",
		"301 300 /usr/bin/python3 /home/u/.cache/uv/bin/mcp-proxy",
		"302 200 npm exec firebase-tools@latest mcp",
		"303 200 caffeinate -i -t 300",
		"900 1 " + strings.TrimPrefix(snapshotShell(0, 0, `'sleep 600'`), "0 0 "), // another agent's shell
	}
	return strings.Join(append(lines, extra...), "\n")
}

// MUX-253 Phase 2: a work shell is named, the listener alone is not, both name
// the work shell, MCP servers and caffeinate never count, and a pane with no
// claude under it is unreadable rather than idle.
func TestBackgroundShellUnder(t *testing.T) {
	listener := snapshotShell(400, 200, `'muxcode inbox --poll --loop'`) + "\n401 400 muxcode inbox --poll --loop"
	work := snapshotShell(500, 200, `'gh pr checks 294 --watch; echo '"'"'done'"'"''`) + "\n501 500 gh pr checks 294 --watch"
	for _, c := range []struct {
		name, ps, want string
	}{
		{"a work shell", shellTree(work), "shell pid 500: gh pr checks 294 --watch; echo 'done'"},
		{"the listener alone", shellTree(listener), ""},
		{"listener and work shell", shellTree(listener, work), "shell pid 500: gh pr checks 294 --watch; echo 'done'"},
		{"no shells — MCP servers and caffeinate only", shellTree(), ""},
		{"claude under a wrapper shell", strings.Replace(shellTree(work), "200 100 claude", "150 100 /bin/sh -c x\n200 150 claude", 1), "shell pid 500: gh pr checks 294 --watch; echo 'done'"},
	} {
		got, err := backgroundShellUnder(c.ps, 100)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	// A pane that exec'd claude: the pane process is claude itself.
	if got, err := backgroundShellUnder(shellTree(work), 200); err != nil || got != "shell pid 500: gh pr checks 294 --watch; echo 'done'" {
		t.Errorf("claude as the pane's own process: got %q, %v", got, err)
	}
	if got, err := backgroundShellUnder(shellTree(listener), 200); err != nil || got != "" {
		t.Errorf("control: claude as the pane's own process, listener alone: got %q, %v", got, err)
	}
	if got, err := backgroundShellUnder("100 1 -bash\n200 100 codex --no-alt-screen", 100); err == nil {
		t.Errorf("no claude under the pane: got %q with no error — it must be unreadable, not idle", got)
	}
}

// stubShellProbe replaces the probe's three reads for one test.
func stubShellProbe(t *testing.T, isClaude bool, panePID int, paneErr error, ps string, psErr error) *int {
	t.Helper()
	psCalls := 0
	oldClaude, oldPane, oldPS := shellProbeIsClaude, shellProbePanePID, shellProbePS
	shellProbeIsClaude = func(string) bool { return isClaude }
	shellProbePanePID = func(string, string) (int, error) { return panePID, paneErr }
	shellProbePS = func() (string, error) { psCalls++; return ps, psErr }
	t.Cleanup(func() { shellProbeIsClaude, shellProbePanePID, shellProbePS = oldClaude, oldPane, oldPS })
	return &psCalls
}

// ClaudeBackgroundShell reports an unreadable tree as an error, never as no
// work; a non-Claude provider reads nothing.
func TestClaudeBackgroundShell(t *testing.T) {
	work := shellTree(snapshotShell(500, 200, `'sleep 600'`))
	stubShellProbe(t, true, 100, nil, work, nil)
	if got, err := ClaudeBackgroundShell("s", "commit"); err != nil || got != "shell pid 500: sleep 600" {
		t.Errorf("work shell: %q, %v", got, err)
	}
	stubShellProbe(t, true, 100, nil, "", errors.New("ps: operation not permitted"))
	if _, err := ClaudeBackgroundShell("s", "commit"); err == nil || !strings.Contains(err.Error(), "process table") {
		t.Errorf("ps failure: want an unreadable error, got %v", err)
	}
	stubShellProbe(t, true, 0, errors.New("no such pane"), work, nil)
	if _, err := ClaudeBackgroundShell("s", "commit"); err == nil || !strings.Contains(err.Error(), "pane pid") {
		t.Errorf("pane lookup failure: want an unreadable error, got %v", err)
	}
	secret := shellTree(snapshotShell(500, 200, `'curl -H "Authorization: Bearer sk-live-4f9a8b7c6d5e" https://x/?token=abcd1234efgh'`))
	stubShellProbe(t, true, 100, nil, secret, nil)
	got, err := ClaudeBackgroundShell("s", "commit")
	if err != nil || !strings.HasPrefix(got, "shell pid 500: curl") || strings.Contains(got, "sk-live-4f9a8b7c6d5e") || strings.Contains(got, "abcd1234efgh") {
		t.Errorf("credentials in a work shell must be scrubbed, the shell still named: %q, %v", got, err)
	}
	calls := stubShellProbe(t, false, 100, nil, work, nil)
	if got, err := ClaudeBackgroundShell("s", "build"); got != "" || err != nil || *calls != 0 {
		t.Errorf("non-Claude provider: %q, %v, %d ps reads — want none", got, err, *calls)
	}
}

// MUX-270 review: a snapshot reads the process table once however many roles
// it judges, each role still classified on its own pane; a new snapshot reads
// it afresh.
func TestLiveWorkSnapshot_OneProcessTableForManyRoles(t *testing.T) {
	useTempBusDir(t)
	work := shellTree(snapshotShell(500, 200, `'sleep 600'`))
	calls := stubShellProbe(t, true, 100, nil, work, nil)
	snap := NewLiveWorkSnapshot("s")
	for _, role := range []string{"build", "test", "review"} {
		if got, err := snap.Detail(role); err != nil || got != "shell pid 500: sleep 600" {
			t.Errorf("%s: %q, %v", role, got, err)
		}
	}
	if *calls != 1 {
		t.Errorf("one snapshot over three roles read the process table %d times, want 1", *calls)
	}
	if _, err := NewLiveWorkSnapshot("s").Detail("build"); err != nil || *calls != 2 {
		t.Errorf("a new snapshot must read afresh: %d reads, %v", *calls, err)
	}
}

// MUX-253 Phase 3: diagnose lists the live shell on the in-flight task, in
// JSON and text; with no shell the field and the line are absent.
func TestDiagnoseInFlightTaskNamesLiveShell(t *testing.T) {
	useTempBusDir(t)
	const session = "live-work-diag"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	if err := CreateTask(session, NewMessage("edit", "commit", "request", "commit", "ship it", ""), 600); err != nil {
		t.Fatal(err)
	}
	stubShellProbe(t, true, 100, nil, shellTree(snapshotShell(500, 200, `'sleep 600'`)), nil)
	tasks := CollectInFlightTasks(session, "commit")
	if len(tasks) != 1 || tasks[0].LiveWork != "shell pid 500: sleep 600" {
		t.Fatalf("in-flight tasks %+v: want the shell as LiveWork", tasks)
	}
	out := StripANSI(FormatDiagnosticReport(&DiagnosticReport{Role: "commit", Session: session, InFlightTasks: tasks}))
	if !strings.Contains(out, "In-flight tasks: 1") || !strings.Contains(out, "waiting on live background work: shell pid 500: sleep 600") {
		t.Errorf("text report does not list the shell on the task:\n%s", out)
	}

	stubShellProbe(t, true, 100, nil, shellTree(), nil)
	tasks = CollectInFlightTasks(session, "commit")
	if len(tasks) != 1 || tasks[0].LiveWork != "" {
		t.Errorf("control: no shell, yet LiveWork = %+v", tasks)
	}
	if out := StripANSI(FormatDiagnosticReport(&DiagnosticReport{Role: "commit", InFlightTasks: tasks})); strings.Contains(out, "waiting on live background work") {
		t.Errorf("control: a waiting line with no live work:\n%s", out)
	}
}

// MUX-270 review: a background command that outlived its task — no task in
// flight, the request only unread or unanswered — is still live work on the
// report, so diagnose agrees with the watchdog and offers no kill. Control:
// no shell, and the kill road is back.
func TestDiagnoseLiveWorkWithNoInFlightTask(t *testing.T) {
	useTempBusDir(t)
	const session = "live-work-expired"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	stubShellProbe(t, true, 100, nil, shellTree(snapshotShell(500, 200, `'bash scripts/test-x.sh'`)), nil)
	report := CollectEvidenceWith(session, "commit", TmuxServerEvidence{})
	report.AgentState.Provider = "claude"
	if len(report.InFlightTasks) != 0 || report.LiveWork != "shell pid 500: bash scripts/test-x.sh" {
		t.Fatalf("no task in flight: tasks %+v, LiveWork %q — want the shell on the report", report.InFlightTasks, report.LiveWork)
	}
	if got := wedgedRemedy(&report); !strings.Contains(got, "long job") || strings.Contains(got, "muxcode kill") {
		t.Errorf("remedy with live work and no task = %q, want a long job and no kill", got)
	}
	if out := StripANSI(FormatDiagnosticReport(&report)); !strings.Contains(out, "Live background work: shell pid 500") {
		t.Errorf("text report does not name the live work:\n%s", out)
	}

	stubShellProbe(t, true, 100, nil, shellTree(), nil)
	report = CollectEvidenceWith(session, "commit", TmuxServerEvidence{})
	report.AgentState.Provider = "claude"
	if report.LiveWork != "" {
		t.Errorf("control: no shell, yet LiveWork = %q", report.LiveWork)
	}
	if got := wedgedRemedy(&report); !strings.Contains(got, "muxcode kill commit") {
		t.Errorf("control: with no live work the kill road must stand, got %q", got)
	}
}

// LiveBackgroundWork asks the shell probe after both registries: a Claude
// agent's work shell is live work, its listener alone is not, and an
// unreadable tree reads as no work, as before (MUX-253).
func TestLiveBackgroundWork_ClaudeShell(t *testing.T) {
	useTempBusDir(t)
	const session = "live-work-shell"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	stubShellProbe(t, true, 100, nil, shellTree(snapshotShell(500, 200, `'sleep 600'`)), nil)
	if got := LiveBackgroundWork(session, "commit"); got != "shell pid 500: sleep 600" {
		t.Errorf("work shell: got %q", got)
	}
	stubShellProbe(t, true, 100, nil, shellTree(snapshotShell(400, 200, `'muxcode inbox --poll --loop'`)), nil)
	if got := LiveBackgroundWork(session, "commit"); got != "" {
		t.Errorf("listener alone counted as live work: %q", got)
	}
	stubShellProbe(t, true, 100, nil, "", errors.New("ps failed"))
	if got := LiveBackgroundWork(session, "commit"); got != "" {
		t.Errorf("unreadable tree counted as live work: %q", got)
	}
}
