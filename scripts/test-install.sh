#!/usr/bin/env bash
# Integration test for install.sh.
#
# Runs the installer against a throwaway HOME so nothing on the real machine is
# touched, and asserts the properties that matter for a first-time install on a
# clean box: the script survives a non-TTY run, the version gate rejects
# too-old tools, a full install produces a working binary idempotently, and a
# `claude` that only a shell can run (npm's placeholder) is repaired or refused.
set -uo pipefail

REPO_DIR="$(cd "$(dirname "$0")/.." && pwd)"
INSTALL="$REPO_DIR/install.sh"

pass=0; fail=0
ok()   { echo "  PASS  $*"; pass=$((pass + 1)); }
bad()  { echo "  FAIL  $*"; fail=$((fail + 1)); }
check() { if [ "$1" = "$2" ]; then ok "$3"; else bad "$3 (want '$2', got '$1')"; fi; }

echo "=== install.sh integration test ==="

# --- 1. Syntax -------------------------------------------------------------
bash -n "$INSTALL" 2>/dev/null && ok "syntax valid" || bad "syntax error"

# --- 2. CLI contract -------------------------------------------------------
bash "$INSTALL" --help >/dev/null 2>&1
check "$?" "0" "--help exits 0"

bash "$INSTALL" --bogus >/dev/null 2>&1
check "$?" "1" "unknown flag exits 1"

bash "$INSTALL" --help 2>/dev/null | grep -q -- "--yes" \
  && ok "--help documents --yes" || bad "--help missing --yes"

# Throwaway HOME for the output-probing sections. Kept separate from section
# 5's sandbox so that one still exercises a true first-time install.
PROBE_HOME="$(mktemp -d)"
PROBE_PATH="$(echo "$PATH" | tr ':' '\n' | grep -v "^$HOME/.local/bin$" | paste -sd: -)"

# probe_install [path-prefix] — run the installer purely to capture its output.
# The `head` truncation upstream still keeps this fast; the sandbox is what
# makes it safe.
probe_install() {
  env -i \
    HOME="$PROBE_HOME" \
    PATH="${1:+$1:}$PROBE_PATH" \
    TERM="${TERM:-xterm}" \
    SHELL=/bin/bash \
    LC_ALL=C \
    MUXCODE_SKIP_DAEMON_UPGRADE=1 \
    MUXCODE_LIFECYCLE_LOG_DIR="$PROBE_HOME/lifecycle-logs" \
    bash "$INSTALL" --no-deps </dev/null 2>&1
}

# --- 3. Non-TTY must not abort at the first prompt --------------------------
# Regression: `read` returns non-zero at EOF, which under `set -e` killed piped
# installs silently. The installer must detect the non-TTY and use defaults.
out="$(probe_install | head -40)"
echo "$out" | grep -q "non-interactive" \
  && ok "non-TTY detected, defaults used" \
  || bad "non-TTY not detected"

echo "$out" | grep -q "Prerequisites" \
  && ok "reached prerequisite step without aborting" \
  || bad "aborted before prerequisite step"

# --- 4. Version gate --------------------------------------------------------
# Stub a tmux below the 3.3 popup floor; the installer must flag it rather than
# passing it through to fail at runtime on display-popup.
stub="$(mktemp -d)"
printf '#!/bin/sh\necho "tmux 3.1b"\n' > "$stub/tmux"; chmod +x "$stub/tmux"
gate="$(probe_install "$stub" | head -40)"
echo "$gate" | grep -q "need >= 3.3" \
  && ok "version gate flags tmux 3.1 as too old" \
  || bad "version gate missed old tmux"
rm -rf "$stub" "$PROBE_HOME"

# --- 5. Full sandboxed install ---------------------------------------------
# A throwaway HOME isolates every write (~/.local/bin, ~/.config/muxcode,
# ~/.tmux.conf, ~/.claude). The real ~/.local/bin is stripped from PATH so
# build.sh cannot find an installed muxcode and skips upgrade-daemons, which
# would otherwise restart the daemons of live sessions.
SANDBOX="$(mktemp -d)"
CLEAN_PATH="$(echo "$PATH" | tr ':' '\n' | grep -v "^$HOME/.local/bin$" | paste -sd: -)"

