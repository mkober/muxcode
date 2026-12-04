#!/usr/bin/env bash
# Integration test for MUX-251 — measured branch time reaches the spec.
#
# A review a graph run dispatched was suppressed as graph-owned even when its
# run had no node to verify it (30-build-test-review, 70, 80, 90), a graph
# verify-spec carried no time request, nothing recorded time at close-out, a
# passing review with no active spec returned silently, and a 55 loop's work on
# main was never measured. The script plays review and plan; plan's stand-in
# runs the recording procedure agents/planner.md states, against the real CLI
# and ledger — it proves the contract holds, not that the agent follows it.
#
#   A. A 30-shaped run (no verify node) answered clean: one daemon verify-spec
#      naming the branch, a plan-verify-graph-unowned row and no owned row; the
#      stand-in records the ledger total and unrecordedSeconds reads 0
#   B. Negative control: the same run answered failing sends plan nothing
#   C. A run `review` → `update-spec` answered clean: one verify-spec, the
#      run's, naming the branch, with the owned row naming update-spec
#   D. A graph close-spec with no verify-spec answered names the branch; the
#      close-out records the ledger total
#   E. A passing review with no active spec writes plan-verify-skipped and
#      sends plan nothing
#   F. A hand close-out sent as update-docs, naming no branch, records it
#   G. Negative control: a close-out refused for an open item leaves the spec
#      byte-identical and lastRecordedSeconds unchanged
#   H. A 55-defect-backlog-loop run on main with an active spec: its
#      verify-spec and close-spec name the ship branch, real daemon accrual on
#      main lands on the ship row, `branch-time show` names it, a hand
#      close-out naming no branch records it via accruesTo; cancelled, the run
#      accrues nothing further and the same close-out records nothing
#   I. Negative control: on main with only another template's run, neither
#      dispatch nor a hand review's verify-spec names a branch, nothing accrues
#   J. Control: a build without Phase 2's reachability test writes
#      plan-verify-graph-owned for the 30-shaped run and sends plan nothing —
#      the 2026-11-20 row
#
# Accrual is driven by a `build` window whose agent pane shows a working line
# ("esc to interrupt"), the activity signal checkBranchTime reads; removing the
# window makes the session idle, which flushes pending time to the ledger.
#
# ISOLATION: muxcode built from the tree (MUXCODE_GRAPH_OWNED_VERIFY_TIME_BIN
# overrides); scratch HOME, XDG_STATE_HOME, ledger, lifecycle log, config,
# memory and committed repos; one BUS_SESSION and daemon per section; a private
# tmux server (scripts/lib/private-tmux.sh).
#
# REQUIRES: go, tmux, jq, git. ~2 min, mostly the two builds.
#
# Usage: bash scripts/test-graph-owned-verify-time.sh
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # review and plan are played by the script (MUX-145)

FLOOR=50
REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

GREEN=$'\033[0;32m'; RED=$'\033[0;31m'; NC=$'\033[0m'
pass=0; fail=0
ok()  { echo "  ${GREEN}PASS${NC}  $*"; pass=$((pass + 1)); }
bad() { echo "  ${RED}FAIL${NC}  $*"; fail=$((fail + 1)); }

for tool in go tmux jq git; do
  command -v "$tool" >/dev/null 2>&1 || { echo "  FAIL  $tool is required"; exit 1; }
done

WORK=$(mktemp -d "${TMPDIR:-/tmp}/graph-owned-verify-time-XXXXXX")
# The socket lives under a short /tmp path: $TMPDIR on macOS pushes it past the
# 104-byte sun_path limit, and every tmux call then fails "File name too long".
TMUXDIR=$(mktemp -d /tmp/ovt-XXXXXX)
. "$REPO_ROOT/scripts/lib/private-tmux.sh"
private_tmux_init "$TMUXDIR"
DPIDS=""
cleanup() {
  local p
  for p in $DPIDS; do kill "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK" "$TMUXDIR"
}
trap cleanup EXIT
GOCACHE="$(go env GOCACHE)"; GOPATH="$(go env GOPATH)"
export GOCACHE GOPATH

