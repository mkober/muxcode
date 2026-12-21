package bus

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ErrInjectionSkipped reports that a wake-up injection was intentionally
// not performed — e.g. an in-flight task suggests the message was already
// injected on a prior wake-up. It exists because a skip that returns nil
// is indistinguishable from a delivery: the receipt-gap backstop once
// recorded phantom re-drives against a wedged agent and left it stuck for
// ~20 minutes (the 2026-08-26 incident behind MUX-105). Callers must
// never read a skip as success; match with errors.Is.
var ErrInjectionSkipped = errors.New("wake-up injection skipped")

// injectionGuardLines is the history depth captured before typing into a
// pane — the visible pane plus this many scrolled lines, the window the health
// probe reads, so the guard and the probe agree on what a dead pane is.
const injectionGuardLines = 8

// captureInjectionTarget is the gate every typed injection passes first, and
// returns the capture so a provider can classify it without a second read.
// The pane must be readable and must not end at a shell prompt: a bare shell
// means the agent died and would run the payload as a command — on 2026-09-09
// (is-advising-gateway) the wake sentence landed in bash as `-bash: You:
// command not found`, and a scrape-road payload would have been executed.
// A live Claude Code folder-trust prompt is answered (AcceptClaudeTrust) and
// the injection deferred: a daemon relaunch runs no AutoAccept pass, and the
// wake's Escape preamble or Enter would choose the prompt's cancel or its
// pre-selected "No, exit". A trust dialog that is not a recognised live menu —
// still drawing, or a footer variant (claudeTrustMenuDrawing) — is refused
// outright, never answered (MUX-261).
// A blank capture refuses on the same fail-closed reasoning: an empty pane is
// not positive evidence of an agent, only of a startup, a redraw, or a
// promptless shell, and paneEndsAtShellPrompt has no last line to judge, so it
// answers false and would wave the payload through. It carries
// ErrInjectionSkipped rather than a plain error because a blank frame is
// transient: the receipt-gap recovery re-arms its episode only for that
// sentinel, so a plain error would let one redraw spend the whole episode's
// single attempt and leave a live pane unretried.
//
// A prompt is the shell's second frame, not its first, so the mid-exit banner
// is refused ahead of it (paneShowsAgentExit): between the two the pane is a
// dying tty that answers no for every prompt suffix and still hands whatever
// it buffers to bash.
//
// No refusal is read as a delivery, and each writes an
// `injection-refused` row naming the reason. The shell and mid-exit refusals
// carry ErrInjectionSkipped: they are deliberate suppressions the daemon
// retries once the agent is restarted. A failed capture refuses too — an unreadable pane
// is exactly the pane not to type into — but as a plain error, the same
// failure class as a send-keys that cannot reach tmux: the daemon's
// receipt-gap recovery counts it as its one attempt rather than re-arming
// the episode every poll. Force buys no exception: the force flag that
// `deliver --force` passes is the one the daemon's automatic recoveries pass
// too, so a force pass-through would let them type blind (the MUX-164
// review's must-fix); an operator whose pane cannot be captured gets the
// error and its reason instead.
func captureInjectionTarget(session, target, role string) (string, error) {
	content, err := TmuxCapturePaneLines(target, injectionGuardLines)
	if err != nil {
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": pane capture failed: "+err.Error())
		return "", fmt.Errorf("%s: pane capture failed (%v), refusing to type blind", role, err)
	}
	if len(lastNonEmptyLines(content, 1)) == 0 {
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": pane capture is blank")
		return content, fmt.Errorf("%s: pane capture is blank, refusing to type blind: %w", role, ErrInjectionSkipped)
	}
	if paneShowsAgentExit(content) {
		last := lastNonEmptyLines(content, 1)[0]
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": pane is mid-exit, last line: "+last)
		return content, fmt.Errorf("%s: pane shows the agent exit banner (last line %q), not a live agent: %w", role, last, ErrInjectionSkipped)
	}
	if codexUpdateRunning(content) {
		last := lastNonEmptyLines(content, 1)[0]
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": codex self-update in progress, last line: "+last)
		return content, fmt.Errorf("%s: pane shows a codex self-update (last line %q), not a live agent: %w", role, last, ErrInjectionSkipped)
	}
	if last, shell := paneEndsAtShellPrompt(content); shell && !agentOwnsPromptLine(target, role, last) {
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": pane ends at a shell prompt: "+last)
		return content, fmt.Errorf("%s: pane ends at a shell prompt (%q), not an agent: %w", role, last, ErrInjectionSkipped)
	}
	if claudeTrustPromptLive(content) {
		if err := AcceptClaudeTrust(target); err != nil {
			LogLifecycle(session, "warn", "auto-accept", "trust-accept-failed", role+": "+err.Error())
			return content, fmt.Errorf("%s: pane at the folder-trust prompt and the accept failed (%v); injection deferred: %w", role, err, ErrInjectionSkipped)
		}
		LogLifecycle(session, "info", "auto-accept", "trust-prompt", role)
		return content, fmt.Errorf("%s: pane at the folder-trust prompt, accepted; injection deferred: %w", role, ErrInjectionSkipped)
	}
	if claudeTrustMenuDrawing(content) {
		LogLifecycle(session, "warn", "notify", "injection-refused", role+": pane shows the folder-trust dialog, not a recognised live menu")
		return content, fmt.Errorf("%s: pane shows the folder-trust dialog, whose pre-selected option is \"No, exit\": %w", role, ErrInjectionSkipped)
	}
	return content, nil
}

