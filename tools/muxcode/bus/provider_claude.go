package bus

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// ClaudeCodeProvider implements the Provider interface for Claude Code CLI.
type ClaudeCodeProvider struct{}

func (p *ClaudeCodeProvider) Name() string { return "claude" }

// ConfigureLaunch populates Claude Code-specific fields in the LaunchConfig:
// agent file resolution, model flags, permission flags, tool profiles, shared prompt.
//
// AgentName and AgentJSON are set together or not at all (MUX-136). Every
// resolved tier is read and forwarded as --agents JSON — including a
// project-local .claude/agents/ file Claude could resolve by name on its own,
// which used to travel as a bare name. Claude resolves a bare name against
// the project dir and its own ~/.claude/agents/, never against muxcode's
// user tier, so a name without its definition comes up with default tools.
func (p *ClaudeCodeProvider) ConfigureLaunch(cfg *LaunchConfig, role string) {
	agentName := AgentFileName(role)
	cfg.Agent = agentName
	installDir := resolveInstallDir()

	if agentName != "" {
		agentFile, _ := ResolveAgentFile(agentName, installDir)
		cfg.AgentFile = agentFile
		if agentFile != "" {
			cfg.AgentName, cfg.AgentJSON, cfg.AgentJSONErr = boundDefinition(agentName, agentFile)
		}
	}

	// Claude model selection
	model := resolveClaudeModel(role)
	if model != "" {
		cfg.ModelFlags = []string{"--model", model}
	}

	// Permission mode
	cfg.PermFlags = []string{"--dangerously-skip-permissions"}

	// Tool profiles
	tools := ResolveTools(role)
	for _, tool := range tools {
		cfg.ToolFlags = append(cfg.ToolFlags, "--allowedTools", tool)
	}

	// Shared prompt
	cfg.SharedPrompt = BuildSharedPrompt(role)
}

// boundDefinition reads a resolved definition file into the --agent/--agents
// pair. Any failure — unreadable file, or a frontmatter key the forwarder
// cannot carry — leaves both empty and returns why, so refuseWithoutDefinition
// names the cause instead of the launcher falling back to a bare name or a
// reduced JSON.
func boundDefinition(agentName, agentFile string) (name, agentJSON string, err error) {
	data, err := os.ReadFile(agentFile)
	if err != nil {
		return "", "", err
	}
	fm, body := ExtractFrontmatter(string(data))
	if fm.Description == "" {
		fm.Description = agentName
	}
	if agentJSON, err = BuildAgentsJSON(agentName, fm, body); err != nil {
		return "", "", err
	}
	return agentName, agentJSON, nil
}

// BuildExecArgs constructs Claude Code CLI arguments.
//
// --agent <name> is emitted only alongside --agents <json>. A config carrying
// a name without its definition is launched as definition-less — inline
// fallback prompt, no agent flags — never as a bare name for Claude to resolve
// on its own (MUX-136; pinned by TestClaudeBuildExecArgs_NoBareAgentFlag).
//
// --resume <id> is appended to the full flag set, never substituted for it: a
// bare `claude --resume` restores the conversation and drops every launch flag
// (MUX-126).
//
// A PII-sensitive role also gets --settings ClaudeScrubSettings, the
// synchronous hook that redacts its Bash results before the model reads them
// (MUX-203).
func (p *ClaudeCodeProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
	var args []string

	hasDefinition := cfg.AgentName != "" && cfg.AgentJSON != ""
	if hasDefinition {
		args = append(args, "--agent", cfg.AgentName, "--agents", cfg.AgentJSON)
	}

	args = append(args, cfg.ModelFlags...)
	args = append(args, cfg.PermFlags...)
	args = append(args, cfg.ToolFlags...)

	if IsPIISensitiveRole(cfg.Role) {
		args = append(args, "--settings", ClaudeScrubSettings)
	}

	if cfg.SharedPrompt != "" {
		args = append(args, "--append-system-prompt", cfg.SharedPrompt)
	}

	if !hasDefinition {
		if prompt := InlineFallbackPrompt(cfg.Role); prompt != "" {
			args = append(args, "--append-system-prompt", prompt)
		}
	}

	if cfg.ResumeSessionID != "" {
		args = append(args, "--resume", cfg.ResumeSessionID)
	}

	return cfg.CLI, args
}

