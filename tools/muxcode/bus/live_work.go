package bus

import "fmt"

// LiveBackgroundWork names the first live background work role owns — a
// running `muxcode proc` whose process is alive, or a spawn worker it started
// that is still starting or running — or "" when it owns none. The daemon's
// idle rescue asks it before re-queuing an idle role's request or telling its
// requester it never answered: a role at its prompt while its own proc or
// worker runs is waiting on that work, not ignoring the request (MUX-240).
// Graph workers (RunID set) are not counted: their tasks are the executor's
// (GraphOwnsTask). Unreadable registries read as no work, as before.
func LiveBackgroundWork(session, role string) string {
	window := WindowForRole(role)
	if procs, err := ReadProcEntries(session); err == nil {
		for _, p := range procs {
			if p.Status == "running" && WindowForRole(p.Owner) == window && CheckProcAlive(p.PID) {
				return fmt.Sprintf("proc %s (pid %d: %s)", p.ID, p.PID, p.Command)
			}
		}
	}
	if spawns, err := ReadSpawnEntries(session); err == nil {
		for _, s := range spawns {
			if (s.Status == "starting" || s.Status == "running") && s.RunID == "" && WindowForRole(s.Owner) == window {
				return fmt.Sprintf("spawn %s (%s)", s.ID, s.SpawnRole)
			}
		}
	}
	return ""
}

// PaneShowsExitBanner reports whether captured pane content ends on an agent's
// exit banner that no relaunch has followed — the agent-health road's own
// definition of a dead pane (restartResumeTarget), so there is no second one.
func PaneShowsExitBanner(content string) bool {
	id, _ := restartResumeTarget(content)
	return id != ""
}
