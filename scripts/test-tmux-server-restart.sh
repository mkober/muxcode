#!/usr/bin/env bash
# Integration test for scripts/lib/tmux-server-limit.sh — build.sh and
# install.sh warn about a tmux server whose open-file limit is low (MUX-254),
# and restart it only when MUXCODE_RESTART_TMUX=1 opts in, only from outside
# tmux, and never past a wall-clock deadline.
#
# Hermetic: every section runs on a private tmux server (private-tmux.sh)
# started under `ulimit -S -n 256`, the default of a macOS shell, with
# config/tmux.conf's kill-server alias set, so a bare `tmux kill-server`
# would fail exactly as it does on a user's server.
#
# Sections:
#   A  low limit, no opt-in → it survives; the warning names the limit, the
#      sessions a restart would end, and MUXCODE_RESTART_TMUX=1
#   B  low limit, opted in, outside tmux → the server is stopped and the
#      sessions named
#   C  low limit, opted in, inside tmux ($TMUX names the server) → it survives
#   D  negative control — a server at 4096, opted in, 2 s deadline → it
#      survives and nothing is printed (no false timeout either)
#   E  low limit, opted in, MUXCODE_SKIP_DAEMON_UPGRADE=1 → survives
#   F  low limit, opted in, MUXCODE_SKIP_TMUX_RESTART=1 → survives
#   G  low limit, opted in, this shell's hard limit below the minimum → survives
#   H  kill_tmux_server refuses a pid that is not the server's
#   I  no server, under the caller's set -euo pipefail → a silent skip
#   J  a wedged (SIGSTOPped) server, opted in, 2 s deadline → returns within
#      the deadline, reports the timeout, never signals it
#   K  a pid that ignores SIGTERM → kill_tmux_server reports the shutdown
#      unconfirmed at the deadline instead of waiting on it
#   L  an invalid MUXCODE_TMUX_RESTART_TIMEOUT under set -euo pipefail → the
#      10 s default, not an aborted build
#   M  a replacement server with another pid → the old one counts as gone at
#      once, not "unconfirmed" at the deadline
# A coverage floor keeps a skipped section from reporting green.
set -uo pipefail

REPO_DIR="$(cd "$(dirname "$0")/.." && pwd)"
LIB="$REPO_DIR/scripts/lib/tmux-server-limit.sh"
PASS=0
FAIL=0
ok() { echo "  ok    $*"; PASS=$((PASS + 1)); }
bad() { echo "  FAIL  $*"; FAIL=$((FAIL + 1)); }

command -v tmux >/dev/null 2>&1 || { echo "SKIP: tmux not installed"; exit 2; }

WORK="$(mktemp -d /tmp/mxr.XXXXXX)"
. "$REPO_DIR/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
STOPPED_PID=""
IGNORER_PID=""
cleanup() {
  [ -z "$STOPPED_PID" ] || kill -CONT "$STOPPED_PID" 2>/dev/null
  [ -z "$IGNORER_PID" ] || kill -KILL "$IGNORER_PID" 2>/dev/null
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

. "$LIB"

if [ "$(ulimit -Hn)" != unlimited ] && [ "$(ulimit -Hn)" -lt 4096 ]; then
  echo "SKIP: hard open-file limit $(ulimit -Hn) is below 4096"
  exit 2
fi

# start_server LIMIT — a private server under soft limit LIMIT, one session,
# with config/tmux.conf's kill-server alias.
start_server() {
  private_tmux_kill
  ( ulimit -S -n "$1" && tmux -f /dev/null new-session -d -s "mux254-$1" -x 80 -y 24 'sleep 99999' ) \
    || { echo "SKIP: could not start a private tmux server under ulimit -S -n $1"; exit 2; }
  tmux set -s 'command-alias[0]' 'kill-server=confirm-before -p "Kill the tmux server? (y/n)" "run-shell \"kill #{pid}\""'
}

server_up() { tmux list-sessions >/dev/null 2>&1; }

# run_fresh ENV... — restart_low_limit_tmux_server in a new bash with ENV set,
# so settings read when the library is sourced (the deadline) take effect.
run_fresh() {
  env "$@" bash -c '. "$1"; restart_low_limit_tmux_server' _ "$LIB" 2>&1
}

echo "=== MUX-254: build/install warn about, and opt-in restart, a low-limit tmux server ==="

echo "-- A: low limit, no opt-in"
start_server 256
[ "$(tmux_server_files_limit)" = 256 ] && ok "A: the server's limit reads 256" || bad "A: limit read as '$(tmux_server_files_limit)'"
out=$(restart_low_limit_tmux_server 2>&1)
server_up && ok "A: the server survives without MUXCODE_RESTART_TMUX=1" || bad "A: stopped without opt-in"
case "$out" in *"limit is 256"*"mux254-256"*"MUXCODE_RESTART_TMUX=1"*) ok "A: the warning names the limit, the session and the opt-in" ;; *) bad "A: output: $out" ;; esac

echo "-- B: low limit, opted in, outside tmux"
out=$(MUXCODE_RESTART_TMUX=1 restart_low_limit_tmux_server 2>&1)
server_up && bad "B: server still running: $out" || ok "B: the server was stopped"
case "$out" in *"Stopped the tmux server"*"mux254-256"*) ok "B: output names the session ended" ;; *) bad "B: output: $out" ;; esac

echo "-- C: low limit, opted in, inside tmux"
start_server 256
out=$(MUXCODE_RESTART_TMUX=1 TMUX="$PRIVATE_TMUX_SOCK,1,0" restart_low_limit_tmux_server 2>&1)
server_up && ok "C: the server survives" || bad "C: the server was stopped from inside tmux"
case "$out" in *"limit is 256"*"Not restarting it from inside tmux"*) ok "C: the warning carries the limit" ;; *) bad "C: output: $out" ;; esac

