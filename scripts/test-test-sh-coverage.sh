#!/usr/bin/env bash
# Integration test for ./test.sh's module coverage and run summary (MUX-174).
#
# Runs the repo's real test.sh in place — its own module discovery against the
# real tools/ tree — with a stub `go` first on PATH, so nothing compiles and the
# suite stays the test node's job. The stub records each `<module> <step>` call
# and fails the steps named in GO_STUB_FAIL ("<module>:vet" / "<module>:test").
#
# The module list is pinned in EXPECTED_MODULES: a module added to or dropped
# from tools/ fails section 1 until the pin is updated, and every summary
# assertion checks the pinned list, so a module dropping out of the run is a
# failure rather than a shorter green report. Section 5 is the negative
# control: the summary assertion must reject a summary missing a module.
# Section 6 runs a tree with no module: exit 1, still ending with the summary.
# MUX-215: a failing module's summary names its log, which holds the full
# output, and the failure itself — "  FAIL <package>: <tests>" from the stub's
# go-test-shaped output, or "  vet <finding>" — inside the last 15 lines a
# history row keeps; a passing run's summary carries no detail lines.
# Section 7 feeds a failing run's real output, as the test agent's Claude
# PostToolUseFailure event, to `muxcode hook bash` built from the tree (or
# MUXCODE_TEST_SH_COVERAGE_BIN) and reads the test-history row it writes: the
# row is clipped, and still names the failing test and the log. The stub's long
# log lines make the clip cut, so a clip keeping the start of the tail fails it.
# Section 8 is its negative control: the same run with the summary's detail
# lines removed must not satisfy the check.
#
# Hermetic: no daemon, no tmux; `hook bash` runs on a scratch HOME, state dir,
# MUXCODE_BUS_BASE, memory dirs and BUS_SESSION; writes only to a temp dir.
# Coverage floor: the exact pass count, tied to the two pinned modules.
set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
EXPECTED_MODULES="muxcode muxcode-llm-harness"
EXPECTED_COUNT=2
EXPECTED_PASS=38

pass=0; fail=0
ok()  { echo "  PASS  $*"; pass=$((pass + 1)); }
bad() { echo "  FAIL  $*"; fail=$((fail + 1)); }
check() { if [ "$2" -eq 0 ]; then ok "$1"; else bad "$1"; fi; }

TMP_ROOT="${TMPDIR:-/tmp}"
WORK="$(mktemp -d "${TMP_ROOT%/}/test-test-sh-coverage.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/bin"
cat > "$WORK/bin/go" <<'EOF'
#!/usr/bin/env bash
mod=$(basename "$PWD")
modpath=$(awk '$1 == "module" { print $2; exit }' go.mod 2>/dev/null)
echo "$mod $1" >> "$GO_STUB_LOG"
case " ${GO_STUB_FAIL:-} " in
  *" $mod:$1 "*)
    if [ "$1" = test ]; then
      pad=$(printf '%0240d' 0)
      printf '=== RUN   TestStubForced\n'
      for i in 1 2 3 4 5 6; do printf '    stub_test.go:5: log %s %s\n' "$i" "$pad"; done
      printf -- '--- FAIL: TestStubForced (0.00s)\n    stub_test.go:9: forced failure\nFAIL\nFAIL\t%s/stubpkg\t0.01s\n' "$modpath"
    else
      echo "stubpkg/a.go:3:2: stub vet finding" >&2
    fi
    echo "go-stub: $mod go $1 forced failure" >&2
    exit 2 ;;
esac
echo "go-stub: $mod go $1 ok"
EOF
chmod +x "$WORK/bin/go"

# run_test_sh <test.sh> <fail-spec> sets OUT (combined output), RC and CALLS
# (the stub's `<module> <step>` lines, in call order).
run_test_sh() {
  : > "$WORK/go.log"
  OUT=$(GO_STUB_LOG="$WORK/go.log" GO_STUB_FAIL="$2" MUXCODE_TEST_LOG_DIR="$WORK/logs" PATH="$WORK/bin:$PATH" bash "$1" 2>&1)
  RC=$?
  CALLS=$(cat "$WORK/go.log")
}