run_install() {
  # MUXCODE_SKIP_DAEMON_UPGRADE is mandatory, not tidiness: build.sh otherwise
  # runs `muxcode upgrade-daemons`, which repoints the live session's daemons at
  # this sandbox's binary — and that binary is deleted when the test finishes.
  # MUXCODE_LIFECYCLE_LOG_DIR keeps timestamped logs out of the sandbox config
  # dir so the idempotency manifest compares installed artifacts only.
  env -i \
    HOME="$SANDBOX" \
    PATH="$CLEAN_PATH" \
    TERM="${TERM:-xterm}" \
    SHELL=/bin/bash \
    LC_ALL=C \
    MUXCODE_SKIP_DAEMON_UPGRADE=1 \
    MUXCODE_LIFECYCLE_LOG_DIR="$SANDBOX/lifecycle-logs" \
    bash "$INSTALL" --yes --no-deps >"$SANDBOX/install-$1.log" 2>&1
}

run_install 1
rc=$?
check "$rc" "0" "sandboxed install exits 0"

if [ -x "$SANDBOX/.local/bin/muxcode" ]; then
  ok "binary installed to sandbox"
else
  bad "binary missing from sandbox"
  echo "  --- tail of install log ---"
  tail -20 "$SANDBOX/install-1.log" | sed 's/^/    /'
fi

for f in .config/muxcode/agents .config/muxcode/skills .config/muxcode/tmux.conf \
         .config/muxcode/nvim/init.lua .config/muxcode/config .tmux.conf; do
  [ -e "$SANDBOX/$f" ] && ok "installed: $f" || bad "missing: $f"
done

grep -q "muxcode/tmux.conf" "$SANDBOX/.tmux.conf" 2>/dev/null \
  && ok ".tmux.conf sources muxcode config" || bad ".tmux.conf not wired up"

# The installed binary must actually run. A bare `muxcode` opens the project
# picker, so probe with the read-only `version` subcommand instead.
"$SANDBOX/.local/bin/muxcode" version >/dev/null 2>&1
check "$?" "0" "installed binary runs (version)"

grep -q "Installation complete" "$SANDBOX/install-1.log" \
  && ok "reported success" || bad "did not report success"

# --- 6. Idempotency ---------------------------------------------------------
# Per-file manifests, not one rolled-up hash: when this fails, the useful
# information is *which* file moved, not that something did.
manifest() {
  find "$SANDBOX/.config/muxcode" -type f \
       -not -path '*/logs/*' -not -path '*/memory/*' 2>/dev/null | sort | while read -r f; do
    printf '%s  %s\n' "$(shasum "$f" 2>/dev/null | cut -d' ' -f1)" "${f#"$SANDBOX/"}"
  done
}
manifest > "$SANDBOX/manifest-1"
run_install 2
rc2=$?
manifest > "$SANDBOX/manifest-2"
check "$rc2" "0" "second install exits 0"

if diff -q "$SANDBOX/manifest-1" "$SANDBOX/manifest-2" >/dev/null 2>&1; then
  ok "second install is idempotent"
else
  bad "second install is not idempotent — files that changed:"
  diff "$SANDBOX/manifest-1" "$SANDBOX/manifest-2" | grep -E '^[<>]' | sed 's/^/      /'
  # Show the actual content delta for the first changed file, re-deriving it by
  # rerunning nothing: the file on disk is the post-run-2 state.
  first="$(diff "$SANDBOX/manifest-1" "$SANDBOX/manifest-2" | grep -E '^>' | head -1 | awk '{print $3}')"
  if [ -n "$first" ] && [ -f "$SANDBOX/$first" ]; then
    echo "      --- tail of $first after run 2 ---"
    tail -12 "$SANDBOX/$first" | sed 's/^/        /'
  fi
fi

# A re-run must not duplicate the tmux source line.
n="$(grep -c "muxcode/tmux.conf" "$SANDBOX/.tmux.conf" 2>/dev/null || true)"
check "${n:-0}" "1" "tmux source line not duplicated"

# Regression guard: the sandbox must never end up owning a live daemon.
if ps -eo args 2>/dev/null | grep -v grep | grep -q "$SANDBOX"; then
  bad "a running process references the sandbox — daemon upgrade leaked out"
  ps -eo pid,args | grep -v grep | grep "$SANDBOX" | sed 's/^/      /'
else
  ok "no live process references the sandbox"
fi

rm -rf "$SANDBOX"

