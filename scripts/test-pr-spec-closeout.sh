#!/usr/bin/env bash
# Integration test for MUX-252: a PR is not opened, nor merged, around a spec
# still in docs/requirements/drafts/.
#
# Hermetic: muxcode built from the tree (MUXCODE_PR_SPEC_CLOSEOUT_BIN overrides
# the binary under test), scratch HOME, state, lifecycle log and bus, a scratch
# repo with a bare origin, a scratch daemon on a private tmux server. `gh` is
# shimmed on PATH and only records its calls. The commit, watch and plan agents
# are played by the script: each reads its inbox and answers by the node its
# dispatch's `Origin:` line names. A PR request is a real `hook guard` call as
# the commit agent (Claude payload) for `cd <repo> && gh pr create …`, run
# against the shim only when the guard allows it — the road a live commit agent
# takes. The user's actions (pr-override, gate approvals) run through
# `tmux run-shell`, whose ancestry holds no agent runtime (BusActorVerified).
#
#   A  a draft with open items refuses the PR: no gh call, the message names
#      spec, count, first open item, remedy and override; one pr-spec-refused row
#   B  pr-override as the commit agent is refused (pr-override-refused); granted
#      as the user, one gh pr create runs and pr-override-spent names it; a
#      second request is refused again
#   C  the spec closed out: the request runs gh pr create, no row
#   D  negative control — a branch with no spec runs gh pr create, no row
#   E  a spec whose only open items are under `### Post-merge` passes the
#      close-out guard (close-spec is dispatched) and, once closed out, its PR
#      request passes. The move to completed/ and the "Complete (N post-merge
#      open)" status line are the stand-in plan's own writes — preconditions,
#      not counted: no production code performs them
#   F  negative control — the same items under `### Deferred` refuse close-out
#      (the run fails, plan gets nothing) and the PR request is refused
#   G  negative control — a 50-spec-to-pr-shaped run (ship gate → close-spec →
#      PR node) reaches its PR through one gate, with no refusal
#   H  a real 110-pr-merge run on a draft-spec branch parks at spec-gate before
#      any merge dispatch, then merges once approved; with the spec closed out
#      it reaches merge-gate and spec-gate never runs
#   I  muxcode spec stale lists a merged draft (with its PR) and a completed
#      spec with post-merge items open, omits an unmerged draft, writes nothing
#   J  control — a build from a copy without CheckPRSpecGuard in the guard list
#      runs gh pr create for the open draft with no row: the 2026-12-01
#      PBP1-5340 outcome
#
# Usage: bash scripts/test-pr-spec-closeout.sh
set -uo pipefail
export MUXCODE_CONSUMER_GUARD=0 # agents are played by reading their inboxes (MUX-145)

PASS=0
FAIL=0
EXPECTED_PASS=52

