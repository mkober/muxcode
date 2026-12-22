package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hostilePayload holds every shell hazard a full-payload road used to type: a
// separator, a background job, command substitution, a redirect and a newline.
const hostilePayload = "fix it; touch pwned && echo $(touch subst) > out\ntouch nextline"

// pointerPrefix opens every pointer promptPointer types.
const pointerPrefix = "New message for "

// expandPointer returns the payload a typed pointer names — read from its
// file, the trailing newline dropped — or typed itself when it is no pointer.
// Tests that check what a road delivers read through it, since a full payload
// now reaches the agent by reference.
func expandPointer(typed string) string {
	i := strings.LastIndex(typed, ": ")
	if !strings.HasPrefix(typed, pointerPrefix) || i < 0 {
		return typed
	}
	b, err := os.ReadFile(typed[i+2:])
	if err != nil {
		return typed
	}
	return strings.TrimSuffix(string(b), "\n")
}

// typedLiterals returns the text of every `send-keys -l` call.
func typedLiterals(calls [][]string) []string {
	var out []string
	for _, c := range calls {
		if len(c) > 0 && c[0] == "send-keys" && argvContains(c, "-l") {
			out = append(out, c[len(c)-1])
		}
	}
	return out
}

// pointerFile returns the payload file a pointer names, read whole.
func pointerFile(t *testing.T, pointer string) string {
	t.Helper()
	i := strings.LastIndex(pointer, ": ")
	if i < 0 {
		t.Fatalf("no file named in %q", pointer)
	}
	b, err := os.ReadFile(pointer[i+2:])
	if err != nil {
		t.Fatalf("reading the payload file named in %q: %v", pointer, err)
	}
	return string(b)
}

// MUX-262 review: every TUI prompt goes by reference — a hostile one and an
// ordinary command with no operator alike, since "touch marker" runs if a
// shell reads it. The pointer creates nothing in a real shell, and its file
// holds the prompt byte for byte.
func TestPromptPointer_EveryPromptByReference(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	session := "inert-injection"
	injectionTestSession(t, session)
	for _, text := range append(append([]string{"touch marker", "run the build"}, hostileFields...), hostilePayload) {
		typed, err := promptPointer(session, "build", text)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if !strings.HasPrefix(typed, pointerPrefix) {
			t.Errorf("%q: user text must never be typed, got %q", text, typed)
		}
		if v := inertViolation(typed); v != "" {
			t.Errorf("%q: the pointer holds %s: %q", text, v, typed)
		}
		if created, _ := runInShell(t, typed); len(created) != 0 {
			t.Errorf("%q: the pointer created %v when a shell read it", text, created)
		}
		if got := pointerFile(t, typed); got != text {
			t.Errorf("%q: the prompt file holds %q", text, got)
		}
	}
}

