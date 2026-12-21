// claude-stub is a Claude-shaped process for MUX-136's integration test
// (scripts/test-restart-definition.sh). Built into a scratch bin as `claude`,
// it is what the real launcher execs with the real flag set, so the real
// ProbeAgentDefinition runs against a real process tree — argv[0] must be
// "claude", which no shell script can be (a script's process is its
// interpreter).
//
// It behaves like the parts of Claude Code the daemon observes: prints the
// idle prompt glyph so provider idle detection reads it as alive, starts
// `muxcode inbox --poll --loop` when its system prompt tells it to (as a real
// agent does from the shared prompt) and reads its inbox each time that
// returns, prints Claude's resume banner on a bare
// --resume with no --agent, and exits on /exit (GracefulStop) or Ctrl-C
// (RestartLocalAgent), taking its listener with it.
//
// Its teardown mirrors Claude Code's exit: the TUI restores the screen — no
// prompt glyph left in the pane's last rows — and prints the resume hint, so
// the daemon's liveness heuristic reads the returning shell prompt as dead.
// A SIGKILL skips that and leaves the glyph behind; real Claude evades the
// health sweep the same way, which is why the integration test kills with
// SIGTERM. The teardown also scrolls the prompt onto the pane's bottom row:
// the heuristic reads only the last few ROWS, and a prompt left mid-screen
// with blank rows below it reads as "assume alive" — a real Claude that
// dies before its pane has filled is invisible to the sweep the same way.
//
// The exit banner's session id is read at teardown from the file named by
// CLAUDE_STUB_SESSION_FILE (MUX-126's scripts/test-edit-auto-resume.sh), so a
// test can switch between a resumable UUID and no scrapeable id without
// relaunching the pane. Absent or empty, it is "0f3a" — not a UUID, so a
// restart scrape misses and relaunches fresh, as MUX-136's test expects.
//
// A /exit waits the whole seconds named in CLAUDE_STUB_EXIT_DELAY_FILE, read
// when /exit arrives (MUX-217's scripts/test-reload-defers-dispatch.sh): a
// reload's GracefulStop then holds the reload marker that long, so a graph
// dispatch can be placed inside the stop-to-relaunch window deterministically.
// Absent, empty or 0, /exit is immediate.
//
// While the file named by CLAUDE_STUB_WEDGE_FILE holds "1", a SIGTERM draws
// the teardown and a bare "$ " shell prompt but leaves the process running —
// a pane the health sweep reads as dead with the agent still in its
// foreground (MUX-008's scripts/test-agent-restart.sh). A Ctrl-C then exits
// after the CLAUDE_STUB_EXIT_DELAY_FILE seconds, or never when that file holds
// -1; lines typed meanwhile are logged (CLAUDE_STUB_TYPED_LOG) and swallowed,
// as a dying process's stdin swallows them.
//
// A typed line's leading Escape and C-e bytes are dropped, as Claude's TUI
// absorbs them: TmuxDismissOverlay (a halt's interrupt, MUX-243) types them
// with no Enter, so they would otherwise prefix the next line, a /exit included.
//
// Every typed line is appended to the file named by CLAUDE_STUB_TYPED_LOG,
// when set (MUX-232's scripts/test-redrive-reply-route.sh). While the file
// named by CLAUDE_STUB_REPLY_FILE holds "1", a typed line carrying a re-drive's
// `To reply: <command>` runs that command as written, its summary placeholder
// filled — what an agent that did the work does. The stub never answers its
// listener's messages, so a request it consumed stays unanswered until a
// re-drive hands it a command to run.
//
// While the file named by CLAUDE_STUB_BUSY_FILE holds "1" the pane shows
// Claude's working spinner, refreshed every second, so AgentIsWorking reads a
// live turn (MUX-190's scripts/test-guard-denied-redrive.sh); when it stops
// holding "1" the stub prints enough prompt rows to push the spinner out of
// the pane's live tail (recoverableIdleTailLines), and reads idle again.
// "2" is a turn the interrupt ends (MUX-243's scripts/test-halt.sh): an
// Escape typed while it holds "2" rewrites the file to "0", and the stub
// returns to idle as above. Under "1" an Escape is ignored.
//
// With CLAUDE_STUB_SNAPSHOT_SHELLS=1 its shells take Claude Code's Bash-call
// shape, `bash -c source ~/.claude/shell-snapshots/… eval '<command>'`, as
// direct children of the stub (MUX-253's
// scripts/test-idle-rescue-background-shell.sh): the listener runs that way,
// and whenever the file named by CLAUDE_STUB_WORK_FILE holds a command not yet
// started, that command runs as a background shell beside it. Teardown kills
// the shells still running and everything they started (shellGroup), and
// starts no more; in this mode a SIGHUP (the pane closing) tears down too,
// since the shells sit outside the pane's foreground group.
//
// Writing "1" or "2" to the file named by CLAUDE_STUB_FREEZE_FILE after the
// stub started freezes it — a TUI alive but deaf (MUX-241's
// scripts/test-frozen-agent-recovery.sh): one static working-spinner frame,
// the listener stopped, the tty set -echo -isig so keystrokes neither show nor
// signal, and every typed line swallowed. Under "1" a SIGTERM tears down as
// usual; under "2" it is ignored too, so only SIGKILL ends it. A write made
// before the stub started is ignored, so a relaunched stub is not frozen by
// the file that froze its predecessor; the stub resets the tty at start, since
// a SIGKILLed predecessor left it raw.
//
// With CLAUDE_STUB_TRUST_DIALOG=1 it first draws Claude Code's folder-trust
// dialog unless the folder is already trusted (trustDialog, MUX-261's
// scripts/test-claude-trust-first-launch.sh).
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const resumeBanner = "This session was running agent 'planner', which is no longer available (no agent by that name in %s). " +
	"Continuing with the default tools and system prompt — the agent's tool restrictions no longer apply."

