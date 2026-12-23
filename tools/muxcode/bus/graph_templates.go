package bus

import "strings"

// builtinGraphJSON holds the built-in graph templates, keyed by name.
// These are tier 3 of template resolution (project > user > builtin) and
// every entry must pass Graph.Validate() — pinned by TestBuiltinGraphTemplatesValidate.
//
// ${spec} in node messages is replaced at execution time with what the
// run is driving — for spec-driven templates that is the active spec and
// its current phase. ${intent} is the former name and still expands, so
// templates saved against it keep working. ${spec_title} is the spec's key
// and title without that launch-time phase — what a PR is named after.
//
// 70-pr-local-review deliberately keeps ${intent}: there the argument is a
// PR number, not a spec, and ${spec} would misname it.
var builtinGraphJSON = map[string]string{
	"30-build-test-review": `{
  "name": "30-build-test-review",
  "description": "Standard build, test, review pipeline as a reusable subgraph",
  "start": "build",
  "nodes": [
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch"},
    {"id": "findings-gate", "type": "wait_human", "message": "The review returned findings, and this pipeline has no fix step — read them in the review node's output (muxcode graph status <run>), fix them by hand, then approve to close the run. Approving releases nothing further"}
  ],
  "edges": [
    {"from": "build", "to": "test"},
    {"from": "test", "to": "review"},
    {"from": "review", "to": "findings-gate", "outcome": "failure"}
  ]
}`,

	"50-spec-to-pr": `{
  "name": "50-spec-to-pr",
  "description": "Walk the active spec phase by phase in one run: implement, build/test, review (findings route to fix), update the spec, gated per-phase commit, loop; stuck phases gate-and-ask; then close out the spec (Complete, completed/, backlog.md) — a refused close-out sends a worker after the open items and retries — before a final gate covers push and PR",
  "requires_spec": true,
  ` + trackerNoticeJSON + `
  "start": "tracker-resolve",
  "nodes": [
    ` + trackerConsentNodes() + `,
    ` + trackerStageNode("tracker-started", "Stage STARTED: move the story to In Progress and comment that work started on it in this run; comment on the epic that the story started, and move the epic to In Progress only if it is in a not-started status; comment on the GitHub issue that work started.") + `,
    ` + withWritesDocs(trackerStageNode("tracker-subtasks", trackerSubtasksWork+" Then move the subtask of ${current_phase} to In Progress.")) + `,
    ` + trackerStageNode("tracker-phase-done", "Stage PHASE COMMITTED for ${committed_phase}: move its subtask (the doc's Tracker section names it) to Done; if this phase changed the active requirements doc (muxcode spec get) materially, update the story description to match it, keeping content the doc does not cover; then, if a phase of the doc still has open items, move the subtask of the first such phase to In Progress.") + `,
    ` + trackerStageNode("tracker-pr-opened", "Stage PR OPENED: move the story to In Review; comment the PR link on the story, on the epic and on the GitHub issue. The PR step reported: ${output:push-pr}."+postCommitNoWrites) + `,
    {"id": "branch-check", "type": "condition", "conditions": {"spec_branch": true}},
    {"id": "branch-gate", "type": "wait_human", "message": "The current branch is not the active spec's branch (${spec}) — phase commits would land on it. Approve creating and switching to the spec's <id>-<slug> branch, carrying the working tree, or cancel the run"},
    {"id": "create-branch", "type": "send", "role": "commit", "action": "checkout", "message": "Create and switch to the branch for the active spec ${spec}: name it after the spec's filename without .md (its <id>-<slug>), branched from the current HEAD and carrying every uncommitted change (git switch -c <name>); if that branch already exists, switch to it instead. Do not commit or push. Report the branch name"},
    {"id": "refresh", "type": "condition", "conditions": {"branch_behind": {}, "upstream_touches_spec_files": false}},
    {"id": "sync-gate", "type": "wait_human", "message": "The branch is stale against origin/main — ${output:refresh}. Approve syncing: the commit agent fetches origin and rebases onto origin/main (a conflict aborts the rebase and parks the run with the conflict list), then freshness is measured again. Or cancel the run"},
    {"id": "sync", "type": "send", "role": "commit", "action": "rebase", "message": "Sync this branch with main: run muxcode sync-main as one standalone command in the repository and reply with its output verbatim — it fetches origin, rebases with --autostash onto origin/main, aborts a conflicting rebase, keeps uncommitted changes whose restore conflicted in the stash it names, and ends with the EXIT=<n> this node routes on. Do not resolve conflicts, drop a stash, commit or push"},
    {"id": "sync-conflict", "type": "wait_human", "never_auto_approve": true, "message": "The sync onto origin/main did not complete, or finished with nothing proving it did — ${output:sync}. Resolve it by hand: fix the conflicting files, leave no rebase in progress and no unmerged paths, and restore and drop any stash the report names. Then approve to measure freshness again, or cancel the run"},
    {"id": "implement", "type": "spawn", "role": "edit", "message": "Implement the active requirements spec's ${current_phase} (run: ${spec}). The phase is derived from the spec — if it is already complete, verify and report rather than re-implementing. Before reporting, if the phase has an integration script, run it through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id", "message_no_open_phase": "No phase of the active requirements spec has an open item (run: ${spec}). ${phase_hold} Implement no new phase: verify the spec against the tree and report what, if anything, is left. Before reporting, if the spec has an integration script, run it through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "fix", "type": "spawn", "role": "edit", "message": "Fix the reported build, test, or review failure in ${current_phase} (run: ${spec}). A review failure means every must-fix and should-fix it lists — read its findings file when it names one. Verify the fix the way the reviewer will: run the phase's integration script through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id in your report. THE FAILURE TO FIX: ${failure_report}", "message_no_open_phase": "Fix the reported build, test, or review failure in the active requirements spec's work (run: ${spec}) — no phase of it has an open item. ${phase_hold} A review failure means every must-fix and should-fix it lists — read its findings file when it names one. Verify the fix the way the reviewer will: run the spec's integration script through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id in your report. THE FAILURE TO FIX: ${failure_report}"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch"},
    {"id": "update-spec", "type": "send", "role": "plan", "action": "verify-spec", "message": "Verify the implemented changes against the active requirements spec and check off completed criteria and steps of ${current_phase} — the commit gate follows, so the spec must reflect reality before it. The worker's report for this phase follows; if it names a handoff or decision file, read that file and record what it carries — a decision the user already made is not yours to re-open, and a phase whose work is a decision rather than code is verified from that record. WORKER REPORT: ${output:implement}", "message_no_open_phase": "Verify the implemented changes against the active requirements spec and check off completed criteria and steps — no phase of it has an open item. ${phase_hold} The commit gate follows, so the spec must reflect reality before it. The worker's report follows; if it names a handoff or decision file, read that file and record what it carries — a decision the user already made is not yours to re-open. WORKER REPORT: ${output:implement}"},
    {"id": "phase-check", "type": "condition", "conditions": {"spec_phase_committable": "commit"}},
    {"id": "phase-gate", "type": "wait_human", "message": "Approve committing ${completed_phase}: the phase's work plus its spec update (commit only — push and PR wait for the final gate)"},
    {"id": "commit", "type": "send", "role": "commit", "action": "commit", "guard": "phase-progress", "message": "Stage and commit the work and spec update for ${completed_phase} (no push)"},
    {"id": "loop-check", "type": "condition", "conditions": {"spec_phases_remaining": true}},
    {"id": "stuck-gate", "type": "wait_human", "message": "The current phase did not complete this iteration — its commit was not attempted. ${phase_hold} Approve retrying the phase, or cancel the run to stop"},
    {"id": "close-spec", "type": "send", "role": "plan", "action": "close-spec", "guard": "spec-complete", "message": "Every phase is complete — close out the active requirements doc ONLY if every acceptance criterion and phase step is checked: set its status Complete, move it to docs/requirements/completed/ (a plain file move, not git mv — push-pr stages it), update its row in docs/requirements/backlog/backlog.md and every cross-reference to the old path, clear the active spec, and report the new path. Any item still open = refuse and report the open items"},
    {"id": "criteria", "type": "spawn", "role": "edit", "message": "Every phase of the active spec (run: ${spec}) is done, but its close-out was refused — these items are still open: ${output:close-spec}. Satisfy each one: write the code or test it needs, or run the verification it names through the run agent (muxcode send run run \"bash scripts/test-<x>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and task id. Commit nothing — the final gate commits your work with the close-out — and never tick a box yourself: plan checks the spec after review. If an item cannot be met, say exactly why. If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}"},
    {"id": "close-build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "close-test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "close-review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch"},
    {"id": "close-verify", "type": "send", "role": "plan", "action": "verify-spec", "message": "The active spec's close-out was refused and an acceptance worker has worked the open items. Check off every acceptance criterion and phase step its report below shows met, naming every item that stays open — the close-out is retried next. If the report names a handoff or decision file, read that file and record what it carries. ACCEPTANCE WORKER REPORT: ${output:criteria}"},
    {"id": "final-gate", "type": "wait_human", "message": "All phases complete and the spec closed out (status Complete, moved to completed/, backlog.md updated) — approve committing the close-out with any acceptance work it needed, pushing the branch and creating the PR"},
    {"id": "push-pr", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the spec close-out (the move to docs/requirements/completed/ and the backlog.md update) together with any uncommitted work the close-out's acceptance worker left — ` + ownWritesReport + ` — then push the branch and create a PR titled exactly \"${spec_title}\" covering every phase of the spec. If the closed-out spec has a **Tracking:** line naming a GitHub issue, put Closes #<that issue number> on its own line in the PR body so the issue links to the PR and closes on merge"},
    ` + storyWorkNodes("") + `,
    ` + unverifiedStepGate("create-branch", "refresh") + `,
    ` + unverifiedStepGate("commit", "tracker-phase-done") + `,
    ` + unverifiedStepGate("push-pr", "tracker-pr-opened") + `
  ],
  "edges": [
    ` + trackerConsentEdges("tracker-started") + `,
    ` + trackerStageEdges("tracker-started", "tracker-subtasks") + `,
    ` + trackerStageEdges("tracker-subtasks", "branch-check") + `,
    {"from": "branch-check", "to": "refresh"},
    {"from": "branch-check", "to": "branch-gate", "outcome": "failure"},
    {"from": "branch-gate", "to": "create-branch"},
    {"from": "create-branch", "to": "refresh"},
    ` + unverifiedStepEdges("create-branch", "refresh") + `,
    {"from": "refresh", "to": "implement"},
    {"from": "refresh", "to": "sync-gate", "outcome": "failure"},
    {"from": "sync-gate", "to": "sync"},
    {"from": "sync", "to": "refresh", "max_iterations": 3},
    {"from": "sync", "to": "sync-conflict", "outcome": "failure"},
    {"from": "sync", "to": "sync-conflict", "outcome": "unknown"},
    {"from": "sync-conflict", "to": "refresh", "max_iterations": 3},
    {"from": "implement", "to": "build"},
    {"from": "build", "to": "test"},
    {"from": "build", "to": "fix", "outcome": "failure"},
    {"from": "test", "to": "review"},
    {"from": "test", "to": "fix", "outcome": "failure"},
    {"from": "fix", "to": "build", "max_iterations": 3},
    {"from": "review", "to": "update-spec"},
    {"from": "review", "to": "fix", "outcome": "failure"},
    ` + storyWorkEdges() + `,
    {"from": "update-spec", "to": "phase-check"},
    {"from": "phase-check", "to": "phase-gate"},
    {"from": "phase-check", "to": "stuck-gate", "outcome": "failure"},
    {"from": "phase-gate", "to": "commit"},
    {"from": "commit", "to": "tracker-phase-done"},
    ` + trackerStageEdges("tracker-phase-done", "loop-check") + `,
    {"from": "commit", "to": "stuck-gate", "outcome": "failure"},
    ` + unverifiedStepEdges("commit", "tracker-phase-done") + `,
    {"from": "stuck-gate", "to": "refresh", "max_iterations_from_spec": true, "resets_iterations": ["fix->build", "sync->refresh", "sync-conflict->refresh", ` + storyWorkLoops + `]},
    {"from": "loop-check", "to": "refresh", "max_iterations_from_spec": true, "resets_iterations": ["fix->build", "sync->refresh", "sync-conflict->refresh", ` + storyWorkLoops + `]},
    {"from": "loop-check", "to": "close-spec", "outcome": "failure"},
    {"from": "close-spec", "to": "final-gate"},
    {"from": "close-spec", "to": "criteria", "outcome": "failure", "max_iterations": 2},
    {"from": "criteria", "to": "close-build"},
    {"from": "close-build", "to": "close-test"},
    {"from": "close-build", "to": "criteria", "outcome": "failure", "max_iterations": 2},
    {"from": "close-test", "to": "close-review"},
    {"from": "close-test", "to": "criteria", "outcome": "failure", "max_iterations": 2},
    {"from": "close-review", "to": "close-verify"},
    {"from": "close-review", "to": "criteria", "outcome": "failure", "max_iterations": 2},
    {"from": "close-verify", "to": "close-spec"},
    {"from": "close-verify", "to": "close-spec", "outcome": "failure"},
    {"from": "close-verify", "to": "close-spec", "outcome": "unknown"},
    {"from": "final-gate", "to": "push-pr"},
    {"from": "push-pr", "to": "tracker-pr-opened"},
    ` + unverifiedStepEdges("push-pr", "tracker-pr-opened") + `
  ]
}`,

	"55-defect-backlog-loop": `{
  "name": "55-defect-backlog-loop",
  "description": "Work the backlog's prioritized defects one after another: activate the highest-ranked open defect spec, implement all its open phases in one pass on main's working tree, then one build/test/review over the whole defect (fix loops; a phase left open loops back), close it out, then one gate per defect ships it unattended — branch, commit, rebase, push, PR, CI and review-comment fixes, merge — and the loop takes the next defect. Completes when none remain; capped at the backlog's defect count. Launch with --auto-approve to have the daemon approve its gates, leaving only the resolve-by-hand gates for a person",
  "auto_approvable": true,
  "tracker_notice": "` + defectIssueRules + `Comment on it that the defect loop has stopped and needs a person — no status change.",
  "start": "tracker-consent",
  "nodes": [
    {"id": "tracker-consent", "type": "wait_human", "tracker_consent": true, "tracker_scope": "` + TrackerScopeDefectIssues + `", "message": "Approve keeping each defect's GitHub issue in step for this whole loop — one approval covers every issue comment the loop makes: when a defect starts, when its PR opens, and if the run fails or waits for a person. Each write goes only to the active defect spec's tracking issue, which its PR's Closes line closes on merge. It touches no Jira and releases no commit"},
    ` + defectIssueStageNode("issue-started", "Comment on it that the defect loop started working this defect in this run.") + `,
    ` + defectIssueStageNode("issue-pr-opened", "Comment on it with the PR link. The ship step reported: ${output:ship}."+postCommitNoWrites) + `,
    {"id": "preflight", "type": "send", "role": "commit", "action": "pr-read", "message": "Report, WITHOUT changing anything, the current branch (git branch --show-current) and the working tree status (git status --short). If the current branch is main, your reply MUST contain the literal token ON-MAIN; otherwise it must not. A completed read exits zero either way"},
    {"id": "on-main", "type": "condition", "conditions": {"output_token": "ON-MAIN"}},
    {"id": "main-gate", "type": "wait_human", "message": "This checkout is not on main — the defect loop works each defect on main and creates its branch only at ship time. Approve switching to main with git and pulling origin/main, or cancel the run"},
    {"id": "to-main", "type": "send", "role": "commit", "action": "checkout", "message": "Switch to main (git switch main), then pull it (git pull --rebase origin main), as separate commands. If uncommitted changes block the switch, change nothing, report them and exit non-zero. Report the branch and HEAD sha"},
    {"id": "select", "type": "send", "role": "plan", "action": "defect-select", "message": "Choose the next defect for this loop and make it the active spec. Resume first: if a spec from the 'Defects — prioritized' table of docs/requirements/backlog/backlog.md is in docs/requirements/drafts/ with status In Progress, set it active (muxcode spec set <path>) and pick nothing else. Otherwise take the best-ranked row (#1 first) whose spec file is in docs/requirements/backlog/, is not listed under Parked, and whose 'Depends on' entries are all done (a link into ../completed/, or —; ⇄ marks a peer, not a blocker). Move that spec to docs/requirements/drafts/ (a plain file move, not git mv — the ship step stages it), set its Status to In Progress, list it in backlog.md's In progress table, and set it active with muxcode spec set <new path>. Commit nothing. Then reply with the literal token DEFECT-ACTIVATED followed by its id, title and path. If no row qualifies, clear the active spec (muxcode spec clear) and reply with the literal token NO-DEFECTS-REMAINING, naming why each remaining row was skipped. A completed selection exits zero either way"},
    {"id": "activated", "type": "condition", "conditions": {"output_token": "DEFECT-ACTIVATED"}},
    ` + freshnessCheckNodes("", "main") + `,
    {"id": "finish", "type": "send", "role": "plan", "action": "defect-loop-done", "uncommitted_ok": "reached only when the selection activated no defect, so it wrote nothing", "message": "The defect loop's selection started no defect. Its report: ${output:select}. If that report carries NO-DEFECTS-REMAINING the backlog is worked through: confirm it and exit zero, which completes the run. If it does not, the selection broke rather than ran dry: say what it reported and exit non-zero, so the run fails instead of reading as finished. Change nothing"},
    {"id": "implement", "type": "spawn", "role": "edit", "message": "Implement the active requirements spec — the defect this loop is working (muxcode spec get names it) — starting at ${current_phase} and continuing through EVERY later open phase in order, in this one pass: the graph runs one build, test and review over the whole defect once you report, not one per phase. A phase already complete is verified, not re-implemented. A phase that cannot proceed — it waits on a user decision, or on a phase you could not finish — stops the pass there: report how far you got and why. Work on the current branch and commit nothing: the graph branches, commits and ships once every phase is done. A defect you find while working is fixed here, in this run, and named in your report — never filed as a new spec or issue: this loop works through the backlog, it does not grow it. Before reporting, run every integration script the phases you implemented name through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id. Your report lists each phase you implemented with its steps, so plan can tick them all", "message_no_open_phase": "No phase of the active requirements spec — the defect this loop is working (muxcode spec get names it) — has an open item. ${phase_hold} Implement no new phase: verify the spec against the tree and report what, if anything, is left. Work on the current branch and commit nothing: the graph branches, commits and ships once every phase is done. A defect you find while working is fixed here, in this run, and named in your report — never filed as a new spec or issue: this loop works through the backlog, it does not grow it. Before reporting, if the spec has an integration script, run it through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "fix", "type": "spawn", "role": "edit", "message": "Fix the reported build, test, or review failure in the active defect spec's work — the implement pass covers every open phase from ${current_phase} on, so the failure may sit in any of them. A review failure means every must-fix and should-fix it lists — read its findings file when it names one. A defect you find while working is fixed here, in this run, and named in your report — never filed as a new spec or issue: this loop works through the backlog, it does not grow it. Commit nothing. Verify the fix the way the reviewer will: run the phase's integration script through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id in your report. THE FAILURE TO FIX: ${failure_report}", "message_no_open_phase": "Fix the reported build, test, or review failure in the active defect spec's work — no phase of it has an open item. ${phase_hold} A review failure means every must-fix and should-fix it lists — read its findings file when it names one. A defect you find while working is fixed here, in this run, and named in your report — never filed as a new spec or issue: this loop works through the backlog, it does not grow it. Commit nothing. Verify the fix the way the reviewer will: run the spec's integration script through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and its task id in your report. THE FAILURE TO FIX: ${failure_report}"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch — the whole defect, every phase the worker implemented in this pass.` + prRiskChecklist + `"},
    {"id": "update-spec", "type": "send", "role": "plan", "action": "verify-spec", "message": "Verify the implemented changes against the active requirements spec and check off the completed criteria and steps of every phase the worker's report below covers — not whichever phase is open now, since the worker may already have had its phases ticked — and any acceptance criterion the acceptance worker's report shows met, naming every item that stays open. If a report names a handoff or decision file, read that file and record what it carries. PHASE WORKER REPORT: ${output:implement} ACCEPTANCE WORKER REPORT (empty until close-out is first refused): ${output:criteria}"},
    {"id": "phases-left", "type": "condition", "conditions": {"spec_phases_remaining": true}},
    {"id": "close-spec", "type": "send", "role": "plan", "action": "close-spec", "guard": "spec-complete", "message": "Every phase of the active defect spec is complete — close it out ONLY if every acceptance criterion and phase step is checked: set its status Complete, move it to docs/requirements/completed/ (a plain file move, not git mv — the ship step stages it), take its row out of the Defects table and the In progress table of docs/requirements/backlog/backlog.md, renumber the remaining defect ranks, add it to the completed id registry, update every cross-reference to the old path, then point the active spec at the new path (muxcode spec set <new path>) — the ship step names the branch and PR from it. Report its id, title and new path. Any item still open = refuse and report the open items"},
    {"id": "criteria", "type": "spawn", "role": "edit", "message": "Every phase of the active defect spec is done, but its close-out was refused — these items are still open: ${output:close-spec}. Satisfy each one: write the code or test it needs, or run the verification it names through the run agent (muxcode send run run \"bash scripts/test-<x>.sh\" --wait — never go test, the graph's test node owns the suite) and quote its counts and task id. Commit nothing, and never tick a box yourself: plan checks the spec after review. If an item cannot be met, say exactly why. If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}. A defect you find while working is fixed here, in this run, and named in your report — never filed as a new spec or issue: this loop works through the backlog, it does not grow it"},
    {"id": "ship-gate", "type": "wait_human", "message": "Defect fixed, reviewed, green and closed out on the working tree: ${output:close-spec} — approve shipping it unattended: create its branch, commit, rebase onto origin/main, push and open the PR; fix, push and reply to any CI failure or review comment; then, once CI is green with no unresolved comments, merge the PR, delete the branch, update main and move on to the next defect"},
    {"id": "ship", "type": "send", "role": "commit", "action": "commit", "message": "Ship the closed-out defect the active spec names (muxcode spec get): create and switch to a branch named after the spec's filename without .md (its <id>-<slug>), carrying every uncommitted change — if that branch already exists, switch to it. Stage and commit everything uncommitted, the fix and the spec close-out together, with a subject of the spec's id and title (nothing uncommitted = skip the commit). ` + ownWritesReport + ` Fetch origin and rebase the branch onto origin/main; on a conflict run git rebase --abort, report the conflicting files and exit non-zero — never resolve a conflict yourself. Push the branch and create a PR titled exactly '<id> <spec title>' — if the spec has a **Tracking:** line naming a GitHub issue, put Closes #<that issue number> on its own line in the PR body. If a PR already exists for the branch, report it instead of creating another. Report the branch, commit sha, PR number and URL"},
    {"id": "ship-stuck-gate", "type": "wait_human", "never_auto_approve": true, "message": "Shipping the defect failed, or finished with nothing proving it succeeded: ${output:ship} — check the branch, origin and the PR by hand and resolve it (a rebase conflict, a push or PR failure), then approve retrying the commit, rebase, push and PR — the retry switches to an existing branch, skips an empty commit and reports an existing PR — or cancel the run"},
    ` + storyWorkNodes("") + `,
    ` + unverifiedStepGate("to-main", "select") + `,
    ` + unverifiedStepGate("pr-push", "pr-reply") + `,
    ` + unverifiedStepGate("merge", "select") + `,
    ` + ciWatchNodeJSON + `,
    {"id": "ci-green", "type": "condition", "conditions": {"output_token": "CI-GREEN"}},
    ` + prReviewReadNodesJSON + `,
    ` + freshnessCheckNodes("pr-", "This defect's PR branch") + `,
    {"id": "pr-fix", "type": "spawn", "role": "edit", "message": "Fix this defect's PR. The latest CI watch reported: ${output:ci-watch}. If that report lacks CI-GREEN, fix the failing checks it names. If it carries CI-GREEN, CI passed and you are here for review comments — address each one the latest review read listed: ${output:read-comments} — fixing it in the code or declining it with a reason (wrong, or out of scope). If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}. Do not commit, push or reply to comments: the graph does those after you report. Your report MUST list every comment id with what you changed (file:line) or why you declined it, carrying earlier iterations forward, since the reply step reads only your latest report. A defect you find while working is fixed here, in this run, and named in your report — never filed as a new spec or issue: this loop works through the backlog, it does not grow it"},
    {"id": "pr-build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "pr-test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "pr-review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch — the fixes made for the PR's failing CI checks or review comments.` + prRiskChecklist + `"},
    {"id": "pr-push", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the PR fixes, together with this run's own doc writes still uncommitted, push them to the PR branch — with --force-with-lease if a sync rebased it — and report the commit sha (nothing changed = reply nothing to do). ` + ownWritesReport + `"},
    {"id": "pr-reply", "type": "send", "role": "commit", "action": "comment", "message": "Reply to each PR review comment the fix addressed: cite the commit sha for every fix that was pushed, or give the reason for every comment declined. If the fix addressed only failing CI checks, reply nothing to do. The push node reported: ${output:pr-push}. The fix worker reported, per comment: ${output:pr-fix}"},
    {"id": "merge", "type": "send", "role": "commit", "action": "commit", "message": "Merge this branch's PR with the repo's usual merge method (gh pr merge), delete the PR branch, then switch to main and pull it. Report the merge commit sha"}
  ],
  "edges": [
    {"from": "tracker-consent", "to": "preflight"},
    {"from": "preflight", "to": "on-main"},
    {"from": "on-main", "to": "select"},
    {"from": "on-main", "to": "main-gate", "outcome": "failure"},
    {"from": "main-gate", "to": "to-main"},
    {"from": "to-main", "to": "select"},
    ` + unverifiedStepEdges("to-main", "select") + `,
    {"from": "select", "to": "activated"},
    {"from": "activated", "to": "issue-started", "max_iterations_from_backlog": true},
    ` + trackerStageEdges("issue-started", "refresh") + `,
    {"from": "activated", "to": "finish", "outcome": "failure"},
    ` + freshnessCheckEdges("", "implement") + `,
    {"from": "implement", "to": "build"},
    {"from": "build", "to": "test"},
    {"from": "build", "to": "fix", "outcome": "failure"},
    {"from": "test", "to": "review"},
    {"from": "test", "to": "fix", "outcome": "failure"},
    {"from": "fix", "to": "build", "max_iterations": 10},
    {"from": "review", "to": "update-spec"},
    {"from": "review", "to": "fix", "outcome": "failure"},
    ` + storyWorkEdges() + `,
    {"from": "update-spec", "to": "phases-left"},
    {"from": "update-spec", "to": "phases-left", "outcome": "failure"},
    {"from": "update-spec", "to": "phases-left", "outcome": "unknown"},
    {"from": "phases-left", "to": "refresh", "max_iterations_from_active_spec": true, "resets_iterations": ["sync->refresh", "sync-conflict->refresh"]},
    {"from": "phases-left", "to": "close-spec", "outcome": "failure"},
    {"from": "close-spec", "to": "ship-gate"},
    {"from": "close-spec", "to": "criteria", "outcome": "failure", "max_iterations": 2},
    {"from": "criteria", "to": "build"},
    {"from": "ship-gate", "to": "ship"},
    {"from": "ship", "to": "issue-pr-opened"},
    ` + trackerStageEdges("issue-pr-opened", "ci-watch") + `,
    {"from": "ship", "to": "ship-stuck-gate", "outcome": "failure"},
    {"from": "ship", "to": "ship-stuck-gate", "outcome": "unknown"},
    {"from": "ship-stuck-gate", "to": "ship", "max_iterations": 2},
    {"from": "ci-watch", "to": "ci-green"},
    {"from": "ci-green", "to": "read-comments"},
    {"from": "ci-green", "to": "pr-refresh", "outcome": "failure"},
    {"from": "read-comments", "to": "no-comments"},
    {"from": "no-comments", "to": "merge"},
    {"from": "no-comments", "to": "pr-refresh", "outcome": "failure"},
    ` + freshnessCheckEdges("pr-", "pr-fix") + `,
    {"from": "pr-fix", "to": "pr-build", "max_iterations": 4},
    {"from": "pr-build", "to": "pr-test"},
    {"from": "pr-build", "to": "pr-fix", "outcome": "failure"},
    {"from": "pr-test", "to": "pr-review"},
    {"from": "pr-test", "to": "pr-fix", "outcome": "failure"},
    {"from": "pr-review", "to": "pr-push"},
    {"from": "pr-review", "to": "pr-fix", "outcome": "failure"},
    {"from": "pr-push", "to": "pr-reply"},
    ` + unverifiedStepEdges("pr-push", "pr-reply") + `,
    {"from": "pr-reply", "to": "ci-watch", "max_iterations": 3},
    {"from": "merge", "to": "select", ` + nextDefectEdgeAttrs + `},
    {"from": "merge", "to": "merge-unverified", "outcome": "unknown"},
    {"from": "merge-unverified", "to": "select", ` + nextDefectEdgeAttrs + `}
  ]
}`,

	"57-epic-story-loop": `{
  "name": "57-epic-story-loop",
  "description": "Work an epic's assigned stories one after another (intent: the epic's Jira key): one tracker consent and one run approval for the whole epic — no per-story gate — then per story — select it in rank order (an In Progress one first), adopt its existing branch or create one off main, draft or reuse its requirements doc (one phase per subtask), implement every phase in one pass, one build/test/review over the story (fix loops), close it out and ship it unattended — commit, rebase, push, PR, CI and review-comment fixes, merge — and the loop takes the next story, keeping the story, its subtasks and the epic in step. Completes when no story remains; capped at 30 stories. Only a sync conflict, a failed ship, a refused merge or a branch switch carrying the run's own writes onto another story's branch parks for a person. Launch with --auto-approve to have the daemon give the consent and run approval too",
  "auto_approvable": true,
  "requires_jira_intent": true,
  "tracker_notice": "` + storyLoopNotice + `",
  "start": "tracker-resolve",
  "nodes": [
    {"id": "tracker-resolve", "type": "send", "role": "plan", "action": "story-read", "message": "` + epicResolveMessage + `"},
    {"id": "tracked", "type": "condition", "conditions": {"output_token": "TRACKED"}},
    {"id": "resolve-failed", "type": "send", "role": "plan", "action": "story-loop-done", "message": "The tracker resolve for epic ${intent} did not report the epic's items: ${output:tracker-resolve}. The loop cannot run without a resolved, consented story list. Say what the resolve reported and exit non-zero, so the run fails with that reason. Change nothing"},
    {"id": "tracker-consent", "type": "wait_human", "tracker_consent": true, "message": "Approve keeping epic ${intent}'s stories in step for this whole loop — one approval covers every tracker update the loop makes, for every story it works: each story's status (In Progress when work starts, In Review when its PR opens, Done on merge), its description when its requirements doc changes, its subtasks as their phases complete, a comment at each stage and if the run fails or waits for a person, and comments on the epic (never closing it). It creates no subtask and releases no commit. The items: ${output:tracker-resolve}"},
    ` + storyStageNode("tracker-started", "Stage STARTED: move the story to In Progress and comment that this run started work on it; comment on the epic that the story started, and move the epic to In Progress only if it is in a not-started status; move the subtask of the doc's first phase with open items to In Progress.") + `,
    ` + storyStageNode("tracker-phases-done", "Stage PHASES VERIFIED: for each phase of the doc now fully checked, move its subtask, or each of its subtasks, through In Progress to Done, skipping any already Done; then move the subtask of the first phase still open, if any, to In Progress. If the doc changed materially, update the story description to match it, keeping content the doc does not cover.") + `,
    ` + storyStageNode("tracker-pr-opened", "Stage PR OPENED: move the story to In Review; comment the PR link on the story and on the epic. The ship step reported: ${output:ship}."+postCommitNoWrites) + `,
    ` + storyStageNode("tracker-done", "Stage MERGED: move the story to Done and comment the merge on it; comment on the epic that the story is merged. The merge step reported: ${output:merge}."+postCommitNoWrites) + `,
    {"id": "run-gate", "type": "wait_human", "retry_keeps_approval": true, "message": "Approve working every story of epic ${intent} unattended — this one approval releases all of the loop's git work for the whole run, story after story, with no further approval: switch the checkout to main and pull it, adopt a story's existing branch or create its branch off main, sync a stale branch with origin/main, commit the story's work, push it and open its PR, commit, push and reply to CI and review-comment fixes, merge the PR, delete its branch and update main, then take the next story. A file in the working tree this run did not write stops a fresh launch with nothing stashed, and on a retry parks for you to adopt it or stop; the run's own uncommitted work — its doc writes and its workers' changes — passes and its ship commits it; a sync conflict, a failed ship, a refused merge or a branch switch that would carry the run's writes onto another story's branch parks for a person. Your own retry of this run on the same branch and story keeps this approval; any other retry asks again, saying why. Or cancel the run"},
    {"id": "tree-retried", "type": "condition", "conditions": {"run_retried": "preflight"}},
    {"id": "tree-gate", "type": "wait_human", "never_auto_approve": true, "adopts_tree": true, "message": "This run was retried, and the working tree holds files it cannot prove it wrote — preflight reported: ${output:preflight}. Approve adopting them into the story this run works: they become the run's own and its next commit carries them. Or cancel the run to stop with the tree untouched. Nothing is stashed, reset or discarded either way."},
    {"id": "preflight", "type": "send", "role": "commit", "action": "pr-read", "message": "Fetch origin (git fetch origin --prune — it moves no local branch and touches no file), then report, changing nothing else, the current branch (git branch --show-current) and the working tree status with untracked files (git status --porcelain --untracked-files=all). If the current branch is main, your reply MUST contain the literal token ON-MAIN; otherwise it must not. ` + dirtyTreeStops + `"},
    {"id": "on-main", "type": "condition", "conditions": {"output_token": "ON-MAIN"}},
    {"id": "stay-check", "type": "condition", "conditions": {"own_writes": {"pending": true}}},
    {"id": "to-main", "type": "send", "role": "commit", "action": "checkout", "message": "` + cleanTreeCheck + ` Otherwise switch to main (git switch main), then pull it (git pull --rebase origin main), as separate commands. Report the branch and HEAD sha"},
    {"id": "select", "type": "send", "role": "plan", "action": "story-select", "message": "` + storySelectMessage + `"},
    {"id": "selected", "type": "condition", "conditions": {"output_token": "STORY-SELECTED"}},
    {"id": "story-writes", "type": "condition", "conditions": {"own_writes": {"story_from": "select"}}},
    {"id": "switch-gate", "type": "wait_human", "never_auto_approve": true, "message": "The tree holds this run's own uncommitted writes for another spec than the story the loop selected — ${output:story-writes}. The branch step next would carry them onto that story's branch. Commit them on their own story's branch, or set them aside, by hand; then approve going on to the selected story's branch lookup and switch, or cancel the run. Nothing is stashed"},
    {"id": "finish", "type": "send", "role": "plan", "action": "story-loop-done", "message": "The epic story loop's selection started no story. Its report: ${output:select}. If that report carries NO-STORIES-REMAINING the epic is worked through: confirm it, naming each skipped story and why, and exit zero, which completes the run. If it does not, the selection broke rather than ran dry: say what it reported and exit non-zero, so the run fails instead of reading as finished. Change nothing"},
    {"id": "branch-lookup", "type": "send", "role": "commit", "action": "pr-read", "message": "Read-only. The story selection reported: ${output:select}. If that report carries STORY-HAS-BRANCH with a branch name, fetch origin (git fetch origin --prune — it moves no local branch and touches no file) and confirm the branch exists locally or on origin (git branch --list <name> and git ls-remote --heads origin <name>): if it does, your reply MUST contain the literal token STORY-HAS-BRANCH followed by the branch name, where it is (local, origin or both) and the tip sha of each copy (git rev-parse <name> and origin/<name>). If the report names no branch, or the branch is in neither place, reply NO-BRANCH and do not write the has-branch token at all. Change nothing else. A completed read exits zero either way"},
    {"id": "has-branch", "type": "condition", "conditions": {"output_token": "STORY-HAS-BRANCH"}},
    {"id": "adopt-branch", "type": "send", "role": "commit", "action": "checkout", "message": "Adopt the selected story's existing branch. The branch lookup reported: ${output:branch-lookup}. ` + cleanTreeCheck + ` Otherwise switch to the branch it names (git switch <branch>, which tracks origin/<branch> when only origin has it). ` + adoptedBranchSync + ` Never create a branch and never commit. Report the branch and HEAD sha"},
    {"id": "create-branch", "type": "send", "role": "commit", "action": "checkout", "message": "` + storyCreateBranchMessage + `"},
    {"id": "draft", "type": "send", "role": "plan", "action": "update-docs", "message": "` + storyDraftMessage + `"},
    ` + storyFreshnessNodes("", "This story's checkout") + `,
    {"id": "implement", "type": "spawn", "role": "edit", "message": "Implement the active requirements doc — the story this loop is working, ${active_story} (muxcode spec get names the doc) — starting at ${current_phase} and continuing through EVERY later open phase in order, in this one pass: the graph runs one build, test and review over the whole story once you report, not one per phase. A phase already complete is verified, not re-implemented. A phase that cannot proceed — it waits on a user decision, or on a phase you could not finish — stops the pass there: report how far you got and why. Work on the current branch and commit nothing: the graph commits and ships once every phase is done. ` + storyVerifyRule + ` Your report lists each phase you implemented with its steps, so plan can tick them all", "message_no_open_phase": "No phase of the active requirements doc — the story this loop is working, ${active_story} (muxcode spec get names the doc) — has an open item. ${phase_hold} Implement no new phase: verify the doc against the tree and report what, if anything, is left. Work on the current branch and commit nothing: the graph commits and ships once every phase is done. ` + storyVerifyRule + `"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "fix", "type": "spawn", "role": "edit", "message": "Fix the reported build, test, or review failure in the active story doc's work, ${active_story} — the implement pass covers every open phase from ${current_phase} on, so the failure may sit in any of them. A review failure means every must-fix and should-fix it lists — read its findings file when it names one. Commit nothing. ` + storyVerifyRule + ` THE FAILURE TO FIX: ${failure_report}", "message_no_open_phase": "Fix the reported build, test, or review failure in the active story doc's work, ${active_story} — no phase of it has an open item. ${phase_hold} A review failure means every must-fix and should-fix it lists — read its findings file when it names one. Commit nothing. ` + storyVerifyRule + ` THE FAILURE TO FIX: ${failure_report}"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review this story's changes: everything on this branch since origin/main (git diff origin/main...HEAD — an adopted branch's earlier commits included) plus the uncommitted work — the whole story, every phase the worker implemented in this pass.` + prRiskChecklist + `"},
    {"id": "update-spec", "type": "send", "role": "plan", "action": "verify-spec", "message": "Verify the story's changes against the active requirements doc — this branch's commits since origin/main (git log origin/main..HEAD) as well as the uncommitted work — and check off the completed criteria and steps of every phase the worker's report below covers — not whichever phase is open now, since the worker may already have had its phases ticked — and any acceptance criterion the acceptance worker's report shows met, naming every item that stays open. If a report names a handoff or decision file, read that file and record what it carries. PHASE WORKER REPORT: ${output:implement} ACCEPTANCE WORKER REPORT (empty until close-out is first refused): ${output:criteria}"},
    {"id": "phases-left", "type": "condition", "conditions": {"spec_phases_remaining": true}},
    {"id": "close-spec", "type": "send", "role": "plan", "action": "close-spec", "guard": "spec-complete", "message": "Every phase of the active story doc is complete — close it out ONLY if every acceptance criterion and phase step is checked (items under ### Post-merge may stay open): set its status Complete, move it to docs/requirements/completed/ (a plain file move, not git mv — the ship step stages it) and update every cross-reference to the old path. If docs/requirements/backlog/backlog.md exists and lists the story, update its row; a repo without that file needs nothing there. Then point the active spec at the new path (muxcode spec set <new path>) — the ship step names the PR from it. Report its key, title and new path. Any item still open = refuse and report the open items"},
    {"id": "criteria", "type": "spawn", "role": "edit", "message": "Every phase of the active story doc, ${active_story}, is done, but its close-out was refused — these items are still open: ${output:close-spec}. Satisfy each one: write the code or test it needs, or run the verification it names. Commit nothing, and never tick a box yourself: plan checks the doc after review. If an item cannot be met, say exactly why. If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}. ` + storyVerifyRule + `"},
    {"id": "ship", "type": "send", "role": "commit", "action": "commit", "message": "Ship the closed-out story the active doc names (muxcode spec get). If the current branch is main, change nothing, report it and exit non-zero: the story's work belongs on the branch the loop created or adopted at its start, never on main. On any other branch stay on it: it is the story's branch. Stage and commit everything uncommitted, the work and the doc close-out together, with a subject of the story's Jira key followed by its summary as the doc's title gives it (nothing uncommitted = skip the commit). ` + ownWritesReport + ` ` + storyShipPush + ` If the branch already has an open PR, reuse it and report it instead of creating another; otherwise create a PR titled exactly '<KEY> <story summary>', with no Closes line. Report the branch, commit sha, PR number and URL"},
    {"id": "ship-stuck-gate", "type": "wait_human", "never_auto_approve": true, "message": "Shipping the story failed, or finished with nothing proving it succeeded: ${output:ship} — resolve it (a rebase conflict, a push or PR failure), then approve retrying the commit, rebase, push and PR, or cancel the run"},
    ` + ciWatchNodeJSON + `,
    {"id": "ci-green", "type": "condition", "conditions": {"output_token": "CI-GREEN"}},
    ` + prReviewReadNodesJSON + `,
    ` + storyFreshnessNodes("pr-", "This story's PR branch") + `,
    ` + storyWorkNodes(" — the story then goes on to commit, push its PR branch and merge the PR as the run would have") + `,
    ` + unverifiedStepGate("to-main", "select") + `,
    ` + unverifiedStepGate("adopt-branch", "draft") + `,
    ` + unverifiedStepGate("create-branch", "draft") + `,
    ` + unverifiedStepGate("pr-push", "pr-reply") + `,
    {"id": "pr-fix", "type": "spawn", "role": "edit", "message": "Fix this story's PR. The latest CI watch reported: ${output:ci-watch}. If that report lacks CI-GREEN, fix the failing checks it names. If it carries CI-GREEN, CI passed and you are here for review comments — address each one the latest review read listed: ${output:read-comments} — fixing it in the code or declining it with a reason (wrong, or out of scope). If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}. Do not commit, push or reply to comments: the graph does those after you report. Your report MUST list every comment id with what you changed (file:line) or why you declined it, carrying earlier iterations forward, since the reply step reads only your latest report"},
    {"id": "pr-build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "pr-test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "pr-review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch — the fixes made for the PR's failing CI checks or review comments.` + prRiskChecklist + `"},
    {"id": "pr-push", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the PR fixes, together with this run's own doc writes still uncommitted, then push them to the PR branch. ` + ownWritesReport + ` ` + storyPRPush + ` Report the commit sha (nothing committed and nothing to push = reply nothing to do)"},
    {"id": "pr-reply", "type": "send", "role": "commit", "action": "comment", "message": "Reply to each PR review comment the fix addressed: cite the commit sha for every fix that was pushed, or give the reason for every comment declined. If the fix addressed only failing CI checks, reply nothing to do. The push node reported: ${output:pr-push}. The fix worker reported, per comment: ${output:pr-fix}"},
    {"id": "merge", "type": "send", "role": "commit", "action": "commit", "message": "Merge this branch's PR with the repo's usual merge method (gh pr merge), delete the PR branch, then switch to main, pull it and fetch origin (git fetch origin --prune), each a separate command. If the merge is refused — a missing required approval, a failing check, a conflict — change nothing else, report the refusal verbatim and exit non-zero. Report the merge commit sha"},
    {"id": "merge-stuck-gate", "type": "wait_human", "never_auto_approve": true, "message": "Merging the story's PR was refused, or finished with nothing proving it merged: ${output:merge} — resolve it (a missing required approval, a failing check, a conflict), then approve retrying the merge, or cancel the run"}
  ],
  "edges": [
    {"from": "tracker-resolve", "to": "tracked"},
    {"from": "tracked", "to": "tracker-consent"},
    {"from": "tracked", "to": "resolve-failed", "outcome": "failure"},
    {"from": "tracker-consent", "to": "run-gate"},
    {"from": "run-gate", "to": "preflight"},
    {"from": "preflight", "to": "on-main"},
    {"from": "preflight", "to": "tree-retried", "outcome": "failure"},
    {"from": "tree-retried", "to": "tree-gate"},
    {"from": "tree-gate", "to": "preflight", "max_iterations": 3},
    {"from": "on-main", "to": "select"},
    {"from": "on-main", "to": "stay-check", "outcome": "failure"},
    {"from": "stay-check", "to": "select"},
    {"from": "stay-check", "to": "to-main", "outcome": "failure"},
    {"from": "to-main", "to": "select"},
    ` + unverifiedStepEdges("to-main", "select") + `,
    {"from": "select", "to": "selected"},
    {"from": "selected", "to": "story-writes", "max_iterations": ` + storyBudget + `},
    {"from": "selected", "to": "finish", "outcome": "failure"},
    {"from": "story-writes", "to": "branch-lookup"},
    {"from": "story-writes", "to": "switch-gate", "outcome": "failure"},
    {"from": "switch-gate", "to": "branch-lookup"},
    {"from": "branch-lookup", "to": "has-branch"},
    {"from": "has-branch", "to": "adopt-branch"},
    {"from": "has-branch", "to": "create-branch", "outcome": "failure"},
    {"from": "adopt-branch", "to": "draft"},
    {"from": "create-branch", "to": "draft"},
    ` + unverifiedStepEdges("adopt-branch", "draft") + `,
    ` + unverifiedStepEdges("create-branch", "draft") + `,
    {"from": "draft", "to": "tracker-started"},
    ` + trackerStageEdges("tracker-started", "refresh") + `,
    ` + storyFreshnessEdges("", "implement") + `,
    {"from": "implement", "to": "build"},
    {"from": "build", "to": "test"},
    {"from": "build", "to": "fix", "outcome": "failure"},
    {"from": "test", "to": "review"},
    {"from": "test", "to": "fix", "outcome": "failure"},
    {"from": "fix", "to": "build", "max_iterations": 10},
    {"from": "review", "to": "update-spec"},
    {"from": "review", "to": "fix", "outcome": "failure"},
    ` + storyWorkEdges() + `,
    {"from": "update-spec", "to": "tracker-phases-done"},
    {"from": "update-spec", "to": "tracker-phases-done", "outcome": "failure"},
    {"from": "update-spec", "to": "tracker-phases-done", "outcome": "unknown"},
    ` + trackerStageEdges("tracker-phases-done", "phases-left") + `,
    {"from": "phases-left", "to": "refresh", "max_iterations_from_active_spec": true, "resets_iterations": ["sync->refresh", "sync-conflict->refresh"]},
    {"from": "phases-left", "to": "close-spec", "outcome": "failure"},
    {"from": "close-spec", "to": "ship"},
    {"from": "close-spec", "to": "criteria", "outcome": "failure", "max_iterations": 2},
    {"from": "criteria", "to": "build"},
    {"from": "ship", "to": "tracker-pr-opened"},
    ` + trackerStageEdges("tracker-pr-opened", "ci-watch") + `,
    {"from": "ship", "to": "ship-stuck-gate", "outcome": "failure"},
    {"from": "ship", "to": "ship-stuck-gate", "outcome": "unknown"},
    {"from": "ship-stuck-gate", "to": "ship", "max_iterations": 2},
    {"from": "ci-watch", "to": "ci-green"},
    {"from": "ci-green", "to": "read-comments"},
    {"from": "ci-green", "to": "pr-refresh", "outcome": "failure"},
    {"from": "read-comments", "to": "no-comments"},
    {"from": "no-comments", "to": "merge"},
    {"from": "no-comments", "to": "pr-refresh", "outcome": "failure"},
    ` + storyFreshnessEdges("pr-", "pr-fix") + `,
    {"from": "pr-fix", "to": "pr-build", "max_iterations": 4},
    {"from": "pr-build", "to": "pr-test"},
    {"from": "pr-build", "to": "pr-fix", "outcome": "failure"},
    {"from": "pr-test", "to": "pr-review"},
    {"from": "pr-test", "to": "pr-fix", "outcome": "failure"},
    {"from": "pr-review", "to": "pr-push"},
    {"from": "pr-review", "to": "pr-fix", "outcome": "failure"},
    {"from": "pr-push", "to": "pr-reply"},
    ` + unverifiedStepEdges("pr-push", "pr-reply") + `,
    {"from": "pr-reply", "to": "ci-watch", "max_iterations": 3},
    {"from": "merge", "to": "tracker-done"},
    {"from": "merge", "to": "merge-stuck-gate", "outcome": "failure"},
    {"from": "merge", "to": "merge-stuck-gate", "outcome": "unknown"},
    {"from": "merge-stuck-gate", "to": "merge", "max_iterations": 2},
    ` + storyLoopNextEdges() + `
  ]
}`,

	"10-story-to-spec": `{
  "name": "10-story-to-spec",
  "description": "Derive the Jira/GitHub id from the branch, read its requirements, draft a requirements doc and set it active, then one tracker consent covering the story's description update and the issue comment",
  ` + trackerNoticeJSON + `
  "start": "derive",
  "nodes": [
    ` + trackerConsentNodes() + `,
    {"id": "derive", "type": "send", "role": "plan", "action": "story-read", "message": "Derive the story key from the current branch name (git branch --show-current; key pattern like MUX-109). If it is a Jira story, read it with muxcode jira read <id> and report the id, title, and requirement text; if this repo tracks GitHub issues, report the issue number — the gated fetch node reads it"},
    {"id": "fetch-gate", "type": "wait_human", "message": "Approve the tracker read (gh) and requirements drafting"},
    {"id": "fetch", "type": "send", "role": "plan", "action": "issue-read", "message": "If the derived id is a GitHub issue, read it (gh issue view <n> --json title,body) and report the requirement text; if it is a Jira story, reply nothing to do — you already read it"},
    {"id": "draft", "type": "send", "role": "plan", "action": "update-docs", "uncommitted_ok": "by design: the drafted doc is left for the user, or the run launched on it, to commit", "message": "From the story/issue requirements reported upstream, create a requirements doc at docs/requirements/drafts/<ID>-<slug>.md (status field, acceptance criteria as checkboxes, phased plan ending in an integration test phase), then set it as the active spec with: muxcode spec set <path> — report the path"},
    ` + trackerStageNode("jira-update", "Stage SPEC DRAFTED: if there is a story, update its description to match the new requirements doc the draft step wrote (muxcode spec get), keeping content the doc does not cover, and comment the doc's path on it; with no story, reply nothing to do — the issue-update step handles an issue.") + `,
    {"id": "issue-update", "type": "send", "role": "plan", "action": "issue-write", "advisory": true, "message": "` + trackerStageRules + `Stage SPEC DRAFTED: if there is a GitHub issue, comment on it referencing the new requirements doc the draft step wrote (muxcode spec get); with no issue, reply nothing to do."}
  ],
  "edges": [
    {"from": "derive", "to": "fetch-gate"},
    {"from": "fetch-gate", "to": "fetch"},
    {"from": "fetch", "to": "draft"},
    {"from": "draft", "to": "tracker-resolve"},
    ` + trackerConsentEdges("jira-update") + `,
    {"from": "tracker-consent", "to": "issue-update"}
  ]
}`,

	"15-story-to-pr": `{
  "name": "15-story-to-pr",
  "description": "Start a Jira story end to end from its branch name: gated switch to main, rebase onto origin/main and checkout of the story branch; read the story, draft its requirements doc named after the branch and set it active; one tracker consent, then the story's description synced to the doc; then start 50-spec-to-pr on it, which keeps the story in step on the same consent",
  ` + trackerNoticeJSON + `
  "start": "prepare-gate",
  "nodes": [
    ` + trackerConsentNodes() + `,
    {"id": "prepare-gate", "type": "wait_human", "message": "Approve preparing story branch ${intent}: switch to main, rebase it onto origin/main, then switch to ${intent} — created from main if it does not exist. Any uncommitted or untracked file stops the run without changing anything"},
    {"id": "prepare", "type": "send", "role": "commit", "action": "checkout", "message": "Prepare the story branch ${intent}, each step as its own command. First run git status --porcelain --untracked-files=all (the flag overrides a status.showUntrackedFiles=no setting): if it prints anything at all — staged, unstaged or untracked — switch nothing, report its output and exit non-zero. Then switch to main (git switch main); fetch origin and rebase main onto origin/main (git pull --rebase origin main); then switch to ${intent} — if no such branch exists locally or on origin, create it from main (git switch -c ${intent}). If a switch is still blocked, or the rebase conflicts, run git rebase --abort when a rebase is in progress, change nothing else, report the blocker and exit non-zero. Do not commit or push. Report the branch and HEAD sha"},
    {"id": "read-story", "type": "send", "role": "plan", "action": "story-read", "message": "Read the Jira story whose key starts the branch name ${intent} (e.g. PROJ-123 from PROJ-123-some-slug) with muxcode atlassian jira read <key>, and report its key, summary, type, status, description and acceptance criteria in full. Change nothing"},
    {"id": "draft", "type": "send", "role": "plan", "action": "update-docs", "message": "Write the requirements doc for this story at docs/requirements/drafts/${intent}.md — named exactly after the branch, so 50-spec-to-pr's branch check matches it — following the requirements doc format: Jira context, acceptance criteria and phase steps as checkboxes, a phased plan ending in an integration test phase, Status In Progress. If the file already exists, update it from the story rather than overwrite work recorded in it. Then set it active: muxcode spec set docs/requirements/drafts/${intent}.md. Commit nothing. Report the path and a short summary of its phases. THE STORY: ${output:read-story}"},
    ` + trackerStageNode("sync-story", "Stage SPEC DRAFTED: update the story's description to reflect the requirements doc the draft step wrote (muxcode spec get) — summary, acceptance criteria, and the doc's path — keeping any content the doc does not cover, and report exactly what changed.") + `,
    {"id": "start-pr", "type": "graph", "graph": "50-spec-to-pr", "uncommitted_ok": "the child 50-spec-to-pr run's first phase commit carries the drafted doc"}
  ],
  "edges": [
    {"from": "prepare-gate", "to": "prepare"},
    {"from": "prepare", "to": "read-story"},
    {"from": "read-story", "to": "draft"},
    {"from": "draft", "to": "tracker-resolve"},
    ` + trackerConsentEdges("sync-story") + `,
    ` + trackerStageEdges("sync-story", "start-pr") + `
  ]
}`,

	"70-pr-local-review": `{
  "name": "70-pr-local-review",
  "description": "Prompt for a PR id, gated checkout of main+rebase and the PR branch, local diff, review with an issue list, then branch restore",
  "start": "gate",
  "nodes": [
    {"id": "gate", "type": "wait_human", "message": "Approve switching branches to review PR #${intent} (checkout main, rebase origin/main, gh pr checkout)"},
    {"id": "prepare", "type": "send", "role": "commit", "action": "pr-checkout", "message": "Check out main, pull origin main with rebase, then check out the branch for PR #${intent} (gh pr checkout ${intent}); report the branch name"},
    {"id": "diff", "type": "send", "role": "commit", "action": "pr-diff", "message": "Diff the PR branch against main locally (git diff main...HEAD --stat, then the notable hunks) and report a file-by-file summary of the changes in PR #${intent}"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the local diff of PR #${intent}: report the list of changes and any issues that need to be addressed, ranked by severity"},
    {"id": "restore", "type": "send", "role": "commit", "action": "checkout", "message": "Return the repo to the branch it was on before the PR review (git checkout -) and report the branch"}
  ],
  "edges": [
    {"from": "gate", "to": "prepare"},
    {"from": "prepare", "to": "diff"},
    {"from": "diff", "to": "review"},
    {"from": "review", "to": "restore"},
    {"from": "review", "to": "restore", "outcome": "failure"}
  ]
}`,

	"80-pr-review-fix": `{
  "name": "80-pr-review-fix",
  "description": "Find the current branch's PR, read its review comments, gated fix of each (build/test/review loop), push the fixes to the PR and reply to every comment, then note the fixes on the tracker under one tracker consent",
  ` + trackerNoticeJSON + `
  "start": "tracker-resolve",
  "nodes": [
    ` + trackerConsentNodes() + `,
    ` + trackerStageNode("tracker-review-fixed", "Stage REVIEW FIXES PUSHED: comment on the story and on the GitHub issue that the PR's review comments were addressed, citing the pushed commit. The push step reported: ${output:push-fixes}."+postCommitNoWrites) + `,
    {"id": "find-pr", "type": "send", "role": "commit", "action": "pr-read", "message": "Report whether an open PR exists for the current branch WITHOUT creating or changing anything. Your reply MUST contain the literal token PR-CONFIRMED followed by its number and URL if one exists, or the literal token NO-PR-FOUND if none does. This node asks a question, so a completed lookup exits zero EITHER WAY; reserve a non-zero exit for a lookup you could not complete at all"},
    {"id": "pr-exists", "type": "condition", "conditions": {"output_token": "PR-CONFIRMED"}},
    ` + prReviewReadNodesJSON + `,
    {"id": "fix-gate", "type": "wait_human", "message": "The PR has review comments to address — approve fixing them, committing and pushing the fixes to the PR branch, and replying to each comment"},
    ` + freshnessCheckNodes("", "This PR's branch") + `,
    {"id": "fix", "type": "spawn", "role": "edit", "message": "Address the review comments on this branch's PR, listed by the PR read: ${output:read-comments}. For each comment either fix it in the code or decline it with a reason (wrong, or out of scope). If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}. Do not commit, push or reply to comments: the graph does those after you report. Your report MUST list every comment id with what you changed (file:line) or why you declined it — carry earlier iterations forward, since the reply step reads only your latest report"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch — the fixes made for the PR's review comments"},
    {"id": "push-fixes", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the PR review-feedback changes, push them to the PR branch — with --force-with-lease if a sync rebased it — and report the commit sha (nothing changed = reply nothing to do)"},
    {"id": "reply", "type": "send", "role": "commit", "action": "comment", "message": "Reply to each PR review comment: cite the commit sha for every fix that was pushed, or give the reason for every comment declined. The push node reported: ${output:push-fixes}. The fix worker reported, per comment: ${output:fix}"}
  ],
  "edges": [
    {"from": "find-pr", "to": "pr-exists"},
    {"from": "pr-exists", "to": "read-comments"},
    {"from": "read-comments", "to": "no-comments"},
    {"from": "no-comments", "to": "fix-gate", "outcome": "failure"},
    {"from": "fix-gate", "to": "refresh"},
    ` + freshnessCheckEdges("", "fix") + `,
    {"from": "fix", "to": "build", "max_iterations": 3},
    {"from": "build", "to": "test"},
    {"from": "build", "to": "fix", "outcome": "failure"},
    {"from": "test", "to": "review"},
    {"from": "test", "to": "fix", "outcome": "failure"},
    {"from": "review", "to": "push-fixes"},
    {"from": "review", "to": "fix", "outcome": "failure"},
    {"from": "push-fixes", "to": "reply"},
    ` + trackerConsentEdges("find-pr") + `,
    {"from": "reply", "to": "tracker-review-fixed"}
  ]
}`,

	"100-docs-sync": `{
  "name": "100-docs-sync",
  "description": "Verify requirements-spec alignment, update spec/architecture docs and README, then human-gated commit",
  "start": "spec",
  "nodes": [
    {"id": "spec", "type": "send", "role": "plan", "action": "verify-spec", "message": "Verify the current branch changes align with the active requirements spec; update the spec doc if needed (check off completed items, adjust status)"},
    {"id": "docs", "type": "send", "role": "plan", "action": "update-docs", "message": "Update architecture documentation and README if the reviewed changes require it; report what changed or why nothing did"},
    {"id": "gate", "type": "wait_human", "message": "Approve committing the spec and documentation updates on the current branch"},
    {"id": "commit", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the spec and documentation updates on the current branch"}
  ],
  "edges": [
    {"from": "spec", "to": "docs"},
    {"from": "docs", "to": "gate"},
    {"from": "gate", "to": "commit"}
  ]
}`,

	"120-deploy-verify": `{
  "name": "120-deploy-verify",
  "description": "Deploy, run a verification invocation, watch logs",
  "start": "deploy",
  "nodes": [
    {"id": "deploy", "type": "send", "role": "deploy", "action": "deploy", "message": "Run the deployment and report changes"},
    {"id": "verify", "type": "send", "role": "run", "action": "run", "message": "Run a verification invocation and report output"},
    {"id": "watch", "type": "send", "role": "watch", "action": "watch", "message": "Tail the deployment logs and report errors"}
  ],
  "edges": [
    {"from": "deploy", "to": "verify"},
    {"from": "verify", "to": "watch"}
  ]
}`,

	"20-defect-to-spec": `{
  "name": "20-defect-to-spec",
  "description": "Turn a defect into a backlog spec: read-only evidence capture, plan drafts the spec and backlog row from the evidence, then a gated GitHub issue (plan) and spec commit",
  "start": "evidence",
  "nodes": [
    {"id": "evidence", "type": "send", "role": "run", "action": "run", "message": "Collect evidence for this defect WITHOUT changing anything: ${intent}. Run read-only diagnostics, each as its own command — the recent lifecycle log (muxcode lifecycle show --since 2h), muxcode diagnose --all, and any log, pane or file the description names — and report the exact excerpts with their timestamps. Never write files"},
    {"id": "draft", "type": "send", "role": "plan", "action": "update-docs", "message": "Draft a backlog requirements spec for this defect: ${intent}. Take the next free MUX id from docs/requirements/backlog/backlog.md, write docs/requirements/backlog/<id>-<slug>.md (context grounded in the evidence below, acceptance criteria and phases as checkboxes, ending in an integration test phase) and add its backlog.md row. Mark anything the evidence does not establish as unverified. Do NOT search for or create its GitHub issue — the gated issue node of this graph does that. Report the id, title and path. EVIDENCE: ${output:evidence}"},
    {"id": "gate", "type": "wait_human", "message": "Approve creating the new backlog spec's GitHub issue and committing the spec"},
    {"id": "issue", "type": "send", "role": "plan", "action": "issue-write", "writes_docs": true, "message": "The user approved at the gate: find or create the GitHub issue for the new defect spec — gh issue list --state all --search '<id> in:title' first and link an existing one, otherwise gh issue create --title '<id> <spec title>' --label type:defect --body-file <file> (a short summary and the spec path) — then add its **Tracking:** line under the spec title. If gh fails, report the exact output and leave the spec unlinked — a gh failure does not fail this node. The plan agent reported: ${output:draft}. Report the issue number and URL"},
    {"id": "commit-spec", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit only the new backlog spec (with its Tracking line, if any) and its backlog.md row (no push). The plan agent reported: ${output:draft}"}
  ],
  "edges": [
    {"from": "evidence", "to": "draft"},
    {"from": "draft", "to": "gate"},
    {"from": "gate", "to": "issue"},
    {"from": "issue", "to": "commit-spec"}
  ]
}`,

	"40-sync-main": `{
  "name": "40-sync-main",
  "description": "Gated rebase of the current branch onto origin/main, build and test on the new base, then push with --force-with-lease; a conflict or a red build withholds the push",
  "start": "gate",
  "nodes": [
    {"id": "gate", "type": "wait_human", "message": "Approve fetching origin, rebasing this branch onto origin/main, and pushing the rebased branch with --force-with-lease"},
    {"id": "rebase", "type": "send", "role": "commit", "action": "rebase", "message": "Fetch origin and rebase the current branch onto origin/main. On a conflict run git rebase --abort, report the conflicting files and exit non-zero — never resolve a conflict yourself. Report the old and new base sha"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "push", "type": "send", "role": "commit", "action": "push", "message": "Push the rebased branch with git push --force-with-lease and report the pushed sha"}
  ],
  "edges": [
    {"from": "gate", "to": "rebase"},
    {"from": "rebase", "to": "build"},
    {"from": "build", "to": "test"},
    {"from": "test", "to": "push"}
  ]
}`,

	"60-integration-suite": `{
  "name": "60-integration-suite",
  "description": "Run the integration scripts (scripts/test-*.sh) one at a time through the run agent; reported failures go to a fix worker, rebuild and re-run, capped; a suite that times out stops the run instead of starting a fix beside it",
  "start": "suite",
  "nodes": [
    {"id": "suite", "type": "send", "role": "run", "action": "run", "timeout_secs": 5400, "message": "Run exactly this one command and report its summary: bash scripts/test-all.sh — it runs every scripts/test-*.sh one at a time and exits non-zero if any fail. If the repo has no scripts/test-all.sh, run each scripts/test-*.sh one at a time as separate commands instead. Report each script's pass and fail counts. If any script failed, your reply MUST contain the literal token SUITE-FAILED and name every failing check; if every script passed it must not"},
    {"id": "suite-failed", "type": "condition", "conditions": {"output_token": "SUITE-FAILED"}},
    ` + freshnessCheckNodes("", "The current branch") + `,
    {"id": "fix", "type": "spawn", "role": "edit", "message": "Fix what the integration suite reported failing. THE SUITE'S REPORT: ${output:suite}. If the rebuild after your last change failed, fix that too — ${failure_report}. Fix the code, not the test, unless the test itself is wrong — say which. Do not run the suite yourself: the graph rebuilds and re-runs it after you report"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"}
  ],
  "edges": [
    {"from": "suite", "to": "suite-failed", "outcome": "failure"},
    {"from": "suite-failed", "to": "refresh"},
    ` + freshnessCheckEdges("", "fix") + `,
    {"from": "fix", "to": "build", "max_iterations": 3},
    {"from": "build", "to": "suite"},
    {"from": "build", "to": "fix", "outcome": "failure"}
  ]
}`,

	"90-ci-fix": `{
  "name": "90-ci-fix",
  "description": "Find the current branch's PR, read its failing CI checks, gated fix (build/test/review loop), then push the fixes to the PR and note them on the tracker under one tracker consent",
  ` + trackerNoticeJSON + `
  "start": "tracker-resolve",
  "nodes": [
    ` + trackerConsentNodes() + `,
    ` + trackerStageNode("tracker-ci-fixed", "Stage CI FIXES PUSHED: comment on the story and on the GitHub issue that the PR's failing CI checks were fixed, citing the pushed commit. The push step reported: ${output:push-fixes}."+postCommitNoWrites) + `,
    {"id": "find-pr", "type": "send", "role": "commit", "action": "pr-read", "message": "Report whether an open PR exists for the current branch WITHOUT creating or changing anything. Your reply MUST contain the literal token PR-CONFIRMED followed by its number and URL if one exists, or the literal token NO-PR-FOUND if none does. This node asks a question, so a completed lookup exits zero EITHER WAY; reserve a non-zero exit for a lookup you could not complete at all"},
    {"id": "pr-exists", "type": "condition", "conditions": {"output_token": "PR-CONFIRMED"}},
    {"id": "read-ci", "type": "send", "role": "commit", "action": "pr-read", "message": "Read the CI checks on this branch's PR WITHOUT changing anything. For each failing check give its name, the failing job and step, and the log excerpt that shows why (gh run view --log-failed). If every check passed your reply MUST contain the literal token CI-GREEN; if any failed it must not. A completed read exits zero either way. If checks are still running, reply CI-PENDING and exit non-zero — the run stops, to be re-run once CI finishes"},
    {"id": "ci-green", "type": "condition", "conditions": {"output_token": "CI-GREEN"}},
    {"id": "fix-gate", "type": "wait_human", "message": "The PR's CI is failing — approve fixing it, then committing and pushing the fixes to the PR branch"},
    ` + freshnessCheckNodes("", "This PR's branch") + `,
    {"id": "fix", "type": "spawn", "role": "edit", "message": "Fix the failing CI checks on this branch's PR, listed by the CI read: ${output:read-ci}. If a build, test or review failed after your last change, fix that too — THE FAILURE TO FIX: ${failure_report}. Do not commit or push: the graph does that after you report. Report what you changed for each failing check"},
    {"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report results"},
    {"id": "test", "type": "send", "role": "test", "action": "test", "message": "Run the repository's full test suite as one standalone command, nothing chained: ./test.sh if it exists, else make test if the Makefile defines a test target, else the suite command the repo itself uses (pnpm test, pytest, go test ./...). Report results"},
    {"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes on this branch — the fixes made for the PR's failing CI checks"},
    {"id": "push-fixes", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the CI fixes, push them to the PR branch — with --force-with-lease if a sync rebased it — and report the commit sha (nothing changed = reply nothing to do)"}
  ],
  "edges": [
    {"from": "find-pr", "to": "pr-exists"},
    {"from": "pr-exists", "to": "read-ci"},
    {"from": "read-ci", "to": "ci-green"},
    {"from": "ci-green", "to": "fix-gate", "outcome": "failure"},
    {"from": "fix-gate", "to": "refresh"},
    ` + freshnessCheckEdges("", "fix") + `,
    {"from": "fix", "to": "build", "max_iterations": 3},
    {"from": "build", "to": "test"},
    {"from": "build", "to": "fix", "outcome": "failure"},
    {"from": "test", "to": "review"},
    {"from": "test", "to": "fix", "outcome": "failure"},
    {"from": "review", "to": "push-fixes"},
    {"from": "review", "to": "fix", "outcome": "failure"},
    ` + trackerConsentEdges("find-pr") + `,
    {"from": "push-fixes", "to": "tracker-ci-fixed"}
  ]
}`,

	"110-pr-merge": `{
  "name": "110-pr-merge",
  "description": "Find the current branch's PR, stop on unresolved review comments, wait for its CI to finish green, then gated merge — the review is re-read after the gate and a new comment stops it — branch delete and main update; under one tracker consent the story moves to Done, the epic is told and the GitHub issue closed",
  ` + trackerNoticeJSON + `
  "start": "tracker-resolve",
  "nodes": [
    ` + trackerConsentNodes() + `,
    {"id": "find-pr", "type": "send", "role": "commit", "action": "pr-read", "message": "Report whether an open PR exists for the current branch WITHOUT creating or changing anything. Your reply MUST contain the literal token PR-CONFIRMED followed by its number and URL if one exists, or the literal token NO-PR-FOUND if none does. This node asks a question, so a completed lookup exits zero EITHER WAY; reserve a non-zero exit for a lookup you could not complete at all"},
    {"id": "pr-exists", "type": "condition", "conditions": {"output_token": "PR-CONFIRMED"}},
    ` + prReviewReadNodesJSON + `,
    {"id": "open-comments", "type": "wait_human", "message": "NOT MERGING — the PR has unresolved review comments: ${output:read-comments} — address them with muxcode graph run 80-pr-review-fix, then run 110-pr-merge again. Approving this only acknowledges it and ends the run; nothing is merged"},
    ` + ciWatchNodeJSON + `,
    {"id": "ci-green", "type": "condition", "conditions": {"output_token": "CI-GREEN"}},
    {"id": "spec-closed", "type": "condition", "conditions": {"spec_closed_out": true}},
    {"id": "spec-gate", "type": "wait_human", "message": "CI is green and the PR had no unresolved review comments when read, BUT ${output:spec-closed}. Close the spec out and run 110-pr-merge again, or cancel the run. Approving merges anyway, with the spec left in drafts/: it releases merging the PR, deleting its branch and updating main; the tracker updates after it ride on the run's tracker consent. The review is read again right before the merge, and a comment that arrived meanwhile stops it"},
    {"id": "merge-gate", "type": "wait_human", "message": "CI is green and the PR had no unresolved review comments when read — approve merging the PR, deleting its branch and updating main; the tracker updates after it ride on the run's tracker consent. The review is read again right before the merge, and a comment that arrived meanwhile stops it"},
    ` + prReviewReadNodes("recheck-comments", "still-clear") + `,
    {"id": "new-comments", "type": "wait_human", "message": "NOT MERGING — review comments arrived while CI ran or the merge waited for approval: ${output:recheck-comments} — address them with muxcode graph run 80-pr-review-fix, then run 110-pr-merge again. Approving this only acknowledges it and ends the run; nothing is merged"},
    {"id": "merge", "type": "send", "role": "commit", "action": "commit", "message": "Merge this branch's PR with the repo's usual merge method (gh pr merge), delete the PR branch, then check out main and pull it. Report the merge commit sha"},
    ` + trackerStageNode("tracker-merged", "Stage MERGED: move the story to Done and comment the merged PR on it; comment the merge on the epic; close the GitHub issue with a comment naming the merged PR, unless the merge already closed it. The merge step reported: ${output:merge}."+postCommitNoWrites) + `
  ],
  "edges": [
    {"from": "find-pr", "to": "pr-exists"},
    {"from": "pr-exists", "to": "read-comments"},
    {"from": "read-comments", "to": "no-comments"},
    {"from": "no-comments", "to": "ci-watch"},
    {"from": "no-comments", "to": "open-comments", "outcome": "failure"},
    {"from": "ci-watch", "to": "ci-green"},
    {"from": "ci-green", "to": "spec-closed"},
    {"from": "spec-closed", "to": "merge-gate"},
    {"from": "spec-closed", "to": "spec-gate", "outcome": "failure"},
    {"from": "merge-gate", "to": "recheck-comments"},
    {"from": "spec-gate", "to": "recheck-comments"},
    {"from": "recheck-comments", "to": "still-clear"},
    {"from": "still-clear", "to": "merge"},
    {"from": "still-clear", "to": "new-comments", "outcome": "failure"},
    ` + trackerConsentEdges("find-pr") + `,
    {"from": "merge", "to": "tracker-merged"}
  ]
}`,
}

