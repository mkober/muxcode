# MUX-261: In a New Repo, Claude's Trust Dialog Is Read as an Idle Agent and the Startup Wake Answers "No"

**Tracking:** [mkober/muxcode#322](https://github.com/mkober/muxcode/issues/322)

The first muxcode session in a repo Claude Code has not trusted leaves its Claude agents dead at a
shell prompt. Each agent starts at Claude's workspace-trust dialog, whose pre-selected option is
"No, exit". muxcode's startup pass reads that pane as an agent ready for work and types the startup
wake into it. The wake's Enter confirms "No, exit", Claude quits, and nothing brings the agent back.
The user has to answer the dialog by hand in one pane and restart the whole session.

## Context

### Origin

User report, 2026-12-18, typed to edit and relayed to plan: "when starting a new muxcode session in
a new repo the permissions fail for the sub agents and the session has to be restarted in the repo
after the permissions are accepted in the edit agent."

### What was seen

Session `is-data-services`, a repo muxcode had not run in before, started 2026-12-18 11:23:28.

From the user's screenshot of window `serve`, pane 1, at 11:23:50 (described by edit; plan did not
see the image):

- Claude Code's trust dialog: "Quick safety check: Is this a project you created or one you
  trust?", then "This folder pre-approves 3 tool permissions in .claude/settings.json:
  `Bash(node --version*)`, `Bash(npm ls*)`, and `Bash(pnpm list*)`", with options "No, exit"
  (selected) and "Yes, I trust this folder".
- Under it: "Claude Code didn't start because this folder isn't trusted. Run claude again and
  choose Yes, or run it in another folder." and a bare shell prompt. The agent process had exited.

From the session's lifecycle log (`muxcode lifecycle show is-data-services`), read by plan:

| Time | Source | Event | Detail |
|------|--------|-------|--------|
| 11:23:28 | launcher | `project-init` | created `.muxcode/config`, `.claude/settings.json` (untracked) |
| 11:23:29–32 | agent | `launch` | plan, edit, serve, deploy, run, watch, commit on `claude`; build, test, review on `codex` |
| 11:23:29 | codex-trust | `codex-trust-added` | the repo trusted for Codex in `~/.codex/config.toml` |
| 11:23:32 | auto-accept | `agent-ready` | plan — three seconds after its launch |
| 11:23:33 | auto-accept | `startup-wake-full` | plan |
| 11:23:37 | auto-accept | `agent-ready` | serve |
| 11:23:40 | auto-accept | `startup-wake-full` | serve — ten seconds before the screenshot of its dead pane |
| 11:23:41–45 | auto-accept | `agent-ready`, `startup-wake-full` | deploy, run, watch, commit, in turn |
| 11:23:45 | auto-accept | `complete` | "All agents accepted" |

**There is no `trust-prompt` row from `auto-accept` anywhere in that log.** Every Claude role was
logged `agent-ready` and then sent a startup wake. A second launch at 11:25, after the user had
answered the dialog by hand, went the same way in the log and the agents came up.

### What muxcode does with the dialog today

muxcode already answers this dialog, and already knows it is dangerous:

- `ClaudeCodeProvider.ClassifyPane` (`bus/provider_claude.go`) returns `PaneTrustPrompt` when the
  pane ends at the live trust menu (`claudeTrustMenu`, a window of the last 6 non-empty lines), and
  treats a menu still being drawn as not ready, "because its `❯` option line would otherwise read
  as an idle composer".
- `AcceptClaudeTrust` presses Down until the "Yes, I trust this folder" line is highlighted, and
  only then sends Enter. Its comment records the earlier incident: "Claude Code 2.1.27x reordered
  the prompt to pre-select 'No, exit', so the old bare Enter quit every agent to its shell on
  launch in an untrusted repo (2026-09-23)".
- `AutoAccept` (`bus/launcher.go`) polls each window, logs `trust-prompt` when it answers one and
  `agent-ready` when the pane classifies as `PaneIdle`, and on `agent-ready` types the startup
  wake: text, then Enter.

So this is the 2026-09-23 failure again by another road: the dialog was not recognised, the pane
read as idle, and the wake's Enter landed on "No, exit".

### What is not established

