package bus

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// LauncherConfig holds configuration for launching a muxcode tmux session.
type LauncherConfig struct {
	ProjectsDir string            // MUXCODE_PROJECTS_DIR (default: $HOME)
	ScanDepth   int               // MUXCODE_SCAN_DEPTH (default: 3)
	Windows     []string          // MUXCODE_WINDOWS
	RoleMap     map[string]string // MUXCODE_ROLE_MAP (optional, e.g. custom=mycustomrole)
	SplitLeft   []string          // MUXCODE_SPLIT_LEFT
	ShellInit   string            // MUXCODE_SHELL_INIT
	Editor      string            // MUXCODE_EDITOR (default: nvim)
	NvimAppName string            // MUXCODE_NVIM_APPNAME (default: muxcode/nvim)
	AgentCLI    string            // MUXCODE_AGENT_CLI (default: claude)
}

// DefaultLauncherConfig returns a LauncherConfig with default values.
func DefaultLauncherConfig() *LauncherConfig {
	home, _ := os.UserHomeDir()
	return &LauncherConfig{
		ProjectsDir: home,
		ScanDepth:   3,
		Windows:     []string{"plan", "edit", "build", "test", "serve", "review", "deploy", "run", "watch", "commit"},
		RoleMap:     map[string]string{},
		SplitLeft:   []string{"plan", "edit", "build", "test", "serve", "review", "deploy", "run", "commit", "watch"},
		ShellInit:   "",
		Editor:      "nvim",
		NvimAppName: "muxcode/nvim",
		AgentCLI:    "claude",
	}
}

// LoadLauncherConfig loads configuration from environment, applying defaults.
func LoadLauncherConfig() *LauncherConfig {
	cfg := DefaultLauncherConfig()

	if v := os.Getenv("MUXCODE_PROJECTS_DIR"); v != "" {
		cfg.ProjectsDir = v
	}
	if v := os.Getenv("MUXCODE_SCAN_DEPTH"); v != "" {
		if n := parseInt(v, 3); n > 0 {
			cfg.ScanDepth = n
		}
	}
	if v := os.Getenv("MUXCODE_WINDOWS"); v != "" {
		cfg.Windows = strings.Fields(v)
	}
	if v := os.Getenv("MUXCODE_ROLE_MAP"); v != "" {
		cfg.RoleMap = ParseRoleMap(v)
	}
	if v := os.Getenv("MUXCODE_SPLIT_LEFT"); v != "" {
		cfg.SplitLeft = strings.Fields(v)
	}
	if v := os.Getenv("MUXCODE_SHELL_INIT"); v != "" {
		cfg.ShellInit = v
	}
	if v := os.Getenv("MUXCODE_EDITOR"); v != "" {
		cfg.Editor = v
	}
	if v := os.Getenv("MUXCODE_NVIM_APPNAME"); v != "" {
		cfg.NvimAppName = v
	}
	if v := os.Getenv("MUXCODE_AGENT_CLI"); v != "" {
		cfg.AgentCLI = v
	}

	return cfg
}

// ParseRoleMap parses a space-separated role map string like "run=runner commit=git analyze=analyst".
func ParseRoleMap(s string) map[string]string {
	m := make(map[string]string)
	for _, mapping := range strings.Fields(s) {
		parts := strings.SplitN(mapping, "=", 2)
		if len(parts) == 2 {
			m[parts[0]] = parts[1]
		}
	}
	return m
}

// AgentRole returns the agent role for a window name, using the role map.
func (c *LauncherConfig) AgentRole(window string) string {
	if role, ok := c.RoleMap[window]; ok {
		return role
	}
	return window
}

// IsSplitLeftWindow returns true if the window should have a split-left layout.
func (c *LauncherConfig) IsSplitLeftWindow(window string) bool {
	for _, w := range c.SplitLeft {
		if w == window {
			return true
		}
	}
	return false
}

// HasConsoleView returns true for roles that support a left-pane console view.
// Includes "analyze" and "research" for opt-in/mode-cycled configurations.
func HasConsoleView(window string) bool {
	switch window {
	case "build", "test", "review", "deploy", "run", "watch", "commit", "analyze", "api", "research", "serve":
		return true
	}
	return false
}

// paneZeroTitle names pane 0 by its function (" NVIM ", " CONSOLE ",
// " TERMINAL " — border titles are ALL CAPS). The CLI in pane 1 manages
// its own title, but pane 0 processes (nvim, the console renderer, a
// plain shell) never set one — without an explicit title the border
// shows the tmux default, the hostname (user-reported 2026-08-26).
// Mirrors the createWindowContent branch structure so the label always
// matches what the pane runs.
func paneZeroTitle(cfg *LauncherConfig, win string) string {
	switch {
	case win == "edit" || win == "plan":
		return " NVIM "
	case cfg.IsSplitLeftWindow(win) && HasConsoleView(win):
		return " CONSOLE "
	}
	return " TERMINAL "
}

