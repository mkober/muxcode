package bus

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KnownRoles lists all valid agent roles.
// Extended at runtime via MUXCODE_ROLES env var (comma-separated).
var KnownRoles = []string{
	"plan", "edit", "build", "test", "review",
	"deploy", "run", "commit", "analyze",
	"docs", "research", "watch", "pr-read",
	"webhook", "api", "auto", "serve", "prompt",
}

// splitLeftWindows lists windows that have a dedicated tool in the left pane.
// LaunchSession() always puts the agent in pane 1 (right) for all windows,
// so this map is used only for informational purposes.
// Override via MUXCODE_SPLIT_LEFT env var (space-separated).
var splitLeftWindows = map[string]bool{
	"plan":    true,
	"edit":    true,
	"build":   true,
	"test":    true,
	"review":  true,
	"deploy":  true,
	"analyze": true,
	"commit":  true,
	"watch":   true,
	"serve":   true,
}

func init() {
	// Extend KnownRoles from env
	if extra := os.Getenv("MUXCODE_ROLES"); extra != "" {
		for _, r := range strings.Split(extra, ",") {
			r = strings.TrimSpace(r)
			if r != "" && !IsKnownRole(r) {
				KnownRoles = append(KnownRoles, r)
			}
		}
	}

	// Override split-left windows from env
	if v := os.Getenv("MUXCODE_SPLIT_LEFT"); v != "" {
		splitLeftWindows = make(map[string]bool)
		for _, w := range strings.Fields(v) {
			splitLeftWindows[w] = true
		}
	}
}

// IsSplitLeft returns true if the window has a left pane (agent in pane 1).
func IsSplitLeft(window string) bool {
	return splitLeftWindows[window]
}

// PaneTarget returns the tmux pane target string for a role's agent,
// resolved by identity (see ResolvePane) rather than by index. Hosted
// roles resolve to their host window (e.g. "docs" → "edit"). On
// resolution failure the returned target carries a non-index sentinel
// that tmux rejects — the follow-up command errors instead of typing
// keystrokes into whatever pane occupies an index. Callers that need
// the error itself use ResolvePaneTarget.
func PaneTarget(session, role string) string {
	return PaneTargetForWindow(session, WindowForRole(role), PaneTagAgent)
}

// BusSession returns the current bus session name.
// Checks BUS_SESSION env, SESSION env, tmux session name, then defaults to "default".
func BusSession() string {
	if v := os.Getenv("BUS_SESSION"); v != "" {
		return v
	}
	if v := os.Getenv("SESSION"); v != "" {
		return v
	}
	if v := tmuxVar("#S"); v != "" {
		return v
	}
	return "default"
}

// BusRole returns the current agent role.
// Checks AGENT_ROLE env, BUS_ROLE env, tmux window name, then defaults to "unknown".
func BusRole() string {
	var role string
	if v := os.Getenv("AGENT_ROLE"); v != "" {
		role = v
	} else if v := os.Getenv("BUS_ROLE"); v != "" {
		role = v
	} else if v := tmuxVar("#W"); v != "" {
		role = v
	} else {
		return "unknown"
	}
	return NormalizeBusRole(role)
}

// ActorUser is the actor BusActor reports for a human at a shell.
const ActorUser = "user"

// ActorUnknown is what BusActorVerified reports when it cannot establish who is
// acting. It is deliberately not ActorUser: callers gating on humanness must
// refuse it.
const ActorUnknown = "unknown"

// BusActor names who initiated a command, distinguishing an agent process from
// a human at a shell.
//
// Unlike BusRole it deliberately does not fall back to the tmux window name.
// Agent identity is always set explicitly — LaunchConfig exports AGENT_ROLE for
// every launched agent (bus/launch.go), the harness sets it on every tool exec
// (harness/bus.go), and spawn roles set it in the launch string (bus/spawn.go) —
// so a process without it is a person, even when their shell sits inside an
// agent's window. Reporting that window is the misattribution this exists to
// avoid: it files a user's manual command under whichever agent happens to own
// the pane they typed in, which is the opposite of the attribution the caller
// asked for.
func BusActor() string {
	if v := os.Getenv("AGENT_ROLE"); v != "" {
		return NormalizeBusRole(v)
	}
	if v := os.Getenv("BUS_ROLE"); v != "" {
		return NormalizeBusRole(v)
	}
	return ActorUser
}

// agentRuntimeNames are the argv[0] basenames that mean "an agent runtime",
// used to recognize an agent by ancestry when its environment claims it is not.
var agentRuntimeNames = map[string]bool{
	"claude":              true,
	"opencode":            true,
	"codex":               true,
	"agy":                 true,
	"gemini":              true,
	"muxcode-llm-harness": true,
}

