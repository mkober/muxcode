# MUX-231: `tmux rename-session` Strands a Live Session — Its Monitor and Listeners Exit

**Tracking:** [mkober/muxcode#225](https://github.com/mkober/muxcode/issues/225)

Everything muxcode runs for a session finds that session **by name**. `tmux rename-session` changes
the name and nothing else, so the processes that poll for "is my session still there?" read a live
session as gone: the daemon monitor exits, and every agent's inbox listener exits on its next check.
The session keeps running under its new name with no daemon supervision and no message delivery, and
nothing says so.

## Context

### Source

Found 2026-11-16 by the worker on
[MUX-184](./MUX-184-orphaned-session-processes-never-reaped.md) while testing that spec's
rename guard, and filed on the user's standing instruction for the defect-loop run to file and rank
defects found along the way, relayed by edit (`1794875662-edit-4a835cd3`). Pre-existing: MUX-184 did
not cause it and did not change it. MUX-184 fixed only its own share — the orphan reaper judges a
session by its recorded tmux **session id** as well as its name, so a renamed session's processes are
no longer reaped.

**Standard of evidence.** Every call site below was read by plan at `00d7ed8` plus MUX-184's
uncommitted tree. **No rename was performed**: that the monitor and listeners exit is read from the
code, not observed. Phase 1 observes it.

### Mechanism — read in code

| Process | Check | On a rename |
|---------|-------|-------------|
| Daemon monitor | `tmux has-session -t <name>` about every 30 s (`cmd/watch.go:116`); any failure logs `session-gone` and returns | Exits. The daemon is then unsupervised: a stale keepalive is never noticed and the daemon is never relaunched |
| Inbox listener (`muxcode inbox --poll --loop`) | `bus.TmuxHasSession(session)` every `sessionCheckTicks` (`cmd/inbox.go:171`); false → returns without consuming | Exits. A Claude agent's Stop hook relaunches it after the next turn, and the relaunched listener exits again at its first check — so the agent stops receiving anything pushed to it |
| `bus.Notify` | `tmux has-session -t <name>` before any wake-up (`bus/notify.go:587`, `:1037`) | Skips the wake-up for every role |
| `muxcode deliver`, `bus.ForceDeliver` | `TmuxHasSession` (`bus/deliver.go:51`) | Refuses |
| `muxcode upgrade-daemons` | `sessionExists = TmuxHasSession` (`bus/upgrade.go:289`) | Reads the renamed session's daemon as an **orphan** and kills it without relaunch (`daemon-orphan-killed`) |
| The daemon's own session-gone check (MUX-184) | Recorded session id, from `list-sessions` | Not affected — the id survives a rename. A `tmux.socket` written before MUX-184 has no id and is judged on the name alone until that daemon restarts |

Behind the checks, the name is the session's identity everywhere: `BUS_SESSION` in every pane's
environment, the bus directory `muxcode-bus-<name>`, every pane target `<name>:<role>`, the lifecycle
log `<name>.log`. A rename leaves all of those pointing at a name tmux no longer has.

### What the user sees

Nothing at the moment of the rename. Afterwards: messages queue in inboxes and no agent is woken;
`muxcode status` and `diagnose` still resolve the bus directory by the old name the panes carry; the
next `./build.sh` kills the session's daemon as an orphan. The lifecycle log's one clue is a
`session-gone` row from the monitor, for a session that is plainly still there.

### A second thing seen in the same lines — not established

`has-session -t <name>` at `cmd/watch.go:116`, `bus/notify.go:587` and `:1037`, and inside
`bus.TmuxHasSession` (`bus/tmux.go:60`), passes the bare name. `cmd/clear.go:28` and
`cmd/resume.go:47` pass `=<name>`, tmux's exact-match form. Without the `=`, tmux resolves a target by
prefix as well, so a check for a closed session `mux` may be satisfied by a live `muxcode`. That is
the opposite failure — a dead session read as live — and is not this defect, but it sits in the same
call sites and the same fix would touch it. Not tested; recorded so Phase 1 settles it either way.

## Decisions (user, 2026-11-24)

Relayed by edit; this spec was parked at filing on "what should a rename do?" and is unparked by
the answer: **D plus A — detect it and say so, and survive it.**

| Part | Decision |
|------|----------|
| D — detect and report | A rename of a live session writes a `session-renamed` lifecycle row naming the old and new names, and sends edit one alert carrying the remedy |
| A — survive it | The six callers in the mechanism table that ask "is my session there?" by bare name go through **one helper**, built on MUX-184's `SessionPositivelyGone` and the recorded tmux session id, so a renamed session is not read as gone |
| Name matching | Where the helper asks tmux by name it uses the exact-match form, `=<name>` |
| Not chosen | B (follow the rename: move the bus directory, relaunch every agent) and C (rename it straight back) |

What this does and does not buy, as the options table said at filing: the monitor and the listeners
stop exiting and `upgrade-daemons` stops killing the daemon as an orphan, but pane targets, `Notify`
and delivery still address the old name — the session is supervised and still not deliverable until
it is renamed back. That is why the alert carries the remedy (`tmux rename-session -t <new> <old>`),
and why criterion 3 below takes its "sender is told why not" branch.

**The six callers, re-read 2026-11-24** — all still as the mechanism table has them:
`cmd/watch.go:116`, `cmd/inbox.go:171`, `bus/notify.go:587` and `:1037`, `bus/deliver.go:61` (`:51`
at filing) and `bus/upgrade.go:289`. `bus.TmuxHasSession` (`bus/tmux.go:60`) is the bare-name helper
three of them call. It has **five more callers the table does not list**: `cmd/remote.go:116` and
`:399`, `tui/remote.go:513`, `bus/remote.go:56` and `:229`. Those are remote-control surfaces asking
about a session by name; whether they move to the new helper or only gain the `=` form is settled
in Phase 1, since changing `TmuxHasSession` itself changes all of them.

**Options as filed, kept for the record:**

| Option | Shape | Cost |
|--------|-------|------|
| A — survive it | Processes ask "is my session there?" by the recorded session id, as MUX-184's reaper now does | Stops the exits and the orphan kill. Does **not** make the session work: pane targets, `Notify` and delivery still address the old name. Half a fix unless the rest follows |
| B — follow it | A tmux `session-renamed` hook moves the session's identity: bus directory, `tmux.socket`, the daemon's and monitor's argv, `BUS_SESSION` in live panes | The only option under which a renamed session keeps working. `BUS_SESSION` in already-running processes cannot be rewritten, so every agent would need a relaunch — large |
| C — refuse it | The same hook renames the session straight back and tells the user why | Small and total. Takes away something tmux lets the user do |
| D — detect and say so | No behaviour change; a `session-renamed` lifecycle row and an alert to edit naming the remedy | Smallest. The session is still broken until the user renames it back |

## Requirements

### Acceptance criteria

- [x] A rename of a live session is never silent: a `session-renamed` lifecycle row names the old and new names, and edit gets one alert naming both and the remedy — once per rename, not once per poll
- [x] The monitor does not exit with `session-gone`, and no inbox listener exits, for a session that was renamed and is still running
- [x] The six callers in the mechanism table answer through one helper; none asks tmux by bare name
- [x] A message sent to a role in a renamed session is not silently queued: the sender, or the alert, says the session is renamed and delivery waits on renaming it back
- [x] Renaming the session back restores delivery with no restart, and a message queued meanwhile is then delivered
- [x] `muxcode upgrade-daemons` does not kill a renamed session's daemon as an orphan
- [x] Negative control: a session that is really closed is still detected as gone by the monitor and the listener, within the same interval as today
- [x] Name checks use the exact-match form `=<name>`: a closed `mux` beside a live `muxcode` reads as gone, pinned by a test
- [x] `docs/agent-bus.md` and `docs/architecture.md` say what a rename does

### Technical approach

One helper answers "is this session alive?" for every caller in the mechanism table — today there
are four spellings of the question — and MUX-184 already has the pieces: the recorded session id in `<bus dir>/tmux.socket` and
`bus.SessionPositivelyGone`. The monitor's check is also not a positive-absence check: any failure of
`has-session`, a tmux blip included, ends it (noted in MUX-184's activation findings). That is a
neighbouring defect in the same line; the helper's positive-absence answer fixes it for the monitor
too, and Phase 2 says so if it does. Detection has two candidate roads — a tmux `session-renamed`
hook, or the daemon noticing its recorded session id under a new name on its own poll; Phase 1 picks
on what the scratch rename shows (a hook covers only servers that loaded it).

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/cmd/watch.go` | The monitor's `has-session` check (`:116`) |
| `tools/muxcode/cmd/inbox.go` | The listener's `TmuxHasSession` check (`:171`) |
| `tools/muxcode/bus/tmux.go` | `TmuxHasSession` (`:59`) — the bare-name form |
| `tools/muxcode/bus/notify.go` | Two `has-session` guards (`:587`, `:1037`) |
| `tools/muxcode/bus/upgrade.go` | `sessionExists` in the orphan decision (`:289`) |
| `tools/muxcode/bus/tmux_socket.go`, `bus/reaper.go` | The recorded session id and `SessionPositivelyGone` (MUX-184) |

## Implementation

### Phase 1: Reproduce and pin

- [x] On a scratch session on a private tmux server, rename it and record what exits and when: monitor, each listener, and what `Notify`, `deliver` and `upgrade-daemons --dry-run` then do — see [Results for Phase 1](#results-for-phase-1)
- [x] Pin each observed behaviour with a test whose failure message names the phase that inverts it — two unit pins; the four behaviours with no unit seam moved to Phase 4's control (2026-11-29, edit's call)
- [x] Pin the bare-name behaviour: a closed session whose name is a prefix of a live one — does `has-session -t <name>` succeed? — **yes**, on tmux 3.8
- [x] Settle how the rename is detected (hook or daemon poll) and what the five remote-control callers of `TmuxHasSession` do; record both here — the daemon poll; the callers are tabled below (edit's call)

### Results for Phase 1

Recorded 2026-11-29 from the worker's findings. Plan read the second probe's log and the
`upgrade-daemons` lines of the first, and `UpgradeDaemons` in `bus/upgrade.go`; the rest is as
reported. The pin step is ticked at `verify-spec`, not here.

**Evidence.** Two throwaway probes run by the run agent on a private tmux 3.8 server, with a
real daemon, monitor and `inbox --poll --loop` listener built from the tree: logs
`/tmp/mux231-probe-run.log` and `/tmp/mux231-probe2-run.log`, tasks
`1795929244-spawn-840c948d-14d752d8` and `1795929402-spawn-840c948d-1669fcd7`.

**Observed — the second probe**, session `mxp41540` renamed to `other41540`, a name with no
prefix relation to the old one:

| What | After the rename |
|------|------------------|
| `has-session -t mxp41540`, and `-t =mxp41540` | Both fail: "can't find session" |
| Daemon | **Alive throughout** — MUX-184 judges it by the recorded session id |
| Monitor | **Gone by the first check** (+37 s), with a `session-gone tmux session mxp41540 no longer exists` row |
| Inbox listener | **Gone by +37 s**, exit code 0, and **no lifecycle row** — silent |
| A listener relaunched after the rename, as the Stop hook would | Alive at start, gone after one check, exit code 0 |
| `muxcode send build` | Prints "Sent", exits 0, the request tracked. Nothing reaches the pane; the message sits in the inbox — the silent queue of criterion 4 |
| `muxcode deliver build`, and with `--force` | `session "mxp41540" not found` |
| `upgrade-daemons --dry-run --session mxp41540` | "orphan (tmux session gone) — would kill without relaunch" |
| Renamed back | The daemon is still alive; the monitor and listener stay gone, since nothing relaunches them without a Stop hook |

After the rename back, the probe's `deliver --force` failed with "pane capture failed". That is
the probe's own stand-in window, which had only pane `.0` where muxcode targets `<role>.1`, and
is not evidence about renames. Criterion 5 — delivery restored on renaming back — is therefore
**not yet observed**; Phase 4's script has to show it.

**The first probe was confounded, and the confounding is itself a finding.** It renamed
`mxp20409` to `mxp20409-renamed`, leaving the old name a **prefix** of the new one. The bare
`has-session -t mxp20409` then still succeeded, the monitor survived, and `upgrade-daemons`
called the session current. So whether a rename strands a session today depends on whether the
old name happens to be a prefix of the new one.

**The bare-name prefix, step 3** (tmux 3.8, only `pfxlive-longname` live):

| Command | Result |
|---------|--------|
| `has-session -t pfxlive` | **Succeeds** — a closed session reads as live |
| `has-session -t =pfxlive` | Fails |
| `has-session -t pfxlive-longname` | Succeeds |

The "second thing … not established" under Context is now established.

**How the rename is detected, step 4: the daemon's own poll.** The daemon is the one process
that survives a rename, and it already reads its recorded session id on each session check
(MUX-184's `list-sessions`). That id listed under a different name is the rename — on every
tmux server, with nothing to install. A `session-renamed` tmux hook covers only servers that
loaded it and would repeat the poll's answer.

**The callers of `TmuxHasSession` outside the mechanism table, step 4.** There are six, not the
five the Decisions section counted. **Edit's call, 2026-11-29 — not a user decision; the user
may overrule:**

| Caller | Needs | Outcome |
|--------|-------|---------|
| `cmd/remote.go:116` (capture), `:399` (`executeCapture`) | The session **addressable by name** — they go on to target `<name>:<role>` panes | Stay on `TmuxHasSession`. A renamed session cannot be captured by its old name, and saying so is the truth |
| `bus/remote.go:56` (`RemoteSession.TmuxAlive`), `:229` (`RemoteOverview`), `tui/remote.go:513` | Only to **display** alive or dead | Move to the liveness helper, so a renamed session reads as renamed, not dead |
| `cmd/launcher.go:107` (`hasSession`), the launcher's attach-or-create — the sixth, not listed before | The session addressable by name | Stays on `TmuxHasSession`. With today's bare form, `muxcode <dir>` for a closed `mux` beside a live `muxcode` would **attach to the wrong session** |

All of them get the exact-match form by `TmuxHasSession` itself changing to `-t =<name>` in
Phase 2.

**Pins written, step 2** (`tools/muxcode/bus/session_rename_test.go`, not yet verified):
`TestTmuxHasSessionAsksByBareName` and `TestForceDeliverRefusesRenamedSession`, each failure
message naming Phase 2 as what inverts it. The other side is already pinned by MUX-184's
`TestSessionPositivelyGone`.

**What has no unit pin, and why.** The monitor (`cmd/watch.go`) and `Notify`
(`bus/notify.go:587`, `:1037`) call `tmux has-session` directly with no seam; the listener's
check is in `cmd`. Those three and `upgrade-daemons`' orphan plan are left to Phase 4's script,
which reproduces the probe. No seam was added to production code for a unit test.

**Verified 2026-11-29.** `./test.sh` ran 00:22–00:24, after the test file was written at 00:20
(log `/tmp/muxcode-test-logs/20261129-002231-91867/`): 0 failures, both new tests and
`TestSessionPositivelyGone` passing. Review (`/tmp/muxcode-review-1795929859.txt`): 0 must-fix,
0 should-fix, 0 nits, static only; it read both probe logs. No production file changed.

**How the pin step closed.** At first only two of the six observed behaviours had a test, and
plan held the step open. Edit then called it closed on the two unit pins and the probe logs
(2026-11-29 — not a user decision; flagged for the user), moving the other four into Phase 4 as
explicit checkboxes, which is why the spec is 31 items and not 29. The worker then pinned all
six anyway, so the step no longer rests on the call alone:

| Observed behaviour | Pinned by |
|--------------------|-----------|
| `TmuxHasSession` asks tmux by bare name | `TestTmuxHasSessionAsksByBareName`, and the script's section D |
| `deliver` refuses a renamed session as "not found" | `TestForceDeliverRefusesRenamedSession`, and the script |
| The monitor exits with `session-gone` | The script |
| The listener exits silently | The script |
| `Notify` skips the wake-up | The script — observed directly, where the probes had only inferred it |
| `upgrade-daemons` plans an orphan kill | The script |

**The script.** `scripts/test-rename-session.sh`, the one Phase 4 names, exists in a Phase 1
form that pins **today's** behaviour. Each such check is labelled `TODAY`, and its failure reads
"MUX-231 Phase 2 inverts this; update the pin with it". Run agent task
`1795930021-spawn-840c948d-4fdad69e`, log `/tmp/test-rename-session-run.log` (00:28:16, after
the script's last edit at 00:27:00): **17 passed, 0 failed, floor 17.** Read by plan in the log.
`./test.sh` ran again at 00:29 (log `/tmp/muxcode-test-logs/20261129-002955-64033/`) with 0
failures, and review (`/tmp/muxcode-review-1795930308.txt`) returned 0 must-fix, 0 should-fix
and 1 nit — this section's earlier wording still read as if the step were open; rewritten.

Its setup fixes the probe's artefact: the build window has the agent pane `.1` muxcode targets,
a `❯` stand-in logging what is typed into it. `upgrade-daemons` is always `--session`-scoped.

| Section | What it shows |
|---------|---------------|
| A — before any rename | A request to build reaches its pane. So "nothing reaches the pane" below is evidence, not a dead fixture |
| B — renamed to an unrelated name | The daemon survives. `TODAY`: the monitor exits within 45 s with a `session-gone` row naming the old name; the listener exits within 45 s, exit code 0, no row; a send is accepted, nothing reaches the pane, and the request sits in build's inbox; `deliver` refuses "not found"; `upgrade-daemons --dry-run --session` plans the orphan kill |
| C — renamed back | The daemon is alive. `TODAY`: the monitor stays gone |
| D — a closed name that prefixes a live one | `TODAY`: bare `has-session` succeeds; the `=<name>` form fails |

**A new observation for Phase 2's design — criterion 5 does not hold today.** Section C prints,
without asserting, whether the request queued during the rename reaches the pane once the
session is renamed back. It did not, within 20 s. The probe could not say this, because its
`deliver` failed on its own fixture. So renaming back does not by itself re-wake a queued
message in that time: criterion 5 — "renaming the session back restores delivery with no
restart, and a message queued meanwhile is then delivered" — needs something built, not only the
monitor and listeners surviving. Not established: whether a longer wait, or a listener on the
build role, would change it. The script's listener is on the edit role, and the build pane has
none.

**For Phase 4.** The script's `TODAY` checks become the reverted-build control, and the three
Phase 4 control steps added above on edit's call are that. Its first step, creating the script,
is not ticked here: the Phase 4 form asserts the fixed behaviour, and this file has not been
through the suite or review.

### A separate defect found by the probe — not this spec, not filed

`muxcode upgrade-daemons` finds every daemon on the machine by `ps`, then judges each one's
session with `TmuxHasSession` — against whatever tmux server **the caller's** environment
reaches (`UpgradeDaemons`, `bus/upgrade.go`). It does not consult the session's own recorded
`tmux.socket`, which MUX-184 added for exactly this question.

- The first probe's unscoped `upgrade-daemons --dry-run`, run under a private `TMUX_TMPDIR`,
  listed the user's real sessions — `cashvibe`, `muxcode`, `tibo` — as "orphan (tmux session
  gone) — would kill without relaunch".
- Nothing was killed: it was a dry run.
- Without `--dry-run`, any script or agent running `upgrade-daemons` under a private or other
  tmux server would kill the daemon of every live session on the machine, with no relaunch.

Phase 4's script must pass `--session`. Whether to file this as its own defect is with the
user, through edit.

### Phase 2: The chosen behaviour

- [x] One liveness helper on `SessionPositivelyGone` and the recorded session id, `=<name>` wherever a name is passed to tmux; the six callers routed through it
- [x] Detection: `session-renamed` row with old and new names, one alert to edit with the remedy, once per rename
- [x] A send to a role in a renamed session tells the sender why it will not be delivered yet
- [x] A `tmux.socket` written before MUX-184 (no session id) falls back to the exact name; record what a rename does in that case
- [x] Negative control: a really-closed session is still detected by the monitor and the listener, in the same interval as today

### Findings for Phase 2

Recorded 2026-11-29 from the worker's report, before `verify-spec`. Plan confirmed that
`bus/session_liveness.go` exists with the functions named, and read the script's log for its
count and sections; the rest is as reported and is checked at `verify-spec`. Nothing is ticked
here.

**The helper.** `bus.CheckSession(session)` returns a `SessionLiveness` with three answers, from
one `list-sessions` query:

| Answer | Means |
|--------|-------|
| `Present` | The exact name is listed |
| `RenamedTo` | The session id recorded in `tmux.socket` (MUX-184) is listed on that same server under another name |
| `Gone` | Neither |

A tmux that cannot be asked is neither present nor gone — positive absence only. So a tmux blip
no longer ends the monitor or a listener, the neighbouring defect the Technical approach named.
`TmuxHasSession` itself now asks `has-session -t =<name>`, so every name-based caller is
exact-match. `RenameRemedy` gives `tmux rename-session -t =<new> <old>`.

**The six callers.**

| Caller | Now |
|--------|-----|
| The monitor (`cmd/watch.go`) and the listener (`cmd/inbox.go`) | Exit only on `Gone` |
| `Notify` and `notifyDisplayMessage` (`bus/notify.go`) | Proceed only on `Present`, since they go on to address panes by name |
| `ForceDeliverFor` (`bus/deliver.go`) | A renamed session is refused with a message naming the new name and the remedy; a gone one still says "not found" |
| `UpgradeDaemons`' orphan test (`bus/upgrade.go`) | "Not gone", so a renamed session's daemon is cycled, not killed |

None asks tmux by bare name.

**The remote-control callers**, as edit called in Phase 1: `DiscoverSessions` sets
`TmuxAlive` to "not gone" and adds an optional JSON field `renamed_to`; `RemoteOverview` prints
"alive, renamed to X" with the remedy; the TUI shows "renamed to X" in yellow. The two capture
callers and the launcher's `hasSession` stay on `TmuxHasSession`, now exact-match.

**Detection** — `checkSessionRenamed` in the daemon, on the 10 s session check, and independent
of `MUXCODE_ORPHAN_REAP`:

- On a new rename: one `session-renamed` warning row naming both names and the remedy, and one
  event to edit, action `session-renamed`. Once per rename — the daemon remembers the new name.
- On renaming back: a `session-renamed-back` row, and every role's notified markers are
  cleared, so the idle-agent check re-wakes what queued.

**Why Phase 1's section C saw nothing re-woken.** The request had been marked notified while
its wake-up could not reach the pane, so nothing tried again. Clearing the markers on the rename
back is what answers criterion 5.

**The sender.** After a send into a renamed session, `muxcode send` prints a stderr note naming
the new name and the remedy. The exit status is unchanged: the message is in the inbox, and an
agent's own listener still reads it.

**A `tmux.socket` with no session id** (written before MUX-184) has only the name, so
`CheckSession` reads a rename as `Gone`, as every caller did before this spec: the monitor and
listeners exit and `upgrade-daemons` calls the daemon an orphan. That lasts until the daemon
restarts and rewrites the record with the id. Reported pinned by `TestCheckSession`'s legacy
case.

**Not fixed by this phase — the separate `upgrade-daemons` defect.** A record naming another
tmux server falls back to the exact name on the caller's server and reads `Gone`, as before.

**Tests reported.** `bus/session_rename_test.go` now holds the Phase 2 form, the Phase 1 pins
flipped in the same change: `TestTmuxHasSessionAsksByExactName`; `TestCheckSession` (present,
renamed, closed, the no-id record, an unanswered tmux reading as neither);
`TestForceDeliverNamesTheRename` (control: closed gives "not found");
`TestUpgradeSparesRenamedDaemon` (control: closed gives orphan).

**The script, flipped from the `TODAY` pins to the chosen behaviour.** Floor 25; the reaper is
off, so section E measures the monitor's and listener's own checks.

| Section | What it shows |
|---------|---------------|
| A | A request reaches the pane before any rename |
| B — renamed | One `session-renamed` row naming both names; one alert in edit's inbox with the remedy, still one after more polls. The monitor, listener and daemon outlive their checks with no `session-gone` row. A send is accepted with the stderr note and nothing reaches the pane. `deliver` names the rename. `upgrade-daemons --dry-run --session` plans no orphan |
| C — renamed back | A `session-renamed-back` row; the queued request reaches the pane with no restart; the monitor and listener still run |
| D — a closed name prefixing a live one | tmux's bare form still prefix-matches, yet a listener for the closed name exits cleanly at its session check |
| E — `kill-session` | The monitor (with `session-gone`) and the listener end within 45 s, the interval as today |

Runs: first 23 and 1 (task `1795930722-spawn-840c948d-4bb96bda`), section D's check unable to
tell a found pid from an exited listener, rewritten to an exit marker. Final, task
`1795930903-spawn-840c948d-22f061a7`, log `/tmp/test-rename-session-run3.log` (00:44:20, after
the script's last edit at 00:41:41): **25 passed, 0 failed.**

**For `verify-spec` and Phase 4.** The script no longer carries the `TODAY` pins: today's
behaviour is now shown only by Phase 4's reverted-build control, which does not exist yet. And
this phase's fifth step asks for the really-closed negative control "in the same interval as
today"; section E's 45 s is the bound Phase 1 used.

**Review of the first cut, and the fixes** (`/tmp/muxcode-review-1795931669.txt`: 1 must-fix, 1
should-fix). What is above describes the first cut; this is what changed.

- *Must-fix: a daemon restarted while the session was renamed never detected the rename.* The
  check waited on this daemon run having recorded its tmux socket, which looks the session up by
  its old name and so never succeeds while renamed. And on renaming back, the daemon had no
  memory of the rename, so no `session-renamed-back` row and no re-wake: queued messages stayed
  queued. Fixed two ways. The check now reads the identity already on disk through
  `CheckSession`. And the reported rename is kept in a file in the bus directory,
  `session-renamed` (`ReadRenamedState`, `WriteRenamedState`), not in the daemon's memory — so a
  restarted daemon neither alerts twice for one rename nor forgets to re-wake on the way back.
  Pinned by `TestRenamedStateSurvivesTheProcess` and the script's new section B2.
- *Should-fix: section C could pass with the queued message lost.* It only checked that the pane
  log grew, and an older unconsumed request from section A would have satisfied it. The build
  pane's stand-in now reads its real inbox when woken: it consumes A's request first, B's is
  shown queued and unconsumed while renamed, and after the rename back **that very message** is
  consumed. A control shows a message never sent is not reported delivered.

**Verified 2026-11-29.** Read by plan in the tree and logs:

| Evidence | Result |
|----------|--------|
| `bus/session_liveness.go` | `CheckSession` as described; an unanswerable tmux returns none of the three answers |
| Every `has-session` in production code | Three, all in the `=<name>` form: `TmuxHasSession`, and the two that already were (`cmd/clear.go`, `cmd/resume.go`). None by bare name |
| The six callers | Monitor and listener exit only on `Gone`; both `Notify` guards proceed only on `Present`; `deliver` names the rename; `upgrade-daemons` tests "not gone" |
| `./test.sh`, 01:01–01:03, after the last edit at 00:57 (log `/tmp/muxcode-test-logs/20261129-010116-52452/`) | 0 failures; `bus`, `cmd`, `daemon` and `tui` uncached; the five tests named above passing |
| `scripts/test-rename-session.sh`, fifth run, log `/tmp/test-rename-session-run5.log` (01:00:03, after the script's last edit at 00:57:23) | 30 passed, 0 failed, floor 30. Sections A, B, B2 (daemon restarted while renamed: a new pid, no second row or alert), C, D, E |
| Review of the fixed tree, `/tmp/muxcode-review-1795932186.txt` | 0 must-fix, 0 should-fix, 0 nits, static only |

Ticked: Phase 2's five steps and criteria 1 to 8. The criteria rest on the script's fifth run,
which already shows the fixed behaviour end to end; Phase 4's own steps — the same checks
recorded as that phase's, and the reverted-build control — are still open, as is criterion 9
with Phase 3.

**Limits.**

- A session whose `tmux.socket` has no id, or names another server, is still read as gone on a
  rename.
- While renamed, the session is supervised but not deliverable by pane: wake-ups and `deliver`
  wait on renaming it back. That is the decision (D plus A), not a gap.
- The re-wake on renaming back clears every role's notified markers, so a message already
  notified before the rename may be announced again.

### Phase 3: Docs

- [x] `docs/agent-bus.md` and `docs/architecture.md`: what a rename does, and the one liveness helper
- [x] `CLAUDE.md`: one clause where session identity is described

### Findings for Phase 3

Written 2026-11-29: the `docs/` part by plan, the `CLAUDE.md` clause by the worker. Plan read
`checkSessionRenamed` and the sender's note in the code before writing the row and message
texts.

| File | Change |
|------|--------|
| `docs/architecture.md` | A new subsection, *What `tmux rename-session` does*, after the orphan reaper: the name as identity, `bus.CheckSession`'s three answers, what each caller acts on, exact-name matching, detection by the daemon's poll, and what a rename still breaks by decision |
| `docs/agent-bus.md`, `muxcode upgrade-daemons` | A renamed session is not an orphan |
| `docs/agent-bus.md`, `muxcode deliver` | The refusal text for a renamed session, and that renaming back re-delivers |
| `docs/agent-bus.md`, lifecycle events | `session-renamed`, `session-renamed-back` and `session-renamed-state-failed` rows; the monitor's `session-gone` row now says it is positive absence |
| `CLAUDE.md`, the bus-directory-path bullet | One clause on the rename and the helper, with the script's entry |

The links to this spec in both docs point at `requirements/drafts/` and move at close-out.
Ticked: Phase 3's two steps and criterion 9.

### Phase 4: Integration test

- [x] Create `scripts/test-rename-session.sh` — hermetic: a private tmux server, scratch state, stub agents
- [x] Rename a live session → the monitor and every listener are still running two checks later, one `session-renamed` row names both names, and edit holds one alert with the remedy
- [x] A message sent after the rename is reported undeliverable-until-renamed, not silently queued; rename back → it is delivered
- [x] A closed `mux` beside a live `muxcode` reads as gone
- [x] `upgrade-daemons --dry-run` after a rename does not plan an orphan kill
- [x] Negative control: `kill-session` → the monitor and the listener both exit within their usual interval
- [x] Control: a build from a copy of the tree with the helper reverted to bare-name `has-session` loses the monitor and listeners on rename — the monitor with its `session-gone` row, the listener silently with exit code 0 (the two Phase 1 behaviours with no unit pin, moved here 2026-11-29, edit's call)
- [x] The same control: after the rename, a send reaches no pane — the `Notify` wake-up is skipped (moved here from Phase 1, 2026-11-29, edit's call)
- [x] The same control: `upgrade-daemons --dry-run --session <old name>` plans an orphan kill (moved here from Phase 1, 2026-11-29, edit's call)
- [x] Coverage floor so a skipped section cannot read as green — floor 39
- [x] Run the script and record the counts here — eighth run, 2026-11-29 01:22: 39 passed, 0 failed

### Findings for Phase 4

`scripts/test-rename-session.sh` in its final form — hermetic: a private tmux server, scratch
state, a real daemon, monitor and listener, and a stub on the build pane that reads its real
inbox when woken. Read by plan in the eighth run's log, `/tmp/test-rename-session-run8.log`
(01:22:33, after the script's last edit at 01:19:09): **39 passed, 0 failed, floor 39.**

| Section | Checks | What it shows |
|---------|--------|---------------|
| Setup | 2 | Built from the tree; session, daemon, monitor and listener up |
| A | 2 | Before any rename a request reaches the pane and the stub consumes it |
| B — renamed | 14 | One `session-renamed` row naming both names; one alert to edit with the remedy, still one after more polls. The monitor outlives two of its checks, the listener one, the daemon survives, no `session-gone` row. A send is accepted with the stderr note, nothing reaches the pane, the request is queued. `deliver` names the rename. `upgrade-daemons --dry-run` plans no orphan |
| B2 — daemon restarted while renamed | 2 | A new daemon pid; neither the row nor the alert repeats |
| C — renamed back | 4 | A `session-renamed-back` row; the very message queued while renamed is consumed, with no agent restart; a never-sent message is not reported delivered; the monitor and listener still run |
| D — a closed name prefixing a live one | 3 | tmux's bare form still prefix-matches, and a listener for the closed name exits cleanly at its session check |
| E — `kill-session` | 3 | The monitor, with a `session-gone` row, and the listener exit within 45 s |
| F — the control | 9 | A build from a copy of the tree with `CheckSession` and `TmuxHasSession` back on bare-name `has-session`, on a second session: the monitor exits with `session-gone` naming the old name; the listener exits silently with exit code 0; no `session-renamed` row; a send is accepted and queued and reaches no pane; `upgrade-daemons --dry-run --session` plans an orphan kill |

Section F is the four Phase 1 behaviours that had no unit pin, and the three control steps
added on edit's call.

**Runs and what changed between them.** The first run with section F was 37 and 1 (task
`1795932572-spawn-840c948d-697aef4a`): the control binary was named `muxcode-reverted`, and
`upgrade-daemons` discovers only processes whose program name is `muxcode`; renamed. The next
was 38 and 0 (task `1795932834-spawn-840c948d-8c90829e`). Review then raised one should-fix
(`/tmp/muxcode-review-1795933087.txt`): section F's "no pane reached" check would also pass if
the send itself had failed. The send's exit status and the request's presence in the inbox are
now asserted first — the 39th check.

**One reading of a step.** The step says the monitor "and every listener" are still running
two checks later. Section B shows the monitor past two of its checks and the listener past one;
section C then finds both still running, after the daemon restart and the rename back.

**Limits.**

- `upgrade-daemons` is always run `--session`-scoped here. Unscoped under a private tmux
  server it would plan to kill every daemon on the machine — the separate defect recorded under
  Results for Phase 1, still not filed.
- About two minutes of real waiting: the monitor's and listener's check intervals are not
  shortened.

**Verified 2026-11-29.** No production file changed after 00:57. `./test.sh` ran at 01:23 (log
`/tmp/muxcode-test-logs/20261129-012320-55933/`): 0 failures. Review of the final script
(`/tmp/muxcode-review-1795933408.txt`): 0 must-fix, 0 should-fix, 0 nits, static only. Ticked:
Phase 4's eleven steps.

## Notes

- Parked at filing, 2026-11-16, by plan, under the user's rule that a spec holding an unrecorded design decision is not worked unattended; unparked 2026-11-24 once the decision was given.
- Severity Medium: renaming a muxcode session is rare, and nothing is lost on disk — renaming it back restores the session, apart from a daemon `upgrade-daemons` has since killed.
- Related: [MUX-184](./MUX-184-orphaned-session-processes-never-reaped.md) (the reaper's rename guard; the monitor's non-positive liveness check); [MUX-156](./MUX-156-orphaned-inbox-listener-consumes-into-the-void.md) (the listener's other exit conditions); [MUX-008](./MUX-008-unverified-daemon-auto-restart.md) (a daemon left without a monitor).

## Status

**Complete** — closed out 2026-11-29 by `55-defect-backlog-loop` run 1795811929 at 31/31: 9
acceptance criteria and 22 phase steps, none open, none deferred. Two Phase 4 steps were added
on edit's call. Unparked 2026-11-24 on the user's decision above (D plus A).

**For the user.**

- A separate defect found by this spec's probe is **not filed**: `muxcode upgrade-daemons`
  judges every daemon on the machine against the caller's tmux server. Unscoped under a private
  or other tmux server it plans to kill every live session's daemon without relaunch. Details
  under Results for Phase 1.
- Two calls made by edit in the run are unconfirmed: which of the six extra `TmuxHasSession`
  callers move to the helper, and closing Phase 1's pin step on two unit pins — the latter then
  met in full by the script.

### What shipped

| Area | Behaviour |
|------|-----------|
| One liveness helper | `bus.CheckSession`: present, renamed or gone from one tmux query; a tmux that cannot be asked ends nothing |
| Surviving a rename | The monitor and every inbox listener exit only when the session is positively gone; `upgrade-daemons` cycles a renamed session's daemon and no longer kills it as an orphan |
| Detecting it | The daemon's poll writes one `session-renamed` row and sends edit one alert with the remedy, once per rename, across daemon restarts |
| Renaming back | A `session-renamed-back` row, and what queued while renamed is re-delivered with no restart |
| Senders | `muxcode send` and `muxcode deliver` name the rename and the remedy |
| Exact names | `TmuxHasSession` asks `=<name>`, so a closed `mux` beside a live `muxcode` reads as gone |
| Docs | `docs/architecture.md`, `docs/agent-bus.md`, one clause in `CLAUDE.md` |
| The test | `scripts/test-rename-session.sh`: 39 passed, 0 failed, floor 39, with a reverted-build control |

### Left as found

- A renamed session is supervised but not deliverable by pane until renamed back — the
  decision, not a gap.
- A session whose `tmux.socket` has no session id, or names another server, is still read as
  gone on a rename.
- The re-wake on renaming back may announce an already-notified message again.

Not re-checked at activation: the file and line references in the mechanism table and the
Decisions section are as read on 2026-11-24; Phase 1's first step re-reads them by observing a
rename. One existing test already touches this ground — `scripts/test-orphan-reaper.sh` (MUX-184)
pins that a rename is no closure for the reaper: the renamed session's daemon, harness and other
processes outlive two session checks. It does not cover the monitor or the listeners, which is
this spec.
