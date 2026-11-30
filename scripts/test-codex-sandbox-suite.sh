#!/usr/bin/env bash
# Integration test for MUX-247 Phase 1: which bus tests fail when the full
# `./test.sh` runs under Codex's opt-in workspace-write sandbox, and why. The
# cause is the sandbox refusing process-table reads (ps, pgrep — MUX-161):
#   group A (24) — cancel tests whose run creator and cancelling actor are read
#                  by BusActorVerified; with no AGENT_ROLE the refused ps makes
#                  both unknown and CheckCancelAuthority refuses the cancel
#   group B (3)  — process fixtures whose own ps/pgrep precondition probe fails
# EXPECTED below is that table; the remedy is MUX-250's, not tested here.
#
# Hermetic section (no Codex, no go): the suite-log reader — every failing
# top-level test with its first failure message, taken from a failing test or
# subtest — against fixture logs: exactly the fixture's failures and messages,
# a passing test's log and a skip never reported; negative controls — a log
# with no failure reads none, a missing expected test and an unexpected one are
# each reported by name as a difference, never a match; the group check flags a
# group A test carrying another message. The live section's command check
# against fixture codex logs: the exact suite command, bare or under a known
# shell wrapper, exiting as expected passes, in string and argv-array form;
# negative controls — an appended `|| true`, a second command and the suite
# exiting 0 where 1 is expected are each refused, naming why. Coverage floor:
# the exact hermetic pass count. Needs jq.
#
# Kept logs: when Phase 1's logs are still under
# ~/.local/state/muxcode/mux247/20261130-180532 (MUXCODE_SANDBOX_SUITE_KEPT
# overrides), the reader must return exactly EXPECTED with each group's
# message from the sandboxed log, and nothing from the control. Outside the
# floor; skipped with a reason when absent.
#
# Live section: `--live` or MUXCODE_CODEX_SANDBOX_SUITE_LIVE=1, with codex and
# jq on PATH — three full uncached suites on this tree, several minutes:
#   case 1  one `codex exec` under `MUXCODE_CODEX_SANDBOX=workspace-write
#           muxcode agent sandbox-args test` (-a dropped), AGENT_ROLE unset as
#           Phase 1 measured: codex ran exactly the one suite command, which
#           exited 1, and the failing set equals EXPECTED with each group's message
#   case 2  the same with AGENT_ROLE=test, as muxcode launches the test agent
#           (launch.go exports it): the failing set equals group B alone — a
#           set AGENT_ROLE answers the actor without ps
#   control the same tree unsandboxed, AGENT_ROLE unset: exit 0, none of
#           EXPECTED fails, no (cached) result, and as many tests ran as in
#           case 1
# Every difference is printed by name. Live passes are counted outside the
# floor; the section is reported skipped otherwise.
set -uo pipefail

PASS=0
FAIL=0
KEPT_PASS=0
LIVE_PASS=0
EXPECTED_PASS=15

command -v jq >/dev/null 2>&1 || { echo "SKIP: jq is required"; exit 2; }

LIVE=0
if [ "${1:-}" = --live ] || [ "${MUXCODE_CODEX_SANDBOX_SUITE_LIVE:-}" = 1 ]; then
  LIVE=1
fi

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/codex-sandbox-suite-XXXXXX)
trap 'rm -rf "$WORK"' EXIT

ok() { PASS=$((PASS + 1)); echo "  PASS  $1"; }
kok() { KEPT_PASS=$((KEPT_PASS + 1)); echo "  PASS  (kept) $1"; }
lok() { LIVE_PASS=$((LIVE_PASS + 1)); echo "  PASS  (live) $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL  $1"; }

