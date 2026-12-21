package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// MuxcodeConfig holds tool profiles, event chains, auto-CC, and send policy config.
type MuxcodeConfig struct {
	SharedTools  map[string][]string    `json:"shared_tools"`
	ToolProfiles map[string]ToolProfile `json:"tool_profiles"`
	EventChains  map[string]EventChain  `json:"event_chains"`
	AutoCC       []string               `json:"auto_cc"`
	SendPolicy   map[string]SendPolicy  `json:"send_policy,omitempty"`
}

// SendPolicy defines send restrictions for a role.
type SendPolicy struct {
	Deny []string `json:"deny"`
}

// ToolProfile defines allowed tools for a role.
//
// DenyTools patterns are emitted as deny rules for non-hook providers
// (OpenCode); on Claude Code enforcement runs through the PreToolUse
// guard instead, so the list exists to survive a provider switch. A deny
// is not redundant with the allowlist when an Include group grants a
// broader pattern (the "bus" group's Bash(muxcode *) covers every
// atlassian subcommand). Trailing space in a pattern is load-bearing:
// "comment *" must not match "comments".
type ToolProfile struct {
	Include     []string `json:"include,omitempty"`
	Tools       []string `json:"tools,omitempty"`
	DenyTools   []string `json:"deny_tools,omitempty"`
	CdPrefix    bool     `json:"cd_prefix,omitempty"`
	BashTimeout int      `json:"bash_timeout,omitempty"` // seconds, 0 = default (60s)
}

// EventChain defines actions triggered by command outcomes.
type EventChain struct {
	OnSuccess       ChainActions `json:"on_success,omitempty"`
	OnFailure       ChainActions `json:"on_failure,omitempty"`
	OnUnknown       ChainActions `json:"on_unknown,omitempty"`
	NotifyAnalyst   bool         `json:"notify_analyst"`
	NotifyAnalystOn []string     `json:"notify_analyst_on,omitempty"`
	NotifyPlanOn    []string     `json:"notify_plan_on,omitempty"`
}

// ChainActions wraps []ChainAction with custom JSON marshal/unmarshal
// to support both single-object and array forms in config.
type ChainActions []ChainAction

func (ca *ChainActions) UnmarshalJSON(data []byte) error {
	// Try array first
	var arr []ChainAction
	if err := json.Unmarshal(data, &arr); err == nil {
		*ca = arr
		return nil
	}
	// Fall back to single object
	var single ChainAction
	if err := json.Unmarshal(data, &single); err != nil {
		return err
	}
	*ca = ChainActions{single}
	return nil
}

func (ca ChainActions) MarshalJSON() ([]byte, error) {
	// Preserve single-object format when only one action (config readability)
	if len(ca) == 1 {
		return json.Marshal(ca[0])
	}
	return json.Marshal([]ChainAction(ca))
}

// ChainAction is a single action in an event chain.
type ChainAction struct {
	SendTo     string         `json:"send_to"`
	Action     string         `json:"action"`
	Message    string         `json:"message"`
	Type       string         `json:"type"`
	Conditions map[string]any `json:"conditions,omitempty"`
}

// configSingleton is the lazy-loaded config (single-goroutine safe).
var configSingleton *MuxcodeConfig

// Config returns the lazy-loaded config singleton.
func Config() *MuxcodeConfig {
	if configSingleton == nil {
		cfg, err := LoadConfig()
		if err != nil {
			cfg = DefaultConfig()
		}
		configSingleton = cfg
	}
	return configSingleton
}

// SetConfig overrides the config singleton (for tests).
func SetConfig(cfg *MuxcodeConfig) {
	configSingleton = cfg
	autoCCCache = nil
}

// LoadConfig resolves config from project > user > defaults.
func LoadConfig() (*MuxcodeConfig, error) {
	paths := []string{
		filepath.Join(".muxcode", "muxcode.json"),
		filepath.Join(configDir(), "muxcode.json"),
	}

	var loaded *MuxcodeConfig
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue // file doesn't exist — expected
		}
		var cfg MuxcodeConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to parse %s: %v\n", p, err)
			continue
		}
		if loaded == nil {
			loaded = &cfg
		} else {
			// Earlier files take priority — merge loaded (project) over cfg (user)
			loaded = mergeConfigs(&cfg, loaded)
		}
	}

	if loaded == nil {
		return DefaultConfig(), nil
	}

	// Merge over defaults so missing roles still work
	result := mergeConfigs(DefaultConfig(), loaded)

	// Validate conditions — emit warnings for unknown types
	for _, w := range ValidateConfig(result) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}

	return result, nil
}

// configDir returns the user config directory.
func configDir() string {
	if v := os.Getenv("MUXCODE_CONFIG_DIR"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "muxcode")
}

// mergeConfigs overlays the override config on top of the base config.
// Override values replace base values at the role/key level.
func mergeConfigs(base, override *MuxcodeConfig) *MuxcodeConfig {
	result := &MuxcodeConfig{
		SharedTools:  make(map[string][]string),
		ToolProfiles: make(map[string]ToolProfile),
		EventChains:  make(map[string]EventChain),
		SendPolicy:   make(map[string]SendPolicy),
	}

	// Copy base shared tools
	for k, v := range base.SharedTools {
		result.SharedTools[k] = v
	}
	// Override shared tools
	for k, v := range override.SharedTools {
		result.SharedTools[k] = v
	}

	// Copy base tool profiles
	for k, v := range base.ToolProfiles {
		result.ToolProfiles[k] = v
	}
	// Merge override tool profiles field-by-field so partial overrides
	// don't drop fields like BashTimeout that only exist in defaults.
	for k, ov := range override.ToolProfiles {
		base, exists := result.ToolProfiles[k]
		if !exists {
			result.ToolProfiles[k] = ov
			continue
		}
		if len(ov.Include) > 0 {
			base.Include = ov.Include
		}
		if len(ov.Tools) > 0 {
			base.Tools = ov.Tools
		}
		if len(ov.DenyTools) > 0 {
			base.DenyTools = ov.DenyTools
		}
		// Always copy CdPrefix — false is a valid override value
		base.CdPrefix = ov.CdPrefix
		if ov.BashTimeout > 0 {
			base.BashTimeout = ov.BashTimeout
		}
		result.ToolProfiles[k] = base
	}

	// Copy base event chains
	for k, v := range base.EventChains {
		result.EventChains[k] = v
	}
	// Override event chains (entire chain replaced per event type)
	for k, v := range override.EventChains {
		result.EventChains[k] = v
	}

	// Auto-CC: override replaces entirely if present
	if len(override.AutoCC) > 0 {
		result.AutoCC = override.AutoCC
	} else {
		result.AutoCC = base.AutoCC
	}

	// Copy base send policies
	for k, v := range base.SendPolicy {
		result.SendPolicy[k] = v
	}
	// Override send policies (entire policy replaced per role)
	for k, v := range override.SendPolicy {
		result.SendPolicy[k] = v
	}

	return result
}

