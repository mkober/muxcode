package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// claudeTrust2353Pane is Claude Code 2.1.353's folder-trust dialog as captured
// from a real untrusted scratch repo (MUX-261 Phase 1), highlight on "Yes"
// when yes is set. Its footer is lowercase: the "Enter to confirm" match that
// recognised every earlier layout missed it, and the "❯ No, exit" row read as
// an idle composer.
func claudeTrust2353Pane(yes bool) string {
	no, ok := "❯", " "
	if yes {
		no, ok = " ", "❯"
	}
	return "user@host /tmp/app ()\n->  muxcode agent launch serve\n\n" +
		strings.Repeat("─", 120) + "\n" +
		" Trust this folder?\n\n /private/tmp/app\n\n Files here can run code without asking. Learn more\n\n" +
		" " + no + " No, exit\n" +
		" " + ok + " Yes, I trust this folder\n\n" +
		" enter to confirm · esc to cancel\n" + strings.Repeat("\n", 20)
}

// claudeTrustPreApprovesPane is the "pre-approves N tool permissions" variant
// from the 2026-12-18 is-data-services screenshot, reconstructed from its
// description: 2.1.353 did not draw the paragraph in Phase 1 with or without
// muxcode's nodejs .claude/settings.json, so no real capture exists.
func claudeTrustPreApprovesPane(footer string) string {
	return "Accessing workspace:\n\n/Users/u/Repos/app\n\n" +
		"Quick safety check: Is this a project you created or one you trust?\n\n" +
		"This folder pre-approves 3 tool permissions in .claude/settings.json:\n" +
		"Bash(node --version*), Bash(npm ls*), and Bash(pnpm list*)\n\n" +
		"❯ No, exit\n  Yes, I trust this folder\n\n" + footer + "\n"
}

// claudeUntrusted2353Pane is the real pane after Enter on "No, exit".
func claudeUntrusted2353Pane() string {
	return strings.TrimRight(claudeTrust2353Pane(false), "\n") + "\n" +
		"Claude Code didn't start because this folder isn't trusted.\n" +
		"Run claude again and choose Yes, or run it in another folder.\n" +
		"user@host /tmp/app ()\n->  \n"
}

// claudeComposer2353 is the real composer 2.1.353 draws once "Yes" is chosen.
const claudeComposer2353 = "\n ▐▛███▛█   Claude Code v2.1.353\n\n" +
	"────\n❯ Try \"refactor <filepath>\"\n────\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents\n"

// The incident: the live 2.1.353 dialog read PaneIdle, so AutoAccept logged
// agent-ready and typed its wake into "No, exit".
func TestClaudeClassifyPane_2353TrustDialogIsTrustPrompt(t *testing.T) {
	p := &ClaudeCodeProvider{}
	for _, yes := range []bool{false, true} {
		if got := p.ClassifyPane(claudeTrust2353Pane(yes)); got != PaneTrustPrompt {
			t.Errorf("highlight yes=%v: ClassifyPane = %v, want PaneTrustPrompt", yes, got)
		}
	}
	for _, footer := range []string{"enter to confirm · esc to cancel", "Enter to confirm · Esc to cancel"} {
		if got := p.ClassifyPane(claudeTrustPreApprovesPane(footer)); got != PaneTrustPrompt {
			t.Errorf("pre-approves variant, footer %q: ClassifyPane = %v, want PaneTrustPrompt", footer, got)
		}
	}
}

// An unknown footer wording leaves the dialog unrecognised as a live menu; it
// must cost a retry, never read idle.
func TestClaudeClassifyPane_UnknownTrustFooterIsNotIdle(t *testing.T) {
	pane := strings.Replace(claudeTrust2353Pane(false), "enter to confirm · esc to cancel", "press enter to continue · esc to cancel", 1)
	if claudeTrustPromptLive(pane) {
		t.Fatal("fixture must not be a recognised live menu")
	}
	if got := (&ClaudeCodeProvider{}).ClassifyPane(pane); got != PaneNotReady {
		t.Errorf("ClassifyPane = %v, want PaneNotReady", got)
	}
}

// muxcode:control
// Negative control: the dialog answered and a working composer below it reads
// idle, so the not-ready fallback cannot hold a started agent.
func TestClaudeClassifyPane_2353AnsweredDialogAboveComposerIsIdle(t *testing.T) {
	pane := claudeTrust2353Pane(true) + claudeComposer2353
	if got := (&ClaudeCodeProvider{}).ClassifyPane(pane); got != PaneIdle {
		t.Errorf("ClassifyPane = %v, want PaneIdle", got)
	}
}