# --- Isolation -------------------------------------------------------------
export HOME="$WORK/home"
export XDG_STATE_HOME="$HOME/.local/state"
mkdir -p "$HOME/.config/muxcode" "$WORK/lifecycle" "$WORK/config-dir"
: > "$WORK/empty-config"
export MUXCODE_CONFIG="$WORK/empty-config"
export MUXCODE_CONFIG_DIR="$WORK/config-dir"
export MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_BRANCH_TIME_FILE="$WORK/branch-time.json"
export MUXCODE_BRANCH_TIME_ACTIVITY_ROLES=build MUXCODE_BRANCH_TIME_IGNORE=main
export BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/global-memory"
export MUXCODE_DEDUP_WINDOW=0 MUXCODE_RELAY_SUPPRESS_THRESHOLD=0 MUXCODE_TMP_CLEANUP_THRESHOLD=0
export MUXCODE_FORCE_RESPOND_DISABLE=1 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_ORPHAN_REAP=0
export MUXCODE_CONTROL_PANE_DISABLE=1 MUXCODE_AGENTDEFS_WATCH_DISABLE=1 MUXCODE_STUCK_RELOAD_DISABLE=1
export MUXCODE_PROMPT_AGENT_DISABLE=1 MUXCODE_HEALTH_CHECK_DISABLE=1
unset MUXCODE_SEND_STRICT MUXCODE_BUS_BASE MUXCODE_BUS_DIR AGENT_ROLE BUS_ROLE BUS_SESSION MUXCODE_AGENT_CLI MUXCODE MUXCODE_SESSION_REPO_DIR

TRACKED=MUX-900-fixture
SHIP=MUX-901-ship-fixture
OTHER=MUX-902-other-fixture
DONE_SPEC=$'# Fixture\n\n## Requirements\n\n- [x] a done item\n\n## Status\n\nIn Progress\n'
OPEN_SPEC=$'# Fixture\n\n## Requirements\n\n- [ ] an open item\n\n## Status\n\nIn Progress\n'

# make_repo <dir> <branch> <spec-name>... — a committed repo on branch holding
# each named spec under drafts/.
make_repo() {
  local dir=$1 branch=$2 s; shift 2
  mkdir -p "$dir/docs/requirements/drafts"
  for s in "$@"; do printf '%s' "$DONE_SPEC" >"$dir/docs/requirements/drafts/$s.md"; done
  git -C "$dir" init -q -b "$branch" 2>/dev/null
  git -C "$dir" add -A 2>/dev/null
  git -C "$dir" -c user.email=t@t -c user.name=t -c commit.gpgsign=false -c core.hooksPath= commit -q -m base 2>/dev/null
}
REPO_T="$WORK/repo-tracked"; make_repo "$REPO_T" "$TRACKED" "$TRACKED"
REPO_M="$WORK/repo-main";    make_repo "$REPO_M" main "$SHIP" "$OTHER"
SPEC_T="docs/requirements/drafts/$TRACKED.md"
SPEC_S="docs/requirements/drafts/$SHIP.md"
SPEC_O="docs/requirements/drafts/$OTHER.md"

# --- Binaries --------------------------------------------------------------
echo "--- binaries"
if [ -n "${MUXCODE_GRAPH_OWNED_VERIFY_TIME_BIN:-}" ]; then
  MUX="$MUXCODE_GRAPH_OWNED_VERIFY_TIME_BIN"; ok "fixed binary from MUXCODE_GRAPH_OWNED_VERIFY_TIME_BIN: $MUX"
else
  MUX="$WORK/muxcode"
  (cd "$REPO_ROOT/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
    && ok "built muxcode from the tree" || { bad "go build failed: $(tail -3 "$WORK/build.log")"; exit 1; }
fi
CTL_TREE="$WORK/ctl-tree"
cp -R "$REPO_ROOT/tools/muxcode" "$CTL_TREE"
perl -pi -e 's/if verifier, ok := g\.VerifyNodeReachable\(node\); ok \{/if verifier, ok := g.VerifyNodeReachable(node); true || ok {/' "$CTL_TREE/daemon/daemon.go"
CTL="$WORK/muxcode-ctl"
if grep -q 'VerifyNodeReachable(node); true || ok {' "$CTL_TREE/daemon/daemon.go" \
  && (cd "$CTL_TREE" && go build -buildvcs=false -o "$CTL" .) >"$WORK/ctl-build.log" 2>&1; then
  ok "built the control: Phase 2's reachability test removed"
else
  bad "control build or patch failed: $(tail -3 "$WORK/ctl-build.log" 2>/dev/null)"
fi

cat >"$WORK/graph-30.json" <<'EOF'
{"name": "mux251-no-verify", "start": "review",
 "nodes": [{"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes"},
           {"id": "fix", "type": "send", "role": "edit", "action": "fix", "message": "Fix the review findings"}],
 "edges": [{"from": "review", "to": "fix", "outcome": "failure"}]}
EOF
cat >"$WORK/graph-50.json" <<'EOF'
{"name": "mux251-verifying", "start": "review",
 "nodes": [{"id": "review", "type": "send", "role": "review", "action": "review", "message": "Review the latest changes"},
           {"id": "update-spec", "type": "send", "role": "plan", "action": "verify-spec", "message": "Verify the active spec against the reviewed work"},
           {"id": "fix", "type": "send", "role": "edit", "action": "fix", "message": "Fix the review findings"}],
 "edges": [{"from": "review", "to": "update-spec"},
           {"from": "review", "to": "fix", "outcome": "failure"}]}
EOF
cat >"$WORK/graph-close.json" <<'EOF'
{"name": "mux251-close", "start": "close-spec",
 "nodes": [{"id": "close-spec", "type": "send", "role": "plan", "action": "close-spec", "message": "Close out the active spec"},
           {"id": "hold", "type": "wait_human", "message": "Hold here"}],
 "edges": [{"from": "close-spec", "to": "hold"}]}
EOF
LOOP_GRAPH='{"name": "%s", "start": "update-spec",
 "nodes": [{"id": "update-spec", "type": "send", "role": "plan", "action": "verify-spec", "message": "Verify the active spec"},
           {"id": "close-spec", "type": "send", "role": "plan", "action": "close-spec", "message": "Close out the active spec"},
           {"id": "hold", "type": "wait_human", "message": "Hold here"}],
 "edges": [{"from": "update-spec", "to": "close-spec"}, {"from": "close-spec", "to": "hold"}]}'