// NoActionableCommentsToken is the literal a PR review read emits when
// nothing on the PR needs answering; the no-comments condition branches on it.
const NoActionableCommentsToken = "NO-ACTIONABLE-COMMENTS"

// prReviewReadMessage is the one definition of a PR review read, shared by
// every template that reads a PR's review (80-pr-review-fix, 110-pr-merge) so
// they cannot drift on what "actionable" means. A "changes requested" review
// state counts even with no inline comments — branch protection need not
// refuse the merge — while resolved threads and bot chatter do not. An
// unresolved outdated thread still counts: editing the hunk it sits on does
// not answer it. MUX-187: 110-pr-merge read no review at all and merged PR #89
// over six unanswered Copilot comments.
const prReviewReadMessage = "Read every review comment on this branch's PR — review summaries, inline comments with file:line, Copilot and human — and list each unresolved, actionable one with its comment id, file:line and what it asks for. A review whose state is CHANGES_REQUESTED is actionable even with no inline comments: list it by its review id and reviewer. An unresolved thread marked outdated is still actionable — its lines moved, not necessarily its fix: list it unless the current code demonstrably makes the requested change or makes it inapplicable, and say which. Resolved threads, and bot summaries or chatter that ask for no change, are not actionable. If there are none, your reply MUST contain the literal token " + NoActionableCommentsToken + "; otherwise it must not. Change nothing. A completed read exits zero either way"

