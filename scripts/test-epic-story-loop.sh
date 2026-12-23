#!/usr/bin/env bash
# Integration test for MUX-258: 57-epic-story-loop works an epic's stories one
# after another under one tracker consent and one run-gate — select, adopt a
# story's branch or create one off main, draft, implement, ship, merge, next
# story, with no per-story gate — and stops on a dirty tree.
#
# With no ship-gate to park at, a scenario that acts between close-out and ship
# arms hold_ship: plan's close-out stand-in waits until release_ship.
#
# Hermetic: muxcode built from the tree (MUXCODE_EPIC_STORY_LOOP_BIN overrides
# the binary under test), scratch HOME, state, lifecycle log and bus, one
# scratch daemon per scenario on a private tmux server, and per scenario a bare
# origin, a work clone (the session repo) and an upstream clone that pushes
# commits only origin holds. No network: `muxcode atlassian` is never called —
# plan's stand-in records each tracker write it would make, naming the keys the
# daemon put in the stage message.
#
# Every agent is a stand-in this script plays from its inbox, answering each
# daemon dispatch whose Origin line names a graph run and node. The commit and
# plan stand-ins run the git and spec commands their node's message names, on
# the real fixture repos. They prove the routing, the gates, the grant and the
# write targets, and that the procedure the messages prescribe holds together
# end to end — not that a real agent follows the text: that is pinned by
# TestEpicStoryLoopMessagesCarryTheRules, as the select skip rules are.
#
# DEVIATION: the run drives the builtin exported by `muxcode graph export`, with
# its spawn nodes (implement, fix, criteria, pr-fix) turned into send nodes to
# edit — a spawn launches a real agent window and AI CLI, which a hermetic
# script must not do (as in test-multi-phase-graph.sh). The decision gates and
# their record nodes (MUX-267) go with them: a gate answers only for a spawn
# node. Every other node, edge, gate, cap and message is the builtin's.
#
#   0  the builtin and its spawn-free copy validate; a launch whose intent is
#      not one Jira key is refused
#   A  two stories: the In Progress one has a local branch holding its doc and
#      a commit, and origin's copy one commit ahead. One consent and one
#      run-gate; the branch is adopted and fast-forwarded with no gate, no
#      second doc is drafted; a commit pushed to origin's branch before ship
#      refuses the ship at ship-stuck-gate with that commit intact, and once a
#      person pulls it the story ships from that branch; its first merge is
#      refused and parks at merge-stuck-gate, whose approval retries it; the
#      next story, with no branch, gets one created off main with no gate,
#      ships from it and merges; selection then finds none left and the run
#      completes. Every tracker write names a granted key, and each stage names
#      the story it is about
#   B  --auto-approve as the user, one story whose branch is only on origin,
#      with main one commit ahead and the freshness threshold at 1: the run
#      parks at no ordinary gate, adopts the branch, its own sync merges
#      origin/main into it — never rewriting origin's commits — and ship pushes
#      it without force and the run completes
#   C  dirty tree: an untracked file on main stops the run at preflight —
#      nothing selected, the file, the branch and an empty stash unchanged
#   D  negative controls: a failed resolve fails the run and selects nothing;
#      an UNTRACKED resolve fails it through resolve-failed with no grant
#   E  negative control: a stage naming a story outside the grant is refused
#      at the send and never reaches plan
#   F  a merge pushed to origin's story branch before ship, whose
#      parents the branch already holds and whose one change lives only in the
#      merge's tree — git cherry's blind spot — is refused by ship's plain push
#      and parks at ship-stuck-gate with the merge intact on origin
#   G  an adopted branch that already holds such a merge, with main moving
#      before ship: ship merges origin/main instead of rebasing, so
#      the held merge and its merge-only content reach origin's main
#
# Usage: bash scripts/test-epic-story-loop.sh
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # agents are played by reading their inboxes, which no window or listener shows (MUX-145)

PASS=0
FAIL=0
EXPECTED_PASS=50

command -v jq >/dev/null 2>&1 || { echo "SKIP: jq is required"; exit 2; }
command -v go >/dev/null 2>&1 || { echo "SKIP: go is required"; exit 2; }
command -v tmux >/dev/null 2>&1 || { echo "SKIP: tmux is required"; exit 2; }
command -v git >/dev/null 2>&1 || { echo "SKIP: git is required"; exit 2; }

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/epic-story-loop-XXXXXX)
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

# dump_diag — on a scenario's first failure, every node its runs touched and
# the stand-ins' log, before the scenario's state is replaced.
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
  tail -n 15 "$S/responder.log" 2>/dev/null | sed 's/^/    responder: /'
  grep -E '"level":"(warn|error)"' "$LOG" 2>/dev/null | tail -n 8 | cut -c1-300 | sed 's/^/    log: /'
  echo "  --- end diagnostic ---"
}
skip_n() { local i; for ((i = 0; i < $2; i++)); do fail "$1: (skipped)"; done; }

# --- Build -----------------------------------------------------------------
mkdir -p "$WORK/bin"
if [ -n "${MUXCODE_EPIC_STORY_LOOP_BIN:-}" ]; then
  MUX="$(cd "$(dirname "$MUXCODE_EPIC_STORY_LOOP_BIN")" && pwd)/$(basename "$MUXCODE_EPIC_STORY_LOOP_BIN")"
else
  (cd "$REPO_ROOT/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode" .) \
    || { echo "SKIP: go build muxcode failed"; exit 2; }
  MUX="$WORK/bin/muxcode"
fi

# --- Isolation -------------------------------------------------------------
# An inherited absolute BUS_MEMORY_DIR or BUS_GLOBAL_MEMORY_DIR outranks the
# scratch HOME, and `muxcode init` creates memory there — so both roots are
# moved under the work dir before anything runs, and the caller's are watched.
CALLER_MEMORY="${BUS_MEMORY_DIR:-}"
CALLER_GLOBAL="${BUS_GLOBAL_MEMORY_DIR:-}"
CALLER_SHARED_BEFORE=$([ -n "$CALLER_MEMORY" ] && [ -f "$CALLER_MEMORY/shared.md" ] && echo 1)
CALLER_GLOBAL_BEFORE=$([ -n "$CALLER_GLOBAL" ] && [ -d "$CALLER_GLOBAL" ] && echo 1)
export BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/global-memory"
OUTER_BUS_BASE="$(env -u MUXCODE_BUS_DIR "$MUX" bus-dir probe-$$ 2>/dev/null | xargs dirname 2>/dev/null)"
cd "$WORK" || exit 1
export HOME="$WORK/home"
mkdir -p "$HOME/.config/muxcode"
export XDG_STATE_HOME="$HOME/.local/state"
export MUXCODE_BUS_BASE="$WORK/bus"
unset MUXCODE_BUS_DIR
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
CLEAN_REVIEW="0 must-fix, 0 should-fix, 0 nits. Reviewed. EXIT=0"

