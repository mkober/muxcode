# MUX-241: No Watchdog Recovers a Frozen-but-Alive Agent

**Tracking:** [mkober/muxcode#255](https://github.com/mkober/muxcode/issues/255)

**Split from:** [MUX-010](../completed/MUX-010-delegation-message-hygiene.md) on the user's decision of
2026-11-24, relayed by edit. This is MUX-010's primary goal, moved whole. Parked at filing because
the signal that tells a frozen agent from a busy one was undesigned; **unparked 2026-12-04**, when
the user decided it.

An agent whose TUI has hung — the process alive, every keystroke ignored — is invisible to every
recovery road muxcode has. The daemon restarts only a **dead** agent; `reload`, `GracefulStop` and
`RestartLocalAgent` recover by `tmux send-keys`, which a frozen pane ignores; `agent-health
--stop/--start` toggles a marker file. The remedy is a human finding the pid and running `kill`.

## Context

### Origin — observed incident

In the `is-service-providers-gateway` subsession the commit agent stopped receiving messages for
about 8.5 minutes. `muxcode diagnose commit` reported `active-with-stale-messages`. In order:

1. **Wedged active.** A "watch the PR checks to completion" request had run `gh pr checks --watch`
   in the commit agent's own pane. The pane showed "1 shell still running" and stayed active; the
   daemon delivers only to idle agents, so seven chain messages piled up unnotified.
2. **The indicator was stale.** No live `gh` process existed. "Find and kill the hung child" was a
   dead end.
3. **Frozen TUI.** Queued text sat unsent in the input box. `Escape`, `Ctrl-U` and `Ctrl-C` sent by
   `tmux send-keys` had no effect.
4. **Every muxcode recovery road failed**, each for the reason above.
5. **Resolution: `kill -TERM` on the agent's own process.** The now-dead process tripped the
   daemon's restart; the inbox, on disk, survived.
6. **Post-restart wake gap.** The fresh agent sat idle without running its startup inbox check, and
   the pending request waited for a manual wake.

### What has changed since this was written

Read by plan from `CLAUDE.md` on 2026-11-24, not re-verified against a frozen agent — nobody has
one to test with:

| Then | Now |
|------|-----|
| No documented recovery for a frozen TUI | `CLAUDE.md` "Keep agents deliverable": kill the OS process (`-TERM`, then `-KILL`) and let the daemon restart it — still by hand |
| Respawn discarded the conversation | Health restarts are resume-first (MUX-139) |
| A respawned agent could sit on its inbox | `checkIdleAgents` wakes idle agents holding requests; receipts and `checkPollHealth` re-drive a delivery gap; `diagnose` reports `consumed-unanswered` (MUX-232) |
| `diagnose` on Codex/OpenCode misread a constant `IsIdle` | `wake-blocked-by-task` (MUX-192) |
| A stuck provider was left alone | The stuck-provider reload watchdog (`bus/stuck.go`, cap 3 per role) — whether it sees a frozen Claude TUI is this spec's Phase 1 question |

So item 6 may already be closed and item 4 partly; Phase 1 says which.

## Decisions (user, 2026-12-04)

Typed by the user to edit and relayed to plan. These were the four open decisions this spec was
parked on; each box is ticked as decided, not as built.

- [x] **The freeze signal.** How the watchdog tells *frozen* from *legitimately busy* (a long turn
      still making progress). **Decided:** the pane's content is static for N seconds while the
      agent reads as active, **and** the agent holds an unread or unanswered inbox message. Both
      must hold: a static pane with nothing waiting is not a freeze. (The other candidates from
      MUX-010 — an unanswered liveness nudge, no token output for N s — are not used.)
- [x] **Aggressiveness.** **Decided:** frozen for 5 minutes, then a resume-first restart. At most
      2 attempts per agent per hour. After that the watchdog stops and alerts edit with the
      evidence
- [x] **Whether an automatic kill is wanted at all.** **Decided:** yes — recovery is automatic,
      within the cap above. **`edit` is never restarted automatically**
- [x] **Blocking foreground commands** (`--watch`, `tail -f` in a non-watch pane). **Decided:** the
      hook guard **warns** and lets the command run, pointing at the watch agent or a background
      `muxcode proc`. It does not deny

**One value the decisions leave to Phase 1:** N, how long the pane must be static before it
counts toward a freeze. Plan reads the decision as one clock — the signal must hold continuously
for 5 minutes before the restart — and has written the criteria that way. If a shorter N is
wanted for first detection, with the restart at 5 minutes, that is a correction for the user to
make.

**What the decisions do not change:** `AgentIsWorking` still protects a working pane (MUX-171).
A pane showing a live turn is not static, so the signal cannot fire on it; the negative control
below is what proves that.

## Requirements

### Acceptance criteria

Restated 2026-12-04 to the user's decisions. They were first written from MUX-010's as
provisional.

- [x] A force-kill primitive (`muxcode kill <role>`, or `reload --force-kill`) terminates the
      agent's OS process (TERM, then KILL) so the daemon's restart road takes over; it works on a
      pane that ignores keystrokes
- [x] The primitive refuses, or asks for `--force`, on a pane `AgentIsWorking` reads as working
- [x] `edit` is never restarted or killed automatically
- [x] A frozen-but-alive agent is detected by the decided signal: it passes `IsAgentAlive`, its
      pane content is static while it reads as active, and it holds an unread or unanswered inbox
      message — all three, continuously, for 5 minutes
- [x] On detection the watchdog recovers it with no manual step: the process is killed and the
      agent is relaunched resume-first
- [x] At most 2 automatic attempts per agent per hour; a third freeze inside the hour is not
      restarted — the watchdog stops and sends edit one alert carrying the evidence
- [x] **Negative control:** a healthy agent in a long turn is never killed by the watchdog
- [x] **Negative control:** a static pane with no unread or unanswered message is left alone
- [x] After a recovery the daemon confirms the relaunched agent consumed its pending inbox, and
      re-wakes or alerts if it did not
- [x] "1 shell still running" is reconciled against real processes, so a stale indicator is not
      read as a live hang
- [x] `muxcode diagnose` names the force-kill road for a frozen agent, not a send-keys restart
- [x] Every automatic action writes a lifecycle row naming the role, the signal and the evidence
- [x] The hook guard warns, and does not deny, on a blocking foreground command (`--watch`,
      `tail -f`) in a non-watch pane, naming the watch agent and a background `muxcode proc`; in
      the watch agent's pane it says nothing

### Key files

| File | Purpose / change |
|------|------------------|
| `tools/muxcode/daemon/daemon.go` | Health loop — the watchdog |
| `tools/muxcode/bus/agent_health.go`, `bus/health.go` | `IsAgentAlive` is not enough; the kill road |
| `tools/muxcode/bus/stuck.go` | The existing stuck-provider reload — extend or leave |
| `tools/muxcode/bus/diagnose.go` | Stale-indicator reconciliation, remediation text |
| `tools/muxcode/cmd/` | The force-kill command |
| `docs/architecture.md`, `docs/agent-bus.md`, `CLAUDE.md` | Watchdog list, the command, "Keep agents deliverable" |

## Implementation

### Phase 1: Measure what exists

- [x] Build a stand-in frozen agent: a process that holds the pane, ignores input and keeps its
      argv — and record whether it is a fair model of the incident
- [x] Against it, record what each existing road does: the health restart, the stuck-provider
      reload, `deliver --force`, `reload`, `resume --force`, `diagnose`
- [x] Record whether the post-restart wake gap (item 6) still exists — partly closed; see the
      record
- [x] Record how long a static pane must be read before it counts (N), and whether the decided
      signal can be read for each provider — a pane reading is not available for every one

#### Phase 1 record

Recorded 2026-12-05 by plan from the implementing worker's handoff (graph run
`1796446322-55-defect-backlog-loop-fb14aff2`, node `implement`). The measurements are the
worker's, taken by section B of `scripts/test-frozen-agent-recovery.sh` with the watchdog off.
Plan read the script, `daemon/frozen.go`, `bus/kill.go` and `bus/blocking_guard.go` and found
them to match this account; plan did not run the script.

