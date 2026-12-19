package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Antigravity CLI facts measured on agy 1.6.0 (MUX-017, "Measured live").
const (
	agyBinary = "agy"

	// agyIdlePrompt is the composer's bare ">" line, from the user's screenshot
	// of the interactive TUI; the TUI itself is unmeasured by any test.
	agyIdlePrompt = ">"

	// agyPromptFooterLines is how many lines agy draws under its prompt. Unverified: 0 fails closed.
	agyPromptFooterLines = 0

	// Startup screens, unverified: no capture of the TUI signed out or untrusted yet.
	agySignedOutText = "Not signed in"
	agyLoginHintText = "agy login"
	agyTrustText     = "Do you trust"

	// agyCompactCommand is agy's in-session compaction command: none is known.
	// `agy conversations compact` acts on idle saved conversations, not this one.
	agyCompactCommand = ""
)

// agyScreens is agy's pane vocabulary, built from the constants above.
var agyScreens = hookTUIScreens{
	cli:       "agy",
	prompt:    agyIdlePrompt,
	footer:    agyPromptFooterLines,
	signIn:    []string{agySignedOutText, agyLoginHintText},
	trust:     []string{agyTrustText},
	signInFix: "sign in by running `agy login` in a terminal",
	compact:   agyCompactCommand,
}

// AntigravityProvider implements Provider for Antigravity CLI (`agy`), the
// primary Google provider since the user's retarget of 2026-12-18 (MUX-017).
//
// Every role launches unattended with --dangerously-skip-permissions: measured
// live (T2), PreToolUse still fires and a deny is honoured under it, so the
// hook guard and tool profile stay the role boundary (decision 3). The role's
// prompt reaches agy as an agent file selected with --agent muxcode-<role> (T6), and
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

// BuildExecArgs returns `agy --dangerously-skip-permissions --agent muxcode-<role>
// --settings <trust> [--model <m>]` for every role, read-only roles included:
// no --sandbox and no --mode plan. --settings is omitted only when the working
// directory cannot be resolved, leaving agy to ask for trust itself.
func (p *AntigravityProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
	args := []string{"--dangerously-skip-permissions", "--agent", AgyAgentName(cfg.Role)}
	if settings, ok := agyTrustSettings(); ok {
		args = append(args, "--settings", settings)
	}
	if model := resolveAgyModel(cfg.Role); model != "" {
		args = append(args, "--model", model)
	}
	return agyBinary, args
}

func (p *AntigravityProvider) IsIdle(session, role string) bool {
	return hookTUIIsIdle(session, role, agyScreens)
}

func (p *AntigravityProvider) IsAlive(session, role string) bool {
	return hookTUIIsAlive(session, role, agyScreens)
}

func (p *AntigravityProvider) ClassifyPane(content string) PaneState {
	return agyScreens.classify(content)
}

// AcceptStartup answers nothing: a sign-in or trust screen is reported, never
// typed into.
func (p *AntigravityProvider) AcceptStartup(_, _ string, state PaneState) bool {
	return state == PaneIdle
}

func (p *AntigravityProvider) reportBlockedStartup(session, role, content string) {
	agyScreens.report(session, role, content)
}

func (p *AntigravityProvider) SendWakeUp(session, role string, force bool) error {
	return hookTUIWake(session, role, force, agyScreens)
}

// Compact types agyCompactCommand at the idle prompt; with none known it only
// logs that nothing was typed.
func (p *AntigravityProvider) Compact(session, role, target string) error {
	return hookTUICompact(session, role, target, agyScreens)
}

func (p *AntigravityProvider) SupportsHooks() bool    { return true }
func (p *AntigravityProvider) SelfPollsInbox() bool   { return false }
func (p *AntigravityProvider) PaneIsEvidence() bool   { return false }
func (p *AntigravityProvider) IdlePromptChar() string { return agyIdlePrompt }

// WriteAgentConfig writes the role's agent file and muxcode's named entry in
// .agents/hooks.json — see writeAgyAgentFile and writeAgyHooks.
func (p *AntigravityProvider) WriteAgentConfig(role string) error {
	if err := writeAgyAgentFile(role); err != nil {
		return err
	}
	return writeAgyHooks()
}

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

// AgyAgentName is the agy agent a role launches as. Prefixed because agy ships
// built-in agents — self, browser, research — and `--agent research` might
// pick agy's own over the workspace file (MUX-017 M5).
func AgyAgentName(role string) string { return "muxcode-" + role }

// AgyAgentPath is the role's agent file in the workspace customization root,
// the file `--agent muxcode-<role>` resolves (measured T6).
func AgyAgentPath(role string) string {
	return filepath.Join(".agents", "agents", AgyAgentName(role)+".md")
}

