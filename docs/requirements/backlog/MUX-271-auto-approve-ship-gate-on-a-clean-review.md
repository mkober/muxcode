# MUX-271: Auto-Approve a Loop's Ship-Gate When Its Review Is Clean

`55-defect-backlog-loop` stops once per defect at `ship-gate` and waits for the user. This spec
adds a standing, narrower rule than `--auto-approve`: when the item's review is clean and nothing
has changed since, the gate is approved by rule, audited and announced; anything else waits for
the user as today.

## Context

### Origin

User request, 2026-12-21, typed to edit and relayed to plan: make it permanent that a loop's
ship-gate is approved automatically when review is clean. Prompted by
[MUX-262](../completed/MUX-262-notification-text-runs-as-a-shell-command.md), whose run had been
going for more than nine hours, part of it waiting at gates.

### How the gate is reached today

Read from `tools/muxcode/bus/graph_templates.go` and `bus/gate_auto_approve.go` on 2026-12-21:

| Template | Gate before the ship | How it is reached |
|----------|----------------------|-------------------|
| `55-defect-backlog-loop` | `ship-gate`, once per defect | `review` success → `update-spec` → `phases-left` → `close-spec` success → `ship-gate`. A refused close-out goes to `criteria` → `build` → `test` → `review` again |
| `57-epic-story-loop` | None per story. One `run-gate` at launch | The same chain ends at `ship` with no gate |
| `50-spec-to-pr` | A commit gate per phase, then `final-gate` | After the last phase and close-out |

- A review node is recorded from its count line: any must-fix **or should-fix** is a failure and
  routes to `fix`. So `ship-gate` is already reached only after a review with neither.
- Between that review and the gate, plan writes the spec (`update-spec`, `close-spec`). Those are
  changes after the review, made by the run's own nodes.
- `--auto-approve` (`CreateAutoApprovedGraphRun`, `autoReleaseGate`) approves every gate and
  unverified hold of a run except `never_auto_approve` ones, as actor `auto-approve`. Only the user
  can launch one, on an `auto_approvable` graph, while holding the gate authority.
- A session may also name roles that approve gates (`MUXCODE_GATE_AUTHORITY_ROLES`,
  `MUXCODE_GATE_SELF_APPROVAL_ROLES`); [MUX-246](./MUX-246-daemon-auto-approves-gates-on-self-approval-runs.md)
  is about the daemon approving on such runs.

### What this means for the request

- In `55` the rule is not "review found nothing" alone, because the graph already guarantees that
  at the gate. What the rule has to prove is that the clean review is of the diff being shipped:
  it is the last review, it was recorded success by the count line, and no file outside the run's
  own spec writes changed after it.
- `57` has no ship-gate to approve. The request named it; whether `57` should gain one, or is
  already what the user wants, is decision D5.

## Requirements

### Decisions for the user

| # | Question | Options |
|---|----------|---------|
| D1 | How the rule is turned on | On by default for the loops it covers · a launch flag, such as `--auto-ship-on-clean-review` · a config key the user sets once |
| D2 | Whether a should-fix blocks it | In `55` this is already settled by the template: a should-fix fails the review and the gate is not reached. The open part is `50`, if D3 includes it, and any template added later: block on should-fix · block on must-fix only |
| D3 | Whether `50-spec-to-pr`'s `final-gate` is covered | Loop ship-gates only · `final-gate` too · `final-gate` and the per-phase commit gates |
| D4 | Which review counts | Any clean review that is the last one before the gate, a fix-loop round included · only a review that was clean first time, with no fix round on that diff |
| D5 | `57-epic-story-loop` | Leave as is, it has no per-story gate · add a per-story `ship-gate` that this rule approves when review is clean and that waits otherwise |
| D6 | Changes after the review that do not block | The run's own spec writes only (`update-spec`, `close-spec`, the time row) · nothing; any change waits |

### Acceptance criteria

- [ ] At a covered gate, when the item's last review was recorded success and nothing outside D6's allowance changed after it, the gate is approved with no person
- [ ] The approval is audited and announced like an `--auto-approve` approval, with an actor that names the rule (`auto-approve:clean-review`) and the review it relied on
- [ ] Any must-fix, a review with no count line or an unknown outcome, a review that is not the last one, or a change after the review → the gate waits for the user exactly as today
- [ ] The gate's own text, when it waits, says which of those held it
- [ ] `never_auto_approve` gates and holds are untouched: `sync-conflict`, `ship-stuck-gate`, `merge-stuck-gate`, every `<step>-unverified` hold
- [ ] The rule applies only to a run the user launched while holding the gate authority; edit cannot turn it on, and a run launched by an agent never gets it
- [ ] The rule releases nothing but the gates it names; every other gate of the run still waits unless the run was launched with `--auto-approve`
- [ ] A commit or push still sits behind an attributable, audited gate approval; `Validate()` accepts the templates unchanged in that respect
- [ ] The rule is turned on and off as D1 chooses, and `muxcode graph status` shows whether a run has it
- [ ] The reviewer's verdict is the only one used: a worker's `EXIT=0` never satisfies the rule ([MUX-245](../completed/MUX-245-a-worker-certifies-its-own-change.md))

