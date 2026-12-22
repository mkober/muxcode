package bus

import (
	"errors"
	"strings"
	"testing"
)

func TestPaneShellIndicator(t *testing.T) {
	for content, want := range map[string]int{
		"⏺ Bash(gh pr checks 294 --watch)\n  1 shell still running\n": 1,
		"2 background shells running · ↓ to manage":                   2,
		"old: 3 shells still running\nnow: 1 shell still running":     1,
		"❯ \n? for shortcuts":                                         0,
		"0 shells still running":                                      0,
	} {
		n, ok := paneShellIndicator(content)
		if ok != (want > 0) || n != want {
			t.Errorf("paneShellIndicator(%q) = %d, %v — want %d", content, n, ok, want)
		}
	}
}

// MUX-241: the indicator is reconciled against the process tree, so a stale
// one is not read as a live hang — and a live one is not called stale.
func TestReconcileShellIndicator(t *testing.T) {
	listener := "pid 400: muxcode inbox --poll --loop"
	cases := []struct {
		shown         int
		live          []string
		err           error
		want, wantNot string
	}{
		{1, nil, nil, "the indicator is stale, not a live hang", ""},
		{2, []string{listener}, nil, "partly stale", ""},
		{1, []string{listener}, nil, listener, "stale"},
		{1, nil, errors.New("no claude process under pane pid 7"), "could not be read", "stale"},
	}
	for _, c := range cases {
		got := reconcileShellIndicator(c.shown, c.live, c.err)
		if !strings.Contains(got, c.want) || (c.wantNot != "" && strings.Contains(got, c.wantNot)) {
			t.Errorf("reconcile(%d, %v, %v) = %q — want %q, not %q", c.shown, c.live, c.err, got, c.want, c.wantNot)
		}
	}
}

// The last remedy for an active agent that will not drain names the kill road
// for Claude — not a send-keys restart a frozen pane ignores — and keeps
// reload for a provider that cannot be proved by its process.
func TestWedgedRemedy_NamesTheKillRoadForClaude(t *testing.T) {
	claude := &DiagnosticReport{Role: "commit", AgentState: AgentStateEvidence{Provider: "claude"}}
	if got := wedgedRemedy(claude); !strings.Contains(got, "muxcode kill commit") || strings.Contains(got, "muxcode resume") {
		t.Errorf("claude remedy = %q, want muxcode kill and no muxcode resume", got)
	}
	hosted := &DiagnosticReport{Role: "pr-read", AgentState: AgentStateEvidence{Provider: "claude"}}
	if got := wedgedRemedy(hosted); !strings.Contains(got, "muxcode kill commit") {
		t.Errorf("hosted remedy = %q, want its host killed", got)
	}
	codex := &DiagnosticReport{Role: "build", AgentState: AgentStateEvidence{Provider: "codex"}}
	if got := wedgedRemedy(codex); !strings.Contains(got, "muxcode reload build") || strings.Contains(got, "kill") {
		t.Errorf("codex remedy = %q, want reload", got)
	}
}

// MUX-270: diagnose agrees with the watchdog — an agent whose in-flight task
// waits on its own live background work is a long job, not a frozen agent,
// and is not steered to the kill road.
func TestWedgedRemedy_LiveWorkIsALongJob(t *testing.T) {
	waiting := &DiagnosticReport{Role: "run", AgentState: AgentStateEvidence{Provider: "claude"},
		InFlightTasks: []InFlightTaskEvidence{{ID: "T1", LiveWork: "shell pid 59959: bash scripts/test-x.sh"}}}
	got := wedgedRemedy(waiting)
	if !strings.Contains(got, "long job") || !strings.Contains(got, "shell pid 59959") || strings.Contains(got, "muxcode kill") {
		t.Errorf("live-work remedy = %q, want a long job naming the work and no kill", got)
	}
}
