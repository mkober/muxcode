package bus

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// tmuxRunner is the function used to execute tmux commands.
// Override in tests to capture args without invoking tmux.
var tmuxRunner = defaultTmuxRun

// tmuxQuietRunner executes tmux commands with stderr suppressed.
// Override in tests to capture args without invoking tmux.
var tmuxQuietRunner = defaultTmuxRunQuiet

// tmuxOutputRunner is the function used to execute tmux commands and capture output.
var tmuxOutputRunner = defaultTmuxOutput

func defaultTmuxRun(args ...string) error {
	return runTmux(os.Stdout, os.Stderr, args...)
}

// defaultTmuxRunQuiet echoes nothing, so an expected failure ("no server
// running") prints no noise; its text still reaches the error.
func defaultTmuxRunQuiet(args ...string) error {
	return runTmux(os.Stdout, nil, args...)
}

func defaultTmuxOutput(args ...string) (string, error) {
	var out bytes.Buffer
	err := runTmux(&out, nil, args...)
	return strings.TrimSpace(out.String()), err
}

// TmuxError is a failed tmux command with what tmux printed on stderr — the
// only place tmux names a cause ("create pane failed: fork failed: Too many
// open files"); the exit status alone says "exit status 1" (MUX-254).
// Unwrap yields the underlying *exec.ExitError or start error.
type TmuxError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *TmuxError) Error() string {
	if e.Stderr == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + ": " + e.Stderr
}

func (e *TmuxError) Unwrap() error { return e.Err }

// runTmux runs tmux with args, writing its stdout to stdout (nil discards)
// and copying its stderr to echo when non-nil. A failure returns a
// *TmuxError carrying the stderr text, so every caller's error names tmux's
// own reason.
func runTmux(stdout, echo io.Writer, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.Command("tmux", args...)
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	if echo != nil {
		cmd.Stderr = io.MultiWriter(&stderr, echo)
	}
	if err := cmd.Run(); err != nil {
		return &TmuxError{Args: args, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return nil
}

// TmuxRun executes a tmux command.
func TmuxRun(args ...string) error {
	return tmuxRunner(args...)
}

// TmuxRunQuiet executes a tmux command with stderr suppressed.
// Use for cleanup commands that are expected to fail (e.g. no server running).
func TmuxRunQuiet(args ...string) error {
	return tmuxQuietRunner(args...)
}

// TmuxOutput executes a tmux command and returns its stdout.
func TmuxOutput(args ...string) (string, error) {
	return tmuxOutputRunner(args...)
}

// TmuxHasSession reports whether tmux has a session named exactly session —
// the question for a caller that goes on to address it by name. It asks in the
// exact-match form: a bare name also matches by prefix, so a closed `mux`
// beside a live `muxcode` read as live (MUX-231). Whether a session is still
// running, renamed or not, is CheckSession's question.
func TmuxHasSession(session string) bool {
	return TmuxRunQuiet("has-session", "-t", tmuxExact(session)) == nil
}

// SessionIdleSeconds returns the number of seconds since the most recent tmux
// client activity (keyboard input) across all clients attached to the session,
// or -1 when no client is attached or the query fails. tmux's client_activity
// tracks real user input — background pane output and status-bar refreshes do
// not bump it — so branch-time uses it to pause accumulation while the user is
// idle (away from the keyboard) even though the session is still attached.
func SessionIdleSeconds(session string) int64 {
	out, err := TmuxOutput("list-clients", "-t", session, "-F", "#{client_activity}")
	if err != nil {
		return -1
	}
	return idleSecondsFromActivity(out, time.Now().Unix())
}

// idleSecondsFromActivity parses tmux client_activity timestamps (one epoch per
// line) and returns seconds since the newest, or -1 when none are present.
func idleSecondsFromActivity(out string, now int64) int64 {
	newest := int64(-1)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if ts, err := strconv.ParseInt(line, 10, 64); err == nil && ts > newest {
			newest = ts
		}
	}
	if newest < 0 {
		return -1
	}
	if idle := now - newest; idle > 0 {
		return idle
	}
	return 0
}

// TmuxKillSession kills a tmux session by name, ignoring errors.
// Uses TmuxRunQuiet to suppress "no server running" stderr noise.
func TmuxKillSession(session string) error {
	return TmuxRunQuiet("kill-session", "-t", session)
}

// TmuxNewSession creates a new detached tmux session.
// width/height of 0 means no size constraint.
func TmuxNewSession(session, firstWindow, dir string, width, height int, env ...string) error {
	args := []string{"new-session", "-d", "-s", session, "-n", firstWindow, "-c", dir}
	if width > 0 && height > 0 {
		args = append(args, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height))
	}
	for _, kv := range env {
		args = append(args, "-e", kv)
	}
	return TmuxRun(args...)
}

