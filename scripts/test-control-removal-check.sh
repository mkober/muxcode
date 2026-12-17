#!/usr/bin/env bash
# test-control-removal-check.sh — MUX-244: removing or weakening a control
# test is flagged by name, blocks, and nothing else is flagged.
#
# Hermetic: a scratch git repository under /tmp holding copies of
# tools/muxcode/bus/graph_exec_test.go (the forged-hold quartet and its tagged
# positive control) and scripts/test-branch-freshness-gate.sh (a "negative
# control" section header); scripts/check-control-removal.sh runs against it.
# No daemon, no tmux, nothing written into the checkout.
#
# Sections:
#   A  negative control — the unmodified tree raises nothing
#   B  deleting the tagged control is a must-fix naming it; so is untagging it
#   C  flipping its expected state running → pending is a must-fix showing the
#      changed assertion; so is inverting an assertHeld(...) helper call
#   D  deleting it while adding a tagged replacement (tracked or untracked) is
#      not a must-fix, and the finding names the replacement; replacements
#      pair one for one — a second removal stays a must-fix
#   E  negative controls — an added test, a deleted untagged test, an edited
#      untagged assertion, and a non-assertion edit inside the control raise
#      nothing
#   F  a bash control section: a changed assertion and a removed header are
#      flagged
#   G  committed branch changes with the default base (merge-base with main)
#   H  usage errors exit 2
#   J  git and read failures (a fake git failing diff, ls-files, ls-tree or
#      show; an unreadable file) exit 2 with no clean CONTROLS line; a lone or
#      empty --base exits 2, bounded so a looping parser cannot hang the run
#      (A is the genuinely empty diff these are measured against)
#   K  script control forms on a fixture: a tag spans its divider and banner;
#      an echo banner, a check line (continuation included) and a comment-led
#      block naming a negative control are controls; the next banner and a
#      blank line end them, and a header comment is not one (negative controls);
#      a tag mid-section covers its span up to `# muxcode:control-end`, and
#      code after the end marker is not covered (negative control); a changed
#      `bad` call is an assertion; swapping a section's then and else
#      assertions is an order change
#   L  Go structure: an assertion after a raw string holding a `}` line stays
#      the control's, while the next untagged test and raw-string text are not
#      (negative controls); moving an assertion into a new else branch or out
#      of its block is a must-fix; a pure rename raises nothing (negative
#      control), a control dropped from a renamed file is a must-fix
#   I  every script naming a negative control has one recognised
#
# Usage: bash scripts/test-control-removal-check.sh
set -uo pipefail

FLOOR=56
REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHECK="$REPO/scripts/check-control-removal.sh"
command -v git >/dev/null 2>&1 || { echo "  FAIL  git not available"; exit 1; }

GREEN=$'\033[0;32m'; RED=$'\033[0;31m'; NC=$'\033[0m'
pass=0; fail=0
ok()  { echo "  ${GREEN}PASS${NC}  $*"; pass=$((pass + 1)); }
bad() { echo "  ${RED}FAIL${NC}  $*"; fail=$((fail + 1)); }

WORK="$(mktemp -d /tmp/control-check.XXXXXX)"
cleanup() {
  [ "${MUXCODE_TEST_KEEP:-}" = "1" ] && { echo "  (kept for diagnosis: $WORK)"; return; }
  rm -rf "$WORK"
}
trap cleanup EXIT

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL="$WORK/gitconfig" HOME="$WORK/home"
mkdir -p "$HOME"
printf '[user]\n\tname = t\n\temail = t@example.invalid\n[core]\n\thooksPath = /dev/null\n[init]\n\tdefaultBranch = main\n' > "$GIT_CONFIG_GLOBAL"

SCR="$WORK/repo"
GOF=tools/muxcode/bus/graph_exec_test.go
SHF=scripts/test-branch-freshness-gate.sh
CTL=TestExecUnverifiedHoldReleasedByAuditedUserApproval
UNTAGGED=TestExecUnverifiedHoldReleasedByOptedInAgent
KEY="tools/muxcode/bus/$CTL"

mkdir -p "$SCR/tools/muxcode/bus" "$SCR/scripts"
cp "$REPO/$GOF" "$SCR/$GOF"
cp "$REPO/$SHF" "$SCR/$SHF"
HLP=tools/muxcode/bus/helper_control_test.go
cat > "$SCR/$HLP" <<'EOF'
package bus

