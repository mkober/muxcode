# MUX-258: A Graph That Works an Epic's Stories From Story to Merged PR

A builtin graph template, `57-epic-story-loop`, that takes an epic key and works the epic's assigned
stories one after another: draft the requirements doc, implement, build, test, review, ship, merge,
next story. It is `55-defect-backlog-loop` with the defect selection and GitHub-issue stages
replaced by story selection and Jira stages, on one tracker consent for the whole run.

## Context

### Request

User, 2026-12-16, relayed by edit: *"A graph template to work through a list of assigned stories
from story to PR, similar to the defect backlog loop, with minimal gating, to automate the work on
the stories and their subtasks so it is done as fast as possible."*

The example is epic PBP1-5337 (Clinical Placement Platform | MVP), worked in
`app-clinical-placement`.

### What exists

| Piece | Where | Reused for |
|-------|-------|------------|
| `55-defect-backlog-loop` | `bus/graph_templates.go` | The loop's shape: select, implement on `main`, close out, ship, merge, next |
| `trackerStageNode`, `trackerStageEdges`, `trackerConsentNodes` | `bus/graph_templates.go` | Advisory Jira stages and the consent gate |
| `prReviewReadNodes`, `freshnessCheckNodes`, `ciWatchNodeJSON`, `prRiskChecklist` | `bus/graph_templates.go` | The PR side, unchanged |
| The run-level tracker grant ([MUX-256](../completed/MUX-256-graphs-keep-the-tracker-in-step.md)) | `bus/tracker_grant.go` | One consent covering every Jira write |
| Gate auto-approval | `bus/gate_auto_approve.go` | `--auto-approve` |

### Measured against the example epic (2026-12-16)

Read by plan from Jira and from the `app-clinical-placement` checkout, changing nothing. The
proposed query is
`parent = PBP1-5337 AND assignee = currentUser() AND statusCategory != Done ORDER BY Rank ASC`.

| Measured | Result | Consequence |
|----------|--------|-------------|
| Stories returned | **26**, where the request lists eight open ones (PBP1-5367 to 5374) | The consent covers 26 stories and 98 subtasks |
| Repository each description names | 17 stories name `app-clinical-placement` alone. Eight name another repo or several: 5363, 5364, 5365, 5375, 5376, 5377, 5379, 5380. One, the QA task 5378, names it "for fixes and the test plan document" | Without a repo rule the loop would implement another repo's story in this checkout, and reach the stage and prod release stories (5379, 5380) |
| Stories with no subtasks | Six: 5491, 5492, 5493, 5494, 5496, 5497 | "One phase per subtask" gives these no phases |
| The resolve line | 125 keys, about 1,300 bytes. `${output:…}` is cut at 2,000 bytes (`maxInterpolatedOutput`) | Fits today. Past about 190 keys the cut could land inside a key and grant a different, shorter one |
| PBP1-5368's blockers | `jira read` prints `blocks PBP1-5367`. Jira's own `linkedIssues("PBP1-5368", "is blocked by")` returns 5367, and the description says it depends on 5367 | **`jira read` prints link directions inverted.** A selection that trusts it works the epic backwards |
| PBP1-5367, In Progress | Its doc is in `drafts/` on branch `PBP1-5367-web-app-foundation`, with uncommitted work, and is not on `origin/main` | From `main` the loop cannot see that doc, and would draft the story a second time |
| `docs/requirements/backlog/backlog.md` in that repo | Does not exist | 55's close-out edits that file; the story close-out must not need it |

### What the current code would do

Read by plan at `6105747`. Each is a silent failure if the template is wired exactly as 55 is.

