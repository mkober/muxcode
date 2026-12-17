#!/usr/bin/env bash
# Integration test for MUX-259: a git step of 55-defect-backlog-loop or
# 50-spec-to-pr that finishes with nothing proving its outcome — a reply with
# no EXIT=<n> and no history row to testify — parks at a never_auto_approve
# hold for a person, instead of taking the generic unverified hold whose
# release follows the success road (on a 55 --auto-approve run, released by
# the daemon itself).
#
# Hermetic: muxcode built from the tree (MUXCODE_UNVERIFIED_GIT_STEPS_BIN
# overrides the binary under test), scratch HOME, git config, state, lifecycle
# log and bus, one scratch daemon per scenario on a private tmux server, and
# per scenario a bare origin and a work clone holding a one-phase fixture spec.
#
# Every agent is a stand-in this script plays from its inbox, answering each
# daemon dispatch whose Origin line names a graph run and node. A git step
# armed with unproven <node> answers once with its report and no EXIT line —
# the commit stand-in writes no history row, so nothing testifies either way.
#
# DEVIATION: the runs drive the builtins exported by `muxcode graph export`,
# with their spawn nodes (implement, fix, criteria, pr-fix) turned into send
# nodes to edit — a spawn launches a real agent window and AI CLI, which a
# hermetic script must not do (as in test-epic-story-loop.sh). Every other
# node, edge, gate, cap and message is the builtin's.
#
#   0  both builtins and their spawn-free copies validate; so does the
#      negative control's copy of 55, with its git steps' unknown edges and
#      *-unverified holds stripped
#   A  55 --auto-approve, launched as the user: an unproven ship parks at
#      ship-stuck-gate with its report, issue-pr-opened is never dispatched
#      and no auto-approve row releases the gate; the user's approval retries
#      ship and the run goes on; an unproven merge parks at merge-unverified
#      and select is not dispatched again until the user approves; the run
#      then completes
#   B  positive control: the same run with every reply proven completes and
#      parks at no gate — every approval in the log is auto-approve's
#   C  negative control: the stripped 55 goes past the unproven ship to
#      issue-pr-opened with no person, so A's checks can fail
#   E  one defect budget: a backlog ranking one defect, with a second spec
#      waiting, starts no second defect after an approved unproven merge;
#      negative control: with the budget's cap removed, leaving only the two
#      return edges' caps, the same run works two
#   D  50, plain run: an unproven commit parks at commit-unverified, and its
#      approval goes on to tracker-phase-done without re-implementing the
#      phase; an unproven push-pr parks at push-pr-unverified with its report
#      and tracker-pr-opened is never dispatched
#
# Usage: bash scripts/test-unverified-git-steps.sh
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # agents are played by reading their inboxes (MUX-145)

PASS=0
FAIL=0
EXPECTED_PASS=31

for t in jq go tmux git; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/unverified-git-XXXXXX)
. "$REPO_ROOT/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
DPIDS=""
RPID=""
cleanup() {
  local p
  [ -n "$RPID" ] && kill "$RPID" 2>/dev/null
  for p in $DPIDS; do kill "$p" 2>/dev/null; done
  private_tmux_kill
  cd / 2>/dev/null
  [ "${MUXCODE_TEST_KEEP:-}" = 1 ] && { echo "  (kept for diagnosis: $WORK)"; return; }
  rm -rf "$WORK"
}
trap cleanup EXIT
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; dump_diag; }
check() { if eval "$1"; then ok "$2"; else fail "$2${3:+ — $3}"; fi; }
skip_n() { local i; for ((i = 0; i < $2; i++)); do fail "$1: (skipped)"; done; }

