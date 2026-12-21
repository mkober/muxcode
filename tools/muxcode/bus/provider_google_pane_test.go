package bus

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	agyIdlePane     = "Done: the build passed.\n\n>\n\n"
	workingPane     = "Running run_command: go vet ./...\n  ⠋ Thinking (esc to interrupt)\n"
	stalePromptWork = "Done.\n>\nRunning run_command: go vet ./...\n"
	bareShellPane   = "Last login: Thu Dec 18\nmk@host ~ %\n"
	geminiAuthPane  = "How would you like to authenticate for this project?\n\n  ● 1. Login with Google\n    2. Use Gemini API Key\n    3. Vertex AI\n\n(Use Enter to select)\n"
	geminiFailPane  = "Failed to sign in. Message: This client is not authorized\n"
	agySignedOut    = "Not signed in. Run `agy login` to sign in.\n"
	agyTrustPane    = "Do you trust the files in this folder?\n  1. Yes\n  2. No\n"
	oldSignInScroll = "Not signed in.\n"
)

// paneStub swaps tmux for one test: captures return *content, the
// foreground-command query returns *fg (an error when empty), and every
// send-keys call is recorded.
type paneStub struct {
	content, fg string
	sent        [][]string
}

func stubGooglePane(t *testing.T, content, fg string) *paneStub {
	t.Helper()
	s := &paneStub{content: content, fg: fg}
	origRun, origQuiet, origOut := tmuxRunner, tmuxQuietRunner, tmuxOutputRunner
	tmuxRunner = func(args ...string) error { s.sent = append(s.sent, args); return nil }
	tmuxQuietRunner = func(args ...string) error { return nil }
	tmuxOutputRunner = func(args ...string) (string, error) {
		switch {
		case len(args) > 0 && args[0] == "capture-pane":
			return s.content, nil
		case len(args) > 0 && args[0] == "display-message" && args[len(args)-1] == "#{pane_current_command}":
			if s.fg == "" {
				return "", errors.New("stub: no foreground")
			}
			return s.fg, nil
		}
		return "", errors.New("stub: no pane")
	}
	t.Cleanup(func() { tmuxRunner, tmuxQuietRunner, tmuxOutputRunner = origRun, origQuiet, origOut })
	return s
}

func googlePaneEnv(t *testing.T, cli string) string {
	t.Helper()
	useTempBusDir(t)
	session := "google-pane-test"
	t.Setenv("BUS_SESSION", session)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", filepath.Join(t.TempDir(), "lifecycle"))
	t.Setenv("MUXCODE_BUILD_CLI", cli)
	return session
}

// keysTo returns the recorded send-keys calls addressed to target.
func keysTo(calls [][]string, target string) [][]string {
	var out [][]string
	for _, args := range calls {
		if len(args) > 2 && args[0] == "send-keys" && args[2] == target {
			out = append(out, args)
		}
	}
	return out
}

func editEvents(t *testing.T, session, action string) []Message {
	t.Helper()
	msgs, _ := Peek(session, "edit")
	var out []Message
	for _, m := range msgs {
		if m.Action == action {
			out = append(out, m)
		}
	}
	return out
}