// resolveRoleAlias normalizes legacy profile key aliases to canonical role names.
// Canonical names match tmux window names: commit, analyze, run.
// Legacy aliases (git, analyst, runner) are accepted for backward compatibility.
func resolveRoleAlias(role string) string {
	switch role {
	case "git":
		return "commit"
	case "analyst":
		return "analyze"
	case "runner":
		return "run"
	case "planner":
		return "plan"
	case "agent":
		return "auto"
	default:
		return role
	}
}

// ResolveTools expands a role's tool profile into a flat tool list.
func ResolveTools(role string) []string {
	cfg := Config()
	profile, ok := cfg.ToolProfiles[resolveRoleAlias(role)]
	if !ok {
		return nil
	}
	return resolveProfile(cfg, profile)
}

// RoleCdPrefix reports whether a role's profile admits a leading `cd <dir> &&`
// before its Bash commands.
func RoleCdPrefix(role string) bool {
	profile, ok := Config().ToolProfiles[resolveRoleAlias(role)]
	return ok && profile.CdPrefix
}

// RoleBashTimeout returns the bash timeout in seconds for a role.
// Returns 0 if the role has no custom timeout (caller should use default).
func RoleBashTimeout(role string) int {
	cfg := Config()
	profile, ok := cfg.ToolProfiles[resolveRoleAlias(role)]
	if !ok {
		return 0
	}
	return profile.BashTimeout
}

// resolveProfile expands includes, tools, and cd-prefix variants.
func resolveProfile(cfg *MuxcodeConfig, profile ToolProfile) []string {
	seen := make(map[string]bool)
	var tools []string

	add := func(t string) {
		if !seen[t] {
			seen[t] = true
			tools = append(tools, t)
		}
	}

	// Expand included shared tool groups
	for _, groupName := range profile.Include {
		if group, ok := cfg.SharedTools[groupName]; ok {
			for _, t := range group {
				add(t)
			}
		}
	}

	// Add direct tools
	for _, t := range profile.Tools {
		add(t)
		if profile.CdPrefix {
			if cd := expandCdPrefix(t); cd != "" {
				add(cd)
			}
		}
	}

	return tools
}

// expandCdPrefix generates a "Bash(cd * && ...)" variant of a Bash tool pattern.
// Returns "" for non-Bash tools, already-prefixed tools, and malformed patterns.
func expandCdPrefix(tool string) string {
	if !strings.HasPrefix(tool, "Bash(") || !strings.HasSuffix(tool, ")") {
		return ""
	}
	// Extract inner command: "Bash(git *)" -> "git *"
	inner := tool[5 : len(tool)-1]
	if strings.HasPrefix(inner, "cd ") {
		return "" // already has cd prefix
	}
	return "Bash(cd * && " + inner + ")"
}

// ResolveChain looks up the chain action for an event type and outcome.
// When the outcome has multiple actions (array), they are evaluated in order —
// first action whose conditions all pass is returned (first-match wins).
// An action with no conditions acts as an unconditional fallback.
// When ctx is nil, conditions are skipped (backward compatible) and the first
// action is returned.
func ResolveChain(eventType, outcome string, ctx *ChainContext) *ChainAction {
	cfg := Config()
	chain, ok := cfg.EventChains[eventType]
	if !ok {
		return nil
	}
	actions := resolveActions(chain, outcome)
	if len(actions) == 0 {
		return nil
	}
	for i := range actions {
		a := &actions[i]
		if ctx != nil && len(a.Conditions) > 0 {
			passed, _ := EvaluateConditions(a.Conditions, ctx)
			if !passed {
				continue
			}
		}
		return a
	}
	return nil
}

// resolveActions returns the action list for an outcome.
func resolveActions(chain EventChain, outcome string) ChainActions {
	switch outcome {
	case "success":
		return chain.OnSuccess
	case "failure":
		return chain.OnFailure
	case "unknown":
		return chain.OnUnknown
	}
	return nil
}

// ResolveChainVerbose is like ResolveChain but returns condition evaluation details.
// Used by the CLI --verbose flag. Returns all condition results across all actions
// evaluated (not just the matching one).
func ResolveChainVerbose(eventType, outcome string, ctx *ChainContext) (*ChainAction, []ConditionResult) {
	cfg := Config()
	chain, ok := cfg.EventChains[eventType]
	if !ok {
		return nil, nil
	}
	actions := resolveActions(chain, outcome)
	if len(actions) == 0 {
		return nil, nil
	}
	var allResults []ConditionResult
	for i := range actions {
		a := &actions[i]
		if ctx != nil && len(a.Conditions) > 0 {
			passed, results := EvaluateConditions(a.Conditions, ctx)
			allResults = append(allResults, results...)
			if !passed {
				continue
			}
			return a, allResults
		}
		// Unconditional action — matches immediately
		return a, allResults
	}
	return nil, allResults
}

// ChainNotifyAnalyst returns whether the chain should notify the analyst.
// Deprecated: Use ChainShouldNotifyAnalyst for outcome-conditional checks.
func ChainNotifyAnalyst(eventType string) bool {
	cfg := Config()
	chain, ok := cfg.EventChains[eventType]
	if !ok {
		return false
	}
	return chain.NotifyAnalyst
}

