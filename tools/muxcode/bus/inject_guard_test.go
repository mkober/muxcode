package bus

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// Panes from the 2026-09-09 is-advising-gateway incident, with the user's
// prompt and paths made generic. Codex 0.153.4 draws its directory-trust
// prompt inline under the banner; the wake-up typed into it made Codex quit,
// and the next wake-up landed in the shell underneath.
const (
	codexBanner = "╭────────────────────────────────────────────╮\n" +
		"│ >_ OpenAI Codex (v0.153.4)                 │\n" +
		"│ model:     loading   /model to change      │\n" +
		"│ directory: ~/repo                          │\n" +
		"╰────────────────────────────────────────────╯\n" +
		"› Ask Codex to do anything\n" +
		"  ? for shortcuts\n"

	codexTrustBlock = "> You are in /home/dev/repo\n" +
		"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection. Trusting the directory allows\n" +
		"  project-local config, hooks, and exec policies to load.\n" +
		"› 1. Yes, continue\n" +
		"  2. No, quit\n" +
		"  Press enter to continue\n"

	codexTrustPromptPane = codexBanner + codexTrustBlock

	codexComposerPane = codexBanner + codexTrustBlock +
		"› Ask Codex to do anything\n" +
		"  ? for shortcuts\n" +
		"  gpt-5.6-luna medium · ~/repo\n"

	// The command-approval prompt from the 2026-09-14 is-operations-gateway
	// incident: a read-only review agent asked to leave its sandbox to rerun
	// browser tests and parked until the node's 600s timeout.
	codexApprovalBlock = "• Running pnpm exec playwright test e2e/mode-banner.spec.ts --grep Canvas\n" +
		"  Would you like to run the following command?\n" +
		"  Environment: local\n" +
		"  Reason: May I rerun the Canvas browser tests outside the sandbox? Chromium was blocked by macOS Mach-port permissions.\n" +
		"  $ pnpm exec playwright test e2e/mode-banner.spec.ts --grep Canvas\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for commands that start with `pnpm exec playwright test` (p)\n" +
		"  3. No, and tell Codex what to do differently (esc)\n" +
		"  Press enter to confirm or esc to cancel\n"

	codexApprovalPromptPane = codexBanner + codexApprovalBlock

	codexApprovalAnsweredPane = codexBanner + codexApprovalBlock +
		"› Ask Codex to do anything\n" +
		"  ? for shortcuts\n" +
		"  gpt-5.6-luna medium · ~/repo\n"

	codexShellPane = codexTrustBlock +
		"dev@host /home/dev/repo (main)\n" +
		"->\n" +
		"dev@host /home/dev/repo (main)\n" +
		"->  You have new messages\n" +
		"-bash: You: command not found\n" +
		"dev@host /home/dev/repo (main)\n" +
		"-> "
)

// stubInjectionPane routes every capture-pane through content (or captErr)
// and records every tmux command, so the guard runs without a live session.
func stubInjectionPane(t *testing.T, content string, captErr error) *[][]string {
	t.Helper()
	origRun, origQuiet, origOut, origDelay := tmuxRunner, tmuxQuietRunner, tmuxOutputRunner, injectVerifyDelay
	var calls [][]string
	tmuxRunner = func(args ...string) error {
		calls = append(calls, args)
		return nil
	}
	tmuxQuietRunner = func(args ...string) error { return nil }
	tmuxOutputRunner = func(args ...string) (string, error) {
		if len(args) > 0 && args[0] == "capture-pane" {
			return content, captErr
		}
		return "", nil
	}
	injectVerifyDelay = 0
	t.Cleanup(func() {
		tmuxRunner, tmuxQuietRunner, tmuxOutputRunner, injectVerifyDelay = origRun, origQuiet, origOut, origDelay
	})
	return &calls
}

// sentKeys renders every send-keys call, a typed pointer expanded to the
// payload it names (expandPointer).
func sentKeys(calls [][]string) []string {
	var out []string
	for _, c := range calls {
		if len(c) > 0 && c[0] == "send-keys" {
			if argvContains(c, "-l") {
				c = append(append([]string{}, c[:len(c)-1]...), expandPointer(c[len(c)-1]))
			}
			out = append(out, strings.Join(c, " "))
		}
	}
	return out
}

func injectionTestSession(t *testing.T, session string) {
	t.Helper()
	t.Setenv("BUS_SESSION", session)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	if err := Init(session, t.TempDir()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(BusDir(session)) })
}

