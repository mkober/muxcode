# MUX-268: A Retried Story or Defect Loop Fails Preflight on Its Own Uncommitted Work

**Tracking:** [mkober/muxcode#330](https://github.com/mkober/muxcode/issues/330)

A `57-epic-story-loop` or `55-defect-backlog-loop` run that stops mid-story leaves that story's
own work uncommitted: its spec, and whatever its worker changed. Every retry re-enters through
`run-gate` and `preflight`, and `preflight` refuses any dirty tree. The run cannot pass its own
work, so a person has to have it committed by hand, retry, and approve `run-gate` again.

## Context

### Origin

User report, 2026-12-21, typed to edit and relayed to plan: "this keeps stopping graph runs."
What plan read itself comes from `muxcode lifecycle show is-sis-gateway` and
`tools/muxcode/bus/graph_templates.go`. Plan did not read that checkout; the file list below is
as edit relayed it.

### What was seen

Session `is-sis-gateway`, run `1797906553-57-epic-story-loop-a7db40ab`, story PBP1-5596 on its
story branch, launched by the user by hand.

| Time | Lifecycle row |
|------|---------------|
| 21:30:47 | `run-gate` approved by user |
| 21:31:03 | `preflight -> failure`; run failed, "node preflight failed with no live edge" |
| 21:31:54 | `retry --from preflight`; `graph-retry-regated`: `run-gate` re-armed, approval purged |
| 21:32:06 | `run-gate` approved by user, the second time |
| 21:32:15 | `preflight -> success` |
| 21:37:04 – 21:49:39 | `implement` closes unknown, the hold is approved, `build` fails, `fix` runs ([MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md)) |
| 21:52:24 | Run cancelled, by edit on the user's request |
| 21:52:28 | `retry --from implement`; `run-gate` re-armed again |
| 21:53:11 | `run-gate` approved by user, the third time |
| 21:53:19 | `preflight -> failure`; run failed |

At the last failure the tree held three changes, all belonging to the story:

| File | Where it came from |
|------|--------------------|
| `docs/requirements/drafts/PBP1-5596-…md` | The story's spec, with the user's recorded answers |
| `pnpm-workspace.yaml` | A build fix the worker made during the run |
| `pnpm-lock.yaml` | Refreshed by the reinstall that followed |

The way past was a detour: ask the commit agent to commit those files to the story branch without
pushing, retry from `preflight`, approve `run-gate` a fourth time.

The same shape exists in this repo's `55-defect-backlog-loop` run
`1797878419-55-defect-backlog-loop-45e573e3`: while it works
[MUX-262](../completed/MUX-262-notification-text-runs-as-a-shell-command.md), the tree on `main`
carries that spec's move into `drafts/` and the related `backlog.md` edits, uncommitted. That run
has not been stopped by it; `55`'s `preflight` reports the tree and does not refuse it.

### Why it happens

- `57`'s `preflight` asks the commit agent for `git status --porcelain --untracked-files=all` and
  ends with `dirtyTreeStops`: any entry fails the node. It has no edge for failure, so the run
  fails.
- The loop commits once per story, at `ship`. Everything the story's nodes write before that —
  the drafted spec, each `update-spec` tick, the worker's code — is uncommitted for the whole
  stretch in which a run is most likely to stop.
- A retry does not start at the node it names. `retry --from implement` was "covered by satisfied
  gate run-gate", so the gate was re-armed and the run walked forward from it, through `preflight`
  (`graph-retry-regated`). `preflight` was written for a launch, where a dirty tree is a
  stranger's; on a retry it meets the run's own work.
- Nothing records which files a run's nodes changed, so `preflight` cannot tell the story's work
  from foreign dirt.
- Each retry purges the `run-gate` approval, whatever the retry changes. Three approvals of the
  same scope in 23 minutes.

### How this differs from MUX-264

[MUX-264](../completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md) starts from plan's
doc writes that reach no commit, and was filed on an earlier run that hit this same `preflight`
failure with a doc write alone. Its decision D1 and one of its acceptance criteria cover the doc
case of this defect.

| | MUX-264 | MUX-268 |
|--|---------|---------|
| Files | Plan's writes under `docs/requirements/` | Everything the story's run changed: the spec, the worker's source and build files |
| Question | Which commit carries each doc write | How a retry gets back in over the run's own uncommitted work |
| Also covers | Doc writes after the last commit, missing from the PR | `run-gate` re-approval on retry; where a retry re-enters |

Whichever is worked first settles the shared part: how a run knows a file is its own. The user may
prefer to merge the two.

## Requirements

### Decisions for the user

| # | Question | Options |
|---|----------|---------|
| D1 | How a run proves a change is its own | A per-node record of changed paths, taken before and after each node · the story branch plus the active spec's path · bus history rows of the run's roles |
| D2 | What happens to adopted changes | Carried uncommitted to the story's next commit node · committed at a gate before the run continues |
| D3 | A file whose owner cannot be proved | A gate listing the files with "adopt into this story" or "stop" · stop the run as today |
| D4 | `run-gate` on a retry of the same story | No fresh approval when the retry changes nothing about the run's scope · always re-approve, with the reason stated in the gate |
| D5 | Which loops | `57` only · `55` and `57` · `50`, `55` and `57` |
| D6 | Whether a file changed during the run by something outside it (an `update-docs` relayed by edit, the daemon's `verify-spec`) counts as the run's own | Yes when it is the active spec · park at the D3 gate |

### Acceptance criteria

- [ ] A retry of a `57` run that stopped mid-story passes `preflight` with that story's own uncommitted work in the tree, and continues on the same story and branch
- [ ] "Its own" is established from a record, by the rule D1 chooses, and the files adopted are named in a lifecycle row
- [ ] A tree holding a change the run cannot attribute does not fail the run: it parks at a gate listing each such file, as D3 chooses
- [ ] A foreign change is never adopted, stashed, reset or discarded; the "nothing is stashed" rule of MUX-258 stands
- [ ] A fresh launch on a dirty tree still stops, naming the files (control)
- [ ] A retry of the same story asks for `run-gate` again only as D4 chooses, and a gate that is asked again says why
- [ ] Adopted changes reach the story's commit, by the road D2 chooses
- [ ] The loops D5 names behave the same way

### Technical approach

Settled after D1 to D6. The parts that do not depend on them:

1. **Know what the run changed.** Record the paths each node changed, on the node, from a
   `git status --porcelain` taken before and after it. This is MUX-264's Phase 2; build it once.
2. **A retry's preflight is not a launch's.** `preflight` learns whether the run has an active
   story and a prior visit. On a retry it compares the tree with the run's record instead of
   requiring it empty.
3. **A third result for preflight.** Clean, own work only, or unattributed files present. The last
   routes to a gate, not to a failed run.
4. **The gate re-arm rule.** `graph-retry-regated` re-arms a satisfied gate covering the retry's
   node. Whether a retry on an unchanged story and branch needs that is D4.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph_templates.go` | `57` and `55` `preflight`, `dirtyTreeStops`, `cleanTreeCheck`, the new gate |
| `tools/muxcode/bus/graph_run.go`, `graph_exec.go` | Retry entry point, gate re-arming (`graph-retry-regated`), per-node path record |
| `tools/muxcode/cmd/graph.go` | `graph status` showing a run's own uncommitted work; the adopt-or-stop approval |
| `scripts/test-graph-retry-own-work.sh` | New integration test |
| `docs/agent-bus.md`, `docs/architecture.md`, `CLAUDE.md` | The loops' dirty-tree rule as amended |

### Related

- [MUX-264](../completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md) — plan's doc writes that miss their commit; shares the per-node record
- [MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) — a worker paused on a user decision; one of the ways a run stops mid-story
- [MUX-258](../completed/MUX-258-epic-story-loop.md) — the 57 loop: "a dirty tree stops it, nothing is stashed"
- [MUX-265](./MUX-265-env-scoped-cdk-destroy.md) — not related; named in the report as a candidate and checked

## Implementation

### Phase 1: Reproduce and survey

- [ ] In a scratch repo, run `57` to mid-story with the spec and one build file modified, stop it, retry → record that `preflight` fails and the files it lists
- [ ] Record where `retry --from <node>` re-enters for each node of `57` and `55`, and which gates it re-arms
- [ ] Record what `55`'s `preflight` does with a dirty tree on `main`, and which later step would stop on it
- [ ] Record the user's answers to D1 to D6 here

### Phase 2: Record what the run changed

- [ ] Each node stores the paths it changed; shared with MUX-264 Phase 2, built once
- [ ] `muxcode graph status` lists a run's own uncommitted work
- [ ] Negative control: a file changed by nothing in the run is not attributed to it

### Phase 3: Preflight on a retry

- [ ] On a retry, `preflight` passes when every dirty path is the run's own, and logs the adopted paths
- [ ] An unattributed path parks the run at a gate listing the files, with the choices D3 gives
- [ ] Choosing "stop" ends the run with the tree untouched
- [ ] A fresh launch on a dirty tree still stops
- [ ] Adopted changes are carried or committed as D2 chooses

### Phase 4: Gate re-approval on retry

- [ ] A retry on the same story and branch treats `run-gate` as D4 chooses
- [ ] A retry that changes scope (another story, another branch, a different epic argument) always asks again (control)

### Phase 5: Docs

- [ ] `docs/agent-bus.md`, `docs/architecture.md` and the `57` line in `CLAUDE.md` state the amended rule (via plan)

### Phase 6: Integration test

- [ ] Create `scripts/test-graph-retry-own-work.sh`: hermetic, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] Run a loop to mid-story, leave the story's spec and a build file modified, stop the run, retry → `preflight` passes and the run reaches `implement` on the same story
- [ ] The adopted files are named in the run's lifecycle rows
- [ ] Negative control: an unrelated modified file → the run parks at the gate, or stops, and never reaches `implement`
- [ ] Negative control: after every case `git stash list` is empty and the unrelated file's content is unchanged
- [ ] Negative control: a fresh launch on a dirty tree stops
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] In a real `57` run stopped mid-story, a retry continues with no hand commit

## Status

Backlog
