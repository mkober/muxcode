package bus

import (
	"encoding/json"
	"os"
	"strings"
	"time"
)

// Antigravity CLI facts measured on agy 1.6.0 (MUX-017, "Measured live").
const (
	agyBinary = "agy"

	// agyIdlePrompt is the composer's bare ">" line, from the user's screenshot
	// of the interactive TUI; the TUI itself is unmeasured by any test.
	agyIdlePrompt = ">"
)

// AntigravityProvider implements Provider for Antigravity CLI (`agy`), the
// primary Google provider since the user's retarget of 2026-12-18 (MUX-017).
//
// Every role launches unattended with --dangerously-skip-permissions: measured
// live (T2), PreToolUse still fires and a deny is honoured under it, so the
// hook guard and tool profile stay the role boundary (decision 3). The role's
// prompt reaches agy as an agent file selected with --agent <role> (T6), and
// the workspace is trusted for that session only through --settings, which agy
// never saves. With no model configured no --model flag is passed and agy uses
// the account's own default.
//
// It answers yes/no/no to the three capability questions, as a hook-road Codex
// agent does: hooks report, no background listener polls the inbox, and the
// pane is not evidence.
type AntigravityProvider struct{}

func (p *AntigravityProvider) Name() string { return "agy" }

// ConfigureLaunch resolves the role's definition and shared prompt, which
// WriteAgentConfig folds into the agy agent file.
func (p *AntigravityProvider) ConfigureLaunch(cfg *LaunchConfig, role string) {
	configureHookTUILaunch(cfg, role)
}

// BuildExecArgs returns `agy --dangerously-skip-permissions --agent <role>
// --settings <trust> [--model <m>]` for every role, read-only roles included:
// no --sandbox and no --mode plan. --settings is omitted only when the working
// directory cannot be resolved, leaving agy to ask for trust itself.
func (p *AntigravityProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
	args := []string{"--dangerously-skip-permissions", "--agent", cfg.Role}
	if settings, ok := agyTrustSettings(); ok {
		args = append(args, "--settings", settings)
	}
	if model := resolveAgyModel(cfg.Role); model != "" {
		args = append(args, "--model", model)
	}
	return agyBinary, args
}

func (p *AntigravityProvider) IsIdle(session, role string) bool {
	return hookTUIIsIdle(session, role, agyIdlePrompt)
}

func (p *AntigravityProvider) IsAlive(session, role string) bool {
	return hookTUIIsAlive(session, role)
}

func (p *AntigravityProvider) ClassifyPane(content string) PaneState {
	return classifyHookTUIPane(content, agyIdlePrompt)
}

func (p *AntigravityProvider) AcceptStartup(_, _ string, state PaneState) bool {
	return state == PaneIdle
}

func (p *AntigravityProvider) SendWakeUp(session, role string, force bool) error {
	return hookTUIWake(session, role, force)
}

// Compact types nothing: agy's in-session compaction command is unknown, and
// `agy conversations compact` acts on idle saved conversations, not this one.
func (p *AntigravityProvider) Compact(_, _, _ string) error { return nil }

func (p *AntigravityProvider) SupportsHooks() bool    { return true }
func (p *AntigravityProvider) SelfPollsInbox() bool   { return false }
func (p *AntigravityProvider) PaneIsEvidence() bool   { return false }
func (p *AntigravityProvider) IdlePromptChar() string { return agyIdlePrompt }

// WriteAgentConfig writes no files yet; the agent file and hooks.json arrive
// with MUX-017 Phase 2.
func (p *AntigravityProvider) WriteAgentConfig(_ string) error { return nil }

// DetectTaskCompletion is a no-op: hooks report completion.
func (p *AntigravityProvider) DetectTaskCompletion(_, _, _ string) (bool, bool, string) {
	return false, false, ""
}

// resolveAgyModel returns MUXCODE_{ROLE}_MODEL, else MUXCODE_AGY_MODEL, else
// "" — no --model flag, so agy picks the signed-in account's default.
func resolveAgyModel(role string) string {
	if v := os.Getenv(RoleModelEnvVar(role)); v != "" {
		return v
	}
	return os.Getenv("MUXCODE_AGY_MODEL")
}

// agyTrustSettings returns the --settings JSON trusting the working directory
// for this session only. agy refuses an unknown key, so it carries exactly
// trustedWorkspaces.
func agyTrustSettings() (string, bool) {
	wd, err := os.Getwd()
	if err != nil || wd == "" {
		return "", false
	}
	b, err := json.Marshal(map[string][]string{"trustedWorkspaces": {wd}})
	if err != nil {
		return "", false
	}
	return string(b), true
}

// --- Shared by the hook-road Google CLIs (agy, gemini) ---

// hookTUIPromptLines is how many trailing non-blank lines may hold the idle
// prompt: a TUI may draw a status line or two beneath its composer.
const hookTUIPromptLines = 4

// configureHookTUILaunch sets the definition and shared prompt both Google
// providers fold into their per-role prompt file.
func configureHookTUILaunch(cfg *LaunchConfig, role string) {
	cfg.Agent = AgentFileName(role)
	if cfg.Agent != "" {
		cfg.AgentFile, _ = ResolveAgentFile(cfg.Agent, resolveInstallDir())
	}
	cfg.SharedPrompt = BuildSharedPrompt(role)
}

// paneShowsPromptLine reports whether one of content's last few non-blank
// lines is exactly prompt.
func paneShowsPromptLine(content, prompt string) bool {
	for _, line := range lastNonEmptyLines(content, hookTUIPromptLines) {
		if line == prompt {
			return true
		}
	}
	return false
}

func hookTUIIsIdle(session, role, prompt string) bool {
	content, err := TmuxCapturePaneLines(PaneTarget(session, role), injectionGuardLines)
	return err == nil && paneShowsPromptLine(content, prompt)
}

// hookTUIIsAlive is false only on positive evidence of death — a bare shell
// prompt; an unreadable pane is indeterminate and reads alive.
func hookTUIIsAlive(session, role string) bool {
	content, err := TmuxCapturePaneLines(PaneTarget(session, role), injectionGuardLines)
	if err != nil {
		return true
	}
	return !isShellPrompt(strings.Split(content, "\n"))
}

func classifyHookTUIPane(content, prompt string) PaneState {
	if paneShowsPromptLine(content, prompt) {
		return PaneIdle
	}
	return PaneNotReady
}

// hookTUIWake types the fixed wake sentence through the injection guard, text
// and Enter as separate writes. The agent's own `muxcode inbox` consumes and
// receipts; nothing is consumed here.
func hookTUIWake(session, role string, force bool) error {
	target := PaneTarget(session, role)
	if !force {
		if err := unforcedWakeGate(session, role); err != nil {
			return err
		}
	}
	if _, err := captureInjectionTarget(session, target, role); err != nil {
		return err
	}
	if err := TmuxSendLiteral(target, WakeSentence); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return TmuxSendEnter(target)
}
