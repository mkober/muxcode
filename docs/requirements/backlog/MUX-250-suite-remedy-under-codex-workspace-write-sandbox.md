# MUX-250: Make the Suite Pass Under Codex's Opt-In Workspace-Write Sandbox

**Tracking:** [mkober/muxcode#289](https://github.com/mkober/muxcode/issues/289)

**Split from:** [MUX-247](../completed/MUX-247-bus-suite-fails-under-codex-workspace-write-sandbox.md) on
2026-11-30. MUX-247 keeps the diagnosis — reproduce the failure and record the cause per test.
This spec holds the remedy, which waits on two decisions that are the user's.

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

## Decisions

### Open — the user's, after MUX-247's Phase 1

Carried over from MUX-247 unchanged.

| # | Question | What bears on it |
|---|----------|------------------|
| 1 | **Skip with a reason, or fix the fixtures?** | Skipping under a detected sandbox makes the suite green and says why, but stops testing cancel, reap and exec-lock behaviour for that user. Fixing means each fixture works without what the sandbox refuses — possible only if the refused operation is incidental to the fixture, which MUX-247's Phase 1 establishes per test. It may be both: fix what can be fixed, skip the rest by name |
| 2 | **How is the sandbox detected, if tests skip?** | An environment marker Codex sets, a probe of the refused operation, or the muxcode variable itself. A probe is the only one that cannot go stale |

Phase 1 is not started until these are recorded here.

## Requirements

### Acceptance criteria

- [ ] Under `MUXCODE_CODEX_SANDBOX=workspace-write`, a full `./test.sh` run by a Codex agent with the
      test role's launch flags exits 0
- [ ] No test is silently dropped: a test that does not run under the sandbox is reported as skipped
      with a reason naming the sandbox, and the suite summary shows the count
- [ ] **Negative control:** on the default, unsandboxed road every one of the 27 still runs and
      passes — none is skipped there
- [ ] **Negative control:** a genuine failure in one of those tests still fails the suite under the
      sandbox — the remedy must not turn a real failure into a skip
- [ ] `docs/configuration.md` states, beside `MUXCODE_CODEX_SANDBOX`, what the suite does under the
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

- [ ] Record the user's answers to open Decisions 1 and 2 in this spec and rewrite this phase's
      remaining steps to them
- [ ] Apply the remedy to each group from MUX-247 Phase 1's table
- [ ] A test skipped under the sandbox names the sandbox in its skip reason; `./test.sh`'s summary
      counts skips
- [ ] Negative controls: unsandboxed, none of the 27 is skipped; under the sandbox a forced real
      failure in one of them still fails

### Phase 2: Docs

- [ ] `docs/configuration.md`: beside `MUXCODE_CODEX_SANDBOX`, what the suite does under the opt-in
      and which tests it does not run there

### Phase 3: Integration test

Added to `scripts/test-codex-sandbox-suite.sh`, beside MUX-247's reproduction sections.

- [ ] Test: the sandboxed run exits 0 and its summary names the skipped tests and the reason
- [ ] **Negative control:** the same run with a forced failure in one of the 27 exits 1
- [ ] **Negative control:** an unsandboxed run of the same tree skips none of them
- [ ] A hermetic section that needs no Codex: the detection and skip logic against a stubbed sandbox
      signal, so the script proves something on a machine without Codex
- [ ] Coverage floor raised for these; run the script and record the counts here

## Out of scope

- Changing what Codex's sandbox permits.
- Making the sandbox the default again.
- The diagnosis itself — MUX-247.

## Status

**Backlog — parked at filing 2026-11-30 by plan, not on a user decision.** 0/15, not started.

Parked under the user's rule of 2026-11-13: a spec whose phases hold a design decision nobody has
recorded is not worked unattended. Decisions 1 and 2 are the user's, and Phase 1 cannot start
without them. MUX-247's cause-per-test table, which they read, was recorded 2026-11-30.

**To unpark:** answer Decisions 1 and 2; plan records the answers and rewrites Phase 1 to them.
