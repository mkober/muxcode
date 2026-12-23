# MuxCode

Multi-agent coding environment built on tmux, Neovim, and Claude Code. Each agent runs in its own tmux window, coordinated through a file-based message bus.

This file holds the rules every agent needs on every turn. Mechanism, incident history and reference detail live in `docs/` — each entry below links to it.

## Tech stack

| Layer | Technology |
|-------|------------|
| Launcher | Go (single `muxcode` binary) |
| Hooks | Bash |
| Bus binary | Go 1.22 (stdlib only, no external deps) |
| Agent definitions | Markdown with YAML frontmatter |
| Terminal multiplexer | tmux >= 3.0 |
| Editor | Neovim |
| AI CLI | Claude Code (`claude`) |

## Directory structure

```
scripts/                      # Hook scripts, utility scripts, pollers
agents/                       # Default agent definition files (.md)
agents/harness/               # Simplified agent definitions for local LLM harness
skills/                       # Default skill definition files (.md)
config/                       # settings.json, tmux.conf, nvim/ (managed nvim config)
config/nvim/                  # Neovim config loaded via NVIM_APPNAME=muxcode
├── init.lua                  # Full lazy.nvim config (Dracula, treesitter, render-markdown, telescope)
└── plugin/startscreen.lua    # MuxCode start screen (logo, agents, shortcuts)
docs/                         # Documentation
tools/muxcode/                # Go module — the bus binary
├── bus/                      # Core library
├── cmd/                      # Subcommand handlers
├── daemon/                   # Bus daemon — inbox poller + trigger file monitor
├── tui/                      # Dracula-themed dashboard TUI
└── main.go                   # Entry point
tools/muxcode-llm-harness/    # Go module — standalone local LLM harness
├── harness/                  # Core library
└── main.go                   # Entry point
```

## Build, test, install

