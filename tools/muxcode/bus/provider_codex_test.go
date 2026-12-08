package bus

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// --- Interface conformance ---

func TestCodexProvider_Interface(t *testing.T) {
	var p Provider = &CodexProvider{}
	if p.Name() != "codex" {
		t.Errorf("Name() = %q, want codex", p.Name())
	}
	if p.SupportsHooks() {
		t.Error("Codex should not support hooks")
	}
	if p.IdlePromptChar() != "" {
		t.Error("Codex should have empty idle prompt char")
	}
}

// --- ResolveProvider ---

func TestResolveProvider_PerRoleCodex(t *testing.T) {
	SetBusDirBase(t.TempDir()) // isolate from live session override files
	defer ResetBusDirBase()
	t.Setenv("MUXCODE_REVIEW_CLI", "codex")

	p := ResolveProvider("review")
	if p.Name() != "codex" {
		t.Errorf("provider = %q, want codex", p.Name())
	}
}

func TestResolveProvider_SessionDefaultCodex(t *testing.T) {
	SetBusDirBase(t.TempDir()) // isolate from live session override files
	defer ResetBusDirBase()
	t.Setenv("MUXCODE_AGENT_CLI", "codex")
	t.Setenv("MUXCODE_BUILD_CLI", "")

	p := ResolveProvider("build")
	if p.Name() != "codex" {
		t.Errorf("provider = %q, want codex", p.Name())
	}
}

func TestResolveProvider_CodexNoHooks(t *testing.T) {
	SetBusDirBase(t.TempDir()) // isolate from live session override files
	defer ResetBusDirBase()
	t.Setenv("MUXCODE_REVIEW_CLI", "codex")

	p := ResolveProvider("review")
	if p.SupportsHooks() {
		t.Error("Codex provider should not support hooks")
	}
}

// --- BuildExecArgs ---

func TestCodexBuildExecArgs(t *testing.T) {
	p := &CodexProvider{}

	for _, role := range []string{"build", "test", "review", "analyze"} {
		t.Run(role, func(t *testing.T) {
			t.Setenv("MUXCODE_CODEX_MODEL", "")
			t.Setenv(RoleCodexModelEnvVar(role), "")

			cfg := &LaunchConfig{
				Role: role,
				CLI:  "codex",
			}

			binary, args := p.BuildExecArgs(cfg)

			if binary != "codex" {
				t.Errorf("binary = %q, want codex", binary)
			}
			// Should contain --no-alt-screen and -a flag but NOT -C
			// (-C changes the working directory away from the repo root)
			// -a never for execution roles, -a on-request for read-only
			// roles (review, analyze) to enforce permission prompts
			hasNoAltScreen := false
			approvalPolicy := ""
			for i, arg := range args {
				if arg == "--no-alt-screen" {
					hasNoAltScreen = true
				}
				if arg == "-a" && i+1 < len(args) {
					approvalPolicy = args[i+1]
				}
				if arg == "-C" {
					t.Error("-C flag should NOT be present (changes working root away from project)")
				}
			}
			if isReadOnlyCodexRole(role) {
				if approvalPolicy != "on-request" {
					t.Errorf("approval policy = %q, want %q for read-only role %q", approvalPolicy, "on-request", role)
				}
			} else {
				if approvalPolicy != "never" {
					t.Errorf("approval policy = %q, want %q for role %q", approvalPolicy, "never", role)
				}
			}
			if !hasNoAltScreen {
				t.Error("missing --no-alt-screen flag")
			}
		})
	}
}

// Codex's Seatbelt policy denies `system-info vfs.disk-space` and no grant
// extends it, so AVAssetWriter failed on tibo's Codex test agent while every
// test passed on the host (MUX-207 box 3, 2026-11-02). With no
// MUXCODE_*_CODEX_SANDBOX set, every role launches with no sandbox and none of
// the workspace-write grants; its approval policy and web search are unchanged.
func TestCodexBuildExecArgs_DefaultIsFullAccess(t *testing.T) {
	p := &CodexProvider{}
	codexTestHome(t)
	codexTestDarwin(t)
	t.Setenv("MUXCODE_CODEX_SANDBOX", "")
	for _, role := range []string{"build", "test", "review", "analyze", "watch", "research", "run", "commit"} {
		t.Setenv(roleCodexSandboxEnvVar(role), "")
		t.Setenv(RoleModelEnvVar(role), "")
		_, args := p.BuildExecArgs(&LaunchConfig{Role: role, CLI: "codex"})
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-s danger-full-access") {
			t.Errorf("%s must launch with no sandbox: %s", role, joined)
		}
		for _, banned := range []string{"workspace-write", "--add-dir", "network_access", "shell_environment_policy"} {
			if strings.Contains(joined, banned) {
				t.Errorf("%s must not carry the sandbox grant %q: %s", role, banned, joined)
			}
		}
		approval := "-a never"
		if isReadOnlyCodexRole(role) {
			approval = "-a on-request"
		}
		if !strings.Contains(joined, approval) {
			t.Errorf("%s approval policy changed, want %q: %s", role, approval, joined)
		}
		if search := strings.Contains(joined, "--search"); search != (role == "research") {
			t.Errorf("%s web search = %v, want %v: %s", role, search, role == "research", joined)
		}
	}
}

