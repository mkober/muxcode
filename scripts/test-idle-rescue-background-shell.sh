#!/usr/bin/env bash
# Integration test for MUX-253 — the daemon's idle-task rescue declines a
# Claude agent waiting on a background shell of its own.
#
# Hermetic: muxcode and scripts/fixtures/claude-stub built from the tree,
# scratch HOME, state, lifecycle log and config, real `muxcode watch` daemons
# on a private tmux server (scripts/lib/private-tmux.sh), the rescue's real
# 30 s grace period. Each agent pane runs the claude-stub as `claude` with
# CLAUDE_STUB_SNAPSHOT_SHELLS=1, so its inbox listener and any work shell are
# Claude Code's Bash-call shape under the claude process — what the daemon's
# process-tree probe reads. The stubs consume their inbox and never answer.
#
# Two sessions run side by side. MAIN, on the tree's daemon: build holds a
# work shell beside its listener, test only its listener. CTL, on a daemon
# built from a copy with Phase 2's question (ClaudeBackgroundShell) removed:
# build holds a work shell.
#
# Sections: (A) the shells take the probed shape and every request is
# received; (B) MAIN build, waiting on its shell, is not re-queued, edit holds
# no no-answer notice, its task stays in flight and one declined row names the
# shell; (C) negative control — MAIN test, with only its listener, is
# re-queued, noticed and timed out; (F) control — CTL build, the same live
# shell, is re-queued, noticed and timed out: the 2026-12-04 outcome; (D) the
# shell exits and MAIN build is re-queued a full grace period later, then
# noticed and timed out; (E) a shell outliving a short task's expiry ends in a
# task-timeout row naming it, with no notice from the rescue; (G) the stub's
# own lifecycle: a wedged teardown kills its live work shell and what its
# shells started (a work command's child, the listener's muxcode), leaves an
# unrelated shell running the same command alone, and starts no shell after.
# ~5 min.
# Requires go, tmux, jq.
set -uo pipefail

PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@"; then ok "$label"; else fail "$label"; fi; }
for t in go tmux jq perl; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/irbs-XXXXXX)
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
. "$REPO/scripts/lib/muxcode-version.sh"
mkdir -p "$WORK/bin" "$WORK/ctl/bin" "$WORK/home" "$WORK/lifecycle" "$WORK/project"

unset AGENT_ROLE BUS_ROLE BUS_SESSION MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_IDLE_RESCUE_EXCLUDE MUXCODE_INBOX_POLL_TIMEOUT
GOCACHE="$(go env GOCACHE)"; GOMODCACHE="$(go env GOMODCACHE)"; export GOCACHE GOMODCACHE
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/empty-config" BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem"
export MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_BUILD_CLI=claude MUXCODE_TEST_CLI=claude
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_CONTROL_PANE_DISABLE=1
export MUXCODE_AGENT_HEALTH_CHECK_SECS=86400 MUXCODE_AUTO_RESUME_DISABLE=1 MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1 MUXCODE_ORPHAN_REAP=0
export MUXCODE_CONSUMER_GUARD=0
export PATH="$WORK/bin:$PATH"
: >"$WORK/empty-config"
MUX="$WORK/bin/muxcode"
CTLMUX="$WORK/ctl/bin/muxcode"
MAIN="irbs$$"
CTL="irbc$$"
DPIDS=""