// legacyAgyAgentPath is the unprefixed name Phase 2 of MUX-017 wrote.
func legacyAgyAgentPath(role string) string { return filepath.Join(".agents", "agents", role+".md") }

// AgyHooksPath is the workspace hooks file muxcode merges its entry into.
func AgyHooksPath() string { return filepath.Join(".agents", "hooks.json") }

// agyHooksEntryName is the top-level hook name muxcode owns in hooks.json;
// every other named hook there is the user's and is left untouched.
const agyHooksEntryName = "muxcode"

// agyAllTools is the whole native tool set, given to a role with no tool
// profile — as Claude gets every tool without --allowedTools — because agy
// gives an agent file with no tools list only a small read-only default.
var agyAllTools = []string{"read_file", "edit_file", "write_file", "run_command", "manage_task", "search_web"}

// agyToolsByBase maps a profile entry's base name to agy's native tools, per
// the mapping agy ships in its migrate-agent-settings skill.
var agyToolsByBase = map[string][]string{
	"Bash":      {"run_command", "manage_task"},
	"Read":      {"read_file"},
	"Glob":      {"read_file"},
	"Grep":      {"read_file"},
	"Edit":      {"edit_file"},
	"MultiEdit": {"edit_file"},
	"Write":     {"write_file"},
	"WebSearch": {"search_web"},
	"WebFetch":  {"search_web"},
}

// agyTools translates a Claude tool profile into agy's native tool names, in
// first-seen order, and returns the entries with no equivalent. A deny entry
// (`!Bash(...)`) is not a grant and is enforced by the hook guard, so it is
// neither translated nor reported.
func agyTools(profile []string) (tools, unmapped []string) {
	seen := map[string]bool{}
	for _, entry := range profile {
		if strings.HasPrefix(entry, "!") {
			continue
		}
		base, _, _ := strings.Cut(entry, "(")
		native, ok := agyToolsByBase[base]
		if !ok {
			unmapped = append(unmapped, entry)
			continue
		}
		for _, t := range native {
			if !seen[t] {
				seen[t] = true
				tools = append(tools, t)
			}
		}
	}
	return tools, unmapped
}

// renderAgyAgentFile renders the agent file: frontmatter agy reads — name,
// description, mainAgent, subagent, tools — then GeneratedMarker and the body,
// which agy applies as the system prompt.
func renderAgyAgentFile(role, description, body string, tools []string) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + AgyAgentName(role) + "\n")
	b.WriteString("description: " + strconv.Quote(description) + "\n")
	b.WriteString("mainAgent: true\n")
	b.WriteString("subagent: false\n")
	b.WriteString("tools: [" + strings.Join(tools, ", ") + "]\n")
	b.WriteString("---\n")
	b.WriteString(GeneratedMarker + "\n\n")
	b.WriteString(body)
	b.WriteString("\n")
	return []byte(b.String())
}

// writeAgyAgentFile writes .agents/agents/muxcode-<role>.md, its tools list
// the role's tool profile in agy's names. Profile entries with no agy
// equivalent are left out and named in one lifecycle row. A muxcode-marked
// <role>.md left by the unprefixed naming is removed; an unmarked one is the
// user's and stays.
func writeAgyAgentFile(role string) error {
	if err := removeLegacyAgyAgentFile(role); err != nil {
		return err
	}
	description, body := roleInstructions(role)
	tools := agyAllTools
	if profile := ResolveTools(role); profile != nil {
		var unmapped []string
		tools, unmapped = agyTools(profile)
		if len(unmapped) > 0 {
			LogLifecycle(BusSession(), "info", "launch", "agy-tools-unmapped",
				fmt.Sprintf("%s: no agy equivalent, left out of its tools list: %s", role, strings.Join(unmapped, ", ")))
		}
	}
	return writeOwnedFile(AgyAgentPath(role), renderAgyAgentFile(role, description, body, tools))
}

func removeLegacyAgyAgentFile(role string) error {
	path := legacyAgyAgentPath(role)
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), GeneratedMarker) {
		return nil
	}
	return os.Remove(path)
}

type agyHookHandler struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type agyHookGroup struct {
	Matcher string           `json:"matcher"`
	Hooks   []agyHookHandler `json:"hooks"`
}

