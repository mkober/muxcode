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
| — | A third replacement, spawn-03e65b95, was also marked "completed before answering" within seconds | Edit |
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
The `bus` package has 34 `exec.Command("tmux", …)` call sites outside tests; how many of them
drop stderr the same way is not counted yet. Phase 1 counts them.

**2. The limit is inherited and invisible.** A tmux server started from a macOS login session
inherits launchd's soft limit of 256 open files. Every pane holds a pty descriptor in the
server. A shell inside a pane reported `ulimit -n` of 1048576, so nothing a user or agent checks
from inside a pane shows the server's limit.

**3. Nothing measures it.** No muxcode check reads the server's descriptor count or pane count
against a limit. A muxcode session costs roughly 30 panes, so the default is reached at about
eight sessions.

### What exhaustion looks like from inside muxcode

| Symptom | Row |
|---------|-----|
| A spawn cannot start | `spawn-start-failed … splitting window: exit status 1` |
| A new worker's window never appears, and the registry refresh reads it as finished | `graph-spawn-replaced … completed before answering` |
| The daemon's own tmux query fails | `window unconfirmed (tmux list-windows -t muxcode: exit status 1)` |
| The node fails after replacements | "worker replacement failed after 0 of 1" |

None of these names the cause. The run failed twice on it before a hand-run command showed the
text.

**Not established.** Whether popups, session launch and `muxcode reload` fail the same way at
the limit, and what each prints. Whether the three "completed before answering" replacements
each spent a share of the run's redrive budget on a failure no retry could fix.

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
- [MUX-242](./MUX-242-session-memory-footprint-has-no-reclamation-path.md) — a session's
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

- [ ] A failed `tmux` command in spawn start reports tmux's own error text in the returned error,
      the `spawn-start-failed` row and the node's failure output
- [ ] Every muxcode call that creates a tmux session, window or pane reports tmux's error text
      on failure
- [ ] A pane-creating command that fails with tmux's "Too many open files" text writes one
      lifecycle row naming exhaustion and sends edit one alert per episode with both remedies
- [ ] Before exhaustion, crossing the warning threshold writes one row and one alert per episode,
      naming the count and the limit or threshold
- [ ] **Negative control:** a pane-creating command that fails for another reason (a missing
      session) reports its text and raises no exhaustion row or alert
- [ ] **Negative control:** a server below the threshold raises nothing
- [ ] A graph spawn node whose start fails on exhaustion fails once, naming the cause, with no
      replacement attempted and no `completed before answering` row
- [ ] `muxcode diagnose <role>` and `muxcode session status` report a server at or near its limit
- [ ] The install and configuration docs state the limit, how to read it and how to raise it
- [ ] `docs/architecture.md` and `CLAUDE.md` state the check and its rows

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

- [ ] Count the `exec.Command("tmux", …)` call sites that drop stderr, and list the ones that
      create a session, window or pane
- [ ] Establish how the tmux server's open-descriptor count and its limit can be read on macOS
      and Linux with the standard library and tools already required; record what cannot be
      read, and so whether the early warning uses descriptors or panes
- [ ] Reproduce on a private tmux server started under a low `ulimit -n`: record what
      `split-window`, `new-window`, `new-session` and `list-windows` each print and return at
      the limit
- [ ] Record, from the 2026-12-04 run, whether each "completed before answering" replacement
      spent redrive budget

### Phase 2: Report tmux's own words

- [ ] One helper runs a tmux command and returns its stderr in the error; `startSpawn`'s
      `new-window` and `split-window` use it
- [ ] Every pane-creating call site Phase 1 lists uses it
- [ ] Unit tests: a failing command's text reaches the error; a passing command is unchanged

### Phase 3: Detect and tell

- [ ] A function classifies a tmux error as exhaustion from its text
- [ ] A function reports the server's load against its limit or threshold, by Phase 1's finding,
      or that it cannot tell
- [ ] The daemon checks it periodically and, on a threshold crossing or an exhaustion error,
      writes one row and sends edit one alert per episode with both remedies
- [ ] A spawn start that fails on exhaustion fails its node naming the cause and attempts no
      replacement
- [ ] `muxcode diagnose` and `muxcode session status` report it
- [ ] Unit tests: classification with a negative control; one alert per episode; the episode
      ends when the load falls back; the unreadable case says so once

### Phase 4: Docs

- [ ] `docs/configuration.md` and `install.sh`'s output: the limit, how to read it, how to raise
      it, and that a running server keeps the limit it started with
- [ ] `docs/architecture.md`, `docs/agent-bus.md` and `CLAUDE.md`: the check, the rows, the
      threshold setting and the new script

### Phase 5: Integration test

- [ ] Create `scripts/test-tmux-fd-exhaustion.sh`: muxcode built from the tree, a private tmux
      server started under a low `ulimit -n`, a scratch daemon, a stub agent
- [ ] Test: with the server filled to its limit, `muxcode spawn start` fails with tmux's
      "Too many open files" text in its output and in the `spawn-start-failed` row
- [ ] Test: one exhaustion row and one alert to edit naming both remedies; a second failed spawn
      adds neither
- [ ] Test: a graph spawn node at the limit fails once naming the cause, with no replacement row
- [ ] Test: below the limit and past the threshold, the early warning is raised once
- [ ] **Negative control:** a spawn into a missing session fails with tmux's text and no
      exhaustion row or alert
- [ ] **Negative control:** on a server below the threshold a spawn starts and nothing is raised
- [ ] **Control:** a build from a copy with Phase 2's helper reverted reports
      "splitting window: exit status 1" — the 2026-12-04 outcome
- [ ] The user's own tmux server gains no session and no pane during the run
- [ ] Coverage floor; run it and record the counts here

## Out of scope

- Raising the limit from muxcode — Decision 1, the user's.
- Reducing how many panes a session holds — MUX-242.
- Recovering a server already at its limit. The remedy is the user's: close sessions, or raise
  the limit and restart the server.

## Status

**Backlog** — filed 2026-12-04, 0/35, not started. Not parked: no phase waits on Decision 1.
Decisions 2 to 4 stand on plan's proposals, unconfirmed.
