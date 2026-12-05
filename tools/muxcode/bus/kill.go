package bus

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrKillRefused wraps every refusal KillAgent returns before any signal is
// sent, so a caller can tell "nothing was killed" from a failed kill.
var ErrKillRefused = errors.New("kill refused")

// ResumeSourceLaunchRecord is the resume id the killed process's own launch
// recorded (LaunchResumeID) — the fallback when its pane shows no exit banner.
const ResumeSourceLaunchRecord = "launch-record"

// AgentProcess is a role's agent process as the process tree proves it: a
// descendant of the role's pane whose argv[0] is the provider's CLI, never
// the pane's own process.
type AgentProcess struct {
	PID      int
	PanePID  int
	Command  string
	ResumeID string // the session its launch record says it resumes; "" when fresh or unproven
}

// The kill road's reads, signals and waits; tests replace them.
var (
	killTermWait = 5 * time.Second
	killKillWait = 5 * time.Second
	killPoll     = 100 * time.Millisecond
	killSignal   = func(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }
	killAlive    = func(pid int) bool {
		err := syscall.Kill(pid, 0)
		return err == nil || errors.Is(err, syscall.EPERM)
	}
	killPS      = func() (string, error) { return shellProbePS() }
	killPanePID = func(target string) (int, error) {
		out, err := TmuxOutput("display-message", "-p", "-t", target, "#{pane_pid}")
		if err != nil {
			return 0, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil || pid <= 0 {
			return 0, fmt.Errorf("pane pid %q", strings.TrimSpace(out))
		}
		return pid, nil
	}
	killSettle   = 2 * time.Second
	killWorking  = agentTurnProgressing
	killWindows  = TmuxListWindowNames
	killRelaunch = scrapeAndRelaunch
)

// agentTurnProgressing reports whether role's pane shows a working spinner
// that is still moving: its live tail read twice, killSettle apart, shows the
// spinner and differs. A live turn redraws its elapsed counter every second;
// a frozen TUI's last frame — often a spinner — stands still, and is exactly
// what `muxcode kill` exists for. An unreadable pane is not progressing.
func agentTurnProgressing(session, role string) bool {
	target := PaneTarget(session, role)
	claudeTUI := IsClaudeTUI(ResolveProvider(role))
	before, err := TmuxCapturePaneLines(target, 12)
	if err != nil || !paneShowsAgentWorking(paneLiveTail(before), claudeTUI) {
		return false
	}
	time.Sleep(killSettle)
	after, err := TmuxCapturePaneLines(target, 12)
	return err == nil && paneLiveTail(after) != paneLiveTail(before)
}

// FindAgentProcess proves which process is role's agent (AgentProcess) by
// reading the pane's pid and the process table; an error means no process
// could be proved, and nothing may be signalled. Its ResumeID comes only from
// a launch record naming that very pid (LaunchResumeID).
func FindAgentProcess(session, role string) (AgentProcess, error) {
	pane, err := killPanePID(ReloadTarget(session, role))
	if err != nil {
		return AgentProcess{}, fmt.Errorf("pane pid for %s: %w", role, err)
	}
	ps, err := killPS()
	if err != nil {
		return AgentProcess{}, fmt.Errorf("process table: %w", err)
	}
	p, err := agentProcessUnder(ps, pane, filepath.Base(ResolveProviderCLI(role)))
	if err != nil {
		return p, err
	}
	p.ResumeID, _ = LaunchResumeID(session, role, p.PID)
	return p, nil
}

// agentProcessUnder finds the shallowest process named cli below panePID in
// ps output ("<pid> <ppid> <command>" per line). A pane that exec'd cli
// itself is refused: killing its own process closes the pane, leaving no
// shell to relaunch into.
func agentProcessUnder(psOutput string, panePID int, cli string) (AgentProcess, error) {
	children := map[int][]censusProc{}
	for _, p := range parseCensus(psOutput) {
		if p.pid == panePID && isCLIProcess(p, cli) {
			return AgentProcess{}, fmt.Errorf("the pane's own process (pid %d) is %s — killing it would close the pane", panePID, cli)
		}
		children[p.ppid] = append(children[p.ppid], p)
	}
	for queue := []int{panePID}; len(queue) > 0; queue = queue[1:] {
		for _, c := range children[queue[0]] {
			if isCLIProcess(c, cli) {
				return AgentProcess{PID: c.pid, PanePID: panePID, Command: c.command}, nil
			}
			queue = append(queue, c.pid)
		}
	}
	return AgentProcess{}, fmt.Errorf("no %s process under pane pid %d", cli, panePID)
}

func isCLIProcess(p censusProc, cli string) bool {
	return cli != "" && len(p.argv) > 0 && filepath.Base(p.argv[0]) == cli
}

// errAgentGone is terminateAgent's answer when p was no longer the agent
// before any signal: nothing was killed, so nothing may be relaunched.
var errAgentGone = errors.New("no longer the agent process")

// terminateAgent sends SIGTERM and waits killTermWait for p to exit, then
// SIGKILL and waits killKillWait. Every signal is sent only while the process
// table still shows p itself (same pid, parent and command), so a pid the
// kernel reused is never signalled. A table that cannot be read is an error —
// never taken as proof p exited — and stops the kill before the next signal.
// It returns the last signal sent.
func terminateAgent(p AgentProcess) (string, error) {
	same, err := sameProcess(p)
	if err != nil {
		return "", fmt.Errorf("re-reading the process table before SIGTERM: %w", err)
	}
	if !same {
		return "", fmt.Errorf("pid %d: %w — it exited or was replaced since it was found", p.PID, errAgentGone)
	}
	if err := killSignal(p.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return "", fmt.Errorf("SIGTERM pid %d: %w", p.PID, err)
	}
	if waitGone(p.PID, killTermWait) {
		return "SIGTERM", nil
	}
	same, err = sameProcess(p)
	if err != nil {
		return "SIGTERM", fmt.Errorf("pid %d outlived SIGTERM and the process table cannot be re-read: %w", p.PID, err)
	}
	if !same {
		return "SIGTERM", nil
	}
	if err := killSignal(p.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return "SIGKILL", fmt.Errorf("SIGKILL pid %d: %w", p.PID, err)
	}
	if waitGone(p.PID, killKillWait) {
		return "SIGKILL", nil
	}
	return "SIGKILL", fmt.Errorf("pid %d still running %s after SIGKILL", p.PID, killKillWait)
}

func waitGone(pid int, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); ; time.Sleep(killPoll) {
		if !killAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// sameProcess reports whether the process table still shows p with its
// parent and command; an unreadable table is an error, not an answer.
func sameProcess(p AgentProcess) (bool, error) {
	ps, err := killPS()
	if err != nil {
		return false, err
	}
	for _, c := range parseCensus(ps) {
		if c.pid == p.PID {
			return c.command == p.Command && descendsFrom(ps, c.ppid, p.PanePID), nil
		}
	}
	return false, nil
}

func descendsFrom(psOutput string, pid, ancestor int) bool {
	parent := map[int]int{}
	for _, c := range parseCensus(psOutput) {
		parent[c.pid] = c.ppid
	}
	for seen := 0; pid > 1 && seen < len(parent)+1; seen++ {
		if pid == ancestor {
			return true
		}
		pid = parent[pid]
	}
	return pid == ancestor
}

// KillAgent's sources. MUXCODE_AUTO_RESUME_DISABLE governs the daemon's
// restarts only, so it sends a KillSourceDaemon kill fresh while a manual
// `muxcode kill` still resumes, as the manual `muxcode resume` does.
const (
	KillSourceManual = "manual"
	KillSourceDaemon = "daemon"
)

// KillOptions is how one kill-and-relaunch is attributed and gated.
type KillOptions struct {
	Source    string // lifecycle source: KillSourceManual or KillSourceDaemon
	Actor     string // appended to each row's detail when set
	Force     bool   // kill even a pane AgentIsWorking reads as a live turn
	Evidence  string // why, on the agent-kill row (the watchdog's signal)
	Heartbeat func() // called on every round of the relaunch waits
}

// KillAgent terminates role's agent process — SIGTERM, then SIGKILL — and
// relaunches it resume-first into the same pane: the pane's exit banner,
// else the `--resume <id>` the killed process was launched with, else fresh
// with the row saying why. It is the one road that reaches a TUI ignoring
// every keystroke (MUX-241): deliver, reload and resume all type into the
// pane.
//
// Refused, wrapping ErrKillRefused and before any signal: an unknown or
// hosted role, a role with no window, a reload or restart in progress (the
// role's reload marker, held exclusively for the whole kill and relaunch), a
// pane in a live turn (agentTurnProgressing) unless opts.Force, and a process
// FindAgentProcess cannot prove. Lifecycle rows: agent-kill (pid, command,
// evidence), then agent-killed naming the signal that ended it, or
// agent-kill-failed; the relaunch writes scrapeAndRelaunch's rows.
func KillAgent(session, role string, opts KillOptions) (AgentProcess, error) {
	if !IsKnownRole(role) {
		return AgentProcess{}, fmt.Errorf("%w: unknown role %q", ErrKillRefused, role)
	}
	if err := hostedRoleRefusal(role, "kill"); err != nil {
		return AgentProcess{}, fmt.Errorf("%w: %v", ErrKillRefused, err)
	}
	names, err := killWindows(session)
	if err != nil {
		return AgentProcess{}, fmt.Errorf("%w: cannot list windows in session %s: %v", ErrKillRefused, session, err)
	}
	if !RoleWindowPresent(names, role) {
		return AgentProcess{}, fmt.Errorf("%w: role %s has no window in session %s", ErrKillRefused, role, session)
	}
	release, err := acquireReloadMarker(session, role)
	if errors.Is(err, ErrReloadMarkerHeld) {
		return AgentProcess{}, fmt.Errorf("%w: a reload or restart of %s is in progress", ErrKillRefused, role)
	}
	if err != nil {
		return AgentProcess{}, fmt.Errorf("holding off the health sweep: %w", err)
	}
	defer release()

	if !opts.Force && killWorking(session, role) {
		return AgentProcess{}, fmt.Errorf("%w: %s's pane shows a live turn, its spinner still moving — pass --force to kill it anyway", ErrKillRefused, role)
	}
	p, err := FindAgentProcess(session, role)
	if err != nil {
		return AgentProcess{}, fmt.Errorf("%w: cannot prove %s's agent process: %v", ErrKillRefused, role, err)
	}

	by := ""
	if opts.Actor != "" {
		by = " (by " + opts.Actor + ")"
	}
	command, _ := ScrubForRole(role, p.Command)
	detail := fmt.Sprintf("%s: pid %d: %s", role, p.PID, command)
	if opts.Evidence != "" {
		detail += " — " + opts.Evidence
	}
	LogLifecycle(session, "warn", opts.Source, "agent-kill", detail+by)
	sig, err := terminateAgent(p)
	if err != nil {
		LogLifecycle(session, "error", opts.Source, "agent-kill-failed", fmt.Sprintf("%s: pid %d: %v%s", role, p.PID, err, by))
		return p, err
	}
	LogLifecycle(session, "info", opts.Source, "agent-killed", fmt.Sprintf("%s: pid %d exited on %s%s", role, p.PID, sig, by))

	mode := relaunchResume
	if AutoResumeDisabled() && opts.Source == KillSourceDaemon {
		mode = relaunchFresh
	} else if ResumeOnlyRole(role) {
		mode = relaunchResumeOnly
	}
	_, err = killRelaunch(session, role, ReloadTarget(session, role), opts.Source, opts.Actor, LaunchReasonRestart, mode, opts.Heartbeat, p.ResumeID)
	return p, err
}