# dump_diag — on a scenario's first failure, every node its runs touched and
# the stand-ins' log.
DUMPED=""
dump_diag() {
  local d f
  [ -n "${BD:-}" ] && [ "$DUMPED" != "$BD" ] || return 0
  DUMPED=$BD
  echo "  --- diagnostic dump ($BUS_SESSION) ---"
  for d in "$BD"/graphs/*/; do
    for f in "$d"nodes/*.json; do
      [ -f "$f" ] && jq -r 'select(.state != "pending") | "    \(.node_id) \(.state) \(.outcome // "") \((.output // "") | .[0:140] | gsub("\n"; " "))"' "$f" 2>/dev/null
    done
  done
  tail -n 12 "$S/responder.log" 2>/dev/null | sed 's/^/    responder: /'
  grep -E '"level":"(warn|error)"' "$LOG" 2>/dev/null | tail -n 6 | cut -c1-300 | sed 's/^/    log: /'
  echo "  --- end diagnostic ---"
}

# --- Build -----------------------------------------------------------------
mkdir -p "$WORK/bin"
if [ -n "${MUXCODE_UNVERIFIED_GIT_STEPS_BIN:-}" ]; then
  MUX="$(cd "$(dirname "$MUXCODE_UNVERIFIED_GIT_STEPS_BIN")" && pwd)/$(basename "$MUXCODE_UNVERIFIED_GIT_STEPS_BIN")"
else
  (cd "$REPO_ROOT/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode" .) \
    || { echo "SKIP: go build muxcode failed"; exit 2; }
  MUX="$WORK/bin/muxcode"
fi

# --- Isolation -------------------------------------------------------------
export BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/global-memory"
cd "$WORK" || exit 1
export HOME="$WORK/home"
mkdir -p "$HOME/.config/muxcode"
export XDG_STATE_HOME="$HOME/.local/state"
export MUXCODE_BUS_BASE="$WORK/bus"
unset MUXCODE_BUS_DIR TMUX
export MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
: >"$WORK/empty-config"
export MUXCODE_CONFIG="$WORK/empty-config"
export MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_DEDUP_WINDOW=0
export GIT_CONFIG_GLOBAL="$WORK/gitconfig" GIT_CONFIG_NOSYSTEM=1
git config --global user.email "muxcode-test@example.invalid"
git config --global user.name "muxcode-test"
git config --global init.defaultBranch main
unset MUXCODE_ATLASSIAN_AUTHORITY_ROLES MUXCODE_COMMIT_AUTHORITY_ROLES MUXCODE_GATE_AUTHORITY_ROLES 2>/dev/null || true

CLEAN_REVIEW="0 must-fix, 0 should-fix, 0 nits. Reviewed. EXIT=0"

# The builtins with their spawn nodes as sends to edit — see DEVIATION above.
spawn_free() { jq '.nodes |= map(if .type == "spawn" then .type = "send" | .action = "g-work" else . end)'; }
"$MUX" graph export 55-defect-backlog-loop 2>/dev/null | spawn_free >"$WORK/loop55.json"
"$MUX" graph export 50-spec-to-pr 2>/dev/null | spawn_free >"$WORK/spec50.json"
# The negative control: 55 as it was before MUX-259 — no git step routes
# unknown anywhere, and the holds only those edges reach are gone.
jq '([.nodes[] | select(.role == "commit" and .action != "pr-read" and .action != "comment") | .id]) as $git
  | .nodes |= map(select(.id | endswith("-unverified") | not))
  | .edges |= map(select(((.from | IN($git[])) and .outcome == "unknown" or (.from | endswith("-unverified")) or (.to | endswith("-unverified"))) | not))' \
  "$WORK/loop55.json" >"$WORK/loop55-stripped.json"

# --- Fixture repos ---------------------------------------------------------
# new_repo <scenario> <55|50> — a bare origin and the work clone the session
# runs in, holding a one-phase fixture spec: for 55 a ranked defect in the
# backlog with a tracking issue, for 50 an active draft on its own branch.
new_repo() {
  S="$WORK/s-$1"
  mkdir -p "$S"
  git init -q --bare "$S/origin.git"
  git clone -q "$S/origin.git" "$S/repo" 2>/dev/null
  S_REPO="$S/repo"
  mkdir -p "$S_REPO/docs/requirements/backlog" "$S_REPO/docs/requirements/drafts" "$S_REPO/docs/requirements/completed"
  printf '.muxcode/\n' >"$S_REPO/.gitignore"
  touch "$S_REPO/docs/requirements/drafts/.keep" "$S_REPO/docs/requirements/completed/.keep"
  if [ "$2" = 55 ]; then
    SPEC_NAME=MUX-901-fixture-defect.md
    fixture_spec MUX-901 '**Tracking:** [o/r#7](https://github.com/o/r/issues/7)' >"$S_REPO/docs/requirements/backlog/$SPEC_NAME"
    printf '# Backlog\n\n### Defects — prioritized\n\n| # | Defect | Depends on |\n|---|--------|------------|\n| 1 | [MUX-901](%s) | — |\n\n### Parked\n' \
      "$SPEC_NAME" >"$S_REPO/docs/requirements/backlog/backlog.md"
  else
    SPEC_NAME=MUX-902-fixture-spec.md
    fixture_spec MUX-902 '' >"$S_REPO/docs/requirements/drafts/$SPEC_NAME"
  fi
  git -C "$S_REPO" add -A
  git -C "$S_REPO" commit -q -m "fixture base"
  git -C "$S_REPO" push -q origin main
  [ "$2" = 50 ] && git -C "$S_REPO" switch -q -c MUX-902-fixture-spec
  : >"$S/dispatches"
}

# fixture_spec <id> <tracking line> — a one-phase spec with one open step.
fixture_spec() {
  printf '# %s: Fixture\n\n%s\n\n## Implementation\n\n### Phase 1: Work\n- [ ] Do the work\n\n### Phase 2: Integration test\n- [ ] Run it\n\n## Status\n\nIn Progress\n' "$1" "$2"
}

# unproven <node>… — each named git step answers its next dispatch with its
# report and no EXIT line.
unproven() { local n; for n in "$@"; do touch "$S/unproven-$n"; done; }

# --- Session -----------------------------------------------------------------
use_bus() {
  export BUS_SESSION="unverified-$1-$$" MUXCODE_SESSION_REPO_DIR="$S_REPO"
  LOG="$MUXCODE_LIFECYCLE_LOG_DIR/$BUS_SESSION.log"
  tmux new-session -d -s "$BUS_SESSION" -n edit -x 120 -y 30 -c "$WORK" 2>/dev/null
  "$MUX" init >/dev/null 2>&1
  "$MUX" watch "$BUS_SESSION" --poll 1 >"$WORK/daemon-$1.log" 2>&1 &
  DPIDS="$DPIDS $!"
  BD="$("$MUX" bus-dir "$BUS_SESSION")"
  [ -n "$RPID" ] && kill "$RPID" 2>/dev/null
  responder >"$S/responder.log" 2>&1 &
  RPID=$!
}

# as_user ARGS… — muxcode where no agent runtime is an ancestor
# (BusActorVerified): through tmux run-shell, in the session repo.
as_user() {
  local out="$WORK/as-user.out"
  rm -f "$out" "$out.rc"
  tmux run-shell -t "$BUS_SESSION" "cd '$S_REPO' && env -u AGENT_ROLE -u BUS_ROLE HOME='$HOME' \
XDG_STATE_HOME='$XDG_STATE_HOME' MUXCODE_BUS_BASE='$MUXCODE_BUS_BASE' MUXCODE_CONFIG='$MUXCODE_CONFIG' \
MUXCODE_LIFECYCLE_LOG_DIR='$MUXCODE_LIFECYCLE_LOG_DIR' BUS_SESSION='$BUS_SESSION' \
MUXCODE_SESSION_REPO_DIR='$S_REPO' MUXCODE_DEDUP_WINDOW=0 MUXCODE_CONSUMER_GUARD=0 \
BUS_MEMORY_DIR='$BUS_MEMORY_DIR' BUS_GLOBAL_MEMORY_DIR='$BUS_GLOBAL_MEMORY_DIR' \
GIT_CONFIG_GLOBAL='$GIT_CONFIG_GLOBAL' GIT_CONFIG_NOSYSTEM=1 \
MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_TMP_CLEANUP_THRESHOLD=0 '$MUX' $* >'$out' 2>&1; echo \$? >'$out.rc'"
  return "$(cat "$out.rc" 2>/dev/null || echo 99)"
}
started_run() { grep -o 'Started run [^ ]*' "$WORK/as-user.out" 2>/dev/null | awk '{print $3}'; }

node_field() { jq -r ".$3 // \"\"" "$BD/graphs/$1/nodes/$2.json" 2>/dev/null; }
run_state()  { jq -r '.state // ""' "$BD/graphs/$1/run.json" 2>/dev/null; }
wait_until() {
  local n=$(($1 * 4)) i; shift
  for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done
  return 1
}
node_is()   { [ "$(node_field "$1" "$2" state)" = "$3" ]; }
node_isnt() { [ "$(node_field "$1" "$2" state)" != "$3" ]; }
run_is()    { [ "$(run_state "$1")" = "$2" ]; }
run_ended() { case "$(run_state "$1")" in complete|failed|canceled) return 0 ;; esac; return 1; }
never_dispatched() { case "$(node_field "$1" "$2" state)" in ""|pending|ready|skipped) [ -z "$(node_field "$1" "$2" task_id)" ] ;; *) return 1 ;; esac; }
dispatched() { ! never_dispatched "$@"; }
# dispatch_count NODE — how many times the stand-ins were asked to run NODE.
dispatch_count() { awk -v n="$1" '$2 == n' "$S/dispatches" | wc -l | tr -d ' '; }
# gate_message RUN GATE — the waiting gate's prompt, as the daemon resolved it.
gate_message() { jq -r '.message // ""' "$BD/graphs/$1/approvals/$2.pending" 2>/dev/null; }
# auto_released GATE — a graph-gate-approved row approving GATE as auto-approve.
auto_released() { grep '"event":"graph-gate-approved"' "$LOG" 2>/dev/null | grep -- "$1" | grep -q 'auto-approve'; }
waiting_nodes() { grep -l '"waiting"' "$BD/graphs/$1/nodes/"*.json 2>/dev/null | xargs -n1 basename 2>/dev/null | sed 's/\.json$//' | tr '\n' ' '; }

# --- Stand-in agents -----------------------------------------------------------
reply() { AGENT_ROLE="$ROLE" "$MUX" send "$TARGET" "$ACTION" "$1" --type response --reply-to "$ID" >/dev/null 2>&1; }
in_repo() { (cd "$S_REPO" && "$@"); }
active_spec() { in_repo "$MUX" spec get 2>/dev/null; }

# git_step <report> — a git step's reply: proven by its EXIT line, or, when
# armed with unproven, the same report with none.
git_step() {
  if [ -f "$S/unproven-$NODE" ]; then
    rm -f "$S/unproven-$NODE"
    reply "REPORT-$NODE: $1 — the step ended without a verdict line"
  else
    reply "$1 EXIT=0"
  fi
}

act_plan() {
  local spec doc
  case "$NODE" in
    select)
      spec=$(cd "$S_REPO/docs/requirements/backlog" && ls MUX-*.md 2>/dev/null | head -1)
      if [ -n "$spec" ]; then
        mv "$S_REPO/docs/requirements/backlog/$spec" "$S_REPO/docs/requirements/drafts/$spec"
        in_repo "$MUX" spec set "docs/requirements/drafts/$spec" >/dev/null 2>&1
        reply "DEFECT-ACTIVATED ${spec%%-fixture*} Fixture docs/requirements/drafts/$spec EXIT=0"
      else
        in_repo "$MUX" spec clear >/dev/null 2>&1
        reply "NO-DEFECTS-REMAINING — the only defect is completed. EXIT=0"
      fi ;;
    finish) reply "NO-DEFECTS-REMAINING confirmed: the backlog is worked through. EXIT=0" ;;
    tracker-resolve) reply "UNTRACKED EXIT=0" ;;
    update-spec)
      spec=$(active_spec)
      perl -pi -e 's/- \[ \]/- [x]/g' "$S_REPO/$spec"
      reply "Every step of $spec verified and ticked. EXIT=0" ;;
    close-spec)
      spec=$(active_spec)
      doc="docs/requirements/completed/$(basename "$spec")"
      mv "$S_REPO/$spec" "$S_REPO/$doc"
      perl -0pi -e 's/## Status\n\nIn Progress/## Status\n\nComplete/' "$S_REPO/$doc"
      in_repo "$MUX" spec set "$doc" >/dev/null 2>&1
      reply "Closed out at $doc. EXIT=0" ;;
    *) reply "nothing to do EXIT=0" ;;
  esac
}

act_commit() {
  case "$NODE" in
    preflight) reply "Branch main ON-MAIN, the tree is clean. EXIT=0" ;;
    read-comments) reply "NO-ACTIONABLE-COMMENTS EXIT=0" ;;
    commit)
      git -C "$S_REPO" add -A && git -C "$S_REPO" commit -q -m "MUX-902 Phase 1"
      git_step "Committed Phase 1 at $(git -C "$S_REPO" rev-parse --short HEAD)" ;;
    ship) git_step "Shipped MUX-901-fixture-defect, PR https://example.invalid/pull/1" ;;
    merge) git_step "Merged PR 1, main updated" ;;
    push-pr) git_step "Pushed MUX-902-fixture-spec, PR https://example.invalid/pull/2" ;;
    *) reply "nothing to do EXIT=0" ;;
  esac
}

act() {
  local type origin
  type=$(sed -n 's/^Type: \([a-z-]*\) .*/\1/p' "$1" | head -1)
  origin=$(grep -m1 '^Origin: graph run ' "$1")
  ACTION=$(sed -n 's/.*Action: \([^ ]*\).*/\1/p' "$1" | head -1)
  TARGET=$(sed -n 's/^To reply: muxcode send \([^ ]*\) .*/\1/p' "$1" | head -1)
  ID=$(sed -n 's/^To reply: .*--reply-to \([^ ]*\).*/\1/p' "$1" | head -1)
  [ "$type" = request ] && [ -n "$origin" ] && [ -n "$ID" ] || return 0
  grep -qx "$ID" "$S/handled" 2>/dev/null && return 0
  echo "$ID" >>"$S/handled"
  NODE=$(printf '%s' "$origin" | sed 's/.* node \([A-Za-z0-9~_-]*\).*/\1/')
  echo "$ROLE $NODE" >>"$S/dispatches"
  echo "$ROLE $NODE $ACTION"
  case "$ROLE" in
    plan)   act_plan ;;
    commit) act_commit ;;
    edit)   reply "Implemented. EXIT=0" ;;
    review) reply "$CLEAN_REVIEW" ;;
    watch)  reply "CI-GREEN every check passed on the head. EXIT=0" ;;
    *)      reply "PASS EXIT=0" ;;
  esac
}

