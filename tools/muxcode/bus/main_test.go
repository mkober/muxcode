package bus

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain redirects lifecycle logging into a temp dir for the whole package.
//
// Lifecycle logging is a side effect of a great many code paths under test, and
// it writes one persistent file per session name into ~/.config/muxcode/logs.
// Tests use synthetic session names ("test-cron-exec", "test-<random>"), so a
// full run deposits thousands of stray log files in the user's real install —
// 41,789 of them had accumulated before this redirect existed.
//
// CODEX_HOME is redirected for the same reason: a Codex launch path records
// its working directory as trusted in $CODEX_HOME/config.toml
// (EnsureCodexProjectTrust), which must never be the user's real one.
//
// XDG_STATE_HOME is redirected so a test that resolves a bus directory without
// SetBusDirBase lands in this temp root, never the real ~/.local/state/muxcode
// (MUX-208) — the same leak MUX-137 found against /tmp.
//
// BUS_MEMORY_DIR is redirected because MemoryDir's default is the relative
// .muxcode/memory: an Init(session, "") or a memory write that pins nothing
// otherwise lands in the package source tree (MUX-137).
//
// BUS_GLOBAL_MEMORY_DIR is redirected because Init creates the global memory
// directory and ReadContext and search read it; unpinned, that is the real
// ~/.config/muxcode/memory (MUX-224).
//
// The gate authority reads fixed paths (the cwd's .muxcode/config and the real
// home config), so it is pinned to none: a user's own
// MUXCODE_GATE_AUTHORITY_ROLES grant would otherwise flip every test that
// expects an agent refused. Tests needing a value use pinGateAuthorityConfig.
//
// Under orphanReceiptEnv the binary runs no tests: it is the reparented
// receipt writer runOrphanReceiptWriter describes. Under ownerHolderEnv it is
// the owner-lock holder runOwnerHolder describes.
func TestMain(m *testing.M) {
	if spec := os.Getenv(orphanReceiptEnv); spec != "" {
		runOrphanReceiptWriter(spec)
		os.Exit(0)
	}
	if spec := os.Getenv(ownerHolderEnv); spec != "" {
		runOwnerHolder(spec)
		os.Exit(0)
	}
	gateAuthorityConfigPaths = func() []string { return nil }
	codexOnPath = func() bool { return false }
	dir, err := os.MkdirTemp("", "muxcode-lifecycle-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", dir)
	os.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))
	os.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	os.Setenv("BUS_MEMORY_DIR", filepath.Join(dir, "memory"))
	os.Setenv(GlobalMemoryDirEnv, filepath.Join(dir, "global-memory"))

	code := m.Run()

	// Explicit cleanup: os.Exit does not run deferred functions.
	os.RemoveAll(dir)
	os.Exit(code)
}