- **Why the dialog was not recognised.** Not reproduced. The pane in the screenshot carries a
  paragraph the test fixture (`claudeTrustPane` in `bus/claude_trust_prompt_test.go`) does not
  have — "This folder pre-approves 3 tool permissions in .claude/settings.json: …" — and whether
  that variant also changes the options or footer is not known from the description. Other
  candidates: the pane was classified before the dialog had drawn, or the dialog's lines fall
  outside the 6-line window. The first phase measures it.
- **Whether muxcode causes the variant.** The three permissions the dialog names are exactly the
  ones `bus/project_init.go` writes for a detected `nodejs` project, and the log shows muxcode
  creating `.claude/settings.json` in the same second the session started (MUX-207). It is likely
  that muxcode's own file is what turns the plain dialog into the "pre-approves N tool permissions"
  one. Not verified.
- **Which keystroke answered "No".** The log points at the startup wake. The daemon's
  `inbox-notify` rows at 11:23:31–41 are a second candidate. Either way a typed injection reached
  a pane that was not an idle agent.
- **What happened in the plan and edit panes.** They were logged `agent-ready` and woken like the
  rest. The user says they accepted the dialog in edit's pane, so at least edit's dialog survived
  its wake; why it did and serve's did not is not known.
- **What agent health did afterwards.** Whether a resume-first relaunch was attempted on the dead
  panes, and whether it met the dialog again, was not looked at.

### Phase 1 measurements

Measured 2026-12-21 by the defect loop's worker with Claude Code 2.1.353: the real
`claude --dangerously-skip-permissions` in untrusted scratch repos, on a private tmux server at
120 by 40.

The dialog, identical with no `.claude/settings.json`, with the file `project_init.go` writes for
a Node.js project, and in a git repo:

```
───────────
 Trust this folder?
 /private/tmp/<dir>
 Files here can run code without asking. Learn more
 ❯ No, exit
   Yes, I trust this folder
 enter to confirm · esc to cancel
```

| Finding | Detail |
|---------|--------|
| Root cause | The footer is lowercase. `claudeTrustMenu` matched "Enter to confirm" case-sensitively, so the live dialog was never recognised; `claudeTrustMenuDrawing` rejected the footer line; the `❯ No, exit` row read as an idle composer, so the pane classified `PaneIdle`, `AutoAccept` logged `agent-ready` and the startup wake's Enter chose "No, exit" |
| The "pre-approves N tool permissions" paragraph | In no capture, with or without muxcode's init file: muxcode's init does not produce it on 2.1.353 |
| The screenshot's "Quick safety check" wording | An older layout. That variant is pinned by a fixture reconstructed from the screenshot's description, not from a capture |
| Drawing time | The dialog is complete in the first 0.5 s frame. Slow drawing was not the cause |
| After Enter on "No, exit" | "Claude Code didn't start because this folder isn't trusted." and "Run claude again and choose Yes, or run it in another folder.", then the shell prompt. The `❯ No, exit` row stays on screen, so before the fix `ClaudeCodeProvider.IsIdle` and `IsAlive` read the dead pane as idle and alive (found by review) |
| Which injection answered "No" | Not reproduced in a full session. Both the startup wake and the daemon's inbox notify passed the gate on this pane; the timing points at the startup wake first |
| `deliver --force` | Found by the integration script: it read `❯ No, exit` as parked input and sent its clearing keys (`C-e C-u C-a C-k`) into the dialog. Fixed in `ParkedInputText` |

### A decision this spec needed from the user

**Decided 2026-12-21: option A.** The user, typed to edit and relayed to plan: keep auto-accept and fix the recognition. muxcode answers Yes in every Claude pane; launching a session in a repo is the user's statement of trust. Option B is not built. The text below is the question as it was put.

muxcode answers "Yes, I trust this folder" on the user's behalf today, by design, in every Claude
pane. Edit's relayed acceptance asks for the opposite: one trust answer from the user, and muxcode
never auto-answers Yes, because trusting a folder is the user's decision. Both cannot hold:

| Option | Behaviour | Cost |
|--------|-----------|------|
| A. Keep auto-accept, fix the recognition | muxcode answers Yes in each pane, as it was built to | muxcode trusts a folder — including the permissions a `.claude/settings.json` in it pre-approves — without asking |
| B. The user answers once | muxcode holds the other Claude agents until one pane's dialog is answered by the user, then launches or relaunches the rest; a "No" leaves them not started and says so | One manual step on the first session in each new repo |