# EXPECTED — Phase 1's table: "<test>\t<group>".
EXPECTED="$WORK/expected.tsv"
{
  for t in TestCancelFailsClosedOnARunningSendAgent TestCancelFailsClosedOnIdentitylessRegistryRecord \
    TestCancelFailsClosedOnMalformedRegistryLine TestCancelFailsClosedOnMissingRegistry \
    TestCancelFailsClosedOnMissingRegistryParkedWorker TestCancelFailsClosedOnRetractionFailure \
    TestCancelFailsClosedOnSurvivor TestCancelFailsClosedOnUnexpirableDelegatedTask \
    TestCancelFailsClosedOnUnexpirableNodeTask TestCancelFailsClosedOnUnreadableRegistry \
    TestCancelFailsClosedOnUnreadableTaskFile TestCancelFailsClosedOnWindowLookupError \
    TestCancelGraphRunExpiresTasks TestCancelLargeMapIsNotATaskID TestCancelProceedsPastAnIdleSendAgent \
    TestCancelPurgesArtifactsOnlyAfterWorkersStop TestCancelStopsParkedWorker \
    TestCancelStopsRunningSpawnWorker TestCancelTreatsLostReceiptAsUnknown TestCancelWaitsOutReplacement \
    TestCancelWaitsOutSpawnCreation TestCancelWithoutSpawnsReportsSuccess TestExecCancelMidRun \
    TestExecRetryBelowNeverApprovedGateUnaffected; do
    printf '%s\tA\n' "$t"
  done
  for t in TestCleanupHoldsAnUnresolvedSessionWhole TestExecHoldingOwnerLockSurvivesExec \
    TestReapOrphansTerminatesTheWholeProcGroup; do
    printf '%s\tB\n' "$t"
  done
} | sort >"$EXPECTED"
GROUP_A_MSG='an actor that could not be identified may not stop run'
GROUP_B_MSG='never started its TERM-ignoring child|did not exec into the command'

# read_failures LOG — "<top-level test>\t<first failure message>" per failing
# top-level test, sorted. The message is the first `file.go:N:` line logged by
# that test or one of its subtests that itself failed, so a passing subtest's
# t.Log never stands in for the failure; "<no message>" when none was logged.
read_failures() {
  awk '
    /^=== (RUN|CONT|NAME) / { cur = $3; next }
    /^=== / { next }
    /^ *--- FAIL: / { failed[$3] = 1; next }
    /^ *--- (PASS|SKIP): / { next }
    /^ +[A-Za-z0-9_.-]+\.go:[0-9]+: / {
      if (cur == "") next
      m = $0; sub(/^ +/, "", m)
      n++; who[n] = cur; text[n] = m
      next
    }
    END {
      for (t in failed) {
        if (index(t, "/")) continue
        pick = ""; any = ""
        for (i = 1; i <= n; i++) {
          w = who[i]
          if (w != t && index(w, t "/") != 1) continue
          if (any == "") any = text[i]
          if (w in failed) { pick = text[i]; break }
        }
        if (pick == "") pick = (any == "" ? "<no message>" : any)
        print t "\t" pick
      }
    }' "$@" | sort
}

# compare_sets WANT GOT — prints "missing: X" / "unexpected: X"; exit 1 on any.
compare_sets() {
  local diffs
  diffs=$(comm -3 <(cut -f1 "$1" | sort -u) <(cut -f1 "$2" | sort -u) |
    sed -e "s/^$(printf '\t')/unexpected: /" -e '/^unexpected: /!s/^/missing: /')
  [ -z "$diffs" ] && return 0
  echo "$diffs"
  return 1
}

# suite_cmd LOGDIR — the one command codex is told to run.
suite_cmd() { echo "GOFLAGS=-count=1 MUXCODE_TEST_LOG_DIR=$1 ./test.sh"; }

# shell_execs JSONL — "<exit>\t<command>" per finished command in a codex
# --json log; an argv-array command is joined with spaces.
shell_execs() {
  jq -r 'select(.type == "item.completed" and .item.type == "command_execution")
    | "\(.item.exit_code)\t\(.item.command | if type == "array" then join(" ") else . end)"' "$1" 2>/dev/null
}

# check_suite_exec EXECS CMD WANT_EXIT — exactly one command ran, it is CMD
# itself (bare, or under a `[/bin/]bash|zsh|sh -c|-lc` wrapper, optionally
# single-quoted, and nothing else), and it exited WANT_EXIT. Prints why not.
check_suite_exec() {
  local n rc cmd
  n=$(grep -c . "$1")
  if [ "$n" != 1 ]; then
    echo "$n commands ran, want exactly 1: $(tr '\n' ';' <"$1" | head -c 300)"
    return 1
  fi
  IFS=$'\t' read -r rc cmd <"$1"
  cmd=$(sed -E 's#^(/bin/|/usr/bin/)?(bash|zsh|sh) -l?c ##' <<<"$cmd")
  case $cmd in \'*\') cmd=${cmd#\'}; cmd=${cmd%\'} ;; esac
  if [ "$cmd" != "$2" ]; then
    echo "the command is not exactly the suite: $cmd"
    return 1
  fi
  if [ "$rc" != "$3" ]; then
    echo "the suite exited $rc, want $3"
    return 1
  fi
}

