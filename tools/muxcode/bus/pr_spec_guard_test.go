package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const prGuardSession = "prguardtest"

// prGuardRepo is a scratch git checkout on branch holding the given spec files,
// with BUS_SESSION pointing at a fresh bus dir that holds no active spec.
func prGuardRepo(t *testing.T, branch string, files map[string]string) string {
	t.Helper()
	isolateLifecycle(t)
	repo := t.TempDir()
	runTestGit(t, repo, nil, "init", "-b", branch)
	for rel, body := range files {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, repo, nil, "commit", "--allow-empty", "-m", "seed")
	t.Setenv("BUS_SESSION", prGuardSession)
	bd := BusDir(prGuardSession)
	if err := os.MkdirAll(bd, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(bd) })
	return repo
}

// prGuardRows returns the details of prGuardSession's lifecycle rows for event.
func prGuardRows(t *testing.T, event string) []string {
	t.Helper()
	rows, err := ReadLifecycleLog(prGuardSession)
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, r := range rows {
		if r.Event == event {
			details = append(details, r.Detail)
		}
	}
	return details
}

const openDraft = "# X\n## Implementation\n### Phase 1: A\n- [x] a\n- [ ] still open\n## Status\n\nIn Progress\n"

// MUX-252 Decision 1: a `gh pr create` on a branch whose spec is in drafts/ is
// refused, naming the spec, its open count, the open item and the remedy, with
// one pr-spec-refused row.
func TestCheckPRSpecGuard_RefusesADraft(t *testing.T) {
	repo := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	d := CheckPRSpecGuard("commit", "cd "+repo+" && gh pr create --base main --title 'MUX-7 x' --body b")
	if d == nil || !d.Blocked {
		t.Fatal("a PR on a branch whose spec is in drafts/ was not refused")
	}
	for _, want := range []string{"docs/requirements/drafts/MUX-7-x.md", "1 open item", "still open", "Close the spec out", "muxcode pr-override MUX-7-x"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("refusal %q does not name %q", d.Reason, want)
		}
	}
	if rows := prGuardRows(t, "pr-spec-refused"); len(rows) != 1 || !strings.Contains(rows[0], "MUX-7-x") || !strings.Contains(rows[0], "1 open") {
		t.Errorf("pr-spec-refused rows: %q", rows)
	}
}

// Negative controls: a closed-out spec, a branch with no spec and a command
// that creates no PR all pass, writing no row.
func TestCheckPRSpecGuard_Passes(t *testing.T) {
	repo := prGuardRepo(t, "MUX-8-done", map[string]string{
		"docs/requirements/completed/MUX-8-done.md": "# Y\n- [x] a\n",
		"docs/requirements/drafts/MUX-9-other.md":   openDraft,
	})
	for _, cmd := range []string{
		"cd " + repo + " && gh pr create --title t --body b",
		"cd " + repo + " && gh pr view",
		"cd " + repo + " && git push origin MUX-8-done",
		"cd " + repo + " && gh pr create --head MUX-8-done --title t --body b",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d != nil {
			t.Errorf("%q refused: %s", cmd, d.Reason)
		}
	}
	if d := CheckPRSpecGuard("commit", "cd "+repo+" && gh pr create --head MUX-9-other --title t --body b"); d == nil || !d.Blocked {
		t.Error("--head naming a branch other than the checkout's passed")
	}
	if rows := prGuardRows(t, "pr-spec-refused"); len(rows) != 1 {
		t.Errorf("pr-spec-refused rows %q, want only the --head refusal", rows)
	}
}