mkdir -p "$REPO_M/.muxcode/graphs"
# shellcheck disable=SC2059
printf "$LOOP_GRAPH" "55-defect-backlog-loop" >"$REPO_M/.muxcode/graphs/55-defect-backlog-loop.json"
# shellcheck disable=SC2059
printf "$LOOP_GRAPH" "mux251-other-loop" >"$WORK/graph-other-loop.json"

# --- Helpers ---------------------------------------------------------------
# start_session <bin> <name> <repo> [spec] — a fresh bus with spec active when
# given, its tmux session and a daemon on bin, run from the repo.
start_session() {
  MUX_NOW=$1 REPO=$3
  export BUS_SESSION="ovt-$2-$$" MUXCODE_SESSION_REPO_DIR="$3"
  BD="$("$1" bus-dir "$BUS_SESSION")" || exit 1
  LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/$BUS_SESSION.log"
  "$1" init >/dev/null 2>&1
  [ -n "${4:-}" ] && (cd "$REPO" && "$1" spec set "$4" >/dev/null 2>&1)
  tmux new-session -d -s "$BUS_SESSION" -n edit -c "$WORK" 2>/dev/null
  tmux has-session -t "=$BUS_SESSION" 2>/dev/null || bad "$2: tmux session $BUS_SESSION missing: $(tmux has-session -t "=$BUS_SESSION" 2>&1)"
  (cd "$WORK" && exec "$1" watch "$BUS_SESSION" --poll 1) >"$WORK/daemon-$2.log" 2>&1 &
  CUR_DPID=$!
  DPIDS="$DPIDS $CUR_DPID"
  sleep 1
}
start_run() { (cd "$REPO" && "$MUX_NOW" graph run "$@" 2>&1) | grep -o 'Started run [^ ]*' | awk '{print $3}'; }
dispatch()     { jq -r --arg r "$1" --arg a "$2" 'select(.type == "request" and .graph_run == $r and .action == $a) | .id' "$BD/log.jsonl" 2>/dev/null | head -1; }
payload_of()   { jq -r --arg i "$1" 'select(.id == $i) | .payload' "$BD/log.jsonl" 2>/dev/null | head -1; }
verify_specs() { jq -c 'select(.type == "request" and .to == "plan" and .action == "verify-spec")' "$BD/log.jsonl" 2>/dev/null | grep -c . || true; }
daemon_specs() { jq -c 'select(.type == "request" and .to == "plan" and .action == "verify-spec" and ((.graph_run // "") == ""))' "$BD/log.jsonl" 2>/dev/null | grep -c . || true; }
daemon_spec_payload() { jq -r 'select(.type == "request" and .to == "plan" and .action == "verify-spec" and ((.graph_run // "") == "")) | .payload' "$BD/log.jsonl" 2>/dev/null | head -1; }
rows()         { jq -r --arg e "$1" 'select(.event == $e) | .detail' "$LIFELOG" 2>/dev/null; }
run_state()    { jq -r '.state // ""' "$BD/graphs/$1/run.json" 2>/dev/null; }
wait_until() {
  local n=$(($1 * 4)) i; shift
  for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done
  return 1
}
has_dispatch()  { [ -n "$(dispatch "$1" "$2")" ]; }
has_rows()      { [ -n "$(rows "$1")" ]; }
has_daemon_spec() { [ "$(daemon_specs)" -ge 1 ]; }
answer() { AGENT_ROLE="$1" "$MUX_NOW" send edit "$2" "$3" --type response --reply-to "$4" >/dev/null 2>&1; }
hand_review() {
  AGENT_ROLE=edit "$MUX_NOW" send review review "Review the latest changes" --no-notify >/dev/null 2>&1
  HAND=$(jq -r 'select(.type == "request" and .to == "review" and .from == "edit") | .id' "$BD/log.jsonl" 2>/dev/null | tail -1)
  answer review review "$1" "$HAND"
}
CLEAN=$'0 must-fix, 0 should-fix, 0 nits\nReviewed. EXIT=0'
FAILING=$'1 must-fix, 0 should-fix, 0 nits\nOne must-fix. EXIT=1'

