package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// frozenAgentSecsDefault is how long the freeze signal must hold before the
// watchdog acts: the user's decision of 2026-12-04 (MUX-241).
const frozenAgentSecsDefault = 300

// frozenAttemptsPerHour caps automatic recoveries per role in any hour.
const frozenAttemptsPerHour = 2

// frozenSetting reads key from the environment, else the shell config files
// (bus.GetShellConfig), so a setting written in the config governs the daemon
// as it does every other documented setting.
func frozenSetting(key string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return bus.GetShellConfig("")[key]
}

// frozenAgentSecs is MUXCODE_FROZEN_AGENT_SECS, the freeze threshold; 0
// disables the watchdog. An unset, unparsable or negative value is the
// default.
func frozenAgentSecs() int64 {
	v, err := strconv.ParseInt(frozenSetting("MUXCODE_FROZEN_AGENT_SECS"), 10, 64)
	if err != nil || v < 0 {
		return frozenAgentSecsDefault
	}
	return v
}

// frozenCheckSecs samples the pane ten times per threshold, between once a
// second and once every 30 s.
func frozenCheckSecs(threshold int64) int64 {
	return min(max(threshold/10, 1), 30)
}

// frozenDrainSecs is how long a relaunched agent has to consume the requests
// it froze on (MUXCODE_FROZEN_DRAIN_SECS, default 120) before it is re-woken,
// and again before edit is alerted.
func frozenDrainSecs() int64 {
	if v, err := strconv.ParseInt(frozenSetting("MUXCODE_FROZEN_DRAIN_SECS"), 10, 64); err == nil && v > 0 {
		return v
	}
	return 120
}

// frozenWatch is the watchdog's per-role memory. attempts, gaveUp and alerts
// are persisted together (frozenState); the rest lives and dies with the
// daemon. loaded is false until the persisted state has been read — or found
// absent — and while it is false nothing is recovered and nothing is saved.
type frozenWatch struct {
	lastCheck  int64
	loaded     bool
	loadFailed bool               // the unreadable-state row is written once per failure spell
	pane       map[string]string  // role → the capture the current static spell began with
	since      map[string]int64   // role → when the signal began holding (0 = not holding)
	attempts   map[string][]int64 // role → recoveries inside the last hour
	gaveUp     map[string]bool    // role → alerted edit for the current hour's cap
	drain      map[string]*frozenDrain
	alerts     map[string]*frozenAlert // role/action → an alert not yet delivered
}

// frozenDrain is one recovery's pending check that the relaunched agent read
// the requests it froze on.
type frozenDrain struct {
	ids        []string
	due        int64
	rewoken    bool
	unreadable bool // frozen-agent-drain-unreadable already written
}

// frozenAlert is an alert to edit that stays queued until a send succeeds.
// Msg is built once, so every retry — in this daemon or the next — sends the
// same message id, and a send that landed before a crash is recognised
// (deliveredMessageIDs) rather than repeated. Failed records that the first
// failure was logged.
type frozenAlert struct {
	Role   string      `json:"role"`
	Msg    bus.Message `json:"message"`
	Failed bool        `json:"failed,omitempty"`
}

// frozenState is the watchdog's on-disk form, frozenStatePath: the cap and
// the undelivered alerts, written together so a restart can neither forget a
// kill nor drop an alert its suppression state says was sent.
type frozenState struct {
	Attempts map[string][]int64      `json:"attempts"`
	GaveUp   map[string]bool         `json:"gave_up"`
	Alerts   map[string]*frozenAlert `json:"alerts,omitempty"`
}

// frozenStatePath is where the cap survives a daemon restart or upgrade:
// without it a new daemon would grant two more kills inside the same hour.
func frozenStatePath(session string) string {
	return filepath.Join(bus.BusDir(session), "frozen-attempts.json")
}

// errFrozenStateUnknown refuses a save while the persisted state is unread:
// writing would replace a cap this daemon never saw.
var errFrozenStateUnknown = errors.New("the persisted frozen-agent state has not been read")

func (w *frozenWatch) init() {
	if w.pane == nil {
		w.pane = map[string]string{}
		w.since = map[string]int64{}
		w.attempts = map[string][]int64{}
		w.gaveUp = map[string]bool{}
		w.drain = map[string]*frozenDrain{}
		w.alerts = map[string]*frozenAlert{}
	}
}

func (w *frozenWatch) reset(role string) {
	delete(w.pane, role)
	delete(w.since, role)
}

// loadFrozenState restores the cap and the undelivered alerts from
// frozenStatePath. A missing file is a first run and restores nothing; an
// unreadable or malformed one is an error, never read as "no attempts".
func (d *Daemon) loadFrozenState() error {
	path := frozenStatePath(d.session)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var s frozenState
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("malformed %s: %w", path, err)
	}
	for role, at := range s.Attempts {
		d.frozen.attempts[role] = at
	}
	for role, gave := range s.GaveUp {
		d.frozen.gaveUp[role] = gave
	}
	for key, a := range s.Alerts {
		d.frozen.alerts[key] = a
	}
	return nil
}