// Reading R4: the override is the user's (or edit relaying the user), names one
// branch, is spent by the PR it allows, and is never granted to the commit
// agent.
func TestPROverride_SingleUseAndUserOnly(t *testing.T) {
	repo := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	cmd := "cd " + repo + " && gh pr create --title t --body b"

	for _, actor := range []string{"commit", "build", ActorUnknown, "claude"} {
		if err := GrantPROverride(prGuardSession, "MUX-7-x", actor); err == nil {
			t.Errorf("%s was allowed to grant an override", actor)
		}
	}
	if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
		t.Fatal("a refused grant let the PR through")
	}
	if err := GrantPROverride(prGuardSession, "MUX-7-x", ActorUser); err != nil {
		t.Fatal(err)
	}
	if d := CheckPRSpecGuard("commit", cmd); d != nil {
		t.Fatalf("the user's override did not let the PR through: %s", d.Reason)
	}
	if rows := prGuardRows(t, "pr-override-spent"); len(rows) != 1 || !strings.Contains(rows[0], "granted") || !strings.Contains(rows[0], ActorUser) {
		t.Errorf("pr-override-spent rows: %q", rows)
	}
	if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
		t.Error("a second PR on the branch went through on a spent override")
	}
	if err := GrantPROverride(prGuardSession, "MUX-9-elsewhere", "edit"); err != nil {
		t.Fatal(err)
	}
	if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
		t.Error("another branch's override let this branch's PR through")
	}
	if rows := prGuardRows(t, "pr-override-refused"); len(rows) != 4 {
		t.Errorf("pr-override-refused rows %d, want one per refused grant", len(rows))
	}
}

// Every create in a call is judged: a passing first create cannot carry a
// draft second one, one override covers one create, and a refused call spends
// no override.
func TestCheckPRSpecGuard_CompoundCalls(t *testing.T) {
	x := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	done := gitRepoWith(t, "MUX-8-done", map[string]string{"docs/requirements/completed/MUX-8-done.md": "# Y\n- [x] a\n"})
	other := gitRepoWith(t, "MUX-9-other", map[string]string{"docs/requirements/drafts/MUX-9-other.md": openDraft})
	create := func(dir string) string { return "cd " + dir + " && gh pr create -t a -b b" }
	if d := CheckPRSpecGuard("commit", create(done)+"; "+create(other)); d == nil || !d.Blocked {
		t.Error("a draft second create passed behind a closed-out first one")
	}
	if err := GrantPROverride(prGuardSession, "MUX-9-other", ActorUser); err != nil {
		t.Fatal(err)
	}
	if d := CheckPRSpecGuard("commit", create(other)+"; gh pr create -t c -b d"); d == nil || !d.Blocked {
		t.Error("one override let two creates through")
	}
	if d := CheckPRSpecGuard("commit", create(other)+" && "+create(x)); d == nil || !d.Blocked {
		t.Error("a create with no override passed beside one with an override")
	}
	if !hasPROverride(prGuardSession, "MUX-9-other") || len(prGuardRows(t, "pr-override-spent")) != 0 {
		t.Fatal("a refused call spent the override")
	}
	if d := CheckPRSpecGuard("commit", create(done)+"; "+create(other)); d != nil {
		t.Errorf("closed-out plus overridden creates refused: %s", d.Reason)
	}
	if hasPROverride(prGuardSession, "MUX-9-other") || len(prGuardRows(t, "pr-override-spent")) != 1 {
		t.Error("the passing call did not spend exactly the one override")
	}
}

