package bus

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// LaunchConfig holds all resolved configuration for launching an agent.
type LaunchConfig struct {
	Role      string   // Agent role (e.g. "build", "edit")
	CLI       string   // Agent CLI binary (e.g. "claude", "muxcode-llm-harness", "opencode")
	Provider  Provider // AI CLI provider (resolved from MUXCODE_{ROLE}_CLI env var)
	IsLocal   bool     // True if routing to local LLM (harness/bus agent)
	Agent     string   // Agent definition filename (without .md)
	AgentFile string   // Resolved path to agent definition file (empty if not found)

	// Claude Code flags
	ModelFlags   []string // --model flags
	PermFlags    []string // --dangerously-skip-permissions for non-edit roles
	ToolFlags    []string // --allowedTools flags
	SharedPrompt string   // Combined append-system-prompt content

	// Bound --agent/--agents pair: set together or not at all (MUX-136)
	AgentName    string // Agent name for --agent flag
	AgentJSON    string // JSON for --agents flag
	AgentJSONErr error  // why AgentJSON is empty although AgentFile resolved

	// ResumeSessionID appends --resume <id>; read by the Claude provider only (MUX-126)
	ResumeSessionID string

	// Env holds the name/value pairs the provider sets in the agent's environment
	Env [][2]string

	// Local LLM
	HarnessArgs []string // Args for muxcode-llm-harness or bus agent run

	// Python venv
	VenvDir string // Resolved venv directory (empty if none)
}

// AgentFrontmatter holds extracted YAML frontmatter fields from an agent file.
// Description is the one field muxcode reads itself; Fields carries every other
// top-level key as its raw scalar (`tools: Read, Edit`, `model: opus`; a block
// list is joined with commas) so BuildAgentsJSON can forward the definition's
// restrictions unreduced. Nested lists the keys whose value is a YAML block of
// maps (`hooks:`, `mcpServers:`), in file order: no forwarder parses those, so
// BuildAgentsJSON refuses a definition that depends on one rather than
// launching it reduced.
type AgentFrontmatter struct {
	Description string
	Fields      map[string]string
	Nested      []string
}

// AgentFileName maps role names to agent definition filenames (without .md).
// Returns "" for unknown roles.
func AgentFileName(role string) string {
	switch role {
	case "plan", "planner":
		return "planner"
	case "edit":
		return "code-editor"
	case "build":
		return "code-builder"
	case "test":
		return "test-runner"
	case "review":
		return "code-reviewer"
	case "deploy":
		return "infra-deployer"
	case "run", "runner":
		return "command-runner"
	case "commit", "git":
		return "git-manager"
	case "analyze", "analyst":
		return "editor-analyst"
	case "docs":
		return "doc-writer"
	case "research":
		return "code-researcher"
	case "watch":
		return "log-watcher"
	case "pr-read":
		return "pr-reader"
	case "api":
		return "api-tester"
	case "serve":
		return "dev-server"
	case "auto":
		return "autonomous-agent"
	default:
		return ""
	}
}

// RoleCLIEnvVar returns the per-role CLI env var name.
// Maps role names to MUXCODE_{ROLE}_CLI env vars.
func RoleCLIEnvVar(role string) string {
	switch role {
	case "plan", "planner":
		return "MUXCODE_PLAN_CLI"
	case "commit", "git":
		return "MUXCODE_COMMIT_CLI"
	case "build":
		return "MUXCODE_BUILD_CLI"
	case "test":
		return "MUXCODE_TEST_CLI"
	case "review":
		return "MUXCODE_REVIEW_CLI"
	case "deploy":
		return "MUXCODE_DEPLOY_CLI"
	case "edit":
		return "MUXCODE_EDIT_CLI"
	case "analyze", "analyst":
		return "MUXCODE_ANALYZE_CLI"
	case "docs":
		return "MUXCODE_DOCS_CLI"
	case "research":
		return "MUXCODE_RESEARCH_CLI"
	case "watch":
		return "MUXCODE_WATCH_CLI"
	case "serve":
		return "MUXCODE_SERVE_CLI"
	case "pr-read":
		return "MUXCODE_PR_READ_CLI"
	case "run", "runner":
		return "MUXCODE_RUN_CLI"
	case "api":
		return "MUXCODE_API_CLI"
	case "webhook":
		return "MUXCODE_WEBHOOK_CLI"
	case "auto":
		return "MUXCODE_AUTO_CLI"
	default:
		return "MUXCODE_" + strings.ToUpper(strings.ReplaceAll(role, "-", "_")) + "_CLI"
	}
}

// RoleClaudeModelEnvVar returns the per-role Claude model env var name.
func RoleClaudeModelEnvVar(role string) string {
	switch role {
	case "plan", "planner":
		return "MUXCODE_PLAN_CLAUDE_MODEL"
	case "commit", "git":
		return "MUXCODE_COMMIT_CLAUDE_MODEL"
	case "build":
		return "MUXCODE_BUILD_CLAUDE_MODEL"
	case "test":
		return "MUXCODE_TEST_CLAUDE_MODEL"
	case "review":
		return "MUXCODE_REVIEW_CLAUDE_MODEL"
	case "deploy":
		return "MUXCODE_DEPLOY_CLAUDE_MODEL"
	case "edit":
		return "MUXCODE_EDIT_CLAUDE_MODEL"
	case "analyze", "analyst":
		return "MUXCODE_ANALYZE_CLAUDE_MODEL"
	case "docs":
		return "MUXCODE_DOCS_CLAUDE_MODEL"
	case "research":
		return "MUXCODE_RESEARCH_CLAUDE_MODEL"
	case "watch":
		return "MUXCODE_WATCH_CLAUDE_MODEL"
	case "serve":
		return "MUXCODE_SERVE_CLAUDE_MODEL"
	case "pr-read":
		return "MUXCODE_PR_READ_CLAUDE_MODEL"
	case "run", "runner":
		return "MUXCODE_RUN_CLAUDE_MODEL"
	case "api":
		return "MUXCODE_API_CLAUDE_MODEL"
	case "webhook":
		return "MUXCODE_WEBHOOK_CLAUDE_MODEL"
	case "auto":
		return "MUXCODE_AUTO_CLAUDE_MODEL"
	default:
		return "MUXCODE_" + strings.ToUpper(strings.ReplaceAll(role, "-", "_")) + "_CLAUDE_MODEL"
	}
}

