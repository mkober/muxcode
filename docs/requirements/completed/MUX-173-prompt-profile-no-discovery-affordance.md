# The Prompt Profile Denies Its Own Discovery Commands

**Tracking:** [mkober/muxcode#131](https://github.com/mkober/muxcode/issues/131)

The `prompt` tool profile (`bus/profile.go`, the `"prompt"` entry — at `:1074` on 2026-11-24) lists twelve `muxcode` subcommand patterns, every
one of them requiring a subcommand argument — `Bash(muxcode graph *)`, `Bash(muxcode send *)`, and so
on. Nothing matches bare `muxcode` or `muxcode help`. A local model that opens by orienting itself,
which is what a model does when it has no memorised CLI surface, is denied twice before it starts:

```
[deepseek-v4-flash] Error: command not allowed by tool profile: muxcode
[deepseek-v4-flash] Error: command not allowed by tool profile: muxcode help
```

Filed 2026-09-10 on edit's request, out of the MUX-163 Phase 4 runs. **Scoped deliberately narrowly:
this spec covers the profile gap only.** The failure those runs were investigating is *not* claimed
here as caused by it — see [What this is not](#what-this-is-not), which exists because the first
version of this finding did make that claim and it did not survive checking.

## Context

### Observed (2026-09-10, `scripts/test-prompt-mode.sh` section 5)

| When | Run | Denials | Outcome |
|------|-----|---------|---------|
| 10:31 | run 1 | **0** | `launch intent started a run` FAILED — two bash calls, `exit=0` each, then "Final response looks like narration, requesting summary" |
| 10:45 | run 2 | **2** (`muxcode`, `muxcode help`) | `launch intent started a run` FAILED — iterations spent on denied discovery, narration at `Prompt 9/10` |

Both runs reported 26 passed / 2 failed / 1 skipped, exit 1.

### Mechanism — verified in code

- `bus/profile.go` `"prompt"` (`:909` at filing, `:1074` on 2026-11-24, list unchanged) — `Tools` holds `Bash(muxcode graph *)`, `Bash(muxcode approve *)`,
  `Bash(muxcode send *)`, `Bash(muxcode inbox*)`, `Bash(muxcode status*)`, `Bash(muxcode tasks*)`,
  `Bash(muxcode spec *)`, `Bash(muxcode workflow*)`, `Bash(muxcode history *)`,
  `Bash(muxcode memory *)`, `Bash(muxcode diagnose *)`, `Bash(muxcode lifecycle *)`, two
  `atlassian jira` read patterns, and two `Read(...)` entries.
- Each `muxcode` pattern needs its subcommand to match. Bare `muxcode` matches none; `muxcode help`
  matches none. Note the inconsistency in the existing list itself — `Bash(muxcode inbox*)` has no
  space and so admits `muxcode inbox`, while `Bash(muxcode graph *)` requires one and denies bare
  `muxcode graph`.
- The denial text comes from `tools/muxcode-llm-harness/harness/executor.go:100`.

### What this is not

The first version of this finding claimed a prompt-agent denied `muxcode` "can never start a run
however long it waits", and that the section-5 failure was therefore a profile defect rather than a
timeout. **Two facts refute it**, both from the runs above:

- The denials occur in **one run of two**, while the failure occurs in **both**. A cause present half
  the time cannot explain an effect present every time.
- The profile **allows** `Bash(muxcode graph *)`, which is the family the launch intent needs. The
  command required to pass was never denied — only the orientation calls were.

What the two runs *do* share is that the model **narrates instead of acting**: run 1 ended in
"narration, requesting summary"; run 2 ended with "I attempted to execute the task with the bash tool
as required. Here is what happened". That is the stronger candidate cause and it is **not** this
spec — it needs its own investigation, recorded below as an open question so the lead is not lost.

This section is kept rather than deleted: the retraction is the useful part, and a reader who meets
the denial in a log will otherwise re-derive the same wrong conclusion.

### Scope boundary

In scope: the `prompt` profile's missing discovery affordance, and the space-vs-no-space inconsistency
across its existing patterns. Not in scope: why section 5's live intents fail (open question below),
the `Loop detected: edit (message)` rows in both runs, other roles' profiles, or the harness's denial
mechanism itself — which behaved exactly as designed.

## Decisions (user, 2026-11-24)

Relayed by edit. Option A, the narrow form:

- Add `Bash(muxcode help*)` and a bare `Bash(muxcode)` to the **`prompt` profile only**. No convention
  shared across roles is introduced; another role's profile is changed when that role shows the gap.
- Pin the allowed set with a test that carries a negative control.
- Normalise the trailing-space spacing across the profile's `muxcode` patterns.

### Departures from that decision — edit's calls, 2026-11-28, flagged for the user

Made by edit under the user's standing autonomy for run 1795811929. **Not user decisions; the user
may overrule either.** The decision text above is left as the user gave it.

| Decision said | What is built instead | Why |
|---------------|-----------------------|-----|
| Admit a bare `Bash(muxcode)` | **Not admitted.** `muxcode help` and `muxcode help *` are the discovery affordance | Bare `muxcode` is no usage printer: `routeFor` (`tools/muxcode/main.go`) sends it to the launcher, which opens the project picker — an fzf popup on the user's tmux client — and launches the session picked. Admitting it would hand a free-text prompt-agent a session launch, which breaks the criterion that the widening grants no new mutating capability |
| Normalise the trailing-space spacing | **Pair form**: each subcommand admitted as `X` and `X *`, never as an `X*` prefix | An unknown first argument also routes to the launcher as a project path, so `Bash(muxcode status*)` admitted `muxcode statusboard` — a session launch wherever such a directory exists. The no-space form this spec first proposed is the unsafe one |

Two consequences, also edit's calls: the pin lives in `tools/muxcode/main_test.go`, beside the
router and subcommand table it is checked against, not in `bus/profile_test.go`; and the check
that no other role's profile changed moves from the Phase 1 unit test to Phase 3's script.

**Deferred follow-up, option (b) — no spec filed.** Bare `muxcode` printing usage when run by an
agent (`AGENT_ROLE` set) rather than opening the launcher. It would make the user's original
wording safe to build. It changes the launcher's entry point for every role, so it is not this
spec.

## Requirements

### Acceptance criteria

- [x] A prompt-agent can run `muxcode help` and `muxcode help <topic>` without a tool-profile
      denial. Bare `muxcode` stays denied, since it opens the launcher (restated 2026-11-28, edit's
      call — was "bare `muxcode` and `muxcode help`")
- [x] The `prompt` profile's `muxcode` patterns are internally consistent about the trailing space, so
      `muxcode graph` and `muxcode inbox` are treated alike rather than one admitted and one denied
      — each as the pair `X` and `X *`, with no `X*` prefix
- [x] Widening the profile grants **no** new mutating capability: `commit`, Atlassian writes and every
      other verb outside today's list stay exactly as unreachable as they are today
- [x] No other role's profile changes
- [x] A test pins the allowed set, and fails if a future edit admits a mutating subcommand — with a
      negative control proving the assertion can fail

### Technical approach

*As first written — superseded by the departures recorded under Decisions:*

Add `Bash(muxcode help*)` and `Bash(muxcode)` to the `prompt` entry's `Tools` in `bus/profile.go`.
`Bash(muxcode)` must match the bare command only: the test asserts that it does not admit
`muxcode commit` or any other subcommand, since a matcher that treated it as a prefix would open the
whole CLI.

Normalising the spacing means choosing one form for the read-only subcommands. The no-space form
(`Bash(muxcode inbox*)`) admits the bare subcommand, which is what a model orienting itself types;
it also admits any subcommand sharing the prefix, so each normalised pattern is checked against the
subcommand list for a collision before it is changed, and the pin names what each admits.

*As built:* `Bash(muxcode help)` and `Bash(muxcode help *)` are added, bare `muxcode` is not, and
every subcommand is admitted as the pair `X` and `X *`.

The pin matters more than the widening: this profile is a **security boundary**. A test that asserts
the allowed set — and carries a negative control, so a rule that matches nothing cannot pass while the
set is wrong — is the part that keeps a later "just add one more pattern" from quietly admitting
`muxcode commit`.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/profile.go` | the `"prompt"` profile's `Tools` list |
| `tools/muxcode/main_test.go` | the allowed-set pin, checked against the real subcommand table and router (was to be `bus/profile_test.go`) |
| `tools/muxcode/main.go` | `routeFor` — why bare `muxcode` and an unknown first argument reach the launcher; unchanged by this spec |
| `tools/muxcode-llm-harness/harness/executor.go` | raises the denial; unchanged by this spec |
| `scripts/test-prompt-profile.sh` | new |

## Implementation

### Phase 1: Widen and pin

- [x] Add `Bash(muxcode help)` and `Bash(muxcode help *)` to the `prompt` profile; bare
      `Bash(muxcode)` is not added (restated 2026-11-28, edit's call)
- [x] Normalise the trailing-space inconsistency across that profile's `muxcode` patterns to the
      pair form, so no pattern admits a name that merely shares a subcommand's prefix
- [x] `main_test.go`: the allowed set admits `muxcode help`, and both `muxcode graph` and
      `muxcode inbox`; it denies bare `muxcode`, `muxcode commit` and an Atlassian write (restated
      2026-11-28, edit's call; the other-roles check moved to Phase 3)
- [x] **Negative control** in the same test: a profile copy with `Bash(muxcode commit*)` added fails
      the pin, and a matcher stub that matches nothing fails the admit assertions

### Phase 2: Docs

- [x] [`docs/agents.md`](../../agents.md) tool-profile section: the `prompt` profile's discovery
      affordance, and why a model without one burns iterations orienting — written by plan
      2026-11-28

### Phase 3: Integration test

- [x] Create `scripts/test-prompt-profile.sh` — hermetic, muxcode and the harness built from the
      tree, no model call: each command goes through the permission check the harness executor
      applies to a prompt-agent's bash call (the road — an existing CLI entry point or a small test
      driver — is named here once Phase 1 has found it)
- [x] `muxcode help` is permitted; bare `muxcode`, `muxcode commit` and
      `muxcode atlassian jira update` are refused (restated 2026-11-28, edit's call)
- [x] No other role's profile changed (moved here from Phase 1, 2026-11-28, edit's call)
- [x] **Negative control**: against a build from a copy of the tree without the two new patterns,
      `muxcode help` is refused — the permit assertion can fail
- [x] Coverage floor; run through the run agent and record the row here — floor 29; task
      `1795924400-spawn-840c948d-34d16acc`, 2026-11-28 22:53: 29 passed, 0 failed

## Notes

**Open question, not part of this spec — why section 5's live intents fail.** Both runs failed
`launch intent started a run` and `create intent composed and wrote a valid definition` with the model
narrating rather than acting, in one case after two `exit=0` bash calls. The create-intent failure
reads as genuine latency (still at `Prompt 7/10 — calling gateway` at the 4-minute mark). The
launch-intent failure does not yet have an established cause. Whoever picks that up should start from
the two `live_diag` dumps in `/tmp/test-prompt-mode-run.log` and `/tmp/test-prompt-mode-run2.log`
rather than from this spec.

**Provenance.** Surfaced by the `live_diag` helper added to `test-prompt-mode.sh` during MUX-163
Phase 4 — a diagnostic written to make "latency, not capability" observable rather than assumed. It
did its job in both directions: it exposed the denials, and it also supplied the run-1 evidence that
refuted the first conclusion drawn from them.

## Findings for Phase 1

**What changed.** `bus/profile.go`: the prompt list moved to `promptProfileTools()`, its rationale
in the doc comment; `help` added; every `muxcode` subcommand admitted as the pair `X` and `X *`.
The diff touches the `"prompt"` entry and the new function only. `main_test.go` gains
`TestPromptProfilePin`.

**What the pin asserts**, read in the test:

| Check | How |
|-------|-----|
| Admitted exactly the pinned set | Every name in the real `knownSubcommands`, plus `help` and `commit`, tried bare, with an argument and behind `cd … &&`; admitted only when one of the thirteen pinned names |
| Refused | Bare `muxcode`; the prefix lookalikes `statusboard`, `helpers`, `graphql-svc`, `inboxes`; Jira `update` and `transition` |
| Still admitted | Jira `read` and `search` |
| Admitted names reach a handler | Each routes to a subcommand or help through the real `routeFor`, never the launcher |
| Negative controls | A `Bash(muxcode commit*)` grant, the old `Bash(muxcode status*)` prefix form, and a matcher admitting nothing must each be flagged, by name |

**A difference from the step's wording.** The step's control says "a matcher stub that matches
nothing fails the admit assertions"; the test has it, flagging `muxcode help`. The step does not
ask for the prefix-form control; the test adds it.

**Limit — which matcher was pinned.** The test judges with `bus.IsToolAllowed`
(`tools/muxcode/bus/tools.go`). A local prompt-agent's bash call is judged by a separate
implementation, `harness.IsToolAllowed` (`tools/muxcode-llm-harness/harness/tools.go`). The test's
comment says it uses "the IsToolAllowed the harness executor calls", which is wrong — review's one
nit, corrected later (see Findings for Phase 3). Nothing in Phase 1 shows the harness matcher treats the pair form the
same way; Phase 3's script is what shows it. For that reason criteria 1 to 4 stay open until
Phase 3, and only the pin criterion is ticked now.

**Verified 2026-11-28.** `./test.sh` ran 22:43–22:44, after the last code edit at 22:41 (log
`/tmp/muxcode-test-logs/20261128-224311-95256/`): 0 failures, the `muxcode` module uncached,
`TestPromptProfilePin` passing. Review (`/tmp/muxcode-review-1795923902.txt`): 0 must-fix, 0
should-fix, 1 nit (the comment above), static only. No integration script exists yet. Ticked:
Phase 1's four steps and criterion 5.

## Findings for Phase 3

**The road** (the name Phase 3's first step asked for). No CLI entry point runs the harness's
permission check alone, so `scripts/test-prompt-profile.sh` adds a scratch test to a copy of the
harness module. It calls the harness's own `BusClient.ResolveTools` as the prompt role — which
runs `muxcode tools prompt` on the build under test — and then `Executor.Execute` with one bash
tool call per command. Judgement is therefore by `harness.IsToolAllowed`, the matcher Phase 1's
pin did not reach. `muxcode` on the executor's PATH is a stub that records its arguments, so an
admitted call runs nothing real and a refused call is shown never to have reached it.

| Section | Checks | What it shows |
|---------|--------|---------------|
| Setup | 1 | Three builds: this tree, a copy without the two `help` patterns, and the pinned pre-change commit `85fc8ae` |
| A | 10 | Admitted and ran: `muxcode help`, `help graph`, bare `graph` and `inbox`, `graph list`, `inbox --peek`, `status`, `spec get`, Jira read, and `cd … && muxcode help` |
| B | 11 | Refused and never ran: bare `muxcode`, `commit` (two forms), Jira update and transition, `reload build`, `spawn start`, the lookalikes `statusboard`, `helpers`, `graphql-svc`, and `git commit` |
| C | 3 | All 16 other roles' resolved profiles are byte-identical to `85fc8ae`; the prompt profile does differ; a doctored dump adding a build pattern is caught |
| D | 2 | Negative control: the build without the help patterns refuses `muxcode help` and still admits `graph list` |
| E | 2 | The baseline reproduces the defect: `muxcode help` refused, `muxcode statusboard` admitted through `status*` |

**Result.** Run agent task `1795924400-spawn-840c948d-34d16acc`, 22:53, log
`/tmp/test-prompt-profile-run2.log`: 29 passed, 0 failed, floor 29. The first run (task
`1795924359-spawn-840c948d-15ee3218`) was 28 and 1: section C failed on a random temp directory
that the bus package's test setup puts into the run role's read pattern; the script now
normalises it.

**What the pair form newly admits — read in the code, not executed.** Eight subcommands that
needed an argument before are now admitted bare. None changes anything when run so:

| Bare command | What it does |
|--------------|--------------|
| `graph`, `approve`, `send`, `history`, `memory`, `lifecycle` | Print usage, exit 1 |
| `spec` | Prints the active spec pointer |
| `diagnose` | Reports; writes nothing |

**Limits.**

- Sections A and B sample the command surface through the harness matcher; the exhaustive walk
  over every known subcommand is Phase 1's pin, through the bus matcher. The two matchers are
  separate implementations of the same glob rule and nothing compares them directly.
- Section C needs a checkout whose history holds `85fc8ae`; without it the script fails, it does
  not skip. The baseline is pinned, so a deliberate later change to another role's profile fails
  section C until it is re-pinned.
- The shell-chaining gap is unchanged: `muxcode status && <anything>` still passes the pattern
  ([MUX-197](../backlog/MUX-197-guard-and-allowlist-bypassable-by-command-shape.md)).
- Review's nit was corrected by edit at 22:55, after the suite and review ran: a comment-only
  change, so `TestPromptProfilePin`'s comment now names the bus matcher and points to the script
  for the harness road. `gofmt` and `go vet` are clean on it; `./test.sh` has not run since. The
  comment reads whole; edit rewrapped one over-long line at 22:57, also comment-only.

**Verified 2026-11-28.** No production file changed after 22:41, and the only test-file change since is the comment
correction above; `./test.sh` ran uncached after
that at 22:43 with 0 failures, and again at 22:54 (cached) with 0 failures. The script's 29/0 log
(written 22:53:42) postdates the script's last edit (22:53:19). Review (`/tmp/muxcode-review-1795924481.txt`): 0 must-fix, 0
should-fix, the same 1 nit, static only. Ticked: Phase 3's five steps and criteria 1 to 4.

## Status

**Complete** — closed out 2026-11-28 by `55-defect-backlog-loop` run 1795811929 at 15/15: 5
acceptance criteria and 10 phase steps, none open, none deferred. One Phase 3 step was added on
edit's call.

**For the user.** Two points of the 2026-11-24 decision were built differently on edit's calls
and have not been confirmed: bare `muxcode` is not admitted (it opens the launcher), and
patterns take the pair form rather than a normalised prefix. Both are tabled under *Decisions*.

### What shipped

| Area | Behaviour |
|------|-----------|
| Discovery | The prompt profile admits `muxcode help` and `muxcode help <topic>`; bare `muxcode` stays refused |
| Pattern form | Every `muxcode` subcommand is admitted as `X` and `X *`, closing the prefix hole through which `status*` admitted `muxcode statusboard` |
| The pin | `TestPromptProfilePin` (`tools/muxcode/main_test.go`), against the real subcommand table and router, with three negative controls |
| Docs | `docs/agents.md`, Tool profiles: the prompt profile's discovery affordance |
| The test | `scripts/test-prompt-profile.sh`: 29 passed, 0 failed, floor 29, through the harness's own matcher |

### Left as found

- Bare `muxcode` printing usage for an agent instead of opening the launcher — the deferred
  option (b), no spec filed.
- The shell-chaining allowlist gap, tracked as MUX-197.
- Why `test-prompt-mode.sh` section 5's live intents fail — the open question under *Notes*.

Unparked 2026-11-24 on the user's decision (option A, `prompt` profile only), relayed by edit and
recorded above.
