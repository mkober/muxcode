# MUX-197: Guard Rules and the Local-LLM Allowlist Are Bypassable by Command Shape

**Tracking:** [mkober/muxcode#100](https://github.com/mkober/muxcode/issues/100)

The PreToolUse delegation guard matches a prohibited command only by **prefix of the first
statement**, after one leading `cd … &&` and any leading `VAR=value` assignments. A wrapper, a path to
the binary, a later statement, extra whitespace or an obfuscated program word all run a prohibited
command without matching a rule. The local-LLM executors' tool allowlist has the mirror-image gap: its
glob `*` spans `;`, `|`, `&&` and newlines, so an allowed prefix admits whatever follows it.

## Context

### Source and standard of evidence

Filed 2026-09-28 on the user's instruction relayed by edit (brief `/tmp/pr99-defect.md`). Found by
the PR #99 review loop (run `1790643708-80-pr-review-fix-ae14db99`; the review node failed on two
must-fix bypasses: whitespace and encoded attached `env` options). PR #99 tried a fix
(`bus/command_shape.go`: `plainCommand` plus a `mentionsProgram` denylist); every review round found a
new bypass, so the user narrowed PR #99 to its `gh issue` carve-out and filed the pre-existing class
here. Mechanism read by plan from code at `cc05693` plus the narrowed working tree.

