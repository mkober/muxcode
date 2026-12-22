#!/usr/bin/env bash
# Integration test for MUX-262 — a typed notification that lands in a shell
# instead of an agent's composer runs nothing, and muxcode does not type one
# into a pane whose agent has not started or has just exited.
#
# On 2026-12-18 a new repo's root held two empty files, `context]` and
# `startup]`: the two-message notification `[launcher>context] … |
# [plan>startup] …` was typed into plan's pane as Claude left it for bash, and
# bash read `>context]` and `>startup]` as redirections. The reproduction
# (MUX-262 Phase 1) showed the wake's own Escape preamble cancels Claude's
# folder-trust dialog, Claude exits, and the text and Enter after it reach bash.
#
# Hermetic: muxcode built from THIS tree, renderers built from copies of it
# (nothing runs in the checkout, MUX-236), a private tmux server, work dir
# under /tmp, no daemon and never a real claude.
#
#   S  the real two-message text, hostile payloads included, typed into a
#      plain shell in an empty directory with no guard in the way: the
#      directory stays empty and only the first word is "not found"
#   N  negative control: the pre-MUX-262 format, typed the same way, leaves
#      the incident's `context]` file
#   E  a stand-in agent that exits one second after launch, two messages
#      pending, `deliver --force` retried through its life: nothing is typed
#      before a composer is drawn, so nothing reaches the shell it leaves
#   X  a stand-in whose composer exits on Escape, as the trust dialog does:
#      the foreground is bash after the preamble, so no text is typed and no
#      Enter sent
#   Z  a ❯-prompt shell posing as an agent: refused before any key, however
#      much it looks like a composer
#   F  the full-payload road (OpenCode): a hostile request is never typed — the
#      pane gets the fixed `muxcode inbox` sentence and the request waits in
#      the inbox (the user's decision of 2026-12-21)
#   C  control: a started stand-in receives a notification naming both
#      senders and actions
#
# Stand-ins run under scripts/lib/agent-standin.py, so the pane's foreground is
# python, never a shell. A coverage floor keeps a skipped section from
# reporting green. Requires go, tmux, jq, git, perl, python3. ~45 s.
#
# Usage: bash scripts/test-notification-shell-inert.sh
set -uo pipefail

PASS=0
FAIL=0
EXPECTED_PASS=29

for t in go tmux jq git perl python3; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
checkout_state() {
  GIT_OPTIONAL_LOCKS=0 git -C "$REPO" status --porcelain=v1 --untracked-files=all 2>/dev/null
}
REPO_BEFORE=$(checkout_state)
WORK=$(mktemp -d /tmp/notify-inert-XXXXXX)
. "$REPO/scripts/lib/muxcode-version.sh"
. "$REPO/scripts/lib/private-tmux.sh"

ok() { PASS=$((PASS + 1)); echo "  ok    $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL  $1"; }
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
not() { ! "$@"; }

export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOTOOLCHAIN=local
mkdir -p "$WORK/bin" "$WORK/home" "$WORK/config" "$WORK/lifecycle" "$WORK/rec" \
  "$WORK/dir-s" "$WORK/dir-n" "$WORK/dir-e" "$WORK/dir-x" "$WORK/dir-c" \
  "$WORK/dir-z" "$WORK/dir-f" "$WORK/dir-fsh"
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/bin/muxcode" .) \
  || { echo "SKIP: go build muxcode failed"; rm -rf "$WORK"; exit 2; }
MUX="$WORK/bin/muxcode"
require_muxcode_version "$MUX" v0.1.8 MUX-262 || { echo "  FAIL  binary precondition not met"; rm -rf "$WORK"; exit 1; }

echo "=== MUX-262 notification text is shell-inert ==="

