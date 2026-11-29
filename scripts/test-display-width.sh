#!/usr/bin/env bash
# Integration test for MUX-151 — display width is measured in terminal cells,
# not runes: wide characters (CJK, emoji) count two cells, so frames fitted to
# a width stay within it and popups sized to content fit it.
#
# Hermetic: scratch HOME, state and bus; no daemon, no tmux. Three builds:
#   - this tree;
#   - BASELINE, the pinned pre-change commit 85fc8ae (`git archive`), for the
#     ASCII before/after comparison — re-pin it if a later change to the graph
#     TUI's rendering makes ASCII frames differ on purpose;
#   - REVERTED, a copy of this tree whose bus.CellWidth never returns 2 — the
#     rune-counting world — the control that the defect reproduces.
# Frame widths are asserted with an independent counter: any python3's
# unicodedata, whose W/F set and Mn/Me categories are stable for every
# fixture character used here (CJK ideographs, kana, U+1F680, U+1F4DD), and
# whose zero-width rule is CellWidth's own (C0/C1 controls, Mn, Me,
# U+200B–200F, FE00–FE0F, E0100–E01EF).
#
# Sections: (A) a user template whose node ids carry CJK and emoji renders its
# DAG through `graph ui --render-once` with every node row within --width 60
# and 100 (the DAG summary row and the run list's column header overflow a
# narrow width for ASCII too — unclamped, printed, not asserted); (B) the real
# launchBanner, driven by a scratch test (no render-once seam), elides a CJK
# project path within its width; (C) `popup session-picker --dry-run` sizes a
# 30-character CJK project name exactly 30 cells wider than an ASCII one;
# (D) negative control — ASCII run-list and DAG frames, the ASCII launcher
# banner and the ASCII launch confirm frame are byte-identical between this
# build and BASELINE (durations normalised; the banner and confirm frame by
# the same scratch drivers run in a copy of BASELINE) — for the run list and
# DAG, on every line that fit the width at BASELINE; a line BASELINE drew wider
# than the pane is MUX-210's header clamp to change, and must now fit; (E) the defect
# control — REVERTED's CJK DAG differs from this build's and its DAG node
# row, banner and popup overflow or under-size; (F) an emoji-bearing spec
# title in the graph launch confirm frame (RenderSpecConfirmFrameH, the real
# renderer, by scratch driver) stays within a constrained width and height
# and keeps its title marker, with an ASCII control; (G) the exhaustive audit
# — every code point bus.CellWidth calls 2 equals Unicode 15.0.0's W/F set
# less CellWidth's zero-width classes — run only on a python3 whose
# unicodedata is 15.0.0 and otherwise SKIPPED by itself, outside the floor.
# A coverage floor on A–F keeps a skipped section from reporting green.
# Requires go, git, jq, python3.
set -euo pipefail
export MUXCODE_CONSUMER_GUARD=0

PASS=0
FAIL=0
for t in go git jq python3; do
  command -v "$t" >/dev/null 2>&1 || { echo "SKIP: $t is required"; exit 2; }
done

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BASELINE_REV=85fc8ae
WORK=$(mktemp -d /tmp/display-width-XXXXXX)
export HOME="$WORK/home" XDG_STATE_HOME="$WORK/state" MUXCODE_LIFECYCLE_LOG_DIR="$WORK/lifecycle"
export AGENT_ROLE=edit BUS_ROLE=edit TMUX_TMPDIR="$WORK/tmux"
unset TMUX
mkdir -p "$HOME/.config/muxcode/graphs" "$XDG_STATE_HOME" "$TMUX_TMPDIR"
cleanup() { rm -rf "$WORK" 2>/dev/null; true; }
trap cleanup EXIT

