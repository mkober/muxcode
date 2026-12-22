package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

const frozenPane = "⏺ Bash(gh pr checks 294 --watch)\n  1 shell still running\n✻ Working… (12s · esc to interrupt)\n"

// frozenFixture drives checkFrozenAgentsAt over stubbed panes: pane, idle and
// unread are per role; recoveries and wakes are recorded.
type frozenFixture struct {
	d          *Daemon
	session    string
	pane       map[string]func() string
	idle       map[string]bool
	unread     map[string][]string
	unanswered map[string][]string
	pendingErr map[string]error
	liveWork   map[string]string
	liveErr    map[string]error
	liveSweeps int      // live-work views opened, one per sweep
	liveAsked  []string // roles asked about, in order
	recovered  chan string
	notified   []string
	snapshots  int
	now        int64
}

func newFrozenFixture(t *testing.T) *frozenFixture {
	t.Helper()
	session := testSession(t)
	t.Setenv("BUS_SESSION", session)
	t.Setenv("MUXCODE_FROZEN_AGENT_SECS", "300")
	t.Setenv("MUXCODE_FROZEN_DRAIN_SECS", "120")
	for _, r := range []string{"edit", "build", "test"} {
		t.Setenv(bus.RoleCLIEnvVar(r), "claude")
	}
	f := &frozenFixture{
		session: session, now: 1_000_000,
		pane:       map[string]func() string{},
		idle:       map[string]bool{},
		unread:     map[string][]string{},
		unanswered: map[string][]string{},
		pendingErr: map[string]error{},
		liveWork:   map[string]string{},
		liveErr:    map[string]error{},
		recovered:  make(chan string, 16),
	}
	origLive := liveWorkSweepFn
	liveWorkSweepFn = func(string) func(string) (string, error) {
		f.liveSweeps++
		return func(role string) (string, error) {
			f.liveAsked = append(f.liveAsked, role)
			return f.liveWork[role], f.liveErr[role]
		}
	}
	t.Cleanup(func() { liveWorkSweepFn = origLive })
	f.d = f.newDaemon()
	return f
}

// newDaemon is a Daemon on the fixture's stubs — called again, it is a
// restarted daemon on the same session.
func (f *frozenFixture) newDaemon() *Daemon {
	session := f.session
	d := New(session, 5, 8)
	d.windowNames = func(string) ([]string, error) { return []string{"edit", "build", "test"}, nil }
	d.agentAlive = func(string, string) bool { return true }
	d.frIsIdle = func(_, role string) bool { return f.idle[role] }
	d.capturePane = func(target string, _ int) (string, error) {
		for role, pane := range f.pane {
			if strings.HasPrefix(target, session+":"+role+".") {
				return pane(), nil
			}
		}
		return "❯ \n", nil
	}
	d.pendingWork = func(string) func(string) ([]string, []string, error) {
		f.snapshots++
		return func(role string) ([]string, []string, error) {
			return f.unread[role], f.unanswered[role], f.pendingErr[role]
		}
	}
	d.recoverFrozen = func(_, role, _ string, _ func()) error {
		f.recovered <- role
		return nil
	}
	d.frNotify = func(_, role string) error {
		f.notified = append(f.notified, role)
		return nil
	}
	return d
}

// freeze makes role's pane static, active and owed request ids.
func (f *frozenFixture) freeze(role string, ids ...string) {
	f.pane[role] = func() string { return frozenPane }
	f.unread[role] = ids
}

// run ticks every 30 s for secs seconds and returns the roles recovered.
func (f *frozenFixture) run(t *testing.T, secs int64) []string {
	t.Helper()
	for end := f.now + secs; f.now < end; {
		f.now += 30
		f.d.checkFrozenAgentsAt(f.now)
	}
	var got []string
	for {
		select {
		case role := <-f.recovered:
			got = append(got, role)
		case <-time.After(100 * time.Millisecond):
			return got
		}
	}
}

func (f *frozenFixture) rows(event string) []bus.LifecycleEntry {
	rows, _ := bus.FilterLifecycleLog(f.session, bus.LifecycleFilterOpts{Event: event})
	return rows
}

// alerts counts edit's alerts with action.
func (f *frozenFixture) alerts(t *testing.T, action string) int {
	t.Helper()
	msgs, _ := bus.Peek(f.session, "edit")
	n := 0
	for _, m := range msgs {
		if m.Action == action {
			n++
		}
	}
	return n
}

