# MUX-256: Graphs Keep Jira and GitHub Issues in Step With the Work

A graph run that carries a story from branch to merged PR leaves its tracker almost untouched. Of
the builtin templates only four write to a tracker at all, each once and each behind its own gate;
the story's status, its subtasks, its epic and its GitHub issue say nothing about a run in flight.
This spec has every builtin graph that works a story or spec end to end keep the story, its epic,
its subtasks and any linked GitHub issue current — status, description and comments — on one
consent given near launch.

## Context

### Request

User, 2026-12-10, relayed by edit: *"We need to make sure all the graphs update the jira epics,
stories, subtasks, and github issues if exists, on the status of the story, updates to the
description, and adds comments on updates if necessary."*

### Today

Read by plan 2026-12-10 in `tools/muxcode/bus/graph_templates.go` and the authority files.

| Template | Tracker writes today |
|----------|----------------------|
| `10-story-to-spec` | `jira-update` (`jira-write`) and `issue-update` (`issue-write`), both below `update-gate`: reference the new requirements doc |
| `15-story-to-pr` | `sync-story` (`jira-write`) below `sync-gate`: the story description brought in line with the doc |
| `20-defect-to-spec` | `issue` (`issue-write`) below `gate`: find or create the defect's GitHub issue |
| `110-pr-merge` | `tracker` (`jira-write`) below `merge-gate`: transition the story to Done and comment the merged PR URL |
| `50-spec-to-pr`, `55-defect-backlog-loop`, `80-pr-review-fix`, `90-ci-fix` | None |

| Rule | Code | What it does |
|------|------|--------------|
| A tracker-write node must sit downstream of a `wait_human` gate | `nodeRequiresGate`, `gatedTrackerWriteActions` (`bus/graph.go`) | Refused at `graph validate` otherwise |
| A graph tracker-write dispatch is judged at the send | `CheckTrackerWriteForMessage` (`bus/tracker_authority.go`) → `checkGraphGatedDispatch` (`bus/commit_authority.go`) | The message must be the work its frozen node defines (`dispatchMatchesNode`: role, action, interpolated payload), and a gate whose territory contains the node must carry an attributable, authorized, audited approval. Fails closed |
| Plan executes a graph tracker write without re-confirming | `agents/planner.md`, consent path 3 | Rests on "a person approved the gate releasing exactly that node, with exactly that payload" |
| Tracker writes are plan-only | `CheckAtlassianAuthority` (`bus/atlassian_authority.go`) | Unchanged by this spec |

### What the request changes

One approval per tracker write does not scale to a run that writes at every stage. The user's
Decision 1 replaces it with one consent per run, and that is a change to an authority rule, not
only new template nodes.

### Family

| Spec | Relation |
|------|----------|
| [MUX-181](../completed/MUX-181-graph-atlassian-write-judged-on-configuration-not-gate.md) | Introduced the send-time backstop for graph tracker writes that Phase 1 extends |
| [MUX-246](../backlog/MUX-246-daemon-auto-approves-gates-on-self-approval-runs.md) | Its 2026-11-27 decisions excluded gates above tracker writes from auto-approval. Decision 1 here says an `--auto-approve` launch counts as the tracker consent, which supersedes that exclusion for this grant |
| Gate auto-approval (`muxcode graph run --auto-approve`, 2026-12-10, no spec) | The launch consent Decision 1 accepts in place of the gate |

## Decisions (user, 2026-12-10)

Typed by the user to edit and relayed to plan. Each is a requirement.

| # | Subject | Decision |
|---|---------|----------|
| 1 | Consent | **Once per run.** One `wait_human` gate near launch names the story, its epic, its subtasks and any linked GitHub issue, and approves every tracker update the run makes — status transitions, description updates, comments. A run launched with `--auto-approve` counts as that approval |
| 2 | Story status | Run starts work → **In Progress**; PR opened → **In Review**; PR merged → **Done**. Transitions are matched by name. A workflow with no matching transition gets a comment on the story instead, and the run continues — a missing transition never fails a run |
| 3 | Subtasks | One per spec phase. When the requirements doc is drafted, create one Jira subtask per implementation phase, or link an existing subtask by title. A phase's subtask moves to In Progress when the phase starts and to Done when the phase commits |
| 4 | Epic | Comment on the story's parent epic when the story starts, opens its PR and merges. Move the epic to In Progress when its first story starts. **Never close the epic** |
| 5 | Description and comments | When the requirements doc is drafted or materially changes, update the story description to match. Comment on the story at each stage (started, PR opened with its link, merged) and when a run fails or parks at a gate needing a person |
| 6 | GitHub issues | If the spec has a `**Tracking:**` issue, or the story links one, mirror the same: comment at each stage, the PR body carries `Closes #n`, close on merge |

