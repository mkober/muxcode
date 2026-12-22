package bus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// shellInertPunct is the punctuation shellInert keeps: none of it redirects,
// pipes, separates, expands, quotes, globs or comments in sh, bash, zsh or fish
// when it follows a first word muxcode itself chose. "=" and "%" are left out
// for zsh's =cmd expansion and fish's %job expansion.
const shellInertPunct = " .,:/-_+@"

// shellInert maps s onto letters, digits and shellInertPunct; every other rune
// — > < | ; & $ ` quotes, parentheses, braces, brackets, * ? ~ ! #, newline and
// every control character — becomes a space, runs of spaces collapse to one,
// and the ends are trimmed (MUX-262).
//
// It is applied to every message-derived field of the summary notification
// (BuildCombinedNotification), so the text is a single harmless command when it
// lands in a shell instead of an agent's composer: on 2026-12-18 the
// two-message form `[launcher>context] … | [plan>startup] …` was typed into a
// pane whose Claude had just exited, and bash created the files `context]` and
// `startup]`. The same path would have run any `$(…)` or `;` a payload held.
func shellInert(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pendingSpace := false
	for _, r := range s {
		if !shellInertRune(r) || r == ' ' {
			pendingSpace = b.Len() > 0
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// InboxPointerSentence is all a full-payload road types (MUX-262, the user's
// decision of 2026-12-21): the Claude re-drive, the OpenCode wake and the
// scrape-road Codex wake. It is fixed and shell-inert — no message-derived
// text ever reaches the pane — and it opens with the "You have new messages"
// every listenerless agent's instructions already answer by running
// `muxcode inbox` (BuildSharedPrompt).
const InboxPointerSentence = "You have new messages - run muxcode inbox"

// injectedTextMaxAge is how long a prompt file written by promptPointer is
// kept for the agent to read.
const injectedTextMaxAge = 24 * time.Hour

// promptPointer stores a prompt typed from the TUI (InjectPromptText) in a
// file and returns the fixed pointer sentence the pane receives instead
// (MUX-262). User text is never typed, whatever its characters: an ordinary
// "touch marker" holds no operator yet is a command if the agent exits
// between the last pane check and the Enter. The agent reads the prompt,
// byte for byte, with its file tool.
//
// Files go to <bus dir>/injected/, mode 0600, created exclusively; older ones
// are pruned on each write. The path ends the pointer so its unique name is
// the needle verifyInjectionLanded looks for. Storage is lossless or nothing:
// a directory, write or path that is not shell-inert is an error, a partial
// file is removed, and the caller types nothing.
func promptPointer(session, role, text string) (string, error) {
	dir := filepath.Join(BusDir(session), "injected")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("prompt store: %w", err)
	}
	pruneInjected(dir)
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.txt", shellInert(role), time.Now().UnixNano()))
	pointer := fmt.Sprintf("New message for %s, read its full text with your file tool and act on it: %s", role, path)
	if shellInert(pointer) != pointer {
		return "", fmt.Errorf("prompt store: path %q is not shell-inert", path)
	}
	if err := writeExclusive(path, []byte(text)); err != nil {
		return "", fmt.Errorf("prompt store: %w", err)
	}
	return pointer, nil
}

// writeExclusive creates path (mode 0600, failing if it exists) holding data,
// removing it again on any failure.
func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(path)
		return errors.Join(werr, cerr)
	}
	return nil
}

// pruneInjected removes payload files older than injectedTextMaxAge.
func pruneInjected(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-injectedTextMaxAge)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// shellInertRune reports whether r is one shellInert keeps.
func shellInertRune(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	return strings.ContainsRune(shellInertPunct, r)
}