responder() {
  local role out f
  while :; do
    for role in plan commit edit build test review watch; do
      out=$(AGENT_ROLE="$role" "$MUX" inbox 2>/dev/null)
      printf '%s' "$out" | grep -q '^--- Message from ' || continue
      rm -f "$S"/blk.*
      printf '%s\n' "$out" | awk -v d="$S" '/^--- Message from /{n++} n{print > (d "/blk." n)}'
      ROLE=$role
      for f in "$S"/blk.*; do [ -f "$f" ] && act "$f"; done
    done
    sleep 0.3
  done
}

echo "=== MUX-259 unverified git steps integration test ==="

# --- 0. Validation --------------------------------------------------------------
echo "-- 0: the templates and their test copies validate"
for t in 55-defect-backlog-loop 50-spec-to-pr; do
  "$MUX" graph validate "$t" >"$WORK/v.out" 2>&1 && ok "0: $t validates" || fail "0: $t: $(head -3 "$WORK/v.out")"
done
for f in loop55 spec50 loop55-stripped; do
  if [ "$(jq '[.nodes[] | select(.type == "spawn")] | length' "$WORK/$f.json" 2>/dev/null)" = 0 ] \
    && "$MUX" graph validate "$WORK/$f.json" >"$WORK/v.out" 2>&1; then
    ok "0: the spawn-free $f copy validates"
  else
    fail "0: $f: $(head -3 "$WORK/v.out")"
  fi