**The stand-in.** `scripts/fixtures/claude-stub` with `CLAUDE_STUB_FREEZE_FILE`:

| Property | The stub |
|----------|----------|
| What the pane shows | One static working-spinner frame |
| Input | tty set `-echo -isig`, so keystrokes neither show nor signal; typed lines are swallowed. With the file holding `2` it also ignores SIGTERM |
| Inbox | Its listener is stopped |
| Process | The pane shell's child, keeping the launcher's `claude` argv |

It is a fair model of the incident as observed: the incident's pane read as active — `diagnose`
gave `active-with-stale-messages`, which requires a pane that is not idle — so the decided
signal does not contradict it. **Not modelled:** whatever inside the real TUI caused the hang.
Nobody has a real frozen TUI to test against, so every result below is about the stand-in.

**What each existing road does to it.**

| Road | Result |
|------|--------|
| Health restart (the agent-health sweep) | No restart. A frozen pane reads as alive — no shell prompt, a spinner present — and the sweep restarts dead panes only |
| Stuck-provider reload | Nothing for Claude. `checkStuckProviders` watches pane-evidence providers only, which Claude is not |
| `deliver --force` | Types into the pane. The request stays unread; the same process remains |
| `reload`, `resume --force` | Both stop through `GracefulStop`, which types `/exit` and fails with "did not exit after 12 seconds". The frozen process and the unread request remain |
| `diagnose` | Once the oldest message is 60 s old it reports `active-with-stale-messages`. Before that it reports no issue. Its last remedy now names `muxcode kill <role>` for Claude; it used to be a send-keys restart |

