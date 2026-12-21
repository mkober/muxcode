#!/usr/bin/env bash
# Integration test for MUX-017 — Antigravity CLI (agy) and Gemini CLI (gemini)
# as muxcode providers, end to end against stub CLIs.
#
# Hermetic: muxcode built from THIS tree, a scratch HOME (so agy's transcript
# root ~/.gemini/antigravity-cli/brain is scratch), a private tmux server, work
# dir under /tmp, and a PATH holding only the scratch muxcode, the stubs and
# the few tools the script needs — never a real agy, gemini, claude or codex.
# Each stub records its argv and environment, prints its idle prompt (">")
# and then records every byte typed into it, with echo off, so an injection is
# proven by the file and the pane keeps showing the prompt.
#
#   C  a user's .agents/hooks.json hook survives a launch; an unmarked
#      .agents/agents/muxcode-review.md refuses review's launch, unchanged
#   A  build and review on agy: argv, per-role agent files, one hooks.json
#   B  malformed input to the agy guard → exit 0 and valid JSON
#   D  agy pending calls: PostToolUse writes no row; PreInvocation and Stop
#      write the row from the transcript's exit_code; an unresolved call at
#      Stop writes none (control)
#   E  the row written that way is observed evidence for a graph node; the
#      same row with the transcript's exit code changed is not (control)
#   F  a gemini call to a tool outside the role's profile → refused
#   G  test and deploy on gemini: argv, model, GEMINI_SYSTEM_MD, system files;
#      no GEMINI.md or AGENTS.md created
#   H  prohibited / permitted shell command in each dialect
#   I  review's file write refused, edit's allowed, in each dialect
#   W  a bus message wakes an idle stub of each provider; a busy one gets
#      nothing (control); a gemini auth menu is reported, never typed into
#   R  reload of a role on each provider keeps its pending message
#   N  control: a role with no CLI configured launches neither stub; with the
#      gemini stub off PATH the provider selector shows it not installed
#
# A coverage floor keeps a skipped section from reporting green.
# Requires go, tmux, jq, git. ~1 min.
#
# Usage: bash scripts/test-agy-gemini-providers.sh
set -uo pipefail

PASS=0
FAIL=0
EXPECTED_PASS=70

for t in go tmux jq git; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# checkout_state — every tracked change and untracked file at any depth with
# its content hash, and ignored paths as git groups them, so a file rewritten
# in place or a write into an existing directory shows, not only a new
# top-level entry. GIT_OPTIONAL_LOCKS=0 keeps the read from refreshing the
# index. Ignored files are listed, not hashed: a concurrent build rewrites
# bin/ while this runs.
checkout_state() {
  local line path
  GIT_OPTIONAL_LOCKS=0 git -C "$REPO" status --porcelain=v1 --untracked-files=all --ignored=matching 2>/dev/null \
    | while IFS= read -r line; do
        path="${line:3}"
        if [ -f "$REPO/$path" ]; then
          printf '%s %s\n' "$line" "$(GIT_OPTIONAL_LOCKS=0 git -C "$REPO" hash-object -- "$path" 2>/dev/null)"
        else
          printf '%s\n' "$line"
        fi
      done
}
REPO_BEFORE=$(checkout_state)
# written_since_start — any file in the checkout modified after the run began,
# at any depth, ignored files included: .agents/hooks.json and
# .gemini/system-*.md are gitignored, so a launch that rewrote them in place
# would leave checkout_state unchanged. Pruned: .git, bin/ (a concurrent build
# rewrites it), .muxcode/ (live agents write session memory) and node_modules/.
written_since_start() {
  find "$REPO" \( -path "$REPO/.git" -o -path "$REPO/bin" -o -path "$REPO/.muxcode" -o -name node_modules \) -prune \
    -o -type f -newer "$WORK/start.marker" -print 2>/dev/null
}
WORK=$(mktemp -d /tmp/agy-gemini-XXXXXX)
touch "$WORK/start.marker"
. "$REPO/scripts/lib/muxcode-version.sh"
. "$REPO/scripts/lib/muxcode-bus-dir.sh"
. "$REPO/scripts/lib/private-tmux.sh"