// BusActorVerified names who initiated a command for decisions that turn on the
// answer, as opposed to BusActor which records it.
//
// BusActor reads a missing AGENT_ROLE as a person. That is right for
// attribution and inverted for authorization: it makes absence of evidence into
// evidence, so `env -u AGENT_ROLE muxcode ...` presents an agent as a human.
// This consults the process ancestry, which a process cannot rewrite for
// itself — an agent's tool call runs under its own CLI, so the chain names it
// even when the environment does not.
//
// Ancestry is only ever used to overrule a claim of humanness; a set
// AGENT_ROLE is believed as given. A person's shell does not descend from an
// agent runtime — an agent's pane is busy running that agent — so this does not
// reintroduce the pane misattribution BusActor exists to avoid.
//
// It fails closed: when the process table cannot be read the answer is
// ActorUnknown, never ActorUser. Reading a failed probe as a person would hand
// back the whole bypass, because `ps` is resolved through PATH — an agent need
// not break the probe, only supply one that fails. A stuck gate is recoverable;
// an agent releasing its own unverified work is not.
//
// This is a cost, not a boundary. Anything that can run a shell can write the
// approval marker it guards directly; what it removes is the cheap shortcut,
// leaving forgery, which the tool-profile guard is the thing that denies.
func BusActorVerified() string {
	if actor := BusActor(); actor != ActorUser {
		return actor
	}
	name, err := agentRuntimeAncestor()
	if err != nil {
		return ActorUnknown
	}
	if name != "" {
		return name
	}
	return ActorUser
}

// agentRuntimeAncestor returns the name of the nearest agent runtime among this
// process's ancestors, or "" when there is none. An unreadable process table is
// an error rather than an absence: the caller must not read "could not tell"
// as "no agent above me".
func agentRuntimeAncestor() (string, error) {
	out, err := psListRunner()
	if err != nil {
		return "", err
	}
	parent := map[int]int{}
	name := map[int]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		parent[pid] = ppid
		name[pid] = filepath.Base(f[2])
	}
	// Hop cap: a corrupt table can describe a cycle, and this runs on a path
	// that must not hang.
	for pid, hops := os.Getpid(), 0; pid > 1 && hops < 64; pid, hops = parent[pid], hops+1 {
		if agentRuntimeNames[name[pid]] {
			return name[pid], nil
		}
	}
	return "", nil
}

// busDirOverride, when non-empty, replaces the default base for BusDir. Used
// by tests to isolate bus directories in t.TempDir() instead of the real
// state directory. Set via SetBusDirBase / ResetBusDirBase.
var busDirOverride string

// SetBusDirBase overrides the base directory for BusDir. When set, BusDir
// returns baseDir/muxcode-bus-{session}.
// Intended for tests only — production code should never call this.
func SetBusDirBase(baseDir string) {
	busDirOverride = baseDir
}

// ResetBusDirBase clears the BusDir override, restoring the default base.
func ResetBusDirBase() {
	busDirOverride = ""
}

// BusDirBaseEnv relocates every bus directory, and the cross-session scans
// over them (DiscoverSessions, CleanupStale), to an absolute base. Integration
// fixtures use it so their processes neither see nor are seen by real
// sessions — a mass-exit correlation scan reads every bus directory it can
// discover.
const BusDirBaseEnv = "MUXCODE_BUS_BASE"

// BusDirEnv carries the resolved bus directory into every pane the launcher
// creates, beside BUS_SESSION, so scripts read it instead of computing it.
const BusDirEnv = "MUXCODE_BUS_DIR"

// busBaseEnvPairs returns the bus-base inputs exported with a value — the
// variables BusDir resolves from. BusDirEnv alone does not carry them: muxcode
// recomputes the directory from these, so a process started later in tmux
// without them resolves a different bus.
func busBaseEnvPairs() [][2]string {
	pairs, _ := busBaseEnvPlan()
	return pairs
}

// busBaseEnvPlan splits the bus-base inputs into values to set and keys to
// blank, so a stale value already in the tmux environment can never override
// this process's own resolution. No key is unset: removing a session key
// exposes the server's global environment, and `new-session -e` cannot remove
// one at all.
//
// MUXCODE_BUS_BASE is set when absolute here, else blanked — only muxcode
// reads it, and BusDir ignores an empty value. XDG_STATE_HOME is never blanked
// (MUX-237): Neovim reads an empty value as a relative path, so every nvim
// opened in a pane wrote its shada, logs and undo files — one for
// ~/.aws/credentials among them — under its working directory. It is set to
// the state base this process resolved (stateBase), and left out only when no
// home resolves, where StateDir refuses too.
func busBaseEnvPlan() (set [][2]string, blank []string) {
	if v := os.Getenv(BusDirBaseEnv); filepath.IsAbs(v) {
		set = append(set, [2]string{BusDirBaseEnv, v})
	} else {
		blank = append(blank, BusDirBaseEnv)
	}
	if base, err := stateBase(); err == nil {
		set = append(set, [2]string{"XDG_STATE_HOME", base})
	}
	return set, blank
}

// ExportBusBaseEnv makes the tmux session environment carry exactly the
// bus-base inputs of this process beside BusDirEnv, so panes created later
// resolve the same bus directory as the process that launched the session.
func ExportBusBaseEnv(session string) {
	set, blank := busBaseEnvPlan()
	for _, p := range set {
		_ = TmuxSetEnv(session, p[0], p[1])
	}
	for _, key := range blank {
		_ = TmuxSetEnv(session, key, "")
	}
}

