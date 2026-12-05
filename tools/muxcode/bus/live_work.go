package bus

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// LiveBackgroundWork names the first live background work role owns — a
// running `muxcode proc` whose process is alive, a spawn worker it started
// that is still starting or running, or a Claude background shell other than
// its inbox listener (ClaudeBackgroundShell, MUX-253) — or "" when it owns
// none. The daemon's idle rescue asks it before re-queuing an idle role's
// request or telling its requester it never answered: a role at its prompt
// while its own work runs is waiting on that work, not ignoring the request
// (MUX-240). Graph workers (RunID set) are not counted: their tasks are the
// executor's (GraphOwnsTask). Unreadable registries, and a process table that
// cannot be read, read as no work, as before. The answer reaches lifecycle
// logs and diagnose output, so a command in it is scrubbed (ScrubForRole): a
// `curl -H 'Authorization: Bearer …'` must not leak through the report.
func LiveBackgroundWork(session, role string) string {
	work, _ := LiveBackgroundWorkDetail(session, role)
	return work
}

// LiveBackgroundWorkDetail is LiveBackgroundWork with the shell probe's read
// failure: unreadable is non-nil only when no work was found and the process
// tree could not be read, so "" then means unknown rather than none.
func LiveBackgroundWorkDetail(session, role string) (work string, unreadable error) {
	window := WindowForRole(role)
	if procs, err := ReadProcEntries(session); err == nil {
		for _, p := range procs {
			if p.Status == "running" && WindowForRole(p.Owner) == window && CheckProcAlive(p.PID) {
				cmd, _ := ScrubForRole(role, p.Command)
				return fmt.Sprintf("proc %s (pid %d: %s)", p.ID, p.PID, cmd), nil
			}
		}
	}
	if spawns, err := ReadSpawnEntries(session); err == nil {
		for _, s := range spawns {
			if (s.Status == "starting" || s.Status == "running") && s.RunID == "" && WindowForRole(s.Owner) == window {
				return fmt.Sprintf("spawn %s (%s)", s.ID, s.SpawnRole), nil
			}
		}
	}
	return ClaudeBackgroundShell(session, role)
}

// ClaudeBackgroundShell names the first Claude background shell the role's
// agent holds other than its inbox listener — "shell pid <n>: <command>" — or
// "" when it holds none or its provider is not Claude. It reads the process
// tree (MUX-253 Decision 1): Claude runs each Bash call as a direct child of
// the `claude` process, `bash -c source ~/.claude/shell-snapshots/… eval
// '<command>' …`, and nothing else Claude starts (MCP servers, caffeinate) has
// that shape. A foreground call has it too, so the answer means background
// work only when the agent is idle at its prompt — the rescue's case. An error
// says the tree could not be read: no pane pid, no process table, or no claude
// process under the pane. The command is scrubbed (ScrubForRole) after the
// listener is classified, so redaction cannot hide or fake the listener.
func ClaudeBackgroundShell(session, role string) (string, error) {
	if !shellProbeIsClaude(role) {
		return "", nil
	}
	pane, err := shellProbePanePID(session, role)
	if err != nil {
		return "", fmt.Errorf("pane pid for %s: %w", role, err)
	}
	ps, err := shellProbePS()
	if err != nil {
		return "", fmt.Errorf("process table: %w", err)
	}
	shell, err := backgroundShellUnder(ps, pane)
	scrubbed, _ := ScrubForRole(role, shell)
	return scrubbed, err
}

// The probe's three reads; tests replace them.
var (
	shellProbeIsClaude = func(role string) bool { return IsClaudeTUI(ResolveProvider(role)) }
	shellProbePanePID  = func(session, role string) (int, error) {
		out, err := TmuxOutput("display-message", "-p", "-t", PaneTarget(session, role), "#{pane_pid}")
		if err != nil {
			return 0, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil || pid <= 0 {
			return 0, fmt.Errorf("pane pid %q", strings.TrimSpace(out))
		}
		return pid, nil
	}
	// shellProbePS lists every process untruncated (-ww): the eval sits far
	// into a snapshot shell's command line.
	shellProbePS = func() (string, error) {
		out, err := exec.Command("ps", "-axww", "-o", "pid=,ppid=,command=").Output()
		return string(out), err
	}
)

// backgroundShellUnder finds the claude process — the pane's own process when
// the pane exec'd it, else the first among its descendants — in ps output
// ("<pid> <ppid> <command>" per line) and names its first snapshot-shell
// child whose command is not the inbox listener.
func backgroundShellUnder(psOutput string, panePID int) (string, error) {
	children := map[int][]censusProc{}
	claude := 0
	for _, p := range parseCensus(psOutput) {
		children[p.ppid] = append(children[p.ppid], p)
		if p.pid == panePID && filepath.Base(p.argv[0]) == "claude" {
			claude = panePID
		}
	}
	for queue := []int{panePID}; len(queue) > 0 && claude == 0; queue = queue[1:] {
		for _, c := range children[queue[0]] {
			if filepath.Base(c.argv[0]) == "claude" {
				claude = c.pid
				break
			}
			queue = append(queue, c.pid)
		}
	}
	if claude == 0 {
		return "", fmt.Errorf("no claude process under pane pid %d", panePID)
	}
	for _, c := range children[claude] {
		if cmd, ok := snapshotShellCommand(c.command); ok && !runsListener(cmd) {
			return fmt.Sprintf("shell pid %d: %s", c.pid, cmd), nil
		}
	}
	return "", nil
}

// snapshotShellCommand returns the command a Claude Bash-call shell evals, or
// false when command is not such a shell. A command whose quoting cannot be
// decoded (a newline in it splits the ps line) is returned raw.
func snapshotShellCommand(command string) (string, bool) {
	if !strings.Contains(command, "/.claude/shell-snapshots/snapshot-") {
		return "", false
	}
	i := strings.Index(command, " eval ")
	if i < 0 {
		return "", false
	}
	rest := strings.TrimSpace(command[i+len(" eval "):])
	if words := shellWords(rest); len(words) > 0 {
		if cmd, ok := shellLiteral(words[0]); ok {
			return cmd, true
		}
	}
	return rest, true
}

// PaneShowsExitBanner reports whether captured pane content ends on an agent's
// exit banner that no relaunch has followed — the agent-health road's own
// definition of a dead pane (restartResumeTarget), so there is no second one.
func PaneShowsExitBanner(content string) bool {
	id, _ := restartResumeTarget(content)
	return id != ""
}
