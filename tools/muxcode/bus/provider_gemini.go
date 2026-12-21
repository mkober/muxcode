package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

	// geminiPromptFooterLines is how many lines gemini draws under its prompt; 0 fails closed.
	geminiPromptFooterLines = 0

	// Startup screens: auth menu and sign-in refusal seen here, trust dialog from the docs.
	geminiAuthMenuText     = "How would you like to authenticate for this project?"
	geminiSignInFailedText = "Failed to sign in"
	geminiTrustText        = "Do you trust this folder?"

	// geminiCompactCommand summarizes the running chat in place, per the docs. Unverified.
	geminiCompactCommand = "/compress"
)

// geminiScreens is gemini's pane vocabulary, built from the constants above.
var geminiScreens = hookTUIScreens{
	cli:       "gemini",
	prompt:    geminiIdlePrompt,
	footer:    geminiPromptFooterLines,
	signIn:    []string{geminiAuthMenuText, geminiSignInFailedText},
	trust:     []string{geminiTrustText},
	signInFix: "set GEMINI_API_KEY in the environment or ~/.config/muxcode/config (personal Google sign-in no longer works in gemini)",
	compact:   geminiCompactCommand,
}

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
	return hookTUIIsIdle(session, role, geminiScreens)
}

func (p *GeminiProvider) IsAlive(session, role string) bool {
	return hookTUIIsAlive(session, role, geminiScreens)
}

func (p *GeminiProvider) ClassifyPane(content string) PaneState {
	return geminiScreens.classify(content)
}

// AcceptStartup answers nothing: the authentication menu is reported naming
// GEMINI_API_KEY, never typed into.
func (p *GeminiProvider) AcceptStartup(_, _ string, state PaneState) bool {
	return state == PaneIdle
}

func (p *GeminiProvider) reportBlockedStartup(session, role, content string) {
	geminiScreens.report(session, role, content)
}

func (p *GeminiProvider) SendWakeUp(session, role string, force bool) error {
	return hookTUIWake(session, role, force, geminiScreens)
}

// Compact types geminiCompactCommand at the idle prompt.
func (p *GeminiProvider) Compact(session, role, target string) error {
	return hookTUICompact(session, role, target, geminiScreens)
}

func (p *GeminiProvider) SupportsHooks() bool    { return true }
func (p *GeminiProvider) SelfPollsInbox() bool   { return false }
func (p *GeminiProvider) PaneIsEvidence() bool   { return false }
func (p *GeminiProvider) IdlePromptChar() string { return geminiIdlePrompt }

// geminiToolsByBase maps a profile entry's base name to gemini's native tools.
var geminiToolsByBase = map[string][]string{
	"Bash":      {"run_shell_command"},
	"Read":      {"read_file", "read_many_files"},
	"Write":     {"write_file"},
	"Edit":      {"replace"},
	"Grep":      {"grep_search"},
	"Glob":      {"glob"},
	"WebSearch": {"google_web_search"},
	"WebFetch":  {"web_fetch"},
}

// geminiTools translates a Claude tool profile into gemini's native tool names.
func geminiTools(profile []string) (tools, unmapped []string) {
	return translateTools(profile, geminiToolsByBase)
}

// WriteAgentConfig writes the role's system prompt file and muxcode's hook
// groups in the shared .gemini/settings.json. The role's tools are not written
// anywhere — no --policy file, no per-role list in settings — since the hook
// guard enforces them (CheckGeminiToolProfile); profile entries with no gemini
// equivalent are named in one lifecycle row.
func (p *GeminiProvider) WriteAgentConfig(role string) error {
	if profile := ResolveTools(role); profile != nil {
		if _, unmapped := geminiTools(profile); len(unmapped) > 0 {
			LogLifecycle(BusSession(), "info", "launch", "gemini-tools-unmapped",
				fmt.Sprintf("%s: no gemini equivalent, refused by the guard: %s", role, strings.Join(unmapped, ", ")))
		}
	}
	_, body := roleInstructions(role)
	content := []byte(GeneratedMarker + "\n\n" + body + "\n")
	if err := writeOwnedFile(filepath.Join(".gemini", "system-"+role+".md"), content); err != nil {
		return err
	}
	return writeGeminiSettings()
}

