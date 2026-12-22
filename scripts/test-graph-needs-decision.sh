#!/usr/bin/env bash
# Integration test for MUX-267: a graph worker that stops on a user decision
# has a way back — a verdict of its own, a gate that takes the answer, and a
# re-dispatch carrying it — and the neighbouring dead ends are closed.
#
# Covers, on a real scratch daemon and real tmux worker windows:
#   0. The binary under test validates 50, 55 and 57 cleanly, and 55 carries
#      the four new roads (needs-decision, fix needs-decision, docs-only,
#      fix failure).
#   1. A worker ending NEEDS-DECISION parks the run at decision-gate: build has
#      not started, the fix loop is untouched, the gate shows the question; an
#      approval with no answer is refused; --answer-file is taken, audited
#      (graph-gate-answered), reaches plan's record-decision dispatch, and
#      implement is dispatched again with the answer in its task. The answered
#      worker then replies EXIT=0 and the run goes on to build (control).
#   2. A review whose findings are all docs-only goes to plan (docs-fix) and
#      back to review; the fix worker is never dispatched and the fix loop's
#      count is unchanged.
#   3. Negative control: a review with a code must-fix goes to the fix worker;
#      a fix worker replying EXIT=1 parks the run at fix-stuck-gate naming its
#      reason, and the run is not failed.
#   4. A worker's spec-change reaches plan stamped as the run's, with no
#      graph-authority-refused row; its plan:record-decision request, which
#      the run owns, is refused naming the spec-change road.
#   5. A worker replying twice with contradicting verdicts never leaves the run
#      running with no hold and nothing in flight.
#   6. A worker replying with no verdict is held with its reply quoted and
#      --redo offered; --redo dispatches implement again, build not started.
#   7. Negative controls on the template: with the needs-decision edge removed
#      the decision gate no longer validates; a graph with no decision road
#      parks the question on a decision hold (never success), which graph
#      status names.
#
# ISOLATION: scratch BUS_SESSION, bus dir, HOME, config, lifecycle log, repo
# and a private tmux server. The binary is built from this tree into $WORK
# (MUXCODE_BIN overrides) — nothing is written into the checkout. Workers run
# a stub agent that answers each spawn-task seed by the next mode queued in
# $CTL/<node>.modes (exit0 when empty); build, review and plan are played by
# the script from the bus log. No real AI CLI is ever launched.
#
# REQUIRES: go, tmux, jq. ~3 minutes.
#
# Usage: bash scripts/test-graph-needs-decision.sh
#        MUXCODE_TEST_KEEP=1 bash scripts/test-graph-needs-decision.sh   # keep WORK
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # build, review and plan are played from their inboxes, which no window shows (MUX-145)

for tool in tmux jq go; do
  command -v "$tool" >/dev/null 2>&1 || { echo "  FAIL  $tool not available"; exit 1; }
done
JQ="$(command -v jq)"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
. "$REPO_ROOT/scripts/lib/muxcode-version.sh"
. "$REPO_ROOT/scripts/lib/muxcode-bus-dir.sh"
. "$REPO_ROOT/scripts/lib/private-tmux.sh"
. "$REPO_ROOT/scripts/lib/scratch-bin.sh"

GREEN=$'\033[0;32m'; RED=$'\033[0;31m'; NC=$'\033[0m'
pass=0; fail=0
ok()  { echo "  ${GREEN}PASS${NC}  $*"; pass=$((pass + 1)); }
bad() { echo "  ${RED}FAIL${NC}  $*"; fail=$((fail + 1)); }
check() { local msg="$1"; shift; if "$@"; then ok "$msg"; else bad "$msg"; fi; }

# --- Build -----------------------------------------------------------------
export BUS_SESSION="needs-decision-test-$$"
WORK="/tmp/needs-decision-work-$$"
REPO="$WORK/repo"
CTL="$WORK/ctl"
mkdir -p "$REPO" "$CTL" "$WORK/build"
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local
if [ -n "${MUXCODE_BIN:-}" ]; then
  MUX="$(command -v "$MUXCODE_BIN" 2>/dev/null || echo "$MUXCODE_BIN")"
  ok "binary under test: $MUX (MUXCODE_BIN)"