// TmuxNewWindow creates a new window in a session.
func TmuxNewWindow(session, window, dir string) error {
	return TmuxRun("new-window", "-t", session, "-n", window, "-c", dir)
}

// TmuxSplitWindow splits a pane horizontally.
func TmuxSplitWindow(target, dir string) error {
	return TmuxRun("split-window", "-h", "-t", target, "-c", dir)
}

// TmuxSendKeys sends keys to a tmux pane.
func TmuxSendKeys(target string, keys ...string) error {
	args := append([]string{"send-keys", "-t", target}, keys...)
	return TmuxRun(args...)
}

// TmuxSendEnter sends Enter to a tmux pane.
func TmuxSendEnter(target string) error {
	return TmuxSendKeys(target, "Enter")
}

// TmuxSendLiteral injects text into a pane as literal characters:
// `send-keys -t <target> -l -- <text>`. The two flags guard different
// failure modes: -l stops key-name interpretation ("Enter" stays five
// characters), while -- ends flag parsing — without it a payload whose
// first character is a dash (a bullet line, a quoted CLI flag) is
// rejected by tmux as `invalid flag -` and the message is never
// delivered (MUX-104; -l alone does NOT prevent this). Every
// dynamic-payload injection must go through here — TmuxSendKeys stays
// for fixed key names like Enter and C-u, which must not be literal.
func TmuxSendLiteral(target, text string) error {
	return TmuxRun("send-keys", "-t", target, "-l", "--", text)
}

// TmuxSendEscape sends Escape to a tmux pane. Used before injecting a wake-up to
// dismiss any Claude Code overlay (the periodic "How is Claude doing this
// session?" feedback survey, autocomplete popups, etc.) that would otherwise
// consume the subsequent Enter keystroke instead of submitting the injected text.
func TmuxSendEscape(target string) error {
	return TmuxSendKeys(target, "Escape")
}

// dismissOverlayGap sits on each side of the absorber key in
// TmuxDismissOverlay. It is sized well past the composer's measured escape
// window (30–50 ms on claude 2.1.258; MUX-163 Phase 1,
// scripts/fixtures/mux163-escape-matrix.txt) — but the gap is not the
// protection, the absorber is (see TmuxDismissOverlay).
const dismissOverlayGap = 100 * time.Millisecond

