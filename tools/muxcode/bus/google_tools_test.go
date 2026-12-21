package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGeminiTools(t *testing.T) {
	tools, unmapped := geminiTools([]string{
		"Bash(go *)", "Read", "Write", "Edit(*)", "Grep", "Glob", "WebSearch", "WebFetch", "!Bash(rm *)", "Bash(git *)",
	})
	want := []string{"run_shell_command", "read_file", "read_many_files", "write_file", "replace", "grep_search", "glob", "google_web_search", "web_fetch"}
	if !reflect.DeepEqual(tools, want) {
		t.Errorf("tools = %v, want %v", tools, want)
	}
	if len(unmapped) != 0 {
		t.Errorf("unmapped = %v, want none", unmapped)
	}
}

// A profile entry with no equivalent is left out of both tables' tools and
// named in unmapped — never passed through under its Claude name.
//
// muxcode:control
func TestToolTables_UnmappedNamedNeverPassedThrough(t *testing.T) {
	foreign := []string{"NotebookEdit", "mcp__jira__write", "Task"}
	for name, translate := range map[string]func([]string) ([]string, []string){"agy": agyTools, "gemini": geminiTools} {
		tools, unmapped := translate(append([]string{"Read"}, foreign...))
		for _, f := range foreign {
			if slices.Contains(tools, f) {
				t.Errorf("%s: %q passed through into tools %v", name, f, tools)
			}
		}
		if !reflect.DeepEqual(unmapped, foreign) {
			t.Errorf("%s: unmapped = %v, want %v", name, unmapped, foreign)
		}
		if !slices.Contains(tools, "read_file") {
			t.Errorf("%s: Read not translated: %v", name, tools)
		}
	}
}

// A CdPrefix role's prompt file carries the cd instruction for both providers;
// a role without CdPrefix does not (control).
func TestRoleInstructions_CdPrefixReachesPrompt(t *testing.T) {
	if !RoleCdPrefix("build") || RoleCdPrefix("edit") {
		t.Fatal("fixture: build must have CdPrefix and edit must not")
	}
	googleConfigDir(t)
	files := map[string]func(string) string{
		"agy":    AgyAgentPath,
		"gemini": func(role string) string { return filepath.Join(".gemini", "system-"+role+".md") },
	}
	for _, p := range []Provider{&AntigravityProvider{}, &GeminiProvider{}} {
		for role, want := range map[string]bool{"build": true, "edit": false} {
			if err := p.WriteAgentConfig(role); err != nil {
				t.Fatalf("%s %s: %v", p.Name(), role, err)
			}
			got := strings.Contains(string(mustRead(t, files[p.Name()](role))), cdPrefixInstruction)
			if got != want {
				t.Errorf("%s %s: cd instruction in prompt = %v, want %v", p.Name(), role, got, want)
			}
		}
	}
}

func geminiToolEvent(t *testing.T, tool string, input map[string]string) *ToolEvent {
	t.Helper()
	in, _ := json.Marshal(map[string]any{"hook_event_name": "BeforeTool", "tool_name": tool, "tool_input": input})
	return mustParse(t, string(in))
}

// M4: the guard refuses a gemini tool outside the role's translated profile —
// a mapped tool the role lacks, or one with no mapping at all — and passes one
// inside it. The same tool from Claude or Codex is untouched (control).
//
// muxcode:control
func TestGuardDecision_GeminiToolProfile(t *testing.T) {
	refused := []*ToolEvent{
		geminiToolEvent(t, "google_web_search", map[string]string{}),
		geminiToolEvent(t, "save_memory", map[string]string{}),
	}
	for _, ev := range refused {
		d := GuardDecisionFor("edit", ev)
		if d == nil || !d.Blocked || !strings.Contains(d.Reason, ev.NativeTool) {
			t.Errorf("edit gemini %s: %+v, want refused naming the tool", ev.NativeTool, d)
		}
	}
	allowed := []*ToolEvent{
		geminiToolEvent(t, "glob", map[string]string{}),
		geminiToolEvent(t, "run_shell_command", map[string]string{"command": "ls -la"}),
		geminiToolEvent(t, "read_many_files", map[string]string{}),
	}
	for _, ev := range allowed {
		if d := GuardDecisionFor("edit", ev); d != nil && d.Blocked {
			t.Errorf("edit gemini %s refused: %s", ev.NativeTool, d.Reason)
		}
	}
	claude := mustParse(t, `{"hook_event_name":"PreToolUse","tool_name":"WebSearch","tool_input":{}}`)
	if d := GuardDecisionFor("edit", claude); d != nil && d.Blocked {
		t.Errorf("Claude WebSearch refused: %s", d.Reason)
	}
	codex := codexEventWith(t, "pre-tool-use-bash.json", "", "ls -la")
	if d := GuardDecisionFor("edit", codex); d != nil && d.Blocked {
		t.Errorf("Codex ls refused: %s", d.Reason)
	}
}

// M4: gemini is given no --policy file and settings.json carries no per-role
// tool list — only muxcode's hooks.
func TestGemini_NoPolicyNoToolList(t *testing.T) {
	googleConfigDir(t)
	p := &GeminiProvider{}
	_, args := p.BuildExecArgs(&LaunchConfig{Role: "build"})
	if slices.Contains(args, "--policy") {
		t.Errorf("args %q pass --policy", args)
	}
	for _, role := range []string{"build", "review"} {
		if err := p.WriteAgentConfig(role); err != nil {
			t.Fatal(err)
		}
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(mustRead(t, GeminiSettingsPath()), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc) != 1 || doc["hooks"] == nil {
		t.Errorf("settings.json keys = %v, want hooks alone", reflect.ValueOf(doc).MapKeys())
	}
	entries, _ := os.ReadDir(".gemini")
	for _, e := range entries {
		if name := e.Name(); name != "settings.json" && !(strings.HasPrefix(name, "system-") && strings.HasSuffix(name, ".md")) {
			t.Errorf(".gemini holds %s, want only settings.json and system prompts", name)
		}
	}
}
