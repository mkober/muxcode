package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MUX-252: a PR is not opened, nor merged, around a spec still in drafts/.
// BranchSpecCloseout is the one answer; this file applies it on the hand road
// (CheckPRSpecGuard, run by `hook guard` on every `gh pr create`), carries the
// user's single-use override, and gives 110-pr-merge its spec_closed_out
// condition. 50-spec-to-pr, 55-defect-backlog-loop and 57-epic-story-loop open
// their PR only after close-spec, so the check passes them untouched.

// CondSpecClosedOut is the condition type 110-pr-merge branches on: true
// passes when the session repo's current branch has no spec, or one outside
// drafts/. An unreadable answer fails for either value, so the run parks at
// its gate and a human reads why.
const CondSpecClosedOut = "spec_closed_out"

// ErrPROverrideRefused is returned when an actor other than the user, or edit
// relaying the user, tries to grant a PR override.
var ErrPROverrideRefused = errors.New("only the user, typed or relayed by edit, may grant a PR override")

// prOverride is the on-disk single-use override for one branch.
type prOverride struct {
	Branch    string `json:"branch"`
	GrantedBy string `json:"granted_by"`
	GrantedAt int64  `json:"granted_at"`
}

// prOverrideGrantors are the actors that may grant an override (reading R4):
// the user at a terminal, and edit, the consent boundary relaying the user.
var prOverrideGrantors = map[string]bool{ActorUser: true, "edit": true}

func prOverridePath(session, branch string) string {
	safe := strings.NewReplacer("/", "%2F", "\\", "%5C").Replace(branch)
	return filepath.Join(BusDir(session), "pr-overrides", safe+".json")
}

// GrantPROverride records the user's single-use permission to open (or merge)
// one PR on branch although its spec is still in drafts/. actor is the
// verified caller (BusActorVerified); any actor but the user or edit is
// refused, so the commit agent can never grant itself one. A grant writes
// pr-override-granted, a refusal pr-override-refused.
func GrantPROverride(session, branch, actor string) error {
	if strings.TrimSpace(branch) == "" {
		return fmt.Errorf("an override names a branch")
	}
	if !prOverrideGrantors[actor] {
		LogLifecycle(session, "warn", actor, "pr-override-refused",
			fmt.Sprintf("branch %s: %s may not grant a PR override", branch, actor))
		return fmt.Errorf("%w (asked by %s)", ErrPROverrideRefused, actor)
	}
	p := prOverridePath(session, branch)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	if err := atomicWriteJSON(p, prOverride{Branch: branch, GrantedBy: actor, GrantedAt: time.Now().Unix()}); err != nil {
		return err
	}
	LogLifecycle(session, "info", actor, "pr-override-granted",
		fmt.Sprintf("branch %s: one PR may open with its spec in drafts/, granted by %s", branch, actor))
	return nil
}

// hasPROverride reports whether branch holds a valid unspent override.
func hasPROverride(session, branch string) bool {
	_, ok := readPROverride(session, branch)
	return ok
}

func readPROverride(session, branch string) (prOverride, bool) {
	var o prOverride
	data, err := os.ReadFile(prOverridePath(session, branch))
	if err != nil || json.Unmarshal(data, &o) != nil || o.Branch != branch || !prOverrideGrantors[o.GrantedBy] {
		return prOverride{}, false
	}
	return o, true
}

// SpecCloseoutRefusal is the sentence a road refusing on a draft spec prints:
// the path, the open count, the first open items and the remedy.
func SpecCloseoutRefusal(branch string, st SpecCloseoutState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "the spec for branch %s, %s, is still in drafts/", branch, st.Path)
	fmt.Fprintf(&b, " — %d open item(s)", len(st.Open))
	if len(st.Open) > 0 {
		fmt.Fprintf(&b, ": %s", summarizeOpenItems(st.Open, 3))
	}
	if len(st.PostMerge) > 0 {
		fmt.Fprintf(&b, "; %d post-merge item(s), which close-out accepts open", len(st.PostMerge))
	}
	if st.Status != "" {
		fmt.Fprintf(&b, "; status: %s", st.Status)
	}
	b.WriteString(". Close the spec out first: tick what is done, move work that can only follow the merge under `### Post-merge`, set the status and move it to completed/ (muxcode send plan update-docs \"Close out " + st.Path + "\")")
	return b.String()
}

