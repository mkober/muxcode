# MUX-272: A Graph Loop Has No Road for a Live Check the User Asks for Before the PR

**Tracking:** [mkober/muxcode#333](https://github.com/mkober/muxcode/issues/333)

A story or defect loop goes from close-out straight to the PR. When the user asks, mid-run, for a
live verification before the PR, the graph has no node, child graph or gate to carry it. Edit
holds the loop and drives the deploys, the checks and the user's approvals by hand, outside the
graph, then resumes the loop by hand.

## Context

### Origin

User request, 2026-12-22, typed to edit and relayed to plan, with a screenshot of another
session's edit agent explaining why it hand-drove a live test outside the graph. The run was a
`57-epic-story-loop` in a different repository. The account under "What was seen" and "What the
hand-driving cost" is as edit relayed it. What plan read itself is
`tools/muxcode/bus/graph_templates.go`, `bus/spec_items.go` and, under "What the log shows", that
session's lifecycle log.

### What was seen

1. The story's spec had 10 live checks. An earlier "defer live checks" answer from the user moved
   them under `### Post-merge`. With Phases 1–6 closed, the loop's next steps were close-out, then
   the PR.
2. The user then asked for the live test before the PR. Letting the loop continue would have
   shipped without it, so edit held the loop and drove the test by hand.
3. The test was a sequence, not one check:

   | Step | What it did |
   |------|-------------|
   | 1 | Deploy with a feature flag off |
   | 2 | Run the gate in off mode and save a baseline |
   | 3 | Flip the flag and redeploy |
   | 4 | Run the gate in on mode |
   | 5 | Trace the data into the database |

### What the log shows

Added 2026-12-22, after the user showed plan the other session's edit pane and said "this
shouldn't happen". Read by plan from `muxcode lifecycle show is-sis-gateway`. Run
`1797906553-57-epic-story-loop-a7db40ab`, epic PBP1-5337, launched by the user by hand.

"Holding the loop" was a cancel. The run has no pause, so edit cancelled it:

| Time (2026-12-21/22) | Lifecycle row |
|------|---------------|
| 23:50 – 23:56 | The run is still working: `build`, `test`, `review -> failure`, `fix`, `build`, `test`. In the same minutes edit is writing the hand-driven test's scripts in the checkout |
| 23:56:56 | `graph-cancel-delegated`: edit asked the daemon to cancel the run |
| 23:56:57 – 23:58:49 | 50 `graph-cancel-incomplete` rows and 50 `graph-cancel-delegated-failed` rows, about one pair every two seconds: "NOT canceled: cleanup failed: send node update-spec: its plan agent is still working on the request" |
| 23:58:51 | `graph-run-canceled`: "canceled by edit". `artifact-purge` freed 242.1 MB of `cdk.out` |
| 00:10 – 00:51 | The hand-driven gate script runs through the run agent in the background, off mode then on mode, outside any run |

What that leaves, as edit's pane stated it at 00:57:

- The run reads `[canceled]` and is absent from any list of running graphs, though its story is
  not finished.
- `update-spec` was cut off mid-request. `close-spec`, `criteria`, `ship`, the CI watch, the PR
  fixes and `merge` never ran.
- The way back is by hand: have the work committed, then
  `muxcode graph retry <run> --from update-spec`.
- The retry re-arms `run-gate`, so the user approves it again.

This was the run's second cancel by edit; the first was at 21:52:24
([MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md)). The log shows
who cancelled, not whether the user asked for it.

Two things beside this defect, recorded here and not filed:

- One cancel wrote 100 error rows in two minutes while it waited for plan to finish. A cancel
  that has to wait could log once and retry quietly.
- The cancel purged the build output (`cdk.out`) of a run that was about to be resumed.

### What the hand-driving cost

| Cost | Detail |
|------|--------|
| A raced deploy | The flag-on deploy raced edit's config change; deploy had to redeploy |
| Context relayed by hand | Edit passed the run's context to plan itself |
| A loop alarm | The daemon flagged message ping-pong between plan and edit |
| Approvals outside any gate | The user's approvals went through chat: no audit row, no durable state, no ordering |
| A manual resume | Plan moves the Phase 6 boxes back from `### Post-merge` with evidence, commit commits, the run is retried from the spec step |
| A resume that can go wrong | Resumed early, workers see uncommitted gate fixes, and the loop can reach the PR before the live result is in |

### Why it happens

- `57-epic-story-loop` and `55-defect-backlog-loop` have no node between `close-spec` and `ship`
  that deploys or verifies anything. `50-spec-to-pr` has none before its `final-gate` either.
- `120-deploy-verify` is three sends: `deploy`, `verify`, `watch`. It is one deploy, one check and
  one log watch. It has no baseline, no second deploy and no comparison, and no gate.
- A running loop cannot take a new step. A graph node (`"type": "graph"`) starts a child run, but
  only where the template already names one, and it finishes on the hand-off without waiting for
  the child.
- `### Post-merge` is a one-way move as far as the graph goes. Close-out accepts those items open
  (`SpecOpenItemSets`, `bus/spec_items.go`). Nothing in a graph moves an item back into a phase
  when the user re-decides, so un-deferring is a hand edit by plan while the loop is held.
- The loop has no "hold here for work outside the graph" state. Holding it means cancelling or
  leaving it parked, and resuming means `retry --from`, which re-arms `run-gate`
  ([MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md)).

### What is not the defect

- Deferring live checks to `### Post-merge` is working as designed (MUX-252). The defect is that
  the decision cannot be changed inside a run.
- The deploy race is a symptom. Inside a graph, the config change and the deploy would be ordered
  nodes.

## Decisions

All decided, 2026-12-22.

| # | Question | Decision |
|---|----------|---------|
| D1 | What shape the live verification takes | **A child graph the loops start and wait for.** One new template, `125-live-verify`, started by `50`, `55` and `57` and runnable alone. Not nodes repeated in three templates; not an extended `120-deploy-verify`, which stays as it is |
| D2 | When it runs | **Both:** when the spec has live checks in a phase, and when the user asks during the run |
| D3 | How a mid-run request reaches the run | **A command on the run:** `muxcode graph request <run> live-verify`, by the user, or by edit on the user's word. The loop checks for it before `ship`. Not a gate before every `ship` — `57` keeps having no per-story gate |
| D4 | How un-deferring works | **Plan moves them back:** a graph node asks plan to move the named `### Post-merge` items into a phase. Close-out then refuses the spec until they are ticked |
| D5 | How the sequence is described | **Steps listed in the spec:** a `### Live verification` section holds the ordered steps and their commands; the graph runs them in order |
| D6 | Which steps are gated | **Two gates:** one before the first deploy, showing the whole planned sequence, and one on the result before `ship`. Both `never_auto_approve` |
| D7 | What a failed live check does | **Parks at a gate** with the evidence. The user sends it to `fix` and a re-verification, or stops the run. Nothing redeploys unasked |

All seven were answered by the user on 2026-12-22, each with the option plan recommended. The
user added: "all of these choices should have been handled by you." Recorded as a working rule
for plan: where a design question has a clear best answer, plan decides it, records the choice
and the reason in the spec, and tells the user what it chose — it does not park the spec on a
question.

D1 needs a mechanism that does not exist today: a graph node that waits for its child run
(see "Why it happens"). The template name `125-live-verify` and the command name
`graph request` are plan's, chosen under that rule; the user may rename either.

## Requirements

**The user's requirement, 2026-12-22, typed to plan:** "muxcode needs to manage and keep the
graph running." The run itself carries the extra work and stays alive through it; a cancel
followed by a hand retry is the defect, not a way to meet it.

### Acceptance criteria

- [ ] A run that needs work its template did not plan for stays managed by muxcode: it keeps running or parks at a gate, and is never cancelled to make room for that work
- [ ] Edit has a road to ask a running run for the extra step (`muxcode graph request <run> live-verify`), so it never drives a run's work by hand beside the run
- [ ] A live verification the user asks for before the PR runs inside the graph run, not beside it
- [ ] The loop waits on it: `ship` is not reached until the live result is recorded, and no person has to hold or resume the run
- [ ] Getting a live check into a run never takes a cancel: the run stays running or parked at a gate, visible in the list of live runs, and needs no `retry` and no second `run-gate` approval afterwards
- [ ] Each deploy in the sequence is a node, ordered after the change it deploys; a config change and its deploy cannot race
- [ ] The user's approvals in the sequence are gate approvals: attributable, audited and durable
- [ ] The sequence is the ordered steps of the spec's `### Live verification` section, run in that order; a baseline, a change and a re-verification with the two results compared is expressible in it
- [ ] Evidence from each step is recorded on its node and reaches the spec
- [ ] The live verification runs when the spec has live checks in a phase, and when the user asks for it during the run
- [ ] A user who earlier deferred live checks can reverse that inside the run: a graph node has plan move the named items out of `### Post-merge` into a phase, and close-out refuses the spec until they are ticked
- [ ] A run whose spec has no live checks, and whose user asks for none, behaves as today, with no added gate
- [ ] A failed live check parks the run at a gate with the evidence; the user sends it to `fix` and a re-verification or stops it, and it never reaches `ship`
- [ ] The run waits at two gates per live verification, one before the first deploy and one on the result, and `--auto-approve` releases neither
- [ ] `125-live-verify` is one template, started by `50`, `55` and `57` and runnable on its own
- [ ] A graph node can wait for its child run and take the child's outcome as its own

### Technical approach

As decided in D1–D7:

| Part | Approach |
|------|----------|
| The child graph | `125-live-verify`: `plan-gate` (shows the steps read from the spec) → the spec's steps in order, each a deploy-agent or run-agent send → `result-gate` → done. A failed step goes to `failed-gate` |
| A waiting graph node | A new option on `"type": "graph"` nodes, `"wait": true`: the node stays running until the child run ends and takes its outcome. Without it a graph node finishes on the hand-off as today |
| In the loops | Between `close-spec` and `ship`, a condition node: live checks in a phase of the spec, or a pending request on the run → the `live-verify` graph node; otherwise straight to `ship` |
| The request | `muxcode graph request <run> live-verify` writes a request record on the run, audited with its actor. User or edit only, as with `halt`. A request on a run already past `ship` is refused, saying so |
| Un-deferring | With a request pending and live items under `### Post-merge`, an `undefer` node dispatches plan to move the named items into a phase before the child starts |
| Failure | `failed-gate` approved → the loop's `fix`, then build, test, review and the live verification again. Rejected → the run stops, as a rejected gate does today |

What holds throughout:

0. The run stays alive (the user's requirement above). A run that must wait for a person or for
   a step it did not plan parks at a gate: it stays in the list of live runs, keeps its approvals
   and its build output, and continues from where it parked. Nothing here is a cancel.
1. Deploys go through the deploy agent and checks through the run agent, as `120-deploy-verify`
   does today; no worker deploys.
2. Every deploy node sits behind a `wait_human` gate that is `never_auto_approve`, so
   `--auto-approve` on a `55` or `57` run never deploys unasked.
3. Template validation refuses a deploy node with no gate in front of it, the way it refuses an
   ungated commit node.
4. The step that moves items out of `### Post-merge` is a plan dispatch, because plan owns the
   spec.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph_templates.go` | `50-spec-to-pr`, `55-defect-backlog-loop`, `57-epic-story-loop`, `120-deploy-verify` |
| `tools/muxcode/bus/graph.go` | Template validation: the gate rule for deploy nodes |
| `tools/muxcode/bus/graph_child.go` | Graph nodes and child runs: the waiting node |
| `tools/muxcode/cmd/graph.go` | `muxcode graph request` |
| `tools/muxcode/bus/graph_exec.go` | Node dispatch and outcomes |
| `tools/muxcode/bus/spec_items.go` | `SpecOpenItemSets`, the `### Post-merge` split |
| `agents/planner.md` | The un-defer dispatch |
| `docs/architecture.md`, `docs/agent-bus.md`, `CLAUDE.md` | The graph reference |

### Related

- [MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) — a worker paused on a user decision has no way back
- [MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md) — a retried loop fails preflight on its own uncommitted work; the manual resume here runs into it
- [MUX-258](../completed/MUX-258-epic-story-loop.md) — `57-epic-story-loop`
- [MUX-252](../completed/MUX-252-pr-created-with-spec-still-in-drafts.md) — `### Post-merge`
- [MUX-271](./MUX-271-auto-approve-ship-gate-on-a-clean-review.md) — auto-approving `ship-gate`; a live check before `ship` changes what "clean" covers

## Implementation

### Phase 1: Record and decide

- [x] Read the originating session's lifecycle log and record the run id, the times and the rows for the hold and the hand-driven steps — under "What the log shows"; the resume had not happened when it was read
- [x] Record the user's answers to D1–D7 here — in "Decisions"
- [ ] List every template that ships a PR and where the live-verify node sits in each

### Phase 2: The live verification road

- [ ] A graph node with `"wait": true` stays running until its child run ends and takes the child's outcome; without it, behaviour is unchanged (control)
- [ ] `125-live-verify` exists, reads its ordered steps from the spec's `### Live verification` section, and sends deploys to the deploy agent and checks to the run agent
- [ ] A spec with no `### Live verification` section fails the child's first node with a message naming the section, and deploys nothing
- [ ] Each step's evidence is stored on its node report
- [ ] Unit tests: the steps run in the spec's order; a failed step goes to `failed-gate`

### Phase 3: Gates and validation

- [ ] `plan-gate` before the first deploy and `result-gate` before the child ends, each `never_auto_approve`
- [ ] Template validation refuses a deploy node with no gate in front of it
- [ ] Unit test: an ungated deploy node fails validation
- [ ] `muxcode:control` — a gated deploy node passes validation

### Phase 4: The loops wait on it

- [ ] `50`, `55` and `57` reach the `live-verify` node before `ship` when the spec has live checks in a phase or the run holds a request
- [ ] `ship` is not dispatched until the child run ends in success
- [ ] `muxcode graph request <run> live-verify` records an audited request on a running run; any role but the user or edit is refused, and so is a run already past `ship`
- [ ] A failed live check parks at `failed-gate`; approved, the loop goes to `fix` and back through the live verification
- [ ] A run with no live checks and no request goes from close-out to `ship` as today (control)

### Phase 5: Un-deferring

- [ ] With a request pending, an `undefer` node has plan move the named `### Post-merge` items into a phase; the evidence is recorded beside each when it is ticked
- [ ] A spec whose live items moved back into a phase is refused at close-out until they are ticked
- [ ] Unit test over `SpecOpenItemSets`: a moved item counts as a phase item again

### Phase 6: Docs

- [ ] `docs/architecture.md`, `docs/agent-bus.md` and the graph lines in `CLAUDE.md` describe the road (via plan)
- [ ] `agents/planner.md` describes any new plan dispatch

### Phase 7: Integration test

- [ ] Create `scripts/test-graph-live-verify.sh`: hermetic, private tmux server, stub deploy and run agents, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] A loop run on a spec with live checks → parks at the deploy gate, then runs baseline, change and re-verify in order, records evidence, and only then reaches `ship`
- [ ] The same run with the re-verify failing → parks at `failed-gate` and never dispatches `ship`; approved, it goes to `fix` and verifies again
- [ ] A run whose user asks for the live check mid-run → the check runs before `ship` with no cancel and no retry; the run never reads `canceled` and `run-gate` is approved once
- [ ] A spec with items under `### Post-merge` and a mid-run reversal → the items are back in a phase and ticked with evidence before `ship`
- [ ] Negative control: a spec with no live checks and no request → no deploy node runs, `ship` follows close-out
- [ ] Negative control: `--auto-approve` on the run → the deploy gate still waits
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] In a real story run, a live check asked for before the PR runs inside the run and the loop ships after it without a manual resume

## Status

Backlog