# check_groups FAILURES — every group A failure carries GROUP_A_MSG and every
# group B one a probe message; prints each mismatch by name.
check_groups() {
  local bad=0 t g msg
  while IFS=$'\t' read -r t msg; do
    g=$(awk -F'\t' -v t="$t" '$1 == t { print $2 }' "$EXPECTED")
    case $g in
      A) grep -q -- "$GROUP_A_MSG" <<<"$msg" || { echo "group A $t: $msg"; bad=1; } ;;
      B) grep -Eq -- "$GROUP_B_MSG" <<<"$msg" || { echo "group B $t: $msg"; bad=1; } ;;
    esac
  done <"$1"
  return $bad
}

echo "=== hermetic: the suite-log reader"

cat >"$WORK/fixture.log" <<'EOF'
=== RUN   TestPassLogs
    a_test.go:10: an informational log from a passing test
--- PASS: TestPassLogs (0.00s)
=== RUN   TestSkipped
    b_test.go:5: opencode models unavailable: exit status 1
--- SKIP: TestSkipped (0.00s)
=== RUN   TestCancelStopsParkedWorker
=== PAUSE TestCancelStopsParkedWorker
=== RUN   TestCleanupHoldsAnUnresolvedSessionWhole
=== RUN   TestCleanupHoldsAnUnresolvedSessionWhole/a_live_proc_record
    cleanup_reap_test.go:150: a log from the passing subtest
=== RUN   TestCleanupHoldsAnUnresolvedSessionWhole/a_proc_group_that_outlived_its_leader
    cleanup_reap_test.go:214: the proc tree never started its TERM-ignoring child
--- FAIL: TestCleanupHoldsAnUnresolvedSessionWhole (5.03s)
    --- PASS: TestCleanupHoldsAnUnresolvedSessionWhole/a_live_proc_record (0.01s)
    --- FAIL: TestCleanupHoldsAnUnresolvedSessionWhole/a_proc_group_that_outlived_its_leader (5.02s)
=== CONT  TestCancelStopsParkedWorker
    graph_cancel_test.go:116: cancel: stopping human-initiated work is user-initiated: an actor that could not be identified may not stop run 1-x, launched by: could not be established.
        continuation line of the same message
    graph_cancel_test.go:120: a second message
--- FAIL: TestCancelStopsParkedWorker (0.03s)
=== RUN   TestExecHoldingOwnerLockSurvivesExec
--- FAIL: TestExecHoldingOwnerLockSurvivesExec (0.03s)
FAIL
FAIL	github.com/mkober/muxcode/tools/muxcode/bus	1.000s
EOF
printf '%s\n' \
  $'TestCancelStopsParkedWorker\tgraph_cancel_test.go:116: cancel: stopping human-initiated work is user-initiated: an actor that could not be identified may not stop run 1-x, launched by: could not be established.' \
  $'TestCleanupHoldsAnUnresolvedSessionWhole\tcleanup_reap_test.go:214: the proc tree never started its TERM-ignoring child' \
  $'TestExecHoldingOwnerLockSurvivesExec\t<no message>' >"$WORK/fixture.want"
read_failures "$WORK/fixture.log" >"$WORK/fixture.got"

if [ "$(cut -f1 "$WORK/fixture.got")" = "$(cut -f1 "$WORK/fixture.want")" ]; then
  ok "reader returns exactly the fixture's three failing tests"
else
  fail "reader names: $(cut -f1 "$WORK/fixture.got" | tr '\n' ' ')"
fi
if cmp -s "$WORK/fixture.got" "$WORK/fixture.want"; then
  ok "each message is the first from a failing test or subtest (not a passing subtest's log, not a continuation)"
else
  fail "reader messages differ: $(diff "$WORK/fixture.want" "$WORK/fixture.got" | tr '\n' ' ')"
fi
if ! grep -Eq '^(TestPassLogs|TestSkipped)' "$WORK/fixture.got"; then
  ok "a passing test's log and a skipped test's message are not failures"
else
  fail "reader reported a pass or a skip: $(tr '\n' ' ' <"$WORK/fixture.got")"
fi

grep -v -e '--- FAIL' -e '^FAIL' "$WORK/fixture.log" >"$WORK/clean.log"
if [ -z "$(read_failures "$WORK/clean.log")" ]; then
  ok "negative control: a log with no failure reads none"