// RoleCodexModelEnvVar returns the per-role Codex model env var name.
func RoleCodexModelEnvVar(role string) string {
	switch role {
	case "commit", "git":
		return "MUXCODE_COMMIT_CODEX_MODEL"
	case "build":
		return "MUXCODE_BUILD_CODEX_MODEL"
	case "test":
		return "MUXCODE_TEST_CODEX_MODEL"
	case "review":
		return "MUXCODE_REVIEW_CODEX_MODEL"
	case "deploy":
		return "MUXCODE_DEPLOY_CODEX_MODEL"
	case "edit":
		return "MUXCODE_EDIT_CODEX_MODEL"
	case "analyze", "analyst":
		return "MUXCODE_ANALYZE_CODEX_MODEL"
	case "watch":
		return "MUXCODE_WATCH_CODEX_MODEL"
	case "serve":
		return "MUXCODE_SERVE_CODEX_MODEL"
	case "run", "runner":
		return "MUXCODE_RUN_CODEX_MODEL"
	default:
		return "MUXCODE_" + strings.ToUpper(strings.ReplaceAll(role, "-", "_")) + "_CODEX_MODEL"
	}
}

// RoleCodexModelDefault returns the default Codex model for a role:
// review → gpt-6.2-astra (the top tier, where a missed defect costs most),
// build/test/watch → gpt-6.1-terra (fast command execution), everything else →
// gpt-6.2-sol. All three were verified against a ChatGPT-signed-in codex 0.174
// on 2026-12-08; gpt-5.5, the previous default, is refused there since its
// 2026-10-14 retirement, and a refused model fails on the agent's first request.
func RoleCodexModelDefault(role string) string {
	switch role {
	case "review":
		return "gpt-6.2-astra"
	case "build", "test", "watch":
		return "gpt-6.1-terra"
	default:
		return "gpt-6.2-sol"
	}
}

// RoleClaudeModelDefault returns the default Claude model for a role.
// plan/auto → fable (flagship), edit/review/analyze → opus, everything else → sonnet.
func RoleClaudeModelDefault(role string) string {
	switch role {
	case "plan", "planner", "auto":
		return "claude-fable-5-2"
	case "edit", "review", "analyze", "analyst":
		return "claude-opus-5-5"
	case "build", "test", "api", "deploy", "run", "runner", "watch", "commit", "git", "serve":
		return "claude-sonnet-5-5"
	default:
		return ""
	}
}

// RoleOpenCodeModelDefault returns the default OpenCode model for a role.
// OpenCode model IDs require the provider prefix (e.g. "opencode-go/") and
// must exist in `opencode models` — an agent pointed at a model the catalog
// does not offer still launches and shows a healthy pane, then fails on its
// first request. qwen3.5-plus and minimax-m2.5 were both such phantoms.
//
// review/analyze → Qwen 3.7 Plus (strong analytical model).
// build/test/deploy/run/watch/commit → MiniMax M3 (fast command execution and git).
func RoleOpenCodeModelDefault(role string) string {
	switch role {
	case "edit":
		return "opencode-go/deepseek-v4-pro"
	case "review", "analyze", "analyst":
		return "opencode-go/qwen3.7-plus"
	case "research":
		return "opencode-go/deepseek-v4-pro"
	case "build", "test", "deploy", "run", "runner", "watch", "serve", "commit", "git":
		return "opencode-go/minimax-m3"
	default:
		return ""
	}
}

// InlineFallbackPrompt returns an inline system prompt for roles that have
// no agent definition file. Returns "" for unknown roles.
func InlineFallbackPrompt(role string) string {
	switch role {
	case "plan", "planner":
		return "You are the plan agent. Focus on maintaining project documentation — requirements specs, architecture docs, and planning artifacts. Read code changes, update docs, check off completed phases, record decisions. Scoped to docs/ directories only."
	case "edit":
		return "You are the edit agent. Focus on writing and modifying code. Make precise, minimal changes that follow existing patterns. One concern at a time."
	case "build":
		return "You are the build agent. Focus on building, compiling, and packaging. Run the project's build command. Diagnose and fix build failures."
	case "test":
		return "You are the test agent. Focus on writing, running, and debugging tests. Run the project's test command. Analyze failures and suggest fixes."
	case "review":
		return "You are the review agent. Focus on reviewing code for correctness, security, and quality. Run git diff and provide feedback organized by severity."
	case "deploy":
		return "You are the deploy agent. Focus on infrastructure as code and deployments. Write, review, and debug infrastructure definitions. Run deployment diffs. Check security and compliance."
	case "run", "runner":
		return "You are the run agent. Focus on executing commands and processes. Confirm target environment before running. Show command and parse responses. Report errors clearly."
	case "commit", "git":
		return "You are the commit agent. Focus on git operations: branches, commits, rebasing, PRs. Run git status, git diff, gh pr commands. Keep the repo clean."
	case "analyze", "analyst":
		return "You are the analyze agent. Evaluate code changes, builds, tests, reviews, deployments, and runs. Explain what happened, why it matters, and what to watch for. Highlight patterns and concepts. Be concise but informative."
	case "docs":
		return "You are the docs agent. Generate, update, and maintain project documentation. Read code changes, update READMEs, write doc comments, maintain changelogs. Keep docs accurate and in sync with the code."
	case "research":
		return "You are the research agent. Search the web, read documentation, explore codebases, and answer technical questions. Provide concise findings with sources. Summarize APIs, libraries, and patterns."
	case "watch":
		return "You are the watch agent. Monitor logs from local files, CloudWatch, Kubernetes, and Docker. Tail logs, detect errors, summarize patterns. Report findings to the edit agent via the bus."
	case "pr-read":
		return "You are the pr-read agent. Read GitHub PR reviews and CI check failures, then report suggested fixes to the edit agent. Use gh pr view, gh pr checks, gh api to read feedback. Never modify files directly — report suggestions only. The edit agent will prompt the user before making changes."
	case "api":
		return "You are the API testing agent. Manage API collections and environments using muxcode api subcommands. Execute requests via curl with jq formatting. Support variable substitution from environments. Log requests to history. Report results (status, timing, response) to the edit agent."
	case "auto":
		return "You are the autonomous agent. Poll Jira for assigned stories, create requirements docs, implement features, and submit PRs — all without user intervention. Delegate freely to build, test, review, deploy, run, watch, and commit agents via the message bus."
	default:
		return "You are a general-purpose coding assistant."
	}
}