// GeminiSettingsPath is the project settings file holding muxcode's hooks.
func GeminiSettingsPath() string { return filepath.Join(".gemini", "settings.json") }

type geminiHookHandler struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

type geminiHookGroup struct {
	Matcher string              `json:"matcher"`
	Hooks   []geminiHookHandler `json:"hooks"`
}

// GeminiHookGroups renders muxcode's hook groups per event, shaped as the
// Gemini CLI docs give them (unverified). Like the agy entry it names no
// role, so the file is the same whichever role writes it. BeforeTool's guard
// matches every tool: the guard enforces the role's tool list (M4).
func GeminiHookGroups() map[string][]geminiHookGroup {
	h := func(cmd string) []geminiHookHandler { return []geminiHookHandler{{Type: "command", Command: cmd}} }
	return map[string][]geminiHookGroup{
		"BeforeTool": {
			{Matcher: ".*", Hooks: h("muxcode hook guard")},
			{Matcher: "write_file|replace", Hooks: h("muxcode-preview-hook.sh")},
			{Matcher: "read_file|read_many_files|run_shell_command|grep_search|glob", Hooks: h("muxcode-diff-cleanup.sh")},
		},
		"AfterTool": {
			{Matcher: "write_file|replace", Hooks: h("muxcode hook analyze")},
			{Matcher: "run_shell_command", Hooks: h("muxcode hook bash")},
		},
	}
}

// writeGeminiSettings merges muxcode's hook groups into .gemini/settings.json:
// under each of its events, groups whose every command is muxcode's are
// replaced by the current ones and every other group stays, as does every key
// outside "hooks". A file, "hooks" value or event list of the wrong JSON type
// is refused rather than rewritten.
func writeGeminiSettings() error {
	path := GeminiSettingsPath()
	obj, err := readJSONObject(path)
	if err != nil {
		return err
	}
	hooks := map[string]json.RawMessage{}
	if raw, ok := obj["hooks"]; ok && json.Unmarshal(raw, &hooks) != nil {
		return fmt.Errorf("%s: \"hooks\" is not a JSON object; fix or move the file to launch: %w", path, ErrAgentConfigRefused)
	}
	if hooks == nil {
		hooks = map[string]json.RawMessage{}
	}
	for event, ours := range GeminiHookGroups() {
		var groups []json.RawMessage
		if raw, ok := hooks[event]; ok && json.Unmarshal(raw, &groups) != nil {
			return fmt.Errorf("%s: hooks.%s is not a JSON array; fix or move the file to launch: %w", path, event, ErrAgentConfigRefused)
		}
		kept := groups[:0]
		for _, g := range groups {
			if !isMuxcodeHookGroup(g) {
				kept = append(kept, g)
			}
		}
		for _, g := range ours {
			data, _ := json.Marshal(g)
			kept = append(kept, data)
		}
		hooks[event], _ = json.Marshal(kept)
	}
	obj["hooks"], _ = json.Marshal(hooks)
	return writeJSONObject(path, obj)
}

// isMuxcodeHookGroup reports whether every handler in a hook group runs one of
// the exact commands GeminiHookGroups installs. Anything else — a group mixing
// in the user's own handler, or the user's own `muxcode send …` hook — is
// theirs and is kept.
func isMuxcodeHookGroup(raw json.RawMessage) bool {
	var g geminiHookGroup
	if json.Unmarshal(raw, &g) != nil || len(g.Hooks) == 0 {
		return false
	}
	ours := map[string]bool{}
	for _, groups := range GeminiHookGroups() {
		for _, og := range groups {
			for _, h := range og.Hooks {
				ours[h.Command] = true
			}
		}
	}
	for _, h := range g.Hooks {
		if !ours[h.Command] {
			return false
		}
	}
	return true
}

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