// ExportSessionBusEnv is the daemon's start-time export of BusDirEnv and the
// bus-base inputs into the tmux session. It is how an install reaches a
// running session: one launched before MUX-208 lacks BusDirEnv, and one
// launched before MUX-237 holds an empty XDG_STATE_HOME — every pane created
// after the daemon restarts on the new binary gets the corrected values,
// while panes already open keep the environment they started with. Before
// the launcher has created the session the tmux calls fail harmlessly.
func ExportSessionBusEnv(session string) {
	_ = TmuxSetEnv(session, BusDirEnv, BusDir(session))
	ExportBusBaseEnv(session)
}

// busBaseEnvArgs is the `KEY=VAL` form of BusDirEnv and every bus-base input,
// blanks included, for `new-session -e`: the first window's shell starts with
// the session, before any set-environment call could reach it.
func busBaseEnvArgs(session string) []string {
	args := []string{BusDirEnv + "=" + BusDir(session)}
	set, blank := busBaseEnvPlan()
	for _, p := range set {
		args = append(args, p[0]+"="+p[1])
	}
	for _, key := range blank {
		args = append(args, key+"=")
	}
	return args
}

// LegacyBusDirBase is where bus directories lived before MUX-208. macOS's
// tmp_cleaner deletes files there untouched for three days, which is why the
// default moved; it is read only to migrate and to clean up.
const LegacyBusDirBase = "/tmp"

// StateDir is muxcode's per-user state root: an absolute $XDG_STATE_HOME's
// muxcode/, else ~/.local/state/muxcode. It panics when the home directory
// cannot be resolved — falling back to /tmp would reintroduce MUX-208.
func StateDir() string {
	dir, err := stateDir()
	if err != nil {
		panic(err.Error())
	}
	return dir
}

func stateDir() (string, error) {
	base, err := stateBase()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "muxcode"), nil
}

// stateBase is the XDG state base StateDir sits beneath: an absolute
// $XDG_STATE_HOME as given, else the specification's default
// $HOME/.local/state. Empty and relative values are ignored.
func stateBase() (string, error) {
	if x := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
		return x, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", fmt.Errorf("muxcode: cannot resolve the state directory (set HOME or an absolute XDG_STATE_HOME): %v", err)
	}
	return filepath.Join(home, ".local", "state"), nil
}

// busDirBaseOverridden reports whether a test override or MUXCODE_BUS_BASE
// replaces the default base — the cases migration and the /tmp scans skip.
func busDirBaseOverridden() bool {
	return busDirOverride != "" || filepath.IsAbs(os.Getenv(BusDirBaseEnv))
}

// BusDirBase is the directory holding muxcode-bus-{session} dirs: the test
// override, else an absolute MUXCODE_BUS_BASE, else StateDir()/bus. Never
// /tmp by default (MUX-208).
func BusDirBase() string {
	base, err := busDirBase()
	if err != nil {
		panic(err.Error())
	}
	return base
}

// busDirBase is BusDirBase reporting an unresolvable home as an error, for
// callers that drop what they cannot resolve rather than fail.
func busDirBase() (string, error) {
	if busDirOverride != "" {
		return busDirOverride, nil
	}
	if v := os.Getenv(BusDirBaseEnv); filepath.IsAbs(v) {
		return v, nil
	}
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "bus"), nil
}

// BusDir returns the bus directory for a session. On the default base the
// first resolution in a process moves a pre-MUX-208 /tmp directory into place
// (migrateLegacyBusDirOnce), so a process started from a new binary never
// creates an empty bus beside a session's real state.
func BusDir(session string) string {
	dir := filepath.Join(BusDirBase(), "muxcode-bus-"+session)
	migrateLegacyBusDirOnce(session)
	return dir
}

// InboxPath returns the inbox file path for a role in a session.
func InboxPath(session, role string) string {
	return filepath.Join(BusDir(session), "inbox", role+".jsonl")
}

// LockPath returns the lock file path for a role in a session.
func LockPath(session, role string) string {
	return filepath.Join(BusDir(session), "lock", role+".lock")
}

// LogPath returns the log file path for a session.
func LogPath(session string) string {
	return filepath.Join(BusDir(session), "log.jsonl")
}

// MemoryDirEnv names the project memory directory; the launcher exports it,
// absolute, beside BusDirEnv.
const MemoryDirEnv = "BUS_MEMORY_DIR"

// ErrNoMemoryRoot reports that no project memory directory resolves: neither
// MemoryDirEnv nor a git checkout around the working directory names one.
var ErrNoMemoryRoot = errors.New("no project memory directory: not inside a git checkout and " +
	MemoryDirEnv + " is unset — set " + MemoryDirEnv + " to an absolute path")

// ErrRelativeMemoryDir reports a MemoryDirEnv that is not absolute: resolved
// against each caller's working directory it would split memory again.
var ErrRelativeMemoryDir = errors.New(MemoryDirEnv + " must be an absolute path")

