package bus

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// codexSignedIn reports whether the installed codex holds credentials:
// `codex login status` exits 0 signed in and 1 otherwise (codex-cli 0.174).
var codexSignedIn = func() bool {
	return exec.Command("codex", "login", "status").Run() == nil
}

// codexLogin runs Codex's interactive sign-in on the caller's terminal.
var codexLogin = func() error {
	cmd := exec.Command("codex", "login")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// codexRolesOf returns the roles among the given ones that launch on Codex.
func codexRolesOf(roles []string) []string {
	var out []string
	for _, role := range roles {
		if ResolveProviderCLI(role) == "codex" {
			out = append(out, role)
		}
	}
	return out
}

// EnsureCodexSignIn offers the Codex sign-in when any of roles launches on
// Codex and it holds no credentials, and reports whether Codex is usable for
// them afterwards (true when no role uses it). An agent on a signed-out Codex
// launches into a healthy-looking pane and fails on its first request, so the
// question is asked once, before any agent starts.
//
// It never changes a role's provider: a declined or failed sign-in, and a
// caller with nobody at the terminal (interactive false, where nothing is
// read from in), get a warning on out naming the roles and both remedies.
// An answer that ends without a newline is a closed stdin, not Enter, and
// declines: /dev/null passes the terminal check, and an unattended launch
// must never start an interactive login.
func EnsureCodexSignIn(roles []string, in io.Reader, out io.Writer, interactive bool) bool {
	affected := codexRolesOf(roles)
	if len(affected) == 0 || codexSignedIn() {
		return true
	}
	names := strings.Join(affected, ", ")
	if interactive {
		fmt.Fprintf(out, "  %sCodex is not signed in%s — used by: %s\n", ColorYellow, ColorReset, names)
		fmt.Fprint(out, "  Sign in now? [Y/n] ")
		answer, err := bufio.NewReader(in).ReadString('\n')
		if err != nil {
			answer = "n"
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "y", "yes":
			if err := codexLogin(); err != nil {
				fmt.Fprintf(out, "  codex login: %v\n", err)
			}
			if codexSignedIn() {
				fmt.Fprintf(out, "  %s✓ Codex signed in%s\n", ColorGreen, ColorReset)
				return true
			}
		}
	}
	fmt.Fprintf(out, "  Warning: Codex is not signed in — %s will fail on the first request. Run `codex login`, or set MUXCODE_<ROLE>_CLI=claude.\n", names)
	return false
}

// sessionRoles returns the roles a session with these windows can launch: one
// per window, plus research, which the plan window hosts by mode cycling.
func sessionRoles(windows []string) []string {
	roles := append([]string(nil), windows...)
	for _, w := range windows {
		if w == "plan" {
			roles = append(roles, "research")
		}
	}
	return roles
}

// stdinIsTerminal reports whether a person can answer a prompt on stdin.
func stdinIsTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