// IsIdle returns true if the agent's tmux pane shows the Claude Code idle prompt (❯).
// Scans the last 8 lines because Claude Code renders decorative UI elements
// (borders, "? for shortcuts") below the ❯ prompt.
func (p *ClaudeCodeProvider) IsIdle(session, role string) bool {
	target := PaneTarget(session, role)
	cmd := exec.Command("tmux", "capture-pane", "-t", target, "-p", "-S", "-8")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return claudeIdleContent(string(out))
}

// claudeIdleContent is IsIdle's verdict on a capture. A thinking agent shows
// ❯ but cannot take input, and injecting into it piles up wakes. An agent that
// exited untrusted (MUX-261) leaves its "❯ No, exit" row above the shell, which
// would otherwise read idle and alive. Otherwise any line that is ❯ or starts
// with "❯ " is the prompt — Claude draws a footer below it, and stale typed
// text after it is still idle; a working agent shows ❯ only mid-line.
func claudeIdleContent(content string) bool {
	if isClaudeThinking(content) || claudeUntrustedExit(content) {
		return false
	}
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == idlePromptChar || strings.HasPrefix(trimmed, idlePromptChar+" ") {
			return true
		}
	}
	return false
}

// isClaudeThinking returns true if the pane content indicates Claude Code is
// actively working (extended thinking, e.g. Ideating/Combobulating/Spelunking,
// or a long-running tool). During these phases the ❯ prompt is visible but the
// agent cannot process input — send-keys injections pile into the input buffer
// and cause a notification storm.
//
// Detection is GLYPH-INDEPENDENT. The leading spinner character animates across
// many code points (✢ U+2722, ✳ U+2733, ✶ U+2736, ✺ U+273A, ✻ U+273B,
// ✽ U+273D, …), so keying off a fixed glyph set misses frames — e.g. a
// "✽ Combobulating…" frame slipped past a ✢/✻-only check and made a busy agent
// look idle, triggering repeated "You have N new messages" injections. Instead
// we match the live-spinner SIGNATURE, which is stable across animation frames
// and Claude Code versions:
//
//	in-progress (agent CANNOT accept input):
//	  "✽ Combobulating… (13m 9s · ↓ 17.8k tokens · esc to interrupt)"
//	  "✢ Ideating… (11m 18s · ↓ 634 tokens)"
//	  "✻ Cogitating (12s · esc to interrupt)"
//
//	completed (agent IS idle) — the recap feature's past-tense summary:
//	  "✻ Cooked for 1m 47s"   "✻ Cogitated for 20s"
//
// The signature: an explicit "esc to interrupt" hint, OR a gerund ellipsis "…"
// alongside the "(elapsed · tokens · …)" counter separator " · ". Completed
// recap lines have neither, so an idle agent is correctly seen as idle (else the
// daemon would never deliver its pending inbox messages).
func isClaudeThinking(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if isClaudeStatusFooter(trimmed) {
			continue
		}
		if LooksLikeWorkingLine(trimmed) {
			return true
		}
		if strings.Contains(trimmed, "…") && strings.Contains(trimmed, " · ") {
			return true
		}
		// Bare spinner, counter not yet rendered: "✶ Hullaballooing…".
		//
		// A turn renders the spinner gerund BEFORE its "(elapsed · tokens · esc
		// to interrupt)" counter appears, so for the first seconds of a turn the
		// line matches neither check above — no " · ", no interrupt hint. The ❯
		// prompt is always present in the input box, so IsIdle read a working
		// agent as IDLE, and the daemon's 5s poll injected a wake-up straight
		// into the running turn and killed it:
		//
		//	⏺ Process
		//	  ⎿  Interrupted · What should Claude do instead?
		//
		// That is the startup/interrupt loop that mangled review and plan.
		if isClaudeSpinnerLine(trimmed) {
			return true
		}
	}
	return false
}

