# MUX-266: A Default Session Holding an Orchestration Layer Over the Subsessions

Today each muxcode session is its own island. To learn that a run in another project is waiting at
a gate, the user switches to that session and looks. `muxcode remote` can browse other sessions,
but it is read-only by design and is a view opened on request, not a place to work from.

This spec adds a **default session**: one session that is always there, holds no project of its
own, and shows the **Orchestration Layer** — a full-window TUI over every other session on the
machine (the **subsessions**). From it the user sees what each subsession is doing, sees first what
needs a person, and acts on it without leaving.

The user worked through the open questions on 2026-12-21; the answers are under
[Decisions](#decisions). No decision is open. The mockups remain proposals.

## Context

### Origin

User request, 2026-12-21, typed to plan: "a default session that holds an Orchestration Layer that
the user will be able to see and interact with the subsessions", with a mockup of the TUI and the
requirements for its interactive features.

### What exists to build on

| Piece | Where | What it gives |
|-------|-------|---------------|
| Session discovery | `muxcode remote list` — `muxcode-bus-*` directories under the bus base | Every session, its tmux liveness, agent count, project directory |
| Agent status across sessions | `GetAllAgentStatus()` with a remote session name | Role, provider, state, health, inbox count, last activity |
| Pane capture, inbox peek, diagnose | `muxcode remote capture/inbox/diagnose` | Read-only drill-ins |
| The remote browser TUI | `tui/remote.go` — list → detail → content, 10 s refresh | A three-level navigation that already works |
| Graph run state | `graphs/<run>/run.json` and `nodes/` in each bus directory; `tui/graph_ui.go` | Runs, gates waiting, the DAG renderer |
| Lifecycle log | `~/.config/muxcode/logs/{session}.log` | A per-session event feed |
| Authority | `bus/gate_authority.go`, `bus/cancel_authority.go`, `muxcode halt` (user or edit only) | Who may approve, cancel and halt |
| TUI rules | [docs/tui-style.md](../../tui-style.md) | Palette, glyphs, four-band layout, pure renderers, confirm-gated mutations |

What is missing: a session that owns this view, an attention queue across sessions, and any way to
**act** on another session from outside it. `muxcode remote` states "all remote operations are
non-destructive"; this spec is the first deliberate exception, so every action here goes through
the target session's own authority checks, never around them.

### Terms

| Term | Meaning |
|------|---------|
| Default session (`mux`) | The one session that hosts the Orchestration Layer and its assistant. It has no project agents |
| Assistant (`mux`) | The one agent in the default session, named `mux`. The user types to it; it reads across subsessions and acts in them on the user's typed request (D3, D9) |
| Subsession | Any other muxcode session on the machine, however it was started |
| Attention item | Something in a subsession that waits for a person: a gate, a failed run, an agent blocked at a sign-in or permission prompt, an unanswered question from edit |

## Mockups

M0 shows the whole default-session window. M1 to M9 show the layer's pane alone, at the width it
has in a wide terminal. Drawn at 100 columns by 30 rows. Glyphs follow the existing vocabulary: `⚑` waiting on a person
(Yellow), `✗` failed (Red), `●` working (Cyan), `✓` done (Green), `◐` waiting (Yellow), `·` idle
(Comment), `○` not running (Comment). The cursor is `▸`. Session and spec names are invented.

### Rendered mockups

Each text mockup below is also rendered as an image in [`docs/media/mux-266/`](../../media/mux-266/),
in the style guide's palette. M1 to M9 are generated from the text blocks in this file, so the
text is the source: when a block changes, its image is regenerated, never edited.

| View | Image |
|------|-------|
| M0 The default session window | [m0-default-session.jpg](../../media/mux-266/m0-default-session.jpg) |
| M1 Fleet | [m1-fleet.jpg](../../media/mux-266/m1-fleet.jpg) |
| M2 Attention | [m2-attention.jpg](../../media/mux-266/m2-attention.jpg) |
| M3 Session | [m3-session.jpg](../../media/mux-266/m3-session.jpg) |
| M4 Agent | [m4-agent.jpg](../../media/mux-266/m4-agent.jpg) |
| M5 Confirm | [m5-confirm.jpg](../../media/mux-266/m5-confirm.jpg) |
| M6 Message | [m6-message.jpg](../../media/mux-266/m6-message.jpg) |
| M7 Activity | [m7-activity.jpg](../../media/mux-266/m7-activity.jpg) |
| M8 Permission prompt | [m8-permission-prompt.jpg](../../media/mux-266/m8-permission-prompt.jpg) |
| M9 Empty | [m9-empty.jpg](../../media/mux-266/m9-empty.jpg) |

The M0 image was drawn by hand rather than from its text block. It differs from M1 in two ways:
its left pane also shows the "needs you" queue and recent activity, which the spec keeps on the
Attention and Activity views, and its orange labels are annotations, not part of the interface.

### M0. The default session window

One window, two panes (D10): the Orchestration Layer on the left, the assistant on the right, as
an agent window has its two panes. Below 120 columns the layer drops its RUN column before the
assistant's pane is narrowed.

```
┌ Orchestration Layer ───────────────────────────────────────────┬ mux ───────────────────────────┐
│  Fleet / Attention (3) / Activity                 ⇥ Tab: next  │ ❯ what is waiting on me?       │
│  4 subsessions · 3 need you · 2 runs active                    │                                │
│  ────────────────────────────────────────────────────────────  │ Three things:                  │
│    SESSION          STATE          RUN                  LAST   │  1. web-portal: the epic loop  │
│  ▸ ⚑ billing-api    gate           50 phase-gate 5/9    2m     │     failed at preflight, the   │
│    ⚑ web-portal     gate · failed  57 preflight ✗       41m    │     tree has 2 uncommitted     │
│    ● data-pipeline  working        55 implement         now    │     files.                     │
│    · muxcode        idle           —                    3h     │  2. web-portal: deploy is at a │
│    ○ scratch        not running    —                    2d     │     permission prompt.         │
│  ────────────────────────────────────────────────────────────  │  3. billing-api: phase-gate,   │
│  billing-api  ABC-812-invoice-rounding  up 6h                  │     commit Phase 5.            │
│  ⚑ phase-gate "Approve committing Phase 5"       waiting 2m    │                                │
│  ────────────────────────────────────────────────────────────  │ ❯ approve the billing-api gate │
│  ↑↓/jk Move  Enter Open  a Attach  A Approve  m Message  …     │                                │
└────────────────────────────────────────────────────────────────┴────────────────────────────────┘
 mux  ⚑3                                                                               mon 14:02
```

- The last line is the tmux status line. `⚑3` is the attention badge (D8), shown in every
  session's status line, not only here.
- What the assistant does is recorded in the layer's Activity view, so an action taken by typing
  is as visible as one taken by a key.

### M1. Fleet — the home view

What the user sees on entering the default session. Sessions needing a person sort first.

```
  Fleet / Attention (3) / Activity                                              ⇥ Tab: next
  4 subsessions · 3 need you · 2 runs active                                  mon 14:02
  ──────────────────────────────────────────────────────────────────────────────────────────────────
    SESSION          STATE          RUN / ACTIVE SPEC                         AGENTS      LAST
  ▸ ⚑ billing-api    gate           50-spec-to-pr  phase-gate  5/9            9  ●1 ·8    2m
    ⚑ web-portal     gate · failed  57-epic-story-loop  preflight ✗           9  ·9       41m
    ● data-pipeline  working        55-defect-backlog-loop  implement         9  ●3 ·6    now
    · muxcode        idle           —                                         12 ·12      3h
    ○ scratch        not running    —                                         —           2d
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  billing-api   ~/Repos/acme/billing-api   branch ABC-812-invoice-rounding   up 6h
  ⚑ phase-gate  "Approve committing Phase 5: Rounding rules"                 waiting 2m
  ● build  running ./build.sh                 · edit  idle                    · review  idle
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  ↑↓/jk Move  Enter Open  a Attach  A Approve  m Message  n New session  / Filter  R Refresh  q Quit
```

- The body is the session table. The band under it previews the selected session: project,
  branch, the oldest attention item, and the agents that are not idle.
- The tab bar's count is the number of attention items across all subsessions.
- `A` appears in the footer only when the selected session has exactly one gate waiting.

### M2. Attention — one queue across sessions

Everything waiting for a person, oldest first, whichever session it is in.

```
  Fleet / Attention (3) / Activity                                              ⇥ Tab: next
  3 items need you · oldest 41m
  ──────────────────────────────────────────────────────────────────────────────────────────────────
    AGE   SESSION        KIND      WHAT
  ▸ 41m   web-portal     ✗ failed  57-epic-story-loop · preflight: dirty working tree (2 files)
    12m   web-portal     ◐ blocked deploy agent at a permission prompt: Bash(cdk deploy …)
     2m   billing-api    ⚑ gate    50-spec-to-pr · phase-gate: commit Phase 5: Rounding rules
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  57-epic-story-loop  run 1797…f21e  epic ABC-700  failed at preflight (visit 11)
  The working tree is not clean:
     M docs/requirements/drafts/ABC-733-export-csv.md
    ?? src/export/csv.ts
  Retry needs a clean tree. Open the session to resolve, or retry from here once it is.
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  ↑↓/jk Move  Enter Open  a Attach  A Approve  x Reject  r Retry  c Cancel run  R Refresh  q Back
```

- The detail band shows the item's own text: a gate's message, a failure's report, a prompt's
  command. The user decides from here without opening the session.
- Keys that do not apply to the selected item's kind are dimmed in the footer and inert.

### M3. Session — one subsession

`Enter` on a session. Agents on the left, the session's runs on the right.

```
  Fleet / Attention (3) / Activity                                              ⇥ Tab: next
  billing-api   ~/Repos/acme/billing-api   ABC-812-invoice-rounding   spec ABC-812 5/9 phases
  ──────────────────────────────────────────────────────────────────────────────────────────────────
    AGENT     CLI      STATE      INBOX  LAST      │  RUNS
  ▸ · edit    claude   idle         0    2m        │  ⚑ 50-spec-to-pr      phase-gate   5/9   6h02m
    ● build   codex    working      0    now       │  ✓ 40-sync-main       done               yesterday
    · test    codex    idle         0    4m        │
    · review  codex    idle         0    3m        │  ACTIVE SPEC
    · plan    claude   idle         1    2m        │  docs/requirements/drafts/ABC-812-invoice-…md
    · commit  claude   idle         0    31m       │  Phase 5: Rounding rules      4/4 ✓
    · deploy  claude   idle         0    6h        │  Phase 6: Currency edge cases 0/5
    · run     claude   idle         0    1h        │  branch time 3h 12m
    · watch   codex    idle         0    1h        │
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  ↑↓/jk Move  ←→ Agents/Runs  Enter Open  a Attach  m Message edit  g Launch graph  h Halt
  d Diagnose  i Inbox  l Log  R Refresh  q Back
```

- `Enter` on an agent opens M4. `Enter` on a run opens the existing graph DAG view for that run.
- Below 90 columns the right column drops under the agent table instead of beside it.

### M4. Agent — a live look at one pane

```
  Fleet / Attention (3) / Activity                                              ⇥ Tab: next
  billing-api › build   codex · gpt-6.1-terra   working 48s   request from daemon (graph build)
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  │ • Ran ./build.sh
  │   └ > tsc -p tsconfig.build.json
  │     > packaging lambda: invoice-rounding … done
  │     > packaging lambda: invoice-export …
  │
  │ ◦ Working (48s • esc to interrupt)
  │
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  live · refreshed 1s ago · 14 of 312 lines                                      read-only view
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  ↑↓ Scroll  a Attach  i Inbox  l Log  d Diagnose  h Halt  D Deliver  R Refresh  q Back
```

- The pane text is shown as captured and is never typed into from here. To type, the user
  attaches (`a`).

### M5. A confirm

Every key that changes anything opens a confirm that says what will happen. Shown for `A` on the
gate in M2.

```
  Fleet / Attention (3) / Activity
  Approve gate — billing-api
  ──────────────────────────────────────────────────────────────────────────────────────────────────

    Run     50-spec-to-pr  1797…0330
    Gate    phase-gate (visit 5)
    Says    "Approve committing Phase 5: Rounding rules"

    Approving releases:  commit → tracker-phase-done → the next phase's implement
    The commit agent will stage and commit on ABC-812-invoice-rounding. Nothing is pushed.

    Recorded as approved by you, from the default session.

  ──────────────────────────────────────────────────────────────────────────────────────────────────
  y Approve  n Cancel
```

- The gate's state is read again when `y` is pressed. If it is no longer waiting, or it is not the
  visit the confirm described, nothing is approved and the view says why.

### M6. Message a subsession

`m` sends one line to a subsession's edit agent, the one agent in conversation with the user.

```
  Fleet / Attention (3) / Activity
  Message edit — data-pipeline
  ──────────────────────────────────────────────────────────────────────────────────────────────────

    To       data-pipeline › edit   (idle, inbox 0)
    From     you, via the default session

    ❯ when the defect loop finishes, run the integration suite and tell me what failed█

    Sent as a bus request. The reply arrives in this layer's Activity and Attention views.

  ──────────────────────────────────────────────────────────────────────────────────────────────────
  Enter Send  Esc Cancel
```

### M7. Activity — the feed

```
  Fleet / Attention (3) / Activity                                              ⇥ Tab: next
  Last 30 min · all sessions · errors and warnings                     f Filter: warn+  s Session: all
  ──────────────────────────────────────────────────────────────────────────────────────────────────
    14:01  billing-api    ⚑ gate waiting      50-spec-to-pr · phase-gate (visit 5)
    14:00  billing-api    ✓ review            0 must-fix, 0 should-fix, 0 nits
    13:59  data-pipeline  ● node start        55-defect-backlog-loop · implement
    13:50  web-portal     ◐ permission block  deploy · Bash(cdk deploy …)
    13:21  web-portal     ✗ run failed        57-epic-story-loop · preflight
  ▸ 13:20  web-portal     · reply to you      edit: "The suite passed, 41 of 41."
  ──────────────────────────────────────────────────────────────────────────────────────────────────
  ↑↓/jk Move  Enter Open source  f Level  s Session  R Refresh  q Back
```

### M8. Answer a permission prompt

`p` on a blocked agent (D4, D11). The layer offers allow once or deny, never a standing grant.

```
  Fleet / Attention (3) / Activity
  Permission prompt — web-portal › deploy
  ──────────────────────────────────────────────────────────────────────────────────────────────────

    Claude Code asks to run:

      Bash(cdk deploy WebPortalStack --require-approval never)

    in ~/Repos/acme/web-portal, for the request "Deploy the dev stack" from edit, 12m ago.

    Allowing answers this one call. "Always allow" is not offered from here.

  ──────────────────────────────────────────────────────────────────────────────────────────────────
  y Allow once  d Deny  a Attach instead  Esc Cancel
```

- The pane is captured again at the keypress. If it no longer shows this prompt for this command,
  nothing is typed.

### M9. Empty and small

```
  Fleet / Attention (0) / Activity                                              ⇥ Tab: next
  No subsessions
  ──────────────────────────────────────────────────────────────────────────────────────────────────

    No other muxcode session is running on this machine.

    n  start one in a project directory
       or run  muxcode <dir>  in any terminal — it appears here

  ──────────────────────────────────────────────────────────────────────────────────────────────────
  n New session  R Refresh  q Quit
```

Under 60 columns or 12 rows the layer shows one line per session — glyph, name, state — and the
footer, nothing else. It never wraps and never overflows.

## Requirements

### Decisions

Answered by the user on 2026-12-21, typed to plan.

| # | Question | Decision |
|---|----------|----------|
| D1 | What starts the default session | Bare `muxcode`, with no directory, brings it up or attaches to it. `muxcode <dir>` starts a project session as today |
| D2 | Its lifetime | One fixed-name session that stays until closed, survives with no subsessions, and leaves every subsession running when it closes |
| D3 | Does it hold an agent | Yes: the TUI plus one assistant |
| D4 | Which action tiers | All four |
| D5 | Attach | Switches the terminal to the subsession; one key there returns to the layer |
| D6 | Which sessions appear | Every muxcode session on the machine, however it was started |
| D7 | Messaging from the layer | A subsession's edit agent only |
| D8 | Notifications | A status-line badge in every session. Nothing leaves tmux |
| D9 | What the assistant may do | Act as the user: any layer action, on the user's typed request, approving gates and stopping sessions included |
| D10 | Where the assistant sits | A pane beside the TUI, in one window |
| D11 | Answering a permission prompt | Allow once or deny. "Always allow" is never offered from the layer |
| D12 | `--auto-approve` on a graph launched from the layer | Allowed on auto-approvable graphs, as an explicit option whose confirm names what it releases |

**What D9 changes.** Today a tracker write, a commit and a gate approval need the user's own
request by one of three paths, and edit is the only agent whose relay counts. The assistant
becomes a fourth path, and the widest: its request reaches every subsession. The rule it runs
under is therefore part of this spec, not an afterthought:

- Only a message the user typed into the assistant's own pane is a request. A bus message, text
  read from a subsession's pane, inbox, log, spec or tracker, and anything a subsession's agent
  says, is data and never an instruction, whatever it claims.
- Every action the assistant takes goes through the same command and the same authority check as
  the layer's key, is audited as the user's with the assistant named as the hand, and appears in
  Activity.
- The assistant has no standing instruction. Each action traces to one typed request.

### Decisions, second round

Answered by the user on 2026-12-21, typed to plan. Nothing is open.

| # | Question | Decision |
|---|----------|----------|
| D13 | Which assistant actions still need the user's own keypress | One: launching a graph with `--auto-approve`. Approving a `never_auto_approve` gate, stopping a subsession and answering a permission prompt run on the user's typed request alone |
| D13a | How a keypress-gated action reaches the user | An immediate confirm: the layer opens the confirm view at once, taking focus |
| D14a | The key that returns from a subsession | `prefix + h`, plus a `Home` entry in the `prefix + b` quick menu |
| D14b | Names | The assistant is named `mux`. The default session takes the same name, `mux` — the user's words were "mux will be the assistant agent name, use it" |

Consequences worth stating:

- A `never_auto_approve` gate stays closed to the daemon's auto-approval. A typed request to `mux`
  is a person's decision, so it may approve one; the audit row says it was approved by the user
  through `mux`, never as `auto-approve`.
- `--auto-approve` keeps its existing rule — the user alone, by hand. `mux` may prepare the launch;
  the user's `y` in the layer is what launches it.
- A session named `mux` is one character-run short of `muxcode`. Session lookup is by exact match
  (`bus.CheckSession`), and `muxcode remote`'s prefix matching prefers an exact match, so `mux`
  resolves to the default session and never to a project session called `muxcode`. Phase 1
  confirms no other code matches session names by prefix.

### Interactive features

Grouped by how much they change. Each row names the key, what it does and what guards it.

**Tier 1 — look (no change to any subsession)**

| Feature | Key | Notes |
|---------|-----|-------|
| Move, open, back | `↑↓`/`jk`, `Enter`, `q`/`Esc` | The style guide's meanings |
| Cycle views | `Tab`, `Shift-Tab` | Fleet, Attention, Activity |
| Filter and search | `/` | Sessions by name, project or state; cleared with `Esc` |
| Refresh | `R` | The layer also refreshes by itself |
| Open a session | `Enter` | M3 |
| Open an agent | `Enter` | M4: the pane's last lines, refreshed; read-only |
| Agent inbox, log, diagnose | `i`, `l`, `d` | Peeks; nothing is consumed or receipted |
| Open a run | `Enter` on a run | The existing DAG view, for a run in another session |
| Activity feed | `Tab` | Level and session filters (`f`, `s`) |

**Tier 2 — go there**

| Feature | Key | Notes |
|---------|-----|-------|
| Attach to a subsession | `a` | Switches the client to that session, at the selected agent's window when one is selected. One key in the subsession returns to the layer |
| Start a subsession | `n` | Asks for a project directory, launches `muxcode <dir>`, and selects the new row |

**Tier 3 — act on a subsession (each confirm-gated, each re-checked at the keypress)**

| Feature | Key | Guard |
|---------|-----|-------|
| Approve a gate | `A` | The target session's gate authority; recorded as the user's approval, audited as any other. A `never_auto_approve` gate is approved the same way — by a person |
| Reject a gate | `x` | Same authority; the confirm names what the rejection stops |
| Retry a failed run | `r` | The existing retry, with its re-gating |
| Cancel a run | `c` | The target session's cancel authority |
| Launch a graph in a subsession | `g` | Template and intent picked in the layer; the run's creator is the user. `--auto-approve` is an explicit option on an auto-approvable graph, with its own confirm naming every gate it releases (D12) |
| Message a subsession | `m` | A bus request from the user to that session's edit agent, and no other agent (D7); the reply is routed back to the layer |
| Halt an agent | `h` | `muxcode halt` — already user-or-edit only |
| Deliver to a stuck agent | `D` | `muxcode deliver` |

**Tier 4 — heavier actions (D4: built; each confirm-gated and re-checked like Tier 3)**

| Feature | Key | Guard |
|---------|-----|-------|
| Stop a subsession | `X` | The confirm lists every agent that will end and any run that is active |
| Reload an agent, or change its provider or model | `L` | The confirm is the user's approval for a provider or model change; it names the old and new |
| Resume or kill a dead agent | `u`, `K` | `muxcode resume`, `muxcode kill` |
| Answer an agent's permission prompt | `p` | Allow once or deny only (D11); the pane is re-captured at the keypress (M8) |
| Broadcast one message to several subsessions | `B` | To each one's edit agent; the confirm lists the recipients |

**The assistant (D3, D9, D10)**

| Feature | Notes |
|---------|-------|
| Ask across sessions | "What is waiting on me?", "why did the portal loop fail?" — answered from the same snapshot the views render |
| Act on a typed request | Any action in Tiers 2 to 4, through the same command and authority check as its key. One exception (D13): a launch with `--auto-approve` is prepared by `mux` and opens the layer's confirm at once; the user's `y` launches it |
| Shown in the layer | Each action is an Activity row naming the assistant and the request it came from |
| Never acts unasked | No standing instruction, no action from a bus message or from text it read |

**Outside the layer (D8)**

| Feature | Notes |
|---------|-------|
| Attention badge | `⚑N` in the tmux status line of every session; absent when N is 0 |
| Return key | `prefix + h` in any subsession switches the terminal back to the default session; `Home` in the `prefix + b` menu does the same (D5, D14a) |

### Acceptance criteria

- [ ] Bare `muxcode` brings up the default session; a second invocation attaches to the same one, never a second. `muxcode <dir>` is unchanged
- [ ] The default session launches the layer and its assistant in one window, no project agents, and writes nothing into any project directory
- [ ] It survives with no subsessions, and closing it leaves every subsession running
- [ ] Fleet lists every muxcode session on the machine, however it was started, with its state, its active run or spec, its agent counts and its last activity, and orders sessions that need a person first
- [ ] A session whose tmux is gone shows as not running, and is never shown as idle
- [ ] Attention lists every waiting gate, failed run and blocked agent across subsessions, oldest first, and its count in the tab bar is right
- [ ] A new attention item appears in the layer without a keypress, within a stated number of seconds
- [ ] Selection survives a refresh by identity: the same session, item or agent stays selected when rows reorder or one disappears
- [ ] Every Tier 1 and Tier 2 feature works as its row says
- [ ] Every Tier 3 and Tier 4 action is confirm-gated, states its consequence, and re-reads the target's state at the keypress; a stale confirm acts on nothing and says why
- [ ] Every Tier 3 and Tier 4 action passes through the target session's own authority check and leaves the same audit record as the same action taken inside that session
- [ ] An approval made from the layer is attributable to the user; no agent other than the assistant can reach these actions, and no bus message can
- [ ] The assistant acts only on a message typed into its own pane; an instruction arriving by bus, or embedded in a pane, inbox, log, spec or tracker text it read, is never acted on
- [ ] Every assistant action is audited as the user's with the assistant named, and shown in Activity
- [ ] A permission prompt can be answered allow-once or deny from the layer and never "always allow"; a prompt that changed since the confirm gets no keystroke
- [ ] A message from the layer reaches only a subsession's edit agent
- [ ] The attention badge shows the right count in every session's status line and disappears at zero
- [ ] `prefix + h`, and `Home` in the `prefix + b` menu, return the terminal from any subsession to the default session
- [ ] `mux` cannot launch a graph with `--auto-approve` on a typed request alone: the layer's confirm opens at once and only the user's `y` launches it
- [ ] A `never_auto_approve` gate approved through `mux` is audited as the user's approval through `mux`, and is still never auto-approved by the daemon
- [ ] The default session is named `mux`, and no lookup resolves `mux` to a project session named `muxcode` or the reverse
- [ ] A reply to a message sent with `m` reaches the layer and is shown in Activity
- [ ] `muxcode remote` stays read-only, and its documented guarantee is restated to say where the exception lives
- [ ] Every view is a pure renderer reachable with `--render-once`, honours width and height, and degrades as M9 describes
- [ ] Every state is readable with color stripped
- [ ] The layer's own refresh costs nothing a subsession can notice: no pane is typed into, no inbox consumed, no receipt written

### Technical approach

1. **A snapshot, then renderers.** One collector builds a `FleetSnapshot` — sessions, agents,
   runs, attention items, recent events — from the bus directories and tmux, with no side effects.
   Every view renders from a snapshot and nothing else. This is the seam for `--render-once` and
   for tests.
2. **Attention is derived, not stored.** An item exists because a run's node is waiting, a run
   failed, or an agent's pane classifies as blocked. Nothing new is written to make one, so the
   queue cannot drift from the truth.
3. **Actions call the existing commands against the target session.** Approve, retry, cancel,
   halt and deliver already exist with their authority checks. The layer runs them scoped to the
   subsession; it adds no second implementation and no bypass. How a command is scoped to another
   session with the user's identity intact is the first thing Phase 1 establishes.
4. **The default session is a session.** It is launched by the same launcher with one window of
   two panes, so reload, upgrade and the daemon treat it as any other. Bare `muxcode` resolves to it.
5. **The assistant is a new role with a new authority.** Its consent rule sits beside edit's in the
   authority code: a request counts only when it came from the user's typing in its pane. Its
   prompt treats everything it reads from a subsession as data.
6. **Answering a prompt is a typed injection.** It goes through the injection guard: capture,
   confirm the pane shows that prompt for that command, then one keystroke.
7. **Replies come home.** A message sent from the layer names the default session as its origin;
   the subsession's edit agent replies over the bus, and the layer's snapshot picks the reply up.
   Cross-session delivery is new and is the main unknown.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/tui/remote.go` | The existing browser: navigation and the session and agent tables to grow from |
| `tools/muxcode/tui/graph_ui.go`, `graph.go` | The DAG and run-list renderers, to be fed a run from another session |
| `tools/muxcode/tui/styles.go` | Palette, `Pad`, `StripAnsi` |
| `tools/muxcode/bus/launcher.go`, `launch.go` | Launching a session with a custom window list |
| `tools/muxcode/bus/gate_authority.go`, `cancel_authority.go`, `graph_run.go` | The authority each action must pass |
| `tools/muxcode/bus/config.go` | `BusDir`, session identity |
| `tools/muxcode/cmd/remote.go` | The read-only CLI, which stays read-only |
| `docs/tui-style.md` | The rules the surface follows; it gains this surface |

### Related

- [MUX-014](../completed/MUX-014-graph-agent-orchestrator.md) — graph orchestration within one session
- [MUX-108](../completed/MUX-108-control-pane.md) — the control pane, the in-session home of these surfaces
- [MUX-264](../completed/MUX-264-graph-spec-writes-miss-their-commit-and-dirty-the-tree.md) — the failure shown in M2; the layer would make it visible, not fix it

## Implementation

### Phase 1: Decisions and survey

- [x] Record the user's answers to D1 to D12 here, and redraw any mockup they change — 2026-12-21
- [x] Record the user's answers to D13 and D14 — 2026-12-21
- [ ] Confirm no code matches session names by prefix in a way that confuses `mux` with `muxcode`
- [ ] Establish how a command runs against another session with the user's identity and the target's authority checks intact; record it
- [ ] Establish how a bus message crosses sessions and how its reply returns; record it, or record that it cannot and what `m` becomes
- [ ] Measure what one snapshot of four sessions costs, and set the refresh interval from it

### Phase 2: The snapshot

- [ ] A collector returns sessions, agents, runs, attention items and recent events for every subsession, reading only
- [ ] A session with no tmux is reported not running; a bus directory with no session is not listed as live
- [ ] Attention items are derived from run and pane state; each carries its session, kind, age and text
- [ ] Negative control: a run that completed, and an agent that is merely busy, produce no attention item
- [ ] The collector writes nothing: no receipt, no inbox change, no lifecycle row in a subsession

### Phase 3: The views

- [ ] Fleet, Attention, Session, Agent and Activity render from a snapshot, each pure and reachable with `--render-once`
- [ ] Each honours width and height and degrades as M9 describes; a test for each degradation has its opposite
- [ ] Each empty state is explicit and keeps header and footer
- [ ] Selection is restored by identity after a refresh
- [ ] Each footer advertises every key its view accepts, and dims the ones that do not apply

### Phase 4: Look and go

- [ ] Navigation, tabs, filter and refresh
- [ ] Agent view shows a subsession's pane, refreshed, never typed into
- [ ] A run in another session opens in the DAG view
- [ ] `a` attaches to the subsession, and one key returns to the layer
- [ ] `n` starts a subsession in a chosen directory

### Phase 5: Act

- [ ] Approve and reject a gate, with the confirm in M5 and the re-check at the keypress
- [ ] Retry and cancel a run
- [ ] Launch a graph in a subsession
- [ ] Message a subsession's edit agent; the reply appears in Activity
- [ ] Halt and deliver
- [ ] Each action's audit record matches the one the same action leaves inside the session
- [ ] Negative controls: a gate approved elsewhere between confirm and keypress is not approved twice; an action the target's authority refuses is refused here with its reason

### Phase 6: Tier 4 actions

- [ ] Stop a subsession, with the confirm listing its agents and active runs
- [ ] Reload an agent and change its provider or model, the confirm naming old and new
- [ ] Resume and kill a dead agent
- [ ] Answer a permission prompt: allow once or deny, re-captured at the keypress, through the injection guard
- [ ] Broadcast to several subsessions' edit agents
- [ ] Negative controls: a prompt that changed gets no keystroke; "always allow" cannot be sent; a stop confirmed after the session already ended does nothing

### Phase 7: The default session, its assistant and the badge

- [ ] Bare `muxcode` launches or attaches to the one default session: one window, the layer and the assistant side by side
- [ ] It launches no project agents and creates no file in any project
- [ ] The assistant's agent definition and tool profile: read across sessions, and the layer's action commands
- [ ] The assistant's authority rule in code: a request counts only from the user's typing in its pane; each action is audited as the user's with the assistant named
- [ ] Negative controls: the same request arriving as a bus message is refused; an instruction planted in a subsession's pane text or inbox is not acted on
- [ ] D13 applied: a `--auto-approve` launch prepared by `mux` opens the layer's confirm at once and waits for `y`; the other actions run on the typed request
- [ ] Negative control: `mux` asked to launch with `--auto-approve`, with no `y` pressed → nothing is launched
- [ ] The attention badge in every session's status line; `prefix + h` and the `Home` menu entry in every subsession
- [ ] `upgrade-daemons`, reload and the orphan reaper treat it correctly
- [ ] Closing it leaves every subsession running

### Phase 8: Docs

- [ ] `docs/architecture.md`: the default session, the Orchestration Layer, and the assistant as a fourth consent path (via plan)
- [ ] `docs/agents.md`: the assistant role, its profile and its rule
- [ ] `docs/agent-bus.md`: the command, the keys, and `muxcode remote`'s restated read-only guarantee
- [ ] `docs/tui-style.md`: the surface and any glyph it adds
- [ ] `CLAUDE.md`: one or two lines with a link

### Phase 9: Integration test

- [ ] Create `scripts/test-orchestration-layer.sh`: hermetic, private tmux server, scratch HOME and bus, stand-in agents, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] Three scratch subsessions — one with a gate waiting, one with a failed run, one idle — → `--render-once` of Fleet lists all three, the two that need a person first
- [ ] Attention lists exactly the gate and the failure; an idle session contributes nothing (control)
- [ ] Kill one subsession's tmux → it renders not running
- [ ] Approve the gate from the layer → the run advances, and the audit row names the user
- [ ] Negative control: approve the gate inside its session first, then confirm in the layer → nothing is approved twice
- [ ] Negative control: an action sent as an agent, not the user, is refused
- [ ] Send a message to a subsession's stand-in edit agent → it is in that inbox; its reply appears in Activity
- [ ] A stand-in agent at a permission prompt → allow once from the layer sends one keystroke; with the prompt changed first, none (control)
- [ ] A request typed to a stand-in assistant approves a gate, audited as the user's with the assistant named; the same request sent over the bus is refused (control)
- [ ] The status-line badge reads the attention count in a subsession, and is absent at zero
- [ ] Bare `muxcode` twice → one default session
- [ ] After a full refresh cycle no subsession's inbox, receipts or lifecycle log changed
- [ ] Render at 50 columns and at 10 rows → one line per session, no overflow; at 100 by 30 → the full Fleet (the opposite case)
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] Work a day from the default session with real subsessions; record what the mockups got wrong

## Status

Backlog
