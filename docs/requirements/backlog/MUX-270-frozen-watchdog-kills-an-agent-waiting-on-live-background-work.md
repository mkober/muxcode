# MUX-270: The Frozen-Agent Watchdog Kills an Agent That Is Waiting on Its Own Live Background Work

**Tracking:** [mkober/muxcode#331](https://github.com/mkober/muxcode/issues/331)

A Claude agent that starts a long command as a background shell and waits for it shows a static
pane while owing a request. The frozen-agent watchdog reads that as a frozen TUI, kills the agent
and resumes it. The command dies with it, the request's result is lost or late, and one of the
role's two restarts per hour is spent on a healthy agent.

## Context

### Origin

User report, 2026-12-21, typed to edit and relayed to plan. The rows below are from
`muxcode lifecycle show muxcode`, read by plan.

### What was seen

Session `muxcode`, during run `1797878419-55-defect-backlog-loop-45e573e3`, the fix pass of
[MUX-262](../completed/MUX-262-notification-text-runs-as-a-shell-command.md). The run's worker
`spawn-51e4fc20` sent the run agent request `1797910500-spawn-51e4fc20-bd4b0aac`, an integration
script. The run agent started it as a background shell and waited.

| Time | Row |
|------|-----|
| 22:45:01 | `task-timeout`: "expired in-flight — run was still waiting on its live background work: shell pid 59959" |
| 22:45:06 | `chain-withheld`: the call had not finished when its hook fired (background task `b41g262xo`) |
| 22:54:51 | `frozen-agent-detected`: "run: attempt 1/2 this hour; pane static 5m 6s while active; unread []; unanswered [1797910500-spawn-51e4fc20-bd4b0aac]; last line "⏵⏵ bypass permissions on · 2 shells · ↓ to manage"" |
| 22:54:51 | `agent-kill`: run, pid 65857 |
| 22:54:52 | `agent-killed` on SIGTERM; `agent-resume` (source=pane); `agent-relaunch … --resume` |
| 22:54:53 | `frozen-agent-restarted` |
| 22:55:01 | `chain-withheld`: the resumed agent started the script again (background task `b8lp4lg2e`) |

- Nine minutes before the kill, the daemon had itself logged that the agent was waiting on live
  background work and named the pid.
- The pane's last line, quoted in the watchdog's own evidence, said "2 shells".
- The agent was not frozen. It was resumed and ran the script a second time from the start.

### Why it happens

- The frozen-agent watchdog ([MUX-241](../completed/MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md),
  `daemon/frozen.go`) calls an agent frozen when it is alive, reads as active, owes a request and
  its pane has been static for `MUXCODE_FROZEN_AGENT_SECS` (300).
- A Claude agent waiting on a background shell matches all four.
- The idle-task rescue already knows the difference: it consults `bus.LiveBackgroundWork`
  ([MUX-240](../completed/MUX-240-idle-task-rescue-acts-on-a-role-with-live-background-work.md),
  [MUX-253](../completed/MUX-253-idle-rescue-times-out-an-agent-waiting-on-a-background-shell.md)),
  which is what produced the 22:45:01 row. `daemon/frozen.go` does not call it.
- So two watchdogs looked at the same agent ten minutes apart and reached opposite conclusions.

## Requirements

### Decisions for the user

| # | Question | Options |
|---|----------|---------|
| D1 | Whether live background work holds the watchdog off without limit | No limit while the work is live · a ceiling (for example 30 or 60 minutes), after which edit is alerted and nothing is killed · a ceiling after which the agent is restarted |
| D2 | Whether the hold-off is logged | One row per episode naming the work · no row |

### Acceptance criteria

- [ ] An agent that owns live background work is not treated as frozen, however long its pane is static
- [ ] Live background work is proved the way the idle rescue proves it — `bus.LiveBackgroundWork`: a running `muxcode proc`, a spawn worker, or for Claude a background shell under its `claude` process other than its inbox listener. One definition, not a second copy
- [ ] An agent with a static pane, owing a request and owning no live background work is still detected and restarted as today; MUX-241's behaviour and limits are unchanged
- [ ] The inbox listener alone is not live work: an agent whose only background shell is its listener is still detected
- [ ] A process tree that cannot be read falls back to today's behaviour, logged once
- [ ] A held-off detection spends none of the role's restarts for the hour
- [ ] When the work ends and the pane stays static, the static timer counts from the end of the work, not from before it
- [ ] Any ceiling behaves as D1 chooses, and a hold-off is logged as D2 chooses
- [ ] `muxcode diagnose <role>` shows a static pane with live background work as a long job, not as a frozen agent

### Technical approach

1. In `checkFrozenAgentsAt`, before a role is counted frozen, ask `liveWorkFn` (already the
   daemon's seam over `bus.LiveBackgroundWorkDetail`). Live work resets or suspends the role's
   static timer.
2. An unreadable process tree returns the probe's error; treat it as "no live work known" and log
   it once per role, as the idle rescue does.
3. A hold-off row, `frozen-agent-held`, once per episode, naming the work (D2).
4. `diagnose` already reads `LiveWork`; make its frozen finding agree with the watchdog.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/daemon/frozen.go` | `checkFrozenAgentsAt`, `frozenWatched`, `frozenEvidence` |
| `tools/muxcode/daemon/daemon.go` | `liveWorkFn`, the idle rescue's use of it |
| `tools/muxcode/bus/live_work.go` | `LiveBackgroundWork`, `LiveBackgroundWorkDetail` |
| `tools/muxcode/bus/diagnose.go` | The frozen finding |
| `scripts/test-frozen-agent-recovery.sh` | MUX-241's script; extended here |
| `docs/architecture.md`, `CLAUDE.md` | The frozen-agent watchdog's rule |

### Related

- [MUX-241](../completed/MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md) — the watchdog
- [MUX-240](../completed/MUX-240-idle-task-rescue-acts-on-a-role-with-live-background-work.md), [MUX-253](../completed/MUX-253-idle-rescue-times-out-an-agent-waiting-on-a-background-shell.md) — `LiveBackgroundWork`
- [MUX-267](./MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) — a worker whose request is lost mid-run has no way to say so

## Implementation

### Phase 1: Reproduce

- [ ] With a stand-in Claude agent owing a request and a background child running, hold its pane static past the threshold → record that the watchdog kills it
- [ ] Record what `LiveBackgroundWork` returns for that agent at the moment of the kill
- [ ] Record what happens to the background child and to the in-flight request when the agent is killed and resumed
- [ ] Record the user's answers to D1 and D2 here

### Phase 2: Consult live work

- [ ] `checkFrozenAgentsAt` does not count a role with live background work as frozen
- [ ] The static timer restarts when the work ends
- [ ] An unreadable process tree falls back to today's behaviour, logged once per role
- [ ] No restart is counted for a held-off role
- [ ] Unit test with a stubbed `liveWorkFn`: live work holds off; none is detected; unreadable falls back
- [ ] `muxcode:control` — with no live work, the existing detection test still fires

### Phase 3: Ceiling, logging and diagnose

- [ ] The ceiling, if any, behaves as D1 chooses
- [ ] A hold-off is logged as D2 chooses, once per episode
- [ ] `diagnose` reports a static pane with live work as a long job

### Phase 4: Docs

- [ ] `docs/architecture.md` and the frozen-agent line in `CLAUDE.md` state the rule (via plan)

### Phase 5: Integration test

- [ ] Extend `scripts/test-frozen-agent-recovery.sh`, raising its coverage floor and updating its entry in `docs/integration-tests.md` (via plan)
- [ ] A stand-in agent owing a request, pane static past the threshold, a background child running → not killed, no `frozen-agent-detected` row, the child still running, the restart count unchanged
- [ ] The child exits and the pane stays static past the threshold again → the watchdog detects and restarts it
- [ ] Negative control: the same stand-in with no background child → killed and relaunched as today
- [ ] Negative control: the same stand-in whose only background shell is its inbox listener → killed and relaunched
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] In a live session, a run agent waiting more than five minutes on a background script is not restarted

## Status

Backlog
