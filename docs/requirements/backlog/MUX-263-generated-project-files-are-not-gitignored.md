# MUX-263: Files muxcode Generates in a Project Are Not Gitignored

**Tracking:** [mkober/muxcode#324](https://github.com/mkober/muxcode/issues/324)

Starting a muxcode session in a repo leaves new untracked files and hidden folders in it:
`.claude/settings.json`, `.codex/` hooks and role files, a `CLAUDE.md` stub, `.muxcode/config`.
muxcode writes them and tells git nothing, so they show in `git status`, and a `git add -A` stages
them. The user has to add each folder to `.gitignore` by hand, in every repo.

## Context

### Origin

User report, 2026-12-18, typed to edit and relayed to plan: "file a defect for stray files and
hidden folders that muxcode adds to a new session, these should be added to gitignore
automatically." The stray files in that report are a different defect,
[MUX-262](../completed/MUX-262-notification-text-runs-as-a-shell-command.md).

### What was seen

From the user's screenshot of an agent's report in a new-repo session (described by edit; plan did
not see the image):

- `.claude` (holding `.claude/settings.json`) and `.codex` (hooks and role files) were untracked
  and not ignored. The user added both to `.gitignore` by hand.
- `.muxcode` and `.opencode` were already in that repo's `.gitignore`.

### What muxcode writes into a project

| Path | Written by | When |
|------|-----------|------|
| `.muxcode/config` | `InitProjectFiles` (`bus/project_init.go`, MUX-207) | Session start, when missing |
| `.claude/settings.json` | `InitProjectFiles` | Session start, when missing |
| `CLAUDE.md` (a stub) | `InitProjectFiles` | Session start, when missing |
| `.muxcode/memory/` | Project memory (MUX-223) | On first memory write |
| `.codex/hooks.json` | `PrepareCodexHooks` (MUX-159) | Before every Codex launch |
| `.codex/AGENTS.md` and role files | `WriteAgentConfig` | Every Codex launch and reload |
| `.opencode/agents/*.md`, `.opencode/plugin/muxcode-scrub.ts` | `WriteAgentConfig` | Every OpenCode launch |
| `.agents/agents/muxcode-<role>.md`, `.agents/hooks.json` | [MUX-017](../completed/MUX-017-gemini-cli-provider.md) | Every `agy` launch |
| `.gemini/system-<role>.md`, `.gemini/settings.json` | MUX-017, not yet built | Every `gemini` launch |

MUX-207 creates its files "untracked and never overwriting". Untracked is not ignored.

### What muxcode does about git today

Nothing, in a user's project. No code in `tools/muxcode/bus/` writes a `.gitignore` or
`.git/info/exclude`. The muxcode repo's own `.gitignore` lists the generated Codex and OpenCode
files, but those lines were added by hand and cover only this repo.

This matters to MUX-017. Its decision M1 says the `agy` and `gemini` files muxcode generates are
"gitignored, as the `.codex` files are", and its Phase 2 has a criterion to do it "by the same
mechanism as the `.codex` files". In a user's project there is no such mechanism. This spec is
where it gets built; MUX-017 should use it rather than invent a second one.

### Decisions this spec needs from the user

Each is a real choice. The phases below are written around them and none is built before its
answer is recorded.

| # | Question | Options |
|---|----------|---------|
| D1 | Where does the ignore rule go? | **`.gitignore`** — what the report asks for; it is a tracked file, so the change shows in `git status`, travels with the repo and benefits teammates, and muxcode would be editing a file the team owns. **`.git/info/exclude`** — local to this clone, never shows as a change, nothing to commit; teammates get nothing and each clone is set up when muxcode first runs in it |
| D2 | Whole folders, or only muxcode's files? | **Whole folders** (`.claude/`, `.codex/`) — simple, and what the user did by hand; hides anything a team later puts there on purpose, such as a shared `.claude/settings.json` or `.claude/agents/`. **Only the files muxcode writes** — nothing of the team's is hidden; the list has to track every file muxcode generates |
| D3 | The `CLAUDE.md` stub | Left visible today, on purpose, for the user to fill in and commit. **Keep it visible**, or **ignore it** like the rest |
| D4 | A repo with no `.gitignore` (only if D1 is `.gitignore`) | **Create one**, or fall back to `.git/info/exclude` |

Fixed whatever the answers, because the alternative loses work or hides it:

- muxcode ignores only a path it created. A file git already tracks is never added: a tracked
  `.claude/settings.json` or a committed `CLAUDE.md` stays visible.
- Adding is idempotent, inside one marked block muxcode owns. Lines outside the block are never
  changed, reordered or removed.
- A folder that is not a git repository gets nothing and no error.

## Requirements

### Acceptance criteria

- [ ] After a session's first start in a git repo, `git status` shows none of the files muxcode generated there, apart from any the user's decisions leave visible
- [ ] A path git already tracks is never ignored by muxcode
- [ ] muxcode's ignore rules live in one marked block; a second start changes nothing, and every line outside the block is byte-identical
- [ ] Every generated path in the table above is covered by one list in the code, and a new generator that is not on the list fails a test
- [ ] MUX-017's `agy` and `gemini` files use this mechanism and no other
- [ ] The user's decisions D1 to D4 are recorded here and built
- [ ] In a folder that is not a git repository nothing is written and nothing fails

### Technical approach

- One registry of the project-relative paths muxcode generates, each entry naming its writer.
  Every writer registers its path; a test walks the writers and fails on an unregistered one.
- One function, run at session start after `InitProjectFiles` and again whenever a writer creates a
  path for the first time, that asks git which registered paths are tracked
  (`git ls-files --error-unmatch`), drops those, and writes the rest into the marked block.
- The block is rewritten whole from the registry each time, so a path muxcode stops generating
  leaves it.

### Key files

| File | Purpose |
|------|---------|
| `tools/muxcode/bus/project_init.go` | `InitProjectFiles`, `InitSessionProject`, `announceProjectInit` |
| `tools/muxcode/bus/codex_hooks.go` | `PrepareCodexHooks`, `.codex/hooks.json` |
| `tools/muxcode/bus/launch.go`, `reload.go` | `WriteAgentConfig` callers |
| `tools/muxcode/bus/config.go` | `ProjectMemoryDir` |
| `.gitignore` (this repo) | The hand-written list this mechanism replaces for users' projects |

### Related

- [MUX-207](../completed/MUX-207-xcode-project-compatibility.md) — session-start init
- [MUX-017](../completed/MUX-017-gemini-cli-provider.md) — decision M1 and its Phase 2 gitignore criterion
- [MUX-261](../completed/MUX-261-claude-trust-dialog-read-as-idle-and-answered-no.md) — the same first-session path; the `.claude/settings.json` muxcode creates there is also what Claude's trust dialog names
- MUX-236 — nothing an integration script runs writes into the checkout

## Implementation

### Phase 1: Decisions and inventory

- [ ] Record the user's answers to D1, D2, D3 and D4 in this spec
- [ ] Confirm the table of generated paths against the code: every path muxcode writes under a project directory, its writer, and whether it is rewritten on every launch

### Phase 2: The registry

- [ ] One registry lists every generated project path with its writer
- [ ] A test fails when a function writes under the project directory a path that is not in the registry
- [ ] The registry's patterns follow D2: whole folders, or only muxcode's files

### Phase 3: Writing the ignore rules

- [ ] At session start in a git repo, the registered paths muxcode created and git does not track are written to the location D1 names, inside one marked block
- [ ] A path git tracks is left out, pinned by a test with a tracked `.claude/settings.json` (control: the same path untracked is ignored)
- [ ] A second start writes nothing; a third with one more generated path adds only that line
- [ ] Lines outside the block are byte-identical before and after, including a file with no trailing newline and one with CRLF line endings
- [ ] A missing ignore file is handled as D4 says
- [ ] A folder that is not a git repository: nothing written, no error, no lifecycle warning
- [ ] A linked worktree resolves to the right file for D1's choice
- [ ] The `project-init` lifecycle row and the edit notice name what was added

### Phase 4: Later writers and MUX-017

- [ ] A path first created after session start (a Codex launch, a memory write, a reload to another provider) is added when it is created, by the same function
- [ ] MUX-017's Phase 2 gitignore criterion is met by registering its paths here; its "same mechanism as the `.codex` files" wording is corrected to name this spec
- [ ] The muxcode repo's own hand-written `.gitignore` lines for generated files are left as they are

### Phase 5: Integration test

- [ ] Create `scripts/test-generated-files-gitignored.sh`: hermetic, a scratch git repo under `/tmp`, private tmux server, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] Start a session in the scratch repo with stand-in agents on Claude and Codex → `git status --porcelain` lists nothing muxcode generated, apart from what the decisions leave visible
- [ ] The same with `.claude/settings.json` committed beforehand → it stays tracked, and an edit to it still shows in `git status`
- [ ] Start the session twice → the ignore file is byte-identical after the second start
- [ ] An ignore file with the user's own lines → those lines are unchanged
- [ ] A folder that is not a git repository → the session starts and no ignore file appears
- [ ] Negative control: disable the writer → the first check fails, listing the generated paths
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] Start a session in a real new repo → `git status` is clean of muxcode's files without touching `.gitignore` by hand

## Status

Backlog
