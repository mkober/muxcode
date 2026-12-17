#!/usr/bin/env bash
# Integration test for MUX-243 — `muxcode halt <role>` stops an agent's work
# (the tasks it owes, its inbox, its running turn) and nothing brings it back:
# no relaunch road resurrects it, and a halted graph dispatch parks its run at
# a gate instead of failing or re-sending.
#
# Hermetic: muxcode and scripts/fixtures/claude-stub built from the tree (the
# stub as `claude`), scratch HOME, state, config and lifecycle log, a private
# tmux server (scripts/lib/private-tmux.sh) and a scratch daemon. build's pane
# is a bash running `muxcode agent launch build`, so the agent is the shell's
# child as in a real session. A request is held unread by SIGSTOPping the
# stub's inbox listener, the way MUX-196's script holds one.
#
# Sections: (A) launch build; (B) build holds one request read and unanswered
# and one unread — a halt sent as review is refused, names review and stops
# nothing; one sent as edit withdraws both, empties the inbox, interrupts the
# turn and leaves the stub alive and idle, and the daemon re-sends neither;
# (C) a reload after the halt resurrects nothing, and the relaunched stub
# takes new work, which ends the halt; (D) a halted stub killed relaunches
# fresh, and with no halt the same kill resumes its session; (E) a graph
# node whose dispatch is halted parks the run at a gate naming the halt, and
# approving it re-dispatches the node; (F) negative control: a reload with no
# halt delivers the unread request; (I) a stub in a working turn that Escape
# ends (busy mode "2") is halted: the turn takes the interrupt and reads idle;
# (H) negative control: a stub held in a working turn that ignores the
# interrupt (busy mode "1") — the halt stops the work but fails as
# unconfirmed; (J) with `codex` on PATH and the build CLI named only in the
# config file, the halt resolves Claude and confirms idle — exported
# MUXCODE_BUILD_CLI=codex still wins, and that halt is unconfirmed;
# (G) control: a muxcode built from a scratch copy with the
# inbox removal, the resume check and the interrupt key patched out lets a
# reload deliver the halted request, a kill resume, and a working turn run on
# — the assertions of B, C, D and I reject all three. A coverage floor keeps a
# skipped section from
# reporting green. ~2 min. Requires go, tmux, jq.
set -uo pipefail

PASS=0
FAIL=0
FLOOR=85
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@" >/dev/null 2>&1; then ok "$label"; else fail "$label"; fi; }
not()   { ! "$@"; }
for t in go tmux jq; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/halt-XXXXXX)
SESSION="hlt$$"
. "$REPO/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
. "$REPO/scripts/lib/muxcode-version.sh"
mkdir -p "$WORK/bin" "$WORK/bin-pre" "$WORK/home" "$WORK/lifecycle" "$WORK/project" "$WORK/install/agents" "$WORK/memory" "$WORK/gmem"

unset AGENT_ROLE BUS_ROLE MUXCODE_BUS_BASE MUXCODE_BUS_DIR
GOCACHE="$(go env GOCACHE)"; GOMODCACHE="$(go env GOMODCACHE)"; export GOCACHE GOMODCACHE
export BUS_SESSION="$SESSION"
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/config" BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem"
export MUXCODE_INSTALL_DIR="$WORK/install"
export MUXCODE_AGENT_CLI=claude MUXCODE_EDIT_CLI=claude MUXCODE_BUILD_CLI=claude
export MUXCODE_AGENT_HEALTH_CHECK_SECS=3600 MUXCODE_EDIT_AUTO_RESTART_DISABLE=1 MUXCODE_ACTIVE_WATCHDOG_SECS=0
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_CONTROL_PANE_DISABLE=1 MUXCODE_PROMPT_AGENT_DISABLE=1
export MUXCODE_FORCE_RESPOND_DISABLE=1 MUXCODE_AGENTDEFS_WATCH_DISABLE=1 MUXCODE_AUTO_UPGRADE_DAEMONS_DISABLE=1 MUXCODE_ORPHAN_REAP=0
export MUXCODE_CONSUMER_GUARD=0 MUXCODE_STUCK_RELOAD_DISABLE=1 MUXCODE_DEDUP_WINDOW=0 MUXCODE_TASK_STALL_SECS=600
export MUXCODE_FROZEN_AGENT_SECS=0
export PATH="$WORK/bin:$PATH"
# Releasing a gate needs an authorized actor other than the run's creator
# (MUX-144). The authority is read from the scratch HOME's config file, never
# MUXCODE_CONFIG, and the daemon seals it at startup.
: >"$WORK/config"
mkdir -p "$HOME/.config/muxcode"
echo "MUXCODE_GATE_AUTHORITY_ROLES=test-approver" >"$HOME/.config/muxcode/config"
MUX="$WORK/bin/muxcode"
DPID=""
FROZEN=""
BUILD_SID=5e2d8c41-7a3b-4c9e-b1f0-2d4e6a8c0b13

