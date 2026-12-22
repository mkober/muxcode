package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// claudeUntrustedExitText is what Claude Code prints when "No, exit" is chosen
// at its folder-trust prompt, just before it returns to the shell (2.1.353):
// "Claude Code didn't start because this folder isn't trusted."
const claudeUntrustedExitText = "didn't start because this folder isn't trusted"

// claudeUntrustedExitLines is the capture depth the untrusted-exit check
// reads: the dialog, the exit text and a multi-line shell prompt below it.
const claudeUntrustedExitLines = 50

// claudeUntrustedExitSuperseded lists what a live Claude draws after the exit
// text when that text is scrollback: a typed `agent launch`, a fresh trust
// dialog, a Claude banner, or the status footer every running Claude keeps
// below its composer ("(shift+tab to cycle)", or "? for shortcuts"). The
// footer case is the 2026-12-21 incident: the run agent quoted the exit text
// from a repro script, and the daemon read the live agent as exited and sent
// it C-c three times. Entries are whitespace-stripped.
var claudeUntrustedExitSuperseded = []string{
	"agentlaunch",
	stripWhitespace(claudeTrustOption),
	"ClaudeCodev",
	"shift+tabtocycle",
	"?forshortcuts",
}

// claudeUntrustedExit reports whether content's latest Claude launch ended at
// the folder-trust prompt with "No, exit" — an agent that never started, as
// opposed to one that crashed (MUX-261). Whitespace is stripped so a narrow
// pane's wrap cannot split the text. Anything in claudeUntrustedExitSuperseded
// drawn after it means the text is scrollback of a live or later launch.
func claudeUntrustedExit(content string) bool {
	stripped := stripWhitespace(content)
	at := strings.LastIndex(stripped, stripWhitespace(claudeUntrustedExitText))
	if at < 0 {
		return false
	}
	after := stripped[at:]
	for _, later := range claudeUntrustedExitSuperseded {
		if strings.Contains(after, later) {
			return false
		}
	}
	return true
}

// HoldUntrustedClaudeExit reports whether role's Claude pane shows an agent
// that exited untrusted (claudeUntrustedExit), reporting it when it does.
// Agent health must neither count such a role as started nor relaunch it:
// a relaunch meets the same prompt, and the next stray Enter answers "No"
// again. A non-Claude role or an unreadable pane answers false, and so does a
// pane whose readable foreground process is not a shell: Claude is still
// running there, whatever its scrollback quotes (paneForegroundIsShell). An
// unreadable foreground falls back to the screen alone.
func HoldUntrustedClaudeExit(session, role string) bool {
	if !IsClaudeTUI(ResolveProvider(role)) {
		return false
	}
	target := PaneTarget(session, role)
	if shell, cmd, err := paneForegroundIsShell(target); err == nil && cmd != "" && !shell {
		return false
	}
	content, err := TmuxCapturePaneLines(target, claudeUntrustedExitLines)
	if err != nil || !claudeUntrustedExit(content) {
		return false
	}
	_ = ReportClaudeUntrustedExit(session, role, func() string { return paneFolder(target) })
	return true
}

// UntrustedClaudeFolderTrusted reports whether role's pane folder is recorded
// as trusted in trust, a snapshot of Claude Code's state file the caller loads
// once for every role it checks (LoadClaudeTrust). Under option A a held role
// is relaunched only then, so the relaunch never meets the dialog.
func UntrustedClaudeFolderTrusted(session, role string, trust ClaudeTrust) bool {
	folder := paneFolder(PaneTarget(session, role))
	return folder != "" && trust.Trusts(folder)
}

// ClaudeTrust is one read of the folders Claude Code records as trusted:
// projects[<path>].hasTrustDialogAccepted in its state file, keyed by the
// resolved path. The zero value trusts nothing.
type ClaudeTrust struct {
	trusted map[string]bool
}