Also given with the request:

- Scope is every builtin graph that works a story or spec end to end: at least `10-story-to-spec`,
  `15-story-to-pr`, `50-spec-to-pr`, `55-defect-backlog-loop` (defects: the GitHub issue side),
  `80-pr-review-fix`, `90-ci-fix` and `110-pr-merge`.
- Tracker work stays with the plan agent, through the `jira-write` and `issue-write` actions.
- A graph whose branch has no Jira key and no GitHub issue skips all of this silently.

### Follow-up decisions (user, 2026-12-10)

Four questions the six decisions left open, put to the user by edit with plan's reading of each.
The user answered "1 1 1 1" — plan's reading on all four — relayed by edit the same day.

| # | Question | Decision |
|---|----------|----------|
| A | `55-defect-backlog-loop` picks its defects one at a time, so no gate at launch can name the issues it will touch | **One tracker consent at launch** covers the tracking issue of every defect the loop works. On an `--auto-approve` run the daemon releases it like the loop's other gates |
| B | A `graph` node's child run (`15-story-to-pr` → `50-spec-to-pr`) inherits neither gates nor `auto_approve` | The child **inherits the parent's tracker grant for the same story**. It still never inherits `auto_approve` or the parent's other gates |
| C | Decision 5's "run fails or parks at a gate" comment is no node's work — a failed run has no next node | **The daemon may originate that comment** under the run's grant, using only a message frozen into the graph at launch. A run without the grant posts nothing |
| D | A PR merged by hand outside `110-pr-merge` reaches no graph node, so nothing moves the story to Done | **Out of scope** |

## Requirements

### Acceptance criteria

- [x] A run of an in-scope template whose branch has a Jira key or a tracked GitHub issue parks
      once, near launch, at a gate naming the story, its epic, its subtasks and any linked issue;
      approving it authorizes every tracker write the run then makes, with no further tracker gate
- [x] A run launched with `--auto-approve` makes the same writes with no gate, and the grant is
      recorded as given by that launch
- [x] The grant is recorded and audited like a gate approval: who gave it, when, for which run and
      which tracker items; a run with no grant row makes no tracker write
- [x] The send-time backstop stays fail-closed: a tracker-write dispatch from a run without a
      grant, with a grant for another run, naming an item outside the grant, or not matching its
      frozen node is refused before it reaches plan
- [x] The grant authorizes tracker writes only — a commit node still needs its own gate, and a
      test proves a tracker grant does not release one
- [x] A child run started by a `graph` node for the same story makes its tracker writes on the
      parent's grant with no second consent gate; it inherits neither `auto_approve` nor any other
      gate approval, and a child for a different story does not inherit the grant
- [x] A `55-defect-backlog-loop` run parks once, at launch, at a consent gate covering the
      tracking issue of every defect it works; on an `--auto-approve` run the daemon releases it
- [x] The failed-run and person-parked-gate comment is sent by the daemon only from a message
      frozen into the graph at launch, only under the run's grant; a run without the grant posts
      nothing
- [x] Story status follows Decision 2 across the templates; a workflow lacking the named
      transition yields a comment and a continuing run — the stage rule "no matching transition =
      comment the intended status", pinned by `TestBuiltinStoryTemplatesKeepTrackerInStep`; the
      continuing run by `TestFailedTrackerStageDoesNotFailTheRun` and
      `TestBuiltinTrackerStagesAreAdvisory`
- [x] One subtask per spec phase exists after the doc is drafted (created, or linked by title —
      never duplicated on a re-run), and each follows its phase to In Progress and Done — the
      `tracker-subtasks` stage and its no-duplicate rule, pinned by
      `TestBuiltinStoryTemplatesKeepTrackerInStep`
- [x] The epic receives the three comments, moves to In Progress on its first story's start, and
      is never transitioned to a closed status by any template — "Never move an epic to a done or
      closed status", pinned by `TestBuiltinStoryTemplatesKeepTrackerInStep`
- [x] The story description is updated when the doc is drafted or materially changes; the story is
      commented at started, PR opened (with link), merged, and on a failed or person-parked run —
      the stage nodes, each plan's and under the shared rules
      (`TestBuiltinStoryTemplatesKeepTrackerInStep`); the notice by `TestTrackerNoticeOnlyUnderGrant`
- [x] A tracked GitHub issue is commented at each stage, the PR body carries `Closes #n`, and the
      issue is closed on merge — the same stage nodes; `TestTemplatesRouteGitHubIssuesToPlan`

