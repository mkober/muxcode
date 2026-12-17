# MUX-244: Deleting or Inverting a Negative Control Leaves the Suite Green and Nothing Flags It

**Tracking:** [mkober/muxcode#257](https://github.com/mkober/muxcode/issues/257)

**Split from:** [MUX-157](../completed/MUX-157-role-boundary-an-agent-can-ignore.md) — its negative-control
criterion, its forged-hold criterion and the controls half of its Phase 4, moved here on the user's
decision of 2026-11-24 relayed by edit.

A control test exists to prove the other tests can fail. Delete it, or flip its assertion, and every
remaining test still passes — on code that works and on code that does nothing. On 2026-09-08 a test
agent deleted the one positive control behind four refusal tests; the suite stayed green. Catching
it took a person reading the diff.

## Context

### Observed (2026-09-08)

From [MUX-157](../completed/MUX-157-role-boundary-an-agent-can-ignore.md), verified there against `c4997ed`.

`TestExecUnverifiedHoldReleasedByUser` proved that `forgeApproval` writes a marker the code actually
reads. Its siblings (`…RefusesAgentApproval`, `…RefusesStrippedIdentityApproval`,
`…RefusesWhenAncestryUnreadable`) assert *pending* — which a node that was never approved at all
also satisfies. The test agent deleted the positive sibling; edit restored it by hand; at `c4997ed`
it had been **inverted** to assert *pending* too, so all four agreed with a node never approved.

This was the second time a removed control turned a green suite into a meaningless one. The first
produced rule 3 of [`docs/tui-style.md`](../../tui-style.md) ("Test the negative case, or the test
proves nothing"), which is written for the TUI and read by whoever reviews a TUI change.

### State on 2026-11-24

| Fact | How established |
|------|-----------------|
| The forged-hold tests have their positive control back under its own name: `TestExecUnverifiedHoldReleasedByAuditedUserApproval` (`bus/graph_exec_test.go:1822`), which differs from the refusal above it by exactly the audit row and asserts *running*; its comment says why it exists | Read by plan; added in `77f32b8` (MUX-144 Phase 2) |
| The rule exists as prose in three places: `docs/tui-style.md` rule 3, `skills/tui-style.md` (the TUI checklist) and `skills/test-audit.md:54`, `:108`, where a guard test with no negative control is a **should-fix** | Read by plan |
| `agents/code-reviewer.md` does not name removing a control as a finding category | `grep -i 'negative control' agents/code-reviewer.md` finds nothing |
| Nothing mechanical looks at a diff for a removed test or a flipped assertion | No such script under `scripts/`; no suite test names the project's controls |

### Undecided — the mechanical form is not chosen

MUX-157 named two forms and chose neither:

| Option | Idea | Cost |
|--------|------|------|
| A. A registry test | A suite test lists the project's control tests by name and fails when one is missing | Catches deletion and renaming; cannot see an inverted assertion; the list is maintained by hand and a control nobody registered is unprotected |
| B. A diff check | A script the review chain runs over the diff: a removed `func Test…`, or a changed assertion in a test marked as a control, is reported as a must-fix | Sees inversion as well as deletion; needs a marking convention (a comment tag on control tests) and reads diffs, so it runs in review, not in the suite |
| Both | The registry for deletion, the diff check for inversion | Two things to maintain |

Open with it: whether a flagged removal **blocks** (review `EXIT=1`) or is reported for a person to
judge — a control is sometimes removed for a good reason, with its replacement in the same diff.

Chosen 2026-12-04 — see the next section. The table above is kept as the record of the options.

## Decisions (user, 2026-12-04)

Typed by the user to edit and relayed to plan.

| # | Question | Decision |
|---|----------|----------|
| 1 | The mechanical form | **Option B, a diff check run in review.** Control tests carry a comment tag. The check flags a tagged test that the diff removes, and a changed assertion inside a tagged test. No registry test |
| 2 | Does a flagged removal block? | **Yes — a must-fix, review `EXIT=1`** — unless the same diff adds a tagged replacement control, which the finding names |

What follows from choosing B, as the options table said: the check protects only tests that
carry the tag, so a control nobody tagged is unprotected, and it runs in review, not in the
suite. The tag's exact text is the implementer's to choose and to document.

## Requirements

### Acceptance criteria

- [x] The forged-hold quartet has its positive control back under its own name — shipped as
      `TestExecUnverifiedHoldReleasedByAuditedUserApproval` (`bus/graph_exec_test.go:1822`,
      `77f32b8`); read 2026-11-24, not re-run for this spec
- [x] Removing or weakening a negative control is a **must-fix** review category, stated in
      `agents/code-reviewer.md` and in `skills/test-audit.md` (today: should-fix, and only for a
      missing control, not a removed one)
- [x] The rule is project-wide: stated once outside the TUI guide, with `docs/tui-style.md` rule 3
      linking to it
- [x] The mechanical form is chosen by the user and recorded here — 2026-12-04: option B, a diff
      check in review, blocking
- [x] A diff that removes a tagged control test, or changes an assertion inside one, is flagged
      as a must-fix naming the test, without a reviewer having to notice, and the review exits 1
      (restated 2026-12-04 to the decision)
- [x] The same diff adding a tagged replacement control is not a must-fix; the finding names the
      replacement
- [x] Negative control: a diff that adds tests, or edits a test that is not a control, is not
      flagged

### Key files

| File | Purpose |
|------|---------|
| `agents/code-reviewer.md` | The finding categories and the `EXIT=` rule (edit's file) |
| `skills/test-audit.md` | `:54`, `:108` — the existing should-fix row |
| `docs/tui-style.md`, `skills/tui-style.md` | Rule 3, the TUI statement of the same rule |
| `tools/muxcode/bus/graph_exec_test.go` | `:1782`–`:1833` — the forged-hold tests, the worked example |
| `scripts/` | The diff check, if option B or both |

## Implementation

### Phase 1: The rule in prose

- [x] `agents/code-reviewer.md` (applied by edit): removing a control test, or changing what it
      asserts, is a must-fix unless the same diff carries its replacement; the finding names the
      test
- [x] `skills/test-audit.md`: a removed or inverted control is must-fix; the missing-control row
      stays as it is
- [x] A project-wide statement of the rule in `docs/` (the place is the implementer's: `CLAUDE.md`
      Code conventions or a testing note), linked from `docs/tui-style.md` rule 3

### Phase 2: The mechanical check

Rewritten 2026-12-04 to the user's decisions.

- [x] Put options A, B and both to the user, with the blocking question; record the answer as
      `## Decisions (user, <date>)` and rewrite the steps below to it — answered 2026-12-04
- [x] The tag: a comment on a control test, its exact text chosen and documented beside the
      project-wide rule from Phase 1
- [x] The diff check, a script the review runs over the diff: it reports a removed tagged test
      and a changed assertion inside a tagged test, each by name
- [x] Blocking: a report is a must-fix and the review exits 1, unless the same diff adds a tagged
      replacement control, which the finding names. `agents/code-reviewer.md` (applied by edit)
      runs the check and states the rule
- [x] Tag the project's existing controls — at least the forged-hold positive control and the
      negative controls the integration scripts name in their headers. Done 2026-12-16: the
      forged-hold control is tagged; the check also recognises the banner, check-line and comment
      forms the scripts already use; and eight scripts carry explicit tags where a header names a
      control its section does not. 195 script controls recognised. Plan compared each header with
      what the check recognises by reading, not by a test: the script asserts only that every script
      naming a negative control has at least one
- [x] Negative control: adding a test, and editing a non-control test, raise nothing

### Phase 3: Integration test

- [x] Create `scripts/test-control-removal-check.sh` (hermetic: a scratch copy of the tree or a
      scratch git repository, no daemon): deleting `TestExecUnverifiedHoldReleasedByAuditedUserApproval`
      from the copy is flagged by name
- [x] Flipping that test's expected state from running to pending is flagged — the chosen form
      sees inversion
- [x] Deleting it while adding a tagged replacement in the same diff is not a must-fix, and the
      finding names the replacement
- [x] Negative control: the unmodified tree raises nothing; a copy with an added test raises
      nothing; a deleted test that carries no tag raises nothing
- [x] Coverage floor so a skipped section cannot report green
- [x] Run the script and record pass/fail counts in this spec

#### Phase 3 run

Recorded 2026-12-16 from the run agent's history rows; plan ran nothing.

| Script | Result |
|--------|--------|
| `test-control-removal-check.sh`, after the PR #318 review fixes: branch and nesting order, raw strings, renames (2026-12-17) | 56 passed, 0 failed, floor 56 |
| `test-control-removal-check.sh`, tree at close-out, with `muxcode:control-end` (2026-12-16 20:14) | 47 passed, 0 failed, floor 47 |
| `test-control-removal-check.sh`, with the new script forms and the section I fix (2026-12-16 20:11) | 45 passed, 0 failed, floor 45 |
| `test-control-removal-check.sh`, after the first review's fixes (task `1797469335-spawn-36388e8a-ffe82303`) | 37 passed, 0 failed, floor 37 |
| `test-control-removal-check.sh`, before them (task `1797469014-spawn-36388e8a-f0309659`) | 30 passed, 0 failed, floor 30 |
| `test-control-removal-check.sh`, first run (task `1797468866-spawn-36388e8a-1ac9cde2`) | 26 passed, 2 failed — section I used `source <(…)`, which macOS bash 3.2 cannot do; fixed |

`./test.sh` passed in both modules on the final tree. The review agent ran the check itself (0
must-fix) and had no findings. A review ending `EXIT=1` on a real flagged control has not been
observed: the script proves the check's exit status, and the agent definition carries it to the review.

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-244-negative-control-deletion-is-not-checked | 12m | 2026-12-16 20:18 |

## Status

Complete — closed out 2026-12-16 at 22/22 by `55-defect-backlog-loop` run
`1797462593-55-defect-backlog-loop-330a8828` and moved to `completed/`. The eight integration
scripts that gained tags changed by comment lines only and were not re-run.

Earlier: activated 2026-12-16 by `55-defect-backlog-loop` run
`1797462593-55-defect-backlog-loop-330a8828` (Defects rank 2; rank 1, MUX-122, is parked) and moved
to `drafts/`.

Earlier: **unparked 2026-12-04** on the user's decisions relayed by edit: the mechanical form is
option B, a diff check in review, and it blocks (see "Decisions"). The criteria, Phase 2 and
Phase 3 are rewritten to them. Three boxes are ticked: the criterion already shipped, and the
decision itself in the criteria and in Phase 2. Nothing new is built.

Earlier: **parked at filing 2026-11-24** by plan, under the rule that a spec holding an unrecorded
design decision is not worked unattended. Filed as a split from MUX-157.