Every existing road types into the pane and none signals the process. That is why only a
process kill reaches a frozen TUI.

**The post-restart wake gap (item 6): partly closed.**

| Request state when the agent froze | After the relaunch |
|------------------------------------|--------------------|
| Unread | Survives, and the relaunched listener consumes it. The watchdog's drain check re-wakes once if it does not, then alerts edit |
| Consumed, not answered | Cleared at launch (`inflight-task-cleared consumed=yes`) and not delivered again. **Still open** — existing launch behaviour, not changed by this spec |

**N, and which providers.**

- **N is one 5-minute clock**, as plan read the decision: `MUXCODE_FROZEN_AGENT_SECS`, default
  300, `0` to turn the watchdog off. The visible pane is sampled every tenth of the threshold,
  at most every 30 s, and any change restarts the clock.
- **Claude only.** The signal needs an idle probe that can be trusted and the recovery needs
  resume. Codex's and OpenCode's idle probes are not trusted for this and neither can resume,
  so they are not watched. A frozen Codex or OpenCode agent is still recovered by hand.

**A finding made while building.** A frozen TUI's last frame is often a spinner, so
`muxcode kill` cannot refuse on a spinner alone. It refuses only a spinner still moving after
2 s — a live turn — and not a static one.

**Bearing on the decisions.** Nothing here contradicts one. Two things go beyond them and are
the user's to accept or change: the watchdog covers Claude only, and a request the frozen agent
had consumed but not answered is not re-delivered after the restart.

### Phase 2: Decide

- [x] The user settles the open decisions above with Phase 1's record in hand; criteria and the
      phases below are rewritten to them — settled 2026-12-04, ahead of Phase 1, and the criteria
      and Phases 4 and 5 rewritten the same day. If Phase 1's record contradicts a decision, it
      goes back to the user; nothing is built against it

### Phase 3: The force-kill primitive

- [x] Implement the command; refuse on a working pane without `--force`; lifecycle row
- [x] Unit tests: kills by pid, escalates TERM to KILL, refuses a working pane, never targets a pid
      it cannot prove is the role's agent

