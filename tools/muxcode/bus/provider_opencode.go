package bus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OpenCodeProvider implements the Provider interface for OpenCode CLI
// in TUI mode. Launches the bare `opencode` binary and relies on
// pane-based detection and display-message notifications.
// Server mode is deferred to Phase 5.
type OpenCodeProvider struct{}

// --- Provider interface ---

func (p *OpenCodeProvider) Name() string { return "opencode" }

// ConfigureLaunch populates OpenCode-specific fields in the LaunchConfig.
// Resolves agent definition file and shared prompt for WriteAgentConfig.
func (p *OpenCodeProvider) ConfigureLaunch(cfg *LaunchConfig, role string) {
	// Resolve agent file — OpenCode agents use the same source definitions
	agentName := AgentFileName(role)
	cfg.Agent = agentName
	if agentName != "" {
		installDir := resolveInstallDir()
		agentFile, _ := ResolveAgentFile(agentName, installDir)
		cfg.AgentFile = agentFile
	}

	// Shared prompt (used as agent markdown body in WriteAgentConfig)
	cfg.SharedPrompt = BuildSharedPrompt(role)

	// Edit role: append startup context instruction so the agent restores
	// session state on launch. Replaces the self-addressed inbox message
	// approach used by Claude Code (which SendWakeUp filters out).
	if role == "edit" {
		cfg.SharedPrompt += "\n\n## Startup\n\nOn startup, review last saved context from memory to restore session state: `muxcode memory context`"
	}
}

// BuildExecArgs constructs the OpenCode launch command.
// Passes --agent <role> so each window uses its matching agent config
// from .opencode/agents/<role>.md instead of all defaulting to the
// first alphabetical "primary" agent.
// Passes --model <model> when a per-role model is configured so
// OpenCode uses it instead of its default (e.g. ollama/gemma4).
func (p *OpenCodeProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
	args := []string{"--agent", cfg.Role}
	if model := resolveOpenCodeModel(cfg.Role); model != "" {
		args = append(args, "--model", model)
	}
	return cfg.CLI, args
}

// IsIdle always returns false for TUI mode.
// The TUI has no stable prompt character that can be matched via pane capture.
func (p *OpenCodeProvider) IsIdle(session, role string) bool {
	return false
}

// IsAlive checks whether the OpenCode TUI is running via pane capture.
// Looks for "opencode" text or box-drawing characters (TUI frame).
// If the pane shows a bare shell prompt, the agent is dead.
func (p *OpenCodeProvider) IsAlive(session, role string) bool {
	target := PaneTarget(session, role)
	// Route through TmuxOutput (the mockable tmuxOutputRunner) so unit tests can
	// stub pane capture without a live tmux session.
	out, err := TmuxOutput("capture-pane", "-t", target, "-p", "-S", "-5")
	if err != nil {
		return true // indeterminate -> assume alive
	}
	lines := strings.Split(out, "\n")

	// Shell prompt check first — if at a bare shell prompt, agent is dead.
	// This must come before TUI marker checks because exit/error output
	// may contain "opencode" text or box-drawing characters that would
	// false-positive the TUI checks.
	if isShellPrompt(lines) {
		return false
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "opencode") {
			return true
		}
		// Box-drawing characters indicate TUI is rendered
		for _, ch := range []string{"─", "│", "╭", "╰", "┌", "└"} {
			if strings.Contains(trimmed, ch) {
				return true
			}
		}
	}
	return true // indeterminate -> assume alive
}

// ClassifyPane determines the startup state of an OpenCode pane.
// Box-drawing characters indicate the TUI has rendered and is ready.
func (p *OpenCodeProvider) ClassifyPane(content string) PaneState {
	// TUI mode: box-drawing characters indicate the TUI has rendered
	for _, ch := range []string{"─", "│", "╭", "╰", "┌", "└"} {
		if strings.Contains(content, ch) {
			return PaneIdle
		}
	}
	// Check for common error states
	if strings.Contains(content, "Error") || strings.Contains(content, "FATAL") {
		return PaneNotReady
	}
	return PaneNotReady
}

