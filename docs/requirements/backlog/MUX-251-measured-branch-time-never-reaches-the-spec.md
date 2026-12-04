# MUX-251: Measured Branch Time Never Reaches the Spec's Time Tracking Table

**Tracking:** [mkober/muxcode#291](https://github.com/mkober/muxcode/issues/291)

The daemon measures active time per branch, and the only thing that copies it into a spec's
`## Time Tracking` table is one sentence in the daemon's own `verify-spec` request to plan. A
review that a graph run dispatched gets no daemon `verify-spec` at all, and no graph node carries
that sentence. So work reviewed inside a graph run records no time in its spec, and nothing says
so: the ledger keeps counting, the spec stays empty, and the stories ship.

Filed 2026-12-03 on the user's request relayed by edit ("need to log and prioritize this as a
defect").

## Context

### What was observed

From the user's screenshot of 2026-12-03, relayed by edit, with the ledger column re-read by plan
from `~/.config/muxcode/branch-time.json` the same day.

| Story | Repo, spec location | `## Time Tracking` in spec | Ledger (`seconds`) | Ledger `lastRecordedSeconds` | Jira logged |
|-------|---------------------|----------------------------|--------------------|------------------------------|-------------|
| PBP1-5348 | is-advising-gateway, `completed/` | none | 6050 (1h 40m) | 0 | 4h |
| PBP1-5343 | is-advising-gateway, `completed/` | none | 6198 (1h 43m) | 0 | 3h |
| PBP1-5336 | is-admissions-gateway, `completed/` | none | 5579 (1h 32m) | 0 | 6h |
| PBP1-5340 | is-service-providers-gateway, `drafts/` | 40m (2026-12-01) | 4338 (1h 12m) | 2420 (40m) | 1h |
| PBP1-5338 | no spec | — | no row | — | 2h |

Three completed specs hold measured time and no row. The fourth has a row 32 minutes behind its
ledger.

**Two corrections to the report as relayed.** It gave PBP1-5336 no branch time; the ledger holds
5579 s for `PBP1-5336-add-studentinfo-aps`, so that story lost its time the same way and needs no
separate cause. It gave PBP1-5340 as matching at 40m; the ledger has moved on to 1h 12m.

### Standard of evidence

| Claim | How established |
|-------|-----------------|
| The spec columns and Jira hours | The user's screenshot, relayed by edit. Not read by plan |
| The ledger columns | Read by plan from the global ledger, 2026-12-03 |
| A graph-run review was handed to "the run" | One `plan-verify-graph-owned` row in `~/.config/muxcode/logs/is-advising-gateway.log`, 2026-11-20 15:55: review `1795208111-review-b081397b`, run `1795207989-30-build-test-review-8c18d0d0`, "the run verifies it; no daemon verify-spec". Read by plan. The log rotates at 1000 rows, so one row is what survives, not a count |
| That run's template verifies nothing | `muxcode graph export 30-build-test-review`: nodes `build`, `test`, `review`, `findings-gate`. No plan node. Read by plan |
| Later rows in the same log | `spec-none` ("No active spec to keep") 2026-12-02 11:18; `plan-verify-withheld failure … (EXIT sentinel)` at 13:38 and 13:39. Read by plan |
| **Which road each of the four stories took** | **Not established.** The one surviving row is not tied to a story. Phase 1 |
| Whether an active spec was set when the 2026-11-20 review landed | Not established |

### Cause 1: a graph-stamped review is suppressed whether or not its run verifies

`graphOwnedReview` (`daemon/daemon.go`, MUX-219) answers "did a graph run dispatch this review?"
from the request's `GraphRun` stamp. If yes, the daemon logs `plan-verify-graph-owned` and sends
plan nothing. Its comment states the assumption: "A run owns the review's verification — its
update-spec node on success, its fix node otherwise."

That holds for two builtins. Read by plan from `graph export`, 2026-12-03:

| Template | Review nodes | `verify-spec` nodes |
|----------|--------------|---------------------|
| `30-build-test-review` | `review` | none |
| `70-pr-local-review` | `review` | none |
| `80-pr-review-fix` | `review` | none |
| `90-ci-fix` | `review` | none |
| `50-spec-to-pr` | `review`, `close-review` | `update-spec`, `close-verify` |
| `55-defect-backlog-loop` | `review`, `pr-review` | `update-spec` |

A review in any of the first four is handed to a run that has no node to verify it. The spec gets
no criteria ticked and no time row. A user or project template with a review node and no plan
node behaves the same.

### Cause 2: no graph `verify-spec` node asks for time

The request to record time is one sentence, built in `notifyPlanOnReview` (`daemon/daemon.go`,
"Also record active time for branch %s into the spec's ## Time Tracking table"). No graph template
or executor code names a branch for time recording — a search of `bus/graph*.go` and
`cmd/graph.go` finds nothing. `agents/planner.md` tells plan to skip time recording when the
message names no branch.

So `50-spec-to-pr` and `55-defect-backlog-loop`, which do verify, verify without recording time.
Before MUX-219 each graph phase was verified twice, once by the run and once by the daemon, and
the daemon's copy carried the sentence. MUX-219 removed the duplicate and the time recording went
with it. Not checked: whether any spec shipped by a 50 or 55 run since MUX-219 has a time row.

### Nothing reports the gap

`muxcode branch-time show --json` reports `unrecordedSeconds`. No code reads it — it appears only
in `cmd/branchtime.go`, where it is computed. The loss is silent by construction.

### Blast radius

- Every project, every provider: the suppression is daemon-side.
- Any spec whose reviews all ran inside graph runs gets no time row. For a team that runs
  `30-build-test-review` as its normal cycle, that is every spec.
- The ledger is not lost. Every figure above is still there and can be recorded on request.
- The same four templates also get no criteria ticked after review. This spec's fix restores
  that too; it was not what the user reported.

### Family

- [MUX-219](../completed/MUX-219-graph-run-review-fires-verify-spec-twice.md) — introduced
  `graphOwnedReview`. Its fix is right for the two templates that verify.
- [MUX-172](../completed/MUX-172-plan-verify-gate-hardcodes-success.md) — the verdict gate that
  writes `plan-verify-withheld`.
- [MUX-001](../completed/MUX-001-branch-time-tracking.md) — branch time and the recording
  procedure.
- [MUX-168](../completed/MUX-168-reinit-purges-active-spec-graph-run-survives.md) — the active
  spec pointer across re-init.

## Decisions

### Proposed by plan, not confirmed by the user

| # | Proposal | Why |
|---|----------|-----|
| 1 | A run owns a review's verification only when a `verify-spec` node is reachable from that review node in the run's own graph. Otherwise the daemon fires as it does for a hand-requested review | It is the assumption `graphOwnedReview` already states, checked instead of assumed. MUX-219's single-verify result is unchanged for 50 and 55 |
| 2 | A graph `verify-spec` dispatch names the branch for time recording under the daemon's rule: omitted on an ignored branch, omitted when the repo directory cannot be resolved | One rule for both senders, so plan's procedure needs no second case |

Both restore behaviour the docs already describe; neither adds a surface. If the user wants
either done differently, this section is where it is recorded.

### Open — the user's, not blocking this spec

| # | Question | What bears on it |
|---|----------|------------------|
| 3 | Should time recording stop depending on `verify-spec` at all? | Roads that never fire one still lose time after this fix: no active spec, a review that never passes, a PR closed without review, a session with no review cycle. A record at close-out or ship, or a notice when a branch ships with unrecorded seconds, would cover them. That is a design, not a repair, and would be its own spec |
| 4 | Backfill the three completed specs and bring PBP1-5340 up to date? | The ledger holds every figure. Plan in each of those sessions can record them on request. Not done by this spec |

## Requirements

### Acceptance criteria

- [ ] A passing review dispatched by a run whose graph has no `verify-spec` node reachable from
      the review sends plan exactly one daemon `verify-spec`, naming the branch, when an active
      spec is set; no `plan-verify-graph-owned` row is written for it
- [ ] **Negative control:** a passing review in a `50-spec-to-pr`-shaped run still sends plan
      exactly one `verify-spec`, the run's, with the `plan-verify-graph-owned` row — MUX-219 holds
- [ ] A graph `verify-spec` dispatch on a tracked branch asks for time recording and names the
      branch; on an ignored branch it does not
- [ ] After that dispatch is answered by the procedure in `agents/planner.md`, the spec's
      `## Time Tracking` row equals the ledger's `formatted` total and `unrecordedSeconds` is 0
- [ ] **Negative control:** a failing review in a run with no verify node still sends plan nothing
      and writes `plan-verify-withheld` — the verdict gate is unchanged
- [ ] Phase 1's table records, for each of the four stories, which road its reviews took, or that
      the evidence is gone
- [ ] `docs/architecture.md` and `CLAUDE.md` state when a run owns a review's verification, and
      that a graph `verify-spec` carries the time request

### Key files

| File | Relevance |
|------|-----------|
| `tools/muxcode/daemon/daemon.go` | `graphOwnedReview`, `notifyPlanOnReview` and its time sentence |
| `tools/muxcode/bus/graph_templates.go` | The builtin `verify-spec` nodes |
| `tools/muxcode/bus/graph_exec.go` | Where a send node's message is expanded |
| `tools/muxcode/bus/timetrack.go`, `cmd/branchtime.go` | `BranchTimeIgnored`, the ledger, `unrecordedSeconds` |
| `agents/planner.md` | "Recording branch active time" — the procedure and its skip rule |
| `scripts/test-graph-verify-once.sh` | MUX-219's script; its controls must still pass |
| `scripts/test-graph-owned-verify-time.sh` | New |

## Implementation

### Phase 1: Establish what happened to the four stories

- [ ] For PBP1-5348, 5343, 5336 and 5340, read each session's lifecycle log and bus log for the
      reviews on that branch and record in a table here: graph-owned, withheld, no active spec, or
      evidence rotated out
- [ ] Record whether an active spec was set when each surviving `plan-verify-graph-owned` row was
      written
- [ ] Check one spec shipped by a `50-spec-to-pr` or `55-defect-backlog-loop` run since MUX-219
      for a time row, and record the result as evidence for Cause 2
- [ ] If a story's loss has a cause this spec does not name, record it and stop for the user
      before Phase 2

### Phase 2: Ownership follows the graph

- [ ] `graphOwnedReview` reports owned only when the run's graph has a `verify-spec` send node
      reachable from the review node; an unreadable run is not owned and the reason is logged
- [ ] A review not owned on that test takes `notifyPlanOnReview` unchanged
- [ ] Unit tests: each builtin with a review node classified as the table under Cause 1 expects;
      a user template with a review and no plan node is not owned

### Phase 3: A graph verify-spec carries the time request

- [ ] A graph `verify-spec` dispatch appends the same sentence the daemon's does, under the same
      conditions, from one shared function
- [ ] Unit tests: tracked branch named; ignored branch omitted; unresolvable repo directory omitted

### Phase 4: Docs

- [ ] `docs/architecture.md`: the spec-verification section states the ownership test and that
      both senders carry the time request
- [ ] `CLAUDE.md`: the Spec verification constraint, the same two facts
- [ ] `agents/planner.md`: say that a graph `verify-spec` may name a branch and is handled like
      the daemon's

### Phase 5: Integration test

- [ ] Create `scripts/test-graph-owned-verify-time.sh`: scratch daemon on a private tmux server, a
      committed scratch repo on a tracked branch with an active spec, the script playing review
      and plan
- [ ] Test: a `30-build-test-review`-shaped run answered clean sends plan one daemon `verify-spec`
      naming the branch, with no `plan-verify-graph-owned` row
- [ ] Test: a run with `review` → `update-spec` answered clean sends plan one `verify-spec`, the
      run's, and it names the branch
- [ ] Test: plan's stand-in follows the recording procedure against a seeded ledger; the spec row
      equals the ledger total and `unrecordedSeconds` reads 0
- [ ] **Negative control:** on `main` neither `verify-spec` names a branch
- [ ] **Negative control:** a failing review in the no-verify-node run sends plan nothing
- [ ] **Control:** a build from a copy with Phase 2's reachability test removed writes
      `plan-verify-graph-owned` for the `30`-shaped run and sends plan nothing — the 2026-11-20 row
- [ ] Coverage floor; run it and `scripts/test-graph-verify-once.sh`, and record the counts here

## Out of scope

- Recording time on roads that fire no `verify-spec` — Decision 3.
- Backfilling specs in other repositories — Decision 4.
- Jira worklogs. `branch-time log-jira` reads the ledger, not the spec.
- PBP1-5338, which has no spec and no ledger row.

## Status

**Backlog** — filed 2026-12-03, 0/27, not started. Not parked: Decisions 1 and 2 are plan's
proposals for a repair and are flagged for the user; Decisions 3 and 4 block nothing here.
