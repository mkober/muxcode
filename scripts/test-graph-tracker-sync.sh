#!/usr/bin/env bash
# Integration test for MUX-256: a graph keeps the tracker in step under one
# tracker consent per run. The consent's approval records an audited grant
# naming the run's tracker items; every later tracker write of the run is
# judged at the send against that grant, the run's failure notice is sent
# under it, and a run with nothing to track passes its consent unasked.
#
# Hermetic: muxcode built from the tree (MUXCODE_GRAPH_TRACKER_SYNC_BIN
# overrides the binary under test), scratch HOME, state, lifecycle log and bus,
# a scratch daemon on a private tmux server. `muxcode atlassian` and `gh` are
# shimmed on PATH and only record their calls — no network. plan is played by
# the script: it answers the resolve step with the items the case needs and
# executes each daemon dispatch whose Origin line names a graph run and node.
# Gate approvals are made as the user through `tmux run-shell`, whose ancestry
# holds no agent runtime (see test-graph-gated-jira-write).
#
#   0  every builtin template that keeps a tracker in step validates
#   1  a commit behind only a tracker consent is refused at validation — a
#      tracker consent never releases a commit
#   2  tracked: the consent waits for a person; its approval writes an audited
#      grant naming story and issue; a write naming the story reaches plan and
#      is executed; a write naming another key of the story's project is
#      refused at the send; the run fails and plan gets one failure notice
#   3  control — untracked: the consent passes without a person, the writes
#      finish untracked without reaching plan, the run completes, nothing is
#      written
#   4  consent never approved: nothing reaches plan, no grant, no stub call
#   5  --auto-approve launch as the user: the daemon's approval records a grant
#      attributed auto-approve and audited; the stage's write is executed
#   6  the stub fails a write: the advisory stage fails with the error in its
#      output, and the run goes on and completes
#   7  control — a failed untracked run sends no notice and calls no stub
#
# Plan-judgment cases (workflow fallback comment, no duplicate subtask, epic
# never closed) are pinned on the stage text by
# TestBuiltinStoryTemplatesKeepTrackerInStep: a stand-in plan would only
# assert its own script.
#
# Usage: bash scripts/test-graph-tracker-sync.sh
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # plan is played by reading its inbox, which no window or listener shows (MUX-145)

PASS=0
FAIL=0
EXPECTED_PASS=45

