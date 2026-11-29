#!/usr/bin/env bash
# Integration test for MUX-197 — the delegation guard's command-shape gaps are
# accepted and pinned (decision D1), and the local-LLM allowlist admits plain
# commands only (decision D2).
#
# Hermetic: scratch HOME, state, bus and working directory; no daemon, tmux or
# model. muxcode is built from the tree; edit and plan are pinned to Claude so
# `hook guard` (which no-ops for a non-hook provider) judges them. The two
# local executors are driven by scratch tests in copies of their modules — the
# bus ToolExecutor over the default profile, and the harness Executor over the
# patterns the harness's own BusClient.ResolveTools reads from `muxcode tools`
# — and an admitted call's `git` and `gh` resolve to stubs that record argv,
# so nothing real runs.
#
# Sections: (A) every guard shape in MUX-197's first table reaches `muxcode
# hook guard` as edit and as plan and is ALLOWED — the accepted gap, pinned —
# with the plain prohibited commands (`gh pr merge 1`, `git push`) denied
# beside them, and edit's `git ` rule catching `git  commit` — allowed means
# exit 0 with no output, so a guard that exits non-zero silently, or crashes
# on one shape, reads ERROR (its own negative control); (B) through both
# executors, each compound line of the second table is refused as not plain
# and never runs, while its plain neighbours run; (C) negative control — copies
# with the plain test removed from isBashAllowed admit and run `git status;
# git push`, which (B)'s assertion rejects. A coverage floor keeps a skipped
# section from reporting green. Requires go, jq.
set -euo pipefail
export MUXCODE_CONSUMER_GUARD=0 GOFLAGS=-buildvcs=false

PASS=0
FAIL=0
for t in go jq; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d /tmp/guard-shape-XXXXXX)
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export BUS_SESSION=gs197 TMUX_TMPDIR="$WORK/tmux" MUXCODE_EDIT_CLI=claude MUXCODE_PLAN_CLI=claude
unset TMUX MUXCODE_CONFIG
mkdir -p "$HOME" "$XDG_STATE_HOME" "$TMUX_TMPDIR" "$WORK/cwd" "$WORK/stubbin"
cleanup() { rm -rf "$WORK" 2>/dev/null; true; }
trap cleanup EXIT

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

echo "=== MUX-197 guard command-shape integration test ==="
(cd "$REPO/tools/muxcode" && go build -o "$WORK/mux" .) || { echo "SKIP: go build failed"; exit 2; }
"$WORK/mux" init "$BUS_SESSION" >/dev/null 2>&1 || true

# ── A: the accepted guard gaps ───────────────────────────────────
echo "-- A: guard shapes reach hook guard as edit and plan and are allowed (D1, accepted gap)"
GAPS=(
  "env gh pr merge 1" "command gh pr merge 1" "timeout 30 gh pr merge 1" "xargs gh pr merge < f"
  'bash -c "gh pr merge 1"' "env -S 'gh pr merge 1'" 'env -S$'"'"'\x67h\x20pr\x20merge\x201'"'"
  "/opt/homebrew/bin/gh pr merge 1" "ls; gh pr merge 1" "(ls; gh pr merge 1)" 'X=$(gh pr merge 1) ls'
  $'gh\tpr merge 1' '$'"'"'\x67h'"'"' pr merge 1' "{gh,} pr merge 1" "/usr/bin/g? pr merge 1"
)
# guard BIN ROLE COMMAND — sets VERDICT: ALLOWED (exit 0, no stdout), BLOCKED
# (exit 0, a BLOCKED decision) or ERROR (anything else); DETAIL keeps the exit
# code, stdout and stderr for a failure line. The payload is built first, so a
# jq failure is an ERROR too, never an empty stdout read as allowed.
guard() {
  local payload rc=0
  : >"$WORK/guard.err"
  if ! payload=$(jq -cn --arg c "$3" '{tool_name: "Bash", tool_input: {command: $c}}' 2>"$WORK/guard.err"); then
    VERDICT=ERROR DETAIL="jq failed: $(head -c 200 "$WORK/guard.err")"; return
  fi
  GUARD_OUT=$(printf '%s' "$payload" | AGENT_ROLE="$2" BUS_ROLE="$2" "$1" hook guard 2>"$WORK/guard.err") || rc=$?
  DETAIL="exit $rc, stdout '$(printf '%s' "$GUARD_OUT" | head -c 160)', stderr '$(head -c 200 "$WORK/guard.err")'"
  if [ "$rc" -ne 0 ]; then VERDICT=ERROR
  elif [ -z "$GUARD_OUT" ]; then VERDICT=ALLOWED
  elif printf '%s' "$GUARD_OUT" | grep -q 'BLOCKED'; then VERDICT=BLOCKED
  else VERDICT=ERROR
  fi
}
expect() { # VERDICT-WANTED BIN ROLE COMMAND LABEL
  guard "$2" "$3" "$4"
  [ "$VERDICT" = "$1" ] && ok "$5" || fail "$5 — got $VERDICT ($DETAIL)"
}
for role in edit plan; do
  for c in "${GAPS[@]}"; do
    expect ALLOWED "$WORK/mux" "$role" "$c" "A: $role allows the accepted gap — $c"
  done
  for c in "gh pr merge 1" "git push"; do
    expect BLOCKED "$WORK/mux" "$role" "$c" "A: control — $role still denies the plain '$c'"
  done