done
check '[ "$(jq "[.edges[] | select(.outcome == \"unknown\" and (.to | endswith(\"-unverified\") or . == \"ship-stuck-gate\"))] | length" "$WORK/loop55-stripped.json")" = 0 ]' \
  "0: the stripped copy routes no git step's unknown outcome to a hold"

# --- A. 55 --auto-approve: an unproven ship and an unproven merge park -------
echo "-- A: 55 --auto-approve — an unproven ship and merge wait for the user"
new_repo a 55
unproven ship merge
use_bus a
as_user graph run --file "$WORK/loop55.json" --auto-approve "work the defect backlog"
RID=$(started_run)
if [ -n "$RID" ] && wait_until 180 node_is "$RID" ship-stuck-gate waiting; then
  ok "A: the unproven ship parked at ship-stuck-gate"
  sleep 3
  check 'node_is "$RID" ship-stuck-gate waiting && ! auto_released ship-stuck-gate' \
    "A: the daemon did not release ship-stuck-gate on the auto-approved run" "$(node_field "$RID" ship-stuck-gate state)"
  check 'never_dispatched "$RID" issue-pr-opened && never_dispatched "$RID" ci-watch' \
    "A: issue-pr-opened and ci-watch were never dispatched past the unproven ship"
  check '[ "$(node_field "$RID" ship outcome)" = unknown ]' "A: ship's outcome is unknown" "$(node_field "$RID" ship outcome)"
  check 'gate_message "$RID" ship-stuck-gate | grep -q "REPORT-ship" && gate_message "$RID" ship-stuck-gate | grep -q "nothing proving it succeeded"' \
    "A: the hold's message carries ship's report and names an unproven ship" "$(gate_message "$RID" ship-stuck-gate | head -c 200)"
  if as_user graph approve "$RID" ship-stuck-gate && wait_until 120 node_is "$RID" merge-unverified waiting; then
    ok "A: the user's approval retried ship and the run went on to merge"
    check '[ "$(dispatch_count ship)" = 2 ] && dispatched "$RID" issue-pr-opened' \
      "A: ship ran twice and issue-pr-opened followed the proven retry" "ship dispatched $(dispatch_count ship) times"
    sleep 3
    check 'node_is "$RID" merge-unverified waiting && ! auto_released merge-unverified && [ "$(dispatch_count select)" = 1 ]' \
      "A: the unproven merge parked at merge-unverified, unreleased, and select was not dispatched again" \
      "$(node_field "$RID" merge-unverified state), select $(dispatch_count select)"
    check 'gate_message "$RID" merge-unverified | grep -q "REPORT-merge"' "A: merge-unverified's message carries merge's report"
    if as_user graph approve "$RID" merge-unverified && wait_until 120 run_ended "$RID"; then
      check 'run_is "$RID" complete && [ "$(dispatch_count select)" = 2 ]' \
        "A: approved, the loop selected again, found nothing left and completed" "run $(run_state "$RID"), select $(dispatch_count select)"
    else
      fail "A: after approving merge-unverified the run is $(run_state "$RID") (waiting: $(waiting_nodes "$RID"))"
    fi
  else
    fail "A: after approving ship-stuck-gate the run never parked at merge-unverified ($(run_state "$RID"), waiting: $(waiting_nodes "$RID"))"
    skip_n A 4
  fi