for t in jq go tmux git; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
PLANNER="$ROOT/agents/planner.md"
WORK=$(mktemp -d /tmp/pr-spec-closeout-XXXXXX)
. "$ROOT/scripts/lib/private-tmux.sh"
private_tmux_init "$WORK/tmux"
DPID=""
cleanup() {
  [ -n "$DPID" ] && kill "$DPID" 2>/dev/null
  private_tmux_kill
  cd / 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local GOFLAGS=-buildvcs=false

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { if eval "$1"; then ok "$2"; else fail "$2${3:+ — $3}"; fi; }
# precondition — fixture setup the script itself performs: a failure fails the
# run, a success counts nothing, since no production change could break it.
precondition() { eval "$1" || fail "precondition: $2${3:+ — $3}"; }

# --- Build -----------------------------------------------------------------
mkdir -p "$WORK/bin" "$WORK/shim"
if [ -n "${MUXCODE_PR_SPEC_CLOSEOUT_BIN:-}" ]; then
  MUX="$(cd "$(dirname "$MUXCODE_PR_SPEC_CLOSEOUT_BIN")" && pwd)/$(basename "$MUXCODE_PR_SPEC_CLOSEOUT_BIN")"
else
  (cd "$ROOT/tools/muxcode" && go build -o "$WORK/bin/muxcode" .) || { echo "SKIP: go build muxcode failed"; exit 2; }
  MUX="$WORK/bin/muxcode"
fi

# The control: the tree with CheckPRSpecGuard dropped from GuardDecisionFor's list.
mkdir -p "$WORK/ctl"
(cd "$ROOT/tools/muxcode" && tar --exclude ./bin -cf - .) | (cd "$WORK/ctl" && tar -xf -)
perl -pi -e 's/, CheckPRSpecGuard\}/}/' "$WORK/ctl/bus/hook.go"
CTL_BUILT=no
if ! grep -q 'CheckPIIPipeGuard, CheckPRSpecGuard}' "$WORK/ctl/bus/hook.go" \
   && (cd "$WORK/ctl" && go build -o "$WORK/bin/muxcode-ctl" .) 2>"$WORK/ctl-build.err"; then
  CTL_BUILT=yes
fi

CALLS="$WORK/gh.calls"
: >"$CALLS"
cat >"$WORK/shim/gh" <<EOF
#!/usr/bin/env bash
echo "gh \$*" >>"$CALLS"
EOF
chmod +x "$WORK/shim/gh"
gh_count() { grep -c "^gh pr $1" "$CALLS" 2>/dev/null || true; }

# --- Isolation -------------------------------------------------------------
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
export MUXCODE_RESPONSE_SUPPRESS_WINDOW=0 MUXCODE_COMMIT_CLI=claude
unset MUXCODE_COMMIT_AUTHORITY_ROLES MUXCODE_GATE_AUTHORITY_ROLES MUXCODE_ATLASSIAN_AUTHORITY_ROLES 2>/dev/null || true
export BUS_SESSION="prspec-$$"
LOG="$MUXCODE_LIFECYCLE_LOG_DIR/$BUS_SESSION.log"

# --- Scratch repo with a bare origin ----------------------------------------
REPO="$WORK/repo"
export MUXCODE_SESSION_REPO_DIR="$REPO"
git init -q --bare -b main "$WORK/origin.git"
git init -q -b main "$REPO"
git -C "$REPO" -c user.email=t@example.invalid -c user.name=t commit -q --allow-empty -m seed
git -C "$REPO" remote add origin "$WORK/origin.git"
git -C "$REPO" push -q origin main
mkdir -p "$REPO/docs/requirements/drafts" "$REPO/docs/requirements/completed"
on_branch() { git -C "$REPO" checkout -q -B "$1" main; }

# spec_file ID TAIL-HEADING — a draft whose Phase 1 is done and whose two open
# items sit under TAIL-HEADING ("### Phase 2: Open" keeps them in a phase).
spec_file() {
  cat <<EOF
# $1: fixture

## Implementation

### Phase 1: Build
- [x] the finished step

$2
- [ ] first open step
- [ ] second open step

## Status

In Progress
EOF
}
done_spec() { printf '# %s: done\n\n## Implementation\n\n### Phase 1: Build\n- [x] all of it\n\n## Status\n\nIn Progress\n' "$1"; }

# --- Session and daemon -----------------------------------------------------
tmux new-session -d -s "$BUS_SESSION" -n edit -x 120 -y 30 -c "$WORK" 2>/dev/null
"$MUX" init >/dev/null 2>&1
"$MUX" watch "$BUS_SESSION" --poll 1 >"$WORK/daemon.log" 2>&1 &
DPID=$!
BD="$("$MUX" bus-dir "$BUS_SESSION")"

# as_user BIN ARGS… — muxcode where no agent runtime is an ancestor (see header).
as_user() {
  local bin=$1 out="$WORK/as-user.out"; shift
  rm -f "$out" "$out.rc"
  tmux run-shell -t "$BUS_SESSION" "cd '$REPO' && env -u AGENT_ROLE -u BUS_ROLE HOME='$HOME' \
XDG_STATE_HOME='$XDG_STATE_HOME' MUXCODE_BUS_BASE='$MUXCODE_BUS_BASE' MUXCODE_CONFIG='$MUXCODE_CONFIG' \
MUXCODE_LIFECYCLE_LOG_DIR='$MUXCODE_LIFECYCLE_LOG_DIR' BUS_SESSION='$BUS_SESSION' \
MUXCODE_SESSION_REPO_DIR='$REPO' MUXCODE_DEDUP_WINDOW=0 MUXCODE_CONSUMER_GUARD=0 \
MUXCODE_BRANCH_TIME_DISABLE=1 MUXCODE_TMP_CLEANUP_THRESHOLD=0 '$bin' $* >'$out' 2>&1; echo \$? >'$out.rc'"
  return "$(cat "$out.rc" 2>/dev/null || echo 99)"
}

rows() { grep -c "\"event\":\"$1\"" "$LOG" 2>/dev/null || true; }
rows_naming() { grep "\"event\":\"$1\"" "$LOG" 2>/dev/null | grep -c -- "$2" || true; }

# pr_request BIN BRANCH — the commit agent's `gh pr create` for the checkout:
# judged by `hook guard`, run against the shim only when allowed. Sets VERDICT
# (ALLOWED, BLOCKED or ERROR) and GUARD_OUT.
pr_request() {
  local cmd="cd $REPO && gh pr create --base main --title 'PR for $2' --body body" payload rc=0
  payload=$(jq -cn --arg c "$cmd" '{tool_name: "Bash", tool_input: {command: $c}}')
  GUARD_OUT=$(printf '%s' "$payload" | AGENT_ROLE=commit BUS_ROLE=commit "$1" hook guard 2>"$WORK/guard.err") || rc=$?
  if [ "$rc" -ne 0 ]; then VERDICT=ERROR
  elif [ -z "$GUARD_OUT" ]; then VERDICT=ALLOWED; PATH="$WORK/shim:$PATH" bash -c "$cmd"
  elif printf '%s' "$GUARD_OUT" | grep -q BLOCKED; then VERDICT=BLOCKED
  else VERDICT=ERROR
  fi
}

# close_out_as_plan REL — plan's hand close-out by agents/planner.md: the spec
# moves to completed/, its status reads Complete with the open post-merge count
# (when any), and the pointer follows it.
close_out_as_plan() {
  local rel=$1 name post dest
  name=$(basename "$rel")
  dest="docs/requirements/completed/$name"
  post=$(awk '/^### Post-merge/{p=1;next} /^##/{p=0} p&&/^- \[ \]/{n++} END{print n+0}' "$REPO/$rel")
  mv "$REPO/$rel" "$REPO/$dest"
  if [ "$post" -gt 0 ]; then
    perl -0pi -e "s/## Status\n\nIn Progress/## Status\n\nComplete ($post post-merge open)/" "$REPO/$dest"
  else
    perl -0pi -e 's/## Status\n\nIn Progress/## Status\n\nComplete/' "$REPO/$dest"
  fi
  (cd "$REPO" && AGENT_ROLE=plan "$MUX" spec set "$dest" >/dev/null 2>&1)
}

# respond ROLE — the agent reads its whole inbox and answers each graph
# dispatch by the node its Origin line names.
respond() {
  local role=$1 out f node id reply
  out=$(AGENT_ROLE="$role" "$MUX" inbox 2>/dev/null)
  [ -n "$out" ] || return 0
  rm -f "$WORK"/blk.*
  printf '%s\n' "$out" | awk -v d="$WORK" '/^--- Message from /{n++} n{print > (d "/blk." n)}'
  for f in "$WORK"/blk.*; do
    [ -f "$f" ] || continue
    grep -q '^Type: request' "$f" || continue
    id=$(sed -n 's/^To reply: .*--reply-to \([^ ]*\).*/\1/p' "$f" | head -1)
    node=$(sed -n 's/^Origin: graph run [^ ]* · node \([^ ]*\) .*/\1/p' "$f" | head -1)
    [ -n "$id" ] || continue
    echo "$role $node" >>"$WORK/dispatches.log"
    case "$node" in
      find-pr) reply="PR-CONFIRMED EXIT=0" ;;
      read-comments|recheck-comments) reply="NO-ACTIONABLE-COMMENTS EXIT=0" ;;
      ci-watch) reply="CI-GREEN EXIT=0" ;;
      merge) PATH="$WORK/shim:$PATH" gh pr merge --squash --delete-branch; reply="merged EXIT=0" ;;
      close-spec) close_out_as_plan "$CLOSE_REL"; reply="closed out $CLOSE_REL EXIT=0" ;;
      pr) pr_request "$MUX" "$(git -C "$REPO" rev-parse --abbrev-ref HEAD)"
          if [ "$VERDICT" = ALLOWED ]; then reply="PR created EXIT=0"; else reply="PR refused: $VERDICT EXIT=1"; fi ;;
      *) reply="done EXIT=0" ;;
    esac
    AGENT_ROLE="$role" "$MUX" send edit "$(sed -n 's/.*Action: \([^ ]*\).*/\1/p' "$f" | head -1)" "$reply" \
      --type response --reply-to "$id" >>"$WORK/replies.log" 2>&1
  done
}

