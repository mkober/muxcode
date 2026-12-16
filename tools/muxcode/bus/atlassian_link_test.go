package bus

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// serveJira answers every request with handler on a pipe server and points
// the Atlassian client at it.
func serveJira(t *testing.T, handler http.HandlerFunc) *AtlassianConfig {
	t.Helper()
	server := newPipeServer(handler)
	prev := atlassianHTTPClient
	atlassianHTTPClient = server.Client()
	t.Cleanup(func() {
		atlassianHTTPClient = prev
		server.Close()
	})
	return &AtlassianConfig{JiraBaseURL: server.URL, UserEmail: "u@example.com", APIToken: "t"}
}

// PBP1-5368's links in Jira's IssueLink shape, derived (not captured raw) from
// what MUX-258 read on 2026-12-16: blocked by 5367, which sits under
// inwardIssue, and itself blocking 5369 under outwardIssue.
const blockedStoryJSON = `{"fields": {"summary": "Auth", "status": {"name": "To Do"},
  "issuetype": {"name": "Story"}, "priority": {"name": "High"},
  "issuelinks": [
    {"type": {"name": "Blocks", "inward": "is blocked by", "outward": "blocks"},
     "inwardIssue": {"key": "PBP1-5367", "fields": {"summary": "Foundation", "status": {"name": "In Progress"}}}},
    {"type": {"name": "Blocks", "inward": "is blocked by", "outward": "blocks"},
     "outwardIssue": {"key": "PBP1-5369", "fields": {"summary": "Roles", "status": {"name": "To Do"}}}}
  ]}}`

func TestJiraReadPrintsLinksAsJiraHoldsThem(t *testing.T) {
	cfg := serveJira(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(blockedStoryJSON))
	})
	out, err := JiraRead(cfg, "PBP1-5368")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"is blocked by PBP1-5367", "blocks PBP1-5369"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, wrong := range []string{"  blocks PBP1-5367", "is blocked by PBP1-5369"} {
		if strings.Contains(out, wrong) {
			t.Errorf("output prints the inverted %q:\n%s", wrong, out)
		}
	}
}

// "link Blocks A B" means A blocks B, so A is posted as the inwardIssue —
// the end JiraRead labels "is blocked by" from B's side.
func TestJiraLinkPostsSourceAsInwardIssue(t *testing.T) {
	var body struct {
		InwardIssue  struct{ Key string } `json:"inwardIssue"`
		OutwardIssue struct{ Key string } `json:"outwardIssue"`
	}
	cfg := serveJira(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(201)
	})
	out, err := JiraLinkIssues(cfg, "Blocks", "PBP1-5367", "PBP1-5368")
	if err != nil {
		t.Fatal(err)
	}
	if body.InwardIssue.Key != "PBP1-5367" || body.OutwardIssue.Key != "PBP1-5368" {
		t.Errorf("posted inward %q, outward %q; want 5367 blocking 5368 as inward 5367, outward 5368",
			body.InwardIssue.Key, body.OutwardIssue.Key)
	}
	if out != "Linked PBP1-5367 -[Blocks]-> PBP1-5368" {
		t.Errorf("output %q", out)
	}
}
