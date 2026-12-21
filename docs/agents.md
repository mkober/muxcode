# Agents

## Overview

Each muxcode window runs an AI agent with a specific role. Agent behavior is defined by markdown files that serve as system prompts.

## Agent File Resolution

When `muxcode agent launch` runs, it searches for the agent definition in this order:

1. `.claude/agents/<name>.md` — project-local (highest priority)
2. `~/.config/muxcode/agents/<name>.md` — user global
3. `<install-dir>/agents/<name>.md` — muxcode defaults

If no agent file is found, a built-in inline prompt is used as fallback.

### How agent files are loaded

The `RunAgentLaunch()` function in `bus/launch.go` handles agent file loading:

**Every resolved tier is forwarded the same way** — project-local, user config, and install dir alike. The file is read, its YAML frontmatter is extracted by `ExtractFrontmatter()`, and the body plus restrictions are passed as `--agents <JSON>` (via `BuildAgentsJSON()`) **bound to** `--agent <name>`. The pair travels as one unit or neither is sent; a bare `--agent <name>` is never emitted, and that is pinned impossible (`TestClaudeBuildExecArgs_NoBareAgentFlag`, `TestClaudeAgentFlagSoleEmitter`).

Two facts make the binding load-bearing rather than cosmetic (`MUX-136`):

- Claude resolves a **bare name** only against `.claude/agents/` and `~/.claude/agents/` — never muxcode's user tier. A name sent without its definition silently falls back to default tools.
- `--agents` **outranks** `.claude/agents/`, so even for a project-local file the JSON must carry that file's restrictions, or a tier-1 definition loses them to the JSON that overrides it.

Keys carried, with Claude's own types (`agentJSONKeys` in `bus/launch.go`):

| Type | Keys |
|------|------|
| List | `tools`, `disallowedTools`, `skills` |
| Int | `maxTurns` |
| Bool | `background` |
| String | `model`, `permissionMode`, `memory`, `effort`, `isolation`, `color`, `initialPrompt` |

Unknown **scalar** keys are dropped — they are muxcode-side metadata.

**Nested-object keys are refused, not silently stripped.** `hooks:`, `mcpServers:` and `experimental:` (`agentJSONNestedKeys`) are the keys Claude accepts only as nested objects, and `ExtractFrontmatter()` does not parse nested YAML. A definition declaring one — as a YAML block **or** an inline `{...}` flow map — is **refused at launch** rather than launched with the key stripped, because launching reduced would drop a restriction the file declares:

```
<role>: definition <path> cannot be applied (frontmatter hooks: nested definitions are not
carried into --agents JSON, and launching without it would drop a restriction) — refusing to
launch with a reduced definition
```

The refusal is loud — lifecycle `launch-refused` plus an `agent-definitionless` event to `edit` — and shares the path with a definition that resolves at no tier, which keeps its own "resolved at no tier … Restore the definition (`make install`)" wording. Nested keys *outside* that set are muxcode-side metadata and drop like any other unknown key. Pinned by `TestBuildAgentsJSON_RefusesNestedKeys` and `TestRunAgentLaunch_RefusesUncarriableDefinition`.

The three-tier search (project-local → user config → install default) runs in `ResolveAgentFile()` after resolving the agent filename via `AgentFileName()`.

### Shared prompt assembly

Every agent (regardless of source) receives a dynamically assembled `--append-system-prompt` containing:

1. **Coordinator prompt** — role-specific coordination instructions (`muxcode prompt <role>`)
2. **Skills** — matching skill definitions for the role (`muxcode skill prompt <role>`)
3. **Context files** — from `context.d/shared/` + `context.d/<role>/` (`muxcode context prompt <role>`)
4. **Session resume** — previous session summaries from memory (`muxcode session resume <role>`)

### Permission mode

All Claude Code agents run with `--dangerously-skip-permissions` for autonomous operation. The edit agent relies on hook-based guardrails (`muxcode hook guard`) and tool profiles to enforce safety, rather than interactive permission prompts.

OpenCode agents use per-agent `permission` blocks in their generated agent definition (`.opencode/agents/<role>.md`). Muxcode's tool profiles are automatically translated to OpenCode's format — `Bash(pattern)` → `"pattern": allow`, `Write`/`Edit` → `edit: allow`.