elif (cd "$REPO_ROOT/tools/muxcode" && go build -buildvcs=false -o "$WORK/build/muxcode" .) >"$WORK/build.log" 2>&1; then
  MUX="$WORK/build/muxcode"
  ok "built this tree's muxcode into $WORK/build"
else
  echo "  FAIL  go build failed: $(tail -5 "$WORK/build.log")"
  rm -rf "$WORK"
  exit 1
fi
require_muxcode_version "$MUX" v0.1.0 MUX-267 || { echo "  FAIL  binary precondition not met"; rm -rf "$WORK"; exit 1; }
cd "$WORK" || { echo "  FAIL  cannot cd to scratch dir $WORK"; exit 1; }

# --- Isolation -------------------------------------------------------------
export HOME="$WORK/home"
mkdir -p "$HOME/.config/muxcode/agents"
: > "$HOME/.config/muxcode/config"
printf -- '---\ndescription: Fixture worker for test-graph-needs-decision\n---\nStub.\n' \
  > "$HOME/.config/muxcode/agents/code-editor.md"
export MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/config"
echo "MUXCODE_SPAWN_MAX_WORKERS=8" > "$MUXCODE_CONFIG" # parked runs keep their workers until cancelled
export MUXCODE_TMP_CLEANUP_THRESHOLD=0
export MUXCODE_BRANCH_TIME_DISABLE=1
export MUXCODE_DEDUP_WINDOW=0
export MUXCODE_SESSION_REPO_DIR="$REPO"
export MUXCODE_STUCK_RELOAD_DISABLE=1
export MUXCODE_PERMBLOCK_WATCHDOG_DISABLE=1
export MUXCODE_FORCE_RESPOND_DISABLE=1
unset MUXCODE_SPAWN_MAX_WORKERS MUXCODE_SPAWN_IDLE_SECS AGENT_ROLE BUS_ROLE
BD="$(muxcode_bus_dir "$MUX" "$BUS_SESSION")" || exit 1
LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/${BUS_SESSION}.log"
printf '# Fixture spec\n\n## Requirements\n' > "$REPO/spec.md"

# The stub worker: one reply per seed, shaped by the next mode queued for the
# node the seed names; every seed's text is kept for the answer checks.
{
  printf '#!/usr/bin/env bash\nMUX=%q\nJQ=%q\nCTL=%q\nBD=%q\n' "$MUX" "$JQ" "$CTL" "$BD"
  cat <<'STUB'
pop_mode() {
  local f="$CTL/$1.modes" m=""
  if [ -s "$f" ]; then m="$(head -1 "$f")"; tail -n +2 "$f" > "$f.tmp"; mv "$f.tmp" "$f"; fi
  echo "${m:-exit0}"
}
reply() { printf '%b' "$1" | "$MUX" send "$to" spawn-task - --type response --reply-to "$id" --no-notify >/dev/null 2>&1; }
while :; do
  printf '\n❯ '
  "$MUX" inbox --raw 2>/dev/null \
    | "$JQ" -cR 'fromjson? | select(.type == "request" and .action == "spawn-task")' \
    | while read -r line; do
        id="$(printf '%s' "$line" | "$JQ" -r '.id')"
        from="$(printf '%s' "$line" | "$JQ" -r '.from')"
        to="$from"; [ "$from" = daemon ] && to=edit
        node=implement
        case "$(printf '%s' "$line" | "$JQ" -r '.payload')" in *"fix the fixture"*) node=fix ;; esac
        printf '%s' "$line" | "$JQ" -r '.payload' > "$CTL/seed-$id.txt" # names its run: [graph run <id> · node …]
        echo "$id $node $AGENT_ROLE" >> "$CTL/seeds"
        case "$(pop_mode "$node")" in
          hold) ;;
          decide) reply 'Should the retry cap be 3 or 5? The spec says 3, the issue says 5.\nNEEDS-DECISION' ;;
          none) reply 'I stopped: the spec and the code disagree on the cap.' ;;
          fail) reply 'I cannot act on the finding: it needs a product decision on the cap.\nEXIT=1' ;;
          twice) reply 'done\nEXIT=0'; sleep 0.3; reply 'actually it failed\nEXIT=1' ;;
          specchange)
            MUXCODE_CROSS_TREE_GUARD=0 "$MUX" send plan spec-change "record the cap of 5 the user gave in this pane" --no-notify \
              > "$CTL/spec-change.out" 2>&1
            echo $? > "$CTL/spec-change.rc"
            reply 'spec change requested, work done\nEXIT=0' ;;
          *) reply "stub did the work for $node\nEXIT=0" ;;
        esac
      done
  read -r -t 1 _ || sleep 0.2
