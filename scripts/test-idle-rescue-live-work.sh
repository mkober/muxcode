#!/usr/bin/env bash
# Integration test for MUX-240 — the daemon's idle-task rescue declines a role
# that is waiting on its own live background work.
#
# Hermetic: muxcode built from the tree, scratch HOME, state, lifecycle log and
# config, a real `muxcode watch` daemon on a private tmux server
# (scripts/lib/private-tmux.sh). Stand-ins run under scripts/lib/agent-standin.py
# so the pane's foreground is not a shell (MUX-262). Two stub agents stand in for Claude agents:
# each draws a `❯` prompt and, on every wake-up typed into it, consumes its
# inbox into a log — and never answers. On its first wake the build stub starts
# a `muxcode proc` (owner build) that runs PROC_SECS; the test stub starts
# nothing. Both receive one tracked request from edit at the same time, so the
# two scenarios run side by side against the rescue's real 30 s grace period.
#
# Sections: (A) both stubs consume their request; (B) while build's proc runs,
# build is not re-queued (its request consumed once), edit holds no no-answer
# notice for it, its task is in flight, and one idle-task-rescue-declined row
# names the proc; (C) negative control — test, with no proc, takes the rescue's
# re-queue phase (one idle-task-retry row), then is noticed and timed out as
# before MUX-240. The re-queue reaches the agent — the rescue re-sends under
# the task's own id past the in-flight guard (MUX-255) — so test consumes its
# request twice; (D) once the proc exits, build takes the
# re-queue phase a full grace period later and is then noticed and timed out,
# still with one declined row. A coverage floor keeps a skipped
# section from reading as green. ~4 min. Requires go, tmux, jq.
set -uo pipefail

PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@"; then ok "$label"; else fail "$label"; fi; }
for t in go tmux jq; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/idle-rescue-live-work-XXXXXX)
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
mkdir -p "$WORK/bin" "$WORK/home" "$WORK/lifecycle"
unset AGENT_ROLE BUS_ROLE BUS_SESSION MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_CONSUMER_GUARD MUXCODE_IDLE_RESCUE_EXCLUDE
GOCACHE="$(go env GOCACHE)"; GOMODCACHE="$(go env GOMODCACHE)"; export GOCACHE GOMODCACHE
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/empty-config" BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem"
export MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_BUILD_CLI=claude MUXCODE_TEST_CLI=claude
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_CONTROL_PANE_DISABLE=1
export MUXCODE_AGENT_HEALTH_CHECK_SECS=86400 MUXCODE_AUTO_RESUME_DISABLE=1 MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1
# The stall watchdog's re-drive re-queues a consumed request (MUX-262), which
# would count as a second consumption here; the idle rescue is under test.
export MUXCODE_TASK_STALL_DISABLE=1
export PATH="$WORK/bin:$PATH"
: >"$WORK/empty-config"
MUX="$WORK/bin/muxcode"
PROC_SECS=110
PROC_PID=""; DECOY=""
# kill_owned — every process this script owns and nothing else: those whose
# argv names its work dir, and the proc build started, by its process group
# (StartProc makes the proc a group leader). A bare `sleep $PROC_SECS` search
# would match any such sleep on the machine.
kill_owned() {
  local p
  for p in $(pgrep -f "$WORK/" 2>/dev/null); do kill -9 "$p" 2>/dev/null; done
  [ -n "$PROC_PID" ] && kill -9 -- "-$PROC_PID" 2>/dev/null
  return 0
}
cleanup() {
  kill_owned
  [ -n "$DECOY" ] && kill -9 "$DECOY" 2>/dev/null
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

rows()     { jq -r --arg e "$1" 'select(.event == $e) | .detail' "$WORK/lifecycle/$S.log" 2>/dev/null; }
nrows()    { local n; n=$(rows "$1" | grep -c "^$2 "); echo "${n:-0}"; }
wait_for() { local n=$(($1 * 4)) i; shift; for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done; return 1; }
consumed() { local n; n=$(grep -cF -- "$2" "$WORK/$1-inbox.log" 2>/dev/null); echo "${n:-0}"; }
notices()  { local n; n=$(BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "$1 went idle without answering"); echo "${n:-0}"; }
task_status() { jq -r .status "$("$MUX" bus-dir "$S")/tasks/$1.json" 2>/dev/null; }
retry_at() { local t; t=$(jq -r --arg r "$1 " 'select(.event == "idle-task-retry" and (.detail | startswith($r))) | .ts' "$WORK/lifecycle/$S.log" 2>/dev/null | head -1); echo "${t:-0}"; }

echo "=== MUX-240 idle rescue and live background work ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -3 "$WORK/build.log")"; exit 1; }