func TestCaptureInjectionTarget_RefusesShellPrompt(t *testing.T) {
	session := "inject-guard-shell"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexShellPane, nil)

	_, err := captureInjectionTarget(session, session+":build.1", "build")
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("shell prompt must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("a refusal must type nothing, sent %v", keys)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused lifecycle rows = %d, want 1", n)
	}
}

// Negative control: a composer is not a shell — the capture comes back and
// nothing is logged.
func TestCaptureInjectionTarget_ComposerProceeds(t *testing.T) {
	session := "inject-guard-ok"
	injectionTestSession(t, session)
	stubInjectionPane(t, codexComposerPane, nil)

	content, err := captureInjectionTarget(session, session+":build.1", "build")
	if err != nil || content != codexComposerPane {
		t.Fatalf("composer must proceed with its capture, got err=%v", err)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 0 {
		t.Errorf("no refusal expected, lifecycle rows = %d", n)
	}
}

// An unreadable pane is exactly the pane not to type into: the guard refuses
// as a plain failure, not the skip sentinel, so the daemon's receipt-gap
// recovery counts it as its one attempt (TestCheckPollHealth_RecoversOncePerGap)
// instead of re-arming every poll. Force is no exception — the daemon's
// automatic recoveries pass force too — so a forced wake-up refuses as well.
func TestCaptureInjectionTarget_CaptureFailureRefuses(t *testing.T) {
	session := "inject-guard-capfail"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, "", errors.New("no server running"))

	_, err := captureInjectionTarget(session, session+":build.1", "build")
	if err == nil || errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("capture failure must refuse as a plain failure, not a skip, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("a refusal must type nothing, sent %v", keys)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused lifecycle rows = %d, want 1", n)
	}

	sendTestRequest(t, session, "build", "MSG-CAPFAIL")
	if err := (&CodexProvider{}).SendWakeUp(session, "build", true); err == nil || errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a forced scrape-road wake-up must also refuse an unreadable pane, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("nothing may be typed blind, sent %v", keys)
	}
	if msgs, _ := Peek(session, "build"); len(msgs) != 1 {
		t.Errorf("the refused payload must stay in the inbox, have %d", len(msgs))
	}
}

// The review's bypass: a dead Claude pane keeps the composer it drew before
// dying above the shell prompt that replaced it. A ❯ anywhere must not vouch
// for the pane — only the bottom line decides. Negative controls: a live
// composer as the bottom line, and a live composer over its status bar.
func TestCaptureInjectionTarget_ShellUnderStaleComposerRefused(t *testing.T) {
	session := "inject-guard-stale"
	injectionTestSession(t, session)

	stubInjectionPane(t, "❯ run the build\n⏺ Build passed\n❯ \ndev@host ~/repo (main)\n$ ", nil)
	if _, err := captureInjectionTarget(session, session+":run.1", "run"); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("shell under a stale composer must refuse, got %v", err)
	}

	for _, live := range []string{"❯ run the build\n⏺ Build passed\n❯ ", "❯ \n▶▶ bypass permissions on (shift+tab to cycle)"} {
		stubInjectionPane(t, live, nil)
		if _, err := captureInjectionTarget(session, session+":run.1", "run"); err != nil {
			t.Errorf("live composer %q must proceed, got %v", live, err)
		}
	}
}

// The pane from the 2026-09-17 muxcode incident, captured between Claude
// Code's exit banner and bash's first prompt. Nothing here ends in a prompt
// suffix, so the shell test alone answers "not a shell" and the payload — a
// watch notify carrying $(...) — was typed into a tty bash then submitted.
// The composer the agent drew before dying sits ABOVE the banner, which is the
// ordinary shape and not an edge case: a guard reading a ❯ anywhere as "live"
// clears this exact frame.
const claudeMidExitPane = "⏺ Done — 25 commits ahead of origin/main.\n" +
	"❯ \n" +
	"▶▶ bypass permissions on (shift+tab to cycle)\n" +
	"\n" +
	"Resume this session with:\n" +
	"claude --resume 8a744341-11bf-440f-b5d2-49248447a9c0\n"

