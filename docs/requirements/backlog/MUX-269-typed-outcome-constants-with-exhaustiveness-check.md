# MUX-269: Typed Outcome and State Constants, With a Check That Every Switch Handles Every Value

Outcomes and states in the bus are plain strings. Adding a value, or forgetting one in a `switch`,
compiles and passes `go vet`; the gap shows up later as a run on the wrong edge. This spec gives
those values named types and adds a check, run by `./test.sh`, that fails when a `switch` over one
of them omits a value.

## Context

### Origin

User request, 2026-12-21, typed to plan, after asking whether a rewrite in Rust would help. The one
Rust benefit that fits muxcode's defects is exhaustive matching over outcomes; this spec gets that
in Go without a rewrite.

### What the code looks like today

Read from `tools/muxcode` on 2026-12-21:

| Value set | Declared | Type |
|-----------|----------|------|
| `OutcomeSuccess`, `OutcomeFailure`, `OutcomeUnknown` | `bus/history_provenance.go` | Untyped string constants |
| `GraphNodePending` … `GraphNodeSkipped` (7) | `bus/graph_run.go` | Untyped string constants |
| `GraphRunRunning` … `GraphRunCanceling` (5) | `bus/graph_run.go` | Untyped string constants |
| `GraphNodeStatus.Outcome`, `GraphNodeStatus.State`, `GraphRun.State`, an edge's `Outcome` | `bus/graph.go`, `bus/graph_run.go` | `string` fields |

- Non-test code holds 163 `"success"`, `"failure"` or `"unknown"` string literals, 17 comparisons
  against the `Outcome*` constants, and four `switch` statements over an outcome (`cmd/chain.go`,
  `bus/profile.go`, `bus/reaper.go`, `daemon/daemon.go`). Not every literal is an outcome; Phase 1
  sorts them.
- `GraphNodeStatus.Outcome` is commented "success/failure/custom": an outcome is not a closed set
  everywhere. Where custom values come from is a Phase 1 question.
- The repo already has typed sets used the intended way: `PaneState`, `CommandType`,
  `WorkflowState`, `SpecCloseoutKind`, `UpgradeVerdict`, `LaunchReason`, `CodexEventType` and
  others. Nothing checks that a `switch` over them is complete.
- `./test.sh` runs `go vet` and `go test`. There is no linter. `go vet` has no exhaustiveness
  check.
- Structural rules are already enforced by tests that parse the tree with the standard library:
  `TestNoTestBindsASocket` (`bus/socket_guard_test.go`).

### Why it matters

- [MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) adds a fourth outcome,
  "needs decision". With string outcomes, every place that routes on an outcome must be found by
  reading. A missed one falls into a `default:` or an `else` and takes the success or failure
  road.
- The history is the same shape: an unknown outcome once "routed straight down the success edges"
  (comment on `unverifiedHoldReleased`, incident of 2026-09-03), and a spawn reply with no verdict
  once recorded success (2026-09-14, comment on `spawnGroupOutcome`). Both were a value the
  routing code did not name.

## Requirements

### Decisions for the user

| # | Question | Options |
|---|----------|---------|
| D1 | What runs the check | A test in the repo that parses the tree with `go/ast` and `go/types`, standard library only, like `TestNoTestBindsASocket` · the third-party `exhaustive` analyzer, installed as a tool and run from `./test.sh` (no import in the module, but a new build-time dependency) |
| D2 | Which value sets are typed in this spec | Outcomes only · outcomes, graph node states and graph run states · those plus every existing named set |
| D3 | What a `default:` branch means to the check | Does not excuse a missing value; each value must be named, or the switch carries an opt-out comment with a reason · excuses it |
| D4 | Order against MUX-267 | This first, so the new outcome lands on the check · MUX-267 first, this after |

### Acceptance criteria

- [ ] Outcomes have a named type; a function that takes or returns an outcome says so in its signature
- [ ] Every value set D2 names is a named type with its constants declared in one block
- [ ] `./test.sh` fails, naming the file, line and missing values, when a `switch` over one of those types omits a value
- [ ] The same check covers the named types that already exist, as D2 chooses
- [ ] A switch that must stay partial carries an opt-out comment with a reason, and the check lists every opt-out
- [ ] Adding a value to a typed set fails the check at every switch that does not handle it (shown by a control)
- [ ] The bytes on disk and on the bus do not change: every JSON file, history row, graph template and lifecycle row reads and writes the same strings as before
- [ ] A run, history file or template written by the previous build is read correctly by the new one
- [ ] No third-party import is added to either Go module
- [ ] No outcome or state is compared against a bare string literal outside the block that declares it

