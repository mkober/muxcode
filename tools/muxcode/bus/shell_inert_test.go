package bus

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// hostileFields are senders, actions and payloads that a shell would act on if
// typed verbatim: the MUX-262 incident's own pair plus every separator,
// redirection and expansion the spec names.
var hostileFields = []string{
	"launcher>context]", "plan>startup]", "> out", "| tee x", "; touch y",
	"$(touch z)", "`touch w`", "a && touch v", "line\ntouch u", "{a,b}",
	"*", "~/x", "!!", "# comment", "'quoted'", "\"dq\"", "<in", "\x1b[31mred",
	"=ls", "%1", "tab\tsep", "back\\slash",
}

// preMUX262Notification is the enumerated form BuildCombinedNotification
// rendered before MUX-262, kept only so the negative control can show both
// checks below fail on it.
func preMUX262Notification(msgs []Message) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		parts = append(parts, fmt.Sprintf("[%s>%s] %s", m.From, m.Action, truncRunes(m.Payload, 50)))
	}
	return fmt.Sprintf("You have %d new messages: %s", len(msgs), strings.Join(parts, " | "))
}

// inertViolation returns the first rune of text shellInert would not keep, or
// "" when every rune is allowed.
func inertViolation(text string) string {
	for _, r := range text {
		if !shellInertRune(r) {
			return fmt.Sprintf("%q (U+%04X)", r, r)
		}
	}
	return ""
}

// runInShell runs text as sh would read it if typed at a prompt, in an empty
// directory with no PATH, and returns the files it left and its stderr lines.
func runInShell(t *testing.T, text string) (created []string, stderr []string) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", text)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/nonexistent-mux262", "HOME=" + dir}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	_ = cmd.Run()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		created = append(created, e.Name())
	}
	for _, line := range strings.Split(errBuf.String(), "\n") {
		if strings.TrimSpace(line) != "" {
			stderr = append(stderr, line)
		}
	}
	return created, stderr
}

// shellSyntaxOK reports whether sh -n accepts text.
func shellSyntaxOK(text string) bool {
	return exec.Command("sh", "-n", "-c", text).Run() == nil
}

func hostileMessages(n int, offset int) []Message {
	msgs := make([]Message, n)
	for i := range msgs {
		pick := func(k int) string { return hostileFields[(offset+i*3+k)%len(hostileFields)] }
		msgs[i] = Message{ID: fmt.Sprintf("H%d", i), From: pick(0), Type: pick(1), Action: pick(2), Payload: pick(0) + " " + pick(1) + " " + pick(2)}
	}
	return msgs
}

// TestBuildCombinedNotification_OnlyShellInertRunes feeds random and hostile
// senders, types, actions and payloads through every form and asserts the
// text holds only allowed runes and starts with muxcode's own first word.
func TestBuildCombinedNotification_OnlyShellInertRunes(t *testing.T) {
	rng := rand.New(rand.NewSource(262))
	pool := []rune("abcXYZ019 \t\n\r.,:/-_+@=%!#$&*()[]{}<>|;'\"`\\~?^\x00\x07\x1b✓—é漢")
	randField := func() string {
		b := make([]rune, rng.Intn(90))
		for i := range b {
			b[i] = pool[rng.Intn(len(pool))]
		}
		return string(b)
	}
	check := func(msgs []Message) {
		text := BuildCombinedNotification(msgs)
		if v := inertViolation(text); v != "" {
			t.Fatalf("rune %s reached the typed text %q", v, text)
		}
		if !strings.HasPrefix(text, "New message from ") && !strings.HasPrefix(text, "You have ") {
			t.Fatalf("text %q does not start with muxcode's own first word", text)
		}
	}
	for iter := 0; iter < 500; iter++ {
		n := 1 + iter%(notifyMaxSubjects+2)
		msgs := make([]Message, n)
		for i := range msgs {
			msgs[i] = Message{From: randField(), Type: randField(), Action: randField(), Payload: randField()}
		}
		check(msgs)
	}
	for n := 1; n <= notifyMaxSubjects+1; n++ {
		for off := 0; off < len(hostileFields); off++ {
			check(hostileMessages(n, off))
		}
	}
}

// TestBuildCombinedNotification_InertInARealShell types every form into sh in
// an empty directory: sh -n accepts it, no file appears, and the only error is
// the first word not being found. The incident's own pair stays readable as
// sender/action.
func TestBuildCombinedNotification_InertInARealShell(t *testing.T) {
	incident := []Message{
		{From: "launcher", Type: "request", Action: "context", Payload: "Read the project files for initial context"},
		{From: "plan", Type: "event", Action: "startup", Payload: "Session started at 11:23"},
	}
	cases := map[string][]Message{
		"incident pair":  incident,
		"single hostile": hostileMessages(1, 2),
		"three hostile":  hostileMessages(3, 5),
		"pointer form":   hostileMessages(notifyMaxSubjects+1, 0),
	}
	for name, msgs := range cases {
		t.Run(name, func(t *testing.T) {
			text := BuildCombinedNotification(msgs)
			if !shellSyntaxOK(text) {
				t.Fatalf("sh -n rejects %q", text)
			}
			created, stderr := runInShell(t, text)
			if len(created) != 0 {
				t.Errorf("typing %q into sh created %v", text, created)
			}
			first := strings.Fields(text)[0]
			if len(stderr) != 1 || !strings.Contains(stderr[0], first) || !strings.Contains(stderr[0], "not found") {
				t.Errorf("sh attempted more than the first word %q: stderr %q", first, stderr)
			}
		})
	}
	if text := BuildCombinedNotification(incident); !strings.Contains(text, "launcher/context:") || !strings.Contains(text, "plan/startup:") {
		t.Errorf("the notification must still name each sender and action: %q", text)
	}
}

// TestBuildCombinedNotification_OldFormFailsBothChecks is the negative control
// for the two tests above: the pre-MUX-262 form carries disallowed runes, and
// typed into sh it leaves the incident's `context]` and `startup]` files.
//
// muxcode:control
func TestBuildCombinedNotification_OldFormFailsBothChecks(t *testing.T) {
	old := preMUX262Notification([]Message{
		{From: "launcher", Action: "context", Payload: "Read the project files for initial context"},
		{From: "plan", Action: "startup", Payload: "Session started at 11:23"},
	})
	if inertViolation(old) == "" {
		t.Fatalf("the rune check passes the old form %q, so it cannot catch a revert", old)
	}
	created, _ := runInShell(t, old)
	want := map[string]bool{"context]": true, "startup]": true}
	for _, f := range created {
		delete(want, f)
	}
	if len(want) != 0 {
		t.Errorf("the shell check did not reproduce the incident: created %v", created)
	}
}

// TestShellInert_KeepsWordsDropsOperators pins the mapping on the spec's
// example and on ordinary payload text.
func TestShellInert_KeepsWordsDropsOperators(t *testing.T) {
	for in, want := range map[string]string{
		"[launcher>context]":                  "launcher context",
		"run ./build.sh --fast; rm -rf build": "run ./build.sh --fast rm -rf build",
		"echo $(whoami) `id` & done":          "echo whoami id done",
		"  a\n\tb  ":                          "a b",
		"Build succeeded — 0 errors ✓":        "Build succeeded 0 errors",
		"édition 漢字 v1.2:ok":                  "édition 漢字 v1.2:ok",
	} {
		if got := shellInert(in); got != want {
			t.Errorf("shellInert(%q) = %q, want %q", in, got, want)
		}
	}
}
