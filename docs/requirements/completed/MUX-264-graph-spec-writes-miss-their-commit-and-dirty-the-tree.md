# MUX-264: A Graph Run's Spec Writes Miss Their Commit and Leave a Dirty Tree That Stops the Loop

**Tracking:** [mkober/muxcode#325](https://github.com/mkober/muxcode/issues/325)

A graph run's plan nodes write to `docs/requirements/` — ticks, time rows, status, close-out,
`backlog.md` rows, drafted story docs. Those writes are often not in the commit or PR that should
carry them, and they leave the working tree dirty. The next stage that requires a clean tree then
stops the run, and a person has to commit plan's doc write by hand before the loop can go on.

## Context

### Origin

User report, 2026-12-18, typed to edit and relayed to plan: "late spec updates from graph runs are
often not included in the commit or PR and cause a dirty branch for the graph loop."

### What was seen

Session `is-data-services`, run `1797611441-57-epic-story-loop-f21eece6` (`57-epic-story-loop`,
epic PBP1-5337, launched by the user). From the user's screenshot as edit described it (plan did
not see the image) and from `muxcode lifecycle show is-data-services`:

| Time | Event |
|------|-------|
| 16:15:56 | `retry --from implement`; `run-gate` re-armed |
| 16:16:55–16:17:02 | `preflight` → success (clean tree) |
| 16:17:55 | `draft` → success (plan writes or updates the story doc) |
| 16:39:59 | `update-spec` → success (plan ticks the doc, records time) |
| 16:47:24 | `implement` → failure, visit 14; run failed |
| 18:07:40 | `retry --from implement`; `run-gate` re-armed |
| 18:08:28–18:08:36 | `preflight` → **failure**, visit 11: dirty working tree; run failed |

Edit's pane at 18:11: plan had picked PBP1-5376 again on its existing branch, the run was still
stopped on the dirty tree, and edit asked "Do you want me to commit the spec update on the story
branch (no push) and retry the loop?" The user answered yes. A person hand-committed plan's doc
write to free the loop.

The run's record shows `preflight` failed four times in this run (visits 2, 6, 8 and 11). Plan did
not read what each of those trees held; only the last is described above.

A second case, this repo, the same day: an `update-docs` edit relayed to plan during the MUX-017
`50-spec-to-pr` run (decision M5) was written between two phases. It reached a commit only because
the next phase's commit staged everything. Nothing in the run carried it.

### Why it happens

A plan node writes files; only a commit node commits them. The templates place several plan writes
where no commit follows, or where the run can stop before the commit that would carry them. Read
from `bus/graph_templates.go`:

| Template | Plan write | Commit that carries it | Gap |
|----------|------------|------------------------|-----|
| `57-epic-story-loop` | `draft` (story doc), every `update-spec` (ticks, time row), `close-spec` | `ship`, once per story | Everything between `draft` and `ship` is uncommitted. A run that fails in that stretch leaves it so, and a retry re-arms `run-gate` and re-enters at `preflight`, which refuses any dirty tree (`dirtyTreeStops`). The run cannot pass its own writes. **Seen** |
| `57-epic-story-loop` | Any doc write after `ship` (post-merge ticks in `completed/`, a `tracker-done` stage that touches the doc) | None — `pr-push` commits "the PR fixes", `merge` commits nothing | The checkout is on `main` after `merge`; the next story's `create-branch` or `adopt-branch` refuses a dirty tree (`cleanTreeCheck`). Not seen; a lead |
| `55-defect-backlog-loop` | `select` (moves the spec to `drafts/`, edits `backlog.md`), `update-spec`, `close-spec` | `ship`, once per defect | Same stretch as 57, on `main`. Its `preflight` reports the tree and does not stop on it, so a later step meets the dirty tree instead. Not seen today; a lead |
| `55` and `57` | The `## Time Tracking` row and any tick made after `ship` during the PR-fix loop | None | Not in the PR |
| `50-spec-to-pr` | `update-spec` | `commit`, per phase | Carried. No gap |
| `50-spec-to-pr` | `close-spec`, `close-verify` | `push-pr` | Carried. A doc write after `push-pr` (`tracker-pr-opened`, a late `update-docs`) is in no commit and not in the PR |
| Any run | An `update-docs` relayed by edit mid-run, or the daemon's own `verify-spec` after a review | Whatever commit happens next, if any | Timing decides. **Seen** in the MUX-017 run |
| `110-pr-merge` | Post-merge ticks on `main` after `merge` | None | A lead |
| `10-story-to-spec` | `draft` | None in the template | The doc is left uncommitted by design; a loop launched afterwards meets it |