// isClaudeSpinnerLine reports whether a line is Claude Code's live activity
// spinner — a spinner glyph followed by a gerund ellipsis, e.g. "✶ Ideating…".
//
// Matched by GLYPH RANGE, not a fixed glyph set: the spinner animates across
// many dingbat code points (✢ U+2722, ✳ U+2733, ✶ U+2736, ✺ U+273A, ✻ U+273B,
// ✽ U+273D, …) and a hardcoded set silently misses frames. The range excludes
// the tool bullet ⏺ (U+23FA) and the result glyph ⎿ (U+23BF), so completed tool
// output like "⏺ Running 1 shell command…" is NOT a spinner — the agent is back
// at the prompt there and must stay deliverable.
//
// The "…" requirement is what separates a live spinner from the past-tense recap
// an IDLE agent leaves behind ("✻ Cooked for 1m 47s"), which carries the same
// glyph but no ellipsis. Without that, an idle agent would never be delivered.
func isClaudeSpinnerLine(trimmed string) bool {
	r, size := utf8.DecodeRuneInString(trimmed)
	if size == 0 || r < 0x2720 || r > 0x273F {
		return false
	}
	return strings.Contains(trimmed, "…")
}

// isClaudeStatusFooter reports whether a line is Claude Code's persistent status
// footer, e.g.
//
//	"⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt · ← for agents"
//
// The footer is NOT a working signature: it renders the "esc to interrupt" hint
// even when the agent sits idle at the ❯ prompt (notably whenever text is parked
// in the composer, where Esc would clear the buffer). Counting it as "thinking"
// wedged agents hard — IsIdle went permanently false, so the daemon never
// delivered the pending inbox, the force-wake path re-injected, that parked more
// text, and the footer kept the hint alive. Both the "review force-woken 3×
// without draining its inbox" churn alert and the daemon's idle-delivery stall
// trace back here. Skip the footer and judge only the spinner line above it.
// The mode-cycle hint is the signature: it is the one part of the footer present
// in EVERY permission mode. Keying only on "⏵⏵"/"bypass permissions on" matched
// the bypass-mode footer and missed the others —
//
//	⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt · …
//	⏸  plan mode on (shift+tab to cycle) · esc to interrupt · …
//
// so an agent in any non-bypass mode fell straight back into the wedge this
// function exists to prevent. The glyph and the mode name both vary; the
// "(shift+tab to cycle)" hint does not.
func isClaudeStatusFooter(trimmed string) bool {
	return strings.Contains(trimmed, "shift+tab to cycle") ||
		strings.HasPrefix(trimmed, "⏵⏵") ||
		strings.Contains(trimmed, "bypass permissions on")
}

// IsAlive checks whether the agent's tmux pane is running Claude Code.
//
// Detection heuristic (in order):
//  1. IsIdle sees ❯ → alive (idle Claude Code)
//  2. A readable non-shell foreground process → alive (paneForegroundLive)
//  3. An agent that exited at the folder-trust prompt → dead (MUX-261)
//  4. Last non-empty line ends with shell prompt ($, %, ->, >) and no ❯ → dead
//  5. "muxcode agent launch" or "claude" or "opencode" in capture → alive (starting up)
//  6. Default: assume alive if indeterminate; an uncapturable pane too
//
// Check 2 outranks the screen: on 2026-12-21 run's own report quoted
// "bash: You: command not found" from a repro script, check 4 read it as a
// bare shell, and health sent the live agent C-c three times.
//
// The exit checks (3, 4) must come before the startup text check (5): Claude
// Code's exit messages contain "claude" ("Resume this session with: claude
// --resume ...", "Run claude again and choose Yes"), and the untrusted exit
// keeps a "❯ No, exit" row on screen that exempts it from check 4.
func (p *ClaudeCodeProvider) IsAlive(session, role string) bool {
	if p.IsIdle(session, role) {
		return true
	}
	target := PaneTarget(session, role)
	if paneForegroundLive(target) {
		return true
	}
	out, err := TmuxOutput("capture-pane", "-t", target, "-p", "-S", "-5")
	if err != nil {
		return true
	}
	return claudeAliveContent(out)
}