func TestAcceptClaudeTrust_2353MovesToYes(t *testing.T) {
	calls := stubInjectionPane(t, "", nil)
	yes := false
	tmuxRunner = func(args ...string) error {
		*calls = append(*calls, args)
		if len(args) == 4 && args[0] == "send-keys" && args[3] == "Down" {
			yes = true
		}
		return nil
	}
	tmuxOutputRunner = func(args ...string) (string, error) {
		return claudeTrust2353Pane(yes), nil
	}
	if err := AcceptClaudeTrust("s:serve.1"); err != nil {
		t.Fatalf("AcceptClaudeTrust: %v", err)
	}
	if got := strings.Join(keyNames(*calls), ","); got != "Down,Enter" {
		t.Errorf("keys = %s, want Down,Enter", got)
	}
}

func TestCaptureInjectionTarget_UnrecognisedTrustDialogRefused(t *testing.T) {
	session := "inject-claude-trust-unknown"
	injectionTestSession(t, session)
	pane := strings.Replace(claudeTrust2353Pane(false), "enter to confirm", "press enter to continue", 1)
	calls := stubInjectionPane(t, pane, nil)

	_, err := captureInjectionTarget(session, "s:serve.1", "serve")
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("an unrecognised trust dialog must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := keyNames(*calls); len(keys) != 0 {
		t.Errorf("a refusal must type nothing, sent %v", keys)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused rows = %d, want 1", n)
	}
}