func TestCaptureInjectionTarget_RefusesMidExitPane(t *testing.T) {
	session := "inject-guard-midexit"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, claudeMidExitPane, nil)

	if _, shell := paneEndsAtShellPrompt(claudeMidExitPane); shell {
		t.Fatal("fixture no longer reproduces the gap: it already reads as a shell")
	}

	_, err := captureInjectionTarget(session, session+":edit.1", "edit")
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a mid-exit pane must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("a refusal must type nothing, sent %v", keys)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused lifecycle rows = %d, want 1", n)
	}
}

// A narrow pane soft-wraps the banner mid-phrase and pushes it off any fixed
// tail; capture carries no -J to rejoin it. Both shapes must still refuse.
func TestCaptureInjectionTarget_RefusesWrappedExitBanner(t *testing.T) {
	session := "inject-guard-midexit-wrap"
	injectionTestSession(t, session)

	wrapped := "⏺ Done.\n" +
		"❯ \n" +
		"\n" +
		"Resume this sessio\n" +
		"n with:\n" +
		"claude --resume 8a744341-11bf-4\n" +
		"40f-b5d2-49248447a9c0\n"
	if strings.Contains(wrapped, agentExitBanner) {
		t.Fatal("fixture no longer reproduces the wrap: the banner is intact")
	}
	if !strings.Contains(wrapped, idlePromptChar) {
		t.Fatal("fixture must keep the pre-exit composer above the banner")
	}
	stubInjectionPane(t, wrapped, nil)
	if _, err := captureInjectionTarget(session, session+":edit.1", "edit"); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a wrapped exit banner must refuse, got %v", err)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused lifecycle rows = %d, want 1", n)
	}
}

// The banner survives in scrollback after the relaunch, so a live composer —
// not a line count — is what keeps the healthy pane that replaced it
// deliverable. Negative control: blank lines under the banner still refuse.
func TestCaptureInjectionTarget_MidExitYieldsToLiveComposer(t *testing.T) {
	session := "inject-guard-midexit-anchor"
	injectionTestSession(t, session)

	relaunched := claudeMidExitPane +
		"⏺ Restarted.\n❯ \n▶▶ bypass permissions on (shift+tab to cycle)\n"
	stubInjectionPane(t, relaunched, nil)
	if _, err := captureInjectionTarget(session, session+":edit.1", "edit"); err != nil {
		t.Fatalf("a relaunched agent under a scrolled-up banner must proceed, got %v", err)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 0 {
		t.Errorf("no refusal expected for a live pane, lifecycle rows = %d", n)
	}

	stubInjectionPane(t, claudeMidExitPane+"\n\n", nil)
	if _, err := captureInjectionTarget(session, session+":edit.1", "edit"); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("blank lines under the banner must still refuse, got %v", err)
	}
}

// A capture wide enough to span exit → relaunch → exit carries a composer
// below its FIRST banner and nothing below its last. Only the newest exit
// describes the pane being typed into.
func TestCaptureInjectionTarget_RefusesSecondExitAfterRelaunch(t *testing.T) {
	session := "inject-guard-midexit-twice"
	injectionTestSession(t, session)

	twice := claudeMidExitPane +
		"⏺ Restarted.\n❯ \n" +
		claudeMidExitPane
	if strings.Count(stripWhitespace(twice), stripWhitespace(agentExitBanner)) != 2 {
		t.Fatal("fixture must carry two exit banners")
	}
	stubInjectionPane(t, twice, nil)
	if _, err := captureInjectionTarget(session, session+":edit.1", "edit"); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("the newest exit must decide, got %v", err)
	}
}

func TestCodexAcceptStartup_TrustPromptPressesEnter(t *testing.T) {
	calls := stubInjectionPane(t, "", nil)
	p := &CodexProvider{}

	if p.AcceptStartup("s", "s:build.1", PaneTrustPrompt) {
		t.Error("a trust prompt is not the end of startup")
	}
	if keys := sentKeys(*calls); len(keys) != 1 || keys[0] != "send-keys -t s:build.1 Enter" {
		t.Errorf("trust prompt must be answered with exactly one Enter, sent %v", keys)
	}

	*calls = nil
	if !p.AcceptStartup("s", "s:build.1", PaneIdle) {
		t.Error("PaneIdle ends startup")
	}
	if p.AcceptStartup("s", "s:build.1", PaneNotReady) {
		t.Error("PaneNotReady is not the end of startup")
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("no startup prompt, no keys — sent %v", keys)
	}
}