// claudeAliveContent is IsAlive's verdict on a pane IsIdle did not find idle;
// see IsAlive for the order.
func claudeAliveContent(content string) bool {
	if claudeUntrustedExit(content) {
		return false
	}
	lines := strings.Split(content, "\n")
	if isShellPrompt(lines) {
		return false
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "muxcode agent launch") ||
			strings.Contains(trimmed, "claude") ||
			strings.Contains(trimmed, "opencode") {
			return true
		}
	}
	return true
}

// ClassifyPane determines the startup state of a Claude Code agent pane. A
// live trust prompt wins, then the bypass prompt. A trust menu still being
// drawn (claudeTrustMenuDrawing) is not ready, because its "❯" option line
// would otherwise read as an idle composer. Trust text with anything but its
// own menu below it is an answered prompt in scrollback and is ignored, so an
// idle agent reads idle (Copilot on PR #89 and #91). An agent that exited at
// the trust prompt is PaneBlockedPrompt: reported, never typed into (MUX-261).
func (p *ClaudeCodeProvider) ClassifyPane(content string) PaneState {
	if claudeUntrustedExit(content) {
		return PaneBlockedPrompt
	}
	if claudeTrustPromptLive(content) {
		return PaneTrustPrompt
	}
	if strings.Contains(content, "Bypass Permissions") {
		return PaneBypassPrompt
	}
	if claudeTrustMenuDrawing(content) {
		return PaneNotReady
	}
	if strings.Contains(content, "❯") {
		return PaneIdle
	}
	return PaneNotReady
}

// AcceptStartup handles Claude Code startup prompts (trust folder, bypass permissions).
// Returns true if all startup prompts have been handled. The trust prompt is
// answered by AcceptClaudeTrust, never a bare Enter.
func (p *ClaudeCodeProvider) AcceptStartup(session, pane string, state PaneState) bool {
	switch state {
	case PaneTrustPrompt:
		if err := AcceptClaudeTrust(pane); err != nil {
			LogLifecycle(session, "warn", "auto-accept", "trust-accept-failed", pane+": "+err.Error())
		}
		return false // bypass prompt may follow
	case PaneBypassPrompt:
		// Bypass permissions — move to "Yes, I accept" and confirm
		TmuxSendKeys(pane, "Down")
		time.Sleep(200 * time.Millisecond)
		TmuxSendEnter(pane)
		return true
	case PaneIdle:
		return true
	default:
		return false
	}
}

// reportBlockedStartup reports an agent that exited untrusted
// (ReportClaudeUntrustedExit); any other pane reports nothing.
func (p *ClaudeCodeProvider) reportBlockedStartup(session, role, content string) {
	if claudeUntrustedExit(content) {
		_ = ReportClaudeUntrustedExit(session, role, func() string { return paneFolder(PaneTarget(session, role)) })
	}
}

// claudeTrustOption is the trust prompt's accept option, and the anchor that
// tells its menu apart from any other "Enter to confirm" menu.
const claudeTrustOption = "trust this folder"

// claudeTrustPromptLive reports whether content ends at Claude Code's
// folder-trust prompt. See claudeTrustMenu.
func claudeTrustPromptLive(content string) bool {
	return claudeTrustMenu(content) != nil
}