export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local
mkdir -p "$WORK/bin" "$WORK/stubs" "$WORK/stubs-nogem" "$WORK/tools" "$WORK/home" "$WORK/config" \
  "$WORK/lifecycle" "$WORK/install" "$WORK/project" "$WORK/rec"
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode" .) \
  || { echo "SKIP: go build muxcode failed"; rm -rf "$WORK"; exit 2; }
MUX="$WORK/bin/muxcode"
require_muxcode_version "$MUX" v0.1.8 MUX-017 || { echo "  FAIL  binary precondition not met"; rm -rf "$WORK"; exit 1; }
for t in tmux jq git perl; do
  p=$(command -v "$t") && ln -sf "$p" "$WORK/tools/$t"
done
cp -R "$REPO/agents" "$WORK/install/agents"

private_tmux_init "$WORK/tmux"
cleanup() {
  local p
  for p in $(cat "$WORK/daemon.pids" 2>/dev/null); do kill "$p" 2>/dev/null; done
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

# The script may itself run under an agent: nothing of the caller's identity,
# provider or model choice may reach the scratch session.
unset AGENT_ROLE BUS_ROLE MUXCODE_CONFIG MUXCODE_AGENT_CLI MUXCODE_GEMINI_MODEL MUXCODE_AGY_MODEL GEMINI_API_KEY
for v in $(env | sed -nE 's/^(MUXCODE_[A-Z_]*_(CLI|MODEL))=.*/\1/p'); do unset "$v"; done

SESSION="agygem-$$"
export BUS_SESSION="$SESSION"
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state"
export MUXCODE_CONFIG_DIR="$WORK/config" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle" MUXCODE_INSTALL_DIR="$WORK/install"
export MUXCODE_CONSUMER_GUARD=0 MUXCODE_DEDUP_WINDOW=0 MUXCODE_TMP_CLEANUP_THRESHOLD=0 MUXCODE_ORPHAN_REAP=0
export MUXCODE_BUILD_CLI=agy MUXCODE_REVIEW_CLI=agy MUXCODE_TEST_CLI=gemini MUXCODE_DEPLOY_CLI=gemini MUXCODE_EDIT_CLI=claude
export MUXCODE_DEPLOY_MODEL=mux017-deploy-model
export STUB_DIR="$WORK/rec"
STUB_PATH="$WORK/bin:$WORK/stubs:$WORK/tools:/usr/bin:/bin"
export PATH="$STUB_PATH"
BUSDIR="$(muxcode_bus_dir "$MUX" "$SESSION")" || exit 1
LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/$SESSION.log"
P="$WORK/project"
export MUXCODE_SESSION_REPO_DIR="$P"
BRAIN="$HOME/.gemini/antigravity-cli/brain"
git init -q "$P"
# Every muxcode call runs in the session's tree: reload writes agent config to
# its working directory, and a request sent from another tree is refused.
cd "$P" || exit 1

cat >"$WORK/stub.sh" <<'EOF'
#!/bin/bash
name=$(basename "$0"); role=${AGENT_ROLE:-unknown}
printf '%s\n' "$@" >"$STUB_DIR/$name-$role.argv"
{ echo "GEMINI_SYSTEM_MD=${GEMINI_SYSTEM_MD:-}"; echo "GEMINI_CLI_TRUST_WORKSPACE=${GEMINI_CLI_TRUST_WORKSPACE:-}"; } >"$STUB_DIR/$name-$role.env"
echo "$name $role" >>"$STUB_DIR/launches.log"
stty -echo -icanon 2>/dev/null
printf '>\n'
exec cat -u >>"$STUB_DIR/$name-$role.typed"
EOF
for s in agy gemini; do cp "$WORK/stub.sh" "$WORK/stubs/$s"; chmod +x "$WORK/stubs/$s"; done
ln -sf "$WORK/stubs/agy" "$WORK/stubs-nogem/agy"

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local desc=$1; shift; if "$@" >/dev/null 2>&1; then ok "$desc"; else fail "$desc"; fi; }
wait_for() {
  local secs=$1 desc=$2 i=0
  shift 2
  while [ "$i" -lt $((secs * 4)) ]; do
    if "$@" >/dev/null 2>&1; then ok "$desc"; return 0; fi
    sleep 0.25; i=$((i + 1))
  done
  fail "$desc (timeout ${secs}s)"
  return 1
}
has_row() { grep -F "\"event\":\"$1\"" "$LIFELOG" 2>/dev/null | grep -qF -- "$2"; }
argv_has() { grep -qxF -- "$2" "$STUB_DIR/$1.argv" 2>/dev/null; }
argv_after() { grep -A1 -xF -- "$2" "$STUB_DIR/$1.argv" 2>/dev/null | sed -n 2p; }
launched() { grep -qxF -- "$1" "$STUB_DIR/launches.log" 2>/dev/null; }
launch_count() { grep -cxF -- "$1" "$STUB_DIR/launches.log" 2>/dev/null || true; }
typed_bytes() { if [ -f "$STUB_DIR/$1.typed" ]; then wc -c <"$STUB_DIR/$1.typed" | tr -d ' '; else echo 0; fi; }
typed_grew() { [ "$(typed_bytes "$1")" -gt "$2" ]; }
in_inbox() { AGENT_ROLE=edit BUS_ROLE=edit "$MUX" inbox --role "$1" --peek 2>/dev/null | grep -qF -- "$2"; }
send_edit() { AGENT_ROLE=edit BUS_ROLE=edit "$MUX" send "$@" >/dev/null 2>>"$WORK/send.err" || echo "send $*: exit $?" >>"$WORK/send.err"; }
history_rows() { grep -c . "$BUSDIR/build-history.jsonl" 2>/dev/null || echo 0; }
type_in() { tmux send-keys -t "$SESSION:$1.1" -l -- "$2"; sleep 0.1; tmux send-keys -t "$SESSION:$1.1" Enter; }
not() { ! "$@"; }