// The hook road is where the incident happened: the fixed wake sentence was
// typed with nothing checked first.
func TestCodexSendWakeUp_HookRoadRefusesShell(t *testing.T) {
	session := "inject-codex-shell"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexShellPane, nil)

	err := (&CodexProvider{hooks: true}).SendWakeUp(session, "build", true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("shell pane must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("nothing may be typed into a shell, sent %v", keys)
	}
}

func TestCodexSendWakeUp_HookRoadAnswersTrustPromptAndDefers(t *testing.T) {
	session := "inject-codex-trust"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexTrustPromptPane, nil)

	err := (&CodexProvider{hooks: true}).SendWakeUp(session, "build", true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("trust prompt must defer with ErrInjectionSkipped, got %v", err)
	}
	keys := sentKeys(*calls)
	if len(keys) != 1 || !strings.HasSuffix(keys[0], " Enter") {
		t.Fatalf("trust prompt must receive exactly one Enter, sent %v", keys)
	}
	if strings.Contains(strings.Join(keys, "\n"), WakeSentence) {
		t.Error("the wake sentence must not be typed into the trust prompt")
	}
	if n := countLifecycleEvents(t, session, "trust-prompt"); n != 1 {
		t.Errorf("trust-prompt auto-accept lifecycle rows = %d, want 1", n)
	}
}

// The answered pane is the load-bearing case: Codex draws the prompt inline, so
// its text stays in scrollback forever. Matching the marker alone would deny
// every later turn with an Escape — Codex's interrupt — killing real work.
func TestCodexApprovalPromptLive_TailAnchored(t *testing.T) {
	if !codexApprovalPromptLive(codexApprovalPromptPane) {
		t.Error("a live approval prompt must be detected")
	}
	if codexApprovalPromptLive(codexApprovalAnsweredPane) {
		t.Error("an answered prompt in scrollback must not count as live")
	}
	if codexApprovalPromptLive(codexComposerPane) {
		t.Error("a composer with no prompt must not count")
	}
}

// Pins the classification order: the error test matches "Error" anywhere in the
// captured scrollback, so ahead of it an approval prompt would read NotReady
// and be restarted instead of answered.
func TestCodexClassifyPane_ApprovalPromptBeatsScrollbackError(t *testing.T) {
	p := &CodexProvider{}
	if got := p.ClassifyPane(codexApprovalPromptPane); got != PaneApprovalPrompt {
		t.Errorf("ClassifyPane = %v, want PaneApprovalPrompt", got)
	}
	withError := codexBanner + "Error: previous run failed\n" + codexApprovalBlock
	if got := p.ClassifyPane(withError); got != PaneApprovalPrompt {
		t.Errorf("ClassifyPane with a stale error line = %v, want PaneApprovalPrompt", got)
	}
}

// The prompt is answered "no" and the payload deferred — never typed, since it
// would be consumed as the prompt's answer.
func TestCodexSendWakeUp_ApprovalPromptDeniedAndDefers(t *testing.T) {
	session := "inject-codex-approval"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexApprovalPromptPane, nil)
	sendTestRequest(t, session, "build", "MSG-CODEX-APPROVAL")

	err := (&CodexProvider{}).SendWakeUp(session, "build", true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("approval prompt must defer with ErrInjectionSkipped, got %v", err)
	}
	keys := sentKeys(*calls)
	if len(keys) != 1 || !strings.HasSuffix(keys[0], " Escape") {
		t.Fatalf("approval prompt must receive exactly one Escape, sent %v", keys)
	}
	if strings.Contains(strings.Join(keys, "\n"), "MSG-CODEX-APPROVAL") {
		t.Error("the payload must not be typed into the approval prompt")
	}
	if msgs, _ := Peek(session, "build"); len(msgs) != 1 {
		t.Errorf("deferred message must stay in the inbox, have %d", len(msgs))
	}
	if n := countLifecycleEvents(t, session, "approval-prompt"); n != 1 {
		t.Errorf("approval-prompt auto-deny lifecycle rows = %d, want 1", n)
	}
}

// Denying is only correct where the answer cannot be yes. A role running with
// `-a never` executes without prompting, so it must never be swept in — an
// Escape there would interrupt real work.
func TestCodexRoleIsReadOnly_OnlyOnRequestRoles(t *testing.T) {
	for _, role := range []string{"review", "analyze"} {
		if !CodexRoleIsReadOnly(role) {
			t.Errorf("%s runs -a on-request and can raise an approval prompt", role)
		}
	}
	for _, role := range []string{"build", "test", "deploy", "edit", "commit"} {
		if CodexRoleIsReadOnly(role) {
			t.Errorf("%s runs -a never — denying its pane would interrupt real work", role)
		}
	}
}