// CheckPRSpecGuard refuses a Bash call holding a `gh pr create` whose
// branch's spec is still in drafts/ (MUX-252 Decision 1). Every create in the
// call is judged, each in the directory the call's `cd` statements have moved
// to by then (from the working directory; `~`, quoted and relative targets
// resolved), on the checkout's branch. The spec is read from the checkout's
// tree, so a `--head`/`-H` naming any other branch — or any branch on a
// detached HEAD — is refused: check that branch out first. A
// single-use user override lets one create per branch through; overrides are
// spent only when the whole call passes (pr-override-spent), so a refused call
// spends none. A refusal writes pr-spec-refused. The call is refused, too, when
// it cannot be read with certainty — a `cd` or `--head` holding an expansion,
// or a target that does not exist — or when a spec cannot be read. A create in
// a directory outside any checkout, a branch with no spec and a closed-out
// spec pass.
func CheckPRSpecGuard(role, cmd string) *GuardDecision {
	session := os.Getenv("BUS_SESSION")
	creates, ambiguous := prCreatesIn(cmd)
	if ambiguous != "" {
		logPRSpec(session, role, "pr-spec-refused", "ambiguous PR command: "+ambiguous)
		return &GuardDecision{Blocked: true, Reason: "BLOCKED: cannot tell which checkout or branch this PR is for: " + ambiguous +
			". Run gh pr create as a plain command, with a literal cd target and --head, so its spec can be checked"}
	}
	needOverride := map[string]SpecCloseoutState{} // by branch, the grant's own identity
	for _, c := range creates {
		repo := gitOutputIn(c.dir, "rev-parse", "--show-toplevel")
		if repo == "" {
			continue
		}
		branch := CurrentBranchIn(repo)
		if c.head != "" && c.head != branch {
			on := "a detached HEAD"
			if branch != "" {
				on = branch
			}
			logPRSpec(session, role, "pr-spec-refused", fmt.Sprintf("branch %s: --head is not the checked-out branch (%s)", c.head, on))
			return &GuardDecision{Blocked: true, Reason: fmt.Sprintf("BLOCKED: gh pr create --head %s while the checkout is on %s — its spec is read from the checkout's tree. Check out %s, then run gh pr create there", c.head, on, c.head)}
		}
		st, err := BranchSpecCloseout(session, repo, branch)
		if err != nil {
			logPRSpec(session, role, "pr-spec-refused", fmt.Sprintf("branch %s: spec unreadable: %v", branch, err))
			return &GuardDecision{Blocked: true, Reason: fmt.Sprintf("BLOCKED: cannot tell whether branch %s's spec is closed out: %v. Fix the checkout, then retry", branch, err)}
		}
		if st.Kind != SpecCloseoutDraft {
			continue
		}
		if _, twice := needOverride[branch]; twice || !hasPROverride(session, branch) {
			return refuseDraftPR(session, role, branch, st)
		}
		needOverride[branch] = st
	}
	branches := make([]string, 0, len(needOverride))
	for b := range needOverride {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	claims, failed := claimPROverrides(session, branches)
	if failed != "" {
		return refuseDraftPR(session, role, failed, needOverride[failed])
	}
	for _, c := range claims {
		c.spend()
		st := needOverride[c.branch]
		logPRSpec(session, role, "pr-override-spent",
			fmt.Sprintf("branch %s: PR allowed with %s in drafts/ (%d open) by the override %s granted", c.branch, st.Path, len(st.Open), c.grantedBy))
	}
	return nil
}

// claimPROverrides claims every branch's grant, in order, or none: on the
// first failed claim every grant already claimed is put back, and failed names
// the branch whose claim failed.
func claimPROverrides(session string, branches []string) (claims []prOverrideClaim, failed string) {
	for _, b := range branches {
		c, ok := claimPROverride(session, b)
		if !ok {
			for _, held := range claims {
				held.release()
			}
			return nil, b
		}
		claims = append(claims, c)
	}
	return claims, ""
}

func refuseDraftPR(session, role, branch string, st SpecCloseoutState) *GuardDecision {
	logPRSpec(session, role, "pr-spec-refused",
		fmt.Sprintf("branch %s: spec %s in drafts/, %d open", branch, st.Path, len(st.Open)))
	return &GuardDecision{Blocked: true, Reason: "BLOCKED: no PR — " + SpecCloseoutRefusal(branch, st) +
		". Only the user may override this, for one PR: muxcode pr-override " + branch}
}

// prOverrideClaim is an override renamed aside for one call: the rename is
// atomic, so two checks cannot both claim one grant; spend removes it, release
// puts it back for a call that is refused after all.
type prOverrideClaim struct{ branch, path, claimed, grantedBy string }

// claimRename is the claim's filesystem step; tests replace it to make a
// claim fail at the rename itself.
var claimRename = os.Rename

func claimPROverride(session, branch string) (prOverrideClaim, bool) {
	o, ok := readPROverride(session, branch)
	if !ok {
		return prOverrideClaim{}, false
	}
	path := prOverridePath(session, branch)
	claimed := fmt.Sprintf("%s.claim-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if claimRename(path, claimed) != nil {
		return prOverrideClaim{}, false
	}
	return prOverrideClaim{branch: branch, path: path, claimed: claimed, grantedBy: o.GrantedBy}, true
}

func (c prOverrideClaim) spend()   { _ = os.Remove(c.claimed) }
func (c prOverrideClaim) release() { _ = os.Rename(c.claimed, c.path) }

// prCreate is one `gh pr create` in a call: the directory it runs in and the
// branch its --head names ("" for the checkout's).
type prCreate struct{ dir, head string }

// prCreatesIn walks a call's statements in order, following its `cd`s, and
// returns each `gh pr create` with the directory it would run in. The grammar
// is deliberately small: words are decoded as the shell would, a `cd` counts
// only when joined to its neighbours by `&&` or `;` (after `||`, `|` or `&` it
// may not run, or runs in a child shell), a `cd` after `&&` counts only for a
// create in the same `&&` list (a later list runs whether it ran or not), gh
// options before `pr` are refused, and a create anywhere but in command
// position — a subshell, group, wrapper or interpreter's code, a command
// substitution — or with a command word that is not a literal cannot be
// placed. Line continuations are joined first, as the shell joins them. A
// `git switch`/`git checkout`/`gh pr checkout` before a create changes the
// branch it is for, so it must run in its own call. ambiguous names the first
// such thing; then creates is nil.
func prCreatesIn(cmd string) (creates []prCreate, ambiguous string) {
	text := joinLineContinuations(stripHeredocKeepRedirect(cmd))
	if substitutionRunsPRCreate(text) {
		return nil, "a gh pr create inside a command substitution ($(…) or backticks) — it runs, but cannot be checked; run it as its own command"
	}
	stmts, seps := parseShellStatements(text)
	anyCreate := false
	for _, stmt := range stmts {
		anyCreate = anyCreate || mentionsPRCreate(stmt)
	}
	if !anyCreate {
		return nil, ""
	}
	dir, dirErr := os.Getwd()
	uncertain := false    // the cwd may not be dir: a conditional cd in an earlier list
	condCdInList := false // the current && list holds a cd after &&
	switched := false     // an earlier statement changes the checked-out branch
	for i, stmt := range stmts {
		if i > 0 && seps[i-1] != "&&" {
			uncertain = uncertain || condCdInList
			condCdInList = false
		}
		raw := shellWords(stmt)
		words, _ := decodeWords(raw)
		words = stripCommandWords(words)
		if len(words) > 0 && words[0] == "cd" {
			if !sequentialSep(seps, i-1) || !sequentialSep(seps, i) {
				return nil, "a cd joined by ||, | or & — it may not run, or runs in a child shell"
			}
			args := rawArgsAfter(raw, "cd")
			if uncertain && !absoluteCdTarget(args) {
				return nil, "a relative cd after a cd that may not have run (it followed &&) — the directory it starts from is unknown"
			}
			dir, dirErr = cdTarget(dir, dirErr, args)
			if absoluteCdTarget(args) {
				uncertain = false
			}
			if i > 0 && seps[i-1] == "&&" {
				condCdInList = true
			}
			continue
		}
		if switchesBranch(words) {
			switched = true
			continue
		}
		isGh := len(words) > 0 && filepath.Base(words[0]) == "gh"
		if !isGh || len(words) < 3 || words[1] != "pr" || words[2] != "create" {
			if isGh && mentionsPRCreate(stmt) {
				return nil, "gh options before the pr subcommand (such as --repo)"
			}
			if mentionsPRCreate(stmt) {
				return nil, "a gh pr create inside a subshell, group, wrapper or interpreter, or with a command word that is not a literal"
			}
			continue
		}
		if uncertain {
			return nil, "a cd after && in an earlier list — it runs only if the command before it succeeded"
		}
		if switched {
			return nil, "a git switch, git checkout or gh pr checkout earlier in the call changes the branch the PR is for — run it as its own call, then gh pr create"
		}
		if dirErr != nil {
			return nil, dirErr.Error()
		}
		head, err := prHeadFlag(rawArgsAfter(raw, "create"))
		if err != nil {
			return nil, err.Error()
		}
		creates = append(creates, prCreate{dir: dir, head: head})
	}
	return creates, ""
}

// joinLineContinuations removes each backslash-newline outside single quotes,
// as the shell does before it splits words, so `gh pr \<newline>create` reads
// as the create it runs.
func joinLineContinuations(s string) string {
	var b strings.Builder
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case c == '\\' && !inSingle && i+1 < len(s):
			if s[i+1] == '\n' {
				i++
				continue
			}
			b.WriteByte(c)
			i++
			c = s[i]
		}
		b.WriteByte(c)
	}
	return b.String()
}