| Code | Behaviour | Needed |
|------|-----------|--------|
| `trackerConsentPassed` | A consent gate whose text has neither `story=` nor `issue=` passes as untracked. `\bstory=` does not match `stories=` | A `stories=` line must wait for consent, or every Jira write is skipped |
| `trackerConsentEdges` | Routes a **failed** resolve to the consent gate as untracked | Here a failed resolve (a Jira 401, say) would select nothing, report `NO-STORIES-REMAINING`, and the run would read as complete |
| `parseTrackerTargets` | Reads `story`, `epic`, `subtasks`, `issue` | Learn `stories` |
| `trackerItemsDenial` | Judges by `Items`, so a second granted story **is** allowed; `Story` is used only for child inheritance. It refuses a payload mentioning any ungranted key of the same project, prose included | No identity fix is needed. But a stage message must never interpolate `select`'s report, which names skipped stories and blockers |
| `trackerStageRules` | "Act only on those items", listing everything the resolve step found | With 26 stories listed, a stage must name the one it is about |
| `DefectLoopShipBranch` | Accrues time on `main` for template 55 only | Include this template |
| `actionsWithoutCommandEvidence` | Lists `story-read`; not `story-select` or `story-loop-done`, nor 55's equivalents | Check whether the new actions belong there |

## Decisions (user, 2026-12-16)

Typed by the user to edit and relayed to plan. Each is a requirement.

| # | Subject | Decision |
|---|---------|----------|
| 1 | Where it lives | Builtin in muxcode (`bus/graph_templates.go`), with tests and a release |
| 2 | Story source | The epic key is the run's intent: `muxcode graph run 57-epic-story-loop [--auto-approve] PBP1-5337`. The stories are the epic's children assigned to the current user and not Done, in board rank order. An In Progress story resumes first |
| 3 | PR green with no comments | Merge automatically, as 55 does. The story moves to Done and the next starts from fresh `main` |
| 4 | Subtasks | One spec phase per existing subtask, in subtask order, plus a final integration-test phase. The mapping is recorded under `## Tracker` as `Phase <n>: <subtask key>`. Each subtask moves In Progress, then Done as its phase completes |

### Follow-up decisions (user, 2026-12-16)

Plan put five readings (A to E) to the user through edit the same day. A, B, D and E were accepted;
C, which would have skipped a story already on its own branch, was overridden.

| # | Was | Subject | Decision |
|---|-----|---------|----------|
| 5 | A | Other repos' stories | Eligible: a story whose description names the session's repo alone, or names no repo. One naming another repo, or several, is skipped and reported. On the example that leaves 18 of the 26, the QA task 5378 included |
| 6 | B | A story with no subtasks | Draft its phases from the acceptance criteria and create no subtasks: a key created mid-run is outside the grant. The story and epic are still updated |
| 7 | C, overridden | A story that already has a branch | **Adopt the branch**, local or on origin. The loop switches to it, works the story there with its existing doc, ships from it (rebase onto `origin/main`, push, the existing PR or a new one), merges, and returns to `main`. If `main` has uncommitted work the loop **stops and does not stash**. **Amended by the user, 2026-12-16:** a branch origin already has is brought up to date by merging `origin/main` and pushed without force, never rebased; only a branch origin lacks is rebased |
| 8 | D | Subtask timing | One implementation pass per story. Subtasks move in a group after `update-spec`, each through In Progress to Done once its phase is verified; only the first open phase's subtask shows In Progress during the work |
| 9 | E | Loop cap | Fixed at 30; `NO-STORIES-REMAINING` is the real end |
| 10 | New | Approvals | **Every story runs unattended** (user, later on 2026-12-16, relayed by edit). One `run-gate` after `tracker-consent` releases all of the run's git work; there is no per-story gate. A story with no branch gets one off `main` before its doc is drafted. See [the amendment record](#amendment-record-unattended-stories) |

What Decision 7 means in practice, as plan reads it:

- **Uncommitted work on the story's own branch also stops the loop at launch.** The run starts by
  switching to `main`, and git can carry uncommitted files across a switch, which would put the
  story's work on `main`. So `to-main` checks first and changes nothing. PBP1-5367 is in this state
  today: its work must be committed on its branch before the loop is launched.