node_field() { jq -r ".$3 // \"\"" "$BD/graphs/$1/nodes/$2.json" 2>/dev/null; }
run_state()  { jq -r '.state // ""' "$BD/graphs/$1/run.json" 2>/dev/null; }
node_is() { [ "$(node_field "$1" "$2" state)" = "$3" ]; }
run_is()  { [ "$(run_state "$1")" = "$2" ]; }
# pump SECS COND… — answer commit, watch and plan until COND holds.
pump() {
  local n=$(($1 * 2)) i; shift
  for ((i = 0; i < n; i++)); do
    "$@" && return 0
    respond commit; respond watch; respond plan
    sleep 0.5
  done
  "$@"
}
start_run() { AGENT_ROLE=auto "$MUX" graph run "$@" 2>&1 | grep -o 'Started run [^ ]*' | awk '{print $3}'; }
approve() { as_user "$MUX" graph approve "$1" "$2"; }
inbox_has_action() { AGENT_ROLE="$1" "$MUX" inbox --peek 2>/dev/null | grep -q "Action: $2"; }

cat >"$WORK/close.json" <<'EOF'
{"name": "pr-spec-close", "start": "gate",
 "nodes": [
   {"id": "gate", "type": "wait_human", "message": "Approve the close-out"},
   {"id": "close-spec", "type": "send", "role": "plan", "action": "update-docs", "guard": "spec-complete", "message": "Close out the active requirements doc"},
   {"id": "commit-spec", "type": "send", "role": "commit", "action": "commit", "message": "Commit the spec move"}],
 "edges": [{"from": "gate", "to": "close-spec"}, {"from": "close-spec", "to": "commit-spec"}]}
