#!/usr/bin/env bash
# Integration test for MUX-261 — Claude Code's folder-trust dialog on a first
# launch in an untrusted repo, under Option A (muxcode answers "Yes").
#
# Hermetic: muxcode and scripts/fixtures/claude-stub built from THIS tree, a
# scratch HOME (so ~/.claude.json is scratch), a private tmux server, work dir
# under /tmp, a scratch daemon in section D only, and never a real claude. A
# bash fake claude draws the dialog exactly as Claude Code 2.1.353 does (lowercase
# "enter to confirm · esc to cancel" footer, "No, exit" pre-selected), moves
# its highlight on Up/Down, and records every character typed into it. Enter on
# "No, exit" prints the real "didn't start because this folder isn't trusted"
# text and exits to the shell; Enter on "Yes" draws the real composer, which
# records every line it receives.
#
#   A  2.1.353 dialog: AutoAccept answers Yes, then wakes the composer —
#      nothing is typed into the dialog and the fake never exits untrusted
#   B  a footer variant muxcode does not recognise: no agent-ready, no wake,
#      nothing typed; deliver --force is refused (injection-refused) and its
#      parked-input clearing sends no keys either — "❯ No, exit" is a menu
#      highlight, not text parked in a composer
#   C  an agent that exited untrusted: agent-health reads it dead (its
#      "❯ No, exit" row stays on screen), AutoAccept reports it once — one
#      claude-untrusted-exit row, one agent-startup-blocked event to edit from
#      daemon — and types nothing into the shell
#   R  recovery with no session restart: relaunched in the same pane, the
#      dialog is answered and the role reads alive
#   W  control: an idle composer takes a deliver --force wake and reads alive
#   P  the "pre-approves N tool permissions" variant is answered Yes
#   N  negative control: a binary built from a copy of this tree with Phase 2's
#      classification reverted logs agent-ready on the dialog and its wake
#      reaches it — the 2026-12-18 defect
#   D  the daemon, against the claude stub launched by the real launcher:
#      an untrusted exit is held with no restart, even with the folder
#      trusted in $HOME/.claude.json, because a scratch CLAUDE_CONFIG_DIR
#      overrides it; once $CLAUDE_CONFIG_DIR/.claude.json records the folder
#      trusted it is relaunched once in the same pane, meets no dialog, and
#      is verified started (agent-recovered)
#
# The fake claude runs under scripts/lib/agent-standin.py so the pane's
# foreground is not a shell (MUX-262).
#
# A coverage floor keeps a skipped section from reporting green.
# Requires go, tmux, jq, git, perl. ~90 s.
#
# Usage: bash scripts/test-claude-trust-first-launch.sh
set -uo pipefail

PASS=0
FAIL=0
EXPECTED_PASS=47

for t in go tmux jq git; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
checkout_state() {
  GIT_OPTIONAL_LOCKS=0 git -C "$REPO" status --porcelain=v1 --untracked-files=all 2>/dev/null
}
REPO_BEFORE=$(checkout_state)
WORK=$(mktemp -d /tmp/claude-trust-XXXXXX)
. "$REPO/scripts/lib/muxcode-version.sh"
. "$REPO/scripts/lib/private-tmux.sh"

export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local
mkdir -p "$WORK/bin" "$WORK/bin-mut" "$WORK/home" "$WORK/config" "$WORK/lifecycle" "$WORK/project" "$WORK/rec"
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode" .) \
  || { echo "SKIP: go build muxcode failed"; rm -rf "$WORK"; exit 2; }
(cd "$REPO/scripts/fixtures/claude-stub" && go build -buildvcs=false -o "$WORK/bin/claude" .) \
  || { echo "SKIP: go build claude-stub failed"; rm -rf "$WORK"; exit 2; }