// CapitalizeWindow capitalizes the first letter of a window name.
func CapitalizeWindow(name string) string {
	if name == "" {
		return ""
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// filterString returns a copy of the slice with all occurrences of val removed.
func filterString(slice []string, val string) []string {
	out := make([]string, 0, len(slice))
	for _, s := range slice {
		if s != val {
			out = append(out, s)
		}
	}
	return out
}

// parseInt parses a string to int with a fallback default.
func parseInt(s string, fallback int) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return fallback
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// SetupPath ensures local bins are in PATH (display-popup skips shell profile).
func SetupPath() {
	home, _ := os.UserHomeDir()
	localBin := filepath.Join(home, ".local", "bin")

	if runtime.GOOS == "darwin" {
		os.Setenv("PATH", "/opt/homebrew/bin:/opt/homebrew/sbin:"+localBin+":"+os.Getenv("PATH"))
	} else {
		os.Setenv("PATH", localBin+":"+os.Getenv("PATH"))
	}
}

// LaunchSession creates a muxcode tmux session with all configured windows.
func LaunchSession(cfg *LauncherConfig, projectDir, session string) error {
	// Set BUS_SESSION for all bus operations
	os.Setenv("BUS_SESSION", session)
	if err := ReportLegacyBusDirConflict(session); err != nil {
		return fmt.Errorf("bus directory: %w", err)
	}
	os.Setenv(BusDirEnv, BusDir(session))
	memoryDir, err := LaunchMemoryDir(projectDir)
	if err != nil {
		return fmt.Errorf("project memory: %w", err)
	}
	os.Setenv(MemoryDirEnv, memoryDir)

	// Log session start
	LogLifecycle(session, "info", "launcher", "session-start",
		fmt.Sprintf("Project: %s", projectDir))

	// Kill existing session
	TmuxKillSession(session) // ignore error

	// Clear stale session-created hook
	TmuxUnsetGlobalHook("session-created") // ignore error

	// Clean up stale preview temp files
	os.Remove("/tmp/muxcode-preview-" + session + ".tmp")

	// Initialize bus
	if err := Init(session, ""); err != nil {
		return fmt.Errorf("bus init: %w", err)
	}
	LogLifecycle(session, "info", "launcher", "bus-init", "")

	// Install git commit-msg hook to strip Co-authored-by trailers
	if err := InstallCommitMsgHook(projectDir); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: install commit-msg hook: %v\n", err)
	}

	// Install git prepare-commit-msg hook to append a branch-time Time-spent: trailer
	if err := InstallPrepareCommitMsgHook(projectDir); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: install prepare-commit-msg hook: %v\n", err)
	}

	// Before any agent launches, so a new CLAUDE.md is in its context.
	InitSessionProject(session, projectDir)

	if !EnsureCodexSignIn(sessionRoles(cfg.Windows), os.Stdin, os.Stdout, stdinIsTerminal()) {
		LogLifecycle(session, "warn", "launcher", "codex-not-signed-in", strings.Join(codexRolesOf(sessionRoles(cfg.Windows)), " "))
	}

	// Initialize mode cycle state for edit window (edit ↔ auto)
	if err := WriteModeCycleState(session, DefaultModeCycleState()); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: write edit mode cycle: %v\n", err)
	}
	// Initialize mode cycle state for plan window (plan ↔ research) if plan is in window list
	for _, w := range cfg.Windows {
		if w == "plan" {
			if err := WriteModeCycleState(session, DefaultPlanModeCycleState()); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: write plan mode cycle: %v\n", err)
			}
			break
		}
	}

	if err := PrepareSessionLaunch(session); err != nil {
		return err
	}

	// Start daemon and monitor as detached background processes
	daemonPID, err := startDetachedProcess("muxcode", "watch", session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to start daemon: %v\n", err)
	} else {
		LogLifecycle(session, "info", "launcher", "daemon-start",
			fmt.Sprintf("PID: %d", daemonPID))
	}

	monitorPID, err := startDetachedProcess("muxcode", "watch", "--monitor", session)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to start monitor: %v\n", err)
	} else {
		LogLifecycle(session, "info", "launcher", "monitor-start",
			fmt.Sprintf("PID: %d", monitorPID))
	}

	// Sync provider plugins from plugins.json → provider settings
	syncLaunchPlugins(session)

	// Ensure Ollama if needed
	EnsureOllama()

	// Client dimensions: tmux client if inside tmux, else the terminal
	// itself minus the status line (see TerminalDimensions for why).
	var clientW, clientH int
	if IsInsideTmux() {
		clientW, clientH, _ = TmuxClientDimensions()
	} else if w, h, err := TerminalDimensions(); err == nil {
		clientW, clientH = w, h-1
	}

	// Create tmux session with first window
	firstWin := cfg.Windows[0]
	newSessionEnv := append(busBaseEnvArgs(session), MemoryDirEnv+"="+memoryDir)
	if err := TmuxNewSession(session, firstWin, projectDir, clientW, clientH, newSessionEnv...); err != nil {
		return fmt.Errorf("new session: %w", NoteTmuxFailure(session, err))
	}
	TmuxSetEnv(session, "BUS_SESSION", session)
	TmuxSetEnv(session, BusDirEnv, BusDir(session))
	TmuxSetEnv(session, MemoryDirEnv, memoryDir)
	ExportBusBaseEnv(session)
	TmuxSetEnv(session, "MUXCODE", "1")

	LogLifecycle(session, "info", "launcher", "session-create",
		fmt.Sprintf("Windows: %s", strings.Join(cfg.Windows, " ")))

	if err := buildFirstWindow(cfg, session, firstWin, projectDir); err != nil {
		return err
	}

	// Create remaining windows
	for _, win := range cfg.Windows[1:] {
		if err := TmuxNewWindow(session, win, projectDir); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to create window %s: %v\n", win, NoteTmuxFailure(session, err))
			continue
		}
		if err := createWindowContent(cfg, session, win, projectDir); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to setup window %s: %v\n", win, err)
		}
	}

	// Windows and control panes are complete — stamp the ready marker so
	// the daemon's recycle-on-install can tell these fresh panes from
	// stale-binary ones (see ControlPanesPredate).
	WriteControlPaneReadyMarker(session)

	// Select edit window and agent pane
	if err := TmuxSelectWindow(session, "edit"); err != nil {
		TmuxSelectWindow(session, firstWin) // fallback
	}
	if pane, err := ResolvePane(session, "edit", PaneTagAgent); err == nil {
		TmuxSelectPane(pane) // ignore error
	}

	fmt.Printf("  %s✓ Session '%s' ready%s\n\n", ColorGreen, session, ColorReset)

	// Configure status bar
	ConfigureStatusBar(session)

	if err := InstallSessionClosedHook(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: install session-closed cleanup hook: %v\n", err)
	}

	// Start background window resize as detached process (survives syscall.Exec)
	startDetachedProcess("muxcode", "launch", "--resize", session)

	// Start auto-accept as a detached process (survives syscall.Exec)
	autoAcceptArgs := append([]string{"launch", "--auto-accept", session}, cfg.Windows...)
	autoAcceptPID, err := startDetachedProcess("muxcode", autoAcceptArgs...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to start auto-accept: %v\n", err)
	} else {
		LogLifecycle(session, "info", "launcher", "auto-accept-start",
			fmt.Sprintf("PID: %d", autoAcceptPID))
	}

	LogLifecycle(session, "info", "launcher", "session-ready", "")

	// Attach or switch to session
	return AttachToSession(session)
}