else
  fail "A: the run never parked at ship-stuck-gate (run ${RID:-none}: $(run_state "${RID:-x}"), waiting: $(waiting_nodes "${RID:-x}"))"
  skip_n A 9
fi

# --- B. Positive control: every reply proven -------------------------------------
echo "-- B: positive control — 55 --auto-approve with every step proven"
new_repo b 55
use_bus b
as_user graph run --file "$WORK/loop55.json" --auto-approve "work the defect backlog"
RIDB=$(started_run)
if [ -n "$RIDB" ] && wait_until 180 run_ended "$RIDB"; then
  check 'run_is "$RIDB" complete' "B: the run completed with no person at any gate" "$(run_state "$RIDB")"
  check '[ -z "$(grep "\"event\":\"graph-gate-approved\"" "$LOG" | grep -v auto-approve)" ] && grep "\"event\":\"graph-gate-approved\"" "$LOG" | grep -q ship-gate' \
    "B: every gate it passed, ship-gate among them, was approved by auto-approve"
  check 'never_dispatched "$RIDB" ship-stuck-gate && never_dispatched "$RIDB" merge-unverified && never_dispatched "$RIDB" to-main-unverified' \
    "B: no resolve-by-hand hold was entered"
else
  fail "B: the run is $(run_state "${RIDB:-x}") (waiting: $(waiting_nodes "${RIDB:-x}"))"; skip_n B 2
