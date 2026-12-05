package bus

import (
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const killResumeID = "3b0c7a52-6f1e-4d8a-9c21-7e5f40a1b2c3"

// A pane's shell (100) runs the agent (200, resumed); another agent's claude
// (900) runs under pid 1.
const paneTreePS = "100 1 -bash\n" +
	"200 100 claude --dangerously-skip-permissions --resume " + killResumeID + "\n" +
	"201 200 bash -c source /h/.claude/shell-snapshots/snapshot-bash-x.sh eval 'muxcode inbox --poll --loop'\n" +
	"900 1 claude --agent other\n"

func TestAgentProcessUnder_ProvesTheAgentUnderThePane(t *testing.T) {
	p, err := agentProcessUnder(paneTreePS, 100, "claude")
	if err != nil {
		t.Fatalf("agentProcessUnder: %v", err)
	}
	if p.PID != 200 || p.PanePID != 100 || p.ResumeID != killResumeID {
		t.Errorf("got %+v, want pid 200 under pane 100 resuming %s", p, killResumeID)
	}
}

// Negative control: a claude elsewhere on the machine is never the pane's
// agent, so a pane without one proves nothing.
func TestAgentProcessUnder_IgnoresAClaudeOutsideThePane(t *testing.T) {
	ps := "100 1 -bash\n900 1 claude --agent other\n"
	if p, err := agentProcessUnder(ps, 100, "claude"); err == nil {
		t.Fatalf("proved %+v under a pane with no claude", p)
	}
}

func TestAgentProcessUnder_RefusesThePanesOwnProcess(t *testing.T) {
	ps := "100 1 claude --agent x\n"
	_, err := agentProcessUnder(ps, 100, "claude")
	if err == nil || !strings.Contains(err.Error(), "close the pane") {
		t.Fatalf("err = %v, want the pane's-own-process refusal", err)
	}
}

func TestArgvResumeID_OnlyAValidSessionID(t *testing.T) {
	for argv, want := range map[string]string{
		"claude --resume " + killResumeID: killResumeID,
		"claude -r " + killResumeID:       killResumeID,
		"claude --resume":                 "",
		"claude --resume not-a-session":   "",
		"claude --agent x":                "",
	} {
		if got := argvResumeID(strings.Fields(argv)); got != want {
			t.Errorf("argvResumeID(%q) = %q, want %q", argv, got, want)
		}
	}
}

// killSeams replaces the signal road: aliveAfter says whether the process is
// still alive after the signals sent so far; ps is what the table shows.
func killSeams(t *testing.T, ps string, aliveAfter func(sent []syscall.Signal) bool) *[]syscall.Signal {
	t.Helper()
	sent := &[]syscall.Signal{}
	origSignal, origAlive, origPS := killSignal, killAlive, killPS
	origTerm, origKill, origPoll := killTermWait, killKillWait, killPoll
	t.Cleanup(func() {
		killSignal, killAlive, killPS = origSignal, origAlive, origPS
		killTermWait, killKillWait, killPoll = origTerm, origKill, origPoll
	})
	killTermWait, killKillWait, killPoll = 30*time.Millisecond, 30*time.Millisecond, 5*time.Millisecond
	killSignal = func(pid int, sig syscall.Signal) error {
		*sent = append(*sent, sig)
		return nil
	}
	killAlive = func(int) bool { return aliveAfter(*sent) }
	killPS = func() (string, error) { return ps, nil }
	return sent
}

func killTarget(t *testing.T) AgentProcess {
	t.Helper()
	p, err := agentProcessUnder(paneTreePS, 100, "claude")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTerminateAgent_TermIsEnough(t *testing.T) {
	sent := killSeams(t, paneTreePS, func(sent []syscall.Signal) bool { return len(sent) == 0 })
	sig, err := terminateAgent(killTarget(t))
	if err != nil || sig != "SIGTERM" || !slices.Equal(*sent, []syscall.Signal{syscall.SIGTERM}) {
		t.Fatalf("sig %q err %v sent %v, want SIGTERM only", sig, err, *sent)
	}
}

func TestTerminateAgent_EscalatesToKill(t *testing.T) {
	sent := killSeams(t, paneTreePS, func(sent []syscall.Signal) bool { return !slices.Contains(sent, syscall.SIGKILL) })
	sig, err := terminateAgent(killTarget(t))
	if err != nil || sig != "SIGKILL" || !slices.Equal(*sent, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
		t.Fatalf("sig %q err %v sent %v, want SIGTERM then SIGKILL", sig, err, *sent)
	}
}

// A pid that outlives SIGTERM but now names another process was reused: it
// is not the agent, and gets no SIGKILL.
func TestTerminateAgent_NoKillForAReusedPid(t *testing.T) {
	reused := strings.Replace(paneTreePS, "200 100 claude --dangerously-skip-permissions", "200 1 /usr/bin/vim", 1)
	sent := killSeams(t, reused, func([]syscall.Signal) bool { return true })
	if _, err := terminateAgent(killTarget(t)); err != nil {
		t.Fatalf("terminateAgent: %v", err)
	}
	if slices.Contains(*sent, syscall.SIGKILL) {
		t.Errorf("sent %v — a reused pid must never get SIGKILL", *sent)
	}
}

func TestTerminateAgent_ReportsAProcessSurvivingKill(t *testing.T) {
	killSeams(t, paneTreePS, func([]syscall.Signal) bool { return true })
	if _, err := terminateAgent(killTarget(t)); err == nil {
		t.Fatal("a process alive after SIGKILL must be an error")
	}
}

// killFixture stubs every read KillAgent makes; relaunches records each
// relaunch's mode and argv id.
type killFixture struct {
	session   string
	working   bool
	sent      *[]syscall.Signal
	relaunchs []string
}

func newKillFixture(t *testing.T) *killFixture {
	t.Helper()
	f := &killFixture{session: "kill-agent"}
	injectionTestSession(t, f.session)
	t.Setenv(RoleCLIEnvVar("build"), "claude")
	f.sent = killSeams(t, paneTreePS, func(sent []syscall.Signal) bool { return len(sent) == 0 })
	origWin, origPane, origWorking, origRelaunch := killWindows, killPanePID, killWorking, killRelaunch
	origOut, origRun := tmuxOutputRunner, tmuxRunner
	t.Cleanup(func() {
		killWindows, killPanePID, killWorking, killRelaunch = origWin, origPane, origWorking, origRelaunch
		tmuxOutputRunner, tmuxRunner = origOut, origRun
	})
	tmuxOutputRunner = func(...string) (string, error) { return "", errors.New("no tmux in this test") }
	tmuxRunner = func(...string) error { return errors.New("no tmux in this test") }
	killWindows = func(string) ([]string, error) { return []string{"edit", "build"}, nil }
	killPanePID = func(string) (int, error) { return 100, nil }
	killWorking = func(string, string) bool { return f.working }
	killRelaunch = func(session, role, target, source, actor string, reason LaunchReason, mode relaunchMode, heartbeat func(), argvID string) (string, error) {
		if !IsReloading(session, role) {
			t.Error("the relaunch must run under the role's reload marker")
		}
		f.relaunchs = append(f.relaunchs, role+" "+argvID)
		return argvID, nil
	}
	return f
}

func (f *killFixture) rows(t *testing.T, event string) []LifecycleEntry {
	t.Helper()
	rows, _ := FilterLifecycleLog(f.session, LifecycleFilterOpts{Event: event})
	return rows
}

func TestKillAgent_KillsAndRelaunchesResumeFirst(t *testing.T) {
	f := newKillFixture(t)
	p, err := KillAgent(f.session, "build", KillOptions{Source: "manual", Actor: "user"})
	if err != nil {
		t.Fatalf("KillAgent: %v", err)
	}
	if p.PID != 200 || !slices.Equal(*f.sent, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("killed %+v with %v, want pid 200 by SIGTERM", p, *f.sent)
	}
	if !slices.Equal(f.relaunchs, []string{"build " + killResumeID}) {
		t.Errorf("relaunches = %v, want build resuming the argv id", f.relaunchs)
	}
	for _, event := range []string{"agent-kill", "agent-killed"} {
		if rows := f.rows(t, event); len(rows) != 1 || !strings.Contains(rows[0].Detail, "pid 200") || !strings.Contains(rows[0].Detail, "(by user)") {
			t.Errorf("%s rows = %+v, want one naming pid 200 and the actor", event, rows)
		}
	}
	if IsReloading(f.session, "build") {
		t.Error("the reload marker must be released after the kill")
	}
}

// The working-pane refusal and its opposite: --force kills a pane showing a
// live turn.
func TestKillAgent_WorkingPaneNeedsForce(t *testing.T) {
	f := newKillFixture(t)
	f.working = true
	_, err := KillAgent(f.session, "build", KillOptions{Source: "manual"})
	if !errors.Is(err, ErrKillRefused) || len(*f.sent) != 0 || len(f.relaunchs) != 0 {
		t.Fatalf("err %v sent %v relaunches %v — a working pane without --force must be refused untouched", err, *f.sent, f.relaunchs)
	}
	if _, err := KillAgent(f.session, "build", KillOptions{Source: "manual", Force: true}); err != nil {
		t.Fatalf("--force over a working pane: %v", err)
	}
	if len(*f.sent) == 0 || len(f.relaunchs) != 1 {
		t.Errorf("sent %v relaunches %v — --force must kill and relaunch", *f.sent, f.relaunchs)
	}
}

func TestKillAgent_RefusesWhatItCannotProve(t *testing.T) {
	cases := map[string]func(f *killFixture){
		"unknown role": func(*killFixture) {},
		"no window":    func(*killFixture) { killWindows = func(string) ([]string, error) { return []string{"edit"}, nil } },
		"no agent process under the pane": func(*killFixture) {
			killPS = func() (string, error) { return "100 1 -bash\n900 1 claude\n", nil }
		},
		"reload in progress": func(f *killFixture) {
			if _, err := acquireReloadMarker(f.session, "build"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newKillFixture(t)
			setup(f)
			role := "build"
			if name == "unknown role" {
				role = "nonsuch"
			}
			_, err := KillAgent(f.session, role, KillOptions{Source: "manual"})
			if !errors.Is(err, ErrKillRefused) {
				t.Fatalf("err = %v, want ErrKillRefused", err)
			}
			if len(*f.sent) != 0 || len(f.relaunchs) != 0 || len(f.rows(t, "agent-kill")) != 0 {
				t.Errorf("a refusal sent %v, relaunched %v — it must touch nothing", *f.sent, f.relaunchs)
			}
		})
	}
}

// A frozen TUI's last frame is often a spinner: only a spinner that moves
// between two reads is a live turn. Controls: a moving spinner is, and a pane
// with no spinner is not.
func TestAgentTurnProgressing_OnlyAMovingSpinner(t *testing.T) {
	session := "kill-progressing"
	injectionTestSession(t, session)
	t.Setenv(RoleCLIEnvVar("build"), "claude")
	origOut, origSettle := tmuxOutputRunner, killSettle
	t.Cleanup(func() { tmuxOutputRunner, killSettle = origOut, origSettle })
	killSettle = time.Millisecond
	for name, c := range map[string]struct {
		frames []string
		want   bool
	}{
		"frozen spinner":          {[]string{"✻ Working… (12s · esc to interrupt)", "✻ Working… (12s · esc to interrupt)"}, false},
		"control: moving spinner": {[]string{"✻ Working… (12s · esc to interrupt)", "✻ Working… (14s · esc to interrupt)"}, true},
		"control: no spinner":     {[]string{"❯ ", "❯ x"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			tmuxOutputRunner = func(args ...string) (string, error) {
				if len(args) == 0 || args[0] != "capture-pane" {
					return "", errors.New("no tmux in this test")
				}
				frame := c.frames[min(reads, len(c.frames)-1)]
				reads++
				return "⏺ Bash(gh pr checks 294 --watch)\n" + frame + "\n", nil
			}
			if got := agentTurnProgressing(session, "build"); got != c.want {
				t.Errorf("progressing = %v, want %v", got, c.want)
			}
		})
	}
}

// The argv fallback: a pane with no exit banner resumes the session the
// killed process was launched with. Negative control: no argv id, fresh.
func TestScrapeAndRelaunch_ArgvIDWhenThePaneHasNoBanner(t *testing.T) {
	for name, c := range map[string]struct{ argvID, want string }{
		"argv id":             {killResumeID, "muxcode agent launch build --reason restart --resume " + killResumeID},
		"control: no argv id": {"", "muxcode agent launch build --reason restart"},
	} {
		t.Run(name, func(t *testing.T) {
			session := "kill-argv-resume"
			injectionTestSession(t, session)
			t.Setenv(RoleCLIEnvVar("build"), "claude")
			s := stubRelaunch(t, "user@host muxcode $ ", nil)
			if _, err := scrapeAndRelaunch(session, "build", PaneTarget(session, "build"), "daemon", "", LaunchReasonRestart, relaunchResume, nil, c.argvID); err != nil {
				t.Fatalf("scrapeAndRelaunch: %v", err)
			}
			if got := launchTyped(s.log); got != c.want {
				t.Errorf("launch = %q, want %q", got, c.want)
			}
			rows, _ := FilterLifecycleLog(session, LifecycleFilterOpts{Event: "agent-resume"})
			if hasArgv := len(rows) == 1 && strings.Contains(rows[0].Detail, "source="+ResumeSourceArgv); hasArgv != (c.argvID != "") {
				t.Errorf("agent-resume rows %+v", rows)
			}
		})
	}
}