func main() {
	hasAgent, hasAgents, resume, skipPerms := false, false, false, false
	resumeID := ""
	var prompt strings.Builder
	args := os.Args[1:]
	for i, a := range args {
		switch a {
		case "--agent":
			hasAgent = true
		case "--agents":
			hasAgents = true
		case "--dangerously-skip-permissions":
			skipPerms = true
		case "--resume", "-r", "--continue", "-c":
			resume = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				resumeID = args[i+1]
			}
		case "--append-system-prompt":
			if i+1 < len(args) {
				prompt.WriteString(args[i+1])
			}
		}
	}

	if os.Getenv("CLAUDE_STUB_TRUST_DIALOG") == "1" {
		trustDialog()
	}

	fmt.Printf("claude-stub pid=%d agent=%v agents=%v resume=%v skip-perms=%v resume-id=%s\n",
		os.Getpid(), hasAgent, hasAgents, resume, skipPerms, resumeID)
	if resume && !hasAgent {
		cwd, _ := os.Getwd()
		fmt.Printf(resumeBanner+"\n", cwd)
	}

	var mu sync.Mutex
	var listener *exec.Cmd
	stopped := false
	if strings.Contains(prompt.String(), "muxcode inbox --poll --loop") {
		go superviseListener(&mu, &listener, &stopped)
	}
	var work workShells
	if snapshotShells() {
		go work.watch(os.Getenv("CLAUDE_STUB_WORK_FILE"))
	}
	teardown := func() { // screen restore + resume hint — see package doc
		mu.Lock()
		stopped = true
		if listener != nil && listener.Process != nil {
			_ = listener.Process.Kill()
		}
		mu.Unlock()
		work.stop()
		shells.kill()
		fmt.Print(strings.Repeat("\n", 60)) // past any pane height: the prompt must land on the bottom row
		fmt.Println("Resume this session with: claude --resume " + bannerSessionID())
	}

	var freezeMode atomic.Value
	freezeMode.Store("")
	frozen := func() bool { return freezeMode.Load().(string) != "" }
	if path := os.Getenv("CLAUDE_STUB_FREEZE_FILE"); path != "" {
		stty("sane")
		go watchFreeze(path, time.Now(), func(mode string) {
			mu.Lock()
			stopped = true
			if listener != nil && listener.Process != nil {
				_ = listener.Process.Kill()
			}
			mu.Unlock()
			stty("-echo", "-isig")
			freezeMode.Store(mode)
			fmt.Print("✻ Working… (12s · esc to interrupt)\n")
		})
	}

	var wedged atomic.Bool
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	if snapshotShells() {
		signal.Notify(sig, syscall.SIGHUP)
	}
	go func() {
		for s := range sig {
			switch {
			case s == syscall.SIGHUP:
				teardown()
				os.Exit(0)
			case frozen() && (s == syscall.SIGINT || freezeMode.Load() == "2"):
				continue
			case frozen():
				stty("sane")
				teardown()
				os.Exit(0)
			case wedged.Load() && s == syscall.SIGINT:
				n := exitDelaySecs()
				if n < 0 {
					continue
				}
				time.Sleep(time.Duration(n) * time.Second)
				os.Exit(0)
			case wedged.Load():
				continue
			case s == syscall.SIGTERM && fileHolds("CLAUDE_STUB_WEDGE_FILE", "1"):
				teardown()
				fmt.Print("$ ")
				wedged.Store(true)
				continue
			}
			teardown()
			os.Exit(0)
		}
	}()

	go showBusy(frozen)
	fmt.Print("❯ \n")
	rd := bufio.NewReader(os.Stdin)
	var buf []byte
	for {
		b, err := rd.ReadByte()
		if err != nil {
			break
		}
		if b == 0x1b && fileHolds("CLAUDE_STUB_BUSY_FILE", "2") {
			_ = os.WriteFile(os.Getenv("CLAUDE_STUB_BUSY_FILE"), []byte("0\n"), 0o644)
			continue
		}
		if b != '\n' {
			buf = append(buf, b)
			continue
		}
		line := strings.TrimSpace(strings.TrimLeft(string(buf), "\x1b\x05"))
		buf = buf[:0]
		if wedged.Load() || frozen() {
			logTyped(line)
			continue
		}
		if line == "/exit" {
			exitDelay()
			teardown()
			return
		}
		handleTyped(line)
		fmt.Print("❯ \n")
	}
	teardown()
}