# The negative-control binary: a copy of this tree with Phase 2's classification
# reverted — the case-sensitive footer match and the drawing check without it.
cp -R "$REPO/tools/muxcode" "$WORK/mut"
perl -0pi -e 's/return strings\.Contains\(strings\.ToLower\(line\), "enter to confirm"\)/return strings.Contains(line, "Enter to confirm")/; s/if !claudeTrustMenuRow\(line\) && !claudeMenuFooterLike\(line\) \{/if !claudeTrustMenuRow(line) {/' "$WORK/mut/bus/provider_claude.go"
MUT_OK=0
if grep -q 'return strings.Contains(line, "Enter to confirm")' "$WORK/mut/bus/provider_claude.go" \
  && ! grep -q '!claudeMenuFooterLike(line)' "$WORK/mut/bus/provider_claude.go" \
  && (cd "$WORK/mut" && go build -buildvcs=false -o "$WORK/bin-mut/muxcode" .); then
  MUT_OK=1
fi
MUX="$WORK/bin/muxcode"
require_muxcode_version "$MUX" v0.1.8 MUX-261 || { echo "  FAIL  binary precondition not met"; rm -rf "$WORK"; exit 1; }

private_tmux_init "$WORK/tmux"
cleanup() {
  local p
  for p in $(cat "$WORK/bg.pids" 2>/dev/null); do kill "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

unset AGENT_ROLE BUS_ROLE MUXCODE_CONFIG MUXCODE_AGENT_CLI
for v in $(env | sed -nE 's/^(MUXCODE_[A-Z_]*_(CLI|MODEL))=.*/\1/p'); do unset "$v"; done
ROLES="serve deploy commit run api watch plan"
for r in $ROLES; do export "MUXCODE_$(echo "$r" | tr '[:lower:]' '[:upper:]')_CLI=claude"; done

SESSION="ctrust-$$"
export BUS_SESSION="$SESSION"
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state"
# Claude's state file is read from CLAUDE_CONFIG_DIR ahead of HOME, so an
# inherited one would point the daemon at the caller's real trust records.
export CLAUDE_CONFIG_DIR="$WORK/claude-config"
mkdir -p "$CLAUDE_CONFIG_DIR"
export MUXCODE_CONFIG_DIR="$WORK/config" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_INSTALL_DIR="$WORK/install" CLAUDE_STUB_TRUST_DIALOG=1 CLAUDE_STUB_TYPED_LOG="$WORK/typed-plan.log"
export PATH="$WORK/bin:$PATH"
mkdir -p "$WORK/install/agents"
printf -- '---\ndescription: Docs\n---\nMaintain docs.\n' >"$WORK/install/agents/planner.md"
LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/$SESSION.log"
P="$WORK/project"
REC="$WORK/rec"
FAKE="$WORK/bin/fakeclaude"

# The fake claude. Args: anything ending in the role, as `agent launch <role>`
# leaves it on the typed line. FAKE_FOOTER overrides the 2.1.353 footer;
# FAKE_PREAPPROVES draws the "pre-approves N tool permissions" variant from
# the 2026-12-18 report, reconstructed from its description.
cat >"$FAKE" <<'FAKE'
#!/bin/bash
role="${!#}"
rec="$FAKE_REC"
footer="${FAKE_FOOTER:-enter to confirm · esc to cancel}"
yes=0
draw() {
  printf '\033[H\033[J'
  if [ -n "${FAKE_PREAPPROVES:-}" ]; then
    printf '%s\n' "Accessing workspace:" "" "$PWD" "" "Quick safety check: Is this a project you created or one you trust?" "" \
      "This folder pre-approves 3 tool permissions in .claude/settings.json:" \
      "Bash(node --version*), Bash(npm ls*), and Bash(pnpm list*)" ""
  else
    printf '%s\n' "────────────────────────────────────────────────────────────" " Trust this folder?" "" " $PWD" "" \
      " Files here can run code without asking. Learn more" ""
  fi
  if [ "$yes" = 1 ]; then printf '   No, exit\n ❯ Yes, I trust this folder\n'; else printf ' ❯ No, exit\n   Yes, I trust this folder\n'; fi
  printf '\n %s\n' "$footer"
}
composer() {
  echo "composer" >>"$rec/$role.state"
  printf '\033[H\033[J'
  printf '%s\n' " ▐▛███▛█   Claude Code v2.1.353" "" "────" "❯ " "────" "  ⏵⏵ bypass permissions on (shift+tab to cycle)"
  stty -echo
  while IFS= read -r line; do printf '%s\n' "$line" >>"$rec/$role.composer-input"; done
  exit 0
}
echo "dialog" >>"$rec/$role.state"
stty -echo -icanon
draw
while IFS= read -rsn1 c; do
  if [ "$c" = $'\e' ]; then
    IFS= read -rsn2 -t 1 rest
    case "$rest" in "[A"|"[B"|"OA"|"OB") yes=$((1 - yes)); draw ;; esac
    continue
  fi
  if [ -z "$c" ]; then
    if [ "$yes" = 1 ]; then stty sane; composer; fi
    stty sane
    echo "untrusted-exit" >>"$rec/$role.state"
    printf '%s\n' "Claude Code didn't start because this folder isn't trusted." "Run claude again and choose Yes, or run it in another folder."
    exit 1
  fi
  printf '%s' "$c" >>"$rec/$role.dialog-input"