// Scrape road (no hooks): the wake sentence is what gets typed (MUX-262), and
// the refusal must type nothing and leave the message in the inbox for the next
// cycle.
func TestCodexSendWakeUp_ScrapeRoadRefusesShellAndKeepsInbox(t *testing.T) {
	session := "inject-codex-scrape"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexShellPane, nil)
	sendTestRequest(t, session, "build", "MSG-CODEX-SHELL")

	err := (&CodexProvider{}).SendWakeUp(session, "build", true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("shell pane must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("nothing may be typed into a shell, sent %v", keys)
	}
	if msgs, _ := Peek(session, "build"); len(msgs) != 1 {
		t.Errorf("refused message must stay in the inbox, have %d", len(msgs))
	}
}

// The relaunch path end to end: the first wake-up finds the trust prompt and
// answers it; the next finds the composer and injects.
func TestCodexSendWakeUp_TrustPromptThenComposerInjects(t *testing.T) {
	session := "inject-codex-transition"
	injectionTestSession(t, session)
	p := &CodexProvider{hooks: true}

	calls := stubInjectionPane(t, codexTrustPromptPane, nil)
	if err := p.SendWakeUp(session, "build", true); !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("first wake-up must answer the prompt and defer, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 1 || !strings.HasSuffix(keys[0], " Enter") {
		t.Fatalf("first wake-up must send exactly one Enter, sent %v", keys)
	}

	calls = stubInjectionPane(t, codexComposerPane, nil)
	if err := p.SendWakeUp(session, "build", true); err != nil {
		t.Fatalf("second wake-up must inject at the composer, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 2 || !strings.Contains(keys[0], "-l -- "+WakeSentence) {
		t.Errorf("second wake-up must type the wake sentence then Enter, sent %v", keys)
	}
}

// Positive control: at the composer the hook road types the sentence, then
// Enter — the guard must not swallow a legitimate wake-up.
func TestCodexSendWakeUp_HookRoadInjectsAtComposer(t *testing.T) {
	session := "inject-codex-ok"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexComposerPane, nil)

	if err := (&CodexProvider{hooks: true}).SendWakeUp(session, "build", true); err != nil {
		t.Fatalf("composer must accept the wake-up, got %v", err)
	}
	keys := sentKeys(*calls)
	if len(keys) != 2 || !strings.Contains(keys[0], "-l -- "+WakeSentence) || !strings.HasSuffix(keys[1], " Enter") {
		t.Errorf("expected the wake sentence then Enter, sent %v", keys)
	}
}

// The 2026-09 incident typed message CONTENT into a shell, which is command
// execution; since MUX-262 only the fixed wake sentence is typed, and the
// refusal still types nothing and leaves the message in the inbox.
func TestOpenCodeSendWakeUp_RefusesShellAndKeepsInbox(t *testing.T) {
	session := "inject-opencode-shell"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, codexShellPane, nil)
	sendTestRequest(t, session, "run", "MSG-SHELL")

	err := (&OpenCodeProvider{}).SendWakeUp(session, "run", true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("shell pane must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("nothing may be typed into a shell, sent %v", keys)
	}
	if msgs, _ := Peek(session, "run"); len(msgs) != 1 {
		t.Errorf("refused message must stay in the inbox, have %d", len(msgs))
	}
}

func TestOpenCodeSendWakeUp_InjectsAtComposer(t *testing.T) {
	session := "inject-opencode-ok"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, "╭──────╮\n│ >    │\n╰──────╯", nil)
	sendTestRequest(t, session, "run", "MSG-OK")

	if err := (&OpenCodeProvider{}).SendWakeUp(session, "run", true); err != nil {
		t.Fatalf("composer must accept the wake-up, got %v", err)
	}
	keys := sentKeys(*calls)
	joined := strings.Join(keys, "\n")
	if strings.Contains(joined, "do the thing") {
		t.Errorf("the payload must not be typed, sent %q", joined)
	}
	if len(keys) != 2 || !strings.HasSuffix(keys[0], " -l -- "+InboxPointerSentence) || !strings.HasSuffix(keys[1], " Enter") {
		t.Errorf("expected the pointer sentence then Enter, sent %q", joined)
	}
	if msgs, _ := Peek(session, "run"); len(msgs) != 1 || msgs[0].ID != "MSG-OK" {
		t.Errorf("the request must wait for the agent's own `muxcode inbox`, have %+v", msgs)
	}
}