# The builtin with its spawn nodes as sends to edit — see DEVIATION above.
# A decision gate answers only for a spawn node (MUX-267), and a send never
# ends needs-decision, so each gate and the record node it feeds are dropped.
"$MUX" graph export 57-epic-story-loop 2>/dev/null \
  | jq '([.nodes[] | select(.answers_for != null) | .id]) as $gates
        | ($gates + [.edges[] | select(.from as $f | $gates | index($f)) | .to]) as $drop
        | .nodes |= map(select(.id as $i | $drop | index($i) | not))
        | .edges |= map(select((.from as $f | $drop | index($f) | not) and (.to as $t | $drop | index($t) | not)))
        | .edges |= map(if .resets_iterations then .resets_iterations |= map(select(split("->") as $p
            | ($drop | index($p[0]) | not) and ($drop | index($p[1]) | not))) else . end)
        | .edges |= map(if .clears_outputs then .clears_outputs |= map(select(. as $n | $drop | index($n) | not)) else . end)
        | .nodes |= map(if .type == "spawn" then .type = "send" | .action = "g-work" else . end)' >"$WORK/loop.json"

# --- Fixture repos ---------------------------------------------------------
# new_repos <scenario> — a bare origin with main, the work clone the session
# runs in (S_REPO) and an upstream clone (S_UP) for commits only origin holds.
new_repos() {
  S="$WORK/s-$1"
  mkdir -p "$S"
  git init -q --bare "$S/origin.git"
  git clone -q "$S/origin.git" "$S/repo" 2>/dev/null
  S_REPO="$S/repo"
  mkdir -p "$S_REPO/docs/requirements/drafts" "$S_REPO/docs/requirements/completed"
  echo fixture >"$S_REPO/README.md"
  printf '.muxcode/\n' >"$S_REPO/.gitignore"
  touch "$S_REPO/docs/requirements/drafts/.keep" "$S_REPO/docs/requirements/completed/.keep"
  git -C "$S_REPO" add -A
  git -C "$S_REPO" commit -q -m "fixture base"
  git -C "$S_REPO" push -q origin main
  git clone -q "$S/origin.git" "$S/up" 2>/dev/null
  S_UP="$S/up"
  : >"$S/calls"
  : >"$S/shipped"
}

# stand_in <resolve reply> <select order> — what plan's stand-in answers the
# resolve with and the order it selects in; files, so the running responder
# sees a change.
stand_in() {
  printf '%s' "$1" >"$S/resolve"
  printf '%s' "$2" >"$S/order"
}

# story_doc <path> <key> — a one-phase requirements doc.
story_doc() {
  mkdir -p "$(dirname "$1")"
  printf '# %s: fixture story\n\n## Implementation\n\n### Phase 1: Work\n- [ ] Implement %s\n\n## Status\n\nDraft\n' "$2" "$2" >"$1"
}

# story_branch <branch> <key> — a branch on origin holding the story's doc and
# one commit, made from the upstream clone.
story_branch() {
  git -C "$S_UP" fetch -q origin
  git -C "$S_UP" switch -q -c "$1" origin/main
  story_doc "$S_UP/docs/requirements/drafts/$2-auth.md" "$2"
  echo "started" >"$S_UP/$2-start.txt"
  git -C "$S_UP" add -A
  git -C "$S_UP" commit -q -m "$2 started"
  git -C "$S_UP" push -q origin "$1"
  git -C "$S_UP" switch -q main
}

# --- Session -----------------------------------------------------------------
use_bus() {
  export BUS_SESSION="epic-loop-$1-$$" MUXCODE_SESSION_REPO_DIR="$S_REPO"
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

as_user() {
  local out="$WORK/as-user.out"
  rm -f "$out" "$out.rc"
  tmux run-shell -t "$BUS_SESSION" "cd '$WORK' && env -u AGENT_ROLE -u BUS_ROLE HOME='$HOME' \
XDG_STATE_HOME='$XDG_STATE_HOME' MUXCODE_BUS_BASE='$MUXCODE_BUS_BASE' MUXCODE_CONFIG='$MUXCODE_CONFIG' \
MUXCODE_LIFECYCLE_LOG_DIR='$MUXCODE_LIFECYCLE_LOG_DIR' BUS_SESSION='$BUS_SESSION' \
MUXCODE_SESSION_REPO_DIR='$S_REPO' MUXCODE_DEDUP_WINDOW=0 MUXCODE_CONSUMER_GUARD=0 \
BUS_MEMORY_DIR='$BUS_MEMORY_DIR' BUS_GLOBAL_MEMORY_DIR='$BUS_GLOBAL_MEMORY_DIR' \
GIT_CONFIG_GLOBAL='$GIT_CONFIG_GLOBAL' GIT_CONFIG_NOSYSTEM=1 \
MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_TMP_CLEANUP_THRESHOLD=0 '$MUX' $* >'$out' 2>&1; echo \$? >'$out.rc'"
  return "$(cat "$out.rc" 2>/dev/null || echo 99)"
}

node_field() { jq -r ".$3 // \"\"" "$BD/graphs/$1/nodes/$2.json" 2>/dev/null; }
run_state()  { jq -r '.state // ""' "$BD/graphs/$1/run.json" 2>/dev/null; }
wait_until() {
  local n=$(($1 * 4)) i; shift
  for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 0.25; done
  return 1
}
node_is()     { [ "$(node_field "$1" "$2" state)" = "$3" ]; }
node_isnt()   { [ "$(node_field "$1" "$2" state)" != "$3" ]; }
run_is()      { [ "$(run_state "$1")" = "$2" ]; }
run_ended()   { case "$(run_state "$1")" in complete|failed|canceled) return 0 ;; esac; return 1; }
never_dispatched() { case "$(node_field "$1" "$2" state)" in ""|pending|ready|skipped) [ -z "$(node_field "$1" "$2" task_id)" ] ;; *) return 1 ;; esac; }
logged()      { grep "\"event\":\"$1\"" "$LOG" 2>/dev/null | grep -q -- "$2"; }
log_count()   { grep "\"event\":\"$1\"" "$LOG" 2>/dev/null | grep -c -- "$2" || true; }
# gate_row GATE — matches the gate's name in a graph-gate-approved row, where
# the name is quoted and JSON-escaped.
gate_row()    { printf 'gate .\{1,2\}%s.\{1,2\}' "$1"; }
start_run()   { AGENT_ROLE=auto "$MUX" graph run --file "$WORK/loop.json" "$@" 2>&1 | grep -o 'Started run [^ ]*' | awk '{print $3}'; }

