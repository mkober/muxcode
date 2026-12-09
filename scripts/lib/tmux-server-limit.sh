#!/usr/bin/env bash
# Sourced by build.sh and install.sh. A tmux server keeps the open-file limit
# it started with (MUX-254). muxcode raises its own limit before starting one,
# but a server started earlier — from a macOS shell at 256 — stays low until it
# is restarted. A build or install warns about it, and restarts it only when
# the user opts in with MUXCODE_RESTART_TMUX=1.
#
# Every function here is safe under a caller's `set -euo pipefail`: failures
# are handled in place, never left to abort the build or install.
#
# Every tmux call runs under one wall-clock deadline (tmux_deadline_start), so
# a wedged server cannot hang a build or install: macOS has no timeout(1), and
# a tmux client blocks for as long as its server does not answer.

TMUX_SERVER_FILES_MIN=1024
case "${MUXCODE_TMUX_RESTART_TIMEOUT:-}" in
  '' | 0* | *[!0-9]*) TMUX_RESTART_TIMEOUT_SECS=10 ;;
  *) TMUX_RESTART_TIMEOUT_SECS=$MUXCODE_TMUX_RESTART_TIMEOUT ;;
esac
TMUX_TIMED_OUT=124

# tmux_deadline_start opens the shared deadline, TMUX_RESTART_TIMEOUT_SECS
# from now, in bash's whole-second SECONDS clock.
tmux_deadline_start() {
  _tmux_deadline=$((SECONDS + TMUX_RESTART_TIMEOUT_SECS))
}

# tmux_bounded CMD... runs CMD, killing it at the shared deadline (opening one
# if none is open), and prints its stdout once it has finished. Returns CMD's
# status, or TMUX_TIMED_OUT. CMD's stderr is discarded; callers redirect
# tmux_bounded's own, where the shell reports the killed job.
#
# CMD's stdout is a temp file, never the caller's pipe: a tmux client passes
# its stdout fd to the server over the socket, and a wedged server holds that
# fd unread after the client is killed — a $(...) reading the pipe would then
# wait for EOF forever (found by test-tmux-server-restart.sh section J).
tmux_bounded() {
  local pid out rc=0
  [ -n "${_tmux_deadline:-}" ] || tmux_deadline_start
  [ "$SECONDS" -lt "$_tmux_deadline" ] || return "$TMUX_TIMED_OUT"
  out=$(mktemp /tmp/muxcode-tmux-out.XXXXXX) || return 1
  "$@" >"$out" 2>/dev/null </dev/null &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$SECONDS" -ge "$_tmux_deadline" ]; then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      rm -f "$out"
      return "$TMUX_TIMED_OUT"
    fi
    sleep 0.1
  done
  wait "$pid" || rc=$?
  cat "$out" 2>/dev/null || true
  rm -f "$out"
  return "$rc"
}

# tmux_server_pid prints the running default tmux server's pid, or nothing.
# Returns TMUX_TIMED_OUT when the server did not answer by the deadline.
tmux_server_pid() {
  local out rc=0
  out=$(tmux_bounded tmux list-sessions -F '#{pid}' 2>/dev/null) || rc=$?
  [ "$rc" != "$TMUX_TIMED_OUT" ] || return "$TMUX_TIMED_OUT"
  out=${out%%$'\n'*}
  case "$out" in
    '' | *[!0-9]*) ;;
    *) printf '%s' "$out" ;;
  esac
}

# tmux_server_files_limit prints the running default tmux server's soft
# open-file limit, or nothing when no server answers; TMUX_TIMED_OUT as
# tmux_server_pid. The probe file lives in a fresh mktemp directory under
# /tmp, never $TMPDIR: its path is spliced into a command the server's shell
# runs, so it must be one this function chose.
tmux_server_files_limit() {
  local d pid limit="" rc=0
  command -v tmux >/dev/null 2>&1 || return 0
  pid=$(tmux_server_pid) || return "$TMUX_TIMED_OUT"
  [ -n "$pid" ] || return 0
  d=$(mktemp -d /tmp/muxcode-tmux-limit.XXXXXX) || return 0
  case "$d" in
    *[!A-Za-z0-9/._-]*) rm -rf "$d"; return 0 ;;
  esac
  tmux_bounded tmux run-shell "ulimit -Sn > $d/limit" >/dev/null 2>&1 || rc=$?
  if [ "$rc" = 0 ]; then
    limit=$(cat "$d/limit" 2>/dev/null) || limit=""
  fi
  rm -rf "$d"
  [ "$rc" != "$TMUX_TIMED_OUT" ] || return "$TMUX_TIMED_OUT"
  printf '%s' "$limit"
}

# tmux_session_names prints the default server's session names on one line;
# TMUX_TIMED_OUT as tmux_server_pid.
tmux_session_names() {
  local out rc=0
  out=$(tmux_bounded tmux list-sessions -F '#{session_name}' 2>/dev/null) || rc=$?
  [ "$rc" != "$TMUX_TIMED_OUT" ] || return "$TMUX_TIMED_OUT"
  printf '%s' "$out" | tr '\n' ' ' | sed 's/ $//'
}