Skipping permission prompts does not mean every role may write anything. The validation roles — build, test and review — may not write source in the checkout: on Claude and hook-road Codex the PreToolUse guard refuses it, and on OpenCode their generated `permission` block does (the never-author rule, [Agent Permissions](#agent-permissions)).

### Multi-CLI provider support

Each agent independently resolves its AI CLI provider. The provider is fixed for the session lifetime.

| Provider | CLI value | Best for |
|----------|-----------|----------|
| Claude Code | `claude` | Default for edit, auto, plan, commit, deploy, run, serve, api, pr-read, webhook — full hook support, deterministic chains |
| OpenCode | `opencode` | Opt-in only — no role defaults to it. Multi-provider LLM access, autonomous TUI |
| Codex CLI | `codex` | Default for build, test, watch, review, analyze, research (when `codex` is on PATH) — OpenAI models. Automatic approval (`-a never`) for roles that execute; the **read-only roles** (`review`, `analyze` — `isReadOnlyCodexRole`) run `-a on-request`. That is an approval **policy** — Codex's own gloss is *the model decides when to ask* — not a sandbox and not an allowlist: these roles launch `-s danger-full-access` like every Codex role since 2026-11-02 (MUX-207), so a command executes with no prompt, and the no-execution rule is enforced by their role instructions alone. What the policy changes is that a command needing to **escalate** past the sandbox — only possible under the `MUXCODE_CODEX_SANDBOX=workspace-write` opt-in — stops at an approval prompt instead of failing — which parks the agent mid-turn, invisible to every other road, until the daemon's codex-approval watchdog answers no ([Daemon watchdogs](architecture.md#daemon-watchdogs)). The reviewer definition states the consequence: if a command needs approval, you are already doing the wrong thing. Hook road on by default (MUX-159; `MUXCODE_CODEX_HOOKS=0` opts out) |
| Local LLM | `local` | Opt-in only — structured commands, zero API cost |
| Antigravity CLI | `agy` | Opt-in only, never a role default (MUX-017). Google's agent CLI; signs in with `agy login`. Hooks, so chains fire from exit codes. See [Antigravity CLI and Gemini CLI](#antigravity-cli-and-gemini-cli) |
| Gemini CLI | `gemini` | Opt-in only, never a role default (MUX-017). Needs `GEMINI_API_KEY` — personal Google sign-in no longer works in it. Hooks; unverified against the real CLI |

Set per-role: `MUXCODE_{ROLE}_CLI=opencode` in `.muxcode/config`. Set session-wide: `MUXCODE_AGENT_CLI=opencode`.

**Built-in defaults** (2026-12-08) — `roleDefaultCLI` (`bus/provider.go`), `RoleCodexModelDefault` and `RoleClaudeModelDefault` (`bus/launch.go`):

| Role | Default CLI | Default model | Model on the Claude fallback |
|------|-------------|---------------|------------------------------|
| review | Codex | `gpt-6.2-astra` | `claude-opus-5-5` |
| analyze | Codex | `gpt-6.2-sol` | `claude-opus-5-5` |
| build, test, watch | Codex | `gpt-6.1-terra` | `claude-sonnet-5-5` |
| research | Codex | `gpt-6.2-sol` | Claude Code's own default |
| plan (hosts docs), auto | Claude | `claude-fable-5-2` | — |
| edit | Claude | `claude-opus-5-5` | — |
| commit, deploy, run, serve, api | Claude | `claude-sonnet-5-5` | — |
| pr-read, webhook | Claude | Claude Code's own default | — |

- **Claude fallback** — a Codex-default role launches on Claude when no `codex` binary is on PATH, so a machine without Codex gets a working agent, not a dead pane.
- **commit, deploy, run and serve stay on Claude** — a default must hold in both sandbox modes, and under `MUXCODE_CODEX_SANDBOX=workspace-write` Codex refuses `.git` writes, the ssh-agent and Docker sockets and `~/.aws` (see the sandbox note below).
- **OpenCode and local are opt-in** through `MUXCODE_{ROLE}_CLI`; OpenCode is no longer any role's default. The prompt role's own backend (`MUXCODE_PROMPT_BACKEND`, [Configuration](configuration.md)) is a separate setting and unchanged.
- **Codex models** — the picker list (`config/models.conf`, default `gpt-6.2-sol`) is `gpt-6.2-astra`, `gpt-6.2-sol`, `gpt-6-astra`, `gpt-6.1-sol`, `gpt-6.1-terra`, `gpt-6-luna`. `gpt-5.5`, the previous default, is refused for ChatGPT sign-in since its 2026-10-14 retirement; a refused model fails on the agent's first request, so replace it in any `MUXCODE_{ROLE}_CODEX_MODEL`.

**Codex sign-in at launch** (`EnsureCodexSignIn`, `bus/codex_signin.go`): a fresh launch (`LaunchSession`) checks `codex login status` once, before any agent starts, when any session role resolves to Codex — the windows plus research when plan is present (`sessionRoles`). An agent on a signed-out Codex launches into a healthy-looking pane and fails on its first request, which is why the question is asked up front.

| Situation | Behaviour |
|-----------|-----------|
| No role on Codex, or already signed in | Nothing printed |
| Signed out, terminal on stdin | `Codex is not signed in — used by: <roles>` then `Sign in now? [Y/n]`; yes (or Enter) runs `codex login` and re-checks |
| Declined, sign-in failed, or no terminal | Warning naming the roles and both remedies — `codex login`, or `MUXCODE_<ROLE>_CLI=claude` — plus a `codex-not-signed-in` lifecycle row (`warn`, source `launcher`) listing the roles |

The check never changes a role's provider. `muxcode reload` and the provider selector modal do not check.

**Codex CLI sandbox**: Codex runs commands under a selectable sandbox (`-s read-only|workspace-write|danger-full-access`, `--add-dir` for extra writable roots) with network restricted separately and by default. **By default muxcode launches every Codex role with no sandbox** (`-s danger-full-access`, `codexSandboxMode`) — the user's decision of 2026-11-02 ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)): Codex's Seatbelt policy is compiled in and denies `system-info vfs.disk-space`, which failed `AVAssetWriter.startWriting()` in every directory and crashed tibo's suite on the Codex test agent while all 270 tests passed on the host; no root, env or config extends it. `MUXCODE_CODEX_SANDBOX=workspace-write` opts the session back in and `MUXCODE_<ROLE>_CODEX_SANDBOX` wins per role in both directions; any set value other than `danger-full-access` keeps the sandbox, so a typo never drops it. The approval policy is unchanged (`-a never`; `-a on-request` for review and analyze, where nothing now escalates) and research keeps `--search`. The rest of this note describes the **opt-in**: under `workspace-write` muxcode passes `-s workspace-write` to **every** role plus `--add-dir` for muxcode's own state outside the repo — the lifecycle log dir and global memory dir (`muxcodeStateRoots`, `~/.config/muxcode/logs` and `~/.config/muxcode/memory`), which an agent's own `muxcode` calls write and which only build could write before 2026-10-13, so other roles' lifecycle rows were dropped silently (`TestCodexBuildExecArgs_EveryRoleGetsMuxcodeState`; per-role memory is the repo's `.muxcode/memory` and needs no grant). The **build** role adds the install roots and Go caches; the **test** role adds the Go caches alone (`GOCACHE`, `GOMODCACHE` — none of the install roots), so a test-only import no build has cached can still compile (2026-10-06, `TestCodexBuildExecArgs_TestGetsGoCachesOnly`); both get their package caches pointed into `/tmp/muxcode-cache-<uid>/` (`codexPackageCacheEnv` via `-c shell_environment_policy.set.*`: `npm_config_cache`, `PIP_CACHE_DIR`, `UV_CACHE_DIR`, `POETRY_CACHE_DIR`, `YARN_CACHE_FOLDER`) rather than a grant on the shared home caches — never the pnpm store, whose relocation makes `pnpm install` refuse with `ERR_PNPM_UNEXPECTED_STORE`, so a pnpm install needing new packages can still fail; these caches are not cleared by the disk-pressure sweep, macOS clears `/tmp` at reboot. The **research** role gets `--search`, Codex's model-side web search (`codexNeedsWebSearch`; no shell network). Review and analyze keep `-a on-request`. Writes outside those roots (`.git/` pushes, `~/.local/bin` for a non-build role) are refused, and network stays off for every role except **watch**, **build** and **test**, which get `-c sandbox_workspace_write.network_access=true` (`codexNeedsNetwork` — one switch, no per-host allowlist): watch's work is `gh pr checks` and log tails — on 2026-10-07 a `110-pr-merge` `ci-watch` died on "error connecting to api.github.com" (`TestCodexBuildExecArgs_WatchGetsNetworkOnly`, PR 154 `a1ee602`) — and build and test fetch dependencies — on 2026-10-13 `./build.sh` failed in is-advising-gateway and is-lms-gateway because pip could not resolve `pypi.org` and npx could not resolve `registry.npmjs.org` (`[Errno 8]`, the sandbox, not a blip; PR 167), and the same day is-advising-gateway's `./test.sh` failed identically and stopped a `50-spec-to-pr` run at its test node (`TestCodexBuildExecArgs_BuildAndTestGetNetwork`). Whether that grant also lets a codex test agent bind a listener is unverified and moot: this repo's suite is socket-free by rule ([MUX-153](requirements/completed/MUX-153-codex-test-agent-cannot-run-the-suite.md), `newPipeServer`). Still refused to every role, deliberately (sandbox probe 2026-10-13, codex-cli 0.162.1): `.git` writes (Codex protects `.git` even inside the workspace, so commit cannot run on Codex), the tmux socket (an agent could type into any pane), `ps` ([MUX-161](requirements/completed/MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md)), the ssh-agent and Docker sockets, and the `~/.aws` caches — so commit, deploy, run and serve stay on Claude. `TestCodexBuildExecArgs_OtherRolesUnwidened` is the negative control: review, analyze, run and commit get the state roots and nothing else. Details in [Architecture](architecture.md#codex-cli-agent-flow). An earlier version of this note said Codex "sandboxes all filesystem writes"; that conflated one policy with the CLI.

**Codex sandbox, `workspace-write` opt-in: macOS toolchain, roots and reloads.** On macOS build and test also get the SwiftPM cache root (`swiftPMCacheRoots`, `~/Library/Caches/org.swift.swiftpm` — never `~/Library/Developer`) and the `config/codex-shim/` `swift` and `xcodebuild` shims, which add SwiftPM's `--disable-sandbox` and xcodebuild's `-IDEPackageSupportDisable*Sandbox=YES` only under Seatbelt, because SwiftPM's own nested sandbox is refused inside Codex's (MUX-207). The shims are reached through `BASH_ENV` (`codexShimEnv`), since Codex runs `/bin/bash -lc` and a login profile may reset `PATH` — so bash only, and `xcrun` or an absolute path bypasses them. Build's install roots are the Makefile's `PREFIX`/`BINDIR`/`CONFIGDIR` plus `~/.claude/commands`, and its Go caches come from `go env`. Every root is resolved through `filepath.EvalSymlinks` first — Codex refuses a symlinked root, and the refusal kills the whole sandbox, which reads as a hung model. With no sandbox (the default) Codex refuses none of the "still refused" items above; the role assignments are unchanged, so commit, deploy, run and serve stay on Claude. **A running agent keeps the sandbox it launched with**, so an install reaches it only through the daemon's agent-defs watchdog (`checkAgentDefs`): each launch stamps `LaunchSandboxFingerprint` (a hash of `codexSandboxArgs`, `launchsandbox-<role>.hash`), and the daemon compares it with what the **installed** binary reports (`muxcode agent sandbox-fingerprint`, via `SandboxFingerprinter`, run off the poll loop by `backgroundProbe` — one probe at a time, each check taking the last finished answer, so a hung binary never stalls the loop past the monitor's 30 s keepalive), not its own code, because an install made in a Codex build sandbox cannot restart the daemons (MUX-161). A mismatch, or no stamp at all, reloads the agent once `AutoReloadSafe` holds. The watchdog reserves the reload marker at its check (`bus.ReserveReload`, relaunched by `ReloadAgentReserved`), before that poll iteration's graph tick, and the executor holds a send node whose role carries a live, non-stale marker (`roleReloading`, `graph-dispatch-deferred`) — on 2026-11-13 the check passed, the same iteration dispatched test, and the relaunch two seconds later cleared the dispatch and failed the node (MUX-217). Every watchdog reload toward one installed state — definition hash and sandbox fingerprint together — draws on one budget, cooled down 300 s and capped at 3 (`codex-sandbox-reload` or `agent-defs-reload`, then `agent-defs-reload-gave-up`). Full detail in [Architecture](architecture.md#codex-cli-agent-flow) and [Daemon watchdogs](architecture.md#daemon-watchdogs).

**Codex hook road (MUX-159)**: on a `codex` ≥ 0.153 muxcode writes `<repo>/.codex/hooks.json` before launch and the agent becomes a hook provider: chains fire from `PostToolUse`, `hook guard` enforces on `Bash` and `apply_patch`, and delivery runs through `Stop`/`UserPromptSubmit` with true `acked` receipts — no chain text in the prompt, no payload injection, no pane scraping. On by default since 2026-09-09 (`MUXCODE_CODEX_HOOKS=0` or `MUXCODE_{ROLE}_CODEX_HOOKS=0` opts out); an ineligible or opted-out codex role uses the three-layer degradation below. See [Hooks](hooks.md#codex-hooks).

**Codex directory trust (MUX-164)**: a `codex` ≥ 0.153 launched in a directory absent from `~/.codex/config.toml [projects]` draws its trust question — "Do you trust the contents of this directory? … Press enter to continue" — under the banner box, and a box-drawing check alone read that pane as idle, so nothing answered it and the health sweep looped the agent through fail → snapshot → relaunch into the same prompt. `CodexProvider.ClassifyPane` now checks for a **live** trust prompt first (`codexTrustPromptLive`, anchored to the pane's last lines because Codex draws the prompt inline and its text stays in scrollback once accepted) and returns `PaneTrustPrompt`; `AcceptStartup` answers it with Enter — launching muxcode in the directory is the operator's trust decision, exactly as for Claude Code's folder prompt — and returns false so the wait loop re-classifies. A daemon relaunch runs no `AutoAccept` pass, so the [injection guard](#message-delivery-and-receipts) answers the prompt on that road too and defers the wake-up to the next cycle. The incident was 2026-09-09 (is-advising-gateway, a repo absent from `~/.codex/config.toml [projects]`): the banner alone read as idle, the wake sentence answered the prompt, Codex quit without persisting trust, and the relaunch loop repeated it to the restart cap.

**Codex self-update prompt (2026-09-22)**: when a newer release exists, Codex draws "✨ Update available! 0.155.0 -> 0.155.1" under the banner with three options — "1. Update now" pre-selected, "2. Skip", "3. Skip until next version" — ending on the trust prompt's own tail line, "Press enter to continue". The box-drawing test read it as `PaneIdle`: in `dps-data-services-pipelines` at 10:11:27 `AutoAccept` logged `agent-ready`, the startup wake typed its sentence plus Enter at 10:11:28, Enter chose *Update now*, `npm install -g @openai/codex` ran, Codex exited to bash, and build, test and review all died; "You have new messages" then surfaced in bash as `-bash: You: command not found` — consistent with the same wake arriving through the tty buffer after the exit (no separate injection row), not proven. Evidence: `~/.config/muxcode/logs/snapshots/dps-data-services-pipelines-{build,test,review}-1790086342/`. `ClassifyPane` now returns `PaneUpdatePrompt` for a live prompt (`codexUpdatePromptLive`), checked right after the trust prompt; `AcceptStartup`, the mode-cycling accept loop and `guardInjection` all answer it with `SkipCodexUpdate`, which chooses **"2. Skip"** — not *Update now* (installs software the operator did not ask for and exits) and not *Skip until next version* (persists a preference in the user's own `~/.codex` config). It moves the highlight (`›`) with Down/Up, re-captures after each move, presses Enter **only** on a capture that shows Skip highlighted, and gives up after two moves: an unreadable or unmoving highlight presses nothing and logs `auto-accept`/`update-skip-failed` (`warn`), because on any other frame Enter is the install. Success logs `auto-accept`/`update-prompt` (or `mode-accept`/`update-prompt`), and on the injection road the wake is deferred with `ErrInjectionSkipped`. Because the update and trust prompts end on the same line, the three inline detectors now share `codexPromptLive(content, marker, tail, window)`, which requires that no other Codex prompt marker was drawn **after** the one being tested — an accepted trust prompt in scrollback can no longer claim the update prompt beneath it (and answer it with Enter), nor the reverse. Pinned by `bus/codex_update_prompt_test.go`.

Non-hook providers degrade gracefully across three layers:

1. **Role-specific prompt instructions** — the shared prompt includes a "Manual Bus Messaging" section with instructions specific to the agent's role (build agents see build chain commands, test agents see test chain commands, review agents see generic reply instructions). The shared prompt also includes explicit role identity ("You are the build agent") to prevent LLM confusion.
2. **Agent body adaptation** — hook chain references in agent definitions (e.g. "the bash hook auto-chains build→test") are rewritten to manual chain instructions via `adaptBodyForNonHookProvider()`.
3. **Send policy bypass** — `CheckSendPolicy()` skips deny rules for non-hook providers, and the "Send Restrictions" prompt section is hidden. Without this, non-hook agents told to manually chain would have their sends blocked by the very policy meant for hook-capable agents.

## Built-in Roles

| Role | Agent File | Window | Description |
|------|-----------|--------|-------------|
| plan | planner.md | plan (F1) | Documentation specialist — maintains requirements, architecture docs, and planning artifacts |
| edit | code-editor.md | edit (F2) | Primary orchestrator — delegates to other agents |
| build | code-builder.md | build (F3) | Compile and package |
| test | test-runner.md | test (F4) | Run tests |
| serve | dev-server.md | serve (F5) | Start, monitor, and auto-restart local development servers |
| review | code-reviewer.md | review (F6) | Review diffs for quality |
| deploy | infra-deployer.md | deploy (F7) | Infrastructure deployments |
| run | command-runner.md | run (F8) | Execute commands |
| watch | log-watcher.md | watch (F9) | Monitor logs (local, CloudWatch, k8s, Docker) |
| commit | git-manager.md | commit (F10) | Git operations |
| analyze | editor-analyst.md | *(opt-in window)* | Analyze changes and explain patterns — add `analyze` to `MUXCODE_WINDOWS` |
| docs | doc-writer.md | plan *(via planner)* | Generate and maintain documentation |
| research | code-researcher.md | plan *(via mode cycle)* | Search API docs, platform refs, GitHub projects (Codex with `--search` by default) |
| pr-read | pr-reader.md | commit *(via git-manager)* | Analyze PR review feedback and report suggested fixes |
| api | api-tester.md | api | Manage API collections, execute requests, track history |
| agent | autonomous-agent.md | edit *(via mode cycle)* | Autonomous story executor — reads Jira, creates requirements, implements features, submits PRs |

**A role can be configured without being launched.** `analyze` has no window in a default session, and a mode-cycled role has none until it is first cycled to. That is a supported state. The bus does not ask whether such a role has a window but whether anything can **consume** its inbox — a window, a live `muxcode inbox --poll`/`--wait` listener, or a running headless agent. With none of those, a message to the role is refused (`NOT SENT`), the daemon neither notifies it nor routes the workflow to it, and each of those is logged once, not once per cycle; `muxcode status` shows the role as `no-consumer`. Nothing is retried on a timer, and nothing needs clearing: launch the role (add it to `MUXCODE_WINDOWS`, or cycle to it) and it receives normally from then on. See [Architecture](architecture.md#a-role-nothing-can-read-for).

## Agent Categories

### Orchestrator (edit)

The edit agent is the primary user-facing agent. It **never** runs build, test, deploy, or commit commands directly. Instead, it delegates via the message bus:

```bash
muxcode send build build "Run ./build.sh and report results"
muxcode send test test "Run tests and report results"
muxcode send review review "Review the latest changes"
```

Jira and Confluence work is likewise delegated to the plan agent — edit never writes the tracker itself. Edit is the **consent boundary** for tracker writes: it is the role in conversation with the user, so a user-initiated Jira/Confluence change is relayed from edit to plan, and plan (the write authority) performs it. See [Atlassian write authority](architecture.md#atlassian-write-authority).

#### OpenCode edit agent

The edit agent can optionally run on OpenCode with DeepSeek V4 Pro instead of Claude Code. Set `MUXCODE_EDIT_CLI=opencode` to switch; set back to `claude` (or unset) to restore the default.

```bash
# In ~/.config/muxcode/config
MUXCODE_EDIT_CLI=opencode
MUXCODE_EDIT_MODEL=opencode-go/deepseek-v4-pro  # optional — this is the default
```

Key differences from the Claude Code edit agent:

| Aspect | Claude Code (default) | OpenCode |
|--------|----------------------|----------|
| Delegation enforcement | PreToolUse hook (`muxcode hook guard`) | `DenyTools` in tool profile → OpenCode `deny` permission rules |
| Swift and Xcode builds/tests | `editGuardRules` (`bus/hook.go`) block `swift build`, `swift test`, `xcodebuild` and `xcrun xcodebuild` — direct or `cd`-prefixed — with a reason routing builds to build and tests to test; `swift --version` and `which xcodebuild` pass ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)) | `DenyTools` `swift build*`, `swift test*`, `xcodebuild*`, `xcrun xcodebuild*` |
| Build→test→review chain | PostToolUse bash hook (automatic) | Prompt-driven manual orchestration via `muxcode send` |
| Write/Edit tools | Implicit (Claude built-in) | Explicit in tool profile |
| Workflow state transitions | PostToolUse hooks | Daemon-side `checkNonHookEdits()` via `git diff --stat` polling |
| Compact | `/compact` slash command | OpenCode auto-compaction + `muxcode session compact` |
| Startup context | Self-addressed inbox message | Memory context appended to SharedPrompt |
| Model | `claude-opus-5-5` | `opencode-go/deepseek-v4-pro` (configurable via `MUXCODE_EDIT_MODEL`) |

All delegation rules, bus messaging, and agent coordination remain identical — only the enforcement mechanism changes.

### Documentation (plan)

The plan agent maintains project documentation — requirements specs, architecture docs, and planning artifacts. It runs in the F1 window with Neovim on the left (opening the last-edited doc) and Claude Code on the right. The edit agent delegates doc updates to the planner:

```bash
muxcode send plan update-docs "Phase 1 complete — check off acceptance criteria"
muxcode send plan create-spec "Create a draft spec for webhook retry logic"
muxcode send plan move-spec "Move MUX-043-conditional-chains.md from drafts to completed"
```

The plan agent is scoped to docs directories only — it can read source code for context but never writes outside `docs/`, `CLAUDE.md`, or `README.md`.

Plan also holds **Atlassian write authority**: it is the only role `CheckAtlassianAuthority` permits to write to Jira and Confluence (reads stay open to every role). Plan owns the shared *written* artifacts — specs under `docs/` and the tracker items those specs describe. Writes happen only on an explicit user-initiated request relayed from edit — never as a side effect of docs or spec work. See [Atlassian write authority](architecture.md#atlassian-write-authority).

Plan also owns **GitHub issues** — the tracker for specs whose ids are MUX ids rather than Jira keys. The plan guard carves `gh issue create/edit/delete/close/reopen/comment/view/list/status` out of its `gh` block (`planGitHubIssueVerbs`, `bus/hook.go`; see [Hooks](hooks.md#hook-guard-edit-guard)) and its tool profile allows the same nine verbs; every other `gh` command (PRs, releases, `gh api`) stays with commit. Writes follow the Atlassian rule: only on a user request relayed from edit, as `issue-write`. Reads are `issue-read`; when a spec change implies an issue change, plan reports it with `issue-suggest` and does not act.

The builtin graph templates route the same way: `10-story-to-spec`'s `fetch` is plan `issue-read` and its `issue-update` is plan `issue-write` (both were commit before the PR #99 review), and `20-defect-to-spec`'s `issue` node is plan `issue-write`, running **before** `commit-spec` so the committed spec carries its Tracking line. `issue-write` is one of the validator's `gatedTrackerWriteActions` (`bus/graph.go`), so a node sending it must sit below a `wait_human` gate — the approved gate is the user's request. `15-story-to-pr` routes its tracker work the same way: `read-story` is plan `story-read` and `sync-story` is plan `jira-write`, below the run's `tracker-consent` gate. Since MUX-256 the story-working templates (10, 15, 50, 80, 90, 110) take one tracker consent per run in place of a gate per tracker write, and `55-defect-backlog-loop` takes one scoped to defect issues; every tracker stage they add is plan's — `jira-write`, or `issue-write` in the defect loop — pinned by `TestBuiltinStoryTemplatesKeepTrackerInStep` and `TestDefectLoopTakesOneIssueScopedConsent`. `TestTemplatesRouteGitHubIssuesToPlan` pins that no builtin hands a `gh issue` command to another role. See [Graph orchestration](architecture.md#graph-orchestration-control-plane).

**One standing exception, set by the user on 2026-09-28: a newly filed defect gets its tracking issue.** When plan files a new **defect** spec (a `backlog/` spec with a Defects-table row), it does this in the same task:

1. It checks for an existing issue with `gh issue list --state all --search "<ID> in:title"`, and links one if it's found.
2. If none is found, it runs `gh issue create --title "<ID> <summary>" --label type:defect`, with a body holding the problem statement and the spec path.
3. It adds a `**Tracking:**` line with the issue link directly under the spec title.
4. It reports the issue number and URL.

The exception covers only creating and linking an issue for a defect plan just filed. Features and other spec types, editing, closing or deleting issues, and backfilling older specs all stay user-initiated. A failed `gh issue create` is reported verbatim and leaves the spec unlinked; the spec is filed either way. See `agents/planner.md` → *GitHub issues*.

```bash
muxcode send plan issue-read "Report the state of the GitHub issue for MUX-196"
muxcode send plan issue-write "The user asked: file a GitHub issue for MUX-196"
```

### Dev server (serve)

The serve agent manages local development server lifecycles — starting, monitoring, and auto-restarting dev servers (Vite, Next.js, Webpack, Flask, Go, Docker Compose, etc.). It runs in the F5 window.

```bash
muxcode send serve serve "Start the dev server"
muxcode send serve status "Report server status"
muxcode send serve stop "Stop the server on port 5173"
muxcode send serve restart "Restart the dev server"
```

The serve agent:
- Auto-detects project type from `package.json`, framework configs, or Makefile targets
- Prefers repo scripts (`run.sh`, `run-dev.sh`, `dev.sh`) over framework-specific commands
- Checks for port conflicts before starting
- Monitors server health via PID liveness and HTTP probes
- Auto-restarts crashed servers (up to 5 consecutive failures)
- Tracks state in `$MUXCODE_BUS_DIR/serve-state.json`

Tool profile: `bus`, `readonly`, `common`, plus process management (`kill`, `nohup`), HTTP tools (`curl`, `wget`), network inspection (`lsof`, `ss`), framework CLIs (`node`, `pnpm`, `npx`, `python`, `flask`, `go run`, `docker`), and temp file I/O.

### Autonomous Specialists (build, test, review, analyst)

These agents operate autonomously — they receive requests, execute unconditionally, and reply. They never ask for permission before acting. On Codex the read-only roles (`review`, `analyze`) run `-a on-request` — an approval policy, not a sandbox: an in-sandbox command runs unprompted (their instructions, not the flag, are what forbid executing), and "asking" surfaces only as an escalation prompt for a command that must leave the sandbox; the reviewer definition treats reaching that prompt as the error itself, and the daemon's codex-approval watchdog answers it no rather than leaving the agent parked mid-turn until its node times out ([Daemon watchdogs](architecture.md#daemon-watchdogs)).

**Sequence:**
1. Read inbox: `muxcode inbox`
2. Execute their command
3. Reply to requester: `muxcode send <from> <action> "<result>" --type response --reply-to <id>`

**The build agent's lint step, and where `go vet` runs.** Before `./build.sh` the build agent runs its linters in check-only mode (`agents/code-builder.md`). For Go, modules are **found, not assumed**: it lists them with `git ls-files --cached --others --exclude-standard -- 'go.mod' '*/go.mod'` — tracked modules plus any not yet added to git, such as one being written, with ignored paths left out — skipping any under `testdata/` or `vendor/`, and runs `go -C <module dir> vet ./...` once per module, each as its own call — `go -C . vet ./...` for a module at the root, and nothing at a root that holds no `go.mod`. `go -C` keeps the agent at the project root, so its rule never to `cd` into subdirectories still holds. Before [MUX-214](requirements/completed/MUX-214-root-go-vet-false-alarm-from-the-build-agent.md) the lint table said only "detect `go.mod` → `go vet ./...`", with no directory: in a repository whose modules live under a subdirectory — this one — the agent ran it at the root, where it can never pass, on every build. A failing vet in the build pane now reaches edit as a **build** failure, not a test failure; see [Hooks → hook bash](hooks.md#hook-bash-bash-hook).

**The test agent's failure reply, and where the log is.** A failing `./test.sh` names what failed ([MUX-215](requirements/completed/MUX-215-non-reproducible-test-sh-failures-and-lost-failing-output.md)). The name survives into the test agent's test-history row through `hook bash`, which keeps the last 15 lines and then their last 1000 bytes — pinned by sections 7 and 8 of `scripts/test-test-sh-coverage.sh`. Each module's vet and test output is mirrored to `$MUXCODE_TEST_LOG_DIR/<YYYYmmdd-HHMMSS-pid>/<module>.log` (default root `/tmp/muxcode-test-logs`; if the directory cannot be made, nothing is logged and the summary carries no log line). In the closing summary a failed module's line is followed by indented detail lines:

| Line | When | Bound |
|------|------|-------|
| `  log: <path>` | Any failed module | — |
| `  FAIL <package>: <test>, <test>…` | A `go test` failure — one line per failing package, module path stripped, `[build failed]`/`[setup failed]` kept | Four packages, then `  ... N more failing package(s), see the log`; each line clipped to 120 characters |
| `  vet <file:line: finding>` | A `go vet` failure | Three findings |

A passing run prints no detail lines, and the `<module>: <status>` lines, the counts line and the exit codes are unchanged. The test agent's failure reply quotes the `FAIL`/`vet` lines and the `log:` path (`agents/test-runner.md`), and it does not rerun the suite to check for flakiness — a rerun that passes is how a failure went unnamed twice on 2026-11-13. The lines sit at the end of the output because that is what a history row keeps: hook capture takes the last 15 lines and, since MUX-215, the **last** 1000 bytes of them (`clipOutput`, `bus/hook.go`) — it used to keep the first 1000, which cut the summary off whenever long test lines preceded it. The log directory is under `/tmp`, so macOS removes logs untouched for three days.

### PR Reading (via commit agent)

PR review analysis runs in the **commit window** via the git-manager agent. The edit agent delegates with action `pr-read`:

**Invoke from the edit agent:**
```bash
muxcode send commit pr-read "Read PR reviews and CI failures on the current branch and report suggested fixes"
```

The git-manager reads reviews, CI checks, and inline comments, categorizes them (must-fix / should-fix / informational), and reports a structured summary back to edit.

**Verdict sentinel on graph dispatches.** When the request comes from the graph executor (sender `daemon`), the reply must end with `EXIT=0` when the requested state holds or `EXIT=1` when it does not — a `pr-read` reply runs no git command, so no hook row backs it, and without the sentinel the node parks on an unverified hold for a person to approve a verdict already sitting in the text (`git-manager.md`). **A question-shaped node overrides that default in its own message:** when the node asks *whether* something holds rather than telling the agent to make it hold, the requested state is "the lookup completed", so both answers end `EXIT=0` and `EXIT=1` is reserved for a lookup that could not be completed at all. `80-pr-review-fix`'s `find-pr` and `read-comments` say so, as `commit-pr-review-loop`'s `pr-precheck` and `verify-pr` did until that template's removal on 2026-09-24, (*"EXIT=0 EITHER WAY"*) and branch on the `PR-CONFIRMED` / `NO-PR-FOUND` tokens through their condition nodes. Read the default literally, an honest `NO-PR-FOUND EXIT=1` fails the node, and because only a success edge leaves it the run ends *failed with no live edge* before the condition that routes "no PR" ever evaluates — the latent shape `verify-pr` carried since it shipped and `pr-precheck` inherited on 2026-09-16. Pinned by `TestCommitPrReviewLoopQuestionNodesDeclareExitConvention` (the wording) and `TestCommitPrReviewLoopPrecheckRouting` (the routing, with an incomplete lookup `EXIT=1` → `GraphRunFailed` as the negative control). Since 2026-09-16 the executor also **seeds** the instruction itself: `seedVerdictToken` appends `verdictTokenInstruction` to every send dispatch whose action no command can evidence (`edit`, `comment`, `review`, `update-docs`, `pr-read`, `jira-write`, …), exactly as spawn workers have been seeded since MUX-148 Phase 3 — so a role definition that omits the sentinel is no longer the last line of defence. A build, test or deploy node is deliberately *not* seeded: its command row is the stronger signal, and a second signal invites the conflict hold.

**Standalone use** (outside a session):
```bash
export BUS_SESSION="your-session"
muxcode agent launch pr-read
```

### Autonomous Agent (agent)

The autonomous agent operates a complete Jira story lifecycle without user intervention — from reading todo stories to submitting completed PRs. It shares the F2 window with the edit agent via mode cycling (press F2 when on the edit window to toggle, or `prefix + a` from any window).

**Mode cycling**: `muxcode mode cycle` swaps panes between the edit agent (nvim + Claude Code) and the autonomous agent (console viewer + Claude Code). All processes persist across cycles — nvim, edit agent, and autonomous agent keep their sessions alive in hidden tmux holding windows.

| Command | Description |
|---------|-------------|
| `muxcode mode cycle` | Cycle to next agent on the edit window |
| `muxcode mode status` | Show current agent, cycle index, registered agents |
| `muxcode mode switch <mode>` | Jump directly to a specific agent by mode name |
| `muxcode mode list` | List all registered agents with current indicator |

**Startup**: every launch puts a `startup` action in the agent's inbox, and the launcher chooses its form from **why** the agent was launched (`muxcode agent launch auto --reason <reason>`, [MUX-141](requirements/completed/MUX-141-auto-agent-restart-relaunches-graph-runs.md)) — the agent never infers that from memory, inbox or pane. `Agent started —` (a user-initiated start, `--reason user`): search Jira, present the stories, stop at the list until the user chooses. `Session started —` (a restart, reload, resume or mode cycle, an omitted reason, or `MUXCODE_AUTO_STARTUP_TASK=0`): restore context, report what would have been resumed, and idle — no Jira search and no delegation until told. Before this, every restore of a session launched a spec-to-pr run nobody asked for (2026-09-02). The full form is `muxcode agent launch <role> --reason <user|restart|reload|mode-cycle|resume|spawn>` (`bus.LaunchReason`; every road builds its launch line through `AgentLaunchCommand`); only `user` seeds the auto agent's Jira story search, and an omitted or unknown reason reads as a restart, so the agent restores context, reports what it would have resumed and idles. `MUXCODE_AUTO_STARTUP_TASK=0` (the literal `0`) withholds the task on a user start too. Defined in `agents/autonomous-agent.md` § Startup (and its `agents/harness/` twin).

**Story lifecycle**: The agent polls Jira for assigned todo stories, creates feature branches, writes requirements docs, opens review PRs, implements approved requirements via build/test/review delegation, and submits implementation PRs. Jira status transitions happen automatically (To Do → In Progress → Done).

**Delegation model**: The agent delegates autonomously to all specialist agents — `commit` (branch, commit, push, PR), `build`, `test`, `review`, `deploy`, `run`, `watch`, and `plan`. All delegations use `--wait` for synchronous responses.

**Task file**: The agent reads `.muxcode/agent-tasks.md` (or `MUXCODE_AGENT_TASKS` path) for natural-language task configuration — polling intervals, story limits, guardrails. Changes take effect on the next heartbeat cycle without restart. Env vars override task file values.

**Story lifecycle skill**: The workflow is defined in `skills/story-lifecycle.md` — users can override it via `.muxcode/skills/story-lifecycle.md` to customize the pipeline (skip requirements PR, add deploy phase, etc.).

**Heartbeat**: The daemon fires a `heartbeat` action to the agent inbox at `MUXCODE_AGENT_HEARTBEAT` interval (default 30 minutes). What the agent does with it depends on its state: while working a story the user confirmed in this conversation, it checks for higher-priority stories, PR status on open PRs, and stale delegations, then writes its state files; while awaiting the user — idle after a `Session started —` restore, with `MUXCODE_AUTO_STARTUP_TASK=0`, or stopped at the story list — it only writes the local idle state files for the console viewer: no Jira search, no PR read, no delegation (`agents/autonomous-agent.md` § Heartbeat). Set to `0` to disable.

**Console viewer**: The left pane shows a Dracula-themed activity log (`muxcode console agent`) with a status header displaying: current story, phase, stories done, uptime, and last heartbeat. Query status programmatically via `muxcode agent status`.

**State files** (per-session, in `$MUXCODE_BUS_DIR/`):

| File | Purpose |
|------|---------|
| `mode-cycle-edit.json` | Cycle state: current index, registered agents |
| `agent-current-story` | Current Jira key being worked |
| `agent-phase` | Current phase: requirements, implementation, waiting |
| `agent-stories-done` | Count of completed stories this session |
| `agent-last-heartbeat` | Timestamp of last heartbeat |

**Safety guardrails**:

| Guardrail | Default |
|-----------|---------|
| Max stories per session | `MUXCODE_AGENT_MAX_STORIES` = 5 |
| Max build/test/fix iterations per story | `MUXCODE_AGENT_MAX_ITERATIONS` = 10 |
| PR wait timeout | `MUXCODE_AGENT_PR_MAX_WAIT` = 3600s |
| Consecutive failures before pause | `MUXCODE_AGENT_PAUSE_ON_FAILURE` = 3 |
| Branch protection | Always feature branches, never main |
| Commit delegation | All commits via commit agent |

Core code: `bus/mode.go` (cycle state, pane swap), `bus/console.go` (agent status header, console renderer), `cmd/mode.go` (CLI), `cmd/agent.go` (status sub-subcommand).

### Observers (watch)

The watch agent monitors logs from various sources — local files, CloudWatch, Kubernetes, Docker — and reports findings back to the edit agent. It is **read-only** by default: no Write/Edit tools, no git commands. It uses `muxcode log watch "summary"` to record observations to the watch history.

**macOS, iOS and tvOS apps** ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md); the same recipe is in `agents/log-watcher.md`). Apple apps log to the unified log, read with `log`. Filter by the app's process or its `os.Logger` subsystem, and **bound every call** — `log show --last` or `log stream --timeout` — because an open stream blocks the pane and the bus cannot deliver to watch while it runs. Every call is piped through `muxcode pii-scrub`.

| Target | Command |
|--------|---------|
| macOS app, recent | `log show --last 5m --style compact --predicate 'process == "MyApp"' 2>&1 \| muxcode pii-scrub` |
| macOS app, follow | `log stream --timeout 2m --style compact --predicate 'subsystem == "com.example.myapp"' 2>&1 \| muxcode pii-scrub` |
| iOS simulator | `xcrun simctl spawn booted log stream --timeout 2m --style compact --predicate 'process == "MyApp"' 2>&1 \| muxcode pii-scrub` |
| tvOS simulator | as iOS, naming the Apple TV simulator's UDID (`xcrun simctl list devices booted`) instead of `booted` when more than one simulator is booted |

Errors only: add `AND messageType == error` to the predicate. Booting, installing and launching the app on a simulator is **serve**'s work and signing or installing on a device is **deploy**'s — watch only reads (`appleLogTools` grants it `log stream`/`log show`, `xcrun simctl list` and `xcrun simctl spawn … log …`, nothing more). A physical iPhone or Apple TV is not covered — its logs need Console.app.

### Tool Specialists (deploy, run, commit)

These agents receive requests and execute, but may require more context or confirmation depending on the operation.

### Spawned Agents (temporary)

Any agent can create a temporary spawned agent for one-off tasks. The spawn inherits the base role's agent definition, tool permissions, and prompts but runs with a unique bus identity (`spawn-{id}`).

```bash
# Spawn a review agent for a one-off task
muxcode spawn start review "Review the changes in bus/guard.go"

# Check status
muxcode spawn list

# Get the result after completion
muxcode spawn result <id>

# Clean up
muxcode spawn clean
```

Spawned agents:
- Run in their own tmux window (named `spawn-{id}`)
- Receive their task via the bus inbox (pre-seeded before launch)
- Send results back to the owner via normal bus messages
- Are tracked in `spawn.jsonl` and monitored by the daemon
- Block commits while running (same as background processes)
- As graph workers (`50-spec-to-pr`'s `implement` and `fix` nodes), verify a phase through the **run agent** — `muxcode send run run "bash scripts/test-<feature>.sh" --wait` — and quote its counts and task id before reporting; never `go test`, the graph's test node owns the suite. Plan's verify credits the run agent's store row, not the worker's report (MUX-167)

## Local LLM Agent (Ollama)

Any agent role can optionally run via a local LLM (Ollama) instead of Claude Code, reducing API costs for roles that primarily execute structured commands (e.g. git operations).

### Configuration

Set per-role CLI override in `.muxcode/config`:

```bash
MUXCODE_COMMIT_CLI=local           # commit agent uses local LLM
MUXCODE_OLLAMA_MODEL=qwen3:4b  # global default model (all local roles share it)
MUXCODE_COMMIT_MODEL=llama3.1:8b   # per-role model override
MUXCODE_OLLAMA_URL=http://localhost:11434  # Ollama URL (default)
```

The variable format is `MUXCODE_{ROLE}_CLI=local` where `{ROLE}` is the uppercase canonical role name (e.g. `COMMIT` for the commit agent, `BUILD` for the build agent, `ANALYZE` for the analyze agent).

**Per-role model selection:** Each role can use a different model via `MUXCODE_{ROLE}_MODEL`. Resolution order: per-role env var → `MUXCODE_OLLAMA_MODEL` → default (`qwen3:4b`).

The mechanism exists, but **no role sets it by default, and that is deliberate**: two roles on two different models means two models resident at once. The default configuration keeps exactly one set of weights in memory across every local role. Pin a per-role model only if you are willing to pay for a second resident model.

### How it works

1. The provider system resolves `MUXCODE_{ROLE}_CLI` for the role
2. If `"local"`, `LocalProvider.ConfigureLaunch()` sets `IsLocal=true` and builds harness args
3. `RunAgentLaunch()` verifies Ollama is reachable (`GET /api/tags`)
4. If reachable: runs `muxcode-llm-harness run <role>` (or `muxcode agent run <role>` as fallback)
5. If unreachable: falls back to Claude Code with a warning

### Antigravity CLI and Gemini CLI

Two opt-in providers (MUX-017): `MUXCODE_{ROLE}_CLI=agy` or `gemini`. Neither is any role's default, and nothing moves a role onto one. Both answer `SupportsHooks()` true, `SelfPollsInbox()` false and `PaneIsEvidence()` false. Flow and guard answers: [Architecture](architecture.md#antigravity-and-gemini-cli-agent-flow).

**Hook equivalence** — each CLI's own events are folded into the Claude shape before any guard or chain code sees them:

| | `agy` | `gemini` |
|--|-------|----------|
| Hook file | `.agents/hooks.json` | `.gemini/settings.json` (merged, never clobbered) |
| Events written | `PreToolUse`, `PostToolUse`, `PreInvocation`, `Stop` | `BeforeTool`, `AfterTool` |
| Read as | The same names (`parseAgyEvent`) | `PreToolUse`, `PostToolUse` (`normalizeGemini`) |
| Exit code of a command | Not in the hook payload — read from the transcript at the next `PreInvocation` or `Stop` | In the `AfterTool` payload |

**Tool names.** A role's Claude profile is translated to native names by `agyToolsByBase` and `geminiToolsByBase`; hook events come back through `agyClaudeTools` and `normalizeGemini`, where `agy`'s `read_file` reads as `Read` and `search_web` as `WebSearch`:

| Claude | `agy` | `gemini` |
|--------|-------|----------|
| `Bash` | `run_command`, `manage_task` | `run_shell_command` |
| `Read` | `read_file` | `read_file`, `read_many_files` |
| `Write` | `write_file` | `write_file` |
| `Edit`, `MultiEdit` | `edit_file` | `replace` (`Edit` only) |
| `Grep` | `read_file` | `grep_search` |
| `Glob` | `read_file` | `glob` |
| `WebSearch` | `search_web` | `google_web_search` |
| `WebFetch` | `search_web` | `web_fetch` |

**Tool profiles.** A role's profile is translated by `translateTools`. An entry with no equivalent is left out and named, never passed through; for `gemini` the names go in one `gemini-tools-unmapped` lifecycle row. A `CdPrefix` role gets a cd-prefix line in its prompt. `gemini` runs under `--approval-mode yolo` with no `--policy` file, so the hook guard (`CheckGeminiToolProfile`) is its tool boundary. It checks by tool name: any `Bash(...)` grant allows `run_shell_command` as a whole, with the ordinary guard rules still judging the command, and a `gemini` tool no Claude tool maps to is refused.

**Per-role prompt files:**

| CLI | File | Selected by |
|-----|------|-------------|
| `agy` | `.agents/agents/muxcode-<role>.md` | `--agent muxcode-<role>` |
| `gemini` | `.gemini/system-<role>.md` | An absolute `GEMINI_SYSTEM_MD` in the agent's environment |

**Measured and not measured** (2026-12-18, [MUX-017](requirements/completed/MUX-017-gemini-cli-provider.md)):

| Fact | Status |
|------|--------|
| `agy` hook payload shapes, its transcript format, `stepIdx` equal to the result step's index, `exit_code` present only in the transcript, and the `PostToolUse` then `PreInvocation` timing | Measured live against `agy` 1.6.x |
| `agy`'s idle prompt, footer, sign-in and trust screens; a transcript with several tool calls in one response | Not measured — built from documentation and tested against constructed panes and transcripts |
| Every `gemini` value: hook stdin shape, exit code 2 blocking a call, the idle prompt, `/compress`, the model ids, `--skip-trust` | Not measured — built from the Gemini CLI documentation and tested against a stub; no `GEMINI_API_KEY` was available |

The spec's post-merge checks close these: one live `agy` agent end to end, the real guard refusing a prohibited command, a witnessed history row in an interactive session, the `agy` TUI against a captured pane, several `agy` roles in one checkout, and for `gemini` a live agent, its hook shape and exit code, idle prompt, compaction command, model names and transcript format.

### Differences across providers

| Aspect | Claude Code | OpenCode (TUI) | Codex CLI | Local LLM (Ollama) |
|--------|------------|----------------|-----------|-------------------|
| System prompt | Claude Code built-in + agent file | Agent markdown body + shared prompt | Shared `.codex/AGENTS.md` + prompt instructions | Same assembly: agent def + shared + skills + context.d + resume |
| Tool enforcement | `--allowedTools` flag | `permission` blocks in agent config | `.codex/AGENTS.md` instructions | `IsToolAllowed()` in Go, same patterns |
| Hook chains | PostToolUse hooks fire automatically | No hooks — role-specific prompt instructions + adapted body text + send policy bypass | Hook road (default): `PostToolUse` hooks fire, no chain text, no bypass. Scrape road (opted out or ineligible codex): no hooks — prompt instructions + send policy bypass | Bash commands logged directly to `{role}-history.jsonl` |
| Conversation state | Managed by Claude Code | Managed by OpenCode TUI (auto-compact) | Managed by Codex CLI | Reset between inbox checks (prevents unbounded context) |
| Idle detection | `❯` prompt match | Not supported (TUI) | Heuristic (`>` prompt / "Summarize") | Not supported |
| Message delivery | Self-poll + true `acked` receipt | Verified-inject + `delivered` receipt | Scrape road: verified-inject + `delivered` receipt. Hook road: `Stop`/`UserPromptSubmit` hooks consume + true `acked` receipt | In-process consume + true `acked` receipt |
| Cost | Anthropic API usage | Provider-dependent (multi-provider) | OpenAI API usage | Free (local compute) |

### Message delivery and receipts

Inbox delivery is tracked by **per-message receipts** (`bus/delivery.go`) — a positive
signal that an agent actually consumed a message, replacing the daemon's older pane-scrape
"did it look idle?" inference. A receipt's *kind* depends on whether the provider's runtime
can consume its own inbox in-process:

| Provider | Consumes inbox in-process? | Receipt kind | Means |
|----------|---------------------------|--------------|-------|
| Claude Code | Yes — runs `muxcode inbox` via a Bash tool (self-poll loop) | `acked` (true consume-ack) | The agent read the message |
| Local harness | Yes — `AgentLoop` consumes in-process | `acked` (true consume-ack) | The agent read the message |
| OpenCode (TUI) | No — receives text only via pane injection | `delivered` (verified-inject) | Text confirmed to reach the pane, not that the agent processed it |
| Codex CLI (scrape road) | No — same limitation | `delivered` (verified-inject) | Same as OpenCode |
| Codex CLI (hook road, MUX-159) | Yes — `hook stop` / `hook prompt-submit` consume from the agent's own hook subprocess | `acked` (true consume-ack) | The agent's runtime read the message before it continued |

**Claude / harness** produce a **true receipt** — the agent's own inbox read writes it.
Claude keeps a background `muxcode inbox --poll --loop` listener alive via a `Stop` hook;
the harness consumes in-process.

**The Claude listener only waits (MUX-255).** It is a wake-up, not a reader:

| Step | Who | What happens |
|------|-----|--------------|
| 1 | Listener | Blocks until the inbox holds a message, then prints a notice — each message's id, sender, type and action, never its payload — and exits. Nothing is consumed, no receipt is written |
| 2 | Agent | Runs `muxcode inbox`: this read consumes the messages and writes the `acked` receipt |
| 3 | Agent | Acts on each message and replies, one reply per request id |
| 4 | Agent | Relaunches `muxcode inbox --poll --loop` as a background Bash command |

Two rules follow, and the role prompt (`BuildProtocol`, `bus/prompt.go`) states both: never act on
the listener's notice alone, and never relaunch the listener before reading — one relaunched over
an unread inbox returns at once.

So a receipt proves that an agent's own `muxcode inbox` read the message. Until 2026-12-09 the
listener consumed and receipted, and the receipt proved only that the listener had printed the
message to an output file: Claude Code's completion notice gives that file's path, not its text,
and an agent that ran `muxcode inbox` found nothing. Commit lost two requests that way on
2026-12-08, edit three graph dispatches on 2026-12-09. A request lost like that now shows in
`muxcode diagnose <role>` as [`rescued-unanswered`](agent-bus.md#muxcode-diagnose).

**OpenCode / Codex** cannot run `muxcode inbox` in-process — their TUI only receives text
via `tmux send-keys`. Delivery therefore uses **verified injection** (`bus/inject_verify.go`):
inject the wake-up, confirm the text actually left the composer (re-sending Enter if it
parked), and only then consume the inbox and write a `delivered` receipt. A dropped Enter no
longer loses the message — the inbox is left intact for the next cycle.

**One reply command per request (MUX-189)**: a typed wake-up batch tells the agent how to answer
every request it holds, not only the last (`withReplyInstructions`, `bus/provider.go`):

| Batch on OpenCode or scrape-road Codex | Reply instruction |
|----------------------------------------|-------------------|
| One request | As before — one `muxcode send <target> response … --reply-to <id>` command, stated before and after the payload |
| Several requests | "This message holds N requests", then a numbered list — `[1] muxcode send <target> … --reply-to <id> [2] …` — one command per request, each to that request's own `ReplyTarget`, before and after the payload |
| Events and responses | None — nothing is owed for them |

The agent runs each listed command **as written**, keeping its target and its `--reply-to` id — the
target is the request's reply role when it names one, which is not always who sent it (a test-chain
review request comes from test and is answered to edit). The agent definitions say the same thing
("reply to each request id listed"), so the instruction and the payload agree. Before this, the payload named only the last request's id: an agent handed
requests A and B answered B, and A's task ran out its 600 s `task-timeout` with the answer on
screen. Claude's listener and the Codex hook road were never affected — each message there already
carries its own `To reply` line.

**Injection guard (MUX-164)**: every typed injection — the Codex scrape and hook roads, OpenCode,
and Claude's `SendWakeUpWithText` (the `deliver --force` road) — captures the pane first
(`captureInjectionTarget`, `bus/provider.go`: the visible pane plus 8 history lines). A pane whose
**last** non-blank line is a shell prompt is refused with `ErrInjectionSkipped`: the agent has died
and its shell would run the payload as a command — on 2026-09-09 a wake sentence landed in bash as
`-bash: You: command not found`, and a scrape-road payload would have executed. An unreadable pane
is refused too, as a plain error (one receipt-gap attempt, not a re-armed episode). Both refusals
write an `injection-refused` lifecycle row naming the reason; a live Codex trust prompt is answered
with Enter (an `auto-accept`/`trust-prompt` row) and the injection deferred, and a live Codex
update prompt is answered with Skip (`SkipCodexUpdate`, an `auto-accept`/`update-prompt` row —
or `update-skip-failed` and nothing pressed when Skip cannot be shown highlighted) and the
injection deferred likewise, since the Enter a wake-up ends with would otherwise choose the
pre-selected *Update now* (see [Codex self-update prompt](#multi-cli-provider-support)). `deliver --force`
gets no exception — the same flag rides the daemon's automatic recoveries, so a force pass-through
would let them type blind. The prompt test is `hasShellPromptSuffix` (`bus/agent_health.go`),
shared with the health probe's `isShellPrompt` and with OpenCode's `DetectTaskCompletion` (a bare
shell has no result to read either), so all three agree on what a dead pane looks like. A scratch
pane that receives injections in an integration script must therefore look like an agent — a `❯`
stand-in — never a bare shell.

**Limitation**: a `delivered` receipt confirms the text reached the pane, **not** that the
agent processed it. A true `acked` receipt for these TUIs would need upstream support or an
in-pane poll command they do not currently expose. Whether OpenCode Go / Codex can be
configured to run `muxcode inbox --poll` themselves — upgrading them to true receipts — is an
**open item** for OpenCode. **Codex closed it on the hook road (MUX-159)**: its `Stop` and
`UserPromptSubmit` hooks run `muxcode hook stop` / `hook prompt-submit`, which consume the inbox
in a subprocess of the agent itself and write true `acked` receipts; the wake-up typed into its
pane is the fixed sentence only, never a payload. See [Hooks](hooks.md#codex-hooks).

A daemon backstop (`checkPollHealth`) watches for a growing **receipt gap** (inbox messages
with no receipt past a threshold), re-drives delivery, and alerts edit if the gap persists —
detecting a dead self-poll loop or delivery sidecar via a positive signal rather than
pane-scraping. See the [delivery-acknowledgement spec](requirements/completed/MUX-050-delivery-acknowledgement.md).

### CLI

```bash
muxcode agent run <role> [--model MODEL] [--url URL]
```

See [Agent Bus CLI](agent-bus.md#muxcode-agent) for full reference.

## Message Bus Protocol

All agents share the same bus protocol:

```bash
# Check inbox
muxcode inbox

# Send a message
muxcode send <to> <action> "<message>"

# Reply to a request
muxcode send <from> <action> "<result>" --type response --reply-to <id>

# Read memory
muxcode memory context

# Save learnings
muxcode memory write "<section>" "<text>"

# Search memory
muxcode memory search "<query>" [--role ROLE] [--limit N]

# List all memory sections
muxcode memory list [--role ROLE]
```

## Customization

### Override an Agent

Create a custom agent file in your project:

```bash
mkdir -p .claude/agents
cp ~/.config/muxcode/agents/code-builder.md .claude/agents/code-builder.md
# Edit to add project-specific instructions
```

### Add a New Role

1. Add the window to your config:
   ```bash
   MUXCODE_WINDOWS="edit build test review deploy run commit watch api analyze"
   ```

2. Add a role mapping if window name differs from role:
   ```bash
   MUXCODE_ROLE_MAP="docs=documentor"
   ```

3. Add the role to known roles:
   ```bash
   MUXCODE_ROLES="documentor"
   ```

4. Create an agent definition:
   ```bash
   # ~/.config/muxcode/agents/repo-documentor.md
   ```

5. Add a case to `AgentFileName()` in `bus/launch.go` to map the role to its agent filename. Optionally add a tool profile entry in `bus/profile.go` to scope the agent's permissions.

### Agent Permissions

Agents have scoped permissions via tool profiles (`bus/profile.go`). The `--allowedTools` flags are resolved dynamically by `muxcode tools <role>` and passed to Claude Code at launch. Default permissions per role:

- **plan**: `Read`, `Glob`, `Grep`, `Write`, `Edit`, read-only git (`git diff`, `git log`, `git status`, `git rev-parse`, and `git branch` with `--show-current`, `--list`, `--all --list` or `-a --list`), `tree`, `python3`, `jq` (scoped to docs directories), `muxcode atlassian` reads, and `gh issue create/edit/delete/close/reopen/comment/view/list/status` — mirroring `planGitHubIssueVerbs` in `bus/hook.go`; no other `gh` command
- **edit**: `Read`, `Glob`, `Grep`, `tree`, `python3`, `jq` (read-only — deliberately **no** `Write` or `Edit` tools, enforcing delegation via the bus)
- **build**: `./build.sh`, `make`, `go build`, `pnpm build`, `cargo build`
- **test**: `./test.sh`, `./scripts/test-and-notify.sh`, `make test`, `pnpm test`/`pnpm run test`, `npm test`/`npm run test`, `yarn test`/`yarn run test`, `go test`, `go vet`, `jest`/`npx jest`, `npx vitest`, `pytest`/`python -m pytest`, `cargo test` — every command `test-runner.md`'s detection order can choose (a request-named command, else `test-and-notify.sh`, `./test.sh`, `make test`, `package.json`'s `test` script via the lockfile's package manager, `pytest`, `go test`, `cargo test`; nothing applicable ends `EXIT=1`)
- **serve**: `curl`, `wget`, `lsof`, `kill`, `nohup`, `node`, `pnpm`, `npx`, `python`, `flask`, `go run`, `docker`, `make`, repo scripts (`run.sh`, `run-dev.sh`, `dev.sh`), temp file I/O
- **review**: `git diff`, `git log`, `git status`, `git show` (read-only git), `bash scripts/check-control-removal.sh` (the one script it runs, in a repository that has it; read-only — [Control tests](integration-tests.md#control-tests)), `Write`
- **commit**: `git *`, `gh *` (all git and GitHub CLI subcommands), `Write`, `Edit`
- **deploy**: `cdk`, `terraform`, `pulumi`, `aws`, `sam`, `curl`, `wget`, `./build.sh`, `make`, read-only git, `Write`, `Edit`
- **run**: unrestricted (no `--allowedTools` filter)
- **analyze**: bus commands + Read, Glob, Grep (no shell commands)
- **watch**: `tail`, `journalctl`, `aws logs`, `kubectl logs`, `docker logs`, `stern`, `ssh`, `lnav` (read-only log tools)
- **pr-read**: `gh pr view/checks/diff/review/list/status`, `gh api`, `git diff/log/status/show/blame/rev-parse/branch`, `jq` (read-only: scoped gh + git, no Write/Edit)
- **api**: `curl`, `wget`, `http`, `jq`, `python`, `node`, `openssl`, `base64`, `dig`, `nslookup`, `Write`, `Edit`

Build, test and deploy run their evidence command **as its own tool call**: `hook guard` denies a build/test/deploy statement that is chained with anything else (a `muxcode send` ack, `;`/`&&`), piped, or backgrounded, because the PostToolUse hook classifies a call by its first statement and records the last one's exit code — bundled, it records nothing and the chain never fires (the hook-road evidence rule, [Hooks](hooks.md#hook-guard-edit-guard)). A leading `cd … &&` or env assignment is fine. `code-builder.md` and `test-runner.md` state it in their sequences.

**Build, test and review never author** ([MUX-157](requirements/completed/MUX-157-role-boundary-an-agent-can-ignore.md)). They may not write a source file — any path inside the checkout except build's own `bin/`; paths outside it (`/tmp`, caches, home) stay writable. Watch and analyze are not guarded (the user's decision of 2026-11-24). A refused agent reports what needs changing to edit and does not route around the refusal. How it is enforced depends on the road:

| Road | Enforcement |
|------|-------------|
| Claude, hook-road Codex | The PreToolUse guard: every file-tool and `apply_patch` path, and the files a recognised shell writer, redirect or `tee` targets, with a `role-write-refused` lifecycle row ([Hooks](hooks.md#hook-guard-edit-guard)) |
| OpenCode | No guard runs. The three profiles carry `DenyTools: sourceWriteDenyTools` as bash deny rules (`sed -i*`, `sed --in-place*`, `perl -i*`, `perl -pi*`, `gofmt -w*`, `goimports -w*`, `gofumpt -w*`, `* --fix*`, `* --write*`), and `translateToolProfile` writes a path-aware `edit:` map — `"*": deny`, then `"/*": allow` (outside the project), then `"bin/*": allow` for build |
| Scrape-road Codex (`MUXCODE_CODEX_HOOKS=0`, or an ineligible codex) | **None.** No hook runs, and Codex runs unsandboxed by default since 2026-11-02 |

Two OpenCode differences follow from a glob being unable to read a command's operands: a shell writer is refused wherever it writes, `/tmp` included, and a redirect into the tree is **not** refused. The `edit:` map relies on opencode (read in v2.4.1) turning the legacy map into ordered rules where the last match wins, with in-project files named by project-relative path — documented for `read` and inferred for `edit`. A real OpenCode run confirmed it for the test role on 2026-11-25 (`scripts/test-role-write-guard.sh --live`: the in-checkout write was refused with `Permission denied: edit`, the outside one landed); build's `bin/*` re-allow has not been run live. The opencode docs also mark the V1 `permission:` block `WriteAgentConfig` writes as deprecated in favour of V2 `permissions:` rule lists; it still converts today.

On every road a write the patterns do not recognise passes — an interpreter writing a file, a `$var` redirect target, a formatter that writes by default (`black`, `ruff format`, `cargo fmt` without `--check`), `go mod tidy`, `go generate`. That is the command-shape limit [MUX-197](requirements/completed/MUX-197-guard-and-allowlist-bypassable-by-command-shape.md) records.

All agents have access to `muxcode` commands. The edit agent's lack of `Write`/`Edit` tools is enforced at the tool profile level — Claude Code will not auto-approve file modifications, ensuring all code changes go through the user's accept/reject flow.

## Memory

Memory has two layers — project-level and global (cross-session):

```
.muxcode/memory/                     # Project-level (per-project)
├── shared.md                        # Cross-agent learnings
├── edit.md                          # Edit agent learnings
├── build.md                         # Build agent learnings
└── ...

~/.config/muxcode/memory/            # Global (cross-session, all projects)
├── shared.md                        # Universal shared learnings
├── {role}.md                        # Universal per-role learnings
└── {role}/                          # Daily archives
    └── YYYY-MM-DD.md
```

Agents read memory with `muxcode memory context` (includes both global and project memory) and write with `muxcode memory write "<section>" "<text>"` (project) or `muxcode memory write-global "<section>" "<text>"` (global). Use `--no-global` on context to skip global memory. To find specific learnings, use `muxcode memory search "<query>"` (BM25 search with `--scope project|global|all`) or `muxcode memory list` to see all sections.

Global memory stores universal patterns (conventions, tool quirks, workflow preferences) that apply across all projects. Project memory stores project-specific learnings (build commands, architecture decisions, test patterns).

## Tool profiles

Per-role tool permissions defined in `bus/profile.go`. Each profile specifies which `--allowedTools` patterns the agent receives.

| Component | Description |
|-----------|-------------|
| `Include` | Shared tool groups to inherit (`bus`, `readonly`, `common`) |
| `CdPrefix` | Auto-generate `cd <dir> &&` variants of commands |
| `Tools` | Role-specific `--allowedTools` patterns |

Shared groups:

- `bus` — `Bash(muxcode *)` and bus CLI commands
- `readonly` — `Read`, `Glob`, `Grep`
- `common` — `ls`, `cat`, `diff`, `sed`, `awk`, etc.

**Apple and Swift groups** ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)): one list per role that needs the toolchain, appended to that role's `Tools` rather than registered as a shared group, because only `Tools` get `CdPrefix` variants and a nested SwiftPM package is run as `cd packages/Kit && swift build`.

| Role | Group | Grants |
|------|-------|--------|
| build | `appleBuildTools` | `swift build`, `swift package`, `xcodebuild`, `xcrun xcodebuild`, `xcodegen` |
| test | `appleTestTools` | `swift test`, `xcodebuild`, `xcrun xcodebuild`, `xcodegen` |
| watch | `appleLogTools` | `log stream`, `log show`, `xcrun simctl list`, `xcrun simctl spawn … log stream` / `log show` |
| serve | `appleServeTools` | `open`, `swift run`, `xcrun simctl list` / `boot` / `install` / `launch` / `terminate` |
| deploy | `appleDeployTools` | `codesign`, `xcrun devicectl`, `xcrun notarytool`, `xcrun stapler`, `plutil`, `iconutil`, and `security` narrowed to `find-identity` / `find-certificate` / `import` |

No role gets a blanket `security`, `simctl`, `xcrun` or `swift` grant: `security`'s password verbs (`find-generic-password -w`, `dump-keychain`) print keychain secrets, so only identity lookup and import are allowed. Simulator control sits with serve, signing and device install with deploy, log reading with watch. Pinned by `TestResolveTools_AppleToolchain` (per-role wants, cross-role negative controls, no keychain-secret verb for any role); edit's matching denies are above under [Orchestrator (edit)](#orchestrator-edit).

CLI: `muxcode tools <role>` — resolves includes, applies CdPrefix, outputs one pattern per line. Patterns use Claude Code `--allowedTools` glob syntax (e.g. `Bash(git diff*)`).

**Process substitution**: `Bash(diff *)` does NOT match `diff <(...)` — Claude Code treats `<()` as a special construct requiring explicit `Bash(diff <(*)`.

**Plain commands only (local-LLM executors)** ([MUX-197](requirements/completed/MUX-197-guard-and-allowlist-bypassable-by-command-shape.md), user decision 2026-11-24): where muxcode enforces these patterns itself — `isBashAllowed` in `bus/tools.go` for the `muxcode agent` loop and in `harness/tools.go` for the harness — a line is refused unless it is **plain**, and only then glob-matched. The allowlist is the only gate on those roads, and the glob's `*` spans `;`, `|` and `&&`, so before this `Bash(gh issue list*)` also admitted `gh issue list; gh pr merge 1`.

| | |
|---|---|
| Plain | One statement with none of `;` `\|` `&` `` ` `` `$` `<` `>`, and no newline, tab or other control whitespace — quoted or not, since nothing here interprets shell |
| The one exception | A leading `cd <path> &&`, its path free of quotes and metacharacters |
| Not refused | Braces, parentheses and quotes: `muxcode graph create --json '{…}'` and a Jira search calling `currentUser()` pass |
| The test | `plainRest` (`bus/hook.go`), the same test the guard's `gh issue` carve-out applies. The harness is a separate module and carries its own copy; `TestPlainCommandTable` in both modules reads one table, `tools/muxcode/bus/testdata/plain-commands.txt`, so the copies cannot drift |

What a local agent loses: pipes, redirects (`2>&1` included — it was redundant, the executors already return stderr with stdout), `;` and `&&` chains, `$` expansion and heredocs. A refused call's result keeps `not allowed by tool profile` and adds why and the plain form (`bashRefusal`), so a model is not left retrying the same shape.

What changed with it:

- The harness definitions (`agents/harness/`) and prompt builders show plain lines only, one command per call.
- Review logs its findings with one line, `muxcode log review "<summary>" --exit-code 0 --output "<findings>"`, in place of a heredoc.
- The prompt agent spells each `$` in `graph create --json` as the JSON escape `\u0024`; JSON decodes it back, so `\u0024{intent}` is stored as `${intent}`.
- For provider `local`, the `muxcode agent` road's shared prompt carries a plain-commands note in place of the console-logging recipes; that loop logs history itself.
- **Recorded limits, no allowlist exception:** a local auto agent does not write its state files (`agent-current-story`, `agent-phase`, `agent-stories-done`) and names the story, phase and count in its reply instead; a local planner does not open the file in Neovim and names it in its reply. The auto agent has no write tool to fall back on: its profile grants `Write(*)`, and `hasToolPattern` recognises only a literal `Write` — true before this change, in both modules.

**The `prompt` profile's discovery affordance** ([MUX-173](requirements/completed/MUX-173-prompt-profile-no-discovery-affordance.md)): the prompt role sits behind a free-text input, so its list — `promptProfileTools()` in `bus/profile.go` — is a security boundary, pinned by `TestPromptProfilePin` (`tools/muxcode/main_test.go`).

| Rule | What it means | Why |
|------|---------------|-----|
| `muxcode help` is admitted | `Bash(muxcode help)` and `Bash(muxcode help *)` | A local model with no memorised CLI surface opens by orienting itself. With no allowed discovery command each attempt is denied (`command not allowed by tool profile`) and spends a tool-loop iteration before any work starts — two such denials on 2026-09-10 |
| Bare `muxcode` is not admitted | No `Bash(muxcode)` pattern | With no argument `muxcode` is the launcher, not a usage printer: it opens the project picker — an fzf popup on the user's tmux client — and launches the session picked |
| Subcommands are admitted as pairs | `Bash(muxcode X)` and `Bash(muxcode X *)`, never `Bash(muxcode X*)` | An unknown first argument also reaches the launcher, as a project path. The prefix form `status*` admitted `muxcode statusboard`, a session launch wherever such a directory exists |

The pin tries every known subcommand bare, with an argument and behind `cd … &&`, requires each admitted name to route to its handler rather than the launcher, and carries negative controls: a `commit*` grant, the old `status*` form and a matcher admitting nothing must each be caught. The plain-only rule above applies here too: `muxcode status && <anything>` is refused as not plain.

## Hot reload

Change the CLI provider and model for any agent at runtime without restarting the session. Preserves inbox, memory, workflow state, and bus identity.

### Usage

```bash
# Reload with current config (re-reads env vars and config file)
muxcode reload build

# Switch CLI provider
muxcode reload build --cli opencode

# Switch model
muxcode reload build --model opencode-go/deepseek-v4-pro

# Switch both
muxcode reload edit --cli opencode --model opencode-go/deepseek-v4-pro

# Compact context before reloading
muxcode reload edit --model claude-opus-5-5 --compact

# Reload all active agents
muxcode reload --all

# Reload multiple specific agents with provider/model override
muxcode reload build test review --cli opencode --model opencode-go/minimax-m3

# Reload all agents currently on Claude, switching them to OpenCode
muxcode reload --all --provider claude --cli opencode --model opencode-go/minimax-m3
```

### Bulk reload

Switch multiple agents to a different provider/model in a single operation — useful for responding to provider outages or migrating workloads.

#### CLI multi-role

Pass multiple role names as positional arguments. All agents are reloaded sequentially (3s gap) with the same `--cli`/`--model` overrides:

```bash
muxcode reload build test review --cli opencode --model opencode-go/minimax-m3
```

Per-agent results are printed as each completes. Failed agents don't abort the batch — all agents are attempted. Exit code is non-zero if any agent failed.

#### `--provider` filter

Combined with `--all`, the `--provider` flag limits the reload to agents currently running on the specified CLI:

```bash
# Only switch Claude agents to OpenCode (OpenCode agents are untouched)
muxcode reload --all --provider claude --cli opencode --model opencode-go/minimax-m3
```

`--provider` requires `--all` and is rejected without it.

#### `--all` with overrides

`--all` now accepts `--cli` and `--model` flags — applies the same override to every active agent:

```bash
muxcode reload --all --cli opencode --model opencode-go/minimax-m3
```

Core code: `bus/reload_batch.go` (`ReloadBatch()`, `ReloadResult`, `ActiveAgentStatuses()`).

### Provider selector modal

An interactive TUI modal for visually picking a provider, model, and target agents. Supports single-agent reload (existing workflow) and multi-agent bulk reload.

- **Keybinding**: `prefix + R` or `prefix + b → Provider` (the quick menu is on `b`; `Provider` is `R` within it)
- **Sections**: Provider (radio), Model (radio + custom input), Agents (checkboxes), Options (compact/persist checkboxes)
- **Navigation**: `j`/`k`/arrows move, `Tab` switches section, `Space` selects, `Enter` confirms, `q`/`Esc` cancels

Mode-cycled windows resolve to the active role (e.g., research on F1, auto on F2).

#### Agents section

The Agents section lists all active agents with their current CLI, abbreviated model, and F-key:

```
[x] Build     claude / sonnet-5-5 F3
[ ] Test      opencode / minimax  F4
[ ] Review    claude / opus-5-5 F6
```

**Safety indicators**: `edit` and `auto` are shown with a `⚠` warning suffix (orchestrator disruption risk). They are selectable individually but excluded from the `a` (select all) shortcut.

| Key | Action |
|-----|--------|
| `a` | Select all agents (excludes edit/auto) |
| `n` | Deselect all agents |
| `p` | Toggle all agents matching the selected provider's CLI |
| `Space` | Toggle individual agent |

The `p` shortcut is the key workflow accelerator for provider outages: select the target provider, select the model, tab to Agents, press `p` to select all agents on the failing provider, then confirm.

#### Progress view

When >1 agent is selected, confirming transitions the modal to a live progress view:

- `✓` — reload succeeded (green)
- `✗` — reload failed (red)
- `⟳` — currently reloading (yellow)
- `○` — pending (dim)

Progress bar shows `N/M` completion count. Pressing `q` closes the modal but does not cancel in-progress reloads.

### Persistent config changes

```bash
# Set CLI for a role (persists to ~/.config/muxcode/config)
muxcode config set build.cli opencode

# Set and reload in one step
muxcode config set build.cli opencode --reload

# View effective config (shows resolution source)
muxcode config get build

# List all roles
muxcode config list
```

### Runtime override resolution

When reloading, configuration is resolved in this order (first non-empty wins):

| Priority | Source | Scope |
|----------|--------|-------|
| 1 | Runtime override (`$MUXCODE_BUS_DIR/config/{role}.env`) | Per-role, session-scoped |
| 2 | `MUXCODE_{ROLE}_CLI` / `MUXCODE_{ROLE}_MODEL` env var | Per-role, shell-scoped |
| 3 | `MUXCODE_AGENT_CLI` env var | Session-wide |
| 4 | Config file (`~/.config/muxcode/config`) | Persistent |
| 5 | `roleDefaultCLI()` / `RoleClaudeModelDefault()` | Built-in default |

Runtime overrides are ephemeral (session-scoped in `/tmp/`). Use `muxcode config set` for persistent changes.

### Mode-cycled agents

Reload operates on individual roles within mode cycles. The active role reloads in the host window pane; the inactive role reloads in its holding window pane. Mode state is preserved.

### What is preserved across reload

| Preserved | Not preserved |
|-----------|---------------|
| Inbox messages | Active conversation context |
| Memory (cross-session) | In-progress tool executions |
| Workflow state | Agent process state |
| Bus identity | |
| Console viewer (pane 0) | |

Use `--compact` to save conversation context to memory before reloading.

Core code: `bus/reload.go`, `bus/reload_batch.go`, `bus/override.go`, `cmd/reload.go`, `cmd/config.go`, `tui/provider_select.go`, `bus/provider_options.go`.

## Agent health monitoring

Daemon-integrated liveness detection for agent processes. The daemon probes agent tmux panes every 30 seconds and applies a 3-strike escalation:

| Strike | Elapsed | Action |
|--------|---------|--------|
| 1 | 30s | Log failure, increment counter |
| 2 | 60s | Send `agent-down` event to edit |
| 3 | 90s | Restart agent, send `agent-restarting` event |

- **Detection heuristic**: captures last 5 lines of agent pane — checks for harness PID, `❯` idle prompt, bare shell prompt (`$`/`%` at end of last line), or startup text
- **Excluded roles**: `edit` (user session), `webhook` (PID-managed), `spawn-*` (own lifecycle)
- **Intentional stop**: `muxcode agent-health --stop <role>` writes a `{role}.stopped` marker, suppressing auto-restart. `--start` removes it.
- **Restart cap**: max 3 per role per session — after cap, alerts only (no more restarts)
- **Recovery detection**: when a previously-down agent passes a probe, sends `agent-recovered` event. After a restart that could not be verified (`agent-restart-failed`), the probe is the pane showing a started agent, not the heuristic above — see [Verified agent restart](architecture.md#verified-agent-restart)
- **System action exclusion**: `agent-down`, `agent-restarting`, `agent-recovered` registered in `isSystemAction()`

### Daemon self-monitoring

The daemon writes a Unix timestamp to `daemon.keepalive` in the bus directory at the top of each poll loop. A companion monitor (`muxcode watch --monitor`) checks the keepalive every 15 seconds — if stale (>30s), it kills and relaunches the daemon.

Core code: `bus/agent_health.go`, `bus/daemon_health.go` (`DaemonKeepalivePath`, `TouchKeepaliveDaemon`). Daemon code: `daemon/daemon.go` (`checkAgentHealth()`, `touchKeepalive()`). Monitor: `cmd/watch.go` (`runDaemonMonitor()`). The names here read `watcher.keepalive`, `bus/watcher_health.go`, `watcher/watcher.go` and `runWatcherMonitor()` until 2026-12-04, from before the daemon was renamed.

## Ollama health monitoring

Daemon-integrated health monitoring detects stuck Ollama instances (process alive but inference hanging) and auto-restarts both Ollama and affected agents.

- **Inference probe**: `CheckOllamaInference()` sends minimal chat completion (`max_tokens:1`) with 10s timeout — distinguishes "process alive but stuck" from "healthy" (unlike `/api/tags` which only checks process liveness)
- **Role discovery**: `LocalLLMRoles()` scans `MUXCODE_*_CLI=local` env vars to find which roles use Ollama
- **Agent failure tracking**: `agentState.consecutiveFailures` counter — after 3 consecutive `ChatComplete` failures, writes sentinel file at `lock/{role}.ollama-fail`; cleared on success
- **Detection timeline**: 30s first probe failure → 60s `ollama-down` alert to edit → 90s restart attempted → ~105s agents relaunched → ~135s recovery confirmed
- **Restart mechanism**: `RestartOllama()` kills via `pkill -f "ollama serve"`, starts detached, polls `/api/tags` for readiness (500ms intervals, 15s timeout)
- **Agent restart**: `RestartLocalAgent()` sends `C-c` via tmux, waits up to 5 s for the pane's foreground process to be its shell, relaunches `muxcode agent launch {role} --reason restart`, then waits up to 20 s for a started agent — either wait failing returns `ErrRestartUnverified` ([Verified agent restart](architecture.md#verified-agent-restart)) — a restart reason never seeds the auto agent's story search ([MUX-141](requirements/completed/MUX-141-auto-agent-restart-relaunches-graph-runs.md))
- **Restart cap**: max 3 automatic restarts per session — after cap, periodic alerts only (manual intervention required)
- **Alert dedup**: `ollama-down`, `ollama-recovered`, `ollama-restarting` events deduped via `lastAlertKey` with 600s cooldown
- **System action exclusion**: registered in `isSystemAction()` to prevent false loop detection
- **Re-init cleanup**: `ollama-health.json` and `lock/*.ollama-fail` sentinels purged on session restart

Core code: `bus/health.go`, `bus/health_test.go`. Daemon code: `watcher/watcher.go` (`checkOllama()`).

## Local LLM harness

Standalone binary (`muxcode-llm-harness`) that replaces `muxcode agent run` for local LLM roles. Solves the inbox-loop problem where small LLMs repeatedly call `muxcode inbox` instead of executing tasks.

| Feature | Description |
|---------|-------------|
| Tool call filtering | Blocks inbox commands, self-sends, and repetitive commands before they reach the executor |
| Structured task format | Inbox messages pre-consumed and formatted as structured markdown tasks |
| Corrective feedback | Blocked tool calls receive explanatory messages |
| Loop prevention | Command hash tracking, blocks same command after 3 repetitions |
| Role examples | `RoleExamples()` provides concrete tool call examples per role |
| Circuit breaker | Cross-batch failure tracking with cooldown — prevents runaway Ollama calls |
| Single-shot auto-complete | Build and test roles auto-complete after one successful tool execution — prevents small models from looping |
| Harness agent definitions | Simplified prompts in `agents/harness/` tailored for local LLMs |
| TUI activity log | Dracula-themed display showing Ollama calls, tool executions with output previews, and status bar |
| Chat history truncation | Tool outputs truncated to 2KB in persistent chat history to prevent context exhaustion |
| PII scrubbing | Automatic redaction of PII/secrets in tool output for sensitive roles — harness conversation and history rows only; coverage differs by road, see [PII scrubbing](#pii-scrubbing) |

CLI: `muxcode-llm-harness run <role> [--model MODEL] [--url URL] [--max-turns N] [--tui]`

Separate Go module at `tools/muxcode-llm-harness/` — stdlib only, no external deps. The launcher (`RunAgentLaunch()`) prefers the harness binary when available, falls back to `muxcode agent run`.

Summary: a three-layer circuit breaker (turn filter, `MaxAllBlockedTurns=2`, `MaxConsecutiveFailures=3` → 30s cooldown; 5-minute batch timeout, see [Circuit breaker](#circuit-breaker)); build and test are single-shot roles; definitions resolve `agents/harness/` > `~/.config/muxcode/agents/harness/` > `.claude/agents/` > `~/.config/muxcode/agents/` (see [Harness agent definitions](#harness-agent-definitions)). The tool-profile allowlist on both local roads (the harness and `muxcode agent`) admits **plain commands only** (MUX-197): `isBashAllowed` refuses any line `plainRest` rejects — a `;`, `|`, `&`, backtick, `$`, `<`, `>` or newline, only a leading `cd <dir> &&` excepted — before the glob, whose `*` would otherwise span them; the harness carries its own copy, held to `bus/testdata/plain-commands.txt` (see [Plain commands only](#tool-profiles)). A refusal names the plain form, and a `graph create --json` spells `$` as `$`, so a local agent's instructions must be plain lines.

### Circuit breaker

The harness has three layers of stuck-loop protection:

| Layer | Scope | Mechanism |
|-------|-------|-----------|
| Within-turn | Single tool call | Filter blocks inbox checks, self-sends, repeated commands (3x limit) |
| Within-batch | Single message batch | `MaxAllBlockedTurns` (2) — breaks out early if all tool calls are blocked for 2 consecutive turns |
| Cross-batch | Across message batches | `MaxConsecutiveFailures` (3) — after 3 failed batches, enters 30s cooldown before resuming |

Each batch runs under a 5-minute `context.WithTimeout`. A batch is considered failed if it produces `(no response generated)`, `(all tool calls blocked)`, times out, or encounters an Ollama error.

### PII scrubbing

Tool output from `api`, `runner`/`run`, and `watch` roles is automatically scrubbed before entering the Ollama conversation. Patterns redacted:

- Email addresses, SSN, credit card numbers (prefix-anchored: Visa, MC, Amex, Discover), phone numbers (separator-required)
- AWS access/secret keys, JWT tokens, generic API keys/tokens/passwords, dates of birth

Redacted values are replaced with bracketed placeholders (e.g. `[EMAIL_REDACTED]`, `[SECRET_REDACTED]`). Scrubbing is logged to stderr with redaction count per tool call. When anything is redacted, a self-documenting banner (`PIIScrubNotice`) is also prepended to the output via `ScrubPIIWithNotice()` so the agent doesn't treat masked placeholders as real data or compute lengths/counts over them.

Since [MUX-203](requirements/completed/MUX-203-sensitive-role-conversation-is-never-scrubbed.md) (`bus/conversation_scrub.go`) a Claude, Codex (hook road) or OpenCode agent in those roles also has its own tool output redacted **before its model reads it** — see *Coverage by road*. The api, runner and watch definitions still ask for `| muxcode pii-scrub`: it is the only cover where no road reaches (a Claude command that exits non-zero, scrape-road Codex), and for environment dumps it is **enforced by the guard on Claude and hook-road Codex** (`CheckPIIPipeGuard` runs wherever the `PreToolUse` guard does, and nowhere else); on OpenCode and scrape-road Codex nothing refuses an environment dump, so there the pipe is advice alone.

#### Coverage by road

What is scrubbed depends on where the text is going ([MUX-179](requirements/completed/MUX-179-pii-scrub-role-gate-has-no-call-site-on-the-bus-road.md)):

| Road | Scrubbed | Roles | Code |
|------|----------|-------|------|
| Local LLM harness — tool output entering the model's conversation | PII and credentials | `api`, `run`, `runner`, `watch` | `harness/loop.go` → `Executor.ScrubPII` |
| `<role>-history.jsonl` — all four writers: PostToolUse hook capture, synthesized reply rows (`NewBusResponseEntry`), `muxcode log` self-reports, `muxcode agent`'s `logBashToHistory` | credentials | **every** role | `ScrubForRole` → `ScrubSecrets` (`bus/scrub.go`) |
| same | PII as well | `api`, `run`, `runner`, `watch` | `ScrubForRole` → `ScrubPII` |
| Claude agent's own conversation — a Bash result that exits 0 | PII and credentials, `PIIScrubNotice` heading stdout | `api`, `run`, `runner`, `watch` (a spawn worker by its base role) | `--settings ClaudeScrubSettings` at launch registers a **synchronous** `muxcode hook scrub` (PostToolUse) → `ClaudeScrubAnswer` → `updatedToolOutput`, the tool's own response with stdout/stderr redacted and every other field kept |
| Claude — a Bash result that exits non-zero | **nothing** — it fires `PostToolUseFailure`, which cannot replace a result (claude 2.1.293) | — | the guard below is the only cover |
| Codex hook-road agent's own conversation — both outcomes | PII and credentials | same | `muxcode hook guard` answers PreToolUse with `CodexScrubWrapAnswer` (`permissionDecision: allow` + `updatedInput`): `WrapForScrub` pipes stdout+stderr through `muxcode pii-scrub --role <base role>`; the command's exit code is kept (no pipefail), a failed scrubber withholds the output and exits 125, and `ParseToolEvent` unwraps the command for history, chains and `command_match` |
| OpenCode agent's own conversation — bash, both outcomes | PII and credentials | same | `.opencode/plugin/muxcode-scrub.ts`, written by `WriteAgentConfig` on every launch: `tool.execute.after` → `muxcode pii-scrub --role $AGENT_ROLE` (`ConversationScrub`); fails closed — a scrub that cannot run withholds the result. Inert without both `BUS_SESSION` and `AGENT_ROLE`, so it loads harmlessly in a user's own OpenCode. A sensitive role whose config cannot be written is **refused at launch** (`writeLaunchAgentConfig`: lifecycle `launch-refused`, `agent-scrub-unavailable` event to edit) rather than launched reading raw output; other roles get a warning |
| `muxcode agent`'s model copy — every tool result: output, errors, write/edit reports | credentials; PII as well for the four roles | every role | `ToolExecutor.Execute` → `ScrubForRoleWithNotice`, before the `MaxOutputLen` cut, the status line appended after it |
| Codex scrape road (`MUXCODE_CODEX_HOOKS=0`, codex < 0.153, `[features] hooks=false`) | **nothing** — no hook runs, not even the guard | — | — |
| Guard floor (Claude and the Codex hook road) | refuses rather than redacts: a bare `env`, `printenv`, `ps eww`/`e`/`-E` or `cat` of a muxcode config is denied unless it pipes **straight** into a **bare** `muxcode pii-scrub` — a scrubber given any argument (`--role build`) is no scrub, since the role decides whether anything is redacted; `printenv NAME` is denied even piped (bare values carry no label) — remedy `printenv \| muxcode pii-scrub \| grep -E '^(NAME)='` | `api`, `run`, `runner`, `watch` | `CheckPIIPipeGuard` (`bus/pii_guard.go`), chained in `GuardDecisionFor` |
| A history row's `Command`/`Description`; bus message payloads (`inbox/`, `log.jsonl`) | nothing | — | — |

Every road scrubs a result **whole**, never line by line — the label rules allow whitespace, newlines included, around their `=`/`:`, so a line-by-line scrub let `password:\n  value` through (Phase 3 review).

**Not covered** (Decision 1's on-disk record, verified in MUX-203 Phase 1): a Claude Bash call that exits non-zero; non-Bash tool results (Claude `Read`, OpenCode `read`); scrape-road Codex; the guard floor on OpenCode and scrape-road Codex — `CheckPIIPipeGuard` is a `PreToolUse` rule, and no `PreToolUse` runs there, so nothing refuses an environment dump; provider on-disk records — `opencode.db`'s WAL keeps the streamed original, a Claude transcript keeps the raw text after a non-zero exit, and Claude's telemetry captures the original before any hook (documented, not probed); a Codex command killed at its timeout shows nothing, because the scrubber sees the whole output only when the command ends.

- **Why credentials everywhere but PII by role.** The leak that motivated the split (2026-09-11, MUX-156's third occurrence) was a credential — `MUXCODE_OPENCODE_API_KEY` from a `plan` `ps eww` — on a role outside the list. Credential patterns — a JWT, an AWS access or secret key, an `Authorization:` header with a `Bearer`/`Basic`/`Token` scheme — or `Digest`, whose whole field list is redacted to the end of the line (`piiAuthHeaderRe`, run first so a JWT inside it is one redaction), a value after `=`/`:` — a quoted JSON key such as `"password":` included — whose label contains `api_key`, `api_secret`, `auth_token`, `token`, `secret`, `password`, `passwd` or `authorization` (`piiGenericSecretRe`, 8+ character value), or a bare `key=` whose value is **secret-shaped** (`piiBareKeyRe` + `secretShaped`: 16+ characters mixing letters and digits, no `.` or `:`, not a path — so `key=timestamp`, `partition_key=…`, `key=/etc/a.pem` and an SSH `key: SHA256:…` fingerprint stay readable) — match with high precision; PII patterns match ordinary output agents reason over (a commit's author email, an SSN-shaped id), so they stay on the roles that handle external data. Rules run in order and a later rule skips a value only when it is **exactly** an earlier rule's placeholder, so nothing is counted twice while `password=[EMAIL_REDACTED]!secret987` is still redacted. Mirrored in the harness (`harness/scrub.go`). Recorded at the boundary in `ScrubForRole`'s doc comment.
- **Order.** Each writer scrubs before it truncates. Hook capture scrubs the whole ANSI-stripped response **before** its line tail and length clip (both keep the end, where a command prints its verdict — `clipOutput`, MUX-215) — either limit can split a secret from its label (`password=` on a dropped line, its value on a kept one) or cut a key into an unmatchable prefix. `muxcode agent`'s `logBashToHistory` scrubs before its length cap (`MUXCODE_HISTORY_MAX_OUTPUT`, 8000). Synthesized reply rows and `muxcode log` self-reports are stored whole. **Every writer strips ANSI escapes before matching** — `ScrubForRole` does it itself, since a colour code between a label and its `=` defeats every label=value pattern (`TestScrubForRole_ColoredLabelRedacted`). One `PIIScrubNotice` banner, counting every redaction, opens the stored output; a synthesized row's or self-report's summary stays its scrubbed first line, without the banner.
- **How `plan`'s key reached `plan-history.jsonl`.** The hook keeps no row for an unclassified command (`ps eww`) outside run/runner/watch, so the agent's *reply* — synthesized into a history row — is the road; that row is now scrubbed.
- **Safe idiom for diagnosis** (from MUX-156): read another process's role with `ps eww -p <pid> | muxcode pii-scrub | tr ' ' '\n' | grep -E '^(AGENT_ROLE|BUS_SESSION)='` — scrub first, narrow after, never before. Two separate facts govern the bare form: whether it is **denied** before it runs, and whether its **output is redacted** after. On `api`/`run`/`runner`/`watch` it is denied by the guard **on Claude and hook-road Codex only**; on **OpenCode** nothing refuses it, but the plugin scrubs the sensitive role's Bash output before the model reads it (labelled secrets redacted; a bare `printenv NAME` value carries no label and is not); on **scrape-road Codex** it reaches the conversation unscrubbed, as it does on a Claude, Codex or OpenCode role outside the sensitive four. The OpenCode WAL keeps the original either way.

Pinned by `TestProcessBashHook_ScrubsExactlyTheSensitiveRoles`, `TestProcessBashHook_ScrubsCredentialsForEveryRole`, `TestProcessBashHook_SensitiveRoleRedactsSecretAcrossTail`, `TestNewBusResponseEntry_PlanDiagnosticKeyRedacted`, `TestScrubSecrets_CredentialsOnly`, `TestRunLogScrubsCredentials` and `TestLogBashToHistory_ScrubsCredentials` (MUX-179); and, for the conversation roads (MUX-203), `TestCheckPIIPipeGuard_*` (DeniesBareLeakyCommands, RemedyPassesGuard, AllowsScrubbedPipe, OrdinaryCommandsAllowed, NonSensitiveRoleUntouched, SpawnWorkerUsesBaseRole), `TestGuardDecisionFor_PIIPipeGuardWired`, `TestProcessMessages_ModelCopyScrubbed`, `TestExecuteRead_ScrubsBeforeTruncation`, `TestExecute_ErrorsAndWriteReportsRedacted`, `TestClaudeScrubAnswer_*`, `TestClaudeScrubSettings_SynchronousScrubHook`, `TestClaudeBuildExecArgs_ScrubSettingsForSensitiveRoles`, `TestCodexScrubWrap_*` (bash and zsh), `TestParseToolEvent_UnwrapsScrubWrap`, `TestCodexScrubWrapAnswer`, `TestConversationScrub`, `TestOpenCodeScrubPlugin_*` (run under node) and `TestWriteAgentConfig_WritesOpenCodeScrubPlugin`.

### Single-shot auto-complete

Build and test roles are designated as "single-shot" via `isSingleShotRole()`. After one successful tool execution, the harness breaks out of the tool-calling loop and forces a text-only Ollama call to generate the response summary. This prevents small models from endlessly re-running the same command — a failure observed with gemma4 and qwen2.5-coder. It matters more since the default moved to `qwen3:4b`: the guard was written against 7B-class models, and the default is now smaller than what prompted it.

Flow: tool executes → single-shot detected → loop breaks → summary call (no tools) → response sent.

### Startup contract

A local-model role is given a startup message with a stated end
([MUX-110](requirements/completed/MUX-110-harness-startup-tool-loop-exhaustion.md)). `PreLaunchSetup`
(`bus/launch.go`) seeds it by provider:

| Role's provider | Startup `request:startup` payload | Constant (`bus/launch_reason.go`) |
|-----------------|-----------------------------------|-----------------------------------|
| `LocalProvider` — the LLM harness or `muxcode agent` | "Session started — run `muxcode memory context` once, then reply with one sentence summarizing what it shows. That reply finishes this task: run nothing else." | `localStartupRestorePayload` |
| Every other provider (Claude, Codex, OpenCode) | "Session started — review last saved context from memory to restore session state." | `startupRestorePayload` |

- **Why.** The open-ended text has no completion predicate. A large model infers the stopping
  point; a small one treated it as a task with no end and spent its whole turn budget on it without
  answering (2026-08-26, build and test on `qwen3:4b`). The closed form names one command, one
  deliverable and the point at which the task is done.
- **What is unchanged.** Both texts open with "Session started —", the words the agent definitions
  key on. The auto agent's user-initiated Jira task still replaces either.
- **What is proven.** That the launch seeds the closed-form text for a local role and the
  unchanged text for a Claude role (`TestPreLaunchSetup_LocalRoleGetsClosedFormStartup`). **Not
  proven:** that a small model stops on it — no model run has checked the wording;
  [MUX-249](requirements/backlog/MUX-249-verify-closed-form-startup-bounded-against-live-local-model.md)
  carries that.
- **Do not raise `MaxTurns` as a fix.** A bigger budget for a task with no stopping condition buys
  a longer loop, not a completion.

### Tool-loop exhaustion

A batch that reaches its send with no response is **terminal and visible**:

| What happens | Detail |
|--------------|--------|
| Each request in the batch is answered | With `(no response generated — tool loop exhausted)`, as that request's own reply under its own id — so the request is responded and nothing re-drives it |
| One lifecycle row is written | `harness-tool-loop-exhausted`, level `warn`, source `harness`: `<role>: request <ids> answered with the exhaustion text after <used> of its <budget> turns` (`no request` for a batch holding none) |
| The batch counts as failed | For the [circuit breaker](#circuit-breaker)'s cross-batch count — every batch that falls back to the exhaustion text, including one whose model answered empty text, which before MUX-110 counted as a success and reset the breaker |

Read it with `muxcode lifecycle show --event harness-tool-loop-exhausted`. Before MUX-110 the
condition was visible only in the harness pane.

- The row is written whenever the response is empty at the send, not only when the budget is
  spent — a model answering empty text, or a single-shot summary call that fails, sends the same
  exhaustion text. That is why it names the turns used rather than claiming the budget ran out.
- A batch that spends every turn and then answers the tool-less summary call is an answered batch
  and writes no row.
- Harness only: `muxcode agent` does not write this row. Code: `logExhaustion` (`harness/loop.go`),
  `BusClient.LogLifecycle` (`harness/bus.go`, through `muxcode lifecycle log`); pinned by
  `TestProcessBatch_ExhaustionIsTerminalAndLogged`.

### False-success guard

A small model will sometimes report success for a command that was **refused**. Two captured live on 2026-08-27, minutes apart, from `qwen3:4b` on the prompt role:

```
BLOCKED: Error: command not allowed by tool profile: make build
         — model summary: succeeded: Requirements PR created for review

BLOCKED: Error: command not allowed by tool profile: muxcli status
         — model summary: succeeded: Requirements doc moved to completed
           directory and Jira story transitioned to Done
```

The second claims a spec move and a Jira transition to Done. Neither happened; the second command was a hallucinated binary. **The tool profile held perfectly — what failed was the reporting layer.** A guard on what an agent may *do* does not constrain what it *claims*, and the two need separate defences.

`processBatch` therefore captures a denial line from every tool result (`firstDenialLine` — matches `not allowed`, `blocked`, `denied`, `refused`, or a leading `error`), and `enforceDenialPrefix` rewrites the final response when one is present:

| Condition | Result |
|-----------|--------|
| No denial in tool output | Response passes through untouched |
| Denial present, response already starts `BLOCKED:` | Untouched — the model reported honestly |
| Denial present, anything else | Force-prefixed `BLOCKED: <denial> — model summary: <original>` |

The rule is deliberately a **prefix check, not a keyword search**. An earlier version asked whether the response "admitted failure" by looking for words like `error` or `failed` — which a negation defeats: *"completed with no errors"* contains `error`, so the guard would stand down exactly when it was needed. Pinned by a test using that phrasing.

The agent definition also instructs the model to lead with `BLOCKED:`. That instruction shapes phrasing; the harness check provides the guarantee. This is the same division as the prompt role's approve guard (`checkApproveGuard`, which refuses a gate approval unless the user's own text names the gate) — an instruction is not enforcement, and here the measurement proved it.

### Harness agent definitions

The `agents/harness/` directory contains simplified agent definitions for local LLMs. These are shorter and more directive than the standard definitions — they avoid bus messaging instructions, multi-step discovery sequences, and other patterns that confuse smaller models.

Resolution order for `ReadAgentDefinition()`:

1. `agents/harness/<name>.md` — project-local harness-specific (highest priority)
2. `~/.config/muxcode/agents/harness/<name>.md` — user harness-specific
3. `.claude/agents/<name>.md` — project-local standard
4. `~/.config/muxcode/agents/<name>.md` — user standard

Shipped harness definitions: `code-builder.md`, `test-runner.md`, `code-reviewer.md`, `planner.md`.

### Harness TUI

The `--tui` flag enables a Dracula-themed terminal UI (used by default when launched from muxcode). Features:

- **Activity log** — live event stream showing Ollama calls, tool executions with timing, and output previews (last meaningful line of command output, tabs replaced with spaces)
- **Status bar** — bottom line with status/uptime (left) and role/model/provider (right)
- **Action labels** — turns labeled by action name (e.g. "Build 1/10", "Test 1/10") instead of generic "Turn"
- **Alternate screen buffer** — clean rendering without scrollback pollution
- **Tool output preview** — `╰` connector showing the last line of tool output (skips exit codes and truncation markers)

### Chat history management

Tool outputs in the current conversation turn use full output (up to `MaxOutputLen` = 30KB). When stored in persistent chat history for subsequent turns, outputs are truncated to `maxChatToolOutput` (2KB) to prevent context window exhaustion with small models.

Core code: `harness/` package — `config.go`, `ollama.go`, `bus.go`, `tools.go`, `executor.go`, `filter.go`, `prompt.go`, `loop.go`, `events.go`, `tui.go`, `message.go`, `scrub.go`.