// AgyHooksEntry renders muxcode's named hook entry. It names no role — every
// command resolves its role from AGENT_ROLE/BUS_ROLE — so it is the same
// whichever role writes it. Matchers are regexes over agy's tool names;
// PreToolUse matches every tool so the guard sees all of them. PreInvocation
// and Stop take flat handler lists, per agy's hooks.md.
func AgyHooksEntry() json.RawMessage {
	h := func(cmd string, timeout int) []agyHookHandler {
		return []agyHookHandler{{Type: "command", Command: cmd, Timeout: timeout}}
	}
	entry := map[string]any{
		"PreToolUse": []agyHookGroup{
			{Matcher: "*", Hooks: h("muxcode hook guard", 30)},
			{Matcher: "write_file|edit_file", Hooks: h("muxcode-preview-hook.sh", 10)},
			{Matcher: "read_file|run_command", Hooks: h("muxcode-diff-cleanup.sh", 10)},
		},
		"PostToolUse": []agyHookGroup{
			{Matcher: "run_command", Hooks: h("muxcode hook bash", 60)},
			{Matcher: "write_file|edit_file", Hooks: h("muxcode hook analyze", 30)},
		},
		"PreInvocation": h("muxcode hook agy-resolve", 30),
		"Stop":          h("muxcode hook agy-resolve", 30),
	}
	data, _ := json.Marshal(entry)
	return data
}

// writeAgyHooks adds or refreshes muxcode's named entry in .agents/hooks.json,
// creating the file if absent. Every other named hook keeps its value; a file
// that is not a JSON object is refused rather than rewritten.
func writeAgyHooks() error {
	obj, err := readJSONObject(AgyHooksPath())
	if err != nil {
		return err
	}
	obj[agyHooksEntryName] = AgyHooksEntry()
	return writeJSONObject(AgyHooksPath(), obj)
}

// --- Shared by the hook-road Google CLIs (agy, gemini) ---

// configureHookTUILaunch sets the definition and shared prompt both Google
// providers fold into their per-role prompt file.
func configureHookTUILaunch(cfg *LaunchConfig, role string) {
	cfg.Agent = AgentFileName(role)
	if cfg.Agent != "" {
		cfg.AgentFile, _ = ResolveAgentFile(cfg.Agent, resolveInstallDir())
	}
	cfg.SharedPrompt = BuildSharedPrompt(role)
}

// hookTUIScreenLines is how many trailing non-blank lines a startup screen is
// looked for in: enough for a menu with its options and footer, few enough
// that a sign-in word in old scrollback does not match.
const hookTUIScreenLines = 20

// startupReportTTL is how long one startup-blocked report to edit stands
// before a pane still at that screen is reported again.
const startupReportTTL = 30 * time.Minute

// hookTUIScreens is one Google CLI's pane vocabulary: its idle prompt line,
// how many non-blank footer lines it draws beneath that prompt, the startup
// screens muxcode never answers, matched as substrings, and its in-session
// compaction command ("" when none is known). Each provider builds its own
// from constants in its file.
type hookTUIScreens struct {
	cli       string
	prompt    string
	footer    int
	signIn    []string
	trust     []string
	signInFix string
	compact   string
}

// scan reads content's tail bottom up, and whichever was drawn last decides:
// a prompt line or a startup-screen line. A composer below a screen means the
// screen was passed; a screen below a composer means the composer is stale.
// The prompt reads idle only with at most footer lines beneath it — any
// further line is output drawn after it, so the composer is stale and the
// agent at work. Both failures let a wake type into a pane not at its prompt.
// screen is "sign-in" or "trust" for PaneBlockedPrompt, else "".
func (s hookTUIScreens) scan(content string) (state PaneState, screen string) {
	for i, line := range lastNonEmptyLines(content, hookTUIScreenLines) {
		if line == s.prompt {
			if i <= s.footer {
				return PaneIdle, ""
			}
			return PaneNotReady, ""
		}
		if containsAny(line, s.signIn...) {
			return PaneBlockedPrompt, "sign-in"
		}
		if containsAny(line, s.trust...) {
			return PaneBlockedPrompt, "trust"
		}
	}
	return PaneNotReady, ""
}

// blocking names the startup screen the pane is stopped at, or "" for none.
func (s hookTUIScreens) blocking(content string) string {
	_, screen := s.scan(content)
	return screen
}

func (s hookTUIScreens) classify(content string) PaneState {
	state, _ := s.scan(content)
	return state
}