// Negative control for the default: no sandbox is a resolved choice, not a
// hard-coded flag. MUXCODE_CODEX_SANDBOX=workspace-write restores the sandbox,
// the per-role variable beats the global one in both directions, and a
// misspelt value keeps the sandbox rather than dropping it.
func TestCodexSandboxMode_OptOutAndPrecedence(t *testing.T) {
	cases := []struct{ name, global, perRole, want string }{
		{"default", "", "", codexSandboxFullAccess},
		{"global opt-out", "workspace-write", "", codexSandboxWorkspaceWrite},
		{"per-role no sandbox beats global opt-out", "workspace-write", "danger-full-access", codexSandboxFullAccess},
		{"per-role opt-out beats global no sandbox", "danger-full-access", "workspace-write", codexSandboxWorkspaceWrite},
		{"misspelt value keeps the sandbox", "workspace_write", "", codexSandboxWorkspaceWrite},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("MUXCODE_CODEX_SANDBOX", c.global)
			t.Setenv("MUXCODE_TEST_CODEX_SANDBOX", c.perRole)
			if got := codexSandboxMode("test"); got != c.want {
				t.Errorf("codexSandboxMode(test) = %q, want %q", got, c.want)
			}
		})
	}

	p := &CodexProvider{}
	codexTestHome(t)
	args := strings.Join(p.argsFor(t, "test"), " ")
	if !strings.Contains(args, "-s workspace-write") || strings.Contains(args, "danger-full-access") {
		t.Errorf("the opt-out must launch test sandboxed: %s", args)
	}
}

// The opt-out must name its policy even when nothing is granted under it: with
// every state root unresolvable and no network, an omitted -s handed the choice
// to the user's Codex config, which may name no sandbox at all (review,
// 2026-11-02). HOME sits under a regular file, so no state root can be created.
func TestCodexBuildExecArgs_OptOutNamesPolicyWithNoGrants(t *testing.T) {
	p := &CodexProvider{}
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	codexTestHome(t)
	t.Setenv("HOME", filepath.Join(file, "home"))
	t.Setenv(MemoryDirEnv, filepath.Join(file, "project-memory"))
	args := strings.Join(p.argsFor(t, "review"), " ")
	if !strings.Contains(args, "-s workspace-write") {
		t.Errorf("review on the opt-out must name workspace-write with no grants: %s", args)
	}
	if strings.Contains(args, "--add-dir") {
		t.Errorf("fixture failed to make the state roots unresolvable: %s", args)
	}
}

// Codex takes a selectable sandbox policy and muxcode passed none, so build
// compiled and then failed `make install` on ~/.local/bin with "Operation not
// permitted". The install roots must be granted explicitly.
func TestCodexBuildExecArgs_BuildGetsInstallRoots(t *testing.T) {
	p := &CodexProvider{}
	base := t.TempDir()
	bin := filepath.Join(base, "fake-bin")
	config := filepath.Join(base, "fake-config")
	t.Setenv("BINDIR", bin)
	t.Setenv("CONFIGDIR", config)

	args := strings.Join(p.argsFor(t, "build"), " ")
	if !strings.Contains(args, "-s workspace-write") {
		t.Errorf("build must select the workspace-write policy: %s", args)
	}
	// Granted roots are physical paths, so the expectations resolve too —
	// t.TempDir sits under a symlinked /var on macOS.
	for _, dir := range []string{bin, config} {
		want := "--add-dir " + mustResolve(t, dir)
		if !strings.Contains(args, want) {
			t.Errorf("build missing %q: %s", want, args)
		}
	}
}

// A writable root containing a symlink component is refused by codex, and the
// refusal kills the whole sandbox: every command in the agent then fails before
// startup. Observed live with a dotfiles setup symlinking ~/.claude, which made
// the build agent accept work, spin, and run nothing (2026-09-08).
func TestCodexResolveWritableRoots_ResolvesSymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	physical := filepath.Join(base, "dotfiles", "commands")
	if err := os.MkdirAll(physical, 0755); err != nil {
		t.Fatalf("mkdir physical: %v", err)
	}
	link := filepath.Join(base, "dotlink")
	if err := os.Symlink(filepath.Join(base, "dotfiles"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	got := resolveWritableRoots([]string{filepath.Join(link, "commands")})
	if len(got) != 1 {
		t.Fatalf("want 1 resolved root, got %v", got)
	}
	if got[0] != mustResolve(t, physical) {
		t.Errorf("root not resolved to its physical path: got %q want %q", got[0], mustResolve(t, physical))
	}
	if strings.Contains(got[0], "dotlink") {
		t.Errorf("granted root still carries the symlink component: %q", got[0])
	}
}

// Negative control: resolution must not mangle a root that has no symlink in
// it. Without this a function returning a constant would pass the test above.
func TestCodexResolveWritableRoots_RealPathSurvives(t *testing.T) {
	dir := mustResolve(t, t.TempDir())
	got := resolveWritableRoots([]string{dir})
	if len(got) != 1 || got[0] != dir {
		t.Errorf("real path must pass through unchanged: got %v want [%s]", got, dir)
	}
}

// An absent root is created rather than dropped: dropping it would silently
// reinstate the "Operation not permitted" install failure the grants prevent.
func TestCodexResolveWritableRoots_CreatesMissingRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "not-yet", "bin")
	got := resolveWritableRoots([]string{missing})
	if len(got) != 1 {
		t.Fatalf("missing root must be created and granted, got %v", got)
	}
	if _, err := os.Stat(missing); err != nil {
		t.Errorf("root was not created: %v", err)
	}
}

func mustResolve(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolve %s: %v", dir, err)
	}
	return resolved
}

// Test compiles packages no build has cached — a test-only stdlib import — so
// it needs the Go caches writable (2026-10-06, archive/tar). It must not get
// build's install roots.
func TestCodexBuildExecArgs_TestGetsGoCachesOnly(t *testing.T) {
	p := &CodexProvider{}
	base := t.TempDir()
	cache, modcache := filepath.Join(base, "gocache"), filepath.Join(base, "gomodcache")
	bin, config := filepath.Join(base, "fake-bin"), filepath.Join(base, "fake-config")
	t.Setenv("GOCACHE", cache)
	t.Setenv("GOMODCACHE", modcache)
	t.Setenv("BINDIR", bin)
	t.Setenv("CONFIGDIR", config)

	args := strings.Join(p.argsFor(t, "test"), " ")
	if !strings.Contains(args, "-s workspace-write") {
		t.Errorf("test must select the workspace-write policy: %s", args)
	}
	for _, dir := range []string{cache, modcache} {
		if want := "--add-dir " + mustResolve(t, dir); !strings.Contains(args, want) {
			t.Errorf("test missing %q: %s", want, args)
		}
	}
	for _, dir := range []string{bin, config} {
		if strings.Contains(args, dir) {
			t.Errorf("test must not be granted install root %q: %s", dir, args)
		}
	}
}