// MUX-241: static, active and owed work for the threshold — recovered, with
// the evidence on the row. Not a sample earlier. With no live background work
// this is also MUX-270's control: the hold-off must not swallow a real freeze.
//
// muxcode:control
func TestFrozenAgent_RecoveredAtTheThreshold(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.d.checkFrozenAgentsAt(f.now) // the spell's first sighting
	if got := f.run(t, 270); len(got) != 0 {
		t.Fatalf("recovered %v before the threshold", got)
	}
	if got := f.run(t, 30); len(got) != 1 || got[0] != "build" {
		t.Fatalf("recovered %v at the threshold, want [build]", got)
	}
	rows := f.rows("frozen-agent-detected")
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "pane static 5m") || !strings.Contains(rows[0].Detail, "unread [req-1]") {
		t.Errorf("frozen-agent-detected rows = %+v, want one carrying the evidence", rows)
	}
}

// MUX-270: an agent waiting on its own background shell — static, active,
// owing the request the shell answers — is held off however long it waits,
// spending no restart; once the work ends the threshold counts from there.
// The 2026-12-21 incident: the run agent was killed mid-script.
func TestFrozenAgent_LiveBackgroundWorkHoldsOff(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.liveWork["build"] = "background shell pid 59959 (bash scripts/test-x.sh)"
	if got := f.run(t, 1800); len(got) != 0 {
		t.Fatalf("an agent waiting on live work was recovered: %v", got)
	}
	if rows := f.rows("frozen-agent-detected"); len(rows) != 0 {
		t.Errorf("a held-off agent must not be detected, rows %+v", rows)
	}
	if n := len(f.d.frozen.attempts["build"]); n != 0 {
		t.Errorf("a hold-off spent %d of the hour's restarts", n)
	}

	delete(f.liveWork, "build")
	if got := f.run(t, 270); len(got) != 0 {
		t.Fatalf("recovered %v before a full threshold after the work ended", got)
	}
	if got := f.run(t, 60); len(got) != 1 || got[0] != "build" {
		t.Fatalf("once the work ends a static pane is a freeze again: recovered %v", got)
	}
}

// MUX-270: a process tree that cannot be read is no known work — the freeze
// is judged as before, and the unknown is logged once for the spell.
func TestFrozenAgent_UnreadableLiveWorkFallsBack(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.liveErr["build"] = errors.New("ps: operation not permitted")
	if got := f.run(t, 330); len(got) != 1 || got[0] != "build" {
		t.Fatalf("an unreadable tree must not hold the watchdog off: recovered %v", got)
	}
	if rows := f.rows("frozen-agent-live-work-unknown"); len(rows) != 1 {
		t.Errorf("want one frozen-agent-live-work-unknown row for the spell, have %d", len(rows))
	}
}

// MUX-270 D1/D2: an episode of live work writes one frozen-agent-held row
// once it holds off a detection, and one agent-live-work-long alert once the
// hold reaches the ceiling — nothing killed, no restart spent. A second
// episode after the work ends gets its own row and alert.
func TestFrozenAgent_LiveWorkHoldRowAndAlertPerEpisode(t *testing.T) {
	f := newFrozenFixture(t)
	t.Setenv("MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS", "900")
	f.freeze("build", "req-1")
	f.liveWork["build"] = "background shell pid 59959 (bash scripts/test-x.sh)"
	if got := f.run(t, 1800); len(got) != 0 {
		t.Fatalf("a held-off agent was recovered: %v", got)
	}
	held := f.rows("frozen-agent-held")
	if len(held) != 1 || !strings.Contains(held[0].Detail, "pid 59959") {
		t.Errorf("frozen-agent-held rows = %+v, want one naming the work", held)
	}
	if n := f.alerts(t, "agent-live-work-long"); n != 1 {
		t.Errorf("edit holds %d agent-live-work-long alerts, want 1", n)
	}
	if n := len(f.d.frozen.attempts["build"]); n != 0 {
		t.Errorf("the hold spent %d restarts", n)
	}

	delete(f.liveWork, "build")
	f.run(t, 30)
	f.liveWork["build"] = "background shell pid 60001 (bash scripts/test-y.sh)"
	if got := f.run(t, 1800); len(got) != 0 {
		t.Fatalf("the second episode was recovered: %v", got)
	}
	if held := f.rows("frozen-agent-held"); len(held) != 2 || !strings.Contains(held[1].Detail, "pid 60001") {
		t.Errorf("a new episode must write its own row, rows %+v", held)
	}
	if n := f.alerts(t, "agent-live-work-long"); n != 2 {
		t.Errorf("a new episode must send its own alert, edit holds %d", n)
	}
}

