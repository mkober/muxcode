# Backlog History

Record of parking, unparking and closing decisions that no longer affect what is pending. Moved out
of [`backlog.md`](./backlog.md) on 2026-12-21 so the index holds only live work. Every spec named
here is in [`completed/`](../completed/); the specs still parked are listed in the index.

## Parking rounds

The rule, from the user's decision of 2026-11-13 relayed by edit: a spec whose phases hold a design
decision nobody has recorded, or that ships together with an unfinished spec, is not worked
unattended. On 2026-11-24 the user went through all 34 specs then parked — 21 unparked with their
decisions recorded, MUX-010 and MUX-147 split, ten closed, two kept parked. On 2026-12-04 the user
answered every open decision on the seven defects then parked: six were unparked, and MUX-122 is
the one defect still parked.

## Unparked 2026-12-04

On the user's decisions, typed to edit one question at a time, relayed to plan and recorded in each
spec's "Decisions (user, 2026-12-04)" section with its criteria and phases rewritten to them. All
six are closed, the last on 2026-12-17:

| Spec | Now | What was decided |
|------|-----|------------------|
| [MUX-215](../completed/MUX-215-non-reproducible-test-sh-failures-and-lost-failing-output.md) | closed 2026-12-05 at 17/17 | PR #196's order-dependent flake (`stubSpawnWindow` / `graphSpawnWakeFn`) is accepted as the identification of the 2026-11-13 failures — accepted, not proven. Criteria 3 and 4 and Phase 2 ticked against it; Phase 3 and criterion 2 remain |
| [MUX-241](../completed/MUX-241-no-watchdog-recovers-a-frozen-but-alive-agent.md) | closed 2026-12-05 at 41/41 | Freeze signal: pane static while the agent reads as active **and** it holds an unread or unanswered message. Recovery automatic and capped: frozen 5 min → resume-first restart, at most 2 per agent per hour, then stop and alert edit; edit never auto-restarted. The hook guard warns, not denies, on a blocking foreground command in a non-watch pane |
| [MUX-243](../completed/MUX-243-a-halt-that-halts.md) | closed 2026-12-16 at 34/34 | A `muxcode halt <role>` command; stops in-flight tasks, the pending inbox and the running turn, the agent left alive and idle; a graph-owned run parks at a gate naming the halt; the user and edit may halt; a halted Claude role relaunches fresh, not `--resume` |
| [MUX-244](../completed/MUX-244-negative-control-deletion-is-not-checked.md) | closed 2026-12-16 at 22/22 | Option B: a diff check run in review over comment-tagged control tests. A removed tagged test or a changed assertion in one is a must-fix (review `EXIT=1`) unless the same diff adds a tagged replacement |
| [MUX-245](../completed/MUX-245-a-worker-certifies-its-own-change.md) | closed 2026-12-17 at 12/12 | Prose only — `CLAUDE.md`, `agents/code-reviewer.md`, edit's definition; no mechanical form. The mechanical-form items are ticked as not built |
| [MUX-250](../completed/MUX-250-suite-remedy-under-codex-workspace-write-sandbox.md) | closed 2026-12-17 at 21/21 | Both: fix each fixture where the refused operation is incidental, skip the rest by name with the sandbox as the reason, `./test.sh`'s summary counting skips. Detection by a probe of the refused operation, not an environment marker or `MUXCODE_CODEX_SANDBOX` |

MUX-223 and MUX-225 were parked at filing and unparked 2026-11-14 once the user's decisions,
relayed by edit, were recorded in each spec.

MUX-247 was parked 2026-11-29 by plan, not on a user decision, and unparked 2026-11-30 on the
user's request relayed by edit to run and ship its Phase 1. Closed the same day at 25/25, diagnosed and not
fixed: 15 of the ticks are its remedy — 10 steps and five criteria — deferred to MUX-250, a split
that was edit's call and is flagged for the user. The other ten are one criterion, Phase 1 and
its integration test, all done.

## Unparked 2026-11-15

On the user's decisions, relayed by edit and recorded in each spec with its criteria and phases
rewritten to them:

