#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "$0")" && pwd)"

# ─────────────────────────────────────────────────────────────────────────────
# CLI
# ─────────────────────────────────────────────────────────────────────────────

usage() {
  cat <<'USAGE'
Usage: ./install.sh [options]

Options:
  -y, --yes      Non-interactive. Accept every recommended default and install
                 missing prerequisites without asking. Large optional downloads
                 (the Ollama model) are still declined.
      --no-deps  Never install system prerequisites; report them and continue.
      --no-color Disable colored output.
  -h, --help     Show this help.

Environment:
  MUXCODE_INSTALL_YES=1  Same as --yes.
  NO_COLOR=1             Same as --no-color.
  MUXCODE_OLLAMA_MODEL   Model pulled for the local LLM agents (default qwen3:4b).
USAGE
}

ASSUME_YES=false
INSTALL_DEPS=true
FORCE_NO_COLOR=false
for arg in "$@"; do
  case "$arg" in
    -y|--yes)   ASSUME_YES=true ;;
    --no-deps)  INSTALL_DEPS=false ;;
    --no-color) FORCE_NO_COLOR=true ;;
    -h|--help)  usage; exit 0 ;;
    *) echo "Unknown option: $arg (try --help)" >&2; exit 1 ;;
  esac
done
[ "${MUXCODE_INSTALL_YES:-}" = "1" ] && ASSUME_YES=true

# Prompts fall back to their documented default whenever the run is unattended.
# `read` returns non-zero at EOF, so under `set -e` a piped or CI install used
# to die at the first question with no diagnostic at all.
INTERACTIVE=true
if $ASSUME_YES || [ ! -t 0 ]; then
  INTERACTIVE=false
fi

# ─────────────────────────────────────────────────────────────────────────────
# Theme — Dracula, matching the nvim start screen and tmux status line
# ─────────────────────────────────────────────────────────────────────────────

if $FORCE_NO_COLOR || [ -n "${NO_COLOR:-}" ] || [ ! -t 1 ] || [ "${TERM:-dumb}" = "dumb" ]; then
  C_HEAD=""; C_SECT=""; C_OK=""; C_WARN=""; C_ERR=""; C_KEY=""; C_DIM=""; BOLD=""; NC=""
else
  C_HEAD=$'\033[38;5;117m'   # cyan     — logo, headings
  C_SECT=$'\033[38;5;212m'   # pink     — section rules
  C_OK=$'\033[38;5;84m'      # green    — success
  C_WARN=$'\033[38;5;215m'   # orange   — warnings
  C_ERR=$'\033[38;5;203m'    # red      — failures
  C_KEY=$'\033[38;5;141m'    # purple   — values, spinner
  C_DIM=$'\033[38;5;61m'     # comment  — secondary text
  BOLD=$'\033[1m'
  NC=$'\033[0m'
fi

TERM_COLS=$( { command -v tput >/dev/null 2>&1 && tput cols; } 2>/dev/null || echo 80 )
[ "$TERM_COLS" -gt 0 ] 2>/dev/null || TERM_COLS=80
[ "$TERM_COLS" -gt 100 ] && TERM_COLS=100

info() { printf '  %s→%s %s\n'  "$C_HEAD" "$NC" "$*"; }
ok()   { printf '  %s✓%s %s\n'  "$C_OK"   "$NC" "$*"; }
warn() { printf '  %s!%s %s\n'  "$C_WARN" "$NC" "$*"; }
fail() { printf '  %s✗%s %s\n'  "$C_ERR"  "$NC" "$*"; exit 1; }
note() { printf '    %s%s%s\n'  "$C_DIM"  "$*"  "$NC"; }

# row <symbol-color> <symbol> <label> <value> — aligned status line, so the
# prerequisite report reads as a table instead of a wall of sentences.
row() {
  printf '  %s%s%s %-14s %s%s%s\n' "$1" "$2" "$NC" "$3" "$C_DIM" "$4" "$NC"
}

