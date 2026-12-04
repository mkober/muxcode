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

**Not established.** Whether the PBP1-5340 PR is open or merged: plan cannot read PRs, and the
branch is not in `origin/main` as last fetched there. Which road created the two older PRs.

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

- [ ] A request to the commit agent to create a PR, on a branch whose spec is in `drafts/`, is
      refused: no PR is created, and the refusal names the spec's path, its open-item count, the
      first open items and the close-out remedy
- [ ] The refusal writes one lifecycle row naming branch, spec and open count
- [ ] With the user's override for that branch, the same request creates the PR, a row names the
      override and who granted it, and a second PR request on the branch is refused again
- [ ] The commit agent cannot grant the override to itself
- [ ] The same request on a branch whose spec is in `completed/` creates the PR with no extra
      step or notice
- [ ] **Negative control:** a branch with no spec by Decision 3's rule creates its PR untouched,
      with no row
- [ ] The spec is found by the active pointer, else by the `drafts/` file whose name starts with
      the branch's id; with both present the pointer wins
- [ ] Items under `### Post-merge` belong to no phase, and close-out accepts them open: a spec
      whose only open items are post-merge closes out and moves to `completed/`
- [ ] **Negative control:** an open item under `### Deferred`, or inside a phase, still refuses
      close-out as today
- [ ] A spec closed out with post-merge items open shows that in its status line
- [ ] **Negative control:** `50-spec-to-pr` and `55-defect-backlog-loop` reach their PR through
      one gate, with no refusal or second prompt from the new check
- [ ] `110-pr-merge` on a branch whose spec is in `drafts/` parks at a gate naming the spec and
      its open items before the merge; approved, it merges; on a branch whose spec is closed out
      or absent it reaches the merge with no added gate
- [ ] A stale-drafts report lists each `drafts/` spec whose id leads a commit subject on
      `origin/main`, with the PR number when the subject carries one, and each `completed/` spec
      with post-merge items open; it changes nothing
- [ ] **Negative control:** a draft whose id is on no `origin/main` commit is not listed
- [ ] `skills/story-lifecycle.md` closes the spec out before it creates the implementation PR
- [ ] The check is one function, used by the hand road, `110-pr-merge` and the report
- [ ] `agents/git-manager.md`, `agents/planner.md`, `skills/docs-management.md`,
      `docs/architecture.md` and `CLAUDE.md` state the rule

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

- [ ] Read whether the PBP1-5340 PR is open or merged, through the commit agent, and record it
- [ ] Record which road created PRs #235, #238 and #239, or that the evidence is gone

### Phase 2: The post-merge heading

- [ ] A `### Post-merge` heading inside `## Implementation` ends the phase, as `### Deferred`
      does; its boxes belong to no phase
- [ ] The open-item reading reports post-merge items apart from the rest, so a caller can tell
      "nothing open but post-merge" from "open"
- [ ] The close-out guard accepts a spec whose only open items are post-merge, and still refuses
      on any other open item, naming it
- [ ] Unit tests: post-merge only; post-merge beside an open phase item; post-merge beside an
      open deferred item; no heading at all
- [ ] `scripts/test-close-spec-guard.sh` and `scripts/test-phase-identity.sh` pass unchanged

### Phase 3: One answer to "is this branch's spec closed out?"

- [ ] A function that, for a checkout and branch, returns: no spec; closed out; or in `drafts/`,
      with the spec path, its status, its open items and its post-merge items — finding the spec
      by the active pointer, else the `drafts/` file whose name starts with the branch's id
- [ ] Unit tests: each of the three answers; a spec found by pointer and one found by filename;
      both present; a branch name with no id

### Phase 4: The roads

- [ ] The hand road: a PR creation by the commit agent is judged by Phase 3's function and
      refused when the spec is in `drafts/`, with the message and row the criteria name
- [ ] The override, as reading R4 states it: per branch, user-granted, single-use, logged, and
      not grantable by the commit agent
