# Antigravity CLI and Gemini CLI Providers

**Tracking:** [mkober/muxcode#17](https://github.com/mkober/muxcode/issues/17)

> **Retargeted 2026-12-18** on the user's decision: Antigravity CLI (`agy`) is the primary
> provider and Gemini CLI (`gemini`) is kept for API-key use. Read
> [Retarget](#retarget-user-2026-12-18-antigravity-cli-first-gemini-cli-kept-for-api-keys) and
> [Implementation](#implementation) first. Context and Design below were written for `gemini`
> alone, from documentation, and are kept as history; nothing in them describes `agy`.

Add Google Gemini CLI (`gemini`) as a fifth provider in muxcode's multi-provider architecture, opt-in only. Gemini CLI is structurally the closest to Claude Code of any alternative — it has a full hook system (`BeforeTool`/`AfterTool`), JSON stdin/stdout protocol, exit-code-2 blocking, inline TUI without alternate screen, and MCP support. By its documentation it can run with `SupportsHooks() = true`, as Claude Code and Codex's hook road do, enabling deterministic chains, diff preview, edit guard, and workflow state transitions without degradation.

## Context

### Current providers

| Provider | CLI | Hooks | Chains | Diff preview | Guard | Idle detection |
|----------|-----|-------|--------|--------------|-------|----------------|
| Claude Code | `claude` | Full (`settings.json`) | Deterministic (hook-driven) | PreToolUse → bash script | PreToolUse exit-code-2 | `❯` prompt |
| OpenCode | `opencode` | None (plugin system exists) | Prompt-based (degraded) | Broken (requires plugin) | DenyTools + pane audit | Not supported (TUI) |
| Codex CLI | `codex` | `.codex/hooks.json` on the hook road (table row corrected 2026-12-18) | Hook-driven on the hook road, prompt-based off it | None | Hook guard on the hook road | Heuristic (`>` / "Summarize") |
| Local LLM | `local` | None | Prompt-based (degraded) | None | `IsToolAllowed()` in Go | Not supported (daemon-driven) |

### Current failure mode

Until this spec lands, `MUXCODE_AGENT_CLI=gemini` (or a per-role `MUXCODE_{ROLE}_CLI=gemini`) silently launches the wrong provider: `ResolveProvider()` in `bus/provider.go` recognizes only `opencode`, `codex`, and `local` — any other value falls through the `default:` case to `ClaudeCodeProvider`, so an agent configured for Gemini launches Claude Code with no warning. `install.sh` deliberately omits Gemini from its provider catalogue for exactly this reason (comment above `provider_label()`) — that omission and its comment are removed by this spec's installer phase.

### Gemini CLI capabilities

| Aspect | Gemini CLI | Notes |
|--------|-----------|-------|
| Binary | `gemini` | npm: `@google/gemini-cli`, also Homebrew |
| Hooks | `BeforeTool` / `AfterTool` in `settings.json` | JSON stdin/stdout, exit code 2 = block, matcher patterns |
| Approval | `--approval-mode yolo` | Auto-approve all tools for unattended operation |
| TUI | Inline (no alt screen) | Pane capture works, no `--no-alt-screen` flag needed |
| Models | `gemini-2.5-pro`, `gemini-2.5-flash`, `gemini-2.5-flash-lite` | Aliases: `pro`, `flash`, `auto` |
| Agent files | Not directly equivalent | Context via `GEMINI.md` and `.gemini/system.md` |
| Tool names | `run_shell_command`, `read_file`, `write_file`, `replace`, `grep_search`, `glob` | Different from Claude Code |
| Config | `.gemini/settings.json` (project), `~/.gemini/settings.json` (user) | Similar structure to Claude Code |
| MCP | Full support via `mcpServers` in settings | Same pattern as Claude Code |
| Session resume | `gemini -r "latest"` | Checkpoint-based |
| System prompt | `.gemini/system.md` or `GEMINI_SYSTEM_MD` env var | File-based injection |
| Sandbox | `--sandbox` (Docker/Podman) | Optional isolation |
| Auth | `GEMINI_API_KEY` or Vertex AI (`GOOGLE_APPLICATION_CREDENTIALS`) | Multiple auth paths |

### Why add Gemini CLI

1. **Hook parity** — a full hook system, by its documentation. Diff preview, edit guard, chains, and workflow state transitions work natively without degradation.
2. **Google models** — access to Gemini 2.5 Pro (1M context, strong coding) without routing through OpenCode/OpenRouter.
3. **Cost efficiency** — Gemini 2.5 Flash for command-execution roles (build, test, deploy) at fraction of Claude/GPT cost.
4. **Tool diversity** — web search and web fetch are built-in tools (no MCP server needed).
5. **Free tier** — generous free API quota for experimentation.

### Goal

1. A `GeminiProvider` implementing the `Provider` interface with `SupportsHooks() = true`
2. Hook configuration in `.gemini/settings.json` mirroring Claude Code's `config/settings.json`
3. Agent context injection via a per-role `.gemini/system-<role>.md`, selected with `GEMINI_SYSTEM_MD` (equivalent to `--append-system-prompt`)
4. Full integration: hot reload, provider selector modal, `muxcode config set`, mode cycling
5. Works for all roles — edit (with full diff preview/guard), build, test, review, etc.

## Retarget (user, 2026-12-18): Antigravity CLI first, Gemini CLI kept for API keys

Typed to plan by the user, after trying both CLIs on this machine:

| # | Decision |
|---|----------|
| R1 | **Retarget this spec at Antigravity CLI (`agy`).** It is the primary provider |
| R2 | **Keep support for Gemini CLI (`gemini`) with an API key** |
| R3 | **Add both to `install.sh`** |

**Why.** Google stopped serving personal sign-ins in Gemini CLI on 2026-06-18, by press coverage
and the CLI's own error. On this machine "Sign in with Google" in `gemini` fails with "This client
is no longer supported for Gemini Code Assist for individuals … migrate to the Antigravity suite".
A subscription now works through `agy`; `gemini` still takes a paid API key, a Code Assist
Standard or Enterprise licence, or Vertex AI. The "free tier" reason under
[Why add Gemini CLI](#why-add-gemini-cli) no longer holds for `gemini`.

The spec keeps its id, filename, branch name and issue (#17); only its title and scope change.
The [earlier decisions](#decisions-user-2026-12-18) stand. Decisions 2 and 3 (every role; no
sandbox; the hook guard and tool profile as the boundary) apply to both CLIs. Decisions 1 and 4
and edit's calls were made about `gemini`; where this rewrite carries one over to `agy` it says so.

### Measured on this machine (2026-12-18)

From each CLI's own `--help`, `--version` and listing commands, and one screenshot from the user.
No agent session was started by plan and no hook has been seen to fire.

| Fact | `agy` 1.6.0 | `gemini` 0.74.1 |
|------|-------------|-----------------|
| Binary | `agy`; its usage text calls itself `antigravity` | `gemini` |
| Unattended approval | `--dangerously-skip-permissions`; also `--mode accept-edits\|auto\|plan` | `--approval-mode default\|auto_edit\|yolo\|plan`, `-y` |
| Model flag | `--model`, plus `--effort none\|low\|medium\|high\|xhigh\|max` | `-m` |
| Models | `agy models` lists `gemini-4-hydrogen-low\|medium\|high\|xhigh` for this account (Starter Quota). The in-app picker also shows Gemini 4 Carbon, Gemini 4 Neon, Claude Opus 5.5, Claude Sonnet 5.5 | `--list-models` exists; not run. The `gemini-2.5-*` names in this spec are unverified |
| Per-session settings | `--settings <json or path>`: `settings.json` keys for this session only, never saved; an unknown key is refused | `--policy <files>` (policy engine); `--allowed-tools` is deprecated |
| Agent selection | `--agent <name>`; agent files are `agents/<name>.md` in a customization root (see the live section below) | None. `GEMINI_SYSTEM_MD` is from documentation, not measured |
| Workspace trust | A trust step exists (changelog) | `--skip-trust` |
| Resume | `--continue` (most recent), `--conversation <id>` | `-r latest\|<n>` |
| Compaction | `agy conversations compact` (idle conversations); `AGY_CLI_AUTO_COMPACT_OVERRIDE` | Not measured |
| Hooks | The changelog names `hooks.json`, `PreToolUse` and `PreInvocation` hooks, a `/hooks` screen, and a JSON `decision` in the hook's output | `gemini hooks migrate` (from Claude Code) exists |
| Rule files read | `AGENTS.md`, `GEMINI.md`, `.agents/rules/*.md` (changelog) | `GEMINI.md` (documentation) |
| Sign-in | `agy login`; signed in here with a Google account | Google sign-in refused for a personal account; menu offers API key and Vertex AI |
| Idle prompt | `>` on its own line (user's screenshot) | Not measured |
| Shared server | Sessions attach to a shared local server by default; `--no-server` embeds one | — |

### Measured live 2026-12-18, agy 1.6.0

The user asked edit to measure `agy` live before building. Edit ran two scripts through the run
agent: headless `agy -p` in a scratch git workspace under `/tmp`, trust passed for the session with
`--settings '{"trustedWorkspaces":[<workspace>]}'`, and a workspace `.agents/hooks.json` holding
`PreToolUse` and `PostToolUse` hooks (matcher `*`) and a `Stop` hook. The `PreToolUse` hook printed
`{"decision":"deny"}` for one marked command and allowed the rest. Plan read the raw output; it
matches what follows.

| Test | Launch | Result |
|------|--------|--------|
| T1 | default mode | `PreToolUse` fired for `run_command`; the deny was honoured, the command did not run |
| T2 | `--dangerously-skip-permissions` | Same: fired, deny honoured, command not run. **The third-party report that this flag skips `PreToolUse` (on 1.1.21) does not hold on 1.6.0** |
| T3 | `--mode auto` | Same: deny honoured |
| T4 | `--dangerously-skip-permissions`, allowed command | `PreToolUse` and `PostToolUse` fired; the command ran |
| T5 | `--dangerously-skip-permissions`, file write | Tool name `write_file`; both hooks fired. **Its argument key names were not captured** |
| T6 | `--agent muxrole` with `.agents/agents/muxrole.md` | The file's body was applied as the system prompt. `agy agents` did not list the workspace agent, but `--agent` resolved it |

Shapes seen live:

- **Shell tool:** name `run_command`, command at `toolCall.args.CommandLine`.
- **`PreToolUse` stdin, top-level keys:** `artifactDirectoryPath`, `conversationId`, `cwd`,
  `hookEventName`, `lastUserInput`, `modelName`, `rootConversationId`, `stepIdx`,
  `toolCall{args,id,name}`, `transcriptPath`, `workspacePaths`.
- **`Stop` stdin:** `continuationActive`, `conversationId`, `cwd`, `error`, `executionNum`,
  `fullyIdle`, `hookEventName`, `modelName`, `rootConversationId`, `terminationReason`
  (`NO_TOOL_CALL` on a normal turn end), `transcriptPath`, `workspacePaths`. A `Stop` event with
  `fullyIdle` true marks a turn's end.
- **Transcript:** `transcriptPath` exists on disk, a JSONL file under
  `~/.gemini/antigravity-cli/brain/<conversationId>/`. Its line format was not read.
- **Default model on this account:** `gemini-4-hydrogen-low`.

Second measurement, same day (edit, through the run agent; plan read the raw output):

| Tool | `toolCall.args` keys |
|------|----------------------|
| `run_command` | `CommandLine` |
| `write_file` | `Path` (absolute), `Content` |
| `edit_file` | `Path`, `Target` (the text replaced), `Replacement` (the new text) |
| `read_file` | `Path` |

The guard's path key for an `agy` write is `Path`, on both `write_file` and `edit_file`.

The transcript (`transcript_full.jsonl`) is one JSON object per step, snake_case keys:

| Step `type` | Fields beyond `step_index`, `source`, `type`, `status`, `created_at` |
|-------------|------------------------------------------------------------------------|
| `USER_INPUT` | `content` — the request |
| `PLANNER_RESPONSE` | `model`, token counts, and either `tool_calls` `[{name, args}]` (same `args` keys as the hook payload) or `content` (the final reply) |
| `GENERIC` | `content` beginning "Created At: … Completed At …" — the tool result steps |

What that means for the witness:

- **A transcript tool call carries no id.** A hook row cannot be matched by `toolCall.id`; it is
  matched by step position, which the third measurement below shows is exact.

Third measurement, same day (edit; plan read the raw output): one headless call running
`echo first; true` then `echo second; false`.

| Fact | Seen |
|------|------|
| Hook `stepIdx` | Equals the transcript `step_index` of that call's **result** step (`GENERIC`), not of the `PLANNER_RESPONSE` that issued it. `PreToolUse` and `PostToolUse` both carried 2 for the first command and 4 for the second; the issuing steps were 1 and 3 |
| Result step | Keys `content`, `created_at`, `exit_code`, `source`, `status`, `step_index`, `type`. `exit_code` was 0 and 1; `content` reads "Created At: … Completed At: … Command exited with code N. Command output: …" |
| The command | In the issuing `PLANNER_RESPONSE` step's `tool_calls[].args.CommandLine`, one `step_index` lower in this run; with several calls in one response the result steps follow in order |
| `PostToolUse` payload | Its `error` field was empty for the command that exited 1. **A non-zero exit is not a tool error to `agy`, so the hook payload alone cannot tell a failed command from a passing one.** The transcript's `exit_code` is the only source of the outcome |

So the witness can confirm both the command and how it ended: hook `stepIdx` → the transcript step
with that `step_index` → `type` `GENERIC` with `exit_code` → its command from the issuing step.
Phase 7 is buildable as M3 intends. The same fact reaches further than the witness: `muxcode hook
bash` itself must read an `agy` command's exit code from the transcript, as it does for Codex, or
no chain can fire on it (Phase 3).

Fourth and fifth measurements, same day (edit; plan read the raw output) — when the result step
reaches disk:

| Measurement | Seen |
|-------------|------|
| Fourth: `PostToolUse` read the transcript itself, retrying for 2 s | For `stepIdx` 2, 4 and 8 the result step was **never** on disk during `PostToolUse`: the transcript held exactly `stepIdx` lines, steps 0 to `stepIdx`−1. `agy` writes the result step only after the hook returns. Hooks run synchronously, so waiting inside `PostToolUse` only blocks `agy` |
| Fifth: `PostToolUse` noted each `stepIdx` as pending; `PreInvocation` and `Stop` looked them up | At the next `PreInvocation` and at `Stop`, every pending step was on disk as a `GENERIC` result with the right `exit_code` (step 2 → 0 for `true`, step 4 → 1 for `false`) |

`PreInvocation` fires before each follow-up model call, after the tool result is appended. `Stop`
fires once at the turn's end, which covers a command that was the turn's last tool call.

The design that follows (edit's reading, a consequence of the measurement, not a user decision):
on `agy`, `muxcode hook bash` cannot write its history row at `PostToolUse`. `PostToolUse` records
the call as pending; the next `PreInvocation` or `Stop` reads its `exit_code` from the transcript,
writes the row then, and the chain fires from that. A build or test result on `agy` therefore
lands one hook later than on Claude — at the model's next call or the end of its turn.
- The model reads `gemini-helium-low` in the transcript and `gemini-4-hydrogen-low` in the hook
  payload; naming differs between surfaces, so nothing should match on it.

From `agy`'s own shipped docs (`~/.gemini/antigravity-cli/builtin/skills/agy-customizations/docs/`
and the `migrate-agent-settings` skill) — read, not live-tested. These replace the third-party
guides the first retarget cited:

- **Where hooks live:** `hooks.json` in a customization root — the workspace's `.agents/` (also
  `.agent/`, `_agents/`, `_agent/`), found walking up from the working directory to the repo root,
  or `~/.gemini/config/` globally. Hooks are named at the top level; several named hooks for one
  event merge and run in order. A hook's working directory is the directory holding `hooks.json`,
  not the workspace root.
- **Events:** `SessionStart`, `PreToolUse`, `PostToolUse`, `PreInvocation`, `PostInvocation`,
  `Stop`.
- **Blocking:** exit 0 and print `{"decision":"deny","reason":"…"}`. **Not exit code 2.**
  `PreToolUse` can also answer `ask` or `force_ask`, and rewrite the tool's arguments.
- **Fail open:** a user or workspace hook that exits non-zero, times out, is missing, or prints
  invalid JSON or an unknown decision is logged and the tool call **proceeds**. Only
  organization-required hooks fail closed, and how to declare one is not in these docs.
- **Agent files:** `agents/<name>.md` in a customization root. Frontmatter `name`, `description`,
  `mainAgent`, `subagent`, `tools`; the body is the system prompt. Native tool names: `read_file`,
  `edit_file`, `write_file`, `run_command`, `manage_task`, `search_web`. An omitted `tools` list
  gets a small read-only default.

What this settles, and what it does not:

| Question | Now |
|----------|-----|
| Which flag runs `agy` unattended | **Settled:** `--dangerously-skip-permissions`. The hook guard still runs under it, so decision 3's boundary holds for `agy` |
| How a role's prompt reaches `agy` | **Settled:** a per-role agent file, `.agents/agents/<role>.md`, selected with `--agent <role>`. This is decision 4's "one file per role" in `agy`'s form; `GEMINI_SYSTEM_MD` stays `gemini`-only |
| Per-role tool list on `agy` | **Settled by fact:** the agent file's `tools` list carries it per role, with the hook guard as the enforcing half — both halves decision 3 names |
| Exit code 2 as the block signal | Does not apply to `agy` |
| New risk | **Fail open.** If muxcode's own hook crashes or prints bad JSON, `agy` runs the tool anyway. The phases make the `agy` hook always exit 0 with valid JSON and pin it with a test; a crash outside that path still bypasses the guard, and that is recorded under Known limitations |
| Still unmeasured | Everything about the interactive TUI, including whether `PreInvocation` and `Stop` behave there as they did headless — idle prompt, typed wake-up, compaction, trust and sign-in prompts; hot reload |

### Decisions after the measurement (user, 2026-12-18)

Typed to edit in answer to its questions, relayed to plan. They close the three Deferred items.

| # | Question | Decision |
|---|----------|----------|
| M1 | Files muxcode did not write | **Merge, never clobber.** muxcode adds or refreshes only its own named entry in `.agents/hooks.json` and never touches other named hooks. If a role's `.agents/agents/<role>.md` exists and muxcode did not write it, that role's launch is refused with a message naming the file. The `agy` files muxcode generates — its agent files and any file it creates — are gitignored, as the `.codex` files are. The same never-clobber rule applies to an existing `.gemini/settings.json` |
| M2 | An `agy` hook event the guard cannot parse | **Allow**, as the Claude guard does today. The hook still always exits 0 with valid JSON |
| M3 | History-row witness | **Build `agy`'s witness in this spec**, against the transcript format edit is measuring. `gemini` rows stay evidence of last resort until it has an API key |
| M4 | `gemini` per-role tool list | **The hook guard alone.** No `--policy` file |
| M5 | The name of an `agy` agent file (typed to edit after Phase 2 was committed) | **`muxcode-<role>`**: the file is `.agents/agents/muxcode-<role>.md`, its frontmatter `name` is `muxcode-<role>`, and the launch passes `--agent muxcode-<role>`. `agy` ships built-in agents (`self`, `browser`, `research`), and its own `migrate-agent-settings` skill says to rename on a clash; with `--agent research`, `agy` may pick its built-in over `.agents/agents/research.md`. Whether it does was not measured. Phases 1 and 2 were built and committed with `<role>`; the rename is Phase 3 work, and wherever this spec still says `<role>` for the `agy` agent file or `--agent`, read `muxcode-<role>` |

Plan's readings, for the user to correct if wrong:

- **M4** answers "who enforces the per-role list", so for a `gemini` event the guard refuses a tool
  outside the role's translated profile. The guard does not do that for Claude today — Claude gets
  its list as launch flags — so this is new guard behaviour, for `gemini` only.
- **M1** needs a way to tell muxcode's files from the user's. muxcode marks each file it writes;
  a file without the mark is the user's.
- **M1, a consequence:** a `.agents/hooks.json` that already existed is the user's file and may be
  tracked. Adding muxcode's entry to it shows up as a change in `git status`. Only a file muxcode
  created is gitignored.

### What changed about decision 1

Decision 1 (build hermetic, live checks post-merge) was made when neither CLI was installed. The
user then asked for `agy` to be measured live first, and the results are above. The build itself
stays hermetic; the measurements replace guesses in it. One measurement remains inside the phases
(Phase 3's first item), because the guard cannot be written without it.

## Decisions (user, 2026-12-18)

The user asked to work this spec and answered four questions, typed to edit and relayed to plan.
The criteria and phases below are rewritten to them. Where this section and the older Design text
disagree, this section wins.

| # | Question | Decision |
|---|----------|----------|
| 1 | Prerequisites — `gemini` is not installed here and there is no API key | **Build hermetic now.** The provider is built and tested against a fake `gemini` stub. Every criterion that needs a live Gemini agent — launch and reply, diff preview, guard block, chain firing, hot reload, and verifying the idle prompt, the hook stdin JSON shape, the compaction command and the model names — moves under `### Post-merge`, so the PR ships without them |
| 2 | Role scope | **Every role may run on Gemini, edit included**, as the spec says |
| 3 | Read-only roles | **`--approval-mode yolo` for every role**, with muxcode's hook guard and the tool profile enforcing the role boundary, as for review under [MUX-157](../completed/MUX-157-role-boundary-an-agent-can-ignore.md). No `auto_edit` and no Gemini sandbox |
| 4 | System prompt file | **One file per role**, `.gemini/system-<role>.md`, selected at launch with `GEMINI_SYSTEM_MD` |

### Edit's calls (not confirmed by the user)

Made by edit where the user was not asked. Each stands until the user says otherwise.

| Topic | Edit's call |
|-------|-------------|
| Integration test | A hermetic `scripts/test-gemini-provider.sh` with a fake `gemini`, as a real checkbox and the run's gate. A live-session script that skips without the CLI and key is a post-merge item |
| Model names | Stay as written (`gemini-2.5-pro`, `gemini-2.5-flash`, `gemini-2.5-flash-lite`, default flash), marked unverified. Verifying them is a post-merge item |
| Shipping | Follows from decision 1: the PR does not wait on the live criteria |
| Hook JSON shape (open question 3) | Build to the shape the current Gemini CLI docs give and isolate the parsing in one function, so the post-merge live check can correct it in one place |
| Idle prompt and compaction (open questions 1, 2) | Implement from the CLI docs; the stub mirrors them; confirmation is post-merge |
| Shared settings (open question 4) | One shared `.gemini/settings.json` holding the hooks, which find the role from the environment, as the Claude and Codex hooks do. Only the system prompt is per role |
| `GEMINI.md` (open question 5) | muxcode does not create or edit a project-root `GEMINI.md`. Role context goes through the per-role system file |

### What the decisions change in this spec

- **Nothing here has met a real Gemini CLI.** The capability table, flags, tool names, hook event
  names and JSON shapes in Context and Design were written from documentation and are unverified.
  The hermetic build proves muxcode's side against a stub that mirrors the docs. It proves nothing
  about Gemini.
- **Design §5** (one `.gemini/system.md`) is replaced by decision 4.
- **Design §6** (`auto_edit` for read-only roles) is replaced by decision 3.
- **Design §2** `tools.allowed` in the shared settings file cannot hold a per-role list — the hook guard enforces it for `gemini` (M4).

### Corrections against today's code (2026-12-18)

The spec predates much of the provider code. These are corrections of fact, not decisions:

| Spec said | Today |
|-----------|-------|
| Gemini is the "fifth provider" | The resolver knows four: `claude`, `opencode`, `codex`, `local` (`providerOrder`, `bus/provider_options.go`). Gemini is the fifth entry in that list |
| Codex has no hooks | Codex has a hook road (`.codex/hooks.json`, `CodexHooksActive`); `CodexProvider.SupportsHooks()` is true on it. Gemini would be the third provider with hooks, not the first alternative |
| The `Provider` interface as listed in Design §1 | It also has `SelfPollsInbox()` and `PaneIsEvidence()`, and `SendWakeUp(session, role string, force bool)` takes a force flag and returns `ErrInjectionSkipped` when it skips. Gemini's answers: `SelfPollsInbox()` false (no background listener; the daemon's typed wake delivers), `PaneIsEvidence()` false (hooks report) |
| Hook JSON is parsed in `cmd/hook.go` | Parsing is `ParseToolEvent` into `ToolEvent` in `bus/hook.go`, with the Codex dialect folded in by `bus/hook_codex.go`. The Gemini dialect is folded in the same way |
| Runtime override at `/tmp/muxcode-bus-{session}/config/build.env` | `$(muxcode bus-dir)/config/{role}.env` (`RuntimeOverridePath`); the bus directory is under `$XDG_STATE_HOME`, never `/tmp` (MUX-208) |
| Selector entry added in `AvailableProviders()` | Entries come from `providerOrder`, `providerDisplayName` and `hardcodedFallbackModels`, with `config/models.conf` read first |
| `SendWakeUp` types into the pane directly | Every typed injection goes through the injection guard: it captures the pane first and refuses a bare shell prompt |
| Phase 7 edits `CLAUDE.md` and four docs files | Docs under `docs/` are written by plan; `CLAUDE.md` gets one or two lines and a link |
| `roleDefaultCLI` "won't return gemini unless changed" | Unchanged by this spec: Gemini is opt-in only, and a provider change is user-approved |

### Open points after the rewrite

The three points first listed here — an existing settings file, the per-role tool list and the
history-row witness — and two more the retarget raised were all answered on 2026-12-18; the table
under [Deferred](#deferred) says by what and where each is built.

## Design

### 1. Provider implementation

New `GeminiProvider` struct implementing the full `Provider` interface:

```go
type GeminiProvider struct{}

func (p *GeminiProvider) Name() string           { return "gemini" }
func (p *GeminiProvider) SupportsHooks() bool    { return true }
func (p *GeminiProvider) IdlePromptChar() string { return ">" }
```

**Key method behaviors**:

| Method | Behavior |
|--------|----------|
| `ConfigureLaunch` | Resolve model, write `.gemini/system.md`, configure approval mode |
| `BuildExecArgs` | Returns `gemini` with `--approval-mode yolo -m <model>` |
| `IsIdle` | Detect Gemini's input prompt in pane (TBD — needs testing) |
| `IsAlive` | Check pane for running gemini process |
| `ClassifyPane` | Detect startup states (trust prompt, API key prompt) |
| `AcceptStartup` | Handle trust/auth prompts |
| `SendWakeUp` | Inject "You have new messages" via send-keys (same as Claude Code) |
| `Compact` | Send `/compact` or equivalent (TBD — check if Gemini has compaction) |
| `WriteAgentConfig` | Write `.gemini/settings.json` with hooks + `.gemini/system.md` with prompt |
| `DetectTaskCompletion` | Not needed — hooks handle this |

### 2. Hook configuration

Gemini CLI hooks use the same conceptual model as Claude Code but different JSON structure. `WriteAgentConfig` generates `.gemini/settings.json`:

```json
{
  "hooks": {
    "BeforeTool": [
      {
        "matcher": "run_shell_command",
        "hooks": [{"type": "command", "command": "muxcode hook guard"}]
      },
      {
        "matcher": "write_file|replace",
        "hooks": [{"type": "command", "command": "muxcode-preview-hook.sh"}]
      },
      {
        "matcher": "read_file|run_shell_command|grep_search|glob",
        "hooks": [{"type": "command", "command": "muxcode-diff-cleanup.sh"}]
      }
    ],
    "AfterTool": [
      {
        "matcher": "write_file|replace",
        "hooks": [{"type": "command", "command": "muxcode hook analyze"}]
      },
      {
        "matcher": "run_shell_command",
        "hooks": [{"type": "command", "command": "muxcode hook bash"}]
      }
    ]
  },
  "tools": {
    "allowed": ["read_file", "read_many_files", "grep_search", "glob", "list_directory"]
  }
}
```

### 3. Hook JSON translation

Gemini's hook JSON format differs from Claude Code's. The hook scripts (`muxcode-preview-hook.sh`, `muxcode hook guard`, `muxcode hook analyze`) currently parse Claude Code's JSON format. They need adaptation to also handle Gemini's format.

**Claude Code hook JSON (stdin)**:
```json
{
  "tool_name": "Edit",
  "tool_input": {
    "file_path": "/path/to/file",
    "old_string": "...",
    "new_string": "..."
  }
}
```

**Gemini CLI hook JSON (stdin)** (expected — needs verification):
```json
{
  "tool": "replace",
  "args": {
    "file_path": "/path/to/file",
    "old_string": "...",
    "new_string": "..."
  }
}
```

A translation layer (or detection in hook scripts) normalizes the format:

```bash
# In muxcode-preview-hook.sh — detect provider format
TOOL_NAME=$(echo "$EVENT_JSON" | jq -r '.tool_name // .tool // empty')
FILE_PATH=$(echo "$EVENT_JSON" | jq -r '.tool_input.file_path // .args.file_path // empty')
OLD_STRING=$(echo "$EVENT_JSON" | jq -r '.tool_input.old_string // .args.old_string // empty')
```

### 4. Tool name mapping

Gemini uses different tool names than Claude Code. The tool profile system needs mapping:

| Claude Code tool | Gemini CLI tool | Notes |
|-----------------|-----------------|-------|
| `Bash(*)` | `run_shell_command` | Shell execution |
| `Read(*)` | `read_file` / `read_many_files` | File reading |
| `Write(*)` | `write_file` | Full file write |
| `Edit(*)` | `replace` | In-place edit (old_string/new_string) |
| `Grep(*)` | `grep_search` | Search |
| `Glob(*)` | `glob` | File pattern matching |
| `WebSearch(*)` | `google_web_search` | Built-in (no MCP needed) |
| `WebFetch(*)` | `web_fetch` | Built-in (no MCP needed) |

The `ResolveTools()` function in `bus/profile.go` currently returns Claude Code glob patterns. For Gemini, it needs to translate these into Gemini tool names for the `tools.allowed` / `tools.exclude` config.

### 5. Agent context injection

> Superseded by decision 4: one `.gemini/system-<role>.md` per role, selected at launch with
> `GEMINI_SYSTEM_MD`. The single-file sketch below is kept as history.

Claude Code uses `--append-system-prompt` for shared bus instructions. Gemini uses `.gemini/system.md`:

```go
func (p *GeminiProvider) WriteAgentConfig(role string) error {
    // Write system prompt with bus instructions
    prompt := BuildSharedPrompt(role)
    agentBody := resolveAgentBody(role)  // from agent definition file
    
    systemMd := agentBody + "\n\n" + prompt
    os.WriteFile(".gemini/system.md", []byte(systemMd), 0644)
    
    // Write settings.json with hooks
    settings := buildGeminiSettings(role)
    os.WriteFile(".gemini/settings.json", []byte(settings), 0644)
    
    return nil
}
```

### 6. Approval mode

For unattended agent operation, Gemini needs `--approval-mode yolo`:

```go
func (p *GeminiProvider) BuildExecArgs(cfg *LaunchConfig) (string, []string) {
    args := []string{"--approval-mode", "yolo"}
    
    // Model selection
    if cfg.Model != "" {
        args = append(args, "-m", cfg.Model)
    }
    
    // Skip workspace trust check
    args = append(args, "--skip-trust")
    
    return "gemini", args
}
```

> Superseded by decision 3: every role launches with `--approval-mode yolo`. The sentence this
> note replaces gave read-only roles `auto_edit`, which prompts for shell commands and would stall
> an unattended agent.

### 7. Idle detection

Gemini CLI renders an inline prompt when idle. The exact character/pattern needs testing, but initial approach:

```go
func (p *GeminiProvider) IsIdle(session, role string) bool {
    target := PaneTarget(session, role)
    cmd := exec.Command("tmux", "capture-pane", "-t", target, "-p", "-S", "-5")
    out, err := cmd.Output()
    if err != nil {
        return false
    }
    // Look for Gemini's input prompt indicator
    lines := strings.Split(strings.TrimSpace(string(out)), "\n")
    for i := len(lines) - 1; i >= 0; i-- {
        trimmed := strings.TrimSpace(lines[i])
        if trimmed == ">" || strings.HasSuffix(trimmed, ">") {
            return true
        }
    }
    return false
}
```

### 8. Wake-up notifications

Since Gemini CLI has hooks and an inline prompt (similar to Claude Code), wake-up uses the same send-keys pattern:

```go
func (p *GeminiProvider) SendWakeUp(session, role string) error {
    target := PaneTarget(session, role)
    msg := latestInboxMessage(session, role)
    if msg == "" {
        msg = "You have new messages"
    }
    return tmuxSendKeys(target, msg)
}
```

### 9. Provider selector integration

Add Gemini to `AvailableProviders()`:

```go
{
    Name:    "Gemini CLI",
    CLI:     "gemini",
    Models:  []string{"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite"},
    Default: "gemini-2.5-flash",
},
```

### 10. Configuration resolution

| Priority | Source | Example |
|----------|--------|---------|
| 1 | Runtime override | `$(muxcode bus-dir)/config/build.env` → `MUXCODE_BUILD_CLI=gemini` |
| 2 | Per-role env var | `MUXCODE_BUILD_CLI=gemini` |
| 3 | Global env var | `MUXCODE_AGENT_CLI=gemini` |
| 4 | Config file | `~/.config/muxcode/config` → `MUXCODE_BUILD_CLI=gemini` |
| 5 | Built-in default | `roleDefaultCLI()` (won't return gemini unless changed) |

### Architecture diagram

```
muxcode reload build --cli gemini --model gemini-2.5-flash
      │
      ├─ Write runtime override: MUXCODE_BUILD_CLI=gemini, MUXCODE_BUILD_MODEL=gemini-2.5-flash
      │
      ├─ GracefulStop("build")
      │
      ├─ GeminiProvider.WriteAgentConfig("build")
      │   ├─ .gemini/settings.json (hooks: guard, preview, analyze, bash chain)
      │   └─ .gemini/system.md (agent body + shared prompt + bus instructions)
      │
      ├─ GeminiProvider.BuildExecArgs()
      │   └─ "gemini --approval-mode yolo -m gemini-2.5-flash --skip-trust"
      │
      ├─ tmux send-keys "muxcode agent launch build" Enter
      │
      └─ Verify alive → remove reload marker → notify edit
```

### Relationship to existing features

| Feature | Interaction |
|---------|------------|
| Diff preview hooks | Works natively — `BeforeTool` matcher on `write_file\|replace` fires `muxcode-preview-hook.sh` |
| Edit guard | Works natively — `BeforeTool` matcher on `run_shell_command` fires `muxcode hook guard` |
| Event chains | Works natively — `AfterTool` fires chain hooks (build→test→review) |
| Workflow state | `AfterTool` on `write_file\|replace` transitions to `StateEditing` |
| Hot reload | Full support — `muxcode reload <role> --cli gemini` |
| Provider selector | Listed in modal with model options |
| Mode cycling | Works for any role slot (edit, research, auto, etc.) |
| `muxcode config set` | Persistent: `muxcode config set build.cli gemini` |
| `checkNonHookEdits()` | Skipped — `SupportsHooks()` returns true |
| Agent health | Standard idle/alive detection |
| OpenCode diff plugin | Independent — Gemini uses hook scripts directly |

## Implementation

Rewritten 2026-12-18, twice: to the [first decisions](#decisions-user-2026-12-18), then to the
[retarget](#retarget-user-2026-12-18-antigravity-cli-first-gemini-cli-kept-for-api-keys). Two
providers are built: `agy` (primary) and `gemini` (API key). Phases 1–9 are hermetic — proved by Go
tests or by the integration script against a fake `agy` and a fake `gemini` — apart from two live
measurements of `agy` the build depends on (the first items of Phases 3 and 7). Nothing is parked;
everything else needing a live CLI is under [Post-merge](#post-merge).

Every CLI-specific value that is not in the two "Measured" sections — a hook JSON field, a prompt
pattern — lives in one named constant or one function, marked unverified, so a live check corrects
it in one place. For `gemini` that is edit's call; plan carried it over to `agy`. Much of `agy` is
now measured; almost nothing of `gemini` is.

### Phase 1: Providers and launch

| File | Change |
|------|--------|
| `bus/provider_agy.go`, `bus/provider_gemini.go` (new) | `AntigravityProvider`, `GeminiProvider`, each the whole `Provider` interface |
| `bus/provider_agy_test.go`, `bus/provider_gemini_test.go` (new) | Launch args, model resolution, capability answers |
| `bus/provider.go` | `case "agy"` and `case "gemini"` in `ResolveProvider()` |
| `bus/provider_options.go` | Both in `providerOrder`, `providerDisplayName`, `hardcodedFallbackModels` |

- [x] `ResolveProvider(role)` returns `*AntigravityProvider` for `agy` and `*GeminiProvider` for `gemini` — by runtime override, `MUXCODE_{ROLE}_CLI` or `MUXCODE_AGENT_CLI`; with none set the role's provider is unchanged (control)
- [x] `agy` launches as `agy --dangerously-skip-permissions --agent <role>` for every role, read-only roles included; no `--sandbox`, no `--mode plan` (decision 3, measured T2) — as built in Phase 1; the agent name becomes `muxcode-<role>` in Phase 3 (M5)
- [x] The `agy` launch trusts the workspace for that session only, through `--settings` (`trustedWorkspaces`); nothing is written to the user's saved `agy` settings — muxcode writes nothing itself; that `agy` does not save `--settings` rests on its own help text, not on a test
- [x] `gemini` launches as `gemini --approval-mode yolo -m <model> --skip-trust` for every role, read-only roles included; no `auto_edit`, no `--sandbox` (decision 3)
- [x] The `gemini` launch environment sets `GEMINI_SYSTEM_MD` to the absolute path of that role's `.gemini/system-<role>.md` and `GEMINI_CLI_TRUST_WORKSPACE=true` (decision 4)
- [x] Both providers answer `SupportsHooks()` true, `SelfPollsInbox()` false, `PaneIsEvidence()` false; `DetectTaskCompletion` returns `(false, false, "")`
- [x] Model resolution — `agy`: `MUXCODE_{ROLE}_MODEL` → `MUXCODE_AGY_MODEL` → no `--model` flag at all, so `agy` uses the account's own default; `gemini`: `MUXCODE_{ROLE}_MODEL` → `MUXCODE_GEMINI_MODEL` → `gemini-2.5-flash`, its ids marked unverified where defined
- [x] The provider selector lists "Antigravity CLI" and "Gemini CLI", each shown installed only when its binary is on PATH and executable
- [x] `roleDefaultCLI` is unchanged: no role defaults to either, pinned by a test

### Phase 2: Agent config

- [x] `gemini`: `WriteAgentConfig(role)` writes `.gemini/system-<role>.md` — the agent definition body plus the shared prompt; two roles leave two files and the second write does not change the first (control)
- [x] `gemini`: one `.gemini/settings.json` holds the `BeforeTool` and `AfterTool` hooks for guard, preview, cleanup, analyze and bash, byte-identical whichever role wrote it
- [x] `agy`: `WriteAgentConfig(role)` writes `.agents/agents/<role>.md` (as built in Phase 2; renamed `muxcode-<role>.md` in Phase 3, M5) — frontmatter `name`, `description`, `mainAgent: true`, `subagent: false` and a `tools` list, with the agent definition body plus the shared prompt as its body; two roles leave two files and the second write does not change the first (control)
- [x] `agy`: the agent file's `tools` list is the role's tool profile in `agy`'s native names (Phase 6); a role with no write tools in its profile gets none in its list
- [x] `agy`: muxcode's hooks are one named entry in `.agents/hooks.json` registering `PreToolUse`, `PostToolUse`, `PreInvocation` and `Stop`, byte-identical whichever role wrote it
- [x] Merge, never clobber (M1): with an existing `.agents/hooks.json` holding other named hooks, `WriteAgentConfig` adds or refreshes muxcode's entry and every other entry is unchanged; a second write changes nothing (control)
- [x] muxcode marks each agent file it writes. A role whose `.agents/agents/<role>.md` (`muxcode-<role>.md` after Phase 3, M5) exists without the mark is not overwritten: that role's launch is refused with a message naming the file, and the file is byte-identical afterwards; a marked file is refreshed (control)
- [x] `gemini`: with an existing `.gemini/settings.json`, muxcode adds or refreshes only its own hook entries and every other key keeps its value; a file it cannot parse is left alone and the launch is refused naming it
- [x] Files muxcode creates for either provider — `.agents/agents/<role>.md`, a `.agents/hooks.json` or `.gemini/settings.json` it created, `.gemini/system-<role>.md` — are gitignored; a file that existed before is not added to the ignore list. Correction, 2026-12-18: there is no existing mechanism to share — in a user's project muxcode ignores nothing today, `.codex` files included. The mechanism is [MUX-263](../backlog/MUX-263-generated-project-files-are-not-gitignored.md)'s; until it lands this item is met by registering these paths for it, or deferred to it. Verified 2026-12-18: deferred to [MUX-263](../backlog/MUX-263-generated-project-files-are-not-gitignored.md) — Phase 2 added these paths to the muxcode repo's own `.gitignore` only; nothing ignores them in a user's project, and nothing checks whether a file existed before
- [x] No hook command names a role; each hook resolves it from its environment (`AGENT_ROLE`, `BUS_ROLE`), as the Claude and Codex hooks do
- [x] muxcode never creates or edits a project-root `GEMINI.md` or `AGENTS.md`, or anything under `.agents/rules/`: existing ones are byte-identical after `WriteAgentConfig` for either provider
- [x] `muxcode reload <role> --cli agy` and `--cli gemini` regenerate that role's config — by the reload step every provider shares (`bus/reload.go`: resolve the provider after the override, then `WriteAgentConfig`); no test runs a reload on either, Phase 9 does

### Phase 3: Hook event parsing

| File | Change |
|------|--------|
| `bus/hook_agy.go`, `bus/hook_gemini.go` (new) | One function each: the only reader of that CLI's hook stdin shape |
| `bus/hook.go` | `ParseToolEvent` folds both dialects into `ToolEvent` |
| `scripts/muxcode-preview-hook.sh` | Reads file path and strings from either dialect |

- [x] Measure, live through the run agent, the argument keys `agy` sends for `write_file` and `edit_file` (path, content, old and new strings), and record them under "Measured live" — the guard and the preview hook cannot read a file event without them — measured 2026-12-18 by edit: `Path`, `Content`, `Target`, `Replacement`
- [x] M5: `agy` agent files are written as `.agents/agents/muxcode-<role>.md` with frontmatter `name: muxcode-<role>`
- [x] M5: the `agy` launch passes `--agent muxcode-<role>` (`BuildExecArgs`, every role)
- [x] M5: a stale muxcode-marked `.agents/agents/<role>.md` left by Phase 2 is removed on write; an unmarked one is left untouched (never clobber)
- [x] M5: tests pin the new name for every role, `research` included, with a control that a user's own unmarked `<role>.md` survives
- [x] The `agy` dialect function reads `CommandLine` for `run_command`, `Path` and `Content` for `write_file`, and `Path`, `Target` and `Replacement` for `edit_file` — filling `ToolEvent`'s command, file path, content, old string and new string
- [x] Each dialect's field names appear in its one function and nowhere else; a test fails if another non-test Go file or hook script names them — pinned for `agy`'s own keys (`TestAgyFieldNamesIsolated`); `gemini` has none to isolate, since its stdin keys are Claude's, per its docs and unverified
- [x] On `agy`, `PostToolUse` for a `run_command` writes no history row and fires no chain: it records the call as pending — `stepIdx`, command, conversation, transcript path — and returns at once, never waiting on the transcript
- [x] The next `PreInvocation` resolves each pending call: it reads the result step at that `stepIdx`, takes its `exit_code`, writes the history row and fires the chain from it — a failure row for `exit_code` 1 and a success row for 0 (control). The payload's own `error` field is never the outcome
- [x] `Stop` resolves what is still pending, so a command that was the turn's last tool call gets its row — `Stop` and `PreInvocation` run one resolver (`ResolveAgyPending`); the unit tests resolve a call with a result through the `PreInvocation` form only, and Phase 9 has the `Stop` check
- [x] A call still unresolved at `Stop` — no result step, or one with no `exit_code` — writes no row and a lifecycle row names it; never a guessed outcome (control)
- [x] A pending call is resolved once: a second `PreInvocation` or the `Stop` after it writes no second row
- [x] The `PreInvocation` and `Stop` hooks keep the fail-open rule: always exit 0 with valid output in `agy`'s strict schema (`{}`, or `PreInvocation`'s `injectSteps` shape), on malformed input too; neither injects steps or blocks a turn
- [x] Both stay cheap, since `PreInvocation` runs before every model call: with nothing pending they read no transcript
- [x] An `agy` hook resolves paths against the event's `cwd` and `workspacePaths`, never its own working directory, which is `.agents/`
- [x] Fail-open guard: for an `agy` event, `muxcode hook guard` always exits 0 and prints one valid JSON decision — on a refusal `{"decision":"deny","reason":…}`, on an event it cannot parse an allow, as the Claude guard gives today (M2); a test feeds it malformed and empty input and asserts exit 0 and parseable output
- [x] `ParseToolEvent` returns the same `ToolEvent` for an `agy` event, a `gemini` event and the matching Claude event: tool name mapped to the Claude name, command, file path, old and new strings filled
- [x] Claude and Codex fixtures parse exactly as before (control)
- [x] `muxcode hook guard` refuses a prohibited shell command arriving in either dialect and passes a permitted one (control); the refusal is a JSON `deny` decision with exit 0 for `agy` and exit code 2 for `gemini`, one function per dialect — `agy` is tested through the hook itself; `gemini`'s exit 2 is tested at its one function (`GeminiGuardDeny`), not through a process exit
- [x] The never-author guard refuses a file-write event from the review role in either dialect (`role-write-refused`) and allows the same event from edit (control)
- [x] `muxcode hook analyze` records the edited file from a file-write event in either dialect
- [x] `muxcode-preview-hook.sh` reads the file path and the old and new strings from either dialect, and still reads a Claude event — by piping its input through the new `muxcode hook normalize`, falling back to the raw event; `normalize` is tested for an `agy` edit, the script itself is run by no test

### Phase 4: Idle detection, startup and wake-up

- [x] `IsIdle` is true on a pane showing that CLI's idle prompt (`agy`: a bare `>` line) and false on a pane showing work in progress (control), for both providers
- [x] `IsAlive` is true while the CLI's process runs in the pane and false on a bare shell — as built: read from the pane's foreground process; when that cannot be read, a last line of exactly `>` reads as alive, so a shell whose prompt is a bare `>` is told apart only while the foreground is readable
- [x] `gemini`: `ClassifyPane` identifies the authentication menu ("How would you like to authenticate for this project?") and the "Failed to sign in" message; muxcode reports it to edit naming `GEMINI_API_KEY`, and never answers it
- [x] `agy`: `ClassifyPane` identifies a signed-out or trust prompt as a startup state; a sign-in prompt is reported naming `agy login`, never answered
- [x] `SendWakeUp(session, role, force)` goes through the injection guard for both: it types the wake text at an idle prompt, refuses a bare shell prompt, and returns `ErrInjectionSkipped` when it skips — as built: the shared injection guard (`bus/provider.go`, `agentOwnsPromptLine`) now lets a last line of exactly `>` through for a role whose provider declares that prompt and whose foreground process is readable and not a shell; other providers are unchanged
- [x] Prompt patterns are constants in one place per provider; each not in the "Measured" table is marked unverified

### Phase 5: Compaction

- [x] `Compact` sends each CLI's in-session compaction command from one constant; where none is known it logs a lifecycle row and returns nil without typing into the pane — as built: `gemini` types `/compress` (from the docs, unverified; the post-merge check covers it) only at its idle prompt, and logs `compact-skipped` on any other pane; `agy` has no known command, logs `compact-unsupported` and types nothing
- [x] Neither `Compact` runs `agy conversations compact`, which acts on idle saved conversations, not the running one

### Phase 6: Tool name translation

- [x] A `gemini` table maps `Bash(...)` → `run_shell_command`, `Read` → `read_file` and `read_many_files`, `Write` → `write_file`, `Edit` → `replace`, `Grep` → `grep_search`, `Glob` → `glob`, `WebSearch` → `google_web_search`, `WebFetch` → `web_fetch`
- [x] An `agy` table follows the mapping `agy` ships in its own `migrate-agent-settings` skill: `Bash(...)` → `run_command` and `manage_task`, `Read`, `Glob` and `Grep` → `read_file`, `Edit` → `edit_file`, `Write` → `write_file`, `WebSearch` and `WebFetch` → `search_web`
- [x] A pattern with no equivalent is left out and named in the result, never passed through unchanged (control), for both tables
- [x] A role's `CdPrefix` reaches the agent as an instruction in its prompt, for both providers
- [x] `gemini` (M4): the hook guard refuses a tool call whose tool is outside the role's translated profile and passes one inside it (control); no `--policy` file is written and `.gemini/settings.json` carries no per-role tool list. Claude and Codex guard behaviour is unchanged (control) — as built (`CheckGeminiToolProfile`): the check is by tool name only, so any `Bash(...)` grant allows `run_shell_command` as a whole and the existing guard rules still judge the command; a `gemini` tool no Claude tool maps to (`list_directory`, `save_memory`, an MCP tool) is refused for every role with a profile. Not yet run against the real CLI

### Phase 7: History-row witness for agy

M3. A `hook` history row counts as observed evidence only when the provider's own transcript
confirms it (`bus/history_witness.go`, MUX-185). Every `agy` hook event names its transcript
(`transcriptPath`) and its result step (`stepIdx`). The transcript format is measured (see
"Measured live"): the result step at that index carries `exit_code`, and the command is in the
`PLANNER_RESPONSE` step that issued it.

- [x] Measure, live through the run agent, the full text of a `run_command` result step (`type` `GENERIC`) in the transcript — for a command that exits 0 and one that exits non-zero — and record under "Measured live" whether and how the exit code appears — measured 2026-12-18 by edit: a structured `exit_code` field, and `stepIdx` equals the result step's `step_index`
- [x] The history row written when a pending `agy` call is resolved (Phase 3) carries its `transcriptPath` and `stepIdx`; the witness uses the same transcript lookup as that resolution, one function
- [x] A new witness kind for `agy` in `bus/history_witness.go`: a transcript path is accepted only under `agy`'s own transcript root, and a path outside it is rejected unread (control)
- [x] `corroborateHookRow` accepts an `agy` row only when the transcript step at the row's `stepIdx` is a `GENERIC` result with `status` `DONE` and the `exit_code` the row claims, and the `PLANNER_RESPONSE` that issued it holds a `run_command` call with the same `CommandLine`
- [x] It refuses, each with its reason: no step at that index, a step that is not a result, a different command, a result with no `exit_code`, a different exit code (controls, one each)
- [x] Two identical commands in one conversation with different exit codes: each row is confirmed only by its own step (control)
- [x] One `PLANNER_RESPONSE` issuing several `run_command` calls: each result step is tied to its own call, in order — as built (`readAgyStep`): by position, the k-th `GENERIC` step after a `PLANNER_RESPONSE` is the result of its k-th `tool_calls` entry, non-`run_command` calls counted. Tested on built transcripts; a real transcript with several calls in one response has not been measured
- [x] A `gemini` hook row carries no witness and reads as evidence of last resort, unchanged from any provider without one

### Phase 8: Installer and documentation

`install.sh` keeps a provider catalogue (`provider_label`, `provider_desc`, `provider_installed`,
`install_provider`, the `use_*` flags, per-CLI detection rows). Both CLIs go in (R3).

- [x] Add `agy` to `provider_label` ("Antigravity CLI"), `provider_desc`, `provider_installed` and `install_provider`: the vendor's install script first, Homebrew fallback `brew install --cask antigravity-cli` — never the `antigravity` cask, which is the desktop app
- [x] Add `gemini` the same way: `npm install -g @google/gemini-cli` first, Homebrew fallback `brew install gemini-cli`
- [x] Add `use_agy` and `use_gemini` flags and an installed-version row for each (`command -v`, `--version`)
- [x] Remove the "Gemini is deliberately absent from this catalogue" comment above `provider_label()`
- [x] The install notes say `agy` signs in with `agy login`, and `gemini` needs `GEMINI_API_KEY` because personal Google sign-in no longer works in it
- [x] `scripts/test-install.sh` passes with both catalogue entries — run agent, 2026-12-21: exit 0, 56 passed, 0 failed
- [x] Docs, written by plan: rows for both and hook equivalence in `docs/agents.md`; `MUXCODE_AGY_MODEL`, `MUXCODE_GEMINI_MODEL`, `GEMINI_API_KEY` and `MUXCODE_{ROLE}_CLI=agy|gemini` in `docs/configuration.md`; notes on `reload` and the provider selector in `docs/agent-bus.md`; an "Antigravity and Gemini CLI agent flow" section in `docs/architecture.md`
- [x] Each of those docs says which facts were measured and which have run only against a stub, and names the post-merge checks
- [x] `CLAUDE.md` gets one or two lines: `agy` and `gemini` as opt-in providers, with a link

### Phase 9: Integration test

The run's gate. Hermetic: a fake `agy` and a fake `gemini` on PATH, each recording its argv and
environment and printing its idle prompt. It follows the rules in
[docs/integration-tests.md](../../integration-tests.md#rules-every-script-follows) — private tmux
server, work dir under `/tmp`, `require_muxcode_version`, a coverage floor, nothing written into
the checkout.

- [x] Create `scripts/test-agy-gemini-providers.sh` with both stubs, and its entry in `docs/integration-tests.md` (via plan)
- [x] Launch two roles on `agy` → the stub records `--dangerously-skip-permissions`, a different `--agent muxcode-<role>` per role and a `--settings` argument; both `.agents/agents/muxcode-<role>.md` files exist with their own role's body and tools, and `.agents/hooks.json` exists once
- [x] Malformed input piped to the `agy` guard → exit 0 and valid JSON
- [x] Start with a `.agents/hooks.json` holding another named hook and an unmarked `.agents/agents/review.md` → the other hook survives the launch; the review role's launch is refused naming the file, which is unchanged — as built: since M5 agent files are named `muxcode-<role>.md`, and an unmarked legacy `review.md` is left in place and refuses nothing; the script tests the file that does refuse, an unmarked `.agents/agents/muxcode-review.md`
- [x] An `agy` `PostToolUse` event for a build command → no history row yet; then a `PreInvocation` event with the result step on disk → the row appears, a success for `exit_code` 0 and a failure for 1
- [x] A command that is the turn's last → its row appears at `Stop`; a pending call with no result step at `Stop` → no row (control)
- [x] The row written that way reads as observed evidence; change the transcript's exit code → it does not (control)
- [x] A `gemini`-shaped call to a tool outside the role's profile → refused by the guard
- [x] Launch two roles on `gemini` → the stub records `--approval-mode yolo`, the resolved model and a different `GEMINI_SYSTEM_MD` per role; both system files exist with their own role's body
- [x] After both launches no project-root `GEMINI.md` or `AGENTS.md` was created
- [x] A prohibited shell command piped to `muxcode hook guard` in each dialect → refused; a permitted one → passed
- [x] A file-write event for the review role in each dialect → refused; the same event for edit → allowed
- [x] Send a bus message to an idle stub agent of each provider → the wake text arrives in its pane; a busy stub pane gets none (control)
- [x] A `gemini` stub pane showing the authentication menu → reported to edit, nothing typed into it
- [x] Reload a role to each provider with a message pending → the message is still in its inbox afterwards
- [x] Negative control: with no CLI configured the role launches neither stub; with a stub removed from PATH the selector shows that provider as not installed
- [x] Run the script through the run agent → every check passes — 2026-12-21 13:08: exit 0, 70 passed, 0 failed, floor 70

### Deferred

Nothing is parked. The five items once listed here were all answered on 2026-12-18 and are built
into the phases:

| Item | Answered by | Built in |
|------|-------------|----------|
| Which flag runs `agy` unattended | The live measurement (T2) | Phase 1 |
| How a role's prompt reaches `agy` | The live measurement (T6) | Phase 2 |
| Files muxcode did not write | The user, M1 | Phase 2 |
| Per-role tool list | The measurement for `agy`; the user, M4, for `gemini` | Phases 2 and 6 |
| History-row witness | The user, M3 | Phase 7 |

### Post-merge

`agy` is installed and signed in on the machine this spec was built on; `gemini` is installed but
has no API key. Close-out accepts these open.

- [ ] `agy`: launch one agent on the real CLI — it starts with the Phase 1 flags, receives its role prompt, processes an inbox message and replies
- [ ] `agy`: muxcode's real guard, not a measuring stub, refuses a prohibited command and a review-role file write in a live session
- [ ] `agy`: in a live interactive session, a build or test command writes a history row with the right outcome at the next `PreInvocation` or `Stop`, confirmed by its witness (the timing itself was measured headless on 2026-12-18)
- [ ] `agy`: verify the interactive TUI against a captured pane — idle prompt, typed wake-up, trust and sign-in prompts — and the in-session compaction command
- [ ] `agy`: several roles in one checkout — each keeps its own conversation on the shared local server, and a relaunch resumes the right one
- [ ] `agy`: diff preview works with the edit agent, the build → test → review chain fires, hot reload to and from Claude Code keeps inbox and memory
- [ ] `gemini` (needs `GEMINI_API_KEY`): launch one agent — it starts with the Phase 1 flags, reads its `GEMINI_SYSTEM_MD` file, processes an inbox message and replies
- [ ] `gemini`: verify the hook stdin shape, that exit code 2 blocks a tool call, the idle prompt, the compaction command and the model names (`gemini --list-models`)
- [ ] `gemini`: diff preview, chain firing and hot reload, as for `agy`
- [ ] `gemini`: read its transcript format and decide whether to add a witness, so its build and test rows stop being evidence of last resort (M3)
- [ ] Add a live-session script that skips a provider whose CLI or credentials are missing, listed under live-session scripts in `docs/integration-tests.md`

## Configuration

| Env var | Default | Description |
|---------|---------|-------------|
| `GEMINI_API_KEY` | (required for `gemini`) | Google AI API key. `agy` does not use it: it signs in with `agy login` |
| `GOOGLE_APPLICATION_CREDENTIALS` | (optional) | Vertex AI service account for enterprise |
| `MUXCODE_{ROLE}_CLI` | varies | Set to `agy` for Antigravity CLI or `gemini` for Gemini CLI |
| `MUXCODE_{ROLE}_MODEL` | `gemini-2.5-flash` | Model selection when CLI is gemini |
| `MUXCODE_GEMINI_MODEL` | `gemini-2.5-flash` | Default model for all Gemini roles |
| `MUXCODE_AGY_MODEL` | (unset — `agy` uses the account's default) | Model for all `agy` roles |
| `GEMINI_CLI_TRUST_WORKSPACE` | `true` (set by muxcode) | Skip folder trust check in unattended mode |
| `GEMINI_SYSTEM_MD` | `.gemini/system-<role>.md` (set by muxcode at launch) | The role's system prompt file — decision 4 |

**Quick start**:

```bash
# Set API key
export GEMINI_API_KEY="your-key-here"

# Switch build agent to Gemini Flash (cheap, fast)
muxcode reload build --cli gemini --model gemini-2.5-flash

# Switch edit agent to Gemini Pro (strong coding, 1M context)
muxcode reload edit --cli gemini --model gemini-2.5-pro

# Persist for future sessions
muxcode config set build.cli gemini
muxcode config set build.model gemini-2.5-flash

# Via provider selector modal
# prefix + R → select "Gemini CLI" → select model → Reload
```

## Known limitations

| Limitation | Impact | Mitigation |
|------------|--------|------------|
| `agy` hooks fail open | If muxcode's hook exits non-zero, times out, is missing or prints invalid JSON, `agy` runs the tool call anyway — the guard is bypassed, silently for the agent | The `agy` guard always exits 0 with valid JSON, pinned by a test (Phase 3). A crash or a missing `muxcode` binary still bypasses it; only an organization-required hook fails closed, and how to declare one is not documented |
| `agy`'s tool names are coarser than Claude's | An agent file's `tools` list names tools, not command patterns: `Bash(git *)` becomes all of `run_command`. `Glob` and `Grep` fold into `read_file`, `WebFetch` into `search_web` | The list is the coarse half; the hook guard enforces the command-level boundary |
| Hook JSON format differs | Hook scripts must handle both Claude Code and Gemini formats | Auto-detect via JSON structure (`tool_name` vs `tool` field) |
| No `--append-system-prompt` flag | Cannot pass prompt inline on CLI | Use `.gemini/system.md` file (written by `WriteAgentConfig`) |
| Tool names differ | Tool profiles need translation layer | `TranslateToolsForGemini()` maps Claude Code patterns to Gemini names |
| Idle prompt character unknown | May not reliably detect idle state | Needs empirical testing; fallback to task-completion heuristic |
| No agent file equivalent | Cannot use `.claude/agents/` pattern directly | Agent body injected via `.gemini/system.md` |
| `.gemini/` directory shared | Multiple Gemini roles share one settings file | Decided 2026-12-18: shared hooks-only settings, per-role system file. The per-role tool list is enforced by the hook guard (M4) |
| `--approval-mode yolo` not settable in config | Must pass on CLI every time | `BuildExecArgs` always includes it; no config-file workaround needed |
| Gemini's `GEMINI.md` context | Gemini auto-loads `GEMINI.md` from project root (like `CLAUDE.md`) | Write muxcode-aware content or let it coexist with `CLAUDE.md` |
| Workspace trust prompt | Gemini prompts for trust on first run in a directory | `--skip-trust` flag + `GEMINI_CLI_TRUST_WORKSPACE=true` env var |
| Session compaction unclear | Gemini may not have `/compact` equivalent | Test empirically; fallback to session restart if no compaction command |
| Single `.gemini/settings.json` per project | All roles using Gemini share the same hooks config | Guard hook is role-aware (reads `BUS_ROLE`); preview hook checks window name |

## Dependencies

| Dependency | Purpose | Status |
|------------|---------|--------|
| `gemini` CLI binary | The provider runtime | External (npm/brew install) |
| `bus/provider.go` | Provider interface, `ResolveProvider()` switch | Existing (needs `"gemini"` case) |
| `bus/provider_options.go` | Provider selector list | Existing (needs Gemini entry) |
| `bus/profile.go` | Tool profile resolution | Existing (needs Gemini translation) |
| `bus/launch.go` | Launch config, model resolution | Existing (needs Gemini model helpers) |
| `bus/reload.go` | Hot reload | Existing (works — just needs Gemini in provider switch) |
| `scripts/muxcode-preview-hook.sh` | Diff preview | Existing (needs dual-format JSON parsing) |
| `bus/hook.go` (`ParseToolEvent`, `ToolEvent`) | Hook event parsing for guard, analyze and bash hooks | Existing (needs the Gemini dialect folded in) |
| `config/tmux.conf` | No change needed | Existing |
| `daemon/daemon.go` | Skips `checkNonHookEdits()` for hook providers | Existing (works — Gemini returns `SupportsHooks()=true`) |
| `install.sh` | AI CLI provider catalogue | Existing (needs `gemini` catalogue entry; deliberate-absence comment removed) |

## Open questions

All five were answered on 2026-12-18 by edit's calls — see
[Decisions](#decisions-user-2026-12-18). 1, 2 and 3 are built from the CLI docs and confirmed
post-merge; 4 is one shared settings file with a per-role system file; 5 is that muxcode leaves
`GEMINI.md` alone. The original text follows.

1. **Idle prompt pattern** — What exact character/string does Gemini CLI render when idle? Needs empirical testing with `tmux capture-pane`.
2. **Compaction** — Does Gemini CLI have a `/compact` or `/summarize` slash command? Or does it auto-compact? Need to check session management docs.
3. **Hook JSON format** — Exact structure of JSON passed to `BeforeTool`/`AfterTool` hooks via stdin. Need to verify against Gemini CLI source or by running with a logging hook.
4. **Multiple roles conflict** — If build and test both use Gemini, they share `.gemini/settings.json`. Is this a problem? (Hooks are role-agnostic guard/preview scripts, so likely fine.)
5. **Context file interaction** — Does `GEMINI.md` in project root cause issues? Should muxcode create one, ignore it, or symlink to `CLAUDE.md`?

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-017-gemini-cli-provider | 1h 39m | 2026-12-21 13:23 |

## Status

Complete (11 post-merge open)
