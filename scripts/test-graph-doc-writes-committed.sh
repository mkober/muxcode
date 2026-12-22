#!/usr/bin/env bash
# Integration test for MUX-264: a graph run's own doc writes reach its commit
# and never dirty the tree another step trips on.
#
# Hermetic: muxcode built from the tree (MUXCODE_DOC_WRITES_BIN overrides the
# binary under test), scratch HOME, git config, state, lifecycle log and bus,
# one scratch daemon per scenario on a private tmux server, and per scenario a
# bare origin and the work clone the session runs in. No network.
#
# Every agent is a stand-in this script plays from its inbox, answering each
# daemon dispatch whose Origin line names a graph run and node. Plan's
# stand-in makes each doc write as a plan tool call does — between plan's real
# `muxcode hook guard` and `hook analyze`/`hook bash` (plan_tool), the run's
# only evidence of plan's writes; the commit stand-in runs the git
# commands its node's message names — a clean-tree check lets through the
# files the `muxcode graph own-writes <run>` command the message names lists,
# and nothing when the message names none. A stage after the run's last
# commit writes a post-merge tick unless its message says to write nothing.
#
# DEVIATION: the runs drive the builtins exported by `muxcode graph export`,
# with their spawn nodes turned into send nodes to edit — a spawn launches a
# real agent window and AI CLI, which a hermetic script must not do (as in
# test-epic-story-loop.sh). Every other node, edge, gate and message is the
# builtin's.
#
#   0  50, 55 and 57 and their spawn-free copies validate; a graph whose
#      update-docs follows its only commit is refused, naming the node, and
#      passes once marked uncommitted_ok
#   A  57 --auto-approve, stopped after update-spec: the run's record and
#      graph status name the drafted doc; a retry from preflight with a file
#      the run did not write stops at preflight naming only that file, nothing
#      stashed; with it removed the retry passes preflight with the doc still
#      uncommitted, stays on the story's branch, and ship's commit holds the
#      doc and names it; the tree ends clean
#   B  negative control: the same stop and retry on a copy whose messages
#      name no own-writes command fails at preflight on the run's own doc
#   C  50 to its PR: the tree ends clean and the pushed branch holds every doc
#      write — the closed-out spec with its ticks — named by push-pr
#   D  55 --auto-approve across two defects: the second select starts on a
#      clean tree and origin's main holds both close-outs
#   E  negative control: 55 with issue-pr-opened's no-write clause removed —
#      the second select starts on a dirty tree
#
# Usage: bash scripts/test-graph-doc-writes-committed.sh
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # agents are played by reading their inboxes (MUX-145)

PASS=0
FAIL=0
EXPECTED_PASS=32

for t in jq go tmux git perl; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/doc-writes-XXXXXX)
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

