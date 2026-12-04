package bus

import (
	"os"
	"strings"
	"testing"
)

// noRunSession holds no graph run and no active spec.
const noRunSession = "mux251-no-run"

// branchRepo is a scratch repo checked out on branch with one commit, pinned
// as the session repo dir.
func branchRepo(t *testing.T, branch string) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, nil, "init", "-b", branch)
	runTestGit(t, dir, nil, "commit", "--allow-empty", "-m", "seed")
	t.Setenv("MUXCODE_SESSION_REPO_DIR", dir)
	return dir
}

// MUX-251: one rule for both senders — a tracked branch is named, an ignored
// branch or an unresolvable repo dir asks for nothing.
func TestBranchTimeInstruction(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	t.Run("tracked branch named", func(t *testing.T) {
		got := BranchTimeInstruction(noRunSession, branchRepo(t, "MUX-251-x"))
		if !strings.Contains(got, "record active time for branch MUX-251-x") || !strings.Contains(got, "## Time Tracking") {
			t.Errorf("instruction %q does not name the branch", got)
		}
	})
	t.Run("ignored branch omitted", func(t *testing.T) {
		if got := BranchTimeInstruction(noRunSession, branchRepo(t, "main")); got != "" {
			t.Errorf("ignored branch got %q", got)
		}
	})
	t.Run("unresolvable repo dir omitted", func(t *testing.T) {
		cwd := branchRepo(t, "MUX-251-cwd")
		orig, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(cwd); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(orig) })
		if got := BranchTimeInstruction(noRunSession, cwd); !strings.Contains(got, "MUX-251-cwd") {
			t.Fatalf("precondition: the working directory's tracked branch is not named: %q", got)
		}
		if got := BranchTimeInstruction(noRunSession, ""); got != "" {
			t.Errorf("empty repo dir got %q — it would name the caller's own branch", got)
		}
	})
}

// A graph verify-spec dispatch carries the instruction on a tracked branch and
// not on an ignored one; a send of any other action never does.
func TestGraphSendMessage_VerifySpecCarriesBranchTime(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	g, err := ParseGraph([]byte(`{"name":"v","start":"update-spec","nodes":[
		{"id":"update-spec","type":"send","role":"plan","action":"verify-spec","message":"Verify the spec"},
		{"id":"docs","type":"send","role":"plan","action":"update-docs","message":"Update the docs"}],
		"edges":[{"from":"update-spec","to":"docs"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	run := createTestRun(t, g)
	const want = "record active time for branch MUX-251-x"

	branchRepo(t, "MUX-251-x")
	if m := graphSendMessage(runTestSession, run, g.node("update-spec")); !strings.Contains(m.Payload, want) {
		t.Errorf("verify-spec on a tracked branch: %q", m.Payload)
	}
	if m := graphSendMessage(runTestSession, run, g.node("docs")); strings.Contains(m.Payload, "record active time") {
		t.Errorf("update-docs carried the time request: %q", m.Payload)
	}

	branchRepo(t, "main")
	if m := graphSendMessage(runTestSession, run, g.node("update-spec")); strings.Contains(m.Payload, "record active time") {
		t.Errorf("verify-spec on an ignored branch: %q", m.Payload)
	}
}

// MUX-251 Phase 4: the close-spec nodes of both builtins that close a spec
// carry the time request on a tracked branch and omit it on an ignored one.
func TestGraphSendMessage_BuiltinCloseSpecCarriesBranchTime(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	run := createTestRun(t, &Graph{Name: "c", Start: "a", Nodes: []Node{{ID: "a", Type: NodeSend, Role: "plan", Action: "update-docs", Message: "a"}}})
	for _, name := range []string{"50-spec-to-pr", "55-defect-backlog-loop"} {
		t.Run(name, func(t *testing.T) {
			g, err := ParseGraph([]byte(builtinGraphJSON[name]))
			if err != nil {
				t.Fatal(err)
			}
			n := g.node("close-spec")
			if n == nil || n.Action != "close-spec" {
				t.Fatalf("%s has no close-spec node", name)
			}
			branchRepo(t, "MUX-251-close")
			if m := graphSendMessage(runTestSession, run, n); !strings.Contains(m.Payload, "record active time for branch MUX-251-close") {
				t.Errorf("close-spec on a tracked branch does not name it: %q", m.Payload)
			}
			branchRepo(t, "main")
			if m := graphSendMessage(runTestSession, run, n); strings.Contains(m.Payload, "record active time") {
				t.Errorf("close-spec on an ignored branch asked for time: %q", m.Payload)
			}
		})
	}
}

// A verify-spec or close-spec addressed to the hosted docs role reaches plan,
// so it carries the time request too.
func TestGraphSendMessage_DocsRoleCarriesBranchTime(t *testing.T) {
	t.Setenv("MUXCODE_BRANCH_TIME_IGNORE", "main")
	g, err := ParseGraph([]byte(`{"name":"d","start":"verify","nodes":[
		{"id":"verify","type":"send","role":"docs","action":"verify-spec","message":"Verify the spec"},
		{"id":"close","type":"send","role":"docs","action":"close-spec","message":"Close the spec"}],
		"edges":[{"from":"verify","to":"close"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	run := createTestRun(t, g)
	branchRepo(t, "MUX-251-docs")
	for _, id := range []string{"verify", "close"} {
		if m := graphSendMessage(runTestSession, run, g.node(id)); !strings.Contains(m.Payload, "record active time for branch MUX-251-docs") {
			t.Errorf("%s to docs does not name the branch: %q", id, m.Payload)
		}
	}
}