// trustDialog is Claude Code 2.1.353's folder-trust dialog, drawn before
// anything else unless Claude's state file ($CLAUDE_CONFIG_DIR/.claude.json
// when set, else $HOME/.claude.json) records the working folder, or one
// above it, as trusted (MUX-261's scripts/test-claude-trust-first-launch.sh).
// "No, exit" is pre-selected; Up/Down move the highlight. Enter on "Yes"
// records the trust as Claude does and returns; Enter on "No" prints Claude's
// exit text and exits 1. Any other byte is logged to CLAUDE_STUB_TYPED_LOG as
// "dialog:<bytes>" — input that reached the dialog.
func trustDialog() {
	cwd, _ := os.Getwd()
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	state := map[string]any{}
	path := filepath.Join(os.Getenv("HOME"), ".claude.json")
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		path = filepath.Join(dir, ".claude.json")
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &state)
	}
	projects, _ := state["projects"].(map[string]any)
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if p, ok := projects[dir].(map[string]any); ok && p["hasTrustDialogAccepted"] == true {
			return
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}

	stty("-echo", "-icanon", "min", "1", "time", "0")
	yes := false
	draw := func() {
		no, ok := "❯", " "
		if yes {
			no, ok = " ", "❯"
		}
		fmt.Print("\033[H\033[J")
		fmt.Printf("────────────────────────────────────────\n Trust this folder?\n\n %s\n\n Files here can run code without asking. Learn more\n\n", cwd)
		fmt.Printf(" %s No, exit\n %s Yes, I trust this folder\n\n enter to confirm · esc to cancel\n", no, ok)
	}
	draw()
	b := make([]byte, 1)
	for {
		if n, err := os.Stdin.Read(b); err != nil || n == 0 {
			os.Exit(1)
		}
		switch b[0] {
		case 0x1b:
			seq := make([]byte, 2)
			_, _ = io.ReadFull(os.Stdin, seq)
			if seq[1] == 'A' || seq[1] == 'B' {
				yes = !yes
				draw()
			}
		case '\r', '\n':
			stty("sane")
			if !yes {
				fmt.Println("Claude Code didn't start because this folder isn't trusted.")
				fmt.Println("Run claude again and choose Yes, or run it in another folder.")
				os.Exit(1)
			}
			if projects == nil {
				projects = map[string]any{}
			}
			projects[cwd] = map[string]any{"hasTrustDialogAccepted": true}
			state["projects"] = projects
			if data, err := json.Marshal(state); err == nil {
				_ = os.WriteFile(path, data, 0o644)
			}
			fmt.Print("\033[H\033[J")
			return
		default:
			logTyped("dialog:" + string(b))
		}
	}
}

// handleTyped logs a typed line and, when replies are on, runs the reply
// command a re-drive carries — see the package doc.
func handleTyped(line string) {
	logTyped(line)
	i := strings.LastIndex(line, "To reply: ")
	if i < 0 {
		return
	}
	if !fileHolds("CLAUDE_STUB_REPLY_FILE", "1") {
		return
	}
	cmd := line[i+len("To reply: "):]
	if j := strings.Index(cmd, " | "); j >= 0 {
		cmd = cmd[:j]
	}
	cmd = strings.ReplaceAll(cmd, "<your one-line summary>", "Re-drive answered. EXIT=0")
	_ = exec.Command("bash", "-c", cmd).Run()
}