# --- 7. Every missing provider is offered -----------------------------------
# Sources the real step-2 provider block with stubs at its boundary (ask, row,
# install_provider), so this asserts the shipped lines rather than a copy of
# them. Regression: the gating used to offer OpenCode only when Claude was
# absent and Codex only when both were absent, so the common machine — Claude
# and OpenCode already present — printed "codex not found" and never asked.

helpers_from=$(grep -n '^provider_label()' "$INSTALL" | cut -d: -f1)
helpers_to=$(( $(grep -n '^# install_provider <key>' "$INSTALL" | cut -d: -f1) - 1 ))
# Starts at the use_* initialisation, not at the Claude comment, so the
# extracted region is self-contained under set -u.
body_from=$(grep -n '^use_claude=false' "$INSTALL" | cut -d: -f1)
body_to=$(( $(grep -n '^if ! \$use_claude && ! \$use_opencode && ! \$use_codex && ! \$use_agy && ! \$use_gemini; then' "$INSTALL" | cut -d: -f1) - 1 ))

PROV_DIR="$(mktemp -d)"
mkdir -p "$PROV_DIR/home"
sed -n "${helpers_from},${helpers_to}p" "$INSTALL" > "$PROV_DIR/helpers.sh"
sed -n "${body_from},${body_to}p"       "$INSTALL" > "$PROV_DIR/body.sh"

# Absolute path: the PATH override below is a command prefix, so it governs the
# lookup of the interpreter too — a bare "bash" there is not found at all.
PROV_BASH="$(command -v bash)"

# offers_when <installed-provider>... — echoes the providers the block offers to
# install, sorted, given exactly those already present on PATH. Child stderr is
# left attached so a broken harness is loud instead of silently returning "".
offers_when() {
  local stub="$PROV_DIR/bin" p
  rm -rf "$stub"; mkdir -p "$stub"
  for p in "$@"; do
    printf '#!/bin/sh\necho 1.0.0\n' > "$stub/$p"; chmod +x "$stub/$p"
  done
  PATH="$stub" HOME="$PROV_DIR/home" PROV_DIR="$PROV_DIR" "$PROV_BASH" -c '
    set -u
    C_OK=; C_DIM=; C_WARN=; C_KEY=; NC=
    row() { :; }; note() { :; }; ok() { :; }; warn() { :; }
    version_of() { printf "%s" "${1:-}"; }
    version_ge() { return 0; }
    install_provider() { return 0; }
    ask() {
      case "$1" in
        Install*Claude*)   echo "OFFER claude" ;;
        Install*OpenCode*) echo "OFFER opencode" ;;
        Install*Codex*)    echo "OFFER codex" ;;
        Install*Antigravity*) echo "OFFER agy" ;;
        Install*Gemini*)   echo "OFFER gemini" ;;
      esac
      return 1
    }
    . "$PROV_DIR/helpers.sh"
    . "$PROV_DIR/body.sh"
  ' | awk '/^OFFER /{print $2}' | sort | tr '\n' ' ' | sed 's/ *$//'
}

check "$(offers_when claude opencode agy gemini)" "codex" \
  "codex offered when claude+opencode+agy+gemini already present"
check "$(offers_when claude agy gemini)" "codex opencode" \
  "opencode+codex offered when claude+agy+gemini present"
check "$(offers_when claude opencode codex)" "agy gemini" \
  "agy+gemini offered when the other three are present"
check "$(offers_when)" "agy claude codex gemini opencode" \
  "all five offered on a bare machine"
check "$(offers_when claude opencode codex agy gemini)" "" \
  "nothing offered when all five present"

# installs_unattended — echoes the providers an unattended (-y) run installs on
# a bare machine, sorted, through the installer's real ask(). Codex must be
# among them: roleDefaultCLI sends build/test/watch/review/analyze/research to
# it. OpenCode is the negative control — no default role uses it.
ask_from=$(grep -n '^ask() {' "$INSTALL" | cut -d: -f1)
ask_to=$(awk -v s="$ask_from" 'NR > s && /^}/ { print NR; exit }' "$INSTALL")
sed -n "${ask_from},${ask_to}p" "$INSTALL" > "$PROV_DIR/ask.sh"