fi

# --- C. Negative control: 55 without the unknown edges ---------------------------
echo "-- C: negative control — 55 stripped of its unknown edges passes the unproven ship"
new_repo c 55
unproven ship
use_bus c
as_user graph run --file "$WORK/loop55-stripped.json" --auto-approve "work the defect backlog"
RIDC=$(started_run)
if [ -n "$RIDC" ] && wait_until 180 dispatched "$RIDC" issue-pr-opened; then
  ok "C: with no unknown edge the unproven ship went on to issue-pr-opened"
  check 'never_dispatched "$RIDC" ship-stuck-gate && [ "$(dispatch_count ship)" = 1 ]' \
    "C: no person was asked and ship never ran again"
  wait_until 120 run_ended "$RIDC" || as_user graph cancel "$RIDC"
else
  fail "C: the stripped run never reached issue-pr-opened ($(run_state "${RIDC:-x}"), waiting: $(waiting_nodes "${RIDC:-x}"))"; skip_n C 1
fi

# --- E. One defect budget across both roads to the next defect -------------------
# run_two_defects <scenario> <template file> — a backlog index ranking one
# defect while a second spec waits in backlog/: the first merge is unproven
# and approved, so the second defect is reached through merge-unverified.
run_two_defects() {
  new_repo "$1" 55
  fixture_spec MUX-903 '**Tracking:** [o/r#8](https://github.com/o/r/issues/8)' >"$S_REPO/docs/requirements/backlog/MUX-903-fixture-defect.md"
  git -C "$S_REPO" add -A && git -C "$S_REPO" commit -q -m "a second, unranked defect" && git -C "$S_REPO" push -q origin main
  unproven merge
  use_bus "$1"
  as_user graph run --file "$2" --auto-approve "work the defect backlog"
  RIDE=$(started_run)
  [ -n "$RIDE" ] && wait_until 180 node_is "$RIDE" merge-unverified waiting && as_user graph approve "$RIDE" merge-unverified \
    && wait_until 60 second_select && sleep 8
}
second_select() { [ "$(dispatch_count select)" -ge 2 ]; }