EOF
cat >"$WORK/shaped50.json" <<'EOF'
{"name": "pr-spec-shaped50", "start": "ship-gate",
 "nodes": [
   {"id": "ship-gate", "type": "wait_human", "message": "Approve close-out, commit and PR"},
   {"id": "close-spec", "type": "send", "role": "plan", "action": "update-docs", "guard": "spec-complete", "message": "Close out the active requirements doc"},
   {"id": "pr", "type": "send", "role": "commit", "action": "commit", "message": "Commit the close-out, push and create the PR"}],
 "edges": [{"from": "ship-gate", "to": "close-spec"}, {"from": "close-spec", "to": "pr"}]}
EOF

echo "=== MUX-252 PR spec close-out integration test ==="
check '[ "$CTL_BUILT" = yes ]' "setup: control build without CheckPRSpecGuard compiled" "$(head -c 300 "$WORK/ctl-build.err" 2>/dev/null)"
check 'kill -0 "$DPID" 2>/dev/null' "setup: scratch daemon running" "$(tail -3 "$WORK/daemon.log")"

# --- A. An open draft refuses the PR ------------------------------------------
echo "-- A: a draft with open items refuses the PR"
on_branch MUX-901-open-draft
spec_file MUX-901 "### Phase 2: Open" >"$REPO/docs/requirements/drafts/MUX-901-open-draft.md"
pr_request "$MUX" MUX-901-open-draft
check '[ "$VERDICT" = BLOCKED ]' "A: the guard refuses gh pr create" "got $VERDICT: $GUARD_OUT $(cat "$WORK/guard.err")"
check '[ "$(gh_count create)" -eq 0 ]' "A: no gh pr create recorded"
check 'grep -q "docs/requirements/drafts/MUX-901-open-draft.md" <<<"$GUARD_OUT"' "A: the refusal names the spec path"
check 'grep -q "2 open item(s)" <<<"$GUARD_OUT" && grep -q "first open step" <<<"$GUARD_OUT"' "A: it names the open count and the first open item"
check 'grep -q "Close the spec out first" <<<"$GUARD_OUT" && grep -q "pr-override MUX-901-open-draft" <<<"$GUARD_OUT"' "A: it names the close-out remedy and the user's override"
check '[ "$(rows_naming pr-spec-refused MUX-901-open-draft)" -eq 1 ]' "A: exactly one pr-spec-refused row names the branch"