echo "-- D: negative control, a server at 4096"
start_server 4096
out=$(run_fresh MUXCODE_RESTART_TMUX=1 MUXCODE_TMUX_RESTART_TIMEOUT=2)
server_up && ok "D: the server survives" || bad "D: a 4096 server was stopped"
[ -z "$out" ] && ok "D: nothing printed — no false timeout at 2 s" || bad "D: output: $out"

echo "-- E: sandboxed build"
start_server 256
out=$(MUXCODE_RESTART_TMUX=1 MUXCODE_SKIP_DAEMON_UPGRADE=1 restart_low_limit_tmux_server 2>&1)
server_up && ok "E: the server survives MUXCODE_SKIP_DAEMON_UPGRADE=1" || bad "E: stopped under the sandbox flag"

echo "-- F: install.sh's own build"
out=$(MUXCODE_RESTART_TMUX=1 MUXCODE_SKIP_TMUX_RESTART=1 restart_low_limit_tmux_server 2>&1)
server_up && ok "F: the server survives MUXCODE_SKIP_TMUX_RESTART=1" || bad "F: stopped under the skip flag"

echo "-- G: this shell's hard limit is low too"
out=$( { ulimit -S -n 256 && ulimit -H -n 512; } 2>/dev/null || exit 3; MUXCODE_RESTART_TMUX=1 restart_low_limit_tmux_server 2>&1 )
rc=$?
if [ "$rc" = 3 ]; then
  bad "G: could not lower the hard limit in a subshell"
else
  server_up && ok "G: the server survives — a new one would be just as low" || bad "G: stopped with a low hard limit"
fi

echo "-- H: a pid that is no longer the server's is never signalled"
kill_tmux_server 1 && bad "H: kill reported success for a stale pid" || ok "H: a stale pid is refused"
server_up && ok "H: the server survives" || bad "H: the server was stopped through a stale pid"

echo "-- I: no server, under the caller's set -euo pipefail"
private_tmux_kill
out=$(bash -c 'set -euo pipefail; . "$1"; restart_low_limit_tmux_server; echo survived' _ "$LIB" 2>&1)
[ "$out" = survived ] && ok "I: no server is a silent skip under errexit" || bad "I: output: $out"

echo "-- J: a wedged server, opted in, 2 s deadline"
start_server 256
STOPPED_PID=$(tmux list-sessions -F '#{pid}' | head -1)
kill -STOP "$STOPPED_PID"
t0=$SECONDS
out=$(run_fresh MUXCODE_RESTART_TMUX=1 MUXCODE_TMUX_RESTART_TIMEOUT=2)
elapsed=$((SECONDS - t0))
kill -CONT "$STOPPED_PID"
STOPPED_PID=""
[ "$elapsed" -le 5 ] && ok "J: returned in ${elapsed}s against a 2 s deadline" || bad "J: took ${elapsed}s"
case "$out" in *"did not answer within 2s"*) ok "J: the timeout is reported" ;; *) bad "J: output: $out" ;; esac
server_up && ok "J: the wedged server was never signalled" || bad "J: the wedged server was stopped"

echo "-- K: signalled, but still running at the deadline"
( trap '' TERM; exec sleep 999 ) &
IGNORER_PID=$!
t0=$SECONDS
out=$(PID="$IGNORER_PID" MUXCODE_TMUX_RESTART_TIMEOUT=2 bash -c 'tmux() { echo "$PID"; }; . "$1"; kill_tmux_server "$PID"; echo "rc=$?"' _ "$LIB" 2>&1)
elapsed=$((SECONDS - t0))
[ "$out" = "rc=2" ] && ok "K: kill_tmux_server reports the shutdown unconfirmed" || bad "K: output: $out"
[ "$elapsed" -le 5 ] && kill -0 "$IGNORER_PID" 2>/dev/null \
  && ok "K: gave up in ${elapsed}s with the process still running" || bad "K: took ${elapsed}s, or the process died"
{ kill -KILL "$IGNORER_PID"; wait "$IGNORER_PID"; } 2>/dev/null
IGNORER_PID=""

echo "-- L: an invalid MUXCODE_TMUX_RESTART_TIMEOUT, under the caller's set -euo pipefail"
private_tmux_kill
out=$(MUXCODE_TMUX_RESTART_TIMEOUT=08 bash -c 'set -euo pipefail; . "$1"; restart_low_limit_tmux_server; echo "survived $TMUX_RESTART_TIMEOUT_SECS"' _ "$LIB" 2>&1)
[ "$out" = "survived 10" ] && ok "L: falls back to 10 s instead of aborting" || bad "L: output: $out"

echo "-- M: a replacement server appears once the old one is gone"
t0=$SECONDS
out=$(MUXCODE_TMUX_RESTART_TIMEOUT=3 bash -c '
  sleep 999 & PID=$!
  tmux() { if kill -0 "$PID" 2>/dev/null; then echo "$PID"; else echo 99999; fi; }
  . "$1"; kill_tmux_server "$PID"; echo "rc=$?"' _ "$LIB" 2>&1)
elapsed=$((SECONDS - t0))
case "$out" in *rc=0) rc0=1 ;; *) rc0=0 ;; esac
[ "$rc0" = 1 ] && [ "$elapsed" -lt 3 ] \
  && ok "M: the replacement pid confirms the shutdown in ${elapsed}s" || bad "M: ${elapsed}s, output: $out"

FLOOR=22
echo
echo "passed $PASS, failed $FAIL (floor $FLOOR)"
[ "$FAIL" -eq 0 ] && [ "$PASS" -ge "$FLOOR" ] || exit 1