// MUX-270 D1: a ceiling of 0 sends no alert; the hold and its row stand.
func TestFrozenAgent_LiveWorkAlertOff(t *testing.T) {
	f := newFrozenFixture(t)
	t.Setenv("MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS", "0")
	f.freeze("build", "req-1")
	f.liveWork["build"] = "background shell pid 59959"
	if got := f.run(t, 7200); len(got) != 0 {
		t.Fatalf("recovered %v", got)
	}
	if n := f.alerts(t, "agent-live-work-long"); n != 0 {
		t.Errorf("alert off, yet edit holds %d agent-live-work-long alerts", n)
	}
	if rows := f.rows("frozen-agent-held"); len(rows) != 1 {
		t.Errorf("want one frozen-agent-held row, have %d", len(rows))
	}
}

// MUX-270 D1: a hold shorter than the ceiling alerts nobody.
//
// muxcode:control
func TestFrozenAgent_LiveWorkHoldBelowCeilingSendsNoAlert(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.liveWork["build"] = "background shell pid 59959"
	f.run(t, 3000)
	if n := f.alerts(t, "agent-live-work-long"); n != 0 {
		t.Errorf("a 50-minute hold under the 3600 s default sent %d alerts", n)
	}
	if rows := f.rows("frozen-agent-held"); len(rows) != 1 {
		t.Errorf("the hold itself must still be logged once, have %d rows", len(rows))
	}
}

// MUX-270 review: the unknown row counts as written only once it lands — a
// failed write is retried on the next sweep, and once one succeeds the spell
// is reported and no further row is written.
func TestFrozenAgent_UnknownRowRetriedAfterAFailedWrite(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.liveErr["build"] = errors.New("ps: operation not permitted")
	attempts, failing := 0, true
	orig := frozenLogChecked
	frozenLogChecked = func(session, level, source, event, detail string) error {
		attempts++
		if failing {
			return errors.New("lifecycle log unwritable")
		}
		return orig(session, level, source, event, detail)
	}
	t.Cleanup(func() { frozenLogChecked = orig })

	f.run(t, 60)
	if attempts < 2 {
		t.Fatalf("a failed write must be retried next sweep, attempted %d times", attempts)
	}
	failing = false
	f.run(t, 60)
	before := attempts
	f.run(t, 90)
	if attempts != before {
		t.Errorf("once written, the spell must not be logged again: %d more attempts", attempts-before)
	}
	if rows := f.rows("frozen-agent-live-work-unknown"); len(rows) != 1 {
		t.Errorf("want exactly one row once the write succeeds, have %d", len(rows))
	}
}

// MUX-270 review: one sweep opens one live-work view for every role it
// judges, and a sweep with no eligible role asks nothing.
func TestFrozenAgent_OneLiveWorkViewPerSweep(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.freeze("test", "req-2")
	f.now += 30
	f.d.checkFrozenAgentsAt(f.now)
	if f.liveSweeps != 1 || len(f.liveAsked) != 2 {
		t.Errorf("one sweep over build and test: %d views, roles asked %v; want 1 view, both roles", f.liveSweeps, f.liveAsked)
	}

	g := newFrozenFixture(t)
	g.now += 30
	g.d.checkFrozenAgentsAt(g.now)
	if len(g.liveAsked) != 0 {
		t.Errorf("no eligible role must ask nothing, asked %v", g.liveAsked)
	}
}

// Negative control: a long turn redraws its counter every second — never
// static, never killed however long it runs.
func TestFrozenAgent_LongTurnIsLeftAlone(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	secs := 0
	f.pane["build"] = func() string { secs++; return fmt.Sprintf("✻ Working… (%ds · esc to interrupt)\n", secs) }
	if got := f.run(t, 1800); len(got) != 0 {
		t.Fatalf("a progressing turn was recovered: %v", got)
	}
}

// Negative controls: a static pane with nothing owed, and an idle one, are
// not freezes.
func TestFrozenAgent_StaticPaneWithNothingOwedOrIdleIsLeftAlone(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build")
	f.freeze("test", "req-2")
	f.idle["test"] = true
	if got := f.run(t, 1800); len(got) != 0 {
		t.Fatalf("recovered %v", got)
	}
}

// Owed work that was consumed and never answered counts as much as unread.
func TestFrozenAgent_ConsumedUnansweredCounts(t *testing.T) {
	f := newFrozenFixture(t)
	f.pane["build"] = func() string { return frozenPane }
	f.unanswered["build"] = []string{"task-1"}
	if got := f.run(t, 330); len(got) != 1 {
		t.Fatalf("recovered %v, want build", got)
	}
}

