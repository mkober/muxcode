# MUX-267: A Graph Worker That Stops on a User Decision Has No Outcome of Its Own, and No Way Back Into the Run

**Tracking:** [mkober/muxcode#329](https://github.com/mkober/muxcode/issues/329)

A graph's implement worker that stops to ask the user a question can only say `EXIT=0`, `EXIT=1`
or nothing. `EXIT=0` records success and sends build, test and review over an empty change.
Nothing records an unknown outcome and parks the node on a hold that does not carry the question;
approving that hold also sends build over an empty change. Neither road takes the user's answer
back to the worker, and the only clean recovery is a user-only cancel and retry.

## Context

### Origin

User report, 2026-12-21, typed to edit and relayed to plan, with two instances from the same
evening. What plan read itself comes from `muxcode lifecycle show` rows for the two runs and from
`tools/muxcode/bus/graph_exec.go`; plan did not see either worker's pane or reply text.

### Instance 1: the node closes unknown

Session `is-sis-gateway`, run `1797906553-57-epic-story-loop-a7db40ab` (`57-epic-story-loop`,
launched by the user by hand).

| Time | Lifecycle row |
|------|---------------|
| 21:37:04 | `implement` (spawn) starts |
| 21:42:00 | `graph-outcome-unattributed`: "implement answered without a verdict token" |
| 21:42:00 | `implement -> unknown`; `graph-unverified-hold`: "held — unknown outcome, no unknown edge" |
| 21:47:44 | `graph-cancel-refused`: the worker `spawn-bca44bb9` tried to cancel the run; refused, the run was launched by the user |
| 21:48:05 | `graph-gate-approved`: gate "implement" approved by user; `graph-unverified-released` |
| 21:48:07 | `build` starts |
| 21:48:57 | `build -> failure`; `fix` starts, reusing the same worker |
| 21:49:39 | `fix -> success`; `build` starts again |

As edit relayed it, the worker had stopped to ask the user design questions (defaults for its
Q1, Q4, Q5 and Q7, among others), the user answered, and the worker's attempts to write those
answers into the spec were refused while the run was live, because the graph's own nodes own spec
updates.

**Where the report and the log differ.** Both are recorded; Phase 1 settles them.

| Reported | What the log shows |
|----------|--------------------|
| The worker replied to its node request twice, and that closed the node unknown | One row: the reply carried no verdict token. The log has no row for a second reply; whether one was sent, and what it did, is not established |
| The run stays "running" with nothing in flight; build, test and review never start | The run was "running" with the node on an unverified hold for six minutes. The hold was then approved and build started |
| The only recovery is cancel, then `retry --from implement` | Approving the hold was also possible and was done. It did not recover the work: build ran on a checkout with no change and failed |

### Instance 2: the node closes success

Session `muxcode`, run `1797878419-55-defect-backlog-loop-45e573e3` (`55-defect-backlog-loop`),
working [MUX-262](../completed/MUX-262-notification-text-runs-as-a-shell-command.md).

| Time | Lifecycle row |
|------|---------------|
| 14:55:59 | `implement` (spawn) starts |
| 21:41:26 | `implement -> success`; `build` starts |
| 21:41:58 | `build -> success` |
| 21:45:00 | `review -> failure`; `fix` starts, reusing the same worker |

As edit relayed it, the worker finished Phase 1, stopped at Phase 2 on a user decision and replied
`EXIT=0` with no code changed; review returned a must-fix, "implementation absent". The spec's
checklist was 0/25 when plan verified it at 18:31.

### Instance 3: the answers never reach the spec, and review fails on that

The same `57` run as instance 1, after a third retry. Read by plan from the run's node reports
(`nodes/review.json`, `nodes/fix.json`) and its lifecycle rows.

| Time | Lifecycle row |
|------|---------------|
| 21:55:40 | `run-gate` approved by edit |
| 22:17:11 | `implement` answered without a verdict token; unverified hold |
| 22:17:58 | The hold approved by edit; `build` and `test` pass |
| 22:21:52 | `review -> failure`; `fix` |
| 22:30:59 | `review -> failure`; `fix` |
| 22:36:26 | `review -> failure`; `fix` |
| 22:37:11 | `graph-authority-refused` for the fix worker |
| 22:37:22 | `fix -> failure`; run failed, "node fix failed with no live edge" |

- The user had answered the worker's questions Q10 to Q12 during `implement`. The code followed
  the answers. The spec still showed them as awaiting the user and said no publisher code was
  written.
- The last review's report: "0 must-fix, 1 should-fix, 0 nits. Code blockers fixed; spec Q10-Q12
  authorization and implementation status still contradict code. Update decision record. EXIT=0".
- A review node is recorded from its count line alone (`reviewCountsInstruction`): any should-fix
  is a failure, whatever the `EXIT` token says. So the run went to `fix`.
- The fix worker's report: the finding is in plan-owned `docs/`, which it cannot edit, and its
  `update-docs` delegation to plan "was REFUSED by the bus: graph node 'draft' owns
  plan:update-docs. So the fix cannot be carried out from this node, and repeated fix->review
  passes will keep failing on it." It replied `EXIT=1`. `fix` has no failure edge.
- The node that would bring the spec up to date, `update-spec`, runs only after review passes.
  Review was failing because the spec was out of date. The template has no road out of that.
- Edit reconciled the spec through plan after the run had failed, then proposed a hand commit, a
  retry from `preflight` and another `run-gate` approval
  ([MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md)).

Two things in this log that are configuration, not defects: edit approved `run-gate` and the hold
because that session sets `MUXCODE_GATE_AUTHORITY_ROLES=user,edit` and
`MUXCODE_GATE_SELF_APPROVAL_ROLES=edit`; and a should-fix failing a review is the stated rule.

### Why it happens

- A review finding that only plan can clear has nowhere to go. The fix loop sends every finding to
  an edit worker; a worker may not write `docs/`, and may not ask plan to while a graph node owns
  `plan:update-docs`. Three review passes were spent on one such finding.
- `fix` has no failure edge in 55 or 57, so a worker that correctly reports "I cannot fix this"
  fails the run.
- A spawn worker's verdict is its `EXIT=<n>` token and nothing else (`spawnWorkerVerdict`,
  `parseExitSentinel`). There is no token for "I stopped on a question".