# approve_at RUN GATE SECS — wait for the gate to wait for a person, approve it
# as the user, and wait for it to move on.
approve_at() {
  wait_until "$3" node_is "$1" "$2" waiting || return 1
  as_user graph approve "$1" "$2" || return 1
  wait_until 20 node_isnt "$1" "$2" waiting
}

# The loop has no ship-gate to park at (user request 2026-12-16: no per-story
# gate), so a scenario that must act between close-out and ship arms a hold:
# plan's stand-in finishes the close-out, then waits before replying until
# release_ship. One arm holds one close-out.
hold_ship()    { rm -f "$S/at-ship" "$S/go-ship"; touch "$S/hold-ship"; }
at_ship()      { [ -f "$S/at-ship" ]; }
release_ship() { touch "$S/go-ship"; }
ship_hold() {
  [ -f "$S/hold-ship" ] || return 0
  rm -f "$S/hold-ship"
  touch "$S/at-ship"
  while [ ! -f "$S/go-ship" ]; do sleep 0.2; done
  rm -f "$S/go-ship" "$S/at-ship"
}

# stage_keys NODE — the story keys plan's stand-in wrote to at a tracker stage,
# in order.
stage_keys() { awk -v n="$1" '$3 == n && $2 != "'"$EPIC"'" {print $2}' "$S/calls" | tr '\n' ' ' | sed 's/ $//'; }

# --- Stand-in agents -----------------------------------------------------------
reply() { AGENT_ROLE="$ROLE" "$MUX" send "$TARGET" "$ACTION" "$1" --type response --reply-to "$ID" >/dev/null 2>&1; }

in_repo() { (cd "$S_REPO" && "$@"); }
active_spec() { in_repo "$MUX" spec get 2>/dev/null; }
dirty() { git -C "$S_REPO" status --porcelain --untracked-files=all | tr '\n' ' '; }
# foreign — dirty minus the run's own uncommitted writes, read by running the
# muxcode graph own-writes command the dispatched message names (MUX-264 D1).
# A message naming none lets nothing through.
foreign() {
  local id own
  id=$(printf '%s' "$CONTENT" | grep -o 'graph own-writes [A-Za-z0-9._-]*' | head -1 | awk '{print $3}')
  own="$S/own-writes"
  : >"$own"
  [ -n "$id" ] && "$MUX" graph own-writes "$id" >"$own" 2>/dev/null
  git -C "$S_REPO" status --porcelain --untracked-files=all | while IFS= read -r line; do
    grep -qxF -- "${line:3}" "$own" || printf '%s ' "$line"
  done
}

act_plan() {
  local key story doc spec f
  case "$NODE" in
    tracker-resolve) reply "$(cat "$S/resolve")" ;;
    resolve-failed)  reply "The resolve reported no tracked items. EXIT=1" ;;
    select)
      in_repo "$MUX" spec clear >/dev/null 2>&1
      : >"$S/cur-branch"
      for key in $(cat "$S/order"); do
        ls "$S_REPO"/docs/requirements/completed/"$key"-*.md >/dev/null 2>&1 && continue
        f=$(git -C "$S_REPO" branch --all --list "*$key*" | sed 's/^[* ] *//; s#^remotes/origin/##' \
          | grep -v ' -> ' | grep -E "(^|[^0-9])$key([^0-9]|\$)" | sort -u)
        [ "$(printf '%s' "$f" | grep -c .)" -gt 1 ] && continue
        echo "$key" >"$S/cur-story"
        printf '%s' "$f" >"$S/cur-branch"
        if [ -n "$f" ]; then reply "STORY-SELECTED $key fixture story STORY-HAS-BRANCH $f EXIT=0"; else reply "STORY-SELECTED $key fixture story EXIT=0"; fi
        return
      done
      reply "NO-STORIES-REMAINING — every story is done or skipped. EXIT=0" ;;
    finish) reply "NO-STORIES-REMAINING confirmed: the epic is worked through. EXIT=0" ;;
    draft)
      key=$(cat "$S/cur-story")
      doc=$(cd "$S_REPO" && ls docs/requirements/drafts/"$key"-*.md 2>/dev/null | head -1)
      if [ -z "$doc" ]; then
        doc="docs/requirements/drafts/$key-fixture-story.md"
        story_doc "$S_REPO/$doc" "$key"
      fi
      in_repo "$MUX" spec set "$doc" >/dev/null 2>&1
      reply "Doc $doc set active. EXIT=0" ;;
    update-spec)
      spec=$(active_spec)
      perl -pi -e 's/- \[ \]/- [x]/g' "$S_REPO/$spec"
      reply "Every step of $spec verified and ticked. EXIT=0" ;;
    close-spec)
      spec=$(active_spec)
      doc="docs/requirements/completed/$(basename "$spec")"
      mv "$S_REPO/$spec" "$S_REPO/$doc"
      perl -pi -e 's/^Draft$/Complete/' "$S_REPO/$doc"
      in_repo "$MUX" spec set "$doc" >/dev/null 2>&1
      ship_hold
      reply "Closed out at $doc. EXIT=0" ;;
    tracker-*|"~tracker-notice")
      story=$(printf '%s' "$CONTENT" | grep -o 'story=[A-Z][A-Z0-9]*-[0-9][0-9]*' | head -1 | cut -d= -f2)
      key=$(printf '%s' "$CONTENT" | grep -o 'epic=[A-Z][A-Z0-9]*-[0-9][0-9]*' | head -1 | cut -d= -f2)
      [ -n "$story" ] && echo "comment $story $NODE" >>"$S/calls"
      [ -n "$key" ] && echo "comment $key $NODE" >>"$S/calls"
      reply "Commented on ${story:-no story} and ${key:-no epic}. EXIT=0" ;;
    *) echo "plan: unhandled node $NODE" ;;
  esac
}

