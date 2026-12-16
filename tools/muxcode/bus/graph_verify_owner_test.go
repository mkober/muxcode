package bus

import "testing"

// MUX-251: every builtin review node is classified by whether a verify-spec
// node is reachable from it. A review node missing from the table fails, so a
// new template is classified on purpose, not by default.
func TestVerifyNodeReachable_Builtins(t *testing.T) {
	want := map[string]map[string]string{
		"30-build-test-review":   {"review": ""},
		"50-spec-to-pr":          {"review": "update-spec", "close-review": "close-verify"},
		"55-defect-backlog-loop": {"review": "update-spec", "pr-review": "update-spec"},
		"57-epic-story-loop":     {"review": "update-spec", "pr-review": "update-spec"},
		"70-pr-local-review":     {"review": ""},
		"80-pr-review-fix":       {"review": ""},
		"90-ci-fix":              {"review": ""},
	}
	seen := 0
	for name, src := range builtinGraphJSON {
		g, err := ParseGraph([]byte(src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, n := range g.Nodes {
			if n.Type != NodeSend || n.Role != "review" {
				continue
			}
			expect, ok := want[name][n.ID]
			if !ok {
				t.Errorf("%s review node %q is not classified here", name, n.ID)
				continue
			}
			seen++
			got, owned := g.VerifyNodeReachable(n.ID)
			if got != expect || owned != (expect != "") {
				t.Errorf("%s %s: reachable verify node %q (owned %v), want %q", name, n.ID, got, owned, expect)
			}
		}
	}
	if seen != 10 {
		t.Errorf("classified %d builtin review nodes, want 10 — a template lost one", seen)
	}
}

// A user template with a review and no plan node is not owned; nor is one
// whose verify-spec runs only before the review — reachability follows edges
// forward, never back.
func TestVerifyNodeReachable_UserTemplates(t *testing.T) {
	for _, tc := range []struct {
		name, src string
	}{
		{"no plan node", `{"name":"u","start":"review","nodes":[
			{"id":"review","type":"send","role":"review","action":"review","message":"r"},
			{"id":"fix","type":"send","role":"edit","action":"fix","message":"f"}],
			"edges":[{"from":"review","to":"fix","outcome":"failure"}]}`},
		{"verify upstream only", `{"name":"u","start":"verify","nodes":[
			{"id":"verify","type":"send","role":"plan","action":"verify-spec","message":"v"},
			{"id":"review","type":"send","role":"review","action":"review","message":"r"},
			{"id":"fix","type":"send","role":"edit","action":"fix","message":"f"}],
			"edges":[{"from":"verify","to":"review"},{"from":"review","to":"fix","outcome":"failure"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := ParseGraph([]byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := g.VerifyNodeReachable("review"); ok {
				t.Errorf("owned by %q, want not owned", v)
			}
		})
	}
}

// A verify-spec addressed to the hosted docs role reaches plan's inbox, so it
// owns the review as plan's own would; another role's verify-spec does not.
func TestVerifyNodeReachable_HostedDocsRole(t *testing.T) {
	for _, tc := range []struct {
		role  string
		owned bool
	}{{"docs", true}, {"plan", true}, {"edit", false}} {
		t.Run(tc.role, func(t *testing.T) {
			g, err := ParseGraph([]byte(`{"name":"u","start":"review","nodes":[
				{"id":"review","type":"send","role":"review","action":"review","message":"r"},
				{"id":"verify","type":"send","role":"` + tc.role + `","action":"verify-spec","message":"v"},
				{"id":"fix","type":"send","role":"edit","action":"fix","message":"f"}],
				"edges":[{"from":"review","to":"verify"},{"from":"review","to":"fix","outcome":"failure"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := g.VerifyNodeReachable("review"); ok != tc.owned {
				t.Errorf("owned = %v, want %v", ok, tc.owned)
			}
		})
	}
}
