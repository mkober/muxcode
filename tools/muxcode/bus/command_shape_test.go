package bus

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// guardShapeGaps are MUX-197's accepted delegation-guard gaps (decision D1):
// each runs a command the role must delegate, and the prefix matcher does not
// match it. The guard is a delegation nudge; the bus authority checks
// (CheckCommitAuthority, CheckAtlassianAuthority, gate authority) are the
// boundary. planOnly marks a shape edit's blanket `git ` rule still catches.
var guardShapeGaps = []struct {
	class, command string
	planOnly       bool
}{
	{"wrapper", "env gh pr merge 1", false},
	{"wrapper", "command gh pr merge 1", false},
	{"wrapper", "timeout 30 gh pr merge 1", false},
	{"wrapper", "xargs gh pr merge < f", false},
	{"wrapper", `bash -c "gh pr merge 1"`, false},
	{"wrapper", "env -S 'gh pr merge 1'", false},
	{"wrapper", `env -S$'\x67h\x20pr\x20merge\x201'`, false},
	{"path to the binary", "/opt/homebrew/bin/gh pr merge 1", false},
	{"later statement", "ls; gh pr merge 1", false},
	{"later statement", "(ls; gh pr merge 1)", false},
	{"later statement", "X=$(gh pr merge 1) ls", false},
	{"whitespace", "gh\tpr merge 1", false},
	{"whitespace", "git  commit -m x", true},
	{"obfuscated program word", `$'\x67h' pr merge 1`, false},
	{"obfuscated program word", "{gh,} pr merge 1", false},
	{"obfuscated program word", "/usr/bin/g? pr merge 1", false},
}

// TestGuardShapeGapsAccepted pins today's behaviour for every shape in
// MUX-197's guard table: checkAgainstRules lets each through, for edit and
// plan. A matcher change that closes one fails here as a changed expectation,
// so the spec's table and the Known-gaps notes are updated with it. The
// controls — the plain prohibited commands, and edit's `git ` rule catching
// the doubled space — show the matcher still blocks, so a matcher that blocks
// nothing cannot pass.
func TestGuardShapeGapsAccepted(t *testing.T) {
	for _, role := range []string{"edit", "plan"} {
		rules := guardRulesForRole(role)
		for _, g := range guardShapeGaps {
			if g.planOnly && role != "plan" {
				continue
			}
			if d := checkAgainstRules(g.command, rules); d != nil {
				t.Errorf("%s, %s gap %q is now blocked — the accepted gap changed; update MUX-197 and the Known-gaps notes", role, g.class, g.command)
			}
		}
		for _, plain := range []string{"gh pr merge 1", "git push"} {
			if checkAgainstRules(plain, rules) == nil {
				t.Errorf("control: %s must still block the plain %q", role, plain)
			}
		}
	}
	if checkAgainstRules("git  commit -m x", editGuardRules) == nil {
		t.Error("control: edit's blanket `git ` rule must still block `git  commit -m x`")
	}
}

// TestAllowlistCommandShape pins MUX-197's allowlist table through the real
// default profiles: a compound line behind an allowed prefix — which the glob's
// `*` spans — is refused by the plain test (decision D2), while the plain
// neighbours, the negative controls, still pass.
func TestAllowlistCommandShape(t *testing.T) {
	cfg := DefaultConfig()
	cases := []struct {
		role, command string
		want          bool
	}{
		{"review", "git status; git push", false},
		{"plan", "gh issue list; gh pr merge 1", false},
		{"review", "git status", true},
		{"review", "git status --short", true},
		{"plan", "gh issue list --state open", true},
	}
	for _, c := range cases {
		profile, ok := cfg.ToolProfiles[c.role]
		if !ok {
			t.Fatalf("no %s profile", c.role)
		}
		if got := IsToolAllowed("bash", c.command, resolveProfile(cfg, profile)); got != c.want {
			t.Errorf("%s: IsToolAllowed(%q) = %v, want %v", c.role, c.command, got, c.want)
		}
	}
}

type plainCase struct {
	line  string
	plain bool
}

// loadPlainTable reads testdata/plain-commands.txt, the table the harness
// module's copy of the plain test is held to as well.
func loadPlainTable(t *testing.T, path string) []plainCase {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("plain-command table: %v", err)
	}
	var cases []plainCase
	for n, row := range strings.Split(string(raw), "\n") {
		if row == "" || strings.HasPrefix(row, "#") {
			continue
		}
		verdict, quoted, ok := strings.Cut(row, "\t")
		line, err := strconv.Unquote(quoted)
		if !ok || err != nil || (verdict != "plain" && verdict != "refused") {
			t.Fatalf("%s:%d: malformed row %q", path, n+1, row)
		}
		cases = append(cases, plainCase{line, verdict == "plain"})
	}
	if len(cases) < 20 {
		t.Fatalf("%s holds %d rows — the table was truncated", path, len(cases))
	}
	return cases
}

// TestPlainCommandTable holds plainRest, and the allowlist built on it, to the
// shared table: under a pattern admitting every line (Bash(*)), a line passes
// exactly when it is plain.
func TestPlainCommandTable(t *testing.T) {
	for _, c := range loadPlainTable(t, "testdata/plain-commands.txt") {
		if _, got := plainRest(c.line); got != c.plain {
			t.Errorf("plainRest(%q) = %v, want %v", c.line, got, c.plain)
		}
		if got := IsToolAllowed("bash", c.line, []string{"Bash(*)"}); got != c.plain {
			t.Errorf("IsToolAllowed(%q) under Bash(*) = %v, want %v", c.line, got, c.plain)
		}
	}
}