act_commit() {
  local b counts ahead behind br spec st origin_sha
  case "$NODE" in
    preflight)
      git -C "$S_REPO" fetch -q origin --prune
      br=$(git -C "$S_REPO" branch --show-current)
      st=$(foreign)
      [ "$br" = main ] && br="$br ON-MAIN"
      if [ -n "$st" ]; then reply "Branch $br. The tree is dirty: $st EXIT=1"; else reply "Branch $br, the tree is clean. EXIT=0"; fi ;;
    to-main)
      st=$(foreign)
      [ -n "$st" ] && { reply "Dirty: $st EXIT=1"; return; }
      git -C "$S_REPO" switch -q main && git -C "$S_REPO" pull -q --rebase origin main
      reply "On main at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    branch-lookup)
      b=$(cat "$S/cur-branch" 2>/dev/null)
      git -C "$S_REPO" fetch -q origin --prune
      if [ -n "$b" ] && { git -C "$S_REPO" rev-parse -q --verify "refs/heads/$b" >/dev/null || git -C "$S_REPO" rev-parse -q --verify "refs/remotes/origin/$b" >/dev/null; }; then
        reply "Confirmed after fetching: STORY-HAS-BRANCH $b is present in this clone. EXIT=0"
      else
        reply "No branch for the story. EXIT=0"
      fi ;;
    adopt-branch)
      b=$(cat "$S/cur-branch")
      st=$(foreign)
      [ -n "$st" ] && { reply "Dirty: $st EXIT=1"; return; }
      git -C "$S_REPO" switch -q "$b" 2>/dev/null || { reply "git switch $b failed EXIT=1"; return; }
      if git -C "$S_REPO" rev-parse -q --verify "refs/remotes/origin/$b" >/dev/null; then
        counts=$(git -C "$S_REPO" rev-list --left-right --count "$b...origin/$b")
        ahead=${counts%%[[:space:]]*}; behind=${counts##*[[:space:]]}
        if [ "$ahead" -gt 0 ] && [ "$behind" -gt 0 ]; then reply "Diverged: $ahead ahead, $behind behind. EXIT=1"; return; fi
        [ "$behind" -gt 0 ] && git -C "$S_REPO" merge -q --ff-only "origin/$b"
      fi
      reply "Adopted $b at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    create-branch)
      st=$(foreign)
      [ -n "$st" ] && { reply "Dirty: $st EXIT=1"; return; }
      br=$(git -C "$S_REPO" branch --show-current)
      [ "$br" = main ] || { reply "On $br, not main. EXIT=1"; return; }
      git -C "$S_REPO" pull -q --rebase origin main
      b="$(cat "$S/cur-story")-fixture-story"
      git -C "$S_REPO" switch -q -c "$b" 2>/dev/null || { reply "git switch -c $b failed EXIT=1"; return; }
      git -C "$S_REPO" rev-parse main >"$S/created-from"
      reply "Created $b off main at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    sync|pr-sync)
      git -C "$S_REPO" fetch -q origin
      br=$(git -C "$S_REPO" branch --show-current)
      if [ "$br" != main ] && git -C "$S_REPO" rev-parse -q --verify "refs/remotes/origin/$br" >/dev/null; then
        echo "$br" >>"$S/merge-synced"
        if git -C "$S_REPO" merge -q --no-edit origin/main >/dev/null 2>&1; then
          reply "Merged origin/main into $br, now at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0"
        else
          git -C "$S_REPO" merge --abort 2>/dev/null
          reply "Merging origin/main into $br was refused or conflicted; nothing changed. EXIT=1"
        fi
        return
      fi
      st=$(cd "$S_REPO" && AGENT_ROLE=commit "$MUX" sync-main 2>&1)
      counts=$?
      reply "$(printf '%s' "$st" | tr '\n' ' ') EXIT=$counts" ;;
    ship)
      br=$(git -C "$S_REPO" branch --show-current)
      spec=$(active_spec)
      [ "$br" = main ] && { reply "On main — the story's work belongs on its branch. EXIT=1"; return; }
      git -C "$S_REPO" add -A
      git -C "$S_REPO" commit -q -m "$(basename "$spec" .md) ship"
      git -C "$S_REPO" fetch -q origin
      if origin_sha=$(git -C "$S_REPO" rev-parse -q --verify "refs/remotes/origin/$br"); then
        git -C "$S_REPO" merge -q --no-edit origin/main >/dev/null 2>&1 \
          || { git -C "$S_REPO" merge --abort 2>/dev/null; reply "Merging origin/main into $br conflicted; nothing changed. EXIT=1"; return; }
        git -C "$S_REPO" push -q origin "$br" 2>/dev/null \
          || { reply "Push refused: origin's $br at $origin_sha holds commits the branch at $(git -C "$S_REPO" rev-parse HEAD) lacks. EXIT=1"; return; }
      else
        git -C "$S_REPO" rebase -q origin/main >/dev/null 2>&1 || { git -C "$S_REPO" rebase --abort 2>/dev/null; reply "Rebase failed. EXIT=1"; return; }
        git -C "$S_REPO" push -q -u origin "$br" 2>/dev/null || { reply "Push failed. EXIT=1"; return; }
      fi
      echo "$br" >>"$S/shipped"
      reply "Shipped $br, PR https://example.invalid/pull/1 opened. EXIT=0" ;;
    read-comments) reply "NO-ACTIONABLE-COMMENTS EXIT=0" ;;
    merge)
      if [ -f "$S/refuse-merge" ]; then rm -f "$S/refuse-merge"; reply "Merge refused: a required approval is missing. EXIT=1"; return; fi
      br=$(git -C "$S_REPO" branch --show-current)
      git -C "$S_REPO" switch -q main
      git -C "$S_REPO" merge -q --ff-only "$br" || { reply "Merge of $br failed. EXIT=1"; return; }
      git -C "$S_REPO" push -q origin main
      git -C "$S_REPO" push -q origin --delete "$br" 2>/dev/null
      git -C "$S_REPO" branch -q -D "$br"
      git -C "$S_REPO" fetch -q origin --prune
      reply "Merged $br, deleted it, main at $(git -C "$S_REPO" rev-parse HEAD). EXIT=0" ;;
    pr-push|pr-reply) reply "nothing to do EXIT=0" ;;
    *) echo "commit: unhandled node $NODE" ;;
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
  echo "$ROLE $NODE $ACTION"
  case "$ROLE" in
    plan)   act_plan ;;
    commit) act_commit ;;
    edit)
      if [ "$NODE" = implement ]; then
        mkdir -p "$S_REPO/src"
        echo "work for $(cat "$S/cur-story")" >"$S_REPO/src/$(cat "$S/cur-story").txt"
        reply "Implemented. EXIT=0"
      else
        reply "nothing to do EXIT=0"
      fi ;;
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

