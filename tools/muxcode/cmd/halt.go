package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

const haltUsage = `Usage: muxcode halt <role>

Stop an agent's work and leave it alive and idle: every task it owes is
withdrawn, every row in its inbox is removed unread, and its running turn is
interrupted. Nothing it was doing comes back: a reload, health restart,
resume or kill relaunches it fresh, not resumed, and re-sends none of it,
until the role is next given work. A graph node whose dispatch was halted
parks its run at a gate naming the halt: approve it to retry the node, or
cancel the run.

Only the user and edit may halt; any other agent is refused. Unlike
graph cancel (stops a run), spawn stop (ends a worker) and agent-health
--stop (keeps a dead agent down), a halt stops one role's work and keeps the
agent running. See muxcode lifecycle show --event agent-halted.
`

// Halt handles "muxcode halt <role>" (MUX-243). It loads the shell config
// before halting, as `agent launch` does, so the role's provider — which
// decides whether the halt can read the turn's end — resolves to the one the
// agent was launched with; an exported variable still wins over a file.
func Halt(args []string) {
	role := ""
	for _, a := range args {
		switch {
		case a == "-h" || a == "--help":
			fmt.Print(haltUsage)
			return
		case len(a) > 0 && a[0] == '-':
			fmt.Fprintf(os.Stderr, "Unknown flag: %s\n\n%s", a, haltUsage)
			os.Exit(1)
		case role == "":
			role = a
		default:
			fmt.Fprint(os.Stderr, haltUsage)
			os.Exit(1)
		}
	}
	if role == "" {
		fmt.Fprint(os.Stderr, haltUsage)
		os.Exit(1)
	}

	bus.LoadShellConfig("")
	session := bus.BusSession()
	if !bus.CheckSession(session).Present {
		fmt.Fprintf(os.Stderr, "Error: no tmux session %q — run inside a muxcode session or set BUS_SESSION\n", session)
		os.Exit(1)
	}
	res, err := bus.HaltAgent(session, role, bus.BusActorVerified())
	if errors.Is(err, bus.ErrHaltRefused) {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Halted %s: %d task(s) withdrawn [%s], %d inbox row(s) removed, turn interrupted=%v, idle=%v\n",
		role, len(res.Tasks), strings.Join(res.Tasks, ", "), len(res.Inbox), res.Interrupted, res.Idle)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