import "testing"

// muxcode:control
func TestHelperControl(t *testing.T) {
    s := "running"
    assertHeld(t, s, "running")
}

// muxcode:control
func TestRawControl(t *testing.T) {
    want := `{
}
if raw text {
`
    if want == "" {
        t.Error("raw: empty")
    }
}

func TestAfterRaw(t *testing.T) {
    if 1 != 1 {
        t.Error("after raw")
    }
}

// muxcode:control
func TestElseControl(t *testing.T) {
    s := "running"
    if s != "running" {
        t.Error("else: not running")
    }
}
EOF
FIX=scripts/test-fixture-controls.sh
cat > "$SCR/$FIX" <<'EOF'
#!/usr/bin/env bash
# The header mentions a negative control — a header is not a control.
set -uo pipefail

# muxcode:control T: tagged section
# ── T: tagged ──
echo "-- T: tagged"
[ 1 -eq 1 ] && ok "T: one" || fail "T: one"

echo "-- U: plain section after a banner"
[ 2 -eq 2 ] && ok "U: two" || fail "U: two"

echo "-- V: negative control — banner-named"
[ 3 -eq 3 ] && ok "V: three" || fail "V: three"

echo "-- W: plain"
[ 4 -eq 4 ] \
  && ok "negative control: line four" || fail "W: four"

# Negative control: a comment-led block
[ 5 -eq 5 ] && ok "X: five" || fail "X: five"

[ 6 -eq 6 ] && ok "Y: six, after the block" || fail "Y: six"

echo "-- Z: plain section with a tagged span"
# muxcode:control Z: mid-section span
[ 7 -eq 7 ] && ok "Z: seven" || fail "Z: seven"
# muxcode:control-end
[ 8 -eq 8 ] && ok "Z: eight, after the span" || fail "Z: eight"

# muxcode:control S: if/else order
if [ 9 -eq 9 ]; then
  ok "S: nine"
else
  bad "S: nine"
fi
EOF
cd "$SCR" || exit 1
git init -q && git add -A && git commit -qm base || { echo "  FAIL  scratch repository setup"; exit 1; }

grep -q '^// muxcode:control$' "$GOF" && grep -q "^func $CTL(" "$GOF" \
  || { echo "  FAIL  $CTL is not tagged in $GOF — the fixture is gone"; exit 1; }

# check [args] — run the check in the scratch repo; output in $OUT, exit in $RC.
check() { OUT=$(bash "$CHECK" "$@" 2>&1); RC=$?; }
reset_tree() { git reset -q --hard && git clean -qfd; }
# del_func <name> <file> — delete a Go func, its doc comment left behind.
del_func() { awk -v n="$1" '$0 ~ "^func " n "\\(" {skip=1} skip && /^}/ {skip=0; next} !skip' "$2" > "$2.new" && mv "$2.new" "$2"; }
# in_func <name> <file> <sed-expr> — apply a sed expression inside one func only.
in_func() {
  awk -v n="$1" '$0 ~ "^func " n "\\(" {in_=1} {print (in_ ? "@@" : "") $0} in_ && /^}/ {in_=0}' "$2" \
    | sed -e "/^@@/{" -e "$3" -e "}" | sed 's/^@@//' > "$2.new" && mv "$2.new" "$2"
}
has()   { printf '%s\n' "$OUT" | grep -qF -- "$1"; }
lacks() { ! printf '%s\n' "$OUT" | grep -q 'MUST-FIX'; }
show()  { printf '%s\n' "$OUT" | sed 's/^/        /'; }

echo "-- A: the unmodified tree (negative control)"
check --base HEAD
[ "$RC" -eq 0 ] && ok "A: exit 0" || { bad "A: exit $RC"; show; }
has "CONTROLS: 0 must-fix" && lacks && ok "A: nothing flagged" || { bad "A: flagged an untouched tree"; show; }

echo "-- B: deleting or untagging the control"
del_func "$CTL" "$GOF"
check --base HEAD
[ "$RC" -eq 1 ] && ok "B: deletion exits 1" || { bad "B: deletion exit $RC"; show; }
has "MUST-FIX control-removed $KEY" && ok "B: the deletion is a must-fix naming $CTL" || { bad "B: deletion not named"; show; }
has "CONTROLS: 1 must-fix" && ok "B: exactly one must-fix" || { bad "B: wrong count"; show; }
reset_tree
line=$(grep -n "^func $CTL(" "$GOF" | cut -d: -f1)
sed "$((line - 1))d" "$GOF" > "$GOF.new" && mv "$GOF.new" "$GOF"
grep -q "^func $CTL(" "$GOF" && ! grep -q '^// muxcode:control$' "$GOF" || bad "B: fixture — untagging did not leave the func untagged"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-removed $KEY" && ok "B: untagging the control is a must-fix naming it" || { bad "B: untagging not flagged (exit $RC)"; show; }
reset_tree