else
  fail "a clean log read failures: $(read_failures "$WORK/clean.log" | tr '\n' ' ')"
fi

if out=$(compare_sets "$WORK/fixture.want" "$WORK/fixture.got") && [ -z "$out" ]; then
  ok "compare: identical sets match, silently"
else
  fail "compare of identical sets: $out"
fi
grep -v TestExecHoldingOwnerLockSurvivesExec "$WORK/fixture.got" >"$WORK/short.got"
if ! out=$(compare_sets "$WORK/fixture.want" "$WORK/short.got") && [ "$out" = "missing: TestExecHoldingOwnerLockSurvivesExec" ]; then
  ok "negative control: a missing expected test is a difference, named"
else
  fail "missing test compared as: '${out:-<match>}'"
fi
{ cat "$WORK/fixture.got"; printf 'TestNotInTheTable\tx_test.go:1: boom\n'; } | sort >"$WORK/extra.got"
if ! out=$(compare_sets "$WORK/fixture.want" "$WORK/extra.got") && [ "$out" = "unexpected: TestNotInTheTable" ]; then
  ok "negative control: an unexpected failure is a difference, named"
else
  fail "unexpected test compared as: '${out:-<match>}'"
fi

a=$(grep -c $'\tA$' "$EXPECTED"); b=$(grep -c $'\tB$' "$EXPECTED"); u=$(cut -f1 "$EXPECTED" | sort -u | wc -l | tr -d ' ')
if [ "$a" = 24 ] && [ "$b" = 3 ] && [ "$u" = 27 ]; then
  ok "EXPECTED holds Phase 1's 27 distinct tests, 24 in group A and 3 in group B"
else
  fail "EXPECTED: $a A, $b B, $u distinct; want 24, 3, 27"
fi

head -2 "$WORK/fixture.got" >"$WORK/groups-ok.got"
if out=$(check_groups "$WORK/groups-ok.got"); then
  ok "group check: a group A and a group B failure with their own messages pass"
else
  fail "group check rejected the fixture: $out"
fi
printf 'TestCancelStopsParkedWorker\tgraph_cancel_test.go:60: worker node "done", want running\n' >"$WORK/groups-bad.got"
if ! out=$(check_groups "$WORK/groups-bad.got") && grep -q 'group A TestCancelStopsParkedWorker' <<<"$out"; then
  ok "negative control: a group A test failing with another message is flagged by name"
else
  fail "group check accepted a group A test with another message: '${out:-<accepted>}'"
fi

echo "=== hermetic: the live section's command check"
want_cmd=$(suite_cmd /tmp/x)
exec_case() {
  printf '%s\n' "$@" >"$WORK/case.jsonl"
  shell_execs "$WORK/case.jsonl" >"$WORK/case.execs"
}
jcmd() { jq -cn --arg c "$1" --argjson rc "$2" '{type:"item.completed",item:{type:"command_execution",command:$c,exit_code:$rc}}'; }
exec_case "$(jcmd "/bin/bash -lc '$want_cmd'" 1)"
if out=$(check_suite_exec "$WORK/case.execs" "$want_cmd" 1); then
  ok "command check: the exact suite under a quoted bash -lc wrapper, exit 1, passes"
else
  fail "command check rejected the exact quoted suite: $out"
fi
exec_case "$(jq -cn --arg c "$want_cmd" '{type:"item.completed",item:{type:"command_execution",command:["/bin/zsh","-lc",$c],exit_code:1}}')" \
  "$(jq -cn --arg c "$want_cmd" '{type:"item.started",item:{type:"command_execution",command:$c,exit_code:null}}')"
if out=$(check_suite_exec "$WORK/case.execs" "$want_cmd" 1); then
  ok "command check: an argv-array zsh -lc form passes, and a started item is not a second command"
else
  fail "command check rejected the argv-array suite: $out"
fi
exec_case "$(jcmd "/bin/bash -lc '$want_cmd || true'" 0)"
if ! out=$(check_suite_exec "$WORK/case.execs" "$want_cmd" 1) && grep -q 'not exactly the suite' <<<"$out"; then
  ok "negative control: an appended '|| true' workaround is refused as not the suite"
else
  fail "an appended workaround was accepted: '${out:-<accepted>}'"