// saveFrozenState writes the cap and the pending alerts. It refuses while the
// persisted state is unread (errFrozenStateUnknown).
func (d *Daemon) saveFrozenState() error {
	if !d.frozen.loaded {
		return errFrozenStateUnknown
	}
	data, err := json.Marshal(frozenState{Attempts: d.frozen.attempts, GaveUp: d.frozen.gaveUp, Alerts: d.frozen.alerts})
	if err != nil {
		return err
	}
	path := frozenStatePath(d.session)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// persistFrozenState saves for a change that is not a kill — an alert queued
// or delivered — and logs a failure; the in-memory state still acts.
func (d *Daemon) persistFrozenState() {
	if err := d.saveFrozenState(); err != nil {
		bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-state-unsaved",
			fmt.Sprintf("the frozen-agent state was not persisted, a daemon restart would lose it: %v", err))
	}
}

// ensureFrozenStateLoaded reads the persisted state until it succeeds. The
// first failure of a spell writes frozen-agent-state-unreadable, and the
// read that ends it frozen-agent-state-restored.
func (d *Daemon) ensureFrozenStateLoaded() {
	w := &d.frozen
	if w.loaded {
		return
	}
	if err := d.loadFrozenState(); err != nil {
		if !w.loadFailed {
			w.loadFailed = true
			bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-state-unreadable",
				fmt.Sprintf("the hourly cap cannot be read, so no agent is recovered automatically until it can: %v", err))
		}
		return
	}
	w.loaded = true
	if w.loadFailed {
		w.loadFailed = false
		bus.LogLifecycle(d.session, "info", "daemon", "frozen-agent-state-restored", "the hourly cap is readable again")
	}
}

// withholdRecovery records a freeze the watchdog will not act on because the
// cap cannot be kept.
func (d *Daemon) withholdRecovery(role, reason, evidence string) {
	bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-recovery-withheld",
		fmt.Sprintf("%s: not recovered — %s; %s", role, reason, evidence))
}

// checkFrozenAgents recovers a Claude agent whose TUI is alive but ignores
// every keystroke — a pane no send-keys road (deliver, reload, resume) can
// reach, which before MUX-241 only a human with `kill` recovered.
//
// The signal, decided by the user: the agent is alive, reads as active (not
// idle), holds an unread or consumed-but-unanswered request
// (bus.PendingWork, one task snapshot per sweep), and its pane capture is
// byte-identical — all four continuously for frozenAgentSecs. A live turn
// redraws its spinner counter every second, so a working agent is never
// static, and a static pane with nothing waiting is not a freeze. edit is
// never touched; neither is a stopped, reloading, restart-verifying, harness,
// spawn or health-excluded role, nor any non-Claude provider, whose idle
// probe is not trusted here and which cannot resume.
//
// The response is bus.KillAgent — SIGTERM then SIGKILL, relaunched
// resume-first — at most frozenAttemptsPerHour times per role per hour,
// counted on disk (frozenStatePath) so a daemon restart cannot reset it; a
// further freeze inside the hour sends edit one agent-frozen alert carrying
// the evidence and is left alone. The cap fails closed: while the state file
// is unreadable or malformed, or an attempt cannot be written before its
// kill, no agent is recovered (frozen-agent-recovery-withheld). A recovery is
// followed by a drain check (checkFrozenDrains). Alerts are queued, persisted
// with the cap, and retried every sweep — across daemon restarts — until a
// send succeeds (flushFrozenAlerts): a full inbox delays one, never loses it.
// Every action writes a frozen-agent-* lifecycle row naming the role and the
// evidence.
func (d *Daemon) checkFrozenAgents() {
	d.checkFrozenAgentsAt(time.Now().Unix())
}

func (d *Daemon) checkFrozenAgentsAt(now int64) {
	threshold := frozenAgentSecs()
	if threshold == 0 {
		return
	}
	w := &d.frozen
	w.init()
	if now-w.lastCheck < frozenCheckSecs(threshold) {
		return
	}
	w.lastCheck = now
	d.ensureFrozenStateLoaded()
	pending := d.pendingWork(d.session)
	d.checkFrozenDrains(now, pending)

	windows := d.sessionWindows()
	for _, role := range bus.KnownRoles {
		if !d.frozenWatched(role, windows) {
			w.reset(role)
			continue
		}
		unread, unanswered, perr := pending(role)
		if perr != nil || !d.agentAlive(d.session, role) || d.frIsIdle(d.session, role) || len(unread)+len(unanswered) == 0 {
			w.reset(role)
			continue
		}
		content, err := d.capturePane(bus.PaneTarget(d.session, role), 0)
		if err != nil {
			w.reset(role)
			continue
		}
		if prev, ok := w.pane[role]; !ok || prev != content {
			w.pane[role] = content
			w.since[role] = now
			continue
		}
		static := now - w.since[role]
		if static < threshold {
			continue
		}
		evidence := frozenEvidence(role, static, unread, unanswered, content)
		w.reset(role)
		d.respondToFreeze(role, now, evidence, unread)
	}
	d.flushFrozenAlerts()
}

