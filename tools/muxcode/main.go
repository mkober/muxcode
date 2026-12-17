package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mkober/muxcode/tools/muxcode/bus"
	"github.com/mkober/muxcode/tools/muxcode/cmd"
)

// knownSubcommands lists all valid subcommands for disambiguation.
// When invoked as "muxcode", any arg that isn't a known subcommand
// is treated as a project path (routes to the launcher).
var knownSubcommands = map[string]bool{
	"init": true, "send": true, "inbox": true, "memory": true, "tasks": true, "plugin": true, "model": true, "diagnose": true,
	"watch": true, "dashboard": true, "cleanup": true, "notify": true,
	"lock": true, "unlock": true, "is-locked": true, "tools": true,
	"chain": true, "log": true, "prompt": true, "skill": true,
	"context": true, "session": true, "cron": true, "status": true, "uitest": true,
	"history": true, "guard": true, "proc": true, "spawn": true,
	"demo": true, "webhook": true, "subscribe": true, "agent": true,
	"api": true, "agent-health": true, "lifecycle": true, "console": true,
	"hook": true, "workflow": true, "pii-scrub": true, "atlassian": true,
	"compact": true, "launch": true, "modal": true, "mode": true, "popup": true,
	"reload": true, "config": true, "provider-select": true, "restart-select": true,
	"simulate": true, "track": true, "remote": true, "spec": true,
	"resize": true, "deliver": true, "delivery-ack": true, "upgrade-daemons": true, "upgrade": true, "upgrade-ui": true,
	"branch-time": true, "clear": true, "graph": true, "pane": true,
	"version": true, "approve": true, "resume": true, "kill": true, "halt": true, "bus-dir": true,
	"sync-main": true, "pr-override": true,
}

// route is where argv goes. The order routeFor checks them in is pinned by
// TestRouteFor: the version flag comes before the launcher's path fallback,
// which otherwise treats "--version" as a project directory and starts a
// tmux session.
type route int

const (
	routeUsage route = iota
	routeVersion
	routeLauncher
	routeSubcommand
	routeHelp
	routeAmbiguousName
	routeNearMiss
)

// firstKnownSubcommand returns the first arg naming a subcommand, or "" —
// used to guess what a refused launcher call was reaching for.
func firstKnownSubcommand(args []string) string {
	for _, a := range args {
		if knownSubcommands[a] {
			return a
		}
	}
	return ""
}

// withinEditDistance1 reports whether a and b differ by at most one insertion,
// deletion or substitution. Subcommand names are ASCII, so bytes are fine.
func withinEditDistance1(a, b string) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	if len(a)-len(b) > 1 {
		return false
	}
	for i := 0; i < len(b); i++ {
		if a[i] == b[i] {
			continue
		}
		if len(a) == len(b) {
			return a[i+1:] == b[i+1:]
		}
		return a[i+1:] == b[i:]
	}
	return true
}

// nearestSubcommand returns the known subcommand one edit away from arg, or "".
// Ties resolve to the lexicographically smallest so the refusal message and its
// test are stable across map iteration order.
func nearestSubcommand(arg string) string {
	best := ""
	for sub := range knownSubcommands {
		if withinEditDistance1(sub, arg) && (best == "" || sub < best) {
			best = sub
		}
	}
	return best
}

// isPathLike reports whether arg is spelled as a path rather than a bare name.
// This is the documented escape hatch from the near-miss guard: `./agents`
// launches the directory that `agents` alone refuses.
func isPathLike(arg string) bool {
	return strings.ContainsRune(arg, filepath.Separator) ||
		strings.HasPrefix(arg, ".") || strings.HasPrefix(arg, "~")
}