// claudeTrustMenu returns the lines of the menu drawn last, bottom first, when
// that menu is the trust prompt; nil otherwise. The menu is the lines above an
// "Enter to confirm" footer on the last two lines, cut at the footer of any
// earlier prompt, and it must itself carry the trust option. The cut is what
// stops an answered trust prompt in scrollback from vouching for a later menu
// — the Bypass Permissions prompt shares the footer and has its own
// highlighted "Yes".
func claudeTrustMenu(content string) []string {
	lines := lastNonEmptyLines(content, claudeTrustOptionsWindow)
	footer := -1
	for i := 0; i < len(lines) && i < 2; i++ {
		if claudeConfirmFooter(lines[i]) {
			footer = i
			break
		}
	}
	if footer < 0 {
		return nil
	}
	menu := lines[footer+1:]
	for i, line := range menu {
		if claudeConfirmFooter(line) {
			menu = menu[:i]
			break
		}
	}
	for _, line := range menu {
		if strings.Contains(line, claudeTrustOption) {
			return menu
		}
	}
	return nil
}

// claudeTrustExitOption is the trust prompt's other option, the only line
// that may follow the trust option inside its menu.
const claudeTrustExitOption = "No, exit"

// claudeConfirmFooter reports whether a line is a Claude menu's confirm
// footer, in either case: 2.1.353 draws "enter to confirm · esc to cancel",
// and a case-sensitive match read the live trust menu's "❯ No, exit" as an idle
// composer, so the startup wake's Enter chose it (MUX-261).
func claudeConfirmFooter(line string) bool {
	return strings.Contains(strings.ToLower(line), "enter to confirm")
}

// claudeTrustMenuDrawing reports whether the pane ends in a trust menu that is
// not a recognised live prompt: the trust option is in the tail and every line
// below it is one of the menu's option rows — the exit option, or a highlight
// marker whose text is not drawn yet — or a confirm/cancel footer of any
// wording. Anything else below it, such as a composer status line, means the
// prompt was answered and the trust text is scrollback. A lone "❯" under the
// trust text stays ambiguous with an idle composer and reads as drawing, and
// so does an unknown footer variant: a not-ready pane is retried, an idle
// misread types into a prompt whose pre-selected option is "No, exit".
func claudeTrustMenuDrawing(content string) bool {
	for _, line := range lastNonEmptyLines(content, claudeTrustOptionsWindow) {
		if strings.Contains(line, claudeTrustOption) {
			return true
		}
		if !claudeTrustMenuRow(line) && !claudeMenuFooterLike(line) {
			return false
		}
	}
	return false
}

// claudeMenuFooterLike reports whether a line reads as a menu's key-hint
// footer in any wording Claude has used or may use: it names confirming or
// cancelling.
func claudeMenuFooterLike(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, "to confirm") || strings.Contains(l, "to cancel")
}

// claudeTrustMenuRow reports whether a trimmed line can be a row of the trust
// menu other than the trust option itself.
func claudeTrustMenuRow(line string) bool {
	rest, ok := strings.CutPrefix(line, "❯")
	if !ok {
		rest, _ = strings.CutPrefix(line, "❱")
	}
	rest = strings.TrimSpace(rest)
	return rest == "" || strings.Contains(rest, claudeTrustExitOption)
}

// claudeTrustHighlight names the trust prompt's highlighted option: "yes" when
// the highlighted line is the trust option itself, "no" for any other, "" when
// the trust prompt is not the live menu or no line reads as highlighted.
func claudeTrustHighlight(content string) string {
	for _, line := range claudeTrustMenu(content) {
		rest, ok := strings.CutPrefix(line, "❯")
		if !ok {
			rest, ok = strings.CutPrefix(line, "❱")
		}
		if !ok {
			continue
		}
		if strings.Contains(rest, claudeTrustOption) {
			return "yes"
		}
		return "no"
	}
	return ""
}

// claudeTrustOptionsWindow spans the prompt's options and footer, counted from
// the bottom of the pane.
const claudeTrustOptionsWindow = 6

// claudeTrustMaxMoves bounds AcceptClaudeTrust's Down presses.
const claudeTrustMaxMoves = 2

