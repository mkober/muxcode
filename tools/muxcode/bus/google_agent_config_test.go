package bus

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// googleConfigDir isolates the bus and moves into a fresh project directory,
// where WriteAgentConfig writes its relative paths.
func googleConfigDir(t *testing.T) string {
	t.Helper()
	useTempBusDir(t)
	dir := t.TempDir()
	chdir(t, dir)
	return dir
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Each role gets its own agent file — agy's frontmatter, the marker, then the
// definition body and shared prompt — and writing a second role leaves the
// first byte-identical (control).
func TestAgyWriteAgentConfig_PerRoleFiles(t *testing.T) {
	googleConfigDir(t)
	p := &AntigravityProvider{}
	if err := p.WriteAgentConfig("build"); err != nil {
		t.Fatal(err)
	}
	first := mustRead(t, AgyAgentPath("build"))
	if err := p.WriteAgentConfig("review"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, AgyAgentPath("build")); string(got) != string(first) {
		t.Error("writing review changed build's agent file")
	}
	for _, role := range []string{"build", "review"} {
		content := string(mustRead(t, AgyAgentPath(role)))
		fm, body := ExtractFrontmatter(content)
		if fm.Fields["name"] != "muxcode-"+role || fm.Fields["mainAgent"] != "true" || fm.Fields["subagent"] != "false" {
			t.Errorf("%s frontmatter = %v", role, fm.Fields)
		}
		if fm.Description == "" || !strings.Contains(fm.Fields["tools"], "read_file") {
			t.Errorf("%s: description %q tools %q", role, fm.Description, fm.Fields["tools"])
		}
		_, want := roleInstructions(role)
		if !strings.HasPrefix(strings.TrimSpace(body), GeneratedMarker) || !strings.Contains(body, want) {
			t.Errorf("%s: body lacks the marker or the role instructions", role)
		}
	}
}

// M5: every role's agy agent is muxcode-<role> — file name, frontmatter name
// and --agent alike — research included, which agy ships a built-in of.
func TestAgyAgentName_EveryRole(t *testing.T) {
	googleConfigDir(t)
	p := &AntigravityProvider{}
	roles := append([]string{}, KnownRoles...)
	sawResearch := false
	for _, role := range roles {
		sawResearch = sawResearch || role == "research"
		want := "muxcode-" + role
		if got := AgyAgentPath(role); got != filepath.Join(".agents", "agents", want+".md") {
			t.Errorf("%s: path %q", role, got)
		}
		_, args := p.BuildExecArgs(&LaunchConfig{Role: role})
		if len(args) < 3 || args[1] != "--agent" || args[2] != want {
			t.Errorf("%s: args %q, want --agent %s", role, args, want)
		}
		if err := p.WriteAgentConfig(role); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		fm, _ := ExtractFrontmatter(string(mustRead(t, AgyAgentPath(role))))
		if fm.Fields["name"] != want {
			t.Errorf("%s: frontmatter name %q, want %s", role, fm.Fields["name"], want)
		}
	}
	if !sawResearch {
		t.Fatal("KnownRoles has no research role to pin")
	}
}

// M5: a muxcode-marked <role>.md left by the unprefixed naming is removed on
// write; a user's own unmarked <role>.md survives byte-identical (control).
func TestAgyAgentFile_LegacyNameRemovedOnlyWhenMarked(t *testing.T) {
	googleConfigDir(t)
	legacy := filepath.Join(".agents", "agents", "build.md")
	mustWrite(t, legacy, "---\nname: build\n---\n"+GeneratedMarker+"\n\nold\n")
	mine := "---\nname: research\n---\nmy own research agent\n"
	mustWrite(t, filepath.Join(".agents", "agents", "research.md"), mine)

	p := &AntigravityProvider{}
	for _, role := range []string{"build", "research"} {
		if err := p.WriteAgentConfig(role); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("marked legacy %s not removed (err %v)", legacy, err)
	}
	if got := string(mustRead(t, filepath.Join(".agents", "agents", "research.md"))); got != mine {
		t.Errorf("user's research.md changed: %q", got)
	}
}

func TestAgyTools(t *testing.T) {
	tools, unmapped := agyTools([]string{"Read", "Glob", "Bash(go *)", "Edit(*)", "!Bash(rm *)", "Bash(git *)", "mcp__jira__write"})
	if want := []string{"read_file", "run_command", "manage_task", "edit_file"}; !reflect.DeepEqual(tools, want) {
		t.Errorf("tools = %v, want %v", tools, want)
	}
	if want := []string{"mcp__jira__write"}; !reflect.DeepEqual(unmapped, want) {
		t.Errorf("unmapped = %v, want %v", unmapped, want)
	}
}

// Against the real profiles: a role granted no Write or Edit gets no write
// tool in its agy list, and one granted them does (control).
func TestAgyTools_WriteToolsFollowProfile(t *testing.T) {
	sawReadOnly, sawWriter := false, false
	for _, role := range KnownRoles {
		profile := ResolveTools(role)
		if profile == nil {
			continue
		}
		grantsWrite := false
		for _, e := range profile {
			base, _, _ := strings.Cut(e, "(")
			if base == "Write" || base == "Edit" || base == "MultiEdit" {
				grantsWrite = true
			}
		}
		tools, _ := agyTools(profile)
		hasWrite := false
		for _, tl := range tools {
			if tl == "write_file" || tl == "edit_file" {
				hasWrite = true
			}
		}
		if hasWrite != grantsWrite {
			t.Errorf("%s: profile grants write %v, agy tools %v", role, grantsWrite, tools)
		}
		sawReadOnly = sawReadOnly || !grantsWrite
		sawWriter = sawWriter || grantsWrite
	}
	if !sawReadOnly || !sawWriter {
		t.Fatalf("profiles exercised read-only %v, writer %v — need both", sawReadOnly, sawWriter)
	}
}

// muxcode's hooks are one named entry registering the four events, the same
// bytes whichever role wrote it, and naming no role.
func TestAgyHooks_OneEntryAnyRole(t *testing.T) {
	googleConfigDir(t)
	p := &AntigravityProvider{}
	if err := p.WriteAgentConfig("build"); err != nil {
		t.Fatal(err)
	}
	first := mustRead(t, AgyHooksPath())
	if err := p.WriteAgentConfig("review"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, AgyHooksPath()); string(got) != string(first) {
		t.Errorf("hooks.json differs by writing role:\n%s\n---\n%s", first, got)
	}
	var file map[string]map[string]json.RawMessage
	if err := json.Unmarshal(first, &file); err != nil {
		t.Fatal(err)
	}
	if len(file) != 1 {
		t.Errorf("named hooks = %d, want only muxcode's", len(file))
	}
	for _, ev := range []string{"PreToolUse", "PostToolUse", "PreInvocation", "Stop"} {
		if _, ok := file[agyHooksEntryName][ev]; !ok {
			t.Errorf("entry lacks %s", ev)
		}
	}
	assertNoRoleInCommands(t, string(first))
}

// assertNoRoleInCommands fails if any hook command carries a role name as a
// word: hooks resolve the role from their environment. The subcommand of
// `muxcode hook <sub>` is skipped — `analyze` is both a role and a hook.
func assertNoRoleInCommands(t *testing.T, doc string) {
	t.Helper()
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if cmd, ok := x["command"].(string); ok {
				words := strings.FieldsFunc(cmd, func(r rune) bool { return r == ' ' || r == '/' || r == '.' })
				if len(words) >= 3 && words[0] == "muxcode" && words[1] == "hook" {
					words = append(words[:2:2], words[3:]...)
				}
				for _, word := range words {
					if IsKnownRole(word) {
						t.Errorf("hook command %q names role %q", cmd, word)
					}
				}
			}
			for _, v := range x {
				walk(v)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	var v any
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	walk(v)
}

// An existing hooks.json keeps every other named hook; muxcode's stale entry
// is refreshed; a second write changes nothing (control).
func TestAgyHooks_MergeNeverClobber(t *testing.T) {
	googleConfigDir(t)
	lint := `{"PostToolUse":[{"matcher":"run_command","hooks":[{"command":"./lint.sh","timeout":10}]}]}`
	mustWrite(t, AgyHooksPath(), `{"lint": `+lint+`, "muxcode": {"Stop": []}}`)

	p := &AntigravityProvider{}
	if err := p.WriteAgentConfig("build"); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, AgyHooksPath())
	var file map[string]json.RawMessage
	if err := json.Unmarshal(got, &file); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(file["lint"], []byte(lint)) {
		t.Errorf("user's lint hook changed: %s", file["lint"])
	}
	if !jsonEqual(file[agyHooksEntryName], AgyHooksEntry()) {
		t.Errorf("muxcode entry not refreshed: %s", file[agyHooksEntryName])
	}
	info, _ := os.Stat(AgyHooksPath())
	if err := p.WriteAgentConfig("review"); err != nil {
		t.Fatal(err)
	}
	again, _ := os.Stat(AgyHooksPath())
	if string(mustRead(t, AgyHooksPath())) != string(got) || !again.ModTime().Equal(info.ModTime()) {
		t.Error("second write rewrote hooks.json")
	}
}

func TestAgyHooks_UnparseableRefused(t *testing.T) {
	googleConfigDir(t)
	mustWrite(t, AgyHooksPath(), "{ not json")
	err := (&AntigravityProvider{}).WriteAgentConfig("build")
	if !errors.Is(err, ErrAgentConfigRefused) || !strings.Contains(err.Error(), AgyHooksPath()) {
		t.Errorf("err = %v, want a refusal naming %s", err, AgyHooksPath())
	}
	if string(mustRead(t, AgyHooksPath())) != "{ not json" {
		t.Error("unparseable hooks.json was rewritten")
	}
}

// An agent file without the marker is the user's: the write is refused naming
// it and the file is untouched. A marked file is refreshed (control).
func TestAgyAgentFile_UnmarkedRefusedMarkedRefreshed(t *testing.T) {
	googleConfigDir(t)
	mine := "---\nname: review\n---\nmy own reviewer\n"
	mustWrite(t, AgyAgentPath("review"), mine)
	err := (&AntigravityProvider{}).WriteAgentConfig("review")
	if !errors.Is(err, ErrAgentConfigRefused) || !strings.Contains(err.Error(), AgyAgentPath("review")) {
		t.Errorf("err = %v, want a refusal naming %s", err, AgyAgentPath("review"))
	}
	if string(mustRead(t, AgyAgentPath("review"))) != mine {
		t.Error("user's agent file was changed")
	}

	const staleBody = "STALE-BODY-7f3a9c"
	mustWrite(t, AgyAgentPath("build"), "---\nname: build\n---\n"+GeneratedMarker+"\n\n"+staleBody+"\n")
	if err := (&AntigravityProvider{}).WriteAgentConfig("build"); err != nil {
		t.Fatalf("marked file: %v", err)
	}
	if strings.Contains(string(mustRead(t, AgyAgentPath("build"))), staleBody) {
		t.Error("marked agent file was not refreshed")
	}
}

// The refusal stops the launch for any role, not only scrubbed ones; a clean
// write launches (control).
func TestWriteLaunchAgentConfig_RefusalStopsLaunch(t *testing.T) {
	googleConfigDir(t)
	cfg := &LaunchConfig{Role: "build", Provider: &AntigravityProvider{}}
	if err := writeLaunchAgentConfig("", cfg, "build"); err != nil {
		t.Fatalf("clean write refused: %v", err)
	}
	mustWrite(t, AgyAgentPath("build"), "my own build agent\n")
	if err := writeLaunchAgentConfig("", cfg, "build"); err == nil || !strings.Contains(err.Error(), AgyAgentPath("build")) {
		t.Errorf("err = %v, want the launch refused naming %s", err, AgyAgentPath("build"))
	}
}

// failingConfigProvider is a provider whose config write fails without a
// refusal, standing in for one whose config carries no guard.
type failingConfigProvider struct{ *LocalProvider }

func (failingConfigProvider) WriteAgentConfig(string) error { return errors.New("disk full") }

// Any config write failure refuses an agy or gemini launch — their config is
// the guard — while the same failure on a provider whose config carries no
// guard, for a role with no scrub, still only warns (control).
func TestWriteLaunchAgentConfig_GuardProviderFailureRefuses(t *testing.T) {
	for _, p := range []Provider{&AntigravityProvider{}, &GeminiProvider{}} {
		googleConfigDir(t)
		mustWrite(t, ".agents", "a file where the directory goes\n")
		mustWrite(t, ".gemini", "a file where the directory goes\n")
		err := writeLaunchAgentConfig("", &LaunchConfig{Role: "build", Provider: p}, "build")
		if err == nil {
			t.Errorf("%s: config write failed but the launch was not refused", p.Name())
		}
	}
	if err := writeLaunchAgentConfig("", &LaunchConfig{Role: "build", Provider: failingConfigProvider{&LocalProvider{}}}, "build"); err != nil {
		t.Errorf("guardless provider: err = %v, want a warning only", err)
	}
}

// Each role gets its own system prompt file; writing a second leaves the first
// byte-identical (control); an unmarked one is refused like agy's.
func TestGeminiWriteAgentConfig_SystemFiles(t *testing.T) {
	googleConfigDir(t)
	p := &GeminiProvider{}
	path := func(role string) string { return filepath.Join(".gemini", "system-"+role+".md") }
	if err := p.WriteAgentConfig("build"); err != nil {
		t.Fatal(err)
	}
	first := mustRead(t, path("build"))
	if err := p.WriteAgentConfig("review"); err != nil {
		t.Fatal(err)
	}
	if string(mustRead(t, path("build"))) != string(first) {
		t.Error("writing review changed build's system file")
	}
	for _, role := range []string{"build", "review"} {
		content := string(mustRead(t, path(role)))
		_, want := roleInstructions(role)
		if !strings.HasPrefix(content, GeneratedMarker) || !strings.Contains(content, want) {
			t.Errorf("%s: system file lacks the marker or the role instructions", role)
		}
	}
	mustWrite(t, path("test"), "my prompt\n")
	if err := p.WriteAgentConfig("test"); !errors.Is(err, ErrAgentConfigRefused) {
		t.Errorf("unmarked system file: err = %v, want refusal", err)
	}
}

// An existing settings.json keeps every other key and the user's own hook
// groups — including ones that merely run a muxcode command of their own —
// while muxcode's stale groups are replaced, not duplicated; the result is the
// same bytes whichever role writes it.
func TestGeminiSettings_MergeNeverClobber(t *testing.T) {
	googleConfigDir(t)
	mustWrite(t, GeminiSettingsPath(), `{
  "theme": "Dracula",
  "hooks": {
    "BeforeTool": [
      {"matcher": "run_shell_command", "hooks": [{"type": "command", "command": "./mine.sh"}]},
      {"matcher": "write_file", "hooks": [{"type": "command", "command": "muxcode-mine.sh"}]},
      {"matcher": "old", "hooks": [{"type": "command", "command": "muxcode hook guard"}]}
    ],
    "AfterTool": [
      {"matcher": "run_shell_command", "hooks": [{"type": "command", "command": "muxcode send edit note ran"}]}
    ],
    "SessionStart": [{"hooks": [{"type": "command", "command": "./hello.sh"}]}]
  }
}`)
	p := &GeminiProvider{}
	if err := p.WriteAgentConfig("build"); err != nil {
		t.Fatal(err)
	}
	first := mustRead(t, GeminiSettingsPath())
	if err := p.WriteAgentConfig("review"); err != nil {
		t.Fatal(err)
	}
	if string(mustRead(t, GeminiSettingsPath())) != string(first) {
		t.Error("settings.json differs by writing role")
	}

	var doc struct {
		Theme string                       `json:"theme"`
		Hooks map[string][]geminiHookGroup `json:"hooks"`
	}
	if err := json.Unmarshal(first, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Theme != "Dracula" || len(doc.Hooks["SessionStart"]) != 1 {
		t.Errorf("user's keys changed: theme %q SessionStart %v", doc.Theme, doc.Hooks["SessionStart"])
	}
	before := doc.Hooks["BeforeTool"]
	if len(before) < 2 {
		t.Fatalf("BeforeTool = %+v, want the user's two groups kept", before)
	}
	if !reflect.DeepEqual(before[:2], []geminiHookGroup{
		{Matcher: "run_shell_command", Hooks: []geminiHookHandler{{Type: "command", Command: "./mine.sh"}}},
		{Matcher: "write_file", Hooks: []geminiHookHandler{{Type: "command", Command: "muxcode-mine.sh"}}},
	}) || !reflect.DeepEqual(before[2:], GeminiHookGroups()["BeforeTool"]) {
		t.Errorf("BeforeTool = %+v, want the user's two groups then muxcode's, stale group gone", before)
	}
	after := doc.Hooks["AfterTool"]
	if len(after) == 0 || after[0].Hooks[0].Command != "muxcode send edit note ran" || !reflect.DeepEqual(after[1:], GeminiHookGroups()["AfterTool"]) {
		t.Errorf("AfterTool = %+v, want the user's muxcode send group kept, then muxcode's", after)
	}
	ours, _ := json.Marshal(GeminiHookGroups())
	assertNoRoleInCommands(t, string(ours))
}

func TestGeminiSettings_UnparseableRefused(t *testing.T) {
	for name, content := range map[string]string{"not json": "{ nope", "hooks not object": `{"hooks": []}`} {
		t.Run(name, func(t *testing.T) {
			googleConfigDir(t)
			mustWrite(t, GeminiSettingsPath(), content)
			err := (&GeminiProvider{}).WriteAgentConfig("build")
			if !errors.Is(err, ErrAgentConfigRefused) || !strings.Contains(err.Error(), GeminiSettingsPath()) {
				t.Errorf("err = %v, want a refusal naming %s", err, GeminiSettingsPath())
			}
			if string(mustRead(t, GeminiSettingsPath())) != content {
				t.Error("refused settings.json was rewritten")
			}
		})
	}
}

// Neither provider creates or edits the project's own context files.
func TestGoogleConfig_LeavesContextFilesAlone(t *testing.T) {
	for _, existing := range []bool{true, false} {
		googleConfigDir(t)
		files := []string{"GEMINI.md", "AGENTS.md", filepath.Join(".agents", "rules", "team.md")}
		if existing {
			for _, f := range files {
				mustWrite(t, f, "user's "+f+"\n")
			}
		}
		for _, p := range []Provider{&AntigravityProvider{}, &GeminiProvider{}} {
			if err := p.WriteAgentConfig("build"); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			switch {
			case existing && string(data) != "user's "+f+"\n":
				t.Errorf("%s changed", f)
			case !existing && err == nil:
				t.Errorf("%s created", f)
			}
		}
	}
}
