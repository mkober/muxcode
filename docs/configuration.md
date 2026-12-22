# Configuration

## Config File

Muxcode uses shell-sourceable config files, **layered** (`GetShellConfig`, `bus/config_file.go`):

1. `$MUXCODE_CONFIG` — explicit path. When it names an existing file, that file is read **alone**: neither of the files below is consulted
2. Otherwise `~/.config/muxcode/config` — user global config — is the **base**
3. and `./.muxcode/config` — project-local config — **overrides it key by key**: a key the project file sets replaces the global value; every key it leaves unset keeps the global one
4. Built-in defaults fill whatever neither file sets

Before 2026-11-02 only the first file found was read, so a project config hid the global one entirely — every role's `_CLI`/`_MODEL` and the Atlassian credentials with it. The layering is the user's decision under [MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md) (`TestGetShellConfig_LayersProjectOverHome`; `TestGetShellConfig_MuxcodeConfigReadAlone` is the negative control). A value is replaced whole, not merged — to extend rather than replace, use the `${VAR:-default}` pattern in the project file.

The config file is a plain bash script that sets environment variables:

```bash
# ~/.config/muxcode/config
MUXCODE_PROJECTS_DIR="$HOME/Projects,$HOME/Work"
MUXCODE_EDITOR="nvim"
MUXCODE_SHELL_INIT="source ~/.venv/bin/activate"
```

## Environment Variables

### Session Settings

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_PROJECTS_DIR` | `$HOME` | Directories the new-session picker scans for git projects (comma-separated; entries are trimmed, a missing one is skipped). Unset, the picker walks all of `$HOME`, which makes it slow to open — `install.sh` asks for it in its [Projects directory step](#projects-directory-setup-in-installsh). Write absolute paths or `$HOME/...`: the launcher expands no `~` |
| `MUXCODE_SCAN_DEPTH` | `3` | Max depth below each base for project discovery (`ScanProjects`, `bus/launcher.go`). Hidden directories below a base (`~/.tmux/plugins`, `~/.cache`, …) are not descended — the repos in them are tool checkouts, not projects, and they flooded the picker. A base that is itself hidden is still scanned |
| `MUXCODE_EDITOR` | `nvim` | Editor command for the edit window |
| `MUXCODE_NVIM_APPNAME` | `muxcode/nvim` | Neovim `NVIM_APPNAME` — isolates muxcode's nvim config from your personal `~/.config/nvim/` |
| `MUXCODE_AGENT_CLI` | (unset → per-role default) | Session-wide AI CLI provider (`claude`, `opencode`, `codex`, or `local`). Unset, each role takes its built-in default — Codex for build, test, watch, review, analyze, research, Claude for the rest. **Setting it overrides those defaults for every role**. See [Multi-CLI providers](#multi-cli-providers) |
| `MUXCODE_{ROLE}_CLI` | (unset) | Per-role AI CLI override (e.g. `MUXCODE_BUILD_CLI=opencode`). See [Multi-CLI providers](#multi-cli-providers) |
| `MUXCODE_SHELL_INIT` | (empty) | Command to run in each new tmux pane (e.g. activate a virtualenv) |
| `MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE` | (unset) | Set to `1` to skip the attach-time daemon freshness check. By default `muxcode <dir>` attaching to an **already-running** session rolls that session's daemon onto the installed binary first — the equivalent of `muxcode upgrade-daemons --session <name>`, so it is version-aware (a daemon already on this build is left alone) and never touches another session. Read by the launcher after the project's `.muxcode/config` is loaded, so it can be set per project. See [Attach-time daemon freshness check](architecture.md#attach-time-daemon-freshness-check) |

#### Projects directory setup in `install.sh`

`install.sh` asks where your projects live in its "Projects directory" step (step 10 of 11, after "Issue tracker" and before "Verify"). The step first reports the current state:

| State | What is shown |
|-------|---------------|
| `MUXCODE_PROJECTS_DIR` exported in your shell | The value, marked `(exported in your shell)` |
| Set in `~/.config/muxcode/config` only | The value |
| Neither | `not set — the new-session picker scans all of ~, slowly` |

Then, interactively:

- Asks `Where do your projects live?` for a comma-separated list. The default is the first of: the exported value, the config file's value, the first of `~/Repos`, `~/repos`, `~/Projects`, `~/projects`, `~/Code`, `~/code`, `~/src`, `~/dev`, `~/workspace` that exists, else `$HOME`.
- Normalizes the answer: each entry is trimmed, empty entries are dropped, a leading `~` becomes `$HOME`, a relative entry is resolved against `$HOME` the same way (`Repos` is saved as `$HOME/Repos`, not against the directory the installer ran from), and a trailing `/` is dropped. The stored value is always an absolute path — it may not hold a `$`, and the launcher expands no `~`.
- For any entry that is not a directory it asks `Not a directory: <entries> — save anyway?`, defaulting to no.
- Writes `MUXCODE_PROJECTS_DIR` to `~/.config/muxcode/config`. Nothing is saved when the answer is empty or holds a quote, backslash, `$` or backtick; an answer equal to the config file's value reports `Projects directory unchanged`.
- Saving `$HOME` itself adds a note that a narrower directory opens the picker faster.
- An exported `MUXCODE_PROJECTS_DIR` still overrides the config file; the installer says so after saving.

**Unattended runs** (`-y/--yes`, or stdin not a terminal) only report the state. When nothing is set the step names the remedy: re-run `./install.sh`, or add `MUXCODE_PROJECTS_DIR="$HOME/<dir>"` to `~/.config/muxcode/config`.

### Window Layout

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_WINDOWS` | `plan edit build test serve review deploy run watch commit` | Space-separated list of windows to create |
| `MUXCODE_ROLE_MAP` | (empty) | Space-separated `window=role` mappings for windows whose role differs from name. Not needed for built-in roles — `commit`, `serve`, `analyze`, and `run` are now canonical names matching their window names. Only needed for custom roles (e.g. `docs=documentor`). |
| `MUXCODE_SPLIT_LEFT` | `plan edit build test serve review deploy run commit watch` | Space-separated windows that have a left pane (tool) + right pane (agent) |