// AcceptStartup handles OpenCode TUI startup — no action needed once
// the TUI has rendered (ClassifyPane returns PaneIdle).
func (p *OpenCodeProvider) AcceptStartup(session, pane string, state PaneState) bool {
	return state == PaneIdle
}

// SendWakeUp wakes an OpenCode agent that has messages waiting: it types
// InboxPointerSentence and Enter (typeInboxPointer), and the agent reads the
// messages — reply lines included — with its own `muxcode inbox`, which
// consumes and receipts them. No message text is typed (MUX-262, the user's
// decision of 2026-12-21): a payload typed into a pane that had just become a
// shell ran as a command.
func (p *OpenCodeProvider) SendWakeUp(session, role string, force bool) error {
	target := PaneTarget(session, role)

	if !force {
		if err := unforcedWakeGate(session, role); err != nil {
			return err
		}
	}

	unlock, err := wakeHaltLock(session, role)
	if err != nil {
		return err
	}
	defer unlock()

	msgs, err := Peek(session, role)
	if err != nil || len(msgs) == 0 {
		return nil // nothing to wake for
	}
	if _, err := captureInjectionTarget(session, target, role); err != nil {
		return err
	}
	if !listenerlessWakeHasWork(session, role, msgs) {
		return nil
	}
	guard := func() error { return paneStillAgent(session, target, role, "opencode wake") }
	return typeInboxPointer(session, target, role, InboxPointerSentence, guard)
}

// Compact is a no-op for TUI mode — the TUI manages its own context
// and auto-compacts at 95%.
func (p *OpenCodeProvider) Compact(session, role, target string) error {
	return nil
}

func (p *OpenCodeProvider) SupportsHooks() bool    { return false }
func (p *OpenCodeProvider) SelfPollsInbox() bool   { return false }
func (p *OpenCodeProvider) PaneIsEvidence() bool   { return true }
func (p *OpenCodeProvider) IdlePromptChar() string { return "" }

// WriteAgentConfig generates the OpenCode agent definition file at
// .opencode/agents/<role>.md with YAML frontmatter containing
// permissions translated from muxcode tool profiles, and the conversation
// scrub plugin beside it (MUX-203).
func (p *OpenCodeProvider) WriteAgentConfig(role string) error {
	return errors.Join(writeOpenCodeAgentConfig(role), writeOpenCodeScrubPlugin())
}

// --- Agent config generation ---

