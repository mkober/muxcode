package bus

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Every role, read-only ones included, launches with yolo approval, its model
// and --skip-trust — never auto_edit, never a sandbox.
func TestGeminiBuildExecArgs_EveryRole(t *testing.T) {
	t.Setenv("MUXCODE_GEMINI_MODEL", "")
	for _, role := range []string{"edit", "build", "review", "analyze"} {
		t.Setenv(RoleModelEnvVar(role), "")
		bin, args := (&GeminiProvider{}).BuildExecArgs(&LaunchConfig{Role: role})
		want := []string{"--approval-mode", "yolo", "-m", GeminiDefaultModel, "--skip-trust"}
		if bin != "gemini" || !reflect.DeepEqual(args, want) {
			t.Errorf("%s: %s %q, want gemini %q", role, bin, args, want)
		}
	}
}

func TestGeminiModelResolution(t *testing.T) {
	model := func() string {
		_, args := (&GeminiProvider{}).BuildExecArgs(&LaunchConfig{Role: "test"})
		return args[3]
	}
	t.Setenv("MUXCODE_GEMINI_MODEL", "")
	t.Setenv("MUXCODE_TEST_MODEL", "")
	if m := model(); m != GeminiDefaultModel {
		t.Errorf("default = %q, want %q", m, GeminiDefaultModel)
	}
	t.Setenv("MUXCODE_GEMINI_MODEL", "gemini-2.5-pro")
	if m := model(); m != "gemini-2.5-pro" {
		t.Errorf("global = %q, want gemini-2.5-pro", m)
	}
	t.Setenv("MUXCODE_TEST_MODEL", "gemini-2.5-flash-lite")
	if m := model(); m != "gemini-2.5-flash-lite" {
		t.Errorf("per-role = %q, want gemini-2.5-flash-lite", m)
	}
}

// Each role's environment names its own system prompt file by absolute path
// and trusts the workspace (decision 4).
func TestGeminiConfigureLaunch_Env(t *testing.T) {
	useTempBusDir(t)
	chdir(t, t.TempDir())
	wd, _ := os.Getwd()

	seen := map[string]bool{}
	for _, role := range []string{"build", "review"} {
		cfg := &LaunchConfig{Role: role}
		(&GeminiProvider{}).ConfigureLaunch(cfg, role)
		env := map[string]string{}
		for _, kv := range cfg.Env {
			env[kv[0]] = kv[1]
		}
		want := filepath.Join(wd, ".gemini", "system-"+role+".md")
		if got := env["GEMINI_SYSTEM_MD"]; got != want {
			t.Errorf("%s: GEMINI_SYSTEM_MD = %q, want %q", role, got, want)
		}
		if env["GEMINI_CLI_TRUST_WORKSPACE"] != "true" {
			t.Errorf("%s: GEMINI_CLI_TRUST_WORKSPACE = %q, want true", role, env["GEMINI_CLI_TRUST_WORKSPACE"])
		}
		seen[env["GEMINI_SYSTEM_MD"]] = true
	}
	if len(seen) != 2 {
		t.Errorf("two roles share a system prompt file: %v", seen)
	}
}

// The provider's launch environment reaches the exec'd CLI, not just the
// LaunchConfig: RunAgentLaunch execs the gemini on PATH with it.
func TestRunAgentLaunch_GeminiEnvReachesExec(t *testing.T) {
	dir := useTempBusDir(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MUXCODE_CONFIG", filepath.Join(bin, "absent"))
	chdir(t, t.TempDir())
	wd, _ := os.Getwd()
	t.Setenv("AGENT_ROLE", "")
	t.Setenv("GEMINI_SYSTEM_MD", "")
	t.Setenv("GEMINI_CLI_TRUST_WORKSPACE", "")
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_BUILD_CLI", "gemini")
	t.Setenv("MUXCODE_BUILD_MODEL", "")
	t.Setenv("MUXCODE_GEMINI_MODEL", "")
	t.Setenv("BUS_SESSION", "test-gemini-launch")
	Init("test-gemini-launch", dir)
	assertIsolatedBus(t, "test-gemini-launch", dir)

	var argv, env []string
	orig := execSyscall
	execSyscall = func(_ string, a []string, e []string) error {
		argv, env = a, e
		return nil
	}
	defer func() { execSyscall = orig }()

	if err := RunAgentLaunch("build"); err != nil {
		t.Fatalf("RunAgentLaunch: %v", err)
	}
	if want := []string{"gemini", "--approval-mode", "yolo", "-m", GeminiDefaultModel, "--skip-trust"}; !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
	joined := "\n" + strings.Join(env, "\n") + "\n"
	for _, kv := range []string{
		"GEMINI_SYSTEM_MD=" + filepath.Join(wd, ".gemini", "system-build.md"),
		"GEMINI_CLI_TRUST_WORKSPACE=true",
	} {
		if !strings.Contains(joined, "\n"+kv+"\n") {
			t.Errorf("exec env lacks %s", kv)
		}
	}
}