# kill_tmux_server PID signals PID, only if it is still the default server's
# pid, then waits for that server to go until the shared deadline. Returns 0
# when it is gone — no server, or a replacement with another pid — 1 when
# nothing was signalled (pid changed, kill failed, or
# the pre-signal check timed out), 2 when it was signalled but not confirmed
# gone. `tmux kill-server` is not used: config/tmux.conf aliases it to a
# confirm-before prompt, which fails "no current client" when nothing is
# attached.
kill_tmux_server() {
  local now rc
  [ -n "${_tmux_deadline:-}" ] || tmux_deadline_start
  now=$(tmux_server_pid) || return 1
  [ "$now" = "$1" ] || return 1
  kill -TERM "$1" 2>/dev/null || return 1
  while :; do
    rc=0
    now=$(tmux_server_pid) || rc=$?
    [ "$rc" = "$TMUX_TIMED_OUT" ] && return 2
    [ "$now" = "$1" ] || return 0
    [ "$SECONDS" -lt "$_tmux_deadline" ] || return 2
    sleep 0.2
  done
}

# restart_low_limit_tmux_server checks the default tmux server's open-file
# limit and, when it is below TMUX_SERVER_FILES_MIN, warns — naming the
# sessions a restart would end — or, with MUXCODE_RESTART_TMUX=1, stops the
# server so the next muxcode launch starts one with the raised limit. Prints
# what it found or did; always returns 0.
#
# The restart is opt-in because it ends every session on the server, including
# ones attached from other terminals. Even opted in, it never stops the server
# from inside tmux ($TMUX set): the build agent runs build.sh in a session
# pane, and a stop there ends every agent mid-build.
#
# The server's pid is read before the limit probe and must be unchanged at the
# signal — a replacement server on the same socket is never signalled. When
# this shell's hard limit is below the minimum too, a new server would be just
# as low, so nothing is said or done. Sandboxed builds
# (MUXCODE_SKIP_DAEMON_UPGRADE=1) and callers that run the check themselves
# (MUXCODE_SKIP_TMUX_RESTART=1) skip it: test-install.sh runs install.sh under
# `env -i`, which clears $TMUX while the user's real server stays reachable.
restart_low_limit_tmux_server() {
  local pid limit hard sessions rc=0 timed_out
  if [ "${MUXCODE_SKIP_TMUX_RESTART:-}" = 1 ] || [ "${MUXCODE_SKIP_DAEMON_UPGRADE:-}" = 1 ]; then
    return 0
  fi
  command -v tmux >/dev/null 2>&1 || return 0
  tmux_deadline_start
  timed_out="Warning: the tmux server did not answer within ${TMUX_RESTART_TIMEOUT_SECS}s — skipped its open-file limit check"
  pid=$(tmux_server_pid) || { echo "$timed_out" >&2; return 0; }
  [ -n "$pid" ] || return 0
  limit=$(tmux_server_files_limit) || { echo "$timed_out" >&2; return 0; }
  case "$limit" in
    '' | unlimited | *[!0-9]*) return 0 ;;
  esac
  if [ "$limit" -ge "$TMUX_SERVER_FILES_MIN" ]; then
    return 0
  fi
  hard=$(ulimit -Hn 2>/dev/null) || hard=""
  if [ "$hard" != unlimited ] && { [ -z "$hard" ] || [ "$hard" -lt "$TMUX_SERVER_FILES_MIN" ]; }; then
    return 0
  fi
  sessions=$(tmux_session_names) || { echo "$timed_out" >&2; return 0; }
  echo "Warning: the tmux server's open-file limit is $limit (below $TMUX_SERVER_FILES_MIN) — new panes fail once it runs out" >&2
  if [ "${MUXCODE_RESTART_TMUX:-}" != 1 ]; then
    echo "  Restarting it ends every session on it: $sessions" >&2
    echo "  To restart it, re-run from a terminal outside tmux with MUXCODE_RESTART_TMUX=1, then relaunch with muxcode" >&2
    return 0
  fi
  if [ -n "${TMUX:-}" ]; then
    echo "  Not restarting it from inside tmux, even with MUXCODE_RESTART_TMUX=1 — re-run from a terminal outside tmux" >&2
    return 0
  fi
  kill_tmux_server "$pid" || rc=$?
  case "$rc" in
    0)
      echo "Stopped the tmux server (MUXCODE_RESTART_TMUX=1); sessions ended: $sessions"
      echo "  Relaunch with muxcode — the server it starts gets the raised limit"
      ;;
    2)
      echo "Warning: signalled the tmux server but it was still running after ${TMUX_RESTART_TIMEOUT_SECS}s — shutdown unconfirmed" >&2
      ;;
    *)
      echo "Warning: did not stop the tmux server — it changed or stopped answering before the signal" >&2
      ;;
  esac
  return 0
}
