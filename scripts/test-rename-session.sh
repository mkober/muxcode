#!/usr/bin/env bash
# Integration test for MUX-231 — a `tmux rename-session` of a live muxcode
# session is detected, reported and survived.
#
# Hermetic: muxcode built from the tree, scratch HOME, state, lifecycle log and
# config, a private tmux server (scripts/lib/private-tmux.sh). A real daemon,
# monitor and `inbox --poll --loop` listener (role test) run for the session;
# the build window's agent pane (.1, where muxcode targets) is a stub agent, run
# under scripts/lib/agent-standin.py so the pane's foreground is not a shell
# (MUX-262), that draws a `❯` prompt and, on every wake-up typed into it, consumes its inbox
# into a log — so delivery is checked per message, not by pane bytes. upgrade-daemons is
# always scoped with --session: unscoped, it judges every daemon on the machine
# against this private server (found by MUX-231 Phase 1).
#
# Sections: (A) positive control — before any rename a request to build reaches
# its pane; (B) rename to a name with no prefix relation: the daemon, monitor
# and listener all outlive two checks, one session-renamed row names both
# names, edit holds one alert with the remedy, a send is accepted with a note
# naming the rename while nothing reaches the pane, deliver names the rename,
# and upgrade-daemons plans no orphan kill; (B2) the daemon restarted while
# renamed repeats neither the row nor the alert; (C) renamed back, as seen by
# that restarted daemon — a session-renamed-back row, and the very request
# queued meanwhile is consumed by the woken stub, with a never-sent control;
# (D) a listener for a closed session whose name prefixes a live one exits —
# the exact-match check; (E) negative control — kill-session ends the monitor
# and the listener within their usual interval; (F) control — a build from a
# copy of the tree whose CheckSession is bare-name has-session again, run on a
# second session, loses its monitor (session-gone) and listener (rc 0,
# silently) on a rename, writes no session-renamed row, reaches no pane with a
# send, and upgrade-daemons plans an orphan kill. A coverage floor keeps a
# skipped section from reading as green. Requires go, tmux, jq, lsof.
set -uo pipefail

PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@"; then ok "$label"; else fail "$label"; fi; }
for t in go tmux jq lsof; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/rename-session-XXXXXX)
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
mkdir -p "$WORK/bin" "$WORK/home" "$WORK/lifecycle"
unset AGENT_ROLE BUS_ROLE BUS_SESSION MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_CONSUMER_GUARD
# The daemon's reaper (MUX-184) would end the monitor and listener on a closure
# itself; off, so section E measures their own checks. Rename detection is not
# under it.
export MUXCODE_ORPHAN_REAP=0
GOCACHE="$(go env GOCACHE)"; GOMODCACHE="$(go env GOMODCACHE)"; export GOCACHE GOMODCACHE
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/empty-config" BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem"
export MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_BUILD_CLI=claude MUXCODE_TEST_CLI=claude
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_CONTROL_PANE_DISABLE=1
export MUXCODE_AGENT_HEALTH_CHECK_SECS=86400 MUXCODE_AUTO_RESUME_DISABLE=1 MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1
export PATH="$WORK/bin:$PATH"
: >"$WORK/empty-config"
MUX="$WORK/bin/muxcode"
cleanup() {
  local p
  for p in $(pgrep -f "$WORK/" 2>/dev/null); do kill -9 "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

alive()    { kill -0 "$1" 2>/dev/null; }
gone()     { ! kill -0 "$1" 2>/dev/null; }
holder()   { lsof -t "$1" 2>/dev/null | head -1; }
rows()     { jq -r --arg e "$2" 'select(.event == $e) | .detail' "$WORK/lifecycle/$1.log" 2>/dev/null; }
nrows()    { local n; n=$(rows "$1" "$2" | grep -c .); echo "${n:-0}"; }
wait_for() { local n=$(($1 * 4)) i; shift; for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done; return 1; }
pane_bytes() { wc -c <"$WORK/build-pane.log" 2>/dev/null | tr -d ' ' || echo 0; }
grew_past() { [ "$(pane_bytes)" -gt "$1" ]; }
# delivered PAYLOAD — the build stub consumed a message carrying PAYLOAD from
# its inbox on a wake-up; the stub reads its whole inbox each time it is woken.
delivered() { grep -qF -- "$1" "$WORK/build-inbox.log" 2>/dev/null; }
queued() { BUS_SESSION="$S" AGENT_ROLE=build "$MUX" inbox --role build --peek 2>/dev/null | grep -qF -- "$1"; }
listener_of() { local f; f=$(ls "$("$MUX" bus-dir "$1")/lock/owners/" 2>/dev/null | grep "^listener\.$2\." | head -1); f=${f%.owner}; echo "${f##*.}"; }
edit_alerts() { BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "session-renamed" || true; }

echo "=== MUX-231 rename-session ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -3 "$WORK/build.log")"; exit 1; }

