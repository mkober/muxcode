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
	return NewLiveWorkSnapshot(session).Detail(role)
}

// LiveWorkSnapshot answers LiveBackgroundWorkDetail for many roles from one
// read of each shared source — the proc and spawn registries and the process
// table — each taken on first need and kept for the snapshot's life. It is
// one sweep's view: a caller judging several roles builds one per sweep, so a
// later sweep sees fresh state. Role-specific reads (the pane pid) are not
// shared.
type LiveWorkSnapshot struct {
	session               string
	procsRead, spawnsRead bool
	procs                 []ProcEntry
	procsErr              error
	spawns                []SpawnEntry
	spawnsErr             error
	psRead                bool
	ps                    string
	psErr                 error
}

// NewLiveWorkSnapshot starts an empty snapshot of session; nothing is read
// until a role is asked about.
func NewLiveWorkSnapshot(session string) *LiveWorkSnapshot {
	return &LiveWorkSnapshot{session: session}
}

// Detail is LiveBackgroundWorkDetail for role, read from the snapshot.
func (s *LiveWorkSnapshot) Detail(role string) (work string, unreadable error) {
	window := WindowForRole(role)
	if !s.procsRead {
		s.procsRead = true
		s.procs, s.procsErr = ReadProcEntries(s.session)
	}
	if s.procsErr == nil {
		for _, p := range s.procs {
			if p.Status == "running" && WindowForRole(p.Owner) == window && CheckProcAlive(p.PID) {
				cmd, _ := ScrubForRole(role, p.Command)
				return fmt.Sprintf("proc %s (pid %d: %s)", p.ID, p.PID, cmd), nil
			}
		}
	}
	if !s.spawnsRead {
		s.spawnsRead = true
		s.spawns, s.spawnsErr = ReadSpawnEntries(s.session)
	}
	if s.spawnsErr == nil {
		for _, sp := range s.spawns {
			if (sp.Status == "starting" || sp.Status == "running") && sp.RunID == "" && WindowForRole(sp.Owner) == window {
				return fmt.Sprintf("spawn %s (%s)", sp.ID, sp.SpawnRole), nil
			}
		}
	}
	return s.claudeBackgroundShell(role)
}

// processTable is the snapshot's one process-table read.
func (s *LiveWorkSnapshot) processTable() (string, error) {
	if !s.psRead {
		s.psRead = true
		s.ps, s.psErr = shellProbePS()
	}
	return s.ps, s.psErr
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
	return NewLiveWorkSnapshot(session).claudeBackgroundShell(role)
}

// claudeBackgroundShell is ClaudeBackgroundShell on the snapshot's process
// table.
func (s *LiveWorkSnapshot) claudeBackgroundShell(role string) (string, error) {
	if !shellProbeIsClaude(role) {
		return "", nil
	}
	pane, err := shellProbePanePID(s.session, role)
	if err != nil {
		return "", fmt.Errorf("pane pid for %s: %w", role, err)
	}
	ps, err := s.processTable()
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

// backgroundShellUnder names the first snapshot shell under the pane's claude
// process (snapshotShellsUnder) whose command is not the inbox listener.
func backgroundShellUnder(psOutput string, panePID int) (string, error) {
	shells, err := snapshotShellsUnder(psOutput, panePID)
	for _, s := range shells {
		if !runsListener(s.command) {
			return fmt.Sprintf("shell pid %d: %s", s.pid, s.command), nil
		}
	}
	return "", err
}

// ClaudeShells lists every Claude Bash-call shell role's agent holds, its
// inbox listener included — what Claude's "N shells still running" indicator
// counts, read from the process tree so diagnose can tell a stale indicator
// from a live hang (MUX-241). Commands are scrubbed for role.
func ClaudeShells(session, role string) ([]string, error) {
	pane, err := shellProbePanePID(session, role)
	if err != nil {
		return nil, fmt.Errorf("pane pid for %s: %w", role, err)
	}
	ps, err := shellProbePS()
	if err != nil {
		return nil, fmt.Errorf("process table: %w", err)
	}
	shells, err := snapshotShellsUnder(ps, pane)
	var out []string
	for _, s := range shells {
		cmd, _ := ScrubForRole(role, s.command)
		out = append(out, fmt.Sprintf("pid %d: %s", s.pid, cmd))
	}
	return out, err
}

// claudeShell is one Claude Bash-call shell: its pid and the command it
// evals.
type claudeShell struct {
	pid     int
	command string
}

// snapshotShellsUnder finds the claude process — the pane's own process when
// the pane exec'd it, else the first among its descendants — in ps output
// ("<pid> <ppid> <command>" per line) and lists its snapshot-shell children.
func snapshotShellsUnder(psOutput string, panePID int) ([]claudeShell, error) {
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
		return nil, fmt.Errorf("no claude process under pane pid %d", panePID)
	}
	var shells []claudeShell
	for _, c := range children[claude] {
		if cmd, ok := snapshotShellCommand(c.command); ok {
			shells = append(shells, claudeShell{c.pid, cmd})
		}
	}
	return shells, nil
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