command -v jq >/dev/null 2>&1 || { echo "SKIP: jq is required"; exit 2; }
command -v go >/dev/null 2>&1 || { echo "SKIP: go is required"; exit 2; }
command -v tmux >/dev/null 2>&1 || { echo "SKIP: tmux is required"; exit 2; }

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/graph-tracker-sync-XXXXXX)
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
DPIDS=""
cleanup() {
  local p
  for p in $DPIDS; do kill "$p" 2>/dev/null; done
  private_tmux_kill
  cd / 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

# --- Build -----------------------------------------------------------------
mkdir -p "$WORK/bin" "$WORK/shim"
if [ -n "${MUXCODE_GRAPH_TRACKER_SYNC_BIN:-}" ]; then
  MUX="$(cd "$(dirname "$MUXCODE_GRAPH_TRACKER_SYNC_BIN")" && pwd)/$(basename "$MUXCODE_GRAPH_TRACKER_SYNC_BIN")"
else
  (cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode" .) \
    || { echo "SKIP: go build muxcode failed"; exit 2; }
  MUX="$WORK/bin/muxcode"
fi

CALLS="$WORK/tracker.calls"
: >"$CALLS"
cat >"$WORK/shim/muxcode" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = atlassian ]; then
  echo "atlassian \$*" >>"$CALLS"
  if [ -f "$WORK/stub-fail" ]; then echo "HTTP 500: stub failure"; exit 1; fi
  exit 0
fi
exec "$MUX" "\$@"
EOF
cat >"$WORK/shim/gh" <<EOF
#!/usr/bin/env bash
echo "gh \$*" >>"$CALLS"
EOF
chmod +x "$WORK/shim/muxcode" "$WORK/shim/gh"
writes() { grep -c . "$CALLS" 2>/dev/null || true; }

# --- Isolation -------------------------------------------------------------
OUTER_BUS_BASE="$(env -u MUXCODE_BUS_DIR "$MUX" bus-dir probe-$$ 2>/dev/null | xargs dirname 2>/dev/null)"
cd "$WORK" || exit 1
export HOME="$WORK/home"
mkdir -p "$HOME/.config/muxcode"
export XDG_STATE_HOME="$HOME/.local/state"
export MUXCODE_BUS_BASE="$WORK/bus"
unset MUXCODE_BUS_DIR
export MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
: >"$WORK/empty-config"
export MUXCODE_CONFIG="$WORK/empty-config"
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_DEDUP_WINDOW=0
export MUXCODE_SESSION_REPO_DIR="$WORK"
unset MUXCODE_ATLASSIAN_AUTHORITY_ROLES MUXCODE_COMMIT_AUTHORITY_ROLES MUXCODE_GATE_AUTHORITY_ROLES 2>/dev/null || true

# resolve → consent → j (names the granted story and issue) → k (names a key of
# the story's project the grant does not cover).
cat >"$WORK/sync.json" <<'EOF'
{"name": "tracker-sync", "start": "resolve",
 "tracker_notice": "Comment on story=PBP1-5369 that this run stopped and needs a person.",
 "nodes": [
   {"id": "resolve", "type": "send", "role": "plan", "action": "story-read", "message": "Report the run's tracker items"},
   {"id": "consent", "type": "wait_human", "tracker_consent": true, "message": "Approve keeping the tracker in step — story status and comments. Items: ${output:resolve}"},
   {"id": "j", "type": "send", "role": "plan", "action": "jira-write", "message": "Comment started on story=PBP1-5369 and issue=#42"},
   {"id": "k", "type": "send", "role": "plan", "action": "jira-write", "message": "Transition PBP1-9999 to Done"}],
 "edges": [{"from": "resolve", "to": "consent"}, {"from": "consent", "to": "j"}, {"from": "j", "to": "k"}]}
EOF
cat >"$WORK/commit.json" <<'EOF'
{"name": "consent-commit", "start": "consent",
 "nodes": [
   {"id": "consent", "type": "wait_human", "tracker_consent": true, "message": "Approve keeping the tracker in step"},
   {"id": "c", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the change"}],
 "edges": [{"from": "consent", "to": "c"}]}
EOF
# resolve → consent → advisory write j → next: the shape of a template's
# tracker stage; auto_approvable so section 5 can launch it --auto-approve.
cat >"$WORK/stage.json" <<'EOF'
{"name": "tracker-stage", "start": "resolve", "auto_approvable": true,
 "nodes": [
   {"id": "resolve", "type": "send", "role": "plan", "action": "story-read", "message": "Report the run's tracker items"},
   {"id": "consent", "type": "wait_human", "tracker_consent": true, "message": "Approve keeping the tracker in step. Items: ${output:resolve}"},
   {"id": "j", "type": "send", "role": "plan", "action": "jira-write", "advisory": true, "message": "Comment started on story=PBP1-5369"},
   {"id": "next", "type": "send", "role": "plan", "action": "update-docs", "message": "Carry on with the run"}],
 "edges": [{"from": "resolve", "to": "consent"}, {"from": "consent", "to": "j"},
           {"from": "j", "to": "next"}, {"from": "j", "to": "next", "outcome": "failure"}]}
EOF
# resolve → consent → a step that fails, under a tracker_notice.
cat >"$WORK/fail.json" <<'EOF'
{"name": "tracker-fail", "start": "resolve",
 "tracker_notice": "Comment on story=PBP1-5369 that this run stopped and needs a person.",
 "nodes": [
   {"id": "resolve", "type": "send", "role": "plan", "action": "story-read", "message": "Report the run's tracker items"},
   {"id": "consent", "type": "wait_human", "tracker_consent": true, "message": "Approve keeping the tracker in step. Items: ${output:resolve}"},
   {"id": "x", "type": "send", "role": "plan", "action": "fail-step", "message": "Do the step that fails"}],
 "edges": [{"from": "resolve", "to": "consent"}, {"from": "consent", "to": "x"}]}
EOF

use_bus() {
  BIN="$MUX"
  export BUS_SESSION="tracker-sync-$1-$$"
  LOG="$MUXCODE_LIFECYCLE_LOG_DIR/$BUS_SESSION.log"
  tmux new-session -d -s "$BUS_SESSION" -n edit -x 120 -y 30 -c "$WORK" 2>/dev/null
  "$BIN" init >/dev/null 2>&1
  "$BIN" watch "$BUS_SESSION" --poll 1 >"$WORK/daemon-$1.log" 2>&1 &
  DPIDS="$DPIDS $!"
  BD="$("$BIN" bus-dir "$BUS_SESSION")"
}

as_user() {
  local out="$WORK/as-user.out"
  rm -f "$out" "$out.rc"
  tmux run-shell -t "$BUS_SESSION" "cd '$WORK' && env -u AGENT_ROLE -u BUS_ROLE HOME='$HOME' \
XDG_STATE_HOME='$XDG_STATE_HOME' MUXCODE_BUS_BASE='$MUXCODE_BUS_BASE' MUXCODE_CONFIG='$MUXCODE_CONFIG' \
MUXCODE_LIFECYCLE_LOG_DIR='$MUXCODE_LIFECYCLE_LOG_DIR' BUS_SESSION='$BUS_SESSION' \
MUXCODE_SESSION_REPO_DIR='$WORK' MUXCODE_DEDUP_WINDOW=0 MUXCODE_CONSUMER_GUARD=0 \
MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_TMP_CLEANUP_THRESHOLD=0 '$BIN' $* >'$out' 2>&1; echo \$? >'$out.rc'"
  return "$(cat "$out.rc" 2>/dev/null || echo 99)"
}

node_field() { jq -r ".$3 // \"\"" "$BD/graphs/$1/nodes/$2.json" 2>/dev/null; }
run_state()  { jq -r '.state // ""' "$BD/graphs/$1/run.json" 2>/dev/null; }
wait_until() {
  local n=$(($1 * 4)) i; shift
  for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done
  return 1
}
node_is() { [ "$(node_field "$1" "$2" state)" = "$3" ]; }
run_is()  { [ "$(run_state "$1")" = "$2" ]; }
plan_requests() { AGENT_ROLE=plan "$BIN" inbox --peek 2>/dev/null | grep -c '^Type: request' || true; }
plan_has() { [ "$(plan_requests)" -ge "$1" ]; }
logged() { grep "\"event\":\"$1\"" "$LOG" 2>/dev/null | grep -q -- "$2"; }
start_run() { AGENT_ROLE=auto "$BIN" graph run "$@" 2>&1 | grep -o 'Started run [^ ]*' | awk '{print $3}'; }

# plan_act BLOCK — plan's handling of one inbox message: the resolve step is
# answered with $RESOLVE_REPLY; a tracker write is executed when its Origin
# line names a graph run and node (consent path 3 of agents/planner.md).
plan_act() {
  local from type action origin target id reply
  from=$(sed -n 's/^--- Message from \([^ ]*\) at .*/\1/p' "$1" | head -1)
  type=$(sed -n 's/^Type: \([a-z-]*\) .*/\1/p' "$1" | head -1)
  action=$(sed -n 's/.*Action: \([^ ]*\).*/\1/p' "$1" | head -1)
  origin=$(grep -m1 '^Origin: ' "$1")
  target=$(sed -n 's/^To reply: muxcode send \([^ ]*\) .*/\1/p' "$1" | head -1)
  id=$(sed -n 's/^To reply: .*--reply-to \([^ ]*\).*/\1/p' "$1" | head -1)
  [ "$type" = request ] && [ -n "$id" ] || return 0
  case "$action" in
    story-read) reply="$RESOLVE_REPLY EXIT=0" ;;
    jira-write|issue-write)
      if [ "$from" = daemon ] && printf '%s' "$origin" | grep -q '^Origin: graph run [^ ]* · node [^ ]*'; then
        if out=$(PATH="$WORK/shim:$PATH" muxcode atlassian jira comment PBP1-5369 "in step" 2>&1); then
          reply="plan: $action executed. EXIT=0"
        else
          reply="plan: $action failed: $out EXIT=1"
        fi
      else
        reply="DECLINED - no consent path covers $from. EXIT=1"
      fi ;;
    fail-step) reply="plan: $action failed. EXIT=1" ;;
    *) reply="plan: $action done. EXIT=0" ;;
  esac
  AGENT_ROLE=plan "$BIN" send "$target" "$action" "$reply" --type response --reply-to "$id" >>"$WORK/plan-replies.log" 2>&1
}