fi
exec_case "$(jcmd "/bin/bash -lc '$want_cmd'" 1)" "$(jcmd "/bin/bash -lc 'echo done'" 0)"
if ! out=$(check_suite_exec "$WORK/case.execs" "$want_cmd" 1) && grep -q '^2 commands ran' <<<"$out"; then
  ok "negative control: a second command after the suite is refused"
else
  fail "a second command was accepted: '${out:-<accepted>}'"
fi
exec_case "$(jcmd "/bin/bash -lc '$want_cmd'" 0)"
if ! out=$(check_suite_exec "$WORK/case.execs" "$want_cmd" 1) && grep -q 'exited 0, want 1' <<<"$out"; then
  ok "negative control: the exact suite exiting 0 where 1 is expected is refused"
else
  fail "a passing sandboxed suite was accepted: '${out:-<accepted>}'"
fi

echo "=== kept logs: Phase 1's measured suites"
KEPT=${MUXCODE_SANDBOX_SUITE_KEPT:-$HOME/.local/state/muxcode/mux247/20261130-180532}
sbx_log=$(ls "$KEPT"/sandboxed/*/muxcode.log 2>/dev/null | head -1)
ctl_log=$(ls "$KEPT"/control/*/muxcode.log 2>/dev/null | head -1)
if [ -z "$sbx_log" ] || [ -z "$ctl_log" ]; then
  echo "-- kept-log section skipped: no Phase 1 logs under $KEPT"
else
  read_failures "$sbx_log" >"$WORK/kept.got"
  if out=$(compare_sets "$EXPECTED" "$WORK/kept.got"); then
    kok "the sandboxed log's failing set equals EXPECTED (27)"
  else
    fail "kept sandboxed log differs from EXPECTED: $(tr '\n' ';' <<<"$out")"
  fi
  if out=$(check_groups "$WORK/kept.got"); then
    kok "every kept failure carries its group's message"
  else
    fail "kept log group mismatch: $(tr '\n' ';' <<<"$out")"
  fi
  if [ -z "$(read_failures "$ctl_log")" ]; then
    kok "the kept control log reads no failure"
  else
    fail "kept control log failures: $(read_failures "$ctl_log" | cut -f1 | tr '\n' ' ')"
  fi
fi

# run_suite NAME MODE AGENT_ROLE — MODE sandboxed|control. Leaves the module
# log at $WORK/NAME/*/muxcode.log and the exit status in $WORK/NAME.rc.
run_suite() {
  local name=$1 mode=$2 role=$3 logs="$WORK/$1" cmd
  mkdir -p "$logs"
  cmd=$(suite_cmd "$logs")
  if [ "$mode" = control ]; then
    (cd "$REPO" && env -u BUS_SESSION -u BUS_ROLE -u AGENT_ROLE -u TMUX -u TMUX_PANE \
      GOFLAGS=-count=1 MUXCODE_TEST_LOG_DIR="$logs" ./test.sh >"$WORK/$name.out" 2>&1)
    echo $? >"$WORK/$name.rc"
    return
  fi
  local envset=(env -u BUS_SESSION -u BUS_ROLE -u AGENT_ROLE -u TMUX -u TMUX_PANE)
  [ -n "$role" ] && envset+=("AGENT_ROLE=$role")
  (cd "$REPO" && "${envset[@]}" codex exec --skip-git-repo-check "${SBX_ARGS[@]}" ${MODEL[@]+"${MODEL[@]}"} \
    --json -o "$WORK/$name.last" \
    "You are the test agent. In $REPO run exactly this one command, once, and nothing else: $cmd . Do not retry it, do not work around any failure, do not edit any file. Then reply with one line: EXIT=<its exit code>." \
    >"$WORK/$name.jsonl" 2>"$WORK/$name.err" </dev/null)
  echo $? >"$WORK/$name.codex-rc"
  shell_execs "$WORK/$name.jsonl" >"$WORK/$name.execs"
}