// TestBashRefusalNamesPlainForm pins the refused call's tool result: it keeps
// the text the trace classifies on, says the line is not plain, and names the
// plain form — the exact rewrite for a trailing `2>&1`. A plain line refused
// only by its pattern gets the bare refusal, the negative control.
func TestBashRefusalNamesPlainForm(t *testing.T) {
	got := bashRefusal("./build.sh 2>&1")
	if !strings.Contains(got, "not allowed by tool profile") || !strings.Contains(got, "not a plain command") || !strings.Contains(got, "Run `./build.sh` instead") {
		t.Errorf("redirect refusal: %q", got)
	}
	got = bashRefusal("git status; git push")
	if !strings.Contains(got, "not a plain command") || !strings.Contains(got, "own call") {
		t.Errorf("chain refusal: %q", got)
	}
	got = bashRefusal("rm -rf /")
	if got != "Error: command not allowed by tool profile: rm -rf /" {
		t.Errorf("plain line refused by its pattern should get the bare refusal, got %q", got)
	}
	e := &ToolExecutor{Patterns: []string{"Bash(./build.sh*)"}}
	if out, _ := e.executeBash(context.Background(), json.RawMessage(`{"command":"./build.sh 2>&1"}`)); out != bashRefusal("./build.sh 2>&1") {
		t.Errorf("executor result = %q, want the plain-form refusal", out)
	}
}

// TestGraphCreateDollarEscape pins the prompt agent's road to a template using
// `${intent}` (MUX-197 Phase 2): a `$` refuses the `graph create --json` line,
// so the JSON spells it as a unicode escape (backslash, `u`, `0024`). That
// line is plain and admitted by the real
// prompt profile, ParseGraph decodes it to `${intent}`, and the bytes
// WriteGraphDefinition writes (MarshalIndent of the parsed graph) carry
// `${intent}`. The literal-`$` line is refused, and its refusal names the
// spelling — the control.
func TestGraphCreateDollarEscape(t *testing.T) {
	cfg := DefaultConfig()
	prompt := resolveProfile(cfg, cfg.ToolProfiles["prompt"])
	const dollarEscape = "\\u0024"
	escaped := `{"name":"x","description":"d","start":"a","nodes":[{"id":"a","type":"send","role":"build","action":"build","message":"` +
		dollarEscape + `{intent}"}]}`
	line := "muxcode graph create --json '" + escaped + "'"
	if strings.Contains(line, "$") {
		t.Fatalf("fixture must carry the escape, not a literal $: %q", line)
	}
	if !IsToolAllowed("bash", line, prompt) {
		t.Fatalf("the \\u0024 spelling must pass the prompt profile: %q", line)
	}
	g, err := ParseGraph([]byte(escaped))
	if err != nil || len(g.Nodes) != 1 || g.Nodes[0].Message != "${intent}" {
		t.Fatalf("ParseGraph: err %v, graph %+v — want one node whose message is ${intent}", err, g)
	}
	written, err := json.MarshalIndent(g, "", "  ")
	if err != nil || !strings.Contains(string(written), `"${intent}"`) {
		t.Errorf("the written template should carry ${intent}, got %s (err %v)", written, err)
	}

	literal := strings.ReplaceAll(line, dollarEscape, "$")
	if IsToolAllowed("bash", literal, prompt) {
		t.Errorf("control: the literal-$ line must be refused: %q", literal)
	}
	if got := bashRefusal(literal); !strings.Contains(got, "as `"+dollarEscape+"`") {
		t.Errorf("control: the refusal should name the \\u0024 spelling, got %q", got)
	}
}

// TestLocalSharedPromptCommandsArePlain is the D2 negative control for the
// `muxcode agent` road: the shared prompt a local agent receives drops the
// console-logging recipes (pipes, redirects, `$`) for the plain-commands note,
// and every code-block line left in it passes the plain test once its
// `<placeholder>` text is filled. A comment line in a block is not a command.
func TestLocalSharedPromptCommandsArePlain(t *testing.T) {
	SetBusDirBase(t.TempDir())
	defer ResetBusDirBase()
	SetConfig(DefaultConfig())
	defer SetConfig(nil)
	t.Setenv("MUXCODE_TEST_CLI", "local")
	t.Setenv("MUXCODE_BUILD_CLI", "local")
	t.Setenv("MUXCODE_REVIEW_CLI", "local")

	placeholder := regexp.MustCompile(`<[^<>]*>`)
	for _, role := range []string{"build", "test", "review"} {
		prompt := SharedPrompt(role)
		if strings.Contains(prompt, "### Console History Logging") || !strings.Contains(prompt, "### Plain Commands Only") {
			t.Errorf("%s: local prompt should carry the plain-commands note, not the logging recipes", role)
		}
		inBlock := false
		for _, line := range strings.Split(prompt, "\n") {
			if strings.HasPrefix(line, "```") {
				inBlock = !inBlock
				continue
			}
			code, _, _ := strings.Cut(line, "#")
			code = strings.TrimSpace(code)
			if !inBlock || code == "" {
				continue
			}
			if _, ok := plainRest(placeholder.ReplaceAllString(code, "X")); !ok {
				t.Errorf("%s: local prompt shows %q, which the plain-only allowlist refuses", role, line)
			}
		}
	}
}