play_plan() {
  local out f
  out=$(AGENT_ROLE=plan "$BIN" inbox 2>/dev/null)
  printf '%s\n' "$out" >>"$WORK/plan-read.txt"
  rm -f "$WORK"/blk.*
  printf '%s\n' "$out" | awk -v d="$WORK" '/^--- Message from /{n++} n{print > (d "/blk." n)}'
  for f in "$WORK"/blk.*; do [ -f "$f" ] && plan_act "$f"; done
}

# --- 0. Builtins validate ----------------------------------------------------
echo "-- 0: every tracker-keeping builtin validates"
for t in 10-story-to-spec 15-story-to-pr 50-spec-to-pr 55-defect-backlog-loop 80-pr-review-fix 90-ci-fix 110-pr-merge; do
  "$MUX" graph validate "$t" >"$WORK/validate.out" 2>&1 && ok "0: $t validates" \
    || fail "0: $t: $(head -3 "$WORK/validate.out")"
done

# --- 1. A tracker consent never releases a commit -----------------------------
echo "-- 1: a commit behind only a tracker consent"
if "$MUX" graph validate "$WORK/commit.json" >"$WORK/validate.out" 2>&1; then
  fail "1: a commit behind only a tracker consent validated"
else
  grep -q "tracker consent never releases a commit" "$WORK/validate.out" \
    && ok "1: refused — a tracker consent never releases a commit" || fail "1: refused for another reason: $(head -3 "$WORK/validate.out")"
