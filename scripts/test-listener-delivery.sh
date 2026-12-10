#!/usr/bin/env bash
# Integration test for MUX-255 — the inbox listener only waits; the agent's own
# `muxcode inbox` reads, receipts and answers.
#
# On 2026-12-08 commit's listener consumed two requests from edit and printed
# them to its output file; commit ran `muxcode inbox` as told, found nothing,
# and went idle. The idle rescue retried, the listener consumed the re-queue
# the same way, and the rescue sent edit no-answer — while diagnose read commit
# healthy. On 2026-12-09 edit lost three graph dispatches the same way.
#
# Hermetic: muxcode built from the tree, scratch HOME, state, lifecycle log and
# config, real `muxcode watch` daemons on a private tmux server
# (scripts/lib/private-tmux.sh), the rescue's real 30 s grace period. Each
# commit pane runs a protocol-following Claude stand-in (agent.sh below): it
# draws ❯, runs `muxcode inbox --poll --loop`, and each time that returns it
# reads with `muxcode inbox` and answers every request that read returned — it
# never acts on the listener's own output.
#
# Two sessions run side by side. FIX on the tree's binary; CTL on a copy with
# the listener's consume restored (readInbox peek=false, messages printed) —
# MUX-255 reverted, everything else as the tree.
#
#   A. FIX: a request to commit — the listener returns naming it without its
#      payload, the agent's read returns it, the receipt is commit's, and the
#      task ends completed by commit's answer.
#   B. Delivered once: on a bus with no daemon, a listener and two concurrent
#      `muxcode inbox` reads race over each of five requests; every request is
#      read exactly once, with one receipt, and no listener prints a payload.
#   C. CTL, the 2026-12-08 outcome: the listener prints the payload, the
#      agent's read is empty, the idle rescue re-queues it (an idle-task-retry
#      row naming the task), the listener consumes the re-queue too and the
#      agent reads nothing again, then idle-task-rescue names the task, edit
#      holds a no-answer and the task is timed-out.
#   D. diagnose commit on CTL: a critical rescued-unanswered finding naming the
#      lost request and the re-send remedy.
#   E. Negative controls on FIX, over the same window: no idle-task-retry or
#      idle-task-rescue row for commit, and diagnose commit raises no
#      rescued-unanswered, consumed-unanswered or receipt-gap finding.
#
# ~3 min. Requires go, tmux, jq, perl.
#
# Usage: bash scripts/test-listener-delivery.sh
set -uo pipefail

FLOOR=27
PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@"; then ok "$label"; else fail "$label"; fi; }
for t in go tmux jq perl; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/lsdl-XXXXXX)
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
. "$REPO/scripts/lib/muxcode-version.sh"
mkdir -p "$WORK/bin" "$WORK/ctl/bin" "$WORK/home" "$WORK/lifecycle" "$WORK/project" "$WORK/out"

unset AGENT_ROLE BUS_ROLE BUS_SESSION MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_IDLE_RESCUE_EXCLUDE MUXCODE_INBOX_POLL_TIMEOUT
GOCACHE="$(go env GOCACHE)"; GOMODCACHE="$(go env GOMODCACHE)"; export GOCACHE GOMODCACHE
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/empty-config" BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem"
export MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_COMMIT_CLI=claude
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_CONTROL_PANE_DISABLE=1
export MUXCODE_AGENT_HEALTH_CHECK_SECS=86400 MUXCODE_AUTO_RESUME_DISABLE=1 MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1 MUXCODE_ORPHAN_REAP=0
export MUXCODE_CONSUMER_GUARD=0 MUXCODE_DEDUP_WINDOW=0 MUXCODE_RELAY_SUPPRESS_THRESHOLD=0
export PATH="$WORK/bin:$PATH"
: >"$WORK/empty-config"
MUX="$WORK/bin/muxcode"
CTLMUX="$WORK/ctl/bin/muxcode"
FIX="lsdf$$"
CTL="lsdc$$"
RACE="lsdr$$"
DPIDS=""