- The same gap was seen on 2026-09-14 and is described in `spawnGroupOutcome`'s own comment: a
  worker replied "Phase 2 is a decision phase … No code change, no spec edit" and the node recorded
  success. The fix then made a reply with no token resolve unknown. A reply that says `EXIT=0`
  still records success.
- An unknown outcome with no `unknown` edge raises the unverified hold (`unverifiedHoldReleased`).
  Its prompt is "Node "implement" finished with no authoritative result — nothing proves it
  succeeded". It does not carry the worker's reply, so a question in that reply is not shown.
- Approving a hold means "treat this as success". The run takes the success edge. There is no
  approval that means "here is the answer, run the node again".
- The hold sends edit one `graph-approval` request. It is not a `wait_human` gate, and the log
  shows no `graph-tracker-notice` for it, so the run's parked notice was not posted.
- After review fails, the fix loop re-dispatches the same worker with the same undecided question.
  It can stop again or guess; either way it spends a capped fix attempt.
- A worker may not cancel a run the user launched, and may not write the spec while the run is
  live. Both refusals are correct, and together they leave the worker nothing it can do.

## Requirements

### Acceptance criteria

- [x] A worker that stops on a user decision can say so with a verdict of its own, distinct from success, failure and no verdict
- [x] That verdict parks the run at a gate a person answers; build, test, review and the fix loop do not start
- [x] The gate shows the worker's question in full, or the path of the reply that holds it
- [x] The user's answer given at the gate is recorded in the active spec by plan, as a dispatch the graph owns, before the node runs again
- [x] The node is then dispatched again with the answer, on the same worker when it is still alive, with no cancel and no retry
- [x] A needs-decision stop spends no fix-loop attempt
- [x] A second reply to a node request that already has a verdict does not change the recorded outcome; if the two verdicts disagree, the run parks at a gate that says so
- [x] An unknown outcome on a spawn node tells edit and posts the run's parked notice, naming the node, why it is held and what each choice does
- [x] A person releasing an unverified hold on a spawn node can choose to run the node again as well as to accept it
- [x] An answer the user gives a worker during a run is in the active spec before that run's next review
- [x] A review finding that only a change under `docs/` can clear is sent to plan by the run itself, not to the fix worker, and spends no fix-loop attempt
- [x] A fix worker that reports it cannot act on a finding parks the run at a gate naming the finding; the run does not fail
- [x] A worker inside a run has one sanctioned way to get a spec change made, and the refusal it meets today names it
- [x] A worker's reply of `EXIT=0` with work done still advances to build (control)