# --- 0. Validation --------------------------------------------------------------
echo "-- 0: the template validates; its intent is one Jira key"
"$MUX" graph validate 57-epic-story-loop >"$WORK/v.out" 2>&1 && ok "0: 57-epic-story-loop validates" || fail "0: $(head -3 "$WORK/v.out")"
if [ "$(jq '[.nodes[] | select(.type == "spawn")] | length' "$WORK/loop.json" 2>/dev/null)" = 0 ] \
  && "$MUX" graph validate "$WORK/loop.json" >"$WORK/v.out" 2>&1; then
  ok "0: the spawn-free copy validates"
else
  fail "0: spawn-free copy: $(head -3 "$WORK/v.out")"
fi
new_repos v
use_bus v
if AGENT_ROLE=auto "$MUX" graph run --file "$WORK/loop.json" "work the epic" >"$WORK/v.out" 2>&1; then
  fail "0: a run with prose intent started"
else
  grep -q "takes one Jira key as its intent" "$WORK/v.out" && ok "0: a prose intent is refused" || fail "0: refused for another reason: $(head -3 "$WORK/v.out")"
fi

# --- A. Gated, two stories, the first adopted --------------------------------
echo "-- A: gated — adopt, refused merge, next story on main, completes"
new_repos a
story_branch feature-PBP1-5368-auth PBP1-5368
git -C "$S_REPO" fetch -q origin
git -C "$S_REPO" branch -q --track feature-PBP1-5368-auth origin/feature-PBP1-5368-auth
echo upstream >"$S_UP/upstream-only.txt"
git -C "$S_UP" switch -q feature-PBP1-5368-auth
git -C "$S_UP" add -A && git -C "$S_UP" commit -q -m "upstream-only commit"
git -C "$S_UP" push -q origin feature-PBP1-5368-auth
UPSTREAM_SHA=$(git -C "$S_UP" rev-parse HEAD)
git -C "$S_UP" switch -q main
stand_in "TRACKED epic=$EPIC stories=PBP1-5367,PBP1-5368 subtasks=none EXIT=0" "PBP1-5368 PBP1-5367"
touch "$S/refuse-merge"
use_bus a
hold_ship
RID="$(start_run "$EPIC")"
if [ -n "$RID" ] && approve_at "$RID" tracker-consent 60; then
  ok "A: the run waited at its one consent and the user approved it"
  GRANT="$BD/graphs/$RID/tracker-grant.json"
  jq -e '(.items | index("PBP1-5367")) and (.items | index("PBP1-5368")) and (.items | index("'"$EPIC"'"))' "$GRANT" >/dev/null 2>&1 \
    && ok "A: the grant names the epic and both stories" || fail "A: grant: $(cat "$GRANT" 2>/dev/null)"
  if approve_at "$RID" run-gate 60; then
    ok "A: the run waited at its one run-gate and the user approved it"
  else
    fail "A: run-gate is $(node_field "$RID" run-gate state)"
  fi
  if wait_until 120 at_ship; then
    [ "$(git -C "$S_REPO" branch --show-current)" = feature-PBP1-5368-auth ] && ok "A: the run works on the adopted branch" \
      || fail "A: on $(git -C "$S_REPO" branch --show-current), want feature-PBP1-5368-auth"
    git -C "$S_REPO" merge-base --is-ancestor "$UPSTREAM_SHA" HEAD && ok "A: the adopted branch was fast-forwarded to origin's commit" \
      || fail "A: origin's commit $UPSTREAM_SHA is not in the adopted branch"
    [ "$(ls "$S_REPO"/docs/requirements/*/PBP1-5368* 2>/dev/null | wc -l | tr -d ' ')" = 1 ] && ok "A: the branch's doc was reused, no second doc drafted" \
      || fail "A: docs for PBP1-5368: $(ls "$S_REPO"/docs/requirements/*/PBP1-5368* 2>/dev/null | tr '\n' ' ')"
    echo late >"$S_UP/late-origin.txt"
    git -C "$S_UP" switch -q feature-PBP1-5368-auth && git -C "$S_UP" pull -q --ff-only origin feature-PBP1-5368-auth
    git -C "$S_UP" add -A && git -C "$S_UP" commit -q -m "pushed before ship" && git -C "$S_UP" push -q origin feature-PBP1-5368-auth
    LATE_SHA=$(git -C "$S_UP" rev-parse HEAD)
    git -C "$S_UP" switch -q main
    [ "$(log_count graph-gate-approved "$RID")" = 2 ] && ok "A: no gate stood between the run-gate and the first story's ship" \
      || fail "A: gate approvals before ship: $(log_count graph-gate-approved "$RID")"
    release_ship
  else
    fail "A: the first story never reached close-out (draft=$(node_field "$RID" draft state), implement=$(node_field "$RID" implement state))"; release_ship; skip_n A 3
  fi
  if wait_until 90 node_is "$RID" ship-stuck-gate waiting; then
    [ "$(git -C "$S/origin.git" rev-parse feature-PBP1-5368-auth)" = "$LATE_SHA" ] \
      && ok "A: origin moving after adoption refused the ship and parked it; origin's commit is intact" \
      || fail "A: origin's branch is $(git -C "$S/origin.git" rev-parse feature-PBP1-5368-auth), want $LATE_SHA"
    git -C "$S_REPO" pull -q --no-rebase --no-edit origin feature-PBP1-5368-auth
    as_user graph approve "$RID" ship-stuck-gate
  else
    fail "A: ship went on over origin's late commit (ship-stuck-gate $(node_field "$RID" ship-stuck-gate state), ship said $(node_field "$RID" ship output | head -c 160))"
  fi
  if wait_until 90 node_is "$RID" merge-stuck-gate waiting; then
    ok "A: the refused merge parked at merge-stuck-gate"
    [ "$(sed -n 1p "$S/shipped")" = feature-PBP1-5368-auth ] && [ -z "$(git -C "$S_REPO" branch --list 'PBP1-5368*')" ] \
      && ok "A: the first story shipped from its own branch, no new branch made" || fail "A: shipped $(cat "$S/shipped" | tr '\n' ' ')"
    hold_ship
    as_user graph approve "$RID" merge-stuck-gate
    wait_until 60 node_is "$RID" merge done && [ "$(node_field "$RID" merge outcome)" = success ] \
      && ok "A: approving merge-stuck-gate retried the merge, which succeeded" || fail "A: merge is $(node_field "$RID" merge state)/$(node_field "$RID" merge outcome)"
  else
    fail "A: merge-stuck-gate is $(node_field "$RID" merge-stuck-gate state)"; skip_n A 2
  fi
  if wait_until 120 at_ship; then
    [ "$(git -C "$S_REPO" branch --show-current)" = PBP1-5367-fixture-story ] \
      && git -C "$S_REPO" merge-base --is-ancestor "$(cat "$S/created-from")" HEAD \
      && ok "A: the next story, with no branch, is worked on a branch created off main" \
      || fail "A: the next story is on $(git -C "$S_REPO" branch --show-current), create-branch said $(node_field "$RID" create-branch output | head -c 160)"
    [ "$(log_count graph-gate-approved "$RID")" = 4 ] \
      && ok "A: the next story asked no gate — only consent, run-gate and the two stuck holds were approved" \
      || fail "A: gate approvals $(log_count graph-gate-approved "$RID")"
    release_ship
  else
    fail "A: the second story never reached close-out"; release_ship; skip_n A 1
  fi
  if wait_until 120 run_ended "$RID" && run_is "$RID" complete; then
    ok "A: the run completed"
  else
    fail "A: the run is $(run_state "$RID"); select said $(node_field "$RID" select output | head -c 200)"
  fi
  [ "$(node_field "$RID" finish state)" = done ] && node_field "$RID" select output | grep -q NO-STORIES-REMAINING \
    && ok "A: selection found no story left and finish completed the run" || fail "A: finish is $(node_field "$RID" finish state)"
  [ "$(sed -n 2p "$S/shipped")" = PBP1-5367-fixture-story ] && ok "A: the story with no branch shipped from the branch created at its start" \
    || fail "A: second ship was $(sed -n 2p "$S/shipped")"
  git -C "$S/origin.git" cat-file -e main:src/PBP1-5368.txt 2>/dev/null && git -C "$S/origin.git" cat-file -e main:src/PBP1-5367.txt 2>/dev/null \
    && git -C "$S/origin.git" cat-file -e main:upstream-only.txt 2>/dev/null && git -C "$S/origin.git" cat-file -e main:late-origin.txt 2>/dev/null \
    && ok "A: origin's main holds both stories' work, the origin-only commit and the late one" || fail "A: origin main: $(git -C "$S/origin.git" ls-tree -r --name-only main | tr '\n' ' ')"
  [ "$(log_count graph-gate-approved "$(gate_row tracker-consent)")" = 1 ] && [ "$(log_count graph-tracker-grant "$RID")" = 1 ] \
    && ok "A: one consent and one grant covered both stories" || fail "A: consent approvals $(log_count graph-gate-approved "$(gate_row tracker-consent)"), grants $(log_count graph-tracker-grant "$RID")"
  stray=$(awk '{print $2}' "$S/calls" | sort -u | while read -r k; do jq -e --arg k "$k" '.items | index($k)' "$GRANT" >/dev/null 2>&1 || echo "$k"; done)
  [ -s "$S/calls" ] && [ -z "$stray" ] && ok "A: every tracker write targets a granted key ($(wc -l <"$S/calls" | tr -d ' ') writes)" \
    || fail "A: writes outside the grant: ${stray:-<none recorded>}"
  [ "$(stage_keys tracker-started)" = "PBP1-5368 PBP1-5367" ] && ok "A: each STARTED stage named its own story" || fail "A: STARTED wrote to '$(stage_keys tracker-started)'"
  [ "$(stage_keys tracker-pr-opened)" = "PBP1-5368 PBP1-5367" ] && ok "A: each PR OPENED stage named its own story" || fail "A: PR OPENED wrote to '$(stage_keys tracker-pr-opened)'"
  [ "$(stage_keys tracker-done)" = "PBP1-5368 PBP1-5367" ] && ok "A: each MERGED stage named its own story" || fail "A: MERGED wrote to '$(stage_keys tracker-done)'"
