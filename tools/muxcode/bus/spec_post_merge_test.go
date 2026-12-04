package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// MUX-252 Phase 2: boxes under `### Post-merge` are read apart from every
// other open box, which still blocks close-out — including a Deferred one.
func TestSpecOpenItemSets_PostMerge(t *testing.T) {
	for _, tc := range []struct {
		name, content   string
		open, postMerge []string
	}{
		{"post-merge only",
			"## Implementation\n### Phase 1: A\n- [x] a\n### Post-merge\n- [ ] verify in prod\n- [ ] Jira to Done\n",
			nil, []string{"verify in prod", "Jira to Done"}},
		{"post-merge beside an open phase item",
			"## Implementation\n### Phase 1: A\n- [ ] still open\n### Post-merge\n- [ ] verify in prod\n",
			[]string{"still open"}, []string{"verify in prod"}},
		{"post-merge beside an open deferred item",
			"## Implementation\n### Phase 1: A\n- [x] a\n### Deferred\n- [ ] parked\n### Post-merge\n- [ ] verify in prod\n",
			[]string{"parked"}, []string{"verify in prod"}},
		{"no heading at all",
			"## Implementation\n### Phase 1: A\n- [ ] open one\n- [x] done\n",
			[]string{"open one"}, nil},
		{"heading ends at the next level-3 heading, not at a level-4 one",
			"## Implementation\n### Post-merge\n#### Notes\n- [ ] verify in prod\n### Phase 2: B\n- [ ] phase work\n",
			[]string{"phase work"}, []string{"verify in prod"}},
		{"outside the implementation section it marks nothing",
			"## Requirements\n### Post-merge\n- [ ] criterion\n## Implementation\n### Phase 1: A\n- [x] a\n",
			[]string{"criterion"}, nil},
		{"a fenced example is no heading and no item",
			"## Implementation\n```\n### Post-merge\n- [ ] example\n```\n- [ ] real open\n",
			[]string{"real open"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "spec.md")
			if err := os.WriteFile(path, []byte(tc.content), 0644); err != nil {
				t.Fatal(err)
			}
			open, postMerge, err := SpecOpenItemSets(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(open, "|") != strings.Join(tc.open, "|") || strings.Join(postMerge, "|") != strings.Join(tc.postMerge, "|") {
				t.Errorf("open=%q postMerge=%q, want open=%q postMerge=%q", open, postMerge, tc.open, tc.postMerge)
			}
			if n, names, _ := SpecOpenItems(path); n != len(tc.open) || strings.Join(names, "|") != strings.Join(tc.open, "|") {
				t.Errorf("SpecOpenItems = %d %q, want the non-post-merge set %q", n, names, tc.open)
			}
		})
	}
}

// Like Deferred, the heading ends the phase above it: a post-merge box never
// holds the phase loop.
func TestPostMergeItemDoesNotHoldItsPhase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.md")
	content := "## Implementation\n### Phase 1: A\n- [x] a\n### Post-merge\n- [ ] verify in prod\n### Phase 2: B\n- [ ] b\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	p, found, err := SpecCurrentPhase(path)
	if err != nil || !found || p.Number != 2 {
		t.Errorf("current phase %d (found %v, err %v), want 2", p.Number, found, err)
	}
}

// The close-out guard accepts a spec whose only open boxes are post-merge, and
// still refuses — naming the item — when anything else is open beside them.
func TestPostMergeOnlySpecPassesTheSpecCompleteGuard(t *testing.T) {
	isolateLifecycle(t)
	g := &Graph{Name: "g", Start: "close", Nodes: []Node{{ID: "close", Type: NodeSend, Role: "plan", Action: "update-docs", Message: "close", Guard: GuardSpecComplete}}}
	run := createTestRun(t, g)

	writeSpecFixture(t, "## Implementation\n### Phase 1: A\n- [x] a\n### Post-merge\n- [ ] verify in prod\n")
	if !specCompleteGuardAllows(runTestSession, run, &g.Nodes[0]) {
		t.Fatal("the guard refused a spec whose only open item is post-merge")
	}
	for _, other := range []string{
		"### Phase 1: A\n- [ ] open phase item\n",
		"### Phase 1: A\n- [x] a\n### Deferred\n- [ ] open phase item\n",
	} {
		writeSpecFixture(t, "## Implementation\n"+other+"### Post-merge\n- [ ] verify in prod\n")
		if specCompleteGuardAllows(runTestSession, run, &g.Nodes[0]) {
			t.Errorf("the guard allowed close-out with an item open beside post-merge:\n%s", other)
		}
	}
	rows := strings.Join(lifecycleDetails(t, "graph-guard-declined"), "\n")
	if !strings.Contains(rows, "open phase item") || strings.Contains(rows, "verify in prod") {
		t.Errorf("declines %q must name the open item and not the post-merge one", rows)
	}
}