ledger() { (cd "$REPO" && "$MUX_NOW" branch-time show --branch "$1" --json 2>/dev/null) | jq -r ".$2"; }
named_branch() { grep -o 'record active time for branch [^ ]*' <<<"$1" | awk '{print $NF}'; }
spec_row() { grep "^| $2 |" "$REPO/$1" | awk -F'|' '{gsub(/^ +| +$/, "", $3); print $3}'; }
has_section() { grep -q '^## Time Tracking' "$REPO/$1"; }

# plan_record <spec> <branch> — agents/planner.md's recording procedure:
# upsert one row from the ledger's formatted total, then mark it recorded.
plan_record() {
  local f="$REPO/$1" js secs fmt
  js=$(cd "$REPO" && "$MUX_NOW" branch-time show --branch "$2" --json 2>/dev/null)
  secs=$(jq -r .seconds <<<"$js"); fmt=$(jq -r .formatted <<<"$js")
  awk '/^## Time Tracking/{skip=1; next} skip && /^## /{skip=0} !skip' "$f" >"$f.tmp" && mv "$f.tmp" "$f"
  printf '\n## Time Tracking\n\n| Branch | Active time | Last updated |\n|--------|-------------|--------------|\n| %s | %s | %s |\n' \
    "$2" "$fmt" "$(date '+%Y-%m-%d %H:%M')" >>"$f"
  (cd "$REPO" && "$MUX_NOW" branch-time record --secs "$secs" --branch "$2" >/dev/null 2>&1)
}
# plan_closeout <spec> [branch] — "Close-out records time": refuse on an open
# item; with no branch named follow accruesTo, else a tracked branch, else skip.
plan_closeout() {
  local b=${2:-} js
  if grep -q '^- \[ \]' "$REPO/$1"; then echo REFUSED; return; fi
  if [ -z "$b" ]; then
    js=$(cd "$REPO" && "$MUX_NOW" branch-time show --json 2>/dev/null)
    b=$(jq -r '.accruesTo // ""' <<<"$js")
    [ -z "$b" ] && [ "$(jq -r .ignored <<<"$js")" = false ] && b=$(jq -r .branch <<<"$js")
  fi
  if [ -z "$b" ]; then echo SKIPPED; return; fi
  plan_record "$1" "$b"
  echo "RECORDED $b"
}
reset_spec() { printf '%s' "$2" >"$REPO/$1"; }

# work_for <label> <secs> — the build agent shows a working line for secs, then
# its window goes, the session idles and the daemon flushes pending time. One
# check: the window and pane were created, the pane showed the working line,
# and the session's daemon was alive throughout — so an unchanged ledger in a
# negative control cannot come from a fixture that never ran.
work_for() {
  local why=""
  tmux new-window -d -t "$BUS_SESSION" -n build -c "$WORK" 2>"$WORK/tmux-err" || why="new-window: $(cat "$WORK/tmux-err")"
  [ -z "$why" ] && { tmux split-window -d -t "$BUS_SESSION:build" -c "$WORK" \
    "printf '✶ Compiling… (4s · esc to interrupt)\n'; exec sleep 600" 2>"$WORK/tmux-err" || why="split-window: $(cat "$WORK/tmux-err")"; }
  sleep 2
  if [ -z "$why" ] && ! tmux capture-pane -p -t "$BUS_SESSION:build.1" -S -12 >"$WORK/capture-$BUS_SESSION.txt" 2>&1; then
    why="capture: $(cat "$WORK/capture-$BUS_SESSION.txt")"
  fi
  [ -z "$why" ] && ! grep -q 'esc to interrupt' "$WORK/capture-$BUS_SESSION.txt" && why="no working line in the build pane"
  kill -0 "$CUR_DPID" 2>/dev/null || why="${why:+$why; }daemon $CUR_DPID dead at start"
  sleep "$(($2 - 2))"
  kill -0 "$CUR_DPID" 2>/dev/null || why="${why:+$why; }daemon $CUR_DPID dead at end"
  tmux kill-window -t "$BUS_SESSION:build" 2>/dev/null
  sleep 3
  [ -z "$why" ] && ok "$1: the work fixture ran — working pane shown, daemon alive" || bad "$1: work fixture failed — $why"
}

