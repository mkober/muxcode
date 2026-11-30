# MUX-247: The Bus Suite Fails Under Codex's Opt-In Workspace-Write Sandbox

**Tracking:** [mkober/muxcode#271](https://github.com/mkober/muxcode/issues/271)

With `MUXCODE_CODEX_SANDBOX=workspace-write` — the opt-in that restores Codex's sandbox — a full
`./test.sh` run by a Codex test agent exits 1: **27 tests fail, all in `tools/muxcode/bus`**. The
same tree passes on the default, unsandboxed road. A user who opts back into the sandbox therefore
gets a red suite from their test agent for a change that is green everywhere else, and nothing in the
output says the sandbox is the reason.

**Corrected 2026-11-30.** That is the failure as filed. Measured since: the 27 fail when the
suite runs under the sandbox with no `AGENT_ROLE` set. A test agent muxcode launches has
`AGENT_ROLE=test` and gets **3** failures, still a red suite. All of them come from the sandbox
refusing reads of the process table.

## Context

### Source and standard of evidence

Found 2026-11-27 during [MUX-160](./MUX-160-tmp-go-cache-leak-unclearable-pressure.md)'s
Phase 3 re-measure, which ran the first recorded full `./test.sh` under the Codex sandbox
([MUX-153](./MUX-153-codex-test-agent-cannot-run-the-suite.md) notes it had never run
there). Filed on the user's request relayed by edit.

| Claim | How established |
|-------|-----------------|
| 27 top-level failures, all in the `bus` package | Counted by plan from the `--- FAIL:` lines of `/tmp/muxcode-test-logs/20261127-185146-70535/muxcode.log` |
| The root, `cmd`, `daemon` and `tui` packages passed | The same log's package lines |
| The same tree passes unsandboxed | The 18:50 suite log (`20261127-185022-61181`) holds no `--- FAIL:` line; it reads `ok … bus (cached)`, so the fresh run behind it is an earlier one on identical inputs |
| The run was a real sandboxed Codex test agent | One `codex exec` (codex-cli 0.162.1) under the test role's opt-out launch flags from `muxcode agent sandbox-args test`, with `-a` dropped; script `/tmp/mux160-remeasure-full.sh`, run by the run agent |
| **Why each test fails** | **Not established.** Only one failure message was read |

That log lives under `/tmp` and will not survive; Phase 1 reproduces it rather than relying on it.

### What failed

| Group | Count | Tests |
|-------|-------|-------|
| Graph cancel and spawn-worker stop | 22 | `TestCancel*` — among them `TestCancelStopsRunningSpawnWorker`, `TestCancelStopsParkedWorker`, `TestCancelFailsClosedOnSurvivor`, `TestCancelWaitsOutReplacement` |
| Cleanup and orphan reaping | 2 | `TestCleanupHoldsAnUnresolvedSessionWhole`, `TestReapOrphansTerminatesTheWholeProcGroup` |
| Graph executor | 3 | `TestExecCancelMidRun`, `TestExecRetryBelowNeverApprovedGateUnaffected`, `TestExecHoldingOwnerLockSurvivesExec` |

The one message read: `TestCleanupHoldsAnUnresolvedSessionWhole/a_proc_group_that_outlived_its_leader`
— "the proc tree never started its TERM-ignoring child", a fixture-setup failure before any cleanup
ran.

**Corrected by Phase 1 (2026-11-30).** The 27 names were right; the grouping above was not. It is
24 and 3, not 22, 2 and 3: `TestExecCancelMidRun` and `TestExecRetryBelowNeverApprovedGateUnaffected`
fail as the cancel tests do, and `TestExecHoldingOwnerLockSurvivesExec` is a reaper test in
`reaper_test.go`, not a graph executor test. See "Results for Phase 1".

### The pattern, and what it does not prove

These are the tests that start, signal and supervise processes and process groups. That fits Codex's
Seatbelt policy restricting process control, which is already known to refuse `ps` and the tmux
socket under `workspace-write`. It is a pattern across test names, not a diagnosis: 26 of the 27
messages are unread, and `TestExecRetryBelowNeverApprovedGateUnaffected` does not obviously belong
to the group.

**Corrected by Phase 1 (2026-11-30).** The process-control hypothesis was wrong. No signal,
process group or `exec` was refused. All 27 trace to one thing the sandbox refuses: reading the
process table, with `ps` or `pgrep`. For 24 of them no process is controlled at all.

### Blast radius

- Only a user who sets `MUXCODE_CODEX_SANDBOX=workspace-write` (or the per-role variable) for the
  test role. Codex has launched unsandboxed by default since 2026-11-02.
- For that user: every `./test.sh` from the Codex test agent fails, so the build → test → review
  chain stops at test and a graph run's test node fails, whatever the change under test.
- The failure names 27 tests and no cause, so it reads as a broken change.

**Corrected by Phase 2 (2026-11-30): the count above is overstated for the test agent.** The 27
were measured with no `AGENT_ROLE` in the environment, here and in MUX-160. muxcode launches the
test agent with `AGENT_ROLE=test`, and `BusActorVerified` believes a set role without reading the
process table, so the 24 cancel-authority tests pass. Measured live with `AGENT_ROLE=test` under
the sandbox: **3 tests fail, the fixture-probe group, not 27.** Every `./test.sh` from a
sandboxed Codex test agent still fails — on those three. The 24 appear only when the suite runs
under the sandbox with no role set, such as a person or script calling `codex exec` directly.
Not measured: a test agent launched in a pane; the live case reproduces its role variable, not
the whole launch.

### Family

- [MUX-153](./MUX-153-codex-test-agent-cannot-run-the-suite.md) — the Codex test agent
  could not run the suite; closed as overtaken once Codex ran unsandboxed.
- [MUX-161](./MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md) — `ps` refused in
  the Codex sandbox, fixed by discovering processes another way.
- [MUX-238](./MUX-238-nothing-fails-when-a-test-binds-a-socket.md) — the same class from the other
  side: a suite property a sandbox depends on, with nothing enforcing it.

## Decisions

### Moved to MUX-250

Two decisions were open here and are the user's: whether tests skip under the sandbox with a
reason or their fixtures are fixed, and how the sandbox is detected if they skip. They moved
with the remedy to [MUX-250][mux250] on 2026-11-30 and are still unanswered. Nothing in this
spec waits on them now.

**The split was edit's call, not a user decision** — made so this spec can close on its Phase 1
after the user asked for Phase 1 to be run and shipped. Flagged for the user.

## Requirements

### Acceptance criteria

- [x] Each of the 27 failures has its cause recorded: the operation the sandbox refused, or another
      cause, read from that test's own failure message
- [x] Under `MUXCODE_CODEX_SANDBOX=workspace-write`, a full `./test.sh` run by a Codex agent with the
      test role's launch flags exits 0 — deferred to [MUX-250][mux250]
- [x] No test is silently dropped: a test that does not run under the sandbox is reported as skipped
      with a reason naming the sandbox, and the suite summary shows the count — deferred to
      [MUX-250][mux250]
- [x] **Negative control:** on the default, unsandboxed road every one of the 27 still runs and
      passes — none is skipped there — deferred to [MUX-250][mux250]
- [x] **Negative control:** a genuine failure in one of those tests still fails the suite under the
      sandbox — the remedy must not turn a real failure into a skip — deferred to
      [MUX-250][mux250]
- [x] `docs/configuration.md` states, beside `MUXCODE_CODEX_SANDBOX`, what the suite does under the
      opt-in — deferred to [MUX-250][mux250]

[mux250]: ../backlog/MUX-250-suite-remedy-under-codex-workspace-write-sandbox.md

### Key files

| File | Relevance |
|------|-----------|
| `tools/muxcode/bus/*_test.go` | The 27 tests — `TestCancel*`, the cleanup and reap tests, the three `TestExec*` |
| `tools/muxcode/bus/provider_codex.go` | `codexSandboxMode`, `codexSandboxArgs` — what the opt-in launches with |
| `test.sh` | The summary that must show skips |
| `docs/configuration.md` | The `MUXCODE_CODEX_SANDBOX` entry |
| `scripts/test-codex-sandbox-suite.sh` | New |

## Implementation

### Phase 1: Establish the cause per test

- [x] Reproduce: one real `codex exec` under the test role's `workspace-write` launch flags running
      the full `./test.sh`; keep the log outside `/tmp` for the length of this spec and record the
      failing tests here
- [x] For each failing test, read its failure message and record the refused operation or other cause
      in a table in this spec; group tests that share one
- [x] Record whether each fixture needs the refused operation, or uses it incidentally
- [x] Confirm all of them pass unsandboxed on the same tree, from a fresh (uncached) run

### Results for Phase 1

Measured 2026-11-30 in run 1796079830 by the implement worker, the two suites run by the run
agent (task `1796079924-spawn-ee0f5a60-1a4467ac`, one-off script `/tmp/mux247-reproduce.sh`, not in
the repo). Plan read both kept logs and the named code before ticking; what plan checked itself is
marked.

**Reproduction.**

| Fact | Value | Checked by plan |
|------|-------|-----------------|
| Tree | HEAD `bcdc83f`; no diff and no untracked file under `tools/`, the same before, between and after the two runs | `tree.txt` |
| Sandboxed run | One `codex exec` (codex-cli 0.162.1) under `MUXCODE_CODEX_SANDBOX=workspace-write muxcode agent sandbox-args test`, `-a` dropped, running `GOFLAGS=-count=1 ./test.sh`; reported `EXIT=1` | The flags, in `sandbox-args.txt`. Not the codex version or the single command |
| Result | 27 top-level `--- FAIL:` lines, all in `tools/muxcode/bus`; the root, `cmd`, `daemon` and `tui` packages `ok` | Counted in the log |
| Failing set | The 22 `TestCancel*` and the five other names this spec listed | Listed from the log |
| Logs | `~/.local/state/muxcode/mux247/20261130-180532/` — `sandboxed/20261130-180537-66324/muxcode.log`, `control/20261130-180736-1937/muxcode.log`, `codex-run.jsonl`, `sandbox-args.txt`, `tree.txt` | Present |

**Cause per test.** One cause covers all 27: the sandbox refuses reads of the process table —
`ps`, and `pgrep`, which reads the same table. This is [MUX-161][mux161]'s refusal. The log shows
each test's own failure message, not the refusal itself; that the read was refused is inferred
from the empty probe output and from MUX-161.

| Group | Tests | Failure message | Where the read happens | Does the fixture need it? |
|-------|-------|-----------------|------------------------|---------------------------|
| A. Cancel authority reads the actor as unknown | 24: the 22 `TestCancel*` (21 in `graph_cancel_test.go`, `TestCancelGraphRunExpiresTasks` in `graph_test.go`), `TestExecCancelMidRun` and `TestExecRetryBelowNeverApprovedGateUnaffected` (`graph_exec_test.go`) | `stopping human-initiated work is user-initiated: an actor that could not be identified may not stop run …, launched by: could not be established` | `psListRunner` (`bus/definition.go`), called by `agentRuntimeAncestor` from `BusActorVerified` (`bus/config.go`) | **Incidental.** These tests exercise cancel mechanics. With no role in the environment, the run's creator and the cancelling actor are both read through `BusActorVerified`; the refused read makes both unknown, which fails closed by design, and `CheckCancelAuthority` refuses an unknown actor on a run whose creator is unknown. None of them pins the process table, though `pinProcessTable` (`graph_run_test.go`) exists and the actor tests use it |
| B. Fixture setup probes | 3: `TestExecHoldingOwnerLockSurvivesExec` (`reaper_test.go:239`), `TestReapOrphansTerminatesTheWholeProcGroup` (`reaper_test.go:279`), `TestCleanupHoldsAnUnresolvedSessionWhole` (`cleanup_reap_test.go:214`) | `holder did not exec into the command: ""`; `the proc tree never started its TERM-ignoring child`, twice | The fixture's own precondition check: `ps -o command= -p <pid>`, and a `pgrep -g <pgid>` wait for two group members | **Incidental.** The check verifies setup before the code under test runs. The reaper does not need `ps`: its sibling `TestReapOrphansTerminatesADeadSessionsRecordedProcesses` passed in the same sandboxed run |

Checked by plan: each of the 27 failing tests carries its group's message in the log — 24 hold
the group A message, 3 a group B message, and the two sets together are exactly the failing set.
The named functions, the two probes and the passing sibling are in the tree and log as stated;
no test in `graph_cancel_test.go` calls `pinProcessTable`. Not checked by plan: the worker's
reading of why an unknown creator and actor lead to the refusal.

**Unsandboxed control.** The same tree, `GOFLAGS=-count=1 ./test.sh`, run right after: every
package `ok`, no `--- FAIL:` line. Neither log holds a `(cached)` line. Both hold 4706 `=== RUN`
lines and three `--- SKIP` lines, so nothing dropped out of the sandboxed run. All checked by plan
in the logs, except the control's exit code, which is the worker's report.

**For MUX-250, not a decision.** Group A's outcome depends on the ambient process tree even
unsandboxed: the tests pass under an agent parent because the creator becomes that runtime, and
from a bare terminal because creator and actor are both the user. Pinning the process table in
those fixtures would make them independent of the sandbox with no skip, and group B's probes
could use a check that does not read the process table. Both observations are the worker's and
are copied to [MUX-250][mux250] as context.

[mux161]: ./MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md

### Phase 2: Integration test

Covers Phase 1 only. Written by plan on 2026-11-30 when the remedy was parked below; the steps
that test the remedy are under Deferred.

- [x] Create `scripts/test-codex-sandbox-suite.sh` with a hermetic section that needs no Codex: its
      reader of a suite log — failing test names and each one's first failure message — run against
      a fixture log, returning exactly the fixture's failures
- [x] **Negative control:** a fixture log with no failure returns none, and a fixture missing one
      of the expected tests is reported as a difference, not as a match
- [x] A live section, opt-in by flag or environment variable as the other real-Codex scripts are:
      one `codex exec` under the test role's `workspace-write` flags on the full `./test.sh`; the
      failing set it reads equals Phase 1's table in this spec, and any difference is printed by name
- [x] **Negative control:** the same tree unsandboxed, uncached — none of those tests fails
- [x] Coverage floor; run the script and record the counts here, the live section's included or
      reported as skipped

### Results for Phase 2

Recorded 2026-11-30 from the worker's report; plan read the run agent's output for the runs and
the script's header.

**Verified 2026-11-30, all five steps ticked.** The script was last edited at 18:32. `./test.sh`
ran at 18:40, after it (log `/tmp/muxcode-test-logs/20261130-184038-86972/`): 0 failures. The
review of the fixed script (`/tmp/muxcode-review-1796082150.txt`): 0 must-fix, 0 should-fix,
0 nits, static only, the earlier finding resolved. The tree holds the new script and docs
changes, nothing else.

`scripts/test-codex-sandbox-suite.sh`, new, last edited 18:32. Runs by the run agent:

| Run | At | Result |
|-----|----|--------|
| First cut, plain and `--live` | 18:19, 18:25 | 10 passed, 0 failed, floor 10; 3 kept; 10 live. Superseded by the review fix below |
| `bash scripts/test-codex-sandbox-suite.sh` (request `1796081544-spawn-ee0f5a60-1b146bde`) | 18:32 | 15 passed, 0 failed, floor 15; 3 kept-log checks passed; live reported skipped |
| The same with `--live` (task `1796081554-spawn-ee0f5a60-577dcd79`) | 18:39 | 15 passed, 0 failed, floor 15; 3 kept; 10 live; exit 0. codex-cli 0.162.1, HEAD `bcdc83f` |

**Review of the first cut, and the fix** (`/tmp/muxcode-review-1796081380.txt`, a should-fix): the
live check that Codex ran the one suite command was loose. It is now exact — one command, the
suite itself bare or under a known shell wrapper with `GOFLAGS` included, and exit 1 asserted.
Five hermetic checks pin it: the string and argv forms pass, and an appended `|| true`, a second
command, and exit 0 where 1 is expected are each refused. The floor rose from 10 to 15. The
plain run is stamped the same minute as the script's last edit; the `--live` run is after it.

| Step | Section | What the output shows |
|------|---------|-----------------------|
| 1 | Hermetic reader, 3 checks | The reader returns exactly a fixture log's three failing tests, each with the first message from a test or subtest that itself failed. A passing test's log and a skip are not reported |
| 2 | Negative controls, 7 checks | A log with no failure reads none. A missing expected test and an unexpected one are each named as a difference; identical sets match. The script's own table holds 27 distinct names, 24 and 3. A group A test failing with another message is flagged by name |
| 3 | Command check, 5 hermetic checks, added by the fix | As above: two accepted forms, three refused |
| — | Kept logs, 3 checks, outside the floor | Phase 1's kept sandboxed log reads exactly the 27 with each group's message; the kept control log reads none. Skipped with a reason when the logs are absent |
| 3 | Live case 1, no `AGENT_ROLE` | One `codex exec` under the test role's `workspace-write` flags ran the one suite command; the failing set equals Phase 1's 27, each with its group's message |
| 3, added | Live case 2, `AGENT_ROLE=test` | The failing set is group B alone, 3 tests |
| 4 | Live control | The same tree unsandboxed, no role: exit 0, no failure, no cached result in control or case 1, and both ran 4706 tests |
| 5 | Floor | Exactly 15 hermetic passes; kept and live counted outside it |

**Case 2 is the worker's addition and changed the finding.** See the correction under Blast
radius: a launched test agent gets 3 failures, not 27. Plan checked the mechanism in
`BusActorVerified` (`bus/config.go`): a set `AGENT_ROLE` is returned as given, and the process
table is read only when the role is absent.

**Limits.** The live section makes three full suite runs and a real model call, and runs only
on request. The kept-log checks pass only on a machine holding Phase 1's logs under
`~/.local/state/muxcode/mux247/`.

### Deferred

Parked here 2026-11-30 on the user's request relayed by edit, then handed to
[MUX-250][mux250] the same day. A tick below means handed off, not done: none of this is built.

Remedy, per the decisions (was Phase 2):

- [x] Record the user's answers to open Decisions 1 and 2 in this spec and rewrite the remedy
      steps to them — deferred to [MUX-250][mux250]
- [x] Apply the remedy to each group from Phase 1's table — deferred to [MUX-250][mux250]
- [x] A test skipped under the sandbox names the sandbox in its skip reason; `./test.sh`'s summary
      counts skips — deferred to [MUX-250][mux250]
- [x] Negative controls: unsandboxed, none of the 27 is skipped; under the sandbox a forced real
      failure in one of them still fails — deferred to [MUX-250][mux250]

Docs (was Phase 3):

- [x] `docs/configuration.md`: beside `MUXCODE_CODEX_SANDBOX`, what the suite does under the opt-in
      and which tests it does not run there — deferred to [MUX-250][mux250]

Integration test of the remedy (was Phase 4), added to `scripts/test-codex-sandbox-suite.sh`:

- [x] Test: the sandboxed run exits 0 and its summary names the skipped tests and the reason —
      deferred to [MUX-250][mux250]
- [x] **Negative control:** the same run with a forced failure in one of the 27 exits 1 — deferred
      to [MUX-250][mux250]
- [x] **Negative control:** an unsandboxed run of the same tree skips none of them — deferred to
      [MUX-250][mux250]
- [x] A hermetic section that needs no Codex: the detection and skip logic against a stubbed sandbox
      signal, so the script proves something on a machine without Codex — deferred to
      [MUX-250][mux250]
- [x] Coverage floor raised for these; run the script and record the counts here — deferred to
      [MUX-250][mux250]

## Out of scope

- Changing what Codex's sandbox permits.
- Making the sandbox the default again.

## Status

**Complete** — closed out 2026-11-30 by `55-defect-backlog-loop` run 1796079830 at 25/25: 10 done
and 15 deferred to [MUX-250][mux250], none open. **The failure is diagnosed, not fixed.** Filed
2026-11-27 on the user's request relayed by edit, from MUX-160's Phase 3 re-measure; run on the
user's request of 2026-11-30, relayed by edit, to run and ship Phase 1.

### What shipped

| Area | Result |
|------|--------|
| The cause | All 27 failures reproduce under a real sandboxed `codex exec` and trace to one thing: the sandbox refuses reads of the process table (`ps`, `pgrep`). 24 fail in the cancel-authority check, which cannot identify the actor; 3 fail at their own fixture's setup probe. In both the read is incidental to what the test exercises |
| The blast radius, corrected | A test agent muxcode launches has `AGENT_ROLE=test` and gets 3 failures, not 27. The 27 need a sandboxed run with no role set. This spec's title and filing text state the 27 |
| The test | `scripts/test-codex-sandbox-suite.sh`: 15 passed, 0 failed, floor 15; 3 kept-log checks; 10 live checks on request, covering both role cases and an unsandboxed control |
| Code | None changed. Only the script is new |

### Deferred to MUX-250, not built

The remedy: 10 steps and five acceptance criteria, with the two decisions they wait on — skip
under the sandbox or fix the fixtures, and how the sandbox is detected. Both are the user's and
unanswered. Until MUX-250 ships, a Codex test agent under `workspace-write` still gets a red
suite on three tests, and the output still does not name the sandbox.

### For the user

- **The split into MUX-250 was edit's call**, not a user decision, made so this spec could close
  on Phase 1.
- **Live case 2 (`AGENT_ROLE=test`) was edit's addition** beyond Phase 2's text. It is what
  changed the count from 27 to 3.
- **Phase 2's steps were written by plan** on 2026-11-30, when the original integration test,
  which tested the remedy, was deferred.

### Left as found

- A test agent launched in a pane was not measured; the live case sets its role variable only.
- That the process-table read was refused is inferred from empty probe output and MUX-161. The
  log shows each test's own message, not the refusal.
- The kept-log checks pass only on a machine holding Phase 1's logs under
  `~/.local/state/muxcode/mux247/`; elsewhere they are skipped with a reason.
- `CLAUDE.md`'s script list does not name the new script.
- `docs/configuration.md` says nothing about the suite under the opt-in; that is MUX-250's.

**History.** Parked 2026-11-29 by plan, not on a user decision, when `55-defect-backlog-loop` run
1795811929 reached it as the last unparked defect: the remedy's decisions were unrecorded and
the loop could not finish the spec. The implementation section then read Phase 1, Phase 2
(remedy), Phase 3 (docs), Phase 4 (integration test), 21 boxes; the 2026-11-30 rewrite moved the
last three under Deferred, less the script-creation step, and added a five-step integration test
for Phase 1 — 25 boxes. The remedy was then split out as MUX-250.