// Watch's work is network traffic (gh pr checks, log tails); on 2026-10-07 a
// merge run's ci-watch died on "error connecting to api.github.com". It gets
// network and, like every role, muxcode's state — no other writable roots.
func TestCodexBuildExecArgs_WatchGetsNetworkOnly(t *testing.T) {
	p := &CodexProvider{}
	home := codexTestHome(t)
	codexTestDarwin(t)
	args := p.argsFor(t, "watch")
	joined := strings.Join(args, " ")
	for _, want := range []string{"-s workspace-write", "-c sandbox_workspace_write.network_access=true"} {
		if !strings.Contains(joined, want) {
			t.Errorf("watch missing %q: %s", want, joined)
		}
	}
	assertOnlyStateRoots(t, "watch", args, home)
}

// Build and test fetch dependencies; on 2026-10-13 pip could not resolve
// pypi.org and npx could not resolve registry.npmjs.org from either role.
func TestCodexBuildExecArgs_BuildAndTestGetNetwork(t *testing.T) {
	p := &CodexProvider{}
	for _, role := range []string{"build", "test"} {
		args := strings.Join(p.argsFor(t, role), " ")
		for _, want := range []string{"-s workspace-write", "-c sandbox_workspace_write.network_access=true"} {
			if !strings.Contains(args, want) {
				t.Errorf("%s missing %q: %s", role, want, args)
			}
		}
	}
}

// Every role's own `muxcode` calls write the lifecycle log and global memory
// outside the repo; the sandbox probe of 2026-10-13 found both refused to
// every role but build, so a Codex agent's lifecycle rows were dropped.
func TestCodexBuildExecArgs_EveryRoleGetsMuxcodeState(t *testing.T) {
	p := &CodexProvider{}
	home := codexTestHome(t)
	for _, role := range []string{"build", "test", "review", "analyze", "watch", "research", "run", "commit"} {
		args := strings.Join(p.argsFor(t, role), " ")
		if !strings.Contains(args, "-s workspace-write") {
			t.Errorf("%s must select the workspace-write policy: %s", role, args)
		}
		for _, dir := range codexStateDirs(home) {
			if want := "--add-dir " + mustResolve(t, dir); !strings.Contains(args, want) {
				t.Errorf("%s missing %q: %s", role, want, args)
			}
		}
	}
}