S=irl$$
tmux new-session -d -s "host-$$" -n host
tmux set-option -g default-command "/bin/bash --noprofile --norc"
tmux new-session -d -s "$S" -n edit
for role in build test; do
  mode=none; [ "$role" = build ] && mode=proc
  cat >"$WORK/$role-stub.sh" <<STUB
#!/bin/bash
# Stand-in $role agent: consumes its inbox on every wake-up and never answers.
printf '❯ '
while IFS= read -r line; do
  BUS_SESSION='$S' AGENT_ROLE=$role '$MUX' inbox >>'$WORK/$role-inbox.log' 2>&1
  if [ $mode = proc ] && [ ! -e '$WORK/$role.proc-started' ]; then
    : >'$WORK/$role.proc-started'
    BUS_SESSION='$S' AGENT_ROLE=$role '$MUX' proc start "sleep $PROC_SECS" >>'$WORK/$role-proc.log' 2>&1
  fi
  printf '❯ '
done
STUB
  chmod +x "$WORK/$role-stub.sh"; : >"$WORK/$role-inbox.log"
  tmux new-window -t "$S" -n "$role"
  tmux split-window -t "$S:$role" -c "$WORK" "exec python3 '$REPO/scripts/lib/agent-standin.py' run '$WORK/$role-stub.sh'"
done
BUS_SESSION="$S" "$MUX" init --memory-dir "$WORK/memory" >/dev/null 2>&1
( cd "$WORK" && exec "$MUX" watch "$S" --poll 1 --debounce 1 >"$WORK/daemon.log" 2>&1 & )
sleep 3