| Spec | Now | What was decided |
|------|-----|------------------|
| MUX-170 | closed 2026-11-16 at 14/14 | Keep MUX-155's deliver-both for another sender's request; a `daemon` task is a node's own by run id and node id, not payload |
| MUX-145 | closed 2026-11-16 at 49/49 | Refuse at `Send` when nothing can consume the role's inbox — no window, no listener and no headless agent; a window alone is not the test. Owns the refusal; MUX-180 owns notify, cap and workflow |
| MUX-175 | closed 2026-11-16 at 23/23 | Suppress a response that exactly matches (case, whitespace and punctuation folded; numbers kept) the previous one on the same pair and action within 300 s; no count cap; sender told `NOT SENT`; a reply to an open tracked request is exempt |
| MUX-180 | closed 2026-11-16 at 25/25 | Cap 50 per role, refuse past it, drop nothing; the workflow does not transition to a role with no consumer; divided with MUX-145 as above, kept as two specs |
| MUX-184 | closed 2026-11-16 at 52/52 | Proof by argv session name (since 2026-11-16 including the legacy `inbox-listener.sh` script path, which is reaped) or a recorded pid still naming the same process, no environment probe; automatic at every launch (`MUXCODE_ORPHAN_REAP=0`); `escabs` servers in scope; the daemon stops its children on TERM/INT, not on re-exec; MUX-147's and MUX-156's reaper phases point to it |

## Unparked 2026-11-24

On the user's decisions, relayed by edit and recorded in each spec's "Decisions (user, 2026-11-24)"
section, with criteria and phases rewritten to them. All have since closed:

