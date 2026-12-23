#!/usr/bin/env bash
# Integration test for MUX-268: a retried story loop gets back in over its own
# uncommitted work, and never over a stranger's.
#
# Covers, on a real scratch daemon, a real git checkout and real tmux worker
# windows:
#   0. The builtin 57 validates, and carries the new roads: preflight's failure
#      to tree-retried, tree-gate (never_auto_approve, adopts_tree) back to
#      preflight, and run-gate's retry_keeps_approval.
#   1. The worker edits a build file by a Write call and plan writes the story's
#      spec, both through the real tool hooks, then the run stops at build. Both
#      are the run's own (graph own-writes; graph status names the worker's
#      node). The user's retry from preflight keeps run-gate (graph-retry-gate-
#      kept, no graph-retry-regated), preflight finds only the run's own work,
#      and implement runs again on the story.
#   2. Negative control: the worker's reinstall refreshed the lockfile without
#      naming it, and a person edited an unrelated file — neither is the run's
#      own. The retry parks at tree-gate listing exactly those two and never
#      reaches implement; cancelling stops the run with the tree untouched. A
#      later retry's approval adopts them (graph-own-work-adopted names both)
#      and implement runs. The stash stays empty and the file unchanged.
#   3. Control (D4): the same retry made by an agent re-arms run-gate, whose
#      prompt says why it is asked again.
#   4. Negative control: a fresh launch on a dirty tree stops — run failed,
#      tree-gate and implement never reached.
#
# DEVIATION: the run drives a fixture graph, not the whole 57 loop. Its
# run-gate, preflight, tree-retried and tree-gate are copied verbatim from
# `muxcode graph export 57-epic-story-loop`; preflight goes straight to a spawn
# implement and a build, standing in for select, the branch steps and the
# story's work. The commit agent's preflight is played by the script, doing
# what its message prescribes: git status minus `muxcode graph own-writes`.
#
# ISOLATION: scratch BUS_SESSION, bus dir, HOME, config, lifecycle log, git
# repo and a private tmux server. The binary is built from this tree into $WORK
# (MUXCODE_BIN overrides) — nothing is written into the checkout. Workers run a
# stub agent; no real AI CLI is launched.
#
# REQUIRES: go, git, tmux, jq. ~2 minutes.
#
# Usage: bash scripts/test-graph-retry-own-work.sh
#        MUXCODE_TEST_KEEP=1 bash scripts/test-graph-retry-own-work.sh   # keep WORK
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # commit and build are played from their inboxes, which no window shows (MUX-145)

for tool in tmux jq go git; do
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
export BUS_SESSION="retry-own-work-$$"
WORK="/tmp/retry-own-work-$$"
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
require_muxcode_version "$MUX" v0.1.0 MUX-268 || { echo "  FAIL  binary precondition not met"; rm -rf "$WORK"; exit 1; }
cd "$WORK" || { echo "  FAIL  cannot cd to scratch dir $WORK"; exit 1; }

# --- Isolation -------------------------------------------------------------
export HOME="$WORK/home"
mkdir -p "$HOME/.config/muxcode/agents"
: > "$HOME/.config/muxcode/config"
printf -- '---\ndescription: Fixture worker for test-graph-retry-own-work\n---\nStub.\n' \
  > "$HOME/.config/muxcode/agents/code-editor.md"
export MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_CONFIG="$WORK/config"
echo "MUXCODE_SPAWN_MAX_WORKERS=8" > "$MUXCODE_CONFIG"
export MUXCODE_TMP_CLEANUP_THRESHOLD=0
export MUXCODE_BRANCH_TIME_DISABLE=1
export MUXCODE_DEDUP_WINDOW=0
export MUXCODE_SESSION_REPO_DIR="$REPO"
export MUXCODE_STUCK_RELOAD_DISABLE=1
export MUXCODE_PERMBLOCK_WATCHDOG_DISABLE=1
export MUXCODE_FORCE_RESPOND_DISABLE=1
export GIT_CONFIG_GLOBAL="$WORK/gitconfig" GIT_CONFIG_NOSYSTEM=1
unset MUXCODE_SPAWN_MAX_WORKERS MUXCODE_SPAWN_IDLE_SECS AGENT_ROLE BUS_ROLE MUXCODE_GATE_AUTHORITY_ROLES
git config --global user.email "muxcode-test@example.invalid"
git config --global user.name "muxcode-test"
git config --global init.defaultBranch main
BD="$(muxcode_bus_dir "$MUX" "$BUS_SESSION")" || exit 1
LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/${BUS_SESSION}.log"