fi

# --- 2. Tracked run ----------------------------------------------------------
echo "-- 2: tracked — one consent, an audited grant, writes judged at the send"
use_bus main
RESOLVE_REPLY="TRACKED story=PBP1-5369 issue=#42"
before=$(writes)
RID="$(start_run --file "$WORK/sync.json")"
if [ -n "$RID" ] && wait_until 20 plan_has 1; then
  play_plan
  ok "2: the resolve step reached plan and was answered TRACKED"
  wait_until 20 node_is "$RID" consent waiting && ok "2: the consent waits for a person" \
    || fail "2: consent is $(node_field "$RID" consent state), want waiting"
  as_user graph approve "$RID" consent && ok "2: the user's approval is accepted" \
    || fail "2: the approval was refused: $(cat "$WORK/as-user.out" 2>/dev/null)"
  GRANT="$BD/graphs/$RID/tracker-grant.json"
  wait_until 20 test -f "$GRANT"
  jq -e '(.items | index("PBP1-5369")) and (.items | index("#42"))' "$GRANT" >/dev/null 2>&1 \
    && ok "2: the grant names the story and the issue" || fail "2: grant: $(cat "$GRANT" 2>/dev/null)"
  logged graph-tracker-grant "$RID" && ok "2: the grant has its audit row" || fail "2: no graph-tracker-grant row for $RID"
  wait_until 20 plan_has 1
  AGENT_ROLE=plan "$BIN" inbox --peek 2>/dev/null | grep -q "^Origin: graph run $RID · node j" \
    && ok "2: j reached plan with its Origin line" || fail "2: j not in plan's inbox"
  play_plan
  [ "$(($(writes) - before))" -eq 1 ] && ok "2: plan executed j's write" || fail "2: $(($(writes) - before)) writes, want 1"
  wait_until 20 logged tracker-write-refused "PBP1-9999" && ok "2: k's write naming PBP1-9999 was refused at the send" \
    || fail "2: no tracker-write-refused row naming PBP1-9999"
  wait_until 20 run_is "$RID" failed && ok "2: the run fails at k" || fail "2: the run is $(run_state "$RID")"
  wait_until 20 plan_has 1
  notices=$(AGENT_ROLE=plan "$BIN" inbox --peek 2>/dev/null | grep -c "^Origin: graph run $RID · node ~tracker-notice")
  [ "$notices" -ge 1 ] && ok "2: plan received the failure notice under the grant" || fail "2: no tracker notice in plan's inbox"
  [ "$notices" -eq 1 ] && ok "2: the notice was sent once" || fail "2: $notices notices, want 1"
  play_plan