// substitutionRunsPRCreate reports whether a command, process or backtick
// substitution outside single quotes in s holds a `gh pr create`, at any depth.
func substitutionRunsPRCreate(s string) bool {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && !inSingle:
			i++
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case inSingle:
		case c == '`':
			end := strings.IndexByte(s[i+1:], '`')
			if end < 0 {
				end = len(s) - i - 1
			}
			if inner := s[i+1 : i+1+end]; hasPRCreate(inner) || substitutionRunsPRCreate(inner) {
				return true
			}
			i += end + 1
		case (c == '$' || c == '<' || c == '>') && i+1 < len(s) && s[i+1] == '(':
			j := substitutionEnd(s, i+2)
			if inner := s[i+2 : j]; hasPRCreate(inner) || substitutionRunsPRCreate(inner) {
				return true
			}
			i = j
		}
	}
	return false
}

// substitutionEnd returns the index of the ')' closing a substitution whose
// body starts at i, or len(s) when none does. Parentheses inside quotes,
// escapes and nested substitutions are stepped over, so `$(printf ')'; …)`
// ends where the shell ends it.
func substitutionEnd(s string, i int) int {
	depth := 1
	for ; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'', '`':
			j := strings.IndexByte(s[i+1:], s[i])
			if j < 0 {
				return len(s)
			}
			i += j + 1
		case '"':
			i = doubleQuoteEnd(s, i+1)
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(s)
}