echo "-- C: inverting the control's expected state"
in_func "$CTL" "$GOF" 's/s != GraphNodeRunning/s != GraphNodePending/'
grep -q 'if s != GraphNodePending {' "$GOF" || bad "C: fixture — the flip did not apply"
check --base HEAD
[ "$RC" -eq 1 ] && ok "C: inversion exits 1" || { bad "C: inversion exit $RC"; show; }
has "MUST-FIX control-changed $KEY" && ok "C: the inversion is a must-fix naming $CTL" || { bad "C: inversion not named"; show; }
has "- if s != GraphNodeRunning {" && has "+ if s != GraphNodePending {" && ok "C: the finding shows the old and new assertion" || { bad "C: assertion lines not shown"; show; }
reset_tree

echo "-- D: deletion with a tagged replacement"
del_func "$CTL" "$GOF"
printf '\n// muxcode:control\nfunc %sV2(t *testing.T) {\n\tif s := 1; s != 1 {\n\t\tt.Error("x")\n\t}\n}\n' "$CTL" >> "$GOF"
check --base HEAD
[ "$RC" -eq 0 ] && ok "D: a replaced control exits 0" || { bad "D: replaced exit $RC"; show; }
lacks && ok "D: no must-fix" || { bad "D: a replaced control was a must-fix"; show; }
has "REPLACED $KEY" && has "by ${KEY}V2" && ok "D: the finding names the replacement" || { bad "D: replacement not named"; show; }
reset_tree
del_func "$CTL" "$GOF"
printf 'package bus\n\nimport "testing"\n\n// muxcode:control\nfunc TestMovedControl(t *testing.T) {\n\tif 1 != 1 {\n\t\tt.Error("x")\n\t}\n}\n' > tools/muxcode/bus/moved_test.go
check --base HEAD
[ "$RC" -eq 0 ] && has "by tools/muxcode/bus/TestMovedControl" && ok "D: an untracked file's tagged control is a replacement" || { bad "D: untracked replacement not seen (exit $RC)"; show; }
reset_tree

del_func "$CTL" "$GOF"
sed '/^# --- 2\. Negative control: fresh/d' "$SHF" > "$SHF.new" && mv "$SHF.new" "$SHF"
printf '\n// muxcode:control\nfunc %sV2(t *testing.T) {\n\tif s := 1; s != 1 {\n\t\tt.Error("x")\n\t}\n}\n' "$CTL" >> "$GOF"
check --base HEAD
[ "$RC" -eq 1 ] && has "REPLACED $KEY" && has "MUST-FIX control-removed $SHF#2. Negative control: fresh" && has "CONTROLS: 1 must-fix" \
  && ok "D: one replacement excuses one removal — the other is still a must-fix" || { bad "D: replacements not paired one for one (exit $RC)"; show; }
reset_tree

echo "-- E: changes that are not a control's (negative controls)"
printf '\nfunc TestAddedPlain(t *testing.T) {\n\tif 1 != 1 {\n\t\tt.Error("x")\n\t}\n}\n' >> "$GOF"
check --base HEAD
[ "$RC" -eq 0 ] && lacks && ok "E: an added test raises nothing" || { bad "E: an added test flagged (exit $RC)"; show; }
reset_tree
del_func "$UNTAGGED" "$GOF"
grep -q "^func $UNTAGGED(" "$GOF" && bad "E: fixture — $UNTAGGED not deleted"
check --base HEAD
[ "$RC" -eq 0 ] && lacks && ok "E: a deleted untagged test raises nothing" || { bad "E: an untagged deletion flagged (exit $RC)"; show; }
reset_tree
in_func "$UNTAGGED" "$GOF" 's/s != GraphNodeRunning/s != GraphNodePending/'
check --base HEAD
[ "$RC" -eq 0 ] && lacks && ok "E: an edited untagged assertion raises nothing" || { bad "E: an untagged edit flagged (exit $RC)"; show; }
reset_tree
awk -v n="$CTL" '{print} $0 ~ "^func " n "\\(" {print "\tt.Helper()"}' "$GOF" > "$GOF.new" && mv "$GOF.new" "$GOF"
grep -A1 "^func $CTL(" "$GOF" | grep -q 't.Helper()' || bad "E: fixture — the setup line was not added"
check --base HEAD
[ "$RC" -eq 0 ] && lacks && ok "E: a non-assertion edit inside the control raises nothing" || { bad "E: a setup edit flagged (exit $RC)"; show; }
reset_tree