// buildFirstWindow fills a new session's first window, rolling the session
// back when it cannot (rollBackSession).
func buildFirstWindow(cfg *LauncherConfig, session, firstWin, projectDir string) error {
	if err := createWindowContent(cfg, session, firstWin, projectDir); err != nil {
		return rollBackSession(session, fmt.Errorf("first window: %w", err))
	}
	return nil
}

// rollBackSession kills a session whose first window could not be built, so
// a retry starts a fresh session rather than attaching to one with no edit
// agent (MUX-254 review). The daemon and monitor already started for it exit
// on their own once the session is gone (daemon-session-gone, session-gone).
// A failed kill is reported alongside cause.
func rollBackSession(session string, cause error) error {
	if err := TmuxKillSession(session); err != nil {
		LogLifecycle(session, "warn", "launcher", "session-rollback-failed", fmt.Sprintf("%v; kill: %v", cause, err))
		return fmt.Errorf("%w (session %s left incomplete; kill it before retrying: %v)", cause, session, err)
	}
	LogLifecycle(session, "warn", "launcher", "session-rolled-back", cause.Error())
	return cause
}

// createWindowContent sets up the content (panes) for a window: pane 0
// content first (addressed by the bare window target while it is the
// only pane), then the split, then TagWindowPanes while creation-order
// indices still hold (MUX-117). Everything after the tagging addresses
// panes by identity — on a broken window the sentinel targets make the
// sends error rather than fire keystrokes at an index.
//
// The agent launch carries LaunchReasonUser: a session launch is a start the
// user asked for (MUX-141).
func createWindowContent(cfg *LauncherConfig, session, win, projectDir string) error {
	target := session + ":" + win
	role := cfg.AgentRole(win)

	sendInit(cfg, target)
	var openedDoc string
	launchRole := role
	switch {
	case win == "edit":
		// Edit window: editor (left) + agent (right)
		sendEditorCommand(cfg, target)
		launchRole = "edit"
	case win == "plan":
		// Plan window: Neovim with last-edited doc (left) + agent (right)
		openedDoc = sendPlanEditorCommand(cfg, target, projectDir)
		launchRole = "plan"
	case cfg.IsSplitLeftWindow(win) && HasConsoleView(win):
		// Split-left: console (left) + agent (right)
		sendCommand(target, "muxcode console "+win)
	}

	if err := TmuxSplitWindow(target, projectDir); err != nil {
		return fmt.Errorf("splitting %s: %w", win, NoteTmuxFailure(session, err))
	}

	// Stamp pane identity while creation-order indices still hold (MUX-117).
	if terr := TagWindowPanes(session, win); terr != nil && !errors.Is(terr, ErrPaneTagUnsupported) {
		fmt.Fprintf(os.Stderr, "Warning: pane tagging failed for %s — window marked broken, deliveries error rather than risk index misdelivery: %v\n", win, terr)
	}
	agentPane := CreationPaneTarget(session, win, PaneTagAgent)
	leftPane := CreationPaneTarget(session, win, PaneTagLeft)

	sendInit(cfg, agentPane)
	sendCommand(agentPane, AgentLaunchCommand("muxcode", launchRole, LaunchReasonUser))
	if win == "edit" || win == "plan" {
		TmuxSelectPane(leftPane)
	} else {
		TmuxSelectPane(agentPane)
	}

	// Send startup context message so the plan agent reads the opened doc
	if openedDoc != "" {
		_ = SendNoCC(session, Message{
			ID:      NewMsgID("launcher"),
			TS:      time.Now().Unix(),
			From:    "launcher",
			To:      "plan",
			Type:    "request",
			Action:  "context",
			Payload: "Read " + openedDoc + " for initial context — this file is open in Neovim in the left pane.",
		})
	}

	// Set display name for the status bar label (used by #{@display-name} format).
	// Per-window user option — follows the window object across swap-window operations.
	// The -upper variant feeds pane-border-format: border titles are ALL
	// CAPS while the status bar stays capitalized, and tmux formats have
	// no case-conversion modifier to derive one from the other.
	TmuxSetWindowOption(target, "@display-name", CapitalizeWindow(win))
	TmuxSetWindowOption(target, "@display-name-upper", strings.ToUpper(win))

	// Left pane border title — the agent pane's comes from its CLI,
	// substituted at display time in pane-border-format (never pinned here).
	_ = TmuxRun("select-pane", "-t", leftPane, "-T", paneZeroTitle(cfg, win))

	// Control pane (MUX-108) — created last, after tagging; Ensure dedupes so a concurrent creator cannot leave two.
	if ControlPaneEnabledFor(win) {
		_ = EnsureControlPane(session, win, false)
	}

	return nil
}