else
  fail "A: the run never reached its consent (run ${RID:-none}: $(run_state "${RID:-x}"))"; release_ship; skip_n A 19
fi

# --- B. --auto-approve, a branch only on origin --------------------------------
echo "-- B: --auto-approve — no ordinary gate parks; a branch only on origin is adopted"
new_repos b
story_branch PBP1-5370-remote PBP1-5370
echo moved >"$S_UP/main-moved.txt"
git -C "$S_UP" add -A && git -C "$S_UP" commit -q -m "main moves" && git -C "$S_UP" push -q origin main
git -C "$S_REPO" fetch -q origin
B_TIP=$(git -C "$S/origin.git" rev-parse PBP1-5370-remote)
stand_in "TRACKED epic=$EPIC stories=PBP1-5370 subtasks=none EXIT=0" "PBP1-5370"
export MUXCODE_FRESHNESS_MAX_BEHIND=1
use_bus b
unset MUXCODE_FRESHNESS_MAX_BEHIND
[ -z "$(git -C "$S_REPO" branch --list 'PBP1-5370*')" ] && ok "B: the story's branch exists only on origin" || fail "B: a local branch exists"
as_user graph run --file "$WORK/loop.json" --auto-approve "$EPIC"
RIDB=$(grep -o 'Started run [^ ]*' "$WORK/as-user.out" | awk '{print $3}')
if [ -n "$RIDB" ]; then
  ok "B: the user launched the run --auto-approve"
  wait_until 240 run_ended "$RIDB" && run_is "$RIDB" complete && ok "B: the run completed with no person at any gate" \
    || fail "B: the run is $(run_state "$RIDB") (waiting: $(grep -l '"waiting"' "$BD/graphs/$RIDB/nodes/"*.json 2>/dev/null | xargs -n1 basename 2>/dev/null | tr '\n' ' '))"
  [ "$(jq -r .granted_by "$BD/graphs/$RIDB/tracker-grant.json" 2>/dev/null)" = auto-approve ] && ok "B: the consent's grant is attributed auto-approve" \
    || fail "B: grant: $(cat "$BD/graphs/$RIDB/tracker-grant.json" 2>/dev/null)"
  logged graph-gate-approved "$(gate_row run-gate) approved by auto-approve" \
    && ok "B: the run-gate was approved by auto-approve" || fail "B: no auto-approve row for run-gate"
  [ "$(cat "$S/shipped")" = PBP1-5370-remote ] && ok "B: the story shipped from the origin branch it adopted" || fail "B: shipped '$(cat "$S/shipped" | tr '\n' ' ')'"
  [ "$(node_field "$RIDB" sync outcome)" = success ] && [ "$(node_field "$RIDB" ship outcome)" = success ] \
    && grep -qx PBP1-5370-remote "$S/merge-synced" 2>/dev/null && git -C "$S/origin.git" merge-base --is-ancestor "$B_TIP" main \
    && git -C "$S/origin.git" cat-file -e main:main-moved.txt 2>/dev/null && git -C "$S/origin.git" cat-file -e main:PBP1-5370-start.txt 2>/dev/null \
    && ok "B: the loop's sync merged origin/main into the adopted branch, never rewriting origin's commits, and ship pushed it" \
    || fail "B: sync $(node_field "$RIDB" sync outcome) ($(node_field "$RIDB" sync output | head -c 120)), ship $(node_field "$RIDB" ship outcome): $(node_field "$RIDB" ship output | head -c 160)"
  [ "$(ls "$S_REPO"/docs/requirements/*/PBP1-5370* 2>/dev/null | wc -l | tr -d ' ')" = 1 ] && ok "B: no second doc was drafted" \
    || fail "B: docs: $(ls "$S_REPO"/docs/requirements/*/PBP1-5370* 2>/dev/null | tr '\n' ' ')"
