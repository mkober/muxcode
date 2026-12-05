#!/usr/bin/env bash
# Integration test for MUX-254 — a tmux server out of file descriptors names
# the cause instead of failing spawns as a bare "exit status 1".
#
# Hermetic: muxcode built from THIS tree (MUXCODE_TMUX_FD_BIN overrides), one
# private tmux server started under `ulimit -n 96`, scratch HOME, bus,
# lifecycle log and config, a scratch daemon per section that needs one, and a
# stub agent that prints ❯ and idles. Phase 1 measured a 96-descriptor server:
# it survives exhaustion, first failing after about 85 windows (a 48 one
# wedges). Each section has its own session and bus, so a reused idle worker
# or an earlier episode cannot mask the case under test.
#
# Sections:
#   A  negative control — on a server below the threshold `spawn start`
#      starts a worker, a daemon's load check raises nothing, and diagnose
#      and session status show the load with no finding or warning
#   B  negative control — a spawn into a missing session fails with tmux's
#      "can't find session" text and opens no episode
#   C  the server filled to its limit, one window freed: `spawn start` fails
#      with tmux's "Too many open files" in its output and its
#      spawn-start-failed row, naming the ceiling; one tmux-exhausted row and
#      one alert to edit naming both remedies; diagnose is critical and
#      session status names the exhausted limit; a second failed spawn adds
#      neither
#   P  control — a build from a copy with Phase 2's helper reverted reports
#      "splitting window: exit status 1", the 2026-12-04 outcome
#   D  a graph spawn node at the limit fails once naming the cause, with no
#      graph-spawn-replaced or "completed before answering" row
#   E  below the limit and past the 85% threshold, a daemon raises the early
#      warning once, diagnose warns and session status shows the warning
#      line; its next check renews the episode silently
#   U  the user's own tmux server gained no session and no pane
# A coverage floor keeps a skipped section from reporting green.
# Requires go, tmux, jq, lsof (or /proc). ~2 minutes.
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # edit is never a live agent here; its inbox is read directly (MUX-145)

PASS=0
FAIL=0
for t in tmux go jq; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done
[ -d /proc/self/fd ] || command -v lsof >/dev/null 2>&1 || { echo "SKIP: lsof or /proc is required"; exit 2; }

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/tfd-XXXXXX)
. "$REPO/scripts/lib/muxcode-bus-dir.sh"
. "$REPO/scripts/lib/muxcode-version.sh"
. "$REPO/scripts/lib/private-tmux.sh"
. "$REPO/scripts/lib/scratch-bin.sh"

# The caller's server, recorded before private_tmux_init unsets TMUX.
if [ -n "${TMUX:-}" ]; then
  USER_SOCK="${TMUX%%,*}"
else
  USER_SOCK="${TMUX_TMPDIR:-/tmp}/tmux-$(id -u)/default"
fi

unset AGENT_ROLE BUS_ROLE BUS_SESSION MUXCODE MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_TMUX_FILES_WARN_PCT
unset MUXCODE_SPAWN_MAX_WORKERS MUXCODE_SPAWN_IDLE_SECS
export HOME="$WORK/home"
export XDG_STATE_HOME="$WORK/home/.local/state"
export MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/config"
export BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/global-memory"
export MUXCODE_EDIT_CLI="$WORK/stub-agent"
export MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_DEDUP_WINDOW=0 MUXCODE_TMP_CLEANUP_THRESHOLD=0
export MUXCODE_STUCK_RELOAD_DISABLE=1 MUXCODE_PERMBLOCK_WATCHDOG_DISABLE=1 MUXCODE_FORCE_RESPOND_DISABLE=1
export MUXCODE_SESSION_REPO_DIR="$WORK/project"
mkdir -p "$WORK/bin" "$HOME/.config/muxcode/agents" "$WORK/lifecycle" "$WORK/project"
: >"$MUXCODE_CONFIG"
cd "$WORK/project" || exit 1