// LoadClaudeTrust reads Claude Code's state file (claudeConfigFile) once. An
// unreadable or malformed file trusts nothing.
func LoadClaudeTrust() ClaudeTrust {
	data, err := os.ReadFile(claudeConfigFile())
	if err != nil {
		return ClaudeTrust{}
	}
	var state struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if json.Unmarshal(data, &state) != nil {
		return ClaudeTrust{}
	}
	trusted := map[string]bool{}
	for path, p := range state.Projects {
		if p.HasTrustDialogAccepted {
			trusted[path] = true
		}
	}
	return ClaudeTrust{trusted: trusted}
}

// Trusts reports whether folder, or a folder above it, is trusted. Both halves
// measured on 2.1.353: /tmp/x is recorded as /private/tmp/x, and a subfolder
// of a trusted folder starts with no dialog.
func (t ClaudeTrust) Trusts(folder string) bool {
	if len(t.trusted) == 0 {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(folder); err == nil {
		folder = resolved
	}
	for dir := filepath.Clean(folder); ; dir = filepath.Dir(dir) {
		if t.trusted[dir] {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// claudeConfigFile is Claude Code's user state file: $CLAUDE_CONFIG_DIR/.claude.json
// when that is set, else ~/.claude.json.
func claudeConfigFile() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, ".claude.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude.json")
}

// paneFolder is the pane's working directory, or "" when tmux cannot say.
func paneFolder(target string) string {
	out, err := TmuxOutput("display-message", "-p", "-t", target, "#{pane_current_path}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// untrustedSessionMarker is the per-session marker under the untrusted-exit
// directory; the leading dot keeps it apart from every role stem.
const untrustedSessionMarker = ".edit-reported"

// ReportClaudeUntrustedExit records that role's Claude agent exited at the
// folder-trust prompt: one `claude-untrusted-exit` lifecycle row per role,
// and one `agent-startup-blocked` event to edit per session, naming the folder
// (folder is called only when a step still has to run) and the fix.
//
// Each step's marker is written only after the step succeeded, under a lock,
// so a failed row or send is retried by the next probe and AutoAccept and the
// daemon reporting one pane at once write one row. The event comes from
// "daemon", never the role: an edit-to-edit event is a self-send the bus
// drops, which would leave the session with no alert at all.
func ReportClaudeUntrustedExit(session, role string, folder func() string) error {
	if session == "" {
		return nil
	}
	dir := filepath.Join(BusDir(session), "claude-untrusted")
	unlock, err := untrustedReportLock(dir)
	if err != nil {
		return err
	}
	defer unlock()

	roleMarker := filepath.Join(dir, safeIDStem(role))
	sessionMarker := filepath.Join(dir, untrustedSessionMarker)
	if fileExists(roleMarker) && fileExists(sessionMarker) {
		return nil
	}
	where := folder()
	if where == "" {
		where = "this session's project folder"
	}
	if !fileExists(roleMarker) {
		if err := LogLifecycleChecked(session, "warn", "agent-health", "claude-untrusted-exit", role+": "+where); err != nil {
			return err
		}
		if err := os.WriteFile(roleMarker, nil, 0o644); err != nil {
			return err
		}
	}
	if fileExists(sessionMarker) {
		return nil
	}
	detail := fmt.Sprintf("%s: Claude Code exited at its folder-trust prompt (\"No, exit\") because %s is not trusted, so the agent never started; muxcode will not relaunch it into the same prompt. To fix: run claude in %s and choose \"Yes, I trust this folder\", then relaunch each Claude role whose pane shows \"didn't start because this folder isn't trusted\": muxcode agent launch <role>. Affected roles: muxcode lifecycle show --event claude-untrusted-exit",
		role, where, where)
	if err := SendNoCC(session, NewMessage("daemon", "edit", "event", "agent-startup-blocked", detail, "")); err != nil {
		return err
	}
	return os.WriteFile(sessionMarker, nil, 0o644)
}

// untrustedReportLock serializes ReportClaudeUntrustedExit across processes.
func untrustedReportLock(dir string) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