// ChainShouldNotifyAnalyst returns whether the chain should notify the analyst
// for the given outcome. If NotifyAnalystOn is set, the outcome must match an
// entry (or "*" wildcard). If NotifyAnalystOn is empty, falls back to the
// boolean NotifyAnalyst field for backward compatibility.
func ChainShouldNotifyAnalyst(eventType, outcome string) bool {
	cfg := Config()
	chain, ok := cfg.EventChains[eventType]
	if !ok {
		return false
	}

	// New field takes precedence
	if len(chain.NotifyAnalystOn) > 0 {
		for _, o := range chain.NotifyAnalystOn {
			if o == "*" || o == outcome {
				return true
			}
		}
		return false
	}

	// Legacy fallback
	return chain.NotifyAnalyst
}

// ChainShouldNotifyPlan returns whether the chain should notify the plan agent
// for the given outcome. The plan agent is notified to verify implementation
// progress against the active requirements spec. Only fires when NotifyPlanOn
// is set and the outcome matches an entry (or "*" wildcard).
func ChainShouldNotifyPlan(eventType, outcome string) bool {
	cfg := Config()
	chain, ok := cfg.EventChains[eventType]
	if !ok {
		return false
	}
	for _, o := range chain.NotifyPlanOn {
		if o == "*" || o == outcome {
			return true
		}
	}
	return false
}

// ExpandMessage substitutes ${exit_code} and ${command} in a chain message;
// see ExpandMessageWithContext.
func ExpandMessage(template, exitCode, command string) string {
	return ExpandMessageWithContext(template, exitCode, command, nil)
}

// chainCommandMaxLen is the most bytes of a command a chain message carries.
// With the longest default template it keeps a message under the 500-byte
// delegation-hygiene limit validatePayload checks.
const chainCommandMaxLen = 200

// boundCommand renders a command for a chain message on one line: its lines
// trimmed and joined by " ⏎ ", then cut at a rune boundary within
// chainCommandMaxLen bytes with a "… [truncated N bytes]" marker. A
// single-line command within the limit is returned unchanged. A raw
// multi-line body misses the `Bash(muxcode *)` glob and prompts instead of
// delivering; on 2026-09-10 the watch chain sent edit four-line shell blocks
// as its message (MUX-177).
func boundCommand(command string) string {
	if strings.ContainsAny(command, "\r\n") {
		var lines []string
		for _, l := range strings.FieldsFunc(command, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, l)
			}
		}
		command = strings.Join(lines, " ⏎ ")
	}
	if len(command) <= chainCommandMaxLen {
		return command
	}
	cut := chainCommandMaxLen
	for cut > 0 && !utf8.RuneStart(command[cut]) {
		cut--
	}
	return fmt.Sprintf("%s… [truncated %d bytes]", command[:cut], len(command)-cut)
}

// ExpandMessageWithContext substitutes a chain message's variables:
// ${exit_code} and ${command} (through boundCommand) always, and with a ctx
// ${branch}, ${changed_files} and ${serve_url} (the first running dev
// server), git and serve state read only when the template names them.
//
// Every token is replaced in one pass over the template, and a substituted
// value is never rescanned: a command holding a literal ${changed_files}
// would otherwise expand after boundCommand had bounded it (MUX-177 review).
// With no ctx, the context tokens stay literal.
func ExpandMessageWithContext(template, exitCode, command string, ctx *ChainContext) string {
	pairs := []string{"${exit_code}", exitCode, "${command}", boundCommand(command)}
	if ctx != nil {
		if strings.Contains(template, "${branch}") || strings.Contains(template, "${changed_files}") {
			ctx.PopulateGitInfo()
		}
		pairs = append(pairs, "${branch}", ctx.Branch, "${changed_files}", formatChangedFiles(ctx.ChangedFiles))
		if strings.Contains(template, "${serve_url}") {
			pairs = append(pairs, "${serve_url}", resolveServeURL(ctx.Session))
		}
	}
	return strings.NewReplacer(pairs...).Replace(template)
}

// resolveServeURL returns the URL of the first running dev server, or "(unknown)" if none.
func resolveServeURL(session string) string {
	state := ReadServeState(session)
	if state == nil {
		return "(unknown)"
	}
	running := state.RunningServers()
	if len(running) == 0 {
		return "(unknown)"
	}
	return running[0].URL
}

// formatChangedFiles returns a comma-separated list of files, truncated to 10.
func formatChangedFiles(files []string) string {
	if len(files) == 0 {
		return ""
	}
	max := 10
	if len(files) <= max {
		return strings.Join(files, ", ")
	}
	return strings.Join(files[:max], ", ") + fmt.Sprintf(", ... (%d more)", len(files)-max)
}

// autoCCCache is the cached auto-CC role set.
var autoCCCache map[string]bool

// CheckSendPolicy returns an error message if the send is denied by policy,
// or "" if the send is allowed. Send policies only apply to hook-supporting
// providers (Claude Code) where chains fire automatically. Non-hook providers
// (OpenCode, local LLM) must send chain messages manually, so the policy
// is skipped for them.
func CheckSendPolicy(from, to string) string {
	cfg := Config()
	if cfg.SendPolicy == nil {
		return ""
	}

	// Skip policy enforcement for non-hook providers — they need to
	// manually chain (build→test, test→review) since hooks don't fire.
	provider := ResolveProvider(from)
	if !provider.SupportsHooks() {
		return ""
	}

	policy, ok := cfg.SendPolicy[from]
	if !ok {
		return ""
	}
	for _, denied := range policy.Deny {
		if denied == to {
			return fmt.Sprintf("send policy denies %s → %s (hook-driven chain handles this)", from, to)
		}
	}
	return ""
}

// GetAutoCC returns the set of roles whose messages are auto-CC'd to edit.
func GetAutoCC() map[string]bool {
	if autoCCCache != nil {
		return autoCCCache
	}
	cfg := Config()
	m := make(map[string]bool, len(cfg.AutoCC))
	for _, role := range cfg.AutoCC {
		m[role] = true
	}
	autoCCCache = m
	return m
}