// TmuxDismissOverlay types the overlay-dismiss preamble that MUST precede any
// literal payload or Enter typed into a Claude Code composer: Escape, then
// C-e as an absorber key, with a gap on each side. Every muxcode site that
// sends Escape ahead of a payload or an Enter goes through here so none
// hand-rolls the adjacency the defect lived in (MUX-163).
//
// The absorber is load-bearing, not the gap. A TUI key parser holds a bare
// ESC pending to see whether an escape sequence follows, and fuses it with
// the next byte into a Meta chord — so Escape typed straight into "hello"
// submits "ello", and a one-character payload vanishes entirely (measured).
// C-e (cursor-to-end) lands between the Escape and the payload and takes the
// fusion (M-C-e, a no-op on the composer), so the payload's first character
// arrives whole. C-e over C-u because it is a no-op on an empty composer and
// leaves parked text untouched, preserving inject's append semantics.
//
// Two writes, never one `send-keys Escape C-e`: a single write puts ESC^E in
// one pty chunk, and a chunk-at-a-time parser that strips a leading ESC would
// then type a raw ^E — the gap lets that parser see the Escape alone, while
// the absorber covers the parser that holds ESC pending. A bare gap alone is
// the wrong instrument: it is a bet on the receiver's escape window, a
// constant that belongs to a program muxcode does not ship.
//
// Returns the first send-keys error so a caller that treats a dead pane as
// fatal (InjectPromptText) can propagate it; best-effort callers (the wake
// path, TmuxResubmitEnter) ignore it, since the payload write that follows
// returns its own error if the pane is gone.
func TmuxDismissOverlay(target string) error {
	return tmuxAbsorbedPreamble(target, "C-e")
}

// TmuxClearComposer dismisses any overlay and leaves the composer EMPTY. It is
// the preamble for the slash-command callers — /clear, /compact, /exit — which
// are commands only on an otherwise-empty line: appended to parked text they
// submit garbage.
//
// The sequence is Escape → C-e → C-e → C-u, and every key earns its place.
// C-u cannot be its own absorber: the pending ESC fuses it into M-C-u, which
// the composer discards, so the kill-line never runs at all. C-e takes that
// fusion instead — but being consumed as M-C-e means it does NOT move the
// cursor, and C-u kills only from the cursor back to the line start. Parked
// text with the cursor in the middle would keep its suffix, and the slash
// command would be typed into the remains. The second C-e is the one that
// actually reaches the composer and moves the cursor to end of line, so the
// C-u behind it discards the whole line.
//
// Neovim panes are deliberately NOT routed here. The fusion rule is a composer
// rule: after Escape nvim is in normal mode, where C-e scrolls the window, and
// its own Escape→Escape idiom already absorbs the pending key.
func TmuxClearComposer(target string) error {
	if err := TmuxDismissOverlay(target); err != nil {
		return err
	}
	if err := TmuxSendKeys(target, "C-e"); err != nil {
		return err
	}
	if err := TmuxSendKeys(target, "C-u"); err != nil {
		return err
	}
	time.Sleep(dismissOverlayGap)
	return nil
}

// tmuxAbsorbedPreamble sends Escape, a gap, the absorber key, then a gap. The
// absorber varies with caller intent (see the two wrappers above); the shape
// never does, which is what the argv-level pins assert.
func tmuxAbsorbedPreamble(target, absorber string) error {
	if err := TmuxSendEscape(target); err != nil {
		return err
	}
	time.Sleep(dismissOverlayGap)
	if err := TmuxSendKeys(target, absorber); err != nil {
		return err
	}
	time.Sleep(dismissOverlayGap)
	return nil
}

// TmuxResubmitEnter re-submits a composer whose Enter was dropped or eaten by
// an overlay: it dismisses the overlay through TmuxDismissOverlay — so the
// re-sent Enter is not fused into a Meta-Enter chord (MUX-163) — then sends
// Enter. The wake-up verify loop (verifyEnterDelivery) and the daemon's
// parked-input watchdog both call this one helper, so the escape-absorb shape
// is defined and tested in one place rather than hand-rolled at each site.
func TmuxResubmitEnter(target string) {
	_ = TmuxDismissOverlay(target)
	_ = TmuxSendKeys(target, "Enter")
}

// TmuxSelectPane selects a pane.
func TmuxSelectPane(target string) error {
	return TmuxRun("select-pane", "-t", target)
}

// TmuxSelectWindow selects a window in a session.
func TmuxSelectWindow(session, window string) error {
	return TmuxRun("select-window", "-t", session+":"+window)
}