done
STUB
} > "$WORK/stub-agent"
chmod +x "$WORK/stub-agent"
export MUXCODE_EDIT_CLI="$WORK/stub-agent"

DPID=""
private_tmux_init "$WORK/tmux"
scratch_bin_first "$WORK/bin"
cleanup() {
  [ -n "$DPID" ] && kill "$DPID" 2>/dev/null
  private_tmux_kill
  cd / 2>/dev/null
  if [ "${MUXCODE_TEST_KEEP:-0}" = "1" ]; then
    echo "  (kept for diagnosis: $WORK)"
    rm -rf "$BD"
  else
    rm -rf "$BD" "$WORK"
  fi
}
trap cleanup EXIT

tmux new-session -d -s "$BUS_SESSION" -n edit -x 200 -y 50
for v in BUS_SESSION HOME MUXCODE_CONFIG MUXCODE_LIFECYCLE_LOG_DIR MUXCODE_EDIT_CLI MUXCODE_CONSUMER_GUARD \
         MUXCODE_SESSION_REPO_DIR MUXCODE_TMP_CLEANUP_THRESHOLD MUXCODE_BRANCH_TIME_DISABLE MUXCODE_DEDUP_WINDOW PATH; do
  tmux set-environment -t "$BUS_SESSION" "$v" "${!v}"
done
for v in MUXCODE_SPAWN_MAX_WORKERS MUXCODE_SPAWN_IDLE_SECS AGENT_ROLE; do
  tmux set-environment -t "$BUS_SESSION" -r "$v"
done
"$MUX" init >/dev/null 2>&1

# --- Helpers ---------------------------------------------------------------
started_id() { grep -o 'Started run [^ ]*' | awk '{print $3}'; }
as_agent() { local role="$1"; shift; AGENT_ROLE="$role" "$MUX" "$@"; }

# as_user runs muxcode through `tmux run-shell`, whose ancestry holds no agent
# runtime, so the approval it makes is really the user's (BusActorVerified).
as_user() {
  local out="$WORK/as-user.out"
  rm -f "$out" "$out.rc"
  tmux run-shell -t "$BUS_SESSION" "cd '$WORK' && env -u AGENT_ROLE -u BUS_ROLE HOME='$HOME' PATH='$PATH' \
MUXCODE_CONFIG='$MUXCODE_CONFIG' MUXCODE_LIFECYCLE_LOG_DIR='$MUXCODE_LIFECYCLE_LOG_DIR' \
BUS_SESSION='$BUS_SESSION' MUXCODE_SESSION_REPO_DIR='$REPO' MUXCODE_DEDUP_WINDOW=0 \
MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_TMP_CLEANUP_THRESHOLD=0 '$MUX' $* >'$out' 2>&1; echo \$? >'$out.rc'"
  cat "$out" 2>/dev/null
  return "$(cat "$out.rc" 2>/dev/null || echo 99)"
}

wait_until() {
  local tries="$1"; shift
  local i
  for i in $(seq 1 "$tries"); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}
