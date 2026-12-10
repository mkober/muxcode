package cmd

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// Inbox handles the "muxcode inbox" subcommand.
// Usage: muxcode inbox [--peek] [--raw] [--role ROLE] [--wait [TIMEOUT]] [--from ROLE] [--poll [TIMEOUT]] [--loop]
func Inbox(args []string) {
	// Pre-process args: inject default timeout (600) for --wait/--poll when
	// given without a value. Go's flag package requires Int flags to have an
	// argument, so bare "--poll" or "--wait" would fail with exit code 2.
	args = injectOptionalIntDefaults(args, map[string]string{
		"wait": "600",
		"poll": "600",
	})

	fs := flag.NewFlagSet("inbox", flag.ExitOnError)
	peek := fs.Bool("peek", false, "read without consuming messages")
	raw := fs.Bool("raw", false, "output raw JSONL")
	role := fs.String("role", "", "override role (default: auto-detect)")
	wait := fs.Int("wait", 0, "poll until messages arrive (timeout in seconds, default 600 if flag given)")
	poll := fs.Int("poll", 0, "watch trigger file for new messages (timeout in seconds, default 600 if flag given)")
	loop := fs.Bool("loop", false, "loop forever on --poll timeout instead of exiting (reduces restart noise)")
	from := fs.String("from", "", "only consume messages from this role (leave others in inbox)")
	fs.Parse(args)

	session := bus.BusSession()
	r := *role
	if r == "" {
		r = bus.BusRole()
	}

	waitTimeout := *wait
	pollTimeout := *poll

	if pollTimeout > 0 && waitTimeout > 0 {
		fmt.Fprintf(os.Stderr, "Error: --poll and --wait are mutually exclusive\n")
		os.Exit(1)
	}

	if pollTimeout > 0 {
		inboxPoll(session, r, *from, pollTimeout, *loop)
		return
	}

	if waitTimeout > 0 {
		inboxWait(session, r, *from, *raw, waitTimeout)
		return
	}

	msgs := readInbox(session, r, *from, *peek)

	if len(msgs) == 0 {
		return
	}

	printMessages(msgs, *raw)
}

// readInbox reads messages from the inbox, optionally filtering by sender.
func readInbox(session, role, from string, peek bool) []bus.Message {
	var msgs []bus.Message
	var err error

	if from != "" && !peek {
		// Filter by sender — only consume messages from the specified role
		host := bus.WindowForRole(from)
		acceptFrom := func(f string) bool {
			return f == from || f == host
		}
		msgs, err = bus.ReceiveFromFunc(session, role, acceptFrom)
	} else if peek {
		msgs, err = bus.Peek(session, role)
		// If --from specified with --peek, filter in-memory
		if from != "" && len(msgs) > 0 {
			host := bus.WindowForRole(from)
			var filtered []bus.Message
			for _, m := range msgs {
				if m.From == from || m.From == host {
					filtered = append(filtered, m)
				}
			}
			msgs = filtered
		}
	} else {
		msgs, err = bus.Receive(session, role)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading inbox: %v\n", err)
		os.Exit(1)
	}

	return bus.FilterLoopingSelfSends(msgs)
}

// listenerOrphaned reports whether a listener started under parent has lost
// it: reparenting changes the parent pid — to launchd/init, or a subreaper on
// Linux — and a listener already reparented when it started reads pid 1.
func listenerOrphaned(parent, now int) bool {
	return now != parent || now == 1
}