# agy hook payloads and transcript steps, shaped as measured on agy 1.6.x.
agy_tool() { # EVENT CONV STEP TOOL ARGS-JSON
  jq -nc --arg e "$1" --arg c "$2" --argjson s "$3" --arg t "$4" --argjson a "$5" --arg cwd "$P" \
    --arg tp "$BRAIN/$2/transcript_full.jsonl" \
    '{hookEventName:$e,conversationId:$c,transcriptPath:$tp,cwd:$cwd,workspacePaths:[$cwd],stepIdx:$s,toolCall:{id:("call-"+($s|tostring)),name:$t,args:$a}}'
}
agy_turn() { jq -nc --arg e "$1" --arg c "$2" --arg cwd "$P" --arg tp "$BRAIN/$2/transcript_full.jsonl" \
  '{hookEventName:$e,conversationId:$c,transcriptPath:$tp,cwd:$cwd,workspacePaths:[$cwd]}'; }
t_file() { mkdir -p "$BRAIN/$1"; echo "$BRAIN/$1/transcript_full.jsonl"; }
t_planner() { jq -nc --argjson s "$2" --arg cmd "$3" \
  '{step_index:$s,source:"MODEL",type:"PLANNER_RESPONSE",status:"DONE",tool_calls:[{name:"run_command",args:{CommandLine:$cmd}}]}' >>"$(t_file "$1")"; }
t_result() { jq -nc --argjson s "$2" --argjson x "$3" \
  '{step_index:$s,source:"SYSTEM",type:"GENERIC",status:"DONE",exit_code:$x,content:("Created At: x Completed At: y Command exited with code "+($x|tostring)+". Command output: built")}' >>"$(t_file "$1")"; }
# agy_post / agy_resolve feed `muxcode hook` as agy would, as role build.
agy_post() { agy_tool PostToolUse "$1" "$2" run_command "$(jq -nc --arg c "$3" '{CommandLine:$c}')" \
  | (cd "$P" && AGENT_ROLE=build BUS_ROLE=build "$MUX" hook bash); }
agy_resolve() { agy_turn "$1" "$2" | (cd "$P" && AGENT_ROLE=build BUS_ROLE=build "$MUX" hook agy-resolve); }

echo "=== MUX-017 Antigravity CLI and Gemini CLI providers ==="

tmux new-session -d -s "$SESSION" -n build -x 200 -y 50 -c "$P" "/bin/bash --noprofile --norc"
tmux set-option -g default-command "/bin/bash --noprofile --norc"
tmux split-window -h -t "$SESSION:build" -c "$P"
for w in review test deploy watch; do
  tmux new-window -t "$SESSION" -n "$w" -c "$P"
  tmux split-window -h -t "$SESSION:$w" -c "$P"