not() { ! "$@"; }

run_state() { "$JQ" -r '.state // ""' "$BD/graphs/$1/run.json" 2>/dev/null; }
run_is() { [ "$(run_state "$1")" = "$2" ]; }
node_field() { "$JQ" -r --arg f "$3" '.[$f] // ""' "$BD/graphs/$1/nodes/$2.json" 2>/dev/null; }
node_is() { [ "$(node_field "$1" "$2" state)" = "$3" ]; }
node_never_ran() { node_is "$1" "$2" pending; }
edge_fires() { "$JQ" -r --arg k "$2" '.edge_fires[$k] // 0' "$BD/graphs/$1/run.json" 2>/dev/null; }
pending_marker() { cat "$BD/graphs/$1/approvals/$2.pending" 2>/dev/null; }
held() { [ -f "$BD/graphs/$1/approvals/$2.pending" ]; }
marker_has() { pending_marker "$1" "$2" | grep -qF -- "$3"; }
marker_reason() { pending_marker "$1" "$2" | "$JQ" -r '.reason // ""' 2>/dev/null; }

life() { "$JQ" -rR --arg e "$1" 'fromjson? | select(.event == $e) | .detail // ""' "$LIFELOG" 2>/dev/null; }
has_life() {
  local rows ev="$1"; shift
  rows="$(life "$ev")"
  local s
  for s in "$@"; do rows="$(printf '%s\n' "$rows" | grep -F -- "$s")"; done
  [ -n "$rows" ]
}
no_life() { ! has_life "$@"; }

# seeds_for <run> — how many spawn-task seeds the stub took for the run.
seeds_for() { grep -lF -- "$1" "$CTL"/seed-*.txt 2>/dev/null | wc -l | tr -d ' '; }
seeds_at_least() { [ "$(seeds_for "$1")" -ge "$2" ]; }
seed_has() { grep -lF -- "$1" "$CTL"/seed-*.txt 2>/dev/null | xargs grep -lF -- "$2" 2>/dev/null | xargs grep -lF -- "$3" >/dev/null 2>&1; }
queue() { echo "$2" >> "$CTL/$1.modes"; }

