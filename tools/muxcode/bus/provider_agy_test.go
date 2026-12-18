package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// ResolveProvider reaches both Google CLIs by every configuration road. With
// none set the role keeps its default provider — the control that the roads,
// not a changed default, select them.
func TestResolveProvider_GoogleCLIs(t *testing.T) {
	want := map[string]string{"agy": "*bus.AntigravityProvider", "gemini": "*bus.GeminiProvider"}
	for cli, typ := range want {
		t.Run(cli+"/per-role", func(t *testing.T) {
			useTempBusDir(t)
			t.Setenv("MUXCODE_AGENT_CLI", "")
			t.Setenv("MUXCODE_BUILD_CLI", cli)
			if got := typeName(ResolveProvider("build")); got != typ {
				t.Errorf("provider = %s, want %s", got, typ)
			}
		})
		t.Run(cli+"/session-wide", func(t *testing.T) {
			useTempBusDir(t)
			t.Setenv("MUXCODE_AGENT_CLI", cli)
			t.Setenv("MUXCODE_REVIEW_CLI", "")
			if got := typeName(ResolveProvider("review")); got != typ {
				t.Errorf("provider = %s, want %s", got, typ)
			}
		})
		t.Run(cli+"/runtime-override", func(t *testing.T) {
			useTempBusDir(t)
			t.Setenv("BUS_SESSION", "test-google-override")
			t.Setenv("MUXCODE_AGENT_CLI", "")
			t.Setenv("MUXCODE_EDIT_CLI", "")
			if err := WriteRuntimeOverride("test-google-override", "edit", "MUXCODE_EDIT_CLI", cli); err != nil {
				t.Fatal(err)
			}
			if got := typeName(ResolveProvider("edit")); got != typ {
				t.Errorf("provider = %s, want %s", got, typ)
			}
		})
	}
}

// muxcode:control
// TestResolveProvider_GoogleCLIsUnsetKeepsDefault is the negative control for
// TestResolveProvider_GoogleCLIs.
func TestResolveProvider_GoogleCLIsUnsetKeepsDefault(t *testing.T) {
	useTempBusDir(t)
	pinCodexOnPath(t, true)
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_EDIT_CLI", "")
	t.Setenv("MUXCODE_BUILD_CLI", "")
	if got := ResolveProvider("edit").Name(); got != "claude" {
		t.Errorf("edit = %s, want claude", got)
	}
	if got := ResolveProvider("build").Name(); got != "codex" {
		t.Errorf("build = %s, want codex", got)
	}
}

// Both CLIs are opt-in only: no role defaults to either, codex installed or not.
func TestRoleDefaultCLI_NeverAGoogleCLI(t *testing.T) {
	for _, installed := range []bool{true, false} {
		pinCodexOnPath(t, installed)
		for _, role := range KnownRoles {
			if got := roleDefaultCLI(role); got == "agy" || got == "gemini" {
				t.Errorf("roleDefaultCLI(%q) = %q with codex installed=%v", role, got, installed)
			}
		}
	}
}