# --- B. The override -----------------------------------------------------------
echo "-- B: the override — refused to the commit agent, single-use for the user"
rc=0; (cd "$REPO" && AGENT_ROLE=commit BUS_ROLE=commit "$MUX" pr-override MUX-901-open-draft >"$WORK/ovr-commit.out" 2>&1) || rc=$?
check '[ "$rc" -ne 0 ]' "B: pr-override as the commit agent exits non-zero" "$(cat "$WORK/ovr-commit.out")"
check '[ "$(rows_naming pr-override-refused MUX-901-open-draft)" -eq 1 ]' "B: pr-override-refused names the branch"
pr_request "$MUX" MUX-901-open-draft
check '[ "$VERDICT" = BLOCKED ] && [ "$(gh_count create)" -eq 0 ]' "B: after the commit agent's attempt the PR is still refused"
rc=0; as_user "$MUX" pr-override MUX-901-open-draft || rc=$?
check '[ "$rc" -eq 0 ]' "B: pr-override as the user is granted" "$(cat "$WORK/as-user.out")"
check '[ "$(rows_naming pr-override-granted "granted by user")" -eq 1 ]' "B: pr-override-granted names the user"
pr_request "$MUX" MUX-901-open-draft
check '[ "$VERDICT" = ALLOWED ] && [ "$(gh_count create)" -eq 1 ]' "B: with the override, one gh pr create runs" "got $VERDICT: $GUARD_OUT"
check '[ "$(rows_naming pr-override-spent MUX-901-open-draft)" -eq 1 ]' "B: pr-override-spent names the branch and the override"
pr_request "$MUX" MUX-901-open-draft
check '[ "$VERDICT" = BLOCKED ] && [ "$(gh_count create)" -eq 1 ]' "B: a second request is refused again — single use"
check '[ "$(rows_naming pr-spec-refused MUX-901-open-draft)" -eq 3 ]' "B: each refusal wrote its row (3 in all)"

# --- C. Closed out -------------------------------------------------------------
echo "-- C: the spec closed out"
before_rows=$(rows pr-spec-refused)
perl -pi -e 's/- \[ \]/- [x]/' "$REPO/docs/requirements/drafts/MUX-901-open-draft.md"
CLOSE_REL=docs/requirements/drafts/MUX-901-open-draft.md close_out_as_plan docs/requirements/drafts/MUX-901-open-draft.md
"$MUX" spec clear >/dev/null 2>&1
pr_request "$MUX" MUX-901-open-draft
check '[ "$VERDICT" = ALLOWED ] && [ "$(gh_count create)" -eq 2 ]' "C: the closed-out spec's PR runs gh pr create" "got $VERDICT: $GUARD_OUT"
check '[ "$(rows pr-spec-refused)" -eq "$before_rows" ]' "C: no row"