// doubleQuoteEnd returns the index of the '"' closing a double-quoted string
// whose body starts at i, stepping over the substitutions in it.
func doubleQuoteEnd(s string, i int) int {
	for ; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case s[i] == '"':
			return i
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '(':
			i = substitutionEnd(s, i+2)
		}
	}
	return len(s)
}

// switchesBranch reports whether a statement's decoded words may change the
// checked-out branch: a git command with a `switch` or `checkout` word, or a
// gh command with a `checkout` word, anywhere. It reads no option grammar, so
// a global option taking a value (`git --git-dir .git checkout`, `gh --repo
// o/r pr checkout`) cannot hide the switch; the cost is refusing a create
// after, say, `git commit -m checkout` in the same call.
func switchesBranch(words []string) bool {
	if len(words) == 0 {
		return false
	}
	tool := filepath.Base(words[0])
	for _, w := range words[1:] {
		if (tool == "git" && (w == "switch" || w == "checkout")) || (tool == "gh" && w == "checkout") {
			return true
		}
	}
	return false
}

// sequentialSep reports whether the separator after statement i (none for
// i < 0 or the last) runs the next statement in this shell, after this one.
func sequentialSep(seps []string, i int) bool {
	if i < 0 || i >= len(seps) {
		return true
	}
	return seps[i] == "" || seps[i] == "&&" || seps[i] == ";" || seps[i] == "\n"
}

