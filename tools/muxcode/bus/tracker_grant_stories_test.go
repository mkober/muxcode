package bus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// MUX-258 Phase 1: an epic's loop resolves stories=, one grant covers every
// story it names, and each stage names its story from the active doc.

const storiesPrompt = "Approve tracker updates: TRACKED epic=PBP1-5337 stories=PBP1-5367,PBP1-5368 subtasks=PBP1-5401 issue=none"

func TestParseTrackerTargetsReadsStories(t *testing.T) {
	story, targets := parseTrackerTargets(storiesPrompt)
	if story != "" || strings.Join(targets, ",") != "PBP1-5337,PBP1-5367,PBP1-5368,PBP1-5401" {
		t.Errorf("story %q, targets %v; want no story and the epic, both stories and the subtask", story, targets)
	}
	if _, targets := parseTrackerTargets("the stories PBP1-5367 and PBP1-5368 are in prose"); len(targets) != 0 {
		t.Errorf("keys in prose read as targets: %v", targets)
	}
}

// A resolve line naming only stories= waits for a person, and its grant
// covers the second story as well as the first — but no key outside it.
func TestStoriesGrantCoversEveryStory(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, storiesPrompt)
	gr, err := readTrackerGrant(runTestSession, run.ID)
	if err != nil {
		t.Fatalf("no grant after a stories= consent was approved: %v", err)
	}
	for _, payload := range []string{"Transition story=PBP1-5367 to In Progress", "Transition story=PBP1-5368 to In Progress"} {
		if why := trackerItemsDenial(runTestSession, gr, "jira-write", payload); why != "" {
			t.Errorf("%q refused: %q", payload, why)
		}
	}
	if why := trackerItemsDenial(runTestSession, gr, "jira-write", "Transition story=PBP1-5369 to Done"); !strings.Contains(why, "PBP1-5369") {
		t.Errorf("a story outside the grant: deny = %q, want one naming PBP1-5369", why)
	}
}

// A reused doc's ## Tracker section can map a subtask the run's grant never
// covered (PR #315 review). ${active_subtasks} puts the mapping in the stage's
// payload, so the grant check refuses it; a doc mapping only granted subtasks,
// and one mapping none, are the controls.
func TestStoryStageNamesMappedSubtasksForTheGrant(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, storiesPrompt)
	gr, err := readTrackerGrant(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	run.Intent = "PBP1-5337"
	spec := filepath.Join(repo, "PBP1-5367-auth.md")
	for _, tc := range []struct{ name, tracker, names, denies string }{
		{"granted", "Phase 1: PBP1-5401\n", "subtasks=PBP1-5401,", ""},
		{"none mapped", "", "subtasks=none,", ""},
		{"ungranted", "Phase 1: PBP1-5401\nPhase 2: PBP1-5499\n", "subtasks=PBP1-5401,PBP1-5499,", "PBP1-5499"},
	} {
		doc := "# PBP1-5367 Auth\n\n## Tracker\n\n" + tc.tracker + "\n## Status\n\nIn Progress, see PBP1-5498\n"
		if err := os.WriteFile(spec, []byte(doc), 0644); err != nil {
			t.Fatal(err)
		}
		if err := WriteActiveSpec(runTestSession, spec); err != nil {
			t.Fatal(err)
		}
		payload := interpolateGraphMessage(runTestSession, run, storyStageRules+"Stage STARTED.", "")
		if !strings.Contains(payload, tc.names) {
			t.Errorf("%s: payload does not name %q: %s", tc.name, tc.names, payload)
		}
		why := trackerItemsDenial(runTestSession, gr, "jira-write", payload)
		switch {
		case tc.denies == "" && why != "":
			t.Errorf("%s: refused: %s", tc.name, why)
		case tc.denies != "" && !strings.Contains(why, tc.denies):
			t.Errorf("%s: deny = %q, want one naming %s", tc.name, why, tc.denies)
		}
	}
}

func resolveConsentGraph() *Graph {
	return &Graph{
		Name:  "resolve-consent",
		Start: "resolve",
		Nodes: []Node{
			{ID: "resolve", Type: NodeSend, Role: "plan", Action: "story-read", Message: "resolve the items"},
			{ID: "consent", Type: NodeWaitHuman, TrackerConsent: true, Message: "Approve tracker updates for: ${output:resolve}"},
			{ID: "j", Type: NodeSend, Role: "plan", Action: "jira-write", Message: "Comment on story=PBP1-5367"},
		},
		Edges: []Edge{{From: "resolve", To: "consent"}, {From: "consent", To: "j"}},
	}
}

// storiesReply is a resolve reply listing n stories after the epic.
func storiesReply(n int) string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("PBP1-%d", 10000+i)
	}
	return "TRACKED epic=PBP1-5337 stories=" + strings.Join(keys, ",") + " subtasks=none issue=none EXIT=0"
}

// A resolve report longer than a gate can show fails the consent: nothing is
// offered for approval and no grant exists. A report that fits waits for a
// person as usual.
func TestTruncatedResolveRefusedAtConsent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stories int
		want    string
	}{
		{"fits", 10, GraphNodeWaiting},
		{"cut", 300, GraphNodeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinCompiledAuthorities(t)
			pinActor(t, "auto")
			reply := storiesReply(tc.stories)
			if fits := len(reply) <= maxInterpolatedOutput; fits != (tc.want == GraphNodeWaiting) {
				t.Fatalf("fixture: a %d-byte reply does not exercise %s", len(reply), tc.name)
			}
			run := createTestRun(t, resolveConsentGraph())
			step(t, runTestSession, run.ID)
			completeSendNodeWithReply(t, runTestSession, run.ID, "resolve", "plan", reply)
			for i := 0; i < 3; i++ {
				step(t, runTestSession, run.ID)
			}
			if s := nodeState(t, runTestSession, run.ID, "consent"); s != tc.want {
				t.Fatalf("consent state %q, want %q", s, tc.want)
			}
			if tc.want != GraphNodeFailed {
				return
			}
			if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "consent", "pending")); err == nil {
				t.Error("a cut item list was offered for approval")
			}
			if _, err := readTrackerGrant(runTestSession, run.ID); err == nil {
				t.Error("a cut item list was granted")
			}
			if st, _ := ReadNodeStatus(runTestSession, run.ID, "consent"); !strings.Contains(st.Output, "granted in part") {
				t.Errorf("consent output %q does not say why it was refused", st.Output)
			}
		})
	}
}

func TestActiveStoryNamesTheActiveDocsKey(t *testing.T) {
	useTempBusDir(t)
	if err := os.MkdirAll(BusDir(runTestSession), 0755); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	const msg = "Transition story=${active_story} to In Progress"
	if got := interpolateGraphMessage(runTestSession, nil, msg, ""); got != "Transition story=none to In Progress" {
		t.Errorf("no active doc: %q", got)
	}
	for file, want := range map[string]string{
		"PBP1-5367-web-app-foundation.md": "PBP1-5367",
		"PBP1-5367.md":                    "PBP1-5367",
		"web-app-foundation.md":           "none",
		"PBP1-53677x-notes.md":            "none",
	} {
		spec := filepath.Join(repo, file)
		if err := os.WriteFile(spec, []byte("# doc\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := WriteActiveSpec(runTestSession, spec); err != nil {
			t.Fatal(err)
		}
		if got := interpolateGraphMessage(runTestSession, nil, msg, ""); got != "Transition story="+want+" to In Progress" {
			t.Errorf("active doc %s: %q, want story=%s", file, got, want)
		}
	}
}