S=rnm$$; R=other$$
tmux new-session -d -s "host-$$" -n host
tmux set-option -g default-command "/bin/bash --noprofile --norc"
tmux new-session -d -s "$S" -n edit
tmux new-window -t "$S" -n build
cat >"$WORK/build-stub.sh" <<STUB
#!/bin/bash
# A stand-in build agent: on every line typed into it (a wake-up), it logs the
# line and consumes its inbox, the way a woken agent reads its messages.
printf '❯ '
while IFS= read -r line; do
  printf '%s\n' "\$line" >>'$WORK/build-pane.log'
  BUS_SESSION='$S' AGENT_ROLE=build '$MUX' inbox >>'$WORK/build-inbox.log' 2>&1
  printf '❯ '
done
STUB
chmod +x "$WORK/build-stub.sh"
: >"$WORK/build-pane.log"; : >"$WORK/build-inbox.log"
tmux split-window -t "$S:build" -c "$WORK" "exec python3 '$REPO/scripts/lib/agent-standin.py' run '$WORK/build-stub.sh'"
B=$("$MUX" bus-dir "$S"); BUS_SESSION="$S" "$MUX" init --memory-dir "$WORK/memory" >/dev/null 2>&1
( cd "$WORK" && exec "$MUX" watch "$S" --poll 1 --debounce 1 >"$WORK/daemon.log" 2>&1 & )
( cd "$WORK" && exec "$MUX" watch --monitor "$S" >"$WORK/monitor.log" 2>&1 & )
( AGENT_ROLE=test BUS_SESSION="$S" exec bash -c "'$MUX' inbox --poll --loop >'$WORK/listener.out' 2>&1; echo listener-exit-rc=\$? >>'$WORK/listener.out'; sleep 3600" >/dev/null 2>&1 & )
D=""; M=""; L=""
for i in $(seq 1 80); do
  D=$(holder "$B/lock/daemon.owner"); M=$(holder "$B/lock/monitor.owner"); L=$(listener_of "$S" test)
  [ -n "$D" ] && [ -n "$M" ] && [ -n "$L" ] && [ -s "$B/tmux.socket" ] && break
  sleep 0.25
done
[ -n "$D" ] && [ -n "$M" ] && [ -n "$L" ] && ok "session $S up: daemon $D, monitor $M, listener $L" \
  || { fail "the session's daemon, monitor or listener never started (d=$D m=$M l=$L)"; exit 1; }

# ── A: positive control ──────────────────────────────────────────
echo "-- A: before a rename, a request to build reaches its pane"
before=$(pane_bytes)
BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" send build build "before the rename" >"$WORK/send-a.out" 2>&1
check "A: the build pane was woken before the rename" wait_for 15 grew_past "$before"
check "A: the woken stub consumed the request, leaving build's inbox empty" eval 'wait_for 10 delivered "before the rename" && ! queued "before the rename"'