// MUX-010, restated for MUX-262: a payload that reaches a listenerless wake
// road with newlines in it — what a `--payload-file` send carries — can no
// longer be split by a newline typed into the composer (which is Enter, and
// would submit the prompt mid-payload with its reply instruction left to
// arrive as a second, orphaned prompt), because no payload is typed: the road
// types its one-line fixed sentence and the row waits whole, newlines intact,
// with its own To reply line for the agent's `muxcode inbox`. Control: a
// one-line payload takes the same road and is kept the same way.
func TestTypedWakeRoads_MultiLinePayloadsNeverReachThePane(t *testing.T) {
	for _, road := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex scrape road", &CodexProvider{}, codexComposerPane},
	} {
		for _, c := range []struct {
			name, payload string
		}{
			{"two lines", "line one\nline two\r\nline three"},
			{"control: one line", "do the thing"},
		} {
			t.Run(road.name+"/"+c.name, func(t *testing.T) {
				session := "inject-flatten"
				injectionTestSession(t, session)
				calls := stubInjectionPane(t, road.pane, nil)
				m := Message{ID: "R1", From: "edit", To: "run", Type: "request", Action: "run", Payload: c.payload}
				if err := SendNoCC(session, m); err != nil {
					t.Fatal(err)
				}
				if err := road.provider.SendWakeUp(session, "run", true); err != nil {
					t.Fatalf("SendWakeUp: %v", err)
				}
				typed := typedLiterals(*calls)
				if len(typed) != 1 {
					t.Fatalf("typed text calls = %q, want one", typed)
				}
				if want := wakeSentence(road.provider, session, "run"); typed[0] != want {
					t.Errorf("typed %q, want exactly the fixed sentence %q", typed[0], want)
				}
				if strings.ContainsAny(typed[0], "\r\n") || strings.Contains(typed[0], "line one") || strings.Contains(typed[0], "do the thing") {
					t.Errorf("typed %q, want one line holding no payload text", typed[0])
				}
				rows, _ := Peek(session, "run")
				if len(rows) != 1 || rows[0].Payload != c.payload {
					t.Fatalf("the row must wait whole, newlines intact, have %+v", rows)
				}
				if !strings.Contains(FormatMessage(rows[0]), "--reply-to R1") {
					t.Errorf("the queued row must carry its own reply line: %q", FormatMessage(rows[0]))
				}
			})
		}
	}
}

// Claude's wake path is reached by `deliver --force`, which skips the idle
// gate — the one road that can type into a dead Claude pane.
func TestSendWakeUpWithText_ClaudeRefusesShell(t *testing.T) {
	session := "inject-claude-shell"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, "dev@host ~/repo (main)\n$ ", nil)

	err := SendWakeUpWithText(session, "run", &ClaudeCodeProvider{}, WakeSentence, true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("shell pane must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("nothing may be typed into a shell, sent %v", keys)
	}

	calls = stubInjectionPane(t, "❯ ", nil)
	if err := SendWakeUpWithText(session, "run", &ClaudeCodeProvider{}, WakeSentence, true); err != nil {
		t.Fatalf("idle composer must accept the wake-up, got %v", err)
	}
	joined := strings.Join(sentKeys(*calls), "\n")
	if !strings.Contains(joined, "-l -- "+WakeSentence) || !strings.Contains(joined, " Enter") {
		t.Errorf("expected the sentence then Enter at the composer, sent %q", joined)
	}
}

// claudeStartingPane is Claude Code between its banner and its composer: no
// shell prompt, no exit banner, no trust dialog yet — the frame every check
// before MUX-262 passed, and the one a notification was typed into at 11:23:31
// on 2026-12-18.
const claudeStartingPane = "dev@host ~/repo $ muxcode agent launch plan\n" +
	"╭──────────────────────────────────────╮\n" +
	"│ ✻ Welcome to Claude Code             │\n" +
	"╰──────────────────────────────────────╯\n"