// sendInit sends the shell init command to a pane if configured.
func sendInit(cfg *LauncherConfig, target string) {
	if cfg.ShellInit != "" {
		TmuxSendKeys(target, cfg.ShellInit)
		time.Sleep(100 * time.Millisecond)
		TmuxSendEnter(target)
	}
}

// sendEditorCommand sends the editor launch command to the edit pane.
func sendEditorCommand(cfg *LauncherConfig, target string) {
	cmd := fmt.Sprintf("MUXCODE=1 NVIM_APPNAME=%s %s", cfg.NvimAppName, cfg.Editor)
	TmuxSendKeys(target, cmd)
	time.Sleep(100 * time.Millisecond)
	TmuxSendEnter(target)
}

// sendPlanEditorCommand sends the editor launch command for the plan window.
// Opens the last-edited doc file in Neovim, falling back to docs/ directory.
// Returns the opened file path (relative to project root), or "" if fallback to docs/.
func sendPlanEditorCommand(cfg *LauncherConfig, target, projectDir string) string {
	lastDoc := ""

	// Primary: most recently modified .md file in docs/ (reflects actual plan agent edits)
	lastDoc = findRecentMarkdown(projectDir)

	// Fallback: last committed doc change via git log (for fresh checkouts where mtimes are reset)
	if lastDoc == "" {
		out, err := exec.Command("git", "-C", projectDir, "log", "-1",
			"--diff-filter=M", "--name-only", "--pretty=format:", "--", "docs/").Output()
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) > 0 && lines[0] != "" {
				candidate := filepath.Join(projectDir, lines[0])
				if _, err := os.Stat(candidate); err == nil {
					lastDoc = lines[0]
				}
			}
		}
	}

	var cmd string
	if lastDoc != "" {
		cmd = fmt.Sprintf("MUXCODE=1 NVIM_APPNAME=%s %s %s", cfg.NvimAppName, cfg.Editor, lastDoc)
	} else {
		cmd = fmt.Sprintf("MUXCODE=1 NVIM_APPNAME=%s %s docs/", cfg.NvimAppName, cfg.Editor)
	}
	TmuxSendKeys(target, cmd)
	time.Sleep(100 * time.Millisecond)
	TmuxSendEnter(target)
	return lastDoc
}