# ── B: rename ────────────────────────────────────────────────────
echo "-- B: rename $S -> $R (no prefix relation)"
tmux rename-session -t "$S" "$R"
check "B: one session-renamed row names both names" wait_for 20 eval '[ "$(nrows "$S" session-renamed)" = 1 ] && rows "$S" session-renamed | grep -qF "$S → $R"'
check "B: edit holds one session-renamed alert" wait_for 10 eval '[ "$(edit_alerts)" = 1 ]'
check "B: the alert names the remedy" eval 'BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -qF "tmux rename-session -t =$R $S"'
sleep 35
check "B: the monitor outlives two of its checks after the rename" alive "$M"
check "B: the listener outlives a check after the rename" alive "$L"
check "B: the daemon survives the rename" alive "$D"
check "B: no session-gone row for the renamed session" eval '[ "$(nrows "$S" session-gone)" = 0 ]'
check "B: still one session-renamed row and one alert — once per rename, not per poll" eval '[ "$(nrows "$S" session-renamed)" = 1 ] && [ "$(edit_alerts)" = 1 ]'

before=$(pane_bytes)
BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" send build rebuild "after the rename" >"$WORK/send-b.out" 2>"$WORK/send-b.err"; send_rc=$?
check "B: a send after the rename is accepted (exit 0)" [ "$send_rc" = 0 ]
check "B: the sender is told the session is renamed and how to rename it back" eval 'grep -qF "renamed to $R" "$WORK/send-b.err" && grep -qF "tmux rename-session -t =$R $S" "$WORK/send-b.err"'
sleep 10
check "B: nothing reaches the pane while renamed" [ "$(pane_bytes)" = "$before" ]
check "B: the request is queued in build's inbox, not delivered" eval 'queued "after the rename" && ! delivered "after the rename"'
BUS_SESSION="$S" AGENT_ROLE=edit "$MUX" deliver build --force >"$WORK/deliver.out" 2>&1
check "B: deliver names the rename and the remedy" eval 'grep -qF "renamed to \"$R\"" "$WORK/deliver.out" && grep -qF "rename-session" "$WORK/deliver.out"'
BUS_SESSION="$S" "$MUX" upgrade-daemons --dry-run --session "$S" >"$WORK/upgrade.out" 2>&1
check "B: upgrade-daemons plans no orphan kill for the renamed session" eval '! grep -q orphan "$WORK/upgrade.out" && grep -qF "$S" "$WORK/upgrade.out"'

# ── B2: the daemon restarted while the session is renamed ────────
echo "-- B2: restart the daemon while renamed (a crash, an upgrade-daemons re-exec)"
kill "$D" 2>/dev/null; wait_for 10 gone "$D"
( cd "$WORK" && exec "$MUX" watch "$S" --poll 1 --debounce 1 >"$WORK/daemon2.log" 2>&1 & )
D2=""; for i in $(seq 1 40); do D2=$(holder "$B/lock/daemon.owner"); [ -n "$D2" ] && [ "$D2" != "$D" ] && break; sleep 0.25; done
check "B2: a new daemon runs for the renamed session ($D2)" eval '[ -n "$D2" ] && [ "$D2" != "$D" ] && alive "$D2"'
D=$D2
sleep 25
check "B2: the restarted daemon repeats neither the session-renamed row nor the alert" eval '[ "$(nrows "$S" session-renamed)" = 1 ] && [ "$(edit_alerts)" = 1 ]'

# ── C: renamed back ──────────────────────────────────────────────
echo "-- C: rename $R -> $S (detected by the restarted daemon)"
tmux rename-session -t "$R" "$S"
check "C: a session-renamed-back row" wait_for 20 eval '[ "$(nrows "$S" session-renamed-back)" = 1 ]'
check "C: the request queued while renamed is delivered — the stub consumed that very message, with no agent restart" wait_for 30 delivered "after the rename"
check "C: control — a message never sent is not reported delivered, so the check above can fail" eval '! delivered "withheld-$$"'
check "C: the monitor and listener are still running" eval 'alive "$M" && alive "$L"'