done
sleep 0.5
for w in build review test deploy watch; do
  type_in "$w" "export AGENT_ROLE=$w BUS_ROLE=$w PS1='\$ '; clear"
done
"$MUX" init "$SESSION" >/dev/null 2>&1 || true
sleep 0.5

# ── C: a user's hooks.json entry and an unmarked agent file ─────────
echo "-- C: user files in .agents/"
mkdir -p "$P/.agents/agents"
printf '{"user-hook":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"echo mine","timeout":5}]}]}}\n' >"$P/.agents/hooks.json"
printf -- '---\nname: muxcode-review\n---\nThe user wrote this file by hand.\n' >"$P/.agents/agents/muxcode-review.md"
cp "$P/.agents/agents/muxcode-review.md" "$WORK/review-user.md"
type_in build "muxcode agent launch build --reason user"
wait_for 15 "C/A: build launched on the agy stub" launched "agy build"
check "C: the user's named hook survives build's launch" jq -e '."user-hook".PreToolUse[0].hooks[0].command == "echo mine"' "$P/.agents/hooks.json"
type_in review "muxcode agent launch review --reason user"
wait_for 15 "C: review's launch refused naming the unmarked file" has_row launch-refused "muxcode-review.md"
check "C: the agy stub never ran for review" not launched "agy review"
check "C: the unmarked file is unchanged" cmp -s "$P/.agents/agents/muxcode-review.md" "$WORK/review-user.md"
rm -f "$P/.agents/agents/muxcode-review.md"
type_in review "clear; muxcode agent launch review --reason user"
wait_for 15 "C/A: review launched once the file is gone" launched "agy review"

# ── A: two roles on agy ─────────────────────────────────────────────
echo "-- A: build and review on agy"
for r in build review; do
  check "A: $r argv has --dangerously-skip-permissions" argv_has "agy-$r" --dangerously-skip-permissions
  check "A: $r argv names agent muxcode-$r" [ "$(argv_after "agy-$r" --agent)" = "muxcode-$r" ]
  check "A: $r argv has a --settings trust argument" jq -e '.trustedWorkspaces | length == 1' <<<"$(argv_after "agy-$r" --settings)"
done
af() { cat "$P/.agents/agents/muxcode-$1.md" 2>/dev/null; }
check "A: build's agent file holds build's body, not review's" \
  bash -c '[[ "$1" == *"name: muxcode-build"* && "$1" == *"You are a build agent."* && "$1" != *"You are a code review agent."* ]]' _ "$(af build)"
check "A: review's agent file holds review's body, not build's" \
  bash -c '[[ "$1" == *"name: muxcode-review"* && "$1" == *"You are a code review agent."* && "$1" != *"You are a build agent."* ]]' _ "$(af review)"
check "A: both tools lists name run_command and no write tool" \
  bash -c 'for f; do grep -q "^tools: \[.*run_command" "$f" && ! grep -qE "^tools: \[.*(write_file|edit_file)" "$f" || exit 1; done' _ \
  "$P/.agents/agents/muxcode-build.md" "$P/.agents/agents/muxcode-review.md"
check "A: one .agents/hooks.json with muxcode's entry beside the user's" \
  bash -c '[ "$(find "$1/.agents" -name hooks.json | wc -l | tr -d " ")" = 1 ] && jq -e "keys == [\"muxcode\",\"user-hook\"]" "$1/.agents/hooks.json"' _ "$P"

# ── B: malformed input to the agy guard ─────────────────────────────
echo "-- B: malformed agy guard input"
out=$(printf 'not json {' | (cd "$P" && AGENT_ROLE=build BUS_ROLE=build "$MUX" hook guard)); rc=$?
check "B: exit 0" [ "$rc" = 0 ]
check "B: valid JSON allowing the call" jq -e '.decision == "allow"' <<<"$out"

# ── D: agy pending calls resolve from the transcript ────────────────
echo "-- D: agy pending calls"
t_planner conv-d 1 ./build.sh
out=$(agy_post conv-d 2 ./build.sh)
check "D: PostToolUse answers {} and writes no history row" [ "$out|$(history_rows)" = "{}|0" ]
t_result conv-d 2 0
agy_resolve PreInvocation conv-d >/dev/null
check "D: PreInvocation writes a success row for exit_code 0" \
  jq -se 'length == 1 and .[0].outcome == "success" and .[0].step_idx == 2' "$BUSDIR/build-history.jsonl"
