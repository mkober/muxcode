#!/usr/bin/env bash
# Integration test for MUX-239 — graph validation rejects a graph whose review
# node has no failure route, on every road a graph enters by.
#
# Hermetic: muxcode built from the tree, scratch HOME, state, lifecycle log and
# bus, a scratch project directory; no daemon, no tmux. A review node is a send
# to the review role; a failure route is an edge from it with "outcome":
# "failure". Without one, a review returning findings fails its run "with no
# live edge".
#
# Sections: (A) a project template whose review node has no failure edge —
# `graph validate` exits non-zero naming the node and the missing outcome, and
# `graph run` creates no run; (B) the same shape through `graph run --file` and
# `graph create --json` — refused, nothing run or written; (C) negative
# controls — the same template with review → fix on failure validates and runs,
# and so does one routing failure to a wait_human gate; (D) every builtin
# `graph list` names validates clean. A coverage floor keeps a skipped section
# from reading as green. Requires go, jq.
set -uo pipefail

PASS=0
FAIL=0
ok()    { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail()  { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }
check() { local label=$1; shift; if "$@"; then ok "$label"; else fail "$label"; fi; }
for t in go jq; do command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }; done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/review-failure-route-XXXXXX)
cleanup() { rm -rf "$WORK" 2>/dev/null; true; }
trap cleanup EXIT
unset TMUX TMUX_PANE AGENT_ROLE BUS_ROLE MUXCODE_BUS_BASE MUXCODE_BUS_DIR MUXCODE_CONFIG
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export BUS_SESSION=rfr$$ BUS_MEMORY_DIR="$WORK/memory" BUS_GLOBAL_MEMORY_DIR="$WORK/gmem" TMUX_TMPDIR="$WORK/tmux"
mkdir -p "$HOME" "$XDG_STATE_HOME" "$TMUX_TMPDIR" "$WORK/proj/.muxcode/graphs"
MUX="$WORK/muxcode"

echo "=== MUX-239 review failure route ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$MUX" .) >"$WORK/build.log" 2>&1 \
  && ok "built muxcode from the tree" || { fail "build: $(tail -3 "$WORK/build.log")"; exit 1; }
"$MUX" init "$BUS_SESSION" --memory-dir "$WORK/memory" >/dev/null 2>&1

# graph JSON with a build → review pipeline and, optionally, one more node and edge
pipeline() { # NAME [EXTRA_NODE EXTRA_EDGE]
  local extra_node=${2:+,$2} extra_edge=${3:+,$3}
  printf '{"name": "%s", "description": "MUX-239 fixture", "start": "build",
 "nodes": [{"id": "build", "type": "send", "role": "build", "action": "build", "message": "build"},
           {"id": "review", "type": "send", "role": "review", "action": "review", "message": "review"}%s],
 "edges": [{"from": "build", "to": "review"}%s]}\n' "$1" "$extra_node" "$extra_edge"
}
# runs_of NAME — how many runs `graph status` lists for NAME, or ERR when the
# query itself fails: a failed observation must never read as zero runs, or
# the "creates no run" checks below would pass on a broken query.
runs_of() {
  local out n
  out=$(cd "$WORK/proj" && "$MUX" graph status 2>&1) || { echo ERR; return; }
  n=$(printf '%s\n' "$out" | grep -c -- "$1")
  echo "${n:-0}"
}
in_proj() { (cd "$WORK/proj" && "$@"); }

# ── A: a project template with no failure route ──────────────────
echo "-- A: a project template whose review node has no failure edge"
pipeline unrouted >"$WORK/proj/.muxcode/graphs/unrouted.json"
in_proj "$MUX" graph validate unrouted >"$WORK/validate-a.out" 2>&1; rc=$?
check "A: graph validate exits non-zero (exit $rc)" [ "$rc" -ne 0 ]
check "A: the error names the review node" grep -qF 'review node "review" has no failure route' "$WORK/validate-a.out"
check "A: the error says what is missing" grep -qF '"outcome": "failure"' "$WORK/validate-a.out"
in_proj "$MUX" graph run unrouted >"$WORK/run-a.out" 2>&1; rc=$?
check "A: graph run refuses it (exit $rc)" [ "$rc" -ne 0 ]
check "A: and creates no run" [ "$(runs_of unrouted)" = 0 ]
check "A: control — a failing status query reads as ERR, never as zero runs" eval '[ "$(MUX=false runs_of unrouted)" = ERR ]'

# ── B: the other roads ───────────────────────────────────────────
echo "-- B: the same shape by --file and by graph create"
pipeline unrouted-file >"$WORK/unrouted-file.json"
in_proj "$MUX" graph run --file "$WORK/unrouted-file.json" fixture >"$WORK/run-b.out" 2>&1; rc=$?
check "B: graph run --file refuses it (exit $rc), naming the node" eval '[ "$rc" -ne 0 ] && grep -qF "has no failure route" "$WORK/run-b.out"'
check "B: and creates no run" [ "$(runs_of unrouted-file)" = 0 ]
in_proj "$MUX" graph create --json "$(pipeline unrouted-created)" >"$WORK/create-b.out" 2>&1; rc=$?
check "B: graph create refuses it (exit $rc)" [ "$rc" -ne 0 ]
check "B: and writes no template" [ ! -e "$WORK/proj/.muxcode/graphs/unrouted-created.json" ]

# ── C: negative controls — a route, not a repair ─────────────────
echo "-- C: negative controls — any failure route passes"
pipeline routed-fix '{"id": "fix", "type": "spawn", "role": "edit", "message": "fix the findings"}' \
  '{"from": "review", "to": "fix", "outcome": "failure"}' >"$WORK/proj/.muxcode/graphs/routed-fix.json"
check "C: review → fix on failure validates" in_proj "$MUX" graph validate routed-fix
in_proj "$MUX" graph run routed-fix >"$WORK/run-c.out" 2>&1
check "C: and graph run creates a run" eval 'grep -q "^Started run" "$WORK/run-c.out" && [ "$(runs_of routed-fix)" -ge 1 ]'
pipeline routed-gate '{"id": "triage", "type": "wait_human", "message": "triage the findings"}' \
  '{"from": "review", "to": "triage", "outcome": "failure"}' >"$WORK/proj/.muxcode/graphs/routed-gate.json"
check "C: review → a wait_human gate on failure validates" in_proj "$MUX" graph validate routed-gate
check "C: a graph with no review node is untouched by the rule" eval \
  'printf "%s" "{\"name\": \"no-review\", \"description\": \"d\", \"start\": \"a\", \"nodes\": [{\"id\": \"a\", \"type\": \"send\", \"role\": \"build\", \"action\": \"build\", \"message\": \"go\"}], \"edges\": []}" >"$WORK/proj/.muxcode/graphs/no-review.json" && in_proj "$MUX" graph validate no-review'

# ── D: every builtin ─────────────────────────────────────────────
echo "-- D: every builtin validates clean"
builtins=$(in_proj "$MUX" graph list 2>/dev/null | awk '$2 == "builtin" { print $1 }')
n=$(printf '%s\n' "$builtins" | grep -c .)
check "D: graph list names the builtins ($n)" [ "$n" -ge 13 ]
for t in $builtins; do
  in_proj "$MUX" graph validate "$t" >"$WORK/validate-$t.out" 2>&1 \
    && ok "D: $t validates" || fail "D: $t fails validation: $(head -3 "$WORK/validate-$t.out" | tr '\n' ' ')"
done

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 29 ] || { echo "FAIL: coverage floor not met ($PASS < 29)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