// prReviewReadNodes returns a review-read send node and the condition that
// branches on its token, under the given ids — a template may read the review
// more than once, and node ids must be unique.
func prReviewReadNodes(readID, clearID string) string {
	return `{"id": "` + readID + `", "type": "send", "role": "commit", "action": "pr-read", "message": "` + prReviewReadMessage + `"},
    {"id": "` + clearID + `", "type": "condition", "conditions": {"output_token": "` + NoActionableCommentsToken + `"}}`
}

// prReviewReadNodesJSON is the first review read of a template: read-comments
// and its no-comments condition.
var prReviewReadNodesJSON = prReviewReadNodes("read-comments", "no-comments")

// freshnessCheckNodes returns MUX-166's freshness check for the templates
// that widened it beyond 50-spec-to-pr (55, 60, 80, 90): a <p>refresh
// condition measuring the checkout against origin/main, a <p>sync-gate a
// stale result parks at, the commit agent's <p>sync and a <p>sync-conflict
// hold for a sync that did not complete. subject names what is measured.
// The caller wires refresh -> work, refresh -failure-> sync-gate -> sync,
// sync -> refresh and sync -failure-> sync-conflict -> refresh (both capped).
func freshnessCheckNodes(p, subject string) string {
	return freshnessNodes(p, subject, syncMainHow, "Sync "+subject+" with origin/main: "+syncMainSteps)
}