done
FAKE
chmod +x "$FAKE"
export FAKE_REC="$REC"

ok() { PASS=$((PASS + 1)); echo "  ok    $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL  $1"; }
check() { local desc=$1; shift; if "$@" >/dev/null 2>&1; then ok "$desc"; else fail "$desc"; fi; }
wait_for() {
  local secs=$1 desc=$2 i=0
  shift 2
  while [ "$i" -lt $((secs * 4)) ]; do
    if "$@" >/dev/null 2>&1; then ok "$desc"; return 0; fi
    sleep 0.25; i=$((i + 1))
  done
  fail "$desc (timeout ${secs}s)"
  return 1
}
not() { ! "$@"; }
rows() { jq -r --arg e "$1" 'select(.event == $e) | .detail' "$LIFELOG" 2>/dev/null | grep -c -- "$2"; }
has_row() { [ "$(rows "$1" "$2")" -ge 1 ]; }
row_count_is() { [ "$(rows "$1" "$2")" -eq "$3" ]; }
state_has() { grep -qxF -- "$2" "$REC/$1.state" 2>/dev/null; }
dialogs_drawn() { [ "$(grep -cxF dialog "$REC/$1.state" 2>/dev/null)" -eq "$2" ]; }
typed_into_dialog() { [ -s "$REC/$1.dialog-input" ]; }
composer_got() { grep -qF -- "$2" "$REC/$1.composer-input" 2>/dev/null; }
type_in() { tmux send-keys -t "$SESSION:$1.1" -l -- "$2"; sleep 0.1; tmux send-keys -t "$SESSION:$1.1" Enter; }
STANDIN="$REPO/scripts/lib/agent-standin.py"
launch_fake() { type_in "$1" "${2:+FAKE_FOOTER='$2' }python3 '$STANDIN' run $FAKE agent launch $1"; }
ping_role() { BUS_ROLE=edit "$MUX" send "$1" ping "MUX-261 ping for $1" >/dev/null 2>&1; }
auto_accept() { "$MUX" launch --auto-accept "$SESSION" "$@" >/dev/null 2>&1; }
alive() { "$MUX" agent-health --check "$1"; }
edit_events() { "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "agent-startup-blocked"; }
wake_hit_dialog() { typed_into_dialog "$1" || state_has "$1" untrusted-exit; }
pane_has() { tmux capture-pane -p -t "$SESSION:$1.1" -S -50 | grep -qF -- "$2"; }
pane_pid() { tmux display-message -p -t "$SESSION:$1.1" '#{pane_pid}'; }
stub_up() { [ -n "$(pgrep -P "$(pane_pid "$1" || echo 0)" -x claude 2>/dev/null | head -1)" ]; }
stub_dialog_input() { grep -q '^dialog:' "$CLAUDE_STUB_TYPED_LOG" 2>/dev/null; }

echo "=== MUX-261 Claude trust dialog on first launch ==="

tmux new-session -d -s "$SESSION" -n serve -x 160 -y 45 -c "$P" "/bin/bash --noprofile --norc"
tmux set-option -g default-command "/bin/bash --noprofile --norc"
tmux split-window -h -t "$SESSION:serve" -c "$P"
for w in deploy commit run api watch plan edit; do
  tmux new-window -t "$SESSION" -n "$w" -c "$P"
  tmux split-window -h -t "$SESSION:$w" -c "$P"
done
sleep 0.5
for w in $ROLES; do
  type_in "$w" "export AGENT_ROLE=$w BUS_ROLE=$w FAKE_REC='$REC' PS1='\$ '; clear"
done
"$MUX" init "$SESSION" >/dev/null 2>&1 || true
sleep 0.5

# ── A: the 2.1.353 dialog is answered Yes, the wake lands in the composer ─
echo "-- A: 2.1.353 dialog, Option A"
ping_role serve
launch_fake serve
wait_for 5 "A: the fake drew the dialog" state_has serve dialog
auto_accept serve
check "A: AutoAccept logged trust-prompt for serve" has_row trust-prompt serve
check "A: the dialog was answered Yes — the fake reached its composer" state_has serve composer
check "A: the fake never exited untrusted" not state_has serve untrusted-exit
check "A: nothing was typed into the dialog" not typed_into_dialog serve
check "A: serve was logged agent-ready" has_row agent-ready serve
wait_for 5 "A: the startup wake reached the composer" composer_got serve "You have new messages"

# ── B: an unrecognised footer variant is never read as idle ─────────
echo "-- B: unknown footer variant"
ping_role deploy
launch_fake deploy "press enter to continue · esc to cancel"
wait_for 5 "B: the fake drew the variant dialog" state_has deploy dialog
"$MUX" launch --auto-accept "$SESSION" deploy >/dev/null 2>&1 &
bg=$!
echo "$bg" >>"$WORK/bg.pids"
sleep 6
kill "$bg" 2>/dev/null
check "B: deploy was never logged agent-ready" not has_row agent-ready deploy
check "B: nothing was typed into the variant dialog" not typed_into_dialog deploy
check "B: the variant dialog is still up — no Enter reached it" not state_has deploy untrusted-exit
"$MUX" deliver deploy --force >/dev/null 2>&1
check "B: deliver --force into the dialog was refused" has_row injection-refused "deploy: pane shows the folder-trust dialog"
check "B: still nothing typed after the refused deliver" not typed_into_dialog deploy

# ── C: an agent that exited untrusted is reported once, typed into never ─
echo "-- C: untrusted exit"
launch_fake commit
wait_for 5 "C: the fake drew the dialog" state_has commit dialog
tmux send-keys -t "$SESSION:commit.1" Enter
wait_for 5 "C: Enter on the pre-selected No exited the fake" state_has commit untrusted-exit
sleep 0.5
check "C: agent-health reads the exited agent dead" not alive commit
auto_accept commit
auto_accept commit
check "C: one claude-untrusted-exit row for commit" row_count_is claude-untrusted-exit commit 1
check "C: AutoAccept logged startup-blocked, not agent-ready" has_row startup-blocked commit
check "C: commit was never logged agent-ready" not has_row agent-ready commit
check "C: exactly one agent-startup-blocked event reached edit" [ "$(edit_events)" -eq 1 ]
check "C: nothing was typed into the dialog before or after the exit" not typed_into_dialog commit

# ── R: relaunched in the same pane, the role comes up ───────────────
echo "-- R: recovery without a session restart"
launch_fake commit
wait_for 5 "R: the relaunch drew a fresh dialog" dialogs_drawn commit 2
auto_accept commit
check "R: the relaunch's dialog was answered Yes" state_has commit composer
check "R: commit reads alive after the relaunch" alive commit

# muxcode:control W: negative control for B — an idle composer takes the deliver the dialog refused
echo "-- W: negative control, idle composer"
launch_fake run
wait_for 5 "W: the fake drew the dialog" state_has run dialog
tmux send-keys -t "$SESSION:run.1" Down
sleep 0.3
tmux send-keys -t "$SESSION:run.1" Enter
wait_for 5 "W: the fake reached its composer" state_has run composer
ping_role run
"$MUX" deliver run --force >/dev/null 2>&1
wait_for 5 "W: deliver --force typed the notification into the composer" composer_got run "ping"
# muxcode:control-end

# ── P: the "pre-approves N tool permissions" variant is a trust prompt ─
echo "-- P: pre-approves variant"
ping_role api
type_in api "FAKE_PREAPPROVES=1 python3 '$STANDIN' run $FAKE agent launch api"
wait_for 5 "P: the fake drew the pre-approves dialog" state_has api dialog
auto_accept api
check "P: AutoAccept logged trust-prompt for api" has_row trust-prompt api
check "P: the variant was answered Yes — the fake reached its composer" state_has api composer
check "P: nothing was typed into the variant dialog" not typed_into_dialog api
check "P: api was logged agent-ready once past the dialog" has_row agent-ready api

# muxcode:control N: negative control — Phase 2's classification reverted, the wake lands in the dialog
echo "-- N: negative control, Phase 2 reverted"
check "N: the reverted binary built from a copy of this tree" [ "$MUT_OK" = 1 ]
ping_role watch
launch_fake watch
wait_for 5 "N: the fake drew the dialog" state_has watch dialog
"$WORK/bin-mut/muxcode" launch --auto-accept "$SESSION" watch >/dev/null 2>&1 &
bg=$!
echo "$bg" >>"$WORK/bg.pids"
wait_for 10 "N: the reverted classifier typed the wake into the dialog — the defect" wake_hit_dialog watch
kill "$bg" 2>/dev/null
check "N: the reverted classifier logged agent-ready on the dialog" has_row agent-ready watch
# muxcode:control-end

# ── D: the daemon holds an untrusted exit, then relaunches it once trusted ─
echo "-- D: daemon recovery once the folder is trusted"
for r in serve deploy commit run api watch edit; do "$MUX" agent-health --stop "$r" >/dev/null 2>&1; done
type_in plan "muxcode agent launch plan"
wait_for 15 "D: the claude stub drew the trust dialog" pane_has plan "Trust this folder?"
tmux send-keys -t "$SESSION:plan.1" Enter
wait_for 10 "D: Enter on the pre-selected No exited the stub untrusted" pane_has plan "didn't start because this folder isn't trusted"
MUXCODE_AGENT_HEALTH_CHECK_SECS=3 MUXCODE_DEFINITION_CHECK_SECS=3 MUXCODE_CONTROL_PANE_DISABLE=1 \
  MUXCODE_FORCE_RESPOND_DISABLE=1 MUXCODE_AGENTDEFS_WATCH_DISABLE=1 MUXCODE_TMP_CLEANUP_THRESHOLD=0 \
  MUXCODE_ACTIVE_WATCHDOG_SECS=0 MUXCODE_PROMPT_AGENT_DISABLE=1 \
  "$MUX" watch "$SESSION" --poll 2 >>"$WORK/daemon.log" 2>&1 &
echo "$!" >>"$WORK/bg.pids"
wait_for 15 "D: health reported the untrusted exit" has_row claude-untrusted-exit plan
TRUST_RECORD=$(printf '{"projects":{"%s":{"hasTrustDialogAccepted":true}}}' "$(cd "$P" && pwd -P)")
printf '%s\n' "$TRUST_RECORD" >"$HOME/.claude.json"
sleep 8
check "D: no restart while the folder is trusted only in \$HOME/.claude.json — CLAUDE_CONFIG_DIR wins" not has_row agent-restart plan
printf '%s\n' "$TRUST_RECORD" >"$CLAUDE_CONFIG_DIR/.claude.json"
wait_for 20 "D: health relaunched plan once the folder was trusted" has_row claude-untrusted-relaunch plan
wait_for 25 "D: a claude stub is up in the same pane — no session restart" stub_up plan
wait_for 25 "D: plan reads alive" alive plan
wait_for 30 "D: the restart was verified — agent-recovered" has_row agent-recovered plan
check "D: exactly one restart" row_count_is agent-restart plan 1
check "D: the relaunch met no dialog — nothing typed into one" not stub_dialog_input

REPO_AFTER=$(checkout_state)
check "the checkout is unchanged" [ "$REPO_BEFORE" = "$REPO_AFTER" ]

echo
echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS) ==="
if [ "$FAIL" -gt 0 ]; then exit 1; fi
if [ "$PASS" -lt "$EXPECTED_PASS" ]; then
  echo "FAIL: coverage floor — expected at least $EXPECTED_PASS checks to pass"
  exit 1
fi
exit 0