// MUX-262 Phase 3: nothing is typed before the agent's composer is drawn, and
// force is no exception. Control: the same pane once the composer is drawn
// accepts the wake.
func TestSendWakeUpWithText_WaitsForComposer(t *testing.T) {
	session := "inject-claude-starting"
	injectionTestSession(t, session)
	calls := stubInjectionPane(t, claudeStartingPane, nil)

	err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", true)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a pane with no composer must refuse with ErrInjectionSkipped, got %v", err)
	}
	if keys := sentKeys(*calls); len(keys) != 0 {
		t.Errorf("no key may reach a starting pane, sent %v", keys)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused lifecycle rows = %d, want 1", n)
	}

	calls = stubInjectionPane(t, claudeStartingPane+"\n❯ \n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n", nil)
	if err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", true); err != nil {
		t.Fatalf("a drawn composer must accept the wake, got %v", err)
	}
	if joined := strings.Join(sentKeys(*calls), "\n"); !strings.HasSuffix(joined, " Enter") {
		t.Errorf("expected the wake submitted at the composer, sent %q", joined)
	}
}

// stubForegroundSequence serves an empty composer for every capture; see
// stubPaneAndForeground.
func stubForegroundSequence(t *testing.T, foreground ...string) *[][]string {
	t.Helper()
	return stubPaneAndForeground(t, "❯ \n  ⏵⏵ bypass permissions on (shift+tab to cycle)", foreground...)
}

// stubPaneAndForeground serves capture for every capture-pane and the given
// pane_current_command answers in order, the last repeating, and records every
// tmux command.
func stubPaneAndForeground(t *testing.T, capture string, foreground ...string) *[][]string {
	t.Helper()
	calls := stubInjectionPane(t, capture, nil)
	asked := 0
	tmuxOutputRunner = func(args ...string) (string, error) {
		if len(args) > 0 && args[0] == "capture-pane" {
			return capture, nil
		}
		if strings.Contains(strings.Join(args, " "), "pane_current_command") {
			i := asked
			if i >= len(foreground) {
				i = len(foreground) - 1
			}
			asked++
			return foreground[i], nil
		}
		return "", nil
	}
	return calls
}

// MUX-262 Phase 3, the reproduced sequence: Claude exits between the typed
// text and its Enter. The Enter is withheld, the typed line is erased, and the
// row is injection-refused. Control: an agent still in the foreground gets
// its Enter. The foreground answers are, in order: before the first key,
// after the preamble, before the Enter.
func TestSendWakeUpWithText_WithholdsEnterWhenShellTakesThePane(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	session := "inject-claude-exits"
	injectionTestSession(t, session)
	calls := stubForegroundSequence(t, "claude", "claude", "bash")

	err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", false)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a pane that became a shell must refuse with ErrInjectionSkipped, got %v", err)
	}
	keys := sentKeys(*calls)
	typedAt, clearedAt := -1, -1
	for i, k := range keys {
		if strings.Contains(k, "-l -- You have 2 new messages") {
			typedAt = i
		}
		if strings.Contains(k, "C-u") {
			clearedAt = i
		}
		if strings.HasSuffix(k, " Enter") {
			t.Errorf("Enter reached a shell: %v", keys)
		}
	}
	if typedAt < 0 || clearedAt < typedAt {
		t.Errorf("the typed text must be erased after it was typed, sent %v", keys)
	}
	if n := countLifecycleEvents(t, session, "injection-refused"); n != 1 {
		t.Errorf("injection-refused lifecycle rows = %d, want 1", n)
	}

	calls = stubForegroundSequence(t, "claude")
	if err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", false); err != nil {
		t.Fatalf("an agent in the foreground must get its Enter, got %v", err)
	}
	if joined := strings.Join(sentKeys(*calls), "\n"); !strings.HasSuffix(joined, " Enter") {
		t.Errorf("expected the wake submitted, sent %q", joined)
	}
}

// A shell is refused whatever its prompt looks like: a ❯-prompt shell in the
// foreground from the start gets no key at all — not even the preamble's
// Escape. The paired success control is the agent-foreground case in
// TestSendWakeUpWithText_WithholdsEnterWhenShellTakesThePane.
//
// muxcode:control
func TestSendWakeUpWithText_RefusesShellBeforeAnyKey(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	session := "inject-claude-standin"
	injectionTestSession(t, session)
	calls := stubForegroundSequence(t, "bash")

	err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", false)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a ❯-prompt shell must refuse with ErrInjectionSkipped, got %v", err)
	}
	for _, k := range sentKeys(*calls) {
		if strings.HasSuffix(k, " Escape") || strings.Contains(k, " -l ") || strings.HasSuffix(k, " Enter") {
			t.Errorf("no key may reach a shell, sent %q", k)
		}
	}
}