// storyFreshnessNodes is freshnessCheckNodes for the epic story loop, whose
// sync merges origin/main into a branch origin already has instead of
// rebasing it (storySyncSteps) — the loop never rewrites a pushed story branch.
// It has no sync-gate: the loop's run-gate released all of its git work once,
// so a stale checkout syncs straight away (user request 2026-12-16: no
// per-story approval). A failed sync still parks at sync-conflict.
func storyFreshnessNodes(p, subject string) string {
	return `{"id": "` + p + `refresh", "type": "condition", "conditions": {"branch_behind": {}, "upstream_touches_spec_files": false}},
    ` + freshnessSyncNodes(p, "Sync "+subject+" with origin/main. "+storySyncSteps)
}

// storyFreshnessEdges wires storyFreshnessNodes(p, …) to the work it guards:
// freshnessCheckEdges with the stale road going straight to sync. A sync with
// no authoritative result parks at sync-conflict too: an unknown outcome with
// no edge of its own is an unverified hold, which auto-approve releases.
func storyFreshnessEdges(p, work string) string {
	return `{"from": "` + p + `refresh", "to": "` + work + `"},
    {"from": "` + p + `refresh", "to": "` + p + `sync", "outcome": "failure"},
    {"from": "` + p + `sync", "to": "` + p + `refresh", "max_iterations": 3},
    {"from": "` + p + `sync", "to": "` + p + `sync-conflict", "outcome": "failure"},
    {"from": "` + p + `sync", "to": "` + p + `sync-conflict", "outcome": "unknown"},
    {"from": "` + p + `sync-conflict", "to": "` + p + `refresh", "max_iterations": 3}`
}