git -C "$REPO" init -q
mkdir -p "$REPO/docs/requirements/drafts"
printf '.muxcode/\n' > "$REPO/.gitignore"
printf 'packages: []\n' > "$REPO/pnpm-workspace.yaml"
printf 'lockfileVersion: 9\n' > "$REPO/pnpm-lock.yaml"
touch "$REPO/docs/requirements/drafts/.keep"
git -C "$REPO" add -A && git -C "$REPO" commit -q -m "fixture base"

# hooked_write <role> <path> <content> — a Write tool call as a Claude agent
# makes it: the guard hook, the write, the post hook. Only a call made this way
# is evidence that the file is the run's own (MUX-268 D1).
HOOKED_WRITE='hooked_write() {
  local tid="toolu_$$_$RANDOM$RANDOM"
  "$JQ" -cn --arg p "$2" --arg c "$3" --arg id "$tid" \
    "{hook_event_name: \"PreToolUse\", tool_name: \"Write\", tool_use_id: \$id, tool_input: {file_path: \$p, content: \$c}}" \
    | AGENT_ROLE="$1" "$MUX" hook guard >/dev/null 2>&1
  printf "%b" "$3" > "$2"
  "$JQ" -cn --arg p "$2" --arg c "$3" --arg id "$tid" \
    "{hook_event_name: \"PostToolUse\", tool_name: \"Write\", tool_use_id: \$id, tool_input: {file_path: \$p, content: \$c}, tool_response: {}}" \
    | AGENT_ROLE="$1" "$MUX" hook analyze >/dev/null 2>&1
}'
eval "$HOOKED_WRITE"

# The stub worker: one reply per seed. Mode "work" edits the workspace file by
# a Write call; mode "reinstall" refreshes the lockfile as a command's side
# effect, naming no file.
{
  printf '#!/usr/bin/env bash\nMUX=%q\nJQ=%q\nCTL=%q\nREPO=%q\n' "$MUX" "$JQ" "$CTL" "$REPO"
  printf '%s\n' "$HOOKED_WRITE"
  cat <<'STUB'
pop_mode() {
  local f="$CTL/implement.modes" m=""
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
        printf '%s' "$line" | "$JQ" -r '.payload' > "$CTL/seed-$id.txt"
        case "$(pop_mode)" in
          work)
            hooked_write "$AGENT_ROLE" "$REPO/pnpm-workspace.yaml" 'packages:\n  - app\n'
            reply 'story work done\nEXIT=0' ;;
          reinstall)
            printf 'lockfileVersion: 9\npackages: {app: {}}\n' > "$REPO/pnpm-lock.yaml"
            reply 'reinstalled\nEXIT=0' ;;
          *) reply 'nothing left to change\nEXIT=0' ;;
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
         MUXCODE_SESSION_REPO_DIR MUXCODE_TMP_CLEANUP_THRESHOLD MUXCODE_BRANCH_TIME_DISABLE MUXCODE_DEDUP_WINDOW \
         GIT_CONFIG_GLOBAL GIT_CONFIG_NOSYSTEM PATH; do
  tmux set-environment -t "$BUS_SESSION" "$v" "${!v}"
done
for v in MUXCODE_SPAWN_MAX_WORKERS MUXCODE_SPAWN_IDLE_SECS AGENT_ROLE; do
  tmux set-environment -t "$BUS_SESSION" -r "$v"
done
"$MUX" init >/dev/null 2>&1

# --- Helpers ---------------------------------------------------------------
started_id() { grep -o 'Started run [^ ]*' | awk '{print $3}'; }