// TmuxSetEnv sets a session environment variable.
func TmuxSetEnv(session, key, value string) error {
	return TmuxRun("set-environment", "-t", session, key, value)
}

// TmuxSetOption sets a tmux option on a target.
func TmuxSetOption(target, key, value string) error {
	return TmuxRun("set-option", "-t", target, key, value)
}

// TmuxSetGlobalOption sets a global tmux option.
func TmuxSetGlobalOption(key, value string) error {
	return TmuxRun("set-option", "-g", key, value)
}

// TmuxSetWindowOption sets a per-window tmux option.
func TmuxSetWindowOption(target, key, value string) error {
	return TmuxRun("set-option", "-w", "-t", target, key, value)
}

// SessionClosedHook is the global session-closed hook slot muxcode owns —
// indexed, so each launch rewrites the one slot rather than appending a copy.
const SessionClosedHook = "session-closed[184]"

// SessionClosedCleanup is the command that hook runs: `muxcode cleanup
// --session` for the session that closed, its name shell-quoted by tmux.
const SessionClosedCleanup = "run-shell 'muxcode cleanup --session #{q:hook_session_name}'"

// InstallSessionClosedHook installs SessionClosedCleanup as a global hook on
// the server. A session-scoped session-closed hook never fires — tmux runs
// none for the session it is destroying (tmux 3.8, measured for MUX-184) — so
// before this the close hook never ran at all; the global hook fires for
// every session that closes and names it in #{hook_session_name}. A session
// with no bus dir cleans nothing.
func InstallSessionClosedHook() error {
	return TmuxRun("set-hook", "-g", SessionClosedHook, SessionClosedCleanup)
}

// TmuxUnsetGlobalHook unsets a global tmux hook.
// Uses TmuxRunQuiet to suppress "no server running" stderr noise.
func TmuxUnsetGlobalHook(hook string) error {
	return TmuxRunQuiet("set-hook", "-gu", hook)
}

// TmuxCapturePaneLines captures the last N lines from a tmux pane as plain
// text, with Claude Code's prompt suggestion removed from the composer line.
//
// The suggestion is dim ghost text Claude draws in an empty composer ("keep
// going", "check inbox"). A plain capture renders it as typed input, so
// HasPendingInput read every idle Claude agent as holding parked text: in a
// focused window notifySendKeys held the wake "for next cycle", and a
// response has no next cycle — on 2026-10-05 a MUX-195 graph worker stranded
// two replies twice until a manual `deliver --force`. Faint runs are dropped
// on ❯ composer lines only; dim text elsewhere in a pane is real output.
func TmuxCapturePaneLines(target string, lines int) (string, error) {
	out, err := TmuxOutput("capture-pane", "-t", target, "-p", "-e", "-S", fmt.Sprintf("-%d", lines))
	if err != nil {
		return "", err
	}
	return stripComposerGhost(out), nil
}

// stripComposerGhost turns an escape-coded capture into plain text, dropping
// faint (SGR 2) runs on lines whose visible text starts with the ❯ prompt.
func stripComposerGhost(raw string) string {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		plain, unghosted := renderSGRLine(line)
		if strings.HasPrefix(strings.TrimSpace(plain), idlePromptChar) {
			lines[i] = strings.TrimRight(unghosted, " ")
		} else {
			lines[i] = plain
		}
	}
	return strings.Join(lines, "\n")
}

// renderSGRLine strips escape sequences from line, returning all visible text
// and the visible text minus faint runs. SGR 38/48/58 colour arguments are
// skipped, so the 2 in a truecolor `38;2;r;g;b` is not read as faint.
func renderSGRLine(line string) (plain, unghosted string) {
	var all, kept strings.Builder
	faint := false
	for i := 0; i < len(line); {
		if line[i] != 0x1b {
			all.WriteByte(line[i])
			if !faint {
				kept.WriteByte(line[i])
			}
			i++
			continue
		}
		if i+1 >= len(line) {
			break
		}
		switch line[i+1] {
		case '[':
			j := i + 2
			for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
				j++
			}
			if j < len(line) && line[j] == 'm' {
				faint = applySGRFaint(line[i+2:j], faint)
			}
			i = j + 1
		case ']':
			j := i + 2
			for j < len(line) && line[j] != 0x07 && !(line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\') {
				j++
			}
			if j < len(line) && line[j] == 0x1b {
				j++
			}
			i = j + 1
		default:
			i += 2
		}
	}
	return all.String(), kept.String()
}