// findRecentMarkdown finds the most recently modified .md file under docs/.
// Returns the path relative to projectDir, or "" if none found.
func findRecentMarkdown(projectDir string) string {
	docsDir := filepath.Join(projectDir, "docs")
	var newest string
	var newestTime time.Time

	filepath.Walk(docsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // skip errors
		}
		if info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(info.Name(), ".md") {
			return nil
		}
		if info.ModTime().After(newestTime) {
			newestTime = info.ModTime()
			newest = path
		}
		return nil
	})

	if newest == "" {
		return ""
	}
	rel, err := filepath.Rel(projectDir, newest)
	if err != nil {
		return ""
	}
	return rel
}

// sendCommand sends a command string to a tmux pane.
// Uses separate send-keys + Enter with 100ms delay (critical timing constraint).
func sendCommand(target, command string) {
	TmuxSendKeys(target, command)
	time.Sleep(100 * time.Millisecond)
	TmuxSendEnter(target)
}

// startDetachedProcess starts a process in a new session (detached from terminal).
func startDetachedProcess(name string, args ...string) (int, error) {
	return startDetachedProcessIn("", name, args...)
}

// startDetachedProcessIn is startDetachedProcess with an explicit working
// directory. An empty dir inherits the caller's, which is the historical
// behaviour.
//
// Long-lived children must pass one. A detached child inherits the working
// directory of whoever spawned it, so a daemon relaunched by
// `muxcode upgrade-daemons` during a build in repo A ends up running in repo A
// while supervising a session for repo B — and anything it resolves from cwd
// (git branch, repo identity) then describes the wrong repository.
func startDetachedProcessIn(dir, name string, args ...string) (int, error) {
	return startDetachedProcessLogged(dir, "", name, args...)
}

// startDetachedProcessLogged is startDetachedProcessIn with the child's
// stdout and stderr appended to logPath (discarded when empty), so a child
// that dies at startup leaves its reason behind.
func startDetachedProcessLogged(dir, logPath, name string, args ...string) (int, error) {
	binPath, err := exec.LookPath(name)
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(binPath, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		cmd.Stdout, cmd.Stderr = f, f
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	// Don't Wait() — process is detached
	go cmd.Wait() // collect zombie when done
	return pid, nil
}

// syncLaunchPlugins syncs provider plugins from plugins.json to provider
// settings during session launch. Best-effort — failures are logged but
// don't block session startup.
func syncLaunchPlugins(session string) {
	cfg, err := LoadPluginConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: plugin config: %v\n", err)
		return
	}

	results, err := SyncAllPlugins(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: plugin sync: %v\n", err)
		return
	}

	for _, r := range results {
		if len(r.Added) > 0 {
			fmt.Printf("  Synced %d plugin(s) to %s (added: %s)\n",
				r.Total, r.Provider, strings.Join(r.Added, ", "))
			LogLifecycle(session, "info", "launcher", "plugin-sync",
				fmt.Sprintf("%s: added %s", r.Provider, strings.Join(r.Added, ", ")))
		}
	}
}

// EnsureOllama starts Ollama if any role is configured for local LLM.
func EnsureOllama() {
	ollamaURL := os.Getenv("MUXCODE_OLLAMA_URL")
	if ollamaURL == "" {
		ollamaURL = "http://localhost:11434"
	}

	// Check if any role needs local LLM
	needsOllama := false
	for _, env := range os.Environ() {
		parts := strings.SplitN(env, "=", 2)
		if len(parts) == 2 && strings.HasPrefix(parts[0], "MUXCODE_") &&
			strings.HasSuffix(parts[0], "_CLI") && parts[1] == "local" {
			needsOllama = true
			break
		}
	}
	if !needsOllama {
		return
	}

	// Already running?
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Get(ollamaURL + "/api/tags"); err == nil {
		resp.Body.Close()
		return
	}

	// Start Ollama in background
	ollamaPath, err := exec.LookPath("ollama")
	if err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: Ollama not installed but MUXCODE_*_CLI=local is set (agents will fall back to Claude Code)\n")
		return
	}

	fmt.Println("  Starting Ollama...")
	cmd := exec.Command(ollamaPath, "serve")
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Start()

	// Poll up to 10s
	for i := 0; i < 20; i++ {
		time.Sleep(500 * time.Millisecond)
		if resp, err := client.Get(ollamaURL + "/api/tags"); err == nil {
			resp.Body.Close()
			fmt.Println("  Ollama ready")
			return
		}
	}
	fmt.Fprintf(os.Stderr, "  Warning: Ollama did not become ready in 10s (agents will fall back to Claude Code)\n")
}

