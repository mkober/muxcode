# MUX-250: Make the Suite Pass Under Codex's Opt-In Workspace-Write Sandbox

**Tracking:** [mkober/muxcode#289](https://github.com/mkober/muxcode/issues/289)

**Split from:** [MUX-247](../completed/MUX-247-bus-suite-fails-under-codex-workspace-write-sandbox.md) on
2026-11-30. MUX-247 keeps the diagnosis — reproduce the failure and record the cause per test.
This spec holds the remedy. It waited on two decisions that were the user's; both were made on
2026-12-04.

With `MUXCODE_CODEX_SANDBOX=workspace-write`, a full `./test.sh` run by a Codex test agent exits
1: 27 tests fail, all in `tools/muxcode/bus`, and nothing in the output names the sandbox. The
same tree passes unsandboxed. MUX-247 establishes why each test fails; nothing yet makes the
sandboxed run green or says what it leaves untested.

## Context

- The failure, its evidence and its blast radius are in
  [MUX-247](../completed/MUX-247-bus-suite-fails-under-codex-workspace-write-sandbox.md). Only a user who
  sets `MUXCODE_CODEX_SANDBOX=workspace-write` (or the per-role variable) for the test role is
  affected; for that user every `./test.sh` from the Codex test agent fails, whatever the change.
- This spec's steps read MUX-247 Phase 1's table: the operation the sandbox refused per test,
  and whether each fixture needs that operation or uses it incidentally. Until that table exists
  the remedy cannot be chosen per group.
- **What MUX-247 found (2026-11-30).** One cause covers all 27: the sandbox refuses reads of the
  process table (`ps`, `pgrep`). In 24 tests the read is `BusActorVerified`'s, which leaves the
  run's creator and the cancelling actor unknown, so the cancel is refused; in 3 it is the
  fixture's own setup probe. In both groups the read is incidental to what the test exercises.
- **The 27 need a run with no role set.** Measured live 2026-11-30: with `AGENT_ROLE=test`, as
  muxcode launches the test agent, only the 3 fixture-probe tests fail — `BusActorVerified`
  believes a set role without reading the process table. So for the test agent this spec's scope
  is those three probes; the 24 matter for a sandboxed run with no role, such as `codex exec`
  called directly. The "27" in this spec's summary, criteria and steps is the no-role count.
- **Two observations from that work, context only — the decisions below stay the user's.** The
  24 could pin the process table as the actor tests already do (`pinProcessTable`), and the 3
  could check their setup without reading the process table; either would need no skip.
- **How this spec came to exist.** The split was edit's call on 2026-11-30, not a user decision,
  made so MUX-247 could close on its Phase 1 after the user asked for Phase 1 to be run and
  shipped. Flagged for the user.

## Decisions (user, 2026-12-04)

Typed by the user to edit and relayed to plan.

| # | Question | Decision |
|---|----------|----------|
| 1 | Skip with a reason, or fix the fixtures? | **Both.** Fix each fixture where the refused operation is incidental to what the test exercises. Skip the rest by name, with the sandbox as the reason. `./test.sh`'s summary counts the skips |
| 2 | How is the sandbox detected, if tests skip? | **A probe of the refused operation** (for example `ps`). Not an environment marker, and not `MUXCODE_CODEX_SANDBOX` |

**What this means for the 27.** MUX-247 recorded the refused read as incidental in all of them —
`BusActorVerified`'s in 24, the fixture's own setup probe in 3. On that record every one is a
fix, and the skip road may end up with no test on it. It is built all the same, as decided: a
test whose fixture turns out to need the refused operation is skipped by name, and the probe,
the skip reason and the summary count are exercised against a stubbed signal either way. Phase 1
records how many were fixed and how many skipped.

### As first asked — answered above

Carried over from MUX-247 unchanged; kept as the record of what bore on each question.

| # | Question | What bears on it |
|---|----------|------------------|
| 1 | **Skip with a reason, or fix the fixtures?** | Skipping under a detected sandbox makes the suite green and says why, but stops testing cancel, reap and exec-lock behaviour for that user. Fixing means each fixture works without what the sandbox refuses — possible only if the refused operation is incidental to the fixture, which MUX-247's Phase 1 establishes per test. It may be both: fix what can be fixed, skip the rest by name |
| 2 | **How is the sandbox detected, if tests skip?** | An environment marker Codex sets, a probe of the refused operation, or the muxcode variable itself. A probe is the only one that cannot go stale |

Both were recorded 2026-12-04, so Phase 1 can start.

## Requirements

### Acceptance criteria

- [x] Under `MUXCODE_CODEX_SANDBOX=workspace-write`, a full `./test.sh` run by a Codex agent with the
      test role's launch flags exits 0
- [x] A fixture whose refused operation is incidental is fixed, so its test runs and passes under
      the sandbox rather than being skipped
- [x] No test is silently dropped: a test that does not run under the sandbox is reported as skipped
      with a reason naming the sandbox, and the suite summary shows the count
- [x] The sandbox is detected by probing the refused operation, never by an environment marker or
      `MUXCODE_CODEX_SANDBOX`: with that variable set and the probe succeeding, nothing is skipped
- [x] **Negative control:** on the default, unsandboxed road every one of the 27 still runs and
      passes — none is skipped there
- [x] **Negative control:** a genuine failure in one of those tests still fails the suite under the
      sandbox — the remedy must not turn a real failure into a skip
- [x] `docs/configuration.md` states, beside `MUXCODE_CODEX_SANDBOX`, what the suite does under the
      opt-in

### Key files

| File | Relevance |
|------|-----------|
| `tools/muxcode/bus/*_test.go` | The 27 tests — `TestCancel*`, the cleanup and reap tests, the three `TestExec*` |
| `tools/muxcode/bus/provider_codex.go` | `codexSandboxMode`, `codexSandboxArgs` — what the opt-in launches with |
| `test.sh` | The summary that must show skips |
| `docs/configuration.md` | The `MUXCODE_CODEX_SANDBOX` entry |
| `scripts/test-codex-sandbox-suite.sh` | Created by MUX-247 for the reproduction; extended here |

## Implementation

### Phase 1: Remedy, per the decisions

Rewritten 2026-12-04 to the user's decisions.

- [x] Record the user's answers to open Decisions 1 and 2 in this spec and rewrite this phase's
      remaining steps to them — recorded 2026-12-04
- [x] Fix the 24 tests whose refused read is `BusActorVerified`'s, so they need no process-table
      read (MUX-247 observed that `pinProcessTable` does this for the actor tests)
- [x] Fix the 3 tests whose refused read is the fixture's own setup probe
- [x] The probe: one helper that attempts the refused operation and reports whether the sandbox
      refused it; it reads no environment variable
- [x] A test whose fixture needs the refused operation skips by name under a refusing probe, with
      the sandbox in its skip reason; record here which tests, if any, end up on this road
- [x] `./test.sh`'s summary counts skips
- [x] Negative controls: unsandboxed, none of the 27 is skipped; under the sandbox a forced real
      failure in one of them still fails; with `MUXCODE_CODEX_SANDBOX` set and the probe
      succeeding, none is skipped

### Phase 2: Docs

- [x] `docs/configuration.md`: beside `MUXCODE_CODEX_SANDBOX`, what the suite does under the opt-in
      and which tests it does not run there

### Phase 3: Integration test

Added to `scripts/test-codex-sandbox-suite.sh`, beside MUX-247's reproduction sections.

- [x] Test: the sandboxed run exits 0; the fixed tests ran and passed there, and its summary names
      any skipped test with the reason and shows the skip count
- [x] **Negative control:** the same run with a forced failure in one of the 27 exits 1
- [x] **Negative control:** an unsandboxed run of the same tree skips none of them
- [x] A hermetic section that needs no Codex: the probe and the skip logic against a stubbed
      refusal of the probed operation, so the script proves something on a machine without Codex —
      a refusing probe skips with the sandbox named, and the summary counts it
- [x] **Negative control**, in that section: with `MUXCODE_CODEX_SANDBOX=workspace-write` set and
      the probe succeeding, nothing is skipped — the variable is not the signal
- [x] Coverage floor raised for these; run the script and record the counts here

#### Phase 3 run

`bash scripts/test-codex-sandbox-suite.sh --live`, recorded 2026-12-17 from the run agent's 13:56 reply
(task `1797533198-spawn-36388e8a-dcab3d68`); plan ran nothing. codex-cli 0.162.1, HEAD 7c7e502 plus this
spec's uncommitted changes. Exit 0: 24 passed, 0 failed (floor 24), 3 kept, 16 live.

The review then found that case 3's scratch tree could not be built from a clean checkout and missed
staged changes. It is now built by `snapshot_tree`, with two hermetic checks (floor 26):

| Reply | Run | Result |
|-------|-----|--------|
| 14:11 (task `1797534074-spawn-36388e8a-30af76bf`) | `--live` | Exit 1: all 16 live checks passed, but 25 of 26 hermetic ones — the snapshot of a dirty tree failed |
| 14:11 (task `1797534677-spawn-36388e8a-30e725d1`) | hermetic, after the fix to `snapshot_tree` | Exit 0: 26 passed, 0 failed (floor 26), 3 kept |

**Final live run**, on the script as first shipped: `--live`, 14:21 reply (task
`1797534723-spawn-36388e8a-179417c7`), exit 0: 26 passed, 0 failed (floor 26), 3 kept, 16 live. The live
cases below gave the same results in it.

**After the PR #320 review**: `test.sh` gives each skipped subtest its own logged reason; before, a subtest
whose `--- SKIP` line `go test -v` printed after its parent lost it. Hermetic run, 14:49 (task
`1797536950-spawn-36388e8a-a69f035c`), exit 0: 27 passed, 0 failed (floor 27), 3 kept. The live section
was not re-run for this change.

`scripts/test-test-sh-coverage.sh`, 13:46, after the `test.sh` changes: 38 passed, 0 failed (floor 38).

| Live case | Result |
|-----------|--------|
| 1 — sandboxed, `AGENT_ROLE` unset | Exit 0, no failure; all 27 ran and passed; `TestPsListRunnerListsThisProcess` skipped, counted and named in the summary with the sandbox |
| 2 — sandboxed, `AGENT_ROLE=test` | The same |
| 3 — sandboxed, scratch clone, `TestExecCancelMidRun`'s assertion inverted | Exit 1; that test is the only failure, not skipped, and the summary names it |
| Control — unsandboxed | Exit 0; none of the 27 skipped; the probe test ran and passed; 5090 tests, as many as case 1, none cached |

Fixed: 27. On the skip road: one, `TestPsListRunnerListsThisProcess`, a new test of the production
`ps` reader, not one of the 27.

Earlier live runs the same day:

| Reply | Result |
|-------|--------|
| First | Case 1 failed: codex appended the prompt sentence's full stop to the command (the worker's account). The prompt now puts the command on its own line |
| 13:16 | Exit 0: 23 passed (floor 23), 13 live, before case 3 existed |
| 13:24, 13:35, 13:45 | Exit 1, one failure each, while case 3 was being built: first its clone could not be made, because `tar` met the spec file this loop had moved |

