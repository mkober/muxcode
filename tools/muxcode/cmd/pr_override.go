package cmd

import (
	"fmt"
	"os"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// PROverride handles "muxcode pr-override <branch>": the user's single-use
// permission for one PR on branch to open, or merge, while its spec is still
// in drafts/ (MUX-252 reading R4). The caller is judged by BusActorVerified,
// so the commit agent, or any agent but edit relaying the user, is refused
// with exit 1. The next `gh pr create` on the branch spends it.
func PROverride(args []string) {
	if len(args) != 1 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, "Usage: muxcode pr-override <branch>")
		os.Exit(2)
	}
	session := bus.BusSession()
	if session == "" {
		fmt.Fprintln(os.Stderr, "muxcode pr-override: BUS_SESSION is unset")
		os.Exit(2)
	}
	if err := bus.GrantPROverride(session, args[0], bus.BusActorVerified()); err != nil {
		fmt.Fprintf(os.Stderr, "muxcode pr-override: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Granted: the next PR created on %s may open with its spec in drafts/. It is spent by that PR.\n", args[0])
}