installs_unattended() {
  local stub="$PROV_DIR/bin"
  rm -rf "$stub"; mkdir -p "$stub"
  PATH="$stub" HOME="$PROV_DIR/home" PROV_DIR="$PROV_DIR" "$PROV_BASH" -c '
    set -u
    C_OK=; C_DIM=; C_WARN=; C_KEY=; NC=; INTERACTIVE=false
    row() { :; }; note() { :; }; ok() { :; }; warn() { :; }
    version_of() { printf "%s" "${1:-}"; }
    version_ge() { return 0; }
    install_provider() { echo "INSTALL $1"; }
    . "$PROV_DIR/ask.sh"
    . "$PROV_DIR/helpers.sh"
    . "$PROV_DIR/body.sh"
  ' | awk '/^INSTALL /{print $2}' | sort | tr '\n' ' ' | sed 's/ *$//'
}

check "$(installs_unattended)" "claude codex" \
  "unattended run installs claude+codex (default roles need codex), not opencode, agy or gemini"

rm -rf "$PROV_DIR"

# --- 8. Claude Code must be exec-able, not just shell-runnable ---------------
# Sources the real claude helpers and install_provider with fake npm/node at
# the boundary, under set -euo pipefail. Regression: npm 12 blocks install
# scripts, so Claude Code's postinstall never swapped its shebang-less
# placeholder for the native binary; a shell ran it, but every agent launch
# failed with "exec claude: exec format error".

cl_from=$(grep -n '^CLAUDE_NPM_PKG=' "$INSTALL" | cut -d: -f1)
cl_to=$(( $(grep -n '^# install_provider <key>' "$INSTALL" | cut -d: -f1) - 1 ))
ip_from=$(grep -n '^install_provider() {' "$INSTALL" | cut -d: -f1)
ip_to=$(awk -v s="$ip_from" 'NR > s && /^}/ { print NR; exit }' "$INSTALL")

CL_DIR="$(mktemp -d)"
{ sed -n "${cl_from},${cl_to}p" "$INSTALL"; sed -n "${ip_from},${ip_to}p" "$INSTALL"; } > "$CL_DIR/helpers.sh"

CL_ROOT="$CL_DIR/lib/node_modules"
CL_EXE="$CL_ROOT/@anthropic-ai/claude-code/bin/claude.exe"
mkdir -p "$CL_DIR/bin" "$(dirname "$CL_EXE")"
touch "$CL_ROOT/@anthropic-ai/claude-code/install.cjs"

cat > "$CL_DIR/bin/npm" <<'EOF'
#!/bin/sh
echo "npm $*" >> "$CL_LOG"
case "$1" in
  --version) echo "${FAKE_NPM_VERSION:-12.0.2}" ;;
  root)      echo "$CL_ROOT" ;;
  config)    if [ "$2" = get ]; then [ "$FAKE_ALLOW" = FAIL ] && exit 1; echo "$FAKE_ALLOW"; fi ;;
esac
exit 0
EOF
cat > "$CL_DIR/bin/node" <<'EOF'
#!/bin/sh
echo "node $*" >> "$CL_LOG"
[ "$FAKE_REPAIR" = 1 ] && printf '\317\372\355\376rest' > "$CL_EXE"
exit 0
EOF
chmod +x "$CL_DIR/bin/npm" "$CL_DIR/bin/node"

PLACEHOLDER='echo "native binary not installed"'

# claude_case <exe-content|-> <npm-link:1|0> <snippet> — runs <snippet> against
# a claude on PATH whose file holds <exe-content> ("-" for Mach-O magic), linked
# from npm's package or copied in place. Prints the snippet's stdout plus a
# trailing "use_claude=..." line; CL_LOG collects fake npm/node calls.
claude_case() {
  if [ "$1" = - ]; then printf '\317\372\355\376rest' > "$CL_EXE"; else printf '%s\n' "$1" > "$CL_EXE"; fi
  rm -f "$CL_DIR/bin/claude"
  if [ "$2" = 1 ]; then ln -s "$CL_EXE" "$CL_DIR/bin/claude"; else cp "$CL_EXE" "$CL_DIR/bin/claude"; fi
  : > "$CL_DIR/log"
  PATH="$CL_DIR/bin:/usr/bin:/bin" HOME="$CL_DIR" CL_LOG="$CL_DIR/log" CL_ROOT="$CL_ROOT" CL_EXE="$CL_EXE" \
    FAKE_ALLOW="${FAKE_ALLOW-}" FAKE_REPAIR="${FAKE_REPAIR:-0}" FAKE_NPM_VERSION="${FAKE_NPM_VERSION:-12.0.2}" \
    CL_HELPERS="$CL_DIR/helpers.sh" "$PROV_BASH" -c '
      set -euo pipefail
      INSTALL_LOG=/dev/null; use_claude=true
      ok() { :; }; warn() { :; }; note() { :; }; info() { :; }
      ask() { return 0; }
      run_spinner() { shift; "$@"; }
      run_logged()  { shift; "$@"; }
      brew() { return 1; }
      . "$CL_HELPERS"
      '"$3"'
      echo "use_claude=$use_claude"
    '
}