### Technical approach

1. **A third verdict.** `parseExitSentinel` reads one more whole-word token for a spawn reply. The
   name is decision D1. It maps to a new outcome, not to unknown: unknown means "nothing proves
   it", and this is a worker saying something definite.
2. **Where it routes.** The story-working templates (50, 55, 57) give `implement` and `fix` an
   edge for the new outcome to a `wait_human` gate, `decision-gate`. A template with no such edge
   parks the node on a hold with the same prompt, so the outcome can never fall through to
   success.
3. **The answer.** `muxcode graph approve <run> decision-gate` takes the answer as text or a file
   (D2). The gate's audit row stores it. The gate is `never_auto_approve`: an auto-approved run
   waits for the user here.
4. **Recording it.** The gate's success edge runs a plan node that writes the question and answer
   into the active spec under a `### Decisions` heading, then loops back to `implement`. The loop
   edge has its own cap and does not count against the fix loop.
5. **First verdict stands.** The executor records the verdict of the first reply to a node's
   seed. A later reply to the same seed is logged (`graph-reply-after-verdict`) and changes
   nothing unless it contradicts the first, which parks.
6. **The unverified hold on a spawn node.** Its prompt quotes the head of the worker's reply and
   names the reply's file. `muxcode graph approve` gains a way to re-dispatch instead of accept
   (D3). The hold posts the run's parked notice like a gate.
7. **Spec changes from inside a run.** A worker asks for one through the run: a request the
   executor accepts from the run's own worker and dispatches to plan as a node of that run, so the
   "graph node owns plan:update-docs" refusal has a road beside it. The decision gate's recording
   node (item 4) uses the same road.
8. **Docs-only review findings.** Review marks a finding that only `docs/` can clear (D5). The run
   routes those to a plan node and re-reviews, outside the fix loop's count. A review whose only
   findings are of that kind never reaches the fix worker.
9. **A failure edge on `fix`.** In 50, 55 and 57, `fix` failing goes to a gate naming the worker's
   reason, with the choices to re-dispatch or stop.
10. **Worker instructions.** `agents/code-editor.md` and the templates' implement and fix prompts
   say when to use the new token and that `EXIT=0` means the work was done.

### Decisions

Decided by plan on 2026-12-22, when the defect loop selected this spec, under the user's standing
rule that plan settles a design choice with a clear best answer and says what it chose. Each is
the user's to overrule.

| # | Question | Decision | Why |
|---|----------|----------|-----|
| D1 | The token's name | `NEEDS-DECISION`, a whole word on its own line, with no `EXIT` token beside it | `EXIT=<n>` means zero or not zero everywhere it is read; a third number would be read as a failure by every reader that is not changed, and would start the fix loop. A word can never be mistaken for one. A reply carrying both `NEEDS-DECISION` and an `EXIT` token is a contradiction and parks as one (Phase 4) |
| D2 | How the answer is given | `muxcode graph approve <run> decision-gate --answer "<text>"` or `--answer-file <path>`. An answer typed to edit reaches the gate by edit running that command, where edit holds the gate authority | One road, so the gate's audit row always holds the answer and who gave it. A relay that bypassed the command would leave an answer with no audited approval |
| D3 | Re-dispatch from an unverified hold | A flag: `muxcode graph approve <run> <node> --redo` | Releasing a hold is already `graph approve`, with its authority check and audit row. A second command would need the same checks copied |
| D4 | A worker that stops on a decision a second time for the same node | Park again each time. The loop back has a cap of 5; at the cap the run parks at a `never_auto_approve` gate and does not fail | Each stop waits for a person, so the loop cannot run away. Failing the run would bring back the cancel-and-retry this spec removes. The cap exists because every graph loop must have one |
| D5 | How a docs-only review finding is told apart | Review labels it: each such finding is tagged `docs-only`, and the count line gains a fourth count, `N docs-only`, the number of must-fix and should-fix findings only a change under `docs/` can clear | A review node is already recorded from its count line alone. Inferring from the paths a finding names is a guess: a finding can name a spec and still need code. A count line with no fourth count reads as zero docs-only |
| D6 | Whether an answer given to a worker outside a gate counts as the user's recorded decision | Yes. The worker passes question and answer to plan through the run (approach item 7), and plan records them with their provenance: "reported by the worker, given in its pane" | Instance 3 is this case: the user answered, the code followed, the spec did not, and review failed on the difference. The record says where the answer came from, so it is not presented as a gate approval |

