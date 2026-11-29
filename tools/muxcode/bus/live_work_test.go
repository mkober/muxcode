package bus

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestLiveBackgroundWork pins what counts as a role's live work for the idle
// rescue's gate (MUX-240): its own running proc whose pid is alive, and a spawn
// worker it started that is starting or running. A graph worker (RunID set) is
// the executor's and does not count, nor does a finished worker, a dead proc,
// or work another role owns — the negative controls, so a gate that counted
// everything cannot pass.
func TestLiveBackgroundWork(t *testing.T) {
	useTempBusDir(t)
	const session = "live-work"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	if got := LiveBackgroundWork(session, "build"); got != "" {
		t.Fatalf("no registries: got %q", got)
	}

	spawns := func(entries ...SpawnEntry) {
		t.Helper()
		if err := WriteSpawnEntries(session, entries); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name  string
		entry SpawnEntry
		live  bool
	}{
		{"a running spawn the role started", SpawnEntry{ID: "s1", SpawnRole: "spawn-s1", Owner: "build", Status: "running"}, true},
		{"a starting spawn the role started", SpawnEntry{ID: "s2", SpawnRole: "spawn-s2", Owner: "build", Status: "starting"}, true},
		{"a graph worker (RunID set)", SpawnEntry{ID: "s3", SpawnRole: "spawn-s3", Owner: "build", Status: "running", RunID: "run-1"}, false},
		{"a completed spawn", SpawnEntry{ID: "s4", SpawnRole: "spawn-s4", Owner: "build", Status: "completed"}, false},
		{"another role's spawn", SpawnEntry{ID: "s5", SpawnRole: "spawn-s5", Owner: "test", Status: "running"}, false},
	} {
		spawns(c.entry)
		got := LiveBackgroundWork(session, "build")
		if (got != "") != c.live || (c.live && !strings.Contains(got, "spawn "+c.entry.ID)) {
			t.Errorf("%s: LiveBackgroundWork = %q, want live=%v", c.name, got, c.live)
		}
	}
	spawns()

	procs := func(entries ...ProcEntry) {
		t.Helper()
		if err := WriteProcEntries(session, entries); err != nil {
			t.Fatal(err)
		}
	}
	alive := ProcEntry{ID: "p1", PID: os.Getpid(), Command: "sleep 600", Owner: "build", Status: "running", StartedAt: time.Now().Unix()}
	procs(alive)
	if got := LiveBackgroundWork(session, "build"); !strings.Contains(got, "proc p1") {
		t.Errorf("a running proc with a live pid: got %q", got)
	}
	exited := alive
	exited.Status = "exited"
	dead := alive
	dead.PID = 0
	other := alive
	other.Owner = "test"
	for name, p := range map[string]ProcEntry{"an exited proc": exited, "a proc whose pid is dead": dead, "another role's proc": other} {
		procs(p)
		if got := LiveBackgroundWork(session, "build"); got != "" {
			t.Errorf("%s counted as live work: %q", name, got)
		}
	}
}