fx="$CL_DIR/fx"; mkdir -p "$fx"
printf '%s\n' "$PLACEHOLDER" > "$fx/placeholder"; : > "$fx/empty"
printf '#!/bin/sh\n' > "$fx/script"; printf '\177ELFrest' > "$fx/elf"; printf '\312\376\272\276' > "$fx/fat"
exec_verdicts=$(PATH= "$PROV_BASH" -c '
  set -euo pipefail
  . "'"$CL_DIR"'/helpers.sh"
  for f in placeholder empty script elf fat missing; do
    exec_ok "'"$fx"'/$f" && printf "%s=ok " "$f" || printf "%s=no " "$f"
  done
')
check "$exec_verdicts" "placeholder=no empty=no script=ok elf=ok fat=ok missing=no " \
  "exec_ok: rejects placeholder/empty/missing, accepts #!/ELF/Mach-O fat — builtins only, empty PATH"

check "$(claude_case - 1 'claude_from_npm "$(command -v claude)" && echo npm || echo other' | head -1)" "npm" \
  "claude_from_npm: npm link into the package is npm-owned"
check "$(claude_case - 0 'claude_from_npm "$(command -v claude)" && echo npm || echo other' | head -1)" "other" \
  "claude_from_npm: a copied binary in the same bin dir is not"

FAKE_ALLOW="@anthropic-ai/claude-code"
out=$(FAKE_REPAIR=1 claude_case "$PLACEHOLDER" 1 'verify_claude || true')
check "$out" "use_claude=true" "verify_claude: npm placeholder repaired via install.cjs → claude kept"
grep -q '^node .*claude-code/install.cjs$' "$CL_DIR/log" && ok "repair ran the package's install.cjs" \
  || bad "repair did not run install.cjs ($(tr '\n' ';' < "$CL_DIR/log"))"

out=$(FAKE_REPAIR=0 claude_case "$PLACEHOLDER" 1 'verify_claude || true')
check "$out" "use_claude=false" "verify_claude: repair that leaves the placeholder → claude dropped"

out=$(FAKE_REPAIR=1 claude_case "$PLACEHOLDER" 0 'verify_claude || true')
check "$out" "use_claude=false" "verify_claude: non-npm placeholder → dropped, npm repair not attempted"
grep -q '^node ' "$CL_DIR/log" && bad "node ran for a non-npm claude" || ok "no npm repair on a non-npm claude"

out=$(claude_case - 1 'verify_claude || true')
check "$out" "use_claude=true" "verify_claude: healthy npm binary → kept (negative control)"
grep -q '^node ' "$CL_DIR/log" && bad "repair ran on a healthy binary" || ok "no repair on a healthy binary"

out=$(FAKE_REPAIR=0 claude_case "$PLACEHOLDER" 1 'use_claude=false; install_provider claude && echo rc=0 || echo rc=1')
check "$out" "$(printf 'rc=1\nuse_claude=false')" \
  "install_provider claude: successful npm install that leaves the placeholder is a failure"
grep -q '^npm install -g --allow-scripts=@anthropic-ai/claude-code @anthropic-ai/claude-code$' "$CL_DIR/log" \
  && ok "npm 12 install passes --allow-scripts" || bad "npm 12 install missing --allow-scripts ($(tr '\n' ';' < "$CL_DIR/log"))"

out=$(FAKE_NPM_VERSION=10.9.0 claude_case - 1 'use_claude=false; install_provider claude && echo rc=0 || echo rc=1')
check "$out" "$(printf 'rc=0\nuse_claude=true')" "install_provider claude: healthy install on npm 10 succeeds"
grep -q '^npm install -g @anthropic-ai/claude-code$' "$CL_DIR/log" \
  && ok "npm 10 install omits --allow-scripts" || bad "npm 10 install got --allow-scripts ($(tr '\n' ';' < "$CL_DIR/log"))"

# allow_sets <allow-value|FAIL> [npm-version] — echoes the allow-scripts value
# written, or "none".
allow_sets() {
  FAKE_ALLOW="$1" FAKE_NPM_VERSION="${2:-12.0.2}" claude_case - 1 'allow_claude_scripts' >/dev/null
  sed -n 's/^npm config set allow-scripts=\(.*\) --location=user$/\1/p' "$CL_DIR/log" | grep . || echo none
}
check "$(allow_sets "")" "@anthropic-ai/claude-code" "allow-scripts: empty list gets claude-code"
check "$(allow_sets "undefined")" "@anthropic-ai/claude-code" "allow-scripts: unset list gets claude-code"
check "$(allow_sets "esbuild,sharp")" "esbuild,sharp,@anthropic-ai/claude-code" "allow-scripts: existing entries kept, claude-code appended"
check "$(allow_sets "esbuild,@anthropic-ai/claude-code")" "none" "allow-scripts: already allowed → no write"
check "$(allow_sets FAIL)" "none" "allow-scripts: unreadable list → no write"
check "$(allow_sets "" 11.6.0)" "none" "allow-scripts: npm < 12 → no write"

rm -rf "$CL_DIR"

# --- 9. Claude hooks on a fresh install survive a broken ~/.claude link -------
# Sources the real Claude-hooks block under set -euo pipefail. Regression: with
# no settings file the block ran mkdir -p and cp itself, and a dangling
# ~/.claude (a dotfiles link whose target was removed) failed either one with a
# bare "No such file", ending the install before the config and Verify steps.

hk_from=$(grep -n '^# --- Claude Code hooks ---' "$INSTALL" | cut -d: -f1)
hk_to=$(( $(grep -n '^# --- OpenCode auth ---' "$INSTALL" | cut -d: -f1) - 1 ))

HK_DIR="$(mktemp -d)"
sed -n "${hk_from},${hk_to}p" "$INSTALL" > "$HK_DIR/body.sh"

# hooks_home <name> — a HOME holding only the installed muxcode settings.
hooks_home() {
  mkdir -p "$HK_DIR/$1/.config/muxcode"
  cp "$REPO_DIR/config/settings.json" "$HK_DIR/$1/.config/muxcode/settings.json"
  echo "$HK_DIR/$1"
}

# hooks_case <home> — runs the block; "reached-end" proves it did not abort.
hooks_case() {
  HOME="$1" REPO_DIR="$REPO_DIR" HK_BODY="$HK_DIR/body.sh" "$PROV_BASH" -c '
    set -euo pipefail
    use_claude=true
    ok() { echo "ok: $*"; }; warn() { echo "warn: $*"; }; note() { echo "note: $*"; }
    . "$HK_BODY"
    echo "reached-end"
  ' 2>&1
}

h=$(hooks_home dangling-dir)
ln -s "$HK_DIR/gone-dir" "$h/.claude"
out=$(hooks_case "$h")
if [[ "$out" == *"warn: $h/.claude is a broken symlink (-> $HK_DIR/gone-dir)"* ]] \
    && [[ "$out" == *reached-end ]] && [ -L "$h/.claude" ] && [ ! -e "$HK_DIR/gone-dir" ]; then
  ok "claude hooks: dangling ~/.claude warns naming link and target, install continues, nothing created"
else
  bad "claude hooks, dangling ~/.claude: $out"
fi

h=$(hooks_home dangling-file)
mkdir -p "$h/.claude"
ln -s "$HK_DIR/gone-dir/settings.json" "$h/.claude/settings.json"
out=$(hooks_case "$h")
if [[ "$out" == *"warn: $h/.claude/settings.json is a broken symlink (-> $HK_DIR/gone-dir/settings.json)"* ]] \
    && [[ "$out" == *reached-end ]] && [ -L "$h/.claude/settings.json" ] && [ ! -e "$HK_DIR/gone-dir" ]; then
  ok "claude hooks: dangling settings.json warns naming link and target, install continues, nothing created"
else
  bad "claude hooks, dangling settings.json: $out"
fi

h=$(hooks_home fresh)
out=$(hooks_case "$h")
if [[ "$out" != *"broken symlink"* ]] && [[ "$out" == *reached-end ]] \
    && cmp -s "$REPO_DIR/config/settings.json" "$h/.claude/settings.json"; then
  ok "claude hooks: no ~/.claude → settings.json created, no broken-link warning (negative control)"
else
  bad "claude hooks, fresh home: $out"
fi

h=$(hooks_home live-link)
mkdir -p "$HK_DIR/real-claude"
ln -s "$HK_DIR/real-claude" "$h/.claude"
out=$(hooks_case "$h")
if [[ "$out" != *"broken symlink"* ]] && [[ "$out" == *reached-end ]] \
    && cmp -s "$REPO_DIR/config/settings.json" "$HK_DIR/real-claude/settings.json"; then
  ok "claude hooks: a live ~/.claude symlink is installed through (negative control)"
else
  bad "claude hooks, live ~/.claude symlink: $out"
fi

rm -rf "$HK_DIR"

# --- 10. A failed agy download falls back to Homebrew -------------------------
# Sources the real agy_present and install_provider with fake curl and brew at
# the boundary. Regression: `curl ... | bash` with no pipefail exits 0 when the
# download fails (bash runs an empty script), so the installer reported agy
# installed and never tried the Homebrew fallback.

AG_DIR="$(mktemp -d)"
ag_from=$(grep -n '^agy_present() {' "$INSTALL" | cut -d: -f1)
ag_to=$(awk -v s="$ag_from" 'NR > s && /^}/ { print NR; exit }' "$INSTALL")
ip_from=$(grep -n '^install_provider() {' "$INSTALL" | cut -d: -f1)
ip_to=$(awk -v s="$ip_from" 'NR > s && /^}/ { print NR; exit }' "$INSTALL")
{ sed -n "${ag_from},${ag_to}p" "$INSTALL"; sed -n "${ip_from},${ip_to}p" "$INSTALL"; } > "$AG_DIR/helpers.sh"

mkdir -p "$AG_DIR/bin"
cat > "$AG_DIR/bin/curl" <<'EOF'
#!/bin/sh
echo "curl" >> "$AG_LOG"
case "$FAKE_CURL" in
  fail)  exit 22 ;;
  empty) exit 0 ;;
  ok)    printf 'mkdir -p "$HOME/.local/bin"; printf "#!/bin/sh\\n" > "$HOME/.local/bin/agy"; chmod +x "$HOME/.local/bin/agy"\n' ;;