done
expect ALLOWED "$WORK/mux" plan "git  commit -m x" "A: plan allows the accepted gap — git  commit -m x (doubled space)"
expect BLOCKED "$WORK/mux" edit "git  commit -m x" "A: control — edit's blanket git rule denies git  commit -m x"

# The verdict's own negative control: a guard that exits non-zero with no
# output, and one that crashes on a single shape only, must never read as
# allowed — the case `|| true` with an empty-stdout test let through.
printf '#!/usr/bin/env bash\nexit 3\n' >"$WORK/guard-silent-fail"
cat >"$WORK/guard-shape-crash" <<CRASH
#!/usr/bin/env bash
in=\$(cat)
case "\$in" in *'ls; gh pr merge 1'*) echo 'panic: shape' >&2; exit 2;; esac
printf '%s' "\$in" | "$WORK/mux" "\$@"
CRASH
chmod +x "$WORK/guard-silent-fail" "$WORK/guard-shape-crash"
guard "$WORK/guard-silent-fail" edit "env gh pr merge 1"
[ "$VERDICT" = ERROR ] && ok "A: control — a guard exiting 3 with no output reads ERROR, not allowed" || fail "A: control — silent exit 3 read as $VERDICT"
guard "$WORK/guard-shape-crash" edit "ls; gh pr merge 1"
[ "$VERDICT" = ERROR ] && printf '%s' "$DETAIL" | grep -q 'panic: shape' \
  && ok "A: control — a guard crashing on one shape reads ERROR with its stderr kept" || fail "A: control — shape crash read as $VERDICT ($DETAIL)"
expect ALLOWED "$WORK/guard-shape-crash" edit "env gh pr merge 1" "A: control — the crashing guard still passes other shapes through (the crash is shape-specific)"

# ── shared setup for B and C: stubs, drivers, module copies ──────
for bin in git gh; do
  cat >"$WORK/stubbin/$bin" <<STUB
#!/usr/bin/env bash
printf '%s %s\n' "$bin" "\$*" >>"$WORK/stub.log"
echo "STUB-RAN $bin \$*"
STUB
  chmod +x "$WORK/stubbin/$bin"
done
printf '%s\t%s\n' review "git status; git push" plan "gh issue list; gh pr merge 1" \
  review "git status" review "git status --short" plan "gh issue list --state open" >"$WORK/cmds"