# summary_lists_all <output> succeeds only when the last `=== Summary ===`
# section has exactly one status line for every pinned module and a totals
# line counting all of them.
summary_lists_all() {
  local section mod
  section=$(printf '%s\n' "$1" | awk '/^=== Summary ===$/ { buf = ""; s = 1; next } s { buf = buf $0 "\n" } END { printf "%s", buf }')
  for mod in $EXPECTED_MODULES; do
    [ "$(printf '%s\n' "$section" | grep -cE "^$mod: (passed|failed \(go vet\)|failed \(go test\)|never executed)$")" -eq 1 ] || return 1
  done
  printf '%s\n' "$section" | grep -qE "^modules=$EXPECTED_COUNT ran=[0-9]+ passed=[0-9]+ failed=[0-9]+ never-executed=[0-9]+$"
}

has_line() { printf '%s\n' "$OUT" | grep -qxF "$1"; }

# summary_section prints the last summary's lines (after the header).
summary_section() { printf '%s\n' "$OUT" | awk '/^=== Summary ===$/ { buf = ""; s = 1; next } s { buf = buf $0 "\n" } END { printf "%s", buf }'; }

# log_path prints the path on the summary's "  log: " line.
log_path() { summary_section | sed -n 's/^  log: //p' | head -1; }

echo "=== test.sh coverage integration test ==="