### Phase 4: The watchdog

- [x] Detection: pane content static while the agent reads as active, with an unread or
      unanswered inbox message, held for 5 minutes
- [x] Response: kill the process through Phase 3's primitive and relaunch resume-first; `edit` is
      excluded
- [x] The cap: at most 2 attempts per agent per hour, then stop and alert edit once with the
      evidence
- [x] Verify the relaunched agent drained its inbox
- [x] Reconcile the stale-shell indicator in `diagnose`; update its remediation text
- [x] The hook guard's warning for a blocking foreground command in a non-watch pane
- [x] Unit tests: detection; the negative controls for a long turn and for a static pane with
      nothing waiting; `edit` excluded; the third freeze in an hour alerts and does not restart;
      the guard warns and does not deny

### Phase 5: Integration test

- [x] Create `scripts/test-frozen-agent-recovery.sh` — muxcode and a frozen-agent stub built from
      the tree, a scratch daemon on a private tmux server (`scripts/lib/private-tmux.sh`)
- [x] A frozen stub with a pending request: past the threshold it is killed and relaunched
      resume-first with no manual step, and the request is consumed by the relaunched agent. The
      script shortens the 5-minute threshold through a setting, and says so
- [x] A stub that freezes again and again: two restarts inside the hour, then no third — one alert
      to edit carrying the evidence
- [x] Negative control: a stub in a long, progressing turn is left alone past the threshold
- [x] Negative control: a static stub with no unread or unanswered message is left alone
- [x] Negative control: a frozen `edit` stub is never restarted
- [x] `muxcode kill <role>` on the frozen stub relaunches it; on a working stub it refuses
- [x] A blocking foreground command in a non-watch pane draws the guard's warning and still runs
- [x] Coverage floor, and the script has its entry in `docs/integration-tests.md` (written by
      plan) — `CLAUDE.md` no longer lists scripts one by one
- [x] Run the script and confirm all checks pass

## Verification (2026-12-05)

Recorded by plan at `verify-spec`, graph run `1796446322-55-defect-backlog-loop-fb14aff2`. Plan
read the code, the tests and the agents' history rows; it ran none of them.

| Evidence | Result |
|----------|--------|
| `bash scripts/test-frozen-agent-recovery.sh`, through the run agent, after the review fixes | 64 passed, 0 failed, floor 64, exit 0. No tmux process, work dir or checkout change left behind |
| `./test.sh`, the test agent | Both modules passed |
| Review, final pass | 0 must-fix, 0 should-fix, 0 nits |

What each group of boxes rests on:

| Boxes | Rest on |
|-------|---------|
| The kill primitive (criteria 1–2, Phase 3) | `bus/kill.go`, `cmd/kill.go`; `TestTerminateAgent_*` (TERM enough, escalates to KILL, no KILL for a reused pid), `TestKillAgent_WorkingPaneNeedsForce`, `TestKillAgent_RefusesWhatItCannotProve`, `TestAgentProcessUnder_*`; script section F |
| Detection and recovery (criteria 4–5, Phase 4) | `daemon/frozen.go`; `TestFrozenAgent_RecoveredAtTheThreshold`, `…ConsumedUnansweredCounts`; script section C |
| The cap and the alert (criterion 6) | `TestFrozenAgent_ThirdFreezeInAnHourAlertsOnce`, `…CapSurvivesADaemonRestart`; script section D |
| `edit` never touched (criterion 3) | `TestFrozenAgent_EditIsNeverRestarted`; script section E |
| The negative controls (long turn; static pane with nothing owed) | `TestFrozenAgent_LongTurnIsLeftAlone`, `…StaticPaneWithNothingOwedOrIdleIsLeftAlone`; script section E, held through C and D |
| The drain check | `TestFrozenAgent_DrainCheckRewakesThenAlerts`; script section C (`frozen-agent-drained`) |
| The stale shell indicator | `TestPaneShellIndicator`, `TestReconcileShellIndicator` — unit tests only; the script does not exercise it |
| `diagnose` names the kill road | `TestWedgedRemedy_NamesTheKillRoadForClaude`; script section B |
| A lifecycle row for every automatic action | The rows read in sections C and D; listed in `docs/agent-bus.md` |
| The guard's warning | `bus/blocking_guard.go`; `TestBlockingForegroundWarning_*`, `TestFormatGuardWarn_CarriesNoDecision`; script section G |
| Phase 5 | The script itself, its floor, and its entry in `docs/integration-tests.md` |