// --head is decoded as the shell would: on a checkout of main, every quoting
// of another branch is refused and an expansion is refused as unreadable,
// while every quoting of main itself passes.
func TestCheckPRSpecGuard_HeadQuoting(t *testing.T) {
	repo := prGuardRepo(t, "main", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	cd := "cd " + repo + " && gh pr create -t a -b b "
	for _, head := range []string{`--head MUX-7-x`, `--head "MUX-7-x"`, `--head 'MUX-7-x'`, `--head="MUX-7-x"`, `-H MUX-7-x`, `-H"MUX-7-x"`, `--head me:MUX-7-x`, `--head "$BRANCH"`, "--head `git branch`"} {
		if d := CheckPRSpecGuard("commit", cd+head); d == nil || !d.Blocked {
			t.Errorf("%s passed — it names another branch, or cannot be read", head)
		}
	}
	for _, head := range []string{`--head "main"`, `--head 'main'`, `-H"main"`, `--head me:main`} {
		if d := CheckPRSpecGuard("commit", cd+head); d != nil {
			t.Errorf("control: %s names the checked-out branch, refused: %s", head, d.Reason)
		}
	}
}

// Copilot 4807363815: the spec is read from the checkout's tree, so a --head
// naming another branch is refused whatever that branch's spec, even when the
// checkout's own spec is closed out; on a detached HEAD any --head is refused.
func TestCheckPRSpecGuard_HeadMustBeTheCheckout(t *testing.T) {
	repo := prGuardRepo(t, "main", map[string]string{"docs/requirements/completed/MUX-8-done.md": "# Y\n- [x] a\n"})
	runTestGit(t, repo, nil, "checkout", "-q", "-b", "MUX-7-x")
	if err := os.MkdirAll(filepath.Join(repo, "docs/requirements/drafts"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs/requirements/drafts/MUX-7-x.md"), []byte(openDraft), 0644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, nil, "add", "-A")
	runTestGit(t, repo, nil, "commit", "-q", "-m", "draft")
	runTestGit(t, repo, nil, "checkout", "-q", "main")
	if _, err := os.Stat(filepath.Join(repo, "docs/requirements/drafts/MUX-7-x.md")); !os.IsNotExist(err) {
		t.Fatal("fixture: main's tree must not hold MUX-7-x's draft")
	}
	d := CheckPRSpecGuard("commit", "cd "+repo+" && gh pr create --head MUX-7-x -t a -b b")
	if d == nil || !d.Blocked || !strings.Contains(d.Reason, "Check out MUX-7-x") {
		t.Errorf("--head MUX-7-x from main: want a refusal to check the branch out, got %+v", d)
	}
	if d := CheckPRSpecGuard("commit", "cd "+repo+" && gh pr create --head main -t a -b b"); d != nil {
		t.Errorf("control: --head naming the checkout's own branch refused: %s", d.Reason)
	}
	runTestGit(t, repo, nil, "checkout", "-q", "--detach")
	if d := CheckPRSpecGuard("commit", "cd "+repo+" && gh pr create --head main -t a -b b"); d == nil || !d.Blocked || !strings.Contains(d.Reason, "detached") {
		t.Errorf("--head on a detached HEAD: want a refusal naming it, got %+v", d)
	}
}

// Copilot 4807363861, 4807363917, 4807363962: a line continuation is joined
// as the shell joins it, a branch switch earlier in the call is refused, and a
// create inside a command substitution is refused; each with its control.
func TestCheckPRSpecGuard_ShellForms(t *testing.T) {
	draft := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	closed := gitRepoWith(t, "MUX-8-done", map[string]string{"docs/requirements/completed/MUX-8-done.md": "# Y\n- [x] a\n"})
	for _, cmd := range []string{
		"cd " + draft + " && gh pr \\\ncreate -t a -b b",
		"cd " + draft + " && gh pr create \\\n-t a -b b",
		"cd " + draft + " && gh \\\npr create -t a -b b",
		"cd " + closed + " && git switch MUX-7-x && gh pr create -t a -b b",
		"cd " + closed + " && git checkout MUX-7-x && gh pr create -t a -b b",
		"cd " + closed + "; git -C . checkout -q MUX-7-x; gh pr create -t a -b b",
		"cd " + closed + " && gh pr checkout 7 && gh pr create -t a -b b",
		"cd " + closed + " && git --git-dir .git checkout MUX-7-x && gh pr create -t a -b b",
		"cd " + closed + " && gh --repo o/r pr checkout 7 && gh pr create -t a -b b",
		"cd " + closed + " && echo \"$(printf ')'; gh pr create -t a -b b)\"",
		"cd " + closed + " && echo \"$(echo \"(\"; echo \"$(printf ')')\"; gh pr create -t a -b b)\"",
		"cd " + closed + " && gh pr create -t a --body \"$(gh pr create --head MUX-7-x -t a -b b)\"",
		"cd " + closed + " && echo \"it's $(gh pr create -t a -b b)\"",
		"cd " + closed + " && echo `gh pr create -t a -b b`",
		"cd " + closed + " && cat <(gh pr create -t a -b b)",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
			t.Errorf("%q passed", cmd)
		}
	}
	for _, cmd := range []string{
		"cd " + closed + " && gh pr \\\ncreate -t a \\\n-b b",
		"cd " + closed + " && gh pr create -t a -b 'line one \\\nline two'",
		"cd " + closed + " && git switch MUX-8-done",
		"cd " + closed + " && gh pr create -t a -b b && git switch main",
		"cd " + closed + " && gh pr create -t a --body \"$(cat notes.md)\"",
		"cd " + closed + " && gh pr create -t a --body \"$(printf ')')\"",
		"cd " + closed + " && git --git-dir .git log -1 && gh pr create -t a -b b",
		"cd " + closed + " && gh --repo o/r pr view 7 && gh pr create -t a -b b",
		"cd " + closed + " && git commit -m \"$(echo 'gh pr create')\"",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d != nil {
			t.Errorf("control %q refused: %s", cmd, d.Reason)
		}
	}
}

// The checkout follows the call's cds wherever they sit, `~` and quoted paths
// included; a cd the guard cannot resolve refuses rather than passing.
func TestCheckPRSpecGuard_Checkout(t *testing.T) {
	repo := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	closed := t.TempDir()
	runTestGit(t, closed, nil, "init", "-b", "MUX-8-done")
	runTestGit(t, closed, nil, "commit", "--allow-empty", "-m", "seed")
	t.Setenv("HOME", filepath.Dir(repo))
	for _, cmd := range []string{
		"cd ~/" + filepath.Base(repo) + " && gh pr create -t a -b b",
		`cd "` + repo + `" && gh pr create -t a -b b`,
		"git status; cd " + repo + " && gh pr create -t a -b b",
		"cd " + closed + "; cd " + repo + "; gh pr create -t a -b b",
		"cd " + filepath.Dir(repo) + " && cd " + filepath.Base(repo) + " && gh pr create -t a -b b",
		`cd "$REPO" && gh pr create -t a -b b`,
		"cd /no/such/dir && gh pr create -t a -b b",
		"(cd " + repo + " && gh pr create -t a -b b)",
		"bash -c 'cd " + repo + " && gh pr create -t a -b b'",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
			t.Errorf("%q passed", cmd)
		}
	}
	for _, cmd := range []string{
		"cd " + repo + "; cd " + closed + " && gh pr create -t a -b b",
		`git commit -m "next: gh pr create"`,
		"cd /no/such/dir; git status",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d != nil {
			t.Errorf("control %q refused: %s", cmd, d.Reason)
		}
	}
}

// gitRepoWith makes a bare scratch checkout on branch holding files.
func gitRepoWith(t *testing.T, branch string, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	runTestGit(t, repo, nil, "init", "-b", branch)
	for rel, body := range files {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, repo, nil, "commit", "--allow-empty", "-m", "seed")
	return repo
}

// A cd counts only when it surely runs in this shell: after ||, | or & the
// call is refused, while the same cds joined by && or ; are followed.
func TestCheckPRSpecGuard_ControlFlow(t *testing.T) {
	draft := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	closed := gitRepoWith(t, "MUX-8-done", map[string]string{"docs/requirements/completed/MUX-8-done.md": "# Y\n- [x] a\n"})
	for _, cmd := range []string{
		"cd " + draft + " || cd " + closed + "; gh pr create -t a -b b",
		"cd " + closed + " | cat; gh pr create -t a -b b",
		"cd " + closed + " & gh pr create -t a -b b",
		"false || cd " + closed + "; gh pr create -t a -b b",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
			t.Errorf("%q passed", cmd)
		}
	}
	if d := CheckPRSpecGuard("commit", "cd "+draft+"; cd "+closed+" && gh pr create -t a -b b"); d != nil {
		t.Errorf("control: sequential cds into a closed spec refused: %s", d.Reason)
	}
	if d := CheckPRSpecGuard("commit", "cd "+closed+"; cd "+draft+" && gh pr create -t a -b b"); d == nil || !d.Blocked {
		t.Error("control: sequential cds into a draft passed")
	}
	if d := CheckPRSpecGuard("commit", "cd "+draft+" || cd "+closed+"; git status"); d != nil {
		t.Errorf("control: an || cd with no create refused: %s", d.Reason)
	}
	for _, cmd := range []string{
		"cd " + draft + "; false && cd " + closed + "; gh pr create -t a -b b",
		"cd " + draft + "; make test && cd " + closed + "\ngh pr create -t a -b b",
		"cd " + draft + "; false && cd " + closed + "; true && cd . && gh pr create -t a -b b",
		"cd " + draft + "; false && cd " + closed + "; cd . && gh pr create -t a -b b",
		"cd " + draft + "; false && cd " + closed + "; true; true && gh pr create -t a -b b",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d == nil || !d.Blocked {
			t.Errorf("a cd that ran only if the command before it succeeded was taken as certain: %q passed", cmd)
		}
	}
	for _, cmd := range []string{
		"cd " + draft + "; git status && cd " + closed + " && gh pr create -t a -b b",
		"cd " + draft + " && cd " + closed + " && gh pr create -t a -b b",
		"cd " + draft + "; false && cd " + draft + "; cd " + closed + " && gh pr create -t a -b b",
		"cd " + draft + "; false && cd " + draft + "; true && cd " + closed + " && gh pr create -t a -b b",
	} {
		if d := CheckPRSpecGuard("commit", cmd); d != nil {
			t.Errorf("control: a create in the same && list as its cd refused: %q: %s", cmd, d.Reason)
		}
	}
}