// muxcode:control
// Negative control: a 2.1.353 composer with the answered dialog above it takes
// the injection.
func TestCaptureInjectionTarget_2353ComposerPasses(t *testing.T) {
	session := "inject-claude-2353-composer"
	injectionTestSession(t, session)
	stubInjectionPane(t, claudeTrust2353Pane(true)+claudeComposer2353, nil)

	if _, err := captureInjectionTarget(session, "s:serve.1", "serve"); err != nil {
		t.Fatalf("an idle composer must take the injection, got %v", err)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 0 {
		t.Errorf("injection-refused rows = %d, want 0", n)
	}
}

func TestClaudeClassifyPane_UntrustedExitIsBlocked(t *testing.T) {
	if got := (&ClaudeCodeProvider{}).ClassifyPane(claudeUntrusted2353Pane()); got != PaneBlockedPrompt {
		t.Errorf("ClassifyPane = %v, want PaneBlockedPrompt", got)
	}
}

// muxcode:control
// Negative control: a relaunch drawn below the old exit text belongs to the
// new launch, not to the exit.
func TestClaudeUntrustedExit_RelaunchBelowIsNotTheExit(t *testing.T) {
	relaunched := claudeUntrusted2353Pane() + claudeTrust2353Pane(false)
	if claudeUntrustedExit(relaunched) {
		t.Error("a relaunched dialog below the exit text must not read as the exit")
	}
	if got := (&ClaudeCodeProvider{}).ClassifyPane(relaunched); got != PaneTrustPrompt {
		t.Errorf("ClassifyPane = %v, want PaneTrustPrompt", got)
	}
}

// A narrow pane wraps the exit text; the check must still see it.
func TestClaudeUntrustedExit_WrappedText(t *testing.T) {
	wrapped := "Claude Code didn't start because this\nfolder isn't trusted.\n$ \n"
	if !claudeUntrustedExit(wrapped) {
		t.Error("wrapped exit text must be recognised")
	}
}

// claudeQuotedExitPane is the 2026-12-21 incident: a live run agent reported a
// repro script's output, quoting the exit text, and went idle at its composer.
func claudeQuotedExitPane(footer string) string {
	return "⏺ wake at 1s: dialog then 'Claude Code didn't start because this folder isn't trusted', bash-3.2 prompt\n" +
		"────\n❯ \n────\n  " + footer + "\n"
}

// The incident: the quoted exit text read as an untrusted exit, so the daemon
// held a live, idle agent as never-started and sent it C-c three times.
func TestClaudeUntrustedExit_QuotedTextAboveLiveComposerIsNotTheExit(t *testing.T) {
	p := &ClaudeCodeProvider{}
	for _, footer := range []string{"⏵⏵ bypass permissions on (shift+tab to cycle)", "? for shortcuts"} {
		pane := claudeQuotedExitPane(footer)
		if claudeUntrustedExit(pane) {
			t.Errorf("footer %q: quoted exit text above a live composer must not read as the exit", footer)
		}
		if got := p.ClassifyPane(pane); got == PaneBlockedPrompt {
			t.Errorf("footer %q: ClassifyPane = PaneBlockedPrompt, want a live pane", footer)
		}
		if !claudeIdleContent(pane) {
			t.Errorf("footer %q: an idle composer below quoted exit text must read idle", footer)
		}
	}
}

func holdUntrustedEnv(t *testing.T, content, fg string) string {
	t.Helper()
	session := googlePaneEnv(t, "claude")
	t.Setenv("MUXCODE_RUN_CLI", "claude")
	stubGooglePane(t, content, fg)
	return session
}

// A Claude still in the foreground is alive whatever the screen shows, even
// exit text with nothing drawn after it yet.
func TestHoldUntrustedClaudeExit_ClaudeForegroundIsNotHeld(t *testing.T) {
	session := holdUntrustedEnv(t, claudeUntrusted2353Pane(), "claude.exe")
	if HoldUntrustedClaudeExit(session, "run") {
		t.Error("a pane whose foreground is claude must not be held as an untrusted exit")
	}
}

// muxcode:control
// Negative control: the shell back in the foreground below the exit text is
// the real untrusted exit, and an unreadable foreground falls back to it.
func TestHoldUntrustedClaudeExit_ShellForegroundIsHeld(t *testing.T) {
	for _, fg := range []string{"bash", ""} {
		session := holdUntrustedEnv(t, claudeUntrusted2353Pane(), fg)
		if !HoldUntrustedClaudeExit(session, "run") {
			t.Errorf("foreground %q: an untrusted exit must be held", fg)
		}
	}
}

// quotedShellPane is the second 2026-12-21 incident: run's report quoted a
// repro's shell output, leaving a shell-prompt-shaped last line and no ❯.
const quotedShellPane = "  - pane showed bash: You: command not found\n  bash-3.2$\n"

// A live Claude in the foreground is alive even when its screen quotes a
// shell prompt.
func TestClaudeIsAlive_QuotedShellPromptWithClaudeForegroundIsAlive(t *testing.T) {
	session := holdUntrustedEnv(t, quotedShellPane, "claude.exe")
	if !(&ClaudeCodeProvider{}).IsAlive(session, "run") {
		t.Error("a pane whose foreground is claude must read alive")
	}
}

// muxcode:control
// Negative control: the same screen with the shell in the foreground is an
// agent that exited.
func TestClaudeIsAlive_ShellForegroundAtShellPromptIsDead(t *testing.T) {
	session := holdUntrustedEnv(t, quotedShellPane, "bash")
	if (&ClaudeCodeProvider{}).IsAlive(session, "run") {
		t.Error("a shell foreground at a shell prompt must read dead")
	}
}

func untrustedEvents(t *testing.T, session string) []Message {
	t.Helper()
	msgs, err := Peek(session, "edit")
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	var events []Message
	for _, m := range msgs {
		if m.Action == "agent-startup-blocked" {
			events = append(events, m)
		}
	}
	return events
}

func appFolder() string { return "/tmp/app" }

// muxcode:control
// The dedup control: repeated reports write one row per role and one event per
// session.
func TestReportClaudeUntrustedExit_OneRowPerRoleOneEventPerSession(t *testing.T) {
	session := "claude-untrusted-report"
	injectionTestSession(t, session)

	for i := 0; i < 2; i++ {
		_ = ReportClaudeUntrustedExit(session, "serve", appFolder)
		_ = ReportClaudeUntrustedExit(session, "deploy", appFolder)
	}
	if n := countLifecycleEvents(t, session, "claude-untrusted-exit"); n != 2 {
		t.Errorf("claude-untrusted-exit rows = %d, want 2 (one per role)", n)
	}
	events := untrustedEvents(t, session)
	if len(events) != 1 {
		t.Fatalf("agent-startup-blocked events to edit = %d, want 1", len(events))
	}
	if !strings.Contains(events[0].Payload, "/tmp/app") || !strings.Contains(events[0].Payload, "Yes, I trust this folder") {
		t.Errorf("event must name the folder and the fix: %q", events[0].Payload)
	}
}

// Review must-fix: edit reported first was an edit-to-edit self-send the bus
// drops, and the session marker then silenced every later role.
func TestReportClaudeUntrustedExit_EditFirstStillDelivers(t *testing.T) {
	session := "claude-untrusted-edit-first"
	injectionTestSession(t, session)

	if err := ReportClaudeUntrustedExit(session, "edit", appFolder); err != nil {
		t.Fatalf("edit report: %v", err)
	}
	_ = ReportClaudeUntrustedExit(session, "serve", appFolder)
	events := untrustedEvents(t, session)
	if len(events) != 1 {
		t.Fatalf("agent-startup-blocked events to edit = %d, want exactly 1", len(events))
	}
	if events[0].From == "edit" {
		t.Errorf("event origin %q is a self-send", events[0].From)
	}
}

// Review must-fix: a failed lifecycle write must leave the role unmarked so the
// next probe writes the row and sends the event.
func TestReportClaudeUntrustedExit_LifecycleFailureRetries(t *testing.T) {
	session := "claude-untrusted-log-fail"
	injectionTestSession(t, session)
	good := os.Getenv("MUXCODE_LIFECYCLE_LOG_DIR")
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", filepath.Join(blocker, "logs"))

	if err := ReportClaudeUntrustedExit(session, "serve", appFolder); err == nil {
		t.Fatal("an unwritable lifecycle log must return an error")
	}
	if n := len(untrustedEvents(t, session)); n != 0 {
		t.Errorf("no event may go out before the row is written, got %d", n)
	}

	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", good)
	if err := ReportClaudeUntrustedExit(session, "serve", appFolder); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := countLifecycleEvents(t, session, "claude-untrusted-exit"); n != 1 {
		t.Errorf("rows after retry = %d, want 1", n)
	}
	if n := len(untrustedEvents(t, session)); n != 1 {
		t.Errorf("events after retry = %d, want 1", n)
	}
}

// Review must-fix: a failed send must leave the session unmarked so the next
// probe — of this role or another — delivers it, without a second row.
func TestReportClaudeUntrustedExit_SendFailureRetries(t *testing.T) {
	session := "claude-untrusted-send-fail"
	injectionTestSession(t, session)
	inbox := InboxPath(session, "edit")
	_ = os.Remove(inbox)
	if err := os.MkdirAll(inbox, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ReportClaudeUntrustedExit(session, "serve", appFolder); err == nil {
		t.Fatal("an unwritable edit inbox must return an error")
	}

	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	if err := ReportClaudeUntrustedExit(session, "serve", appFolder); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := countLifecycleEvents(t, session, "claude-untrusted-exit"); n != 1 {
		t.Errorf("rows = %d, want 1 — the row was written before the send failed", n)
	}
	if n := len(untrustedEvents(t, session)); n != 1 {
		t.Errorf("events after retry = %d, want 1", n)
	}
}

// Review must-fix: the stale "❯ No, exit" row above the shell read idle, so
// IsAlive called the exited agent alive and health never probed the exit.
func TestClaudeLiveness_UntrustedExitIsNotIdleOrAlive(t *testing.T) {
	pane := claudeUntrusted2353Pane()
	if claudeIdleContent(pane) {
		t.Error("an untrusted exit must not read idle")
	}
	if claudeAliveContent(pane) {
		t.Error("an untrusted exit must not read alive")
	}
}

// LoadClaudeTrust reads Claude's own record, keyed by the resolved path, and a
// trusted folder covers the folders below it (both measured on 2.1.353).
func TestClaudeTrust(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	trusted := filepath.Join(root, "repo")
	sibling := filepath.Join(root, "other")
	for _, d := range []string{filepath.Join(trusted, "sub"), sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if LoadClaudeTrust().Trusts(trusted) {
		t.Error("no state file: must read untrusted")
	}
	state := `{"projects":{"` + trusted + `":{"hasTrustDialogAccepted":true},"` + sibling + `":{"hasTrustDialogAccepted":false}}}`
	if err := os.WriteFile(filepath.Join(cfg, ".claude.json"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	trust := LoadClaudeTrust()
	if !trust.Trusts(trusted) {
		t.Error("the recorded folder must read trusted")
	}
	if !trust.Trusts(filepath.Join(trusted, "sub")) {
		t.Error("a folder below a trusted one must read trusted")
	}
	if trust.Trusts(sibling) {
		t.Error("control: a folder recorded untrusted must read untrusted")
	}
}

// Integration-test finding: "❯ No, exit" read as parked text, so deliver
// --force sent its clearing keys into the dialog.
func TestParkedInputText_TrustDialogHasNone(t *testing.T) {
	unknown := strings.Replace(claudeTrust2353Pane(false), "enter to confirm", "press enter to continue", 1)
	for name, pane := range map[string]string{
		"live dialog":    claudeTrust2353Pane(false),
		"unknown footer": unknown,
		"untrusted exit": claudeUntrusted2353Pane(),
	} {
		if got := ParkedInputText(pane); got != "" {
			t.Errorf("%s: ParkedInputText = %q, want none", name, got)
		}
	}
}

// muxcode:control
// Negative control: text typed into the 2.1.353 composer is still parked input.
func TestParkedInputText_2353ComposerTextIsParked(t *testing.T) {
	pane := strings.Replace(claudeTrust2353Pane(true)+claudeComposer2353, "❯ Try \"refactor <filepath>\"", "❯ push it", 1)
	if got := ParkedInputText(pane); got != "push it" {
		t.Errorf("ParkedInputText = %q, want %q", got, "push it")
	}
}

// muxcode:control
// Negative control: the 2.1.353 composer, the answered dialog above it, reads
// idle.
func TestClaudeLiveness_2353ComposerIsIdle(t *testing.T) {
	if !claudeIdleContent(claudeTrust2353Pane(true) + claudeComposer2353) {
		t.Error("a live composer must read idle")
	}
}