// Each provider's ClassifyPane reads its idle prompt, its startup screens, and
// a pane at work as not ready. Whichever is drawn last decides: a screen below
// a stale composer is blocked, while a sign-in word above a live composer, or
// far up in scrollback, is not a startup screen (controls).
func TestGoogleCLIs_ClassifyPane(t *testing.T) {
	filler := strings.Repeat("output line\n", hookTUIScreenLines+2)
	cases := []struct {
		name    string
		p       Provider
		content string
		want    PaneState
	}{
		{"agy idle", &AntigravityProvider{}, agyIdlePane, PaneIdle},
		{"agy working", &AntigravityProvider{}, workingPane, PaneNotReady},
		{"agy half-typed request", &AntigravityProvider{}, "answer\n> half-typed request\n", PaneNotReady},
		{"agy empty pane", &AntigravityProvider{}, "", PaneNotReady},
		{"agy signed out", &AntigravityProvider{}, agySignedOut, PaneBlockedPrompt},
		{"agy trust", &AntigravityProvider{}, agyTrustPane, PaneBlockedPrompt},
		{"agy composer over sign-in words", &AntigravityProvider{}, agySignedOut + agyIdlePane, PaneIdle},
		{"agy stale composer under newer sign-in", &AntigravityProvider{}, "answer\n>\n" + agySignedOut, PaneBlockedPrompt},
		{"gemini stale composer under newer auth menu", &GeminiProvider{}, "answer\n>\n" + geminiFailPane, PaneBlockedPrompt},
		{"gemini stale composer over a screen in scrollback", &GeminiProvider{}, geminiFailPane + ">\n" + strings.Repeat("output\n", 4), PaneNotReady},
		{"agy stale prompt followed by active work", &AntigravityProvider{}, stalePromptWork, PaneNotReady},
		{"gemini stale prompt followed by active work", &GeminiProvider{}, stalePromptWork, PaneNotReady},
		{"agy prompt under an unmeasured footer line", &AntigravityProvider{}, "Done.\n>\n  status line\n", PaneNotReady},
		{"agy sign-in words in old scrollback", &AntigravityProvider{}, oldSignInScroll + filler, PaneNotReady},
		{"gemini idle", &GeminiProvider{}, "answer\n>\n", PaneIdle},
		{"gemini working", &GeminiProvider{}, workingPane, PaneNotReady},
		{"gemini auth menu", &GeminiProvider{}, geminiAuthPane, PaneBlockedPrompt},
		{"gemini sign-in failed", &GeminiProvider{}, geminiFailPane, PaneBlockedPrompt},
	}
	for _, c := range cases {
		if got := c.p.ClassifyPane(c.content); got != c.want {
			t.Errorf("%s: ClassifyPane = %v, want %v", c.name, got, c.want)
		}
	}
}

// The footer budget is read: one line under the prompt is idle with a budget
// of 1, and a second line, output drawn after the prompt, is not.
func TestHookTUIScreens_FooterBudget(t *testing.T) {
	s := hookTUIScreens{cli: "x", prompt: ">", footer: 1}
	if got := s.classify("Done.\n>\n  status line\n"); got != PaneIdle {
		t.Errorf("one footer line within a budget of 1: %v, want PaneIdle", got)
	}
	if got := s.classify("Done.\n>\nRunning run_command\n  status line\n"); got != PaneNotReady {
		t.Errorf("work drawn under the prompt past the budget: %v, want PaneNotReady", got)
	}
}

// IsIdle is true at the bare prompt and false on a pane at work (control).
func TestGoogleCLIs_IsIdle(t *testing.T) {
	for _, cli := range []string{"agy", "gemini"} {
		session := googlePaneEnv(t, cli)
		p := ResolveProvider("build")
		stubGooglePane(t, agyIdlePane, cli)
		if !p.IsIdle(session, "build") {
			t.Errorf("%s: IsIdle false at the bare > prompt", cli)
		}
		for _, busy := range []string{workingPane, stalePromptWork} {
			stubGooglePane(t, busy, cli)
			if p.IsIdle(session, "build") {
				t.Errorf("%s: IsIdle true on a pane at work: %q", cli, busy)
			}
		}
	}
}

// IsAlive follows the pane's foreground process, and reads a bare shell as
// dead; an idle agent's own > line is not a shell prompt while its process
// runs, nor when the foreground cannot be read.
func TestGoogleCLIs_IsAlive(t *testing.T) {
	cases := []struct {
		name, content, fg string
		want              bool
	}{
		{"cli running, idle prompt", agyIdlePane, "agy", true},
		{"cli running, last line >", "answer\n>\n", "node", true},
		{"bare shell", bareShellPane, "zsh", false},
		{"shell foreground drawing >", "answer\n>\n", "bash", false},
		{"foreground unreadable, last line >", "answer\n>\n", "", true},
		{"foreground unreadable, shell prompt", bareShellPane, "", false},
	}
	for _, cli := range []string{"agy", "gemini"} {
		session := googlePaneEnv(t, cli)
		p := ResolveProvider("build")
		for _, c := range cases {
			stubGooglePane(t, c.content, c.fg)
			if got := p.IsAlive(session, "build"); got != c.want {
				t.Errorf("%s %s: IsAlive = %v, want %v", cli, c.name, got, c.want)
			}
		}
	}
}