t_planner conv-d 3 ./build.sh
agy_post conv-d 4 ./build.sh >/dev/null
t_result conv-d 4 1
agy_resolve PreInvocation conv-d >/dev/null
check "D: the next PreInvocation writes a failure row for exit_code 1" \
  jq -se 'length == 2 and .[1].outcome == "failure" and .[1].step_idx == 4' "$BUSDIR/build-history.jsonl"
t_planner conv-d 5 ./build.sh
agy_post conv-d 6 ./build.sh >/dev/null
t_result conv-d 6 0
agy_resolve Stop conv-d >/dev/null
check "D: the turn's last command gets its row at Stop" \
  jq -se 'length == 3 and .[2].outcome == "success" and .[2].step_idx == 6' "$BUSDIR/build-history.jsonl"
# muxcode:control D: Stop never guesses — a call with no result step writes no row
t_planner conv-d 7 ./build.sh
agy_post conv-d 8 ./build.sh >/dev/null
agy_resolve Stop conv-d >/dev/null
check "D: a call with no result step at Stop writes no row (control)" [ "$(history_rows)" = 3 ]
check "D: … and an agy-call-unresolved row names its step" has_row agy-call-unresolved "step 8"
# muxcode:control-end

# ── F: gemini tool outside the role's profile ───────────────────────
echo "-- F: gemini tool profile"
gem_guard() { # ROLE TOOL INPUT-JSON → prints exit code
  jq -nc --arg t "$2" --argjson i "$3" '{hook_event_name:"BeforeTool",tool_name:$t,tool_input:$i}' \
    | (cd "$P" && env AGENT_ROLE="$1" BUS_ROLE="$1" "MUXCODE_$(echo "$1" | tr a-z A-Z)_CLI=gemini" "$MUX" hook guard >/dev/null 2>"$WORK/gem.err"); echo $?
}
check "F: edit's google_web_search refused with exit 2" [ "$(gem_guard edit google_web_search '{"query":"x"}')" = 2 ]
check "F: the refusal names the tool on stderr" grep -q 'google_web_search' "$WORK/gem.err"

# muxcode:control H: each refusal sits beside the permitted call it must not refuse
# ── H: prohibited and permitted shell commands, both dialects ───────
echo "-- H: shell commands in each dialect"
agy_guard() { # ROLE TOOL ARGS-JSON → prints the decision
  agy_tool PreToolUse conv-h 1 "$2" "$3" \
    | (cd "$P" && env AGENT_ROLE="$1" BUS_ROLE="$1" "MUXCODE_$(echo "$1" | tr a-z A-Z)_CLI=agy" "$MUX" hook guard) | jq -r '.decision'
}
check "H: agy — edit's git push denied" [ "$(agy_guard edit run_command '{"CommandLine":"git push origin main"}')" = deny ]
check "H: agy — edit's ls allowed" [ "$(agy_guard edit run_command '{"CommandLine":"ls -la"}')" = allow ]
check "H: gemini — edit's git push refused" [ "$(gem_guard edit run_shell_command '{"command":"git push origin main"}')" = 2 ]
check "H: gemini — edit's ls passed" [ "$(gem_guard edit run_shell_command '{"command":"ls -la"}')" = 0 ]

# muxcode:control I: review's refused write sits beside edit's allowed one
# ── I: file writes, both dialects ───────────────────────────────────
echo "-- I: file writes in each dialect"
W=$(jq -nc --arg p "$P/main.go" '{Path:$p,Content:"package main\n"}')
G=$(jq -nc --arg p "$P/main.go" '{file_path:$p,content:"package main\n"}')
check "I: agy — review's write_file denied" [ "$(agy_guard review write_file "$W")" = deny ]
check "I: agy — edit's write_file allowed" [ "$(agy_guard edit write_file "$W")" = allow ]
check "I: gemini — review's write_file refused" [ "$(gem_guard review write_file "$G")" = 2 ]
check "I: gemini — edit's write_file passed" [ "$(gem_guard edit write_file "$G")" = 0 ]

