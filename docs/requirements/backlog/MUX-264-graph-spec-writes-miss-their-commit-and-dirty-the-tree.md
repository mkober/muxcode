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

### Open decisions

- [ ] **D1. A dirty tree the run itself made.** When a clean-tree check finds only files this run's own nodes wrote, should the run (a) commit them under the approval it already holds, (b) park at a gate naming the files, or (c) stash them. The loop's templates say "never stash" today
- [ ] **D2. Doc writes after the last commit.** Should each be carried by a dedicated gated doc commit, be moved ahead of the commit that should carry it, or be forbidden to plan at that stage
- [ ] **D3. Writes from outside the run.** Whether an `update-docs` relayed mid-run, or the daemon's `verify-spec`, counts as the run's own for D1
- [ ] **D4. `57`'s one commit per story.** Whether 57 and 55 should commit the doc at `draft`/`select` and at each `update-spec`, as 50 does per phase, or keep one commit at `ship`

### Acceptance criteria

- [ ] Every file a graph run's plan node writes is in a commit of that run before the run completes, or the run ends at a gate naming it
- [ ] A PR opened by a run contains every doc write the run made before opening it; a doc write made after is pushed to the same PR or reported
- [ ] No run of `50`, `55` or `57` stops at a clean-tree check on files that only its own nodes wrote
- [ ] A retry of a failed `55` or `57` run gets past `preflight` with the failed attempt's own doc writes in the tree, by the road D1 chooses
- [ ] A dirty tree holding a file the run did not write still stops the run, naming the file (control)
- [ ] The run records which files each plan node wrote, so "its own" is a fact and not a guess
- [ ] Every plan-write node in every template is listed in this spec with the commit that carries it, or the reason none does

### Technical approach

Settled only after D1 to D4. The parts that do not depend on them:

1. **Know what the run wrote.** After each plan node, record the paths it changed (a
   `git status --porcelain` before and after, stored on the node). This gives D1 its test.
2. **Survey.** Walk every template; for each plan node that may write, name the commit node that
   follows on every edge, including failure and unknown edges.
3. **A template rule.** `Validate()` refuses a template in which a doc-writing plan node can reach
   the end of the run, or a clean-tree check, with no commit node between.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph_templates.go` | The templates; `dirtyTreeStops`, `cleanTreeCheck`, `storyDraftMessage`, `storySelectMessage` |
| `tools/muxcode/bus/graph.go` | `Validate()` |
| `tools/muxcode/bus/graph_exec.go`, `graph_run.go` | Node execution; retry and gate re-arming (`graph-retry-regated`) |
| `agents/planner.md` | What plan writes at `verify-spec`, close-out and post-merge |

### Related

- [MUX-268](./MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md) — the retry side: preflight over everything the run changed, worker files included, and `run-gate` re-approval. Shares D1 and the per-node record of changed paths
- [MUX-258](../completed/MUX-258-epic-story-loop.md) — the 57 loop; "a dirty tree stops it, nothing is stashed"
- [MUX-252](../completed/MUX-252-pr-created-with-spec-still-in-drafts.md) — close-out before the PR, post-merge items ticked in `completed/`
- [MUX-259](../completed/MUX-259-git-step-with-no-proven-outcome-passes-as-success.md) — git steps with no proven outcome

## Implementation

### Phase 1: Reproduce and survey

- [ ] In a scratch repo, run `57` to past `update-spec`, fail `implement`, retry → `preflight` fails on the doc; record the files it lists
- [ ] Record what the trees held at the four `preflight` failures of run `1797611441-57-epic-story-loop-f21eece6`, as far as the run's node records still show
- [ ] Complete the table above for every template: each plan node that may write, the commit that carries it on every edge, or none
- [ ] Confirm or drop each row marked "a lead"
- [ ] Record the user's answers to D1 to D4 here

### Phase 2: Record what each node wrote

- [ ] After a plan node finishes, the run stores the paths it changed
- [ ] `muxcode graph status` shows a run's uncommitted own writes
- [ ] Negative control: a file changed by nothing in the run is not attributed to it

### Phase 3: Close the gaps

- [ ] The run's own doc writes pass a clean-tree check by the road D1 chooses; a foreign file still stops it
- [ ] Each doc write after a template's last commit is handled as D2 chooses
- [ ] Mid-run `update-docs` and daemon `verify-spec` writes are handled as D3 chooses
- [ ] `55` and `57` commit as D4 chooses
- [ ] `Validate()` refuses a template with a doc-writing plan node and no commit between it and the run's end or a clean-tree check; a control template shows the rule can fail

### Phase 4: Integration test

- [ ] Create `scripts/test-graph-doc-writes-committed.sh`: hermetic, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] A `57` run stopped after `update-spec`, then retried → passes `preflight`; the doc write is committed or the run waits at the gate D1 names
- [ ] A `50` run to its PR → `git status` is clean and the PR's diff holds every doc write
- [ ] A `55` run across two defects → the second `select` starts on a clean tree
- [ ] Negative control: an untracked file the run did not write → the run stops and names it
- [ ] Negative control: with the fix removed, the first check fails at `preflight`
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] A real `57` run in `is-data-services` survives a failed story and a retry with no hand commit

## Status

Backlog