# --- A. A run with no verify node, answered clean ---------------------------
echo "--- A. a 30-shaped run's clean review gets the daemon verify-spec, naming the branch"
start_session "$MUX" a "$REPO_T" "$SPEC_T"
(cd "$REPO" && "$MUX_NOW" branch-time seed --secs 4321 --branch "$TRACKED" >/dev/null 2>&1)
RID=$(start_run --file "$WORK/graph-30.json")
wait_until 20 has_dispatch "$RID" review
REQ=$(dispatch "$RID" review)
[ -n "$REQ" ] && ok "A: the run dispatched its review" || bad "A: no review dispatch for run '$RID' ($(tail -2 "$WORK/daemon-a.log"))"
answer review review "$CLEAN" "$REQ"
wait_until 20 has_daemon_spec; sleep 2
[ "$(daemon_specs)" = 1 ] && [ "$(verify_specs)" = 1 ] && ok "A: plan received exactly one verify-spec, the daemon's" \
  || bad "A: verify-specs $(verify_specs), daemon $(daemon_specs)"
MSG=$(daemon_spec_payload)
[ "$(named_branch "$MSG")" = "$TRACKED" ] && ok "A: it names branch $TRACKED" || bad "A: branch named '$(named_branch "$MSG")'"
[ -z "$(rows plan-verify-graph-owned)" ] && ok "A: no plan-verify-graph-owned row" || bad "A: owned row: $(rows plan-verify-graph-owned)"
r=$(rows plan-verify-graph-unowned)
[ "$(grep -c . <<<"$r")" = 1 ] && grep -qF "$RID" <<<"$r" && grep -qF "no verify-spec node" <<<"$r" \
  && ok "A: one plan-verify-graph-unowned row names the run and why" || bad "A: unowned rows: $r"
plan_record "$SPEC_T" "$(named_branch "$MSG")"
[ "$(spec_row "$SPEC_T" "$TRACKED")" = "$(ledger "$TRACKED" formatted)" ] \
  && ok "A: the spec row equals the ledger total ($(ledger "$TRACKED" formatted))" || bad "A: row '$(spec_row "$SPEC_T" "$TRACKED")' vs ledger '$(ledger "$TRACKED" formatted)'"
[ "$(ledger "$TRACKED" unrecordedSeconds)" = 0 ] && ok "A: unrecordedSeconds reads 0" || bad "A: unrecorded $(ledger "$TRACKED" unrecordedSeconds)"

# --- B. Negative control: the same run answered failing ---------------------
echo "--- B. control — a failing review in a run with no verify node"
start_session "$MUX" b "$REPO_T" "$SPEC_T"
RID=$(start_run --file "$WORK/graph-30.json")
wait_until 20 has_dispatch "$RID" review
answer review review "$FAILING" "$(dispatch "$RID" review)"
wait_until 20 has_rows plan-verify-withheld && ok "B: plan-verify-withheld written" || bad "B: no plan-verify-withheld row"
sleep 2
[ "$(verify_specs)" = 0 ] && ok "B: plan received nothing" || bad "B: $(verify_specs) verify-spec(s)"

# --- C. A run that verifies its own review ----------------------------------
echo "--- C. a run review → update-spec: one verify-spec, the run's, naming the branch"
start_session "$MUX" c "$REPO_T" "$SPEC_T"
RID=$(start_run --file "$WORK/graph-50.json")
wait_until 20 has_dispatch "$RID" review
answer review review "$CLEAN" "$(dispatch "$RID" review)"
wait_until 20 has_dispatch "$RID" verify-spec && ok "C: the run's update-spec sent plan its verify-spec" || bad "C: no update-spec dispatch"
wait_until 20 has_rows plan-verify-graph-owned; sleep 2
[ "$(verify_specs)" = 1 ] && [ "$(daemon_specs)" = 0 ] && ok "C: exactly one verify-spec, none from the daemon" \
  || bad "C: verify-specs $(verify_specs), daemon $(daemon_specs)"