// showBusy renders the working spinner while CLAUDE_STUB_BUSY_FILE holds "1"
// or "2" — see the package doc. Under "2" the tty is non-canonical, so a
// lone Escape reaches the reader with no Enter, and the turn it ends prints
// 60 prompt rows: the provider's IsIdle reads the whole pane plus 8 history
// lines, and a spinner line left in it reads as thinking — real Claude
// redraws its spinner in place, leaving none. A frozen stub draws nothing.
func showBusy(frozen func() bool) {
	busy, raw := false, false
	for secs := 1; ; time.Sleep(time.Second) {
		if frozen() {
			continue
		}
		b, _ := os.ReadFile(os.Getenv("CLAUDE_STUB_BUSY_FILE"))
		mode := strings.TrimSpace(string(b))
		interrupted := raw && mode != "2"
		if wantRaw := mode == "2"; wantRaw != raw {
			if wantRaw {
				stty("-icanon", "min", "1", "time", "0")
			} else {
				stty("icanon")
			}
			raw = wantRaw
		}
		now := mode == "1" || mode == "2"
		switch {
		case now:
			fmt.Printf("✻ Working… (%ds · esc to interrupt)\n", secs)
			secs++
		case busy && interrupted:
			fmt.Print(strings.Repeat("❯ \n", 60))
			secs = 1
		case busy:
			fmt.Print(strings.Repeat("❯ \n", 12))
			secs = 1
		}
		busy = now
	}
}

// watchFreeze calls freeze once, with the file's mode, when path is written
// with "1" or "2" after start — see the package doc.
func watchFreeze(path string, start time.Time, freeze func(mode string)) {
	for ; ; time.Sleep(200 * time.Millisecond) {
		info, err := os.Stat(path)
		if err != nil || !info.ModTime().After(start) {
			continue
		}
		b, _ := os.ReadFile(path)
		if mode := strings.TrimSpace(string(b)); mode == "1" || mode == "2" {
			freeze(mode)
			return
		}
	}
}

// stty applies args to the pane's tty, the stub's stdin.
func stty(args ...string) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	_ = cmd.Run()
}

// logTyped appends a typed line to CLAUDE_STUB_TYPED_LOG, when set.
func logTyped(line string) {
	if p := os.Getenv("CLAUDE_STUB_TYPED_LOG"); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
}

// fileHolds reports whether the file named by env var holds want, trimmed.
func fileHolds(env, want string) bool {
	b, err := os.ReadFile(os.Getenv(env))
	return err == nil && strings.TrimSpace(string(b)) == want
}

// exitDelaySecs is CLAUDE_STUB_EXIT_DELAY_FILE's seconds, 0 when unset.
func exitDelaySecs() int {
	b, err := os.ReadFile(os.Getenv("CLAUDE_STUB_EXIT_DELAY_FILE"))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// exitDelay holds a /exit — see the package doc.
func exitDelay() {
	if n := exitDelaySecs(); n > 0 {
		time.Sleep(time.Duration(n) * time.Second)
	}
}

func snapshotShells() bool { return os.Getenv("CLAUDE_STUB_SNAPSHOT_SHELLS") == "1" }

// snapshotShell is command in Claude Code's Bash-call shape — see the package
// doc.
func snapshotShell(command string) *exec.Cmd {
	home, _ := os.UserHomeDir()
	quoted := "'" + strings.ReplaceAll(command, "'", `'"'"'`) + "'"
	return exec.Command("bash", "-c", "source "+home+"/.claude/shell-snapshots/snapshot-bash-stub.sh 2>/dev/null || true && eval "+quoted+" < /dev/null")
}

// shellGroup is the process group every snapshot shell joins, so teardown
// reaches what a shell started — the listener's muxcode, a work command — not
// only the shell. Its leader is a holder process the stub reaps only after the
// group kill: an unreaped leader keeps its pgid from being reused, so the kill
// can never land on a stranger's group. Starts happen under mu, so none can
// join a group already killed.
type shellGroup struct {
	mu     sync.Mutex
	holder *exec.Cmd
	killed bool
}

var shells shellGroup

// start starts cmd in the group, starting the holder on first use; it fails
// once the group is killed.
func (g *shellGroup) start(cmd *exec.Cmd) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.killed {
		return fmt.Errorf("stub torn down")
	}
	if g.holder == nil {
		h := exec.Command("sleep", "2147483647")
		h.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := h.Start(); err != nil {
			return fmt.Errorf("process group holder: %w", err)
		}
		g.holder = h
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: g.holder.Process.Pid}
	return cmd.Start()
}