const syncMainHow = "the commit agent runs muxcode sync-main, then freshness is measured again. On main it fast-forwards to origin/main carrying the uncommitted work — or, if that work touches a file the upstream changed or main holds unpushed commits, changes nothing and parks the run listing the files. On a branch it rebases onto origin/main with --autostash (a pushed branch then needs a force-with-lease push): a replay that conflicts is aborted and changes nothing; but if the replay succeeds and restoring the uncommitted changes conflicts, the branch stays rebased, the tree is left with unmerged files and the changes are kept in a named stash, and the run parks for you to resolve them. Or cancel the run"

const syncMainSteps = "run muxcode sync-main as one standalone command in the repository and reply with its output verbatim — on main it fast-forwards to origin/main carrying the uncommitted work, refusing and changing nothing if that work touches a file the upstream changed; on a branch it rebases with --autostash onto origin/main and aborts a conflicting rebase. It ends with the EXIT=<n> this node routes on. Do not resolve conflicts, drop a stash, commit or push"

const storySyncSteps = "Fetch origin. If the current branch is main, or origin has no branch of that name, run muxcode sync-main as one standalone command in the repository and reply with its output verbatim — it ends with the EXIT=<n> this node routes on. If origin has the current branch, never rewrite it — no rebase: merge origin/main into it (git merge --no-edit origin/main); if git refuses the merge or it conflicts, run git merge --abort when a merge is in progress, report the files and exit non-zero; otherwise report the merge and exit zero. Do not resolve conflicts, drop a stash, commit anything but that merge, or push"