**Added by review, beyond the spec's steps.** The cap is persisted and fails closed
(`frozen-attempts.json`; an attempt that cannot be written, or a state file that cannot be read,
withholds recovery); alerts to edit are queued, persisted and retried; the two settings are read
from the config files as well as the environment; and the guard's warning is scrubbed. Each is
in `docs/architecture.md`, with unit tests in `daemon/frozen_test.go`.

**After close-out, from PR #305's review.** Recorded 2026-12-05 from the worker's handoff; plan
read each change in `daemon/frozen.go`, `bus/kill.go` and `bus/inbox.go`, and read no run made
after them. The script's floor is unchanged at 64.

- The daemon's recovery no longer forces the kill, so an agent that resumed a live turn between
  detection and recovery is not killed (`frozen-agent-recovery-refused`).
- The process table is re-read before SIGTERM; a pid that exited or was replaced is not
  signalled, and an unreadable table is never taken as proof of exit.
- The resume fallback no longer reads the process's argv. The launcher writes a launch record
  (`<bus dir>/launch/<role>.json`, the pid and the resumed session), and a kill with no exit
  banner resumes only when that record names the very process it killed
  (`source=launch-record`).
- `MUXCODE_AUTO_RESUME_DISABLE=1` makes the daemon's recovery relaunch fresh.
- A consumed request whose task timed out still counts as owed for an hour after its send; one
  a relaunch cleared or withdrew, or a graph cancel withdrew, does not (`withdrawn` on the
  task).
- An unreadable inbox or task list is an error, never "nothing owed".

**Limits, stated so the ticks are not read as more than they are.**

- Every result is against the claude-stub's freeze mode. No real frozen TUI was available.
- The integration script shortens the 5-minute threshold to 12 s through
  `MUXCODE_FROZEN_AGENT_SECS`; the 300 s default is exercised by unit tests only.
- Claude only. A frozen Codex or OpenCode agent is neither detected nor killed by this work.
- A request the frozen agent had consumed and not answered is not delivered again after the
  restart (see the Phase 1 record). The criterion "confirms the relaunched agent consumed its
  pending inbox" is met for unread requests.

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent | 40m | 2026-12-05 01:29 |

## Status

**Complete** — closed out 2026-12-05 at 41/41 by `55-defect-backlog-loop` run
`1796446322-55-defect-backlog-loop-fb14aff2` and moved to `completed/`. A frozen Claude agent is
recovered by the daemon's watchdog or by `muxcode kill`; the limits are listed under
"Verification".

Activated 2026-12-05 by `55-defect-backlog-loop` run
`1796446322-55-defect-backlog-loop-fb14aff2` (Defects rank 2; rank 1, MUX-122, is parked) and
moved to `drafts/`. Phase 1's record was written first (9/41), then Phases 3 to 5 were
built and verified the same day.

**Unparked 2026-12-04** on the user's decisions relayed by edit: the freeze signal, the
capped automatic recovery and the guard's warning are decided (see "Decisions"). The criteria and
Phases 4 and 5 are rewritten to them. Nothing is built: the five ticked boxes are the four
decisions and Phase 2.

Earlier: **parked at filing 2026-11-24**, 0/29. Split from MUX-010 by plan on the user's decision
relayed by edit. Parked on the same decision: the freeze signal was undesigned.