Deviations from the technical approach, reported by the implement worker on 2026-12-22 (run
`1797878419-55-defect-backlog-loop-45e573e3`):

| # | Approach said | Built | Why |
|---|---------------|-------|-----|
| a | One `decision-gate` for `implement` and `fix` (item 2) | Two per template: `decision-gate` for `implement`, `fix-decision-gate` for `fix`, each with its own recording node | The answer has to loop back to the node that asked; one gate could return to only one of them |
| b | A contradicting later reply parks the node (item 5) | After harvest it parks dispatch for the whole run, not only the node | The run may already have acted on the first verdict, so nothing more is dispatched until a person confirms it stands |
| c | Not stated | A docs fix plan could not make (`docs-fix` failure) routes to the fix worker with plan's report | Without the edge a failed `docs-fix` would fail the run |
| d | The node is dispatched again with the answer (item 3) | In 50, 55 and 57 `decision-record` goes to `refresh`, the freshness check, and `refresh` enters `implement`; `fix-decision-record` still returns straight to `fix` | Only `refresh` may enter `implement` (MUX-166), and the wait for a person can outlast the base. The answer is kept for `implement` either way |

### Phase 1 findings

Reported by the implement worker on 2026-12-22 from the stub-worker reproduction. Recorded here, not
ticked: the run's verify node ticks Phase 1.

| Question | Finding |
|----------|---------|
| What a second reply to one seed does | `MarkResponded` (`bus/delivery.go`) overwrote the seed's `ResponseID` on every reply, and `spawnReplyPayload` read it. So the **last** reply decided the node's outcome |
| Whether a second reply can change a recorded verdict | Yes. It could turn a recorded verdict around, or turn success or failure into unknown when it carried no token. Responsible: `spawnReplyPayload` / `spawnWorkerVerdict` |
| What `muxcode graph status` and the dashboard show for a held spawn node | `graph status` showed no holds at all, so the node read as running. The TUI listed only unverified and halt holds |
| Whether an unverified hold posts the run's parked notice | No. It sent edit a `graph-approval` request and did not post the run's parked tracker notice |
| Templates with a spawn node | `50` (`implement`, `fix`, `criteria`), `55` and `57` (`implement`, `fix`, `criteria`, `pr-fix`), `60`, `80` and `90` (`fix`) |
| What each does with an unknown outcome | None had an `unknown` edge. Unknown raised an unverified hold, and approving it took the **success** edge |

For the first row of "Where the report and the log differ": the mechanism the report describes is
real — a second reply with no token could close a node unknown, because the last reply was the one
read. Whether instance 1's worker sent a second reply is still not established from its log.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph_decision.go` | Decision gates and holds, the answer's audit row, first-verdict-stands, `--redo` |
| `tools/muxcode/bus/graph_exec.go` | `spawnGroupOutcome`, `spawnWorkerVerdict`, `parseExitSentinel`, `unverifiedHoldReleased` |
| `tools/muxcode/bus/graph_templates.go` | Templates 50, 55 and 57: the new edge, gate and recording node |
| `tools/muxcode/cmd/graph.go` | `graph approve` taking an answer; re-dispatch from a hold |
| `tools/muxcode/bus/gate_authority.go` | Who may answer the gate |
| `agents/code-editor.md` | When a worker uses the new verdict |
| `scripts/test-graph-needs-decision.sh` | New integration test |
| `docs/agent-bus.md`, `docs/architecture.md` | Graph outcomes, the gate, the hold's choices |

### Related

- [MUX-259](../completed/MUX-259-git-step-with-no-proven-outcome-passes-as-success.md) — a git step with no proven outcome and the `<step>-unverified` holds; this spec covers spawn nodes
- [MUX-264](../completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md) — the recording node's spec write must reach the story's commit
- [MUX-243](../completed/MUX-243-a-halt-that-halts.md) — a halted graph dispatch parks its run at a gate
- [MUX-262](../completed/MUX-262-notification-text-runs-as-a-shell-command.md) — instance 2 happened while working it

## Implementation

### Phase 1: Reproduce and settle the report

