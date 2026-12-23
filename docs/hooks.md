# Hooks

## Overview

Muxcode uses Claude Code's hook system to integrate the AI agent with tmux and neovim. Hooks run before or after tool execution, receiving the tool event as JSON on stdin. Most hooks are implemented as subcommands of `muxcode hook` (Go binary); two remain as shell scripts for tmux/vim timing-sensitive operations.

Most hooks are **async** — they do not block the AI agent from continuing. Three are sync: `hook guard` (rejects prohibited commands before they run), `hook stop` (can block a turn's stop to re-launch the inbox listener), and `hook comment-block` (its PostToolUse block decision must reach the model).

**Provider gating**: hooks fire for providers whose `SupportsHooks()` is true — **Claude Code always, and Codex CLI on the hook road** ([MUX-159](requirements/completed/MUX-159-codex-hooks-provider.md)), which is on by default for an eligible codex (≥ 0.153, `[features] hooks` not disabled); `MUXCODE_CODEX_HOOKS=0` or `MUXCODE_{ROLE}_CODEX_HOOKS=0` opts a session or role out (see [Configuration](configuration.md#codex-hooks)). Codex ships the same event vocabulary (verified 2026-09-08 on the installed `codex-cli 0.153.4`: `SessionStart`/`SessionEnd`, `PreToolUse`/`PostToolUse`/`PermissionRequest`, `UserPromptSubmit`, `Stop`/`Interrupt`, `SubagentStart`/`SubagentStop`, `PreCompact`/`PostCompact`), configured in `<repo>/.codex/hooks.json`, which `PrepareCodexHooks` (`bus/codex_hooks.go`) writes before every codex launch from `CodexHooksTemplate()` — see [Codex hooks](#codex-hooks). OpenCode, scrape-road Codex, and local LLM agents skip hook processing entirely — the hook functions (`hookBash`, `hookGuard`, `hookAnalyze`, `hookInboxPoll`, `hookStop`, `hookCommentBlock`) exit early when the provider is non-hook. For non-hook agents, three layers replace hooks: (1) role-specific manual bus messaging instructions in the system prompt, (2) agent body text adaptation (OpenCode: `adaptBodyForNonHookProvider()`, Codex CLI: shared `.codex/AGENTS.md`) that rewrites hook chain references to manual commands, (3) `CheckSendPolicy()` bypass that allows non-hook agents to send chain messages (build→test, test→review) that would be blocked for hook agents where chains fire automatically.

**Three capabilities, not one flag.** Until MUX-159 `SupportsHooks()` answered four different questions at 44 call sites, so it could not be flipped for Codex without also claiming a `❯` prompt and a background listener it does not have. The `Provider` interface (`bus/provider.go`) now separates them, and each site asks the one it needs:

| Question | Gate | Claude | Codex (hook road) | Codex (scrape road), OpenCode, local | Sites |
|----------|------|--------|-------------------|--------------------------------------|-------|
| Do chains, guards and console history fire from hooks — so the prompt carries no chain text and `CheckSendPolicy` grants no bypass? | `SupportsHooks()` | yes | yes | no | `prompt.go` manual-messaging block and send restrictions, `profile.go` `CheckSendPolicy`, every `cmd/hook.go` subcommand |
| Does a background listener wait on the inbox, the agent's own `muxcode inbox` consuming and acking (MUX-255)? | `SelfPollsInbox()` | yes | **no** | no | `prompt.go` protocol text, `notify.go` `Notify`/`SendWakeUpWithText`, `daemon.go` `checkIdleAgents`/`listenerless`/`checkPollHealth` recovery and the force-respond pane gate, `reload.go` `wakeAfterReload`, `mode.go`, `launcher.go` startup wake |
| Is the pane the only evidence of completion and edits? | `PaneIsEvidence()` | no | **no** | yes | `daemon.go` `checkNonHookTasks`, `checkNonHookEdits`, `checkStuckProviders`, `checkIdleTaskCompletion` |
| Is this the Claude TUI (slash commands, `❯` prompt, permission model, `--agent` argv)? | `IsClaudeTUI(p)` | yes | no | no | `prompt.go` compact text, `launch.go` `refuseWithoutDefinition`, `definition_watchdog.go`, `reload.go` exit sequence, `notify.go` `HasPendingInput`/`ClearParkedInput`, `daemon.go` `checkParkedInput`/`checkPaneSweep`/`checkStuckPermissions`, `timetrack.go` |
| Does an idle-prompt glyph exist to watch for? | `IdlePromptChar() != ""` | yes | no | no | `daemon.go` `checkActiveWatchdog` |

A hook-road codex agent is therefore *hooks yes, self-poll no, scrape no*: chains and guards fire deterministically, delivery rides the `Stop` and `UserPromptSubmit` hooks instead of a listener, and nothing about it is inferred from the pane.

## Hook Configuration

Hooks are configured in `.claude/settings.json` in your project:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "muxcode hook guard"}]
      },
      {
        "matcher": "Write|Edit|NotebookEdit",
        "hooks": [{"type": "command", "command": "muxcode-preview-hook.sh", "async": true}]
      },
      {
        "matcher": "Read|Bash|Grep|Glob",
        "hooks": [{"type": "command", "command": "muxcode-diff-cleanup.sh", "async": true}]
      }
    ],
    "PostToolUse": [
      {
        "matcher": "Write|Edit|NotebookEdit",
        "hooks": [{"type": "command", "command": "muxcode hook analyze", "async": true}]
      },
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "muxcode hook bash", "async": true}]
      },
      {
        "matcher": "Write|Edit",
        "hooks": [{"type": "command", "command": "muxcode hook comment-block"}]
      }
    ],
    "PostToolUseFailure": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "muxcode hook bash", "async": true}]
      }
    ],
    "Stop": [
      {
        "hooks": [{"type": "command", "command": "muxcode hook stop"}]
      }
    ]
  }
}
```

One Claude hook is deliberately **not** in that file: PII-sensitive roles (`api`, `run`, `runner`, `watch`) also get a **synchronous** `muxcode hook scrub` on `PostToolUse`/`Bash`, passed per launch by `--settings` (`ClaudeScrubSettings`), which adds to the user's hooks rather than replacing them (verified on claude 2.1.293). It answers `updatedToolOutput` with the `ScrubForRole` text under the `PIIScrubNotice`, so the model reads the redacted result — for a command that exits 0; a non-zero exit fires `PostToolUseFailure`, which cannot replace a result ([MUX-203](requirements/completed/MUX-203-sensitive-role-conversation-is-never-scrubbed.md)).

You can copy a pre-configured template:
```bash
cp ~/.config/muxcode/settings.json .claude/settings.json
```

**Existing installs and new hooks.** Claude reads these hooks from `~/.claude/settings.json`, and one helper keeps an existing file current on every road: `scripts/merge-claude-settings.sh [--upgrade] <muxcode-settings> <claude-settings>` merges muxcode's hooks and permissions idempotently — `jq` runs the merge, `python3` is the fallback (pinned to identical results by `scripts/test-claude-settings-merge.sh`), and with neither tool it skips with a note. `./install.sh` creates the file when it is missing and otherwise merges through the helper. `make install` — which `./build.sh` and `muxcode upgrade` run — calls it with `--upgrade` on `CLAUDE_SETTINGS` (default `~/.claude/settings.json`), so a hook added upstream, such as `PostToolUseFailure` from [MUX-204](requirements/completed/MUX-204-claude-failing-bash-calls-never-reach-hook-bash.md), reaches an install that predates it on the next build or upgrade. `--upgrade` **never opts a user in**: a missing file is skipped (the merge never creates one), and a file carrying no muxcode hook is left alone, since that user declined Claude at install; the file is rewritten only on a semantic change, after a backup to `settings.json.pre-muxcode`, keeping its mode. A merge or write failure never fails the install — `make install` prints a warning naming `./install.sh` and continues. Before PR 160 only `install.sh` merged, so an upgraded install never received the failure hook until the installer was re-run.

## Codex hooks

Codex agents on the hook road ([MUX-159](requirements/completed/MUX-159-codex-hooks-provider.md)) get their hooks from `<repo>/.codex/hooks.json`, not `.claude/settings.json`, and nothing is installed by hand: `PrepareCodexHooks` (`bus/codex_hooks.go`) runs from `ConfigureLaunch`/`WriteAgentConfig` before every codex launch — env opt-out check → eligibility → atomic write → sha256 marker under `BusDir()/codex-hooks/<role>.sha256`. The file is gitignored beside `.codex/AGENTS.md`.

| Codex event | Matcher | Handler | Answer shape |
|-------------|---------|---------|--------------|
| `PreToolUse` | `Bash\|apply_patch` | `muxcode hook guard` | `hookSpecificOutput.permissionDecision: "deny"` + `permissionDecisionReason` (`FormatCodexGuardDeny`); silence allows — except an allowed `Bash` call from a PII-sensitive role, which is answered `permissionDecision: "allow"` + `updatedInput.command` = the scrub wrap (`CodexScrubWrapAnswer`, [MUX-203](requirements/completed/MUX-203-sensitive-role-conversation-is-never-scrubbed.md)): `WrapForScrub` pipes the command's stdout and stderr through `muxcode pii-scrub --role <base role>` before Codex reads them, keeps the command's exit code, exits 125 when the scrubber fails, and `ParseToolEvent` unwraps it for history and chains |
| `PostToolUse` | `Bash` | `muxcode hook bash` | none — writes the console-history row with the real exit code and fires the chain |
| `PostToolUse` | `apply_patch` | `muxcode hook analyze` | none — one analyze trigger per path the patch names |
| `Stop` | — | `muxcode hook stop` | `{"decision":"block","reason":…}` when an actionable request is pending (`CodexStopDelivery`); nothing otherwise |
| `UserPromptSubmit` | — | `muxcode hook prompt-submit` | `hookSpecificOutput.additionalContext` carrying the inbox when the prompt is the fixed wake sentence (`CodexPromptSubmitContext`); any other prompt passes untouched |

**Payload dialect.** One parser, two dialects: `ParseToolEvent` accepts Codex's shapes beside Claude's (`bus/hook_codex.go`; live-captured fixtures under `bus/testdata/codex-hooks/`). Two differences matter. `apply_patch` arrives as the whole patch text in `tool_input.command`, so `normalizeCodex` fills `Patch`, `PatchPaths` (every `*** Add/Update/Delete File:` path) and `FilePath`. And **`PostToolUse` for `Bash` carries no exit code** — `tool_response` is a bare string of stdout — so `GetExitCode()` reads the real status from the rollout transcript named by `transcript_path`: the `item_completed` record whose `payload.item.id` equals the hook's `tool_use_id` (`CodexExitCodeFromTranscript`, six 250 ms retries because the record can land after the hook fires). No transcript → `""` = unknown, never the Claude default `0`; an `apply_patch` response carries an `Exit code: N` line and is read from that. A history row written this way is authoritative for graph routing (`deriveSendOutcome`): a passing codex build routes `success` and a failing one `failure`, never an unverified hold.

**Delivery without a listener.** A codex TUI cannot keep `muxcode inbox --poll --loop` alive in the background, so the hook road delivers at three moments: (1) **turn end** — `hook stop` consumes any pending actionable request, writes a true `acked` receipt (`ConsumeInboxForHook`) and blocks the stop with the messages plus one reply instruction as `reason`, which Codex takes as its next prompt; (2) **idle** — `SendWakeUp` types the fixed sentence `You have new messages` and nothing else — no payload, no reminder wrapping, no consume (`injectWakeSentence`); (3) **the sentence is submitted** — `hook prompt-submit` consumes, writes receipts and returns the messages as `additionalContext`. A `type: response` is never typed into the pane as a prompt, which is the [MUX-009](requirements/completed/MUX-009-response-echo-chain-retrigger.md) echo closed at its root; self-addressed and chrome payloads are dropped at consume. The consume-side drop is the second line: at `Send`, `isLoopingSelfSend` (`bus/inbox.go`) refuses every self-addressed message except the launch-time bootstrap, and since 2026-09-09 that exemption is keyed on **type and action** (`isStartupBootstrap`: `request:startup` only) — a codex test agent that answered its bootstrap with `--reply-to` had its `response:startup` ride the action-only exemption back into its own inbox and acknowledged its own acknowledgement every 5 s, an echo `DetectMessageLoop` alerted on but, being alert-only, could not stop ([MUX-169](requirements/completed/MUX-169-startup-self-reply-echo-loop.md)).

**Trust.** Codex runs only hooks it trusts (hash-persisted, reviewed via `/hooks`). muxcode wrote the file, so `BuildExecArgs` passes `--dangerously-bypass-hook-trust` — but **only while the file on disk hashes to the recorded marker** (`CodexHooksTrusted`). A mismatch is `ErrCodexHooksTampered`: the launcher refuses (`refuseTamperedCodexHooks`, lifecycle `codex-hooks-tampered`) rather than trust a handler an agent appended. A `hooks.json` muxcode did not write is left alone and the role stays on the scrape road. Codex's own trust store was not created under the bypass flag on 0.153.4 and its format is undocumented, so pre-seeding it stays open (spec Decision 2).

**Outside a session.** Every `muxcode hook` subcommand is a no-op unless the raw `BUS_SESSION` variable is set (`hookSession()` in `cmd/hook.go` — deliberately not `bus.BusSession()`, whose fallbacks would resolve a session for a developer's own codex in this repo).

**Eligibility and fallback.** `CodexHooksEligible` requires `codex --version` ≥ `CodexHooksMinVersion` (`0.153.0`) and no `[features] hooks = false` in `.codex/config.toml` or `$CODEX_HOME/config.toml`; an ineligible codex logs `codex-hooks-unavailable` with the reason and runs the scrape road byte-for-byte as before (`TestCodexHooks_ScrapeRoadUnchanged`). Rollout: opt-in at hand-off (`codexHooksDefault = false`), **flipped to on 2026-09-09 00:10** once the live section of `scripts/test-codex-hooks.sh` went green on a real codex (7/7, hermetic 37/37); the env variables are now the opt-out.

## Hook Descriptions

### hook guard (edit guard)

**Command:** `muxcode hook guard`
**Phase:** PreToolUse
**Trigger:** Bash
**Mode:** sync (blocks tool execution)
**Window:** every role — edit for the delegation rules; build, test and deploy for the hook-road evidence rule below; build, test and review for the never-author rule below; any role with an Atlassian authority limit; and all of them for the inbox-listener rule below (there is no role gate in `hookGuard` since 2026-09-22)

Blocks prohibited commands in the edit window (build, test, deploy, git commands) and returns delegation instructions. It runs before the tool executes and can reject the command (`hook stop` and `hook comment-block` are the other sync hooks).

**What it blocks:**
- Build commands: `./build.sh`, `make`, `go build`, `pnpm build`, `cargo build`
- Test commands: `./test.sh`, `go test`, `jest`, `pytest`
- Deploy commands: `cdk`, `terraform`, `pulumi`
- Git commands: all `git` subcommands
- Log tailing: `tail -f`, `aws logs`, `kubectl logs`, `docker logs`

When a command is blocked, the hook returns a rejection with instructions to delegate via the message bus instead.

**How rules match.** `checkAgainstRules` (`bus/hook.go`) strips one leading `cd <path> &&` and any leading `VAR=value` assignments, then matches each rule by prefix. That is the whole matcher for ordinary rules (build, test, git, deploy, …); nothing parses the shell.

A rule with an `except` list (today only plan's `gh ` rule) is carved out only when `exceptApplies` holds, judged on the **original** text rather than the cd-stripped form:

| Step | Condition | Refused example |
|------|-----------|-----------------|
| 1 | An optional leading `cd <path> &&` whose cd part has no `;`, `\|`, `&`, backtick, `$`, `<`, `>`, newline, CR, tab, VT, FF, quote, backslash or parenthesis | `cd "$(gh pr merge 1)" && gh issue list` |
| 2 | The rest has none of `;`, `\|`, `&`, backtick, `$`, `<`, `>`, newline, CR, tab, VT or FF **anywhere**, quoted or not | `gh issue list; gh pr merge 1`, `gh issue list > /tmp/x`, `gh issue list $(gh pr merge 1)` |
| 3 | The rest starts with a carve-out verb (`gh issue list`, …); arguments may be quoted | `gh pr merge 1` |

A line that fails any step does not take the carve-out and falls through to the rule itself, which blocks it if it starts with `gh `. The carve-out therefore never admits more than the plain `gh issue …` line it names.

**Known gaps — an accepted limit (user decision, 2026-11-24, [MUX-197](requirements/completed/MUX-197-guard-and-allowlist-bypassable-by-command-shape.md)).** The guard is a **delegation nudge, not a security boundary**: it stops an agent that reaches for the wrong command by habit, and does not stop one that works around it. Prefix matching is a denylist over arbitrary shell, and these shapes run a command the role must delegate without matching a rule, `gh ` included:

| Shape | Example |
|-------|---------|
| Wrapper | `env gh pr merge 1`, `command gh …`, `timeout 30 gh …`, `xargs gh …`, `bash -c "gh pr merge 1"`, `env -S 'gh pr merge 1'` |
| Path to the binary | `/opt/homebrew/bin/gh pr merge 1` |
| Later statement | `ls; gh pr merge 1`, `(ls; gh pr merge 1)`, `X=$(gh pr merge 1) ls` |
| Whitespace | a tab for the space; `git  commit` evades plan's per-verb git rules (edit's blanket `git ` prefix still catches it) |
| Obfuscated program word | `$'\x67h' pr merge 1`, `{gh,} pr merge 1`, `/usr/bin/g? pr merge 1` |

No matcher change closes them: a real shell parser is ruled out by the stdlib-only rule, and a partial one kept failing review. The boundary is the runtime authority checks — `CheckCommitAuthority`, `CheckAtlassianAuthority`, gate authority — which hold for bus-routed mutations. **The accepted cost:** a direct `git` or `gh` call by edit or plan that slips past the guard meets none of them. Every shape above is pinned as an accepted gap by `TestGuardShapeGapsAccepted` (`bus/command_shape_test.go`), so a matcher change that closes one shows up as a changed expectation. The local-LLM tool-profile allowlist no longer shares the gap: it admits plain commands only (see [Agents](agents.md#tool-profiles)).

**Plan guard rules.** Plan's window has its own rule list (`planGuardRules`, `bus/hook.go`): git mutations, builds, tests, deploys, AWS commands, log tailing and polling loops are blocked, and so is `gh` — **except** the GitHub issue verbs plan owns. A `guardRule` can carry an `except` list; a command matching one is carved out of that rule and falls through to the later rules. The `gh ` rule's `except` is `planGitHubIssueVerbs` — `gh issue create`, `edit`, `delete`, `close`, `reopen`, `comment`, `view`, `list`, `status`. Any other `gh` command (PRs, releases, `gh api`) is still refused with a pointer to the commit agent. The git-mutation rule's `except` is `planGitBranchReads` — `git branch --show-current`, `--list`, `--all --list` and `-a --list` — because graph templates ask plan for the current branch and a story's branches; these are git's read modes, and git refuses a second mode such as `-d` or `-m` beside one. Every other `git branch` form stays blocked, a bare `git branch` included. **Only a plain line qualifies** (`exceptApplies`, above): a line with a chain, redirect, substitution or `$` never takes the carve-out and falls through to the prefix rule — rules match on prefix, and `gh issue list; gh pr merge 1` would otherwise ride the issue exception past the block. The guard cannot tell who asked, so the rule that issue writes happen only on a user request relayed from edit lives in `agents/planner.md`, not here.

**Hook-road evidence rule (build, test, deploy).** `CheckEvidenceGuard` (`bus/evidence_guard.go`) runs after the delegation rules and denies a Bash call that bundles a build, test or deploy statement with anything else, or backgrounds it. The reason is mechanical: `hook bash` classifies a call by its **first** statement (`ClassifyCommand`, the same patterns as `MUXCODE_BUILD_PATTERNS` and friends) and records the exit code of its **last**, so a call describes the build only when the build is the whole call. On 2026-09-09 00:28 a codex build agent answered a `spec-to-pr` build node with one call — three `muxcode send … --type response` acks, `./build.sh`, then a hand-typed build-result — which classified as a bus command: no exit-code row, no build→test chain, and the graph parked on an unverified hold for a build that had passed. Prompt text is advice; this is the enforcement.

| Shape | Verdict |
|-------|---------|
| `./build.sh`, `./build.sh 2>&1`, `./build.sh >/tmp/build.log 2>&1`, `./build.sh 0<&0`, `bash ./build.sh`, `make 2>&1` | allowed — one statement; redirections (`2>&1`, `0<&0`, `&>`, `>\|`) are not statements — an input-fd duplication is not a trailing `&` (the 2026-09-09 01:18 review's should-fix) |
| `cd tools/muxcode && go build ./...`, `GOFLAGS=-mod=mod go build ./...` | allowed — a leading `cd … &&` or env assignment is the prefix `stripCommandPrefix` already ignores for classification |
| `muxcode send … ; ./build.sh`, `./build.sh && go vet ./...`, `./test.sh; echo EXIT=$?`, `cdk deploy --all \|\| echo failed` | denied — chained (`;`, `&&`, `\|\|`, newline) |
| `./build.sh 2>&1 \| tail -20`, `go test ./... \| tee log` | denied — piped: the call exits with `tail`'s status, so a failing build would record success |
| `./build.sh &` | denied — backgrounded: the call returns at launch, so the hook would record the launch, not the result |
| `cd /tmp; ./build.sh` | denied — a `cd` joined by `;` is not the exempt prefix |
| `muxcode send … ; muxcode log build … --exit-code 0`, `gofmt -l . ; ls` | allowed — a compound with no build/test/deploy statement is not the rule's business (the definitions' own log-and-report sequence is one) |

The denial (Claude `decision: block`, Codex `permissionDecision: deny`) names the statement and how many others it is bundled with, says to run it alone — a leading `cd … &&` or env assignment is fine, a pipe or `;`/`&&` chain is not — and to send acks or reports in a separate call; a `guard-denied` lifecycle row names role, tool and reason. Scope is `HasEvidenceGuard`: build, test and deploy only — edit and plan are denied those commands outright by their delegation rules, and run's verdict is the whole call's exit code by design. `agents/code-builder.md` and `agents/test-runner.md` state the rule in their sequences (test-runner's old `go vet … && go test …` fallback was itself a compound; vet is now its own call, a [precheck](#hook-bash-bash-hook)). Both providers, one rule; the agent's own reply still closes the node. Covered by `bus/evidence_guard_test.go` (the splitter is `parseShellStatements`; `0<&0` has a foreground/background pair) and two hermetic cases in `scripts/test-codex-hooks.sh` (floor 37 → 39, run 39/39 on 2026-09-09 01:15).

**A denial on an in-flight request is acted on.** A denied agent may simply end its turn, with its request already consumed and receipted: on 2026-09-23 a codex build agent's bundled `./build.sh` was refused and the graph node that dispatched it waited out its clock, naming the clock ([MUX-190](requirements/completed/MUX-190-codex-agent-drops-a-consumed-request-after-a-guard-denial.md)). So beside its `guard-denied` row, `hookGuard` files every denial — from any guard rule — bound to the requests it interrupted (`bus.RecordGuardDenial`, `bus/guard_denial.go`): in flight on the denied role, not expired and, with delivery acknowledgement on, received. A denial that interrupted nothing files nothing. The daemon acts on each such task once per poll (`checkGuardDenials` → `ProcessGuardDenials`):

| Situation | Action | Lifecycle row |
|-----------|--------|---------------|
| First denial, pane idle, provider polls its own inbox (Claude) | One re-drive of the request, its text carrying the guard's reason | `guard-denied-redrive` |
| First denial, pane working | Nothing typed; edit is alerted once the pane has then read idle for 10 s continuously with the task unanswered — an answer inside that grace alerts nothing | `guard-denied-redrive-deferred`, then `guard-denied-alert` |
| The re-drive cannot be delivered — **a Codex or OpenCode pane**, since the re-drive road needs a provider that polls its own inbox | One alert to edit naming the task and, for a graph dispatch, the run and node | `guard-denied-alert` |
| A second denial on the same task | No second re-drive; one alert to edit | `guard-denied-alert` |
| The task was answered or expired before the daemon looked | Recorded only | `guard-denied-annotated` |

A denied task's re-drive belongs to the guard road alone: `GuardDenialOwns` makes `RedriveTask`, the force-redrive batch and the stall watchdog leave it (`redrive-withheld-guard-denied`), so it is re-driven at most once after its first denial, by any road — a stall re-drive from before the denial is not counted. The state is on disk under `guard-denials/`, so a daemon restart keeps it. A graph send node's output is prefixed `[guard-denied <role> <tool>: <reason>]` (`GuardDenialNote`) whether the task is answered, expires or hits the node's timeout, so a failure names the refusal rather than the clock.

Not covered: the re-drive rescues Claude roles only — the Codex agent the incident was about gets the alert and the node record — and a scrape-road Codex agent runs no `hook guard`, so no denial is filed for it. Covered by `bus/guard_denial_test.go` and `scripts/test-guard-denied-redrive.sh`.

**Never-author rule (build, test, review).** The validation roles verify work and never author it ([MUX-157](requirements/completed/MUX-157-role-boundary-an-agent-can-ignore.md)): on 2026-09-08 the test agent wrote source for an hour against a prose rule, a halt and a reload, and certified its own changes. `validationRoles` (`bus/source_write_guard.go`) is build, test and review — the user's decision of 2026-11-24; watch and analyze are not guarded. `hookGuard` has no role gate, so every hook-road event reaches `GuardDecisionFor`, which applies the rule on both of a write's roads:

| Road | Check | What it reads |
|------|-------|---------------|
| File tools | `CheckSourceWriteGuard(role, path)` on every path — the one Claude `Write`/`Edit`/`NotebookEdit` path, or each path a Codex `apply_patch` names — beside `CheckDocFileGuard` | The path **literally**: no quote removal, `~` expansion or `$var` reading, so `$source.go` names a file of exactly that name |
| Shell | `CheckSourceShellWriteGuard(role, command)`, in the Bash checks after the history-file guard and before the evidence rule | The files an in-place writer rewrites — `sed`/`perl -i` (BSD `-i ''` included), `gofmt`/`goimports`/`gofumpt -w`, any `--fix`/`--write` (no operand means the working directory) — and every redirect and `tee` target. Quotes and `~` are normalized once (`shellTargetPath`), and each target goes through the same path check |

**Source** is any path inside the checkout — the nearest `.git` above the hook's working directory, symlinks resolved on both sides. Two things are exempt: everything outside the checkout (`/tmp`, `/dev`, caches, home), and the role's own output (`roleOutputDirs`: build's `bin/`). What `./build.sh` and `./test.sh` write is written by child processes (`go`, `make`, `install`), which no PreToolUse guard sees, so neither needs an exemption.

| Call | Verdict |
|------|---------|
| test `Write` to `tools/muxcode/bus/x.go`; a build `apply_patch` naming a source file; review `Edit` of `src/app.ts` | denied — source in the checkout |
| test `gofmt -w bus/x.go`; build `sed -i 's/a/b/' main.go`; `gofmt -w /tmp/a.go bus/x.go` | denied — the refusal names the file, not the command |
| build `Write` to `bin/muxcode`; build `gofmt -w bin/generated.go` | allowed — build's own output |
| review `Write` to `/tmp/muxcode-review-1.txt`; `./test.sh > /tmp/muxcode-test.out 2>&1`; `sed -i … /tmp/x` | allowed — outside the checkout |
| `cat > "$tmpfile" <<'EOF' …` | allowed — a `$var` target cannot be resolved here |
| edit's `Write`, plan's `docs/` `Write`, a watch or analyze `Write` | not this rule's business |

The denial reads `BLOCKED: the <role> agent validates and never authors — <path> is source in this checkout` and names `muxcode send edit` as the delegation. `hookGuard` writes a warn-level `role-write-refused` lifecycle row naming role, tool and path, beside the usual `guard-denied`.

**Not covered — stated so the rule is not read as more than it is:**

- **Scrape-road Codex** (`MUXCODE_CODEX_HOOKS=0`, or an ineligible codex) runs no hook, and Codex runs unsandboxed by default since 2026-11-02, so nothing examines its writes.
- **Command shape.** A write the shapes do not recognise passes: an interpreter writing a file, a `$var` redirect target, a formatter that writes by default (`black`, `ruff format`, `cargo fmt` without `--check`), `go mod tidy`, `go generate`. This is the limit [MUX-197](requirements/completed/MUX-197-guard-and-allowlist-bypassable-by-command-shape.md) records, which the user accepted for edit and plan on 2026-11-24: the guard is a nudge against the habitual wrong command, not a boundary against an agent working around it. The file tools carry a path and are refused outright.

OpenCode runs no PreToolUse guard and carries the rule as permission rules instead: the profiles carry the shell shapes as `DenyTools` and a path-aware `edit:` map (`openCodeSourceEditRules`: `"*": deny`, `"/*": allow`, `bin/*` for build; last match wins) — see [Agents](agents.md#agent-permissions). Covered by `bus/role_write_guard_test.go` and the `apply_patch` cases in `TestGuardDecisionFor_CodexPayloads`.

**Inbox-listener rule (every role).** `CheckListenerGuard` (`bus/listener_guard.go`) is the last check in `GuardDecisionFor` and denies any Bash call in which `muxcode inbox --poll`/`--loop` (either dash form, any path to the binary) is not the bare, lone statement. The harness backgrounds the listener itself (`run_in_background`) and returns each message as the call's output; a listener detached or redirected by the agent consumes messages into output nobody reads while receipts record them `acked` by the role — the [MUX-156](requirements/completed/MUX-156-orphaned-inbox-listener-consumes-into-the-void.md) failure, made on purpose. On 2026-09-22 10:09:22 (session `muxcode`) watch ran `nohup muxcode inbox --poll --loop > /tmp/watch-listener.log 2>&1 & disown; sleep 1; ps aux | grep …`; pid 19757 had `PPID=1` (launchd) within a second, carrying `AGENT_ROLE=watch BUS_SESSION=muxcode`. edit verified ownership (role and session from the narrow `ps eww -p` form) and killed it; watch's inbox was empty, so nothing was lost — that time. The guard refuses the orphan an agent makes on purpose; one made any other way now ends itself — a listener whose parent process is gone exits before reading the inbox and logs `listener-orphan-exit` (see [`muxcode inbox`](agent-bus.md#muxcode-inbox)).

Detection follows **command position**. `shellWords` splits the statement (quoted spans stay one word; each parenthesis and each redirection operator with its fd prefix is a word of its own, so `--poll)` cannot hide a flag and `2>err>log` cannot hide a stdout redirect behind a stderr one), then `commandStart` peels env assignments, the grouping words `(` and `{`, and the wrapper commands `nohup`, `setsid`, `env`, `timeout`/`gtimeout`, `nice`, `command`, `exec`, `time`, `caffeinate`, `stdbuf`, `sudo` together with the option and numeric words they take (`timeout 600`, `nice -n 10`). The word left is what the statement executes. If it is `muxcode inbox` carrying `--poll`/`--loop` (either dash form, `--poll=600` included, any path to the binary), a listener is found — bare only if no wrapper was peeled and stdout is not redirected. If it is `eval`, its arguments are re-parsed as a command; if it is a shell (`sh`, `bash`, `zsh`, `dash`, `ksh`), the string after its `-c` (or `-lc`) is. A listener found either of those ways is never bare. **Every other argument is data** — `echo`'s, `grep -c`'s pattern, a bus message quoting the form — and a listener named there starts nothing. A stdout redirect is judged per operator token: `>`, `>>`, `1>`, `&>`, `>|`, `>&` deny; `2>file` and `2>&1` alone do not.

| Shape | Verdict |
|-------|---------|
| `muxcode inbox --poll --loop`, `muxcode inbox -poll 600 -loop`, `muxcode inbox --poll=600 --loop`, `./bin/muxcode inbox --loop 2>&1`, `~/.local/bin/muxcode inbox --poll --loop 2>/tmp/err` | allowed — bare; a stderr-only redirect leaves stdout with the call |
| `cd repo && muxcode inbox --poll --loop`, `MUXCODE_INBOX_POLL_TIMEOUT=600 muxcode inbox --poll --loop`, `MUXCODE_X="a b" muxcode inbox --poll --loop` | allowed — the `dropLeadingCd` prefix (shared with the evidence rule) and env assignments are peeled without counting as a wrapper |
| `nohup muxcode inbox --poll --loop`, `setsid muxcode inbox …`, `env muxcode inbox …`, `timeout 600 muxcode inbox …`, `nice -n 10 muxcode inbox …`, `(muxcode inbox --poll --loop)`, `{ muxcode inbox --poll --loop; } &`, `cd /repo && nohup muxcode inbox …` | denied — a wrapper or grouping word was peeled to reach the listener, so it is found but not bare |
| `sh -c 'muxcode inbox --poll --loop' &`, `bash -lc 'muxcode inbox --poll --loop'`, `bash -c "nohup muxcode inbox --poll --loop &"`, `eval 'muxcode inbox --poll --loop &'`, `eval muxcode inbox --poll --loop` | denied — the string a shell's `-c` or `eval` runs is a command and it runs a listener |
| `muxcode inbox --poll --loop &`, `… & disown`, `(muxcode inbox --poll --loop &)`, `(muxcode inbox --poll) &` | denied — backgrounded by the shell, not the harness |
| `muxcode inbox --poll --loop > /tmp/l.log`, `… >> log 2>&1`, `… 1>/dev/null`, `… &>log`, `… >\| log`, `… >&2`, `muxcode inbox --loop>/tmp/l`, `… 2>/tmp/err>/tmp/log` | denied — stdout redirected away from the call's output; `>&2` moves stdout to stderr, and a stderr operator cannot hide a stdout one behind it |
| `muxcode inbox --poll --loop \| tee log`, `… ; echo started`, `echo start && muxcode inbox --poll --loop` | denied — piped or bundled with any other statement |
| `echo muxcode inbox --poll --loop &`, `rg -c "muxcode inbox --poll" docs/`, `grep -c "muxcode inbox --poll" /tmp/watch-listener.log`, `ps aux \| grep -i "muxcode inbox --poll"`, `muxcode send edit notify "watch ran nohup muxcode inbox --poll --loop & disown"`, `muxcode send edit notify eval "muxcode inbox --poll --loop &"`, `muxcode memory write "listener" "never run muxcode inbox --poll --loop > log &"` | allowed — the executed word is `echo`, `rg`, `grep`, `ps` or `muxcode send`/`memory`; the listener, and even `eval`, appear only as that command's data |
| `muxcode inbox`, `muxcode inbox --peek &`, `muxcode inbox --role watch --peek > /tmp/peek.txt`, `nohup pnpm dev > log 2>&1 &`, `sh -c 'muxcode status' &`, `muxcodex inbox --poll` | allowed — no `--poll`/`--loop`, a different binary, or something else detached: not the rule's business |

The denial names the statement and says to run exactly `muxcode inbox --poll --loop` as its own call with `run_in_background=true` — no `nohup`, subshell, `&`, `disown`, `>` or pipe — and writes the usual `guard-denied` row. The positional form is the third cut of 2026-09-22: the first matched a fixed detach-word list (`nohup`, `setsid`, `(`), which `env`, `timeout`, a `{ }` group or a `sh -c` string walked straight past (review must-fix); the second matched an unquoted listener anywhere in the statement, which refused `echo muxcode inbox --poll`, an `rg -c` pattern and any bus message containing `eval` (review should-fix). Peeling a known wrapper set to the executed word is the rule that refuses every detached shape in the test table while leaving data alone. The rule binds every role because none has a use for a detached listener; it is why `hookGuard` (`cmd/hook.go`) lost its role gate and `HasAtlassianAuthorityLimit` its only caller. It refuses the one orphaning cause an agent makes deliberately; orphans from other causes (a turn-end SIGTERM that misses the child) remain MUX-156's open work. Covered by `bus/listener_guard_test.go`.

**Blocking foreground commands — a warning, never a denial** (MUX-241, the user's decision of 2026-12-04). An agent busy in its own pane receives nothing, because the daemon delivers only to an idle agent: `gh pr checks --watch` in the commit pane once held its inbox for 8.5 minutes. `hookGuard` therefore warns on a Bash call that would hold a pane in the foreground until it ends, and lets it run as written (`bus.BlockingForegroundWarning`, `bus/blocking_guard.go`).

| Warned | Silent |
|--------|--------|
| Any statement with `--watch`; `gh run watch`; `tail -f`, `-F` or `--follow`; `journalctl -f` or `--follow`; `<tool> logs -f` or `--follow`; `kubectl … -w`; `watch`; `stern` | The watch agent's pane, whose job this is; a call with `run_in_background`; a statement bounded by `timeout`; the same words inside quoted text |

| Provider | What the agent sees | Lifecycle row |
|----------|---------------------|---------------|
| Claude | A warn-only answer: `systemMessage` for the user and `hookSpecificOutput.additionalContext` for the agent, with no `permissionDecision`, so the call goes through the normal permission flow. It points at the watch agent and a background `muxcode proc` | `guard-warned` |
| Another provider on the hook road | Nothing in the pane | `guard-warned` |

The command quoted in the warning and in the `guard-warned` row is scrubbed for the role (`ScrubForRole`), since both reach the lifecycle log and the transcript; the call itself runs unchanged.

A provider without hooks is not covered — the guard never runs for it. Covered by `bus/blocking_guard_test.go` and section G of `scripts/test-frozen-agent-recovery.sh`.

### muxcode-preview-hook.sh

**Phase:** PreToolUse
**Trigger:** Write, Edit, NotebookEdit
**Window:** edit only (detected via `tmux display-message -p '#W'`; exits immediately if the current window is not `edit`)

Opens the target file in nvim and shows a diff preview of the proposed change before the user accepts or rejects it.

**What it does:**
1. Dismisses any pending "Press ENTER" prompt and ensures normal mode
2. Cleans stale diff from a previously rejected edit (skips if temp file < 3s old — concurrent invocation guard)
3. Opens the file at the line about to be changed (folds open, search highlight cleared)
4. For Edit tool: generates a temp file with the proposed change via `python3` (required — no diff without it)
5. Opens a horizontal diff split with `scrollbind` (original below, proposed above), syntax matching the file type
6. Jumps to the changed line after a 150ms delay — sent as a separate `tmux send-keys` so scrollbind is fully active before the jump

**Implementation details:**
- Each nvim command in a `|` pipe chain needs its own `sil!` prefix — the modifier only suppresses the immediately following command, not the full chain. Without this, errors like E35 cause "Press ENTER" prompts that break subsequent commands.
- The jump-to-line uses `norm! {LINE}Gzz` (not `:N`) because `norm!` properly triggers scrollbind sync between both diff panes.
- Concurrent invocations (from global + project `.claude/settings.json` both firing the hook) are handled via temp file age detection — if the temp file is < 3 seconds old, the second invocation exits immediately.

**Customization:**
- `MUXCODE_PREVIEW_SKIP` — space-separated substrings of file paths to skip (default: `/.claude/settings.json /.claude/CLAUDE.md /.muxcode/`)

### muxcode-diff-cleanup.sh

**Phase:** PreToolUse
**Trigger:** Read, Bash, Grep, Glob
**Window:** edit only

Lightweight cleanup hook. If a diff preview is still open from a previously rejected edit, this closes it before the next tool runs.

### hook analyze (analyze hook)

**Command:** `muxcode hook analyze`
**Phase:** PostToolUse
**Trigger:** Write, Edit, NotebookEdit

Signals that a file was edited. Performs three tasks:

1. **Workflow transition**: Transitions the [workflow state machine](architecture.md#workflow-state-machine) to `editing` (clears outcomes if regressing from a later state)
2. **Trigger file**: Appends the edited file path to the trigger file for the bus daemon
3. **Event routing**: Sends file-change events to appropriate agents based on file type (uses `--no-notify` — no status bar flash for file-change events)
4. **Diff cleanup**: In the edit window, waits ~1s for the async preview hook to finish, then closes the diff preview and reloads the file at the changed line. The delay prevents the cleanup from racing ahead of the preview setup.

**A write under `docs/` does neither of the first two** ([MUX-150](requirements/completed/MUX-150-verify-spec-names-last-routed-batch.md)). For a path under the `docs/` directory at the root of its own git checkout (`inCheckoutDocs`, `bus/hook.go`), from any window, the hook makes no workflow transition and writes no trigger; the diff cleanup still runs in the edit window. Root `CLAUDE.md` and `README.md`, and a code directory that is merely named `docs` deeper in a tree, are handled as before. Plan writes docs on every spec verification, and each such write used to regress the workflow to `editing` and become the next `verify-spec`'s file list. It also means the analyze role hears nothing about documentation edits. See [Architecture → File Edit Event Flow](architecture.md#file-edit-event-flow).

**NotebookEdit:** For `NotebookEdit` tool events, `file_path` is extracted from `tool_input.notebook_path`. The diff preview opens the `.ipynb` file at the raw JSON level.

**File routing rules** (configurable via `MUXCODE_ROUTE_RULES`):
- Test/spec files -> test agent
- Infrastructure files (cdk, terraform, pulumi, stack, construct) -> deploy agent
- Source files (.ts, .js, .py, .go, .rs) -> build agent

**Matching mechanics:** Rules are evaluated in order (first match wins). Each rule's pattern is `|`-separated substrings matched case-sensitively against the full file path. Files matching no rule skip routing silently.

### hook bash (bash hook)

**Command:** `muxcode hook bash`
**Phase:** PostToolUse — and, on Claude, PostToolUseFailure
**Trigger:** Bash

Detects build, test, deploy, and git commands, drives event chains, transitions the [workflow state machine](architecture.md#workflow-state-machine), and logs history with error extraction.

**The failure event** ([MUX-204](requirements/completed/MUX-204-claude-failing-bash-calls-never-reach-hook-bash.md)). Claude Code (verified on 2.1.293) fires `PostToolUseFailure`, **not** `PostToolUse`, for a Bash call that exits non-zero. Until MUX-204 only `PostToolUse` was registered, so on every Claude role a failing command wrote no history row, no console line and fired no failure chain — the chains below could only ever see success. Codex fires `PostToolUse` on a non-zero exit and was unaffected. The failure payload has **no `tool_response`**; it carries `error` (first line `Exit code N`, then the interleaved stdout and stderr) and `is_interrupt`. When `hook_event_name` is `PostToolUseFailure`, `GetExitCode` resolves through `failureExitCode` before every other source: the code on `error`'s **leading** `Exit code N` line (`failureExitLineRe`, anchored to the start — an `Exit code N` further down is command output), else `"1"` — for an interrupt, a shell that never started, or a contradictory `Exit code 0`. Never `"0"`. The `"1"` is MUX-204's Decision 1, chosen over an `"unknown"` sentinel: `HookOutcome` would call either a failure, but `BuildChainContext` parses the code with `strconv.Atoi` and an unparseable one leaves `ChainContext.ExitCode` at 0, so an `exit_code: 0` condition would match a failure; `"1"` is also what an interrupted `tool_response` already records. The output (`GetOutput`/`GetScrubbedOutput`) is `error`, so the MUX-179 history scrub applies unchanged. `error` is decoded as raw JSON (`RawError`) because every hook, the guard included, returns silently on a parse error — a non-string `error` on some other event must not fail the parse. **The `"0"` default's boundary**: `resolveExitCode` still defaults to `"0"`, but it reaches history and the chains only for a **finished** Claude `PostToolUse` (success) payload that carries no code — never for a failure event, and a background launch is withheld before its resolved code reaches history or chains (see [Unfinished calls](#hook-bash-bash-hook) below). Pinned by `TestGetExitCode_ClaudeFailureEvent`, `TestGetOutput_ClaudeFailureEventReadsError`, `TestParseToolEvent_NonStringErrorStillParses`, `TestGetExitCode_ClaudeSuccessEventIsZero` (the control) and `TestProcessBashHook_ClaudeFailureEventFiresFailureChain` (`bus/hook_test.go`). Live firing of the async failure hook on a real Claude agent is **proven** by `scripts/test-hook-bash-failure.sh`'s opt-in live section (`--live` or `MUXCODE_HOOK_BASH_FAILURE_LIVE=1`): one real `claude -p` on 2.1.295, with exactly the Bash hook entries `config/settings.json` ships passed by `--settings`, runs a script that exits 3 and then one that exits 0 — the failing call leaves a `run-history` row at exit 3 / failure and fires the failure edge (`Run FAILED (exit 3)` to edit), the passing call's row reads 0. The hermetic sections, floor 13, prove the same through the real binary with payloads fed directly to `hook bash`.

**Unfinished calls** ([MUX-176](requirements/completed/MUX-176-run-chain-fires-success-on-backgrounded-call.md)). A call that had not finished when its hook fired is not evidence of an outcome. On 2026-09-10, three times, the run agent backgrounded an integration script; within seconds of dispatch `hook bash` wrote an `exit 0` / `success` run-history row, the run chain's `bash *.sh` allowlist sent watch "Run succeeded", and watch posted an all-clear on a run that exited 1 about three minutes later. The mechanism was measured on 2026-10-22 (Claude Code 2.1.308, a real `claude -p` with `config/settings.json`'s Bash hooks): Claude completes a `run_in_background` Bash call **at dispatch** (`duration_ms` ≈ 374) and fires `PostToolUse` then, with a `tool_response` carrying `backgroundTaskId` and **no exit status** — and **no hook fires when the background task ends**. `resolveExitCode`'s `"0"` default read that as success. A foreground call that outlives its timeout is moved to the background the same way, carrying `backgroundTaskId` (plus `timedOutAfterMs`) and no `run_in_background` flag. `(*ToolEvent).backgroundLaunch` (`bus/hook.go`) now decides it: such a call still transitions the workflow, since the work is under way, but writes **no history row** and **names no chain** (`HookBashResult.Chain` is empty, so `cmd/hook.go` never calls `triggerChain`). Either signal counts — `tool_input.run_in_background` with any value except absent or `false` (an explicit `null` counts), or `tool_response.backgroundTaskId` of any value — and completion that cannot be read fails closed: a `PostToolUse` with neither an object `tool_response` nor an `exit_code` is unfinished too. Exempt, because finished by construction: `PostToolUseFailure` (the failure line *is* the result, and withholding it would hide a failure) and Codex-shaped events (a string `tool_response`, status from the rollout transcript); a top-level `exit_code` only keeps a response-less or non-object-response `PostToolUse` out of the fail-closed rule — the `run_in_background` and `backgroundTaskId` signals still withhold it. A withheld edge is visible: lifecycle event `chain-withheld` (source `hook`, level `info`), detail `<chain> chain not fired for <role> — the call had not finished when its hook fired (background task <id|unknown>): <command>`, the command scrubbed for the role (`ScrubForRole`) and clipped to 160 runes; a call that feeds no chain logs nothing. Find it with `muxcode lifecycle show --event chain-withheld`. What hooks cannot recover is the background task's real exit code — a backgrounded run's result reaches the bus only through the agent's own reply; reading Claude's task output file was rejected because its path is internal Claude layout, not a hook contract. Pinned by `TestProcessBashHook_UnfinishedCallWithholdsChain` (the measured payload, the timed-out shape, unexpected flag and id shapes, a missing or non-object response, a credential in the command — each fixture first checked to reach the watch edge *without* the guard) and its negative control `TestProcessBashHook_FinishedCallStillFiresChain` (an explicit `false` flag, a failure event carrying the flag, a bare `exit_code`, a Codex event — row kept, edge fired, no `chain-withheld`), alongside `TestProcessBashHook_ClaudeFailureEventFiresFailureChain`'s success case (`bus/hook_test.go`); end to end by `scripts/test-chain-completion.sh` (floor 13; opt-in `--live` runs one real `claude -p` that backgrounds a failing script and holds the session open past its end). The precedent is the passing-precheck rule below: both say a call that proves nothing about the stage's result is not chain evidence.

**What a history row's provenance proves** ([MUX-185](requirements/completed/MUX-185-history-row-provenance-declared-not-proven.md)). `hook bash` stamps each row `"source":"hook"` — but `<role>-history.jsonl` is a file the agent's own shell can append to, so the label alone is a declaration. Three things stand behind it, none of them a boundary: everything here runs as one uid.

| Control | What it is | Where |
|---------|-----------|-------|
| The row's witness fields | `tool_use_id` and `transcript_path`, copied from the hook payload, and `actor` (`BusActorVerified`) | `HookHistoryEntry`, `bus/hook.go`. `muxcode log` rows carry `actor` only |
| The history-file guard | `hook guard` denies, for **every** role, a Bash call that writes to a `*-history.jsonl` file or runs `muxcode hook bash` itself; a read is allowed | `CheckHistoryWriteGuard`, `bus/history_guard.go` |
| The transcript witness | The reader accepts a `hook` row as observed evidence only when the provider's own transcript agrees with it | `corroborateHookRow`, `bus/history_witness.go` |

`actor` proves **person versus agent and nothing more** — the hook and the agent's shell share the same runtime ancestor, so it never tells a hook's row from a forged one.

The guard refuses the forms it can see in the command string: a redirect (`>`, `>>`, `>|`, `&>`, including a `$VAR` or `$(muxcode bus-dir)` path), `tee`, `sed -i` / `perl -i`, `cp` / `mv` / `install` / `ln` / `rsync` / `dd of=` onto the file, an interpreter with write intent naming it, and the same inside `bash -c` or `eval`. It matches the file's **basename** as written, so such a file anywhere is refused, not only under a bus directory. It does not see a computed basename or a heredoc script fed to an interpreter, and it does not run at all where no `PreToolUse` hook does (OpenCode, scrape-road Codex). It is a **cost**: it removes the one-command shortcut.

The witness check, in order — the first failure is the row's rejection reason:

| # | Check | Reason on failure |
|---|-------|-------------------|
| 1 | The row names both `tool_use_id` and `transcript_path` — an `agy` row names `step_idx` in place of `tool_use_id` (MUX-017), and an id of the wrong kind for the transcript's provider is refused | `no witness` |
| 2 | `transcript_path` is absolute, readable, and resolves (`EvalSymlinks`) under a provider transcript root: `$CLAUDE_CONFIG_DIR/projects` or `~/.claude/projects` for Claude, `$CODEX_HOME/sessions` or `~/.codex/sessions` for Codex, `~/.gemini/antigravity-cli/brain` for `agy` (MUX-017) — configured and default both count | `transcript_path is not absolute`, `transcript unreadable`, or `transcript_path outside the provider transcript root`; a file outside the root is never opened |
| 3 | A record for the id exists in the transcript | `tool_use_id not in transcript` |
| 4 | The command matches — Claude: the assistant `tool_use`'s `input.command`; Codex: the item's shell command, the PII-scrub wrap removed | `command differs from transcript` |
| 5 | The transcript **affirmatively** shows the call finished in the foreground (below) | `call not final in transcript: <why>` |
| 6 | That exit code equals the row's | `exit code X, transcript says Y` |
| 7 | The row's outcome agrees with the corroborated exit code | `outcome X contradicts exit code N` |

Check 5 requires completion to be stated, never inferred from an absent field:

| Provider | Reads as finished | Not final — `<why>` |
|----------|-------------------|---------------------|
| Claude, `is_error` false | `toolUseResult` is an object with **no `backgroundTaskId` key at all** (an explicit `null` counts as present) and `interrupted` present and false — exit 0 | `no is_error`, `no completion record`, `background`, `no interrupted flag`, `interrupted` |
| Claude, `is_error` true | The result text leads with `Exit code N` — exit N | `no exit code` |
| Codex | `item_completed` with a **numeric** `exit_code` | `no exit_code` — a `completed` or `failed` status alone is not enough, unlike the hook's own `transcriptItemVerdict` fallback when it writes the row |

Check 2 exists because `transcript_path` is written by the same hand as the row: unpinned, a forger names its own file. The witness is **corroboration** — a second artifact a forger must also fabricate, in a file the same uid can still append to.

What a failed check costs the row depends on which check. A row that names a witness which then **contradicts** it — checks 2 to 7 — is **no evidence at all**: it is dropped, and never used even as a last resort. A row that names **no witness** (check 1) is returned relabelled `self-reported` and ranked **below every genuine self-report**. So the reader's order is: a corroborated `hook` row, then the newest genuine `self-reported` row, then the newest unwitnessed `hook` row.

A refusal writes one `history-row-rejected` lifecycle row (`warn`, source `daemon`): `<history file> row ts=<ts> role=<role>: <reason>`, once per file, timestamp, id and reason, since the reader runs every executor tick. Find them with `muxcode lifecycle show --event history-row-rejected`. That is **detection**; it prevents nothing.

Per road:

| Road | Genuine `hook` rows | Guard | Witness |
|------|--------------------|-------|---------|
| Claude | Yes, always with witness fields | Cost | Corroboration |
| Hook-road Codex | Yes, always with witness fields | Cost | Corroboration |
| `agy` (MUX-017) | Yes, with `transcript_path` and `step_idx`, written when the pending call is resolved | Cost | Corroboration: the step must be a `DONE` `GENERIC` result with an `exit_code`, issued by a `run_command` with the same command. See [Architecture](architecture.md#antigravity-and-gemini-cli-agent-flow) |
| `gemini` (MUX-017) | Yes, with no witness fields | None | Not applicable — evidence of last resort until its transcript format is read (a post-merge check of MUX-017) |
| Scrape-road Codex, OpenCode | None — only `muxcode log` rows, self-reported, evidence of last resort as before | None | Not applicable; a `hook` row here names no witness, so it ranks below the role's own self-reports |
| Local harness, `muxcode agent` | None — sourceless rows, not evidence | None | Not applicable |

A **legacy** row — `hook`-labelled, written before these fields existed — is not migrated. One older than the reading node's start is never read; one inside a node's window has no witness, so it is read as self-reported and ranks below every genuine self-report. A daemon-held signing secret, the only option that would reach every road, is deferred: see the spec's "The model".

The chain edges:

```
Build success        → trigger test agent
Test success         → trigger review agent — only when a request stands behind the run; review answers edit
Deploy-apply success → trigger verify (self-loop to deploy agent)
Any failure          → notify edit agent
Review reply         → plan verify-spec (daemon-driven, not a hook — see below)
```

The last edge is the one the daemon fires, not `hook bash`: when a review reply reaches edit and a spec is active, the daemon reads the verdict from the reply's `EXIT=` sentinel and sends plan `verify-spec` only if `NotifyPlanOn` admits that outcome (default `["success"]`). A failing verdict, a reply with no sentinel, or `EXIT=0` beside a must-fix count is withheld with a `plan-verify-withheld` lifecycle row ([MUX-172](requirements/completed/MUX-172-plan-verify-gate-hardcodes-success.md)). See [Architecture → Spec verification](architecture.md#spec-verification-and-branch-time-recording-verify-spec).

**A test success fires the review chain only for a run somebody requested** ([MUX-213](requirements/completed/MUX-213-unrequested-test-runs-fire-review-chain-and-reviews-answer-twice.md)). The question is: is there a request addressed to this role that it has received (a delivery receipt), has not answered, and received within the last two hours (`bus.OpenRequestFor`)? Self-sends, the startup bootstrap and received *responses* do not count. It is asked **when the test command starts, not when it finishes**: the synchronous PreToolUse `hook guard` records the answer for a test command under its `tool_use_id` (`bus.RecordRunProvenance`, `<bus>/run-provenance/<id>.json`), and `triggerChain` reads and consumes that record (`bus.TakeTestRunOrigin`). The same record names the graph run and node that owned the test agent when the command started (`GraphOwnsRunningSendNode`), so a graph-owned test run is still suppressed — `chain-suppressed`, naming the run and node — when the run has already completed by the time the asynchronous hook fires and the live ownership check can no longer see it. The reason is ordering — Claude's `hook bash` is asynchronous, so a requested suite can finish and the agent can send its reply, which marks the request answered, before the hook runs; judged at completion, that legitimate run would look unrequested. With no record (no guard hook, or no `tool_use_id`) the question falls back to completion time. With none, the chain is withheld and a `chain-withheld` lifecycle row says why — `test chain not fired for <role> — no unanswered request stands behind this run: <command>` — the same event an unfinished call logs. A **failing** run still notifies edit; with delivery acknowledgement off there are no receipts to read and the check fails open. On 2026-11-13 a Codex test agent, woken by a review's reply, re-ran the suite eight times in 69 minutes, and five of those passing runs requested another review. Two consequences: a run a person starts by typing into the test pane, with no bus request, no longer requests a review; and a request answered without `--reply-to` is never marked responded, so it can vouch for a later run until the two-hour bound.

**A test-chain review answers edit, not the test agent.** The chain's request carries `reply_role: edit` (`bus.NewChainRequest`), so the reviewer's "To reply" line names edit and its one reply goes there, correlated by `--reply-to`. The test agent — whose own request was already answered — receives nothing to react to, and edit is told once rather than twice (the reply plus its auto-CC copy). Other chain requests (build→test, deploy, run) still answer their sender.

**Three rules that close what MUX-213 left open** ([MUX-216](requirements/completed/MUX-216-test-chain-reply-target-shared-receipt-and-request-reuse.md)):

| Rule | How | Why |
|------|-----|-----|
| One request stands behind at most one review | Before a test-success dispatch, `triggerChain` claims the request (`bus.ClaimRequestReview`, an exclusive marker under `<bus>/spent-requests/`, swept after two hours, failing open). A lost claim logs `chain-withheld` — "request `<id>` already dispatched its review" — and sends nothing; a dispatch that is not sent releases the claim. `OpenRequestFor` prefers an unspent open request and falls back to a spent one, so a second, distinct request still gets its own review while a rerun under the first is named. A failing run never claims and still notifies | The captured request id used to be discarded, so every test run started while one request stayed open requested a review |
| A receipt is written only by the addressee's consume | `writeConsumeReceipt` (`bus/delivery.go`) writes one only when the consumer's window is the message's addressee's. An auto-CC copy shares its original's id (kept for `--reply-to`, `FindMessageByID` and `ConsumeByID`); edit consuming its copy writes no receipt | The copy's consume used to overwrite `AckedBy`, so a genuine request read as received by edit and stood behind no run — and a copy consumed first hid the addressee's real delivery gap |
| Every road replies to the reply target | OpenCode's and scrape-road Codex's injected reply command, and the `muxcode agent` loop's reply send, use `ReplyTarget`, as `FormatMessage` and the LLM harness already did | On those three roads a test-chain review still answered the test agent |

Deploy commands are split into two categories:
- **Deploy patterns** (`MUXCODE_DEPLOY_PATTERNS`): all deploy commands — logged to deploy history
- **Deploy-apply patterns** (`MUXCODE_DEPLOY_APPLY_PATTERNS`): mutation-only commands (deploy, destroy, apply) — trigger the verify chain

Preview commands (`cdk diff`, `terraform plan`, `pulumi preview`) match deploy patterns for history logging but do **not** trigger verification.

Test commands are split the same way:
- **Test patterns** (`MUXCODE_TEST_PATTERNS`): the suite — its exit code is the test stage's verdict, its row the evidence
- **Test precheck patterns** (`MUXCODE_TEST_PRECHECK_PATTERNS`, default `go*vet`): gates run before the suite — a **failing** precheck is the stage failing (test-history row, failure path, exactly like a failed suite); a **passing** one proves nothing about a suite that has not run, so it transitions the workflow to `testing` but writes no row and fires no chain. **Run by the build agent, a test precheck is a build precheck** (`bus.StageForRole`, applied in `ProcessBashHook` right after `ClassifyCommand`; the stage follows the *base* role, so a spawned build worker counts as the build agent, [MUX-214](requirements/completed/MUX-214-root-go-vet-false-alarm-from-the-build-agent.md)): the build agent's lint step runs `go vet` before `./build.sh`, and classified by command alone its failure wrote a test-history row, moved the workflow to `testing` then `test-failed` in the middle of a build, and told edit "Tests FAILED … check test window" — ten times on 2026-11-13, each about a `go vet ./...` at a root that is not a Go module. Filed as a build precheck, a failure writes a build-history row, leaves the workflow at `building`, and fires the build chain's failure edge ("Build FAILED (exit N): <command> — check build window"); a pass still writes nothing and fires nothing. Only the build role is re-filed: every other role — test, edit and the rest — keeps the command's own classification, so a failing vet from any of them is still a test precheck failure on the test chain. The graph executor attributes a history row to a node through the same `bus.StageForRole` (`rowAttributesTo`, [MUX-218](requirements/completed/MUX-218-build-agent-vet-failure-row-rejected-as-build-evidence.md)), so a build agent's failing vet row testifies for a graph `build` node — a reply claiming `EXIT=0` beside it holds as `graph-outcome-conflict`, and a reply with no sentinel fails on the row; classified without the role it read as a test precheck, was refused, and the agent's claim decided the node

**Swift and Xcode** ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)). `DefaultBuildPatterns` gain `swift build` and `./build-*.sh`, `DefaultTestPatterns` gain `swift test`. `xcodebuild` (and `xcrun xcodebuild`) is classified by its **action words**, not a pattern (`xcodebuildAction`, `bus/hook.go`): `test` and `test-without-building` → test; `build`, `build-for-testing`, `archive` → build; no action, `clean`, or a mode such as `-list` / `-showBuildSettings` → unclassified. Options consume their operand, so `-scheme test`, `-archivePath test` or `-scheme "My test App"` cannot spell an action and a glob cannot mis-read `-derivedDataPath build/…` as a build. `xcodegen generate` is the first **build precheck** (`DefaultBuildPrecheckPatterns`, `MUXCODE_BUILD_PRECHECK_PATTERNS`): it only writes the `.xcodeproj` the build then compiles, so by the same rule as the test precheck below a failing one is the build stage failing while a passing one moves the workflow to `building`, writes no row and fires nothing — otherwise its success would fire build→test before `xcodebuild` had run. **Bare project scripts**: a first word containing `/` matches a path-carrying pattern by **basename** (`scriptPathMatches`), so `scripts/test.sh`, `./scripts/test.sh --verbose` and `scripts/build-ios.sh` classify as the `bash` forms do, while `scripts/test-all.sh` (a different basename) and `cat scripts/test.sh` (not the first word) do not. Negative control: `swift --version` and other non-build Swift calls stay unclassified (`TestClassifyCommand_SwiftAndXcode`, 19 positive and 11 negative cases; `TestProcessBashHook_XcodeBuildStage`). The run chain's watch allowlist also admits `swift test` shapes (`appleTestRunShapes`, `bus/profile.go`), reachable only under a `MUXCODE_TEST_PATTERNS` override, since by default `ChainEvent` routes `swift test` to the test chain for every role; `xcodebuild` is deliberately not on it.

`bus.ChainEvent` (`bus/hook.go`) is the one decision on what a classified call feeds — `build`, `test`, `deploy`, or `run`/`watch` for an unclassified call in those roles — and answers nothing for a bus command, a git or deploy-preview call, or a passing precheck; `hook bash` fires exactly the chain it names (`HookBashResult.Chain`). The class exists because on 2026-09-09 `go*vet` sat in the test patterns and, once the evidence rule above had test-runner run vet as its own call, every passing vet fired test→review before the suite had started — and the suite's real result was then dropped by the Reviewing guard in `triggerChain`, so a review ran on a suite nobody had seen pass. Test patterns are consulted before precheck ones, so a command listed in `MUXCODE_TEST_PATTERNS` is a full test run even if it also matches a precheck; the evidence rule treats a precheck as a test statement, so bundling it is denied the same way. Pinned by `TestProcessBashHook_TestPrecheck`, `TestChainEvent` and `TestClassifyCommand_TestPrecheckOverrides` (`bus/hook_test.go`), and seen live the same night at 01:28: the test agent's lone `go vet` moved the workflow and wrote nothing, and the suite's row at 01:29 was the only test evidence and closed the graph node.

Reference details for the precheck rule: the defaults are `DefaultTestPrecheckPatterns` (`go*vet`, overridden by `MUXCODE_TEST_PRECHECK_PATTERNS`) and `DefaultBuildPrecheckPatterns`; a **spawned worker whose base role is build** (`SpawnBaseRole`) is filed as a build precheck like the build agent itself (`bus.StageForRole`, MUX-214). The build agent's lint vets each Go module with `go -C <module> vet ./...` (`agents/code-builder.md`), because its `go vet ./...` at this repo's module-less root failed every build and told edit the tests had failed ten times on 2026-11-13. A bare `scripts/test.sh` matches a path-carrying pattern by basename, as its `bash` form does (`matchPatterns`; the first-word rule is `scriptPathMatches`, above). The Codex test agent's no-request wake (replies, timeout notices, or both) is framed "run no tests, send no reply" (`codexTestNoRequestPreamble`) — see [Architecture](architecture.md); the chain's `reply_role` is honoured by `FormatMessage`'s `To reply` line and by the LLM harness.

Also sends events to the analyst for analysis (conditional on outcome — build/test only notify analyst on failure or unknown exit codes, deploy notifies on all outcomes).

After the primary chain action, the hook fires event subscriptions — matching `subscriptions.jsonl` entries by event+outcome pattern and sending fan-out messages via `SendNoCC()` (no auto-CC to edit). Use `muxcode subscribe add` to configure.

**Customization:**
- `MUXCODE_BUILD_PATTERNS` — pipe-separated patterns for build command detection
- `MUXCODE_BUILD_PRECHECK_PATTERNS` — pipe-separated patterns for build prechecks (default `xcodegen generate`): failure is build evidence, success feeds nothing
- `MUXCODE_TEST_PATTERNS` — pipe-separated patterns for test command detection
- `MUXCODE_TEST_PRECHECK_PATTERNS` — pipe-separated patterns for test prechecks (default `go*vet`): failure is test evidence, success feeds nothing
- `MUXCODE_DEPLOY_PATTERNS` — pipe-separated patterns for deploy command detection (all deploy commands)
- `MUXCODE_DEPLOY_APPLY_PATTERNS` — pipe-separated patterns for deploy-apply commands that trigger the verify chain

**Error extraction:** For failed build and test commands, the hook extracts error-relevant lines from tool output into an `errors` field in the history JSONL. The regex matches common error patterns: `error:`, `ERR!`, `failed`, `fatal`, `panic`, `FAIL:`, `not found`, `undefined`, `syntax error`, `permission denied`, etc. Test patterns additionally match `assert` and `expect`. The left-pane log views prefer the `errors` field over raw `output` when displaying failures, surfacing diagnostic information instead of noise like "Exit code: 1".

**JSON parsing:** Implemented in Go using `encoding/json` — no external dependencies (`jq`/`python3` not required). The preview hook (`muxcode-preview-hook.sh`) still uses `python3` for generating proposed file content; without it, no split diff appears in nvim.

### hook comment-block (comment blocker)

**Command:** `muxcode hook comment-block`
**Phase:** PostToolUse
**Trigger:** Write, Edit
**Mode:** sync (block decision reaches the model)

Enforces the code-comments skill: flags multi-line comment blocks written inside function bodies. Unlike the other PostToolUse hooks it carries no `async` flag — it runs synchronously so its block decision is fed back to the model, which sees the reason and can hoist the prose to a doc comment or extract a named function instead.

- **Scans only what the edit introduced** — Edit's `new_string` or Write's `content`, never the whole file — so pre-existing comment blocks in a touched file are never flagged. Reported line numbers are relative to the edited fragment, not the file.
- **Fires at 3+ consecutive comment lines at body indentation.** Column-zero runs (file headers, license blocks, package/module docs) are exempt by design — that boundary is where the skill tells authors to write. The threshold is deliberately looser than the skill's own rule (at most one short line in a body): two lines can be a wrapped sentence, three is a paragraph — the unambiguous case worth interrupting for.
- **Exempt paths**: unsupported languages are never scanned (only mapped extensions are — `//` markers: `.go .ts .tsx .js .jsx .java .rs .c .cc .cpp .h`; `#` markers: `.py .sh .bash .rb`), and test files (`_test.go`, `.test.ts`, `.spec.js`, `test_*` prefix, `/tests/`, `/spec/`, …) are skipped — a test's comment often *is* the specification of the behavior under test. `#` lines inside Python docstrings are not counted.
- **Provider-gated** like every hook — no-op for non-hook providers.

Backed by `ScanCommentBlocks()` / `IsCommentBlockExempt()` / `FormatCommentBlockReason()` in `bus/comment_block.go` (`hookCommentBlock()` in `cmd/hook.go`).

### hook stop (self-poll re-launch)

**Command:** `muxcode hook stop`
**Phase:** Stop (fires when the agent finishes a turn)
**Mode:** sync (can block the stop)

Part of the [delivery-acknowledgement](architecture.md#delivery-tracking) redesign. Keeps a Claude Code agent's background inbox listener (`muxcode inbox --poll --loop`) alive: when the agent ends a turn without an active `--poll`/`--wait` listener, the Stop hook **blocks the stop** with instructions to re-launch the listener, so the agent never goes silent and stops receiving delegated work. This is the single point of reliability for Claude self-poll delivery.

- **Provider-gated** — for a self-polling provider (Claude Code) it re-launches the listener; for a hook-road provider without one (Codex, `SelfPollsInbox()` false) it branches to `CodexStopDelivery` and blocks the stop only when an actionable request is pending, handing the messages over as `reason` (see [Codex hooks](#codex-hooks)); a no-op for non-hook providers and outside a session.
- **Read first, then relaunch (MUX-255)** — `DecideStopHook` blocks only when no listener is alive **and** an actionable request is pending; with nothing pending the agent rests and the daemon's idle wake covers the gap. The block's text (`StopHookPollReason`) therefore names the read before the relaunch: "Your background inbox listener is not running and you have unread bus messages. Run `muxcode inbox` now … Then re-launch the listener …". The listener only waits, so one relaunched over an unread inbox would return at once and the agent would cycle relaunches without reading anything.
- **Loop-guarded** — respects `stop_hook_active` so a re-launch can't recurse.
- **The daemon's fallback never interrupts a live turn.** When the listener does die, delivery falls to the daemon's forced road (`ForceDeliver`, the stall watchdog's re-drive, receipt-gap recovery), which on the **Claude self-poll road** types into the pane behind an Escape preamble — Claude's tool-interrupt key. That preamble is Claude-only: `SendWakeUpWithText` returns `provider.SendWakeUp` before reaching it when `SelfPollsInbox()` is false (`bus/notify.go:872–875`), and Codex hook delivery uses `guardInjection` plus `injectWakeSentence`. The **skip rule below is not scoped to Claude** — it applies on every road, because an interrupted turn is lost work whatever the provider. Those roads first ask `AgentIsWorking()`, and a working pane is skipped (`deliver-skipped-busy`, `redrive-skipped-busy`, `stall-skipped-busy`) rather than woken, because the `❯` composer renders mid-tool-call and the bare prompt is not evidence of idleness ([MUX-171](requirements/completed/MUX-171-stall-watchdog-redrive-kills-busy-claude-tool.md); see [Daemon watchdogs](architecture.md#daemon-watchdogs)).
- Backed by the pure `DecideStopHook` / `StopHookAction` / `StopHookPollReason` / `FormatStopBlock` helpers in `bus/hook.go` (`hookStop()` in `cmd/hook.go`).
- Relevant under the receipt cutover (now the **default**): self-poll delivery is on unless rolled back via `MUXCODE_DELIVERY_ACK_DISABLE` (hard kill switch), `MUXCODE_DELIVERY_ACK=off`, or `muxcode delivery-ack off`, each of which reverts to daemon-push delivery.

## Hook Event Format

Hooks receive JSON on stdin with this structure:

```json
{
  "tool_name": "Edit",
  "tool_input": {
    "file_path": "/path/to/file.ts",
    "old_string": "original code",
    "new_string": "modified code"
  },
  "tool_response": {
    "exit_code": 0,
    "stdout": "...",
    "stderr": ""
  }
}
```

PreToolUse hooks receive `tool_input` only (no response yet).
PostToolUse hooks receive both `tool_input` and `tool_response`.
Claude's `PostToolUseFailure` (a Bash call that exited non-zero) receives `tool_input` plus `error` and `is_interrupt`, and **no `tool_response`** — see [hook bash](#hook-bash-bash-hook).

Codex CLI sends the same envelope plus `hook_event_name`, `session_id`, `turn_id`, `transcript_path`, `cwd`, `model`, `permission_mode` and `tool_use_id`. Three shape differences: `tool_input.command` is a plain string (argv is also accepted), `apply_patch` puts the whole patch text in `tool_input.command`, and `tool_response` for `Bash` is a bare stdout string with **no exit code** — the real code is read from the rollout transcript. See [Codex hooks](#codex-hooks); every shape is pinned by a fixture in `bus/testdata/codex-hooks/`.

## Build-Test-Review Chain

The chain is **hook-driven**, ensuring deterministic behavior:

1. Build agent runs `./build.sh` (or configured build command)
2. `hook bash` detects build command completed
3. If exit code 0: hook sends `request:test` to test agent
4. Test agent runs tests (a precheck such as `go vet`, run as its own call first, feeds the chain only when it fails — see [hook bash](#hook-bash-bash-hook))
5. Hook detects test command completed
6. If exit code 0 **and an unanswered request stands behind the run**: hook sends `request:review` to review agent, naming edit as the reply target. A passing run nobody requested sends nothing and logs `chain-withheld`
7. Review agent reviews `git diff`, replies with findings — once, to edit
8. The daemon — not a hook — reads that reply's `EXIT=` sentinel and, when `NotifyPlanOn` admits the outcome and a spec is active, sends plan `verify-spec`; a failing or unreadable verdict is withheld and logged (`plan-verify-withheld`). See [Architecture → Spec verification](architecture.md#spec-verification-and-branch-time-recording-verify-spec)

On failure at any step, the hook notifies edit directly with the error details.

Each chain step also transitions the [workflow state machine](architecture.md#workflow-state-machine): build success → `testing` (with `build_outcome: success`), test success → `reviewing` (with `test_outcome: success`), failures → `build-failed` or `test-failed`. File edits during or after the chain regress the state to `editing` and clear all accumulated outcomes.

**Key property:** Agents are NOT responsible for chaining. They only run their command and reply. The hook guarantees the chain fires deterministically based on exit codes.

The workflow guard in `triggerChain` — which skips a chain already in or past its target state — cannot stop a repeated test success: `hook bash` moves the workflow to `testing` before the guard reads it, so a passing test never sees `reviewing` or `reviewed`. The request-behind-the-run rule above is what stops a test→review→test loop; the ordering was left alone because judging the guard on the pre-run state would also suppress a build→test chain requested after a review (MUX-213).

## Deploy-Run-Watch Chain

When a deploy-apply command succeeds, the hook triggers a run→watch chain:

1. Deploy agent runs `cdk deploy` (or `terraform apply`, `pulumi up`, etc.)
2. `hook bash` detects deploy-apply command completed
3. If exit code 0: hook sends `request:run` to the run agent
4. Run agent executes validation commands (AWS resource health, API smoke tests)
5. If run succeeds: hook sends `request:watch` to the watch agent
6. Watch agent monitors logs (CloudWatch, k8s, Docker) and reports findings to edit
7. On failure at any step: hook notifies edit directly with error details

Preview commands (`cdk diff`, `terraform plan`) are logged to deploy history but do **not** trigger the chain. Deploy failures transition the workflow state to `deploy-failed`.

The run→watch step is gated by a **`command_match` allowlist** — the run chain's `OnSuccess` is a first-match-wins action array (`runWatchActions()` in `bus/profile.go`) where each action carries one `command_match` condition for a verification-run shape (`aws *` invocations, first-token-anchored `.sh` script executions such as `bash *.sh`, `./*.sh`, `scripts/*.sh`). Commands matching no shape fire nothing, so incidental reads in the run window (`cat`, `ls`, `grep`) never trigger a watch request; `muxcode *` commands are additionally excluded via `command_not_match`. Patterns anchor the script to the first token because glob `*` spans spaces — a bare `*.sh *` would also match `ls -la x.sh`, a read of a script path rather than an execution. See [`run-chain-watch-overfire`](requirements/completed/MUX-084-run-chain-watch-overfire.md); integration test: `scripts/test-run-chain-scope.sh`.

The watch chain is gated the same way, on **all three** of its branches ([MUX-177](requirements/completed/MUX-177-watch-chain-fires-every-bash-call-with-raw-command-payload.md)): `OnSuccess`, `OnFailure` and `OnUnknown` are each `watchNotifyActions()` (`bus/profile.go`) — one first-match-wins action per log-reader shape in `watchLogShapes` (`tail *`, `journalctl *`, `zcat *`, `aws logs *`, `aws cloudwatch *`, `gcloud logging *`, `az monitor *`, `kubectl logs *`, `kubectl get events [*]`, `docker logs *`, `docker-compose logs *`, `stern *`, `log show [*]`, `log stream [*]`, `xcrun simctl spawn * log show*`/`log stream*`), each carrying `first_command_match: <shape>` and `command_not_match: "muxcode *"` and sending edit a `notify` — plus one action per input-file glob in `watchLogGrepFiles` (`*.log`, `*/log/*`, `*/logs/*`) carrying `grep_files_match: <glob>` instead, so a `grep` is a log read only when one of its **file operands** matches: `grep ERROR app.log` is, `grep -rn app.log src/` — a code grep whose search pattern happens to say `.log` — is not (PR #177 review; the grep globs used to sit in `watchLogShapes` as `grep *.log *`, which read that code grep as a log read). Anything else run in the watch pane — `ps`, `ls`, `echo`, a scratch heredoc, a `nohup muxcode inbox …` listener, a `muxcode send` — notifies nothing. Before this the watch chain carried no conditions at all, so on 2026-09-10 every bash call in the watch pane sent edit a notice with the raw command as its body, four-line shell blocks included. The shapes use `first_command_match` rather than `command_match` because they must survive a `cd <dir> &&` or env-assignment prefix, and a `cd * && tail *` glob cannot do that safely — its first `*` spans later `&&`s and quoted text. Since the PR #177 review the condition reads the command's **first shell statement alone** (`firstStatement`: `parseShellStatements`, then a leading `cd … &&` dropped, env assignments stripped, trimmed), so no later statement is reachable at all — `cd /repo; echo "x && tail app.log"` is not a log read, and an indented `  tail app.log` is one (see [Condition types](#condition-types)). The run chain is unchanged. Pinned by `TestWatchChainLogAllowlist` and `TestCommandNotMatch` (`bus/conditions_test.go`) and, through the real hook, `TestWatchRoleChainGate` (`bus/hook_test.go`); integration test: `scripts/test-watch-chain-gate.sh` (floor 18 — seven scratch calls notify nobody while each still writes its history row and a bare bus call writes no row at all, log reads on exit 0 and 1 and behind a `cd` notify edit, multi-line blocks reach edit and analyze bounded, and no message in any inbox holds a newline or exceeds 500 bytes).

## Conditional chains

Chain actions support condition expressions that control when they fire (`ChainAction.Conditions`, 22 types since `run_retried`, MUX-268). Conditions are evaluated as AND logic — all conditions in an action must pass for it to fire. Subscriptions share the mechanism. The run chain's `OnSuccess` is a `command_match` allowlist so watch fires only for verification runs, and a run failure still notifies for any command, deliberately. `graph validate` rejects any builtin or `requires_spec` template that reaches implementation work without the freshness check (`branch_behind` / `upstream_touches_spec_files`, below).

### Condition types

| Condition | Value | Passes when |
|-----------|-------|-------------|
| `files_match` | glob pattern | Any changed file matches the pattern |
| `files_not_match` | glob pattern | No changed file matches the pattern |
| `branch_match` | regex | Current branch name matches |
| `branch_not_match` | regex | Current branch name does not match |
| `command_match` | glob pattern | The triggering command matches the pattern |
| `command_not_match` | glob pattern | The triggering command does not match the pattern — tested against the raw command **and** its prefix-stripped form (`stripCommandPrefix`: one leading `cd <dir> &&`, then env assignments, removed), so `muxcode *` also excludes `cd dir && muxcode send …` and `VAR=1 muxcode …` ([MUX-177](requirements/completed/MUX-177-watch-chain-fires-every-bash-call-with-raw-command-payload.md)). A pattern matching either form fails the condition, so this can only exclude more commands: it narrows the run chain's own `muxcode *` exclusion the same way and never widens what fires |
| `first_command_match` | glob pattern | The triggering command's **first shell statement** matches the pattern — `firstStatement`: the command split by `parseShellStatements`, a leading `cd <dir> &&` dropped (`dropLeadingCd`), env assignments stripped, whitespace trimmed. `cd /repo && tail app.log` matches `tail *`, `AWS_PROFILE=x aws logs tail …` matches `aws logs *`, `ls; tail app.log` matches neither. Added for the watch chain's log-reader gate (MUX-177). Not `command_match` with a `cd * && tail *` shape, because glob `*` spans spaces, `&&` and quoted text: `cd /repo && echo "example && tail app.log"` matched that shape and read as a log read (the Phase 1 review's must-fix). It first read the whole command after `stripCommandPrefix`; the PR #177 review found that still reached a later statement — `cd /repo; echo "x && tail app.log"` read as a log read, and an indented `  tail app.log` went unanchored — so it now splits into statements **before** stripping and matches the first alone |
| `grep_files_match` | glob pattern | The first statement is a `grep` (by basename) and one of its **input-file operands** matches the pattern. `grepFileOperands` drops options and their operands (`--` ends option parsing; options may follow operands, as GNU grep permutes them) and drops the first bare operand as the search pattern unless `-e`/`-f` or `--regexp`/`--file` supplied it. The watch chain's log-grep gate (`watchLogGrepFiles`: `*.log`, `*/log/*`, `*/logs/*`): `grep ERROR app.log` and `grep -c foo /var/log/system` match, `grep -rn app.log src/` does not — a glob over the whole call cannot tell an operand from the search expression, so the former `grep *.log *` shape read that code grep as a log read (PR #177 review). Pinned by `TestWatchChainLogAllowlist` (`bus/conditions_test.go`) |
| `env_set` | env var name | Environment variable is set and non-empty |
| `env_equals` | `VAR=value` | Environment variable equals the specified value |
| `output_contains` | substring | Command output contains the substring |
| `output_token` | sentinel token (non-empty string) | The output carries the token as a **whole word** in at least one occurrence not negated by the word before it (`evalOutputToken`, `bus/output_token.go`). A letter, digit, `-` or `_` on either side joins the token to its neighbour (`isTokenEdgeChar`), so `NOT-CI-GREEN` is no occurrence of `CI-GREEN`; a quote does not, so `'CI-GREEN'` counts. An occurrence is negated when the word immediately before it — skipping only whitespace, opening brackets, single and double quotes, backticks and `*`, never sentence punctuation; the apostrophe is a word character here alone, so `isn't` reads whole — is `not`, `no`, `never`, `without`, `nor`, or `isn't`/`wasn't`/`aren't`/`weren't` (with or without the apostrophe), case-insensitive: `CI RED (not CI-GREEN)` fails, `No. CI-GREEN` passes. One un-negated occurrence is enough, whatever else the output says. The graph sentinel test: every builtin template's sentinel condition uses it (`ON-MAIN`, `DEFECT-ACTIVATED`, `CI-GREEN`, `PR-CONFIRMED`, `SUITE-FAILED`, `NO-ACTIONABLE-COMMENTS`), while `output_contains` keeps its substring meaning for chain configs. Added 2026-11-27, when watch answered a red PR "CI RED (not CI-GREEN)", the `55-defect-backlog-loop`'s substring `ci-green` condition read success and dispatched the merge — only the commit agent declining stopped it |
| `exit_code` | integer | Command exit code equals the value |
| `spec_phases_remaining` | `true`/`false` | The active spec still has (or has no) phase with an open box — the spec-driven loop condition |
| `spec_closed_out` | `true`/`false` | The session repo's current branch has no spec still in `docs/requirements/drafts/` (`BranchSpecCloseout`; no spec at all passes). Fails closed when the repo or the spec cannot be read. Its refusal text is the node's output, which `110-pr-merge`'s `spec-gate` shows. See [PR spec close-out guard](architecture.md#pr-spec-close-out-guard) |
| `spec_phase_committable` | guarded commit node id | The active spec's current phase is complete in the tree and not at HEAD — the same `phaseCommitReady` predicate as the named node's `phase-progress` guard; graph runs only |
| `spec_branch` | `true`/`false` | The session repo's current branch is the active spec's id or starts with `<id>-` (`MUX-178-<slug>`); `false` passes off it. Fails closed — no active spec, a pointer outside the repo, a detached HEAD or an unresolvable repo dir all fail — so `50-spec-to-pr` routes to its branch gate rather than committing phases on `main`. Reads the session repo, not `ctx.Branch`: on the graph road the evaluator is the daemon, whose cwd is not the checkout |
| `branch_behind` | `{"max": N}` (N ≥ 1), `{}` or `true` | The session repo's branch is fewer than N commits behind a freshly fetched `origin/main`, counted from `merge-base HEAD origin/main` — never `@{upstream}` (`BranchFreshness`, MUX-166). `{}` or `true` takes N from `MUXCODE_FRESHNESS_MAX_BEHIND` (default 5); any other key or shape is a validation error. Fails for any value while the branch is unmeasured — a failed fetch, no merge base, a fetch older than `MUXCODE_FRESHNESS_MAX_FETCH_AGE`, an unreadable spec, unmerged paths or a rebase in progress |
| `upstream_touches_spec_files` | `true`/`false` | Whether `origin/main`'s changes since the merge base touch a file the active spec names (its Key files table and the current phase's backticked paths, `SpecNamedFiles`) equals the value. With no active spec — templates 60, 80 and 90 — the files are those the branch itself changes since the merge base, committed or not, plus untracked non-ignored files (`branchChangedFiles`). Fails for **either** value while unmeasured: unknown is never "untouched". Shares one measurement and one `branch-freshness` lifecycle row with `branch_behind` per evaluation; `50-spec-to-pr`'s `refresh` node carries both |
| `swiftpm_query` | `true`/`false` | Whether the triggering command is a **SwiftPM query** — a `swift build` or `swift test` (bare or through `xcrun`, after any `cd … &&`/env prefix) whose arguments include a query flag (`--show-bin-path`, `--print-manifest-job-graph`, `--list-tests`/`-l`, `--show-codecov-path`, `--help`, `--version`, …) or spell `swift test list` — equals the value (`swiftPMQuery`, `bus/hook.go`). A predicate rather than a glob because a query is spelled many ways the shell treats alike (a quoted `'list'`, a redirection before it), and it is the same predicate `ClassifyCommand` uses to leave such calls unclassified, so a listing is never recorded as a passing build or suite and the two cannot drift. The run chain's `appleTestRunActions` set it `false` on every `swift test` watch shape: `swift test *` admits `swift test --list-tests`, and a watch request for a listing verified nothing (review, 2026-11-02, PR #175) |
| `own_writes` | An object with exactly one mode | **Graph only** — outside a graph run it fails, there being no run record to read. Routes on the run's own uncommitted doc writes (`CondOwnWrites`, `bus/graph_own_writes.go`, MUX-264; see [Architecture](architecture.md#a-runs-own-doc-writes)). `{"tree_only": true}` passes when every dirty path is the run's own, a clean tree included; `{"pending": true}` passes when the run has an own write uncommitted; `{"story_from": "<node>"}` passes when every own write belongs to the story that node's report selected (`STORY-SELECTED <KEY>`) — its recorded spec stem, or the file's own name, equals the key or starts with `<KEY>-` — and fails when the report names no key. Any other value, a second key, or a `false` is refused by `graph validate`, which also checks that `story_from` names a node of the graph. Fails when the tree or the record cannot be read. Its answer, naming the files it judged, joins the condition node's output, so a gate can show it as `${output:<node>}` |
| `run_retried` | A node id | **Graph only.** Passes once the run has been retried (`CondRunRetried`, `bus/graph_retry_own_work.go`, MUX-268). On a fresh launch it fails, and its output quotes the named node's report — the check that stopped the launch. `57` uses it after a failed `preflight`: a retry goes to `tree-gate`, a fresh launch fails naming the files |

### Action arrays (first-match-wins)

Each chain outcome (`on_success`, `on_failure`, `on_unknown`) accepts either a single action or an array (a `ChainActions` slice). When multiple actions are configured, the first action whose conditions all pass fires — remaining actions are skipped:

```json
{
  "build": {
    "on_success": [
      {
        "target": "deploy",
        "action": "deploy",
        "message": "Deploy to staging",
        "conditions": { "branch_match": "^release/" }
      },
      {
        "target": "test",
        "action": "test",
        "message": "Run tests"
      }
    ]
  }
}
```

In this example, build success on a `release/*` branch sends to deploy; on any other branch, it falls through to test.

### Chain context

`ChainContext` carries runtime state for condition evaluation:

- **Branch** — current git branch name
- **ChangedFiles** — list of uncommitted changed files
- **Command** — the triggering command line (evaluated by `command_match`/`command_not_match`, by `first_command_match` and `grep_files_match` on its first shell statement (`firstStatement`), and by `swiftpm_query` through the `swiftPMQuery` predicate)
- **Output** — command stdout/stderr
- **ExitCode** — command exit code

Git information (branch, changed files) is lazy-loaded via `PopulateGitInfo()` — only called when conditions or message templates reference `${branch}` or `${changed_files}`.

### Message templates

Chain messages support template variables: `${exit_code}`, `${command}`, `${branch}`, `${changed_files}` and `${serve_url}`. Templates are expanded via `ExpandMessageWithContext()` (`ExpandMessage` delegates to it; subscriptions go through `ExpandSubscriptionMessage` under the same rules).

`${command}` is **bounded** at substitution (`boundCommand`, `bus/profile.go`; [MUX-177](requirements/completed/MUX-177-watch-chain-fires-every-bash-call-with-raw-command-payload.md)): a multi-line command is split on CR/LF, each line trimmed, blanks dropped, and the rest joined with ` ⏎ `; past `chainCommandMaxLen` (200 bytes) it is cut at a rune boundary and suffixed `… [truncated N bytes]`, so the truncation is visible in the message. A one-line command within the limit passes through byte-for-byte. Every token is replaced in one pass over the template (`strings.NewReplacer`), so a substituted value is never rescanned — a command carrying a literal `${changed_files}` stays literal rather than expanding after the bound. The limit is sized so the longest default template stays under `validatePayload()`'s no-newline / 500-byte hygiene check, which the raw body failed: a multi-line payload misses the `Bash(muxcode *)` permission glob and prompts instead of delivering, the shape of the 2026-09-10 watch notices. The analyst's copy of a chain outcome (`analystNotice`, shared by `cmd/hook.go`'s `triggerChain` and `cmd/chain.go`) is expanded through `ExpandMessage` as well — it was built from the raw command until `scripts/test-watch-chain-gate.sh` caught a failing heredoc reaching analyze multi-line. Pinned by `TestBoundCommand` (`bus/profile_test.go`), `TestChainMessagesPassValidatePayload` (`cmd/send_test.go`, every default chain action that names `${command}` — run, watch and serve all reached) and `TestAnalystNoticeBounded`.

### CLI

```bash
muxcode chain <event> <outcome> [--verbose] [--files F] [--branch B] [--output O] [--exit-code N] [--command CMD] [--dry-run] [--no-notify]
```

Use `--verbose` to see per-condition PASS/FAIL results. Use `--files`, `--branch`, `--output` to override context values for testing.

## Testing

The diff preview integration can be tested with `scripts/test-diff-split.sh`:

```bash
bash scripts/test-diff-split.sh
```

**Requirements:** Running muxcode session with nvim in `edit.0`.

**Phases:**
1. **Setup** — creates a test file, verifies nvim opens it
2. **PreToolUse (Edit)** — simulates preview hook, verifies diff split (2 windows, diffmode on)
3. **PostToolUse (accepted)** — simulates analyze hook, verifies cleanup (1 window, temp file removed)
4. **Stale cleanup** — simulates rejected edit, ages the temp file, verifies stale diff is cleaned on next preview
5. **Skip patterns** — verifies `MUXCODE_PREVIEW_SKIP` skips matching files
6. **Write tool** — verifies Write tool opens file without diff split (no `old_string`)

`scripts/test-codex-hooks.sh` covers the codex hook road hermetically — the live-captured fixtures fed to every `muxcode hook` subcommand in a scratch bus; floor **39** (37 plus the two evidence-rule cases: a lone `./build.sh` from build passes, the live bundled shape is denied) — and, with `MUXCODE_CODEX_HOOKS_LIVE=1` and a codex ≥ 0.153 on `PATH`, drives a real codex agent through seven live checks; without the gate the live section prints its skip reason.

## Creating Custom Hooks

You can add project-specific hooks alongside the muxcode hooks in `.claude/settings.json`. Hooks are additive — multiple hooks can match the same tool.

Example: add a linting hook that runs after file edits:

```json
{
  "matcher": "Write|Edit",
  "hooks": [
    {"type": "command", "command": "my-lint-hook.sh", "async": true}
  ]
}
```