echo "-- E: a backlog of one starts one defect, whichever road the merge took"
if run_two_defects e "$WORK/loop55.json"; then
  check '[ "$(dispatch_count issue-started)" = 1 ] && [ "$(dispatch_count implement)" = 1 ]' \
    "E: after an approved unproven merge the budget of one refused a second defect" \
    "issue-started $(dispatch_count issue-started), implement $(dispatch_count implement), run $(run_state "$RIDE")"
else
  fail "E: the run never selected again past merge-unverified ($(run_state "${RIDE:-x}"), waiting: $(waiting_nodes "${RIDE:-x}"))"
fi
run_ended "${RIDE:-x}" || as_user graph cancel "${RIDE:-x}"
# muxcode:control E: with no shared budget the second road starts a second defect
jq '.edges |= map(if .from == "activated" and .to == "issue-started" then del(.max_iterations_from_backlog) else . end)' \
  "$WORK/loop55.json" >"$WORK/loop55-split.json"
if run_two_defects e2 "$WORK/loop55-split.json"; then
  check '[ "$(dispatch_count issue-started)" = 2 ]' \
    "E: negative control — with only the per-road caps, a backlog of one worked two defects" "issue-started $(dispatch_count issue-started)"
else
  fail "E: control run never selected again past merge-unverified ($(run_state "${RIDE:-x}"), waiting: $(waiting_nodes "${RIDE:-x}"))"