func TestFrozenAgent_EditIsNeverRestarted(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("edit", "req-1")
	if got := f.run(t, 1800); len(got) != 0 {
		t.Fatalf("edit was recovered: %v", got)
	}
	if rows := f.rows("frozen-agent-giveup"); len(rows) != 0 {
		t.Errorf("edit must not even be judged, got %+v", rows)
	}
}

// Two recoveries in an hour, then a third freeze is left alone with exactly
// one alert to edit carrying the evidence — and the cap re-arms after the
// hour.
func TestFrozenAgent_ThirdFreezeInAnHourAlertsOnce(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	if got := f.run(t, 330); len(got) != 1 {
		t.Fatalf("first freeze: recovered %v", got)
	}
	if got := f.run(t, 330); len(got) != 1 {
		t.Fatalf("second freeze: recovered %v", got)
	}
	if got := f.run(t, 1200); len(got) != 0 {
		t.Fatalf("third freeze inside the hour was recovered: %v", got)
	}
	if n := f.alerts(t, "agent-frozen"); n != 1 {
		t.Errorf("edit holds %d agent-frozen alerts, want 1", n)
	}
	if rows := f.rows("frozen-agent-giveup"); len(rows) != 1 || !strings.Contains(rows[0].Detail, "unread [req-1]") {
		t.Errorf("giveup rows = %+v, want one carrying the evidence", rows)
	}
	if got := f.run(t, 3600); len(got) == 0 {
		t.Error("the cap must re-arm once the hour has passed")
	}
}

// After a recovery: requests still unread at the deadline get one re-wake,
// then an alert. Control: requests consumed are recorded drained.
func TestFrozenAgent_DrainCheckRewakesThenAlerts(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	if got := f.run(t, 330); len(got) != 1 {
		t.Fatalf("recovered %v", got)
	}
	f.pane["build"] = func() string { return "❯ \n" }
	f.idle["build"] = true
	f.run(t, 120)
	if len(f.rows("frozen-agent-rewake")) != 1 || !strings.Contains(strings.Join(f.notified, ","), "build") {
		t.Fatalf("rewake rows %+v notified %v — want one re-wake of build", f.rows("frozen-agent-rewake"), f.notified)
	}
	f.run(t, 120)
	if len(f.rows("frozen-agent-undrained")) != 1 || f.alerts(t, "agent-undrained") != 1 {
		t.Errorf("undrained rows %+v alerts %d — want one each", f.rows("frozen-agent-undrained"), f.alerts(t, "agent-undrained"))
	}

	g := newFrozenFixture(t)
	g.freeze("build", "req-1")
	g.run(t, 330)
	g.unread["build"] = nil
	g.idle["build"] = true
	g.run(t, 120)
	if len(g.rows("frozen-agent-drained")) != 1 || len(g.rows("frozen-agent-rewake")) != 0 {
		t.Errorf("a drained agent: drained %+v rewake %+v", g.rows("frozen-agent-drained"), g.rows("frozen-agent-rewake"))
	}
}

// An inbox the drain check cannot read decides nothing: no drained row, one
// unreadable row however many sweeps it lasts. Control: once readable, the
// queued request is found still unread and re-woken.
func TestFrozenAgent_UnreadableInboxIsNotDrained(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.run(t, 330)
	f.idle["build"] = true
	f.unread["build"] = nil
	f.pendingErr["build"] = errors.New("permission denied")
	f.run(t, 300)
	if len(f.rows("frozen-agent-drained")) != 0 {
		t.Errorf("an unreadable inbox was read as drained: %+v", f.rows("frozen-agent-drained"))
	}
	if n := len(f.rows("frozen-agent-drain-unreadable")); n != 1 {
		t.Errorf("unreadable rows %d, want one", n)
	}
	f.pendingErr["build"] = nil
	f.unread["build"] = []string{"req-1"}
	f.run(t, 30)
	if len(f.rows("frozen-agent-rewake")) != 1 {
		t.Errorf("control: rewake rows %+v once the inbox reads", f.rows("frozen-agent-rewake"))
	}
}

// A role whose pending work cannot be read is never judged frozen.
// Control: the same pane with readable owed work is recovered.
func TestFrozenAgent_UnreadablePendingWorkIsNotAFreeze(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.pendingErr["build"] = errors.New("task list unreadable")
	if got := f.run(t, 660); len(got) != 0 {
		t.Fatalf("recovered %v on unreadable pending work", got)
	}
	f.pendingErr["build"] = nil
	if got := f.run(t, 330); len(got) != 1 {
		t.Errorf("control: recovered %v, want build", got)
	}
}