// SendWakeUp types the wake sentence, then Enter, at the idle prompt — the bare
// > included, which the injection guard would otherwise read as sh's prompt.
func TestGoogleCLIs_SendWakeUpAtIdlePrompt(t *testing.T) {
	for _, cli := range []string{"agy", "gemini"} {
		session := googlePaneEnv(t, cli)
		stub := stubGooglePane(t, "answer\n>\n", cli)
		if err := ResolveProvider("build").SendWakeUp(session, "build", false); err != nil {
			t.Fatalf("%s: SendWakeUp at the idle prompt: %v", cli, err)
		}
		typed := literalSends(stub.sent)
		if len(typed) != 1 || typed[0] != WakeSentence {
			t.Fatalf("%s: typed %q, want the wake sentence once", cli, typed)
		}
		last := stub.sent[len(stub.sent)-1]
		if last[len(last)-1] != "Enter" {
			t.Errorf("%s: last tmux call %v, want Enter after the text", cli, last)
		}
	}
}

// SendWakeUp refuses a bare shell — including one whose prompt is a bare > —
// and an unforced wake on a pane at work, typing nothing and returning
// ErrInjectionSkipped.
//
// muxcode:control
func TestGoogleCLIs_SendWakeUpRefuses(t *testing.T) {
	cases := []struct {
		name, content, fg string
		force             bool
	}{
		{"bare shell", bareShellPane, "zsh", true},
		{"shell with > prompt", "answer\n>\n", "bash", true},
		{"working, unforced", "answer\nThinking about it\n", "agy", false},
		{"stale prompt then work, unforced", stalePromptWork, "agy", false},
	}
	for _, cli := range []string{"agy", "gemini"} {
		session := googlePaneEnv(t, cli)
		for _, c := range cases {
			stub := stubGooglePane(t, c.content, c.fg)
			err := ResolveProvider("build").SendWakeUp(session, "build", c.force)
			if !errors.Is(err, ErrInjectionSkipped) {
				t.Errorf("%s %s: err = %v, want ErrInjectionSkipped", cli, c.name, err)
			}
			if typed := literalSends(stub.sent); len(typed) != 0 {
				t.Errorf("%s %s: typed %q into a pane it refused", cli, c.name, typed)
			}
		}
	}
}

// A startup screen is never typed into, even forced: the wake is skipped and
// edit hears once — naming GEMINI_API_KEY for gemini, `agy login` for agy —
// however many wakes find the pane still there.
func TestGoogleCLIs_SignInScreenReportedNeverAnswered(t *testing.T) {
	cases := []struct {
		cli, content, fix string
	}{
		{"gemini", geminiAuthPane, "GEMINI_API_KEY"},
		{"gemini", geminiFailPane, "GEMINI_API_KEY"},
		{"agy", agySignedOut, "agy login"},
		{"gemini", "answer\n>\n" + geminiFailPane, "GEMINI_API_KEY"},
		{"agy", "answer\n>\n" + agySignedOut, "agy login"},
	}
	for _, c := range cases {
		session := googlePaneEnv(t, c.cli)
		stub := stubGooglePane(t, c.content, c.cli)
		p := ResolveProvider("build")
		for i := 0; i < 2; i++ {
			if err := p.SendWakeUp(session, "build", true); !errors.Is(err, ErrInjectionSkipped) {
				t.Fatalf("%s: wake %d err = %v, want ErrInjectionSkipped", c.cli, i, err)
			}
		}
		target := PaneTarget(session, "build")
		if keys := keysTo(stub.sent, target); len(keys) != 0 {
			t.Errorf("%s: keys sent to a sign-in screen: %v", c.cli, keys)
		}
		if p.AcceptStartup(session, target, PaneBlockedPrompt) || len(keysTo(stub.sent, target)) != 0 {
			t.Errorf("%s: AcceptStartup answered the sign-in screen", c.cli)
		}
		got := editEvents(t, session, "agent-startup-blocked")
		if len(got) != 1 {
			t.Fatalf("%s: %d agent-startup-blocked events, want exactly 1", c.cli, len(got))
		}
		if !strings.Contains(got[0].Payload, c.fix) {
			t.Errorf("%s: report %q does not name %s", c.cli, got[0].Payload, c.fix)
		}
	}
}