// routeFor classifies args (argv without the program name) for the binary
// invoked as base. Only the "muxcode" name routes unknown args to the
// launcher; the muxcode-agent-bus symlink dispatches subcommands only.
//
// Three guards sit in front of that path fallback, because a launch is not a
// cheap mistake to make: it starts a tmux session with a full agent window
// layout and one AI CLI process per role.
//
//   - A help flag prints usage. Without this `muxcode --help` reached the
//     launcher and died on "not a directory: <cwd>/--help", which reads as a
//     broken binary rather than a bad flag.
//   - Any other leading "-" arg is a flag, never a project directory, so it
//     gets usage instead of a path lookup. This closes the whole class the
//     "--version" special case opened by example.
//   - A launcher call carrying more than <path> [<name>], or naming a
//     subcommand where the session name goes, is a subcommand call that lost
//     its subcommand. The launcher reads only args 0 and 1 and silently drops
//     the rest, so on 2026-09-14 a test agent that had guessed this calling
//     convention (having found no --help) started four stray sessions —
//     "memory", "send", "__help", "test" — and 93 panes, just by trying to
//     send a message. `muxcode launch <path> <name>` stays unguarded for
//     anyone who really wants that session name.
//   - A bare first arg one edit away from a subcommand is a misspelling, not a
//     project. The arg-count guard above misses a single-arg call, so on
//     2026-09-15 `muxcode agents` — "agent" plus an s, and also a real
//     directory in this repo — resolved against cwd and started a 10-window
//     fleet, leaving a generated agents/.codex/ behind. Directories whose
//     names shadow a subcommand are reached by path (`muxcode ./agents`),
//     which is what isPathLike exempts.
func routeFor(base string, args []string) route {
	if len(args) >= 1 && (args[0] == "--version" || args[0] == "-v") {
		return routeVersion
	}
	if len(args) >= 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		return routeHelp
	}
	if base == "muxcode" {
		if len(args) == 0 {
			return routeLauncher
		}
		if knownSubcommands[args[0]] {
			return routeSubcommand
		}
		if strings.HasPrefix(args[0], "-") {
			return routeUsage
		}
		if !isPathLike(args[0]) && nearestSubcommand(args[0]) != "" {
			return routeNearMiss
		}
		if len(args) > 2 || (len(args) == 2 && knownSubcommands[args[1]]) {
			return routeAmbiguousName
		}
		return routeLauncher
	}
	if len(args) == 0 {
		return routeUsage
	}
	return routeSubcommand
}