else
  fail "2: the run never reached plan's resolve step"; for _ in 1 2 3 4 5 6 7 8 9 10; do fail "2: (skipped)"; done
fi

# --- 3. Control: untracked run -----------------------------------------------
echo "-- 3: control — untracked, the consent passes unasked"
RESOLVE_REPLY="UNTRACKED"
before=$(writes)
RID3="$(start_run --file "$WORK/sync.json")"
if [ -n "$RID3" ] && wait_until 20 plan_has 1; then
  play_plan
  ok "3: the resolve step was answered UNTRACKED"
  wait_until 20 node_is "$RID3" consent done && ok "3: the consent passed without a person" \
    || fail "3: consent is $(node_field "$RID3" consent state)"
  wait_until 20 run_is "$RID3" complete && ok "3: the run completes" || fail "3: the run is $(run_state "$RID3")"
  [ "$(node_field "$RID3" j outcome)/$(node_field "$RID3" k outcome)" = success/success ] && [ "$(plan_requests)" -eq 0 ] \
    && ok "3: j and k finished untracked without reaching plan" \
    || fail "3: j=$(node_field "$RID3" j outcome) k=$(node_field "$RID3" k outcome), plan requests $(plan_requests)"
  [ "$(writes)" -eq "$before" ] && ok "3: nothing was written" || fail "3: $(($(writes) - before)) writes recorded"
else
  fail "3: the run never reached plan's resolve step"; for _ in 1 2 3 4; do fail "3: (skipped)"; done
fi

# --- 4. Consent never approved -----------------------------------------------
echo "-- 4: tracked, the consent never approved — nothing is written"
RESOLVE_REPLY="TRACKED story=PBP1-5369 issue=#42"
before=$(writes)
RID4="$(start_run --file "$WORK/sync.json")"
if [ -n "$RID4" ] && wait_until 20 plan_has 1; then
  play_plan
  wait_until 20 node_is "$RID4" consent waiting && ok "4: the consent waits for a person" \
    || fail "4: consent is $(node_field "$RID4" consent state), want waiting"
  if wait_until 5 plan_has 1; then fail "4: a request reached plan behind an unapproved consent"; else ok "4: nothing reaches plan while the consent waits"; fi
  [ ! -f "$BD/graphs/$RID4/tracker-grant.json" ] && ok "4: no grant without an approval" || fail "4: a grant exists unapproved"
  as_user graph cancel "$RID4"
  wait_until 20 run_is "$RID4" canceled && [ "$(writes)" -eq "$before" ] \
    && ok "4: canceled unapproved, no stub call recorded" || fail "4: run $(run_state "$RID4"), $(($(writes) - before)) writes"
else
  fail "4: the run never reached plan's resolve step"; for _ in 1 2 3; do fail "4: (skipped)"; done
fi

# --- 5. --auto-approve is the consent ------------------------------------------
echo "-- 5: --auto-approve — the daemon's approval is the grant"
before=$(writes)
as_user graph run --file "$WORK/stage.json" --auto-approve
RID5=$(grep -o 'Started run [^ ]*' "$WORK/as-user.out" | awk '{print $3}')
if [ -n "$RID5" ] && wait_until 20 plan_has 1; then
  ok "5: the user launched the run --auto-approve"
  play_plan
  wait_until 20 node_is "$RID5" consent done && ok "5: the consent passed with no person at it" \
    || fail "5: consent is $(node_field "$RID5" consent state)"
  GRANT5="$BD/graphs/$RID5/tracker-grant.json"
  wait_until 20 test -f "$GRANT5"
  [ "$(jq -r .granted_by "$GRANT5" 2>/dev/null)" = auto-approve ] && ok "5: the grant is attributed auto-approve" \
    || fail "5: grant: $(cat "$GRANT5" 2>/dev/null)"
  logged graph-tracker-grant "$RID5" && ok "5: the grant has its audit row" || fail "5: no graph-tracker-grant row for $RID5"
  wait_until 20 plan_has 1 && play_plan
  [ "$(($(writes) - before))" -eq 1 ] && ok "5: plan executed the stage's write" || fail "5: $(($(writes) - before)) writes, want 1"
  wait_until 20 plan_has 1 && play_plan
  wait_until 20 run_is "$RID5" complete && ok "5: the run completes" || fail "5: the run is $(run_state "$RID5")"