cleanup() {
  for p in $DPIDS; do kill "$p" 2>/dev/null; done
  for p in $(pgrep -f "$WORK/" 2>/dev/null); do kill -9 "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

log()      { echo "$WORK/lifecycle/$1.log"; }
rows()     { jq -r --arg e "$2" 'select(.event == $e) | .detail' "$(log "$1")" 2>/dev/null; }
nrows()    { local n; n=$(rows "$1" "$2" | grep -c "^$3 "); echo "${n:-0}"; }
wait_for() { local n=$(($1 * 4)) i; shift; for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done; return 1; }
notices()  { local n; n=$(BUS_SESSION="$1" AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "$2 went idle without answering"); echo "${n:-0}"; }
busdir()   { "$MUX" bus-dir "$1"; }
task_status() { jq -r .status "$(busdir "$1")/tasks/$2.json" 2>/dev/null; }
received() { jq -e '(.acked_at // 0) > 0' "$(busdir "$1")/delivery/$2.status" >/dev/null 2>&1; }
retry_at() { local t; t=$(jq -r --arg r "$2 " 'select(.event == "idle-task-retry" and (.detail | startswith($r))) | .ts' "$(log "$1")" 2>/dev/null | head -1); echo "${t:-0}"; }
# send_tracked SESSION ROLE TEXT — a tracked request from edit; prints the task id.
send_tracked() { BUS_SESSION="$1" AGENT_ROLE=edit "$MUX" send "$2" "$2" "$3" --track 2>&1 | sed -n 's/^Tracking task \([^ ]*\).*/\1/p'; }
# stub_child SESSION ROLE PATTERN — prints the pid of a process matching
# PATTERN whose parent is the role's claude-stub; fails when there is none.
stub_child() {
  local stub p
  stub=$(tmux display-message -p -t "$1:$2.1" '#{pane_pid}' 2>/dev/null) || return 1
  for p in $(pgrep -f -- "$3" 2>/dev/null); do
    [ "$(ps -o ppid= -p "$p" 2>/dev/null | tr -d ' ')" = "$stub" ] && { echo "$p"; return 0; }
  done
  return 1
}
child_of_stub() { stub_child "$@" >/dev/null; }

echo "=== MUX-253 idle rescue and a Claude background shell ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -3 "$WORK/build.log")"; exit 1; }
require_muxcode_version "$MUX" v0.1.111 MUX-253 || { echo "  FAIL  binary precondition not met"; exit 1; }
(cd "$REPO/scripts/fixtures/claude-stub" && go build -buildvcs=false -o "$WORK/bin/claude" .) >>"$WORK/build.log" 2>&1 \
  && ok "built the claude-stub from the tree" || { fail "claude-stub build: $(tail -3 "$WORK/build.log")"; exit 1; }
cp -R "$REPO/tools/muxcode" "$WORK/ctl/src"
perl -0pi -e 's/\treturn ClaudeBackgroundShell\(session, role\)\n\}/\treturn "", nil\n}/' "$WORK/ctl/src/bus/live_work.go"
check "control: the copy's live-work question no longer asks the shell probe" \
  eval '! grep -q "return ClaudeBackgroundShell(session, role)" "$WORK/ctl/src/bus/live_work.go"'
(cd "$WORK/ctl/src" && go build -buildvcs=false -o "$CTLMUX" .) >>"$WORK/build.log" 2>&1 \
  && ok "built the control muxcode" || { fail "control build: $(tail -3 "$WORK/build.log")"; exit 1; }

# start_session NAME DAEMON ROLES... — an edit window plus one claude-stub pane
# per role (pane .1 of the role's window), and a daemon on DAEMON's binary.
start_session() {
  local s=$1 daemon=$2 role; shift 2
  tmux new-session -d -s "$s" -n edit -c "$WORK/project"
  tmux set-option -g default-command "/bin/bash --noprofile --norc"
  for role in "$@"; do
    tmux new-window -t "$s" -n "$role" -c "$WORK/project"
    tmux split-window -t "$s:$role" -c "$WORK/project" \
      "AGENT_ROLE=$role BUS_ROLE=$role BUS_SESSION=$s CLAUDE_STUB_SNAPSHOT_SHELLS=1 CLAUDE_STUB_WORK_FILE='$WORK/$s-$role.work' CLAUDE_STUB_WEDGE_FILE='$WORK/$s-$role.wedge' PATH='$WORK/bin':\$PATH exec claude --append-system-prompt 'run muxcode inbox --poll --loop'"
  done
  BUS_SESSION="$s" "$MUX" init --memory-dir "$WORK/memory" >/dev/null 2>&1
  (cd "$WORK/project" && exec "$daemon" watch "$s" --poll 1 --debounce 1 >"$WORK/daemon-$s.log" 2>&1) &
  DPIDS="$DPIDS $!"
}
start_session "$MAIN" "$MUX" build test
start_session "$CTL" "$CTLMUX" build
SHELL_MAIN="$WORK/shell-on-main" SHELL_CTL="$WORK/shell-on-ctl"
touch "$SHELL_MAIN" "$SHELL_CTL"
echo "while [ -e '$SHELL_MAIN' ]; do sleep 1; done" >"$WORK/$MAIN-build.work"
echo "while [ -e '$SHELL_CTL' ]; do sleep 1; done" >"$WORK/$CTL-build.work"