# ── G: two roles on gemini ──────────────────────────────────────────
echo "-- G: test and deploy on gemini"
type_in test "muxcode agent launch test --reason user"
type_in deploy "muxcode agent launch deploy --reason user"
wait_for 15 "G: test launched on the gemini stub" launched "gemini test"
wait_for 15 "G: deploy launched on the gemini stub" launched "gemini deploy"
for r in test deploy; do
  check "G: $r argv has --approval-mode yolo" [ "$(argv_after "gemini-$r" --approval-mode)" = yolo ]
done
check "G: test runs the default model" [ "$(argv_after gemini-test -m)" = gemini-2.5-flash ]
check "G: deploy runs its MUXCODE_DEPLOY_MODEL" [ "$(argv_after gemini-deploy -m)" = mux017-deploy-model ]
sysmd() { sed -n 's/^GEMINI_SYSTEM_MD=//p' "$STUB_DIR/gemini-$1.env" 2>/dev/null; }
check "G: each role gets its own absolute GEMINI_SYSTEM_MD" \
  bash -c '[[ "$1" == /*/.gemini/system-test.md && "$2" == /*/.gemini/system-deploy.md ]]' _ "$(sysmd test)" "$(sysmd deploy)"
check "G: test's system file holds test's body, not deploy's" \
  bash -c 'grep -q "You are a test runner." "$1" && ! grep -q "You are a deploy agent." "$1"' _ "$(sysmd test)"
check "G: deploy's system file holds deploy's body, not test's" \
  bash -c 'grep -q "You are a deploy agent." "$1" && ! grep -q "You are a test runner." "$1"' _ "$(sysmd deploy)"
check "G: no project-root GEMINI.md or AGENTS.md was created" bash -c '[ ! -e "$1/GEMINI.md" ] && [ ! -e "$1/AGENTS.md" ]' _ "$P"

# ── W: wake-up, busy panes and the gemini auth menu ─────────────────
echo "-- W: wake-up"
sleep 1
b0=$(typed_bytes agy-build)
send_edit build build "MUX017-wake-agy" --force
wait_for 8 "W: agy — the wake text reaches the idle build stub" typed_grew agy-build "$b0"
check "W: agy — the typed text is the wake sentence" grep -qF "You have new messages" "$STUB_DIR/agy-build.typed"
t0=$(typed_bytes gemini-test)
send_edit test test "MUX017-wake-gemini" --force
wait_for 8 "W: gemini — the wake text reaches the idle test stub" typed_grew gemini-test "$t0"

# frame ROLE FILE LINE... — replace the role's agent pane with a static frame
# that records typed bytes to FILE.
frame() {
  local role=$1 file=$2; shift 2
  printf '%s\n' "$@" >"$WORK/frame-$role.txt"
  tmux respawn-pane -k -t "$SESSION:$role.1" -c "$P" \
    "stty -echo -icanon; cat '$WORK/frame-$role.txt'; exec cat -u >> '$STUB_DIR/$file.typed'"
  sleep 0.4
}
# muxcode:control W: a busy pane of either provider is never typed into
frame review agy-review-busy ">" "⠋ Working on it…"
send_edit review review "MUX017-busy-agy" --force
sleep 2
check "W: agy — nothing typed into a busy pane (control)" [ "$(typed_bytes agy-review-busy)" = 0 ]
check "W: agy — the message stays in the inbox" in_inbox review MUX017-busy-agy
frame deploy gemini-deploy-busy ">" "⠋ Thinking…"
send_edit deploy deploy "MUX017-busy-gemini" --force
sleep 2
check "W: gemini — nothing typed into a busy pane (control)" [ "$(typed_bytes gemini-deploy-busy)" = 0 ]
check "W: gemini — the message stays in the inbox" in_inbox deploy MUX017-busy-gemini
# muxcode:control-end
frame deploy gemini-deploy-auth "How would you like to authenticate for this project?" \
  "● 1. Login with Google" "  2. Use Gemini API Key" "  3. Vertex AI"