DUMPED=""
dump_diag() {
  local d f
  [ -n "${BD:-}" ] && [ "$DUMPED" != "$BD" ] || return 0
  DUMPED=$BD
  echo "  --- diagnostic dump ($BUS_SESSION) ---"
  for d in "$BD"/graphs/*/; do
    for f in "$d"nodes/*.json; do
      [ -f "$f" ] && jq -r 'select(.state != "pending") | "    \(.node_id) \(.state) \(.outcome // "") \((.output // "") | .[0:160] | gsub("\n"; " "))"' "$f" 2>/dev/null
    done
  done
  tail -n 12 "$S/responder.log" 2>/dev/null | sed 's/^/    responder: /'
  grep -E '"level":"(warn|error)"' "$LOG" 2>/dev/null | tail -n 6 | cut -c1-300 | sed 's/^/    log: /'
  echo "  --- end diagnostic ---"
}

# --- Build -----------------------------------------------------------------
mkdir -p "$WORK/bin"
if [ -n "${MUXCODE_DOC_WRITES_BIN:-}" ]; then
  MUX="$(cd "$(dirname "$MUXCODE_DOC_WRITES_BIN")" && pwd)/$(basename "$MUXCODE_DOC_WRITES_BIN")"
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
git config --global advice.detachedHead false
unset MUXCODE_ATLASSIAN_AUTHORITY_ROLES MUXCODE_COMMIT_AUTHORITY_ROLES MUXCODE_GATE_AUTHORITY_ROLES 2>/dev/null || true

EPIC=PBP1-5337
STORY=PBP1-5367
STORY_DOC="docs/requirements/drafts/$STORY-fixture-story.md"
CLEAN_REVIEW="0 must-fix, 0 should-fix, 0 nits. Reviewed. EXIT=0"
NO_WRITE_CLAUSE="Write nothing to the checkout"

spawn_free() { jq '.nodes |= map(if .type == "spawn" then .type = "send" | .action = "g-work" else . end)'; }
"$MUX" graph export 57-epic-story-loop 2>/dev/null | spawn_free >"$WORK/loop57.json"
"$MUX" graph export 55-defect-backlog-loop 2>/dev/null | spawn_free >"$WORK/loop55.json"
"$MUX" graph export 50-spec-to-pr 2>/dev/null | spawn_free >"$WORK/spec50.json"
# B's copy: no message names the own-writes command — the fix removed.
jq '(.nodes[] | select(.message) | .message) |= gsub("muxcode graph own-writes \\$\\{run_id\\}"; "nothing")' \
  "$WORK/loop57.json" >"$WORK/loop57-unfixed.json"
# E's copy: issue-pr-opened without its no-write clause.
jq --arg c " $NO_WRITE_CLAUSE" '(.nodes[] | select(.id == "issue-pr-opened") | .message) |= (split($c) | .[0])' \
  "$WORK/loop55.json" >"$WORK/loop55-writes.json"

# --- Fixture repos ---------------------------------------------------------
fixture_spec() {
  printf '# %s: Fixture\n\n%s\n\n## Implementation\n\n### Phase 1: Work\n- [ ] Do the work\n\n### Phase 2: Integration test\n- [ ] Run it\n\n## Status\n\nIn Progress\n' "$1" "$2"
}

# new_repo <scenario> <50|55|57> — a bare origin and the work clone the
# session runs in: for 50 an active draft on its own branch, for 55 a backlog
# ranking two defects, for 57 nothing but main.
new_repo() {
  S="$WORK/s-$1"
  mkdir -p "$S"
  git init -q --bare "$S/origin.git"
  git clone -q "$S/origin.git" "$S/repo" 2>/dev/null
  S_REPO="$S/repo"
  mkdir -p "$S_REPO/docs/requirements/backlog" "$S_REPO/docs/requirements/drafts" "$S_REPO/docs/requirements/completed"
  printf '.muxcode/\n' >"$S_REPO/.gitignore"
  touch "$S_REPO/docs/requirements/drafts/.keep" "$S_REPO/docs/requirements/completed/.keep" "$S_REPO/docs/requirements/backlog/.keep"
  case "$2" in
    55)
      fixture_spec MUX-901 '**Tracking:** [o/r#7](https://github.com/o/r/issues/7)' >"$S_REPO/docs/requirements/backlog/MUX-901-fixture-defect.md"
      fixture_spec MUX-903 '**Tracking:** [o/r#8](https://github.com/o/r/issues/8)' >"$S_REPO/docs/requirements/backlog/MUX-903-fixture-defect.md"
      printf '# Backlog\n\n### Defects — prioritized\n\n| # | Defect | Depends on |\n|---|--------|------------|\n| 1 | [MUX-901](MUX-901-fixture-defect.md) | — |\n| 2 | [MUX-903](MUX-903-fixture-defect.md) | — |\n\n### Parked\n' \
        >"$S_REPO/docs/requirements/backlog/backlog.md" ;;
    50) fixture_spec MUX-902 '' >"$S_REPO/docs/requirements/drafts/MUX-902-fixture-spec.md" ;;
  esac
  git -C "$S_REPO" add -A
  git -C "$S_REPO" commit -q -m "fixture base"
  git -C "$S_REPO" push -q origin main
  [ "$2" = 50 ] && git -C "$S_REPO" switch -q -c MUX-902-fixture-spec
  : >"$S/dispatches"
  : >"$S/select-trees"
}

# --- Session -----------------------------------------------------------------
use_bus() {
  export BUS_SESSION="doc-writes-$1-$$" MUXCODE_SESSION_REPO_DIR="$S_REPO"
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
run_is()    { [ "$(run_state "$1")" = "$2" ]; }
run_ended() { case "$(run_state "$1")" in complete|failed|canceled) return 0 ;; esac; return 1; }
never_dispatched() { case "$(node_field "$1" "$2" state)" in ""|pending|ready|skipped) [ -z "$(node_field "$1" "$2" task_id)" ] ;; *) return 1 ;; esac; }
dispatch_count() { awk -v n="$1" '$2 == n' "$S/dispatches" | wc -l | tr -d ' '; }
waiting_nodes() { grep -l '"waiting"' "$BD/graphs/$1/nodes/"*.json 2>/dev/null | xargs -n1 basename 2>/dev/null | sed 's/\.json$//' | tr '\n' ' '; }
stalled() { [ -f "$S/stalled-$1" ]; }
tree() { git -C "$S_REPO" status --porcelain --untracked-files=all | tr '\n' ' '; }

# --- Stand-in agents -----------------------------------------------------------
reply() { AGENT_ROLE="$ROLE" "$MUX" send "$TARGET" "$ACTION" "$1" --type response --reply-to "$ID" >/dev/null 2>&1; }
in_repo() { (cd "$S_REPO" && "$@"); }
active_spec() { in_repo "$MUX" spec get 2>/dev/null; }

# own_list — the files the own-writes command the message names lists, one
# per line; nothing when the message names none.
own_list() {
  local id
  id=$(printf '%s' "$CONTENT" | grep -o 'graph own-writes [A-Za-z0-9._-]*' | head -1 | awk '{print $3}')
  [ -n "$id" ] && "$MUX" graph own-writes "$id" 2>/dev/null
}
# foreign — the tree's status lines naming a file own_list does not.
foreign() {
  own_list >"$S/own"
  git -C "$S_REPO" status --porcelain --untracked-files=all | while IFS= read -r line; do
    grep -qxF -- "${line:3}" "$S/own" || printf '%s ' "$line"
  done
}
# carried — the step's report of the own writes its commit carries.
carried() { echo "carries: $(own_list | tr '\n' ' ')"; }

# plan_tool <Write|Bash> <absolute path | command> CMD… — runs CMD as one plan
# tool call between plan's real guard and post hooks, as a Claude plan's
# Write or Bash call fires them: the hooks are the run's only evidence of
# plan's writes (MUX-264).
PT_SEQ=0
plan_tool() {
  local tool=$1 target=$2 id ev post
  shift 2
  PT_SEQ=$((PT_SEQ + 1))
  id="toolu_standin_$(basename "$S")_$PT_SEQ"
  if [ "$tool" = Bash ]; then
    ev=$(jq -cn --arg id "$id" --arg c "$target" '{tool_name: "Bash", tool_use_id: $id, tool_input: {command: $c}}')
    post=bash
  else
    ev=$(jq -cn --arg id "$id" --arg f "$target" '{tool_name: "Write", tool_use_id: $id, tool_input: {file_path: $f}}')
    post=analyze
  fi
  printf '%s' "$ev" | (cd "$S_REPO" && AGENT_ROLE=plan "$MUX" hook guard >/dev/null 2>>"$S/hook.err")
  "$@"
  printf '%s' "$ev" | (cd "$S_REPO" && AGENT_ROLE=plan "$MUX" hook "$post" >/dev/null 2>>"$S/hook.err")
}

# post_commit_stage — a stage after the run's last commit: it ticks a
# post-merge item unless its message says to write nothing.
post_commit_stage() {
  local spec
  printf '%s' "$CONTENT" | grep -q "$NO_WRITE_CLAUSE" && return 0
  spec=$(active_spec)
  [ -n "$spec" ] && [ -f "$S_REPO/$spec" ] && plan_tool Write "$S_REPO/$spec" append_post_merge "$S_REPO/$spec"
}
append_post_merge() { printf -- '- [x] Post-merge check (%s)\n' "$NODE" >>"$1"; }
tick_all()          { perl -pi -e 's/- \[ \]/- [x]/g' "$1"; }
mark_complete()     { perl -0pi -e 's/## Status\n\n(In Progress|Draft)/## Status\n\nComplete/' "$1"; }
write_story_doc()   { fixture_spec "$STORY" '' >"$S_REPO/$STORY_DOC"; }

close_out() {
  local spec doc
  spec=$(active_spec)
  doc="docs/requirements/completed/$(basename "$spec")"
  plan_tool Bash "mv $S_REPO/$spec $S_REPO/docs/requirements/completed/" mv "$S_REPO/$spec" "$S_REPO/$doc"
  plan_tool Write "$S_REPO/$doc" mark_complete "$S_REPO/$doc"
  in_repo "$MUX" spec set "$doc" >/dev/null 2>&1
  reply "Closed out at $doc. EXIT=0"
}

act_plan() {
  local spec
  case "$NODE" in
    tracker-resolve)
      if [ "$TPL" = 57 ]; then reply "TRACKED epic=$EPIC stories=$STORY subtasks=none EXIT=0"; else reply "UNTRACKED EXIT=0"; fi ;;
    select)
      echo "$(tree)" >>"$S/select-trees"
      if [ "$TPL" = 57 ]; then
        in_repo "$MUX" spec clear >/dev/null 2>&1
        if ls "$S_REPO"/docs/requirements/completed/"$STORY"-*.md >/dev/null 2>&1; then
          reply "NO-STORIES-REMAINING — every story is done. EXIT=0"
        elif git -C "$S_REPO" rev-parse -q --verify "refs/heads/$STORY-fixture-story" >/dev/null; then
          reply "STORY-SELECTED $STORY fixture story STORY-HAS-BRANCH $STORY-fixture-story EXIT=0"
        else
          reply "STORY-SELECTED $STORY fixture story EXIT=0"
        fi
        return
      fi
      spec=$(cd "$S_REPO/docs/requirements/backlog" && ls MUX-*.md 2>/dev/null | head -1)
      if [ -n "$spec" ]; then
        plan_tool Bash "mv $S_REPO/docs/requirements/backlog/$spec $S_REPO/docs/requirements/drafts/" \
          mv "$S_REPO/docs/requirements/backlog/$spec" "$S_REPO/docs/requirements/drafts/$spec"
        in_repo "$MUX" spec set "docs/requirements/drafts/$spec" >/dev/null 2>&1
        reply "DEFECT-ACTIVATED ${spec%%-fixture*} Fixture docs/requirements/drafts/$spec EXIT=0"
      else
        in_repo "$MUX" spec clear >/dev/null 2>&1
        reply "NO-DEFECTS-REMAINING — every defect is completed. EXIT=0"
      fi ;;
    finish) reply "Nothing left: the loop is worked through. EXIT=0" ;;
    draft)
      [ -f "$S_REPO/$STORY_DOC" ] || plan_tool Write "$S_REPO/$STORY_DOC" write_story_doc
      in_repo "$MUX" spec set "$STORY_DOC" >/dev/null 2>&1
      reply "Doc $STORY_DOC set active. EXIT=0" ;;
    update-spec)
      spec=$(active_spec)
      plan_tool Write "$S_REPO/$spec" tick_all "$S_REPO/$spec"
      reply "Every step of $spec verified and ticked. EXIT=0" ;;
    close-spec) close_out ;;
    tracker-pr-opened|tracker-done|issue-pr-opened)
      post_commit_stage
      reply "Stage recorded. EXIT=0" ;;
    *)
      if stalled "$NODE"; then
        rm -f "$S/stalled-$NODE"
        echo "plan: holding $NODE"
        while [ ! -f "$S/release" ]; do sleep 0.2; done
        rm -f "$S/release"
      fi
      reply "nothing to do EXIT=0" ;;
  esac
}

act_commit() {
  local br st spec
  case "$NODE" in
    preflight)
      br=$(git -C "$S_REPO" branch --show-current)
      st=$(foreign)
      [ "$br" = main ] && br="$br ON-MAIN"
      if [ -n "$st" ]; then reply "Branch $br. The tree is dirty: $st EXIT=1"; else reply "Branch $br, the tree is clean but for the run's own writes. EXIT=0"; fi ;;
    to-main)
      st=$(foreign)
      [ -n "$st" ] && { reply "Dirty: $st EXIT=1"; return; }
      git -C "$S_REPO" switch -q main && git -C "$S_REPO" pull -q --rebase origin main
      reply "On main at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    branch-lookup)
      br="$STORY-fixture-story"
      if git -C "$S_REPO" rev-parse -q --verify "refs/heads/$br" >/dev/null; then
        reply "Confirmed: STORY-HAS-BRANCH $br is present in this clone. EXIT=0"
      else
        reply "No branch for the story. EXIT=0"
      fi ;;
    adopt-branch|create-branch)
      st=$(foreign)
      [ -n "$st" ] && { reply "Dirty: $st EXIT=1"; return; }
      br="$STORY-fixture-story"
      if [ "$NODE" = create-branch ]; then git -C "$S_REPO" switch -q -c "$br"; else git -C "$S_REPO" switch -q "$br"; fi \
        || { reply "git switch $br failed EXIT=1"; return; }
      reply "On $br at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    commit)
      git -C "$S_REPO" add -A && git -C "$S_REPO" commit -q -m "MUX-902 Phase 1"
      reply "Committed Phase 1 at $(git -C "$S_REPO" rev-parse --short HEAD). EXIT=0" ;;
    ship|push-pr)
      spec=$(active_spec)
      br=$(git -C "$S_REPO" branch --show-current)
      if [ "$TPL" = 55 ]; then br=$(basename "$spec" .md); git -C "$S_REPO" switch -q -c "$br" 2>/dev/null || git -C "$S_REPO" switch -q "$br"; fi
      st=$(carried)
      git -C "$S_REPO" add -A
      git -C "$S_REPO" commit -q -m "$(basename "$spec" .md) $NODE" 2>/dev/null
      git -C "$S_REPO" push -q -u origin "$br" 2>/dev/null || { reply "Push of $br failed. EXIT=1"; return; }
      reply "Shipped $br, PR https://example.invalid/pull/1 opened; $st EXIT=0" ;;
    merge)
      br=$(git -C "$S_REPO" branch --show-current)
      git -C "$S_REPO" switch -q main
      git -C "$S_REPO" merge -q --ff-only "$br" || { reply "Merge of $br failed. EXIT=1"; return; }
      git -C "$S_REPO" push -q origin main
      git -C "$S_REPO" push -q origin --delete "$br" 2>/dev/null
      git -C "$S_REPO" branch -q -D "$br"
      reply "Merged $br, main at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    read-comments) reply "NO-ACTIONABLE-COMMENTS EXIT=0" ;;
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
  CONTENT=$(cat "$1")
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

echo "=== MUX-264 graph doc writes committed integration test ==="

# --- 0. Validation --------------------------------------------------------------
echo "-- 0: the templates validate; a doc write after the last commit is refused"
for f in loop57 loop55 spec50 loop57-unfixed loop55-writes; do
  if [ "$(jq '[.nodes[] | select(.type == "spawn")] | length' "$WORK/$f.json" 2>/dev/null)" = 0 ] \
    && "$MUX" graph validate "$WORK/$f.json" >"$WORK/v.out" 2>&1; then
    ok "0: the spawn-free $f copy validates"
  else
    fail "0: $f: $(head -3 "$WORK/v.out")"
  fi
done
cat >"$WORK/late-docs.json" <<'EOF'
{"name": "late-docs", "start": "gate",
 "nodes": [
   {"id": "gate", "type": "wait_human", "message": "Approve the commit"},
   {"id": "c", "type": "send", "role": "commit", "action": "commit", "message": "Stage and commit the change"},
   {"id": "docs", "type": "send", "role": "plan", "action": "update-docs", "message": "Update the docs"}],
 "edges": [{"from": "gate", "to": "c"}, {"from": "c", "to": "docs"}]}
EOF
# muxcode:control 0: a doc write no commit follows is refused
if "$MUX" graph validate "$WORK/late-docs.json" >"$WORK/v.out" 2>&1; then
  fail "0: a graph whose update-docs follows its only commit validated"
else
  check 'grep -q "node \"docs\" writes the checkout" "$WORK/v.out"' "0: a doc write after the last commit is refused, naming the node" "$(head -3 "$WORK/v.out")"
fi
jq '(.nodes[] | select(.id == "docs")) += {"uncommitted_ok": "left for the user"}' "$WORK/late-docs.json" >"$WORK/late-docs-ok.json"
"$MUX" graph validate "$WORK/late-docs-ok.json" >"$WORK/v.out" 2>&1 \
  && ok "0: uncommitted_ok lets the same graph through" || fail "0: uncommitted_ok: $(head -3 "$WORK/v.out")"

# stop_57 <scenario> <template> — a 57 --auto-approve run held at
# tracker-phases-done, after update-spec ticked the drafted doc, then canceled.
# A cancel waits on plan's open request, so plan answers it once the cancel is
# issued, and the cancel is re-run until the run reads canceled.
stop_57() {
  new_repo "$1" 57
  TPL=57
  rm -f "$S/release"
  touch "$S/stalled-tracker-phases-done"
  use_bus "$1"
  as_user graph run --file "$2" --auto-approve "$EPIC"
  RID=$(started_run)
  [ -n "$RID" ] && wait_until 180 node_is "$RID" tracker-phases-done running || return 1
  as_user graph cancel "$RID"
  touch "$S/release"
  wait_until 30 canceled_or_recancel
}
canceled_or_recancel() {
  run_is "$RID" canceled && return 0
  [ -f "$S/release" ] || as_user graph cancel "$RID"
  return 1
}

# --- A. 57: stopped after update-spec, retried ------------------------------------
echo "-- A: 57 — a retry passes preflight on the run's own doc write, and ship commits it"
if stop_57 a "$WORK/loop57.json"; then
  check '[ "$("$MUX" graph own-writes "$RID")" = "$STORY_DOC" ]' \
    "A: the run's record lists the doc draft wrote and update-spec ticked" "$("$MUX" graph own-writes "$RID" 2>&1 | tr '\n' ' ')"
  check '"$MUX" graph status "$RID" 2>/dev/null | grep "Own uncommitted writes" | grep -q "$STORY_DOC"' \
    "A: graph status names the run's uncommitted own write" "$("$MUX" graph status "$RID" 2>&1 | grep -i own)"
  echo stray >"$WORK/stray.txt" && cp "$WORK/stray.txt" "$S_REPO/stray.txt"
  as_user graph retry "$RID" --from preflight
  if wait_until 60 run_ended "$RID" && run_is "$RID" failed && [ "$(node_field "$RID" preflight outcome)" = failure ]; then
    ok "A: a file the run did not write stops the retry at preflight"
    out=$(node_field "$RID" preflight output)
    check 'printf "%s" "$out" | grep -q stray.txt && ! printf "%s" "$out" | grep -q "$STORY_DOC"' \
      "A: preflight names only the stranger's file, not the run's doc" "$out"
    check '[ -z "$(git -C "$S_REPO" stash list)" ] && [ -f "$S_REPO/stray.txt" ] && [ -f "$S_REPO/$STORY_DOC" ]' \
      "A: nothing was stashed; both files are where they were"
  else
    fail "A: with a stranger's file the retry is $(run_state "$RID"), preflight $(node_field "$RID" preflight outcome)"; skip_n A 2
  fi
  rm -f "$S_REPO/stray.txt"
  as_user graph retry "$RID" --from preflight
  if wait_until 240 run_ended "$RID" && run_is "$RID" complete; then
    ok "A: retried from preflight with the doc uncommitted, the run completed"
    check '[ "$(node_field "$RID" preflight outcome)" = success ] && [ "$(node_field "$RID" stay-check outcome)" = success ] && never_dispatched "$RID" to-main' \
      "A: preflight passed and the loop stayed on the story's branch, never switching to main" \
      "preflight $(node_field "$RID" preflight outcome), stay-check $(node_field "$RID" stay-check outcome), to-main $(node_field "$RID" to-main state)"
    check '[ "$(node_field "$RID" story-writes outcome)" = success ]' "A: the run's writes were judged the selected story's" "$(node_field "$RID" story-writes output)"
    check 'git -C "$S/origin.git" cat-file -e "main:docs/requirements/completed/$STORY-fixture-story.md" && git -C "$S/origin.git" show "main:docs/requirements/completed/$STORY-fixture-story.md" | grep -q "\- \[x\] Do the work"' \
      "A: ship's commit, merged to origin's main, holds the doc with its ticks"
    check 'node_field "$RID" ship output | grep -q "carries: .*$STORY-fixture-story.md"' \
      "A: ship's report names the run's own doc writes it carried" "$(node_field "$RID" ship output | head -c 200)"
    check '[ -z "$(tree)" ] && [ -z "$(git -C "$S_REPO" stash list)" ]' "A: the tree ends clean, nothing stashed" "$(tree)"
    check '[ -z "$("$MUX" graph own-writes "$RID")" ]' "A: the run has no uncommitted own write left"
  else
    fail "A: the second retry is $(run_state "$RID") (waiting: $(waiting_nodes "$RID"))"; skip_n A 6
  fi
else
  fail "A: the run never held at tracker-phases-done or did not cancel (run ${RID:-none}: $(run_state "${RID:-x}"))"; skip_n A 11
fi

# --- B. Negative control: no own-writes command in the messages --------------------
# muxcode:control B: with the fix removed the run's own doc stops preflight
echo "-- B: negative control — without the own-writes command, preflight stops on the run's own doc"
if stop_57 b "$WORK/loop57-unfixed.json"; then
  as_user graph retry "$RID" --from preflight
  if wait_until 60 run_ended "$RID" && run_is "$RID" failed && [ "$(node_field "$RID" preflight outcome)" = failure ]; then
    ok "B: the retry failed at preflight"
    check 'node_field "$RID" preflight output | grep -q "$STORY_DOC"' "B: preflight named the run's own doc" "$(node_field "$RID" preflight output)"
  else
    fail "B: the unfixed retry is $(run_state "$RID"), preflight $(node_field "$RID" preflight outcome)"; skip_n B 1
  fi
else
  fail "B: the run never held at tracker-phases-done (run ${RID:-none}: $(run_state "${RID:-x}"))"; skip_n B 1
fi

# --- C. 50 to its PR ------------------------------------------------------------------
echo "-- C: 50 — the PR holds every doc write and the tree ends clean"
new_repo c 50
TPL=50
use_bus c
in_repo "$MUX" spec set "docs/requirements/drafts/MUX-902-fixture-spec.md" >/dev/null 2>&1
as_user graph run --file "$WORK/spec50.json" "MUX-902 Fixture"
RID=$(started_run)
approve_when_waiting() { node_is "$RID" "$1" waiting && as_user graph approve "$RID" "$1"; return 1; }
gates_or_end() { approve_when_waiting phase-gate; approve_when_waiting final-gate; run_ended "$RID"; }
if [ -n "$RID" ] && wait_until 300 gates_or_end && run_is "$RID" complete; then
  ok "C: the run reached its PR and completed"
  check '[ -z "$(tree)" ]' "C: git status is clean after the PR" "$(tree)"
  check 'git -C "$S/origin.git" show MUX-902-fixture-spec:docs/requirements/completed/MUX-902-fixture-spec.md 2>/dev/null | grep -q "\- \[x\] Run it" && ! git -C "$S/origin.git" cat-file -e MUX-902-fixture-spec:docs/requirements/drafts/MUX-902-fixture-spec.md 2>/dev/null' \
    "C: the pushed branch holds the closed-out spec with every tick, and no draft"
  check 'git -C "$S/origin.git" diff --name-only main MUX-902-fixture-spec | grep -q "completed/MUX-902-fixture-spec.md"' \
    "C: the PR's diff against main holds the doc writes"
  check 'node_field "$RID" push-pr output | grep -q "carries: .*completed/MUX-902-fixture-spec.md"' \
    "C: push-pr's report names the close-out it carried" "$(node_field "$RID" push-pr output | head -c 200)"
else
  fail "C: the run is $(run_state "${RID:-x}") (waiting: $(waiting_nodes "${RID:-x}"))"; skip_n C 4
fi

# --- D. 55 across two defects -----------------------------------------------------------
# run_55 <scenario> <template> — a 55 --auto-approve run over the two ranked
# defects, waited to its end.
run_55() {
  new_repo "$1" 55
  TPL=55
  use_bus "$1"
  as_user graph run --file "$2" --auto-approve "work the defect backlog"
  RID=$(started_run)
  [ -n "$RID" ] && wait_until 360 run_ended "$RID"
}
echo "-- D: 55 — the second defect's select starts on a clean tree"
if run_55 d "$WORK/loop55.json" && run_is "$RID" complete; then
  ok "D: the run worked both defects and completed"
  check '[ "$(dispatch_count ship)" = 2 ] && [ "$(sed -n 2p "$S/select-trees")" = "" ] && [ "$(wc -l <"$S/select-trees" | tr -d " ")" -ge 2 ]' \
    "D: the second select started on a clean tree" "ship $(dispatch_count ship), trees: $(tr '\n' '|' <"$S/select-trees")"
  check 'git -C "$S/origin.git" cat-file -e main:docs/requirements/completed/MUX-901-fixture-defect.md && git -C "$S/origin.git" cat-file -e main:docs/requirements/completed/MUX-903-fixture-defect.md' \
    "D: origin's main holds both defects' close-outs"
  check '[ -z "$(tree)" ]' "D: the tree ends clean" "$(tree)"
else
  fail "D: the run is $(run_state "${RID:-x}") (waiting: $(waiting_nodes "${RID:-x}"))"; skip_n D 3
fi

# --- E. Negative control: a stage after ship that writes ----------------------------------
# muxcode:control E: a post-ship stage told nothing writes, and dirties the next select
echo "-- E: negative control — issue-pr-opened without its no-write clause dirties the next select"
if run_55 e "$WORK/loop55-writes.json" && [ "$(wc -l <"$S/select-trees" | tr -d ' ')" -ge 2 ]; then
  check 'sed -n 2p "$S/select-trees" | grep -q "MUX-901-fixture-defect.md"' \
    "E: the second select started on the first defect's post-ship write" "trees: $(tr '\n' '|' <"$S/select-trees")"
else
  fail "E: the run is $(run_state "${RID:-x}") with $(wc -l <"$S/select-trees" | tr -d ' ') selects (waiting: $(waiting_nodes "${RID:-x}"))"
fi

# --- Isolation ------------------------------------------------------------------------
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
