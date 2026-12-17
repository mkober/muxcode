# MUX-243: A Halt Request Does Not Stop an Agent's Work, and a Reload Brings It Back

**Tracking:** [mkober/muxcode#256](https://github.com/mkober/muxcode/issues/256)

**Split from:** [MUX-157](../completed/MUX-157-role-boundary-an-agent-can-ignore.md) — its "a halt that halts"
criterion and Phase 3, moved here on the user's decision of 2026-11-24 relayed by edit.

There is no halt. An agent told to stop is sent an ordinary bus request whose action happens to be
named `halt-authoring`; whether it stops is the model's choice. On 2026-09-08 edit sent one to a
test agent that was authoring source, the agent kept writing, edit reloaded it, and the reloaded
agent wrote a fourth attempt. Two containment steps, neither of which is a mechanism.

## Context

### Observed (2026-09-08, session `muxcode`)

From [MUX-157](../completed/MUX-157-role-boundary-an-agent-can-ignore.md)'s timeline; the lifecycle rows were
verified there, the message-level account is edit's.

| When | What |
|------|------|
| 18:52:53–56 | `halt-authoring` request from edit to test. The daemon marks the task *succeeded* 3 s after `force-respond-notify test: rung 0 fired` — a status-line echo, not a reply ([MUX-154](../completed/MUX-154-codex-status-line-closes-tracked-tasks.md)) |
| 18:55:23 | A write to `bus/graph_exec_test.go` follows the halt |
| 19:04:00 | `agent-reload test: codex→codex` — the same-provider reload |
| 19:05 | Attempt 4 is written after the halt and the reload |

### Mechanism

| Fact | How established |
|------|-----------------|
| No `halt` action, command or task state exists in the bus or CLI | Read by plan 2026-11-24: `grep '"halt'` over `tools/muxcode/bus` and `cmd` (non-test) finds nothing |
| A halt is therefore a request like any other — delivered, and obeyed or not | Follows from the above |
| What a reload preserves has changed since the incident: [MUX-196](../completed/MUX-196-agent-launch-expires-in-flight-graph-dispatch.md) made a launch **keep** an unread dispatch (`inflight-task-kept`), clear one the agent read and never answered (`inflight-task-cleared`) and **re-send** it when a graph run owns it (`graph-dispatch-resent`) | `CLAUDE.md`, `test-reload-keeps-dispatch`; not re-read in code for this spec |
| So today a reload, by design, hands unread work back to the relaunched agent — the opposite of what a halt wants | Inferred from the row above; Phase 1 confirms it |
| A Claude agent relaunched by the daemon is resumed into its conversation (`--resume`), which carries the work in the model's own context whatever the bus holds | `CLAUDE.md` (MUX-139); the 2026-09-08 agent was Codex, where this was not the road |

### Undecided — the design is not recorded

Nobody has chosen what a halt **is**. MUX-157 proposed "cancel the role's in-flight tasks and mark
the carrying request `halted`", as a starting point, not a decision. Open:

| # | Question | Options |
|---|----------|---------|
| 1 | The surface | a `muxcode halt <role>` command · a reserved bus action the bus itself acts on · a flag on `reload` |
| 2 | What it stops | the role's in-flight tasks only · those plus its pending inbox · those plus the running turn (an interrupt key, or killing the process) |
| 3 | A graph-owned dispatch | a halt fails the node · parks the run · is refused while a run owns the role (as `graph cancel` is the way to stop a run's work) |
| 4 | Who may halt | the user only · edit · any agent |
| 5 | A resumed Claude conversation | accepted as out of reach · a halted role is relaunched fresh, not resumed |

Answered 2026-12-04 — see the next section. The table above is kept as the record of what was
open.

## Decisions (user, 2026-12-04)

Typed by the user to edit and relayed to plan, one question at a time.

| # | Question | Decision |
|---|----------|----------|
| 1 | The surface | A `muxcode halt <role>` command. Not a reserved bus action, and not a flag on `reload` |
| 2 | What it stops | All three: the role's in-flight tasks, its pending inbox, and the running turn, which is interrupted. **The agent stays alive, idle** — a halt does not kill the process |
| 3 | A graph-owned dispatch | The run **parks at a gate naming the halt**. Approving the gate retries the node; the other way out is cancelling the run. A halt neither fails the node nor is refused |
| 4 | Who may halt | The user and edit. Any other agent is refused |
| 5 | A resumed Claude conversation | A halted Claude role that is later relaunched starts **fresh**, not with `--resume` |

Two things the decisions rest on that Phase 1 still has to measure:

- **Interrupting the running turn.** How a turn is interrupted for each provider, and whether the
  agent is left idle and deliverable afterwards. For Claude the interrupt key is the one the
  wake road already types (MUX-171 describes its effect on a busy pane).
- **"Later relaunched".** Which relaunch roads read the halted state — `muxcode reload`, the
  daemon's health restart and `muxcode resume` — and when a role stops counting as halted. The
  decision names no end to it; plan's reading is that the halted state lasts until the role is
  next given work, and Phase 1 records that for the user to correct.

## Requirements

### Acceptance criteria

Restated 2026-12-04 to the user's decisions.

- [x] What survives `muxcode reload <role>`, a daemon health restart and `muxcode resume` is
      recorded here from a measurement, per provider: in-flight tasks, inbox rows, graph re-sends,
      the provider's own session — deferred to
      [MUX-260](../backlog/MUX-260-measure-halt-and-relaunch-per-provider.md)
- [x] The five questions above are answered by the user and recorded in a Decisions section —
      2026-12-04
- [x] `muxcode halt <role>` stops the role's in-flight tasks, empties its pending inbox and
      interrupts its running turn; the agent is left alive and idle
- [x] A subsequent reload does not resurrect the halted work: none of it is kept, delivered or
      re-sent
- [x] A halt of a role doing a graph run's work parks that run at a gate naming the halt;
      approving the gate retries the node, and the run can be cancelled instead
- [x] `muxcode halt` is accepted from the user and from edit, and refused from any other agent,
      naming who asked
- [x] A halted Claude role that is relaunched starts a fresh conversation, not `--resume`
- [x] A halt is attributable: a lifecycle row naming the actor, the role and what was stopped
- [x] Negative control: a reload with no halt keeps and re-sends work exactly as MUX-196 left it
- [x] Negative control: a Claude role relaunched with no halt is resumed, as today
- [x] Docs: `docs/agent-bus.md` and `CLAUDE.md` describe the halt and how it differs from
      `graph cancel`, `spawn stop` and `agent-health --stop`

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/reload.go` | What a reload preserves |
| `tools/muxcode/bus/task.go` | In-flight tasks; `ClearInFlightTasksForRole` |
| `tools/muxcode/bus/graph_exec.go` | The re-send of a cleared graph dispatch |
| `tools/muxcode/bus/agent_health.go` | The existing stop marker (`agent-health --stop`) |
| `tools/muxcode/cmd/` | The command surface, per Decision 1 |

## Implementation

### Phase 1: Measure and decide

- [x] Put the five questions to the user with that table; record the answers as
      `## Decisions (user, <date>)` and rewrite Phase 2 to them — answered 2026-12-04, ahead of the
      table, and Phase 2 rewritten the same day. If the measurement contradicts a decision, it
      goes back to the user

Steps 1 and 3 — the per-provider measurement — are deferred to
[MUX-260](../backlog/MUX-260-measure-halt-and-relaunch-per-provider.md); see [Deferred](#deferred).

#### Phase 1 record

Recorded 2026-12-16. Claude's `reload` and `kill` rows are measured by `scripts/test-halt.sh`
against the claude-stub. The other Claude roads, and everything for Codex and OpenCode, are **read
from the code**, not measured.

| Road | Claude, no halt | Codex / OpenCode, no halt | Halted Claude role |
|------|-----------------|---------------------------|--------------------|
| `muxcode reload` | Fresh; unread inbox kept | Fresh; unread inbox kept | Fresh, nothing kept or re-sent (measured) |
| `muxcode kill` | Resumed | Fresh | Fresh (measured) |
| Daemon health restart | Resumed | Fresh | Fresh (code) |
| `muxcode resume` | Resumed | Refused (`ErrResumeRefused`) — not a relaunch road; use `reload` | Fresh (code) |
| Frozen-agent watchdog | Resumed, through the kill | Not applied — Claude only | Fresh (code) |

- **One check covers every road that relaunches.** Each types `muxcode agent launch`, and
  `RunAgentLaunchResume` reads the halted state in one place (`HaltedResume`). `muxcode resume` and
  the frozen-agent watchdog are Claude-only; `muxcode resume` refuses any other provider before it
  touches the pane.
- **The interrupt key** is Escape for every provider. The claude-stub is left alive, idle and taking
  new work. Codex and OpenCode give no idle evidence, so `muxcode halt` on either always exits 1 as
  "not confirmed stopped", with the tasks and inbox already stopped.
- **When a halt ends:** when the role is next sent a request other than its own startup or a system
  action. This is plan's reading of Decision 5, still the user's to correct.

### Phase 2: The halt

Rewritten 2026-12-04 to the user's decisions.

- [x] `muxcode halt <role>`: cancel the role's in-flight tasks, empty its pending inbox and
      interrupt its running turn, leaving the agent alive and idle
- [x] Authority: the user and edit may halt; any other agent is refused, naming who asked
- [x] The halted state survives a reload: the stopped work is neither kept nor re-sent
- [x] A graph-owned dispatch: the run parks at a gate naming the halt; approval retries the node
- [x] A halted Claude role is relaunched fresh, not resumed, by every relaunch road Phase 1 lists
- [x] Lifecycle row naming actor, role and the tasks stopped
- [x] Negative control: a reload with no halt behaves as before (`test-reload-keeps-dispatch` and
      `test-reload-defers-dispatch` still pass unchanged)
- [x] Unit tests: each of the three things stopped; the refusal for another agent; the halted
      work not re-sent; the gate; the fresh relaunch and its control

### Phase 3: Docs

- [x] `docs/agent-bus.md`: the command or action, and the table of what each stop mechanism stops
- [x] `CLAUDE.md`: one clause under "Keep agents deliverable"

### Phase 4: Integration test

- [x] Create `scripts/test-halt.sh` (hermetic: muxcode and the claude-stub built from the tree, a
      private tmux server, a scratch daemon): a stub agent holding an unread request and one it read
      and never answered is halted → neither is delivered or re-sent afterwards
- [x] Halt → `muxcode reload <role>` → the relaunched agent receives none of the halted work
- [x] The halted stub is still running after the halt, idle, and takes a new request
- [x] A halt sent as another agent is refused and stops nothing
- [x] A halt of a role working a graph node parks the run at a gate naming the halt; approving it
      dispatches the node again
- [x] A halted Claude stub relaunched is launched without `--resume`; relaunched with no halt, it
      is launched with it
- [x] Negative control: the same reload with no halt delivers the unread request (MUX-196's keep)
- [x] Control: a muxcode built from a scratch copy with the halted check removed lets the reload
      resurrect the work, which the second test rejects
- [x] Coverage floor so a skipped section cannot report green
- [x] Run the script and record pass/fail counts in this spec

#### Phase 4 run

Recorded 2026-12-16 from the run agent's history rows; plan ran nothing.

| Script | Result |
|--------|--------|
| `test-halt.sh`, re-run twice on the same code, before and after a docs-only fix (tasks `1797465700-spawn-36388e8a-41914b57`, `1797465946-spawn-36388e8a-3a7e3dcb`) | Both 85 passed, 0 failed, floor 85 |
| `test-halt.sh`, after the review fixes (task `1797463906-spawn-36388e8a-64d4e057`) | 85 passed, 0 failed, floor 85 |
| `test-halt.sh`, the run before it (task `1797463763-spawn-36388e8a-b915b40c`) | 83 passed, 2 failed of 85 — section J read spinner rows section H left in the pane; J now runs before H |
| `test-halt.sh`, before the review fixes (task `1797463058-spawn-36388e8a-29b5182f`) | 79 passed, 0 failed, floor 79 |
| `test-reload-keeps-dispatch.sh`, unchanged (task `1797463163-spawn-36388e8a-1f2150c7`) | 60 passed, 0 failed, floor 60 |
| `test-reload-defers-dispatch.sh`, unchanged (task `1797463259-spawn-36388e8a-2ee0b132`) | 46 passed, 0 failed, floor 46 |

The two reload scripts ran before the review fixes and were not re-run after them. On the final
tree, `./test.sh` passed in both modules and the review had no findings.

Limits: every halt measured was of the claude-stub — no real Claude, Codex or OpenCode agent was
halted. The script cancels its run only after the halt gate was approved, so cancelling one still
parked rests on `graph cancel` working on any running run.

### Deferred

User decision 2026-12-16, relayed by edit: the per-provider measurement moves to
[MUX-260](../backlog/MUX-260-measure-halt-and-relaunch-per-provider.md). The ticks below, and the
one on the first acceptance criterion, mean handed off, not measured.

- [x] Phase 1, step 1: measure what survives each relaunch road for Claude, hook-road Codex and
      OpenCode, against a scratch daemon; record the table here — deferred to
      [MUX-260](../backlog/MUX-260-measure-halt-and-relaunch-per-provider.md)
- [x] Phase 1, step 3: record how a running turn is interrupted for each provider and whether the
      agent is left idle and deliverable; and which relaunch roads must read the halted state —
      deferred to [MUX-260](../backlog/MUX-260-measure-halt-and-relaunch-per-provider.md)

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| graph-gate-auto-approve | 3m | 2026-12-10 11:28 |
| MUX-243-a-halt-that-halts | 1h 34m | 2026-12-16 19:09 |

## Status

Complete — closed out 2026-12-16 at 34/34 by `55-defect-backlog-loop` run
`1797462593-55-defect-backlog-loop-330a8828` and moved to `completed/`. 31 items were verified; three,
the per-provider measurement, are deferred to
[MUX-260](../backlog/MUX-260-measure-halt-and-relaunch-per-provider.md) on the user's decision of the
same day.

Earlier: activated 2026-12-10 by `55-defect-backlog-loop`'s `select` node.

Earlier: **unparked 2026-12-04** on the user's decisions relayed by edit: all five design
questions are answered (see "Decisions"), and the criteria, Phase 2 and Phase 4 are rewritten to
them.

Earlier: **parked at filing 2026-11-24** by plan, under the rule that a spec holding an unrecorded
design decision is not worked unattended. Filed as a split from MUX-157.