// gh's own options before `pr` are seen, never skipped past: a create they
// select is refused naming them; --repo/-R after `create` is refused too.
func TestCheckPRSpecGuard_GhGlobalOptions(t *testing.T) {
	draft := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	closed := gitRepoWith(t, "MUX-8-done", map[string]string{"docs/requirements/completed/MUX-8-done.md": "# Y\n- [x] a\n"})
	for _, dir := range []string{draft, closed} {
		for _, c := range []string{"gh --repo o/r pr create -t a -b b", "gh -R o/r pr create -t a -b b", "gh pr create -R o/r -t a -b b", "gh pr create --repo=o/r -t a"} {
			d := CheckPRSpecGuard("commit", "cd "+dir+" && "+c)
			if d == nil || !d.Blocked || !strings.Contains(d.Reason, "repo") {
				t.Errorf("%s in %s: want a refusal naming the repo option, got %+v", c, filepath.Base(dir), d)
			}
		}
	}
	if d := CheckPRSpecGuard("commit", "cd "+closed+" && gh pr create -t a -b b --draft"); d != nil {
		t.Errorf("control: a closed-out plain create refused: %s", d.Reason)
	}
}

// Option values are consumed with gh's grammar: a title or body that reads
// like --head or -H never picks the branch, nor replaces a real --head;
// unknown options and positional words are refused; redirections are skipped.
func TestCheckPRSpecGuard_OptionValues(t *testing.T) {
	repo := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	cd := "cd " + repo + " && gh pr create "
	for _, args := range []string{
		`--title t --body "--head=feature-no-id"`,
		`-t "-H" -b feature-no-id`,
		`--body --head -t feature-no-id`,
		`--head MUX-7-x --title "--head=feature-no-id"`,
		`--head MUX-7-x -b "-Hfeature-no-id"`,
		`--head feature-no-id -t a --frobnicate x`,
		`--head feature-no-id -t a stray`,
		`--head feature-no-id "$FLAG" x`,
	} {
		if d := CheckPRSpecGuard("commit", cd+args); d == nil || !d.Blocked {
			t.Errorf("%s passed on a draft checkout", args)
		}
	}
	ctl := "cd " + gitRepoWith(t, "feature-no-id", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft}) + " && gh pr create "
	if d := CheckPRSpecGuard("commit", ctl+`-t a -b "--head=MUX-7-x" --head feature-no-id`); d != nil {
		t.Errorf("control: a real --head with no spec, the body only looking like one, refused: %s", d.Reason)
	}
	if d := CheckPRSpecGuard("commit", ctl+"--head feature-no-id --body-file - 2>&1 <<'EOF'\nbody --head MUX-7-x\nEOF"); d != nil {
		t.Errorf("control: a heredoc body and redirect refused: %s", d.Reason)
	}
}