| Command | What it does |
|---------|-------------|
| `./build.sh` | `make install`, then `muxcode upgrade-daemons` so running session daemons re-exec the new binary |
| `muxcode upgrade-daemons [--dry-run] [--force] [--session <name>]` | Restart running daemons/monitors on the installed binary; version-aware, skips a matching build unless `--force`. Also runs when `muxcode <dir>` attaches to a running session. Exits 1 with `daemon-upgrade-failed` when a restart cannot be proved. [Detail](docs/agent-bus.md#muxcode-upgrade-daemons) |
| `muxcode upgrade [--check] [--force] [--json]` | Self-upgrade from the latest GitHub release: check, download, build, install, verify, restart daemons, reload tmux. `--check` exits 0 / 10 newer / 1. [Detail](docs/agent-bus.md#muxcode-upgrade) |
| `./test.sh` | `go vet` then `go test -v` in every module under `tools/`; always ends with an `=== Summary ===` naming each module's result, the failing tests and the log path (`$MUXCODE_TEST_LOG_DIR`). Exit 0 only when every module passed. [Detail](docs/integration-tests.md#the-unit-suite-testsh) |
| `muxcode version [--json] [--at-least vX.Y.Z]` | Stamped identity; `--at-least` exits 0 / 1 older / 2 uncomparable dev build. [Detail](docs/agent-bus.md#muxcode-version) |
| `make build` / `make install` / `make clean` | Build to `bin/muxcode`; install binary to `~/.local/bin/` and agents, skills, configs to `~/.config/muxcode/`; remove `bin/`. [Detail](docs/configuration.md#build-and-install) |
| `./install.sh` | First-time setup — checks prereqs, builds, configures tmux and Claude Code hooks |
| Releases | Every merged PR cuts a patch release (`auto-release.yml`) unless labelled `skip-changelog`; a `v*` tag push runs `release.yml`. Manual tagging is user-approved, via the commit agent. [Detail](docs/configuration.md#releases) |
| `bash scripts/release-labels.sh` | Creates the release labels — a GitHub mutation, so route it through the commit agent |
| `bash scripts/test-all.sh [filter]` | Every `scripts/test-*.sh` serially; exit 1 if any fail **or** any script changed the checkout. Skips live-session scripts unless `MUXCODE_TEST_LIVE=1`. The `60-integration-suite` graph's command. [Detail](docs/integration-tests.md#running-every-script-bash-scriptstest-allsh-filter) |
| `bash scripts/test-*.sh` | One integration test per feature, each with a coverage floor. **Catalog and rules: [docs/integration-tests.md](docs/integration-tests.md)** — read a script's entry there (`#test-<name>`) or its header before running it |

Integration-script rules (full list in [Rules every script follows](docs/integration-tests.md#rules-every-script-follows)):

- Hermetic unless listed as [live-session](docs/integration-tests.md#live-session-scripts); nothing a script runs writes into the checkout (MUX-236) — panes start in the work dir, renderers run from a copy of the tree.
- A script that starts tmux uses a private server: source `scripts/lib/private-tmux.sh`, call `private_tmux_init "$WORK/tmux"` before arming any trap, and `private_tmux_kill` in cleanup — never `tmux kill-server` (MUX-233, MUX-235). Keep work dirs under `/tmp`, not `$TMPDIR`: macOS's 104-byte socket path limit ([detail](docs/integration-tests.md#private-tmux-socket-length-2026-12-04)).
- Every script carries a coverage floor; when a check is removed, lower the floor in the same change.
- Assert the binary with `require_muxcode_version` (`scripts/lib/muxcode-version.sh`); a script whose graph workers must run the binary under test calls `scratch_bin_first`.
- A new script gets its entry in `docs/integration-tests.md` (via plan), not here.

Both Go modules have **no external dependencies** (stdlib only).

## Code conventions

### Go (bus binary & harness)

- PascalCase for exported identifiers, camelCase for unexported
- Stdlib only — no third-party imports
- Tests in `*_test.go` files, same package (not `_test` suffix)
- **Bus directory**: `$XDG_STATE_HOME/muxcode/bus/muxcode-bus-{session}/` (`BusDir` in `bus/config.go`), never `/tmp` — macOS deletes files there after three days (MUX-208). Scripts read `muxcode bus-dir` or `MUXCODE_BUS_DIR`, never compute the path. The tmux session's `XDG_STATE_HOME` is always written absolute, never empty (MUX-237). The session **name** is its identity; session existence is checked by exact match (`=<name>`) through `bus.CheckSession` (MUX-231). [Detail](docs/configuration.md)
- **Project memory**: `ProjectMemoryDir` (`bus/config.go`, MUX-223) — an absolute `BUS_MEMORY_DIR`, else `.muxcode/memory` at the main checkout's root (a worktree shares it), else `ErrNoMemoryRoot`: writes fail naming `BUS_MEMORY_DIR`, reads return global memory only. Never relative to the working directory.
- **Never remove or weaken a control test** (MUX-244): a control proves the other tests can fail. Tag one with `// muxcode:control` (Go doc comment) or `# muxcode:control <label>` (a script section; a divider header naming a "negative control" counts). Review runs `bash scripts/check-control-removal.sh`, and a removed or changed tagged control is a must-fix unless the diff adds a tagged replacement. [Detail](docs/integration-tests.md#control-tests)
- **No test may bind a socket** — use `newPipeServer`, never `httptest.NewServer`; production code takes an optional `*http.Client` as the seam. A sandboxed agent cannot listen. Enforced by `TestNoTestBindsASocket` in each module (MUX-238).

### Bash (hooks & utility scripts)

- `set -euo pipefail` for build/test/install scripts (`build.sh`, `test.sh`, `install.sh`)
- Hooks do NOT use `set -e` — they exit gracefully on errors
- 2-space indentation
- `snake_case` for functions, `UPPER_CASE` for environment variables
- JSON parsing: `jq` primary, `python3` fallback

**Editing pitfalls:**

- **Vim `sil!` in pipe chains**: `sil!` suppresses only the command immediately after it — every command needs its own prefix (`sil! cmd1 | sil! cmd2`), or an E35 "Press ENTER" prompt breaks the rest.
- **Diff preview jump-to-line**: a separate `tmux send-keys` after a 150ms sleep, using `norm! {LINE}Gzz`, not `:N` — only `norm!` syncs scrollbind.
- **Process substitution in tool profiles**: `Bash(diff *)` does NOT match `diff <(...)` — it needs an explicit `Bash(diff <(*)`.
- **tmux send-keys text + Enter**: two separate calls ~100ms apart. Claude's TUI drops an Enter arriving in the same pty write as its text.
- **tmux send-keys Escape before a payload**: route it through `bus.TmuxDismissOverlay` (Escape → gap → `C-e` absorber → gap), never adjacent to text — a bare `ESC` fuses with the next byte into a Meta chord and eats it (MUX-163).

### Agent definitions

- YAML frontmatter with `description:` field (extracted by `ExtractFrontmatter()` in `bus/launch.go`)
- kebab-case filenames (e.g. `code-editor.md`, `git-manager.md`, `dev-server.md`)
- Role-to-filename mapping in `AgentFileName()` in `bus/launch.go`

### Documentation

- 2-space indentation in markdown
- Title Case for H1, Sentence case for H2+
- Prefer tables and code blocks over prose
- Cross-link docs with relative paths (e.g. `docs/architecture.md`)
- When updating docs, augment existing content — don't rewrite or reorganize
- Feature requirements live in `docs/requirements/` — completed specs in `completed/`, in-progress drafts in `drafts/`, planned/parked specs in `backlog/` (indexed by [`backlog/backlog.md`](docs/requirements/backlog/backlog.md))
- Each backlog spec carries a stable id from the backlog index, used in its filename, branch (`<id>-<slug>`), issue and PR titles
- **Integration test phase required**: every requirements doc MUST end with an integration test phase containing either automatable checkbox steps (`- [ ] Reload build+test agents → verify config changed`) or a step to create `scripts/test-{feature}.sh`. It validates end-to-end behaviour, not just units.
- **Keep this file lean**: a new rule gets one or two lines here and a link; its mechanism and incident history go in `docs/`.

### Permissions (`.claude/settings.local.json`)

- **No hardcoded user paths**: this is open source — never add absolute paths carrying a username or home directory. Use relative (`tools/muxcode/...`) or generic (`~/.config/muxcode/...`) forms.
- User-specific `Read()` permissions for external dirs (nvim plugins, dotfiles, etc.) belong in the user's global `~/.claude/settings.json`, not in the project-local file.

## Key constraints

### Roles and authority

- **Edit agent delegation**: edit never runs build, test, deploy, dev servers, API requests, log tailing, AWS commands, git (even `git status`) or `gh` — everything goes through the bus, enforced by `muxcode hook guard`. Routing: **serve** dev servers; **run** AWS and ad-hoc scripts (`scripts/test-*.sh`); **watch** log tailing; **api** API testing; **commit** git and PR reads (`pr-read`); **plan** all `docs/**/*.md` (`CheckDocFileGuard`) and Jira/Confluence. Root `CLAUDE.md`/`README.md` stay editable. [Detail](docs/architecture.md#edit-agent-delegation)
- **Atlassian authority**: reads open to every role; writes plan-only (`CheckAtlassianAuthority`), and only on the user's own request — typed to plan, relayed from edit, or a gate-approved graph dispatch verified at the send (`CheckTrackerWriteForMessage`, MUX-181) — in a graph with a `tracker_consent` gate, by the run's tracker grant alone (MUX-256). Edit is the consent boundary, plan the write boundary. [Detail](docs/architecture.md#atlassian-write-authority)
- **Plan agent scope**: plan writes only `docs/`, `CLAUDE.md` and `README.md`. It owns GitHub issues on the Atlassian terms (`gh issue …`, a single unchained statement), with one standing exception: filing a defect spec finds or creates its issue. Hosts **research** via mode cycling. [Detail](docs/architecture.md#documentation-update-edit--plan)
- **User-initiated commits**: commits, pushes and PRs are never auto-triggered; the chain stops at review. No micro-commits. `LaunchSession` installs a `commit-msg` hook stripping `Co-authored-by` trailers; commit delegation is blocked while any agent is busy or holds a pending inbox (`--force` bypasses). [Detail](docs/architecture.md#commit-policy)
- **Provider/model changes are user-approved only**: never `reload --cli/--model` without explicit approval, not even as recovery. A same-provider `muxcode reload <role>` is fine, but ask before restarting an agent the user is watching. [Detail](docs/architecture.md#provider-and-model-changes-are-user-approved-only)
- **Auto agent startup is reason-gated**: only `--reason user` seeds the auto agent's Jira story search; any other or omitted reason restores context and idles (MUX-141). [Detail](docs/agents.md#autonomous-agent-agent)

### Guards (`muxcode hook guard`, PreToolUse)

- **Evidence guard**: build, test and deploy may not bundle a build/test/deploy statement with anything else (acks, `;`/`&&` chains, pipes) — a bundled call writes no history row and fires no chain. A denial on an in-flight request is re-driven once with the reason, then alerted (MUX-190). [Detail](docs/hooks.md#hook-guard-edit-guard)
- **History files**: no role may write a `*-history.jsonl` by any shell road; `hook` rows count only when corroborated by the provider's own transcript (MUX-185). [Detail](docs/hooks.md#hook-guard-edit-guard)
- **Never-author guard**: build, test and review never write source in the checkout — file tools and shell writers alike (`CheckSourceWriteGuard`, `role-write-refused`, MUX-157). [Detail](docs/hooks.md#hook-guard-edit-guard)
- **Inbox-listener guard**: `muxcode inbox --poll`/`--loop` must be the bare, lone statement of its call — never `nohup`, `&`, a redirect or a pipe. [Detail](docs/hooks.md#hook-guard-edit-guard)
- **Injection guard**: every typed injection captures the pane first; a bare shell prompt is refused (`injection-refused`), and Codex trust/update prompts are answered safely before deferring. Integration-script panes that receive injections must look like an agent (a `❯` stand-in). [Detail](docs/agents.md#message-delivery-and-receipts)

### Chains and providers

- **Hook-driven chains**: build→test→review and deploy→run→watch fire from exit codes where `provider.SupportsHooks()` (Claude; Codex on the hook road); others get prompt chain instructions. A passing test precheck (`go vet`) fires nothing; an unfinished (backgrounded) call writes no row (`chain-withheld`); a test success needs an open request behind it and one request stands behind at most one review (MUX-213, MUX-216). [Detail](docs/hooks.md#build-test-review-chain)
- **Provider capabilities are three questions**: `SupportsHooks()`, `SelfPollsInbox()` (Claude only), `PaneIsEvidence()`; `IsClaudeTUI()` for TUI identity. [Detail](docs/hooks.md#codex-hooks)
- **Conditional chains**: `ChainAction.Conditions` (22 types; first match wins). `output_token` is the graph sentinel test — a whole, un-negated word. The freshness pair (`branch_behind`, `upstream_touches_spec_files`, MUX-166) parks a stale branch at `sync-gate`. [Detail](docs/hooks.md#conditional-chains)
- **Codex CLI sandbox**: Codex roles launch with no sandbox (`danger-full-access`) by default, the user's decision of 2026-11-02; `MUXCODE_CODEX_SANDBOX=workspace-write` restores it, with per-role roots and network grants. Commit, deploy, run and serve stay on Claude. A running agent keeps its launch sandbox until the daemon's watchdog reloads it. [Detail](docs/architecture.md#codex-cli-agent-flow)
- **Default providers and models**: `roleDefaultCLI` puts build, test, watch, review, analyze and research on Codex (Claude when no `codex` is on PATH) and every other role on Claude; OpenCode and `local` are opt-in only. Codex models: review `gpt-6.2-astra`, build/test/watch `gpt-6.1-terra`, the rest `gpt-6.2-sol`. Claude models: plan/auto `claude-fable-5-2`, edit `claude-opus-5-5`. A fresh launch offers `codex login` when a session role needs Codex and it is signed out (`EnsureCodexSignIn`); it never changes a provider. [Detail](docs/configuration.md#codex-sign-in-at-launch)
- **Antigravity CLI (`agy`) and Gemini CLI (`gemini`)** (MUX-017): opt-in providers only, never a role default — `MUXCODE_{ROLE}_CLI=agy|gemini`. Both run on hooks (`.agents/hooks.json`, `.gemini/settings.json`) with the guard as the tool boundary; `agy` signs in with `agy login`, `gemini` needs `GEMINI_API_KEY`. An `agy` history row is witnessed by its transcript step; a `gemini` row is evidence of last resort. [Detail](docs/architecture.md#antigravity-and-gemini-cli-agent-flow)
- **Hot reload**: `muxcode reload <role>... [--cli] [--model] [--compact]`; `--all` excludes edit/auto; operator restart is `prefix + b` → Restart Agents. [Detail](docs/agent-bus.md#muxcode-reload)
- **Session-start init**: `LaunchSession` creates any missing `.muxcode/config`, `.claude/settings.json` and `CLAUDE.md` stub for a detected project, untracked and never overwriting (MUX-207). [Detail](docs/configuration.md#session-start-initialization)

### Messaging and delivery

- **Delegation message hygiene**: sends are short, single-line and intent-level; long content goes by reference (`--payload-file <path>` or `-` for stdin). An inline payload past 500 characters or with a newline prints a `!!` warning but **was sent** — never re-send it. Re-requests must state what changed. [Detail](docs/agent-bus.md#muxcode-send)
- **Edit inbox**: `--wait` blocks (degrading to a tracked task after `MUXCODE_WAIT_DEGRADE_SECS`, 90 — not a failure); `--track` returns at once and the daemon wakes the sender. Never scrape a pane for a result. [Detail](docs/architecture.md#edit-inbox-polling---wait)
- **Keep agents deliverable**: never run a blocking command (`gh pr checks --watch`, `tail -f`) in an agent's own pane — route it to **watch** or a background `muxcode proc`; the hook guard warns on one, without denying (`guard-warned`, MUX-241). Stuck at the prompt → `muxcode deliver <role> [--force]`; a dead Claude agent → `muxcode resume <role>`; a Claude TUI ignoring keystrokes → `muxcode kill <role>`; to stop an agent's work and keep the agent → `muxcode halt <role>` (user or edit only, MUX-243): its tasks, inbox and running turn are stopped, no relaunch resurrects them, and a halted graph dispatch parks its run at a gate. [Detail](docs/agent-bus.md#muxcode-deliver), [halt](docs/agent-bus.md#muxcode-halt)
- **Delivery acknowledgement** (default on): receipts, not pane scrapes, prove delivery; `hasReceipt()` is `AckedAt > 0` or responded. A Claude agent's `muxcode inbox --poll --loop` listener only waits — it names what is waiting and never consumes or receipts; the agent's own `muxcode inbox` reads and writes the receipt (MUX-255). `diagnose` reports `rescued-unanswered` for a request the idle rescue retried or gave up on while the inbox reads 0. [Detail](docs/architecture.md#delivery-receipts-delivery-acknowledgement)
- **Agent notifications and wake-up**: idle agents with actionable messages are woken every 5 s; a role nothing can read for is not notified (`notify-no-consumer`, MUX-180); every inbox is capped at 50. Self-addressed messages are dropped at `Send`. [Detail](docs/architecture.md#notification-flow)
- **Auto-CC**: messages from build/test/review/deploy to non-edit agents are copied to edit; chain and subscription messages use `SendNoCC()`. [Detail](docs/architecture.md#auto-cc)
- **Loop brakes**: identical non-edit request relays are suppressed after 4 in 300 s; an identical response on the same route is refused on its first repeat (MUX-175). [Detail](docs/architecture.md#loop-detection-and-the-two-brakes)
- **Daemon identity**: the daemon's bus identity is `daemon`, normalized to `edit` for replies. [Detail](docs/architecture.md#daemon-identity)
- **Auto-clear between tasks**: off by default (`MUXCODE_AUTO_CLEAR_ROLES`); never edit or auto. [Detail](docs/architecture.md#auto-clear-between-tasks)

### Graphs and specs

- **Graph orchestration**: `muxcode graph run|validate|status|cancel|retry|approve` — a DAG over the bus with fan-out, joins, conditions, capped loops and `wait_human` gates. A commit or tracker-write node must sit behind a gate whose approval is attributable and audited; a review node must have a failure edge. A failed run sends edit one `graph-failed` request naming the node and the retry command. [Detail](docs/architecture.md#graph-orchestration-control-plane), [CLI](docs/agent-bus.md#muxcode-graph), [runtime notes](docs/agent-bus.md#graph-runtime-notes)
- **Graph nodes** (`"type": "graph"`, `"graph": "<template>"`) start another graph as a linked child run and finish on the hand-off — they do not wait for it. The child template is frozen into the parent at launch; the child inherits the parent's creator, never its gate auto-approval; a graph that would start itself is refused (`bus/graph_child.go`).
- **`15-story-to-pr <branch>`**: gated main rebase and story-branch checkout, Jira read, requirements doc at `drafts/<branch>.md` set active, the run's tracker consent and Jira sync, then a graph node starts `50-spec-to-pr`.
- **Graphs keep the tracker in step** (MUX-256): every story-working template (10, 15, 50, 80, 90, 110) resolves its tracker items, then asks one `tracker_consent` gate per run; its approval records an audited grant (`tracker-grant.json`, `bus/tracker_grant.go`) that releases every later tracker write naming those items — story status, description, comments, one subtask per phase, epic comments (an epic is never closed), the GitHub issue — and the run's one failure/parked notice. A grant never releases a commit; an untracked run passes its consent unasked; a child run inherits its parent's grant only for the same story. `55` asks one launch consent scoped to the active defect's tracking issue (`defect-issues`); `--auto-approve` is that consent.
- **`55-defect-backlog-loop`** works the backlog's ranked defects one by one, one `ship-gate` each. A defect found during a run is **fixed in that run, never filed** — the loop works the backlog down, it does not grow it. Workers verify through the run agent's integration script, never `go test`.
- **`57-epic-story-loop <EPIC-KEY>`** (MUX-258) works an epic's assigned stories the same way on one tracker consent and one `run-gate`, with no per-story gate: rank order, an In Progress story first, a story's existing branch adopted or a new one created off `main`; a dirty tree stops a fresh launch, nothing is stashed. On a retry the run's own uncommitted work passes — plan's doc writes and the paths a worker's own tool calls named and changed (`own-writes.jsonl`) — and a file it cannot attribute parks at `tree-gate` (adopt or cancel, never auto-approved); the user's own retry on the same branch and spec keeps `run-gate`'s approval (MUX-268, `bus/graph_retry_own_work.go`). Each stage names `story=${active_story}` (the key starting the active doc's filename), never the epic's list. [Detail](docs/agent-bus.md#muxcode-graph)
- **Gate auto-approval**: `muxcode graph run <template> --auto-approve` — the user only, on an `auto_approvable` graph (55 and 57), while the user holds the gate authority — has the daemon approve the run's gates and unverified holds as `auto-approve`, audited and announced like a person's approval; `never_auto_approve` gates (`sync-conflict`, `ship-stuck-gate`, `merge-stuck-gate`, the `<step>-unverified` holds of 50, 55 and 57 — a git step with no proven outcome, MUX-259) still wait. Edit never launches one (`CreateAutoApprovedGraphRun`).
- **A run commits its own doc writes** (MUX-264): plan's writes during a run are recorded as its own from the evidence of plan's own tool calls — the guard hook saves the paths a call names, the post hook records the ones it changed; a file a stranger had dirtied stays foreign (`own-writes.jsonl`, `bus/plan_write_evidence.go`; `muxcode graph own-writes <run>`); clean-tree checks let them through via `${run_id}`, the run's next commit carries them, plan steps after the last commit write nothing, and `Validate` refuses a doc-writing node that can reach the end with no commit after it unless it sets `uncommitted_ok`.
- **A worker can ask, not only pass or fail** (MUX-267): a spawn worker ending `NEEDS-DECISION` (no `EXIT`) records `needs-decision`; 50, 55 and 57 park it at a never-auto-approved decision gate (`answers_for`, `bus/graph_decision.go`) released only by `graph approve <run> <gate> --answer "<text>"`; plan records the answer and the worker is dispatched again with it. With no live edge it parks on a decision hold, never success or failure. The first reply's verdict stands; a contradicting later one parks the run. `--redo` re-dispatches an unverified hold; a review's all-`docs-only` findings go to plan (`docs-fix`); `muxcode send plan spec-change` is never graph-owned.
- **Spec verification**: after a passing review the daemon sends plan `verify-spec` for the active spec (`muxcode spec set <path>`) unless a graph `verify-spec` node owns it; plan ticks criteria and records branch time. [Detail](docs/architecture.md#spec-verification-and-branch-time-recording-verify-spec)
- **The author does not certify its own change** (MUX-245): a worker's `EXIT=0` on a change it authored never outranks review's `EXIT=1` on it; where two verdicts disagree the reviewer's stands until a new review says otherwise, and edit acts on the review without weighing the two. Prose only — no mechanism enforces it; `agents/code-reviewer.md` and `agents/code-editor.md` state it, pinned by `TestAgentDefinitionsStateTheReviewVerdictRule`.
- **Close out before the PR** (MUX-252): `hook guard` refuses `gh pr create` on a branch whose spec is still in `drafts/` (`pr-spec-refused`, `CheckPRSpecGuard`), `110-pr-merge` parks at `spec-gate` before merging one, and `50`/`55` pass untouched — one answer, `BranchSpecCloseout`. Items under `### Post-merge` do not block close-out. The user alone grants a single-use `muxcode pr-override <branch>`; `muxcode spec stale [--fetch] [--json]` lists merged drafts and completed specs with post-merge items open. [Detail](docs/architecture.md#pr-spec-close-out-guard)

### Health and operations

- **Agent diagnostics**: `muxcode diagnose <role> [--json] [--all]` root-causes an unresponsive agent; any agent may diagnose a peer. [Detail](docs/architecture.md#agent-diagnostics)
- **Agent-health restarts are resume-first**: a dead Claude agent is relaunched with `--resume`; edit is resume-only; a relaunch counts only once verified started (MUX-139, MUX-008). [Detail](docs/architecture.md#resume-first-agent-health-restarts)
- **Daemon watchdogs and self-monitoring**: long-active, stuck-provider, task expiry, permission-block and Codex-approval watchdogs; no road re-drives a working pane (MUX-171); `muxcode watch --monitor` relaunches a stale daemon. [Detail](docs/architecture.md#daemon-watchdogs)
- **Frozen-agent watchdog** (MUX-241): a Claude agent alive, reading active, owing a request, with a static pane for `MUXCODE_FROZEN_AGENT_SECS` (300) is killed and relaunched resume-first — at most 2 per role per hour, then one `agent-frozen` alert to edit. Never edit, never a non-Claude provider, and never an agent that owns live background work — the idle rescue's `LiveBackgroundWork`, so the inbox listener alone does not count (MUX-270). [Detail](docs/architecture.md#frozen-agent-watchdog)
- **Idle-task rescue counts live background work**: an idle agent is neither re-queued nor reported unanswered while it owns a running `muxcode proc`, a spawn worker, or — for Claude — a background shell under its `claude` process other than its inbox listener (`LiveBackgroundWork`, MUX-240, MUX-253). An unreadable process tree rescues as before, logged once. [Detail](docs/architecture.md#daemon-watchdogs)
- **tmux exhaustion** (MUX-254): a failed tmux call carries tmux's stderr (`TmuxError`); at the server's open-file limit or the machine's pty ceiling the error names the ceiling, and one episode per ceiling (`tmux-exhaustion.json`, flock-serialized) gives one `tmux-exhausted`/`tmux-files-warning` row and one edit alert. The daemon checks the load every 60 s and warns at `MUXCODE_TMUX_FILES_WARN_PCT` (85); `diagnose` and `session status` show it. A running server keeps the limit it started with; `muxcode` sets its own soft limit to 65536 first thing, or lower when the hard limit or kernel cap is (`RaiseOpenFileLimit`), so a server it starts inherits that. [Detail](docs/configuration.md#tmux-server-open-file-limit)
- **Orphan reaper**: kills only what it proves a dead session owns, via owner locks (MUX-184); `MUXCODE_ORPHAN_REAP=0` disables the launch sweep. [Detail](docs/architecture.md#what-a-closed-session-leaves-behind-and-the-orphan-reaper)
- **Lifecycle logging**: JSONL at `~/.config/muxcode/logs/{session}.log`; `muxcode lifecycle show [session]` (`--source`/`--level`/`--event`/`--since`). [Detail](docs/agent-bus.md#muxcode-lifecycle)
- **PII scrubbing**: history and four sensitive roles' (`api`, `run`, `runner`, `watch`) tool output are scrubbed; coverage differs by provider. **Never dump an environment while diagnosing** — pipe through `muxcode pii-scrub`, never a bare `ps eww` or `env`. [Detail](docs/agents.md#pii-scrubbing)
- **Local LLM harness**: three-layer circuit breaker; the tool allowlist admits plain commands only (no `;`, `|`, `&`, `$`, redirects — MUX-197). [Detail](docs/agents.md#local-llm-harness)

## Code reference

### Go bus binary (`tools/muxcode/`)

Build: `cd tools/muxcode && go build .`
Test: `cd tools/muxcode && go test ./...`

| Area | Files |
|------|-------|
| Paths, roles, actors | `bus/config.go` (`BusDir`, `PaneTarget`, `NormalizeBusRole`, `WindowForRole`, `BusActorVerified`, active-spec helpers) |
| Messaging | `bus/message.go`, `bus/inbox.go` (`Send`, `SendNoCC`), `bus/dedup.go`, `bus/delivery.go` (receipts), `bus/task.go`, `bus/subscribe.go` |
| Authority | `bus/commit_authority.go`, `bus/atlassian_authority.go`, `bus/gate_authority.go`, `bus/cancel_authority.go` |
| Chains & conditions | `bus/profile.go` (`ToolProfile`, `EventChain`, `ResolveChain`), `bus/conditions.go` (22 condition types; the freshness pair in `bus/freshness_conditions.go`), `bus/hook.go`, `bus/evidence_guard.go` (`CheckEvidenceGuard`, `parseShellStatements`) |
| Graph control plane | `bus/graph.go`, `bus/graph_templates.go`, `bus/graph_run.go`, `bus/graph_exec.go`, `bus/graph_port.go`, `cmd/graph.go` |
| Providers | `bus/provider.go` (interface, `ResolveProvider`), `bus/provider_claude.go`, `bus/provider_opencode.go`, `bus/provider_codex.go`, `bus/codex_events.go`, `bus/provider_agy.go`, `bus/provider_gemini.go`, `bus/hook_agy.go`, `bus/hook_gemini.go` |
| Launch & reload | `bus/launch.go`, `bus/launcher.go` (default windows), `bus/reload.go`, `bus/reload_batch.go`, `bus/override.go`, `bus/mode.go` |
| Panes & tmux | `bus/pane.go` (identity resolution), `bus/tmux.go`, `bus/control_pane.go`, `bus/resize.go`, `bus/deliver.go` |
| Health & diagnosis | `bus/agent_health.go`, `bus/daemon_health.go`, `bus/diagnose.go`, `bus/stuck.go`, `bus/guard.go`, `bus/upgrade.go`, `bus/version.go` |
| Memory & search | `bus/search.go` (BM25), `bus/rotation.go`, `bus/context.go`, `bus/compact.go`, `bus/clear.go` |
| Integrations | `bus/atlassian.go`, `bus/api.go`, `bus/webhook.go`, `bus/cron.go`, `bus/proc.go`, `bus/spawn.go`, `bus/scrub.go` (PII) |
| Daemon | `daemon/daemon.go` — poll loop, watchdogs, `checkGraphRuns`, `checkAutoClear`, `checkTrackedTasks` |
| TUI | `tui/` — dashboard, `provider_select.go`, `graph_ui.go`, `remote.go`, `styles.go` (palette, `Pad`, `StripAnsi`) |
| CLI | `cmd/` — one handler per subcommand |

Exports change often; grep the file rather than trusting a list here.

### Go LLM harness (`tools/muxcode-llm-harness/`)

Build: `cd tools/muxcode-llm-harness && go build .`
Test: `cd tools/muxcode-llm-harness && go test ./...`

A standalone module mirroring the bus agent loop for local models: `config.go`, `ollama.go`, `bus.go` (inbox/send/lock), `tools.go`, `executor.go` (bash/read/glob/grep/write/edit + `ScrubPII`), `filter.go` (repeat/self-send guards), `prompt.go`, `loop.go` (`Run`, circuit breaker, single-shot auto-complete), `events.go`, `tui.go`, `scrub.go`, `message.go`. Definitions resolve `agents/harness/` > `~/.config/muxcode/agents/harness/` > `.claude/agents/` > `~/.config/muxcode/agents/` ([detail](docs/agents.md#local-llm-harness)).

### Bash scripts

- Hooks consume JSON from stdin via `cat` — parse with `jq` or `python3`
- Preview hook detects edit window via `tmux display-message -p '#W'` — exits immediately if not `edit`
- Analyze hook writes trigger file at `/tmp/muxcode-analyze-{session}.trigger` — format: `<timestamp> <filepath>` per line

### Agent definitions, skills, context

- **Agent files**: 3-tier resolution: `.claude/agents/` > `~/.config/muxcode/agents/` > defaults. Frontmatter extraction by `ExtractFrontmatter()` in `bus/launch.go`. See [Agents](docs/agents.md).
- **Skill files**: 3-tier resolution: `.muxcode/skills/` > `~/.config/muxcode/skills/` > `skills/`. YAML frontmatter with `name`, `description`, `roles`, `tags`.
- **Context files**: `context.d/shared/*.md` (all roles) + `context.d/<role>/*.md`. Priority: project > user > auto-detected.
- **Tool profiles**: `bus/profile.go` — per-role permissions with `Include` (shared groups), `CdPrefix`, `Tools`. See [Agents](docs/agents.md#tool-profiles).
- **Config files**: shell-sourceable. A `$MUXCODE_CONFIG` naming an existing file is read alone; otherwise `~/.config/muxcode/config` is the base and the project's `.muxcode/config` overrides it key by key (`GetShellConfig`). Environment variables win over both. See [Configuration](docs/configuration.md).

## See also

- [Architecture](docs/architecture.md) — system design, data flows, bus protocol, left-pane pollers, session re-init
- [Agent Bus CLI](docs/agent-bus.md) — full CLI reference for all subcommands
- [Agents](docs/agents.md) — roles, permissions, local LLM, tool profiles, Ollama health, LLM harness
- [Hooks](docs/hooks.md) — hook system, chain behavior, customization
- [Configuration](docs/configuration.md) — env vars, directory structure, build, releases
- [Integration tests](docs/integration-tests.md) — every `scripts/test-*.sh`, the rules they follow, live-session scripts
- [TUI Style Guide](docs/tui-style.md) — palette, glyph/key vocabulary, layout anatomy, and the structural rules (pure renderers, clamp-to-pane, negative controls, explicit empty states) with the incidents that produced them
- [Backlog](docs/requirements/backlog/backlog.md) — planned features