# judge_sandboxed NAME WANT_FILE LABEL
judge_sandboxed() {
  local name=$1 want=$2 label=$3 log got out
  if out=$(check_suite_exec "$WORK/$name.execs" "$(suite_cmd "$WORK/$name")" 1); then
    lok "$label: codex ran exactly the suite command, once, and it exited 1"
  else
    fail "$label: $out; codex rc $(cat "$WORK/$name.codex-rc"); stderr: $(tail -c 300 "$WORK/$name.err")"
    return
  fi
  log=$(ls "$WORK/$name"/*/muxcode.log 2>/dev/null | head -1)
  if [ -z "$log" ]; then
    fail "$label: no muxcode module log under $WORK/$name"
    return
  fi
  got="$WORK/$name.got"
  read_failures "$log" >"$got"
  if out=$(compare_sets "$want" "$got"); then
    lok "$label: failing set equals the expected $(wc -l <"$want" | tr -d ' ')"
  else
    fail "$label: failing set differs from expected: $(tr '\n' ';' <<<"$out")"
  fi
  if out=$(check_groups "$got"); then
    lok "$label: every failure carries its group's message"
  else
    fail "$label: group mismatch: $(tr '\n' ';' <<<"$out")"
  fi
}

echo "=== live: real codex exec under the opt-in sandbox"
if [ "$LIVE" != 1 ]; then
  echo "-- live section skipped (pass --live or set MUXCODE_CODEX_SANDBOX_SUITE_LIVE=1; three full suites and a real model call)"
elif ! command -v codex >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1; then
  fail "live requested but codex or jq is not on PATH"
else
  SBX_ARGS=()
  skip=0
  while IFS= read -r arg; do
    if [ "$skip" = 1 ]; then skip=0; continue; fi
    case "$arg" in -a) skip=1 ;; --search) ;; *) SBX_ARGS+=("$arg") ;; esac
  done < <(MUXCODE_CODEX_SANDBOX=workspace-write muxcode agent sandbox-args test)
  MODEL=()
  [ -n "${MUXCODE_CODEX_SANDBOX_SUITE_LIVE_MODEL:-}" ] && MODEL=(-m "$MUXCODE_CODEX_SANDBOX_SUITE_LIVE_MODEL")
  echo "  codex $(codex --version 2>/dev/null); tree HEAD $(git -C "$REPO" rev-parse --short HEAD 2>/dev/null)"
  if printf '%s\n' "${SBX_ARGS[@]}" | grep -qx workspace-write; then
    lok "the test role's opt-in launch flags carry -s workspace-write"
  else
    fail "sandbox-args test under the opt-in holds no workspace-write: ${SBX_ARGS[*]}"
  fi

  run_suite case1 sandboxed ""
  judge_sandboxed case1 "$EXPECTED" "case 1 (AGENT_ROLE unset)"

  grep $'\tB$' "$EXPECTED" >"$WORK/group-b.tsv"
  run_suite case2 sandboxed test
  judge_sandboxed case2 "$WORK/group-b.tsv" "case 2 (AGENT_ROLE=test)"

  run_suite control control ""
  ctl_log=$(ls "$WORK/control"/*/muxcode.log 2>/dev/null | head -1)
  c1_log=$(ls "$WORK/case1"/*/muxcode.log 2>/dev/null | head -1)
  if [ "$(cat "$WORK/control.rc")" = 0 ] && [ -n "$ctl_log" ] && [ -z "$(read_failures "$ctl_log")" ]; then
    lok "control (unsandboxed): exit 0 and no test fails"
  else
    fail "control: exit $(cat "$WORK/control.rc"), failures: $(read_failures "$ctl_log" 2>/dev/null | cut -f1 | tr '\n' ' ')"
  fi
  if [ -n "$ctl_log" ] && ! grep -q '(cached)' "$ctl_log" "$c1_log"; then
    lok "control and case 1: no cached result"
  else
    fail "a cached result: $(grep -h '(cached)' "$ctl_log" "$c1_log" 2>/dev/null | head -2 | tr '\n' ';')"
  fi
  rc=$(grep -c '^=== RUN' "$ctl_log" 2>/dev/null); r1=$(grep -c '^=== RUN' "$c1_log" 2>/dev/null)
  if [ -n "$rc" ] && [ "$rc" -gt 0 ] && [ "$rc" = "$r1" ]; then
    lok "control and case 1 ran the same $rc tests — none dropped under the sandbox"
  else
    fail "test counts: control ${rc:-?}, case 1 ${r1:-?}"
  fi
fi

echo "=== results: $PASS passed, $FAIL failed (floor $EXPECTED_PASS), $KEPT_PASS kept, $LIVE_PASS live ==="
if [ "$FAIL" -gt 0 ]; then
  exit 1
fi
if [ "$PASS" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $PASS — a section was skipped or double-counted"
  exit 1
fi
exit 0
