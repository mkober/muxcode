# Architecture

## Overview

Muxcode creates a tmux session with multiple windows, each running an independent AI agent process. Agents communicate through a file-based message bus and are coordinated by hook scripts that respond to tool execution events.

## System Design

```
┌─────────────────────────────────────────────────────────────────┐
│                          tmux session                           │
│                                                                 │
│  ┌─────────┐ ┌─────────┐ ┌─────────┐ ┌─────────┐ ┌─────────┐ ...│
│  │  plan   │ │  edit   │ │  build  │ │  test   │ │ review  │    │
│  │nvim|cli │ │nvim|cli │ │term|cli │ │term|cli │ │term|cli │    │
│  └────┬────┘ └────┬────┘ └────┬────┘ └────┬────┘ └────┬────┘    │
│       │           │           │           │                     │
│  ─────┼───────────┼───────────┼───────────┼──────────────────── │
│       │     Message Bus ($MUXCODE_BUS_DIR/)                     │
│       │     ├── inbox/{role}.jsonl                              │
│       │     ├── lock/{role}.lock                                │
│       │     ├── workflow-state.json                             │
│       │     ├── log.jsonl                                       │
│       │     ├── proc.jsonl                                      │
│       │     ├── spawn.jsonl                                     │
│       │     ├── cron.jsonl                                      │
│       │     ├── subscriptions.jsonl                             │
│       │     ├── delivery/{msg-id}.status                        │
│       │     ├── dedup.lock                                      │
│       │     ├── daemon.keepalive                                │
│       │     └── webhook.pid                                     │
│  ─────┼───────────┼───────────┼───────────┼──────────────────── │
│       │           │           │           │                     │
│  ┌────┴────┐ ┌────┴────┐ ┌────┴────┐ ┌────┴────┐                │
│  │ Hooks   │ │ Hooks   │ │ Hooks   │ │ Hooks   │                │
│  │Pre/Post │ │Pre/Post │ │Pre/Post │ │Pre/Post │                │
│  └─────────┘ └─────────┘ └─────────┘ └─────────┘                │
└─────────────────────────────────────────────────────────────────┘

Persistent:  .muxcode/memory/{role}.md      (project)
             ~/.config/muxcode/memory/     (global / cross-session)
             ~/.config/muxcode/logs/       (lifecycle logs per session)
```

## Provider Architecture

Each agent window independently resolves its AI CLI provider via a `Provider` interface (`bus/provider.go`). The bus, hooks, and daemon all dispatch through the provider abstraction — no component directly assumes Claude Code.

### Provider interface

```
Provider
├── Name()                  # "claude", "opencode", "local"
├── ConfigureLaunch()       # Populate LaunchConfig with CLI-specific fields
├── BuildExecArgs()         # Construct (binary, args) for exec
├── IsIdle() / IsAlive()    # Pane detection
├── ClassifyPane()          # Startup state detection
├── AcceptStartup()         # Handle startup prompts
├── SendWakeUp()            # Inject wake-up notification
├── Compact()               # Trigger context compaction
├── SupportsHooks()         # Hook support flag
├── WriteAgentConfig()      # Generate provider-specific agent config
└── DetectTaskCompletion()  # Analyze pane for task completion (non-hook only)
```

### Provider implementations

| Provider | Binary | Hooks | Idle detection | Wake-up | Compact | Permissions |
|----------|--------|-------|----------------|---------|---------|-------------|
| `ClaudeCodeProvider` | `claude` | Yes | `❯` prompt match | send-keys text + Enter | `/compact` via send-keys | `--allowedTools` patterns |
| `OpenCodeProvider` | `opencode` | No | Not supported (TUI) | display-message / send-keys with payload | No-op (auto-compact) | `permission` blocks in frontmatter |
| `CodexProvider` | `codex` | No | Heuristic (`>` prompt / "Summarize") | send-keys with payload (self-message filtered) | No-op | `.codex/AGENTS.md` shared config |
| `LocalProvider` | `muxcode-llm-harness` | No | Not supported | N/A (daemon-driven) | N/A (context reset) | `IsToolAllowed()` in Go |
| `AntigravityProvider` | `agy` | Yes | A bare `>` prompt line | send-keys text + Enter, at the idle prompt only | None known — logs `compact-unsupported` | `--dangerously-skip-permissions`; the hook guard |
| `GeminiProvider` | `gemini` | Yes | A bare `>` prompt line | send-keys text + Enter, at the idle prompt only | `/compress` at the idle prompt | `--approval-mode yolo`; the hook guard holds the role's translated tool profile |

### Provider resolution

```
MUXCODE_{ROLE}_CLI  →  MUXCODE_AGENT_CLI  →  "claude" (default)
       ↓                      ↓                    ↓
  per-role override    session-wide default    built-in fallback
```

Core code: `bus/provider.go` (interface + resolution), `bus/provider_claude.go`, `bus/provider_opencode.go`, `bus/provider_codex.go`.

### Graceful degradation

When an agent uses a non-hook provider (OpenCode, Codex CLI, or local LLM), hook-dependent features degrade:

- **Build/test/review chains**: disabled for that agent; system prompt instructs the agent to send bus messages manually. Instructions are generated by `buildChainInstruction()` which reads the `EventChains` config and produces natural-language instructions per role, including condition descriptions for conditional actions. Agent body text is adapted via `adaptBodyForNonHookProvider()` to replace hook chain references with manual chain commands.
- **Send policy**: `CheckSendPolicy()` bypasses deny rules for non-hook providers. The default policy denies build→test and test→review sends (hooks handle chaining), but non-hook providers must send those messages manually — the policy would block them otherwise.
- **Edit guard**: disabled; rely on provider-native permission deny rules
- **Workflow state transitions**: hooks skip non-hook providers via `provider.SupportsHooks()`
- **Idle-based notifications**: daemon skips idle check for non-hook providers; uses display-message or 60s cooldown send-keys instead
- **Send restrictions prompt**: the "Send Restrictions" section in the shared prompt (which tells Claude Code agents not to send to chain targets) is hidden for non-hook providers

Core code: `cmd/hook.go` (hook gating), `bus/prompt.go` (role-specific manual bus messaging, send restriction gating), `bus/profile.go` (send policy bypass, `resolveRoleAlias()` for canonical role names), `bus/provider_opencode.go` (body adaptation), `bus/provider_codex.go` (shared agent config), `daemon/daemon.go` (daemon idle check skip, `HasActionableMessages()` filtering).

## Data Flow

### Edit-Initiated Build

```
1. User types in edit window
2. Edit agent sends: muxcode send build build "Run ./build.sh" --wait
3. Bus writes to $MUXCODE_BUS_DIR/inbox/build.jsonl
4. Bus sends tmux notification to build agent pane
5. --wait polls edit's inbox every 2s for a response
6. Build agent reads inbox, runs ./build.sh
7. Build agent replies: muxcode send edit result "Build succeeded"
8. --wait detects response, prints it to stdout as part of the Bash tool result
9. PostToolUse hook (hook bash) detects build success
10. Hook automatically sends: muxcode send test test "Run tests"
11. Test agent reads inbox, runs tests
12. Hook detects test success, sends request to review
13. Review agent reviews diff, replies to edit
```

### Edit agent delegation

The edit agent never runs build, test, deploy, dev servers, API requests, log tailing, AWS commands, git (even `git status`) or `gh` — everything goes through the bus. It is enforced by the `muxcode hook guard` PreToolUse hook on Claude and by `DenyTools` plus the daemon pane audit on OpenCode. Routing:

| Work | Delegate to |
|------|-------------|
| Dev servers | **serve** |
| AWS execution and ad-hoc scripts (`scripts/test-*.sh`) | **run** |
| Log tailing only | **watch** |
| API testing (`prefix + i`) | **api** |
| PR reads | **commit** with action `pr-read` (never review) |
| All docs, and Jira/Confluence | **plan** with `update-docs` — `CheckDocFileGuard` blocks edit from `docs/**/*.md`; root `CLAUDE.md` and `README.md` stay editable |

`MUXCODE_EDIT_CLI=opencode|claude` switches edit's provider (see [Configuration](configuration.md)).

### Documentation Update (edit → plan)

```
1. Edit agent completes an implementation phase
2. Edit sends: muxcode send plan update-docs "Phase 1 complete — check off criteria" --wait
3. Bus delivers to $MUXCODE_BUS_DIR/inbox/plan.jsonl
4. Plan agent reads inbox, reads the target spec and relevant code/diffs
5. Plan agent updates docs: checks off acceptance criteria, updates status fields
6. Plan agent replies: muxcode send edit update-docs "Updated MUX-043-conditional-chains.md..." --type response --reply-to <id>
7. --wait detects response, prints summary to edit's Bash tool result
```

The plan agent (F1) is scoped exclusively to docs directories (`docs/`, `CLAUDE.md`, `README.md`). It maintains requirements specs, architecture docs, and planning artifacts. The `docs` hosted role is mapped to `plan` — messages to `docs` deliver to the plan agent's inbox. It reads source but never writes elsewhere.

Plan also owns GitHub issues: the plan guard carves `gh issue create/edit/delete/close/reopen/comment/view/list/status` (`planGitHubIssueVerbs`, `bus/hook.go`, a single unchained statement only) out of its `gh` block, and writes follow the Atlassian rule — only on a user request relayed from edit (`issue-write`), or a gate-approved graph dispatch verified at the send — with one standing exception: filing a new defect spec also finds or creates its GitHub issue and links it on the spec's `**Tracking:**` line. Every other `gh` command stays with commit.

Actions: `update-docs`, `update-status`, `check-phase`, `add-decision`, `review-docs`, `create-spec`, `move-spec`, `verify-spec`. The plan agent responds to explicit requests — with one automated exception: the daemon's `verify-spec` notification when the build→test→review chain succeeds (see below).