// runWatchActions builds the run chain's OnSuccess allowlist: one watch
// action per command shape, evaluated first-match-wins. globMatch is
// full-string, so every pattern must anchor the invocation to the first
// token (interpreter prefix or script path) — a bare "*.sh *" also matched
// `ls -la x.sh 2>&1`, an incidental read of a script path.
func runWatchActions(patterns ...string) ChainActions {
	actions := make(ChainActions, 0, len(patterns))
	for _, p := range patterns {
		actions = append(actions, ChainAction{
			SendTo:  "watch",
			Action:  "watch",
			Message: "Run succeeded (${command}) — tail logs to verify deployed services are healthy and report findings to edit",
			Type:    "request",
			Conditions: map[string]any{
				"command_match":     p,
				"command_not_match": "muxcode *",
			},
		})
	}
	return actions
}

// watchLogShapes are the log-inspection commands whose outcome the watch chain
// reports to edit — the log readers of watch's tool profile. They are matched
// by first_command_match, so a `cd <dir> &&` its CdPrefix profile admits needs
// no shape of its own. An ungated watch chain notified edit on every scratch
// echo, ps or ls watch ran while investigating — four notices in three minutes
// on 2026-09-10, and a `nohup muxcode inbox …` on 2026-09-22 (MUX-177).
var watchLogShapes = []string{
	"tail *", "journalctl *", "zcat *",
	"aws logs *", "aws cloudwatch *", "gcloud logging *", "az monitor *",
	"kubectl logs *", "kubectl get events", "kubectl get events *",
	"docker logs *", "docker-compose logs *", "stern *",
	"log show", "log show *", "log stream", "log stream *",
	"xcrun simctl spawn * log show*", "xcrun simctl spawn * log stream*",
}

// watchLogGrepFiles are the input files that make a grep a log read, matched
// by grep_files_match against grep's file operands only — a glob over the
// whole call read `grep -rn app.log src/` as one (PR #177 review).
var watchLogGrepFiles = []string{"*.log", "*/log/*", "*/logs/*"}

// watchNotifyActions gates one watch-chain notice to edit behind
// watchLogShapes and watchLogGrepFiles, first-match-wins, with the bus-call
// exclusion the run chain carries.
func watchNotifyActions(message string) ChainActions {
	actions := make(ChainActions, 0, len(watchLogShapes)+len(watchLogGrepFiles))
	notify := func(cond, p string) {
		actions = append(actions, ChainAction{
			SendTo:  "edit",
			Action:  "notify",
			Message: message,
			Type:    "event",
			Conditions: map[string]any{
				cond:                p,
				"command_not_match": "muxcode *",
			},
		})
	}
	for _, p := range watchLogShapes {
		notify("first_command_match", p)
	}
	for _, p := range watchLogGrepFiles {
		notify("grep_files_match", p)
	}
	return actions
}

// appleTestRunShapes are the run chain's Swift verification shapes, each also
// behind the `cd <dir> &&` a nested SwiftPM package is run with (MUX-207).
// While the default test patterns classify `swift test`, ChainEvent routes it
// to the test chain and the run chain never sees it; the shapes apply once a
// MUXCODE_TEST_PATTERNS override leaves it unclassified.
//
// xcodebuild has no shape here. xcodebuildAction is not a pattern, so every
// real xcodebuild test action reaches the test chain whatever the overrides;
// the only xcodebuild calls left unclassified for this chain are modes such as
// `xcodebuild test -showBuildSettings`, which run no tests, and a glob admitting
// them requested watch for a run that verified nothing (review, 2026-10-29).
func appleTestRunShapes() []string {
	var shapes []string
	for _, s := range []string{"swift test", "swift test *"} {
		shapes = append(shapes, s, "cd * && "+s)
	}
	return shapes
}

// appleTestRunActions are the run chain's watch actions for appleTestRunShapes,
// each also requiring the call not be a SwiftPM query: `swift test *` admits
// `swift test --list-tests`, and a watch request for a listing verified nothing
// (review, 2026-11-02). The swiftpm_query condition is ClassifyCommand's own
// predicate, so the two cannot drift.
func appleTestRunActions() ChainActions {
	actions := runWatchActions(appleTestRunShapes()...)
	for _, a := range actions {
		a.Conditions["swiftpm_query"] = false
	}
	return actions
}

// Apple and Swift tool groups (MUX-207), one per role that needs the
// toolchain. They are appended to a role's Tools rather than registered as
// SharedTools because only Tools get CdPrefix variants, and a nested SwiftPM
// package is run as `cd packages/Kit && swift build`. Simulator control sits
// with serve, signing and device install with deploy, log reading with watch.
// `security` is narrowed to identity lookup and import: its password verbs
// (`find-generic-password -w`, `dump-keychain`) print keychain secrets.
var (
	appleBuildTools = []string{
		"Bash(swift build*)", "Bash(swift package*)",
		"Bash(xcodebuild*)", "Bash(xcrun xcodebuild*)", "Bash(xcodegen*)",
	}
	appleTestTools = []string{
		"Bash(swift test*)",
		"Bash(xcodebuild*)", "Bash(xcrun xcodebuild*)", "Bash(xcodegen*)",
	}
	appleLogTools = []string{
		"Bash(log stream*)", "Bash(log show*)", "Bash(xcrun simctl list*)",
		"Bash(xcrun simctl spawn * log stream*)", "Bash(xcrun simctl spawn * log show*)",
	}
	appleServeTools = []string{
		"Bash(open *)", "Bash(swift run*)",
		"Bash(xcrun simctl list*)", "Bash(xcrun simctl boot*)", "Bash(xcrun simctl install*)",
		"Bash(xcrun simctl launch*)", "Bash(xcrun simctl terminate*)",
	}
	appleDeployTools = []string{
		"Bash(codesign*)", "Bash(xcrun devicectl*)",
		"Bash(xcrun notarytool*)", "Bash(xcrun stapler*)",
		"Bash(security find-identity*)", "Bash(security find-certificate*)", "Bash(security import*)",
		"Bash(plutil*)", "Bash(iconutil*)",
	}
)

// busDirReadRule grants Read on every bus directory under the resolved base,
// narrowed by suffix, in Claude's //-prefixed absolute-path form.
func busDirReadRule(suffix string) string {
	return "Read(/" + filepath.Join(BusDirBase(), "muxcode-bus-*") + suffix + ")"
}