# --- D. No spec ------------------------------------------------------------------
echo "-- D: negative control — branches with no spec"
for b in feature-no-id MUX-999-no-spec; do
  on_branch "$b"
  pr_request "$MUX" "$b"
  check '[ "$VERDICT" = ALLOWED ]' "D: $b — gh pr create allowed" "got $VERDICT: $GUARD_OUT"
done
check '[ "$(gh_count create)" -eq 4 ]' "D: both ran gh pr create"
check '[ "$(rows pr-spec-refused)" -eq "$before_rows" ]' "D: no row"

# --- E. Post-merge items close out ---------------------------------------------
echo "-- E: only post-merge items open — close-out passes, the PR passes"
check 'grep -qF "Items under \`### Post-merge\` do not count" "$PLANNER" && grep -qF "Complete (2 post-merge open)" "$PLANNER"' \
  "E: agents/planner.md's words state the close-out rule and status line the stand-in plan plays (words only, not their execution)"
on_branch MUX-902-post-merge
CLOSE_REL=docs/requirements/drafts/MUX-902-post-merge.md
spec_file MUX-902 "### Post-merge" >"$REPO/$CLOSE_REL"
(cd "$REPO" && "$MUX" spec set "$CLOSE_REL" >/dev/null 2>&1)
pr_request "$MUX" MUX-902-post-merge
check '[ "$VERDICT" = BLOCKED ]' "E: before close-out the draft refuses the PR" "got $VERDICT"
RID_E=$(start_run --file "$WORK/close.json")
pump 20 node_is "$RID_E" gate waiting
approve "$RID_E" gate
pump 40 run_is "$RID_E" complete
check 'run_is "$RID_E" complete' "E: the close-out run completes — the guard dispatched close-spec" "run $(run_state "$RID_E"), close-spec $(node_field "$RID_E" close-spec state)"
precondition '[ -f "$REPO/docs/requirements/completed/MUX-902-post-merge.md" ] && [ ! -f "$REPO/$CLOSE_REL" ]' "E: the stand-in plan moved the spec to completed/"
precondition 'grep -q "^Complete (2 post-merge open)$" "$REPO/docs/requirements/completed/MUX-902-post-merge.md"' "E: the stand-in plan wrote the post-merge status line"
before_rows=$(rows pr-spec-refused); before_gh=$(gh_count create)
pr_request "$MUX" MUX-902-post-merge
check '[ "$VERDICT" = ALLOWED ] && [ "$(gh_count create)" -eq $((before_gh + 1)) ] && [ "$(rows pr-spec-refused)" -eq "$before_rows" ]' \
  "E: its PR request runs gh pr create with no row" "got $VERDICT: $GUARD_OUT"

# --- F. The same items under ### Deferred ----------------------------------------
echo "-- F: negative control — open items under ### Deferred"
on_branch MUX-903-deferred
CLOSE_REL=docs/requirements/drafts/MUX-903-deferred.md
spec_file MUX-903 "### Deferred" >"$REPO/$CLOSE_REL"
(cd "$REPO" && "$MUX" spec set "$CLOSE_REL" >/dev/null 2>&1)
rm -f "$WORK/dispatches.log"
RID_F=$(start_run --file "$WORK/close.json")
pump 20 node_is "$RID_F" gate waiting
approve "$RID_F" gate
pump 30 run_is "$RID_F" failed
check 'run_is "$RID_F" failed && node_is "$RID_F" close-spec failed' "F: the close-out guard refuses — close-spec and the run fail" "run $(run_state "$RID_F"), close-spec $(node_field "$RID_F" close-spec state)"
check '! grep -q "close-spec" "$WORK/dispatches.log" 2>/dev/null && [ -f "$REPO/$CLOSE_REL" ]' "F: plan received nothing and the spec stays in drafts/"
before_gh=$(gh_count create)
pr_request "$MUX" MUX-903-deferred
check '[ "$VERDICT" = BLOCKED ] && [ "$(gh_count create)" -eq "$before_gh" ]' "F: the PR request is refused" "got $VERDICT"
check '[ "$(rows_naming pr-spec-refused MUX-903-deferred)" -eq 1 ]' "F: one pr-spec-refused row names the branch"

