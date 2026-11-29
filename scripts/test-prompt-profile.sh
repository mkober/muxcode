#!/usr/bin/env bash
# Integration test for MUX-173 — the prompt profile admits `muxcode help` as
# its discovery affordance, refuses bare `muxcode` (the launcher's project
# picker) and every mutating verb, and changes no other role's profile.
#
# Hermetic: scratch HOME, state and working directory; no daemon, no tmux, no
# model call. Each command takes the road a prompt agent's bash call takes:
# the harness's own BusClient.ResolveTools (which runs `muxcode tools prompt`)
# feeds its Executor, whose bash tool applies harness.IsToolAllowed — driven by
# a scratch test in a copy of the harness module, the only code it adds. The
# command an admitted call runs resolves `muxcode` to a stub that records its
# argv, so nothing real executes; a refused call never reaches the stub.
#
# Builds: this tree; BASELINE, the pinned pre-change commit 85fc8ae (`git
# archive`) — re-pin it if a later change moves another role's profile on
# purpose; NOHELP, a copy of this tree without the two `help` patterns.
#
# Sections: (A) through this tree's muxcode, `muxcode help`, bare subcommands
# and argument forms are admitted and run; (B) bare `muxcode`, `commit`,
# Atlassian writes, mutating subcommands and prefix lookalikes are refused and
# never run; (C) no role's resolved profile but prompt's differs from
# BASELINE, and a doctored dump is caught; (D) negative control — NOHELP
# refuses `muxcode help`; (E) control — BASELINE reproduces the defect:
# `muxcode help` refused, `muxcode statusboard` admitted by `status*`.
# A coverage floor keeps a skipped section from reporting green.
# Requires go, git.
set -euo pipefail
export MUXCODE_CONSUMER_GUARD=0

PASS=0
FAIL=0
for t in go git; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BASELINE_REV=85fc8ae
WORK=$(mktemp -d /tmp/prompt-profile-XXXXXX)
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export BUS_SESSION=pp173 TMUX_TMPDIR="$WORK/tmux"
unset TMUX MUXCODE_CONFIG
mkdir -p "$HOME" "$XDG_STATE_HOME" "$TMUX_TMPDIR" "$WORK/cwd" "$WORK/stubbin"
cleanup() { rm -rf "$WORK" 2>/dev/null; true; }
trap cleanup EXIT

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

echo "=== MUX-173 prompt profile integration test ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/mux" .) || { echo "SKIP: go build failed"; exit 2; }

cp -R "$REPO/tools/muxcode" "$WORK/nohelp"
perl -0pi -e 's/\t\t"Bash\(muxcode help\)", "Bash\(muxcode help \*\)",\n//' "$WORK/nohelp/bus/profile.go"
if grep -q '"Bash(muxcode help' "$WORK/nohelp/bus/profile.go" \
  || ! (cd "$WORK/nohelp" && go build -buildvcs=false -o "$WORK/mux-nohelp" .); then
  echo "SKIP: the no-help copy did not patch or build"; exit 2
fi

mkdir -p "$WORK/base"
if git -C "$REPO" archive "$BASELINE_REV" tools/muxcode | tar -x -C "$WORK/base" 2>/dev/null \
  && (cd "$WORK/base/tools/muxcode" && go build -buildvcs=false -o "$WORK/mux-base" .); then
  ok "built: this tree, the no-help copy, and the pre-change baseline $BASELINE_REV"
else
  fail "the baseline $BASELINE_REV could not be archived or built"
fi

cat >"$WORK/stubbin/muxcode" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$WORK/stub.log"
echo "STUB-RAN \$*"
STUB
chmod +x "$WORK/stubbin/muxcode"