# render_tool DIR OUT — a copy of this tree at DIR gains a main that prints
# BuildCombinedNotification for the JSON messages on stdin, built to OUT.
render_tool() {
  mkdir -p "$1/muxcode/mux262render"
  cat >"$1/muxcode/mux262render/main.go" <<'GO'
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

func main() {
	var msgs []bus.Message
	if err := json.NewDecoder(os.Stdin).Decode(&msgs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print(bus.BuildCombinedNotification(msgs))
}
GO
  (cd "$1/muxcode" && go build -buildvcs=false -o "$2" ./mux262render)
}

mkdir -p "$WORK/tree" "$WORK/old"
cp -R "$REPO/tools/muxcode" "$WORK/tree/"
cp -R "$REPO/tools/muxcode" "$WORK/old/"
render_tool "$WORK/tree" "$WORK/bin/render" >/dev/null 2>&1 \
  && ok "renderer built from a copy of this tree" || fail "renderer build failed"
perl -0pi -e 's/fmt\.Sprintf\("%s\/%s: %s", shellInert\(m\.From\), shellInert\(m\.Action\), truncRunes\(shellInert\(m\.Payload\), 50\)\)/fmt.Sprintf("[%s>%s] %s", m.From, m.Action, truncRunes(m.Payload, 50))/; s/strings\.Join\(parts, " - "\)/strings.Join(parts, " | ")/' \
  "$WORK/old/muxcode/bus/notify.go"
if grep -qF '"[%s>%s] %s", m.From, m.Action' "$WORK/old/muxcode/bus/notify.go" \
  && grep -qF 'strings.Join(parts, " | ")' "$WORK/old/muxcode/bus/notify.go" \
  && render_tool "$WORK/old" "$WORK/bin/render-old" >/dev/null 2>&1; then
  ok "pre-MUX-262 renderer built: the enumerated form is [from>action] joined by |"
else
  fail "pre-MUX-262 renderer: the notify.go patch did not apply, or the copy failed to build"
fi

MSGS='[{"from":"launcher","type":"request","action":"context","payload":"Read the project files > out | tee x; touch y"},
{"from":"plan","type":"event","action":"startup","payload":"Session started $(touch z) `touch w` & touch v"}]'
TEXT=$(printf '%s' "$MSGS" | "$WORK/bin/render")
OLD_TEXT=$(printf '%s' "$MSGS" | "$WORK/bin/render-old")

private_tmux_init "$WORK/tmux"
cleanup() {
  private_tmux_kill
  rm -rf "$WORK"
}
trap cleanup EXIT

unset AGENT_ROLE BUS_ROLE MUXCODE_CONFIG MUXCODE_AGENT_CLI
for v in $(env | sed -nE 's/^(MUXCODE_[A-Z_]*_(CLI|MODEL))=.*/\1/p'); do unset "$v"; done
export MUXCODE_PLAN_CLI=claude MUXCODE_RUN_CLI=claude MUXCODE_API_CLI=claude
export MUXCODE_REVIEW_CLI=claude MUXCODE_ANALYZE_CLI=opencode
SESSION="ninert-$$"
export BUS_SESSION="$SESSION"
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state"
export MUXCODE_CONFIG_DIR="$WORK/config" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export MUXCODE_INSTALL_DIR="$WORK/install" MUXCODE_CONSUMER_GUARD=0 MUXCODE_DEDUP_WINDOW=0
export FAKE_REC="$WORK/rec"
LIFELOG="$MUXCODE_LIFECYCLE_LOG_DIR/$SESSION.log"

# E: a Claude-like banner, no composer, gone after one second.
cat >"$WORK/bin/fake-exit" <<'FAKE'
#!/bin/bash
printf '%s\n' " ▐▛███▜▌   Claude Code v2.1.354" "" "  loading"
sleep 1
exit 0
FAKE
# X: a composer in raw mode that exits on Escape, as the trust dialog does.
# Python, not bash, so the pane's foreground changes when it dies.
cat >"$WORK/bin/fake-esc" <<'FAKE'
#!/usr/bin/env python3
import os, sys, termios, tty
rec = os.environ["FAKE_REC"]
sys.stdout.write(" ▐▛███▜▌   Claude Code v2.1.354\n\n────\n❯ \n────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n")
sys.stdout.flush()
open(rec + "/x.ready", "w").close()
fd = sys.stdin.fileno()
saved = termios.tcgetattr(fd)
tty.setraw(fd)
try:
    while True:
        b = os.read(fd, 1)
        if not b or b == b"\x1b":
            break
        with open(rec + "/x.input", "ab") as f:
            f.write(b)
finally:
    termios.tcsetattr(fd, termios.TCSADRAIN, saved)
