package cmd

import (
	"fmt"
	"os"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

const killUsage = `Usage: muxcode kill <role> [--force]

Kill a frozen agent — its TUI alive but ignoring every keystroke, which
deliver, reload and resume cannot reach — and relaunch it resume-first: the
agent's process gets SIGTERM, then SIGKILL, and the pane's shell relaunches it
into the session its exit banner offers, else the one the process was
launched to resume, else fresh. The pending inbox survives on disk.

Refuses a pane in a live turn — a working spinner still moving after two
seconds; a frozen frame stands still — unless --force, a reload already in
progress, and any process it cannot prove is the role's agent (a descendant
of the role's pane running the provider's CLI). See
muxcode lifecycle show --source manual for agent-kill / agent-killed rows.
`

// Kill handles "muxcode kill <role> [--force]" (MUX-241).
func Kill(args []string) {
	role, force := "", false
	for _, a := range args {
		switch {
		case a == "--force":
			force = true
		case a == "-h" || a == "--help":
			fmt.Print(killUsage)
			return
		case len(a) > 0 && a[0] == '-':
			fmt.Fprintf(os.Stderr, "Unknown flag: %s\n\n%s", a, killUsage)
			os.Exit(1)
		case role == "":
			role = a
		default:
			fmt.Fprint(os.Stderr, killUsage)
			os.Exit(1)
		}
	}
	if role == "" {
		fmt.Fprint(os.Stderr, killUsage)
		os.Exit(1)
	}

	session := bus.BusSession()
	if !bus.CheckSession(session).Present {
		fmt.Fprintf(os.Stderr, "Error: no tmux session %q — run inside a muxcode session or set BUS_SESSION\n", session)
		os.Exit(1)
	}
	p, err := bus.KillAgent(session, role, bus.KillOptions{Source: bus.KillSourceManual, Actor: bus.BusActor(), Force: force})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Killed %s (pid %d) and relaunched it — see `muxcode lifecycle show --source manual` for whether it resumed\n", role, p.PID)
}