// ResizeWindows resizes all windows in a session after a 1s delay.
// Run as a detached process so it survives the parent's syscall.Exec into tmux.
func ResizeWindows(session string) {
	time.Sleep(1 * time.Second)
	indices, err := TmuxListWindowIndices(session)
	if err != nil {
		return
	}
	for _, idx := range indices {
		TmuxResizeWindow(session + ":" + idx)
		ClampControlPane(session, idx)
	}
}

// PaneState represents the detected state of an agent pane. Append new states,
// never insert: PaneIdle is the readiness value every AcceptStartup compares
// against, and renumbering moves that goalpost for all providers at once.
type PaneState int

const (
	PaneNotReady       PaneState = iota // Agent still loading
	PaneTrustPrompt                     // "trust this folder" prompt
	PaneBypassPrompt                    // "Bypass Permissions" prompt
	PaneIdle                            // Agent at ❯ prompt (ready)
	PaneApprovalPrompt                  // Agent parked mid-turn asking to run a command
	PaneUpdatePrompt                    // Codex self-update prompt; Enter installs and exits
	PaneBlockedPrompt                   // startup screen only a person answers (sign-in); reported, never typed into
)

// startupReporter is a provider whose pane can stop at a startup screen
// muxcode never answers (PaneBlockedPrompt); it tells edit what the person
// must do.
type startupReporter interface {
	reportBlockedStartup(session, role, content string)
}

// reportBlockedStartup hands a PaneBlockedPrompt pane to its provider's
// reporter and logs it under source; nothing is typed into the pane.
func reportBlockedStartup(session, source, role string, provider Provider, content string) {
	if r, ok := provider.(startupReporter); ok {
		r.reportBlockedStartup(session, role, content)
	}
	LogLifecycle(session, "warn", source, "startup-blocked", role)
}

// ClassifyPane determines the state of an agent pane from its captured content.
// Delegates to ClaudeCodeProvider as the default implementation.
// For provider-specific classification, use provider.ClassifyPane().
func ClassifyPane(content string) PaneState {
	p := &ClaudeCodeProvider{}
	return p.ClassifyPane(content)
}

// NeedsWakeUp returns true if the window should receive a startup wake-up
// message. Any agent with inbox messages (including startup events) gets woken.
// Uses HasMessages() instead of HasActionableMessages() because during startup,
// all agents need to check their inbox — even if the only message is the
// startup event from PreLaunchSetup telling them to restore session context.
func NeedsWakeUp(session, window string) bool {
	return HasMessages(session, window)
}

// AutoAccept polls agent panes and dismisses startup prompts.
func AutoAccept(session string, windows []string) {
	accepted := make(map[string]bool)
	woken := make(map[string]bool)

	for attempt := 0; attempt < 30; attempt++ {
		allDone := true
		for _, win := range windows {
			if accepted[win] {
				continue
			}

			pane, rerr := ResolvePane(session, win, PaneTagAgent)
			if rerr != nil {
				allDone = false
				continue
			}
			content, err := TmuxCapturePaneLines(pane, 50)
			if err != nil {
				allDone = false
				continue
			}

			provider := ResolveProvider(win)
			state := provider.ClassifyPane(content)

			switch state {
			case PaneTrustPrompt:
				provider.AcceptStartup(session, pane, state)
				LogLifecycle(session, "info", "auto-accept", "trust-prompt", win)
				allDone = false // bypass prompt may follow

			case PaneUpdatePrompt:
				provider.AcceptStartup(session, pane, state)
				LogLifecycle(session, "info", "auto-accept", "update-prompt", win)
				allDone = false

			case PaneBypassPrompt:
				provider.AcceptStartup(session, pane, state)
				LogLifecycle(session, "info", "auto-accept", "bypass-prompt", win)
				accepted[win] = true

			case PaneBlockedPrompt:
				reportBlockedStartup(session, "auto-accept", win, provider, content)
				accepted[win] = true

			case PaneIdle:
				// Agent at idle prompt — past all startup prompts
				LogLifecycle(session, "info", "auto-accept", "agent-ready", win)
				accepted[win] = true

				// Wake agent with pending inbox messages
				if NeedsWakeUp(session, win) && !woken[win] {
					woken[win] = true
					time.Sleep(1 * time.Second) // stabilization delay

					// Without a self-poll listener (Codex, OpenCode) the provider's
					// own SendWakeUp decides what to inject.
					if !provider.SelfPollsInbox() {
						if err := provider.SendWakeUp(session, win, false); err != nil {
							LogLifecycle(session, "warn", "auto-accept", "startup-wake-failed", win+": "+err.Error())
						} else {
							LogLifecycle(session, "info", "auto-accept", "startup-wake-provider", win)
						}
					} else {
						// Claude Code agents understand "You have new messages"
						// Re-capture to check for existing wake text
						freshContent, err := TmuxCapturePaneLines(pane, 50)
						if err != nil {
							continue
						}

						if strings.Contains(freshContent, "You have new messages") {
							TmuxSendEnter(pane)
							LogLifecycle(session, "info", "auto-accept", "startup-wake-enter", win)
						} else {
							TmuxSendKeys(pane, "You have new messages")
							// Poll for text to appear
							for poll := 0; poll < 10; poll++ {
								time.Sleep(100 * time.Millisecond)
								cap, err := TmuxCapturePaneLines(pane, 3)
								if err != nil {
									break
								}
								if strings.Contains(cap, "You have new messages") {
									break
								}
							}
							TmuxSendEnter(pane)
							LogLifecycle(session, "info", "auto-accept", "startup-wake-full", win)
						}
					}
				}

			default:
				allDone = false
			}
		}
		if allDone {
			break
		}
		time.Sleep(2 * time.Second)
	}
	LogLifecycle(session, "info", "auto-accept", "complete", "All agents accepted")
}