// Command words are decoded before matching: a quoted gh, pr or create is the
// same command, a non-literal command word cannot be placed, and quoted data
// that merely contains the phrase is not a create.
func TestCheckPRSpecGuard_QuotedCommandWords(t *testing.T) {
	repo := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	cd := "cd " + repo + " && "
	for _, c := range []string{`"gh" pr create -t a -b b`, `gh "pr" 'create' -t a -b b`, `g"h" pr cr'eate' -t a -b b`, `"$GH" pr create -t a -b b`, `gh pr create "--head" MUX-7-x -t a`, `bash -c "gh pr create -t a -b b"`, `eval 'gh pr create'`} {
		if d := CheckPRSpecGuard("commit", cd+c); d == nil || !d.Blocked {
			t.Errorf("%s passed", c)
		}
	}
	for _, c := range []string{`git commit -m "next: gh pr create"`, `echo 'gh pr create'`, `gh pr view 3`, "cat > /tmp/x.md <<'EOF'\nnotes: gh pr create is guarded\nEOF"} {
		if d := CheckPRSpecGuard("commit", cd+c); d != nil {
			t.Errorf("control %s refused: %s", c, d.Reason)
		}
	}
}

// An override is one grant per branch, whatever the checkout: two draft
// checkouts on one branch need two, a claim that fails refuses the call, and
// a refused call puts every claimed grant back.
func TestCheckPRSpecGuard_OverrideConsumption(t *testing.T) {
	a := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	b := gitRepoWith(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	if err := GrantPROverride(prGuardSession, "MUX-7-x", ActorUser); err != nil {
		t.Fatal(err)
	}
	two := "cd " + a + " && gh pr create -t a -b b; cd " + b + " && gh pr create -t a -b b"
	if d := CheckPRSpecGuard("commit", two); d == nil || !d.Blocked {
		t.Error("one grant let PRs from two checkouts on the same branch through")
	}
	if !hasPROverride(prGuardSession, "MUX-7-x") {
		t.Fatal("the refused call consumed the grant")
	}

	c := gitRepoWith(t, "MUX-9-other", map[string]string{"docs/requirements/drafts/MUX-9-other.md": openDraft})
	if err := GrantPROverride(prGuardSession, "MUX-9-other", ActorUser); err != nil {
		t.Fatal(err)
	}
	claimed, ok := claimPROverride(prGuardSession, "MUX-9-other") // a concurrent check holds it
	if !ok {
		t.Fatal("claim failed")
	}
	if _, again := claimPROverride(prGuardSession, "MUX-9-other"); again {
		t.Fatal("one grant was claimed twice")
	}
	pair := "cd " + a + " && gh pr create -t a -b b; cd " + c + " && gh pr create -t a -b b"
	if d := CheckPRSpecGuard("commit", pair); d == nil || !d.Blocked {
		t.Error("a create whose grant was claimed elsewhere passed")
	}
	if !hasPROverride(prGuardSession, "MUX-7-x") || len(prGuardRows(t, "pr-override-spent")) != 0 {
		t.Error("a call refused on a failed claim kept another branch's grant")
	}
	claimed.release()
	if d := CheckPRSpecGuard("commit", pair); d != nil {
		t.Errorf("both grants free: refused: %s", d.Reason)
	}
	if hasPROverride(prGuardSession, "MUX-7-x") || hasPROverride(prGuardSession, "MUX-9-other") || len(prGuardRows(t, "pr-override-spent")) != 2 {
		t.Error("the passing call did not spend exactly its two grants")
	}
}

// A call needing two grants whose first claim succeeds and second fails at the
// rename itself is refused, and the first grant is put back unspent.
func TestCheckPRSpecGuard_FailedClaimRollsBack(t *testing.T) {
	a := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	c := gitRepoWith(t, "MUX-9-other", map[string]string{"docs/requirements/drafts/MUX-9-other.md": openDraft})
	for _, b := range []string{"MUX-7-x", "MUX-9-other"} {
		if err := GrantPROverride(prGuardSession, b, ActorUser); err != nil {
			t.Fatal(err)
		}
	}
	renames := 0
	claimRename = func(from, to string) error {
		renames++
		if renames == 2 {
			return errors.New("injected rename failure")
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { claimRename = os.Rename })

	pair := "cd " + a + " && gh pr create -t a -b b; cd " + c + " && gh pr create -t a -b b"
	d := CheckPRSpecGuard("commit", pair)
	if renames != 2 {
		t.Fatalf("claims attempted = %d, want 2 — the first must succeed before the second fails", renames)
	}
	if d == nil || !d.Blocked || !strings.Contains(d.Reason, "MUX-9-other") {
		t.Errorf("want a refusal naming the branch whose claim failed, got %+v", d)
	}
	for _, b := range []string{"MUX-7-x", "MUX-9-other"} {
		if !hasPROverride(prGuardSession, b) {
			t.Errorf("%s's grant was not restored", b)
		}
	}
	if n := len(prGuardRows(t, "pr-override-spent")); n != 0 {
		t.Errorf("%d pr-override-spent rows on a refused call", n)
	}
	if left, _ := filepath.Glob(prOverridePath(prGuardSession, "MUX-7-x") + ".claim-*"); len(left) != 0 {
		t.Errorf("claim files left behind: %v", left)
	}
}

// 110-pr-merge's condition: closed out or no spec passes; a draft fails with
// the refusal as the node's output, the gate's text.
func TestSpecClosedOutCondition(t *testing.T) {
	repo := prGuardRepo(t, "MUX-7-x", map[string]string{"docs/requirements/drafts/MUX-7-x.md": openDraft})
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	ctx := &ChainContext{Session: prGuardSession}
	if passed, _ := EvaluateConditions(map[string]any{CondSpecClosedOut: true}, ctx); passed {
		t.Error("a draft spec passed spec_closed_out")
	}
	if out := ctx.conditionOutput(); !strings.Contains(out, "MUX-7-x.md") || !strings.Contains(out, "still open") {
		t.Errorf("condition output %q does not name the spec and its open item", out)
	}
	if err := os.MkdirAll(filepath.Join(repo, "docs/requirements/completed"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(repo, "docs/requirements/drafts/MUX-7-x.md"), filepath.Join(repo, "docs/requirements/completed/MUX-7-x.md")); err != nil {
		t.Fatal(err)
	}
	if passed, _ := EvaluateConditions(map[string]any{CondSpecClosedOut: true}, &ChainContext{Session: prGuardSession}); !passed {
		t.Error("a closed-out spec failed spec_closed_out")
	}
	runTestGit(t, repo, nil, "checkout", "-q", "-b", "feature-no-id")
	if passed, _ := EvaluateConditions(map[string]any{CondSpecClosedOut: true}, &ChainContext{Session: prGuardSession}); !passed {
		t.Error("a branch with no spec failed spec_closed_out")
	}
	// Copilot 4807364007: a detached HEAD is an unknown branch, not "no spec".
	runTestGit(t, repo, nil, "checkout", "-q", "--detach")
	dctx := &ChainContext{Session: prGuardSession}
	if passed, _ := EvaluateConditions(map[string]any{CondSpecClosedOut: true}, dctx); passed {
		t.Error("a detached HEAD passed spec_closed_out")
	}
	if out := dctx.conditionOutput(); !strings.Contains(out, "detached HEAD") {
		t.Errorf("detached condition output %q does not say why", out)
	}
}

// The new gate sits on 110-pr-merge's spec-closed failure edge and both of its
// gates lead to the same re-read before the merge.
func TestPRMerge_SpecGateBeforeTheMerge(t *testing.T) {
	g, err := ParseGraph([]byte(builtinGraphJSON["110-pr-merge"]))
	if err != nil {
		t.Fatal(err)
	}
	edge := func(from, to, outcome string) bool {
		for _, e := range g.Edges {
			if e.From == from && e.To == to && e.Outcome == outcome {
				return true
			}
		}
		return false
	}
	for _, e := range [][3]string{
		{"ci-green", "spec-closed", ""},
		{"spec-closed", "merge-gate", ""},
		{"spec-closed", "spec-gate", OutcomeFailure},
		{"spec-gate", "recheck-comments", ""},
	} {
		if !edge(e[0], e[1], e[2]) {
			t.Errorf("110-pr-merge has no edge %s -> %s (%q)", e[0], e[1], e[2])
		}
	}
	if n := g.node("spec-gate"); n == nil || n.Type != NodeWaitHuman || !strings.Contains(n.Message, "${output:spec-closed}") {
		t.Errorf("spec-gate is not a wait_human naming the condition's answer: %+v", n)
	}
}

// A real 110-pr-merge run on a branch whose spec is in drafts/ parks at
// spec-gate, not merge-gate, with the gate naming the spec and its open item;
// approved, it reaches the pre-merge recheck and then the merge.
func TestPRMergeRun_DraftSpecParksAtSpecGate(t *testing.T) {
	pinActor(t, "")
	g, err := ParseGraph([]byte(builtinGraphJSON["110-pr-merge"]))
	if err != nil {
		t.Fatal(err)
	}
	run := createTestRun(t, g)
	repo := branchRepo(t, "MUX-7-x")
	if err := os.MkdirAll(filepath.Join(repo, "docs/requirements/drafts"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs/requirements/drafts/MUX-7-x.md"), []byte(openDraft), 0644); err != nil {
		t.Fatal(err)
	}
	_ = ClearActiveSpec(runTestSession)
	settle := func() {
		for i := 0; i < 3; i++ {
			step(t, runTestSession, run.ID)
		}
	}
	stepPastTrackerResolve(t, run.ID, "find-pr")
	completeSendNodeWithReply(t, runTestSession, run.ID, "find-pr", "commit", "PR-CONFIRMED #99 https://example.test/pull/99 EXIT=0")
	settle()
	completeSendNodeWithReply(t, runTestSession, run.ID, "read-comments", "commit", NoActionableCommentsToken+" EXIT=0")
	settle()
	completeSendNodeWithReply(t, runTestSession, run.ID, "ci-watch", "watch", "CI-GREEN EXIT=0")
	settle()
	if s := nodeState(t, runTestSession, run.ID, "spec-gate"); s != GraphNodeWaiting {
		t.Fatalf("spec-gate state %q, want waiting", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "merge-gate"); s != GraphNodePending && s != GraphNodeSkipped {
		t.Errorf("merge-gate state %q, want untouched", s)
	}
	pending, err := os.ReadFile(graphApprovalPath(runTestSession, run.ID, "spec-gate", "pending"))
	if err != nil || !strings.Contains(string(pending), "MUX-7-x.md") || !strings.Contains(string(pending), "still open") {
		t.Errorf("spec-gate text must name the spec and its open item, got %q (%v)", pending, err)
	}
	if err := ApproveGraphGate(runTestSession, run.ID, "spec-gate"); err != nil {
		t.Fatal(err)
	}
	settle()
	completeSendNodeWithReply(t, runTestSession, run.ID, "recheck-comments", "commit", "Only resolved threads. "+NoActionableCommentsToken+" EXIT=0")
	settle()
	if s := nodeState(t, runTestSession, run.ID, "merge"); s == GraphNodePending {
		t.Error("approving spec-gate did not reach the merge")
	}
}

// 50-spec-to-pr and 55-defect-backlog-loop reach their PR node only through
// close-spec, so the spec is closed out by then and the check passes them with
// no prompt: with close-spec removed, the PR node is unreachable.
func TestSpecShippingGraphsOpenThePROnlyAfterCloseOut(t *testing.T) {
	for name, prNode := range map[string]string{"50-spec-to-pr": "push-pr", "55-defect-backlog-loop": "ship"} {
		g, err := ParseGraph([]byte(builtinGraphJSON[name]))
		if err != nil {
			t.Fatal(err)
		}
		if g.node(prNode) == nil || g.node("close-spec") == nil {
			t.Fatalf("%s: no %s or close-spec node", name, prNode)
		}
		reach := func(skip string) bool {
			out := g.outgoing()
			seen := map[string]bool{g.Start: true}
			queue := []string{g.Start}
			for len(queue) > 0 {
				id := queue[0]
				queue = queue[1:]
				for _, i := range out[id] {
					to := g.Edges[i].To
					if to == skip || seen[to] {
						continue
					}
					if to == prNode {
						return true
					}
					seen[to] = true
					queue = append(queue, to)
				}
			}
			return false
		}
		if !reach("") {
			t.Errorf("%s: control — %s is unreachable even with close-spec", name, prNode)
		}
		if reach("close-spec") {
			t.Errorf("%s: %s is reachable without passing close-spec", name, prNode)
		}
	}
}
