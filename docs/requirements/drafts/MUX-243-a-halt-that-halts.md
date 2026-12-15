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

- [ ] What survives `muxcode reload <role>`, a daemon health restart and `muxcode resume` is
      recorded here from a measurement, per provider: in-flight tasks, inbox rows, graph re-sends,
      the provider's own session
- [x] The five questions above are answered by the user and recorded in a Decisions section —
      2026-12-04
- [ ] `muxcode halt <role>` stops the role's in-flight tasks, empties its pending inbox and
      interrupts its running turn; the agent is left alive and idle
- [ ] A subsequent reload does not resurrect the halted work: none of it is kept, delivered or
      re-sent
- [ ] A halt of a role doing a graph run's work parks that run at a gate naming the halt;
      approving the gate retries the node, and the run can be cancelled instead
- [ ] `muxcode halt` is accepted from the user and from edit, and refused from any other agent,
      naming who asked
- [ ] A halted Claude role that is relaunched starts a fresh conversation, not `--resume`
- [ ] A halt is attributable: a lifecycle row naming the actor, the role and what was stopped
- [ ] Negative control: a reload with no halt keeps and re-sends work exactly as MUX-196 left it
- [ ] Negative control: a Claude role relaunched with no halt is resumed, as today
- [ ] Docs: `docs/agent-bus.md` and `CLAUDE.md` describe the halt and how it differs from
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

- [ ] Measure what survives each relaunch road for Claude, hook-road Codex and OpenCode, against a
      scratch daemon; record the table here
- [x] Put the five questions to the user with that table; record the answers as
      `## Decisions (user, <date>)` and rewrite Phase 2 to them — answered 2026-12-04, ahead of the
      table, and Phase 2 rewritten the same day. If the measurement contradicts a decision, it
      goes back to the user
- [ ] Record how a running turn is interrupted for each provider and whether the agent is left
      idle and deliverable; and which relaunch roads must read the halted state

### Phase 2: The halt

Rewritten 2026-12-04 to the user's decisions.

- [ ] `muxcode halt <role>`: cancel the role's in-flight tasks, empty its pending inbox and
      interrupt its running turn, leaving the agent alive and idle
- [ ] Authority: the user and edit may halt; any other agent is refused, naming who asked
- [ ] The halted state survives a reload: the stopped work is neither kept nor re-sent
- [ ] A graph-owned dispatch: the run parks at a gate naming the halt; approval retries the node
- [ ] A halted Claude role is relaunched fresh, not resumed, by every relaunch road Phase 1 lists
- [ ] Lifecycle row naming actor, role and the tasks stopped
- [ ] Negative control: a reload with no halt behaves as before (`test-reload-keeps-dispatch` and
      `test-reload-defers-dispatch` still pass unchanged)
- [ ] Unit tests: each of the three things stopped; the refusal for another agent; the halted
      work not re-sent; the gate; the fresh relaunch and its control

### Phase 3: Docs

- [ ] `docs/agent-bus.md`: the command or action, and the table of what each stop mechanism stops
- [ ] `CLAUDE.md`: one clause under "Keep agents deliverable"

### Phase 4: Integration test

- [ ] Create `scripts/test-halt.sh` (hermetic: muxcode and the claude-stub built from the tree, a
      private tmux server, a scratch daemon): a stub agent holding an unread request and one it read
      and never answered is halted → neither is delivered or re-sent afterwards
- [ ] Halt → `muxcode reload <role>` → the relaunched agent receives none of the halted work
- [ ] The halted stub is still running after the halt, idle, and takes a new request
- [ ] A halt sent as another agent is refused and stops nothing
- [ ] A halt of a role working a graph node parks the run at a gate naming the halt; approving it
      dispatches the node again
- [ ] A halted Claude stub relaunched is launched without `--resume`; relaunched with no halt, it
      is launched with it
- [ ] Negative control: the same reload with no halt delivers the unread request (MUX-196's keep)
- [ ] Control: a muxcode built from a scratch copy with the halted check removed lets the reload
      resurrect the work, which the second test rejects
- [ ] Coverage floor so a skipped section cannot report green
- [ ] Run the script and record pass/fail counts in this spec

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| graph-gate-auto-approve | 3m | 2026-12-10 11:28 |

## Status

In Progress — activated 2026-12-10 by `55-defect-backlog-loop`'s `select` node. Nothing is built
yet: the two ticked boxes are the decisions themselves.

Earlier: **unparked 2026-12-04** on the user's decisions relayed by edit: all five design
questions are answered (see "Decisions"), and the criteria, Phase 2 and Phase 4 are rewritten to
them.

Earlier: **parked at filing 2026-11-24** by plan, under the rule that a spec holding an unrecorded
design decision is not worked unattended. Filed as a split from MUX-157.