// MUX-262 review: the first Enter is dropped and the agent exits before the
// retry. The retry's guard refuses — no second Escape, no second Enter — and
// the refusal is returned so no delivery is recorded. Control: a live agent's
// parked text is re-submitted.
func TestSendWakeUpWithText_EnterRetryRefusedAfterAgentExits(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	session := "inject-claude-retry"
	injectionTestSession(t, session)
	parked := "❯ You have 2 new messages\n  ⏵⏵ bypass permissions on (shift+tab to cycle)"
	count := func(calls [][]string, suffix string) int {
		n := 0
		for _, k := range sentKeys(calls) {
			if strings.HasSuffix(k, suffix) {
				n++
			}
		}
		return n
	}

	calls := stubPaneAndForeground(t, parked, "claude", "claude", "claude", "bash")
	err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", false)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("a retry into an exited agent must refuse with ErrInjectionSkipped, got %v", err)
	}
	if n := count(*calls, " Enter"); n != 1 {
		t.Errorf("Enter sent %d times, want only the first: %v", n, sentKeys(*calls))
	}
	if n := count(*calls, " Escape"); n != 1 {
		t.Errorf("Escape sent %d times, want only the first preamble's: %v", n, sentKeys(*calls))
	}

	calls = stubPaneAndForeground(t, parked, "claude")
	if err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", false); err != nil {
		t.Fatalf("a live agent's retry must proceed, got %v", err)
	}
	if n := count(*calls, " Enter"); n < 2 {
		t.Errorf("a live agent's parked text must be re-submitted, Enter sent %d times", n)
	}
}

// MUX-262 review: OpenCode's dropped-Enter retry carries the guard — the first
// Enter is dropped (the sentence stays parked) and the agent exits before the
// retry, so no second Enter reaches the shell. The message stays queued either
// way: the agent reads it with `muxcode inbox`. Control: a live agent's parked
// sentence is re-submitted.
func TestOpenCodeSendWakeUp_GuardedEnterRetry(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	parked := "╭──────╮\n│ > " + InboxPointerSentence + " │\n╰──────╯"
	enters := func(calls [][]string) int {
		n := 0
		for _, k := range sentKeys(calls) {
			if strings.HasSuffix(k, " Enter") {
				n++
			}
		}
		return n
	}

	session := "inject-opencode-exit"
	injectionTestSession(t, session)
	calls := stubPaneAndForeground(t, parked, "opencode", "opencode", "bash")
	sendTestRequest(t, session, "run", "MSG-EXIT")
	_ = (&OpenCodeProvider{}).SendWakeUp(session, "run", true)
	if n := enters(*calls); n != 1 {
		t.Errorf("an agent that exited before the retry must get no second Enter, sent %d", n)
	}
	if msgs, _ := Peek(session, "run"); len(msgs) != 1 {
		t.Errorf("the message must stay queued, have %d", len(msgs))
	}

	session = "inject-opencode-live"
	injectionTestSession(t, session)
	calls = stubPaneAndForeground(t, parked, "opencode")
	sendTestRequest(t, session, "run", "MSG-LIVE")
	if err := (&OpenCodeProvider{}).SendWakeUp(session, "run", true); err != nil {
		t.Fatalf("a live agent must accept the wake, got %v", err)
	}
	if n := enters(*calls); n < 2 {
		t.Errorf("a live agent's parked sentence must be re-submitted, Enter sent %d times", n)
	}
}

// The Escape preamble is what cancels a trust dialog drawn after the first
// check: a shell in the foreground after it means no text is typed at all.
func TestSendWakeUpWithText_TypesNothingWhenPreambleEndsTheAgent(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	session := "inject-claude-preamble"
	injectionTestSession(t, session)
	calls := stubForegroundSequence(t, "claude", "bash")

	err := SendWakeUpWithText(session, "plan", &ClaudeCodeProvider{}, "You have 2 new messages", false)
	if !errors.Is(err, ErrInjectionSkipped) {
		t.Fatalf("got %v, want ErrInjectionSkipped", err)
	}
	for _, k := range sentKeys(*calls) {
		if strings.Contains(k, " -l ") || strings.HasSuffix(k, " Enter") {
			t.Errorf("nothing may be typed or submitted after the preamble ended the agent, sent %q", k)
		}
	}
}