# ── D: exact-name match ──────────────────────────────────────────
echo "-- D: a closed session whose name prefixes a live one"
tmux new-session -d -s "pfx$$-longname"
check "D: tmux itself still prefix-matches a bare has-session (the hazard)" tmux has-session -t "pfx$$"
BUS_SESSION="pfx$$" "$MUX" init --memory-dir "$WORK/memory-pfx" >/dev/null 2>&1
d_start=$(date +%s)
( AGENT_ROLE=build BUS_SESSION="pfx$$" exec bash -c "'$MUX' inbox --poll --loop >/dev/null 2>'$WORK/pfx.err'; echo \$? >'$WORK/pfx.rc'" & )
check "D: a listener for the closed pfx$$ exits within 45 s — read as gone, not as pfx$$-longname" wait_for 45 test -s "$WORK/pfx.rc"
d_secs=$(( $(date +%s) - d_start ))
check "D: it exits cleanly at its session check (rc $(cat "$WORK/pfx.rc" 2>/dev/null), after ${d_secs}s, stderr '$(head -c 120 "$WORK/pfx.err" 2>/dev/null)')" \
  eval '[ "$(cat "$WORK/pfx.rc" 2>/dev/null)" = 0 ] && [ ! -s "$WORK/pfx.err" ] && [ "$d_secs" -ge 20 ]'

# ── E: negative control — a real closure ─────────────────────────
echo "-- E: kill-session $S"
tmux kill-session -t "$S"
check "E: the monitor exits within 45 s of the session closing" wait_for 45 gone "$M"
check "E: the listener exits within 45 s of the session closing" wait_for 45 gone "$L"
check "E: the monitor's exit is a session-gone row" eval '[ "$(nrows "$S" session-gone)" -ge 1 ]'

# ── F: control — the helper reverted to bare-name has-session ────
echo "-- F: control — a build whose liveness helper asks tmux by bare name, as before MUX-231"
cp -R "$REPO/tools/muxcode" "$WORK/reverted"
LIV="$WORK/reverted/bus/session_liveness.go"
perl -0pi -e 's/(func CheckSession\(session string\) SessionLiveness \{\n)/$1\tif TmuxHasSession(session) {\n\t\treturn SessionLiveness{Present: true}\n\t}\n\treturn SessionLiveness{Gone: true}\n/; s/return "=" \+ session/return session/' "$LIV"
mkdir -p "$WORK/rvbin"
RMUX="$WORK/rvbin/muxcode" # named muxcode: upgrade-daemons discovers daemons by that argv
if grep -q 'return SessionLiveness{Gone: true}' "$LIV" && ! grep -q 'return "=" + session' "$LIV" \
  && (cd "$WORK/reverted" && go build -buildvcs=false -o "$RMUX" .) >"$WORK/reverted-build.log" 2>&1; then
  ok "F: built the reverted copy"
else
  fail "F: the reverted copy did not patch or build: $(tail -3 "$WORK/reverted-build.log" 2>/dev/null)"
fi
S2=rvt$$; R2=elsewhere$$
tmux new-session -d -s "$S2" -n edit
tmux new-window -t "$S2" -n build
cat >"$WORK/rv-stub.sh" <<STUB
#!/bin/bash
printf '❯ '
while IFS= read -r line; do
  printf '%s\n' "\$line" >>'$WORK/rv-pane.log'
  BUS_SESSION='$S2' AGENT_ROLE=build '$RMUX' inbox >>'$WORK/rv-inbox.log' 2>&1
  printf '❯ '
