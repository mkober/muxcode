# MUX-238: Nothing Fails When a Test Binds a Socket

**Tracking:** [mkober/muxcode#252](https://github.com/mkober/muxcode/issues/252)

**Split from:** [MUX-153](./MUX-153-codex-test-agent-cannot-run-the-suite.md), closed as
overtaken 2026-11-24. This is the one item of it the user kept.

`CLAUDE.md` states the rule: no test may bind a socket — use `newPipeServer`, never
`httptest.NewServer`. Nothing enforces it. MUX-153 converted all 52 `httptest.NewServer` sites on
2026-09-08 and left its guard step open; the rule has held since only because nobody broke it.

## Context

- A sandboxed agent cannot listen. A socket-bound test panics before any assertion, and `test.sh`
  stops at the first failing module, so every later module reads `never executed`.
- As of 2026-11-24 the only files under `tools/` naming `httptest.NewServer` or `net.Listen(` are
  the two helpers, `tools/muxcode/bus/pipeserver_test.go` and
  `tools/muxcode-llm-harness/harness/pipeserver_test.go` (checked by plan with `grep -rl`).
- Codex roles launch with no sandbox by default since 2026-11-02, so a new bind would pass on every
  default agent and fail only under `MUXCODE_CODEX_SANDBOX=workspace-write` — the configuration
  least often run.

## Requirements

### Acceptance criteria

- [x] A test in each Go module fails when any `*_test.go` file other than the module's
      `pipeserver_test.go` names `httptest.NewServer`, `httptest.NewTLSServer`,
      `httptest.NewUnstartedServer` or `net.Listen`
- [x] The failure names the file and line, and the helper to use instead
- [x] Negative control: the guard passes on the tree as it stands
- [x] Negative control: the guard's own scan is proven on a fixture that binds, so a scan that
      matches nothing cannot pass

### Technical approach

A source scan in a `_test.go` file per module (stdlib only: `go/parser` or a line scan), with an
allowlist of exactly the helper file. Production code is out of scope — `webhook.go` listens by
design.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/pipeserver_test.go` | The allowed helper; the guard lives beside it |
| `tools/muxcode-llm-harness/harness/pipeserver_test.go` | Same, for the harness module |
| `CLAUDE.md` | The rule's row names the guard once it exists |

## Implementation

### Phase 1: The guard

- [x] Add the scan test to both modules, allowlisting the helper file only
- [x] Fixture test: a temp directory holding a `_test.go` that calls `httptest.NewServer` is
      reported with file and line
- [x] Name the guard in `CLAUDE.md`'s "No test may bind a socket" rule

### Results for Phase 1

Recorded 2026-11-29 from the worker's report, before `verify-spec`. Plan read
`tools/muxcode/bus/socket_guard_test.go` and compared it with the harness copy; the test results
are checked at `verify-spec`. Nothing is ticked here.

**The guard**, one file per module — `tools/muxcode/bus/socket_guard_test.go` and
`tools/muxcode-llm-harness/harness/socket_guard_test.go`, the second a copy since the modules
share no code. `socketBindingSites` walks every `*_test.go` under the module root, skipping
`testdata`, `vendor` and dot directories, parses each with `go/parser`, and reports
`<file>:<line>: <call>`. It also returns how many files it read.

- It reads the syntax tree, not the text. So the guard's own list of names and the helpers'
  comments, which mention `httptest.NewServer`, never match.
- Import aliases are resolved, so `ht "net/http/httptest"` is caught.

**What it scans for** — wider than the first criterion's four names, as the activation note
suggested:

| Package | Calls |
|---------|-------|
| `net/http/httptest` | `NewServer`, `NewTLSServer`, `NewUnstartedServer` |
| `net` | `Listen`, `ListenTCP`, `ListenUDP`, `ListenUnix`, `ListenUnixgram`, `ListenPacket`, `ListenIP`, `ListenMulticastUDP` |
| `net/http` | `ListenAndServe`, `ListenAndServeTLS` |
| Any value | A method named `Listen`, `ListenPacket`, `ListenAndServe` or `ListenAndServeTLS` — which covers a `net.ListenConfig` and a `http.Server`. With no type information, any receiver with such a method is flagged |

`httptest.NewRequest` and `NewRecorder` bind nothing and are allowed.

**Not caught:** a bind inside production code that a test calls. Production code is out of
scope by this spec.

**A correction to plan's activation note.** It said the only files naming the calls are the
two helpers. True of the text, but the helpers do not bind: they name `httptest.NewServer` in
comments and use `NewRecorder`. Nothing in either module's tests binds a socket today.

**The tests, per module.**

| Test | What it shows |
|------|---------------|
| `TestNoTestBindsASocket` | The module scans clean, with exactly its `pipeserver_test.go` allowlisted. A failure lists each site's file and line and names `newPipeServer` and the helper file as the remedy |
| The same test's file count | It requires the scan to have read a realistic number of files — at least 100 for muxcode, where 262 exist, and at least 10 for the harness, where 18 do. A walk of the wrong or an empty directory finds no binds and would otherwise pass |
| `TestSocketGuardFindsABind` | A temp tree with an aliased `ht.NewServer`, a `net.Listen` and a `ListenConfig`'s `Listen`, each reported with its exact file and line. A file using only `NewRecorder` is clean, and the allowed helper is skipped. Control: with no allowlist, the helper's `httptest.NewServer` **is** reported, so the allowlist is what spares it |

**How the third criterion's control is met.** "The guard passes on the tree as it stands" could
be satisfied by a scan that reads nothing. Because the real helpers contain no bind, removing
the allowlist on the real tree would prove nothing either. The file-count floor is what stands
in for it.

The worker updated `CLAUDE.md`'s "No test may bind a socket" rule to name the guard, the calls
it scans for and the fixture.

**Review of the first cut, and the fix** (`/tmp/muxcode-review-1795939623.txt`: 1 should-fix).
A dot import slipped past: `import . "net/http/httptest"` followed by a bare `NewServer(nil)`
compiles and binds, but is an identifier in the syntax tree, not a selector, and the first cut
looked only at selectors. Both copies now track dot imports of the three packages and match the
bare names against the same table. The fixture gained a file that binds through dot-imported
`NewServer` and `Listen` — each reported with its line and "(dot-imported …)" — and a clean
control using dot-imported `NewRecorder`.

**Verified 2026-11-29.** Read by plan in the tree and logs:

| Evidence | Result |
|----------|--------|
| Both guard files | The same scan, differing in package name and comments |
| `./test.sh`, 03:09–03:11, after the last edit at 03:08 (log `/tmp/muxcode-test-logs/20261129-030941-4916/`) | 0 failures. `TestNoTestBindsASocket` and `TestSocketGuardFindsABind` pass in both modules; the `bus` and harness packages ran uncached |
| Review of the fixed tree, `/tmp/muxcode-review-1795939895.txt` | 0 must-fix, 0 should-fix, 0 nits, static only |
| `CLAUDE.md` | The rule names the guard |

Ticked: Phase 1's three steps and all four criteria. The criteria rest on the unit tests; Phase
2 shows the same at the level of `./test.sh` — that a real added bind fails the suite and its
summary names the guard.

### Phase 2: Integration test

- [x] `./test.sh` passes with the guard in both modules
- [x] In a scratch copy of the tree, add one `httptest.NewServer` call to a test file: `./test.sh`
      fails, and the summary's detail lines name the guard test
- [x] Remove the call in the scratch copy: `./test.sh` passes again

### Results for Phase 2

The phase's three hand-run steps became a script, `scripts/test-socket-guard.sh`, so they can
be re-run. It runs the real `./test.sh` on a scratch copy of the whole tree — everything but
`.git` and `bin/`, since some tests read `agents/`, `config/` and `docs/` — with its logs in the
work directory, so nothing is written to the checkout. Read by plan in the second run's log,
`/tmp/test-socket-guard-run2.log` (03:22:24, after the script's last edit at 03:16:47):
**12 passed, 0 failed, floor 12.**

| Section | Checks | What it shows |
|---------|--------|---------------|
| A — the unchanged copy | 3 | `./test.sh` exits 0, both modules pass, and both guards ran and passed |
| B — one `httptest.NewServer` call added to a bus test file | 4 | `./test.sh` exits 1; the summary marks `muxcode: failed (go test)`; a detail line names `TestNoTestBindsASocket`; the log names the file and line and `newPipeServer` |
| C — the call removed | 2 | `./test.sh` exits 0 again and both modules pass |
| D — the same call in a harness test file | 3 | The harness guard fails, its detail line names it, with the file and line |

The added call sits inside a function nothing calls, so the static scan fails the suite and no
socket is ever opened — the script itself obeys the rule it tests.

Runs: the first (task `1795940034-spawn-840c948d-b2a6a1d9`) was 4 and 8, because the scratch
copy held only `tools/` and `test.sh` and other tests needed more of the tree. The second, task
`1795940209-spawn-840c948d-3c34cf2e`: 12 and 0.

**Limit.** The script runs the full suite four times, on a copy of the tree.

**Verified 2026-11-29.** No Go file changed after 03:08. `./test.sh` ran at 03:23 (log
`/tmp/muxcode-test-logs/20261129-032315-50259/`): 0 failures. Review
(`/tmp/muxcode-review-1795940603.txt`): 0 must-fix, 0 should-fix, 0 nits, static only. The
script is named in `CLAUDE.md`. Ticked: Phase 2's three steps.

## Status

**Complete** — closed out 2026-11-29 by `55-defect-backlog-loop` run 1795811929 at 10/10: 4
acceptance criteria and 6 phase steps, none open, none deferred. Filed 2026-11-24 by plan on the
user's decision relayed by edit, when MUX-153 closed.

### What shipped

| Area | Behaviour |
|------|-----------|
| The guard | `TestNoTestBindsASocket` in each Go module scans every test file's syntax tree and fails on a socket bind, naming the file, the line and `newPipeServer` as the remedy. Only the module's `pipeserver_test.go` is allowed |
| What it catches | The three `httptest` server constructors, eight `net.Listen*` functions, `http.ListenAndServe` and its TLS form, methods of those names, and the same through an import alias or a dot import |
| Its own controls | A fixture that binds five ways, each reported at its line; a floor on the number of files scanned, so a scan of the wrong directory cannot pass |
| Docs | `CLAUDE.md`'s "No test may bind a socket" rule names the guard |
| The test | `scripts/test-socket-guard.sh`: 12 passed, 0 failed, floor 12, through the real `./test.sh` on a scratch copy |

### Left as found

- A bind inside production code that a test calls is not caught; production code is out of
  scope.
- With no type information, any method named `Listen`, `ListenPacket`, `ListenAndServe` or
  `ListenAndServeTLS` is flagged, whatever its receiver. No test uses one today.

### Findings at activation (2026-11-29)

- **The premise still holds.** Plan repeated the search today across every `.go` file under
  `tools/`: the only files naming `httptest.NewServer`, `httptest.NewTLSServer`,
  `httptest.NewUnstartedServer` or `net.Listen(` are the two helpers, two occurrences each. So
  the guard can land green.
- **The four names are not every way to bind.** The first criterion lists three `httptest`
  constructors and `net.Listen`. A test can also bind through `net.ListenTCP`, `net.ListenUnix`,
  `net.ListenPacket`, a `net.ListenConfig`'s `Listen`, or `http.ListenAndServe` and a
  `http.Server`'s own. None appears in a test file today. The guard as specified would not catch
  one added later; Phase 1 can widen the list at no cost, and should say here which names it
  scans for.
- **Phase 2 is the integration phase and names no script.** Its steps run `./test.sh` on the
  tree and on a scratch copy by hand. That meets the spec's own wording; whether it becomes a
  `scripts/test-*.sh` so it can be re-run is for the phase to decide.