cleanup() {
  for p in $DPIDS; do kill "$p" 2>/dev/null; done
  for p in $(pgrep -f "$WORK/" 2>/dev/null); do kill -9 "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

log()      { echo "$WORK/lifecycle/$1.log"; }
busdir()   { "$MUX" bus-dir "$1"; }
wait_for() { local n=$(($1 * 4)) i; shift; for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done; return 1; }
# row_for SESSION EVENT ID — an EVENT row on commit whose detail names task ID.
row_for()  { jq -r --arg e "$2" 'select(.event == $e) | .detail' "$(log "$1")" 2>/dev/null | grep -q "^commit idle .*task $3)"; }
nrows()    { local n; n=$(jq -r --arg e "$2" 'select(.event == $e) | .detail' "$(log "$1")" 2>/dev/null | grep -c '^commit idle '); echo "${n:-0}"; }
task_is()  { [ "$(jq -r .status "$(busdir "$1")/tasks/$2.json" 2>/dev/null)" = "$3" ]; }
acked_by() { jq -r '.acked_by // ""' "$(busdir "$1")/delivery/$2.status" 2>/dev/null; }
listening() { local p; p=$(cat "$(busdir "$1")/polling-commit.marker" 2>/dev/null) && [ -n "$p" ] && kill -0 "$p" 2>/dev/null; }
listener_out() { cat "$WORK/out/$1.listener."* 2>/dev/null; }
reads()    { cat "$WORK/out/$1.reads" 2>/dev/null; }
no_answers() { local n; n=$(BUS_SESSION="$1" AGENT_ROLE=edit "$MUX" inbox --role edit --peek 2>/dev/null | grep -c "commit went idle without answering task $2"); [ "${n:-0}" -ge 1 ]; }
# send_tracked SESSION TEXT — a tracked pr-read request from edit to commit; prints its task id.
send_tracked() { BUS_SESSION="$1" AGENT_ROLE=edit "$MUX" send commit pr-read "$2" --track 2>&1 | sed -n 's/^Tracking task \([^ ]*\).*/\1/p'; }
diag_json() { BUS_SESSION="$1" AGENT_ROLE=edit "$MUX" diagnose commit --json 2>/dev/null; }
has_finding() { jq -e --arg m "$2" '.findings[]? | select(.failure_mode == $m)' <<<"$1" >/dev/null 2>&1; }

echo "=== MUX-255 the listener only waits; the agent reads ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -3 "$WORK/build.log")"; exit 1; }
require_muxcode_version "$MUX" v0.1.117 MUX-255 || { echo "  FAIL  binary precondition not met"; exit 1; }
cp -R "$REPO/tools/muxcode" "$WORK/ctl/src"
perl -pi -e 's/readInbox\(session, role, from, true\)/readInbox(session, role, from, false)/; s/fmt\.Print\(listenerNotice\(msgs, from\)\)/printMessages(msgs, false)/' "$WORK/ctl/src/cmd/inbox.go"
check "control: the copy's listener consumes and prints again (MUX-255 reverted)" \
  eval 'grep -q "readInbox(session, role, from, false)" "$WORK/ctl/src/cmd/inbox.go" && grep -q "printMessages(msgs, false)" "$WORK/ctl/src/cmd/inbox.go" && ! grep -q "fmt.Print(listenerNotice" "$WORK/ctl/src/cmd/inbox.go"'
(cd "$WORK/ctl/src" && go build -buildvcs=false -o "$CTLMUX" .) >>"$WORK/build.log" 2>&1 \
  && ok "built the control muxcode" || { fail "control build: $(tail -3 "$WORK/build.log")"; exit 1; }

# agent.sh — the protocol-following stand-in; see the header.
cat >"$WORK/agent.sh" <<'AGENT'
#!/usr/bin/env bash
n=0
while :; do
  n=$((n + 1))
  printf '❯ \n'
  "$AGENT_MUX" inbox --poll --loop >"$AGENT_OUT.listener.$n" 2>&1
  read_out=$("$AGENT_MUX" inbox 2>&1)
  printf '%s\n' "$read_out" >>"$AGENT_OUT.reads"
  awk '/^Type: request/ {req = 1} /^To reply: / {if (req) print; req = 0}' <<<"$read_out" | while read -r line; do
    to=$(sed -E 's/^To reply: muxcode send ([^ ]+) .*/\1/' <<<"$line")
    id=$(sed -E 's/.*--reply-to ([^ ]+).*/\1/' <<<"$line")
    "$AGENT_MUX" send "$to" pr-read "answered $id. EXIT=0" --type response --reply-to "$id" >>"$AGENT_OUT.replies" 2>&1
  done