The five criteria above are met by the templates and pinned on their stage text. Their observation
end to end — each template's writes, in order, against a tracker — is deferred to
[MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md).
- [x] A branch with no Jira key and no GitHub issue runs every in-scope template without parking
      at the consent gate (the executor passes it with no grant), with no tracker dispatch and no
      log noise; each tracker-write node finishes `untracked — skipped`
- [x] A failed tracker write is reported verbatim and does not fail the run
- [x] `110-pr-merge`'s existing `tracker` node is reconciled with Decision 2, not doubled
- [x] `CLAUDE.md` ("Atlassian authority", "Graph orchestration"), `docs/architecture.md`,
      `docs/agent-bus.md`, `docs/agents.md` and `agents/planner.md` (consent path 3) describe the
      run-level grant

### Technical approach

**The grant.** A `wait_human` node marked as the run's tracker consent (proposed field
`"tracker_consent": true`). Approving it writes, with the approval's own clock reading, a
`graph-tracker-grant` audit row and a grant record in the run's directory naming the tracker items
the gate listed. Unlike a gate approval it is not single-use: it holds for the run's life, across
loop iterations.

**The grant's reach.** Three cases beyond one run and one story, each from a follow-up decision.
A `55-defect-backlog-loop` grant covers a class, not a list: the tracking issue of whichever defect
the loop has active, so the backstop checks the dispatch's issue against the active defect spec's
`**Tracking:**` line. A child run started by a `graph` node carries a reference to its parent's
grant when its story is the parent's; the backstop follows `parent_run` to the grant and its audit
row, and nothing else of the parent's is inherited. The failed or parked comment is a tracker
message stored in the frozen graph at launch; the executor sends it under the grant and the
backstop matches it against that stored message as it matches a node's.

**Outside a graph.** A PR merged by hand reaches no node, so no template moves its story to Done
(follow-up decision D). `muxcode spec stale` still lists the post-merge items left open.

**The backstop.** `CheckTrackerWriteForMessage` keeps both of its questions. The first is
unchanged: the dispatch must be the work its frozen node defines. The second becomes: does this run
hold an audited, authorized grant covering the item the dispatch names? Anything unreadable or
absent refuses. `checkGraphGatedDispatch` is left as it is for commits.

**Validation.** A tracker-write node must be downstream of a tracker-consent gate, or — as today —
of an ordinary gate. A graph with tracker-write nodes and no consent gate still validates under
today's per-node rule, so project templates do not break. Since the PR review (change 10 below) a
graph that has a consent gate needs one on every path to a tracker write.

**Skipping.** A read-only plan node resolves the tracker items first (story key from the branch,
epic and subtasks from the story, issue from the spec's `**Tracking:**` line or the story's links)
and replies `TRACKED` or `UNTRACKED`. An untracked run is **not** routed around the consent gate by
a condition (design change during Phase 1, 2026-12-10): that road would reach the tracker-write
nodes ungated and fail the validator's gate rule. Every path crosses the `tracker_consent` gate
instead:

| Run | At the consent gate | At a later tracker-write node |
|-----|---------------------|-------------------------------|
| Tracked — the gate's interpolated prompt names a `story=` or an `issue=` | Parks for the person (or is released by `--auto-approve`); approval writes the grant | Dispatched under the grant |
| Untracked — the resolve node replied `UNTRACKED`, so the prompt names neither | The executor passes it with no grant and no park | In a graph that has a consent gate, finishes `untracked — skipped` with no dispatch, because the run holds no grant |

**Naming items.** Tracker node messages name their items as `story=KEY`, `epic=KEY` and
`issue=#N`. They do not interpolate `${intent}`: a spec id there reads as an item. Since review
round 2 these fields, with `subtasks=KEY,KEY`, are the write's **targets**: a tracker write must
name at least one and every one must be in the grant (see "Changes from review" below).

**The failure notice.** A graph carries the failed-run and person-parked-gate comment of follow-up
decision C as a top-level `tracker_notice`, frozen with the graph at launch.

**Stage nodes.** Each stage is one plan `send` whose message names the stage and the work, so plan
does the story, epic and issue writes for that stage in one request and reports each. A tracker
node has no `failure` edge that stops the run: its outcome is recorded and the run moves on.

**Transitions by name.** Plan lists `muxcode atlassian jira transitions <KEY>`, matches the target
status by name, and executes by id. No match: comment the intended status on the story.

### Changes from review (rounds 2–9, 2026-12-10)