// DefaultConfig returns compiled-in defaults matching current bash/Go behavior.
//
// A chain message may state only what its trigger establishes: a command's
// exit code, never a finding about what the command saw. The watch chain once
// sent "logs look healthy after deploy" on every exit 0 — it fired verbatim
// while watch had verified nothing on an expired SSO session, and read as the
// agent's own claim (MUX-182 defect 4a). The agent's reply carries findings.
func DefaultConfig() *MuxcodeConfig {
	return &MuxcodeConfig{
		SharedTools: map[string][]string{
			"bus": {
				"Bash(muxcode *)",
				"Bash(./bin/muxcode *)",
				"Bash(cd * && muxcode *)",
				"Bash(printf * | muxcode *)",
				"Bash(echo * | muxcode *)",
				"Bash(printf *)",
			},
			"readonly": {"Read", "Glob", "Grep"},
			"common": {
				"Bash(ls*)", "Bash(cat*)", "Bash(which*)",
				"Bash(command -v*)", "Bash(pwd*)", "Bash(wc*)",
				"Bash(head*)", "Bash(tail*)",
				"Bash(file *)", "Bash(stat *)", "Bash(dirname *)", "Bash(basename *)",
				"Bash(realpath *)", "Bash(date *)", "Bash(sort *)", "Bash(uniq *)",
				"Bash(tr *)", "Bash(cut *)", "Bash(diff *)", "Bash(test *)",
				"Bash([ *)", "Bash(true*)", "Bash(env *)", "Bash(xargs *)",
				"Bash(sed *)", "Bash(awk *)", "Bash(grep *)", "Bash(find *)",
				"Bash(tee *)",
				"Bash(tmux capture-pane *)", "Bash(tmux list-panes *)", "Bash(tmux list-windows *)",
				"Bash(tmux display-message *)", "Bash(tmux show-options *)",
			},
		},
		ToolProfiles: map[string]ToolProfile{
			"plan": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Write", "Edit",
					"Bash(git diff*)", "Bash(git log*)", "Bash(git status*)",
					"Bash(git rev-parse*)",
					"Bash(git branch --show-current*)", "Bash(git branch --list*)",
					"Bash(git branch --all --list*)", "Bash(git branch -a --list*)",
					"Bash(python3*)", "Bash(jq*)",
					"Bash(tree *)",
					"Bash(mv docs/*)",
					// Atlassian: plan OWNS this integration — reads for spec context
					// and writes, because plan is the one role that
					// CheckAtlassianAuthority authorizes (bus/atlassian_authority.go).
					//
					// There is deliberately no write deny here. Plan previously
					// carried one, back when authority sat with edit; leaving it in
					// place would be inert on Claude Code (whose enforcement is the
					// PreToolUse guard) but would emit real bash deny rules on a
					// `muxcode reload plan --cli opencode`, locking plan out of the
					// integration it now owns.
					//
					// The rule that keeps writes user-initiated — relayed from edit,
					// never a side effect of docs work — lives in agents/planner.md.
					// It is a scope discipline, not something a tool profile can
					// express: the profile cannot tell who asked.
					//
					// The enumerated reads below are documentation of intent; the
					// "bus" include group already grants `Bash(muxcode *)`, which
					// matches every atlassian subcommand.
					// CLI only, never the Atlassian MCP.
					"Bash(muxcode atlassian jira read *)",
					"Bash(muxcode atlassian jira comments *)",
					"Bash(muxcode atlassian jira link-types*)",
					"Bash(muxcode atlassian jira transitions *)",
					"Bash(muxcode atlassian jira search *)",
					"Bash(muxcode atlassian confluence read *)",
					"Bash(muxcode atlassian confluence search *)",
					// GitHub issues — mirrors planGitHubIssueVerbs (bus/hook.go).
					"Bash(gh issue create *)", "Bash(gh issue edit *)", "Bash(gh issue delete *)",
					"Bash(gh issue close *)", "Bash(gh issue reopen *)", "Bash(gh issue comment *)",
					"Bash(gh issue view *)", "Bash(gh issue list*)", "Bash(gh issue status*)",
				},
			},
			"build": {
				Include:     []string{"bus", "readonly", "common"},
				CdPrefix:    true,
				BashTimeout: 600,
				Tools: append([]string{
					"Bash(./build.sh*)", "Bash(make*)",
					"Bash(pnpm run build*)", "Bash(pnpm build*)", "Bash(npm run build*)",
					"Bash(npx *)", "Bash(go build*)", "Bash(cargo build*)",
					"Bash(gofmt*)", "Bash(go vet*)",
					"Bash(npx eslint*)", "Bash(npx prettier*)",
					"Bash(ruff*)", "Bash(black*)",
					"Bash(cargo clippy*)",
					"Bash(go mod tidy*)", "Bash(go mod download*)", "Bash(go generate*)", "Bash(golangci-lint*)",
					"Bash(cargo fmt --check*)", "Bash(tsc *)",
					"Bash(pnpm audit*)",
				}, appleBuildTools...),
				DenyTools: sourceWriteDenyTools,
			},
			"test": {
				Include:     []string{"bus", "readonly", "common"},
				CdPrefix:    true,
				BashTimeout: 600,
				Tools: append([]string{
					"Bash(./test.sh*)", "Bash(./scripts/muxcode-test-wrapper.sh*)",
					"Bash(./scripts/test-and-notify.sh*)",
					"Bash(go test*)", "Bash(go vet*)",
					"Bash(jest*)", "Bash(npx jest*)", "Bash(npx vitest*)",
					"Bash(pnpm test*)", "Bash(pnpm run test*)",
					"Bash(npm test*)", "Bash(npm run test*)",
					"Bash(yarn test*)", "Bash(yarn run test*)", "Bash(make test*)",
					"Bash(pytest*)", "Bash(python -m pytest*)", "Bash(cargo test*)",
					"Bash(go tool cover*)", "Bash(go mod *)",
					"Bash(npx c8*)", "Bash(nyc *)", "Bash(coverage*)",
					"Bash(python -m coverage*)", "Bash(tox *)",
				}, appleTestTools...),
				DenyTools: sourceWriteDenyTools,
			},
			"review": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Bash(git diff*)", "Bash(git log*)", "Bash(git status*)",
					"Bash(git show*)", "Bash(git blame*)", "Bash(git branch*)",
					"Bash(git rev-parse*)", "Bash(git rev-list*)",
					"Bash(git shortlog*)", "Bash(git stash list*)", "Bash(git remote*)",
					"Bash(diff <(*)", "Bash(python3*)", "Bash(jq*)",
					"Bash(bash scripts/check-control-removal.sh*)", "Bash(bash ./scripts/check-control-removal.sh*)",
				},
				DenyTools: sourceWriteDenyTools,
			},
			"edit": {
				Include:     []string{"bus", "readonly", "common"},
				CdPrefix:    false,
				BashTimeout: 300,
				Tools: []string{
					"Write", "Edit", // required for OpenCode; no-op for Claude Code
					"Bash(tree *)", "Bash(python3*)", "Bash(jq*)",
					"Bash(tmux capture-pane *)", "Bash(tmux display-message *)",
				},
				DenyTools: []string{
					"muxcode atlassian jira update *",
					"muxcode atlassian jira comment *",
					"muxcode atlassian jira link *",
					"muxcode atlassian jira transition *",
					"muxcode atlassian jira create *",
					"muxcode atlassian jira create-subtask *",
					"muxcode atlassian jira worklog *",
					"muxcode atlassian jira attach *",
					"muxcode atlassian confluence update *",
					"muxcode atlassian confluence attach *",
					"git commit*", "git push*", "git pull*", "git rebase*",
					"git checkout*", "git branch*", "git merge*", "git stash*",
					"git tag*", "git reset*", "git cherry-pick*", "git revert*",
					"git am*", "git add*", "git rm*", "git mv*", "git restore*",
					"gh *",
					"./build.sh*", "pnpm build*", "pnpm run build*", "make*",
					"go build*", "cargo build*",
					"pnpm test*", "pnpm run test*", "jest*", "pytest*",
					"go test*", "cargo test*",
					"swift build*", "swift test*", "xcodebuild*", "xcrun xcodebuild*",
					"cdk synth*", "cdk diff*", "cdk deploy*",
					"aws logs*", "tail -f*", "kubectl logs*", "docker logs*", "stern*",
					"aws lambda*", "aws stepfunctions*", "aws s3*", "aws s3api*",
					"aws glue*", "aws dynamodb*", "aws kinesis*", "aws firehose*",
					"aws events*", "aws sqs*", "aws sns*", "aws ssm*", "aws ecs*",
					"aws secretsmanager*", "aws cloudformation*", "aws appflow*",
					"curl*",
				},
			},
			"commit": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Bash(git *)", "Bash(gh *)",
					"Bash(ssh-keyscan *)", "Bash(ssh-add *)",
					"Bash(curl*)",
				},
			},
			"deploy": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: append([]string{
					"Bash(cdk *)", "Bash(npx cdk *)",
					"Bash(envName=* cdk *)", "Bash(envName=* npx cdk *)",
					"Bash(export envName=* && cdk *)", "Bash(export envName=* && npx cdk *)",
					"Bash(export envName=*)", "Bash(source *)",
					"Bash(terraform *)", "Bash(pulumi *)",
					"Bash(aws *)", "Bash(sam *)",
					"Bash(./build.sh*)", "Bash(make*)",
					"Bash(git diff*)", "Bash(git log*)", "Bash(git status*)",
					"Bash(jq *)", "Bash(yq *)", "Bash(docker *)",
					"Bash(pnpm install*)", "Bash(npm install*)", "Bash(pip install*)",
					"Bash(cfn-lint*)", "Bash(tflint*)", "Bash(checkov*)",
					"Bash(curl*)", "Bash(wget*)",
				}, appleDeployTools...),
			},
			"run": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Bash(curl*)", "Bash(wget*)",
					"Bash(aws *)", "Bash(gcloud *)", "Bash(az *)",
					"Bash(docker *)", "Bash(docker-compose *)",
					"Bash(jq*)", "Bash(yq*)",
					"Bash(python*)", "Bash(node*)", "Bash(bash*)",
					"Bash(bash scripts/test-*.sh*)", "Bash(bash ./scripts/test-*.sh*)",
					"Bash(cd * && bash scripts/test-*.sh*)", "Bash(cd * && bash ./scripts/test-*.sh*)",
					"Bash(ssh *)", "Bash(scp *)", "Bash(rsync *)",
					"Bash(nc *)", "Bash(dig *)", "Bash(nslookup *)",
					"Bash(ping *)", "Bash(telnet *)", "Bash(openssl *)",
					"Bash(kubectl *)", "Bash(helm *)",
					"Bash(psql *)", "Bash(mysql *)", "Bash(redis-cli *)",
					"Bash(mongosh *)", "Bash(sqlite3 *)",
					"Bash(gh *)", "Bash(brew *)", "Bash(pip *)",
					"Bash(pnpm *)", "Bash(npm *)", "Bash(npx *)", "Bash(yarn *)",
					"Bash(go run *)", "Bash(cargo run *)", "Bash(make *)",
					"Bash(mkdir *)", "Bash(rm *)", "Bash(chmod *)",
					"Bash(tar *)", "Bash(unzip *)", "Bash(gzip *)", "Bash(base64 *)",
					"Bash(export *)", "Bash(eval *)", "Bash(eval \"$(*))",
					"Bash(source *)",
					"Bash(grep *)", "Bash(head *)", "Bash(tail *)", "Bash(cat *)",
					"Bash(wc *)", "Bash(sort *)", "Bash(cut *)", "Bash(awk *)", "Bash(sed *)",
					"Bash(sleep *)", "Bash(echo *)", "Bash(printf *)", "Bash(date *)",
					"Bash(find *)", "Bash(ls *)", "Bash(diff *)", "Bash(env *)",
					"Bash(touch *)", "Bash(cp *)", "Bash(mv *)",
					busDirReadRule(""),
				},
			},
			"analyze": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Bash(git diff*)", "Bash(git log*)", "Bash(git show*)",
					"Bash(git blame*)", "Bash(git status*)",
					"Bash(git rev-parse*)", "Bash(git shortlog*)", "Bash(git stash list*)",
					"Bash(python3*)", "Bash(jq*)",
				},
			},
			"docs": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Write", "Edit",
					"Bash(git diff*)", "Bash(git log*)", "Bash(git show*)",
					"Bash(git status*)", "Bash(git blame*)",
					"Bash(tree *)", "Bash(python3*)",
					"Bash(npx typedoc*)", "Bash(godoc*)", "Bash(pydoc*)",
				},
			},
			"research": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"WebSearch", "WebFetch",
					"Bash(git diff*)", "Bash(git log*)", "Bash(git show*)",
					"Bash(git status*)", "Bash(git blame*)",
					"Bash(python3*)", "Bash(node*)", "Bash(jq*)",
					"Bash(curl *)", "Bash(gh *)", "Bash(tree *)",
					"Bash(go doc *)", "Bash(go list *)",
					"Bash(pip show*)", "Bash(npm info*)", "Bash(pnpm info*)",
				},
			},
			"watch": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: append([]string{
					"Bash(tail *)", "Bash(journalctl *)",
					"Bash(aws logs*)", "Bash(aws cloudwatch*)",
					"Bash(gcloud logging*)", "Bash(az monitor*)",
					"Bash(kubectl logs*)", "Bash(kubectl get events*)",
					"Bash(docker logs*)", "Bash(docker-compose logs*)",
					"Bash(stern *)",
					"Bash(gh pr checks *)", "Bash(gh pr view *)", "Bash(gh run list *)", // 110-pr-merge ci-watch: read-only gh verbs only
					"Bash(sleep *)", // ci-watch's 15s wait for the head commit's run to register
					"Bash(jq*)", "Bash(yq*)",
					"Bash(python3*)", "Bash(node*)",
					"Bash(zcat *)", "Bash(gunzip *)", "Bash(lnav *)",
					// Browser monitoring (Playwright)
					"Bash(npx playwright*)",
					"Bash(curl *)",
					busDirReadRule("/serve-state.json"),
				}, appleLogTools...),
			},
			"pr-read": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Bash(gh pr view*)", "Bash(gh pr checks*)", "Bash(gh pr diff*)",
					"Bash(gh pr review*)", "Bash(gh api *)",
					"Bash(gh pr list*)", "Bash(gh pr status*)",
					"Bash(git diff*)", "Bash(git log*)", "Bash(git status*)",
					"Bash(git show*)", "Bash(git blame*)",
					"Bash(git rev-parse*)", "Bash(git branch --list*)",
					"Bash(git branch -a*)", "Bash(git branch -r*)",
					"Bash(jq *)", "Bash(jq*)",
				},
			},
			"api": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Bash(curl*)", "Bash(wget*)", "Bash(http*)",
					"Bash(jq*)", "Bash(python*)", "Bash(node*)",
					"Bash(openssl*)", "Bash(base64*)",
					"Bash(dig*)", "Bash(nslookup*)",
					"Bash(echo *)",
					"Bash(RESP=*)", "Bash(BODY=*)", "Bash(STATUS=*)", "Bash(DURATION=*)",
					"Bash(START=*)", "Bash(END=*)", "Bash(ELAPSED=*)",
					"Bash(RESPONSE=*)", "Bash(RESULT=*)", "Bash(TIME=*)",
					"Bash(HTTP=*)", "Bash(HEADERS=*)", "Bash(CODE=*)",
					"Bash(mkdir *)", "Bash(rm *)",
				},
			},
			"serve": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: append([]string{
					"Bash(./run.sh*)", "Bash(./run-dev.sh*)", "Bash(./dev.sh*)",
					"Bash(bash run.sh*)", "Bash(bash run-dev.sh*)", "Bash(bash dev.sh*)",
					"Bash(curl*)", "Bash(wget*)",
					"Bash(lsof *)", "Bash(ss *)", "Bash(netstat *)",
					"Bash(kill *)", "Bash(pkill *)",
					"Bash(nohup *)",
					"Bash(node*)", "Bash(npx *)", "Bash(pnpm *)", "Bash(npm *)", "Bash(yarn *)",
					"Bash(python*)", "Bash(flask *)", "Bash(uvicorn *)", "Bash(gunicorn *)",
					"Bash(go run *)", "Bash(cargo run *)", "Bash(make *)",
					"Bash(docker *)", "Bash(docker-compose *)",
					"Bash(jq*)", "Bash(yq*)",
					"Bash(tail *)", "Bash(head *)", "Bash(cat *)",
					"Bash(grep *)", "Bash(wc *)", "Bash(ps *)",
					"Bash(sleep *)", "Bash(echo *)", "Bash(printf *)", "Bash(date *)",
					"Bash(find *)", "Bash(ls *)", "Bash(env *)",
					"Bash(mkdir *)", "Bash(rm *)", "Bash(touch *)",
					"Bash(source *)", "Bash(export *)",
					busDirReadRule(""),
				}, appleServeTools...),
			},
			"auto": {
				Include:  []string{"bus", "readonly", "common"},
				CdPrefix: true,
				Tools: []string{
					"Write(*)", "Edit(*)",
					"Bash(muxcode atlassian *)",
					"Bash(muxcode mode *)",
					"Bash(gh pr view *)", "Bash(gh pr checks *)",
					"Bash(gh pr list *)", "Bash(gh pr status *)",
					"Bash(git branch *)", "Bash(git checkout *)",
					"Bash(git status)", "Bash(git diff *)",
					"Bash(git log *)", "Bash(git rev-parse *)",
				},
			},
			"prompt": {CdPrefix: true, Tools: promptProfileTools()}, // see promptProfileTools
		},
		EventChains: map[string]EventChain{
			"deploy": {
				OnSuccess: ChainActions{{
					SendTo:  "run",
					Action:  "run",
					Message: "Deployment succeeded (${command}) — run post-deploy verification and report results",
					Type:    "request",
				}},
				OnFailure: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Deployment FAILED (exit ${exit_code}): ${command} — check deploy window",
					Type:    "event",
				}},
				OnUnknown: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Deployment completed (exit code unknown): ${command}",
					Type:    "event",
				}},
				NotifyAnalystOn: []string{"*"},
			},
			"run": {
				// Watch fires only for verification-run shapes. A denylist gate
				// here fired watch on every successful command — including
				// incidental cat/ls reads — storming run→watch until relay
				// suppression capped it. Allowlist per the run-chain-watch-overfire
				// spec. Patterns anchor the script to the FIRST token (interpreter
				// prefix or script path): globMatch's * spans spaces, so a bare
				// "*.sh *" also matched `ls -la x.sh 2>&1` — reads of a .sh path,
				// not executions.
				OnSuccess: append(runWatchActions(
					"aws *",
					"bash *.sh", "bash *.sh *",
					"sh *.sh", "sh *.sh *",
					"./*.sh", "./*.sh *",
					"/*.sh", "/*.sh *",
					"scripts/*.sh", "scripts/*.sh *",
				), appleTestRunActions()...),
				OnFailure: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Run FAILED (exit ${exit_code}): ${command} — check run window",
					Type:    "event",
				}},
				OnUnknown: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Run completed (exit code unknown): ${command}",
					Type:    "event",
				}},
				NotifyAnalystOn: []string{"failure", "unknown"},
			},
			"watch": {
				OnSuccess:       watchNotifyActions("Watch command exited 0 (${command}) — see watch's own report for findings"),
				OnFailure:       watchNotifyActions("Watch command FAILED (exit ${exit_code}): ${command} — check watch window"),
				OnUnknown:       watchNotifyActions("Watch completed (exit code unknown): ${command}"),
				NotifyAnalystOn: []string{"failure"},
			},
			"build": {
				OnSuccess: ChainActions{{
					SendTo:  "test",
					Action:  "test",
					Message: "Build succeeded (${command}) — run tests and report results",
					Type:    "request",
				}},
				OnFailure: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Build FAILED (exit ${exit_code}): ${command} — check build window",
					Type:    "event",
				}},
				OnUnknown: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Build completed (exit code unknown): ${command}",
					Type:    "event",
				}},
				NotifyAnalystOn: []string{"failure", "unknown"},
			},
			"test": {
				OnSuccess: ChainActions{{
					SendTo:  "review",
					Action:  "review",
					Message: "Tests passed (${command}) — review the latest changes on this branch and report findings to edit",
					Type:    "request",
				}},
				OnFailure: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Tests FAILED (exit ${exit_code}): ${command} — check test window",
					Type:    "event",
				}},
				OnUnknown: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Tests completed (exit code unknown): ${command}",
					Type:    "event",
				}},
				NotifyAnalystOn: []string{"failure", "unknown"},
			},
			"review": {
				NotifyPlanOn: []string{"success"},
			},
			"serve": {
				OnSuccess: ChainActions{{
					SendTo:  "watch",
					Action:  "browser-check",
					Message: "Dev server started (${command}) — read serve-state.json to find the URL, then run a Playwright browser check for console errors and warnings",
					Type:    "request",
				}},
				OnFailure: ChainActions{{
					SendTo:  "edit",
					Action:  "notify",
					Message: "Dev server FAILED (exit ${exit_code}): ${command} — check serve window",
					Type:    "event",
				}},
			},
		},
		AutoCC: []string{"build", "test", "review", "deploy", "analyze"},
		SendPolicy: map[string]SendPolicy{
			"build": {Deny: []string{"test"}},
			"test":  {Deny: []string{"review"}},
		},
	}
}