- [ ] `110-pr-merge`: a condition before the merge and a `wait_human` gate for a branch whose
      spec is in `drafts/`; `graph validate` still passes for every builtin
- [ ] `50-spec-to-pr` and `55-defect-backlog-loop`: their PR nodes run after close-out, so the
      check passes them with no prompt; a test pins it
- [ ] `skills/story-lifecycle.md`: close-out (tick, status, move to `completed/`) moves into
      Phase 6 ahead of PR creation; Phase 8 keeps only the post-merge work, ticked under the
      spec's `### Post-merge` heading; its requirements-doc format shows the heading

### Phase 5: The stale-drafts report

- [ ] A command that lists, for the current checkout, each `drafts/` spec whose id leads a commit
      subject on the fetched `origin/main` (spec, open count, commit, PR number when present) and
      each `completed/` spec with post-merge items open
- [ ] It fetches nothing by itself unless asked, says how old its `origin/main` is, and writes
      nothing
- [ ] Unit tests: a merged draft listed; an unmerged draft not listed; a completed spec with
      post-merge items listed; an empty result says so

### Phase 6: Docs

- [ ] `agents/git-manager.md`: the rule, the refusal and the override in the Pull Requests
      section
- [ ] `agents/planner.md` and `skills/docs-management.md`: `### Post-merge` beside `### Deferred`
      — what goes under it, that close-out accepts it, and the status line of a spec closed with
      post-merge items open
- [ ] `docs/architecture.md`, `docs/agent-bus.md` and `CLAUDE.md`: the rule, which roads carry
      it, the new command and the new script

### Phase 7: Integration test

- [ ] Create `scripts/test-pr-spec-closeout.sh`: muxcode built from the tree, a scratch repo with
      a bare origin, `gh` shimmed to record calls, a scratch daemon on a private tmux server
- [ ] Test: a PR request on a branch whose draft spec has open items is refused — no
      `gh pr create` recorded, the message names spec, count and remedy, one lifecycle row
- [ ] Test: with the override granted as the user, one `gh pr create` is recorded and the row
      names the override; a second request is refused; an override attempted as the commit agent
      is refused
- [ ] Test: the spec closed out, the same request records one `gh pr create` and no row
- [ ] Test: a spec whose only open items are under `### Post-merge` closes out, moves to
      `completed/`, shows the open post-merge count in its status, and its PR request passes
- [ ] **Negative control:** the same items under `### Deferred` refuse close-out, and the PR
      request is refused
- [ ] **Negative control:** a branch with no spec records one `gh pr create` and no row
- [ ] **Negative control:** a `50-spec-to-pr`-shaped run reaches its PR node through one gate
- [ ] Test: a real `110-pr-merge` run on a branch whose spec is in `drafts/` parks at the new
      gate before any merge call, and merges once approved; with the spec closed out it reaches
      the merge with no added gate
- [ ] Test: the stale-drafts report lists a draft whose id is on `origin/main` and a completed
      spec with a post-merge item open, and omits an unmerged draft
- [ ] **Control:** a build from a copy with Phase 4's check removed creates the PR for the open
      draft with no row — the 2026-12-01 PBP1-5340 outcome
- [ ] Coverage floor; run it, `scripts/test-close-spec-guard.sh` and
      `scripts/test-phase-identity.sh`, and record the counts here

## Out of scope

- Closing out or moving the three specs in `is-service-providers-gateway`. That is each
  session's own work, on the user's request. The stale-drafts report will list them.
- Recording branch time — MUX-251.
- Why the 2026-12-01 `50-spec-to-pr` run failed at `fix` with no live edge. Not investigated
  here.
- Rewriting existing specs to use `### Post-merge`. Each is changed when it is next worked.
- Reading merge state from GitHub (reading R6).

## Status

**Backlog — unparked 2026-12-04 on the user's decisions.** 0/49, not started.

Parked at filing the same day by plan, on Decisions 1 and 2. The user answered all five; they are
recorded above with plan's readings R1 to R6, which the user has not confirmed.