### Technical approach

1. **A gate property.** `"auto_approve_on": "clean-review"` on a `wait_human` node, naming the
   review node it depends on. `Validate()` refuses it on a `never_auto_approve` gate and on a gate
   with no review node upstream.
2. **The test.** When the gate becomes pending, the executor checks: the named review node's last
   report is a count line of zero findings as D2 and D4 choose; it finished after the last `fix`,
   `implement` and `criteria` node; and the working tree has not changed since, apart from D6's
   allowance. The tree comparison needs a record of what the tree was at the review, taken by the
   executor when the review finishes.
3. **The approval.** Through the same road as `autoReleaseGate`: an approval marker, an audit row
   and the announcement, with the rule as actor. The run's creator and gate authority are checked
   as for `--auto-approve`.
4. **Enabling.** By D1. A launch flag is stored on the run like `AutoApprove`; a config key is
   read from the user's own config at launch and sealed into the run, so a later edit to the file
   by an agent changes nothing for a running run.
5. **When it does not apply.** The gate waits, and its message gains one line naming the reason.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/graph.go` | The gate property and its `Validate()` rules |
| `tools/muxcode/bus/gate_auto_approve.go` | `autoReleaseGate`, `autoApproveDenial`; the new rule beside them |
| `tools/muxcode/bus/graph_exec.go` | Review count line (`reviewCountsRe`), the tree record at review |
| `tools/muxcode/bus/graph_run.go` | The run's flag, `CreateAutoApprovedGraphRun` |
| `tools/muxcode/bus/graph_templates.go` | `55` `ship-gate`; `50` and `57` as D3 and D5 choose |
| `tools/muxcode/cmd/graph.go` | The launch flag, `graph status` |
| `scripts/test-ship-gate-clean-review.sh` | New integration test |
| `docs/agent-bus.md`, `docs/architecture.md`, `CLAUDE.md` | Gate auto-approval, as amended |

### Related

- [MUX-259](../completed/MUX-259-git-step-with-no-proven-outcome-passes-as-success.md) — the `never_auto_approve` holds
- [MUX-245](../completed/MUX-245-a-worker-certifies-its-own-change.md) — the reviewer's verdict outranks the author's
- [MUX-246](./MUX-246-daemon-auto-approves-gates-on-self-approval-runs.md) — the daemon approving gates on self-approval runs
- [MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) — a docs-only review finding; it changes what a "clean" review is
- [MUX-268](../completed/MUX-268-retried-loop-fails-preflight-on-its-own-uncommitted-work.md), [MUX-264](../completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md) — the per-node record of changed paths that D6's allowance needs

## Implementation

### Phase 1: Survey

- [ ] List every `wait_human` gate in every template that precedes a commit, push or merge, and the review node upstream of it
- [ ] Record what changes in the tree between `review` and `ship-gate` in a normal `55` pass
- [ ] Record the user's answers to D1 to D6 here

### Phase 2: The gate property and its test

- [ ] `auto_approve_on` parses, and `Validate()` refuses it on a `never_auto_approve` gate or with no upstream review
- [ ] The executor records the tree at the end of the named review
- [ ] The clean-review test: last review, zero findings as chosen, no later author node, no change outside the allowance
- [ ] Unit tests for each way the test fails, each with the reason it reports
- [ ] `muxcode:control` — a review with one must-fix never satisfies the test

### Phase 3: The approval

- [ ] A satisfied gate is approved through the `autoReleaseGate` road, audited and announced, actor `auto-approve:clean-review`
- [ ] The creator and gate-authority checks are the ones `--auto-approve` uses; an agent-launched run is refused
- [ ] A waiting gate's message names why the rule did not apply
- [ ] Only the gates carrying the property are released

### Phase 4: Enabling and templates

- [ ] The rule is turned on as D1 chooses and sealed into the run at launch
- [ ] `55`'s `ship-gate` carries the property; `50` and `57` change as D3 and D5 choose
- [ ] `muxcode graph status` shows the rule on a run and each gate it approved

### Phase 5: Docs

- [ ] `docs/agent-bus.md`, `docs/architecture.md` and the gate auto-approval line in `CLAUDE.md` (via plan)

### Phase 6: Integration test

- [ ] Create `scripts/test-ship-gate-clean-review.sh`: hermetic, private tmux server, stub roles, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] A stub loop reaches `ship-gate` after a clean review → the gate is approved with no person, an audit row names `auto-approve:clean-review`, and the announcement is sent
- [ ] A review with a must-fix, then a fix and a clean review → approved or waiting as D4 chooses
- [ ] A file changed after the clean review, outside the allowance → the gate waits and its message says so
- [ ] A review reply with no count line → the gate waits
- [ ] The same run launched by an agent, or with the rule off → the gate waits
- [ ] Negative control: a `never_auto_approve` gate in the same run is not approved
- [ ] Negative control: another ordinary gate in the same run, without the property, is not approved
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] In a real `55` run, a defect with a clean review ships with no approval typed, and the audit row is present

## Status

Backlog
