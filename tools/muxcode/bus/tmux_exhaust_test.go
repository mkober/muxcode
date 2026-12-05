package bus

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every test that collects diagnose evidence would otherwise read the host's
// real tmux server — run-shell on it, lsof of it. Tests that want a load set
// their own (tmuxExhaustSession).
func init() {
	readTmuxLoadFn = func() (TmuxLoad, error) { return TmuxLoad{}, errors.New("tmux load not read in tests") }
}

const exhaustSession = "tmux-exhaust"

func tmuxErr(stderr string) error {
	return &TmuxError{Args: []string{"split-window"}, Stderr: stderr, Err: errors.New("exit status 1")}
}

var (
	filesFull = "create pane failed: fork failed: Too many open files"
	ptyFull   = "create window failed: fork failed: Device not configured"
)

// tmuxExhaustSession isolates the bus and lifecycle log and stubs the load
// reading with *load / *loadErr, which the test may change between checks.
func tmuxExhaustSession(t *testing.T) (session string, load *TmuxLoad, loadErr *error) {
	t.Helper()
	useTempBusDir(t)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	t.Setenv("MUXCODE_TMUX_FILES_WARN_PCT", "")
	emptyConfig := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(emptyConfig, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUXCODE_CONFIG", emptyConfig)
	if err := os.MkdirAll(BusDir(exhaustSession), 0o755); err != nil {
		t.Fatal(err)
	}
	load, loadErr = &TmuxLoad{PID: 3817, Files: 100, Limit: 256}, new(error)
	old := readTmuxLoadFn
	readTmuxLoadFn = func() (TmuxLoad, error) { return *load, *loadErr }
	t.Cleanup(func() { readTmuxLoadFn = old })
	return exhaustSession, load, loadErr
}

func countEvents(t *testing.T, session, event string) int {
	t.Helper()
	n := 0
	for _, e := range lifecycleEvents(t, session) {
		if e == event {
			n++
		}
	}
	return n
}

// episodeFor is the session's open episode on ceiling, or nil.
func episodeFor(session, ceiling string) *TmuxEpisode {
	for _, ep := range ReadTmuxEpisodes(session) {
		if ep.Ceiling == ceiling {
			return &ep
		}
	}
	return nil
}

// MUX-254 Phase 3: the two ceilings are read from tmux's own stderr; a
// missing session, an exhaustion text outside a tmux error, and nil are not
// exhaustion — the negative controls.
func TestClassifyTmuxExhaustion(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"open-file limit", tmuxErr(filesFull), TmuxCeilingFiles},
		{"pty ceiling", tmuxErr(ptyFull), TmuxCeilingPTY},
		{"wrapped", errors.Join(errors.New("splitting window"), tmuxErr(filesFull)), TmuxCeilingFiles},
		{"missing session", tmuxErr("can't find session: nosuch"), ""},
		{"the text outside a tmux error", errors.New("open spawn.json: Too many open files"), ""},
		{"nil", nil, ""},
	} {
		if got := ClassifyTmuxExhaustion(c.err); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// One row and one alert per episode: repeated failures renew it silently, a
// missing session raises nothing, and a pane failure names its ceiling.
func TestNoteTmuxFailureAlertsOncePerEpisode(t *testing.T) {
	session, _, _ := tmuxExhaustSession(t)
	missing := tmuxErr("can't find session: nosuch")
	if err := NoteTmuxFailure(session, missing); err != missing {
		t.Errorf("a missing session's error changed: %v", err)
	}
	if len(ReadTmuxEpisodes(session)) != 0 || InboxCount(session, "edit") != 0 || countEvents(t, session, "tmux-exhausted") != 0 {
		t.Fatal("negative control: a missing session opened an exhaustion episode")
	}

	full := tmuxErr(filesFull)
	for i := 0; i < 3; i++ {
		err := NoteTmuxFailure(session, full)
		if !strings.Contains(err.Error(), TmuxCeilingFiles+" reached") || !strings.Contains(err.Error(), "Too many open files") || !errors.Is(err, full) {
			t.Fatalf("failure %d: %v — want the ceiling named and tmux's text kept", i, err)
		}
	}
	if n := countEvents(t, session, "tmux-exhausted"); n != 1 {
		t.Errorf("%d tmux-exhausted rows for one episode, want 1", n)
	}
	if n := InboxCount(session, "edit"); n != 1 {
		t.Errorf("%d alerts to edit for one episode, want 1", n)
	}
	if ep := episodeFor(session, TmuxCeilingFiles); ep == nil || ep.Level != TmuxLevelExhausted {
		t.Fatalf("episode %+v", ep)
	}
	msgs, _ := Peek(session, "edit")
	if len(msgs) != 1 || !strings.Contains(msgs[0].Payload, "launchctl limit maxfiles") || !strings.Contains(msgs[0].Payload, "close muxcode sessions") {
		t.Errorf("alert does not name both remedies: %+v", msgs)
	}
}

// Review comment 4809001698: an alert refused by edit's full inbox is not
// lost — the episode records it undelivered, writes tmux-alert-undelivered,
// and the next report delivers it once; later renewals send nothing.
func TestTmuxAlertRetriedAfterFullInbox(t *testing.T) {
	session, _, _ := tmuxExhaustSession(t)
	for i := 0; i < InboxCap; i++ {
		if err := Send(session, NewMessage("plan", "edit", "event", "filler", "x", "")); err != nil {
			t.Fatalf("filling edit's inbox: %v", err)
		}
	}
	NoteTmuxFailure(session, tmuxErr(filesFull))
	if ep := episodeFor(session, TmuxCeilingFiles); ep == nil || ep.Alerted {
		t.Fatalf("episode %+v — want it open and its alert undelivered", ep)
	}
	if countEvents(t, session, "tmux-alert-undelivered") != 1 || countEvents(t, session, "tmux-exhausted") != 1 {
		t.Fatal("want one tmux-exhausted and one tmux-alert-undelivered row")
	}
	if err := os.Truncate(InboxPath(session, "edit"), 0); err != nil {
		t.Fatal(err)
	}
	NoteTmuxFailure(session, tmuxErr(filesFull))
	NoteTmuxFailure(session, tmuxErr(filesFull))
	if n := InboxCount(session, "edit"); n != 1 {
		t.Errorf("%d alerts after the inbox drained and two more failures, want 1", n)
	}
	if ep := episodeFor(session, TmuxCeilingFiles); ep == nil || !ep.Alerted {
		t.Errorf("episode %+v — want its alert recorded delivered", ep)
	}
	if countEvents(t, session, "tmux-exhausted") != 1 {
		t.Error("the retry wrote another tmux-exhausted row")
	}
}

// statefulTmux puts on PATH a `tmux` that keeps sessions and windows in a
// state dir: new-window adds one, kill-window and kill-session remove them,
// list-windows and list-sessions read them. split-window fails with the
// exhaustion text unless FAKE_SPLIT_OK is set; kills fail when FAKE_KILL_FAIL
// is set. Everything else succeeds silently. Seeds session s with window
// edit. Returns windows(), listing "session:window" lines, and seed(), which
// replaces them.
func statefulTmux(t *testing.T) (windows func() []string, seed func(lines ...string)) {
	t.Helper()
	dir, state := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
S="` + state + `"
cmd=$1; shift
tgt=""; name=""
while [ $# -gt 0 ]; do
  case "$1" in -t) tgt=$2; shift ;; -n|-s) name=$2; shift ;; esac
  shift
done
sess=${tgt%%:*}
case "$cmd" in
  new-window) echo "$sess:$name" >>"$S/windows" ;;
  split-window) [ -n "$FAKE_SPLIT_OK" ] && { echo "%9"; exit 0; }; echo "` + filesFull + `" >&2; exit 1 ;;
  kill-window|kill-session)
    [ -n "$FAKE_KILL_FAIL" ] && { echo "kill refused" >&2; exit 1; }
    if [ "$cmd" = kill-window ]; then grep -vxF "$tgt" "$S/windows" >"$S/w"; else grep -v "^$tgt:" "$S/windows" >"$S/w"; fi
    mv "$S/w" "$S/windows" ;;
  list-windows) grep "^$sess:" "$S/windows" | cut -d: -f2- ;;
  list-sessions) cut -d: -f1 "$S/windows" | sort -u ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	seed = func(lines ...string) {
		if err := os.WriteFile(filepath.Join(state, "windows"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seed("s:edit")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/bin:/usr/bin")
	t.Setenv("FAKE_SPLIT_OK", "")
	t.Setenv("FAKE_KILL_FAIL", "")
	oldRun, oldQuiet, oldOut := tmuxRunner, tmuxQuietRunner, tmuxOutputRunner
	tmuxRunner, tmuxQuietRunner, tmuxOutputRunner = defaultTmuxRun, defaultTmuxRunQuiet, defaultTmuxOutput
	t.Cleanup(func() { tmuxRunner, tmuxQuietRunner, tmuxOutputRunner = oldRun, oldQuiet, oldOut })
	windows = func() []string {
		data, _ := os.ReadFile(filepath.Join(state, "windows"))
		return strings.Fields(string(data))
	}
	return windows, seed
}

// Review comment 4809001603: a hold window whose split fails is killed, so
// the retry's tmuxWindowExists check finds none and builds it again; a
// failed kill is reported. Negative control: a split that succeeds keeps it.
func TestModeCreateAgentRollsBackOnSplitFailure(t *testing.T) {
	tmuxExhaustSession(t)
	windows, _ := statefulTmux(t)
	agent := &ModeAgent{Mode: "auto", Role: "auto", HoldWindow: "auto-hold"}

	err := modeCreateAgent("s", agent)
	if err == nil || !strings.Contains(err.Error(), "Too many open files") {
		t.Fatalf("modeCreateAgent: %v — want the split's failure", err)
	}
	if tmuxWindowExists("s", "auto-hold") {
		t.Fatalf("the incomplete hold window survived (windows %v) — a retry would swap it in with no agent", windows())
	}

	t.Setenv("FAKE_KILL_FAIL", "1")
	if err := modeCreateAgent("s", agent); err == nil || !strings.Contains(err.Error(), "left in place") {
		t.Errorf("a failed rollback reported as %v — want the incomplete window named", err)
	}

	t.Setenv("FAKE_KILL_FAIL", "")
	t.Setenv("FAKE_SPLIT_OK", "1")
	if err := modeCreateAgent("s", &ModeAgent{Mode: "research", Role: "research", HoldWindow: "research-hold"}); err != nil {
		t.Fatalf("control: modeCreateAgent with a working split: %v", err)
	}
	if !tmuxWindowExists("s", "research-hold") {
		t.Error("control: a completed hold window was removed")
	}
}

// Review comment 4809001575: a session whose first window cannot be built is
// killed, so a retry finds no session and launches anew rather than
// attaching to one with no edit agent. Negative control: a first window that
// builds leaves the session in place.
func TestBuildFirstWindowRollsBackTheSession(t *testing.T) {
	tmuxExhaustSession(t)
	windows, seed := statefulTmux(t)
	cfg := &LauncherConfig{}

	err := buildFirstWindow(cfg, "s", "edit", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "Too many open files") {
		t.Fatalf("buildFirstWindow: %v — want the split's failure", err)
	}
	if got := windows(); len(got) != 0 {
		t.Fatalf("session s survived its failed first window: %v", got)
	}
	if countEvents(t, "s", "session-rolled-back") != 1 {
		t.Error("no session-rolled-back row")
	}

	seed("s:edit")
	t.Setenv("FAKE_KILL_FAIL", "1")
	if err := buildFirstWindow(cfg, "s", "edit", t.TempDir()); err == nil || !strings.Contains(err.Error(), "left incomplete") {
		t.Errorf("a failed rollback reported as %v — want the incomplete session named", err)
	}

	seed("s:edit")
	t.Setenv("FAKE_KILL_FAIL", "")
	t.Setenv("FAKE_SPLIT_OK", "1")
	if err := buildFirstWindow(cfg, "s", "edit", t.TempDir()); err != nil {
		t.Fatalf("control: buildFirstWindow with a working split: %v", err)
	}
	if got := windows(); len(got) != 1 || got[0] != "s:edit" {
		t.Errorf("control: a session whose first window built was changed: %v", got)
	}
}

// The daemon's watch: below the threshold nothing; at it one warning; an
// exhaustion inside the episode escalates once and a later warning does not
// demote it; the load falling back ends the episode; a new crossing is a new
// one.
func TestTmuxLoadWatchEpisode(t *testing.T) {
	session, load, _ := tmuxExhaustSession(t)
	base := time.Now().Unix() + 10
	var w TmuxLoadWatch
	w.Check(session, base)
	if len(ReadTmuxEpisodes(session)) != 0 || InboxCount(session, "edit") != 0 {
		t.Fatal("negative control: a server at 39% raised an episode")
	}

	load.Files = 230 // 89%
	w.Check(session, base+60)
	w.Check(session, base+120)
	if n := countEvents(t, session, "tmux-files-warning"); n != 1 || InboxCount(session, "edit") != 1 {
		t.Fatalf("%d warning rows, %d alerts across two checks past the threshold — want 1 and 1", n, InboxCount(session, "edit"))
	}
	ReportTmuxExhaustion(session, TmuxCeilingFiles, TmuxLevelExhausted, filesFull, base+130)
	w.Check(session, base+180)
	if ep := episodeFor(session, TmuxCeilingFiles); InboxCount(session, "edit") != 2 || ep == nil || ep.Level != TmuxLevelExhausted {
		t.Errorf("exhaustion then a warning: %d alerts, episode %+v — want one escalation, still exhausted", InboxCount(session, "edit"), ep)
	}

	load.Files = 120
	w.Check(session, base+240)
	if episodeFor(session, TmuxCeilingFiles) != nil || countEvents(t, session, "tmux-load-recovered") != 1 {
		t.Fatal("the load fell back to 46% and the episode did not end")
	}
	load.Files = 240
	w.Check(session, base+300)
	if n := countEvents(t, session, "tmux-files-warning"); n != 2 {
		t.Errorf("a new crossing after recovery wrote %d warning rows in all, want 2", n)
	}
}

// Review must-fix 2: the ceilings are independent. A pty exhaustion stays
// critical and deduplicated through high-descriptor checks and repeated pty
// failures, is not ended by descriptors falling, and ends only after its own
// quiet period.
func TestTmuxCeilingsIndependent(t *testing.T) {
	session, load, _ := tmuxExhaustSession(t)
	base := time.Now().Unix() + 10
	var w TmuxLoadWatch
	ReportTmuxExhaustion(session, TmuxCeilingPTY, TmuxLevelExhausted, ptyFull, base)
	load.Files = 240 // 93%
	for i := int64(1); i <= 4; i++ {
		w.Check(session, base+60*i)
		ReportTmuxExhaustion(session, TmuxCeilingPTY, TmuxLevelExhausted, ptyFull, base+60*i+1)
	}
	if n := countEvents(t, session, "tmux-exhausted"); n != 1 {
		t.Errorf("%d pty exhaustion rows across alternating checks and failures, want 1", n)
	}
	if n := countEvents(t, session, "tmux-files-warning"); n != 1 {
		t.Errorf("%d open-file warning rows, want 1", n)
	}
	if n := InboxCount(session, "edit"); n != 2 {
		t.Errorf("%d alerts, want 2: the pty exhaustion and the open-file warning, each once", n)
	}
	pty := episodeFor(session, TmuxCeilingPTY)
	if pty == nil || pty.Level != TmuxLevelExhausted {
		t.Fatalf("pty episode %+v — want it still exhausted beside the warning", pty)
	}
	f := checkTmuxServerLoad(&DiagnosticReport{TmuxServer: CollectTmuxServer(session)})
	if f == nil || f.Severity != "critical" || !strings.HasPrefix(f.Summary, "tmux is at or near the "+TmuxCeilingPTY) {
		t.Errorf("diagnose lost the critical pty cause: %+v", f)
	}

	load.Files = 100
	w.Check(session, base+300)
	if episodeFor(session, TmuxCeilingFiles) != nil {
		t.Error("the open-file warning outlived the load falling back")
	}
	if episodeFor(session, TmuxCeilingPTY) == nil {
		t.Fatal("falling descriptors ended the pty episode")
	}
	w.Check(session, pty.Last+tmuxEpisodeQuietSecs)
	if episodeFor(session, TmuxCeilingPTY) != nil {
		t.Error("the pty episode outlived its quiet period")
	}
}

// Review must-fix 1, the recovery side: a renewal made after the watch read
// the load is not ended on that stale reading.
func TestTmuxRenewalAfterReadingSurvives(t *testing.T) {
	session, _, _ := tmuxExhaustSession(t)
	now := time.Now().Unix()
	ReportTmuxExhaustion(session, TmuxCeilingFiles, TmuxLevelExhausted, filesFull, now-120)
	readTmuxLoadFn = func() (TmuxLoad, error) {
		NoteTmuxFailure(session, tmuxErr(filesFull)) // a spawn fails between the reading and the decision
		return TmuxLoad{PID: 1, Files: 10, Limit: 256}, nil
	}
	var w TmuxLoadWatch
	w.Check(session, now)
	if episodeFor(session, TmuxCeilingFiles) == nil {
		t.Fatal("an episode renewed after the reading was ended on it")
	}
	readTmuxLoadFn = func() (TmuxLoad, error) { return TmuxLoad{PID: 1, Files: 10, Limit: 256}, nil }
	w.Check(session, time.Now().Unix()+1)
	if episodeFor(session, TmuxCeilingFiles) != nil {
		t.Error("control: the next low reading did not end it")
	}
}

// Review must-fix 1, the opening side, across processes: copies of this test
// binary report the same exhaustion at once; exactly one opens the episode.
func TestTmuxEpisodeConcurrentProcesses(t *testing.T) {
	session, _, _ := tmuxExhaustSession(t)
	gate := filepath.Join(t.TempDir(), "go")
	const procs = 8
	var cmds []*exec.Cmd
	for i := 0; i < procs; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTmuxEpisodeHelperProcess$")
		cmd.Env = append(os.Environ(), "MUXCODE_TMUX_EPISODE_HELPER=1", BusDirBaseEnv+"="+BusDirBase(),
			"MUXCODE_TMUX_EPISODE_GATE="+gate, "MUXCODE_TMUX_EPISODE_LOGDIR="+LifecycleLogDir())
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	time.Sleep(200 * time.Millisecond)
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper process: %v", err)
		}
	}
	if n := countEvents(t, session, "tmux-exhausted"); n != 1 {
		t.Errorf("%d processes reporting at once wrote %d tmux-exhausted rows, want 1", procs, n)
	}
	if ep := episodeFor(session, TmuxCeilingFiles); ep == nil || ep.Level != TmuxLevelExhausted {
		t.Errorf("episode after the race: %+v", ep)
	}
}

