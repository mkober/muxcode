# MUX-240: Idle-Task Rescue Re-Queues and Times Out a Task Whose Role Still Has Live Background Work

**Tracking:** [mkober/muxcode#254](https://github.com/mkober/muxcode/issues/254)

**Split from:** [MUX-112](./MUX-112-idle-task-rescue-closes-live-work.md), closed as
overtaken 2026-11-24. This is the part of it that never shipped.

MUX-112's headline harm is gone: the rescue no longer answers for the agent. Since MUX-182 (defect
4b) its second phase sends the requester an `event:no-answer` notice and times the task out
(`bus.TimeoutTask`), a late real reply still completes the task, graph dispatches are exempt
(`bus.GraphOwnsTask`), and `run` is excluded by default (`idleRescueExcluded`,
`MUXCODE_IDLE_RESCUE_EXCLUDE`).

What `checkIdleTaskCompletionAt` (`daemon/daemon.go`) still does not ask is MUX-112's first
criterion: whether the idle role owns live background work. A role at its prompt with a running
`muxcode proc` or spawn is re-queued its own request after one grace period — a second copy of work
it is already doing — and after a second its requester is told it never answered. The notice also
carries the last 50 pane lines whatever they show, including a dead pane's login banner.

## Decisions (user, 2026-11-24)

Relayed by edit:

- Gate the re-queue and the notice on "the role owns a live proc or spawn". A declined rescue writes
  an `idle-task-rescue-declined` row.
- Skip the notice when the pane shows a dead-pane banner.
- `run` stays excluded by default.

## Requirements

### Acceptance criteria

- [x] An idle role holding an in-flight task and owning a live proc or spawn is neither re-queued
      nor timed out by the idle rescue while that work runs
- [x] Each task declined this way writes one `idle-task-rescue-declined` row naming the task, the
      role and the proc or spawn — once per task per episode, not once per 10 s check
- [x] When the work ends and the role is still idle and unanswered, the rescue proceeds as today
      from a fresh grace period
- [x] A pane showing a dead-pane banner produces no `no-answer` notice from this road; the role's
      death is the agent-health road's to report
- [x] `run` is still excluded by default, and `MUXCODE_IDLE_RESCUE_EXCLUDE` still overrides the list
- [x] Negative control: an idle role with no live proc or spawn is re-queued once and then noticed
      and timed out exactly as today, so a rescue that never fires cannot pass
- [x] The task's own timeout still bounds a declined task

### Technical approach

- Ask the question the pre-commit safeguard already asks: `RefreshProcStatus()` /
  `CheckProcAlive()` (`bus/proc.go`) and the spawn registry (`bus/spawn.go`), by owner role.
- The dead-pane read reuses what `checkNonHookTasks` and the agent-health road use
  (`PaneResumeID` / the exit-banner detection) — no second definition of "dead".