// ValidateConfig checks event chain conditions for unknown types.
// Returns warnings (not errors) for forward compatibility.
func ValidateConfig(cfg *MuxcodeConfig) []string {
	var warnings []string
	for event, chain := range cfg.EventChains {
		for _, actions := range []ChainActions{chain.OnSuccess, chain.OnFailure, chain.OnUnknown} {
			for _, action := range actions {
				for key := range action.Conditions {
					if !IsKnownCondition(key) {
						warnings = append(warnings, fmt.Sprintf("event_chains.%s: unknown condition type %q", event, key))
					}
				}
			}
		}
	}
	return warnings
}

// promptProfileTools is the prompt role's tool list: the muxcode command
// surface plus read-only context — widened from graph-only once the role moved
// to a capable gateway model (user-requested, 2026-08-27). Still no Write/Edit
// (graph writes go through the validated `graph create` path — raw file writes
// would bypass validate-before-write), no git/gh (commit's job), and no
// Atlassian writes (plan's authority). The role sits behind a free-text input,
// so this list is a security boundary, pinned by TestPromptProfilePin
// (main_test.go) against the real subcommand table and router.
//
// Each subcommand is admitted as a pair, bare and with arguments ("X" and
// "X *"), never as an "X*" prefix: an unknown first arg routes to the launcher
// as a project path, so "status*" admitted `muxcode statusboard` — a session
// launch wherever such a directory exists (MUX-173). `muxcode help` is the
// discovery affordance. Bare `muxcode` is not admitted: it opens the project
// picker (an fzf popup on the user's tmux client) and launches what is picked.
func promptProfileTools() []string {
	return []string{
		"Bash(muxcode help)", "Bash(muxcode help *)",
		"Bash(muxcode graph)", "Bash(muxcode graph *)",
		"Bash(muxcode approve)", "Bash(muxcode approve *)",
		"Bash(muxcode send)", "Bash(muxcode send *)",
		"Bash(muxcode inbox)", "Bash(muxcode inbox *)",
		"Bash(muxcode status)", "Bash(muxcode status *)",
		"Bash(muxcode tasks)", "Bash(muxcode tasks *)",
		"Bash(muxcode spec)", "Bash(muxcode spec *)",
		"Bash(muxcode workflow)", "Bash(muxcode workflow *)",
		"Bash(muxcode history)", "Bash(muxcode history *)",
		"Bash(muxcode memory)", "Bash(muxcode memory *)",
		"Bash(muxcode diagnose)", "Bash(muxcode diagnose *)",
		"Bash(muxcode lifecycle)", "Bash(muxcode lifecycle *)",
		"Bash(muxcode atlassian jira read *)", "Bash(muxcode atlassian jira search *)",
		"Read(.muxcode/graphs/*)", "Read(docs/*)",
	}
}