// ExtractFrontmatter parses YAML frontmatter from agent definition content.
// Returns the frontmatter fields and the body (content after frontmatter).
func ExtractFrontmatter(content string) (AgentFrontmatter, string) {
	var fm AgentFrontmatter

	if !strings.HasPrefix(content, "---") {
		return fm, content
	}

	// Find second ---
	rest := content[3:]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return fm, content
	}

	fm.Fields = map[string]string{}
	current := ""
	scanner := bufio.NewScanner(strings.NewReader(rest[:idx]))
	for scanner.Scan() {
		line := scanner.Text()
		if line != strings.TrimLeft(line, " \t") {
			if item, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok && current != "" {
				fm.Fields[current] = strings.Trim(fm.Fields[current]+","+strings.TrimSpace(item), ",")
			} else if current != "" {
				fm.Nested = append(fm.Nested, current)
				current = ""
			}
			continue
		}
		if line == "" || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		current = key
		if key == "description" {
			fm.Description = value
		} else if value != "" {
			fm.Fields[key] = value
		}
	}

	// Body is everything after second --- + newline
	body := rest[idx+4:]
	if strings.HasPrefix(body, "\n") {
		body = body[1:]
	}

	return fm, body
}

// ResolveAgentFile searches for an agent definition file in 3-tier priority order:
//  1. .claude/agents/<name>.md (project-local)
//  2. ~/.config/muxcode/agents/<name>.md (user config)
//  3. <installDir>/agents/<name>.md (muxcode defaults)
//
// Returns (path, tier) where tier is 1/2/3, or ("", 0) if not found.
// installDir is the install directory for muxcode defaults (e.g. from MUXCODE_INSTALL_DIR).
func ResolveAgentFile(name, installDir string) (string, int) {
	if name == "" {
		return "", 0
	}

	// Tier 1: project-local
	p := filepath.Join(".claude", "agents", name+".md")
	if _, err := os.Stat(p); err == nil {
		return p, 1
	}

	// Tier 2: user config
	home, _ := os.UserHomeDir()
	if home != "" {
		p = filepath.Join(home, ".config", "muxcode", "agents", name+".md")
		if _, err := os.Stat(p); err == nil {
			return p, 2
		}
	}

	// Tier 3: install dir defaults
	if installDir != "" {
		p = filepath.Join(installDir, "agents", name+".md")
		if _, err := os.Stat(p); err == nil {
			return p, 3
		}
	}

	return "", 0
}

// agentJSONKeys maps the frontmatter keys Claude Code accepts on a subagent
// definition to how the --agents JSON types them. Keys outside this set stay
// muxcode-side: an unknown key does nothing in Claude (2.1.258 accepts one
// without complaint — verified live in MUX-136 Phase 5), so forwarding it
// buys nothing, while dropping a known one silently strips a restriction —
// the tier-1 regression Phase 1 introduced.
var agentJSONKeys = map[string]string{
	"tools":           "list",
	"disallowedTools": "list",
	"skills":          "list",
	"maxTurns":        "int",
	"background":      "bool",
	"model":           "string",
	"permissionMode":  "string",
	"memory":          "string",
	"effort":          "string",
	"isolation":       "string",
	"color":           "string",
	"initialPrompt":   "string",
}

// agentJSONNestedKeys are the keys Claude Code accepts only as nested objects.
// ExtractFrontmatter does not parse nested YAML, so a definition declaring one
// cannot be forwarded whole — and forwarding it without the key would launch
// the agent with fewer restrictions than its file grants, the MUX-136
// downgrade in a new shape. Such a definition is refused, never reduced;
// nested keys outside this set are muxcode-side metadata and drop like any
// unknown scalar.
var agentJSONNestedKeys = []string{"hooks", "mcpServers", "experimental"}

// uncarriableKey returns the first Claude nested-object key the definition
// declares — as a YAML block (Nested) or an inline flow map (Fields) — or ""
// when the whole definition is forwardable.
func (fm AgentFrontmatter) uncarriableKey() string {
	for _, key := range agentJSONNestedKeys {
		if _, inline := fm.Fields[key]; inline || slices.Contains(fm.Nested, key) {
			return key
		}
	}
	return ""
}