// agentOwnsPromptLine reports whether a last line that reads as a shell prompt
// is role's own agent composer instead. agy and gemini draw a bare ">" (MUX-017),
// which hasShellPromptSuffix cannot tell from sh's, so the line alone never
// decides: it must equal the provider's IdlePromptChar exactly and the pane's
// foreground process must be readable and not a shell. A Claude ❯ never
// reaches here; Codex, OpenCode and local declare no prompt.
func agentOwnsPromptLine(target, role, line string) bool {
	prompt := ResolveProvider(role).IdlePromptChar()
	if prompt == "" || line != prompt {
		return false
	}
	shell, cmd, err := paneForegroundIsShell(target)
	return err == nil && cmd != "" && !shell
}

// paneEndsAtShellPrompt reports whether a capture's last non-blank line is a
// shell prompt, returning that line. Unlike isShellPrompt, the health probe,
// a ❯ higher in the capture does not vouch for the pane: a dead agent's shell
// prompt sits under the composer it drew before dying, so that exemption is
// the bypass the MUX-164 review named. A TUI whose bottom line happens to end
// in a prompt suffix is refused and retried on the next cycle, with the line
// in the lifecycle row so the false positive is visible rather than silent.
func paneEndsAtShellPrompt(content string) (string, bool) {
	tail := lastNonEmptyLines(content, 1)
	if len(tail) == 0 {
		return "", false
	}
	return tail[0], hasShellPromptSuffix(tail[0])
}