# as_user runs muxcode through `tmux run-shell`, whose ancestry holds no agent
# runtime, so the act it makes is really the user's (BusActorVerified).
as_user() {
  local out="$WORK/as-user.out"
  rm -f "$out" "$out.rc"
  tmux run-shell -t "$BUS_SESSION" "cd '$WORK' && env -u AGENT_ROLE -u BUS_ROLE HOME='$HOME' PATH='$PATH' \
MUXCODE_CONFIG='$MUXCODE_CONFIG' MUXCODE_LIFECYCLE_LOG_DIR='$MUXCODE_LIFECYCLE_LOG_DIR' \
BUS_SESSION='$BUS_SESSION' MUXCODE_SESSION_REPO_DIR='$REPO' MUXCODE_DEDUP_WINDOW=0 \
GIT_CONFIG_GLOBAL='$GIT_CONFIG_GLOBAL' GIT_CONFIG_NOSYSTEM=1 \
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
node_never_ran() { case "$(node_field "$1" "$2" state)" in ""|pending|ready) [ -z "$(node_field "$1" "$2" task_id)" ] ;; *) return 1 ;; esac; }
marker_has() { grep -qF -- "$3" "$BD/graphs/$1/approvals/$2.pending" 2>/dev/null; }

life() { "$JQ" -rR --arg e "$1" 'fromjson? | select(.event == $e) | .detail // ""' "$LIFELOG" 2>/dev/null; }
has_life() {
  local rows ev="$1"; shift
  rows="$(life "$ev")"
  local s
  for s in "$@"; do rows="$(printf '%s\n' "$rows" | grep -F -- "$s")"; done
  [ -n "$rows" ]
}
no_life() { ! has_life "$@"; }

seeds_for() { grep -lF -- "$1" "$CTL"/seed-*.txt 2>/dev/null | wc -l | tr -d ' '; }
seeds_at_least() { [ "$(seeds_for "$1")" -ge "$2" ]; }
queue() { echo "$1" >> "$CTL/implement.modes"; }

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

# preflight <run> — play the commit agent's preflight as its message
# prescribes: git status, minus the files `muxcode graph own-writes` names.
# The files left over are in $FOREIGN; any fails it.
preflight() {
  local run="$1" rid id own
  wait_until 120 has_open_request commit pr-read "$run" || return 1
  rid="$(open_request commit pr-read "$run")"
  id="$(request_payload "$rid" | grep -o 'graph own-writes [A-Za-z0-9._-]*' | head -1 | awk '{print $3}')"
  own="$WORK/own-writes"
  : > "$own"
  [ -n "$id" ] && "$MUX" graph own-writes "$id" > "$own" 2>/dev/null
  FOREIGN="$(git -C "$REPO" status --porcelain --untracked-files=all | while IFS= read -r l; do
    grep -qxF -- "${l:3}" "$own" || printf '%s ' "${l:3}"; done)"
  AGENT_ROLE=commit "$MUX" inbox >/dev/null 2>&1
  local verdict="EXIT=0"
  [ -n "$FOREIGN" ] && verdict="files this run did not write: $FOREIGN\nEXIT=1"
  printf 'On main. ON-MAIN\n%b' "$verdict" \
    | AGENT_ROLE=commit "$MUX" send edit pr-read - --type response --reply-to "$rid" --no-notify >/dev/null 2>&1
}

stash_empty() { [ -z "$(git -C "$REPO" stash list)" ]; }
stray_unchanged() { [ "$(cat "$REPO/stray.txt" 2>/dev/null)" = "a person's unrelated edit" ]; }

# --- Fixtures --------------------------------------------------------------
"$MUX" graph export 57-epic-story-loop > "$WORK/57.json" 2>/dev/null
"$JQ" '{name: "retry-own-work-fixture", start: "run-gate",
  nodes: ([.nodes[] | select(.id == "run-gate" or .id == "preflight" or .id == "tree-retried" or .id == "tree-gate")]
    + [{id: "implement", type: "spawn", role: "edit", message: "implement the story"},
       {id: "build", type: "send", role: "build", action: "build", message: "build the story"}]),
  edges: ([.edges[] | select(.from == "run-gate" or .from == "tree-retried" or .from == "tree-gate"
                             or (.from == "preflight" and .outcome == "failure"))]
    + [{from: "preflight", to: "implement"}, {from: "implement", to: "build"}])}' \
  "$WORK/57.json" > "$WORK/fixture.json"

# --- Daemon ----------------------------------------------------------------
"$MUX" watch "$BUS_SESSION" --poll 1 >"$WORK/daemon.log" 2>&1 &
DPID=$!
sleep 1
kill -0 "$DPID" 2>/dev/null && ok "scratch daemon running (pid $DPID)" \
  || bad "scratch daemon exited immediately: $(tail -3 "$WORK/daemon.log" 2>/dev/null)"

