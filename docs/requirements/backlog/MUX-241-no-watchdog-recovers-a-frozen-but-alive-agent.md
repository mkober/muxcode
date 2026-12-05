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

- [ ] A force-kill primitive (`muxcode kill <role>`, or `reload --force-kill`) terminates the
      agent's OS process (TERM, then KILL) so the daemon's restart road takes over; it works on a
      pane that ignores keystrokes
- [ ] The primitive refuses, or asks for `--force`, on a pane `AgentIsWorking` reads as working
- [ ] `edit` is never restarted or killed automatically
- [ ] A frozen-but-alive agent is detected by the decided signal: it passes `IsAgentAlive`, its
      pane content is static while it reads as active, and it holds an unread or unanswered inbox
      message — all three, continuously, for 5 minutes
- [ ] On detection the watchdog recovers it with no manual step: the process is killed and the
      agent is relaunched resume-first
- [ ] At most 2 automatic attempts per agent per hour; a third freeze inside the hour is not
      restarted — the watchdog stops and sends edit one alert carrying the evidence
- [ ] **Negative control:** a healthy agent in a long turn is never killed by the watchdog
- [ ] **Negative control:** a static pane with no unread or unanswered message is left alone
- [ ] After a recovery the daemon confirms the relaunched agent consumed its pending inbox, and
      re-wakes or alerts if it did not
- [ ] "1 shell still running" is reconciled against real processes, so a stale indicator is not
      read as a live hang
- [ ] `muxcode diagnose` names the force-kill road for a frozen agent, not a send-keys restart
- [ ] Every automatic action writes a lifecycle row naming the role, the signal and the evidence
- [ ] The hook guard warns, and does not deny, on a blocking foreground command (`--watch`,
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

- [ ] Build a stand-in frozen agent: a process that holds the pane, ignores input and keeps its
      argv — and record whether it is a fair model of the incident
- [ ] Against it, record what each existing road does: the health restart, the stuck-provider
      reload, `deliver --force`, `reload`, `resume --force`, `diagnose`
- [ ] Record whether the post-restart wake gap (item 6) still exists
- [ ] Record how long a static pane must be read before it counts (N), and whether the decided
      signal can be read for each provider — a pane reading is not available for every one

### Phase 2: Decide

- [x] The user settles the open decisions above with Phase 1's record in hand; criteria and the
      phases below are rewritten to them — settled 2026-12-04, ahead of Phase 1, and the criteria
      and Phases 4 and 5 rewritten the same day. If Phase 1's record contradicts a decision, it
      goes back to the user; nothing is built against it

### Phase 3: The force-kill primitive

- [ ] Implement the command; refuse on a working pane without `--force`; lifecycle row
- [ ] Unit tests: kills by pid, escalates TERM to KILL, refuses a working pane, never targets a pid
      it cannot prove is the role's agent

### Phase 4: The watchdog

- [ ] Detection: pane content static while the agent reads as active, with an unread or
      unanswered inbox message, held for 5 minutes
- [ ] Response: kill the process through Phase 3's primitive and relaunch resume-first; `edit` is
      excluded
- [ ] The cap: at most 2 attempts per agent per hour, then stop and alert edit once with the
      evidence
- [ ] Verify the relaunched agent drained its inbox
- [ ] Reconcile the stale-shell indicator in `diagnose`; update its remediation text
- [ ] The hook guard's warning for a blocking foreground command in a non-watch pane
- [ ] Unit tests: detection; the negative controls for a long turn and for a static pane with
      nothing waiting; `edit` excluded; the third freeze in an hour alerts and does not restart;
      the guard warns and does not deny

### Phase 5: Integration test

- [ ] Create `scripts/test-frozen-agent-recovery.sh` — muxcode and a frozen-agent stub built from
      the tree, a scratch daemon on a private tmux server (`scripts/lib/private-tmux.sh`)
- [ ] A frozen stub with a pending request: past the threshold it is killed and relaunched
      resume-first with no manual step, and the request is consumed by the relaunched agent. The
      script shortens the 5-minute threshold through a setting, and says so
- [ ] A stub that freezes again and again: two restarts inside the hour, then no third — one alert
      to edit carrying the evidence
- [ ] Negative control: a stub in a long, progressing turn is left alone past the threshold
- [ ] Negative control: a static stub with no unread or unanswered message is left alone
- [ ] Negative control: a frozen `edit` stub is never restarted
- [ ] `muxcode kill <role>` on the frozen stub relaunches it; on a working stub it refuses
- [ ] A blocking foreground command in a non-watch pane draws the guard's warning and still runs
- [ ] Coverage floor, and the script is named in `CLAUDE.md`'s scripts row
- [ ] Run the script and confirm all checks pass

## Status

**Backlog — unparked 2026-12-04** on the user's decisions relayed by edit: the freeze signal, the
capped automatic recovery and the guard's warning are decided (see "Decisions"). The criteria and
Phases 4 and 5 are rewritten to them. Nothing is built: the five ticked boxes are the four
decisions and Phase 2.

Earlier: **parked at filing 2026-11-24**, 0/29. Split from MUX-010 by plan on the user's decision
relayed by edit. Parked on the same decision: the freeze signal was undesigned.
