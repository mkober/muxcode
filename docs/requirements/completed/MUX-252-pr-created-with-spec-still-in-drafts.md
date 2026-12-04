# MUX-252: A PR Is Created With Its Spec Still in Drafts

**Tracking:** [mkober/muxcode#292](https://github.com/mkober/muxcode/issues/292)

A PR can be opened, and merged, while the spec it implements is still in
`docs/requirements/drafts/` with open items and status In Progress. Only the two spec-shipping
graphs make the PR wait for close-out. Every other road to a PR asks nothing about the spec, and
nothing reports a draft whose PR has merged.

Filed 2026-12-04 on the user's request relayed by edit ("need to verify that the specs are being
closed before a PR is created, sometimes it stays in drafts").

## Context

### What was observed

Read by plan on 2026-12-04 from `is-service-providers-gateway`: its `drafts/` folder, its git
log, its lifecycle log and its commit agent's history.

| Spec in `drafts/` | Ticked / open | Status line | PR |
|-------------------|---------------|-------------|----|
| `PBP1-5340-disable-appstate-elsmere-api.md` | 15 / 14 | In Progress; Phase 5 is post-deploy verification | Created 2026-12-01 17:03 by `gh pr create`, exit 0. Branch pushed, three commits |
| `PBP1-4850-login-id-email-collisions.md` | 30 / 40 | In Progress, "nothing actioned in Canvas yet" | #235, merged |
| `PROMGT-694-wssu-prod01-data-validation.md` | 42 / 3 | In Progress | #238 and #239, merged |

All three specs in that folder have a PR. Two are merged.

**Not established at filing — superseded by [Phase 1's findings](#phase-1-findings).** Whether
the PBP1-5340 PR is open or merged: plan cannot read PRs, and the branch is not in `origin/main`
as last fetched there. Which road created the two older PRs.

**Established 2026-12-04 (Phase 1).** The PBP1-5340 PR is #253, merged 2026-12-01T22:16:19Z, and
its spec is still in `drafts/` on `origin/main` — so all three are merged with their spec in
`drafts/`. The road that created #235, #238 and #239 cannot be established: the evidence is gone.

### How PBP1-5340 got there

From `~/.config/muxcode/logs/is-service-providers-gateway.log` and that session's
`commit-history.jsonl`, 2026-12-01:

| Time | Event |
|-------|-------|
| 13:46 | The user launches `50-spec-to-pr`; `spec-set … via=graph-launch` |
| 13:50 | `graph-run-failed`: "node fix failed with no live edge" |
| 14:19, 17:01 | Daemon `plan-verify` rows: the work carried on by hand |
| 17:03 | Commit runs `gh pr create --base main --title 'PBP1-5340 …'`, exit 0 |

The graph that would have held the PR behind close-out failed four minutes in. The work finished
by hand, and the hand road has no such hold.

### Which roads check

Read by plan from `muxcode graph export`, `agents/git-manager.md`, `skills/story-lifecycle.md`
and `bus/hook.go`.

| Road to a PR | Close-out first? |
|--------------|------------------|
| `50-spec-to-pr` | Yes. `close-spec` → `final-gate` → `push-pr`. A refused close-out goes to a worker and retries; no other edge reaches `push-pr` |
| `55-defect-backlog-loop` | Yes. `close-spec` → `ship-gate` → `ship` |
| A request to commit by hand ("create a PR") | **No.** The Pull Requests section of `agents/git-manager.md` names no spec. `hook.go` classifies `gh pr create` for commit authority, which asks who is asking, not what state the spec is in |
| `skills/story-lifecycle.md` | **No, by its own order.** Phase 6 creates the implementation PR; Phase 8 moves the spec to `completed/` after the PR is approved |
| `80-pr-review-fix`, `90-ci-fix` | Push to an existing PR. No mention of a spec |
| `110-pr-merge` | Merges. No mention of a spec, so nothing checks at merge either |

A failed or cancelled 50 run leaves its branch and its commits behind. Finishing from there by
hand is the ordinary recovery, and it is the unchecked road.

### Why a plain block would be wrong

Close-out refuses while any item is open. All three specs above hold items that cannot be done
before the PR: post-deploy verification, actions in Canvas, a production validation. For a spec
like that, "closed before the PR" is impossible as specs are written today. The repair has to say
what state such a spec must be in when its PR is opened. That is Decision 2.

### Blast radius

- Every project. The stricter the project's post-merge steps, the more often it happens.
- A spec left in `drafts/` after its PR merges reads as work in progress indefinitely.
- [MUX-251](../completed/MUX-251-measured-branch-time-never-reaches-the-spec.md) records time at close-out.
  A spec that never closes out gets no row from that road.

### Family

- [MUX-251](../completed/MUX-251-measured-branch-time-never-reaches-the-spec.md) — time recorded at
  close-out; depends on close-out happening.
- [MUX-114](../completed/MUX-114-close-spec-node-has-no-completion-check.md) — the close-spec completion guard: a spec with open items is not
  closed out. This spec is the other half: a PR is not opened around it.

## Decisions

### Decided by the user, 2026-12-04

Answered by the user through edit's questions and relayed to plan the same day.

| # | Question | Decision |
|---|----------|----------|
| 1 | When the spec is not closed out, what happens to the PR request? | **Refused.** The commit agent does not create the PR. The refusal names the spec, its open items and the remedy (close the spec out). The user can override it explicitly, as `--force` overrides the pre-commit safeguard |
| 2 | What state must a spec with post-merge steps be in when its PR opens? | **Closed out, with its post-merge items under a named heading.** Items that can only be done after merge sit under `### Post-merge`, the same pattern as `### Deferred`. Close-out and the PR check accept them as open, so the spec moves to `completed/` before the PR |
| 3 | Which spec belongs to a PR? | The active spec pointer; else the `drafts/` file whose name starts with the branch's id |
| 4 | Does `story-lifecycle` change its order? | **Yes.** Close-out moves ahead of PR creation in Phase 6. Post-merge work (Jira Done and the like) sits under the post-merge heading. `skills/story-lifecycle.md` changes |
| 5 | Is merge checked too, and are stale drafts reported? | **Both.** (a) `110-pr-merge` refuses, user-overridable, when the branch's spec is still in `drafts/`. (b) A stale-drafts report lists `drafts/` specs whose PR has already merged |

### How plan reads them — for the user to correct

These are not the user's words. Each is the reading the phases below are written to.

| # | Reading | Why it needs saying |
|---|---------|---------------------|
| R1 | **"Closed out" means the spec is not in `drafts/`.** A draft whose only open items are post-merge is still refused; the remedy is one close-out, which now succeeds | Otherwise the check would pass a spec that never moves |
| R2 | **`### Post-merge` differs from `### Deferred` in one way.** Both end the phase, so neither holds the phase loop. Deferred items still block close-out; post-merge items do not | Decision 2 names the pattern, not the difference |
| R3 | **A closed spec with post-merge items open says so.** Its status reads Complete with the open post-merge count, and the stale report (Decision 5b) lists it once its PR has merged, until the items are ticked | Nothing else would bring those items back to anyone's attention after the move to `completed/` |
| R4 | **The override is the user's, one PR at a time.** It names the branch, is granted by the user (typed, or relayed by edit), is never granted by the commit agent to itself, is spent by the PR it allows, and writes a lifecycle row. Its mechanical form is Phase 4's choice | "Like `--force`" fixes the intent, not who may type it |
| R5 | **In `110-pr-merge` the refusal is a gate.** A condition before the merge routes a branch whose spec is in `drafts/` to a `wait_human` gate naming the spec and its open items. Approving the gate is the override | A graph has no `--force`; a gate is its user-overridable form |
| R6 | **"Merged" is read from `origin/main`, not from GitHub.** A draft is stale when a commit subject on the fetched `origin/main` starts with its id. The PR number is taken from the subject when it carries one | It needs no `gh` call, so any role can run it. A spec whose PR was merged under another title is missed |

### A consequence worth knowing

A spec shipped over several PRs is refused on every PR but the last. PROMGT-694 went out as #238
and #239. With this spec in place the first of those needs the override, or the spec is split so
each PR closes one. `50-spec-to-pr` is unaffected: it commits per phase and opens one PR at the
end.

## Requirements

### Acceptance criteria

- [x] A request to the commit agent to create a PR, on a branch whose spec is in `drafts/`, is
      refused: no PR is created, and the refusal names the spec's path, its open-item count, the
      first open items and the close-out remedy
- [x] The refusal writes one lifecycle row naming branch, spec and open count
- [x] With the user's override for that branch, the same request creates the PR, a row names the
      override and who granted it, and a second PR request on the branch is refused again
- [x] The commit agent cannot grant the override to itself
- [x] The same request on a branch whose spec is in `completed/` creates the PR with no extra
      step or notice
- [x] **Negative control:** a branch with no spec by Decision 3's rule creates its PR untouched,
      with no row
- [x] The spec is found by the active pointer, else by the `drafts/` file whose name starts with
      the branch's id; with both present the pointer wins
- [x] Items under `### Post-merge` belong to no phase, and close-out accepts them open: a spec
      whose only open items are post-merge closes out and moves to `completed/`
- [x] **Negative control:** an open item under `### Deferred`, or inside a phase, still refuses
      close-out as today
- [x] A spec closed out with post-merge items open shows that in its status line
- [x] **Negative control:** `50-spec-to-pr` and `55-defect-backlog-loop` reach their PR through
      one gate, with no refusal or second prompt from the new check
- [x] `110-pr-merge` on a branch whose spec is in `drafts/` parks at a gate naming the spec and
      its open items before the merge; approved, it merges; on a branch whose spec is closed out
      or absent it reaches the merge with no added gate
- [x] A stale-drafts report lists each `drafts/` spec whose id leads a commit subject on
      `origin/main`, with the PR number when the subject carries one, and each `completed/` spec
      with post-merge items open; it changes nothing
- [x] **Negative control:** a draft whose id is on no `origin/main` commit is not listed
- [x] `skills/story-lifecycle.md` closes the spec out before it creates the implementation PR
- [x] The check is one function, used by the hand road, `110-pr-merge` and the report
- [x] `agents/git-manager.md`, `agents/planner.md`, `skills/docs-management.md`,
      `docs/architecture.md` and `CLAUDE.md` state the rule

Ticked 2026-12-04 on `scripts/test-pr-spec-closeout.sh` (52 passed, floor 52; sections A to J)
and the unit tests named under Phases 2 to 5. What each rests on, where it is not the script
alone:

| Criterion | Rests on |
|-----------|----------|
| Pointer, else id-named draft; the pointer wins | `TestBranchSpecCloseout_PointerWins`, `_PointerEdges`, `_BranchIDs` — the script uses id-named drafts only |
| The refusal row names branch, spec and open count | The script asserts one `pr-spec-refused` row naming the branch; spec and count are in the row `refuseDraftPR` writes (`branch <b>: spec <path> in drafts/, <n> open`) |
| An open item inside a phase still refuses close-out | `scripts/test-close-spec-guard.sh`, 21 passed; the script covers `### Deferred` |
| `50-spec-to-pr` and `55-defect-backlog-loop` pass through one gate | The script runs a three-node fixture of that shape, not the builtins; the builtins' PR-after-close-out order is pinned by `TestSpecShippingGraphsOpenThePROnlyAfterCloseOut` |
| A spec closed out with post-merge items open shows that in its status line | **Not verified by any test.** The status line is written by plan at close-out, a convention stated in `agents/planner.md` and `skills/docs-management.md`; no production code writes it, and the script only simulates it |
| `skills/story-lifecycle.md` closes out before the PR | Read in the tree: its Phase 6 is now "Close-out, then the implementation PR" |

**"The check is one function, used by the hand road, `110-pr-merge` and the report"** was left
open at first: the report (`bus/stale_specs.go`) shared only `SpecOpenItemSets` with the check.
The acceptance worker then changed the code, and it was ticked at 18:34 on a passing `./test.sh`,
a review with no findings and the script at 52 passed:

- `SpecFileCloseout(repoDir, rel)` (`bus/spec_closeout.go`) is now the one classifier: `draft`
  under `drafts/`, else `closed`, with status, open and post-merge items for either kind.
- `BranchSpecCloseout` only locates the spec (pointer, else branch id) and returns that answer, so
  the hand road and `110-pr-merge` use it through `BranchSpecCloseout`; the report's `staleRow`
  calls it directly. `TestSpecFileCloseout_SharedByBranchAnswerAndReport` pins the agreement.
- **Behaviour change:** a closed spec is now read. An unreadable `completed/` spec found for a
  branch is an error and refuses the PR, where it used to pass as closed.

### Key files

| File | Relevance |
|------|-----------|
| `agents/git-manager.md` | The Pull Requests section — the hand road |
| `agents/planner.md` | Close-out and `verify-spec`: the `### Post-merge` heading beside `### Deferred` |
| `tools/muxcode/bus/hook.go` | Where `gh pr create` is classified and the commit guard runs |
| `tools/muxcode/bus/spec_items.go` | `SpecOpenItems`; the `### Deferred` handling to extend |
| `tools/muxcode/bus/config.go` | The active-spec helpers |
| `tools/muxcode/bus/graph_templates.go` | `50`, `55`, `110-pr-merge` |
| `tools/muxcode/bus/conditions.go` | A condition for `110-pr-merge`'s branch |
| `skills/story-lifecycle.md` | Phases 6 and 8 |
| `skills/docs-management.md` | How a spec with post-merge steps is written |
| `scripts/test-close-spec-guard.sh` | MUX-114's script; its controls must still pass |
| `scripts/test-phase-identity.sh` | MUX-143's script: `### Deferred` must behave as before |
| `scripts/test-pr-spec-closeout.sh` | New |

## Implementation

### Phase 1: Evidence

- [x] Read whether the PBP1-5340 PR is open or merged, through the commit agent, and record it
- [x] Record which road created PRs #235, #238 and #239, or that the evidence is gone

#### Phase 1 findings

Recorded 2026-12-04 from the implement worker's report (run `1796412411`); plan did not re-read
the evidence in is-service-providers-gateway.

**Item 2 — the evidence is gone.** The road that created #235, #238 and #239 (by hand,
`story-lifecycle`, or a graph) cannot be established.

| PR | Squash-merge subject on `origin/main`, as last fetched | Date |
|----|--------------------------------------------------------|------|
| #235 | `2fc5467` PBP1-4850 … | 2026-07-22 |
| #238 | `f35a6b1` PROMGT-694 … | 2026-08-07 |
| #239 | `4a0c267` PROMGT-694 … | 2026-08-10 |

Nothing local reaches back that far: the session lifecycle log starts 2026-12-01 (1687 rows),
`commit-history.jsonl` starts 2026-12-01 (15 rows), the project's Claude transcripts are all from
2026-12-01, and `.muxcode/memory` names neither id outside plan's 2026-12-01 summary. Graph runs
from July and August left no record.

**Item 1 — merged, with its spec still in `drafts/`.** Read by the commit agent outside the run
and relayed by edit, 2026-12-04: PBP1-5340 is projectkittyhawk/is-service-providers-gateway PR
#253, branch `PBP1-5340-disable-appstate-elsmere-api`, **merged 2026-12-01T22:16:19Z**. Its spec,
`docs/requirements/drafts/PBP1-5340-disable-appstate-elsmere-api.md`, was in `drafts/` on the PR
head `b7cf807` and is still in `drafts/` on `origin/main` — the defect this spec describes.

Before that read, the worker had this, which was not a reading of the PR's state:
`commit-history.jsonl` shows
`gh pr create --base main --title 'PBP1-5340 Disable AppState tenant in Elsmere API'` at
2026-12-01 17:03:58, exit 0, and no `gh pr merge` since; `origin/main` as last fetched carries no
PBP1-5340 subject. That is not a reading of the PR's state. The reading needs
`muxcode send commit pr-read`, which the run's dispatch forbids its worker to send, so it needs a
commit-agent read outside the run — edit, on the user's go-ahead.

### Phase 2: The post-merge heading

- [x] A `### Post-merge` heading inside `## Implementation` ends the phase, as `### Deferred`
      does; its boxes belong to no phase
- [x] The open-item reading reports post-merge items apart from the rest, so a caller can tell
      "nothing open but post-merge" from "open"
- [x] The close-out guard accepts a spec whose only open items are post-merge, and still refuses
      on any other open item, naming it
- [x] Unit tests: post-merge only; post-merge beside an open phase item; post-merge beside an
      open deferred item; no heading at all
- [x] `scripts/test-close-spec-guard.sh` and `scripts/test-phase-identity.sh` pass unchanged
      — 2026-12-04, run agent, against a build of this tree: 21 passed, 0 failed and 23 passed,
      0 failed (floor 23); both scripts unmodified. `./test.sh` passed both modules at 16:21

Verified 2026-12-04: `SpecOpenItemSets` (`bus/spec_items.go`) returns the two sets and
`SpecOpenItems` the non-post-merge one; `bus/spec_post_merge_test.go` holds the four named cases
plus heading scope, an outside-`## Implementation` control and a fenced control. The post-merge
acceptance criteria stay open for the integration phase.

### Phase 3: One answer to "is this branch's spec closed out?"

- [x] A function that, for a checkout and branch, returns: no spec; closed out; or in `drafts/`,
      with the spec path, its status, its open items and its post-merge items — finding the spec
      by the active pointer, else the `drafts/` file whose name starts with the branch's id
- [x] Unit tests: each of the three answers; a spec found by pointer and one found by filename;
      both present; a branch name with no id

Verified 2026-12-04: `BranchSpecCloseout` (`bus/spec_closeout.go`) answers `none`, `closed` or
`draft`, the pointer winning over the branch id; a stale pointer falls back to the id, and a
pointer outside the checkout or an unreadable draft is an error. `bus/spec_closeout_test.go`
holds the named cases plus a post-merge-only draft, a run-on id (`MUX-252x`) and a shorter id
prefix (`MUX-25`). `./test.sh` passed both modules at 16:33. No integration script in this
phase.

### Phase 4: The roads

- [x] The hand road: a PR creation by the commit agent is judged by Phase 3's function and
      refused when the spec is in `drafts/`, with the message and row the criteria name
- [x] The override, as reading R4 states it: per branch, user-granted, single-use, logged, and
      not grantable by the commit agent
- [x] `110-pr-merge`: a condition before the merge and a `wait_human` gate for a branch whose
      spec is in `drafts/`; `graph validate` still passes for every builtin
- [x] `50-spec-to-pr` and `55-defect-backlog-loop`: their PR nodes run after close-out, so the
      check passes them with no prompt; a test pins it
- [x] `skills/story-lifecycle.md`: close-out (tick, status, move to `completed/`) moves into
      Phase 6 ahead of PR creation; Phase 8 keeps only the post-merge work, ticked under the
      spec's `### Post-merge` heading; its requirements-doc format shows the heading

Verified 2026-12-04 against the tree; `./test.sh` passed both modules at 17:14 and the review
returned no findings at 17:16.

| Item | Where | Pinned by |
|------|-------|-----------|
| Hand road | `CheckPRSpecGuard` (`bus/pr_spec_guard.go`), run from `GuardDecisionFor` for every Bash call: a `gh pr create` statement is judged by `BranchSpecCloseout`; a draft is refused with a `pr-spec-refused` row, and an unreadable lookup refuses too | `TestCheckPRSpecGuard_*` |
| Override | `muxcode pr-override <branch>` → `GrantPROverride`: only the user or edit may grant (`pr-override-granted`, others `pr-override-refused`); the guard spends it on the one PR it allows (`pr-override-spent`) | `TestPROverride_SingleUseAndUserOnly`, `TestCheckPRSpecGuard_OverrideConsumption` |
| `110-pr-merge` | A `spec-closed` condition (`spec_closed_out`) between `ci-green` and `merge-gate`; a draft routes to a new `wait_human` `spec-gate` | `TestPRMerge_SpecGateBeforeTheMerge`, `TestPRMergeRun_DraftSpecParksAtSpecGate`, `TestBuiltinGraphTemplatesValidate` |
| `50` and `55` | PR nodes sit after close-out | `TestSpecShippingGraphsOpenThePROnlyAfterCloseOut` |
| Story lifecycle | Phase 6 is "Close-out, then the implementation PR"; Phase 8 ticks under `### Post-merge`; the doc format shows the heading | read |

**Known limit, from the worker's report:** an agent that can write files could forge the
override file under `pr-overrides/` directly — a cost, not a boundary, as with gate approval
markers. The worker's report reached plan truncated after its third item; items 4 and 5 were
verified from the tree, not from the report.

### Phase 5: The stale-drafts report

- [x] A command that lists, for the current checkout, each `drafts/` spec whose id leads a commit
      subject on the fetched `origin/main` (spec, open count, commit, PR number when present) and
      each `completed/` spec with post-merge items open
- [x] It fetches nothing by itself unless asked, says how old its `origin/main` is, and writes
      nothing
- [x] Unit tests: a merged draft listed; an unmerged draft not listed; a completed spec with
      post-merge items listed; an empty result says so

Verified 2026-12-04 from the tree — the `verify-spec` for this phase carried no worker report.
The command is `muxcode spec stale [--fetch] [--json]` (`cmd/spec.go`) over `StaleSpecReport`
and `FormatStaleReport` (`bus/stale_specs.go`); rows are `merged-draft` or `post-merge-open`.
`bus/stale_specs_test.go` holds the four named cases plus an id-prefix control (`MUX-25` against
`MUX-252`), an unreadable-history error and a writes-nothing check. `./test.sh` passed both
modules and the review returned no findings at 18:10.

**How the age is stated:** `origin/main`'s freshness is known only when the run itself fetched
(`--fetch`). Otherwise the report gives the age of the last fetch of anything (`FETCH_HEAD`),
which does not prove `origin/main` was fetched then.

### Phase 6: Docs

- [x] `agents/git-manager.md`: the rule, the refusal and the override in the Pull Requests
      section
- [x] `agents/planner.md` and `skills/docs-management.md`: `### Post-merge` beside `### Deferred`
      — what goes under it, that close-out accepts it, and the status line of a spec closed with
      post-merge items open
- [x] `docs/architecture.md`, `docs/agent-bus.md` and `CLAUDE.md`: the rule, which roads carry
      it, the new command and the new script — the new script's entry moved to Phase 7, below

Recorded 2026-12-04. One part of the third item is not done and is not ticked away: the new
script, `scripts/test-pr-spec-closeout.sh`, does not exist until Phase 7, so its entry in
[`docs/integration-tests.md`](../../integration-tests.md) cannot be written yet. Left open here it
would hold the loop on Phase 6 for work only Phase 7 can do, so it is now Phase 7's own box. The
rest is in:
[PR spec close-out guard](../../architecture.md#pr-spec-close-out-guard), `muxcode spec stale` and
`muxcode pr-override` in `docs/agent-bus.md`, `spec-gate` named on `110-pr-merge` in both docs, a
`spec_closed_out` row in `docs/hooks.md` (the condition count there is now 20), and one Key
constraints entry in `CLAUDE.md`.

### Phase 7: Integration test

- [x] Create `scripts/test-pr-spec-closeout.sh`: muxcode built from the tree, a scratch repo with
      a bare origin, `gh` shimmed to record calls, a scratch daemon on a private tmux server
- [x] Test: a PR request on a branch whose draft spec has open items is refused — no
      `gh pr create` recorded, the message names spec, count and remedy, one lifecycle row
- [x] Test: with the override granted as the user, one `gh pr create` is recorded and the row
      names the override; a second request is refused; an override attempted as the commit agent
      is refused
- [x] Test: the spec closed out, the same request records one `gh pr create` and no row
- [x] Test: a spec whose only open items are under `### Post-merge` closes out, moves to
      `completed/`, shows the open post-merge count in its status, and its PR request passes
- [x] **Negative control:** the same items under `### Deferred` refuse close-out, and the PR
      request is refused
- [x] **Negative control:** a branch with no spec records one `gh pr create` and no row
- [x] **Negative control:** a `50-spec-to-pr`-shaped run reaches its PR node through one gate
- [x] Test: a real `110-pr-merge` run on a branch whose spec is in `drafts/` parks at the new
      gate before any merge call, and merges once approved; with the spec closed out it reaches
      the merge with no added gate
- [x] Test: the stale-drafts report lists a draft whose id is on `origin/main` and a completed
      spec with a post-merge item open, and omits an unmerged draft
- [x] **Control:** a build from a copy with Phase 4's check removed creates the PR for the open
      draft with no row — the 2026-12-01 PBP1-5340 outcome
- [x] Coverage floor; run it, `scripts/test-close-spec-guard.sh` and
      `scripts/test-phase-identity.sh`, and record the counts here
- [x] The script's entry in `docs/integration-tests.md` (via plan) — moved here from Phase 6

Counts, 2026-12-04, run agent, against this tree:

| Script | Result | Task |
|--------|--------|------|
| `scripts/test-pr-spec-closeout.sh` | 52 passed, 0 failed (floor 52) | `1796426766-edit-9cadb3c6` |
| `scripts/test-close-spec-guard.sh` | 21 passed, 0 failed, unmodified | `1796426512-edit-8b4513ef` |
| `scripts/test-phase-identity.sh` | 23 passed, 0 failed (floor 23), unmodified | `1796426512-edit-8b4513ef` |

The first run counted 54 (task `1796426450-edit-771bd3ea`). A review should-fix took two checks
out: section E's move to `completed/` and its `Complete (2 post-merge open)` status line were the
stand-in plan's own writes, so they are now uncounted preconditions. **Section E verifies only
that the `spec-complete` guard dispatches `close-spec` and that the PR passes once closed out; the
move and the status line are simulated, not verified.**

**Deviation:** the "`50-spec-to-pr`-shaped run" is a three-node fixture graph (ship gate,
`close-spec` guarded by `spec-complete`, a commit PR node), not the builtin, as the item's wording
allows. The builtin's shape is pinned by `TestSpecShippingGraphsOpenThePROnlyAfterCloseOut`.
The catalog entry is at
[`docs/integration-tests.md`](../../integration-tests.md#test-pr-spec-closeout).

## Found during the loop

Fixes made in this change on the user's request, outside the phases above. The user's rule,
2026-12-04, relayed by edit: a defect found during a `55-defect-backlog-loop` run is fixed in
that run, not filed as a new spec — the loop works through existing defects and must not grow
the backlog.

### A failed graph run never alerted edit

Run `1796412411` failed at 17:23 on 2026-12-04, on an exhausted fix cap, with only a lifecycle
row. It sat unnoticed for 30 minutes, until the user asked for status. A completed run sends
edit `graph-complete`; a failed one sent nothing.

Fixed by edit: `notifyRunFailed` (`tools/muxcode/bus/graph_exec.go`) sends edit one
`graph-failed` request on a run failure, naming the run, its template, the node, the reason and
the commands to read and resume it (`muxcode graph status <run>`,
`muxcode graph retry <run> --from <node>`), and wakes edit — the failure counterpart of
`graph-complete`. It is sent with `SendNoCC`.

Tests, as edit reports them: `graph_exec_test.go` covers the no-live-edge path and that a
completed run sends none; `fix_loop_cap_test.go` covers the cap path. Plan read the function and
did not run the tests.

## Out of scope

- Closing out or moving the three specs in `is-service-providers-gateway`. That is each
  session's own work, on the user's request. The stale-drafts report will list them.
- Recording branch time — MUX-251.
- Why the 2026-12-01 `50-spec-to-pr` run failed at `fix` with no live edge. Not investigated
  here.
- Rewriting existing specs to use `### Post-merge`. Each is changed when it is next worked.
- Reading merge state from GitHub (reading R6).

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-252-pr-created-with-spec-still-in-drafts | 1h 22m | 2026-12-04 18:35 |

## Status

**Complete** — closed out 2026-12-04 at 50/50 by `55-defect-backlog-loop` run `1796412411`, which
activated it the same day. All seven phases and every acceptance criterion ticked. The run failed at 17:23 on an exhausted fix cap and was resumed. Phase 1: PBP1-5340's PR #253 merged 2026-12-01 with its spec still in `drafts/`, and the road
that created #235, #238 and #239 cannot be established (evidence gone). Unparked 2026-12-04 on the user's decisions.

Parked at filing the same day by plan, on Decisions 1 and 2. The user answered all five; they are
recorded above with plan's readings R1 to R6, which the user has not confirmed.