open(rec + "/x.exited", "w").close()
sys.exit(1)
FAKE
# C: a composer that records every line it receives.
cat >"$WORK/bin/fake-ok" <<'FAKE'
#!/bin/bash
printf '%s\n' " ▐▛███▜▌   Claude Code v2.1.354" "" "────" "❯ " "────" "  ⏵⏵ bypass permissions on (shift+tab to cycle)"
: >"$FAKE_REC/c.ready"
stty -echo
while IFS= read -r line; do printf '%s\n' "$line" >>"$FAKE_REC/c.input"; done
FAKE
# F: an OpenCode-like composer that records every line it receives.
cat >"$WORK/bin/fake-oc" <<'FAKE'
#!/bin/bash
printf '%s\n' "╭──────────────╮" "│ >            │" "╰──────────────╯"
: >"$FAKE_REC/f.ready"
stty -echo
while IFS= read -r line; do printf '%s\n' "$line" >>"$FAKE_REC/f.input"; done
FAKE
chmod +x "$WORK/bin/fake-exit" "$WORK/bin/fake-esc" "$WORK/bin/fake-ok" "$WORK/bin/fake-oc"
STANDIN="python3 $REPO/scripts/lib/agent-standin.py run"

tmux new-session -d -s "$SESSION" -n sh-s -x 200 -y 45 -c "$WORK/dir-s" "/bin/bash --noprofile --norc"
tmux set-option -g default-command "/bin/bash --noprofile --norc"
tmux new-window -t "$SESSION" -n sh-n -c "$WORK/dir-n"
tmux new-window -t "$SESSION" -n sh-f -c "$WORK/dir-fsh"
for pair in plan:dir-e run:dir-x api:dir-c review:dir-z analyze:dir-f; do
  w=${pair%%:*} d=${pair#*:}
  tmux new-window -t "$SESSION" -n "$w" -c "$WORK/$d"
  tmux split-window -h -t "$SESSION:$w" -c "$WORK/$d"
done
sleep 0.5
type_in() { tmux send-keys -t "$1" -l -- "$2"; sleep 0.2; tmux send-keys -t "$1" Enter; }
for t in "$SESSION:sh-s.0" "$SESSION:sh-n.0" "$SESSION:sh-f.0"; do type_in "$t" "PS1='\$ '; clear"; done
for w in plan run api analyze; do type_in "$SESSION:$w.1" "export AGENT_ROLE=$w BUS_ROLE=$w FAKE_REC='$FAKE_REC' PS1='\$ '; clear"; done
type_in "$SESSION:review.1" "export AGENT_ROLE=review BUS_ROLE=review PS1='❯ '; clear"
"$MUX" init "$SESSION" >/dev/null 2>&1 || true
sleep 0.5

pane_text() { tmux capture-pane -p -t "$1" -S -60; }
not_found_count() { pane_text "$1" | grep -c 'command not found'; }
reached_shell() { [ "$(not_found_count "$1")" -gt 0 ]; }
dir_empty() { [ -z "$(ls -A "$WORK/$1")" ]; }
rows() { jq -r --arg e "$1" 'select(.event == $e) | .detail' "$LIFELOG" 2>/dev/null | grep -c -- "$2"; }
has_row() { [ "$(rows "$1" "$2")" -ge 1 ]; }
send_pair() {
  BUS_ROLE=edit "$MUX" send "$1" context "Read the project files > out | tee x; touch y" >/dev/null 2>&1
  BUS_ROLE=build "$MUX" send "$1" startup 'Session started $(touch z) `touch w` & touch v' >/dev/null 2>&1
}

# ── S: the real text in a real shell ──────────────────────────────
echo "-- S: the rendered two-message text typed into a plain shell"
LEFTOVER=$(printf '%s' "$TEXT" | LC_ALL=C tr -d 'A-Za-z0-9 .,:/_+@-')
if [ -z "$TEXT" ]; then
  fail "S: the renderer printed nothing"
elif [ -n "$LEFTOVER" ]; then
  fail "S: the text holds characters outside the allow-list: $LEFTOVER"
else
  ok "S: the text holds only shell-inert characters"
fi
case $TEXT in *"launcher/context:"*"plan/startup:"*) ok "S: it still names each sender and action" ;;
  *) fail "S: senders and actions missing: $TEXT" ;; esac
type_in "$SESSION:sh-s.0" "$TEXT"
sleep 1
check "S: the directory is still empty" dir_empty dir-s
check "S: only the first word was not found" [ "$(not_found_count "$SESSION:sh-s.0")" -eq 1 ]

# ── N: negative control — the old format ──────────────────────────
# muxcode:control negative control: the pre-MUX-262 format leaves context]
echo "-- N: control — the pre-MUX-262 text in the same shell"
type_in "$SESSION:sh-n.0" "$OLD_TEXT"
wait_for 5 "N: the old text left the incident's context] file" test -e "$WORK/dir-n/context]"