// Compact types gemini's /compress then Enter at the idle prompt; agy, with no
// command known, types nothing — never `agy conversations compact` — and logs
// compact-unsupported.
func TestGoogleCLIs_Compact(t *testing.T) {
	session := googlePaneEnv(t, "gemini")
	stub := stubGooglePane(t, "answer\n>\n", "gemini")
	target := PaneTarget(session, "build")
	if err := ResolveProvider("build").Compact(session, "build", target); err != nil {
		t.Fatalf("gemini Compact at the idle prompt: %v", err)
	}
	if typed := literalSends(stub.sent); len(typed) != 1 || typed[0] != geminiCompactCommand {
		t.Fatalf("gemini typed %q, want %q once", typed, geminiCompactCommand)
	}
	if last := stub.sent[len(stub.sent)-1]; last[len(last)-1] != "Enter" {
		t.Errorf("gemini: last tmux call %v, want Enter after the command", last)
	}
	if !slices.Contains(lifecycleEvents(t, session), "compact-sent") {
		t.Error("gemini: no compact-sent lifecycle row")
	}

	session = googlePaneEnv(t, "agy")
	stub = stubGooglePane(t, "answer\n>\n", "agy")
	if err := ResolveProvider("build").Compact(session, "build", PaneTarget(session, "build")); err != nil {
		t.Fatalf("agy Compact: %v", err)
	}
	if len(stub.sent) != 0 {
		t.Errorf("agy Compact sent tmux keys %v, want none", stub.sent)
	}
	if !slices.Contains(lifecycleEvents(t, session), "compact-unsupported") {
		t.Error("agy: no compact-unsupported lifecycle row")
	}
}

// Compact types nothing into a pane not at its idle prompt — at work, at a
// sign-in screen, or a bare shell — and logs compact-skipped.
//
// muxcode:control
func TestGoogleCLIs_CompactRefusesNonIdlePane(t *testing.T) {
	orig := hookTUICompactWait
	hookTUICompactWait = 0
	t.Cleanup(func() { hookTUICompactWait = orig })
	cases := []struct{ name, content, fg string }{
		{"working", workingPane, "gemini"},
		{"stale prompt then work", stalePromptWork, "gemini"},
		{"sign-in screen", geminiAuthPane, "gemini"},
		{"shell with > prompt", "answer\n>\n", "bash"},
	}
	for _, c := range cases {
		session := googlePaneEnv(t, "gemini")
		stub := stubGooglePane(t, c.content, c.fg)
		if err := ResolveProvider("build").Compact(session, "build", PaneTarget(session, "build")); err != nil {
			t.Errorf("%s: Compact err = %v, want nil", c.name, err)
		}
		if typed := literalSends(stub.sent); len(typed) != 0 {
			t.Errorf("%s: typed %q into a pane not at its prompt", c.name, typed)
		}
		if !slices.Contains(lifecycleEvents(t, session), "compact-skipped") {
			t.Errorf("%s: no compact-skipped lifecycle row", c.name)
		}
	}
}

// AutoAccept's blocked-startup road reports through the provider; a provider
// with no startup screens reports nothing (control).
func TestReportBlockedStartup_ReachesEdit(t *testing.T) {
	session := googlePaneEnv(t, "gemini")
	reportBlockedStartup(session, "auto-accept", "build", &GeminiProvider{}, geminiAuthPane)
	if n := len(editEvents(t, session, "agent-startup-blocked")); n != 1 {
		t.Fatalf("gemini auth menu: %d reports to edit, want 1", n)
	}

	session = googlePaneEnv(t, "gemini")
	reportBlockedStartup(session, "auto-accept", "edit", &GeminiProvider{}, geminiAuthPane)
	if n := len(editEvents(t, session, "agent-startup-blocked")); n != 1 {
		t.Fatalf("edit's own blocked startup: %d reports to edit, want 1 — not a dropped self-send", n)
	}

	session = googlePaneEnv(t, "agy")
	reportBlockedStartup(session, "auto-accept", "build", &LocalProvider{}, geminiAuthPane)
	if n := len(editEvents(t, session, "agent-startup-blocked")); n != 0 {
		t.Fatalf("a provider with no reporter sent %d reports", n)
	}
}

// Only the role's own declared prompt, with a live non-shell foreground,
// overrides the shell-prompt reading; a Claude or Codex role never does.
func TestAgentOwnsPromptLine(t *testing.T) {
	googlePaneEnv(t, "agy")
	stubGooglePane(t, "", "agy")
	if !agentOwnsPromptLine("t", "build", ">") {
		t.Error("agy role, foreground agy, line >: want the agent's prompt")
	}
	if agentOwnsPromptLine("t", "build", "host>") {
		t.Error("a line other than the exact prompt was taken as the agent's")
	}
	t.Setenv("MUXCODE_BUILD_CLI", "claude")
	if agentOwnsPromptLine("t", "build", ">") {
		t.Error("a Claude role claimed a bare > as its prompt")
	}
	t.Setenv("MUXCODE_BUILD_CLI", "codex")
	if agentOwnsPromptLine("t", "build", ">") {
		t.Error("a Codex role claimed a bare > as its prompt")
	}
}