// report sends edit one agent-startup-blocked event naming the screen and the
// person's fix, at most once per startupReportTTL per role; a pane showing no
// startup screen reports nothing.
func (s hookTUIScreens) report(session, role, content string) {
	screen := s.blocking(content)
	if session == "" || screen == "" {
		return
	}
	marker := filepath.Join(BusDir(session), "startup-blocked", safeIDStem(role))
	if info, err := os.Stat(marker); err == nil && time.Since(info.ModTime()) < startupReportTTL {
		return
	}
	fix := s.signInFix
	if screen == "trust" {
		fix = "answer the trust prompt in the " + role + " pane yourself"
	}
	detail := fmt.Sprintf("%s: %s stopped at its %s screen; muxcode types nothing into it. To fix: %s, then relaunch: muxcode agent launch %s",
		role, s.cli, screen, fix, role)
	if err := SendNoCC(session, NewMessage(NormalizeBusRole(role), "edit", "event", "agent-startup-blocked", detail, "")); err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(marker), 0o755) == nil {
		_ = os.WriteFile(marker, nil, 0o644)
	}
}

func hookTUIIsIdle(session, role string, s hookTUIScreens) bool {
	content, err := TmuxCapturePaneLines(PaneTarget(session, role), injectionGuardLines)
	return err == nil && s.classify(content) == PaneIdle
}

// hookTUIIsAlive is false only on positive evidence of death: a capture
// ending at a shell prompt, where that line is not the agent's own bare
// composer or the foreground process is a readable shell. A readable
// non-shell foreground process is alive whatever the pane shows; an
// unreadable pane reads alive.
func hookTUIIsAlive(session, role string, s hookTUIScreens) bool {
	target := PaneTarget(session, role)
	shell, cmd, ferr := paneForegroundIsShell(target)
	if ferr == nil && cmd != "" && !shell {
		return true
	}
	content, err := TmuxCapturePaneLines(target, injectionGuardLines)
	if err != nil {
		return true
	}
	last, atPrompt := paneEndsAtShellPrompt(content)
	if !atPrompt {
		return true
	}
	return last == s.prompt && !(ferr == nil && shell)
}

// hookTUIWake types the fixed wake sentence through the injection guard, text
// and Enter as separate writes. The agent's own `muxcode inbox` consumes and
// receipts; nothing is consumed here. A startup screen is never typed into,
// forced or not — it is reported instead — and an unforced wake types only at
// the idle prompt.
func hookTUIWake(session, role string, force bool, s hookTUIScreens) error {
	target := PaneTarget(session, role)
	if !force {
		if err := unforcedWakeGate(session, role); err != nil {
			return err
		}
	}
	content, err := captureInjectionTarget(session, target, role)
	if err != nil {
		return err
	}
	switch state := s.classify(content); {
	case state == PaneBlockedPrompt:
		s.report(session, role, content)
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": "+s.cli+" at its "+s.blocking(content)+" screen")
		return fmt.Errorf("%s: %s at its %s screen, never typed into: %w", role, s.cli, s.blocking(content), ErrInjectionSkipped)
	case state != PaneIdle && !force:
		LogLifecycle(session, "info", "notify", "wake-skipped", role+": no "+s.cli+" idle prompt on screen")
		return fmt.Errorf("%s: no %s idle prompt on screen: %w", role, s.cli, ErrInjectionSkipped)
	}
	if err := TmuxSendLiteral(target, WakeSentence); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return TmuxSendEnter(target)
}

// hookTUICompactWait is how long Compact waits for the idle prompt.
var hookTUICompactWait = 30 * time.Second

// hookTUICompact types s.compact, then Enter, once the pane reaches its idle
// prompt through the injection guard, and errs only when a keystroke fails to
// send. With no command known, a refused or blocked pane, or no idle prompt
// within hookTUICompactWait, it logs a lifecycle row, types nothing and
// returns nil.
func hookTUICompact(session, role, target string, s hookTUIScreens) error {
	if s.compact == "" {
		LogLifecycle(session, "info", "reload", "compact-unsupported", role+": "+s.cli+" has no known in-session compaction command; nothing typed")
		return nil
	}
	deadline := time.Now().Add(hookTUICompactWait)
	for {
		content, err := captureInjectionTarget(session, target, role)
		state := s.classify(content)
		if err == nil && state == PaneIdle {
			break
		}
		if err != nil || state == PaneBlockedPrompt || !time.Now().Before(deadline) {
			LogLifecycle(session, "info", "reload", "compact-skipped", role+": no "+s.cli+" idle prompt on screen; "+s.compact+" not typed")
			return nil
		}
		time.Sleep(time.Second)
	}
	if err := TmuxSendLiteral(target, s.compact); err != nil {
		return fmt.Errorf("send %s: %w", s.compact, err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := TmuxSendEnter(target); err != nil {
		return fmt.Errorf("send Enter after %s: %w", s.compact, err)
	}
	LogLifecycle(session, "info", "reload", "compact-sent", role+": "+s.cli+" "+s.compact)
	return nil
}
