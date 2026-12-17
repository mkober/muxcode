# MUX-260: Measure Halt, Interrupt and Relaunch Survival per Provider

[MUX-243](../completed/MUX-243-a-halt-that-halts.md) shipped `muxcode halt <role>` and measured it
against the claude-stub only. What a halt does to a running Codex or OpenCode turn, and what work
survives a relaunch of either, is read from the code. This spec measures both against the real CLIs
and records the result.

## Context

### Origin

User decision 2026-12-16, relayed by edit, at MUX-243's verification: move the per-provider
measurement to its own backlog spec so MUX-243 can close. Three MUX-243 items are deferred here —
its first acceptance criterion and Phase 1 steps 1 and 3.

### What is known, and how

| Question | Claude | Codex | OpenCode |
|----------|--------|-------|----------|
| Does Escape end a running turn? | Yes, on the claude-stub (`test-halt` section I) | Not measured | Not measured |
| Is the agent left idle and taking new work? | Yes, on the claude-stub | Not measured | Not measured |
| Can a halt confirm the turn ended? | Yes — the pane reads idle | No: `IsIdle` always returns false, so `muxcode halt` exits 1 every time | No, the same |
| `muxcode reload`: what survives? | Measured: unread work is kept; after a halt nothing is | Read from code | Read from code |
| `muxcode kill` | Measured: resumes; after a halt starts fresh | Read from code: fresh | Read from code: fresh |
| Daemon health restart | Read from code | Read from code: fresh; `resume-ignored` if the pane still shows a session id | The same |
| `muxcode resume` | Read from code | Read from code: refused before the pane is touched (`resume.go`, `ErrResumeRefused`) | The same |
| Frozen-agent watchdog | Read from code | Not applied — Claude only | Not applied — Claude only |

`muxcode halt` withdraws the tasks and empties the inbox before it types the interrupt, and that
does not depend on the provider. The open risk is the running turn: if Escape does not end it, a
halted Codex or OpenCode agent keeps working, and only the exit status hints at it.

## Requirements

### Acceptance criteria

- [ ] For Codex and OpenCode, a measurement against the real CLI records whether the halt's
      interrupt ends a running turn, and whether the agent is then alive, idle and takes new work
- [ ] For each provider and each relaunch road that applies to it, a measurement records what
      survives: in-flight tasks, inbox rows, graph re-sends and the provider's own session — with
      and without a halt
- [ ] Each result names the CLI version and the road (hook-road or not, for Codex) it was taken on
- [ ] The table above is replaced by the measured one, and `docs/agent-bus.md`'s `muxcode halt`
      section is corrected wherever the measurement differs
- [ ] An interrupt that does not end the turn, or a result that contradicts a MUX-243 decision, goes
      to the user before anything is changed

### Technical approach

- **Real CLIs, not stubs.** A stub shows only what its author assumed about Escape. No Codex or
  OpenCode stub exists, and one would not answer the question.
- **Live and opt-in.** The script needs both CLIs installed and signed in, so it is a live-session
  script that skips a missing CLI by name. It still uses a private tmux server, a scratch bus and a
  scratch daemon.
- **Evidence the turn ended** cannot come from `IsIdle`. Use a long turn with a visible side effect,
  such as a loop appending a timestamp to a scratch file, and check that it stops.
- **Idle evidence is a possible follow-up, not part of this spec.** If the measurement shows a
  reliable signal, report it; teaching `muxcode halt` to read it is a separate change.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/halt.go` | `HaltAgent`, the idle wait and `HaltedResume` |
| `tools/muxcode/bus/tmux.go` | `TmuxDismissOverlay`, the interrupt key |
| `tools/muxcode/bus/provider_codex.go`, `provider_opencode.go` | `IsIdle`, always false for both |
| `tools/muxcode/bus/launch.go` | `RunAgentLaunchResume`, `applyResume` |
| `scripts/test-halt.sh` | The hermetic Claude script, the model for the harness |
| `scripts/fixtures/mux163-escape-matrix.txt` | Escape measurements on a real Claude composer (MUX-163); nothing on Codex or OpenCode |
| `docs/agent-bus.md` | `muxcode halt`, its exit-status table |

## Implementation

### Phase 1: The interrupt

- [ ] Codex: halt a role in a running turn; record whether the side effect stops, whether the
      process is alive, and whether it takes a new request
- [ ] OpenCode: the same
- [ ] Control for each: the same turn with no halt runs to its end

### Phase 2: Relaunch survival

- [ ] Codex and OpenCode: `reload`, `kill` and the daemon health restart, each holding one unread and
      one read-but-unanswered request, and a graph-owned dispatch
- [ ] The same roads after a halt: nothing is kept, delivered or re-sent
- [ ] Negative control: `muxcode resume <role>` on a Codex and an OpenCode role is refused with
      `ErrResumeRefused` and touches nothing (no relaunch, inbox and tasks unchanged)
- [ ] Claude, the roads MUX-243 read from code: the health restart, `muxcode resume` and the
      frozen-agent watchdog, with and without a halt

### Phase 3: Record

- [ ] Replace the table in this spec with the measured one, with CLI versions
- [ ] Correct `docs/agent-bus.md` where it differs
- [ ] Put any contradiction of a MUX-243 decision, and any turn the interrupt does not end, to the
      user

### Phase 4: Integration test

- [ ] Create `scripts/test-halt-providers.sh`, a live-session script covering Phases 1 and 2, with a
      coverage floor per provider and a missing CLI skipped by name
- [ ] Entry in `docs/integration-tests.md` under live-session scripts
- [ ] Run the script and record pass/fail counts and CLI versions in this spec

## Status

Backlog — filed 2026-12-16 by plan on the user's decision relayed by edit. No GitHub issue: this is
a measurement task, not a defect.
