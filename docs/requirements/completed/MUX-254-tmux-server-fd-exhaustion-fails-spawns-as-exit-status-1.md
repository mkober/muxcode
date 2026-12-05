# MUX-254: A tmux Server Out of File Descriptors Fails Spawns as a Bare "exit status 1"

**Tracking:** [mkober/muxcode#297](https://github.com/mkober/muxcode/issues/297)

When the tmux server reaches its open-file limit it can create no more panes. muxcode reports
that as "splitting window: exit status 1", because it discards tmux's own error text. Nothing
warns as the limit approaches, and on macOS the default limit is reached at about eight muxcode
sessions.

Filed 2026-12-04 on the user's request relayed by edit ("file the tmux fd limit defect").

## Context

### What was observed

2026-12-04, session `muxcode`, `55-defect-backlog-loop` run
`1796412411-55-defect-backlog-loop-994ae7fd`. Times are local. Lifecycle rows read by plan from
`~/.config/muxcode/logs/muxcode.log`; the rest is as edit reported it.

| Time | Event | Source |
|------|-------|--------|
| 14:38:35 | `graph-spawn-replaced`: "implement worker spawn-0f802e44 completed before answering — replaced by spawn-e801bf38 (1/3)" | Log |
| 14:38:51 | `graph-spawn-replace-held`: "implement lost worker spawn-e801bf38 (completed): window unconfirmed (tmux list-windows -t muxcode: exit status 1)" | Log |
| 14:38:56 | `spawn-start-failed`: "spawn-2eda15c2 … failed (splitting window: exit status 1) — rolled back" | Log |
| 14:49:23 | `spawn-start-failed`: "spawn-ac89eaba … failed (splitting window: exit status 1) — rolled back" | Log |
| — | The node failed: "worker replacement failed after 0 of 1: splitting window: exit status 1" | Edit |
| — | spawn-03e65b95 was also lost within seconds. **Corrected by Phase 1:** it was the 14:49 retry's initial worker, not a third replacement, and it has no "completed before answering" row — only a `graph-spawn-replace-held` row ("lost worker … (completed)") | Edit; log, per Phase 1 |
| — | A `tmux split-window` run by hand printed "create pane failed: fork failed: Too many open files" | Edit |
| — | The tmux server (pid 3817) held 259 open descriptors against a soft limit of 256. Eight sessions held 243 panes | Edit |
| — | Closing two sessions brought it to 183 panes and 201 descriptors, and the retry spawned | Edit |

Read by plan at 14:55: `launchctl limit maxfiles` prints `256 unlimited`; the server, still pid
3817, holds 185 panes in 6 sessions.

### Cause

**1. tmux's error text is discarded.** Read by plan from `tools/muxcode/bus/spawn.go`,
`startSpawn`:

```go
if err := exec.Command("tmux", "new-window", "-t", session, "-n", spawnRole).Run(); err != nil {
...
if err := exec.Command("tmux", "split-window", "-h", "-t", session+":"+spawnRole).Run(); err != nil {
    return fmt.Errorf("splitting window: %v", err)
```

`.Run()` with no `Stderr` set drops what tmux printed. The error carries only the exit status.
`tools/muxcode` has 48 direct tmux call sites outside tests — 47 `exec.Command("tmux", …)` and one
`exec.CommandContext` — and only 2 of them keep tmux's text in the returned error; see
[Phase 1 findings](#phase-1-findings). (This line first said 34, the `bus` package's
`exec.Command` sites alone, with the stderr count still to come.)

**2. The limit is inherited and invisible.** A tmux server started from a macOS login session
inherits launchd's soft limit of 256 open files. Every pane holds a pty descriptor in the
server. A shell inside a pane reported `ulimit -n` of 1048576, so nothing a user or agent checks
from inside a pane shows the server's limit.

**3. Nothing measures it.** No muxcode check reads the server's descriptor count or pane count
against a limit. A muxcode session costs roughly 30 panes, so the default is reached at about
eight sessions.

**4. A second ceiling fails panes the same silent way** (found by Phase 1, added to scope
2026-12-04 on edit's request, under the user's rule that a defect found in a
`55-defect-backlog-loop` run is fixed in that run). The machine's pty limit —
`kern.tty.ptmx_max`, 511 on this Mac, shared by every tmux server and terminal — fails pane
creation with "fork failed: Device not configured". muxcode drops that text exactly as it drops
"Too many open files", so it too surfaces as a bare exit status. In scope: tmux's own text
reaches the error. Not in scope: an early warning for the pty ceiling.

### What exhaustion looks like from inside muxcode

| Symptom | Row |
|---------|-----|
| A spawn cannot start | `spawn-start-failed … splitting window: exit status 1` |
| A new worker's window never appears, and the registry refresh reads it as finished | `graph-spawn-replaced … completed before answering` |
| The daemon's own tmux query fails | `window unconfirmed (tmux list-windows -t muxcode: exit status 1)` |
| The node fails after replacements | "worker replacement failed after 0 of 1" |

None of these names the cause. The run failed twice on it before a hand-run command showed the
text.

Phase 1 ties only the first and last rows to exhaustion. The middle two — the lost worker and
the failed `list-windows` — were seen in the same minutes, but a reproduced exhausted server
still answers `list-windows`, so their cause is not established.

**Not established.** Whether popups and `muxcode reload` fail the same way at the limit, and
what each prints. Why the daemon's `list-windows` failed at 14:38, and whether exhaustion caused
the workers lost within seconds of launch — Phase 1 found that `list-windows` still works on an
exhausted server.

**Settled by Phase 1** (see [Phase 1 findings](#phase-1-findings)): `new-session` fails at the
limit with the same text as `new-window`; and the redrive question — there was one "completed
before answering" replacement row, not three, and no start failure spent budget.

### Blast radius

- Any machine running several muxcode sessions on one tmux server. macOS by default; a Linux
  server with a low `nofile` limit the same way.
- Every road that creates a pane: spawns, graph workers, session launch, splits, popups.
- The failure is environmental and machine-wide. It is reported per session as an unexplained
  spawn failure, so each session diagnoses it alone.

### Family

- [MUX-195](../completed/MUX-195-graph-runs-never-reuse-idle-workers.md) — one worker per run
  and the `MUXCODE_SPAWN_MAX_WORKERS` cap. That cap is per role in one session; this limit is
  per tmux server across all of them.
- [MUX-184](../completed/MUX-184-orphaned-session-processes-never-reaped.md) — the orphan reaper,
  which removes dead sessions' processes. Fewer leaked panes delays this limit and does not
  remove it.
- [MUX-242](../backlog/MUX-242-session-memory-footprint-has-no-reclamation-path.md) — a session's
  footprint only grows. Panes are part of that footprint.

## Decisions

### Open — the user's

| # | Question | What bears on it |
|---|----------|------------------|
| 1 | **Should muxcode raise the limit itself when it starts a tmux server** (for example, launching tmux under a higher `ulimit -n`)? | It would remove the problem for servers muxcode starts. It changes a process-wide resource limit for a server the user may also use outside muxcode, and it does nothing for a server already running. The hard limit on macOS is unlimited, so the raise itself would succeed |

This spec is written so that no phase waits on Decision 1: it reports the cause and warns before
the limit. Raising the limit is out of scope until the user answers; a yes is added here or
filed on its own.

### Plan's proposals — for the user to correct

| # | Question | Proposal |
|---|----------|----------|
| 2 | How is exhaustion detected? | Two signals. After the fact: tmux's own text, "Too many open files", in a failed command's stderr — certain, and available everywhere. Before the fact: the server's descriptor count against its limit where Phase 1 finds both readable, else the server's pane count against a configurable threshold |
| 3 | Who is told, and how often? | One alert to edit per episode, naming the count, the limit and both remedies: close sessions, or raise the limit (`launchctl limit maxfiles` on macOS) and restart the tmux server. One lifecycle row. A `muxcode diagnose` finding and a `muxcode session status` line |
| 4 | Does a spawn failure from exhaustion spend the replacement budget? | No. A start that fails on exhaustion fails its node at once, naming the cause, and replaces nothing |

## Requirements

### Acceptance criteria

- [x] A failed `tmux` command in spawn start reports tmux's own error text in the returned error,
      the `spawn-start-failed` row and the node's failure output
- [x] Every muxcode call that creates a tmux session, window or pane reports tmux's error text
      on failure
- [x] A spawn that fails on the pty ceiling (`kern.tty.ptmx_max`) reports tmux's own text,
      "fork failed: Device not configured", in the returned error and the `spawn-start-failed`
      row, not a bare exit status — added 2026-12-04. The script cannot exhaust the machine's
      ptys, so this one is shown with a stubbed tmux failure. No early warning is required for
      this ceiling
- [x] A pane-creating command that fails with tmux's "Too many open files" text writes one
      lifecycle row naming exhaustion and sends edit one alert per episode with both remedies
- [x] Before exhaustion, crossing the warning threshold writes one row and one alert per episode,
      naming the count and the limit or threshold
- [x] **Negative control:** a pane-creating command that fails for another reason (a missing
      session) reports its text and raises no exhaustion row or alert
- [x] **Negative control:** a server below the threshold raises nothing
- [x] A graph spawn node whose start fails on exhaustion fails once, naming the cause, with no
      replacement attempted and no `completed before answering` row
- [x] `muxcode diagnose <role>` and `muxcode session status` report a server at or near its limit
- [x] The install and configuration docs state the limit, how to read it and how to raise it
- [x] `docs/architecture.md` and `CLAUDE.md` state the check and its rows

Ticked by plan 2026-12-04 on the acceptance worker's evidence, checked against the script's own
check names, the run agent's history row and the tree. The run is
`scripts/test-tmux-fd-exhaustion.sh`, 55 passed, 0 failed (floor 55), run task
`1796443478-spawn-bf21c314-1d0c8de0`; its sections are lettered as in the script.

| Criterion | Rests on |
|-----------|----------|
| Spawn start reports tmux's text in the error, the row and the node's output | Section C (output and `spawn-start-failed` row); section D (the node's failure) |
| Every pane-creating call reports tmux's text | An audit, repeated by plan: every `new-session`, `new-window`, `split-window` and `display-popup` site in `tools/muxcode` runs through `runTmux`, directly or by the shared runners. Unit test `TestTmuxErrorCarriesStderr`. Only the spawn road is shown end to end (C, B, and the control P) |
| The pty ceiling's text in the error and the row | **Unit test only**, as the criterion allows: `TestAbortSpawnStartNamesExhaustion`, table-driven over both ceilings with a stubbed tmux failure. No script covers it |
| "Too many open files": one row, one alert per episode, both remedies | Section C, including the second failed spawn that adds neither |
| The early warning: one row and one alert per episode, naming the count and the limit | Section E, including the silent renewal. The script asserts the alert names the open-file limit; the count is in the row's text by construction (`TmuxLoad.String`) and is not asserted separately |
| Negative control: another failure raises nothing | Section B — tmux's "can't find" text, no ceiling, row, alert or episode |
| Negative control: below the threshold raises nothing | Section A |
| A graph spawn node fails once, naming the cause, with no replacement and no "completed before answering" row | Section D |
| `diagnose` and `session status` report it | Sections A (nothing reported), C (critical; the exhausted limit) and E (warning) |
| Install and configuration docs | `docs/configuration.md` and `install.sh`, read by plan |
| `docs/architecture.md` and `CLAUDE.md` | Read by plan |

One exception the worker's audit names: the split modal's own shell line runs
`tmux -L muxcode-modal …` inside the popup. It is not a muxcode call returning an error; tmux's
stderr prints straight into the popup.

### Key files

| File | Relevance |
|------|-----------|
| `tools/muxcode/bus/spawn.go` | `startSpawn` — the two calls that dropped the text |
| `tools/muxcode/bus/tmux.go` | The tmux helpers; where a shared run-with-stderr belongs |
| `tools/muxcode/bus/launcher.go`, `bus/launch.go` | Session and window creation |
| `tools/muxcode/bus/graph_exec.go` | Worker replacement and its budget |
| `tools/muxcode/bus/diagnose.go` | The new finding |
| `tools/muxcode/daemon/daemon.go` | The periodic check and the alert |
| `docs/configuration.md`, `install.sh` | Where the limit is documented |
| `scripts/test-tmux-fd-exhaustion.sh` | New |

## Implementation

### Phase 1: Evidence

- [x] Count the `exec.Command("tmux", …)` call sites that drop stderr, and list the ones that
      create a session, window or pane
- [x] Establish how the tmux server's open-descriptor count and its limit can be read on macOS
      and Linux with the standard library and tools already required; record what cannot be
      read, and so whether the early warning uses descriptors or panes
- [x] Reproduce on a private tmux server started under a low `ulimit -n`: record what
      `split-window`, `new-window`, `new-session` and `list-windows` each print and return at
      the limit
- [x] Record, from the 2026-12-04 run, whether each "completed before answering" replacement
      spent redrive budget

Verified by plan 2026-12-04 on the findings below. This phase is evidence only: no production
code changed and it has no pass counts. Plan confirmed the call-site count against the tree, the
single `graph-spawn-replaced` row in the lifecycle log, and that the run history holds both
evidence tasks; the reproduction's outputs are as the worker quoted them.

#### Phase 1 findings

Gathered 2026-12-04 by the edit worker of run `1796412411`, node `implement`, and recorded here
by plan as reported. Plan re-checked only the call-site count, the two `CombinedOutput` lines and
the `spawn.go` sites against the tree; the reproductions and the log reading are the worker's.

**1. tmux call sites that drop stderr.** Counted with a Go AST scan plus grep, non-test files
under `tools/muxcode`.

- 48 direct sites: 47 `exec.Command("tmux", …)` and 1 `exec.CommandContext`
  (`bus/selfupgrade.go:897`), in 23 files — the `exec.Command` sites span 22 and the
  `CommandContext` site is the 23rd. The 48 include the three shared helpers in `bus/tmux.go`.
- Only 2 keep tmux's text in the returned error, both through `CombinedOutput`:
  `bus/reaper.go:821` (`list-sessions`) and `bus/selfupgrade.go:897` (`source-file`). Neither
  creates anything.

| Helper | What happens to tmux's stderr |
|--------|-------------------------------|
| `TmuxRun` | Goes to the process's own stderr — a terminal for a CLI call, nowhere useful in the daemon. Returns a bare exit status |
| `TmuxRunQuiet` | Discarded |
| `TmuxOutput` | `.Output()`: the `*ExitError` carries `Stderr`, but formats as "exit status 1" under `%v` and `%w` |

Sites that create a session, window, pane or popup — every one loses tmux's text:

| Site | Command | How it runs | What the caller does with the error |
|------|---------|-------------|-------------------------------------|
| `bus/spawn.go:401` | `new-window` | `.Run()`, no `Stderr` | Spawns and graph workers |
| `bus/spawn.go:407` | `split-window` | `.Run()`, no `Stderr` | The 14:38 failure |
| `bus/tmux.go:112` `TmuxNewSession` | `new-session` | `TmuxRun` | `bus/launcher.go:281` wraps it as "new session: %w" |
| `bus/tmux.go:124` `TmuxNewWindow` | `new-window` | `TmuxRun` | `bus/launcher.go:300` prints a warning and continues |
| `bus/tmux.go:129` `TmuxSplitWindow` | `split-window` | `TmuxRun` | `bus/launcher.go:380` ignores it |
| `bus/control_pane.go:94` | `split-window` | `tmuxOutputRunner`, `.Output()` | — |
| `bus/mode.go:310`, `:316` | `new-window` | `TmuxRunQuiet` | Hold-window agents; the fallback's error is ignored |
| `bus/mode.go:340` | `split-window` | `TmuxRunQuiet` | Ignored |
| `bus/modal.go:624` | `display-popup` | `TmuxRun` | — |
| `bus/popup.go` `OpenPopup` | `display-popup` | `TmuxRun` | — |

The daemon's 14:38 "window unconfirmed (tmux list-windows -t muxcode: exit status 1)" came from
`bus/spawn.go:548`, `LookupSpawnWindow`, which uses `.Output()`.

**2. Reading the server's descriptor count and limit.** Both are readable on both systems, so the
early warning can use descriptors.

| What | macOS | Linux |
|------|-------|-------|
| Server pid | `tmux display-message -p '#{pid}'` | Same |
| Descriptor count | `lsof -p <pid>`, numeric-FD rows (`lsof` ships with macOS) | `/proc/<pid>/fd` (`os.ReadDir`) |
| Limit | `tmux run-shell "ulimit -n > <file>"` — the child inherits the server's limit | Same; also `/proc/<pid>/limits`, "Max open files" |

- The `run-shell` reading was verified on private servers: it returned 48, 96, 160 and 256 for
  servers started under those limits.
- Live server, pid 3817, at 22:09: 192 descriptors, 186 panes, 6 sessions.
- **Not a reading of the server's limit:** `launchctl limit maxfiles` (`256 unlimited`) is only
  the default a server started from the login session inherits; a shell's own `ulimit -n`
  (1048576 in an agent's Bash) says nothing about the server.
- **Cannot be read:** no standard-library road reads another process's rlimit on macOS, and
  `/proc` is absent there.
- **Caveat on the limit reading:** at the limit `run-shell` itself fails (finding 3), so the limit
  must be read before exhaustion.
- Pane count stays a cheap fallback: descriptors ran at panes + 6 at every limit measured.

**A second ceiling, not in this spec until now:** the machine's pty limit,
`kern.tty.ptmx_max` = 511 on this Mac, with 221 in use at 22:12. It is machine-wide, across every
tmux server and terminal. Exhausting it fails pane creation with
"fork failed: Device not configured" (ENXIO), not "Too many open files".

**3. Reproduction.** Private tmux 3.8 servers on Darwin, each started under `ulimit -n <limit>`
and filled with `new-window -d 'sleep 99999'` until the first failure. Scripts
`/tmp/mux254-repro2.sh` and `/tmp/mux254-repro3.sh`, run by the run agent (tasks
`1796440258-spawn-bf21c314-b626332f` and `1796440318-spawn-bf21c314-1d986090`).

| Limit | Outcome |
|-------|---------|
| 96 | First failure after 85 windows, at 92 descriptors. The server survives |
| 160 | First failure after 149 windows, at 156 descriptors. The server survives |
| 48 | The client reported "server exited unexpectedly" after 14 to 16 windows, but the server did **not** exit: it stopped answering clients and stayed alive. Seen twice (pids 4374 and 22450, both still running after their scripts ended; the run agent killed both) |
| 256 | Confounded by the pty ceiling — earlier test servers still held about 290 ptys — so every pane creation failed with "fork failed: Device not configured". This is how the second ceiling was found |

At the limit, on the 96 and 160 servers:

| Command | Returns | Prints |
|---------|---------|--------|
| `split-window` | 1 | "create pane failed: fork failed: Too many open files" |
| `new-window` | 1 | "create window failed: fork failed: Too many open files" |
| `new-session -d` | 1 | "create window failed: fork failed: Too many open files" |
| `run-shell` | 1 | "failed to run command: true" |
| `list-windows`, `list-sessions`, `has-session`, `display-message -p`, `capture-pane -p`, `send-keys` | 0 | All still work |

- `kill-window` frees one descriptor and the next `new-window` succeeds at once: the episode ends
  as soon as a descriptor is freed.
- **Exhaustion alone does not make `list-windows` fail.** The 14:38
  "list-windows … exit status 1" and "pane capture failed: exit status 1" had another cause, or a
  harder state than these reproductions reached. Not established.
- **Negative control** (a healthy server): `new-window -t nosuch` prints
  "can't find window: nosuch"; `split-window -t nosuch:0` and `list-windows -t nosuch` print
  "can't find session: nosuch"; a duplicate `new-session` prints "duplicate session: a"; a control
  `new-window` succeeds. None carries the exhaustion text.

**4. The 2026-12-04 run and the redrive budget.** From the lifecycle log and
`bus/graph_exec.go`, `replaceLostWorkers`; a re-arm resets `Redrives` to 0 (`graph_run.go:679`).

| Pass | Worker | What happened | Budget spent |
|------|--------|---------------|--------------|
| 14:38 | spawn-0f802e44 | Lost 14 s after launch, read as completed; replaced by spawn-e801bf38 — the only `graph-spawn-replaced` row | 1 of 3 |
| 14:38 | spawn-e801bf38 | Lost in turn | — |
| 14:38 | spawn-2eda15c2 | Its replacement; failed at start ("splitting window: exit status 1"). `failClosed` failed the node at once: "worker replacement failed after 0 of 1" | None |
| 14:49 | spawn-03e65b95 | The retry's initial worker (node re-armed, `Redrives` reset). Lost 4 s after launch; a `graph-spawn-replace-held` row only | — |
| 14:49 | spawn-ac89eaba | Its replacement; failed at start, and the node failed at once again | None |

A start failure never spends the budget, because `failClosed` fails the node on the first one.
The cost was two failed passes and two run failures needing a retry. The 1 of 3 that was spent
went on a worker lost within seconds of launch; whether exhaustion caused that loss is not
established, given that `list-windows` survives exhaustion.

**What this bears on later phases** — recorded for the phase workers and the user; no criterion
or step is reworded here:

- **Classification (Phase 3, Decision 2):** classify on both texts — "Too many open files" (the
  descriptor limit) and "Device not configured" (the pty ceiling). The acceptance criteria and
  Phase 5 named only the first; a criterion for the pty ceiling's text was added the same day
  (Cause 4), without an early warning.
- **Early warning (Decision 2):** it can be descriptor-based on both systems.
- **Decision 4:** its proposal is already how a start failure behaves — the node fails at once
  and spends nothing. What is missing is the cause in the failure text. The "no
  `completed before answering` row" criterion concerns the lost-worker road, whose link to
  exhaustion is not established.
- **A wedged server** is possible at a very low limit: alive, and answering no client. Out of
  scope as recovery; a check that asks the server must not hang on it.

### Phase 2: Report tmux's own words

- [x] One helper runs a tmux command and returns its stderr in the error; `startSpawn`'s
      `new-window` and `split-window` use it
- [x] Every pane-creating call site Phase 1 lists uses it
- [x] Unit tests: a failing command's text reaches the error; a passing command is unchanged

Verified by plan 2026-12-04 against the tree; build, `./test.sh` and review (0 findings) passed
after the change. Unit-level only — the acceptance criteria wait for Phase 5's script.

| What | Where |
|------|-------|
| The helper | `runTmux(stdout, echo, args...)` in `bus/tmux.go`. A failure returns a `*TmuxError` (`Args`, `Stderr`, `Err`) whose text is "<exit status>: <tmux's text>" and which unwraps to the underlying error |
| Spawn start | `bus/spawn.go`: `new-window` and `split-window` call it and wrap with `%w`, so the error reads "splitting window: exit status 1: create pane failed: fork failed: Too many open files" |
| The shared runners | `TmuxRun`, `TmuxRunQuiet` and `TmuxOutput` all go through it, which covers `TmuxNewSession`, `TmuxNewWindow`, `TmuxSplitWindow`, the control pane's split, the hold window and both popups. `TmuxRun` still echoes stderr to the terminal; `TmuxRunQuiet` still echoes nothing |
| `LookupSpawnWindow` | Uses it too — the road behind the 14:38 "window unconfirmed" row |
| Tests | `bus/tmux_error_test.go`: `TestTmuxErrorCarriesStderr` and `TestTmuxPassingCommandUnchanged`, against a fake `tmux` on `PATH` |

**Behaviour changes beyond the text**, as the worker reported and plan read in the code: two
sites that ignored a creation failure now return it. A failed split in session launch
(`bus/launcher.go`) returns "splitting <window>: …", and the hold window's fallback `new-window`
and its split (`bus/mode.go`) return "creating hold window …" and "splitting hold window …".

### Phase 3: Detect and tell

- [x] A function classifies a tmux error as exhaustion from its text
- [x] A function reports the server's load against its limit or threshold, by Phase 1's finding,
      or that it cannot tell
- [x] The daemon checks it periodically and, on a threshold crossing or an exhaustion error,
      writes one row and sends edit one alert per episode with both remedies
- [x] A spawn start that fails on exhaustion fails its node naming the cause and attempts no
      replacement
- [x] `muxcode diagnose` and `muxcode session status` report it
- [x] Unit tests: classification with a negative control; one alert per episode; the episode
      ends when the load falls back; the unreadable case says so once

Verified by plan 2026-12-04 against the tree (`bus/tmux_exhaust.go` and its wiring); build,
`./test.sh` and review passed after the change. The review's two earlier findings — racing
episode updates across processes, and one episode shared by both ceilings — were fixed before
this verification. Unit-level only: the acceptance criteria wait for Phase 5's script.

| Step | Where | Notes |
|------|-------|-------|
| Classify | `ClassifyTmuxExhaustion` | Reads only a `*TmuxError`'s stderr. "Too many open files" is the server's open-file limit, "Device not configured" the machine's pty ceiling, anything else nothing. The same text from muxcode's own file work is not blamed on tmux |
| Load | `ReadTmuxLoad` | Count from `/proc/<pid>/fd`, else `lsof`; limit from `/proc/<pid>/limits`, else a `run-shell` child, cached per server pid. Every probe is bounded by a 3 s timeout, so a wedged server cannot hang the check. A failure says why it cannot tell |
| Threshold | `MUXCODE_TMUX_FILES_WARN_PCT` | Default 85 (percent of the limit) |
| Daemon | `checkTmuxLoad`, every 60 s, through `bus.TmuxLoadWatch` | Rows `tmux-files-warning`, `tmux-exhausted`, `tmux-load-recovered`, and `tmux-load-unreadable` once per stretch. One event to edit (action `tmux-exhaustion`) on opening or on escalating from warning to exhausted; renewals are silent |
| Episode state | `tmux-exhaustion.json` in the bus dir, keyed by ceiling, updated under a per-session lock | Shared by the daemon and any CLI whose pane creation failed. A file-limit episode ends when the load falls below the threshold; a pty or unreadable episode ends after 600 s with no new failure |
| Creators | `NoteTmuxFailure` | Wraps an exhaustion error as "<ceiling> reached — <tmux's text>" and reports the episode. Called from spawn start (`abortSpawnStart`), session launch, the control pane, the hold window and both popups |
| Reporting | `checkTmuxServerLoad` in `bus/diagnose.go`; `FormatTmuxServerStatus` in `muxcode session status` | — |
| Tests | `bus/tmux_exhaust_test.go`, 12 tests | Including `TestClassifyTmuxExhaustion`, `TestNoteTmuxFailureAlertsOncePerEpisode`, `TestTmuxLoadWatchEpisode`, `TestTmuxLoadWatchUnreadable`, `TestAbortSpawnStartNamesExhaustion`, `TestTmuxEpisodeConcurrentProcesses`, `TestTmuxProbeTimesOut` |

**On the "no replacement" step:** nothing new stops a replacement. As Phase 1 found, the graph's
`failClosed` already fails the node on the first start failure; what this phase adds is the cause
in that failure's text and in the `spawn-start-failed` row. The node-level behaviour is not unit
tested here — Phase 5's graph check is what shows it.

**Beyond the spec's wording:** the pty ceiling gets its own exhaustion row and alert, with its
own remedy (`sysctl kern.tty.ptmx_max`), though the criterion added for it asks only that tmux's
text surface. No early warning exists for it, as agreed.

### Phase 4: Docs

- [x] `docs/configuration.md` and `install.sh`'s output: the limit, how to read it, how to raise
      it, and that a running server keeps the limit it started with
- [x] `docs/architecture.md`, `docs/agent-bus.md` and `CLAUDE.md`: the check, the rows, the
      threshold setting and the new script

Verified by plan 2026-12-04. Plan wrote the three `docs/` files, from the code's own strings;
the edit worker wrote `install.sh` and the `CLAUDE.md` line, which plan read.

| File | What it gained |
|------|----------------|
| [`docs/configuration.md`](../../configuration.md#tmux-server-open-file-limit) | "tmux server open-file limit": both ceilings, reading and raising them, the running server keeping its limit, `MUXCODE_TMUX_FILES_WARN_PCT`; the two episode files in the bus directory listing |
| [`docs/architecture.md`](../../architecture.md#tmux-exhaustion) | "tmux exhaustion" under Daemon watchdogs; `tmux-exhaustion` in the diagnostics failure modes, now nineteen |
| [`docs/agent-bus.md`](../../agent-bus.md#muxcode-diagnose) | `session status` lines, the `tmux_server` field and finding in `diagnose`, four lifecycle rows, the script's name |
| `CLAUDE.md` | One line under "Health and operations" |
| `install.sh` | Reports the shell's `ulimit -n`; warns below 1024 with the raise and restart steps |

The script the docs name, `scripts/test-tmux-fd-exhaustion.sh`, does not exist until Phase 5,
which also adds its `docs/integration-tests.md` entry.

### Phase 5: Integration test

- [x] Create `scripts/test-tmux-fd-exhaustion.sh`: muxcode built from the tree, a private tmux
      server started under a low `ulimit -n`, a scratch daemon, a stub agent
- [x] Test: with the server filled to its limit, `muxcode spawn start` fails with tmux's
      "Too many open files" text in its output and in the `spawn-start-failed` row — section C
- [x] Test: one exhaustion row and one alert to edit naming both remedies; a second failed spawn
      adds neither — section C
- [x] Test: a graph spawn node at the limit fails once naming the cause, with no replacement row
      — section D
- [x] Test: below the limit and past the threshold, the early warning is raised once — section E
- [x] **Negative control:** a spawn into a missing session fails with tmux's text and no
      exhaustion row or alert — section B
- [x] **Negative control:** on a server below the threshold a spawn starts and nothing is raised
      — section A
- [x] **Control:** a build from a copy with Phase 2's helper reverted reports
      "splitting window: exit status 1" — the 2026-12-04 outcome — section P
- [x] The user's own tmux server gains no session and no pane during the run — section U
- [x] Coverage floor; run it and record the counts here — floor 49 at verification, 55 since;
      runs below

Verified by plan 2026-12-04: the script and its sections read in the tree, the run's counts taken
from the run agent's history row and log. Only a unit test file changed after that run, so it
stands for the current tree; `./test.sh` passed after that change.

#### Phase 5 run

Recorded by plan 2026-12-04 from the phase worker's report, checked against the script, the run
agent's history row and the run's log. The boxes above are left for `verify-spec`.

| Script | Result | When |
|--------|--------|------|
| `scripts/test-tmux-fd-exhaustion.sh` | 49 passed, 0 failed, 49 checks (floor 49), `EXIT=0` | 2026-12-04 22:58, run task `1796442988-spawn-bf21c314-8d7609e0` |
| The same, with six checks added | 55 passed, 0 failed, 55 checks (floor 55), `EXIT=0` | 2026-12-04 23:06, run task `1796443478-spawn-bf21c314-1d0c8de0` |

The six checks added after Phase 5 was verified, raising the floor from 49 to 55: `diagnose` with
no tmux finding and `session status` with no warning on the healthy server (A); `diagnose`
critical and `session status` naming the exhausted limit (C); no "completed before answering"
row for the graph node (D); `diagnose` warning and the `session status` warning line past the
threshold (E). The run agent found `git status` identical before and after the second run. The
figures below are from the first run.

- The private server, started under `ulimit -n 96`, refused window 83 after 82 windows.
- After one window was freed it held 93 of 96 descriptors; section E ran at 86 of 96.
- Section A's healthy server held 12 of 96.
- The run agent's post-check found no tmux server and no `/tmp/tfd-*` directory left behind.
- The version check was skipped, as designed for an untagged development build.

The script does not cover the pty ceiling: it cannot exhaust the machine's ptys. That criterion
rests on unit tests. At the time of this run they fell short of it —
`TestAbortSpawnStartNamesExhaustion` used only the open-file text — and plan told the phase
worker. **Closed the same hour:** the test is now table-driven over both ceilings, and its pty
case asserts "Device not configured" and "machine's pty ceiling reached" in the returned error
and in the `spawn-start-failed` row. `./test.sh` passed after the change.

The catalog entry is at
[`docs/integration-tests.md`](../../integration-tests.md#test-tmux-fd-exhaustion).

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-254-tmux-server-fd-exhaustion-fails-spawns-as-exit-status-1 | 33m | 2026-12-04 23:08 |

## Out of scope

- Raising the limit from muxcode — Decision 1, the user's.
- Reducing how many panes a session holds — MUX-242.
- Recovering a server already at its limit. The remedy is the user's: close sessions, or raise
  the limit and restart the server.

## Status

**Complete** — closed out 2026-12-04 by `55-defect-backlog-loop` run `1796412411`, which activated
it the same day; 36/36, all five phases and all eleven acceptance criteria ticked. One criterion added for the pty ceiling. Filed the same day. Not parked: no phase waits on Decision 1.
Decisions 2 to 4 stand on plan's proposals, unconfirmed.