| Spec | At | What was decided |
|------|----|------------------|
| [`MUX-124`](../completed/MUX-124-lifecycle-since-truncated-by-limit.md) | closed 2026-11-27 at 19/19 | `--since` implies no limit unless `--limit` is explicit; any truncation prints "showing last N of M" on stderr |
| [`MUX-173`](../completed/MUX-173-prompt-profile-no-discovery-affordance.md) | closed 2026-11-28 at 15/15 | Add `Bash(muxcode help*)` and bare `Bash(muxcode)` to the prompt profile only, with an allowed-set test and negative control. Built differently on edit's calls, not confirmed by the user: bare `muxcode` is not admitted (it opens the launcher) and patterns take the pair form |
| [`MUX-188`](../completed/MUX-188-spawn-worker-launch-sends-edit-a-stray-startup-request.md) | closed 2026-11-27 at 21/21 | A spawn worker gets no startup bootstrap; the launch skips it for a `spawn-*` role. Widened by the user 2026-11-27: the worker launch also skips the base role's task clearing and launch stamps |
| [`MUX-194`](../completed/MUX-194-stale-reload-marker-cleanup-breaks-exclusive-lock.md) | closed 2026-11-28 at 25/25 | The heartbeat already shipped (owner token, renewal — MUX-139). Restated to the leftover: `diagnose` reads a freshly renewed marker as a relaunch in progress; `writeReloadMarker` test-only; a lifecycle row on stale removal |
| [`MUX-143`](../completed/MUX-143-run-carries-two-phase-identities.md) | closed 2026-11-27 at 33/33 | Split in two: Defect A blesses `### Deferred` as the deferral mechanism, landing with MUX-130; Defect B warns, never refuses, when launch intent and derived phase disagree |
| [`MUX-130`](../completed/MUX-130-spec-phase-parsing-semantics.md) | closed 2026-11-27 at 55/55 | Phases are `### Phase N` under `## Implementation` only; duplicate phase numbers warn at dispatch; a deliberately open item holds the loop and the gate text says so. Phase 4 rewritten around MUX-183. Added by the user 2026-11-27: a spec with no implementation section is never commit-ready |
| [`MUX-210`](../completed/MUX-210-graph-tui-script-narrow-pane-flat-fallback-and-failed-first-order-fail.md) | closed 2026-11-29 at 24/24 | Width overflow wraps in step order with no line wider than the pane, header included; the flat fallback is pinned through height overflow |
| [`MUX-111`](../completed/MUX-111-harness-reply-miscorrelation.md) | closed 2026-11-28 at 31/31 | Each request in a batch gets its own reply; self-messages filtered. The script skips its model section without Ollama. As shipped one conversation answers the batch and the same text goes to each request; the startup bootstrap is exempt from the filter on edit's call; the model section has never run |
| [`MUX-110`](../completed/MUX-110-harness-startup-tool-loop-exhaustion.md) | closed 2026-11-28 at 26/26 | Exhaustion terminal state and its lifecycle event ship now; harness roles get a closed-form startup message, wording validated where Ollama runs. As shipped the wording has never met a model: no Ollama here, so criterion 2 and the bounded-call check were deferred to MUX-249 and criterion 7 restated, on edit's call |
| [`MUX-008`](../completed/MUX-008-unverified-daemon-auto-restart.md) | closed 2026-11-27 at 24/24 | Orphan detection dropped; the scope was verifying old-process exit and post-launch readiness inside `scrapeAndRelaunch`, a failure returning an error. Edit stays resume-only. As shipped the waits run inside the daemon's poll loop under a keepalive heartbeat |
| [`MUX-190`](../completed/MUX-190-codex-agent-drops-a-consumed-request-after-a-guard-denial.md) | closed 2026-11-27 at 22/22 | Re-drive once per task with the guard-denial text, refused on a working pane; else alert edit naming task and node. As shipped a Codex or OpenCode agent always takes the alert: the re-drive road reaches Claude only |
| [`MUX-150`](../completed/MUX-150-verify-spec-names-last-routed-batch.md) | closed 2026-11-27 at 27/27 | Gate the analyze hook by path (`docs/`); the change set is what moved since the last verification. Gated on all of `docs/` by prefix; as a consequence the analyze role hears nothing about documentation edits |
| [`MUX-151`](../completed/MUX-151-display-width-runes-not-cells.md) | closed 2026-11-28 at 32/32 | Ambiguous-width characters are 1 cell; the table lives in `bus` with `tui` delegating |
| [`MUX-231`](../completed/MUX-231-rename-session-strands-a-live-session.md) | closed 2026-11-29 at 31/31 | Detect a rename (`session-renamed` row and an edit alert with the remedy) and route the bare-name callers through one exact-match helper |
| [`MUX-160`](../completed/MUX-160-tmp-go-cache-leak-unclearable-pressure.md) | closed 2026-11-27 at 32/32 | Decision 1 settled (test already granted, no sandbox by default); age floor only; stop until the footprint changes, 30 min ceiling. Shipped the accounting fix, a `disk-pressure-unclearable` event and the back-off; the re-measure found no `/tmp` Go cache on either road, so the removal stage was not built |
| [`MUX-181`](../completed/MUX-181-graph-atlassian-write-judged-on-configuration-not-gate.md) | closed 2026-11-24 at 28/28 | One verifier at the send beside `CheckCommitAuthorityForMessage`, keyed on raw sender `daemon` plus the run and node's gate approval. Owns the verifier |
| [`MUX-165`](../completed/MUX-165-gated-jira-write-declined-by-requester-rule.md) | closed 2026-11-24 at 20/20 | Same seam as MUX-181; owns plan's rule change (`agents/planner.md`), which landed with MUX-181 |
| [`MUX-157`](../completed/MUX-157-role-boundary-an-agent-can-ignore.md) | closed 2026-11-25 at 28/28 | `validationRoles` is build, test and review only, enforced by the hook guard and OpenCode `DenyTools`; the Codex sandbox criterion dropped. Three parts split out: MUX-243, MUX-244, MUX-245 |
| [`MUX-197`](../completed/MUX-197-guard-and-allowlist-bypassable-by-command-shape.md) | closed 2026-11-28 at 22/22 | The user's choice: accept and document the guard's shape gaps — the guard is a delegation nudge, bus authority checks are the boundary; the local-LLM allowlist matches plain commands only. Edit's calls in the run, not confirmed by the user: plain is the `exceptApplies` shape; no plain form means a recorded limit; a JSON escape for `$` in `graph create` |
| [`MUX-166`](../completed/MUX-166-run-builds-on-stale-base-no-freshness-gate.md) | closed 2026-11-25 at 40/40 | The user's choice: gate at 5 commits behind `origin/main` by default, `MUXCODE_FRESHNESS_MAX_BEHIND` to change it; overlap always gates. Widened on the user's decision of 2026-11-25 to templates 55, 60, 80 and 90 |
| [`MUX-185`](../completed/MUX-185-history-row-provenance-declared-not-proven.md) | closed 2026-11-24 at 43/43 | One-line shortcut threat model; witness corroboration plus guard, daemon secret deferred; history files under any bus dir; `actor` is person or agent only; rely on `since`, no migration |
| [`MUX-010`](../completed/MUX-010-delegation-message-hygiene.md) | closed 2026-11-28 at 39/39 | Split: this spec keeps the hygiene half — `--payload-file` and stdin, a `--wait` stderr heartbeat about every 30 s, a louder warning, opt-in `MUXCODE_SEND_STRICT`, `--track` documented as the default. The frozen-agent watchdog is MUX-241. As shipped the typed wakes also flatten newlines and `FormatMessage` indents continuation lines, both found by the spec's own survey; the strict-mode off values are edit's call |