cp -R "$REPO/tools/muxcode-llm-harness" "$WORK/harness"
cat >"$WORK/harness/harness/zz_profile_drive_test.go" <<'GO'
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestDriveProfile is scripts/test-prompt-profile.sh's door to the harness
// road: ResolveTools as the prompt role, then one bash tool call per line of
// DRV_CMDS through Executor.Execute. It exists only in that script's copy.
func TestDriveProfile(t *testing.T) {
	if err := os.Chdir(os.Getenv("DRV_WORKDIR")); err != nil {
		t.Fatal(err)
	}
	bc := NewBusClient(Config{BusBin: os.Getenv("DRV_BUS_BIN"), Session: "pp173", Role: "prompt"})
	patterns, err := bc.ResolveTools()
	if err != nil || len(patterns) == 0 {
		t.Fatalf("ResolveTools: %v (%d patterns)", err, len(patterns))
	}
	ex := NewExecutor(patterns)
	raw, err := os.ReadFile(os.Getenv("DRV_CMDS"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, cmd := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		args, _ := json.Marshal(map[string]string{"command": cmd})
		res := ex.Execute(context.Background(), ToolCall{Function: FunctionCall{Name: "bash", Arguments: args}})
		verdict := "RAN"
		if strings.Contains(res, "not allowed by tool profile") {
			verdict = "DENIED"
		}
		fmt.Fprintf(&b, "%s\t%s\n", verdict, cmd)
	}
	if err := os.WriteFile(os.Getenv("DRV_OUT"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
GO

ALLOW=(
  "muxcode help" "muxcode help graph" "muxcode graph" "muxcode graph list"
  "muxcode inbox" "muxcode inbox --peek" "muxcode status" "muxcode spec get"
  "muxcode atlassian jira read PROJ-1" "cd $WORK/cwd && muxcode help"
)
DENY=(
  "muxcode" "muxcode commit" "muxcode commit -m x" "muxcode atlassian jira update PROJ-1 /tmp/p.json"
  "muxcode atlassian jira transition PROJ-1 31" "muxcode reload build" "muxcode spawn start edit"
  "muxcode statusboard" "muxcode helpers" "muxcode graphql-svc" "git commit -m x"
)
printf '%s\n' "${ALLOW[@]}" "${DENY[@]}" >"$WORK/cmds"

drive() { # BUS_BIN OUT — one verdict per command, through the harness road
  : >"$WORK/stub.log"
  (cd "$WORK/harness" && PATH="$WORK/stubbin:$PATH" DRV_BUS_BIN="$1" DRV_OUT="$2" DRV_CMDS="$WORK/cmds" DRV_WORKDIR="$WORK/cwd" \
    go test ./harness -run '^TestDriveProfile$' -count=1 >"$2.log" 2>&1) || true
  cp "$WORK/stub.log" "$2.stub"
}
verdict() { awk -F'\t' -v c="$2" '$2 == c { print $1; exit }' "$1"; }
ran() { local argv=${2#*muxcode}; argv=${argv# }; grep -qxF -- "$argv" "$1.stub"; }

# ── A: admitted commands run ─────────────────────────────────────
echo "-- A: discovery and read-only commands are admitted through the harness"
drive "$WORK/mux" "$WORK/tree"
[ -s "$WORK/tree" ] || fail "A: the harness driver produced no verdicts: $(tail -5 "$WORK/tree.log")"
for c in "${ALLOW[@]}"; do
  [ "$(verdict "$WORK/tree" "$c")" = RAN ] && ran "$WORK/tree" "$c" \
    && ok "A: admitted and ran — $c" || fail "A: '$c' verdict '$(verdict "$WORK/tree" "$c")', stub log: $(tr '\n' '|' <"$WORK/tree.stub")"
done

# ── B: refused commands never run ────────────────────────────────
echo "-- B: bare muxcode, mutating verbs and prefix lookalikes are refused"
for c in "${DENY[@]}"; do
  argv=${c#*muxcode}; argv=${argv# }
  [ "$(verdict "$WORK/tree" "$c")" = DENIED ] && { [ "$c" = "git commit -m x" ] || ! grep -qxF -- "$argv" "$WORK/tree.stub"; } \
    && ok "B: refused — $c" || fail "B: '$c' verdict '$(verdict "$WORK/tree" "$c")'"
done

# ── C: no other role's profile changed ───────────────────────────
echo "-- C: every role's resolved profile but prompt's matches $BASELINE_REV"
DUMP_GO='package bus

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestDumpProfiles writes every default profile, resolved, one tool per line;
// it exists only in scripts/test-prompt-profile.sh copies.
func TestDumpProfiles(t *testing.T) {
	cfg := DefaultConfig()
	var keys []string
	for k := range cfg.ToolProfiles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		for _, tool := range resolveProfile(cfg, cfg.ToolProfiles[k]) {
			fmt.Fprintf(&b, "%s\t%s\n", k, tool)
		}
	}
	if err := os.WriteFile(os.Getenv("DUMP_OUT"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}'
# dump MODULE_COPY OUT — the bus package's TestMain puts the state base under a
# random temp dir, which run's bus-dir Read pattern carries; it is normalised.
dump() {
  printf '%s\n' "$DUMP_GO" >"$1/bus/zz_profile_dump_test.go"
  (cd "$1" && DUMP_OUT="$2.raw" go test ./bus -run '^TestDumpProfiles$' -count=1 >"$2.log" 2>&1) || true
  [ -f "$2.raw" ] && perl -pe 's/muxcode-lifecycle-test-\d+/muxcode-lifecycle-test-N/g' "$2.raw" >"$2"
}
others_differ() { diff <(grep -v $'^prompt\t' "$1") <(grep -v $'^prompt\t' "$2") >/dev/null && return 1 || return 0; }
cp -R "$REPO/tools/muxcode" "$WORK/dump-tree"
dump "$WORK/dump-tree" "$WORK/profiles.tree"
if [ -d "$WORK/base/tools/muxcode" ]; then
  dump "$WORK/base/tools/muxcode" "$WORK/profiles.base"
fi
roles=$(cut -f1 "$WORK/profiles.tree" 2>/dev/null | sort -u | wc -l | tr -d ' ')
if [ -s "$WORK/profiles.tree" ] && [ -s "$WORK/profiles.base" ] && ! others_differ "$WORK/profiles.tree" "$WORK/profiles.base"; then
  ok "C: all $((roles - 1)) non-prompt profiles resolve byte-identical to $BASELINE_REV"
else
  fail "C: a non-prompt profile differs from $BASELINE_REV: $(diff <(grep -v $'^prompt\t' "$WORK/profiles.base" 2>/dev/null) <(grep -v $'^prompt\t' "$WORK/profiles.tree" 2>/dev/null) | head -4 | tr '\n' ' ') $(tail -2 "$WORK/profiles.tree.log")"
fi
! diff <(grep $'^prompt\t' "$WORK/profiles.tree") <(grep $'^prompt\t' "$WORK/profiles.base" 2>/dev/null) >/dev/null \
  && ok "C: the prompt profile itself does differ from $BASELINE_REV (the comparison sees prompt)" \
  || fail "C: the prompt profile is identical to $BASELINE_REV — the change is not in this build"
{ cat "$WORK/profiles.tree"; printf 'build\tBash(muxcode commit *)\n'; } >"$WORK/profiles.doctored"
others_differ "$WORK/profiles.doctored" "$WORK/profiles.tree" \
  && ok "C: control — a doctored dump adding a build pattern is caught" \
  || fail "C: control — the doctored build pattern was not caught"

# ── D: negative control — without the help patterns ─────────────
echo "-- D: negative control — a build without the two help patterns"
drive "$WORK/mux-nohelp" "$WORK/nohelp-v"
[ "$(verdict "$WORK/nohelp-v" "muxcode help")" = DENIED ] && ! grep -qxF help "$WORK/nohelp-v.stub" \
  && ok "D: the no-help build refuses muxcode help — the permit assertion can fail" \
  || fail "D: the no-help build gave '$(verdict "$WORK/nohelp-v" "muxcode help")': $(tail -3 "$WORK/nohelp-v.log")"
[ "$(verdict "$WORK/nohelp-v" "muxcode graph list")" = RAN ] \
  && ok "D: the no-help build still admits muxcode graph list (the driver is not refusing everything)" \
  || fail "D: the no-help build refused muxcode graph list"

# ── E: control — the baseline reproduces the defect ──────────────
echo "-- E: control — the pre-change baseline $BASELINE_REV"
if [ -x "$WORK/mux-base" ]; then
  drive "$WORK/mux-base" "$WORK/base-v"
  [ "$(verdict "$WORK/base-v" "muxcode help")" = DENIED ] \
    && ok "E: the baseline refuses muxcode help (the 2026-09-10 denial)" || fail "E: the baseline gave '$(verdict "$WORK/base-v" "muxcode help")' for muxcode help"
  [ "$(verdict "$WORK/base-v" "muxcode statusboard")" = RAN ] \
    && ok "E: the baseline admits muxcode statusboard through status* — the prefix hole the pair form closes" \
    || fail "E: the baseline gave '$(verdict "$WORK/base-v" "muxcode statusboard")' for muxcode statusboard"
else
  fail "E: no baseline binary — the control did not run"
fi

echo "=== $PASS passed, $FAIL failed ==="
[ "$PASS" -ge 29 ] || { echo "FAIL: coverage floor not met ($PASS < 29)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
