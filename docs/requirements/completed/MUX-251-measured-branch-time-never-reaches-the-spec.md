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
| **Which road each of the four stories took** | Established 2026-12-04: see [Phase 1 findings](#phase-1-findings). None took a graph road |
| Whether an active spec was set when the 2026-11-20 review landed | Not established positively; see [Phase 1 findings](#phase-1-findings). The review was suppressed whatever the pointer was |

### Phase 1 findings

Gathered 2026-12-04 by the implement worker of `55-defect-backlog-loop` run
`1796412411-55-defect-backlog-loop-994ae7fd`, from each session's lifecycle log, its bus log and
`~/.config/muxcode/branch-time.json`. Times are local (UTC-5). Plan checked two of the claims
itself: the silent return in `notifyPlanOnReview`, and that the six completed specs named below
hold no `## Time Tracking` section. The rest is recorded as reported.

#### Which road each story's reviews took

| Story | Session | Reviews in window | Graph-stamped | Active spec when reviewed | Daemon `verify-spec` | Road |
|-------|---------|-------------------|---------------|---------------------------|----------------------|------|
| PBP1-5343 | is-advising-gateway | 12-02 13:31–13:41: passes `1796236305`, `1796236328`, `1796236404`, `1796236870`; failures `1796236736`, `1796236798` (`plan-verify-withheld`) | None — all hook-chain (test→review) or edit-requested | None — `spec-none` at re-init 12-02 11:18, no `spec-set` row since | None sent | No active spec: `notifyPlanOnReview` returns at `specPath == ""` with no lifecycle row |
| PBP1-5348 | is-advising-gateway | 12-03 12:20 pass `1796318416`; 17:01 failure `1796335273` (withheld); 17:02 `1796335329`; 17:03 pass `1796335393`. The 17:0x reviews were on `PBP1-5101-appstate-registrations` | None | None | None sent | No active spec (silent) |
| PBP1-5336 | is-admissions-gateway | 12-02 13:31 failure `1796236284` (withheld); passes 13:55, 14:08, 14:09 (×2), 14:10 (×2); 12-03 09:54 pass `1796309685` | None | None — `spec-none` at re-init 12-02 13:23, no `spec-set` row since | None sent | No active spec (silent) |
| PBP1-5340 | is-service-providers-gateway | 12-01 14:15 failure (withheld); passes 14:19, 14:20, 16:52, 17:01, 17:02 | None — the `50-spec-to-pr` run `1796150802-…-7e4fe0e6` failed at 13:50 ("node fix failed with no live edge") before any review | Yes — `spec-set` 12-01 13:46 `via=graph-launch` | Two, 14:19 and 17:01, each asking for the branch's active time; plan recorded 40m (2420 s) | The daemon road worked. 1918 s (32m) accrued after the last `verify-spec` at 17:01, and the spec was never closed out (still in `drafts/` — the [MUX-252](../backlog/MUX-252-pr-created-with-spec-still-in-drafts.md) road) |

Every review reply in the three bus logs has an empty `graph_run` and `graph_node`. There is no
`plan-verify-graph-owned` row for any of the four stories.

#### The 2026-11-20 `plan-verify-graph-owned` row

is-advising-gateway, 11-20 15:55, review `1795208111-review-b081397b`, run
`1795207989-30-build-test-review-8c18d0d0`, launched by edit (autonomous) at 15:53 and failed at
15:55 with "node review failed with no live edge" — the MUX-239 shape.

Whether an active spec was set is **not established positively**. The log, which starts
2026-10-07, holds no `spec-set`, `spec-clear` or `spec-kept` row; the next pointer row is
`spec-none` at re-init 11-24 12:11; the bus directory holds no active-spec file now. The
graph-owned branch runs before the spec check, so the review was suppressed whatever the pointer
was. The run predates the four stories and is tied to none of them.

#### Cause 2 evidence: specs shipped by `55-defect-backlog-loop` since MUX-219

None of MUX-219, 231, 238, 239, 240 and 247 in `docs/requirements/completed/` has a
`## Time Tracking` section.

| Branch | Ledger seconds | `lastRecordedSeconds` |
|--------|----------------|-----------------------|
| MUX-219 | 30 | 0 |
| MUX-231 | 35 | 0 |
| MUX-238 | 35 | 0 |
| MUX-239 | 40 | 0 |
| MUX-240 | 34 | 0 |
| MUX-247 | 38 | 0 |
| MUX-252 | 48 | 0 |
| MUX-253 | 172 | 0 |

The 55 loop works each defect on `main`, which is ignored and has no ledger row, and creates the
branch only at ship. So for a 55-shipped defect the implementation time is never measured at all.
Close-out recording (Decision 3) cannot recover it, on `main` or on the branch. This is Phase 4's
stop condition, established now.

#### Conclusions

- **Cause 1** (graph-owned suppression) caused none of the four losses.
- **Cause 2** (a graph `verify-spec` carries no time request) caused none of the four losses
  either. It is real for 50 and 55 runs, as the table above shows.
- **A cause this spec did not name, three stories (5348, 5343, 5336):** no active spec was set,
  and `notifyPlanOnReview` (`tools/muxcode/daemon/daemon.go`) returns at
  `if specPath == "" { return }` with no row — unlike the pointer-unprovable and spec-missing
  branches beside it, which log `plan-verify-skipped`. Passing reviews fired nothing and logged
  nothing.
- **PBP1-5340:** the daemon road worked. The loss is the time after the last `verify-spec`, plus
  a spec that was never closed out.
- **How the three completed specs reached `completed/`:** by hand. Edit sent plan an
  `update-docs` close-out request (5343 on 12-02 14:34; 5348 on 12-03 12:26 and 12:29; 5336 on
  12-03 10:10). Plan edited the content and refused the move, a git write; the commit agent ran
  `git mv`. No `close-spec` action was used. So Decision 3's hand close-out arrives as
  `update-docs`, and plan never performs the move: its time recording has to happen at that
  `update-docs` close-out.

#### Questions for the user — answered 2026-12-04, Decisions 5 to 7

The run stopped before Phase 2 on these.

| # | Question |
|---|----------|
| Q1 | Should the daemon log a row (for example `plan-verify-skipped` "no active spec") when a passing review finds no active spec, so the loss is not silent? In this spec, or a new defect? |
| Q2 | Is close-out recording (Decision 3) enough for the no-active-spec road, given that hand close-outs arrive as `update-docs` and plan does not move the file? If yes, Phase 4's `agents/planner.md` change must cover an `update-docs` close-out, not only `close-spec` |
| Q3 | 55-shipped defects: their work time is never measured, because `main` is ignored. Accept that, measure `main` while a 55 run holds an active spec, or something else? |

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
with it. Checked in Phase 1: none of the six specs shipped by a 55 run since MUX-219 has a time
row, and for those the time was never measured at all (see
[Phase 1 findings](#phase-1-findings)).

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
  here. [MUX-252](../backlog/MUX-252-pr-created-with-spec-still-in-drafts.md) covers that road.
- `55-defect-backlog-loop` works each defect on `main` and creates the branch at ship. `main` is
  on the ignore list, so its close-out names no branch. Phase 1 established that this time is
  never measured. Decision 7 measures it; Phase 5 builds that.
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

### Decisions 5 to 7: Phase 1's questions — confirmed by the user, 2026-12-04

They answer Q1 to Q3 of the [Phase 1 findings](#phase-1-findings). The answers reached plan
twice that day:

| When | Road | Q1 | Q2 | Q3 |
|------|------|----|----|----|
| ~14:35 | Typed at the prompt of the run's implement worker (`spawn-98ff39e5`), relayed by it; plan read the typed line in that pane: "yes log it in MUX-251, update-docs close-outs too, accept main" | Yes, here | Yes | Accept `main` as unmeasured |
| 14:47 | Edit's questions to the user, relayed by edit | Yes, here | Yes, both roads | **Measure `main` during a 55 run** |

Q1 and Q2 agree. Q3 did not, and edit asked the user again: the user confirmed the later answer,
relayed by edit at 14:48. "Accept main" is superseded.

| # | Answers | Decision |
|---|---------|----------|
| 5 | Q1 | The daemon logs a lifecycle row when a passing review finds no active spec — `plan-verify-skipped`, reason "no active spec" — where `notifyPlanOnReview` returned silently. In this spec, not a new defect |
| 6 | Q2 | Time is recorded on any close-out: a `close-spec`, or a hand close-out that arrives as an `update-docs` request and is followed by a `git mv` from commit. Plan records the time at that close-out |
| 7 | Q3 | While a `55-defect-backlog-loop` run holds an active spec, time on `main` counts toward that spec. Ordinary time on `main` stays ignored |

**How Decision 7 is carried out — plan's reading, for the user to correct.**

- The time accrues to the ledger row of the branch the defect will ship on, `<id>-<slug>` from
  the spec's filename, so the row carries on unchanged once the ship step creates that branch.
- "Holds an active spec" means a `55-defect-backlog-loop` run is running or waiting on a gate
  and an active spec is set. A failed, cancelled or completed run stops the accrual.
- The 55 loop's `verify-spec` and `close-spec` dispatches on `main` name that branch for
  recording, so plan's procedure needs no second case.
- Other graphs and hand work on `main` are unchanged.

## Requirements

### Acceptance criteria

- [x] A passing review dispatched by a run whose graph has no `verify-spec` node reachable from
      the review sends plan exactly one daemon `verify-spec`, naming the branch, when an active
      spec is set; no `plan-verify-graph-owned` row is written for it
- [x] **Negative control:** a passing review in a `50-spec-to-pr`-shaped run still sends plan
      exactly one `verify-spec`, the run's, with the `plan-verify-graph-owned` row — MUX-219 holds
- [x] A graph `verify-spec` dispatch on a tracked branch asks for time recording and names the
      branch; on an ignored branch it does not
- [x] After that dispatch is answered by the procedure in `agents/planner.md`, the spec's
      `## Time Tracking` row equals the ledger's `formatted` total and `unrecordedSeconds` is 0
- [x] **Negative control:** a failing review in a run with no verify node still sends plan nothing
      and writes `plan-verify-withheld` — the verdict gate is unchanged
- [x] A graph `close-spec` dispatch on a tracked branch asks for time recording and names the
      branch; on an ignored branch it does not
- [x] A spec closed out with no `verify-spec` ever answered for it has a `## Time Tracking` row
      equal to the ledger's `formatted` total, and `unrecordedSeconds` is 0
- [x] A close-out by hand, whose message names no branch, records the current branch's time the
      same way
- [x] **Negative control:** a close-out on an ignored branch writes no row and creates no
      `## Time Tracking` section
- [x] **Negative control:** a close-out refused for open items records no time and changes
      nothing in the spec
- [x] Phase 1's table records, for each of the four stories, which road its reviews took, or that
      the evidence is gone
- [x] A passing review that finds no active spec writes one `plan-verify-skipped` row naming the
      review id and "no active spec", and sends plan nothing (Decision 5)
- [x] A close-out that arrives as an `update-docs` request records the branch's time by the same
      procedure as `close-spec` (Decision 6)
- [x] While a `55-defect-backlog-loop` run holds an active spec, time on `main` accrues to the
      ledger row of that spec's ship branch, and the run's `verify-spec` and `close-spec`
      dispatches name it for recording (Decision 7)
- [x] A defect shipped by a 55 run has a `## Time Tracking` row equal to that ledger total
- [x] **Negative control:** time on `main` with no 55 run, or with a 55 run and no active spec,
      accrues nowhere, as today
- [x] **Negative control:** a 55 run that fails or is cancelled stops the accrual
- [x] `docs/architecture.md` and `CLAUDE.md` state when a run owns a review's verification, and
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

- [x] For PBP1-5348, 5343, 5336 and 5340, read each session's lifecycle log and bus log for the
      reviews on that branch and record in a table here: graph-owned, withheld, no active spec, or
      evidence rotated out
- [x] Record whether an active spec was set when each surviving `plan-verify-graph-owned` row was
      written — not established positively; recorded with why
- [x] Check one spec shipped by a `50-spec-to-pr` or `55-defect-backlog-loop` run since MUX-219
      for a time row, and record the result as evidence for Cause 2
- [x] If a story's loss has a cause this spec does not name, record it and stop for the user
      before Phase 2 — stopped 2026-12-04 on an unnamed cause (no active spec, silent); answered
      by the user the same day, Decisions 5 to 7

### Phase 2: Ownership follows the graph

- [x] `graphOwnedReview` reports owned only when the run's graph has a `verify-spec` send node
      reachable from the review node; an unreadable run is not owned and the reason is logged
- [x] A review not owned on that test takes `notifyPlanOnReview` unchanged
- [x] Unit tests: each builtin with a review node classified as the table under Cause 1 expects;
      a user template with a review and no plan node is not owned
- [x] `notifyPlanOnReview` writes a `plan-verify-skipped` row naming the review id when no
      active spec is set (Decision 5)
- [x] Unit test: a passing review with no pointer writes that row; **negative control** — a
      failing one still writes only `plan-verify-withheld`

Verified by plan 2026-12-04 against the working tree, with `./test.sh` passing after the change
(both modules) and `scripts/test-graph-verify-once.sh` at 21 passed, 0 failed, floor 21.

- Reachability is `Graph.VerifyNodeReachable` (`bus/graph.go`): a forward search from the review
  node over every edge, loop edges included, to a plan `verify-spec` send node.
- A stamped review that is not owned writes a new row, `plan-verify-graph-unowned`, naming run,
  node and reason. The spec did not name that row; Phase 6 documents it.
- **Edit's call, for the user:** 55's `pr-review` reads as owned, because `update-spec` is
  reachable from it only through the merge → select loop, which is the next defect. Its own spec
  is closed by then, so no daemon `verify-spec` fires for a `pr-review`. Nothing verifies PR
  review fixes against the spec; that was so before this change too.

### Phase 3: A graph verify-spec carries the time request

- [x] A graph `verify-spec` dispatch appends the same sentence the daemon's does, under the same
      conditions, from one shared function
- [x] Unit tests: tracked branch named; ignored branch omitted; unresolvable repo directory omitted

Verified by plan 2026-12-04 against the working tree, with `./test.sh` passing after the change.
The shared function is `BranchTimeInstruction` (`bus/timetrack.go`), used by `notifyPlanOnReview`
and by `graphSendMessage` for a plan `verify-spec` send node. On `main` during a 55 run it still
names nothing; Phase 5 routes that through the same function.

### Phase 4: Close-out records time

- [x] The `close-spec` nodes of `50-spec-to-pr` and `55-defect-backlog-loop` carry the time
      request from Phase 3's shared function, under the same conditions
- [x] `agents/planner.md`: close-out records branch time before the spec moves, by the existing
      recording procedure; with no branch named, plan reads the current branch and skips only an
      ignored one; a refused close-out records nothing
- [x] Plan's close-out reply states the total recorded, or why none was
- [x] Unit tests: both builtin `close-spec` messages name a tracked branch and omit an ignored one
- [x] `agents/planner.md`: a close-out that arrives as an `update-docs` request records branch
      time by the same procedure (Decision 6)
- [x] Record what Phase 1 found for 55-shipped defects — recorded under Phase 1 findings: their
      time on `main` is never measured. The user's answer is Decision 7; Phase 5 builds it

Verified by plan 2026-12-04 against the working tree, with the run's build, test and review nodes
passing after the change.

- `graphSendMessage` (`bus/graph_exec.go`) appends `BranchTimeInstruction` to a plan `close-spec`
  send as well as a `verify-spec`. It applies to any template's plan `close-spec` node, not only
  the two builtins.
- The procedure is the new "Close-out records time" section of `agents/planner.md`. A running
  plan agent reads the installed definition, so it follows the section only after an install and
  a plan reload.
- The unit test is `TestGraphSendMessage_BuiltinCloseSpecCarriesBranchTime`. No integration
  script ran; the close-out acceptance criteria stay open for Phase 7.

### Phase 5: Main time during a 55 run

- [x] One function answers, for a session on an ignored branch, which ledger row time accrues
      to: the ship branch of the active spec while a `55-defect-backlog-loop` run is live, else
      none
- [x] The accrual road asks it; every other use of `BranchTimeIgnored` is unchanged
- [x] The 55 loop's `verify-spec` and `close-spec` dispatches on `main` name that branch through
      Phase 3's shared function
- [x] `muxcode branch-time show` on `main` during such a run names the row time is accruing to
- [x] Unit tests: a live 55 run with an active spec; a live run with none; a failed run; another
      template's run on `main`; a tracked branch, where nothing changes

Verified by plan 2026-12-04 against the working tree, with the run's build, test and review nodes
passing after the change (review: 0 must-fix, 0 should-fix).

- The function is `BranchTimeTarget` (`bus/branch_time_target.go`). `DefectLoopShipBranch` names
  the ship branch as the active spec's filename without `.md`, while a `55-defect-backlog-loop`
  run is in state `running`. A run parked on a gate is still running; a failed, canceled or
  completed run, or no active spec, gives none.
- `checkBranchTime` (`daemon/daemon.go`) is the one accrual road and asks it.
  `BranchTimeInstruction` now takes the session and names the same row.
- `branch-time show --json` gains an `accruesTo` field, set only on an ignored current branch
  during such a run. Plan's hand close-out reads it (`agents/planner.md`, changed in this
  phase's review fix).
- Seen live in this run on `main`: `branch-time show` named this spec's ship-branch row, and the
  run's own `verify-spec` named that branch. No integration script ran; the Decision 7
  acceptance criteria stay open for Phase 7.
- **Edit's call, for the user:** a daemon `verify-spec` for a hand-requested review on `main`
  during a live 55 run also names the ship branch, since both senders share `BranchTimeTarget`.

### Phase 6: Docs

- [x] `docs/architecture.md`: the spec-verification section states the ownership test, that
      both senders carry the time request, and that close-out records time
- [x] `CLAUDE.md`: the Spec verification constraint, the same three facts
- [x] `agents/planner.md`: say that a graph `verify-spec` may name a branch and is handled like
      the daemon's
- [x] `docs/architecture.md` and `CLAUDE.md`: the no-active-spec row, the `update-docs`
      close-out, and that a 55 run's time on `main` is measured

### Phase 7: Integration test

- [x] Create `scripts/test-graph-owned-verify-time.sh`: scratch daemon on a private tmux server, a
      committed scratch repo on a tracked branch with an active spec, the script playing review
      and plan
- [x] Test: a `30-build-test-review`-shaped run answered clean sends plan one daemon `verify-spec`
      naming the branch, with no `plan-verify-graph-owned` row
- [x] Test: a run with `review` → `update-spec` answered clean sends plan one `verify-spec`, the
      run's, and it names the branch
- [x] Test: plan's stand-in follows the recording procedure against a seeded ledger; the spec row
      equals the ledger total and `unrecordedSeconds` reads 0
- [x] Test: a spec closed out by a graph `close-spec` with no `verify-spec` answered before it
      gets its row from the ledger, and `unrecordedSeconds` reads 0
- [x] Test: a passing review with no active spec writes `plan-verify-skipped` and sends plan
      nothing
- [x] Test: a close-out sent as `update-docs` records the branch's time; the spec row equals the
      ledger total
- [x] Test: a hand `update-docs` close-out naming no branch, on `main` during a live
      `55-defect-backlog-loop` run with an active spec, records the row of the branch that
      `muxcode branch-time show --json` reports as `accruesTo` (the ship branch), from that
      branch's own totals, never `main`'s
- [x] **Negative control:** the same close-out on `main` with no live 55 run records nothing and
      creates no `## Time Tracking` section
- [x] **Negative control:** a close-out refused for an open item leaves the spec byte-identical
      and the ledger's `lastRecordedSeconds` unchanged
- [x] Test: a `55-defect-backlog-loop`-shaped run on `main` with an active spec accrues time to
      the spec's ship-branch row, its `verify-spec` and `close-spec` name that branch, and the
      closed spec's row equals the ledger total
- [x] **Negative control:** the same run failed or cancelled accrues nothing further — the script
      drives the cancelled run; the failed state, and a live run with no active spec, are pinned
      by `TestBranchTimeTarget` (`bus/branch_time_target_test.go`), not by the script
- [x] **Negative control:** on `main` with no 55 run neither `verify-spec` nor `close-spec` names
      a branch, and nothing accrues
- [x] **Negative control:** a failing review in the no-verify-node run sends plan nothing
- [x] **Control:** a build from a copy with Phase 2's reachability test removed writes
      `plan-verify-graph-owned` for the `30`-shaped run and sends plan nothing — the 2026-11-20 row
- [x] Coverage floor; run it and `scripts/test-graph-verify-once.sh`, and record the counts here
      — 2026-12-04, run agent: `test-graph-owned-verify-time.sh` 50 passed, 0 failed (floor 50,
      sections A to J, run 5; runs 2 and 3 failed two section H checks at 44/46 before the fix,
      run 4 passed 46/46 at the earlier floor); `test-graph-verify-once.sh` 21 passed, 0 failed
      (floor 21). `./test.sh` passed both modules at 15:50

**Found in Phase 7 and fixed in this change, on the user's request ("fix here"), so no spec is
filed:** a private tmux socket under macOS `$TMPDIR` exceeds the 104-byte `sun_path` limit, so
every tmux call fails "File name too long".

- `scripts/lib/private-tmux.sh` relocates the private server to a short `/tmp/mxt.XXXXXX` when
  the resolved socket directory leaves fewer than 23 bytes; `private_tmux_kill` removes it.
- Five scripts that set `TMUX_TMPDIR` directly moved their work dir from `$TMPDIR` to `/tmp`:
  `test-send-dedup-sender`, `test-graph-verify-once`, `test-reply-to-unknown`,
  `test-orphan-listener`, `test-graph-foreign-dispatch`.
- Edit reports a probe at 7/7 including its control, and `test-graph-verify-once.sh` at 21/21
  after the change.

## Out of scope

- Making a PR wait for close-out —
  [MUX-252](../backlog/MUX-252-pr-created-with-spec-still-in-drafts.md).
- Recording time for a spec that never closes out, or for work after close-out.
- Backfilling specs in other repositories. Done by hand on 2026-12-04 — Decision 4.
- Jira worklogs. `branch-time log-jira` reads the ledger, not the spec.
- PBP1-5338, which has no spec and no ledger row.
- Time on `main` outside a `55-defect-backlog-loop` run. It stays ignored.

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-251-measured-branch-time-never-reaches-the-spec | 42m | 2026-12-04 15:58 |

## Status

**Complete** — closed out 2026-12-04 by `55-defect-backlog-loop` run `1796412411`, 60/60, seven phases, nothing open. Activated 2026-12-04 by `55-defect-backlog-loop`; filed 2026-12-03. Phase 5's review added two
Phase 7 items that day (a hand close-out on `main` during a 55 run, and its negative control). Phase 1: it stopped for the user the same day on
a cause the spec did not name, and the user answered (Decisions 5 to 7, 19 items added, a new
Phase 5). Decision 7 was confirmed by the user the same day. Not parked: the user confirmed Decisions 1
to 3 on 2026-12-04, and Decision 4, the backfill, was decided and done the same day. Recording
at close-out added 12 items that day.