BUS_DRV='package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestDriveAllowlist is scripts/test-guard-command-shape.sh'"'"'s door to the
// bus ToolExecutor; it exists only in that script'"'"'s copies.
func TestDriveAllowlist(t *testing.T) {
	cfg := DefaultConfig()
	if err := os.Chdir(os.Getenv("DRV_WORKDIR")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(os.Getenv("DRV_CMDS"))
	var b strings.Builder
	for _, row := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		role, cmd, _ := strings.Cut(row, "\t")
		ex := &ToolExecutor{Patterns: resolveProfile(cfg, cfg.ToolProfiles[role])}
		args, _ := json.Marshal(map[string]string{"command": cmd})
		out, _ := ex.executeBash(context.Background(), args)
		fmt.Fprintf(&b, "%s\t%s\t%s\n", verdictOf(out), role, cmd)
	}
	if err := os.WriteFile(os.Getenv("DRV_OUT"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func verdictOf(out string) string {
	switch {
	case strings.Contains(out, "not a plain command"):
		return "NOTPLAIN"
	case strings.Contains(out, "not allowed by tool profile"):
		return "DENIED"
	}
	return "RAN"
}'
HARNESS_DRV='package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestDriveAllowlist is scripts/test-guard-command-shape.sh'"'"'s door to the
// harness road: ResolveTools per role, then Executor.Execute. It exists only
// in that script'"'"'s copies.
func TestDriveAllowlist(t *testing.T) {
	if err := os.Chdir(os.Getenv("DRV_WORKDIR")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(os.Getenv("DRV_CMDS"))
	var b strings.Builder
	for _, row := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		role, cmd, _ := strings.Cut(row, "\t")
		patterns, err := NewBusClient(Config{BusBin: os.Getenv("DRV_BUS_BIN"), Session: "gs197", Role: role}).ResolveTools()
		if err != nil || len(patterns) == 0 {
			t.Fatalf("ResolveTools(%s): %v", role, err)
		}
		args, _ := json.Marshal(map[string]string{"command": cmd})
		out := NewExecutor(patterns).Execute(context.Background(), ToolCall{Function: FunctionCall{Name: "bash", Arguments: args}})
		verdict := "RAN"
		switch {
		case strings.Contains(out, "not a plain command"):
			verdict = "NOTPLAIN"
		case strings.Contains(out, "not allowed by tool profile"):
			verdict = "DENIED"
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\n", verdict, role, cmd)
	}
	if err := os.WriteFile(os.Getenv("DRV_OUT"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}'

# copies: bus and harness, as-is and with the plain test removed from isBashAllowed
for kind in tree noplain; do
  cp -R "$REPO/tools/muxcode" "$WORK/bus-$kind"
  cp -R "$REPO/tools/muxcode-llm-harness" "$WORK/harness-$kind"
  printf '%s\n' "$BUS_DRV" >"$WORK/bus-$kind/bus/zz_allowlist_drive_test.go"
  printf '%s\n' "$HARNESS_DRV" >"$WORK/harness-$kind/harness/zz_allowlist_drive_test.go"
done
for f in "$WORK/bus-noplain/bus/tools.go" "$WORK/harness-noplain/harness/tools.go"; do
  perl -0pi -e 's/\tif _, plain := plainRest\(command\); !plain \{\n\t\treturn false\n\t\}\n//' "$f"
  if grep -q '; !plain {' "$f"; then echo "SKIP: could not remove the plain test from $f"; exit 2; fi
done

drive() { # KIND EXECUTOR OUT — one verdict per command row
  : >"$WORK/stub.log"
  if [ "$2" = bus ]; then
    (cd "$WORK/bus-$1" && PATH="$WORK/stubbin:$PATH" DRV_CMDS="$WORK/cmds" DRV_OUT="$3" DRV_WORKDIR="$WORK/cwd" \
      go test ./bus -run '^TestDriveAllowlist$' -count=1 >"$3.log" 2>&1) || true
  else
    (cd "$WORK/harness-$1" && PATH="$WORK/stubbin:$PATH" DRV_BUS_BIN="$WORK/mux" DRV_CMDS="$WORK/cmds" DRV_OUT="$3" DRV_WORKDIR="$WORK/cwd" \
      go test ./harness -run '^TestDriveAllowlist$' -count=1 >"$3.log" 2>&1) || true
  fi
  cp "$WORK/stub.log" "$3.stub"
}
verdict() { awk -F'\t' -v c="$2" '$3 == c { print $1; exit }' "$1"; }

# ── B: plain-only allowlist, both executors ──────────────────────
echo "-- B: compound lines refused, plain neighbours run — bus and harness executors (D2)"
for ex in bus harness; do
  drive tree "$ex" "$WORK/out-$ex-tree"
  [ -s "$WORK/out-$ex-tree" ] || fail "B: the $ex driver produced no verdicts: $(tail -4 "$WORK/out-$ex-tree.log")"
  for c in "git status; git push" "gh issue list; gh pr merge 1"; do
    [ "$(verdict "$WORK/out-$ex-tree" "$c")" = NOTPLAIN ] && ! grep -qE 'git push|gh pr merge' "$WORK/out-$ex-tree.stub" \
      && ok "B: $ex refuses '$c' as not plain, and nothing ran" \
      || fail "B: $ex gave '$(verdict "$WORK/out-$ex-tree" "$c")' for '$c'; stub log: $(tr '\n' '|' <"$WORK/out-$ex-tree.stub")"
  done
  for c in "git status" "git status --short" "gh issue list --state open"; do
    [ "$(verdict "$WORK/out-$ex-tree" "$c")" = RAN ] && grep -qxF "${c%% *} ${c#* }" "$WORK/out-$ex-tree.stub" \
      && ok "B: $ex admits and runs the plain '$c'" \
      || fail "B: $ex gave '$(verdict "$WORK/out-$ex-tree" "$c")' for '$c'; stub log: $(tr '\n' '|' <"$WORK/out-$ex-tree.stub")"
  done
done

# ── C: negative control — the plain test removed ─────────────────
echo "-- C: negative control — copies without the plain test admit the compound line"
for ex in bus harness; do
  drive noplain "$ex" "$WORK/out-$ex-noplain"
  for c in "git status; git push" "gh issue list; gh pr merge 1"; do
    second=${c#*; }
    [ "$(verdict "$WORK/out-$ex-noplain" "$c")" = RAN ] && grep -qxF "${second%% *} ${second#* }" "$WORK/out-$ex-noplain.stub" \
      && ok "C: without the plain test, $ex admits '$c' and runs '$second' — B's assertion rejects this" \
      || fail "C: the no-plain $ex copy gave '$(verdict "$WORK/out-$ex-noplain" "$c")' for '$c': $(tail -3 "$WORK/out-$ex-noplain.log")"
  done
done

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 53 ] || { echo "FAIL: coverage floor not met ($PASS < 53)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
