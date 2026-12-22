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

### Decisions

Decided by plan on 2026-12-22, on the user's instruction typed to plan that day: "decide the
open decisions for MUX-270 the same way" — the way of
[MUX-272](../backlog/MUX-272-loop-has-no-road-for-a-live-check-before-the-pr.md), where plan
decides a design question that has a clear best answer and records the reason. The user may
overrule either.

| # | Question | Decision | Why |
|---|----------|----------|-----|
| D1 | Whether live background work holds the watchdog off without limit | **A ceiling that alerts and never kills.** The hold itself has no limit. Once one episode of live work has held the watchdog off for `MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS` (3600; `0` turns the alert off), edit gets one `agent-live-work-long` alert naming the role, the work and how long it has run. Nothing is killed and no restart is spent | Killing an agent with live work is this defect, so a ceiling that restarts would bring it back for any job longer than the ceiling. No limit and no signal hides a background job that has hung. The watchdog cannot tell a long job from a hung one; a person can, so the ceiling tells a person |
| D2 | Whether the hold-off is logged | **One row per episode:** `frozen-agent-held`, written the first time a role that would otherwise have been detected is held off, naming the work. Not repeated until the work ends and a new episode starts | Without it the log cannot show that the watchdog saw the static pane and chose to hold; the 2026-12-21 incident was read from exactly such rows. Once per episode keeps a long job from filling the log |

### Acceptance criteria

- [x] An agent that owns live background work is not treated as frozen, however long its pane is static
- [x] Live background work is proved the way the idle rescue proves it — `bus.LiveBackgroundWork`: a running `muxcode proc`, a spawn worker, or for Claude a background shell under its `claude` process other than its inbox listener. One definition, not a second copy
- [x] An agent with a static pane, owing a request and owning no live background work is still detected and restarted as today; MUX-241's behaviour and limits are unchanged
- [x] The inbox listener alone is not live work: an agent whose only background shell is its listener is still detected
- [x] A process tree that cannot be read falls back to today's behaviour, logged once
- [x] A held-off detection spends none of the role's restarts for the hour
- [x] When the work ends and the pane stays static, the static timer counts from the end of the work, not from before it
- [x] A held-off role writes one `frozen-agent-held` row per episode, naming the work (D2)
- [x] An episode that holds the watchdog off for `MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS` (3600; `0` off) sends edit one `agent-live-work-long` alert; nothing is killed and no restart is spent (D1)
- [x] `muxcode diagnose <role>` shows a static pane with live background work as a long job, not as a frozen agent

### Technical approach

