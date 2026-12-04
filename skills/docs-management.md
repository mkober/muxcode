---
name: docs-management
description: Manage documentation lifecycle — move specs, update status, check off phases
roles:
  - plan
  - edit
tags:
  - docs
  - requirements
  - specs
---

## Documentation lifecycle management

Manage requirements specs through their lifecycle: backlog -> drafts -> completed.

### Checkbox convention

**All actionable items in requirements docs MUST use checkboxes** (`- [ ]` / `- [x]`). This includes:
- Acceptance criteria
- Implementation phase steps
- Task lists within phases
- Any item that represents work to be done or verified

Never use plain bullet points (`-`) for trackable tasks. When creating new specs or editing existing ones, convert plain bullets to checkboxes if they represent actionable work. This enables progress tracking — agents and humans can see at a glance what's done vs pending.

### Integration test phase required

**Every requirements doc MUST include a dedicated integration test phase** as the final (or near-final) implementation phase. This phase must contain either:

1. **Specific automatable test steps** written as checkboxes that describe verifiable behavior:
   ```markdown
   ### Phase N: Integration test
   - [ ] Reload build+test agents with --cli opencode → verify config changed
   - [ ] Run --provider filter → verify only matching agents reloaded
   - [ ] Restore original config → verify agents back on original CLI
   ```

2. **A step to create a test automation script** (`scripts/test-{feature}.sh`):
   ```markdown
   ### Phase N: Integration test
   - [ ] Create `scripts/test-{feature}.sh` with end-to-end verification
   - [ ] Script tests: prerequisite checks, happy path, error handling, cleanup
   - [ ] Run script and verify all checks pass
   ```

The integration test phase validates end-to-end behavior — not just unit tests. It should exercise the feature as a user would, across component boundaries.

### Move a spec between directories

Move specs to reflect their current state:

```bash
# Move from backlog to drafts (starting work)
git mv docs/requirements/my-feature.md docs/requirements/drafts/my-feature.md

# Move from drafts to completed (fully implemented)
git mv docs/requirements/drafts/my-feature.md docs/requirements/completed/my-feature.md
```

After moving, update cross-references in other docs that link to the old path.

### Update status field

Find and update the `## Status` section at the bottom of a spec:

- `Draft` — initial design, not yet started
- `In Progress` — actively being implemented
- `Complete` — fully implemented and verified

### Check off acceptance criteria

Acceptance criteria use markdown checkboxes. Check them off as phases complete:

```markdown
### Phase 1: Core implementation

- [x] Feature A implemented
- [x] Tests written and passing
- [ ] Documentation updated
```

Change `- [ ]` to `- [x]` for completed items.

An item **deferred to another backlog spec** is also checked off, annotated with the spec it moved to:

```markdown
- [x] Actor provenance at write time — deferred to [MUX-185](../backlog/MUX-185-history-row-provenance-declared-not-proven.md)
```

An open box holds `SpecCurrentPhase` on its phase and blocks `50-spec-to-pr` on work this spec has decided it will never do. The annotation is what keeps the tick honest — it reads as handed off, not done. Partial or unverified work still stays unchecked.

An item that stays **open in this spec** but must not hold the loop — one waiting on a user decision — is parked under a `### Deferred` heading inside `## Implementation` (MUX-143). The heading ends the phase, so its boxes belong to no phase and the loop moves on to the next phase with open work; they still count as open, so the spec cannot close until each is ticked or annotated as deferred to another spec:

```markdown
### Phase 2: Config
- [x] Wire the config loader

### Deferred
- [ ] Populate the prod role list — only on a user decision
```

A step that can only follow the **merge** — Jira to Done, a post-deploy check, production validation — goes under a `### Post-merge` heading at the end of `## Implementation` (MUX-252). It ends the phase as `### Deferred` does, but close-out **accepts** its boxes open: the spec moves to `completed/` before the PR, and its status line names the open count. Tick them in `completed/` once done, and drop the count:

```markdown
### Post-merge
- [ ] Transition PROJ-123 to Done
- [ ] Verify the dashboard in prod

## Status

Complete (2 post-merge open)
```

Close out before the PR: `gh pr create` on a branch whose spec is still in `drafts/` is refused, and `110-pr-merge` parks at a gate before merging one. `muxcode spec stale` lists drafts whose PR already merged and completed specs with post-merge items open.

### Update phase status tables

Some specs use tables to track phase status:

```markdown
| Phase | Status |
|-------|--------|
| Phase 1 | Complete |
| Phase 2 | In Progress |
| Phase 3 | Not Started |
```

### Cross-reference verification

When updating docs, verify that:
- File paths in "Key files" tables still exist (`ls` or `Glob` to check)
- Cross-links to other docs use correct relative paths
- Code examples match current function signatures