// TestTmuxEpisodeHelperProcess is one reporter for the concurrent-process
// test; it does nothing when run on its own. TestMain points each process at
// its own lifecycle log, so the parent's is handed over explicitly.
func TestTmuxEpisodeHelperProcess(t *testing.T) {
	if os.Getenv("MUXCODE_TMUX_EPISODE_HELPER") == "" {
		t.Skip("helper process for TestTmuxEpisodeConcurrentProcesses")
	}
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", os.Getenv("MUXCODE_TMUX_EPISODE_LOGDIR"))
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if _, err := os.Stat(os.Getenv("MUXCODE_TMUX_EPISODE_GATE")); err == nil {
			break
		}
	}
	NoteTmuxFailure(exhaustSession, tmuxErr(filesFull))
}

// The threshold comes from the environment, else the config file the daemon
// would read; an out-of-range value falls back to 85.
func TestTmuxFilesWarnPctResolution(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config")
	t.Setenv("MUXCODE_CONFIG", cfg)
	for _, c := range []struct {
		env, file string
		want      int
	}{
		{"", "", 85},
		{"", "MUXCODE_TMUX_FILES_WARN_PCT=60\n", 60},
		{"70", "MUXCODE_TMUX_FILES_WARN_PCT=60\n", 70},
		{"", "MUXCODE_TMUX_FILES_WARN_PCT=0\n", 85},
		{"150", "", 85},
	} {
		if err := os.WriteFile(cfg, []byte(c.file), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MUXCODE_TMUX_FILES_WARN_PCT", c.env)
		if got := TmuxFilesWarnPct(); got != c.want {
			t.Errorf("env %q, config %q: %d, want %d", c.env, c.file, got, c.want)
		}
	}
}

// An unreadable load is said once per stretch, not every pass.
func TestTmuxLoadWatchUnreadable(t *testing.T) {
	session, _, loadErr := tmuxExhaustSession(t)
	base := time.Now().Unix() + 10
	var w TmuxLoadWatch
	*loadErr = errors.New("lsof: not found")
	w.Check(session, base)
	w.Check(session, base+60)
	if n := countEvents(t, session, "tmux-load-unreadable"); n != 1 {
		t.Errorf("%d unreadable rows across two passes, want 1", n)
	}
	*loadErr = nil
	w.Check(session, base+120)
	*loadErr = errors.New("server pid: no server running")
	w.Check(session, base+180)
	if n := countEvents(t, session, "tmux-load-unreadable"); n != 2 {
		t.Errorf("unreadable again after reading: %d rows, want 2", n)
	}
}

// A spawn whose start fails on either ceiling names it in its error and its
// spawn-start-failed row, with tmux's own text kept.
func TestAbortSpawnStartNamesExhaustion(t *testing.T) {
	oldKill := spawnKillWindowFn
	spawnKillWindowFn = func(string, string) error { return nil }
	t.Cleanup(func() { spawnKillWindowFn = oldKill })
	for _, c := range []struct{ ceiling, stderr, text string }{
		{TmuxCeilingFiles, filesFull, "Too many open files"},
		{TmuxCeilingPTY, ptyFull, "Device not configured"},
	} {
		t.Run(c.text, func(t *testing.T) {
			session, _, _ := tmuxExhaustSession(t)
			cause := errors.Join(errors.New("splitting window"), tmuxErr(c.stderr))
			err := abortSpawnStart(session, SpawnEntry{ID: "s1", SpawnRole: "spawn-s1", Window: "spawn-s1"}, cause)
			if !strings.Contains(err.Error(), c.ceiling+" reached") || !strings.Contains(err.Error(), c.text) {
				t.Errorf("start error %v does not name the ceiling and keep tmux's text", err)
			}
			entries, _ := ReadLifecycleLog(session)
			var row string
			for _, e := range entries {
				if e.Event == "spawn-start-failed" {
					row = e.Detail
				}
			}
			if !strings.Contains(row, c.ceiling+" reached") || !strings.Contains(row, c.text) {
				t.Errorf("spawn-start-failed row %q does not name the cause", row)
			}
		})
	}
}

// Diagnose reports an open episode and a load past the threshold; a server
// below it with no episode is no finding.
func TestCheckTmuxServerLoad(t *testing.T) {
	below := &DiagnosticReport{TmuxServer: TmuxServerEvidence{WarnPct: 85, Load: &TmuxLoad{PID: 1, Files: 100, Limit: 256}}}
	if f := checkTmuxServerLoad(below); f != nil {
		t.Errorf("negative control: a finding below the threshold: %+v", f)
	}
	near := &DiagnosticReport{TmuxServer: TmuxServerEvidence{WarnPct: 85, Load: &TmuxLoad{PID: 1, Files: 240, Limit: 256}}}
	if f := checkTmuxServerLoad(near); f == nil || f.Severity != "warning" || !strings.Contains(strings.Join(f.Evidence, " "), "240 of 256") {
		t.Errorf("near the limit: %+v", f)
	}
	exhausted := &DiagnosticReport{TmuxServer: TmuxServerEvidence{WarnPct: 85, Unreadable: "lsof: not found",
		Episodes: []TmuxEpisode{{Ceiling: TmuxCeilingPTY, Level: TmuxLevelExhausted, Since: 1, Last: 2, Detail: "Device not configured"}}}}
	f := checkTmuxServerLoad(exhausted)
	if f == nil || f.Severity != "critical" || !strings.Contains(f.Summary, TmuxCeilingPTY) || len(f.Remediation) != 2 {
		t.Errorf("open pty episode: %+v", f)
	}
}

// session status flags a server past the threshold and each open episode; a
// server below it with none gets the load line alone.
func TestFormatTmuxServerStatus(t *testing.T) {
	session, load, _ := tmuxExhaustSession(t)
	if out := FormatTmuxServerStatus(session); !strings.Contains(out, "100 of 256 open files") || strings.Contains(out, "warning") || strings.Contains(out, "exhausted") {
		t.Errorf("below the threshold: %q", out)
	}
	load.Files = 240
	if out := FormatTmuxServerStatus(session); !strings.Contains(out, "tmux warning: near the "+TmuxCeilingFiles) {
		t.Errorf("past the threshold, no warning line: %q", out)
	}
	load.Files = 100
	NoteTmuxFailure(session, tmuxErr(ptyFull))
	if out := FormatTmuxServerStatus(session); !strings.Contains(out, "tmux exhausted: "+TmuxCeilingPTY) || !strings.Contains(out, "kern.tty.ptmx_max") {
		t.Errorf("open pty episode: %q", out)
	}
}

func TestCountLsofDescriptors(t *testing.T) {
	out := "p3817\nfcwd\nftxt\nf0\nf1\nf2\nf12\nfmem\n"
	if n := countLsofDescriptors(out); n != 4 {
		t.Errorf("counted %d, want 4 numbered descriptors", n)
	}
}

// The probe gives up on a server that does not answer rather than hang the
// daemon's pass on it.
func TestTmuxProbeTimesOut(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep")
	}
	if testing.Short() {
		t.Skip("waits the probe timeout")
	}
	_, err := tmuxProbe("sleep", "10")
	if err == nil || !strings.Contains(err.Error(), "no answer in") {
		t.Errorf("a hanging probe returned %v", err)
	}
}