// MUX-262 review: a prompt that cannot be stored losslessly — the store
// unwritable, or a bus path a shell would act on — is refused with nothing
// typed and nothing left behind; once storage works the same prompt goes
// through with its bytes intact.
func TestInjectPromptText_StorageFailureTypesNothing(t *testing.T) {
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	text := "fix it; it's \"quoted\"\nsecond line"
	noKeys := func(calls [][]string) {
		t.Helper()
		for _, k := range sentKeys(calls) {
			t.Errorf("nothing may be typed when the prompt cannot be stored, sent %q", k)
		}
	}

	SetBusDirBase(t.TempDir())
	defer ResetBusDirBase()
	calls := captureTmuxWithPane(t, "❯ \n  ⏵⏵ bypass permissions on (shift+tab to cycle)")
	store := filepath.Join(BusDir("s"), "injected")
	if err := os.MkdirAll(BusDir("s"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InjectPromptText("s", "edit", text); err == nil {
		t.Error("an unwritable prompt store must fail the injection")
	}
	noKeys(*calls)

	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	if _, err := InjectPromptText("s", "edit", text); err != nil {
		t.Fatalf("the retry must deliver once storage works: %v", err)
	}
	var delivered string
	for _, lit := range typedLiterals(*calls) {
		delivered = expandPointer(lit)
	}
	if delivered != text {
		t.Errorf("the retry must carry the original bytes, got %q", delivered)
	}

	SetBusDirBase(filepath.Join(t.TempDir(), "it's"))
	*calls = nil
	if _, err := InjectPromptText("s", "edit", text); err == nil {
		t.Error("a bus path that is not shell-inert must fail the injection")
	}
	noKeys(*calls)
	if entries, _ := os.ReadDir(filepath.Join(BusDir("s"), "injected")); len(entries) != 0 {
		t.Errorf("a refused prompt must leave no file, found %d", len(entries))
	}
}

// The summary notification road types its already-inert text unchanged and
// stores nothing; only the TUI prompt goes by reference. Replaces
// TestInertInjection_InertTextTypedAsIs, whose TUI half the MUX-262 review
// removed (user text is never typed).
//
// muxcode:control
func TestSummaryWake_InertTextTypedAsIs(t *testing.T) {
	session := "inert-summary-asis"
	injectionTestSession(t, session)
	calls := stubForegroundSequence(t, "claude")
	text := "New message from edit, request:build: run the build"
	if err := SendWakeUpWithText(session, "build", &ClaudeCodeProvider{}, text, true); err != nil {
		t.Fatalf("summary wake into a live composer: %v", err)
	}
	if typed := typedLiterals(*calls); len(typed) != 1 || typed[0] != text {
		t.Errorf("inert summary text must be typed unchanged, got %q", typed)
	}
	if entries, _ := os.ReadDir(filepath.Join(BusDir(session), "injected")); len(entries) != 0 {
		t.Errorf("no prompt file may be written for a summary, found %d", len(entries))
	}
}

// assertFixedSentence checks a road typed exactly want — shell-inert, creating
// nothing when a real shell runs it — and that the hostile request is still in
// role's inbox, payload whole, for the agent's own `muxcode inbox`.
func assertFixedSentence(t *testing.T, calls [][]string, session, role, want string) {
	t.Helper()
	typed := typedLiterals(calls)
	if len(typed) != 1 || typed[0] != want {
		t.Fatalf("want exactly %q typed, got %q", want, typed)
	}
	if v := inertViolation(typed[0]); v != "" {
		t.Errorf("the sentence holds %s", v)
	}
	if created, _ := runInShell(t, typed[0]); len(created) != 0 {
		t.Errorf("the sentence created %v when a shell read it", created)
	}
	msgs, _ := Peek(session, role)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Payload, "touch pwned && echo $(touch subst) > out") {
		t.Errorf("the request must wait in the inbox, payload whole; have %+v", msgs)
	}
}

// MUX-262, the user's decision of 2026-12-21: every full-payload road — the
// Claude re-drive, the OpenCode wake and the scrape-road Codex wake — types one
// fixed sentence and never message text; the request waits in the inbox.
func TestFullPayloadRoads_TypeOnlyTheFixedSentence(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")

	t.Run("claude redrive", func(t *testing.T) {
		session := "inert-road-claude"
		injectionTestSession(t, session)
		calls := stubForegroundSequence(t, "claude")
		m := Message{ID: "MSG-HOSTILE-CL", From: "edit", To: "plan", Type: "request", Action: "plan", Payload: hostilePayload}
		n, err := redriveRequests(session, "plan", &ClaudeCodeProvider{}, []Message{m})
		if err != nil || n != 1 {
			t.Fatalf("redrive into a live composer: n=%d err=%v", n, err)
		}
		assertFixedSentence(t, *calls, session, "plan", InboxPointerSentence)
		if msgs, _ := Peek(session, "plan"); len(msgs) == 1 && !strings.HasPrefix(msgs[0].Payload, redriveNote) {
			t.Errorf("a re-queued request must say it is a re-drive: %q", msgs[0].Payload)
		}
	})

	t.Run("opencode", func(t *testing.T) {
		session := "inert-road-opencode"
		injectionTestSession(t, session)
		calls := stubPaneAndForeground(t, "╭──────╮\n│ >    │\n╰──────╯", "opencode")
		m := Message{ID: "MSG-HOSTILE-OC", From: "edit", To: "run", Type: "request", Action: "run", Payload: hostilePayload}
		if err := SendNoCC(session, m); err != nil {
			t.Fatalf("SendNoCC: %v", err)
		}
		if err := (&OpenCodeProvider{}).SendWakeUp(session, "run", true); err != nil {
			t.Fatalf("opencode wake: %v", err)
		}
		assertFixedSentence(t, *calls, session, "run", InboxPointerSentence)
	})

	t.Run("codex scrape", func(t *testing.T) {
		session := "inert-road-codex"
		injectionTestSession(t, session)
		calls := stubPaneAndForeground(t, codexComposerPane, "codex")
		m := Message{ID: "MSG-HOSTILE-CX", From: "edit", To: "build", Type: "request", Action: "build", Payload: hostilePayload}
		if err := SendNoCC(session, m); err != nil {
			t.Fatalf("SendNoCC: %v", err)
		}
		if err := (&CodexProvider{}).SendWakeUp(session, "build", true); err != nil {
			t.Fatalf("codex wake: %v", err)
		}
		want := codexScrapeSentence(session, "build")
		if !strings.Contains(want, ".codex/build/AGENTS.md") {
			t.Errorf("the scrape sentence must name the role's instructions file: %q", want)
		}
		assertFixedSentence(t, *calls, session, "build", want)
	})
}

// A re-driven request goes back to the inbox as its logged original: a
// daemon dispatch still renders its reply to edit, a guard denial rides with
// it (MUX-190), and a request still queued is not added twice.
func TestRedriveRequeue_KeepsReplyRouteAndGuardReason(t *testing.T) {
	session := "redrive-requeue"
	injectionTestSession(t, session)
	m := NewMessage("daemon", "commit", "request", "pr-read", "Read PR 7 and report", "")
	if err := EnsureMessageLogged(session, m); err != nil {
		t.Fatalf("EnsureMessageLogged: %v", err)
	}
	if n, err := redriveRequeue(session, "commit", []Message{m, m}); err != nil || n != 2 {
		t.Fatalf("redriveRequeue = %d, %v; want both entries counted", n, err)
	}
	msgs, _ := Peek(session, "commit")
	if len(msgs) != 1 {
		t.Fatalf("one queued row expected, not a duplicate; have %d", len(msgs))
	}
	read := FormatMessage(msgs[0])
	for _, want := range []string{redriveNote, "Read PR 7 and report", "To reply: muxcode send edit <action>", "--reply-to " + m.ID} {
		if !strings.Contains(read, want) {
			t.Errorf("the re-queued request lacks %q: %q", want, read)
		}
	}
}