Launching a muxcode session in a repo may already be the user's statement of trust; that is the
argument for A. The phases below are written so that either answer fits: Phases 1 to 3 and 5 hold
under both, and Phase 4 is the one the decision shapes.

## Requirements

### Acceptance criteria

- [x] In a repo Claude Code has not trusted, a new session ends with every Claude agent running, without restarting the session — met hermetically (integration test sections A, P, R and D); the real-repo, full-session check is the post-merge item
- [x] No typed injection — startup wake, inbox notify, rescue or re-drive — is ever sent to a pane showing Claude's trust dialog, in any variant of it
- [x] A pane showing the trust dialog is never logged `agent-ready`
- [x] The "pre-approves N tool permissions" variant of the dialog is recognised as a trust prompt and answered, pinned by a fixture reconstructed from the reported 2026-12-18 screenshot, because Claude Code 2.1.353 no longer draws that layout (integration test section P) — reworded on the user's decision, 2026-12-21; it first asked for a fixture from a real capture
- [x] An agent that exited because its folder was not trusted is detected, reported to the user once with the reason, and not counted as started
- [x] Once trust is recorded, the agents that did not start are brought up without a session restart
- [x] The user's decision between options A and B is recorded here and built

### Technical approach

1. **Measure before fixing.** Capture the real dialog in an untrusted scratch repo, with and
   without a `.claude/settings.json` that pre-approves permissions, and find which step misread it.
2. **Close the hole whatever the cause.** A pane must not read as idle while trust text is on it
   and the agent has not got past it. Today an unrecognised variant falls through to `PaneIdle`;
   it should fall to "not ready" instead, so an unknown dialog costs a delay, not an exit.
3. **Recover.** Recognise "Claude Code didn't start because this folder isn't trusted" as its own
   state, distinct from a crashed agent, so health does not relaunch into the same dialog blind
   and the user is told what to do.
4. **Apply the user's decision** on who answers the dialog: option A, muxcode answers Yes.