DPIDS=""
private_tmux_init "$WORK/tmux"
cleanup() {
  local p
  for p in $DPIDS; do kill "$p" 2>/dev/null; done
  private_tmux_kill
  cd / 2>/dev/null
  rm -rf "$WORK" 2>/dev/null
  true
}
trap cleanup EXIT

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
# check DESC CMD... — CMD runs in this shell, so `check DESC eval '...'` sees
# the script's functions.
check() { local desc=$1; shift; if "$@" >/dev/null 2>&1; then ok "$desc"; else fail "$desc"; fi; }
wait_until() { # SECS CMD... — true once CMD succeeds, polling every 0.5 s
  local i=0 n=$(($1 * 2))
  shift
  while [ "$i" -lt "$n" ]; do "$@" >/dev/null 2>&1 && return 0; sleep 0.5; i=$((i + 1)); done
  return 1
}

echo "=== MUX-254 a tmux server out of file descriptors names the cause ==="

# ── Builds ─────────────────────────────────────────────────────────
if [ -n "${MUXCODE_TMUX_FD_BIN:-}" ]; then
  cp "$MUXCODE_TMUX_FD_BIN" "$WORK/bin/muxcode-fix"
else
  (cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode-fix" .) \
    || { echo "SKIP: go build muxcode failed"; exit 2; }
fi
MUX="$WORK/bin/muxcode-fix"
require_muxcode_version "$MUX" v0.1.0 MUX-254 || exit 1
ok "muxcode under test built"

HELPER='return &TmuxError{Args: args, Stderr: strings.TrimSpace(stderr.String()), Err: err}'
mkdir -p "$WORK/pre"
cp -R "$REPO/tools/muxcode" "$WORK/pre/"
if [ "$(grep -cF "$HELPER" "$WORK/pre/muxcode/bus/tmux.go")" = 1 ] \
  && perl -pi -e 's/return &TmuxError\{Args: args, Stderr: strings\.TrimSpace\(stderr\.String\(\)\), Err: err\}/return err/' "$WORK/pre/muxcode/bus/tmux.go" \
  && ! grep -qF "$HELPER" "$WORK/pre/muxcode/bus/tmux.go" \
  && (cd "$WORK/pre/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode-pre" .); then
  ok "pre-fix muxcode built: runTmux returns the bare exit error, tmux's stderr dropped"
else
  fail "pre-fix build: runTmux's TmuxError return was not found exactly once, or the copy failed to build"
fi
scratch_bin_first "$WORK/bin" # workers' launcher resolves the build under test

printf -- '---\ndescription: Fixture editor for test-tmux-fd-exhaustion\n---\nStub.\n' \
  >"$HOME/.config/muxcode/agents/code-editor.md"
cat >"$WORK/stub-agent" <<'STUB'
#!/usr/bin/env bash
while :; do printf '\n❯ '; read -r -t 5 _ || true; done
STUB
chmod +x "$WORK/stub-agent"

# ── The private server, under a low limit ──────────────────────────
LIMIT=96
SFX=$$
( ulimit -n "$LIMIT" && tmux -f /dev/null new-session -d -s "fill-$SFX" -x 80 -y 24 -c "$WORK/project" 'sleep 99999' ) \
  || { echo "SKIP: could not start a private tmux server under ulimit -n $LIMIT"; exit 2; }
SPID=$(tmux display-message -p '#{pid}')
# Every section's session exists before the server is filled: creating one
# at the limit would itself fail.
for s in a c p d e; do
  tmux new-session -d -s "$s-$SFX" -n edit -x 200 -y 50 -c "$WORK/project" "$WORK/stub-agent"
done
check "private server up (pid $SPID), on the private socket only" \
  eval '[ -S "$PRIVATE_TMUX_SOCK" ] && [ "$PRIVATE_TMUX_SOCK" != "$USER_SOCK" ]'

descriptors() {
  if [ -d "/proc/$SPID/fd" ]; then ls "/proc/$SPID/fd" | grep -c .; else lsof -p "$SPID" -F f 2>/dev/null | grep -c '^f[0-9]'; fi
}

# use_session NAME — point BUS_SESSION, BD, LIFELOG and INBOX at NAME-$SFX.
use_session() {
  export BUS_SESSION="$1-$SFX"
  BD="$(muxcode_bus_dir "$MUX" "$BUS_SESSION")" || exit 1
  LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/$BUS_SESSION.log"
  INBOX="$BD/inbox/edit.jsonl"
  "$MUX" init >/dev/null 2>&1 || true
}
rows()     { jq -rR --arg e "$1" 'fromjson? | select(.event == $e) | .detail' "$LIFELOG" 2>/dev/null; }
n_rows()   { rows "$1" | grep -c . || true; }
alerts()   { jq -rR 'fromjson? | select(.action == "tmux-exhaustion") | .payload' "$INBOX" 2>/dev/null; }
n_alerts() { alerts | grep -c . || true; }
no_episode() { [ ! -s "$BD/tmux-exhaustion.json" ]; }
files_episode() { # FIELD — the open-file episode's field
  jq -r --arg f "$1" '[.[] | select(.ceiling | test("open-file"))][0][$f] // ""' "$BD/tmux-exhaustion.json" 2>/dev/null
}
diag_severity() { # the tmux-exhaustion finding's severity in `diagnose edit`, or none
  "$MUX" diagnose edit --json 2>/dev/null \
    | jq -r '[.findings[]? | select(.failure_mode == "tmux-exhaustion") | .severity][0] // "none"'
}
status_out() { "$MUX" session status 2>&1; }
start_daemon() {
  "$MUX" watch "$BUS_SESSION" --poll 2 >"$WORK/daemon-$BUS_SESSION.log" 2>&1 &
  DPID=$!
  DPIDS="$DPIDS $DPID"
}
stop_daemon() { kill "$DPID" 2>/dev/null; wait "$DPID" 2>/dev/null; }
spawn_start() { # OUTFILE — plan starts an edit worker in BUS_SESSION; returns its exit code
  AGENT_ROLE=plan "$MUX" spawn start edit "stub task" --no-worktree >"$1" 2>&1
}

# ── A: below the threshold ─────────────────────────────────────────
echo "-- A: negative control — a server below the threshold"
use_session a
check "A: the server holds $(descriptors) of $LIMIT descriptors, under 85%" [ "$(descriptors)" -lt $((LIMIT * 85 / 100)) ]
spawn_start "$WORK/start-a.out"
A_ROLE="$(sed -n 's/.*Spawn Role: \([^ ]*\).*/\1/p' "$WORK/start-a.out")"
check "A: spawn start launched a worker (${A_ROLE:-none})" grep -q '^Started spawn: ' "$WORK/start-a.out"
start_daemon
sleep 6
check "A: the daemon is running" kill -0 "$DPID"
check "A: the daemon read the load (no tmux-load-unreadable row)" [ "$(n_rows tmux-load-unreadable)" = 0 ]
check "A: no tmux-files-warning or tmux-exhausted row" [ "$(n_rows tmux-files-warning)$(n_rows tmux-exhausted)" = 00 ]
check "A: no alert to edit and no episode" eval '[ "$(n_alerts)" = 0 ] && no_episode'
check "A: diagnose has no tmux finding; session status shows the load and no warning" \
  eval '[ "$(diag_severity)" = none ] && status_out | grep -q "of $LIMIT open files" && ! status_out | grep -q "tmux warning\|tmux exhausted"'
stop_daemon
[ -n "$A_ROLE" ] && tmux kill-window -t "$BUS_SESSION:$A_ROLE" 2>/dev/null

# ── B: a missing session ───────────────────────────────────────────
echo "-- B: negative control — a spawn into a missing session"
use_session nosuch
spawn_start "$WORK/start-b.out"
check "B: spawn start failed" grep -q '^Error starting spawn: ' "$WORK/start-b.out"
check "B: its error carries tmux's own text (can't find …)" grep -q "can.t find" "$WORK/start-b.out"
check "B: the spawn-start-failed row carries it too" eval 'rows spawn-start-failed | grep -q "can.t find"'
check "B: the error names no ceiling" eval '! grep -q "reached —" "$WORK/start-b.out"'
check "B: no tmux-exhausted row, no alert, no episode" \
  eval '[ "$(n_rows tmux-exhausted)" = 0 ] && [ "$(n_alerts)" = 0 ] && no_episode'

# ── Fill the server ────────────────────────────────────────────────
echo "-- filling the server to its limit"
FILLED=0
for _ in $(seq 1 200); do
  tmux new-window -d -t "fill-$SFX" 'sleep 99999' 2>"$WORK/fill.err" || break
  FILLED=$((FILLED + 1))
done
check "the server refused window $((FILLED + 1)) with \"Too many open files\" (after $FILLED windows)" \
  grep -q 'Too many open files' "$WORK/fill.err"
check "the server still answers clients at the limit" tmux display-message -p '#{pid}'
free_one() { tmux kill-window -t "fill-$SFX:$(tmux list-windows -t "fill-$SFX" -F '#I' | tail -1)"; }
free_one
HELD=$(descriptors)
check "one window freed: $HELD of $LIMIT descriptors held, under the limit" [ "$HELD" -lt "$LIMIT" ]

# ── C: a spawn at the limit ────────────────────────────────────────
echo "-- C: spawn start at the limit"
use_session c
spawn_start "$WORK/start-c1.out"
check "C: spawn start failed" grep -q '^Error starting spawn: ' "$WORK/start-c1.out"
check "C: its output carries tmux's \"Too many open files\"" grep -q 'Too many open files' "$WORK/start-c1.out"
check "C: its output names the tmux server's open-file limit" grep -q "tmux server's open-file limit reached" "$WORK/start-c1.out"
check "C: the spawn-start-failed row carries tmux's text and the ceiling" \
  eval 'rows spawn-start-failed | grep "Too many open files" | grep -q "open-file limit reached"'
check "C: one tmux-exhausted row" [ "$(n_rows tmux-exhausted)" = 1 ]
check "C: one alert to edit" [ "$(n_alerts)" = 1 ]
check "C: the alert names closing sessions" eval 'alerts | grep -q "close muxcode sessions"'
check "C: the alert names raising the limit and restarting the server" \
  eval 'alerts | grep -q "launchctl limit maxfiles" && alerts | grep -q "kill-server"'
check "C: the open-file episode is exhausted" [ "$(files_episode level)" = exhausted ]
check "C: diagnose reports a critical tmux-exhaustion finding" [ "$(diag_severity)" = critical ]
check "C: session status reports the exhausted open-file limit" \
  eval 'status_out | grep -q "tmux exhausted: tmux server.s open-file limit"'
spawn_start "$WORK/start-c2.out"
check "C: a second spawn start fails the same way" grep -q 'Too many open files' "$WORK/start-c2.out"
check "C: two spawn-start-failed rows" [ "$(n_rows spawn-start-failed)" = 2 ]
check "C: the second failure added no tmux-exhausted row" [ "$(n_rows tmux-exhausted)" = 1 ]
check "C: the second failure added no alert" [ "$(n_alerts)" = 1 ]

# ── P: Phase 2's helper reverted ───────────────────────────────────
echo "-- P: control — the pre-fix build at the limit"
use_session p
AGENT_ROLE=plan "$WORK/bin/muxcode-pre" spawn start edit "stub task" --no-worktree >"$WORK/start-p.out" 2>&1
check "P: the pre-fix build reports \"splitting window: exit status 1\"" \
  grep -q 'splitting window: exit status 1' "$WORK/start-p.out"
check "P: tmux's text never reaches it" eval '! grep -q "Too many open files" "$WORK/start-p.out"'
check "P: no ceiling named, no tmux-exhausted row" \
  eval '! grep -q "reached —" "$WORK/start-p.out" && [ "$(n_rows tmux-exhausted)" = 0 ]'

# ── D: a graph spawn node at the limit ─────────────────────────────
echo "-- D: a graph spawn node at the limit"
use_session d
cat >"$WORK/one.json" <<'EOF'
{"name": "fd-exhaustion-one-node", "start": "implement",
 "nodes": [{"id": "implement", "type": "spawn", "role": "edit", "message": "implement one step"}],
 "edges": []}
EOF
start_daemon
RID="$(AGENT_ROLE=auto "$MUX" graph run --file "$WORK/one.json" 2>&1 | grep -o 'Started run [^ ]*' | awk '{print $3}')"
check "D: run started (${RID:-none})" [ -n "$RID" ]
run_state()  { jq -r '.state // ""' "$BD/graphs/$RID/run.json" 2>/dev/null; }
node_state() { jq -r '.state // ""' "$BD/graphs/$RID/nodes/implement.json" 2>/dev/null; }
node_out()   { jq -r '.output // ""' "$BD/graphs/$RID/nodes/implement.json" 2>/dev/null; }
check "D: the run failed" wait_until 60 eval '[ "$(run_state)" = failed ]'
check "D: the implement node failed" [ "$(node_state)" = failed ]
check "D: its failure carries tmux's text and names the ceiling" \
  eval 'node_out | grep "Too many open files" | grep -q "open-file limit reached"'
check "D: the worker failed to start once (one spawn-start-failed row)" [ "$(n_rows spawn-start-failed)" = 1 ]
check "D: no graph-spawn-replaced row" [ "$(n_rows graph-spawn-replaced)" = 0 ]
check "D: no \"completed before answering\" row" eval '! grep -q "completed before answering" "$LIFELOG"'
stop_daemon

# ── E: the early warning ───────────────────────────────────────────
echo "-- E: below the limit, past the threshold"
use_session e
WARN_AT=$(((LIMIT * 85 + 99) / 100))
while [ "$(descriptors)" -gt $((WARN_AT + 4)) ]; do free_one || break; done
HELD=$(descriptors)
check "E: the server holds $HELD of $LIMIT descriptors — past 85% ($WARN_AT), below the limit" \
  eval '[ "$HELD" -ge "$WARN_AT" ] && [ "$HELD" -lt "$LIMIT" ]'
start_daemon
check "E: the daemon raised a tmux-files-warning row" wait_until 20 eval '[ "$(n_rows tmux-files-warning)" -ge 1 ]'
check "E: exactly one warning row" [ "$(n_rows tmux-files-warning)" = 1 ]
check "E: one alert to edit, naming the open-file limit" \
  eval '[ "$(n_alerts)" = 1 ] && alerts | grep -q "near the tmux server'"'"'s open-file limit"'
check "E: the episode is a warning, not exhaustion" \
  eval '[ "$(files_episode level)" = warning ] && [ "$(n_rows tmux-exhausted)" = 0 ]'
check "E: diagnose reports a tmux-exhaustion warning" [ "$(diag_severity)" = warning ]
check "E: session status shows the load and the warning line" \
  eval 'status_out | grep -q "of $LIMIT open files" && status_out | grep -q "tmux warning: near the tmux server.s open-file limit"'
FIRST_LAST=$(files_episode last)
echo "  (waiting for the daemon's next 60 s load check)"
renewed() { [ -n "$FIRST_LAST" ] && [ "$(files_episode last)" -gt "$FIRST_LAST" ]; }
check "E: the next check renewed the episode" wait_until 80 renewed
check "E: the renewal added no row" [ "$(n_rows tmux-files-warning)" = 1 ]
check "E: the renewal added no alert" [ "$(n_alerts)" = 1 ]
stop_daemon

# ── U: the user's own server ───────────────────────────────────────
echo "-- U: the caller's tmux server"
if [ -S "$USER_SOCK" ]; then
  user_sessions() { env -u TMUX tmux -S "$USER_SOCK" list-sessions -F '#S' 2>/dev/null; }
  user_panes() { env -u TMUX tmux -S "$USER_SOCK" list-panes -a -F '#{pane_start_command} #{pane_current_path}' 2>/dev/null; }
  check "U: no session of this run on the caller's server" eval '! user_sessions | grep -q -- "-$SFX\$"'
  check "U: no pane on the caller's server runs in or from $WORK" eval '! user_panes | grep -qF "$WORK"'
else
  ok "U: no caller server at $USER_SOCK to touch"
  ok "U: so no pane was added to one"
fi

# ── Coverage floor ─────────────────────────────────────────────────
# 2 builds + 1 server + 7 A + 5 B + 3 fill + 15 C + 3 P + 7 D + 10 E + 2 U = 55.
EXPECTED_PASS=55
TOTAL=$((PASS + FAIL))
echo ""
echo "=== $PASS passed, $FAIL failed, $TOTAL checks (floor $EXPECTED_PASS) ==="
if [ "$TOTAL" -lt "$EXPECTED_PASS" ]; then
  echo "FAIL: only $TOTAL checks ran, under the floor of $EXPECTED_PASS — a section was skipped"
  exit 1
fi
[ "$FAIL" -eq 0 ]