// Every role, read-only ones included, launches unattended with its own agent
// and no sandbox or plan mode; trust travels in --settings, naming the working
// directory alone, and nothing is written under HOME.
func TestAgyBuildExecArgs_EveryRole(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MUXCODE_AGY_MODEL", "")
	chdir(t, t.TempDir())
	wd, _ := os.Getwd()

	for _, role := range []string{"edit", "build", "review", "analyze", "research"} {
		t.Setenv(RoleModelEnvVar(role), "")
		bin, args := (&AntigravityProvider{}).BuildExecArgs(&LaunchConfig{Role: role})
		if bin != "agy" {
			t.Errorf("%s: binary = %q, want agy", role, bin)
		}
		if len(args) != 5 {
			t.Fatalf("%s: args = %q, want 5", role, args)
		}
		if want := []string{"--dangerously-skip-permissions", "--agent", "muxcode-" + role, "--settings"}; !reflect.DeepEqual(args[:4], want) {
			t.Errorf("%s: args = %q, want prefix %q", role, args, want)
		}
		var settings map[string][]string
		if err := json.Unmarshal([]byte(args[4]), &settings); err != nil {
			t.Fatalf("%s: --settings %q: %v", role, args[4], err)
		}
		if want := map[string][]string{"trustedWorkspaces": {wd}}; !reflect.DeepEqual(settings, want) {
			t.Errorf("%s: --settings = %v, want %v", role, settings, want)
		}
		for _, a := range args {
			if a == "--sandbox" || a == "--mode" {
				t.Errorf("%s: args carry %s: %q", role, a, args)
			}
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("launch args wrote under HOME: %v", entries)
	}
}

// No model configured → no --model flag at all; MUXCODE_AGY_MODEL applies to
// every role and MUXCODE_{ROLE}_MODEL beats it.
func TestAgyModelResolution(t *testing.T) {
	modelArg := func(role string) (string, bool) {
		_, args := (&AntigravityProvider{}).BuildExecArgs(&LaunchConfig{Role: role})
		for i, a := range args {
			if a == "--model" && i+1 < len(args) {
				return args[i+1], true
			}
		}
		return "", false
	}
	t.Setenv("MUXCODE_AGY_MODEL", "")
	t.Setenv("MUXCODE_BUILD_MODEL", "")
	if m, ok := modelArg("build"); ok {
		t.Errorf("no model configured: got --model %q, want none", m)
	}
	t.Setenv("MUXCODE_AGY_MODEL", "gemini-4-hydrogen-high")
	if m, _ := modelArg("build"); m != "gemini-4-hydrogen-high" {
		t.Errorf("global: --model %q, want gemini-4-hydrogen-high", m)
	}
	t.Setenv("MUXCODE_BUILD_MODEL", "gemini-4-hydrogen-low")
	if m, _ := modelArg("build"); m != "gemini-4-hydrogen-low" {
		t.Errorf("per-role: --model %q, want gemini-4-hydrogen-low", m)
	}
}

// Both answer the hook-road triple and report no pane-scraped completion.
func TestGoogleCLIProviders_Capabilities(t *testing.T) {
	for _, p := range []Provider{&AntigravityProvider{}, &GeminiProvider{}} {
		if !p.SupportsHooks() || p.SelfPollsInbox() || p.PaneIsEvidence() {
			t.Errorf("%s: hooks/selfpoll/pane = %v/%v/%v, want true/false/false",
				p.Name(), p.SupportsHooks(), p.SelfPollsInbox(), p.PaneIsEvidence())
		}
		if c, e, s := p.DetectTaskCompletion("s", "build", "> done\n>"); c || e || s != "" {
			t.Errorf("%s: DetectTaskCompletion = %v, %v, %q, want false, false, \"\"", p.Name(), c, e, s)
		}
		if IsClaudeTUI(p) {
			t.Errorf("%s: IsClaudeTUI = true", p.Name())
		}
	}
}

// The selector lists both by name, installed only when the binary on PATH is
// one the launcher can exec; a text file with no #! line is not.
func TestAvailableProviders_GoogleCLIsInstalledByPath(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("not a program\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	providers := AvailableProviders()
	for cli, want := range map[string]struct {
		name      string
		installed bool
	}{"agy": {"Antigravity CLI", true}, "gemini": {"Gemini CLI", false}} {
		p := ProviderByCLI(providers, cli)
		if p == nil {
			t.Fatalf("%s not listed", cli)
		}
		if p.Name != want.name || p.Installed != want.installed {
			t.Errorf("%s: name %q installed %v, want %q %v", cli, p.Name, p.Installed, want.name, want.installed)
		}
	}

	os.Remove(filepath.Join(bin, "agy"))
	if p := ProviderByCLI(AvailableProviders(), "agy"); p.Installed {
		t.Error("agy removed from PATH but still shown installed")
	}
}

// The idle prompt is a bare prompt line; text typed after it, or a pane at
// work, is not idle.
func TestPaneShowsPromptLine(t *testing.T) {
	cases := []struct {
		content string
		want    bool
	}{
		{"answer text\n\n>\n  status line\n", true},
		{"answer text\n> half-typed request\n", false},
		{"Running run_command...\n", false},
		{"", false},
	}
	for _, c := range cases {
		if got := paneShowsPromptLine(c.content, agyIdlePrompt); got != c.want {
			t.Errorf("paneShowsPromptLine(%q) = %v, want %v", c.content, got, c.want)
		}
	}
}

// EffectiveConfig reports gemini's default model and agy's account default
// as no model at all.
func TestEffectiveConfig_GoogleCLIModels(t *testing.T) {
	useTempBusDir(t)
	t.Setenv("MUXCODE_CONFIG", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_BUILD_MODEL", "")
	t.Setenv("MUXCODE_AGY_MODEL", "")
	t.Setenv("MUXCODE_GEMINI_MODEL", "")

	t.Setenv("MUXCODE_BUILD_CLI", "gemini")
	if rc := EffectiveConfig("build"); rc.Model != GeminiDefaultModel {
		t.Errorf("gemini model = %q, want %q", rc.Model, GeminiDefaultModel)
	}
	t.Setenv("MUXCODE_BUILD_CLI", "agy")
	if rc := EffectiveConfig("build"); rc.Model != "" || !strings.Contains(rc.ModelSrc, "account") {
		t.Errorf("agy model = %q (%s), want none from the account default", rc.Model, rc.ModelSrc)
	}
	t.Setenv("MUXCODE_AGY_MODEL", "gemini-4-hydrogen-high")
	if rc := EffectiveConfig("build"); rc.Model != "gemini-4-hydrogen-high" {
		t.Errorf("agy model with MUXCODE_AGY_MODEL = %q", rc.Model)
	}
}

// A provider model key set only in the config file reaches the launch through
// LoadShellConfig, so EffectiveConfig reports it too; the environment still
// wins over the file.
func TestEffectiveConfig_GoogleCLIModelsFromConfigFile(t *testing.T) {
	useTempBusDir(t)
	conf := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(conf, []byte("MUXCODE_AGY_MODEL=gemini-4-hydrogen-xhigh\nMUXCODE_GEMINI_MODEL=gemini-2.5-pro\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUXCODE_CONFIG", conf)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_BUILD_MODEL", "")
	t.Setenv("MUXCODE_AGY_MODEL", "")
	t.Setenv("MUXCODE_GEMINI_MODEL", "")

	for cli, want := range map[string]string{"agy": "gemini-4-hydrogen-xhigh", "gemini": "gemini-2.5-pro"} {
		t.Setenv("MUXCODE_BUILD_CLI", cli)
		if rc := EffectiveConfig("build"); rc.Model != want || rc.ModelSrc != "config file" {
			t.Errorf("%s: model %q (%s), want %q from the config file", cli, rc.Model, rc.ModelSrc, want)
		}
	}
	t.Setenv("MUXCODE_BUILD_CLI", "gemini")
	t.Setenv("MUXCODE_GEMINI_MODEL", "gemini-2.5-flash-lite")
	if rc := EffectiveConfig("build"); rc.Model != "gemini-2.5-flash-lite" {
		t.Errorf("env MUXCODE_GEMINI_MODEL = %q, want it over the config file", rc.Model)
	}
}

// A per-role model in the config file beats a provider-wide one in the
// environment, as at launch, where resolveAgyModel reads the per-role key first.
func TestEffectiveConfig_PerRoleFileBeatsProviderEnv(t *testing.T) {
	useTempBusDir(t)
	conf := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(conf, []byte("MUXCODE_BUILD_MODEL=gemini-4-hydrogen-medium\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUXCODE_CONFIG", conf)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_BUILD_CLI", "agy")
	t.Setenv("MUXCODE_BUILD_MODEL", "")
	t.Setenv("MUXCODE_AGY_MODEL", "gemini-4-hydrogen-high")

	rc := EffectiveConfig("build")
	if rc.Model != "gemini-4-hydrogen-medium" || rc.ModelSrc != "config file" {
		t.Errorf("model %q (%s), want the per-role gemini-4-hydrogen-medium from the config file", rc.Model, rc.ModelSrc)
	}
	LoadShellConfig("")
	if got := resolveAgyModel("build"); got != rc.Model {
		t.Errorf("launch resolves %q, EffectiveConfig reports %q", got, rc.Model)
	}
}

func typeName(v any) string { return reflect.TypeOf(v).String() }