// BuildAgentsJSON constructs the JSON value for Claude Code's --agents flag
// from a definition file's frontmatter and body, carrying every restriction
// the file declares so the launched agent is never less constrained than its
// definition. A definition the forwarder cannot carry whole is an error, not
// a reduced JSON — see agentJSONNestedKeys.
func BuildAgentsJSON(name string, fm AgentFrontmatter, prompt string) (string, error) {
	if key := fm.uncarriableKey(); key != "" {
		return "", fmt.Errorf("frontmatter %s: nested definitions are not carried into --agents JSON, and launching without it would drop a restriction", key)
	}
	def := map[string]any{"description": fm.Description, "prompt": prompt}
	for key, raw := range fm.Fields {
		switch agentJSONKeys[key] {
		case "list":
			def[key] = splitFrontmatterList(raw)
		case "int":
			n, err := strconv.Atoi(raw)
			if err != nil {
				return "", fmt.Errorf("frontmatter %s: %w", key, err)
			}
			def[key] = n
		case "bool":
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return "", fmt.Errorf("frontmatter %s: %w", key, err)
			}
			def[key] = b
		case "string":
			def[key] = strings.Trim(raw, `"'`)
		}
	}

	data, err := json.Marshal(map[string]any{name: def})
	if err != nil {
		return "", fmt.Errorf("marshal agents JSON: %w", err)
	}
	return string(data), nil
}