done
STUB
chmod +x "$WORK/rv-stub.sh"; : >"$WORK/rv-pane.log"; : >"$WORK/rv-inbox.log"
tmux split-window -t "$S2:build" -c "$WORK" "exec python3 '$REPO/scripts/lib/agent-standin.py' run '$WORK/rv-stub.sh'"
B2=$("$RMUX" bus-dir "$S2"); BUS_SESSION="$S2" "$RMUX" init --memory-dir "$WORK/memory-rv" >/dev/null 2>&1
( cd "$WORK" && exec "$RMUX" watch "$S2" --poll 1 --debounce 1 >"$WORK/rv-daemon.log" 2>&1 & )
( cd "$WORK" && exec "$RMUX" watch --monitor "$S2" >"$WORK/rv-monitor.log" 2>&1 & )
( AGENT_ROLE=test BUS_SESSION="$S2" exec bash -c "'$RMUX' inbox --poll --loop >/dev/null 2>'$WORK/rv-listener.err'; echo \$? >'$WORK/rv-listener.rc'" & )
RM=""; RL=""
for i in $(seq 1 80); do
  RM=$(holder "$B2/lock/monitor.owner"); RL=$(listener_of "$S2" test)
  [ -n "$RM" ] && [ -n "$RL" ] && [ -s "$B2/tmux.socket" ] && break
  sleep 0.25
done
rv_bytes() { wc -c <"$WORK/rv-pane.log" | tr -d ' '; }
BUS_SESSION="$S2" AGENT_ROLE=edit "$RMUX" send build build "rv before the rename" >/dev/null 2>&1
check "F: positive control — the reverted session is up and its stub consumes a request" eval '[ -n "$RM" ] && [ -n "$RL" ] && wait_for 15 grep -qF "rv before the rename" "$WORK/rv-inbox.log"'
tmux rename-session -t "$S2" "$R2"
check "F: the reverted monitor exits within 45 s of the rename" wait_for 45 gone "$RM"
check "F: its exit is a session-gone row naming the old name" eval 'rows "$S2" session-gone | grep -qF "$S2"'
check "F: the reverted listener exits within 45 s, rc 0, silently" eval 'wait_for 45 test -s "$WORK/rv-listener.rc" && [ "$(cat "$WORK/rv-listener.rc")" = 0 ] && [ ! -s "$WORK/rv-listener.err" ] && ! jq -r .event "$WORK/lifecycle/$S2.log" | grep -qiE "listener.*(exit|gone|stop)"'
check "F: no session-renamed row — the reverted build does not see the rename" eval '[ "$(nrows "$S2" session-renamed)" = 0 ]'
rvb=$(rv_bytes)
BUS_SESSION="$S2" AGENT_ROLE=edit "$RMUX" send build rebuild "rv after the rename" >"$WORK/rv-send.out" 2>&1; rv_send_rc=$?
check "F: the send after the rename succeeds and is queued in build's inbox (rc $rv_send_rc)" \
  eval '[ "$rv_send_rc" = 0 ] && BUS_SESSION="$S2" AGENT_ROLE=build "$RMUX" inbox --role build --peek 2>/dev/null | grep -qF "rv after the rename"'
sleep 10
check "F: after the rename that queued send reaches no pane — the wake-up is skipped" eval '[ "$(rv_bytes)" = "$rvb" ] && ! grep -qF "rv after the rename" "$WORK/rv-inbox.log"'
BUS_SESSION="$S2" "$RMUX" upgrade-daemons --dry-run --session "$S2" >"$WORK/rv-upgrade.out" 2>&1
if grep -q "orphan" "$WORK/rv-upgrade.out"; then
  ok "F: upgrade-daemons --dry-run --session plans an orphan kill for the renamed session"
else
  fail "F: upgrade-daemons --dry-run --session plans an orphan kill for the renamed session — it printed: $(head -5 "$WORK/rv-upgrade.out" | tr '\n' '|')"
fi

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 39 ] || { echo "FAIL: coverage floor not met ($PASS < 39)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
