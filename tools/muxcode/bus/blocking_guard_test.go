package bus

import (
	"encoding/json"
	"strings"
	"testing"
)

func bashEventIn(command, background string) *ToolEvent {
	ev := &ToolEvent{ToolName: "Bash"}
	ev.ToolInput.Command = command
	ev.ToolInput.RunInBackground = json.RawMessage(background)
	return ev
}

// MUX-241: a command that holds the pane until it ends draws the warning,
// naming the watch agent and a background proc.
func TestBlockingForegroundWarning_WarnsOnAFollowInAWorkPane(t *testing.T) {
	for _, command := range []string{
		"gh pr checks 294 --watch",
		"gh run watch 123",
		"tail -f /var/log/app.log",
		"tail -n 50 -F app.log",
		"tail --follow=name app.log",
		"kubectl logs -f deploy/api",
		"docker logs --follow web",
		"journalctl -fu muxcode",
		"pnpm test --watch",
		"cd tools && FOO=1 tail -f x.log",
		"kubectl get pods -w",
		"stern api",
	} {
		got, warning := BlockingForegroundWarning("commit", bashEventIn(command, ""))
		if got == "" || !strings.Contains(warning, "not blocked") || !strings.Contains(warning, "muxcode send watch watch") ||
			!strings.Contains(warning, "muxcode proc") {
			t.Errorf("%q: command %q warning %q — want a warning naming the watch agent and a background proc", command, got, warning)
		}
	}
}

// Negative controls: the watch agent's own pane, a background call, a bounded
// one, quoted text and ordinary commands draw nothing.
func TestBlockingForegroundWarning_SilentWhereNothingBlocks(t *testing.T) {
	cases := []struct{ role, command, background string }{
		{"watch", "gh pr checks 294 --watch", ""},
		{"commit", "gh pr checks 294 --watch", "true"},
		{"commit", "timeout 60 tail -f app.log", ""},
		{"commit", `muxcode send watch watch "gh pr checks 294 --watch" --track`, ""},
		{"commit", "gh pr checks 294", ""},
		{"commit", "tail -n 50 app.log", ""},
		{"commit", "git log -n 5 --follow -- file.go", ""},
		{"commit", "docker ps -f name=web", ""},
		{"commit", "muxcode inbox --poll --loop", "true"},
	}
	for _, c := range cases {
		if got, warning := BlockingForegroundWarning(c.role, bashEventIn(c.command, c.background)); got != "" || warning != "" {
			t.Errorf("%s %q (background %q): warned %q", c.role, c.command, c.background, got)
		}
	}
}

// The command and the warning quoting it are scrubbed: an unquoted credential
// prefix never reaches the row or the answer. Control: an ordinary command is
// quoted verbatim.
func TestBlockingForegroundWarning_ScrubsTheQuotedCommand(t *testing.T) {
	secret := "abcdefgh12345678"
	got, warning := BlockingForegroundWarning("commit", bashEventIn("TOKEN="+secret+" gh pr checks 294 --watch", ""))
	if got == "" || strings.Contains(got, secret) || strings.Contains(warning, secret) {
		t.Errorf("command %q warning %q — the credential must be scrubbed from both", got, warning)
	}
	got, warning = BlockingForegroundWarning("commit", bashEventIn("gh pr checks 294 --watch", ""))
	if got != "gh pr checks 294 --watch" || !strings.Contains(warning, "`gh pr checks 294 --watch`") {
		t.Errorf("control: command %q warning %q — an ordinary command is quoted as written", got, warning)
	}
}

// The answer warns without deciding: no permissionDecision, so the call is
// never denied or auto-approved.
func TestFormatGuardWarn_CarriesNoDecision(t *testing.T) {
	var out map[string]any
	if err := json.Unmarshal([]byte(FormatGuardWarn("careful")), &out); err != nil {
		t.Fatal(err)
	}
	spec, _ := out["hookSpecificOutput"].(map[string]any)
	if out["systemMessage"] != "careful" || spec["additionalContext"] != "careful" || spec["hookEventName"] != "PreToolUse" {
		t.Errorf("warn answer = %v", out)
	}
	if _, ok := out["decision"]; ok {
		t.Error("a warning must not carry a decision")
	}
	if _, ok := spec["permissionDecision"]; ok {
		t.Error("a warning must not carry a permissionDecision")
	}
}
