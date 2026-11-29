package harness

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestAllowlistCommandShape pins MUX-197's allowlist table for the harness
// copy of the matcher, which shares no code with bus/tools.go: a compound line
// behind an allowed prefix — which the glob's `*` spans — is refused by the
// plain test (decision D2), while the plain neighbours, the negative controls,
// still pass.
func TestAllowlistCommandShape(t *testing.T) {
	gitStatus := []string{"Bash(git status*)"}
	issueList := []string{"Bash(gh issue list*)"}
	cases := []struct {
		patterns []string
		command  string
		want     bool
	}{
		{gitStatus, "git status; git push", false},
		{issueList, "gh issue list; gh pr merge 1", false},
		{gitStatus, "git status", true},
		{gitStatus, "git status --short", true},
		{issueList, "gh issue list --state open", true},
	}
	for _, c := range cases {
		if got := IsToolAllowed("bash", c.command, c.patterns); got != c.want {
			t.Errorf("IsToolAllowed(%q) with %v = %v, want %v", c.command, c.patterns, got, c.want)
		}
	}
}

// plainTablePath is the bus module's table: the two copies of the plain test
// are held to one file, so they cannot drift.
const plainTablePath = "../../muxcode/bus/testdata/plain-commands.txt"

// TestPlainCommandTable holds this module's plainRest, and the allowlist built
// on it, to the table bus's copy is held to: under Bash(*), a line passes
// exactly when it is plain.
func TestPlainCommandTable(t *testing.T) {
	raw, err := os.ReadFile(plainTablePath)
	if err != nil {
		t.Fatalf("plain-command table: %v", err)
	}
	rows := 0
	for n, row := range strings.Split(string(raw), "\n") {
		if row == "" || strings.HasPrefix(row, "#") {
			continue
		}
		verdict, quoted, ok := strings.Cut(row, "\t")
		line, err := strconv.Unquote(quoted)
		if !ok || err != nil || (verdict != "plain" && verdict != "refused") {
			t.Fatalf("%s:%d: malformed row %q", plainTablePath, n+1, row)
		}
		rows++
		want := verdict == "plain"
		if _, got := plainRest(line); got != want {
			t.Errorf("plainRest(%q) = %v, want %v", line, got, want)
		}
		if got := IsToolAllowed("bash", line, []string{"Bash(*)"}); got != want {
			t.Errorf("IsToolAllowed(%q) under Bash(*) = %v, want %v", line, got, want)
		}
	}
	if rows < 20 {
		t.Fatalf("%s holds %d rows — the table was truncated", plainTablePath, rows)
	}
}

// TestBashRefusalNamesPlainForm pins the refused call's tool result: it keeps
// the text the trace classifies on, says the line is not plain, and names the
// plain form. A plain line refused only by its pattern gets the bare refusal,
// the negative control.
func TestBashRefusalNamesPlainForm(t *testing.T) {
	got := bashRefusal("./build.sh 2>&1")
	if !strings.Contains(got, "not allowed by tool profile") || !strings.Contains(got, "not a plain command") || !strings.Contains(got, "Run `./build.sh` instead") {
		t.Errorf("redirect refusal: %q", got)
	}
	if got := bashRefusal(`muxcode graph create --json '{"message":"${intent}"}'`); !strings.Contains(got, "as `\\u0024`") {
		t.Errorf("a graph create refused for its $ should name the \\u0024 spelling, got %q", got)
	}
	if got := bashRefusal("rm -rf /"); got != "Error: command not allowed by tool profile: rm -rf /" {
		t.Errorf("plain line refused by its pattern should get the bare refusal, got %q", got)
	}
	e := NewExecutor([]string{"Bash(./build.sh*)"})
	if out := e.executeBash(context.Background(), json.RawMessage(`{"command":"./build.sh 2>&1"}`)); out != bashRefusal("./build.sh 2>&1") {
		t.Errorf("executor result = %q, want the plain-form refusal", out)
	}
	if classifyToolOutcome(bashRefusal("git status; git push")) != TraceOutcomeRejectedProfile {
		t.Error("a not-plain refusal must still be traced as a profile rejection")
	}
}

// placeholder is the angle-bracket text a model replaces (`<run-id>`), which
// is not a redirect.
var placeholder = regexp.MustCompile(`<[^<>]*>`)

func plainAfterPlaceholders(line string) bool {
	_, ok := plainRest(placeholder.ReplaceAllString(line, "X"))
	return ok
}