**Auto-refit on resize**: `config/tmux.conf` registers a `client-resized` hook (tmux 3.0+) that runs `muxcode resize` to re-fit every window in **every session** — including detached subsessions — to the attached client whenever the terminal changes size (monitor resolution change, tile, or reattach). Attached sessions are refit with `resize-window -A`; detached sessions (where `-A` is a no-op) get the fit size read from an attached window and pushed explicitly. This prevents any session from being clipped at its old geometry without needing a restart. See [Architecture → Window Resize Flow](architecture.md#window-resize-flow) for the two-pass `muxcode resize` design and the cross-session reasons it replaced the old single-session xargs one-liner.

### Control pane

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_CONTROL_PANE_DISABLE` | (unset) | `1` turns the control pane off wholesale — no pane on any window, and the daemon never sweeps |
| `MUXCODE_CONTROL_PANE_EXCLUDE` | (empty) | Comma-separated window names that opt out; their siblings still get a pane |
| `MUXCODE_CONTROL_PANE_HEIGHT` | `18` | Pane height in rows, re-applied after every window refit |
| `MUXCODE_CONTROL_PANE_SURFACE` | `runs` | Starting surface: `runs`, `gates`, `prompt`, or `launcher`/`templates`. An unknown name degrades to the graph run list rather than an empty pane |
| `MUXCODE_CONTROL_PANE_CHECK_SECS` | `60` | Daemon supervision sweep interval in seconds. Exists mainly so hermetic tests can compress supervisor time |

The pane is created **last** on each window so panes 0 and 1 keep their indices — `AgentPane()` is a hardcoded `"1"` and every delivery path resolves through it. The daemon converges each window to exactly one pane (respawning a killed one, killing duplicates, leaving a user's own pane-2 split alone) and **skips its first sweep** so it cannot double-create against a launch still in progress. Panes are recycled onto a freshly installed binary only when they predate the running daemon, decided from the launcher's `control-panes-ready` marker. See [Architecture → Control pane](architecture.md#control-pane).

### Hook Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_BUILD_PATTERNS` | `./build.sh\|pnpm*build\|go*build\|make\|cargo*build\|cdk*synth\|tsc\|swift build\|./build-*.sh` | Pipe-separated patterns for build command detection. `xcodebuild` is not a pattern: it is classified by its action word (`build`/`archive` → build, `test` → test, `-list` and other modes → nothing) — see [Hooks → hook bash](hooks.md#hook-bash-bash-hook). A bare `scripts/build-ios.sh` matches `./build-*.sh` by basename ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)) |
| `MUXCODE_BUILD_PRECHECK_PATTERNS` | `xcodegen generate` | Pipe-separated patterns for **build prechecks** — build-stage steps whose success is not the build's verdict. A failing one is the build failing (build-history row, failure path); a passing one moves the workflow to `building`, writes no row and fires nothing, because `xcodegen generate` only writes the `.xcodeproj` that `xcodebuild` then compiles — the `go vet` rule one stage up (MUX-207) |
| `MUXCODE_TEST_PATTERNS` | `./test.sh\|jest\|pnpm*test\|pytest\|go*test\|cargo*test\|vitest\|make test\|npm test\|npm run test\|yarn test\|yarn run test\|swift test` | Pipe-separated patterns for test command detection — the suite, whose exit code is the test stage's verdict. Consulted before the precheck patterns, so a command listed here is a full test run even if it also matches a precheck. `make test` and the npm/yarn forms are listed because a test agent chooses its own command (`agents/test-runner.md` names them): on 2026-10-05 a Codex test agent ran `make test` green, no verdict was recorded, and the graph's test node held for an approval it never needed. The npm/yarn forms are spelled out, not globbed — `npm*test` would also classify `npm install @testing-library/react` as a suite run |
| `MUXCODE_TEST_PRECHECK_PATTERNS` | `go*vet` | Pipe-separated patterns for **test prechecks** — test-stage gates run before the suite. A failing precheck is the stage failing: a test-history row and the test chain's failure path, like any failed suite. A passing one proves nothing about a suite that has not run, so it moves the workflow to `testing` but writes no row and fires no chain (`bus.ChainEvent` answers nothing) — test→review waits for the suite's own row. Added 2026-09-09 after a lone passing `go vet` fired review before the suite ran; see [Hooks → hook bash](hooks.md#hook-bash-bash-hook) |
| `MUXCODE_DEPLOY_PATTERNS` | `cdk*diff\|cdk*deploy\|cdk*destroy\|...` | Pipe-separated patterns for deploy command detection (all deploy commands, logged to history) |
| `MUXCODE_DEPLOY_APPLY_PATTERNS` | `cdk*deploy\|cdk*destroy\|terraform*apply\|...` | Pipe-separated patterns for deploy-apply commands (mutation-only, triggers verify chain) |
| `MUXCODE_ROUTE_RULES` | `test\|spec=test cdk\|stack\|construct\|terraform\|pulumi=deploy .ts\|.js\|.py\|.go\|.rs=build` | Space-separated `pattern=target` rules for file-change routing |
| `MUXCODE_PREVIEW_SKIP` | `/.claude/settings.json /.claude/CLAUDE.md /.muxcode/` | Space-separated substrings — skip diff preview for matching files |

### Agent Bus

| Variable | Default | Description |
|----------|---------|-------------|
| `BUS_SESSION` | (auto-detected) | Session name for the bus directory |
| `MUXCODE_BUS_DIR` | (exported by muxcode) | The session's resolved bus directory (`bus.BusDirEnv`). **Set by muxcode, not by you**: exported by `LaunchSession` (process env and `tmux set-environment`), the control pane, the daemon on start (process env **and** the tmux session env, so `upgrade-daemons` re-exports it into a session launched before the install) and every `muxcode agent launch` (always overwritten, so a pane shell older than the install gets the right value on the agent's next relaunch). Scripts and agent definitions read it, falling back to `muxcode bus-dir` — `${MUXCODE_BUS_DIR:-$(muxcode bus-dir)}` — and never compute the path. See [Bus directory](#bus-directory-per-session) |
| `MUXCODE_BUS_BASE` | (unset) | Absolute directory that holds the `muxcode-bus-{session}` directories, overriding the default base `$XDG_STATE_HOME/muxcode/bus`. A non-absolute value is ignored. Spawn worktrees then sit beside the bus as `muxcode-spawn-{session}`. No legacy `/tmp` migration runs on an overridden base |
| `XDG_STATE_HOME` | `~/.local/state` | When absolute, muxcode's state directory is `$XDG_STATE_HOME/muxcode` (`bus.StateDir`): the bus under `bus/`, spawn worktrees under `spawn/`. A home that cannot be resolved panics — there is no `/tmp` fallback. **Panes muxcode creates always receive an absolute value, never an empty one** (MUX-237): the launcher's own when absolute, else `$HOME/.local/state` — see [What panes receive](#what-panes-receive) |
| `AGENT_ROLE` | (auto-detected) | Current agent's role name |
| `BUS_MEMORY_DIR` | (exported at launch — `<main checkout root>/.muxcode/memory`) | Absolute directory holding project memory (`bus.ProjectMemoryDir`, MUX-223). Resolution, in order: (1) an **absolute** `BUS_MEMORY_DIR` — `LaunchSession` exports one into the session, as it does `MUXCODE_BUS_DIR` (`LaunchMemoryDir`: a value already set, else the main checkout's root around the project directory, else the project directory itself for a project outside git; a value inherited inside another muxcode pane is that session's and is ignored); (2) else `.muxcode/memory` at the **main checkout's** root, the parent of `git rev-parse --git-common-dir`, so a spawn worker in a worktree shares its session's memory; (3) else an error — `memory write` and `session compact` fail naming `BUS_MEMORY_DIR`, and reads return global memory only. A **relative** value is refused, at launch too: resolved per caller it would split memory again. Never relative to the working directory — before MUX-223 the default was the relative `.muxcode/memory`, so a command run from a subdirectory wrote a second memory tree there that restore never read. Under `MUXCODE_CODEX_SANDBOX=workspace-write` the directory is a writable root (`muxcodeStateRoots`) — it alone, never the checkout around it |
| `BUS_GLOBAL_MEMORY_DIR` | (unset — `~/.config/muxcode/memory`) | Absolute directory replacing the global memory location (`bus.GlobalMemoryDir`). A relative value is ignored, never resolved against the working directory. It exists so each package `TestMain` can pin it — before MUX-224 every `go test` run created or read the developer's real global memory — and production normally leaves it unset. The Codex sandbox writable root (`muxcodeStateRoots`) follows `GlobalMemoryDir()`, so it grants the directory memory actually lives in: the real one when unset |
| `MUXCODE_ROLES` | (empty) | Comma-separated extra roles to add to the known roles list |
| `MUXCODE_SPLIT_LEFT` | `plan edit build test serve review deploy run commit watch` | See Window Layout above — also read by the bus binary for pane targeting |
| `MUXCODE_DEDUP_WINDOW` | `30` | Dedup window in seconds for duplicate message suppression (set to 0 to disable) |
| `MUXCODE_INBOX_POLL_TIMEOUT` | `600` | Timeout in seconds for `send --wait` polling |
| `MUXCODE_LIFECYCLE_LOG_MAX` | `1000` | Max entries per lifecycle log before rotation |
| `MUXCODE_WAIT_DEGRADE_SECS` | `90` | Cap (seconds) before `send --wait` auto-degrades into a tracked task and returns, unblocking the sender. Set to `0` to disable (full blocking up to `MUXCODE_INBOX_POLL_TIMEOUT`). The degrade is not a failure — the send continues as a tracked task and the answer arrives by the daemon's wake; never scrape a pane for the answer |
| `MUXCODE_RELAY_SUPPRESS_THRESHOLD` | `4` | Identical `(from,to,action)` request relays from a non-edit sender within the window past this count are suppressed (relay-loop guard). Set to `0` to disable |
| `MUXCODE_RELAY_SUPPRESS_WINDOW` | `300` | Window in seconds for relay-loop suppression counting |
| `MUXCODE_RESPONSE_SUPPRESS_WINDOW` | `300` | Window in seconds for the response brake (MUX-175): a `response` whose text matches the last one delivered on the same `(from, to, action)` within it is refused `NOT SENT`. `0` turns the brake off; an unparsable or negative value reads as the default. Read from the sending process's environment on every send. See [`muxcode send`](agent-bus.md#muxcode-send) |
| `MUXCODE_SEND_STRICT` | (unset — off) | Strict mode for `muxcode send` (MUX-010): when on, an **inline** payload that holds a newline or exceeds 500 characters is refused — the warning block is printed, then `NOT SENT`, exit 1, nothing written to either inbox or the bus log — where otherwise it is warned about and sent. **Off** for empty, `0`, `false`, `no` and `off` (surrounding whitespace trimmed, any letter case); **on** for any other value, a mistyped one included. A payload passed by `--payload-file` or stdin is never refused. Read from the **sending process's** environment on every send, so it needs no restart. See [`muxcode send`](agent-bus.md#payload-sources) |
| `MUXCODE_CONSUMER_GUARD` | (unset — on) | Set to the literal `0` to turn off the no-consumer refusal (MUX-145): `bus.Send` then writes a message to a role's inbox even when nothing can read it — no window, no inbox listener, no headless agent. A rollback valve, read from the **sending process's** environment on every send, so it needs no restart. Integration scripts whose fixtures play an agent by reading its inbox from the script set it, because such a reader is none of the three. See [`muxcode send`](agent-bus.md#muxcode-send) |
| `MUXCODE_FROZEN_AGENT_SECS` | `300` | How long, in seconds, the frozen-agent watchdog's signal must hold before it kills and relaunches a Claude agent (MUX-241): alive, reading as active, holding an unread or unanswered request, with a byte-identical pane. `0` turns the watchdog off; an unparsable or negative value is the default. The pane is sampled every tenth of this, at most every 30 s. Read by the daemon: the environment first, then the shell config files (`GetShellConfig`), then the default — so a value written in a config file governs the daemon. See [Architecture](architecture.md#frozen-agent-watchdog) |
| `MUXCODE_FROZEN_DRAIN_SECS` | `120` | How long a relaunched agent has to consume the requests it froze on before the watchdog re-wakes it, and again before it alerts edit. A value that is not a positive number is the default. Resolved the same way: environment, config files, default |
| `MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS` | `3600` | How long, in seconds, one episode of live background work may hold the frozen-agent watchdog off before edit gets one `agent-live-work-long` alert (MUX-270). The alert never kills the agent and spends no restart. `0` turns the alert off; the hold itself has no limit. Resolved the same way: environment, config files, default, read once per sweep. See [Frozen-agent watchdog](architecture.md#frozen-agent-watchdog) |
| `MUXCODE_ORPHAN_REAP` | (unset — on) | Set to the literal `0` to turn off two things (MUX-184). **The launch sweep**, read by the launching process: no dead session's processes are reaped at launch. **The daemon's own session-gone check**, read from the environment the daemon inherited when it started: a daemon whose tmux session is gone no longer reaps that session and exits (`daemon-session-gone`), so it runs on until something else kills it. **It does not make a launch more permissive** — with the sweep off, a daemon or monitor of the name being launched that is still alive is not killed and blocks the launch (`launch-blocked`). `muxcode cleanup` still reaps the sessions it cleans. See [Architecture](architecture.md#what-a-closed-session-leaves-behind-and-the-orphan-reaper) |
| `MUXCODE_SPEC_DANGLING_DEBOUNCE_SECS` | `30` | How long (seconds) the active-spec pointer must stay dangling — its file gone, with no `completed/` counterpart — across consecutive daemon checks before a `spec-dangling` row is logged and edit is told (MUX-228). A check that finds the file present, or a changed pointer, restarts the count. `0` alerts on the first sighting, as before MUX-228; a negative or non-numeric value reads as the default. Read from the daemon's environment |
| `MUXCODE_FRESHNESS_MAX_BEHIND` | `5` | How many commits behind a fetched `origin/main` a branch may fall before the graph's freshness check reads it stale and `50-spec-to-pr` parks at `sync-gate` (MUX-166) — the count that gates, so `5` passes 4 behind and gates 5. Applies only when upstream touched no file the active spec names: any such overlap gates whatever this is set to. Read from the environment, then the config files; a non-positive or non-numeric value reads as the default. See [Architecture](architecture.md#graph-orchestration-control-plane) |
| `MUXCODE_FRESHNESS_MAX_FETCH_AGE` | `3600` | How old (seconds) the last fetch of `origin/main` may be before the freshness measure is not trusted and reads stale (MUX-166). Read from the environment, then the config files; a non-positive or non-numeric value reads as the default |
| `MUXCODE_ACTIVE_WATCHDOG_SECS` | `600` | Daemon advisory threshold (seconds) — an agent continuously active past this is nudged to summarize + escalate (runaway-think guard). Set to `0` to disable |
| `MUXCODE_STUCK_RELOAD_DISABLE` | (unset) | Set to `1` to disable the daemon's stuck-provider auto-reload watchdog for non-hook agents |
| `MUXCODE_AUTO_RESUME_DISABLE` | (unset) | Set to `1` to restore pre-[MUX-139](requirements/completed/MUX-139-claude-agent-auto-resume.md) agent-health restarts exactly: the daemon relaunches a dead Claude agent **fresh** without scraping its pane for a resume id, never restarts on first sighting of the exit banner, and `edit` is no longer resume-only (it is fresh-launched like any role). The manual `muxcode resume <role>` is unaffected (`bus.AutoResumeDisabled`, `bus/health.go`). Since MUX-241 it also makes the daemon's frozen-agent recovery relaunch fresh; a manual `muxcode kill <role>` still resumes |
| `MUXCODE_RESUME_FIRST_SIGHTING` | (unset → **on**) | Set to `0` to make a dead Claude pane wait out the 3-strike health check even when it shows a non-stale `Resume this session with:` banner. Default on: the banner is proof of exit, not a probe ambiguity, so the daemon restarts (resuming) on the first sweep that sees it. Implied off by `MUXCODE_AUTO_RESUME_DISABLE=1` (`bus.ResumeFirstSighting`) |
| `MUXCODE_PERMBLOCK_WATCHDOG_DISABLE` | (unset) | Set to `1` to disable the permission-block watchdog — alert-only; it stops re-waking a Claude agent wedged at a rejected permission prompt and sends edit one `permission-blocked` event |
| `MUXCODE_CODEX_APPROVAL_WATCHDOG_DISABLE` | (unset) | Set to `1` to disable the codex-approval watchdog — the daemon's 15s sweep that answers a **read-only Codex role's** (`review`, `analyze`) escalation prompt — Codex asking to run a command past its sandbox — with Escape, the prompt's own "No", so the agent does not park mid-turn until the 600s task timeout records its node `timed-out`. `-a on-request` is an approval *policy* ("the model decides when to ask"), not a sandbox or an allowlist: an in-sandbox command runs unprompted, and the role's no-execution rule is enforced by its instructions, not by this flag. The answer is fixed because a read-only role is never granted escalation. See [Daemon watchdogs](architecture.md#daemon-watchdogs) |
| `MUXCODE_AGENTDEFS_WATCH_DISABLE` | (unset) | Set to `1` to disable the agent-defs watchdog — the daemon's 10s sweep that reloads a running agent (never `edit`/`auto`) whose launch-time state no longer matches what is installed: its definition file's hash (`agentdef-<role>.hash`) or, for a Codex agent, its sandbox fingerprint (`launchsandbox-<role>.hash`, compared with what the **installed** binary reports via `muxcode agent sandbox-fingerprint <role>...`). One switch covers both comparisons. A reload waits for `AutoReloadSafe` (no reload under way, pending request or live task; an idle pane, read from the pane itself on Codex and OpenCode) and draws on one budget per installed state — 300s cooldown, cap 3, then `agent-defs-reload-gave-up` names `muxcode reload <role>`. Without it a running Codex agent keeps the sandbox it launched with: on 2026-10-16 a build agent still had no network three days after the install that granted it. See [Daemon watchdogs](architecture.md#daemon-watchdogs) |
| `MUXCODE_DELIVERY_ACK` | (unset → **ON**) | The **receipt-based delivery cutover** is now the **default**: agents self-poll their own inbox and the daemon's `checkPollHealth` receipt-gap backstop takes over, bypassing the pane-scrape delivery machinery (`checkIdleAgents`/`checkParkedInput`/`checkPaneSweep`). Set to `off`/`0`/`false`/`no` to opt out, or `on`/`1`/`true`/`yes` to pin it on. **Read at daemon startup** — for a live rollback with no restart use `muxcode delivery-ack off` (writes a `delivery-ack.off` marker the daemon re-reads every poll; `on` clears it). Default ON as a soak; physical removal of the bypassed machinery is still deferred (see [delivery-acknowledgement](requirements/completed/MUX-050-delivery-acknowledgement.md) and the [mis-fire limitation](requirements/backlog/MUX-012-remove-gated-pane-scrape-delivery.md)) |
| `MUXCODE_DELIVERY_ACK_DISABLE` | (unset) | Hard kill switch — set to `1` to force the old pane-scrape delivery path even though the cutover is now on by default. Highest-precedence rollback valve (needs a daemon restart); for an instant restart-free rollback use `muxcode delivery-ack off` instead |
| `MUXCODE_COMMIT_AUTHORITY_ROLES` | `edit` | Comma-separated roles allowed to request a git mutation (`commit`, `stage`, `push`, `merge`, `rebase`, `tag`) from the commit agent — a send from any other role is rejected at the bus. **Not bypassable with `--force`.** Set to `edit,auto` to let the autonomous story-lifecycle agent commit by design; set to the empty string to deny every role, including edit. The commit agent's read-only `pr-read` action is never gated |
| `MUXCODE_ATLASSIAN_AUTHORITY_ROLES` | `plan` | Comma-separated roles allowed to **write** to Jira and Confluence — mutating `muxcode atlassian` subcommands (`jira update`, `comment`, `link`, `transition`, `create-subtask`, `confluence update`, …) and mutating Atlassian MCP tools. Reads (`read`, `comments`, `search`, `link-types`, `transitions`) stay open to every role. The default moved from `edit` to `plan` when plan took ownership of the shared written artifacts (`atlassianAuthorityDefault`, pinned by `TestAtlassianAuthorityDefault`); plan writes only on an explicit user-initiated request relayed from edit. Set to `plan,auto` to let the autonomous story-lifecycle agent transition issues by design; set to the **empty string to deny every role**, including plan — the right setting where the tracker is strictly human-owned. A request from the user's own shell (no agent role) is never gated |
| `MUXCODE_GATE_AUTHORITY_ROLES` | `user` | Comma-separated actors allowed to release a `wait_human` graph gate (`muxcode graph approve`, or the graph TUI). Default: the user alone — no agent. **Read from this config file only; the process environment is deliberately ignored** (`GateAuthorityConfigured`), so an agent cannot widen the list by prefixing the variable to the command it was just refused — but the file itself is agent-writable (the read walks a fixed path list — `.muxcode/config`, then `~/.config/muxcode/config` — and ignores `$MUXCODE_CONFIG` since `31a2ca4`), so this **narrows** the bypass rather than closing it; daemon-side authority is the open MUX-144 step (review P1). Set to `user,auto` to let an unattended arc release its own gates — an agent approving a gate on a run **it created** is still refused whatever this list says, unless the role is also named in `MUXCODE_GATE_SELF_APPROVAL_ROLES` (next row), the separate opt-in that lifts that one refusal. Set to the empty string to deny every actor, which parks every run at its first gate. Since `c4997ed` the **daemon seals the list at startup** (`SealGateAuthority`, lifecycle `gate-authority-sealed`): a file edited mid-session may narrow the live authority but never widen it, and `gateApprovalHolds` re-decides every release daemon-side — landed **unverified** (MUX-157), so MUX-144 still lists the step as open. **Gate auto-approval rests on this key:** `muxcode graph run <template> --auto-approve` is refused unless the user holds this authority, and the daemon re-checks it before every gate it releases on such a run — removing `user` (or setting the empty string) mid-run stops the auto-approval at the next gate. No entry here can name the daemon's approver: `auto-approve` is refused as an actor whatever the list says ([Agent Bus CLI](agent-bus.md#gate-auto-approval---auto-approve)) |
| `MUXCODE_GATE_SELF_APPROVAL_ROLES` | _(unset — no role)_ | Comma-separated roles that may approve a `wait_human` gate on a run **they launched themselves** (`GateSelfApprovalKey`, `bus/gate_authority.go`). It lifts the rule "no agent may approve a gate on a run it created" and, as described below, extends unverified-hold release to the same roles — two permissions, and it grants neither by itself: the role must also be in `MUXCODE_GATE_AUTHORITY_ROLES`. Read and sealed exactly like that key: **this config file only, never the environment**, frozen at daemon start, and a mid-session edit may narrow it but never widen it (a daemon restart re-reads it). Its purpose is an agent-launched loop such as `55-defect-backlog-loop` running unattended (user decision, 2026-11-13). The same roles may also release an **unverified hold** — the park a graph node takes when nothing authoritative backs its result — which otherwise only the user can release (`holdReleaseOptedIn`; the audit row is still required and an unidentified actor never passes). Unlike gate self-approval, this has **no run-creator check**: the role may release an unverified hold on **any** run, including one the user launched, not only its own. **What it removes:** a role named in both keys can launch a run and release that run's own gates — including the gate in front of commit, push, PR and merge — and can release the holds raised when a node's result could not be verified, on its own runs and on the user's, with no person approving anything. Leave it unset unless that is what you want; to revoke, delete the line and restart the session's daemon (`muxcode upgrade-daemons --force --session <name>`). The file is agent-writable, the same caveat as the row above. **Not needed for `--auto-approve`:** a run the user launches with `muxcode graph run <template> --auto-approve` has its gates and unverified holds released by the daemon on the user's launch-time consent, with this key unset and no agent granted anything — the narrower way to run `55-defect-backlog-loop` unattended, since it covers one run and leaves `never_auto_approve` gates waiting ([Architecture](architecture.md#graph-orchestration-control-plane), "Gate auto-approval") |

### Claude model selection

Built-in defaults by role:

| Roles | Default model |
|-------|---------------|
| `plan`/`planner`, `auto` | `claude-fable-5-2` (flagship) |
| `edit`, `review`, `analyze`/`analyst` | `claude-opus-5-5` |
| `build`, `test`, `api`, `deploy`, `run`/`runner`, `watch`, `commit`/`git`, `serve` | `claude-sonnet-5-5` |
| any other role | claude CLI default (no `--model` passed) |

Source of truth: `RoleClaudeModelDefault()` in `bus/launch.go`, pinned per role by
`TestRoleClaudeModelDefault`.

Override with env vars (resolution order: per-role → global → built-in default):

| Variable | Description |
|----------|-------------|
| `MUXCODE_CLAUDE_MODEL` | Global override for all agents. Passed as `--model` to the `claude` CLI. |
| `MUXCODE_{ROLE}_CLAUDE_MODEL` | Per-role override. Role key examples: `EDIT`, `BUILD`, `TEST`, `SERVE`, `REVIEW`, `DEPLOY`, `COMMIT`, `ANALYZE`, `WATCH`, `DOCS`, `RESEARCH`, `RUN`, `API`. |

Example — downgrade review to Sonnet, use Haiku for build/test:

```bash
# ~/.config/muxcode/config
MUXCODE_REVIEW_CLAUDE_MODEL=claude-sonnet-5-5
MUXCODE_BUILD_CLAUDE_MODEL=claude-haiku-5-5
MUXCODE_TEST_CLAUDE_MODEL=claude-haiku-5-5
```

### Local LLM (Ollama)

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_{ROLE}_CLI` | (unset) | Set to `local` to run a role via Ollama instead of Claude Code (e.g. `MUXCODE_COMMIT_CLI=local`) |
| `MUXCODE_{ROLE}_MODEL` | (unset) | Per-role Ollama model override (e.g. `MUXCODE_COMMIT_MODEL=llama3.1:8b`). Takes precedence over `MUXCODE_OLLAMA_MODEL`. |
| `MUXCODE_OLLAMA_MODEL` | `qwen3:4b` | Default Ollama model for local LLM agents. One model serves **every** local role — no role pins its own, so at most one set of weights is ever resident |
| `MUXCODE_OLLAMA_URL` | `http://localhost:11434` | Ollama server URL |

**Per-role pins and the catalog form.** `MUXCODE_{ROLE}_MODEL` is shared with OpenCode, so its value may be a catalog name (`provider/model`). Against local Ollama that name is unpullable, so `RoleModel()` ignores slash-form pins and falls back to `MUXCODE_OLLAMA_MODEL` — this is what keeps a role switched to `CLI=local` from handing Ollama an `opencode-go/*` name. When the endpoint is a **hosted gateway**, `provider/model` is the correct form and the guard stands down.

### Prompt-agent backend

The [prompt-agent](requirements/completed/MUX-109-prompt-mode-graph-control-pane.md) runs against a hosted gateway by default, or local Ollama by opt-in. The gateway is the default because a local `qwen3:4b` measured 39–82 s per call (with thinking disabled) and fabricated success summaries for commands that had failed — and because keeping a model resident is costly on a machine already running a multi-agent session.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_PROMPT_BACKEND` | `opencode` | `opencode` routes to the OpenCode Zen gateway; `ollama` runs the headless local harness instead. Only the literal `ollama` selects local — any other value resolves to the gateway |
| `MUXCODE_OPENCODE_API_KEY` | (unset) | API key for the Zen gateway (`https://opencode.ai/zen/v1`). Read from the environment first, then the config file. **Required for the default backend** — `install.sh` prompts for it interactively (silently, never echoed), skips the prompt under `-y/--yes`, and `chmod 600`s the config after writing. An assignment with an empty value counts as unset, so the prompt still fires |
| `MUXCODE_PROMPT_MODEL` | (unset) | Per-role model override. Unset by default so the role inherits the backend's default — `deepseek-v4-flash` on the gateway, `qwen3:4b` locally. **Gateway ids are bare**, not OpenCode catalog form: `opencode-go/deepseek-v4-flash` is rejected with a 401 |

On the default backend the prompt-agent loads **no local weights and starts no local process** — the daemon only launches the headless harness when the backend is `ollama`. Ollama is therefore an *optional* prerequisite: install it only if you intend to opt in.

### Multi-CLI providers

Each agent window independently resolves its AI CLI provider. A single session can mix Claude Code, OpenCode, and local LLM agents.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_AGENT_CLI` | (unset) | Session-wide provider (`claude`, `opencode`, `codex`, `agy`, `gemini` or `local`). Set, it wins over every role's built-in default — `MUXCODE_AGENT_CLI=claude` moves the six Codex-default roles to Claude |
| `MUXCODE_{ROLE}_CLI` | (unset) | Per-role override (e.g. `MUXCODE_BUILD_CLI=opencode`, `MUXCODE_COMMIT_CLI=local`, `MUXCODE_ANALYZE_CLI=codex`) |

Resolution order (first non-empty wins):
1. Runtime override (`$MUXCODE_BUS_DIR/config/{role}.env`) — session-scoped, set by `muxcode reload --cli`
2. `MUXCODE_{ROLE}_CLI` — per-agent override
3. `MUXCODE_AGENT_CLI` — session-wide default
4. Config file (`~/.config/muxcode/config`) — persistent, set by `muxcode config set`
5. `roleDefaultCLI()` — built-in fallback

Built-in defaults (`roleDefaultCLI`, `bus/provider.go`, 2026-12-08):

| Roles | Default CLI |
|-------|-------------|
| `build`, `test`, `watch`, `review`, `analyze`, `research` | `codex` — falls back to `claude` when no `codex` binary is on PATH |
| every other role (`edit`, `auto`, `plan`, `docs`, `commit`, `deploy`, `run`, `serve`, `api`, `pr-read`, `webhook`) | `claude` |

OpenCode and `local` are opt-in only; OpenCode is no longer any role's default (the prompt role's backend, [Prompt-agent backend](#prompt-agent-backend), is a separate setting and unchanged). `commit`, `deploy`, `run` and `serve` stay on Claude because a default must hold in both Codex sandbox modes, and under `MUXCODE_CODEX_SANDBOX=workspace-write` Codex refuses `.git` writes, the ssh-agent and Docker sockets and `~/.aws`.

### Antigravity CLI and Gemini CLI

Opt-in providers (MUX-017), never a role default. Select one per role with `MUXCODE_{ROLE}_CLI=agy` or `gemini`, or session-wide with `MUXCODE_AGENT_CLI`.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_{ROLE}_CLI` | (unset) | `agy` or `gemini` puts that role on the CLI |
| `MUXCODE_{ROLE}_MODEL` | (unset) | Per-role model, shared across providers; wins over the two below |
| `MUXCODE_AGY_MODEL` | (unset) | Model for every `agy` role. Unset leaves `agy` on the account's own default |
| `MUXCODE_GEMINI_MODEL` | `gemini-2.5-flash` | Model for every `gemini` role. The default id is unverified |
| `GEMINI_API_KEY` | (unset) | Required for `gemini`: personal Google sign-in no longer works in it. Without it a `gemini` agent stops at its sign-in menu, which muxcode reports to edit and never answers. `agy` does not use it — it signs in with `agy login` |

`install.sh` lists both, each defaulting to **N**:

| CLI | Install | Fallback | Notes |
|-----|---------|----------|-------|
| `agy` | `curl -fsSL https://antigravity.google/cli/install.sh \| bash` | `brew install --cask antigravity-cli` — never the `antigravity` cask, which is the desktop app | Adds `~/.local/bin` to `PATH` when `agy` is there; notes `agy login` |
| `gemini` | `npm install -g @google/gemini-cli` | `brew install gemini-cli` | Warns when no `GEMINI_API_KEY` is in the environment or the config file |

The installer's default-provider menu has five entries: `claude`, `opencode`, `codex`, `agy`, `gemini`.

**Measured and not measured** (2026-12-18, [MUX-017](requirements/completed/MUX-017-gemini-cli-provider.md)):

| Fact | Status |
|------|--------|
| `agy` hook payload shapes, its transcript format, `stepIdx` equal to the result step's index, `exit_code` present only in the transcript, and the `PostToolUse` then `PreInvocation` timing | Measured live against `agy` 1.6.x |
| `agy`'s idle prompt, footer, sign-in and trust screens; a transcript with several tool calls in one response | Not measured — built from documentation and tested against constructed panes and transcripts |
| Every `gemini` value: hook stdin shape, exit code 2 blocking a call, the idle prompt, `/compress`, the model ids, `--skip-trust` | Not measured — built from the Gemini CLI documentation and tested against a stub; no `GEMINI_API_KEY` was available |

The spec's post-merge checks close these: one live `agy` agent end to end, the real guard refusing a prohibited command, a witnessed history row in an interactive session, the `agy` TUI against a captured pane, several `agy` roles in one checkout, and for `gemini` a live agent, its hook shape and exit code, idle prompt, compaction command, model names and transcript format.

### Codex model selection

Built-in defaults by role (`RoleCodexModelDefault()`, `bus/launch.go`):

| Roles | Default model |
|-------|---------------|
| `review` | `gpt-6.2-astra` |
| `build`, `test`, `watch` | `gpt-6.1-terra` |
| every other role on Codex | `gpt-6.2-sol` |

Resolution (`resolveCodexModel`, first non-empty wins): `MUXCODE_{ROLE}_MODEL` (shared across providers) → `MUXCODE_{ROLE}_CODEX_MODEL` → `MUXCODE_CODEX_MODEL` (global) → built-in default.

The provider selector's Codex list comes from the `[codex]` section of `config/models.conf` — `gpt-6.2-astra`, `gpt-6.2-sol`, `gpt-6-astra`, `gpt-6.1-sol`, `gpt-6.1-terra`, `gpt-6-luna`, default `gpt-6.2-sol` — and the same list is compiled in as the fallback when no `models.conf` is found. **`gpt-5.5`, the previous default, is refused for ChatGPT sign-in since its 2026-10-14 retirement**; a refused model still launches a healthy-looking pane and fails on the agent's first request, so replace it in any `*_CODEX_MODEL` you set.

### Codex sign-in at launch

A fresh launch (`LaunchSession`) calls `EnsureCodexSignIn` (`bus/codex_signin.go`) once, before any agent starts, when any session role resolves to Codex — the configured windows, plus `research` when the `plan` window is present (`sessionRoles`). It runs `codex login status` (exit 0 signed in, 1 not).

| Situation | Behaviour |
|-----------|-----------|
| No role on Codex, or already signed in | Nothing printed |
| Signed out, a terminal on stdin | Prints `Codex is not signed in — used by: <roles>` and asks `Sign in now? [Y/n]`; yes or Enter runs `codex login` on your terminal, then re-checks |
| Declined, sign-in failed, or no terminal | Warning naming the roles and both remedies — `codex login`, or `MUXCODE_<ROLE>_CLI=claude` — and a `codex-not-signed-in` lifecycle row (`warn`, source `launcher`) listing them |

The check never changes a role's provider, so a declined sign-in leaves those roles on Codex until you sign in or override them. `muxcode reload` and the provider selector modal do not check.

### Codex hooks

Codex CLI agents run the deterministic hook road instead of the pane-scrape road
([MUX-159](requirements/completed/MUX-159-codex-hooks-provider.md)) — **on by default** for an eligible
codex since 2026-09-09 00:10, when the live integration section went green (7/7). Opt out per session
or per role.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_CODEX_SANDBOX` | (unset → `danger-full-access`) | Codex sandbox for every Codex role. Unset, every Codex agent launches with **no sandbox** (user decision 2026-11-02, [MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)); `workspace-write` opts back into the per-role grant table in [Codex CLI sandbox](#codex-cli-sandbox). Any set value other than `danger-full-access` is read as `workspace-write`, so a typo keeps the sandbox |
| `MUXCODE_<ROLE>_CODEX_SANDBOX` | (unset) | Per-role override of `MUXCODE_CODEX_SANDBOX`, winning in both directions — `MUXCODE_TEST_CODEX_SANDBOX=workspace-write` sandboxes test alone; `MUXCODE_BUILD_CODEX_SANDBOX=danger-full-access` frees build under a sandboxed session (`codexSandboxMode`) |
| `MUXCODE_CODEX_HOOKS` | (unset → on) | Session-wide switch (`1`/`true`/`on`/`yes` or `0`/`false`/`off`/`no`; unset means on). When on, `PrepareCodexHooks` writes `<repo>/.codex/hooks.json` before every codex launch and the agent's chains, guards and delivery run through hooks |
| `MUXCODE_{ROLE}_CODEX_HOOKS` | (unset) | Per-role override, wins over the session value (e.g. `MUXCODE_BUILD_CODEX_HOOKS=1`, `MUXCODE_REVIEW_CODEX_HOOKS=0`) |
| `CODEX_HOME` | `~/.codex` | Read, never set: the `config.toml` there is checked for `[features] hooks = false`, which makes the role ineligible |

Eligibility is decided at launch: `codex --version` must be ≥ `0.153.0` (`CodexHooksMinVersion`) and
hooks must not be disabled in `.codex/config.toml` or `$CODEX_HOME/config.toml`. An ineligible or
opted-out role runs the scrape road unchanged. Lifecycle events (`muxcode lifecycle show --event <name>`):

| Event | Meaning |
|-------|---------|
| `codex-hooks-enabled` | `hooks.json` written and hashed for the role; the launch passes `--dangerously-bypass-hook-trust` |
| `codex-hooks-unavailable` | Opted in but ineligible (the row names the reason: old codex, feature flag off, foreign `hooks.json`) — scrape road |
| `codex-hooks-tampered` | The on-disk `hooks.json` no longer hashes to the marker under `BusDir()/codex-hooks/<role>.sha256`; the launch is refused |
| `guard-denied` | `hook guard` refused a `Bash` command or an `apply_patch` path (either provider); names role, tool and reason |

### Runtime configuration

Change CLI provider or model at runtime without restarting the session:

```bash
# Session-scoped override (lost on session exit)
muxcode reload build --cli opencode --model opencode-go/deepseek-v4-pro

# Persistent change (survives session restarts)
muxcode config set build.cli opencode
muxcode config set build.model opencode-go/deepseek-v4-pro

# Persistent change + immediate reload
muxcode config set build.cli opencode --reload

# View effective config with resolution source
muxcode config get build
# Output:
#   === build ===
#   CLI:     opencode                       (runtime override)
#   Model:   opencode-go/deepseek-v4-pro    (env: MUXCODE_BUILD_MODEL)
#   Default: codex / gpt-6.1-terra

# List all roles
muxcode config list
```

See [Agents — Hot reload](agents.md#hot-reload) for full details.

Provider comparison:

| Feature | Claude Code | OpenCode | Codex CLI | Local LLM (Ollama) |
|---------|-------------|----------|-----------|-------------------|
| Hook-driven chains | Yes (send policy blocks manual sends) | No — role-specific prompt + body adaptation + send policy bypass | No — prompt instructions + send policy bypass | No (prompt-based fallback) |
| Idle detection | `❯` prompt match | Not supported (TUI) | Heuristic (`>` / "Summarize") | Not supported |
| Wake-up notifications | Send-keys text injection | Send-keys message payload injection | Send-keys message payload injection | N/A (daemon-driven) |
| Tool permissions | `--allowedTools` patterns | `permission` blocks in agent config | `.codex/AGENTS.md` instructions | `IsToolAllowed()` in Go |
| Context compaction | `/compact` via send-keys | Auto-compact at 95% (no-op from muxcode) | No-op | Reset between inbox checks |
| LLM providers | Anthropic only | Anthropic, OpenAI, Google, Groq, Bedrock | OpenAI (GPT-4.1, o3, o4-mini, etc.) | Ollama (any pulled model) |
| Startup handling | Trust + bypass prompts | TUI frame detection | Prompt ready detection | N/A |

**Codex CLI sandbox**: Codex runs commands under a selectable sandbox. **By default muxcode launches every Codex role with no sandbox** (`-s danger-full-access`) — the user's decision of 2026-11-02 ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)): Codex's Seatbelt policy is compiled into the binary and denies `system-info vfs.disk-space`, so `AVAssetWriter.startWriting()` failed in every directory and tibo's suite crashed on the Codex test agent while all 270 tests passed on the host; no writable root, network switch, env or config can extend it. The approval policy is unchanged (`-a never`; `-a on-request` for review and analyze, where nothing now escalates) and research keeps `--search`.

| Variable | Default | Effect |
|----------|---------|--------|
| `MUXCODE_CODEX_SANDBOX` | `danger-full-access` | `workspace-write` opts every Codex role back into the sandbox described below. Any set value other than `danger-full-access` is read as `workspace-write` — a typo keeps the sandbox, never drops it |
| `MUXCODE_<ROLE>_CODEX_SANDBOX` | (unset) | Per-role override, e.g. `MUXCODE_TEST_CODEX_SANDBOX=workspace-write`; wins over the session variable in both directions (`codexSandboxMode`, `bus/provider_codex.go`) |

Changing either changes `codexSandboxArgs`, so the sandbox fingerprint changes and the agent-defs watchdog reloads the running Codex agents onto the new policy after the next install or restart (`TestLaunchSandboxFingerprint_FollowsSandboxArgs`). `scripts/probe-xcode-sandbox.sh` pins `MUXCODE_{BUILD,TEST}_CODEX_SANDBOX=workspace-write` because it measures the opt-in.

**What `./test.sh` does under the opt-in** (`workspace-write` for the test role, [MUX-250](requirements/completed/MUX-250-suite-remedy-under-codex-workspace-write-sandbox.md)). The sandbox refuses process-table reads (`ps`, `pgrep`), which failed 27 `bus` tests until 2026-12-17 ([MUX-247](requirements/completed/MUX-247-bus-suite-fails-under-codex-workspace-write-sandbox.md)). The full suite now passes there: measured 2026-12-17 with real `codex exec` runs (codex-cli 0.162.1), with `AGENT_ROLE` unset and as the test agent, running the same 5090 tests as an unsandboxed control.

| Tests | Under the sandbox |
|-------|-------------------|
| 24 that create or cancel a graph run | Run: they pin the actor (`pinActor(t, "")`), so none reads the process table to learn who is acting |
| 3 process fixtures (reaper, cleanup) | Run: each checks its setup through a ready marker the holder's command writes, not `ps` or `pgrep` |
| `TestPsListRunnerListsThisProcess` (`bus/sandbox_probe_test.go`) | Skipped: it tests the production `ps` reader, so it needs the real table. Its reason starts `sandbox: the process table is unreadable here` |

The skip is decided by a probe that runs `ps`, never by an environment variable: with `MUXCODE_CODEX_SANDBOX=workspace-write` set and `ps` readable, nothing is skipped for the sandbox. [`./test.sh`'s summary](integration-tests.md#the-unit-suite-testsh) counts skipped tests.

**Under the `workspace-write` opt-in** — everything below describes it, `codexWorkspaceWriteArgs`, byte-identical to the pre-decision launch — writes inside the workspace succeed, writes outside are refused, and outbound network is **off by default** (DNS resolution fails with `[Errno 8]`). muxcode widens it per role, and only once a role's failure has been observed (`bus/provider_codex.go`):

| Role | Grant | Why |
|------|-------|-----|
| every role | `-s workspace-write` + `--add-dir` for muxcode's own state: `~/.config/muxcode/logs` and `~/.config/muxcode/memory` (`muxcodeStateRoots`) | The agent's own `muxcode` calls write them; before 2026-10-13 only build could, so other roles' lifecycle rows were dropped silently and `memory write --global` failed |
| `build` | + install roots (`PREFIX`/`BINDIR`/`CONFIGDIR`, `~/.claude/commands`) and Go caches; **network on**; package caches in `/tmp/muxcode-cache-<uid>/` | `make install` writes outside the repo; `./build.sh` fetches dependencies — pip and npx could not resolve `pypi.org`/`registry.npmjs.org` on 2026-10-13 |
| `test` | + Go caches only; **network on**; package caches in `/tmp/muxcode-cache-<uid>/` | A test-only import no build cached must compile into them; `./test.sh` fetches dependencies — pip could not resolve `pypi.org` on 2026-10-13, stopping a `50-spec-to-pr` run at its test node |
| `watch` | + **network on** | Its work is `gh pr checks` and log tails — `ci-watch` died on "error connecting to api.github.com" on 2026-10-07 |
| `research` | + `--search` (Codex's model-side live web search; no shell network) | Web research is its job; no Codex session on record had the tool |
| `review`, `analyze` | state roots only, with `-a on-request` | Read-only roles ask before escalating; `workspace-write` was already their default policy |

Network is granted by `codexNeedsNetwork` as `-c sandbox_workspace_write.network_access=true` — **one switch, no per-host allowlist**: a role reaches everything or nothing. The package caches are set by `codexPackageCacheEnv` via `-c shell_environment_policy.set.*` (`npm_config_cache`, `PIP_CACHE_DIR`, `UV_CACHE_DIR`, `POETRY_CACHE_DIR`, `YARN_CACHE_FOLDER`): the user chose `/tmp`, which the sandbox already allows, over granting the shared home caches. The pnpm store is deliberately **not** relocated (`ERR_PNPM_UNEXPECTED_STORE`), so a pnpm install that needs new packages can still fail on a Codex agent; the `/tmp` caches are shared across sessions, cleared by macOS at reboot, and not cleared by the disk-pressure sweep (MUX-160's family).

**Still refused to every role, deliberately** (sandbox probe 2026-10-13, codex-cli 0.162.1): `.git` writes — Codex protects `.git` even inside the workspace, so commit cannot run on Codex; the tmux socket (an agent could type into any pane); `ps` ([MUX-161](requirements/completed/MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md)); the ssh-agent and Docker sockets; and the `~/.aws` caches. So **commit, deploy, run and serve stay on Claude** (or OpenCode). Whether test's grant also permits a loopback listener is unverified and moot — this repo's suite is socket-free by rule ([MUX-153](requirements/completed/MUX-153-codex-test-agent-cannot-run-the-suite.md)). Tests: `TestCodexBuildExecArgs_EveryRoleGetsMuxcodeState`, `_PackageCachesInTmp`, `_ResearchGetsWebSearch`, `_BuildAndTestGetNetwork`, `_WatchGetsNetworkOnly`, with `_OtherRolesUnwidened` as the negative control. Details in [Agents](agents.md) and [Architecture](architecture.md#codex-cli-agent-flow).

Example — mixed session via config file:

```bash
# ~/.config/muxcode/config
# MUXCODE_AGENT_CLI left unset — each role keeps its built-in default
MUXCODE_EDIT_CLI=opencode             # edit uses OpenCode + DeepSeek V4 Pro
MUXCODE_BUILD_CLI=opencode            # build uses OpenCode instead of its Codex default
MUXCODE_TEST_CLI=opencode             # test uses OpenCode instead of its Codex default
MUXCODE_REVIEW_CODEX_MODEL=gpt-6.2-sol  # review stays on Codex, one tier down from gpt-6.2-astra
MUXCODE_API_CLI=codex                 # api moves onto Codex
# commit already defaults to Claude — it writes .git/ and pushes, which Codex refuses under workspace-write
```

### OpenCode edit agent

The edit agent can run on OpenCode with DeepSeek V4 Pro. Set `MUXCODE_EDIT_CLI=opencode` to enable; unset or set to `claude` to restore the default Claude Code edit agent.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_EDIT_CLI` | `claude` | Set to `opencode` to run edit on OpenCode |
| `MUXCODE_EDIT_MODEL` | `opencode-go/deepseek-v4-pro` | OpenCode model override (only when `MUXCODE_EDIT_CLI=opencode`) |

When running on OpenCode: delegation enforcement uses `DenyTools` permission denies instead of the hook guard, the build→test→review chain is prompt-driven instead of hook-driven, and workflow state transitions are detected by the daemon via `git diff --stat` polling. See [Agents — OpenCode edit agent](agents.md#opencode-edit-agent) for details.

### Autonomous agent

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_AGENT_JQL` | `assignee = currentUser() AND status = 'To Do' ORDER BY priority DESC` | JQL query for finding stories (override for `TASKS.md`) |
| `MUXCODE_AUTO_STARTUP_TASK` | _(unset)_ | The literal `0` withholds the auto agent's Jira startup task even on a user-initiated launch (`--reason user`); the agent then gets the ordinary `Session started —` startup, restores context and idles. Any other value, or unset, leaves the task on. For users driving stories by hand — the alternative to `agent-health --stop auto`, which buys quiet by losing the agent ([MUX-141](requirements/completed/MUX-141-auto-agent-restart-relaunches-graph-runs.md)) |
| `MUXCODE_AGENT_PR_POLL_INTERVAL` | `120` | Seconds between PR approval checks |
| `MUXCODE_AGENT_PR_MAX_WAIT` | `3600` | Max seconds to wait for PR approval |
| `MUXCODE_AGENT_MAX_STORIES` | `5` | Max stories to process per session |
| `MUXCODE_AGENT_MAX_ITERATIONS` | `10` | Max build/test/fix cycles per story |
| `MUXCODE_AGENT_PAUSE_ON_FAILURE` | `3` | Consecutive story failures before pausing |
| `MUXCODE_AGENT_HEARTBEAT` | `1800` | Seconds between heartbeat ticks (0 to disable) |
| `MUXCODE_AGENT_TASKS` | `.muxcode/agent-tasks.md` | Path to natural-language task definitions file |

**Task file** (`TASKS.md`): The autonomous agent reads `.muxcode/agent-tasks.md` (or the path in `MUXCODE_AGENT_TASKS`) for natural-language task configuration. Changes take effect on the next heartbeat cycle — no restart needed. Env vars override task file values when set.

**State files** (per-session, in `$MUXCODE_BUS_DIR/`):

| File | Purpose |
|------|---------|
| `mode-cycle-edit.json` | Mode cycle state: current index, registered agents |
| `agent-current-story` | Current Jira key being worked |
| `agent-phase` | Current phase: requirements, implementation, waiting |
| `agent-stories-done` | Count of completed stories this session |
| `agent-last-heartbeat` | Timestamp of last heartbeat |

### Branch time tracking

Per-branch active working time, accumulated by the daemon and surfaced in the tmux status bar, `muxcode branch-time --status`, and the `prepare-commit-msg` commit trailer. See the [branch-time-tracking spec](requirements/completed/MUX-040-branch-time-tracking.md).

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_BRANCH_TIME_DISABLE` | (unset) | Set to `1` to disable accumulation and suppress all `--status` / `--trailer` output |
| `MUXCODE_BRANCH_TIME_IDLE_SECS` | `300` | Pause accumulation after this many seconds without user input; `0` disables the input-idle check (attach-only) |
| `MUXCODE_BRANCH_TIME_IGNORE` | `main,master` | Comma-separated branch names excluded from tracking — shared integration branches where "active working time" is not meaningful |
| `MUXCODE_BRANCH_TIME_ACTIVITY_ROLES` | `plan,edit,build,test,review,deploy,run,commit,analyze` | Comma-separated agent windows sampled to decide whether an agent is actively working |
| `MUXCODE_BRANCH_TIME_FILE` | `~/.config/muxcode/branch-time.json` | Explicit path to the cross-session ledger (primarily for tests). Resolution: `MUXCODE_BRANCH_TIME_FILE` > `$MUXCODE_CONFIG_DIR/branch-time.json` > `~/.config/muxcode/branch-time.json` |

**When time accrues**: while the user is active (a tmux client is attached *and* there has been input within `MUXCODE_BRANCH_TIME_IDLE_SECS`) **or** an agent in `MUXCODE_BRANCH_TIME_ACTIVITY_ROLES` is producing output. An agent working on the branch is productive time even when the user is only watching, is away while agents run, or has detached a background session whose agents keep working. When neither is true, the clock pauses.

**Why `watch` and `serve` are excluded from the activity roles**: both emit output continuously even when no one is working (log tailing, dev server), so counting them would keep the clock running forever. Hosted/duplicate roles (`docs`, `research`, `pr-read`) and non-interactive roles (`webhook`, `api`, `auto`) are omitted because they share a host pane or have no meaningful agent activity.

**Set-to-empty semantics**: `MUXCODE_BRANCH_TIME_IGNORE` and `MUXCODE_BRANCH_TIME_ACTIVITY_ROLES` both distinguish *unset* (use the built-in default) from *set to an empty string* (replace the default with nothing). Setting either variable — even to an empty value — **fully replaces** the built-in list rather than adding to it:

```bash
# Track every branch, including main/master
MUXCODE_BRANCH_TIME_IGNORE=

# Ignore exactly these two branches (main is no longer ignored unless listed)
MUXCODE_BRANCH_TIME_IGNORE=main,develop

# Only count edit/build agent output as agent activity
MUXCODE_BRANCH_TIME_ACTIVITY_ROLES=edit,build

# Never count agent output — accrue only on live user input
MUXCODE_BRANCH_TIME_ACTIVITY_ROLES=
```

### Auto-clear between tasks

Episodic Claude agents (`review`, `plan`, `commit`, `run`, `api`) can have their conversation cleared automatically once a task completes. Each bus request is self-contained and cross-task state already lives in `muxcode memory`, so context retained between unrelated tasks is dead-weight input-token burn. **Off by default.** See the [auto-clear spec](requirements/completed/MUX-103-auto-clear-between-tasks.md).

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_AUTO_CLEAR_ROLES` | (unset = feature off) | Comma-separated roles enrolled for auto-clear. `edit` and `auto` are **hard-excluded** even when listed |
| `MUXCODE_AUTO_CLEAR_QUIET_SECS` | `60` | Seconds of quiet after the completing response before `/clear` is injected |

Both follow the standard resolution chain (env → config file).

**Hard exclusions**: `edit` and `auto` hold the user conversation and loop state, so they are filtered twice — once when parsing `MUXCODE_AUTO_CLEAR_ROLES` and again inside the eligibility guard — with both layers pinned by test. They keep `/compact` instead.

**Guards** — every one must hold, and a failing guard *postpones* the clear to a later poll cycle rather than cancelling it: agent idle, no actionable inbox, no live in-flight task, no reload marker, resolved provider is Claude Code (`/clear` is a Claude Code built-in), not a harness pane, and the window not mode-cycled to another agent.

**Manual path**: `muxcode clear <role>` runs the same guarded path on demand — useful for exercising the injection without waiting for the daemon.

### Spawn workers

A session holds **one worker per graph run and one per spawning agent** ([MUX-195](requirements/completed/MUX-195-graph-runs-never-reuse-idle-workers.md)): every `spawn`/`map` node of a run shares the run's worker, `muxcode spawn start` reseeds or queues on the caller's own worker, and a finished worker is held briefly as its base role's one `idle` worker for the next run or spawn to adopt. Two variables bound the pool.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_SPAWN_IDLE_SECS` | `600` | How long a worker whose task is done — a graph run's once the run ends, an agent's once it answers — is held as its base role's **one** idle worker before it is reaped (`spawn-idle` → `spawn-reaped`). `0` reaps on release, the pre-MUX-195 behaviour |
| `MUXCODE_SPAWN_MAX_WORKERS` | `3` | Most live workers of one base role per session (1 idle + a graph run's worker + an agent spawn side by side — user decision 2026-10-06). Only a **fresh launch** is refused: reuse and adoption never count against it, and lowering it never stops a live worker. `0` = no cap. At the cap a graph `spawn`/`map` node waits `ready` (`graph-spawn-deferred` and `spawn-cap-refused` rows, once per reason), a `map` with `workers: N` runs on the lanes it got, and `muxcode spawn start` fails with the reason (exit 1) plus a `spawn-cap-refused` row |

Both follow the standard resolution chain (env → config file). See [Agent Bus CLI → `muxcode spawn`](agent-bus.md#muxcode-spawn) for the four outcomes `spawn start` reports and [Architecture → Agent Spawn Flow](architecture.md#agent-spawn-flow) for the acquisition order.

### Disk pressure

The daemon checks `/tmp` every 60 s and runs a cleanup ladder when it is under pressure — see
[Architecture → Disk-pressure cleanup](architecture.md#disk-pressure-cleanup) for the stages.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_TMP_CLEANUP_THRESHOLD` | `90` | An on/off switch only: `0` disables the check, any other value from 1 to 100 leaves it on. It was once a percent-used trigger; the percentage no longer triggers anything |
| `MUXCODE_TMP_FREE_FLOOR` | `2G` | Free space on the `/tmp` filesystem below which it counts as under pressure (`K`/`M`/`G` suffixes) |
| `MUXCODE_TMP_FOOTPRINT_LIMIT` | `1G` | Size of muxcode's own footprint — its `muxcode-*` entries under `/tmp`, the bus directories and the spawn tree — above which it counts as under pressure (`K`/`M`/`G` suffixes) |
| `MUXCODE_DISK_PRESSURE_BACKOFF` | `1800` | Seconds. The ceiling on the back-off (`bus.DiskPressureBackoffSecs`, [MUX-160](requirements/completed/MUX-160-tmp-go-cache-leak-unclearable-pressure.md)): after three consecutive pressure cycles that freed no byte, the ladder is held until the footprint moves, and re-checked at least this often. `0` disables the back-off, so every cycle runs the ladder |

Two lifecycle rows report it (`muxcode lifecycle show --event disk-pressure`):

| Event | Level | When | Detail |
|-------|-------|------|--------|
| `disk-pressure` | warn | A cycle that freed something, or an ineffective one when its alert fires | `/tmp free=… footprint=… volume=…% stale=… claude=… artifacts=… gocache=… freed=<bytes from every stage, stale included> top=<the three largest counted paths with sizes>` |
| `disk-pressure-unclearable` | warn | Once per back-off episode, on the third consecutive zero-byte cycle | `3 cycles under pressure freed 0 B; footprint=<size> top=<path (size), …> — cleanup held until the footprint moves, re-checked every <N>s` |

### Integrations

| Variable | Default | Description |
|----------|---------|-------------|
| `JIRA_BASE_URL` | (unset) | Atlassian instance URL (e.g. `https://your-org.atlassian.net`). Used by Jira and Confluence skills. |
| `JIRA_USER_EMAIL` | (unset) | Atlassian account email for API authentication |
| `JIRA_API_TOKEN` | (unset) | Atlassian API token ([create one here](https://id.atlassian.com/manage-profile/security/api-tokens)) |
| `CONFLUENCE_BASE_URL` | (unset) | Override Confluence base URL if different from `JIRA_BASE_URL`. Falls back to `JIRA_BASE_URL` if unset. |

#### Issue tracker setup in `install.sh`

`install.sh` sets these up in its "Issue tracker" step (step 9 of 11, before "Projects directory" and "Verify"), so a missing credential no longer surfaces mid-session as a refused tracker request. The step first reports what is already there (`jira` configured or not; `gh` signed in, not signed in, or not installed), then asks which tracker you use, defaulting to whatever is already set up:

| Choice | What the installer does |
|--------|-------------------------|
| `1` Jira | Runs the Jira setup below |
| `2` GitHub issues | Runs the GitHub setup below |
| `3` Both | Runs both |
| `4` Neither | Skips the step |

**Jira setup**

- Prompts for `JIRA_BASE_URL` (a trailing `/` is dropped and `https://` added when no scheme is given), `JIRA_USER_EMAIL` (defaulting to the current value, else `git config --global user.email`) and `JIRA_API_TOKEN` — read silently, never echoed.
- A blank token reply keeps the stored token **only when the site URL you entered matches the URL from the token's own source**. The source is read as a pair: an exported `JIRA_API_TOKEN` goes with the exported `JIRA_BASE_URL`, otherwise the config file's token goes with the config file's URL. The prompt says `(blank keeps the current one)` only when that holds. Changing sites, or a token whose source has no URL, needs a fresh token — a blank reply then saves nothing. Reusing it elsewhere would send one site's credential to another host during verification and save it against that host.
- The site URL must be `https://` — anything else saves nothing, because the token would travel in the clear.
- Verifies the three against `<site>/rest/api/3/myself` and reports the account's display name. The credentials reach `curl` on stdin, never argv.
- On a failed check (`401`/`403` rejected email or token, `404` not a Jira Cloud site, or no answer) it asks whether to save anyway, defaulting to no.
- Writes the three keys to `~/.config/muxcode/config` and `chmod 600`s it. Nothing is saved when a value is missing or holds a quote, backslash, `$` or backtick.
- `JIRA_*` variables exported in your shell still override the config file; the installer says so when any is set.
- When Jira is already configured it asks before changing it, defaulting to no.

**GitHub setup**

- Offers to install `gh` through the detected package manager when it is missing, then runs `gh auth login`, which asks its own questions.
- Already signed in: reports it and changes nothing.

**Unattended runs** (`-y/--yes`, or stdin not a terminal) only report status — setup needs a secret or a browser sign-in. When neither tracker is ready the step names the remedy: re-run `./install.sh`, or add `JIRA_*` to `~/.config/muxcode/config` and run `gh auth login`.

### Build and install

| Command | What it does |
|---------|--------------|
| `make build` | Builds Go binary to `bin/muxcode` (prints the stamped version) |
| `make install` | Build + install binary to `~/.local/bin/`, agents, skills, configs to `~/.config/muxcode/` |
| `make clean` | Remove `bin/` directory |
| `./install.sh` | First-time setup in 11 steps — checks prereqs, builds, configures tmux and Claude Code hooks, sets up the issue tracker (Jira credentials and/or `gh` sign-in; see [Issue tracker setup](#issue-tracker-setup-in-installsh)) and asks where your projects live ([Projects directory setup](#projects-directory-setup-in-installsh)) |

`./build.sh` runs `make install`, then `muxcode upgrade-daemons`. Stamping and the `VERSION` variable are below; releases are in [Releases](#releases).

### Versioning and builds

Versioning has **no runtime environment variables** — the binary's identity is fixed at build time, so
the knobs are a build variable and a script-side override. For the `muxcode version` verb itself
(`--json`, `--at-least`, exit codes), see [Agent Bus CLI](agent-bus.md#muxcode-version).

| Variable | Default | Description |
|----------|---------|-------------|
| `VERSION` | `git describe --tags --always --dirty`, else `devel` | **Make variable, not an env var.** Sets the version stamped into the binary via `-X` ldflags. `make build` is the single definition of those flags; the release workflow passes the tag as `make build VERSION="$TAG"` so a released binary reports the tag rather than a describe string |
| `MUXCODE_BIN` | `muxcode` (resolved on `PATH`) | Which binary the **integration scripts** exercise (14 of them read it). Point it at `bin/muxcode` to test a tree build without installing, or at an older binary to reproduce a version-precondition failure. Read only by `scripts/`, never by the Go code |

```bash
# Stamp an explicit version instead of the describe string
make build VERSION=v0.1.0

# Run an integration test against a tree build rather than the installed binary
MUXCODE_BIN=./bin/muxcode bash scripts/test-graph-orchestrator.sh
```

A build with no stamp is not broken: `bus/version.go` falls back to Go's embedded VCS info
(`debug.ReadBuildInfo`) and then to `devel`, so the version is never empty. Such a build is
**unrankable** by `--at-least`, which exits `2` rather than `1` — see
`scripts/lib/muxcode-version.sh` for the shared way integration scripts handle that third state.

### Self-upgrade

`muxcode upgrade` and the **Check for Updates** modal (`prefix + b`, `U`) install the latest GitHub release from its source tarball ([MUX-202](requirements/completed/MUX-202-self-upgrade-from-the-quick-menu.md); verb reference in [Agent Bus CLI](agent-bus.md#muxcode-upgrade)). Every knob is an environment variable; none is required.

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_UPGRADE_API_URL` | `https://api.github.com/repos/mkober/muxcode/releases/latest` | Where `Check` reads the latest release. A `file://` URL works, which is how the hermetic integration test runs without a network |
| `MUXCODE_UPGRADE_TARBALL_URL` | `https://github.com/mkober/muxcode/archive/refs/tags/<tag>.tar.gz` | Where `Download` fetches the release source. `file://` works here too |
| `GITHUB_TOKEN`, else `GH_TOKEN` | (unset) | Sent as a Bearer token **only** to `https://api.github.com` — never to an override host or over plain `http` — to lift the unauthenticated rate limit. A `403`/`429` without one names this fix |
| `XDG_CACHE_HOME` | `~/.cache` | The upgrade cache lives at `<XDG_CACHE_HOME>/muxcode/upgrade`; per the XDG spec only an absolute value is honoured |
| `BINDIR` / `PREFIX` / `CONFIGDIR` | `~/.local/bin`, `~/.config/muxcode` | Resolved the way the Makefile resolves them (`BINDIR`, else `$PREFIX/bin`, else `~/.local/bin`), made absolute against the caller's directory, and passed to `make` explicitly — so `Install` and `Verify` use one place |

**Cache layout** — `<cache>/<tag>/`: `source.tar.gz` (streamed through `.partial`), `src/` (extracted through `src.partial`), `download.json` (size and SHA-256, written **last** — its presence is what makes the next run a cache hit) and `build.log` (`make build` + `make install` output). `<cache>/runs/run-*.jsonl` are the modal's events files, pruned after 24 h.

**Lock** — `~/.config/muxcode/upgrade.lock`, one per user and independent of every override above, taken before the first mutating step and held to the end. A second run finding it held fails at `Download` having touched nothing; it is refused, not queued, because a build can take minutes.

**Limits** — `Check` 10 s; `Download` 5 min and 256 MiB; `make` 15 min; `upgrade-daemons` 2 min.

**Lifecycle rows** (source `upgrade`) — `upgrade-check`, `upgrade-download`, `upgrade-build`, `upgrade-install`, `upgrade-verify`, `upgrade-daemons`, `upgrade-tmux`, then `upgrade-done` or `upgrade-failed`; every detail starts `installed=<version> target=<tag>`, so the log alone says which upgrade a row belongs to.

### Releases

Releases are cut by two GitHub workflows; neither takes a runtime setting, but the way they connect is
easy to get wrong, so it is recorded here.

| Trigger | Workflow | What happens |
|---------|----------|--------------|
| A `v*` tag is pushed | `.github/workflows/release.yml` | `./test.sh` gate → darwin/linux × amd64/arm64 builds stamped with the tag via `make build VERSION=<tag>` → `sha256sums.txt` → `gh release create --generate-notes`, with notes bucketed by `.github/release.yml` |
| A PR is merged | `.github/workflows/auto-release.yml` | Computes the next `vX.Y.Z` patch from the latest release tag, tags the merge commit, then runs `release.yml` via **`workflow_call`** |
| An already-pushed tag needs a release (it predates the workflow, or a run failed) | `gh workflow run release.yml -f tag=vX.Y.Z` | Publishes that tag without re-tagging |

Three details carry the design:

- **`auto-release.yml` calls `release.yml` instead of relying on the `v*` push trigger** because a tag
  pushed with `GITHUB_TOKEN` raises no workflow event — the tag would land and nothing would build.
- **It runs on `pull_request` / `closed`, not on push to `main`,** so the PR's labels are on the payload.
  A direct push to `main` therefore cuts no release. It runs under a `concurrency` group so simultaneous
  merges cannot compute the same next tag.
- **Label a PR `skip-changelog` to cut no release.** Docs and backlog churn carry it, so the version
  tracks shipped code. `bash scripts/release-labels.sh` creates the five labels `.github/release.yml`
  reads — `breaking`, `type:feature`, `type:defect`, `docs` to bucket the notes, and `skip-changelog` to
  exclude a PR — idempotently (`gh label create --force`); it is a GitHub mutation, so it is routed
  through the commit agent.

Manual tagging remains user-approved and goes through the commit agent. Automatic patch releases
replaced the earlier rule that *all* tagging was user-approved (2026-09-04, user-directed). Design and
history: [MUX-138](requirements/backlog/MUX-138-github-versioning-releases.md).

## tmux server open-file limit

A tmux server can create only so many panes, and muxcode reaches that number sooner than most
users of tmux: a muxcode session holds about 30 panes
([MUX-254](requirements/completed/MUX-254-tmux-server-fd-exhaustion-fails-spawns-as-exit-status-1.md)).
Two ceilings apply, and each fails pane creation with its own text.

| Ceiling | What sets it | What tmux prints at it |
|---------|--------------|------------------------|
| The tmux server's open-file limit | The server inherits the soft limit of the process that starts it and keeps it for life. On macOS a terminal app inherits launchd's default, 256 | `create pane failed: fork failed: Too many open files` (`split-window`); `create window failed: fork failed: Too many open files` (`new-window`, `new-session`) |
| The machine's pty ceiling | macOS `kern.tty.ptmx_max`, default 511; Linux `/proc/sys/kernel/pty/max`. Machine-wide, across every tmux server and terminal | `fork failed: Device not configured` |

At the open-file limit, commands that start nothing — `list-windows`, `list-sessions`,
`has-session`, `display-message`, `capture-pane`, `send-keys` — keep working, so running
sessions carry on. Anything that needs a new descriptor fails: new panes, windows, sessions and
workers, and also `run-shell` ("failed to run command").
Closing one window frees the server at once. At a very low limit (48 in MUX-254's reproduction)
the server can wedge instead: alive, and answering no client.

### Reading it

| Where | What it shows |
|-------|---------------|
| `muxcode session status` | `tmux server: pid N, F of L open files (P%, warns at 85%)`. Past the threshold, also `tmux warning: near the tmux server's open-file limit — <remedies>`. For each open episode, `tmux exhausted: <ceiling> since HH:MM:SS — <remedies>` (or `tmux warning: …`). When the load cannot be read: `tmux server: load unreadable (<why>)` |
| `muxcode diagnose <role> --json` | The `tmux_server` field — see [`muxcode diagnose`](agent-bus.md#muxcode-diagnose) |
| By hand, the limit | `tmux run-shell 'ulimit -n'` — the child inherits the server's limit. It fails once the server is exhausted |
| By hand, the count | `lsof -p $(tmux display-message -p '#{pid}') \| wc -l` — a close upper figure; it also counts a header and a few non-descriptor rows |

`launchctl limit maxfiles` and a shell's own `ulimit -n` are **not** readings of a running
server: the first is only the default a new terminal inherits, and a shell inside a pane has its
own, usually far higher, limit.

### What muxcode raises itself

`muxcode` calls `bus.RaiseOpenFileLimit` (`bus/rlimit.go`) as the first statement of `main()`, so
a tmux server **muxcode starts** does not inherit the shell's low soft limit.

| Question | Answer |
|----------|--------|
| What it sets | Its own soft `RLIMIT_NOFILE`, to the smaller of its current value and 65536 (`OpenFileLimitTarget`). "Current" is the value the Go runtime has already raised to the hard limit, clamped by any kernel cap (macOS `kern.maxfilesperproc`) — in effect min(hard limit, 65536) |
| Why an explicit call | Go raises its own soft limit at startup but restores the shell's original (256 on macOS) for every child it execs, unless the program calls `Setrlimit` itself. The call is made even when the current value already looks high — it is for the children |
| Why 65536, not the hard limit | Some hosts carry hard limits past a million, which slow programs that sweep every descriptor up to the limit |
| Privileges | None — raising a soft limit up to the hard limit needs no `sudo` |
| On failure | Ignored: children keep the shell's limit, and the warnings under [Reading it](#reading-it) report the result |

It does not reach two cases:

- **A hard limit that is itself too low** — the soft limit cannot pass it; raise it by the steps
  under [Raising it](#raising-it).
- **A server muxcode did not start** — one started by a bare `tmux` in a low-limit shell, or
  already running before this binary was installed, keeps the limit it started with; a session
  muxcode adds to it shares that limit. `build.sh` and `install.sh` warn about such a server, and
  stop it only when asked — see [Build and install warn about a low-limit server](#build-and-install-warn-about-a-low-limit-server).

Pinned by `TestRaiseOpenFileLimit_ChildInheritsRaisedLimit`, with
`TestRaiseOpenFileLimit_WithoutCallChildKeepsShellLimit` as the negative control: both re-exec
under a 256 soft limit and read what a child inherits.

### Raising it

| System | Open-file limit | Pty ceiling |
|--------|-----------------|-------------|
| macOS | `sudo launchctl limit maxfiles 65536 unlimited`, then open a new terminal | `sudo sysctl -w kern.tty.ptmx_max=999` |
| Linux | `nofile` in `/etc/security/limits.conf`, or `ulimit -n 65536` in the shell before it starts tmux | `/proc/sys/kernel/pty/max` |

**A running server keeps the limit it started with.** After raising the open-file limit, restart
the server from a shell that has the new limit: `tmux kill-server`, then relaunch. That closes
every session on that server. The other remedy needs no restart: close sessions you no longer
need. The pty ceiling takes effect without restarting anything.

`install.sh` reads the shell's soft and hard limits (`ulimit -Sn`, `ulimit -Hn`) in its "Editor
and multiplexer" step and compares each with 1024:

| Soft limit | Hard limit | What the installer prints |
|------------|------------|---------------------------|
| 1024 or more | any | An `ok` line: enough for several sessions on one tmux server |
| Below 1024 | 1024 or more | An `ok` line naming both limits and saying muxcode raises it for the tmux server it starts, plus a note that a server started by a plain `tmux` command still gets the low limit |
| Below 1024 | Below 1024 | A warning with the raise steps above (`sudo launchctl limit maxfiles …` on macOS, `nofile` on Linux), the restart step, and `muxcode session status` as the check |

`unlimited` counts as enough; a limit the shell cannot report counts as too low.

### Build and install warn about a low-limit server

A server already running under a low limit stays low whatever muxcode's own limit is. `build.sh`
and `install.sh` **warn** about it, and stop it only when you opt in with
`MUXCODE_RESTART_TMUX=1` — the next `muxcode` launch then starts one with the raised limit. The
restart is opt-in because it ends every session on the server, including ones attached from other
terminals. Both scripts source `scripts/lib/tmux-server-limit.sh` and call
`restart_low_limit_tmux_server`: `build.sh` after `make install` and before `upgrade-daemons`,
`install.sh` right after the limit check above.

| Variable | Default | Effect |
|----------|---------|--------|
| `MUXCODE_RESTART_TMUX` | (unset) | The literal `1` lets `build.sh` and `install.sh` stop a default tmux server whose open-file limit is below 1024. Any other value only warns. Never honoured from inside tmux |
| `MUXCODE_TMUX_RESTART_TIMEOUT` | `10` | Wall-clock deadline, in whole seconds, shared by every tmux call the check makes — the stop and its wait included. Accepts a positive integer; anything else — empty, `0`, a negative, a fraction, text — means 10, so a mistyped value never aborts a build under `set -euo pipefail` |
| `MUXCODE_SKIP_TMUX_RESTART` | (unset) | `1` skips the check entirely; for a caller that runs it itself |

The function reads the running default server's soft limit with
`tmux run-shell "ulimit -Sn > <file>"` and speaks only when it is below 1024
(`TMUX_SERVER_FILES_MIN`). Two details of that read:

- **The server's pid is read before the limit probe, and the stop goes ahead only if it is
  unchanged** (`kill_tmux_server <pid>`), so a replacement server that took over the socket in
  between is never signalled.
- **The probe file sits in a fresh `mktemp -d` directory under `/tmp`, not `$TMPDIR`** — its path
  is spliced into the command the server's shell runs, so it must be one the function chose; a
  path holding anything outside letters, digits and `/._-` is dropped and the check skipped.

Without the opt-in the server is left running and the warning names the sessions a restart would
end:

```
Warning: the tmux server's open-file limit is 256 (below 1024) — new panes fail once it runs out
  Restarting it ends every session on it: muxcode other
  To restart it, re-run from a terminal outside tmux with MUXCODE_RESTART_TMUX=1, then relaunch with muxcode
```

With `MUXCODE_RESTART_TMUX=1`, from outside tmux, the same first line is followed by:

```
Stopped the tmux server (MUXCODE_RESTART_TMUX=1); sessions ended: muxcode other
  Relaunch with muxcode — the server it starts gets the raised limit
```

It says and does nothing, in this order:

| Case | Why |
|------|-----|
| `MUXCODE_SKIP_TMUX_RESTART=1` | The caller runs the check itself. `install.sh` sets it on its `build.sh` call, whose output a spinner hides, then runs the check so the outcome is shown |
| `MUXCODE_SKIP_DAEMON_UPGRADE=1` | A sandboxed build. `scripts/test-install.sh` runs `install.sh` under `env -i`, which clears `$TMUX` while the user's real server stays reachable |
| No `tmux`, no server answers, or its limit is 1024 or more, `unlimited` or unreadable | Nothing to fix |
| The calling shell's hard limit is also below 1024 | A new server would be just as low — raise the hard limit first ([Raising it](#raising-it)) |

Past those, a low-limit server always gets the warning line, and is stopped only when both of
these hold:

| Condition | Otherwise |
|-----------|-----------|
| `MUXCODE_RESTART_TMUX=1` | The warning above, naming the sessions and the opt-in; the server survives |
| Run from outside tmux (`$TMUX` unset) | `Not restarting it from inside tmux, even with MUXCODE_RESTART_TMUX=1 — re-run from a terminal outside tmux`. The build agent runs `build.sh` in a session pane; a stop there ends every agent mid-build |

**One deadline covers every tmux call.** macOS has no `timeout(1)`, and a tmux client blocks for
as long as its server does not answer, so a wedged server could hang a build or install. Each
call runs in the background and is killed at a shared deadline, `MUXCODE_TMUX_RESTART_TIMEOUT`
seconds (default 10) from the start of the check — one budget for the whole check, not one per
call. What a timeout means depends on which side of the signal it falls:

| Deadline passes | Result | What is printed |
|-----------------|--------|-----------------|
| Before the signal — reading the pid, the limit or the session names | The check is skipped; the server is never signalled | `Warning: the tmux server did not answer within <N>s — skipped its open-file limit check` |
| At the pre-signal pid re-check, or the pid changed or the signal failed | Nothing was signalled | `Warning: did not stop the tmux server — it changed or stopped answering before the signal` |
| After the signal — the server is still answering, or stops answering without exiting | Shutdown unconfirmed; it is not signalled again | `Warning: signalled the tmux server but it was still running after <N>s — shutdown unconfirmed` |

The stop signals the server's pid (`#{pid}`, `SIGTERM`, then polling until that pid is no longer the server's — no server answers, or a
replacement with another pid does — or the deadline passes), not `tmux kill-server`: `config/tmux.conf` aliases `kill-server` to a
`confirm-before` prompt, which fails with no attached client. The function always returns 0 and
is safe under the caller's `set -euo pipefail` — a failure inside it, no server included, is
handled in place — so it never fails a build or an install. `install.sh` prints whatever it
reports under a `Running tmux server — open-file limit check` warning.

Covered by [`test-tmux-server-restart`](integration-tests.md#test-tmux-server-restart).

### The daemon's warning

| Variable | Default | Description |
|----------|---------|-------------|
| `MUXCODE_TMUX_FILES_WARN_PCT` | `85` | The share of the server's open-file limit, 1 to 100, at which the daemon opens a warning episode — before any pane fails. A value outside that range falls back to the default |

The check, its lifecycle rows and the alert to edit are described in
[Architecture → tmux exhaustion](architecture.md#tmux-exhaustion). The pty ceiling has no early
warning; it is reported when a pane first fails on it.

## Claude Code Permissions

The `config/settings.json` template includes pre-approved permissions for common CLI commands. These are merged into `~/.claude/settings.json` during `install.sh` so agents can run standard commands without triggering interactive approval prompts.

### Allowed commands

| Category | Commands |
|----------|----------|
| **MuxCode** | `muxcode` (including `atlassian` subcommand for Jira/Confluence), tmux capture/display |
| **Git (read-only)** | `branch`, `diff`, `log`, `show`, `stash list`, `status` |
| **Build/Test** | `go build/test/vet`, `pnpm install/build/lint/test`, `npx jest/cdk`, `pytest`, `ruff` |
| **AWS** | CloudFormation (`describe-stacks`, `list-stacks`), DynamoDB (`describe-table`, `get-item`, `query`, `scan`), EventBridge (`describe-rule`, `list-rules`, `list-targets`), Glue (`get-job`, `get-job-run`, `list-jobs`), Lambda (`get-function`, `invoke`, `list-functions`), CloudWatch Logs (`describe-log-groups`, `filter-log-events`, `get-log-events`, `tail`), S3 (`cp`, `ls`), SNS, SQS, SSM (`get-parameter`), Step Functions (`describe-execution`, `get-execution-history`, `list-executions`, `list-state-machines`, `start-execution`), STS (`get-caller-identity`), CDK (`diff`, `ls`, `synth`) |
| **GCP** | `gcloud` — App Engine (`app describe`, `app services list`), Compute (`instances list/describe`), Functions (`list`, `describe`, `logs read`), Cloud Run (`services list/describe`), Pub/Sub (`topics list/publish`, `subscriptions list`), Logging (`read`), Storage (`ls`, `cp`), SQL (`instances list/describe`), Projects (`list`, `describe`), Config (`list`, `get-value`). Also `gsutil ls/cp`. |
| **Azure** | `az` — Account (`show`), Resources (`list`, `show`), Groups (`list`, `show`), Functions (`functionapp list/show`), Web Apps (`webapp list/show`), Storage (`blob *`, `container list`), Service Bus (`queue/topic *`), SQL (`db list/show`), Key Vault (`secret show`), Monitoring (`log-analytics query`) |
| **Infrastructure** | Terraform (`plan`, `show`, `output`, `state list/show`), kubectl (`get`, `describe`, `logs`), Docker (`ps`, `logs`, `inspect`) |
| **Shell** | `ls`, `which`, `node --version`, `python3 --version` |

### Denied commands (blocked even if explicitly requested)

| Category | Commands |
|----------|----------|
| **Git** | `push --force`, `reset --hard` |
| **AWS** | `s3 rb` (delete bucket), `s3 rm` (delete objects) |
| **GCP** | `gcloud projects delete`, `gcloud storage rm`, `gsutil rm` |
| **Azure** | `az group delete`, `az resource delete`, `az storage blob delete`, `az storage container delete` |
| **Infrastructure** | `cdk destroy`, `terraform destroy`, `kubectl delete` |
| **Shell** | `rm -rf /` |

### Customizing permissions

Add project-specific permissions in `.claude/settings.local.json` (not committed). Add user-wide permissions in `~/.claude/settings.json`. The `install.sh` script merges the template into your existing settings without overwriting custom entries.

## Directory Structure

### Bus directory (per-session)

```
~/.local/state/muxcode/bus/muxcode-bus-{session}/     # = $MUXCODE_BUS_DIR
├── inbox/{role}.jsonl     # Per-agent message queues
├── launch/{role}.json     # Launch record: the agent's pid and the session it resumed, written just before the CLI is exec'd (MUX-241)
├── lock/{role}.lock       # Busy indicators
├── lock/{role}.stopped    # Agent health: auto-restart suppression marker
├── log.jsonl              # Activity log
├── proc.jsonl             # Background process entries
├── proc/{id}.log          # Per-process output logs
├── spawn.jsonl            # Spawned agent entries
├── cron.jsonl             # Scheduled task entries
├── cron-history.jsonl     # Cron execution history
├── subscriptions.jsonl    # Event subscription definitions
├── halted/{role}.json     # Halted marker: who halted the role and what was stopped; stands until the role is next given work (MUX-243)
├── halted/{role}.lock     # Lock shared by a halt of the role and the delivery of work to it
├── halted/{role}.ledger   # Delivery ledger: one "<id> <unix>" line per work request delivered to the role; a halt reads it, then empties it
├── halted/withdrawn/{id}  # One marker per request a halt removed; a task created for it later is born withdrawn
├── frozen-attempts.json   # Frozen-agent watchdog: recoveries in the last hour and gave-up flags per role, and undelivered alerts (MUX-241)
├── tmux-exhaustion.json   # Open tmux exhaustion episodes, one per ceiling (MUX-254)
├── tmux-exhaustion.lock   # Lock serializing updates to the file above
├── webhook.pid            # Webhook server PID file (port:pid)
└── watcher.keepalive      # Unix timestamp updated each daemon poll loop
```

Created by `muxcode init`. Removed when the session closes, by the global tmux `session-closed[184]` hook the launcher installs (`muxcode cleanup --session <name>`), once the session's daemon and harness have been reaped — since MUX-184; before it the hook never fired and the directory outlived its session. See [`muxcode cleanup`](agent-bus.md#muxcode-cleanup).

**Location** ([MUX-208](requirements/completed/MUX-208-durable-bus-state-in-tmp-deleted-by-macos-tmp-cleaner.md)).
The bus directory is `BusDirBase()/muxcode-bus-{session}` (`bus/config.go`):

| Order | Base | Notes |
|-------|------|-------|
| 1 | Test override (`SetBusDirBase`) | Go tests only |
| 2 | `MUXCODE_BUS_BASE` | Must be absolute |
| 3 | `$XDG_STATE_HOME/muxcode/bus` | When `XDG_STATE_HOME` is absolute |
| 4 | `~/.local/state/muxcode/bus` | The default |

It is **never `/tmp`**, and an unresolvable home panics rather than fall back there. macOS runs
`tmp_cleaner` daily at 00:00 and deletes any `/tmp` file whose atime, mtime and ctime are all more
than three days old; APFS does not advance atime on reads, so a file written once and only read
afterwards goes — a graph run parked on a `wait_human` gate lost its `graph.json` that way.

| How to find it | Use |
|----------------|-----|
| `$MUXCODE_BUS_DIR` | Inside any pane, hook or daemon muxcode launched |
| `muxcode bus-dir [session]` | Anywhere else. Prints the resolved directory; the session defaults to `$BUS_SESSION`; exit 2 with neither |
| `scripts/lib/muxcode-bus-dir.sh` | Integration scripts: `muxcode_bus_dir <bin> <session>`, which refuses a non-absolute answer so an old binary never yields an empty path |

`scripts/muxcode-daemon-monitor.sh` reads `$MUXCODE_BUS_DIR`, else `muxcode bus-dir`, and exits 1
rather than fall back to `/tmp`.

`MUXCODE_BUS_DIR` alone does not make a later process agree: muxcode recomputes the directory from
its inputs. So the launcher and the daemon also write `MUXCODE_BUS_BASE` and `XDG_STATE_HOME` into
the tmux session environment (`ExportBusBaseEnv`, `bus/config.go`). A pane created later then
resolves the same bus directory as the process that launched the session.

#### What panes receive

([MUX-237](requirements/completed/MUX-237-blank-xdg-state-home-makes-neovim-write-state-into-the-working-directory.md).)
Each key is always written, never removed: a stale value already in the session would otherwise
override the launcher's resolution, removing a session key exposes the tmux server's global value,
and `new-session -e` cannot remove a key at all.

| Key | Launching process has an absolute value | Unset, empty or relative |
|-----|-----------------------------------------|--------------------------|
| `MUXCODE_BUS_BASE` | That value | Set to empty. Only muxcode reads it, and it ignores a non-absolute value |
| `XDG_STATE_HOME` | That value, unchanged | The resolved state base, `$HOME/.local/state` (`stateBase`) — **never empty**. Left out only when no home resolves, where resolving the state directory panics anyway |

`XDG_STATE_HOME` is never set to empty because other programs read it. Neovim treats an empty value
as a relative path: `stdpath("state")` becomes `nvim` — or `muxcode` for the managed editor
(`NVIM_APPNAME=muxcode`) — so its shada file, `nvim.log`, swap files and persistent undo files
(`config/nvim/init.lua` sets `undofile`) were written under whatever directory the pane was in.

| Road | When | Reaches |
|------|------|---------|
| `tmux new-session -e` (`busBaseEnvArgs`) | Session creation | The first window |
| `tmux set-environment` (`ExportBusBaseEnv`) | Session launch | Every later window, split and spawn worker pane |
| `ExportSessionBusEnv` | Every daemon start | A running session: `MUXCODE_BUS_DIR` and both keys are rewritten, so an install corrects them |

**A pane keeps the environment it started with.** An install reaches new panes once the session's
daemon restarts on the new binary — `muxcode upgrade-daemons`, which `./build.sh` runs and which
attaching to a running session runs for that session. Panes already open keep the old value until
they are relaunched (or the session is). To check a pane:

```bash
printf '[%s]\n' "${XDG_STATE_HOME-unset}"   # [] = set and empty: this pane is affected
```

**If you ran a muxcode older than this fix** with `XDG_STATE_HOME` unset in your shell — the default
on macOS and most Linux setups — Neovim state was written into the repositories your panes worked
in:

| Step | What to do |
|------|------------|
| Find it | Untracked `nvim/` and `muxcode/` directories at the root of any repository opened in a muxcode pane, holding `shada/`, `undo/`, `swap/`, `lazy/` or `nvim.log`. `git status --ignored` and `git clean -n` list them |
| Inspect before deleting | An undo file can hold the text of the file it belongs to, and is named for that file's full path — `undo/%Users%<user>%.aws%credentials` is an undo file for your AWS credentials. Never commit these directories |
| Delete | Remove the directories by hand. muxcode does not delete them for you |
| Tidy | Remove any `/muxcode/` or `/nvim/` line you added to `.git/info/exclude` to hide them |

On a binary without the fix, `export XDG_STATE_HOME="$HOME/.local/state"` in your shell profile,
before launching muxcode, avoids it.

**Migration from `/tmp`.** A session whose state is still in `/tmp/muxcode-bus-{session}` is moved,
not abandoned (`MigrateLegacyBusDir`, `bus/busdir_migrate.go`):

| Case | Result |
|------|--------|
| Legacy directory exists, new one does not | Moved under a flock — `os.Rename`, or across devices a copy into a hidden staging directory that is then renamed into place, so the destination never exists half-copied. One `bus-dir-migrated` lifecycle row |
| Both exist | The new one wins; the legacy directory is left for you, with a `bus-dir-conflict` row (session launch and daemon start only) |
| The move fails | `bus-dir-migrate-failed`, and the launch or daemon stops — no empty replacement bus is created |

It runs on three roads: the first time a process resolves a session's bus directory (default base
only, never in tests), session launch, and daemon start. An agent already running when the binary is
installed keeps working: its pane gets `MUXCODE_BUS_DIR` on its next relaunch, and until then
everything that reads the variable falls back to `muxcode bus-dir`.

**Also under the state directory:** spawn worktrees, at `~/.local/state/muxcode/spawn/{session}`
(previously `os.TempDir()`).

**Still in `/tmp`, deliberately** — each is rewritten constantly or is a cache:

| Path | What |
|------|------|
| `/tmp/muxcode-analyze-{session}.trigger` | Analyze trigger, rewritten on every edit |
| `/tmp/muxcode-preview-{session}.tmp` | Diff preview temp file |
| `/tmp/muxcode-cache-<uid>/` | Codex package caches ([MUX-160](requirements/completed/MUX-160-tmp-go-cache-leak-unclearable-pressure.md)) |

Stale cleanup scans the bus base, plus `/tmp` on the default base (preview files, triggers, legacy
buses not yet migrated) and the spawn root; the disk-pressure footprint counts the bus base and still
measures `/tmp` for the caches. The Codex writable roots include the bus base, and Claude permission
profiles carry a `Read()` rule for the resolved base in place of the old `/tmp` rules.

### Persistent (per-project)

```
.muxcode/memory/
├── shared.md              # Cross-agent shared learnings (active, today)
├── {role}.md              # Per-agent learnings (active, today)
└── {role}/                # Daily archives (lazy rotation)
    └── YYYY-MM-DD.md      # Archived memory for that date (30-day retention)
```

Created on first `muxcode init` in the project directory.

### User Config

```
~/.config/muxcode/
├── config                 # User global config
├── settings.json          # Claude Code hooks template
├── tmux.conf              # Tmux snippet to source
├── nvim/                  # Neovim config (loaded via NVIM_APPNAME=muxcode)
│   ├── init.lua           # Full lazy.nvim config (Dracula, treesitter, render-markdown, telescope)
│   ├── plugin/            # Auto-loaded plugins
│   │   └── startscreen.lua  # MuxCode start screen
│   ├── lua/user/          # User extensions (not overwritten by install)
│   │   └── plugins.lua    # Additional lazy.nvim plugin specs (optional)
│   └── after/plugin/      # User overrides (not overwritten by install)
├── agents/                # User global agent definitions
│   ├── code-editor.md
│   ├── code-builder.md
│   └── ...
├── skills/                # User global skill definitions
│   └── ...
├── memory/                # Global (cross-session) memory
│   ├── shared.md          # Universal shared learnings
│   ├── {role}.md          # Universal per-role learnings
│   └── {role}/            # Daily archives (same rotation as project)
│       └── YYYY-MM-DD.md
└── context.d/             # User global context files
    ├── shared/            # Applied to all roles
    └── {role}/            # Role-specific context
```

## Session-Start Initialization

On session launch, before any agent starts, `LaunchSession` runs `InitProjectFiles` (`bus/project_init.go`) on the result of `DetectProject` and creates whichever of three files is missing ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md), user decisions 1, 2 and 5):

| File | Content | Withheld when |
|------|---------|---------------|
| `.muxcode/config` | `MUXCODE_BUILD_PATTERNS`, `MUXCODE_BUILD_PRECHECK_PATTERNS`, `MUXCODE_TEST_PATTERNS`, `MUXCODE_TEST_PRECHECK_PATTERNS` for the detected project types; the header names the detected **types** only, never a repository path | `MUXCODE_CONFIG` names a file — muxcode would read that file instead, so a project config would be ignored. A home config is no reason: the project file layers over it ([Config File](#config-file)) |
| `.claude/settings.json` | Read-only toolchain queries only (`swift --version`, `swift package describe`, `xcrun simctl list`, `go version`, `go env`, …) — edit is the one role that consults Claude permissions, and its guard refuses builds and tests | — |
| `CLAUDE.md` | A stub naming the detected build and test conventions | `.claude/CLAUDE.md` exists — Claude reads either |

Rules: it **never overwrites** — every file is created `O_EXCL`, so an existing file or a symlink at the path (even a dangling one) is left alone; it runs **no git command**, so created files stay untracked for the user to review and commit; nothing is written when nothing is detected. The generated config names detected types only, never repository paths, because a path holding a newline would write an active config line. It logs what happened (`announceProjectInit`): a `project-init-skipped` lifecycle row with the reasons whenever anything was withheld, and — only when something was created — a `project-init` row (`created <files> (untracked)`) plus a `project-init` request to edit naming the new files and, on a partial creation, what was not created and why. A launch that creates nothing sends no notice: a skip repeats on every launch, so it is logged, not sent. The launcher also reloads the shell config **after** the project is picked (`ReloadShellConfig` retracts the pre-picker load's file-derived values so they do not outrank the chosen project's file, and `projectLauncherConfig` rebuilds the launcher config), so a project's `MUXCODE_WINDOWS`, `ROLE_MAP`, `EDITOR` and `SHELL_INIT` apply — before 2026-11-02 the config built before project selection was the one used. **On demand:** `muxcode context init [DIR]` re-runs the same road outside a launch — `InitSessionProject` (`bus/project_init.go`), the one call the launcher makes: detect, create what is missing, announce to the current `BUS_SESSION` — and prints `created <path>` (project-relative) per file written, `skipped <path>: <reason>` only for a file withheld (`MUXCODE_CONFIG`, a write error — an existing file is silent), or `nothing to create` ([Agent Bus CLI](agent-bus.md#muxcode-context)); it is how `scripts/test-xcode-compat.sh` exercises init without launching a session. Pinned by `project_init_test.go` (creation from detection, byte-identical negative control, partial fill, withhold under `MUXCODE_CONFIG`, layering over a home config, nothing-detected, notice and lifecycle rows) and `TestProjectLauncherConfig_ReflectsChosenProject`.

## Per-Project Config

Create a `.muxcode/config` file in your project root for project-specific settings:

```bash
# .muxcode/config
MUXCODE_SHELL_INIT="source .venv/bin/activate"
MUXCODE_BUILD_PATTERNS="./build.sh|make"
MUXCODE_TEST_PATTERNS="./test.sh|go test"
```

It is layered over `~/.config/muxcode/config` key by key (see [Config File](#config-file)), so a project file that sets only the build and test patterns leaves the global provider, model and credential settings in force. When a session launches in a project that has no `.muxcode/config`, muxcode creates one from project detection with the detected build, test and precheck patterns — alongside a missing `.claude/settings.json` and `CLAUDE.md` stub — and leaves it untracked for review (`InitProjectFiles`, [MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)); it never overwrites an existing file, and it writes no project config while `MUXCODE_CONFIG` names a file, since that file would be read instead.

## Example Configurations

### Python Project

```bash
MUXCODE_SHELL_INIT="source .venv/bin/activate"
MUXCODE_BUILD_PATTERNS="./build.sh|pip install|python setup.py"
MUXCODE_TEST_PATTERNS="pytest|python -m pytest"
MUXCODE_ROUTE_RULES="test=test .py=build"
```

### Rust Project

```bash
MUXCODE_BUILD_PATTERNS="cargo build|cargo check"
MUXCODE_TEST_PATTERNS="cargo test|cargo bench"
MUXCODE_ROUTE_RULES="test=test .rs=build Cargo.toml=build"
```

### Minimal Setup (No Deploy/Run)

```bash
MUXCODE_WINDOWS="edit build test review commit"
```

### Custom Window Names

```bash
MUXCODE_WINDOWS="code compile verify review ship exec git logs dash"
MUXCODE_ROLE_MAP="code=edit compile=build verify=test ship=deploy exec=run git=commit logs=watch dash=status"
```