// AcceptClaudeTrust answers Claude Code's folder-trust prompt with its "Yes"
// option, pressing Down and re-capturing until a frame shows Yes highlighted;
// only that frame gets the Enter. Claude Code 2.1.27x reordered the prompt to
// pre-select "No, exit", so the old bare Enter quit every agent to its shell on
// launch in an untrusted repo (2026-09-23, app-tenant-platform). An unreadable
// or unmoving highlight returns an error and confirms nothing.
func AcceptClaudeTrust(target string) error {
	for moves := 0; ; moves++ {
		content, err := TmuxCapturePaneLines(target, injectionGuardLines)
		if err != nil {
			return err
		}
		at := claudeTrustHighlight(content)
		switch {
		case at == "yes":
			return TmuxSendEnter(target)
		case at == "" || moves == claudeTrustMaxMoves:
			return fmt.Errorf("trust prompt: Yes not highlighted (%q after %d moves), not confirming", at, moves)
		}
		if err := TmuxSendKeys(target, "Down"); err != nil {
			return err
		}
		time.Sleep(injectVerifyDelay)
	}
}

// SendWakeUp injects "You have new messages" into the agent's tmux pane
// via send-keys. Uses -l (literal) flag for the text to avoid tmux
// interpreting special characters. Text and Enter are sent as separate
// calls with a 200ms delay to give the TUI time to register the text.
//
// No Escape/C-u preamble — stale buffer text is handled by the daemon's
// notifyRetryInterval (15s). The multi-command preamble was the primary
// cause of dropped injections during TUI redraws.
func (p *ClaudeCodeProvider) SendWakeUp(session, role string, force bool) error {
	target := PaneTarget(session, role)
	// Send text with -l (literal) to avoid tmux key interpretation
	cmd := exec.Command("tmux", "send-keys", "-t", target, "-l", "You have new messages")
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "  [notify] send-keys text for %s failed: %v\n", role, err)
		return err
	}
	// 200ms delay gives Claude Code's TUI time to register the text
	// before the Enter keypress (increased from 100ms for reliability)
	time.Sleep(200 * time.Millisecond)
	// Send Enter separately (not literal — Enter is a tmux key name)
	cmd = exec.Command("tmux", "send-keys", "-t", target, "Enter")
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "  [notify] send-keys Enter for %s failed: %v\n", role, err)
		return err
	}
	return nil
}

// Compact triggers context compaction by injecting /compact into the pane.
// Waits for the agent to become idle first (up to 30 seconds).
func (p *ClaudeCodeProvider) Compact(session, role, target string) error {
	// Wait for agent to reach idle (❯ prompt), max 30 seconds
	idle := false
	for i := 0; i < 30; i++ {
		if p.IsIdle(session, role) {
			idle = true
			break
		}
		time.Sleep(1 * time.Second)
	}
	if !idle {
		// Agent never became idle — skip silently
		return nil
	}

	// A failed clear would append /compact to parked composer text and submit
	// the pair; idle says the agent rests, not that the composer emptied.
	if err := TmuxClearComposer(target); err != nil {
		return fmt.Errorf("clear composer before /compact: %w", err)
	}

	// Inject /compact + Enter (separate calls per tmux send-keys convention)
	if err := TmuxSendKeys(target, "/compact"); err != nil {
		return fmt.Errorf("send /compact: %w", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := TmuxSendKeys(target, "Enter"); err != nil {
		return fmt.Errorf("submit /compact: %w", err)
	}
	return nil
}

func (p *ClaudeCodeProvider) SupportsHooks() bool             { return true }
func (p *ClaudeCodeProvider) SelfPollsInbox() bool            { return true }
func (p *ClaudeCodeProvider) PaneIsEvidence() bool            { return false }
func (p *ClaudeCodeProvider) IdlePromptChar() string          { return idlePromptChar }
func (p *ClaudeCodeProvider) WriteAgentConfig(_ string) error { return nil }

// DetectTaskCompletion is a no-op for Claude Code — hooks handle completion.
func (p *ClaudeCodeProvider) DetectTaskCompletion(_, _, _ string) (bool, bool, string) {
	return false, false, ""
}