sed 's/assertHeld(t, s, "running")/assertHeld(t, s, "pending")/' "$HLP" > "$HLP.new" && mv "$HLP.new" "$HLP"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed tools/muxcode/bus/TestHelperControl" && has '+ assertHeld(t, s, "pending")' \
  && ok "C: an inverted assertion inside a helper call is a must-fix" || { bad "C: helper-call inversion missed (exit $RC)"; show; }
reset_tree

echo "-- F: a bash control section"
SKEY="$SHF#2. Negative control: fresh"
sed 's/ok "2: no gate"/ok "2: no gate at all"/' "$SHF" > "$SHF.new" && mv "$SHF.new" "$SHF"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $SKEY" && ok "F: a changed assertion in a control section is a must-fix naming it" || { bad "F: section change not flagged (exit $RC)"; show; }
reset_tree
sed '/^# --- 2\. Negative control: fresh/d' "$SHF" > "$SHF.new" && mv "$SHF.new" "$SHF"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-removed $SKEY" && ok "F: a removed control header is a must-fix naming it" || { bad "F: header removal not flagged (exit $RC)"; show; }
reset_tree
printf '\n# --- 9. Negative control: added later ---\nok "9: x" || fail "9: y"\n' >> "$SHF"
check --base HEAD
[ "$RC" -eq 0 ] && lacks && ok "F: an added control section raises nothing" || { bad "F: an added section flagged (exit $RC)"; show; }
reset_tree

echo "-- G: committed branch changes, default base"
git checkout -q -b feature
del_func "$CTL" "$GOF"
git commit -qam "drop the control" || bad "G: fixture commit failed"
check
[ "$RC" -eq 1 ] && has "MUST-FIX control-removed $KEY" && ok "G: a committed deletion is flagged against the merge-base with main" || { bad "G: committed deletion missed (exit $RC)"; show; }
git checkout -q main
check
[ "$RC" -eq 0 ] && lacks && ok "G: on main itself nothing is flagged" || { bad "G: main flagged (exit $RC)"; show; }

echo "-- H: usage errors"
check --bogus
[ "$RC" -eq 2 ] && ok "H: an unknown argument exits 2" || { bad "H: unknown argument exit $RC"; show; }
check --base no-such-rev
[ "$RC" -eq 2 ] && ok "H: an unresolvable base exits 2" || { bad "H: bad base exit $RC"; show; }
mkdir -p "$WORK/plain" && cd "$WORK/plain" || exit 1
check --base HEAD
[ "$RC" -eq 2 ] && ok "H: outside a repository exits 2" || { bad "H: outside a repo exit $RC"; show; }
cd "$SCR" || exit 1

echo "-- J: failures exit 2 and never print a clean result"
mkdir -p "$WORK/bin"
printf '#!/bin/bash\n[ -n "${FAKE_GIT_FAIL:-}" ] && [ "$1" = "$FAKE_GIT_FAIL" ] && { echo "fake git: $1 failed" >&2; exit 128; }\nexec %q "$@"\n' "$(command -v git)" > "$WORK/bin/git"
chmod +x "$WORK/bin/git"
# fails_closed <label> <git-subcommand> — the check exits 2 with no CONTROLS line.
fails_closed() {
  OUT=$(PATH="$WORK/bin:$PATH" FAKE_GIT_FAIL="$2" bash "$CHECK" --base HEAD 2>&1); RC=$?
  [ "$RC" -eq 2 ] && ! has "CONTROLS:" && ok "J: $1 exits 2, no clean result" || { bad "J: $1 exit $RC"; show; }
}
fails_closed "a failed git diff" diff
fails_closed "a failed git ls-files" ls-files
in_func "$CTL" "$GOF" 's/s != GraphNodeRunning/s != GraphNodePending/'
fails_closed "a failed git ls-tree on a changed file" ls-tree
fails_closed "a failed git show of a base file" show
if [ "$(id -u)" -ne 0 ]; then
  chmod 000 "$GOF"
  check --base HEAD
  chmod 644 "$GOF"
  [ "$RC" -eq 2 ] && ! has "CONTROLS:" && ok "J: an unreadable changed file exits 2" || { bad "J: unreadable file exit $RC"; show; }