// freshnessNodes builds the four freshness nodes; how completes the
// sync-gate's "Approve syncing:" sentence and syncMessage is the sync node's.
func freshnessNodes(p, subject, how, syncMessage string) string {
	return `{"id": "` + p + `refresh", "type": "condition", "conditions": {"branch_behind": {}, "upstream_touches_spec_files": false}},
    {"id": "` + p + `sync-gate", "type": "wait_human", "message": "` + subject + ` is stale against origin/main — ${output:` + p + `refresh}. Approve syncing: ` + how + `"},
    ` + freshnessSyncNodes(p, syncMessage)
}

// freshnessSyncNodes is the sync node and its conflict hold, shared by the
// gated freshness check and the epic story loop's ungated one.
func freshnessSyncNodes(p, syncMessage string) string {
	return `{"id": "` + p + `sync", "type": "send", "role": "commit", "action": "rebase", "message": "` + syncMessage + `"},
    {"id": "` + p + `sync-conflict", "type": "wait_human", "never_auto_approve": true, "message": "The sync onto origin/main did not complete — ${output:` + p + `sync}. Resolve it by hand: fix or set aside the conflicting files, leave no rebase in progress and no unmerged paths, and restore and drop any stash the report names. Then approve to measure freshness again, or cancel the run"}`
}

// trackerResolveMessage asks plan, read-only, for the tracker items a run keeps
// in step, in the story=/epic=/issue= form the consent gate's grant and the
// send-time item check read (tracker_grant.go). UNTRACKED — no story= and no
// issue= — lets the consent gate pass with no grant, so the run makes no
// tracker write at all.
const trackerResolveMessage = "Resolve the tracker items this run keeps in step, changing nothing. The story: the Jira key that starts the current branch name (git branch --show-current), else the Jira key the active requirements spec (muxcode spec get) names in its title or Jira context; read it with muxcode atlassian jira read <key> for its parent epic and its subtasks. The GitHub issue: the active spec's **Tracking:** line, else a GitHub issue the story links. Reply with one line, exactly: TRACKED story=<key or none> epic=<key or none> subtasks=<keys comma-separated, or none> issue=#<number or none> — or, when there is neither a story nor an issue, the single word UNTRACKED"

// trackerStageRules prefixes every tracker stage message: the items, how a
// status moves, and that a tracker failure never fails the run (MUX-256
// Decisions 2 and 4). Items are named only through the resolve step's output,
// never ${intent}, so a spec id there is not read as an item.
const trackerStageRules = "Keep the tracker in step under the run's tracker consent. Tracker items: ${output:tracker-resolve}. Act only on those items — none to act on = reply nothing to do. Move a status with muxcode atlassian jira transitions <key>, then transition by the id whose name matches the target; no matching transition = comment the intended status on the story instead. Never move an epic to a done or closed status. Comment on a GitHub issue with gh issue comment <n> --body-file <file>. A failed write: report its exact output and carry on — it does not fail this step. Report each write you made. "

