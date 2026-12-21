# MUX-262: A Typed Notification Runs as a Shell Command When Its Pane Is a Shell, Leaving Stray Files

**Tracking:** [mkober/muxcode#323](https://github.com/mkober/muxcode/issues/323)

Two empty files named `context]` and `startup]` appeared at the root of a repo after its first
muxcode session. They are what a shell makes of muxcode's own wake-up text. A notification for
several messages reads `[launcher>context] … | [plan>startup] …`; typed into a shell, `>context]`
and `>startup]` are output redirections, and the `|` between them is a pipe. The text was meant for
an agent's composer and reached a shell instead.

The stray files are the harmless part. The same text carries a slice of each message's payload,
and a shell that parses `>` and `|` in it also parses `;`, `$(…)` and backticks. A notification
that lands in a shell runs whatever the payload says.

## Context

### Origin

User report, 2026-12-18, typed to edit and relayed to plan: "file a defect for stray files and
hidden folders that muxcode adds to a new session, these should be added to gitignore
automatically." Edit left it to plan whether this is one spec or two. It is two: the stray files
are a notification bug, filed here; the unignored folders are
[MUX-263](./MUX-263-generated-project-files-are-not-gitignored.md).

### What was seen

From the user's screenshot of an agent's report in a new-repo session (described by edit; plan did
not see the image), very likely session `is-data-services`, the session of
[MUX-261](../completed/MUX-261-claude-trust-dialog-read-as-idle-and-answered-no.md):

- Two 0-byte files at the repo root, named `context]` and `startup]`. The user deleted them.

### Where the names come from

`BuildCombinedNotification` (`bus/notify.go`) builds the text the daemon types into a pane:

| Pending messages | Text |
|------------------|------|
| 1 | `New message from <from> [<type>:<action>]: <payload, 80 runes>` |
| 2 to a few | `You have N new messages: [<from>><action>] <payload, 50 runes> \| [<from>><action>] … ` |
| Many | `You have N new messages. Run: muxcode inbox` |

The middle form is `fmt.Sprintf("[%s>%s] %s", m.From, m.Action, …)` joined with `" | "`.

At session start the plan role is the one role sent two messages: `context` from `launcher`
(`bus/launcher.go`, "Read … for initial context") and `startup`. Its first notification is
therefore:

```
You have 2 new messages: [launcher>context] Read … | [plan>startup] Session started …
```

A shell reads that as two commands joined by a pipe, each with a redirection: `>context]` creates
`context]`, `>startup]` creates `startup]`, both empty because the commands (`You`, `[plan`) do not
exist. The two filenames are exactly the two actions, each with the format's closing bracket.

### How the text reached a shell

Not reproduced. The session log (`muxcode lifecycle show is-data-services`) shows:

| Time | Event |
|------|-------|
| 11:23:29 | plan launched on `claude` |
| 11:23:31 | `daemon inbox-notify plan` — the first notification, two seconds after launch |
| 11:23:32–33 | `auto-accept agent-ready plan`, then `startup-wake-full plan` |
| 11:23:59 | `notify injection-refused plan: pane ends at a shell prompt` — the first refusal |

So the notification was typed into plan's pane while Claude was starting or sitting at its trust
dialog, and by 11:23:59 that pane was a shell. The injection guard (`bus/provider.go`) refuses a
pane that **ends at a shell prompt**; it did its job from 11:23:59 on. It cannot refuse a pane
that is not a shell yet. Two ways the text could still have run, neither verified:

- Typed while `claude` was starting, before it read its terminal: the keystrokes waited in the
  terminal's input buffer, Claude exited at the trust dialog (MUX-261), and the shell read them.
- Typed into the trust dialog, which ignored the letters, with the same result once Claude exited.

Either way the guard's check and the typing are not atomic, and a pane can become a shell after
the check. MUX-261 is what made the panes die here; this spec is about what muxcode typed into
them.

### Why this is more than stray files

The text is built from `m.From`, `m.Action` and the start of `m.Payload`. Payloads are written by
agents and, through them, by whatever they read: a file path, a branch name, a line of a test
failure, a quoted command. Nothing escapes them. A payload beginning `; rm -rf build` or
containing `$(…)` is typed verbatim. In an agent's composer that is inert text. In a shell it is a
command, run in the project directory with the user's permissions.

No such incident is recorded. The stray files show the path exists.

## Requirements

### Acceptance criteria

- [ ] A fresh session in a new repo leaves no file at the project root that muxcode did not mean to create; in particular no `context]` or `startup]`
- [ ] No text muxcode types into a pane can be parsed by a shell as anything but one harmless command: it contains no `>`, `<`, `|`, `;`, `&`, `$`, backtick, parenthesis or newline, whatever the messages' sender, action or payload hold
- [ ] The same holds for every typed-injection road, not only `BuildCombinedNotification`: startup wake, inbox notify, non-hook delivery, rescue, re-drive, `muxcode deliver`
- [ ] An agent still learns what is waiting: the notification keeps naming the sender and action of each message, in a shell-inert form
- [ ] A notification is not typed into a pane whose agent has not finished starting
- [ ] The cause of the two stray files is reproduced and recorded here, or recorded as not reproducible with what was tried

### Technical approach

1. **Make the text inert.** One function renders every typed injection and passes sender, action
   and payload through one sanitiser that keeps an allow-list of characters. `[launcher>context]`
   becomes something like `launcher/context`. This is the fix that holds even when the text lands
   in a shell.
2. **Narrow the window.** Typing waits for the agent's start to be verified, and the pane is
   captured again immediately before the Enter, so a pane that turned into a shell between check
   and keypress gets no Enter.
3. **Survey the roads.** List every place that builds text for `tmux send-keys` and route each
   through the one function.

Item 1 is the defence; item 2 lowers how often it is needed.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/notify.go` | `BuildCombinedNotification` — the `[%s>%s]` and `" \| "` forms |
| `tools/muxcode/bus/provider.go` | The injection guard: capture, then refuse a shell prompt |
| `tools/muxcode/bus/provider_claude.go`, `provider_codex.go`, `provider_opencode.go` | `SendWakeUp` |
| `tools/muxcode/bus/launcher.go` | `AutoAccept` startup wake; the `context` message to plan |
| `tools/muxcode/bus/deliver.go` | `muxcode deliver` |

### Related

- [MUX-261](../completed/MUX-261-claude-trust-dialog-read-as-idle-and-answered-no.md) — why the panes were shells
- [MUX-164](../completed/MUX-164-codex-trust-prompt-reads-idle-wakeup-into-shell.md) — a wake-up typed into the shell a Codex trust prompt left behind
- MUX-163 — a bare Escape fusing with the next typed byte
- [MUX-010](../completed/MUX-010-delegation-message-hygiene.md) — typed wakes already flatten newlines

## Implementation

### Phase 1: Reproduce and survey

- [ ] In a scratch repo, type the two-message notification into a pane that is a shell, and into a pane whose program exits a moment later; record which produces `context]` and `startup]`
- [ ] Record whether keystrokes sent while `claude` is starting reach the shell after it exits
- [ ] List every code path that passes message-derived text to `tmux send-keys`, with file and function, in this spec

### Phase 2: One shell-inert renderer

- [ ] One function builds the text of every typed injection; no other code formats sender, action or payload for typing
- [ ] Sender, action and payload each pass through one sanitiser with an allow-list; `>`, `<`, `|`, `;`, `&`, `$`, backtick, quotes, parentheses, braces, `*`, `?`, `~`, `!`, `#` and control characters never reach the pane
- [ ] The multi-message form names each message's sender and action without `>` or `|`
- [ ] A property test feeds random and hostile senders, actions and payloads through the renderer and asserts the result holds only allowed characters
- [ ] A test runs the rendered text through `sh -n` and through a real `sh -c` in an empty directory, and asserts no file was created and no command but the first word was attempted
- [ ] Negative control: the old `[%s>%s]` form fails both tests

### Phase 3: Do not type into a pane that is not yet an agent

- [ ] No notification is typed into a role's pane before that agent's start is verified; a message sent earlier waits and is delivered after
- [ ] The pane is captured again immediately before the Enter; if it no longer shows the agent, the Enter is not sent and the row is `injection-refused`
- [ ] An idle, started agent still receives its notification within the usual interval (control)

### Phase 4: Integration test

- [ ] Create `scripts/test-notification-shell-inert.sh`: hermetic, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] A pane running a plain shell in an empty directory, two pending messages whose payloads contain `> out`, `| tee x`, `; touch y` and `$(touch z)` → force the notification in with the guard bypassed → the directory is still empty
- [ ] A stand-in agent that exits one second after launch, with two messages pending → no file appears in its directory
- [ ] A started stand-in agent → receives a notification naming both senders and actions
- [ ] Negative control: restore the old format → the first check fails, leaving `context]`-style files
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] Start a session in a real new repo → no stray file at its root

## Status

Backlog
