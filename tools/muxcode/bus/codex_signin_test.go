package bus

import (
	"bytes"
	"strings"
	"testing"
)

// signInFixture pins the Codex seams: signedIn is the answer before a login,
// and a login that runs flips it to loginWorks.
type signInFixture struct {
	signedIn   bool
	loginWorks bool
	logins     int
}

func (f *signInFixture) install(t *testing.T) {
	t.Helper()
	prevStatus, prevLogin := codexSignedIn, codexLogin
	codexSignedIn = func() bool { return f.signedIn }
	codexLogin = func() error {
		f.logins++
		f.signedIn = f.loginWorks
		return nil
	}
	t.Cleanup(func() { codexSignedIn, codexLogin = prevStatus, prevLogin })

	SetBusDirBase(t.TempDir())
	t.Cleanup(ResetBusDirBase)
	t.Setenv("MUXCODE_AGENT_CLI", "")
	t.Setenv("MUXCODE_EDIT_CLI", "claude")
	t.Setenv("MUXCODE_BUILD_CLI", "codex")
	t.Setenv("MUXCODE_REVIEW_CLI", "codex")
}

var signInRoles = []string{"edit", "build", "review"}

func TestEnsureCodexSignIn(t *testing.T) {
	tests := []struct {
		name        string
		fixture     signInFixture
		roles       []string
		answer      string
		interactive bool
		wantOK      bool
		wantLogins  int
		wantPrompt  bool
		wantWarning bool
	}{
		{name: "signed in asks nothing", fixture: signInFixture{signedIn: true}, roles: signInRoles, interactive: true, wantOK: true},
		{name: "no codex role asks nothing", roles: []string{"edit"}, interactive: true, wantOK: true},
		{name: "enter signs in", fixture: signInFixture{loginWorks: true}, roles: signInRoles, answer: "\n", interactive: true, wantOK: true, wantLogins: 1, wantPrompt: true},
		{name: "yes signs in", fixture: signInFixture{loginWorks: true}, roles: signInRoles, answer: "y\n", interactive: true, wantOK: true, wantLogins: 1, wantPrompt: true},
		{name: "closed stdin declines", fixture: signInFixture{loginWorks: true}, roles: signInRoles, answer: "", interactive: true, wantPrompt: true, wantWarning: true},
		{name: "declined warns", roles: signInRoles, answer: "n\n", interactive: true, wantPrompt: true, wantWarning: true},
		{name: "failed login warns", roles: signInRoles, answer: "y\n", interactive: true, wantLogins: 1, wantPrompt: true, wantWarning: true},
		{name: "no terminal warns without asking", fixture: signInFixture{loginWorks: true}, roles: signInRoles, answer: "y\n", wantWarning: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.fixture
			f.install(t)
			var out bytes.Buffer

			ok := EnsureCodexSignIn(tt.roles, strings.NewReader(tt.answer), &out, tt.interactive)

			if ok != tt.wantOK {
				t.Errorf("ok = %v, want %v", ok, tt.wantOK)
			}
			if f.logins != tt.wantLogins {
				t.Errorf("codex login ran %d times, want %d", f.logins, tt.wantLogins)
			}
			if got := strings.Contains(out.String(), "Sign in now?"); got != tt.wantPrompt {
				t.Errorf("prompt shown = %v, want %v\n%s", got, tt.wantPrompt, out.String())
			}
			warned := strings.Contains(out.String(), "Warning: Codex is not signed in — build, review will fail")
			if warned != tt.wantWarning {
				t.Errorf("warning naming build, review = %v, want %v\n%s", warned, tt.wantWarning, out.String())
			}
		})
	}
}

func TestSessionRolesAddsResearchWithPlan(t *testing.T) {
	if got := strings.Join(sessionRoles([]string{"plan", "edit"}), " "); got != "plan edit research" {
		t.Errorf("with plan = %q, want %q", got, "plan edit research")
	}
	if got := strings.Join(sessionRoles([]string{"edit", "build"}), " "); got != "edit build" {
		t.Errorf("without plan = %q, want %q", got, "edit build")
	}
}