// A kill KillAgent refused — the agent resumed a live turn between detection
// and recovery — is logged as refused, not as a failed restart. Control: any
// other error is a failed restart.
func TestFrozenAgent_RefusedKillIsNotAFailure(t *testing.T) {
	for name, c := range map[string]struct {
		err       error
		row, none string
	}{
		"refused": {fmt.Errorf("%w: build's pane shows a live turn", bus.ErrKillRefused), "frozen-agent-recovery-refused", "frozen-agent-restart-failed"},
		"failed":  {errors.New("SIGKILL pid 7: operation not permitted"), "frozen-agent-restart-failed", "frozen-agent-recovery-refused"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFrozenFixture(t)
			f.d.recoverFrozen = func(_, role, _ string, _ func()) error {
				f.recovered <- role
				return c.err
			}
			f.freeze("build", "req-1")
			f.run(t, 330)
			var got []bus.LifecycleEntry
			for deadline := time.Now().Add(2 * time.Second); len(got) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				got = f.rows(c.row)
			}
			if len(got) != 1 || len(f.rows(c.none)) != 0 {
				t.Errorf("%s rows %+v, %s rows %+v", c.row, got, c.none, f.rows(c.none))
			}
		})
	}
}

// The cap survives a daemon restart: a new daemon after two recoveries does
// not grant a third kill inside the hour. Control: once the hour has passed,
// a new daemon recovers again.
func TestFrozenAgent_CapSurvivesADaemonRestart(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.run(t, 330)
	f.run(t, 330)
	if n := f.rows("frozen-agent-detected"); len(n) != 2 {
		t.Fatalf("detected rows %d, want 2 before the restart", len(n))
	}
	f.d = f.newDaemon()
	if got := f.run(t, 600); len(got) != 0 {
		t.Fatalf("a restarted daemon recovered %v inside the hour", got)
	}
	if rows := f.rows("frozen-agent-giveup"); len(rows) != 1 {
		t.Errorf("giveup rows = %+v, want one from the restarted daemon", rows)
	}
	f.now += 3600
	f.d = f.newDaemon()
	if got := f.run(t, 330); len(got) != 1 {
		t.Errorf("after the hour a restarted daemon recovered %v, want build", got)
	}
}

// writeConfig points MUXCODE_CONFIG at a file holding lines.
func writeConfig(t *testing.T, lines ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUXCODE_CONFIG", path)
}

// Both settings resolve environment, then the config file, then the default.
func TestFrozenAgent_SettingsReadTheConfigFile(t *testing.T) {
	cases := []struct {
		name, env, config string
		wantRecovered     bool
	}{
		{"config disables", "", "0", false},
		{"environment overrides config", "300", "0", true},
		{"invalid config is the default", "", "soon", true},
		{"control: neither set is the default", "", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFrozenFixture(t)
			t.Setenv("MUXCODE_FROZEN_AGENT_SECS", c.env)
			writeConfig(t, "MUXCODE_FROZEN_AGENT_SECS="+c.config)
			f.freeze("build", "req-1")
			if got := f.run(t, 330); (len(got) == 1) != c.wantRecovered {
				t.Errorf("recovered %v, want recovered=%v", got, c.wantRecovered)
			}
		})
	}
	t.Run("drain seconds from config", func(t *testing.T) {
		f := newFrozenFixture(t)
		t.Setenv("MUXCODE_FROZEN_DRAIN_SECS", "")
		writeConfig(t, "MUXCODE_FROZEN_DRAIN_SECS=30")
		f.freeze("build", "req-1")
		f.run(t, 330)
		f.idle["build"] = true
		f.run(t, 60)
		if len(f.rows("frozen-agent-rewake")) != 1 {
			t.Errorf("rewake rows %+v — a 30 s drain from config must re-wake within 60 s", f.rows("frozen-agent-rewake"))
		}
	})
}

// countMatching counts rows whose detail contains s.
func countMatching(rows []bus.LifecycleEntry, s string) int {
	n := 0
	for _, r := range rows {
		if strings.Contains(r.Detail, s) {
			n++
		}
	}
	return n
}

