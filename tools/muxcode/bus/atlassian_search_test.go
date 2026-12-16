package bus

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// searchPage is one /search/jql response: keys, the cursor, and isLast when
// set (nil omits it, as Jira may).
type searchPage struct {
	keys   []string
	next   string
	isLast *bool
}

func (p searchPage) body() []byte {
	issues := make([]map[string]any, len(p.keys))
	for i, k := range p.keys {
		issues[i] = map[string]any{"key": k, "fields": map[string]any{"summary": "s " + k, "status": map[string]any{"name": "To Do"}}}
	}
	out := map[string]any{"issues": issues}
	if p.next != "" {
		out["nextPageToken"] = p.next
	}
	if p.isLast != nil {
		out["isLast"] = *p.isLast
	}
	data, _ := json.Marshal(out)
	return data
}

// serveSearch answers page n of a search with pages[n], keyed by the
// nextPageToken the request carries ("" for the first), and records each
// token it was asked for.
func serveSearch(t *testing.T, pages map[string]searchPage) (*AtlassianConfig, *[]string) {
	t.Helper()
	var asked []string
	cfg := serveJira(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NextPageToken string `json:"nextPageToken"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked = append(asked, req.NextPageToken)
		page, ok := pages[req.NextPageToken]
		if !ok {
			http.Error(w, "unknown page", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(page.body())
	})
	return cfg, &asked
}

func boolPtr(b bool) *bool { return &b }

// An epic with more stories than one page holds is returned whole (PR #315
// review: the first page alone let the story loop read NO-STORIES-REMAINING
// with stories left).
func TestJiraSearchFollowsEveryPage(t *testing.T) {
	cfg, asked := serveSearch(t, map[string]searchPage{
		"":   {keys: []string{"PBP1-1", "PBP1-2"}, next: "p2", isLast: boolPtr(false)},
		"p2": {keys: []string{"PBP1-3"}, isLast: boolPtr(true)},
	})
	issues, n, err := JiraSearch(cfg, "parent = PBP1-5337", 2)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, i := range issues {
		keys = append(keys, i.Key)
	}
	if strings.Join(keys, ",") != "PBP1-1,PBP1-2,PBP1-3" || n != 3 {
		t.Errorf("got %v (n=%d), want all three pages' issues", keys, n)
	}
	if strings.Join(*asked, ",") != ",p2" {
		t.Errorf("asked for pages %q, want the first then p2", *asked)
	}
}

// A single last page — with or without isLast — is the control: one request.
func TestJiraSearchSinglePage(t *testing.T) {
	for _, last := range []*bool{boolPtr(true), nil} {
		cfg, asked := serveSearch(t, map[string]searchPage{"": {keys: []string{"PBP1-1"}, isLast: last}})
		issues, _, err := JiraSearch(cfg, "x", 50)
		if err != nil || len(issues) != 1 || len(*asked) != 1 {
			t.Errorf("isLast %v: issues %v, err %v, %d requests", last, issues, err, len(*asked))
		}
	}
}

// A result that cannot be read whole is an error, never a partial list.
func TestJiraSearchRefusesAPartialResult(t *testing.T) {
	cfg, _ := serveSearch(t, map[string]searchPage{"": {keys: []string{"PBP1-1"}, isLast: boolPtr(false)}})
	if issues, _, err := JiraSearch(cfg, "x", 50); err == nil || issues != nil {
		t.Errorf("no cursor on a non-last page: issues %v, err %v — want an error and no issues", issues, err)
	}

	endless := map[string]searchPage{}
	for i := 0; i <= jiraSearchMaxPages; i++ {
		token := ""
		if i > 0 {
			token = fmt.Sprintf("p%d", i)
		}
		endless[token] = searchPage{keys: []string{fmt.Sprintf("PBP1-%d", i)}, next: fmt.Sprintf("p%d", i+1), isLast: boolPtr(false)}
	}
	cfg, asked := serveSearch(t, endless)
	issues, _, err := JiraSearch(cfg, "x", 1)
	if err == nil || issues != nil || !strings.Contains(err.Error(), "narrow the query") {
		t.Errorf("past the page cap: issues %d, err %v — want a refusal", len(issues), err)
	}
	if len(*asked) != jiraSearchMaxPages {
		t.Errorf("%d pages requested, want the cap of %d", len(*asked), jiraSearchMaxPages)
	}
}