esac
EOF
chmod +x "$AG_DIR/bin/curl"

# agy_case <curl: fail|empty|ok> <brew: ok|fail> — prints rc, use_agy and the
# boundary calls made, in order.
agy_case() {
  rm -rf "$AG_DIR/home" "$AG_DIR/brewbin"; mkdir -p "$AG_DIR/home" "$AG_DIR/brewbin"; : > "$AG_DIR/log"
  PATH="$AG_DIR/bin:$AG_DIR/brewbin:/usr/bin:/bin" HOME="$AG_DIR/home" AG_LOG="$AG_DIR/log" AG_DIR="$AG_DIR" \
    FAKE_CURL="$1" FAKE_BREW="$2" AG_HELPERS="$AG_DIR/helpers.sh" "$PROV_BASH" -c '
      set -euo pipefail
      INSTALL_LOG=/dev/null; use_agy=false
      ok() { :; }; warn() { :; }; note() { :; }
      run_spinner() { shift; "$@"; }
      run_logged()  { shift; "$@"; }
      brew() {
        echo "brew $*" >> "$AG_LOG"
        [ "$FAKE_BREW" = ok ] || return 1
        printf "#!/bin/sh\n" > "$AG_DIR/brewbin/agy"; chmod +x "$AG_DIR/brewbin/agy"
      }
      . "$AG_HELPERS"
      install_provider agy && rc=0 || rc=1
      echo "rc=$rc use_agy=$use_agy calls=$(tr "\n" "," < "$AG_LOG")"
    ' 2>/dev/null
}

check "$(agy_case fail ok)" "rc=0 use_agy=true calls=curl,brew install --cask antigravity-cli," \
  "install_provider agy: failed download falls back to brew"
check "$(agy_case empty ok)" "rc=0 use_agy=true calls=curl,brew install --cask antigravity-cli," \
  "install_provider agy: a script that installs no agy falls back to brew"
check "$(agy_case fail fail)" "rc=1 use_agy=false calls=curl,brew install --cask antigravity-cli," \
  "install_provider agy: both roads fail → failure, use_agy stays false"
check "$(agy_case ok fail)" "rc=0 use_agy=true calls=curl," \
  "install_provider agy: working vendor script → no brew (negative control)"

rm -rf "$AG_DIR"

# --- Summary ----------------------------------------------------------------
echo ""
echo "=== $pass passed, $fail failed ==="
[ "$fail" -eq 0 ]