// TestPromptCommandsArePlain is the D2 negative control for the prompt
// builder: every line inside a code block of LocalLLMInstructions and
// RoleExamples — the commands a local agent is shown — passes the plain test,
// so the plain-only allowlist refuses nothing the harness tells it to run.
func TestPromptCommandsArePlain(t *testing.T) {
	blocks := 0
	for _, role := range []string{"commit", "build", "test", "review", "deploy", "plan"} {
		text := LocalLLMInstructions(role) + "\n" + RoleExamples(role)
		inBlock := false
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "```") {
				inBlock = !inBlock
				if inBlock {
					blocks++
				}
				continue
			}
			if inBlock && strings.TrimSpace(line) != "" && !plainAfterPlaceholders(line) {
				t.Errorf("%s prompt tells a local agent to run %q, which the plain-only allowlist refuses", role, line)
			}
		}
	}
	if blocks < 10 {
		t.Fatalf("found %d code blocks — the scan stopped matching the prompt builder", blocks)
	}
}

// definitionCommands are the Bash lines agents/harness/ tells a local agent to
// run, read on 2026-11-28 (MUX-197 Phase 1's inventory, after Phase 2's
// rewrites). Lines naming commands the agent must NOT run are not listed.
var definitionCommands = map[string][]string{
	"autonomous-agent.md": {
		"muxcode inbox",
		`muxcode atlassian jira search "assignee = currentUser() AND status = 'To Do' ORDER BY priority DESC"`,
		"muxcode atlassian jira read {KEY}",
		"muxcode memory context",
		`muxcode send commit commit "Create and checkout branch feature/{KEY}-{slug}" --force --wait`,
		"muxcode atlassian jira transitions {KEY}",
		`muxcode send commit commit "Stage, commit, push" --force --wait`,
		`muxcode send commit commit "Create PR titled 'Requirements: {KEY} {summary}'" --force --wait`,
		`muxcode send commit pr-read "Read PR on current branch and report status" --wait`,
		`muxcode send build build "Run ./build.sh and report results" --wait`,
		`muxcode send test test "Run tests and report results" --wait`,
		`muxcode send review review "Review changes" --wait`,
		`muxcode send commit commit "Create PR titled '{KEY} {summary}'" --force --wait`,
		`muxcode memory write "agent" "Completed {KEY}"`,
	},
	"code-builder.md":  {"./build.sh", "make", "go build ./...", "npm run build"},
	"test-runner.md":   {"./test.sh", "go test -v ./...", "npm test", "make test", "cd tools/foo && go test ./..."},
	"code-reviewer.md": {"git diff", "git diff --cached", "git diff main...HEAD"},
	"planner.md": {
		`muxcode send edit implement "Implement phase N of <spec>: <brief scope>. See docs/requirements/drafts/<file>.md"`,
		"git diff", "git log",
		`muxcode send <from> <action> "Updated <file>: <what changed>" --type response --reply-to <id>`,
	},
	"prompt-agent.md": {
		"muxcode graph list", "muxcode graph run <name> [intent...]", "muxcode graph status [run-id]",
		"muxcode graph approve <run-id> <node-id>", "muxcode graph retry <run-id> --from <node>",
		"muxcode graph cancel <run-id>", "muxcode graph export <name>",
		"muxcode graph create --json '<json>' [--scope user]", "muxcode spec show",
		`muxcode graph create --json '{"name":"x","description":"d","start":"a","nodes":[{"id":"a","type":"send","role":"build","action":"build","message":"` + "\\u0024" + `{intent}"}]}'`,
	},
}

// TestDefinitionCommandsArePlain is the D2 negative control for the local
// agent definitions: each listed line is still in its file — so the list
// cannot go stale silently — and passes the plain test.
func TestDefinitionCommandsArePlain(t *testing.T) {
	for file, lines := range definitionCommands {
		raw, err := os.ReadFile("../../../agents/harness/" + file)
		if err != nil {
			t.Fatalf("agents/harness/%s: %v", file, err)
		}
		for _, line := range lines {
			if !strings.Contains(string(raw), line) {
				t.Errorf("agents/harness/%s no longer holds %q — update definitionCommands", file, line)
			}
			if !plainAfterPlaceholders(line) {
				t.Errorf("agents/harness/%s tells a local agent to run %q, which the plain-only allowlist refuses", file, line)
			}
		}
	}
}