done
AGENT
chmod +x "$WORK/agent.sh"

# start_session NAME BIN — an edit window, a commit window whose pane .1 runs
# the stand-in on BIN, and a daemon on BIN.
start_session() {
  local s=$1 bin=$2
  BUS_SESSION="$s" "$bin" init --memory-dir "$WORK/memory" >/dev/null 2>&1
  tmux new-session -d -s "$s" -n edit -c "$WORK/project"
  tmux set-option -g default-command "/bin/bash --noprofile --norc"
  tmux new-window -t "$s" -n commit -c "$WORK/project"
  tmux split-window -t "$s:commit" -c "$WORK/project" \
    "AGENT_ROLE=commit BUS_ROLE=commit BUS_SESSION=$s AGENT_MUX='$bin' AGENT_OUT='$WORK/out/$s' exec bash '$WORK/agent.sh'"
  (cd "$WORK/project" && exec "$bin" watch "$s" --poll 1 --debounce 1 >"$WORK/daemon-$s.log" 2>&1) &
  DPIDS="$DPIDS $!"
}
start_session "$FIX" "$MUX"
start_session "$CTL" "$CTLMUX"
check "FIX and CTL commit stand-ins are listening" eval 'wait_for 20 listening "$FIX" && wait_for 20 listening "$CTL"'

FT=$(send_tracked "$FIX" "lsd-fix-request")
CT=$(send_tracked "$CTL" "lsd-ctl-request")
check "a tracked request reached each session (FIX $FT, CTL $CT)" eval '[ -n "$FT" ] && [ -n "$CT" ]'

echo "-- A: FIX — the listener names it, the agent reads and answers"
check "A: the listener returned naming $FT, NOT yet read, without its payload" \
  eval 'wait_for 15 eval "listener_out \"$FIX\" | grep -qF \"$FT\"" && listener_out "$FIX" | grep -q "NOT yet read" && ! listener_out "$FIX" | grep -qF lsd-fix-request'
check "A: the agent's \`muxcode inbox\` returned the request" wait_for 15 eval 'reads "$FIX" | grep -qF lsd-fix-request'
check "A: the receipt is commit's" eval '[ "$(acked_by "$FIX" "$FT")" = commit ]'
check "A: the task ends completed by commit's answer" wait_for 30 task_is "$FIX" "$FT" completed

echo "-- B: delivered once — a listener and two reads race over five requests"
BUS_SESSION="$RACE" "$MUX" init --memory-dir "$WORK/memory" >/dev/null 2>&1
once=0; listener_payloads=0
for i in 1 2 3 4 5; do
  (BUS_SESSION="$RACE" AGENT_ROLE=commit exec "$MUX" inbox --poll --loop >"$WORK/out/race-listener.$i" 2>&1) &
  LP=$!
  wait_for 10 listening "$RACE"
  BUS_SESSION="$RACE" AGENT_ROLE=edit "$MUX" send commit pr-read "lsd-race-$i" --force >"$WORK/out/race-send.$i" 2>&1
  (BUS_SESSION="$RACE" AGENT_ROLE=commit exec "$MUX" inbox >"$WORK/out/race-read-a.$i" 2>&1) &
  RA=$!
  (BUS_SESSION="$RACE" AGENT_ROLE=commit exec "$MUX" inbox >"$WORK/out/race-read-b.$i" 2>&1) &
  RB=$!
  wait_for 4 eval '! kill -0 "$LP" 2>/dev/null' || kill "$LP" 2>/dev/null
  wait "$RA" "$RB" "$LP" 2>/dev/null
  BUS_SESSION="$RACE" AGENT_ROLE=commit "$MUX" inbox >"$WORK/out/race-read-c.$i" 2>&1
  got=$(cat "$WORK/out/race-read-"?".$i" | grep -c "lsd-race-$i")
  if [ "$got" = 1 ]; then
    once=$((once + 1))
  else
    echo "  round $i read $got times; send: $(tr '\n' ' ' <"$WORK/out/race-send.$i")"
    for f in "$WORK/out/race-listener.$i" "$WORK/out/race-read-"?".$i"; do echo "    ${f##*/}: $(head -c 300 "$f" | tr '\n' ' ')"; done
  fi
  grep -qF "lsd-race-$i" "$WORK/out/race-listener.$i" && listener_payloads=$((listener_payloads + 1))