// inboxPoll watches the trigger file for changes and returns when the inbox
// holds a message. This replaces the send-keys wake-up mechanism — the agent
// starts this as a background Bash tool, and its completion wakes the agent.
// No text injection into the pane, no TOCTOU race.
//
// The listener only waits: it peeks, prints a notice naming what is waiting,
// and leaves every message in the inbox with no receipt. The agent's own
// `muxcode inbox` consumes and writes the receipt, so a receipt means an agent
// read the message (MUX-255). When the listener consumed, its output file was
// the only copy: Claude Code's completion notice carries that file's path, not
// its text, and an agent that ran `muxcode inbox` instead found nothing — three
// graph dispatches to edit were lost that way on 2026-12-09, after commit lost
// two requests on 2026-12-08 with diagnose reading it healthy.
//
// The poll also checks the inbox directly on each tick to catch messages that
// arrived before the poll started or without a trigger file update (e.g. from
// hooks or direct Send() calls that predate the trigger mechanism).
//
// The polling marker claim stays exclusive: SetPolling takes the marker over
// from any incumbent (newest-wins, see its doc), so a failed claim means
// another listener started at the same instant and already waits for the role.
//
// A listener ends without returning a notice on two conditions checked each tick:
//   - its parent is gone (listenerOrphaned) — the Stop hook relaunch cycle
//     left orphans reparented to launchd that acked messages into stdout
//     nobody read: a run→edit request answered 3½ minutes late on 2026-09-08,
//     a user-authorised deploy that never ran on 2026-09-10 (MUX-156);
//   - its tmux session is gone, checked about every 30 s — listeners outlived
//     their sessions by 15+ hours, and would consume a recreated session's
//     messages.
func inboxPoll(session, role, from string, timeout int, loop bool) {
	if !bus.SetPolling(session, role) {
		fmt.Fprintf(os.Stderr,
			"Another inbox listener claimed %s concurrently — exiting, that one is waiting\n", role)
		return
	}
	defer bus.ClearPolling(session, role)
	defer bus.HoldOwnerLock(session, bus.OwnerFamilyListener, role)()
	parent := os.Getppid()

	triggerPath := bus.TriggerNotifyPath(session, role)

	// Record initial trigger file mtime
	var lastMtime int64
	if info, err := os.Stat(triggerPath); err == nil {
		lastMtime = info.ModTime().UnixNano()
	}

	const pollInterval = 2 // seconds
	// sessionCheckTicks throttles the tmux lookup below to roughly every 30s;
	// it is a leak check, not a hot path.
	const sessionCheckTicks = 15
	ticks := 0
	for {
		for elapsed := 0; elapsed < timeout; elapsed += pollInterval {
			time.Sleep(time.Duration(pollInterval) * time.Second)

			if listenerOrphaned(parent, os.Getppid()) {
				bus.LogLifecycle(session, "warn", "inbox", "listener-orphan-exit",
					fmt.Sprintf("%s pid %d: parent %d gone, exiting without consuming", role, os.Getpid(), parent))
				return
			}
			ticks++
			if ticks%sessionCheckTicks == 0 && bus.CheckSession(session).Gone {
				return
			}

			// Check trigger file for mtime change
			triggered := false
			if info, err := os.Stat(triggerPath); err == nil {
				mtime := info.ModTime().UnixNano()
				if mtime != lastMtime {
					lastMtime = mtime
					triggered = true
				}
			}

			// Also check inbox directly (catches pre-existing messages)
			if !triggered && !bus.HasMessages(session, role) {
				continue
			}

			msgs := readInbox(session, role, from, true)
			if len(msgs) == 0 {
				continue
			}

			fmt.Print(listenerNotice(msgs, from))
			return
		}

		// Timeout reached with no messages
		if !loop {
			fmt.Fprintf(os.Stderr, "No messages within %ds\n", timeout)
			return
		}
		// --loop: silently restart the poll cycle
	}
}

// listenerNotice is what a returning listener prints: the waiting messages'
// ids, senders and actions — never their payloads, so nothing can be acted on
// without the read that writes the receipt — and the command that reads them.
func listenerNotice(msgs []bus.Message, from string) string {
	read := "muxcode inbox"
	if from != "" {
		read += " --from " + from
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d bus message(s) waiting in your inbox, NOT yet read:\n", len(msgs))
	for _, m := range msgs {
		fmt.Fprintf(&b, "  - %s from %s: %s %s\n", m.ID, m.From, m.Type, m.Action)
	}
	fmt.Fprintf(&b, "Run `%s` now to read and acknowledge them, act on each, then relaunch "+
		"`muxcode inbox --poll --loop` as a background Bash command.\n", read)
	return b.String()
}

// inboxWait polls the inbox until messages arrive or timeout is reached.
func inboxWait(session, role, from string, raw bool, timeout int) {
	// Set waiting marker so Notify() skips send-keys for our role
	bus.SetWaiting(session, role)
	defer bus.ClearWaiting(session, role)

	const pollInterval = 2 // seconds
	for elapsed := 0; elapsed < timeout; elapsed += pollInterval {
		time.Sleep(time.Duration(pollInterval) * time.Second)

		if !bus.HasMessages(session, role) {
			continue
		}

		msgs := readInbox(session, role, from, false)
		if len(msgs) == 0 {
			continue
		}

		printMessages(msgs, raw)
		return
	}

	fmt.Fprintf(os.Stderr, "No messages within %ds\n", timeout)
}

// injectOptionalIntDefaults pre-processes args so that Int flags can be used
// without a value (e.g. "--poll" becomes "--poll 600"). For each flag name in
// defaults, if the flag appears in args without a following integer value, the
// default is inserted. Handles both "-flag" and "--flag" forms, plus "="-style
// ("--flag=VAL" is left as-is since Go's flag package handles it natively).
func injectOptionalIntDefaults(args []string, defaults map[string]string) []string {
	out := make([]string, 0, len(args)+len(defaults))
	for i := 0; i < len(args); i++ {
		a := args[i]
		out = append(out, a)

		// Strip leading dashes to get the flag name
		name := strings.TrimLeft(a, "-")

		// Skip "="-style values (--poll=300) — already has a value
		if strings.Contains(name, "=") {
			continue
		}

		def, ok := defaults[name]
		if !ok {
			continue
		}

		// Check if the next arg is a valid integer (i.e. the value was provided)
		if i+1 < len(args) {
			if _, err := strconv.Atoi(args[i+1]); err == nil {
				continue // next arg is the value, leave it alone
			}
		}

		// No value follows — inject the default
		out = append(out, def)
	}
	return out
}

// printMessages formats and prints messages to stdout.
func printMessages(msgs []bus.Message, raw bool) {
	for _, m := range msgs {
		if raw {
			data, err := bus.EncodeMessage(m)
			if err != nil {
				continue
			}
			fmt.Println(string(data))
		} else {
			fmt.Print(bus.FormatMessage(m))
			fmt.Println()
		}
	}
}
