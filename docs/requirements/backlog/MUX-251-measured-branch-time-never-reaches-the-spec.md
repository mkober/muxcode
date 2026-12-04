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

### Confirmed by the user, 2026-12-04

Relayed by edit, in the user's words: "use plan proposals, record at close out, need to verify
that the specs are being closed before a PR is created, sometimes it stays in drafts".

| # | Decision | Why |
|---|----------|-----|
| 1 | A run owns a review's verification only when a `verify-spec` node is reachable from that review node in the run's own graph. Otherwise the daemon fires as it does for a hand-requested review | Plan's proposal, confirmed. It is the assumption `graphOwnedReview` already states, checked instead of assumed. MUX-219's single-verify result is unchanged for 50 and 55 |
| 2 | A graph `verify-spec` dispatch names the branch for time recording under the daemon's rule: omitted on an ignored branch, omitted when the repo directory cannot be resolved | Plan's proposal, confirmed. One rule for both senders, so plan's procedure needs no second case |
| 3 | Time is also recorded at close-out. Closing a spec writes its `## Time Tracking` row from the ledger, whatever happened at `verify-spec` | The user's choice ("record at close out"). Close-out is the one step every finished spec passes, so a spec whose reviews never fired a `verify-spec` still gets its row |

**How Decision 3 is carried out — plan's reading, for the user to correct.**

- A graph `close-spec` dispatch names the branch under the same rule as Decision 2, from the
  same shared function.
- Plan records time on every close-out, by graph or by hand. When the message names no branch,
  plan reads the current branch itself and skips only an ignored one.
- Folding Decision 3 into this spec, not a new one, was edit's call: lost time is the defect.

**What close-out recording does not reach.**

- A spec that never closes out. A PR opened with its spec still in `drafts/` records nothing
  here. [MUX-252](./MUX-252-pr-created-with-spec-still-in-drafts.md) covers that road.
- `55-defect-backlog-loop` works each defect on `main` and creates the branch at ship. `main` is
  on the ignore list, so its close-out names no branch. Whether the ledger holds any time for a
  55-shipped defect is not established; Phase 1 checks it.
- Time spent after close-out, such as PR review fixes. The ledger keeps it; no later step
  copies it.

### Decision 4: backfill — decided and done, 2026-12-04

The user, relayed by edit: "backfill the four specs too". Plan wrote each row from the ledger
that day at 12:33 and marked it recorded. All four edits are uncommitted in their own repos.

| Story | Spec | Row written | Ledger seconds | Repo's branch at the time |
|-------|------|-------------|----------------|---------------------------|
| PBP1-5348 | is-advising-gateway, `completed/` | 1h 47m, new section | 6447 | `PBP1-5101-appstate-registrations` |
| PBP1-5343 | is-advising-gateway, `completed/` | 1h 43m, new section | 6198 | `PBP1-5101-appstate-registrations` |
| PBP1-5336 | is-admissions-gateway, `completed/` | 1h 35m, new section | 5708 | `PBP1-5336-add-studentinfo-aps` |
| PBP1-5340 | is-service-providers-gateway, `drafts/` | 1h 12m, was 40m | 4338 | `PBP1-5340-disable-appstate-elsmere-api` |

- PBP1-5348 and PBP1-5336 read higher than in the table under "What was observed": their
  ledgers accrued between 2026-12-03 and the backfill.
- PBP1-5336 is that repo's current branch and still accrues, so its row goes stale again until
  this spec ships.
- The two is-advising-gateway edits sit in a tree checked out on another story's branch.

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
- [ ] A graph `close-spec` dispatch on a tracked branch asks for time recording and names the
      branch; on an ignored branch it does not
- [ ] A spec closed out with no `verify-spec` ever answered for it has a `## Time Tracking` row
      equal to the ledger's `formatted` total, and `unrecordedSeconds` is 0
- [ ] A close-out by hand, whose message names no branch, records the current branch's time the
      same way
- [ ] **Negative control:** a close-out on an ignored branch writes no row and creates no
      `## Time Tracking` section
- [ ] **Negative control:** a close-out refused for open items records no time and changes
      nothing in the spec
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

### Phase 4: Close-out records time

- [ ] The `close-spec` nodes of `50-spec-to-pr` and `55-defect-backlog-loop` carry the time
      request from Phase 3's shared function, under the same conditions
- [ ] `agents/planner.md`: close-out records branch time before the spec moves, by the existing
      recording procedure; with no branch named, plan reads the current branch and skips only an
      ignored one; a refused close-out records nothing
- [ ] Plan's close-out reply states the total recorded, or why none was
- [ ] Unit tests: both builtin `close-spec` messages name a tracked branch and omit an ignored one
- [ ] Record what Phase 1 found for 55-shipped defects and, if they lose their time on `main`,
      stop for the user before Phase 5

### Phase 5: Docs

- [ ] `docs/architecture.md`: the spec-verification section states the ownership test, that
      both senders carry the time request, and that close-out records time
- [ ] `CLAUDE.md`: the Spec verification constraint, the same three facts
- [ ] `agents/planner.md`: say that a graph `verify-spec` may name a branch and is handled like
      the daemon's

### Phase 6: Integration test

- [ ] Create `scripts/test-graph-owned-verify-time.sh`: scratch daemon on a private tmux server, a
      committed scratch repo on a tracked branch with an active spec, the script playing review
      and plan
- [ ] Test: a `30-build-test-review`-shaped run answered clean sends plan one daemon `verify-spec`
      naming the branch, with no `plan-verify-graph-owned` row
- [ ] Test: a run with `review` → `update-spec` answered clean sends plan one `verify-spec`, the
      run's, and it names the branch
- [ ] Test: plan's stand-in follows the recording procedure against a seeded ledger; the spec row
      equals the ledger total and `unrecordedSeconds` reads 0
- [ ] Test: a spec closed out by a graph `close-spec` with no `verify-spec` answered before it
      gets its row from the ledger, and `unrecordedSeconds` reads 0
- [ ] **Negative control:** a close-out refused for an open item leaves the spec byte-identical
      and the ledger's `lastRecordedSeconds` unchanged
- [ ] **Negative control:** on `main` neither `verify-spec` nor `close-spec` names a branch
- [ ] **Negative control:** a failing review in the no-verify-node run sends plan nothing
- [ ] **Control:** a build from a copy with Phase 2's reachability test removed writes
      `plan-verify-graph-owned` for the `30`-shaped run and sends plan nothing — the 2026-11-20 row
- [ ] Coverage floor; run it and `scripts/test-graph-verify-once.sh`, and record the counts here

## Out of scope

- Making a PR wait for close-out —
  [MUX-252](./MUX-252-pr-created-with-spec-still-in-drafts.md).
- Recording time for a spec that never closes out, or for work after close-out.
- Backfilling specs in other repositories. Done by hand on 2026-12-04 — Decision 4.
- Jira worklogs. `branch-time log-jira` reads the ledger, not the spec.
- PBP1-5338, which has no spec and no ledger row.

## Status

**Backlog** — filed 2026-12-03, 0/39, not started. Not parked: the user confirmed Decisions 1
to 3 on 2026-12-04, and Decision 4, the backfill, was decided and done the same day. Recording
at close-out added 12 items that day.