# --- 0. Template -------------------------------------------------------------
echo "--- 0. 57 carries the retry roads and validates"
if "$MUX" graph validate 57-epic-story-loop >"$WORK/v57.out" 2>&1 && ! grep -qi warn "$WORK/v57.out"; then
  ok "57-epic-story-loop validates with no warning"
else
  bad "57-epic-story-loop validates with no warning: $(grep -iE 'warn|error' "$WORK/v57.out" | head -5 | tr '\n' ' ')"
fi
check "57 routes a failed preflight to tree-retried, then tree-gate, back to preflight" test "$("$JQ" '[.edges[]
  | select((.from == "preflight" and .to == "tree-retried" and .outcome == "failure")
        or (.from == "tree-retried" and .to == "tree-gate" and (.outcome // "success") == "success")
        or (.from == "tree-gate" and .to == "preflight"))] | length' "$WORK/57.json")" = 3
check "tree-gate is never_auto_approve and adopts_tree" test "$("$JQ" -r '.nodes[] | select(.id == "tree-gate") | "\(.never_auto_approve) \(.adopts_tree)"' "$WORK/57.json")" = "true true"
check "run-gate keeps its approval across the user's retry" test "$("$JQ" -r '.nodes[] | select(.id == "run-gate") | .retry_keeps_approval' "$WORK/57.json")" = true
check "the fixture graph validates" "$MUX" graph validate "$WORK/fixture.json"

# --- 1. The run's own work passes a retry ------------------------------------
echo "--- 1. a run stopped mid-story is retried over its own uncommitted work"
R1="$(as_user graph run --file "$WORK/fixture.json" PBP1-5337 | started_id)"
check "run R1 started: ${R1:-none}" test -n "$R1"
check "R1 waits at run-gate" wait_until 60 node_is "$R1" run-gate waiting
as_user graph approve "$R1" run-gate >/dev/null
check "launch preflight on a clean tree passes" preflight "$R1"
queue work
queue reinstall
check "implement runs the story's work" wait_until 120 seeds_at_least "$R1" 1
SPEC="$REPO/docs/requirements/drafts/PBP1-1-story.md"
hooked_write plan "$SPEC" '# PBP1-1: story\n\n## Decisions\n- the user answered: cap at 5\n'
check "the run stops at build" answer build build "$R1" 'build failed: missing package\nEXIT=1'
check "R1 failed" wait_until 60 run_is "$R1" failed
"$MUX" graph own-writes "$R1" > "$WORK/own1.out" 2>&1
check "the worker's Write is the run's own" grep -qxF pnpm-workspace.yaml "$WORK/own1.out"
check "plan's spec write is the run's own" grep -qxF docs/requirements/drafts/PBP1-1-story.md "$WORK/own1.out"
"$MUX" graph status "$R1" > "$WORK/status1.out" 2>&1
check "graph status lists the worker's file under its node" grep -qF "pnpm-workspace.yaml (implement)" "$WORK/status1.out"
as_user graph retry "$R1" --from preflight > "$WORK/retry1.out"
check "the user's retry is accepted" grep -qF "retrying from preflight" "$WORK/retry1.out"
check "run-gate's approval is kept" has_life graph-retry-gate-kept "$R1" "run-gate"
check "no gate is re-armed" no_life graph-retry-regated "$R1"
check "preflight passes the run's own work" preflight "$R1"
check "nothing foreign was found" test -z "$FOREIGN"
check "implement runs again on the same story" wait_until 120 seeds_at_least "$R1" 2
check "R1 builds again" answer build build "$R1" 'build failed again\nEXIT=1'
check "R1 failed again" wait_until 60 run_is "$R1" failed

# --- 2. Files the run cannot attribute park the retry ------------------------
echo "--- 2. negative control: an unrelated file, and a side effect, park the retry"
printf "a person's unrelated edit" > "$REPO/stray.txt"
"$MUX" graph own-writes "$R1" > "$WORK/own2.out" 2>&1
check "the reinstall's lockfile, changed without being named, is not the run's own" not grep -qxF pnpm-lock.yaml "$WORK/own2.out"
as_user graph retry "$R1" --from preflight > /dev/null
check "preflight fails on the files the run cannot attribute" preflight "$R1"
check "the failure names stray.txt" bash -c '[[ "$1" == *stray.txt* ]]' _ "$FOREIGN"
check "R1 parks at tree-gate" wait_until 60 node_is "$R1" tree-gate waiting
check "the gate lists exactly the lockfile and stray.txt" marker_has "$R1" tree-gate "adopts exactly these files, at their content now: pnpm-lock.yaml, stray.txt."
check "implement was not run again" test "$(seeds_for "$R1")" = 2
as_user graph cancel "$R1" > /dev/null
check "stop: cancelling ends R1" wait_until 60 run_is "$R1" canceled
check "stop leaves stray.txt unchanged" stray_unchanged
check "stop leaves the run's own work in the tree" grep -qF "app" "$REPO/pnpm-workspace.yaml"
check "nothing was stashed" stash_empty
as_user graph retry "$R1" --from preflight > /dev/null
check "a later retry's preflight fails on it again" preflight "$R1"
check "R1 parks at tree-gate again" wait_until 60 node_is "$R1" tree-gate waiting
as_user graph approve "$R1" tree-gate > /dev/null
check "graph-own-work-adopted names both files" wait_until 60 has_life graph-own-work-adopted "$R1: tree-gate approved by user" "pnpm-lock.yaml, stray.txt"
"$MUX" graph own-writes "$R1" > "$WORK/own-adopted.out" 2>&1
check "D2: the adopted files are in the record the story's commit carries" \
  bash -c 'grep -qxF pnpm-lock.yaml "$1" && grep -qxF stray.txt "$1"' _ "$WORK/own-adopted.out"
check "D2: the gate committed nothing — HEAD is still the fixture base" \
  test "$(git -C "$REPO" log -1 --format=%s)" = "fixture base"
check "preflight passes the adopted file" preflight "$R1"
check "nothing foreign remains" test -z "$FOREIGN"
check "implement runs after the adoption" wait_until 120 seeds_at_least "$R1" 3
check "adoption leaves stray.txt unchanged" stray_unchanged
check "nothing was stashed after adoption" stash_empty
check "R1 builds" answer build build "$R1" 'build failed\nEXIT=1'
check "R1 failed" wait_until 60 run_is "$R1" failed

# --- 3. An agent's retry asks again -------------------------------------------
echo "--- 3. control: an agent's retry asks run-gate again, saying why"
AGENT_ROLE=edit "$MUX" graph retry "$R1" --from preflight > "$WORK/retry3.out" 2>&1
check "the agent's retry re-arms run-gate" grep -qF 'gate "run-gate"' "$WORK/retry3.out"
check "graph-retry-gate-asked names edit" has_life graph-retry-gate-asked "$R1" "made by edit"
check "run-gate waits again" wait_until 60 node_is "$R1" run-gate waiting
check "the gate says why it asks again" marker_has "$R1" run-gate "Asked again after a retry: the retry was made by edit"
as_user graph cancel "$R1" > /dev/null
wait_until 60 run_is "$R1" canceled

# --- 4. A fresh launch on a dirty tree stops ------------------------------------
echo "--- 4. negative control: a fresh launch on a dirty tree stops"
R2="$(as_user graph run --file "$WORK/fixture.json" PBP1-5337 | started_id)"
check "run R2 started: ${R2:-none}" test -n "$R2"
check "R2 waits at run-gate" wait_until 60 node_is "$R2" run-gate waiting
as_user graph approve "$R2" run-gate >/dev/null
check "R2's preflight fails on files it did not write" preflight "$R2"
check "R2 fails — a fresh launch stops" wait_until 60 run_is "$R2" failed
check "R2 never reached tree-gate" node_never_ran "$R2" tree-gate
check "R2 never reached implement" node_never_ran "$R2" implement
check "the stop quotes preflight's file list" bash -c '[[ "$1" == *stray.txt* ]]' _ "$(node_field "$R2" tree-retried output)"
check "R2 leaves stray.txt unchanged" stray_unchanged
check "R2 stashed nothing" stash_empty

FLOOR=59
echo
echo "=== test-graph-retry-own-work: $pass passed, $fail failed ==="
if [ "$pass" -lt "$FLOOR" ]; then
  echo "  FAIL  coverage floor: $pass checks passed, expected at least $FLOOR"
  exit 1
fi
[ "$fail" -eq 0 ]
