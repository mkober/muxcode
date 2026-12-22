#!/usr/bin/env bash
# Integration test for MUX-241 — a Claude agent alive but deaf (its TUI
# ignoring every keystroke) is recovered: killed by process and relaunched
# resume-first, by the daemon's frozen-agent watchdog or by `muxcode kill`.
#
# Hermetic: muxcode and scripts/fixtures/claude-stub built from the tree (the
# stub as `claude`), scratch HOME, state, config, memory and lifecycle log, a
# private tmux server (scripts/lib/private-tmux.sh) and scratch daemons. Each
# agent pane is a bash that runs `muxcode agent launch <role>`, so the agent is
# the shell's child, as in a real session. The stub's freeze mode
# (CLAUDE_STUB_FREEZE_FILE) is the stand-in for the incident: one static
# spinner frame, listener stopped, tty -echo -isig, typed lines swallowed;
# "2" also ignores SIGTERM.
#
# The watchdog's 5-minute threshold is shortened to 12 s through
# MUXCODE_FROZEN_AGENT_SECS, and its drain check to 8 s through
# MUXCODE_FROZEN_DRAIN_SECS — the signal and the response are the real ones.
#
# Sections: (A) launch edit, build, test and review; (B) Phase 1's record,
# watchdog off — against a frozen build holding a request, the health sweep,
# the stuck-provider watchdog, deliver --force, reload and resume --force each
# leave it frozen and the request unread, and diagnose names `muxcode kill`;
# (C) watchdog on — build is killed and relaunched resume-first with no manual
# step, and the relaunched agent consumes the request; (D) build freezes
# again and again: a second recovery (SIGTERM ignored, so SIGKILL), then a
# third freeze inside the hour is left alone with exactly one alert to edit
# carrying the evidence; (E) negative controls, held through C and D: review
# in a long progressing turn owing a request, test static with nothing owed,
# and a frozen edit holding a request are all left alone; (F) `muxcode kill`
# refuses review's live turn and relaunches the frozen test; (G) the hook
# guard warns on a blocking foreground command in a non-watch pane, does not
# decide it, scrubs a credential from the warning and its row, and stays
# silent in the watch pane; (H) MUX-270 — deploy, its Bash calls in Claude's
# snapshot-shell shape, freezes while a background shell runs: held off past
# twice the threshold with no kill and the child alive, writing one
# frozen-agent-held row and, past a 20 s live-work alert ceiling, one
# agent-live-work-long alert to edit, then recovered once the work ends;
# control: frozen holding only a listener-shaped shell, it is recovered. A coverage floor keeps a skipped section from reporting green.
# ~6 min. Requires go, tmux, jq.
set -uo pipefail

PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@" >/dev/null 2>&1; then ok "$label"; else fail "$label"; fi; }
for t in go tmux jq; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/frozen-agent-XXXXXX)
SESSION="frz$$"
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
. "$REPO/scripts/lib/muxcode-version.sh"
mkdir -p "$WORK/bin" "$WORK/home" "$WORK/lifecycle" "$WORK/project" "$WORK/install/agents" "$WORK/memory" "$WORK/gmem"

unset AGENT_ROLE BUS_ROLE MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_FROZEN_AGENT_SECS MUXCODE_FROZEN_DRAIN_SECS
GOCACHE="$(go env GOCACHE)"; GOMODCACHE="$(go env GOMODCACHE)"; export GOCACHE GOMODCACHE
export BUS_SESSION="$SESSION"
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/empty-config" BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem"
export MUXCODE_INSTALL_DIR="$WORK/install"
export MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_BUILD_CLI=claude MUXCODE_TEST_CLI=claude MUXCODE_REVIEW_CLI=claude
export MUXCODE_AGENT_HEALTH_CHECK_SECS=3 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_ACTIVE_WATCHDOG_SECS=0
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_CONTROL_PANE_DISABLE=1 MUXCODE_PROMPT_AGENT_DISABLE=1
export MUXCODE_FORCE_RESPOND_DISABLE=1 MUXCODE_AGENTDEFS_WATCH_DISABLE=1 MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1 MUXCODE_ORPHAN_REAP=0
export MUXCODE_CONSUMER_GUARD=0
export PATH="$WORK/bin:$PATH"
: >"$WORK/empty-config"
MUX="$WORK/bin/muxcode"
DPID=""
ROLES="edit build test review"