// trackerSubtasksWork is the stage that gives each implementation phase of the
// active requirements doc one Jira subtask (MUX-256 Decision 3): linked by
// title when the story already has one, never a second, and recorded in the
// doc so later stages and a re-run read the same mapping.
const trackerSubtasksWork = "Stage SUBTASKS: give each implementation phase of the active requirements doc (muxcode spec get) one subtask of the story. For each phase, link the story's existing subtask whose title names that phase; only when none does, create one titled after the phase with muxcode atlassian jira create-subtask <story key> <phase title> — never a second subtask for a phase that has one. Record the mapping in the doc under a ## Tracker heading, one line per phase: Phase <n>: <subtask key>. With no story, reply nothing to do."

// trackerConsentNodes returns the run's tracker resolve step and the
// tracker_consent gate whose approval is the run's tracker grant. An
// inherited grant (a child run for its parent's story) or an untracked run
// passes the gate without a person (trackerConsentPassed).
func trackerConsentNodes() string {
	return `{"id": "tracker-resolve", "type": "send", "role": "plan", "action": "story-read", "message": "` + trackerResolveMessage + `"},
    {"id": "tracker-consent", "type": "wait_human", "tracker_consent": true, "message": "Approve keeping this run's tracker in step — one approval covers every tracker update the run makes: the story's status (In Progress when work starts, In Review when its PR opens, Done on merge), its description when the requirements doc changes, a comment at each stage and if the run fails or waits for a person, one subtask per spec phase, progress comments on its epic (never closing it), and the same comments on its GitHub issue. It releases no commit. The items: ${output:tracker-resolve}"}`
}

// defectIssueRules opens every defect-loop issue stage: the issue is the one
// the active defect spec's Tracking line names, resolved at dispatch — the
// defect-issues grant refuses a write naming any other, or none
// (trackerItemsDenial).
const defectIssueRules = "Keep the active defect's GitHub issue in step under the run's tracker consent. The issue: issue=${tracking_issue}, the one the active defect spec's **Tracking:** line names. Write only to that issue, with gh issue comment or gh issue close, one statement per call. A failed write: report its exact output and exit zero — a tracker update never stops the loop. "

// defectIssueStageNode is one issue-write stage of the defect loop.
func defectIssueStageNode(id, work string) string {
	return `{"id": "` + id + `", "type": "send", "role": "plan", "action": "issue-write", "advisory": true, "message": "` + defectIssueRules + work + `"}`
}

// epicResolveMessage asks plan, read-only, for the epic's open assigned stories
// and their subtasks in the stories= form one grant covers (MUX-258). A failed
// search or an empty epic replies without TRACKED, so the tracked condition
// routes the run to fail rather than to an untracked consent.
const epicResolveMessage = `Resolve, changing nothing, the tracker items of epic ${intent} for this loop. Read its stories with muxcode atlassian jira search \"parent = ${intent} AND assignee = currentUser() AND statusCategory != Done ORDER BY Rank ASC\", then read each story (muxcode atlassian jira read <key>) for its subtasks. Reply with one line, exactly: TRACKED epic=${intent} stories=<story keys comma-separated, in rank order> subtasks=<every subtask key comma-separated, or none>. If the search fails, reply with its exact output and exit non-zero; if it returns no story, reply NO-STORIES naming the query and exit non-zero — in either case your reply must not carry the tracked token`

// storyStageRules opens every 57-epic-story-loop tracker stage. The one story
// is named through ${active_story}, read from the active doc, never from a
// worker's report: the resolve and select reports name the epic's other
// stories, and a stage acting on that list would write to them. The subtasks
// are named through ${active_subtasks} so they are in the payload the grant
// check reads: a reused doc can map a subtask the run's grant never covered.
const storyStageRules = "Keep the tracker in step under the run's tracker consent. This stage is about one story, story=${active_story}, its subtasks=${active_subtasks}, and its epic, epic=${intent}: the story the active requirements doc (muxcode spec get) is for, and the subtasks that doc's ## Tracker section maps to its phases. Write to none of the epic's other stories, and to no subtask outside that subtasks list; with story=none reply nothing to do. Move a status with muxcode atlassian jira transitions <key>, then transition by the id whose name matches the target; no matching transition = comment the intended status on the story instead. Never move an epic to a done or closed status. A failed write: report its exact output and carry on — it does not fail this step. Report each write you made. "

// storyLoopNotice is 57-epic-story-loop's tracker_notice: the active story,
// else the epic, is told the loop stopped.
const storyLoopNotice = "Keep the tracker in step under the run's tracker consent: comment on story=${active_story} that the epic story loop for epic=${intent} has stopped and needs a person — no status change; with story=none, comment on the epic instead. A failed write: report its exact output."

// storyStageNode is one advisory tracker stage of the epic story loop.
func storyStageNode(id, work string) string {
	return `{"id": "` + id + `", "type": "send", "role": "plan", "action": "jira-write", "advisory": true, "message": "` + storyStageRules + work + `"}`
}

// unverifiedStepGate is the resolve-by-hand hold a git step of 50, 55 or 57
// parks at when it finishes with no authoritative result and has no fitting
// failure hold to share (MUX-259). Without its unknown edge
// (unverifiedStepEdges) that outcome becomes an unverified hold, which
// auto-approve releases onto the success road — past a push, branch switch,
// commit or merge nobody saw succeed. It is never_auto_approve, so a person
// checks the checkout and approves going on to next.
func unverifiedStepGate(step, next string) string {
	return `{"id": "` + step + `-unverified", "type": "wait_human", "never_auto_approve": true, "message": "The ` + step + ` step finished with nothing proving what it did: ${output:` + step + `}. Check the checkout and origin by hand and finish or undo the step, then approve going on to ` + next + `, or cancel the run"}`
}

// nextDefectEdgeAttrs are the attributes of every edge 55-defect-backlog-loop
// takes to its next defect — after a merge, or after a person resolves an
// unproven one — starting the next defect's loops afresh. A resetting edge
// must carry a cap of its own, but these caps are not the run's budget: two
// return edges count one budget each, so alternating them would allow twice
// the backlog (MUX-259 review). The budget is the backlog cap on
// activated -> issue-started, which every started defect crosses exactly once
// and nothing resets.
const nextDefectEdgeAttrs = `"max_iterations_from_backlog": true, "resets_iterations": ["fix->build", "phases-left->refresh", "sync->refresh", "sync-conflict->refresh", "close-spec->criteria", "ship-stuck-gate->ship", "pr-sync->pr-refresh", "pr-sync-conflict->pr-refresh", "pr-fix->pr-build", "pr-reply->ci-watch", ` + storyWorkLoops + `], "clears_outputs": ["criteria"]`

// unverifiedStepEdges routes step's unknown outcome to its hold, and the hold
// to next.
func unverifiedStepEdges(step, next string) string {
	return `{"from": "` + step + `", "to": "` + step + `-unverified", "outcome": "unknown"},
    {"from": "` + step + `-unverified", "to": "` + next + `"}`
}

// decisionNodes are a spawn node's decision gate and the plan node that writes
// the user's answer into the active spec before the node runs again (MUX-267).
// The gate shows the worker's question (decisionGatePrompt) and is released
// only by an answer, never by auto-approval.
func decisionNodes(asker, gate, record string) string {
	return `{"id": "` + gate + `", "type": "wait_human", "never_auto_approve": true, "answers_for": "` + asker + `", "message": "The run is parked on a question from its ` + asker + ` worker."},
    {"id": "` + record + `", "type": "send", "role": "plan", "action": "record-decision", "message": "Record the user's decision below in the active requirements spec (muxcode spec get), under a ### Decisions heading — add one under ## Requirements if the spec has none: the question, the answer, who gave it, and that it was given at this run's gate ` + gate + `. Change nothing else and commit nothing — the run's own commit carries it. Report what you recorded. THE DECISION: ${output:` + gate + `}"}`
}

// decisionEdges route asker's needs-decision outcome to its gate, the answer to
// its recording, and the recording on to reentry — the freshness check before
// implement, which only refresh may enter (MUX-166): the wait for a person can
// outlast the base the work sat on. The answer is kept for asker, so it reaches
// the worker whichever way it is re-entered. The cap on the first edge bounds
// the loop (decision D4); once spent, the node parks on a decision hold rather
// than failing the run (parkOnDecision). A recording plan could not make
// returns to the gate, so nothing runs on an unrecorded answer.
func decisionEdges(asker, gate, record, reentry string) string {
	return `{"from": "` + asker + `", "to": "` + gate + `", "outcome": "needs-decision", "max_iterations": 5},
    {"from": "` + gate + `", "to": "` + record + `"},
    {"from": "` + record + `", "to": "` + reentry + `"},
    {"from": "` + record + `", "to": "` + gate + `", "outcome": "failure", "max_iterations": 2}`
}

// docsFixNodeJSON is the plan node that clears a review's docs-only findings
// (decision D5) — work the fix worker may not do, since it cannot write docs/.
const docsFixNodeJSON = `{"id": "docs-fix", "type": "send", "role": "plan", "action": "docs-fix", "message": "The review's findings can be cleared only by a change under docs/ — every one it tags docs-only. Make exactly those changes: bring the active requirements spec (muxcode spec get), or the doc a finding names, in line with the code, and record any decision the review says is missing with where it came from. Change no code and commit nothing — the run's own commit carries it. Report each finding and what you changed. THE REVIEW: ${output:review}"}`

// docsFixEdges send a docs-only review to plan and back to review, outside the
// fix loop's count; a docs fix plan could not make goes to the fix worker with
// plan's report. The cap sits on the edge into the loop, not the edge back to
// review: a capped success edge from a non-worker is a loop re-entry the
// freshness rule (validateFreshness, MUX-166) would root a search at.
const docsFixEdges = `{"from": "review", "to": "docs-fix", "outcome": "docs-only", "max_iterations": 3},
    {"from": "docs-fix", "to": "review"},
    {"from": "docs-fix", "to": "fix", "outcome": "failure"}`

// fixStuckGate parks a fix worker that reported it could not act, instead of
// failing the run on fix's missing failure edge (MUX-267). after names what an
// approval releases beyond the fix, where the gate's territory reaches a
// mutation.
func fixStuckGate(after string) string {
	return `{"id": "fix-stuck-gate", "type": "wait_human", "never_auto_approve": true, "message": "The fix worker reported it could not carry out the fix: ${output:fix} — clear what it names (a finding only you or plan can settle, a decision it needs), then approve dispatching the fix again` + after + `, or cancel the run"}`
}

// fixStuckEdges route a failed fix to its gate and the gate back to fix, capped
// on the way in for the reason docsFixEdges gives.
const fixStuckEdges = `{"from": "fix", "to": "fix-stuck-gate", "outcome": "failure", "max_iterations": 2},
    {"from": "fix-stuck-gate", "to": "fix"}`

// storyWorkNodes are the nodes MUX-267 adds to a story-working template: the
// decision gates of implement and fix, the docs-only route, and the fix-stuck
// gate.
func storyWorkNodes(fixAfter string) string {
	return decisionNodes("implement", "decision-gate", "decision-record") + `,
    ` + decisionNodes("fix", "fix-decision-gate", "fix-decision-record") + `,
    ` + docsFixNodeJSON + `,
    ` + fixStuckGate(fixAfter)
}

// storyWorkEdges are storyWorkNodes' edges.
func storyWorkEdges() string {
	return decisionEdges("implement", "decision-gate", "decision-record", "refresh") + `,
    ` + decisionEdges("fix", "fix-decision-gate", "fix-decision-record", "fix") + `,
    ` + docsFixEdges + `,
    ` + fixStuckEdges
}

// storyWorkLoops are storyWorkEdges' capped loops, reset whenever a loop starts
// its next spec or story, so each gets the whole budget.
const storyWorkLoops = `"implement->decision-gate", "fix->fix-decision-gate", "decision-record->decision-gate", "fix-decision-record->fix-decision-gate", "review->docs-fix", "fix->fix-stuck-gate"`

// cleanTreeCheck opens every branch switch of the epic story loop (Decision 7):
// git can carry uncommitted files across a switch, which would move one
// story's work onto main or another story's branch, so any file stops it —
// except the run's own doc writes (MUX-264 D1), which the story-writes
// condition has already confirmed belong to the story being switched to.
const cleanTreeCheck = "Never stash. First run git status --porcelain --untracked-files=all, then " + ownWritesCommand + " If git status lists any other file, change nothing — no switch, no stash, no commit — report every such file and exit non-zero: a story's uncommitted work must be committed on its own branch before the loop switches branches."

// ownWritesCommand names the files the run's plan wrote and has not
// committed, which every clean-tree check lets through (MUX-264 D1). The run
// id, not the list, is in the message, so a gated git step's payload
// re-derives equal after a commit changes the list (interpolateGraphMessage).
const ownWritesCommand = "muxcode graph own-writes ${run_id}, which lists the files this run itself wrote and has not committed: those pass, uncommitted — the run's own commit carries them."

// ownWritesReport makes a git step that commits for the run name the run's
// own doc writes it carries (MUX-264 D3): an update-docs relayed mid-run, or
// the daemon's verify-spec, rides along, and the report says so.
const ownWritesReport = "Before committing, run muxcode graph own-writes ${run_id} and name each file it lists in your report — this run's own doc writes, which this commit carries."

// postCommitNoWrites closes every plan step that follows a template's last
// commit (MUX-264 D2): nothing after it would commit a file written there.
const postCommitNoWrites = " Write nothing to the checkout: no commit of this run follows this step, so a file written here would be left uncommitted — report a requirements-doc item still open, a post-merge one included, instead of ticking it."

// withWritesDocs marks a plan node JSON object as writing the checkout
// although its action is not a doc-writing one (validateDocWritesCommitted).
func withWritesDocs(node string) string {
	return strings.Replace(node, "{", `{"writes_docs": true, `, 1)
}

// adoptedBranchSync brings an adopted local branch level with origin's copy
// before work starts, so the work builds on every commit origin holds. A
// diverged branch is a person's to reconcile, so it stops the run. Commits
// origin gains after adoption are refused by ship's plain push (storyShipPush).
const adoptedBranchSync = "When origin also has the branch, compare the two (git rev-list --left-right --count <branch>...origin/<branch>): behind only, fast-forward it (git merge --ff-only origin/<branch>); ahead only or level, leave it; diverged — each side has commits the other lacks — change nothing more, report both counts and exit non-zero."