var usage = `Usage: muxcode <command> [args...]

Launcher:
  muxcode                   Interactive project picker → launch tmux session
  muxcode <path>            Launch session for project directory
  muxcode <path> <name>     Launch with custom session name
  muxcode launch [args]     Explicit launch subcommand

Commands:
  init        Initialize bus directories and memory
  send        Send a message to an agent
  inbox       Read messages from your inbox
  memory      Read/write persistent agent memory
  watch       Watch for file changes and route events
  dashboard   Launch the agent dashboard TUI
  cleanup     Remove stale session temp files (--dry-run, --all)
  notify      Send tmux notification to an agent
  lock        Set agent lock (busy indicator)
  unlock      Remove agent lock
  is-locked   Check if agent is locked
  tools       List allowed tools for a role
  chain       Execute an event chain action
  log         Append an entry to a role's history log
  prompt      Output shared agent coordination prompt for a role
  skill       Manage reusable instruction skills/plugins
  context     Manage per-agent drop-in context files
  session     Session compaction and context management
  cron        Manage scheduled tasks (add, list, remove, enable, disable, history)
  status      Show all agents' current state (busy/idle/inbox/last-activity)
  history     Show recent messages to/from an agent
  guard       Check for agent loop patterns (command retries, message ping-pong)
  proc        Manage background processes (start, list, status, log, stop, clean)
  spawn       Manage spawned agent sessions (start, list, status, result, stop, clean)
  demo        Run scripted demo scenarios (run, list)
  webhook     Manage webhook HTTP endpoint (start, stop, status)
  subscribe   Manage event subscriptions (add, list, remove, enable, disable)
  agent       Run local LLM agent loop (run), launch agent (launch), or generate config (config)
  api         Manage API collections, environments, and history
  agent-health  Manage agent health monitoring (stop, start, check)
  lifecycle     Persistent lifecycle logging (log, show, list, purge)
  console       Display role-specific status console (replaces log poller scripts)
  hook          Process Claude Code hook events (bash, guard, analyze, inbox-poll)
  workflow      Show or reset workflow state machine (--json, reset)
  atlassian     Jira and Confluence API operations (read, update, comment, search)
  modal         Manage modal windows (open, list, status)
  mode          Cycle between agent modes on a window (cycle, status, switch, list)
  resize        Resize every window in every session to fit the connected client
  deliver       Force-deliver an agent's pending inbox into its pane (--force)
  pane          Resolve a role's tmux pane target by identity and print it
  upgrade-daemons  Restart all running session daemons on the installed binary (--dry-run)
  upgrade       Self-upgrade from the latest GitHub release (--force, --json; --check exits 0 current, 10 newer, 1 error)
  upgrade-ui    Check for Updates TUI — check, confirm, follow the upgrade (used by modal)
  uitest        Run integration tests in a live tmux session (--list, --verbose)
  tasks         List delegated tasks tracked via --wait (--all, --status)
  track         Show delivery status for a message ID
  pii-scrub     Scrub PII and secrets from stdin (pipe filter)
  reload        Stop an agent, reconfigure, and relaunch (hot reload)
  resume        Relaunch a dead Claude agent into its last session (not session resume)
  kill          Kill a frozen agent's process (TERM, then KILL) and relaunch it resume-first
  halt          Stop an agent's work — its tasks, inbox and running turn — leaving it alive and idle
  config        View or change agent CLI/model configuration (set, get, list)
  plugin        Manage LLM provider plugins (list, add, remove, sync)
  model         Manage provider models for hot reload (list, add, remove, default)
  provider-select  Interactive provider/model selector TUI (used by modal)
  restart-select   Restart Agents TUI — resume/relaunch by provider (used by modal)
  compact       Wait for agent idle, then inject /compact via tmux
  clear         Run the guarded auto-clear (/clear injection) for one role
  diagnose      Diagnose why an agent isn't responding (evidence + root cause)
  remote        Investigate agents in other muxcode sessions (TUI browser, or list/status/capture/inbox/diagnose)
  spec          Manage the active requirements spec for plan agent verification (set, get, clear)
  graph         Graph-agent orchestrator (run, validate, list, status, cancel, retry, approve)
  version       Print the binary's version (--json, --at-least vX.Y.Z); also --version / -v
  bus-dir       Print a session's bus directory (default $BUS_SESSION) for scripts
  sync-main     Rebase the current branch onto a fetched origin/main (aborts on conflict, keeps any conflicting autostash); on main, fast-forward carrying uncommitted work
  pr-override   Let one PR on <branch> open with its spec still in drafts/ (user only, single-use)
`