# ── A: two unanswered requests ───────────────────────────────────
echo "-- A: edit sends build and test one tracked request each"
BT=$(BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" send build build "irl-build-request" --track 2>&1 | sed -n 's/^Tracking task \([^ ]*\).*/\1/p')
TT=$(BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" send test test "irl-test-request" --track 2>&1 | sed -n 's/^Tracking task \([^ ]*\).*/\1/p')
check "A: both requests are tracked tasks ($BT, $TT)" eval '[ -n "$BT" ] && [ -n "$TT" ]'
check "A: the build stub consumes its request" wait_for 20 eval '[ "$(consumed build irl-build-request)" -ge 1 ]'
check "A: the test stub consumes its request" wait_for 20 eval '[ "$(consumed test irl-test-request)" -ge 1 ]'
check "A: build's stub started its proc" wait_for 10 grep -q "proc-" "$WORK/build-proc.log"
PROC_PID=$(jq -r 'select(.owner == "build" and .status == "running") | .pid' "$("$MUX" bus-dir "$S")/proc.jsonl" 2>/dev/null | head -1)
check "A: the proc's pid is recorded and alive ($PROC_PID) — the one process D waits on and cleanup kills" eval '[ -n "$PROC_PID" ] && kill -0 "$PROC_PID" 2>/dev/null'

# ── B and C, side by side ────────────────────────────────────────
echo "-- C: negative control — test, with no live work, is rescued as before"
check "C: one idle-task-retry row for test — the rescue's re-queue phase" wait_for 70 eval '[ "$(nrows idle-task-retry test)" = 1 ]'

# B is read here, the moment test — sent at the same time — has taken its
# re-queue phase: build has been idle as long, and its proc still runs.
echo "-- B: while build's proc runs, build is left alone"
check "B: build's proc is still running (precondition for B, pid $PROC_PID)" eval '[ -n "$PROC_PID" ] && kill -0 "$PROC_PID" 2>/dev/null'
check "B: build was not re-queued — its request consumed exactly once" [ "$(consumed build irl-build-request)" = 1 ]
check "B: no idle-task-retry row for build" [ "$(nrows idle-task-retry build)" = 0 ]
check "B: build's task is still in flight" eval '[ "$(task_status "$BT")" = in-flight ]'
check "B: exactly one idle-task-rescue-declined row for build, naming its proc" eval '[ "$(nrows idle-task-rescue-declined build)" = 1 ] && rows idle-task-rescue-declined | grep "^build " | grep -q "live background work: proc "'

check "C: the re-queue reaches the agent past the in-flight guard (MUX-255) — test consumes its request again" \
  wait_for 20 eval '[ "$(consumed test irl-test-request)" = 2 ] && ! grep -qF "suppressing duplicate request edit→test:test" "$WORK/daemon.log"'
check "C: edit holds one no-answer notice for test" wait_for 50 eval '[ "$(notices test)" = 1 ]'
check "C: test's task is timed out" wait_for 15 eval '[ "$(task_status "$TT")" = timed-out ]'
check "C: nothing declined for test" eval '[ "$(nrows idle-task-rescue-declined test)" = 0 ]'
check "B: build's proc still runs as test is noticed ($PROC_PID)" eval 'kill -0 "$PROC_PID" 2>/dev/null'
check "B: and edit holds no no-answer notice for build — test, idle as long, got one" [ "$(notices build)" = 0 ]

# ── D: the proc exits ────────────────────────────────────────────
echo "-- D: build's proc exits — the rescue proceeds from a fresh grace period"
sleep "$PROC_SECS" & DECOY=$! # an unrelated sleep of the same argv: neither D nor the cleanup may touch it
check "D: build's proc exits — its own pid, not any sleep $PROC_SECS" wait_for 60 eval '! kill -0 "$PROC_PID" 2>/dev/null'
check "D: the unrelated sleep $PROC_SECS is still running — the wait did not depend on it" kill -0 "$DECOY"
proc_end=$(date +%s)
check "D: then one idle-task-retry row for build — re-queued from a fresh grace period" wait_for 60 eval '[ "$(nrows idle-task-retry build)" = 1 ]'
check "D: the retry came a full grace period after the proc ended (at +$(( $(retry_at build) - proc_end ))s), not from the first idle sighting" \
  eval '[ "$(retry_at build)" -ge $((proc_end + 25)) ]'
check "D: edit then holds one no-answer notice for build" wait_for 50 eval '[ "$(notices build)" = 1 ]'
check "D: build's task is timed out" eval '[ "$(task_status "$BT")" = timed-out ]'
check "D: still one declined row for build — once per episode, not per check" eval '[ "$(nrows idle-task-rescue-declined build)" = 1 ]'

echo "-- the cleanup kills only what this script owns"
kill_owned
# D's waits can outlast the decoy's own PROC_SECS, so "untouched" is: still
# running, or exited 0 by itself — a kill_owned signal would exit it 128+n.
decoy_untouched() {
  kill -0 "$DECOY" 2>/dev/null && return 0
  wait "$DECOY" 2>/dev/null
}
check "cleanup: the unrelated sleep $PROC_SECS survives kill_owned (running, or ended on its own)" decoy_untouched
{ kill -9 "$DECOY"; wait "$DECOY"; } 2>/dev/null; DECOY=""

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 26 ] || { echo "FAIL: coverage floor not met ($PASS < 26)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