[ "$(named_branch "$(payload_of "$(dispatch "$RID" verify-spec)")")" = "$TRACKED" ] \
  && ok "C: the run's verify-spec names branch $TRACKED" || bad "C: payload: $(payload_of "$(dispatch "$RID" verify-spec)")"
grep -qF "update-spec node verifies it" <<<"$(rows plan-verify-graph-owned)" \
  && ok "C: the owned row names update-spec" || bad "C: owned rows: $(rows plan-verify-graph-owned)"

# --- D. A graph close-spec with no verify-spec answered ----------------------
echo "--- D. a graph close-spec records the ledger total"
start_session "$MUX" d "$REPO_T" "$SPEC_T"
reset_spec "$SPEC_T" "$DONE_SPEC"
(cd "$REPO" && "$MUX_NOW" branch-time seed --secs 5400 --branch "$TRACKED" >/dev/null 2>&1)
RID=$(start_run --file "$WORK/graph-close.json")
wait_until 20 has_dispatch "$RID" close-spec
MSG=$(payload_of "$(dispatch "$RID" close-spec)")
[ "$(named_branch "$MSG")" = "$TRACKED" ] && ok "D: the close-spec dispatch names branch $TRACKED" || bad "D: payload: $MSG"
[ "$(ledger "$TRACKED" unrecordedSeconds)" -gt 0 ] && ok "D: precondition — time is unrecorded before the close-out" \
  || bad "D: nothing unrecorded before the close-out"
plan_closeout "$SPEC_T" "$(named_branch "$MSG")" >/dev/null
[ "$(spec_row "$SPEC_T" "$TRACKED")" = "$(ledger "$TRACKED" formatted)" ] \
  && ok "D: the closed spec's row equals the ledger total" || bad "D: row '$(spec_row "$SPEC_T" "$TRACKED")'"
[ "$(ledger "$TRACKED" unrecordedSeconds)" = 0 ] && ok "D: unrecordedSeconds reads 0" || bad "D: unrecorded $(ledger "$TRACKED" unrecordedSeconds)"

# --- E. A passing review with no active spec ---------------------------------
echo "--- E. a passing review with no active spec"
start_session "$MUX" e "$REPO_T"
hand_review "$CLEAN"
wait_until 20 has_rows plan-verify-skipped
r=$(rows plan-verify-skipped)
grep -qF "no active spec" <<<"$r" && grep -qF "$(jq -r 'select(.from == "review") | .id' "$BD/log.jsonl" | tail -1)" <<<"$r" \
  && ok "E: plan-verify-skipped names the review and 'no active spec'" || bad "E: rows: $r"
sleep 2
[ "$(verify_specs)" = 0 ] && ok "E: plan received nothing" || bad "E: $(verify_specs) verify-spec(s)"

# --- F. A hand close-out sent as update-docs ---------------------------------
echo "--- F. an update-docs close-out naming no branch records the branch's time"
start_session "$MUX" f "$REPO_T" "$SPEC_T"
reset_spec "$SPEC_T" "$DONE_SPEC"
(cd "$REPO" && "$MUX_NOW" branch-time seed --secs 6000 --branch "$TRACKED" >/dev/null 2>&1)
AGENT_ROLE=edit "$MUX_NOW" send plan update-docs "Close out $SPEC_T: mark it complete, ready to move to completed/" --no-notify >/dev/null 2>&1
MSG=$(jq -r 'select(.to == "plan" and .action == "update-docs") | .payload' "$BD/log.jsonl" | tail -1)
[ -n "$MSG" ] && [ -z "$(named_branch "$MSG")" ] && ok "F: the close-out request names no branch" || bad "F: message '$MSG'"
plan_closeout "$SPEC_T" >/dev/null
[ "$(spec_row "$SPEC_T" "$TRACKED")" = "$(ledger "$TRACKED" formatted)" ] \
  && ok "F: the spec row equals the ledger total ($(ledger "$TRACKED" formatted))" || bad "F: row '$(spec_row "$SPEC_T" "$TRACKED")'"
[ "$(ledger "$TRACKED" unrecordedSeconds)" = 0 ] && ok "F: unrecordedSeconds reads 0" || bad "F: unrecorded $(ledger "$TRACKED" unrecordedSeconds)"

