# MUX-265: Allow `cdk destroy` on Non-Prod Environments for the Deploy Agent

The deploy agent cannot tear down a stack in any environment. A static deny in the Claude Code
settings muxcode installs refuses every `cdk destroy`, and a deny outranks every allow. The user
wants teardowns on dev and qa/stage allowed and prod still refused. That takes a rule that can
read the command and decide by environment, which a static deny cannot do.

## Context

### Origin

User request, 2026-12-21, typed to edit and relayed to plan: "tear downs on dev and qa/stage
should be allowed in muxcode."

### What was seen

In another session on 2026-12-21 the deploy agent tried to tear down a feature-branch
observability stack in a non-prod account, using a named AWS profile. Claude Code refused the
call: "Permission to use Bash with command … cdk destroy … has been denied." The AWS profile
itself worked. Described by edit from the user's screenshot; plan did not see the image.

### Cause

Found by edit and confirmed by plan, reading only:

| Where | What |
|-------|------|
| `config/settings.json`, `permissions.deny` | `"Bash(cdk destroy*)"`, beside `"Bash(terraform destroy*)"`, `"Bash(kubectl delete*)"` and others |
| `Makefile`, `install` | Copies `config/settings.json` and runs `scripts/merge-claude-settings.sh --upgrade` into `~/.claude/settings.json` |
| `scripts/merge-claude-settings.sh` | Merges deny entries as a union (jq path line 124, python path line 204). It prunes exactly one old entry, `"Bash(rm -rf /)*"` (lines 121 and 202) |
| `bus/profile.go`, deploy profile | Allows `Bash(cdk *)`, `Bash(envName=* cdk *)`, `Bash(export envName=* && cdk *)`. Claude Code applies deny before allow, so these never reach `cdk destroy` |
| `bus/hook.go` | The deploy classification patterns already include `cdk*destroy`, so a destroy that ran would be recorded as a deploy step |

Two consequences for the fix:

- Removing the entry from `config/settings.json` is not enough. The merge is additive, so every
  machine that has installed muxcode keeps the deny in `~/.claude/settings.json` until the merge
  prunes it.
- `~/.claude/settings.json` is the user's global Claude Code file. The deny there covers every
  Claude Code session on the machine, not only muxcode agents. Pruning it removes that cover
  wherever muxcode's hook guard does not run (D5).

## Requirements

### Open decisions

The user has not decided these. None is picked here.

- [ ] **D1. How the environment is identified.** (a) An explicit `envName` in the command only — `envName=dev01 cdk destroy`, `export envName=… && cdk destroy`, `-c envName=…` — refused when it names prod or is absent. (b) As (a), plus an AWS account allowlist in `.muxcode/config` (for example `MUXCODE_DESTROY_ACCOUNTS`) matched through `--profile`, which covers a profile-only command like the one that was refused. (c) Refused only when prod is named
- [ ] **D2. Which environment names count as non-prod.** The user named dev and qa/stage. `sand` is in the user's account pattern (`sand01`, `dev01`, `stage01`, `prod01`) and was not named. Whether the match is by prefix
- [ ] **D3. Other tools.** Whether `terraform destroy` and `pulumi destroy` get the same treatment, or keep their static deny
- [ ] **D4. A second check.** Whether a deploy-role destroy also needs a confirmation or a graph gate, or the guard alone is enough
- [ ] **D5. Sessions outside muxcode.** Pruning the deny from `~/.claude/settings.json` removes it for Claude Code sessions muxcode does not guard. Whether that is accepted, or the rule must also hold there

### Acceptance criteria

- [ ] The deploy agent can run `cdk destroy` against an environment proven non-prod by the rule D1 chooses
- [ ] `cdk destroy` is refused when the environment is prod, and when it cannot be identified; the refusal names what was missing
- [ ] `cdk destroy` is refused for every role other than deploy, whatever the environment
- [ ] The refusal comes from `muxcode hook guard`, with a reason, and is logged as a guard denial
- [ ] `config/settings.json` no longer carries `"Bash(cdk destroy*)"`, and an install prunes it from an existing `~/.claude/settings.json` on both the jq and the python path
- [ ] A user's own deny entries in `~/.claude/settings.json` are untouched by the prune
- [ ] Every wrapped form is judged the same way as the bare one: `npx cdk destroy`, `pnpm cdk destroy`, `pnpm exec cdk destroy`, a `cd <dir> &&` prefix, an `envName=` prefix, an `export envName=… &&` prefix, and a command inside a `;`, `&&` or `|` chain
- [ ] `--all`, a wildcard stack name and `--force` are each either refused or covered by the rule; the spec records which
- [ ] A successful destroy is recorded as a deploy step, as the classification patterns already intend
- [ ] The other destructive denies (`kubectl delete`, and `terraform destroy` unless D3 says otherwise) stay as they are