// splitFrontmatterList parses the comma-separated form Claude documents
// (`tools: Read, Edit`), an inline YAML list (`[Read, Edit]`), or a block list
// already joined by ExtractFrontmatter.
func splitFrontmatterList(raw string) []string {
	raw = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(raw), "["), "]")
	items := []string{}
	for _, item := range strings.Split(raw, ",") {
		if item = strings.Trim(strings.TrimSpace(item), `"'`); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// ResolveVenv finds an active Python venv directory.
// Checks MUXCODE_VENV_DIR env, then .venv, then venv.
// Returns "" if no venv found.
func ResolveVenv() string {
	if v := os.Getenv("MUXCODE_VENV_DIR"); v != "" {
		activate := filepath.Join(v, "bin", "activate")
		if _, err := os.Stat(activate); err == nil {
			return v
		}
	}
	for _, candidate := range []string{".venv", "venv"} {
		activate := filepath.Join(candidate, "bin", "activate")
		if _, err := os.Stat(activate); err == nil {
			return candidate
		}
	}
	return ""
}

// BuildSharedPrompt assembles the combined --append-system-prompt content
// from shared prompt, skills, context, task file, and session resume for a role.
func BuildSharedPrompt(role string) string {
	var parts []string

	// 1. Shared coordination prompt
	if prompt := SharedPrompt(role); prompt != "" {
		parts = append(parts, prompt)
	}

	// 2. Skills
	skills, _ := SkillsForRole(role)
	if skillPrompt := FormatSkillsPrompt(skills); skillPrompt != "" {
		parts = append(parts, skillPrompt)
	}

	// 3. Context files
	ctxFiles, _ := AllContextFilesForRole(role)
	if ctxPrompt := FormatContextPrompt(ctxFiles); ctxPrompt != "" {
		parts = append(parts, ctxPrompt)
	}

	// 4. Task file (agent role only)
	if taskPrompt := ResolveTaskFile(role); taskPrompt != "" {
		parts = append(parts, taskPrompt)
	}

	// 5. Session resume
	resume, _ := ResumeContext(role)
	if resume != "" {
		parts = append(parts, resume)
	}

	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n")
}

// ResolveTaskFile reads the natural-language task file for the agent role.
// Returns empty string for non-agent roles or if no task file is found.
//
// Resolution order:
//  1. MUXCODE_AUTO_TASKS env var (explicit path)
//  2. .muxcode/agent-tasks.md (project-local)
//  3. ~/.config/muxcode/agent-tasks.md (user-global)
func ResolveTaskFile(role string) string {
	if role != "auto" {
		return ""
	}
	path := resolveTaskFilePath()
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	content := strings.TrimSpace(string(data))
	if content == "" {
		return ""
	}
	return "## Agent task configuration\n\n" +
		"The following task configuration was loaded from `" + path + "`.\n" +
		"Environment variables override these values when set.\n\n" +
		content
}

// resolveTaskFilePath returns the path to the agent task file, or empty if none found.
func resolveTaskFilePath() string {
	// 1. Explicit env var
	if v := os.Getenv("MUXCODE_AUTO_TASKS"); v != "" {
		if _, err := os.Stat(v); err == nil {
			return v
		}
	}
	// 2. Project-local
	local := filepath.Join(".muxcode", "agent-tasks.md")
	if _, err := os.Stat(local); err == nil {
		return local
	}
	// 3. User-global
	home, _ := os.UserHomeDir()
	if home != "" {
		global := filepath.Join(home, ".config", "muxcode", "agent-tasks.md")
		if _, err := os.Stat(global); err == nil {
			return global
		}
	}
	return ""
}

// ResolveLaunchConfig resolves all configuration needed to launch an agent.
// It loads runtime overrides first (highest priority), then resolves the
// provider from environment variables, delegates CLI-specific configuration
// to the provider, and sets provider-independent fields.
func ResolveLaunchConfig(role string) *LaunchConfig {
	// Load runtime overrides first (highest priority).
	// Override files set env vars that are picked up by the existing
	// os.Getenv resolution in ResolveProvider, resolveClaudeModel,
	// resolveOpenCodeModel, etc.
	_ = LoadRuntimeOverrides(BusSession(), role)

	cfg := &LaunchConfig{
		Role: role,
	}

	// Resolve provider and CLI from environment variables
	cfg.Provider = ResolveProvider(role)
	cfg.CLI = ResolveProviderCLI(role)

	// Delegate CLI-specific configuration to provider
	// (agent file resolution, model flags, permissions, tools, prompt)
	cfg.Provider.ConfigureLaunch(cfg, role)

	// Python venv (provider-independent)
	cfg.VenvDir = ResolveVenv()

	return cfg
}

// BuildExecArgs constructs the final CLI arguments for launching an agent.
// Returns (binary, args) suitable for syscall.Exec or exec.Command.
// Delegates to the Provider when set; falls back to type-based dispatch
// for manually constructed LaunchConfig (e.g. tests).
func (c *LaunchConfig) BuildExecArgs() (string, []string) {
	if c.Provider != nil {
		return c.Provider.BuildExecArgs(c)
	}
	// Legacy fallback for manually constructed LaunchConfig (e.g. tests)
	if c.IsLocal {
		p := &LocalProvider{}
		return p.BuildExecArgs(c)
	}
	p := &ClaudeCodeProvider{}
	return p.BuildExecArgs(c)
}

// buildHarnessArgs constructs args for the local LLM harness.
func buildHarnessArgs(role string) []string {
	args := []string{"run", role}

	// Per-role model: MUXCODE_{ROLE}_MODEL → MUXCODE_OLLAMA_MODEL → default
	model := RoleModel(role)
	defaultModel := DefaultOllamaConfig().Model
	if model != defaultModel {
		args = append(args, "--model", model)
	}

	// Custom Ollama URL
	ollamaURL := os.Getenv("MUXCODE_OLLAMA_URL")
	if ollamaURL != "" && ollamaURL != "http://localhost:11434" {
		args = append(args, "--url", ollamaURL)
	}

	// TUI mode: enabled by default, disable with MUXCODE_HARNESS_TUI=0
	if os.Getenv("MUXCODE_HARNESS_TUI") != "0" {
		args = append(args, "--tui")
	}

	return args
}

// RoleConfig holds the effective CLI, model, and resolution source for a role.
type RoleConfig struct {
	Role      string // agent role name
	CLI       string // effective CLI (claude, opencode, codex, local)
	CLISource string // where CLI was resolved from
	Model     string // effective model
	ModelSrc  string // where model was resolved from
}

// EffectiveConfig returns the resolved CLI, model, and resolution source
// for a role. Does not mutate process environment — reads override files
// and env vars without calling os.Setenv.
func EffectiveConfig(role string) RoleConfig {
	rc := RoleConfig{Role: role}
	session := BusSession()

	// --- CLI resolution ---
	cliKey := RoleCLIEnvVar(role)

	// 1. Runtime override (session-scoped)
	if session != "" {
		if overrides, err := ReadRuntimeOverrides(session, role); err == nil && overrides != nil {
			if v, ok := overrides[cliKey]; ok && v != "" {
				rc.CLI = v
				rc.CLISource = "runtime override"
			}
		}
	}
	// 2. Per-role env var
	if rc.CLI == "" {
		if v := os.Getenv(cliKey); v != "" {
			rc.CLI = v
			rc.CLISource = "env: " + cliKey
		}
	}
	// 3. Session-wide env var
	if rc.CLI == "" {
		if v := os.Getenv("MUXCODE_AGENT_CLI"); v != "" {
			rc.CLI = v
			rc.CLISource = "env: MUXCODE_AGENT_CLI"
		}
	}
	// 4. Config file
	if rc.CLI == "" {
		cfg := GetShellConfig("")
		if v, ok := cfg[cliKey]; ok && v != "" {
			rc.CLI = v
			rc.CLISource = "config file"
		}
	}
	// 5. Built-in default
	if rc.CLI == "" {
		rc.CLI = roleDefaultCLI(role)
		rc.CLISource = "default"
	}

	// --- Model resolution ---
	modelKey := RoleModelEnvVar(role)

	// 1. Runtime override (session-scoped)
	if session != "" {
		if overrides, err := ReadRuntimeOverrides(session, role); err == nil && overrides != nil {
			if v, ok := overrides[modelKey]; ok && v != "" {
				rc.Model = v
				rc.ModelSrc = "runtime override"
			}
		}
	}
	// 2–4. MUXCODE_{ROLE}_MODEL, then the provider's key, each from env or config file
	if rc.Model == "" {
		rc.Model, rc.ModelSrc = resolveModelKeys(GetShellConfig(""), modelKey, providerModelEnvVar(rc.CLI, role))
	}
	// 5. Provider-specific default
	if rc.Model == "" {
		switch rc.CLI {
		case "opencode":
			if m := RoleOpenCodeModelDefault(role); m != "" {
				rc.Model = m
				rc.ModelSrc = "default"
			}
		case "codex":
			rc.Model = RoleCodexModelDefault(role)
			rc.ModelSrc = "default"
		case "agy":
			rc.ModelSrc = "agy account default"
		case "gemini":
			rc.Model = GeminiDefaultModel
			rc.ModelSrc = "default"
		default:
			rc.Model = RoleClaudeModelDefault(role)
			rc.ModelSrc = "default"
		}
	}

	return rc
}

// resolveModelKeys returns the first key's value and its source, a key
// resolving from the environment and then from the config file before the
// next key is tried. That is the launch's order: LoadShellConfig exports the
// file before the provider resolver reads the keys in turn, so a per-role
// model in the file beats a provider-wide one in the environment.
func resolveModelKeys(file map[string]string, keys ...string) (model, source string) {
	for _, key := range keys {
		if key == "" {
			continue
		}
		if v := os.Getenv(key); v != "" {
			return v, "env: " + key
		}
		if v := file[key]; v != "" {
			return v, "config file"
		}
	}
	return "", ""
}

// providerModelEnvVar names the provider-specific model variable a launch of
// cli reads after MUXCODE_{ROLE}_MODEL, or "" for OpenCode, which reads only
// the generic key. A config file reaches a launch through LoadShellConfig, so
// EffectiveConfig consults the same key there.
func providerModelEnvVar(cli, role string) string {
	switch cli {
	case "opencode":
		return ""
	case "codex":
		return RoleCodexModelEnvVar(role)
	case "agy":
		return "MUXCODE_AGY_MODEL"
	case "gemini":
		return "MUXCODE_GEMINI_MODEL"
	default:
		return RoleClaudeModelEnvVar(role)
	}
}

// RoleModelEnvVar returns the generic model env var key for a role.
// This is used by all providers as a common override mechanism.
func RoleModelEnvVar(role string) string {
	return "MUXCODE_" + strings.ToUpper(strings.ReplaceAll(role, "-", "_")) + "_MODEL"
}

// resolveClaudeModel resolves the Claude model for a role.
// Resolution: generic per-role env → Claude-specific per-role env → global Claude env → role default.
func resolveClaudeModel(role string) string {
	// Generic per-role env var (MUXCODE_{ROLE}_MODEL) - shared across providers
	if v := os.Getenv(RoleModelEnvVar(role)); v != "" {
		return v
	}

	// Per-role env var (MUXCODE_{ROLE}_CLAUDE_MODEL)
	envVar := RoleClaudeModelEnvVar(role)
	if v := os.Getenv(envVar); v != "" {
		return v
	}

	// Global env override
	if v := os.Getenv("MUXCODE_CLAUDE_MODEL"); v != "" {
		return v
	}

	// Role default
	return RoleClaudeModelDefault(role)
}

// resolveInstallDir determines the install directory for muxcode defaults.
// Checks MUXCODE_INSTALL_DIR env, then derives from binary location.
func resolveInstallDir() string {
	if v := os.Getenv("MUXCODE_INSTALL_DIR"); v != "" {
		return v
	}

	// Derive from binary location: ~/.local/bin/muxcode → ~/.config/muxcode
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	binDir := filepath.Dir(exe)
	// If binary is in ~/.local/bin, config is in ~/.config/muxcode
	// Check both: parent is ".local" AND leaf is "bin" (i.e. ~/.local/bin/)
	if filepath.Base(filepath.Dir(binDir)) == ".local" && filepath.Base(binDir) == "bin" {
		home, _ := os.UserHomeDir()
		if home != "" {
			return filepath.Join(home, ".config", "muxcode")
		}
	}
	return ""
}

// lookPath is a testable wrapper around exec.LookPath.
var lookPath = exec.LookPath

// PreLaunchSetup performs pre-launch actions: startup inbox message, lifecycle log.
// Uses SendNoCC to avoid notifying before the agent process exists.
// cli is the resolved CLI binary name (e.g. "claude", "muxcode-llm-harness").
//
// Every role, on every reason, gets a context-restoration startup message:
// an agent launching into an empty inbox sits idle and never restores prior
// state. Its type MUST be "request" — the daemon's wake-up paths gate on
// HasActionableMessages(), which ignores event and response rows, so an
// event-type startup cannot be recovered when the one-shot launch-time
// send-keys wake is dropped (Claude Code's TUI can ignore keystrokes during
// its post-prompt init phase).
//
// A local-model role (LocalProvider — the LLM harness or `muxcode agent`)
// gets the closed-form localStartupRestorePayload instead: one command, one
// deliverable and the point at which the task is done. A small model given
// the open-ended wording kept calling tools until its turn budget was spent
// and never answered (MUX-110); a large model infers the stopping point, so
// every other provider keeps startupRestorePayload. Both open with
// "Session started —", the words the agent definitions key on.
//
// The auto agent's task-oriented startup replaces that message only when
// reason is user-initiated and MUXCODE_AUTO_STARTUP_TASK is not 0. A restart,
// reload, mode cycle, resume or unset reason restores context and asks for no
// work: on 2026-09-02 each restore of a session launched a spec-to-pr run
// nobody requested (MUX-141).
//
// A startup still pending from an earlier launch is retired first, unreceipted:
// each launch's startup supersedes the last, and a user launch's unread Jira
// task left behind by a quick restart would otherwise still reach the agent,
// seeding the very work the restart withholds.
func PreLaunchSetup(role, session, cli string, reason LaunchReason) {
	retirePendingStartups(session, role)

	m := Message{
		ID:      NewMsgID(role),
		TS:      time.Now().Unix(),
		From:    role,
		To:      role,
		Type:    "request",
		Action:  "startup",
		Payload: startupRestorePayload,

		LaunchReason: string(reason),
	}
	if _, local := ResolveProvider(role).(*LocalProvider); local {
		m.Payload = localStartupRestorePayload
	}
	if role == "auto" && reason.UserInitiated() && autoStartupTaskEnabled() {
		m.From = "edit"
		m.Payload = autoStartupTaskPayload
	}
	_ = SendNoCC(session, m)
	logAgentLaunch(session, role, cli, reason, "")
}

// logAgentLaunch writes the `launch` lifecycle row; worker, when set, names
// the spawn identity a worker launched role's definition under.
func logAgentLaunch(session, role, cli string, reason LaunchReason, worker string) {
	if session == "" {
		return
	}
	if cli == "" {
		cli = "claude"
	}
	detail := fmt.Sprintf("role=%s cli=%s reason=%s", role, cli, reason.logName())
	if worker != "" {
		detail += " as=" + worker
	}
	LogLifecycle(session, "info", "agent", "launch", detail)
}

// retirePendingStartups removes every unread request:startup from role's inbox
// without writing a receipt, and logs a `startup-retired` row naming how many.
func retirePendingStartups(session, role string) {
	retired, err := receiveMatching(session, role, "", func(m Message) bool {
		return m.Type == "request" && m.Action == "startup"
	})
	if err != nil || len(retired) == 0 || session == "" {
		return
	}
	LogLifecycle(session, "info", "agent", "startup-retired",
		fmt.Sprintf("role=%s retired=%d superseded by a new launch", role, len(retired)))
}

// refuseWithoutDefinition is the launcher half of MUX-136's refuse-to-come-up
// decision: a Claude Code role whose definition cannot be applied — resolved at
// no tier, unreadable, or declaring a key the --agents forwarder cannot carry
// (AgentJSONErr) — is launched neither on the inline fallback prompt nor on a
// reduced JSON. Either is a privileged name with fewer restrictions than its
// file grants, the downgrade the spec exists to prevent. The refusal is loud
// (lifecycle `launch-refused`, `agent-definitionless` event to edit naming the
// cause) and leaves the pane at a shell prompt, which the daemon's health sweep
// reports as agent-down. Roles with no mapped definition file (cfg.Agent == "")
// keep the fallback prompt — nothing was promised for them.
func refuseWithoutDefinition(session string, cfg *LaunchConfig) error {
	if cfg.Provider == nil || !IsClaudeTUI(cfg.Provider) || cfg.Agent == "" || cfg.AgentJSON != "" {
		return nil
	}
	detail := fmt.Sprintf("%s: definition %q resolved at no tier (.claude/agents/, ~/.config/muxcode/agents/, install dir) — refusing to launch without it",
		cfg.Role, cfg.Agent)
	remedy := "Restore the definition (make install)"
	if cfg.AgentFile != "" {
		detail = fmt.Sprintf("%s: definition %s cannot be applied (%v) — refusing to launch with a reduced definition",
			cfg.Role, cfg.AgentFile, cfg.AgentJSONErr)
		remedy = "Fix the definition file"
	}
	if session != "" {
		LogLifecycle(session, "error", "launch", "launch-refused", detail)
		m := NewMessage(NormalizeBusRole(cfg.Role), "edit", "event", "agent-definitionless",
			detail+". "+remedy+" and relaunch: muxcode agent launch "+cfg.Role, "")
		_ = SendNoCC(session, m)
	}
	return errors.New(detail)
}

// writeLaunchAgentConfig writes the provider's agent config before launch. A
// failure is a warning, except on a role whose conversation is scrubbed
// (MUX-203): there the config carries the scrub — OpenCode's plugin, Codex's
// hooks.json — so the agent is refused rather than launched reading raw tool
// output. An ErrAgentConfigRefused failure — a user's file in the way — always
// refuses, naming the file (MUX-017 M1), as does any failure on agy or gemini:
// their config carries the hook guard, and agy runs a tool unguarded when its
// hook is missing.
func writeLaunchAgentConfig(session string, cfg *LaunchConfig, role string) error {
	if cfg.Provider == nil {
		return nil
	}
	err := cfg.Provider.WriteAgentConfig(role)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrAgentConfigRefused) || configCarriesGuard(cfg.Provider) {
		detail := fmt.Sprintf("%s: launch refused, %s agent config not written: %v", role, cfg.Provider.Name(), err)
		if session != "" {
			LogLifecycle(session, "error", "launch", "launch-refused", detail)
			_ = SendNoCC(session, NewMessage(NormalizeBusRole(role), "edit", "event", "agent-config-refused",
				detail+". Fix the cause, then relaunch: muxcode agent launch "+role, ""))
		}
		return errors.New(detail)
	}
	if !ConversationScrubRole(session, role) {
		fmt.Fprintf(os.Stderr, "Warning: WriteAgentConfig(%s): %v\n", role, err)
		return nil
	}
	detail := fmt.Sprintf("%s: agent config could not be written (%v) — refusing to launch a PII-sensitive role without its conversation scrub",
		role, err)
	if session != "" {
		LogLifecycle(session, "error", "launch", "launch-refused", detail)
		m := NewMessage(NormalizeBusRole(role), "edit", "event", "agent-scrub-unavailable",
			detail+". Fix the cause and relaunch: muxcode agent launch "+role, "")
		_ = SendNoCC(session, m)
	}
	return errors.New(detail)
}