// mentionsPRCreate reports whether a statement may run `gh pr create`: the
// tokens anywhere (hasPRCreate), or `pr create` after a command word that is
// not a literal (`$GH pr create`).
func mentionsPRCreate(stmt string) bool {
	if hasPRCreate(stmt) {
		return true
	}
	raw := shellWords(stmt)
	words, _ := decodeWords(raw)
	words = stripCommandWords(words)
	if len(words) < 3 || words[1] != "pr" || words[2] != "create" {
		return false
	}
	_, literal := shellLiteral(words[0])
	return !literal
}

// hasPRCreate reports whether s, read as one shell word sequence with every
// quote and grouping character treated as a word boundary, holds the tokens
// `gh pr create` in a row — the conservative test for a create anywhere,
// interpreter code and subshells included. A quoted string that merely
// contains the phrase as data (`git commit -m "next: gh pr create"`) is one
// token after decoding and does not count.
func hasPRCreate(s string) bool {
	raw := shellWords(s)
	words, _ := decodeWords(raw)
	if hasPRCreateTokens(words) {
		return true
	}
	interpreted := false
	for _, w := range words {
		if shellInterpreters[filepath.Base(strings.Trim(w, "(){}"))] {
			interpreted = true
		}
	}
	if !interpreted {
		return false
	}
	for i, w := range raw {
		if w != words[i] && hasPRCreate(words[i]) {
			return true // a quoted argument an interpreter runs as code
		}
	}
	return false
}

// shellInterpreters run a quoted argument as a command line.
var shellInterpreters = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "eval": true}

// hasPRCreateTokens reports whether words hold gh, pr, create in a row, each
// trimmed of the grouping and separator characters around it.
func hasPRCreateTokens(words []string) bool {
	trim := func(w string) string { return strings.Trim(w, "(){};&|") }
	for i := range words {
		if filepath.Base(trim(words[i])) != "gh" {
			continue
		}
		for j := i + 1; j+1 < len(words); j++ { // gh's own options may sit between
			if trim(words[j]) == "pr" && trim(words[j+1]) == "create" {
				return true
			}
		}
	}
	return false
}

// decodeWords decodes each word's quoting; literal is false when any word
// holds an expansion, which stays in the result undecoded.
func decodeWords(raw []string) (words []string, literal bool) {
	literal = true
	for _, w := range raw {
		if d, ok := shellLiteral(w); ok {
			words = append(words, d)
		} else {
			words = append(words, w)
			literal = false
		}
	}
	return words, literal
}

// rawArgsAfter returns the raw words after the first word that decodes to
// name, so a target or flag value is decoded once, by its reader.
func rawArgsAfter(raw []string, name string) []string {
	for i, w := range raw {
		if d, ok := shellLiteral(w); ok && d == name {
			return raw[i+1:]
		}
	}
	return nil
}

// stripCommandWords drops leading env assignments and the `env`, `command`
// and `exec` wrappers, which run the word after them.
func stripCommandWords(words []string) []string {
	for len(words) > 0 && (isEnvAssignment(words[0]) || words[0] == "env" || words[0] == "command" || words[0] == "exec") {
		words = words[1:]
	}
	return words
}

