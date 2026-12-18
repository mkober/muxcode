package bus

import (
	"os"
	"path/filepath"
)

// Gemini CLI values from its documentation; none has met a real gemini agent
// (MUX-017 decision 1), so each is unverified until the post-merge checks.
const (
	geminiBinary = "gemini"

	// GeminiDefaultModel is the model a gemini role runs with no override.
	// Unverified id.
	GeminiDefaultModel = "gemini-2.5-flash"

	// geminiIdlePrompt is the composer line the docs describe. Unverified.
	geminiIdlePrompt = ">"
)

// GeminiProvider implements Provider for Gemini CLI (`gemini`), kept for API
// key use after Google stopped serving personal sign-ins in it (MUX-017 R2).
//
// Every role launches with --approval-mode yolo — no auto_edit and no sandbox —
// with the hook guard and tool profile as the role boundary (decision 3). The
// role's prompt is its own .gemini/system-<role>.md, selected by an absolute
// GEMINI_SYSTEM_MD in the launch environment (decision 4), and
// GEMINI_CLI_TRUST_WORKSPACE with --skip-trust passes the trust check.
//
// Capabilities answer yes/no/no, as for AntigravityProvider.
type GeminiProvider struct{}

func (p *GeminiProvider) Name() string { return "gemini" }

// ConfigureLaunch resolves the definition and shared prompt, and the launch
// environment that names the role's system prompt file.
func (p *GeminiProvider) ConfigureLaunch(cfg *LaunchConfig, role string) {
	configureHookTUILaunch(cfg, role)
	cfg.Env = append(cfg.Env,
		[2]string{"GEMINI_SYSTEM_MD", GeminiSystemPromptPath(role)},
		[2]string{"GEMINI_CLI_TRUST_WORKSPACE", "true"})
}

// BuildExecArgs returns `gemini --approval-mode yolo -m <model> --skip-trust`
// for every role, read-only roles included.
func (p *GeminiProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
	return geminiBinary, []string{"--approval-mode", "yolo", "-m", resolveGeminiModel(cfg.Role), "--skip-trust"}
}

func (p *GeminiProvider) IsIdle(session, role string) bool {
	return hookTUIIsIdle(session, role, geminiIdlePrompt)
}

func (p *GeminiProvider) IsAlive(session, role string) bool {
	return hookTUIIsAlive(session, role)
}

func (p *GeminiProvider) ClassifyPane(content string) PaneState {
	return classifyHookTUIPane(content, geminiIdlePrompt)
}

func (p *GeminiProvider) AcceptStartup(_, _ string, state PaneState) bool {
	return state == PaneIdle
}

func (p *GeminiProvider) SendWakeUp(session, role string, force bool) error {
	return hookTUIWake(session, role, force)
}

// Compact types nothing: gemini's in-session compaction command is unknown.
func (p *GeminiProvider) Compact(_, _, _ string) error { return nil }

func (p *GeminiProvider) SupportsHooks() bool    { return true }
func (p *GeminiProvider) SelfPollsInbox() bool   { return false }
func (p *GeminiProvider) PaneIsEvidence() bool   { return false }
func (p *GeminiProvider) IdlePromptChar() string { return geminiIdlePrompt }

// WriteAgentConfig writes no files yet; the system prompt file and
// .gemini/settings.json arrive with MUX-017 Phase 2.
func (p *GeminiProvider) WriteAgentConfig(_ string) error { return nil }

// DetectTaskCompletion is a no-op: hooks report completion.
func (p *GeminiProvider) DetectTaskCompletion(_, _, _ string) (bool, bool, string) {
	return false, false, ""
}

// GeminiSystemPromptPath returns the absolute path of role's system prompt
// file, .gemini/system-<role>.md under the working directory. gemini resolves a
// relative GEMINI_SYSTEM_MD against its own working directory, so the launch
// passes it absolute.
func GeminiSystemPromptPath(role string) string {
	rel := filepath.Join(".gemini", "system-"+role+".md")
	if abs, err := filepath.Abs(rel); err == nil {
		return abs
	}
	return rel
}

// resolveGeminiModel returns MUXCODE_{ROLE}_MODEL, else MUXCODE_GEMINI_MODEL,
// else GeminiDefaultModel.
func resolveGeminiModel(role string) string {
	if v := os.Getenv(RoleModelEnvVar(role)); v != "" {
		return v
	}
	if v := os.Getenv("MUXCODE_GEMINI_MODEL"); v != "" {
		return v
	}
	return GeminiDefaultModel
}