echo "-- A: the shells take Claude's shape, and every request is received"
check "A: MAIN build's listener runs as a snapshot shell under its claude" wait_for 20 child_of_stub "$MAIN" build "eval 'muxcode inbox --poll --loop'"
check "A: MAIN test's listener runs as a snapshot shell under its claude" wait_for 20 child_of_stub "$MAIN" test "eval 'muxcode inbox --poll --loop'"
check "A: MAIN build's work shell runs as a snapshot shell under its claude" wait_for 20 child_of_stub "$MAIN" build "shell-snapshots/snapshot-bash-stub.sh .*shell-on-main"
check "A: CTL build's work shell runs as a snapshot shell under its claude" wait_for 20 child_of_stub "$CTL" build "shell-snapshots/snapshot-bash-stub.sh .*shell-on-ctl"
BT=$(send_tracked "$MAIN" build "irbs-build-request")
TT=$(send_tracked "$MAIN" test "irbs-test-request")
CT=$(send_tracked "$CTL" build "irbs-ctl-build-request")
check "A: MAIN build receives its request" wait_for 30 received "$MAIN" "$BT"
check "A: MAIN test receives its request" wait_for 30 received "$MAIN" "$TT"
check "A: CTL build receives its request" wait_for 30 received "$CTL" "$CT"

echo "-- C: negative control — MAIN test, listener only, is rescued as before"
check "C: edit holds one no-answer notice for test" wait_for 150 eval '[ "$(notices "$MAIN" test)" = 1 ]'
check "C: test took the re-queue phase first (one idle-task-retry row)" [ "$(nrows "$MAIN" idle-task-retry test)" = 1 ]
check "C: test's task is timed out" eval '[ "$(task_status "$MAIN" "$TT")" = timed-out ]'
check "C: nothing declined for test — its listener is not live work" [ "$(nrows "$MAIN" idle-task-rescue-declined test)" = 0 ]

echo "-- B: MAIN build, idle as long, waits on its shell and is left alone"
check "B: build was not re-queued" [ "$(nrows "$MAIN" idle-task-retry build)" = 0 ]
check "B: edit holds no no-answer notice for build" [ "$(notices "$MAIN" build)" = 0 ]
check "B: build's task is still in flight" eval '[ "$(task_status "$MAIN" "$BT")" = in-flight ]'
check "B: exactly one declined row for build" [ "$(nrows "$MAIN" idle-task-rescue-declined build)" = 1 ]
check "B: the declined row names the work shell by pid and command" \
  eval 'rows "$MAIN" idle-task-rescue-declined | grep "^build " | grep -q "live background work: shell pid [0-9]*: while \[ -e .*shell-on-main"'
check "B: no live-work-unknown row — the tree was read" [ "$(rows "$MAIN" idle-task-rescue-live-work-unknown | grep -c .)" = 0 ]

echo "-- F: control — the same live shell on a daemon without the shell question"
check "F: edit holds one no-answer notice for CTL build" wait_for 60 eval '[ "$(notices "$CTL" build)" = 1 ]'
check "F: CTL build was re-queued first" [ "$(nrows "$CTL" idle-task-retry build)" = 1 ]
check "F: CTL build's task is timed out — the 2026-12-04 outcome" eval '[ "$(task_status "$CTL" "$CT")" = timed-out ]'
check "F: and its shell was still running throughout" child_of_stub "$CTL" build "shell-on-ctl"

echo "-- D: the shell exits — the rescue proceeds a full grace period later"
rm -f "$SHELL_MAIN"
end=$(date +%s)
check "D: the work shell exits" wait_for 10 eval '! child_of_stub "$MAIN" build "shell-on-main"'
check "D: then one idle-task-retry row for build" wait_for 70 eval '[ "$(nrows "$MAIN" idle-task-retry build)" = 1 ]'
check "D: the retry came a full grace period after the shell ended (+$(( $(retry_at "$MAIN" build) - end ))s)" \
  eval '[ "$(retry_at "$MAIN" build)" -ge $((end + 25)) ]'