// fillEdit fills edit's inbox until it refuses at its cap, whatever it held
// already (a drain check may have alerted it), and returns one filler's id.
func (f *frozenFixture) fillEdit(t *testing.T) string {
	t.Helper()
	var id string
	for i := 0; i <= bus.InboxCap; i++ {
		m := bus.NewMessage("build", "edit", "event", "filler", fmt.Sprintf("filler %d", i), "")
		err := bus.Send(f.session, m)
		if errors.Is(err, bus.ErrInboxFull) && id != "" {
			return id
		}
		if err != nil {
			t.Fatalf("filler %d: %v", i, err)
		}
		id = m.ID
	}
	t.Fatalf("edit's inbox took %d fillers without reaching its cap", bus.InboxCap+1)
	return ""
}

// An alert refused by a full inbox is kept and retried: none while full, a
// failure row naming the error, then exactly one once there is room — for
// the giveup alert and the undrained alert alike.
func TestFrozenAgent_AlertsSurviveAFullInbox(t *testing.T) {
	t.Run("agent-frozen", func(t *testing.T) {
		f := newFrozenFixture(t)
		f.freeze("build", "req-1")
		f.run(t, 330)
		f.run(t, 330)
		f.unread["build"], f.unanswered["build"] = nil, []string{"task-1"}
		filler := f.fillEdit(t)
		f.run(t, 600)
		failed := func() int { return countMatching(f.rows("frozen-agent-alert-failed"), "agent-frozen") }
		if n := f.alerts(t, "agent-frozen"); n != 0 || failed() != 1 {
			t.Fatalf("alerts %d, failed rows %+v — want none delivered, one failure row", n, f.rows("frozen-agent-alert-failed"))
		}
		if _, err := bus.ConsumeByID(f.session, "edit", filler); err != nil {
			t.Fatal(err)
		}
		f.run(t, 600)
		delivered := countMatching(f.rows("frozen-agent-alert-delivered"), "agent-frozen")
		if n := f.alerts(t, "agent-frozen"); n != 1 || delivered != 1 || failed() != 1 {
			t.Errorf("alerts %d, delivered rows %+v — want exactly one eventual delivery", n, f.rows("frozen-agent-alert-delivered"))
		}
	})
	t.Run("agent-undrained", func(t *testing.T) {
		f := newFrozenFixture(t)
		f.freeze("build", "req-1")
		f.run(t, 330)
		f.pane["build"] = func() string { return "❯ \n" }
		f.idle["build"] = true
		filler := f.fillEdit(t)
		f.run(t, 300)
		if n := f.alerts(t, "agent-undrained"); n != 0 || len(f.rows("frozen-agent-undrained")) != 1 {
			t.Fatalf("alerts %d, undrained rows %+v — want the row, no alert yet", n, f.rows("frozen-agent-undrained"))
		}
		if _, err := bus.ConsumeByID(f.session, "edit", filler); err != nil {
			t.Fatal(err)
		}
		f.run(t, 300)
		if n := f.alerts(t, "agent-undrained"); n != 1 {
			t.Errorf("alerts %d — want exactly one eventual delivery", n)
		}
	})
}