else
  ok "J: unreadable-file case skipped under root (permissions are not enforced)"
fi
reset_tree
( bash "$CHECK" --base > "$WORK/lone.out" 2>&1 ) & pid=$!
for _ in $(seq 1 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
if kill -0 "$pid" 2>/dev/null; then
  kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; bad "J: a lone --base still running after 5s — the shift loop"
else
  wait "$pid"; RC=$?
  [ "$RC" -eq 2 ] && grep -q -- '--base needs a revision' "$WORK/lone.out" && ok "J: a lone --base exits 2 naming the missing revision" || { bad "J: lone --base exit $RC"; sed 's/^/        /' "$WORK/lone.out" | head -5; }
fi
check --base ""
[ "$RC" -eq 2 ] && ok "J: an empty --base exits 2" || { bad "J: empty --base exit $RC"; show; }

echo "-- K: script control forms and their extents"
# flips <from> <to> — replace one condition in the fixture script, run the check.
flips() { sed "s/$1/$2/" "$FIX" > "$FIX.new" && mv "$FIX.new" "$FIX"; check --base HEAD; }
flips '\[ 1 -eq 1 \]' '[ 1 -eq 0 ]'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#T: tagged section" && ok "K: a tag covers its section past the divider and banner below it" || { bad "K: tagged section change missed (exit $RC)"; show; }
reset_tree
flips '\[ 2 -eq 2 \]' '[ 2 -eq 0 ]'
[ "$RC" -eq 0 ] && lacks && ok "K: the next banner ends a tagged section (negative control)" || { bad "K: a plain section was flagged (exit $RC)"; show; }
reset_tree
flips '\[ 3 -eq 3 \]' '[ 3 -eq 0 ]'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#V: negative control — banner-named" && ok "K: an echo banner naming a negative control is a control" || { bad "K: banner control missed (exit $RC)"; show; }
reset_tree
flips '\[ 4 -eq 4 \]' '[ 4 -eq 0 ]'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#line: negative control: line four" && ok "K: a check line naming a negative control is a control, its continued condition included" || { bad "K: line control missed (exit $RC)"; show; }
reset_tree
flips '\[ 5 -eq 5 \]' '[ 5 -eq 0 ]'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#block: Negative control: a comment-led block" && ok "K: a comment naming a negative control opens a control block" || { bad "K: block control missed (exit $RC)"; show; }
reset_tree
flips '\[ 6 -eq 6 \]' '[ 6 -eq 0 ]'
[ "$RC" -eq 0 ] && lacks && ok "K: a blank line ends the block (negative control)" || { bad "K: code after the block flagged (exit $RC)"; show; }
reset_tree
flips '\[ 7 -eq 7 \]' '[ 7 -eq 0 ]'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#Z: mid-section span" && ok "K: a tag placed mid-section covers its span" || { bad "K: mid-section span missed (exit $RC)"; show; }
reset_tree
flips '\[ 8 -eq 8 \]' '[ 8 -eq 0 ]'
[ "$RC" -eq 0 ] && lacks && ok "K: muxcode:control-end closes the span (negative control)" || { bad "K: code after control-end flagged (exit $RC)"; show; }
reset_tree
flips 'bad "S: nine"' 'bad "S: nine, changed"'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#S: if/else order" && ok "K: a bad call is an assertion" || { bad "K: a changed bad call missed (exit $RC)"; show; }
reset_tree
sed -e 's/ok "S: nine"/@SWAP@/' -e 's/bad "S: nine"/ok "S: nine"/' -e 's/@SWAP@/bad "S: nine"/' "$FIX" > "$FIX.new" && mv "$FIX.new" "$FIX"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed $FIX#S: if/else order" && has "order or nesting differs" \
  && ok "K: swapping the then and else assertions is a must-fix" || { bad "K: a then/else swap missed (exit $RC)"; show; }
reset_tree
eval "$(sed -n '/^extract_controls() {/,/^}/p' "$CHECK")" # bash 3.2 cannot source <(...)
extract_controls sh "$FIX" < "$FIX" | grep -qi 'header mentions' \
  && bad "K: the file header was taken for a control" || ok "K: a header comment naming a negative control is not a control"

echo "-- L: Go structure — raw strings, branches, nesting, renames"
# hlp <sed-expr> — edit the Go helper fixture, run the check.
hlp() { sed "$1" "$HLP" > "$HLP.new" && mv "$HLP.new" "$HLP"; check --base HEAD; }
hlp 's/if want == "" {/if want != "" {/'
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed tools/muxcode/bus/TestRawControl" \
  && ok "L: an assertion after a raw string holding a \"}\" line is still the control's" || { bad "L: raw-string control truncated (exit $RC)"; show; }
reset_tree
hlp 's/if 1 != 1 {/if 1 == 1 {/'
[ "$RC" -eq 0 ] && lacks && ok "L: the control ends at its own closing brace — the next untagged test is not part (negative control)" || { bad "L: an untagged test after the control flagged (exit $RC)"; show; }
reset_tree
hlp 's/^if raw text {$/if other text {/'
[ "$RC" -eq 0 ] && lacks && ok "L: raw-string text is not an assertion (negative control)" || { bad "L: raw-string text flagged (exit $RC)"; show; }
reset_tree
awk '/else: not running/ {print "    } else {"} {print}' "$HLP" > "$HLP.new" && mv "$HLP.new" "$HLP"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed tools/muxcode/bus/TestElseControl" && ok "L: moving an assertion into a new else branch is a must-fix" || { bad "L: else-branch inversion missed (exit $RC)"; show; }
reset_tree
awk '/else: not running/ {h = $0; next} {print} h != "" && /^    }$/ {print h; h = ""}' "$HLP" > "$HLP.new" && mv "$HLP.new" "$HLP"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-changed tools/muxcode/bus/TestElseControl" && ok "L: moving an assertion out of its block is a must-fix" || { bad "L: block escape missed (exit $RC)"; show; }
reset_tree
REN=tools/muxcode/bus/renamed_control_test.go
git mv "$HLP" "$REN"
check --base HEAD
[ "$RC" -eq 0 ] && lacks && ok "L: a pure rename raises nothing (negative control)" || { bad "L: a pure rename flagged (exit $RC)"; show; }
del_func TestElseControl "$REN"
check --base HEAD
[ "$RC" -eq 1 ] && has "MUST-FIX control-removed tools/muxcode/bus/TestElseControl" && ok "L: a control dropped from a renamed file is a must-fix" || { bad "L: a control lost in a rename missed (exit $RC)"; show; }
reset_tree

echo "-- I: the real tree's controls are recognised"
n=$(extract_controls go "$GOF" < "$REPO/$GOF" | awk -F '\t' '$3 == "@present"' | wc -l | tr -d ' ')
[ "$n" -ge 1 ] && ok "I: $GOF carries $n tagged control(s)" || bad "I: no tagged control in $GOF"
: > "$WORK/inventory"
for f in "$REPO"/scripts/test-*.sh; do
  extract_controls sh "${f#"$REPO"/}" < "$f" | awk -F '\t' '$3 == "@present"' >> "$WORK/inventory"
done
n=$(wc -l < "$WORK/inventory" | tr -d ' ')
[ "$n" -ge 150 ] && ok "I: the integration scripts carry $n recognised controls" || bad "I: only $n controls recognised in scripts/test-*.sh"
dups=$(awk -F '\t' '$1 !~ /#line: / {print $1}' "$WORK/inventory" | sort | uniq -d)
[ -z "$dups" ] && ok "I: every control section and block key is unique" || { bad "I: duplicate control keys"; printf '        %s\n' "$dups"; }
unrecognised=$(cd "$REPO" && grep -li 'negative control' scripts/test-*.sh | sort | comm -23 - <(cut -f2 "$WORK/inventory" | sort -u) | tr '\n' ' ')
[ -z "$unrecognised" ] && ok "I: every script naming a negative control has one recognised" || bad "I: no recognised control in: $unrecognised"

echo
echo "=== Summary: $pass passed, $fail failed (floor $FLOOR) ==="
if [ "$fail" -ne 0 ]; then
  exit 1
fi
if [ "$pass" -lt "$FLOOR" ]; then
  echo "  FAIL  only $pass checks passed — below the coverage floor of $FLOOR"
  exit 1
fi
exit 0