// kill signals the whole group, then reaps the holder; later calls do nothing.
func (g *shellGroup) kill() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.killed {
		return
	}
	g.killed = true
	if g.holder != nil {
		_ = syscall.Kill(-g.holder.Process.Pid, syscall.SIGKILL)
		_ = g.holder.Wait()
	}
}

// workShells owns the stub's work shells for their whole life: a shell is
// started and registered under mu, unregistered under mu once reaped, and
// stop kills only the registered ones and refuses every later start. Kills go
// through os.Process.Kill, which Go serializes with the reap, so no signal can
// reach a pid the stub has already released; what a shell started is
// shellGroup's to kill.
type workShells struct {
	mu      sync.Mutex
	live    map[*exec.Cmd]bool
	stopped bool
}

// watch starts the work file's command each time it changes to one not yet
// started, checking every 250 ms, until stop.
func (w *workShells) watch(path string) {
	last := ""
	for ; ; time.Sleep(250 * time.Millisecond) {
		b, _ := os.ReadFile(path)
		command := strings.TrimSpace(string(b))
		if command == "" || command == last {
			continue
		}
		last = command
		cmd, err := w.start(command)
		if err != nil {
			fmt.Printf("claude-stub: work shell not started: %v\n", err)
			if w.isStopped() {
				return
			}
			continue
		}
		fmt.Printf("claude-stub: work shell pid=%d\n❯ \n", cmd.Process.Pid)
		go w.reap(cmd)
	}
}

func (w *workShells) start(command string) (*exec.Cmd, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return nil, fmt.Errorf("stub torn down")
	}
	cmd := snapshotShell(command)
	if err := shells.start(cmd); err != nil {
		return nil, err
	}
	if w.live == nil {
		w.live = map[*exec.Cmd]bool{}
	}
	w.live[cmd] = true
	return cmd, nil
}

func (w *workShells) reap(cmd *exec.Cmd) {
	_ = cmd.Wait()
	w.mu.Lock()
	delete(w.live, cmd)
	w.mu.Unlock()
}

func (w *workShells) isStopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopped
}

// stop kills every shell still registered and refuses later starts.
func (w *workShells) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	for cmd := range w.live {
		_ = cmd.Process.Kill()
	}
}

// bannerSessionID is the id the exit banner offers — see the package doc.
func bannerSessionID() string {
	if b, err := os.ReadFile(os.Getenv("CLAUDE_STUB_SESSION_FILE")); err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id
		}
	}
	return "0f3a"
}

// superviseListener keeps one `muxcode inbox --poll --loop` running, the way
// a real agent's Stop hook does: the listener returns as soon as a message is
// waiting (the launcher's startup request, a bus send), the agent reads it with
// `muxcode inbox` — the listener only waits, so this read is what consumes and
// receipts it (MUX-255) — and a fresh listener is launched. Without the read a
// relaunched listener returns at once on the same message; without the
// relaunch the polling marker is released and the pane looks unreachable.
func superviseListener(mu *sync.Mutex, listener **exec.Cmd, stopped *bool) {
	for {
		mu.Lock()
		if *stopped { // a teardown during the respawn gap: no new listener, no ❯ under its prompt
			mu.Unlock()
			return
		}
		cmd := exec.Command("muxcode", "inbox", "--poll", "--loop")
		start := cmd.Start
		if snapshotShells() {
			cmd = snapshotShell("muxcode inbox --poll --loop")
			start = func() error { return shells.start(cmd) }
		}
		if err := start(); err != nil {
			mu.Unlock()
			fmt.Printf("claude-stub: listener failed: %v\n", err)
			return
		}
		*listener = cmd
		fmt.Printf("claude-stub: listener pid=%d\n❯ \n", cmd.Process.Pid)
		mu.Unlock()
		_ = cmd.Wait()
		mu.Lock()
		done := *stopped
		mu.Unlock()
		if done {
			return
		}
		_ = exec.Command("muxcode", "inbox").Run()
		time.Sleep(500 * time.Millisecond)
	}
}