// AttachToSession attaches or switches to a tmux session.
// Uses syscall.Exec to replace the current process.
func AttachToSession(session string) error {
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		return fmt.Errorf("tmux not found: %w", err)
	}

	var args []string
	if IsInsideTmux() {
		args = []string{"tmux", "switch-client", "-t", session}
	} else {
		args = []string{"tmux", "attach-session", "-t", session}
	}

	return syscall.Exec(tmuxPath, args, os.Environ())
}

// ScanProjects finds git project directories under the given base directories.
// dirs is a comma-separated list of directories to scan. maxDepth limits traversal.
//
// Hidden directories below a base (~/.tmux/plugins, ~/.cache, …) are not
// descended: the repos in them are tool checkouts, not projects, and they
// flooded the new-session picker. A base that is itself hidden is still scanned.
func ScanProjects(dirs string, maxDepth int) []string {
	var projects []string
	for _, dir := range strings.Split(dirs, ",") {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		// Walk looking for .git directories
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return filepath.SkipDir
			}
			// Calculate depth relative to base
			rel, _ := filepath.Rel(dir, path)
			depth := strings.Count(rel, string(os.PathSeparator))
			if depth > maxDepth {
				return filepath.SkipDir
			}
			if d.IsDir() && d.Name() == ".git" {
				projects = append(projects, filepath.Dir(path))
				return filepath.SkipDir
			}
			if d.IsDir() && path != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		})
	}
	return projects
}

