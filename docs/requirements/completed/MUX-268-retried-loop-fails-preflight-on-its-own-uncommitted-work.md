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

### Decisions

Decided by plan on 2026-12-22, when the defect loop selected this spec, under the user's standing
rule that plan settles a design choice with a clear best answer and says what it chose. Each is
the user's to overrule.

[MUX-264](../completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md) merged
first and settled the doc half: plan's writes during a run are recorded as the run's own
(`own-writes.jsonl`, `muxcode graph own-writes <run>`), and `dirtyTreeStops` and `cleanTreeCheck`
subtract them. What is left here is the worker's source and build files, the file nobody can
attribute, and `run-gate` on a retry.

| # | Question | Decision | Why |
|---|----------|----------|-----|
| D1 | How a run proves a change is its own | Extend MUX-264's record to the run's worker nodes by the same evidence: a path is the run's own when a tool call of the run's worker named it and changed it. No before-and-after snapshot of the tree. A path a stranger had already dirtied stays foreign. A file changed as a side effect of a worker's command that does not name it (a lockfile refreshed by a reinstall) is not attributed: it goes to the D3 gate, where a person adopts it | Review rejected the snapshot in MUX-264 on 2026-12-22: it attributes whatever changed in the window, another hand's edit included, and in `57` that file would reach a commit with no per-story gate. Tool-call evidence is already built and reviewed (`bus/plan_write_evidence.go`). The branch and the spec path prove nothing about a build file, and history rows name commands, not files. One record, one command (`graph own-writes`), one rule for every check. Cost: the incident's `pnpm-lock.yaml` needs one adopt approval — a gate, not a failed run or a hand commit. Corrected the same day: plan first chose the snapshot, and edit pointed to MUX-264's review |
| D2 | What happens to adopted changes | Carried uncommitted to the story's next commit node (`ship`, `pr-push`) | MUX-264 D1 and D4: no new commit, no new commit authority, no micro-commits. A commit at the gate would be a hand step under another name |
| D3 | A file whose owner cannot be proved | The run parks at a `never_auto_approve` gate listing each such file, with two choices: adopt into this story, or stop. Stop ends the run with the tree untouched. Nothing is stashed, reset or discarded | A failed run is the cancel-and-retry this defect is about. Adopting a stranger's file into a commit is a person's call, so it is never auto-approved and its approval is audited |
| D4 | `run-gate` on a retry of the same story | No fresh approval when the retry is the user's own verified act and changes nothing of the run's scope: same run, story, branch and arguments. A retry by anyone else, or one that changes scope, re-arms the gate as today, and the gate says why it is asked again | The gate exists so a person stands behind the run's scope. The user's own retry of the same scope is that person standing behind it again; a second approval adds nothing. A retry edit makes on its own is not the user's act, so the gate stays |
| D5 | Which loops | Every template that uses the shared clean-tree checks, by changing `dirtyTreeStops` and `cleanTreeCheck` themselves. The Phase 1 survey shows that is `57` only: `55`'s preflight reports the tree and never refuses it, and `50` has no such preflight. The worker record of D1 applies to every template | The rule lives in two shared constants; changing them once keeps the loops alike without a per-template copy. Plan first wrote "today `55` and `57`"; the survey corrected it |
| D6 | A file changed during the run by something outside it (an `update-docs` relayed by edit, the daemon's `verify-spec`) | Settled by MUX-264 D3: plan's write under `docs/`, `CLAUDE.md` or `README.md` while the run is active is the run's own. Any other outside change parks at the D3 gate | Already built and merged; a second rule for the same files would disagree with it |

### Phase 1 findings

Reported by the implement worker on 2026-12-22 (run `1797878419-55-defect-backlog-loop-45e573e3`).
Recorded here, not ticked: the run's verify node ticks Phase 1.

| Question | Finding |
|----------|---------|
| Reproduction | Not re-run against the old binary in a scratch repo. The evidence of the old failure is the incident's lifecycle rows (run `1797906553-57-epic-story-loop-a7db40ab`, quoted in Context) and the code: `dirtyTreeStops` subtracted only plan's evidenced doc writes (MUX-264), so the worker's `pnpm-workspace.yaml` and `pnpm-lock.yaml` were foreign; `preflight` exited non-zero with no failure edge, so the run failed. The new script's section 4 reproduces that refusal for a fresh launch |
| Where `retry --from <node>` re-enters | `RetryGraphRun` re-arms every satisfied ordinary gate whose commit territory holds the `--from` node (`staleApprovalGates`) and resumes at that gate, so the walk passes everything between. In `57`, `run-gate`'s territory holds `preflight` and every node after it up to the next gate, so a retry from `preflight`, `implement`, `build` or `fix` re-armed `run-gate` and walked `preflight` again: the incident's three approvals. Gates downstream of the retried node re-arm naturally. A tracker consent re-arms only when no re-armed ordinary gate stands before it |
| What `55`'s `preflight` does with a dirty tree on `main` | It reports the branch and `git status --short` and exits zero either way; it never refuses a dirty tree. Nothing before `ship` stops on one: `to-main` runs only off `main` and refuses only when a switch is blocked, and `ship` carries every uncommitted change onto the defect branch. `55` uses neither `dirtyTreeStops` nor `cleanTreeCheck`; only `57` does |
| Against D5 | Its premise "today `55` and `57`" holds for `57` only. `55` gets the worker record and needs no Phase 3 or Phase 4 change, since its preflight already passes its own work. D5 is corrected above |
| Against D4 | Its scope is the branch and the active spec, recorded when `run-gate` is released and at every worker dispatch. A retry cannot change the epic argument |
| Against D3 | Acceptance criterion 4 read "a foreign change is never adopted", which contradicted D3: a person's approval at `tree-gate` adopts the listed files. Reworded on 2026-12-22 at the worker's request to "never adopted without a person's approval at `tree-gate`"; the decision behind it is D3 |
| Against D1 | Resolved: the code follows D1 as corrected. The worker first built plan's earlier wording, a tree snapshot per worker node (`tree-before/<node>.json`); it removed that the same day. MUX-264's evidence (`bus/plan_write_evidence.go`) now records a graph worker's tool calls too: `ToolWriteStart` and `ToolWriteFinish` (renamed from `PlanToolStart` and `PlanToolFinish`) run for every role from the guard and post hooks. `toolWriterFor` resolves plan (every running run, doc scope only) or a spawn worker (its own run, from its spawn entry's `run_id`, while that run is running; any checkout path; records labelled with its node id). A file a worker's command changes without naming it — the reinstall's lockfile — is not attributed and parks at `tree-gate`, as D1 states |