TOTAL_STEPS=11
STEP=0
step() {
  STEP=$((STEP + 1))
  local label="  [$STEP/$TOTAL_STEPS] $1 "
  local rule_len=$(( TERM_COLS - ${#label} - 2 ))
  [ "$rule_len" -lt 3 ] && rule_len=3
  local rule=""
  rule=$(printf '─%.0s' $(seq 1 "$rule_len"))
  printf '\n%s%s%s%s%s%s\n\n' "$C_SECT" "$label" "$NC" "$C_DIM" "$rule" "$NC"
}

banner() {
  local art_w=63
  local pad=""
  [ "$TERM_COLS" -gt "$art_w" ] && pad=$(printf ' %.0s' $(seq 1 $(( (TERM_COLS - art_w) / 2 )) ))
  echo ""
  if [ "$TERM_COLS" -ge 66 ]; then
    printf '%s%s' "$C_HEAD" "$BOLD"
    while IFS= read -r l; do printf '%s%s\n' "$pad" "$l"; done <<'LOGO'
███╗   ███╗██╗   ██╗██╗  ██╗   ██████╗ ██████╗ ██████╗ ███████╗
████╗ ████║██║   ██║╚██╗██╔╝  ██╔════╝██╔═══██╗██╔══██╗██╔════╝
██╔████╔██║██║   ██║ ╚███╔╝   ██║     ██║   ██║██║  ██║█████╗
██║╚██╔╝██║██║   ██║ ██╔██╗   ██║     ██║   ██║██║  ██║██╔══╝
██║ ╚═╝ ██║╚██████╔╝██╔╝ ██╗  ╚██████╗╚██████╔╝██████╔╝███████╗
╚═╝     ╚═╝ ╚═════╝ ╚═╝  ╚═╝   ╚═════╝ ╚═════╝ ╚═════╝ ╚══════╝
LOGO
    printf '%s' "$NC"
  else
    printf '%s%s  muxcode%s\n' "$C_HEAD" "$BOLD" "$NC"
  fi
  printf '%s%s%s\n' "$C_DIM" "$(printf '%*s' $(( (TERM_COLS + 30) / 2 )) 'multi-agent coding environment')" "$NC"
  echo ""
}

# ─────────────────────────────────────────────────────────────────────────────
# Prompting
# ─────────────────────────────────────────────────────────────────────────────

# ask <prompt> <Y|N default> — exit 0 for yes, 1 for no.
ask() {
  local prompt="$1" default="$2" reply="" hint
  [ "$default" = "Y" ] && hint="[Y/n]" || hint="[y/N]"
  if ! $INTERACTIVE; then
    [ "$default" = "Y" ]
    return
  fi
  read -rp "$(printf '  %s?%s %s %s%s%s ' "$C_KEY" "$NC" "$prompt" "$C_DIM" "$hint" "$NC")" reply || reply=""
  [ -n "$reply" ] || reply="$default"
  [[ "$reply" =~ ^[Yy]$ ]]
}

# ask_value <prompt> <default> — echoes the reply, or the default when unattended.
ask_value() {
  local prompt="$1" default="$2" reply=""
  if ! $INTERACTIVE; then
    printf '%s' "$default"
    return
  fi
  read -rp "$(printf '  %s?%s %s %s[%s]%s ' "$C_KEY" "$NC" "$prompt" "$C_DIM" "$default" "$NC")" reply || reply=""
  printf '%s' "${reply:-$default}"
}

# ask_secret <prompt> — silent read, so a credential never reaches scrollback;
# echoes the reply, or nothing when unattended (a scripted install never
# pauses for a secret).
ask_secret() {
  local reply=""
  $INTERACTIVE || return 0
  read -rsp "$(printf '  %s?%s %s ' "$C_KEY" "$NC" "$1")" reply || reply=""
  echo "" >&2
  printf '%s' "$reply"
}

# ─────────────────────────────────────────────────────────────────────────────
# Config file (~/.config/muxcode/config)
# ─────────────────────────────────────────────────────────────────────────────

CONFIG_FILE="$HOME/.config/muxcode/config"

# config_value <KEY> — the key's value in $CONFIG_FILE, quotes stripped, or
# nothing. Tolerates an `export ` prefix and either quote style; the last
# assignment wins, as it does for the Go parser.
config_value() {
  sed -n -E "s/^(export )?$1=//p" "$CONFIG_FILE" 2>/dev/null | tail -1 | tr -d "\"'" || true
}

# config_value_ok <VALUE> — whether VALUE can be stored: the file is both
# shell-sourced and parsed with env expansion, so a quote, backslash, `$`,
# backtick or newline would corrupt the value or run as code.
config_value_ok() {
  case "$1" in
    *[\"\'\\\$\`]*|*$'\n'*) return 1 ;;
  esac
}

# config_target — $CONFIG_FILE with symlinks followed, so a config linked into
# a dotfiles checkout is rewritten where it lives and the link survives. Fails
# after 40 hops, as the kernel does, rather than spin on a symlink loop.
config_target() {
  local target="$CONFIG_FILE" link hops=0
  while [ -L "$target" ]; do
    hops=$((hops + 1))
    [ "$hops" -le 40 ] || return 1
    link="$(readlink "$target")" || return 1
    case "$link" in
      /*) target="$link" ;;
      *)  target="$(dirname "$target")/$link" ;;
    esac
  done
  printf '%s' "$target"
}

# set_config_values <comment> <KEY> <VALUE> [<KEY> <VALUE>]... — sets every
# pair in one atomic rewrite: an existing assignment is replaced in place (a
# second line beside it would silently win), the rest are appended under the
# comment. Returns non-zero when nothing was saved, so callers must test it —
# inside a condition errexit is off, and an unsaved credential must never be
# reported as saved.
#
# The file holds credentials. The new content is staged with mktemp (O_EXCL,
# 600) beside the resolved target and renamed over it, so an interruption
# leaves the old file whole, related keys (a Jira site and its token) are never
# half-written, and no fixed `.tmp` path an attacker could pre-create is used.
# An existing target that is not a readable regular file is refused: renaming
# over a directory would drop the credentials inside it, and an unreadable
# config would be replaced by one holding only the new keys. The rewrite is one
# awk pass, whose exit status reports a read or write error that bash's `read`
# would mistake for EOF and publish as a truncated config. Keys and values
# reach awk through the environment (CFG_V_<KEY>), since `awk -v` would
# interpret their backslashes.
set_config_values() {
  local comment="$1" target tmp src keys=""
  shift
  target="$(config_target)" || return 1
  if [ -e "$target" ] && { [ ! -f "$target" ] || [ ! -r "$target" ]; }; then
    return 1
  fi
  src="$target"
  [ -e "$src" ] || src=/dev/null
  mkdir -p "$(dirname "$target")" || return 1
  tmp="$(mktemp "$target.XXXXXX")" || return 1
  if ! (
    while [ $# -ge 2 ]; do
      keys="$keys $1"
      export "CFG_V_$1=$2"
      shift 2
    done
    CFG_KEYS="$keys" CFG_COMMENT="$comment" awk '
      BEGIN { n = split(ENVIRON["CFG_KEYS"], k, " ") }
      {
        for (i = 1; i <= n; i++) {
          if ($0 ~ "^(export )?" k[i] "=") {
            $0 = k[i] "=\"" ENVIRON["CFG_V_" k[i]] "\""
            seen[i] = 1
            break
          }
        }
        print
      }
      END {
        for (i = 1; i <= n; i++) {
          if (seen[i]) continue
          if (!appended && ENVIRON["CFG_COMMENT"] != "") printf "\n# %s\n", ENVIRON["CFG_COMMENT"]
          appended = 1
          printf "%s=\"%s\"\n", k[i], ENVIRON["CFG_V_" k[i]]
        }
      }' "$src"
  ) > "$tmp"; then
    rm -f "$tmp"
    return 1
  fi
  mv -f "$tmp" "$target" || { rm -f "$tmp"; return 1; }
}

# ─────────────────────────────────────────────────────────────────────────────
# Command execution
# ─────────────────────────────────────────────────────────────────────────────

# Install attempts log here so a failure can name its cause. Previously every
# attempt ran under `2>/dev/null`, so the most common real failure — an npm
# EACCES — surfaced only as "Auto-install failed" with nothing to act on.
INSTALL_LOG="${TMPDIR:-/tmp}/muxcode-install-$$.log"
: > "$INSTALL_LOG"

run_logged() {
  local desc="$1"; shift
  if "$@" >>"$INSTALL_LOG" 2>&1; then
    return 0
  fi
  warn "$desc failed — last lines:"
  tail -5 "$INSTALL_LOG" | sed 's/^/      /'
  return 1
}

SPIN=(⠋ ⠙ ⠹ ⠸ ⠼ ⠴ ⠦ ⠧ ⠇ ⠏)

# run_spinner <message> <cmd...> — for non-interactive commands only. Anything
# that may prompt (sudo, npm auth) must run in the foreground instead, or its
# prompt would be painted over by the spinner and appear to hang.
run_spinner() {
  local msg="$1"; shift
  if [ ! -t 1 ]; then
    info "$msg"
    "$@" >>"$INSTALL_LOG" 2>&1
    return
  fi
  "$@" >>"$INSTALL_LOG" 2>&1 &
  local pid=$! i=0 rc=0
  while kill -0 "$pid" 2>/dev/null; do
    i=$(( (i + 1) % 10 ))
    printf '\r  %s%s%s %s' "$C_KEY" "${SPIN[$i]}" "$NC" "$msg"
    sleep 0.1
  done
  wait "$pid" || rc=$?
  printf '\r\033[K'
  return $rc
}

# version_ge <version-string> <minimum> — tolerates "3.6a", "go1.26.2" and
# "NVIM v0.12.2". Sorts by numeric field so 0.12 correctly outranks 0.9.
# An unparseable version never blocks the install.
version_ge() {
  local have want
  have=$(printf '%s' "$1" | grep -oE '[0-9]+(\.[0-9]+)*' | head -1 || true)
  want="$2"
  [ -n "$have" ] || return 0
  [ "$(printf '%s\n%s\n' "$want" "$have" | sort -t. -k1,1n -k2,2n -k3,3n | head -1)" = "$want" ]
}

# Trailing `|| true`: under `pipefail` a version string with no digits makes
# grep fail, and the caller's `hv=$(version_of ...)` assignment would abort the
# whole install under `set -e`. An unknown version is reported, never fatal.
version_of() { printf '%s' "$1" | grep -oE '[0-9]+(\.[0-9]+)*[a-z]?' | head -1 || true; }

# ─────────────────────────────────────────────────────────────────────────────
# Package manager
# ─────────────────────────────────────────────────────────────────────────────

PKG_MGR=""
PKG_INSTALL=""

# A Homebrew install whose shellenv never reached the profile is invisible to
# `command -v` — the installer prints the line to add and many users skip it,
# so the scan read "No supported package manager" on a Mac that has one.
BREW_PREFIXES="/opt/homebrew /usr/local"
load_brew_shellenv() {
  local p
  for p in $BREW_PREFIXES; do
    if [ -x "$p/bin/brew" ]; then
      eval "$("$p/bin/brew" shellenv)"
      return 0
    fi
  done
  return 1
}

# bash_login_profile — print the file a bash login shell actually reads.
# Bash reads only the first of ~/.bash_profile, ~/.bash_login and ~/.profile
# that exists and is readable, so creating ~/.bash_profile beside an existing ~/.bash_login or
# ~/.profile would silently stop that file loading. Falls back to
# ~/.bash_profile only when none exists.
bash_login_profile() {
  local f
  for f in "$HOME/.bash_profile" "$HOME/.bash_login" "$HOME/.profile"; do
    [ -f "$f" ] && [ -r "$f" ] && { echo "$f"; return 0; }
  done
  echo "$HOME/.bash_profile"
}

# persist_brew_shellenv — add `brew shellenv` to the login profile so tmux, go
# and nvim stay on PATH in the shells muxcode launches after this run.
persist_brew_shellenv() {
  local brew_bin profile line
  brew_bin="$(command -v brew)" || return 0
  case "$(basename "${SHELL:-bash}")" in
    zsh)  profile="$HOME/.zprofile" ;;
    bash) profile="$(bash_login_profile)" ;;
    *)    note "Add to your shell profile:  eval \"\$($brew_bin shellenv)\""; return 0 ;;
  esac
  grep -qF 'brew shellenv' "$profile" 2>/dev/null && return 0
  line="eval \"\$($brew_bin shellenv)\""
  if ask "Add Homebrew to $(basename "$profile")?" Y; then
    printf '\n# Added by the muxcode installer\n%s\n' "$line" >> "$profile"
    ok "Added Homebrew to $profile"
  else
    note "Add to your shell profile:  $line"
  fi
}

# install_homebrew — macOS only, where Homebrew is the sole supported manager.
# Runs the official installer in the foreground: it asks for sudo and confirms
# before touching anything, and neither prompt may hide behind a spinner.
install_homebrew() {
  [ "$(uname -s)" = "Darwin" ] || return 1
  command -v curl >/dev/null 2>&1 || { warn "curl not found — cannot install Homebrew"; return 1; }
  info "Homebrew is required to install prerequisites on macOS"
  ask "Install Homebrew now (https://brew.sh)?" Y || return 1
  echo ""
  local nonint=""
  $INTERACTIVE || nonint=1
  if ! NONINTERACTIVE="$nonint" /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"; then
    echo ""; warn "Homebrew install failed"
    return 1
  fi
  echo ""
  load_brew_shellenv || { warn "Homebrew installed but brew was not found"; return 1; }
  ok "Homebrew installed"
  persist_brew_shellenv
}

BREW_FOUND_OFF_PATH=false
if ! command -v brew >/dev/null 2>&1 && load_brew_shellenv; then
  BREW_FOUND_OFF_PATH=true
fi

if command -v brew >/dev/null 2>&1; then
  PKG_MGR="brew";   PKG_INSTALL="brew install"
elif command -v apt-get >/dev/null 2>&1; then
  PKG_MGR="apt";    PKG_INSTALL="sudo apt-get install -y"
elif command -v dnf >/dev/null 2>&1; then
  PKG_MGR="dnf";    PKG_INSTALL="sudo dnf install -y"
elif command -v pacman >/dev/null 2>&1; then
  PKG_MGR="pacman"; PKG_INSTALL="sudo pacman -S --noconfirm"
elif command -v zypper >/dev/null 2>&1; then
  PKG_MGR="zypper"; PKG_INSTALL="sudo zypper install -y"
fi

# Package names diverge per manager. An unmapped tool echoes nothing and is
# reported as a manual install rather than guessed at.
pkg_name_for() {
  case "$PKG_MGR:$1" in
    apt:go)      echo golang-go ;;
    dnf:go)      echo golang ;;
    *:go)        echo go ;;
    apt:make)    echo build-essential ;;
    pacman:make) echo base-devel ;;
    *:make)      echo make ;;
    *:nvim)      echo neovim ;;
    *:tmux)      echo tmux ;;
    *:jq)        echo jq ;;
    *:fzf)       echo fzf ;;
    *:git)       echo git ;;
    pacman:gh)   echo github-cli ;;
    *:gh)        echo gh ;;
    brew:ollama) echo ollama ;;
  esac
}

banner
$INTERACTIVE || note "non-interactive mode — accepting defaults"

# ─────────────────────────────────────────────────────────────────────────────
step "Prerequisites"
# ─────────────────────────────────────────────────────────────────────────────

if $BREW_FOUND_OFF_PATH; then
  warn "Homebrew found at $(command -v brew) but not on your PATH"
  persist_brew_shellenv
fi

# tool|minimum|required|version-command
#
# The tmux floor is 3.3, not the 3.0 previously advertised: config/tmux.conf
# builds every popup with `display-popup -b/-S/-T`, flags older tmux rejects,
# so a 3.0-3.2 install fails at runtime rather than here.
#
# fzf is optional — it backs the interactive project picker, but `muxcode <path>`
# works without it. It is still offered for install alongside the required set.
#
# ollama went required → optional and back (MUX-109): the Prompt mode's
# default backend is now OpenCode's hosted gateway, so the default path
# never touches Ollama — a required-tier prereq the default never uses
# is wrong. Local Ollama remains the MUXCODE_PROMPT_BACKEND=ollama
# opt-in, checked in the optional section below.
PREREQS="tmux|3.3|1|tmux -V
go|1.22|1|go version
git|2.0|1|git --version
make||1|make --version
jq||1|jq --version
nvim|0.9|1|nvim --version
fzf||0|fzf --version"

missing=()
missing_opt=()
outdated=()

while IFS='|' read -r tool min req vcmd; do
  [ -n "$tool" ] || continue
  if ! command -v "$tool" >/dev/null 2>&1; then
    if [ "$req" = "1" ]; then
      missing+=("$tool")
      row "$C_ERR" "✗" "$tool" "not found"
    else
      missing_opt+=("$tool")
      row "$C_DIM" "·" "$tool" "not found (optional)"
    fi
    continue
  fi
  # Trailing `|| true`: a tool can exist yet exit non-zero from its version
  # probe, and under `pipefail` that aborts the whole install at this
  # assignment with no diagnostic — the exact silent death this scan exists to
  # prevent. An unreadable version is reported as unknown, never fatal.
  have="$($vcmd 2>&1 | head -1 || true)"
  hv="$(version_of "$have")"
  if [ -n "$min" ] && ! version_ge "$have" "$min"; then
    outdated+=("$tool|$hv|$min")
    row "$C_WARN" "!" "$tool" "${hv:-unknown} — need >= $min"
  else
    row "$C_OK" "✓" "$tool" "${hv:-installed}"
  fi
done <<< "$PREREQS"

# Optional tools join the same install offer, but never block the install —
# the still-missing check below decides that per tier, not per batch.
[ ${#missing_opt[@]} -gt 0 ] && missing+=("${missing_opt[@]}") || true

echo ""

if [ ${#missing[@]} -gt 0 ]; then
  if ! $INSTALL_DEPS; then
    warn "--no-deps set; skipping automatic install of: ${missing[*]}"
  elif [ -z "$PKG_MGR" ] && ! install_homebrew; then
    warn "No supported package manager found (brew/apt/dnf/pacman/zypper)"
    note "Install manually: ${missing[*]}"
  else
    if [ -z "$PKG_MGR" ]; then
      PKG_MGR="brew"; PKG_INSTALL="brew install"
    fi
    pkg_list=""; unmapped=""
    for t in "${missing[@]}"; do
      p="$(pkg_name_for "$t")"
      if [ -n "$p" ]; then
        case " $pkg_list " in *" $p "*) ;; *) pkg_list="$pkg_list $p" ;; esac
      else
        unmapped="$unmapped $t"
      fi
    done
    pkg_list="${pkg_list# }"
    [ -n "$unmapped" ] && warn "No package mapping for:$unmapped — install manually"
    if [ -n "$pkg_list" ]; then
      info "Missing ${#missing[@]} — install via ${C_KEY}${PKG_MGR}${NC}: ${C_KEY}${pkg_list}${NC}"
      if ask "Install missing prerequisites now?" Y; then
        # Foreground, not run_spinner: apt/dnf/pacman go through sudo and a
        # password prompt hidden behind a spinner looks like a hang.
        echo ""
        if $PKG_INSTALL $pkg_list; then
          echo ""; ok "Prerequisites installed"
        else
          echo ""; warn "Some packages failed to install"
        fi
      fi
    fi
  fi

  # Split by tier rather than trusting the batch-level flag: only a required
  # tool may block, whatever else was missing alongside it.
  still_req=""; still_opt=""
  for t in "${missing[@]}"; do
    command -v "$t" >/dev/null 2>&1 && continue
    case " ${missing_opt[*]:-} " in
      *" $t "*) still_opt="$still_opt $t" ;;
      *)        still_req="$still_req $t" ;;
    esac
  done
  [ -n "$still_opt" ] && warn "Still missing (optional):$still_opt — continuing"
  if [ -n "$still_req" ]; then
    warn "Still missing:$still_req"
    ask "Continue anyway?" N || fail "Install the tools above and re-run"
  fi
fi

if [ ${#outdated[@]} -gt 0 ]; then
  warn "Below minimum version — muxcode may misbehave:"
  for o in "${outdated[@]}"; do
    note "${o%%|*} $(echo "$o" | cut -d'|' -f2) → need >= $(echo "$o" | cut -d'|' -f3)"
  done
  [ "${PKG_MGR:-}" = "brew" ] && note "Upgrade: brew upgrade <package>"
  ask "Continue anyway?" N || fail "Upgrade the tools above and re-run"
fi

[ ${#missing[@]} -eq 0 ] && [ ${#outdated[@]} -eq 0 ] && ok "All prerequisites satisfied"

# ─────────────────────────────────────────────────────────────────────────────
# AI CLI providers
#
# Every missing provider is offered, not just the ones needed to reach a
# working install. The old gating gave OpenCode a prompt only when Claude was
# absent and Codex one only when both were absent, so the common machine — one
# with Claude and OpenCode already present — printed "codex not found" and
# never asked. roleDefaultCLI in bus/provider.go sends build, test, watch,
# review, analyze and research to Codex (Claude when codex is absent) and every
# other role to Claude, so Claude and Codex default to yes. OpenCode, Antigravity
# CLI (agy) and Gemini CLI default to no: no default role uses them, and an
# unattended run installs nothing unused. agy signs in with `agy login`; gemini
# needs GEMINI_API_KEY, since personal Google sign-in no longer works in it.
# ─────────────────────────────────────────────────────────────────────────────

provider_label() {
  case "$1" in
    claude)   printf 'Claude Code' ;;
    opencode) printf 'OpenCode' ;;
    codex)    printf 'Codex CLI' ;;
    agy)      printf 'Antigravity CLI' ;;
    gemini)   printf 'Gemini CLI' ;;
  esac
}

provider_desc() {
  case "$1" in
    claude)   printf 'recommended — full hook support' ;;
    opencode) printf 'optional — no role uses it by default' ;;
    codex)    printf 'default for build/test/watch/review/analyze/research' ;;
    agy)      printf 'optional — signs in with agy login' ;;
    gemini)   printf 'optional — needs GEMINI_API_KEY' ;;
  esac
}

provider_installed() {
  case "$1" in
    claude)   $use_claude ;;
    opencode) $use_opencode ;;
    codex)    $use_codex ;;
    agy)      $use_agy ;;
    gemini)   $use_gemini ;;
    *)        false ;;
  esac
}

CLAUDE_NPM_PKG="@anthropic-ai/claude-code"

# npm_gates_scripts — true when npm blocks install-time scripts unless the
# package is listed in `allow-scripts` (npm 12+). Earlier npm has no such
# setting, so neither the flag nor the config is offered to it.
npm_gates_scripts() {
  command -v npm >/dev/null 2>&1 || return 1
  local major
  major=$(npm --version 2>/dev/null | cut -d. -f1 || true)
  case "$major" in ''|*[!0-9]*) return 1 ;; esac
  [ "$major" -ge 12 ]
}

# exec_ok <path> — true when the kernel can exec the file directly, as Go's
# os/exec does when muxcode launches an agent: a `#!` script, or an ELF or
# Mach-O binary. An interactive shell runs a shebang-less text file anyway, so
# `claude --version` from a terminal cannot vouch for what muxcode will launch.
# Builtins only: none of these magic numbers holds a NUL or newline, so `read`
# sees all four bytes, and the check works on a PATH with no coreutils.
exec_ok() {
  local magic=""
  [ -f "$1" ] || return 1
  LC_ALL=C IFS= read -r -d '' -n 4 magic < "$1" 2>/dev/null || true
  case "$magic" in
    '#!'*|$'\x7fELF'|$'\xcf\xfa\xed\xfe'|$'\xce\xfa\xed\xfe'|$'\xfe\xed\xfa\xcf'|$'\xfe\xed\xfa\xce'|$'\xca\xfe\xba\xbe'|$'\xbe\xba\xfe\xca') return 0 ;;
  esac
  return 1
}

# claude_from_npm <path> — true when <path> is npm's link into the Claude Code
# package. A shared prefix/bin directory is not proof: a native install or a
# hand-copied binary can sit there too, and repairing one via npm would not
# touch the file muxcode launches.
claude_from_npm() {
  local target
  target=$(readlink "$1" 2>/dev/null) || return 1
  case "$target" in */node_modules/"$CLAUDE_NPM_PKG"/*) return 0 ;; esac
  return 1
}

# repair_claude <path> — runs the postinstall that npm skipped. Claude Code's
# npm package ships bin/claude.exe as a shebang-less placeholder that its
# postinstall (install.cjs) swaps for the native binary; npm 12 blocks install
# scripts by default, so a plain install or auto-update leaves the placeholder
# and every agent launch fails with "exec claude: exec format error".
# install.cjs resolves its paths from __dirname, so it works on any npm version.
repair_claude() {
  local installer
  installer="$(npm root -g 2>/dev/null || true)/$CLAUDE_NPM_PKG/install.cjs"
  [ -f "$installer" ] || return 1
  run_spinner "Installing Claude Code's native binary..." node "$installer" && exec_ok "$1"
}

# allow_claude_scripts — adds Claude Code to npm's user-level `allow-scripts`
# list so the next auto-update or reinstall does not reinstate the placeholder.
# The setting is a comma-separated list, and `npm config get` returns only the
# effective value whatever --location says, so the write is that value plus
# Claude Code: nothing already allowed is dropped. It is read from $HOME so a
# project .npmrc under the current directory cannot shadow it, and a failed
# read writes nothing rather than overwrite a list it could not see.
allow_claude_scripts() {
  npm_gates_scripts || return 0
  local cur manual
  if ! cur=$(cd "$HOME" && npm config get allow-scripts 2>/dev/null); then
    warn "Could not read npm's allow-scripts — add $CLAUDE_NPM_PKG to it by hand"
    return 0
  fi
  case "$cur" in undefined|null) cur="" ;; esac
  case ",$cur," in *",$CLAUDE_NPM_PKG,"*) ok "npm allows Claude Code's install script"; return 0 ;; esac
  manual="npm config set allow-scripts=${cur:+$cur,}$CLAUDE_NPM_PKG --location=user"
  if ! ask "Allow Claude Code's install script in npm? (keeps updates from breaking claude)" Y; then
    note "$manual"
    return 0
  fi
  if run_logged "npm config set allow-scripts" \
      npm config set "allow-scripts=${cur:+$cur,}$CLAUDE_NPM_PKG" --location=user; then
    ok "npm allow-scripts now includes $CLAUDE_NPM_PKG"
  else
    note "$manual"
  fi
}

# verify_claude — the `claude` on PATH must be exec-able by muxcode's launcher,
# not just runnable from a shell. An npm placeholder is repaired in place; one
# that cannot be repaired clears use_claude so no role is configured for it.
verify_claude() {
  local p
  p=$(command -v claude) || { use_claude=false; return 1; }
  local from_npm=false
  claude_from_npm "$p" && from_npm=true
  if ! exec_ok "$p"; then
    warn "claude at $p is not an executable binary — agents would fail with 'exec format error'"
    if $from_npm && ask "Run Claude Code's skipped native-binary install?" Y && repair_claude "$p"; then
      ok "Claude Code native binary installed"
    else
      note "npm install -g --allow-scripts=$CLAUDE_NPM_PKG $CLAUDE_NPM_PKG"
      note "or: curl -fsSL https://claude.ai/install.sh | bash"
      use_claude=false
      return 1
    fi
  fi
  if $from_npm; then allow_claude_scripts; fi
}

# agy_present — true when an agy binary is on PATH or at its installer's
# default location, ~/.local/bin/agy. The Homebrew cask is antigravity-cli;
# the antigravity cask is the desktop app and never installs agy.
agy_present() {
  command -v agy >/dev/null 2>&1 || [ -x "$HOME/.local/bin/agy" ]
}

# install_provider <key> — install one AI CLI, preferring its native installer
# and falling back to Homebrew. Sets the matching use_* flag and returns 0 on
# success; on failure names the manual command and returns 1 so the caller can
# offer a different choice rather than configuring a CLI that cannot launch.
install_provider() {
  case "$1" in
    claude)
      local npm_args=(install -g)
      npm_gates_scripts && npm_args+=("--allow-scripts=$CLAUDE_NPM_PKG")
      if run_spinner "Installing Claude Code via npm..." npm "${npm_args[@]}" "$CLAUDE_NPM_PKG"; then
        ok "Claude Code installed"
      elif run_logged "brew install claude-code" brew install claude-code; then
        ok "Claude Code installed via Homebrew"
      else
        warn "Auto-install failed — install manually:"
        note "npm install -g ${npm_args[*]:2} $CLAUDE_NPM_PKG"
        note "see $INSTALL_LOG for the failure reason"
        return 1
      fi
      use_claude=true
      verify_claude
      return
      ;;
    opencode)
      if run_spinner "Installing OpenCode..." bash -c 'curl -fsSL https://opencode.ai/install | bash'; then
        ok "OpenCode installed"; use_opencode=true
      elif run_logged "brew install opencode" brew install opencode; then
        ok "OpenCode installed via Homebrew"; use_opencode=true
      else
        warn "Auto-install failed — install manually:"
        note "curl -fsSL https://opencode.ai/install | bash"
        note "see $INSTALL_LOG for the failure reason"
        return 1
      fi
      case ":$PATH:" in
        *":$HOME/.opencode/bin:"*) ;;
        *) [ -d "$HOME/.opencode/bin" ] && export PATH="$HOME/.opencode/bin:$PATH" || true ;;
      esac
      return 0
      ;;
    codex)
      if run_spinner "Installing Codex CLI..." npm install -g @openai/codex; then
        ok "Codex CLI installed"; use_codex=true; return 0
      elif run_logged "brew install --cask codex" brew install --cask codex; then
        ok "Codex CLI installed via Homebrew"; use_codex=true; return 0
      fi
      warn "Auto-install failed — install manually:"
      note "npm install -g @openai/codex"
      ;;
    agy)
      # pipefail and agy_present: a failed download piped into bash exits 0.
      if run_spinner "Installing Antigravity CLI..." bash -c 'set -o pipefail; curl -fsSL https://antigravity.google/cli/install.sh | bash' \
          && agy_present; then
        ok "Antigravity CLI installed"; use_agy=true
      elif run_logged "brew install --cask antigravity-cli" brew install --cask antigravity-cli && agy_present; then
        ok "Antigravity CLI installed via Homebrew"; use_agy=true
      else
        warn "Auto-install failed — install manually:"
        note "curl -fsSL https://antigravity.google/cli/install.sh | bash"
        note "see $INSTALL_LOG for the failure reason"
        return 1
      fi
      case ":$PATH:" in
        *":$HOME/.local/bin:"*) ;;
        *) [ -d "$HOME/.local/bin" ] && export PATH="$HOME/.local/bin:$PATH" || true ;;
      esac
      note "Sign in before launching an agy agent: agy login"
      return 0
      ;;
    gemini)
      if run_spinner "Installing Gemini CLI..." npm install -g @google/gemini-cli; then
        ok "Gemini CLI installed"; use_gemini=true
      elif run_logged "brew install gemini-cli" brew install gemini-cli; then
        ok "Gemini CLI installed via Homebrew"; use_gemini=true
      else
        warn "Auto-install failed — install manually:"
        note "npm install -g @google/gemini-cli"
        note "see $INSTALL_LOG for the failure reason"
        return 1
      fi
      note "gemini needs GEMINI_API_KEY — personal Google sign-in no longer works in it"
      return 0
      ;;
  esac
  note "see $INSTALL_LOG for the failure reason"
  return 1
}

# ─────────────────────────────────────────────────────────────────────────────
step "AI CLI providers"
# ─────────────────────────────────────────────────────────────────────────────

note "Each agent window can use a different provider. At least one is required."
echo ""

use_claude=false
use_opencode=false
use_codex=false
use_agy=false
use_gemini=false

# --- Claude Code ---
if command -v claude >/dev/null 2>&1; then
  row "$C_OK" "✓" "claude" "$(version_of "$(claude --version 2>/dev/null || echo '')")"
  use_claude=true
  verify_claude || true
else
  row "$C_DIM" "·" "claude" "not found"
  if ask "Install Claude Code? ($(provider_desc claude))" Y; then
    install_provider claude || true
  fi
fi

# --- OpenCode — add known install location to PATH if not already there ---
if [ -d "$HOME/.opencode/bin" ] && [[ ":$PATH:" != *":$HOME/.opencode/bin:"* ]]; then
  export PATH="$HOME/.opencode/bin:$PATH"
fi
if command -v opencode >/dev/null 2>&1; then
  oc_version=$(opencode --version 2>/dev/null || echo "unknown")
  if version_ge "$oc_version" 1.4; then
    row "$C_OK" "✓" "opencode" "$(version_of "$oc_version")"
  else
    row "$C_WARN" "!" "opencode" "$(version_of "$oc_version") — need >= 1.4.0 (server API)"
    note "Update: curl -fsSL https://opencode.ai/install | bash"
  fi
  use_opencode=true
else
  row "$C_DIM" "·" "opencode" "not found"
  if ask "Install OpenCode? ($(provider_desc opencode))" N; then
    install_provider opencode || true
  fi
fi

# --- Codex CLI ---
if command -v codex >/dev/null 2>&1; then
  row "$C_OK" "✓" "codex" "$(version_of "$(codex --version 2>/dev/null || echo '')")"
  use_codex=true
else
  row "$C_DIM" "·" "codex" "not found"
  if ask "Install Codex CLI? ($(provider_desc codex))" Y; then
    install_provider codex || true
  fi
fi

# --- Antigravity CLI — its installer's default location is ~/.local/bin ---
if [ -x "$HOME/.local/bin/agy" ] && [[ ":$PATH:" != *":$HOME/.local/bin:"* ]]; then
  export PATH="$HOME/.local/bin:$PATH"
fi
if command -v agy >/dev/null 2>&1; then
  row "$C_OK" "✓" "agy" "$(version_of "$(agy --version 2>/dev/null || echo '')")"
  use_agy=true
else
  row "$C_DIM" "·" "agy" "not found"
  if ask "Install Antigravity CLI? ($(provider_desc agy))" N; then
    install_provider agy || true
  fi
fi

# --- Gemini CLI ---
if command -v gemini >/dev/null 2>&1; then
  row "$C_OK" "✓" "gemini" "$(version_of "$(gemini --version 2>/dev/null || echo '')")"
  use_gemini=true
else
  row "$C_DIM" "·" "gemini" "not found"
  if ask "Install Gemini CLI? ($(provider_desc gemini))" N; then
    install_provider gemini || true
  fi
fi

echo ""
if ! $use_claude && ! $use_opencode && ! $use_codex && ! $use_agy && ! $use_gemini; then
  fail "At least one AI CLI provider is required. Re-run and select a provider."
fi

# ─────────────────────────────────────────────────────────────────────────────
step "Default provider"
# ─────────────────────────────────────────────────────────────────────────────

# Every supported provider is listed whether or not it is installed, so the menu
# doubles as the discovery path for one the user does not have yet. Numbering is
# fixed — option 2 is always OpenCode — so it never shifts with what happens to
# be present. Choosing a missing provider offers to install it on the spot.
PROVIDER_KEYS=(claude opencode codex agy gemini)

# The default is the first provider actually present. The previous menu always
# defaulted to option 1 (claude) even when claude was the one provider missing,
# so pressing Enter — or any unattended run — configured a CLI that is not
# installed.
default_cli=""
default_idx=1
idx=0
for key in "${PROVIDER_KEYS[@]}"; do
  idx=$((idx + 1))
  if [ -z "$default_cli" ] && provider_installed "$key"; then
    default_cli="$key"; default_idx=$idx
  fi
done

idx=0
for key in "${PROVIDER_KEYS[@]}"; do
  idx=$((idx + 1))
  if provider_installed "$key"; then
    printf '    %s%s%s  %-16s %s(%s)%s\n' \
      "$C_KEY" "$idx" "$NC" "$(provider_label "$key")" "$C_DIM" "$(provider_desc "$key")" "$NC"
  else
    printf '    %s%s%s  %-16s %s(%s)%s  %s· not installed%s\n' \
      "$C_KEY" "$idx" "$NC" "$(provider_label "$key")" "$C_DIM" "$(provider_desc "$key")" "$NC" "$C_WARN" "$NC"
  fi
done
echo ""

while true; do
  choice="$(ask_value "Default provider" "$default_idx")"
  chosen=""
  case "$choice" in
    ''|*[!0-9]*) ;;
    *)
      if [ "$choice" -ge 1 ] && [ "$choice" -le "${#PROVIDER_KEYS[@]}" ]; then
        chosen="${PROVIDER_KEYS[$((choice - 1))]}"
      fi
      ;;
  esac
  if [ -z "$chosen" ]; then
    $INTERACTIVE || break
    warn "Enter a number from 1 to ${#PROVIDER_KEYS[@]}."
    continue
  fi
  if provider_installed "$chosen"; then
    default_cli="$chosen"; break
  fi
  if ask "$(provider_label "$chosen") is not installed — install it now?" Y && install_provider "$chosen"; then
    default_cli="$chosen"; break
  fi
  # Declined or failed: re-open the menu rather than configure a provider that
  # cannot launch. Unattended runs keep the detected default instead of looping.
  $INTERACTIVE || break
  warn "Keeping $(provider_label "$default_cli") — pick another provider"
done
ok "Default provider: ${C_KEY}${default_cli}${NC}"

# ─────────────────────────────────────────────────────────────────────────────
step "Optional components"
# ─────────────────────────────────────────────────────────────────────────────

# --- Ollama model (optional local backend, consent-gated download) ---
# The Prompt mode's default backend is the OpenCode gateway (MUX-109);
# local Ollama is the MUXCODE_PROMPT_BACKEND=ollama opt-in and the local
# LLM agents' engine.
if command -v ollama >/dev/null 2>&1; then
  OLLAMA_MODEL="${MUXCODE_OLLAMA_MODEL:-qwen3:4b}"
  if ! ollama list >/dev/null 2>&1; then
    row "$C_WARN" "!" "ollama" "installed but not running (ollama serve)"
    note "model auto-pulls on first local agent run"
  # Exact-name match (":latest" tolerated for an untagged config value): the
  # old family-prefix grep reported "ready" when any same-family sibling of a
  # different size was pulled.
  elif ollama list | awk '{print $1}' | grep -qxE "${OLLAMA_MODEL}(:latest)?"; then
    row "$C_OK" "✓" "ollama" "$OLLAMA_MODEL ready"
  else
    row "$C_OK" "✓" "ollama" "installed — $OLLAMA_MODEL not pulled"
    # Multi-GB download — the one thing --yes will not accept on the user's behalf.
    if ask "Pull $OLLAMA_MODEL now? (several GB)" N; then
      # Foreground: ollama prints its own progress; behind a spinner it reads as a hang.
      echo ""
      if ollama pull "$OLLAMA_MODEL"; then
        echo ""; ok "Model $OLLAMA_MODEL pulled"
      else
        echo ""; warn "Pull failed — the local agent will auto-pull on first run"
      fi
    else
      note "skipped — auto-pulls on first local agent run"
    fi
  fi
else
  row "$C_DIM" "·" "ollama" "not found (optional — local LLM agents, MUXCODE_PROMPT_BACKEND=ollama)"
fi

# --- OpenCode gateway key (Prompt mode's default backend — MUX-109) ---
# Prompted only when missing and only interactively; blank skips.
if [ -n "${MUXCODE_OPENCODE_API_KEY:-}" ] || [ -n "$(config_value MUXCODE_OPENCODE_API_KEY)" ]; then
  row "$C_OK" "✓" "opencode-key" "gateway key configured (Prompt mode ready)"
else
  okey="$(ask_secret "OpenCode Zen API key (blank to skip — or set MUXCODE_PROMPT_BACKEND=ollama to run locally):")"
  if [ -n "$okey" ] && ! config_value_ok "$okey"; then
    warn "That key holds a quote, backslash, \$ or backtick — not saved"
    okey=""
  fi
  if [ -n "$okey" ] && ! set_config_values \
      "OpenCode Zen gateway key — the Prompt mode's default backend (MUX-109)" \
      MUXCODE_OPENCODE_API_KEY "$okey"; then
    row "$C_ERR" "✗" "opencode-key" "could not write ~/.config/muxcode/config — key not saved"
  elif [ -n "$okey" ]; then
    row "$C_OK" "✓" "opencode-key" "gateway key saved to ~/.config/muxcode/config (chmod 600)"
  else
    row "$C_WARN" "!" "opencode-key" "no MUXCODE_OPENCODE_API_KEY — Prompt mode needs one (or MUXCODE_PROMPT_BACKEND=ollama)"
    note "add MUXCODE_OPENCODE_API_KEY=sk-... to ~/.config/muxcode/config"
  fi
fi

# One-time permissions tighten — independent of the prompt above: the
# config can hold JIRA_API_TOKEN and the gateway key, and it was found
# live at 644 (world-readable) with both (2026-08-27). Secrets present +
# group/other read bits => tighten and say so.
if [ -f "$CONFIG_FILE" ] && grep -qE '^[A-Z_]*(_TOKEN|_KEY)="..*"' "$CONFIG_FILE" 2>/dev/null; then
  cfg_perms=$(stat -f %Lp "$CONFIG_FILE" 2>/dev/null || stat -c %a "$CONFIG_FILE" 2>/dev/null || echo "600")
  if [ "${cfg_perms#?}" != "00" ]; then
    chmod 600 "$CONFIG_FILE"
    row "$C_OK" "✓" "config-perms" "tightened ~/.config/muxcode/config to 600 (held secrets group/other-readable)"
  fi
fi

# --- Diagram renderers (plan-agent diagram authoring) ---
# scripts/render-diagram.sh renders draw.io / Mermaid diagrams to SVG/PNG for
# embedding into docs, Jira, and Confluence. Both degrade gracefully.
if command -v mmdc >/dev/null 2>&1; then
  row "$C_OK" "✓" "mmdc" "Mermaid diagrams"
else
  row "$C_DIM" "·" "mmdc" "not found (optional — Mermaid diagrams)"
  if ask "Install Mermaid CLI (mmdc)?" N; then
    run_spinner "Installing @mermaid-js/mermaid-cli..." npm install -g @mermaid-js/mermaid-cli \
      && ok "mmdc installed" \
      || warn "Install manually: npm install -g @mermaid-js/mermaid-cli"
  fi
fi

# The macOS cask installs the binary inside the app bundle (not on PATH);
# scripts/render-diagram.sh auto-discovers it there, so no PATH surgery needed.
if command -v drawio >/dev/null 2>&1 \
   || [ -x "/Applications/draw.io.app/Contents/MacOS/draw.io" ] \
   || [ -x "$HOME/Applications/draw.io.app/Contents/MacOS/draw.io" ]; then
  row "$C_OK" "✓" "drawio" "AWS / draw.io diagrams"
else
  row "$C_DIM" "·" "drawio" "not found (optional — architecture diagrams)"
  if ask "Install draw.io desktop?" N; then
    # Foreground: a cask install may prompt for a sudo password.
    if brew install --cask drawio; then
      ok "draw.io installed"
    else
      warn "Install manually: brew install --cask drawio"
    fi
  fi
fi

# ─────────────────────────────────────────────────────────────────────────────
step "PATH"
# ─────────────────────────────────────────────────────────────────────────────

mkdir -p "$HOME/.local/bin"
if [[ ":$PATH:" != *":$HOME/.local/bin:"* ]]; then
  warn "~/.local/bin is not in your PATH"
  profile=""
  case "$(basename "${SHELL:-bash}")" in
    zsh)  profile="$HOME/.zshrc" ;;
    bash) [ -f "$HOME/.bash_profile" ] && profile="$HOME/.bash_profile" || profile="$HOME/.bashrc" ;;
    fish) profile="" ;;
  esac
  path_line='export PATH="$HOME/.local/bin:$PATH"'
  if [ -n "$profile" ] && ask "Add it to $(basename "$profile")?" Y; then
    if grep -qF '.local/bin' "$profile" 2>/dev/null; then
      ok "$(basename "$profile") already references ~/.local/bin"
    else
      printf '\n# Added by the muxcode installer\n%s\n' "$path_line" >> "$profile"
      ok "Added to $profile"
      note "run: source $profile"
    fi
  else
    note "Add to your shell profile:  $path_line"
  fi
fi
# Export for the remainder of this run so build.sh and the smoke test below
# resolve the freshly installed binary even before the user reloads a shell.
export PATH="$HOME/.local/bin:$PATH"
ok "~/.local/bin ready"

# ─────────────────────────────────────────────────────────────────────────────
step "Build and install"
# ─────────────────────────────────────────────────────────────────────────────

if MUXCODE_SKIP_TMUX_RESTART=1 run_spinner "Compiling Go binaries and installing..." "$REPO_DIR/build.sh"; then
  ok "Binary, agents, skills, and configs installed"
else
  warn "Build failed — last lines:"
  tail -15 "$INSTALL_LOG" | sed 's/^/      /'
  fail "Fix the build error above and re-run. Full log: $INSTALL_LOG"
fi

# ─────────────────────────────────────────────────────────────────────────────
step "Editor and multiplexer"
# ─────────────────────────────────────────────────────────────────────────────

# --- tmux ---
TMUX_CONF="$HOME/.tmux.conf"
TMUX_SOURCE_LINE="source-file ~/.config/muxcode/tmux.conf"

if [ -f "$TMUX_CONF" ]; then
  if grep -qF "muxcode/tmux.conf" "$TMUX_CONF"; then
    ok "tmux already configured"
  else
    tmpfile=$(mktemp)
    if grep -q "tpm/tpm" "$TMUX_CONF"; then
      # Insert before TPM plugin init
      awk -v line="$TMUX_SOURCE_LINE" '/tpm\/tpm/ { if (done == 0) { print "# Muxcode: multi-agent coding environment"; print line; print ""; done=1 } } { print }' "$TMUX_CONF" > "$tmpfile"
    else
      cp "$TMUX_CONF" "$tmpfile"
      printf '\n# Muxcode: multi-agent coding environment\n%s\n' "$TMUX_SOURCE_LINE" >> "$tmpfile"
    fi
    mv "$tmpfile" "$TMUX_CONF"
    ok "Added muxcode source to ~/.tmux.conf"
  fi
else
  printf '# Muxcode: multi-agent coding environment\n%s\n' "$TMUX_SOURCE_LINE" > "$TMUX_CONF"
  ok "Created ~/.tmux.conf sourcing the muxcode config"
fi

# The tmux server inherits the open-file limit of the process that starts it
# and keeps it for life; at the limit every new pane fails "Too many open files"
# (MUX-254). Each muxcode session holds about 30 panes. muxcode raises its own
# soft limit up to the hard limit (at most 65536) before starting tmux, so only
# a low hard limit, or a server started outside muxcode, needs the user. A
# running server below the minimum is reported here (build.sh is told to skip
# the check, so the outcome is printed) and restarted only with
# MUXCODE_RESTART_TMUX=1, never from inside tmux.
# shellcheck source=scripts/lib/tmux-server-limit.sh
. "$REPO_DIR/scripts/lib/tmux-server-limit.sh"
files_limit_ok() {
  [ "$1" = unlimited ] || { [ "$1" != unknown ] && [ "$1" -ge "$TMUX_SERVER_FILES_MIN" ]; }
}
tmux_files=$(ulimit -Sn 2>/dev/null || echo unknown)
tmux_files_hard=$(ulimit -Hn 2>/dev/null || echo unknown)
if files_limit_ok "$tmux_files"; then
  ok "Open-file limit $tmux_files — enough for several sessions on one tmux server"
elif files_limit_ok "$tmux_files_hard"; then
  ok "Open-file limit $tmux_files (hard $tmux_files_hard) — muxcode raises it for the tmux server it starts"
  note "a tmux server started by a plain tmux command still gets $tmux_files"
else
  warn "Open-file limit $tmux_files — a tmux server started here runs out after a few sessions"
  if [ "$(uname -s)" = Darwin ]; then
    note "raise it: sudo launchctl limit maxfiles 65536 unlimited, then open a new terminal"
  else
    note "raise it: set nofile in /etc/security/limits.conf (or ulimit -n 65536 in your shell profile)"
  fi
  note "a running tmux server keeps the limit it started with — restart it after raising: tmux kill-server"
  note "check a running server: muxcode session status (tmux server: N of M open files)"
fi
tmux_restart=$(restart_low_limit_tmux_server 2>&1)
if [ -n "$tmux_restart" ]; then
  warn "Running tmux server — open-file limit check"
  while IFS= read -r line; do
    note "$line"
  done <<<"$tmux_restart"
fi

# --- Neovim (NVIM_APPNAME=muxcode; personal ~/.config/nvim is never touched) ---
NVIM_CONFIGDIR="$HOME/.config/muxcode/nvim"
install_nvim_config() {
  mkdir -p "$NVIM_CONFIGDIR/plugin"
  cp "$REPO_DIR/config/nvim/init.lua" "$NVIM_CONFIGDIR/init.lua"
  cp "$REPO_DIR/config/nvim/plugin/startscreen.lua" "$NVIM_CONFIGDIR/plugin/startscreen.lua"
  ok "Neovim config installed to ~/.config/muxcode/nvim/"
}

if [ -f "$NVIM_CONFIGDIR/init.lua" ]; then
  note "existing muxcode nvim config found (user extensions in lua/user/ and after/ are preserved)"
  if ask "Overwrite muxcode nvim config?" Y; then
    install_nvim_config
  else
    warn "Skipped nvim config install"
  fi
else
  install_nvim_config
fi

# Clean up old site plugin from pre-NVIM_APPNAME installs
OLD_SITE_PLUGIN="$HOME/.local/share/nvim/site/plugin/muxcode-startscreen.lua"
if [ -f "$OLD_SITE_PLUGIN" ]; then
  rm -f "$OLD_SITE_PLUGIN"
  ok "Removed old start screen from site/plugin"
fi

# ─────────────────────────────────────────────────────────────────────────────
step "Provider configuration"
# ─────────────────────────────────────────────────────────────────────────────

# --- Claude Code hooks ---
if $use_claude; then
  CLAUDE_SETTINGS="$HOME/.claude/settings.json"
  MUXCODE_SETTINGS="$HOME/.config/muxcode/settings.json"

  # A dangling link fails mkdir and cp with a bare "No such file", which under set -e ends the install.
  broken_link=""
  for p in "$HOME/.claude" "$CLAUDE_SETTINGS"; do
    if [ -L "$p" ] && [ ! -e "$p" ]; then
      broken_link="$p"
      break
    fi
  done

  if [ ! -f "$MUXCODE_SETTINGS" ]; then
    warn "Muxcode settings not found at $MUXCODE_SETTINGS"
  elif [ -n "$broken_link" ]; then
    warn "$broken_link is a broken symlink (-> $(readlink "$broken_link")) — muxcode hooks not installed"
    note "remove or fix the link and re-run ./install.sh"
  elif [ ! -f "$CLAUDE_SETTINGS" ]; then
    mkdir -p "$HOME/.claude"
    cp "$MUXCODE_SETTINGS" "$CLAUDE_SETTINGS"
    ok "Created ~/.claude/settings.json with muxcode hooks"
  else
    # The same idempotent merge `make install` runs on every build and upgrade.
    bash "$REPO_DIR/scripts/merge-claude-settings.sh" "$MUXCODE_SETTINGS" "$CLAUDE_SETTINGS" \
      || warn "Could not merge muxcode hooks into ~/.claude/settings.json"
  fi
fi

# --- OpenCode auth ---
if $use_opencode; then
  if [ -n "${ANTHROPIC_API_KEY:-}" ] || [ -n "${OPENAI_API_KEY:-}" ]; then
    ok "OpenCode — API key found"
  else
    warn "OpenCode — no API key detected; agents will fail until configured"
    note 'export ANTHROPIC_API_KEY=sk-ant-...   or   export OPENAI_API_KEY=sk-...'
  fi
fi

# --- Codex auth: subscription login OR API key ---
if $use_codex; then
  codex_config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/codex"
  if [ -n "${OPENAI_API_KEY:-}" ]; then
    ok "Codex CLI — OPENAI_API_KEY found"
  elif [ -d "$codex_config_dir" ] || [ -f "$HOME/.codex/auth.json" ] || [ -f "$HOME/.codexrc" ]; then
    ok "Codex CLI — subscription login detected"
  else
    warn "Codex CLI — no auth detected; agents will fail until configured"
    note "run: codex login    or    export OPENAI_API_KEY=sk-..."
  fi
fi

# --- Antigravity CLI auth: Google sign-in, never an API key ---
if $use_agy; then
  note "Antigravity CLI — sign in before launching an agy agent: agy login"
fi

# --- Gemini CLI auth: API key only — personal Google sign-in no longer works ---
if $use_gemini; then
  if [ -n "${GEMINI_API_KEY:-}" ] || { [ -f "$CONFIG_FILE" ] && grep -qE '^[[:space:]]*(export[[:space:]]+)?GEMINI_API_KEY=' "$CONFIG_FILE"; }; then
    ok "Gemini CLI — GEMINI_API_KEY found"
  else
    warn "Gemini CLI — no GEMINI_API_KEY; gemini agents stop at its sign-in menu until it is set"
    note "export GEMINI_API_KEY=...   or add it to $CONFIG_FILE"
  fi
fi

# --- Default provider in the muxcode config ---
if [ -f "$CONFIG_FILE" ]; then
  # Matches the commented form too. The generated config ships the setting
  # commented out ("Uncomment to force all roles to a single provider"), so an
  # anchored '^MUXCODE_AGENT_CLI=' test missed it and a second install appended
  # an active line — silently overriding the per-role provider defaults.
  if grep -qE '^[[:space:]]*#?[[:space:]]*MUXCODE_AGENT_CLI=' "$CONFIG_FILE"; then
    ok "MUXCODE_AGENT_CLI already present in config"
  else
    printf '\n# Default AI CLI provider (claude, opencode, codex, agy, gemini, local).\n# Uncomment to force all roles to a single provider:\n# MUXCODE_AGENT_CLI=%s\n' "$default_cli" >> "$CONFIG_FILE"
    ok "Added commented MUXCODE_AGENT_CLI=$default_cli to config"
  fi
else
  mkdir -p "$(dirname "$CONFIG_FILE")"
  cat > "$CONFIG_FILE" << EOF
# MuxCode configuration
# See: docs/configuration.md

# Default AI CLI provider — overrides built-in role defaults.
# Built-in defaults: build/test/watch/review/analyze/research → codex
#   (claude when codex is not installed), every other role → claude.
# Uncomment to force all roles to a single provider:
# MUXCODE_AGENT_CLI=$default_cli

# Per-role overrides (uncomment to customize):
# MUXCODE_REVIEW_CLI=claude
# MUXCODE_BUILD_MODEL=gpt-6.2-sol
EOF
  ok "Created config at ~/.config/muxcode/config"
fi

# ─────────────────────────────────────────────────────────────────────────────
step "Issue tracker"
# ─────────────────────────────────────────────────────────────────────────────

# The plan agent works Jira and Confluence through `muxcode atlassian`, which
# needs JIRA_BASE_URL, JIRA_USER_EMAIL and JIRA_API_TOKEN, and GitHub issues
# through a signed-in `gh`. Missing either surfaced only mid-session, as a
# refused tracker request, so the installer sets them up here. Unattended runs
# only report: setup needs a secret or a browser sign-in.

# jira_setting <KEY> — the exported value, which muxcode prefers, else the config's.
jira_setting() {
  if [ -n "${!1:-}" ]; then printf '%s' "${!1}"; else config_value "$1"; fi
}

jira_ready() {
  [ -n "$(jira_setting JIRA_BASE_URL)" ] && [ -n "$(jira_setting JIRA_USER_EMAIL)" ] \
    && [ -n "$(jira_setting JIRA_API_TOKEN)" ]
}

gh_ready() { command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; }

# jira_verify <site-url> <email> <token> — echoes the account's display name,
# or why the sign-in failed. Success needs a completed transfer, HTTP 200 and a
# JSON body naming an accountId: an SSO or proxy login page also answers 200.
# The credentials reach curl on stdin (-K -), never argv, which other local
# users can read through ps.
jira_verify() {
  local body code name
  body="$(mktemp)" || { echo "could not create a temp file"; return 1; }
  if ! code=$(printf 'user = "%s:%s"\n' "$2" "$3" \
      | curl -s --proto '=https' --max-time 15 -o "$body" -w '%{http_code}' -K - \
          -H 'Accept: application/json' "$1/rest/api/3/myself" 2>/dev/null); then
    rm -f "$body"
    echo "no answer from $1"
    return 1
  fi
  if [ "$code" = "200" ] && jq -e '.accountId | strings | length > 0' "$body" >/dev/null 2>&1; then
    name="$(jq -r '.displayName // "your account"' "$body")"
    rm -f "$body"
    echo "$name"
    return 0
  fi
  rm -f "$body"
  case "$code" in
    200)     echo "HTTP 200 but no Jira account in the reply — is $1 behind an SSO or proxy page?" ;;
    401|403) echo "HTTP $code — Jira rejected the email or API token" ;;
    404)     echo "HTTP 404 — $1 does not look like a Jira Cloud site" ;;
    *)       echo "HTTP $code from $1" ;;
  esac
  return 1
}

# The current token is offered for reuse only when the entered URL matches the
# URL from the token's own source — the shell environment or the config file,
# each read as a pair. Reusing it anywhere else would send one site's
# credential to another host during verification and save it against that
# host; a token whose source holds no URL is never reused.
configure_jira() {
  local url cur_url tok_url email token cur_token result v
  cur_url="$(jira_setting JIRA_BASE_URL)"
  cur_url="${cur_url%/}"
  url="$(ask_value "Jira site URL (https://<org>.atlassian.net)" "$cur_url")"
  url="${url%/}"
  case "$url" in ""|*://*) ;; *) url="https://$url" ;; esac
  email="$(jira_setting JIRA_USER_EMAIL)"
  [ -n "$email" ] || email="$(git config --global user.email 2>/dev/null || true)"
  email="$(ask_value "Atlassian account email" "$email")"
  if [ -n "${JIRA_API_TOKEN:-}" ]; then
    tok_url="${JIRA_BASE_URL:-}"
  else
    tok_url="$(config_value JIRA_BASE_URL)"
  fi
  tok_url="${tok_url%/}"
  cur_token=""
  if [ -n "$tok_url" ] && [ "$url" = "$tok_url" ]; then
    cur_token="$(jira_setting JIRA_API_TOKEN)"
  fi
  note "API tokens: https://id.atlassian.com/manage-profile/security/api-tokens"
  token="$(ask_secret "Jira API token${cur_token:+ (blank keeps the current one)}:")"
  token="${token:-$cur_token}"

  if [ -z "$url" ] || [ -z "$email" ] || [ -z "$token" ]; then
    warn "Jira needs a site URL, an email and an API token — nothing saved"
    return
  fi
  case "$url" in
    https://*) ;;
    *) warn "The Jira URL must use https:// — the API token would travel in the clear; nothing saved"
       return ;;
  esac
  for v in "$url" "$email" "$token"; do
    if ! config_value_ok "$v"; then
      warn "A Jira value holds a quote, backslash, \$ or backtick — nothing saved"
      return
    fi
  done

  if result="$(jira_verify "$url" "$email" "$token")"; then
    row "$C_OK" "✓" "jira" "signed in as $result"
  else
    row "$C_WARN" "!" "jira" "$result"
    if ! ask "Save these Jira settings anyway?" N; then
      note "nothing saved"
      return
    fi
  fi
  if ! set_config_values \
      "Jira and Confluence (plan agent, muxcode atlassian). CONFLUENCE_BASE_URL defaults to JIRA_BASE_URL." \
      JIRA_BASE_URL "$url" JIRA_USER_EMAIL "$email" JIRA_API_TOKEN "$token"; then
    warn "Could not write ~/.config/muxcode/config — Jira settings not saved"
    return
  fi
  ok "Jira settings saved to ~/.config/muxcode/config (chmod 600)"
  if [ -n "${JIRA_BASE_URL:-}${JIRA_USER_EMAIL:-}${JIRA_API_TOKEN:-}" ]; then
    note "JIRA_* exported in your shell still override the config file"
  fi
}

configure_github() {
  local pkg
  if ! command -v gh >/dev/null 2>&1; then
    pkg="$(pkg_name_for gh)"
    if $INSTALL_DEPS && [ -n "${PKG_MGR:-}" ] && [ -n "$pkg" ] \
        && ask "Install the GitHub CLI (gh) via $PKG_MGR?" Y; then
      $PKG_INSTALL "$pkg" || warn "gh install failed"
    fi
    if ! command -v gh >/dev/null 2>&1; then
      warn "gh not installed — GitHub issues unavailable"
      note "install from https://cli.github.com, then run: gh auth login"
      return
    fi
  fi
  if gh_ready; then
    row "$C_OK" "✓" "gh" "signed in"
    return
  fi
  info "Signing in to GitHub — gh asks its own questions"
  gh auth login || true
  if gh_ready; then
    ok "GitHub CLI signed in"
  else
    warn "gh is not signed in — GitHub issues unavailable"
    note "run: gh auth login"
  fi
}

jira_ok=false
gh_ok=false
if jira_ready; then
  jira_ok=true
  row "$C_OK" "✓" "jira" "configured for $(jira_setting JIRA_BASE_URL)"
else
  row "$C_DIM" "·" "jira" "not configured"
fi
if gh_ready; then
  gh_ok=true
  row "$C_OK" "✓" "gh" "signed in (GitHub issues ready)"
elif command -v gh >/dev/null 2>&1; then
  row "$C_DIM" "·" "gh" "not signed in"
else
  row "$C_DIM" "·" "gh" "not installed"
fi

if $jira_ok && $gh_ok; then tracker_idx=3
elif $jira_ok;         then tracker_idx=1
elif $gh_ok;           then tracker_idx=2
else                        tracker_idx=4
fi

if ! $INTERACTIVE; then
  if ! $jira_ok && ! $gh_ok; then
    note "set up later: re-run ./install.sh, or add JIRA_* to ~/.config/muxcode/config and run gh auth login"
  fi
else
  echo ""
  printf '    %s1%s  %-14s %s(stories, Confluence)%s\n' "$C_KEY" "$NC" "Jira"          "$C_DIM" "$NC"
  printf '    %s2%s  %-14s %s(via the gh CLI)%s\n'      "$C_KEY" "$NC" "GitHub issues" "$C_DIM" "$NC"
  printf '    %s3%s  %-14s\n'                           "$C_KEY" "$NC" "Both"
  printf '    %s4%s  %-14s %s(skip)%s\n'                "$C_KEY" "$NC" "Neither"       "$C_DIM" "$NC"
  echo ""
  while true; do
    tracker="$(ask_value "Which issue tracker do you use?" "$tracker_idx")"
    case "$tracker" in
      1|2|3|4) break ;;
      *) warn "Enter 1, 2, 3, or 4." ;;
    esac
  done
  case "$tracker" in
    1|3)
      if ! $jira_ok || ask "Jira is already configured — update it?" N; then
        configure_jira
      fi
      ;;
  esac
  case "$tracker" in
    2|3) configure_github ;;
  esac
fi

# ─────────────────────────────────────────────────────────────────────────────
step "Projects directory"
# ─────────────────────────────────────────────────────────────────────────────

# The new-session picker walks MUXCODE_PROJECTS_DIR for git repos, to
# MUXCODE_SCAN_DEPTH (3). Unset, it walks all of $HOME, which makes the picker
# slow to open, so the installer asks where the projects live. Unattended runs
# only report.

# projects_dir_guess — the first conventional projects directory that exists.
projects_dir_guess() {
  local d
  for d in Repos repos Projects projects Code code src dev workspace; do
    if [ -d "$HOME/$d" ]; then
      printf '%s' "$HOME/$d"
      return 0
    fi
  done
  return 0
}

# expand_projects_dirs <LIST> — the comma-separated LIST trimmed, with a
# trailing slash dropped, a leading ~ replaced by $HOME and a relative entry
# taken from $HOME: the stored value may not hold a `$`, the launcher expands
# no `~`, and it would resolve a relative entry against wherever it starts.
expand_projects_dirs() {
  local entry out="" parts=()
  IFS=, read -ra parts <<<"$1" || true
  for entry in "${parts[@]+"${parts[@]}"}"; do
    entry="$(printf '%s' "$entry" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
    [ -n "$entry" ] || continue
    case "$entry" in
      "~") entry="$HOME" ;;
      "~/"*) entry="$HOME/${entry#\~/}" ;;
      /*) ;;
      *) entry="$HOME/$entry" ;;
    esac
    [ "$entry" = / ] || entry="${entry%/}"
    out="${out:+$out,}$entry"
  done
  printf '%s' "$out"
}

# missing_projects_dirs <LIST> — the entries of LIST that are not directories.
missing_projects_dirs() {
  local entry out="" parts=()
  IFS=, read -ra parts <<<"$1" || true
  for entry in "${parts[@]+"${parts[@]}"}"; do
    [ -d "$entry" ] || out="${out:+$out, }$entry"
  done
  printf '%s' "$out"
}

cur_projects="$(config_value MUXCODE_PROJECTS_DIR)"
if [ -n "${MUXCODE_PROJECTS_DIR:-}" ]; then
  row "$C_OK" "✓" "projects" "$MUXCODE_PROJECTS_DIR (exported in your shell)"
elif [ -n "$cur_projects" ]; then
  row "$C_OK" "✓" "projects" "$cur_projects"
else
  row "$C_DIM" "·" "projects" "not set — the new-session picker scans all of ~, slowly"
fi

if ! $INTERACTIVE; then
  if [ -z "${MUXCODE_PROJECTS_DIR:-}$cur_projects" ]; then
    note "set later: re-run ./install.sh, or add MUXCODE_PROJECTS_DIR=\"$HOME/<dir>\" to ~/.config/muxcode/config"
  fi
else
  projects_default="${MUXCODE_PROJECTS_DIR:-${cur_projects:-$(projects_dir_guess)}}"
  [ -n "$projects_default" ] || projects_default="$HOME"
  projects_dirs="$(expand_projects_dirs "$(ask_value "Where do your projects live? (comma-separated; the picker scans only these)" "$projects_default")")"
  projects_missing="$(missing_projects_dirs "$projects_dirs")"
  if [ -z "$projects_dirs" ]; then
    note "nothing saved"
  elif [ "$projects_dirs" = "$cur_projects" ]; then
    ok "Projects directory unchanged"
  elif ! config_value_ok "$projects_dirs"; then
    warn "The path holds a quote, backslash, \$ or backtick — nothing saved"
  elif [ -n "$projects_missing" ] && ! ask "Not a directory: $projects_missing — save anyway?" N; then
    note "nothing saved"
  elif ! set_config_values \
      "Directories the new-session picker scans for git projects (comma-separated)." \
      MUXCODE_PROJECTS_DIR "$projects_dirs"; then
    warn "Could not write ~/.config/muxcode/config — projects directory not saved"
  else
    ok "Projects directory saved: $projects_dirs"
    if [ "$projects_dirs" = "$HOME" ]; then
      note "scanning all of ~ is what makes the picker slow — a narrower directory opens it faster"
    fi
    if [ -n "${MUXCODE_PROJECTS_DIR:-}" ]; then
      note "MUXCODE_PROJECTS_DIR exported in your shell still overrides the config file"
    fi
  fi
fi

# ─────────────────────────────────────────────────────────────────────────────
step "Verify"
# ─────────────────────────────────────────────────────────────────────────────

verify_failed=false
if ! command -v muxcode >/dev/null 2>&1; then
  warn "muxcode not found on PATH — open a new shell, or source your profile"
  verify_failed=true
elif installed=$(muxcode version 2>/dev/null); then
  ok "muxcode runs correctly: $installed"
else
  warn "muxcode is on PATH but 'muxcode version' failed"
  verify_failed=true
fi

for f in "$HOME/.config/muxcode/agents" "$HOME/.config/muxcode/skills" "$HOME/.config/muxcode/tmux.conf"; do
  [ -e "$f" ] || { warn "missing: $f"; verify_failed=true; }
done
$verify_failed || ok "Installed files present"

# ─────────────────────────────────────────────────────────────────────────────
# Summary
# ─────────────────────────────────────────────────────────────────────────────

echo ""
if $verify_failed; then
  printf '  %s%sInstalled with warnings%s\n' "$C_WARN" "$BOLD" "$NC"
else
  printf '  %s%sInstallation complete%s\n' "$C_OK" "$BOLD" "$NC"
fi
echo ""

$use_claude   && row "$C_OK" "✓" "Claude Code" "$([ "$default_cli" = claude ]   && echo 'default' || echo 'available')"
$use_opencode && row "$C_OK" "✓" "OpenCode"    "$([ "$default_cli" = opencode ] && echo 'default' || echo 'available')"
$use_codex    && row "$C_OK" "✓" "Codex CLI"   "$([ "$default_cli" = codex ]    && echo 'default' || echo 'available')"
$use_agy      && row "$C_OK" "✓" "Antigravity CLI" "$([ "$default_cli" = agy ] && echo 'default' || echo 'available')"
$use_gemini   && row "$C_OK" "✓" "Gemini CLI"  "$([ "$default_cli" = gemini ]   && echo 'default' || echo 'available')"

echo ""
printf '  %sNext steps%s\n' "$BOLD" "$NC"
printf '    %s1%s  Launch a session      %smuxcode%s\n'                       "$C_KEY" "$NC" "$C_DIM" "$NC"
printf '    %s2%s  Edit config           %s$EDITOR ~/.config/muxcode/config%s\n' "$C_KEY" "$NC" "$C_DIM" "$NC"
if $use_opencode || $use_codex || $use_agy || $use_gemini; then
  printf '    %s3%s  Per-role provider     %sMUXCODE_BUILD_CLI=opencode muxcode%s\n' "$C_KEY" "$NC" "$C_DIM" "$NC"
fi
echo ""

if [ -s "$INSTALL_LOG" ]; then
  note "install log: $INSTALL_LOG"
else
  rm -f "$INSTALL_LOG"
fi