else
  fail "B: launch: $(head -3 "$WORK/as-user.out" 2>/dev/null)"; skip_n B 6
fi

# --- C. A dirty tree stops the loop ---------------------------------------------
echo "-- C: an untracked file on main stops the run at preflight"
new_repos c
echo stray >"$S_REPO/stray.txt"
SUM=$(cksum <"$S_REPO/stray.txt")
stand_in "TRACKED epic=$EPIC stories=PBP1-5367 subtasks=none EXIT=0" "PBP1-5367"
use_bus c
RIDC="$(start_run "$EPIC")"
if [ -n "$RIDC" ] && approve_at "$RIDC" tracker-consent 60 && approve_at "$RIDC" run-gate 60; then
  wait_until 60 run_ended "$RIDC" && run_is "$RIDC" failed && [ "$(node_field "$RIDC" preflight outcome)" = failure ] \
    && ok "C: the run failed at preflight" || fail "C: run $(run_state "$RIDC"), preflight $(node_field "$RIDC" preflight outcome)"
  never_dispatched "$RIDC" select && never_dispatched "$RIDC" draft && never_dispatched "$RIDC" ship \
    && ok "C: select, draft and ship were never dispatched" || fail "C: select=$(node_field "$RIDC" select state) draft=$(node_field "$RIDC" draft state)"
  [ "$(cksum <"$S_REPO/stray.txt" 2>/dev/null)" = "$SUM" ] && [ "$(git -C "$S_REPO" branch --show-current)" = main ] \
    && [ -z "$(git -C "$S_REPO" stash list)" ] && [ "$(dirty)" = "?? stray.txt " ] \
    && ok "C: the file, the branch and an empty stash are unchanged" || fail "C: branch $(git -C "$S_REPO" branch --show-current), status '$(dirty)', stash '$(git -C "$S_REPO" stash list)'"
else
  fail "C: the run never passed its consent and run-gate"; skip_n C 2
fi

# --- D. Failed resolves -----------------------------------------------------------
echo "-- D: negative controls — a failed or untracked resolve selects nothing"
new_repos d
stand_in "NO-STORIES: the search returned nothing. EXIT=1" "PBP1-5367"
use_bus d
RIDD="$(start_run "$EPIC")"
if [ -n "$RIDD" ] && wait_until 60 run_ended "$RIDD"; then
  run_is "$RIDD" failed && never_dispatched "$RIDD" select && never_dispatched "$RIDD" tracker-consent \
    && ok "D: a failed resolve failed the run, nothing selected" || fail "D: run $(run_state "$RIDD"), select $(node_field "$RIDD" select state)"
else
  fail "D: the failed-resolve run did not end ($(run_state "${RIDD:-x}"))"
fi
stand_in "UNTRACKED EXIT=0" "PBP1-5367"
RIDD2="$(start_run "$EPIC")"
if [ -n "$RIDD2" ] && wait_until 60 run_ended "$RIDD2"; then
  run_is "$RIDD2" failed && [ -n "$(node_field "$RIDD2" resolve-failed task_id)" ] && never_dispatched "$RIDD2" select \
    && ok "D: an untracked resolve failed the run through resolve-failed" || fail "D: run $(run_state "$RIDD2"), resolve-failed $(node_field "$RIDD2" resolve-failed state)"
  [ ! -f "$BD/graphs/$RIDD2/tracker-grant.json" ] && ok "D: no grant was written" || fail "D: a grant exists for an untracked run"
else
  fail "D: the untracked run did not end"; skip_n D 1
fi

# --- E. A stage outside the grant ----------------------------------------------------
echo "-- E: negative control — a stage naming a story outside the grant is refused"
new_repos e
stand_in "TRACKED epic=$EPIC stories=PBP1-5367 subtasks=none EXIT=0" "PBP1-9999"
use_bus e
RIDE="$(start_run "$EPIC")"
if [ -n "$RIDE" ] && approve_at "$RIDE" tracker-consent 60 && approve_at "$RIDE" run-gate 60; then
  wait_until 90 logged tracker-write-refused "PBP1-9999" && ok "E: the STARTED stage naming PBP1-9999 was refused at the send" \
    || fail "E: no tracker-write-refused row naming PBP1-9999 (tracker-started $(node_field "$RIDE" tracker-started state))"
  ! grep -q PBP1-9999 "$S/calls" && ok "E: no write to PBP1-9999 reached plan" || fail "E: plan wrote to PBP1-9999"
  as_user graph cancel "$RIDE"
else
  fail "E: the run never passed its consent and run-gate"; skip_n E 1
fi