**Found and fixed here.** `test.sh`'s `failure_details` cleared the failing tests it had collected on any
`ok` line, so another package's `ok` before the failing package's `FAIL` line left `FAIL bus` naming no
test, which broke MUX-215's contract. The reset is removed and a hermetic check covers it.

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-250-suite-remedy-under-codex-workspace-write-sandbox | 11m | 2026-12-17 14:26 |

## Out of scope

- Changing what Codex's sandbox permits.
- Making the sandbox the default again.
- The diagnosis itself — MUX-247.

## Status

Complete — closed out 2026-12-17 at 21/21 by `55-defect-backlog-loop` run
`1797462593-55-defect-backlog-loop-330a8828` and moved to `completed/`.

Earlier: activated 2026-12-17 by the same run (Defects rank 2; rank 1, MUX-122, is parked) and moved
to `drafts/`.

Earlier: **unparked 2026-12-04** on the user's decisions relayed by edit: fix the fixtures where
the refused operation is incidental and skip the rest by name, with the sandbox detected by a
probe (see "Decisions"). The criteria and Phases 1 and 3 are rewritten to them. Nothing is built:
the one ticked box is the recording of the decisions.

Earlier: **parked at filing 2026-11-30 by plan, not on a user decision**, under the user's rule of
2026-11-13 that a spec whose phases hold a design decision nobody has recorded is not worked
unattended. MUX-247's cause-per-test table, which the decisions read, was recorded 2026-11-30.
