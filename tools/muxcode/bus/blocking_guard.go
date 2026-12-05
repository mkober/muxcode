package bus

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// BlockingForegroundWarning names a Bash call that would hold role's own pane
// until it ends — a `--watch`, a `tail -f`, a log follow — and the warning
// the hook guard gives for it, or two empty strings. It warns, never denies
// (the user's decision on MUX-241): the call runs as written. An agent busy
// in its own pane receives nothing, since the daemon delivers only to an idle
// agent — the incident: `gh pr checks --watch` in the commit pane held its
// inbox for 8.5 minutes. Silent in the watch agent's pane, whose job this is,
// and for a call already in the background or bounded by `timeout`. The
// returned command, and the warning quoting it, are scrubbed for role
// (ScrubForRole): both reach the lifecycle log and the transcript, and an
// unquoted `TOKEN=… cmd` prefix would otherwise land there verbatim. The call
// itself runs unchanged.
func BlockingForegroundWarning(role string, ev *ToolEvent) (command, warning string) {
	if WindowForRole(role) == "watch" || ev.ToolInput.Command == "" {
		return "", ""
	}
	switch strings.TrimSpace(string(ev.ToolInput.RunInBackground)) {
	case "", "false":
	default:
		return "", ""
	}
	command = blockingForegroundCommand(ev.ToolInput.Command)
	if command == "" {
		return "", ""
	}
	command, _ = ScrubForRole(role, command)
	return command, fmt.Sprintf("WARNING (not blocked): `%s` holds this pane in the foreground until it ends, and an agent "+
		"busy in its own pane receives no bus messages — the daemon delivers only to an idle agent. Route a watch to the "+
		"watch agent (muxcode send watch watch \"<what to watch>\" --track) or run it as a background muxcode proc "+
		"(muxcode proc start ...). This call runs as written.", command)
}

// blockingForegroundCommand returns the first statement of command that
// follows or watches without end, quoted text ignored.
func blockingForegroundCommand(command string) string {
	for _, seg := range commandSegments(stripQuotedSegments(command)) {
		if isBlockingFollow(strings.Fields(seg)) {
			return seg
		}
	}
	return ""
}

func isBlockingFollow(words []string) bool {
	for len(words) > 0 && isEnvAssignment(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	bin := filepath.Base(words[0])
	args := words[1:]
	switch bin {
	case "timeout", "gtimeout":
		return false
	case "watch", "stern":
		return true
	case "gh":
		if len(args) >= 2 && args[0] == "run" && args[1] == "watch" {
			return true
		}
	}
	logs := false
	for _, a := range args {
		if a == "logs" {
			logs = true
		}
	}
	for _, a := range args {
		switch {
		case a == "--watch" || strings.HasPrefix(a, "--watch="):
			return true
		case (a == "--follow" || strings.HasPrefix(a, "--follow=")) && (bin == "tail" || bin == "journalctl" || logs):
			return true
		case bin == "tail" && isShortFlagWith(a, "fF"):
			return true
		case (bin == "journalctl" || logs) && isShortFlagWith(a, "f"):
			return true
		case bin == "kubectl" && a == "-w":
			return true
		}
	}
	return false
}

// isShortFlagWith reports whether a is a short-flag cluster (-nf, -F)
// holding any of letters.
func isShortFlagWith(a, letters string) bool {
	return len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], letters)
}

// FormatGuardWarn is the PreToolUse answer that warns without deciding:
// systemMessage for the user, additionalContext for the agent, and no
// permissionDecision, so the call goes through the normal permission flow.
func FormatGuardWarn(message string) string {
	data, _ := json.Marshal(map[string]any{
		"systemMessage": message,
		"hookSpecificOutput": map[string]string{
			"hookEventName":     "PreToolUse",
			"additionalContext": message,
		},
	})
	return string(data)
}