Every shape below is **pre-existing on main** — none was introduced by the carve-out, whose own
admission test (`exceptApplies`) refuses all of them (see [Hooks](../../hooks.md#hook-guard-edit-guard)).

### Observed — guard bypasses (`checkAgainstRules`, `bus/hook.go`)

| Class | Shapes that run a prohibited command unmatched |
|-------|-----------------------------------------------|
| Wrapper | `env gh pr merge 1`, `command gh pr merge 1`, `timeout 30 gh pr merge 1`, `xargs gh pr merge < f`, `bash -c "gh pr merge 1"`, `env -S 'gh pr merge 1'`, `env -S$'\x67h\x20pr\x20merge\x201'` |
| Path to the binary | `/opt/homebrew/bin/gh pr merge 1` |
| Later statement | `ls; gh pr merge 1`, `(ls; gh pr merge 1)`, `X=$(gh pr merge 1) ls` |
| Whitespace | `gh<TAB>pr merge 1`; `git  commit -m x` misses plan's `git commit` prefix (edit's blanket `git ` prefix still catches it) |
| Obfuscated program word | `$'\x67h' pr merge 1`, `{gh,} pr merge 1`, `/usr/bin/g? pr merge 1` |

### Observed — allowlist bypasses (`isBashAllowed`, `bus/tools.go`, `harness/tools.go`)

| Pattern | Also admits |
|---------|-------------|
| `Bash(git status*)` (build, test, review profiles and others) | `git status; git push` |
| `Bash(gh issue list*)` (plan's profile, `bus/profile.go:647`) | `gh issue list; gh pr merge 1` |

### Mechanism — verified

| Fact | Where |
|------|-------|
| Delegation rules exist for **edit and plan only**; every other role has none to bypass | `guardRulesForRole`, `bus/hook.go:1006` |
| The matcher strips one `cd … &&` and leading assignments, then `strings.HasPrefix` per rule — no statement splitting, no wrapper or path handling, no whitespace normalization | `checkAgainstRules`, `bus/hook.go:1478` |
| The allowlist is a whole-line glob in which `*` matches any sequence, metacharacters included | `isBashAllowed` / `globMatch`, `bus/tools.go:203`, `harness/tools.go:196` |
| The allowlist is the only gate for the local-LLM executors — there is no PreToolUse guard on that road | `bus/executor.go:90`, `harness/executor.go:99` |
| The two modules share no code, so a fix to the allowlist belongs in both | `CLAUDE.md` (stdlib only, separate modules) |

### Blast radius

| Road | What still holds | What the bypass reaches |
|------|------------------|-------------------------|
| Bus-routed mutations | `CheckCommitAuthority` refuses a `commit` send from any role but edit; `CheckAtlassianAuthority` gates the `muxcode atlassian` writes; gate authority guards graph dispatches | — |
| Direct shell execution by edit or plan | nothing — the guard is the only check | `git push`, `gh pr merge`, a build, test or deploy the role is told to delegate |
| Local-LLM agents | nothing — the allowlist is the only check | anything appended to an allowed prefix |

The guard was designed as a **delegation nudge**, not a security boundary: it stops an agent that
reaches for the wrong command by habit. It does not stop one that works around it. The spec should
keep that scope explicit rather than promise a boundary static matching cannot deliver (compare
[MUX-157](./MUX-157-role-boundary-an-agent-can-ignore.md)).

### Why the PR #99 approach failed

A denylist over arbitrary shell has to recognise every spelling of a program. Each PR #99 review
round found one it missed: attached `env -S` options, `$'…'` escapes, tab separators, brace and glob
program words. A real shell parser is ruled out by the stdlib-only constraint, and a partial one is
the thing that kept failing.

## Decisions (user, 2026-11-24)

The user's explicit choices, relayed by edit. The spec was parked because its Phase 1 presented
options A–D and no decision was recorded; both are now made.

| # | Question | Decision |
|---|----------|----------|
| D1 | The delegation guard for edit and plan | **Option D — accept and document.** The guard keeps prefix matching and its shape gaps. It is a delegation nudge; the bus authority checks (`CheckCommitAuthority`, `CheckAtlassianAuthority`, gate authority) are the boundary. No guard matcher change ships |
| D2 | The local-LLM allowlist | **Option B — plain commands only.** `isBashAllowed` admits a line only when it is a plain command (the `exceptApplies` shape) that matches a pattern |

**Cost accepted with D1:** the direct-execution row of the blast radius stays open — an edit or plan
agent that works around the guard by command shape is not stopped by it. The docs say so.

**Cost accepted with D2:** local-LLM agents lose pipes, redirects, `;`, `&&` and `$` in Bash calls.
A definition body or harness prompt that tells a local agent to run a compound line has to be
rewritten to plain commands, in the same change.

## Requirements

### Acceptance criteria

- [x] Every guard shape in the first Observed table has a test pinning today's behaviour (the
      prohibited command runs unmatched), named as the documented gap it is — so a later change to
      the matcher shows up as a diff in expectations, not as a surprise
- [x] Every allowlist shape in the second Observed table is refused by `isBashAllowed` in **both**
      modules (`bus/tools.go`, `harness/tools.go`)
- [x] Negative control for each refused allowlist shape: the nearest plain command still passes
      (`git status`, `git status --short`, `gh issue list --state open`)
- [x] Negative control: every Bash line the local-agent definitions and harness prompts tell a
      local agent to run still passes the plain-only allowlist — found by reading
      `agents/harness/` and the harness prompt builder, each line listed in the test
- [x] `docs/hooks.md` and `docs/agents.md`: the Known-gaps note states the guard's gaps as accepted
      (D1) and names the bus authority checks as the boundary; the Allowlist-gap note is replaced by
      the plain-only rule and what local agents lose (D2)
- [x] The guard's documented scope stays "delegation nudge"; no doc claims it is a security boundary

### Technical approach

- **Guard (D1).** No matcher change. Phase 1's table-driven tests pin the gaps; Phase 3 documents
  them as accepted.
- **Allowlist (D2).** `isBashAllowed` first asks whether the line is plain — one statement, no
  `;`, `|`, `&`, redirect, `$`, backtick, subshell, brace or newline — and only then glob-matches
  it. (*"Subshell, brace" superseded 2026-11-28: the `exceptApplies` shape refuses neither, and
  the user's D2 names that shape — see Findings for Phase 1.*) The plain test is the one `exceptApplies` already applies in `bus/hook.go`; the harness is a
  separate module with no shared code, so it carries its own copy and a test asserting the two agree
  on one shared table of lines.

The options as weighed (D and B chosen):

| Option | Idea | Cost |
|--------|------|------|
| A. Allowlist-only for sensitive programs | For `git`, `gh` and deploy tools in edit/plan, admit only plain lines matching an explicit allowlist; refuse any non-plain line that names the program anywhere, or runs a wrapper, fail-closed | Refuses some legitimate compound read commands; the "names the program" test was PR #99's weakest point |
| B. Plain-only local-LLM allowlist | `isBashAllowed` admits only a plain line (the `exceptApplies` shape) that matches a pattern | Local agents lose pipes, redirects and `$`; needs the user's call |
| C. Refuse-unknown-shape in edit/plan | Any line with a metacharacter, wrapper or non-literal program word is refused outright, whatever it runs | Largest behaviour change for the orchestrator; may break the definitions' own sequences |
| D. Accept and document | Keep prefix matching, document the gaps, rely on role instructions plus the bus-level authority checks | The direct-execution row of the blast radius stays open |

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/hook.go` | `checkAgainstRules`, `exceptApplies`, `editGuardRules`, `planGuardRules` |
| `tools/muxcode/bus/tools.go` | `IsToolAllowed`, `isBashAllowed`, `globMatch` |
| `tools/muxcode-llm-harness/harness/tools.go` | The harness copy of the allowlist matcher |
| `tools/muxcode/bus/profile.go` | Role tool profiles (the allowlist patterns) |
| `tools/muxcode/bus/hook_test.go`, `bus/tools_test.go`, `harness/tools_test.go` | Tests |
| `docs/hooks.md`, `docs/agents.md` | Known-gaps notes |

## Implementation

### Phase 1: Pin

- [x] Table-driven guard tests for every shape in the first Observed table, asserting today's
      behaviour (not matched) and labelled as accepted gaps (D1)
- [x] Table-driven allowlist tests for both rows of the second Observed table, in both modules,
      asserting today's behaviour (admitted) — Phase 2 flips them in the same change, so the suite
      is never left red
- [x] List every Bash line the local-agent definitions (`agents/harness/`) and the harness prompt
      builder tell a local agent to run; record here any that is not plain — recorded in
      [Findings for Phase 1](#findings-for-phase-1)

### Phase 2: Plain-only allowlist (D2)

- [x] `isBashAllowed` in `bus/tools.go` refuses a non-plain line before glob matching; Phase 1's
      allowlist expectations flip
- [x] The same in `harness/tools.go`, with one shared table of lines asserted in both modules so the
      two copies cannot drift
- [x] Rewrite any non-plain line found in Phase 1 to plain commands, in the same change — two
      groups became recorded local-agent limits instead, on edit's call
- [x] Negative controls: `git status`, `git status --short` and `gh issue list --state open` pass;
      every listed definition line passes
- [x] A refused line's tool result says why (not plain) and names the plain alternative, so a local
      model is not left retrying the same shape

### Phase 3: Docs (D1 and D2)

- [x] `docs/hooks.md`: the Known-gaps note reads as an accepted limit — the shapes, the statement
      that the guard is a delegation nudge, and the bus authority checks as the boundary
- [x] `docs/agents.md`: the Allowlist-gap note is replaced by the plain-only rule and its cost to
      local agents
- [x] `CLAUDE.md`: one clause on the local-LLM allowlist being plain-only, if the harness paragraph
      is the place the next reader would look

### Phase 4: Integration test

- [x] Create `scripts/test-guard-command-shape.sh` (hermetic, scratch bus, muxcode built from the
      tree): feed each guard shape to `muxcode hook guard` as edit and as plan and assert it is
      **allowed** — the accepted gap, pinned — with the plain prohibited command (`gh pr merge 1`,
      `git push`) denied beside it as the control showing the guard still works
- [x] Run the local-LLM executor's allowlist over the second Observed table through the binary and
      assert each compound line is refused and each plain neighbour admitted — through both
      executors by scratch drivers, since no CLI entry point runs the check alone (see Findings
      for Phase 4)
- [x] Negative control: a build of a scratch copy with the plain test removed from `isBashAllowed`
      admits `git status; git push`, which the assertion above rejects
- [x] Coverage floor so a skipped section cannot report green — floor 53
- [x] Run the script and record pass/fail counts in this spec — third run, 2026-11-28
      23:39, run agent reply `1795927198-run-9870733e`: 53 passed, 0 failed

## Related

- [MUX-157](./MUX-157-role-boundary-an-agent-can-ignore.md) — a role boundary an agent can ignore
  is not a boundary; the same class, for authoring
- [Hooks — hook guard](../../hooks.md#hook-guard-edit-guard) — the matcher, the carve-out and the
  Known-gaps note
- [Agents — tool profiles](../../agents.md#tool-profiles) — the allowlist-gap note

## Notes

- The Mechanism table's line numbers are as filed (2026-09-28). On 2026-11-24 the functions stand at
  `guardRulesForRole` `bus/hook.go:1405`, `checkAgainstRules` `:1877`, `exceptApplies` `:1927`,
  `isBashAllowed` `bus/tools.go:203` and `harness/tools.go:196`; the Known-gaps notes are at
  `docs/hooks.md:137` and `docs/agents.md:607`.
- Whether any local-agent definition line is non-plain today was not checked at the decision;
  Phase 1's third step establishes it.

## Findings for Phase 1

### The Bash lines local agents are told to run (2026-11-28)

Read by the worker in `agents/harness/*.md` and
`tools/muxcode-llm-harness/harness/prompt.go`, then checked by plan with a search of both for
every line carrying `;`, `|`, `&`, `$`, `<` or `>`. "Plain" is the `exceptApplies` shape
(`bus/hook.go`): none of `;` `|` `&` `` ` `` `$` `<` `>`, no newline, tab or other control
whitespace, optionally behind one `cd <path> &&`.

**Not plain — Phase 2 rewrites these in the same change:**

| Where | Role | Line | What makes it not plain |
|-------|------|------|-------------------------|
| `code-builder.md:12-13`; `prompt.go:136`, `:139` | build | `./build.sh 2>&1`, `make 2>&1`, `go build ./... 2>&1`, `npm run build 2>&1` | The redirect only |
| `test-runner.md:11-12`; `prompt.go:151` | test | `./test.sh 2>&1`, `go test -v ./... 2>&1`, `npm test 2>&1`, `make test 2>&1` | The redirect only |
| `code-reviewer.md:9-10`; `prompt.go:163`, `:164`, `:168` | review | `git diff 2>&1`, `git diff --cached 2>&1`, `git diff main...HEAD 2>&1` | The redirect only |
| `prompt.go:203` | deploy | `cdk diff 2>&1` | The redirect only — **found by plan, not in the worker's list** |
| `prompt.go:182-188` | review | `cat > /tmp/muxcode-review-findings.txt << 'FINDINGS' … FINDINGS`, then `muxcode log review "…" --output-file …` | Redirect, heredoc and newlines. The `muxcode log` line is plain |
| `autonomous-agent.md:59-61` | auto | `echo "{KEY}" > "${MUXCODE_BUS_DIR:-$(muxcode bus-dir)}/agent-current-story"`, and the same for `agent-phase` and `agent-stories-done` | Redirect, `$` expansion and command substitution — **found by plan** |
| `planner.md:50` | plan | `tmux send-keys -t "${BUS_SESSION}:plan.0" ":e <filepath>" Enter` | `$` expansion — **found by plan** |

The `2>&1` loses nothing when dropped: both executors run `bash -c` and capture stdout and
stderr together.

The three rows plan found have no plain rewrite as obvious as dropping a redirect. The review
heredoc's alternative is the `write_file` tool, which needs the review profile to allow a write
to `/tmp`. The auto agent's three state files and the planner's Neovim line each need a value
the agent cannot name without `$` — a subcommand that writes the file or resolves the session, a
literal the prompt fills in, or dropping the step for local agents. Phase 2 chooses.

**Plain only under the `exceptApplies` shape — these turn on one choice Phase 2 must make:**

| Where | Line | Carries |
|-------|------|---------|
| `prompt-agent.md:20`, `:36` | `muxcode graph create --json '<json>'` | `{` `}` always; possibly `$` or `&` inside message text, which no plain rule admits |
| `autonomous-agent.md:15` | `muxcode atlassian jira search "assignee = currentUser() AND status = 'To Do' …"` | `(` `)` and quotes |
| `prompt.go:148`; `test-runner.md:10` | `cd tools/muxcode-llm-harness && go test ./...` | `&&` after a `cd` — plain under `exceptApplies`, refused by a rule that refuses every `&` |

**Plain, no change:** every other `muxcode inbox`, `memory`, `send`, `atlassian jira
read|transitions`, `graph`, `status`, `tasks`, `workflow` and `spec` line, and `git status`,
`git diff`, `git log --oneline -10`, `git add -A`, `git commit -m "…"`, `git push origin HEAD`,
`gh pr create --title "…" --body "…"`. Angle-bracket placeholders such as `<id>` are text the
model replaces, not redirects.

### The spec disagrees with itself on what "plain" refuses

The user's D2 says a plain command is "the `exceptApplies` shape". The Technical approach, written
by plan, lists "subshell or brace" among what the plain test refuses. `exceptApplies` refuses
neither a parenthesis nor a brace in the command itself. The decision is the user's and the
gloss is not, so the decision's wording governs unless the user says otherwise. Read that way:

- `(ls; gh pr merge 1)` and `X=$(…) ls` are still refused, by their `;` and `$`.
- `muxcode graph create --json '{…}'` and the Jira search with `currentUser()` stay admitted.
- A brace or parenthesis cannot chain a second command without `;`, `|`, `&`, `$` or a backtick,
  all of which are refused. What it can do is expand an argument, as in `git status {a,b}`.

Refusing braces would break `graph create` for the prompt agent and would need the JSON routed
through a file or stdin.

### Edit's calls, 2026-11-28 — flagged for the user

Made by edit under the user's standing autonomy for run 1795811929. **Not user decisions; the
user may overrule either.**

| # | Call | Plan's note |
|---|------|-------------|
| 1 | The user's D2 governs: plain is the `exceptApplies` shape. Braces and parentheses are not refused, and `graph create --json` keeps working | This follows the decision's own words. The Technical approach's "subshell or brace" is superseded |
| 2 | Rewrite, never widen. Review's findings heredoc and the auto agent's three state-file lines become the harness write tool; the planner's `tmux send-keys` line becomes `muxcode deliver` or a `muxcode` subcommand. A line that still has no plain form is recorded as a known local-agent limit, never an allowlist exception | Two premises to check in Phase 2, below |

**Two premises of call 2, read in the code, for Phase 2 to settle:**

- `muxcode deliver <role>` injects a role's pending inbox messages into its agent pane
  (`cmd/deliver.go`). It does not open a file in the plan window's Neovim pane, which is what
  the planner's line does. Of the two options edit names, only a new subcommand does that job;
  otherwise the step is a recorded limit.
- The write tool takes a literal path. The auto agent's three files live under the bus
  directory, which the agent learns from `muxcode bus-dir` — a plain command it can run first
  and then paste the result. Each role's profile must also allow the write tool: review's and
  auto's were not checked here.

**Edit's follow-up calls, 2026-11-28 — also not user decisions:**

- The planner's `tmux send-keys` line takes the recorded local-agent limit. No new subcommand.
- Review and auto use the write tool only where the role's profile already allows it; where it
  does not, that line is also a recorded limit. No profile is widened for it.

### Pins written

`tools/muxcode/bus/command_shape_test.go` (`TestGuardShapeGapsAccepted`,
`TestAllowlistCommandShape`) and `tools/muxcode-llm-harness/harness/command_shape_test.go`
(`TestAllowlistCommandShape`). No production file changed in this phase.

| Test | What it pins |
|------|--------------|
| `TestGuardShapeGapsAccepted` | All 16 shapes of the first Observed table pass `checkAgainstRules` unmatched for edit and plan (`git  commit -m x` for plan only). Controls: plain `gh pr merge 1` and `git push` are blocked for both roles, and edit blocks the doubled-space `git  commit` |
| `TestAllowlistCommandShape` (`bus`) | Through the real default profiles, `git status; git push` (review) and `gh issue list; gh pr merge 1` (plan) are admitted today, as are the three plain neighbours |
| `TestAllowlistCommandShape` (harness) | The same five lines over literal patterns, against the harness's own matcher |

**Verified 2026-11-28.** `./test.sh` ran 23:05–23:07, after the test files were written at 23:03
(log `/tmp/muxcode-test-logs/20261128-230556-98455/`): 0 failures, `bus` and the harness
uncached, all three tests passing. Review (`/tmp/muxcode-review-1795925269.txt`): 0 must-fix, 0
should-fix, 0 nits, static only. Ticked: Phase 1's three steps and criterion 1. The allowlist
rows assert the gap as it stands; Phase 2 flips them.

## Findings for Phase 2

**The matcher.** The plain test is extracted from `exceptApplies` into `plainRest`
(`bus/hook.go`); `exceptApplies` calls it, behaviour unchanged. `isBashAllowed` in
`bus/tools.go` refuses a line `plainRest` rejects before any glob is tried. The harness carries
its own copy of both in `harness/tools.go`. The Phase 1 pins flipped: `git status; git push` and
`gh issue list; gh pr merge 1` are now refused in both modules, the three plain neighbours still
admitted.

**One table, two modules.** `tools/muxcode/bus/testdata/plain-commands.txt` holds 30 lines, 13
plain and 17 refused. `TestPlainCommandTable` in each module reads that one file and requires
both the module's `plainRest` and its `IsToolAllowed` under `Bash(*)` to give each line's
verdict; fewer than 20 rows fails as a truncated table.

**The refusal text** (`bashRefusal`, both modules). It keeps "not allowed by tool profile", which
the harness trace classifies on. A non-plain line also gets the reason and a plain form: the
exact rewrite for a trailing `2>&1` ("Run `./build.sh` instead — the result already includes
stderr"), otherwise "Run each command as its own call, and write files with the write_file
tool". A plain line refused only by its pattern gets the bare refusal — the negative control.

**What became of Phase 1's non-plain lines:**

| Line | Outcome |
|------|---------|
| The `2>&1` fallbacks for build, test, review and deploy | Redirect dropped, in `agents/harness/` and the harness prompt builder; a plain-commands rule added to both definitions and to `LocalLLMInstructions` |
| Review's findings heredoc | One plain line: `muxcode log review "<summary>" --exit-code 0 --output "<findings on one line>"`. No profile widened |
| The auto agent's three state-file writes | **Recorded limit.** `autonomous-agent.md` now says a local agent cannot write them and names the story, phase and count in its reply instead |
| The planner's Neovim line | **Recorded limit.** `planner.md` now says not to open the file and to name it in the reply |
| The shared prompt's console-logging recipes (`bus/prompt.go`) | Replaced, for a local agent only, by a plain-commands note — not in Phase 1's list, found by the worker |

**The negative controls**, all passing: `TestDefinitionCommandsArePlain` (every listed line of
`agents/harness/*.md` is still in its file and is plain), `TestPromptCommandsArePlain` (every
code-block line of the harness prompt builder, for six roles) and
`TestLocalSharedPromptCommandsArePlain` (the same for the `muxcode agent` road's shared prompt).

### Held open: the prompt agent can no longer create a template that uses `${intent}`

Found by plan reading `agents/harness/prompt-agent.md`, not in the worker's report.

- The definition tells the prompt agent that "`${intent}` in messages interpolates the run's
  intent argument", and to write a template with `muxcode graph create --json '...'`.
- A template whose message carries `${intent}` puts a `$` on that line, and `plainRest` refuses
  any `$`, quoted or not. The call is refused.
- The other form, `graph create <file>`, needs a file, and the prompt profile has no write tool.
- The control test passes all the same: it lists `muxcode graph create --json '<json>'` and
  replaces the placeholder with `X` before testing, so the line it checks never holds the JSON
  the definition tells the agent to compose.

So the prompt agent's create road is closed for any template using a placeholder — which is
most useful ones — and the refusal it gets says to "write files with the write_file tool", which
that role does not have. Whether the builtin placeholders other than `${intent}` are affected the
same way follows from the same `$` rule.

The user accepted losing `$` in D2; this consequence was not on the table then. Under edit's
call 2 a line with no plain form is a recorded limit. Neither has happened yet: the definition
still advertises the road, and no test pins the refusal. Phase 2's negative-control step and
criterion 4 stay open until one of these holds:

- the limit is recorded in `prompt-agent.md` and pinned by a table row or test showing
  `graph create --json` with `${intent}` refused, on a recorded call that the loss is accepted; or
- a plain road for the JSON exists (a placeholder spelling without `$`, or another input form
  the prompt profile can use).

**Edit's call, 2026-11-28 — not a user decision; flagged for the user.** The first: the loss is
accepted as a local-agent limit, with no quote-aware widening of the plain test. For the next
implement pass:

- [`agents/harness/prompt-agent.md`](../../../agents/harness/prompt-agent.md) states that an
  inline `graph create --json` template may not use `${…}` interpolation — it is refused on the
  local road — and tells the agent to use a saved template with arguments instead.
- The negative control pins a real template carrying `${intent}` as **refused**, in place of the
  line with its JSON swapped for `X`.

The held step and criterion 4 tick once both are in the tree, the suite has run on them and
review is clean. One thing for that pass to check: the definition's sentence that "`${intent}` in
messages interpolates the run's intent argument" must not be left standing beside the new limit
as advice the agent cannot follow.

**Superseded the same day — edit's call, not a user decision; flagged for the user.** The worker
found a plain road, and edit accepts it in place of the recorded limit. Still no widening of the
plain test and no allowlist exception.

*The road:* in the `--json` argument, spell each `$` as the JSON escape `\u0024`. The line then
carries no literal `$`, so it is plain; inside single quotes the shell passes the escape through
untouched; JSON decodes it, so the template is stored with `${intent}`.

Read in the tree by plan, 23:24:

| Where | What |
|-------|------|
| `agents/harness/prompt-agent.md` | A new rule with a worked example: spell every `$` as `\u0024`, including in JSON copied from `graph export`; a literal `$` anywhere on the line is refused. It sits after the `${intent}` sentence and tells the agent how to write it, so that sentence is no longer advice it cannot follow |
| `bashRefusal`, both modules | A `graph create` refused for its `$` now names the `\u0024` spelling, instead of the write tool the prompt role lacks |
| `TestGraphCreateDollarEscape` (`bus`) | The escaped line passes the real prompt profile, `ParseGraph` decodes its message to `${intent}`, and the marshalled template carries `${intent}`. Control: the same line with a literal `$` is refused and its refusal names the spelling |
| The shared table and `definitionCommands` | A plain row with the escaped template; the definition list holds the full escaped example line rather than JSON swapped for `X` |

This is the second of the two closing conditions above — a plain road exists — and it is pinned
with a real template on both sides. The same spelling would carry an `&`, `<` or `>` in message
text (`\u0026`, `\u003c`, `\u003e`); the definition names only `$`.

**Closed 2026-11-28.** `./test.sh` ran 23:25–23:26 on this tree, after the last edit at 23:24
(log `/tmp/muxcode-test-logs/20261128-232511-73425/`): 0 failures, `bus` and the harness
uncached, `TestGraphCreateDollarEscape`, `TestPlainCommandTable`,
`TestBashRefusalNamesPlainForm` and `TestDefinitionCommandsArePlain` passing. The shared table
is now 32 rows, with the escaped template as plain and the literal-`$` one as refused. Review
(`/tmp/muxcode-review-1795926424.txt`): 0 must-fix, 0 should-fix, 1 nit, static only. Ticked:
Phase 2's negative-control step and criterion 4.

**Review's nit, and a hazard for anyone editing these files.** An editing tool that decodes
JSON escapes turns the six characters of the escape into a bare `$`, silently. It did so in
this section as plan first wrote it — corrected, and checked byte for byte — and review reports
the same in the comments of `bashRefusal` and `TestGraphCreateDollarEscape`, which read "spells
`$` as `$`". Edit corrected those comments at 23:28, comment-only, to spell the escape in words
(backslash, `u`, `0024`); `./test.sh` has not run since. The code and the
definition hold the real escape: the tests would fail otherwise, since the fixture guard rejects
a line with a literal `$`.

**Verified 2026-11-28.** `./test.sh` ran 23:17–23:19, after the last edit at 23:16 (log
`/tmp/muxcode-test-logs/20261128-231732-2449/`): 0 failures, nothing cached, every test named
above passing in its module. Review (`/tmp/muxcode-review-1795925965.txt`): 0 must-fix, 0
should-fix, 0 nits, static only; it did not raise the `${intent}` point. Ticked: four of Phase
2's five steps and criteria 2 and 3.

## Findings for Phase 3

Written 2026-11-28: the `docs/` part by plan, the `CLAUDE.md` clause by the worker.

| File | Change |
|------|--------|
| `docs/hooks.md`, the Known-gaps note | Now an accepted limit under the user's D1: the guard as a delegation nudge and not a security boundary, a table of the five shape classes, the bus authority checks as the boundary, the accepted cost for a direct `git` or `gh` call, and `TestGuardShapeGapsAccepted` as the pin. Its sentence that the allowlist shares the gap is replaced — the allowlist is plain-only |
| `docs/agents.md`, Tool profiles | The Allowlist-gap note is replaced by the plain-only rule: what plain means, what is not refused, the shared table, what a local agent loses, what changed with it, and the two recorded limits |
| `docs/agents.md`, the prompt-profile paragraph (MUX-173) | Its last sentence said `muxcode status && <anything>` still passes. That is no longer true; it now says the chain is refused |
| `CLAUDE.md`, the Local LLM harness paragraph | One clause: plain-only on both local roads, `plainRest`, the shared table, the plain-form refusal, the JSON escape |

**A fact the docs now state, pre-existing and not fixed here.** The auto profile grants
`Write(*)` and `Edit(*)`, but `hasToolPattern` — in both modules — recognises only the literal
`Write` and `Edit`. On the local roads the auto agent therefore has no write tool at all, and had
none before this spec. That is why its state files became a recorded limit rather than a
write-tool call. No defect is filed for it.

**Not changed.** The completed MUX-173 spec says the shell-chaining gap "is unchanged"; that was
true when it closed and is left as written.

Checked for criterion 6: across `docs/hooks.md`, `docs/agents.md`, `docs/architecture.md`,
`CLAUDE.md` and `README.md`, "security boundary" appears twice — the Known-gaps note saying the
guard is not one, and the prompt profile's allowlist, which is. Ticked: Phase 3's three steps
and criteria 5 and 6.

## Findings for Phase 4

`scripts/test-guard-command-shape.sh` — hermetic, muxcode built from the tree, edit and plan
pinned to Claude so `hook guard` judges them, no daemon, tmux or model.

| Section | Checks | What it shows |
|---------|--------|---------------|
| A | 39 | Each of the 15 guard shapes, fed to the real `muxcode hook guard` as edit and as plan, is allowed — the accepted gap — plus plan's doubled-space `git  commit`. Controls: plain `gh pr merge 1` and `git push` are denied for both roles, and edit denies the doubled-space commit. Three more controls on the verdict itself: a guard exiting 3 with no output reads as an error, not as allowed; a guard crashing on one shape reads as an error with its stderr kept; that same wrapper still passes another shape |
| B | 10 | Through both local executors, `git status; git push` and `gh issue list; gh pr merge 1` are refused as not plain and nothing runs; `git status`, `git status --short` and `gh issue list --state open` run |
| C | 4 | Negative control: copies of both modules with the plain test removed from `isBashAllowed` admit each compound line and run its second statement |

**How section B reaches the executors — a difference from the step's "through the binary".**
No `muxcode` command runs the allowlist check alone, so each executor is driven by a scratch
test in a copy of its module: the bus `ToolExecutor` over the default profiles, and the harness
`Executor` over the patterns the harness's own `BusClient.ResolveTools` reads from the built
`muxcode tools`. `git` and `gh` on the executor's PATH are stubs recording their arguments, so
"nothing ran" and "it ran" are read from what reached them. Only the harness half passes
through the built binary.

**Runs.** First (task `1795926945-spawn-840c948d-5e9ca7d5`): 36 and 14, B and C failing on a
path collision inside the script. Second (task `1795927009-spawn-840c948d-49e1ae9c`): 50 and 0.
Review then raised that an allowed verdict was read from empty output alone, so a guard that
failed silently would have passed; the verdict helper and its three controls were added. Third,
23:39, log `/tmp/test-guard-command-shape-run3.log`: **53 passed, 0 failed, floor 53.**

**Limits.**

- Section A proves the guard still lets the 16 shapes through. That is the decision, pinned; it
  is not a defence.
- The plain test's own breadth is covered by the 32-row shared table in the unit tests, not by
  this script, which carries the two compound lines of the second Observed table.

**Verified 2026-11-28.** The script's log (23:39:55) postdates its last edit (23:39:33). No
production file changed after 23:28, and those 23:28 changes were comments only. `./test.sh`
ran at 23:40 (log `/tmp/muxcode-test-logs/20261128-234042-27848/`): 0 failures. Review
(`/tmp/muxcode-review-1795927250.txt`): 0 must-fix, 0 should-fix, 0 nits, static only. Ticked:
Phase 4's five steps.

## Status

**Complete** — closed out 2026-11-28 by `55-defect-backlog-loop` run 1795811929 at 22/22: 6
acceptance criteria and 16 phase steps, none open, none deferred.

**For the user.** Three calls were made by edit during the run and have not been confirmed.
They are tabled in Findings for Phases 1 and 2:

- Plain is the `exceptApplies` shape as D2 says, so braces, parentheses and quotes are not
  refused.
- A local-agent line with no plain form becomes a recorded limit, never an allowlist exception.
  Two did: a local auto agent no longer writes its state files, and a local planner no longer
  opens the file in Neovim.
- The prompt agent keeps `${intent}` in a created template by spelling the `$` as a JSON
  escape.

### What shipped

| Area | Behaviour |
|------|-----------|
| The guard (D1) | Unchanged. Its 16 shape gaps are pinned as accepted by `TestGuardShapeGapsAccepted` and documented as a limit; the bus authority checks are the boundary |
| The allowlist (D2) | `isBashAllowed` in `bus/tools.go` and `harness/tools.go` refuses any line `plainRest` rejects before glob matching. Both copies are held to one 32-row table, `bus/testdata/plain-commands.txt` |
| The refusal | `bashRefusal` keeps "not allowed by tool profile" and adds why and the plain form |
| Local-agent instructions | `agents/harness/` and both prompt builders show plain lines only; review logs with one `muxcode log` line |
| Docs | `docs/hooks.md` Known-gaps note, `docs/agents.md` plain-only rule, one clause in `CLAUDE.md` |
| The test | `scripts/test-guard-command-shape.sh`: 53 passed, 0 failed, floor 53 |

### Left as found

- A direct `git` or `gh` call by edit or plan that works around the guard by command shape is
  not stopped. That is D1's accepted cost.
- `hasToolPattern` recognises only a literal `Write` or `Edit`, so the auto profile's `Write(*)`
  grants no write tool on the local roads. Pre-existing; no defect filed.

Unparked 2026-11-24 on the user's decisions (D1 = D, accept and document; D2 = B, plain-only
allowlist).
