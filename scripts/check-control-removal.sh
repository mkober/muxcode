#!/usr/bin/env bash
# check-control-removal.sh — flag a removed or weakened control test in a diff (MUX-244).
#
# A control test proves the other tests can fail; delete it or flip its
# assertion and the suite stays green on code that does nothing. This check
# compares every control in the diff's base against the working tree and
# reports, by name:
#
#   MUST-FIX control-removed  a control the base has and the tree does not
#                             (deleted, renamed, or its tag dropped)
#   MUST-FIX control-changed  a control whose assertion lines differ
#   REPLACED                  a removed control the diff adds a new control for,
#                             one for one (same file preferred) — named, not a
#                             must-fix; a removal left unpaired is a must-fix
#
# What counts as a control:
#
#   Go     a `func Test…` whose doc comment carries a `// muxcode:control` line
#   bash   in a `scripts/test-*.sh`:
#          - a section opened by `# muxcode:control <label>` (it spans the
#            divider and banner lines right below it), or by a divider
#            (`# ──`, `# ---`, `# ===`) or an `echo`/`printf` banner
#            (`"-- …"`, `"== …"`) naming a "negative control"; a section runs
#            to the next divider, banner or tag, or to a `# muxcode:control-end`
#            line, which closes a tag placed mid-section
#          - a check line naming a "negative control" (backslash continuations
#            joined), keyed by its quoted message
#          - a block opened by a comment naming a "negative control" after the
#            file header, running to the next blank line after code
#
# Assertion lines: Go `if` conditions, `else` branches, t.Error/Fatal/Fail/Skip
# calls and assert/require/expect/check/must<Name>( helper calls (a call's
# first line), each with its brace depth; bash `if`/`elif`/`else`/`fi`/`[`/`[[`
# lines, `grep -q`, and ok/bad/fail/pass/check/assert/expect calls. They are
# compared in order, so moving an assertion into another branch or out of its
# block is a change. A Go control ends at its own closing brace, found by a
# scan that skips strings, rune literals, raw strings and comments. Changes
# elsewhere in a control (setup, comments) are not flagged.
#
# Paths are diffed with rename detection off, so a control lost in a renamed
# file is reported under its old path.
#
# The diff is the base (default: merge-base of HEAD and main, else
# origin/main) against the working tree, untracked files included. Read-only:
# runs git, writes only under a private temp dir.
#
# Usage: check-control-removal.sh [--base <rev>]
# Exit:  0 no must-fix, 1 at least one must-fix, 2 usage, git or read error —
#        a failure never prints a clean CONTROLS line.

set -uo pipefail

die() { echo "check-control-removal: $*" >&2; exit 2; }

BASE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --base) [ $# -ge 2 ] && [ -n "$2" ] || die "--base needs a revision"; BASE="$2"; shift 2 ;;
    -h|--help) awk 'NR > 1 { if (/^set -uo/) exit; print }' "$0"; exit 0 ;;
    *) echo "check-control-removal: unknown argument: $1" >&2; exit 2 ;;
  esac
done

if ! git rev-parse --show-toplevel >/dev/null 2>&1; then
  echo "check-control-removal: not inside a git repository" >&2
  exit 2
fi
cd "$(git rev-parse --show-toplevel)" || exit 2

if [ -z "$BASE" ]; then
  for ref in main origin/main; do
    BASE=$(git merge-base HEAD "$ref" 2>/dev/null) && [ -n "$BASE" ] && break
    BASE=""
  done
fi
if [ -z "$BASE" ] || ! git rev-parse --verify --quiet "$BASE^{commit}" >/dev/null; then
  echo "check-control-removal: cannot resolve a base (pass --base <rev>)" >&2
  exit 2
fi

TMP=$(mktemp -d "${TMPDIR:-/tmp}/control-check.XXXXXX") || exit 2
trap 'rm -rf "$TMP"' EXIT

