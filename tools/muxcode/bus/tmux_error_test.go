package bus

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const exhaustedText = "create pane failed: fork failed: Too many open files"

// fakeTmux puts a `tmux` on PATH that fails with tmux's exhaustion text for
// split-window, new-window and a list-windows of session "dead"; lists
// windows edit and spawn-x for any other session; prints a warning to stderr
// yet succeeds for "warn"; and otherwise echoes its args.
func fakeTmux(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  split-window|new-window) echo "` + exhaustedText + `" >&2; exit 1 ;;
  list-windows) [ "$3" = dead ] && { echo "` + exhaustedText + `" >&2; exit 1; }; printf 'edit\nspawn-x\n'; exit 0 ;;
  warn) echo "a warning" >&2; echo "ok"; exit 0 ;;
esac
echo "out:$*"
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/bin:/usr/bin")
	oldRun, oldQuiet, oldOut := tmuxRunner, tmuxQuietRunner, tmuxOutputRunner
	tmuxRunner, tmuxQuietRunner, tmuxOutputRunner = defaultTmuxRun, defaultTmuxRunQuiet, defaultTmuxOutput
	t.Cleanup(func() { tmuxRunner, tmuxQuietRunner, tmuxOutputRunner = oldRun, oldQuiet, oldOut })
}

// MUX-254 Phase 2: a failed tmux command's error carries tmux's own text —
// the 2026-12-04 spawns failed as a bare "exit status 1" — through every
// runner and the spawn lookup, and still unwraps to the exit error.
func TestTmuxErrorCarriesStderr(t *testing.T) {
	fakeTmux(t)
	_, outErr := TmuxOutput("list-windows", "-t", "dead")
	for name, err := range map[string]error{
		"TmuxRun":         TmuxRun("split-window", "-t", "s"),
		"TmuxRunQuiet":    TmuxRunQuiet("new-window", "-t", "s"),
		"TmuxOutput":      outErr,
		"TmuxSplitWindow": TmuxSplitWindow("s:w", "/tmp"),
	} {
		if err == nil || !strings.Contains(err.Error(), exhaustedText) || !strings.Contains(err.Error(), "exit status 1") {
			t.Errorf("%s: error %v does not carry tmux's text", name, err)
		}
		var te *TmuxError
		var ee *exec.ExitError
		if !errors.As(err, &te) || te.Stderr != exhaustedText || !errors.As(err, &ee) {
			t.Errorf("%s: error %#v is not a *TmuxError unwrapping to *exec.ExitError", name, err)
		}
	}
	if _, err := LookupSpawnWindow("dead", "spawn-x"); err == nil || !strings.Contains(err.Error(), "tmux list-windows -t dead: exit status 1: "+exhaustedText) {
		t.Errorf("LookupSpawnWindow: %v — want the listing's own text", err)
	}
}

// A passing command is unchanged: stdout returned trimmed, no error — even
// when tmux wrote a warning to stderr.
func TestTmuxPassingCommandUnchanged(t *testing.T) {
	fakeTmux(t)
	if out, err := TmuxOutput("display-message", "-p", "x"); err != nil || out != "out:display-message -p x" {
		t.Errorf("TmuxOutput: %q, %v", out, err)
	}
	if out, err := TmuxOutput("warn"); err != nil || out != "ok" {
		t.Errorf("stderr on success: %q, %v — want stdout and no error", out, err)
	}
	if err := TmuxRunQuiet("warn"); err != nil {
		t.Errorf("TmuxRunQuiet with stderr on success: %v", err)
	}
	if live, err := LookupSpawnWindow("s", "spawn-x"); err != nil || !live {
		t.Errorf("LookupSpawnWindow, window listed: %v, %v", live, err)
	}
	if live, err := LookupSpawnWindow("s", "spawn-gone"); err != nil || live {
		t.Errorf("LookupSpawnWindow, window absent: %v, %v", live, err)
	}
}