// lastNonEmptyLines returns up to n trailing non-blank lines of content,
// last line first.
func lastNonEmptyLines(content string, n int) []string {
	lines := strings.Split(content, "\n")
	var out []string
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// shortID abbreviates an id for log lines without panicking on ids
// shorter than the display width.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// Provider abstracts the AI CLI backend used by an agent role.
// Each provider implements CLI-specific behavior for launching,
// idle detection, notifications, and lifecycle management.
//
// Three capabilities, not one flag (MUX-159). SupportsHooks: chains, console
// history, guards and the stop/prompt hooks fire from the CLI's own hook
// system, so the prompt carries no chain instruction and no manual-reply
// reminder. SelfPollsInbox: the agent runs its own inbox listener kept alive
// by a Stop hook, so delivery may rely on consume receipts and an idle wake
// is the fixed sentence. PaneIsEvidence: the pane is the only signal of
// completion and edits, so the daemon must scrape it. Claude answers
// yes/yes/no, the scrape-road TUIs (OpenCode, hookless Codex) and the local
// harness no/no/yes, and a hook-road Codex agent yes/no/no — it has hooks but
// no background listener, so its Stop and UserPromptSubmit hooks deliver.
// Questions that were never about delivery (slash commands, the ❯ prompt,
// the permission model, the --agent argv contract) key on IsClaudeTUI.
type Provider interface {
	// Name returns the provider identifier ("claude", "opencode", "local").
	Name() string

	// ConfigureLaunch populates CLI-specific fields in the LaunchConfig.
	// Called by ResolveLaunchConfig after generic fields are set.
	ConfigureLaunch(cfg *LaunchConfig, role string)

	// BuildExecArgs constructs (binary, args) for launching the agent.
	BuildExecArgs(cfg *LaunchConfig) (string, []string)

	// IsIdle returns true if the agent pane shows an idle prompt.
	IsIdle(session, role string) bool

	// IsAlive returns true if the agent process is running in the pane.
	IsAlive(session, role string) bool

	// ClassifyPane determines the startup state of a pane from captured content.
	ClassifyPane(content string) PaneState

	// AcceptStartup handles a detected startup prompt in the pane.
	// Returns true if all startup prompts have been handled.
	AcceptStartup(session, pane string, state PaneState) bool

	// SendWakeUp injects a wake-up message into an idle agent's pane.
	// force bypasses provider-side suppression guards (the non-hook
	// in-flight-task skip) — recovery paths use it so a stuck request can
	// never block its own re-delivery (MUX-105); routine wake-ups pass
	// false. A skipped injection returns ErrInjectionSkipped, never nil.
	SendWakeUp(session, role string, force bool) error

	// Compact triggers context compaction for the agent.
	Compact(session, role, target string) error

	// SupportsHooks: chains, history, guards and delivery fire from hooks.
	SupportsHooks() bool

	// SelfPollsInbox: a background inbox listener waits; the agent's own
	// `muxcode inbox` consumes and acks (MUX-255).
	SelfPollsInbox() bool

	// PaneIsEvidence: completion and edits must be scraped from the pane.
	PaneIsEvidence() bool

	// IdlePromptChar returns the character used to detect idle state.
	IdlePromptChar() string

	// WriteAgentConfig writes provider-specific agent configuration files.
	// For Claude Code: no-op (agent files discovered from .claude/agents/).
	// For OpenCode: writes .opencode/agents/<role>.md with frontmatter.
	WriteAgentConfig(role string) error

	// DetectTaskCompletion analyzes captured pane content to determine if
	// the agent has finished processing a task. Returns:
	//   completed: true if the agent appears idle after working
	//   errored:   true if error indicators were detected
	//   summary:   human-readable description of what was detected
	// Only meaningful for non-hook providers (OpenCode, local LLM).
	// Hook providers return (false, false, "") since they report via hooks.
	DetectTaskCompletion(session, role, paneContent string) (completed bool, errored bool, summary string)
}

// ResolveProvider returns the appropriate Provider for a role based on
// environment variable configuration. Resolution order:
//  1. MUXCODE_{ROLE}_CLI per-role env var
//  2. MUXCODE_AGENT_CLI session-wide default
//  3. roleDefaultCLI (built-in default)
func ResolveProvider(role string) Provider {
	cli := ResolveProviderCLI(role)
	switch cli {
	case "opencode":
		return &OpenCodeProvider{}
	case "codex":
		return &CodexProvider{hooks: CodexHooksActive(BusSession(), role)}
	case "local":
		return &LocalProvider{}
	case "agy":
		return &AntigravityProvider{}
	case "gemini":
		return &GeminiProvider{}
	default:
		return &ClaudeCodeProvider{}
	}
}

// ResolveProviderCLI returns the CLI identifier for a role without
// constructing a full Provider. Used for logging and configuration.
// Resolution: runtime override → per-role env → global env → role default.
// The role default is roleDefaultCLI's: Codex or Claude, never OpenCode.
//
// This function reads runtime overrides without mutating process env vars
// (no os.Setenv). Callers that need env-side-effects for downstream model
// resolution (ResolveLaunchConfig, ReloadAgent) call LoadRuntimeOverrides
// separately.
func ResolveProviderCLI(role string) string {
	// A spawn worker runs its base role's CLI (StartSpawnOwned launches it so).
	if base := SpawnBaseRole(BusSession(), role); base != role {
		return ResolveProviderCLI(base)
	}
	// Check runtime overrides first (highest priority).
	// Read the override file directly — don't call os.Setenv, which would
	// pollute the process environment and break concurrent test isolation.
	cliKey := RoleCLIEnvVar(role)
	if session := BusSession(); session != "" {
		if overrides, err := ReadRuntimeOverrides(session, role); err == nil && overrides != nil {
			if v, ok := overrides[cliKey]; ok && v != "" {
				return v
			}
		}
	}

	cli := os.Getenv(cliKey)

	if cli == "" {
		cli = os.Getenv("MUXCODE_AGENT_CLI")
	}
	if cli == "" {
		cli = roleDefaultCLI(role)
	}
	return cli
}

// IsClaudeTUI answers the questions that were never about hooks at all —
// the /exit and /compact slash commands, the ❯ prompt and its parked-input
// semantics, the permission-prompt model, the --agent argv contract. Those
// key on the provider's identity, not on what it can deliver, so a codex
// agent gaining hooks (MUX-159) must not inherit them.
func IsClaudeTUI(p Provider) bool {
	return p != nil && p.Name() == "claude"
}

// codexOnPath reports whether a codex binary is installed. A variable so tests
// pin it: the default provider must not follow the machine the suite runs on.
var codexOnPath = func() bool {
	_, err := exec.LookPath("codex")
	return err == nil
}

// roleDefaultCLI returns the built-in default CLI for a role: Codex for
// build, test, review, analyze, watch and research, Claude Code for every
// other role. OpenCode and the local harness are opt-in only.
//
// commit, deploy, run and serve stay on Claude because under
// MUXCODE_CODEX_SANDBOX=workspace-write Codex refuses .git writes, the
// ssh-agent and Docker sockets and ~/.aws — a default must hold in both
// sandbox modes. A Codex role falls back to Claude when no codex binary is on
// PATH, so a machine without Codex launches a working agent, not a dead pane.
func roleDefaultCLI(role string) string {
	switch role {
	case "build", "test", "review", "analyze", "analyst", "watch", "research":
		if codexOnPath() {
			return "codex"
		}
	}
	return "claude"
}

// chainInstructionForRole returns an additional SendWakeUp prompt suffix
// for roles that participate in event chains (e.g. build→test→review).
// Non-hook providers (OpenCode, Codex) don't have PostToolUse bash hooks,
// so the chain must be triggered explicitly via the injected prompt.
// Delegates to buildChainInstruction() using the global config.
func chainInstructionForRole(role string) string {
	return buildChainInstruction(role, Config())
}

// splitWakeBatch separates the inbox messages a listenerless provider
// (OpenCode, scrape-road Codex) may type into a pane from the responses it
// never types. On those roads the wake-up is the delivery, so a response typed
// into the composer reads as an instruction: on 2026-08-17 build re-sent
// request:test five times in 3.5 minutes because each test answer injected
// into its pane read as "run tests", and on 2026-09-08 test re-ran the suite
// for every review reply batched into its prompt (MUX-009). It runs on the
// whole inbox, before BoundWakeUpBatch, so held responses never fill the
// bounded batch ahead of a request.
func splitWakeBatch(msgs []Message) (keep, responses []Message) {
	for _, m := range msgs {
		if m.Type == "response" {
			responses = append(responses, m)
		} else {
			keep = append(keep, m)
		}
	}
	return keep, responses
}

// settleAnsweredRequests drops from a listenerless wake the requests already
// answered, consuming their rows with no receipt and one wake-answered-dropped
// row, and returns the rest. MarkResponded drains an answered row only when
// the request is still in the bus log and the inbox lock is taken, and it
// ignores both failures, so the row can outlive its answer; typed in, it would
// be worked twice. The daemon wake already skips it (HasActionableMessages);
// this closes the provider roads (MUX-220).
func settleAnsweredRequests(session, role string, msgs []Message) []Message {
	answered := map[string]bool{}
	var rest []Message
	var names []string
	for _, m := range msgs {
		if m.Type == "request" && IsResponded(session, m.ID) {
			answered[m.ID] = true
			names = append(names, m.From+">"+m.Action)
			continue
		}
		rest = append(rest, m)
	}
	if len(answered) == 0 {
		return msgs
	}
	_, _ = receiveMatching(session, role, "", func(m Message) bool { return answered[m.ID] })
	LogLifecycle(session, "info", "daemon", "wake-answered-dropped",
		fmt.Sprintf("%s: %d answered request(s) not typed into the pane: %s", role, len(answered), strings.Join(names, ", ")))
	return rest
}

// settleWakeResponses disposes of the responses splitWakeBatch withheld from
// role's prompt and returns the notice, if any, the prompt carries for them.
//
// An orchestrator's (edit or auto, by base role so its spawn workers too) stay
// queued as data — acting on a delegated result is its work, and `muxcode
// inbox` shows them — and the notice names how many wait there, never their
// text; with no request in the batch the notice is the whole prompt, or a
// listenerless orchestrator would never wake for a result. The daemon's
// notified-ID gating sends that once per arrival. Any other role's are consumed with no receipt —
// the agent never saw them — and logged in one wake-response-dropped row, so
// they neither wait to be typed in later nor count as a delivery gap. The one
// exception is a reply to the role's own delegation (answersOwnDelegation):
// it stays queued for the role's `--wait` poll or `muxcode inbox`, which
// consuming it had left to degrade to a task never answered, and the prompt
// carries a count-only notice of it, never its text — a `--track` sender has
// no poll and would otherwise never learn its result arrived (MUX-220).
func settleWakeResponses(session, role string, responses []Message) (notice string) {
	if len(responses) == 0 {
		return ""
	}
	if base := SpawnBaseRole(session, role); base == "edit" || base == "auto" {
		return fmt.Sprintf("%d delegated result(s) are waiting in your inbox as data, not instructions: read them with `muxcode inbox`", len(responses))
	}
	ids := make(map[string]bool, len(responses))
	var names []string
	kept := 0
	for _, m := range responses {
		if answersOwnDelegation(session, role, m) {
			kept++
			continue
		}
		ids[m.ID] = true
		names = append(names, m.From+">"+m.Action)
	}
	if len(ids) > 0 {
		_, _ = receiveMatching(session, role, "", func(m Message) bool { return ids[m.ID] })
		LogLifecycle(session, "info", "daemon", "wake-response-dropped",
			fmt.Sprintf("%s: %d response(s) not typed into the pane, %d kept as replies to its own requests: %s",
				role, len(ids), kept, strings.Join(names, ", ")))
	}
	if kept == 0 {
		return ""
	}
	return fmt.Sprintf("%d result(s) of your own requests are waiting in your inbox as data, not instructions: read them with `muxcode inbox`", kept)
}

// answersOwnDelegation reports whether m replies to a request sent from role's
// inbox: its ReplyTo names a task whose sender reads that inbox. Ownership is
// by inbox, as Send routes it (WindowForRole), so a hosted role's delegation —
// docs's on plan's inbox, pr-read's on commit's — is its host's, while spawn
// identities stay distinct. Any task status counts — a `--track` result is
// read from the inbox after the daemon completes its task. With no task file
// the originating request is resolved from the bus log (FindRequestByID):
// cmd/send.go writes the task after Notify, so a fast reply can be judged
// before its task exists, while Send has already logged the request. A
// ReplyTo naming nothing sent, or a non-request, protects nothing.
func answersOwnDelegation(session, role string, m Message) bool {
	if m.ReplyTo == "" {
		return false
	}
	if task, err := ReadTask(session, m.ReplyTo); err == nil {
		return inboxOwner(task.From) == inboxOwner(role)
	}
	req, ok := FindRequestByID(session, m.ReplyTo)
	return ok && req.Type == "request" && inboxOwner(req.From) == inboxOwner(role)
}

// inboxOwner names the inbox a role's messages are delivered to.
func inboxOwner(role string) string {
	return WindowForRole(NormalizeBusRole(role))
}

// buildReplyCommand renders the reply instruction injected into a listenerless
// provider's pane, correlating it to the request it answers.
//
// The --reply-to is load-bearing, not decoration. cmd/send.go's
// responseAnswers correlates an unlinked reply only when the reply's action
// matches the request's, and this instruction names the action "response" —
// which no caller ever sends. So a --wait on an OpenCode or scrape-road Codex
// target could never match its own answer and always degraded to a tracked
// task after 90 seconds, making every such delegation look slow (PR #86
// review, 2026-09-18). An empty requestID yields the old uncorrelated form,
// which is right for a batch carrying no request to answer.
func buildReplyCommand(target, requestID string) string {
	cmd := fmt.Sprintf("muxcode send %s response \"<your one-line summary>\" --type response", target)
	if requestID != "" {
		cmd += " --reply-to " + requestID
	}
	return cmd
}

// withReplyInstructions wraps a listenerless wake-up prompt in the reply
// instruction for every request in its batch, each to its own ReplyTarget
// (edit when that is no known role) with its own --reply-to, in delivery
// order — stated before the payload and again after it, since small models
// lose a trailing one. A batch of one renders as it always has. Before MUX-189
// only the last request was named, so an earlier request's task never saw its
// --reply-to and expired at task-timeout though the agent had answered it.
func withReplyInstructions(prompt string, requests []Message) string {
	cmds := make([]string, len(requests))
	for i, m := range requests {
		target := ReplyTarget(m)
		if target == "" || !IsKnownRole(target) {
			target = "edit"
		}
		cmds[i] = buildReplyCommand(target, m.ID)
	}
	if len(cmds) == 1 {
		return fmt.Sprintf("IMPORTANT: After completing this task, you MUST run this bash command: %s — ", cmds[0]) +
			prompt + fmt.Sprintf(" — REMINDER: Your FINAL step MUST be to EXECUTE (not print): %s%s", cmds[0], unknownReplyIDNote)
	}
	var list strings.Builder
	for i, c := range cmds {
		fmt.Fprintf(&list, " [%d] %s", i+1, c)
	}
	return fmt.Sprintf("IMPORTANT: This message holds %d requests. After completing them, you MUST run one bash command per request, each naming its own request id:%s — ", len(cmds), list.String()) +
		prompt + fmt.Sprintf(" — REMINDER: Your FINAL steps MUST be to EXECUTE (not print) every one of these %d replies:%s%s", len(cmds), list.String(), unknownReplyIDNote)
}

// unknownReplyIDNote tells an agent what happens to a reply id that names no
// message (MUX-225). It never spells the flag, which a scripted agent greps for.
const unknownReplyIDNote = " (copy each request id exactly as written: an id naming no message is attached to your one open request from that requester, or the reply is refused and the right commands printed)"

// buildChainInstruction generates a natural-language chain instruction for
// a role by reading EventChains config. Returns "" if the role has no chain
// responsibilities. The role is the event source (e.g. "build" owns the
// "build" event chain).
func buildChainInstruction(role string, cfg *MuxcodeConfig) string {
	if cfg == nil {
		return ""
	}
	chain, ok := cfg.EventChains[role]
	if !ok {
		return ""
	}

	var parts []string

	if inst := describeOutcome("SUCCESS", chain.OnSuccess); inst != "" {
		parts = append(parts, inst)
	}
	if inst := describeOutcome("FAILURE", chain.OnFailure); inst != "" {
		parts = append(parts, inst)
	}

	if len(parts) == 0 {
		return ""
	}

	return " — ALSO after your task completes, you MUST trigger the chain: " + strings.Join(parts, "; ")
}

// describeOutcome generates a natural-language instruction for one outcome's
// action list. Returns "" if there are no actions to describe.
func describeOutcome(outcome string, actions ChainActions) string {
	if len(actions) == 0 {
		return ""
	}

	// Filter out actions that just notify edit (events) — those are handled
	// by hooks/CC, not by the agent prompt.
	meaningful := filterMeaningfulActions(actions)
	if len(meaningful) == 0 {
		return ""
	}

	// Single unconditional action — simple instruction
	if len(meaningful) == 1 && len(meaningful[0].Conditions) == 0 {
		a := meaningful[0]
		return fmt.Sprintf("on %s, send: muxcode send %s %s %q --type %s",
			outcome, a.SendTo, a.Action, a.Message, actionType(a))
	}

	// Multiple actions or conditional actions — describe in order
	var descs []string
	for i, a := range meaningful {
		desc := describeAction(a, i == len(meaningful)-1)
		descs = append(descs, desc)
	}

	return fmt.Sprintf("on %s: %s", outcome, strings.Join(descs, "; "))
}

// describeAction generates a description of a single chain action,
// including its conditions if any.
func describeAction(a ChainAction, isLast bool) string {
	cmd := fmt.Sprintf("muxcode send %s %s %q --type %s",
		a.SendTo, a.Action, a.Message, actionType(a))

	if len(a.Conditions) == 0 {
		if isLast {
			return fmt.Sprintf("otherwise send: %s", cmd)
		}
		return fmt.Sprintf("send: %s", cmd)
	}

	condDesc := describeConditions(a.Conditions)
	return fmt.Sprintf("if %s, send: %s", condDesc, cmd)
}

// describeConditions generates a natural-language description of a conditions map.
func describeConditions(conditions map[string]any) string {
	var parts []string
	for key, val := range conditions {
		switch key {
		case "files_match":
			parts = append(parts, fmt.Sprintf("changed files match %q", val))
		case "files_not_match":
			parts = append(parts, fmt.Sprintf("no changed files match %q", val))
		case "branch_match":
			parts = append(parts, fmt.Sprintf("branch matches %q", val))
		case "branch_not_match":
			parts = append(parts, fmt.Sprintf("branch does not match %q", val))
		case "env_set":
			parts = append(parts, fmt.Sprintf("env var %v is set", val))
		case "env_equals":
			if m, ok := val.(map[string]any); ok {
				parts = append(parts, fmt.Sprintf("env var %v equals %q", m["name"], m["value"]))
			}
		case "output_contains":
			parts = append(parts, fmt.Sprintf("output contains %q", val))
		case CondOutputToken:
			parts = append(parts, fmt.Sprintf("output carries token %q", val))
		case "exit_code":
			parts = append(parts, fmt.Sprintf("exit code is %v", val))
		default:
			parts = append(parts, fmt.Sprintf("%s=%v", key, val))
		}
	}
	return strings.Join(parts, " AND ")
}

// filterMeaningfulActions returns actions that are not just edit notifications
// (event-type messages to edit are handled by hooks/CC, not agent prompts).
func filterMeaningfulActions(actions ChainActions) []ChainAction {
	var result []ChainAction
	for _, a := range actions {
		// Skip event notifications to edit — those are for the hook system
		if a.SendTo == "edit" && a.Type == "event" {
			continue
		}
		result = append(result, a)
	}
	return result
}

// actionType returns the action type, defaulting to "request" if empty.
func actionType(a ChainAction) string {
	if a.Type != "" {
		return a.Type
	}
	return "request"
}

// --- LocalProvider ---

// LocalProvider implements the Provider interface for local LLM harness.
type LocalProvider struct{}

func (p *LocalProvider) Name() string { return "local" }
func (p *LocalProvider) ConfigureLaunch(cfg *LaunchConfig, role string) {
	cfg.IsLocal = true
	cfg.HarnessArgs = buildHarnessArgs(role)
}
func (p *LocalProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
	binary := "muxcode"
	args := []string{"agent"}
	args = append(args, cfg.HarnessArgs...)
	if _, err := lookPath("muxcode-llm-harness"); err == nil {
		binary = "muxcode-llm-harness"
		args = cfg.HarnessArgs
	}
	return binary, args
}
func (p *LocalProvider) IsIdle(_, _ string) bool                     { return false }
func (p *LocalProvider) IsAlive(session, role string) bool           { return IsHarnessActive(session, role) }
func (p *LocalProvider) ClassifyPane(_ string) PaneState             { return PaneNotReady }
func (p *LocalProvider) AcceptStartup(_, _ string, _ PaneState) bool { return false }
func (p *LocalProvider) SendWakeUp(_, _ string, _ bool) error        { return nil }
func (p *LocalProvider) Compact(_, _, _ string) error                { return nil }
func (p *LocalProvider) SupportsHooks() bool                         { return false }
func (p *LocalProvider) SelfPollsInbox() bool                        { return false }
func (p *LocalProvider) PaneIsEvidence() bool                        { return true }
func (p *LocalProvider) IdlePromptChar() string                      { return "" }
func (p *LocalProvider) WriteAgentConfig(_ string) error             { return nil }
func (p *LocalProvider) DetectTaskCompletion(_, _, _ string) (bool, bool, string) {
	return false, false, ""
}