// With no resolvable home the state paths come out relative; granting them
// would create .config/muxcode inside the repo. Negative control for the test
// above: the grant follows a real home, it is not unconditional. Project
// memory likewise: outside a checkout with no BUS_MEMORY_DIR there is no root
// to grant (MUX-223), never one relative to the working directory.
func TestCodexMuxcodeStateRoots_DropsRelativePaths(t *testing.T) {
	codexTestHome(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Setenv(MemoryDirEnv, "")
	chdirTest(t, outside)
	t.Setenv("HOME", "")
	if got := muxcodeStateRoots(); len(got) != 0 {
		t.Errorf("relative state paths must be dropped, got %v", got)
	}
}

// Package caches outside the repo are refused by the sandbox (pip ran
// uncached, npm/npx fail when they must download), so build and test point
// them into /tmp, which the sandbox allows. The pnpm store is never moved: a
// store that differs from the one node_modules was linked from makes
// `pnpm install` refuse.
func TestCodexBuildExecArgs_PackageCachesInTmp(t *testing.T) {
	p := &CodexProvider{}
	codexTestHome(t)
	root := fmt.Sprintf("/tmp/muxcode-cache-%d", os.Getuid())
	for _, role := range []string{"build", "test"} {
		args := strings.Join(p.argsFor(t, role), " ")
		for _, want := range []string{
			`-c shell_environment_policy.set.npm_config_cache="` + root + `/npm"`,
			`-c shell_environment_policy.set.PIP_CACHE_DIR="` + root + `/pip"`,
			`-c shell_environment_policy.set.UV_CACHE_DIR="` + root + `/uv"`,
		} {
			if !strings.Contains(args, want) {
				t.Errorf("%s missing %q: %s", role, want, args)
			}
		}
		if strings.Contains(strings.ToLower(args), "store_dir") {
			t.Errorf("%s must not relocate the pnpm store: %s", role, args)
		}
	}
	for _, role := range []string{"review", "watch", "research"} {
		if args := strings.Join(p.argsFor(t, role), " "); strings.Contains(args, "shell_environment_policy") {
			t.Errorf("%s installs nothing and must not get cache env: %s", role, args)
		}
	}
}

// Research's job is web research, and no Codex session on record had the web
// search tool (2026-10-13). --search is a model-side tool, so research still
// gets no shell network.
func TestCodexBuildExecArgs_ResearchGetsWebSearch(t *testing.T) {
	p := &CodexProvider{}
	args := strings.Join(p.argsFor(t, "research"), " ")
	if !strings.Contains(args, "--search") {
		t.Errorf("research missing --search: %s", args)
	}
	if strings.Contains(args, "network_access") {
		t.Errorf("research must not get shell network: %s", args)
	}
	for _, role := range []string{"build", "test", "review", "watch"} {
		if args := strings.Join(p.argsFor(t, role), " "); strings.Contains(args, "--search") {
			t.Errorf("%s must not get web search: %s", role, args)
		}
	}
}

// Negative control: every role-specific grant is per role, not a blanket
// widening. Without this, granting every role would pass the tests above.
func TestCodexBuildExecArgs_OtherRolesUnwidened(t *testing.T) {
	p := &CodexProvider{}
	home := codexTestHome(t)
	codexTestDarwin(t)
	for _, role := range []string{"review", "analyze", "run", "commit"} {
		args := p.argsFor(t, role)
		assertOnlyStateRoots(t, role, args, home)
		joined := strings.Join(args, " ")
		for _, banned := range []string{"network_access", "shell_environment_policy", "--search"} {
			if strings.Contains(joined, banned) {
				t.Errorf("role %q must not get %q: %s", role, banned, joined)
			}
		}
	}
}

// SwiftPM's nested sandbox-exec is refused inside Codex's Seatbelt sandbox and
// only a flag turns it off, so build and test reach the swift/xcodebuild shims
// through BASH_ENV; xcodebuild also writes manifest diagnostics into SwiftPM's
// user cache (MUX-207 probe, 2026-10-29).
func TestCodexBuildExecArgs_SwiftShimAndCacheOnDarwin(t *testing.T) {
	p := &CodexProvider{}
	home := codexTestHome(t)
	install := codexTestDarwin(t)
	for _, role := range []string{"build", "test"} {
		args := strings.Join(p.argsFor(t, role), " ")
		shim := `-c shell_environment_policy.set.BASH_ENV="` + filepath.Join(install, "codex-shim", "bash_env") + `"`
		if !strings.Contains(args, shim) {
			t.Errorf("%s missing %q: %s", role, shim, args)
		}
		cache := "--add-dir " + mustResolve(t, filepath.Join(home, "Library", "Caches", "org.swift.swiftpm"))
		if !strings.Contains(args, cache) {
			t.Errorf("%s missing %q: %s", role, cache, args)
		}
	}
}

// Negative control: the shim and the SwiftPM cache are macOS-only — Linux
// SwiftPM nests no sandbox-exec, and ~/Library would be created as junk.
func TestCodexBuildExecArgs_NoSwiftGrantsOffDarwin(t *testing.T) {
	p := &CodexProvider{}
	codexTestHome(t)
	codexTestDarwin(t)
	codexHostOS = "linux"
	for _, role := range []string{"build", "test"} {
		args := strings.Join(p.argsFor(t, role), " ")
		for _, banned := range []string{"BASH_ENV", "org.swift.swiftpm"} {
			if strings.Contains(args, banned) {
				t.Errorf("%s off macOS must not get %q: %s", role, banned, args)
			}
		}
	}
}

// With no resolvable install directory there is no shim to point at; a
// relative BASH_ENV would be resolved against each command's cwd.
func TestCodexBuildExecArgs_NoShimWithoutInstallDir(t *testing.T) {
	p := &CodexProvider{}
	codexTestHome(t)
	codexTestDarwin(t)
	t.Setenv("MUXCODE_INSTALL_DIR", "")
	if dir := resolveInstallDir(); dir != "" {
		t.Skipf("test binary resolves an install dir (%s)", dir)
	}
	if args := strings.Join(p.argsFor(t, "build"), " "); strings.Contains(args, "BASH_ENV") {
		t.Errorf("build must not get BASH_ENV without an install dir: %s", args)
	}
}

// The shims add SwiftPM's and xcodebuild's sandbox-off flags inside Codex's
// Seatbelt sandbox, ahead of any operand (`swift run EXE ARGS` hands later
// words to EXE), and pass every call through unchanged outside it. The swift
// flag is added even when one is present: an executable's own
// --disable-sandbox once suppressed it, leaving SwiftPM sandboxed (review,
// 2026-11-02); SwiftPM accepts the repeat.
func TestCodexShim_Flags(t *testing.T) {
	const manifest, plugin = "-IDEPackageSupportDisableManifestSandbox=YES", "-IDEPackageSupportDisablePluginExecutionSandbox=YES"
	cases := []struct {
		sandbox bool
		cmd     []string
		want    string
	}{
		{true, []string{"swift", "build", "-c", "release"}, "build --disable-sandbox -c release"},
		{true, []string{"swift", "run", "probe", "arg"}, "run --disable-sandbox probe arg"},
		{true, []string{"swift", "package", "resolve"}, "package --disable-sandbox resolve"},
		{true, []string{"swift", "run", "probe", "--disable-sandbox"}, "run --disable-sandbox probe --disable-sandbox"},
		{true, []string{"swift", "run", "probe", "--disable-sandbox-check"}, "run --disable-sandbox probe --disable-sandbox-check"},
		{true, []string{"swift", "test", "--disable-sandbox"}, "test --disable-sandbox --disable-sandbox"},
		{true, []string{"swift", "--version"}, "--version"},
		{true, []string{"xcodebuild", "-scheme", "A", "build"}, manifest + " " + plugin + " -scheme A build"},
		{true, []string{"xcodebuild", "-IDEPackageSupportDisableManifestSandbox=NO", "test"}, plugin + " -IDEPackageSupportDisableManifestSandbox=NO test"},
		{false, []string{"swift", "build"}, "build"},
		{false, []string{"xcodebuild", "build"}, "build"},
	}
	shimDir, fake := codexShimFixture(t)
	for _, c := range cases {
		cmd := exec.Command(filepath.Join(shimDir, c.cmd[0]), c.cmd[1:]...)
		cmd.Env = []string{"PATH=" + shimDir + ":" + fake + ":/usr/bin:/bin"}
		if c.sandbox {
			cmd.Env = append(cmd.Env, "CODEX_SANDBOX=seatbelt")
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v (sandbox=%v): %v: %s", c.cmd, c.sandbox, err, out)
		}
		if got := strings.TrimSpace(string(out)); got != "fake "+c.cmd[0]+": "+c.want {
			t.Errorf("%v (sandbox=%v) = %q, want %q", c.cmd, c.sandbox, got, "fake "+c.cmd[0]+": "+c.want)
		}
	}
}

// bash_env puts the shim directory first on a PATH that lacks it — the login
// profile Codex's `bash -lc` runs may have reset PATH — and leaves a PATH that
// already starts with it alone, since every nested bash reads it again.
func TestCodexShim_BashEnvPrependsShimDir(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	shimDir, fake := codexShimFixture(t)
	run := func(path string, bashEnv bool) string {
		cmd := exec.Command("/bin/bash", "-c", `command -v swift; printf '%s\n' "$PATH"`)
		cmd.Env = []string{"PATH=" + path}
		if bashEnv {
			cmd.Env = append(cmd.Env, "BASH_ENV="+filepath.Join(shimDir, "bash_env"))
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	base := fake + ":/usr/bin:/bin"
	if got, want := run(base, true), filepath.Join(shimDir, "swift")+"\n"+shimDir+":"+base; got != want {
		t.Errorf("with BASH_ENV:\n got %q\nwant %q", got, want)
	}
	if got, want := run(base, false), filepath.Join(fake, "swift")+"\n"+base; got != want {
		t.Errorf("without BASH_ENV (control):\n got %q\nwant %q", got, want)
	}
	if got, want := run(shimDir+":"+base, true), filepath.Join(shimDir, "swift")+"\n"+shimDir+":"+base; got != want {
		t.Errorf("already first:\n got %q\nwant %q", got, want)
	}
}

// codexShimFixture returns the repo's shim directory and a directory of fake
// swift/xcodebuild binaries that echo their arguments.
func codexShimFixture(t *testing.T) (string, string) {
	t.Helper()
	shimDir, err := filepath.Abs("../../../config/codex-shim")
	if err != nil {
		t.Fatal(err)
	}
	fake := t.TempDir()
	for _, name := range []string{"swift", "xcodebuild"} {
		script := "#!/bin/sh\necho \"fake " + name + ": $*\"\n"
		if err := os.WriteFile(filepath.Join(fake, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return shimDir, fake
}

// codexTestDarwin enables the macOS-only grants whatever the host and pins
// the install directory BASH_ENV resolves under, returning it.
func codexTestDarwin(t *testing.T) string {
	t.Helper()
	prev := codexHostOS
	codexHostOS = "darwin"
	t.Cleanup(func() { codexHostOS = prev })
	install := t.TempDir()
	t.Setenv("MUXCODE_INSTALL_DIR", install)
	return install
}

// goTelemetryOff writes Go's telemetry mode "off" under the current HOME's
// config dir. Under a fresh HOME, the `go env` that build and test launch args
// run (goToolchainRoots) otherwise starts a detached telemetry child that keeps
// writing $HOME's config dir after go returns, recreating files under the test's
// temp dir — usually after t.TempDir's cleanup, leaving a tree behind; twice in
// 87 suite runs during it, failing "directory not empty" (MUX-229). With "off",
// go opens no counters and starts no child; the probe itself still runs.
func goTelemetryOff(t *testing.T) {
	t.Helper()
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	dir := filepath.Join(cfg, "go", "telemetry")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("off"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCodexTestHomeStartsNoGoTelemetry: a codexTestHome test that runs the
// real `go env` probe leaves no telemetry state under its HOME — no local dir,
// where a fresh HOME's go writes counters and from which it starts the
// detached child that raced t.TempDir's cleanup (MUX-229). Without
// goTelemetryOff the local dir exists the moment go returns.
func TestCodexTestHomeStartsNoGoTelemetry(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not on PATH: the probe this guards never runs")
	}
	codexTestHome(t)
	if roots := goToolchainRoots(); len(roots) == 0 {
		t.Fatal("goToolchainRoots returned nothing: the real go env probe did not run")
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(cfg, "go", "telemetry", "local")
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Errorf("go wrote telemetry under the test HOME (%s): the child that outlives the test is started", local)
	}
}

// argsFor builds launch args for a role on the workspace-write opt-out — the
// road every per-role grant lives on — with model env cleared, so the
// assertions see only sandbox flags.
func (p *CodexProvider) argsFor(t *testing.T, role string) []string {
	t.Helper()
	t.Setenv("MUXCODE_CODEX_SANDBOX", codexSandboxWorkspaceWrite)
	t.Setenv(roleCodexSandboxEnvVar(role), "")
	t.Setenv(RoleModelEnvVar(role), "")
	_, args := p.BuildExecArgs(&LaunchConfig{Role: role, CLI: "codex"})
	return args
}

// codexTestHome points HOME at a temp dir with the lifecycle-log, XDG state and
// bus-base overrides cleared, so the state roots resolve under it and no real
// home is touched. Go telemetry is turned off for that home (goTelemetryOff).
func codexTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	goTelemetryOff(t)
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv(BusDirBaseEnv, "")
	t.Setenv(GlobalMemoryDirEnv, "")
	t.Setenv(MemoryDirEnv, filepath.Join(home, "project", ".muxcode", "memory"))
	saved := busDirOverride
	ResetBusDirBase()
	t.Cleanup(func() { busDirOverride = saved })
	return home
}

func codexStateDirs(home string) []string {
	return []string{
		filepath.Join(home, ".config", "muxcode", "logs"),
		filepath.Join(home, ".config", "muxcode", "memory"),
		filepath.Join(home, ".local", "state", "muxcode", "bus"),
		filepath.Join(home, "project", ".muxcode", "memory"),
	}
}

// assertOnlyStateRoots fails unless the --add-dir grants are exactly muxcode's
// state directories under home.
func assertOnlyStateRoots(t *testing.T, role string, args []string, home string) {
	t.Helper()
	want := map[string]bool{}
	for _, dir := range codexStateDirs(home) {
		want[mustResolve(t, dir)] = true
	}
	var got []string
	for i, arg := range args {
		if arg == "--add-dir" && i+1 < len(args) {
			got = append(got, args[i+1])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s: --add-dir grants = %v, want exactly %d state roots", role, got, len(want))
		return
	}
	for _, dir := range got {
		if !want[dir] {
			t.Errorf("%s: unexpected writable root %q (want only state roots)", role, dir)
		}
	}
}

func TestCodexBuildExecArgs_WithModel(t *testing.T) {
	p := &CodexProvider{}
	t.Setenv(RoleModelEnvVar("review"), "") // clear generic model env var
	t.Setenv("MUXCODE_REVIEW_CODEX_MODEL", "o3")

	cfg := &LaunchConfig{Role: "review", CLI: "codex"}
	binary, args := p.BuildExecArgs(cfg)

	if binary != "codex" {
		t.Errorf("binary = %q, want codex", binary)
	}
	// Should have -m o3
	hasModel := false
	for i, arg := range args {
		if arg == "-m" && i+1 < len(args) && args[i+1] == "o3" {
			hasModel = true
		}
	}
	if !hasModel {
		t.Errorf("missing -m o3 in args: %v", args)
	}
}

// --- ClassifyPane ---

func TestCodexClassifyPane(t *testing.T) {
	p := &CodexProvider{}

	tests := []struct {
		name    string
		content string
		want    PaneState
	}{
		{"tui_box_drawing", "╭─ codex prompt ─╮", PaneIdle},
		{"codex_text", "codex -a never", PaneIdle},
		{"codex_uppercase", "Codex is ready", PaneIdle},
		{"error", "ERROR: codex CLI not found in PATH", PaneNotReady},
		{"fatal", "FATAL: authentication failed", PaneNotReady},
		{"empty", "", PaneNotReady},
		{"loading", "Starting...", PaneNotReady},
		{"trust_prompt_live", codexTrustPromptPane, PaneTrustPrompt},
		{"trust_prompt_scrolled_past_composer", codexComposerPane, PaneIdle},
		{"trust_text_quoted_in_output", codexBanner + "• The prompt said: Do you trust the contents of this directory?\n› Ask Codex to do anything\n", PaneIdle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := p.ClassifyPane(tt.content); got != tt.want {
				t.Errorf("ClassifyPane(%q) = %d, want %d", tt.content, got, tt.want)
			}
		})
	}
}

// --- AcceptStartup ---

func TestCodexAcceptStartup(t *testing.T) {
	p := &CodexProvider{}

	if !p.AcceptStartup("session", "session:review.1", PaneIdle) {
		t.Error("AcceptStartup should return true when PaneIdle")
	}
	if p.AcceptStartup("session", "session:review.1", PaneNotReady) {
		t.Error("AcceptStartup should return false when PaneNotReady")
	}
}

// --- Compact ---

func TestCodexCompact_NoOp(t *testing.T) {
	p := &CodexProvider{}
	err := p.Compact("session", "review", "session:review.1")
	if err != nil {
		t.Errorf("Compact should be no-op, got error: %v", err)
	}
}

// --- DetectTaskCompletion ---

func TestCodexDetectTaskCompletion_BusReplySuccess(t *testing.T) {
	p := &CodexProvider{}

	pane := `Running code review...
Review complete: 3 findings
$ muxcode send edit response "Review done: 3 findings"
Sent response:response to edit`

	completed, errored, summary := p.DetectTaskCompletion("session", "review", pane)
	if !completed {
		t.Error("expected completed=true for bus reply output")
	}
	if errored {
		t.Error("expected errored=false for successful bus reply")
	}
	if !strings.Contains(summary, "3 findings") {
		t.Errorf("summary should contain preceding content, got: %q", summary)
	}
}

func TestCodexDetectTaskCompletion_BusReplyError(t *testing.T) {
	p := &CodexProvider{}

	pane := `Running build...
compilation failed
$ muxcode send edit response "Build failed: compilation errors"
Sent error:response to edit`

	completed, errored, summary := p.DetectTaskCompletion("session", "review", pane)
	if !completed {
		t.Error("expected completed=true for bus error reply")
	}
	if !errored {
		t.Error("expected errored=true for error reply")
	}
	if !strings.Contains(summary, "compilation failed") {
		t.Errorf("summary should contain preceding content, got: %q", summary)
	}
}

func TestCodexDetectTaskCompletion_TUIPromptReappears(t *testing.T) {
	p := &CodexProvider{}

	pane := `Running review...
Found 3 issues in provider_codex.go
›`

	completed, errored, summary := p.DetectTaskCompletion("session", "review", pane)
	if !completed {
		t.Error("expected completed=true when TUI prompt reappears")
	}
	if errored {
		t.Error("expected errored=false")
	}
	if !strings.Contains(summary, "3 issues") {
		t.Errorf("summary should contain preceding content, got: %q", summary)
	}
}

func TestCodexDetectTaskCompletion_IntermediateOutput_NoFalsePositive(t *testing.T) {
	p := &CodexProvider{}

	// "Done", "completed", "Applied", "✓" in intermediate output should NOT
	// trigger false completion — only explicit markers count.
	pane := `Applied patch to file1.go
Done with step 1
✓ completed step 2
Processing step 3...`

	completed, _, _ := p.DetectTaskCompletion("session", "review", pane)
	if completed {
		t.Error("expected completed=false — intermediate tokens should not trigger completion")
	}
}

func TestCodexDetectTaskCompletion_ActiveSpinner(t *testing.T) {
	p := &CodexProvider{}

	pane := `Running analysis...
⠋ Processing files...`

	completed, _, _ := p.DetectTaskCompletion("session", "review", pane)
	if completed {
		t.Error("expected completed=false when spinner is active")
	}
}

func TestCodexDetectTaskCompletion_Empty(t *testing.T) {
	p := &CodexProvider{}
	completed, errored, summary := p.DetectTaskCompletion("session", "review", "")
	if completed || errored || summary != "" {
		t.Error("empty pane should return all zero values")
	}
}

func TestCodexDetectTaskCompletion_NoMarker(t *testing.T) {
	p := &CodexProvider{}

	pane := `codex -a never
Loading project...`

	completed, _, _ := p.DetectTaskCompletion("session", "review", pane)
	if completed {
		t.Error("expected completed=false when no completion marker")
	}
}

func TestCodexDetectTaskCompletion_BusReplyAfterSuccess(t *testing.T) {
	p := &CodexProvider{}

	// Bus reply after successful work — the "Sent" line triggers completion
	pane := `Tests: 42 passed, 0 failed
✓ All checks passed
$ muxcode send edit response "All 42 tests passed"
Sent response:response to edit`

	completed, errored, _ := p.DetectTaskCompletion("session", "review", pane)
	if !completed {
		t.Error("expected completed=true")
	}
	if errored {
		t.Error("expected errored=false for successful reply")
	}
}

// --- Model resolution ---

func TestRoleCodexModelEnvVar(t *testing.T) {
	tests := []struct {
		role string
		want string
	}{
		{"review", "MUXCODE_REVIEW_CODEX_MODEL"},
		{"build", "MUXCODE_BUILD_CODEX_MODEL"},
		{"commit", "MUXCODE_COMMIT_CODEX_MODEL"},
		{"git", "MUXCODE_COMMIT_CODEX_MODEL"},
		{"deploy", "MUXCODE_DEPLOY_CODEX_MODEL"},
	}
	for _, tt := range tests {
		t.Run(tt.role, func(t *testing.T) {
			if got := RoleCodexModelEnvVar(tt.role); got != tt.want {
				t.Errorf("RoleCodexModelEnvVar(%q) = %q, want %q", tt.role, got, tt.want)
			}
		})
	}
}

func TestRoleCodexModelDefault(t *testing.T) {
	tests := []struct {
		role string
		want string
	}{
		{"review", "gpt-6.2-astra"},
		{"analyze", "gpt-6.2-sol"},
		{"research", "gpt-6.2-sol"},
		{"commit", "gpt-6.2-sol"},
		{"build", "gpt-6.1-terra"},
		{"test", "gpt-6.1-terra"},
		{"watch", "gpt-6.1-terra"},
	}
	for _, tt := range tests {
		t.Run(tt.role, func(t *testing.T) {
			if got := RoleCodexModelDefault(tt.role); got != tt.want {
				t.Errorf("RoleCodexModelDefault(%q) = %q, want %q", tt.role, got, tt.want)
			}
		})
	}
}

func TestResolveCodexModel_Default(t *testing.T) {
	t.Setenv(RoleModelEnvVar("review"), "") // clear generic model env var
	t.Setenv("MUXCODE_REVIEW_CODEX_MODEL", "")
	t.Setenv("MUXCODE_CODEX_MODEL", "")

	model := resolveCodexModel("review")
	if model != "gpt-6.2-astra" {
		t.Errorf("model = %q, want gpt-6.2-astra", model)
	}
}

func TestResolveCodexModel_PerRole(t *testing.T) {
	t.Setenv(RoleModelEnvVar("review"), "") // clear generic model env var
	t.Setenv("MUXCODE_REVIEW_CODEX_MODEL", "o3")

	model := resolveCodexModel("review")
	if model != "o3" {
		t.Errorf("model = %q, want o3", model)
	}
}

func TestResolveCodexModel_Global(t *testing.T) {
	t.Setenv(RoleModelEnvVar("review"), "") // clear generic model env var
	t.Setenv("MUXCODE_REVIEW_CODEX_MODEL", "")
	t.Setenv("MUXCODE_CODEX_MODEL", "gpt-4.1")

	model := resolveCodexModel("review")
	if model != "gpt-4.1" {
		t.Errorf("model = %q, want gpt-4.1", model)
	}
}

// --- WriteAgentConfig ---

func TestWriteCodexAgentConfig(t *testing.T) {
	dir := t.TempDir()
	oldDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(oldDir)

	err := writeCodexAgentConfig("review", false)
	if err != nil {
		t.Fatalf("writeCodexAgentConfig failed: %v", err)
	}

	// Repo root: .codex/AGENTS.md (not per-role subdirectory)
	path := filepath.Join(".codex", "AGENTS.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}

	content := string(data)

	if !strings.Contains(content, "MuxCode Agent Instructions") {
		t.Error("missing header")
	}
	if !strings.Contains(content, "muxcode send") {
		t.Error("missing bus command reference")
	}
	if !strings.Contains(content, "edit") {
		t.Error("missing edit target")
	}
}

func TestWriteAgentConfig_CodexDispatch(t *testing.T) {
	dir := t.TempDir()
	oldDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(oldDir)
	SetBusDirBase(t.TempDir()) // WriteAgentConfig also decides the hook road: keep its marker off the live bus
	defer ResetBusDirBase()

	codex := &CodexProvider{}
	if err := codex.WriteAgentConfig("review"); err != nil {
		t.Errorf("Codex WriteAgentConfig: %v", err)
	}

	// Should create .codex/AGENTS.md at repo root (not per-role subdirectory)
	agentsPath := filepath.Join(".codex", "AGENTS.md")
	if _, err := os.Stat(agentsPath); err != nil {
		t.Error("Codex WriteAgentConfig should create .codex/AGENTS.md")
	}

	// Content should include role name and reply protocol
	data, _ := os.ReadFile(agentsPath)
	content := string(data)
	if !strings.Contains(content, "**review**") {
		t.Error("AGENTS.md should mention the role name")
	}
	if !strings.Contains(content, "CRITICAL: Reply Protocol") {
		t.Error("AGENTS.md should include reply protocol instructions")
	}

	// Should NOT create .opencode/ or .claude/ directories
	if _, err := os.Stat(filepath.Join(".opencode", "agents")); err == nil {
		t.Error("Codex WriteAgentConfig should not create .opencode/ files")
	}
	if _, err := os.Stat(filepath.Join(".claude", "agents")); err == nil {
		t.Error("Codex WriteAgentConfig should not create .claude/ files")
	}
}

// --- Config coexistence ---

func TestConfigCoexistence_AllThreeProviders(t *testing.T) {
	dir := t.TempDir()
	oldDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(oldDir)

	// Create Claude agent dir
	claudeDir := filepath.Join(".claude", "agents")
	os.MkdirAll(claudeDir, 0o755)
	os.WriteFile(filepath.Join(claudeDir, "code-editor.md"), []byte("# Claude edit\n"), 0o644)

	// Generate OpenCode agent config
	if err := writeOpenCodeAgentConfig("build"); err != nil {
		t.Fatalf("writeOpenCodeAgentConfig: %v", err)
	}

	// Generate Codex agent config
	if err := writeCodexAgentConfig("review", false); err != nil {
		t.Fatalf("writeCodexAgentConfig: %v", err)
	}

	// All three directories should coexist
	if _, err := os.Stat(filepath.Join(".claude", "agents", "code-editor.md")); err != nil {
		t.Error("Claude agent file missing")
	}
	if _, err := os.Stat(filepath.Join(".opencode", "agents", "build.md")); err != nil {
		t.Error("OpenCode agent file missing")
	}
	if _, err := os.Stat(filepath.Join(".codex", "AGENTS.md")); err != nil {
		t.Error("Codex .codex/AGENTS.md missing")
	}

	// Claude file should be unmodified
	data, _ := os.ReadFile(filepath.Join(".claude", "agents", "code-editor.md"))
	if string(data) != "# Claude edit\n" {
		t.Error("Claude agent file was modified")
	}
}

func TestWriteCodexAgentConfig_LastWriterWins(t *testing.T) {
	dir := t.TempDir()
	oldDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(oldDir)

	agentsPath := filepath.Join(".codex", "AGENTS.md")

	// Write config for review first
	if err := writeCodexAgentConfig("review", false); err != nil {
		t.Fatalf("writeCodexAgentConfig(review): %v", err)
	}
	reviewData, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read AGENTS.md after review write: %v", err)
	}
	if !strings.Contains(string(reviewData), "**review**") {
		t.Error("AGENTS.md should mention review role after first write")
	}
	if !strings.Contains(string(reviewData), "muxcode send") {
		t.Error("AGENTS.md missing bus commands")
	}

	// Write config for build — should overwrite review content
	if err := writeCodexAgentConfig("build", false); err != nil {
		t.Fatalf("writeCodexAgentConfig(build): %v", err)
	}
	buildData, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read AGENTS.md after build write: %v", err)
	}
	if !strings.Contains(string(buildData), "**build**") {
		t.Error("AGENTS.md should mention build role after second write")
	}
	// Last writer wins — review content should be replaced
	if strings.Contains(string(buildData), "**review**") {
		t.Error("AGENTS.md should not contain review role after build overwrite")
	}

	// The per-role file survives the shared file's overwrite — the 2026-10-05
	// test agent that read review's shared copy needed exactly this.
	reviewOwn, err := os.ReadFile(filepath.Join(CodexAgentConfigDir("review"), "AGENTS.md"))
	if err != nil {
		t.Fatalf("read review's own AGENTS.md: %v", err)
	}
	if !strings.Contains(string(reviewOwn), "**review**") || strings.Contains(string(reviewOwn), "**build**") {
		t.Error("review's own AGENTS.md must keep review's instructions after build writes")
	}
	if id := CodexRoleIdentity("test"); !strings.Contains(id, "**test**") || !strings.Contains(id, filepath.Join(".codex", "test", "AGENTS.md")) {
		t.Errorf("CodexRoleIdentity(test) = %q, want the role and its own file", id)
	}
}

func TestCodexAgentConfigDir(t *testing.T) {
	if got := CodexAgentConfigDir("review"); got != filepath.Join(".codex", "review") {
		t.Errorf("CodexAgentConfigDir(review) = %q, want .codex/review", got)
	}
	if got := CodexAgentConfigDir("build"); got != filepath.Join(".codex", "build") {
		t.Errorf("CodexAgentConfigDir(build) = %q, want .codex/build", got)
	}
}

// --- Mixed provider status ---

func TestAgentStatus_CodexProvider(t *testing.T) {
	SetBusDirBase(t.TempDir()) // isolate from live session override files
	defer ResetBusDirBase()
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_REVIEW_CLI", "codex")
	session := t.TempDir()

	status := GetAgentStatus(session, "review")
	if status.Provider != "codex" {
		t.Errorf("review provider = %q, want codex", status.Provider)
	}
}

func TestAgentStatus_MixedWithCodex(t *testing.T) {
	SetBusDirBase(t.TempDir()) // isolate from live session override files
	defer ResetBusDirBase()
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_EDIT_CLI", "")
	t.Setenv("MUXCODE_BUILD_CLI", "opencode")
	t.Setenv("MUXCODE_REVIEW_CLI", "codex")
	t.Setenv("MUXCODE_TEST_CLI", "local")
	session := t.TempDir()

	statuses := GetAllAgentStatus(session)
	providerMap := make(map[string]string)
	for _, s := range statuses {
		providerMap[s.Role] = s.Provider
	}

	if providerMap["edit"] != "claude" {
		t.Errorf("edit provider = %q, want claude", providerMap["edit"])
	}
	if providerMap["build"] != "opencode" {
		t.Errorf("build provider = %q, want opencode", providerMap["build"])
	}
	if providerMap["review"] != "codex" {
		t.Errorf("review provider = %q, want codex", providerMap["review"])
	}
	if providerMap["test"] != "local" {
		t.Errorf("test provider = %q, want local", providerMap["test"])
	}
}

// --- Hook gating ---

func TestSupportsHooks_CodexFalse(t *testing.T) {
	providers := map[string]Provider{
		"claude":   &ClaudeCodeProvider{},
		"opencode": &OpenCodeProvider{},
		"codex":    &CodexProvider{},
		"local":    &LocalProvider{},
	}

	for name, p := range providers {
		expectHooks := name == "claude"
		if p.SupportsHooks() != expectHooks {
			t.Errorf("%s.SupportsHooks() = %v, want %v", name, p.SupportsHooks(), expectHooks)
		}
	}
}

// --- SendWakeUp ---

func TestCodexWakeUp_NoTmux(t *testing.T) {
	// SendWakeUp tries send-keys — should fail gracefully without tmux session
	p := &CodexProvider{}
	// Should not panic
	_ = p.SendWakeUp("nonexistent-session", "review", false)
}

// --- IsIdle ---

func TestCodexIsIdle_AlwaysFalse(t *testing.T) {
	// TUI mode always returns false for IsIdle
	p := &CodexProvider{}
	if p.IsIdle("nonexistent-session", "review") {
		t.Error("IsIdle should always return false for TUI mode")
	}
}