Relayed by edit. Each tightens the design above; none changes a user decision. Mechanism is in
[Architecture](../../architecture.md#graph-orchestration-control-plane), "The run-level tracker
grant" and "The tracker notice".

| # | Change | What it closes |
|---|--------|----------------|
| 1 | **A tracker write names granted targets.** The payload must carry explicit target fields (`story=`, `epic=`, `subtasks=`, `issue=`), and every target must be in the grant; a bare Jira key of a granted project that the grant does not cover is refused wherever it appears. A `defect-issues` grant releases `issue-write` only, naming exactly the active defect's tracking issue — `${tracking_issue}`, a new placeholder reading `activeDefectIssue` or `none`. A `defect-issues` stage is skipped as untracked when the active defect names no tracking issue | A write that named nothing passed the item check; a defect stage could name any issue |
| 2 | **Untracked is an explicit decision.** A consent gate that passes unasked writes `tracker-untracked.json`; only that record lets later tracker stages skip. A tracked run whose grant record went missing is dispatched and refused | A lost grant file read as "untracked" and silently skipped every write |
| 3 | **Consent covers only what was shown.** The grant is recorded from the gate's pending marker — the prompt the person saw. If it cannot be read back the approval is discarded and the gate re-shown (`graph-tracker-grant-failed`) | A grant built from a fresh interpolation could name items the approver never saw |
| 4 | **Child inheritance is proven by the parent's own audited record.** A graph node writes `runs/<parent>/children/<child>.json` and a `graph-child-handoff` audit row before the child exists. Inheritance needs that record, its row, and a graph node of that id in the parent's frozen graph. It writes `graph-tracker-grant-inherited` as a checked write. Both events are in `lifecycleAuditEvents` | A child's `parent_run` was its own claim; and a loop pass that started another child unlinked the earlier ones |
| 5 | **Audit rows are checked writes.** `writeAuditRow` logs and reads the row back; grant, inheritance and hand-off fail closed when theirs is missing | A grant could stand on a row that was never written |
| 6 | **Node visits.** `GraphNodeStatus.Visit` counts re-arms — every transition to ready, by loop re-entry or retry. `graph retry` keeps a pending node's visit and increments a node it re-arms straight to ready | Nothing told one pass through a node from the next |
| 7 | **One tracker notice per occurrence** — `(event, node, visit)`. Each is a record `runs/<run>/tracker-notice-<event>-<node>-<visit>.{pending,sent,dropped}` holding run, event, node, visit, a preset message id, the exact payload and a timestamp, corroborated by a `graph-tracker-notice` audit row carrying the payload's sha256, written before the record. The send check accepts a notice only when its id and payload match a record whose audit row agrees. Each tick retries pending records; before any resend `bus.MessageReached` checks plan's queue and the delivery status under plan's inbox lock, then the session log — reached settles as sent without sending, an indeterminate read leaves it pending. A suppressed notice retries for 3600 s, then is dropped (`graph-tracker-notice-failed`). Replaces the `tracker-notices/` queue | A notice per event and node was lost on a second loop pass, lost on a daemon restart, could be re-sent after delivery, and its queue entry could be edited |
| 8 | **Inbox receipts, for every agent.** Every consume writes its receipt under the inbox capacity lock. `queuedIDs` counts a stranded `.consuming-id`. `Receive` and `ReceiveMatchingFunc` write unmatched rows back first (a failed write-back receipts nothing), then receipt, then commit; a message whose `acked` receipt fails stays queued (`receipt-write-failed`). A pane-injected batch (`ReceiveDeliveredIDs`) is never kept for re-injection — a failed `delivered` receipt ensures the message's session-log row instead. `ConsumeByID` still drops the row and logs a failed receipt. `WriteReceipt` returns its error | `MessageReached` needs a consumed message to leave a trace; a swallowed receipt error left none |

### Changes from PR review (2026-12-14)

Read by plan in the working tree at the daemon's `verify-spec`; plan read the code and the named
tests and ran neither. None changes a user decision.

| # | Change | What it closes |
|---|--------|----------------|
| 9 | **An ordinary gate's commit reach crosses a consent gate** (`commitTerritory`, `bus/graph.go`). The commit backstop (`gatedByOrdinaryGate`), the gate-text check and the retry re-arm cut (`staleApprovalGates`) use it, as the validator's git rule already did. A retry re-arms the ordinary gate and leaves a consent gate behind it to be reached again, not opened at once (`consentBehindRearmedGate`) — `TestOrdinaryGateReleasesCommitAcrossConsentGate`, `TestGateTextNamesCommitAcrossConsentGate` | Gate → consent → commit validated, then its commit was refused after approval |
| 10 | **In a graph with a consent gate, a tracker write needs a consent gate on every path to it** (`validateGates`). A graph with no consent gate keeps the plain gate rule — `TestTrackerWriteNeedsConsentOnEveryPath` | A write behind only an ordinary gate validated, then was refused at the send |
| 11 | **A child inherits only for targets its parent's grant names** (`inheritTrackerGrant`). A same-story child that resolved a new subtask or another issue waits at its own consent gate — `TestTrackerGrantInheritedOnlyForSameStory` | A child could write to an item the person was never shown |
| 12 | **`${committed_phase}`** names the phase a phase-progress commit shipped, recorded as the guard passes (`committed-phase.json`, bound to the commit node's visit); an unwritable record withholds the commit. `tracker-phase-done` uses it in place of `${completed_phase}` — `TestCommittedPhaseSurvivesTheCommit`, `TestCommittedPhaseUnwritableWithholdsCommit` | After the commit `${completed_phase}` no longer named the phase, so the stage named none |
| 13 | **The active defect's issue is read only from a spec inside the session repo** (`activeDefectIssue` through `activeSpecFile`) — `TestDefectIssuesGrantCoversActiveTrackingIssue` | A spec pointer outside the repo could pick the issue a `defect-issues` grant writes to |
| 14 | **`15-story-to-pr`'s `prepare` stops on any uncommitted or untracked file** — it runs `git status --porcelain --untracked-files=all` first and switches nothing if it prints anything; `prepare-gate` says so | An untracked file was carried across the branch switch |

### Known limits

- **A tracker notice is at-least-once in one case** (accepted by the user, 2026-12-10; no further
  work). If a notice send is interrupted, plan is woken by pane injection (a non-Claude provider),
  and both the `delivered` receipt and the fallback session-log write fail — a shared storage
  failure — the notice can be delivered twice.

### Nodes each template gains

Node ids as built (2026-12-10); anchors are existing nodes.

| Template | Gains | Where |
|----------|-------|-------|
| `10-story-to-spec` | `tracker-resolve`, `tracker-consent` replacing `update-gate` as the tracker authority; `jira-update` extended to the description update of Decision 5; `issue-update` kept. Subtasks are created by `50-spec-to-pr`'s `tracker-subtasks`, not here | After `draft` |
| `15-story-to-pr` | `tracker-resolve`, `tracker-consent` replacing `sync-gate`; `sync-story` kept; the grant inherited by the `start-pr` child (follow-up decision B) | After `draft` |
| `50-spec-to-pr` | `tracker-resolve`, `tracker-consent` (passed on an inherited grant); `tracker-started` (story and epic to In Progress, comments, issue comment); `tracker-subtasks` (one subtask per phase, the current phase's to In Progress); `tracker-phase-done` after each phase's commit (subtask Done, description sync on a material doc change, next subtask In Progress); `tracker-pr-opened` (In Review, comments with the PR link); the PR node's message carries `Closes #n` | Head, per phase, and after the PR |
| `55-defect-backlog-loop` | `tracker-consent` at launch, before `select`, covering every defect's tracking issue (follow-up decision A); per defect, GitHub issue only: `issue-started` after `select`, `issue-pr-opened` after the PR, `Closes #n` in the PR body closing the issue on merge (no `issue-merged` stage) | Per defect |
| `80-pr-review-fix` | `tracker-resolve`, `tracker-consent`; `tracker-review-fixed` comment after `push-fixes` | Head and tail |
| `90-ci-fix` | `tracker-resolve`, `tracker-consent`; `tracker-ci-fixed` comment after `push-fixes` | Head and tail |
| `110-pr-merge` | `tracker-resolve`, `tracker-consent`; the existing `tracker` node becomes `tracker-merged` under the grant — story to Done, epic comment, issue closed. `merge-gate` keeps authorizing the merge alone | Head; `tracker` replaced |

`20-defect-to-spec` is not in the requested scope and keeps its gated `issue` node.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph.go` | `nodeRequiresGate`, `gatedTrackerWriteActions`, `Validate`; the consent-gate field |
| `tools/muxcode/bus/tracker_grant.go` | The grant record, its audit row, inheritance, the untracked skip and the tracker notice |
| `tools/muxcode/bus/tracker_authority.go` | `CheckTrackerWriteForMessage` — the grant check |
| `tools/muxcode/bus/commit_authority.go` | `checkGraphGatedDispatch`, `dispatchMatchesNode` — unchanged for commits |
| `tools/muxcode/bus/graph_exec.go` | Gate approval, the grant record, the failed/parked comment dispatch |
| `tools/muxcode/bus/gate_auto_approve.go` | Unchanged: the daemon's `auto-approve` approval of the consent gate is what records the grant, and `autoApproveDenial` is re-read by `trackerGrantDenial` |
| `tools/muxcode/bus/graph_child.go` | Grant inheritance by a child run; the parent's hand-off record and `graph-child-handoff` row |
| `tools/muxcode/bus/graph_run.go` | `GraphNodeStatus.Visit` |
| `tools/muxcode/bus/inbox.go`, `bus/delivery.go`, `bus/task.go` | `MessageReached`, `commitReceiptedClaim`, `receiptConsume`, `WriteReceipt` returning its error, `queuedIDs` |
| `tools/muxcode/bus/graph_templates.go` | The template nodes |
| `agents/planner.md` | Consent path 3 wording |

## Implementation

### Phase 1: Run-level tracker grant and authority

- [x] `tracker_consent` field on `wait_human` nodes; a validation error on any other node type
- [x] Approving a consent gate writes the grant record and a `graph-tracker-grant` audit row from
      one clock reading; the row survives lifecycle-log trimming as approvals do
- [x] The grant names its tracker items, taken from the resolve node's output shown at the gate
      as `story=KEY`, `epic=KEY` and `issue=#N`
- [x] A consent gate whose interpolated prompt names no `story=` and no `issue=` is passed by the
      executor with no grant and no park; no condition routes an untracked run around the gate
- [x] A tracker-write node in a graph with a consent gate finishes as a success reading
      "untracked — the run holds no tracker grant, so no tracker update is made", with no dispatch,
      when the run holds no grant at all (`trackerWriteUntracked`); a grant that exists but no
      longer holds is dispatched and refused at the send, so the refusal is seen
- [x] `CheckTrackerWriteForMessage` accepts a dispatch on a valid grant covering its item and
      refuses every other case; the per-node gate road keeps working for templates without a
      consent gate
- [x] A tracker grant never satisfies `CheckCommitAuthorityForMessage`
- [x] On an `--auto-approve` run the daemon's approval of the consent gate records the grant,
      attributed `auto-approve`; a run whose auto-approval is later denied (`autoApproveDenial`)
      loses the grant with it. Built as written here (`recordTrackerGrant`, `trackerGrantDenial`)
      — not at launch, as first planned — `TestAutoApprovedConsentRecordsGrant`, with a run
      launched without the flag as its negative control
- [x] The failed-run and person-parked-gate comment (follow-up decision C): a tracker message
      carried as the graph's top-level `tracker_notice`, frozen into the graph at launch, that the
      executor sends under the grant, matched by the
      backstop like a node's; a run without the grant sends nothing
- [x] Grant inheritance (follow-up decision B): a child run started by a `graph` node for the
      same story is authorized on its parent's grant, found through `parent_run`; `auto_approve`
      and other gate approvals stay uninherited; a child for a different story holds no grant
- [x] A class grant (follow-up decision A): a grant that covers the tracking issue of the run's
      active defect spec rather than a fixed list, checked against that spec's `**Tracking:**` line
- [x] `Validate`: a tracker-write node downstream of a consent gate passes; one with no gate of
      either kind is refused as today
- [x] Unit tests: grant written and audited; no grant, foreign run's grant, item outside the
      grant, altered payload — each refused; commit not released; negative control, a granted
      dispatch is delivered; a same-story child authorized and a different-story child refused; the
      frozen failure comment sent with a grant and withheld without one
- [x] Docs: `CLAUDE.md` "Atlassian authority" and "Graph orchestration", `docs/architecture.md`
      authority gates, `docs/agent-bus.md` validation table; `agents/planner.md` consent path 3
      via edit

### Phase 2: Jira status, comment and description nodes

- [x] The shared resolve node and consent gate, built once and composed into each in-scope
      template as the freshness gate is — no `tracked` condition; every path crosses the gate
- [x] Tracker node messages name items as `story=KEY` / `epic=KEY` / `issue=#N` and never
      interpolate `${intent}`; each in-scope template carries its `tracker_notice`
- [x] `50-spec-to-pr`: `tracker-started`, `tracker-pr-opened`, and the description sync on a
      material doc change folded into `tracker-phase-done` — no separate `tracker-doc-changed` node
- [x] `10-story-to-spec` and `15-story-to-pr`: consent gate in place of `update-gate` and
      `sync-gate`; description update per Decision 5
- [x] `80-pr-review-fix` and `90-ci-fix`: consent and the closing comment
- [x] `110-pr-merge`: `tracker` reconciled into `tracker-merged`
- [x] Transition by name with the comment fallback; a failed write reported and not fatal
- [x] `TestBuiltinGraphTemplatesValidate` and `TestTemplatesRouteGitHubIssuesToPlan` pass; a test
      pins that every tracker node in a builtin is plan's — `TestBuiltinTrackerNodesArePlans`;
      `TestBuiltinTrackerStagesAreAdvisory` pins that none can fail its run
- [x] Docs: the template shapes in `docs/agent-bus.md` and the table in `docs/architecture.md`

### Phase 3: Subtasks per phase

- [x] `tracker-subtasks` node at the head of `50-spec-to-pr`, after `tracker-started`: one
      subtask per implementation phase, linked by title when one exists, else created; the mapping
      of phase to subtask key written into the requirements doc under a `## Tracker` heading
- [x] Subtask start and done in `50-spec-to-pr`'s phase lap, reading that mapping:
      `tracker-subtasks` moves the current phase's subtask to In Progress, and `tracker-phase-done`
      after each phase commit moves it to Done and the next open phase's to In Progress — no
      separate `subtask-start` / `subtask-done` nodes
- [x] A re-run or a resumed run creates no second subtask for a phase — deferred to
      [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md), Phase 4
- [x] Unit tests for the mapping read and the no-duplicate rule — the rule is pinned on the stage
      text by `TestBuiltinStoryTemplatesKeepTrackerInStep` ("never a second subtask for a phase
      that has one"). No code path reads the mapping — plan does, from the stage message — so
      there is no mapping read to unit-test; moving it into code is weighed in MUX-257

### Phase 4: Epic updates

- [x] Epic comment at story start, PR opened and merged, inside the stage nodes of Phase 2
- [x] Epic to In Progress when its first story starts, only from a not-started status
- [x] No template message asks for a closing transition on an epic, pinned by a test over the
      builtin templates
- [x] A story with no parent epic skips the epic work silently — the shared stage rule "none to
      act on = reply nothing to do", pinned by `TestBuiltinStoryTemplatesKeepTrackerInStep`

### Phase 5: GitHub issue mirroring

- [x] Issue resolved from the spec's `**Tracking:**` line, else the story's links
- [x] Stage comments on the issue from the same stage nodes: in the story templates the stage's
      plan `jira-write` request covers the issue comment (`gh issue comment`); `issue-write` nodes
      are `10-story-to-spec`'s `issue-update` and the defect loop's stages
- [x] The PR-creating nodes of `50-spec-to-pr` and `55-defect-backlog-loop` carry `Closes #n`
- [x] Close on merge: `110-pr-merge`'s `tracker-merged` closes the issue unless the merge
      already closed it; `55-defect-backlog-loop` relies on its PR's `Closes #n` line and has no
      close stage
- [x] `55-defect-backlog-loop`: the launch `tracker-consent` gate under the class grant, not
      marked `never_auto_approve`, so the daemon releases it on an `--auto-approve` run
- [x] `55-defect-backlog-loop`: `issue-started` and `issue-pr-opened` per defect. `issue-merged`
      was not built: the PR's `Closes #n` closes the issue on merge

### Review hardening (rounds 2–9)

Built 2026-12-10 after Phases 1–5; the numbered changes are in "Changes from review". Ticked on the
code and the named test being present in `bus/tracker_grant_test.go` — plan read both and ran
neither.

- [x] 1 — a tracker write must name a granted target; prose keys of a granted project refused
      (`trackerItemsDenial`, `parseTrackerTargets`) — `TestTrackerWriteMustNameGrantedTargets`
- [x] 1 — `defect-issues`: `issue-write` only, exactly the active defect's issue;
      `${tracking_issue}`; a stage skipped when the defect names none —
      `TestDefectNoticePayloadBindsItsIssue`, `TestDefectIssueStageSkippedWithoutTrackingIssue`
- [x] 2 — `tracker-untracked.json` is the only thing that lets a stage skip (`recordUntracked`,
      `trackerWriteUntracked`)
- [x] 3 — the grant is recorded from the gate's pending marker; an unreadable marker discards the
      approval — `TestTrackerConsentApprovalNeedsTheDisplayedPrompt`
- [x] 4 — the parent's hand-off record and `graph-child-handoff` row prove inheritance
      (`recordChildHandoff`, `childHandoffDenial`) — `TestTrackerGrantInheritedOnlyForSameStory`,
      which covers two children of successive passes
- [x] 5 — `writeAuditRow` reads its row back; grant, inheritance and hand-off fail closed
- [x] 6 — `GraphNodeStatus.Visit`, kept or incremented by `graph retry` —
      `TestTrackerNoticeSurvivesRetryAndReentry`
- [x] 7 — notice occurrence records with a preset message id and an audited payload hash; the send
      check matches the record; pending records retried each tick; `MessageReached` before a resend
      — `TestTrackerNoticeRecordMustMatchItsAudit`, `TestPendingTrackerNoticeSurvivesARestart`,
      `TestPendingNoticeIdempotentAtTheInbox`, `TestMessageReachedWaitsOutAConsume`
- [x] 8 — receipts under the inbox lock; a failed `acked` receipt keeps the message queued; an
      injected batch is never kept — `TestFailedReceiptKeepsMessageQueued`
- [x] Docs: `docs/architecture.md` (grant table, judging table, untracked decision, inheritance
      evidence, the tracker notice, node visits, graph-node hand-off row, inbox receipts) and
      `docs/agent-bus.md` (`${tracking_issue}`, consent run-time table, refusal reasons, lifecycle
      rows)

### Phase 6: Integration test

- [x] Create `scripts/test-graph-tracker-sync.sh` — hermetic: muxcode built from the tree, a
      private tmux server, a scratch daemon, and stubs for `muxcode atlassian` and `gh` that record
      each call
- [x] Tracked story, consent approved → each in-scope template issues exactly the writes this
      spec lists for it, in order — deferred to
      [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md), Phase 2
- [x] Consent not approved → no tracker write is recorded by either stub — section 4
- [x] `--auto-approve` launch → the same writes with no gate, and a grant row naming the launch —
      section 5: the grant reads `granted_by: auto-approve` and has its audit row
- [x] A dispatch forged with another run's id, or an item outside the grant, is refused at the
      send — the script covers the item outside the grant (section 2); the forged run id is
      unit-tested (`TestTrackerGrantRefusals`)
- [x] A tracker grant does not release a commit node — section 1: a commit behind only a consent
      gate is refused at validation; the send-time refusal is unit-tested
      (`TestTrackerGrantNeverReleasesCommit`)
- [x] Workflow stub with no "In Review" transition → a comment is recorded and the run completes
      — unit-pinned on the stage rule (`TestBuiltinStoryTemplatesKeepTrackerInStep`), not in the
      script: a stand-in plan would only assert its own script
- [x] Second run over the same doc → no duplicate subtask — the rule unit-pinned by the same
      test; the run itself deferred to
      [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md), Phase 4
- [x] No epic template call carries a closing transition — unit-pinned by the same test
- [x] Untracked branch → no gate, no stub call
- [x] A stub that fails a write → the run continues and the node output carries the error —
      section 6
- [x] `15-story-to-pr` → its `50-spec-to-pr` child makes its tracker writes with no second
      consent gate; a child for a different story parks at its own — at the grant layer by
      `TestTrackerGrantInheritedOnlyForSameStory` (and `TestGraphNodeStartsLinkedChild`,
      `TestGraphNodeChildNotAutoApproved` for the link); the run end to end deferred to
      [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md), Phase 3
- [x] `55-defect-backlog-loop` over two defects → one consent gate at launch, issue writes for
      both defects — deferred to
      [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md), Phase 3; the one scoped
      consent is unit-pinned by `TestDefectLoopTakesOneIssueScopedConsent`
- [x] A failed run with the grant comments on the story; the same failure without the grant
      records no stub call — section 2 (one `~tracker-notice` reaches plan, sent once) and
      section 7 (a failed untracked run: no notice, no audit row, no stub call)
- [x] Coverage floor so a skipped section cannot report green
- [x] Run the script and record pass/fail counts in this spec — 2026-12-10:
      `scripts/test-graph-tracker-sync.sh` 45 passed, 0 failed (floor 45); unit suite green. As
      reported by edit at close-out

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-256-graphs-keep-the-tracker-in-step | 40m | 2026-12-14 11:03 |

## Status

Complete — closed out 2026-12-10 on the user's decision, relayed by edit. All six phases and the review hardening are built, with unit tests and `scripts/test-graph-tracker-sync.sh` (45 passed, 0 failed, floor 45, sections 0–7). Four items are deferred to [MUX-257](../backlog/MUX-257-tracker-sync-end-to-end-coverage.md), which covers what is untested end to end: each template's write order against a tracker, `55` over two defects, the `15` → `50` child run, and subtasks on a re-run. The outcome criteria that rest on plan's reading of a stage message are pinned on the stage text, not observed in a run. Review rounds 2–9 hardened the grant, child inheritance, the tracker notice and inbox receipts the same day ("Changes from review"), with one residual limit the user accepted ("Known limits"). Moved to `drafts/` and made the active spec 2026-12-10 on the user's request, relayed
by edit: implemented in the working tree that holds the graph-node work, one PR for both. Filed the
same day by plan from the user's request and six decisions. The four follow-up questions were
answered by the user that day and are folded into the criteria and Phases 1, 5 and 6; no design
decision is open.