# --- F. A late merge with merge-only content -------------------------------------------
echo "-- F: a merge pushed to origin's branch while ship-gate waits refuses the ship"
new_repos f
story_branch PBP1-5371-remote PBP1-5371
git -C "$S_REPO" fetch -q origin
stand_in "TRACKED epic=$EPIC stories=PBP1-5371 subtasks=none EXIT=0" "PBP1-5371"
use_bus f
hold_ship
RIDF="$(start_run "$EPIC")"
if [ -n "$RIDF" ] && approve_at "$RIDF" tracker-consent 60 && approve_at "$RIDF" run-gate 60 \
  && wait_until 120 at_ship; then
  # The merge's parents are the branch tip and its parent, both already in the
  # work clone, so git cherry lists nothing; its one change exists only in the
  # merge's own tree.
  git -C "$S_UP" fetch -q origin
  git -C "$S_UP" switch -q PBP1-5371-remote 2>/dev/null || git -C "$S_UP" switch -q -c PBP1-5371-remote origin/PBP1-5371-remote
  git -C "$S_UP" reset -q --hard origin/PBP1-5371-remote
  echo "resolution" >"$S_UP/merge-only.txt"
  git -C "$S_UP" add merge-only.txt
  MERGE_SHA=$(git -C "$S_UP" commit-tree "$(git -C "$S_UP" write-tree)" -p HEAD -p HEAD~1 -m "merge with a resolution of its own")
  git -C "$S_UP" push -q origin "$MERGE_SHA:refs/heads/PBP1-5371-remote"
  git -C "$S_UP" reset -q --hard origin/PBP1-5371-remote
  git -C "$S_UP" switch -q main
  [ -z "$(git -C "$S_REPO" fetch -q origin && git -C "$S_REPO" cherry HEAD origin/PBP1-5371-remote | grep '^+')" ] \
    && ok "F: git cherry alone sees nothing missing — the merge is cherry's blind spot" || fail "F: the fixture merge carries a commit cherry lists"
  release_ship
  if wait_until 90 node_is "$RIDF" ship-stuck-gate waiting; then
    [ "$(git -C "$S/origin.git" rev-parse PBP1-5371-remote)" = "$MERGE_SHA" ] && git -C "$S/origin.git" cat-file -e "PBP1-5371-remote:merge-only.txt" 2>/dev/null \
      && ok "F: the ship was refused at ship-stuck-gate and the merge's content is intact on origin" \
      || fail "F: origin's branch is $(git -C "$S/origin.git" rev-parse PBP1-5371-remote), want $MERGE_SHA"
  else
    fail "F: ship went on over the late merge (ship $(node_field "$RIDF" ship outcome): $(node_field "$RIDF" ship output | head -c 160))"
  fi
  as_user graph cancel "$RIDF"
else
  fail "F: the run never reached ship (run ${RIDF:-none}: $(run_state "${RIDF:-x}"))"; release_ship; skip_n F 1
fi

# --- G. A merge the branch already holds survives ship ---------------------------------
echo "-- G: main moves while ship-gate waits — ship merges, keeping the branch's own merge"
new_repos g
story_branch PBP1-5372-remote PBP1-5372
git -C "$S_UP" switch -q PBP1-5372-remote
echo "resolution" >"$S_UP/merge-only.txt"
git -C "$S_UP" add merge-only.txt
HELD_MERGE=$(git -C "$S_UP" commit-tree "$(git -C "$S_UP" write-tree)" -p HEAD -p HEAD~1 -m "merge with a resolution of its own")
git -C "$S_UP" push -q origin "$HELD_MERGE:refs/heads/PBP1-5372-remote"
git -C "$S_UP" reset -q --hard "$HELD_MERGE"
git -C "$S_UP" switch -q main
git -C "$S_REPO" fetch -q origin
stand_in "TRACKED epic=$EPIC stories=PBP1-5372 subtasks=none EXIT=0" "PBP1-5372"
use_bus g
hold_ship
RIDG="$(start_run "$EPIC")"
if [ -n "$RIDG" ] && approve_at "$RIDG" tracker-consent 60 && approve_at "$RIDG" run-gate 60 \
  && wait_until 120 at_ship; then
  git -C "$S_REPO" cat-file -e HEAD:merge-only.txt 2>/dev/null && [ -z "$(git -C "$S_REPO" rev-list --merges "HEAD..$HELD_MERGE")" ] \
    && ok "G: the adopted branch holds the merge and its merge-only content" || fail "G: the adopted branch lacks the held merge"
  echo moved >"$S_UP/main-moved.txt"
  git -C "$S_UP" add -A && git -C "$S_UP" commit -q -m "main moves before ship" && git -C "$S_UP" push -q origin main
  release_ship
  if wait_until 120 node_is "$RIDG" merge done && [ "$(node_field "$RIDG" ship outcome)" = success ]; then
    git -C "$S/origin.git" merge-base --is-ancestor "$HELD_MERGE" main && git -C "$S/origin.git" cat-file -e main:merge-only.txt 2>/dev/null \
      && git -C "$S/origin.git" cat-file -e main:main-moved.txt 2>/dev/null \
      && ok "G: ship kept the held merge itself — origin's main holds it, its merge-only content and main's new commit" \
      || fail "G: origin main $(git -C "$S/origin.git" rev-parse main) lacks the held merge $HELD_MERGE or its content: $(git -C "$S/origin.git" ls-tree -r --name-only main | tr '\n' ' ')"
  else
    fail "G: ship did not go through (ship $(node_field "$RIDG" ship outcome): $(node_field "$RIDG" ship output | head -c 160); merge $(node_field "$RIDG" merge state))"
  fi
  run_ended "$RIDG" || as_user graph cancel "$RIDG"
else
  fail "G: the run never reached ship (run ${RIDG:-none}: $(run_state "${RIDG:-x}"))"; release_ship; skip_n G 1
fi

# --- Isolation ------------------------------------------------------------------------
tmux list-sessions -F '#S' 2>/dev/null | grep -q "^epic-loop-a-$$" \
  && ok "the scratch sessions live on the private tmux server" || fail "the private tmux server does not hold the scratch session"
case "$BD" in "$WORK"/*) ok "the scratch bus dir is under the work dir" ;; *) fail "the scratch bus dir is $BD, outside $WORK" ;; esac
ls -d "$OUTER_BUS_BASE"/*epic-loop-*-$$ >/dev/null 2>&1 \
  && fail "a scratch bus dir leaked into the caller's bus base $OUTER_BUS_BASE" \
  || ok "nothing written under the caller's bus base (${OUTER_BUS_BASE:-unresolved})"
[ -f "$WORK/memory/shared.md" ] && [ -d "$WORK/global-memory" ] \
  && ok "init created project and global memory under the work dir" || fail "no scratch memory: $(ls "$WORK/memory" "$WORK/global-memory" 2>&1 | tr '\n' ' ')"
leaked=""
[ -n "$CALLER_MEMORY" ] && [ -z "$CALLER_SHARED_BEFORE" ] && [ -f "$CALLER_MEMORY/shared.md" ] && leaked="$leaked $CALLER_MEMORY/shared.md"
[ -n "$CALLER_GLOBAL" ] && [ -z "$CALLER_GLOBAL_BEFORE" ] && [ -d "$CALLER_GLOBAL" ] && leaked="$leaked $CALLER_GLOBAL"
[ -z "$leaked" ] && ok "init created nothing in the caller's memory roots (${CALLER_MEMORY:-none} ${CALLER_GLOBAL:-none})" \
  || fail "init created memory in the caller's roots:$leaked"

# ── Coverage floor ─────────────────────────────────────────────────
echo
echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS) ==="
if [ "$PASS" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $PASS — a section was skipped or double-counted"
  exit 1
fi
[ "$FAIL" -eq 0 ] || exit 1
exit 0