ok()   { PASS=$((PASS + 1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

# cells FILE [REGEX] — "<widest> <widest-matching>" for FILE in terminal cells,
# ANSI stripped, by the independent counter; with REGEX, the second number is
# the widest line matching it that holds no done/total count (the DAG node
# rows, not the summary row naming the running node).
cells() {
  python3 - "$@" <<'PY'
import re, sys, unicodedata
def zero(cp, ch):
    return cp < 0x20 or 0x7F <= cp < 0xA0 or 0x200B <= cp <= 0x200F or 0xFE00 <= cp <= 0xFE0F \
        or 0xE0100 <= cp <= 0xE01EF or (cp >= 0x300 and unicodedata.category(ch) in ("Mn", "Me"))
def width(s):
    return sum(0 if zero(ord(c), c) else 2 if unicodedata.east_asian_width(c) in ("W", "F") else 1 for c in s)
lines = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", open(sys.argv[1], encoding="utf-8").read()).split("\n")
rows = [l for l in lines if len(sys.argv) > 2 and re.search(sys.argv[2], l) and not re.search(r"\d+/\d+", l)]
print(max((width(l) for l in lines), default=0), max((width(l) for l in rows), default=0))
PY
}
# norm — durations to D, by perl (BSD sed has no \b); the lookbehind spares an
# SGR escape's numbers ("38;5;240m" is no 240 minutes).
norm() { perl -CSD -pe 's/(?<![\[;\d])\d+m\d+(\.\d+)?s/D/g; s/(?<![\[;\d])\d+(\.\d+)?(ns|µs|ms|s|m|h)\b/D/g'; }
# render BIN SESSION OUT ARGS... — one --render-once frame, durations normalised.
render() { local bin=$1 session=$2 out=$3; shift 3; BUS_SESSION="$session" "$bin" graph ui "$@" --render-once 2>/dev/null | norm >"$out"; }
NODE_ROWS='build:build|review:review'

echo "=== MUX-151 display width integration test ==="
(cd "$REPO/tools/muxcode" && go build -buildvcs=false -o "$WORK/mux" .) || { echo "SKIP: go build failed"; exit 2; }
cp -R "$REPO/tools/muxcode" "$WORK/rev"
perl -0pi -e 's/\t\t\treturn 2\n/\t\t\treturn 1\n/' "$WORK/rev/bus/width.go"
if grep -q 'return 2' "$WORK/rev/bus/width.go" || ! (cd "$WORK/rev" && go build -buildvcs=false -o "$WORK/mux-rev" .); then
  echo "SKIP: the reverted (rune-counting) copy did not patch or build"; exit 2
fi
mkdir -p "$WORK/base"
if git -C "$REPO" archive "$BASELINE_REV" tools/muxcode | tar -x -C "$WORK/base" 2>/dev/null \
  && (cd "$WORK/base/tools/muxcode" && go build -buildvcs=false -o "$WORK/mux-base" .); then
  ok "built: this tree, the pre-change baseline $BASELINE_REV, and the rune-counting copy"
else
  fail "the baseline $BASELINE_REV could not be archived or built"
fi

cat >"$HOME/.config/muxcode/graphs/w151-ascii.json" <<'JSON'
{"name": "w151-ascii", "description": "ASCII control", "start": "build-stage",
 "nodes": [{"id": "build-stage", "type": "send", "role": "build", "action": "build", "message": "x"},
           {"id": "review-stage", "type": "send", "role": "review", "action": "review", "message": "x"}],
 "edges": [{"from": "build-stage", "to": "review-stage"}]}
JSON
cat >"$HOME/.config/muxcode/graphs/w151-wide.json" <<'JSON'
{"name": "w151-wide", "description": "wide labels", "start": "构建阶段🚀发布",
 "nodes": [{"id": "构建阶段🚀发布", "type": "send", "role": "build", "action": "build", "message": "x"},
           {"id": "审查代码📝漢字仮名", "type": "send", "role": "review", "action": "review", "message": "x"}],
 "edges": [{"from": "构建阶段🚀发布", "to": "审查代码📝漢字仮名"}]}
JSON
seed() { # SESSION TEMPLATE — init a bus and create one run of TEMPLATE; prints the run id
  BUS_SESSION="$1" "$WORK/mux" init "$1" >/dev/null 2>&1 || true
  BUS_SESSION="$1" "$WORK/mux" graph run "$2" >"$WORK/seed-$1.out" 2>&1 || true
  BUS_SESSION="$1" "$WORK/mux" graph status 2>/dev/null | grep -oE "[0-9]+-$2-[0-9a-f]+" | head -1 || true
}
RUN_A=$(seed w151-a w151-ascii)
RUN_W=$(seed w151-w w151-wide)
[ -n "$RUN_A" ] && [ -n "$RUN_W" ] && ok "seeded one ASCII run ($RUN_A) and one wide run ($RUN_W)" \
  || fail "seeding: $(cat "$WORK/seed-w151-a.out" "$WORK/seed-w151-w.out" | head -4)"

# ── A: wide DAG node rows stay within width ──────────────────────
echo "-- A: CJK and emoji graph frames through the real binary"
for w in 60 100; do
  render "$WORK/mux" w151-w "$WORK/wide-dag-$w" "$RUN_W" --width "$w"
  read -r widest rows <<<"$(cells "$WORK/wide-dag-$w" "$NODE_ROWS")"
  grep -q '构建' "$WORK/wide-dag-$w" && ok "A: the DAG frame at $w renders the wide labels" || fail "A: DAG at $w shows no wide label: $(head -c 300 "$WORK/wide-dag-$w")"
  [ "$rows" -gt 0 ] && [ "$rows" -le "$w" ] && ok "A: every DAG node row is within $w cells (widest $rows)" \
    || fail "A: the widest DAG node row at $w is $rows cells: $(grep -m2 'build:build' "$WORK/wide-dag-$w" | tr '\n' ' ')"
  echo "  note: widest DAG line overall at $w — $widest cells (a non-node row past $w is the pre-existing unclamped summary row)"
done

# Scratch drivers for the two frames with no render-once seam, run in a copy:
# $WORK/drv (this tree), $WORK/base/tools/muxcode (BASELINE, section D) and
# $WORK/rev (REVERTED, section E).
cp -R "$REPO/tools/muxcode" "$WORK/drv"
cat >"$WORK/drv/cmd/zz_banner_test.go" <<'GO'
package cmd

import (
	"os"
	"strconv"
	"testing"
)

// TestDumpBanner is scripts/test-display-width.sh's door to the real
// launchBanner; it exists only in that script's copies.
func TestDumpBanner(t *testing.T) {
	w, _ := strconv.Atoi(os.Getenv("BANNER_WIDTH"))
	if err := os.WriteFile(os.Getenv("BANNER_OUT"), []byte(launchBanner(os.Getenv("BANNER_PATH"), "会话-session", w)), 0o644); err != nil {
		t.Fatal(err)
	}
}
GO
cat >"$WORK/drv/tui/zz_confirm_test.go" <<'GO'
package tui

import (
	"os"
	"strconv"
	"testing"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// TestDumpConfirm is scripts/test-display-width.sh's door to the real spec
// confirm frame; it exists only in that script's copies.
func TestDumpConfirm(t *testing.T) {
	w, _ := strconv.Atoi(os.Getenv("CONFIRM_WIDTH"))
	h, _ := strconv.Atoi(os.Getenv("CONFIRM_HEIGHT"))
	spec := bus.BranchSpec{Branch: "MUX-151-display-width", Key: "MUX-151", Dir: "drafts",
		Path: "docs/requirements/drafts/MUX-151-display-width.md", Intent: os.Getenv("CONFIRM_TITLE")}
	frame := RenderSpecConfirmFrameH("50-spec-to-pr", spec, bus.ActiveSpecRelation{}, "", w, h)
	if err := os.WriteFile(os.Getenv("CONFIRM_OUT"), []byte(frame), 0o644); err != nil {
		t.Fatal(err)
	}
}
GO
CJK_PATH="/srv/项目仓库/组织名称/我的超长项目目录名称"
ASCII_PATH="/srv/project-repository/organisation/my-very-long-project-directory"
ASCII_TITLE="Ship it - display width counts cells not runes - release"
banner() { # COPY WIDTH OUT [PATH]
  (cd "$1" && BANNER_WIDTH=$2 BANNER_OUT="$3" BANNER_PATH="${4:-$CJK_PATH}" go test ./cmd -run '^TestDumpBanner$' -count=1 >"$3.log" 2>&1) || true
}
confirm() { # COPY TITLE WIDTH HEIGHT OUT
  (cd "$1" && CONFIRM_TITLE="$2" CONFIRM_WIDTH=$3 CONFIRM_HEIGHT=$4 CONFIRM_OUT="$5" \
    go test ./tui -run '^TestDumpConfirm$' -count=1 >"$5.log" 2>&1) || true
}

# ── B: the launcher banner ───────────────────────────────────────
echo "-- B: New Session launcher banner with a CJK project path"
for w in 30 45; do
  banner "$WORK/drv" "$w" "$WORK/banner-$w"
  read -r widest _ <<<"$(cells "$WORK/banner-$w" 2>/dev/null || echo 999 0)"
  [ -s "$WORK/banner-$w" ] && grep -q '…' "$WORK/banner-$w" && [ "$widest" -le "$w" ] \
    && ok "B: at width $w the CJK project path is elided and every banner line is within $w cells (widest $widest)" \
    || fail "B: banner at $w — widest $widest cells: $(tail -3 "$WORK/banner-$w.log")"
done

# ── C: a popup measured over CJK content ─────────────────────────
echo "-- C: session-picker popup sized over a 30-character CJK project name"
mkdir -p "$WORK/pa/$(printf '漢%.0s' $(seq 1 30))/.git" "$WORK/pb/$(printf 'a%.0s' $(seq 1 30))/.git"
popup_w() { # BIN PROJECTS_DIR — the -w the dry run resolves
  MUXCODE_PROJECTS_DIR="$2" MUXCODE_SCAN_DEPTH=2 MUXCODE_MODAL_CLIENT_SIZE=400x80 MUXCODE_MODAL_MIN_COLS=1 MUXCODE_MODAL_MAX_COLS=1000 \
    BUS_SESSION=w151-a "$1" popup session-picker --dry-run 2>/dev/null | awk 'prev == "-w" { print; exit } { prev = $0 }'
}
WA=$(popup_w "$WORK/mux" "$WORK/pa"); WB=$(popup_w "$WORK/mux" "$WORK/pb")
[ -n "$WA" ] && [ -n "$WB" ] && [ $((WA - WB)) = 30 ] \
  && ok "C: the CJK project's popup is exactly 30 cells wider ($WA vs $WB) — sized to cells, not runes" \
  || fail "C: popup widths CJK '$WA' vs ASCII '$WB'"

# same_or_clamped BASE TREE WIDTH — "OK <n>" when the frames have as many lines,
# every BASE line that fit WIDTH is byte-identical in TREE, and each of the n
# lines that changed was wider than WIDTH at BASE and now fits it (MUX-210
# clamped the DAG header after this baseline); otherwise the first mismatch. An
# over-width line left unchanged, the run list's column header, passes as it
# always did. Cells by cells()'s own rule.
same_or_clamped() {
  python3 - "$@" <<'PY'
import re, sys, unicodedata
def zero(cp, ch):
    return cp < 0x20 or 0x7F <= cp < 0xA0 or 0x200B <= cp <= 0x200F or 0xFE00 <= cp <= 0xFE0F \
        or 0xE0100 <= cp <= 0xE01EF or (cp >= 0x300 and unicodedata.category(ch) in ("Mn", "Me"))
def width(s):
    s = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", s)
    return sum(0 if zero(ord(c), c) else 2 if unicodedata.east_asian_width(c) in ("W", "F") else 1 for c in s)
base, tree = (open(p, encoding="utf-8").read().split("\n") for p in sys.argv[1:3])
w, clamped = int(sys.argv[3]), 0
if len(base) != len(tree):
    sys.exit(print("%d lines vs %d at the baseline" % (len(tree), len(base))))
for i, (b, t) in enumerate(zip(base, tree), 1):
    if b == t:
        continue
    if width(b) <= w:
        sys.exit(print("line %d fit at the baseline and changed: %r -> %r" % (i, b, t)))
    clamped += 1
    if width(t) > w:
        sys.exit(print("line %d changed and is %d cells, over %d: %r" % (i, width(t), w, t)))
print("OK %d" % clamped)
PY
}

# ── D: negative control — ASCII frames unchanged since the baseline ─
echo "-- D: negative control — ASCII frames byte-identical to the pre-change baseline $BASELINE_REV"
if [ -x "$WORK/mux-base" ]; then
  for w in 60 100; do
    for view in list dag; do
      args=(--width "$w"); [ "$view" = dag ] && args=("$RUN_A" --width "$w")
      render "$WORK/mux" w151-a "$WORK/a-$view-$w.tree" "${args[@]}"
      render "$WORK/mux-base" w151-a "$WORK/a-$view-$w.base" "${args[@]}"
      verdict=$(same_or_clamped "$WORK/a-$view-$w.base" "$WORK/a-$view-$w.tree" "$w")
      [ -s "$WORK/a-$view-$w.tree" ] && [ "${verdict%% *}" = OK ] \
        && ok "D: ASCII $view frame at $w matches $BASELINE_REV byte for byte on every line that fit it ($(wc -l <"$WORK/a-$view-$w.tree" | tr -d ' ') lines, ${verdict#OK } over-width line(s) clamped since)" \
        || fail "D: ASCII $view at $w differs from $BASELINE_REV: $verdict"
    done
  done
  WBB=$(popup_w "$WORK/mux-base" "$WORK/pb")
  [ "$WBB" = "$WB" ] && ok "D: the ASCII project's popup is the same width as at $BASELINE_REV ($WB)" || fail "D: ASCII popup $WB vs baseline $WBB"
  BASE_DRV="$WORK/base/tools/muxcode"
  cp "$WORK/drv/cmd/zz_banner_test.go" "$BASE_DRV/cmd/"
  cp "$WORK/drv/tui/zz_confirm_test.go" "$BASE_DRV/tui/"
  for w in 30 45; do
    banner "$WORK/drv" "$w" "$WORK/a-banner-$w.tree" "$ASCII_PATH"
    banner "$BASE_DRV" "$w" "$WORK/a-banner-$w.base" "$ASCII_PATH"
    [ -s "$WORK/a-banner-$w.tree" ] && grep -q 'Project:' "$WORK/a-banner-$w.tree" && cmp -s "$WORK/a-banner-$w.tree" "$WORK/a-banner-$w.base" \
      && ok "D: ASCII launcher banner at $w byte-identical to $BASELINE_REV" \
      || fail "D: ASCII banner at $w differs from $BASELINE_REV: $(diff "$WORK/a-banner-$w.base" "$WORK/a-banner-$w.tree" | head -4 | tr '\n' ' ') $(tail -2 "$WORK/a-banner-$w.base.log")"
  done
  for w in 40 72; do
    confirm "$WORK/drv" "$ASCII_TITLE" "$w" 14 "$WORK/a-confirm-$w.tree"
    confirm "$BASE_DRV" "$ASCII_TITLE" "$w" 14 "$WORK/a-confirm-$w.base"
    [ -s "$WORK/a-confirm-$w.tree" ] && grep -q 'Ship' "$WORK/a-confirm-$w.tree" && cmp -s "$WORK/a-confirm-$w.tree" "$WORK/a-confirm-$w.base" \
      && ok "D: ASCII launch confirm frame at ${w}x14 byte-identical to $BASELINE_REV ($(wc -l <"$WORK/a-confirm-$w.tree" | tr -d ' ') lines)" \
      || fail "D: ASCII confirm frame at ${w}x14 differs from $BASELINE_REV: $(diff "$WORK/a-confirm-$w.base" "$WORK/a-confirm-$w.tree" | head -4 | tr '\n' ' ') $(tail -2 "$WORK/a-confirm-$w.base.log")"
  done
else
  fail "D: no baseline binary — the before/after comparison did not run"
fi

# ── E: the defect control ────────────────────────────────────────
echo "-- E: control — the rune-counting build reproduces the defect"
render "$WORK/mux-rev" w151-w "$WORK/wide-dag-60.rev" "$RUN_W" --width 60
read -r _ rev_rows <<<"$(cells "$WORK/wide-dag-60.rev" "$NODE_ROWS")"
! cmp -s "$WORK/wide-dag-60" "$WORK/wide-dag-60.rev" && ok "E: the wide DAG frame differs between this build and the rune-counting one" || fail "E: the wide DAG frame is identical — the comparison cannot fail"
[ "$rev_rows" -gt 60 ] && ok "E: the rune-counting DAG's node row overflows 60 cells ($rev_rows)" || fail "E: the rune-counting node row fits ($rev_rows)"
cp "$WORK/drv/cmd/zz_banner_test.go" "$WORK/rev/cmd/"
banner "$WORK/rev" 30 "$WORK/banner-30.rev"
read -r rev_banner _ <<<"$(cells "$WORK/banner-30.rev" 2>/dev/null || echo 0 0)"
[ "$rev_banner" -gt 30 ] && ok "E: the rune-counting banner overflows 30 cells ($rev_banner)" || fail "E: the rune-counting banner fits ($rev_banner)"
WAREV=$(popup_w "$WORK/mux-rev" "$WORK/pa")
[ "$WAREV" = "$WB" ] && ok "E: the rune-counting build sizes the CJK popup like the ASCII one ($WAREV) — half its content" || fail "E: rune-counting CJK popup $WAREV vs ASCII $WB"

# ── F: an emoji spec title in the launch confirm frame ───────────
echo "-- F: emoji-bearing spec title in the graph launch confirm frame (RenderSpecConfirmFrameH)"
for spec in "wide:Ship it 🚀 — 显示宽度按单元格计算，不按字符 📝 release" "ascii:$ASCII_TITLE"; do
  kind=${spec%%:*}; title=${spec#*:}
  for w in 40 72; do
    confirm "$WORK/drv" "$title" "$w" 14 "$WORK/confirm-$kind-$w"
    read -r widest _ <<<"$(cells "$WORK/confirm-$kind-$w" 2>/dev/null || echo 999 0)"
    lines=$(grep -c . "$WORK/confirm-$kind-$w" 2>/dev/null || echo 0)
    [ -s "$WORK/confirm-$kind-$w" ] && grep -q 'Ship' "$WORK/confirm-$kind-$w" && [ "$widest" -le "$w" ] && [ "$lines" -le 14 ] \
      && ok "F: $kind title at ${w}x14 — the title marker kept, every line within $w cells (widest $widest), $lines lines" \
      || fail "F: $kind title at ${w}x14 — widest $widest cells, $lines lines: $(tail -3 "$WORK/confirm-$kind-$w.log")"
  done
done

HERMETIC_PASS=$PASS

# ── G: the exhaustive table audit (outside the floor) ────────────
echo "-- G: exhaustive audit of the wide table against Unicode 15.0.0"
AUDIT_PY=""
for p in python3.12 python3.11 python3; do
  command -v "$p" >/dev/null 2>&1 && "$p" -c 'import unicodedata, sys; sys.exit(unicodedata.unidata_version != "15.0.0")' 2>/dev/null && { AUDIT_PY=$p; break; }
done
if [ -z "$AUDIT_PY" ]; then
  echo "  SKIP: G — no python3 with unicodedata 15.0.0 (the table's pinned version); the audit did not run"
else
  cat >"$WORK/drv/bus/zz_audit_test.go" <<'GO'
package bus

import (
	"fmt"
	"os"
	"testing"
)

// TestDumpWide lists every code point CellWidth measures 2 — the audit's Go
// side; it exists only in scripts/test-display-width.sh's copy.
func TestDumpWide(t *testing.T) {
	f, err := os.Create(os.Getenv("AUDIT_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for cp := rune(0); cp < 0x110000; cp++ {
		if CellWidth(cp) == 2 {
			fmt.Fprintf(f, "%X\n", cp)
		}
	}
}
GO
  (cd "$WORK/drv" && AUDIT_OUT="$WORK/audit-go.txt" go test ./bus -run '^TestDumpWide$' -count=1 >"$WORK/audit.log" 2>&1) || true
  "$AUDIT_PY" - >"$WORK/audit-py.txt" <<'PY'
import unicodedata
def zero(cp, ch):
    return cp < 0x20 or 0x7F <= cp < 0xA0 or 0x200B <= cp <= 0x200F or 0xFE00 <= cp <= 0xFE0F \
        or 0xE0100 <= cp <= 0xE01EF or (cp >= 0x300 and unicodedata.category(ch) in ("Mn", "Me"))
for cp in range(0x110000):
    ch = chr(cp)
    if unicodedata.east_asian_width(ch) in ("W", "F") and not zero(cp, ch):
        print("%X" % cp)
PY
  if [ -s "$WORK/audit-go.txt" ] && cmp -s "$WORK/audit-go.txt" "$WORK/audit-py.txt"; then
    ok "G: every code point CellWidth calls 2 equals Unicode 15.0.0's W/F set less its zero-width classes ($(wc -l <"$WORK/audit-py.txt" | tr -d ' ') code points, $AUDIT_PY)"
  else
    fail "G: the wide table differs from Unicode 15.0.0: $(diff "$WORK/audit-py.txt" "$WORK/audit-go.txt" | head -6 | tr '\n' ' ')"
  fi
fi

echo "=== $PASS passed, $FAIL failed ($HERMETIC_PASS in A–F) ==="
[ "$HERMETIC_PASS" -ge 26 ] || { echo "FAIL: coverage floor not met ($HERMETIC_PASS < 26 in A–F)"; exit 1; }
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS"