// applySGRFaint returns the faint state after one SGR parameter list.
func applySGRFaint(params string, faint bool) bool {
	parts := strings.Split(params, ";")
	for k := 0; k < len(parts); k++ {
		switch parts[k] {
		case "", "0", "22":
			faint = false
		case "2":
			faint = true
		case "38", "48", "58":
			if k+1 < len(parts) && parts[k+1] == "5" {
				k += 2
			} else if k+1 < len(parts) && parts[k+1] == "2" {
				k += 4
			}
		}
	}
	return faint
}

// TmuxIsWindowActive returns true if the given window is the active window
// in the specified session (i.e. the user is currently viewing it).
func TmuxIsWindowActive(session, window string) bool {
	target := session + ":" + window
	out, err := TmuxOutput("display-message", "-t", target, "-p", "#{window_active}")
	if err != nil {
		return false
	}
	return out == "1"
}

// TmuxSessionAttached returns true if the session has at least one attached
// client. A detached session (e.g. a background subsession) has an "active
// window" in tmux terms, but no user can actually be typing into it —
// callers use this to distinguish real user focus from a meaningless
// active-window flag on a detached session.
func TmuxSessionAttached(session string) bool {
	out, err := TmuxOutput("display-message", "-t", session, "-p", "#{session_attached}")
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	return err == nil && n > 0
}

// TmuxClearInput clears any text in the agent's input buffer before injecting
// new text via send-keys. Used to clear stale agent output left at the prompt.
//
// Sends a robust key sequence rather than a bare C-u: C-u alone kills only from
// the cursor to the start of the line, so it misses text after the cursor and
// does not reliably empty Claude Code's input box. The sequence is:
//
//	C-e  move cursor to end of input
//	C-u  kill from cursor (now end) back to start — clears the whole line
//	C-a  move to start (cleanup for any residual)
//	C-k  kill from start to end — clears anything C-u left behind
//
// C-u is retained in the sequence both for its clearing effect and because the
// notification path's failure handling keys off a C-u send failure to hold the
// notification for the next cycle.
func TmuxClearInput(target string) error {
	return TmuxRun("send-keys", "-t", target, "C-e", "C-u", "C-a", "C-k")
}

// TmuxClientDimensions returns the current tmux client dimensions.
func TmuxClientDimensions() (width, height int, err error) {
	wStr, err := TmuxOutput("display-message", "-p", "#{client_width}")
	if err != nil {
		return 0, 0, err
	}
	hStr, err := TmuxOutput("display-message", "-p", "#{client_height}")
	if err != nil {
		return 0, 0, err
	}
	w, err := strconv.Atoi(wStr)
	if err != nil {
		return 0, 0, fmt.Errorf("parse client width %q: %w", wStr, err)
	}
	h, err := strconv.Atoi(hStr)
	if err != nil {
		return 0, 0, fmt.Errorf("parse client height %q: %w", hStr, err)
	}
	return w, h, nil
}

// TerminalDimensions returns the size of the controlling terminal via
// `stty size` on /dev/tty. It exists for launches from a plain terminal
// (no tmux client yet): without real dimensions, new-session falls back
// to tmux's 80x24 default, and the first attach then rescales every
// pane proportionally — a fixed 14-row control pane split from a 24-row
// window opens at over half the real screen (user-reported 2026-08-26).
func TerminalDimensions() (width, height int, err error) {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return 0, 0, err
	}
	defer tty.Close()
	cmd := exec.Command("stty", "size")
	cmd.Stdin = tty
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, err
	}
	return parseSttySize(string(out))
}