// ProjectMemoryDir is the one answer to where project memory lives (MUX-223):
// an absolute MemoryDirEnv, else `.muxcode/memory` at the main checkout's root
// around the working directory (MainCheckoutRoot), else ErrNoMemoryRoot; a
// relative MemoryDirEnv is ErrRelativeMemoryDir. Never a path relative to the
// working directory: run from a subdirectory, the old `.muxcode/memory`
// default stranded session summaries where restore never reads.
func ProjectMemoryDir() (string, error) {
	if v := os.Getenv(MemoryDirEnv); v != "" {
		if !filepath.IsAbs(v) {
			return "", fmt.Errorf("%w, got %q", ErrRelativeMemoryDir, v)
		}
		return filepath.Clean(v), nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("%w (working directory: %v)", ErrNoMemoryRoot, err)
	}
	if root, ok := MainCheckoutRoot(wd); ok {
		return filepath.Join(root, ".muxcode", "memory"), nil
	}
	return "", ErrNoMemoryRoot
}

// MemoryDir returns ProjectMemoryDir's answer, or "" when none resolves. The
// path helpers below return "" with it, and a read of "" fails as not-exist,
// so readers fall back to global memory alone; writers must ask
// ProjectMemoryDir for the error.
func MemoryDir() string {
	dir, err := ProjectMemoryDir()
	if err != nil {
		return ""
	}
	return dir
}

// MemoryPath returns the memory file path for a role, or "" (see MemoryDir).
func MemoryPath(role string) string {
	dir := MemoryDir()
	if dir == "" {
		return ""
	}
	if role == "shared" {
		return filepath.Join(dir, "shared.md")
	}
	return filepath.Join(dir, role+".md")
}

// MemoryArchiveDir returns the archive directory for a role's memory files, or
// "" (see MemoryDir).
func MemoryArchiveDir(role string) string {
	dir := MemoryDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, role)
}

// MemoryArchivePath returns the archive file path for a role on a given date,
// or "" (see MemoryDir).
func MemoryArchivePath(role, date string) string {
	dir := MemoryArchiveDir(role)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, date+".md")
}

// LaunchMemoryDir is the absolute project memory directory a session launched
// on projectDir exports as MemoryDirEnv: an already-set MemoryDirEnv, else the
// main checkout's root around projectDir, else projectDir itself — a project
// outside git still has a defined root, and every pane of the session, a
// spawned worker's included, resolves the same one. A MemoryDirEnv inherited
// inside a muxcode pane (MUXCODE=1) is another session's export and ignored,
// or a launch from that pane would write into the other project's memory. A
// relative MemoryDirEnv is ErrRelativeMemoryDir, refusing the launch.
func LaunchMemoryDir(projectDir string) (string, error) {
	if v := os.Getenv(MemoryDirEnv); v != "" && os.Getenv("MUXCODE") == "" {
		if !filepath.IsAbs(v) {
			return "", fmt.Errorf("%w, got %q", ErrRelativeMemoryDir, v)
		}
		return filepath.Clean(v), nil
	}
	root, err := filepath.Abs(projectDir)
	if err != nil {
		root = projectDir
	}
	if r, ok := MainCheckoutRoot(root); ok {
		root = r
	}
	return filepath.Join(root, ".muxcode", "memory"), nil
}

var mainCheckoutRoots sync.Map // dir → string ("" when none)

// MainCheckoutRoot returns the main checkout's root for the git checkout
// holding dir: the parent of `git rev-parse --git-common-dir`, so a worktree
// (a spawn worker's) shares the main checkout's root, where --show-toplevel
// would name the worktree. A common dir not named `.git` (a submodule's, under
// the superproject's `.git/modules`) falls back to --show-toplevel. It never
// walks up to the nearest `.muxcode/`, which would stop at a stranded one.
// Answers are cached per directory for the life of the process.
func MainCheckoutRoot(dir string) (string, bool) {
	if v, ok := mainCheckoutRoots.Load(dir); ok {
		return v.(string), v.(string) != ""
	}
	root := ""
	if out, err := exec.Command("git", "-C", dir, "rev-parse", "--git-common-dir").Output(); err == nil {
		common := strings.TrimSpace(string(out))
		if !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
		if filepath.Base(common) == ".git" {
			root = filepath.Dir(filepath.Clean(common))
		} else if top, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output(); err == nil {
			root = strings.TrimSpace(string(top))
		}
	}
	mainCheckoutRoots.Store(dir, root)
	return root, root != ""
}

// GlobalMemoryDirEnv names the absolute directory that replaces the default
// global memory location; a relative value is ignored.
const GlobalMemoryDirEnv = "BUS_GLOBAL_MEMORY_DIR"

// GlobalMemoryDir returns the user-level global memory directory path:
// $BUS_GLOBAL_MEMORY_DIR when absolute, else ~/.config/muxcode/memory.
//
// The override exists so each package's TestMain can pin it: Init creates this
// directory and ReadContext, search and AllMemoryEntriesWithArchives read it,
// so before MUX-224 every `go test` run created or read the developer's real
// global memory. A relative value is ignored rather than resolved against the
// caller's working directory (the MUX-223 hazard).
func GlobalMemoryDir() string {
	if v := os.Getenv(GlobalMemoryDirEnv); filepath.IsAbs(v) {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "muxcode", "memory")
}