// main raises the open-file limit before anything else, so every process
// muxcode starts — a tmux server above all — inherits it (MUX-254). A failure
// is ignored: children keep the shell's limit, which the tmux-exhaustion
// warnings already report.
func main() {
	_, _ = bus.RaiseOpenFileLimit()
	args := os.Args[1:]
	switch routeFor(filepath.Base(os.Args[0]), args) {
	case routeVersion:
		cmd.Version(nil)
		return
	case routeHelp:
		fmt.Print(usage)
		return
	case routeLauncher:
		cmd.RunLauncher(args)
		return
	case routeAmbiguousName:
		fmt.Fprintf(os.Stderr, "Refusing to launch a session from: muxcode %s\n\n", strings.Join(args, " "))
		if sub := firstKnownSubcommand(args); sub != "" {
			fmt.Fprintf(os.Stderr, "That looks like a subcommand call. Did you mean:  muxcode %s ...\n", sub)
		}
		fmt.Fprintf(os.Stderr,
			"The launcher takes at most <path> [<name>]; anything more is dropped.\n"+
				"To launch anyway:  muxcode launch %s\n", strings.Join(args, " "))
		os.Exit(1)
	case routeNearMiss:
		fmt.Fprintf(os.Stderr, "Refusing to launch a session from: muxcode %s\n\n", strings.Join(args, " "))
		fmt.Fprintf(os.Stderr,
			"That looks like a misspelled subcommand. Did you mean:  muxcode %s ...\n"+
				"To launch a session for the directory instead:  muxcode ./%s\n",
			nearestSubcommand(args[0]), args[0])
		os.Exit(1)
	case routeUsage:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}

	subcmd := args[0]
	args = args[1:]

	switch subcmd {
	case "launch":
		cmd.RunLauncher(args)
	case "init":
		cmd.Init(args)
	case "send":
		cmd.Send(args)
	case "inbox":
		cmd.Inbox(args)
	case "memory":
		cmd.Memory(args)
	case "watch":
		cmd.Watch(args)
	case "dashboard":
		cmd.Dashboard(args)
	case "cleanup":
		cmd.Cleanup(args)
	case "notify":
		cmd.Notify(args)
	case "lock":
		cmd.Lock(args)
	case "unlock":
		cmd.Unlock(args)
	case "is-locked":
		cmd.IsLocked(args)
	case "tools":
		cmd.Tools(args)
	case "chain":
		cmd.Chain(args)
	case "log":
		cmd.Log(args)
	case "prompt":
		cmd.Prompt(args)
	case "skill":
		cmd.Skill(args)
	case "context":
		cmd.Context(args)
	case "session":
		cmd.Session(args)
	case "resume":
		cmd.Resume(args)
	case "kill":
		cmd.Kill(args)
	case "halt":
		cmd.Halt(args)
	case "cron":
		cmd.Cron(args)
	case "status":
		cmd.Status(args)
	case "history":
		cmd.History(args)
	case "guard":
		cmd.Guard(args)
	case "proc":
		cmd.Proc(args)
	case "spawn":
		cmd.Spawn(args)
	case "demo":
		cmd.Demo(args)
	case "webhook":
		cmd.Webhook(args)
	case "subscribe":
		cmd.Subscribe(args)
	case "agent":
		cmd.Agent(args)
	case "api":
		cmd.Api(args)
	case "agent-health":
		cmd.AgentHealth(args)
	case "lifecycle":
		cmd.Lifecycle(args)
	case "console":
		cmd.Console(args)
	case "hook":
		cmd.Hook(args)
	case "workflow":
		cmd.Workflow(args)
	case "reload":
		cmd.Reload(args)
	case "config":
		cmd.Config(args)
	case "plugin":
		cmd.Plugin(args)
	case "model":
		cmd.Model(args)
	case "provider-select":
		cmd.ProviderSelect(args)
	case "restart-select":
		cmd.RestartSelect(args)
	case "pii-scrub":
		cmd.Scrub(args)
	case "atlassian":
		cmd.Atlassian(args)
	case "modal":
		cmd.Modal(args)
	case "popup":
		cmd.Popup(args)
	case "mode":
		cmd.Mode(args)
	case "pane":
		cmd.Pane(args)
	case "resize":
		cmd.Resize(args)
	case "deliver":
		cmd.Deliver(args)
	case "delivery-ack":
		cmd.DeliveryAck(args)
	case "uitest":
		cmd.UITest(args)
	case "simulate":
		cmd.Simulate(args)
	case "compact":
		cmd.Compact(args)
	case "clear":
		cmd.Clear(args)
	case "tasks":
		cmd.Tasks(args)
	case "track":
		cmd.Track(args)
	case "branch-time":
		cmd.BranchTime(args)
	case "diagnose":
		cmd.Diagnose(args)
	case "remote":
		cmd.Remote(args)
	case "spec":
		cmd.Spec(args)
	case "graph":
		cmd.Graph(args)
	case "approve":
		// Forgiving alias for `muxcode graph approve <run> <node>` — the
		// natural shortening every model (and human) reaches for. The
		// close-out validation recorded the prompt-agent inventing
		// `muxcode approve <run>` twice (2026-08-27); an alias beats
		// re-teaching the long form forever.
		cmd.Graph(append([]string{"approve"}, args...))
	case "upgrade-daemons":
		cmd.UpgradeDaemons(args)
	case "upgrade":
		cmd.Upgrade(args)
	case "upgrade-ui":
		cmd.UpgradeUI(args)
	case "version":
		cmd.Version(args)
	case "bus-dir":
		cmd.BusDir(args)
	case "sync-main":
		cmd.SyncMain(args)
	case "pr-override":
		cmd.PROverride(args)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", subcmd)
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}
}