The Codex cousin of this defect is
[MUX-164](../completed/MUX-164-codex-trust-prompt-reads-idle-wakeup-into-shell.md) (issue #81): a Codex trust prompt read
as idle and the wake typed into the shell it left behind. Its fix is the model for item 2.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/provider_claude.go` | `ClassifyPane`, `claudeTrustMenu`, `claudeTrustMenuDrawing`, `AcceptClaudeTrust` |
| `tools/muxcode/bus/claude_trust_prompt_test.go` | Trust dialog fixtures; has no "pre-approves" variant |
| `tools/muxcode/bus/launcher.go` | `AutoAccept`: `agent-ready`, startup wake |
| `tools/muxcode/bus/project_init.go` | Writes the `.claude/settings.json` whose permissions the dialog names |
| `tools/muxcode/bus/agent_health.go` | Relaunch of a dead agent |

### Related

- [MUX-207](../completed/MUX-207-xcode-project-compatibility.md) — session-start init, which creates `.claude/settings.json`
- MUX-164 — the same failure for Codex
- The 2026-09-23 incident recorded in `AcceptClaudeTrust`'s comment

## Implementation

### Phase 1: Measure

- [x] In a scratch repo Claude Code has not trusted, capture the trust dialog's pane text with no `.claude/settings.json`, and again with the file `project_init.go` writes for a `nodejs` project; record both captures here — see "Phase 1 measurements"; a third capture in a git repo was identical
- [x] Record whether the "pre-approves N tool permissions" paragraph appears only with that file, so whether muxcode's own init produces the variant — it appears in no capture on 2.1.353, with or without the file
- [x] Run `ClassifyPane` over both captures, and over the pane as it is being drawn, and record which input returns `PaneIdle` — before the fix the live dialog returned `PaneIdle` with either line highlighted; the dialog is complete in its first frame
- [x] Record which injection answered "No" in a reproduced first launch: the startup wake, the daemon's inbox notify, or both — recorded as not reproduced in a full session: both passed the gate on this pane, and the log timing points at the startup wake first
- [x] Record what agent health does with a pane that ends in "didn't start because this folder isn't trusted" — before the fix `IsIdle` and `IsAlive` read the exited pane as idle and alive

### Phase 2: Recognise the dialog, and never read it as idle

- [x] `ClassifyPane` returns `PaneTrustPrompt` for every captured variant; the fixtures are the real captures from Phase 1 — the 2.1.353 fixture is a real capture; the "pre-approves" fixture is reconstructed from the screenshot's description, since no capture of that older layout could be made
- [x] A pane carrying the trust dialog's text that is not a recognised live menu classifies as not ready, never `PaneIdle`; a pane where the dialog is answered and scrolled above a working composer still classifies as idle (control)
- [x] `AutoAccept` never logs `agent-ready` for such a pane and never sends it a startup wake
- [x] The injection guard refuses a typed injection into a pane showing the trust dialog (`injection-refused`), as it refuses a bare shell prompt; a real idle composer still receives one (control) — `deliver --force` also no longer sends its clearing keys into the dialog (`ParkedInputText`)

### Phase 3: Detect an agent that exited untrusted, and recover

- [x] A pane ending in "Claude Code didn't start because this folder isn't trusted" is classified as its own state, not as a crash and not as idle
- [x] It is reported once per session to the user through edit, naming the folder and what to do; it writes one lifecycle row per role
- [x] Agent health does not count it as a started agent, and does not relaunch it into the dialog repeatedly
- [x] Once the folder is trusted, the roles that did not start are launched without restarting the session, and each is verified started — as built: the daemon holds the exit until Claude's state file records the folder trusted, then makes one fresh, verified relaunch in the same pane (`claude-untrusted-relaunch`); edit included, since an agent that never started has nothing to resume

### Phase 4: Who answers the dialog

Shaped by the user's decision between options A and B above. Decided 2026-12-21: **option A**, so the option B half of the second item is not built.

- [x] Record the user's decision in this spec — option A, 2026-12-21
- [x] Option A: `AcceptClaudeTrust` answers every recognised variant, and still confirms nothing when "Yes" is not the highlighted line. Option B: no code path sends Enter to a trust dialog; the other Claude agents are held until the user has answered one, and a "No" leaves them not started and reported — option A built; option B not built
- [x] Whichever is chosen, the docs say plainly whether muxcode trusts a folder on the user's behalf — README "Workspace trust" and `docs/architecture.md` "Claude's folder-trust dialog (MUX-261)"

### Phase 5: Integration test

- [x] Create `scripts/test-claude-trust-first-launch.sh`: hermetic, a fake `claude` that prints each captured dialog variant and exits with the "didn't start" text when it receives Enter on "No, exit"; private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan) — as built: a bash fake plus the claude stub, floor 47, a scratch daemon in section D only
- [x] Launch a session with every Claude role on the fake, dialog showing → no role is logged `agent-ready`, no wake is typed, no fake exits — as built: one role per section rather than every role in one launch; section B is the dialog that stays up (an unrecognised variant), since under option A a recognised one is answered
- [x] The "pre-approves" variant → recognised as a trust prompt — section P; the variant is reconstructed from the 2026-12-18 report, not captured
- [x] A typed injection aimed at a dialog pane → refused; at an idle fake → delivered (control) — sections B and W
- [x] A fake that has exited untrusted → reported once, not counted started; after trust is recorded the role comes up with no session restart — sections C, R and D
- [x] The chosen option's path: A, every pane answered Yes and all roles up; or B, one answer from the user brings all roles up, and "No" leaves them down and reported — option A: sections A, P and R answer Yes pane by pane; no single launch of every role
- [x] Negative control: revert the Phase 2 classification change → the script fails on the wake-into-dialog check — section N builds the reverted binary and asserts the defect appears, rather than expecting the script to fail
- [x] Run the script through the run agent → every check passes — 47 passed, 0 failed, floor 47, 2026-12-21 14:37

### Post-merge

- [ ] Start a session in a real repo Claude Code has not trusted → every agent up on the first launch

## Time Tracking

| Branch | Active time | Last updated |
|--------|-------------|--------------|
| MUX-261-claude-trust-dialog-read-as-idle-and-answered-no | 49m | 2026-12-21 14:48 |

## Status

Complete (1 post-merge open)