# open_request <role> <action> <run> — the newest unanswered graph request of
# the run to role:action, from the bus log.
open_request() {
  "$JQ" -rsR --arg r "$1" --arg a "$2" --arg run "$3" '
    [split("\n")[] | fromjson? ] as $m
    | ($m | map(select(.type == "response") | .reply_to)) as $done
    | $m | map(select(.type == "request" and .to == $r and .action == $a
                      and (.graph_run // "") == $run and ((.id as $i | $done | index($i)) | not)))
    | last | .id // empty' "$BD/log.jsonl" 2>/dev/null
}
has_open_request() { [ -n "$(open_request "$@")" ]; }
request_payload() { "$JQ" -rsR --arg i "$1" '[split("\n")[] | fromjson? | select(.id == $i)] | last | .payload // ""' "$BD/log.jsonl" 2>/dev/null; }
count_requests() {
  "$JQ" -rR --arg r "$1" --arg a "$2" --arg run "$3" \
    'fromjson? | select(.type == "request" and .to == $r and .action == $a and (.graph_run // "") == $run) | .id' \
    "$BD/log.jsonl" 2>/dev/null | wc -l | tr -d ' '
}

# answer <role> <action> <run> <reply> — play the role: wait for the run's
# request, consume it and reply. The request's payload is left in $LAST_REQ.
answer() {
  local role="$1" action="$2" run="$3" reply="$4" rid
  wait_until 120 has_open_request "$role" "$action" "$run" || return 1
  rid="$(open_request "$role" "$action" "$run")"
  LAST_REQ="$(request_payload "$rid")"
  AGENT_ROLE="$role" "$MUX" inbox >/dev/null 2>&1
  printf '%b' "$reply" | AGENT_ROLE="$role" "$MUX" send edit "$action" - --type response --reply-to "$rid" --no-notify >/dev/null 2>&1
}
CLEAN='0 must-fix, 0 should-fix, 0 nits, 0 docs-only — LGTM'

# --- Fixtures --------------------------------------------------------------
# The shape 50, 55 and 57 give implement, fix and review, without the spec,
# tracker and git steps around them.
cat > "$WORK/decision.json" <<'EOF'
{"name": "needs-decision-fixture", "start": "implement",
 "nodes": [
   {"id": "implement", "type": "spawn", "role": "edit", "message": "implement the fixture"},
   {"id": "decision-gate", "type": "wait_human", "never_auto_approve": true, "answers_for": "implement", "message": "The run is parked on a question."},
   {"id": "decision-record", "type": "send", "role": "plan", "action": "record-decision", "uncommitted_ok": "fixture", "message": "Record the decision: ${output:decision-gate}"},
   {"id": "build", "type": "send", "role": "build", "action": "build", "message": "build the fixture"},
   {"id": "review", "type": "send", "role": "review", "action": "review", "message": "review the fixture"},
   {"id": "docs-fix", "type": "send", "role": "plan", "action": "docs-fix", "uncommitted_ok": "fixture", "message": "clear the docs-only findings: ${output:review}"},
   {"id": "fix", "type": "spawn", "role": "edit", "message": "fix the fixture: ${failure_report}"},
   {"id": "fix-stuck-gate", "type": "wait_human", "never_auto_approve": true, "message": "The fix worker could not act: ${output:fix}"}
 ],
 "edges": [
   {"from": "implement", "to": "build"},
   {"from": "implement", "to": "decision-gate", "outcome": "needs-decision", "max_iterations": 5},
   {"from": "decision-gate", "to": "decision-record"},
   {"from": "decision-record", "to": "implement"},
   {"from": "decision-record", "to": "decision-gate", "outcome": "failure", "max_iterations": 2},
   {"from": "build", "to": "review"},
   {"from": "build", "to": "fix", "outcome": "failure"},
   {"from": "review", "to": "docs-fix", "outcome": "docs-only", "max_iterations": 3},
   {"from": "docs-fix", "to": "review"},
   {"from": "docs-fix", "to": "fix", "outcome": "failure"},
   {"from": "review", "to": "fix", "outcome": "failure"},
   {"from": "fix", "to": "build", "max_iterations": 3},
   {"from": "fix", "to": "fix-stuck-gate", "outcome": "failure", "max_iterations": 2},
   {"from": "fix-stuck-gate", "to": "fix"}
 ]}
EOF
"$JQ" '.edges |= map(select(.outcome != "needs-decision"))' "$WORK/decision.json" > "$WORK/no-edge.json"
"$JQ" '.nodes |= map(select(.id != "decision-gate" and .id != "decision-record"))
       | .edges |= map(select(.from != "decision-gate" and .from != "decision-record" and .to != "decision-gate"))
       | .name = "no-decision-road"' "$WORK/decision.json" > "$WORK/no-road.json"

# --- Daemon ----------------------------------------------------------------
"$MUX" watch "$BUS_SESSION" --poll 2 >"$WORK/daemon.log" 2>&1 &
DPID=$!
sleep 1
kill -0 "$DPID" 2>/dev/null && ok "scratch daemon running (pid $DPID)" \
  || bad "scratch daemon exited immediately: $(tail -3 "$WORK/daemon.log" 2>/dev/null)"

# --- 0. Templates ----------------------------------------------------------
echo "--- 0. the builtin templates carry the new roads and validate cleanly"
for tpl in 50-spec-to-pr 55-defect-backlog-loop 57-epic-story-loop; do
  if "$MUX" graph validate "$tpl" >"$WORK/v-$tpl.out" 2>&1 && ! grep -qi warn "$WORK/v-$tpl.out"; then
    ok "$tpl validates with no warning"
  else
    bad "$tpl validates with no warning: $(grep -iE 'warn|error' "$WORK/v-$tpl.out" | head -5 | tr '\n' ' ')"
  fi
done
"$MUX" graph export 55-defect-backlog-loop > "$WORK/55.json" 2>/dev/null
check "55 routes implement, fix, review and a failed fix to their new targets" test "$("$JQ" '[.edges[]
  | select((.from == "implement" and .to == "decision-gate" and .outcome == "needs-decision")
        or (.from == "fix" and .to == "fix-decision-gate" and .outcome == "needs-decision")
        or (.from == "review" and .to == "docs-fix" and .outcome == "docs-only")
        or (.from == "fix" and .to == "fix-stuck-gate" and .outcome == "failure"))] | length' "$WORK/55.json" 2>/dev/null)" = 4

# --- 1. A question parks the run, and the answer comes back -----------------
echo "--- 1. NEEDS-DECISION parks at decision-gate; the answer re-dispatches implement"
queue implement decide
R1="$(as_agent auto graph run --file "$WORK/decision.json" 2>&1 | started_id)"
check "run R1 started: ${R1:-none}" test -n "$R1"
check "R1 parks at decision-gate" wait_until 120 node_is "$R1" decision-gate waiting
check "build has not started" node_never_ran "$R1" build
check "the fix worker was never dispatched" node_never_ran "$R1" fix
check "the fix loop's count is unchanged" test "$(edge_fires "$R1" 'fix->build:success')" = 0
check "the gate shows the worker's question" marker_has "$R1" decision-gate "retry cap be 3 or 5"
check "the gate names the --answer command" marker_has "$R1" decision-gate "--answer"
if as_user graph approve "$R1" decision-gate >"$WORK/approve-bare.out" 2>&1; then
  bad "an approval with no answer was taken"
else
  ok "an approval with no answer is refused"
fi
check "the refusal asks for the answer" grep -qF "give the answer" "$WORK/approve-bare.out"
printf 'cap at 5, as the issue says' > "$WORK/answer.txt"
check "the user answers with --answer-file" as_user graph approve "$R1" decision-gate --answer-file "$WORK/answer.txt"
check "graph-gate-answered audit row carries the answer" has_life graph-gate-answered "$R1" "cap at 5"
check "plan is dispatched record-decision for R1" answer plan record-decision "$R1" 'Recorded under ### Decisions.\nEXIT=0'
check "the record dispatch carries the question" bash -c 'printf "%s" "$1" | grep -qF "retry cap be 3 or 5"' _ "$LAST_REQ"
check "the record dispatch carries the answer" bash -c 'printf "%s" "$1" | grep -qF "cap at 5, as the issue says"' _ "$LAST_REQ"
printf '\n### Decisions\n\n%s\n' "$LAST_REQ" >> "$REPO/spec.md"
check "the answer is in the spec as plan recorded it" grep -qF "cap at 5, as the issue says" "$REPO/spec.md"
check "implement is dispatched again" wait_until 120 seeds_at_least "$R1" 2
check "the new task carries the answer" seed_has "$R1" "THE USER ANSWERED" "cap at 5, as the issue says"
check "the answer goes to the same worker" has_life graph-spawn-reuse "$R1: implement reused worker"
check "no cancel on the way back" no_life graph-run-canceled "$R1"
check "control: the answered worker's EXIT=0 goes on to build" answer build build "$R1" 'built\nEXIT=0'
check "review follows" answer review review "$R1" "$CLEAN"
check "R1 completes" wait_until 120 run_is "$R1" complete

# --- 2. Docs-only findings go to plan --------------------------------------
echo "--- 2. an all-docs-only review goes to plan and back, not to fix"
R2="$(as_agent auto graph run --file "$WORK/decision.json" 2>&1 | started_id)"
check "run R2 started: ${R2:-none}" test -n "$R2"
check "R2 builds" answer build build "$R2" 'built\nEXIT=0'
check "R2's review reports one docs-only should-fix" \
  answer review review "$R2" '0 must-fix, 1 should-fix, 0 nits, 1 docs-only — the spec still says cap 3 (docs-only)'
check "plan is dispatched docs-fix with the review" answer plan docs-fix "$R2" 'spec brought in line\nEXIT=0'
check "the docs-fix dispatch carries the finding" bash -c 'printf "%s" "$1" | grep -qF "still says cap 3"' _ "$LAST_REQ"
check "review runs again" answer review review "$R2" "$CLEAN"
check "R2 completes" wait_until 120 run_is "$R2" complete
check "the fix worker was never dispatched" node_never_ran "$R2" fix
check "the fix loop's count is unchanged" test "$(edge_fires "$R2" 'fix->build:success')" = 0
check "review ran twice" test "$(count_requests review review "$R2")" = 2

# muxcode:control 3: a code must-fix still goes to the fix worker
# --- 3. A code finding still goes to fix; a fix that cannot act parks -------
echo "--- 3. code must-fix → fix; fix EXIT=1 → fix-stuck-gate, not a failed run"
queue fix fail
R3="$(as_agent auto graph run --file "$WORK/decision.json" 2>&1 | started_id)"
check "run R3 started: ${R3:-none}" test -n "$R3"
check "R3 builds" answer build build "$R3" 'built\nEXIT=0'
check "R3's review reports a code must-fix" answer review review "$R3" '1 must-fix, 0 should-fix, 0 nits, 0 docs-only — the cap is off by one'
check "the fix worker is dispatched and reports it cannot act" wait_until 120 node_is "$R3" fix failed
check "R3 parks at fix-stuck-gate" wait_until 60 node_is "$R3" fix-stuck-gate waiting
check "the gate names the worker's reason" marker_has "$R3" fix-stuck-gate "needs a product decision"
check "R3 is not failed" run_is "$R3" running
check "no docs-fix was dispatched" test "$(count_requests plan docs-fix "$R3")" = 0
as_user graph cancel "$R3" >/dev/null 2>&1

# --- 4. A worker's spec change ---------------------------------------------
echo "--- 4. spec-change reaches plan as the run's; owned plan work is refused naming it"
queue implement specchange
R4="$(as_agent auto graph run --file "$WORK/decision.json" 2>&1 | started_id)"
check "run R4 started: ${R4:-none}" test -n "$R4"
check "R4's build is dispatched (implement finished)" wait_until 120 has_open_request build build "$R4"
check "the worker's spec-change send succeeded" test "$(cat "$CTL/spec-change.rc" 2>/dev/null)" = 0
SPEC_ORIGIN="$("$JQ" -rR 'fromjson? | select(.to == "plan" and .action == "spec-change") | .origin_run // ""' "$BD/log.jsonl" 2>/dev/null | tail -1)"
check "plan received the spec-change stamped as R4's (origin_run=${SPEC_ORIGIN:-none})" test "$SPEC_ORIGIN" = "$R4"
check "no graph-authority-refused row for the spec-change" not has_life graph-authority-refused "spec-change"
W4="$(node_field "$R4" implement task_id)"
if AGENT_ROLE="$W4" MUXCODE_CROSS_TREE_GUARD=0 "$MUX" send plan record-decision "worker records its own decision" \
   --force --no-notify >"$WORK/owned.out" 2>&1; then
  bad "the worker's plan:record-decision was delivered — the run owns it"
else
  ok "the worker's plan:record-decision is refused (the run owns it)"
fi
check "the refusal names the spec-change road" grep -qF "muxcode send plan spec-change" "$WORK/owned.out"
check "R4 builds" answer build build "$R4" 'built\nEXIT=0'
check "R4 reviews" answer review review "$R4" "$CLEAN"
check "R4 completes" wait_until 120 run_is "$R4" complete

# --- 5. Two replies --------------------------------------------------------
echo "--- 5. a double reply is held or stands, never stranded"
queue implement twice
R5="$(as_agent auto graph run --file "$WORK/decision.json" 2>&1 | started_id)"
check "run R5 started: ${R5:-none}" test -n "$R5"
r5_settled() { held "$R5" implement || has_open_request build build "$R5"; }
check "R5 is parked at a hold or its first verdict went on to build" wait_until 120 r5_settled
if held "$R5" implement; then
  check "the hold names both verdicts" marker_has "$R5" implement "disagree"
else
  check "the later contradicting reply parks the run" wait_until 60 held "$R5" implement
fi
check "a running R5 has its hold in place — never running with no hold" bash -c \
  "[ -f '$BD/graphs/$R5/approvals/implement.pending' ] || [ \"\$('$JQ' -r '.state' '$BD/graphs/$R5/run.json')\" != running ]"
as_user graph cancel "$R5" >/dev/null 2>&1

# --- 6. No verdict: the hold quotes the reply and offers --redo -------------
echo "--- 6. no verdict → hold quoting the reply; --redo re-dispatches implement"
queue implement none
queue implement hold # the re-dispatched worker stays busy, so build can only start from an accept
R6="$(as_agent auto graph run --file "$WORK/decision.json" 2>&1 | started_id)"
check "run R6 started: ${R6:-none}" test -n "$R6"
check "implement is held" wait_until 120 held "$R6" implement
check "the hold quotes the worker's reply" marker_has "$R6" implement "disagree on the cap"
check "the hold offers --redo" marker_has "$R6" implement "--redo"
check "edit was told (graph-approval names R6 and --redo)" bash -c \
  "'$JQ' -rR 'fromjson? | select(.to == \"edit\" and .action == \"graph-approval\") | .payload' '$BD/log.jsonl' | grep -F '$R6' | grep -qF -- '--redo'"
check "the user sends it back with --redo" as_user graph approve "$R6" implement --redo
check "implement is dispatched again" wait_until 120 seeds_at_least "$R6" 2
check "build was not started by the redo" node_never_ran "$R6" build
check "graph-unverified-redo row names R6" has_life graph-unverified-redo "$R6"
as_user graph cancel "$R6" >/dev/null 2>&1

# --- 7. Negative controls on the template -----------------------------------
echo "--- 7. without its edge the gate fails validation; with no road, a hold"
if "$MUX" graph validate "$WORK/no-edge.json" >"$WORK/no-edge.out" 2>&1; then
  bad "a decision gate with no needs-decision edge validated"
else
  ok "a decision gate with no needs-decision edge fails validation"
fi
check "the error names the missing route" grep -qF "no edge routes" "$WORK/no-edge.out"
queue implement decide
R7="$(as_agent auto graph run --file "$WORK/no-road.json" 2>&1 | started_id)"
check "run R7 (no decision road) started: ${R7:-none}" test -n "$R7"
check "the question parks implement on a decision hold" wait_until 120 held "$R7" implement
check "the hold's reason is needs-decision" test "$(marker_reason "$R7" implement)" = needs-decision
check "build was not started — a question is never success" node_never_ran "$R7" build
check "R7 is not failed" run_is "$R7" running
check "graph status names the held node" bash -c "'$MUX' graph status '$R7' 2>/dev/null | grep -qF 'Held for a person: implement'"

# --- Coverage floor --------------------------------------------------------
# 1 build + 1 daemon + 4 templates + 20 question/answer + 10 docs-only
# + 8 code finding + 10 spec-change + 4 double reply + 9 no verdict
# + 8 template controls = 75. A section that dies early runs fewer, and a
# green summary over a short run is the failure this floor catches.
FLOOR=77
total=$((pass + fail))
if [ "$total" -ge "$FLOOR" ]; then
  ok "coverage floor met ($total checks executed)"
else
  bad "coverage floor NOT met — only $total checks executed, want >= $FLOOR (a skipped section must not report green)"
fi

echo ""
echo "  ${pass} passed, ${fail} failed"
[ "$fail" -eq 0 ] || exit 1
exit 0
