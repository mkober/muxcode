# MUX-239: `Validate()` Accepts a Graph Whose Review Node Has No Failure Route

**Tracking:** [mkober/muxcode#253](https://github.com/mkober/muxcode/issues/253)

**Split from:** [MUX-127](./MUX-127-review-completion-routing.md), closed as overtaken
2026-11-24. This is the one item of it the user kept.

On 2026-08-31 run `1788195259-req-code-pr-3fbcc7da` reached review with tests passing; review
returned a failure carrying two must-fix findings, and the run died with
`graph-run-failed  node review failed with no live edge`. The template wired `build → fix` and
`test → fix` but no `review → fix`. `50-spec-to-pr` and its siblings carry that edge today
(`bus/graph_templates.go`); whether every builtin's every review node has a failure route was not
checked when this was filed — `30-build-test-review`'s review node, for one, has no outgoing edge at
all, which may be a terminal by design. Phase 1 surveys them. Nothing stops the next template — a builtin edit, or a user's or project's own — from being written without
it: `Validate()` (`bus/graph.go`) rejects uncapped cycles and ungated commits, and has no rule here.

## Decisions (user, 2026-11-24)

Relayed by edit. `Validate()` rejects a graph whose review node has no failure route. MUX-127 left
this as "decide and implement whether"; it is decided.

## Requirements

### Acceptance criteria

- [x] `Validate()` reports an error for a graph holding a send node addressed to `review` whose
      outgoing edges include none taken on `failure`
- [x] The error names the node and says what is missing
- [x] `muxcode graph validate` and `graph run` both refuse such a graph, as they do an uncapped cycle
- [x] Every builtin template passes the rule
- [x] Negative control: a graph whose review node routes failure anywhere — a `fix` node, a
      `wait_human` gate, a terminal — passes; the rule asks for a route, not for a repair

### Technical approach

One rule in `Validate()` beside the cycle-cap and commit-gate rules. "Review node" is a send node
whose role is `review`; a `condition` node downstream that branches on the review's outcome counts
as a route only if the review node itself has a failure edge to reach it. Phase 1 checks every
builtin first, so the rule cannot land red.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph.go` | `Validate()` — the rule |
| `tools/muxcode/bus/graph_templates.go` | The builtins the rule must accept |
| `docs/agent-bus.md` | `muxcode graph validate` lists what is rejected |

## Implementation

### Phase 1: Survey

- [x] List every builtin template's review nodes and their failure edges; record any without one
      here and fix the template in the same change as the rule — listed and recorded below; one
      found, `30-build-test-review`, whose fix lands with the rule in Phase 2 and is checked by
      that phase's every-builtin test

### Results for Phase 1

Recorded 2026-11-29 from the worker's survey. Plan checked the template list against
`muxcode graph list` and read `routeFinishedNodes` in `bus/graph_exec.go`; the per-node edges
are as reported. No code changed in this phase.

**Method.** `muxcode graph export <name>` for each of the 13 builtins, read with `jq`: for every
send node whose role is review, its outgoing edges with their outcome. An edge with no outcome
is taken on success (`edgeOutcome`, `bus/graph.go`). There is no wildcard outcome. "A failure
route" means an edge whose outcome is exactly `failure` (`OutcomeFailure`).

*Corrected 2026-11-29 on review's nit, relayed by edit.* This paragraph first said outcomes are
"exactly success, failure and unknown". They are not a closed set: `bus/graph.go` says "custom
outcome strings are allowed and the executor routes whatever outcome a node produces" (read by
plan). The builtins surveyed here use only success and failure on their review nodes, so the
table stands; the wrong part was the general claim.

**For Phase 2, two inputs from edit (2026-11-29):**

- The rule must define a failure route without assuming three outcome strings. It asks one
  thing: does the review node have an outgoing edge whose outcome is `failure`? An edge with a
  custom outcome is not a failure route, however it is named.
- `docs/agent-bus.md` must say the rule applies to **project and user templates too**. A custom
  template with a review node and no failure edge validated before this change and will not
  after it — a breaking change for whoever has one, and `graph run` refuses it as well.

| Template | Review node | Outgoing edges |
|----------|-------------|----------------|
| `30-build-test-review` | `review` | **None at all — the one without a failure route** |
| `50-spec-to-pr` | `review` | `update-spec` on success, `fix` on failure |
| `50-spec-to-pr` | `close-review` | `close-verify` on success, `criteria` on failure |
| `55-defect-backlog-loop` | `review` | `update-spec` on success, `fix` on failure |
| `55-defect-backlog-loop` | `pr-review` | `pr-push` on success, `pr-fix` on failure |
| `70-pr-local-review` | `review` | `restore` on success, `restore` on failure — both to one node, which the rule accepts: a route, not a repair |
| `80-pr-review-fix` | `review` | `push-fixes` on success, `fix` on failure |
| `90-ci-fix` | `review` | `push-fixes` on success, `fix` on failure |

The other **seven** builtins — 10, 20, 40, 60, 100, 110 and 120 — have no review send node. (The
report called them six and listed seven.) No builtin has a review node of any type but send, so
"a send node whose role is review" covers every case there is.

**`30-build-test-review` in full.** Three send nodes, build, test and review, and two edges,
build to test and test to review, both on success.

**The open point from activation, settled — and plan's note there was wrong.** Plan wrote that
a review node with no outgoing edge fails its run cleanly, "not the 'no live edge' death this
defect is about". It does not. `routeFinishedNodes` fails the run with "failed with no live
edge" whenever a failed node fires no edge, and a node with no edges fires none. So a review
failure in `30-build-test-review` ends with the very message of the 2026-08-31 run, and the
first criterion's literal reading is the right one: a terminal review node is rejected, and
that builtin is changed.

**The fix, for Phase 2.** The smallest change the rule accepts is a failure edge from `review`
to a terminal node — the negative control counts "a terminal". The worker's example is a send
to edit, action `notify`, saying the review returned findings, so the run ends with the findings
reported in place of "no live edge". Phase 2 chooses.

One thing for that choice to weigh: `30-build-test-review` is described as "a reusable
subgraph". If other templates or users embed it, a new node changes what they get.

**Verified 2026-11-29.** Plan re-ran the survey itself — `muxcode graph export` of all 13
builtins through `jq`, with the installed binary — and got the table above row for row: eight
review nodes, all of type send, in six templates; seven with a failure edge; one with none. The
seven other templates have no node whose role is review. No code changed in this phase, so there
is no suite or review evidence to read for it.

### Phase 2: The rule

- [x] Add the rule to `Validate()` with a unit test per case: no failure edge (rejected), failure
      edge to `fix` (accepted), failure edge to a gate (accepted), no review node (accepted)
- [x] `TestBuiltin…` style test: every builtin validates clean — the existing
      `TestBuiltinGraphTemplatesValidate`
- [x] Add the rule to the rejected-shapes list in `docs/agent-bus.md` — there was no such list;
      one was added

### Findings for Phase 2

Recorded 2026-11-29 from the worker's report, before `verify-spec`. Plan read
`validateReviewRoutes` in `bus/graph.go` and the builtin's diff; the fixture changes are as
reported and are checked at `verify-spec`. Nothing is ticked here — the docs half of the third
step is written.

**The rule** (`validateReviewRoutes`, called from `Validate()`). Every node of type send whose
role is `review` must have an outgoing edge whose effective outcome is `failure`. Otherwise:

```
review node "<id>" has no failure route: add an edge from "<id>" with "outcome": "failure" (to a fix node, a wait_human gate or a terminal), or a review returning findings fails the run with no live edge
```

`CreateGraphRun` and `WriteGraphDefinition` both call `Validate`, so `graph validate`,
`graph run`, `graph run --file` and `graph create` all refuse such a graph — project and user
templates included.

**`30-build-test-review`, the one the survey found.** It gains a terminal `wait_human` node,
`findings-gate`, and the edge review to `findings-gate` on failure. The worker chose a gate over
a terminal send: it holds the run visibly on Pending Gates in place of completing it as if
clean, and releases no mutation. Plan's embedding question is answered: nothing embeds this
template. "Reusable subgraph" is only its description, and there is no subgraph mechanism.

This changes what that builtin does on a failed review: the run used to fail, and now waits for
a person to approve a gate. A caller that waited on the run failing will wait on the gate
instead.

**Tests reported.** `TestValidateReviewNeedsFailureRoute` (`bus/graph_test.go`): rejected with
no edges, naming the node and the missing outcome; rejected with only a success edge; accepted
with failure to a fix spawn, to a gate and to a terminal send; a graph with no review node
accepted. The existing `TestBuiltinGraphTemplatesValidate` already validates all 13 builtins and
fails on any error, so it is the "every builtin validates clean" test of the second step.

**Fixtures the rule broke, changed in the same change.** A test graph with a review-role send
and no failure edge no longer validates, and many had one where the role did not matter.

| What was done | Where |
|---------------|-------|
| Role changed from review to analyze, where the role was incidental | Go: `graph_clears_outputs_test`, four fixtures in `graph_exec_test`, `fix_loop_cap_test`, `graph_test`'s join graph, the TUI's `linearGraph` and fan-out graph, one in `graph_ui_test`. Scripts: `test-control-pane`, `test-graph-tui` (five nodes), `test-display-width` (two) |
| A failure edge added, where the review role is the point of the test | Go: `agentdefs_test`, the map-ownership test in `graph_exec_test`, the TUI's gate graph. Scripts: `test-graph-orchestrator`, `test-multi-phase-graph`, `test-node-outcome-attribution`, `test-spec-phase-parsing` |
| Already routed, unchanged | `test-fix-loop-cap`, `test-graph-verify-once` |

Two details the worker recorded: a failure edge is never added into a join, because the join
barrier counts incoming edges and an extra one makes a join-all unmeetable; and
`test-multi-phase-graph`'s ungated negative control had substituted a review-role send for the
gate, which the new rule would also have rejected for a different reason, hollowing the control
out — the substitute is now analyze.

**For `verify-spec`.** Reported verified so far is `scripts/test-graph-tui.sh`, which builds the
tree: 54 passed, 0 failed. `scripts/test-display-width.sh` was still running. **The other
changed scripts run the installed muxcode, so their edited fixtures are not exercised until a
build installs the rule** — seven integration scripts changed by this spec with no run behind
the change yet.

**Limit of the rule, by its definition.** It covers `send` nodes. A `spawn` or `map` node whose
role is review is not checked; the survey found none among the builtins.

**Docs written by plan.** `docs/agent-bus.md` had no list of rejected shapes, only mentions in
passing. One was added under the `muxcode graph` subcommand table: the shapes `Validate()`
refuses, this rule with its reason and error text, that it applies to project and user
templates as a breaking change, and the change to `30-build-test-review`. The worker added the
rule to `CLAUDE.md`.

**Verified 2026-11-29.** Read by plan in the tree and logs:

| Evidence | Result |
|----------|--------|
| `TestValidateReviewNeedsFailureRoute` | Rejected with no edges, the error naming the node and `"outcome": "failure"`; rejected with only a success edge; accepted with a failure edge to a fix spawn, to a gate, to a terminal send; a graph with no review node accepted |
| `./test.sh`, 02:34–02:36, after the last edit at 02:33 (log `/tmp/muxcode-test-logs/20261129-023445-79718/`) | 0 failures, `bus`, `cmd`, `daemon` and `tui` uncached; that test and `TestBuiltinGraphTemplatesValidate` passing |
| Review, `/tmp/muxcode-review-1795937796.txt` | 0 must-fix, 0 should-fix, 0 nits, static only |
| `scripts/test-graph-tui.sh` and `scripts/test-display-width.sh`, which build the tree | 54 and 0; 27 and 0 on its sixth run, after 25 and 2 on the fifth |

Ticked: Phase 2's three steps and criteria 1, 2, 4 and 5. Criterion 3 — `graph validate` and
`graph run` both refuse such a graph — is true by reading, since both reach `Validate()`, and is
left for Phase 3's script, which shows it at the command line.

**Five edited integration scripts have not been run.** `test-graph-orchestrator`,
`test-multi-phase-graph`, `test-node-outcome-attribution`, `test-spec-phase-parsing` and
`test-control-pane` had their graph fixtures changed for this rule, and each runs the
**installed** muxcode. The installed binary carries the rule as of the 02:34 build (checked by
plan: its `30-build-test-review` holds `findings-gate`), so they can now be run — and no log of
any of them exists since. Until they are, nobody knows whether those fixture edits left the
scripts passing. No step of this spec asked for those runs.

**Edit's call, 2026-11-29 — not a user decision.** A Phase 3 step is added: run those five
through the run agent against the installed rule, record each pass count, and fix any failure
before close-out. The spec is 16 items.

### Phase 3: Integration test

- [x] Create `scripts/test-review-failure-route.sh` — hermetic, muxcode built from the tree,
      scratch HOME and bus, no daemon
- [x] A project template with a review node and no failure edge: `graph validate` exits non-zero
      naming the node, and `graph run` creates no run
- [x] Negative control: the same template with a `review → fix` failure edge validates and a run is
      created
- [x] Every builtin listed by `graph list` validates clean
- [x] Run the five integration scripts whose graph fixtures this change edited and which run the
      installed muxcode — `test-graph-orchestrator`, `test-multi-phase-graph`,
      `test-node-outcome-attribution`, `test-spec-phase-parsing`, `test-control-pane` — through
      the run agent against the installed rule; record each pass count here; any failure is
      fixed before close-out (added 2026-11-29, edit's call)
- [x] Coverage floor, and the script is named in `CLAUDE.md`'s scripts row — floor 29
- [x] Run the script and confirm all checks pass — third run, 2026-11-29 02:43: 29 passed, 0
      failed

### Findings for Phase 3

`scripts/test-review-failure-route.sh` — hermetic: muxcode built from the tree, scratch HOME,
state, bus and project, no daemon or tmux. Read by plan in the third run's log,
`/tmp/test-review-failure-route-run3.log` (02:43:41, after the script's last edit at 02:43:30):
**29 passed, 0 failed, floor 29.**

| Section | Checks | What it shows |
|---------|--------|---------------|
| Setup | 1 | Built from the tree |
| A — a project template whose review node has no failure edge | 6 | `graph validate` exits 1; the error names the node and says what is missing; `graph run` exits 1 and creates no run. A control: a status query that fails reads as an error, never as "zero runs" |
| B — the same shape by other roads | 4 | `graph run --file` refuses it naming the node, with no run; `graph create` refuses it and writes no template |
| C — negative controls | 4 | A failure edge to a fix node validates and `graph run` creates a run; a failure edge to a gate validates; a graph with no review node is untouched |
| D — the builtins | 14 | `graph list` names 13, and each validates clean |

**Runs.** The first (task `1795937934-spawn-840c948d-a8ab7489`) passed all 28 checks and failed
its own floor, miscounted as 29. The second (task `1795937959-spawn-840c948d-4b3ccb8c`): 28 and
0, floor 28. Review then raised that "no run was created" was read from a count that a failed
status query would also have produced as zero; the count now checks the query's exit status
first and a control was added — the 29th check.

**Verified 2026-11-29.** No production file changed after 02:29. `./test.sh` ran at 02:44 (log
`/tmp/muxcode-test-logs/20261129-024428-77673/`): 0 failures. Review of the final script
(`/tmp/muxcode-review-1795938276.txt`): 0 must-fix, 0 should-fix, 0 nits, static only. Ticked:
six of Phase 3's seven steps and criterion 3, so all five criteria are met.

**One step is open: the five other integration scripts.** `test-graph-orchestrator`,
`test-multi-phase-graph`, `test-node-outcome-attribution`, `test-spec-phase-parsing` and
`test-control-pane` have not been run. The worker's report does not mention them, the run
agent's history shows no run of any since their fixtures were edited, and no log exists. The
step closes when each has been run through the run agent against the installed rule and its
pass count is recorded here, with any failure fixed first.

**Closed 2026-11-29.** The five were run serially through the run agent (task
`1795938381-spawn-840c948d-c5073255`) against the installed muxcode, which carries the rule.
Read by plan in the logs under `/tmp/mux239-five-logs/`, each written between 02:47 and 02:52,
after its script's last edit at 02:30:

| Script | Result |
|--------|--------|
| `test-graph-orchestrator` | 60 passed, 0 failed |
| `test-multi-phase-graph` | 52 passed, 0 failed |
| `test-node-outcome-attribution` | 48 passed, 0 failed |
| `test-spec-phase-parsing` | 34 passed, 0 failed (floor 34) |
| `test-control-pane` | 15 passed, 0 failed |

No failed check in any log. Nothing needed fixing, and no code changed for this step.

## Status

**Complete** — closed out 2026-11-29 by `55-defect-backlog-loop` run 1795811929 at 16/16: 5
acceptance criteria and 11 phase steps, none open, none deferred. One Phase 3 step was added on
edit's call. Filed 2026-11-24 by plan on the user's decision relayed by edit, when MUX-127
closed.

**For the user — two consequences of the decision worth knowing.**

- **It is a breaking change for custom templates.** A project or user template with a review
  node and no `failure` edge validated before and is refused now, by `graph validate`,
  `graph run` and `graph create` alike.
- **`30-build-test-review` behaves differently on a failed review.** The run used to fail; it
  now waits at a `wait_human` gate, `findings-gate`, for a person to approve. That was the
  worker's choice among the routes the rule accepts, not something the decision named.

### What shipped

| Area | Behaviour |
|------|-----------|
| The rule | `Validate()` rejects a `send` node whose role is `review` with no outgoing edge whose outcome is `failure`, naming the node and what to add |
| Its reach | `graph validate`, `graph run`, `graph run --file` and `graph create`; builtin, project and user templates |
| The one builtin without | `30-build-test-review` gains `findings-gate` and a failure edge to it |
| Docs | `docs/agent-bus.md`: what `graph validate` rejects, this rule, and the breaking change |
| The test | `scripts/test-review-failure-route.sh`: 29 passed, 0 failed, floor 29 |
| Fixtures | Test graphs in about ten Go fixtures and nine scripts changed to keep validating; five of those scripts re-run clean against the installed rule |

### Left as found

- The rule checks `send` nodes only. A `spawn` or `map` node whose role is review is not
  covered; no builtin has one.
- An edge with a custom outcome string does not count as a failure route.

**The point this spec left open at activation — settled in Results for Phase 1, where the
assumption below proved wrong.** As written then: A review node with **no outgoing edge at all** is the last node of its graph: when
it fails, the run fails, which is a terminal outcome and not the "no live edge" death this
defect is about. Read literally, the first criterion rejects it — its outgoing edges include
none taken on failure — while the negative control accepts a failure routed to "a terminal".
`30-build-test-review`'s review node is exactly that shape. The survey has to say which reading
the rule takes: reject a review node only when it has outgoing edges and none is taken on
failure, or reject a terminal review node too and change that builtin. The user's decision
says "no failure route" and does not say which.