- **Two branches for one story** are not guessed between: the story is skipped, naming both.

## Requirements

### Acceptance criteria

Launch and consent:

- [x] `muxcode graph run 57-epic-story-loop <EPIC-KEY>` starts a run, and `--auto-approve` is
      accepted. An intent that is not a Jira key fails the run before any story is selected
- [x] One consent names the epic, every story and every subtask resolved, and covers every tracker
      write of the run. A resolve line carrying only `stories=` still waits for that consent
- [x] A failed, untracked or truncated resolve fails the run with its reason. It never ends as
      "no stories remaining"
- [x] A tracker write for the second and later stories is accepted under the same grant; a key
      outside the grant is refused at the send

Selection:

- [x] Stories are taken in rank order, an In Progress one first. A story is skipped when it is Done
      in Jira, has a doc in `completed/`, has an open blocker, belongs to another repo (Decision 5)
      or has more than one branch
- [x] `NO-STORIES-REMAINING` names each skipped story and why
- [x] A story with one existing branch, local or on origin, is worked on that branch with the doc
      found there; a doc is drafted only when the branch has none (Decision 7)
- [x] The loop switches branches only from a clean tree. Uncommitted work stops the run, naming the
      files, with nothing stashed, carried or changed
- [x] Blockers are read in Jira's true direction: `muxcode atlassian jira read` prints "is blocked
      by" for a story's blockers, and "blocks" for what it blocks
- [x] The drafted doc follows Decision 4, and an existing doc is updated rather than overwritten

Work and ship:

- [x] Each story is implemented, built, tested and reviewed, then closed out before its PR opens.
      Close-out works in a repo with no `backlog.md`
- [x] A new story's branch is its doc's filename; an adopted story ships from the branch it is on.
      The commit subject and PR title start with the Jira key
- [x] An adopted branch origin has is brought up to date by merging `origin/main` and pushed without
      force, so origin's commits are never rewritten (Decision 7 as amended). Its open PR is reused,
      never duplicated (the PR reuse is pinned as message text; the script opens no real PR)
- [x] Adopting a local branch that origin's copy is ahead of, or has diverged from, never loses
      origin's commits: it is fast-forwarded, or the run stops naming both
- [x] The review and `update-spec` of an adopted story cover its earlier commits as well as the
      uncommitted work
- [x] A green PR with no unresolved comment is merged and the next story starts from updated
      `main`, with every per-story loop budget reset
- [x] A refused merge, a missing required approval included, parks at `merge-stuck-gate` and does
      not fail the run

Tracker:

- [x] The story moves In Progress, In Review, Done; its subtasks follow their phases; the epic gets
      comments and is never closed
- [x] Each stage names the one story it is about, taken from the active doc and not from a model's
      reading of the list
- [x] A failed Jira write never stops the loop

Safety:

- [x] Under `--auto-approve` only `sync-conflict`, `pr-sync-conflict`, `ship-stuck-gate` and
      `merge-stuck-gate` wait for a person
- [x] Every commit and tracker node sits behind a gate, and the tracker consent releases no commit
- [x] Time spent on `main` is measured against the active story's ship branch; on an adopted branch
      it accrues to that branch
- [x] `55-defect-backlog-loop` and the other builtins behave as before

**What the ticks rest on** (plan, 2026-12-16): a green `./test.sh` (2 modules, 0 failed), the
integration script at 51 of 51, and a review with no must-fix or should-fix. Some criteria depend on
an agent following its message, and are proved only as far as the message text being pinned by
`storyLoopRules`:

- the selection order and skip rules
- the drafted doc's format, and updating rather than overwriting
- the refusal to adopt a diverged branch
- the review's scope on an adopted branch
- the commit subject and PR title
- the Jira status moves: the script's stand-in records a comment per stage, makes no transition, and
  its fixture stories have no subtasks