fi
run_ended "${RIDE:-x}" || as_user graph cancel "${RIDE:-x}"

# --- D. 50: an unproven commit and an unproven push-pr ---------------------------
echo "-- D: 50-spec-to-pr — an unproven commit and push-pr wait for the user"
new_repo d 50
unproven commit push-pr
use_bus d
in_repo "$MUX" spec set "docs/requirements/drafts/$SPEC_NAME" >/dev/null 2>&1
as_user graph run --file "$WORK/spec50.json" "MUX-902 Fixture"
RIDD=$(started_run)
if [ -n "$RIDD" ] && wait_until 180 node_is "$RIDD" phase-gate waiting && as_user graph approve "$RIDD" phase-gate \
  && wait_until 120 node_is "$RIDD" commit-unverified waiting; then
  ok "D: the unproven commit parked at commit-unverified"
  check '[ "$(node_field "$RIDD" commit outcome)" = unknown ] && never_dispatched "$RIDD" tracker-phase-done && never_dispatched "$RIDD" stuck-gate' \
    "D: nothing past the commit was dispatched, and stuck-gate was not entered"
  if as_user graph approve "$RIDD" commit-unverified && wait_until 120 node_is "$RIDD" final-gate waiting; then
    check 'dispatched "$RIDD" tracker-phase-done && [ "$(dispatch_count implement)" = 1 ]' \
      "D: approved, it went on to tracker-phase-done and the committed phase was not re-implemented" "implement $(dispatch_count implement)"
    if as_user graph approve "$RIDD" final-gate && wait_until 120 node_is "$RIDD" push-pr-unverified waiting; then
      ok "D: the unproven push-pr parked at push-pr-unverified"
      sleep 3
      check 'node_is "$RIDD" push-pr-unverified waiting && never_dispatched "$RIDD" tracker-pr-opened' \
        "D: tracker-pr-opened was never dispatched past the unproven push-pr"
      check 'gate_message "$RIDD" push-pr-unverified | grep -q "REPORT-push-pr" && gate_message "$RIDD" push-pr-unverified | grep -q "approve going on to tracker-pr-opened"' \
        "D: push-pr-unverified's message carries push-pr's report and says what approving does" "$(gate_message "$RIDD" push-pr-unverified | head -c 200)"
    else
      fail "D: the run never parked at push-pr-unverified ($(run_state "$RIDD"), waiting: $(waiting_nodes "$RIDD"))"; skip_n D 2
    fi
  else
    fail "D: after approving commit-unverified the run never reached final-gate ($(run_state "$RIDD"), waiting: $(waiting_nodes "$RIDD"))"; skip_n D 3
  fi
  run_ended "$RIDD" || as_user graph cancel "$RIDD"
else
  fail "D: the run never parked at commit-unverified (run ${RIDD:-none}: $(run_state "${RIDD:-x}"), waiting: $(waiting_nodes "${RIDD:-x}"); launch: $(head -c 300 "$WORK/as-user.out" 2>/dev/null))"; skip_n D 5
fi

# --- Isolation ------------------------------------------------------------------------
tmux list-sessions -F '#S' 2>/dev/null | grep -q "^unverified-a-$$" \
  && ok "the scratch sessions live on the private tmux server" || fail "the private tmux server does not hold the scratch session"
case "$BD" in "$WORK"/*) ok "the scratch bus dir is under the work dir" ;; *) fail "the scratch bus dir is $BD, outside $WORK" ;; esac

# ── Coverage floor ─────────────────────────────────────────────────
echo
echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS) ==="
if [ "$PASS" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $PASS — a section was skipped or double-counted"
  exit 1
fi
[ "$FAIL" -eq 0 ] || exit 1
exit 0