// writeOpenCodeAgentConfig generates .opencode/agents/<role>.md with
// YAML frontmatter containing permissions translated from tool profiles.
func writeOpenCodeAgentConfig(role string) error {
	// Ensure .opencode/agents/ directory exists
	dir := filepath.Join(".opencode", "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}

	// Build agent content
	agentName := AgentFileName(role)
	description := role + " agent"
	var agentBody string

	// Read the source agent definition if available
	if agentName != "" {
		installDir := resolveInstallDir()
		agentFile, _ := ResolveAgentFile(agentName, installDir)
		if agentFile != "" {
			data, err := os.ReadFile(agentFile)
			if err == nil {
				fm, body := ExtractFrontmatter(string(data))
				if fm.Description != "" {
					description = fm.Description
				}
				agentBody = body
			}
		}
	}

	// Build permission block from tool profiles
	permissions := translateToolProfile(role)

	// Build shared prompt
	sharedPrompt := BuildSharedPrompt(role)

	// Compose the markdown file
	var buf strings.Builder
	buf.WriteString("---\n")
	buf.WriteString(fmt.Sprintf("description: %s\n", description))
	buf.WriteString("mode: primary\n")

	// Model selection
	model := resolveOpenCodeModel(role)
	if model != "" {
		buf.WriteString(fmt.Sprintf("model: %s\n", model))
	}

	// Permission block
	if permissions != "" {
		buf.WriteString(permissions)
	}

	buf.WriteString("---\n\n")

	// Agent body from definition file — adapt hook references for non-hook provider
	if agentBody != "" {
		agentBody = adaptBodyForNonHookProvider(agentBody, role)
		buf.WriteString(agentBody)
		buf.WriteString("\n\n")
	}

	// Shared prompt
	if sharedPrompt != "" {
		buf.WriteString(sharedPrompt)
		buf.WriteString("\n")
	}

	// Write the file
	outPath := filepath.Join(dir, role+".md")
	return os.WriteFile(outPath, []byte(buf.String()), 0o644)
}

// translateToolProfile converts muxcode tool profiles to OpenCode permission YAML.
// Returns a YAML fragment suitable for embedding in frontmatter.
// DenyTools from the profile are emitted as bash deny entries, providing
// delegation enforcement for non-hook providers (replaces PreToolUse guard hook).
func translateToolProfile(role string) string {
	cfg := Config()
	profile, ok := cfg.ToolProfiles[resolveRoleAlias(role)]
	if !ok {
		return ""
	}

	tools := resolveProfile(cfg, profile)
	if len(tools) == 0 && len(profile.DenyTools) == 0 {
		return ""
	}

	bashAllow := []string{}
	bashDeny := []string{}
	editAllow := false

	for _, tool := range tools {
		switch {
		case tool == "Write" || tool == "Edit":
			editAllow = true
		case strings.HasPrefix(tool, "Bash(") && strings.HasSuffix(tool, ")"):
			// Extract the pattern from Bash(pattern)
			pattern := tool[5 : len(tool)-1]
			bashAllow = append(bashAllow, pattern)
		case strings.HasPrefix(tool, "!Bash(") && strings.HasSuffix(tool, ")"):
			// Deny pattern: !Bash(pattern)
			pattern := tool[6 : len(tool)-1]
			bashDeny = append(bashDeny, pattern)
			// Read, Grep, Glob — implicitly allowed in OpenCode, no permission needed
		}
	}

	// Append DenyTools from the profile config (e.g. edit role's prohibited commands)
	bashDeny = append(bashDeny, profile.DenyTools...)

	if len(bashAllow) == 0 && len(bashDeny) == 0 && !editAllow {
		return ""
	}

	var buf strings.Builder
	buf.WriteString("permission:\n")

	if len(bashAllow) > 0 || len(bashDeny) > 0 {
		buf.WriteString("  bash:\n")
		for _, pattern := range bashAllow {
			buf.WriteString(fmt.Sprintf("    \"%s\": allow\n", pattern))
		}
		for _, pattern := range bashDeny {
			buf.WriteString(fmt.Sprintf("    \"%s\": deny\n", pattern))
		}
	}

	switch {
	case IsValidationRole(resolveRoleAlias(role)):
		buf.WriteString(openCodeSourceEditRules(resolveRoleAlias(role))) // never-author (MUX-157)
	case editAllow:
		buf.WriteString("  edit: allow\n")
	}

	// Allow access to all external directories — agents run in a multi-project
	// context and frequently need to read files outside the project root
	// (e.g. reviewing diffs, reading configs). Without this, OpenCode prompts
	// for permission on every external path, blocking unattended agents.
	buf.WriteString("  external_directory: allow\n")

	return buf.String()
}

// resolveOpenCodeModel returns the OpenCode model string for a role.
// Resolution: per-role env → OpenCode role default → Claude model fallback.
func resolveOpenCodeModel(role string) string {
	// Check for explicit per-role model env var (shared across providers)
	if model := os.Getenv(RoleModelEnvVar(role)); model != "" {
		return model
	}

	// OpenCode role default (MiniMax M3 for command-execution roles)
	if model := RoleOpenCodeModelDefault(role); model != "" {
		return model
	}

	// Fallback: map Claude model to Anthropic provider format
	claudeModel := resolveClaudeModel(role)
	if claudeModel == "" {
		claudeModel = RoleClaudeModelDefault(role)
	}
	if claudeModel == "" {
		return ""
	}

	// Translate: claude-sonnet-5 -> anthropic/claude-sonnet-5
	if !strings.Contains(claudeModel, "/") {
		return "anthropic/" + claudeModel
	}
	return claudeModel
}

// DetectTaskCompletion analyzes captured pane content from the OpenCode TUI
// to determine if the agent has finished processing a task.
//
// Completion signals (from OpenCode Zen mode output):
//   - Stop marker "▣" followed by role/model/timing (e.g. "▣  Build · MiniMax M2.5 Free · 12.9s")
//   - Status bar at bottom with ctrl+p indicator
//
// Active signals (task still running):
//   - Running marker "▸" (spinning indicator)
//   - "Thinking:" blocks in output
//
// Error signals:
//   - Lines containing "error", "Error", "FATAL", "failed" (case-insensitive check)
//   - "permission denied", "command not found"
func (p *OpenCodeProvider) DetectTaskCompletion(session, role, paneContent string) (completed bool, errored bool, summary string) {
	if paneContent == "" {
		return false, false, ""
	}

	lines := strings.Split(paneContent, "\n")

	// Check for active signals first — if the agent is still working, don't report
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "▸") {
			return false, false, "" // still running
		}
	}

	// A pane sitting at a bare shell prompt has no agent running in it. Any
	// stop marker still on screen belongs to a previous task, and the text
	// around it is whatever the shell printed — a login banner, the launch
	// command. Reporting completion from that fabricates a result for work
	// that was never done: it is how "run chsh -s /bin/zsh" was recorded as a
	// successful build.
	if isShellPrompt(lines) {
		return false, false, ""
	}

	// Look for the stop marker "▣" which indicates task completion
	var stopLine string
	hasStop := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "▣") {
			hasStop = true
			stopLine = trimmed
		}
	}

	if !hasStop {
		return false, false, "" // no completion signal
	}

	// Check for error indicators in the output above the stop marker
	// Error detection uses phrase patterns to reduce false positives.
	// "failed" alone would match "0 tests failed" (a success message).
	errorPatterns := []string{
		"error:", "error!", "ERROR:",
		"fatal:", "FATAL",
		"build failed", "compilation failed", "test failed",
		"permission denied", "command not found",
		"exit code 1", "exit code 2", "non-zero exit",
		"panic:", "segfault",
	}
	// Negative patterns: skip lines that look like success summaries
	successPatterns := []string{
		"0 failed", "0 errors", "no errors", "no issues",
		"all clean", "all passed", "succeeded",
	}
	var errorLines []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Skip the stop/status lines themselves
		if strings.Contains(trimmed, "▣") || strings.Contains(trimmed, "ctrl+p") {
			continue
		}
		lower := strings.ToLower(trimmed)
		// Skip lines that match success patterns
		isSuccess := false
		for _, sp := range successPatterns {
			if strings.Contains(lower, sp) {
				isSuccess = true
				break
			}
		}
		if isSuccess {
			continue
		}
		for _, pat := range errorPatterns {
			if strings.Contains(lower, pat) {
				errorLines = append(errorLines, trimmed)
				break
			}
		}
	}

	// Build summary from stop line (contains role, model, timing)
	summary = stopLine
	if summary == "" {
		summary = "Task completed"
	}

	// Extract the content between the injected prompt and the stop marker
	// to build a more useful summary for the requester
	var contentLines []string
	pastPrompt := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "▣") {
			break // stop at completion marker
		}
		// Skip empty lines at the start
		if !pastPrompt && trimmed == "" {
			continue
		}
		pastPrompt = true
		// Skip box-drawing / UI chrome
		if isUIChrome(trimmed) {
			continue
		}
		if trimmed != "" {
			contentLines = append(contentLines, trimmed)
		}
	}

	// Build a useful summary: last few content lines + stop line
	if len(contentLines) > 10 {
		contentLines = contentLines[len(contentLines)-10:]
	}
	var sb strings.Builder
	for _, cl := range contentLines {
		sb.WriteString(cl)
		sb.WriteString("\n")
	}
	sb.WriteString(stopLine)
	summary = sb.String()

	if len(errorLines) > 0 {
		return true, true, summary
	}
	return true, false, summary
}

