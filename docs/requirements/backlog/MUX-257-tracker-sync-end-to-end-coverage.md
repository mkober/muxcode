# MUX-257: Tracker Sync Is Not Exercised End to End Through the Builtin Templates

[MUX-256](../completed/MUX-256-graphs-keep-the-tracker-in-step.md) shipped the run-level tracker
grant with unit tests and a hermetic script, `scripts/test-graph-tracker-sync.sh`. The script proves
the authority — consent, grant, send-time judging, the failure notice — on small purpose-built
graphs with a scripted stand-in for plan. It does not run a builtin template from its first node to
its last, so four behaviours MUX-256 asked for are shown only by unit tests that pin a stage's
message text. This spec covers them end to end.

## Context

### Origin

User decision 2026-12-10, relayed by edit, at MUX-256's close-out: tick what the unit tests already
cover, and file what is genuinely untested end to end as a new backlog spec. Four MUX-256 items are
deferred here.

### What MUX-256 left

| Case | What exists today | What is missing |
|------|-------------------|-----------------|
| Per-template write order | `TestBuiltinStoryTemplatesKeepTrackerInStep` pins that each story template takes one consent, carries a notice, and that every tracker write is plan's and opens with the shared stage rules | No run of `10`, `15`, `50`, `80`, `90` or `110` shows the writes each makes, in order, against a tracker |
| `55-defect-backlog-loop` over two defects | `TestDefectLoopTakesOneIssueScopedConsent` pins one `defect-issues` consent and plan `issue-write` stages; `TestDefectIssuesGrantCoversActiveTrackingIssue` the class grant | No run crosses two defects on one consent, each written to its own tracking issue |
| `15-story-to-pr` → `50-spec-to-pr` child | `TestTrackerGrantInheritedOnlyForSameStory` covers inheritance, two children of successive passes and a different-story child, at the grant layer | No parent run starts a real child that makes its tracker writes with no second consent gate |
| Subtasks on a re-run | The subtasks stage text forbids "a second subtask for a phase that has one", pinned by the same template test | No second run over the same doc shows no duplicate subtask. The rule is plan's reading of a message; no code path holds it |

### Why the script stops short

A stand-in plan that follows a scripted reply only asserts its own script: it cannot show that a
real plan agent, reading a stage message, lists transitions, matches by name, or finds an existing
subtask by title. The cases above need either a plan stand-in that executes the stage rules
mechanically against recording stubs, or a live-session script.

## Requirements

### Acceptance criteria

- [ ] For each of `10-story-to-spec`, `15-story-to-pr`, `50-spec-to-pr`, `80-pr-review-fix`,
      `90-ci-fix` and `110-pr-merge`, a run of the builtin template on a tracked story records
      exactly the tracker writes MUX-256 lists for it, in order
- [ ] A `55-defect-backlog-loop` run over two defects parks at one consent gate, at launch, and
      writes to each defect's own tracking issue and to no other
- [ ] A `15-story-to-pr` run's `50-spec-to-pr` child makes its tracker writes on the parent's grant
      with no second consent gate; a child for a different story parks at its own
- [ ] A second run over a requirements doc that already maps its phases to subtasks creates no
      second subtask for any phase
- [ ] Negative controls: the write-order check fails when a stage is removed from a template; the
      duplicate-subtask check fails when the mapping is ignored
- [ ] The coverage is hermetic, or is listed as a live-session script with the reason

### Technical approach

**Decide the plan stand-in first.** Two roads, and the choice sets the rest:

| Road | Shows | Cost |
|------|-------|------|
| A mechanical stand-in: the script's plan reads each stage message and issues the stub calls the stage rules name | Write order, targets, the child and two-defect runs | It encodes the stage rules a second time; a rule plan would misread still passes |
| A live-session script (`MUXCODE_TEST_LIVE=1`) with the real plan agent against the recording stubs | The above, and that plan follows the rules — transition by name, subtask found by title | Slow, model-dependent, not in the default `test-all.sh` run |

**Reuse.** Extend `scripts/test-graph-tracker-sync.sh` or add a sibling; keep its stubs for
`muxcode atlassian` and `gh`, its private tmux server and its scratch daemon. Raise the coverage
floor in the same change.

**The subtask rule.** If the re-run case is to rest on code rather than on plan's reading, the
phase-to-subtask mapping under the doc's `## Tracker` heading needs a reader in the bus that the
stage can be checked against. That is a design change to MUX-256's Phase 3, not only a test.

### Key files

| File | Purpose |
|------|---------|
| `scripts/test-graph-tracker-sync.sh` | The hermetic script to extend, or the model for a sibling |
| `tools/muxcode/bus/graph_templates.go` | The builtin templates and their tracker stages |
| `tools/muxcode/bus/tracker_grant.go` | The grant, inheritance and the defect-issues scope |
| `tools/muxcode/bus/tracker_grant_test.go` | The unit tests these cases are pinned by today |
| `docs/integration-tests.md` | The script's catalog entry |

## Implementation

### Phase 1: Plan stand-in and stubs

- [ ] Choose the stand-in road (mechanical or live-session) and record the decision here
- [ ] Stubs record each `muxcode atlassian` and `gh issue` call with its arguments, in order
- [ ] A stub tracker state: transitions per issue, existing subtasks by title, an epic, a linked
      GitHub issue

### Phase 2: Per-template write order

- [ ] One tracked run per story template, from its first node to its last, gates approved as the
      user
- [ ] Assert the recorded writes against the list MUX-256 gives for that template, in order
- [ ] Negative control: a template with a stage removed fails the assertion

### Phase 3: Child run and defect loop

- [ ] `15-story-to-pr` → `50-spec-to-pr`: the child passes its consent on the inherited grant and
      its writes are recorded; a child for a different story parks
- [ ] `55-defect-backlog-loop` over two defects with tracking issues: one consent, issue writes for
      both, none to the other's issue
- [ ] A defect with no `**Tracking:**` line: its stages are skipped and nothing is written

### Phase 4: Subtasks on a re-run

- [ ] A second run over a doc whose `## Tracker` section already maps its phases creates no
      subtask
- [ ] Negative control: with the mapping removed and no subtask of that title, one is created
- [ ] If the rule moves into code, unit tests for the mapping read

### Phase 5: Integration test

- [ ] Create or extend the script (`scripts/test-graph-tracker-sync.sh` or
      `scripts/test-graph-tracker-e2e.sh`) with the sections of Phases 2–4
- [ ] Coverage floor raised to match, so a skipped section cannot report green
- [ ] Entry in `docs/integration-tests.md`, under live-session scripts if that road was chosen
- [ ] Run the script and record pass/fail counts in this spec

## Status

Backlog — filed 2026-12-10 by plan at MUX-256's close-out, on the user's decision relayed by edit.
No GitHub issue: this is test coverage, not a defect.
