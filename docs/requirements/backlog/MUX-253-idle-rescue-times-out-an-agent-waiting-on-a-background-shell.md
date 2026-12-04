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

**Not established.** Why commit's status line read 1 and not 2 while the CI wait ran: whether its
listener had ended and not been relaunched, or the report caught one of the two. Phase 1 reads it.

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

**Not established.** Whether the note was tracked because commit passed `--track` or `--wait`, or
because a `notify` request is tracked by default.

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
- [MUX-241](./MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md) — the opposite case, an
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

- [ ] A Claude agent idle at its prompt with an unanswered task and a live background shell of
      its own, other than the inbox listener, is not re-queued and its requester gets no
      no-answer notice; the task stays in flight
- [ ] One `idle-task-rescue-declined` row per task per episode names the shell
- [ ] **Negative control:** the same agent with only its inbox listener running is re-queued and
      then timed out as today
- [ ] When the shell exits, the rescue's grace period starts again from that moment
- [ ] An agent that never answers is still ended by its task's own expiry, and that notice names
      the shell it was waiting on
- [ ] Where the signal cannot be read, the rescue behaves as it does today and says so once
- [ ] The `muxcode proc` and spawn roads of MUX-240 behave as before
- [ ] `muxcode diagnose <role>` reports the live shell on an in-flight task
- [ ] `docs/architecture.md` and `CLAUDE.md` state what the rescue counts as live work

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

- [ ] Reproduce on a scratch session: a Claude agent with a tracked task starts a background
      shell and ends its turn; record the status line, the process tree under the pane and the
      rescue's rows
- [ ] Record how many shells the status line counts with the listener alone, and with the
      listener and one work shell
- [ ] Record why commit's `notify` to edit was tracked as a task
- [ ] Record the user's answers to Decisions 2 and 3 here, or that plan's proposals stood

### Phase 2: See the shell

- [ ] A function that, for a session and role, walks the process tree under the pane's Claude
      process and names a live descendant that is not the inbox listener, or reports that it
      cannot read the process table
- [ ] `LiveBackgroundWork` asks it after the proc and spawn registries
- [ ] Unit tests: a work shell; the listener alone; both; the signal unreadable; a non-Claude
      provider

### Phase 3: The rescue and the report

- [ ] The rescue declines on it, with the one row per task per episode, and restarts its grace
      period when the shell exits
- [ ] The task-expiry notice names the shell
- [ ] `muxcode diagnose` lists it on the in-flight task
- [ ] Unit tests for each; the MUX-240 tests pass unchanged

### Phase 4: Docs

- [ ] `docs/architecture.md` and `CLAUDE.md`: what counts as live background work, and the
      listener exclusion
- [ ] `docs/agent-bus.md`: the `diagnose` output
- [ ] Decision 3's finding recorded, with the id of its own spec if one is filed

### Phase 5: Integration test

- [ ] Create `scripts/test-idle-rescue-background-shell.sh`: muxcode and the claude-stub built
      from the tree, a real daemon on a private tmux server, the rescue's real grace period
- [ ] Test: a stub agent holding a tracked task with a live work shell beside its listener is not
      re-queued, its requester holds no no-answer notice, and one declined row names the shell
- [ ] **Negative control:** a stub with only its listener is re-queued, noticed and timed out
- [ ] Test: the shell exits and the rescue acts a full grace period later
- [ ] Test: a shell that outlives the task's expiry ends in a timeout notice naming it
- [ ] **Control:** a build from a copy with Phase 2's question removed re-queues and times out
      the agent with the live shell — the 2026-12-04 outcome
- [ ] Coverage floor; run it and `scripts/test-idle-rescue-live-work.sh`, and record the counts
      here

## Out of scope

- The re-queue that never reaches the agent (the unfiled defect MUX-240's script pins).
- Repairing how a progress note is sent — Decision 3 records it; its repair is its own spec.
- Codex and OpenCode agents: their idle reading is a constant, and they run no Claude background
  shell.
- A frozen agent — MUX-241.

## Status

**Backlog — unparked 2026-12-04 on the user's decision.** 0/30, not started.

Parked at filing the same day by plan on Decision 1, the signal. The user chose the process tree.
Decisions 2 and 3 stand on plan's proposals, unconfirmed.
