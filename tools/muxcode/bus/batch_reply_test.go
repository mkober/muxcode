package bus

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// shippedAgentDefinition reads agents/<name>.md from the repository root.
func shippedAgentDefinition(t *testing.T, name string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(thisFile))))
	data, err := os.ReadFile(filepath.Join(repoRoot, "agents", name+".md"))
	if err != nil {
		t.Fatalf("read agents/%s.md: %v", name, err)
	}
	return string(data)
}

// runProcedureProblems returns what is wrong with the run definition's
// log-sourcing procedure — the text from "Procedure:" to "This ordering
// matters" — for a batch delivery. MUX-222: steps 1–2 once said to find "the
// most recent" request and execute only it while step 3 said to reply "one
// per request", so a two-request batch was executed once and answered twice.
func runProcedureProblems(def string) []string {
	start := strings.Index(def, "Procedure:")
	end := strings.Index(def, "This ordering matters")
	if start < 0 || end < start {
		return []string{"procedure section (\"Procedure:\" … \"This ordering matters\") not found"}
	}
	proc := strings.Join(strings.Fields(def[start:end]), " ")
	var problems []string
	if strings.Contains(proc, "most recent") {
		problems = append(problems, "procedure selects \"the most recent\" request — a batch's other requests go unexecuted")
	}
	for _, want := range []string{
		"every request the delivery lists",
		"Execute only what this request's logged payload says.",
		"this request's own** delivered reply command",
		"Never send a reply for a request you did not execute",
	} {
		if !strings.Contains(proc, want) {
			problems = append(problems, "procedure lacks "+strconv.Quote(want))
		}
	}
	return problems
}

// TestRunDefinitionExecutesEveryRequestOfABatch pins agents/command-runner.md:
// each request of a batch is taken from the log, executed and answered by its
// own reply command, and no step narrows the procedure to one request.
func TestRunDefinitionExecutesEveryRequestOfABatch(t *testing.T) {
	for _, p := range runProcedureProblems(shippedAgentDefinition(t, "command-runner")) {
		t.Errorf("agents/command-runner.md: %s", p)
	}
}

// TestRunProcedureProblemsRejectsTheMostRecentWording is the negative control:
// the pre-MUX-222 procedure — one request executed, one reply per request —
// must be rejected, so the pin above cannot pass on wording it exists to stop.
func TestRunProcedureProblemsRejectsTheMostRecentWording(t *testing.T) {
	old := "Procedure:\n\n" +
		"1. Read `muxcode history run` and find the most recent `[request:*]` addressed\n   to you from a known agent.\n" +
		"2. **Execute only what that logged payload says.** Run nothing that is not in\n   it.\n" +
		"3. Reply with the delivered reply command for that request, as written — one per request when several arrived together.\n\n" +
		"This ordering matters."
	got := runProcedureProblems(old)
	if len(got) == 0 || !strings.Contains(got[0], "most recent") {
		t.Errorf("old wording not rejected for selecting one request: %q", got)
	}
}

// TestSendWakeUp_BatchStaysQueuedWithItsReplyLines is MUX-189 on the
// listenerless roads after MUX-262: the wake types one fixed sentence and
// leaves every request queued, so the agent's own `muxcode inbox` shows each
// with its own "To reply" line to its own sender (FormatMessage). Before
// MUX-189 a typed batch named the last request's reply alone and the first
// one's task expired though the agent answered it.
func TestSendWakeUp_BatchStaysQueuedWithItsReplyLines(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider Provider
		pane     string
	}{
		{"opencode", &OpenCodeProvider{}, "╭──────╮\n│ >    │\n╰──────╯"},
		{"codex-scrape", &CodexProvider{}, codexIdleReviewFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := "mux189-two-" + tc.name
			injectionTestSession(t, session)
			calls := stubInjectionPane(t, tc.pane, nil)
			first := NewMessage("plan", "build", "request", "build", "Build the docs site FIRST-REQUEST", "")
			second := NewMessage("edit", "build", "request", "build", "Run the build SECOND-REQUEST", "")
			for _, m := range []Message{first, second} {
				if err := SendNoCC(session, m); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.provider.SendWakeUp(session, "build", true); err != nil {
				t.Fatalf("SendWakeUp: %v", err)
			}
			typed := strings.Join(sentKeys(*calls), "\n")
			if strings.Contains(typed, "REQUEST") {
				t.Errorf("no message text may be typed: %q", typed)
			}
			msgs, _ := Peek(session, "build")
			if len(msgs) != 2 {
				t.Fatalf("both requests must stay queued for the agent's own read, have %d", len(msgs))
			}
			read := FormatMessage(msgs[0]) + FormatMessage(msgs[1])
			for _, want := range []string{
				"To reply: muxcode send plan <action> \"<message>\" --type response --reply-to " + first.ID,
				"To reply: muxcode send edit <action> \"<message>\" --type response --reply-to " + second.ID,
			} {
				if !strings.Contains(read, want) {
					t.Errorf("missing per-request reply line %q in %q", want, read)
				}
			}
		})
	}
}

// TestConsumeInboxForHook_EveryRequestCarriesItsOwnReply records MUX-189's
// Phase 1 finding for the Codex hook road: hook stop and prompt-submit hand
// the agent the whole inbox, not one request per prompt, but each message is
// rendered by FormatMessage with its own "To reply" line naming its id and
// reply target, so a batch of two is answerable twice. Unaffected by the
// defect; this guards that it stays so.
func TestConsumeInboxForHook_EveryRequestCarriesItsOwnReply(t *testing.T) {
	useTempBusDir(t)
	session := testSession(t)
	first := NewMessage("plan", "build", "request", "build", "Build the docs site", "")
	second := NewMessage("edit", "build", "request", "build", "Run the build", "")
	for _, m := range []Message{first, second} {
		if err := AppendToInbox(session, "build", m); err != nil {
			t.Fatal(err)
		}
	}
	d := ConsumeInboxForHook(session, "build", true)
	if d.Requests != 2 {
		t.Fatalf("the hook road must deliver both requests in one prompt, got %d (%q)", d.Requests, d.Text)
	}
	for _, want := range []string{
		"To reply: muxcode send plan <action> \"<message>\" --type response --reply-to " + first.ID,
		"To reply: muxcode send edit <action> \"<message>\" --type response --reply-to " + second.ID,
	} {
		if !strings.Contains(d.Text, want) {
			t.Errorf("missing per-request reply line %q in %q", want, d.Text)
		}
	}
}