// parseSttySize parses `stty size` output ("rows cols") into (width, height).
func parseSttySize(out string) (width, height int, err error) {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("unexpected stty size output %q", out)
	}
	rows, err1 := strconv.Atoi(fields[0])
	cols, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil || rows <= 0 || cols <= 0 {
		return 0, 0, fmt.Errorf("unexpected stty size output %q", out)
	}
	return cols, rows, nil
}

// TmuxShowOption returns the value of a tmux option.
// scope is "-g" for global or "-t <target>" for session-level.
func TmuxShowOption(scope, key string) (string, error) {
	args := []string{"show-options"}
	if scope != "" {
		args = append(args, strings.Fields(scope)...)
	}
	args = append(args, "-v", key)
	return TmuxOutput(args...)
}

// TmuxListWindowIndices returns the window indices for a session.
func TmuxListWindowIndices(session string) ([]string, error) {
	out, err := TmuxOutput("list-windows", "-t", session, "-F", "#I")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// TmuxResizeWindow resizes a window to fit the client.
func TmuxResizeWindow(target string) error {
	return TmuxRun("resize-window", "-t", target, "-A")
}

// TmuxResizeWindowToSize resizes a window to explicit dimensions. Used for
// windows in detached sessions, where -A has no connected client to fit to and
// is therefore a no-op.
func TmuxResizeWindowToSize(target string, width, height int) error {
	return TmuxRun("resize-window", "-t", target,
		"-x", strconv.Itoa(width), "-y", strconv.Itoa(height))
}

// TmuxSwitchClient switches the current tmux client to a session.
func TmuxSwitchClient(session string) error {
	return TmuxRun("switch-client", "-t", session)
}

// TmuxAttachSession attaches to a tmux session.
func TmuxAttachSession(session string) error {
	return TmuxRun("attach-session", "-t", session)
}

// IsInsideTmux returns true if the current process is running inside tmux.
func IsInsideTmux() bool {
	return os.Getenv("TMUX") != ""
}

// TmuxListSessions returns the names of all tmux sessions.
func TmuxListSessions() ([]string, error) {
	out, err := TmuxOutput("list-sessions", "-F", "#{session_name}")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// TmuxCurrentSession returns the name of the current tmux session.
func TmuxCurrentSession() (string, error) {
	return TmuxOutput("display-message", "-p", "#{session_name}")
}

// TmuxDetachClient detaches the current tmux client.
func TmuxDetachClient() error {
	return TmuxRun("detach-client")
}

// QuitSession gracefully quits the current muxcode session.
// If other sessions exist, switches to the last/next one and kills the current.
// If this is the only session, detaches the client and kills in background.
func QuitSession() error {
	current, err := TmuxCurrentSession()
	if err != nil {
		return fmt.Errorf("get current session: %w", err)
	}

	sessions, err := TmuxListSessions()
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	// Count other sessions
	var others []string
	for _, s := range sessions {
		if s != current {
			others = append(others, s)
		}
	}

	if len(others) > 0 {
		// Switch to last session (most recent), fall back to next
		if err := TmuxRunQuiet("switch-client", "-l"); err != nil {
			TmuxRunQuiet("switch-client", "-n")
		}
		// Kill the session we just left
		return TmuxKillSession(current)
	}

	// Only session — detach first so the terminal stays open, then kill
	// Use run-shell to kill after detach completes
	return TmuxRun("detach-client", "-E",
		fmt.Sprintf("tmux kill-session -t %q 2>/dev/null", current))
}

// TmuxBuildArgs builds a tmux command argument list (for testing).
// This is a convenience function that returns the args as a slice.
func TmuxBuildArgs(subcmd string, args ...string) []string {
	return append([]string{subcmd}, args...)
}