// absoluteCdTarget reports whether `cd args` names its target without
// reference to the current directory: none (home), `~`/`~/…`, or `/…`.
func absoluteCdTarget(args []string) bool {
	if len(args) == 0 {
		return true
	}
	t, ok := shellLiteral(args[0])
	return ok && (strings.HasPrefix(t, "/") || (strings.HasPrefix(args[0], "~") && (t == "~" || strings.HasPrefix(t, "~/"))))
}

// cdTarget is the directory a `cd args` moves to from dir. Once a cd cannot be
// resolved, every later statement's directory is unknown.
func cdTarget(dir string, dirErr error, args []string) (string, error) {
	if dirErr != nil {
		return dir, dirErr
	}
	home, _ := os.UserHomeDir()
	if len(args) == 0 {
		return home, nil
	}
	raw := args[0]
	target, ok := shellLiteral(raw)
	if !ok || target == "-" {
		return dir, fmt.Errorf("cd target %s is not a literal path", raw)
	}
	if strings.HasPrefix(raw, "~") && (target == "~" || strings.HasPrefix(target, "~/")) {
		target = filepath.Join(home, strings.TrimPrefix(target, "~"))
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
		return dir, fmt.Errorf("cd target %s does not exist", raw)
	}
	return target, nil
}

// shellLiteral decodes one shell word's quoting — single quotes literal,
// double quotes and backslashes unescaped — and reports false when the word
// holds an expansion ($, a backtick, a glob) the shell would resolve.
func shellLiteral(word string) (string, bool) {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(word); i++ {
		c := word[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				b.WriteByte(c)
			}
		case c == '\\' && i+1 < len(word) && quote == 0:
			i++
			b.WriteByte(word[i])
		case quote == '"':
			switch {
			case c == '"':
				quote = 0
			case c == '$' || c == '`':
				return "", false
			case c == '\\' && i+1 < len(word):
				i++
				b.WriteByte(word[i])
			default:
				b.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '$' || c == '`' || c == '*' || c == '?' || c == '[':
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	if quote != 0 {
		return "", false
	}
	return b.String(), true
}

// prCreateValueFlags are `gh pr create`'s options that take a value, long name
// by short; prCreateBoolFlags take none. Any other option is refused, so a
// word is never misread as a flag or a value (gh 2.x).
var prCreateValueFlags = map[string]string{
	"--title": "-t", "--body": "-b", "--body-file": "-F", "--base": "-B", "--head": "-H",
	"--assignee": "-a", "--label": "-l", "--milestone": "-m", "--project": "-p",
	"--reviewer": "-r", "--template": "-T", "--recover": "",
}
var prCreateBoolFlags = map[string]bool{
	"--draft": true, "-d": true, "--fill": true, "-f": true, "--fill-first": true, "--fill-verbose": true,
	"--web": true, "-w": true, "--dry-run": true, "--no-maintainer-edit": true, "--editor": true, "-e": true,
}

// prHeadFlag reads a `gh pr create`'s arguments with gh's option grammar and
// returns the branch --head/-H names, decoded ("" when none; owner: stripped).
// Option values are consumed, so a title or body that looks like --head never
// selects the branch. Refused, with an error: --repo/-R (another repository),
// an unknown option, a positional word, an option word that is not a literal,
// and a --head value that is not a literal. Redirections are skipped.
func prHeadFlag(args []string) (string, error) {
	short := map[string]string{}
	for long, s := range prCreateValueFlags {
		if s != "" {
			short[s] = long
		}
	}
	head, headRaw, found := "", "", false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if op, attached := shellRedirect(a); op {
			for !attached && i+1 < len(args) { // shellWords splits `<<` into `<`, `<`
				if next, att := shellRedirect(args[i+1]); next && !att {
					i++
					continue
				}
				i++ // the target
				break
			}
			continue
		}
		d, lit := shellLiteral(a)
		if !lit {
			return "", fmt.Errorf("gh pr create argument %s is not a literal", a)
		}
		if d == "--repo" || d == "-R" || strings.HasPrefix(d, "--repo=") || strings.HasPrefix(d, "-R") {
			return "", fmt.Errorf("gh pr create --repo targets another repository")
		}
		if prCreateBoolFlags[d] {
			continue
		}
		name, value, inline := d, "", false
		if strings.HasPrefix(d, "--") {
			if k := strings.IndexByte(d, '='); k > 0 {
				name, value, inline = d[:k], d[k+1:], true
			}
		} else if len(d) > 2 && strings.HasPrefix(d, "-") {
			name, value, inline = d[:2], strings.TrimPrefix(d[2:], "="), true
		}
		if long, ok := short[name]; ok {
			name = long
		}
		if _, ok := prCreateValueFlags[name]; !ok {
			return "", fmt.Errorf("gh pr create argument %s is not an option this guard reads", a)
		}
		raw := a
		if !inline {
			if i+1 >= len(args) {
				return "", fmt.Errorf("gh pr create %s has no value", d)
			}
			i++
			raw = args[i]
			v, ok := shellLiteral(raw)
			if !ok {
				if name == "--head" {
					return "", fmt.Errorf("--head %s is not a literal branch", raw)
				}
				continue
			}
			value = v
		}
		if name == "--head" {
			head, headRaw, found = value, raw, true
		}
	}
	if !found {
		return "", nil
	}
	if head == "" {
		return "", fmt.Errorf("--head %s is not a literal branch", headRaw)
	}
	if i := strings.LastIndexByte(head, ':'); i >= 0 {
		head = head[i+1:] // owner:branch
	}
	return head, nil
}

// shellRedirect reports whether word is a redirection (`>`, `2>&1`, `<<'EOF'`,
// `<file`) and whether its target is attached rather than the next word.
func shellRedirect(word string) (isRedirect, attached bool) {
	w := strings.TrimLeft(word, "0123456789")
	for _, op := range []string{"<<<", "<<-", "<<", ">>", ">&", "<&", "&>", ">", "<"} {
		if strings.HasPrefix(w, op) {
			return true, len(w) > len(op)
		}
	}
	return false, false
}

func logPRSpec(session, role, event, detail string) {
	if session != "" {
		LogLifecycle(session, "warn", role, event, detail)
	}
}

// evalSpecClosedOut evaluates CondSpecClosedOut against the session repo's
// current branch, keeping the refusal for the gate text (conditionOutput). An
// unknown branch (detached HEAD, git failure) fails either way, as
// evalSpecBranch does, so the merge parks at its gate rather than skipping it.
func evalSpecClosedOut(value any, ctx *ChainContext) ConditionResult {
	result := ConditionResult{Type: CondSpecClosedOut}
	want, ok := value.(bool)
	if !ok {
		result.Detail = fmt.Sprintf("%s must be true or false, got %T", CondSpecClosedOut, value)
		return result
	}
	result.Pattern = fmt.Sprintf("%t", want)
	repo := SessionRepoDir(ctx.Session)
	if repo == "" {
		result.Detail = "repo dir unavailable — cannot tell whether the branch's spec is closed out"
		ctx.closeoutOutput = result.Detail
		return result
	}
	branch := CurrentBranchIn(repo)
	if branch == "" {
		result.Detail = "branch unknown (detached HEAD or git failure) — cannot tell whether its spec is closed out"
		ctx.closeoutOutput = result.Detail
		return result
	}
	st, err := BranchSpecCloseout(ctx.Session, repo, branch)
	if err != nil {
		result.Detail = fmt.Sprintf("cannot tell whether branch %s's spec is closed out: %v", branch, err)
		ctx.closeoutOutput = result.Detail
		return result
	}
	closed := st.Kind != SpecCloseoutDraft
	result.Passed = closed == want
	switch st.Kind {
	case SpecCloseoutDraft:
		result.Detail = SpecCloseoutRefusal(branch, st)
	case SpecCloseoutClosed:
		result.Detail = fmt.Sprintf("branch %s's spec %s is closed out", branch, st.Path)
	default:
		result.Detail = fmt.Sprintf("branch %s has no spec", branch)
	}
	ctx.closeoutOutput = result.Detail
	return result
}