// frozenWatched reports whether role is one the watchdog may judge at all.
func (d *Daemon) frozenWatched(role string, windows []string) bool {
	switch {
	case role == "edit", bus.WindowForRole(role) != role, bus.IsSpawnRole(role):
		return false
	case !roleHasWindow(windows, role), !bus.IsClaudeTUI(bus.ResolveProvider(role)):
		return false
	case bus.IsAgentHealthExcluded(d.session, role), bus.IsAgentStopped(d.session, role):
		return false
	case bus.IsReloading(d.session, role), bus.IsHarnessActive(d.session, role), bus.RestartVerificationActive(d.session, role):
		return false
	}
	return true
}

// respondToFreeze recovers role, or — past the hour's cap — alerts edit once.
// It fails closed: with the persisted cap unread, or the attempt not durably
// recorded, the freeze is logged as withheld and nothing is killed.
func (d *Daemon) respondToFreeze(role string, now int64, evidence string, unread []string) {
	w := &d.frozen
	if !w.loaded {
		d.withholdRecovery(role, "the hourly cap cannot be read", evidence)
		return
	}
	var recent []int64
	for _, at := range w.attempts[role] {
		if now-at < 3600 {
			recent = append(recent, at)
		}
	}
	w.attempts[role] = recent
	if len(recent) < frozenAttemptsPerHour {
		w.gaveUp[role] = false
	}
	ts := time.Now().Format("15:04:05")

	if len(recent) >= frozenAttemptsPerHour {
		if w.gaveUp[role] {
			return
		}
		w.gaveUp[role] = true
		fmt.Printf("  %s  Frozen-agent watchdog: %s frozen again after %d recoveries this hour — giving up\n", ts, role, len(recent))
		bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-giveup",
			fmt.Sprintf("%s: %d recoveries this hour — not restarted; %s", role, len(recent), evidence))
		d.queueFrozenAlert(role, "agent-frozen", fmt.Sprintf("%s is frozen again — %d automatic recoveries this hour, so it is left alone. Evidence: %s. "+
			"Recover it by hand with `muxcode kill %s`, or look at its pane first.", role, len(recent), evidence, role))
		d.persistFrozenState()
		return
	}

	w.attempts[role] = append(recent, now)
	if err := d.saveFrozenState(); err != nil {
		w.attempts[role] = recent
		d.withholdRecovery(role, fmt.Sprintf("its attempt could not be recorded: %v", err), evidence)
		return
	}
	fmt.Printf("  %s  Frozen-agent watchdog: %s frozen — killing and relaunching (attempt %d/%d this hour)\n",
		ts, role, len(w.attempts[role]), frozenAttemptsPerHour)
	bus.LogLifecycle(d.session, "warn", "daemon", "frozen-agent-detected",
		fmt.Sprintf("%s: attempt %d/%d this hour; %s", role, len(w.attempts[role]), frozenAttemptsPerHour, evidence))
	if len(unread) > 0 {
		w.drain[role] = &frozenDrain{ids: unread, due: now + frozenDrainSecs()}
	}
	go func() {
		err := d.recoverFrozen(d.session, role, evidence, func() { bus.TouchKeepaliveDaemon(d.session) })
		if errors.Is(err, bus.ErrKillRefused) {
			bus.LogLifecycle(d.session, "info", "daemon", "frozen-agent-recovery-refused", fmt.Sprintf("%s: not killed — %v", role, err))
			return
		}
		if err != nil {
			bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-restart-failed", fmt.Sprintf("%s: %v", role, err))
			return
		}
		bus.LogLifecycle(d.session, "info", "daemon", "frozen-agent-restarted", role)
	}()
}