// configCarriesGuard reports whether the provider's hook guard is installed by
// its WriteAgentConfig, so a launch without that config would run unguarded.
func configCarriesGuard(p Provider) bool {
	switch p.(type) {
	case *AntigravityProvider, *GeminiProvider:
		return true
	}
	return false
}

// applyResume sets cfg.ResumeSessionID for a Claude Code launch. Any other
// provider has no resume road, so the id is dropped with a `resume-ignored`
// lifecycle row rather than handed to a CLI that would misread it.
func applyResume(session string, cfg *LaunchConfig, sessionID string) {
	if sessionID == "" {
		return
	}
	if IsClaudeTUI(cfg.Provider) {
		cfg.ResumeSessionID = sessionID
		return
	}
	if session != "" {
		LogLifecycle(session, "warn", "launch", "resume-ignored",
			fmt.Sprintf("%s: provider %s cannot resume session %s — launching fresh", cfg.Role, cfg.CLI, sessionID))
	}
}

// findLaunchResumeID resolves a bare `agent launch --resume` for a Claude Code
// launch: the banner in the launching pane, then — only in a spawn worktree
// the raw AGENT_ROLE owns — the cwd's transcript for the role's agent
// (FindResumeID). Every outcome writes a lifecycle row —
// `resume-found` naming id and source, or `resume-fresh` naming why — so a
// fresh start is never silent. Other providers launch fresh, as applyResume
// would launch them.
func findLaunchResumeID(session string, cfg *LaunchConfig) string {
	if !IsClaudeTUI(cfg.Provider) {
		if session != "" {
			LogLifecycle(session, "warn", "launch", "resume-ignored",
				fmt.Sprintf("%s: provider %s cannot resume — launching fresh", cfg.Role, cfg.CLI))
		}
		return ""
	}
	cwd, _ := os.Getwd()
	id, source, reason, ok := FindResumeID(os.Getenv("TMUX_PANE"), session, os.Getenv("AGENT_ROLE"), cwd, cfg.AgentName)
	if session != "" {
		if ok {
			LogLifecycle(session, "info", "launch", "resume-found", fmt.Sprintf("%s: id=%s source=%s", cfg.Role, id, source))
		} else {
			LogLifecycle(session, "info", "launch", "resume-fresh", cfg.Role+": "+reason+" — launching fresh")
		}
	}
	return id
}