- [x] With a stub worker, reply twice to one implement seed, in each order of verdict and no verdict; record the outcome the node gets each time
- [x] Record whether a second reply can turn a recorded success or failure into unknown, with the function responsible
- [x] Record what `muxcode graph status` and the dashboard show for a run whose spawn node is on an unverified hold, and whether anything names the hold
- [x] Record whether an unverified hold posts the run's parked notice
- [x] List every template with a spawn node and what each does with an unknown outcome

### Phase 2: The needs-decision verdict

- [x] `parseExitSentinel` reads the new token as a whole, un-negated word; a spawn node records the new outcome
- [x] Group precedence is stated and tested: where failure, needs-decision, unknown and success meet in one group
- [x] A template with no edge for the outcome parks the node; it never takes the success edge
- [x] Unit tests: token present, absent, negated, quoted inside prose
- [x] Negative control: a reply of `EXIT=0` alone still records success

### Phase 3: The decision gate and the way back

- [x] Templates 50, 55 and 57 route `implement` and `fix` on needs-decision to `decision-gate`
- [x] The gate's prompt carries the worker's question, or the reply's path when it is long
- [x] `graph approve` records the answer in the gate's audit row; an approval with no answer is refused
- [x] The gate is `never_auto_approve`
- [x] A plan node writes question and answer into the active spec, then the node is dispatched again with the answer in its prompt
- [x] The loop back to `implement` has its own cap and leaves the fix loop's count unchanged

### Phase 4: First verdict stands

- [x] The first reply to a seed fixes the node's outcome; a later agreeing reply is logged and ignored
- [x] A later contradicting reply parks the run at a gate naming both verdicts
- [x] Negative control: with the rule removed, the Phase 1 double-reply case changes the outcome

### Phase 5: The unverified hold on a spawn node

- [x] The hold's prompt quotes the head of the worker's reply and names its file
- [x] A person can re-dispatch the node from the hold instead of accepting it
- [x] The hold posts the run's parked notice and tells edit what each choice does

### Phase 6: Spec changes and docs-only findings inside a run

- [x] A run's worker can request a spec change through the run; plan receives it as that run's dispatch and the worker is told the result
- [x] The bus refusal "graph node owns plan:update-docs" names that road
- [x] A review finding marked docs-only, as D5 chooses, goes to a plan node and back to review, with the fix loop's count unchanged
- [x] `fix` has a failure edge to a gate in 50, 55 and 57; the gate names the worker's reason
- [x] Negative control: a review with a code must-fix still goes to the fix worker

### Phase 7: Docs and worker instructions

- [x] `agents/code-editor.md` and the implement and fix prompts state the new verdict and what `EXIT=0` means
- [x] `docs/agent-bus.md` and `docs/architecture.md` describe the outcome, the gate and the hold's choices (via plan)
- [x] `CLAUDE.md` gets one or two lines under "Graphs and specs"

### Phase 8: Integration test

- [x] Create `scripts/test-graph-needs-decision.sh`: hermetic, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [x] A stub review reports one docs-only should-fix and no code finding → plan is dispatched, review runs again, the fix worker is never dispatched and the fix count is unchanged
- [x] A stub fix worker replies `EXIT=1` saying it cannot act → the run parks at the gate naming its reason; the run is not failed
- [x] A stub worker requests a spec change through the run → plan receives it as the run's dispatch, and no `graph-authority-refused` row is written
- [x] A stub implement worker replies twice → the run is parked at a gate, or its first verdict stands; it is never "running" with no pending gate and nothing in flight
- [x] A stub worker replies with the needs-decision verdict → the run parks at `decision-gate`, build has not started, the fix count is unchanged
- [x] Answer the gate → the answer is in the spec, and `implement` is dispatched again with the answer in its prompt
- [x] A stub worker replies with no verdict → the hold names the reply, and re-dispatch from the hold starts `implement` again
- [x] Negative control: a single `EXIT=0` reply with a change in the checkout advances to build
- [x] Negative control: with the new edge removed from the template, the needs-decision check fails
- [x] Run the script through the run agent → every check passes

### Post-merge

- [ ] In a real `55` or `57` run, a worker that stops on a decision parks the run, and the answer reaches it without a cancel

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-267-worker-paused-on-a-user-decision-has-no-way-back | 59m | 2026-12-22 18:13 |

## Status

Complete (1 post-merge open)