The F1 window also hosts a **research agent** via mode cycling (same mechanism as F2). Pressing F1 when already on the plan window toggles between plan and research modes. The research agent runs on **OpenCode with DeepSeek** and specializes in web searching API docs, platform references, and GitHub projects. It has its own independent inbox (`inbox/research.jsonl`) — not hosted on plan or edit. See [Agent mode (F1 cycling)](#agent-mode-f1-cycling) below.

### Spec Verification and Branch-Time Recording (verify-spec)

When the build→test→review chain finishes successfully and an active spec is set (`muxcode spec set <path>`), the daemon's `notifyPlanOnReview()` (`daemon/daemon.go`) sends the plan agent a `verify-spec` request naming the spec, the changed files, and — when the current branch is not on the branch-time ignore list — the branch to record time for. Gated by `NotifyPlanOn` in the review `EventChain` config (default `["success"]`).

**"Changed files" is the code that moved since the last verification**
([MUX-150](requirements/completed/MUX-150-verify-spec-names-last-routed-batch.md)). The list is
`bus.ChangedSinceVerification` over `bus.CodeChangeState` (`bus/provenance.go`), read from `git status`
of the session repo — sorted, uncapped, and never a `docs/` path:

| Piece | What it is |
|-------|------------|
| State recorded at each daemon-fired `verify-spec` | The HEAD it saw and each dirty non-docs file's content hash, in `verify-movement.files.json` beside the movement marker. Untracked files are named one by one (`--untracked-files=all`) |
| A file is listed when | It is dirty now and new or changed since that state; or it is clean now, was dirty then or was committed since that HEAD, and its content no longer matches what that verification saw |
| So | Committing content already verified is no change; reverting it is; a file clean then and committed since always appears |
| No state on record, or a stored HEAD that no longer resolves | Every dirty non-docs file |
| Nothing to list | `(none verified in the repo working tree)` |
| After a graph-owned review (below) | That review writes neither marker nor state, so the next daemon-fired list is measured from the last *daemon* verification and also names what the run verified — more than strictly new, never less |

The movement fingerprint that decides *whether* to fire is unchanged — same git call, same value — so
MUX-007's once-per-completion gate did not move. Before MUX-150 the list was the workflow entry's
`LastFiles`: the last five paths at most of whichever write batch ran last, from whichever agent. On
2026-09-08 three requests in four minutes each named one file while five to eight Go files were
dirty, and the third named the spec plan had just written. `LastFiles` is again only what the
workflow display renders as `last: …`. Covered by `daemon/verify_spec_files_test.go` and
`scripts/test-verify-spec-files.sh`.

**"Successfully" is the review's own verdict** ([MUX-172](requirements/completed/MUX-172-plan-verify-gate-hardcodes-success.md)). When a new review→edit reply arrives, `checkInboxes` writes the reviewed marker and moves the workflow to `reviewed` — always, whatever the verdict, because that is the workflow state — and then asks `bus.ReviewReplyOutcome(reply)` (`bus/review_verdict.go`) what the review decided before calling `notifyPlanOnReview(reply.ID, outcome, evidence)`:

| The reply carries | Outcome | What happens |
|-------------------|---------|--------------|
| `EXIT=0` (the last sentinel in the reply) | `success` | Fires when `NotifyPlanOn` lists `success` or `*` |
| `EXIT=<non-zero>` | `failure` | Fires only when `NotifyPlanOn` lists `failure` or `*`; otherwise withheld |
| No `EXIT=` sentinel | unknown | Withheld — `unknown verdict: the reply carries no EXIT sentinel` |
| `EXIT=0` while its first non-blank line counts a must-fix | unknown | Withheld — `conflicting verdict: EXIT=0 beside a must-fix count` |

A withheld fire writes a `plan-verify-withheld` lifecycle row — `<outcome> <review-id> (<evidence>)` at info, or `unknown <review-id> (<reason>)` at warn — and leaves the movement marker unwritten, so a later passing review still fires. A verdict the gate admits then passes the MUX-007 controls (pointer resolution, the movement gate) as before, and its file list is the git-derived change set above — which, being the session repo's own status, cannot carry an out-of-repo path. `ChainShouldNotifyPlan` did not change; it now receives the real outcome, which is what makes `NotifyPlanOn` mean something: `["success"]` withholds a failing review and fires a passing one, `["*"]` fires both, `[]` fires neither.

**A review a graph run dispatched is the run's to verify, not the daemon's** ([MUX-219](requirements/completed/MUX-219-graph-run-review-fires-verify-spec-twice.md)). Before any of the above, the review branch asks whether the reply answers a request stamped with a graph run (`graphOwnedReview`, `daemon/daemon.go`): the reply's `--reply-to` is resolved through the bus log, else the request's task record, to a dispatch carrying `GraphRun`. If it does, and the run verifies that review itself (the ownership test below), the daemon sends plan nothing — whatever the verdict — and writes one `plan-verify-graph-owned` row naming the review id, the run, the node and the run's verify node; the movement marker stays unwritten, so a later review outside the run still fires. The run verifies it itself: its `update-spec` node on a passing review, its `fix` node otherwise. The reviewed marker and the `reviewed` transition are unchanged.

| The review reply | Daemon `verify-spec` |
|------------------|----------------------|
| Answers a request stamped `GraphRun`, in a run whose graph reaches a plan `verify-spec` node from the review node | None — `plan-verify-graph-owned` |
| Answers a request stamped `GraphRun`, in a run with no such node, or a run that cannot be read | Fires on the review's verdict, after a `plan-verify-graph-unowned` row |
| Answers an unstamped request — a review delegated by hand, **including while a run waits on a gate** | Fires as before; it is the only verification that work gets |
| Carries no `--reply-to` | Fires as before — it names no request, so it cannot be shown to be graph-owned |

Ownership is the request's stamp, never whether some run happens to be live. Before MUX-219 plan was asked to verify the same review twice in one second — once by this chain, once by the run's `update-spec` — on half the graph verifications of 2026-11-17, and once more on reviews carrying a should-fix whose fix worker was already editing.

**The ownership test: a stamp is not enough, the run must verify** ([MUX-251](requirements/completed/MUX-251-measured-branch-time-never-reaches-the-spec.md)). A stamped review is owned only when a plan `verify-spec` send node is reachable from the review node in the run's **frozen** graph (`Graph.VerifyNodeReachable`, `bus/graph.go` — a forward search over every edge, any outcome, loop edges included). Before MUX-251 the stamp alone suppressed the daemon's request, so a review in a run with no verify node was verified by nobody and recorded no time.

| Case | Owned | Lifecycle row |
|------|-------|---------------|
| `50-spec-to-pr`, `55-defect-backlog-loop`, `57-epic-story-loop` | Yes — the run's `update-spec` is reachable | `plan-verify-graph-owned`, naming run, node and the verify node |
| `30-build-test-review`, `70-pr-local-review`, `80-pr-review-fix`, `90-ci-fix` | No — no plan `verify-spec` node | `plan-verify-graph-unowned`, naming run, node and the reason; the daemon `verify-spec` then follows the review's verdict |
| A run whose state cannot be read | No | `plan-verify-graph-unowned`, the reason naming the read error |
| A user template with a review and no plan node | No | `plan-verify-graph-unowned` |

55's `pr-review` reads as owned, because `update-spec` is reachable from it through the merge → select loop. That is the next defect's verification — its own spec is closed by then — so nothing verifies PR review fixes against the spec, as before.

Review history rows are deliberately **not** read. A row carries no request or reply id, and review logs after it replies, so the newest row can belong to the previous review: its late success would be handed to a sentinel-less successor, and its late failure would contradict a successor's valid `EXIT=0`. Only the reply's own text is evidence. The gate reads only review replies addressed to edit, which is why a test-chain review request names edit as its reply target (`reply_role`, MUX-213): a chain review then arrives as a `to=edit` reply and the reviewed transition keeps firing. Before MUX-172 the gate was asked about a literal — `ChainShouldNotifyPlan("review", "success")` — so `["success"]` and `["*"]` were indistinguishable and plan was sent to verify specs against reviews that had returned must-fix findings: four times on 2026-09-09, and again on 2026-11-13. Pinned by `daemon/review_verdict_test.go`.

The plan agent then does two things in one pass:

1. **Verify progress** — reads the spec and the changed code, checks off satisfied acceptance criteria and phase steps (`- [ ]` → `- [x]`), and updates the status field.
2. **Record branch active time** — reads the ledger via `muxcode branch-time show --branch <b> --json` (a fresh branch returns `seconds: 0`, never an error) and upserts a `## Time Tracking` row in the active spec: keyed by branch, replaced in place, **absolute totals from the ledger, never deltas** — which is what makes re-recording idempotent. **Never-regress reconciliation**: if the ledger reads lower than the doc row (lost or reset store), the doc's larger value is kept and the ledger is re-seeded from it via `muxcode branch-time seed` — a floor that only ever raises (`--add` is never used for this; it double-counts on a non-zero ledger). The write is then watermarked via `muxcode branch-time record --secs <n>`.

**Both senders carry the time request** (MUX-251). The sentence asking plan to record time comes from one function, `bus.BranchTimeInstruction(session, repoDir)` (`bus/timetrack.go`), appended by:

| Sender | Request |
|--------|---------|
| The daemon (`notifyPlanOnReview`) | `verify-spec` |
| A graph run (`graphSendMessage`, `bus/graph_exec.go`) | A plan `verify-spec` or `close-spec` send node, in any template |

It is omitted when the repo directory cannot be resolved, and on an ignored branch that has no accrual target (below). Before MUX-251 only the daemon's request carried it, and MUX-219 had made a run's verification the only one — so work reviewed inside a graph run recorded no time.

**Close-out records time.** Plan records the branch's row on every close-out, whatever happened at `verify-spec`, before the spec moves:

| Close-out | How the branch is found |
|-----------|-------------------------|
| A graph `close-spec` | The branch the message names |
| A hand close-out arriving as `update-docs`, which commit follows with a `git mv` | The branch named, else `muxcode branch-time show --json`: `accruesTo` when set, else `branch` unless `ignored` |
| A close-out refused for open items | Records nothing and changes nothing in the spec |

**A 55 or 57 run's time on `main` is measured.** While a `55-defect-backlog-loop` or `57-epic-story-loop` run is `running` and a spec is active, time on `main` accrues to the spec's ship branch — the spec's filename without `.md`, the `<id>-<slug>` the loop's ship node later creates — so accrual carries on across the switch. A story 57 works needs none of this from its draft on: its branch, adopted or created, is checked out before the doc is written, so its time accrues to it directly.

| Piece | What it is |
|-------|------------|
| `bus.BranchTimeTarget` (`bus/branch_time_target.go`) | The one answer to which ledger row a session's time accrues to; a tracked branch is its own row |
| The accrual road | `checkBranchTime` (`daemon/daemon.go`) asks it; `BranchTimeInstruction` names the same row, so the loop's `verify-spec` and `close-spec` on `main` name the ship branch |
| `muxcode branch-time show` on `main` | Prints the row time is accruing to, the running template and the run; `--json` carries `accruesTo` |
| What stops it | A failed, canceled or completed run, or no active spec — on the next tick. A run parked on a gate is still running |
| What stays ignored | Other graphs' runs and hand work on `main` |
| The ship-branch name | `bus.LoopShipBranch` (`DefectLoopShipBranch` before MUX-258) derives it from the active spec's filename, and returns the run's id and template; `mainLoopTemplates` lists the loops it covers, 55 and 57 |

Before this, a 55-shipped defect's implementation time was never measured at all.

**The pointer's lifetime.** The active-spec pointer survives a session re-init (see [Session re-init](#session-re-init)); it is removed only by `muxcode spec clear`, or by a failed graph launch rolling back the pointer that launch itself wrote (`UnpointSpecForLaunch`, `bus/intent.go` — it clears only a pointer still holding the value it set). The daemon's `checkActiveSpec` keeps it honest each poll through `ReconcileActiveSpec`:

| Outcome | What the daemon does |
|---------|----------------------|
| The spec moved from `drafts/` to `completed/` | Follows it and logs `spec-repoint` |
| The file is gone with no `completed/` counterpart | Leaves the pointer — never silently cleared — and, once it has stayed that way for the debounce, logs `spec-dangling` and tells edit. The debounce (`MUXCODE_SPEC_DANGLING_DEBOUNCE_SECS`, default 30 s; `specDanglingSettled`, MUX-228) counts from the first of consecutive checks that saw this path dangling; a check that finds the file present, or a pointer naming a different path, restarts it. Before it, the first sighting alerted, so a ship raised a false alert in the few seconds between checking out main and the pull that brings a closed-out spec back, and so did a spec moved back to `backlog/` a moment before its pointer changed |
| No pointer is set, and a running graph run's **frozen** template has `requires_spec` (`RequiresSpec`) | Logs a `spec-unset-live-run` warn row (detail: the run id) and sends edit one `event` naming the run, at most once per run per 300 s (`alertSpecUnsetLiveRun`, `shouldSendEvent`). The run cannot notice this itself: `spec_phases_remaining` reads "no spec" as "nothing remaining" |
| No pointer is set and no such run exists | Nothing — an unset pointer is normal |

Every pointer write also writes a `spec-set` or `spec-clear` lifecycle row naming actor and path (`LogSpecPointerChange`; launch, rollback, branch and picker writes add `via=`, the close-out repoint logs `spec-repoint`), and a re-init that keeps the pointer writes `spec-kept` (see [Agent Bus CLI](agent-bus.md)). So a deliberate `spec clear` under a live run is announced rather than absorbed ([MUX-168](requirements/completed/MUX-168-reinit-purges-active-spec-graph-run-survives.md)).

Branches with no active spec, and repos without a `docs/requirements/` structure, **degrade quietly**: time accumulates in the ledger but nothing is written to docs. Quietly no longer means silently: a passing review that finds no active spec writes a `plan-verify-skipped` row, `no active spec: review <id>` (MUX-251) — it returned with no row before, and three stories' reviews recorded no time with nothing saying why. Integration coverage: `scripts/test-branch-time-recording.sh` (JSON shape, idempotent upsert, never-regress reconciliation, no-active-spec degrade).

### PR spec close-out guard

**The rule** ([MUX-252](requirements/completed/MUX-252-pr-created-with-spec-still-in-drafts.md)): a PR is
not opened, or merged, around a spec still in `docs/requirements/drafts/`.

**One answer.** `BranchSpecCloseout` (`bus/spec_closeout.go`) returns `none`, `closed` or `draft`
for a branch. The spec is the active pointer's, else the `drafts/` file whose name starts with the
branch's id. The pointer wins, and a stale pointer falls back to the id. It only locates the
spec; the classification is `SpecFileCloseout(repoDir, rel)`, which reads one spec file (`draft`
under `drafts/`, else `closed`, with its status, open and post-merge items) and which the
stale-drafts report calls directly. A closed spec is read too, so an unreadable `completed/` spec
found for a branch is an error that refuses the PR.

| Road | What carries the check |
|------|------------------------|
| By hand | `CheckPRSpecGuard` (`bus/pr_spec_guard.go`) runs from `hook guard` on every Bash call. Each `gh pr create` statement is judged in the directory its `cd` statements reach, on the checkout's branch, read from the checkout's tree. A `--head` naming another branch (or any `--head` on a detached HEAD) is refused, as is a `git switch`, `git checkout` or `gh pr checkout` earlier in the call and a `gh pr create` inside a command substitution; line continuations are joined first. A draft is refused with the spec path, the open-item count, the first open items and the close-out remedy (`muxcode send plan update-docs "Close out <path>"`), and writes a `pr-spec-refused` row. It also refuses when it cannot read the call with certainty (a `cd` or `--head` holding an expansion, a missing target) or cannot read the spec |
| `110-pr-merge` | A `spec-closed` condition (`spec_closed_out`) between `ci-green` and `merge-gate`. A draft routes to the `wait_human` gate `spec-gate`, which the user's approval releases. A closed or absent spec reaches the merge with no added gate. `spec_closed_out` fails on a detached HEAD or an unknown branch, so that run parks at `spec-gate` too |
| `50-spec-to-pr`, `55-defect-backlog-loop`, `57-epic-story-loop` | They open their PR only after `close-spec`, so the check passes them with no prompt |
| The report | `muxcode spec stale` lists what slipped through anyway. See [Agent Bus](agent-bus.md#muxcode-spec) |

**The override.** `muxcode pr-override <branch>` (`GrantPROverride`) lets one `gh pr create` through
for that branch. Only the user, or edit relaying the user, may grant it; any other actor, the commit
agent included, gets `pr-override-refused`. It is single-use per branch: `pr-override-granted`, then
`pr-override-spent` when the guard lets that one create through. A refused call spends nothing.
**Known limit:** an agent able to write files could forge the override file under the bus
directory's `pr-overrides/`. That is a cost, not a boundary, as with gate approval markers.

**`### Post-merge`.** A heading at the end of `## Implementation` for work that can only happen after
the merge. It ends the phase like `### Deferred`, but close-out accepts its open boxes
(`SpecOpenItemSets` returns them apart). The spec then moves to `completed/` before the PR, with its
status line naming the open count, for example `Complete (2 post-merge open)`.

### Deploy-Run-Watch Chain

```
1. Deploy agent runs `cdk deploy` (or terraform apply, pulumi up, etc.)
2. PostToolUse hook (hook bash) detects deploy-apply command success
3. Hook sends: muxcode chain deploy success
4. Chain sends request:run to the run agent
5. Run agent executes validation commands (AWS health, API smoke tests)
6. If run succeeds: hook sends request:watch to the watch agent
7. Watch agent monitors logs and reports findings to edit
8. On failure at any step: hook notifies edit directly
```

Note: preview commands (`cdk diff`, `terraform plan`, `pulumi preview`) are logged to deploy history but do **not** trigger the chain.

### Commit policy

- **User-initiated commits**: commits, pushes and PRs are never auto-triggered; the chain stops at review. Commit only when asked or when a complete logical unit is finished — no micro-commits.
- **Attribution stripping**: `LaunchSession()` installs an idempotent `commit-msg` hook (`InstallCommitMsgHook()`) that strips `Co-authored-by` trailers; it chains with existing hooks and respects `core.hooksPath`.
- **Pre-commit safeguard**: commit delegation is blocked while any agent has a pending inbox, is busy, or has running procs/spawns; `--force` bypasses (see [Agent Bus CLI](agent-bus.md#muxcode-send)).

### File Edit Event Flow

```
1. Agent writes/edits a file (Write/Edit tool)
2. PostToolUse hook (hook analyze) fires
3. Hook appends file path to trigger file
4. Hook routes event to relevant agent (test/deploy/build) based on file type
5. In edit window: hook cleans up nvim diff preview, reloads file
6. Bus daemon detects trigger file changes
7. After debounce, daemon sends aggregate analyze event to analyst
```

**A write under `docs/` stops at step 2** (MUX-150). `ProcessAnalyzeHook` asks `inCheckoutDocs`
whether the path is under the `docs/` directory at the root of the written file's own git checkout —
an absolute path is resolved against `git rev-parse --show-toplevel`, a relative one is cleaned and
read as repo-relative — and for such a path it writes no trigger and makes no workflow transition,
whichever window wrote it. The edit window's diff cleanup (step 5) still runs.

| Write | Trigger and `editing` transition |
|-------|----------------------------------|
| `docs/requirements/drafts/x.md`, `docs/media/x.svg`, from any window | Skipped |
| A code file, root `CLAUDE.md` or `README.md` | As before |
| `tools/gen/docs/render.go` — a code directory merely named `docs` | As before |

The plan agent writes docs on every verification — ticks, status, time tracking — and each such
write used to regress the workflow `reviewed → editing`, ping the analyze role and become the next
`verify-spec`'s file list. The consequence to know: the analyze role now receives no event for a
documentation edit.

### Agent Spawn Flow

```
1. Agent runs: muxcode spawn start research "What does guard.go do?"
2. AcquireAgentWorker takes the one road to a worker (MUX-195):
     a. the caller's own research worker (same worktree kind): reseed if idle,
        queue the task on its inbox if busy — never a second worker
     b. else the session's idle research worker: adopted (claim first, see below)
     c. else, within MUXCODE_SPAWN_MAX_WORKERS (3): a fresh spawn role
        (spawn-a1b2c3d4) and tmux window; past the cap, refused (spawn-cap-refused)
3. Task message seeded in the worker's inbox (fresh: pre-seeded before launch)
4. Fresh only: launches muxcode agent launch research (AGENT_ROLE=spawn-a1b2c3d4)
5. After 2s delay, bus notifies spawn agent to read inbox
6. Spawn agent works on task, sends messages back to owner via bus
7. Worker answers its seed; daemon sends spawn-complete to owner with the result
   (once per task) and holds the worker as the role's one idle worker (spawn-idle)
8. Owner retrieves result: muxcode spawn result <id>
9. Idle worker adopted by the next run or spawn start, or reaped after
   MUXCODE_SPAWN_IDLE_SECS (600) — spawn-reaped; window closed, entry completed
```

**A worker launch touches nothing of its base role**
([MUX-188](requirements/completed/MUX-188-spawn-worker-launch-sends-edit-a-stray-startup-request.md)). Step 4
runs the **base** role's launch under the worker's own bus identity (`AGENT_ROLE=spawn-…`), so every launch
step keyed on the role would act on the live base agent. `RunAgentLaunchResume` therefore tests
`IsSpawnRole(AGENT_ROLE)` and, for a worker, on the fresh and the resume road alike, writes only the
`launch` lifecycle row — `role=<base> cli=… reason=spawn as=<spawn role>`:

| Launch step | Base-role launch | Worker launch |
|-------------|------------------|---------------|
| `request:startup` bootstrap, and retiring unread ones (`PreLaunchSetup`) | Sent to the role | Skipped — a worker gets no startup bootstrap; the `spawn-task` seed of step 3 is what starts it, and it is the only request in its inbox at start |
| `ClearInFlightTasksForRole` | Clears tasks a prior instance read and left in flight | Skipped — those are the live base agent's work |
| `StampAgentDefHash`, `StampLaunchSandbox` | Stamps what the agent launched with | Skipped — the stamps describe the base agent, and restamping could hide a reload it still needs |

Before, each edit-based graph worker sent the live edit agent a stray `request:startup`, removed edit's own
unread one, cleared the edit tasks it had read and not yet answered, and restamped edit with the installed
state; the stray also read as edit's last request in `graph status`'s "Triggered by".

**One worker per run, one per agent** (MUX-195). `acquireSpawnWorker` (graph nodes) and
`AcquireAgentWorker` (`spawn start`) are the only roads to a worker. Graph order: the run's own worker
(`reserveRunWorker`, keyed on run + base role, so `implement` and `fix` share it; a worker another node of
the run still holds defers the dispatch — the node stays `ready`, `graph-spawn-deferred`) → the session's
idle worker adopted → fresh within the cap. Agent order: own worker reseeded (idle) or queued (busy) → idle
worker adopted → fresh within the cap. **Adoption claims first**: ownership (`RunID`/`NodeID`/`Owner`) and
the new seed id move in **one write** under the spawn-registry lock (`withSpawnRegistryLock`: process mutex
+ `flock` on `spawn.jsonl.lock`, held by every registry read-modify-write), re-checking the worker is still
idle, so two adopters cannot share it and the loser touches nothing; then `/clear` if Decision 1 of the
spec says so (the active spec changed, or the owner kind switched between run and agent), the previous
owner's queued seeds are dropped, and the seed is sent opening with a hand-over line naming the new owner
(`graph-spawn-adopted` / `spawn-adopted`; `-adopt-failed` on any step that fails, with the claim released).
Worktree kinds never mix: a graph run adopts only checkout workers (MUX-178), an agent only its requested
kind. The **idle pool** is one worker per base role: `RefreshSpawnStatus` holds a released worker
(`spawn-idle`), the most recently released wins and the rest are reaped as superseded (`spawn-reaped`), and
the kept one is reaped when `MUXCODE_SPAWN_IDLE_SECS` closes; `spawnHasResponded` falls back to the
worker's own reply in `log.jsonl` when the seed's delivery record was collected (MUX-135), so a finished
run's worker no longer strands. `MUXCODE_SPAWN_MAX_WORKERS` (3; `0` = none) caps live workers per role —
only a fresh launch is refused, reuse and adoption never count. Lost-worker replacement routes through
`acquireSpawnWorker` and launches only once the lost window is confirmed gone (`lostWindowsGone`), and a
`map` node's work queue (`MapLanes`/`MapNext`/`MapResults`/`MapPending`) is persisted before any worker is
touched, so a daemon restart mid-dispatch neither loses nor double-runs an item.

### Daemon identity

The bus daemon (implemented in `daemon/daemon.go`) uses `daemon` as its message bus identity — not `watcher`, which would collide with the `watch` agent (F9 window, the log-monitoring agent). This naming distinction prevents confusion in message routing, loop detection, and lifecycle logs.

- **Bus messages**: the daemon sends messages with `from: daemon` (e.g. loop-detected, compact-recommended, agent-down alerts)
- **Role normalization**: `NormalizeBusRole("daemon")` maps to `edit`, so reply instructions in daemon-originated messages point agents to reply to the edit agent (a valid interactive role) rather than to `daemon` (which has no inbox)
- **Lifecycle logs**: daemon events appear with source `daemon` in the lifecycle JSONL
- **Loop detection**: `daemon` is filtered out of message loop detection to prevent false positives from the daemon's frequent system events; likewise `isSystemAction()` excludes `loop-detected`, `compact-recommended`, `proc-`/`spawn-complete`, `ollama-*` and `agent-*` events

### Loop detection and the two brakes

`DetectMessageLoop` (`bus/guard.go`) recognises a pair trading the same action at high frequency and **only alerts** (`loop-detected`). Frequency cannot be the brake: on 2026-09-10 it flagged a build ↔ test acknowledgement loop and, later the same morning, a plan ↔ edit `verify-spec` exchange in which every round carried new evidence. What stops traffic is two separate checks, on different roads:

| Brake | Where | What it stops |
|-------|-------|---------------|
| Relay-loop guard | The **CLI** — `cmd/send.go` (`relaySuppressLimits`), not `bus.Send` | Identical non-edit **request** relays once a `(from, to, action)` tuple passes `MUXCODE_RELAY_SUPPRESS_THRESHOLD` within `MUXCODE_RELAY_SUPPRESS_WINDOW`. A request sent by any other road does not pass it |
| Response brake ([MUX-175](requirements/completed/MUX-175-response-ack-ping-pong-has-no-brake.md)) | `bus.Send` — `withResponseBrake` around delivery (`bus/response_brake.go`), so every road passes it | A **response** whose normalized text equals the last response delivered on the same `(from, to, action)` within `MUXCODE_RESPONSE_SUPPRESS_WINDOW` |

The response brake has no count: it refuses on the first repeat, and a substantive exchange — new text each round — is never braked. Normalization folds case, whitespace and punctuation and keeps numbers and ids, so `10/23` then `11/23` are two messages. The comparison point is one file per tuple under the bus directory (`response-last/<hash>.json`, the hash a SHA-256 of the NUL-joined tuple so `a/b` and `a_b` cannot collide), written by `recordDeliveredResponse` **only on delivery** — a refused attempt neither replaces the text nor restarts the window, so a pair that keeps retrying is delivered again once the window has passed. Check, delivery and record run under a session lock (`response-brake.lock`); if the lock cannot be taken the check still runs, unserialized, so a concurrent repeat may slip through rather than a send being lost. Requests are never braked, nor is a response whose `--reply-to` names a request still awaiting its answer (`answersOpenRequest`: an in-flight task, or a request with no response recorded — a graph spawn worker's seed has no task, and a terse worker answers each loop iteration identically). The refusal is `ErrResponseSuppressed`, a `response-suppressed` lifecycle row, and `NOT SENT` at the CLI; it happens before delivery, so neither the recipient's inbox nor the auto-CC copy is written. A loop whose text changes every round is not an exact match and is not braked — the detector still alerts on it.

### Daemon debounce

The daemon uses a two-phase approach to coalesce burst edits:

1. **Detect change**: trigger file size changes → record pending timestamp
2. **Wait for stability**: if no further changes for the debounce interval (default 8 seconds), fire the aggregate event

This means rapid consecutive edits (e.g. Claude writing multiple files) are coalesced into a single analyst event containing all affected file paths, rather than firing once per edit.

### Provider and model changes are user-approved only

Never run `reload --cli` or `reload --model` without explicit user approval, not even as recovery. A plain same-provider `muxcode reload <role>` is fine, but ask before restarting an agent the user is watching. See [Agent Bus CLI](agent-bus.md#muxcode-reload).

### Resume-first agent-health restarts

Agent-health restarts are resume-first (MUX-139 Phase 2). When the daemon restarts a dead Claude agent (`restartDeadAgent`, `daemon/daemon.go`; `bus.RestartLocalAgent`, `bus/health.go`) it relaunches with `--resume <id>` whenever the pane's last exit banner names a session not already relaunched (`PaneResumeID`), logging `agent-resume id=<uuid> source=pane`; with no id it launches fresh and says so.

| Rule | Detail |
|------|--------|
| First sighting | A non-stale banner is **proof of exit**, so the restart happens on first sighting rather than after the 3-strike wait (`ResumeFirstSighting`; `MUXCODE_RESUME_FIRST_SIGHTING=0` opts out) |
| `edit` is resume-only | `ResumeOnlyRole` (Claude `edit`): a fresh launch would discard the conversation the user was in, so with no resumable session it is left down with an `agent-resume-unavailable` row and the `agent-down` alert, spending no restart attempt |
| Definition-unavailable banner | A daemon-relaunched agent whose pane then shows Claude's definition-unavailable banner is **stopped** (stop marker) and an `agent-resume-unrestricted` alert raised (`refuseUnrestricted`) — it must never run on default tools (MUX-136) |
| Failed pane capture | **Defers** that verification rather than clearing it, with the check still pending (`agent-resume-verify-deferred`) |
| Failed stop | The role stays `pendingStop` — checked ahead of the stop-marker skip, never recovered or restarted, retried every sweep (`agent-resume-stop-failed`), so `checkAgentHealth` cannot resume it straight back — and edit is told "stopped" only once it is |

`MUXCODE_AUTO_RESUME_DISABLE=1` restores the old fresh-relaunch behaviour exactly; manual `muxcode resume` is unaffected (see [Configuration](configuration.md)). The relaunch itself is verified, below.

### Verified agent restart

A relaunch is verified, not assumed ([MUX-008](requirements/completed/MUX-008-unverified-daemon-auto-restart.md)). `scrapeAndRelaunch` (`bus/health.go`) is the one road for the daemon's health restart (`restartDeadAgent`, `daemon/daemon.go`), `muxcode resume` and the operator restart, and it waits twice:

| Wait | Bound | Evidence | Past the bound |
|------|-------|----------|----------------|
| The old process has exited | `restartExitWait`, 5 s, polled every 250 ms after `C-c` | tmux names the pane's foreground process as a shell (`#{pane_current_command}`, `isShellCommand`: `$SHELL` or a fixed list) — asked of tmux, not the screen, and needing no `ps` | `agent-relaunch-unverified` naming the foreground process, `ErrRestartUnverified`, and **no launch line typed** |
| A started agent is in the pane | `restartReadyWait`, 20 s, after the launch line | `paneShowsStartedAgent`: a readable non-shell foreground process **and** the provider's own evidence read only below the typed launch line — Claude `resumedSessionReady`, Codex and OpenCode `ClassifyPane` other than not-ready; a local model `IsHarnessActive` | `agent-relaunch-unverified`, `ErrRestartUnverified` |

A launch line typed into a dying process is swallowed, and one left unexecuted at the prompt reads alive to the liveness heuristic — so neither counts as ready. Before, a fixed 500 ms sleep typed the line regardless and returned nil, and a non-Claude pane holding the unexecuted line was announced `agent-recovered`.

| Caller | On the error |
|--------|--------------|
| `restartDeadAgent` | Logs `agent-restart-failed <role> attempt N/3: <reason>` and marks the role `restartFailed`. `checkAgentHealth` then counts it alive only when `bus.AgentStarted` says so, never on the heuristic, so no `agent-recovered` follows a failed restart unless the pane positively shows a started agent. The attempt still spends one of the three. An unverified restart keeps `daemonRestarted`, so a late start still passes the definition-banner check |
| `muxcode resume`, operator restart | Returned to the CLI, per role |

The waits run inside the daemon's poll loop: a restart can hold the sweep for up to 25 s per role, in series when several agents die together. Each poll round touches the daemon's keepalive (`bus.TouchKeepaliveDaemon`), so the monitor does not read the sweep as a stalled daemon — but graph ticks and delivery wait behind it. Edit stays resume-only and the definition-unavailable banner still stops a relaunched agent; neither is changed by the waits.

### Daemon watchdogs

Beyond inbox delivery, the daemon runs seven resilience watchdogs that detect and self-heal stuck or stale agents. All are opt-out via env var and emit lifecycle events for auditing.

| Watchdog | Detects | Action | Tuning | Lifecycle event |
|----------|---------|--------|--------|-----------------|
| Long-active | An agent continuously active past the threshold (runaway think) | Queues a non-invasive advisory nudging it to summarize + escalate. Skips `--wait`/poll/reload/harness/non-hook agents | `MUXCODE_ACTIVE_WATCHDOG_SECS` (default 600; 0 disables) | `active-watchdog` (+ `long-active` bus event) |
| Stuck-provider | A non-hook agent (OpenCode/Codex) wedged in a provider loop — signatures like `InternalError.Algo`, "repeated across multiple consecutive rounds", "No matching discriminator" — via two-sighting debounce | Auto-reloads the agent in place (cap 3/role, 180s cooldown); after the cap, sends an `agent-stuck` alert to edit | `MUXCODE_STUCK_RELOAD_DISABLE=1` disables | `stuck-provider-reload`, `stuck-provider-giveup` |
| Task-timeout | A tracked task stuck `in-flight` (delivered while busy, never responded) past its timeout — would otherwise permanently block that sender's new `(from,to,action)` sends to that role (every sender's, before MUX-155 added `from` to the key) | Times out the expired in-flight task so the dedup guard ignores it and the target receives messages again | Task timeout (default 600s) | `task-timeout` |
| Stall re-drive | A **consumed** in-flight task past `TaskStallSecs` whose agent is at rest — the message was taken but the turn never started (dropped Enter, dead listener). Debounced on two consecutive sightings | Re-delivers through `ForceDeliverFor`, the stalled task placed first in the batch so the bound never cuts it, capped at 2 re-drives, after which the task timeout above owns it. The re-drive types the request itself — id, sender, whole payload and a reply command to its reply target (`redriveNotification`, `bus/deliver.go`, MUX-232; see [`muxcode deliver`](agent-bus.md#muxcode-deliver)) — because the row is already consumed and `muxcode inbox` would show nothing; until 2026-11-17 it typed the 80-character wake preview, which named no id and no reply route. A pane that is **working** resets the debounce instead of accumulating it, and is logged once per task | `MUXCODE_TASK_STALL_SECS` (default 90); `MUXCODE_TASK_STALL_DISABLE=1` disables | `task-stall-redrive`, `task-stall-giveup`, `stall-skipped-busy` |
| Permission-block | A **hook-provider (Claude Code)** agent wedged at a REJECTED permission prompt it cannot satisfy autonomously — it never responds, its request stays actionable, and idle-delivery re-wakes it endlessly. Detected via `PaneShowsPermissionBlock` gated on a pending request + two-sighting debounce | **Alert-only** — suppresses further re-waking (`d.permBlocked`) and sends one `permission-blocked` event to edit; suppression lifts once the signature clears, the request drains, or the agent dies | `MUXCODE_PERMBLOCK_WATCHDOG_DISABLE=1` disables | `permission-blocked` |
| Codex-approval | A **read-only Codex role** (`review`, `analyze` — the only roles launched `-a on-request`, `isReadOnlyCodexRole`) parked **mid-turn** at an approval prompt ("Would you like to run the following command?") — Codex asking to **escalate** a command past its sandbox, as when the reviewer wanted Playwright outside it. `-a on-request` is an approval *policy* — Codex's own gloss is *the model decides when to ask* — not a sandbox and not an allowlist: these roles get no `-s` flag, so a command that fits the default sandbox (a `go test`, a `./build.sh` in the workspace) executes with **no prompt at all**, and the no-execution rule for `review`/`analyze` is enforced by their role instructions alone, nowhere in the launch flags. It shows neither spinner nor ❯, so `AgentIsWorking` and `PaneShowsRecoverableIdle` both answer no and no other road sees it at all; only the 600s task timeout fires, recording the node `timed-out` — the clock, not the cause (2026-09-14, is-operations-gateway: a review node burned 602s at a prompt asking to run Playwright outside its sandbox, then the run looped). Detected **tail-anchored** (`CodexApprovalPromptLive`: the marker plus "Press enter to confirm or esc to cancel" within the last two non-empty lines) like the trust prompt and for the same reason — Codex draws it inline, so the marker alone outlives the answer in scrollback and would fire an Escape, Codex's interrupt, into every later turn. Polled every 15s (`codexApprovalCheckSecs`) over live Codex read-only roles; needs **no pending inbox**, since the agent has already consumed its request | **Acts, not alerts** — `DenyCodexApproval` sends Escape, the prompt's own "No". The answer is fixed, not judged — not because the policy forbids execution (it does not) but because a read-only role is never to be *granted* escalation, so the only correct answer to its prompt is no; whatever it should not have run in-sandbox, the policy never stopped and this watchdog never sees. Logs `approval-denied` (warn) and sends one rate-gated `approval-denied` event to edit naming the role. Two siblings share the detector: the injection guard (`guardInjection`) answers the same prompt when a wake lands on it and defers the payload (`ErrInjectionSkipped`; source `auto-deny`, event `approval-prompt`), and `ClassifyPane` reports it as `PaneApprovalPrompt` **ahead of** the error test, because that test matches "Error" anywhere in scrollback and a prompt below an old error line would otherwise be restarted rather than answered | `MUXCODE_CODEX_APPROVAL_WATCHDOG_DISABLE=1` disables; the interval is a constant | `approval-denied` (daemon); `approval-prompt` (`auto-deny`, on the injection road) |
| Agent-defs (definition + Codex sandbox) | A running agent whose **launch-time state** no longer matches what is installed. Two stamps, both written by `RunAgentLaunch` to per-session files that survive the daemon restart `./build.sh` triggers: the resolved definition file's hash (`agentdef-<role>.hash`, `bus/agentdefs.go` — a missing stamp is seeded as the baseline, not a change) and, for a Codex agent, a hash of its sandbox flags (`LaunchSandboxFingerprint` over `codexSandboxArgs`; `launchsandbox-<role>.hash`, `bus/launch_sandbox.go` — a missing stamp counts as **stale**, since the launch predates stamping). The sandbox is compared with what the **installed** binary would launch now — `muxcode agent sandbox-fingerprint <role>...` run on the `muxcode` on PATH (`SandboxFingerprinter`, wrapped by `backgroundProbe` so the subprocess runs in a goroutine, never on the poll loop and never two at once — each check takes the last finished answer; its 30s timeout is the keepalive age at which `muxcode watch --monitor` relaunches a daemon, and inline it stalled delivery and dispatch. Any answer, failed or successful, stands for the 300s cooldown; a new binary or a role→provider change re-probes at once, and a successful answer expires because the fingerprint follows inputs the binary key misses — symlinked roots, the Go caches, the config file. A role the probe has no answer for keeps its last one, `installedSandbox`) — not with the daemon's own code, because an install made inside a Codex build sandbox cannot restart the daemons ([MUX-161](requirements/completed/MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md)). A running agent keeps the sandbox it launched with, so this is the only road an install reaches it: on 2026-10-16 is-admissions-gateway's build agent still had no network three days after PR #167 granted it. Polled every 10s (`agentDefsCheckSecs`) over own-window roles other than `edit`/`auto`, skipping mid-reload and harness roles | Reloads the agent in place once `AutoReloadSafe` holds: no reload under way, no pending actionable request, no live task, and an idle pane — `IsAgentIdle` on Claude, whose `❯` is reliable; on any other provider `paneSafeToReload` reads the pane instead (readable, not working, at no Codex approval/trust/update prompt; an unreadable pane is **unsafe**), because Codex's `IsIdle` is constantly false and gating on it had deferred every Codex definition reload forever. Every reload toward one installed state — definition hash **and** sandbox fingerprint, one target — draws on one budget: 300s cooldown, cap 3 (`reloadDue`), so a definition change cannot slip past a sandbox reload's cooldown and a reload that never lands the new stamps cannot loop; at the cap it gives up once and names the manual fix (`muxcode reload <role>`). The budget continues when a target only learns a sandbox it had no answer for yet (same definition, `reloadTarget.continuedBy`) — an unknown→known transition used to reset the attempts — and only a real install change starts a fresh one. A dead agent needs none of this — `checkAgentHealth`'s restart re-stamps | `MUXCODE_AGENTDEFS_WATCH_DISABLE=1` disables both comparisons; interval and budget are constants (`agentDefsCheckSecs`, `autoReloadCooldownSecs`, `autoReloadCap`) | `agent-defs-reload` (definition, or both), `codex-sandbox-reload` (sandbox alone), `agent-defs-reload-gave-up` (warn, once per target), `sandbox-fingerprint-failed` (warn, once per probe attempt); on the launch side `agent-def-stamp-fail`, `launch-sandbox-stamp-fail` |

**The idle-task rescue** (`checkIdleTaskCompletionAt`, `daemon/daemon.go`). A hook-provider agent sitting at its prompt with an in-flight task it never answered is rescued in two steps, each after a 30 s grace period (`idleTaskGracePeriod`): its request is re-queued (`idle-task-retry`), and if it is still idle and unanswered its requester is sent an `event:no-answer` notice and the task is timed out (`idle-task-rescue`). A late real reply still completes the task. Both rows end with the task id — `… (idle 33s, task <id>)`, `… (idle 33s, retry exhausted, task <id>)` — from one formatter, `bus.IdleRescueRowDetail`, which is what lets `diagnose` name a rescued request ([`rescued-unanswered`](#agent-diagnostics), MUX-255). The re-queue carries **the task's own id** and is sent past the duplicate guard (`bus.SendForce`, MUX-255): a plain `Send` was refused by that same in-flight task, so until then the retry re-queued nothing, and a fresh id would leave the agent's reply unable to close the task.

| Rescue step | Rule (MUX-255) |
|-------------|----------------|
| Re-queue | Only when the request is no longer queued (`bus.TaskRequestQueued`, read under the inbox capacity lock; `requeueIdleTask`). A request still waiting unread is not queued twice — the wake alone is its retry, so the agent's next read never returns two copies |
| Before counting | `bus.TaskRequestQueued` first restores a stranded `.consuming` or `.consuming-id` file — one a reader left when it died mid-read — to the head of the inbox, newer arrivals after it, under the same lock (`recoverStrandedConsuming`), with an `inbox-stranded-restored` row (warn, source `bus`). A file that cannot be restored is an error, never "queued", and leaves the retry unspent |
| A failed re-queue | Leaves the retry unspent and writes no `idle-task-retry` row; the next check tries again |
| A failed wake | Also leaves the retry unspent (`retryIdleTask`): for a request still queued the wake is the whole retry, and after a re-queue the next check finds it queued and only wakes again |
| The `no-answer` notice's pane capture | Scrubbed before it is truncated (`bus.ScrubForRole`): ANSI escapes stripped, credentials always, PII for the sensitive roles |
| The `idle-task-rescue` row | Written only after the `no-answer` notice is sent; a failed send writes no row and does not time the task out |
| The timeout write | Follows the notice. `bus.TimeoutTask` returns its error; a failed write is retried on the next check without a second notice (`idleTaskNoticed`) |

| The rescue leaves a task alone when | Why |
|-------------------------------------|-----|
| The role's provider is on the scrape road | Another road reads its pane |
| The role is excluded — `run` by default, `MUXCODE_IDLE_RESCUE_EXCLUDE` to change the list | A script runner sits idle while its command runs |
| A graph run owns the task (`bus.GraphOwnsTask`) | The executor supervises it — see [the graph section](#graph-orchestration-control-plane) |
| The task is under 10 s old, or the pane is active | Too soon, or the agent is working |
| **The role owns live background work** ([MUX-240](requirements/completed/MUX-240-idle-task-rescue-acts-on-a-role-with-live-background-work.md)) — a running `muxcode proc` whose process is alive, or a spawn worker it started that is still starting or running (`bus.LiveBackgroundWork`; graph workers are not counted), or, for a Claude agent, a background shell under its `claude` process other than its inbox listener ([MUX-253](requirements/completed/MUX-253-idle-rescue-times-out-an-agent-waiting-on-a-background-shell.md), `bus.ClaudeBackgroundShell`, below) | A role at its prompt while its own proc or worker runs is waiting on that work, not ignoring the request. Before this it was re-queued a second copy of work it was already doing, and its requester was then told it never answered |

One more condition declines the rescue, and it acts at a later step than the rows above:

| Condition | What it stops |
|-----------|---------------|
| **The pane shows an agent exit banner** that no relaunch has followed (`bus.PaneShowsExitBanner`, the agent-health road's own reading) | **The notice and the timeout only.** It is read at the second step, after the re-queue has happened. A dead agent is the agent-health road's to report; the notice used to carry the dead pane's last 50 lines as if they were an answer |

Live background work, in the table above, stops **both** steps: no re-queue, no notice, no timeout from this road. When that work ends and the role is still idle and unanswered, the rescue proceeds as before from a **fresh** grace period.

Each decline writes one `idle-task-rescue-declined` row per task per episode — not one per 10 s check — naming the role, the task, the requester and the reason: the proc or spawn, or the exit banner. A declined task's own timeout still bounds it.

**A Claude background shell is the third kind of live work** (MUX-253). On 2026-12-04 the commit agent, waiting at its prompt on a background CI watch, was re-queued and its requester told it never answered; it answered 1 m 34 s after the timeout notice. `bus.ClaudeBackgroundShell` reads the process tree:

| Step | Detail |
|------|--------|
| Find the agent | tmux `pane_pid`, then `ps -axww`, then the first `claude` process under the pane |
| Count | `claude`'s direct children that have Claude's snapshot-shell shape, `bash -c source ~/.claude/shell-snapshots/… eval '<command>'` |
| Exclude the listener | By its `eval` command, `muxcode inbox --poll --loop` (`runsListener`) |
| Never counted | MCP servers and `caffeinate` — they do not have that shape |
| Non-Claude providers | Read nothing |

A foreground tool call has the same shape, which is why the answer means background work only while the agent is idle at its prompt — the only time the rescue asks. The decline row names it `shell pid <n>: <command>`, and the grace period restarts when the shell exits, as for a proc.

- **An unreadable tree** — no pane pid, `ps` fails, or no `claude` under the pane — is not read as "no work" in silence. The rescue proceeds as before and writes one `idle-task-rescue-live-work-unknown` row per task (`LiveBackgroundWorkDetail` returns the read error).
- **At task expiry** (`checkTrackedTasks`), when the role still has live work, the `task-timeout` row and the daemon console line end with "— `<role>` was still waiting on its live background work: `<work>`".
- **Not covered:** the stall re-drive (`task-stall-redrive`) does not ask about live work; it force-redrove the waiting agent twice in that incident.

**The agent-defs watchdog and a graph run** ([MUX-217](requirements/completed/MUX-217-agent-defs-reload-races-a-graph-dispatch-and-clears-it.md)). A reload relaunches the agent, and every launch clears the role's in-flight tasks, so a reload that lands beside a graph dispatch fails the node. Three rules keep them apart:

| Rule | How | Lifecycle row |
|------|-----|---------------|
| The watchdog defers while a running graph run needs the role | `AutoReloadSafe` also asks `bus.GraphNeedsRole`: a send node for the role that is owned now, ready, or fed by a ready or running node — looking through condition and join nodes, and counting a completed predecessor not yet routed; a feeder parked at a human gate does not count. A deferral spends no reload budget, so the reload fires on the first check after the run releases the role. There is no opt-out | `agent-defs-reload-deferred`, once per role, run and node |
| The marker is reserved at the check | `checkAgentDefs` takes the reload marker (`bus.ReserveReload`) before it schedules the reload, and `ReloadAgentReserved` carries the reservation through the relaunch. The marker used to be taken inside the reload's goroutine, after `checkGraphRuns` — later in the same poll iteration — could already have dispatched | — |
| The executor holds a send node while its role is reloading | A send node whose role, or host window, carries a live reload marker stays ready and is retried each tick; a stale marker never holds. This covers manual reloads and health restarts too, which take the same marker | `graph-dispatch-deferred`, once per reason |

On 2026-11-13 a build installed an edited `test-runner.md`; the watchdog's check passed, the executor dispatched the test node in the same tick, and the relaunch two seconds later cleared the dispatch — the node failed three seconds after it started and no suite ran. The launch-time clearing itself is [MUX-196](requirements/completed/MUX-196-agent-launch-expires-in-flight-graph-dispatch.md).

**What a launch clears, and what the executor does about it** (MUX-196). Every agent launch looks at the in-flight tasks addressed to its window (`ClearInFlightTasksForRole`) and writes one row per task:

| Task's request | Launch | Row |
|----------------|--------|-----|
| No receipt, still in the inbox | Kept in flight on its own clock — the relaunched agent reads and answers it | `inflight-task-kept` (`consumed=no`) |
| Has a receipt — the prior instance read it | Timed out, with the relaunch recorded as the cause (`Task.ClearedBy`) | `inflight-task-cleared` (`consumed=yes`) |
| No receipt and no longer in the inbox | Timed out the same way | `inflight-task-cleared` (`consumed=no, its request is gone from the inbox`) |
| No receipt, and the inbox could not be locked or read | Kept — a failed read is no proof the request is gone | `inflight-task-kept` (warn, naming the error) |

The inbox is read under its capacity lock, the one the partial consumes hold, and a `.consuming` file (a full drain mid-read) counts as queued.

A graph send node whose dispatch was cleared is not failed while its own `timeout_secs` lasts (`continueAfterRelaunch`, `bus/graph_exec.go`). The executor **sends the dispatch again** on a task holding what is left of the allowance (`graph-dispatch-resent`), waiting first for a live reload marker to clear. A **node whose work must not run twice is never re-sent** — every commit action but `pr-read`, a tracker write (`jira-write`, `confluence-write`, `issue-write`) and any deploy node (`nodeRequiresGate(n) || isDeployNode(n)`, the validator's own gate predicate plus deploy): the prior instance may have half-run it, so that node is held for a late answer instead (`graph-dispatch-held`). A late answer to the cleared dispatch finishes the node, and the re-send is expired and withdrawn from the inbox if still unread, so the work is not done twice. Past `timeout_secs` the node fails, naming the relaunch — on a node's explicit `timeout_secs` deadline too, which is checked first and would otherwise read as a bare `node timeout` (`explicitTimeoutReason`). Before MUX-196 every launch timed out every in-flight task for the role and the node failed on the spot — 250 s into a 3600 s `ci-watch` on 2026-09-28, for a request the relaunched agent answered 80 s later.

Core code: `daemon/daemon.go` (`checkActiveWatchdog()`, `checkStuckProviders()`, `checkTrackedTasks()`, `checkStuckPermissions()`, `checkStalledTasks()` with `noteStallSighting()`/`forgetCompletedTasks()`, `checkCodexApprovals()`, `checkAgentDefs()` with `autoReloadRoles()`/`reloadDue()`/`recordReload()`/`installedSandbox()`, `backgroundProbe()`, `reloadTarget.continuedBy()`), `bus/agentdefs.go` (`StampAgentDefHash()`, `AutoReloadSafe()`, `paneSafeToReload()`), `bus/launch_sandbox.go` (`LaunchSandboxFingerprint()`, `StampLaunchSandbox()`, `SandboxFingerprinter()`, `ParseSandboxFingerprints()`), `cmd/agent.go` (`sandbox-fingerprint`; pinned by `TestCheckAgentDefs_*` in `daemon/agentdefs_sandbox_test.go`, `TestLaunchSandbox*`/`TestSandboxFingerprinter_RetriesFailedProbe`/`TestSandboxFingerprinter_RefreshesSuccessfulProbe` and `TestAutoReloadSafe_*`), `bus/stuck.go` (`PaneShowsProviderLoop()`, `PaneShowsPermissionBlock()`), `bus/provider_codex.go` (`codexApprovalPromptLive()`, `DenyCodexApproval()`, `CodexRoleIsReadOnly()`, `PaneApprovalPrompt` in `ClassifyPane()`, `guardInjection()`), `bus/task.go` (`TaskExpired()`), `bus/dedup.go` (`HasInFlightTaskForRole()`, `FindInFlightTask()` — both ignore expired tasks).

**No road re-drives a working pane** ([MUX-171](requirements/completed/MUX-171-stall-watchdog-redrive-kills-busy-claude-tool.md)). Every forced wake ends in `SendWakeUpWithText`. On the **Claude self-poll road** that types into the pane behind an Escape preamble — Claude's tool-interrupt key — so waking a *busy* Claude agent kills the command it is running. Listenerless providers never reach it: `SendWakeUpWithText` returns `provider.SendWakeUp` first when `SelfPollsInbox()` is false (`bus/notify.go:872–875`), and Codex hook delivery goes through `guardInjection` plus `injectWakeSentence` instead. **The policy is broader than the mechanism** — no working pane is re-driven on any road, because an interrupted turn is a lost turn whatever the provider. Two predicates keep that from happening, and they answer different questions:

| Predicate | Question | Where |
|-----------|----------|-------|
| `AgentIsWorking()` (`bus/timetrack.go`) | Is a turn **live right now**? Positive evidence — a spinner or "esc to interrupt" — read provider-aware via `paneShowsAgentWorking(…, IsClaudeTUI(p))`, so an idle Codex or OpenCode pane is never mistaken for busy | `ForceDeliver` entry, `RedriveTask`, the stall watchdog |
| `PaneShowsRecoverableIdle()` (`bus/diagnose.go`) | Is the pane **finished at its prompt**? `❯` present *and* not thinking | the stall watchdog's at-rest confirmation, `checkParkedInput`, `checkPaneSweep` |

Both read only `paneLiveTail()` — the live footer, not the scrollback `capture-pane -S` also returns — because a quoted spinner or an old "esc to interrupt" line sitting anywhere above an idle prompt would otherwise refuse recovery on that pane forever.

The guard sits at `ForceDeliver` **entry**, above the unnotified-inbox branch, so an ordinary pending row is withheld mid-turn too; `RedriveTask` repeats it so `deliver --force`, receipt-gap recovery and remote callers all inherit the rule. A busy pane is a **skip** — nil error with `Skipped` set, logged `deliver-skipped-busy`/`redrive-skipped-busy`/`stall-skipped-busy` — never the idle gate's error, and `--force` overrides the idle-prompt gate but never this one. `PaneHasIdlePrompt` is not sufficient on its own: Claude Code renders the `❯` composer *while a tool call runs*, and on 2026-09-09 the stall watchdog read that as idle and killed the run agent's integration script twice, 61 s apart.

#### tmux exhaustion

A tmux server at its open-file limit, or a machine at its pty ceiling, refuses new panes. Until
[MUX-254](requirements/completed/MUX-254-tmux-server-fd-exhaustion-fails-spawns-as-exit-status-1.md)
muxcode reported that as "splitting window: exit status 1" and warned of nothing beforehand. The
limits themselves, and how to read and raise them, are in
[Configuration → tmux server open-file limit](configuration.md#tmux-server-open-file-limit).

**The error carries tmux's own words.** Every call through the shared runners goes through
`runTmux` (`bus/tmux.go`), so a failure is a `*TmuxError` holding tmux's stderr; its text reads
"<exit status>: <tmux's text>". `ClassifyTmuxExhaustion` (`bus/tmux_exhaust.go`) reads only a
`TmuxError`'s stderr:

| Text in tmux's stderr | Ceiling |
|-----------------------|---------|
| `Too many open files` | The tmux server's open-file limit |
| `Device not configured` | The machine's pty ceiling |
| Anything else | None — the error is returned as it is |

The same text from muxcode's own file work is never blamed on tmux, since it is not a
`TmuxError`.

**Pane-creating calls report it.** `NoteTmuxFailure` wraps an exhaustion error as
"<ceiling> reached — <tmux's error>" and reports the episode. It is called at spawn start
(`abortSpawnStart`, so the `spawn-start-failed` row and the graph node's failure name the
cause), session launch, window creation, the control pane, hold windows, modals and popups. A
graph node whose worker cannot start fails on that first failure, as before
(`failClosed`); what changed is that the failure says why.

**One episode per ceiling.** Episodes live in `tmux-exhaustion.json` in the bus directory — a map
keyed by ceiling, read by `diagnose` and `session status`.

| Rule | How |
|------|-----|
| One row and one alert per episode, across processes | Every transition (open, escalate, renew, end) goes through `updateTmuxEpisodes`, which takes a lock on `tmux-exhaustion.lock` and rereads the file under it — the daemon and any CLI whose pane failed share the state |
| Escalation | A warning that becomes an exhaustion writes one more row and alert. A renewal never demotes an episode |
| Independence | The ceilings do not touch each other: a descriptor warning never changes a pty episode |

Opening or escalating writes one lifecycle row and sends edit one event (action
`tmux-exhaustion`) naming both remedies: close sessions, or raise the limit and restart the
server. Renewals are silent.

**The daemon's load check** (`checkTmuxLoad`, through `bus.TmuxLoadWatch`) runs every 60 s. Each
probe is bounded by a 3 s timeout, so a wedged server cannot hang the daemon.

| Reads | From |
|-------|------|
| Server pid | `tmux display-message -p '#{pid}'` |
| Descriptor count | `/proc/<pid>/fd`, else `lsof -p <pid> -F f` |
| Limit | `/proc/<pid>/limits`, else a `tmux run-shell 'ulimit -n'` child; cached per server pid, since a server's limit does not change and `run-shell` fails at exhaustion |

| Reading | What the check does | Lifecycle row |
|---------|---------------------|---------------|
| At or past `MUXCODE_TMUX_FILES_WARN_PCT` (85) | Opens or renews an open-file warning | `tmux-files-warning` (source `tmux`), on opening |
| A pane fails on a ceiling | Opens or escalates that ceiling's episode (from `NoteTmuxFailure`, not the check) | `tmux-exhausted` (source `tmux`) |
| Below the threshold | Ends the open-file episode, unless a failure renewed it after the reading | `tmux-load-recovered` (source `daemon`) |
| A pty episode, or any episode while the load is unreadable | Ends after 600 s without a new failure — the reading cannot see these recover | `tmux-load-recovered` |
| The load cannot be read | Says so once per unreadable stretch; exhaustion is still caught when a pane fails | `tmux-load-unreadable` (source `daemon`) |

The server is shared by every session on it, so each session's daemon tells its own edit. There
is no early warning for the pty ceiling.

**`muxcode diagnose`** adds a finding with failure mode `tmux-exhaustion` (`checkTmuxServerLoad`):
a warning near the limit, critical when any ceiling is exhausted. An exhausted ceiling leads the
summary, and each ceiling involved lists its remedies.

Core code: `bus/tmux.go` (`runTmux`, `TmuxError`), `bus/tmux_exhaust.go`
(`ClassifyTmuxExhaustion`, `NoteTmuxFailure`, `ReadTmuxLoad`, `ReportTmuxExhaustion`,
`TmuxLoadWatch`, `FormatTmuxServerStatus`), `daemon/daemon.go` (`checkTmuxLoad`),
`bus/diagnose.go` (`CollectTmuxServer`, `checkTmuxServerLoad`).

#### Frozen-agent watchdog

A Claude agent whose TUI has hung — the process alive, every keystroke ignored — is out of
reach of every recovery road that types into the pane: `deliver --force`, `reload` and
`resume --force` all go through `tmux send-keys`, and the health sweep restarts only a dead
pane. [MUX-241](requirements/completed/MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md)
adds a watchdog that recovers one by killing the process.

**The signal** (`checkFrozenAgents`, `daemon/frozen.go`), decided by the user on 2026-12-04. All
four must hold continuously for `MUXCODE_FROZEN_AGENT_SECS` (300; `0` turns the watchdog off):

| Condition | Read from |
|-----------|-----------|
| The agent is alive | The health probe |
| It reads as active, not idle | The provider's idle probe |
| It holds an unread request, or one it consumed and never answered | `bus.PendingRequests`. A consumed request whose task timed out on its own clock (`checkTrackedTasks`, 600 s by default) still counts as owed for an hour after it was sent, so a freeze several minutes into a request keeps its signal. Not owed: a task with `cleared_by` set (a relaunch cleared it), or with `withdrawn` set — a reason string written by a graph cancel, including on a task that had already timed out, and by a relaunch for a consumed task that had already timed out. A relaunch's withdrawal leaves the task's status and `cleared_by` as they were, so the graph's relaunch re-drive is unchanged; a completed task is never touched |
| Its visible pane is byte-identical | A capture every tenth of the threshold, at most every 30 s; any change restarts the clock |

A live turn redraws its spinner counter every second, so a working agent is never static, and a
static pane with nothing waiting is not a freeze.

An inbox or task list that cannot be read is an error, never "nothing owed": the role is not
judged that sweep, and a drain check decides nothing and is retried on the next one, its first
failure logged once as `frozen-agent-drain-unreadable`.

**Never judged:** edit; a hosted role, a spawn worker, a role with no window; a stopped,
reloading, restart-verifying, harness or health-excluded role; and any non-Claude provider —
their idle probes are not trusted for this, and they cannot resume.

**Live background work holds the watchdog off**
([MUX-270](requirements/completed/MUX-270-frozen-watchdog-kills-an-agent-waiting-on-live-background-work.md)).
A Claude agent that starts a long command in the background and waits for it has a static pane
and an owed request, and is not frozen. Before a role is counted frozen the watchdog asks the
idle rescue's own definition of live work (`bus.LiveBackgroundWorkDetail`, one definition, not a
second): a running `muxcode proc`, a spawn worker, or a background shell under its `claude`
process other than its inbox listener. The registries and the process table are read once per
sweep (`bus.LiveWorkSnapshot`), the pane pid once per role.

| Case | What the watchdog does | Lifecycle row |
|------|------------------------|---------------|
| The role owns live background work | Its static spell is reset: no detection, no kill, no restart counted. The threshold counts from the end of the work | — |
| Its only background shell is the inbox listener | Not live work: judged as before | — |
| The process tree cannot be read | No known work: judged as before | `frozen-agent-live-work-unknown`, once per role per spell. The spell counts as reported only once the row is written (`LogLifecycleChecked`), so a failed write is retried |

The hold has no limit, and a long one is reported, never killed. An **episode** starts the first
sweep live work holds the role, and ends the first sweep it does not, or when the role goes idle,
owes nothing or is no longer watched.

| Within an episode | What happens | Lifecycle row |
|-------------------|--------------|---------------|
| The pane has been static for the threshold — a detection the work prevented | One row naming the work, once per episode; a failed write is retried | `frozen-agent-held` |
| The episode has lasted `MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS` (3600; `0` off), measured from its start | Edit gets one `agent-live-work-long` alert naming the role, the work and the duration. No kill, no restart counted | `frozen-agent-live-work-long` |

Each episode's alert is queued under its own key, persisted and retried like the watchdog's
other alerts, so a full inbox delays it and a later episode never replaces it. The alert never
kills: the watchdog cannot tell a long job from a hung one, so it tells a person.

The incident: on 2026-12-21 the run agent was waiting on a background integration script,
which the idle rescue correctly left alone (`task-timeout`, "still waiting on its live
background work"). Ten minutes later this watchdog killed it, taking the script with it.

**The response** is `bus.KillAgent`, the same road as [`muxcode kill`](agent-bus.md#muxcode-kill):
SIGTERM, then SIGKILL, then a resume-first relaunch. The daemon does not force it: the kill
goes through `KillAgent`'s moving-spinner check, so an agent that resumed a live turn between
detection and recovery is not killed (`frozen-agent-recovery-refused`). With
`MUXCODE_AUTO_RESUME_DISABLE=1` the daemon's recovery relaunches fresh; a manual `muxcode kill`
still resumes.

| Event | What happens | Lifecycle row (source `daemon`) |
|-------|--------------|---------------------------------|
| A freeze, fewer than 2 recoveries for the role in the last hour | Kill and relaunch | `frozen-agent-detected` (the evidence: how long static, the unread and unanswered ids, the pane's scrubbed last line), then `frozen-agent-restarted`, `frozen-agent-restart-failed`, or `frozen-agent-recovery-refused` when the kill was refused |
| A further freeze inside the hour | Left alone; edit gets one `agent-frozen` alert with the evidence and the manual command | `frozen-agent-giveup`, once |
| The relaunched agent read the requests it froze on, within `MUXCODE_FROZEN_DRAIN_SECS` (120) | Nothing more | `frozen-agent-drained` |
| It has not | One re-wake | `frozen-agent-rewake` |
| It still has not, a second deadline later | Edit gets one `agent-undrained` alert | `frozen-agent-undrained` |

**The cap survives a daemon restart, and fails closed.** `<bus dir>/frozen-attempts.json` holds
the recoveries of the last hour and the gave-up flag per role, and the alerts not yet delivered.
A restarted or upgraded daemon reads it, so it cannot grant extra kills inside the hour.

| State of the file | What the watchdog does | Lifecycle row |
|-------------------|------------------------|---------------|
| Missing | A first run: no attempts yet | — |
| An attempt cannot be written before its kill | The freeze is not acted on and the attempt is not counted | `frozen-agent-recovery-withheld` |
| Unreadable or malformed | Not read as "no attempts": no agent is recovered automatically until it can be read, and the file is never overwritten while unread | `frozen-agent-state-unreadable` once per spell, `frozen-agent-recovery-withheld` for each freeze withheld, `frozen-agent-state-restored` when it reads again |
| A change other than a kill cannot be written — an alert queued or delivered, a give-up | The change still takes effect in memory | `frozen-agent-state-unsaved` |

**An alert is never lost to a full inbox, or to a restart.** The two alerts to edit
(`agent-frozen`, `agent-undrained`) are queued and retried on every sweep until a send
succeeds. Each is persisted with its message, so a retry after a restart sends the same message
id. One is removed only once delivered, or once found already in the session log or edit's
inbox — a send that landed just before a crash is not repeated. The first failure logs
`frozen-agent-alert-failed` with the error; a later success logs
`frozen-agent-alert-delivered`.

Each sweep takes one snapshot of pending work (`bus.PendingWork`: the in-flight tasks listed
once and indexed by destination), shared by the drain checks and the detection.

The drain check covers unread requests only. A request the frozen agent had consumed and not
answered is cleared at launch (`inflight-task-cleared`) and is not delivered again — launch
behaviour that MUX-241 leaves as it was.

**`muxcode diagnose`** names `muxcode kill <role>` as the remedy for a Claude pane that ignores
keystrokes, and reconciles a pane's "N shells still running" indicator against the agent's
process tree (`shell_reconcile`), so a stale indicator is not read as a live hang. It agrees
with the watchdog on live work (MUX-270): the report carries live-work evidence at role level
(`LiveWork`, also when the task has expired or there is none), and for an active agent with live
background work the last remedy reads "A long job, not a frozen agent … let the work finish",
not `muxcode kill`.

Core code: `daemon/frozen.go` (`checkFrozenAgents`, `respondToFreeze`, `checkFrozenDrains`),
`bus/kill.go` (`KillAgent`, `FindAgentProcess`), `bus/inbox.go` (`PendingRequests`, `PendingWork`),
`bus/diagnose.go` (`reconcileShellIndicator`).

### Agent diagnostics

`muxcode diagnose <role>` is the operator's root-cause tool for an agent that is not responding. It collects evidence from five sources — agent state, inbox, the notification pipeline, daemon health, and the lifecycle timeline — and pattern-matches against twenty known failure modes: `no-consumer`, `consumed-unanswered`, `rescued-unanswered`, stale notified IDs, missed send-keys, idle detection failure, daemon not waking, post-restart wake gap, provider mismatch, reload marker stuck, pending input blocking, active with stale messages, `wake-blocked-by-task`, no actionable messages, daemon dead, agent down, receipt gap, `binary-daemon-version-mismatch`, `tmux-exhaustion` (a tmux server at or near a ceiling, [MUX-254](#tmux-exhaustion)), and unexplained stuck inbox. The report also lists the role's **in-flight tasks** (`in_flight_tasks` in `--json`), each with any answer already found and whether the shared wake gate blocks on it (fields `blocks_wake`, `received`, `stalled`, `redrives` and `watchdog_gave_up`, and since MUX-253 `live_work` — the role's live background work, shown in the text report as "waiting on live background work"). For a provider whose `IsIdle` is a constant rather than a pane reading (Codex, OpenCode — `idleProbeConstant`), `active-with-stale-messages` is not emitted: "not idle" is no evidence about such an agent, and on 2026-09-25 that finding sent the operator to look for a busy agent while the real blocker — an in-flight task the unforced wake refused on — went unnamed ([MUX-192](requirements/completed/MUX-192-stale-in-flight-task-starves-codex-delivery.md)). Those roles get `wake-blocked-by-task` instead, which fires only on the gate's own decision, names the blocking task and the listenerless road, keeps other tasks as context, and recommends `deliver --force` by task. Output is a Dracula-coloured report by default or JSON (`--json`); `--all` renders a summary table for every agent; the exit code is non-zero on a critical finding. Any agent may run it on a peer — edit runs `muxcode diagnose commit` when a delegation times out.

Three design rules keep the verdict honest, each learned from a wrong one:

- **Delivery-model aware.** The checks that reason about a daemon wake (`daemon-not-waking`, `post-restart-wake-gap`) are gated on `bus.AckDeliveryActive()` — the same definition the daemon uses. Under the receipt cutover no daemon wake follows an `inbox-notify` (agents self-poll; receipts are the evidence), so timeline-gap annotation is suppressed there and `receipt-gap` covers the model instead. Diagnose carrying its own stale model of delivery is what once made it print a red "expected idle-wake, got none" per notify on healthy sessions: `idle-wake` is emitted only by `checkIdleAgents`, the very function the cutover bypasses.
- **No false clean verdicts.** `checkUnexplainedEvidence` is a verdict-consistency backstop registered **last** in `diagnosticChecks`, reading the findings the earlier checks produced. If an agent holds actionable messages unconsumed past `diagnoseStuckInboxSecs` and nothing else fired, it reports `unexplained-stuck-inbox` as critical rather than "No issues detected". The invariant is asserted at the verdict, not per pattern, because the same false-clean bug recurred three times from three *different* missing detectors — an honest "unexplained" beats a clean bill of health over a wedged agent. `TestRunDiagnostics_NeverCleanWithStuckInbox` pins it.
- **A version mismatch is a warning, not an explanation.** `binary-daemon-version-mismatch` ([MUX-138](requirements/backlog/MUX-138-github-versioning-releases.md)) fires when a live daemon's recorded `daemon.version` is not the same build as the binary running diagnose, or when it recorded none — an unstamped daemon predates the feature; the remedy is `muxcode upgrade-daemons` or `./build.sh`. The backstop deliberately does not count it as the explanation for a stuck inbox — it is true of every session between an install and its rollout — so both findings appear together.

The **falsely clean** verdict over a dead agent is closed: `checkAgentDown` leads with a critical `agent-down` finding, pinned end to end by `scripts/test-diagnose-dead-agent.sh` ([MUX-006](requirements/completed/MUX-006-diagnose-false-clean-verdict.md)). The **falsely specific** verdict over a role nothing can read for is closed too ([MUX-145](requirements/completed/MUX-145-messages-routed-to-windowless-role.md)): such a role's stranded inbox used to read as a critical `receipt-gap` prescribing `muxcode deliver <role> --force` into a pane that does not exist, and with the inbox drained as "No issues detected".

- **No consumer is its own verdict.** `AgentState.NoConsumer` (`no_consumer` in `--json`) is `!RoleHasConsumer` for the role's inbox — no window, no `--poll`/`--wait` listener, no running headless agent; an unreadable window list is indeterminate and reads as having one. `checkNoConsumer` is ordered **before** `receipt-gap` and does not key on the inbox: an empty one is a warning, stranded messages make it critical. Its remediation is to launch the role (add it to `MUXCODE_WINDOWS`, or run it headless) or stop routing to it, plus `muxcode inbox --role <role>` to discard the strays.
- **A remediation that cannot work is withheld.** While the role has no consumer, `RunDiagnostics` drops any finding whose remediation prescribes `muxcode deliver` (`prescribesDeliver`) — `receipt-gap` among them — because its evidence is the no-consumer finding's to explain. A windowed role with a real receipt gap, a windowless role running its own listener and a session whose window list cannot be read all still get `receipt-gap` as before. `send-no-consumer` rows join the report's timeline.

- **A request read and never answered is a finding, though the inbox is empty.** `consumed-unanswered` (`checkConsumedUnanswered`, MUX-232) reports an in-flight request that has a receipt, no answer, and is past the stall threshold (`TaskStalled`), naming the task and how many re-drives the lifecycle log shows for it — a warning, and **critical only on the stall watchdog's own `task-stall-giveup` row naming the task, written since the daemon last started** (`watchdogGaveUp`), when only the task timeout is left. The watchdog's retry budget lives in daemon memory and starts afresh on every start, so a give-up from before the latest `started` row proves nothing about the retries left now and reads as a warning. The count is never read as exhaustion: it adds the watchdog's re-drives to the executor's, which are separate budgets, the log rotates, and a restarted daemon starts its budget again. Its row is consumed, so no inbox check can see it: on 2026-11-17 three such requests left the `tibo` commit agent idle, two graph runs failed at 600 s, and the verdict was "No issues detected". Re-drives are counted from lifecycle rows that name the task — `task-stall-redrive … (task <id>)` and the executor's targeted `force-redrive`; a role-wide `force-redrive` row names no task and is not counted. The `in_flight_tasks` evidence carries `received`, `stalled`, `redrives` and `watchdog_gave_up`.

- **A request the rescue gave up on is a finding too, after its task has left the in-flight list.** `rescued-unanswered` (`checkRescuedUnanswered`, MUX-255) reports requests the idle rescue re-queued (`idle-task-retry`) or gave up on (`idle-task-rescue`) within the last hour (`diagnoseRescueWindowSecs`), never answered, while the role's inbox reads 0. It is critical once a rescue row names the request — the requester holds a `no-answer` and the request is lost — and a warning for a retry alone. It names each lost id; the remedy is to re-send each (the payload is in `muxcode tasks`), check the role runs a listener that only waits, and look at its pane for a `muxcode inbox` after the listener completed. On 2026-12-08 commit lost two requests and read healthy: the listener's receipt satisfied `receipt-gap`, the empty inbox satisfied every inbox check, and the rescue had already timed each task out of `consumed-unanswered`'s in-flight list. A task `consumed-unanswered` already reports is not repeated, and a request answered since — under its own id or another — is dropped. Evidence: `rescued_tasks` in `--json` (`CollectRescuedTasks`), read from the rescue rows' trailing task id; a row written before the rows carried one is skipped.

- **A held lock is not a stuck one.** The reload marker is a renewed lease, not a flag: its holder writes an owner token, refreshes the mtime every 20 s and releases only its own token (`acquireReloadMarker`, `renewReloadMarker`, `ownsReloadMarker`, `bus/reload.go`). `checkReloadMarkerStuck` reads it through `ReadReloadMarker`, whose `Stale` is `IsReloadMarkerStale` — the predicate the daemon's `CleanStaleReloadMarkers` uses, so the two cannot disagree about whether a lock is held ([MUX-194](requirements/completed/MUX-194-stale-reload-marker-cleanup-breaks-exclusive-lock.md)). A marker renewed within 60 s is `relaunch-in-progress`, info, with no removal prescribed; one past it is `reload-marker-stuck`, critical, and its remediation re-checks before any `rm`. Before, any present marker was critical with a bare `rm` — an instruction to delete a running relaunch's lock. Each cleanup removal that succeeds writes a `reload-marker-reclaimed` row naming the role, the age since its last renewal and the token; one that fails writes `reload-marker-reclaim-failed` with the error and is not counted. The finding prints the hold time because renewal runs in its own goroutine: it proves the holder's process lives, not that the relaunch progresses. See [`muxcode reload`](agent-bus.md#muxcode-reload).

Core code: `bus/diagnose.go` (`CollectEvidence()`, `RunDiagnostics()`, `diagnosticChecks`, `checkUnexplainedEvidence`, `checkConsumedUnanswered`). Cross-session use: [Remote session investigation](#remote-session-investigation).

### Auto-clear between tasks

Compaction (`/compact`) summarizes a conversation to keep it under the context limit. Auto-clear is the complementary lever for **episodic** roles: rather than compressing accumulated context, it discards it entirely once the task that produced it is done. The two are exclusive per role — `edit` and `auto` hold the user conversation and loop state, so they are hard-excluded from auto-clear and keep `/compact`.

The rationale is architectural rather than merely economical: each bus request is self-contained, and cross-task state already lives in `muxcode memory`. For a role that answers discrete requests, context carried between unrelated tasks is re-sent on every turn without informing anything.

**Trigger** — `checkAutoClear()` runs on the daemon poll loop, throttled to a 15s tick (finer granularity buys nothing against a 60s default quiet window):

1. Read enrolled roles (`MUXCODE_AUTO_CLEAR_ROLES`); return immediately when empty, which is the default.
2. For each role, find the last task completion and compare it against the per-role marker and the quiet window (`AutoClearDue`).
3. Evaluate the guard matrix (`AutoClearEligible`); a failing guard skips this cycle but leaves the trigger armed.
4. Inject `/clear` via `ClearAgent()`, write the marker, log an `auto-clear` lifecycle event.

**Completion detection** reads *both* stores, because neither alone covers every path: `bus/task.go` completed tasks carry `--wait`/`--track` delegations, while responded delivery statuses (`bus/delivery.go`) cover chain requests that never create a task. Each candidate is resolved back to the originating message so completions are attributed to the right window.

**Exactly-once** is enforced by the marker `auto-clear-{role}.last` in the bus directory: only work completed *after* its timestamp can trigger another clear, so repeated poll cycles cannot re-clear the same task. The marker is written only after a successful injection — a failed inject logs `auto-clear-failed` and leaves the marker untouched, so the clear is retried rather than silently swallowed.

**Delivery after a clear**: clearing does not detach the agent from the bus. The `Stop` hook relaunches the `muxcode inbox --poll --loop` listener on the next turn, and the daemon receipt-gap backstop covers the interval.

Core code: `bus/clear.go` (`AutoClearRoles()`, `AutoClearQuietSecs()`, `AutoClearDue()`, `LastTaskCompletion()`, `AutoClearEligible()`, `ClearAgent()`), `daemon/daemon.go` (`checkAutoClear()`), `bus/config.go` (`AutoClearMarkerPath()`). Manual path: `muxcode clear <role>`. Env vars in [Configuration](configuration.md#auto-clear-between-tasks).

### Graph orchestration control plane

An explicit DAG layer over the existing bus, added by MUX-014. Chains are linear and
first-match; graphs add fan-out, join barriers, branches, capped loops, and durable
multi-node runs that survive a daemon restart. Specialists are unchanged — a graph edge
delivers an ordinary bus message or spawn, so tool profiles, delivery-ack receipts, PII
scrub, and the watchdogs all still apply.

**Why it exists — the wake-per-step tax.** `--track` makes a *single* delegation
non-blocking, but multi-step work still routes through edit: every completion wakes it, and
it must hold the remaining plan in context. Edit's involvement in an N-step sequence is
O(N) wakes. The graph moves that routing into the daemon, so edit fires one `graph run` and
is interrupted only at human gates and terminal states.

| Node type | Behavior |
|-----------|----------|
| `send` | `SendNoCC` + tracked task for correlation |
| `spawn` | A persistent worker in the **session checkout** — the one tree build, test, review and commit operate on (`graphSpawnFn` → `StartSpawnOwned` with `worktree=false`; a detached worktree once handed a fix node a tree without the previous node's work, 2026-09-03, see `acquireSpawnWorker`). It persists across iterations (`parked` between seeds, reused by `ReseedSpawn`) and is **the run's one worker**: every `spawn`/`map` node of the run shares it (`reserveRunWorker`, keyed on run + base role — MUX-195), a node whose worker another node still holds waits `ready`, and a new run adopts the session's `idle` worker before spawning. When the run ends the worker is held `idle` for `MUXCODE_SPAWN_IDLE_SECS` and then reaped — see *Workers, stalls and the watchdog* below and *Agent Spawn Flow* above. Only a standalone `muxcode spawn start` cuts its own worktree (its default; `--no-worktree` opts out) |
| `map` | Dynamic fan-out over the item list — **serial by default**: items run one at a time on the run's single worker, results recorded in item order. `"workers": N` opts into N lanes, each taking the next item when its worker answers, capped by `MUXCODE_SPAWN_MAX_WORKERS` (fewer lanes, not a failure); negative `workers` fails validation. The queue (`MapLanes`/`MapNext`/`MapResults`/`MapPending`) is persisted before any worker is touched, so a restart mid-dispatch neither loses nor double-runs an item |
| `join` | Fan-in barrier — `all` / `any` / `quorum` |
| `condition` | Routes via `EvaluateConditions()` — the chain engine verbatim, no second dialect |
| `wait_human` | Blocks until `muxcode graph approve` releases it |
| `wait_event` | Parks at dispatch, released when the named bus event is observed |
| `graph` | Starts another template as a **linked child run** and finishes on the hand-off, without waiting for it (`runGraphNode`, `bus/graph_child.go`) — see "Graph nodes" below |

**Graph nodes — one run starting another.** A node `{"type": "graph", "graph": "<template>"}` hands
off to a second graph. The child is a run of its own: it gates, fails and is cancelled on its own,
and the parent's node succeeds as soon as the child exists, with
`Started graph run <id> (<template>) — follow it with: muxcode graph status <id>` as its output. A
child that could not be started fails the node with the reason.

| Property | How it works |
|----------|--------------|
| Template resolution | At the **parent's** launch, in the launching process: `freezeSubgraphs` resolves each graph node's template, validates it and stores it in the node's `subgraph`, recursively. The daemon that starts the child later does not share the launcher's working directory, so a project template (`.muxcode/graphs`) could not be resolved then. A missing or invalid child template therefore fails the parent's launch, and a template edited while the parent is in flight does not change the child |
| Cycles | A graph that would start itself, or a graph above it in the chain, is refused at launch, naming the node and the chain |
| Link | The child's `run.json` carries `parent_run` and `parent_node`; its trigger is the graph edge, with the parent's run id as the detail. `muxcode graph status <child>` prints `Started by: graph run <id>, node <id>` |
| Hand-off record | Before the child exists the parent writes `runs/<parent>/children/<child>.json` (`node`, `child`, `at`) and a `graph-child-handoff` audit row, read back (`recordChildHandoff`); a row that cannot be recorded removes the record and returns the error. One record per child, never changed, so a loop pass that starts another child leaves earlier links intact. It is the evidence tracker-grant inheritance rests on (MUX-256) |
| Creator | The child inherits the parent's `created_by`, not the daemon's. A user-launched chain stays one a peer may not cancel, and an agent-launched chain stays one whose gates that agent may not approve (`CheckCancelAuthority`, `CheckGateApprovalAuthority`) |
| Gate auto-approval | Never inherited. `--auto-approve` is the user's consent to one launch of one graph; a child of an auto-approved run waits at its gates |
| Intent | The node's interpolated `message` when it has one; otherwise the active spec's intent when the child is a `requires_spec` template; otherwise the parent's intent |
| Resume | Dispatch picks the child's run id up front (`NewGraphRunID`) and stores it as the node's task id, so a daemon that died between creating the child and finishing the node checks one path (`startChildGraphRun`). `run.json` exists at that id and loads: the child is adopted. It exists but cannot be loaded: the node fails naming the child, which the daemon cannot run, and no second child is started. It is absent: the child is created under that id. The check itself fails: the node stays running, `graph-child-lookup-failed` is logged and the next tick retries, since starting blind could start a second child. A loop that re-enters the node gets a new id and starts a new child |
| Validation | A graph node without a `graph` name is rejected, and so is `graph` or `subgraph` on any other node type |

```
1. muxcode graph run 50-spec-to-pr "implement PBP1-4915"
2. Template resolved (project > user > builtin), validated, run dir created
   under BusDir()/graphs/<run-id>/  — run.json, graph.json, nodes/<id>.json
3. Daemon poll loop: checkGraphRuns() -> bus.StepGraphRuns(session)
   (runs right after checkTrackedTasks so completions correlated this tick
    route their edges on the same tick)
4. Ready nodes dispatch: send -> SendNoCC + CreateTask; spawn/map -> acquireSpawnWorker
   (the run's own worker, else an adopted idle worker, else StartSpawnOwned within the cap)
5. Completion harvested via task/receipt correlation; outcome extracted
6. Outcome-keyed edge routed; join barriers evaluated; loop budgets decremented
7. State persisted before and after every transition
8. Terminal state -> run settled, edit notified once
```

**Resume is not a separate code path.** The executor tick is *stateless*: every
`StepGraphRun` reads the run, its frozen graph definition, and all node statuses fresh from
disk, so the first tick after a daemon restart **is** the resume scan.
`ScanInFlightGraphRuns` merely enumerates runs still marked running, and a per-node `Routed`
flag prevents a completion from being double-routed across a restart. There is no in-memory
scheduler to rebuild.

**A suppressed dispatch is adopted only by its owner (MUX-170).** Every graph dispatch is sent as
`daemon`, so the bus's in-flight dedup — keyed on `(from, to, action)` — suppresses a node's send
whenever *any* graph request to the same role and action is still open. `dispatchNode` used to adopt
whatever the lookup found, and a node then completed on the reply to a request another run had sent.
A task now records which node dispatched it (`Task.GraphRun` / `GraphNode`, copied from the message by
`CreateTask`), and adoption asks `Task.ownedByNode`:

| The suppressing request | What the node does | Lifecycle row |
|-------------------------|--------------------|---------------|
| In flight, this run and this node (a loop re-entry, a retry racing the prior pass) | Adopts it — the task is keyed to the queued message's id, the one the agent answers | — |
| In flight, another run or another node, or a task carrying neither field | Stays `ready` and retries each tick (`deferBehindForeignDispatch`); dispatches its own request once the blocker clears | `graph-dispatch-deferred` — `<node>: waiting for in-flight <id> <from>→<to>:<action>`, once per blocking task |
| Queued with no in-flight task | Adopted whichever node queued it: nobody else waits on that id, and it asks the identical question (`110-pr-merge`'s `recheck-comments` repeats `read-comments`' message) | — |
| Another sender's request to the same role and action | Not a suppression at all since [MUX-155](requirements/completed/MUX-155-send-dedup-keys-on-target-not-sender.md): the dispatch is delivered beside it | — |

The wait is bounded by the node's own timeout (`nodeTimeoutSecs`), counted from the start of the hold
(`GraphNodeStatus.DeferredSince`; a change of blocker does not restart it). `foreignHoldExpired` runs
**before any send**, so a blocker that clears after the deadline fails the node rather than releasing
it into fresh work; the failure reads `timed out after <n>s deferred behind <blocker>, another run's
or node's request`. A hold for a reloading role (below, MUX-217) shares the row and the `ready` state
but carries no deadline.

**Authority gates — what actually holds (MUX-144).** The *topology* rule holds: no graph node
may fire a git mutation or a tracker write without an upstream `wait_human` gate, and
`graph validate` rejects such a definition outright (`validateGates`). The tracker writes are
`gatedTrackerWriteActions` (`bus/graph.go`) — `jira-write`, `confluence-write` and, since the PR #99
review, `issue-write` (plan's GitHub issue writes); the reads (`jira-read`, `issue-read`) stay
ungated. Since Phase 2 the gate
itself is guarded — `ApproveGraphGate` calls `CheckGateApprovalAuthority`
(`bus/gate_authority.go`), so a release needs an authorized approver, defaulting to **the user
alone, no agent** (`MUXCODE_GATE_AUTHORITY_ROLES` in the muxcode config file opts a role in;
the process environment is deliberately ignored), and **no agent may approve a gate on a run
it created** whatever that list says — unless the user has separately named the role in
`MUXCODE_GATE_SELF_APPROVAL_ROLES` (below). The check sits in `ApproveGraphGate` rather than the CLI
because two roads reach it — `muxcode graph approve` and the graph TUI. Releases and refusals
are attributable: the marker records `approved_by` from `BusActorVerified`, and
`graph-run-created` / `graph-gate-approved` / `graph-gate-approval-refused` name their actor.

**The self-approval opt-in.** `CheckGateApprovalAuthority` asks two questions, and the second was
written to survive the first being widened: does the actor hold the authority, and is an agent
approving a gate on a run it created? Self-approval is the shape the original incident took — the
same autonomous process on both ends — so being granted the authority did not also grant
rubber-stamping one's own work. `MUXCODE_GATE_SELF_APPROVAL_ROLES` (`GateSelfApprovalKey`; user
decision, 2026-11-13) is the one exception: for the roles it names, the second question is not
asked.

| Property | Behaviour |
|----------|-----------|
| What it lifts | The self-approval refusal on gates, and — a second permission, in the row below — the user-only rule on unverified holds. The role must still be in `MUXCODE_GATE_AUTHORITY_ROLES`; named in this key alone, it can approve nothing |
| Where it is read | The same fixed config paths as the gate authority (`.muxcode/config`, then `~/.config/muxcode/config`) — never the environment, never `$MUXCODE_CONFIG` (`readGateConfigKey`) |
| Sealing | `SealGateAuthority` freezes it with the gate authority at daemon start. In a sealed process `GateSelfApprovalRoles` is the sealed list intersected with the file's current one: an edit can narrow it, and an opt-in written after the seal widens nothing (`TestGateSelfApprovalOptIn`) |
| Unverified holds too | The same roles may also release an **unverified hold** — the park a node takes when no authoritative result backs its outcome (MUX-149), which until 2026-11-13 only the user's `graph approve` could release. `unverifiedHoldReleased` (`bus/graph_exec.go`) now accepts an approval by the user **or** by a role for which `holdReleaseOptedIn` holds: it has the gate authority and the sealed self-approval list names it. **There is no run-creator check here** (`holdReleaseOptedIn` calls `CheckGateApprovalAuthority` with no run), so despite the key's name the role may release an unverified hold on **any** run — including one the user launched — not only on runs it started itself. The matching `graph-gate-approved` audit row is still required, the release is still single-use, and any other approver is refused with `graph-unverified-self-approval` |
| Unchanged | `ActorUnknown` is refused whatever either list says; a person approving their own run was never refused |

It exists so an agent-launched loop — `55-defect-backlog-loop` started by edit — can run unattended.
The cost is exactly the control it removes: a role named in both keys can launch a run and release
that run's `wait_human` gates itself, so the commit, push, PR and merge behind `ship-gate` proceed
with no person in the loop. The gate still exists and its approval is still recorded and audited
(`approved_by`, `graph-gate-approved`), but the approver and the requester are the same agent. As
with the gate authority, the inputs are agent-writable config files that a daemon restart re-reads.

The unverified-hold extension removes a second, different control. A hold is raised precisely when
the executor has **no evidence** for a node's result — no authoritative history row, only the
agent's own word — and it existed so that a person looked before the run moved on. With the opt-in,
an opted-in agent can release that hold itself, on its own run or anyone else's: the node's outcome
is then vouched for by an agent rather than a person, and on its own run by the very party whose
claim could not be verified. The two halves of the opt-in therefore differ in reach. Gate
self-approval lifts the creator rule, so it matters only on runs the role launched (on other runs
the gate authority already let it approve). Hold release applies to every run in the session,
user-launched ones included. For a role named in both keys, a run it launched can pass its
`wait_human` gates and its unverified holds with no person seeing either, and a run the user
launched can have its unverified holds released without the user.

**Gate auto-approval — one consent at launch.** `muxcode graph run <template> --auto-approve` (user
decision, 2026-12-10; `CreateAutoApprovedGraphRun`, `bus/gate_auto_approve.go`) is the second way a
loop runs unattended, and it moves the consent rather than the approver: the user gives it once,
when launching the run, and the daemon then releases each gate on that run under the identity
`auto-approve` (`ActorAutoApprove`). No agent is granted anything.

| | Self-approval opt-in | `--auto-approve` |
|---|----------------------|------------------|
| Who consents | The user, standing, in a config file | The user, per run, at the launch |
| Who launches the run | The opted-in agent | **The user only** — an agent's launch is refused, edit's included |
| Who approves each gate | The agent that launched the run | The daemon, as `auto-approve` |
| Scope | Every run that role launches, of any template | One run, of a graph declaring `auto_approvable` (`55-defect-backlog-loop` and `57-epic-story-loop` among the builtins) |
| Gates that still wait | None | Those marked `never_auto_approve` |
| Unverified holds | Released by the role, on any run | Released by the daemon, on that run only |
| Revoked by | Deleting the config line and restarting the daemon | Cancelling the run, or narrowing the gate authority so the user no longer holds it |

| Property | Behaviour |
|----------|-----------|
| Launch check | `autoApproveLaunchDenial`: the graph declares `auto_approvable`, the verified actor is the user, and the user holds the gate authority — an empty `MUXCODE_GATE_AUTHORITY_ROLES` still shuts every gate |
| The grant's evidence | `run.json` carries `auto_approve: true`, and a `graph-auto-approve-granted` lifecycle row (source `user`) is written at the run's creation second, **before** `run.json` exists — so the daemon never reads an auto-approved run that lacks its evidence. The row is in `lifecycleAuditEvents`, which log rotation preserves |
| Re-decided at every release | `autoApproveDenial`: the run flag, the creator being the user, the user still holding the gate authority, and the grant's audit row. `run.json` is an ordinary file, so the flag is never trusted alone; a gate authority narrowed mid-run takes the consent with it and the next gate parks and asks |
| The release | The gate parks first (`graph-gate-pending`), then `autoReleaseGate` writes the approval through `writeGateApproval` — the same audit row and marker, on one clock reading, as a person's. It is logged `graph-gate-approved` and announced to edit as an event; no `graph-approval` request is sent. A failed write logs `graph-auto-approve-failed` and edit is asked instead |
| One check for both roads | `approvalDenial` judges an `auto-approve` marker by `autoApproveDenial` in place of `CheckGateApprovalAuthority`, then requires the matching `graph-gate-approved` row as for anyone. The commit and tracker-write backstop (`checkGraphGatedDispatch`) reads the same function, so it accepts these approvals and nothing looser |
| Nobody can be `auto-approve` | `CheckGateApprovalAuthority` refuses that actor whatever `MUXCODE_GATE_AUTHORITY_ROLES` lists — an agent launched with `AGENT_ROLE=auto-approve` does not pass for the daemon |
| `never_auto_approve` | A `wait_human` node field (`autoApprovesGate`); a validation error on any other node type. Set where approving means "I resolved it by hand": `ship-stuck-gate` (55, 57), 57's `merge-stuck-gate`, the `<step>-unverified` holds of 50, 55 and 57, and the freshness gates `sync-conflict` (50's included) and `pr-sync-conflict` |
| Unverified holds | `holdReleaseAllowed` adds the daemon on an auto-approved run to the user and the opted-in roles; the hold is still raised, logged (`graph-unverified-hold`) and audited on release |

What it removes is what the user asked to remove: on such a run the commit, push, PR and merge
behind `ship-gate` proceed with no person reading the gate, and a node whose result nothing
authoritative backs is passed on the daemon's release. Every gate not marked `never_auto_approve`
is released, a gate above a tracker write included — on 55 and 57 that is the `tracker_consent`
gate, so the launch is also the consent to their tracker writes, and a template that sets `auto_approvable` owns marking the gates a person must read. Each
release stays attributable (`approved_by: auto-approve`, one `graph-gate-approved` row), single-use,
and traceable to the launch through the grant row. As with the keys above, the gate authority it
leans on is read from agent-writable config files.

**Cancel authority, and the delegated cancel.** Stopping a run is guarded the same way
([MUX-182](requirements/completed/MUX-182-cancelled-run-keeps-working-provenance-unreadable.md),
`CheckCancelAuthority`, `bus/cancel_authority.go`): an agent's `graph cancel`, or its `spawn stop`
of a run's worker, is refused on a run the user launched or whose creator is unrecorded or unknown.
Agent-launched runs stay freely cancellable, a run already `canceling` may be finished by anyone,
and `graph-run-canceled` names the actor.

| Who runs `graph cancel` on a user-launched run | What happens |
|---|---|
| The user | Cancelled in-process |
| An agent the gate authority names | Not cancelled in-process. The CLI files `graphs/<run>/cancel-request.json` (`graph-cancel-delegated`), prints `Cancel requested: …` and exits 0 (`ErrCancelDelegated`) — the cancel has not happened yet and may still be refused |
| Any other agent | Refused, `graph-cancel-refused`, exit 1 |

The gate authority is deliberately **not** a grant inside `CheckCancelAuthority`. That check runs in
the CLI, where the list is read unsealed from caller-controlled paths (the working directory's
`.muxcode/config`, `$HOME`), so honouring it there would let any agent grant itself the authority.
The decision is the daemon's: `ProcessCancelRequests` (`bus/cancel_request.go`), called at the top
of every graph tick ahead of `StepGraphRuns`, consumes each request **before** judging it — a
refusal is never retried — and cancels as the requesting agent only if its **sealed** list names
that agent (`sealedCancelGrant`; a no-op in any process whose authority is not sealed). A request
naming the user, the daemon or an unidentified actor is never honoured: the user cancels directly,
and `daemon` normalizes to `edit`, the shape Phase 4 closed on the commit backstop below. A refused
or unreadable request logs `graph-cancel-refused`; a granted one that then fails logs
`graph-cancel-delegated-failed`. Added 2026-11-13 for remote control, where the user has no shell to
cancel from. `spawn stop` of a user run's worker has no delegated road and stays user-only.

Two qualifications were open in
[MUX-144](requirements/completed/MUX-144-wait-human-gate-openable-by-any-agent.md); the second closed
2026-09-13. The
config-file read *narrowed* the caller-control problem rather than closing it: the file is
agent-writable (its path stopped honouring `$MUXCODE_CONFIG` in `31a2ca4`), so daemon-side
authority is the real fix. `c4997ed` (2026-09-08 19:11) added that half — `SealGateAuthority` freezes
the list at daemon startup (`gate-authority-sealed`; live edits may narrow, never widen) and
`gateApprovalHolds` re-decides every release on the marker's `approved_by`, with `approvalHasAudit`
requiring a matching `graph-gate-approved` lifecycle row. It landed unverified and authored out of
role ([MUX-157](requirements/completed/MUX-157-role-boundary-an-agent-can-ignore.md)); `77f32b8` then
made audit rows survive log rotation and the full suite ran green on it, and PR #73 carried it through
review — but its inputs are still the agent-writable config files, and a routine `./build.sh`
restarts the daemon and re-seals from them. That step stays open.
**The runtime backstop is real for graph sends since Phase 4 (2026-09-13).** A dispatch carries its
provenance (`Message.GraphRun` / `GraphNode`, stamped in `dispatchNode`), and
`CheckCommitAuthorityForMessage` — at the `sendMessage` seam every non-CLI sender crosses — reads the
**raw** sender, so `daemon` is no longer normalized to `edit` for a git-mutating action. It is judged
on the `wait_human` gate whose territory holds the node: the marker must name an approver
`CheckGateApprovalAuthority` admits **and** match a `graph-gate-approved` audit row (`approvalDenial`,
one definition shared with `gateApprovalHolds`), and the message must be the node's own work — a
send, same recipient, action and interpolated payload — so one approval authorizes one action, not
everything downstream of its gate. No provenance, an unreadable run, a node the frozen graph lacks,
or a forged marker is refused and logged `commit-authority-refused`: the backstop fails closed. The
`daemon` → `edit` normalization is untouched, so replies and non-git daemon sends route as before.
Before Phase 4 this backstop was a no-op on the graph path — `From = "daemon"` normalized to an
authorized role and the gate was the only control. An earlier version of this paragraph claimed the
runtime backstop meant a graph "cannot be used to launder an action around the rules that govern
it"; that was false as written from the day it was written until 2026-09-13 (flagged 2026-09-08). **The tracker-write road is judged the same way**
([MUX-181](requirements/completed/MUX-181-graph-atlassian-write-judged-on-configuration-not-gate.md)).
A graph tracker write — `jira-write`, `confluence-write` or `issue-write`, the validator's
`gatedTrackerWriteActions`, one list read by both the validator's gate rule and this check — whose
**raw** sender is `daemon` is judged in `sendMessage`, beside the commit check, by
`CheckTrackerWriteForMessage` (`bus/tracker_authority.go`). It is the same judgement as a graph
commit, one shared function (`checkGraphGatedDispatch`, `bus/commit_authority.go`):

| The dispatch must | Else refused with |
|-------------------|-------------------|
| Carry `GraphRun` and `GraphNode` | "it carries no graph provenance" |
| Name a run that can be read, with a readable frozen graph | "its run … cannot be read" / "the frozen graph for run … cannot be read" |
| Name a node the frozen graph holds | "node … is not in the frozen graph" |
| Be exactly that node's dispatch — a send, same role, action and payload, the payload rebuilt as `graphSendMessage` builds it (including the verdict-token seed these dispatches carry) (`dispatchMatchesNode`) | The mismatch named: not a send, another role or action, or "payload is not what node … defines" |
| Sit behind a `wait_human` gate whose approval is attributable, authorized and corroborated by its `graph-gate-approved` row (`approvalDenial`) | No gate released the node on an audited, authorized approval |

It fails closed. A refused dispatch never reaches plan's inbox and writes one
`tracker-write-refused` lifecycle row (`warn`, source `bus`):
`run=<run> node=<node> daemon→<to>:<action> — <reason>`. An approval covers the
nodes in its gate's territory, not the run — and each dispatch must still be exactly its own
node's payload, so an approved gate does not release other work addressed to the same role. The
template sentence "The user approved the tracker update" carries no
weight — a `daemon` message holding only that sentence is refused.

Not judged here: any sender other than `daemon` — edit relays the user, and another agent's request
is plan's rule to decline — and reads (`jira-read`, `confluence-read`, `issue-read`).
`CheckAtlassianAuthority` at the CLI is unchanged: it judges the role running the CLI, which is
plan, so a graph never needed to bypass it and the control for a graph write is at the send. Before
MUX-181 there was no such control: a graph `jira-write` dispatched to plan, which holds the write
authority itself, and what stood between the template's sentence and the write was plan reading the
payload.

Plan's side is MUX-165's rule (`agents/planner.md`): three consent paths — typed into plan's pane,
relayed from edit, or a `daemon` tracker write whose `Origin:` line names a graph run, which plan
executes without asking again. A tracker write from any other agent, or a `daemon` one naming no
graph run, is declined.

The incident behind it is a double consent. On 2026-09-09 (`is-advising-gateway`, `story-to-spec`
run `1788964667`) the user approved `update-gate`; the dispatch that followed carried no run, gate
or approver, only the template's "The user approved…" sentence, and plan's rule then tested the
sender. Plan declined the `daemon` `jira-update` (`EXIT=1`) and the run failed with no live edge,
while its sibling `issue-update` succeeded on the same gate. The write happened only after the same
approval was carried twice more: edit relayed it, and the user retyped the request in plan's pane.
Neither changed the consent, only who carried it. The fix has two halves: the bus verifies the gate
approval at the send (MUX-181, above), so a delivered graph tracker write is the verified consent,
and plan's rule accepts that delivery instead of asking for the approval again
([MUX-165](requirements/completed/MUX-165-gated-jira-write-declined-by-requester-rule.md)).

As on the git road, this is **corroboration and a cost against a same-uid agent, not a boundary**:
the forged marker alone is refused, but an agent that forges both the marker and its audit row
defeats it. And the check runs in the sender's `sendMessage` — a message that never passes through
it (a daemon still running an older build, or a line written straight into plan's inbox file) is not
judged at all.

**The run-level tracker grant — one consent per run**
([MUX-256](requirements/completed/MUX-256-graphs-keep-the-tracker-in-step.md), `bus/tracker_grant.go`).
A graph that keeps a story's tracker in step makes many tracker writes — a status move, a
description update, a comment at each stage. A gate before each would ask the same question a dozen
times, so the user's decision of 2026-12-10 is one consent per run: a `wait_human` gate marked
`"tracker_consent": true`, placed after a read-only resolve step, whose approval is the run's
**tracker grant**.

| Aspect | Behaviour |
|--------|-----------|
| The resolve step | A plan `story-read` node (`tracker-resolve`) replies `TRACKED story=<key> epic=<key> subtasks=<keys> issue=#<n>`, or the single word `UNTRACKED`. The consent gate's message interpolates that reply, so the person sees the items they are approving |
| The grant | Approving the gate writes `tracker-grant.json` in the run's directory — `run`, `gate`, `granted_by`, `granted_at`, `scope`, `story`, `items`, `inherited_from` — and a `graph-tracker-grant` lifecycle row from the same clock reading (`recordTrackerGrant`). The row is an audit row, kept through log rotation. A grant whose row does not read back is removed and the gate stays shut (`graph-tracker-grant-failed`) |
| Consent covers only what was shown | The grant is recorded from the gate's **pending marker** — the prompt the person saw when the gate parked — not from a fresh interpolation at approval time. If the marker cannot be read back the approval is discarded and the gate shown again, with a `graph-tracker-grant-failed` row |
| A report too long to show whole | A consent gate whose `${output:<id>}` report exceeds 2,000 bytes (`maxInterpolatedOutput`) is refused and fails, never offered or granted in part: a cut list can end inside a key and grant a shorter one (`consentReportCut`, MUX-258) |
| Items | The explicit target fields of the gate's text — `story=`, `epic=`, `stories=` and `subtasks=` (comma-separated) and `issue=#<n>` — and nothing else (`parseTrackerTargets`, the one reading shared by the grant, the dispatch check and the notice). A value that is not a Jira key, or for `issue=` an issue number, is no target; a key mentioned in prose is not granted |
| Audit rows are checked writes | `writeAuditRow` logs the row and reads it back. The grant, the inheritance row and the child hand-off row all fail closed when theirs is missing — evidence a later check depends on is never assumed written |
| Lifetime | Not spent like a gate approval: it holds for the run's life, across loops and later gates |
| Re-judged at every send | `trackerGrantDenial`: the grant names this run and a `tracker_consent` gate of its frozen graph with that gate's scope; the approver still holds the gate authority, or — for a grant given by `auto-approve` — the run's auto-approval still stands; and the audit row still matches. Anything unreadable refuses |
| Tracker writes only | A consent gate is passed over by the commit road (`checkGraphGatedDispatch`), and `Validate` refuses a commit that only a consent gate stands before: "a tracker consent never releases a commit". An ordinary gate's commit reach crosses a consent gate (`commitTerritory`): in gate → consent → commit the ordinary gate's approval releases the commit, its text must name it, and a retry from the commit re-arms that gate, leaving the consent behind it to be reached again |
| Consent on every path | In a graph with a consent gate, `Validate` refuses a tracker write with a path that crosses no consent gate — only the grant releases it at the send, so an ordinary gate alone is not enough |

**How a tracker write is judged in a graph with a consent gate** (`CheckTrackerWriteForMessage`).
The first question is unchanged — the dispatch must be exactly its frozen node's work. The second
changes: the **grant alone** releases it, never an ordinary gate whose territory the node happens to
sit in, so a gate approved for other work cannot carry a tracker write past the item check. A graph
with no consent gate is judged on its ordinary gate, as before MUX-256.

| Dispatch | Outcome |
|----------|---------|
| Names at least one target field, and every target it names is in the grant | Delivered |
| Names no target field at all (`story=`, `stories=`, `epic=`, `subtasks=`, `issue=`) | Refused: "it names no tracker target … for the grant to cover". A write must say what it writes to |
| Names a target the grant does not list | Refused: "it names …, which the run's tracker grant does not cover" |
| Mentions, in prose, a bare Jira key of a project the grant holds an item of, which the grant does not list | Refused the same way — a granted project's uncovered key is held against the grant wherever it appears |
| Mentions a Jira key of a project the grant holds no item of — a spec id in a PR title, say | Not held against the grant (`grantTouchesProject`) |
| From a run with no grant, another run's grant copied in, or a grant with no audit row | Refused |
| Under a `defect-issues` grant | `issue-write` only, naming **exactly** one target: the issue the active spec's `**Tracking:**` line names (`activeDefectIssue`; a spec pointer outside the session repo names no issue). Any other action, a second target, or an active defect with no tracking issue is refused |

`trackerItemsDenial` (`bus/tracker_grant.go`) is the whole of this table.

**Scope.** `tracker_scope` is empty — the items the gate names — or `defect-issues`, the only other
value. `55-defect-backlog-loop` picks its defects one at a time, so its launch gate cannot list the
issues it will touch; its grant covers a class instead (follow-up decision A). The gate is
auto-approvable, so on a `--auto-approve` run the daemon's approval is that consent and the grant
reads `granted_by: auto-approve`. The loop's stage messages name their one target through
`${tracking_issue}`, an interpolation variable that reads the active defect's tracking issue at
dispatch (`activeDefectIssue`) and expands to `none` when the spec names none. A `defect-issues`
stage reached while the active defect names no tracking issue is skipped as untracked, like a stage
of an untracked run — there is nothing to write to.

**An untracked run asks nothing.** No condition routes a run around the consent gate — that road
would reach tracker-write nodes ungated and fail the validator's gate rule. Every path crosses the
gate, and the executor passes it without a person (`trackerConsentPassed`) when its interpolated
prompt names no `story=` and no `issue=`; a resolve step that failed leaves the run untracked the
same way. No grant is written, and each later tracker-write node finishes as a success reading
"untracked — the run holds no tracker grant, so no tracker update is made" without reaching plan
(`trackerWriteUntracked`). A grant that exists but no longer holds is not skipped: its writes are
dispatched and refused at the send, so the refusal is seen.

**Untracked is an explicit decision.** The gate that passes unasked writes `tracker-untracked.json`
in the run's directory (`recordUntracked`: gate, reason, time), and only that record lets a later
tracker stage skip. "No grant file" alone is not enough: a tracked run whose grant record went
missing has no untracked record either, so its stages are dispatched and refused at the send rather
than silently skipped. If the untracked record cannot be written the gate does not pass — it waits
for a person, with a `graph-tracker-grant-failed` row.

| Run directory holds | A later tracker stage |
|---------------------|-----------------------|
| `tracker-grant.json` | Dispatched, judged against the grant |
| `tracker-untracked.json`, no grant | Skipped as untracked |
| Neither | Dispatched and refused: "holds no readable tracker grant" |

**A child run inherits the grant for the same story** (follow-up decision B). At its own consent
gate a run started by a `graph` node is given a grant referencing its parent's
(`inherited_from`, `graph-tracker-grant-inherited`) when its `story=` is the parent's and the scope
matches, and every target its gate shows is one the parent's grant names — a child that resolved a
new subtask or another issue waits for a consent of its own; the gate then passes without a person. The inherited grant is a reference — every send
re-judges the parent's grant, up to eight levels. A child for another story waits at its own gate,
and nothing else of the parent's is inherited: not `auto_approve`, not another gate's approval.

**Inheritance is proven by the parent's own audited record**, not by the child's metadata. When a
graph node starts a child, the parent writes `runs/<parent>/children/<child>.json` and a
`graph-child-handoff` audit row — a checked write — **before the child exists**
(`bus/graph_child.go`). A child inherits, and keeps its inherited grant at every send, only while
all of these hold (`parentStartedChild` → `childHandoffDenial`):

| Evidence | Why |
|----------|-----|
| The parent's hand-off record for this child id | A child's own `parent_run` is a claim; the record is the parent's |
| The matching `graph-child-handoff` audit row | Corroborates the record |
| A graph node of that id in the parent's **frozen** graph | The node the record names must be one that starts children |

The check reads the record, never the parent node's current task id, so a loop pass that starts
another child does not unlink the earlier ones. Inheritance itself writes
`graph-tracker-grant-inherited` as a checked write; a row that does not read back removes the
inherited grant and the child waits at its gate. `graph-child-handoff` and
`graph-tracker-grant-inherited` are both in `lifecycleAuditEvents`, kept through log rotation.

**The tracker notice** (follow-up decision C). A graph may carry a top-level `tracker_notice`, a
tracker message frozen with the graph at launch; `Validate` refuses one in a graph with no consent
gate. When a run fails, and each time one of its gates parks for a person, the daemon sends plan
that text followed by `Graph run <id> <event> at node "<id>" (visit <n>).` — under the grant, as a
`jira-write` (an `issue-write` when the grant holds no Jira key or is scoped `defect-issues`). It
names the pseudo-node `~tracker-notice`. A run without a holding grant sends nothing.

**One notice per occurrence.** An occurrence is `(event, node, visit)`, where the visit is the
node's re-arm count (below), so a later loop pass parking at the same gate is a new occurrence and a
second look at the same park is not. Each occurrence is one record in the run's directory:

```
runs/<run>/tracker-notice-<event>-<node>-<visit>.pending   # written before the first send
runs/<run>/tracker-notice-<event>-<node>-<visit>.sent      # delivered, or found already delivered
runs/<run>/tracker-notice-<event>-<node>-<visit>.dropped   # gave up, with a graph-tracker-notice-failed row
```

| Part | Behaviour |
|------|-----------|
| The record | `run`, `event`, `node`, `visit`, a **preset message id** (`msg_id`), the exact `payload` and a timestamp (`trackerNotice`, `bus/tracker_grant.go`). A record in any state for the occurrence means it is never started again |
| Its audit row | A `graph-tracker-notice` row carrying the message id and the payload's sha256, written — as a checked write — **before** the record. No row, no record, no send |
| The send check | `trackerNoticeMatches`: a `~tracker-notice` dispatch is accepted only when its message id and payload equal a record of that run whose audit row agrees. The record is matched, not a payload rebuilt from the node's current visit, so a pending notice stays valid after the node has moved on, and an edited or forged record is refused. The grant and the payload's targets are still judged at that send |
| Retry | `retryTrackerNotices` re-delivers every pending record each tick, so a daemon that died between recording and sending resumes |
| Before any resend | `bus.MessageReached` asks whether the preset id already reached plan: plan's queue (the inbox, `.consuming` and `.consuming-id`) and the message's delivery status, read under plan's inbox capacity lock so a consume is wholly before or after the check, then the session log. Reached → the record settles as `sent` without sending. An indeterminate read — anything failing for a reason other than absence — leaves it pending, unsent: resending on a guess would deliver twice |
| Suppression | Every graph tracker request shares sender, recipient and action, so one in flight suppresses the notice as a duplicate. A suppressed notice stays pending for up to 3600 s (`trackerNoticeMaxAge`), then is dropped with a `graph-tracker-notice-failed` row. Any other send failure — a grant that no longer holds, an unreadable run — drops it at once, with the same row |

**Known limit, accepted by the user 2026-12-10: at-least-once in one case.** If a notice send is
interrupted, plan is woken by pane injection (a non-Claude provider), and both the `delivered`
receipt and the fallback session-log write fail — a shared storage failure — none of the three
traces `MessageReached` reads exists, and the notice can be delivered twice. No further work is
planned.

**Node visits.** `GraphNodeStatus.Visit` (`bus/graph_run.go`) counts a node's re-arms: every
transition to `ready`, by loop re-entry or by retry. `muxcode graph retry` keeps the visit of a node
it leaves pending and increments one it re-arms straight to ready. The notice's occurrence key is
its only reader today.

**What the stages do.** Each tracker stage is one plan `jira-write` (the defect loop's are
`issue-write`) opening with shared rules (`trackerStageRules`): act only on the resolved items, move
a status by listing transitions and matching the target by name, comment the intended status when no
transition matches, never move an epic to a done or closed status, and report a failed write
verbatim without failing the step. Stage nodes route onward on success, failure and unknown, so a
tracker update never stops a run. Items are named only through `${output:tracker-resolve}`, never
`${intent}` — a spec id there would read as an item. The stages per template are listed in
[Agent Bus CLI](agent-bus.md#tracker-consent-and-the-run-level-grant).

The limits are the ones stated above for every graph authority check: corroboration against a
same-uid agent, not a boundary, and judged only for sends that pass through `sendMessage`. A PR
merged by hand reaches no node, so no template moves its story to Done (follow-up decision D).

**Dispatch-time node guards.** A `send` or `spawn` node may declare a `guard` — a predicate the
executor evaluates in `dispatchNode()` *before* the message is sent, so a declined node never
reaches its agent. Unknown guard names are a `Validate()` error, so a typo fails loudly rather
than silently not guarding.

| Guard | Blocks dispatch when |
|-------|----------------------|
| `spec-complete` | The active spec still has unchecked `- [ ]` items — `SpecOpenItems()` counts them and the decline names the count plus the first few open items |

`spec-complete` exists because the builtin `commit-pr-review-loop`'s `close-spec` node (a template removed 2026-09-24) told plan to
mark the active spec **Complete** guarded only by *"no active spec = nothing to do"* — it asked
whether a pointer existed, never whether the work was done, and `commit-spec` downstream would have
**pushed** the false claim to the PR branch. Rewording the node to say "only if complete" was the
interim fix and left the decision with a model; the guard moves it into the mechanism, which is the
point — the defect existed *because* the design trusted wording. See
[`MUX-114`](requirements/completed/MUX-114-close-spec-node-has-no-completion-check.md). Since
2026-09-24 `50-spec-to-pr`'s own `close-spec` node carries the same guard (see "Findings route to fix;
the run closes the spec out" below).

Three behaviours keep the guard from becoming a defect of its own: **no active spec passes through**
(blocking there would make the node inert), **an unreadable spec declines loudly** (closing out
against a spec that cannot be read is as wrong as closing an open one), and **an unresolvable repo
dir postpones** — the node stays `ready` for the next tick rather than failing, which is why
`ready → failed` is a legal transition: a guard decline fails the node *without ever running* it,
and routing through `running` would stamp a start that never happened.

**Gate approval is single-use.** Every fresh pass through a `wait_human` node requires a
fresh `muxcode graph approve`. Dispatching a gate purges any `approved` marker left by a
previous pass, because a gate can be re-entered two ways — `graph retry --from` a node at or
above it, and a capped loop edge re-arming it. Without the purge, `harvestWaitingNode` would
find the stale marker and release the gate instantly, so a retried run would sail through
its human gate with nobody approving and fire the commit node behind it. The approval is
consent for *one* traversal, not a standing permission on the node.

**Outcome model.** Outcome derivation honors the console-history provenance doctrine
(`bus/history_provenance.go`): an **authoritative history row** (a real exit code) for the
target role is the only evidence of *success*; a response with action `error`, or a task
timeout, is a *failure*; anything else is `unknown`. An unknown outcome routes an explicit
`unknown` edge when one is defined, and otherwise falls back to the success edge with a
`graph-unknown-fallback` lifecycle note. That fallback is deliberate: non-hook providers
rarely produce authoritative rows, so stalling every run on them would make graphs unusable
outside Claude Code.

**Which row is authoritative**
([MUX-185](requirements/completed/MUX-185-history-row-provenance-declared-not-proven.md)). A row's
`source` label is written into a file the agent's own shell can append to, so
`latestAuthoritativeRow` (`bus/graph_exec.go`) does not take `"source":"hook"` at its word. It
ranks the rows at or after the node's start:

| Rank | Row | Why |
|------|-----|-----|
| 1 | The newest `hook` row the provider's transcript corroborates | The row's `tool_use_id` is in the transcript it names, under the provider's own transcript root, with the same command, affirmatively finished in the foreground, at the same exit code, and the row's outcome agrees with that code (`corroborateHookRow`, `bus/history_witness.go`) |
| 2 | The newest `self-reported` row (`muxcode log`) | Evidence of last resort on roads with no hook, as before |
| 3 | The newest **unwitnessed** `hook` row — one naming no `tool_use_id` or `transcript_path` | Returned relabelled `self-reported`, below every genuine self-report: a legacy row inside the node's window, or a row on a witness-less road. A road whose only rows are these still decides as it did |
| — | A `hook` row whose own witness **contradicts** it | **No evidence at all**, not even last resort: another exit code or outcome, another command, a background, interrupted or unfinished call, a transcript outside the provider root or unreadable, an unknown `tool_use_id` |

Each failed corroboration, of either kind, writes a `history-row-rejected` lifecycle row naming
file, timestamp, role and reason. Parsed transcript facts are cached by canonical path and `tool_use_id`; a row's
acceptance never is, so every row is compared on every read.

What this is and is not: every process here runs as one uid, so **no road has a boundary**. The
`hook guard` clause that refuses writes to `*-history.jsonl` is a *cost*; the transcript witness is
*corroboration* (a second artifact a forger must also fabricate); `actor` on a row is
*attribution*, person versus agent only; the rejection row is *detection*. Scrape-road Codex,
OpenCode, the local harness and `muxcode agent` write no genuine `hook` rows, so they have no
witness and need none. Legacy `hook` rows are not migrated: before the node's start they are never
read, inside its window they carry no witness and rank third. **Deferred:** a daemon-held signing secret — the hook
handing each event to the daemon, which alone appends under a per-session key — is the only option
that reaches every road. It waits because it makes the hook road asynchronous and rotates its key
on every daemon relaunch, and under the adversary modelled here (an agent taking the one-command
shortcut, not one that campaigns) the guard and the witness already remove the shortcut. It becomes
its own spec if a forged row is observed on a witnessed road, if a witness-less road needs hook
evidence, or if a provider changes its transcript shape. The per-check table is in
[Hooks](hooks.md#hook-bash-bash-hook).

**Join barriers count edge fires, not re-derived outcomes.** `joinBarrierMet` counts
`run.EdgeFires` — the routing layer's own persisted decision record — rather than
re-checking each upstream node's outcome. Re-deriving is precisely how fan-in once
deadlocked on hookless providers: a branch finished `unknown`, routing fired its edge via
the fallback above, but the barrier's independent outcome-equality check refused to count
that fire, so the join never released. Routing decides; the barrier counts. One source of
truth.

**Two live-path defects every executor unit test passed straight over** — only the integration
run caught them, and both are worth remembering whenever the executor changes. Graph sends carry
`From = "daemon"`, so the inbox must normalize the reply target (`NormalizeBusRole`,
`daemon → edit` — see [Daemon identity](#daemon-identity)) or the receiving agent is told
`muxcode send daemon …`, an *unknown role*, and no completion is ever recorded. And
unknown-outcome completions must count toward a join barrier, or any join with a non-hook
provider upstream (OpenCode/Codex infer outcomes) hangs forever — which is the barrier rule above.

**What edit actually receives** — three bus actions (two until 2026-12-04), which is the
O(gates)-not-O(nodes) property made concrete: `graph-approval` when a `wait_human` gate needs
releasing, `graph-complete` when a run completes, and `graph-failed` when a run fails. Per-node
traffic never reaches edit; node dispatch goes to the target role via `SendNoCC`, so it is not
auto-CC'd either.

**`graph-failed` is the failure counterpart of `graph-complete`.** On a run failure
`notifyRunFailed` (`bus/graph_exec.go`) sends edit one `graph-failed` request naming the run, its
template, the node and the reason, with the commands to read and resume it
(`muxcode graph status <run>`, `muxcode graph retry <run> --from <node>`), and wakes edit
(`Notify`). It is sent with `SendNoCC`; a completed run sends none. On 2026-12-04
`55-defect-backlog-loop` run `1796412411` failed on an exhausted fix cap with only a lifecycle
row, and sat unnoticed for 30 minutes until the user asked for status.

Lifecycle events per transition — fourteen in all: `graph-node-start`, `graph-node-done`,
`graph-gate-pending`, `graph-run-complete`, `graph-run-failed`, `graph-run-canceled`,
`graph-loop-exhausted`, `graph-unknown-fallback`, plus two warn-level events —
`graph-gate-marker-error` (the gate marker write failed; the gate still holds, since the
edit notification is the release signal) and `graph-step-error` (an executor tick errored
for one run). Four more carry attribution and guard decisions: `graph-run-created` (names the
creator and, since MUX-141 Phase 3, ends `triggered by: <trigger>` — `deriveRunTrigger`, `bus/run_trigger.go`, reads the verified actor, spawn registry and message log; a user's own launch or a spawn worker's parent run (spawn registry) is an **established** trigger, while any other agent trigger is **inferred** from the agent's last bus request — its startup message with its launch reason, a request from a graph run (`Message.OriginRun`, never established for a regular agent since a send node is `running` from enqueue), a Prompt-surface request or another bus request — and rendered `not established — …`, context rather than cause; recorded in `run.json` as `trigger`/`trigger_detail`/`trigger_inferred`, printed by `graph status` as `Triggered by:` — see [Agent Bus CLI](agent-bus.md#muxcode-graph)), `graph-gate-approved` (names the approver), `graph-gate-approval-refused` (warn —
names the refused actor and the reason), and `graph-guard-declined` (a dispatch-time guard
refused a node, with the count and names of what blocked it).

**Observing a run.** `graph status` flattens the DAG back into a list, which is exactly the
shape the graph exists to escape. The interactive surfaces — `muxcode graph ui` — render the run
as a layered node grid with per-state glyphs, active edges, and loop badges, plus a template
launcher and a cross-run `wait_human` approval queue
([MUX-031](requirements/completed/MUX-031-graph-run-tui.md)). They are **pure readers** of the run
store on a 2s tick with no daemon coupling, so they cost nothing when idle and survive a daemon
restart; `--render-once` emits a single frame for scripts and tests. Gate approval from the TUI
calls `bus.ApproveGraphGate` directly — the same path as the CLI, with no bus-message route into
it, preserving the rule that a human at the keyboard is the only thing that releases a gate.

Templates resolve `project > user > builtin`, like agent files. Fifteen ship built in, every one
carrying a workflow-stage number in tens so a listing (sorted by stage, then name, unnumbered last —
`graphTemplateLess`) reads top-down as the workflow and a stage can be added without renumbering;
the typeahead matches with or without the number. Renamed and extended 2026-09-24 on the user's
request:

| Stage | Template | What it does |
|-------|----------|--------------|
| 10 | `10-story-to-spec` | Derive the Jira/GitHub id from the branch, read its requirements (a GitHub issue via plan `issue-read`), draft a spec and set it active, then `tracker-resolve` and one `tracker-consent` gate (MUX-256) release the tracker update (plan: `jira-update` syncs the story's description and comments the doc's path, `issue-update` comments on the issue). The earlier `update-gate` is gone |
| 15 | `15-story-to-pr <branch>` | Start a Jira story end to end from its branch name: a gate, then commit switches to `main`, rebases it onto `origin/main` and switches to the story branch (created from `main` if absent; uncommitted changes or a conflict stop the run); plan reads the story (`story-read`), writes `docs/requirements/drafts/<branch>.md` and sets it active; `tracker-resolve` and the `tracker-consent` gate (MUX-256, in place of the earlier `sync-gate`), then plan updates the story to match the doc (`sync-story`, `jira-write`); then a `graph` node starts `50-spec-to-pr` as a child run, which keeps the same story in step on the inherited grant |
| 20 | `20-defect-to-spec` | Read-only evidence capture for a defect, plan drafts the backlog spec and row from the evidence (no issue), then a gate, plan finds or creates the GitHub issue and adds the spec's Tracking line (`issue-write`), and the spec is committed |
| 30 | `30-build-test-review` | The build, test, review subgraph the others compose |
| 40 | `40-sync-main` | Gated rebase onto `origin/main`, build and test on the new base, `push --force-with-lease`; a conflict or red build withholds the push |
| 50 | `50-spec-to-pr` | Take the run's tracker consent (`tracker-resolve` → `tracker-consent`, then `tracker-started` and `tracker-subtasks`; `tracker-phase-done` after each phase commit and `tracker-pr-opened` after the PR — MUX-256), check the checkout is on the spec's `<id>-<slug>` branch (gated create if not), then walk the active spec phase by phase: implement, build/test, review (findings route to fix), update-spec, gated per-phase commit, close-out, final gate, push and PR |
| 55 | `55-defect-backlog-loop` | Work the backlog's prioritized defects one after another on `main`'s working tree: plan activates the best-ranked open defect, implement/build/test/review phase by phase, close-out, then one gate per defect ships it — branch, commit, rebase, push, PR, CI and review-comment fixes, merge — and the loop takes the next; completes when none remain, capped at the backlog's defect count. Starts at one `tracker-consent` gate scoped `defect-issues` (MUX-256): it covers a comment on each defect's tracking issue when the defect starts (`issue-started`) and when its PR opens (`issue-pr-opened`) |
| 57 | `57-epic-story-loop <EPIC-KEY>` | Work an epic's assigned, open stories one after another, from story to merged PR ([MUX-258](requirements/completed/MUX-258-epic-story-loop.md)): one `tracker-consent` and one `run-gate` for the whole epic, then per story, with no further gate — select it (In Progress first, then board rank), adopt its existing branch or create one off `main`, draft or reuse its doc with one phase per subtask, implement, build/test/review, close-out, ship, merge — keeping the story, its subtasks and the epic in step. Completes when no story remains, capped at 30. A dirty tree stops it at launch; nothing is stashed |
| 60 | `60-integration-suite` | Run the integration scripts one at a time through the run agent; failures go to a fix worker, rebuild, re-run, capped |
| 70 | `70-pr-local-review` | Prompt for a PR id, gated checkout of main+rebase and the PR branch, local diff, review, branch restore (also on a failed review) |
| 80 | `80-pr-review-fix` | Find the branch's PR, read its review comments, gated fix loop, push the fixes, reply to every comment, then `tracker-review-fixed` comments on the story and issue under the run's tracker consent |
| 90 | `90-ci-fix` | Find the branch's PR, read its failing CI checks, gated fix loop, push the fixes, then `tracker-ci-fixed` comments on the story and issue under the run's tracker consent |
| 100 | `100-docs-sync` | Verify spec alignment, update spec/architecture docs and README, gated commit |
| 110 | `110-pr-merge` | Find the branch's PR, read its review (unresolved comments end at a `NOT MERGING` hold), wait for CI green, park at `spec-gate` when the branch's spec is still in `drafts/` ([guard](#pr-spec-close-out-guard)), gated merge — the review is re-read after approval and a new comment stops it — branch delete, `main` update, then `tracker-merged` under the run's tracker consent: the story to Done, a comment on the epic, the GitHub issue closed unless the merge closed it. `merge-gate` and `spec-gate` release the merge alone |
| 120 | `120-deploy-verify` | Deploy, run a verification invocation, watch logs |

`req-code-pr` was renamed `spec-to-pr` and `story-lifecycle` removed as a duplicate of its arc
(2026-09-02); `commit-pr-review-loop` was removed on 2026-09-24 because `50-spec-to-pr` already
closes out the spec and opens the PR and `80-pr-review-fix` answers its review; every retired name
fails naming its successor (`renamedGraphTemplates`, `bus/graph.go`) rather than silently
resolving, and the single-digit names of that afternoon's first two reshuffles were never released.
`80-pr-review-fix` (2026-09-24) closes the loop after a PR exists: two read-only `pr-read` nodes find
the PR and list its unresolved review comments (`NO-ACTIONABLE-COMMENTS` ends the run with nothing
touched), a `wait_human` `fix-gate` sits before the first mutation, an edit spawn fixes or declines
each comment under a build/test/review loop capped at 3, then `push-fixes` commits and pushes and
`reply` answers every comment with the sha or the decline reason. Its review read is shared with
`110-pr-merge` (2026-09-28, MUX-187), which runs it before `ci-watch` and again after `merge-gate`
is approved, so a merge can no longer be approved — or land — over open comments — see [Agent Bus CLI](agent-bus.md#muxcode-graph). The same change gave
`70-pr-local-review` a `review -[failure]-> restore` edge, since a review with findings once left the
checkout on the PR's head.

Core code: `bus/graph.go` (model + validation), `bus/graph_templates.go` (14 built-ins), `bus/graph_child.go` (graph nodes and child runs),
`bus/tracker_grant.go` (the run-level tracker grant and notice), `bus/tracker_authority.go` (the send-time check),
`bus/graph_run.go` (durable store, derived loop caps), `bus/backlog.go` (`BacklogDefectCount`),
`bus/graph_exec.go` (executor), `cmd/graph.go` (CLI),
`tui/graph.go` + `tui/graph_ui.go` (interactive surfaces),
`daemon/daemon.go` (`checkGraphRuns()`). CLI reference:
[Agent Bus CLI](agent-bus.md#muxcode-graph).

#### A run's own doc writes

A plan node writes files; only a commit node commits them. Until MUX-264 a run's own doc writes —
a drafted story doc, ticks, a time row, a close-out move, `backlog.md` rows — could sit in the tree
when a clean-tree check ran, and the check could not tell them from a stranger's file: a `57`
retry failed `preflight` on the doc its own `draft` node had written, and a person committed it by
hand. The run now records what it wrote, and its checks, commits and templates use the record
(`bus/graph_own_writes.go`, `bus/plan_write_evidence.go`, `bus/graph_doc_writes_rule.go`; spec
[MUX-264](requirements/completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md)).

**The record.** `<run>/own-writes.jsonl`, one JSON object per line: `path`, `hash` (the content the
write left, or `deleted`), `node`, `spec` (the active spec's filename stem at the time) and `at`.
Only paths in plan's write scope — `docs/`, root `CLAUDE.md`, root `README.md` — are ever recorded
for plan, so a source file is never taken for the run's on plan's evidence. A spawn worker's own
calls record any checkout path (MUX-268, below).

**Recording: the evidence of each plan tool call** (`bus/plan_write_evidence.go`). Writer identity
is "plan's own call named the path and changed it" — never a directory or a time window, so a
document another hand writes while plan works is not attributed. One road covers a plan node's
writes and plan's writes between nodes alike (D3: an `update-docs` relayed by edit, the daemon's
`verify-spec`). The first build snapshotted the tree before and after each plan node; review
replaced it, since a snapshot attributes whatever changed in the window.

| Step | Hook | What happens |
|------|------|--------------|
| The call starts | PreToolUse `muxcode hook guard`, role plan, an allowed `Bash`, `Write`, `Edit`, `MultiEdit` or `NotebookEdit`, while any graph run is running | `PlanToolStart` saves `<busdir>/plan-write-evidence/<tool_use_id>.json`: the plan-scope paths the call **names**, each one's content hash, whether it was dirty, and which running runs already own it. A file tool names its `file_path`; a `Bash` command names only its **proven write operands** (below) — so a plain `mv` of a spec to `completed/` is recorded, and a command that only reads a doc owns nothing |
| The call ends | PostToolUse `hook analyze` (file tools) or `hook bash` (`Bash`, on PostToolUseFailure too) | `PlanToolFinish` records each named path whose content changed into **every run that was running at the start**, with `node` set to `plan <Tool>`. It is two steps: the call's completed records — per run, each changed path's hash after the write, the active spec at that moment and the time — are fixed and saved into the evidence file first, and only then appended to each run's ledger |

**What a shell command names** (`planShellWriteTargets`):

| Command | Paths it names |
|---------|----------------|
| `mv` | Its sources and its destination; a destination directory names each source inside it |
| `cp` | Its destination only; a destination directory names each source inside it |
| `rm`, `touch`, `tee` | Their file arguments |
| `sed -i`, `perl -i` | The files edited in place (`inPlaceEditFiles`): only with `-i` — an attached suffix allowed, BSD `-i ''` too — or `sed --in-place`. The script (the first operand, or `-e`/`--expression`) and a `sed -f`/`--file` script file are read, not written |
| An output redirection — `>`, `>>`, `&>`, `>\|` (not `2>&1`) | Its target |
| `cd DIR` | Nothing; it moves the base for the statements after it |
| Anything else — `cat`, `grep`, `git`, a script | Nothing. A doc the user edits while plan only reads it stays foreign |

A path that is not literal — `$VAR`, a glob, `~`, a substitution — is dropped, and so is every
relative path after a `cd` to a non-literal directory.

Options are not stripped blindly. `rm`, `touch`, `tee`, `mv` and `cp` are attributed only when
every option is one that takes no value (`plainFileOptions`); `--` ends the options. Any other
option — one taking a value, such as `touch -r REF`, `cp -t DIR` or `mv -S SUFFIX`, or one not
listed — refuses attribution for the **whole statement**: its operands may be files it only reads.
`sed` and `perl` refuse the same way on an option their parser does not know (`perl -I`,
`sed --debug`).

| Command | Options that keep attribution |
|---------|-------------------------------|
| `rm` | `-d -f -i -I -r -R -v`, `--force --recursive --verbose --dir` |
| `touch` | `-a -c -f -h -m`, `--no-create --no-dereference` |
| `tee` | `-a -i -p`, `--append --ignore-interrupts` |
| `mv` | `-f -h -i -n -v`, `--force --no-clobber --verbose --interactive` |
| `cp` | `-a -R -r -f -H -i -L -n -P -p -v -X`, `--force --recursive --archive --verbose --no-clobber --interactive` |

| Rule | Effect |
|------|--------|
| A path dirty before the call and not already the run's own stays foreign | Plan ticking a file a stranger had edited does not absorb the stranger's edit (`graph-own-writes-foreign-kept`). A run's own file, edited again, stays its own |
| A failed append retries the saved records, never the tree | A failed save or append is logged as `graph-own-writes-unrecorded` at error level and returned to plan on stderr. `reconcilePlanToolWrites` retries at the next plan call and at every read of the record — `graph own-writes`, `graph status`, the `own_writes` condition — appending those exact records. A run's records leave the evidence once its append succeeds, so a partial success is not repeated. A file someone else edited between the write and the retry stays foreign: its content no longer matches the recorded hash |
| A path's latest record is the one with the greatest `at` | `at` is Unix nanoseconds, so a late retry never outranks a newer record |
| Evidence that cannot be saved records nothing | Fail closed: the file reads as foreign and the run's next clean-tree check stops, naming it |
| An unfinished call — no post hook — is dropped after 30 minutes | With a `graph-own-writes-unrecorded` error. Its writes are never inferred from a later tree |

Two limits, both failing closed the same way: a plan provider that fires no tool hooks records
nothing, and a shell write outside the table above, or whose path is not literal, is not recorded.

Cost: per plan call the repo, the pending-evidence reconcile, `git status` and the file hashes are
read once, whatever the number of running runs; per run only its ledger is read.

A write is the run's own only while it is uncommitted **and** its content still matches the
recorded hash (`RunOwnUncommittedWrites`). A later edit by any other hand makes the file foreign
again.

**Workers and adopted files (MUX-268).** The same per-call evidence is now taken for a run's spawn
workers, so a retried loop can pass its own uncommitted source and build files
([MUX-268](requirements/completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md),
`bus/graph_retry_own_work.go`). `ToolWriteStart` and `ToolWriteFinish` (the renamed
`PlanToolStart` and `PlanToolFinish`) run for every role; `toolWriterFor` decides whose record a
call feeds.

| Writer | Runs it records into | Paths | `node` label |
|--------|----------------------|-------|--------------|
| plan | Every running run | Plan's doc scope only | `plan <Tool>` |
| A spawn worker | Its own run, from its spawn entry's `run_id`, while that run is running | Any checkout path | The worker's node id |
| An `adopts_tree` gate's approval | The gate's run | The files the gate listed, at the content it showed | The gate's node id |
| Any other role | None | — | — |

No tree snapshot is taken around a worker node, for the reason review gave above. A file a
worker's command changes without naming it — a lockfile rewritten by a reinstall — is therefore not
attributed: on a retry it parks at the `adopts_tree` gate, where a person adopts it. The gate's list
is saved at `approvals/<gate>.adopt` as the gate is raised; approving adopts exactly those files, and
one changed since is not adopted. A run's scope — its branch and active spec — is kept in
`scope.json`, written when a `retry_keeps_approval` gate is released and at each worker dispatch;
a retry compares against it. CLI and the `57` roads:
[`muxcode graph`](agent-bus.md#muxcode-graph).

**What the four decisions do with it.**

| # | Rule | Mechanism |
|---|------|-----------|
| D1 | A clean-tree check passes the run's own writes, uncommitted. A file the run did not write still stops it, named. Nothing is stashed | The git step's message names `muxcode graph own-writes ${run_id}` (`ownWritesCommand`, inside `cleanTreeCheck`): the files it lists pass. The message carries the run id, not the list, so a gated step's payload re-derives equal at the send |
| D1 | A switch that would carry own writes onto another story's branch parks | `57`'s `story-writes` condition (`{"own_writes": {"story_from": "select"}}`) → on failure `switch-gate`, a `never_auto_approve` gate whose text is the condition's answer |
| D2 | No doc write is left behind the last commit | Before the PR the write sits ahead of the commit (close-out before `ship`, MUX-252). `pr-push` stages the own writes with the PR fixes. Every plan stage after a template's last commit is told to write nothing to the checkout and to report open items instead (`postCommitNoWrites`): `50` and `57` `tracker-pr-opened`, `55` `issue-pr-opened`, `57` `tracker-done`, `80` `tracker-review-fixed`, `90` `tracker-ci-fixed`, `110` `tracker-merged` |
| D3 | A write made between nodes rides the run's commit, and the report says so | `50`'s `push-pr` and the `ship` and `pr-push` steps of `55` and `57` run `muxcode graph own-writes ${run_id}` before committing and name every file it lists (`ownWritesReport`) |
| D4 | `55` and `57` still make one commit per defect or story, at `ship` | Pinned by `TestLoopsCommitOnlyAtShip` |

**`57`'s routing.** After `preflight`, a checkout that is not on `main` goes to `stay-check`
(`{"own_writes": {"pending": true}}`): with an own write uncommitted the run stays on the story's
branch and goes straight to `select`; with none it goes to `to-main` as before. After a selection,
`selected → story-writes` — the edge that now carries the 30-story budget — leads to
`branch-lookup` when every own write belongs to the selected story, and to `switch-gate` otherwise.

**The template rule.** `Validate()` refuses a node that writes the checkout and can reach the end of
the run with no commit node after it (`validateDocWritesCommitted`). A writing node is a plan send
with action `update-docs`, `verify-spec`, `close-spec` or `defect-select`, or any plan send marked
`"writes_docs": true` (`50`'s `tracker-subtasks`, `20`'s `issue`). It is an error in a graph that
has a commit node and a warning in one that has none — such a graph commits nothing by
construction. `"uncommitted_ok": "<reason>"` exempts the writing node, or ends the walk at a node
the path passes: `10`'s `draft` (left for the user by design), `15`'s `start-pr` (the child run's
first commit carries the doc), `55`'s `finish` (reached only when no defect was activated). A failed
node with no failure edge is not an end — the run fails and a retry resumes it. A clean-tree check
between the write and the commit is allowed, since D1 lets the write through.

`agents/planner.md` states plan's side: its writes during a run are recorded as the run's own, and
a step after the run's last commit writes nothing to the checkout. Verified end to end by
[`test-graph-doc-writes-committed`](integration-tests.md#test-graph-doc-writes-committed).

#### A worker can ask (MUX-267)

A spawn worker that stops on a decision only the user can make ends its reply with `NEEDS-DECISION`
and no `EXIT` token. The node records `needs-decision`, an outcome of its own: the run parks for an
answer, and build, test, review and the fix loop do not start
([MUX-267](requirements/completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md);
`bus/graph_decision.go`). CLI: [`muxcode graph`](agent-bus.md#worker-questions-holds-and-verdicts-mux-267).

**Decision gates.** `"answers_for": "<spawn node>"` on a `wait_human` node makes it a decision gate.

| Rule | Detail |
|------|--------|
| What `Validate` requires | The node is `wait_human` and `never_auto_approve`, the named node is a spawn node, and an edge `<asker> -[needs-decision]-> <gate>` exists |
| What its approval is | An answer, not a release of work (`releasesWork`, `bus/graph.go`): it does not end another gate's territory and releases no mutation, so a commit or tracker write behind it still needs its own gate |
| What it shows | The asker's question, quoted, with the file holding the full reply and the command that answers it |
| An approval with no answer | Refused at the command (`ErrAnswerRequired`); one that reaches the daemon anyway is spent and the gate waits (`graph-decision-unanswered`) |

**The roads in 50, 55 and 57.**

| Road | Cap | Notes |
|------|-----|-------|
| `implement -[needs-decision]-> decision-gate -> decision-record -> refresh -> implement` | 5 | `decision-record` is a plan node (`record-decision`) that writes the question and answer under the active spec's `### Decisions`. It goes to `refresh`, the freshness check, not straight to `implement`: only `refresh` may enter `implement` (MUX-166), and the wait for a person can outlast the base. The answer is kept either way: `implement` is then dispatched again with `THE USER ANSWERED YOUR QUESTION …` appended to its task |
| `decision-record -[failure]-> decision-gate` | 2 | An answer plan could not record is asked for again |
| `fix -[needs-decision]-> fix-decision-gate -> fix-decision-record -> fix` | as above | Two gates per template, so the answer loops back to the node that asked. `fix-decision-record` returns straight to `fix`, with no freshness check between |
| `review -[docs-only]-> docs-fix -> review` | 3, on `review -[docs-only]-> docs-fix`; the edge back is uncapped | `docs-fix` is a plan node. A review whose findings only a change under `docs/` can clear never reaches the fix worker and spends no fix attempt |
| `docs-fix -[failure]-> fix` | — | A docs fix plan could not make goes to the fix worker with plan's report |
| `fix -[failure]-> fix-stuck-gate -> fix` | 2, on `fix -[failure]-> fix-stuck-gate`; the edge back is uncapped | `fix-stuck-gate` is `never_auto_approve`. A fix worker that reports it cannot act parks the run; it does not fail it |

Every cap above is reset with the per-spec, per-defect and per-story loops. The docs-only and
fix-stuck caps sit on the edge entering the loop, not the edge returning from it: a capped success
edge out of a non-worker node is a re-entry root for the freshness rule (`validateFreshness`,
MUX-166), which would then require a freshness check in front of it.

**No live edge: the decision hold.** A `needs-decision` outcome with no edge for it, or with that
edge's cap spent, parks the node on a decision hold (`parkOnDecision`). It is never auto-approved and
is released only by an answer, which dispatches the node again. It never takes the success edge and
never fails the run. Edit gets one `graph-approval` request and the run's parked tracker notice is
posted.

**The first verdict stands.** The first reply to a worker's seed fixes its outcome. `MarkResponded`
(`bus/delivery.go`) overwrites the seed's `ResponseID` on every reply, and the executor used to read
it, so the last reply decided.

| A later reply to the same seed | What happens |
|--------------------------------|--------------|
| Agrees with the recorded verdict | Logged `graph-reply-after-verdict` and ignored |
| Disagrees, before the node is harvested | The node records `unknown`, naming both replies |
| Disagrees, after harvest | The recorded outcome is not rewritten — the run may have acted on it. The whole run parks at a verdict-conflict hold and dispatches nothing until a person confirms the first verdict stands (`graph-reply-conflict`, then `graph-verdict-conflict-released`) |

**Late replies are judged from durable state each tick.** At harvest the run records each worker's
first verdict and the replies already judged (`verdicts/<seed>.json` under the run's directory).

| Step | Rule |
|------|------|
| Writing the record | Written before the harvest acts. A record that cannot be written stops the harvest until the next tick (`graph-verdict-record-failed`); an unreadable one is set aside (`graph-verdict-record-corrupt`) |
| Judging | Every tick, each reply in the bus log not yet judged is compared with the first verdict. It is marked judged only once its hold is in place |
| A reply owed a judgement | While its hold could not be written, or the delivery status names a reply the log does not hold yet, the run dispatches nothing |

**Holds carry an id.** An unverified, decision or verdict-conflict hold carries a hold id in its
pending marker, and its notice to edit goes out under that id.

| Rule | Detail |
|------|--------|
| An approval names its hold | An approval of an earlier hold of the node releases nothing and is discarded (`graph-stale-approval-discarded`) |
| The notice is delivered until edit's bus holds it | A failed send is retried every tick and logged once (`graph-hold-notice-failed`); it is never sent twice |
| A release that carries an answer (decision hold, `--redo`) | The answer is stored and the node re-armed before the approval is consumed. A write that fails keeps the approval for the next tick, so the node is never dispatched without its answer |
| The answer in the audit row | `graph-gate-answered` carries it scrubbed (`ScrubPII`), since rotation keeps the row; the approval marker keeps the answer as given, for the worker |
| A hold also records the node's visit | A pending marker from an earlier visit (the node was re-armed since), or one whose hold id a release recorded as consumed (`<node>.released` under the run's approvals), is stale: cleared and never shown (`graph-stale-hold-cleared`). A failed cleanup therefore neither hides the worker's next question nor answers it with the old grant. The visit rule applies only to a hold on one pass of a node (decision, unverified, decision gate): a verdict-conflict hold parks the whole run and is retired only by its recorded release (`<node>.released`), never by a loop re-arming its node |
| A node status that cannot be read | Proves nothing: the hold stands, and raising a hold or a decision gate's marker waits for a readable status, retried next tick |
| A failed read is never a release | If the executor cannot read or parse any pending marker of a run — it may be a verdict-conflict hold — the run dispatches nothing until it reads again (`graph-hold-unreadable`). The people-facing hold listing just leaves that marker out |
| A verdict-conflict approval | Validated (hold id, audit) and consumed before the run moves on. A contradiction added to a held node gets a new hold id, so an earlier approval does not cover it |
| A decision gate (`answers_for`) | Carries its hold id and notice in its pending marker. If the marker cannot be written the gate stays ready and is retried each tick — an ordinary gate's marker stays informational — and its question is delivered to edit like a hold's notice |

**The unverified hold on a spawn or map node.** Its prompt quotes the head of the worker's reply and
names the file holding all of it (`replies/<node>.md` under the run's directory). It offers two
choices: accept the result, or `--redo` to dispatch the node again. It sends edit a `graph-approval`
request and posts the run's parked tracker notice; before MUX-267 it did only the first.

**Spec changes from inside a run.** A run's worker may not write `docs/`, and
`CheckGraphNodeAuthority` refuses its request to any plan action the run owns as a node.
`muxcode send plan spec-change "<change and why>"` is the road beside that: it is never refused by
that check, `stampMessageOrigin` stamps it as the run's, and a refused send to plan names it.

Verified end to end by
[`test-graph-needs-decision`](integration-tests.md#test-graph-needs-decision).

#### Node time limits

A `send` node is dispatched as a tracked task, and a tracked task has a clock: the node's
`timeout_secs` (`Node.TimeoutSec`) when set, else **600 s** — the task store's own default
(`nodeTimeoutSecs`, `bus/graph_exec.go`; `taskTimeoutSecs`, `bus/task.go`).

| Node type | Clock | Ends on |
|-----------|-------|---------|
| `send` | `timeout_secs`, else 600 s | The agent's reply; expiry (node failure "task expired", the daemon sweep logs `task-timeout`); or undeliverable after `graphRedriveMax` (3) redrives of an un-receipted dispatch |
| `spawn`, `map` | None | The worker's reply to its seed; a lost worker is replaced (`replaceLostWorkers`) or resumed (`resumeDeadWorkers`), sharing the redrive cap; a seed never consumed is undeliverable after 3 redrives |
| `wait_human`, `wait_event` | None — `timeout_secs` is not read | Approval, or the named event. Both wait in `harvestWaitingNode`, which has no timeout check, so a gate can wait indefinitely |
| `condition`, `join` | None — evaluated at dispatch | Evaluation, synchronously |
| A `send`, `spawn` or `map` with `timeout_secs` set | That value | A hard node timeout in `harvestRunningNode` ("node timeout") — the only road that reads it, so only running nodes honor it. On a `spawn` or `map` a worker stop still owed (`retryPendingStops`) outranks it |

**The rule: a `send` is for a bounded delegation** — a build, a test run, a review, a commit, a
plan doc action. **Open-ended agent work is a `spawn`.** The 600 s default is a backstop for a
delegation that has gone silent, not a budget for work whose normal duration exceeds it. On
2026-09-09 a PR-review fix step was a `send` to edit on the default cap; it expired at 602 s while
two build-test-review rounds were still running, the run failed "no live edge", and the fix shipped
anyway ([MUX-162](requirements/completed/MUX-162-pr-review-fix-node-600s-send-cap.md)). Its successor,
`80-pr-review-fix`, does the fix as a `spawn`. Two tests pin the rule:
`TestBuiltinSendNodesAreBoundedDelegations` (every builtin send is a listed bounded role:action or
sets `timeout_secs`) and `TestReviewFixOutlivesTheSendCap`. The per-template table is in
[Agent Bus CLI](agent-bus.md#node-time-limits).

#### Sequential multi-phase runs (design)

`50-spec-to-pr` (`req-code-pr` until 2026-09-02 and `spec-to-pr` until 2026-09-24 — the names
completed specs and run ids still carry) originally shipped **one phase per run**. The design recorded in
[MUX-121](requirements/completed/MUX-121-multi-phase-sequential-graph.md) walks a spec's phases in
order within a single run: implement a phase → build/test → review → `update-spec` → a `wait_human`
the user approves → commit the work **and** its spec update → loop to the next phase, with one final
gate covering push and PR.

Two properties are worth stating because they were chosen against plausible alternatives.

**The current phase is derived, not stored.** At each `implement` dispatch it is the
lowest-numbered phase in the active spec with open checkbox items. There is no `run.CurrentPhase`
field: derivation cannot drift from the spec, and a phase re-opened during review is picked up on
the next iteration for free. The run `Intent` is immutable (`CreateGraphRun` sets it once), so the
intent string is deliberately *not* the carrier of phase state.

**Per-commit approval keeps the authority rule intact.** `nodeRequiresGate` treats every send to the
`commit` role (except `pr-read`) as requiring an upstream `wait_human`, and it does **not**
distinguish a local commit from a push. Because the user approves each phase's commit, every commit
node is gate-dominated and the rule needs no relaxation — the alternative, teaching the validator
that "local commits are safe", would trade a safety invariant for convenience the design does not
need.

**Loop safety: bounded, and loud when it gives up.** Loops are bounded — `run.EdgeFires` is
persisted per edge and `max_iterations` is enforced before an edge fires — so a phase that never
completes cannot spin forever. Being bounded is not sufficient on its own: an exhausted loop edge
leaves `fired == 0`, and the executor originally failed a run on that condition *only* when the last
node's outcome was a failure, so a success with no live edge settled as a normal terminal path. A run
whose middle phase never completed would then burn its cap and end **looking successful**, with later
phases never attempted.

Both halves of that are now closed. Cap exhaustion fails the run explicitly —
`fired == 0 && (outcome == failure || exhausted > 0)`, reported as *"loop cap exhausted with its edge
suppressed — remaining work never attempted"*. And the stall is detected rather than inferred: the
`phase-progress` guard compares progress across iterations — commits already shipped (success-edge
fires out of the commit node) against completed phases in the spec — and withholds a commit whose
phase did not close, routing it to the stuck gate. That comparison is what turns "gate and ask" from
an intention into something that actually fires; without it the guard has no trigger, because
"lowest phase with open items" returns the same phase forever and cannot tell iteration 5 from
iteration 1.

**A cap takes one of four forms.** An edge is bounded by a literal `max_iterations`, by a cap
derived once at run creation (`resolveDerivedLoopCaps`, `bus/graph_run.go`) and frozen into the run's
copy of the graph as a plain number, or by a cap the executor reads each time the edge fires
(`edgeIterationLimits`, `bus/graph_exec.go`) and never freezes:

| Edge field | Cap | Resolved | When it cannot be computed |
|------------|-----|----------|----------------------------|
| `max_iterations: N` | `N` | Written in the template | — |
| `max_iterations_from_spec: true` | The active spec's phase count (`SpecPhases`) | Once, at run creation | Run creation refused: no active spec, a pointer outside the repo, an unresolvable repo dir, or a spec with no phase sections |
| `max_iterations_from_backlog: true` | The ranked rows of the `### Defects` table in `docs/requirements/backlog/backlog.md` (`BacklogDefectCount`, `bus/backlog.go`) | Once, at run creation | Run creation refused: no index, no Defects section, zero ranked rows, or an unresolvable repo dir |
| `max_iterations_from_active_spec: true` | The phase count of the spec active **when the edge fires** | Every fire | No readable spec is a budget of 0 — the fire is refused and the run fails loudly (`loop cap exhausted`) rather than looping on nothing; an unresolvable repo dir leaves the node unrouted and asks again next tick |

An edge sets at most one of the four (`capForms`; more is a validation error), and any of them makes
the edge capped for the cycle check and for `resets_iterations`. Each creation-time cap writes a
`graph-loop-cap-derived` lifecycle row naming its source (`spec phase count`, `backlog defect count`),
and one that cannot be computed fails creation rather than defaulting: a loop with a guessed bound is
the failure the derivation exists to prevent. The fire-time form exists for a run whose active spec
changes under it — a creation-time count would bound every later spec by the first one's length. In
the graph TUI an edge still carrying a derived cap is badged `↺ ×phases` or `↺ ×defects` (`↺ k×phases`
once fired) in place of a number (`loopAnnotation`, `tui/graph.go`).

**A loop edge can also erase reports: `clears_outputs`.** A node's recorded output survives until
that node runs again. A loop that re-enters upstream of a node it may not run on the next pass would
therefore hand the previous pass's `${output:<id>}` to the next — in `55-defect-backlog-loop`, one
defect's acceptance-worker report (`criteria`, which runs only when a close-out is refused) carried
into the next defect's `update-spec`. An edge's `clears_outputs` lists node ids whose report is
erased when the edge fires (`Edge.ClearsOutputs`, `bus/graph.go`; `clearEdgeOutputs`,
`bus/graph_exec.go`, called beside `resetLoopBudgets`), so `${output:<id>}` reads as "no report
recorded" until the node runs again. Only the named nodes are touched. An id that names no node is a
validation error, not a silent no-op that would leave the stale report in place; a clear that fails
at run time logs `graph-output-clear-failed` and the edge still fires. `merge → select` clears
`criteria`.

**The defect loop does not grow the backlog** (the user's rule, 2026-12-04). A defect found
during a `55-defect-backlog-loop` run is fixed in that run, in the change it is shipping, and
recorded in the active spec — not filed as a new spec. The loop works through existing defects.
The first two fixed this way are recorded in MUX-251 (the private tmux socket length) and
MUX-252 (`graph-failed`).

**The defect loop: one gate per defect.** `55-defect-backlog-loop` wraps the phase loop in an outer
loop over the backlog's prioritized defects: `merge → select`, or `merge-unverified → select` once a
person resolves an unproven merge. The number of defects is capped on `activated → issue-started`
(`max_iterations_from_backlog`), which every started defect crosses once and nothing resets. It differs from `50-spec-to-pr` in three deliberate ways:

- **Work happens on `main`'s working tree, uncommitted.** There is no per-phase commit and so no
  per-phase gate; the branch is created only at ship time, carrying the tree. A checkout that is not
  on `main` parks at `main-gate` before anything else.
- **The gates were not removed, they were collapsed.** Every commit-role node still needs an upstream
  `wait_human` and approval is single-use, so each lap of the outer loop asks exactly once, at
  `ship-gate`, which dominates `ship`, `pr-push`, `pr-reply` and `merge`. The other two gates
  (`main-gate`, `ship-stuck-gate`) are reached only on failure, or for `ship-stuck-gate` on an unproven
  ship; the `<step>-unverified` holds only on an unproven step (MUX-259, below). A refused close-out has no gate:
  `close-spec → criteria` (cap 2 per defect, reset by `merge → select`) sends the open items to the
  run's worker and re-enters the phase loop at `build`, so the items are worked and re-verified
  before `close-spec` is asked again; a refusal past the cap fails the run.
- **Loop budgets are per defect, not per phase.** `merge → select` resets every inner loop edge. Resets
  may chain — an edge may reset one that resets others, since each count stays capped by the edges
  above it — and `graph validate` refuses only a cycle in the reset relation (`resetsReach`,
  `bus/graph.go`; before MUX-166 Phase 5 any chain was refused). One chain exists:
  `phases-left → refresh` resets the freshness check's `sync → refresh` and
  `sync-conflict → refresh` each phase, and `merge → select` resets it in turn. It does not reset
  `fix → build`, so the fix budget (10) spans all of one defect's phases, where `50-spec-to-pr`
  refreshes it per phase
  ([MUX-193](requirements/completed/MUX-193-spec-to-pr-fix-loop-cap-is-per-run-not-per-phase.md)).

The phase loop itself (`phases-left → implement`) is capped by `max_iterations_from_active_spec`,
not a fixed number: each defect is a different spec, selected mid-run, so the bound is the phase
count of whichever spec is active when the edge fires — a count frozen at creation would describe a
spec the run had not chosen yet.

Phase progress is read from the spec file, never from a reply: `update-spec` routes straight to
`phases-left` (`spec_phases_remaining`), with no completion token and no per-phase stuck gate —
on a success, failure or unknown outcome alike, so plan's verdict never decides phase routing. Its
message asks plan to verify the phase the worker's report covers, not `${current_phase}`: a worker
that has already had its phase ticked would otherwise be verified against the next one. A
phase that never completes repeats until the active-spec cap is exhausted, and the run then fails
loudly. The earlier shape asked plan for a literal `PHASE-COMPLETE` token and parked at `stuck-gate`
without it — on 2026-11-13 a finished Phase 1 parked there, because its steps were ticked before the
verify node ran, the node was labelled with the next phase, and plan correctly withheld the token.

**The epic loop: the same shape, for stories.** `57-epic-story-loop` (MUX-258) reuses 55's phase
loop, close-out and PR side, and differs where a story differs from a defect:

- **Choosing and drafting are separate nodes.** An adopted story's doc may exist only on its branch,
  so it cannot be read until after the switch, and a doc written on `main` first would itself be the
  uncommitted work that stops the switch. `select` therefore only chooses; `draft` writes.
- **One gate releases all the git work.** A tracker consent releases no commit-agent work, so
  `run-gate` follows it and stands above every commit node; the loop edge re-enters at `select`, past
  both. There is no per-story gate and no `sync-gate` (user request, 2026-12-16): only a git step that
  failed, or finished with nothing proving what it did, parks. The first version had `main-gate`, `branch-gate` and `ship-gate`.
- **Every story has its own branch before its doc.** An existing branch is adopted; otherwise
  `create-branch` makes one off `main`, and `ship` refuses to run on `main`. Every switch starts from a clean tree: git can
  carry uncommitted files across one, which would put one story's work on another's branch.
- **A branch origin already has is never rewritten.** `adopt-branch` fast-forwards a local branch that
  is behind origin's copy and stops on a diverged one. From then on `sync`, `ship`, `pr-sync` and
  `pr-push` merge `origin/main` into it and push without force (`neverRewriteOrigin`), so git itself
  refuses a push that would drop a commit someone pushed meanwhile; ship then parks at
  `ship-stuck-gate`, and `pr-push` fails the run. The other templates rebase and use
  `--force-with-lease`; here, after a fresh fetch, that lease takes a late commit as its expectation
  and overwrites it, and a rebase drops what a merge's resolution alone holds. Checks placed before the
  push each missed a case (MUX-258, Phase 5 record). Only a branch origin lacks is rebased. The cost is
  merge commits from `main` on the story's branch.
- **An unknown outcome never counts as success.** A git step with no authoritative result would
  otherwise take an unverified hold, which `--auto-approve` releases onto the success road. Each git
  step of 57, and since MUX-259 of `50-spec-to-pr` and `55-defect-backlog-loop`, therefore routes
  `unknown` to a `never_auto_approve` hold: the step's resolve-by-hand gate where one fits, else a
  `<step>-unverified` hold that goes on to the step's success target. The lists are in
  [Agent Bus CLI](agent-bus.md#muxcode-graph). 50 is not `auto_approvable`; the mark keeps its holds safe
  in a copy that is. The other templates' git steps have no `unknown` edge, apart from the shared
  freshness `sync` in 60, 80 and 90.
- **One story per tracker stage.** The grant lists the whole epic, so the grant alone would not stop
  a stage writing to the wrong story. Each stage names `story=${active_story}`, read from the active
  doc's filename, and never interpolates the resolve or selection report. It names
  `subtasks=${active_subtasks}` too, so a reused doc mapping a subtask outside the grant is refused at
  the send.
- **A failed resolve fails the run.** In the other templates it leaves the run untracked and working;
  here it would select nothing and read as a finished epic.
- **A refused merge waits.** `merge-stuck-gate` parks for a person, since a required approval may be
  missing, and then retries the merge.

The run ends through `finish`, not by running out of edges: when `select` activates nothing, plan
confirms `NO-DEFECTS-REMAINING` and exits zero (run completes), and any other report exits non-zero
(run fails) — so a selection that broke cannot read as a backlog worked through. Node-level shape:
[Agent Bus CLI](agent-bus.md#muxcode-graph).

**Check before you ask (MUX-167).** The guard runs at `commit` dispatch — one node *after* the
human approved `phase-gate` — so an open phase used to cost two gates per lap: an approval the guard
declined within a second, then `stuck-gate`; and the declined gate's `${completed_phase}` label
named the *previous* phase, because the frontier is the last complete phase. On 2026-09-09 run
`1788966148-spec-to-pr-2338488d` paid this four times — 7 phase-gate approvals, 4 declined, 3+
stuck-gates for 3 commits — every time a review returned `EXIT=0` with should-fixes, which never
routes to `fix`. `50-spec-to-pr` now carries a `phase-check` condition node (`spec_phase_committable`,
naming the guarded commit node) between `update-spec` and `phase-gate`; it evaluates the **same
`phaseCommitReady` predicate the guard uses**, so an open phase routes straight to `stuck-gate` and a
person is asked to approve a commit only when the guard will accept it — one prompt per incomplete
lap, and the gate label always names the phase being shipped. The guard stays as the dispatch-time
backstop: a spec reopened between the check and the commit is still refused. `graph validate`
rejects a check that names a node without the `phase-progress` guard. Graph workers verify a phase
through the run agent and quote its counts and task id before reporting, so plan's verify credits a
store row rather than the worker's account. A worker's seed opens with an ownership preamble
(`graphWorkerTask`, `bus/graph_exec.go`) naming the delegations the graph will make after it reports
— the send nodes reachable from its node, as `muxcode send <role> <action>` commands
(`graphOwnedDelegations`), keyed on role **and** action like `CheckGraphNodeAuthority`. Those it must
not send itself; any other delegation is its to make. The list was once whole roles, so on
2026-09-28 (run `1790629144`) a docs-only phase's worker was forbidden `muxcode send plan` because plan
owned `verify-spec` and the close-out — it had no other road to docs it may not write, and the run
failed. Keyed on the action, the same worker may send plan `update-docs`.

**Anchored on HEAD, not on the run (MUX-183).** `phaseCommitReady` once compared the spec's
completed-phase count with the commit node's fires *in this run* — two counters in different frames,
so every fresh run, later lap and `graph retry` re-credited phases an earlier run had already
committed, and the gate asked to commit "Phase 1" while the run worked on Phase 2 (run `1789399519`,
2026-09-14; again on MUX-182 Phase 3, 2026-09-24). The predicate now takes only the session: a phase
is committable when it is complete in the working tree and **not** complete in HEAD's copy of the spec
(`specAtHEAD`, `git ls-tree`/`cat-file`), so it needs no run state and resets itself with every
commit. `specAtHEAD` is strict — an empty baseline only for an unborn HEAD or a file HEAD holds under
neither its path nor its id-bearing file name (a spec moved `backlog/` → `drafts/` keeps its
baseline); every other git failure is an error and the gate holds, because an unreadable baseline
read as an empty one would credit every completed phase. "Complete" itself now means *at least one
item and none open* (`SpecPhase.Complete()`), so a stub or narrative `### Phase N findings` heading
is empty, not done, and boxes under a `####` subheading count for their phase. The guard, the
`phase-check` condition and the `${completed_phase}` label all read the one predicate.

**What a phase is, what holds the loop, and which predicate answers what**
([MUX-130](requirements/completed/MUX-130-spec-phase-parsing-semantics.md), with
[MUX-143](requirements/completed/MUX-143-run-carries-two-phase-identities.md)). The run's idea of a
phase is read from the spec on every use (`parseSpecPhases` over `scanSpecPhases`,
`bus/spec_items.go`), never stored.

| Statement | Rule |
|-----------|------|
| What a phase is | A `### Phase N` heading **inside the spec's `## Implementation` section**, and the checkboxes under it (MUX-130, decision 2a). The section is any `##` heading whose text begins `Implementation`, so `## Implementation phases` counts, and it ends at the next `##` or `#` heading. Boxes under a `####` or deeper subheading belong to the enclosing phase; any other heading ends it. A `### Phase N` in `## Verification notes`, `## Design` or `## Acceptance criteria` is no phase, with or without boxes — before, ticking a box under one made a commit ready on that heading alone |
| A spec with phase headings and none to scope | If no implementation section exists, or it holds no phase heading, the spec is read **unscoped** (`SpecPhasesUnscoped`). Two things follow, and they differ on purpose. **For display** it is not read as having zero phases — that would end a run at once and give the loop cap nothing to count: every `### Phase N` in the file is listed, and every dispatch or gate message naming a phase carries `SpecPhasesUnscopedWarning` as a sentence of its own. **For a commit it is refused** (the user, 2026-11-27): `phaseCommitReady` reports it not ready whatever is ticked, so the `phase-progress` guard declines — "a spec read unscoped is never commit-ready", with the warning as the reason — and the `spec_phase_committable` pre-gate condition fails with the same detail. No heading outside an implementation section can ship a commit. The remedy is in the spec: put its phases under a `## Implementation` heading |
| What holds the loop | An open box **inside** a phase holds the run on that phase, on purpose, until it is ticked or moved out. To park an item without holding the loop, put it under a non-`Phase` `###` heading — `### Deferred` is the blessed one: that heading ends the phase, so its boxes belong to no phase and never hold the loop |
| What still stops the close | A box under `### Deferred`, or anywhere else outside the phases, still counts for `SpecOpenItems`, so the spec cannot close while it is open |

| Question | Predicate | Never use it for |
|----------|-----------|------------------|
| Which phase is the work on? | `SpecCurrentPhase` — the lowest-numbered phase with an open box | "Is a commit ready" or "is anything open": boxes outside every phase are invisible to it |
| Does a commit ship a phase, and which? | `phaseCommitReady` — complete in the tree, not complete at HEAD | A phase count. A phase complete behind an open earlier phase **is** committable: an open box holds the loop through `SpecCurrentPhase`, not the commit |
| Is anything open at all? | `SpecOpenItems` — the close-spec guard's question | Naming a phase |

What a run says about it (MUX-130, Phase 4):

| Situation | What the run shows |
|-----------|--------------------|
| A phase is held by an open box | `${phase_hold}` (`resolvePhaseHoldText`) names the lowest open phase, its open items, and that an item left open on purpose holds the loop until it is ticked or moved under `### Deferred`. `50-spec-to-pr`'s `stuck-gate` carries it, and so does the `phase-progress` guard's decline |
| No phase is open, but boxes remain outside the phases | The same placeholder says so and names them — a message never implies the spec is finished while `SpecOpenItems` is non-zero |
| Nothing is open | `Nothing in the spec is open.` |
| A node names `${current_phase}` and no phase is open | The node's `message_no_open_phase` template is dispatched instead, chosen before substitution (`nodeMessage`), so a "no phase" sentinel is never set where a phase name belongs |
| Phase numbers repeat or run out of order | A warning line on every phase-naming dispatch and a `spec-phase-numbers` warn row; the run is not refused. Phases are read in file order and keyed by number |
| The spec numbers phases from 0 | `SpecCurrentPhase` returns an explicit *found* result, so an open Phase 0 is the current phase while a later one is also open. Before, `Number 0` doubled as "none found" |

Placeholders and the node field are in [Agent Bus CLI → `muxcode graph`](agent-bus.md#muxcode-graph).

**Branch freshness is a gate, not a note (MUX-166).** On 2026-09-09 run `1788966543`
(is-advising-gateway, PROMGT-623) implemented two phases on a branch cut on July 10, eight
squash-merges behind `main`, writing into `query_builder.py`, which `main` had deleted; build and
test passed each lap on the stale base, and the first signal was a `cdk diff` with 28 destroys. Plan
had written "8 behind" into the spec that morning — prose no instrument read. The graph now measures:

| Piece | Behaviour |
|-------|-----------|
| `BranchFreshness(repo, spec)` (`bus/branch_freshness.go`) | `git fetch origin +refs/heads/main:refs/remotes/origin/main` (30 s timeout; the explicit forced refspec so a narrowed `remote.origin.fetch` cannot leave a cached ref read as fresh), ahead/behind from `merge-base HEAD origin/main` — never `@{upstream}`, which read 0 behind on that run — and the upstream changes from `diff --name-status --no-renames -z` (a moved file reads deleted; paths literal), intersected with `SpecNamedFiles`: the Key files table's first column plus the current phase's backticked paths. With **no active spec** (60, 80 and 90 hold none) the overlap is measured against the files the branch itself changes since the merge base — tracked files differing from the base, committed, staged or not, plus untracked files git does not ignore (`branchChangedFiles`) — so it neither gates every run as unmeasured nor passes an overlap it never measured; `Freshness.OverlapSource` (`spec` \| `branch`) records which, and the summary then reads "upstream touches files this branch changes" rather than "spec files" |
| Verdict | Stale on any overlap, whatever the count; with none, stale at `MUXCODE_FRESHNESS_MAX_BEHIND` (5) behind |
| Fails closed (`Freshness.Unmeasured`) | A failed fetch, no merge base, a diff that cannot be listed, an unreadable spec, a fetch older than `MUXCODE_FRESHNESS_MAX_FETCH_AGE`, unmerged paths or a rebase in progress — each reads stale, never fresh |
| `50-spec-to-pr` | `branch-check`/`create-branch` → `refresh` (condition: `branch_behind {}`, `upstream_touches_spec_files false`) → `implement`, or → `sync-gate` (`wait_human`, text carrying `${output:refresh}`) → `sync` (commit `rebase`, running `muxcode sync-main`) → `refresh` (cap 3), or on a failed or unproven sync → `sync-conflict` (`wait_human`, `${output:sync}`) → `refresh` (cap 3). `loop-check` and `stuck-gate` re-enter through `refresh`, resetting `fix->build`, `sync->refresh` and `sync-conflict->refresh`, so a run that goes stale mid-way parks too. A re-entered `sync-gate` needs a fresh approval (MUX-132) |
| Every other builtin that implements work (Phase 5, 2026-11-25) | The same four nodes, built once by `freshnessCheckNodes`/`freshnessCheckEdges` (`bus/graph_templates.go`) with an id prefix: `<p>refresh` (the same two conditions), `<p>sync-gate` (`wait_human`, `${output:<p>refresh}`), `<p>sync` (commit `rebase`, `muxcode sync-main`), `<p>sync-conflict` (`wait_human`, `${output:<p>sync}`); `sync → refresh` and `sync-conflict → refresh` capped at 3. **`55-defect-backlog-loop`** carries two: `activated` → `refresh` → `implement`, measuring `main` itself against `origin/main`, re-crossed on every phase (`phases-left` → `refresh`, capped by `max_iterations_from_active_spec`, resetting both sync loops) and on every new defect; and, on the PR side, `ci-green` and `no-comments` fail into `pr-refresh` → `pr-fix`, measuring the defect's PR branch. `merge` → `select` resets all four sync loops. **`60-integration-suite`**: `suite-failed` → `refresh` → `fix`, the current branch. **`80-pr-review-fix`** and **`90-ci-fix`**: `fix-gate` → `refresh` → `fix`, the PR branch; their push nodes (and 55's `pr-push`) push with `--force-with-lease` if a sync rebased the branch. No added node sets `timeout_secs` and none is a spawn — the sync sends run on the 600 s default, as 50's does |
| Evidence | One `branch-freshness` lifecycle row per evaluation — info when fresh, warn when stale — naming the run and the numbers. A freshness condition records its summary as node output, which is how the gate text carries it; other conditions still record none |
| `graph validate` (`validateFreshness`) | A node that implements work (`implementsWork`: a `spawn`, or a `send`/`map` to edit) reachable from `start` or from a loop re-entry without crossing a freshness check is an error naming the node. Held to it: every template carrying a **builtin's name** — a user or project template that shadows one included, since it runs in the builtin's place — and any `requires_spec` template; a user template with its own name and no `requires_spec` is not. Every edge is followed, failure edges included, so a worker released by a failing send (60's `suite` → `suite-failed` → `fix`) is held too. A loop re-entry is the target of a capped success edge whose source is not itself a worker: `fix` → `build` is inside the lap its worker already sat behind the check for. Until Phase 5 the rule covered `requires_spec` templates alone (`50-spec-to-pr`) |
| `muxcode sync-main` (`bus.SyncOntoMain`) | Authority first — the commit agent or a verified person (`CheckSyncMainAuthority`, `BusActorVerified`), every other role refused before the fetch. Refuses an unsettled tree untouched; fetches and runs `git rebase --autostash origin/main`; aborts a conflicting rebase (HEAD where it was) and lists the files; when the rebase replays but restoring the autostash conflicts, reports `EXIT=1` naming the stash it kept, never dropping it. A clean sync is `EXIT=0` with the new ahead/behind. **On `main`** (the 55 road, `fastForwardMain`) it never rebases: after the fetch it runs `git merge --ff-only origin/main`, carrying the run's uncommitted work — modified tracked files, the untracked activated spec. It refuses with nothing changed and no stash made (`EXIT=1`) when `main` holds commits `origin/main` lacks, or when an uncommitted or untracked file is one the upstream changes touch, listing those files as the conflicts |

The sync stays a gated commit-agent mutation, never an auto-rebase: the 2026-09-09 rebase was a
re-home with conflicts, which no run should attempt unattended. The commit console's remote line
reads the same measure — ↑/↓ against `origin/main` as last fetched (`BranchDivergence`, no fetch) —
where it once read `@{upstream}`.

**Findings route to fix; the run closes the spec out.** The `review` node's outcome is read from the
first non-blank line of the reviewer's reply — `<n> must-fix, <n> should-fix, <n> nits`
(`reviewFindingsOutcome`) — so any must-fix or should-fix routes to `fix` even when the reviewer's
token says `EXIT=0`; a reply with no complete counts line holds rather than passing (on 2026-09-23 the
node recorded `outcome=success` twice over replies carrying must-fix). `fix` receives the failure
verbatim through `${failure_report}` (`expandFailureReport`, always the latest failure edge, never a
stale lap's). After the last phase, `loop-check` routes to `close-spec` — plan's `close-spec` action under
the `spec-complete` guard: status `Complete`, the move to `completed/`, the `backlog.md` row and
cross-references, the active pointer cleared — then `final-gate` and `push-pr` commit the close-out,
push and open the PR. A refused close-out is worked, not parked: `close-spec → criteria` (cap 2)
sends the open items plan reported to the run's spawn worker, whose changes then pass `close-build`,
`close-test` and `close-review` (a failure at any of them returns to `criteria`, each edge cap 2)
and `close-verify` — plan's `verify-spec` over the worker's report — before `close-spec` is asked
again. The worker commits nothing and ticks no box; `push-pr` commits its work with the close-out.
Past a cap the run fails, so a spec with open items is never pushed as complete. Until 2026-11-13
the refusal parked at a `close-stuck-gate` (retry ≤ 3) instead.

**Look before you ask** is the same rule at the other end of the story. `commit-pr-review-loop`
(removed 2026-09-24; its arc now lives in `80-pr-review-fix`, which opens the same way — `find-pr`
then `read-comments`, both read-only, ending the run gateless when there is no PR or nothing
actionable) opened with `gate1` — *approve staging, commit, push and PR creation* — and then the commit node,
whatever the branch's state. On 2026-09-16 run `1789586432` failed at 1/11: PR #99 was already open,
so the commit node was asked to create a PR that existed, on a tree with one unrelated uncommitted
file and no commit message, and its correct decline ended the run. The template now starts at
`pr-precheck`, a read-only `commit:pr-read` node that reports whether an open PR exists for the
branch using the literal tokens `verify-pr` already demands (`PR-CONFIRMED` plus its URL, or
`NO-PR-FOUND`); a `pr-exists` condition (`output_token: PR-CONFIRMED` since 2026-11-27, `output_contains` before) routes success straight to
`b` — watch the review feedback — and failure to `gate1`, now worded *"No PR exists yet"*. It can sit
ahead of the gate because `pr-read` is the commit role's one read-shaped action — `nodeRequiresGate`
exempts it and nothing else on that role — so the gate rule holds and a person is asked to approve
only when there is work to approve. Pinned by `TestCommitPrReviewLoopSkipsCommitWhenPrExists`, whose
negative control checks that the success edge *bypasses* `gate1` and `a` rather than merely preceding
them. The precheck's own outcome is attributed by the commit agent's `EXIT=` token, since `pr-read`
is evidenced by no command ([MUX-148](requirements/completed/MUX-148-node-outcome-reads-command-ran-as-task-done.md))
— and that token is **judged on the lookup, not the answer**. `git-manager.md`'s default (`EXIT=1`
when the requested state does not hold, naming PR existence as its example) would make an honest
`NO-PR-FOUND` a failure, and a failed node with only a success edge ends the run *failed with no live
edge* before `pr-exists` evaluates — the branch the template was built around, unreachable, with the
structural test still green. So both question-shaped nodes — `pr-precheck`, and `verify-pr`, which
carried the same latent shape since it shipped — say in their own message that a completed lookup is
`EXIT=0` either way and `EXIT=1` means the lookup itself could not be done; `git-manager.md` records
the override rule (a node's own message beats the default), `TestCommitPrReviewLoopQuestionNodesDeclareExitConvention`
pins the wording and `TestCommitPrReviewLoopPrecheckRouting` the routing, with the `EXIT=1` lookup
failure → `GraphRunFailed` as its negative control. The `c`→`d` gap that spec's Defect 2 records —
`d` asked to reply to review comments citing a fix nothing had committed — is closed the same
afternoon by `push-fixes`, a `commit:commit` node between `c` and `d` under `gate2`, whose approval
text now names the commit and push, with `d` told to cite the sha it reports
(`TestCommitPrReviewLoopCommitsFixesBeforeReplying`). And the executor now **seeds the verdict
token on the send road** as it has seeded spawn workers since MUX-148 Phase 3: `seedVerdictToken`
appends `verdictTokenInstruction` to every send dispatch whose action no command can evidence
(`edit`, `comment`, `review`, `update-docs`, `pr-read`, `jira-write`, …), because `c` (`edit:edit`)
would otherwise hold on every run — no command row can testify for it and `code-editor.md` carries no
`EXIT=` line. Seeding at dispatch closes the class rather than the instance; nodes a command evidences
are deliberately left unseeded, since their row is the stronger signal and a second one invites the
conflict hold (`TestSeedVerdictToken`, `TestExecSendSeedsVerdictForUnevidencedAction`). The same
template scan found `story-to-spec` asking its tracker-update nodes to reference a requirements doc
that `draft` created and nothing committed — recorded in MUX-148 as a finding for the user, not fixed.

**Workers, stalls and the watchdog (2026-09-09).** Four executor rules came out of the second
`spec-to-pr` run on MUX-159 (`1788930816-spec-to-pr-f7fb2610`), whose commit dispatch the daemon
answered for it and whose re-seeded implement worker was stopped by hand as a leftover:

1. **Graph workers are persistent.** A `spawn`/`map` worker whose run is still in flight is kept alive
   after answering its seed and reused on the next iteration (`acquireSpawnWorker` → `ReseedSpawn`,
   lifecycle `graph-spawn-reuse`). Between seeds it is idle by design, and `muxcode spawn list`/`status`
   read it as **`parked`** (`SpawnDisplayStatus`: running, run in flight, current seed answered) — the
   store's bare `running` had two such workers read as stuck agents and one stopped mid-run. Cancel the
   run to stop its work — `graph cancel` stops every run-owned worker first and purges session
   artifacts only once the last one is verified stopped and no cleanup step failed; a survivor, a send
   node whose agent is mid-turn, or a registry line it cannot read keeps the run `canceling`
   ([MUX-186](requirements/backlog/MUX-186-pr-89-cancel-races-and-fail-open-cleanup-merged-unaddressed.md)).
   A finished or missing run releases the worker to the normal reap path.
2. **A lost worker is replaced, not judged.** A worker that ends before answering its current seed —
   `spawn stop`, or its window gone — is a delivery failure, not a verdict. `replaceLostWorkers`
   re-dispatches the seed on a fresh worker (lifecycle `graph-spawn-replaced`, warn), sharing the
   redrive cap and bookkeeping with the stall paths, so a worker that keeps disappearing fails the node
   loudly after `graphRedriveMax` (3) as *"worker lost: … ended before answering, 3 replacements
   exhausted"* — rather than the run dying on "no live edge" with the phase untouched.
3. **A dead worker is resumed, not replaced — and verified before it is trusted**
   ([MUX-139](requirements/completed/MUX-139-claude-agent-auto-resume.md) Phase 3). The replacement
   above covers a worker whose *entry* ended. A worker still `running` in the registry, window live,
   seed unanswered, but whose Claude process has exited — its pane shows the
   `Resume this session with:` banner — has a conversation worth keeping. `resumeDeadWorkers`
   (`bus/spawn_resume.go`), run in the spawn/map tick right after `replaceLostWorkers`, reads the id
   from the pane's exit banner (pane only — graph workers have no worktree, so there is no transcript
   road) and relaunches the worker's own launch line plus `--resume <id>` (lifecycle
   `graph-spawn-resumed`, plus the `agent-resume id=… source=pane` row), sharing the redrive cap. It
   is **not reseeded yet**: `verifyResumedWorkers` holds the node — no task delivered, no completion
   read — until the resumed session has **positively started** (`resumedSessionReady`: Claude's `❯`
   composer found in the live tail of a `-J` capture below the last exit banner, excluding the typed
   launch line itself — matched by `agent launch` or `AGENT_ROLE=`, since a wrapped line keeps only its
   head on the `❯` row. It anchors on neither the launch text nor the banner surviving — Claude may
   redraw the screen over both — only on what the new session drew last; launcher text, a blank pane
   or process liveness prove nothing) **and** stayed free of the
   definition-unavailable banner for 5 s after that (`ready_at`, `resumeSettleSecs`) — Claude prints
   that banner even with `--agent`/`--agents` on the argv (MUX-136), and nothing else watches a spawn
   (`checkAgentHealth` covers `KnownRoles` only). Only then is it reseeded with a `[resumed]` preamble
   (`graph-spawn-resume-verified`). The banner at any point stops the worker and fails the node; a
   failed capture or an unstarted session stays pending, failing only after 60 s (`resumeVerifySecs`).
   When it cannot resume at all — no exit banner after 30 s (`deadWorkerConfirmSecs`), a non-Claude
   provider, or the cap reached — the node fails *"worker … exited before answering and could not be
   resumed"* and the worker is stopped (`graph-spawn-dead`), so a retry starts fresh instead of the
   run stalling on a corpse. **The stop precedes the node failure** (`failDeadWorker`): a node finished
   ahead of a stop that then fails would leave an unsupervised worker editing the shared checkout, so a
   stop that fails with the window live persists `stop_pending`, logs `graph-spawn-stop-failed` and
   keeps the node running and supervised; `retryPendingStops` runs **first** in `harvestRunningNode`
   for spawn and map nodes — ahead of the node timeout, `replaceLostWorkers` and the opt-out, so a
   disabled resume road or an expiring node still finishes a stop it owes. It services a `stop_pending`
   worker **whatever its registry status**: the daemon's `checkSpawns` refresh runs before the graph
   tick and marks a worker whose window vanished `completed`, and a manual stop marks it `stopped`,
   both with the stop still owed. `stopSpawnRole` confirms either (window gone, or killed), the mark is
   cleared, and the node fails with the reason saved at the time (`graph-spawn-stopped`) — never
   through a replacement or a timeout, which would lose that reason. `MUXCODE_AUTO_RESUME_DISABLE=1` skips `resumeDeadWorkers`
   entirely: the executor behaves exactly as before, with no node failure.
4. **The daemon's idle-task watchdog defers to the executor.** `checkIdleTaskCompletion` skips any
   in-flight task a running node dispatched (`bus.GraphOwnsTask`). On the run above it re-queued a
   duplicate of the commit dispatch and synthesized the reply from the pane at 75 s — ahead of the
   executor's own 90 s force-redrive, the one path that clears a parked prompt — so the node finished
   `unknown` on an unverified hold with no commit made. The executor's stall path (force-redrive,
   capped, loud failure) owns those tasks.
5. **A redrive never interrupts a working agent.** Both redrive paths ask `graphAgentIdleFn`
   (`IsAgentIdle`; a seam, because without tmux every agent reads busy) and skip a pane that is
   mid-turn — the agent has the task and is working, not stalled.

Pinned by `TestExecSpawnLostWorkerReplaced` and `TestGraphOwnsTask` (`bus/graph_exec_test.go`) and
`TestSpawnDisplayStatusParked`/`TestFormatSpawnParked` (`bus/spawn_test.go`).

### Diff Preview Flow

```
1. Agent proposes an edit (Write/Edit tool)
2. PreToolUse hook (muxcode-preview-hook.sh) fires
3. Hook dismisses any pending prompt, cleans stale diff from prior rejected edit
4. Hook opens the file in nvim at the target line (folds open, search cleared)
5. For Edit tool: python3 generates temp file with proposed change
6. Hook opens diff split with scrollbind (original below, proposed above)
7. After 150ms: separate send-keys jumps to changed line (scrollbind must be active first)
8. User reviews in nvim, accepts or rejects in Claude Code
9a. Accept → PostToolUse hook waits ~1s for preview to finish, cleans diff, reloads file
9b. Reject → Next tool's PreToolUse hook (muxcode-diff-cleanup.sh) cleans diff
```

**Key constraints:**
- Every nvim command in a `|` pipe chain needs its own `sil!` prefix
- Jump-to-line must be a separate `tmux send-keys` after 150ms so scrollbind is active
- Concurrent hook invocations (global + project settings) guarded by temp file age (< 3s → skip)

### Window Resize Flow

When the attached terminal changes size — a monitor resolution change, a window
tile, or detaching and reattaching from a differently-sized client — tmux resizes
the terminal app but leaves each window at its old geometry, clipping the session
until it is recreated. A `client-resized` hook (tmux 3.0+, in `config/tmux.conf`)
calls `muxcode resize` to auto-refit **every window in every session** live — including
detached subsessions — no restart needed:

```
1. Attached client changes size (resolution change / tile / reattach)
2. tmux fires the client-resized hook
3. run-shell -b "muxcode resize"
4. Pass 1 — attached sessions: each window re-fit to its connected client (resize-window -A)
5. Pass 2 — detached sessions: fit size read back from an attached window and
   pushed explicitly (resize-window -x/-y), since -A is a no-op with no client
6. Every session tracks the new size — not just the window in view, not just the current session
```

```
set-hook -g client-resized 'run-shell -b "muxcode resize"'
```

**Key constraints:**
- The work is done by `muxcode resize` (`bus/resize.go`, `ResizeAllWindows()`) rather than an inline tmux one-liner, for two reasons:
  - **All sessions, not just the current one.** The old inline form (`tmux list-windows | cut -d: -f1 | xargs -I{} tmux resize-window -t :{} -A`) could only ever see the *current* session, so detached subsessions kept their clipped geometry until switched to and resized by hand. `muxcode resize` walks every session via `tmux list-windows -a`.
  - **Detached sessions.** `resize-window -A` fits to the largest *connected* client and is a **no-op** for a session with no client attached, so a cross-session one-liner still could not refit a detached subsession. `muxcode resize` reads the fit size from an attached window (every session shares the same status-bar geometry) and pushes it explicitly with `resize-window -x/-y`; that explicit size is harmlessly overridden the next time a client attaches.
- Two-pass design: attached windows use `-A` (status-bar-aware, honours true client size); detached windows get the explicit fit size copied from an attached window.
- Tab-delimited `list-windows -a` parsing tolerates session names containing `:` (a legal tmux character) that would corrupt a `cut -d:` split.
- Requires tmux >= 3.0 (already a project prerequisite)
- Integration test: `scripts/test-resize-hook.sh` verifies the hook is registered and that its action refits a clipped background window back to the client size; unit tests in `bus/resize_test.go`

## Bus Protocol

### Bus directory location

All bus state — inboxes, receipts, role histories, `graphs/`, the spawn registry, agent-definition
and sandbox hashes, the active-spec pointer, `config/{role}.env` overrides — lives in one
per-session directory, `BusDirBase()/muxcode-bus-{session}` (`bus/config.go`). The base resolves as
the test override, else an absolute `MUXCODE_BUS_BASE`, else `StateDir()/bus`, where `StateDir()` is
an absolute `$XDG_STATE_HOME/muxcode`, else `~/.local/state/muxcode`. There is no `/tmp` fallback:
an unresolvable home panics.

**Why not `/tmp`** ([MUX-208](requirements/completed/MUX-208-durable-bus-state-in-tmp-deleted-by-macos-tmp-cleaner.md)).
The bus lived at `/tmp/muxcode-bus-{session}/` until 2026-11-13. macOS runs `tmp_cleaner` daily at
00:00 and deletes every `/tmp` file whose atime, mtime and ctime are all more than three days old,
and APFS does not advance atime on reads — so anything written once and then only read is deleted
after about four days. A `50-spec-to-pr` run parked on a `wait_human` gate lost its frozen
`graph.json` that way; the daemon then logged `graph-step-error` every 2 s and rotated every other
row out of the lifecycle log.

**One resolver.** Nothing outside `bus/config.go` computes the path:

| Consumer | Reads |
|----------|-------|
| Go code | `bus.BusDir(session)` |
| Panes, hooks, the daemon | `MUXCODE_BUS_DIR` (`bus.BusDirEnv`), exported by `LaunchSession` (process env and `tmux set-environment`), the control pane (`-e`), the daemon on start (process env **and** tmux session env, so `upgrade-daemons` re-exports it into a session launched before the install) and every `muxcode agent launch` (always overwritten). The launcher and the daemon also copy the inputs `BusDir` resolves from — `MUXCODE_BUS_BASE` and `XDG_STATE_HOME`, each only when absolute in that process — into the tmux session env (`ExportBusBaseEnv`), because muxcode recomputes the directory from them: a pane created later without them would resolve a different bus |
| Anything not launched by muxcode | `muxcode bus-dir [session]` — session defaults to `$BUS_SESSION`, exit 2 with neither |
| Agent definitions | `${MUXCODE_BUS_DIR:-$(muxcode bus-dir)}` |
| Integration scripts | `scripts/lib/muxcode-bus-dir.sh` (`muxcode_bus_dir <bin> <session>`; refuses a non-absolute answer) |
| `scripts/muxcode-daemon-monitor.sh` | `$MUXCODE_BUS_DIR`, else `muxcode bus-dir`; exits 1 rather than fall back to `/tmp` |
| The LLM harness (a separate stdlib-only module) | `$MUXCODE_BUS_DIR`, else its own mirror of the base resolution (`resolveBusDir`) |

**Migration** (`MigrateLegacyBusDir`, `bus/busdir_migrate.go`). A `/tmp/muxcode-bus-{session}` with
no directory yet at the new location is moved under a flock (`<base>/.muxcode-bus-<s>.migrate.lock`),
logging one `bus-dir-migrated` row. The move is `os.Rename` on one device; across devices it copies
into a hidden staging directory (`.muxcode-bus-<s>.migrating-<pid>`) and renames that into place, so
no destination ever exists half-copied. Nothing moves on an overridden base or inside a test binary.

| Road | When | Conflict logged |
|------|------|-----------------|
| First resolution | The first `BusDir()` call for a session in each process; concurrent resolutions wait for the move | No — every process would log it |
| Session launch | `LaunchSession` | Yes (`ReportLegacyBusDirConflict`) |
| Daemon start | Daemon `Run` | Yes |

The first-resolution road exists because of the install window: `./build.sh` runs `make install`
and then `upgrade-daemons`, and between the two any new-binary process — a hook, a version read —
would otherwise create an empty bus at the new location first, turning the daemon-start migration
into a conflict that abandons the session's real state. When both directories exist the new one
wins and the legacy one is left for the user (`bus-dir-conflict`). A failed move logs
`bus-dir-migrate-failed`, is never remembered, and panics in `BusDir` — stopping the launch or the
daemon — rather than hand back a path a caller would initialize beside the stranded state.

An agent already running at install time keeps its old environment: its inbox listener holds the
old path until it restarts and the daemon's wake road re-drives it; panes launched earlier lack
`MUXCODE_BUS_DIR` until the agent's next relaunch, and everything that reads the variable falls back
to `muxcode bus-dir`.

**What moved with it, and what did not.**

| Path | Location | Why |
|------|----------|-----|
| Spawn worktrees | `StateDir()/spawn/{session}` (`muxcode-spawn-{session}` beside the bus on an overridden base); existing worktrees keep the path in their spawn entry | They hold uncommitted work, and macOS sweeps `$TMPDIR` too |
| Analyze trigger | `/tmp/muxcode-analyze-{session}.trigger` | Rewritten on every edit |
| Preview temp file | `/tmp/muxcode-preview-{session}.tmp` | Rewritten on every preview |
| Codex package caches | `/tmp/muxcode-cache-<uid>` | A cache ([MUX-160](requirements/completed/MUX-160-tmp-go-cache-leak-unclearable-pressure.md)) |

`DiscoverSessions` follows the base (a missing base is no sessions). `CleanupStale` scans the bus
base, plus `/tmp` on the default base — preview files, triggers and legacy buses not yet migrated —
and the spawn root. `MuxcodeTmpFootprint` adds the bus base while `/tmp` stays measured for the
caches. The Codex writable roots (`muxcodeStateRoots`) include `BusDirBase()`, without which a
sandboxed Codex agent could not `muxcode send`, and Claude permission profiles carry a `Read()` rule
for the resolved base (`busDirReadRule`). Go tests never reach the real state directory: every
package `TestMain` pins `XDG_STATE_HOME` to its run's temp root.

### Message Types

- **request**: Ask an agent to do something. The recipient should reply with a response.
- **response**: Reply to a request. Include `--reply-to <id>` to link to the original.
- **event**: Informational notification. No reply expected.

### Auto-CC

Messages from build, test, review, and deploy agents to any non-edit agent are automatically copied to the edit inbox. This gives the orchestrator visibility without explicit routing.

A message may name where its reply goes: the optional `reply_role` field (`Message.ReplyRole`). `ReplyTarget(m)` returns it when set and the sender otherwise, normalized, and the "To reply" line an agent is shown is built from it. The one user today is the test→review chain request, which sets `reply_role: edit` (`bus.NewChainRequest`, [MUX-213](requirements/completed/MUX-213-unrequested-test-runs-fire-review-chain-and-reviews-answer-twice.md)): the review reply is then addressed to edit directly, so there is no auto-CC copy and edit is told once, and the test agent that nominally sent the request receives nothing. Before that, a chain review reached edit twice and the test agent once — and the copy to a Codex test agent restarted the suite.

A Codex **test** agent woken with an inbox that holds no request is told so: `CodexPromptSubmitContext` frames it with "none of them is a request. You run tests only for a request: run no tests and send no reply for these, then stop" (`codexTestNoRequestPreamble`) instead of the request preamble, because a response presented under "Handle every request below now" was read as work, and timeout notices started runs the same way. The framing is the test role's alone, and applies only when no consumed message is a request — a reply, a timeout notice, or both. Any inbox carrying a request keeps the request preamble, and so does every other role whatever it receives: edit, for one, must carry on delegated work when its result arrives. A live check with a real Codex test agent (`scripts/test-unrequested-test-cycles.sh --live`) shows it running the suite for a request and starting none for a reply, a notice or an idle wake.

### Notification Flow

1. `muxcode send` delivers message to inbox file
2. `Send()` creates a delivery status file (`delivery/{msg-id}.status`) tracking the message lifecycle (sent → delivered → responded)
3. If the message has `ReplyTo`, `Send()` marks the original message as "responded"
4. `send` calls `Notify()` to alert the recipient (provider-aware):
   - **No consumer** (checked first, MUX-180): a role nothing can read for — no window, no `--poll`/`--wait` listener, no running headless agent (`RoleHasConsumer`, `bus/consumer.go`) — is not notified at all. No trigger file, no injection attempt, `nil` returned, and one `notify-no-consumer` lifecycle row per episode. Details below
   - **Trigger file** (for every role that has a consumer): writes timestamp to `trigger-{role}.notify` — agents running `muxcode inbox --poll` detect this via `stat()` polling (no pane interaction, no TOCTOU race)
   - **Polling agents** (`--poll` or `--wait` active): skipped for send-keys — the poll loop watches the trigger file
   - **Harness panes**: skipped — they poll inbox directly
   - **Non-hook providers** (OpenCode, Codex CLI, local LLM): routed directly to `provider.SendWakeUp()` — OpenCode and Codex inject message payload via send-keys (self-addressed messages filtered to prevent echo loops — `isLoopingSelfSend` in `bus/inbox.go` refuses every self-send at `Send` except the launch-time bootstrap, and that exemption is keyed on type **and** action (`isStartupBootstrap`: `request:startup`); an agent's own `response:startup` is correlated through `recordUndeliveredReply` and never delivered or CC'd. On 2026-09-09 a codex test agent that answered its bootstrap with `--reply-to` acknowledged its own acknowledgement every 5 s — 16 rows in a minute — a one-role echo `DetectMessageLoop` reports but cannot break: [`MUX-169`](requirements/completed/MUX-169-startup-self-reply-echo-loop.md)), local LLM is no-op
   - **Idle Claude Code agents** (at `❯` prompt, including edit): `send-keys` "You have new messages" + Enter to wake them up — preceded by `TmuxDismissOverlay` (Escape → `C-e` absorber, a gap on each side) to clear a feedback-survey or autocomplete overlay that would otherwise eat the Enter. The absorber, not the gap, is what keeps the payload's first character from fusing with the pending `ESC` into a Meta chord; a bare gap bets on the composer's escape window (30–50 ms on claude 2.1.258), a constant muxcode does not own ([`MUX-163`](requirements/completed/MUX-163-prompt-inject-escape-eats-first-char.md))
   - **Active Claude Code agents** (including edit): `display-message` (passive status bar flash)
5. If auto-CC fires, `send` also notifies edit
6. The daemon provides fallback notifications for all roles
7. When an agent reads its inbox via `Receive()`, consumed messages are marked "delivered" in their status files

#### A role nothing can read for

A role can be configured without being launched — `analyze` is a known role with no window in a default session — and that is a supported state, not a fault. What matters is whether anything can **consume** its inbox, not whether it has a window: `RoleHasConsumer` is true for a window, a live `muxcode inbox --poll` or `--wait` listener, or a running headless agent, and an unreadable or empty window list is indeterminate and counts as having one. On 2026-09-10 a windowless `analyze` was sent to, notified, and refused at pane capture 164 times in 28 hours while its inbox reached 109 messages ([MUX-145](requirements/completed/MUX-145-messages-routed-to-windowless-role.md), [MUX-180](requirements/completed/MUX-180-daemon-notifies-windowless-roles-forever.md)). Three roads now ask the question before they act, each reporting once per role per episode and again only after a consumer has come and gone:

| Road | What is skipped | Lifecycle row |
|------|-----------------|---------------|
| `bus.Send` (`refuseWithoutConsumer`) | The message is refused — `ErrNoConsumer`, `NOT SENT` at the CLI | `send-no-consumer` |
| `bus.Notify` | The trigger file and the wake-up. The check sits before the trigger write, so all of the daemon's notify call sites inherit it | `notify-no-consumer` |
| The daemon's analyze route (`bus.RouteToRole`, before `TransitionWorkflow`) | The `analyzing` workflow transition and the send behind it — the workflow never enters a state whose agent cannot receive | `route-no-consumer` |

Each road keeps its own marker in the bus directory (`<event>-<role>.marker`, through the shared `NoteEpisode` / `EndEpisode`). A skipped role is not blacklisted: the first call that finds a consumer clears the marker and proceeds normally.

**The injection guard's signal is kept.** A window that is **present** but whose pane capture fails passes the consumer check, reaches the guard, and still logs `injection-refused` — that row means a dead agent's shell was about to receive a payload ([MUX-164](requirements/completed/MUX-164-codex-trust-prompt-reads-idle-wakeup-into-shell.md)), and the per-cycle noise from an absent window used to bury it.

**The inbox cap.** A role the consumer check passes can still stop consuming — an agent dead behind its window, a listener that went away. So every inbox is bounded at `InboxCap`, 50 unconsumed messages (`bus/inbox_cap.go`). `appendCapped` is the only write into an inbox, for the addressee and for the auto-CC copy alike: under a per-inbox lock (`lock/inbox-cap-<role>.lock`) it counts, and at 50 refuses with `ErrInboxFull` rather than appending. Nothing already queued is dropped, and every message type is bound, an agent's own startup message included. Partial consumes (`receiveMatching`, `ConsumeByID`) hold the same lock across take-and-restore. The lock fails closed: if it cannot be taken nothing is written and the lock error is returned. Reaching 50 writes one `inbox-full` lifecycle row per episode and sends edit one `inbox-full` event naming the role; when the full inbox is edit's own there is only the row, since a message about it would meet the same cap. An auto-CC copy that would take edit past its cap is not made — the original is still delivered and the sender is not told. An append that finds the inbox below 50 ends the episode, so a refill alerts again.

Never use `send-keys` on **active** agents — it disrupts Claude Code's input buffer, interrupts in-progress tool execution, and causes agents to stall at "Interrupted" prompts.

**The `❯` prompt alone does not mean idle.** Claude Code renders the composer *while a tool call runs*, so `IsAgentIdle()`/`PaneHasIdlePrompt()` — which scan the capture for the `❯` character, all lines, because a decorative footer sits below the prompt — are true of a busy agent. They answer "is there a prompt on screen", not "is this agent free". Any road that is about to *type into* a pane must additionally consult `AgentIsWorking()` (live-turn evidence, provider-aware) or `PaneShowsRecoverableIdle()` (`❯` **and** not thinking); see [Daemon watchdogs](#daemon-watchdogs) for which road uses which. Treating the bare prompt as proof of idleness is what let the stall watchdog interrupt a running integration script ([MUX-171](requirements/completed/MUX-171-stall-watchdog-redrive-kills-busy-claude-tool.md)), and it is the same error behind the idle-task rescue closing live work ([MUX-112](requirements/completed/MUX-112-idle-task-rescue-closes-live-work.md)).

### Delivery Tracking

Every message sent through the bus gets a delivery status file at `delivery/{msg-id}.status` tracking its lifecycle:

| State | Written by | Meaning |
|-------|-----------|---------|
| `sent` | `Send()` | Message appended to recipient inbox |
| `delivered` | `Receive()` / `ReceiveDelivered()` | Message consumed from inbox by recipient |
| `acked` | `Receive()` → `WriteReceipt()` | **Receipt** — the agent's own runtime read the message (see below) |
| `responded` | `Send()` with `ReplyTo` | Response sent with matching reply-to ID |

Query status via `muxcode track <msg-id>`. Expired status files are cleaned by `CleanExpiredDeliveries()` based on `SentAt` age.

Core code: `bus/delivery.go`, `cmd/track.go`.

#### Delivery receipts (delivery-acknowledgement)

The [delivery-acknowledgement](requirements/completed/MUX-050-delivery-acknowledgement.md) redesign replaces the daemon's pane-scrape "did it look idle?" delivery inference with a **positive receipt** — a per-message signal that an agent actually consumed a message — plus **agent self-poll**. A receipt's *kind* depends on whether the provider can consume its own inbox in-process:

| Provider | Receipt kind | Written by |
|----------|--------------|-----------|
| Claude Code, local harness | `acked` — true consume-ack | The agent's own `muxcode inbox` read (Claude keeps `muxcode inbox --poll --loop` alive via the [Stop hook](hooks.md#hook-stop-self-poll-re-launch) — that listener only waits and writes no receipt, MUX-255; the harness consumes in-process) |
| Codex on the hook road | `acked` — written by `hook stop` / `hook prompt-submit` when delivery rides the hook (the payload is never typed into the pane) |
| OpenCode, scrape-road Codex | `delivered` — verified-inject | Daemon's `SendWakeUp()` → `confirmInjectionAndConsume()` (`bus/inject_verify.go`): confirms the injected text left the composer, then consumes and writes the receipt. Not a true consume-ack — the TUI can't run `muxcode inbox` in-process |

A daemon backstop, **`checkPollHealth`**, watches for a growing **receipt gap** (inbox messages un-receipted past a threshold) — a positive signal a self-poll loop or delivery sidecar died — and re-drives delivery through `ForceDeliver` with `force` for **every** provider, alerting edit with a `delivery-gap` event if the gap persists. Forced means it bypasses the unforced wake's in-flight-task skip while keeping MUX-171's busy gate (`AgentIsWorking`): a mid-turn pane is still refused, and that refusal writes `delivery-gap-skip` once per gap episode, not per poll. It used to call the listenerless providers' *unforced* `SendWakeUp` — the same call that had just refused — so on 2026-09-25 a codex review agent idle behind an already-answered in-flight task was refused every 15 s until the 600 s task timeout, with the daemon logging "will retry" each time ([MUX-192](requirements/completed/MUX-192-stale-in-flight-task-starves-codex-delivery.md)). The unforced wake itself is now bounded by one shared gate (`unforcedWakeGate`, `bus/wake_gate.go`): a task withholds a wake only while it is under the 5 s send grace, unanswered, and not itself the pending request; every refusal is a `wake-skipped` row naming role, task and age. And `checkTrackedTasks` completes an in-flight task whose answer arrived under **another request id** for the same `(from, to, action)` (`TaskAnsweredElsewhere` — the chain's review request and edit's tracked one, answered once) instead of holding it to the timeout, logging `task-answered-elsewhere`.

**Rollout — default ON (soak):** the cutover is now the **default**. `ackDeliveryActive()` returns ON unless rolled back, in precedence order: `MUXCODE_DELIVERY_ACK_DISABLE=1` (env hard kill switch back to pane-scrape delivery, needs a daemon restart), `MUXCODE_DELIVERY_ACK=off` (env opt-out; `=on` pins it on), then the instant restart-free runtime marker `delivery-ack.off` written by `muxcode delivery-ack off` (the daemon re-reads it every poll loop; `on` clears it). While the cutover is active the receipt model is fully in charge and the pane-scrape delivery machinery above is **bypassed but still present** as a fallback — its physical removal is a soak-gated follow-up ([remove-gated-pane-scrape-delivery](requirements/backlog/MUX-012-remove-gated-pane-scrape-delivery.md)), still blocked until the receipt-gap backstop mis-fire is resolved. Core code: `bus/delivery.go` (`WriteReceipt`/`ReadReceipt`/`ReceiptGap`), `bus/inject_verify.go`, `daemon/daemon.go` (`checkPollHealth`, `ackDeliveryActive`).

**What counts as received.** "Un-receipted" is decided by one read-side predicate, `hasReceipt()` (`bus/delivery.go`): `AckedAt > 0` **or** `Status == responded`. A reply implies receipt, and is strictly stronger evidence than a consume-ack — the agent did not just read the message, it finished the work and answered. The second clause exists because `MarkResponded()` records a response without setting `AckedAt`; without it an answered-but-never-consumed request read as un-receipted forever, the gap counted it permanently, and the backstop re-drove delivery for work already done — observed live as ~21 hours of repeated re-drives and duplicate LGTM echoes from a single review request. `MarkResponded()` is also the single choke point that drains the answered row from the responder's inbox (`ConsumeByID`), resolving the recipient from the original request's `To` so a stale correlation still drains the right inbox, and covering the `--wait` fallback where a response is correlated with no `ReplyTo`. While the cutover is on, the daemon's `checkIdleAgents` / `checkParkedInput` / `checkPaneSweep` are bypassed — the machinery MUX-012 above tracks removing.

**Correlation is the responder's job.** The bus advances a request to `responded` only for the id a reply names (`--reply-to`); handed the wrong id it marks the wrong message and the request stays `acked`, its sender's tracked task in flight until the timeout. The local LLM harness consumes a whole inbox batch at once, so it is the one that must choose ([MUX-111](requirements/completed/MUX-111-harness-reply-miscorrelation.md)):

| Batch | What the harness sends |
|-------|------------------------|
| One request, with or without responses and events around it | One reply — recipient (`ReplyTarget()`, so a chain request's `ReplyRole` is honoured), action and `--reply-to` id all taken from that request |
| Several requests | The batch runs as **one** conversation, and its answer is sent to **each** request as that request's own reply, in arrival order |
| No request | Processed, no reply |
| A message the role sent itself | Dropped at consume (`dropSelfSends`, `harness/bus.go`), except the launch-time `request:startup` bootstrap — the bus's own rule, which `muxcode inbox` already applies; the harness repeats it for an inbox the CLI did not filter |

Before, a single reply took all three fields from whichever message arrived last: a `[request, response]` batch answered the response, and of several requests only the last was answered. Core code: `harness/loop.go` (`batchRequests`, `processBatch`).

**Who consumed it.** A receipt names the process that wrote it: `acked_pid`, and `acked_parent_alive` — false when that process had already been reparented to pid 1 (`WriteReceipt`, `bus/delivery.go`; MUX-156). The role alone made a live listener and an orphaned one indistinguishable after the fact. Both fields are absent on receipts written before they existed, and a Linux subreaper adopting an orphan is not detected — it reads as a live parent.

**A receipt means an agent read it (MUX-255).** A Claude agent's `muxcode inbox --poll --loop` listener only waits. When the inbox holds a message it peeks, prints a notice — each message's id, sender, type and action, never its payload — and exits; the agent's own `muxcode inbox` (`bus.Receive`) then consumes and writes the receipt.

| | Before 2026-12-09 | Now |
|---|-------------------|-----|
| The listener, on a message | Consumed it, printed it, wrote `acked` | Peeks, prints a notice naming it, writes nothing |
| Where the message is after the listener returns | The listener's output file only | The inbox |
| What `acked` records | The listener printed it | An agent's `muxcode inbox` read it |
| `acked_pid` | The listener's | The reader's |
| An abandoned listener | Ate each message into a pipe nobody read, receipted | Costs an unread notice; the message stays in the inbox, unreceipted, for `checkPollHealth` |

The old receipt was written before any agent had read anything. Claude Code's background-task completion notice carries the output file's path, not its text, and says not to read it; an agent that ran `muxcode inbox` instead found the inbox empty and went idle. Commit lost two requests that way on 2026-12-08 with `diagnose` reading it healthy, and edit three graph dispatches on 2026-12-09. The protocol text (`BuildProtocol`, `bus/prompt.go`) and the Stop hook's text (`StopHookPollReason`) now say the same thing as the code: run `muxcode inbox` each time the listener completes, act, reply, then relaunch — never act on the notice alone, never relaunch before reading. `SetPolling` stays newest-wins, so `IsPolling` still describes the listener the runtime is reading.

**The full drain is locked (MUX-255).** `bus.Receive` — the read behind a bare `muxcode inbox` — claims and reads the inbox under the role's inbox capacity lock (`withInboxCapLock`, `drainInboxLocked`), as the partial consumes already did. Every consume shares one `.consuming` path, and two unlocked drains — two `muxcode inbox` reads racing — let the second rename the emptied inbox over the first's unread `.consuming`, losing its messages. `test-listener-delivery`'s section B found it: it read one of five requests exactly once before the lock.

**A consume leaves a trace, or the message stays (MUX-256).** A sender recovering an interrupted
send asks `bus.MessageReached` whether its message already arrived, and a message gone from the
queue with no receipt would read as "never arrived" and be sent again. So every consume, for every
agent, writes its receipt under the role's inbox capacity lock — the lock `MessageReached` reads
the queue and the delivery status under — and `WriteReceipt` returns its error instead of
swallowing it.

| Consume | Order | A receipt that fails |
|---------|-------|----------------------|
| `Receive` (a bare `muxcode inbox`), `ReceiveMatchingFunc`, `ReceiveFromFunc` — `acked` | Unmatched rows written back first; then each taken row receipted; then the claim committed (`commitReceiptedClaim`). A failed write-back receipts nothing and keeps the claim, which the next claim restores whole | The message **stays queued**, in claim order, and is not returned to the reader; one `receipt-write-failed` lifecycle row (`receiptConsume`) |
| `ReceiveDeliveredIDs` — the daemon's pane-injected batch, `delivered` | The same order | Never kept: the batch is already in the agent's pane, and a kept row would be injected again. The message's session-log row is ensured instead (`EnsureMessageLogged`), the third trace `MessageReached` reads; if that fails too, `receipt-write-failed` says the message was injected with no receipt and no log row |
| `ConsumeByID` — a request already answered or withdrawn | Unchanged | The row is dropped anyway and the failure logged: its status already records it, and a kept row would stay actionable |

`queuedIDs` (`bus/task.go`) — the "is it still queued" read — counts a stranded `.consuming-id`
beside the inbox and `.consuming`, so a message mid-`ConsumeByID` is not read as gone. The one case
these rules do not close is recorded under
[the tracker notice](#graph-orchestration-control-plane): an injected batch whose receipt and log
write both fail.

### Edit inbox polling (`--wait`)

The `--wait` flag on `send` provides inline response delivery for agents that need synchronous request/response patterns:

1. Edit agent runs: `muxcode send build build "Run ./build.sh" --wait`
2. Bus delivers the message and notifies the recipient
3. `--wait` enters a poll loop — checks the sender's (edit's) inbox every 2 seconds
4. When a response arrives, `--wait` consumes it and prints it to stdout
5. The response appears as part of the Bash tool result — no separate inbox check needed

Timeout is controlled by `MUXCODE_INBOX_POLL_TIMEOUT` (default: 600 seconds). If no response arrives before timeout, `--wait` exits with a timeout message. `--track` instead returns at once and the daemon wakes the sender when the response lands. Both record a task under `tasks/` (`muxcode tasks`).

**Why not PostToolUse hooks?** Hook stdout is never seen by Claude Code — hooks are fire-and-forget side effects. A previous approach using a PostToolUse inbox-polling hook consumed the inbox but the output went nowhere. The `--wait` flag solves this by keeping the poll inside the original Bash tool invocation, so the response is part of the same tool result stream.

### Lock mechanism

Agents indicate busy state via lock files at `$MUXCODE_BUS_DIR/lock/{role}.lock`. The dashboard TUI reads lock status for display. Commands:

- `muxcode lock [role]` — create the lock file
- `muxcode unlock [role]` — remove the lock file
- `muxcode is-locked [role]` — check status (exit 0 if locked, 1 if not)

## Memory System

Memory has two layers:

```
~/.config/muxcode/memory/            # Global (cross-session, all projects)
├── shared.md                        # Universal shared learnings
├── {role}.md                        # Universal per-role learnings
└── {role}/                          # Daily archives
    └── YYYY-MM-DD.md

.muxcode/memory/                     # Project-level (per-project)
├── shared.md                        # Cross-agent shared learnings
├── edit.md                          # Edit agent learnings
├── build.md                         # Build agent learnings
└── ...                              # Per-role files
```

When agents read context (`muxcode memory context`), global memory is prepended before project memory. Project-specific learnings can override or refine global patterns. Use `--no-global` to skip global memory.

Agents can search memory with `muxcode memory search "<query>"` (BM25 ranking by default with IDF weighting, length normalization, and 2x header boost; keyword mode also available via `--mode keyword`). List all sections with `muxcode memory list`. Both support `--role` filtering and `--scope project|global|all`.

Memory files rotate daily — on first write each day, the previous day's file is archived to `{role}/YYYY-MM-DD.md`. Archives are retained for 30 days. Context includes the active file plus the last 7 days of archives by default (`--days N` to override). Both global and project memory rotate independently.

## Hook Architecture

Hooks are Claude Code shell hooks configured in `.claude/settings.json`. They run asynchronously and receive tool event JSON on stdin.

| Hook | Phase | Trigger | Mode | Purpose |
|------|-------|---------|------|---------|
| `muxcode hook guard` | PreToolUse | Bash, MCP tools | sync | Block prohibited commands in edit window; block `docs/**/*.md` writes outside plan; block unauthorized Jira/Confluence writes (see [Atlassian write authority](#atlassian-write-authority)) |
| `muxcode-preview-hook.sh` | PreToolUse | Write/Edit | async | Show diff preview in nvim |
| `muxcode-diff-cleanup.sh` | PreToolUse | Read/Bash/etc | async | Clean stale diff preview |
| `muxcode hook analyze` | PostToolUse | Write/Edit | async | Route file events, trigger daemon |
| `muxcode hook bash` | PostToolUse | Bash | async | Drive build-test-review, deploy-run-watch chains + conditional evaluation + subscription fan-out |
| `muxcode hook scrub` | PostToolUse | Bash | **sync** | PII-sensitive Claude roles only, registered by `--settings` at launch (`ClaudeScrubSettings`), not in `config/settings.json`: replaces the result the model reads with the `ScrubForRole` text under the `PIIScrubNotice` (`updatedToolOutput`, exit 0 only — a non-zero exit fires `PostToolUseFailure`, which cannot replace; MUX-203) |

### Hook Chain Guarantee

The build-test-review and deploy-run-watch chains are **deterministic** — driven by bash hooks detecting command exit codes, not by LLM decisions. Chain actions support conditional expressions (22 condition types evaluated as AND logic, including `command_match`/`command_not_match` on the triggering command, `first_command_match` on that command's first shell statement alone (`firstStatement`) and `grep_files_match` on a grep's input-file operands — the watch chain's log-reader gate, which a `cd … &&` wildcard, a later `;` statement or a search pattern that merely says `.log` cannot reach (MUX-177; PR #177 review) — `swiftpm_query` — a boolean predicate, not a glob, true for a SwiftPM query such as `swift test --list-tests`, `spec_phases_remaining` for spec-driven loops, `spec_phase_committable` for the per-phase commit check `spec_branch` for the start-of-run branch check, `branch_behind` and `upstream_touches_spec_files` for the branch-freshness gate, `spec_closed_out` for `110-pr-merge`'s `spec-gate` check ([PR spec close-out guard](#pr-spec-close-out-guard)), and `output_token` — the graph sentinel test, the token as a whole word in an occurrence the preceding word does not negate, which every builtin template's sentinel condition uses since 2026-11-27 in place of the substring `output_contains`) with first-match-wins semantics on action arrays. This ensures the chains fire reliably regardless of how the agent phrases its output.

### Atlassian write authority

Jira and Confluence are **shared systems the user's team sees** — a description rewrite, comment, issue link, or transition lands under the user's name and cannot be quietly reverted. Writes are therefore gated to exactly one role, the same way `CheckCommitAuthority` gates git mutations. Prose in agent definitions did not hold this line: the plan agent once rewrote a Jira description, posted a comment, and linked a second story as a side effect of a spec-revision request, because its own definition instructed it to while the edit agent's definition claimed edit owned the integration.

That role is the **plan agent** (`atlassianAuthorityDefault` in `bus/atlassian_authority.go`): plan owns the shared *written* artifacts — specs under `docs/` and the tracker items those specs describe — so the tooling and the ownership sit together. The authority previously sat with edit, justified by edit being the only agent in direct conversation with the user; plan does not have that property, so the human-in-the-loop guarantee is replaced by a scope rule aimed squarely at the incident above: **plan writes only on an explicit user-initiated request relayed from edit, never as a side effect of a spec or docs change.** Edit is the consent boundary (it talks to the user and relays approval); plan is the write boundary (it holds the authority). `MUXCODE_ATLASSIAN_AUTHORITY_ROLES` overrides the role list; setting it to the empty string denies every role — the right default for a strictly human-owned tracker. `TestAtlassianAuthorityDefault` pins the default so it cannot move silently.

`CheckAtlassianAuthority` (`bus/atlassian_authority.go`) is the single decision point, enforced on three surfaces:

| Surface | Enforcement | Covers |
|---------|-------------|--------|
| CLI | `cmd/atlassian.go` — checked **before** credentials load, so an unauthorized call fails on the rule, not on a missing token | Every provider, including OpenCode/Codex agents that never run hooks |
| PreToolUse (bash) | `CheckAtlassianCommandGuard` — token-scans for `muxcode atlassian <service> <action>` | Claude Code agents, stopped at the tool layer with an actionable reason |
| PreToolUse (MCP) | `CheckAtlassianMCPGuard` — gates on tool name, since MCP calls carry no bash command | `mcp__*atlassian*` mutating tools |

Design notes:

- **Reads stay open to every role.** Agents need ticket context to write good specs; the harm is writes landing in front of a team, not an agent knowing what a ticket says.
- **Allowlist, not denylist.** `atlassianReadOnlyActions` enumerates the *read* side, so a newly added mutating subcommand lands closed. Actions are matched exactly — `comments` reads but `comment` writes; `transitions` lists but `transition` executes.
- **The empty role is allowed** — the user running the CLI from their own shell has no `AGENT_ROLE`, while every launched agent always does (`bus/launch.go`, `harness/bus.go`, `bus/spawn.go`).
- **The deny message never names the env var** that lifts the block, since an agent handed that string could self-authorize by prefixing it to the refused command. The opt-in is documented for the user in [Configuration](configuration.md#environment-variables).
- **Tool profiles are a second, coarser surface** on non-hook providers — OpenCode emits `DenyTools` as deny permission rules, since those agents never run the PreToolUse guard. The `bus` include group grants `Bash(muxcode *)`, which matches every atlassian subcommand, so narrowing an allowlist accomplishes nothing without an explicit deny. Note: the `plan` profile still carries the read-only narrowing and mutation denies from the era when authority sat with edit — inert on Claude Code (the guard consults `CheckAtlassianAuthority`, which authorizes plan), but it would block the authorized role after a `muxcode reload plan --cli opencode` until the profile is aligned with the authority move.

When a spec change implies a Jira change, the plan agent still reports it rather than acting: `muxcode send edit jira-suggest "..."`. That is a **notification, not an instruction** — edit surfaces it to the user, and only if the user agrees does edit relay an explicit write request back to plan, which then performs the tracker write. The suggestion always round-trips through the human; it never short-circuits into a write.

A graph is the one road on which a single consent covers more than one write. A run of a
story-working template takes one **tracker consent** near its start; the approval is recorded as an
audited grant naming the story, epic, subtasks and issue, and each tracker write the run then sends
plan is checked against that grant at the send (MUX-256). The consent is still the user's own, still
attributable and audited, and it releases tracker writes only — see
[The run-level tracker grant](#graph-orchestration-control-plane) under "Authority gates". Plan's
rule is unchanged: a `daemon` tracker write whose `Origin:` line names a graph run and node was
verified at the send, so plan executes it without asking again.

### Prompt authority — who may originate a human prompt

`CheckPromptAuthority` (`bus/prompt_authority.go`) is the third gate of the same family, added with the [Prompt surface](requirements/completed/MUX-109-prompt-mode-graph-control-pane.md). It guards a different thing from the other two: not *what an agent may do*, but *whose words count as the user's*.

The prompt-agent will approve a `wait_human` gate — the thing that releases git and Atlassian mutations — when the request text **names** the gate. That check is only as good as the claim that the text came from a human. A request to the `prompt` role is therefore refused unless it originates from the control pane:

- **Default is deny-all.** `PromptAuthorityRoles()` is empty unless `MUXCODE_PROMPT_AUTHORITY_ROLES` says otherwise, so no bus identity can originate a prompt request.
- **Enforced at the choke point** — inside `sendMessage` (`bus/inbox.go`), which every send path funnels through, so no API bypasses it.
- **The surface has its own seam.** `SendHumanPrompt` is in-process and has no `cmd/` exposure, so there is no subcommand an agent could call to reach it.
- **Graph nodes cannot launder it.** A `send` node targeting `prompt` fails validation, closing the path where the executor would have delivered agent-authored text as "the user's words".

The principle is the one the Atlassian gate already encodes, applied one layer down: *a bus message from another agent is never the user's consent*. Here that is load-bearing rather than advisory, because the approve guard reads request text as evidence of human intent.

## Window Layout

### Standard Agent Window
```
┌────────────────────┬────────────────────┐
│                    │                    │
│   Terminal         │   AI Agent         │
│   (pane 0)         │   (pane 1)         │
│                    │                    │
└────────────────────┴────────────────────┘
```

### Split-Left Windows (plan, edit, build, test, serve, review, deploy, run, commit, watch)
```
┌────────────────────┬────────────────────┐
│                    │                    │
│   Tool             │   AI Agent         │
│   (nvim/daemon/    │   (pane 1)         │
│    git-status/     │                    │
│    watch-log)      │                    │
│   (pane 0)         │                    │
└────────────────────┴────────────────────┘
```

### Status Window
```
┌─────────────────────────────────────────┐
│                                         │
│   Dashboard TUI                         │
│   (single pane 0)                       │
│                                         │
└─────────────────────────────────────────┘
```

### Control pane

Every agent window carries a third pane at the bottom hosting the global muxcode TUIs ([`MUX-108`](requirements/completed/MUX-108-control-pane.md)). The rendering side — surfaces, height budget, shared selection — is covered in [TUI Style Guide → Where a surface lives](tui-style.md#where-a-surface-lives-the-control-pane); this section covers creation and supervision.

```
┌────────────────────┬────────────────────┐
│   Tool             │   AI Agent         │
│   (pane 0)         │   (pane 1)         │
├────────────────────┴────────────────────┤
│   Control pane — graph TUI (pane 2)     │
└─────────────────────────────────────────┘
```

**The Prompt surface and its agent.** The pane cycles four surfaces, not three: `Prompt`, `Launch Graph`, `Graph Runs`, `Pending Gates` ([`MUX-109`](requirements/completed/MUX-109-prompt-mode-graph-control-pane.md)). Prompt takes typed text and either **interprets** it as a graph operation or **injects** it into the window's active main agent, selected by an explicit toggle whose destination is always named in the input line. Inject delivers through the overlay-dismiss preamble — `TmuxDismissOverlay`: Escape → `C-e` absorber → literal payload → separate Enter — so a pending `ESC` never fuses with the payload's first character into a Meta chord, the defect that dropped the first character of every injected prompt ([`MUX-163`](requirements/completed/MUX-163-prompt-inject-escape-eats-first-char.md)).

Behind the interpret path is a **headless** agent — the `prompt` role, with no window and no pane of its own. The daemon owns its lifecycle (`checkPromptAgent`), which is why none of the pane-based supervision sees it. Two consequences follow from having no pane:

- **Results arrive through a transcript, not a pane.** The surface writes a bus request and returns immediately; replies are read from the session-global prompt history on `refresh()`. The renderer never blocks on inference, and because the transcript is session-scoped the same exchange appears on every window's pane.
- **Its backend is selectable, and the default is remote.** `MUXCODE_PROMPT_BACKEND` chooses local Ollama or the OpenCode Zen gateway (default). The daemon only launches a local harness process when the backend is `ollama` — see [Configuration → Prompt-agent backend](configuration.md#prompt-agent-backend).

The agent's tool profile grants **no write tool at all**: graph definitions are created only through `muxcode graph create`, whose path validates before writing. That is deliberate — it makes validate-before-write unbypassable by the model rather than merely expected of it, which matters because the model behind this surface is small and has been observed reporting success for commands that were refused. The known cost of that choice is that the agent cannot undo its own work either: the graph surface has `create` but no delete or rename, so a template written in error can only be removed by hand ([`MUX-113`](requirements/backlog/MUX-113-graph-template-delete-rename.md)).

**Creation order is the delivery contract.** `AgentPane()` returns a hardcoded `"1"` and `PaneTarget()` composes `session:window.1`, so everything that reaches an agent — `Notify`, `ClearAgent`, `deliver`, wake-up injection, the mode cycler — resolves through pane 1. The control pane is therefore created **last**, after panes 0 and 1 exist, on every window. A pane created earlier, or a layout operation that renumbers panes, silently repoints every agent message at the wrong pane — and the symptom is not a crash but messages typing into an nvim buffer. (`select-layout` preserves pane indices; `rotate-window` does not, which is why no rotate binding exists.)

**One pane per window, converged not assumed.** `EnsureControlPane()` is the single entry point for both the launcher and the daemon, and it converges a window to exactly one control pane rather than trusting a count:

| Situation | Action |
|-----------|--------|
| No control pane | Create one |
| Exactly one, no recycle | No-op |
| Exactly one, recycle requested | Kill it and recreate on the fresh binary |
| More than one | Kill every control pane above the lowest index |
| A foreign pane 2 (the user's own split), no control pane | Create nothing, touch nothing |

Panes are identified by their tmux **start command** (`pane_start_command` prefixed `muxcode graph ui`) at index 2 or higher — never by assuming index 2 is ours, which cannot see a duplicate that landed at index 3. Because every surface variant shares that command prefix, identification is retroactive: panes split by an older binary are recognised too.

Titling reads back the **new pane's id** (`split-window -P -F '#{pane_id}'`) rather than addressing `.2` by assumption. A racing second creator once titled somebody else's pane and left its own on the hostname default (2026-08-26).

**Supervision timing.** `checkControlPanes()` (`daemon/control_pane.go`) sweeps every non-excluded window on an interval — `MUXCODE_CONTROL_PANE_CHECK_SECS`, default 60s — respawning what is missing and deduping what is doubled. The first sweep is deliberately skipped: `lastPaneSupervise` is seeded to the daemon's start time, so supervision begins a full interval in. The launcher owns launch-time creation, and a sweep landing mid-launch sees half-built windows as pane-less and creates a second pane on each — the 2026-08-26 duplicate-pane incident.

**Recycle is gated on a ready marker.** When a binary install restarts the daemon under a live session, the panes still run the old binary and must be recycled; but a daemon that started *during* a launch must not recycle panes the launcher just built. The launcher stamps `control-panes-ready` in the bus dir once windows and panes are complete, and `ControlPanesPredate()` compares it against the daemon's start time. The recycle decision is made **once per daemon start** and fires only for panes that predate it. A missing or unreadable marker reads as *predating* — recycling a fresh pane costs a flicker, while skipping a stale one leaves an old binary running.

**Height is re-clamped after resize.** Window refits rescale panes proportionally, so a fixed-height strip drifts with every geometry change — a pane split at 14 rows of an 80×24 detached window reopens at over half an attached screen. `ClampControlPane()` re-applies the configured height after each refit pass; a pane that is not ours is never resized.

### OpenCode TUI Agent Flow

```
1. Provider resolved via MUXCODE_{ROLE}_CLI or MUXCODE_AGENT_CLI
2. OpenCodeProvider.BuildExecArgs returns bare "opencode" binary (no args)
3. TUI renders in the tmux pane (box-drawing frame detected by ClassifyPane)
4. No hooks — system prompt instructs agent to send bus messages manually
5. Wake-up: Notify() injects message payload via send-keys into TUI input
6. Context compaction managed by OpenCode TUI (auto-compact at 95%)
7. Tool permissions pre-configured in .opencode/agents/<role>.md frontmatter
```

### Codex CLI Agent Flow

```
1. Provider resolved via MUXCODE_{ROLE}_CLI="codex"
2. PrepareCodexHooks picks the road: not opted out (MUXCODE_{ROLE}_CODEX_HOOKS, then MUXCODE_CODEX_HOOKS;
   default on) and eligible (codex >= 0.153, [features] hooks not off) → .codex/hooks.json written + sha256 marker,
   lifecycle codex-hooks-enabled; otherwise the scrape road, lifecycle codex-hooks-unavailable
3. CodexProvider.BuildExecArgs returns "codex -a never --no-alt-screen", plus
   --dangerously-bypass-hook-trust only while hooks.json still hashes to the marker
   (mismatch → launch refused, codex-hooks-tampered)
4. Agent runs in tmux pane without alternate screen (pane capture works)
5. Shared agent config generated at .codex/AGENTS.md with bus instructions
   (chain text and reply reminders omitted on the hook road)
6. Scrape road: no hooks — the prompt instructs manual bus messages; Notify() injects the
   message payload via send-keys (self-messages filtered); idle is a ">"/"Summarize" pane
   heuristic; task completion is heuristic analysis of pane content
7. Hook road: PostToolUse Bash → hook bash (history row + chain), PreToolUse → hook guard,
   Stop → hook stop, UserPromptSubmit → hook prompt-submit; wake-up types only
   "You have new messages"; nothing is scraped (PaneIsEvidence false)
```

**Two roads (MUX-159).** Codex CLI ships lifecycle hooks of the same shape as Claude's, and since
[MUX-159](requirements/completed/MUX-159-codex-hooks-provider.md) a codex agent runs one of two roads,
chosen per launch by `PrepareCodexHooks` (`bus/codex_hooks.go`). The **hook road** answers the split
capabilities as *hooks yes, self-poll no, pane-is-evidence no* (`SupportsHooks`/`SelfPollsInbox`/
`PaneIsEvidence` on `Provider`; the table in [Hooks](hooks.md#codex-hooks) maps every former
`SupportsHooks()` site to the question it now asks). Chains and console history come from
`PostToolUse` — with the real exit code read from the rollout transcript, because Codex's `Bash`
payload carries only stdout — so a graph node dispatched to a codex build routes on an
authoritative row instead of an unverified hold. Delivery happens at three moments and never
through payload injection: `hook stop` hands a pending request over as the next prompt
(`decision: block` + `reason`) with a true `acked` receipt written first; an idle agent is woken
with the fixed sentence alone; and `hook prompt-submit` expands that sentence into
`additionalContext` at submit time. The daemon's scrape checks (`checkNonHookTasks`,
`checkNonHookEdits`, `checkStuckProviders`) skip the road entirely, so the heuristic below and its
known misses do not apply to it. `--dangerously-bypass-hook-trust` is passed only while
`.codex/hooks.json` hashes to what muxcode wrote; a tampered file refuses the launch
(`refuseTamperedCodexHooks`, lifecycle `codex-hooks-tampered`), and a `hooks.json` muxcode did not
write leaves the role on the scrape road. **On by default** since 2026-09-09 00:10, once the live integration section went green (7/7 on a
real codex); `MUXCODE_CODEX_HOOKS=0` or the per-role variable opts out, and an ineligible codex falls
back — the **scrape road** itself is unchanged.

**Sandbox policy.** Codex runs commands under a *selectable* sandbox: `-s/--sandbox` takes
`read-only`, `workspace-write` or `danger-full-access`, `--add-dir <DIR>` grants extra writable roots
beside the workspace, and network access is controlled separately and restricted by default.
**Every Codex role launches with no sandbox (`-s danger-full-access`) by default** — the user's
decision of 2026-11-02 ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)):
Codex's Seatbelt policy is compiled into the Codex binary, and it denies `system-info
vfs.disk-space`, so `AVAssetWriter.startWriting()` failed in every directory and tibo's suite
crashed on the Codex test agent while all 270 tests passed on the host — a denial no writable root,
network switch, env or config can lift. `codexSandboxMode` reads `MUXCODE_<ROLE>_CODEX_SANDBOX`,
then `MUXCODE_CODEX_SANDBOX`; `workspace-write` opts a role or the session back into the sandbox,
and any set value other than `danger-full-access` is read as that opt-in, so a typo never drops a
sandbox the user asked for (`TestCodexBuildExecArgs_DefaultIsFullAccess`,
`TestCodexSandboxMode_OptOutAndPrecedence`). The default emits none of the grants below — no
`--add-dir`, no `network_access`, no cache environment, no `BASH_ENV` shim — the approval policy is
unchanged (`-a never`; `-a on-request` for review and analyze, where nothing now escalates), and
research keeps `--search`. Because `codexSandboxArgs` changed, the sandbox fingerprint changed, and
the agent-defs watchdog reloads every running Codex agent onto no sandbox after the install.
**Everything that follows describes the `workspace-write` opt-in** (`codexWorkspaceWriteArgs`,
byte-identical to the pre-decision arguments). Under it `BuildExecArgs` (`bus/provider_codex.go`)
passes `-s workspace-write` plus one `--add-dir` per root for **every** role. `codexWritableRoots` starts every role with `muxcodeStateRoots` — the lifecycle
log dir (`LifecycleLogDir`, `~/.config/muxcode/logs`) and global memory dir (`GlobalMemoryDir`,
`~/.config/muxcode/memory`) that an agent's own `muxcode` calls write. Before 2026-10-13 only build
could write them, so every other Codex role's lifecycle rows were dropped silently and
`memory write --global` failed; per-role memory lives in the repo's `.muxcode/memory` and needs no
grant (`TestCodexBuildExecArgs_EveryRoleGetsMuxcodeState`; a non-absolute path — no resolvable home —
is dropped rather than granted relative to the repo, `TestCodexMuxcodeStateRoots_DropsRelativePaths`).
Build adds the Makefile's install roots (`PREFIX`/`BINDIR`/`CONFIGDIR`, by default `~/.local/bin` and
`~/.config/muxcode`, plus `~/.claude/commands`) and the Go toolchain caches; test adds the **Go caches
alone** (`GOCACHE`, `GOMODCACHE`) and none of the install roots, because a test-only stdlib import no
build had cached could not compile into a read-only cache — on 2026-10-06 `go vet` failed "package
archive/tar is not in std" (user decision; `TestCodexBuildExecArgs_TestGetsGoCachesOnly`; whether
`run` should get the same grant is left open under MUX-160 Decision 1). Every root is resolved to a
physical path because Codex refuses a writable root containing a symlink component. Review and
analyze keep `-a on-request`; the explicit `workspace-write` changes nothing for them, since it was
already the default policy: writes inside the workspace succeed, writes outside are refused with
`Operation not permitted` — which is why `./build.sh` used to die at `make install` on a Codex build
agent. Build and test also get their package-manager caches pointed into `/tmp/muxcode-cache-<uid>/`
(`codexPackageCacheEnv`, via `-c shell_environment_policy.set.*`: `npm_config_cache`, `PIP_CACHE_DIR`,
`UV_CACHE_DIR`, `POETRY_CACHE_DIR`, `YARN_CACHE_FOLDER`; `TestCodexBuildExecArgs_PackageCachesInTmp`).
The default caches sit under the home directory, where the sandbox refuses them, so pip ran uncached
and npm/npx failed outright whenever they had to download; the user chose relocating into `/tmp`,
which the sandbox already allows, over granting the shared home caches (2026-10-13). The directory is
shared across sessions for hit rate and cleared by macOS at reboot; the disk-pressure sweep does not
clear it (MUX-160's family). The pnpm store is deliberately **not** relocated — a store path that
differs from the one `node_modules` was linked from makes `pnpm install` refuse with
`ERR_PNPM_UNEXPECTED_STORE` — so a pnpm install that needs new packages can still fail on a Codex
agent. **research** alone gets `--search`, Codex's model-side live web search (`codexNeedsWebSearch`;
`TestCodexBuildExecArgs_ResearchGetsWebSearch`): web research is its job, no Codex session on record
had the tool, and because it runs as a model tool it grants the role's shell no network. Two
consequences follow. A role whose work ends in a write outside the repo needs that root named, not a
different provider — except where Codex refuses the write outright (the list below). And network
stays off for every role **except `watch`, `build` and `test`**: `codexNeedsNetwork`
(`bus/provider_codex.go`) adds `-c sandbox_workspace_write.network_access=true` for the three roles
whose work needs it — and like the writable roots, a role is listed only once its failure has been
observed. `watch`'s work *is* network traffic (`gh pr checks` and log tails): a `110-pr-merge` run
failed at `ci-watch` on 2026-10-07 with "error connecting to api.github.com"
(`TestCodexBuildExecArgs_WatchGetsNetworkOnly`; merged in PR 154 as `a1ee602`). `build` and `test`
fetch their dependencies: on 2026-10-13 `./build.sh` failed in two projects (is-advising-gateway,
is-lms-gateway) because pip could not resolve `pypi.org` and npx could not resolve
`registry.npmjs.org` — `[Errno 8] nodename nor servname provided`, which reads as a network blip
rather than the sandbox (build granted in PR 167) — and the same day is-advising-gateway's `./test.sh`
failed identically, stopping a `50-spec-to-pr` run at its test node
(`TestCodexBuildExecArgs_BuildAndTestGetNetwork`; `TestCodexBuildExecArgs_OtherRolesUnwidened` is the
negative control). `network_access` is one switch, not a per-host allowlist: a role either reaches
everything or nothing. No other role gets it. Whether the grant also lets a `test` agent bind the
loopback listener `httptest.NewServer` needs is unverified and deliberately moot: this repo's suite is
socket-free by rule (`newPipeServer`, never `httptest.NewServer`), the option
[MUX-153](requirements/completed/MUX-153-codex-test-agent-cannot-run-the-suite.md) chose so that no
sandbox policy decides whether the suite runs. **Still refused to every role, deliberately** (sandbox
probe 2026-10-13, codex-cli 0.162.1): `.git` writes — Codex protects `.git` even inside the workspace,
so commit cannot run on Codex; the tmux socket — an agent that could reach it could type into any
pane; `ps` ([MUX-161](requirements/completed/MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md)
fixes daemon discovery without it); the ssh-agent and Docker sockets; and the `~/.aws` caches. So
commit, deploy, run and serve stay on Claude. `TestCodexBuildExecArgs_OtherRolesUnwidened` is the
negative control for the whole grant table: review, analyze, run and commit get the state roots and
nothing else — no network, no cache environment, no `--search`. **A running agent keeps the sandbox
it launched with**, so an install that widens it reaches no live agent by itself: each launch stamps
`launchsandbox-<role>.hash` (`LaunchSandboxFingerprint`), and the daemon's agent-defs watchdog
compares it with what the installed binary reports (`muxcode agent sandbox-fingerprint`) and reloads
the agent when safe ([Daemon watchdogs](#daemon-watchdogs)) — on 2026-10-16 is-admissions-gateway's
build agent still had no network three days after PR #167 granted it. An earlier
version of this guidance claimed Codex "sandboxes all filesystem writes" and was fit only for
read-only roles; that conflated one policy with the CLI and was corrected 2026-09-08.

**Task-completion heuristic (scrape road), and its known miss.** Step 6 reads braille spinners, `▸` and
"thinking" as *still running* and a `›` prompt in the last three lines as *done*, taking the last
content line as the summary. Codex's current TUI renders progress as `• Working (13s • esc to
interrupt)` with the composer still visible, so that progress line is reported as a completed task's
answer — closing tracked tasks and firing chain links on nothing
([MUX-154](requirements/completed/MUX-154-codex-status-line-closes-tracked-tasks.md)). A second shape
did the same on 2026-09-08 20:31: the horizontal rule codex draws between turns was the "last content
line" above the composer, and 158 dashes closed two graph nodes before either agent had a result.
**Fixed in `bae22dc` (22:02)**: one shared signature in `history_provenance.go` (`LooksLikeWorkingLine`,
`isRuleLine`) makes the progress line read as *active* and the rule as chrome on every road;
`lastComposedLine` skips chrome and reports *not complete* when nothing composed sits above the
composer (the `"Task completed"` fallback is gone); and both consumers refuse a synthesized
non-result — `checkNonHookTasks` logs `task-nonresult-ignored` and leaves the task in flight,
`sendResponseIsNonResult` keeps the graph node `running`. Still a heuristic: two further shapes
(`└ go test ./...`, a bare `…`) are recorded in the spec as open signatures.

### Antigravity and Gemini CLI agent flow

Two opt-in providers (MUX-017), never a role default. Tables of hook events, tool names and prompt files: [Agents](agents.md#antigravity-cli-and-gemini-cli). Settings and install: [Configuration](configuration.md#antigravity-cli-and-gemini-cli).

```
1. Provider resolved via MUXCODE_{ROLE}_CLI="agy" or "gemini" (or MUXCODE_AGENT_CLI)
2. WriteAgentConfig writes the role's prompt file and the hook file; a file muxcode did not
   generate is never overwritten (ErrAgentConfigRefused), and a hook file with no guard refuses the launch
3. Launch:
   agy     agy --dangerously-skip-permissions --agent muxcode-<role> --settings <trust settings>
   gemini  gemini --approval-mode yolo -m <model> --skip-trust
           with GEMINI_SYSTEM_MD=<absolute .gemini/system-<role>.md> and GEMINI_CLI_TRUST_WORKSPACE
4. Every tool call passes muxcode hook guard; build/test results write history rows and fire chains
5. Idle, startup and wake-up read the pane through one shared vocabulary (hookTUIScreens)
```

**Guard answers.** The guard's decision is the same for every provider; only its wire form differs:

| CLI | Allow | Refuse |
|-----|-------|--------|
| `agy` | `{"decision":"allow"}` on stdout, exit 0 | Deny JSON with the reason on stdout, exit 0 |
| `gemini` | Exit 0 | Exit 2, the reason on stderr |

**Idle, startup and wake-up.** Both CLIs draw a bare `>` as their composer. `IsIdle` is that prompt line; `IsAlive` follows the pane's foreground process and is false on a bare shell. A sign-in or trust screen is a startup state: it is reported to edit once per role per 30 minutes (`agent-startup-blocked`), naming `agy login` or `GEMINI_API_KEY`, and never typed into, even on a forced wake. The injection guard refuses a shell prompt as before; a last line of exactly `>` passes only for a role whose provider declares that prompt and whose foreground process is readable and not a shell (`agentOwnsPromptLine`).

**`agy`'s pending-call flow.** `agy`'s `PostToolUse` payload carries no exit code, so a result cannot be written when the call ends:

```
PostToolUse (run_command)   → the call is recorded as pending, with its transcript path and step index
next PreInvocation or Stop  → muxcode hook agy-resolve reads exit_code from that transcript step,
                              writes the history row and fires the chain
still unresolved at Stop    → no row is written
```

**History-row witness** (an extension of MUX-185, see [Hooks](hooks.md#hook-bash-bash-hook)):

| CLI | Row carries | Accepted when |
|-----|-------------|---------------|
| `agy` | `transcript_path` and `step_idx`, no `tool_use_id` | The path resolves under `~/.gemini/antigravity-cli/brain`; the step at that index is a `GENERIC` result with `status` `DONE` and an `exit_code`; the `PLANNER_RESPONSE` that issued it holds a `run_command` call with the same `CommandLine`; exit code and outcome agree |
| `gemini` | No witness | Never corroborated — evidence of last resort, as for any provider without a transcript witness |

One function, `readAgyStep`, reads the transcript for both the pending-call resolution and the witness. A result step is tied to its call by position: the k-th `GENERIC` step after a `PLANNER_RESPONSE` answers its k-th tool call.

**Measured and not measured** (2026-12-18, [MUX-017](requirements/completed/MUX-017-gemini-cli-provider.md)):

| Fact | Status |
|------|--------|
| `agy` hook payload shapes, its transcript format, `stepIdx` equal to the result step's index, `exit_code` present only in the transcript, and the `PostToolUse` then `PreInvocation` timing | Measured live against `agy` 1.6.x |
| `agy`'s idle prompt, footer, sign-in and trust screens; a transcript with several tool calls in one response | Not measured — built from documentation and tested against constructed panes and transcripts |
| Every `gemini` value: hook stdin shape, exit code 2 blocking a call, the idle prompt, `/compress`, the model ids, `--skip-trust` | Not measured — built from the Gemini CLI documentation and tested against a stub; no `GEMINI_API_KEY` was available |

The spec's post-merge checks close these: one live `agy` agent end to end, the real guard refusing a prohibited command, a witnessed history row in an interactive session, the `agy` TUI against a captured pane, several `agy` roles in one checkout, and for `gemini` a live agent, its hook shape and exit code, idle prompt, compaction command, model names and transcript format.

### Local LLM Agent Flow

```
1. Provider resolved via MUXCODE_{ROLE}_CLI="local"
2. LocalProvider.BuildExecArgs returns muxcode-llm-harness (or muxcode agent fallback)
3. RunAgentLaunch() checks Ollama health (GET /api/tags)
3a. Ollama reachable: exec harness binary
3b. Ollama unreachable: fall through to Claude Code
4. Agent loop: poll inbox → build conversation → call Ollama API → execute tools → send response
5. Tool execution enforces allowedTools from tool profile
6. Bash commands logged directly to {role}-history.jsonl (replaces PostToolUse hooks)
7. Conversation state reset between inbox checks (prevents unbounded context)
```

### Event Subscription Fan-out

```
1. Build/test/deploy/run/watch command completes
2. hook bash detects exit code
3. Hook sends: muxcode chain <event> <outcome>
4. Chain evaluates action conditions (first-match-wins on action arrays)
5. Chain fires matching primary action (e.g. build success → test)
6. Chain fires subscriptions: read subscriptions.jsonl, match event+outcome+conditions
7. Matching subscribers receive messages via SendNoCC() (no auto-CC to edit)
```

Subscriptions support the same condition types as chain actions — evaluated via `EvaluateConditions()` with `ChainContext`.

## Agent mode (F2 cycling)

The F2 window hosts multiple agents that share the window via mode cycling. Only one agent is visible at a time — cycling swaps pane pairs between the visible window and hidden tmux holding windows. All processes persist across cycles.

### Registered agents

| Index | Mode | Left pane | Right pane | Role |
|-------|------|-----------|------------|------|
| 0 | Edit (default) | Neovim | Edit agent | `edit` |
| 1 | Agent | Console log | Autonomous agent | `agent` |

The cycle is extensible — future modes register at a new index and F2 cycles through all of them.

### Cycle mechanism

```
F2 pressed → is current window F2?
  YES → muxcode mode cycle (advance to next agent)
  NO  → select-window -t:2 (switch to F2, show active agent)
```

`muxcode mode cycle` reads `mode-cycle-edit.json`, computes the next index, and uses `swap-window` to exchange the visible window with the target agent's holding window. State file tracks current index and registered agents.

### Daemon heartbeat

The daemon fires a `heartbeat` action to the `agent` inbox at `MUXCODE_AGENT_HEARTBEAT` interval (default 1800s / 30 min). The heartbeat triggers the agent to:
1. Check for higher-priority Jira stories assigned since last check
2. Check PR status on all open PRs
3. Check for stale delegations (waiting too long without response)
4. Report status to the console log

State file: `agent-last-heartbeat` in the bus directory. Set `MUXCODE_AGENT_HEARTBEAT=0` to disable.

Core code: `bus/mode.go`, `cmd/mode.go`, `daemon/daemon.go` (`checkHeartbeat()`).

## Agent mode (F1 cycling)

The F1 window hosts two agents that share the window via mode cycling — the same mechanism as F2. Pressing F1 when already on the plan window toggles between plan and research modes.

### Registered agents

| Index | Mode | Left pane | Right pane | Role | Provider |
|-------|------|-----------|------------|------|----------|
| 0 | Plan (default) | Neovim | Plan agent | `plan` | Claude Code |
| 1 | Research | Findings console | Research agent | `research` | OpenCode / DeepSeek |

### Cycle mechanism

```
F1 pressed → is current window F1?
  YES → muxcode mode cycle --window plan (advance to next agent)
  NO  → select-window -t:1 (switch to F1, show active agent)
```

State file: `mode-cycle-plan.json` in the bus directory. Falls back to `DefaultPlanModeCycleState()` when the file doesn't exist.

### Keybindings

| Key | Action |
|-----|--------|
| `F1` | Cycle when on plan window, switch to plan window otherwise |
| `prefix + r` | Cycle plan-window agents regardless of current window |

### Research agent

The research agent runs on **OpenCode with DeepSeek V4 Pro** — a non-hook provider. It specializes in web searching API docs, platform references, and GitHub projects. Key properties:

- **Independent inbox**: `inbox/research.jsonl` (not hosted on edit or plan)
- **Chain exclusion**: not part of build→test→review or deploy→run→watch chains
- **F2-aware routing**: delegates implementation to the active F2 agent via `muxcode mode active --window edit`
- **Findings persistence**: writes to `research-history.jsonl` (console display) and memory (cross-session)
- **Lazy launch**: created on first F1 toggle to research mode (same as F2 auto agent)

Core code: `bus/mode.go` (`DefaultPlanModeCycleState()`), `cmd/mode.go`, `agents/code-researcher.md`.

## Left-pane consoles

Each split-left window runs `muxcode console <role>` in the left pane, displaying role-specific status and history. The console command is a single Go binary that replaced the original per-role shell poller scripts.

| Window | Command | Data source |
|--------|---------|-------------|
| build | `console build` | `build-history.jsonl` |
| test | `console test` | `test-history.jsonl` |
| serve | `console serve` | `serve-state.json` (managed servers: name, port, PID, uptime, restarts) |
| review | `console review` | `review-history.jsonl` |
| deploy | `console deploy` | `deploy-history.jsonl` |
| run | `console run` | `run-history.jsonl` |
| watch | `console watch` | `watch-history.jsonl` |
| commit | `console commit` | `commit-history.jsonl` + live git status |
| api | `console api` | `.muxcode/api/history.jsonl` |
| agent | `console agent` | `log.jsonl` (filtered: agent role) + status header from state files |
| research | `console research` | `research-history.jsonl` (question, answer, sources, timestamp) |

Consoles share a common rendering pipeline in `bus/console.go`: Dracula color scheme, 5-second poll interval (configurable via `--interval`), clear-and-redraw via ANSI escape codes. Per-role rendering is driven by a config map (`DefaultConsoleConfigs()`) with function pointers — not separate codepaths.

Build and test consoles display an `errors` field (extracted by the bash hook) for failed entries, preferring error-relevant lines over raw output. Failed builds/tests show the command, exit code, and error lines in red; previous failures show in yellow.

The commit console combines live git status (branch, staged, modified, untracked files) with commit history entries.

The analyze console (available when the analyze window is enabled via `MUXCODE_WINDOWS`) reads the shared bus log (`log.jsonl`) rather than a dedicated history file, filtering for analyst response messages. It displays findings count, recent entries with timestamp/action/target/truncated payload, and the full payload of the latest finding.

## Startup prompt handling

When launching a session, agents may show provider-specific startup prompts:
- **Claude Code**: "Yes, I trust this folder" (new workspaces) + "Bypass Permissions mode" warning
- **OpenCode**: TUI frame rendering (box-drawing characters indicate ready state)
- **Local LLM**: no startup prompts (harness starts directly)

The launcher handles all prompts automatically via `provider.ClassifyPane()` and `provider.AcceptStartup()`, dispatched through a single background loop:

1. Polls each agent pane every 2 seconds (30 attempts, ~60 seconds max)
2. Captures pane content with `tmux capture-pane -p`
3. If Claude's folder-trust dialog is detected (`PaneTrustPrompt`): `AcceptClaudeTrust` presses Down until "Yes, I trust this folder" is the highlighted line and sends Enter only then — Claude Code 2.1.353 pre-selects "No, exit", and its footer is the lowercase "enter to confirm". Marks as not-done — the bypass prompt may follow
4. If a Codex "Update available!" prompt is detected (`PaneUpdatePrompt`): `SkipCodexUpdate` moves the highlight to "2. Skip" and presses Enter only on a re-capture showing Skip highlighted — never *Update now*, which is pre-selected, installs a new Codex and exits (marks as not-done; logs `update-prompt`, or `update-skip-failed` with nothing pressed). See [Agents](agents.md#multi-cli-provider-support)
5. If "Bypass Permissions" detected: sends Down + Enter to select "Yes, I accept"
6. If `❯` idle prompt detected: agent is past all prompts — marks as accepted
6. **Edit agent startup**: when the edit agent reaches `❯`, waits 1s for the TUI to fully initialize, re-verifies `❯` is still showing, then sends a startup event (`Session started — review last saved context from memory`) via `muxcode send` with `AGENT_ROLE=edit` (the bus `Notify()` handles wake-up via `notifyIdleSendKeys()` with dedup). For non-hook providers (OpenCode, Codex CLI), startup messages are delivered via `provider.SendWakeUp()` which injects the message payload directly.
7. Watch agents do **not** get startup messages — the daemon delivers inbox items naturally, and unsolicited responses would CC noise to edit. The analyze agent is no longer in the default window list — opt in via `MUXCODE_WINDOWS`
8. Exits early once all panes are handled

Core code: `AutoAccept()` in `bus/launcher.go`

### Claude's folder-trust dialog (MUX-261)

**muxcode trusts the folder on the user's behalf.** Launching a session in a folder is the statement of trust: every Claude agent's trust dialog is answered Yes, including the permissions a `.claude/settings.json` in that folder pre-approves. This was the user's decision of 2026-12-21 (option A in [MUX-261](requirements/completed/MUX-261-claude-trust-dialog-read-as-idle-and-answered-no.md)).

| Pane | What muxcode does |
|------|-------------------|
| A recognised live trust menu | Answered Yes, as step 3 above |
| Trust-dialog text that is not a recognised live menu | Classified not ready, never idle: no `agent-ready`, no startup wake, and any typed injection into it is refused (`injection-refused`) |
| "Claude Code didn't start because this folder isn't trusted" | Its own state, not a crash and not idle — the agent exited untrusted |

An agent that exited untrusted is handled once, not restarted in a loop:

- One `claude-untrusted-exit` lifecycle row per role, and one `agent-startup-blocked` event to edit per session.
- No strike and no relaunch while the folder is untrusted: a relaunch would meet the same dialog.
- The daemon reads Claude's state file once per health sweep, and only while a role is held: `bus.LoadClaudeTrust()` returns a `ClaudeTrust` snapshot, and `ClaudeTrust.Trusts(folder)` looks up `projects[<resolved path, or an ancestor>].hasTrustDialogAccepted`. The file is `$CLAUDE_CONFIG_DIR/.claude.json` when that variable is set, else `~/.claude.json`. Each sweep reads it again, so a newly recorded trust is seen on the next one.
- Once the folder is trusted the daemon makes one relaunch in the same pane (`claude-untrusted-relaunch`), with no session restart. It is a fresh, verified start — `bus.RestartNeverStartedAgent`, logged `resume-skipped` "never started — no conversation to resume, launching fresh" — not a resume.
- That relaunch applies to every role, edit included. An agent that never started has no conversation to resume, so edit's resume-only rule, which would leave it down with `agent-resume-unavailable`, does not apply here. The rule is unchanged for every other restart of edit.

**Exit text on screen is not always an exit.** The exit sentence counts only when nothing a live or later Claude draws follows it, and a pane is held only when a shell is back in its foreground:

| Check | Rule |
|-------|------|
| What follows the text (`claudeUntrustedExitSuperseded`) | A typed `agent launch`, a fresh trust dialog, a Claude banner, or Claude's status footer — `(shift+tab to cycle)` or `? for shortcuts` — drawn after the exit text means the text is scrollback of a live agent, not the exit |
| Pane foreground (`HoldUntrustedClaudeExit`) | A pane whose readable foreground process is not a shell is never held: Claude is still running there, whatever its scrollback quotes. An unreadable foreground falls back to the screen alone |

Incident, 2026-12-21: the run agent reported a repro script's output, quoting the exit sentence, and went idle at its composer. The daemon read the live agent as exited untrusted, held it as never-started and sent it `C-c` three times. Both checks above came from that; `TestHoldUntrustedClaudeExit_ShellForegroundIsHeld` is the control that a real exit is still held.

Code: `bus/claude_untrusted.go`, and `checkAgentHealth` in `daemon/daemon.go`.

### Attach-time daemon freshness check

None of the above runs when the session already exists. `muxcode <dir>` that finds a live tmux session skips `LaunchSession()` entirely and attaches — so before attaching it checks that the session's daemon is running the installed binary, and restarts it if not.

| Road | Daemon comes from | Can it be stale? |
|------|-------------------|------------------|
| Fresh launch (`LaunchSession()`) | The binary on `PATH`, started now | No |
| Attach to a running session | Whatever binary was installed when the session was launched | **Yes** — every `make install` since widens the gap |

A session is launched once but attached many times, so attaching is the only road on which a daemon drifts behind an install, and the only one that needs the check.

1. `bus.TmuxHasSession(sessionName)` is true → print "Session already running — attaching..."
2. `refreshSessionDaemon()` calls `bus.EnsureSessionDaemonCurrent(session)`, which runs `UpgradeDaemons` with `UpgradeOptions{Session: session}` — the same version-aware rollout as `muxcode upgrade-daemons --session <name>` (`daemon.version` vs this binary via `Info.SameBuild`)
3. Daemon already current (the common case) → silent. Daemon or monitor restarted → one line, `Daemon refreshed: daemon <old> → installed <new>` (`UpgradePlan.VersionDelta()`)
4. `bus.AttachToSession()` runs regardless of the outcome

| Property | Behaviour |
|----------|-----------|
| Scope | **Always this session alone.** An unscoped rollout cycles the daemon of every session on the machine, including ones nobody asked to touch |
| Failure | Reported as `Warning: daemon version check: <err>` on stderr, never fatal — `ps` is denied under some sandboxes, and a version check must not stand between the user and their session |
| Opt-out | `MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1` — see [Configuration](configuration.md#session-settings) |
| Other road | `build.sh` runs an unscoped `muxcode upgrade-daemons` after `make install`. Under the Codex sandbox opt-out that call cannot exec `ps` (MUX-161), so the attach check — run in the user's own terminal — was the only road that worked there |
| Discovery | `ps` when it runs; otherwise the kernel-reported holders of each session's `lock/daemon.owner` and `lock/monitor.owner` record locks (`bus.LockHolderPid`), with an info row `daemon-discovery-ps-failed`. The `flock` on `lock/daemon.lock` stays the single-instance guard every version takes (`bus.AcquireInstanceLock`). A daemon started before this change holds no owner lock and is found by `ps` alone |
| Restart without `ps` | Nothing is killed and tmux is not consulted: the rollout writes `lock/daemon.restart` and `lock/monitor.restart` (`bus/restart_request.go`), and the daemon (each poll) and monitor (each second) re-exec **their own executable in place**, keeping their pid — `daemon-reexec`, `monitor-reexec`. A request carries no path, only a note: the consumer takes the path it was started from (`os.Executable`, `TakeRestartTarget`), which `make install` overwrites, so a sandboxed writer to the bus directory cannot choose code for the unsandboxed daemon. A daemon started from a path the install did not reach re-execs its old build and fails the proof below. A daemon relaunched from inside a Codex sandbox dies with it, which on 2026-11-14 left a session with no daemon; a re-exec stays where the process already was. With `ps`, kill-and-relaunch is unchanged, its children's output kept in `upgrade-relaunch.log` |
| Proof of a rollout | Either road must show, within 20 s (`rolloutVerifyTimeout`), that the owner lock's holder is the expected pid and that a stamp of the installed build was written since the rollout began (`daemon.version`, `monitor.version`). Otherwise `daemon-upgrade-failed`, exit 1, the unhonoured request withdrawn and the old processes left running |
| A rollout that misses the live session | A live daemon in the rollout's own session (`--session`, else `BUS_SESSION`) left on an older build, or a failed relaunch, writes `daemon-upgrade-failed` (warn) with the reason and exits 1 (`unrolledReason`, `failRollout`). `muxcode session status` ends with `Daemon: … (current)`, `Daemon: STALE — …` or `Daemon: not running` (`DaemonBuildStatus`) |

Core code: `refreshSessionDaemon()` in `cmd/launcher.go`, `EnsureSessionDaemonCurrent()` and `AutoUpgradeDaemonsDisabled()` in `bus/upgrade.go`

### Self-upgrade flow

`muxcode upgrade` and the **Check for Updates** modal ([MUX-202](requirements/completed/MUX-202-self-upgrade-from-the-quick-menu.md)) bring a machine onto the latest GitHub release without a checkout, and end by running the daemon-upgrade contract above on the binary they just installed.

```
Check → Download → Build → Install → Verify → Restart daemons → Reload tmux config
```

The run stops at the first failure; an unforced up-to-date run stops after `Check` and touches no file. The pipeline lives in `bus/selfupgrade.go` as a list of steps driven by `RunSelfUpgrade` with a per-step progress callback — the `ReloadBatch` shape — so the CLI prints one line per step and the modal renders one row per step from the same results.

| Step | What it does, and why that way |
|------|--------------------------------|
| `Check` | Installed `BuildInfo()` against the latest release (`bus/release_client.go`, stdlib HTTP, 10 s). `CompareSemver` makes a `git describe` build past the tag read **ahead**, so a hot fix never downgrades a tree ahead of the release. Probes `go`, `make`, `tar` so a machine without a toolchain fails here and downloads nothing |
| `Download` | The release's **source tarball** into `<cache>/<tag>/` — not a `git pull` (nothing records where a checkout lives, and the user's may be dirty) and not the prebuilt binary (`make install` is what also installs agents, skills, configs and `tmux.conf`). Streamed through `.partial`, hashed as written, recorded in `download.json` only after extraction, so an interrupted run refetches |
| `Build`, `Install` | **Two** `make` calls with one `VERSION` and `DATE`: a tree that does not compile never reaches `install -m 755`, and install's rebuild of the phony `build` target is a Go cache hit. `GIT_CEILING_DIRECTORIES` and `-buildvcs=false` stop an enclosing git repository — a `$HOME` under git — from stamping or breaking the build |
| `Verify` | Runs `<BINDIR>/muxcode version --json` and requires the tag, **and** requires `muxcode` on `PATH` to be that same file — a `PATH` entry ahead of `BINDIR` would keep every later call, tmux bindings and daemon relaunches included, on the old build. `BINDIR` absent from `PATH` is only a note |
| `Restart daemons` | Execs the **new** binary's `upgrade-daemons`, never `bus.UpgradeDaemons` in-process: the running process is the old build, whose `BuildInfo()` would read every daemon as current and skip them all. `BINDIR` goes first on that child's `PATH`, because `upgrade-daemons` relaunches each daemon as bare `muxcode` via `LookPath` — with `BINDIR` off `PATH` it would kill the daemons and relaunch the old build, or nothing |
| `Reload tmux config` | `tmux source-file` on the reinstalled `tmux.conf`; no server or no tmux is a skip with a note |

**One lock, at the boundary.** A per-user `flock` (`~/.config/muxcode/upgrade.lock`), independent of the cache and install overrides, is taken before the first mutating step and held to the end, so an overlapping run fails at `Download` having touched nothing — and two runs with different cache roots but one `BINDIR` cannot install over each other and invalidate the other's `Verify`.

**The modal's run is detached and bound to the confirm.** `muxcode upgrade-ui` re-reads the release and the daemon list on `⏎`/`f` and starts nothing if either changed; it then starts `muxcode upgrade --events <file> --expect-tag <tag> --expect-session <s>…` as its own process (`bus/selfupgrade_run.go`) and follows the events file, so closing the modal never stops the upgrade. The bound run (`UpgradeConfirmation`) refuses at `Check` any release but the confirmed one and restarts exactly the confirmed sessions — a daemon started after the confirm is named, not restarted. The user is never shown one target and handed another.

**Negative controls held by tests**: an up-to-date run touches nothing; a failed `Build` leaves the installed binary byte-identical and never runs `install`; a failed `Verify` never restarts a daemon; a confirmed run refuses a release other than the confirmed one. Lifecycle rows per step (`upgrade-check` … `upgrade-tmux`, then `upgrade-done`/`upgrade-failed`) carry `installed=` and `target=`; the knobs, cache layout and limits are in [Configuration → Self-upgrade](configuration.md#self-upgrade).

## Session re-init

When a MuxCode session restarts with the same name, `Init()` in `bus/setup.go` detects the existing bus directory and purges stale data to prevent false daemon alerts (loop-detected, compact-recommended) from the previous session.

- **Detection**: `os.Stat(busDir)` — if the directory exists, `reInit` flag is set
- **Truncated files** (path preserved for writers): inboxes, `log.jsonl`, `cron.jsonl`, `proc.jsonl`, `spawn.jsonl`, `subscriptions.jsonl`, `{role}-history.jsonl`, `cron-history.jsonl`
- **Removed files** (recreated on demand): session meta (`session/*.json`), lock files (`lock/*.lock`, `lock/*.stopped`), proc logs (`proc/*.log`), orphaned spawn inboxes (`inbox/spawn-*.jsonl`), trigger file, delivery status files (`delivery/*.status`)
- **Preserved**: memory files (`.muxcode/memory/`, `~/.config/muxcode/memory/`) — persistent learnings survive re-init
- **Kept in the bus directory**: the graph run store (`graphs/`) and the `active-spec` pointer. Re-init has never touched `graphs/` — a run resumes on the daemon's first tick — and since [MUX-168](requirements/completed/MUX-168-reinit-purges-active-spec-graph-run-survives.md) it leaves the pointer beside it, writing one lifecycle row from source `init`: `spec-kept <path> live-runs=N` (N = graph runs still in flight) or `spec-none` when no pointer is set (`logActiveSpecKept`). Before that, re-init removed the pointer while the runs survived, so a resumed `spec-to-pr` run had no spec and its `loop-check` read that as "no phases remaining" (2026-09-09, 2026-09-10, 2026-11-13). Re-init preserves a pointer and never invents one: a pointer cleared before the restart stays cleared. The MUX-007 gate markers (the reviewed transition and verify movement) are still purged — a re-init resets the chain, not the spec
- **Daemon grace period**: `lastLoopCheck` and `lastCompactCheck` initialized to `time.Now()` in `New()`, so loop detection (60s) and compaction checks (120s) skip the first interval

Core code: `bus/setup.go` (`Init()`, `resetFile()`, `purgeStaleFiles()`), `daemon/daemon.go` (`New()`)

### What a closed session leaves behind, and the orphan reaper

Killing a tmux session kills its panes and nothing else. The daemon and its headless harness are detached and reparent to pid 1; measured on 2026-11-16, they are the two processes left after `tmux kill-session`, after a same-name relaunch and after `kill -9` of the tmux server (the monitor exits by itself within a check; agents, their listeners and spawn workers die with their panes). On 2026-09-14 that had left four stray sessions' daemons and nineteen other orphans running for up to four days ([MUX-184](requirements/completed/MUX-184-orphaned-session-processes-never-reaped.md)).

**The reaper** (`bus/reaper.go`, `ReapOrphans`) kills only what it can prove a dead session owns:

| Question | Answer |
|----------|--------|
| Is the session dead? | Positive absence, asked of **the tmux server the session ran on**. Each daemon records its server's socket in `<bus dir>/tmux.socket` at start (`RecordTmuxSocket`) — the socket on line one, the tmux **session id** on line two, read from `list-sessions` because `display-message -t` returns an empty id with no client; a session is judged only when that record names the server being asked, and is dead only when **neither its name nor its id** is listed there. The id survives `tmux rename-session`, so a renamed session reads as live ("renamed: its session id … is still listed") and is never reaped; a record written before the id was added has one line and is judged on the name alone until its daemon next restarts. No record, an unreadable one, or another server's socket → not judged, its processes logged `orphan-unproven`. A tmux that cannot be asked at all → nothing is reaped (`orphan-sweep-skipped`). Without the socket rule, a launch from inside a test's private tmux server would read every real session as gone |
| Whose process is it? | A **kernel-held owner lock** under the dead session's bus directory — `lock/daemon.owner`, `lock/monitor.owner`, or one file per process in `lock/owners/` (`<family>.<role>.<pid>.owner`, held for the process's life by the listener, the webhook, the harness and every `muxcode proc` child, which is launched through `muxcode proc exec-held` so the lock survives the exec). The kernel names the holder, so a recycled pid is never mistaken for it. Or **the session name in argv**, from a `ps` census: a daemon, a monitor, a launch helper, or a legacy `inbox-listener.sh` whose path runs through one of this installation's bus directories. Nothing else counts — never a bare process name, never an environment probe, never a `proc.jsonl` time match |
| What if it cannot be proved? | It is left running and logged `orphan-unproven` with the reason — a `bash -c` listener loop, a harness or listener at pid 1 that no owner lock accounts for, a `proc.jsonl` entry with no lock |
| In what order? | Monitor, then daemon, then the rest. TERM, a 2 s grace, then KILL — the proof and the session's absence re-checked before each signal. A kill counts only once the process, or for a proc its whole process group, is confirmed gone; otherwise `orphan-kill-failed`. A surviving monitor holds back that session's daemon and everything after it |
| Without `ps`? | The argv census is skipped (`orphan-census-unavailable`); the owner-lock road still runs |

A leftover integration-test tmux server, `tmux -L escabs-<pid>`, is not session-owned: it is reaped when the pid in its socket name is dead (`escabs-reaped`).

**When it runs.**

| Trigger | Scope |
|---------|-------|
| Every session launch — `PrepareSessionLaunch`, before the tmux session is created | Every dead session on the machine, the name being launched included. `MUXCODE_ORPHAN_REAP=0` skips the sweep |
| `muxcode cleanup`, and the tmux close hook — a **global** `session-closed[184]` hook on the server (`InstallSessionClosedHook`) running `muxcode cleanup --session #{q:hook_session_name}`. A hook set on the session itself never fires for the session tmux is destroying, so before MUX-184 the close hook never ran | The sessions being cleaned; processes are reaped before their files are removed, and a bus directory whose processes could not all be proved is left in place (`session-cleanup-held`) |
| The daemon itself, every 10 s (`checkSessionGone`), once it has recorded its server's socket | Its own session only. When the recorded server positively reports the session gone, the daemon stops its harness, runs the reaper scoped to its session, logs `daemon-session-gone` and exits. This is the road that covers a tmux **server** dying, where no close hook runs; it needs no launch and no cleanup to happen first. It removes no files. Off under `MUXCODE_ORPHAN_REAP=0` |
| The daemon's own exit on TERM or INT | Its harness only — stopped before the daemon exits (`daemon-stopped`). An in-place re-exec for `upgrade-daemons` sends no signal, so the harness keeps running under the same daemon pid |

**A launch can be refused.** `PrepareSessionLaunch` replaced `killStaleProcesses`, which killed any `muxcode watch <name>` by name. After the sweep, if a daemon or monitor of the name being launched is still alive — one on another tmux server, one that recorded no socket, one whose monitor could not be killed — the launch stops with `ErrLaunchBlocked` and a `launch-blocked` row naming each survivor's pid and why. Under `MUXCODE_ORPHAN_REAP=0` nothing is reaped, so any surviving same-name daemon blocks the launch. A daemon started by a binary older than MUX-184 recorded no socket; `muxcode upgrade-daemons` restarts live daemons, which then record one.

### What `tmux rename-session` does

A session's name is its identity everywhere: `BUS_SESSION` in every pane, the bus directory `muxcode-bus-<name>`, every pane target `<name>:<role>`, the lifecycle log `<name>.log`. `tmux rename-session` changes the name tmux knows and none of those. Before [MUX-231](requirements/completed/MUX-231-rename-session-strands-a-live-session.md) every process that asked "is my session still there?" asked by name and read the renamed session as gone: the monitor exited within one check, every inbox listener exited silently at its next, and `upgrade-daemons` killed the daemon as an orphan — with nothing said.

**One answer to "is this session there?"** — `bus.CheckSession` (`bus/session_liveness.go`), from a single `list-sessions` query:

| Answer | Means |
|--------|-------|
| `Present` | tmux lists the exact name |
| `RenamedTo` | The session id recorded in `<bus dir>/tmux.socket` is listed on that same server under another name |
| `Gone` | Neither |

A tmux that cannot be asked gives none of the three — positive absence only, so a tmux blip ends nothing. A `tmux.socket` with no session id (written before MUX-184) has only the name to go on, so a rename of that session still reads as gone until its daemon restarts and re-records.

| Caller | Acts on |
|--------|---------|
| The daemon monitor and every `inbox --poll --loop` listener | Exit only on `Gone` |
| `Notify`'s two wake-up guards | Proceed only on `Present` — they go on to address a pane by name |
| `muxcode deliver` | Refuses a renamed session, naming the new name and the remedy; a gone one is still "not found" |
| `upgrade-daemons`' orphan test | "Not gone" — a renamed session's daemon is cycled, never killed without relaunch |
| `muxcode remote` status, the remote TUI, `DiscoverSessions` | Show "renamed to X" rather than dead; the JSON gains an optional `renamed_to` |

**Names are asked exactly.** `TmuxHasSession` asks `has-session -t =<name>`. A bare name is also resolved by prefix: on tmux 3.8 a closed `mux` beside a live `muxcode` read as live. The launcher's attach-or-create and `remote capture` stay on `TmuxHasSession`, because they address the session by name, and are now exact.

**Detection is the daemon's own poll** (`checkSessionRenamed`, every 10 s, not under `MUXCODE_ORPHAN_REAP`). The daemon is the one process that survived a rename already, and it reads its recorded session id each check; no tmux hook is installed.

| Event | What the daemon does |
|-------|----------------------|
| The session is renamed | One `session-renamed` warning row naming both names and the remedy, and one `session-renamed` event to edit. Once per rename: the reported name is kept in `<bus dir>/session-renamed`, so a daemon restarted mid-rename repeats neither |
| It is renamed back | A `session-renamed-back` row; the file is removed; every role's notified markers are cleared, so the idle wake re-delivers what queued while renamed |

**What a rename still breaks — by decision.** The user chose to detect a rename and survive it, not to follow it or refuse it. So a renamed session is supervised but **not deliverable by pane** until it is renamed back: pane targets, `Notify` and `deliver` still address the old name. A send into it succeeds — the message is queued, and an agent's own inbox listener still reads it — with a note on stderr naming the rename and the remedy, `tmux rename-session -t =<new> <old>`.

### Disk-pressure cleanup

Every 60 s the daemon (`checkDiskPressure`) asks `bus.TmpPressure` whether `/tmp` is under pressure —
free space below a floor, or muxcode's own footprint above a limit, never the volume's percent-used —
and, if so, runs `bus.CheckDiskPressure`, a ladder that stops as soon as pressure lifts:

| Stage | Removes | Note |
|-------|---------|------|
| 1 | Stale muxcode artifacts of dead sessions (`CleanupStale`) | The current session is preserved; a live session's bus directory is never swept |
| 2 | Claude Code `/tmp` session directories older than 7 days | |
| 3 | The session repo's regenerable build output (`PurgeSessionArtifacts`) | |
| 4 | The Go build cache (`PurgeGoBuildCache`) | Last, and only when it shares a filesystem with `/tmp` (`GoCacheRelievesTmp`) |

**Accounting is by bytes** ([MUX-160](requirements/completed/MUX-160-tmp-go-cache-leak-unclearable-pressure.md)).
`CleanupStale` reports `BytesFreed` — each removal sized before it and counted only if it succeeded,
`0` on a dry run — and the daemon's `freed` is every stage's bytes (`diskPressureFreed`,
`daemon/disk_pressure.go`). A cycle is ineffective when `freed == 0`. Before, the stale stage reported
only an item count and a non-zero count read a zero-byte cycle as effective: on 2026-09-08 fourteen
rows read `stale=12 … freed=0 B` while the footprint climbed past four times its limit, each one
logged on the short cooldown. A partial result returned beside a stage error is accounted too
(`handleDiskPressureResult`), so removals that keep failing are not retried every minute unrecorded.
The `disk-pressure` row names the three largest counted paths (`LargestFootprintEntries`), so it says
what the footprint is made of.

**Back-off** (`diskPressureBackoff`). The third consecutive zero-byte cycle logs
`disk-pressure-unclearable` once and holds the ladder:

| While held | Behaviour |
|------------|-----------|
| Each 60 s check | Measures only (`TmpPressure`): no cleanup, no row, no alert |
| The hold ends when | The footprint moves by at least 1 % **and** at least 1 MiB — live bus directories grow by kilobytes a minute, so an any-byte change would never hold — or `MUXCODE_DISK_PRESSURE_BACKOFF` (default 1800 s) passes |
| A re-check that still frees nothing | Restarts the hold, with no second event |
| Cleared by | A cycle that frees bytes, or pressure lifting |

`MUXCODE_DISK_PRESSURE_BACKOFF=0` disables the hold. Two things the ladder does not do, measured and
left as they are: it removes no per-agent Go cache under `/tmp` (none is created any more — MUX-160
Phase 3), and the footprint sums apparent bytes, not allocated blocks. Variables and rows are in
[Configuration → Disk pressure](configuration.md#disk-pressure).

## Workflow state machine

The workflow state machine tracks the editing lifecycle as code moves from editing through validation to ready-for-commit. It observes events (file edits, chain outcomes, agent messages) and maintains a single persisted state — it never blocks actions.

### States

16 ordered integer states for regression comparison:

| # | State | Color | Meaning |
|---|-------|-------|---------|
| 0 | `idle` | dim | No activity |
| 1 | `editing` | cyan | Files being edited |
| 2 | `analyzing` | cyan | Analyze agent processing |
| 3 | `building` | yellow | Build in progress |
| 4 | `build-failed` | red | Build failed |
| 5 | `testing` | yellow | Tests in progress |
| 6 | `test-failed` | red | Tests failed |
| 7 | `reviewing` | yellow | Review in progress |
| 8 | `reviewed` | green | Review complete — ready for commit |
| 9 | `committing` | yellow | Git commit/push in progress |
| 10 | `deploying` | yellow | Deploy in progress |
| 11 | `deploy-failed` | red | Deploy failed |
| 12 | `running` | yellow | Run agent executing commands |
| 13 | `run-failed` | red | Run agent command failed |
| 14 | `watching` | yellow | Watch agent monitoring logs |
| 15 | `watch-failed` | red | Watch agent reported failure |

### Persistence

Single JSON file at `{BusDir(session)}/workflow-state.json`. Read-modify-write under exclusive `syscall.Flock` on `{BusDir}/lock/workflow.lock`.

### Transition sources

| Source | Transitions |
|--------|-------------|
| `hook analyze` | → `editing` (file edit detected) |
| `daemon routeTrigger` | → `analyzing` (analyze event sent) |
| `hook bash` | → `building`, `testing`, `deploying` (command detected) |
| `triggerChain` | → `testing`/`build-failed`, `reviewing`/`test-failed`, `deploy-failed`, `running`/`run-failed`, `watching`/`watch-failed` (chain outcomes) |
| `daemon checkInboxes` | → `reviewed` (review message to edit detected) |

### Regression rule

Any transition to `editing` from state >= `analyzing` clears all outcome fields (`build_outcome`, `test_outcome`, `review_outcome`, `deploy_outcome`, `run_outcome`, `watch_outcome`). File changes potentially invalidate prior results.

### Visibility

- **TUI dashboard** (`tui/model.go`): WORKFLOW section between session info and AGENTS, color-coded by state
- **Left-pane consoles** (`cmd/console.go`): workflow state line in header across all agent consoles
- **CLI**: `muxcode workflow [--json]` to query, `workflow reset` to manually reset

Every transition logs to the lifecycle system via `LogLifecycle()`.

Core code: `bus/workflow.go`, `bus/workflow_test.go`, `cmd/workflow.go`

## Lifecycle logging

Persistent JSONL logs at `~/.config/muxcode/logs/{session}.log` record the full startup-to-cleanup lifecycle of each session. Unlike the ephemeral bus log at `/tmp/`, lifecycle logs survive session cleanup and accumulate across restarts of the same session name.

**Instrumented components:**

| Component | Source | Key events |
|-----------|--------|------------|
| `LaunchSession()` | `launcher` | session-start, bus-init, launch-blocked, daemon-start, monitor-start, session-create, session-ready |
| `bus/reaper.go` | `reaper` | orphan-reaped, escabs-reaped, orphan-unproven, orphan-kill-failed, orphan-census-unavailable, orphan-sweep-skipped |
| `AutoAccept()` | `auto-accept` | trust-prompt, update-prompt, update-skip-failed, bypass-prompt, agent-ready, complete |
| `RunAgentLaunch()` | `agent` | launch (role + CLI type) |
| `bus/setup.go` | `init` | init, re-init |
| `daemon/daemon.go` | `daemon` | started, lock-failed, daemon-stopped, daemon-session-gone, inbox-notify, startup-notify, trigger-route, cron-fire, proc/spawn-complete, loop/compact alerts, ollama/agent health |
| `cmd/watch.go` (`--monitor`) | `monitor` | session-gone, stale-detected, daemon-restart |
| `bus/cleanup.go` | `cleanup` | session-cleanup, session-cleanup-held |

**Dual-writer pattern:** Go code calls `bus.LogLifecycle()` directly (using source `daemon` for the bus daemon). Bash scripts call `muxcode lifecycle log` (CLI wrapper) which handles JSON formatting and flock-protected writes. Both converge on the same JSONL file.

**Debugging workflow:**

```bash
# After a subsession launch failure, check what happened
muxcode lifecycle show is-admissions-gateway --source launcher
muxcode lifecycle show is-admissions-gateway --source daemon --level error

# Compare startup timing across sessions
muxcode lifecycle show muxcode --event session-start --all
```

Core code: `bus/lifecycle.go`, `cmd/lifecycle.go`

## Remote session investigation

The `muxcode remote` subcommand provides cross-session visibility — inspecting other muxcode sessions running on the same machine without affecting them. This is useful when debugging agent issues across multiple projects, comparing session states, or diagnosing problems in a session from outside it.

### Session discovery

Sessions are discovered by scanning `muxcode-bus-*` directories under the bus base (`BusDirBase()`, default `~/.local/state/muxcode/bus` — see [Bus directory location](#bus-directory-location)); a missing base is no sessions. Each bus directory corresponds to a session, with liveness determined by `tmux has-session`. The `DiscoverSessions()` function returns all sessions with metadata: name, bus directory, tmux liveness, agent count (inbox files), log size, and project directory (from tmux `#{session_path}`).

Session names support **prefix matching** — `muxcode remote status mux` resolves to `muxcode` if it's the only session starting with that prefix. Ambiguous prefixes produce an error listing all matches.

### Data reuse

Remote investigation reuses existing bus functions with an arbitrary session name rather than the current session:

| Function | Local equivalent | Remote usage |
|----------|-----------------|--------------|
| `GetAllAgentStatus()` | `muxcode status` | Agent table with provider, state, health, inbox count |
| `GetRemoteInbox()` / `Peek()` | `muxcode inbox --peek` | Read inbox messages without consuming them |
| `ReadLogHistory()` | `muxcode log` | Message history for a specific role |
| `CollectEvidence()` / `RunDiagnostics()` | `muxcode diagnose` | Full diagnostic report with pattern matching |
| `RemoteAgentCapture()` | `tmux capture-pane` | Live pane content from a remote agent |

All reads are non-destructive — remote investigation never modifies the target session's bus state.

### Capabilities

```
muxcode remote list                           # discover all sessions on this machine
muxcode remote status <session>               # agent overview: provider, state, health, inbox
muxcode remote capture <session> <role> [N]   # tmux pane capture (requires live session)
muxcode remote inbox <session> [role]         # peek at agent inboxes
muxcode remote log <session> <role> [N]       # message history
muxcode remote diagnose <session> <role>      # full diagnostic report
muxcode remote diagnose <session> --all       # diagnose all agents
```

### Interactive TUI mode

Running `muxcode remote` with no arguments (or pressing `r` from the dashboard) launches an interactive session browser TUI. The TUI has three views:

1. **Session list** — all discovered sessions with status, agent count, log size, and project directory. Current session marked with `*`. Auto-refreshes every 10 seconds.
2. **Session detail** — agent table for the selected session showing role, provider, state, health, inbox count, and last activity. Hotkeys for per-agent actions (capture, inbox, diagnose) and session-wide actions (all inboxes, diagnose all).
3. **Content view** — scrollable display for capture output, inbox messages, or diagnostic reports. Supports `↑↓`/`j`/`k` scrolling.

| Key | View | Action |
|-----|------|--------|
| `↑↓` / `j` `k` | All | Navigate list or scroll content |
| `Enter` | Session list | Open session detail |
| `Enter` / `c` | Session detail | Capture selected agent's pane |
| `i` | Session detail | Show selected agent's inbox |
| `d` | Session detail | Run diagnostics on selected agent |
| `I` | Session detail | Show all inboxes in session |
| `D` | Session detail | Diagnose all agents in session |
| `r` | List / Detail | Refresh data |
| `q` / `Esc` | Content / Detail | Go back one level |
| `q` | Session list | Quit TUI |

Core code: `bus/remote.go`, `cmd/remote.go`, `tui/remote.go`.

## See also

- [Agent Bus](agent-bus.md) — CLI reference for `muxcode`
- [Agents](agents.md) — Role descriptions and customization
- [Hooks](hooks.md) — Hook system and customization
- [Configuration](configuration.md) — Config file and env var reference