# cleanup keeps a failed run's evidence — lifecycle log, command outputs,
# daemon log, typed lines, the bus directory — in $EVIDENCE before removing
# the tree.
EVIDENCE=/tmp/frozen-agent-evidence
cleanup() {
  set +e
  if [ -n "$DPID" ]; then kill "$DPID" 2>/dev/null; wait "$DPID" 2>/dev/null; fi
  if [ "$FAIL" -gt 0 ]; then
    rm -rf "$EVIDENCE"; mkdir -p "$EVIDENCE"
    cp -R "$WORK/lifecycle" "$WORK"/*.out "$WORK"/*.log "$EVIDENCE/" 2>/dev/null
    cp -R "$("$MUX" bus-dir "$SESSION" 2>/dev/null)" "$EVIDENCE/bus" 2>/dev/null
    for r in $ROLES; do tmux capture-pane -p -t "$SESSION:$r.1" -S -200 >"$EVIDENCE/pane-$r.txt" 2>/dev/null; done
    echo "evidence kept in $EVIDENCE"
  else
    rm -rf "$EVIDENCE"
  fi
  for p in $(pgrep -f "$WORK/" 2>/dev/null); do kill -9 "$p" 2>/dev/null; done
  for r in $ROLES; do p=$(stub_pid "$r"); [ -n "$p" ] && kill -9 "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK" 2>/dev/null || { sleep 2; rm -rf "$WORK"; }
  true
}
trap cleanup EXIT

rows()      { jq -r --arg e "$1" 'select(.event == $e) | .detail' "$WORK/lifecycle/$SESSION.log" 2>/dev/null; }
nrows()     { local n; n=$(rows "$1" | grep -c -- "${2:-}"); echo "${n:-0}"; }
has_row()   { [ "$(nrows "$1" "${2:-}")" -gt 0 ]; }
rows_ge()   { [ "$(nrows "$1" "$2")" -ge "$3" ]; }
pane_pid()  { tmux display-message -p -t "$SESSION:$1.1" '#{pane_pid}' 2>/dev/null; }
stub_pid()  { pgrep -P "$(pane_pid "$1" || echo 0)" -x claude 2>/dev/null | head -1; }
stub_new()  { local p; p=$(stub_pid "$1"); [ -n "$p" ] && [ "$p" != "${2:-}" ]; }
stub_argv() { ps -o command= -p "$(stub_pid "$1")" 2>/dev/null; }
type_in()   { tmux send-keys -t "$SESSION:$1.1" -l -- "$2"; sleep 0.1; tmux send-keys -t "$SESSION:$1.1" Enter; }
busdir()    { "$MUX" bus-dir "$SESSION"; }
listener_alive() { local pid; pid=$(cat "$(busdir)/polling-$1.marker" 2>/dev/null) && [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; }
listener_gone()  { ! listener_alive "$1"; }
acked()     { jq -e '(.acked_at // 0) > 0' "$(busdir)/delivery/$1.status" >/dev/null 2>&1; }
unread()    { [ -n "$2" ] && jq -e --arg id "$2" 'select(.id == $id)' "$(busdir)/inbox/$1.jsonl" >/dev/null 2>&1; }
frozen_pane() { tmux capture-pane -p -t "$SESSION:$1.1" | grep -v '^ *$' | tail -1 | grep -q 'esc to interrupt'; }
frozen()    { frozen_pane "$1" && listener_gone "$1"; }
alerts()    { local n; n=$(AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "is frozen again"); echo "${n:-0}"; }
live_alerts() { local n; n=$(AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "Action: agent-live-work-long"); echo "${n:-0}"; }
wait_for()  { local n=$(($1 * 4)) i; shift; for ((i = 0; i < n; i++)); do "$@" >/dev/null 2>&1 && return 0; sleep 0.25; done; return 1; }
# send ROLE TEXT — a request from edit (run, when ROLE is edit); prints its
# message id. --force: an earlier request on the same route stays an open
# task once consumed, and would refuse the next one.
send() {
  local from=edit; [ "$1" = edit ] && from=run
  AGENT_ROLE=$from "$MUX" send "$1" "$1" "$2" --force >/dev/null 2>&1
  jq -r --arg p "$2" 'select(.payload == $p and .type == "request") | .id' "$(busdir)/log.jsonl" 2>/dev/null | tail -1
}
# freeze ROLE MODE — freeze ROLE's running stub, a write it sees as newer
# than its start.
freeze() { sleep 1; echo "$2" >"$WORK/freeze-$1"; }
# start_daemon FROZEN_SECS [ALERT_SECS] — a scratch daemon with that watchdog
# threshold and live-work alert ceiling (default: the 3600 s default).
start_daemon() {
  if [ -n "$DPID" ]; then kill "$DPID" 2>/dev/null; wait "$DPID" 2>/dev/null; fi
  (cd "$WORK/project" && MUXCODE_FROZEN_AGENT_SECS=$1 MUXCODE_FROZEN_DRAIN_SECS=8 \
    MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS=${2:-3600} \
    exec "$MUX" watch "$SESSION" --poll 1 --debounce 1 >>"$WORK/daemon.log" 2>&1) &
  DPID=$!
  sleep 1
}
dump() {
  echo "  --- state dump ---"
  for r in $ROLES; do echo "  [pane $r]"; tmux capture-pane -p -t "$SESSION:$r.1" 2>/dev/null | grep -v '^ *$' | tail -4 | sed 's/^/    /'; done
  jq -r 'select(.event | test("frozen|kill|relaunch|resume")) | "\(.event) \(.detail)"' "$WORK/lifecycle/$SESSION.log" 2>/dev/null | tail -8 | sed 's/^/    /'
  echo "  --- end dump ---"
}

echo "=== MUX-241 frozen-agent recovery integration test ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -5 "$WORK/build.log")"; exit 1; }
require_muxcode_version "$MUX" v0.1.0 MUX-241 || { echo "  FAIL  binary precondition not met"; exit 1; }
(cd "$REPO/scripts/fixtures/claude-stub" && go build -buildvcs=false -o "$WORK/bin/claude" .) >>"$WORK/build.log" 2>&1 \
  && ok "built the claude-stub from the tree" || { fail "claude-stub build: $(tail -5 "$WORK/build.log")"; exit 1; }

for f in code-editor code-builder test-runner code-reviewer; do
  printf -- '---\ndescription: %s\n---\nStand-in.\n' "$f" >"$WORK/install/agents/$f.md"
done
BUILD_SID=7d3c1a52-9e4b-4f60-8a21-3b5c6d7e8f90
echo "$BUILD_SID" >"$WORK/session-build"

# pane_env ROLE — the export line each agent pane's bash runs first.
pane_env() {
  echo "export AGENT_ROLE=$1 BUS_ROLE=$1 BUS_SESSION=$SESSION HOME=$HOME XDG_STATE_HOME=$XDG_STATE_HOME TMUX_TMPDIR=$TMUX_TMPDIR MUXCODE_LIFECYCLE_LOG_DIR=$MUXCODE_LIFECYCLE_LOG_DIR MUXCODE_INSTALL_DIR=$MUXCODE_INSTALL_DIR MUXCODE_CONFIG=$MUXCODE_CONFIG BUS_MEMORY_DIR=$BUS_MEMORY_DIR BUS_GLOBAL_MEMORY_DIR=$BUS_GLOBAL_MEMORY_DIR MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_BUILD_CLI=claude MUXCODE_TEST_CLI=claude MUXCODE_REVIEW_CLI=claude MUXCODE_CONSUMER_GUARD=0 CLAUDE_STUB_FREEZE_FILE=$WORK/freeze-$1 CLAUDE_STUB_BUSY_FILE=$WORK/busy-$1 CLAUDE_STUB_SESSION_FILE=$WORK/session-$1 CLAUDE_STUB_TYPED_LOG=$WORK/typed-$1.log PATH=$PATH; PS1='\$ '; clear"
}
SH="/bin/bash --noprofile --norc"
tmux new-session -d -s "$SESSION" -n edit -x 160 -y 40 -c "$WORK/project" "$SH"
tmux split-window -h -t "$SESSION:edit" -c "$WORK/project" "$SH"
for r in build test review; do
  tmux new-window -t "$SESSION" -n "$r" -c "$WORK/project" "$SH"
  tmux split-window -h -t "$SESSION:$r" -c "$WORK/project" "$SH"
done
sleep 1
for r in $ROLES; do type_in "$r" "$(pane_env "$r")"; done
"$MUX" init --memory-dir "$WORK/memory" >/dev/null 2>&1
start_daemon 0
check "scratch daemon running, watchdog off" kill -0 "$DPID"

# ── A: launch ────────────────────────────────────────────────────
echo "-- A: launch edit, build, test, review"
for r in $ROLES; do type_in "$r" "muxcode agent launch $r"; done
for r in $ROLES; do check "A: $r: claude-stub up" wait_for 20 stub_new "$r"; done
for r in $ROLES; do check "A: $r: inbox listener running" wait_for 20 listener_alive "$r"; done

# ── B: Phase 1 — what every existing road does to a frozen agent ─
echo "-- B: Phase 1 record, watchdog off"
B_PID=$(stub_pid build)
freeze build 1
check "B: build froze — static spinner frame, listener stopped" wait_for 10 frozen build
B_ID=$(send build "frz-B request held by a frozen build")
check "B: a request is queued for the frozen build" unread build "$B_ID"
check "B: the stand-in keeps its argv — the launcher's claude command line" eval 'stub_argv build | grep -q "^claude .*--append-system-prompt"'
sleep 10
check "B: health sweep (3 s, 3 sweeps): no restart — a frozen pane reads alive" \
  eval '! has_row agent-relaunch build && [ "$(stub_pid build)" = "$B_PID" ]'
check "B: stuck-provider watchdog: nothing for a Claude build (it watches pane-evidence providers)" \
  eval '[ "$(jq -r "select(.event | test(\"stuck\")) | .detail" "$WORK/lifecycle/$SESSION.log" 2>/dev/null | grep -c build)" = 0 ]'
"$MUX" deliver build --force >"$WORK/deliver.out" 2>&1
sleep 4
check "B: deliver --force: the request is still unread, the same process frozen" \
  eval 'unread build "$B_ID" && [ "$(stub_pid build)" = "$B_PID" ] && frozen build'
"$MUX" reload build >"$WORK/reload.out" 2>&1; RC=$?
check "B: reload fails — /exit is typed into a pane that ignores it" eval '[ "$RC" != 0 ] && grep -q "did not exit" "$WORK/reload.out"'
check "B: reload leaves the same frozen process and the request unread" \
  eval '[ "$(stub_pid build)" = "$B_PID" ] && unread build "$B_ID" && frozen build'
"$MUX" resume build --force >"$WORK/resume.out" 2>&1; RC=$?
check "B: resume --force fails the same way" eval '[ "$RC" != 0 ] && grep -q "did not exit" "$WORK/resume.out"'
check "B: resume --force leaves the same frozen process" eval '[ "$(stub_pid build)" = "$B_PID" ] && frozen build'
sleep 20 # diagnose flags an active agent once its oldest message is 60 s old
"$MUX" diagnose build >"$WORK/diagnose.out" 2>&1
check "B: diagnose names the kill road: muxcode kill build" grep -q "muxcode kill build" "$WORK/diagnose.out"

# ── E setup: the negative controls, held through C and D ─────────
echo "-- E setup: review in a long turn owing a request, test static owing nothing, edit frozen with a request"
E_PID=$(stub_pid edit); T_PID=$(stub_pid test); R_PID=$(stub_pid review)
freeze edit 1
freeze test 1
check "E: edit froze" wait_for 10 frozen edit
check "E: test froze" wait_for 10 frozen test
E_ID=$(send edit "frz-E request held by a frozen edit")
echo 1 >"$WORK/busy-review"
R_TASK=$(AGENT_ROLE=edit "$MUX" send review review "frz-R request in a long turn" --track 2>&1 | sed -n 's/^Tracking task \([^ ]*\).*/\1/p')
check "E: review consumed its tracked request and is in a turn (owes the answer)" wait_for 15 acked "$R_TASK"

# ── C: the watchdog recovers build ───────────────────────────────
echo "-- C: watchdog on (threshold 12 s)"
start_daemon 12
check "C: daemon running with the watchdog on" kill -0 "$DPID"
if wait_for 45 has_row frozen-agent-detected "^build: "; then ok "C: frozen-agent-detected for build"; else fail "C: frozen-agent-detected for build"; dump; fi
check "C: the row carries the evidence — static pane, the unread request" eval 'rows frozen-agent-detected | grep "^build: " | grep -q "pane static .* unread \[[^]]*$B_ID"'
check "C: agent-killed — the frozen process ended by SIGTERM" wait_for 20 has_row agent-killed "build: pid $B_PID exited on SIGTERM"
check "C: a new claude-stub replaced the frozen one" wait_for 20 stub_new build "$B_PID"
check "C: relaunched resume-first into the banner's session" eval 'stub_argv build | grep -q -- "--resume $BUILD_SID"'
check "C: frozen-agent-restarted" wait_for 20 has_row frozen-agent-restarted "^build"
check "C: the relaunched build consumed the request" wait_for 20 acked "$B_ID"
check "C: frozen-agent-drained names the request" wait_for 20 has_row frozen-agent-drained "build: consumed .*$B_ID"

# ── D: refreezes — a second recovery, then the cap ──────────────
echo "-- D: build freezes again (SIGTERM ignored), then a third time"
wait_for 20 listener_alive build
D1_PID=$(stub_pid build)
freeze build 2
check "D: build froze a second time" wait_for 10 frozen build
D1_ID=$(send build "frz-D1 second freeze")
if wait_for 45 rows_ge frozen-agent-detected "^build: " 2; then ok "D: second freeze detected"; else fail "D: second freeze detected"; dump; fi
check "D: second detection is attempt 2/2" eval 'rows frozen-agent-detected | grep -q "^build: attempt 2/2"'
check "D: SIGTERM ignored, so SIGKILL ended it" wait_for 25 has_row agent-killed "build: pid $D1_PID exited on SIGKILL"
check "D: a new claude-stub replaced it" wait_for 20 stub_new build "$D1_PID"
check "D: still resuming the same session" eval 'stub_argv build | grep -q -- "--resume $BUILD_SID"'
check "D: the relaunched build consumed the second request" wait_for 20 acked "$D1_ID"
wait_for 20 listener_alive build
D2_PID=$(stub_pid build)
freeze build 1
check "D: build froze a third time" wait_for 10 frozen build
D2_ID=$(send build "frz-D2 third freeze")
if wait_for 45 has_row frozen-agent-giveup "^build: "; then ok "D: third freeze in the hour: frozen-agent-giveup"; else fail "D: frozen-agent-giveup"; dump; fi
check "D: the giveup carries the evidence" eval 'rows frozen-agent-giveup | grep -q "unread \[[^]]*$D2_ID"'
# The alert is flushed at the end of the sweep that wrote the giveup row, so wait for it.
check "D: edit holds one agent-frozen alert" wait_for 10 eval '[ "$(alerts)" = 1 ]'
sleep 15
check "D: build was not killed a third time" eval '[ "$(stub_pid build)" = "$D2_PID" ] && [ "$(nrows frozen-agent-detected "^build: ")" = 2 ]'
check "D: still exactly one alert and one giveup after more sweeps" eval '[ "$(alerts)" = 1 ] && [ "$(nrows frozen-agent-giveup "^build: ")" = 1 ]'

# ── E: the controls, after C and D ran past the threshold many times ─
echo "-- E: negative controls"
check "E: review's progressing turn was left alone" \
  eval '[ "$(stub_pid review)" = "$R_PID" ] && ! has_row frozen-agent-detected "^review" && ! has_row agent-kill "^review:"'
check "E: review still owed its request throughout (an in-flight task)" eval '[ "$(jq -r .status "$(busdir)/tasks/$R_TASK.json")" = in-flight ]'
check "E: test, static with nothing owed, was left alone" \
  eval '[ "$(stub_pid test)" = "$T_PID" ] && frozen test && ! has_row frozen-agent-detected "^test"'
check "E: the frozen edit was never restarted" \
  eval '[ "$(stub_pid edit)" = "$E_PID" ] && frozen edit && ! rows frozen-agent-detected | grep -q "^edit" && ! rows frozen-agent-giveup | grep -q "^edit"'
check "E: edit's request is still unread — it was owed work throughout" unread edit "$E_ID"

# ── F: muxcode kill ──────────────────────────────────────────────
echo "-- F: muxcode kill"
"$MUX" kill review >"$WORK/kill-review.out" 2>&1; RC=$?
check "F: kill refuses review's live turn" eval '[ "$RC" != 0 ] && grep -q "live turn" "$WORK/kill-review.out" && [ "$(stub_pid review)" = "$R_PID" ]'
"$MUX" kill test >"$WORK/kill-test.out" 2>&1; RC=$?
check "F: kill relaunches the frozen test without --force" eval '[ "$RC" = 0 ] && grep -q "Killed test" "$WORK/kill-test.out"'
check "F: a new claude-stub in test's pane" wait_for 20 stub_new test "$T_PID"
check "F: the kill is a manual lifecycle row" eval '"$MUX" lifecycle show "$SESSION" --source manual --event agent-kill 2>/dev/null | grep -q "test"'
check "F: test's listener is back" wait_for 20 listener_alive test

# ── G: the hook guard's warning ──────────────────────────────────
echo "-- G: hook guard on a blocking foreground command"
EV='{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"gh pr checks 294 --watch"}}'
G_OUT=$(printf '%s' "$EV" | AGENT_ROLE=commit BUS_ROLE=commit MUXCODE_COMMIT_CLI=claude "$MUX" hook guard 2>&1); RC=$?
check "G: commit's pane draws the warning, naming the watch agent" eval 'printf "%s" "$G_OUT" | jq -e ".hookSpecificOutput.additionalContext | test(\"not blocked\") and test(\"muxcode send watch watch\")"'
check "G: the warning decides nothing — the call still runs" \
  eval '[ "$RC" = 0 ] && printf "%s" "$G_OUT" | jq -e "(.hookSpecificOutput.permissionDecision == null) and (.decision == null)"'
check "G: a guard-warned row names the command" has_row guard-warned "commit: Bash .*gh pr checks 294 --watch"
SECRET=abcdefgh12345678
SEV='{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"TOKEN='$SECRET' gh pr checks 295 --watch"}}'
S_OUT=$(printf '%s' "$SEV" | AGENT_ROLE=commit BUS_ROLE=commit MUXCODE_COMMIT_CLI=claude "$MUX" hook guard 2>&1)
check "G: an unquoted credential is scrubbed from the warning" \
  eval 'printf "%s" "$S_OUT" | grep -q "gh pr checks 295" && ! printf "%s" "$S_OUT" | grep -q "$SECRET"'
check "G: and from the guard-warned row" \
  eval 'has_row guard-warned "gh pr checks 295" && ! grep -q "$SECRET" "$WORK/lifecycle/$SESSION.log"'
W_OUT=$(printf '%s' "$EV" | AGENT_ROLE=watch BUS_ROLE=watch MUXCODE_WATCH_CLI=claude "$MUX" hook guard 2>&1)
check "G: control — silent in the watch agent's pane" eval '[ -z "$W_OUT" ]'
BG='{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"gh pr checks 294 --watch","run_in_background":true}}'
BG_OUT=$(printf '%s' "$BG" | AGENT_ROLE=commit BUS_ROLE=commit MUXCODE_COMMIT_CLI=claude "$MUX" hook guard 2>&1)
check "G: control — silent for the same call in the background" eval '[ -z "$BG_OUT" ]'

# ── H: MUX-270 — a frozen-looking agent waiting on its own background work ─
echo "-- H: deploy waits on a live background shell (MUX-270), live-work alert ceiling 20 s"
start_daemon 12 20
check "H: daemon restarted with a 20 s live-work alert ceiling" kill -0 "$DPID"
printf -- '---\ndescription: infra-deployer\n---\nStand-in.\n' >"$WORK/install/agents/infra-deployer.md"
ROLES="$ROLES deploy"
HWORK="$WORK/hwork.sh"
printf 'while [ ! -e %s ]; do sleep 0.5; done\n' "$WORK/hwork.stop" >"$HWORK"
tmux new-window -t "$SESSION" -n deploy -c "$WORK/project" "$SH"
tmux split-window -h -t "$SESSION:deploy" -c "$WORK/project" "$SH"
sleep 1
type_in deploy "$(pane_env deploy); export MUXCODE_DEPLOY_CLI=claude CLAUDE_STUB_SNAPSHOT_SHELLS=1 CLAUDE_STUB_WORK_FILE=$WORK/work-deploy"
type_in deploy "muxcode agent launch deploy"
check "H: deploy: claude-stub up, Bash calls in Claude's snapshot-shell shape" wait_for 20 stub_new deploy
check "H: deploy: inbox listener running" wait_for 20 listener_alive deploy
work_alive() { pgrep -f "$HWORK" >/dev/null; }
echo "bash $HWORK" >"$WORK/work-deploy"
check "H: a background shell is running under deploy's claude" wait_for 10 work_alive
H_PID=$(stub_pid deploy)
freeze deploy 1
check "H: deploy froze with its background shell still running" wait_for 10 eval 'frozen deploy && work_alive'
H_ID=$(send deploy "frz-H request answered by the background work")
check "H: a request is owed by the frozen deploy" unread deploy "$H_ID"
sleep 30
check "H: held off past twice the threshold — not detected, the same process" \
  eval '! has_row frozen-agent-detected "^deploy: " && [ "$(stub_pid deploy)" = "$H_PID" ]'
check "H: no restart spent and no kill while the work lives" eval '! has_row agent-killed "^deploy: " && ! has_row frozen-agent-restarted "^deploy"'
check "H: the background child survived the hold" work_alive
check "H: one frozen-agent-held row for the episode, naming the work" \
  eval '[ "$(nrows frozen-agent-held "^deploy: ")" = 1 ] && rows frozen-agent-held | grep "^deploy: " | grep -q "shell pid"'
check "H: past the ceiling, edit holds one agent-live-work-long alert" wait_for 15 eval '[ "$(live_alerts)" = 1 ]'
check "H: the alert killed nothing — the same process, its child alive, one row" \
  eval '[ "$(stub_pid deploy)" = "$H_PID" ] && work_alive && [ "$(nrows frozen-agent-held "^deploy: ")" = 1 ]'
touch "$WORK/hwork.stop"
check "H: the background work ended" wait_for 10 eval '! work_alive'
if wait_for 45 has_row frozen-agent-detected "^deploy: "; then ok "H: once the work ends, the static pane is a freeze again"; else fail "H: detected after the work ended"; dump; fi
check "H: the detection names the owed request" eval 'rows frozen-agent-detected | grep "^deploy: " | grep -q "$H_ID"'
check "H: deploy killed and relaunched resume-first" wait_for 25 stub_new deploy "$H_PID"

# muxcode:control listener-only — a listener is not work, so a frozen agent holding only one is recovered
echo "-- H: negative control: a listener-shaped shell is not live work"
wait_for 20 listener_alive deploy
H2_PID=$(stub_pid deploy)
echo "$MUX inbox --role analyze --poll --loop" >"$WORK/work-deploy"
listener_shell() { pgrep -f "$MUX inbox --role analyze --poll --loop" >/dev/null; }
check "H: a listener-shaped shell is running under deploy's claude" wait_for 10 listener_shell
freeze deploy 1
check "H: deploy froze holding only listener-shaped shells" wait_for 10 eval 'frozen deploy && listener_shell'
H2_ID=$(send deploy "frz-H2 request held by a frozen deploy with only a listener")
if wait_for 45 rows_ge frozen-agent-detected "^deploy: " 2; then ok "H: control — the listener-only freeze is detected"; else fail "H: control — listener-only freeze detected"; dump; fi
check "H: control — recovered: a new claude-stub replaced it" wait_for 25 stub_new deploy "$H2_PID"

echo "=== $PASS passed, $FAIL failed ==="
FLOOR=84
[ "$PASS" -ge "$FLOOR" ] || { echo "FAIL: coverage floor not met ($PASS < $FLOOR)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