// checkFrozenDrains confirms a recovered agent consumed the requests it froze
// on: drained writes frozen-agent-drained; still queued at the deadline
// re-wakes it once (frozen-agent-rewake), and still queued a second deadline
// later alerts edit (frozen-agent-undrained). An inbox that cannot be read
// decides nothing: the check is retried next sweep, its first failure logged
// once (frozen-agent-drain-unreadable).
func (d *Daemon) checkFrozenDrains(now int64, pending func(role string) (unread, unanswered []string, err error)) {
	for role, dr := range d.frozen.drain {
		if now < dr.due {
			continue
		}
		unread, _, err := pending(role)
		if err != nil {
			if !dr.unreadable {
				dr.unreadable = true
				bus.LogLifecycle(d.session, "warn", "daemon", "frozen-agent-drain-unreadable",
					fmt.Sprintf("%s: cannot tell whether %s were consumed, retried every sweep: %v", role, strings.Join(dr.ids, ", "), err))
			}
			continue
		}
		var still []string
		for _, id := range dr.ids {
			for _, u := range unread {
				if u == id {
					still = append(still, id)
				}
			}
		}
		switch {
		case len(still) == 0:
			bus.LogLifecycle(d.session, "info", "daemon", "frozen-agent-drained",
				fmt.Sprintf("%s: consumed %s", role, strings.Join(dr.ids, ", ")))
			delete(d.frozen.drain, role)
		case !dr.rewoken:
			dr.rewoken = true
			dr.due = now + frozenDrainSecs()
			bus.LogLifecycle(d.session, "warn", "daemon", "frozen-agent-rewake",
				fmt.Sprintf("%s: still queued after the relaunch: %s", role, strings.Join(still, ", ")))
			_ = d.frNotify(d.session, role)
		default:
			delete(d.frozen.drain, role)
			bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-undrained",
				fmt.Sprintf("%s: still queued after the relaunch and a re-wake: %s", role, strings.Join(still, ", ")))
			d.queueFrozenAlert(role, "agent-undrained", fmt.Sprintf("%s was recovered from a freeze but has not read %s — check its pane, or `muxcode deliver %s --force`.",
				role, strings.Join(still, ", "), role))
			d.persistFrozenState()
		}
	}
}

// queueFrozenAlert holds an alert for edit until flushFrozenAlerts delivers
// it; the caller persists it with the state that suppresses its repeat.
func (d *Daemon) queueFrozenAlert(role, action, text string) {
	d.frozen.alerts[role+"/"+action] = &frozenAlert{Role: role, Msg: bus.NewMessage("daemon", "edit", "event", action, text, "")}
}

// deliveredMessageIDs is every message id already in the session log or in
// edit's inbox — which Send writes first — read once per flush, so an alert
// sent just before a crash that lost the state update is recognised and not
// sent twice.
func (d *Daemon) deliveredMessageIDs() map[string]bool {
	ids := map[string]bool{}
	if data, err := os.ReadFile(bus.LogPath(d.session)); err == nil {
		for _, line := range bytes.Split(data, []byte("\n")) {
			var m struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(line, &m) == nil && m.ID != "" {
				ids[m.ID] = true
			}
		}
	}
	queued, _ := bus.Peek(d.session, "edit")
	for _, m := range queued {
		ids[m.ID] = true
	}
	return ids
}

// flushFrozenAlerts sends every queued alert to edit, dropping one only once
// its send succeeds — or deliveredMessageIDs, read once per flush and only
// when alerts are queued, shows an earlier send landed — and persisting the
// queue after any change. The first failure of each writes
// frozen-agent-alert-failed with the error; a later success writes
// frozen-agent-alert-delivered.
func (d *Daemon) flushFrozenAlerts() {
	if len(d.frozen.alerts) == 0 {
		return
	}
	delivered := d.deliveredMessageIDs()
	changed := false
	for key, a := range d.frozen.alerts {
		if delivered[a.Msg.ID] {
			delete(d.frozen.alerts, key)
			changed = true
			continue
		}
		if err := bus.Send(d.session, a.Msg); err != nil {
			if !a.Failed {
				a.Failed, changed = true, true
				bus.LogLifecycle(d.session, "error", "daemon", "frozen-agent-alert-failed",
					fmt.Sprintf("%s: %s not delivered to edit, retried every sweep: %v", a.Role, a.Msg.Action, err))
			}
			continue
		}
		delete(d.frozen.alerts, key)
		changed = true
		if a.Failed {
			bus.LogLifecycle(d.session, "info", "daemon", "frozen-agent-alert-delivered",
				fmt.Sprintf("%s: %s delivered to edit after retrying", a.Role, a.Msg.Action))
		}
		_ = d.frNotify(d.session, "edit")
	}
	if changed {
		d.persistFrozenState()
	}
}

// frozenEvidence is the signal as the rows and alerts state it; the pane's
// last line is scrubbed for role before it reaches either.
func frozenEvidence(role string, static int64, unread, unanswered []string, content string) string {
	last := ""
	for _, line := range strings.Split(content, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			last = t
		}
	}
	last, _ = bus.ScrubForRole(role, last)
	if r := []rune(last); len(r) > 80 {
		last = string(r[:80]) + "…"
	}
	return fmt.Sprintf("pane static %s while active; unread [%s]; unanswered [%s]; last line %q",
		formatWatchdogDuration(static), strings.Join(unread, ", "), strings.Join(unanswered, ", "), last)
}