# --- G. A 50-spec-to-pr-shaped run ---------------------------------------------
echo "-- G: negative control — ship gate → close-spec → PR, one gate"
on_branch MUX-904-shaped
CLOSE_REL=docs/requirements/drafts/MUX-904-shaped.md
done_spec MUX-904 >"$REPO/$CLOSE_REL"
(cd "$REPO" && "$MUX" spec set "$CLOSE_REL" >/dev/null 2>&1)
before_rows=$(rows pr-spec-refused); before_gh=$(gh_count create); before_appr=$(rows graph-gate-approved)
RID_G=$(start_run --file "$WORK/shaped50.json")
pump 20 node_is "$RID_G" ship-gate waiting
approve "$RID_G" ship-gate
pump 40 run_is "$RID_G" complete
check 'run_is "$RID_G" complete && [ "$(node_field "$RID_G" pr outcome)" = success ]' "G: the run reaches its PR node and completes" "run $(run_state "$RID_G"), pr $(node_field "$RID_G" pr state)/$(node_field "$RID_G" pr outcome)"
check '[ "$(gh_count create)" -eq $((before_gh + 1)) ] && [ "$(rows pr-spec-refused)" -eq "$before_rows" ]' "G: one gh pr create, no refusal row"
check '[ "$(rows graph-gate-approved)" -eq $((before_appr + 1)) ]' "G: exactly one gate approval — no second prompt"

# --- H. 110-pr-merge -------------------------------------------------------------
echo "-- H: 110-pr-merge parks at spec-gate for a draft spec"
"$MUX" spec clear >/dev/null 2>&1
on_branch MUX-905-merge
spec_file MUX-905 "### Phase 2: Open" >"$REPO/docs/requirements/drafts/MUX-905-merge.md"
check '"$MUX" graph validate 110-pr-merge >/dev/null 2>&1' "H: 110-pr-merge validates"
rm -f "$WORK/dispatches.log"
RID_H=$(start_run 110-pr-merge)
pump 60 node_is "$RID_H" spec-gate waiting
check 'node_is "$RID_H" spec-gate waiting' "H: the run parks at spec-gate" "spec-closed $(node_field "$RID_H" spec-closed state)/$(node_field "$RID_H" spec-closed outcome)"
check 'node_is "$RID_H" merge-gate pending && ! grep -q "commit merge" "$WORK/dispatches.log" && [ "$(gh_count merge)" -eq 0 ]' "H: no merge dispatch and no gh pr merge before the gate"
check 'grep -q "MUX-905-merge.md" <<<"$(node_field "$RID_H" spec-closed output)"' "H: the spec-closed verdict names the draft for the gate text" "$(node_field "$RID_H" spec-closed output | head -c 200)"
approve "$RID_H" spec-gate
pump 60 run_is "$RID_H" complete
check 'grep -q "commit merge" "$WORK/dispatches.log" && [ "$(gh_count merge)" -eq 1 ] && [ "$(node_field "$RID_H" merge outcome)" = success ]' \
  "H: approved, the merge is dispatched and gh pr merge runs" "merge $(node_field "$RID_H" merge state)/$(node_field "$RID_H" merge outcome)"
check 'run_is "$RID_H" complete && node_is "$RID_H" merge-gate pending' "H: the run completes through spec-gate alone" "run $(run_state "$RID_H")"