// GlobalMemoryPath returns the global memory file path for a role.
func GlobalMemoryPath(role string) string {
	if role == "shared" {
		return filepath.Join(GlobalMemoryDir(), "shared.md")
	}
	return filepath.Join(GlobalMemoryDir(), role+".md")
}

// GlobalMemoryArchiveDir returns the global archive directory for a role.
func GlobalMemoryArchiveDir(role string) string {
	return filepath.Join(GlobalMemoryDir(), role)
}

// GlobalMemoryArchivePath returns the global archive file path for a role on a date.
func GlobalMemoryArchivePath(role, date string) string {
	return filepath.Join(GlobalMemoryArchiveDir(role), date+".md")
}

// BranchTimePath returns the global, cross-session branch-time ledger file path.
// Resolution: MUXCODE_BRANCH_TIME_FILE (explicit file, used by tests) >
// MUXCODE_CONFIG_DIR/branch-time.json > ~/.config/muxcode/branch-time.json.
func BranchTimePath() string {
	if v := os.Getenv("MUXCODE_BRANCH_TIME_FILE"); v != "" {
		return v
	}
	if v := os.Getenv("MUXCODE_CONFIG_DIR"); v != "" {
		return filepath.Join(v, "branch-time.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "muxcode", "branch-time.json")
}

// RuntimeConfigDir returns the runtime config directory path for a session.
// Override files (per-role CLI/model runtime overrides) are stored here.
// These files are ephemeral — they live under /tmp/ and are cleaned up with the session.
func RuntimeConfigDir(session string) string {
	return filepath.Join(BusDir(session), "config")
}

// BuildHistoryPath returns the build history JSONL file path for a session.
func BuildHistoryPath(session string) string {
	return filepath.Join(BusDir(session), "build-history.jsonl")
}

// TestHistoryPath returns the test history JSONL file path for a session.
func TestHistoryPath(session string) string {
	return filepath.Join(BusDir(session), "test-history.jsonl")
}

// HistoryPath returns the history JSONL file path for any role in a session.
func HistoryPath(session, role string) string {
	return filepath.Join(BusDir(session), role+"-history.jsonl")
}

// PromptHistoryPath returns the prompt-agent transcript JSONL path — the
// session-global record the control pane's Prompt surface renders from
// (MUX-109). Truncated on session re-init like every role history, since
// "prompt" is a KnownRole.
func PromptHistoryPath(session string) string {
	return HistoryPath(session, "prompt")
}

// SkillsDir returns the project-local skills directory path.
// Uses BUS_SKILLS_DIR env if set, otherwise defaults to ".muxcode/skills".
func SkillsDir() string {
	if v := os.Getenv("BUS_SKILLS_DIR"); v != "" {
		return v
	}
	return filepath.Join(".muxcode", "skills")
}

// UserSkillsDir returns the user-level skills directory path.
// Uses MUXCODE_CONFIG_DIR env if set, otherwise defaults to "~/.config/muxcode/skills".
func UserSkillsDir() string {
	if v := os.Getenv("MUXCODE_CONFIG_DIR"); v != "" {
		return filepath.Join(v, "skills")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "muxcode", "skills")
}

// ContextDir returns the project-local context directory path.
// Uses BUS_CONTEXT_DIR env if set, otherwise defaults to ".muxcode/context.d".
func ContextDir() string {
	if v := os.Getenv("BUS_CONTEXT_DIR"); v != "" {
		return v
	}
	return filepath.Join(".muxcode", "context.d")
}

// UserContextDir returns the user-level context directory path.
// Uses MUXCODE_CONFIG_DIR env if set, otherwise defaults to "~/.config/muxcode/context.d".
func UserContextDir() string {
	if v := os.Getenv("MUXCODE_CONFIG_DIR"); v != "" {
		return filepath.Join(v, "context.d")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "muxcode", "context.d")
}

// CronPath returns the cron entries JSONL file path for a session.
func CronPath(session string) string {
	return filepath.Join(BusDir(session), "cron.jsonl")
}

// CronHistoryPath returns the cron execution history JSONL file path for a session.
func CronHistoryPath(session string) string {
	return filepath.Join(BusDir(session), "cron-history.jsonl")
}

// ProcDir returns the process log directory path for a session.
func ProcDir(session string) string {
	return filepath.Join(BusDir(session), "proc")
}

// ProcPath returns the process entries JSONL file path for a session.
func ProcPath(session string) string {
	return filepath.Join(BusDir(session), "proc.jsonl")
}

// ProcLogPath returns the log file path for a specific process in a session.
func ProcLogPath(session, id string) string {
	return filepath.Join(ProcDir(session), id+".log")
}

// SpawnPath returns the spawn entries JSONL file path for a session.
func SpawnPath(session string) string {
	return filepath.Join(BusDir(session), "spawn.jsonl")
}

// ModalDir returns the modal PID directory path for a session.
func ModalDir(session string) string {
	return filepath.Join(BusDir(session), "modals")
}

// ModalPidPath returns the PID file path for a named modal in a session.
func ModalPidPath(session, name string) string {
	return filepath.Join(ModalDir(session), name+".pid")
}

// WebhookPidPath returns the webhook PID file path for a session.
func WebhookPidPath(session string) string {
	return filepath.Join(BusDir(session), "webhook.pid")
}

// WatcherPidPath returns the path to the watcher PID file.
// Deprecated: Use DaemonPidPath instead.
func WatcherPidPath(session string) string {
	return filepath.Join(BusDir(session), "watcher.pid")
}

// DaemonPidPath returns the path to the daemon PID file.
func DaemonPidPath(session string) string {
	return filepath.Join(BusDir(session), "daemon.pid")
}

// DaemonLockPath is the daemon's single-instance flock (AcquireInstanceLock).
func DaemonLockPath(session string) string {
	return filepath.Join(BusDir(session), "lock", "daemon.lock")
}

// DaemonOwnerPath carries the daemon's record lock, whose owner discovery
// asks the kernel for (LockHolderPid).
func DaemonOwnerPath(session string) string {
	return filepath.Join(BusDir(session), "lock", "daemon.owner")
}

// MonitorLockPath is the daemon monitor's single-instance flock.
func MonitorLockPath(session string) string {
	return filepath.Join(BusDir(session), "lock", "monitor.lock")
}

// MonitorOwnerPath carries the daemon monitor's record lock.
func MonitorOwnerPath(session string) string {
	return filepath.Join(BusDir(session), "lock", "monitor.owner")
}

// WaitingMarkerPath returns the path to a marker file that indicates the given
// role has an active --wait polling loop. While this marker exists, Notify()
// skips display-message notifications because --wait is already polling the inbox.
func WaitingMarkerPath(session, role string) string {
	return filepath.Join(BusDir(session), "waiting-"+role+".marker")
}

// PollingMarkerPath returns the path to a marker file indicating that a
// --poll loop is active for the given role. While this marker exists,
// Notify() skips display-message — the poll loop watches the trigger file instead.
func PollingMarkerPath(session, role string) string {
	return filepath.Join(BusDir(session), "polling-"+role+".marker")
}

// PollingParentPath returns the sidecar beside the --poll marker recording
// "<listener pid> <parent pid>" at claim time. The marker itself stays a bare
// pid, which scripts read with `kill -0`.
func PollingParentPath(session, role string) string {
	return filepath.Join(BusDir(session), "polling-"+role+".parent")
}

// staleMarkerAge returns the duration after which a waiting/polling marker
// is considered stale and should be cleaned up. This prevents stale markers
// from blocking notifications if a process crashes during --wait or --poll.
const staleMarkerAge = 10 * time.Minute

// CleanStaleMarkers removes waiting and polling markers that are older than
// staleMarkerAge. This should be called during bus initialization to prevent
// stale markers from blocking notifications.
func CleanStaleMarkers(session string) error {
	busDir := BusDir(session)
	entries, err := os.ReadDir(busDir)
	if err != nil {
		return err
	}

	now := time.Now()
	for _, entry := range entries {
		name := entry.Name()
		// Only check waiting-*.marker and polling-*.marker files
		if !strings.HasSuffix(name, ".marker") {
			continue
		}
		if !strings.HasPrefix(name, "waiting-") && !strings.HasPrefix(name, "polling-") {
			continue
		}

		path := filepath.Join(busDir, name)
		info, err := os.Stat(path)
		if err != nil {
			continue // skip if can't stat
		}
		if now.Sub(info.ModTime()) > staleMarkerAge {
			// Marker is stale - remove it
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				// Log but continue
				continue
			}
		}
	}
	return nil
}

// TriggerNotifyPath returns the path to the trigger file that signals new
// messages for a role. Notify() writes a timestamp here; `muxcode inbox --poll`
// watches it for changes. This replaces send-keys as the notification mechanism
// — the agent reads its own trigger file when ready, eliminating the TOCTOU
// race where send-keys interrupts agents between tool calls.
func TriggerNotifyPath(session, role string) string {
	return filepath.Join(BusDir(session), "trigger-"+role+".notify")
}

// SubscriptionPath returns the subscriptions JSONL file path for a session.
func SubscriptionPath(session string) string {
	return filepath.Join(BusDir(session), "subscriptions.jsonl")
}

// OllamaHealthPath returns the Ollama health state file path for a session.
func OllamaHealthPath(session string) string {
	return filepath.Join(BusDir(session), "ollama-health.json")
}

// HarnessMarkerPath returns the harness PID marker file path for a role in a session.
func HarnessMarkerPath(session, role string) string {
	return filepath.Join(BusDir(session), "harness-"+role+".pid")
}

// AgentHeartbeatPath returns the path to the last heartbeat timestamp file for the agent.
func AgentHeartbeatPath(session string) string {
	return filepath.Join(BusDir(session), "agent-last-heartbeat")
}

// AutoClearMarkerPath returns the marker file recording the unix time of the
// role's last auto-clear (MUX-103). Its timestamp gates re-fire: only work
// completed after it can trigger another clear.
func AutoClearMarkerPath(session, role string) string {
	return filepath.Join(BusDir(session), "auto-clear-"+role+".last")
}

// AgentCurrentStoryPath returns the path to the file tracking the current Jira story.
func AgentCurrentStoryPath(session string) string {
	return filepath.Join(BusDir(session), "agent-current-story")
}

// AgentPhasePath returns the path to the file tracking the agent's current phase.
func AgentPhasePath(session string) string {
	return filepath.Join(BusDir(session), "agent-phase")
}

// AgentStoriesDonePath returns the path to the file tracking completed story count.
func AgentStoriesDonePath(session string) string {
	return filepath.Join(BusDir(session), "agent-stories-done")
}

// ActiveSpecPath returns the path to the file tracking the active requirements spec.
func ActiveSpecPath(session string) string {
	return filepath.Join(BusDir(session), "active-spec")
}

// ReadActiveSpec returns the active spec path, or "" if none is set.
func ReadActiveSpec(session string) string {
	data, err := os.ReadFile(ActiveSpecPath(session))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// WriteActiveSpec sets the active spec path.
func WriteActiveSpec(session, specPath string) error {
	return os.WriteFile(ActiveSpecPath(session), []byte(specPath+"\n"), 0644)
}

// ClearActiveSpec removes the active spec marker.
func ClearActiveSpec(session string) error {
	err := os.Remove(ActiveSpecPath(session))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// LogSpecPointerChange writes a `spec-set` or `spec-clear` lifecycle row
// naming the actor (BusActor: the agent role, or "user") and the path, plus
// `via=<road>` for any writer other than the `muxcode spec` command (via ""),
// so the pointer's whole history reads from `lifecycle show` (MUX-168). Every
// writer of the pointer calls it, except ReconcileActiveSpec's close-out
// repoint, which the daemon logs as `spec-repoint`. An empty path is recorded
// as "none".
func LogSpecPointerChange(session, event, path, via string) {
	if path == "" {
		path = "none"
	}
	detail := fmt.Sprintf("actor=%s path=%s", BusActor(), path)
	if via != "" {
		detail += " via=" + via
	}
	LogLifecycle(session, "info", "spec", event, detail)
}

// AgentHeartbeatInterval returns the configured heartbeat interval in seconds.
// Uses MUXCODE_AGENT_HEARTBEAT env var, defaulting to 1800 (30 minutes).
// Returns 0 if heartbeat is disabled.
func AgentHeartbeatInterval() int {
	if v := os.Getenv("MUXCODE_AGENT_HEARTBEAT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return 1800
}

// TmpCleanupThreshold returns the /tmp disk usage percentage at which
// automatic cleanup triggers. Uses MUXCODE_TMP_CLEANUP_THRESHOLD env var,
// defaulting to 90 (percent). Set to 0 to disable automatic cleanup.
func TmpCleanupThreshold() int {
	if v := os.Getenv("MUXCODE_TMP_CLEANUP_THRESHOLD"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 100 {
			return n
		}
	}
	return 90
}

// Byte-size defaults for the /tmp pressure signals. These replace volume
// percent-used as the trigger; MUXCODE_TMP_CLEANUP_THRESHOLD is retained as the
// on/off switch (0 disables the check entirely) so existing configs keep working.
const (
	defaultTmpFreeFloor      = 2 << 30 // 2 GiB of absolute headroom
	defaultTmpFootprintLimit = 1 << 30 // 1 GiB of muxcode's own /tmp usage
)

// DiskPressureBackoffSecs is the ceiling on the disk-pressure back-off: after
// three cycles under pressure that freed no byte, the cleanup ladder is held
// until the footprint moves, and re-checked at least this often (MUX-160,
// Decision 3). Override with MUXCODE_DISK_PRESSURE_BACKOFF in seconds; 0
// disables the back-off, so every cycle runs the ladder as before.
func DiskPressureBackoffSecs() int64 {
	if v := os.Getenv("MUXCODE_DISK_PRESSURE_BACKOFF"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return 1800
}

// TmpFreeFloorBytes is the absolute free-space floor below which /tmp counts as
// under pressure. Override with MUXCODE_TMP_FREE_FLOOR (accepts K/M/G suffixes).
func TmpFreeFloorBytes() int64 {
	if n, ok := parseByteSize(os.Getenv("MUXCODE_TMP_FREE_FLOOR")); ok {
		return n
	}
	return defaultTmpFreeFloor
}

// TmpFootprintLimitBytes is the muxcode /tmp footprint above which cleanup is
// worth running. Override with MUXCODE_TMP_FOOTPRINT_LIMIT (K/M/G suffixes).
func TmpFootprintLimitBytes() int64 {
	if n, ok := parseByteSize(os.Getenv("MUXCODE_TMP_FOOTPRINT_LIMIT")); ok {
		return n
	}
	return defaultTmpFootprintLimit
}

// parseByteSize parses a byte size with an optional K/M/G suffix ("512M",
// "2G", "1073741824"). Returns ok=false for empty or malformed input so the
// caller falls back to its default rather than to zero — a zero floor would
// silently disable the signal.
func parseByteSize(v string) (int64, bool) {
	v = strings.TrimSpace(strings.ToUpper(v))
	if v == "" {
		return 0, false
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(v, "G"):
		mult, v = 1<<30, strings.TrimSuffix(v, "G")
	case strings.HasSuffix(v, "M"):
		mult, v = 1<<20, strings.TrimSuffix(v, "M")
	case strings.HasSuffix(v, "K"):
		mult, v = 1<<10, strings.TrimSuffix(v, "K")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n * mult, true
}

// TriggerFile returns the analyze trigger file path for a session.
// Uses /tmp directly for compatibility with bash hooks. Under a test's
// bus-directory override (SetBusDirBase) it sits in that directory instead,
// so a test that isolates its bus isolates its trigger too: the fixed /tmp
// name once grew by a line on every suite run and let a stale line satisfy
// the hook test's assertion (MUX-248). Production never sets the override.
func TriggerFile(session string) string {
	name := "muxcode-analyze-" + session + ".trigger"
	if busDirOverride != "" {
		return filepath.Join(busDirOverride, name)
	}
	return "/tmp/" + name
}

// EditDiffHashPath returns the path for the edit diff hash state file.
// Used by the daemon to track file changes for non-hook edit providers.
func EditDiffHashPath(session string) string {
	return filepath.Join(BusDir(session), "edit-diff-hash")
}

// hostedRoles maps roles that share another agent's window and inbox.
// Messages sent to a hosted role are delivered to the host's inbox.
// The host agent sees the original "To" field to distinguish the request context.
var hostedRoles = map[string]string{
	"docs":    "plan",
	"pr-read": "commit",
}

// modeRoles maps roles that share a window via mode cycling.
// Unlike hostedRoles, mode roles have their own independent inboxes.
// The value is the host window name (for PaneTarget resolution).
var modeRoles = map[string]string{
	"auto":     "auto",
	"research": "research",
}

// WindowForRole returns the tmux window name where a role runs.
// Hosted roles return their host window; all others return themselves.
func WindowForRole(role string) string {
	if host, ok := hostedRoles[role]; ok {
		return host
	}
	if host, ok := modeRoles[role]; ok {
		return host
	}
	return role
}

// IsModeRole returns true if the role shares a window via mode cycling.
func IsModeRole(role string) bool {
	_, ok := modeRoles[role]
	return ok
}

// IsHostedRole returns true if the role runs inside another agent's window.
func IsHostedRole(role string) bool {
	_, ok := hostedRoles[role]
	return ok
}

// hostedRoleRefusal is the one refusal for a lifecycle command aimed at a
// hosted role, or nil for any other: the role runs inside its host's pane, so
// acting on it acts on the host — `muxcode reload docs` stopped the planner
// and relaunched its pane as docs (MUX-227). resume, ReloadAgent and
// ReloadAgentReserved all refuse through it, so they cannot drift apart.
func hostedRoleRefusal(role, command string) error {
	if !IsHostedRole(role) {
		return nil
	}
	host := WindowForRole(role)
	return fmt.Errorf("%s runs inside %s's pane — use `muxcode %s %s`", role, host, command, host)
}

// IsSpawnRole returns true if the role is a spawn-prefixed role (e.g. "spawn-a1b2c3d4").
func IsSpawnRole(role string) bool {
	return strings.HasPrefix(role, "spawn-")
}

// NormalizeBusRole maps legacy role aliases back to canonical bus role names.
// Canonical names match tmux window names: commit, analyze, run.
// Legacy aliases (git, analyst, runner) are accepted for backward compatibility.
// Unknown roles are returned unchanged.
func NormalizeBusRole(role string) string {
	switch role {
	case "analyst":
		return "analyze"
	case "git":
		return "commit"
	case "runner":
		return "run"
	case "planner":
		return "plan"
	case "agent":
		return "auto"
	case "daemon":
		// The daemon process is not an agent — route replies to edit.
		return "edit"
	default:
		return role
	}
}

// IsKnownRole checks if a role is in the known roles list or is a spawn role.
func IsKnownRole(role string) bool {
	if IsSpawnRole(role) {
		return true
	}
	for _, r := range KnownRoles {
		if r == role {
			return true
		}
	}
	return false
}

// tmuxVar runs tmux display-message to get a variable value.
// Uses TMUX_PANE to target the correct pane, so queries like #W return
// the window where the process is running rather than the active window.
func tmuxVar(format string) string {
	args := []string{"display-message"}
	if pane := os.Getenv("TMUX_PANE"); pane != "" {
		args = append(args, "-t", pane)
	}
	args = append(args, "-p", format)
	// Route through TmuxOutput (the mockable tmuxOutputRunner) rather than
	// exec.Command directly, so unit tests can stub tmux without a live session.
	out, err := TmuxOutput(args...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