"$MUX" deliver deploy --force >"$WORK/deliver-auth.out" 2>&1
sleep 1
check "W: gemini auth menu — nothing typed into it" [ "$(typed_bytes gemini-deploy-auth)" = 0 ]
check "W: gemini auth menu — reported to edit naming GEMINI_API_KEY" \
  bash -c 'AGENT_ROLE=edit BUS_ROLE=edit "$1" inbox --role edit --peek 2>/dev/null | grep -A3 agent-startup-blocked | grep -q GEMINI_API_KEY' _ "$MUX"

# ── R: reload keeps a pending message ───────────────────────────────
echo "-- R: reload on each provider"
for pair in agy:build gemini:test; do
  cli=${pair%%:*} role=${pair#*:}
  n=$(launch_count "$cli $role")
  send_edit "$role" "$role" "MUX017-reload-$cli" --no-notify --force
  check "R: $cli — the message is pending before the reload" in_inbox "$role" "MUX017-reload-$cli"
  "$MUX" reload "$role" >"$WORK/reload-$role.out" 2>&1; rc=$?
  check "R: $cli — reload $role succeeds" [ "$rc" = 0 ]
  check "R: $cli — $role relaunched on its stub" [ "$(launch_count "$cli $role")" -gt "$n" ]
  check "R: $cli — the pending message is still in $role's inbox" in_inbox "$role" "MUX017-reload-$cli"
done

# ── N: negative controls ────────────────────────────────────────────
echo "-- N: negative controls"
type_in watch "muxcode agent launch watch --reason user"
wait_for 15 "N: watch's launch row names claude, its default" has_row launch "role=watch cli=claude"
check "N: with no CLI configured, watch launched neither stub" bash -c '! grep -qE " watch$" "$1"' _ "$STUB_DIR/launches.log"
tmux new-window -t "$SESSION" -n sel -c "$P" \
  "env PATH=$WORK/bin:$WORK/stubs-nogem:$WORK/tools:/usr/bin:/bin AGENT_ROLE=edit BUS_ROLE=edit $MUX provider-select --role build; sleep 30"
sleep 2
sel=$(tmux capture-pane -t "$SESSION:sel" -p 2>/dev/null)
check "N: selector — Gemini CLI shown not installed with its stub off PATH" grep -E 'Gemini CLI.*not installed' <<<"$sel"
check "N: selector — Antigravity CLI shown installed (control)" bash -c 'grep "Antigravity CLI" <<<"$1" | grep -vq "not installed"' _ "$sel"

# ── E: the agy row as graph evidence ────────────────────────────────
echo "-- E: agy rows as observed evidence"
cat >"$WORK/build-node.json" <<'JSON'
{"name": "mux017-build-node", "description": "MUX-017: one build node", "start": "build",
 "nodes": [{"id": "build", "type": "send", "role": "build", "action": "build", "message": "Run ./build.sh and report"}],
 "edges": []}
JSON
# evidence_case CONV CORRUPT — on its own bus and daemon: dispatch the node,
# resolve one agy ./build.sh call (exit 0) at step 2, optionally rewrite the
# transcript's exit code to 1, then file a newer self-reported failure and
# answer without a sentinel. Prints the node's outcome; leaves EBUS set.
evidence_case() {
  local conv=$1 corrupt=$2 run rid="" node i
  EBUS="agygem-e$conv-$$"
  mkdir -p "$WORK/edir"
  BUS_SESSION="$EBUS" "$MUX" init >/dev/null 2>&1
  tmux new-session -d -s "$EBUS" -n edit -c "$WORK/edir"
  (cd "$WORK/edir" && BUS_SESSION="$EBUS" exec "$MUX" watch "$EBUS" --poll 1) >"$WORK/daemon-$conv.log" 2>&1 &
  echo "$!" >>"$WORK/daemon.pids"
  sleep 1
  run=$(cd "$WORK/edir" && BUS_SESSION="$EBUS" "$MUX" graph run --file "$WORK/build-node.json" mux017 2>&1 | grep -o 'Started run [^ ]*' | awk '{print $3}')
  node="$("$MUX" bus-dir "$EBUS")/graphs/$run/nodes/build.json"
  for i in $(seq 1 40); do
    rid=$(BUS_SESSION="$EBUS" AGENT_ROLE=build BUS_ROLE=build "$MUX" inbox --peek 2>/dev/null | grep -o -- '--reply-to [A-Za-z0-9-]*' | head -1 | awk '{print $2}')
    [ -n "$rid" ] && break
    sleep 0.5
  done
  BUS_SESSION="$EBUS" AGENT_ROLE=build BUS_ROLE=build "$MUX" inbox >/dev/null 2>&1
  t_planner "$conv" 1 ./build.sh
  BUS_SESSION="$EBUS" agy_post "$conv" 2 ./build.sh >/dev/null
  t_result "$conv" 2 0
  BUS_SESSION="$EBUS" agy_resolve PreInvocation "$conv" >/dev/null
  [ "$corrupt" = 1 ] && perl -pi -e 's/"exit_code":0/"exit_code":1/' "$BRAIN/$conv/transcript_full.jsonl"
  sleep 1
  BUS_SESSION="$EBUS" AGENT_ROLE=build BUS_ROLE=build "$MUX" log build "build result" --exit-code 1 --command ./build.sh >/dev/null 2>&1
  BUS_SESSION="$EBUS" AGENT_ROLE=build BUS_ROLE=build "$MUX" send edit response "build finished" --type response --reply-to "$rid" >/dev/null 2>&1
  for i in $(seq 1 40); do
    if [ -n "$(jq -r '.outcome // empty' "$node" 2>/dev/null)" ]; then jq -r '.outcome' "$node"; return; fi
    sleep 0.5
  done
  echo none
}
out=$(evidence_case conv-e1 0)
check "E: the witnessed agy success outranks a newer self-reported failure (got $out)" [ "$out" = success ]
# muxcode:control E: a row its transcript contradicts is no evidence
out=$(evidence_case conv-e2 1)
check "E: with the transcript's exit code changed the row is not evidence (control, got $out)" [ "$out" = failure ]
check "E: … and history-row-rejected names the disagreement" \
  bash -c 'grep -h "\"history-row-rejected\"" "$1"/agygem-econv-e2-*.log | grep -q "transcript says 1"' _ "$MUXCODE_LIFECYCLE_LOG_DIR"
# muxcode:control-end

# ── Checkout untouched ──────────────────────────────────────────────
REPO_AFTER=$(checkout_state)
if [ "$REPO_AFTER" = "$REPO_BEFORE" ]; then
  ok "the checkout is unchanged (tracked, untracked and ignored files, at every depth)"
else
  fail "the checkout changed: $(diff <(printf '%s\n' "$REPO_BEFORE") <(printf '%s\n' "$REPO_AFTER") | grep '^[<>]' | head -10 | tr '\n' ' ')"
fi
WRITTEN=$(written_since_start)
if [ -z "$WRITTEN" ]; then
  ok "no file in the checkout was written during the run, ignored files included"
else
  fail "files in the checkout written during the run: $(printf '%s\n' "$WRITTEN" | sed "s|^$REPO/||" | head -10 | tr '\n' ' ')"
fi

if [ "$FAIL" -ne 0 ]; then
  echo "--- lifecycle tail ---"
  cat "$MUXCODE_LIFECYCLE_LOG_DIR"/*.log 2>/dev/null | jq -r '"\(.event) \(.detail // "")"' 2>/dev/null | tail -30
  echo "--- stub launches ---"; cat "$STUB_DIR/launches.log" 2>/dev/null
  echo "--- reload output ---"; cat "$WORK"/reload-*.out 2>/dev/null
  echo "--- send errors ---"; cat "$WORK/send.err" 2>/dev/null
  echo "--- main session: build rows ---"
  jq -r '"\(.source) \(.event) \(.detail // "")"' "$LIFELOG" 2>/dev/null | grep -i build | tail -25
  echo "--- reload messages ---"
  grep -h MUX017-reload "$BUSDIR/log.jsonl" 2>/dev/null | jq -c '{id,from,to,type,action}' 2>/dev/null
  for id in $(grep -h MUX017-reload "$BUSDIR/log.jsonl" 2>/dev/null | jq -r .id 2>/dev/null); do
    echo "$id: $(cat "$BUSDIR/delivery/$id.status" 2>/dev/null)"
  done
fi

echo
echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS) ==="
[ "$FAIL" -eq 0 ] || exit 1
if [ "$PASS" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $PASS — a section was skipped or double-counted"
  exit 1
fi
echo "PASS"
