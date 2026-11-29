package bus

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// MUX-231: one answer to "is this session there?" for the monitor, every inbox
// listener, Notify, deliver and upgrade-daemons, which survives a
// `tmux rename-session` because it reads the session id recorded in the bus
// dir (MUX-184). The Phase 1 pins these replace pinned the bare-name answers a
// scratch rename showed on 2026-11-29.

// renamedView serves CheckSession a tmux server listing names, each with id
// "$<name>" unless ids overrides, as list-sessions reports them.
func renamedView(b *reaperBus, names map[string]string) {
	reaperTmuxView = func() (tmuxView, error) {
		v := tmuxView{socket: b.socket, names: map[string]bool{}, ids: map[string]bool{}, idNames: map[string]string{}}
		for name, id := range names {
			v.names[name], v.ids[id], v.idNames[id] = true, true, name
		}
		return v, nil
	}
}

// TestTmuxHasSessionAsksByExactName: a bare `-t pfxlive` is resolved by
// prefix too, so a closed `pfxlive` beside a live `pfxlive-longname` read as
// live (observed on tmux 3.8); the exact form `=pfxlive` does not.
func TestTmuxHasSessionAsksByExactName(t *testing.T) {
	quiet := tmuxQuietRunner
	t.Cleanup(func() { tmuxQuietRunner = quiet })
	var asked []string
	tmuxQuietRunner = func(args ...string) error { asked = args; return nil }

	TmuxHasSession("pfxlive")
	if got := strings.Join(asked, " "); got != "has-session -t =pfxlive" {
		t.Errorf("TmuxHasSession asked tmux %q, want the exact-match form", got)
	}
}

// TestCheckSession pins the one liveness answer: present by exact name;
// renamed when its recorded id is listed under another name; gone when
// neither — a closed session, and the negative control that a rename is not
// read as a closure. A record with no id (written before MUX-184) has only the
// name, so a rename then reads as gone, as before MUX-231. A tmux that cannot
// be asked is no answer: neither present nor gone.
func TestCheckSession(t *testing.T) {
	b := newReaperBus(t)
	present := b.session(t, "live-one", b.socket)
	renamed := b.session(t, "was-here", b.socket)
	b.recordID(t, renamed, "$7")
	closed := b.session(t, "closed-one", b.socket)
	b.recordID(t, closed, "$8")
	legacy := b.session(t, "legacy-one", b.socket)
	renamedView(b, map[string]string{present: "$1", "now-elsewhere": "$7", "legacy-renamed": "$9"})

	cases := map[string]SessionLiveness{
		present: {Present: true},
		renamed: {RenamedTo: "now-elsewhere"},
		closed:  {Gone: true},
		legacy:  {Gone: true},
	}
	for session, want := range cases {
		if got := CheckSession(session); got != want {
			t.Errorf("CheckSession(%s) = %+v, want %+v", session, got, want)
		}
	}

	reaperTmuxView = func() (tmuxView, error) { return tmuxView{}, errors.New("error connecting (Operation not permitted)") }
	if got := CheckSession(closed); got.Gone || got.Present {
		t.Errorf("an unanswered tmux must be no answer, got %+v", got)
	}
}

// TestForceDeliverNamesTheRename: deliver to a renamed session refuses — it
// asks TmuxHasSession, since its panes are addressed by the old name — and the
// refusal names the new name and the remedy, where before MUX-231 it said "not
// found". A session really gone still reads "not found", the control.
func TestForceDeliverNamesTheRename(t *testing.T) {
	b := newReaperBus(t)
	renamed := b.session(t, "renamed-away", b.socket)
	b.recordID(t, renamed, "$7")
	closed := b.session(t, "really-closed", b.socket)
	renamedView(b, map[string]string{"other-name": "$7"})
	quiet := tmuxQuietRunner
	t.Cleanup(func() { tmuxQuietRunner = quiet })
	tmuxQuietRunner = func(args ...string) error {
		if len(args) == 3 && args[0] == "has-session" {
			return errors.New("can't find session: " + args[2])
		}
		return nil
	}

	_, err := ForceDeliver(renamed, "build", true)
	if err == nil || !strings.Contains(err.Error(), `renamed to "other-name"`) || !strings.Contains(err.Error(), "tmux rename-session -t =other-name renamed-away") {
		t.Errorf("deliver to a renamed session: got %v, want the rename and its remedy named", err)
	}
	if _, err := ForceDeliver(closed, "build", true); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("deliver to a closed session: got %v, want not found", err)
	}
}

// TestRenamedStateSurvivesTheProcess: the name a session was reported renamed
// to is kept in its bus dir, so a daemon started while it is renamed reads the
// rename as already reported (no second alert) and still sees the rename back.
// Cleared, it reads empty, and clearing twice is no error.
func TestRenamedStateSurvivesTheProcess(t *testing.T) {
	useTempBusDir(t)
	const session = "state-session"
	if err := os.MkdirAll(BusDir(session), 0755); err != nil {
		t.Fatal(err)
	}
	if got := ReadRenamedState(session); got != "" {
		t.Fatalf("fresh session reads renamed to %q", got)
	}
	if err := WriteRenamedState(session, "other-name"); err != nil {
		t.Fatal(err)
	}
	if got := ReadRenamedState(session); got != "other-name" {
		t.Errorf("after the write: %q, want other-name", got)
	}
	for i := 0; i < 2; i++ {
		if err := WriteRenamedState(session, ""); err != nil {
			t.Fatalf("clear %d: %v", i+1, err)
		}
	}
	if got := ReadRenamedState(session); got != "" {
		t.Errorf("after the clear: %q, want empty", got)
	}
}

// TestUpgradeSparesRenamedDaemon: upgrade-daemons' orphan test reads a renamed
// session as live, so its daemon is cycled, not killed without relaunch, while
// a closed session's daemon is still an orphan.
func TestUpgradeSparesRenamedDaemon(t *testing.T) {
	b := newReaperBus(t)
	renamed := b.session(t, "up-renamed", b.socket)
	b.recordID(t, renamed, "$7")
	closed := b.session(t, "up-closed", b.socket)
	b.recordID(t, closed, "$8")
	renamedView(b, map[string]string{"up-new-name": "$7"})

	plans := PlanUpgrades([]DaemonProc{{PID: 10, Session: renamed}, {PID: 20, Session: closed}}, sessionNotGone, noDaemonBuild, Info{})
	for _, p := range plans {
		if want := p.Session == closed; p.Orphan != want {
			t.Errorf("%s: orphan=%v, want %v", p.Session, p.Orphan, want)
		}
	}
}