Two things combine: a write with no commit behind it, and a clean-tree check that cannot tell the
run's own writes from a stranger's.

### What is not the cause

- The active spec pointer. `muxcode spec set` and `spec clear` write to the bus directory
  (`ActiveSpecPath`, `bus/config.go`), not the checkout. "Active spec cleared" dirties nothing.

## Requirements

### Decisions

Decided by plan, 2026-12-22, at selection by `55-defect-backlog-loop`, under the user's instruction
of the same day that plan settles a design question with a clear best answer and records the
reason. Nobody asked the user these four; each is theirs to overrule.

| # | Question | Decided | Why |
|---|----------|---------|-----|
| D1 | A clean-tree check finds only files this run wrote | **They pass, uncommitted.** The check subtracts the run's recorded own writes and judges what is left. The next commit the run already holds approval for (`ship`, `commit`, `pr-push`) carries them. One exception: a check that is about to move the checkout to a branch for a *different* spec than the one the writes belong to parks at a gate naming the files. Nothing is stashed | It adds no commit and no commit authority, so the commit policy (gated, attributable, no micro-commits) is untouched. A new commit at the check would need its own gate, and a gate is the hand step this defect is about. Stash stays refused: a stash a failed run leaves behind is work nobody can see |
| D2 | A doc write after the template's last commit | **Three cases.** Before the PR: the write moves ahead of the commit (time row and ticks at close-out, as MUX-252 already has it). During the PR-fix loop: `pr-push` stages the run's own doc writes with the fixes. After the merge: a plan node writes nothing to the checkout; it reports the post-merge items still open, and `muxcode spec stale` lists them | No template gets a new commit node or gate. A write after the merge on `main` has no commit that could carry it without pushing to `main`, which no run does |
| D3 | An `update-docs` relayed mid-run, or the daemon's `verify-spec` | **The run's own**, when plan wrote it under `docs/`, `CLAUDE.md` or `README.md` while the run was active in this checkout. The ship step's report names each such file, so what rode along is stated | The user asked for those writes through edit; a person hand-committing them is the same failure. Plan's write scope is docs only, so the widening cannot carry source into a commit |
| D4 | Commit the doc at `draft`/`select` and each `update-spec` in 55 and 57 | **No — one commit at `ship`.** | `55` works on `main` until `ship` creates the branch, so an earlier commit would be a commit on `main`. The repo's rule is no micro-commits. With D1 the uncommitted stretch no longer stops a run, which was the only reason to commit earlier |

- [x] **D1. A dirty tree the run itself made** — the run's own writes pass the check; a branch change to another spec parks at a gate
- [x] **D2. Doc writes after the last commit** — moved ahead, carried by `pr-push`, or not written after the merge
- [x] **D3. Writes from outside the run** — plan's doc writes made while the run is active count as its own
- [x] **D4. `57`'s one commit per story** — kept, for 55 as well

### Acceptance criteria