### Technical approach

1. **A guard rule replaces the static deny.** A new `Check…Guard` in `GuardDecisionFor`
   (`bus/hook.go`) reads the command through `parseShellStatements` (`bus/evidence_guard.go`),
   finds a `cdk destroy` in any statement, and allows it only for the deploy role and only when
   the environment is proven non-prod. It fails closed: an environment it cannot read is a
   refusal.
2. **Prune the old deny.** `scripts/merge-claude-settings.sh` removes `"Bash(cdk destroy*)"` on
   both paths, the way it removes `"Bash(rm -rf /)*"`, before merging.
3. **Non-Claude providers.** The static deny only ever bound Claude Code. Deploy stays on Claude
   by default; record what a deploy role moved to another provider gets.

Order matters: the guard rule ships in the same change as the prune, so there is no release in
which neither refuses a prod destroy.

### Key files

| File | Purpose |
|------|---------|
| `config/settings.json` | The static deny list |
| `scripts/merge-claude-settings.sh` | The additive merge and its one prune, jq and python paths |
| `Makefile` | `install` runs the merge |
| `tools/muxcode/bus/hook.go` | `GuardDecisionFor`; the deploy classification patterns |
| `tools/muxcode/bus/evidence_guard.go` | `parseShellStatements` |
| `tools/muxcode/bus/profile.go` | The deploy role's tool profile |
| `agents/` (the deploy agent's definition) | What deploy is told about teardowns |
| `docs/hooks.md`, `docs/agents.md`, `docs/configuration.md` | The guard rule, the deploy role, any new config key |

## Implementation

### Phase 1: Decisions and survey

- [ ] Record the user's answers to D1 to D5 here
- [ ] List every form in which a session has run or tried `cdk destroy` (history rows, guard denials), so the rule covers real commands
- [ ] Record what the hook guard covers outside a muxcode session, for D5

### Phase 2: The guard rule

- [ ] A guard check allows `cdk destroy` for deploy on a proven non-prod environment and refuses it otherwise, naming what was missing
- [ ] It reads every statement of a chained command and every wrapped form in the acceptance criteria
- [ ] It fails closed on an environment it cannot identify
- [ ] Unit tests: allowed for deploy on each non-prod name D2 lists
- [ ] Negative controls, one each: prod named, no environment, a non-deploy role, prod hidden in a later statement of a chain, a prod account behind a profile (if D1 chooses b)
- [ ] `--all`, wildcard stack names and `--force` behave as recorded

### Phase 3: Remove and prune the static deny

- [ ] `"Bash(cdk destroy*)"` is removed from `config/settings.json`
- [ ] `merge-claude-settings.sh` prunes it on the jq path and on the python path
- [ ] A user-added deny entry survives the merge (control)
- [ ] D3 applied: `terraform destroy` and `pulumi destroy` handled as decided

### Phase 4: Docs

- [ ] `docs/hooks.md`: the new guard rule and its refusal reasons (via plan)
- [ ] `docs/agents.md` and the deploy agent's definition: when a teardown is allowed
- [ ] `docs/configuration.md`: any new config key
- [ ] `CLAUDE.md`: one line under Guards, with a link

### Phase 5: Integration test

- [ ] Create `scripts/test-env-scoped-destroy.sh`: hermetic, a stub `cdk` on `PATH` that records its arguments and never reaches AWS, coverage floor, entry in `docs/integration-tests.md` (via plan)
- [ ] The guard allows a non-prod `cdk destroy` for deploy → the stub is reached
- [ ] Negative control: a prod environment → refused, the stub not reached
- [ ] Negative control: no environment named → refused
- [ ] Negative control: any non-deploy role on a non-prod environment → refused
- [ ] The merge script, run on a fixture `~/.claude/settings.json` holding the old deny and one user deny → the old deny is gone and the user's remains, on both the jq and the python path
- [ ] Run the script through the run agent → every check passes

### Post-merge

- [ ] After an install, `~/.claude/settings.json` no longer carries `"Bash(cdk destroy*)"`
- [ ] The deploy agent tears down a real non-prod stack, and a prod destroy is refused in a live session

## Status

Backlog