### Technical approach

1. **Types.** `type Outcome string`, `type GraphNodeState string`, `type GraphRunState string`,
   with the existing constants retyped. A string-based type marshals to the same JSON, so files
   and messages are unchanged.
2. **Custom outcomes.** Where a node's outcome can be a template-defined word, keep that field a
   distinct type (or a plain string) and convert at one named boundary, so the closed set stays
   closed.
3. **Literals.** Replace `"success"`, `"failure"` and `"unknown"` used as outcomes with the
   constants. Literals that are something else (a JSON key, a message word) stay.
4. **The check.** By D1. If in-repo: a test loads each package with `go/parser` and `go/types`,
   finds every `switch` whose tag has a named type with declared constants, and reports the
   constants not listed among its cases. An opt-out is a comment on the switch,
   `// muxcode:partial <reason>`. It runs in both modules, like the socket guard.
5. **`if` chains.** The check sees `switch` only. Convert outcome `if`/`else` chains that route
   work into switches, so the check covers them; Phase 1 lists them.
6. **Parsing input.** One function turns an external string (a template's edge, a reply's token, a
   file's field) into the type and rejects anything else, so an unrecognised word is an error at
   the boundary and not a silent `default:`.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/history_provenance.go` | `Outcome*` constants |
| `tools/muxcode/bus/graph.go`, `graph_run.go`, `graph_exec.go` | Edge outcomes, node and run states, routing |
| `tools/muxcode/bus/profile.go`, `reaper.go`, `cmd/chain.go`, `daemon/daemon.go` | The four existing outcome switches |
| `tools/muxcode/bus/exhaustive_test.go` | The check, if D1 chooses in-repo |
| `tools/muxcode-llm-harness/` | The same check for the harness module |
| `test.sh` | Runs the check; names it in the summary on failure |
| `docs/integration-tests.md`, `CLAUDE.md` | The rule, in one or two lines, and its detail |

### Related

- [MUX-267](../completed/MUX-267-worker-paused-on-a-user-decision-has-no-way-back.md) — adds an outcome; the first user of this check
- [MUX-259](../completed/MUX-259-git-step-with-no-proven-outcome-passes-as-success.md) — an unproven outcome passing as success
- [MUX-244](../completed/MUX-244-negative-control-deletion-is-not-checked.md) — control tests; the check's own controls are tagged

## Implementation

### Phase 1: Survey

- [ ] List every place an outcome is produced, stored, compared or switched on, with file and function
- [ ] Sort the 163 string literals: outcome, or something else
- [ ] Record where a custom outcome can enter and which fields can hold one
- [ ] List every `if`/`else` chain that routes on an outcome or a graph state
- [ ] List the existing named types with constants, and each switch over them that omits a value today
- [ ] Record the user's answers to D1 to D4 here

### Phase 2: Typed outcomes

- [ ] `Outcome` is a named type; signatures, struct fields and the four switches use it
- [ ] Outcome literals are replaced by the constants
- [ ] One parse function converts an external string to an `Outcome` and rejects an unknown word
- [ ] Round-trip tests: each file and message format that carries an outcome is byte-identical before and after

### Phase 3: Typed graph states

- [ ] Node states and run states are named types, as D2 chooses
- [ ] `TransitionGraphNode` and its callers take the typed state
- [ ] Round-trip tests for `run.json` and the node status files, including a run written by the previous build

### Phase 4: The exhaustiveness check

- [ ] The check runs in `./test.sh` for both modules and names file, line and missing values
- [ ] A `default:` is treated as D3 chooses; the opt-out comment requires a reason
- [ ] Every finding in the current tree is fixed or carries an opt-out
- [ ] `muxcode:control` — a fixture switch missing one value fails the check
- [ ] `muxcode:control` — a fixture with every value named passes, and one with an opt-out passes and is listed

### Phase 5: Docs

- [ ] `CLAUDE.md` gets the rule under "Code conventions"; detail in `docs/` (via plan)

### Phase 6: Integration test

- [ ] Create `scripts/test-exhaustive-switch.sh`: hermetic, works on a copy of the tree under `/tmp`, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] The unmodified copy → `./test.sh` passes the check
- [ ] Add a fourth `Outcome` constant to the copy → the check fails and names each switch that lacks it
- [ ] Remove one `case` from a real outcome switch in the copy → the check fails naming that file and line
- [ ] Negative control: add the fourth constant and a case for it everywhere the check named → the check passes
- [ ] A graph run, a history file and a template written by the installed binary are read by the build under test with every outcome and state unchanged
- [ ] Run the script through the run agent → every check passes

## Status

Backlog