echo "-- H: 110-pr-merge with the spec closed out"
on_branch MUX-908-closed
done_spec MUX-908 >"$REPO/docs/requirements/completed/MUX-908-closed.md"
RID_H2=$(start_run 110-pr-merge)
pump 60 node_is "$RID_H2" merge-gate waiting
check 'node_is "$RID_H2" merge-gate waiting && node_is "$RID_H2" spec-gate pending' "H: a closed-out spec reaches merge-gate with no added gate" "merge-gate $(node_field "$RID_H2" merge-gate state), spec-gate $(node_field "$RID_H2" spec-gate state)"
AGENT_ROLE=auto "$MUX" graph cancel "$RID_H2" >/dev/null 2>&1

# --- I. The stale-drafts report --------------------------------------------------
echo "-- I: muxcode spec stale"
git -C "$REPO" checkout -q main
git -C "$REPO" -c user.email=t@example.invalid -c user.name=t commit -q --allow-empty -m "MUX-906 Ship the merged thing (#77)"
git -C "$REPO" push -q origin main
git -C "$REPO" checkout -q -B MUX-909-reader main
spec_file MUX-906 "### Phase 2: Open" >"$REPO/docs/requirements/drafts/MUX-906-merged.md"
spec_file MUX-907 "### Phase 2: Open" >"$REPO/docs/requirements/drafts/MUX-907-unmerged.md"
git -C "$REPO" fetch -q origin
snap() { git -C "$REPO" status --porcelain --untracked-files=all; git -C "$REPO" for-each-ref; }
before=$(snap)
STALE=$(cd "$REPO" && "$MUX" spec stale 2>&1); rc=$?
echo "$STALE" | sed 's/^/    /'
check '[ "$rc" -eq 0 ]' "I: spec stale exits 0"
check 'grep -q "merged, still in drafts/.*MUX-906-merged.md.*#77" <<<"$STALE"' "I: the merged draft is listed with its PR"
check 'grep -q "post-merge items open.*MUX-902-post-merge.md.*2 post-merge" <<<"$STALE"' "I: the completed spec with post-merge items open is listed"
check '! grep -q "MUX-907" <<<"$STALE"' "I: the unmerged draft is not listed"
check '[ "$(snap)" = "$before" ]' "I: the report changed nothing in the checkout"
STALE_F=$(cd "$REPO" && "$MUX" spec stale --fetch 2>&1)
check 'grep -q "^origin/main: fetched just now" <<<"$STALE_F"' "I: --fetch reports origin/main fetched just now"

# --- J. Control: Phase 4's check removed -------------------------------------------
echo "-- J: control — a build without CheckPRSpecGuard"
on_branch MUX-910-control
spec_file MUX-910 "### Phase 2: Open" >"$REPO/docs/requirements/drafts/MUX-910-control.md"
before_gh=$(gh_count create)
pr_request "$MUX" MUX-910-control
check '[ "$VERDICT" = BLOCKED ] && [ "$(gh_count create)" -eq "$before_gh" ]' "J: the tree's build refuses the open draft (precondition)" "got $VERDICT"
before_rows=$(rows pr-spec-refused)
if [ "$CTL_BUILT" = yes ]; then pr_request "$WORK/bin/muxcode-ctl" MUX-910-control; else VERDICT=ERROR; fi
check '[ "$VERDICT" = ALLOWED ] && [ "$(gh_count create)" -eq $((before_gh + 1)) ]' "J: the control build runs gh pr create for the open draft" "got $VERDICT: $GUARD_OUT"
check '[ "$(rows pr-spec-refused)" -eq "$before_rows" ]' "J: and writes no row — the 2026-12-01 PBP1-5340 outcome"

# --- Isolation checks ------------------------------------------------------------
check 'tmux list-sessions -F "#S" 2>/dev/null | grep -qx "$BUS_SESSION"' "the scratch session lives on the private tmux server"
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
