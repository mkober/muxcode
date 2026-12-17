# MUX-259: A Git Step With No Proven Outcome Passes as Success in the 50 and 55 Graphs

**Tracking:** [mkober/muxcode#316](https://github.com/mkober/muxcode/issues/316)

A commit-agent step whose result nothing proves ends with the outcome `unknown`. In
`50-spec-to-pr` and `55-defect-backlog-loop` no git step has an edge for that outcome, so the node
takes the generic unverified hold, and releasing that hold follows the **success** edge. On a
`55 --auto-approve` run the daemon releases it itself: the run goes on past a push, branch switch or
merge nobody saw succeed, and never reaches the hold a person would have resolved it at.

`57-epic-story-loop` had the same gap and closed it in PR #315 (`5f86479`). This spec applies that fix
to 50 and 55.

## Context

### Origin

User request, 2026-12-16, relayed by edit: file a backlog spec for this gap in 50 and 55, apply the
57 fix to their git steps, and include an integration test phase.

### How a git step ends `unknown`

`deriveSendOutcome` (`bus/graph_exec.go`) returns `unknown` when:

- the observed command and the agent's `EXIT=<n>` contradict each other, as when a commit succeeds and
  the push after it does not, or the reverse
- the reply carries no `EXIT=<n>` and no history row can testify for the action

### What happens next

`routeFinishedNodes` looks for an edge named `unknown`. With none, the node is held
(`unverifiedHoldReleased`), and the release fires its success edges. Who may release it decides how
bad the gap is:

| Template | Who releases the hold | Effect today |
|----------|-----------------------|--------------|
| `55-defect-backlog-loop`, `--auto-approve` | The daemon, at once (`autoReleaseGate`) | The run goes on as if the step had succeeded. `ship-stuck-gate` and `sync-conflict` are `never_auto_approve`, but only a `failure` reaches them |
| `55-defect-backlog-loop`, plain run | A person, or a role the user opted in to self-approval | Asked, but by a generic prompt without the step's report, and approval goes on rather than retrying |
| `50-spec-to-pr` | As 55's plain run. It is **not** `auto_approvable`, so `--auto-approve` is refused at launch | The same weaker prompt; no unattended release today. [MUX-246](../backlog/MUX-246-daemon-auto-approves-gates-on-self-approval-runs.md) would widen who can release it |

No occurrence has been recorded: this was found by reviewing PR #315, not by a failed run.

### The git steps today

From `muxcode graph export` at `1817231`. None has an `unknown` edge:

| Template | Step | On success | On failure |
|----------|------|------------|------------|
| 50 | `create-branch` | `refresh` | run fails |
| 50 | `sync` | `refresh` | `sync-conflict` |
| 50 | `commit` | `tracker-phase-done` | `stuck-gate` |
| 50 | `push-pr` | `tracker-pr-opened` | run fails |
| 55 | `to-main` | `select` | run fails |
| 55 | `sync`, `pr-sync` | `refresh`, `pr-refresh` | `sync-conflict`, `pr-sync-conflict` |
| 55 | `ship` | `issue-pr-opened` | `ship-stuck-gate` |
| 55 | `pr-push` | `pr-reply` | run fails |
| 55 | `merge` | `select` | run fails |

`merge` is the costliest in 55: released as success, the loop selects the next defect although the PR
may be unmerged and the checkout still on its branch.

## Requirements

### Acceptance criteria

- [x] Every git step in the table above routes `unknown` to a `wait_human` hold marked
      `never_auto_approve`, and to nothing else
- [x] On a `55 --auto-approve` run, a git step that ends `unknown` parks for a person; the daemon does
      not release it and the next step is not dispatched
- [x] The hold's message carries the step's own report and says what approving does
- [x] Approving a hold goes where the table under Technical approach says
- [x] `failure` and `success` routes are unchanged in both templates
- [x] A `55 --auto-approve` run whose steps all succeed still parks at no ordinary gate
- [x] `57-epic-story-loop` behaves as before

### Technical approach

Reuse `unverifiedStepGate` and `unverifiedStepEdges` (`bus/graph_templates.go`). The rule is 57's: a
step with a resolve-by-hand hold that already fits uses it; any other gets a `<step>-unverified` hold
that goes on to the step's success target.

| Template | Step | `unknown` goes to | Approving it |
|----------|------|-------------------|--------------|
| 50 | `create-branch` | `create-branch-unverified` (new) | `refresh` |
| 50 | `sync` | `sync-conflict` | `refresh` |
| 50 | `commit` | `commit-unverified` (new) | `tracker-phase-done` |
| 50 | `push-pr` | `push-pr-unverified` (new) | `tracker-pr-opened` |
| 55 | `to-main` | `to-main-unverified` (new) | `select` |
| 55 | `sync`, `pr-sync` | `sync-conflict`, `pr-sync-conflict` | `refresh`, `pr-refresh` |
| 55 | `ship` | `ship-stuck-gate` | retries `ship` |
| 55 | `pr-push` | `pr-push-unverified` (new) | `pr-reply` |
| 55 | `merge` | `merge-unverified` (new) | `select` |

Choices plan made while filing; the user may overrule any:

- **50's `commit` does not use `stuck-gate`.** That gate retries the phase through `refresh` and
  `implement`. After a commit that did land, it would skip `tracker-phase-done` and `loop-check`, and its
  message says the commit was not attempted.
- **55's `ship` retries.** Its message already switches to an existing branch, skips an empty commit and
  reports an existing PR, so a second pass is safe. `ship-stuck-gate`'s message must also cover "finished
  with nothing proving it succeeded", as 57's does.
- **55's `merge` gets no retry.** It has no failure hold to share, and a merge that did land cannot be
  repeated.
- **50's holds are `never_auto_approve` too**, its `sync-conflict` included, though 50 is not
  `auto_approvable`: the mark keeps them safe in a user's copy that is.
- **The sync edge goes in the shared `freshnessCheckEdges`**, as 57 has it in `storyFreshnessEdges`. 60,
  80 and 90 use that helper and gain the edge as well. 50 writes its freshness edges inline and needs its
  own.

Out of scope: the other templates' git steps (`15`, `20`, `40`, `70`, `80`, `90`, `100` and `110`) have
no `unknown` edge either. None is `auto_approvable`.
`pr-reply` and the `pr-read` steps are left alone, as in 57.

### Key files

| File | Change |
|------|--------|
| `tools/muxcode/bus/graph_templates.go` | The holds and edges in 50 and 55; `freshnessCheckEdges`; the helpers' comments, which name 57 alone |
| `tools/muxcode/bus/epic_story_loop_template_test.go` | `TestEpicStoryLoopUnverifiedGitStepsWaitForAPerson`, to widen to 50 and 55 |
| `tools/muxcode/bus/gate_auto_approve_test.go` | `TestDefectLoopAutoApproval` pins 55's exact list of manual gates |
| `scripts/test-unverified-git-steps.sh` | New integration test |

### Related

- [MUX-258](../completed/MUX-258-epic-story-loop.md), "PR #315 review fixes": the fix in 57
- [MUX-246](../backlog/MUX-246-daemon-auto-approves-gates-on-self-approval-runs.md): more runs whose holds the
  daemon would release

## Implementation

### Phase 1: 55-defect-backlog-loop

- [x] `unknown` edges and holds for `to-main`, `ship`, `pr-push` and `merge`
- [x] `sync` and `pr-sync` route `unknown` to their conflict holds, through `freshnessCheckEdges`
- [x] `ship-stuck-gate`'s message covers an unproven ship
- [x] Unit test: every git step of 55 has exactly one `unknown` edge, to a `never_auto_approve` gate, with
      a floor on the number of steps checked
- [x] `TestDefectLoopAutoApproval` lists the new holds
- [x] Templates 60, 80 and 90 still validate with the shared edge

### Phase 2: 50-spec-to-pr

- [x] `unknown` edges and holds for `create-branch`, `sync`, `commit` and `push-pr`
- [x] The same unit test covers 50
- [x] Unit test: approving `commit-unverified` reaches `tracker-phase-done`, not `implement`
- [x] Negative control: with a template's `unknown` edges removed, the unit test fails

### Phase 3: Docs

- [x] `docs/agent-bus.md`: the 50 and 55 shapes, and the `never_auto_approve` list
- [x] `docs/architecture.md`: "An unknown outcome never counts as success" names 50 and 55 as well as 57
- [x] `CLAUDE.md`: the gate auto-approval line's hold list

### Phase 4: Integration test

- [x] Create `scripts/test-unverified-git-steps.sh`: hermetic, private tmux server, scratch daemon and
      stand-in agents, driving 55 and 50 as exported with their spawn nodes turned into sends, as
      `scripts/test-epic-story-loop.sh` does for 57
- [x] `55 --auto-approve`, launched as the user: a `ship` reply with no `EXIT=<n>` parks at
      `ship-stuck-gate`, `issue-pr-opened` is never dispatched, and the log holds no `auto-approve` release
      for it
- [x] The same run, approved by the user, retries `ship` and goes on
- [x] 55: an unproven `merge` parks at `merge-unverified` and `select` is not dispatched again until the
      user approves
- [x] 50: an unproven `push-pr` parks at `push-pr-unverified`, and the hold's message carries the step's
      report
- [x] Positive control: the same 55 run with every reply proven completes and parks at no ordinary gate
- [x] Negative control: 55 with its `unknown` edges stripped goes past the unproven `ship`, so the check can
      fail
- [x] Coverage floor, so a skipped section cannot report green
- [x] Entry in `docs/integration-tests.md`
- [x] Run the script, and `scripts/test-epic-story-loop.sh` and `scripts/test-branch-freshness-gate.sh` as
      regressions, and record pass and fail counts here

#### Phase 4 run

Recorded 2026-12-17 from the run agent's replies; plan ran nothing.

| Script | Result |
|--------|--------|
| `test-unverified-git-steps.sh`, after the review fix (15:40, task `1797539800-spawn-36388e8a-e3f41390`) | Exit 0: 31 passed, 0 failed (floor 31) |
| The same, before it (15:05, task `1797537794-spawn-36388e8a-a22c04e7`) | Exit 0: 29 passed, 0 failed (floor 29) |
| The same, first run (15:03, task id ending `cd58d13d`) | Exit 1: 23 passed, 6 failed, all in section D — a script bug: D set its active spec before switching to its own session (the worker's account); fixed |
| `test-epic-story-loop.sh`, regression (15:10, task `1797537947-spawn-36388e8a-84cdff99`) | Exit 0: 50 passed, 0 failed (floor 50) |
| `test-branch-freshness-gate.sh`, regression, after the review fix (15:45, task `1797540219-spawn-36388e8a-93a42397`) | Exit 0: 62 passed, 0 failed (floor 62) |
| The same code, the run before (15:43, task `1797540079-spawn-36388e8a-3ff8b427`) | Exit 1: 61 passed, 1 failed — "2: implement is ready" |
| The same, before the review fix (15:24, task `1797538968-spawn-36388e8a-454a4668`) | Exit 0: 62 passed, 0 failed (floor 62) |
| The same, first run (15:22, task `1797537947-spawn-36388e8a-04fb9a7f`) | Exit 1: 26 passed, 36 failed |

**Review fix (2026-12-17).** With `merge-unverified → select` added, 55 had two edges to the next defect,
each counting its own `max_iterations_from_backlog`, so alternating them allowed twice the backlog. The
budget is now one cap on `activated → issue-started`, as 57's is on `selected → branch-lookup`. Section E
of the script covers it, with a tagged control. `test-epic-story-loop.sh` was not run again after it: the
fix does not touch 57.

**One intermittent failure.** The freshness script failed one check at 15:43 and passed at 15:45 on the same
code: in a fresh `50-spec-to-pr` run, `implement` was `ready` but not dispatched when the check's 30 s wait
ended. The cause was not investigated.

**Found and fixed here.** `test-branch-freshness-gate.sh` had been broken since MUX-256, not by this
change: 50 and 90 now open by resolving their tracker items and 55 at its tracker consent, and the script
answered neither, so no run reached its freshness check. `pass_tracker_consent` now does.

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-259-git-step-with-no-proven-outcome-passes-as-success | 35m | 2026-12-17 15:46 |

## Status

Complete — closed out 2026-12-17 at 30/30 by `55-defect-backlog-loop` run
`1797462593-55-defect-backlog-loop-330a8828` and moved to `completed/`.

Earlier: activated 2026-12-17 by the same run (Defects rank 2; rank 1, MUX-122, is parked) and moved
to `drafts/`.

Earlier: filed 2026-12-16 by plan on the user's request, relayed by edit.