### Acceptance criteria

- [x] A retry of a `57` run that stopped mid-story passes `preflight` with that story's own uncommitted work in the tree, and continues on the same story and branch
- [x] "Its own" is established from a record, by the rule D1 chooses, and the files adopted are named in a lifecycle row
- [x] A tree holding a change the run cannot attribute does not fail the run: it parks at a gate listing each such file, as D3 chooses
- [x] A foreign change is never adopted without a person's approval at `tree-gate` (never auto-approved), and never stashed, reset or discarded; the "nothing is stashed" rule of MUX-258 stands
- [x] A fresh launch on a dirty tree still stops, naming the files (control)
- [x] A retry of the same story asks for `run-gate` again only as D4 chooses, and a gate that is asked again says why
- [x] Adopted changes reach the story's commit, by the road D2 chooses
- [x] The loops D5 names behave the same way

### Technical approach

D1 to D6 are decided above. The approach they give:

1. **Know what the run changed.** Record the paths each worker tool call named and changed, into
   the record MUX-264 built for plan's writes (`own-writes.jsonl`), by the same hook evidence.
   Extend that record; do not build a second one, and take no before-and-after snapshot (D1).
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
- [MUX-265](../backlog/MUX-265-env-scoped-cdk-destroy.md) — not related; named in the report as a candidate and checked

## Implementation

### Phase 1: Reproduce and survey

- [x] In a scratch repo, run `57` to mid-story with the spec and one build file modified, stop it, retry → record that `preflight` fails and the files it lists — recorded from the incident's lifecycle rows and the code path, not re-run on the old binary; the script's sections 2 and 4 reproduce the refusal (Phase 1 findings)
- [x] Record where `retry --from <node>` re-enters for each node of `57` and `55`, and which gates it re-arms
- [x] Record what `55`'s `preflight` does with a dirty tree on `main`, and which later step would stop on it
- [x] Record here anything the reproduction shows against decisions D1 to D6 (decided by plan 2026-12-22, under Requirements), or that it shows nothing against them

### Phase 2: Record what the run changed

- [x] Each worker tool call that names and changes a path stores it in MUX-264's own-writes record
- [x] `muxcode graph status` lists a run's own uncommitted work
- [x] Negative control: a file changed by nothing in the run is not attributed to it

### Phase 3: Preflight on a retry

- [x] On a retry, `preflight` passes when every dirty path is the run's own, and logs the adopted paths
- [x] An unattributed path parks the run at a gate listing the files, with the choices D3 gives
- [x] Choosing "stop" ends the run with the tree untouched
- [x] A fresh launch on a dirty tree still stops
- [x] Adopted changes are carried or committed as D2 chooses

### Phase 4: Gate re-approval on retry

- [x] A retry on the same story and branch treats `run-gate` as D4 chooses
- [x] A retry that changes scope (another story, another branch, a different epic argument) always asks again (control)

### Phase 5: Docs

- [x] `docs/agent-bus.md`, `docs/architecture.md` and the `57` line in `CLAUDE.md` state the amended rule (via plan)

### Phase 6: Integration test

- [x] Create `scripts/test-graph-retry-own-work.sh`: hermetic, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [x] Run a loop to mid-story, leave the story's spec and a build file modified, stop the run, retry → `preflight` passes and the run reaches `implement` on the same story
- [x] The adopted files are named in the run's lifecycle rows
- [x] Negative control: an unrelated modified file → the run parks at the gate, or stops, and never reaches `implement`
- [x] Negative control: after every case `git stash list` is empty and the unrelated file's content is unchanged
- [x] Negative control: a fresh launch on a dirty tree stops
- [x] Run the script through the run agent → every check passes

### Post-merge

- [ ] In a real `57` run stopped mid-story, a retry continues with no hand commit

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work | 33m | 2026-12-22 19:45 |

## Status

Complete (1 post-merge open)