// storyShipPush is how the epic story loop's ship step brings a story branch
// up to date and pushes it. A branch origin already has is never rewritten:
// origin/main is merged into it and it is pushed without force, so git itself
// refuses a push that would drop anything origin holds — a commit or a merge
// pushed after adoption, or a merge resolution a rebase would have linearized
// away. Only a branch origin does not have yet is rebased. This replaced
// content checks and a pinned lease, each of which a later review found a
// history shape to slip past (git cherry ignores merges; a check before the
// rebase misses what the rebase drops).
const storyShipPush = "Fetch origin. If origin does not have the branch yet, rebase it onto origin/main — on a conflict run git rebase --abort, report the conflicting files and exit non-zero, never resolving a conflict yourself — and push it with git push -u origin <branch>. " + neverRewriteOrigin

// neverRewriteOrigin is the epic story loop's rule for a branch origin
// already holds, shared by ship and pr-push: merge, never rebase, and push
// without force, so a push that would drop origin's commits is git's to refuse.
// The push names remote and branch: an adopted branch may track nothing, or
// something else, and a bare git push would then fail or update another ref.
const neverRewriteOrigin = "If origin already has the branch, never rewrite it — no rebase, no force: merge origin/main into it (git merge --no-edit origin/main; on a conflict run git merge --abort, report the conflicting files and exit non-zero), then push it by name to its own branch on origin with git push origin <branch>:<branch>, <branch> being the current branch (git branch --show-current) — a plain git push, never --force or --force-with-lease. Git refuses that push when origin holds commits the branch lacks, a merge included; then change nothing more, report the refusal and both shas and exit non-zero, so the run waits for a person."

// storyPRPush is the epic story loop's PR fix-up push. pr-sync merges rather
// than rebases a branch origin has (storySyncMessage), so a plain push always
// fast-forwards unless someone pushed to the PR meanwhile, which git refuses.
// A refusal fails pr-push, which has no failure edge, so the run stops for a
// person rather than retrying a push that would lose work.
const storyPRPush = "Fetch origin. " + neverRewriteOrigin

// dirtyTreeStops ends the epic story loop's preflight: a dirty tree fails
// preflight before select, on main as on a story branch, since a story worked
// over unrelated edits would commit them at ship (Decision 7). The run's own
// writes pass — plan's doc writes (MUX-264 D1) and every worker node's changes
// (MUX-268 D1) — so a retry of a run stopped mid-story finds its own work and
// its ship commits it. A failure stops a fresh launch; on a retry it parks at
// tree-gate, adopt or stop (MUX-268 D3).
const dirtyTreeStops = "Then run " + ownWritesCommand + " If the status lists any other file, tracked or untracked, change nothing — no stash, no commit — list every such file and exit non-zero: a fresh launch stops until the tree is clean, and a retried run asks a person whether to adopt the files. A tree that is clean, or holds only the run's own writes, exits zero, on main or not"

// storyVerifyRule is how an epic story loop worker evidences its work: the
// repo the loop runs in may have no scripts/test-*.sh, so the doc's
// integration-test phase names what to run.
const storyVerifyRule = `Before reporting, run the verification the doc's integration-test phase names — a scripts/test-*.sh script, or the repo's own command that phase names — through the run agent (muxcode send run run \"bash scripts/test-<feature>.sh\" --wait), never the full test suite, which the graph's test node owns, and quote its counts and its task id.`

// storySelectMessage chooses the next story and writes nothing but the
// active-spec pointer: an adopted story's doc may exist only on its branch, so
// the doc is drafted after the switch (MUX-258 Decisions 2, 5, 7).
const storySelectMessage = "Choose the next story of epic ${intent} for this loop. Change nothing but the active spec: clear it first (muxcode spec clear). The candidates are the stories the tracker resolve listed, in that rank order: ${output:tracker-resolve}. Read each with muxcode atlassian jira read <key> — it prints a story's blockers as is blocked by <key> — and list its branches, local and on origin (git branch --all --list '*<key>*'; the loop fetched origin at launch and after each merge) — a branch is the story's only when the key stands whole in its name, not followed by another digit, so a branch named for ABC-123 is not one of ABC-12. Take an In Progress story first, then the rest in rank order. Skip a story, naming why, when: it is Done in Jira; docs/requirements/completed/ holds a doc whose filename starts with its key; a story it is blocked by is not Done; its description names a repository other than this one (the basename of git rev-parse --show-toplevel), or names several — one naming this repository alone, or none, is eligible; or it has more than one branch (a local branch and its origin copy are one branch). Take the first story not skipped and reply with the literal token STORY-SELECTED followed by its key and summary; if it has exactly one branch, add the literal token STORY-HAS-BRANCH followed by that branch's name without origin/. Write no doc, move no file and commit nothing: the draft step writes the doc after any branch switch. If no story qualifies, reply with the literal token NO-STORIES-REMAINING, naming each skipped story and why. A completed selection exits zero either way"

// storyCreateBranchMessage starts a story with no branch on its own branch off
// main, so its work never sits on main (user request 2026-12-16: the loop used
// to work a new story on main and branch only at ship time). The name uses the
// slug rule draft uses for the doc, so branch and doc match.
const storyCreateBranchMessage = "Create the selected story's branch off main. The selection reported: ${output:select}. " + cleanTreeCheck + " Otherwise check the current branch (git branch --show-current): if it is not main, change nothing, report it and exit non-zero. Pull main (git pull --rebase origin main), then take the story key from the selection's STORY-SELECTED line and name the branch <key>-<kebab-case slug of the summary> — the name the doc gets, lowercase, at most 60 characters. If a branch of that name exists locally or on origin (git branch --list <name>, git ls-remote --heads origin <name>), change nothing, report it and exit non-zero. Otherwise create and switch to it off main with git switch -c <name>, each command separate. Never commit and never push. Report the branch and HEAD sha"

// storyDraftMessage writes or reuses the selected story's doc on the branch
// now checked out (MUX-258 Decisions 4, 6, 7). A new doc's filename always
// starts with the story key, whatever the adopted branch is called: the key
// prefix is the story's identity to ${active_story} and to the completed-doc
// skip, and for a new story it matches the branch create-branch made.
const storyDraftMessage = "Write or reuse the requirements doc for the story the loop selected, on the branch now checked out (git branch --show-current), and set it active. The selection reported: ${output:select}. Take the story key from its STORY-SELECTED line and read the story with muxcode atlassian jira read <key>, which lists its subtasks. If docs/requirements/drafts/ or docs/requirements/backlog/ holds a doc whose filename starts with that key, keep it — move a backlog one to drafts/ — and update it rather than overwrite it: keep its recorded work, ticked boxes and ## Tracker mapping as they stand, a phase mapped to several subtasks included, and add only what the story now asks for. Otherwise write docs/requirements/drafts/<key>-<kebab-case slug of the summary>.md, on a created and an adopted branch alike: the filename must start with the key, which names the story to every tracker stage and lets a later selection find the completed doc, and a new story's branch was created under the same name — an adopted branch keeps its own name. A new doc follows the repo's requirements-doc format: the Jira context, acceptance criteria, technical approach, key files, one implementation phase per existing subtask in subtask order, then a final integration-test phase naming the verification to run, every actionable item a checkbox, and a ## Tracker section with one line per subtask phase: Phase <n>: <subtask key>. A story with no subtasks gets phases drafted from its acceptance criteria and no Tracker lines — never create a subtask: a key created mid-run is outside the run's tracker consent. Set its Status to In Progress, set it active (muxcode spec set <path>) and commit nothing. Reply with the path; exit non-zero only if no doc could be written"

// storyBudget is the epic story loop's cap on stories started in one run
// (Decision 9; NO-STORIES-REMAINING is the real end). It sits on
// selected -> story-writes, the one edge every started story crosses exactly
// once and nothing resets: a cap on the return edges counted one budget per
// outcome and never the first story, so it allowed far more than 30.
const storyBudget = "30"

// storyLoopNextEdges routes tracker-done, an advisory stage, back to select on
// every outcome, resetting every inner loop's budget for the next story and
// clearing the acceptance report one story leaves. A resetting edge must carry
// a cap of its own; the stories a run starts are bounded by storyBudget.
func storyLoopNextEdges() string {
	const loop = `"max_iterations": ` + storyBudget + `, "resets_iterations": ["fix->build", "phases-left->refresh", "sync->refresh", "sync-conflict->refresh", "close-spec->criteria", "ship-stuck-gate->ship", "pr-sync->pr-refresh", "pr-sync-conflict->pr-refresh", "pr-fix->pr-build", "pr-reply->ci-watch", "merge-stuck-gate->merge", ` + storyWorkLoops + `], "clears_outputs": ["criteria"]`
	return `{"from": "tracker-done", "to": "select", ` + loop + `},
    {"from": "tracker-done", "to": "select", "outcome": "failure", ` + loop + `},
    {"from": "tracker-done", "to": "select", "outcome": "unknown", ` + loop + `}`
}

// trackerConsentEdges wires the resolve step to the consent gate on every
// outcome — a resolve that failed leaves the run untracked — and the gate to
// next.
func trackerConsentEdges(next string) string {
	return `{"from": "tracker-resolve", "to": "tracker-consent"},
    {"from": "tracker-resolve", "to": "tracker-consent", "outcome": "failure"},
    {"from": "tracker-resolve", "to": "tracker-consent", "outcome": "unknown"},
    {"from": "tracker-consent", "to": "` + next + `"}`
}

// trackerStageNode returns one tracker stage: an advisory plan jira-write
// carrying trackerStageRules and the stage's work. Plan makes the story, epic
// and issue writes of a stage in that one request; a stage that fails — the
// last of a template included — never fails the run.
func trackerStageNode(id, work string) string {
	return `{"id": "` + id + `", "type": "send", "role": "plan", "action": "jira-write", "advisory": true, "message": "` + trackerStageRules + work + `"}`
}

// trackerStageEdges routes a tracker stage to next on every outcome: a tracker
// update never stops the run (MUX-256).
func trackerStageEdges(id, next string) string {
	return `{"from": "` + id + `", "to": "` + next + `"},
    {"from": "` + id + `", "to": "` + next + `", "outcome": "failure"},
    {"from": "` + id + `", "to": "` + next + `", "outcome": "unknown"}`
}

// trackerNoticeJSON is a story-working template's tracker_notice, sent under
// the run's grant when the run fails or parks for a person (sendTrackerNotice).
const trackerNoticeJSON = `"tracker_notice": "Keep the tracker in step under the run's tracker consent: comment on the story and on its GitHub issue that this run has stopped and needs a person — no status change. Tracker items: ${output:tracker-resolve}. A failed write: report its exact output.",`

// freshnessCheckEdges wires freshnessCheckNodes(p, …) to the work it guards. A
// sync with no authoritative result parks at sync-conflict, as a failed one
// does (MUX-259): an unknown outcome with no edge is an unverified hold, which
// auto-approve releases onto the success road.
func freshnessCheckEdges(p, work string) string {
	return `{"from": "` + p + `refresh", "to": "` + work + `"},
    {"from": "` + p + `refresh", "to": "` + p + `sync-gate", "outcome": "failure"},
    {"from": "` + p + `sync-gate", "to": "` + p + `sync"},
    {"from": "` + p + `sync", "to": "` + p + `refresh", "max_iterations": 3},
    {"from": "` + p + `sync", "to": "` + p + `sync-conflict", "outcome": "failure"},
    {"from": "` + p + `sync", "to": "` + p + `sync-conflict", "outcome": "unknown"},
    {"from": "` + p + `sync-conflict", "to": "` + p + `refresh", "max_iterations": 3}`
}

// prRiskChecklist is the defect loop's pre-ship review lens: the classes
// Copilot's PR review raised on #301 and #302 that the local review had
// passed, each costing a fix-push-CI round trip. It is spliced into JSON, so
// it must carry no double quote or backslash.
const prRiskChecklist = " Also check what GitHub Copilot's PR review will look for, each a finding like any other:" +
	" (1) a multi-step create that fails partway leaves no half-built state behind, and a retry rebuilds rather than reuses it;" +
	" (2) a setting is resolved the way the rest of the code resolves it — environment, then config files — never from the environment alone;" +
	" (3) no probe, subprocess or read repeats per item inside a loop when it could run once per batch;" +
	" (4) no alert, message or write can fail silently after the state that would retry it was recorded;" +
	" (5) every new test fails if the production change it guards is removed;" +
	" (6) a command line, header or payload that can carry a secret is scrubbed before it reaches a log, report or diagnose output"

// ciWatchNodeJSON is the one definition of waiting on a PR's CI, shared by
// every template that merges (110-pr-merge, 55-defect-backlog-loop): green
// means every check passed on the PR's current head, never an older commit's
// results or an empty check list.
const ciWatchNodeJSON = `{"id": "ci-watch", "type": "send", "role": "watch", "action": "watch", "timeout_secs": 3600, "message": "Watch the CI checks for this branch's PR's CURRENT head commit. First read the head (gh pr view --json headRefOid) and confirm a CI run exists for exactly that commit (gh run list --commit <headRefOid>); a just-pushed commit's checks take a moment to register, so while none exists re-check every 15s for up to 5 minutes — never treat 'no checks' or an older commit's results as this commit's. Then watch them until they finish (gh pr checks --watch) and report each check's result and the commit it ran on. Only if every check on the current head passed must your reply contain the literal token CI-GREEN; no run for the head after 5 minutes is not green. Otherwise reply CI-RED and never write the green token at all, not even negated. End the reply with the verdict line EXIT=<n> — zero once the watch itself completed, green or red, non-zero only when you could not watch at all: the graph reads that line as this node's result and the token as the CI verdict"}`