1. In `checkFrozenAgentsAt`, before a role is counted frozen, ask `liveWorkFn` (already the
   daemon's seam over `bus.LiveBackgroundWorkDetail`). Live work resets or suspends the role's
   static timer.
2. An unreadable process tree returns the probe's error; treat it as "no live work known" and log
   it once per role, as the idle rescue does.
3. A hold-off row, `frozen-agent-held`, once per episode, naming the work (D2).
4. `diagnose` already reads `LiveWork`; make its frozen finding agree with the watchdog.

### As built (2026-12-22)

From the implement and fix passes of `55-defect-backlog-loop` run
`1797878419-55-defect-backlog-loop-45e573e3`, as reported by its worker and read by plan in
`daemon/frozen.go`, `bus/live_work.go`, `bus/diagnose.go` and the script.

| Part | As built |
|------|----------|
| The check | The watchdog consults the idle rescue's definition, `bus.LiveBackgroundWorkDetail`, through one `bus.LiveWorkSnapshot` per sweep: registries and process table read once, the pane pid once per role |
| Live work found | A running `muxcode proc`, a spawn worker, or a Claude background shell other than the inbox listener resets the role's static spell: no detection, no kill, no restart counted. The threshold counts from the end of the work |
| Unreadable process tree | Falls back to the MUX-241 behaviour and writes one `frozen-agent-live-work-unknown` row per role per spell. The spell counts as reported only once the row is written (`LogLifecycleChecked`), so a failed write is retried |
| An episode | Starts the first sweep live work holds the role, and ends the first sweep it does not, or when the role goes idle, owes nothing or is no longer watched |
| Hold row (D2) | `frozen-agent-held`, once per episode, naming the work. It is written once the pane has been static for the threshold inside the episode, which is a detection the work prevented. A failed write is retried |
| Ceiling (D1) | `MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS` (3600; `0` is off; the environment first, then the config files, read once per sweep). Once an episode has been held that long, measured from its start, edit gets one `agent-live-work-long` alert naming the role, the work and the duration, and a `frozen-agent-live-work-long` row is written. Each episode's alert is queued under its own key, persisted and retried, so a full inbox delays it and a later episode never replaces it. No kill, no restart counted |
| `diagnose` | Live-work evidence at role level (`LiveWork` on the report, also when the task has expired or there is none). For an active agent with live work, the last remedy reads "A long job, not a frozen agent … let the work finish", not `muxcode kill` |
| Integration | `scripts/test-frozen-agent-recovery.sh` section H: a deploy stub running Claude's snapshot-shell Bash calls freezes with a live background shell, is held off past twice the threshold with no kill and the child alive, and is recovered once the work ends. It then restarts the daemon with a 20 s ceiling and checks one `frozen-agent-held` row naming the work, one `agent-live-work-long` alert in edit's inbox, and the agent and its child alive. Control: frozen holding only a listener-shaped shell, it is recovered. Floor 64 → 84 |

The first pass built the check without the row or the alert, because D1 and D2 were open. Both
were built in the run's second pass, after they were decided on 2026-12-22.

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
- [MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) — a worker whose request is lost mid-run has no way to say so

## Implementation

### Phase 1: Reproduce

- [x] With a stand-in Claude agent owing a request and a background child running, hold its pane static past the threshold → record that the watchdog kills it — recorded from the 2026-12-21 incident's rows under "What was seen", not re-run on the old code; section H's stand-in exercises the same path on the new code
- [x] Record what `LiveBackgroundWork` returns for that agent at the moment of the kill
- [x] Record what happens to the background child and to the in-flight request when the agent is killed and resumed
- [x] Record the user's answers to D1 and D2 here — decided by plan on the user's instruction, in "Decisions"

### Phase 2: Consult live work

- [x] `checkFrozenAgentsAt` does not count a role with live background work as frozen
- [x] The static timer restarts when the work ends
- [x] An unreadable process tree falls back to today's behaviour, logged once per role
- [x] No restart is counted for a held-off role
- [x] Unit test with a stubbed `liveWorkFn`: live work holds off; none is detected; unreadable falls back
- [x] `muxcode:control` — with no live work, the existing detection test still fires

### Phase 3: Ceiling, logging and diagnose

- [x] After `MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS` (3600; `0` off) of one episode's hold, edit gets one `agent-live-work-long` alert naming the role, the work and its duration; the agent is not killed and no restart is counted
- [x] The alert is sent once per episode, and is queued and retried like the watchdog's other alerts, so a full inbox does not lose it
- [x] `frozen-agent-held` is written once per episode, naming the work; a new episode after the work ends writes a new row
- [x] Unit tests: one row and one alert per episode; `0` sends no alert; a second episode gets its own
- [x] `muxcode:control` — a hold shorter than the ceiling sends no alert
- [x] `diagnose` reports a static pane with live work as a long job

### Phase 4: Docs

- [x] `docs/architecture.md` and the frozen-agent line in `CLAUDE.md` state the rule (via plan)

### Phase 5: Integration test

- [x] Extend `scripts/test-frozen-agent-recovery.sh`, raising its coverage floor and updating its entry in `docs/integration-tests.md` (via plan)
- [x] A stand-in agent owing a request, pane static past the threshold, a background child running → not killed, no `frozen-agent-detected` row, the child still running, the restart count unchanged
- [x] The child exits and the pane stays static past the threshold again → the watchdog detects and restarts it
- [x] With the ceiling set to a few seconds, the held-off stand-in → one `frozen-agent-held` row, one `agent-live-work-long` alert in edit's inbox, the agent and its child still alive
- [x] Negative control: the same stand-in with no background child → killed and relaunched as today
- [x] Negative control: the same stand-in whose only background shell is its inbox listener → killed and relaunched
- [x] Run the script through the run agent → every check passes — 84 passed, 0 failed, floor 84 (run task `1797920271-spawn-7be9f061-4ff307ab`)

### Post-merge

- [ ] In a live session, a run agent waiting more than five minutes on a background script is not restarted

## Status

Complete (1 post-merge open)

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-270-frozen-watchdog-kills-an-agent-waiting-on-live-background-work | 23m | 2026-12-22 01:26 |