Decision 10 changed the template after these ticks; its own evidence is in the
[amendment record](#amendment-record-unattended-stories).

No run against a real epic has happened. The other builtins' integration scripts were not re-run.

### Technical approach

| Stage | Nodes | Notes |
|-------|-------|-------|
| Resolve | `tracker-resolve` (plan, `story-read`) → `tracker-consent` | Replies `TRACKED epic=<key> stories=<keys,> subtasks=<keys,>`. Only success reaches the consent; failure and unknown fail the run |
| Run approval | `run-gate` | One approval for all of the run's git work (Decision 10) |
| Preflight | `preflight` → `on-main` → `to-main` | As 55 without its `main-gate`, except that `to-main` stops on any uncommitted or untracked file before it switches |
| Select | `select` (plan, `story-select`) → `selected` | Chooses only; writes nothing. Replies `STORY-SELECTED <key> <title>`, adding `STORY-HAS-BRANCH <branch>` when one exists, or `NO-STORIES-REMAINING` |
| Adopt | `branch-lookup` → `has-branch` → `adopt-branch` (commit, `checkout`) | Only with `STORY-HAS-BRANCH`; otherwise `create-branch`. Checks the tree is clean, then switches. A failure stops the run |
| Create | `has-branch` → `create-branch` (commit, `checkout`) | A story with no branch gets `<key>-<slug>` off updated `main`, from a clean tree. A failure stops the run |
| Draft | `draft` (plan, `update-docs`) | On the branch now checked out: reuse, or write, the doc and set it active |
| Start | `tracker-started` → `refresh` | Story In Progress with a comment, epic comment, first open phase's subtask In Progress |
| Work | `implement` → `build` → `test` → `review` ⇄ `fix` → `update-spec` → `tracker-phases-done` → `phases-left` | `fix` capped at 10; `phases-left` by `max_iterations_from_active_spec` |
| Close out | `close-spec` ⇄ `criteria` | `spec-complete` guard; `criteria` capped at 2; does not touch the Defects table |
| Ship | `ship` → `tracker-pr-opened` | From the story's branch; refuses on `main`. Title `<KEY> <story summary>`, no `Closes #n`. Failure parks at `ship-stuck-gate` |
| PR | `ci-watch` through `pr-reply` | As 55 |
| Merge | `merge` → `tracker-done` → `select` | Failure parks at `merge-stuck-gate`, which retries `merge`, capped |
| Finish | `finish` (plan, `story-loop-done`) | `NO-STORIES-REMAINING` completes the run; anything else fails it |

**Choosing and drafting are separate nodes.** 55's `select` does both. Here an adopted story's doc
may exist only on its branch, so it cannot be read until after the switch, and a doc drafted on
`main` first would itself be the uncommitted work that stops the switch.

**The git work needs a gate of its own.** Every commit-agent action but `pr-read` must sit behind a
`wait_human` gate (`nodeRequiresGate`), and a tracker consent releases no commit. `run-gate` stands
above all of them; it is an ordinary gate, so `--auto-approve` releases it. As first built, the loop
had `main-gate`, `branch-gate`, `ship-gate` and the freshness `sync-gate`s instead.

**The loop edge.** An advisory stage routes onward on three outcomes, so `tracker-done → select` is
three edges. Each needs the cap, 55's `resets_iterations` list plus `merge-stuck-gate->merge`, and
`clears_outputs`. `trackerStageEdges` writes uncapped edges and cannot be used for it.

**Naming the active story.** Add a placeholder, `${active_story}`, read from the active doc's
filename the way `${tracking_issue}` is read from its Tracking line. Stage messages and the failure
notice use `story=${active_story}`. They never interpolate `${output:select}`.

**Evidence of a verification.** 55's workers run `scripts/test-<feature>.sh` through the run agent.
Other repos may have no such script, so the worker runs what the doc's integration phase names.

### Key files

| File | Change |
|------|--------|
| `tools/muxcode/bus/graph_templates.go` | The template and its failure notice |
| `tools/muxcode/bus/tracker_grant.go` | `stories=` in the parser and in `trackerConsentPassed`; the truncation refusal |
| `tools/muxcode/bus/graph_exec.go` | `${active_story}`; the new actions' evidence class |
| `tools/muxcode/bus/atlassian.go` | Link direction in `jira read` |
| `tools/muxcode/bus/branch_time_target.go`, `cmd/branchtime.go`, `daemon/daemon.go` | Branch time for either loop |
| `bus/pr_spec_guard.go`, `bus/gate_auto_approve.go`, `bus/sync_main.go`, `bus/graph.go` (under `tools/muxcode/`) | Comments that name 55 where the rule is "a loop that works on `main`" |
| `agents/planner.md` | `story-select` and `story-loop-done` in the action table and the verdict-sentinel list |
| `scripts/test-epic-story-loop.sh` | Integration test |

### Related

- [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md) covers the other builtins'
  tracker writes end to end. A stub plan built here may serve it; it is not a dependency.

## Implementation

### Phase 1: Tracker grant and story identity

- [x] `parseTrackerTargets` reads `stories=`, and `trackerConsentPassed` treats it as tracked
- [x] A resolve report cut by `maxInterpolatedOutput` is refused at the consent, never granted in part
- [x] `${active_story}` resolves from the active doc, and to `none` when there is none
- [x] `jira read` prints link directions as Jira holds them, and `jira link` is corrected to the same
      convention, confirmed against a link Jira stored (see the record below)
- [x] Unit tests: `stories=` parsing, with a key in prose as the negative control; a second story
      granted and an outside key refused; `stories=` alone waits for consent; a truncated line
      refused; both link directions

#### Phase 1 record

Verified 2026-12-16 by plan against the diff, the new tests, a green `./test.sh` (2 modules, 0
failed) and a review with no findings.

| Change | Evidence |
|--------|----------|
| `jira read` labels | **Observed.** With the new binary, PBP1-5368 reads "is blocked by PBP1-5367", as Jira's `linkedIssues` says. Atlassian's [linking model](https://developer.atlassian.com/cloud/jira/platform/issue-linking-model/) labels an `inwardIssue` with `type.inward` |
| `jira link` argument order: `link Blocks A B` now posts `inwardIssue=A` | **Observed from a stored link.** On 2026-11-09 the old order was asked for "PBP1-5312 blocks PBP1-5308" and posted `inwardIssue=5308`. Jira holds the reverse: 5308 blocks 5312. So the inward issue is the blocker, and the new order is right. [atlassian-mcp-server #112](https://github.com/atlassian/atlassian-mcp-server/issues/112) reports the same |

Atlassian's OpenAPI spec does not state the direction for creation. It calls the outward issue the
"from" issue, which read alone suggests the old order; the stored link contradicts that. This rests
on one link and assumes nobody edited it in Jira since.

Every directional link made from 2026-04-14 (`718adb2`) until this fix with
`muxcode atlassian jira link` was therefore stored backwards. Nothing here corrects those, and the
CLI cannot delete a link.

### Phase 2: Branch time

- [x] Time on `main` accrues to the active doc's ship branch for either loop template, and
      `branch-time show` names the template that is running
- [x] Unit tests: the story loop accrues; a finished run and an unrelated template do not; 55 is
      unchanged

### Phase 3: The template

- [x] Add `57-epic-story-loop` with the nodes and edges above, `auto_approvable`, and its notice
- [x] The `select` message carries the order, every skip rule and the branch lookup, after a fetch
      so that a branch only on origin is found
- [x] The adopt road: `has-branch`, `branch-gate`, `adopt-branch`. Its message and `to-main`'s check
      for uncommitted and untracked files first, and forbid stashing
- [x] The `draft` message carries the doc format and Decisions 4 and 6, starts every new doc's
      filename with the Jira key, on an adopted branch too (changed in review, see the record), and keeps the recorded work and `## Tracker` mapping of an existing
      doc, including a phase mapped to several subtasks
- [x] `ship` handles both roads: create the branch from `main`, or ship the adopted one and reuse
      its PR
- [x] The `close-spec` message works with or without a `backlog.md`
- [x] `merge-stuck-gate` is `never_auto_approve`, with a capped retry to `merge`
- [x] Classify `story-select` and `story-loop-done` in `actionsWithoutCommandEvidence`, or record
      why not
- [x] `agents/planner.md` describes both actions
- [x] Widen the comments that name 55 alone
- [x] Unit tests: the template validates; every commit and tracker node is gated; exactly the four
      hand-resolve gates never auto-approve; a failed resolve has no road to `select`; a failed
      `adopt-branch` has no road to `draft`; every
      `tracker-done → select` edge is capped and resets the inner loops; no tracker message
      interpolates `select`'s report

#### Phase 3 record

Verified 2026-12-16 by plan against the diff, the new tests, a green `./test.sh` (2 modules, 0
failed) and a second review with no findings. The messages' rules are pinned as text; no run of the
loop has happened yet.

| Subject | What was built |
|---------|----------------|
| Doc name on an adopted branch | **Changed from this spec.** It said to name the doc after the branch. `${active_story}` reads the key from the start of the filename, so a branch such as `feature-PBP1-5367-auth` would have given `story=none` and silenced every tracker stage. The filename now always starts with the key; the branch keeps its own name |
| Dirty tree | `preflight` fails on any uncommitted or untracked file, on `main` or not, before `select`. `to-main` and `adopt-branch` check again |
| Intent | New graph field `requires_jira_intent`: an intent that is not exactly one Jira key is refused at launch, so no run is created |
| `story-select`, `story-loop-done` | Both are in `actionsWithoutCommandEvidence` |

**Gap found by plan, fixed in Phase 5:** `adopt-branch` switched to a local branch without comparing
it to origin's copy. The loop has just fetched, so `ship`'s `--force-with-lease` would pass even when
origin held commits the local branch lacked, and the push would drop them. Its message now carries
`adoptedBranchSync`.

### Phase 4: Docs

- [x] `docs/agent-bus.md`: the template list, the shape table, the tracker stage table,
      `${active_story}`, and the "only 55 is `auto_approvable`" statements
- [x] `docs/architecture.md`: the template table, auto-approval, and branch time, which named
      `DefectLoopShipBranch` (now `LoopShipBranch`, covering 55 and 57)
- [x] `CLAUDE.md`: one line under "Graphs and specs" (edit's)

### Phase 5: Integration test

- [x] `adopt-branch` compares a local branch with origin's copy: behind is fast-forwarded, diverged
      changes nothing and exits non-zero. Pin it in the message test, and cover it in the script
      with a commit that exists only on origin (the script covers the fast-forward; the diverged
      case is pinned as message text only)
- [x] Create `scripts/test-epic-story-loop.sh`: hermetic, private tmux server, scratch daemon, stub
      agents and a record of every tracker write, modelled on `scripts/test-graph-tracker-sync.sh`
      and `scripts/test-multi-phase-graph.sh` (as built, plan's stand-in records the writes and
      `muxcode atlassian` is never called, so no stub of it is needed)
- [x] A two-story epic runs select, ship, merge, next story, `NO-STORIES-REMAINING`, and completes
      on one consent
- [x] Adopted branch: one story has a branch holding its doc and a commit. The run switches to it,
      drafts no second doc, ships from it without creating another branch, merges, and starts the
      next story on `main`. Repeat with the branch only on origin
- [x] Dirty tree: with an uncommitted file on `main`, the same run stops before switching; the file,
      the branch and an empty stash list are unchanged
- [x] Every recorded Jira write targets a granted key, and each story's writes name that story
- [x] A refused merge parks at `merge-stuck-gate`; approving it retries the merge
- [x] An `--auto-approve` launch parks at none of the ordinary gates
- [x] Negative controls: a failed resolve fails the run and selects nothing; a write to a key
      outside the grant is refused
- [x] Coverage floor, so a skipped section cannot report green
- [x] Entry in `docs/integration-tests.md`
- [x] Run the script and record its pass and fail counts here: **51 passed, 0 failed** (floor 51,
      exit 0), 2026-12-16 through the run agent, task `1797451800-spawn-143c2f15-84ab35e1`. Earlier
      green runs, before later fixes: 43 of 43 (`1797448163-spawn-143c2f15-c604cd3a`), 46 of 46
      (`1797448749-spawn-143c2f15-149a3473`), 47 of 47 (`1797449429-spawn-143c2f15-c904ca6a`) and
      49 of 49 (`1797450343-spawn-143c2f15-499b537d`)

The stubs prove the routing, the grant and the write targets. They do not prove that a real plan
agent applies the skip rules: those are pinned on the `select` message's text.

#### Phase 5 record

Two earlier runs the same day ended 20 passed, 23 failed. Every scenario whose story had a branch
stalled at `branch-lookup` for its 600 s limit, and the run then failed. The commit stand-in had
answered `STORY-HAS-BRANCH <branch> EXIT=0`, words the request already quotes from `select`'s report,
so the daemon's echo guard took the answer for an echo of the request (`isRequestFragment`,
`bus/graph_exec.go`: a reply made only of six or more consecutive request words). The stand-in now
says what it checked as well.

The review then found three must-fixes, all fixed:

| Finding | Fix |
|---------|-----|
| A commit pushed to origin's story branch after adoption could be overwritten: ship's fresh fetch made it the bare lease's expectation | Merge and a plain push for a branch origin has (`neverRewriteOrigin`), reached after three narrower fixes; see below. Section A pushes such a commit while `ship-gate` waits |
| The script could write to the caller's memory through an inherited `BUS_MEMORY_DIR` or `BUS_GLOBAL_MEMORY_DIR` | Both are moved under the work dir, with a check on the caller's roots |
| `TestEpicStoryLoopMessagesCarryTheRules` compared messages with the constants that build them | It checks literal policy text, with a negative control that strips each rule constant |

**How the first fix reached its final form, all on 2026-12-16.** The loop rebased an adopted branch and
force-pushed it, and each check put in front of that push missed a case:

| Attempt | What it missed |
|---------|----------------|
| An ancestry check (`git merge-base --is-ancestor`) and a lease pinned to origin's sha | It refused after the loop's own rebase, although nobody had pushed |
| A content check (`git cherry`) | It never lists a merge commit, so a change made only in a merge's resolution went unseen |
| `git rev-list --merges` as well (`remoteMergeCheck`) | It ran before ship's own rebase, which could then drop a merge the branch already held |

**As built, a branch origin has is never rewritten** (`neverRewriteOrigin`). `ship`, `pr-push`, `sync`
and `pr-sync` merge `origin/main` into it and push without force, so git itself refuses a push that
would drop anything origin holds. Ship then parks at `ship-stuck-gate`; `pr-push` has no failure edge
and fails the run. Only a branch origin does not have yet is rebased. The three checks and the lease
are gone, and with them the cases that parked although nobody had pushed.

Section B has the loop's own sync merge into an adopted branch, F pushes a late merge, and G ships a
branch that already holds a merge with content of its own while `main` moves. `pr-push` and `pr-sync`
are pinned as message text only.

**Decision 7 amended.** It had said the loop ships an adopted branch by "rebase onto `origin/main`".
Asked whether to merge instead, at the cost of merge commits from `main` on the branch and its PR, the
user answered "accept merging and amend Decision 7" (2026-12-16 15:37, submitted in the graph worker's
pane by accepting Claude Code's suggested prompt, and relayed to plan by that worker), then confirmed
it at 15:38 the same way: "have plan amend Decision 7 and tick it".

**Follow-up on the echo guard, resolved the same day:** a real commit agent answering `branch-lookup`
as tersely as the stand-in did would have stalled the same way. The node's message now requires the
tip sha of each copy as well as the branch name and where it is. The request holds no sha, so a
reply that follows the message cannot be taken for an echo of it. The requirement is pinned in
`storyLoopRules` as message text; the guard itself is unchanged.

#### Amendment record: unattended stories

The user asked on 2026-12-16, after close-out, that the loop run every story unattended (Decision 10).
The phase steps and records above describe the template as first built; this is what changed:

| Subject | Before | Now |
|---------|--------|-----|
| Approvals | `tracker-consent`, then `main-gate`, `branch-gate`, `ship-gate` and the `sync-gate`s as each was reached | `tracker-consent`, then one `run-gate`, both before `preflight`; the loop edge re-enters past them |
| A story with no branch | Worked on `main`; `ship` created the branch | `create-branch` makes it off `main` before `draft` |
| `ship` on `main` | Created the branch | Changes nothing and fails |
| A stale branch | Waited at `sync-gate` | Syncs at once (`storyFreshnessEdges`) |
| What still parks | `sync-conflict`, `pr-sync-conflict`, `ship-stuck-gate`, `merge-stuck-gate`, and the gates above | Those four alone |

Evidence, 2026-12-16: `scripts/test-epic-story-loop.sh` **50 passed, 0 failed** (floor 50, lowered
from 51 with the gate checks it replaced), `./test.sh` green (2 modules, 0 failed), and a review with
no must-fix, whose one should-fix was these docs. With no `ship-gate` to wait at, the script's
`hold_ship` makes the close-out stand-in hold its reply while a scenario changes the repos.

#### PR #315 review fixes

Made 2026-12-16 in graph run `1797460224-80-pr-review-fix-d24a93c1`, after the evidence above. Plan
checked each against the uncommitted diff by reading it; no build, test or script run covering them was
recorded when this was written.

| Subject | Fix |
|---------|-----|
| Unknown outcomes | Each git step routes one to a `never_auto_approve` hold: `sync-conflict`, `pr-sync-conflict`, `ship-stuck-gate`, `merge-stuck-gate`, and new `to-main-unverified`, `adopt-branch-unverified`, `create-branch-unverified` and `pr-push-unverified`. Before, `--auto-approve` released such a step as if it had succeeded. This extends "what still parks" above |
| Story cap (Decision 9) | The 30 now sits on `selected → branch-lookup`, crossed once per started story and never reset. On the three `tracker-done → select` edges it allowed far more than 30 |
| Subtasks outside the grant | Every tracker stage names `subtasks=${active_subtasks}`, read from the doc's `## Tracker` section, so the grant check sees them and refuses a key it does not cover |
| Push target | `ship` and `pr-push` push `origin <branch>:<branch>`; an adopted branch may have no upstream |
| Plan's branch reads | The plan guard and tool profile allow `git branch --show-current`, `--list`, `--all --list` and `-a --list`, which `select` and `tracker-resolve` ask plan to run |
| A truncated epic | `muxcode atlassian jira search` follows every page and errors rather than return part of a list |

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-258-epic-story-loop | 1h 30m | 2026-12-16 15:41 |

## Status

Complete — closed out 2026-12-16. Filed the same day by plan from the user's request and four
decisions, relayed by edit, directly in `drafts/`. All five phases are done and verified. Plan's five readings were settled by
the user the same day (Decisions 5 to 9, Decision 7 since amended). Every criterion is met and no
design decision is open. No GitHub issue: one is filed only on the user's request.