else
  fail "5: launch: $(cat "$WORK/as-user.out" 2>/dev/null | head -3)"; for _ in 1 2 3 4 5; do fail "5: (skipped)"; done
fi

# --- 6. A failed tracker write never stops the run ------------------------------
echo "-- 6: the stub fails the write — the run goes on"
RESOLVE_REPLY="TRACKED story=PBP1-5369"
RID6="$(start_run --file "$WORK/stage.json")"
if [ -n "$RID6" ] && wait_until 20 plan_has 1; then
  play_plan
  wait_until 20 node_is "$RID6" consent waiting && as_user graph approve "$RID6" consent
  touch "$WORK/stub-fail"
  wait_until 20 plan_has 1 && play_plan
  rm -f "$WORK/stub-fail"
  wait_until 20 node_is "$RID6" j failed && ok "6: the stage's node failed" || fail "6: j is $(node_field "$RID6" j state)"
  node_field "$RID6" j output | grep -q "HTTP 500" && ok "6: the node output carries the stub's error" \
    || fail "6: j output: $(node_field "$RID6" j output | head -c 200)"
  wait_until 20 plan_has 1 && play_plan
  wait_until 20 node_is "$RID6" next done && ok "6: the run went on to its next step" || fail "6: next is $(node_field "$RID6" next state)"
  wait_until 20 run_is "$RID6" complete && ok "6: the run completes" || fail "6: the run is $(run_state "$RID6")"
else
  fail "6: the run never reached plan's resolve step"; for _ in 1 2 3; do fail "6: (skipped)"; done
fi

# --- 7. A failed run with no grant writes nothing --------------------------------
echo "-- 7: control — a failed untracked run sends no notice"
RESOLVE_REPLY="UNTRACKED"
before=$(writes)
RID7="$(start_run --file "$WORK/fail.json")"
if [ -n "$RID7" ] && wait_until 20 plan_has 1; then
  play_plan
  wait_until 20 plan_has 1 && play_plan
  wait_until 20 run_is "$RID7" failed && ok "7: the run fails at its step" || fail "7: the run is $(run_state "$RID7")"
  if wait_until 5 plan_has 1; then fail "7: a request reached plan after the untracked failure"; else ok "7: no notice reaches plan"; fi
  logged graph-tracker-notice "$RID7" && fail "7: a notice was audited for an untracked run" || ok "7: no notice audited"
  [ "$(writes)" -eq "$before" ] && ok "7: no stub call recorded" || fail "7: $(($(writes) - before)) writes"
else
  fail "7: the run never reached plan's resolve step"; for _ in 1 2 3; do fail "7: (skipped)"; done
fi

tmux list-sessions -F '#S' 2>/dev/null | grep -q "^tracker-sync-main-$$" \
  && ok "the scratch session lives on the private tmux server" || fail "the private tmux server does not hold the scratch session"
case "$BD" in "$WORK"/*) ok "the scratch bus dir is under the work dir" ;; *) fail "the scratch bus dir is $BD, outside $WORK" ;; esac
ls -d "$OUTER_BUS_BASE"/*tracker-sync-*-$$ >/dev/null 2>&1 \
  && fail "a scratch bus dir leaked into the caller's bus base $OUTER_BUS_BASE" \
  || ok "nothing written under the caller's bus base (${OUTER_BUS_BASE:-unresolved})"

# ── Coverage floor ─────────────────────────────────────────────────
echo
echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS) ==="
if [ "$PASS" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $PASS — a section was skipped or double-counted"
  exit 1
fi
[ "$FAIL" -eq 0 ] || exit 1
exit 0