// ActivateVenv sets PATH and VIRTUAL_ENV environment variables to activate
// a Python venv. This is equivalent to `source <venv>/bin/activate`.
// Returns an error if the venv directory path cannot be resolved.
func ActivateVenv(venvDir string) error {
	absVenv, err := filepath.Abs(venvDir)
	if err != nil {
		return fmt.Errorf("resolve venv path %q: %w", venvDir, err)
	}
	binDir := filepath.Join(absVenv, "bin")
	os.Setenv("VIRTUAL_ENV", absVenv)
	// Prepend venv bin to PATH
	os.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Remove PYTHONHOME if set (matches activate script behavior)
	os.Unsetenv("PYTHONHOME")
	return nil
}

// ResolveExecPath finds the absolute path for a binary name.
func ResolveExecPath(binary string) (string, error) {
	if filepath.IsAbs(binary) {
		return binary, nil
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

// execSyscall is a testable wrapper around syscall.Exec.
// Tests replace this to capture the exec call without replacing the process.
var execSyscall = syscall.Exec

// RunAgentLaunch performs the complete agent launch sequence:
// load config, resolve provider/CLI/model/tools, pre-launch setup,
// activate venv, set AGENT_ROLE, clear terminal, and exec into the CLI.
// On success, syscall.Exec replaces the process — this function does not return.
// This is the Go-native agent launcher. It carries no launch reason, which
// PreLaunchSetup treats as a restart.
func RunAgentLaunch(role string) error {
	return RunAgentLaunchResume(role, "", "")
}

// RunAgentLaunchResume is RunAgentLaunch resuming Claude Code session
// sessionID ("" launches fresh), launched for reason. The id must be a whole
// session UUID, or the launch is refused before anything runs; ResumeAuto
// resolves one with findLaunchResumeID. Providers other
// than Claude Code cannot resume: the id is dropped with a `resume-ignored`
// lifecycle row and the agent launches fresh with its normal flags (MUX-126).
//
// A spawn worker launches role's definition under its own bus identity
// (AGENT_ROLE=spawn-…, set by spawnLaunchCommand), so the launch steps keyed on
// role — the startup request and retiring pending ones, clearing in-flight
// tasks, the agent-defs and sandbox stamps — belong to role's own agent and are
// skipped; only the launch row is written, naming the worker. Before, every
// edit-based graph worker sent the live edit agent a stray startup request,
// cleared the edit tasks it had read and not yet answered, and restamped edit
// with the installed state, which can hide a reload edit still needs.
func RunAgentLaunchResume(role, sessionID string, reason LaunchReason) error {
	if sessionID != "" && sessionID != ResumeAuto && !ValidResumeSessionID(sessionID) {
		return fmt.Errorf("invalid resume session id %q: want a Claude Code session UUID", sessionID)
	}

	// Load shell-sourceable config (same resolution as LoadShellConfig)
	LoadShellConfig("")

	// Resolve all launch configuration
	cfg := ResolveLaunchConfig(role)

	session := BusSession()
	sessionID = HaltedResume(session, role, sessionID)
	if sessionID == ResumeAuto {
		sessionID = findLaunchResumeID(session, cfg)
	}
	applyResume(session, cfg, sessionID)
	if err := refuseWithoutDefinition(session, cfg); err != nil {
		return err
	}
	if err := refuseTamperedCodexHooks(session, cfg); err != nil {
		return err
	}

	if err := writeLaunchAgentConfig(session, cfg, role); err != nil {
		return err
	}

	binary, launchArgs := cfg.BuildExecArgs()
	if worker := os.Getenv("AGENT_ROLE"); IsSpawnRole(worker) {
		logAgentLaunch(session, role, binary, reason, worker)
	} else {
		PreLaunchSetup(role, session, binary, reason)

		// Consumed tasks a prior instance left in flight — see ClearInFlightTasksForRole.
		if n := ClearInFlightTasksForRole(session, role, fmt.Sprintf("%s relaunched (reason=%s)", role, reason.logName())); n > 0 {
			LogLifecycle(session, "info", "launch", "cleared-inflight-tasks",
				fmt.Sprintf("%s: %d stale in-flight task(s) cleared on launch", role, n))
		}

		// Before exec: the agent-defs watchdog compares these stamps with the installed state.
		StampAgentDefHash(session, role)
		StampLaunchSandbox(session, role)
	}

	// Activate Python venv if found
	if cfg.VenvDir != "" {
		if err := ActivateVenv(cfg.VenvDir); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: venv activation: %v\n", err)
		}
	}

	// Export AGENT_ROLE so child processes (e.g. `muxcode send`) can identify
	// the sender. Respect pre-set values (spawn agents set AGENT_ROLE to
	// their spawn-specific identity before calling RunAgentLaunch).
	if os.Getenv("AGENT_ROLE") == "" {
		os.Setenv("AGENT_ROLE", NormalizeBusRole(role))
	}
	// Always overwritten: a pane shell older than MUX-208 carries none, or a stale one.
	os.Setenv(BusDirEnv, BusDir(session))
	for _, kv := range cfg.Env {
		os.Setenv(kv[0], kv[1])
	}

	// Clear terminal for clean agent startup
	fmt.Print("\033[2J\033[H")

	// Resolve binary to absolute path for exec
	binPath, err := ResolveExecPath(binary)
	if err != nil {
		return fmt.Errorf("cannot find %s: %w", binary, err)
	}
	if err := refuseUnexecutableCLI(session, role, binary, binPath); err != nil {
		return err
	}

	// Build argv for exec (argv[0] must be the binary name)
	argv := append([]string{binary}, launchArgs...)

	if !IsSpawnRole(os.Getenv("AGENT_ROLE")) {
		if err := WriteLaunchRecord(session, role, LaunchRecord{PID: os.Getpid(), ResumeID: cfg.ResumeSessionID}); err != nil {
			LogLifecycle(session, "warn", "launch", "launch-record-unwritten",
				fmt.Sprintf("%s: a kill without an exit banner will relaunch fresh: %v", role, err))
		}
	}

	// Replace this process with the agent CLI
	if err := execSyscall(binPath, argv, os.Environ()); err != nil {
		return fmt.Errorf("exec %s: %w", binary, err)
	}

	return nil // unreachable after successful exec
}
