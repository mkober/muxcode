# MUX-255: The Inbox Listener Consumes a Message the Agent Never Reads

**Tracking:** [mkober/muxcode#309](https://github.com/mkober/muxcode/issues/309)

A Claude agent's background listener (`muxcode inbox --poll --loop`) takes a delegated message out
of the inbox and prints it to its own output. The agent then runs `muxcode inbox`, finds it empty,
restarts the listener and goes idle. The request is gone: the requester gets `no-answer` after one
retry, and `muxcode diagnose <role>` reports the role healthy throughout.

Filed 2026-12-09 by graph run `1796830035-20-defect-to-spec-da6af4cd` (node `draft`), launched by
edit. Defect report: `/tmp/defect-listener-consumes.md`.

## Context

### What was observed

Two sessions. Times are local.

**Session `muxcode`, 2026-12-08** — lifecycle rows read by plan with
`muxcode lifecycle show --event idle-task-retry|idle-task-rescue --since 48h`; pane text and
message ids as the evidence node reported them.

| Time | Event | Source |
|------|-------|--------|
| 13:38:41 | `inbox-notify` for commit | Evidence node |
| 13:39:25 | `idle-task-retry`: "commit idle with unresponded task commit from edit — re-queuing (idle 33s)" | Log |
| 13:39:58 | `idle-task-rescue`: "commit idle with unresponded task commit from edit (idle 33s, retry exhausted)" | Log |
| 13:46:36 | `inbox-notify` for commit | Evidence node |
| 13:48 | Commit's pane: "The inbox is empty. I restarted the background listener", after its listener completed. Input box parked at `merge PR 308` | Evidence node |
| 13:49:40 | `idle-task-retry`, same text | Log |
| 13:50:13 | `idle-task-rescue`, same text | Log |

Lost requests: `1796755121-edit-dfeada3a`, `1796755728-edit-562d5bcf`.

`muxcode diagnose --all`, captured 2026-12-09 (`/tmp/ev-diagnose-all.log`): commit `idle`,
`inbox:0`, `healthy`. Edit: `idle`, `inbox:1`, `1 critical` — one message with no receipt for
74235 s, the daemon's `no-answer`.

**Session for repo `is-advising-gateway`, 2026-12-09** — daemon `v0.1.117-2-g7f57183-dirty`, commit
on Claude (Sonnet 5.5). All of it as the defect report states it; plan read none of that session's
logs.

- [ ] *Unverified:* reproduced three times in a row, including after `muxcode reload commit`.
  Tasks `1796826573-edit-f37f2d29`, `1796826692-edit-4bd645d6`, `1796829646-edit-3f2cff8a`
- [ ] *Unverified:* the commit agent said "The listener exited, which means a message arrived.
  I'll check the inbox", ran `muxcode inbox`, got nothing, said "The inbox was empty" and restarted
  the listener
- [ ] *Unverified:* edit's own listener output held daemon messages while `muxcode inbox` was
  empty; edit recovered them by reading the background task's output file

### Cause

Read by plan from `tools/muxcode/cmd/inbox.go` and `tools/muxcode/bus/prompt.go`.

| Fact | Where |
|------|-------|
| The listener consumes destructively: each tick calls `readInbox(..., peek=false)` → `bus.Receive`, writes an `acked` receipt, prints the messages to stdout and returns | `inboxPoll`, and its own comment |
| The agent is told the listener "blocks until a bus message arrives, then returns it — process the message(s), then reply" | `BuildProtocol` in `prompt.go`, the `SelfPollsInbox()` branch |
| The next protocol line tells it to run `muxcode inbox` when "You have new messages" is injected | Same branch |
| The Stop hook's relaunch text says the same: "returns it for you to process" | `StopHookPollReason`, `bus/hook.go` |

So the message exists in one place after the listener returns: the background task's output. An
agent that runs `muxcode inbox` instead of reading that output finds nothing, because the listener
already took it.

One observation from plan's own pane, 2026-12-08 12:15–13:08: when its listener completed, Claude
Code's completion notice carried the task's output-file **path** and a one-line summary, not the
message text, with a note not to read the file unless needed. Plan read the file and found the
request there.

- [ ] *Unverified:* that this is why commit ran `muxcode inbox` — the notice gives a path, the
  prompt names `muxcode inbox` one line later, and no instruction says "read the listener's output
  file". The pane text shows what commit did, not why
- [ ] *Unverified:* that the retry's re-queued message is lost the same way. Two notify → retry →
  rescue cycles with an idle agent fit it; no row shows the second consumption
- [ ] *Unverified:* whether the model matters. Both reported cases are commit on Claude Sonnet;
  plan (Fable) read the file

### Why diagnose reads healthy

The listener's `acked` receipt is written when it consumes, before any agent has read anything. The
receipt-gap check in `bus/diagnose.go` reports only messages with **no** receipt, and its evidence
line says "a receipt records that the agent read the message". Here the receipt records that the
listener printed it. With a receipt, an empty inbox, a live agent and a running listener, nothing
is left for diagnose to flag.

- [ ] *Unverified:* traced from the comments in `inbox.go` and the check's text, not by following
  the receipt write through `bus.Receive`

The daemon does notice, from the task side: the idle-task rescue fires. Diagnose does not read
that.

### Secondary observation

After `muxcode reload commit` in the `is-advising-gateway` session, the commit pane's input box
showed `❯ Password:` parked at the prompt.

- [ ] *Unverified:* its source — a credential prompt leaking into the pane, or injected text.
  Nothing in the evidence says which, or whether it is related

### Blast radius

- Every request to the affected role is lost while it lasts. For commit that is every git
  operation from edit.
- A same-provider reload did not recover it (as reported).
- The loss is silent at the role: the requester learns only from `no-answer`, 90 s and one retry
  later.
- Any Claude role runs the same listener under the same prompt text, so none is exempt by
  construction.

### Family

| Spec | Relation |
|------|----------|
| [MUX-156](../completed/MUX-156-orphaned-inbox-listener-consumes-into-the-void.md) | Orphaned listeners acked messages into stdout nobody read. Fixed for orphans; this is the same loss with the listener's parent alive |
| [MUX-253](../completed/MUX-253-idle-rescue-times-out-an-agent-waiting-on-a-background-shell.md), [MUX-240](../completed/MUX-240-idle-task-rescue-acts-on-a-role-with-live-background-work.md) | The idle-task rescue that reports this loss |
| [MUX-050](../completed/MUX-050-delivery-acknowledgement.md) | Receipts as proof of delivery — the proof this defect makes false |

## Decisions

### Open — the user's

The defect report allows either remedy. They are not equivalent, and Phase 2 needs one chosen.

| Option | What changes | Cost |
|--------|--------------|------|
| **A. The listener only waits** | It returns when a message is present without consuming or acking; the agent's `muxcode inbox` consumes and writes the receipt | A receipt again means the agent read it. The Stop hook would relaunch a listener that returns at once while the inbox is non-empty — the relaunch must not spin |
| **B. The listener keeps consuming; the agent reads its output** | Prompt and Stop-hook text name the output file and forbid `muxcode inbox` as the follow-up | No code change to delivery. Still depends on the agent doing as told, and the receipt still predates the read |
| **C. Both** | A, plus the prompt text made unambiguous | Most work |

Plan's recommendation is A: it removes the state in which a message is acked and unread, instead
of asking each agent to avoid it.

## Requirements

### Acceptance criteria

- [ ] A message received while an agent's background listener is running is acted on by that
  agent: a send to an idle role with the listener running ends in a response, not a `no-answer`
- [ ] After the listener exits, the message is reachable by the road the agent is told to use —
  `muxcode inbox` returns it (option A), or the protocol reads the listener's output (option B).
  Which one is documented
- [ ] The role prompts and the Stop hook's relaunch text say the same thing, and it matches the
  behaviour
- [ ] A receipt is not written for a message no agent has read, or diagnose no longer treats that
  receipt as proof of a read
- [ ] `muxcode diagnose <role>` flags a role whose task was rescued or retried while its inbox
  reads 0 — consumed but unanswered
- [ ] Negative control: a role with no pending messages and no rescued task still reports healthy
- [ ] Negative control: a role that answered its request reports healthy, with no
  consumed-but-unanswered finding
- [ ] No message is delivered twice when the listener and a `muxcode inbox` run close together

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/cmd/inbox.go` | `inboxPoll` — the listener, its destructive read and receipt |
| `tools/muxcode/bus/prompt.go` | `BuildProtocol` — the listener protocol text every Claude role gets |
| `tools/muxcode/bus/hook.go` | `StopHookPollReason` and the Stop-hook relaunch decision |
| `tools/muxcode/bus/diagnose.go` | Receipt-gap check; home of the new finding |
| `tools/muxcode/bus/delivery.go` | Receipts |
| `tools/muxcode/daemon/daemon.go` | Idle-task retry and rescue, `checkPollHealth` |
| `agents/*.md` | Role definitions that describe the listener |

## Implementation

### Phase 1: Evidence

- [ ] Reproduce in a scratch session: idle Claude role, listener running, one send — record
  whether the role answers, and what its pane does when the listener completes
- [ ] Capture what Claude Code hands the agent when a background task completes: the message
  text, or only an output-file path
- [ ] Trace the receipt: confirm where `acked` is written for a listener-consumed message
- [ ] Settle whether the retry's re-queued message is consumed the same way
- [ ] Record whether the loss follows the model, the role, or neither
- [ ] Record the user's choice of option A, B or C under [Decisions](#decisions)
- [ ] Look for the source of the `❯ Password:` text; file it separately if it is unrelated

### Phase 2: Deliver the message

- [ ] Implement the chosen option in `inboxPoll` and/or the protocol text
- [ ] Option A only: keep the Stop hook from relaunching a listener that returns at once on a
  non-empty inbox
- [ ] Make `BuildProtocol` and `StopHookPollReason` agree with each other and with the behaviour
- [ ] Unit tests: the listener's return leaves the message where the protocol says it is; a
  receipt is not written before the read (or is told apart from one)
- [ ] Negative control: a second read after the agent's own does not return the message again

### Phase 3: Diagnose

- [ ] Add a consumed-but-unanswered finding: an open or timed-out task, or an `idle-task-retry` /
  `idle-task-rescue` row, on a role whose inbox reads 0
- [ ] Name the lost request ids and the remedy in the finding
- [ ] Negative controls: no pending work → healthy; request answered → healthy

### Phase 4: Docs

- [ ] `docs/agents.md` — the listener protocol and what a receipt proves
- [ ] `docs/architecture.md` — delivery receipts and the rescue
- [ ] `docs/agent-bus.md` — `muxcode inbox --poll --loop` and `muxcode diagnose`
- [ ] `CLAUDE.md` — the delivery-acknowledgement line, if what a receipt proves changes

### Phase 5: Integration test

- [ ] Create `scripts/test-listener-delivery.sh`, hermetic, on a private tmux server, with a
  coverage floor and an entry in `docs/integration-tests.md`
- [ ] Send to an idle role whose listener is running → the message is reachable by the documented
  road, and the task ends answered with no `idle-task-rescue` row
- [ ] Control from a build with the fix reverted → the 2026-12-08 outcome: inbox empty after the
  listener returns, `idle-task-retry` then `idle-task-rescue`
- [ ] A role with a consumed, unanswered request → `muxcode diagnose <role>` reports the finding
  and names the request
- [ ] Negative control: a role with no pending messages → `diagnose` reports healthy
- [ ] Negative control: listener and `muxcode inbox` run together → the message is delivered once
- [ ] Run the script and verify every check passes at or above the floor

## Out of scope

- Non-Claude providers: they run no listener (`SelfPollsInbox()` is Claude only).
- Removing the pane-scrape delivery machinery ([MUX-012](./MUX-012-remove-gated-pane-scrape-delivery.md)).
- The idle-task rescue's own timing.

## Status

Backlog
