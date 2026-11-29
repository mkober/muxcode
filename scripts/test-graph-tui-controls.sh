#!/usr/bin/env bash
# Negative controls for scripts/test-graph-tui.sh's section 4 (MUX-210 Phase 3):
# the assertions there can fail on the dimension each claims to measure.
#
# Hermetic like the script it drives: each case runs the real
# test-graph-tui.sh, which builds its own scratch session and bus.
#   (1) positive: against this tree's build the script passes, exit 0;
#   (2) with MUXCODE_GRAPH_TUI_WIDE_FIXTURE set to a one-node graph that fits a
#       60-cell, 11-line pane, both overflow preconditions FAIL and the script
#       exits 1 — the preconditions measure the fixture, not a regex;
#   (3) against a binary built from a copy of the tree whose run line is
#       written unclamped (clampRunLine bypassed, its fitWidth removed), the
#       run-header width check FAILs and the script exits 1, while both
#       preconditions still pass.
# A coverage floor keeps a skipped case from reporting green. Requires go, perl.
set -euo pipefail

PASS=0
FAIL=0
for t in go perl; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done
REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/graph-tui-controls-XXXXXX)
cleanup() { rm -rf "$WORK" 2>/dev/null; true; }
trap cleanup EXIT

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

# run_script OUT [ENV=VALUE...] — the real script's stdout+stderr into OUT; prints its exit code
run_script() {
  local out=$1 rc=0
  shift
  env "$@" bash "$REPO/scripts/test-graph-tui.sh" >"$out" 2>&1 || rc=$?
  echo "$rc"
}
has() { grep -qF -- "$2" "$1"; }

echo "=== MUX-210 test-graph-tui negative controls ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/mux" .) || { echo "SKIP: go build failed"; exit 2; }

echo "-- (1) positive: this tree passes"
rc=$(run_script "$WORK/tree.out" MUXCODE_GRAPH_TUI_BIN="$WORK/mux")
[ "$rc" = 0 ] && has "$WORK/tree.out" "0 failed" && ok "the script passes against this tree ($(grep -E '^=== [0-9]+ passed' "$WORK/tree.out"))" \
  || fail "the script failed against this tree (exit $rc): $(grep 'FAIL' "$WORK/tree.out" | head -3 | tr '\n' '|')"

echo "-- (2) a fixture that fits the pane fails both overflow preconditions"
cat >"$WORK/fits.json" <<'JSON'
{"name": "fits-fixture", "start": "stage-alpha-preflight",
 "nodes": [{"id": "stage-alpha-preflight", "type": "send", "role": "build", "action": "build", "message": "m"}],
 "edges": []}
JSON
rc=$(run_script "$WORK/fits.out" MUXCODE_GRAPH_TUI_BIN="$WORK/mux" MUXCODE_GRAPH_TUI_WIDE_FIXTURE="$WORK/fits.json")
[ "$rc" = 1 ] && ok "the script exits 1 with the fitting fixture" || fail "the script exited $rc with the fitting fixture"
has "$WORK/fits.out" "FAIL: precondition: the grid's node row is" \
  && ok "the width precondition fails: $(grep -F "precondition: the grid's" "$WORK/fits.out" | head -1 | sed 's/^ *//')" \
  || fail "the width precondition did not fail: $(grep -F 'precondition' "$WORK/fits.out" | head -2 | tr '\n' '|')"
has "$WORK/fits.out" "FAIL: precondition: the wrapped frame is" \
  && ok "the height precondition fails: $(grep -F 'precondition: the wrapped' "$WORK/fits.out" | head -1 | sed 's/^ *//')" \
  || fail "the height precondition did not fail: $(grep -F 'precondition' "$WORK/fits.out" | head -2 | tr '\n' '|')"

echo "-- (3) a build without the header clamp fails the run-line width check"
cp -R "$REPO/tools/muxcode" "$WORK/noclamp"
G="$WORK/noclamp/tui/graph.go"
perl -0pi -e 's/id, template := clampRunLine\(run\.ID, run\.Template, "\["\+run\.State\+"\]", progress, width\)/id, template := run.ID, run.Template/' "$G"
perl -0pi -e 's/b\.WriteString\(fitWidth\(fmt\.Sprintf\("  %s%s%s%s  %s\[%s\]%s  %s%s  %s%s",\n(.*?)\), width\) \+ "\\n"\)/b.WriteString(fmt.Sprintf("  %s%s%s%s  %s[%s]%s  %s%s  %s%s",\n$1) + "\\n")/s' "$G"
if grep -q 'clampRunLine(run.ID' "$G" || grep -q 'WriteString(fitWidth(fmt.Sprintf("  %s%s%s%s  %s\[' "$G" \
  || ! (cd "$WORK/noclamp" && go build -buildvcs=false -o "$WORK/mux-noclamp" .); then
  fail "the no-clamp copy did not patch or build"
else
  rc=$(run_script "$WORK/noclamp.out" MUXCODE_GRAPH_TUI_BIN="$WORK/mux-noclamp")
  [ "$rc" = 1 ] && ok "the script exits 1 against the no-clamp build" || fail "the script exited $rc against the no-clamp build"
  has "$WORK/noclamp.out" "FAIL: the run header line is" \
    && ok "the run-header width check fails: $(grep -F 'FAIL: the run header line' "$WORK/noclamp.out" | sed 's/^ *//')" \
    || fail "the run-header width check did not fail: $(grep -F 'run header' "$WORK/noclamp.out" | tr '\n' '|')"
  ! has "$WORK/noclamp.out" "FAIL: precondition" \
    && ok "both preconditions still pass — the failure is the clamp, not the fixture" \
    || fail "a precondition failed against the no-clamp build: $(grep -F 'FAIL: precondition' "$WORK/noclamp.out" | tr '\n' '|')"
fi

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 7 ] || { echo "FAIL: coverage floor not met ($PASS < 7)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