// MUX-270 review: two live-work episodes reaching the ceiling while edit's
// inbox is full each keep their own pending alert — the second does not
// replace the first — and both are delivered once there is room.
func TestFrozenAgent_LiveWorkAlertsOfTwoEpisodesSurviveAFullInbox(t *testing.T) {
	f := newFrozenFixture(t)
	t.Setenv("MUXCODE_FROZEN_LIVE_WORK_ALERT_SECS", "600")
	f.freeze("build", "req-1")
	f.fillEdit(t)
	f.liveWork["build"] = "background shell pid 59959"
	f.run(t, 900)
	delete(f.liveWork, "build")
	f.run(t, 30)
	f.liveWork["build"] = "background shell pid 60001"
	f.run(t, 900)
	if n := f.alerts(t, "agent-live-work-long"); n != 0 || len(f.d.frozen.alerts) != 2 {
		t.Fatalf("edit full: %d delivered, %d pending — want none delivered, two pending", n, len(f.d.frozen.alerts))
	}

	queued, _ := bus.Peek(f.session, "edit")
	for _, m := range queued[:2] {
		if _, err := bus.ConsumeByID(f.session, "edit", m.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, 60)
	msgs, _ := bus.Peek(f.session, "edit")
	var got []string
	for _, m := range msgs {
		if m.Action == "agent-live-work-long" {
			got = append(got, m.Payload)
		}
	}
	if len(got) != 2 || !strings.Contains(strings.Join(got, "\n"), "pid 59959") || !strings.Contains(strings.Join(got, "\n"), "pid 60001") {
		t.Errorf("delivered %q — want one alert per episode, both episodes named", got)
	}
	if len(f.d.frozen.alerts) != 0 {
		t.Errorf("%d alerts still pending after delivery", len(f.d.frozen.alerts))
	}
}

// giveUpWithEditFull drives build to the third freeze with edit's inbox full,
// so the agent-frozen alert is queued undelivered, and returns a filler id.
func (f *frozenFixture) giveUpWithEditFull(t *testing.T) string {
	t.Helper()
	f.freeze("build", "req-1")
	f.run(t, 330)
	f.run(t, 330)
	f.unread["build"], f.unanswered["build"] = nil, []string{"task-1"}
	filler := f.fillEdit(t)
	f.run(t, 600)
	if len(f.rows("frozen-agent-giveup")) != 1 || f.alerts(t, "agent-frozen") != 0 {
		t.Fatalf("fixture: giveup rows %+v, alerts %d — want a giveup with its alert undelivered", f.rows("frozen-agent-giveup"), f.alerts(t, "agent-frozen"))
	}
	return filler
}

// A pending alert survives a daemon restart: the new daemon restores it with
// the cap that suppresses its repeat and delivers it once there is room —
// for agent-frozen and agent-undrained alike.
func TestFrozenAgent_PendingAlertsSurviveARestart(t *testing.T) {
	t.Run("agent-frozen", func(t *testing.T) {
		f := newFrozenFixture(t)
		filler := f.giveUpWithEditFull(t)
		f.d = f.newDaemon()
		if _, err := bus.ConsumeByID(f.session, "edit", filler); err != nil {
			t.Fatal(err)
		}
		f.run(t, 600)
		if n := f.alerts(t, "agent-frozen"); n != 1 {
			t.Errorf("alerts %d after the restart, want exactly one", n)
		}
		if len(f.rows("frozen-agent-giveup")) != 1 {
			t.Errorf("the restarted daemon gave up again: %+v", f.rows("frozen-agent-giveup"))
		}
	})
	t.Run("agent-undrained", func(t *testing.T) {
		f := newFrozenFixture(t)
		f.freeze("build", "req-1")
		f.run(t, 330)
		f.pane["build"] = func() string { return "❯ \n" }
		f.idle["build"] = true
		filler := f.fillEdit(t)
		f.run(t, 300)
		if len(f.rows("frozen-agent-undrained")) != 1 || f.alerts(t, "agent-undrained") != 0 {
			t.Fatalf("fixture: want an undrained alert queued undelivered")
		}
		f.d = f.newDaemon()
		if _, err := bus.ConsumeByID(f.session, "edit", filler); err != nil {
			t.Fatal(err)
		}
		f.run(t, 300)
		if n := f.alerts(t, "agent-undrained"); n != 1 {
			t.Errorf("alerts %d after the restart, want exactly one", n)
		}
	})
}

// Controls: an alert already delivered is not sent again by a restarted
// daemon, nor is one whose send landed just before a crash lost the state
// update.
func TestFrozenAgent_DeliveredAlertsAreNotRepeatedAfterARestart(t *testing.T) {
	t.Run("delivered", func(t *testing.T) {
		f := newFrozenFixture(t)
		f.freeze("build", "req-1")
		f.run(t, 330)
		f.run(t, 330)
		f.unread["build"], f.unanswered["build"] = nil, []string{"task-1"}
		f.run(t, 600)
		if n := f.alerts(t, "agent-frozen"); n != 1 {
			t.Fatalf("fixture: alerts %d, want one", n)
		}
		f.d = f.newDaemon()
		f.run(t, 600)
		if n := f.alerts(t, "agent-frozen"); n != 1 {
			t.Errorf("alerts %d after the restart, want still one", n)
		}
	})
	t.Run("sent before a crash", func(t *testing.T) {
		f := newFrozenFixture(t)
		filler := f.giveUpWithEditFull(t)
		data, err := os.ReadFile(frozenStatePath(f.session))
		if err != nil {
			t.Fatal(err)
		}
		var s frozenState
		if err := json.Unmarshal(data, &s); err != nil || s.Alerts["build/agent-frozen"] == nil {
			t.Fatalf("state %s holds no pending agent-frozen alert (%v)", data, err)
		}
		if _, err := bus.ConsumeByID(f.session, "edit", filler); err != nil {
			t.Fatal(err)
		}
		if err := bus.Send(f.session, s.Alerts["build/agent-frozen"].Msg); err != nil {
			t.Fatal(err)
		}
		f.d = f.newDaemon()
		f.run(t, 600)
		if n := f.alerts(t, "agent-frozen"); n != 1 {
			t.Errorf("alerts %d, want the one sent before the crash and no repeat", n)
		}
	})
}

// The per-flush delivered set holds a message consumed from edit's inbox (the
// session log) and one still queued there. Control: an id never sent is not
// in it.
func TestFrozenAgent_DeliveredMessageIDs(t *testing.T) {
	f := newFrozenFixture(t)
	consumed := bus.NewMessage("daemon", "edit", "event", "agent-frozen", "consumed", "")
	queued := bus.NewMessage("daemon", "edit", "event", "agent-undrained", "queued", "")
	for _, m := range []bus.Message{consumed, queued} {
		if err := bus.Send(f.session, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := bus.ConsumeByID(f.session, "edit", consumed.ID); err != nil {
		t.Fatal(err)
	}
	ids := f.d.deliveredMessageIDs()
	if !ids[consumed.ID] || !ids[queued.ID] {
		t.Errorf("delivered set misses a sent message: consumed %v queued %v", ids[consumed.ID], ids[queued.ID])
	}
	if ids[bus.NewMessage("daemon", "edit", "event", "x", "never sent", "").ID] {
		t.Error("an id never sent must not read as delivered")
	}
}

// The cap fails closed: an attempt that cannot be written is not acted on.
// Control: once the write succeeds, the next freeze is recovered.
func TestFrozenAgent_UnrecordableAttemptIsWithheld(t *testing.T) {
	f := newFrozenFixture(t)
	blocker := frozenStatePath(f.session) + ".tmp"
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.freeze("build", "req-1")
	if got := f.run(t, 330); len(got) != 0 {
		t.Fatalf("recovered %v with its attempt unrecorded", got)
	}
	if len(f.rows("frozen-agent-recovery-withheld")) != 1 || len(f.rows("frozen-agent-detected")) != 0 {
		t.Errorf("withheld %+v detected %+v — want one withheld row, no detection", f.rows("frozen-agent-recovery-withheld"), f.rows("frozen-agent-detected"))
	}
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	if got := f.run(t, 330); len(got) != 1 {
		t.Errorf("control: recovered %v once the attempt can be written, want build", got)
	}
}

// The cap fails closed on a state file it cannot read — malformed, or not a
// file — rather than reading it as no attempts. Control: once readable, the
// state is restored and recovery resumes. A missing file is a first run (every
// other test).
func TestFrozenAgent_UnreadableStateWithholdsRecovery(t *testing.T) {
	for name, corrupt := range map[string]func(path string) error{
		"malformed":  func(p string) error { return os.WriteFile(p, []byte("{"), 0o644) },
		"not a file": func(p string) error { return os.MkdirAll(filepath.Join(p, "x"), 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFrozenFixture(t)
			path := frozenStatePath(f.session)
			if err := corrupt(path); err != nil {
				t.Fatal(err)
			}
			f.freeze("build", "req-1")
			if got := f.run(t, 660); len(got) != 0 {
				t.Fatalf("recovered %v over unreadable state", got)
			}
			if n := len(f.rows("frozen-agent-state-unreadable")); n != 1 {
				t.Errorf("unreadable rows %d, want one per failure spell", n)
			}
			if len(f.rows("frozen-agent-recovery-withheld")) == 0 {
				t.Error("the withheld freeze must be logged")
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if got := f.run(t, 330); len(got) != 1 {
				t.Errorf("control: recovered %v once the state is readable, want build", got)
			}
			if len(f.rows("frozen-agent-state-restored")) != 1 {
				t.Error("the read that ends the spell must be logged")
			}
		})
	}
}

// One pending-work snapshot per sweep, shared by the drain check and
// detection.
func TestFrozenAgent_OneSnapshotPerSweep(t *testing.T) {
	f := newFrozenFixture(t)
	f.freeze("build", "req-1")
	f.run(t, 330)
	f.snapshots = 0
	f.run(t, 300)
	if f.snapshots != 10 {
		t.Errorf("%d snapshots over 10 sweeps, want 10", f.snapshots)
	}
}

func TestFrozenAgent_DisabledReadsNoPane(t *testing.T) {
	f := newFrozenFixture(t)
	t.Setenv("MUXCODE_FROZEN_AGENT_SECS", "0")
	captured := false
	f.d.capturePane = func(string, int) (string, error) { captured = true; return frozenPane, nil }
	f.freeze("build", "req-1")
	if got := f.run(t, 1800); len(got) != 0 || captured {
		t.Fatalf("disabled watchdog recovered %v, captured %v", got, captured)
	}
}
