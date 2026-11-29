#!/usr/bin/env bash
# Integration test for MUX-238 — the socket guard fails the real ./test.sh when
# a test file binds a socket, and the summary names it.
#
# Hermetic: every run is on a scratch copy of the tree (all of it but .git and
# bin/, since some tests read agents/, config/ and docs/), so
# nothing is written into the checkout; test logs go to the work dir
# (MUXCODE_TEST_LOG_DIR). The injected bind is a call inside a function no test
# calls, so what fails the suite is the guard's static scan, never a socket
# actually opened — the same in a sandbox as out of one.
#
# Sections: (A) the copy as it stands — ./test.sh exits 0, both modules pass;
# (B) one httptest.NewServer call added to a bus test file — ./test.sh exits 1,
# the summary's detail lines name TestNoTestBindsASocket, and the module log
# names the file, line and newPipeServer; (C) the call removed — ./test.sh
# exits 0 again; (D) the same bind added to a harness test file instead — the
# harness module's guard fails it too. Four full suites, several minutes. A
# coverage floor keeps a skipped section from reading as green. Requires go.
set -uo pipefail

PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@"; then ok "$label"; else fail "$label"; fi; }
command -v go >/dev/null 2>&1 || { echo "SKIP: go is required"; exit 2; }

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/socket-guard-XXXXXX)
cleanup() { rm -rf "$WORK" 2>/dev/null; true; }
trap cleanup EXIT
TREE="$WORK/tree"
mkdir -p "$TREE"
# The whole tree, not tools/ alone: some tests read agents/, config/ and docs/,
# and fail on a copy that lacks them — a failure that is not the guard's.
(cd "$REPO" && tar --exclude=./.git --exclude=./bin -cf - .) | (cd "$TREE" && tar -xf -) \
  || { echo "SKIP: could not copy the tree"; exit 2; }
export MUXCODE_TEST_LOG_DIR="$WORK/logs"

BIND='package %s

import "net/http/httptest"

// zzNeverCalled is scripts/test-socket-guard.sh'"'"'s injected bind: a call the
// guard must report although nothing runs it.
func zzNeverCalled() { httptest.NewServer(nil).Close() }
'
suite() { # OUT — run the copy's ./test.sh, keep its output, print its exit code
  local rc=0
  (cd "$TREE" && bash ./test.sh) >"$1" 2>&1 || rc=$?
  echo "$rc"
}
summary() { sed -n '/=== Summary ===/,$p' "$1"; }

echo "=== MUX-238 socket guard ==="

# ── A: the copy as it stands ─────────────────────────────────────
echo "-- A: ./test.sh on an unchanged copy"
rc=$(suite "$WORK/a.out")
check "A: ./test.sh exits 0 with the guard in both modules (exit $rc)" [ "$rc" = 0 ]
check "A: both modules passed" eval 'summary "$WORK/a.out" | grep -q "passed=2 failed=0"'
check "A: both guards ran and passed" eval '[ "$(grep -c -- "--- PASS: TestNoTestBindsASocket" "$WORK/a.out")" = 2 ]'

# ── B: a bind added to a bus test file ───────────────────────────
echo "-- B: one httptest.NewServer call added to tools/muxcode/bus"
printf "$BIND" bus >"$TREE/tools/muxcode/bus/zz_socket_bind_test.go"
rc=$(suite "$WORK/b.out")
check "B: ./test.sh fails (exit $rc)" [ "$rc" = 1 ]
check "B: the summary marks muxcode failed in go test" eval 'summary "$WORK/b.out" | grep -q "^muxcode: failed (go test)"'
check "B: the summary's detail lines name the guard test" eval 'summary "$WORK/b.out" | grep -E "^  FAIL bus" | grep -q TestNoTestBindsASocket'
check "B: the failure names the file and line, and the helper to use" \
  eval 'grep -q "bus/zz_socket_bind_test.go:7: httptest.NewServer" "$WORK/b.out" && grep -q "newPipeServer" "$WORK/b.out"'

# ── C: the bind removed ──────────────────────────────────────────
echo "-- C: the call removed"
rm -f "$TREE/tools/muxcode/bus/zz_socket_bind_test.go"
rc=$(suite "$WORK/c.out")
check "C: ./test.sh passes again (exit $rc)" [ "$rc" = 0 ]
check "C: both modules passed" eval 'summary "$WORK/c.out" | grep -q "passed=2 failed=0"'

# ── D: the harness module's guard ────────────────────────────────
echo "-- D: the same bind added to tools/muxcode-llm-harness/harness"
printf "$BIND" harness >"$TREE/tools/muxcode-llm-harness/harness/zz_socket_bind_test.go"
rc=$(suite "$WORK/d.out")
check "D: ./test.sh fails (exit $rc)" [ "$rc" = 1 ]
check "D: the summary's detail lines name the harness guard" eval 'summary "$WORK/d.out" | grep -E "^  FAIL harness" | grep -q TestNoTestBindsASocket'
check "D: the failure names the harness file and line" grep -q "harness/zz_socket_bind_test.go:7: httptest.NewServer" "$WORK/d.out"

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 12 ] || { echo "FAIL: coverage floor not met ($PASS < 12)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