- The declined row is deduplicated in daemon memory per task id, cleared when the task leaves
  in-flight.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/daemon/daemon.go` | `checkIdleTaskCompletionAt`, `idleRescueExcluded` |
| `tools/muxcode/bus/proc.go` | Live procs by owner |
| `tools/muxcode/bus/spawn.go` | Live spawns by owner |
| `docs/architecture.md` | The idle-rescue paragraph names the gate and the new row |

## Implementation

### Phase 1: Pin

- [x] Daemon test, tmux-free through the `agentIdleFn` seam: an idle role with an in-flight task
      and a live proc is re-queued today — record the row it writes — `idle-task-retry`
- [x] Record whether a spawn can back a non-graph task at all; if it cannot, say so here and drop
      "or spawn" from the gate rather than build an unreachable branch — **it can**; "or spawn"
      stays

### Results for Phase 1

Recorded 2026-11-29 from the worker's findings. Plan read `SpawnEntry` in `bus/spawn.go` and the
skips of `checkIdleTaskCompletionAt` in `daemon/daemon.go`; the test is as reported and is
checked at `verify-spec`, where its step is ticked.

**The rescue as it stands, re-read.** `checkIdleTaskCompletionAt` skips a task when:

| Skip | Why |
|------|-----|
| The role's provider is on the scrape road (`PaneIsEvidence`) | Another road handles it |
| The role is excluded (`idleRescueExcluded` — `run` by default) | By configuration |
| A graph run owns the task (`GraphOwnsTask`) | The executor supervises it |
| The task is under 10 s old | Too young to judge |
| The pane is active | The agent is working |

Nothing in it reads the proc entries, `CheckProcAlive` or the spawn registry. The `no-answer`
notice carries the last 50 pane lines whatever they show; there is no dead-pane check. The grace
period, `idleTaskGracePeriod`, is 30 s.

**The pin** (`tools/muxcode/daemon/idle_rescue_live_work_test.go`,
`TestIdleRescueActsOnRoleWithLiveProc`), tmux-free through the `agentIdleFn` seam. Build holds
an in-flight task from edit and owns a running proc whose entry carries the test process's own
pid, so `CheckProcAlive` reads it as live with nothing started; a precondition asserts that.
Driven through two grace periods, it pins today's behaviour:

| After | What happens today |
|-------|--------------------|
| The first grace period | One `idle-task-retry` row — "`<role>` idle with unresponded task `<action>` from `<requester>` — re-queuing (idle Ns)" — and the request re-queued |
| The second | One `event:no-answer` notice in edit's inbox, and the task timed out |
| Throughout | No `idle-task-rescue-declined` row |

Every failure message names Phase 2 as what inverts it.

**Can a spawn back a non-graph task? Yes.** `SpawnEntry.Owner` is the requesting agent, set by
`muxcode spawn start` from any agent. So a role holding an in-flight task can start a spawn
worker and sit at its prompt waiting on it — the same shape as a proc. Graph-dispatched spawns
carry a run id and node id, and their tasks are already exempt through `GraphOwnsTask`.

So the gate's spawn half reads: live spawns — status `starting` or `running` — whose `Owner` is
the role and whose run id is empty.

**Verified 2026-11-29.** Read in the test: it asserts one `idle-task-retry` row after the first
grace period, the task timed out and one `no-answer` notice to edit after the second, and no
declined row. The re-queue is shown by its row, not by reading build's inbox. `./test.sh` ran
01:32–01:34, after the test was written at 01:31 (log
`/tmp/muxcode-test-logs/20261129-013243-32276/`): 0 failures, the test passing. Review
(`/tmp/muxcode-review-1795934076.txt`): 0 must-fix, 0 should-fix, 0 nits. No production file
changed. Ticked: both Phase 1 steps.

**For Phase 2's last step.** The rescue writes two rows: `idle-task-retry` at the re-queue and
`idle-task-rescue` at the notice. `bus/diagnose.go` holds both names, in **two** lists (read by
plan, lines 373/387 and 415/416 today). Plan first wrote here that the new row belongs in each
list holding `idle-task-rescue`. **That was wrong, and the worker did not follow it** — see
Findings for Phase 2.

### Phase 2: The gate

- [x] Decline the re-queue and the notice while the role owns live work; write
      `idle-task-rescue-declined` once per task
- [x] Restart the grace period when the work ends
- [x] Skip the notice on a dead-pane banner
- [x] Tests: live proc declines; no proc rescues (negative control); proc ends then rescue fires;
      dead-pane banner sends no notice; `run` exclusion unchanged
- [x] Add `idle-task-rescue-declined` to the system-event lists in `bus/diagnose.go` beside
      `idle-task-rescue`, and to `docs/architecture.md`

### Findings for Phase 2

Recorded 2026-11-29 from the worker's report, before `verify-spec`. Plan read the two helpers'
comments in `bus/live_work.go` and the event lists in `bus/diagnose.go`; the rest is as reported
and is checked at `verify-spec`. Nothing is ticked here — the last step's `docs/architecture.md`
half is written, its `bus/diagnose.go` half is code.

**The helpers** (`bus/live_work.go`).

| Function | Answers |
|----------|---------|
| `LiveBackgroundWork(session, role)` | The first live work the role owns, or "". A proc entry with status running, owned by the role and with a live pid; or a spawn with status starting or running, owned by the role, with no graph run id |
| `PaneShowsExitBanner(content)` | Whether the pane ends on an agent exit banner that no relaunch has followed. It wraps the agent-health road's own reading, so there is no second definition of a dead pane |

**The gate** (`checkIdleTaskCompletionAt`).

- After the idle check and before grace tracking, a role with live work is declined: no
  re-queue, no notice, no timeout from this road, and the grace period reset. The task's own
  timeout still bounds it. When the work ends, the next check starts a **fresh** grace period.
- In the second step the pane is captured first, and a pane showing an exit banner is declined
  instead of noticed.
- Each decline writes one `idle-task-rescue-declined` info row: "`<role>` idle with unresponded
  task `<id>` (`<action>`) from `<requester>` — not rescued: `<reason>`". The reason names the
  proc with its pid and command, or the spawn, or says the pane shows an exit banner.
- Once per task per episode. The episode is keyed by the kind of reason, so a pane that stays
  dead is not re-reported each grace cycle, while live work ending opens a new episode.
- A new seam, `rescuePaneCaptureFn`, sits beside `agentIdleFn` as the tmux boundary for the
  dead-pane test.

**A departure from plan's note, and the worker is right.** The new row is in
`roleRelevantEvents` only, not in `wakeEvents`. That second list means "the agent was woken";
a declined rescue wakes nothing, so listing it there would let `diagnose` read an unwoken
`inbox-notify` as delivered. Plan's Phase 1 note treated the two lists as one kind of thing
without reading what the second is for. The spec's step says "the system-event lists … beside
`idle-task-rescue`"; taken literally that is both lists, and one is the correct reading.

**Tests reported** (`daemon/idle_rescue_live_work_test.go`, the Phase 1 pin flipped in the same
change):

| Test | Shows |
|------|-------|
| `TestIdleRescueDeclinesRoleWithLiveProc` | Over six checks: no re-queue, no notice, the task still in flight, exactly one declined row |
| `TestIdleRescueResumesWhenWorkEnds` | The proc exits; the first check after starts a fresh grace period with no re-queue; one grace later one re-queue; then a timeout and one notice |
| `TestIdleRescueStillRescuesRoleWithNoWork` | The negative control: one re-queue, timed out, one notice, no declined row |
| `TestIdleRescueDeclinesNoticeOnDeadPane` | No notice, still in flight, one declined row. Control: a failed capture is not a dead pane and still notices |
| `TestIdleRescueRunExclusionUnchanged` | `run` is excluded by default; with `MUXCODE_IDLE_RESCUE_EXCLUDE` empty it is re-queued |

**The spawn half of the gate.** When plan first looked, no test referenced
`LiveBackgroundWork`; `bus/live_work_test.go` was being written at the same moment (01:40) and
covers it — see the verification below.

**A process slip the worker reported.** It ran `gofmt -w` on `bus/diagnose.go` from the shell,
writing a repository file outside the editor's reviewed path. It realigned that map's column and
nothing else.

**Docs written by plan.** `docs/architecture.md` had no idle-rescue paragraph to amend — only a
passing mention under graph orchestration — so one was added beside the daemon watchdogs: the
two steps, a table of when the rescue leaves a task alone including the two new conditions, and
the declined row.

**Verified 2026-11-29.** Read by plan in the tree and logs:

| Evidence | Result |
|----------|--------|
| `bus/live_work.go` and `TestLiveBackgroundWork` | A running or starting spawn the role started counts; a graph worker, a completed spawn and another role's spawn do not. A running proc with a live pid counts; an exited one, a dead pid and another role's do not. The negative controls are in the same test, so a gate that counted everything cannot pass |
| The gate in `checkIdleTaskCompletionAt` | Live work is asked after the idle check and before grace tracking, so it stops both steps. The exit banner is read at the second step, after the re-queue, so it stops the notice and the timeout only — which is what the decision asked: "skip the notice" |
| The five daemon tests | As reported; the decline test runs six checks and wants exactly one declined row, the task still in flight |
| `./test.sh`, 01:41–01:42, after the last edit at 01:40 (log `/tmp/muxcode-test-logs/20261129-014113-8306/`) | 0 failures; all six tests passing |
| Review, `/tmp/muxcode-review-1795934582.txt` | 0 must-fix, 0 should-fix, 1 nit — plan's `docs/architecture.md` paragraph implied the exit banner also stops the re-queue. Corrected: it now says which step each condition acts at |

Ticked: Phase 2's five steps and criteria 1 to 6.

**Criterion 7 was held open at this point, and closed later by a unit test** — see Findings
for Phase 3. As written at the time: "the task's own timeout still bounds a declined task".
Nothing tests it. The decline test asserts the task stays in flight and its message says the timeout
bounds it, but no test lets a declined task reach its timeout. By reading, it holds — the
decline path returns without touching the task, and the task-timeout watchdog is a separate road
that this change does not alter. Reading is not what the criterion asks. It closes on a test, or
a section of Phase 3's script, in which a task declined for live work passes its own timeout and
is timed out by the task-timeout road while the proc still runs.

### Phase 3: Integration test

- [x] Create `scripts/test-idle-rescue-live-work.sh` — muxcode and the claude-stub built from the
      tree, a scratch daemon on a private tmux server (`scripts/lib/private-tmux.sh`), short grace
      periods
- [x] A stub agent that starts a `muxcode proc` and returns to its prompt without answering: no
      re-queued request in its inbox, no `no-answer` notice to the requester, one
      `idle-task-rescue-declined` row
- [x] The proc exits: the rescue then re-queues once and, unanswered, sends the notice and times
      the task out
- [x] Negative control: the same stub with no proc is re-queued and noticed as today
- [x] Coverage floor, and the script is named in `CLAUDE.md`'s scripts row — floor 26
- [x] Run the script and confirm all checks pass — fourth run, 2026-11-29 02:07: 26 passed, 0
      failed

### Findings for Phase 3

Recorded 2026-11-29 from the worker's report, before `verify-spec`. Plan read the final run's
log and the suppression in `bus/inbox.go`. Nothing is ticked here.

**The script**, `scripts/test-idle-rescue-live-work.sh`: muxcode built from the tree, a real
`muxcode watch` daemon on a private tmux server, and two `❯` stub agents that consume their
inbox on every wake and never answer. The rescue's real 30 s grace period is kept — no knob was
added to production code to shorten it — so the two scenarios run side by side for about four
minutes. On its first wake the build stub starts `muxcode proc start "sleep 75"`.

| Section | Checks | What it shows |
|---------|--------|---------------|
| Setup | 1 | Built from the tree |
| A | 4 | Both requests are tracked; both stubs consume them; build's proc started |
| C — negative control, test with no proc | 5 | One `idle-task-retry` row; one `no-answer` notice in edit's inbox; the task timed out; nothing declined. Plus the pre-existing defect below, pinned |
| B — while build's proc runs | 6 | The proc is still running (precondition); build's request is consumed exactly once; no `idle-task-retry` row and no `no-answer` notice for build; its task in flight; one `idle-task-rescue-declined` row naming the proc |
| D — the proc exits | 6 | One `idle-task-retry` row for build, a full grace period after the proc ended (+31 s) and not from the first idle sighting; then one notice and the task timed out; still one declined row |

Runs: first 19 and 3 (task `1795934782-spawn-840c948d-0e05a39b`) — all of the new behaviour
passed; the failures were a probe reading a stale `proc list`, and two checks expecting the
re-queued request to be consumed a second time. Final, task
`1795935088-spawn-840c948d-7c4f72c2`, log `/tmp/test-idle-rescue-live-work-run2.log` (01:53:58,
after the script's last edit at 01:51:27): 22 passed, 0 failed, floor 22 — the count at that
point; the script as verified is 26, below.

**Against Phase 3's wording.** Its second step says "no re-queued request in its inbox"; the
script shows build's request consumed exactly once and no `idle-task-retry` row, which is the
same fact from two sides. Its fourth says the stub with no proc "is re-queued and noticed as
today" — and "as today" turns out to mean something other than this spec assumed; see next.

### A pre-existing defect found by the script — not this spec, not filed

**The rescue's first step never reaches the agent.** It re-queues by sending a new request from
the original sender to the same role with the same action, through `bus.Send`. `sendMessage`
(`bus/inbox.go`) refuses any request whose sender already has an in-flight task for that role
and action (`HasInFlightTaskForRole`, `ErrSendSuppressed`) — which is, by definition, every task
the rescue acts on. Read by plan in the code.

- So of that step only the `idle-task-retry` row, the cleared notified markers and the wake are
  real. The re-queued copy is dropped, and the daemon prints the refusal to its own stderr.
- The script pins it: the daemon's suppression line is present, and test's request is consumed
  exactly once. A fix flips that check.
- A likely fix is the guard-bypassing send, `bus.SendForce`. Not done: it changes the rescue
  beyond this spec's decisions.

**What this means for this spec's own account.** The summary at the top says a role with a live
proc "is re-queued its own request after one grace period — a second copy of work it is already
doing". The second copy never arrived. What the role did get was a wake with nothing new in its
inbox, and then its requester was told it never answered and its task was timed out. The gate
built here still stops all of that; the harm it prevents is the false notice and the timeout,
plus a pointless wake — not duplicated work. Plan wrote that summary on 2026-11-24 from the
function's comments and row text, without checking that the send lands.

Whether to file this as its own defect is with the user, through edit.

### Criterion 7, closed by a unit test

A declined task still bounded by its own timeout is not in the script — its tasks carry the
default timeout, so none reaches it while declined. It is now pinned by
`TestDeclinedTaskStillBoundedByItsTimeout` (`daemon/idle_rescue_live_work_test.go`): a task with
a 1 s timeout is declined for a live proc (a precondition asserts the declined row), and two
seconds later the tracked-task expiry times it out, with no `no-answer` notice from the rescue
road. Read by plan in the test.

### Review of the script, and the verification

**Review's must-fix on the first cut** (`/tmp/muxcode-review-1795935478.txt`). The script found
build's proc with `pgrep -f "sleep 75"`, which searches every process on the machine, and its
exit trap killed what that matched. An unrelated `sleep 75` — or anything whose command line
held that text — could have been killed, and section D could have waited on the wrong process.
Fixed: the proc's pid is read from the session's own proc record, the exit wait targets that
pid, and cleanup signals that process group. The script now starts an unrelated sleeper with a
matching command line and shows it survives both the wait and the cleanup.

**The script as it stands** — fourth run, log `/tmp/test-idle-rescue-live-work-run4.log`
(02:07:50, after the script's last edit at 02:04:34): **26 passed, 0 failed, floor 26.** The
four checks added: build's proc is still running at the moment test is noticed, and build has
no notice though it has been idle as long; the unrelated sleeper is still running after the
exit wait; and it survives the cleanup.

**Two differences from the phase's first step.** It names "the claude-stub" and "short grace
periods". The script uses plain `❯` stand-in agents that consume their inbox on each wake, not
the claude-stub binary, and keeps the real 30 s grace period, since shortening it would have
meant adding a knob to production code. The cost is about four minutes of real waiting.

**Verified 2026-11-29.** No production file changed after 01:38; the timeout test was added at
01:55. `./test.sh` ran at 02:08 (log `/tmp/muxcode-test-logs/20261129-020840-60658/`): 0
failures, all seven idle-rescue tests passing. The daemon package's result there is a cached
replay of a run made after the last test edit. Review of the fixed script
(`/tmp/muxcode-review-1795936127.txt`): 0 must-fix, 0 should-fix, 0 nits, static only. Ticked:
Phase 3's six steps and criterion 7.

## Status

**Complete** — closed out 2026-11-29 by `55-defect-backlog-loop` run 1795811929 at 20/20: 7
acceptance criteria and 13 phase steps, none open, none deferred. Filed 2026-11-24 by plan on
the user's decisions relayed by edit, when MUX-112 closed.

**For the user.** A separate defect found by this spec's script is **not filed**: the idle
rescue's re-queue never reaches the agent, because the re-sent request is refused as a
duplicate of the very task being rescued. Details under Findings for Phase 3. It also corrects
this spec's opening summary — the role never received "a second copy of work".

### What shipped

| Area | Behaviour |
|------|-----------|
| The gate | An idle role that owns a live `muxcode proc`, or a spawn worker it started, is neither re-queued, noticed nor timed out by the idle rescue (`bus.LiveBackgroundWork`) |
| When the work ends | The rescue proceeds as before, from a fresh grace period |
| A dead pane | A pane showing an agent exit banner gets no `no-answer` notice and no timeout from this road (`bus.PaneShowsExitBanner`) |
| The row | One `idle-task-rescue-declined` row per task per episode, naming the reason |
| Unchanged | `run` is excluded by default; a declined task is still bounded by its own timeout |
| Docs | `docs/architecture.md`, a new idle-task rescue paragraph beside the daemon watchdogs |
| The test | `scripts/test-idle-rescue-live-work.sh`: 26 passed, 0 failed, floor 26 |

### Left as found

- The re-queue that never arrives, above.
- An exit banner stops the notice step only; the re-queue step still runs for a dead pane,
  which is what the decision asked ("skip the notice").

Not re-checked at activation: the function names under Context and Technical approach are as
read on 2026-11-24. Phase 1's first step re-reads `checkIdleTaskCompletionAt` by pinning what it
does today.
