package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// Hook handles the "muxcode hook" subcommand.
// Usage: muxcode hook <bash|scrub|guard|analyze|inbox-poll|stop|prompt-submit|comment-block|record|agy-resolve|normalize>
func Hook(args []string) {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: muxcode hook <bash|scrub|guard|analyze|inbox-poll|stop|prompt-submit|comment-block|record|agy-resolve|normalize>\n")
		os.Exit(1)
	}

	subcmd := args[0]
	switch subcmd {
	case "bash":
		hookBash()
	case "scrub":
		hookScrub()
	case "guard":
		hookGuard()
	case "analyze":
		hookAnalyze()
	case "inbox-poll":
		hookInboxPoll()
	case "stop":
		hookStop()
	case "prompt-submit":
		hookPromptSubmit()
	case "comment-block":
		hookCommentBlock()
	case "record":
		hookRecord()
	case "agy-resolve":
		hookAgyResolve()
	case "normalize":
		hookNormalize()
	default:
		fmt.Fprintf(os.Stderr, "Unknown hook: %s\nAvailable: bash, scrub, guard, analyze, inbox-poll, stop, prompt-submit, comment-block, record, agy-resolve, normalize\n", subcmd)
		os.Exit(1)
	}
}

// hookAgyResolve is agy's PreInvocation and Stop hook: it resolves the role's
// pending run_command calls whose result step is now in the transcript,
// writing each one's history row and firing its chain (bus.ResolveAgyPending);
// at Stop it also drops what is still unresolved. It always answers `{}` with
// exit 0 — valid in both events' strict schemas, injecting nothing and
// blocking no turn — on malformed input and on a panic too.
func hookAgyResolve() {
	defer fmt.Println(bus.AgyEmptyAnswer)
	defer func() { _ = recover() }()
	data, _ := io.ReadAll(os.Stdin)
	session := hookSession()
	if session == "" {
		return
	}
	role := bus.BusRole()
	event, conversation, cwd := bus.AgyTurn(data)
	if cwd != "" {
		_ = os.Chdir(cwd)
	}
	for _, ev := range bus.ResolveAgyPending(session, role, conversation, event == "Stop") {
		runBashChain(session, role, ev)
	}
}

// hookNormalize prints a tool event from any dialect in the Claude shape —
// tool_name and tool_input's file_path, old_string, new_string, content and
// command — so a hook script reads one shape and names no other dialect's
// fields. Input it cannot parse is echoed unchanged.
func hookNormalize() {
	data, _ := io.ReadAll(os.Stdin)
	ev, err := bus.ParseToolEvent(data)
	if err != nil {
		os.Stdout.Write(data)
		return
	}
	out, _ := json.Marshal(map[string]any{"hook_event_name": ev.HookEventName, "tool_name": ev.ToolName, "tool_input": ev.ToolInput})
	fmt.Println(string(out))
}

// hookSession returns the bus session a hook subprocess belongs to, or "" when
// muxcode did not launch it; every subcommand no-ops on "".
//
// It reads the raw BUS_SESSION variable rather than bus.BusSession(), whose
// tmux-name and "default" fallbacks would make a developer's own claude or
// codex a muxcode agent by accident. The project-scope .codex/hooks.json
// (MUX-159) fires for any codex opened in the repo, so without this gate a
// hand-run session would write into a bus directory nobody reads and answer
// Stop and guard decisions meant for an agent.
func hookSession() string {
	return os.Getenv("BUS_SESSION")
}

// hookBash implements the Bash hook (replaces muxcode-bash-hook.sh), registered
// on Claude's PostToolUse and PostToolUseFailure — a non-zero exit arrives only
// on the latter (MUX-204) — and on Codex's PostToolUse.
// Detects build/test/deploy/git commands, writes history, and fires the one
// chain bus.ChainEvent names for the call — none for a bus command, a git or
// deploy-diff call, or a passing test precheck.
// Only fires for providers on the hook road (Claude Code, hook-road Codex).
// Scrape-road providers skip this entirely — they rely on system prompt
// instructions for bus messaging instead of hook-driven chains; the provider
// gate below also protects against a misconfigured hook registration.
func hookBash() {
	data, _ := io.ReadAll(os.Stdin)
	if agyHook(data) {
		defer fmt.Println(bus.AgyEmptyAnswer)
	}
	session := hookSession()
	if session == "" {
		return
	}
	role := bus.BusRole()

	provider := bus.ResolveProvider(role)
	if !provider.SupportsHooks() || len(data) == 0 {
		return
	}

	ev, err := bus.ParseToolEvent(data)
	if err != nil || ev.ToolInput.Command == "" {
		return
	}
	if ev.Dialect == bus.DialectAgy {
		_ = bus.RecordAgyPending(session, role, ev)
		return
	}
	if role == "plan" {
		reportPlanToolEvidence(bus.PlanToolFinish(session, ev))
	}
	runBashChain(session, role, ev)
}