Points the rewrites left for a spec's own first phase, none of them a parked-grade decision:
MUX-231 (detect by tmux hook or daemon poll; what the five remote-control callers of
`TmuxHasSession` do), MUX-150 (all of `docs/` or Markdown only), MUX-008 (what proves readiness for
a non-Claude provider), MUX-151 (whether `narrowRune` derives from the new table). MUX-130 records
that the 2026-08-31 contiguous-prefix decision was not adopted by MUX-183 and leaves it out.
MUX-181 and MUX-165 cover `issue-write` as well as the Atlassian actions, because the validator's
list (`gatedTrackerWriteActions`) does — wider than the decision's wording.

## Closed 2026-11-24 as overtaken

On the user's decisions, relayed by edit. Each is in `completed/` reading
`Complete — closed as overtaken`: nothing was built under it, and its open boxes record what it
asked for. Its "Decisions (user, 2026-11-24)" section says what overtook it and what was left:

| Spec | Issue | Why |
|------|-------|-----|
| [`MUX-135`](../completed/MUX-135-spawn-seed-record-gc-strands-completion.md) | closed #113 | `spawnHasResponded` falls back to the worker's reply in the session log (MUX-195). No follow-up: negative controls exist; a rotated log is untested |
| [`MUX-153`](../completed/MUX-153-codex-test-agent-cannot-run-the-suite.md) | closed #120 | No test binds a socket; Codex runs unsandboxed by default. The guard continues as MUX-238. The suite never ran under the Codex sandbox |
| [`MUX-152`](../completed/MUX-152-test-sh-hides-modules-after-first-failure.md) | closed #119 | Overtaken by MUX-174; `test.sh` keeps stop-at-first-failure, by decision |
| [`MUX-191`](../completed/MUX-191-bus-dir-subcommand-does-not-exist-but-agents-are-told-to-use-it.md) | closed #145 | `muxcode bus-dir` exists since MUX-208 |
| [`MUX-032`](../completed/MUX-032-loop-detector-granularity.md) | closed #32 | The recorded false alerts no longer fire; reopen as a new spec on a recorded tuple-pass false positive |
| [`MUX-123`](../completed/MUX-123-stall-watchdog-selective-misses.md) | closed #110 | Evidence gone, watchdog reworked; a narrow spawn-role regression spec only if such a test fails |
| [`MUX-127`](../completed/MUX-127-review-completion-routing.md) | closed #112 | Review-to-fix edges are in the templates; the refire fixed by MUX-007, MUX-172, MUX-219. The `Validate()` rule continues as MUX-239 |
| [`MUX-112`](../completed/MUX-112-idle-task-rescue-closes-live-work.md) | closed #46 | Closure is advisory since MUX-182. Gating the rescue on live background work continues as MUX-240 |
| [`MUX-120`](../completed/MUX-120-spawn-worker-never-woken-for-seeded-task.md) | closed #108 | Readiness-gated wake shipped; dirty worktree preserved; graph spawns take no worktree. Decisions recorded: fix at both source and daemon; dirty worktree refuses and alerts |
| [`MUX-147`](../completed/MUX-147-process-leak-and-memory-footprint.md) | [#116](https://github.com/mkober/muxcode/issues/116) left open | Split and closed: reaper to MUX-184, script cleanup to MUX-233/235/236, no harness self-exit, idle eviction deferred. The footprint continues as MUX-242, which now carries the issue |