check "D: edit then holds one no-answer notice for build" wait_for 60 eval '[ "$(notices "$MAIN" build)" = 1 ]'
check "D: build's task is timed out" eval '[ "$(task_status "$MAIN" "$BT")" = timed-out ]'
check "D: still one declined row for build — once per episode" [ "$(nrows "$MAIN" idle-task-rescue-declined build)" = 1 ]

echo "-- E: a shell outliving its task's expiry is named in the timeout"
SHELL_E="$WORK/shell-on-expiry"
touch "$SHELL_E"
echo "while [ -e '$SHELL_E' ]; do sleep 1; done" >"$WORK/$MAIN-build.work"
check "E: a new work shell runs under build's claude" wait_for 20 child_of_stub "$MAIN" build "shell-on-expiry"
ET=$(MUXCODE_INBOX_POLL_TIMEOUT=30 send_tracked "$MAIN" build "irbs-expiry-request")
check "E: build receives the 30 s request" wait_for 30 received "$MAIN" "$ET"
check "E: the task times out at its own expiry" wait_for 75 eval '[ "$(task_status "$MAIN" "$ET")" = timed-out ]'
check "E: the task-timeout row names the shell build was waiting on" \
  eval 'rows "$MAIN" task-timeout | grep "^edit→build:build " | grep -q "still waiting on its live background work: shell pid [0-9]*: while \[ -e .*shell-on-expiry"'
check "E: no second no-answer notice — the rescue declined, the expiry ended it" [ "$(notices "$MAIN" build)" = 1 ]

echo "-- G: the stub's teardown kills only its own live shells and starts no more"
EPID=$(stub_child "$MAIN" build "shell-on-expiry")
check "G: the expiry shell is a live child of build's stub (pid ${EPID:-none})" [ -n "$EPID" ]
GSECS=$((90000 + $$ % 9000))
echo "sleep $GSECS; true" >"$WORK/$MAIN-build.work"
grandchild() { local w; w=$(stub_child "$MAIN" build "sleep $GSECS; true") && pgrep -P "$w" -f "^sleep $GSECS\$"; }
wait_for 10 eval 'grandchild >/dev/null'
GPID=$(grandchild)
check "G: a work shell's own child runs under it (pid ${GPID:-none})" [ -n "$GPID" ]
listener_child() { local w; w=$(stub_child "$MAIN" build "eval 'muxcode inbox --poll --loop'") && pgrep -P "$w" -f "^muxcode inbox --poll --loop\$"; }
wait_for 10 eval 'listener_child >/dev/null'
LCHILD=$(listener_child)
check "G: the listener's muxcode runs under its shell (pid ${LCHILD:-none})" [ -n "$LCHILD" ]
bash -c "while [ -e '$SHELL_E' ]; do sleep 1; done" & DECOY=$! # same command, not the stub's
STUB=$(tmux display-message -p -t "$MAIN:build.1" '#{pane_pid}')
echo 1 >"$WORK/$MAIN-build.wedge"
kill -TERM "$STUB"
check "G: the wedged stub tears down and stays alive" wait_for 10 eval 'kill -0 "$STUB" 2>/dev/null && ! child_of_stub "$MAIN" build "muxcode inbox --poll --loop"'
check "G: its live work shell is killed" wait_for 10 eval '! kill -0 "$EPID" 2>/dev/null'
check "G: the work shell's child is killed with it" wait_for 10 eval '! kill -0 "$GPID" 2>/dev/null'
check "G: the listener's muxcode is killed with its shell" wait_for 10 eval '! kill -0 "$LCHILD" 2>/dev/null'
check "G: the unrelated shell running the same command survives" kill -0 "$DECOY"
touch "$WORK/shell-on-late"
echo "while [ -e '$WORK/shell-on-late' ]; do sleep 1; done" >"$WORK/$MAIN-build.work"
sleep 2
check "G: no work shell starts after teardown" eval '! pgrep -f "shell-on-late" >/dev/null'
kill -9 "$DECOY" 2>/dev/null; wait "$DECOY" 2>/dev/null

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 45 ] || { echo "FAIL: coverage floor not met ($PASS < 45)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