# --- G. Negative control: a refused close-out --------------------------------
echo "--- G. control — a close-out refused for an open item"
reset_spec "$SPEC_T" "$OPEN_SPEC"
(cd "$REPO" && "$MUX_NOW" branch-time seed --secs 7000 --branch "$TRACKED" >/dev/null 2>&1)
before_sum=$(cksum <"$REPO/$SPEC_T"); before_rec=$(ledger "$TRACKED" lastRecordedSeconds)
[ "$(plan_closeout "$SPEC_T" "$TRACKED")" = REFUSED ] && ok "G: the close-out is refused" || bad "G: not refused"
[ "$(cksum <"$REPO/$SPEC_T")" = "$before_sum" ] && ok "G: the spec is byte-identical" || bad "G: the spec changed"
[ "$(ledger "$TRACKED" lastRecordedSeconds)" = "$before_rec" ] && ok "G: lastRecordedSeconds unchanged ($before_rec)" \
  || bad "G: lastRecordedSeconds $before_rec -> $(ledger "$TRACKED" lastRecordedSeconds)"

# --- H. A 55 run on main ------------------------------------------------------
echo "--- H. a 55-defect-backlog-loop run on main measures main to the ship branch"
start_session "$MUX" h "$REPO_M" "$SPEC_S"
RID=$(start_run 55-defect-backlog-loop)
[ -n "$RID" ] && ok "H: a 55-defect-backlog-loop run started on main ($RID)" || bad "H: no run started"
wait_until 20 has_dispatch "$RID" verify-spec
[ "$(named_branch "$(payload_of "$(dispatch "$RID" verify-spec)")")" = "$SHIP" ] \
  && ok "H: its verify-spec names the ship branch $SHIP" || bad "H: verify-spec payload: $(payload_of "$(dispatch "$RID" verify-spec)")"
answer plan verify-spec "Verified. EXIT=0" "$(dispatch "$RID" verify-spec)"
wait_until 20 has_dispatch "$RID" close-spec
[ "$(named_branch "$(payload_of "$(dispatch "$RID" close-spec)")")" = "$SHIP" ] \
  && ok "H: its close-spec names the ship branch $SHIP" || bad "H: close-spec payload: $(payload_of "$(dispatch "$RID" close-spec)")"
work_for H 8
ship_accrued() { [ "$(ledger "$SHIP" seconds)" -gt 0 ] 2>/dev/null; }
wait_until 30 ship_accrued
SHIP_SECS=$(ledger "$SHIP" seconds)
[ "${SHIP_SECS:-0}" -gt 0 ] && ok "H: work on main accrued to $SHIP (${SHIP_SECS}s)" || { bad "H: $SHIP accrued '${SHIP_SECS}' — ledger: $(jq -c . "$MUXCODE_BRANCH_TIME_FILE" 2>/dev/null)"
       echo "    daemon pids alive: $(for p in $DPIDS; do kill -0 "$p" 2>/dev/null && printf '%s ' "$p"; done)"
       echo "    build capture: $(grep -v '^$' "$WORK/capture-$BUS_SESSION.txt" | head -3)"
       echo "    daemon-h.log tail:"; tail -8 "$WORK/daemon-h.log" | sed 's/^/      /'
       echo "    lifecycle tail:"; jq -r '"\(.event) \(.detail)"' "$LIFELOG" 2>/dev/null | tail -10 | sed 's/^/      /'; }
[ "$(ledger main seconds)" = 0 ] && ok "H: main itself accrued nothing" || bad "H: main $(ledger main seconds)s"
(cd "$REPO" && "$MUX_NOW" branch-time show 2>/dev/null) | grep -qF "accruing to $SHIP" \
  && ok "H: branch-time show on main names the row time accrues to" || bad "H: show: $(cd "$REPO" && "$MUX_NOW" branch-time show 2>&1)"
[ "$(cd "$REPO" && "$MUX_NOW" branch-time show --json 2>/dev/null | jq -r '.accruesTo // ""')" = "$SHIP" ] \
  && ok "H: show --json carries accruesTo $SHIP" || bad "H: accruesTo missing"
# A few accrued seconds and main's zero both format 0m, so a close-out writing
# main's total would pass; raise the ship row to a distinct total first.
(cd "$REPO" && "$MUX_NOW" branch-time seed --secs 3720 --branch "$SHIP" >/dev/null 2>&1)
[ "$(ledger "$SHIP" formatted)" != "$(ledger main formatted)" ] \
  && ok "H: precondition — $SHIP ($(ledger "$SHIP" formatted)) and main ($(ledger main formatted)) format apart" \
  || bad "H: $SHIP and main both format '$(ledger main formatted)'"