EVIDENCE=/tmp/halt-evidence
cleanup() {
  set +e
  [ -n "$FROZEN" ] && kill -CONT "$FROZEN" 2>/dev/null
  if [ -n "$DPID" ]; then kill "$DPID" 2>/dev/null; wait "$DPID" 2>/dev/null; fi
  if [ "$FAIL" -gt 0 ]; then
    rm -rf "$EVIDENCE"; mkdir -p "$EVIDENCE"
    cp -R "$WORK/lifecycle" "$WORK"/*.out "$WORK"/*.log "$EVIDENCE/" 2>/dev/null
    cp -R "$("$MUX" bus-dir "$SESSION" 2>/dev/null)" "$EVIDENCE/bus" 2>/dev/null
    tmux capture-pane -p -t "$SESSION:build.1" -S -200 >"$EVIDENCE/pane-build.txt" 2>/dev/null
    echo "evidence kept in $EVIDENCE"
  else
    rm -rf "$EVIDENCE"
  fi
  for p in $(pgrep -f "$WORK/" 2>/dev/null); do kill -9 "$p" 2>/dev/null; done
  p=$(stub_pid); [ -n "$p" ] && kill -9 "$p" 2>/dev/null
  private_tmux_kill
  rm -rf "$WORK" 2>/dev/null || { sleep 2; rm -rf "$WORK"; }
  true
}
trap cleanup EXIT

busdir()    { "$MUX" bus-dir "$SESSION"; }
rows()      { jq -r --arg e "$1" 'select(.event == $e) | .detail' "$WORK/lifecycle/$SESSION.log" 2>/dev/null; }
nrows()     { local n; n=$(rows "$1" | grep -c -- "${2:-}"); echo "${n:-0}"; }
has_row()   { [ "$(nrows "$1" "${2:-}")" -gt 0 ]; }
pane_pid()  { tmux display-message -p -t "$SESSION:build.1" '#{pane_pid}' 2>/dev/null; }
stub_pid()  { pgrep -P "$(pane_pid || echo 0)" -x claude 2>/dev/null | head -1; }
stub_new()  { local p; p=$(stub_pid); [ -n "$p" ] && [ "$p" != "${1:-}" ]; }
stub_argv() { ps -o command= -p "$(stub_pid)" 2>/dev/null; }
resumed()   { stub_argv | grep -q -- "--resume $BUILD_SID"; }
fresh()     { [ -n "$(stub_pid)" ] && ! stub_argv | grep -q -- "--resume"; }
type_in()   { tmux send-keys -t "$SESSION:$1.1" -l -- "$2"; sleep 0.1; tmux send-keys -t "$SESSION:$1.1" Enter; }
listener_pid()   { cat "$(busdir)/polling-build.marker" 2>/dev/null; }
listener_alive() { local pid; pid=$(listener_pid) && [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; }
ready()     { stub_new "${1:-}" && listener_alive && [ ! -e "$(busdir)/lock/build.reloading" ]; }
# hold — SIGSTOP build's listener, once its respawn after the last delivery is up.
hold()      { wait_for 10 listener_alive && FROZEN=$(listener_pid) && [ -n "$FROZEN" ] && kill -STOP "$FROZEN"; }
receipted() { jq -e '(.acked_at // 0) > 0 or .status == "responded"' "$(busdir)/delivery/$1.status" >/dev/null 2>&1; }
queued()    { jq -e --arg id "$1" 'select(.id == $id)' "$(busdir)/inbox/build.jsonl" >/dev/null 2>&1; }
inbox_empty() { [ -z "$(jq -c . "$(busdir)/inbox/build.jsonl" 2>/dev/null)" ]; }
task_field() { jq -r ".$2 // \"\"" "$(busdir)/tasks/$1.json" 2>/dev/null; }
halted_by_edit() { [ "$(task_field "$1" status)" = timed-out ] && [ "$(task_field "$1" withdrawn)" = "halt by edit" ]; }
# sent PAYLOAD — how many requests carrying PAYLOAD the bus log holds.
sent()      { jq -r --arg p "$1" 'select(.type == "request" and (.payload | contains($p))) | .id' "$(busdir)/log.jsonl" 2>/dev/null | grep -c .; }
sent_once() { [ "$(sent "$1-read")" = 1 ] && [ "$(sent "$1-unread")" = 1 ]; }
is_halted() { [ -e "$(busdir)/halted/build.json" ]; }
wait_for()  { local n=$(($1 * 4)) i; shift; for ((i = 0; i < n; i++)); do "$@" >/dev/null 2>&1 && return 0; sleep 0.25; done; return 1; }
# send TEXT — a request from edit to build; prints its message id.
send() {
  AGENT_ROLE=edit "$MUX" send build build "$1" --force >/dev/null 2>&1
  jq -r --arg p "$1" 'select(.payload == $p and .type == "request") | .id' "$(busdir)/log.jsonl" 2>/dev/null | tail -1
}
halt_as()   { AGENT_ROLE=$1 "$MUX" halt build >"$WORK/halt-$2.out" 2>&1; }
launches()  { nrows launch '^role=build '; }
relaunched_since() { [ "$(launches)" -gt "$1" ]; }
reload()    { local before; before=$(launches); AGENT_ROLE=edit "$MUX" reload build >"$WORK/reload-$1.out" 2>&1; wait_for 40 relaunched_since "$before"; }
kill_build() { AGENT_ROLE=edit "$MUX" kill build >"$WORK/kill-$1.out" 2>&1; }
# held_pair TAG — build reads one request (READ) and leaves it unanswered,
# then holds a second (UNREAD) unread. Not run in $(...): hold sets FROZEN.
held_pair() {
  READ=$(send "halt-$1-read")
  wait_for 15 receipted "$READ"
  hold
  UNREAD=$(send "halt-$1-unread")
}
dump() {
  echo "  --- state dump ---"
  tmux capture-pane -p -t "$SESSION:build.1" 2>/dev/null | grep -v '^ *$' | tail -4 | sed 's/^/    /'
  jq -r 'select(.event | test("halt|launch|resume|graph|inflight|kill")) | "\(.event) \(.detail)"' "$WORK/lifecycle/$SESSION.log" 2>/dev/null | tail -10 | sed 's/^/    /'
  echo "  --- end dump ---"
}

echo "=== MUX-243 halt integration test ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -5 "$WORK/build.log")"; exit 1; }
require_muxcode_version "$MUX" v0.1.0 MUX-243 || { echo "  FAIL  binary precondition not met"; exit 1; }
(cd "$REPO/scripts/fixtures/claude-stub" && go build -buildvcs=false -o "$WORK/bin/claude" .) >>"$WORK/build.log" 2>&1 \
  && ok "built the claude-stub from the tree" || { fail "claude-stub build: $(tail -5 "$WORK/build.log")"; exit 1; }

PRE="$WORK/pre/muxcode"
mkdir -p "$WORK/pre"
cp -R "$REPO/tools/muxcode" "$WORK/pre/"
sed -i.orig 's/func(Message) bool { return true })/func(Message) bool { return false })/' "$PRE/bus/halt.go"
sed -i.orig '/^func HaltedResume/,/^}/ s/^	if !halted {$/	if true || !halted {/' "$PRE/bus/halt.go"
sed -i.orig 's/return TmuxDismissOverlay(PaneTarget(session, role))/return nil/' "$PRE/bus/halt.go"
if grep -q 'func(Message) bool { return false })' "$PRE/bus/halt.go" && grep -q '^	if true || !halted {$' "$PRE/bus/halt.go" \
  && ! grep -q 'TmuxDismissOverlay' "$PRE/bus/halt.go" \
  && (cd "$PRE" && go build -buildvcs=false -o "$WORK/bin-pre/muxcode" .) >>"$WORK/build.log" 2>&1; then
  ok "control muxcode built: the halt's inbox removal, resume check and interrupt key patched out"
else
  fail "control build: a patch did not apply or the copy failed to build"
fi

printf -- '---\ndescription: code-builder\n---\nStand-in.\n' >"$WORK/install/agents/code-builder.md"
echo "$BUILD_SID" >"$WORK/session-build"
printf '{"name": "mux243", "start": "work", "nodes": [{"id": "work", "type": "send", "role": "build", "action": "build", "message": "halt-graph-dispatch", "timeout_secs": 3600}], "edges": []}\n' >"$WORK/graph.json"

pane_env() {
  echo "export AGENT_ROLE=build BUS_ROLE=build BUS_SESSION=$SESSION HOME=$HOME XDG_STATE_HOME=$XDG_STATE_HOME TMUX_TMPDIR=$TMUX_TMPDIR MUXCODE_LIFECYCLE_LOG_DIR=$MUXCODE_LIFECYCLE_LOG_DIR MUXCODE_INSTALL_DIR=$MUXCODE_INSTALL_DIR MUXCODE_CONFIG=$MUXCODE_CONFIG BUS_MEMORY_DIR=$BUS_MEMORY_DIR BUS_GLOBAL_MEMORY_DIR=$BUS_GLOBAL_MEMORY_DIR MUXCODE_AGENT_CLI=claude MUXCODE_BUILD_CLI=claude MUXCODE_CONSUMER_GUARD=0 CLAUDE_STUB_SESSION_FILE=$WORK/session-build CLAUDE_STUB_BUSY_FILE=$WORK/busy-build CLAUDE_STUB_TYPED_LOG=$WORK/typed-build.log PATH=$PATH; PS1='\$ '; clear"
}
SH="/bin/bash --noprofile --norc"
tmux new-session -d -s "$SESSION" -n edit -x 160 -y 40 -c "$WORK/project" "$SH"
tmux split-window -h -t "$SESSION:edit" -c "$WORK/project" "$SH"
tmux new-window -t "$SESSION" -n build -c "$WORK/project" "$SH"
tmux split-window -h -t "$SESSION:build" -c "$WORK/project" "$SH"
sleep 1
type_in build "$(pane_env)"
"$MUX" init --memory-dir "$WORK/memory" >/dev/null 2>&1
(cd "$WORK/project" && exec "$MUX" watch "$SESSION" --poll 1 --debounce 1 >>"$WORK/daemon.log" 2>&1) &
DPID=$!
sleep 1
check "scratch daemon running" kill -0 "$DPID"

# ── A: launch ────────────────────────────────────────────────────
echo "-- A: launch build"
type_in build "muxcode agent launch build --reason user"
check "A: build's claude-stub up with its inbox listener" wait_for 20 ready
check "A: launched fresh" fresh

# ── B: halt — refused for another agent, then stops all three ────
echo "-- B: halt a stub holding a read and an unread request"
held_pair b; R1=$READ U1=$UNREAD
check "B: build's listener is held" [ -n "$FROZEN" ]
check "B: the first request was read" receipted "$R1"
check "B: the second sits unread" queued "$U1"
B_PID=$(stub_pid)
halt_as review refused
check "B: a halt sent as review is refused" [ $? -ne 0 ]
check "B: the refusal names review" grep -q "review asked" "$WORK/halt-refused.out"
check "B: halt-refused row names review" has_row halt-refused "review asked"
check "B: the refused halt stopped nothing — unread still queued" queued "$U1"
check "B: ... the read task still in flight" [ "$(task_field "$R1" status)" = in-flight ]
check "B: ... and no agent-halted row" [ "$(nrows agent-halted)" = 0 ]
halt_as edit b
check "B: a halt sent as edit succeeds" [ $? -eq 0 ]
: >"$WORK/typed-build.log" # the daemon's wake-up for the held request was typed before the halt
check "B: the read request's task is withdrawn by the halt" halted_by_edit "$R1"
check "B: the unread request's task is withdrawn by the halt" halted_by_edit "$U1"
check "B: build's inbox is empty" inbox_empty
check "B: agent-halted names edit and both tasks" has_row agent-halted "by edit; tasks withdrawn \[.*$R1"
check "B: the turn was interrupted and the stub read idle" has_row agent-halted "turn interrupted=yes, idle=yes"
check "B: the stub is alive — the same process" [ "$(stub_pid)" = "$B_PID" ]
check "B: build is marked halted" is_halted
kill -CONT "$FROZEN"; FROZEN=""
sleep 8
check "B: the daemon re-sent neither request" sent_once halt-b
check "B: the unread request was never read" not receipted "$U1"
check "B: nothing was typed into build's pane after the halt" [ ! -s "$WORK/typed-build.log" ]

# ── C: reload after the halt resurrects nothing ─────────────────
echo "-- C: halt, then reload"
check "C: build relaunched by reload" reload c
check "C: up with its listener" wait_for 20 ready "$B_PID"
check "C: no row keeps or clears a halted task" [ "$(rows inflight-task-kept; rows inflight-task-cleared)" = "" ]
sleep 6
check "C: neither request re-sent after the reload" sent_once halt-b
check "C: the unread request was never delivered" not receipted "$U1"
check "C: build still halted until it is given work" is_halted
N1=$(send halt-c-new)
check "C: the relaunched stub takes new work" wait_for 15 receipted "$N1"
check "C: new work ends the halt" not is_halted
check "C: halt-cleared names the work" has_row halt-cleared "$N1"

# ── D: a halted stub relaunches fresh; an unhalted one resumes ───
echo "-- D: kill a halted stub, then an unhalted one"
halt_as edit d
D_PID=$(stub_pid)
kill_build d
check "D: kill relaunched the halted stub" wait_for 20 ready "$D_PID"
check "D: halted — relaunched fresh, no --resume" fresh
check "D: resume-halted row names the halt" has_row resume-halted "build: halted by edit"
N2=$(send halt-d-new)
check "D: new work reaches the fresh stub and ends the halt" wait_for 15 receipted "$N2"
D_PID=$(stub_pid)
kill_build d2
check "D: kill relaunched the unhalted stub" wait_for 20 ready "$D_PID"
check "D: control — unhalted, it resumes its session" resumed

# ── E: a halted graph dispatch parks at a gate ──────────────────
echo "-- E: halt the role working a graph node"
RID=$(AGENT_ROLE=edit "$MUX" graph run --file "$WORK/graph.json" 2>&1 | grep -o 'Started run [^ ]*' | awk '{print $3}')
check "E: graph run started" [ -n "$RID" ]
dispatch() { jq -r --arg r "$RID" 'select(.type == "request" and .to == "build" and .graph_run == $r) | .id' "$(busdir)/log.jsonl" 2>/dev/null | tail -1; }
ndispatch() { jq -r --arg r "$RID" 'select(.type == "request" and .to == "build" and .graph_run == $r) | .id' "$(busdir)/log.jsonl" 2>/dev/null | grep -c .; }
node_field() { jq -r ".$1 // \"\"" "$(busdir)/graphs/$RID/nodes/work.json" 2>/dev/null; }
parked_on() { [ "$(node_field state)" = running ] && [ "$(node_field task_id)" = "$1" ]; }
approval_asked() {
  jq -e --arg r "$RID" 'select(.to == "edit" and .action == "graph-approval" and (.payload | contains($r)) and (.payload | contains("halted by edit")))' "$(busdir)/log.jsonl"
}
wait_for 15 eval '[ -n "$(dispatch)" ] && receipted "$(dispatch)"'
E1=$(dispatch)
check "E: build read the node's dispatch" receipted "$E1"
halt_as edit e
check "E: the run parks at a gate naming the halt" wait_for 15 has_row graph-halt-hold "$RID: work parked — Node \"work\" was halted by edit"
check "E: edit is asked to approve or cancel" wait_for 5 approval_asked
sleep 3
check "E: the node is still running on the halted dispatch" parked_on "$E1"
check "E: nothing re-dispatched while parked" [ "$(ndispatch)" = 1 ]
AGENT_ROLE=test-approver "$MUX" graph approve "$RID" work >"$WORK/approve.out" 2>&1
check "E: approval releases the gate" wait_for 15 has_row graph-halt-released "$RID: work — gate approved after the halt by edit"
check "E: the node is re-dispatched" wait_for 10 eval '[ "$(ndispatch)" = 2 ]'
check "E: build reads the re-dispatch, not the original" wait_for 15 eval '[ "$(dispatch)" != "$E1" ] && receipted "$(dispatch)"'
AGENT_ROLE=edit "$MUX" graph cancel "$RID" >/dev/null 2>&1

# ── F: negative control — no halt, the reload delivers ──────────
echo "-- F: reload with no halt"
check "F: build is not halted" not is_halted
held_pair f; U2=$UNREAD
check "F: build's listener is held" [ -n "$FROZEN" ]
check "F: a request sits unread" queued "$U2"
F_PID=$(stub_pid)
check "F: reload" reload f
FROZEN=""
check "F: up with its listener" wait_for 20 ready "$F_PID"
check "F: the relaunched stub reads the unread request" wait_for 15 receipted "$U2"

# ── I: a working turn the interrupt ends ────────────────────────
echo "-- I: halt a stub in a working turn that the interrupt ends"
echo 2 >"$WORK/busy-build"
check "I: build shows a working turn" wait_for 10 eval 'tmux capture-pane -p -t "$SESSION:build.1" | grep -q "esc to interrupt"'
I_PID=$(stub_pid)
halt_as edit i
check "I: the halt succeeds" [ $? -eq 0 ]
check "I: the stub's turn took the interrupt" [ "$(tr -d '[:space:]' <"$WORK/busy-build")" = 0 ]
check "I: agent-halted records the turn interrupted and idle" eval 'rows agent-halted | tail -1 | grep -q "turn interrupted=yes, idle=yes$"'
check "I: the stub is alive — the same process" [ "$(stub_pid)" = "$I_PID" ]
N4=$(send halt-i-new)
check "I: new work reaches the stub and ends the halt" wait_for 15 receipted "$N4"

# ── J: the provider comes from the config file, env still wins ──
# Runs before H: H's ignored turn leaves spinner rows in the pane that a
# later idle read would see.
echo "-- J: halt with the build CLI named only in the config file"
mkdir -p "$WORK/fake-codex"
printf '#!/bin/sh\nexit 0\n' >"$WORK/fake-codex/codex"
chmod +x "$WORK/fake-codex/codex"
echo "MUXCODE_BUILD_CLI=claude" >"$WORK/config"
env -u MUXCODE_BUILD_CLI -u MUXCODE_AGENT_CLI PATH="$WORK/fake-codex:$PATH" AGENT_ROLE=edit "$MUX" halt build >"$WORK/halt-j.out" 2>&1
check "J: config-only Claude — the halt succeeds with codex on PATH" [ $? -eq 0 ]
check "J: ... and confirms the turn idle" eval 'rows agent-halted | tail -1 | grep -q "turn interrupted=yes, idle=yes$"'
N5=$(send halt-j-new)
check "J: new work ends the halt" wait_for 15 receipted "$N5"
env MUXCODE_BUILD_CLI=codex PATH="$WORK/fake-codex:$PATH" AGENT_ROLE=edit "$MUX" halt build >"$WORK/halt-j2.out" 2>&1
check "J: control — exported MUXCODE_BUILD_CLI=codex beats the file: the halt is unconfirmed" [ $? -ne 0 ]
check "J: ... for want of idle evidence" grep -q "no idle evidence" "$WORK/halt-j2.out"
: >"$WORK/config"
N6=$(send halt-j2-new)
check "J: new work ends the control's halt" wait_for 15 receipted "$N6"

# muxcode:control H: a turn the interrupt does not end is never reported halted
# ── H: a turn the interrupt does not end ────────────────────────
echo "-- H: halt a stub whose turn ignores the interrupt"
echo 1 >"$WORK/busy-build"
check "H: build shows a working turn" wait_for 10 eval 'tmux capture-pane -p -t "$SESSION:build.1" | grep -q "esc to interrupt"'
H_PID=$(stub_pid)
halt_as edit h
check "H: the halt fails — the turn was not confirmed stopped" [ $? -ne 0 ]
check "H: the error says so" grep -q "not confirmed stopped" "$WORK/halt-h.out"
check "H: agent-halted records idle=no and incomplete" has_row agent-halted "idle=no; incomplete"
check "H: the work was still stopped — build is halted" is_halted
check "H: the stub is alive — the same process" [ "$(stub_pid)" = "$H_PID" ]
echo 0 >"$WORK/busy-build"
N3=$(send halt-h-new)
check "H: new work reaches the stub and ends the halt" wait_for 15 receipted "$N3"

# ── G: control — the patched-out halt resurrects the work ───────
echo "-- G: control muxcode — inbox removal, resume check and interrupt key patched out"
# swap_bin SRC — install SRC as $MUX on a new inode: overwriting the file in
# place leaves macOS's cached code signature stale, and every exec is SIGKILLed.
swap_bin() { cp "$1" "$MUX.new" && mv -f "$MUX.new" "$MUX"; }
cp "$MUX" "$WORK/muxcode.tree"
swap_bin "$WORK/bin-pre/muxcode"
held_pair g; U3=$UNREAD
check "G: build's listener is held" [ -n "$FROZEN" ]
halt_as edit g
check "G: the control's halt leaves the unread request queued — B's inbox check rejects it" queued "$U3"
G_PID=$(stub_pid)
check "G: reload" reload g
FROZEN=""
check "G: up with its listener" wait_for 20 ready "$G_PID"
check "G: the reload delivers the halted request — C's check rejects it" wait_for 15 receipted "$U3"
halt_as edit g2
G_PID=$(stub_pid)
kill_build g
check "G: kill relaunched the halted stub" wait_for 20 ready "$G_PID"
check "G: the control resumes a halted stub — D's check rejects it" resumed
check "G: up with its listener after the kill" wait_for 20 ready
echo 2 >"$WORK/busy-build"
check "G: build shows a working turn" wait_for 10 eval 'tmux capture-pane -p -t "$SESSION:build.1" | grep -q "esc to interrupt"'
halt_as edit g3
check "G: the control's no-op interrupt leaves the turn running — I's check rejects it" [ "$(tr -d '[:space:]' <"$WORK/busy-build")" = 2 ]
echo 0 >"$WORK/busy-build"
swap_bin "$WORK/muxcode.tree"

[ "$FAIL" -gt 0 ] && dump
TOTAL=$((PASS + FAIL))
echo "=== $PASS passed, $FAIL failed ($TOTAL checks, floor $FLOOR) ==="
if [ "$TOTAL" -lt "$FLOOR" ]; then
  echo "FAIL: only $TOTAL checks ran — below the coverage floor of $FLOOR"
  exit 1
fi
[ "$FAIL" -eq 0 ]
