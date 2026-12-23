# muxcode — CLI Reference

Single Go binary for inter-agent communication in muxcode sessions. Manages message routing, persistent memory, inbox notifications, and the dashboard TUI.

## Module Location

```
tools/muxcode/
```

## Build Instructions

From the repo root:
```bash
make build
```

The binary is built to `bin/muxcode` and installed to `~/.local/bin/muxcode`.

## CLI Reference

### `muxcode init`

Initialize the message bus directory structure for a session.

```bash
muxcode init [--memory-dir PATH]
```

Creates the per-session bus directory at `~/.local/state/muxcode/bus/muxcode-bus-{SESSION}/` (`$MUXCODE_BUS_DIR`; print it with `muxcode bus-dir` — see [Bus directory location](architecture.md#bus-directory-location)) with `inbox/`, `lock/`, and `log.jsonl`. Optionally initializes the persistent memory directory.

### `muxcode bus-dir`

Print a session's resolved bus directory, for scripts and anything not launched by muxcode.

```bash
muxcode bus-dir [session]
```

| Case | Result |
|------|--------|
| Session given, or `$BUS_SESSION` set | Prints the absolute directory, exit 0 |
| Neither | Exit 2 |

Inside a pane, hook or daemon muxcode launched, `$MUXCODE_BUS_DIR` already holds the same answer:
`${MUXCODE_BUS_DIR:-$(muxcode bus-dir)}`. Integration scripts use `scripts/lib/muxcode-bus-dir.sh`
(`muxcode_bus_dir <bin> <session>`). Nothing computes the path itself — see
[Bus directory location](architecture.md#bus-directory-location).

### `muxcode send`

Send a message to another agent's inbox.

```bash
muxcode send <to> <action> ("<payload>" | - | --payload-file PATH) [--type TYPE] [--reply-to ID] [--no-notify] [--force] [--wait] [--track]
```

- `<to>` — target agent role (edit, build, test, review, deploy, run, commit, analyze, api, watch)
- `<action>` — action name (build, test, review, deploy, run, commit, analyze, notify, etc.)
- `<payload>` — message content (quoted string), given inline. Keep it short and single-line; see [Payload sources](#payload-sources) for anything longer
- `-` — in the payload's place, reads the payload from stdin, byte for byte
- `--payload-file PATH` — sends the file's content as the payload, byte for byte, a trailing newline included
- `--type TYPE` — message type: `request` (default), `response`, or `event`
- `--reply-to ID` — ID of the message being replied to. On a `response` the id is resolved before the send (MUX-225): one the bus knows — a message in the bus log, or a tracked task — is used as given. One that names **no** message is never accepted silently: if the sender holds exactly one open request whose reply goes to the role it is replying to (the request's reply target — its sender, or the `reply_role` it names, so a test-chain review request answers edit; `daemon` counts as edit), the reply is attached to that request, with a note on stderr and a `reply-to-repaired` row; with none or several, the reply is refused — `NOT SENT`, exit 1 — and a ready-to-copy reply command is printed for each request the sender holds open. Either way edit is told once per sender and id. There is no nearest-id matching. Copy the id from the request's own reply command; do not retype it
- `--no-notify` — skip tmux notification to the target agent
- `--force` — bypass pre-commit safeguard (only relevant when sending commit actions to the commit agent)
- `--wait` — after sending, poll the sender's inbox every 500ms until a response arrives or timeout. Timeout controlled by `MUXCODE_INBOX_POLL_TIMEOUT` (default 600s). The response is printed to stdout inline. **Auto-degrade:** if no response arrives within `MUXCODE_WAIT_DEGRADE_SECS` (default 90s; `0` disables), the send is converted into a tracked task and returns immediately — the sender unblocks and drains its inbox, and the daemon wakes it when the result lands (same self-heal as `--track`). Backed by `awaitOrTrack`/`degradeWaitSecs` in `cmd/send.go`. **Heartbeat (MUX-010):** while it blocks, `--wait` prints `still waiting on <role> (<n>s elapsed)` to **stderr** about every 30 s, until the reply, the degrade or the timeout — liveness, not a failure. Stdout carries only what it carried before, and a reply that lands inside the first interval prints none. With the default 90 s degrade a waiting send prints two or three lines.
- `--track` — after sending, create a tracked task and return immediately. The daemon auto-completes the task when the response arrives and wakes the sender via inbox notification. Use for long-running or fire-and-forget operations. Mutually exclusive with `--wait`.

#### Payload sources

A send takes its payload from exactly one source (MUX-010; `resolvePayload`, `parseSendFlags` in `cmd/send.go`):

| Source | Form | Warned about? |
|--------|------|---------------|
| Inline | `muxcode send plan update-docs "Record Phase 2's findings"` | Yes, if it holds a newline or exceeds 500 characters |
| File | `muxcode send plan update-docs --payload-file /tmp/findings.md` | No — sent by reference |
| Stdin | `printf '%s\n' "line one" "line two" \| muxcode send plan update-docs -` | No — sent by reference |

- **By reference means byte for byte.** A file or stdin payload is sent exactly as given. A file that ends in a newline, as most do, sends a payload that ends in one.
- **One source only.** `--payload-file` given twice, with an empty path, or beside an inline payload exits 1 and sends nothing; so does a file that cannot be read, naming its path, and a send with no payload at all.
- **A by-reference payload prints no warning** and is never refused by strict mode: passing content by reference is the remedy the warning asks for, and the command line stays one line that matches the `Bash(muxcode *)` permission glob. It is otherwise the same message — the inbox cap and every authority check still apply.
- **An inline payload of exactly `-` means stdin.** It cannot be sent as text.

**The warning block.** An inline payload that holds a newline or exceeds 500 characters prints a block on stderr, every line prefixed `!! `: a `WARNING` header, one `cause:` line per cause, the consequence — a command line carrying it misses the `Bash(muxcode *)` permission glob, so the agent gets a permission prompt instead of the send — and the two remedies (`--payload-file <path>` or `-`; a `/tmp/<name>.md` file plus a one-line pointer). The payload is still sent: a warning is not a refusal, so do not send that message again — a second copy duplicates the work once the dedup window has passed. Send the next one by reference.

**Strict mode.** With `MUXCODE_SEND_STRICT` on, that same payload is refused instead: the block is printed, then `NOT SENT`, exit 1, and nothing is written to either inbox or the bus log. The refusal reads the warning's own predicate, so the two never disagree. It is off by default; see [Configuration](configuration.md) for the values. `MUXCODE_SEND_STRICT` is on unless empty, `0`, `false`, `no` or `off`.

**Delegation message hygiene.** Sends are short, single-line and intent-level — `validatePayload()` flags newlines or >500 chars, and such a payload misses the `Bash(muxcode *)` glob and prompts instead of delivering. The `!!`-prefixed stderr block is `payloadWarningBlock`; strict mode refuses instead — NOT SENT, exit 1, nothing written (MUX-010). Delegate intent, not pre-baked commit messages or file lists. Prefer `--track`; `--wait` only when the result is needed next — a blocking `--wait` prints `still waiting on <role> (<n>s elapsed)` to stderr every 30 s, liveness, not failure. Re-requests must state what changed — an identical re-send reads as a duplicate. Long content goes **by reference** — `muxcode send <to> <action> --payload-file <path>` or `-` for stdin, one source only, sent byte for byte with no warning — or in `/tmp/<name>.md` with a one-line pointer. A multi-line payload is flattened (` ⏎ `) on every road that types it into a pane, and `FormatMessage` indents its continuation lines so none can forge a `To reply:` header. Reply IDs are looked up, never reconstructed; a reply whose action does not match your request is suspect.

**How a receiver sees a multi-line payload.**

| Road | Rendering |
|------|-----------|
| `muxcode inbox` (`FormatMessage`) | Whole. Continuation lines are indented two spaces, so no payload line can begin `To reply:`, `Reply to:` or `--- Message from` and pass for a header |
| Typed wake — OpenCode and scrape-road Codex | Flattened to one line, each newline shown as ` ⏎ `, because a newline typed into a composer submits the prompt mid-payload. The re-drive flattens the same way |
| Claude and hook-road Codex wakes | The payload is never typed; the agent reads it from its inbox |
| At rest (inbox, bus log, task store) | JSONL, newlines escaped; it round-trips whole |

**Pre-commit safeguard:** When sending a commit action (`commit`, `stage`, `push`, `merge`, `rebase`, `tag`) to the commit agent, the bus checks that all other agents (excluding edit, commit, watch) have empty inboxes, are not busy, and have no running background processes. If any agent has pending work, the send is blocked with an error. Use `--force` to bypass.

**Dedup guard:** Duplicate messages (same `from`, `to`, `action`, `type` tuple) within a 30-second window are automatically suppressed. The check and send are performed atomically under a file lock (`dedup.lock`) to prevent TOCTOU races. System actions are never deduped. Configure the window via `MUXCODE_DEDUP_WINDOW` env var (seconds); set to `0` to disable.

**In-flight dedup:** a tracked request is not sent again while the **same sender's** earlier request to the same role under the same action is still in flight — the key is `(from, to, action)` (`FindInFlightTask`/`HasInFlightTaskForRole`, `bus/dedup.go`). It exists for a sender retrying its own request after a killed `--wait`: `--track` prints `NOT SENT` naming the existing task and exits 1, `--wait` reattaches to it, and a graph dispatch (sent as `daemon`) adopts only the daemon's own task. Another sender's in-flight task to the same role and action never suppresses a send — before MUX-155 the key was `(to, action)`, so one agent's unanswered `notify` to edit silently dropped every other agent's. `--force` bypasses it.

**A message that was not written says so:** `muxcode send` prints `NOT SENT — <reason>` and exits 1, never `Sent …`, on every road where nothing is written (`notSent`, `cmd/send.go`) — and records no tracked task for it, since a task for an undelivered message would re-arm the guard against the retry. The roads:

| Not sent because | Decided by | Before MUX-155 |
|------------------|------------|----------------|
| The sender's own request to that role and action is in flight (`--track`; names the task) | The CLI's pre-send check (`FindInFlightTask`) | "already tracking", exit 0 |
| The sender's own identical request is already in the inbox or in flight | `bus.Send` → `ErrSendSuppressed` | Reported by the CLI already |
| The same sender, target and action were logged within the dedup window (`MUXCODE_DEDUP_WINDOW`) | `SendIfNotDuplicate` | "Suppressed duplicate …", exit 0 |
| The relay-loop guard tripped (`MUXCODE_RELAY_SUPPRESS_THRESHOLD`) | The CLI's loop guard | "Suppressed repeated request …", exit 0 |
| Existing responses already answer this exact request (the answer is printed) | The CLI's existing-answer check | The answer printed, exit 0 |
| The reply's task is already answered (a duplicate reply) | `bus.Send` → `ErrReplySuppressed` — the reply already recorded stands | `Sent response:…`, exit 0 |
| The message is addressed to its own sender — other than the launch-time `startup` request, or a response carrying `--reply-to`, which is recorded as a completion without delivery | `bus.Send` → `ErrSelfSendDropped` | `nil`, reported as sent |
| Nothing can read the addressed role's inbox (MUX-145; any message type) | `bus.Send` → `ErrNoConsumer` (`refuseWithoutConsumer`, `bus/consumer.go`) | Written to an inbox nobody read |
| A **response** carries a `--reply-to` naming no message, and the sender holds no single open request from the role it is replying to (MUX-225) | `bus.ResolveResponseReplyTo` → `ErrReplyToUnknown` (`bus/reply_to.go`), before the message is built; a `reply-to-unknown` lifecycle row; a reply command printed for each open request. With exactly one such request the reply is attached to it instead (`reply-to-repaired`) | `Sent`, correlated to nothing — the request it meant stayed open until its task expired; on 2026-11-14 a passing test run failed its graph node that way |
| A **response** repeats the last response delivered on the same `(from, to, action)` within the window (MUX-175) | `bus.Send` → `ErrResponseSuppressed` (`brakeRepeatedResponse`, `bus/response_brake.go`); a `response-suppressed` lifecycle row; the message ends "a response with nothing new needs no reply" | Delivered — two agents could acknowledge each other indefinitely |
| A **build, test or review request** is issued from a different git tree than the receiving agent's pane (`muxcode send`; [MUX-142](requirements/completed/MUX-142-spawn-worker-delegates-into-wrong-tree.md)) | `CheckCrossTree` (`bus/cross_tree.go`); a `cross-tree-refused` lifecycle row. Fails open on an unresolvable tree; `MUXCODE_CROSS_TREE_GUARD=0` opts out. A bus message carries no tree, so the request was answered silently about main | Delivered |
| An **inline** payload holds a newline or exceeds 500 characters and `MUXCODE_SEND_STRICT` is on (MUX-010) | The CLI, before the message is built (`sendStrict`, `cmd/send.go`); the warning block is printed first. `--force` does not deliver it; send it by `--payload-file` or stdin | Warned about and sent — as it still is with strict mode off |
| The addressed inbox already holds 50 unconsumed messages (MUX-180; any message type, a reply or an agent's own startup message included) | `bus.Send` → `ErrInboxFull` (`appendCapped`, `bus/inbox_cap.go`); one `inbox-full` lifecycle row per episode and one `inbox-full` event to edit. Nothing queued is dropped; sends are accepted again once the role's consumer drains it below 50 | Appended without limit — an inbox nobody read reached 109 |

Each request road's message ends "Re-send with --force to deliver anyway". A script that sends a deliberate duplicate must expect exit 1.

**The response brake (MUX-175).** Two agents that each answer the other's acknowledgement never stop on their own — on 2026-09-10 build and test traded `Acknowledged.` every 4–5 s until a person told them to stop, and the loop detector only alerts. So a response is refused when its text matches the last one delivered on the same sender, recipient and action:

| Rule | Detail |
|------|--------|
| What matches | Exact equality after folding case, whitespace and punctuation (each punctuation or symbol character becomes a space). Numbers and ids stay significant: `10/23` and `11/23` differ. There is no count — the first repeat is refused |
| Compared against | The last response **delivered** on that `(from, to, action)`, and only if it was delivered within `MUXCODE_RESPONSE_SUPPRESS_WINDOW` seconds (default 300; `0` turns the brake off). A refused attempt neither replaces it nor restarts the window, so a pair that keeps retrying is delivered again once the window has passed |
| Never braked | A `request`. A response whose `--reply-to` names a request still awaiting its answer — an in-flight tracked task, or a request with no response recorded, such as a graph spawn worker's seed. `--reply-to` naming nothing, a response, or a request already answered gives no exemption |
| What the sender sees | `NOT SENT`, exit 1. `--force` does not deliver it. Nothing reaches the recipient's inbox or the auto-CC copy to edit |
| What it does not stop | A loop whose text changes every round (a counter, a timestamp, a fresh id) is never an exact match. `DetectMessageLoop` still alerts on the frequency pattern |
| Worth knowing | The key is the pair and action, not the request: the same short status line sent twice in five minutes, with no open request behind it, is refused the second time. Say something new, or reply to the request |

**No consumer, no send (MUX-145).** A message is refused when nothing can read the inbox it would land in — the inbox of `WindowForRole(to)`, so a hosted role is judged on its host. `RoleHasConsumer` (`bus/consumer.go`) answers; any one of these is a consumer:

| Consumer | Read from |
|----------|-----------|
| A window for the role | `TmuxListWindowNames` + `RoleHasWindow` |
| A live inbox listener — `--poll` or `--wait` | `IsPolling`, `IsWaiting` |
| A running headless agent | `IsHarnessActive` — the harness's pid marker. This is what covers the `prompt` role: a prompt agent that is merely enabled, not running, is not a consumer |
| A window list that cannot be read, or is empty — no tmux server, or no session yet, as at launch before the first window exists | Indeterminate counts as a consumer, so a tmux blip never refuses a session's sends |
| A spawn worker role | Always — its seed is sent before its window exists |

A mode role (`research`, `auto`) gets no exception: one never cycled to has no hold window and no listener, so a send to it is refused. Mode cycling swaps whole windows and keeps the hold window by name, so from the first cycle on the role has a window — shown or held — and receives normally. Nothing in muxcode sends to a mode role before its first cycle (its `startup` request is sent from the agent launch inside the hold window that cycling creates); only an explicit earlier send is refused, where before it queued until the cycle.

A window is not the test: a role with no window whose own listener or headless agent is running receives normally. A self-send (the startup bootstrap) is exempt from this check — though not from the inbox cap, which refuses it like any other message when the inbox already holds 50. The CLI prints `NOT SENT — … has no window, inbox listener or headless agent …; launch the role or stop routing to it` and exits 1; `--force` does not deliver it. The refusal writes one `send-no-consumer` lifecycle row (warn, source `bus`) and one `[send] REFUSED …` stderr line per role per episode — a `send-no-consumer-<role>.marker` in the bus directory is created by the first refusal and removed by the first send that finds a consumer. Every refusal still returns the error to its caller, so each `muxcode send` reports `NOT SENT`. The daemon's own roads ask the same question before they reach `Send` (MUX-180): `bus.Notify` does not notify such a role at all — no trigger file, no injection attempt, one `notify-no-consumer` row per episode — and the analyze route does not move the workflow to `analyzing` or send (`bus.RouteToRole`, one `route-no-consumer` row per episode). Each road keeps its own marker (`<event>-<role>.marker`), and a consumer appearing ends the episode, so the next absence is reported again. `MUXCODE_CONSUMER_GUARD=0` turns the refusal off ([Configuration](configuration.md)).

A delivered message still prints `Sent …` and exits 0, and `--wait` on the sender's own in-flight request still reattaches rather than failing.

**Relay-loop suppression:** repeated identical agent-to-agent request relays are dropped once the same `(from,to,action)` tuple fires `>= MUXCODE_RELAY_SUPPRESS_THRESHOLD` times (default 4; `0` disables) within `MUXCODE_RELAY_SUPPRESS_WINDOW` seconds (default 300). Scoped to non-edit senders — prevents wedged relay storms (e.g. `run→watch` when the watch agent is stood down). Backed by `bus.CountRecentRequestTuple` (`guard.go`) and a guard in `cmd/send.go`.

**Stuck-task self-heal:** a tracked task left `in-flight` (delivered while the target was busy, never responded) used to permanently block all new sends matching its dedup key — `(to,action)` then, `(from,to,action)` since MUX-155 — via the dedup guard — even `--force` couldn't bypass it, so the target silently stopped receiving messages. Now `bus.TaskExpired` lets `HasInFlightTaskForRole`/`FindInFlightTask` (`dedup.go`) ignore expired in-flight tasks, and the daemon's `checkTrackedTasks` times them out (lifecycle `task-timeout`). Tasks self-heal after their timeout (default 600s). See also `muxcode deliver <role> [--force]` to force-drain a target's pending inbox.

Auto-detects sender from `AGENT_ROLE` env var or tmux window name.

**Examples:**
```
# Blocking — wait for response inline
$ muxcode send build build "Run ./build.sh and report results" --wait
Sent request:build to build

--- Message from build at 14:32:05 ---
Type: response  Action: build
Content: Build succeeded. 0 errors, 0 warnings.

# Non-blocking — track and continue working
$ muxcode send deploy deploy "Deploy to dev01" --track
Sent request:deploy to deploy
Tracking task 1779979541-edit-d2c7d769 — response will arrive in inbox
```

**Message hygiene:** keep delegations short, single-line, and intent-level.

- **Short, single-line, no newlines.** `validatePayload()` flags an inline payload
  that contains newlines or exceeds 500 chars, and the send prints the `!!`-prefixed
  warning block described under [Payload sources](#payload-sources). The warning is
  advisory but real — a long or multi-line payload can miss the
  `Bash(muxcode *)` permission glob and trigger a permission prompt instead of
  delivering cleanly. Treat it as an error to fix in the next send, not noise — the
  warned message itself was delivered, so it is not re-sent; `MUXCODE_SEND_STRICT`
  makes it a refusal, and only a send that printed `NOT SENT` is retried, by
  reference.
- **Delegate intent, not pre-baked artifacts.** Describe *what* you want done and
  let the receiving agent compose the details. Don't hand the commit agent a full
  multi-line commit message or an exhaustive file list — say what to commit and
  let it stage tracked files and write the message.
  - Avoid: `muxcode send commit commit "Stage fileA fileB fileC fileD, commit with message '<long body…>', exclude untracked doc, then push"` (~580 chars, multi-field).
  - Prefer: `muxcode send commit commit "Commit the canvas-api fixes for PR #188 (exclude the untracked doc) and push; report new HEAD." --force --track`
- **File handoff for genuinely long or structured content.** When the work *needs*
  a lot of detail (many items, multi-line bodies, per-item instructions), write it
  to a scratch file and send a **short** message pointing the agent at the file —
  never inline the content into the bus payload. The file holds the data and the
  per-item instructions; the bus message stays one short line. This keeps the bus
  uncluttered and avoids the length/newline/glob pitfalls entirely.
  - Pattern: `Write /tmp/<descriptive-name>.md` (self-describing — include IDs,
    bodies, and how to process each entry), then:
    `muxcode send commit pr-read "Read /tmp/pr188-comment-replies.md and post each entry's body as a reply to its PR #188 review comment id; report how many of the 12 posted." --track`
  - Good for: batches of PR-comment replies, multi-file commit plans, long
    generated bodies, anything you'd otherwise cram into one giant payload.
  - Prefer descriptive `/tmp/<name>.md` names; the receiving agent reads the file
    directly.
- **Or send the content itself by reference.** When the receiver should have the
  content in its inbox rather than a pointer to it, pass it with
  `--payload-file <path>` or on stdin with `-`
  ([Payload sources](#payload-sources)). The command line stays one short line,
  nothing is warned about, and the receiver's `muxcode inbox` shows the payload
  whole. A pointer suits content the receiver works through item by item; a
  by-reference payload suits content it should read once, such as findings or a
  handoff.
- **`--track` is the default to reach for.** Use `--track` for fire-and-forget /
  long-running work so the sender keeps working; reserve `--wait` for when the
  result is needed before the next step. A healthy `--wait` polls every 500ms and
  prints a `still waiting on <role>` line to stderr about every 30 s — it is not
  stuck.

**Keep agents deliverable (no blocking foreground commands):** the daemon's
`checkIdleAgents()` delivers and notifies **only idle** agents. An agent stuck in
**active** state never receives its inbox — messages pile up unnotified
(`muxcode diagnose <role>` reports this as `active-with-stale-messages`; for Codex and OpenCode,
whose idle probe is a constant, it reports `wake-blocked-by-task` naming the in-flight task the
wake gate refused on — see [MUX-192](requirements/completed/MUX-192-stale-in-flight-task-starves-codex-delivery.md)).

- **Never run a blocking / never-exiting command in an agent's interactive pane.**
  `gh pr checks --watch`, `tail -f`, log follows, and interactive watchers keep
  the agent active indefinitely, starving its inbox. Route watch-to-completion
  work to the **watch** agent (log tailing) or a detached `muxcode proc`:
  - Avoid (in an agent pane): `gh pr checks 188 --watch`
  - Prefer: `muxcode proc start "gh pr checks 188 --watch" --name pr188-checks`
- **Recovering a wedged-active agent.** Recovery depends on whether the agent is
  *busy* or genuinely *frozen*:
  - **Busy** (will finish): it returns to idle on its own; the daemon then delivers.
  - **Frozen TUI** (`Escape`, `Ctrl-U`, **and** `Ctrl-C` all ignored, static
    display): keystroke- and marker-based recovery all **fail**. `muxcode
    agent-health --stop`/`--start` only toggles a marker (never touches the
    process); `muxcode reload` / `GracefulStop()` recover via `tmux send-keys`
    (Escape → `/exit` → C-c) which don't land on a frozen pane. A frozen-but-alive
    process also passes `IsAgentAlive`, so the daemon's auto-restart (it fires only
    on a **dead** process) never triggers.
  - **Reliable fix — kill the OS process.** Find the agent PID (`claude --agent
    <file>` under the role's pane) and `kill -TERM <pid>` (escalate to `-KILL` if
    it survives). The now-dead process triggers daemon auto-restart; the fresh
    agent re-reads its on-disk inbox on startup, so the pending message is not lost.
    Beware the "1 shell still running" indicator — it can be **stale** (no real
    child process), so don't waste time hunting a child to kill; terminate the
    agent CLI process itself.
  - **After respawn, confirm the inbox was drained.** A freshly respawned agent may
    sit idle without running its startup inbox check (the daemon notify doesn't
    always fire — the "post-restart wake gap"). If the pending message isn't picked
    up, wake it manually so it re-reads its inbox.

> Since MUX-241 the steps above have a command and a watchdog, for Claude agents.
> [`muxcode kill <role>`](#muxcode-kill) finds the agent's process, kills it and relaunches
> it resume-first, and the daemon's
> [frozen-agent watchdog](architecture.md#frozen-agent-watchdog) does the same on its own
> after 5 minutes frozen, then checks that the relaunched agent read the requests it froze
> on. The by-hand `kill` above remains the road for a Codex or OpenCode agent, which
> neither covers. Spec:
> `docs/requirements/completed/MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md`.

### `muxcode inbox`

Read messages from an agent's inbox.

```bash
muxcode inbox [--peek] [--raw] [--role ROLE] [--poll] [--loop]
```

- Default mode: consume messages and format as actionable prompts with reply commands
- `--peek` — non-destructive preview (does not consume messages)
- `--raw` — dump raw JSONL. No effect on `--poll`, which prints a notice, not messages
- `--role ROLE` — read a specific role's inbox (defaults to own role)
- `--poll` — block until a message arrives (watches `trigger-{role}.notify` mtime + inbox), then print a notice naming what is waiting and return **without consuming** (MUX-255, below). Sets a `polling-{role}.marker` that suppresses redundant daemon send-keys wake-ups while the poll is active — the agent pulls its own inbox instead of being pushed to.
- `--loop` — with `--poll`, keep polling past the poll timeout instead of exiting with nothing found. It still returns on the first waiting batch (`inboxPoll`, `cmd/inbox.go`). This is the **self-poll listener** each agent runs as a background job under the [delivery-acknowledgement](architecture.md#delivery-tracking) model; for Claude Code agents the [Stop hook](hooks.md#hook-stop-self-poll-re-launch) re-launches it after each return.

**The listener only waits (MUX-255).** When the inbox holds a message the listener peeks, prints a notice and exits. It never consumes and never writes a receipt; the agent's own `muxcode inbox` does both, so a receipt means an agent read the message, and its `acked_pid` is the reader's pid, not the listener's.

```
2 bus message(s) waiting in your inbox, NOT yet read:
  - 1796755121-edit-dfeada3a from edit: request commit
  - 1796755728-edit-562d5bcf from edit: request commit
Run `muxcode inbox` now to read and acknowledge them, act on each, then relaunch `muxcode inbox --poll --loop` as a background Bash command.
```

| In the notice | Not in it |
|---------------|-----------|
| One line per waiting message: id, sender, type and action (`listenerNotice`) | The payload — nothing can be acted on without the read that writes the receipt |
| The command that reads them — `muxcode inbox`, or `muxcode inbox --from X` for a listener started with `--from X` | |

Until 2026-12-09 the listener consumed, printed the messages and wrote the `acked` receipt itself, so its output was the only copy. Claude Code's background-task completion notice carries that output file's path, not its text, and says not to read it; an agent that ran `muxcode inbox` instead found the inbox empty. Commit lost two requests that way on 2026-12-08, and edit three graph dispatches on 2026-12-09. An abandoned listener now costs an unread notice: the message stays in the inbox, unreceipted, for the receipt-gap backstop. `SetPolling`'s newest-wins claim on the marker is unchanged.

A `--poll` listener ends **without printing a notice** on two conditions, checked every tick before the inbox is read:

| Condition | Check | Lifecycle row |
|-----------|-------|---------------|
| Its parent process is gone | `listenerOrphaned`: the parent pid recorded at start has changed, or is 1 | `listener-orphan-exit` (warn, source `inbox`): `<role> pid <pid>: parent <ppid> gone, exiting without consuming` |
| Its tmux session is gone | `TmuxHasSession`, about every 30 s | none |

The marker's holder also stops counting as a live poller once it loses its parent (MUX-156): `SetPolling` writes a `polling-{role}.parent` sidecar (`<listener pid> <parent pid>`) beside the marker, and `IsPolling` is false for a live holder whose recorded parent is pid 1 or no longer exists (`pollerOrphaned`, `bus/notify.go`) — so the Stop hook relaunches the agent's own listener instead of trusting an orphan. The marker is left in place (the holder exits on its next tick, and a new listener's claim terminates it); a marker with no sidecar, or one naming another pid, is judged as before.

The parent check exists because an orphaned listener still held its role's claim: it consumed the next batch into output nobody read while the receipt recorded it `acked` — a `run → edit` request answered 3½ minutes late on 2026-09-08, and a user-authorised deploy that never ran on 2026-09-10 (MUX-156). The message an orphan would have eaten stays in the inbox for the next live listener. Since MUX-255 no listener consumes, so that loss cannot recur even with the parent check gone; the check still ends an orphan and frees the marker.

**Example:**
```
$ muxcode inbox
You have new messages! Check below and reply to any that need action.

---
📨 Message from edit (request)
Action: build
Message: Run ./build.sh and report results
ID: 1708300000-edit-a1b2c3d4

→ Reply: muxcode send edit build "<your reply>" --type response --reply-to 1708300000-edit-a1b2c3d4
---
```

### `muxcode memory`

Read, write, search, and list persistent per-project memory.

```bash
muxcode memory read [role|shared]
muxcode memory write "<section>" "<text>"
muxcode memory write-shared "<section>" "<text>"
muxcode memory write-global "<section>" "<text>"
muxcode memory read-global [role]
muxcode memory context [--no-global]
muxcode memory context-global [--days N]
muxcode memory search <query> [--role ROLE] [--limit N] [--scope project|global|all]
muxcode memory list [--role ROLE] [--scope project|global|all]
muxcode memory stranded [--merge]
```

- `read` — read a specific role's memory or shared memory
- `write` — append to own role's memory file
- `write-shared` — append to the shared memory file
- `write-global` — append to the global (cross-session) memory file at `~/.config/muxcode/memory/`
- `read-global` — read global memory (shared or role-specific)
- `context` — output global + shared + role memory. Use `--no-global` to skip global memory section
- `context-global` — output only global memory (shared + role)
- `search` — keyword search across all memory entries with relevance scoring (header matches weighted 2x). Supports `--role` to filter by role, `--limit` to cap results, and `--scope` to filter by source (`project`, `global`, or `all`; default: `all`). Query terms are matched case-insensitively via substring matching. Silent output on no results.
- `list` — show a columnar inventory of all memory sections across all roles. Supports `--role` to filter by role and `--scope` to filter by source.
- `stranded` — list `.muxcode/memory` directories below the checkout root other than the project's own: memory a muxcode before MUX-223 wrote beside whatever directory the command ran in. It skips the project memory directory and its keep directory wherever `BUS_MEMORY_DIR` puts them, the root's own `.muxcode/memory`, `.git` and `node_modules`, and follows no symlink. `--merge` merges each one into project memory and deletes nothing:

  | Step | What |
  |------|------|
  | Back up | The project's existing file is copied to `.muxcode/stranded-memory/backup-<stamp>-<random>/` before it is touched — one directory per invocation, the first copy of a file winning |
  | Merge | Entry by entry into the same file under project memory: timestamp order, exact duplicates skipped. A file that adds nothing is not rewritten |
  | Keep | The stranded directory is moved intact to `.muxcode/stranded-memory/<its path below the root>` |

  The merge holds the project memory lock (`.memory.lock` in the memory directory), the one `memory write` and `session compact` take, so an entry appended while it runs is not lost. Exit 0 when the listing or merge completed, 1 on error or outside a git checkout.

Project memory is stored in `.muxcode/memory/` at the project root, whatever directory the command runs from (MUX-223): an absolute `BUS_MEMORY_DIR` wins — the launcher exports one into every session — else the main checkout's root found through `git rev-parse --git-common-dir`, so a worktree shares it. With neither — outside a git checkout, `BUS_MEMORY_DIR` unset — a write (`memory write`, `session compact`) fails naming `BUS_MEMORY_DIR`, a read finds no project memory, and `context` returns global memory only. A relative `BUS_MEMORY_DIR` is an error. Global (cross-session) memory is stored in `~/.config/muxcode/memory/` and persists across all projects.

**Search examples:**
```bash
$ muxcode memory search "pnpm build"
--- [build] Build Config (2026-02-21 14:27) score:4.0 ---
use pnpm for all builds

$ muxcode memory search "permission" --role shared
--- [shared] Agent Permissions (2026-02-21 14:30) score:2.0 ---
edit agent must never run build commands directly

$ muxcode memory list
shared     Agent Permissions                    2026-02-21 14:27
edit       delegation rules                     2026-02-20 17:30
build      Build Config                         2026-02-21 14:27
```

### `muxcode watch`

Run the bus daemon (unified background supervisor).

```bash
muxcode watch [session] [--poll N] [--debounce N] [--monitor]
```

- Polls agent inboxes and notifies agents via `tmux display-message` (passive status bar flash) when new messages arrive
- Monitors the analyze trigger file and routes file-edit events to relevant agents based on file patterns
- `--poll N` — inbox polling interval in seconds (default: 2)
- `--debounce N` — trigger file debounce interval in seconds (default: 8)
- `--monitor` — run as daemon health monitor instead of the daemon itself. Checks the daemon keepalive every 15 seconds; if stale (>30s), kills and relaunches the daemon process. Exits cleanly when the tmux session is gone.

Without `--monitor`, runs in a split-left window's left pane as the primary daemon. With `--monitor`, runs as a companion background process launched by `LaunchSession()`.

#### Trigger file format

The trigger file (`/tmp/muxcode-analyze-{SESSION}.trigger`) is written by `muxcode hook analyze` with one line per file edit:

```
<unix-timestamp> <filepath>
```

When the daemon detects a change in the trigger file, it starts debouncing. After the debounce interval elapses with no further changes, the daemon:

1. Reads the trigger file and collects unique file paths
2. Sends an aggregate `analyze` event to the analyst agent with all edited files
3. Truncates the trigger file

Per-file routing to specific agents (test/deploy/build) is handled earlier by `hook analyze` at edit time — the daemon only handles the aggregate analyst notification.

### `muxcode version`

Print the binary's stamped build identity.

```bash
muxcode version                      # the identity line
muxcode version --json               # the same facts as JSON
muxcode version --at-least v0.1.0    # precondition check, by exit code
muxcode --version                    # same line as `muxcode version`
muxcode -v                           # same line as `muxcode version`
```

```
muxcode v0.1.0 (a1b2c3d, 2026-09-02, go1.22.0 darwin/arm64)
```

- `--json` carries exactly six fields — `version`, `commit`, `date`, `go`, `os`, `arch` — the same facts as the line. The field set is a documented contract, pinned by `scripts/test-version.sh`.
- **`--version` and `-v` never reach the launcher.** `routeFor()` (`main.go`) intercepts them ahead of the path fallback that would otherwise treat an unrecognised first argument as a project directory — so they print the line, exit 0, and create no tmux session, no bus dir, and nothing in the working directory.
- **A bare first argument one edit away from a subcommand is refused, not launched.** That same path fallback is what turned `muxcode agents` into a session on 2026-09-15: `agents` is `agent` plus an `s` **and** a real directory in this repo, so the launcher resolved it against cwd, started a 10-window fleet named `agents` with `agents/` as its working directory, and left a generated `agents/.codex/` behind. `routeFor()` now runs a near-miss check *behind* the exact-subcommand match and *ahead* of the path fallback: a first argument spelled as a bare name — no `/`, no leading `.` or `~` — within one insertion, deletion or substitution of any known subcommand (`withinEditDistance1`, `nearestSubcommand`) exits 1 with a did-you-mean and creates nothing. A second argument does not rescue it (`muxcode agents my-session` is refused too), and ties resolve to the lexicographically smallest subcommand so the message is stable across runs.

  ```
  Refusing to launch a session from: muxcode agents

  That looks like a misspelled subcommand. Did you mean:  muxcode agent ...
  To launch a session for the directory instead:  muxcode ./agents
  ```

  **Path spelling is the escape hatch.** A directory whose name shadows a subcommand is launched by path — `muxcode ./agents`, `muxcode /repos/agents`, `muxcode ~/repos/agents` — because `isPathLike` exempts anything containing a separator or starting with `.` or `~`; `muxcode launch <path> [<name>]` stays unguarded as well. Ordinary project names (`my-project`, `muxcode`) are not near-misses and launch as before, and every name in `knownSubcommands` still dispatches to its handler — the guard sits behind that check, pinned by `TestEveryKnownSubcommandStillDispatches`. It joins the refusals added on 2026-09-14, when a test agent guessing the calling convention started four stray sessions: a help flag prints usage, any other leading `-` is a flag and never a directory, and a call carrying more than `<path> [<name>]` (or naming a subcommand where the session name goes) is a subcommand call that lost its subcommand, refused with `To launch anyway: muxcode launch …`. The residue of both incidents is ignored wherever a stray launch puts it — `.gitignore` carries `**/.codex/AGENTS.md`, `**/.codex/hooks.json` and `**/.opencode/agents/*.md`, because the root-anchored patterns left `agents/.codex/` untracked for `git add -A` to stage. Routing is pinned by `TestRouteFor` (`main_test.go`).
- `--at-least vX.Y.Z` exits by **comparison outcome, not success/failure** — the tri-state is the point, for script preconditions (`2` is an untagged dev build):

  | Exit | Meaning |
  |------|---------|
  | `0` | at or past the requested version |
  | `1` | older — the message names both versions on stderr |
  | `2` | **uncomparable** — an untagged dev build reports a bare commit, which has no SemVer rank |

  Exit `2` is not an error. Treating it as failure would block every developer running a tree-built binary between tags; treating it as success would let a genuinely stale binary through. Scripts should branch on all three — `scripts/lib/muxcode-version.sh` does, and is the shared way to assert a precondition:

  ```bash
  . "$(dirname "${BASH_SOURCE[0]}")/lib/muxcode-version.sh"
  require_muxcode_version "$MUX" v0.1.0 MUX-103 || exit 1
  ```

  A binary predating the `version` verb routes the word to the launcher as a project path and exits 1, which reads correctly as "older".

- Comparison follows SemVer 2.0 (`bus/version.go` `CompareSemver`): a describe suffix `-N-g<sha>` sorts **after** its tag but below the next patch, a pre-release sorts **before** its release, and `-dirty` is ignored.
- **Stamping**: `make build` is the single definition of the ldflags, setting `Version`/`Commit`/`BuildDate` via `-X` from `git describe --tags --always --dirty`. An unstamped source build falls back to Go's embedded VCS info (`debug.ReadBuildInfo`), then to `devel` — it never prints an empty version.

The daemon records this same identity to `daemon.version` at startup, which is what makes
[`upgrade-daemons`](#muxcode-upgrade-daemons) version-aware and what `muxcode diagnose` compares to
raise `binary-daemon-version-mismatch`.

### `muxcode upgrade-daemons`

Restart all running session daemons so they pick up the freshly installed binary.

```bash
muxcode upgrade-daemons [--dry-run] [--force] [--session <name>]
```

- Long-lived daemons keep executing the code loaded at their launch — a `make install` that fixes daemon behavior does not reach already-running sessions until they cycle. This command discovers every running `muxcode watch` daemon and monitor process (across all sessions on the machine via `ps`, or via held owner locks when `ps` cannot run — below) and re-launches each from the binary currently on `PATH`.
- Per session, the **monitor is killed first** (so it cannot resurrect the old daemon mid-cycle), then the daemon, then both are relaunched. Kills use `SIGTERM` with a 2s grace period, escalating to `SIGKILL`.
- **Orphan cleanup**: daemons whose tmux session no longer exists are killed without relaunch (logged as `daemon-orphan-killed`). Successful upgrades log `daemon-upgraded`.
- **A renamed session is not an orphan** ([MUX-231](requirements/completed/MUX-231-rename-session-strands-a-live-session.md)). The orphan test is "positively gone" (`bus.CheckSession`): a session whose recorded tmux session id is still listed under another name has its daemon cycled like any other, never killed without relaunch. Before this, `tmux rename-session` followed by `./build.sh` killed the session's daemon for good. See [what a rename does](architecture.md#what-tmux-rename-session-does).
- **A killed daemon stops its harness first** (MUX-184). The daemon traps `SIGTERM` and `SIGINT`: it stops the headless prompt harness it started — by its own process handle, and any harness its owner locks prove — with TERM, 1.5 s, then KILL, logs `daemon-stopped`, releases its locks and exits. The relaunched daemon starts a fresh harness. Before this, the `SIGTERM` this command sends orphaned the harness to pid 1 on every upgrade. Background `muxcode proc` children are not the daemon's — the CLI starts them — and are left running. A `SIGKILL` gives the daemon no chance; its harness is then found by the orphan reaper through its owner lock.
- **A daemon whose session is gone ends itself** (MUX-184). Every 10 s, once it has recorded its tmux server's socket, the daemon asks that server whether its session still exists (`checkSessionGone`, `bus.SessionPositivelyGone`). On a positive "no" it stops its harness, reaps the session's other processes through the orphan reaper, logs `daemon-session-gone` and exits — so an orphaned daemon no longer waits for the next `./build.sh` to be killed here as `daemon-orphan-killed`. An unanswered probe, a missing socket record or another server's record all read as "not gone". `MUXCODE_ORPHAN_REAP=0` turns the check off. It leaves the bus directory in place; removing it is the close hook's or `muxcode cleanup`'s.
- **Runs automatically on two roads**: `build.sh` after `make install`, and `muxcode <dir>` when it attaches to an **already-running** session, scoped to that session alone (`MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1` opts out). A fresh `LaunchSession` always starts its daemon from the binary on PATH, so attaching is the only road on which one drifts behind an install — and a session is launched once but attached many times. The attach check is also the road that survives MUX-161: `build.sh`'s call runs in the build agent's sandbox where `ps` is denied, while attaching runs in the user's own terminal.
- `--dry-run` (`-n`) — list the daemons that would be restarted (and orphans that would be killed) without touching any process.
- **Version-aware**: each daemon records its build identity in `daemon.version` at startup, and one already on this binary's build (version, commit **and** build date, so a dirty-tree rebuild still cycles) is **skipped**. `--dry-run` names both sides per session (`daemon vA → installed vB`), so a stale session is visible at a glance.
- `--force` — cycle every discovered daemon even when its recorded build already matches the installed one.
- `--session <name>` — **scope the rollout to one session's daemon.** Without it the command cycles every stale daemon on the machine, which is rarely what you want from inside a test or a script touching one session. Backed by `FilterDaemonProcs` (`bus/upgrade.go:125`), which returns every process when the session is empty and otherwise keeps only matching ones. A name that matches nothing prints `upgrade-daemons: no running daemon found for session <name>`.
- Exits non-zero if any session's relaunch fails. Prints `no running daemons found` when none are discovered.
- **Discovery without `ps`** ([MUX-161](requirements/completed/MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md)): `ps` is authoritative whenever it runs. When it cannot — a Codex build under `MUXCODE_CODEX_SANDBOX=workspace-write` refuses the exec — discovery falls back to the bus directories and logs `daemon-discovery-ps-failed` (info), never an error:

  | File (under `<bus dir>/lock/`) | Lock | Purpose |
  |-------------------------------|------|---------|
  | `daemon.lock`, `monitor.lock` | `flock` | Single-instance guard, taken by every version, so an old and a new daemon exclude each other |
  | `daemon.owner`, `monitor.owner` | POSIX record lock | Identity: discovery asks the kernel who holds it (`F_GETLK`, `bus.LockHolderPid`). The file's contents are never read, a crash releases the lock, and a reused pid is never named |

  Both are taken together by `bus.AcquireInstanceLock`; either failing unwinds both. Limits of the fallback: an orphan whose bus directory is gone is missed, and a daemon started by a binary older than this change holds no owner lock, so it is found only by `ps`.
- **Without `ps`, nothing is killed — the processes re-exec in place.** A rollout that cannot run `ps` is, in practice, running inside a Codex sandbox, and a daemon relaunched from inside one dies with it: the 2026-11-14 live run killed the daemon and monitor and left the session with neither. So on this road no process is killed, no orphan is killed, and tmux is not consulted. The rollout writes restart requests instead (`bus/restart_request.go`):

  | Request | Consumed by | Effect |
  |---------|-------------|--------|
  | `lock/daemon.restart` | the daemon, each poll | Re-execs its own executable in place, keeping its pid; logs `daemon-reexec` (`daemon-reexec-failed` on error) |
  | `lock/monitor.restart` | the monitor, each second | The same; `monitor-reexec` / `monitor-reexec-failed` |

  **A request names no binary.** It carries only a note for a human reader; the consumer re-execs **its own executable** — the path it was started from (`os.Executable`, `bus.TakeRestartTarget`), which `make install` overwrites. The bus directory is writable from a sandbox and the daemon runs outside one, so a request that chose the code would let a sandboxed writer run anything unsandboxed. A daemon started from a path the install did not reach re-execs its old build, fails the build-stamp proof below, and the rollout reports `daemon-upgrade-failed`. A re-exec keeps the process where it already is — outside any sandbox — so it survives the build that asked for it. With `ps`, kill-and-relaunch is unchanged, and the relaunched children's output is kept in `<bus dir>/upgrade-relaunch.log`.
- **Success is proven, on both roads, within 20 s** (`rolloutVerifyTimeout`): the owner lock's holder is the expected pid, and a build stamp naming the installed build has been written since the rollout began — `daemon.version`, and a new `monitor.version` for the monitor. Without that proof the rollout fails as below, an unhonoured restart request is withdrawn, and the old processes keep running.
- **A rollout that cannot reach the live session says so.** If the daemon of the rollout's own session (`--session`, else `BUS_SESSION`) is alive, still on an older build and was not found — or its relaunch failed — the command writes a `daemon-upgrade-failed` lifecycle row (warn) naming the reason, prints it, and exits 1, which is how `build.sh`'s "daemon upgrade failed" warning reaches the build output.
- `muxcode session status` ends with the daemon's build, every time: `Daemon: <version> (current)`, `Daemon: STALE — daemon X → installed Y; run muxcode upgrade-daemons --session <name>`, or `Daemon: not running` (`bus.DaemonBuildStatus`). `muxcode diagnose` already reports the same mismatch as a warning in every report.

Integration test: `scripts/test-version.sh` — covers the stamped identity, `version --json`/`--at-least` exit codes, and the version-aware rollout. It relies on `--session` to confine its daemon cycling to its own scratch session.

`build.sh` calls `muxcode upgrade-daemons` after `make install`, so every install automatically rolls the new binary out to all live sessions.

### `muxcode upgrade`

Self-upgrade from the latest GitHub release, no checkout needed ([MUX-202](requirements/completed/MUX-202-self-upgrade-from-the-quick-menu.md)): check, download the release source, rebuild and install locally, verify, restart the daemons, reload the tmux config. This is the non-interactive form of the **Check for Updates** modal below.

```bash
muxcode upgrade [--check] [--force] [--json] [--events <file>] [--expect-tag <tag> [--expect-session <name>]...]
```

- **Steps, in order**: `Check`, `Download`, `Build`, `Install`, `Verify`, `Restart daemons`, `Reload tmux config`. The run stops at the first failed step; an unforced run that finds nothing newer stops after `Check` and touches no file.
- **Text output**: one line per step as it finishes — `<Step>: <note>` or `<Step>: FAILED — <cause>`; `Restart daemons` prints each session indented beneath it. On success a closing line: `upgraded vA → vB; agents keep running until restarted — Restart Agents (prefix + b, A)`. An up-to-date run prints only the `Check` line. Exit `0` on success (up-to-date included), `1` on a failed step.
- `--check` — `Check` only. Exit `0` = nothing to upgrade (current, or a dev build **ahead** of the release), `10` = a newer release is available **and** buildable, `1` = error. A newer release with a build tool missing (`go`, `make`, `tar`) exits `1`, not `10` — `10` is a promise that the upgrade would run. An uncomparable build (`devel`, a bare commit) is verdict `unknown` and exits `1`.
- `--check --json` — `{installed:{version,commit,date,go,os,arch}, latest:{tag,tarball_url,published_at}, verdict: current|ahead|newer|unknown, reason?, missing_tools?}`; a failed lookup prints `{installed, error}` so a script cannot misread empty release fields.
- `--json` (full run) — `{installed, latest, verdict, upgraded, steps:[{name,success,note,error,sub,duration_ns}], error}`. `upgraded` is `false` both for a failed run and for one that stopped at `Check`.
- `--force` — rebuild and reinstall the latest release even when current, ahead or unknown. A dev build past the latest tag is never downgraded without it.
- **Dev-build warning.** When the installed binary is an *unreleased* build — a `git describe` suffix (`v0.1.20-9-g7d339be`), a `-dirty` tree, or no rank at all — `Check` warns that upgrading replaces it with the release and drops whatever the release lacks (`UpgradeCheck.DevBuildWarning`): `Check: warning — installed <v> is an unreleased dev build — upgrading replaces it with release <tag> and drops any changes that release does not have` on `--check` (the exit code is unchanged), the same sentence in a full run's `Check` step note, and a `⚠` line on the modal's confirm screen. Version order alone cannot see this case — a branch build can be *behind* the latest tag in version yet *ahead* in features, and on 2026-10-07 one was replaced without a word. An exact release tag gets no warning.
- `--events <file>`, `--expect-tag <tag>`, `--expect-session <name>` — the modal's detached run (below). `--events` appends each step and the run's end to the file as JSON lines; `--expect-tag` binds the run to the release the user confirmed, and each `--expect-session` to a daemon they were shown. `--expect-session` needs `--expect-tag`.
- **Mechanics** (MUX-202): `Check` reads `releases/latest` and gives a verdict — current/ahead/newer/unknown — via `CompareSemver`; `Download` fetches the source tarball to `$XDG_CACHE_HOME`/`~/.cache/muxcode/upgrade/<tag>/`, where `download.json`, written last, marks a cache hit; `Build` + `Install` are `make build` then `make install` with one `VERSION`/`DATE` and explicit absolute `BINDIR`/`CONFIGDIR`; `Verify` requires `<BINDIR>/muxcode version --json` to report the tag **and** be the `muxcode` on PATH; `Restart daemons` runs the **new** binary's `upgrade-daemons` with BINDIR first on its PATH — never in-process. One per-user lock (`~/.config/muxcode/upgrade.lock`) serializes runs; each step writes an `upgrade-*` lifecycle row. The **Check for Updates** modal (`prefix + b`, `U`; `muxcode upgrade-ui`) runs it as a detached `upgrade --events` child bound to what was confirmed (`--expect-tag`, `--expect-session`), so `q` closes the modal and the upgrade carries on.
- Where it writes: the release source and build log under `~/.cache/muxcode/upgrade/<tag>/`, the binary and configs where `make install` puts them (`BINDIR`/`CONFIGDIR`). Every step writes a lifecycle row — see [Configuration → Self-upgrade](configuration.md#self-upgrade) for the cache layout, limits and overrides, and [Architecture → Self-upgrade flow](architecture.md#self-upgrade-flow) for why `Build` and `Install` are separate and why the daemon restart runs the *new* binary.

### `muxcode upgrade-ui`

Check for Updates TUI — the interactive face of `muxcode upgrade`, used by the `upgrade` modal.

```bash
muxcode upgrade-ui
```

Launched via `muxcode modal open upgrade` — the **`Check for Updates`** entry (key `U`) in the `prefix + b` quick menu, in the config group directly below `Reload Config`; the modal is registered in `bus/modal.go` as `upgrade` (its title ` Check for Updates `) with the `provider`/`restart` sizes.

**Screens:**

| Screen | Shows |
|--------|-------|
| Confirm | The check result and the consequence: `installed vA → latest vB; rebuilds and installs to <BINDIR> and <CONFIGDIR>, then restarts N daemons: <sessions>`. Up-to-date and ahead are explicit states, not an empty body — they offer only `f`. An unreleased installed build adds a `⚠` dev-build warning line (shortened on a short pane, never dropped) before the consequence |
| Progress | One row per step — `○` pending, `⟳` running, `✓` done, `✗` failed with the cause wrapped to the pane — session sub-rows under `Restart daemons`, and a bar |
| Done | The version delta and the follow-up the upgrade does not do (`Restart Agents`), or where it stopped and why |

**Keys** (every one is in the footer): `⏎` Upgrade — only when a newer release is available; `f` Force rebuild; `q` / `Esc` Quit. After a failed check, `⏎` re-checks.

**Confirm then re-check.** On `⏎` or `f` the modal re-reads the latest release **and** the daemon list; if either changed since the confirm was shown it starts nothing and says what changed. The upgrade then runs as a detached `muxcode upgrade --events <file> --expect-tag <confirmed> --expect-session …` child, so `q` closes the modal at any point and the upgrade carries on (the reload modal's shape). The bound run refuses at `Check` any release other than the confirmed one — nothing mutated — and restarts only the confirmed sessions' daemons (`upgrade-daemons --session` each); a daemon started after the confirm is left on the old build and named in the step note. A child that dies without writing its end is shown as failed.

**Fits the pane.** Every screen honours width and height: a short pane drops the session sub-rows, then folds the step list to one status line — a failed run keeps the failed step's cause and log path — and the footer is always kept. Rendering is pure (snapshot in, string out) and readable without colour; the glyph carries the state.

Core code: `tui/upgrade_ui.go`, `bus/selfupgrade_run.go` (the events file and detached start), `cmd/upgrade_self.go`.

### `muxcode dashboard`

Launch the Dracula-themed terminal dashboard TUI.

```bash
muxcode dashboard [--refresh N]
```

- Displays agent window statuses (active/ready/idle/error)
- Shows per-agent cost and token usage
- Shows inbox counts and lock status
- Shows recent log entries and inter-agent messages
- Monitors Claude Code teams and tasks (these are Claude Code's built-in Task tool sub-agents, not muxcode's own bus coordination)
- `--refresh N` — refresh interval in seconds (default: 5)
- Dynamically reads windows from the tmux session

Runs in the `status` window (F9). Hotkeys: `r` opens the Remote session browser TUI, `q` closes the dashboard.

### `muxcode cleanup`

Reap the processes of dead sessions, then remove their bus directories and trigger files.

```bash
muxcode cleanup [session] [--dry-run] [--all] [--claude [--age <days>]]
muxcode cleanup --session <name> [--dry-run]
```

| Form | What it cleans |
|------|----------------|
| `muxcode cleanup [session]` | Every session tmux no longer lists — **except** the one named (default: the caller's own), which is treated as the current session and skipped. `--all` includes it |
| `muxcode cleanup --session <name>` | That session alone, its own name included, once tmux no longer lists it. This is what the tmux close hook runs (`bus.CleanupSession`). The hook is a **global** one, `session-closed[184]`, installed on the tmux server at every launch (`bus.InstallSessionClosedHook`): `muxcode cleanup --session #{q:hook_session_name}`. It fires for every session that closes on that server, muxcode's or not; one with no bus directory cleans nothing. Before [MUX-184](requirements/completed/MUX-184-orphaned-session-processes-never-reaped.md) the hook was set on the session itself, and **never fired**: tmux runs no session-scoped `session-closed` hook for the session it is destroying (measured on tmux 3.8). Had it fired, it ran the first form with the closing session's name, which skips that session. So until MUX-184 nothing was ever cleaned at close |
| `--claude [--age <days>]` | Also removes Claude Code's own `/tmp` directories older than `<days>` (default 7) — files only, unrelated to the reaper |

**Processes before files.** Removing a bus directory while its daemon lives is undone — the daemon recreates it. So before any removal the sessions being cleaned are passed to the orphan reaper (`ReapOrphans`, scoped to those sessions — no `escabs` servers and no session-less orphans from this road), which kills only what it can prove a dead session owns: a held owner lock, or an argv naming the session, for a session whose recorded tmux server reports it absent. Monitor first, then daemon, then the rest.

| Outcome for a dead session | Reported as | Lifecycle row (source `cleanup`) |
|----------------------------|-------------|----------------------------------|
| Every process proved and gone | The bus directory, the session's trigger and preview files and its spawn worktrees are removed | `session-cleanup` (info) |
| Anything the reaper left unresolved for it — a process still alive behind a lock or an argv, a process it could not prove (a `proc.jsonl` entry with no lock), or a kill that failed (a process group that outlived KILL) | `Left N bus directory(s) in place — processes still running that could not be proved and reaped:` with each one named. **The whole session is held**, not only its bus directory: its spawn worktrees and its trigger and preview files stay too | `session-cleanup-held` (warn) |

**Closing a session now deletes its bus directory.** Because the close hook works, `tmux kill-session` on a muxcode session reaps its daemon and harness and then removes everything under its bus directory — inboxes, history, the task store, runtime provider overrides (`config/*.env`), the active-spec pointer and the graph run store (`graphs/`), parked runs included. Before MUX-184 all of that survived a `kill-session` and a relaunch of the same name picked it up ([Session re-init](architecture.md#session-re-init)). It still survives a tmux **server** crash or `kill-server`, where no hook runs, and it is kept when a process of the session could not be proved and reaped. Memory files are elsewhere and are not touched.

`--dry-run` prints the plan — `Would reap …`, then what would be removed — and sends no signal and writes no row. The daemon's disk-pressure cleanup takes the same road. The reaper's own rows (`orphan-reaped`, `orphan-unproven`, `orphan-kill-failed`) are in the [event catalog](#muxcode-lifecycle); the proof rule is in [Architecture](architecture.md#what-a-closed-session-leaves-behind-and-the-orphan-reaper).

### `muxcode notify`

Send a tmux notification to an agent's pane.

```bash
muxcode notify <role>
```

Sends a passive `tmux display-message` to the target agent's window (status bar flash). The notification includes a preview: `[role] [from -> action] payload -> Run: muxcode inbox`. Harness panes are skipped (they poll inbox directly).

**Note:** `muxcode send` calls `notify` automatically. Use `--no-notify` to suppress.

### `muxcode deliver`

Force-deliver an agent's pending inbox messages into its pane, bypassing the daemon's idle detection.

```bash
muxcode deliver <role>                      # requires the pane to show an idle prompt (wide 200-line capture)
muxcode deliver <role> --force              # skip the idle check and inject regardless of pane state
muxcode deliver <role> --session <name>     # target a different session (e.g. a subsession) from anywhere
```

Use this when an agent has pending inbox messages it never processed — the recovery for `active-with-stale-messages`, `wake-blocked-by-task`, `stale-notified-ids`, `missed-send-keys`, and `pending-input-blocking` findings from `muxcode diagnose`. With `--force` it is also the recovery for `consumed-unanswered` (MUX-232) — a request the agent read and never answered, which no inbox check sees because the row is gone; `diagnose` reports it as a warning with the number of re-drives the lifecycle log shows, and as critical only once the stall watchdog has logged its own give-up (`task-stall-giveup`) for that task since the daemon last started — a daemon restart resets the watchdog's retries, so an earlier give-up reads as a warning.

Behavior:

- Resolves hosted roles to their host pane (`docs` → plan, `pr-read` → commit).
- Delivers via the robust wake-up path (text → delay → Enter → verify for hook providers, `SendWakeUp()` for non-hook providers) — avoids the dropped-Enter failure of a single `tmux send-keys "text" Enter` write.
- With `--force`, if all messages are already marked notified but still unconsumed (a prior send-keys was dropped), the notified markers are cleared so they re-deliver.
- Clears stale parked input in an unfocused pane before injecting.
- On send failure, notified markers are rolled back so a later attempt can retry.
- Without `--force`, a wake to a listenerless role (OpenCode, scrape-road Codex) passes the **wake gate** (`unforcedWakeGate`, `bus/wake_gate.go`, MUX-192). An in-flight task withholds the wake only while all three hold; then `deliver` prints `skipping <role> injection — in-flight task …`, reports no wake, and writes a `wake-skipped` row:

  | Condition | Why |
  |-----------|-----|
  | The task is younger than 5 s (`wakeSendGraceSecs`) | The window after an injection in which the agent has its work but its pane may not show it yet |
  | The task is unanswered | An answered task says nothing about what the agent is doing |
  | Its request is **no longer pending** in the role's inbox | A pending request is what the wake delivers, not evidence the agent is working on it |

  Past the grace, or for a request still pending, the wake goes through; from then on only a mid-turn pane withholds it. `--force` bypasses the task check, never the mid-turn one. Before `531e003` (2026-09-26) any in-flight task withheld an unforced wake, which once kept a Codex agent idle for minutes behind a stale task. `scripts/test-force-respond.sh` pins both sides (MUX-209).
- With `--force` and nothing left in the inbox, the role's in-flight tasks are **re-driven**: requests the agent already consumed and never answered. A re-drive is not a wake — the row is gone, so `muxcode inbox` would show nothing — and it carries each request whole (MUX-232), on one line:

  ```
  Re-drive (consumed but never completed) — this request was already read from your inbox, so `muxcode inbox` will not show it; do it and reply with its command: | [<id>] from <sender> [request:<action>]: <full payload> — To reply: muxcode send <target> <action> "<your summary>" --type response --reply-to <id>
  ```

  | Part | Rule |
  |------|------|
  | Payload | Whole, newlines flattened to ` ⏎ ` so nothing submits the prompt early |
  | Reply target | The request's reply target, read from its log line: a `daemon` dispatch answers edit, a request naming a `reply_role` answers that role. Never the raw sender |
  | Bound | At most 10 requests and 4000 bytes, cut between whole requests; the first is always shown, and `[N more re-driven request(s) not shown]` counts the rest. Only the requests shown are counted as delivered (`force-redrive … <shown> of <n> in-flight task(s)`) |

  The stall watchdog and the graph executor's own re-drive type the same text. The watchdog re-drives one stalled task at a time with that task placed first (`ForceDeliverFor`), so the task whose retry is being spent is always the one shown, never one cut off by the bound. Before MUX-232 it was the wake notification — the payload cut at 80 characters, no id, no reply command — which an agent could act on and not answer.

**A renamed session** ([MUX-231](requirements/completed/MUX-231-rename-session-strands-a-live-session.md)): after `tmux rename-session`, `deliver` cannot reach the panes by the name it has, and says so rather than "not found":

```
session "<old>" is renamed to "<new>": its panes cannot be reached by name until it is renamed back (tmux rename-session -t =<new> <old>)
```

The session stays supervised meanwhile — its monitor and inbox listeners keep running — and renaming it back re-delivers what queued, with no restart. A `muxcode send` into a renamed session still succeeds and prints the same remedy on stderr. One helper answers "is this session there?" for every caller, `bus.CheckSession`; see [what a rename does](architecture.md#what-tmux-rename-session-does).

**Prefer `muxcode deliver` over manual `tmux send-keys` wake-ups** — manual text+Enter in one pty write is the known dropped-Enter pitfall.

**Keep agents deliverable.** The daemon delivers only to idle agents, so never run a blocking command (`gh pr checks --watch`, `tail -f`, interactive watchers) in an agent's own pane — route it to **watch** or a background `muxcode proc`. Recovery, by state:

| State | Recovery |
|-------|----------|
| Busy | Returns to idle on its own |
| At the prompt but stuck (dropped Enter, stale markers, parked input) | `muxcode deliver <role> [--force]` — never a hand-rolled `send-keys "You have new messages" Enter` |
| Genuinely frozen TUI | A Claude agent: [`muxcode kill <role>`](#muxcode-kill), which the daemon's frozen-agent watchdog also runs on its own after 5 minutes (MUX-241). Any other provider: kill the OS process (`-TERM`, then `-KILL`) and let the daemon restart it |
| A Claude agent dead at its shell | `muxcode resume <role>` relaunches it into its conversation with the full launch flags (`--force` exits a live one first); not `muxcode session resume`, which prints memory summaries |

### `muxcode diagnose`

```bash
muxcode diagnose <role> [--json] [--all]
```

Root-causes an unresponsive agent; the failure modes and the evidence it reads are in
[Architecture → Agent diagnostics](architecture.md#agent-diagnostics). This section records the
in-flight task output, added with MUX-253.

- **`--json`**: each `in_flight_tasks` entry carries `live_work` (omitted when empty) — the role's
  live background work: a `muxcode proc`, a spawn worker, or `shell pid <n>: <command>` for a Claude
  background shell (`InFlightTaskEvidence.LiveWork`, filled by `CollectInFlightTasks`).
- **Text report**: an `In-flight tasks: N` section, shown only when there are tasks. One line per
  task, `[from→action] id (Ns old)`, followed by `waiting on live background work: <work>` when the
  role has some.

A task whose role is waiting on live work is the one the idle-task rescue declines — see
[Daemon watchdogs](architecture.md#daemon-watchdogs).

**A rescued request nobody answered** (MUX-255).

- **Finding**: failure mode `rescued-unanswered` (`checkRescuedUnanswered`). It reports requests
  the idle rescue re-queued or gave up on within the last hour (`diagnoseRescueWindowSecs`, 3600)
  that were never answered, while the role's inbox reads 0.

  | Part | Value |
  |------|-------|
  | Severity | Critical once an `idle-task-rescue` row names the request — the requester holds a `no-answer`; a warning for an `idle-task-retry` alone |
  | Evidence | One line per request: id, route, age, task status, which rescue row named it, and whether it carries a receipt; then that the inbox reads 0 |
  | Remediation | Re-send each lost request (its text is the task's payload, `muxcode tasks`); check the role runs a listener that only waits — `muxcode version`, then `muxcode upgrade-daemons` and `muxcode reload <role>` if it is older; look at the pane for a `muxcode inbox` after the listener completed |
  | Not raised | With messages in the inbox; for a request answered since, under its own id or another (`TaskAnsweredElsewhere`); for a task `consumed-unanswered` already reports |

- **`--json`**: `rescued_tasks`, omitted when empty — one entry per request,
  `{id, from, action, status, age_secs, rescued, received}`. `rescued` is true once a rescue row
  names it; `received` is a delivery receipt on the request (`RescuedTaskEvidence`).
- **The rows it reads.** The daemon's `idle-task-retry` and `idle-task-rescue` rows end with the
  task id — `… (idle 33s, task <id>)` and `… (idle 33s, retry exhausted, task <id>)`
  (`bus.IdleRescueRowDetail`). A row written before that carries no id and is skipped.

**The tmux server** (MUX-254). Every report carries the tmux server's load and the session's open
exhaustion episodes, whichever role is diagnosed — the server is shared.

- **`--json`**: the `tmux_server` field.

  | Key | Value |
  |-----|-------|
  | `load` | `{pid, open_files, limit}` — the server's pid, its open descriptors and its soft open-file limit. Omitted when the load could not be read |
  | `unreadable` | Why the load could not be read. Omitted when it could |
  | `warn_pct` | The warning share, `MUXCODE_TMUX_FILES_WARN_PCT` (85) |
  | `episodes` | Open episodes, one per ceiling: `{ceiling, level, since, last, detail}`, with `level` `warning` or `exhausted` and the times in Unix seconds. Omitted when there are none |

- **Finding**: failure mode `tmux-exhaustion`, raised when an episode is open or the load is at
  or past the warning share. It is a warning near the limit and critical once any ceiling is
  exhausted; the exhausted ceiling leads the summary, the evidence lists each episode and the
  load, and the remediation lists each involved ceiling's remedies. No finding below the
  threshold with no episode open.

See [Architecture → tmux exhaustion](architecture.md#tmux-exhaustion) and
[Configuration → tmux server open-file limit](configuration.md#tmux-server-open-file-limit).

**A frozen pane** (MUX-241).

- **The shell indicator is reconciled.** A Claude pane's "N shells still running" line is
  checked against the agent's process tree, and the result is added to the evidence
  (`shell_reconcile` in `--json`, omitted when the pane shows no such line). It reads as stale
  when no live shell sits under the `claude` process — the dead end in MUX-241's incident,
  where the indicator pointed at a child that no longer existed.
- **The remedy names the kill road.** For `active-with-stale-messages` on a Claude agent the
  last remedy is `muxcode kill <role>` for a pane that ignores keystrokes, where it used to be
  a send-keys restart. The finding itself is unchanged: it appears once the oldest message is
  60 s old.

### `muxcode kill`

```bash
muxcode kill <role> [--force]
```

Kills a Claude agent's process and relaunches it into the same pane (MUX-241). It is the one
road that reaches a TUI ignoring every keystroke; `deliver`, `reload` and `resume` all type
into the pane.

| Step | What happens |
|------|--------------|
| Find the process | A descendant of the role's pane whose command is the provider's CLI. The pane's own process is never the target — killing it would close the pane |
| Kill | The process table is read again before SIGTERM: a pid that exited or was replaced since it was found gets no signal and nothing is relaunched (`agent-kill-failed`). Then SIGTERM; after 5 s, SIGKILL, and only if the same process still descends from the pane |
| Relaunch, resume-first | From the pane's exit banner; else from the killed process's own launch record (`agent-resume`, `source=launch-record`); else fresh, the row saying why |

An unreadable process table is never taken as proof the process exited. Before SIGTERM nothing
is sent; after it the kill stops short of SIGKILL with an error, and no relaunch follows.

**The launch record.** The process's argv is not read for a resume id: `ps` splits argv on
whitespace, so system-prompt text quoting `claude --resume <uuid>` cannot be told from a real
`--resume`. Instead the launcher (`muxcode agent launch`) writes
`<bus dir>/launch/<role>.json` — `{pid, resume_id}` — just before it execs the CLI, and the
exec keeps the pid. A spawn worker writes none.

| The record | The relaunch |
|------------|--------------|
| Names the very process that was killed | Resumes the record's session |
| Missing, unreadable, or left by an earlier pid | Proves nothing — fresh |

If the record cannot be written at launch, `launch-record-unwritten` is logged and the launch
goes on.

`MUXCODE_AUTO_RESUME_DISABLE=1` does not affect this command — a manual kill still resumes, like
the manual `muxcode resume`. It makes the daemon's frozen-agent recovery relaunch fresh.

**Refused, before any signal is sent:**

| Case | Why |
|------|-----|
| An unknown or hosted role, or a role with no window | Nothing to kill |
| A reload or restart of the role in progress | The role's reload marker is held for the whole kill and relaunch |
| A live turn — a working spinner still moving after 2 s | It would lose work. `--force` kills it anyway. A frozen TUI's last frame is often a spinner too, but it stands still, so it is not refused |
| A process it cannot prove is the role's agent | It never signals a pid on a guess |

Lifecycle rows, source `manual` with `(by <actor>)`: `agent-kill` (pid and command), then
`agent-killed` naming the signal that ended it, or `agent-kill-failed`; then the relaunch's own
rows. The daemon's watchdog writes the same rows with source `daemon` and its evidence.

### `muxcode halt`

```bash
muxcode halt <role>
```

Stops a role's work and leaves the agent alive and idle (MUX-243). Before it, "halt" was an
ordinary bus request the agent could ignore, and a reload handed the work back.

In order:

| Step | What happens |
|------|--------------|
| 1. Mark | Writes the halted marker `<bus dir>/halted/<role>.json` — `{at, nonce, by, tasks, inbox}` — first, so a relaunch racing the halt already starts fresh. The nonce tells one halt's marker from the next |
| 2. Tasks | Withdraws every task the role owes, in flight or timed out on its own clock, with `withdrawn: "halt by <actor>"`. No `cleared_by` is set, so no relaunch re-sends one |
| 3. Inbox | Removes every row in the role's inbox unread; each delivery is marked expired |
| 4. Turn | Interrupts the running turn — Escape, then the `C-e` absorber (`TmuxDismissOverlay`) — and waits up to 10 s for the provider to read idle |
| 5. Record | One `agent-halted` lifecycle row: `<role>: by <actor>; tasks withdrawn […]; inbox removed […]; turn interrupted=yes\|no, idle=yes\|no` |

**Exit status — stopped is not the same as confirmed.** The tasks and the inbox are stopped
first, whatever happens to the turn. The command then exits 1 ("the running turn was not
confirmed stopped", `ErrHaltTurnUnconfirmed`) when it cannot confirm the turn ended, with the
`agent-halted` row carrying `idle=no; incomplete: …`:

| Case | Exit |
|------|------|
| The agent read idle within 10 s of the interrupt | 0 |
| The agent still read as working after 10 s — it ignored the interrupt | 1; the work is stopped |
| A provider that gives no idle evidence (Codex, OpenCode) | **Always 1**; the work is stopped, and whether the turn ended cannot be read |
| The interrupt could not be sent | 1; the work is stopped |

Which provider a role has is resolved as `muxcode agent launch` resolves it: the command loads the
shell config first, and an exported variable such as `MUXCODE_BUILD_CLI` still wins over the file.
Without the load, a role set to Claude only in the config file could be taken for Codex, and its halt
reported unconfirmed.

**One lock for a halt and for work delivery.** A halt and the delivery of new work to the role
take the same per-role lock, `<bus dir>/halted/<role>.lock`, so a request cannot land between a
halt's steps. A work delivery that cannot take it is **refused** — the send fails, nothing
reaches the inbox, and `halt-lock-failed` is logged. An unreadable halted
marker counts as halted — it can only mean a halt.

- **The interrupt is sent under the lock.** No request delivered after the cutoff can start a
  turn the interrupt would then hit. The idle wait runs outside the lock.
- **Each removed request is marked withdrawn by id**, at `<bus dir>/halted/withdrawn/<id>`. A
  task its sender creates for it afterwards is born withdrawn (`CreateTask`), so a `--track`
  or `--wait` send that raced the halt does not leave a live task behind.
- **A delivery ledger finds work that has no task yet.** Every work request delivered to a role
  is appended, under the role's halt lock and **before** its inbox row is written, to
  `<bus dir>/halted/<role>.ledger` — one
  `<id> <unix>` line each; past 256 KB, entries older than an hour are trimmed. A halt marks
  withdrawn every ledger entry of the last hour that has no task and was not removed from the
  inbox, then empties the ledger. An unreadable ledger or a malformed line makes the halt
  incomplete (exit 1) and keeps the ledger. A ledger entry that cannot be written **refuses**
  the delivery (`halt-ledger-failed`): work a halt could not find is never delivered. If the
  inbox row then fails to append — a full inbox, say — the ledger is truncated back, so a
  retry is clean. A rolled-back first delivery removes the ledger altogether (absent stays
  absent), and an empty ledger reads as zero entries, not as a malformed one.
- **`CreateTask` takes the recipient's halt lock.** Its check and its write happen under it, so
  a task is published wholly before a halt's cutoff or wholly after — never across it.
- **A bad withdrawal mark fails closed.** A mark that cannot be read, or that carries no
  reason, makes `CreateTask` fail without writing a task.

**Who may halt:** the user and edit only (`BusActorVerified`). Any other actor is refused before
anything changes, with a `halt-refused` row naming who asked. An unknown role, a hosted role
(halt its host window) and a spawn worker are refused too.

**While the marker stands**, every relaunch road — `reload`, the health restart,
`muxcode resume`, `muxcode kill`, the frozen-agent watchdog — launches the agent fresh:
`muxcode agent launch` drops `--resume` and logs `resume-halted`. `muxcode resume` and the
frozen-agent watchdog are Claude-only roads; `muxcode resume` refuses any other provider before
touching the pane, so use `muxcode reload` there. The halt ends when the role
is next sent a request that is not its own startup or a system action (`halt-cleared`).

**A graph run.** A send node whose dispatch was halted neither fails nor is re-sent. The run
parks at a gate (pending marker reason `halted`, row `graph-halt-hold`) and edit gets one
`graph-approval` request naming the halt.

| Way out | Effect |
|---------|--------|
| `muxcode graph approve <run> <node>` | Retries the node on a fresh dispatch with its full timeout (`graph-halt-released`). The approval is single-use |
| `muxcode graph cancel <run>` | Ends the run |

`--auto-approve` does not release this gate: it waits for an approval on any run.

The gate is bound to the dispatch that was withdrawn. An approval left over from an earlier
halt of the same node is purged and the gate raised anew, so it cannot release a later halt.
Edit's approval request has a stable id and is re-sent only if it was not delivered.

The approved retry is recorded step by step in `<node>.retry`, in the run's approvals
directory: request sent, task created, node pointed at it. A failed step logs
`graph-halt-retry-failed` and resumes on the next tick with the same message; an existing task
is never overwritten.

**What each stop mechanism stops:**

| Mechanism | Scope | Tasks | Inbox | Running turn | Agent process | Relaunch |
|-----------|-------|-------|-------|--------------|---------------|----------|
| `muxcode halt <role>` | One role's work | Withdrawn | Emptied | Interrupted | Kept alive, idle | Fresh, nothing re-sent, until next work |
| `muxcode graph cancel <run>` | One graph run | The run's dispatches withdrawn | Untouched | Untouched | Untouched | n/a |
| `muxcode spawn stop` | One spawn worker | The worker's | n/a | Ended with the worker | Ended | None |
| `muxcode agent-health --stop <role>` | Keeps a dead agent down | Untouched | Untouched | n/a | Not restarted | Blocked until `--start` |

Core code: `bus/halt.go` (`HaltAgent`, `CheckHaltAuthority`, `HaltedResume`, `ClearHaltOnWork`),
`bus/graph_halt.go` (`haltParked`), `cmd/halt.go`. End-to-end test: `scripts/test-halt.sh`.

### `muxcode delivery-ack`

Roll the **receipt-based delivery cutover** ([delivery-acknowledgement](architecture.md#delivery-tracking)) — now the **default** — on or off at runtime, no daemon restart.

```bash
muxcode delivery-ack status                 # report current runtime + env state (default)
muxcode delivery-ack on                      # restore the default (clears the rollback marker)
muxcode delivery-ack off                     # roll back to the pane-scrape delivery path (writes the marker)
muxcode delivery-ack <sub> --session <name>  # target a different session
```

The cutover is on by default. `off` writes a **`delivery-ack.off` rollback marker** in the bus dir; `on` clears it. The daemon's `ackDeliveryActive()` re-reads the marker every poll loop, so the rollback (and its removal) takes effect **immediately** — unlike the startup-only `MUXCODE_DELIVERY_ACK` env var, which the daemon only reads at its own process start. This is the fast, restart-free operational rollback valve for a live session.

Resolution order for whether the cutover is active:

1. `MUXCODE_DELIVERY_ACK_DISABLE` env set → **OFF** (hard kill switch, forces the old path — overrides everything below; needs a daemon restart).
2. `MUXCODE_DELIVERY_ACK=off|0|false|no` env → OFF; `=on|1|true|yes` pins it ON (evaluated at daemon startup).
3. Runtime OFF marker (`muxcode delivery-ack off`) → OFF (no restart needed).
4. Otherwise → **ON** (default).

`status` prints the effective state (noting "default: ON"), the rollback-marker path (present/absent), and any relevant env. Physical removal of the bypassed pane-scrape machinery stays deferred behind the known receipt-gap-backstop limitation — see [`remove-gated-pane-scrape-delivery`](requirements/backlog/MUX-012-remove-gated-pane-scrape-delivery.md).

### `muxcode cron`

Manage scheduled tasks that fire bus messages on a cadence.

```bash
muxcode cron add <schedule> <target> <action> <message>
muxcode cron list [--all]
muxcode cron remove <id>
muxcode cron enable <id>
muxcode cron disable <id>
muxcode cron history [--id CRON_ID] [--limit N]
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `add` | Create a new scheduled task |
| `list` | Show enabled entries (use `--all` to include disabled) |
| `remove` | Delete an entry by ID |
| `enable` | Enable a disabled entry |
| `disable` | Disable an entry without removing it |
| `history` | Show execution history (optionally filtered by `--id` and `--limit`) |

**Schedule formats:**

| Format | Interval |
|--------|----------|
| `@every 30s` | 30 seconds |
| `@every 5m` | 5 minutes |
| `@every 1h` | 1 hour |
| `@every 2h30m` | 2 hours 30 minutes |
| `@half-hourly` | 30 minutes |
| `@hourly` | 1 hour |
| `@daily` | 24 hours |

Minimum interval is 30 seconds. Schedules are case-insensitive.

**Examples:**
```bash
# Schedule a git status check every 5 minutes
$ muxcode cron add "@every 5m" commit status "Run git status and report"
Added cron entry: 1771897000-cron-a1b2c3d4
  Schedule: @every 5m  Target: commit  Action: status
  Message: Run git status and report

# Schedule hourly test runs
$ muxcode cron add "@hourly" test test "Run tests and report results"

# List all enabled entries
$ muxcode cron list

# Disable an entry
$ muxcode cron disable 1771897000-cron-a1b2c3d4

# View execution history
$ muxcode cron history --limit 10
```

**Daemon integration:** The bus daemon (`muxcode watch`) checks for due cron entries on each poll cycle. It reloads the cron file from disk at most every 10 seconds to avoid excessive filesystem reads. When a cron entry fires, the daemon sends a bus message to the target agent, updates `last_run_ts`, appends to execution history, and notifies the target via tmux.

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `cron.jsonl` | `$MUXCODE_BUS_DIR/cron.jsonl` | Cron entry definitions |
| `cron-history.jsonl` | `$MUXCODE_BUS_DIR/cron-history.jsonl` | Execution history log |

### `muxcode status`

Show all agents' current state overview.

```bash
muxcode status [--json]
```

- Default: human-readable table with role, state, inbox count, and last activity
- `--json` — output as JSON array for programmatic use
- STATE: `busy` (lock file exists) or `idle`
- HEALTH (`health` in `--json`): `alive`, `dead`, `stopped`, `excluded` (health checks do not apply — a reload in progress, the webhook role) or `no-consumer` — nothing can read the role's inbox: no window, no inbox listener, no running headless agent (`RoleHasConsumer`, MUX-145). `excluded` wins over `no-consumer`, which wins over the rest. A hosted role is judged on its host's window, so `docs` is not `no-consumer` while plan has a window and `pr-read` is while commit has none. Sends to a `no-consumer` role are [refused](#muxcode-send); `idle` beside it means only that no lock file exists. The example below predates the PROVIDER and HEALTH columns
- LAST ACTIVITY: timestamp + direction arrow (← received, → sent) + peer:action from log.jsonl
- Roles with no activity show `—`

**Example:**
```
$ muxcode status
ROLE         STATE  INBOX  LAST ACTIVITY
edit         idle   0      14:32 ← build:response
build        busy   1      14:31 ← edit:compile
test         idle   0      14:30 ← build:test
review       idle   0      —
```

### `muxcode workflow`

Query or reset the workflow state machine.

```bash
muxcode workflow [--json]
muxcode workflow reset
```

- Default: human-readable state with name, duration, trigger, files, and accumulated outcomes
- `--json` — raw `WorkflowStateEntry` as JSON
- `reset` — manually transition to `idle` (clears all outcomes)

The workflow state machine tracks the editing lifecycle (edit→build→test→review) as a single persisted state. It is purely observational — it never blocks actions.

**Example:**
```
$ muxcode workflow
state: testing  since: 2m ago  trigger: chain:build:success  files: 3  outcomes: build:success

$ muxcode workflow --json
{"state":"testing","prev_state":"building","since":1711324800,"updated":1711324860,"trigger":"chain:build:success","files_changed":3,"last_files":["hook.go","config.go","cmd/hook.go"],"build_outcome":"success","test_outcome":"","review_outcome":"","deploy_outcome":""}

$ muxcode workflow reset
Workflow state reset to idle
```

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `workflow-state.json` | `$MUXCODE_BUS_DIR/workflow-state.json` | Current workflow state |
| `workflow.lock` | `$MUXCODE_BUS_DIR/lock/workflow.lock` | Flock for atomic transitions |

See [Architecture](architecture.md#workflow-state-machine) for state definitions, transition sources, and the regression rule.

### `muxcode history`

Show recent messages to/from an agent.

```bash
muxcode history <role> [--limit N] [--context] [--ids]
```

- `<role>` — show messages involving this role (from `log.jsonl`)
- `--limit N` — show last N messages (default: 20)
- `--context` — output as a markdown block for prompt injection
- `--ids` — add each message's id to the default listing, as `id=<id>` after the `[type:action]`
  tag (MUX-222). Without it the listing is unchanged. It has no effect with `--context`

**Default output:**
```
$ muxcode history build
--- Message history for build (last 20) ---
14:30  edit → build  [request:build] Run ./build.sh and report results
14:31  build → test  [request:test] Build succeeded — run tests
14:31  build → edit  [response:build] Build succeeded: Go binary built
```

**With ids (`--ids`):**
```
$ muxcode history run --ids
--- Message history for run (last 20) ---
14:30  edit → run  [request:run] id=1794955124-edit-d077566a Run bash scripts/test-foo.sh
14:31  run → edit  [response:run] id=1794955190-run-4bfe9c21 scripts/test-foo.sh EXIT=0
```

The id is what a delivered reply command names in `--reply-to`, so an agent holding several
requests can find each one's logged payload by id rather than by sender or position. The run
agent's definition reads its commands this way (`agents/command-runner.md`): a request's reply
target can differ from its sender, and one sender can have two requests in a batch.

**Context output (`--context`):**
```
$ muxcode history build --context
## Recent activity for build

- 14:30 [request from edit] Run ./build.sh and report results
- 14:31 [response to edit] Build succeeded: Go binary built
- 14:31 [request to test] Build succeeded — run tests
```

### `muxcode guard`

Check for agent loop patterns — command retries and message ping-pong.

```bash
muxcode guard [role] [--json] [--threshold N] [--window N]
```

- No role: check all known roles
- `role`: check only that role
- `--json` — output as JSON array
- `--threshold N` — override repeat threshold (default 3 for commands, 4 for messages)
- `--window N` — override time window in seconds (default 300)
- Exit code 0: no loops detected
- Exit code 1: loops detected (useful for scripting)

**Detection targets:**

| Type | Source | Default threshold | Description |
|------|--------|-------------------|-------------|
| Command loop | `{role}-history.jsonl` | 3 | Same command fails N+ times consecutively within the time window |
| Message loop | `log.jsonl` | 4 | Same `(from, to, action)` tuple or ping-pong pattern repeats N+ times |

Command normalization strips `cd ... &&` prefixes, env var assignments, `bash -c`, trailing `2>&1`, and collapses whitespace to prevent false negatives.

**Examples:**
```bash
# Check all agents
$ muxcode guard
⚠ LOOP DETECTED: build
  Type: command
  Command: go build ./... (failed 3x in 2m)
  Action: Check build window — agent may be stuck

# Check a specific agent as JSON
$ muxcode guard build --json
[
  {
    "role": "build",
    "type": "command",
    "count": 3,
    "command": "go build ./...",
    "window_s": 120,
    "message": "go build ./... failed 3x in 2m"
  }
]

# Custom thresholds
$ muxcode guard --threshold 5 --window 600
```

**Daemon integration:** The bus daemon checks for loops every 60 seconds. When a loop is detected, it sends a `loop-detected` event to the edit agent and notifies via tmux. Alerts are deduplicated within a 10-minute cooldown (exceeds the 5-minute detection window to prevent self-sustaining alerts). System actions (`loop-detected`, `compact-recommended`, `proc-complete`, `spawn-complete`) are excluded from message loop detection.

#### Watcher event: `compact-recommended`

The daemon monitors agent context size (memory + history + log files) and staleness (time since last compaction) every 120 seconds. When **both** conditions are met — total tracked size > 512 KB **and** time since last compact > 2 hours — the daemon sends a `compact-recommended` event to the role itself with an actionable message:

```
Context approaching limits for edit (total: 620 KB, memory: 180 KB, history: 340 KB, log: 100 KB).
Last compact: 2h 30m ago. Run: muxcode session compact "<summary>"
```

Alerts are deduplicated within a 10-minute cooldown per role. The agent receiving the alert should run `muxcode session compact "<summary>"` to save its context and reset the staleness timer.

### `muxcode proc`

Manage background processes — launch, track, and auto-notify on completion.

```bash
muxcode proc start "<command>" [--dir DIR]
muxcode proc list [--all]
muxcode proc status <id>
muxcode proc log <id> [--tail N]
muxcode proc stop <id>
muxcode proc clean
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `start` | Launch a background process and track it |
| `list` | Show running processes (use `--all` to include finished) |
| `status` | Detailed status for a single process |
| `log` | Read process output log (use `--tail N` for last N lines) |
| `stop` | Send SIGTERM to a running process |
| `clean` | Remove finished entries and their log files |

**Examples:**
```bash
# Start a long-running build in the background
$ muxcode proc start "./build.sh"
Started process: 1740000000-proc-a1b2c3d4
  PID: 12345  Owner: build
  Command: ./build.sh
  Log: /home/me/.local/state/muxcode/bus/muxcode-bus-mysession/proc/1740000000-proc-a1b2c3d4.log

# Check running processes
$ muxcode proc list
ID                                   PID      STATUS     OWNER      STARTED    COMMAND
----------------------------------------------------------------------------------------------------
1740000000-proc-a1b2c3d4             12345    running    build      14:00:00   ./build.sh

# View process log
$ muxcode proc log 1740000000-proc-a1b2c3d4 --tail 20

# Stop a process
$ muxcode proc stop 1740000000-proc-a1b2c3d4

# Clean up finished processes
$ muxcode proc clean
Cleaned 2 finished process(es).
```

**Daemon integration:** The bus daemon checks running processes on each poll cycle (2s). When a process completes, it sends a `proc-complete` event to the owner agent with the command, status, and exit code. The owner is notified via tmux.

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `proc.jsonl` | `$MUXCODE_BUS_DIR/proc.jsonl` | Process entry definitions |
| `{id}.log` | `$MUXCODE_BUS_DIR/proc/{id}.log` | Per-process stdout/stderr output |

### `muxcode spawn`

Manage spawned agent sessions — create temporary agents for one-off tasks, collect results, and tear down.

```bash
muxcode spawn start <role> "<task>"
muxcode spawn list [--all]
muxcode spawn status <id>
muxcode spawn result <id>
muxcode spawn stop <id>
muxcode spawn clean
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `start` | Hand the task to a worker by **the one road** (`bus.AcquireAgentWorker`, [MUX-195](requirements/completed/MUX-195-graph-runs-never-reuse-idle-workers.md)): the caller's own worker of that role and worktree kind — reseeded if idle, **queued** behind its current task if busy — else the session's idle worker **adopted**, else a fresh window within `MUXCODE_SPAWN_MAX_WORKERS`. The first output line says which (below). Never a second worker for an owner that already has one |
| `list` | Show running spawns (use `--all` to include completed/stopped). A graph run's worker held between its own run's iterations shows as **`parked`** (`SpawnDisplayStatus`: running, its run in flight, its current seed answered) — idle by design, not stuck; a worker whose task is done and whose run has ended, or an agent's once it answers, shows as **`idle`** — held as its base role's one idle worker for the next run or `spawn start`, reaped after `MUXCODE_SPAWN_IDLE_SECS`. Stop a graph worker's work by cancelling the run, not with `spawn stop`: a worker that ends before answering its seed is replaced with the same task once its window is confirmed gone, under the run's redrive cap (lifecycle `graph-spawn-replaced`; cap exhausted → the node fails "worker lost"). See [Architecture → Workers, stalls and the watchdog](architecture.md#graph-orchestration-control-plane) |
| `status` | Detailed status for a single spawn — `parked` and `idle` read as above; an idle worker prints `Idle: released by <run X node Y | agent Z> — held for the next run or spawn start, reaped after MUXCODE_SPAWN_IDLE_SECS` |
| `result` | Get the last message sent by the spawned agent |
| `stop` | Kill the tmux window and mark spawn as stopped |
| `clean` | Remove finished entries and their inbox files |

**How it works:**

1. `spawn start research "What does bus/guard.go do?"` looks for a worker before it builds one: the caller's own `research` worker (same worktree kind) is **reseeded** if idle or the task is **queued** on its inbox if busy; else the session's `idle` `research` worker is **adopted** — its context `/clear`ed when it last served a graph run or the active spec changed, a `spawn-adopted` lifecycle row naming old and new owner; else, within `MUXCODE_SPAWN_MAX_WORKERS`, a fresh worker is started. Past the cap `start` fails with the live worker list (exit 1, `spawn-cap-refused` row)
2. A fresh worker gets a unique spawn ID (e.g. `spawn-a1b2c3d4`) and a tmux window of that name, split horizontally (agent in pane 1)
3. Pre-seeds the spawn's inbox with the task message
4. Launches `muxcode agent launch research` with `AGENT_ROLE=spawn-a1b2c3d4` — the base role (`research`) determines agent definition, tools, and prompts; the `AGENT_ROLE` env var (`spawn-a1b2c3d4`) determines the bus communication channel
5. After 2s delay, notifies the spawn agent to read its inbox
6. When the worker **answers** its task, the daemon sends a `spawn-complete` event to the owner (once per task) and holds the worker as the role's `idle` worker; it is reaped — window closed — after `MUXCODE_SPAWN_IDLE_SECS` unless a run or another `spawn start` adopts it first

**Examples:**
```bash
# Spawn a research agent — the first line names which road the task took
$ muxcode spawn start research "What does bus/guard.go do?"
Started spawn: 1771900000-spawn-a1b2c3d4
  Role: research  Spawn Role: spawn-a1b2c3d4  Owner: edit
  Window: spawn-a1b2c3d4
  Task: What does bus/guard.go do?

# The other three first lines `spawn start` can print:
#   Reused your idle spawn: <id> (no new worker started)
#   Queued on your busy spawn: <id> — this task runs after its current one (no new worker started)
#   Adopted idle spawn: <id> (no new worker started)

# Check running spawns
$ muxcode spawn list
ID                                   ROLE         SPAWN-ROLE   STATUS     OWNER      TASK
--------------------------------------------------------------------------------------------------------------
1771900000-spawn-a1b2c3d4            research     spawn-a1b2c  running    edit       What does bus/guard.go do?

# Get the result after completion
$ muxcode spawn result 1771900000-spawn-a1b2c3d4

# Stop a running spawn
$ muxcode spawn stop 1771900000-spawn-a1b2c3d4

# Clean up finished spawns
$ muxcode spawn clean
Cleaned 1 finished spawn(s).
```

**Daemon integration:** The bus daemon refreshes the spawn registry on each poll cycle (2s, `RefreshSpawnStatus`). An agent's worker that has answered its task raises the owner's `spawn-complete` event with the result summary and becomes the role's `idle` worker; a graph run's worker is `parked` while its run is in flight and `idle` once the run ends. Of several idle workers of one role the most recently released is kept and the others reaped as superseded; the kept one is reaped when its quiet window closes (`spawn-idle`, `spawn-reaped`). A window that vanishes marks its entry `completed`. Whether a worker answered is read from the seed's delivery record, falling back to the worker's own reply in `log.jsonl` when that record has been collected (MUX-135), so a finished run's worker no longer strands.

**Pre-commit safeguard:** Running spawns block commits, same as running background processes. Use `--force` on the send command to bypass.

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `spawn.jsonl` | `$MUXCODE_BUS_DIR/spawn.jsonl` | Spawn entry definitions |

### `muxcode demo`

Run scripted demo scenarios — sends real bus messages, switches tmux windows, and toggles lock states with configurable timing.

```bash
muxcode demo run [SCENARIO] [--speed FACTOR] [--dry-run] [--no-switch]
muxcode demo list
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `run` | Execute a demo scenario |
| `list` | Show available scenarios with step counts and timing |

**Flags for `run`:**

| Flag | Description |
|------|-------------|
| `SCENARIO` | Scenario name (default: `build-test-review`) |
| `--speed FACTOR` | Delay multiplier: `2.0` = fast (GIF), `0.5` = slow (live talk). Default: `1.0` |
| `--dry-run` | Print steps without executing (no tmux needed) |
| `--no-switch` | Skip tmux window switching (headless mode) |

**Built-in scenario: `build-test-review`**

20-step cycle demonstrating the full delegation workflow: edit → build → test → review → commit → edit. Duration: ~20s at 1.0x, ~10s at 2.0x. All messages use `From: "demo"` so agents can identify demo traffic.

| Step | Window | Action | Description |
|------|--------|--------|-------------|
| 1 | edit | select-window | Show edit window |
| 2 | — | send → build | Delegate build |
| 3 | build | select-window | Switch to build window |
| 4-5 | — | lock/unlock build | Build agent busy → complete |
| 6 | — | send → test | Hook chain fires |
| 7 | test | select-window | Switch to test window |
| 8-9 | — | lock/unlock test | Test agent busy → pass |
| 10 | — | send → review | Hook chain fires |
| 11 | review | select-window | Switch to review window |
| 12-13 | — | lock/unlock review | Review agent busy → complete |
| 14 | edit | select-window | Results arrive at edit |
| 15-16 | — | send → edit, commit | Results + delegate commit |
| 17 | commit | select-window | Switch to commit window |
| 18-19 | — | lock/unlock commit | Git manager busy → complete |
| 20 | edit | select-window | Return to edit |

**Examples:**
```bash
# List available scenarios
$ muxcode demo list
Available demo scenarios:

  build-test-review          Full build-test-review-commit cycle across agent windows
                             20 steps, ~20s at 1.0x speed

# Dry-run (no tmux needed)
$ muxcode demo run --dry-run

# Live demo at 2x speed (for GIF recording)
$ muxcode demo run --speed 2.0

# Slow demo for live presentation
$ muxcode demo run --speed 0.5
```

**GIF capture:** Use `scripts/muxcode-demo.sh` to record the screen during a demo run and convert to GIF:

```bash
scripts/muxcode-demo.sh --speed 2.0 --output assets/demo.gif
```

Requires `ffmpeg` and `gifski` (`brew install ffmpeg gifski`). Auto-detects the screen capture device via avfoundation.

### `muxcode webhook`

Manage the webhook HTTP endpoint — an HTTP-to-bus bridge for external tools (CI/CD, GitHub webhooks, monitoring, custom scripts).

```bash
muxcode webhook start [--port PORT] [--host HOST] [--token TOKEN]
muxcode webhook stop
muxcode webhook status
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `start` | Launch HTTP server as a detached background process |
| `stop` | Send SIGTERM to the running server and remove PID file |
| `status` | Check if the server is running, show port and PID |

**Flags for `start`:**

| Flag | Default | Description |
|------|---------|-------------|
| `--port PORT` | `9090` | TCP port to listen on |
| `--host HOST` | `127.0.0.1` | Bind address (localhost only by default) |
| `--token TOKEN` | *(none)* | Bearer token for auth (no auth when omitted) |

**HTTP endpoints:**

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/send` | Convert JSON request body to a bus message |
| `GET` | `/health` | Health check with session name and uptime |

**POST /send request body:**

```json
{
  "to": "build",
  "action": "build",
  "payload": "Run ./build.sh and report results",
  "type": "request",
  "reply_to": ""
}
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `to` | yes | — | Target agent role (validated via `IsKnownRole()`) |
| `action` | yes | — | Message action name |
| `payload` | yes | — | Message content |
| `type` | no | `"request"` | Message type: `request`, `response`, or `event` |
| `reply_to` | no | `""` | ID of the message being replied to |

**Response format:**

Success (200):
```json
{"ok": true, "id": "1740000000-webhook-a1b2c3d4"}
```

Error (4xx/5xx):
```json
{"ok": false, "error": "unknown role 'foo'"}
```

**GET /health response:**

```json
{"ok": true, "session": "muxcode", "uptime_seconds": 3600}
```

**Security:**

- Binds to `127.0.0.1` only by default — not accessible from external networks
- Optional bearer token auth via `--token` flag
- When a token is set, all requests require `Authorization: Bearer <token>` header
- Request body limited to 64 KB via `http.MaxBytesReader`
- Target role validation reuses existing `bus.IsKnownRole()`
- Send policy enforcement reuses existing `bus.CheckSendPolicy()`

**Message identity:** All webhook-originated messages use `From: "webhook"`. The `webhook` role is excluded from pre-commit checks (passive bridge, not a working agent).

**PID tracking:** PID file at `$MUXCODE_BUS_DIR/webhook.pid` with format `port:pid`. Read by `stop` and `status`. Removed on graceful shutdown, `stop`, and session re-init.

**Startup verification:** The `start` command polls `/health` up to 3 seconds after launching the background process to confirm the server is listening before reporting success.

**Examples:**

```bash
# Start webhook with default settings
$ muxcode webhook start
Webhook server started on 127.0.0.1:9090 (PID 54854)

# Start with auth token
$ muxcode webhook start --port 8080 --token mysecret

# Health check
$ curl http://127.0.0.1:9090/health
{"ok":true,"session":"muxcode","uptime_seconds":13}

# Send a message
$ curl -X POST http://127.0.0.1:9090/send \
  -H "Content-Type: application/json" \
  -d '{"to":"edit","action":"webhook-test","payload":"Hello from webhook"}'
{"ok":true,"id":"1740000000-webhook-a1b2c3d4"}

# Send with auth token
$ curl -X POST http://127.0.0.1:8080/send \
  -H "Authorization: Bearer mysecret" \
  -H "Content-Type: application/json" \
  -d '{"to":"build","action":"build","payload":"CI triggered build"}'

# Check status
$ muxcode webhook status
Webhook: running on 127.0.0.1:9090 (PID 54854)

# Stop
$ muxcode webhook stop
Webhook server stopped
```

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `webhook.pid` | `$MUXCODE_BUS_DIR/webhook.pid` | PID file (`port:pid` format) |

### `muxcode context`

Manage per-agent drop-in context files — a lightweight, file-based way to inject project-specific knowledge into agent prompts without the frontmatter/roles/tags overhead of skills.

```bash
muxcode context list [--role ROLE] [--no-auto]
muxcode context prompt <role> [--no-auto]
muxcode context detect [DIR]
muxcode context init [DIR]
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `list` | Show all context files with source (project/user/auto), filterable by `--role` |
| `prompt` | Output formatted context for prompt injection (used by `RunAgentLaunch()`) |
| `detect` | Auto-detect project type from indicator files and show convention snippets |
| `init` | Run session-start initialization on `DIR` (default `.`) on demand — the launcher's own road, announcement included |

- `--no-auto` — exclude auto-detected project context (only show manual `context.d/` files)

**Session-start init on demand** (`init`, [MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)): `contextInit` (`cmd/context.go`) calls `bus.InitSessionProject` — the same single call `LaunchSession` makes before any agent starts: `DetectProject`, then `InitProjectFiles` creating whichever of `.muxcode/config`, `.claude/settings.json` and `CLAUDE.md` is missing, then `announceProjectInit` for the current `BUS_SESSION` — so it logs `project-init` (or `project-init-skipped`) and sends edit the `project-init` notice exactly as a launch does, and never overwrites (see [Session-Start Initialization](configuration.md#session-start-initialization)). It prints one `created <path>` line per file written, paths project-relative (`created .muxcode/config`); a `skipped <path>: <reason>` line only when a file was **withheld** — `.muxcode/config` under a `MUXCODE_CONFIG` (`skipped .muxcode/config: MUXCODE_CONFIG names <file>, which muxcode reads instead, …`) or a write error — and `nothing to create` when neither happened. A file that already exists, and a `CLAUDE.md` stub left out because `.claude/CLAUDE.md` exists, are silent: not creating what is not missing is the normal case, not a skip. `scripts/test-xcode-compat.sh` parses these lines, which is why the road exists. A `DIR` that is not a directory, or a second argument, exits 1.

```bash
$ muxcode context init
created .muxcode/config
created .claude/settings.json
created CLAUDE.md

$ muxcode context init        # again — every file present
nothing to create

$ MUXCODE_CONFIG=~/.config/muxcode/config muxcode context init /path/to/fresh-repo
skipped .muxcode/config: MUXCODE_CONFIG names /Users/me/.config/muxcode/config, which muxcode reads instead, so a project config would be ignored
created .claude/settings.json
created CLAUDE.md
```

**Auto-detection:** Scans the working directory for 17 project types (go, nodejs, typescript, python, rust, cdk, java-maven, java-gradle, ruby, docker, terraform, make, cpp, csharp, gdscript, php, swift) via indicator files and glob patterns. Detected types inject convention snippets (~200 bytes each) covering build, test, and lint commands. Manual `context.d/` files shadow auto-detected entries by `(role, name)` key.

**Directory layout:**

```
.muxcode/context.d/              # Project-local (highest priority)
  shared/                        # Applied to all roles
    conventions.md
    architecture.md
  edit/                          # Role-specific
    refactoring-guide.md
  build/
    troubleshooting.md

~/.config/muxcode/context.d/     # User-level (lower priority)
  shared/
    my-patterns.md
```

- `shared/` files injected into every role's prompt
- `<role>/` files injected only for that role
- Project files shadow user files by filename (same key = role + name)
- Only `.md` files read; subdirectories within role dirs and other extensions ignored
- No `create`/`load`/`search` — users create files directly with their editor

**Prompt injection order:**

```
Agent definition → Shared prompt → Skills → Project Context → Session Resume
```

**Output format (prompt):**

```markdown
## Project Context

### conventions
Use 2-space indentation

### architecture
Event-driven microservices
```

**Examples:**

```bash
# Create context files
$ mkdir -p .muxcode/context.d/shared .muxcode/context.d/edit
$ echo "Use 2-space indentation" > .muxcode/context.d/shared/conventions.md
$ echo "Prefer minimal diffs" > .muxcode/context.d/edit/patterns.md

# List all context files
$ muxcode context list
conventions              shared           project
patterns                 edit             project

# List files for a specific role
$ muxcode context list --role edit
conventions              shared           project
patterns                 edit             project

# Generate prompt for a role
$ muxcode context prompt edit
## Project Context

### conventions
Use 2-space indentation

### patterns
Prefer minimal diffs
```

### `muxcode agent`

Run a local LLM agentic loop for a role via Ollama, replacing Claude Code for that role.

```bash
muxcode agent run <role> [--model MODEL] [--url URL]
```

- `<role>` — agent role to run (e.g. `git`, `build`, `runner`)
- `--model MODEL` — Ollama model name (default: `MUXCODE_OLLAMA_MODEL` or `qwen3:4b`)
- `--url URL` — Ollama base URL (default: `MUXCODE_OLLAMA_URL` or `http://localhost:11434`)

**Agentic loop:**

1. Builds system prompt from agent definition + shared prompt + skills + context.d + session resume
2. Builds tool definitions from the role's tool profile (allowedTools enforcement)
3. Polls inbox every 3 seconds for new messages
4. Sends conversation to Ollama's OpenAI-compatible API (`POST /v1/chat/completions`) with tool definitions
5. Executes tool calls (bash, read_file, glob, grep, write_file, edit_file) — max 20 turns per inbox batch
6. Sends final response back via bus, logs bash commands to `{role}-history.jsonl`

**Tool execution details:**

| Tool | Ollama function | Notes |
|------|----------------|-------|
| `bash` | `bash` | 60s timeout, 10K char output truncation, allowedTools enforced |
| `read_file` | `read_file` | Returns file content |
| `glob` | `glob` | `filepath.Glob` matching |
| `grep` | `grep` | Shells out to `grep -rn --exclude-dir` |
| `write_file` | `write_file` | Full file write |
| `edit_file` | `edit_file` | String replacement in file |

**Auto-pull:** If the model is not found locally, runs `ollama pull` automatically before starting.

**Examples:**
```bash
# Run the git manager via local LLM
$ muxcode agent run git

# Use a specific model
$ muxcode agent run git --model codellama:13b

# Custom Ollama URL
$ muxcode agent run build --url http://192.168.1.100:11434
```

### `muxcode agent launch`

Launch an AI CLI agent for a role. Resolves agent file, model, tools, prompt, and execs the agent CLI.

```bash
muxcode agent launch <role> [--reason <reason>] [--resume [<session-id>]]
```

- `<role>` — agent role to launch (e.g. `edit`, `build`, `test`, `commit`)
- `--reason <reason>` — why the agent is launching: `user`, `restart`, `reload`, `mode-cycle`, `resume` or `spawn` (`bus.LaunchReason`, `bus/launch_reason.go`). The road that types the launch knows which it is and says so; the agent, reading the same startup message on every road, cannot ([MUX-141](requirements/completed/MUX-141-auto-agent-restart-relaunches-graph-runs.md)). An omitted or unrecognized reason is treated as a **restart**, so a call site that forgets its reason gets an agent that waits, never one that acts. Every road builds the command through `AgentLaunchCommand(bin, role, reason)`: `LaunchSession` and the modal say `user`, the health restart `restart`, `muxcode reload` `reload`, mode cycling `mode-cycle`, `muxcode resume` `resume`, spawn workers `spawn`
- `--resume [<session-id>]` — relaunch into an existing Claude conversation (see [`muxcode resume`](#muxcode-resume)). With an id, that session. **Bare `--resume` finds the id itself** (`bus.FindResumeID`, `bus/agent_health.go`), in order:
  1. **Pane** (`source=pane`) — the exit banner Claude Code prints in the launching pane (`Resume this session with: claude --resume <id>`) names the exact session that died, so it outranks everything else
  2. **Transcript** (`source=transcript`) — the cwd's sole transcript under `~/.claude/projects/<encoded cwd>/` whose `agent-setting` row records the role's agent definition (`agentSetting`); declines when there is none, or more than one candidate — a guess between two conversations is worse than a fresh start. **It applies only when the spawn registry proves the cwd is the role's own private spawn worktree** (`spawnOwnsWorktree`: exactly one entry claims the directory, and it is this role). A shared cwd — the repo root the persistent roles run in, or a worktree-less graph worker's session checkout — declines with `ErrTranscriptSharedCwd` and launches fresh (`resume-fresh`), because a directory several agents share has transcripts from all of them and the agent-definition name cannot tell a spawn worker from the `edit` it was launched as

  Each launch logs the outcome: `resume-found` (`id=<id> source=pane|transcript`) or `resume-fresh` (the reason both roads declined, then a fresh launch). A provider that cannot resume logs `resume-ignored` and launches fresh ([MUX-139](requirements/completed/MUX-139-claude-agent-auto-resume.md) Phase 1)

**Resolution cascade:**

1. **Config loading** — reads shell-sourceable config from `MUXCODE_CONFIG` > `.muxcode/config` > `~/.config/muxcode/config`
2. **CLI selection** — checks `MUXCODE_{ROLE}_CLI` env var; if `"local"`, routes to Ollama harness
3. **Agent file** — 3-tier search: `.claude/agents/<name>.md` > `~/.config/muxcode/agents/<name>.md` > install dir defaults
4. **Model** — per-role env (`MUXCODE_{ROLE}_CLAUDE_MODEL`) > global env (`MUXCODE_CLAUDE_MODEL`) > role default (opus for edit/review, sonnet for others)
5. **Tools** — resolves from tool profiles in `muxcode.json`
6. **Prompt** — assembles shared coordination prompt + skills + context.d + session resume
7. **Venv** — activates Python venv if found (`MUXCODE_VENV_DIR` > `.venv` > `venv`)
8. **Exec** — replaces process with `claude` (or `muxcode-llm-harness` for local LLM)

**Pre-launch actions:**

- Sends startup inbox message for `edit` role (context restoration). Only `--reason user` seeds the auto agent's Jira story search; on every other reason the auto agent gets the ordinary "review last saved context" bootstrap, so a daemon restart cannot relaunch autonomous work ([MUX-141](requirements/completed/MUX-141-auto-agent-restart-relaunches-graph-runs.md)). The analyze role also receives one when enabled via `MUXCODE_WINDOWS`. This bootstrap is the one self-addressed message the bus delivers (`isStartupBootstrap` — `request:startup`, type and action); an agent's reply to it is correlated but never delivered or CC'd, so answering it with `--reply-to` is harmless and unnecessary — before 2026-09-09 the exemption keyed on the action alone and a codex agent's `response:startup` re-entered its own inbox every 5 s ([MUX-169](requirements/completed/MUX-169-startup-self-reply-echo-loop.md)).
- Logs agent launch to persistent lifecycle log — the `launch` row records `role=<role> cli=<cli> reason=<reason>` (`reason=unset` when the flag was omitted)

**Examples:**
```bash
# Launch the build agent (standard usage from LaunchSession)
$ muxcode agent launch build --reason user

# Launch the edit agent (prompted mode, opus model)
$ muxcode agent launch edit --reason user

# Daemon health restart into the agent's previous conversation
$ muxcode agent launch build --reason restart --resume <session-id>

# Same, letting the launcher find the id (pane exit banner, then the cwd's transcript)
$ muxcode agent launch build --reason restart --resume
```

### `muxcode agent sandbox-fingerprint`

Print the sandbox each role would launch with **under this binary**: one `<role>\t<fingerprint>` line per role, the fingerprint a SHA-256 over the role's Codex sandbox flags (`codexSandboxArgs` — policy, `--add-dir` roots, network, cache environment, `--search`) and empty for a role whose provider fixes no sandbox at launch (anything but Codex).

```bash
muxcode agent sandbox-fingerprint <role>...
```

- `<role>...` — one or more roles; at least one is required
- Reads the shell config (`LoadShellConfig`), so per-role provider overrides apply; set `BUS_SESSION` for the session's runtime overrides, as the daemon does

**Who runs it.** The daemon's agent-defs watchdog ([Daemon watchdogs](architecture.md#daemon-watchdogs)), on the `muxcode` on PATH rather than in-process (`bus.SandboxFingerprinter`): that is the binary the next launch would run, and it can be newer than the daemon's own code, because an install made inside a Codex build sandbox cannot restart the daemons ([MUX-161](requirements/completed/MUX-161-upgrade-daemons-ps-blocked-in-codex-sandbox.md)). The subprocess runs in the background (`backgroundProbe`, `daemon/daemon.go`) — never on the poll loop, and never two at once: each check takes the answer of the last probe to finish and starts the next, because the probe's 30s timeout is also the keepalive age at which `muxcode watch --monitor` relaunches a daemon, and an inline probe stalled inbox delivery and graph dispatch. An answer, failed or successful, stands until 300s (`autoReloadCooldownSecs`) have passed; a new binary (path, size, mtime) or a role→provider change re-probes at once. A successful answer expires too because the fingerprint follows inputs the binary key misses — a writable root's symlink target, the Go caches from `go env`, the config file. A failed probe is logged `sandbox-fingerprint-failed` once per attempt, and a role the probe has no answer for (failed, backing off, or not listed) keeps its last answer (`installedSandbox`); a role listed with an empty fingerprint still means "no sandbox". Each launch stamps its own fingerprint to `launchsandbox-<role>.hash` in the bus dir (`StampLaunchSandbox`, beside the definition stamp `agentdef-<role>.hash`), and a mismatch — or no stamp at all, from a launch by a binary that predates stamping — reloads the agent once `AutoReloadSafe` holds (`codex-sandbox-reload`). A running agent otherwise keeps the sandbox it launched with: on 2026-10-16 is-admissions-gateway's build agent still had no network three days after PR #167 granted it.

**By hand**, to see whether a running agent is behind an install, compare the two:

```bash
$ muxcode agent sandbox-fingerprint build test review
build	3f9c…e21a
test	a7d0…44b9
review	9c12…07de

$ cat "$(muxcode bus-dir <session>)/launchsandbox-build.hash"
3f9c…e21a      # matches — the running build agent has the installed sandbox
```

### `muxcode agent sandbox-args`

Print the approval and sandbox flags one role launches with on Codex — `CodexLaunchSandboxArgs` (`bus/launch_sandbox.go`), one argument per line, under the same `LoadShellConfig` resolution as `sandbox-fingerprint`. It is the exact slice the fingerprint hashes (`sha256` over the arguments NUL-joined), so joining the printed lines with `\0` and hashing them reproduces the role's fingerprint — which is how a script proves it is launching under the role's real policy rather than a copy of it ([MUX-207](requirements/completed/MUX-207-xcode-project-compatibility.md)).

```bash
muxcode agent sandbox-args <role>
```

- `<role>` — exactly one role. The flags are printed for any role, whatever provider it is configured with — they are what the role *would* launch with on Codex; only `sandbox-fingerprint` blanks a non-Codex role
- Reads the shell config (`LoadShellConfig`), so per-role provider and `MUXCODE_<ROLE>_CODEX_SANDBOX` overrides apply; set `BUS_SESSION` for the session's runtime overrides

**Who runs it.** `scripts/test-xcode-compat.sh --live`: for each of the build and test roles it reads the role's arguments, checks their hash against `sandbox-fingerprint`, and runs one real `codex exec` under those flags — build's runs `swift build`, test's runs `swift test`, on the scratch package, each command keeping its own exit status — so the live section exercises the default no-sandbox launch policy (`-s danger-full-access`, [Codex CLI sandbox](configuration.md#codex-cli-sandbox)) as the agents themselves get it, and a future change to the flags cannot leave the test running an older policy.

```bash
$ muxcode agent sandbox-args build
-a
never
-s
danger-full-access
```

### `muxcode agent status`

Show the autonomous agent's current status — story, phase, heartbeat, and session statistics.

```bash
muxcode agent status
```

Reads state files (`agent-current-story`, `agent-phase`, `agent-stories-done`, `agent-last-heartbeat`) and prints a summary to stdout.

**Example:**
```
$ muxcode agent status
Story: PROJ-123 Implement user authentication
Phase: implementation (iteration 3/10)
Stories: 2 done, 1 in progress
Uptime: 1h 23m | Last heartbeat: 2m ago
```

Core code: `cmd/agent.go`, `bus/console.go` (`ReadAutonomousAgentStatus()`, `FormatAutonomousAgentStatus()`).

### `muxcode mode`

Manage agent mode cycling — swap between agents on a shared window while preserving all sessions. Supports both the edit window (F2) and plan window (F1).

```bash
muxcode mode cycle [--window NAME]
muxcode mode status [--window NAME]
muxcode mode switch <mode> [--window NAME]
muxcode mode list [--window NAME]
muxcode mode active [--window NAME]
```

| Subcommand | Description |
|------------|-------------|
| `cycle` | Cycle to the next registered agent (wraps around) |
| `status` | Show current agent, cycle index, registered agents |
| `switch <mode>` | Jump directly to a specific agent by mode name |
| `list` | List all registered agents with current indicator |
| `active` | Print the currently active role name for a window |

All subcommands accept `--window <name>` to target a different window (default: `edit`).

**Cycle mechanism**: uses `swap-window` to exchange the visible window with the target agent's holding window. All processes (nvim, Claude Code agents, console viewer) continue running — only visibility changes.

**State file**: `mode-cycle-{window}.json` in the bus directory. Per-window state — `mode-cycle-edit.json` for F2, `mode-cycle-plan.json` for F1.

**Keybindings**:

| Key | Action |
|-----|--------|
| `F2` | Cycle when on edit window, switch to edit window otherwise |
| `prefix + a` | Cycle edit-window agents regardless of current window |
| `F1` | Cycle when on plan window, switch to plan window otherwise |
| `prefix + r` | Cycle plan-window agents regardless of current window |

**Examples:**
```bash
# Cycle to next agent on edit window (edit → agent → edit)
$ muxcode mode cycle
Cycled to: agent (index 1)

# Cycle plan window agents (plan → research → plan)
$ muxcode mode cycle --window plan
Cycled to: research (index 1)

# Check current mode
$ muxcode mode status
Window: edit  Current: agent (index 1/2)
  [0] edit (default)
  [1] agent ← active

# Get active role for a window (useful for routing)
$ muxcode mode active --window edit
edit

$ muxcode mode active --window plan
research

# Switch directly to edit mode
$ muxcode mode switch edit
Switched to: edit (index 0)

# List all registered agents
$ muxcode mode list
  [0] edit (default)
  [1] agent
```

Core code: `bus/mode.go` (cycle state, pane swap, `ActiveModeRole()`), `cmd/mode.go` (CLI handler).

### `muxcode subscribe`

Manage event subscriptions for fan-out after chain execution.

```bash
muxcode subscribe add <event> <outcome> <notify-role> <action> [message-template] [--conditions JSON]
muxcode subscribe list [--all]
muxcode subscribe remove <id>
muxcode subscribe enable <id>
muxcode subscribe disable <id>
```

**Subcommands:**

| Subcommand | Description |
|------------|-------------|
| `add` | Create a new subscription (with optional conditions) |
| `list` | Show enabled subscriptions (use `--all` to include disabled) |
| `remove` | Delete a subscription by ID |
| `enable` | Enable a disabled subscription |
| `disable` | Disable a subscription without removing it |

- `<event>` — event to match: `build`, `test`, `deploy`, `run`, `watch`, or `*` (wildcard)
- `<outcome>` — outcome to match: `success`, `failure`, or `*` (wildcard)
- `<notify-role>` — role to notify when matched
- `<action>` — action name for the sent message
- `[message-template]` — optional template with `${event}`, `${outcome}`, `${exit_code}`, `${command}`, `${branch}`, `${changed_files}` (default: `"${event} ${outcome}: ${command}"`)
- `--conditions JSON` — optional JSON object with condition expressions (same types as chain conditions: `files_match`, `branch_match`, `env_set`, `env_equals`, `output_contains`, `output_token`, `exit_code`, etc. — 20 types, tabled in [Hooks](hooks.md#condition-types)). All conditions must pass for the subscription to fire.

**Examples:**
```bash
# Notify watch agent on any build failure
$ muxcode subscribe add build failure watch alert "Build failed: ${command}"

# Notify analyst on all events
$ muxcode subscribe add "*" "*" analyze observe

# Only fire on release branches
$ muxcode subscribe add build success deploy deploy "Deploy ${branch}" --conditions '{"branch_match": "^release/"}'

# List subscriptions
$ muxcode subscribe list
```

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `subscriptions.jsonl` | `$MUXCODE_BUS_DIR/subscriptions.jsonl` | Subscription definitions |

### `muxcode agent-health`

Manage agent liveness monitoring — stop/start auto-restart, check agent status.

```bash
muxcode agent-health --check <role>
muxcode agent-health --stop <role>
muxcode agent-health --start <role>
```

- `--check <role>` — report agent status: `alive`, `dead`, `stopped`, or `excluded`
- `--stop <role>` — write a stopped marker, suppressing auto-restart for that role
- `--start <role>` — remove the stopped marker, re-enabling auto-restart

The daemon probes agent panes every 30 seconds. Three consecutive failures trigger auto-restart (capped at 3 per role per session). Excluded roles: `edit`, `webhook`, `spawn-*`.

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `{role}.stopped` | `$MUXCODE_BUS_DIR/lock/` | Marker suppressing auto-restart |
| `watcher.keepalive` | `$MUXCODE_BUS_DIR/` | Unix timestamp updated each daemon poll loop |

### `muxcode lifecycle`

Persistent lifecycle logging for debugging process and session issues across restarts. Logs are stored at `~/.config/muxcode/logs/{session}.log` as JSONL — survives session cleanup since the bus directory at `/tmp/` is ephemeral.

```bash
muxcode lifecycle log <session> <level> <source> <event> [--detail TEXT] [--pid N]
muxcode lifecycle show [session] [--limit N] [--source S] [--level L] [--event E] [--since DURATION] [--all]
muxcode lifecycle list
muxcode lifecycle purge [--days N]
```

| Subcommand | Description |
|------------|-------------|
| `log` | Write a lifecycle entry (used by bash scripts via CLI) |
| `show` | Display filtered entries with human-readable timestamps (default: last 50; `--since` shows its whole window — see below) |
| `list` | List sessions with lifecycle logs, entry counts, and last modified date |
| `purge` | Remove log files older than N days (default: 30) |

**How many rows `show` prints** (`resolveShowLimit`, `cmd/lifecycle.go`; MUX-124). Filters apply
first, then the limit keeps the last N matches:

| Flags | Limit applied |
|-------|---------------|
| none, or only `--source`/`--level`/`--event` | the default, 50 |
| `--since <d>` with no `--limit` | none — every match in the window |
| `--limit N`, with or without `--since` | N — an explicit limit always holds |
| `--all` | none, whatever else is given |

Whenever the limit cuts matching rows, by any flag combination, `show` prints one notice on
**stderr** — `showing last N of M`, M being the matches before the cut (`truncationNotice`, counted
by `bus.FilterLifecycleLogCounted`). stdout carries rows alone, so a pipe or a script reading them is
unaffected, and a result that fits its limit prints no notice. A filtered query (`--source`,
`--level`, `--event` or `--since`) that matches nothing prints nothing on either stream — empty means
nothing matched, never that matches were cut; an unfiltered `show` on an empty log prints
`No lifecycle events for session "<name>"` on stderr.

Before this, `--since` kept the default limit: `lifecycle show --since 8h` returned the most recent
50 events and presented them as the whole window — zero `task-stall` rows on a day that recorded 26.

**Entry format:**

```json
{"ts":1710244800,"level":"info","source":"launcher","session":"muxcode","event":"watcher-start","pid":12345,"detail":"PID: 12345"}
```

| Field | Description |
|-------|-------------|
| `ts` | Unix timestamp |
| `level` | `info`, `warn`, or `error` |
| `source` | Origin: `launcher`, `daemon`, `monitor`, `auto-accept`, `agent`, `init`, `cleanup` |
| `session` | Session name |
| `event` | Machine-readable event type (see catalog below) |
| `pid` | Process ID (optional) |
| `detail` | Human-readable context (optional) |

**Event catalog:**

| Source | Event | Level | When |
|--------|-------|-------|------|
| launcher | session-start | info | `LaunchSession()` begins |
| launcher | bus-init | info | `muxcode init` completes |
| launcher | launch-blocked | error | The launch was stopped: a daemon or monitor of this session name survived the orphan sweep and could not be proved this server's — the detail names each pid and why. Replaces `stale-kill`, the name-matched kill removed by MUX-184 |
| reaper | orphan-reaped | info | A dead session's process was killed and confirmed gone: `session= family= pid= proof=` |
| reaper | escabs-reaped | info | A leftover `tmux -L escabs-<pid>` test server whose launching pid is dead was killed |
| reaper | orphan-unproven | warn | A process that looks orphaned was left running because nothing proves a dead session owns it: `session= family= pid= reason=` |
| reaper | orphan-kill-failed | warn | A proven process survived, a signal failed, its proof stopped holding between TERM and KILL, or it was held back behind a surviving monitor or daemon: `… reason=` |
| reaper | orphan-census-unavailable | warn | `ps` could not run, so the argv census was skipped; owner-lock proofs still ran |
| reaper | orphan-sweep-skipped | info | The sweep did nothing: `MUXCODE_ORPHAN_REAP=0`, or tmux could not be asked whether sessions are alive |
| launcher | watcher-start | info | Daemon process launched (with PID) |
| launcher | monitor-start | info | Monitor process launched (with PID) |
| launcher | session-create | info | tmux session created (with window list) |
| launcher | session-ready | info | Session fully initialized |
| auto-accept | trust-prompt | info | Workspace trust prompt dismissed |
| auto-accept | update-prompt | info | Codex self-update prompt answered with "2. Skip" (also `mode-accept` on the mode-cycling road) |
| auto-accept | update-skip-failed | warn | Skip could not be shown highlighted within two moves — nothing pressed, prompt left for a human |
| auto-accept | bypass-prompt | info | Bypass permissions prompt dismissed |
| auto-accept | agent-ready | info | Agent reached idle prompt |
| auto-accept | complete | info | All agents past prompts |
| init | init | info | Fresh bus directory created |
| init | re-init | info | Stale data purged from previous session |
| init | spec-kept | info | Re-init left the active-spec pointer in place: `<path> live-runs=N` |
| init | spec-none | info | Re-init found no active-spec pointer to keep |
| spec | spec-set | info | The active-spec pointer was set: `actor=<role\|user> path=<path>`, plus ` via=graph-launch\|branch\|graph-picker` when the writer was not `muxcode spec set` |
| spec | spec-clear | info | The pointer was cleared: `actor=<role\|user> path=<path cleared, or none>`, plus ` via=launch-rollback` when a failed graph launch rolled it back |
| daemon | spec-unset-live-run | warn | No active spec while a running graph run requires one (detail: the run id) |
| agent | launch | info | Agent process exec'd (role + CLI) |
| daemon | started | info | Daemon `Run()` begins (with PID) |
| daemon | lock-failed | error | Another daemon already running |
| daemon | inbox-notify | info | Agent notified of new messages |
| daemon | startup-notify | info | First-idle notification delivery |
| daemon | trigger-route | info | Edit events routed to analyst |
| daemon | cron-fire | info | Cron entry executed |
| daemon | proc-complete | info | Background process finished |
| daemon | spawn-complete | info | Spawned agent finished |
| daemon | loop-detected | warn | Loop alert sent |
| daemon | compact-alert | warn | Compaction recommended |
| daemon | ollama-probe-fail | warn | Ollama health check failed |
| daemon | ollama-restart | warn | Ollama restart attempted |
| daemon | ollama-recovered | info | Ollama back online |
| daemon | agent-health-fail | warn | Agent health check failed |
| daemon | agent-restart | warn | Agent restart attempted |
| daemon | agent-recovered | info | Agent came back |
| monitor | session-gone | info | tmux session positively gone, monitor exiting. Not written for a renamed session or a tmux that could not be asked (MUX-231) |
| daemon | session-renamed | warn | The daemon found its session's recorded id under another name: `<old> → <new>; wake-ups and deliver wait on: <remedy>`. Once per rename, with one `session-renamed` event to edit |
| daemon | session-renamed-back | info | The session carries its own name again; every role's notified markers were cleared so queued messages are re-woken |
| daemon | session-renamed-state-failed | warn | The daemon could not write or remove `<bus dir>/session-renamed`, the file that keeps a rename reported once across daemon restarts |
| monitor | stale-detected | warn | Daemon keepalive stale |
| monitor | watcher-restart | info | Daemon restarted by monitor |
| cleanup | session-cleanup | info | Bus directory removed, after the session's processes were reaped |
| cleanup | session-cleanup-held | warn | A dead session's bus directory was left in place because a process of it is still running and could not be proved and reaped |
| daemon | daemon-stopped | info | The daemon received TERM or INT and stopped its harness before exiting (detail: the signal and the pids stopped) |
| daemon | daemon-session-gone | info | The daemon found its own tmux session positively gone from the server it recorded, reaped that session's processes and exited: `reaped N process(es), N failed, N unproven` |
| launch | inflight-task-kept | info | An agent launch left an in-flight task alone: its request has no receipt and still waits in the inbox, so the relaunched agent will read and answer it (`consumed=no`). One row per task (MUX-196). Written at `warn` when the inbox could not be locked or read, which keeps the task too |
| launch | inflight-task-cleared | info | An agent launch timed out an in-flight task, naming the task and why: `consumed=yes` (the prior instance read it), or `consumed=no, its request is gone from the inbox`. One row per task, beside the `cleared-inflight-tasks` count |
| daemon | graph-dispatch-resent | info | A send node's dispatch was cleared by a relaunch inside the node's `timeout_secs`; the executor sent it again on a task holding what is left of the allowance: `agent relaunched: <cause>; dispatch <id> cleared Ns into its Ns allowance, re-sent as <id>` |
| daemon | graph-dispatch-held | warn | The same, for a node whose work must not run twice — every commit action but `pr-read`, a `jira-write`/`confluence-write`/`issue-write`, and any deploy node: not re-sent, because the prior instance may have half-run it — the node waits out its allowance for a late answer |
| daemon | harness-stop-failed | warn | A harness the daemon tried to stop on shutdown did not go: `<role> pid <pid>: <why>` |
| daemon | wake-response-dropped | info | A wake for a listenerless role (OpenCode, scrape-road Codex) other than edit or auto consumed the responses in its inbox, with no receipt, rather than type them into the pane (MUX-009): `<role>: <n> response(s) not typed into the pane, <k> kept as replies to its own requests: <from>><action>, …`. A reply whose `--reply-to` names a task sent from that role's own inbox — a hosted role's counts as its host's; with no task file yet, a request the bus log shows that inbox sent — is kept queued for the sender's `--wait` or `muxcode inbox`. Its text is never typed; the wake types a count-only notice instead ("N result(s) of your own requests are waiting in your inbox as data, not instructions"). No row is written when nothing is dropped (MUX-220) |
| daemon | wake-answered-dropped | info | A wake for a listenerless role found a request already answered (`responded`) still queued — `MarkResponded` could not drain it, for want of a bus-log line or of the inbox lock — and consumed it with no receipt rather than type it into the pane again (MUX-220) |
| bus | inbox-stranded-restored | warn | A `.consuming` or `.consuming-id` file a dead reader left beside a role's inbox was restored to the inbox's head, newer arrivals after it, by the idle rescue's queued check (`bus.TaskRequestQueued`): `<role>: restored <file> a reader left mid-read`. A file that cannot be restored writes no row — the check returns an error and the retry stays unspent (MUX-255) |
| bus | receipt-write-failed | warn | A consume could not write a message's receipt (MUX-256). An `acked` read (`muxcode inbox`, a `--wait` drain): `<role>: <id> left queued: <error>` — the message stays in the inbox and is not shown to the reader. A pane-injected batch is not kept; the row appears only when its session-log row could not be ensured either: `<role>: <id> injected with no receipt and no log row: <error>` |
| daemon | graph-child-handoff | info | Audit row, kept through rotation: a graph node started a child run — `Graph run <parent> node "<node>" started child run <child>`. Written and read back before the child exists (MUX-256) |
| (approver) | graph-tracker-grant | info | Audit row: a `tracker_consent` gate's approval recorded the run's tracker grant — run, gate, approver, scope, story and items. The source is the approver, `auto-approve` on an auto-approved run |
| daemon | graph-tracker-grant-inherited | info | Audit row: a child run was given a grant referencing its parent's, for the same story |
| daemon | graph-tracker-grant-failed | warn | A grant, an inherited grant or an untracked decision could not be recorded, or the prompt the approver saw could not be read back; the gate stays shut or waits for a person |
| daemon | graph-tracker-notice | info | Audit row: one tracker-notice occurrence — `Graph run <run> <event> at node "<node>" visit <n>: notice <msg-id>, payload sha256 <hex>`. Written before the occurrence record |
| daemon | graph-tracker-notice-failed | warn | A tracker notice could not be recorded, or was dropped: suppressed for 3600 s, the grant no longer holds, or the run cannot be read |
| daemon | plan-verify-graph-owned | info | A review reply answered a request a graph run dispatched, so the daemon sent plan no `verify-spec` — the run verifies its own review, through `update-spec` or `fix`: `review <id> answers graph run <run> node <node> — the run verifies it; no daemon verify-spec`. The movement marker is left unwritten (MUX-219). Distinct from `plan-verify-suppressed` ("nothing moved since last verify-spec") and `plan-verify-withheld` (the verdict gate) |
| (sender) | reply-to-repaired | warn | A response's `--reply-to` named no message and was attached to the sender's one open request from the role replied to: `<from> replied to <to> with --reply-to <given>, which names no message; repaired to <id>, its one open request from <to>; its open requests: …`. Edit gets one `reply-to-repaired` event per sender and id (MUX-225) |
| (sender) | reply-to-unknown | warn | The same, refused: the sender held no open request from that role, or more than one, so nothing was guessed — `…; refused, <n> open request(s) from <to>; its open requests: …`. Open requests are the sender's in-flight unanswered tracked tasks, plus requests it received by receipt, has not answered and that have no task record — a timed-out task keeps its receipt and is not open. The printed reply commands address each request's reply target. Edit gets one `reply-to-unknown` event per sender and id; a retry with the same id logs again and does not notify again |
| tmux | tmux-exhausted | warn | A pane-creating tmux command failed on a ceiling — the tmux server's open-file limit ("Too many open files") or the machine's pty ceiling ("Device not configured"): `<ceiling>: <the error, with tmux's own text>`. Once per episode and ceiling, or once more when a warning escalates; edit gets one `tmux-exhaustion` event naming both remedies (MUX-254) |
| tmux | tmux-files-warning | warn | The daemon's 60 s load check found the server at or past `MUXCODE_TMUX_FILES_WARN_PCT` (85) of its open-file limit, before any pane failed: `tmux server's open-file limit: tmux server pid <pid> holds <n> of <limit> open files (<p>%)`. Once per episode, with the same event to edit |
| daemon | tmux-load-recovered | info | An episode ended: `<ceiling> episode (<level>, since HH:MM:SS) ended: <the load now>` when the load fell below the threshold, or `… ended: no new failure for 600s` for a pty episode or one whose load could not be read |
| daemon | tmux-load-unreadable | info | The load check could not read the server's descriptor count or limit: `cannot tell how near the tmux server is to its open-file limit: <why> — exhaustion is still caught when a pane fails`. Once per unreadable stretch |

MUX-254's rows are described in [Architecture → tmux exhaustion](architecture.md#tmux-exhaustion);
its end-to-end test is `scripts/test-tmux-fd-exhaustion.sh`.

MUX-241's rows — the frozen-agent watchdog, `muxcode kill` and the guard's warning:

| Source | Event | Level | When |
|--------|-------|-------|------|
| daemon | frozen-agent-detected | warn | The freeze signal held for the threshold and the role is under the hour's cap: `<role>: attempt <n>/2 this hour; pane static <duration> while active; unread [ids]; unanswered [ids]; last line "<scrubbed>"` |
| daemon | frozen-agent-restarted | info | The kill and relaunch finished |
| daemon | frozen-agent-restart-failed | error | The kill or the relaunch failed, with the error |
| daemon | frozen-agent-recovery-refused | info | The kill was refused, not failed — typically the agent resumed a live turn between detection and recovery, and the daemon does not force: `<role>: not killed — <why>` |
| daemon | frozen-agent-drain-unreadable | warn | A drain check could not read the role's inbox or task list, so it decided nothing; retried every sweep. Logged on the first failure |
| daemon | frozen-agent-giveup | error | A further freeze after 2 recoveries in the hour: not restarted, edit alerted (`agent-frozen`). Once per capped spell |
| daemon | frozen-agent-drained | info | The relaunched agent consumed the requests it froze on |
| daemon | frozen-agent-rewake | warn | They were still queued at the drain deadline; the agent was re-woken once |
| daemon | frozen-agent-undrained | error | Still queued a second deadline later; edit alerted (`agent-undrained`) |
| daemon | frozen-agent-alert-failed | error | An alert to edit (`agent-frozen` or `agent-undrained`) could not be sent, with the error; it stays queued and is retried every sweep. Logged on the first failure |
| daemon | frozen-agent-alert-delivered | info | A queued alert was sent after an earlier failure |
| daemon | frozen-agent-state-unsaved | error | A change other than a kill — an alert queued or delivered, a give-up — could not be written to `frozen-attempts.json`. It still takes effect in memory; a daemon restart would forget it |
| daemon | frozen-agent-recovery-withheld | error | A freeze was detected and not acted on because the cap could not be kept: the attempt could not be written before its kill, or the state file is unreadable. `<role>: not recovered — <reason>; <evidence>` |
| daemon | frozen-agent-state-unreadable | error | `frozen-attempts.json` exists but cannot be read or parsed. No agent is recovered automatically until it can be. Once per unreadable spell |
| daemon | frozen-agent-state-restored | info | The state file reads again, ending that spell |
| manual / daemon | agent-kill | warn | A kill is about to signal: role, pid, command, and the watchdog's evidence when it is the caller |
| manual / daemon | agent-killed | info | The process exited, naming the signal that ended it (`SIGTERM` or `SIGKILL`) |
| manual / daemon | agent-kill-failed | error | A signal could not be sent, the process outlived SIGKILL, the pid had exited or been replaced before SIGTERM, or the process table could not be re-read |
| launch | launch-record-unwritten | warn | The launcher could not write `launch/<role>.json`; the launch continues, and a later kill of that agent with no exit banner relaunches fresh |
| hook | guard-warned | info | The hook guard warned about a blocking foreground command and let it run: `<role>: <tool> — blocking foreground command: <statement>` |

They are described in [Architecture → Frozen-agent watchdog](architecture.md#frozen-agent-watchdog);
the end-to-end test is `scripts/test-frozen-agent-recovery.sh`.

MUX-243's rows — [`muxcode halt`](#muxcode-halt):

| Source | Event | Level | When |
|--------|-------|-------|------|
| (actor) | agent-halted | warn | A halt ran: `<role>: by <actor>; tasks withdrawn [ids]; inbox removed [ids]; turn interrupted=yes\|no, idle=yes\|no`, with `; incomplete: <errors>` when a step failed |
| (actor) | halt-refused | warn | A halt from anyone but the user or edit, refused before anything changed: `<role>: only the user and edit may halt an agent; <who> asked` |
| launch | resume-halted | info | A launch of a halted role dropped its `--resume`: `<role>: halted by <actor> — launching fresh, not resuming` |
| bus | halt-cleared | info | The halt ended because the role was given work: `<role>: halted by <actor>, now given work: <from>→<to>:<action> (<id>)` |
| daemon | graph-halt-hold | warn | A graph send node's dispatch was halted; the run is parked at a gate and edit asked to approve or cancel |
| daemon | graph-halt-released | info | That gate was approved and the node dispatched again |
| daemon | graph-halt-notify-failed | warn | The `graph-approval` request for a halted node could not be sent to edit; retried next tick |
| daemon | graph-halt-retry-failed | warn | A step of re-dispatching an approved halted node failed; retried next tick |
| bus | halt-lock-failed | warn | A work delivery could not take the role's halt lock and was refused: `<role>: <action> (<id>): <error>` |
| bus | halt-ledger-failed | warn | A work delivery's ledger entry could not be written, and the delivery was refused — or the entry could not be taken back after a failed inbox append (`undo:`): `<role>: <action> (<id>): <error>` |
| bus | halt-clear-failed | warn | The halted marker could not be removed when the role was given work |

MUX-267's rows — [worker questions, holds and verdicts](#worker-questions-holds-and-verdicts-mux-267):

| Source | Event | Level | When |
|--------|-------|-------|------|
| (actor) | graph-gate-answered | info | An approval carried an answer: `Graph run <run> gate "<node>" answered by <actor>: <answer>`, the answer scrubbed (`ScrubPII`). An audit row, kept by rotation |
| daemon | graph-decision-hold | warn | A node's worker stopped on a decision and no edge for it is live; the node is held and edit asked to answer |
| daemon | graph-decision-answered | info | A decision hold was answered and its node dispatched again with the answer |
| daemon | graph-decision-unanswered | warn | A decision gate or hold was approved with no answer, by auto-approval, or by an approver with no authority or audit row; the approval is spent and the gate or hold stays |
| daemon | graph-decision-delivered | info | The asking node was dispatched again carrying the user's answer |
| daemon | graph-unverified-redo | info | A person sent an unverified hold's node back with `--redo`; it was dispatched again instead of accepted |
| daemon | graph-reply-after-verdict | info | A later reply to a seed agreed with the verdict already recorded, and was ignored |
| daemon | graph-reply-conflict | warn | A later reply contradicted the recorded verdict, naming both; the run is parked |
| daemon | graph-verdict-record-failed | warn | A harvested worker's verdict could not be recorded; the harvest is retried next tick |
| daemon | graph-verdict-record-corrupt | warn | An unreadable verdict record was set aside |
| daemon | graph-stale-approval-discarded | warn | An approval of an earlier hold of the node released nothing and was discarded |
| daemon | graph-hold-notice-failed | warn | A hold's notice to edit could not be sent; it is retried every tick and logged once |
| daemon | graph-stale-hold-cleared | info | A hold's marker outlived its release and was cleared |
| daemon | graph-hold-unreadable | warn | A run's hold marker could not be read; the run dispatches nothing until it reads (logged once per node) |
| daemon | graph-verdict-conflict-released | info | A person confirmed the first verdict stands, and the run dispatches again |
| (approver) | graph-own-work-adopted | info | The files adopted into the run's own-writes record at an `adopts_tree` gate (MUX-268) |
| daemon | graph-own-work-record-failed | warn | An approved `adopts_tree` gate's files could not be adopted; the gate stays shut |
| (retrier) | graph-retry-gate-kept | info | A `retry_keeps_approval` gate kept its approval on the user's own retry of the same branch and active spec |
| (retrier) | graph-retry-gate-asked | info | Why a `retry_keeps_approval` gate is asked again after a retry |
| daemon | graph-run-scope-failed | warn | A run's scope (branch and active spec) could not be recorded |
| hook | graph-own-writes-unrecorded | error | A tool call's write evidence could not be saved or appended; since MUX-268 this covers a graph worker's calls as well as plan's |
| hook | graph-own-writes-foreign-kept | info | A path dirty before the call and not the run's own stayed foreign; a worker's calls included since MUX-268 |

**Rotation:** 1000 entries per file (configurable via `MUXCODE_LIFECYCLE_LOG_MAX` env var).

**Examples:**

```bash
# Show recent events for current session
$ muxcode lifecycle show
2026-03-12 08:30:01  info   launcher       session-start           Project: ~/Repos/mkober/muxcode
2026-03-12 08:30:01  info   init           init                    Creating bus directory: /home/me/.local/state/muxcode/bus/muxcode-bus-muxcode
2026-03-12 08:30:01  info   launcher       watcher-start           PID: 12345
2026-03-12 08:30:15  info   auto-accept    agent-ready             edit
2026-03-12 08:30:16  info   daemon         startup-notify          edit

# Filter by source and level
$ muxcode lifecycle show --source daemon --level warn --since 1h

# Show events for a subsession
$ muxcode lifecycle show is-admissions-gateway --limit 20

# List all sessions with logs
$ muxcode lifecycle list
  muxcode                         42 entries  2026-03-12 08:30
  is-admissions-gateway           18 entries  2026-03-12 08:28

# Clean up old logs
$ muxcode lifecycle purge --days 30
Purged 3 log file(s) older than 30 days
```

**Data files:**

| File | Location | Purpose |
|------|----------|---------|
| `{session}.log` | `~/.config/muxcode/logs/` | JSONL lifecycle events per session name |

### `muxcode session`

Manage session context — save summaries for context preservation across restarts.

```bash
muxcode session status
muxcode session compact "<summary>"
muxcode session resume [role]
```

- `status` — show session uptime and compact count, the daemon's build, and the tmux server's
  load (MUX-254):

  | Line | When |
  |------|------|
  | `tmux server: pid N, F of L open files (P%, warns at 85%)` | Always, when the load can be read |
  | `tmux server: load unreadable (<why>)` | When it cannot |
  | `tmux warning: near the tmux server's open-file limit — <remedies>` | The load is at or past `MUXCODE_TMUX_FILES_WARN_PCT` |
  | `tmux exhausted: <ceiling> since HH:MM:SS — <remedies>` or `tmux warning: <ceiling> since …` | One per open episode — see [Architecture → tmux exhaustion](architecture.md#tmux-exhaustion) |

  The limits and how to raise them: [Configuration → tmux server open-file limit](configuration.md#tmux-server-open-file-limit)
- `compact "<summary>"` — save session summary to memory for restoration on restart
- `resume [role]` — print the role's saved session summaries (defaults to the calling role). It restores
  **context**, not an agent — to relaunch a dead agent into its conversation, see [`muxcode resume`](#muxcode-resume)

### `muxcode skill`

Manage skill definitions — file-based plugins for reusable instruction sets.

```bash
muxcode skill list [--role ROLE]
muxcode skill load <name>
muxcode skill search <query>
muxcode skill create <name> <desc> [--roles r1,r2] [--tags t1,t2] <body>
muxcode skill prompt <role>
```

| Subcommand | Description |
|------------|-------------|
| `list` | Show available skills, filterable by `--role` |
| `load` | Load a skill by name (output its content) |
| `search` | Search skills by keyword |
| `create` | Create a new skill definition file |
| `prompt` | Output all skills for a role (used by agent launcher for prompt injection) |

**Resolution order:** `.muxcode/skills/` (project) > `~/.config/muxcode/skills/` (user) > `skills/` (defaults). Project skills shadow user skills by name.

#### Built-in skills

| Skill | Roles | Description |
|-------|-------|-------------|
| `git-commit-conventions` | commit, edit | Commit message format and git workflow conventions |
| `go-testing` | test, build | Go testing patterns and conventions |
| `test-audit` | edit, review | Gate every new test and prune low-value, implementation-coupled or duplicate ones — a test earns its maintenance by failing on a credible regression. Four authoring-gate questions before any test function or script section, named junk patterns, a deletion test, evidence before deleting or merging; validation is delegated through the bus (build/test/run agents), never run locally. Adapted from openclaw's `test-audit` for Go stdlib tests and `scripts/test-*.sh` |
| `code-review-checklist` | review | Code review quality checklist |
| `jira-pr-comment` | git | Post a comment on a Jira issue when a PR is created. Extracts the Jira key from the branch name (e.g. `DATA-456-*`, `PBP1-4365-*`) and posts PR link + diff stats via `muxcode atlassian jira comment`. Requires `JIRA_BASE_URL`, `JIRA_USER_EMAIL`, and `JIRA_API_TOKEN` in config. |
| `jira-manage-issues` | commit, edit | Full Jira issue lifecycle. Read (with links/subtasks), update descriptions (ADF), search (JQL), transition status, link dependencies, read/post comments, create subtasks. Uses `muxcode atlassian jira read/update/comment/comments/link/link-types/transitions/transition/search/create-subtask`. Requires `JIRA_BASE_URL`, `JIRA_USER_EMAIL`, and `JIRA_API_TOKEN` in config. |
| `confluence-update-page` | git, edit | Read and update Confluence pages with ADF content. Pages identified by page ID, Confluence URL, or space key + title. Supports full replacement, append mode, and CQL search. Uses `muxcode atlassian confluence read/update/search`. Requires `CONFLUENCE_BASE_URL` (falls back to `JIRA_BASE_URL`), `JIRA_USER_EMAIL`, and `JIRA_API_TOKEN` in config. |

### `muxcode tools`

Resolve and display the tool profile for a role.

```bash
muxcode tools <role>
```

Outputs one `--allowedTools` pattern per line. Resolves shared includes (`bus`, `readonly`, `common`), applies `CdPrefix` variants, and appends role-specific patterns from `bus/profile.go`.

**Examples:**
```bash
# Show git agent's tool permissions
$ muxcode tools git
Bash(muxcode *)
Bash(git *)
Bash(gh *)
Read
Glob
Grep
...
```

### `muxcode lock` / `unlock` / `is-locked`

Manage agent busy indicators.

```bash
muxcode lock [role]
muxcode unlock [role]
muxcode is-locked [role]
```

- `lock` — create the lock file for the specified role (defaults to own role)
- `unlock` — remove the lock file
- `is-locked` — check lock status (exits 0 if locked, 1 if not)

### `muxcode api`

Manage API collections, environments, and request history. Data is stored in `.muxcode/api/` as JSON files.

#### Data files

| Path | Format | Description |
|------|--------|-------------|
| `.muxcode/api/environments/<name>.json` | JSON | Environment config (base URL, headers, variables) |
| `.muxcode/api/collections/<name>.json` | JSON | Request collection (name, description, requests) |
| `.muxcode/api/history.jsonl` | JSONL | Append-only log of executed requests |

#### Environment management

```bash
muxcode api env list
muxcode api env get <name>
muxcode api env create <name> --base-url <url>
muxcode api env set <name> <key> <value>
muxcode api env delete <name>
```

#### Collection management

```bash
muxcode api collection list
muxcode api collection get <name>
muxcode api collection create <name> [--description desc] [--base-url url]
muxcode api collection delete <name>
muxcode api collection add-request <collection> <name> --method GET --path /endpoint [--header key:value] [--body json] [--query key=value]
muxcode api collection remove-request <collection> <name>
```

#### History

```bash
muxcode api history [--collection name] [--limit N]
```

#### Import

```bash
muxcode api import <source-dir>
```

Copies environments and collections from a source directory into `.muxcode/api/`. Existing files are not overwritten. Example:

```bash
# Import the bundled httpbin example
muxcode api import examples/api
```

### `muxcode chain`

Resolve and fire event chain actions. Used by `hook bash` internally and available as a standalone CLI for testing and manual chain triggers.

```bash
muxcode chain <event_type> <outcome> [flags]
```

**Arguments:**

- `<event_type>` — event to resolve: `build`, `test`, `deploy`, `run`, `watch`
- `<outcome>` — outcome to match: `success`, `failure`, `unknown`

**Flags:**

| Flag | Description |
|------|-------------|
| `--exit-code N` | Override exit code in chain context |
| `--command CMD` | Override command in chain context |
| `--files F` | Override changed files (comma-separated) for condition evaluation |
| `--branch B` | Override branch name for condition evaluation |
| `--output O` | Override command output for condition evaluation |
| `--verbose` | Show per-condition PASS/FAIL results |
| `--dry-run` | Resolve chain without sending messages |
| `--no-notify` | Skip analyst notification |

**Exit codes:** 0 = sent, 1 = error, 2 = no chain configured

**Examples:**
```bash
# Test what chain action would fire for build success on a release branch
muxcode chain build success --branch release/v2 --dry-run --verbose

# Manually trigger test chain with file context
muxcode chain build success --files "src/main.go,src/util.go"

# Check deploy chain resolution
muxcode chain deploy success --verbose
```

### `muxcode graph`

Declarative DAG orchestration over the bus (MUX-014). A graph is JSON: typed nodes, edges
keyed by outcome. The daemon executes edges — no LLM decides node succession. See
[Architecture](architecture.md#graph-orchestration-control-plane).

| Subcommand | Purpose |
|------------|---------|
| `run <template>\|--file <path> [--auto-approve] [intent]` | Start a run; returns immediately with the run id. `--auto-approve` (the user only, on a graph declaring `auto_approvable`) has the daemon approve the run's gates itself — see [Gate auto-approval](#gate-auto-approval---auto-approve) |
| `validate <file\|template>` | Structural validation — exits non-zero on errors |
| `list` | List resolvable templates across all three tiers |
| `status [--json] [run-id]` | Per-node state, timestamps, outcome; no id lists all runs. For one run it ends with `Own uncommitted writes: <path> (<node>), …`, `none`, or `unknown — <reason>` (MUX-264); `--json` carries them as `own_writes`, and `own_writes_error` when they could not be read. A run with a node on a hold also prints `Held for a person: <nodes>` — unverified, halt, decision and verdict-conflict holds (MUX-267); without it a held node reads as running |
| `own-writes <run-id> [--json]` | The doc files the run's plan wrote that are still uncommitted in the session checkout, one path per line, nothing when there are none — what the run's clean-tree checks let through and its next commit carries (MUX-264, [Architecture](architecture.md#a-runs-own-doc-writes)). `--json` prints the records (`path`, `hash`, `node` — `plan <Tool>`, the plan tool call that made the write — `spec`, `at`). Since MUX-268 the record also holds each graph worker's evidenced writes — any checkout path, `node` the worker's node id — and the files adopted at an `adopts_tree` gate, `node` the gate's id; the list and `graph status`'s "Own uncommitted writes" line show all three. Reading the list first retries any plan write whose recording failed. Exit 1 on an unknown run, or when the record or the tree cannot be read, so a check reading it fails closed |
| `cancel <run-id>` | Stop scheduling; in-flight node work completes or times out. An agent's cancel of a user-launched run is refused (exit 1) — unless the gate authority names that agent, in which case it prints `Cancel requested: …` and exits 0: the request is filed for the daemon, which cancels only if its sealed list agrees, so check `graph status` ([Architecture](architecture.md#graph-orchestration-control-plane)) |
| `retry <run-id> --from <node>` | Re-execute from a node, keeping upstream results |
| `approve <run-id> <node> [--answer <text>\|--answer-file <path>] [--redo]` | Release a `wait_human` gate or a held node. `--answer`/`--answer-file` give the user's answer to a worker's question; `--redo` sends an unverified hold's node back to work instead of accepting it — see [Worker questions, holds and verdicts](#worker-questions-holds-and-verdicts-mux-267) |
| `ui [run-id] [--render-once] [--width N] [--height N]` | Interactive run browser → layered DAG → node detail ([MUX-031](requirements/completed/MUX-031-graph-run-tui.md)). `--height` is for `--render-once` of the run list or a run's DAG only — see the examples below |
| `ui --templates` | Template launcher — pick, validate, and start a run |
| `ui --gates [--render-once]` | Pending `wait_human` approval queue across all in-flight runs |

**What `graph validate` rejects.** Beyond structure — an unknown node type or role, a missing field, an undefined or duplicate edge, an unreachable node — `Validate()` (`bus/graph.go`) refuses these shapes. `graph run`, `graph run --file` and `graph create` call the same check, so a graph it rejects never becomes a run or a saved template.

| Shape | Why it is refused |
|-------|-------------------|
| A cycle with no `max_iterations` on a loop edge | The loop would never end |
| A commit-role or tracker-write node with no `wait_human` gate upstream | A mutation nobody approved — see [Architecture](architecture.md#graph-orchestration-control-plane), "Authority gates" |
| A builtin-named or `requires_spec` template that reaches implementation work without the freshness check | The work would be built on a stale base (MUX-166) |
| A node that writes the checkout — a plan send with action `update-docs`, `verify-spec`, `close-spec` or `defect-select`, or any plan send marked `"writes_docs": true` — that can reach the end of the run with no commit node after it | Its files would outlive the run uncommitted and stop the next run's clean-tree check (MUX-264). An error in a graph that has a commit node, a warning in one that has none. `"uncommitted_ok": "<reason>"` on the writing node, or on a node the path passes, exempts it and states why — `10`'s `draft`, `15`'s `start-pr`, `55`'s `finish` |
| An `own_writes` condition whose value is not exactly one of its three modes, or whose `story_from` names no node of the graph | The condition would read a report that does not exist — see [Hooks](hooks.md#conditional-chains) |
| `never_auto_approve` on a node that is not a `wait_human` gate | The field only says which gates the daemon may not release on an auto-approved run; anywhere else it means nothing — see [Gate auto-approval](#gate-auto-approval---auto-approve) |
| `tracker_consent` on a node that is not a `wait_human` gate; `tracker_scope` without `tracker_consent`, or with a value other than `defect-issues` | Only a gate gives the run's tracker consent, and the scope says what that consent covers — see [Tracker consent](#tracker-consent-and-the-run-level-grant) |
| A commit node that only a `tracker_consent` gate stands before | "a tracker consent never releases a commit" — a git mutation needs an ordinary gate on every path to it |
| In a graph with a `tracker_consent` gate, a tracker-write node with a path that crosses no consent gate | "in a graph with tracker consent only the run's grant releases a tracker write" — an ordinary gate alone would validate, then the write would be refused at the send. A graph with no consent gate keeps the plain gate rule |
| A `tracker_notice` on a graph with no `tracker_consent` gate | The notice is sent under the run's tracker grant, and no gate would give one |
| A `graph` node with no `graph` template name, or `graph`/`subgraph` set on a node of another type | Only a graph node starts another graph, and it must say which |
| **A review node with no failure route** ([MUX-239](requirements/completed/MUX-239-validate-accepts-a-review-node-with-no-failure-route.md)) — a `send` node whose role is `review`, with no outgoing edge whose outcome is `failure` | A review that returns findings is a failed node, and a failed node that fires no edge fails its run with `failed with no live edge`. On 2026-08-31 a run died that way holding two must-fix findings |

**The `graph` node type — one run starting another.** `{"id": "start-pr", "type": "graph", "graph": "50-spec-to-pr"}`
starts the named template as a linked child run and finishes at once: the node does not wait for
the child, which gates, fails and is cancelled as a run of its own. Detail in
[Architecture](architecture.md#graph-orchestration-control-plane), "Graph nodes".

| Field | Meaning |
|-------|---------|
| `type` | `graph` |
| `graph` | The template to start. Resolved, validated and frozen into the parent (`subgraph`) when the **parent** is launched, so a missing or invalid child template fails `graph run` of the parent, and a later template edit does not reach the child |
| `message` | Optional. Interpolated, it becomes the child's intent. Without one the child takes the active spec's intent when it is a `requires_spec` template, else the parent's intent |

| Behaviour | Detail |
|-----------|--------|
| Node output | `Started graph run <id> (<template>) — follow it with: muxcode graph status <id>`; a child that could not start fails the node with the reason |
| Link | The child's `run.json` holds `parent_run` and `parent_node`; `graph status <child>` shows `Started by: graph run <id>, node <id>` |
| Hand-off record | Before the child exists the parent writes `runs/<parent>/children/<child>.json` and a `graph-child-handoff` audit row, read back. One per child, never changed. A record or row that cannot be written fails the hand-off. It is what a child's tracker-grant inheritance is proven by |
| Authority | The child inherits the parent's `created_by`. It never inherits `auto_approve` — a child of an auto-approved run waits at its gates |
| Cycles | A graph that would start itself, directly or through its children, is refused at launch |
| Daemon restart | The child's run id is chosen at dispatch and kept as the node's task id. A resumed dispatch adopts the run already at that id when its `run.json` loads, or creates it there if none exists; a `run.json` that exists but cannot be loaded fails the node naming the child, and no second child starts; if the existence check itself fails the node stays running and retries next tick (`graph-child-lookup-failed`). A loop re-entering the node gets a new id and a new child |

The review rule asks for a route, not a repair: a `failure` edge to a fix node, to a `wait_human` gate or to a terminal node all pass. An edge with a custom outcome string is not a failure route. A graph with no review node is unaffected.

**This applies to project and user templates too, and is a breaking change for some.** A template of your own that holds a review node with no `failure` edge validated before this rule and does not now; `graph run` refuses it with the node named:

```
review node "<id>" has no failure route: add an edge from "<id>" with "outcome": "failure" (to a fix node, a wait_human gate or a terminal), or a review returning findings fails the run with no live edge
```

The builtin `30-build-test-review` was the one builtin without such an edge. It now ends a failed review at a `wait_human` gate, `findings-gate`: the run waits on Pending Gates with the findings in the review node's output, in place of failing. Approving that gate releases nothing further and closes the run.

**`50-spec-to-pr` head.** The run starts at `branch-check` (`{"spec_branch": true}`): on the spec's
`<id>-<slug>` branch it goes on to the freshness check (`refresh`, below) and then `implement`; off it — `main`, the previous spec's branch, no
active spec, detached HEAD — it parks at `branch-gate` (`wait_human`, the gate every commit-role node
needs) and, once approved, `create-branch` asks the commit agent (`checkout`) to `git switch -c` the
branch named for the spec's filename from the current HEAD, carrying every uncommitted change, or to
switch to it if it already exists; then `implement`. Before this (2026-10-03) nothing checked the
branch, and a run launched on `main` committed its phases there.

**`50-spec-to-pr` freshness gate (MUX-166).** Since 2026-11-24 neither road reaches `implement`
directly: `branch-check` and `create-branch` lead to `refresh`, a condition node carrying
`{"branch_behind": {}, "upstream_touches_spec_files": false}` (see [Hooks](hooks.md) for both
types). Fresh → `implement`. Stale or unmeasured → `sync-gate` (`wait_human`; its text carries the
measurement as `${output:refresh}` — behind count, the spec-named files upstream touched, fetch age)
→ `sync` (commit `rebase`: run [`muxcode sync-main`](#muxcode-sync-main) and reply with its output)
→ `refresh` again (cap 3). A sync that does not complete, or whose outcome is unknown, goes to
`sync-conflict` (`wait_human`, `never_auto_approve`, `${output:sync}`), which a person resolves by hand
before approving the re-measure (cap 3).
`loop-check` and `stuck-gate` re-enter the lap through `refresh`, so every phase is measured, and
each evaluation writes a `branch-freshness` lifecycle row. `graph validate` rejects a template in
which a `spawn`, or a `send`/`map` to edit, is reachable from `start` or a loop re-entry without
crossing a freshness check — every template carrying a builtin's name (one that shadows a builtin
included) and any `requires_spec` template, following failure edges too
([Architecture](architecture.md#graph-orchestration-control-plane)).

**`50-spec-to-pr` unproven git steps (MUX-259).** A git step that finishes with nothing proving what it
did has an `unknown` outcome. Each of 50's routes it to a `wait_human` hold marked `never_auto_approve`,
whose message carries the step's own report:

| Step | Parks at | Approving it |
|------|----------|--------------|
| `create-branch` | `create-branch-unverified` | Goes on to `refresh` |
| `sync` | `sync-conflict` | Measures freshness again |
| `commit` | `commit-unverified` | Goes on to `tracker-phase-done`. Not `stuck-gate`, which would run the phase again after a commit that may have landed |
| `push-pr` | `push-pr-unverified` | Goes on to `tracker-pr-opened` |

**The freshness gate in the other builtins (MUX-166 Phase 5, 2026-11-25).** Every builtin that
implements work carries the same check — `refresh`, `sync-gate`, `sync`, `sync-conflict`, both
re-measure edges capped at 3, a failed or unproven sync parking at `sync-conflict` — in front of its
worker:

| Template | Where | What is measured against `origin/main` |
|----------|-------|----------------------------------------|
| `55-defect-backlog-loop` | `activated` → `refresh` → `implement`; `phases-left` re-enters through `refresh`, so every phase and every new defect is measured | `main` itself; its `sync` fast-forwards rather than rebases (see [`muxcode sync-main`](#muxcode-sync-main)) |
| `55-defect-backlog-loop`, PR side | `ci-green` and `no-comments` fail into `pr-refresh` → `pr-fix`, with `pr-sync-gate`, `pr-sync`, `pr-sync-conflict` | The defect's PR branch |
| `57-epic-story-loop` | `tracker-started` → `refresh` → `implement`; `phases-left` re-enters through `refresh`. Its PR side is wired as 55's | The story's own branch, created or adopted — `origin/main` is merged into it when origin has it, and it is rebased only when origin does not (`storyFreshnessNodes`). There is no `sync-gate`: a stale branch goes straight to `sync`, which `run-gate` released, and only a failed sync parks, at `sync-conflict` (`pr-sync-conflict` on the PR side) |
| `60-integration-suite` | `suite-failed` → `refresh` → `fix` | The current branch |
| `80-pr-review-fix`, `90-ci-fix` | `fix-gate` → `refresh` → `fix` | The PR branch |

A sync that rebased a pushed branch needs a force push, so `push-fixes` (80, 90) and `pr-push` (55)
push with `--force-with-lease` in that case. 57 never force-pushes: its syncs merge instead. 60, 80 and 90 hold no active spec, so
`upstream_touches_spec_files` measures the overlap against the files the branch itself changes
since the merge base, and the gate text says "upstream touches files this branch changes". None of
the added nodes sets `timeout_secs`; the sync sends run on the 600 s default.

**`50-spec-to-pr` lap shape.** `implement` → `build` → `test` → `review` → `update-spec` →
`phase-check` → `phase-gate` → `commit` → `loop-check`, with `fix` on any failure edge. `phase-check`
(`{"spec_phase_committable": "commit"}`) reads the active spec through the same predicate as the
commit's `phase-progress` guard: a phase still open after `update-spec` goes straight to `stuck-gate`
(one human prompt: retry or cancel), and `phase-gate` is asked only when the guard will accept the
commit — the guard remains the dispatch-time backstop ([MUX-167](requirements/completed/MUX-167-spec-to-pr-commit-gate-before-phase-check.md)).
The `implement` and `fix` messages tell the worker to verify the phase through the run agent —
`muxcode send run run "bash scripts/test-<feature>.sh" --wait`, never `go test` — and to quote the
counts and the run task id, so `update-spec` can credit a store row. Since 2026-09-24 the predicate is
anchored on HEAD's copy of the spec — a phase is committable when complete in the tree and not at HEAD
([MUX-183](requirements/completed/MUX-183-phase-commit-ready-recredits-shipped-phases.md)) — so a fresh
run or a retry never re-credits a phase already committed; `phase-check`'s detail reads
`N phases complete in the tree, M at HEAD`. The `review` node's outcome comes from the first line of
the reviewer's reply (`<n> must-fix, <n> should-fix, <n> nits`): any must-fix or should-fix routes to
`fix`, which receives the report through `${failure_report}`; a reply without the counts line holds.
Since MUX-267 the line takes a fourth count, `<n> docs-only`, and a review whose findings are all
docs-only goes to plan instead of `fix` — see
[Worker questions, holds and verdicts](#worker-questions-holds-and-verdicts-mux-267).
**Tail**: `loop-check` → `close-spec` (plan `close-spec`, `spec-complete` guard: status `Complete`,
move to `completed/`, `backlog.md`, cross-refs, pointer cleared) → `final-gate` → `push-pr` (commits
the close-out together with any uncommitted work the acceptance worker left, pushes, opens the PR
titled exactly `${spec_title}`). A refused close-out goes to no gate: `close-spec → criteria` (spawn,
cap 2) hands the open items plan reported (`${output:close-spec}`) to the run's worker — it writes
what they need or runs the verification they name through the run agent, commits nothing and ticks
no box — then `close-build` → `close-test` → `close-review` → `close-verify` (plan `verify-spec`,
given the worker's report as `${output:criteria}`) → `close-spec` again, on any `close-verify`
outcome. A `close-build`, `close-test` or `close-review` failure routes back to `criteria` (each
edge cap 2, `${failure_report}`); past a cap the run fails.

**Message placeholders.** A node message is expanded at dispatch (`bus/graph_exec.go`):

| Placeholder | Expands to |
|-------------|------------|
| `${spec}`, `${intent}` | The run's intent as recorded at launch — for a spec run, `<key> <title> — <first open phase>` (`describeSpecIntent`, `bus/intent.go`), so phase nodes know where the run started |
| `${spec_title}` | `${spec}` with its launch-time ` — Phase …` suffix cut (`specTitle`): `<key> <title>`, for whatever names the whole spec. `push-pr` titles the PR with it — `${spec}` carried the phase the run *started* on, so PRs #104 and #105 were titled after their Phase 1 (fixed 2026-10-03) |
| `${current_phase}` | The active spec's lowest-numbered phase with an open box, read fresh from the file at dispatch — a `### Phase N` inside the spec's `## Implementation` section (MUX-130). A Phase 0 can be it. With no open phase it expands to `(no open phase)`, which is why a node naming it should also set `message_no_open_phase` (below) |
| `${completed_phase}` | The last phase complete in the tree and not at HEAD — the phase the commit ships (`phaseCommitReady`) |
| `${committed_phase}` | The phase the run's last phase-progress commit shipped, recorded as the guard passes (`recordCommittedPhase`, `committed-phase.json` in the run's directory) and bound to the commit node's visit. For a stage after the commit — by then `${completed_phase}` no longer names the phase; `50-spec-to-pr`'s `tracker-phase-done` uses it. Expands to `(committed phase unrecorded)` when there is no record for the current visit. A record that cannot be written fails the commit node rather than ship a phase no later stage can name (MUX-256) |
| `${phase_hold}` | Why the run is held, as one sentence (`resolvePhaseHoldText`): the lowest open phase, how many items it has open and their names (the first five), and that an item left open on purpose holds the loop on that phase until it is ticked or moved under `### Deferred`. With no open phase: `No implementation phase has an open item, but N item(s) remain open outside the phases: …` — or, when nothing at all is open, `Nothing in the spec is open.` `50-spec-to-pr`'s `stuck-gate` carries it |
| `${failure_report}` | The latest failure edge's reply, verbatim (`expandFailureReport`) |
| `${output:<node>}` | A named upstream node's reply (`expandNodeOutputRefs`) |
| `${item}` | The current element of a `map` fan-out |
| `${run_id}` | The run's id, stable for its life (MUX-264). A git step names `muxcode graph own-writes ${run_id}` rather than carrying the expanded file list, so a gated step's payload re-derives equal at the send after a commit has changed the list |
| `${tracking_issue}` | The active defect spec's tracking issue as `#<n>`, read from its `**Tracking:**` line at dispatch (`activeDefectIssue`), or `none` when the spec names none. The `55-defect-backlog-loop` issue stages and its tracker notice name their one target with it: `issue=${tracking_issue}` (MUX-256) |
| `${active_story}` | The Jira key the active doc's filename starts with, read at dispatch (`activeStory`, `bus/tracker_grant.go`), or `none` when no doc is active or its name starts with no key. `57-epic-story-loop`'s tracker stages and its tracker notice name their one story with it: `story=${active_story}` (MUX-258) |
| `${active_subtasks}` | The Jira keys in the active doc's `## Tracker` section, comma-joined, read at dispatch (`activeSubtasks`, `bus/tracker_grant.go`), or `none`. Every `57-epic-story-loop` tracker stage names `subtasks=${active_subtasks}`, which puts the keys in the payload the grant check reads: a reused doc that maps a subtask outside the run's grant has the stage refused at the send (MUX-258) |

**Phase-naming messages** ([MUX-130](requirements/completed/MUX-130-spec-phase-parsing-semantics.md)). Three things apply to any message that names a phase — one holding `${current_phase}`, `${completed_phase}` or `${phase_hold}`:

| Rule | Behaviour |
|------|-----------|
| `message_no_open_phase` (node field) | An alternative template. A node whose `message` names `${current_phase}` dispatches this one instead when the active spec was read and no phase in it has an open box (`nodeMessage`). It is chosen **before** any substitution, so the no-phase case gets a sentence of its own rather than `(no open phase)` set where a phase name belongs — on 2026-09-02 a dispatch read "check off … steps of (no open phase)". An unset, unreadable or unresolved spec never triggers the swap. The five builtin nodes naming `${current_phase}` each have one: `implement`, `fix` and `update-spec` in `50-spec-to-pr`, `implement` and `fix` in `55-defect-backlog-loop` |
| Duplicate or out-of-order phase numbers | The message gains a closing line, `Warning: phase number(s) N repeat or are out of order in the spec — phases are read in file order and keyed by number.`, and a `spec-phase-numbers` warn row is logged each time. A warning only: the run is never refused |
| A spec whose phases cannot be scoped | When no `### Phase N` sits inside a `## Implementation` section the spec is read document-wide **for display** and the message gains `SpecPhasesUnscopedWarning` as a sentence of its own. Such a spec is **never commit-ready**: the `phase-progress` guard declines and the `spec_phase_committable` condition fails, both naming the warning as the reason — so a `50-spec-to-pr` run on it parks at the stuck gate until its phases are moved under `## Implementation` |

The `phase-progress` guard's decline carries the same hold sentence, so a declined commit says which phase and which items hold it; on an unscoped spec it says that instead.

A `map` node runs its items **serially on the run's single worker** by default ([MUX-195](requirements/completed/MUX-195-graph-runs-never-reuse-idle-workers.md) Decision 3); `"workers": N` on the node opts into N lanes, each taking the next item when its worker answers, capped by `MUXCODE_SPAWN_MAX_WORKERS` (fewer lanes, not a failure). A negative `workers` fails `graph validate`. Results are recorded in item order whatever the lane count, and the queue is persisted before any worker is seeded, so a daemon restart mid-dispatch neither loses nor double-runs an item.

**Launch warnings.** `muxcode graph run` prints these after `Started run …`, and the run browser shows the same text as a `⚠` notice — one shared function each, so the two surfaces cannot drift. Neither refuses the launch or adds a gate.

| Warning | When | What it means |
|---------|------|---------------|
| `Warning: node "<id>" has a phase-complete guard but the intent names no phase ("Phase N") — the guard will pass through and the commit ships unchecked` — or, for an intent naming Phase 0, `… the intent names Phase 0, which the guard does not check — it passes through and the commit ships unchecked` (`bus.UnscopedPhaseGuardWarning`) | The graph carries a `phase-complete` guard and the intent names no phase, or names Phase 0 | The guard scopes to the phase the intent names. With none it checks nothing, and it passes a named Phase 0 through the same way — Phase 0 is a real phase everywhere else, and this guard still does not check it |
| `Warning: the intent names Phase N but the active spec's lowest open phase is "<title>" — dispatches will name Phase M, while a phase-complete guard checks Phase N` — ending `… passes Phase 0 through unchecked` when N is 0 (`bus.PhaseIdentityWarning`, [MUX-143](requirements/completed/MUX-143-run-carries-two-phase-identities.md)) | The intent names a phase, the active spec has an open phase, and the two differ — whatever the graph | The run carries two phase identities: the intent's, frozen at launch, and the spec's lowest open phase, read fresh at every dispatch. Workers are handed the second; a `phase-complete` guard reads the first. On 2026-09-03 a run labelled Phase 5 handed its worker Phase 2 |

The second also leaves a record, since a run an agent launches has nobody reading the terminal: `CreateGraphRun` logs a `graph-phase-identity-mismatch` warn row naming the run. And when a `phase-complete` guard later **passes** on the intent's phase while the spec's lowest open phase is another, it logs `graph-guard-phase-mismatch` — still a pass (the decision is warn, not refuse), no longer a silent one; for a Phase 0 intent the row says the guard passed it through unchecked rather than claim a check.

| Intent | Warnings at launch |
|--------|--------------------|
| Names no phase | The first only, and only if the graph carries the guard |
| Names Phase N ≥ 1, and the spec agrees | None |
| Names Phase N ≥ 1, and the spec's lowest open phase is another | The second |
| Names Phase 0, and the spec agrees | The first, if the graph carries the guard — agreeing does not make Phase 0 checked |
| Names Phase 0, and the spec's lowest open phase is another | Both, if the graph carries the guard; the run browser shows them together |

No builtin template uses the `phase-complete` guard — `50-spec-to-pr` commits under `phase-progress`, which reads HEAD, not the intent — so the guard half matters to a user or project template that sets it.

```bash
# Start a run from a built-in template, with intent interpolated into node messages
muxcode graph run 50-spec-to-pr "implement PBP1-4915"

# Omit the intent and it is derived from the branch's spec
muxcode graph run 50-spec-to-pr

# Work the defect backlog with no approval prompts — typed by the user, never by an agent
muxcode graph run 55-defect-backlog-loop --auto-approve

# Work an epic's assigned stories the same way — the intent is the epic's Jira key
muxcode graph run 57-epic-story-loop --auto-approve PBP1-5337

# Run a custom definition — --file must be the first argument after `run`,
# since a bare first arg is read as a template name
muxcode graph run --file my-dag.json "implement PBP1-4915"

# Watch it progress (Dracula-colored node grid), or script against it
muxcode graph status <run-id>
muxcode graph status --json <run-id>

# Validate before running — catches undefined refs, unreachable nodes, uncapped cycles
muxcode graph validate my-dag.json

# Release a human gate, or abandon the run
muxcode graph approve <run-id> await-review
muxcode graph cancel <run-id>

# Answer a worker's question at a decision gate or decision hold (MUX-267)
muxcode graph approve <run-id> decision-gate --answer "Keep the default at 300 s"
muxcode graph approve <run-id> decision-gate --answer-file /tmp/answer.md

# Send a node held on an unverified result back to work instead of accepting it
muxcode graph approve <run-id> implement --redo

# Re-run from a failed node without redoing completed upstream work
muxcode graph retry <run-id> --from test

# Interactive surfaces (MUX-031)
muxcode graph ui                          # run browser; Enter opens a run's DAG, then a node
muxcode graph ui <run-id>                 # straight into one run's DAG view
muxcode graph ui --templates              # pick a template, validated before it starts a run
muxcode graph ui --gates                  # every wait_human gate awaiting approval
muxcode graph ui --prompt                 # the Prompt surface (MUX-109)

# Scriptable single frames — no terminal required, stable width for diffing
muxcode graph ui --render-once --width 100 <run-id>
muxcode graph ui --render-once --width 60 --height 11 <run-id>   # a pane too short for the graph
muxcode graph ui --gates --render-once
```

`--render-once` takes `--height N` beside `--width N` ([MUX-210](requirements/completed/MUX-210-graph-tui-script-narrow-pane-flat-fallback-and-failed-first-order-fail.md)), so a script can render a pane too short for a graph and see the flat fallback. Without it the terminal's own height is read.

| `--height` given with | Result |
|-----------------------|--------|
| `--render-once`, the run list or a run's DAG | The frame is rendered at that height |
| `--prompt` or `--gates` | Error: it applies to the run list and DAG frames only |
| No `--render-once` | The same error |
| Zero, a negative number or a non-number | Error: invalid `--height` |

#### Node time limits

A `send` node runs on a clock — its `timeout_secs` when set, else the **600 s** default — and ends
on the agent's reply or on expiry (`task-timeout`, node failure "task expired"). A `spawn` or `map`
node has no clock unless it sets one, and ends on its worker's reply. `timeout_secs` is checked only
while a node is running — a `send`, `spawn` or `map` — so it also bounds a spawn that sets it
("node timeout"). A `wait_human` or `wait_event` node never reads it and can wait indefinitely;
`condition` and `join` complete at dispatch.

Builtin nodes that are not on the default (every `send` node not listed runs on 600 s):

| Template | Node | Type | Cap | Ends on |
|----------|------|------|-----|---------|
| `50-spec-to-pr` | `implement`, `fix`, `criteria` | spawn | none | worker reply |
| `55-defect-backlog-loop` | `implement`, `fix`, `criteria`, `pr-fix` | spawn | none | worker reply |
| `55-defect-backlog-loop` | `ci-watch` | send (watch) | 3600 s | reply or expiry |
| `57-epic-story-loop` | `implement`, `fix`, `criteria`, `pr-fix` | spawn | none | worker reply |
| `57-epic-story-loop` | `ci-watch` | send (watch) | 3600 s | reply or expiry |
| `60-integration-suite` | `suite` | send (run) | 5400 s | reply or expiry |
| `60-integration-suite` | `fix` | spawn | none | worker reply |
| `80-pr-review-fix` | `fix` | spawn | none | worker reply |
| `90-ci-fix` | `fix` | spawn | none | worker reply |
| `110-pr-merge` | `ci-watch` | send (watch) | 3600 s | reply or expiry |
| every other `send` node in every builtin | — | send | 600 s default | reply or expiry |

Known to sit on the default where the work may outrun it: `120-deploy-verify`'s `deploy`
(`deploy:deploy`) and `watch` (`watch:watch`) — a long CDK deploy or log tail can exceed 600 s.
Documented, not changed.

**Authoring rule.** A `send` is a bounded delegation. Set `timeout_secs` for bounded work that is
long (a full integration suite, a CI wait). Open-ended agent work — a fix that runs its own
build→test→review rounds — is a `spawn`. See
[Architecture](architecture.md#node-time-limits) for the mechanism and the 2026-09-09 incident
([MUX-162](requirements/completed/MUX-162-pr-review-fix-node-600s-send-cap.md)).

#### A node waiting on another run's request

Two graph requests to the same role and action cannot be in flight at once — every dispatch is sent
as `daemon`, and the [in-flight dedup](#muxcode-send) refuses the second. A `send` node whose
dispatch is refused that way stays `ready` — `graph status` shows it as an ordinary ready node; the
reason is in the lifecycle log and the node's `deferred_on` field — and it does not borrow the other
request's reply (MUX-170).

| Situation | What you see |
|-----------|--------------|
| Another run, or another node of the same run, has the request open | `graph-dispatch-deferred`: `<node>: waiting for in-flight <id> daemon→<role>:<action>`, once per blocking request. The node dispatches on the tick after the blocker is answered or expires |
| The wait outlasts the node's time limit (above), counted from when the hold began | The node fails: `timed out after <n>s deferred behind in-flight <id> …, another run's or node's request` — also when the blocker clears just after the deadline |
| The open request is this node's own (loop re-entry, retry) | No row; the node adopts it and completes on its reply |
| The open request is another agent's, not a graph's | No wait: the dispatch is delivered beside it, and the role may do the work twice |

See [Architecture](architecture.md#graph-orchestration-control-plane) for the mechanism.

**Adoption is by ownership** (MUX-170): every dispatch is sent as `daemon`, so a dispatch the bus suppresses as a duplicate adopts the in-flight task only when the task's `GraphRun`/`GraphNode` (copied from the dispatch by `CreateTask`) are this run's and node's; another run's or node's task, or one carrying neither, holds the node `ready` with one `graph-dispatch-deferred` row per blocking task (`deferBehindForeignDispatch`), bounded by the node's timeout from the hold's start (`DeferredSince`, checked before any send, so a blocker clearing late still fails the node) with a failure naming the blocker, where adopting it completed the node on a reply to a request it never sent.

#### Worker questions, holds and verdicts (MUX-267)

A spawn worker can ask the user a question, and a person releasing a hold can answer it or send the
node back. Mechanism and template roads: [Architecture](architecture.md#a-worker-can-ask-mux-267).

**`graph approve` flags.**

| Call | Result |
|------|--------|
| `approve <run> <node>` on a decision gate or decision hold | Refused: `this is a decision: give the answer` (`ErrAnswerRequired`), naming the command with `--answer` |
| `approve <run> <node> --answer "<text>"` or `--answer-file <path>` on one | The answer is audited (`graph-gate-answered`), recorded in the active spec by plan where the template has a recording node, and the asking node is dispatched again with it. A file is read whole, so a multi-line answer survives the shell; an empty answer is an error |
| `--answer` on a gate or hold that asks no question | Refused: `--answer applies to a decision gate or hold, or with --redo` |
| `approve <run> <node> --redo` on an unverified hold | The held node is dispatched again instead of accepted (`graph-unverified-redo`). With `--answer`, the text reaches the worker with its task |
| `--redo` on anything not held on an unverified result | Refused, naming the node |
| `approve <run> <node>` on an unverified hold | Accepts the node's result, as before: the run takes the success edge |
| `approve <run> <node>` on a verdict-conflict hold | Confirms the first verdict stands; the run dispatches again |

The gate-authority check and the `graph-gate-approved` audit row apply to every one of these.
Auto-approval never answers a decision.

**Outcomes a worker's reply can record.**

| Last line of a spawn worker's reply | Outcome |
|-------------------------------------|---------|
| `EXIT=0` | `success` |
| `EXIT=<non-zero>` | `failure` |
| `NEEDS-DECISION`, alone on the line, with no `EXIT` token in the reply | `needs-decision` — routed to the template's decision gate, or held where no edge for it is live; never success, never a failed run |
| Both `NEEDS-DECISION` and an `EXIT` token | A contradiction: `unknown`, held |
| Neither | `unknown`, held |

**Review count line.** `<n> must-fix, <n> should-fix, <n> nits, <n> docs-only`. The fourth count is
the number of must-fix and should-fix findings only a change under `docs/` can clear; a line without
it reads as zero.

| Counts | Review node records |
|--------|---------------------|
| No must-fix and no should-fix | `success` |
| docs-only > 0 and docs-only ≥ must-fix + should-fix, on a node with a `docs-only` edge | `docs-only` — the findings go to plan (`docs-fix`), then review runs again |
| The same counts on a review node with no `docs-only` edge | `failure`, as before |
| Any other must-fix or should-fix | `failure` |

#### Graph runtime notes

- **What edit is told**: `graph-approval` when a `wait_human` gate needs releasing, `graph-complete` when a run completes, and `graph-failed` when a run fails — one request naming the run, its template, the node and the reason, with `muxcode graph status <run>` and `muxcode graph retry <run> --from <node>`, plus a wake (`notifyRunFailed`, `bus/graph_exec.go`, since 2026-12-04; before it a failed run wrote only a lifecycle row, and one sat unnoticed for 30 minutes). See [Architecture](architecture.md#graph-orchestration-control-plane).
- The daemon executes edges as ordinary bus messages, so profiles, receipts, scrub and watchdogs still apply. The review-route check is `validateReviewRoutes` (MUX-239).
- **Runtime backstop**: a dispatch carries its run and node id (`Message.GraphRun`/`GraphNode`) and `CheckCommitAuthorityForMessage` reads the **raw** sender, so a git-mutating `daemon` send is judged on the upstream `wait_human` gate's recorded approval; with no provenance, an unreadable run or a hand-forged marker it is refused and logged `commit-authority-refused` — the backstop fails closed, because absence of evidence that a human approved is not evidence of approval. The daemon→edit normalization itself is untouched, so replies still reach edit and non-git daemon sends are unaffected.
- **Delegated cancel**: when the gate authority names the cancelling agent, `graph cancel` files `graphs/<run>/cancel-request.json` (`ErrCancelDelegated`, `graph-cancel-delegated`, exit 0 "Cancel requested"); the daemon's graph tick (`ProcessCancelRequests`, `bus/cancel_request.go`) consumes it and cancels as that agent only if its **sealed** list names it; a request naming the user, the daemon or an unknown actor is refused (`graph-cancel-refused`).
- **Workers**: `CheckGraphNodeAuthority` (`bus/graph_authority.go`, at `Send`) refuses a spawn's request to any role:action its still-running run holds as a send node, while peers the run does not own (run, plan, research) stay reachable. A graph spawn worker is persistent — it answers, then idles at its prompt until the next iteration re-seeds it, and `muxcode spawn list|status` show it as `parked` (`SpawnDisplayStatus`); it is not stuck, and `graph cancel` is how work is stopped. Executor redrives skip a busy pane (`graphAgentIdleFn`) — an un-receipted dispatch to a working agent whose listener died was redriven into its running turn twice.
- **`55-defect-backlog-loop`**: the defects one run starts are capped by `max_iterations_from_backlog` on `activated → issue-started` (the ranked row count of the `Defects — prioritized` table at run creation, `BacklogDefectCount`), which every started defect crosses once; its two loop edges, `merge → select` and `merge-unverified → select`, reset every inner loop; its phase loop by `max_iterations_from_active_spec` (the phase count of the spec active when the edge fires — `edgeIterationLimits`; never frozen, since each defect's spec differs). Its nodes never use `${spec}`/`${spec_title}`, which freeze the launch text. The `implement`/`fix` workers verify through the run agent (the phase's `scripts/test-*.sh`), never `go test` — the graph's test node owns the suite. Time limits: see [Node time limits](#node-time-limits) (`nodeTimeoutSecs`, 600 s default).
- **`57-epic-story-loop`**: its loop edge, `tracker-done → select`, is three edges — one per outcome, since the stage is advisory — each resetting every inner loop. The 30-story budget (`storyBudget`) is not on them but on `selected → branch-lookup`, the one edge every started story crosses exactly once and nothing resets; a cap on the return edges gave each outcome its own count and missed the first story. They carry a cap only because a resetting edge must have one. Its phase loop is capped as 55's is. `requires_jira_intent` (a graph field) refuses a launch whose intent is not exactly one Jira key, before any run is created.

#### Branch-derived intent

`muxcode graph run <template>` with **no intent** derives one from the branch. A branch whose
leading path segment starts with a tracking key — `MUX-138-github-versioning-releases`, bare
`MUX-138`, or `feature/MUX-138-slug` — resolves to that spec and builds the intent from it: the
key, the spec's H1 title, and the first phase heading that still has open checkboxes. The key must
*lead* its segment, so a slug that merely mentions another spec (`fix-MUX-12-typo`) never resolves
to it.

Specs resolve by key across three directories in order — **`drafts/` → `backlog/` → `completed/`**
— work in flight beating planned beating shipped.

The active-spec pointer is handled explicitly, because deriving an intent is also a decision about
what the run is *about*:

| Pointer state | What happens |
|---------------|--------------|
| Unset | Set to the branch's spec; the CLI prints `Active spec set: <path>` |
| Already the branch's spec | Used as-is, nothing written |
| Names a **different** spec | **Refused** — `ErrActiveSpecMismatch`, exit 1. Pass an explicit intent, or run `muxcode spec set` first |
| Branch names no spec | Old behaviour — empty intent, with the reason on stderr as a warning |

The refusal exists because silently repointing the active spec would change what a later
`update-spec` writes to and what the close-spec guard evaluates, on nothing more than a branch
name. Switching is a decision the user makes, not a side effect of launching a run.

In the graph launcher (`muxcode graph ui --templates`), a branch that names a spec turns the
free-text intent prompt into a **confirm frame** showing the branch, the spec, the derived intent,
and the active-spec consequence:

| Key | Action |
|-----|--------|
| `Enter` / `y` | Confirm and start the run |
| `e` | Edit the derived intent as free text first |
| `n` / `q` / `Esc` | Cancel |

The frame **re-checks both the branch and the pointer at the keypress**, not just when it was
drawn — between rendering a confirm and pressing a key, a checkout or a `spec set` elsewhere can
make the frame describe a world that no longer exists. When the branch names no spec, the ordinary
free-text prompt appears and states the reason it could not derive one.

Keys in the interactive views: `j`/`k` move, `Enter` descends, `q` goes back (quits from the
top level), `R` forces a refresh, and `a` / `c` / `r` approve a gate, cancel the run, or retry
from the selected node — each behind a confirm prompt.

In a **running** run's DAG the cursor follows the active node by itself, so the view tracks progress
without keypresses. Moving the selection by hand pauses that, and it re-arms only once the node you
parked on finishes — and only if it was still live when you parked, so inspecting an already-settled
node holds the cursor there indefinitely. A run that is no longer running never moves the cursor,
which keeps post-mortem browsing stable.

`Tab` cycles the four top-level surfaces in place — **Prompt → Launch Graph → Graph Runs → Pending
Gates** — and `Shift-Tab` cycles back, so switching modes never means leaving the view you are in.
The flags above differ only in where the cycle starts. (The popups and menu entries this originally
described were retired when the control pane arrived; `muxcode graph ui` remains for ad-hoc use.)
A tab bar
in the header shows the active surface; drill-ins (DAG, node detail, intent prompt) and open
confirm prompts leave `Tab` inert, so it can never yank you out of a half-answered prompt. Each
surface remembers its own selection across a cycle, restored by item id rather than row index, so
a list that changed underneath falls back to the first row instead of pointing at the wrong thing.

Three details worth knowing:

- **`--templates` has no `--render-once` form** and exits non-zero if you combine them; the
  launcher is interactive by definition. `--gates --render-once` *is* supported.
- **Approving from the TUI is the human approval the gate exists to collect.** It calls the same
  `bus.ApproveGraphGate` the `approve` subcommand does — there is no bus-message path into it, so
  no agent can reach it. A confirm that would release a git or Atlassian mutation says so
  explicitly before it accepts the keypress.
- **Views re-read the run store on a 2s tick** and hold no daemon connection, so a graph TUI left
  open costs nothing and survives a daemon restart.

**Templates** resolve `project > user > builtin`, the same precedence as agent files:
`.muxcode/graphs/<name>.json` > `~/.config/muxcode/graphs/<name>.json` > built-in.

**Run `muxcode graph list` for the built-in set** — it prints each name with its description, and
is the authority. This page deliberately does not enumerate them: the list changed three times in
one afternoon (2026-08-27) and went stale within minutes on each occasion, twice while being
actively maintained. A hand-copied set is a standing liability, and the command that answers the
question correctly already exists.

Broadly they follow a story's life — derive a spec from the branch, implement it, review, commit and
PR, address the PR's review comments or failing CI, merge, deploy — with a defect-to-spec entry, a
loop that works the backlog's defects one after another and one that works an epic's stories, a rebase-onto-main step, the integration suite and `30-build-test-review`, the build/test/review
subgraph the others compose. Every builtin is pinned by `TestBuiltinGraphTemplatesValidate`, so one
violating the gate rule fails the suite rather than shipping. Since 2026-09-24 every builtin carries
a workflow-stage prefix in tens — `10-story-to-spec`, `15-story-to-pr`, `20-defect-to-spec`, `30-build-test-review`,
`40-sync-main`, `50-spec-to-pr`, `55-defect-backlog-loop`, `57-epic-story-loop`, `60-integration-suite`,
`70-pr-local-review`, `80-pr-review-fix`,
`90-ci-fix`, `100-docs-sync`, `110-pr-merge`, `120-deploy-verify` — and listings sort by stage
number, then name, unnumbered names last (`graphTemplateLess`, `bus/graph.go`), so they read
top-down as the workflow and a stage can be inserted without renumbering. The launcher typeahead
matches with or without the number (`50` and `spec` both land on `50-spec-to-pr`). A retired name
(`build-test-review`, `spec-to-pr`, `story-to-spec`, `pr-local-review`, `update-spec-docs`,
`deploy-verify`, the earlier `req-code-pr` and `story-lifecycle`, and `commit-pr-review-loop`,
removed the same day) fails loudly naming its successor (`renamedGraphTemplates`, `bus/graph.go`)
rather than resolving as an alias, which would keep the old name in circulation; the single-digit
names the templates carried for part of that afternoon were never released and have no aliases.

**Sentinel conditions use `output_token`** (2026-11-27). Every builtin condition node that reads a
reply for a literal token — `on-main`, `activated`, `ci-green`, `pr-exists`, `suite-failed`,
`no-comments`, `still-clear` — carries `{"output_token": "<TOKEN>"}`, not `output_contains`: the
token must appear as a whole word in an occurrence the preceding word does not negate (`not`, `no`,
`never`, `without`, …; see [Hooks](hooks.md#condition-types)). `output_contains` is a substring test
and stays one for chain configs. On 2026-11-27 watch reported a red PR as "CI RED (not CI-GREEN)",
the `55-defect-backlog-loop`'s `ci-green` passed on the substring and `merge` was dispatched; the
commit agent declining was the only stop. The shared `ci-watch` request (`ciWatchNodeJSON`) now also
tells watch to reply `CI-RED` on anything but a full pass and never to write the green token at all,
not even negated. A project or user template that names a sentinel should use `output_token` too.

**`15-story-to-pr <branch>` shape** (2026-12-10). The intent is the story's branch name, e.g.
`muxcode graph run 15-story-to-pr PROJ-123-some-slug`. `prepare-gate` (`wait_human`) → `prepare`
(commit, `checkout`: `git switch main`, `git pull --rebase origin main`, then switch to the branch,
created from `main` when it exists neither locally nor on origin; uncommitted changes or a rebase
conflict abort the rebase, change nothing else and fail the node; no commit, no push) → `read-story`
(plan, `story-read`, the action `10-story-to-spec`'s `derive` uses: the story whose key starts the branch name, reported in full) → `draft` (plan,
`update-docs`: the requirements doc at `docs/requirements/drafts/<branch>.md`, named exactly after
the branch so `50-spec-to-pr`'s branch check matches it, updated rather than overwritten if it
exists, then `muxcode spec set`; commits nothing) → `tracker-resolve` (plan, `story-read`) →
`tracker-consent` (the run's [tracker consent](#tracker-consent-and-the-run-level-grant), in place
of the earlier `sync-gate` since MUX-256) → `sync-story` (plan, `jira-write`: the story's
description brought in line with the doc; it reaches `start-pr` on success, failure and unknown) →
`start-pr` (a `graph` node starting `50-spec-to-pr`). The run completes on that hand-off; the child
run carries the implementation, its own gates and the PR, and passes its own `tracker-consent` on
the parent's grant because it works the same story.

**`80-pr-review-fix` shape** (2026-09-24). `find-pr` (commit, `pr-read`: `PR-CONFIRMED` or
`NO-PR-FOUND`, a completed lookup is `EXIT=0` either way) → `pr-exists` → `read-comments` (every
unresolved actionable review comment with id, `file:line` and the ask; `NO-ACTIONABLE-COMMENTS` ends
the run) → `fix-gate` (`wait_human`) → `refresh` (the freshness check, since 2026-11-25; a stale PR
branch parks at `sync-gate`) → `fix` (edit spawn, fed `${output:read-comments}` and
`${failure_report}`; fixes or declines each comment with a reason, commits nothing) → `build` →
`test` → `review` → `push-fixes` (commit and push, reports the sha) → `reply` (commit, `comment`: one
reply per comment citing the sha or the decline reason, from `${output:push-fixes}` and
`${output:fix}`). Build, test and review failures loop to `fix`, capped at 3. The fix worker carries
earlier iterations forward in its report because `reply` reads only the latest. It replaces
`commit-pr-review-loop`, whose arc it splits with `50-spec-to-pr`: that template opens the PR, this
one answers its review. `70-pr-local-review` gained `review -[failure]-> restore` the same day, so a review with findings still restores the
branch instead of leaving the checkout on the PR's head.

**The five added 2026-09-24**, each opening read-only and gating before its first mutation:
`20-defect-to-spec` — a run node gathers read-only evidence for the defect given as `${intent}`
(lifecycle log, `diagnose --all`, named logs and panes), plan drafts a backlog spec and its
`backlog.md` row grounded in `${output:evidence}` — told **not** to search for or create its GitHub
issue, since the gated node below does that — then a gate, `issue` (plan, `issue-write`: find an
existing issue by `<id> in:title` or `gh issue create --label type:defect`, then add the spec's
`**Tracking:**` line; a failed `gh` is reported verbatim and still `EXIT=0`, leaving the spec
unlinked), and `commit-spec` (commit, no push) staging the spec with its Tracking line and its row.
The issue node precedes the commit since the PR #99 review so the committed spec already carries its
link; before it, the commit role filed the issue after the commit. `40-sync-main` — gate first, then the commit role fetches
and rebases onto `origin/main` (a conflict is `rebase --abort` and `EXIT=1`, never self-resolved),
build, test, and `push --force-with-lease`; any failure withholds the push. `60-integration-suite`
— the run agent runs `bash scripts/test-all.sh` (a serial runner over `scripts/test-*.sh`; live-session
scripts are skipped unless `MUXCODE_TEST_LIVE=1`), a failure goes through the freshness check
(`refresh`, since 2026-11-25) to a fix spawn carrying
`${failure_report}`, then build and the suite again, capped at 3. `90-ci-fix` — `find-pr`, then
`read-ci` (`CI-GREEN` ends the run; `CI-PENDING` stops with `EXIT=1`), `fix-gate`, the freshness
check (`refresh`, since 2026-11-25), a fix spawn fed
`${output:read-ci}` and `${failure_report}`, the build/test/review loop capped at 3, then
`push-fixes`. `110-pr-merge` — `find-pr` → `pr-exists` → `read-comments` → `no-comments` (the
review read shared with `80-pr-review-fix`, below) **before** `ci-watch` (the watch role on
`gh pr checks --watch`, `CI-GREEN`), `spec-closed` (`spec_closed_out`; a spec still in `drafts/`
parks at the `wait_human` gate `spec-gate`, MUX-252), `merge-gate` → `recheck-comments` → `still-clear` → `merge`
(`gh pr merge`, branch deleted, `main` pulled), then `tracker-merged` (plan `jira-write`: the story
to Done with a comment naming the merged PR, a comment on the epic, and the GitHub issue closed
unless the merge closed it). Until MUX-256 that node was `tracker`, released by `merge-gate`; it now
rides on the run's [tracker consent](#tracker-consent-and-the-run-level-grant), taken at the head of
the run (`tracker-resolve` → `tracker-consent` → `find-pr`), and `merge-gate` and `spec-gate`
release the merge alone. The read runs first because it takes seconds and a CI watch takes minutes. Any
unresolved actionable comment routes `no-comments`' failure edge to `open-comments`, a terminal
`wait_human` hold with no outgoing edge: its text says **NOT MERGING**, lists
`${output:read-comments}` and points to `80-pr-review-fix`; approving it only acknowledges and ends
the run. `merge-gate` is reached only on `NO-ACTIONABLE-COMMENTS` and says what it rests on — *"CI is
green and the PR had no unresolved review comments when read"* — and that the review is read again
right before the merge. Added 2026-09-28
([MUX-187](requirements/completed/MUX-187-pr-merge-merges-over-unresolved-review-comments.md)) after a
run merged PR #89 over six unanswered Copilot comments on a gate that showed CI only.

**The re-read after approval** (PR #96 review fix). The first read can be minutes or hours old by the
time `merge-gate` is approved — CI ran in between, and the gate waits on a person. So approval
dispatches `recheck-comments`, the same shared read under a second id, and only `still-clear`
(`NO-ACTIONABLE-COMMENTS` again) reaches `merge`. A comment or `CHANGES_REQUESTED` review that
arrived meanwhile routes to `new-comments`, a second terminal **NOT MERGING** hold that lists
`${output:recheck-comments}` — its own hold, because `open-comments` interpolates the first read,
which was clean. Pinned by `TestPRMergeRechecksReviewBeforeMerge` (`graph_exec_test.go`) and
`TestPRMergeTemplate`, which also asserts the two reads carry the identical message.

**The shared review read** (`prReviewReadMessage`, `NoActionableCommentsToken`, and the
`prReviewReadNodes(readID, clearID)` generator that `prReviewReadNodesJSON` and `110-pr-merge`'s
recheck are built from, `bus/graph_templates.go`) is one definition spliced into both templates, and
`TestPRReviewFixQuestionNodesDeclareExitConvention` fails if their `read-comments` messages drift, so
"actionable" cannot mean one thing to the template that merges and another to the one that fixes.
Actionable: every unresolved comment, Copilot or human, listed with id, `file:line` and the ask; a
`CHANGES_REQUESTED` review with no inline comments (listed by review id and reviewer); and an
unresolved thread marked **outdated** — its lines moved, not necessarily its fix — unless the current
code demonstrably makes the requested change or makes it inapplicable, which the reply must say.
Not actionable: resolved threads, and bot summaries or chatter that ask for no change.

**`55-defect-backlog-loop` shape.** Works the `### Defects` table of
`docs/requirements/backlog/backlog.md` one defect per lap, on `main`'s working tree, with one human
gate per defect.

**A defect found during a run is fixed in that run** (the user's rule, 2026-12-04): it is fixed in
the change the run is shipping and recorded in the active spec, not filed as a new spec — the
loop works through existing defects and must not grow the backlog.

| Stage | Nodes | Notes |
|-------|-------|-------|
| Consent | `tracker-consent` (`wait_human`, `tracker_consent`, `tracker_scope: defect-issues`) | The run's start node since MUX-256. One approval covers every issue comment the loop makes; each write goes only to the active defect spec's tracking issue. Touches no Jira and releases no commit. On an `--auto-approve` run the daemon releases it and that launch is the consent — see [Tracker consent](#tracker-consent-and-the-run-level-grant) |
| Issue stages | `issue-started` (after `activated`, before `refresh`), `issue-pr-opened` (after `ship`, before `ci-watch`) | Plan `issue-write`: a comment on the active defect's tracking issue that work started, and one with the PR link. Each names its target as `issue=${tracking_issue}`. A spec with no `**Tracking:**` line has no issue to write to, so the stage is skipped as untracked and plan is not asked. Both route onward on success, failure and unknown. There is no merged stage: the PR's `Closes #<issue>` line closes the issue on merge |
| Preflight | `preflight` (commit, `pr-read`) → `on-main` | `ON-MAIN` goes to `select`; otherwise `main-gate` → `to-main` (switch to `main`, pull) → `select` |
| Select | `select` (plan, `defect-select`) → `activated` | Resumes an `In Progress` defect spec already in `drafts/`; else takes the best-ranked row whose spec is in `backlog/`, not Parked, dependencies done — moves it to `drafts/`, sets `In Progress`, `muxcode spec set`. Replies `DEFECT-ACTIVATED` or `NO-DEFECTS-REMAINING` |
| Finish | `finish` (plan, `defect-loop-done`) | Reached when nothing was activated: `NO-DEFECTS-REMAINING` confirmed exits zero and the run completes; any other report exits non-zero and the run fails |
| Phase loop | `implement` (spawn) → `build` → `test` → `review` → `update-spec` (plan `verify-spec`) → `phases-left` | Nothing is committed. Failures route to `fix` → `build` (cap 10 per defect); `update-spec` verifies the phase the worker's report covers, not whichever phase is open, and reaches `phases-left` on success, failure **and** unknown — plan's verdict never decides phase routing; `phases-left` (`spec_phases_remaining`, read from the spec file — no reply token) → `implement` (`max_iterations_from_active_spec` — the active defect spec's phase count, read as the edge fires). There is no per-phase gate: a phase that never completes repeats until that cap is exhausted, then the run fails |
| Close-out | `close-spec` (plan, `spec-complete` guard) | Status `Complete`, move to `completed/`, remove the Defects and In progress rows, renumber ranks, re-point the active spec. A refusal goes to no gate: `close-spec → criteria` (spawn, cap 2 per defect) hands the open items plan reported (`${output:close-spec}`) to the run's worker, which writes what they need or runs the verification they name through the run agent — committing nothing and ticking no box — then `criteria → build` → `test` → `review` → `update-spec` → `phases-left` → `close-spec` again. A refusal past the cap fails the run |
| Ship | `ship-gate` → `ship` (commit) | The one gate per defect. Branch `<id>-<slug>` carrying the tree, commit, rebase onto `origin/main` (a conflict aborts, never self-resolved), push, PR titled `<id> <spec title>` with `Closes #<issue>` from the spec's Tracking line; a failure or an unknown outcome parks at `ship-stuck-gate` (retry, cap 2) |
| PR | `ci-watch` → `ci-green` → `read-comments` → `no-comments` | `ci-watch` is shared with `110-pr-merge` (`ciWatchNodeJSON`), the review read with `80-pr-review-fix`. Red CI or an actionable comment goes to `pr-fix` (spawn) → `pr-build` → `pr-test` → `pr-review` → `pr-push` → `pr-reply` → `ci-watch` (caps 4 and 3) |
| Merge | `merge` (commit) → `select` | `gh pr merge`, branch deleted, `main` pulled, then the next defect |

**The defect budget** is `max_iterations_from_backlog` on `activated → issue-started`: every started
defect crosses that edge once and nothing resets it, so one run starts at most as many defects as the
backlog ranked at its creation, whichever road each merge took (the same shape as 57's cap on
`selected → branch-lookup`).

`merge → select` and `merge-unverified → select` reset every inner loop edge, so each defect starts
with full loop budgets. Both carry `clears_outputs: ["criteria"]`, so the acceptance worker's report
from one defect is not handed to the next defect's `update-spec`. Each also has a
`max_iterations_from_backlog` of its own, because an edge that resets must be capped; those two counts
are separate and are not the defect budget. Unlike `110-pr-merge` there is no second gate or re-read before the
merge: `ship-gate` is approved before the PR exists and covers the unattended ship, PR fixes and
merge for that one defect.

Launched by the user with `--auto-approve`, the run asks for none of those approvals: the daemon
releases `ship-gate` and the run's other gates itself, and only the resolve-by-hand holds still wait for
a person, every one `never_auto_approve` (next section). Each message carries the step's own report:

| Hold | Parks on | Approving it |
|------|----------|--------------|
| `sync-conflict`, `pr-sync-conflict` | A sync that failed, or whose outcome is unknown | Measures freshness again |
| `ship-stuck-gate` | A ship that failed, or whose outcome is unknown | Retries `ship`, which switches to an existing branch, skips an empty commit and reports an existing PR |
| `to-main-unverified`, `pr-push-unverified` | That step's unknown outcome only; its failure fails the run | Goes on to `select`, `pr-reply` |
| `merge-unverified` | `merge`'s unknown outcome only; its failure fails the run | Goes on to `select`, with the resets and cleared outputs of `merge → select`, under the same defect budget. It does not retry the merge: check that the PR merged and the checkout is on `main` first |

Until MUX-259 (2026-12-17) an unknown outcome here took an unverified hold, which the daemon released
onto the success road.

**`57-epic-story-loop` shape.** Works the stories of one epic that are assigned to the current user
and not Done, one per lap, from story to merged PR
([MUX-258](requirements/completed/MUX-258-epic-story-loop.md)). It is 55 with the defect selection
replaced by story selection and the issue comments by Jira stages:
`muxcode graph run 57-epic-story-loop [--auto-approve] <EPIC-KEY>`.

Every story runs unattended (user request, 2026-12-16). A run asks for two approvals, both at its
start: `tracker-consent` for the tracker writes, then `run-gate` for all of the loop's git work. The
loop edge re-enters at `select`, so neither is asked again. `--auto-approve` gives those two as well.
After that only resolve-by-hand holds park, every one `never_auto_approve`:

| Hold | Parks on | Approving it |
|------|----------|--------------|
| `sync-conflict`, `pr-sync-conflict` | A sync that failed, or whose outcome is unknown | Measures freshness again |
| `ship-stuck-gate`, `merge-stuck-gate` | A ship or merge that failed, or whose outcome is unknown | Retries the step |
| `to-main-unverified`, `adopt-branch-unverified`, `create-branch-unverified`, `pr-push-unverified` | That step's unknown outcome only; its failure fails the run | Goes on to the next step (`select`, `draft`, `draft`, `pr-reply`) |

An unknown outcome is a step that finished with nothing proving what it did. With no edge of its own
it would become an unverified hold, which `--auto-approve` releases onto the success road — past a
push or branch switch nobody saw succeed (`unverifiedStepGate`, `unverifiedStepEdges`).

| Stage | Nodes | Notes |
|-------|-------|-------|
| Resolve | `tracker-resolve` (plan, `story-read`) → `tracked` → `tracker-consent` | Replies `TRACKED epic=<key> stories=<keys> subtasks=<keys>`; one approval covers every tracker write of the run. A failed resolve has no onward edge, so the run fails; a reply without `TRACKED` goes to `resolve-failed`, which fails it with the reason. Neither can read as "no stories remaining" |
| Run approval | `run-gate` | One approval releases all of the loop's git work for the whole run: the switch to `main`, adopting or creating each story's branch, syncs, commits, pushes, PRs, fixes and merges. A tracker consent releases no commit-agent work, so the two stay separate |
| Preflight | `preflight` (commit, `pr-read`) → `on-main` → `to-main` when not on `main` | Fetches origin. Any uncommitted or untracked file that is not the run's own fails a fresh launch here, on `main` or not; `to-main` checks again before it switches. Nothing is ever stashed. On a retry the failure parks at `tree-gate` instead (below) |
| Select | `select` (plan, `story-select`) → `selected` | An In Progress story first, then board rank. Skips a story that is Done, has a doc in `completed/`, has an open blocker, belongs to another repo or to several, or has more than one branch. Clears the active spec and writes nothing else. Replies `STORY-SELECTED <key> <summary>`, with `STORY-HAS-BRANCH <branch>` when one exists, or `NO-STORIES-REMAINING` |
| Finish | `finish` (plan, `story-loop-done`) | `NO-STORIES-REMAINING`, naming each skipped story and why, completes the run; any other report fails it |
| Adopt | `branch-lookup` (commit, `pr-read`) → `has-branch` → `adopt-branch` (commit, `checkout`) | Confirms the branch exists, locally or on origin, reporting each copy's tip sha (words the request does not hold, so the reply cannot read as an echo of it), then switches to it from a clean tree. A local branch behind origin's copy is fast-forwarded; one that has diverged from it fails the run with nothing more changed, for a person to reconcile. No branch goes to `create-branch`; a failed switch fails the run. `branch-lookup` is there because a condition records no output, so `has-branch` could not read `select`'s report past `selected` |
| Create | `has-branch` → `create-branch` (commit, `checkout`) | For a story with no branch, before its doc is drafted, so its work never sits on `main`. From a clean tree on `main`, pulls and creates `<key>-<slug>`, the name the doc gets. A dirty tree, another current branch, or a branch of that name already existing changes nothing and fails the run |
| Draft | `draft` (plan, `update-docs`) | Reuses the story's doc, or writes `drafts/<key>-<slug>.md`: one phase per subtask, then an integration-test phase, with a `Phase <n>: <subtask key>` line each under `## Tracker`. A story with no subtasks gets phases from its acceptance criteria; no subtask is ever created. The filename starts with the key on an adopted branch too, since `${active_story}` reads it |
| Work | `tracker-started` → `refresh` → `implement` → `build` → `test` → `review` ⇄ `fix` → `update-spec` → `tracker-phases-done` → `phases-left` | One implementation pass covers every open phase. `fix` is capped at 10 per story. The review and `update-spec` cover an adopted branch's earlier commits as well as the uncommitted work |
| Close-out | `close-spec` ⇄ `criteria` (cap 2) | As 55, but works in a repo with no `backlog.md` |
| Ship | `ship` → `tracker-pr-opened` | Follows `close-spec` with no gate. Ships from the story's branch; on `main` it changes nothing and fails. Commits, then fetches. A branch origin does not have yet is rebased onto `origin/main` and pushed. A branch origin has is never rewritten (`neverRewriteOrigin`): `origin/main` is merged into it, a conflict aborting the merge and failing the step, and it is pushed without force and by name (`git push origin <branch>:<branch>`, since an adopted branch may track nothing, or something else), so git refuses the push when origin gained commits while the loop worked. Then opens a PR titled `<KEY> <summary>` or reuses the open one. A failure parks at `ship-stuck-gate` (retry, cap 2) |
| PR | `ci-watch` through `pr-reply` | As 55, except that `pr-sync` and `pr-push` merge `origin/main`, and `pr-push` pushes by name without force, as ship does (`storyPRPush`). `pr-push` has no failure edge, so a refused push fails the run; an unknown outcome parks at `pr-push-unverified` |
| Merge | `merge` → `tracker-done` → `select` | A refused merge, a missing required approval included, parks at `merge-stuck-gate`, which retries `merge` (cap 2). The next story's branch starts from updated `main` |

**Retrying a `57` run over its own work (MUX-268).** A run that stops mid-story leaves that story's
work uncommitted, and a retry walks `preflight` again. The run's own files pass — plan's doc writes
and each worker's evidenced writes ([Architecture](architecture.md#a-runs-own-doc-writes)); the
rest is decided by a person, not by a failed run.

| Case | What happens |
|------|--------------|
| A fresh launch on a dirty tree | `preflight` fails and the run fails, naming the files. `tree-retried` (`run_retried: "preflight"`) fails on a launch and its output quotes `preflight`'s report |
| A retry whose tree holds a file the run cannot attribute | `preflight`'s failure parks at `tree-gate` (`never_auto_approve`, `adopts_tree`). Its prompt lists each file it adopts, at its current content |
| `tree-gate` approved | Exactly the listed files are recorded as the run's own (`graph-own-work-adopted`); a file changed since is not adopted. The run goes back to `preflight`, capped at 3 |
| The run cancelled at `tree-gate` | It stops with the tree untouched. Nothing is stashed, reset or discarded |
| The user's own retry on the same branch and active spec | `run-gate` (`retry_keeps_approval`) keeps its approval and the run starts at the `--from` node (`graph-retry-gate-kept`) |
| Any other retry — another actor, another branch or spec | `run-gate` is re-armed, and its prompt opens `Asked again after a retry: <why>` (`graph-retry-gate-asked`) |

| Field or condition | On | Meaning |
|--------------------|----|---------|
| `adopts_tree` | A `wait_human` node, which must be `never_auto_approve` | Its approval adopts the files it listed into the run's own-writes record |
| `retry_keeps_approval` | An ordinary `wait_human` node | A retry by the user on the scope the run last worked keeps the gate's approval; any other retry re-arms it with the reason |
| `run_retried: "<node>"` | A condition | Passes once the run was retried; on a fresh launch its output quotes that node's report ([Hooks](hooks.md#conditional-chains)) |

A run's record (`GraphRun`) gains `retries`, the count `run_retried` reads.

#### Gate auto-approval (`--auto-approve`)

`muxcode graph run <template> --auto-approve [intent...]` starts a run whose `wait_human` gates the
daemon approves itself, so `55-defect-backlog-loop` can work the backlog down, or
`57-epic-story-loop` an epic, with nobody at the keyboard (user decision, 2026-12-10). The consent a gate collects is given **once, at launch**,
instead of once per gate — which is why only a person may give it. The flag is accepted anywhere in
the arguments (`cutFlag`, `cmd/graph.go`); the launch prints
`Gates: auto-approved by the daemon, except never_auto_approve gates`, and `graph status` carries
the same line for the life of the run.

The launch is refused, and no run is created, unless all three hold (`autoApproveLaunchDenial`,
`bus/gate_auto_approve.go`):

| Condition | Refusal |
|-----------|---------|
| The graph declares `"auto_approvable": true` | `graph "<name>" does not allow gate auto-approval — its definition lacks auto_approvable` |
| The verified actor is the user — an agent may never launch one, edit included | `gate auto-approval is the user's consent given up front: <who> may not launch an auto-approved run` |
| The user holds the gate authority (`MUXCODE_GATE_AUTHORITY_ROLES`) — an empty list still shuts every gate | `gate auto-approval needs the user to hold the gate authority: …` |

Two definition fields carry it:

| Field | On | Meaning |
|-------|----|---------|
| `auto_approvable` | The graph | Runs of it may be launched with `--auto-approve`. Of the builtins, `55-defect-backlog-loop` and `57-epic-story-loop` set it. A project or user template opts in the same way |
| `never_auto_approve` | A `wait_human` node | The gate always waits for a person, even on an auto-approved run. A validation error on any other node type. Set on `ship-stuck-gate` (55, 57), on 57's `merge-stuck-gate`, on the `<step>-unverified` holds of 50, 55 and 57, and on the freshness gates `sync-conflict` (50's included) and `pr-sync-conflict` — approving those means "I resolved it by hand", which the daemon cannot say |

What the daemon does on such a run:

| Event | Behaviour |
|-------|-----------|
| A `wait_human` gate is reached | The gate parks as usual (`graph-gate-pending`), then the daemon writes the approval itself with `approved_by` `auto-approve`. It is logged as `graph-gate-approved` and announced to edit as an event; no `graph-approval` request is sent |
| A `never_auto_approve` gate is reached | Parks and sends edit the `graph-approval` request, as on any run |
| A node takes an unverified hold | Released the same way as a gate |
| The approval cannot be written | `graph-auto-approve-failed` (warn), and edit is asked for a manual approval |
| A commit or tracker-write node behind the gate dispatches | The backstop accepts the daemon's approval through the same check as a person's (`approvalDenial`): authorized, and matched by its `graph-gate-approved` row |

The grant is **re-checked at every release**, not only at launch (`autoApproveDenial`): the run
record carries `auto_approve: true`, its creator is the user, the user still holds the gate
authority, and the lifecycle log holds the grant's audit row — `graph-auto-approve-granted`, source
`user`, stamped at the run's creation second, which log rotation never evicts. `run.json` is an
ordinary file, so the flag alone proves nothing; and narrowing the gate authority mid-run takes the
consent with it — the next gate parks and asks. Nothing can approve **as** `auto-approve`:
`CheckGateApprovalAuthority` refuses that identity whatever the config lists, so
`muxcode graph approve` from a process naming itself that is refused.

What it does not carve out: every gate without `never_auto_approve` is released, including the
freshness `sync-gate` and any gate above a tracker-write node — a `tracker_consent` gate included.
`55-defect-backlog-loop`'s tracker writes are issue comments under its launch consent, scoped to the
active defect's tracking issue, so an `--auto-approve` launch is that consent
([Tracker consent](#tracker-consent-and-the-run-level-grant)). An `--auto-approve` launch of
`57-epic-story-loop` likewise consents to its Jira writes, for every story and subtask the resolve
step lists; a template of your own that sets
`auto_approvable` should mark each gate a person must read. The consent model is in
[Architecture](architecture.md#graph-orchestration-control-plane), "Gate auto-approval".

#### Tracker consent and the run-level grant

A graph that keeps a story's Jira items and GitHub issue in step takes **one consent per run** for
all of its tracker writes, instead of a gate before each
([MUX-256](requirements/completed/MUX-256-graphs-keep-the-tracker-in-step.md)). The consent is a
`wait_human` gate; approving it records a grant that every later tracker write of the run is checked
against at the send. The design and its limits are in
[Architecture](architecture.md#graph-orchestration-control-plane), "The run-level tracker grant".

Three definition fields carry it:

| Field | On | Meaning |
|-------|----|---------|
| `tracker_consent` | A `wait_human` node | Its approval is the run's tracker grant. It releases tracker writes only, never a commit. A validation error on any other node type |
| `tracker_scope` | A `tracker_consent` node | Omitted: the grant covers the items the gate's text names. `"defect-issues"`: it covers `issue-write` only, naming exactly one target — the tracking issue of whichever defect spec is active. No other value validates |
| `tracker_notice` | The graph | A tracker message sent to plan under the grant when the run fails, and each time one of its gates parks for a person. Needs a consent gate |

```json
{"name": "my-story-graph", "start": "resolve",
 "tracker_notice": "Comment on the story that this run stopped and needs a person. Items: ${output:resolve}",
 "nodes": [
   {"id": "resolve", "type": "send", "role": "plan", "action": "story-read",
    "message": "Reply TRACKED story=<key> issue=#<n>, or UNTRACKED"},
   {"id": "consent", "type": "wait_human", "tracker_consent": true,
    "message": "Approve keeping the tracker in step — story status and comments. Items: ${output:resolve}"},
   {"id": "started", "type": "send", "role": "plan", "action": "jira-write",
    "message": "Comment that work started. Items: ${output:resolve}"}],
 "edges": [{"from": "resolve", "to": "consent"}, {"from": "consent", "to": "started"}]}
```

What happens at run time:

| Event | Behaviour |
|-------|-----------|
| The consent gate is reached and its interpolated text names a `story=<KEY>`, a `stories=<KEY>,<KEY>` or an `issue=#<n>` | It parks for a person like any gate. On an auto-approved run the daemon releases it unless it is marked `never_auto_approve` |
| The consent gate shows a node report longer than 2,000 bytes (`maxInterpolatedOutput`) | Refused, and the gate fails: the text would be cut, and a cut item list can end inside a key and grant a shorter one (`consentReportCut`). It is never offered or granted in part |
| The gate is approved | `tracker-grant.json` is written in the run's directory and a `graph-tracker-grant` row logged, naming the approver, scope, story and items. The items are the target fields of the prompt the person **saw** — the gate's pending marker; if that cannot be read back the approval is discarded and the gate shown again. If the audit row cannot be recorded the gate stays shut. Both write `graph-tracker-grant-failed` |
| The gate's text names none of them — the resolve step replied `UNTRACKED`, or failed | The gate is passed without a person, no grant is written, and the decision is recorded as `tracker-untracked.json` in the run's directory. It applies to a gate with no `tracker_scope`; a `defect-issues` gate always asks. If the record cannot be written the gate waits for a person |
| A child run reaches its consent gate working its parent's story, with the same scope | Passed on the parent's grant (`graph-tracker-grant-inherited`, a checked write) when the parent's own hand-off record and `graph-child-handoff` row show it started this child; a child for another story parks at its own |
| A tracker-write node dispatches and the run holds a grant | Judged at the send: delivered when it names at least one target field and every target is in the grant, else `tracker-write-refused` and the node fails. A bare Jira key in prose is refused too when it belongs to a project the grant holds an item of and is not granted; a key of any other project is not counted |
| A tracker-write node is reached and the run holds `tracker-untracked.json` and no grant | The node finishes as a success, "untracked — the run holds no tracker grant, so no tracker update is made", and nothing is sent |
| A tracker-write node is reached and the run holds neither record — a tracked run whose grant went missing | Dispatched and refused at the send (`tracker-write-refused`), never skipped |
| A `defect-issues` stage is reached and the active defect names no tracking issue | Skipped as untracked, like the row above it |
| The run fails, or a gate parks for a person | With a `tracker_notice` and a holding grant, plan gets the notice once per occurrence — event, node and the node's visit — from node `~tracker-notice`. The occurrence is recorded as `tracker-notice-<event>-<node>-<visit>.pending` in the run's directory with a `graph-tracker-notice` audit row, and settles as `.sent` or `.dropped`. Held back behind another tracker request, it is retried each tick for up to an hour, then dropped (`graph-tracker-notice-failed`); before any resend the daemon checks whether its message id already reached plan |

Name targets in tracker messages as `story=<KEY>`, `stories=<KEY>,<KEY>`, `epic=<KEY>`,
`subtasks=<KEY>,<KEY>` and `issue=#<n>`. The grant and the send-time check read exactly those fields: a tracker write that
names none is refused, and one naming a target the grant lacks is refused. Take them from the
resolve step's output, not `${intent}`: a spec id there reads as an item.

A node's **visit** is its re-arm count — every transition to ready, by loop re-entry or by retry.
`muxcode graph retry` keeps the visit of a node it leaves pending and increments one it re-arms
straight to ready, so a retried gate that parks again sends a new notice and a second look at the
same park does not. In one case a notice can arrive twice — a limit the user accepted on
2026-12-10, described in [Architecture](architecture.md#graph-orchestration-control-plane), "The
tracker notice".

What the builtins do with it. `tracker-resolve` is plan `story-read` (the story from the branch name
or the active spec, its epic and subtasks, and the issue from the spec's `**Tracking:**` line or the
story's links); every stage is plan `jira-write` unless noted, and routes onward on success, failure
and unknown, so a tracker update never stops a run.

| Template | Consent | Tracker stages |
|----------|---------|----------------|
| `10-story-to-spec` | `draft` → `tracker-resolve` → `tracker-consent`; `update-gate` is gone | `jira-update` (the story's description brought in line with the doc, the doc's path commented) and `issue-update` (plan `issue-write`: a comment naming the doc), both below the consent |
| `15-story-to-pr` | `draft` → `tracker-resolve` → `tracker-consent`; `sync-gate` is gone | `sync-story` (description sync), then `start-pr`; the `50-spec-to-pr` child inherits the grant |
| `50-spec-to-pr` | The run's first two nodes | `tracker-started` (story to In Progress and a comment; epic commented, moved to In Progress only from a not-started status; issue commented) → `tracker-subtasks` (one subtask per phase, linked by title else created with `create-subtask`, the mapping written under a `## Tracker` heading in the doc; the current phase's subtask to In Progress) → `branch-check`. After each phase's `commit`: `tracker-phase-done` (that phase's subtask to Done, the description synced if the phase changed the doc materially, the next open phase's subtask to In Progress) → `loop-check`. After `push-pr`: `tracker-pr-opened` (story to In Review; the PR link on story, epic and issue) |
| `55-defect-backlog-loop` | `tracker-consent` is the start node, scoped `defect-issues` | `issue-started` and `issue-pr-opened` (plan `issue-write`); see the shape table above |
| `57-epic-story-loop` | `tracker-resolve` → `tracked` → `tracker-consent`, the run's first nodes; every story and subtask of the epic is listed | Each stage names `story=${active_story}`, `subtasks=${active_subtasks}` and `epic=${intent}`, never the epic's list. `tracker-started` (story to In Progress; epic commented, moved to In Progress only from a not-started status; the first open phase's subtask to In Progress), `tracker-phases-done` after `update-spec` (each completed phase's subtasks to Done, the next open phase's to In Progress, the description synced on a material change), `tracker-pr-opened` after `ship` (story to In Review; the PR link on story and epic), `tracker-done` after `merge` (story to Done, commented on both; the epic is never closed) |
| `80-pr-review-fix` | The run's first two nodes, before `find-pr` | `tracker-review-fixed` after `reply`: a comment on the story and the issue citing the pushed commit |
| `90-ci-fix` | The run's first two nodes, before `find-pr` | `tracker-ci-fixed` after `push-fixes`: the same comment for CI fixes |
| `110-pr-merge` | The run's first two nodes, before `find-pr` | `tracker-merged` after `merge`: story to Done, epic commented, issue closed unless the merge closed it |

The six story-working templates share one `tracker_notice`: a comment on the story and its issue
that the run stopped and needs a person, with no status change. The defect loop's notice comments on
the active defect's issue. No stage moves an epic to a done or closed status.
`20-defect-to-spec` is unchanged and keeps its gated `issue` node.

**Validation is strict by design.** Undefined node refs, unreachable nodes, and uncapped
cycles are errors, not warnings — a loop is only legal via a cap on a loop edge: an explicit
`max_iterations`, or one derived at run creation — `max_iterations_from_spec` (the active spec's
phase count) or `max_iterations_from_backlog` (the ranked rows of the backlog's Defects table,
`BacklogDefectCount`) — or one the executor reads each time the edge fires,
`max_iterations_from_active_spec` (the phase count of the spec active then, never frozen at
creation). An edge sets at most one of the four. A creation-time cap that cannot be computed (no
active spec, no backlog index, zero ranked defects) refuses run creation, and each resolution writes a
`graph-loop-cap-derived` lifecycle row naming its source; a fire-time cap with no readable spec is a
budget of 0, so the run fails loudly instead of looping, and an unresolvable repo dir defers routing
to the next tick. The graph TUI badges an edge carrying a derived cap `↺ ×phases` or `↺ ×defects`.

Two further edge fields act when the edge fires:

| Edge field | Value | Effect | Validation |
|------------|-------|--------|------------|
| `resets_iterations` | Edge keys (`"from->to"`, or `"from->to:outcome"`) | Zeroes the named edges' fire counts, scoping an inner cap to one pass of an outer loop (`graph-loop-budget-reset`) | The resetting edge must itself be capped, must name an existing edge and may not name itself. It may name an edge that resets others — a chain of capped edges is bounded — but not one whose own resets lead back to it: only a cycle in the reset relation is refused (`resetsReach`) |
| `clears_outputs` | Node ids | Erases the named nodes' recorded reports, so `${output:<id>}` reads "no report recorded" until the node runs again — a node not re-run this pass cannot leak its last report into the next | Every id must name a node in the graph |

A node that commits or writes to a tracker — `jira-write`, `confluence-write` or `issue-write` — is
rejected unless it sits downstream of a `wait_human` gate — for the `commit` role every action but
`pr-read` counts as a commit (`nodeRequiresGate`, `bus/graph.go`). That is the rule's first half, at
validate time. The second half is at run time: such a node's dispatch is **delivered only when that
gate's approval holds** — attributable, authorized and matched by its `graph-gate-approved` row —
and the message is exactly that node's work. An approved gate is sufficient consent for the tracker
write behind it; nothing else is. On a run the user launched with `--auto-approve`, the daemon's own
approval (`auto-approve`) holds here too, for as long as the launch grant does
([Gate auto-approval](#gate-auto-approval---auto-approve)). In a graph that has a `tracker_consent`
gate the tracker half of this rule changes: a tracker write is released by the run's tracker grant
alone, and must name only items the grant covers — next section.

| Refused dispatch | Lifecycle row | Detail |
|------------------|---------------|--------|
| A graph commit | `commit-authority-refused` (`warn`, source `bus`) | The sender only — the reason is printed on the sender's stderr (`[send] REFUSED …`), not in the row |
| A graph tracker write | `tracker-write-refused` (`warn`, source `bus`) | `run=<run> node=<node> daemon→<to>:<action> — <reason>` |

Reasons, the same on both roads: no graph provenance; the run or its frozen graph cannot be read; the node is not
in the frozen graph; the node is not a send, or dispatches to another role or action, or its payload
is not what the node defines; no `wait_human` gate released the node on an audited, authorized
approval. A tracker write in a graph with a consent gate adds: the run holds no readable tracker
grant, the grant names another run or has no matching `graph-tracker-grant` audit row, its approver
no longer holds the gate authority, the payload names no target field (`story=`, `epic=`,
`stories=`, `subtasks=`, `issue=`), or it names a target or a granted project's Jira key the grant does not
cover; for an inherited grant, the parent holds no audited hand-off record of starting the child;
for a `~tracker-notice`, the message is not one of the run's recorded notices or no
`graph-tracker-notice` row corroborates its record. Find them with `muxcode lifecycle show --event tracker-write-refused`. A request from
`edit`, and a graph read (`jira-read`, `confluence-read`, `issue-read`), are never judged by this
check. That one read-shaped action is what lets
`80-pr-review-fix` open with two read-only nodes, `find-pr` and `read-comments`, and end without ever
reaching a gate when there is no PR or no actionable comment — the pattern `commit-pr-review-loop`'s
`pr-precheck` introduced on 2026-09-16, before that template was removed (2026-09-24); the design is under
[Graph orchestration](architecture.md#graph-orchestration-control-plane).

**Run state** lives under `$MUXCODE_BUS_DIR/graphs/<run-id>/` — `run.json`,
`graph.json`, and `nodes/<id>.json` per node, written atomically. Because every transition
is persisted, a daemon restart resumes in-flight runs with no separate recovery step.

**Run provenance — two questions, one of them often only inferred.** `run.json` records `created_by` (the verified bus actor at creation; rendered as `provenance` — "the user" or "autonomous" — and printed as `Launched by:` in `graph status`) and, since MUX-141 Phase 3, `trigger`, `trigger_detail` and `trigger_inferred` (rendered as `triggered_by`, printed as `Triggered by:`). The trigger says what set the creator in motion. It is derived once at creation by `deriveRunTrigger` (`bus/run_trigger.go`) from the verified actor, the spawn registry and the session message log — never from anything the launching agent declares, so an agent cannot label its own run. A trigger is **established** only where the bus holds the tie between cause and run; every other agent trigger is **inferred** — the launching agent's most recent bus request, recorded as context, never as cause. The bus cannot tie a run to a request: an instruction typed into the agent's own pane leaves no bus record, and a request queued behind the one being worked is still the most recent.

| `trigger` | Established when | Inferred when (`trigger_inferred: true`) | `trigger_detail` |
|-----------|------------------|------------------------------------------|------------------|
| `user-request` | The user launched the run by hand | The agent's last request was typed at the Prompt surface | `typed at the Prompt surface` (inferred case) |
| `graph-edge` | The creator is a spawn worker of another run (spawn registry) — the only established road | The agent's last request was sent by a graph run (`Message.OriginRun`); always inferred for a regular agent, because a send node reads `running` from enqueue, before the agent has read the request, so a live node proves nothing | The parent run id |
| `startup` | — | The agent's last request was its `startup` message | The launch reason `PreLaunchSetup` stamped on it (`Message.LaunchReason`: `user`, `restart`, …, `unset`) |
| `bus-request` | — | Any other last request | `<from>: <action>` |
| `unknown` | No verified actor, or no request on the log | — | — |

Rendering keeps the two apart: an established trigger reads `a user request` or `graph run <id>`; an inferred one reads `not established — the launching agent's last bus request was <what>` (`its startup message (launch reason: restart)`, `a request from graph run <id>`, `a user request, typed at the Prompt surface`, `a bus request (edit: implement)`). A run created before the fields existed renders `unrecorded`. An inferred `startup` with launch reason `restart` is *consistent with* an unrequested run — the [MUX-141](requirements/completed/MUX-141-auto-agent-restart-relaunches-graph-runs.md) shape — and equally with a user who typed the instruction into the pane after the restart; it narrows the question and does not answer it. The wording never reuses the creator's words ("the user", "autonomous"), so a trigger is never misread as the creator.

### `muxcode hook`

Hook handlers for Claude Code's PreToolUse and PostToolUse events. Each subcommand reads the tool event as JSON on stdin.

```bash
muxcode hook guard       # PreToolUse: edit agent command guard
muxcode hook bash        # PostToolUse: build/test/deploy chain triggers
muxcode hook analyze     # PostToolUse: file-edit trigger writer
muxcode hook inbox-poll  # PreToolUse: inbox check on tool execution
```

- `guard` — blocks prohibited commands for the edit agent (build, test, git, deploy, curl). Returns JSON `{"decision":"block","reason":"..."}` or passes through.
- `bash` — detects build, test, deploy, run, watch, and git commands from exit codes and command text. Drives the build→test→review and deploy→run→watch chains via `ResolveChain()` with `ChainContext` (conditions, action arrays). Transitions the workflow state machine. Logs command history with error extraction.
- `analyze` — writes file-edit events to the analyze trigger file for daemon debounce. Transitions workflow to `editing`.
- `inbox-poll` — checks the agent's inbox on each tool execution and injects a "You have new messages" notification if messages are pending.

**Chain dedup:** Chain messages use `SendNoCCIfNotDuplicate()` with atomic file locking to prevent duplicate chain triggers within the 30-second dedup window.

**Workflow state guard:** Before firing chains, `triggerChain` checks the current workflow state — if state is already `reviewing`/`reviewed`, test success chain is skipped; if `testing`/`reviewing`/`reviewed`, build success chain is skipped. This prevents the test→review loop where review responses re-triggered the test chain.

Core code: `bus/hook.go` (library), `cmd/hook.go` (CLI dispatcher).

### `muxcode console`

Run a left-pane log console for an agent window.

```bash
muxcode console <role> [--interval N] [--once]
```

- `<role>` — the window name (build, test, review, deploy, run, commit, analyze, watch) or modal role (api)
- `--interval N` — refresh interval in seconds (default: 2)
- `--once` — render once and exit (useful for testing)

Each role has a custom renderer showing relevant data: build/test/deploy show command history with exit codes, review shows review outcomes, commit shows git status + recent log, analyze shows recent file edits + workflow state, watch shows agent health + Ollama status, api shows request history. All use Dracula theme colors.

Core code: `bus/console.go` (library with `DefaultConsoleConfigs()` map), `cmd/console.go` (CLI handler).

### `muxcode atlassian`

Jira and Confluence API operations. Replaces the `muxcode-jira.sh` and `muxcode-confluence.sh` wrapper scripts with native Go `net/http` calls, eliminating Claude Code's curl permission prompt issues.

```bash
muxcode atlassian jira read <ISSUE-KEY>
muxcode atlassian jira update <ISSUE-KEY> <ADF-JSON-FILE>
muxcode atlassian jira comment <ISSUE-KEY> <ADF-JSON-FILE>
muxcode atlassian jira search "<JQL>"
muxcode atlassian confluence read <PAGE-ID>
muxcode atlassian confluence update <PAGE-ID> <ADF-JSON-FILE>
muxcode atlassian confluence search <SPACE-KEY> <CQL-QUERY>
```

**Link direction.** `jira link <TYPE> <A> <B>` reads as a sentence: `link Blocks A B` means A blocks
B, and `jira read` prints `blocks` and `is blocked by` as Jira holds them. Before MUX-258
(2026-12-16) `read` printed the two inverted and `link` stored a directional link backwards: in
Jira's `IssueLink` the **inward** issue is the one that blocks. Directional links made with
`jira link` from 2026-04-14 until then are still stored backwards; the CLI cannot delete a link, so
correct them in Jira.

**Search is complete or an error.** `jira search` follows Jira's `nextPageToken` to the last page and
prints every match. A result longer than 20 pages (`jiraSearchMaxPages`), or a page that is not the
last but gives no token, is an error, never a partial list: `57-epic-story-loop`'s resolve reads the
list as the whole epic. It used to return the first page only.

**Write authority:** mutating subcommands (`jira update`, `comment`, `link`, `transition`, `create-subtask`, `confluence update`, …) are restricted to the roles in `MUXCODE_ATLASSIAN_AUTHORITY_ROLES` (default `edit`) and refused with `DENIED:` for anyone else — checked before credentials load, so an unauthorized call fails on the rule rather than on a missing token. Read subcommands (`read`, `comments`, `search`, `link-types`, `transitions`) are open to every role, and a call from the user's own shell (no agent role) is never gated. See [Atlassian write authority](architecture.md#atlassian-write-authority).

**Config resolution:** reads credentials from `.muxcode/config` > `~/.config/muxcode/config` > env vars (highest priority). Required vars: `JIRA_BASE_URL`, `JIRA_USER_EMAIL`, `JIRA_API_TOKEN`. For Confluence: `CONFLUENCE_BASE_URL` (falls back to `JIRA_BASE_URL`).

**Input validation:** Jira issue keys must match `[A-Z][A-Z0-9]*-[0-9]+`, Confluence page IDs must be numeric. Invalid inputs are rejected before any API call.

**Output format:** matches the original shell scripts — human-readable with `=== HEADER ===` sections, tab-separated search results, and raw ADF blocks.

Core code: `bus/atlassian.go` (config loading, HTTP client, API handlers, ADF text extraction), `cmd/atlassian.go` (CLI dispatcher).

### `muxcode pr-override`

```bash
muxcode pr-override <branch>      # let one `gh pr create` through for a branch whose spec is in drafts/
```

The user's override of the [PR spec close-out guard](architecture.md#pr-spec-close-out-guard)
(MUX-252; `GrantPROverride`, `bus/pr_spec_guard.go`, `cmd/pr_override.go`). Only the user, or edit
relaying the user, may grant it. It is single-use per branch.

| Row | When |
|-----|------|
| `pr-override-granted` | The user or edit granted one for the branch |
| `pr-override-refused` | Any other actor asked, the commit agent included |
| `pr-override-spent` | The guard let that one `gh pr create` through |
| `pr-spec-refused` | The guard refused a `gh pr create` — a draft spec, a call it could not read with certainty, or an unreadable spec |

### `muxcode pii-scrub`

Pipe-through PII and secret scrubber for stdin.

```bash
echo "user@example.com" | muxcode pii-scrub
# Output: [EMAIL_REDACTED]
muxcode pii-scrub --role <role>     # redact by the role's rule (MUX-203)
```

Reads stdin, scrubs PII/secrets using the same regex patterns as the harness executor, writes scrubbed output to stdout. With `--role <role>` it redacts by `ScrubForRole` under the notice — ANSI stripped first — only when the role is PII-sensitive (a spawn worker by its base role) and something matched; otherwise it echoes stdin byte-for-byte. That form is what the Codex scrub wrap (`WrapForScrub`) and the generated OpenCode plugin (`.opencode/plugin/muxcode-scrub.ts`) call. The default, no flag, is unchanged. The arguments are exactly none or `--role <role>`: a bare `--role`, an empty role, anything after the role, or an unknown argument **exits 2 before stdin is read** (`parseScrubArgs`) — both callers withhold the output on a non-zero exit, where a misparsed role would have echoed it unredacted. The PII pipe guard, for its part, accepts only the bare form as a leaky command's next stage. Logs redaction count to stderr when > 0. Used by Claude Code agents in PII-sensitive roles (`api`, `runner`/`run`, `watch`) to pipe tool output through before including in conversation.

**Self-documenting banner:** when anything is redacted, an in-band notice (`PIIScrubNotice`) is prepended to the output so the agent doesn't mistake redacted placeholders for real data or compute lengths/sizes/counts over masked text. This makes the redaction explicit in-conversation rather than silent. Backed by `ScrubPIIWithNotice()` (`bus/scrub.go` + `harness/scrub.go`), wired into `cmd/scrub.go` (CLI) and `harness/executor.go` (harness agents).

Patterns: emails, SSN, credit cards (prefix-anchored), phone numbers (separator-required), AWS access keys, AWS secret keys, JWTs, generic secrets/tokens, dates of birth.

Core code: `bus/scrub.go` (patterns + `ScrubPII()`, `ScrubPIIWithNotice()`, `PIIScrubNotice`), `cmd/scrub.go` (CLI handler).

### `muxcode track`

Show the delivery status of a message by ID.

```bash
muxcode track <msg-id>
```

Reads the delivery status file for the given message ID and prints its lifecycle state. Delivery tracking is automatically managed by `Send()` (creates "sent" status), `Receive()` (marks "delivered"), and reply messages with `--reply-to` (marks original as "responded").

**Output example:**

```
1711324800-edit-a1b2c3d4  delivered  (delivered in 3s)
```

Status values: `sent`, `delivered`, `responded`, `expired`.

Core code: `cmd/track.go`, `bus/delivery.go`.

### `muxcode sync-main`

Bring the current checkout up to a freshly fetched `origin/main` — a rebase on a branch, a
fast-forward on `main` itself. It is the one command behind every freshness check's `sync` node
(MUX-166: `50-spec-to-pr`, and since 2026-11-25 templates 55, 60, 80 and 90), which a person has
approved at its `sync-gate`.

```bash
muxcode sync-main        # no arguments; any argument prints usage and exits 2
```

| Step | Behaviour |
|------|-----------|
| Authority | The commit agent or a verified person only (`CheckSyncMainAuthority`); any other role is refused before anything runs, the fetch included, and told to delegate: `muxcode send commit rebase "<describe the sync>"` |
| Settled tree | A rebase already in progress, or unmerged paths, is refused with nothing changed |
| Fetch | `git fetch origin +refs/heads/main:refs/remotes/origin/main` (30 s timeout) |
| Sync, on a branch | `git rebase --autostash origin/main` |
| Rebase conflict | `git rebase --abort` — HEAD where it was, no rebase left in progress — and the conflicting files listed |
| Autostash conflict | The rebase replayed but restoring the uncommitted changes conflicted: the unmerged files are listed and the stash still holding the changes is named, never dropped |
| Sync, on `main` | Never a rebase: `git merge --ff-only origin/main`, carrying the uncommitted work — modified tracked files and untracked ones, such as `55-defect-backlog-loop`'s activated spec (`fastForwardMain`) |
| Refused on `main` | With nothing changed and no stash made: `main` holds commits `origin/main` lacks (a fast-forward cannot carry them), or an uncommitted or untracked file is one the upstream changes touch — those files are listed as the conflicts |

The report ends with the sentinel the node routes on: `EXIT=0` only for a clean rebase or
fast-forward with a settled tree, reporting the new ahead/behind against `origin/main`; `EXIT=1`
otherwise. The process exit code matches. It never resolves a conflict, drops a stash, commits or
pushes.

Core code: `cmd/sync_main.go`, `bus/sync_main.go` (`SyncOntoMain`, `fastForwardMain`),
`bus/branch_freshness.go`.

### `muxcode spec`

The active requirements spec for the session: the pointer the review chain's `verify-spec`, the
graph's spec-phase conditions and the close-out guard all read.

```bash
muxcode spec                      # same as get
muxcode spec get                  # print the active spec, or "No active spec set"
muxcode spec set <path|id>        # set it
muxcode spec clear                # remove it
muxcode spec stale [--fetch] [--json]   # list specs a merge left behind
```

`set` takes a path, a tracking id in any spelling (`144`, `mux-144`, `MUX-144`) or a slug fragment,
resolved by `ResolveSpecQuery`. An absolute path is stored relative to the working directory. A spec
outside `docs/requirements/drafts/` is accepted with a warning that verification may not trigger.

`stale` is the stale-drafts report (MUX-252; `StaleSpecReport`, `FormatStaleReport`,
`bus/stale_specs.go`) for the checkout holding the working directory. It lists:

- each `drafts/` spec whose id leads a commit subject on the fetched `origin/main` — spec, open
  count, commit, and the PR number when the subject carries `(#N)`
- each `completed/` spec with items open under `### Post-merge`

It writes nothing and fetches only with `--fetch`. An unreadable history or a missing `origin/main`
is an error, never "No stale specs".

**Freshness.** `origin/main` is known fresh only when this run fetched it ("fetched just now").
Otherwise the report gives `FETCH_HEAD`'s age, labelled as the last fetch of anything, which does
not prove `origin/main` was fetched then.

| `--json` key | Meaning |
|--------------|---------|
| `repo` | The checkout |
| `fetched` | Whether this run fetched |
| `last_fetch_any_secs` | Age of the last fetch of anything; `-1` when none is recorded |
| `specs[]` | `path`, `kind` (`merged-draft` or `post-merge-open`), `open`, `post_merge`, `commit`, `subject`, `pr` |

Every change to the pointer leaves a lifecycle row ([MUX-168](requirements/completed/MUX-168-reinit-purges-active-spec-graph-run-survives.md)).
Sets and clears come from source `spec`; the daemon's close-out repoint is logged from source
`daemon` as `spec-repoint`, so `muxcode lifecycle show --source spec` alone omits it — read the full
history by event (`--event spec-set`, `--event spec-clear`, `--event spec-repoint`). For the sets and
clears the detail is `actor=<role|user> path=<path>`, with ` via=<road>` appended when the writer is not
this command (`LogSpecPointerChange`, `bus/config.go`):

| Writer | Row | `via` |
|--------|-----|-------|
| `muxcode spec set` | `spec-set` | — (none) |
| `muxcode spec clear` | `spec-clear`, naming the path it cleared, or `none` | — (none) |
| A graph launch that names a spec while none is active (`PointSpecForLaunch`) | `spec-set` | `graph-launch` |
| That launch failing to start and rolling its pointer back (`UnpointSpecForLaunch`) — only when it actually clears | `spec-clear` | `launch-rollback` |
| An intent derived from the branch (`LaunchIntentFromBranch`) | `spec-set` | `branch` |
| The `muxcode graph` spec picker (`cmd/graph.go`) | `spec-set` | `graph-picker` |

The actor is `BusActor`: `AGENT_ROLE`, then `BUS_ROLE`, else `user`. The one change that is not a
`spec-set` is the daemon following a close-out move from `drafts/` to `completed/`, which it logs as
`spec-repoint`.

The pointer survives a session re-init. It is removed only by `spec clear`, or by a failed graph
launch rolling back the pointer that launch itself wrote (`UnpointSpecForLaunch`) — and the
daemon reports an unset pointer under a running graph run that requires one. See
[Architecture → Spec verification](architecture.md#spec-verification-and-branch-time-recording-verify-spec)
and [Session re-init](architecture.md#session-re-init).

Core code: `cmd/spec.go`, `bus/config.go` (`WriteActiveSpec`, `ClearActiveSpec`,
`LogSpecPointerChange`), `bus/spec_pointer.go` (`ReconcileActiveSpec`).

### `muxcode branch-time`

Per-branch active working time, accumulated by the daemon sampler and read/reconciled via the CLI. See [Configuration → Branch time tracking](configuration.md#branch-time-tracking) for the env vars that control accumulation.

```bash
muxcode branch-time show [--branch <b>] [--json]   # one branch (default: current)
muxcode branch-time --all [--json]                 # all tracked branches for this repo
muxcode branch-time --status                       # tmux status bar snippet
muxcode branch-time --trailer                      # commit trailer line
muxcode branch-time seed --secs <n> [--branch <b>] # floor-reseed the ledger (never lowers)
muxcode branch-time record --secs <n> [--branch <b>] # mark <n> seconds as recorded (staleness watermark)
muxcode branch-time log-jira [--dry-run]           # Jira worklog with watermark
```

**`--json` output** — the machine-readable read path the plan agent consumes during `verify-spec`:

| Field | Meaning |
|-------|---------|
| `repoKey` | Stable repo identity (origin URL or toplevel path) |
| `branch` | Branch name |
| `seconds` / `formatted` | Cumulative active time (absolute total) |
| `unrecordedSeconds` / `lastRecordedSeconds` / `lastRecordedAt` | Staleness watermark set by `record` — how much has accrued since the last doc write |
| `lastJiraLoggedSeconds` | Jira worklog watermark (`log-jira`) |
| `updated` | Last accumulation timestamp |
| `current` / `ignored` | Whether this is the checked-out branch / on the ignore list |

A fresh or unknown branch returns `seconds: 0` rather than an error, so the plan agent's read never fails on a new branch.

**Recording flow (verify-spec)**: when the build→test→review chain succeeds with an active spec set, the plan agent reads the ledger via `--json` and upserts a `## Time Tracking` row in that spec — keyed by branch, replaced in place, **absolute totals, never deltas** (which is what makes re-recording idempotent). **Never-regress reconciliation**: if the ledger reads lower than the doc row (lost or reset store), the doc's larger value is kept and the ledger is re-seeded from it via `seed` — a floor that only ever raises. Do not use `--add` for reconciliation: it is additive and double-counts whenever the ledger is not exactly zero. **Degrade-quietly**: branches with no active spec, and repos without `docs/requirements/`, accumulate time but write nothing.

Core code: `cmd/branchtime.go`, `bus/timetrack.go` (ledger at `~/.config/muxcode/branch-time.json`), `daemon/daemon.go` (`checkBranchTime()` sampler, `notifyPlanOnReview()` recording instruction). Integration tests: `scripts/test-branch-time.sh` (accumulator/CLI), `scripts/test-branch-time-recording.sh` (recording sink — JSON shape, idempotent upsert, never-regress).

### `muxcode compact`

Trigger conversation compression for an agent or all agents.

```bash
muxcode compact [--all] [role]
```

Polls the agent's tmux pane for idle state (detects `❯` prompt) every second for up to 30 seconds. Once idle, clears residual input and injects `/compact` via `tmux send-keys` to trigger Claude Code's built-in conversation compression. If the agent doesn't become idle within the timeout, exits silently.

- `--all` — compact all active agents (skips hosted roles, stopped agents, dead agents)
- `role` — target role (defaults to `AGENT_ROLE` env var)

With `--all`, iterates over all compactable roles (excludes hosted roles like `docs`/`research`/`pr-read`, modal roles like `api`/`webhook`, stopped agents, and dead agents). Each agent is compacted sequentially. Progress is printed to stderr.

This is a fire-and-forget command — run it in the background after saving context via `muxcode session compact "<summary>"`.

Core code: `cmd/compact.go`, `bus/compact.go` (`CompactableRoles`).

### `muxcode resume`

Relaunch a **dead** Claude Code agent into the conversation its pane's exit banner offers
(`Resume this session with: claude --resume <id>`), with its full launch flags — the manual form of
the daemon's health restart, sharing its scrape-then-relaunch body (MUX-126 Phase 6).

```bash
muxcode resume <role> [--force]
```

| Case | Behaviour |
|------|-----------|
| Dead pane with a banner | `muxcode agent launch <role> --reason restart --resume <id>` (the daemon's road; `muxcode resume` types `--reason resume`) — the launcher appends `--resume` to the normal flag set (permission mode, `--agent`/`--agents`, `--allowedTools`, `--append-system-prompt`) |
| Dead pane, no usable banner (none, malformed, or already followed by a failed relaunch) | Fresh flagged launch — never a flagless `claude --resume` |
| Live agent | **Refused** — `resume` relaunches a dead agent |
| Live agent with `--force` | Exits it first (graceful stop) so Claude draws the exit banner, then scrapes and relaunches as above. A live TUI shows no banner, so scraping it without exiting would find nothing and silently start fresh |
| Non-Claude provider (OpenCode, Codex, local) | **Refused**, naming `muxcode reload <role>` as the road to a fresh start — a command named `resume` must not silently start a new session |
| Hosted role (`docs` on plan, `pr-read` on commit) | **Refused**, naming the host role to resume instead — a hosted role has no pane of its own |
| Unknown role, role with no window, reload already in progress | **Refused** |

Every refusal exits `1` **before any keystroke** (`bus.ErrResumeRefused`), so a refused resume never
touches the pane. For the duration of the relaunch the role's reload marker is held, so the daemon's
health sweep cannot restart the same pane concurrently; it is removed on every return path, including a
failed relaunch.

Lifecycle rows are the daemon road's own — `resume-scrape-hit`, `resume-scrape-miss`,
`resume-scrape-stale`, `agent-relaunch` — with source `manual` and the invoking actor, so a manual
resume is distinguishable from a daemon restart:

```bash
muxcode resume edit                         # dead edit → back in its conversation
muxcode resume plan --force                 # plan is up but wedged: exit it, then resume
muxcode lifecycle show --source manual      # did it resume, or fall back to fresh?
```

The command's own output says only that it relaunched; whether it **resumed** is the lifecycle row
(`resume-scrape-hit` vs `-miss`/`-stale`).

Not [`muxcode session resume`](#muxcode-session), which prints saved memory summaries and relaunches
nothing.

Core code: `cmd/resume.go`, `bus/resume.go` (`ResumeAgent`), `bus/health.go` (shared
`scrapeAndRelaunch`). Spec: [MUX-126](requirements/completed/MUX-126-edit-resume-aware-auto-restart.md).

### `muxcode reload`

Stop one or more agents, reconfigure, and relaunch (hot reload).

```bash
# Single agent
muxcode reload <role> [--cli <cli>] [--model <model>] [--compact]

# Multiple agents
muxcode reload <role1> <role2> ... [--cli <cli>] [--model <model>] [--compact]

# All agents (with optional overrides and provider filter)
muxcode reload --all [--cli <cli>] [--model <model>] [--compact] [--provider <cli>]

# Operator restart — dead agents and edit included, Claude agents resumed (MUX-139)
muxcode reload --all [--provider <cli>] --resume
```

| Flag | Description |
|------|-------------|
| `--cli <cli>` | CLI provider override (claude, opencode, codex, local, agy, gemini) |
| `--model <model>` | Model override (e.g. opencode-go/deepseek-v4-pro) |
| `--compact` | Compact agent context before stopping |
| `--all` | Reload all active agents sequentially (3s gap between agents) |
| `--provider <cli>` | Filter `--all` to only agents currently on the specified CLI (requires `--all`) |
| `--resume` | With `--all`: the **operator restart** (`bus.RestartAgents`, `bus/restart_agents.go`) rather than a config reload — see below. Requires `--all`; refuses `--cli`/`--model` (a restart never changes provider or model) and `--compact` |

**Single agent**: writes runtime override to `$MUXCODE_BUS_DIR/config/{role}.env`, gracefully stops the agent (C-c, poll for exit, force-kill after 6s), regenerates provider config, relaunches via `muxcode agent launch`, and verifies liveness (15s timeout). Reload marker suppresses daemon health checks during the cycle.

**Multi-role**: accepts multiple positional role arguments. Reloads agents sequentially via `ReloadBatch()` with a 3s gap between each. Per-agent results are printed as each completes, with a summary line at the end. Failure of one agent does not abort the batch.

**A hosted role is refused** (MUX-227). `docs` runs inside plan's pane and `pr-read` inside commit's; they have no window of their own. (`research` is not hosted: it is a mode role with its own window, and reloads as any other.) `muxcode reload docs` exits 1 before anything is stopped, naming what to run instead — the same refusal `muxcode resume` gives:

```
docs runs inside plan's pane — use `muxcode reload plan`
```

| Form | A hosted role |
|------|---------------|
| `muxcode reload <role>` | Refused, exit 1 |
| `muxcode reload <role1> <role2> …` | That role is refused as one batch error; the others reload |
| `muxcode config set <role> cli\|model … --reload` | The reload is refused the same way |
| `muxcode reload --all`, `--provider`, the selector modal | Never offered — they list reloadable roles only |

The host's pane, process and conversation are untouched, and no reload marker is left on the role or its host. Before MUX-227 the role resolved to its host's window, so the reload stopped the host agent and relaunched its pane under the hosted role's definition. One check (`hostedRoleRefusal`, `bus/config.go`) serves `ReloadAgent`, the daemon's `ReloadAgentReserved` and `ResumeAgent`.

**The reload marker is a renewed lease** ([MUX-194](requirements/completed/MUX-194-stale-reload-marker-cleanup-breaks-exclusive-lock.md)). Every relauncher — `reload`, `resume`, the daemon's health restart — takes `lock/<role>.reloading` exclusively, writes an owner token into it (`reloading <pid>-<acquisition nanotime>`), refreshes its mtime every 20 s while it holds it, and on release removes it only while it still carries that token. The 60 s age rule (`IsReloadMarkerStale`) therefore reclaims only a marker whose holder stopped renewing: a dead process, or a legacy bare `reloading` marker. `muxcode diagnose <role>` and the daemon's cleanup read that one rule:

| Marker | `muxcode diagnose <role>` | Daemon cleanup (every 300 s) |
|--------|---------------------------|------------------------------|
| Renewed within 60 s | `relaunch-in-progress` — **info**, exit code unaffected, no `rm`; prints the token, seconds since the last renewal and how long it has been held. Remedy: wait and re-run | Left in place |
| Not renewed for 60 s | `reload-marker-stuck` — **critical**. Remedy: let the cleanup reclaim it, or re-run `diagnose` and `rm` it only if it still reads stuck — a new holder may have acquired since the report | Removed, with one `reload-marker-reclaimed` row naming the role, the seconds since its last renewal and its content — written, and counted, only once the removal succeeded. A removal that fails writes `reload-marker-reclaim-failed` with the error and leaves the marker |
| None | No finding | — |

`diagnose --json` carries the same reading as `agent_state.reload_marker` (`content`, `renewed_secs`, `held_secs` — `-1` for a legacy marker, which records no acquisition time — and `stale`). A renewal proves the holder's process is alive, not that the relaunch is progressing: a hold time that keeps growing across runs far apart is a holder hung inside a live daemon, and restarting the daemon is the remedy.

**`--all` with overrides**: `--all` now supports `--cli` and `--model` flags — applies the same provider/model override to every active agent. Combined with `--provider`, only agents currently running on the specified CLI are reloaded (others are skipped).

**`--all --resume` — the operator restart** ([MUX-139](requirements/completed/MUX-139-claude-agent-auto-resume.md) Phase 5). After a mass exit every target is dead, which is exactly what the ordinary `--all` skips (`reload.go`: dead agents, and `edit` — "interactive orchestrator — require explicit reload"). `--resume` is that explicit request. `RestartTargets` selects by **role and provider, not liveness**: dead agents are in scope and `edit` is included, **resume-only** (no resumable session → nothing typed, left down and reported). A live agent is stopped and relaunched; a dead one is launched. Claude agents go through the same scrape-and-relaunch road as the daemon's auto-resume (`RestartAgent` → `scrapeAndRelaunch`), and the definition check afterwards belongs to the **daemon**, not the CLI or modal process: a durable `RestartVerification` record (`bus/restart_verify.go`) is written *before* anything is typed — a restart whose check cannot be handed off does not happen — and the daemon's `checkRestartVerifications` → `AdvanceRestartVerification` watches the pane for the definition-unavailable banner, stopping the agent and retrying the stop until confirmed, while `RestartAgent` only waits for the verdict. Closing the modal or killing the CLI mid-restart therefore never leaves an agent unsupervised on default tools; `checkAgentHealth` leaves a role alone while its verification is active, and a role whose previous check is still open is refused. Other providers get a same-provider fresh reload. **No `--cli`/`--model` override is ever written** by this path: the provider list is a filter over the current assignment, never a switch, because a bulk control is the easiest place to change what runs an agent by accident. Progress reuses the multi-agent `ReloadResult` view. The liveness skip on the plain `--all` config path is untouched.

Examples:

```bash
# Switch 3 agents to OpenCode
muxcode reload build test review --cli opencode --model opencode-go/minimax-m3

# Switch ALL agents to OpenCode
muxcode reload --all --cli opencode --model opencode-go/minimax-m3

# Switch only Claude agents to OpenCode (leaves OpenCode agents untouched)
muxcode reload --all --provider claude --cli opencode --model opencode-go/minimax-m3
```

Windowless roles are configured, not reloaded. Reload markers suppress health checks, so a marker left by an interrupted reload makes a healthy agent read `excluded`. `reload --all`'s live-only, no-edit/auto selection is untouched by the operator restart (`--resume`), which never writes a `--cli`/`--model` override and sends other providers through a same-provider `ReloadAgent`; the modal form is `prefix + b` → `Restart Agents` (`muxcode restart-select`). Selector modal: `prefix + R`.

Core code: `bus/reload.go`, `bus/reload_batch.go`, `cmd/reload.go`.

### `muxcode config`

View or change agent CLI/model configuration.

```bash
muxcode config set <role>.<field> <value> [--reload]
muxcode config get <role>
muxcode config list
```

| Subcommand | Description |
|------------|-------------|
| `set` | Write a config value to the persistent config file. Fields: `cli`, `model`. |
| `get` | Show effective CLI, model, and resolution source for a role |
| `list` | Show all roles with their effective CLI and model |

The `--reload` flag on `set` triggers an immediate agent reload after writing the config.

Resolution order: runtime override (`$MUXCODE_BUS_DIR/config/{role}.env`, written by `muxcode reload`) → per-role env → global env → config file → default.

Core code: `bus/config_file.go` (`SetShellConfigValue`, `ResolveConfigPath`), `bus/launch.go` (`EffectiveConfig`), `cmd/config.go`.

### `muxcode restart-select`

Restart Agents TUI (used by the restart modal) — the interactive face of `muxcode reload --all --resume`.

```bash
muxcode restart-select
```

Launched via `muxcode modal open restart` — the `Restart Agents` entry (key `A`) in the `prefix + b` quick menu, next to `Provider`. Lists providers with **live agent counts** (`claude N` / `opencode M` / `all`, `RestartProviderCounts`), confirms before acting, then shows live per-agent progress through the same `ReloadResult` view as the provider modal. Claude agents restart through the MUX-139 resume path with their definition carried; `edit` is included as resume-only; nothing changes provider or model.

Core code: `bus/restart_agents.go` (`RestartTargets`, `RestartProviderCounts`, `RestartAgents`, `RestartRoles`), `tui/`, `cmd/`.

#### Antigravity CLI and Gemini CLI

`muxcode reload <role> --cli agy` or `--cli gemini` moves a role onto either CLI (MUX-017); like every provider change it needs the user's approval. `--compact` on these two:

| Pane | What happens | Lifecycle row |
|------|--------------|---------------|
| `gemini` at its idle prompt | `/compress` is typed, then Enter. The command is from the Gemini CLI docs, unverified | `compact-sent` |
| `agy` | Nothing is typed: `agy` has no known in-session compaction command | `compact-unsupported` |
| Not idle — at work, a sign-in or trust screen, a shell | Nothing is typed | `compact-skipped` |

**Measured and not measured** (2026-12-18, [MUX-017](requirements/completed/MUX-017-gemini-cli-provider.md)):

| Fact | Status |
|------|--------|
| `agy` hook payload shapes, its transcript format, `stepIdx` equal to the result step's index, `exit_code` present only in the transcript, and the `PostToolUse` then `PreInvocation` timing | Measured live against `agy` 1.6.x |
| `agy`'s idle prompt, footer, sign-in and trust screens; a transcript with several tool calls in one response | Not measured — built from documentation and tested against constructed panes and transcripts |
| Every `gemini` value: hook stdin shape, exit code 2 blocking a call, the idle prompt, `/compress`, the model ids, `--skip-trust` | Not measured — built from the Gemini CLI documentation and tested against a stub; no `GEMINI_API_KEY` was available |

The spec's post-merge checks close these: one live `agy` agent end to end, the real guard refusing a prohibited command, a witnessed history row in an interactive session, the `agy` TUI against a captured pane, several `agy` roles in one checkout, and for `gemini` a live agent, its hook shape and exit code, idle prompt, compaction command, model names and transcript format.

### `muxcode provider-select`

Interactive provider/model selector TUI (used by the provider modal).

```bash
muxcode provider-select [--role <role>]
```

Launched via `muxcode modal open provider` (keybinding: `prefix + R`). Presents an interactive TUI with provider and model selection, plus an **Agents section** for multi-agent bulk reload. Select a target provider/model, then check which agents to switch. Shortcuts: `a` (select all, excludes edit/auto), `p` (select by current provider), `n` (deselect all). On confirm with >1 agent, transitions to a live progress view showing per-agent reload status. Single-agent selection preserves the existing workflow.

The provider list includes Antigravity CLI (`agy`) and Gemini CLI (`gemini`) after the four older providers (`providerOrder`, MUX-017). `agy` has no default model, so an unselected model leaves it on the account's own; `gemini` defaults to `gemini-2.5-flash`.

Core code: `tui/provider_select.go`, `bus/provider_options.go`, `bus/reload_batch.go`, `cmd/provider_select.go`.

### `muxcode remote`

Cross-session investigation — inspect other muxcode sessions running on the same machine without affecting them.

```bash
muxcode remote                                  # Launch interactive session browser TUI
muxcode remote list                             # List all muxcode sessions
muxcode remote status <session>                 # Agent status overview
muxcode remote capture <session> <role> [N]     # Capture last N lines from agent pane (default: 30)
muxcode remote inbox <session> [role]           # Peek at agent inbox(es)
muxcode remote log <session> <role> [N]         # Show last N messages for a role (default: 20)
muxcode remote diagnose <session> <role>        # Run diagnostics on a remote agent
muxcode remote diagnose <session> --all         # Diagnose all agents in a session
```

| Subcommand | Description |
|------------|-------------|
| _(no args)_ | Launch the interactive session browser TUI. Three views: session list → session detail (agent table) → content view (capture/inbox/diagnose). Also accessible via `r` hotkey from the dashboard. Auto-refreshes every 10s. See keyboard shortcuts below. |
| `list` (alias: `ls`) | Discover all sessions via `muxcode-bus-*` dirs under the bus base (default `~/.local/state/muxcode/bus`). Shows session name, tmux liveness, agent count, log size, and project directory. Current session marked with `*`. |
| `status` | Combined agent table (role, provider, state, health, inbox count, last activity) plus pending inbox summaries. Reuses `GetAllAgentStatus()` with the remote session name. |
| `capture` (alias: `cap`) | Captures the last N lines from a remote agent's tmux pane. Requires a live tmux session. Reports whether the agent is idle (shows `❯` prompt) or active. |
| `inbox` | Peeks at inbox messages without consuming them. If role is omitted, shows all roles with non-empty inboxes. Each message shows ID, sender, type, action, age, and payload preview (truncated to 80 chars). |
| `log` | Shows the last N messages from the bus log for a specific role. Reuses `ReadLogHistory()`. |
| `diagnose` | Runs the full diagnostic pipeline (`CollectEvidence()` + `RunDiagnostics()`) against a remote agent. Same 10 failure mode patterns as local `muxcode diagnose`. Supports `--json` output and `--all` for a summary table of all agents. Exits non-zero on critical findings. |

**Session name resolution**: supports prefix matching — `muxcode remote status mux` resolves to `muxcode` if it's the only session with that prefix. Ambiguous prefixes produce an error listing all matches. Exact matches are preferred over prefix matches.

**Read-only**: all remote operations are non-destructive — they never modify the target session's bus state, inbox files, or agent processes.

**TUI keyboard shortcuts** (interactive mode):

| Key | View | Action |
|-----|------|--------|
| `↑↓` / `j` `k` | All | Navigate list or scroll content |
| `Enter` | Session list | Open session detail |
| `Enter` / `c` | Session detail | Capture selected agent's pane |
| `i` | Session detail | Show selected agent's inbox |
| `d` | Session detail | Run diagnostics on selected agent |
| `I` | Session detail | Show all inboxes in session |
| `D` | Session detail | Diagnose all agents in session |
| `r` | List / Detail | Refresh data |
| `q` / `Esc` | Content / Detail | Go back one level |
| `q` | Session list | Quit TUI |

Examples:

```bash
# List all sessions to find the one you want
muxcode remote list

# Get a full status overview of another project's session
muxcode remote status is-admissions-gateway

# Capture what the build agent is currently showing
muxcode remote capture is-admissions-gateway build 50

# Check if any agents have stuck inbox messages
muxcode remote inbox is-admissions-gateway

# Diagnose why the commit agent isn't responding in another session
muxcode remote diagnose is-admissions commit

# Diagnose all agents at once (prefix match: "is-admissions" → "is-admissions-gateway")
muxcode remote diagnose is-admissions --all --json
```

Core code: `bus/remote.go`, `cmd/remote.go`, `tui/remote.go`.

## Environment Variables

| Variable | Description |
|----------|-------------|
| `BUS_SESSION` | Session name for the bus directory |
| `AGENT_ROLE` | Current agent's role name (auto-detected from tmux window if unset) |
| `BUS_MEMORY_DIR` | Absolute project memory directory, exported by the launcher. Unset, project memory is `.muxcode/memory` at the main checkout's root; outside a git checkout nothing resolves. A relative value is refused. See [Configuration](configuration.md) |
| `BUS_GLOBAL_MEMORY_DIR` | Absolute directory replacing the global memory location (defaults to `~/.config/muxcode/memory`; a relative value is ignored). Pinned by each package `TestMain`; see [Configuration](configuration.md) |
| `MUXCODE_ROLES` | Comma-separated extra roles to add to the known roles list |
| `MUXCODE_SPLIT_LEFT` | Space-separated windows with agent in pane 1 (defaults: plan edit build test review deploy run commit watch) |
| `MUXCODE_LIFECYCLE_LOG_MAX` | Max entries per lifecycle log before rotation (default: 1000) |
| `MUXCODE_DEDUP_WINDOW` | Dedup window in seconds for duplicate message suppression (default: 30, set to 0 to disable) |
| `MUXCODE_INBOX_POLL_TIMEOUT` | Timeout in seconds for `--wait` polling (default: 600) |
| `MUXCODE_WAIT_DEGRADE_SECS` | Cap before `--wait` auto-degrades to a tracked task and returns (default: 90, set to 0 to disable) |
| `MUXCODE_RELAY_SUPPRESS_THRESHOLD` | Identical non-edit `(from,to,action)` relays past this count in the window are suppressed (default: 4, set to 0 to disable) |
| `MUXCODE_RELAY_SUPPRESS_WINDOW` | Window in seconds for relay-loop suppression counting (default: 300) |
| `MUXCODE_ACTIVE_WATCHDOG_SECS` | Daemon advisory threshold (seconds) for a continuously-active agent (default: 600, set to 0 to disable) |
| `MUXCODE_STUCK_RELOAD_DISABLE` | Set to 1 to disable the daemon's stuck-provider auto-reload watchdog |
| `MUXCODE_PERMBLOCK_WATCHDOG_DISABLE` | Set to 1 to disable the daemon's alert-only permission-block watchdog (a Claude agent wedged at a rejected permission prompt) |
| `MUXCODE_CODEX_APPROVAL_WATCHDOG_DISABLE` | Set to 1 to disable the daemon's codex-approval watchdog — every 15s it answers a read-only Codex role's escalation prompt — Codex asking to run a command past its sandbox; `-a on-request` is an approval policy, not a sandbox, so in-sandbox commands never prompt — with Escape, the prompt's own "No" (see [Architecture](architecture.md#daemon-watchdogs)) |

## Message Format

Messages are stored as JSONL in per-agent inbox files.

```json
{
  "id": "1708300000-edit-a1b2c3d4",
  "ts": 1708300000,
  "from": "edit",
  "to": "build",
  "type": "request",
  "action": "build",
  "payload": "Run ./build.sh and report results",
  "reply_to": ""
}
```

| Field | Description |
|-------|-------------|
| `id` | Unique message ID (timestamp-sender-random) |
| `ts` | Unix timestamp |
| `from` | Sender role |
| `to` | Recipient role |
| `type` | `request`, `response`, or `event` |
| `action` | Action name |
| `payload` | Message content |
| `reply_to` | ID of the message being replied to |

### Auto-CC to Edit

Messages from `build`, `test`, or `review` to any non-edit agent are automatically copied to the edit inbox via `Send()`, giving the orchestrator visibility into all workflow events. Chain-triggered messages and subscription fan-out use `SendNoCC()` to avoid redundant CC copies (the edit agent already receives chain results directly).

### Event Chains

Driven by `muxcode hook bash`, not by agent LLMs. Chain actions support conditional expressions with first-match-wins on action arrays.

**Build-Test-Review chain:**

1. **Build succeeds** → hook evaluates build success actions → sends `request:test` to the test agent
2. **Test succeeds** → hook evaluates test success actions → sends `request:review` to the review agent
3. **Any failure** → hook sends `event:notify` directly to edit

**Deploy-Run-Watch chain:**

1. **Deploy succeeds** → hook sends `request:run` to the run agent
2. **Run succeeds** → hook sends `request:watch` to the watch agent
3. **Watch completes** → hook sends results to edit
4. **Any failure** → hook sends `event:notify` directly to edit

After the primary chain action, subscription fan-out fires for matching event+outcome+condition patterns.

## Pane Targeting

Pane targeting is consolidated in `bus/config.go`:

- **Split-left windows** (default: plan, edit, build, test, review, deploy, run, commit, watch): agent runs in pane 1
- **All other windows**: agent runs in pane 0
- Override via `MUXCODE_SPLIT_LEFT` env var

## Architecture

```
tools/muxcode/
├── bus/               # Core library
│   ├── config.go      # Session/role/path/pane configuration
│   ├── message.go     # Message struct and JSONL encoding
│   ├── inbox.go       # Read/write/consume inbox files
│   ├── lock.go        # Lock file management
│   ├── memory.go      # Persistent memory read/write/search/list
│   ├── notify.go      # Tmux display-message notification
│   ├── cron.go        # Cron scheduling (structs, parsing, CRUD, execution)
│   ├── inspect.go     # Session inspection (agent status, history, context)
│   ├── guard.go       # Loop detection (command retries, message ping-pong)
│   ├── compact.go     # Context compaction monitoring (size + staleness checks)
│   ├── proc.go        # Background process management (start, track, notify)
│   ├── spawn.go       # Spawned agent sessions (create, track, collect results)
│   ├── webhook.go     # Webhook HTTP endpoint (server, handlers, PID management)
│   ├── demo.go        # Demo scenarios (step engine, built-in scenarios)
│   ├── context.go     # Context directory (drop-in context files per role)
│   ├── detect.go      # Project-aware context detection (17 project types)
│   ├── search.go      # BM25 memory search (tokenize, stem, rank)
│   ├── rotation.go    # Daily memory rotation (archive, retention, context window)
│   ├── profile.go     # Tool profiles (per-role permissions, shared groups)
│   ├── subscribe.go   # Event subscriptions (fan-out after chain execution)
│   ├── ollama.go      # Ollama HTTP client (ChatComplete, CheckHealth)
│   ├── tools.go       # Tool definitions for local LLM (BuildToolDefs, IsToolAllowed)
│   ├── executor.go    # Tool executor for local LLM (bash, read, glob, grep, write, edit)
│   ├── agent.go       # Local LLM agentic loop (inbox poll, tool-call loop, history)
│   ├── api.go         # API testing (environments, collections, history, import)
│   ├── lifecycle.go   # Persistent lifecycle logging (~/.config/muxcode/logs/)
│   ├── hook.go        # Hook handlers (guard, bash, analyze, inbox-poll)
│   ├── console.go     # Left-pane log consoles (per-role renderers, Dracula theme)
│   ├── dedup.go       # Message dedup guard (30s window, flock-protected atomic check+send)
│   ├── scrub.go       # PII scrubbing (regex patterns, ScrubPII — mirrored in harness)
│   ├── workflow.go    # Workflow state machine (edit→build→test→review lifecycle)
│   ├── health.go      # Ollama health monitoring
│   ├── agent_health.go # Agent process health monitoring
│   ├── watcher_health.go # Daemon keepalive monitoring
│   ├── cleanup.go     # Session cleanup
│   └── setup.go       # Bus directory initialization and re-init purge
├── cmd/               # Subcommand handlers
├── watcher/           # Bus daemon — inbox poller + trigger file monitor
├── tui/               # Dracula-themed dashboard TUI
└── main.go            # Entry point and subcommand dispatch
```