# --- 1. The pinned module list matches tools/ --------------------------------
discovered=$(for d in "$REPO"/tools/*/; do [ -f "$d/go.mod" ] && basename "$d"; done | LC_ALL=C sort | tr '\n' ' ')
pinned=$(printf '%s\n' $EXPECTED_MODULES | LC_ALL=C sort | tr '\n' ' ')
check "tools/ modules equal the pin (found: $discovered)" "$([ "$discovered" = "$pinned" ]; echo $?)"

# --- 2. Every module runs and appears in the summary -------------------------
run_test_sh "$REPO/test.sh" ""
check "all passing: exit 0 (got $RC)" "$([ "$RC" -eq 0 ]; echo $?)"
check "all passing: summary lists every pinned module" "$(summary_lists_all "$OUT"; echo $?)"
for mod in $EXPECTED_MODULES; do
  check "all passing: '$mod: passed'" "$(has_line "$mod: passed"; echo $?)"
done
totals="modules=$EXPECTED_COUNT ran=$EXPECTED_COUNT passed=$EXPECTED_COUNT failed=0 never-executed=0"
check "all passing: totals line" "$(has_line "$totals"; echo $?)"
check "all passing: totals line is the last line" "$([ "$(printf '%s\n' "$OUT" | tail -1)" = "$totals" ]; echo $?)"
check "all passing: the summary carries no detail lines (contract unchanged)" "$([ "$(summary_section | grep -c '^  ')" -eq 0 ]; echo $?)"
calls_ok=0
[ "$(printf '%s\n' "$CALLS" | grep -c .)" -eq $((EXPECTED_COUNT * 2)) ] || calls_ok=1
for mod in $EXPECTED_MODULES; do
  printf '%s\n' "$CALLS" | grep -qxF "$mod vet" || calls_ok=1
  printf '%s\n' "$CALLS" | grep -qxF "$mod test" || calls_ok=1
done
check "all passing: go vet and go test ran once in every module" "$calls_ok"

FIRST=$(printf '%s\n' "$CALLS" | awk 'NR == 1 { print $1 }')
OTHERS=$(for mod in $EXPECTED_MODULES; do [ "$mod" = "$FIRST" ] || echo "$mod"; done)
echo "  (test.sh visits '$FIRST' first)"

# --- 3. A vet failure in the first module reports the rest as never executed --
run_test_sh "$REPO/test.sh" "$FIRST:vet"
check "first fails vet: exit 1 (got $RC)" "$([ "$RC" -eq 1 ]; echo $?)"
check "first fails vet: '$FIRST: failed (go vet)'" "$(has_line "$FIRST: failed (go vet)"; echo $?)"
for mod in $OTHERS; do
  check "first fails vet: '$mod: never executed'" "$(has_line "$mod: never executed"; echo $?)"
  check "first fails vet: '$mod' not reported passed" "$(has_line "$mod: passed"; [ $? -ne 0 ]; echo $?)"
done
check "first fails vet: summary still lists every pinned module" "$(summary_lists_all "$OUT"; echo $?)"
check "first fails vet: totals line" "$(has_line "modules=$EXPECTED_COUNT ran=1 passed=0 failed=1 never-executed=$((EXPECTED_COUNT - 1))"; echo $?)"
check "first fails vet: only '$FIRST vet' invoked (got: $(echo $CALLS))" "$([ "$CALLS" = "$FIRST vet" ]; echo $?)"
check "first fails vet: the summary names the log, which holds the vet output ($(log_path))" "$([ -n "$(log_path)" ] && grep -q 'stub vet finding' "$(log_path)"; echo $?)"
check "first fails vet: the summary names the finding" "$(has_line "  vet stubpkg/a.go:3:2: stub vet finding"; echo $?)"

# --- 4. A test failure in the first module stops the run the same way --------
run_test_sh "$REPO/test.sh" "$FIRST:test"
check "first fails test: exit 1 (got $RC)" "$([ "$RC" -eq 1 ]; echo $?)"
check "first fails test: '$FIRST: failed (go test)'" "$(has_line "$FIRST: failed (go test)"; echo $?)"
for mod in $OTHERS; do
  check "first fails test: '$mod: never executed'" "$(has_line "$mod: never executed"; echo $?)"
done
check "first fails test: totals line" "$(has_line "modules=$EXPECTED_COUNT ran=1 passed=0 failed=1 never-executed=$((EXPECTED_COUNT - 1))"; echo $?)"
check "first fails test: only '$FIRST' invoked" "$([ "$CALLS" = "$(printf '%s vet\n%s test' "$FIRST" "$FIRST")" ]; echo $?)"
check "first fails test: the summary names the package and the test" "$(has_line "  FAIL stubpkg: TestStubForced"; echo $?)"
check "first fails test: the summary names the log, which holds the full output ($(log_path))" "$([ -n "$(log_path)" ] && grep -q -- '--- FAIL: TestStubForced' "$(log_path)"; echo $?)"
check "first fails test: the failing test is within the last 15 lines a history row keeps" "$(printf '%s\n' "$OUT" | tail -15 | grep -qxF "  FAIL stubpkg: TestStubForced"; echo $?)"

# --- 5. Negative control: a summary missing a module must be rejected --------
run_test_sh "$REPO/test.sh" ""
doctored=$(printf '%s\n' "$OUT" | grep -vxF "$FIRST: passed")
check "doctored summary without '$FIRST' is rejected" "$(summary_lists_all "$doctored"; [ $? -ne 0 ]; echo $?)"

drop="$WORK/dropout"
mkdir -p "$drop/tools"
cp "$REPO/test.sh" "$drop/test.sh"
for mod in $EXPECTED_MODULES; do mkdir -p "$drop/tools/$mod"; done
echo "module $FIRST" > "$drop/tools/$FIRST/go.mod"
run_test_sh "$drop/test.sh" ""
check "dropped-out module: test.sh alone still exits 0 (the shorter green report)" "$([ "$RC" -eq 0 ]; echo $?)"
check "dropped-out module: summary assertion rejects the run" "$(summary_lists_all "$OUT"; [ $? -ne 0 ]; echo $?)"

# --- 6. No module at all still ends with the summary and fails ---------------
empty="$WORK/empty"
mkdir -p "$empty/tools/not-a-module"
cp "$REPO/test.sh" "$empty/test.sh"
run_test_sh "$empty/test.sh" ""
check "no module: exit 1, never a green empty run (got $RC)" "$([ "$RC" -eq 1 ]; echo $?)"
zero_summary=$(printf '%s\n%s' "=== Summary ===" "modules=0 ran=0 passed=0 failed=0 never-executed=0")
check "no module: output ends with the summary header then the zero totals line" "$([ "$(printf '%s\n' "$OUT" | tail -2)" = "$zero_summary" ]; echo $?)"

# --- 7. The failure's name survives into the test agent's history row --------
MUX="${MUXCODE_TEST_SH_COVERAGE_BIN:-}"
if [ -z "$MUX" ]; then
  MUX="$WORK/muxcode"
  (cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
    || echo "  (go build of muxcode failed — see the checks below; $(tail -1 "$WORK/build.log"))"
fi

# hook_row <name> <output> <exit> feeds <output> to `hook bash` as the test
# agent's Claude PostToolUseFailure event for ./test.sh, on a scratch bus whose
# tmux socket directory holds no server, and prints the bus's test-history file.
# MUXCODE_BUS_BASE and both memory dirs are pinned, not just HOME: values
# inherited from an agent's pane outrank it, and would put the row on the live
# bus and let `init` create memory files in the checkout.
hook_row() {
  local session="test-sh-coverage-$1-$$" event
  event=$(jq -nc --arg e "Exit code $3"$'\n'"$2" '{hook_event_name:"PostToolUseFailure",tool_name:"Bash",
    tool_use_id:"toolu_mux215",tool_input:{command:"./test.sh"},error:$e,is_interrupt:false}')
  mkdir -p "$WORK/home" "$WORK/hookcfg" "$WORK/lifecycle" "$WORK/tmux"
  (
    cd "$WORK" || exit 1
    export HOME="$WORK/home" XDG_STATE_HOME="$WORK/home/.local/state" MUXCODE_BUS_BASE="$WORK/bus" \
      BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/global-memory" MUXCODE_CONFIG_DIR="$WORK/hookcfg" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle" TMUX_TMPDIR="$WORK/tmux" \
      BUS_SESSION="$session" AGENT_ROLE=test MUXCODE_TEST_CLI=claude
    unset MUXCODE_BUS_DIR MUXCODE_CONFIG MUXCODE_AGENT_CLI MUXCODE_TEST_PATTERNS MUXCODE_TEST_PRECHECK_PATTERNS \
      TMUX TMUX_PANE
    "$MUX" init >/dev/null 2>&1
    printf '%s' "$event" | "$MUX" hook bash >/dev/null 2>&1
    echo "$("$MUX" bus-dir "$session")/test-history.jsonl"
  )
}

last_output() { tail -1 "$1" 2>/dev/null | jq -r '.output // empty' 2>/dev/null; }
row_names_failure() { last_output "$1" | grep -qF "  FAIL stubpkg: TestStubForced"; }

run_test_sh "$REPO/test.sh" "$FIRST:test"
FAILING_OUT=$OUT
FAILING_RC=$RC
H=$(hook_row named "$FAILING_OUT" "$FAILING_RC")
check "history row: the bus is the scratch base under the work dir ($H)" "$([ "${H#"$WORK/bus/"}" != "$H" ] && [ -s "$H" ]; echo $?)"
check "history row: init made its memory files in the scratch dirs" "$([ -f "$WORK/memory/shared.md" ] && [ -d "$WORK/global-memory" ]; echo $?)"
check "history row: hook bash wrote a failing ./test.sh row" "$(tail -1 "$H" 2>/dev/null | jq -e 'select(.command == "./test.sh" and .outcome == "failure")' >/dev/null 2>&1; echo $?)"
check "history row: the output was clipped, so the clip's direction is under test" "$([ "$(last_output "$H" | head -c 3)" = "..." ]; echo $?)"
check "history row: names the failing package and test" "$(row_names_failure "$H"; echo $?)"
check "history row: names the module's log ($(log_path))" "$([ -n "$(log_path)" ] && last_output "$H" | grep -qF "  log: $(log_path)"; echo $?)"

# --- 8. Negative control: a nameless failure's row must fail the check -------
nameless=$(printf '%s\n' "$FAILING_OUT" | awk '/^=== Summary ===$/ { s = 1 } !(s && /^  /)')
H=$(hook_row nameless "$nameless" "$FAILING_RC")
check "nameless failure: a row is written, and the check finds no test name in it" "$([ -s "$H" ] && ! row_names_failure "$H"; echo $?)"

# --- Coverage floor --------------------------------------------------------
echo ""
echo "=== results: $pass passed, $fail failed (floor $EXPECTED_PASS) ==="
if [ "$pass" -ne "$EXPECTED_PASS" ]; then
  echo "  FAIL  coverage floor: expected exactly $EXPECTED_PASS passes, got $pass — a section was skipped or double-counted"
  exit 1
fi
[ "$fail" -eq 0 ]