// reportPlanToolEvidence tells plan, on stderr, that a doc write of its was
// not recorded as the graph run's own (MUX-264): the run's next clean-tree
// check would otherwise stop on the file with no hint why. The error is
// already in the lifecycle log.
func reportPlanToolEvidence(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "muxcode: %v\n", err)
	}
}

// runBashChain writes a finished shell call's history row and fires its chain.
// An agy call reaches it only from hookAgyResolve, once its exit code is read.
func runBashChain(session, role string, ev *bus.ToolEvent) {
	result := bus.ProcessBashHook(session, role, ev)
	if result.Chain == "" {
		return
	}
	exitCode := ev.GetExitCode()
	triggerChain(session, role, result.Chain, bus.HookOutcome(exitCode), exitCode, ev.ToolInput.Command, ev.ProvenanceKey(), bus.BuildChainContext(ev))
}

// hookScrub implements the synchronous Claude PostToolUse Bash hook (MUX-203):
// for a PII-sensitive role it answers with the result redacted, so the model
// and transcript never hold the raw text (bus.ClaudeScrubAnswer). It must stay
// registered without "async" — an async hook's answer is ignored — and apart
// from hookBash, whose history and chain work is async on purpose.
func hookScrub() {
	session := hookSession()
	if session == "" {
		return
	}
	role := bus.BusRole()
	if !bus.ConversationScrubRole(session, role) {
		return
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil || len(data) == 0 {
		return
	}
	if answer, ok := bus.ClaudeScrubAnswer(role, data); ok {
		fmt.Println(answer)
	}
}

// triggerChain fires the event chain and analyst notifications.
// This mirrors the logic in cmd/chain.go but called inline.
//
// A graph run that owns this role's work suppresses the chain entirely: the
// chain routes succession off the bash exit code alone, blind to who asked,
// so a graph's build node used to detonate a second ungated build→test→review
// beside the graph's own parked nodes — the chain's test running in whatever
// tree the agent sat in rather than the run's worktree. See
// bus.GraphOwnsRunningSendNode for why the firing role, not the chain's
// target, is the right provenance key. For a test run, ownership recorded as
// the command started counts too (bus.TakeTestRunOrigin): an async hook can
// arrive after the reply closed the node's task, when the live check no
// longer sees the run.
//
// The workflow guard at the top never re-fires a chain already in or past its
// target state. It cannot stop a test run's success, though: ProcessBashHook
// has already moved the workflow to testing before this reads it. What breaks
// the test→review→test loop (MUX-213) is that a test-chain success fires only
// when a request stood behind the run as it started (captured by the guard
// hook before the agent could reply) — a run started by a review reply, a wake
// or a rerun after the reply is logged chain-withheld instead. One request
// stands behind at most one such dispatch (bus.ClaimRequestReview): a second
// run under it is withheld naming the request, and a claim whose dispatch is
// not sent is released (MUX-216). A failure still notifies, so no failing run
// is hidden.
func triggerChain(session, from, eventType, outcome, exitCode, command, toolUseID string, ctx *bus.ChainContext) {
	state := bus.ReadWorkflowState(session).State
	switch eventType {
	case "test":
		if outcome == "success" && (state == bus.StateReviewing || state == bus.StateReviewed) {
			return
		}
	case "build":
		if outcome == "success" && (state == bus.StateTesting || state == bus.StateReviewing || state == bus.StateReviewed) {
			return
		}
	case "deploy":
		if outcome == "success" && (state == bus.StateRunning || state == bus.StateWatching) {
			return
		}
	case "run":
		if outcome == "success" && state == bus.StateWatching {
			return
		}
	}

	origin := bus.TestRunOrigin{Requested: true}
	if eventType == "test" {
		origin = bus.TakeTestRunOrigin(session, from, toolUseID)
	}
	runID, nodeID, owned := bus.GraphOwnsRunningSendNode(session, from)
	if !owned && origin.GraphRun != "" {
		runID, nodeID, owned = origin.GraphRun, origin.GraphNode, true
	}
	if owned {
		bus.LogLifecycle(session, "info", "hook", "chain-suppressed",
			fmt.Sprintf("%s chain not fired — graph run %s owns %s as node %s", eventType, runID, from, nodeID))
		return
	}

	if eventType == "test" && outcome == "success" && !origin.Requested {
		bus.LogChainUnrequested(session, from, command, eventType)
		return
	}

	action := bus.ResolveChain(eventType, outcome, ctx)
	if action == nil {
		return
	}

	spends := eventType == "test" && outcome == "success" && origin.Request != ""
	if spends && !bus.ClaimRequestReview(session, origin.Request) {
		bus.LogChainRequestSpent(session, from, command, eventType, origin.Request)
		return
	}

	message := bus.ExpandMessageWithContext(action.Message, exitCode, command, ctx)
	msg := bus.NewChainRequest(from, eventType, action, message)

	// Atomic dedup check + send under file lock
	sent, err := bus.SendNoCCIfNotDuplicate(session, msg)
	if err != nil || !sent {
		if spends {
			bus.ReleaseRequestReview(session, origin.Request)
		}
		return
	}
	_ = bus.Notify(session, action.SendTo)

	// Workflow: transition on chain outcomes
	switch eventType {
	case "build":
		if outcome == "success" {
			bus.TransitionWorkflow(session, bus.StateTesting, "chain:build:success",
				bus.WithOutcome("build", "success"))
		} else {
			bus.TransitionWorkflow(session, bus.StateBuildFail, "chain:build:failure",
				bus.WithOutcome("build", "failure"))
		}
	case "test":
		if outcome == "success" {
			bus.TransitionWorkflow(session, bus.StateReviewing, "chain:test:success",
				bus.WithOutcome("test", "success"))
		} else {
			bus.TransitionWorkflow(session, bus.StateTestFail, "chain:test:failure",
				bus.WithOutcome("test", "failure"))
		}
	case "deploy":
		if outcome == "success" {
			bus.TransitionWorkflow(session, bus.StateRunning, "chain:deploy:success",
				bus.WithOutcome("deploy", "success"))
		} else {
			bus.TransitionWorkflow(session, bus.StateDeployFail, "chain:deploy:failure",
				bus.WithOutcome("deploy", "failure"))
		}
	case "run":
		if outcome == "success" {
			bus.TransitionWorkflow(session, bus.StateWatching, "chain:run:success",
				bus.WithOutcome("run", "success"))
		} else {
			bus.TransitionWorkflow(session, bus.StateRunFail, "chain:run:failure",
				bus.WithOutcome("run", "failure"))
		}
	case "watch":
		if outcome == "success" {
			bus.TransitionWorkflow(session, bus.StateIdle, "chain:watch:success",
				bus.WithOutcome("watch", "success"))
		} else {
			bus.TransitionWorkflow(session, bus.StateWatchFail, "chain:watch:failure",
				bus.WithOutcome("watch", "failure"))
		}
	}

	// Notify analyst if configured
	if bus.ChainShouldNotifyAnalyst(eventType, outcome) && action.SendTo != "analyze" {
		if analystMsg := analystNotice(eventType, outcome, exitCode, command); analystMsg != "" {
			aMsg := bus.NewMessage(from, "analyze", "event", "notify", analystMsg, "")
			_ = bus.SendNoCC(session, aMsg)
		}
	}

	// Fire event subscriptions (pass context for condition evaluation)
	bus.FireSubscriptions(session, from, eventType, outcome, exitCode, command, ctx)
}

// hookGuard implements the PreToolUse hook: the session and provider gates,
// then bus.GuardDecisionFor's one rule set, then the denial in the provider's
// dialect (FormatGuardBlockFor) with a `guard-denied` lifecycle row naming
// role, tool and reason, so every refusal is attributable — plus a
// `role-write-refused` row naming role, tool and path when the never-author
// guard refused a validation role's write (MUX-157). Every denial is also
// filed for the daemon (bus.RecordGuardDenial), which re-drives or alerts on
// the request it interrupted (MUX-190). Only fires for
// providers on the hook road; scrape-road OpenCode agents use permission.bash
// deny rules in their agent config instead. There is no role gate: the
// inbox-listener rule binds every role, and Atlassian write authority and the
// hook-road evidence rule bind roles that have no delegation rules. An allowed
// Bash call from a hook-road Codex agent of a PII-sensitive role is answered
// with the scrub wrap instead of silence (bus.CodexScrubWrapAnswer, MUX-203).
// An allowed call that would hold the pane in the foreground (a `--watch`, a
// `tail -f`) is warned about, never denied: a `guard-warned` row, and on
// Claude a warn-only answer (bus.BlockingForegroundWarning, MUX-241).
func hookGuard() {
	data, _ := io.ReadAll(os.Stdin)
	if agyHook(data) {
		fmt.Println(agyGuardAnswer(data))
		return
	}

	session := hookSession()
	if session == "" {
		return
	}

	role := bus.BusRole()
	provider := bus.ResolveProvider(role)
	if !provider.SupportsHooks() || len(data) == 0 {
		return
	}

	ev, err := bus.ParseToolEvent(data)
	if err != nil {
		return
	}

	reason, answer := guardEvaluate(session, role, provider, ev)
	if reason == "" && role == "plan" {
		reportPlanToolEvidence(bus.PlanToolStart(session, ev))
	}
	if reason != "" && ev.Dialect == bus.DialectGemini {
		stderr, code := bus.GeminiGuardDeny(reason)
		fmt.Fprintln(os.Stderr, stderr)
		os.Exit(code)
	}
	if answer != "" {
		fmt.Println(answer)
	}
}

// agyGuardAnswer is the guard's one JSON decision for an agy event, exit 0
// always: a deny on a refusal, else an allow — outside a session, on input it
// cannot parse, and on a panic too, since agy runs the tool anyway on any
// other answer (MUX-017 M2). It acts in the agent's working directory, never
// agy's hook directory.
func agyGuardAnswer(data []byte) (answer string) {
	answer = bus.AgyGuardAllow
	defer func() {
		if recover() != nil {
			answer = bus.AgyGuardAllow
		}
	}()
	session := hookSession()
	if session == "" {
		return answer
	}
	role := bus.BusRole()
	provider := bus.ResolveProvider(role)
	ev, err := bus.ParseToolEvent(data)
	if err != nil || !provider.SupportsHooks() {
		return answer
	}
	enterAgentDir(ev)
	if reason, _ := guardEvaluate(session, role, provider, ev); reason != "" {
		return bus.FormatAgyGuardDeny(reason)
	}
	return answer
}

// agyHook reports whether a hook must answer in agy's strict JSON: the payload
// is agy's, or the role runs on agy — so malformed or empty input from agy,
// which carries no dialect to recognise, still gets a valid answer.
func agyHook(data []byte) bool {
	if bus.IsAgyHookPayload(data) {
		return true
	}
	return hookSession() != "" && bus.ResolveProviderCLI(bus.BusRole()) == "agy"
}

// enterAgentDir moves an agy hook into the agent's working directory: agy
// runs hooks in the directory holding hooks.json, and every check that
// resolves a path or reads git must see the agent's.
func enterAgentDir(ev *bus.ToolEvent) {
	if dir := ev.AgyWorkDir(); dir != "" {
		_ = os.Chdir(dir)
	}
}

// guardEvaluate applies the guard to a parsed event. reason is the refusal,
// with its lifecycle rows and filed denial written, or "" when allowed;
// answer is what a Claude or Codex agent is told — the block in its dialect,
// a warn-only answer, or the Codex scrub wrap.
func guardEvaluate(session, role string, provider bus.Provider, ev *bus.ToolEvent) (reason, answer string) {
	if d := bus.GuardDecisionFor(role, ev); d != nil && d.Blocked {
		bus.LogLifecycle(session, "info", "hook", "guard-denied",
			fmt.Sprintf("%s: %s — %s", role, ev.ToolName, firstLine(d.Reason, 160)))
		_ = bus.RecordGuardDenial(session, role, ev.ToolName, d.Reason)
		if d.Path != "" {
			bus.LogLifecycle(session, "warn", "hook", bus.RoleWriteRefusedEvent,
				fmt.Sprintf("%s: %s %s", role, ev.ToolName, firstLine(d.Path, 160)))
		}
		return d.Reason, bus.FormatGuardBlockFor(provider, d.Reason)
	}
	bus.RecordRunProvenance(session, role, ev)
	if command, warning := bus.BlockingForegroundWarning(role, ev); warning != "" {
		bus.LogLifecycle(session, "info", "hook", "guard-warned",
			fmt.Sprintf("%s: %s — blocking foreground command: %s", role, ev.ToolName, firstLine(command, 160)))
		if bus.IsClaudeTUI(provider) {
			return "", bus.FormatGuardWarn(warning)
		}
	}
	if scrub, ok := bus.CodexScrubWrapAnswer(session, role, provider, ev); ok {
		return "", scrub
	}
	return "", ""
}

// firstLine trims s to its first line and at most max runes, for log rows.
func firstLine(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// hookAnalyze implements the PostToolUse Write/Edit hook
// (replaces muxcode-analyze-hook.sh). On Codex it fires for apply_patch, once
// per path the patch names. Only fires for providers on the hook road.
func hookAnalyze() {
	data, _ := io.ReadAll(os.Stdin)
	if agyHook(data) {
		defer fmt.Println(bus.AgyEmptyAnswer)
	}
	session := hookSession()
	if session == "" {
		return
	}

	// Gate: skip for scrape-road providers
	window := bus.BusRole()
	provider := bus.ResolveProvider(window)
	if !provider.SupportsHooks() || len(data) == 0 {
		return
	}

	ev, err := bus.ParseToolEvent(data)
	if err != nil {
		return
	}
	enterAgentDir(ev)
	if window == "plan" {
		reportPlanToolEvidence(bus.PlanToolFinish(session, ev))
	}

	if len(ev.ToolInput.PatchPaths) <= 1 {
		bus.ProcessAnalyzeHook(session, window, ev)
		return
	}
	for _, p := range ev.ToolInput.PatchPaths {
		evp := *ev
		evp.ToolInput.FilePath = p
		bus.ProcessAnalyzeHook(session, window, &evp)
	}
}

// hookCommentBlock implements the PostToolUse Write|Edit hook that enforces the
// code-comments skill's structural rule: rationale lives at the boundary, never
// wedged between statements.
//
// It exists because the skill alone did not hold. Loaded once at session start,
// it sat among thousands of tokens of standing instructions and was not in the
// working set twenty tool calls into writing code — the rule was known and still
// broken. A hook fires whether or not it is remembered, which is the only
// property that matters here.
//
// Only the text the edit introduced is scanned, never the whole file, so an
// author is told about the block they just wrote and never about pre-existing
// ones in a file they merely touched.
func hookCommentBlock() {
	if hookSession() == "" {
		return
	}

	provider := bus.ResolveProvider(bus.BusRole())
	if !provider.SupportsHooks() {
		return
	}

	data, err := io.ReadAll(os.Stdin)
	if err != nil || len(data) == 0 {
		return
	}
	ev, err := bus.ParseToolEvent(data)
	if err != nil {
		return
	}

	// Edit carries the replacement in NewString; Write carries the whole file
	// in Content.
	text := ev.ToolInput.NewString
	if text == "" {
		text = ev.ToolInput.Content
	}

	findings := bus.ScanCommentBlocks(ev.ToolInput.FilePath, text)
	if len(findings) == 0 {
		return
	}

	fmt.Println(bus.FormatGuardBlock(bus.FormatCommentBlockReason(ev.ToolInput.FilePath, findings)))
}

// hookInboxPoll implements the PostToolUse Bash hook for inbox polling
// (replaces muxcode-inbox-poll.sh).
// Only fires for providers that support hooks.
func hookInboxPoll() {
	session := hookSession()
	if session == "" {
		return
	}

	// Only run on the edit window
	window := bus.BusRole()
	if window != "edit" {
		return
	}

	// Gate: skip for non-hook providers
	provider := bus.ResolveProvider(window)
	if !provider.SupportsHooks() {
		return
	}

	data, err := io.ReadAll(os.Stdin)
	if err != nil || len(data) == 0 {
		return
	}

	ev, err := bus.ParseToolEvent(data)
	if err != nil || ev.ToolInput.Command == "" {
		return
	}

	if !bus.ShouldPollInbox(ev.ToolInput.Command) {
		return
	}

	timeoutSec := 120
	if v := os.Getenv("MUXCODE_INBOX_POLL_TIMEOUT"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			timeoutSec = n
		}
	}

	result := bus.PollInbox(session, time.Duration(timeoutSec)*time.Second, 2*time.Second)
	fmt.Println(result)
}

// hookStop implements the Stop hook.
//
// For a self-polling agent (Claude) it keeps the background listener alive
// across turns: when the agent finishes a turn and no `muxcode inbox --poll`
// (or `--wait`) listener is running, it blocks the stop and instructs the
// agent to re-launch the background poll — the single point of reliability
// for Claude delivery under the receipt model.
//
// For a hook-road agent with no listener (Codex, MUX-159) the Stop hook IS
// delivery: a pending request is consumed from inside the agent's own process
// (a true ack receipt) and returned as the block reason, which Codex feeds
// back as the next prompt. Each delivery consumes what it delivers, so the
// continuation's own Stop finds nothing and the agent idles — no
// stop_hook_active guard is needed to bound it.
//
// Registered globally in ~/.claude/settings.json and in the project-scope
// .codex/hooks.json, so it fires for every session of either CLI. It no-ops
// immediately outside a muxcode session (BUS_SESSION unset) and for
// scrape-road providers — matching every other muxcode hook.
//
// MUXCODE_DELIVERY_ACK_DISABLE is the rollback valve that turns the
// receipt/self-poll path off entirely. A relaunch is demanded only when an
// actionable request is actually waiting — otherwise a quiet session becomes
// a relaunch treadmill (see DecideStopHook); a response-only inbox is not
// work waiting on a listener.
func hookStop() {
	session := hookSession()
	if session == "" {
		return
	}
	role := bus.BusRole()

	provider := bus.ResolveProvider(role)
	if !provider.SupportsHooks() {
		return
	}

	// Read the Stop event (best-effort) for the stop_hook_active loop guard.
	stopHookActive := false
	if data, err := io.ReadAll(os.Stdin); err == nil && len(data) > 0 {
		if ev, err := bus.ParseToolEvent(data); err == nil {
			stopHookActive = ev.StopHookActive
		}
	}

	if !provider.SelfPollsInbox() {
		if action := bus.CodexStopDelivery(session, role); action.Block {
			fmt.Println(bus.FormatStopBlock(action.Reason))
		}
		return
	}

	disabled := os.Getenv("MUXCODE_DELIVERY_ACK_DISABLE") != ""
	listenerAlive := bus.IsPolling(session, role) || bus.IsWaiting(session, role)
	inboxPending := bus.HasActionableMessages(session, role)

	action := bus.DecideStopHook(listenerAlive, stopHookActive, disabled, inboxPending)
	if action.Block {
		fmt.Println(bus.FormatStopBlock(action.Reason))
	}
}

// hookPromptSubmit implements the UserPromptSubmit hook for hook-road agents
// without a listener (Codex, MUX-159). The daemon wakes such an agent by
// typing only the fixed sentence; when that prompt is submitted this hook
// consumes the inbox in the agent's own process and returns the messages as
// additional context — never as the prompt itself (MUX-009). Every prompt,
// wake or not, also carries CodexRoleIdentity; the prompt itself is never
// rewritten.
func hookPromptSubmit() {
	session := hookSession()
	if session == "" {
		return
	}
	role := bus.BusRole()

	provider := bus.ResolveProvider(role)
	if !provider.SupportsHooks() || provider.SelfPollsInbox() {
		return
	}

	data, err := io.ReadAll(os.Stdin)
	if err != nil || len(data) == 0 {
		return
	}
	ev, err := bus.ParseToolEvent(data)
	if err != nil {
		return
	}

	context := bus.CodexRoleIdentity(bus.SpawnBaseRole(session, role))
	if delivered, ok := bus.CodexPromptSubmitContext(session, role, ev.Prompt); ok {
		context += "\n\n" + delivered
	}
	fmt.Println(bus.FormatPromptContext(context))
}

// hookRecord appends the raw event to <bus dir>/hook-capture.jsonl — a spike
// aid for recording a CLI's real hook payloads before a road is integrated,
// which is exactly when no provider gate can be trusted, so it has none.
func hookRecord() {
	session := hookSession()
	if session == "" {
		return
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil || len(data) == 0 {
		return
	}
	path := filepath.Join(bus.BusDir(session), "hook-capture.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(bytes.TrimRight(data, "\n"), '\n'))
}