- [x] Every file a graph run's plan node writes is in a commit of that run before the run completes, or the run ends at a gate naming it — the `Validate()` rule, and script scenarios C and D end on a clean tree
- [x] A PR opened by a run contains every doc write the run made before opening it; a doc write made after is pushed to the same PR or reported — scenario C; `pr-push` stages own writes; stages after the last commit write nothing and report
- [x] No run of `50`, `55` or `57` stops at a clean-tree check on files that only its own nodes wrote — scenario A
- [x] A retry of a failed `55` or `57` run gets past `preflight` with the failed attempt's own doc writes in the tree, uncommitted, with no hand commit (D1) — scenario A, on `57`. A failed worker's uncommitted **source** still stops it, by design: that is [MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md)
- [x] A dirty tree holding a file the run did not write still stops the run, naming the file (control) — scenario A's stranger file
- [x] The run records which files each plan node wrote, so "its own" is a fact and not a guess — recorded per plan tool call, not per node: the record's `node` field reads `plan <Tool>`
- [x] Every plan-write node in every template is listed in this spec with the commit that carries it, or the reason none does — see [The survey](#the-survey)

### Technical approach

1. **Know what the run wrote.** After each plan node, record the paths it changed (a
   `git status --porcelain` before and after, stored on the node). For D3, plan's doc writes made
   between nodes are added to the run's record as well. This gives D1 its test: a clean-tree check
   passes when every dirty path is in the record, and names the first path that is not.
   **As built, after review (2026-12-22):** the before/after snapshot was dropped — it attributes
   whatever changed in the window, another hand's edit included. A write is recorded from the
   evidence of the plan tool call that named and changed the path (`bus/plan_write_evidence.go`),
   which also covers a plain `mv` between nodes.
2. **Survey.** Walk every template; for each plan node that may write, name the commit node that
   follows on every edge, including failure and unknown edges.
3. **A template rule.** `Validate()` refuses a template in which a doc-writing plan node can reach
   the end of the run with no commit node after it. A clean-tree check between the two is allowed,
   since D1 lets the run's own writes through it.
4. **After the merge.** The plan messages of nodes that follow a template's `merge` say to write
   nothing to the checkout and to report open post-merge items (D2).

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph_templates.go` | The templates; `dirtyTreeStops`, `cleanTreeCheck`, `storyDraftMessage`, `storySelectMessage` |
| `tools/muxcode/bus/graph.go` | `Validate()` |
| `tools/muxcode/bus/graph_exec.go`, `graph_run.go` | Node execution; retry and gate re-arming (`graph-retry-regated`) |
| `agents/planner.md` | What plan writes at `verify-spec`, close-out and post-merge |

### Related

- [MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md) — the retry side: preflight over everything the run changed, worker files included, and `run-gate` re-approval. Shares D1 and the per-node record of changed paths
- [MUX-258](../completed/MUX-258-epic-story-loop.md) — the 57 loop; "a dirty tree stops it, nothing is stashed"
- [MUX-252](../completed/MUX-252-pr-created-with-spec-still-in-drafts.md) — close-out before the PR, post-merge items ticked in `completed/`
- [MUX-259](../completed/MUX-259-git-step-with-no-proven-outcome-passes-as-success.md) — git steps with no proven outcome

## Implementation

### Phase 1: Reproduce and survey

- [x] In a scratch repo, run `57` to past `update-spec`, fail `implement`, retry → `preflight` fails on the doc; record the files it lists — not a manual run: scenarios A and B of `scripts/test-graph-doc-writes-committed.sh`. B, a copy with the own-writes command removed from the messages, fails at `preflight` on the run's own drafted doc
- [x] Record what the trees held at the four `preflight` failures of run `1797611441-57-epic-story-loop-f21eece6`, as far as the run's node records still show — see the table below
- [x] Complete the table above for every template: each plan node that may write, the commit that carries it on every edge, or none — see [The survey](#the-survey)
- [x] Confirm or drop each row marked "a lead" — all confirmed, see the survey
- [x] Record the answers to D1 to D4 here — decided by plan 2026-12-22, see [Decisions](#decisions)

**The incident run's trees** (2026-12-22, as the implementing worker reported them from the commit
agent's replies in the `is-data-services` bus log; plan did not read that log).

| Stop | Story | What the tree held | After this change |
|------|-------|--------------------|-------------------|
| `preflight` visit 2 | PBP1-5375 | The failed `implement`'s source (config, `lib/`, `bin/`, build and test scripts, lockfile) plus the drafted doc | **Still stops**, on the source. Only the doc passes |
| `preflight` visit 6 | PBP1-5376 | `docs/architecture.md` modified and the new draft doc — plan's writes only | Passes |
| `preflight` visit 8 | PBP1-5376 | Source (`lib/database/`, a Lambda, `bin/`, `config/`, `test.sh`) plus `CLAUDE.md`, `docs/architecture.md` and the draft doc | **Still stops**, on the source |
| `preflight` visit 11 | PBP1-5376 | Only the draft doc, modified by `update-spec`'s ticks | Passes |
| `create-branch` | after PBP1-5375 merged | A modified `completed/` spec — a post-merge edit | Not written any more (D2) |

Two of the four `preflight` stops held a failed worker's uncommitted source as well as plan's docs.
That is not a plan write, so it stays foreign and still stops the retry, by design: D1 covers the
run's own doc writes. The source half is
[MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md).

#### The survey

Every template in `bus/graph_templates.go`, read by the implementing worker; `Validate()` now
enforces it.

| Template | Plan node that writes | Commit that carries it |
|----------|-----------------------|------------------------|
| `50` | `update-spec`; `tracker-subtasks` (`writes_docs`) | `commit`, per phase |
| `50` | `close-spec`, `close-verify` | `push-pr` |
| `55` | `select`, `update-spec`, `close-spec` | `ship` |
| `57` | `draft`, `update-spec`, `close-spec` | `ship` |
| `100` | `spec`, `docs` | `commit` |
| `20` | `draft`; `issue` (`writes_docs`) | `commit-spec` |
| `10` | `draft` | None, by design — left for the user (`uncommitted_ok`) |
| `15` | `draft` | The child `50` run's first commit (`start-pr` is `uncommitted_ok`) |
| `55` | `finish` | None — reached only when no defect was activated (`uncommitted_ok`) |
| `50`, `57` | `tracker-pr-opened` | None follows — told to write nothing |
| `55` | `issue-pr-opened` | None follows — told to write nothing |
| `57` | `tracker-done` | None follows — told to write nothing |
| `80`, `90`, `110` | `tracker-review-fixed`, `tracker-ci-fixed`, `tracker-merged` | None follows — told to write nothing |

Leads: the `57` retry at `preflight` — confirmed (visits 6 and 11); doc writes after the merge —
confirmed (the `create-branch` stop); `50`'s tracker stages after `push-pr` — confirmed by reading.

The mechanism as built is described in
[Architecture](../../architecture.md#a-runs-own-doc-writes).

### Phase 2: Record what each node wrote

- [x] After a plan node finishes, the run stores the paths it changed — as built after review: stored as each plan tool call ends (`PlanToolStart`/`PlanToolFinish`), in `<run>/own-writes.jsonl`
- [x] `muxcode graph status` shows a run's uncommitted own writes — and `muxcode graph own-writes <run>` lists them
- [x] Negative control: a file changed by nothing in the run is not attributed to it — `TestOwnWrites_ConcurrentForeignDocIsNotAttributed`, `TestOwnWrites_ForeignEditIsNotAbsorbed`, `TestOwnWrites_ReadOnlyShellDoesNotClaimAConcurrentEdit`, `TestOwnWrites_OptionValueFileIsNotClaimed`

### Phase 3: Close the gaps

- [x] The run's own doc writes pass every clean-tree check (`preflight`, `create-branch`, `adopt-branch`), uncommitted; a foreign file still stops it, named (D1) — `cleanTreeCheck` names `muxcode graph own-writes ${run_id}`
- [x] A check about to move the checkout to another spec's branch with the run's own writes in the tree parks at a gate naming them; nothing is stashed (D1) — `57`'s `story-writes` → `switch-gate`, pinned by `TestEpicStoryLoopRoutesOwnWrites`; not exercised by the integration script
- [x] `pr-push` stages the run's own doc writes with the PR fixes; plan nodes after `merge` are told to write nothing to the checkout and to report open post-merge items (D2) — `postCommitNoWrites`, on every plan stage after a template's last commit
- [x] Plan's doc writes made between nodes while the run is active are in the run's record, and the ship step's report names them (D3) — `ownWritesReport` on `50`'s `push-pr` and on `ship` and `pr-push` of `55` and `57`
- [x] `55` and `57` still make one commit per defect or story, at `ship` — a test pins that no earlier commit node exists (D4) — `TestLoopsCommitOnlyAtShip`
- [x] `Validate()` refuses a template with a doc-writing plan node and no commit node between it and the run's end; a control template shows the rule can fail — `TestValidate_DocWritesMustReachACommit`, and the script's tagged section 0

### Phase 4: Integration test

- [x] Create `scripts/test-graph-doc-writes-committed.sh`: hermetic, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan) — floor 32
- [x] A `57` run stopped after `update-spec`, then retried → passes `preflight` with the doc write still uncommitted, and the story's `ship` commit holds it — scenario A
- [x] A `50` run to its PR → `git status` is clean and the PR's diff holds every doc write — scenario C
- [x] A `55` run across two defects → the second `select` starts on a clean tree — scenario D
- [x] Negative control: an untracked file the run did not write → the run stops and names it — scenario A
- [x] Negative control: with the fix removed, the first check fails at `preflight` — scenario B; E does the same for the write-nothing clause
- [x] Run the script through the run agent → every check passes — 32 passed, 0 failed, floor 32, after the third review fix (run task `1797960676-spawn-7be9f061-bf2a95b9`)

### Post-merge

- [ ] A real `57` run in `is-data-services` survives a failed story and a retry with no hand commit

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree | 1h 10m | 2026-12-22 12:41 |

## Status

Complete (1 post-merge open)