// PickProject runs fzf for interactive project selection.
// Returns the selected path or "" if the user cancelled.
func PickProject(projects []string) (string, error) {
	input := strings.Join(projects, "\n")

	// Determine fzf mode based on tmux context
	var fzfArgs []string
	if os.Getenv("TMUX_POPUP") != "" {
		fzfArgs = []string{"--layout=reverse"}
	} else if os.Getenv("TMUX") != "" {
		fzfArgs = []string{"--tmux", "center,60%,50%"}
	} else {
		fzfArgs = []string{"--height=40%"}
	}
	fzfArgs = append(fzfArgs,
		"--prompt", "  Project: ",
		"--reverse", "--border",
		"--header", "Select a project · ESC to cancel",
		"--bind", "esc:abort",
	)

	fzfPath, err := exec.LookPath("fzf")
	if err != nil {
		// Fall back to numbered list if fzf not available
		return pickProjectFallback(projects)
	}

	cmd := exec.Command(fzfPath, fzfArgs...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		// fzf exits non-zero on ESC/cancel
		return "", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// pickProjectFallback is a simple numbered list picker when fzf is unavailable.
func pickProjectFallback(projects []string) (string, error) {
	fmt.Println("Select a project:")
	for i, p := range projects {
		fmt.Printf("  %d) %s\n", i+1, p)
	}
	fmt.Print("Enter number (or q to cancel): ")

	var input string
	fmt.Scanln(&input)
	if input == "q" || input == "" {
		return "", nil
	}
	idx := parseInt(input, 0) - 1
	if idx < 0 || idx >= len(projects) {
		return "", fmt.Errorf("invalid selection: %s", input)
	}
	return projects[idx], nil
}

// Powerline and Dracula theme constants for status bar.
const (
	pwrLeft      = "\ue0b0" //
	pwrRight     = "\ue0b2" //
	pwrThinRight = "\ue0b3" //
)

// TransformStatusRight applies Dracula theme transformations to a tmux status-right string.
func TransformStatusRight(sr string) string {
	// Remove powerline arrows
	sr = strings.ReplaceAll(sr, pwrThinRight, "")
	sr = strings.ReplaceAll(sr, pwrRight, "")
	// Strip green arrow color block and unused music segment
	sr = strings.ReplaceAll(sr, "#[fg=#00ff00, bg=#282a36] ", "")
	sr = strings.ReplaceAll(sr, "#[fg=#282a36, bg=#00ff00] #(~/dotfiles/tmux_scripts/music.sh) ", "")
	// Restyle date: tab-color bg
	sr = strings.ReplaceAll(sr, "#[fg=#6272a4, bg=#282a36]",
		"#[fg=#44475a, bg=#282a36]"+pwrRight+"#[fg=#f8f8f2, bg=#44475a]")
	// Restyle time: comment-color bg
	sr = strings.ReplaceAll(sr, "#[fg=#50fa7b]",
		"#[fg=#6272a4, bg=#44475a]"+pwrRight+"#[fg=#f8f8f2, bg=#6272a4]")
	// Add padding around date and time
	sr = strings.Replace(sr, "%b", " %b", 1)
	sr = strings.Replace(sr, "'%y", "'%y ", 1)
	sr = strings.Replace(sr, "%H:%M", " %H:%M:%S ", 1)
	return sr
}

// TransformStatusLeft replaces the window icon with a hamburger menu icon.
func TransformStatusLeft(sl string) string {
	return strings.Replace(sl, "❐", "☰", 1)
}

// BranchTimeStatusSegment returns the tmux status-right segment that renders the
// live branch-time counter via `muxcode branch-time --status`. It is
// foreground-only on the default (transparent) background so that when the
// command outputs nothing (feature disabled, not a git repo, or no time yet)
// the segment collapses to blank space with no stray colored block. tmux re-runs
// the #() command on each status-interval tick.
//
// The command is run in #{pane_current_path} (tmux expands this before running
// the #()), not the tmux server's cwd — so with multiple concurrent sessions
// each status bar reports its own repo's time rather than whichever repo the
// server happened to start in.
func BranchTimeStatusSegment() string {
	return "#[fg=#bd93f9,bg=default] #(cd #{pane_current_path} 2>/dev/null && muxcode branch-time --status) "
}

// WindowStatusFormat returns the Dracula-themed window-status-format string.
// Uses #{@display-name} (per-window user option) instead of #() shell commands
// for instant synchronous rendering. Index 0 hiding is handled by per-window
// format overrides in mode.go.
//
// The F-key label is #{@muxcode_fkey} (set by the daemon sweep from
// WindowFKey), never the raw F#I: index and binding diverge — a spawn at
// index 12 behind a research window at 11 is selected by F11 while F#I
// advertised the empty F12 slot (MUX-134, user report 2026-09-01). tmux
// #{?} conditionals break when their ARMS contain #[] style escapes with
// commas; the label arm holds only the option text, so all styles stay
// outside the conditional. Unbound windows show no label at all.
func WindowStatusFormat() string {
	return "#[fg=#282a36,bg=#44475a]" + pwrLeft +
		"#[fg=#f8f8f2,bg=#44475a] #{?@muxcode_fkey,#{@muxcode_fkey} ,}#{@display-name} " +
		"#[fg=#44475a,bg=#282a36]" + pwrLeft
}

// WindowStatusCurrentFormat returns the Dracula-themed
// window-status-current-format string — same label rule as
// WindowStatusFormat.
func WindowStatusCurrentFormat() string {
	return "#[fg=#282a36,bg=#50fa7b]" + pwrLeft +
		"#[fg=#282a36,bg=#50fa7b] #{?@muxcode_fkey,#{@muxcode_fkey}* ,}" +
		"#[fg=#282a36,bg=#50fa7b,bold]#{@display-name} " +
		"#[fg=#50fa7b,bg=#282a36]" + pwrLeft
}

// ConfigureStatusBar configures the tmux status bar with Dracula theme.
func ConfigureStatusBar(session string) {
	// --- status-right ---
	// Prepend the live branch-time segment so it shows regardless of whether the
	// user's base config defines a status-right.
	seg := BranchTimeStatusSegment()
	sr, err := TmuxShowOption("-gv", "status-right")
	if err == nil && sr != "" {
		TmuxSetOption(session, "status-right", seg+TransformStatusRight(sr))
	} else {
		TmuxSetOption(session, "status-right", seg)
	}
	// Refresh the status bar every 15s so the #() branch-time segment updates.
	// config/tmux.conf sets this globally too; this explicit session-scoped set is
	// belt-and-braces in case the user's base tmux.conf overrides the default.
	TmuxSetOption(session, "status-interval", "15")

	// --- window-status-format ---
	// window-status-format is a window option — must use -g (global window default).
	// -t session doesn't work for window options.
	TmuxSetGlobalOption("window-status-format", WindowStatusFormat())
	TmuxSetGlobalOption("window-status-current-format", WindowStatusCurrentFormat())

	// --- status-left hamburger ---
	sl, err := TmuxShowOption("-gv", "status-left")
	if err == nil && sl != "" {
		TmuxSetOption(session, "status-left", TransformStatusLeft(sl))
	}
}