done
check "B: each of 5 requests was read exactly once across the concurrent reads ($once/5)" test "$once" = 5
check "B: no listener printed a payload ($listener_payloads of 5 did)" test "$listener_payloads" = 0
check "B: the race bus's inbox is empty afterwards" eval '[ ! -s "$(busdir "$RACE")/inbox/commit.jsonl" ]'

echo "-- C: CTL — the 2026-12-08 outcome with MUX-255 reverted"
check "C: the reverted listener printed the payload" wait_for 15 eval 'listener_out "$CTL" | grep -qF lsd-ctl-request'
check "C: the agent's \`muxcode inbox\` read nothing of it" eval '! reads "$CTL" | grep -qF lsd-ctl-request'
check "C: the receipt is the listener's — commit's, for a message no agent read" eval '[ "$(acked_by "$CTL" "$CT")" = commit ]'
check "C: the idle rescue re-queued it — an idle-task-retry row naming $CT" wait_for 90 row_for "$CTL" idle-task-retry "$CT"
check "C: the listener consumed the re-queue too, and the agent read nothing again" \
  wait_for 20 eval '[ "$(listener_out "$CTL" | grep -c "Content: lsd-ctl-request")" -ge 2 ] && ! reads "$CTL" | grep -qF lsd-ctl-request'
check "C: idle-task-rescue names $CT" wait_for 90 row_for "$CTL" idle-task-rescue "$CT"
check "C: edit holds the no-answer for $CT" wait_for 15 no_answers "$CTL" "$CT"
check "C: the task is timed-out" task_is "$CTL" "$CT" timed-out

echo "-- D: diagnose commit on CTL names the loss"
DC=$(diag_json "$CTL")
check "D: a critical rescued-unanswered finding" \
  eval 'jq -e ".findings[] | select(.failure_mode == \"rescued-unanswered\" and .severity == \"critical\")" <<<"$DC" >/dev/null'
check "D: it names the lost request $CT" eval 'jq -r ".findings[] | select(.failure_mode == \"rescued-unanswered\") | .summary" <<<"$DC" | grep -qF "$CT"'
check "D: its remedy is to re-send it" eval 'jq -r ".findings[] | select(.failure_mode == \"rescued-unanswered\") | .remediation[]" <<<"$DC" | grep -q "Re-send"'
check "D: --json carries rescued_tasks with $CT, rescued" eval 'jq -e --arg id "$CT" ".rescued_tasks[] | select(.id == \$id and .rescued)" <<<"$DC" >/dev/null'

echo "-- E: negative controls on FIX, over the same window"
check "E: no idle-task-retry or idle-task-rescue row for commit" eval '[ "$(nrows "$FIX" idle-task-retry)" = 0 ] && [ "$(nrows "$FIX" idle-task-rescue)" = 0 ]'
DF=$(diag_json "$FIX")
check "E: diagnose ran on FIX" eval 'jq -e .role <<<"$DF" >/dev/null'
check "E: no rescued-unanswered, consumed-unanswered or receipt-gap finding" \
  eval '! has_finding "$DF" rescued-unanswered && ! has_finding "$DF" consumed-unanswered && ! has_finding "$DF" receipt-gap'

TOTAL=$((PASS + FAIL))
echo
echo "=== test-listener-delivery: $PASS passed, $FAIL failed ($TOTAL checks, floor $FLOOR) ==="
if [ "$TOTAL" -lt "$FLOOR" ]; then
  echo "  FAIL  only $TOTAL checks ran (floor $FLOOR) — a section was skipped"
  exit 1
fi
[ "$FAIL" = 0 ]