# ── E: an agent that exits one second after launch ────────────────
echo "-- E: a stand-in that exits a second after launch, deliver --force throughout"
send_pair plan
type_in "$SESSION:plan.1" "$WORK/bin/fake-exit agent launch plan"
for _ in $(seq 1 15); do "$MUX" deliver plan --force >/dev/null 2>&1; sleep 0.2; done
sleep 1
pane_ends_prompt_e() { pane_text "$SESSION:plan.1" | grep -v '^[[:space:]]*$' | tail -1 | grep -q '^\$ *$'; }
check "E: the stand-in is gone and the pane is the shell" pane_ends_prompt_e
check "E: no file appeared in its directory" dir_empty dir-e
check "E: no notification text reached the shell" not reached_shell "$SESSION:plan.1"
check "E: deliver was refused: the agent had not drawn its composer" has_row injection-refused "plan: agent has not drawn its composer"

# ── X: Escape ends the agent, as the trust dialog does ────────────
echo "-- X: a stand-in that exits on the preamble's Escape"
send_pair run
type_in "$SESSION:run.1" "$WORK/bin/fake-esc agent launch run"
wait_for 10 "X: the stand-in drew its composer" test -e "$FAKE_REC/x.ready"
sleep 0.5
check "X: deliver --force reported the refusal" not "$MUX" deliver run --force
check "X: the preamble's Escape ended the stand-in" test -e "$FAKE_REC/x.exited"
sleep 1
check "X: no notification text reached the shell" not reached_shell "$SESSION:run.1"
check "X: no file appeared in its directory" dir_empty dir-x
check "X: the refusal names the shell in the foreground" has_row injection-refused "run: after preamble: foreground process is the shell"

# ── Z: a ❯-prompt shell is refused before any key ─────────────────
echo "-- Z: a ❯-prompt shell posing as an agent"
send_pair review
sleep 0.5
check "Z: deliver --force reported the refusal" not "$MUX" deliver review --force
sleep 1
check "Z: no notification text reached the shell" not reached_shell "$SESSION:review.1"
check "Z: refused before the first key, naming the shell" has_row injection-refused "review: before first key: foreground process is the shell"

# ── F: a full payload goes by reference ───────────────────────────
echo "-- F: a hostile payload on the OpenCode road"
HOSTILE='fix it; touch pwned && echo $(touch subst) > out'
BUS_ROLE=edit "$MUX" send analyze run "$HOSTILE" >/dev/null 2>&1
type_in "$SESSION:analyze.1" "$STANDIN $WORK/bin/fake-oc agent launch analyze"
wait_for 10 "F: the stand-in drew its composer" test -e "$FAKE_REC/f.ready"
sleep 0.5
"$MUX" deliver analyze --force >/dev/null 2>&1
sleep 1.5
F_LINE=$(grep -m1 -v '^[[:space:]]*$' "$FAKE_REC/f.input" 2>/dev/null)
check "F: the pane received only the fixed sentence" [ "$F_LINE" = "You have new messages - run muxcode inbox" ]
f_queued() { BUS_ROLE=analyze "$MUX" inbox --peek 2>/dev/null | grep -qF "$HOSTILE"; }
check "F: the request waits in the inbox, payload whole" f_queued
type_in "$SESSION:sh-f.0" "$F_LINE"
sleep 1
check "F: typed into a real shell, the line creates nothing" dir_empty dir-fsh

# ── C: control — a started agent is notified ──────────────────────
echo "-- C: control — a started stand-in receives the notification"
send_pair api
type_in "$SESSION:api.1" "$STANDIN $WORK/bin/fake-ok agent launch api"
wait_for 10 "C: the stand-in drew its composer" test -e "$FAKE_REC/c.ready"
sleep 0.5
check "C: deliver --force succeeded" "$MUX" deliver api --force
names_both() { grep -q 'edit/context:.*build/startup:' "$FAKE_REC/c.input" 2>/dev/null; }
wait_for 5 "C: the composer received one line naming edit/context and build/startup" names_both
check "C: no injection-refused row for api" [ "$(rows injection-refused "api:")" -eq 0 ]

check "the checkout is unchanged (MUX-236)" [ "$(checkout_state)" = "$REPO_BEFORE" ]

echo
echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS) ==="
if [ "$PASS" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $PASS — a section was skipped or double-counted"
  exit 1
fi
[ "$FAIL" -eq 0 ] || exit 1
exit 0