[ "$(plan_closeout "$SPEC_S")" = "RECORDED $SHIP" ] && [ "$(spec_row "$SPEC_S" "$SHIP")" = "$(ledger "$SHIP" formatted)" ] \
  && ok "H: a hand close-out naming no branch records $SHIP's own total" || bad "H: row '$(spec_row "$SPEC_S" "$SHIP")' vs '$(ledger "$SHIP" formatted)'"
[ "$(ledger "$SHIP" unrecordedSeconds)" = 0 ] && ok "H: $SHIP unrecordedSeconds reads 0" || bad "H: unrecorded $(ledger "$SHIP" unrecordedSeconds)"
SHIP_SECS=$(ledger "$SHIP" seconds)
(cd "$REPO" && "$MUX_NOW" graph cancel "$RID" >/dev/null 2>&1)
canceled() { [ "$(run_state "$RID")" = canceled ]; }
wait_until 20 canceled && ok "H: the run is cancelled" || bad "H: run state '$(run_state "$RID")'"
work_for "H (cancelled)" 8
sleep 10
[ "${SHIP_SECS:-0}" -gt 0 ] && [ "$(ledger "$SHIP" seconds)" = "$SHIP_SECS" ] && ok "H: the cancelled run accrues nothing further" \
  || bad "H: $SHIP moved ${SHIP_SECS}s -> $(ledger "$SHIP" seconds)s (it must have accrued before the cancel)"
[ -z "$(cd "$REPO" && "$MUX_NOW" branch-time show --json 2>/dev/null | jq -r '.accruesTo // ""')" ] \
  && ok "H: show --json carries no accruesTo once the run is over" || bad "H: accruesTo still set"
reset_spec "$SPEC_S" "$DONE_SPEC"
[ "$(plan_closeout "$SPEC_S")" = SKIPPED ] && ! has_section "$SPEC_S" \
  && ok "H: the same close-out with no live run records nothing and creates no section" || bad "H: $(cat "$REPO/$SPEC_S")"

# --- I. Negative control: main with another template's run -------------------
echo "--- I. control — main with no 55 run"
start_session "$MUX" i "$REPO_M" "$SPEC_O"
RID=$(start_run --file "$WORK/graph-other-loop.json")
wait_until 20 has_dispatch "$RID" verify-spec
P=$(payload_of "$(dispatch "$RID" verify-spec)")
[ -n "$P" ] && ! grep -q 'record active time' <<<"$P" && ok "I: the run's verify-spec names no branch" || bad "I: payload '$P'"
answer plan verify-spec "Verified. EXIT=0" "$(dispatch "$RID" verify-spec)"
wait_until 20 has_dispatch "$RID" close-spec
P=$(payload_of "$(dispatch "$RID" close-spec)")
[ -n "$P" ] && ! grep -q 'record active time' <<<"$P" && ok "I: its close-spec names no branch" || bad "I: payload '$P'"
hand_review "$CLEAN"
wait_until 20 has_daemon_spec
P=$(daemon_spec_payload)
[ -n "$P" ] && ! grep -q 'record active time' <<<"$P" && ok "I: a hand review's daemon verify-spec names no branch" || bad "I: payload '$P'"
work_for I 8
sleep 10
[ "$(ledger "$OTHER" seconds)" = 0 ] && [ "$(ledger main seconds)" = 0 ] \
  && ok "I: nothing accrued — $OTHER and main both 0" || bad "I: $OTHER $(ledger "$OTHER" seconds)s, main $(ledger main seconds)s"

# --- J. Control: the reachability test removed -------------------------------
echo "--- J. control — Phase 2's reachability test removed"
start_session "$CTL" j "$REPO_T" "$SPEC_T"
RID=$(start_run --file "$WORK/graph-30.json")
wait_until 20 has_dispatch "$RID" review
answer review review "$CLEAN" "$(dispatch "$RID" review)"
wait_until 20 has_rows plan-verify-graph-owned && grep -qF "$RID" <<<"$(rows plan-verify-graph-owned)" \
  && ok "J: plan-verify-graph-owned written for the 30-shaped run — the 2026-11-20 row" || bad "J: no owned row"
sleep 2
[ "$(verify_specs)" = 0 ] && ok "J: plan received nothing" || bad "J: $(verify_specs) verify-spec(s)"

# --- Coverage floor ---------------------------------------------------------
echo
echo "=== Summary: $pass passed, $fail failed (floor $FLOOR) ==="
if [ "$pass" -lt "$FLOOR" ]; then
  echo "  ${RED}FAIL${NC}  coverage floor: $pass passes is below $FLOOR — a section was skipped"
  exit 1
fi
[ "$fail" -eq 0 ] || exit 1
exit 0
