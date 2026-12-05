# MUX-253: The Idle Rescue Times Out a Claude Agent Waiting on Its Own Background Shell

**Tracking:** [mkober/muxcode#295](https://github.com/mkober/muxcode/issues/295)

A Claude agent that starts a background shell for its task and waits on it reads idle at its
prompt. The daemon's idle-task rescue re-queues its request, then tells the requester the task is
timed-out, while the agent is still doing it.
[MUX-240](../completed/MUX-240-idle-task-rescue-acts-on-a-role-with-live-background-work.md)
taught the rescue to decline for live background work, but only for work muxcode itself
registered.

Filed 2026-12-04 on the user's request relayed by edit ("yes file the background shell defect").

## Context

### What was observed

2026-12-04, session `muxcode`. Times are local. Lifecycle rows read by plan from
`~/.config/muxcode/logs/muxcode.log`; the pane and message text are as edit reported them.

| Time | Event | Source |
|------|-------|--------|
| 14:07:50 | Edit sends commit tracked task `1796411270-edit-debe0863`: ship MUX-251 and MUX-252, merge both PRs | Edit |
| — | Commit (Claude) merges #293 (`bca487c`), pushes #294, then waits on #294's CI check through a Claude background shell (`run_in_background`) | Edit |
| — | Commit's pane reads idle at `❯`; its status line shows "1 shell still running" / "1 shell · ↓ to manage" | Edit |
| 14:10:46 | `idle-task-retry`: "commit idle with unresponded task commit from edit — re-queuing (idle 33s)" | Log |
| 14:12:33 | `idle-task-rescue`: "commit idle with unresponded task commit from edit (idle 32s, retry exhausted)" | Log |
| after | Edit receives "[daemon — NOT A RESPONSE: commit went idle without answering task 1796411270-edit-debe0863 (commit) after one retry; the task is timed-out, not completed]" | Edit |

The task was marked timed-out 4 minutes 43 seconds after it was sent. The agent was working on
it and meant to reply once the check finished.

No `idle-task-rescue-declined` row was written for commit in that window.

### Cause

Read by plan from `tools/muxcode/bus/live_work.go`.

`LiveBackgroundWork(session, role)` is the one question the rescue asks before acting. It
answers from two registries:

| Counted | How |
|---------|-----|
| A `muxcode proc` the role owns | `proc.jsonl`, status `running`, process alive |
| A spawn worker the role started | spawn registry, `starting` or `running`, no graph run |

A Claude background Bash task is in neither. Claude starts and tracks it itself; muxcode's only
view of it is the `PostToolUse` payload at launch (a `backgroundTaskId`, MUX-176) and the pane's
status line. No hook fires when the task ends.

So the rescue sees an idle prompt, an unanswered task and no registered work, and proceeds.

### The listener is also a background shell

Every Claude agent runs `muxcode inbox --poll --loop` as a background shell, relaunched by the
Stop hook after each turn. A status line reading "1 shell" is therefore the normal state of an
agent doing nothing. The signal cannot be "one or more shells". It has to tell a work shell from
the listener.

**Partly established (Phase 1, 2026-12-04).** The status line counts background shells only: the
listener alone reads "1 shell", so the listener plus one work shell would read "2 shells". Commit
reading "1 shell" during the 14:07–14:12 CI wait therefore means one background shell, and rules
out "listener plus work shell". **Still not established:** which one it was — the CI wait alone
(the listener had ended and not been relaunched; a listener that returns a message is relaunched
only by the Stop hook at turn end), or the listener alone.

### Related: a progress note sent as a request

In the same window commit sent edit a mid-task progress note as a request (action `notify`, id
`1796411401-commit-de60ceeb`). The log shows the rescue treating it as a task edit owed an answer
to:

| Time | Event |
|------|-------|
| 14:10:46 | `idle-task-retry`: "edit idle with unresponded task notify from commit — re-queuing (idle 33s)" |
| 14:11:17 | `idle-task-rescue`: "edit idle with unresponded task notify from commit (idle 31s, retry exhausted)" |

Both agents spent turns on it. A note that expects no answer was tracked as work that needs one.
This is Decision 3; edit does not need it repaired in this spec.

**Established (Phase 1, 2026-12-04): the agent definition plus the default.** Commit passed
neither `--track` nor `--wait`. `agents/git-manager.md` tells it to send progress notes as
`muxcode send edit notify "…"` with no `--type`, and a request with no `--wait` or `--track` is
tracked by default (`defaultsToTrack`, `tools/muxcode/cmd/send.go`). See
[Phase 1 findings](#phase-1-findings).

### Blast radius

- Every Claude agent that waits on a background shell: commit on CI checks, run on a long script,
  build on a long build.
- The requester is told the task failed. For a git task, the natural next step is to send it
  again, to an agent that is still doing it.
- A graph-owned dispatch is not affected: the executor owns those tasks (`GraphOwnsTask`).

### Family

- [MUX-240](../completed/MUX-240-idle-task-rescue-acts-on-a-role-with-live-background-work.md) —
  the decline this spec extends. Its script, `scripts/test-idle-rescue-live-work.sh`, covers the
  `muxcode proc` road.
- [MUX-176](../completed/MUX-176-run-chain-fires-success-on-backgrounded-call.md) —
  established that Claude completes a background call at dispatch and fires no hook at its end.
- [MUX-241](../backlog/MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md) — the opposite case, an
  agent that is alive and doing nothing. A wider decline must not hide it.
- `scripts/test-idle-rescue-live-work.sh` also pins an unfiled defect: the rescue's re-queue is
  refused by `bus.Send`'s in-flight-task guard, so the retry never reaches the agent.

## Decisions

### Decided by the user, 2026-12-04

| # | Question | Decision |
|---|----------|----------|
| 1 | What tells the daemon a Claude agent has a live work shell? | **The process tree** ("use the process tree", typed to plan). A live work shell is a descendant of the pane's Claude process that is not the inbox listener. The options not taken: the pane status line's shell count, and a launch-time record as the signal |

How plan reads it, for the user to correct: the command in the declined row is read from the
process itself. Where the process table cannot be read, the answer is "unknown" and the rescue
proceeds as today, saying so once.

### Open — the user's

Neither holds a phase: each has a proposal the phases are written to.

| # | Question | Plan's proposal |
|---|----------|-----------------|
| 2 | **Is the decline bounded?** A background shell that never ends would hold the task in flight until its own timeout | **No new bound.** The task's own expiry (600 s default) still ends it, and the timeout notice names the shell. MUX-240 made the same choice for a `muxcode proc` |
| 3 | **Should a progress note between agents be a tracked request?** | **No.** A note that expects no answer should not create a task. Record the finding here and file the repair on its own once Phase 1 has read why it was tracked |

## Requirements

### Acceptance criteria

- [x] A Claude agent idle at its prompt with an unanswered task and a live background shell of
      its own, other than the inbox listener, is not re-queued and its requester gets no
      no-answer notice; the task stays in flight
- [x] One `idle-task-rescue-declined` row per task per episode names the shell
- [x] **Negative control:** the same agent with only its inbox listener running is re-queued and
      then timed out as today
- [x] When the shell exits, the rescue's grace period starts again from that moment
- [x] An agent that never answers is still ended by its task's own expiry, and that notice names
      the shell it was waiting on
- [x] Where the signal cannot be read, the rescue behaves as it does today and says so once
- [x] The `muxcode proc` and spawn roads of MUX-240 behave as before
- [x] `muxcode diagnose <role>` reports the live shell on an in-flight task
- [x] `docs/architecture.md` and `CLAUDE.md` state what the rescue counts as live work

Ticked 2026-12-04 at 20:12 on the acceptance worker's evidence, checked against the run history
and the tree:

| Criterion | Rests on |
|-----------|----------|
| Live shell: no re-queue, no notice, task in flight | `scripts/test-idle-rescue-background-shell.sh` (41 passed, floor 41) section B; `TestIdleRescueDeclinesForBackgroundShell` |
| One declined row per task per episode names the shell | The script, sections B and D |
| Negative control: listener only is rescued as today | The script, section C, and section F's control build; `TestIdleRescueRescuesListenerOnlyAgent` |
| The grace period restarts when the shell exits | The script, section D — a retry at least 25 s after the shell ended |
| Expiry still ends it, and the notice names the shell | The script, section E; `TestTaskExpiryNamesTheShell` |
| An unreadable signal behaves as today and says so once | **Unit test only**, `TestIdleRescueUnreadableShellsSaysSoOnce`; the script asserts only that no such row appears on the readable road |
| The MUX-240 proc and spawn roads behave as before | `scripts/test-idle-rescue-live-work.sh`, 26 passed (floor 26) at 20:10 |
| `muxcode diagnose` reports the live shell | **Unit test only**, `TestDiagnoseInFlightTaskNamesLiveShell` |
| The docs state what counts as live work | Phase 4 |

Every agent in the script is the claude-stub in Claude's process shape, not Claude Code itself.

### Key files

| File | Relevance |
|------|-----------|
| `tools/muxcode/bus/live_work.go` | `LiveBackgroundWork` — the one question |
| `tools/muxcode/daemon/daemon.go` | The idle rescue: `idle-task-retry`, `idle-task-rescue`, the declined row |
| `tools/muxcode/bus/hook.go` | `backgroundLaunch` — where a background call is seen at launch |
| `tools/muxcode/bus/diagnose.go` | The in-flight task report |
| `scripts/test-idle-rescue-live-work.sh` | MUX-240's script; its controls must still pass |
| `scripts/test-idle-rescue-background-shell.sh` | New |

## Implementation

### Phase 1: Evidence

- [x] Record how many shells the status line counts with the listener alone, and with the
      listener and one work shell — the second by inference from two rows seen, not seen directly
- [x] Record why commit's `notify` to edit was tracked as a task
- [x] Record the user's answers to Decisions 2 and 3 here, or that plan's proposals stood —
      plan's proposals stood; no answer recorded

The scratch-session reproduction that was this phase's first item is parked under
[Deferred](#deferred): it was done on the live session and without the rescue's rows. The user
settled it on 2026-12-04 (option 1): the incident rows plus the stub-based integration script
stand as the record.

#### Phase 1 findings

Gathered 2026-12-04 about 19:00 by the `55-defect-backlog-loop` implement worker (run
`1796412411`). Boxes are not ticked here; that follows review.

**Method.** Read on the live session `muxcode`, not a scratch one: the process trees under the
panes of the worker's own spawn and of the commit, run, plan, build, test and review agents; each
pane's status line; the lifecycle log for 14:06–14:16; and the stored message
`1796411401-commit-de60ceeb`. **The rescue's rows were not reproduced afresh** — a graph-owned
worker's task is exempt (`GraphOwnsTask`) — so the 2026-12-04 incident rows stand as the record.
This differs from the first item's wording, which asks for a scratch-session reproduction.

**1. What a Claude background shell looks like in the process tree**

| Process under `claude` | Shape | Work? |
|------------------------|-------|-------|
| A background shell | A direct child: `/bin/bash -c source ~/.claude/shell-snapshots/snapshot-bash-<id>.sh … eval '<command>' < /dev/null && pwd -P >\| /tmp/claude-<hex>-cwd`. The command the agent ran sits in the `eval`, readable from the process table | Yes |
| The inbox listener | The same shape with `eval 'muxcode inbox --poll --loop'`, plus a child `muxcode inbox --poll --loop`. Seen under commit, run and plan | No |
| A foreground tool call | The identical shape | — |
| MCP servers (`uv tool uvx …`, `npm exec firebase-tools mcp`, with Python and node grandchildren), `caffeinate -i -t 300` | Other direct children | No |

- Shape alone cannot tell a background shell from the current foreground call. At an idle prompt
  there is no foreground call, so any snapshot shell seen then is a background one.
- **Consequence for Phase 2:** it cannot count "any live descendant other than the listener". It
  must match the snapshot-shell shape and exclude the listener's `eval`.
- The Codex roles (build, test, review) have no snapshot shells; their children are codex binaries
  and `node_repl`. This confirms the out-of-scope line.

**2. Status-line shell counts (Claude Code)**

| Background shells | Status line |
|-------------------|-------------|
| The listener alone (commit, run, plan) | "1 shell · ↓ to manage" |
| Two work shells, no listener, with a foreground call also running | "2 shells" — the count is background shells only |
| The listener plus one work shell | "2 shells" (by the two rows above; not seen directly) |

**3. Why commit's `notify` was tracked**

- `agents/git-manager.md` (lines 97, 200, 201) tells commit to send progress notes as
  `muxcode send edit notify "…"`, with no `--type` and no flags.
- A request with no `--wait` or `--track` is tracked by default (`defaultsToTrack`,
  `tools/muxcode/cmd/send.go:501`). Only `--type response` or `event`, or
  `MUXCODE_SEND_DEFAULT_FIRE_AND_FORGET=1`, avoids it.
- The stored message is type `request`, action `notify`, with an empty `reply_to`.
- So every `notify` an agent definition prescribes is tracked the same way —
  `agents/git-manager.md` and `agents/infra-deployer.md` (lines 12 and 125). This is the finding
  for Decision 3's own spec.

**4. More from the incident log, 14:06–14:16**

| Time | Row |
|------|-----|
| 14:09:55 | `task-stall-redrive` force-redrove the waiting commit (redrive 1/2) |
| 14:10:56 | A redrive withheld: `stall-skipped-busy … commit working` |
| 14:11:57 | Redrive 2/2, force-deliver |
| 14:12:33 | The timeout notice |
| 14:14:07 | `task-late-response` — commit did answer ("completed after timeout", response `1796411647-commit-7ba112b7`), 6 m 17 s after the send and 1 m 34 s after the timeout notice |

- **Open question for the user: should Phase 3 cover the stall re-drive?** A second watchdog
  acted on the waiting commit. The stall re-drive does not ask `LiveBackgroundWork` either, and
  the acceptance criteria name only the idle rescue. Not decided; nothing in the phases covers it
  yet.
- **Side finding, not filed:** the no-answer notice to commit for the notify
  (`1796411477-daemon-03915cbe`) quoted edit's "raw pane" as a login shell's startup text (a brew
  upgrade notice, `muxcode agent launch edit --reason user`, the zsh banner), not edit's agent
  screen. The rescue's pane capture read the wrong place, or pre-launch scrollback.

**5. Decisions 2 and 3.** No user answer has been recorded. Plan's proposals stand, unconfirmed.

### Phase 2: See the shell

- [x] A function that, for a session and role, walks the process tree under the pane's Claude
      process and names a live descendant that is not the inbox listener, or reports that it
      cannot read the process table
- [x] `LiveBackgroundWork` asks it after the proc and spawn registries
- [x] Unit tests: a work shell; the listener alone; both; the signal unreadable; a non-Claude
      provider

Verified 2026-12-04 from the tree; `./test.sh` passed both modules and the review returned no
findings at 19:13.

- The function is `ClaudeBackgroundShell(session, role)` (`bus/live_work.go`), returning
  `shell pid <n>: <command>`. It walks from the pane pid to the first `claude` process and takes,
  among its direct children, only the snapshot shells Phase 1 recorded, excluding the listener by
  its `eval` command (`runsListener`). It is narrower than "a live descendant" by design: MCP
  servers and `caffeinate` never match.
- An unreadable tree (no pane pid, `ps` fails, no `claude` under the pane) is an error, never "no
  work". A non-Claude provider returns nothing without reading the process table.
- `LiveBackgroundWork` keeps its signature and its one caller. **On an unreadable tree it still
  reads as no work, so the rescue behaves as today; saying so once is Phase 3's box.**
- Tests in `bus/live_work_test.go`: `TestBackgroundShellUnder`, `TestClaudeBackgroundShell` and
  `TestLiveBackgroundWork_ClaudeShell`, on the real `ps` shape, with MCP servers and `caffeinate`
  alone as the negative control.

### Phase 3: The rescue and the report

- [x] The rescue declines on it, with the one row per task per episode, and restarts its grace
      period when the shell exits
- [x] The task-expiry notice names the shell
- [x] `muxcode diagnose` lists it on the in-flight task
- [x] Unit tests for each; the MUX-240 tests pass unchanged

Verified 2026-12-04 from the tree; `./test.sh` passed both modules at 19:30 and the review
returned no must-fix or should-fix at 19:32 (one nit, in `cmd/send.go`, outside this phase).

| Item | Where | Test |
|------|-------|------|
| The rescue declines | `checkIdleTaskCompletionAt` asks through `liveWorkFn` (`bus.LiveBackgroundWorkDetail`) and declines through the existing `declineIdleRescue`: one `idle-task-rescue-declined` row per task per episode naming `shell pid <n>: <command>`; the grace period restarts when the shell ends | `TestIdleRescueDeclinesForBackgroundShell`; negative control `TestIdleRescueRescuesListenerOnlyAgent` |
| An unreadable tree says so once | The rescue proceeds as before and writes one `idle-task-rescue-live-work-unknown` row per task (`noteLiveWorkUnknown`, `idleTaskWorkBlind`) | `TestIdleRescueUnreadableShellsSaysSoOnce` |
| The expiry notice names the shell | `checkTrackedTasks`: the `task-timeout` row and console line end with "— `<role>` was still waiting on its live background work: `<work>`" | `TestTaskExpiryNamesTheShell` |
| `muxcode diagnose` lists it | `InFlightTaskEvidence.LiveWork` (`live_work` in `--json`), and an "In-flight tasks:" section in the text report with a "waiting on live background work" line | `TestDiagnoseInFlightTaskNamesLiveShell` (`bus/live_work_test.go`), with a no-shell control |

`LiveBackgroundWork` is now a wrapper over `LiveBackgroundWorkDetail` with the same signature, and
no existing daemon test file was modified. The stall re-drive is not covered; that question is
still the user's (Phase 1 findings, part 4).

### Phase 4: Docs

- [x] `docs/architecture.md` and `CLAUDE.md`: what counts as live background work, and the
      listener exclusion
- [x] `docs/agent-bus.md`: the `diagnose` output
- [x] Decision 3's finding recorded, with the id of its own spec if one is filed — recorded; no
      spec is filed

Recorded 2026-12-04; ticked at 19:37 on the phase's `verify-spec`:

- **Docs written:** [Daemon watchdogs](../../architecture.md#daemon-watchdogs) — the third kind of
  live work, how the process tree is read, the listener exclusion, the unreadable-tree row and the
  expiry wording; a new [`muxcode diagnose`](../../agent-bus.md#muxcode-diagnose) section in
  `docs/agent-bus.md` for `live_work` and the "In-flight tasks" text section; one `CLAUDE.md`
  bullet (edit's), which agrees with the docs.
- **Decision 3's finding: recorded; no spec filed.** [Phase 1 findings](#phase-1-findings), part 3,
  holds why the `notify` was tracked: agent definitions send `muxcode send edit notify` as a plain
  request, and `defaultsToTrack` tracks it. Its repair has no spec: filing one is the user's call
  and nobody has asked. It is also not fixed in this run.

### Phase 5: Integration test

- [x] Create `scripts/test-idle-rescue-background-shell.sh`: muxcode and the claude-stub built
      from the tree, a real daemon on a private tmux server, the rescue's real grace period
- [x] Test: a stub agent holding a tracked task with a live work shell beside its listener is not
      re-queued, its requester holds no no-answer notice, and one declined row names the shell
- [x] **Negative control:** a stub with only its listener is re-queued, noticed and timed out
- [x] Test: the shell exits and the rescue acts a full grace period later
- [x] Test: a shell that outlives the task's expiry ends in a timeout notice naming it
- [x] **Control:** a build from a copy with Phase 2's question removed re-queues and times out
      the agent with the live shell — the 2026-12-04 outcome
- [x] Coverage floor; run it and `scripts/test-idle-rescue-live-work.sh`, and record the counts
      here

Ticked 2026-12-04 at 20:07, after `./test.sh` passed and the review returned no findings at 20:06.
The items map to the script's sections B, C, D, E and F in that order; "a full grace period" is
asserted as at least 25 s against the 30 s grace.

Counts, 2026-12-04, run agent, against this tree:

| Script | Result | When |
|--------|--------|------|
| `scripts/test-idle-rescue-background-shell.sh` | 36 passed, 0 failed (floor 36), `EXIT=0` | about 19:46, run task `1796431404-edit-887cb510` |
| `scripts/test-idle-rescue-live-work.sh` | 26 passed, 0 failed (floor 26), `EXIT=0` | 19:49 |
| `scripts/test-idle-rescue-background-shell.sh`, re-run after a review fix | 41 passed, 0 failed (floor 41), `EXIT=0` | run task `1796432493-edit-3e46e9ff` |

The review fix added a section on the stub's own lifecycle (a wedged teardown kills its live work
shell, an unrelated shell running the same command survives, no work shell starts after teardown),
which raised the floor from 36 to 41. The stub's teardown now kills its work shells through
`os.Process.Kill`, never a raw group kill.

**After close-out, on PR #301's review:** the stub's snapshot shells now join one process group
led by a holder process (`shellGroup`), so teardown also kills what the shells started, and the
holder is reaped only after the group kill. Section G gained checks that a work shell's child and
the listener's `muxcode` die with their shells, raising the floor from 41 to 45. No run at the new
floor is recorded here.

**A defect the script's first run found, fixed in place:** the probe looked for `claude` only
below the pane process, so a pane that exec's `claude` — the pane process is `claude` itself —
read as unreadable. `backgroundShellUnder` now accepts the pane's own process, with a unit case
and its listener-only control.

**On the Deferred item:** this script reproduces the rescue's rows on a Claude-shaped agent
outside any graph run — the control build re-queues and times out the agent with the live shell,
and the tree's build declines. The agent is the stub, not Claude Code itself. The user took
this, with the 2026-12-04 incident rows, as settling the deferred reproduction (2026-12-04,
option 1); the item is ticked.
The catalog entry is at
[`docs/integration-tests.md`](../../integration-tests.md#test-idle-rescue-background-shell).

### Deferred

- [x] Reproduce on a scratch session: a Claude agent with a tracked task starts a background
      shell and ends its turn; record the status line, the process tree under the pane and the
      rescue's rows — moved from Phase 1, 2026-12-04. The status line and the process tree are
      recorded from the live session; **the rescue's rows were not reproduced with a real Claude
      agent**, since a graph-owned worker's task is exempt (`GraphOwnsTask`).
      **Settled by the user's decision, 2026-12-04** (typed to edit, relayed to plan): the record
      is the 2026-12-04 incident rows (Phase 1 findings) plus
      `scripts/test-idle-rescue-background-shell.sh`, 41/41, which produces the rescue's rows
      outside a graph run — against a stub in Claude's process shape, not Claude Code itself — with
      a control build showing the original outcome. No real-agent reproduction was run

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-253-idle-rescue-times-out-an-agent-waiting-on-a-background-shell | 53m | 2026-12-04 21:43 |

## Out of scope

- The re-queue that never reaches the agent (the unfiled defect MUX-240's script pins).
- Repairing how a progress note is sent — Decision 3 records it; its repair is its own spec.
- Codex and OpenCode agents: their idle reading is a constant, and they run no Claude background
  shell.
- A frozen agent — MUX-241.

## Status

**Complete** — closed out 2026-12-04 by `55-defect-backlog-loop` run `1796412411`, which
activated it the same day; 30/30. Every phase and acceptance criterion ticked; the `### Deferred`
reproduction was settled by the user's decision of 2026-12-04.
Unparked the same day on the user's decision.

Parked at filing the same day by plan on Decision 1, the signal. The user chose the process tree.
Decisions 2 and 3 stand on plan's proposals, unconfirmed.