// isUIChrome returns true if the line is OpenCode TUI decoration.
func isUIChrome(line string) bool {
	// A line opening with a box-drawing or block-element rune is frame, not
	// content. This tests the Unicode ranges rather than a list of literals:
	// the original list held only "─╭╰┌└╹╻", so OpenCode's much more common
	// "│ ┃ ├ ┤ ┬ ┼" leaked through — table rows and every "┃ "-prefixed
	// transcript line ended up inside synthesized task responses.
	if r := []rune(line); len(r) > 0 {
		switch {
		case r[0] >= 0x2500 && r[0] <= 0x257F: // Box Drawing
			return true
		case r[0] >= 0x2580 && r[0] <= 0x259F: // Block Elements
			return true
		}
	}
	// Status bar lines
	if strings.Contains(line, "ctrl+p") && strings.Contains(line, "commands") {
		return true
	}
	return false
}

// nonHookBodyRewrites maps a role to the definition sentences that describe
// hook behaviour, each with the text a hookless provider's agent reads instead:
// build and test send their chain request manually, edit self-enforces
// delegation and orchestrates build→test→review itself.
//
// Keys match WHOLE sentences of agents/<AgentFileName(role)>.md. A narrower
// substring rule (e.g. only "the bash hook auto-chains build->test on success")
// mangles "do NOT send a test request — <justification>" into a
// self-contradiction ("do NOT send a test request — send a test request
// manually"). The cost is that editing a sentence silently disables its
// rewrite — MUX-211, where edit's key went stale and OpenCode's edit agent kept
// being told a PreToolUse hook enforced its delegation — so
// TestNonHookBodyRewriteKeysMatchShippedDefinitions pins every key.
var nonHookBodyRewrites = map[string]map[string]string{
	"build": {
		"The bash hook automatically chains to the test agent — do NOT send a test request yourself.":                                                                               "Your CLI does not support automatic hooks. After a successful build, send the test request manually:\n`muxcode send test test \"Build succeeded, run tests\" --type request`",
		"Do NOT run tests yourself and do NOT send a test request — the bash hook auto-chains build->test on success. No `pnpm test`/`jest`/`go test`/`pytest`, not even to debug.": "Do NOT run tests yourself to debug — no `pnpm test`/`jest`/`go test`/`pytest`. After a successful build, send the test request manually (no auto-chain):\n`muxcode send test test \"Build succeeded, run tests\" --type request`",
	},
	"test": {
		"**Do NOT send a review request — the bash hook auto-chains test->review on success.**":                                                      "**After tests pass, send a review request manually** (no auto-chain):\n`muxcode send review review \"Tests passed, review changes\" --type request`",
		"Send exactly ONE reply per request. Do NOT send additional messages to edit or review — the bash hook auto-chains test->review on success.": "Send exactly ONE reply per request to the requester. After tests pass, send a review request manually (no auto-chain):\n`muxcode send review review \"Tests passed, review changes\" --type request`",
	},
	"edit": {
		"A PreToolUse hook (`muxcode hook guard`) enforces this at the tool level — prohibited commands AND direct writes to `docs/**/*.md` are blocked before execution. Always delegate on the first attempt.": "Your CLI does not have a PreToolUse hook to enforce this. The permission system blocks prohibited commands, but you MUST self-enforce delegation rules: never attempt a prohibited command and never write or edit `docs/**/*.md` yourself — delegate on the first attempt.",
		"**The automated chain stops at review.** After review completes, report the results and wait for the user.":                                                                                             "There is no automated hook chain. After code changes, you MUST manually orchestrate: (1) send build, (2) on success send test, (3) on success send review. The chain stops at review — wait for the user before committing.",
	},
}

// adaptBodyForNonHookProvider rewrites agent definition body text to replace
// Claude Code hook chain references with manual bus messaging instructions.
// The source agent definitions assume hooks auto-chain (build→test→review),
// but OpenCode and local LLM providers don't support hooks.
func adaptBodyForNonHookProvider(body, role string) string {
	for old, new := range nonHookBodyRewrites[role] {
		body = strings.ReplaceAll(body, old, new)
	}
	return body
}

// --- Helpers ---

// roleFromPane extracts the role name from a tmux pane target string.
// Format: "session:window.pane" -> returns "window" (which is the role).
func roleFromPane(pane string) string {
	// Strip session prefix
	if idx := strings.Index(pane, ":"); idx >= 0 {
		pane = pane[idx+1:]
	}
	// Strip pane suffix
	if idx := strings.Index(pane, "."); idx >= 0 {
		pane = pane[:idx]
	}
	return pane
}