# extract_controls <mode> <path-label> — read a file on stdin, print one
# record per control: KEY<TAB>FILE<TAB>@present, then KEY<TAB>FILE<TAB><line>
# for each normalized assertion line.
extract_controls() {
  awk -v mode="$1" -v file="$2" '
    function norm(s) { gsub(/[ \t]+/, " ", s); sub(/^ /, "", s); sub(/ $/, "", s); return s }
    function divider(s) { return s ~ /^# *(---|===)/ || index(s, "# ──") == 1 || index(s, "#──") == 1 }
    function banner(s) { return s ~ /^(echo|printf)( --)? *["\047](--|==|──)/ }
    function word(s, w) { return s ~ ("(^|[^A-Za-z0-9_])" w "([^A-Za-z0-9_]|$)") }
    function emit(line) { emitk(key, line) }
    function emitk(k, line) { printf "%s\t%s\t%s\n", k, file, line }
    function scan(s,   i, n, c, q) {
      n = length(s)
      for (i = 1; i <= n; i++) {
        c = substr(s, i, 1)
        if (inraw) { if (c == "`") inraw = 0; continue }
        if (inblk) { if (c == "*" && substr(s, i + 1, 1) == "/") { inblk = 0; i++ }; continue }
        if (c == "/" && substr(s, i + 1, 1) == "/") return
        if (c == "/" && substr(s, i + 1, 1) == "*") { inblk = 1; i++; continue }
        if (c == "`") { inraw = 1; continue }
        if (c == "\"" || c == "\047") {
          q = c
          for (i++; i <= n; i++) { c = substr(s, i, 1); if (c == "\\") i++; else if (c == q) break }
          continue
        }
        if (c == "{") depth++
        else if (c == "}") depth--
      }
    }
    BEGIN { dir = file; sub(/\/[^\/]*$/, "", dir); if (dir == file) dir = "." }
    mode == "go" {
      instr = inraw || inblk; d = depth; scan($0)
      if (instr) { if (key != "" && depth <= 0) key = ""; next }
      if (key != "" && $0 ~ /^func /) key = ""
      if (key != "") {
        if ($0 ~ /^[ \t]*(} else )?if / || $0 ~ /^[ \t]*}?[ \t]*else[ \t]*{/ ||
            $0 ~ /t\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow|Skip|Skipf)\(/ ||
            $0 ~ /(^|[^A-Za-z0-9_.])(assert|require|expect|check|must)[A-Z][A-Za-z0-9_]*\(/) emit(norm($0) " [depth " d "]")
        if (depth <= 0) key = ""
        next
      }
      if ($0 ~ /^\/\//) { if ($0 ~ /^\/\/[ \t]*muxcode:control([ \t]|$)/) tagged = 1; next }
      if (tagged && match($0, /^func Test[A-Za-z0-9_]*\(/)) {
        key = dir "/" substr($0, 6, RLENGTH - 6); emit("@present")
        depth = 0; inraw = 0; inblk = 0; scan($0)
        if (depth <= 0) key = ""
      }
      tagged = 0; next
    }
    mode == "sh" {
      if ($0 ~ /^#[ \t]*muxcode:control-end[ \t]*$/) { key = ""; bkey = ""; opening = 0; next }
      if ($0 ~ /^#[ \t]*muxcode:control([ \t]|$)/) {
        label = $0; sub(/^#[ \t]*muxcode:control[ \t]*/, "", label)
        key = file "#" (label == "" ? "control@" NR : norm(label)); emit("@present"); opening = 1; bkey = ""; next
      }
      if (divider($0) || banner($0)) {
        bkey = ""
        if (opening) next
        key = ""
        if (tolower($0) ~ /negative control/) {
          label = $0
          if (banner(label)) { sub(/^(echo|printf)( --)? *["\047]/, "", label); sub(/["\047][^"\047]*$/, "", label) }
          else sub(/^#[ \t]*/, "", label)
          gsub(/─/, "", label); gsub(/^[-= ]+|[-= ]+$/, "", label)
          key = file "#" norm(label); emit("@present"); opening = 1
        }
        next
      }
      if ($0 ~ /^[ \t]*#/) {
        if (code && bkey == "" && tolower($0) ~ /negative control/) {
          label = $0; sub(/^[ \t]*#[ \t]*/, "", label); bkey = file "#block: " norm(label); bcode = 0; emitk(bkey, "@present")
        }
        next
      }
      if ($0 ~ /^[ \t]*$/) { if (bcode) bkey = ""; next }
      if ($0 ~ /\\$/) { cont = cont substr($0, 1, length($0) - 1) " "; next }
      line = norm(cont $0); cont = ""; code = 1; opening = 0
      if (bkey != "") bcode = 1
      if (line ~ /^(if|elif|while) / || line ~ /^(else|fi)([ ;]|$)/ || line ~ /\[\[? / || line ~ /grep -q/ ||
          word(line, "(ok|bad|fail|pass|check|assert[a-z_]*|expect[a-z_]*)")) {
        if (key != "") emit(line)
        if (bkey != "") emitk(bkey, line)
      }
      if (tolower(line) ~ /negative control/) {
        lkey = line
        if (match(line, /"[^"]*[Nn]egative control[^"]*"/)) lkey = substr(line, RSTART + 1, RLENGTH - 2)
        emitk(file "#line: " lkey, "@present"); emitk(file "#line: " lkey, line)
      }
    }
  '
}

git diff --name-only --no-renames "$BASE" -- > "$TMP/changed" || die "git diff against $BASE failed"
git ls-files --others --exclude-standard >> "$TMP/changed" || die "git ls-files failed"
sort -u "$TMP/changed" > "$TMP/sorted" || die "sorting the changed files failed"
grep -E '(_test\.go|(^|/)scripts/test-[^/]*\.sh)$' "$TMP/sorted" > "$TMP/files"
[ $? -le 1 ] || die "filtering the changed files failed"

: > "$TMP/old"; : > "$TMP/new"
while IFS= read -r f; do
  case "$f" in *.go) mode=go ;; *) mode=sh ;; esac
  entry=$(git ls-tree "$BASE" -- "$f") || die "git ls-tree $BASE $f failed"
  if [ -n "$entry" ]; then
    git show "$BASE:$f" > "$TMP/blob" || die "git show $BASE:$f failed"
    extract_controls "$mode" "$f" < "$TMP/blob" >> "$TMP/old" || die "reading $BASE:$f failed"
  fi
  if [ -e "$f" ] || [ -L "$f" ]; then
    [ -f "$f" ] && [ -r "$f" ] || die "$f exists but is not a readable file"
    extract_controls "$mode" "$f" < "$f" >> "$TMP/new" || die "reading $f failed"
  fi
done < "$TMP/files"

awk -F '\t' '
  function count(arr, p) { return (p in arr) ? arr[p] : 0 }
  FILENAME == ARGV[1] { okey[$1] = $2; oc[$1 SUBSEP $3]++; if ($3 != "@present") os[$1, ++on[$1]] = $3; next }
  { nkey[$1] = $2; nc[$1 SUBSEP $3]++; if ($3 != "@present") ns[$1, ++nn[$1]] = $3 }
  END {
    for (k in nkey) if (!(k in okey)) added[k] = nkey[k]
    for (k in okey) if (!(k in nkey)) removed[k] = okey[k]
    for (k in removed) for (a in added) if (!(a in used) && added[a] == removed[k]) { repl[k] = a; used[a] = 1; break }
    for (k in removed) if (!(k in repl)) for (a in added) if (!(a in used)) { repl[k] = a; used[a] = 1; break }
    for (k in okey) {
      if (k in removed) {
        if (k in repl) printf "REPLACED %s (%s) by %s\n", k, okey[k], repl[k]
        else { printf "MUST-FIX control-removed %s (%s): deleted, renamed or untagged with no replacement control in the diff\n", k, okey[k]; must++ }
        continue
      }
      diff = ""
      for (p in oc) { split(p, kp, SUBSEP); if (kp[1] == k && count(oc, p) > count(nc, p)) diff = diff "\n    - " kp[2] }
      for (p in nc) { split(p, kp, SUBSEP); if (kp[1] == k && count(nc, p) > count(oc, p)) diff = diff "\n    + " kp[2] }
      if (diff != "") { printf "MUST-FIX control-changed %s (%s): assertion lines differ%s\n", k, nkey[k], diff; must++; continue }
      for (i = 1; i <= count(on, k); i++) if (os[k, i] != ns[k, i]) {
        printf "MUST-FIX control-changed %s (%s): assertion order or nesting differs at assertion %d\n    - %s\n    + %s\n", k, nkey[k], i, os[k, i], ns[k, i]
        must++; break
      }
    }
    printf "CONTROLS: %d must-fix\n", must + 0
    exit (must > 0)
  }
' "$TMP/old" "$TMP/new"
