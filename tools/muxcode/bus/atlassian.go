package bus

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// jiraKeyPattern validates Jira issue keys (e.g. PROJ-123, PBP1-4365).
	jiraKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	// jiraKeyFindPattern extracts a Jira key embedded in a larger string such
	// as a branch name (e.g. "PBP1-456-add-validation" → "PBP1-456").
	jiraKeyFindPattern = regexp.MustCompile(`[A-Z][A-Z0-9]*-[0-9]+`)
	// pageIDPattern validates Confluence page IDs (numeric only).
	pageIDPattern = regexp.MustCompile(`^[0-9]+$`)
	// maxResponseSize limits API response body reads (10 MB).
	maxResponseSize int64 = 10 * 1024 * 1024
)

// JiraKeyFromString extracts the first Jira issue key from an arbitrary string
// (typically a branch name), or "" if none is present.
func JiraKeyFromString(s string) string {
	return jiraKeyFindPattern.FindString(s)
}

// AtlassianConfig holds Jira/Confluence connection settings.
type AtlassianConfig struct {
	JiraBaseURL       string // JIRA_BASE_URL
	ConfluenceBaseURL string // CONFLUENCE_BASE_URL (falls back to JIRA_BASE_URL)
	UserEmail         string // JIRA_USER_EMAIL
	APIToken          string // JIRA_API_TOKEN
}

// LoadAtlassianConfig reads credentials from .muxcode/config and ~/.config/muxcode/config.
// Config files are shell-sourceable KEY=VALUE files (no export prefix).
func LoadAtlassianConfig() (*AtlassianConfig, error) {
	env := make(map[string]string)

	// Load in order: user global first, then project-local (overrides)
	for _, path := range []string{
		filepath.Join(os.Getenv("HOME"), ".config", "muxcode", "config"),
		".muxcode/config",
	} {
		loadShellConfig(path, env)
	}

	// Also check env vars (highest priority)
	for _, key := range []string{"JIRA_BASE_URL", "CONFLUENCE_BASE_URL", "JIRA_USER_EMAIL", "JIRA_API_TOKEN"} {
		if v := os.Getenv(key); v != "" {
			env[key] = v
		}
	}

	cfg := &AtlassianConfig{
		JiraBaseURL:       env["JIRA_BASE_URL"],
		ConfluenceBaseURL: env["CONFLUENCE_BASE_URL"],
		UserEmail:         env["JIRA_USER_EMAIL"],
		APIToken:          env["JIRA_API_TOKEN"],
	}

	// Confluence falls back to Jira base URL
	if cfg.ConfluenceBaseURL == "" {
		cfg.ConfluenceBaseURL = cfg.JiraBaseURL
	}

	return cfg, nil
}

// loadShellConfig reads a KEY=VALUE config file into the provided map.
// Supports quoted values and skips comments/blanks.
func loadShellConfig(path string, env map[string]string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Strip optional "export " prefix
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx < 1 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		// Strip surrounding quotes
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		env[key] = val
	}
}

// --- HTTP helpers ---

var atlassianHTTPClient = &http.Client{Timeout: 30 * time.Second}

func atlassianRequest(method, url string, body io.Reader, cfg *AtlassianConfig) (*http.Response, error) {
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(cfg.UserEmail, cfg.APIToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return atlassianHTTPClient.Do(req)
}

func readResponseBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
}

func validateJiraKey(key string) error {
	if !jiraKeyPattern.MatchString(key) {
		return fmt.Errorf("invalid Jira issue key: %q (expected format: PROJ-123)", key)
	}
	return nil
}

func validatePageID(id string) error {
	if !pageIDPattern.MatchString(id) {
		return fmt.Errorf("invalid Confluence page ID: %q (expected numeric)", id)
	}
	return nil
}

// --- Jira API ---

// JiraRead fetches a Jira issue and returns formatted output. Each link reads
// from the issue's side: the linked issue under outwardIssue takes the type's
// outward label ("blocks"), under inwardIssue its inward one ("is blocked
// by") — see JiraLinkIssues. Swapped, a story's blockers printed as what it
// blocks (MUX-258).
func JiraRead(cfg *AtlassianConfig, issueKey string) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return "", err
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s?fields=description,summary,status,assignee,issuetype,priority,issuelinks,parent,subtasks",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var issue struct {
		Fields struct {
			Summary string `json:"summary"`
			Status  struct {
				Name string `json:"name"`
			} `json:"status"`
			Assignee *struct {
				DisplayName string `json:"displayName"`
			} `json:"assignee"`
			IssueType struct {
				Name string `json:"name"`
			} `json:"issuetype"`
			Priority struct {
				Name string `json:"name"`
			} `json:"priority"`
			Description json.RawMessage `json:"description"`
			IssueLinks  []struct {
				Type struct {
					Name    string `json:"name"`
					Inward  string `json:"inward"`
					Outward string `json:"outward"`
				} `json:"type"`
				InwardIssue *struct {
					Key    string `json:"key"`
					Fields struct {
						Summary string `json:"summary"`
						Status  struct {
							Name string `json:"name"`
						} `json:"status"`
					} `json:"fields"`
				} `json:"inwardIssue"`
				OutwardIssue *struct {
					Key    string `json:"key"`
					Fields struct {
						Summary string `json:"summary"`
						Status  struct {
							Name string `json:"name"`
						} `json:"status"`
					} `json:"fields"`
				} `json:"outwardIssue"`
			} `json:"issuelinks"`
			Parent *struct {
				Key    string `json:"key"`
				Fields struct {
					Summary string `json:"summary"`
				} `json:"fields"`
			} `json:"parent"`
			Subtasks []struct {
				Key    string `json:"key"`
				Fields struct {
					Summary string `json:"summary"`
					Status  struct {
						Name string `json:"name"`
					} `json:"status"`
				} `json:"fields"`
			} `json:"subtasks"`
		} `json:"fields"`
	}

	if err := json.Unmarshal(body, &issue); err != nil {
		return "", fmt.Errorf("parsing Jira response: %w", err)
	}

	assignee := "Unassigned"
	if issue.Fields.Assignee != nil && issue.Fields.Assignee.DisplayName != "" {
		assignee = issue.Fields.Assignee.DisplayName
	}

	summary := issue.Fields.Summary
	if summary == "" {
		summary = "No summary"
	}
	status := issue.Fields.Status.Name
	if status == "" {
		status = "Unknown"
	}
	issueType := issue.Fields.IssueType.Name
	if issueType == "" {
		issueType = "Unknown"
	}
	priority := issue.Fields.Priority.Name
	if priority == "" {
		priority = "Unknown"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "=== %s ===\n", issueKey)
	fmt.Fprintf(&sb, "Summary: %s\n", summary)
	fmt.Fprintf(&sb, "Type: %s | Priority: %s\n", issueType, priority)
	fmt.Fprintf(&sb, "Status: %s | Assignee: %s\n", status, assignee)

	if issue.Fields.Parent != nil {
		fmt.Fprintf(&sb, "Parent: %s — %s\n", issue.Fields.Parent.Key, issue.Fields.Parent.Fields.Summary)
	}

	if len(issue.Fields.IssueLinks) > 0 {
		sb.WriteString("\n--- Links ---\n")
		for _, link := range issue.Fields.IssueLinks {
			if link.OutwardIssue != nil {
				fmt.Fprintf(&sb, "  %s %s [%s] — %s\n",
					link.Type.Outward, link.OutwardIssue.Key,
					link.OutwardIssue.Fields.Status.Name, link.OutwardIssue.Fields.Summary)
			}
			if link.InwardIssue != nil {
				fmt.Fprintf(&sb, "  %s %s [%s] — %s\n",
					link.Type.Inward, link.InwardIssue.Key,
					link.InwardIssue.Fields.Status.Name, link.InwardIssue.Fields.Summary)
			}
		}
	}

	if len(issue.Fields.Subtasks) > 0 {
		sb.WriteString("\n--- Subtasks ---\n")
		for _, st := range issue.Fields.Subtasks {
			fmt.Fprintf(&sb, "  %s [%s] — %s\n", st.Key, st.Fields.Status.Name, st.Fields.Summary)
		}
	}

	sb.WriteString("\n--- Description ---\n")
	sb.WriteString(flattenADF(issue.Fields.Description))

	return sb.String(), nil
}

// JiraUpdate updates a Jira issue using a JSON payload file.
func JiraUpdate(cfg *AtlassianConfig, issueKey, payloadFile string) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return "", err
	}

	payload, err := os.ReadFile(payloadFile)
	if err != nil {
		return "", fmt.Errorf("reading payload file: %w", err)
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("PUT", apiURL, strings.NewReader(string(payload)), cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 204 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	return fmt.Sprintf("Updated description for %s", issueKey), nil
}

// JiraComment posts a comment on a Jira issue using a JSON payload file.
func JiraComment(cfg *AtlassianConfig, issueKey, payloadFile string) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return "", err
	}

	payload, err := os.ReadFile(payloadFile)
	if err != nil {
		return "", fmt.Errorf("reading payload file: %w", err)
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s/comment",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("POST", apiURL, strings.NewReader(string(payload)), cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 201 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	return fmt.Sprintf("Posted comment to %s", issueKey), nil
}

// JiraAddWorklog posts a worklog entry recording timeSpentSeconds against the
// issue. An optional comment is attached as an ADF paragraph. Jira requires a
// minimum of 60 seconds; callers should round up sub-minute durations.
// POST /rest/api/3/issue/{key}/worklog — expects HTTP 201 on success.
func JiraAddWorklog(cfg *AtlassianConfig, issueKey string, timeSpentSeconds int64, comment string) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return "", err
	}
	if timeSpentSeconds <= 0 {
		return "", fmt.Errorf("timeSpentSeconds must be positive, got %d", timeSpentSeconds)
	}

	payload := map[string]any{"timeSpentSeconds": timeSpentSeconds}
	if strings.TrimSpace(comment) != "" {
		payload["comment"] = map[string]any{
			"type":    "doc",
			"version": 1,
			"content": []any{
				map[string]any{
					"type":    "paragraph",
					"content": []any{map[string]any{"type": "text", "text": comment}},
				},
			},
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshaling worklog payload: %w", err)
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s/worklog",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("POST", apiURL, bytes.NewReader(body), cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	respBody, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 201 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	return fmt.Sprintf("Logged %ds of work to %s", timeSpentSeconds, issueKey), nil
}

// --- Jira Issue Links ---

// JiraLinkType describes an available link type on the Jira instance.
type JiraLinkType struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Inward  string `json:"inward"`
	Outward string `json:"outward"`
}

// JiraListLinkTypes fetches all available issue link types from the Jira instance.
func JiraListLinkTypes(cfg *AtlassianConfig) ([]JiraLinkType, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return nil, fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issueLinkType",
		strings.TrimRight(cfg.JiraBaseURL, "/"))

	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return nil, fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		IssueLinkTypes []JiraLinkType `json:"issueLinkTypes"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parsing link types: %w", err)
	}

	return result.IssueLinkTypes, nil
}

// FormatLinkTypes returns a human-readable listing of available link types.
func FormatLinkTypes(types []JiraLinkType) string {
	var sb strings.Builder
	sb.WriteString("=== Available Issue Link Types ===\n")
	for _, lt := range types {
		fmt.Fprintf(&sb, "%-20s  outward: %-25s  inward: %s\n", lt.Name, lt.Outward, lt.Inward)
	}
	return sb.String()
}

// JiraLinkIssues links sourceKey to targetKey so that sourceKey performs the
// link type's outward verb: JiraLinkIssues(cfg, "Blocks", "PROJ-1", "PROJ-2")
// means "PROJ-1 blocks PROJ-2".
//
// Jira's IssueLink names its ends against intuition: the inwardIssue is the
// one the outward verb belongs to: PBP1-5367, which Jira's JQL says blocks
// PBP1-5368, sits under inwardIssue in 5368's links. This function had posted
// the two ends swapped — asked on 2026-11-09 for "PBP1-5312 blocks PBP1-5308",
// it created "PBP1-5308 blocks PBP1-5312" (MUX-258).
func JiraLinkIssues(cfg *AtlassianConfig, linkTypeName, sourceKey, targetKey string) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(sourceKey); err != nil {
		return "", fmt.Errorf("source issue: %w", err)
	}
	if err := validateJiraKey(targetKey); err != nil {
		return "", fmt.Errorf("target issue: %w", err)
	}
	if linkTypeName == "" {
		return "", fmt.Errorf("link type name is required")
	}

	payload := map[string]interface{}{
		"type": map[string]string{
			"name": linkTypeName,
		},
		"inwardIssue": map[string]string{
			"key": sourceKey,
		},
		"outwardIssue": map[string]string{
			"key": targetKey,
		},
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshalling payload: %w", err)
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issueLink",
		strings.TrimRight(cfg.JiraBaseURL, "/"))

	resp, err := atlassianRequest("POST", apiURL, strings.NewReader(string(payloadJSON)), cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 201 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	return fmt.Sprintf("Linked %s -[%s]-> %s", sourceKey, linkTypeName, targetKey), nil
}

// --- Jira Transitions ---

// JiraTransition describes an available workflow transition for an issue.
type JiraTransition struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	To   struct {
		Name string `json:"name"`
	} `json:"to"`
}

// JiraListTransitions fetches available transitions for a specific issue.
func JiraListTransitions(cfg *AtlassianConfig, issueKey string) ([]JiraTransition, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return nil, fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return nil, err
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s/transitions",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return nil, fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Transitions []JiraTransition `json:"transitions"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parsing transitions: %w", err)
	}

	return result.Transitions, nil
}

// FormatTransitions returns a human-readable listing of available transitions.
func FormatTransitions(issueKey string, transitions []JiraTransition) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "=== Available Transitions for %s ===\n", issueKey)
	for _, t := range transitions {
		fmt.Fprintf(&sb, "  ID: %-6s  %-25s  -> %s\n", t.ID, t.Name, t.To.Name)
	}
	return sb.String()
}

// JiraTransitionIssue moves an issue to a new status via a transition.
// transitionID is the numeric transition ID (from JiraListTransitions).
func JiraTransitionIssue(cfg *AtlassianConfig, issueKey, transitionID string) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return "", err
	}
	if transitionID == "" {
		return "", fmt.Errorf("transition ID is required")
	}

	payload := map[string]interface{}{
		"transition": map[string]string{
			"id": transitionID,
		},
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshalling payload: %w", err)
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s/transitions",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("POST", apiURL, strings.NewReader(string(payloadJSON)), cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 204 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	return fmt.Sprintf("Transitioned %s via transition %s", issueKey, transitionID), nil
}

// --- Jira Search (JQL) ---

// JiraSearchResult holds a single issue from a JQL search.
type JiraSearchResult struct {
	Key      string `json:"key"`
	Summary  string `json:"summary"`
	Status   string `json:"status"`
	Type     string `json:"type"`
	Priority string `json:"priority"`
}

// jiraSearchMaxPages bounds JiraSearch's paging. A query matching more is
// refused rather than returned in part: a caller reading the list as complete
// — the epic story loop's resolve — would take a cut-off list for the whole.
const jiraSearchMaxPages = 20

// JiraSearch executes a JQL query and returns every matching issue, following
// the /search/jql cursor pageSize issues at a time. It never returns a partial
// list: a page that is not the last but gives no cursor, or a result longer
// than jiraSearchMaxPages pages, is an error. The int is the issue count.
func JiraSearch(cfg *AtlassianConfig, jql string, pageSize int) ([]JiraSearchResult, int, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return nil, 0, fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if jql == "" {
		return nil, 0, fmt.Errorf("JQL query is required")
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	apiURL := fmt.Sprintf("%s/rest/api/3/search/jql",
		strings.TrimRight(cfg.JiraBaseURL, "/"))

	var issues []JiraSearchResult
	token := ""
	for page := 1; page <= jiraSearchMaxPages; page++ {
		batch, next, last, err := jiraSearchPage(cfg, apiURL, jql, pageSize, token)
		if err != nil {
			return nil, 0, err
		}
		issues = append(issues, batch...)
		if last {
			return issues, len(issues), nil
		}
		if next == "" {
			return nil, 0, fmt.Errorf("Jira search page %d is not the last but gives no nextPageToken — refusing a partial result", page)
		}
		token = next
	}
	return nil, 0, fmt.Errorf("JQL matched more than %d issues (%d pages of %d) — narrow the query; a partial result is not returned",
		jiraSearchMaxPages*pageSize, jiraSearchMaxPages, pageSize)
}

// jiraSearchPage fetches one page of a /search/jql query. last is the page's
// isLast, or — when Jira omits it — whether it gave no further cursor.
func jiraSearchPage(cfg *AtlassianConfig, apiURL, jql string, pageSize int, token string) (issues []JiraSearchResult, next string, last bool, err error) {
	reqBody := map[string]interface{}{
		"jql":        jql,
		"fields":     []string{"summary", "status", "issuetype", "priority"},
		"maxResults": pageSize,
	}
	if token != "" {
		reqBody["nextPageToken"] = token
	}
	reqJSON, err := json.Marshal(reqBody)
	if err != nil {
		return nil, "", false, fmt.Errorf("encoding search request: %w", err)
	}

	resp, err := atlassianRequest("POST", apiURL, bytes.NewReader(reqJSON), cfg)
	if err != nil {
		return nil, "", false, fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return nil, "", false, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, "", false, fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		IsLast        *bool  `json:"isLast"`
		NextPageToken string `json:"nextPageToken"`
		Issues        []struct {
			Key    string `json:"key"`
			Fields struct {
				Summary string `json:"summary"`
				Status  struct {
					Name string `json:"name"`
				} `json:"status"`
				IssueType struct {
					Name string `json:"name"`
				} `json:"issuetype"`
				Priority struct {
					Name string `json:"name"`
				} `json:"priority"`
			} `json:"fields"`
		} `json:"issues"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, "", false, fmt.Errorf("parsing search results: %w", err)
	}

	for _, i := range result.Issues {
		issues = append(issues, JiraSearchResult{
			Key:      i.Key,
			Summary:  i.Fields.Summary,
			Status:   i.Fields.Status.Name,
			Type:     i.Fields.IssueType.Name,
			Priority: i.Fields.Priority.Name,
		})
	}
	last = result.NextPageToken == ""
	if result.IsLast != nil {
		last = *result.IsLast
	}
	return issues, result.NextPageToken, last, nil
}

// FormatJiraSearch returns a human-readable listing of search results.
func FormatJiraSearch(issues []JiraSearchResult, total int, jql string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "=== Jira Search Results (%d) ===\n", len(issues))
	fmt.Fprintf(&sb, "JQL: %s\n\n", jql)
	for _, i := range issues {
		priority := i.Priority
		if priority == "" {
			priority = "-"
		}
		fmt.Fprintf(&sb, "%-12s  [%-12s]  %-10s  %-8s  %s\n", i.Key, i.Status, i.Type, priority, i.Summary)
	}
	return sb.String()
}

// --- Jira Comments (Read) ---

// JiraCommentEntry holds a single comment from an issue.
type JiraCommentEntry struct {
	ID      string `json:"id"`
	Author  string `json:"author"`
	Created string `json:"created"`
	Body    string `json:"body"`
}

// JiraReadComments fetches comments for a Jira issue.
func JiraReadComments(cfg *AtlassianConfig, issueKey string) ([]JiraCommentEntry, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return nil, fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return nil, err
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s/comment?orderBy=-created&maxResults=50",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return nil, fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Comments []struct {
			ID     string `json:"id"`
			Author struct {
				DisplayName string `json:"displayName"`
			} `json:"author"`
			Created string          `json:"created"`
			Body    json.RawMessage `json:"body"`
		} `json:"comments"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parsing comments: %w", err)
	}

	var comments []JiraCommentEntry
	for _, c := range result.Comments {
		author := c.Author.DisplayName
		if author == "" {
			author = "Unknown"
		}
		comments = append(comments, JiraCommentEntry{
			ID:      c.ID,
			Author:  author,
			Created: c.Created,
			Body:    flattenADF(c.Body),
		})
	}

	return comments, nil
}

// FormatJiraComments returns a human-readable listing of comments.
func FormatJiraComments(issueKey string, comments []JiraCommentEntry) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "=== Comments on %s (%d) ===\n\n", issueKey, len(comments))
	for _, c := range comments {
		fmt.Fprintf(&sb, "--- %s at %s ---\n", c.Author, c.Created)
		sb.WriteString(c.Body)
		sb.WriteString("\n\n")
	}
	return sb.String()
}

// --- Jira Create Subtask ---

// JiraCreateSubtask creates a subtask under a parent issue.
// summary is the subtask summary/title. description is optional ADF JSON (pass nil to skip).
func JiraCreateSubtask(cfg *AtlassianConfig, parentKey, projectKey, summary string, description json.RawMessage) (string, error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(parentKey); err != nil {
		return "", fmt.Errorf("parent issue: %w", err)
	}
	if summary == "" {
		return "", fmt.Errorf("subtask summary is required")
	}

	// If no project key provided, derive from parent key (e.g. "PROJ-123" -> "PROJ")
	if projectKey == "" {
		idx := strings.LastIndex(parentKey, "-")
		if idx > 0 {
			projectKey = parentKey[:idx]
		}
	}

	fields := map[string]interface{}{
		"project": map[string]string{
			"key": projectKey,
		},
		"parent": map[string]string{
			"key": parentKey,
		},
		"summary": summary,
		"issuetype": map[string]string{
			"name": "Sub-task",
		},
	}

	if len(description) > 0 && string(description) != "null" {
		fields["description"] = json.RawMessage(description)
	}

	payload := map[string]interface{}{
		"fields": fields,
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshalling payload: %w", err)
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue",
		strings.TrimRight(cfg.JiraBaseURL, "/"))

	resp, err := atlassianRequest("POST", apiURL, strings.NewReader(string(payloadJSON)), cfg)
	if err != nil {
		return "", fmt.Errorf("Jira API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 201 {
		return "", fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		return "", fmt.Errorf("parsing response: %w", err)
	}

	return fmt.Sprintf("Created subtask %s under %s: %s", created.Key, parentKey, summary), nil
}

// --- Jira issue creation ---

// JiraCreateOptions carries everything `atlassian jira create` needs. Payload is
// the same `{"fields":{...}}` shape `update` already takes; the flags below are
// merged into those fields rather than arriving in a second format.
type JiraCreateOptions struct {
	Project   string
	IssueType string
	Summary   string
	Payload   json.RawMessage
	Assignee  string // "me" or an accountId
	Priority  string
	Sprint    string // "current" or a sprint id
	Board     string // board name or id; required when Sprint is "current"
	Labels    []string
	DryRun    bool
}

// JiraCreateResult reports what was created and what was resolved on the way to
// creating it. Key is set as soon as the issue exists, including when a later
// step fails — see JiraCreateIssue.
type JiraCreateResult struct {
	Key          string
	Summary      string
	AssigneeName string
	Priority     string
	BoardID      int
	SprintID     int
	SprintName   string
	RequestBody  string
	DryRun       bool
}

type jiraIssueType struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Subtask bool   `json:"subtask"`
}

type jiraBoard struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type jiraSprint struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// jiraGetJSON performs a GET and decodes a 2xx body, surfacing any non-2xx
// status with its body verbatim — a summarised Atlassian error ("token
// expired") sends the reader to the wrong fix.
func jiraGetJSON(cfg *AtlassianConfig, apiURL string, out interface{}) error {
	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return fmt.Errorf("Jira API request failed: %w", err)
	}
	body, err := readResponseBody(resp)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("parsing response: %w", err)
	}
	return nil
}

// resolveJiraIssueType maps a type name to the project's own list, case
// insensitively, and names the valid alternatives on a miss. Guessing an id
// here would create the issue as the wrong type, which cannot be corrected
// without an admin.
func resolveJiraIssueType(cfg *AtlassianConfig, project, name string) (string, error) {
	apiURL := fmt.Sprintf("%s/rest/api/3/issue/createmeta/%s/issuetypes",
		strings.TrimRight(cfg.JiraBaseURL, "/"), project)
	var out struct {
		IssueTypes []jiraIssueType `json:"issueTypes"`
		Values     []jiraIssueType `json:"values"`
	}
	if err := jiraGetJSON(cfg, apiURL, &out); err != nil {
		return "", err
	}
	types := out.IssueTypes
	if len(types) == 0 {
		types = out.Values
	}
	var names []string
	for _, t := range types {
		if strings.EqualFold(t.Name, name) {
			return t.Name, nil
		}
		names = append(names, t.Name)
	}
	if len(names) == 0 {
		return "", fmt.Errorf("project %s reported no issue types", project)
	}
	return "", fmt.Errorf("unknown issue type %q for project %s; valid types: %s",
		name, project, strings.Join(names, ", "))
}

// resolveJiraAssignee turns "me" into the calling account's id, and passes an
// explicit accountId through untouched.
func resolveJiraAssignee(cfg *AtlassianConfig, spec string) (accountID, displayName string, err error) {
	if spec != "me" {
		return spec, spec, nil
	}
	apiURL := fmt.Sprintf("%s/rest/api/3/myself", strings.TrimRight(cfg.JiraBaseURL, "/"))
	var me struct {
		AccountID   string `json:"accountId"`
		DisplayName string `json:"displayName"`
	}
	if err := jiraGetJSON(cfg, apiURL, &me); err != nil {
		return "", "", fmt.Errorf("resolving --assignee me: %w", err)
	}
	if me.AccountID == "" {
		return "", "", fmt.Errorf("resolving --assignee me: response carried no accountId")
	}
	return me.AccountID, me.DisplayName, nil
}

// resolveJiraBoard finds a board by id or by name within a project. An
// ambiguous name is an error listing the candidates rather than a pick, because
// choosing the wrong board files the issue into a sprint another team owns.
func resolveJiraBoard(cfg *AtlassianConfig, project, board string) (int, error) {
	if id, err := strconv.Atoi(board); err == nil {
		if id <= 0 {
			return 0, fmt.Errorf("invalid --board %q: want a positive id or a name", board)
		}
		return id, nil
	}
	apiURL := fmt.Sprintf("%s/rest/agile/1.0/board?name=%s&projectKeyOrId=%s",
		strings.TrimRight(cfg.JiraBaseURL, "/"), url.QueryEscape(board), url.QueryEscape(project))
	var out struct {
		Values []jiraBoard `json:"values"`
	}
	if err := jiraGetJSON(cfg, apiURL, &out); err != nil {
		return 0, err
	}
	switch len(out.Values) {
	case 1:
		return out.Values[0].ID, nil
	case 0:
		return 0, fmt.Errorf("no board named %q in project %s", board, project)
	}
	var found []string
	for _, b := range out.Values {
		found = append(found, fmt.Sprintf("%s (id %d)", b.Name, b.ID))
	}
	return 0, fmt.Errorf("%d boards match %q in project %s: %s",
		len(out.Values), board, project, strings.Join(found, ", "))
}

// resolveJiraActiveSprint requires exactly one active sprint on the board.
func resolveJiraActiveSprint(cfg *AtlassianConfig, boardID int) (int, string, error) {
	apiURL := fmt.Sprintf("%s/rest/agile/1.0/board/%d/sprint?state=active",
		strings.TrimRight(cfg.JiraBaseURL, "/"), boardID)
	var out struct {
		Values []jiraSprint `json:"values"`
	}
	if err := jiraGetJSON(cfg, apiURL, &out); err != nil {
		return 0, "", err
	}
	switch len(out.Values) {
	case 1:
		return out.Values[0].ID, out.Values[0].Name, nil
	case 0:
		return 0, "", fmt.Errorf("board %d has no active sprint", boardID)
	}
	var found []string
	for _, s := range out.Values {
		found = append(found, fmt.Sprintf("%s (id %d)", s.Name, s.ID))
	}
	return 0, "", fmt.Errorf("board %d has %d active sprints: %s",
		boardID, len(out.Values), strings.Join(found, ", "))
}

// JiraCreateIssue creates a top-level issue and optionally adds it to a sprint.
//
// Every lookup — issue type, assignee, board, sprint — happens before the POST
// that writes, so a typo fails with nothing created. Adding to a sprint is a
// second call that cannot be folded into the first, so when it fails the issue
// already EXISTS: the returned result carries the Key alongside the error, and
// callers must report that key rather than presenting the whole thing as a
// failure. A caller that retries a "failed" create files a duplicate.
//
// Sprint and board ids must be positive. A nonpositive id parses as a number
// but can never name a sprint, and placement is guarded on id > 0 — so it
// would create the issue, skip the sprint, and exit 0 reporting "Sprint: none",
// which reads as a successful run that quietly did half the job.
func JiraCreateIssue(cfg *AtlassianConfig, opts JiraCreateOptions) (JiraCreateResult, error) {
	var res JiraCreateResult
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return res, fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if opts.Project == "" || opts.IssueType == "" || opts.Summary == "" {
		return res, fmt.Errorf("project, issue type and summary are all required")
	}
	if opts.Sprint == "current" && opts.Board == "" {
		return res, fmt.Errorf("--sprint current requires --board")
	}
	res.Summary = opts.Summary
	res.DryRun = opts.DryRun

	fields := map[string]interface{}{}
	if len(opts.Payload) > 0 && string(opts.Payload) != "null" {
		var wrapper struct {
			Fields map[string]interface{} `json:"fields"`
		}
		if err := json.Unmarshal(opts.Payload, &wrapper); err != nil {
			return res, fmt.Errorf("parsing payload: %w", err)
		}
		for k, v := range wrapper.Fields {
			fields[k] = v
		}
	}

	issueType, err := resolveJiraIssueType(cfg, opts.Project, opts.IssueType)
	if err != nil {
		return res, err
	}
	fields["project"] = map[string]string{"key": opts.Project}
	fields["issuetype"] = map[string]string{"name": issueType}
	fields["summary"] = opts.Summary
	if opts.Priority != "" {
		fields["priority"] = map[string]string{"name": opts.Priority}
		res.Priority = opts.Priority
	}
	if len(opts.Labels) > 0 {
		fields["labels"] = opts.Labels
	}
	if opts.Assignee != "" {
		accountID, displayName, err := resolveJiraAssignee(cfg, opts.Assignee)
		if err != nil {
			return res, err
		}
		fields["assignee"] = map[string]string{"accountId": accountID}
		res.AssigneeName = displayName
	}

	sprintID := 0
	if opts.Sprint != "" {
		if opts.Sprint == "current" {
			boardID, err := resolveJiraBoard(cfg, opts.Project, opts.Board)
			if err != nil {
				return res, err
			}
			res.BoardID = boardID
			id, name, err := resolveJiraActiveSprint(cfg, boardID)
			if err != nil {
				return res, err
			}
			sprintID, res.SprintName = id, name
		} else {
			// A nonpositive id would skip placement silently — see doc comment.
			id, err := strconv.Atoi(opts.Sprint)
			if err != nil || id <= 0 {
				return res, fmt.Errorf("invalid --sprint %q: want a positive id or \"current\"", opts.Sprint)
			}
			sprintID = id
		}
		res.SprintID = sprintID
	}

	payloadJSON, err := json.MarshalIndent(map[string]interface{}{"fields": fields}, "", "  ")
	if err != nil {
		return res, fmt.Errorf("marshalling payload: %w", err)
	}
	res.RequestBody = string(payloadJSON)
	if opts.DryRun {
		return res, nil
	}

	apiURL := fmt.Sprintf("%s/rest/api/3/issue", strings.TrimRight(cfg.JiraBaseURL, "/"))
	resp, err := atlassianRequest("POST", apiURL, strings.NewReader(string(payloadJSON)), cfg)
	if err != nil {
		return res, fmt.Errorf("Jira API request failed: %w", err)
	}
	body, err := readResponseBody(resp)
	if err != nil {
		return res, fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != 201 {
		return res, fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		return res, fmt.Errorf("parsing response: %w", err)
	}
	res.Key = created.Key

	if sprintID > 0 {
		if err := jiraAddIssueToSprint(cfg, sprintID, created.Key); err != nil {
			return res, fmt.Errorf("issue created, adding it to sprint %d failed: %w", sprintID, err)
		}
	}
	return res, nil
}

func jiraAddIssueToSprint(cfg *AtlassianConfig, sprintID int, key string) error {
	apiURL := fmt.Sprintf("%s/rest/agile/1.0/sprint/%d/issue",
		strings.TrimRight(cfg.JiraBaseURL, "/"), sprintID)
	payload := fmt.Sprintf(`{"issues":[%q]}`, key)
	resp, err := atlassianRequest("POST", apiURL, strings.NewReader(payload), cfg)
	if err != nil {
		return fmt.Errorf("Jira API request failed: %w", err)
	}
	body, err := readResponseBody(resp)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("Jira API returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// FormatJiraCreate renders the create result, ending with a machine-readable
// KEY= line that callers parse.
func FormatJiraCreate(res JiraCreateResult) string {
	var b strings.Builder
	if res.DryRun {
		b.WriteString("DRY RUN — nothing was written\n")
		fmt.Fprintf(&b, "Request body:\n%s\n", res.RequestBody)
		b.WriteString(formatJiraCreateResolved(res))
		return strings.TrimRight(b.String(), "\n")
	}
	fmt.Fprintf(&b, "Created %s: %s\n", res.Key, res.Summary)
	b.WriteString(formatJiraCreateResolved(res))
	fmt.Fprintf(&b, "KEY=%s", res.Key)
	return b.String()
}

func formatJiraCreateResolved(res JiraCreateResult) string {
	parts := []string{"Assignee: " + orNone(res.AssigneeName)}
	if res.SprintID > 0 {
		sprint := res.SprintName
		if sprint == "" {
			sprint = "id " + strconv.Itoa(res.SprintID)
		} else {
			sprint = fmt.Sprintf("%s (id %d)", sprint, res.SprintID)
		}
		if res.BoardID > 0 {
			sprint += fmt.Sprintf(" on board %d", res.BoardID)
		}
		parts = append(parts, "Sprint: "+sprint)
	} else {
		parts = append(parts, "Sprint: none")
	}
	parts = append(parts, "Priority: "+orNone(res.Priority))
	return strings.Join(parts, " | ") + "\n"
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// --- Confluence API ---

// confluenceGet performs a GET and returns the body, the status code, and an
// error only when the request itself fails.
func confluenceGet(cfg *AtlassianConfig, apiURL string) ([]byte, int, error) {
	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return nil, 0, fmt.Errorf("Confluence API request failed: %w", err)
	}
	body, err := readResponseBody(resp)
	if err != nil {
		return nil, 0, fmt.Errorf("reading response: %w", err)
	}
	return body, resp.StatusCode, nil
}

// ConfluenceRead fetches a Confluence page through the v2 pages API and
// returns formatted output. Atlassian removed the v1 /rest/api/content/{id}
// endpoint (HTTP 410). A page that is not found as published is retried as an
// unpublished draft (get-draft=true). The space key and name come from a second
// v2 call; a failure there is reported as Unknown, not as an error.
func ConfluenceRead(cfg *AtlassianConfig, pageID string) (string, error) {
	baseURL := cfg.ConfluenceBaseURL
	if baseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Confluence config (CONFLUENCE_BASE_URL or JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validatePageID(pageID); err != nil {
		return "", err
	}
	base := strings.TrimRight(baseURL, "/")

	apiURL := fmt.Sprintf("%s/wiki/api/v2/pages/%s?body-format=atlas_doc_format", base, pageID)
	body, status, err := confluenceGet(cfg, apiURL)
	if err != nil {
		return "", err
	}
	if status == 404 {
		body, status, err = confluenceGet(cfg, apiURL+"&get-draft=true")
		if err != nil {
			return "", err
		}
	}
	if status != 200 {
		return "", fmt.Errorf("Confluence API returned HTTP %d: %s", status, string(body))
	}

	var page struct {
		Title   string `json:"title"`
		Status  string `json:"status"`
		SpaceID string `json:"spaceId"`
		Version struct {
			Number    int    `json:"number"`
			AuthorID  string `json:"authorId"`
			CreatedAt string `json:"createdAt"`
		} `json:"version"`
		Body struct {
			AtlasDocFormat struct {
				Value string `json:"value"`
			} `json:"atlas_doc_format"`
		} `json:"body"`
	}

	if err := json.Unmarshal(body, &page); err != nil {
		return "", fmt.Errorf("parsing Confluence response: %w", err)
	}

	spaceKey, spaceName := "Unknown", "Unknown"
	if page.SpaceID != "" {
		spaceBody, spaceStatus, err := confluenceGet(cfg, fmt.Sprintf("%s/wiki/api/v2/spaces/%s", base, url.PathEscape(page.SpaceID)))
		if err == nil && spaceStatus == 200 {
			var space struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			}
			if json.Unmarshal(spaceBody, &space) == nil {
				spaceKey, spaceName = orUnknown(space.Key), orUnknown(space.Name)
			}
		}
	}

	pageURL := fmt.Sprintf("%s/wiki/spaces/%s/pages/%s", base, spaceKey, pageID)

	var sb strings.Builder
	fmt.Fprintf(&sb, "=== Confluence Page %s ===\n", pageID)
	fmt.Fprintf(&sb, "Title: %s\n", orUnknownTitle(page.Title))
	fmt.Fprintf(&sb, "Status: %s\n", orUnknown(page.Status))
	fmt.Fprintf(&sb, "Space: %s [%s] (id %s)\n", spaceName, spaceKey, orUnknown(page.SpaceID))
	fmt.Fprintf(&sb, "Version: %d by %s (%s)\n", page.Version.Number, orUnknown(page.Version.AuthorID), orUnknown(page.Version.CreatedAt))
	fmt.Fprintf(&sb, "URL: %s\n", pageURL)
	sb.WriteString("\n--- Content ---\n")

	// Parse ADF content to extract text
	adfContent := page.Body.AtlasDocFormat.Value
	if adfContent != "" {
		var adfDoc json.RawMessage
		if err := json.Unmarshal([]byte(adfContent), &adfDoc); err == nil {
			sb.WriteString(flattenADF(adfDoc))
		} else {
			sb.WriteString("(unable to parse ADF content)")
		}
	}

	sb.WriteString("\n\n--- Raw ADF ---\n")
	sb.WriteString(adfContent)

	return sb.String(), nil
}

func orUnknown(s string) string {
	if s == "" {
		return "Unknown"
	}
	return s
}

func orUnknownTitle(s string) string {
	if s == "" {
		return "Untitled"
	}
	return s
}

// confluenceV2UpdatePayload converts an update payload to the v2 pages API
// shape. It accepts the v1 shape the confluence-update-page skill documents
// (body.atlas_doc_format / body.storage objects, a "type" field) as well as a
// payload already in v2 shape, so callers written for v1 keep working. It sets
// id to the page being updated and status to "current" unless the payload
// names one.
func confluenceV2UpdatePayload(pageID string, raw []byte) ([]byte, error) {
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parsing payload file: %w", err)
	}
	if p == nil {
		return nil, fmt.Errorf("payload file must hold a JSON object")
	}
	if body, ok := p["body"].(map[string]any); ok {
		for _, rep := range []string{"atlas_doc_format", "storage"} {
			if inner, ok := body[rep].(map[string]any); ok {
				p["body"] = map[string]any{"representation": rep, "value": inner["value"]}
				break
			}
		}
	}
	delete(p, "type")
	p["id"] = pageID
	if s, _ := p["status"].(string); s == "" {
		p["status"] = "current"
	}
	return json.Marshal(p)
}

// ConfluenceUpdate updates a Confluence page through the v2 pages API using a
// JSON payload file (v1 or v2 shape — see confluenceV2UpdatePayload).
func ConfluenceUpdate(cfg *AtlassianConfig, pageID, payloadFile string) (string, error) {
	baseURL := cfg.ConfluenceBaseURL
	if baseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Confluence config (CONFLUENCE_BASE_URL or JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validatePageID(pageID); err != nil {
		return "", err
	}

	raw, err := os.ReadFile(payloadFile)
	if err != nil {
		return "", fmt.Errorf("reading payload file: %w", err)
	}
	payload, err := confluenceV2UpdatePayload(pageID, raw)
	if err != nil {
		return "", err
	}

	apiURL := fmt.Sprintf("%s/wiki/api/v2/pages/%s",
		strings.TrimRight(baseURL, "/"), pageID)

	resp, err := atlassianRequest("PUT", apiURL, strings.NewReader(string(payload)), cfg)
	if err != nil {
		return "", fmt.Errorf("Confluence API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return "", fmt.Errorf("Confluence API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	return fmt.Sprintf("Updated Confluence page %s", pageID), nil
}

// ConfluenceSearch searches Confluence using CQL.
// spaceKey is used only for display in the results header — filtering is done by the CQL query.
func ConfluenceSearch(cfg *AtlassianConfig, spaceKey, cql string) (string, error) {
	baseURL := cfg.ConfluenceBaseURL
	if baseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", fmt.Errorf("missing Confluence config (CONFLUENCE_BASE_URL or JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}

	params := url.Values{
		"cql":    {cql},
		"expand": {"version"},
		"limit":  {"25"},
	}
	apiURL := fmt.Sprintf("%s/wiki/rest/api/content/search?%s",
		strings.TrimRight(baseURL, "/"), params.Encode())

	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return "", fmt.Errorf("Confluence API request failed: %w", err)
	}

	body, err := readResponseBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != 200 {
		return "", fmt.Errorf("Confluence API returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Results []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		} `json:"results"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("parsing search results: %w", err)
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "=== Search Results (%s) ===\n", spaceKey)
	for _, r := range result.Results {
		fmt.Fprintf(&sb, "%s\t%s\tv%d\n", r.ID, r.Title, r.Version.Number)
	}

	return sb.String(), nil
}

// --- Attachment upload (Confluence + Jira) ---

// atlassianMultipartUpload sends a multipart/form-data POST with a single
// "file" field to a Confluence/Jira attachment endpoint. It uses basic auth and
// the X-Atlassian-Token: no-check header both APIs require to accept uploads.
// The file is buffered in memory (diagram images are small).
func atlassianMultipartUpload(apiURL, filePath string, cfg *AtlassianConfig) (*http.Response, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("opening attachment file: %w", err)
	}
	defer f.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return nil, fmt.Errorf("building multipart body: %w", err)
	}
	if _, err := io.Copy(fw, f); err != nil {
		return nil, fmt.Errorf("reading attachment file: %w", err)
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("finalizing multipart body: %w", err)
	}

	req, err := http.NewRequest("POST", apiURL, &buf)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(cfg.UserEmail, cfg.APIToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Atlassian-Token", "no-check")
	req.Header.Set("Accept", "application/json")
	return atlassianHTTPClient.Do(req)
}

// atlassianUploadFile stats filePath, POSTs it as a multipart attachment to
// apiURL, verifies the response status, and extracts the filename + id via
// parse. label prefixes error messages ("Confluence" / "Jira"). Shared by the
// Confluence and Jira attachment upload functions.
func atlassianUploadFile(apiURL, filePath, label string, cfg *AtlassianConfig, parse func([]byte) (string, string, error)) (string, string, error) {
	if _, err := os.Stat(filePath); err != nil {
		return "", "", fmt.Errorf("attachment file: %w", err)
	}
	resp, err := atlassianMultipartUpload(apiURL, filePath, cfg)
	if err != nil {
		return "", "", fmt.Errorf("%s attachment upload failed: %w", label, err)
	}
	body, err := readResponseBody(resp)
	if err != nil {
		return "", "", fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		return "", "", fmt.Errorf("%s attachment API returned HTTP %d: %s", label, resp.StatusCode, string(body))
	}
	return parse(body)
}

// confluenceFindAttachmentID returns the id of an existing attachment on the
// page with the given filename, or "" if none exists. Errors other than a clean
// "not found" are treated as absent so the caller can fall through to create.
func confluenceFindAttachmentID(cfg *AtlassianConfig, base, pageID, filename string) (string, error) {
	apiURL := fmt.Sprintf("%s/wiki/rest/api/content/%s/child/attachment?filename=%s",
		base, pageID, url.QueryEscape(filename))
	resp, err := atlassianRequest("GET", apiURL, nil, cfg)
	if err != nil {
		return "", fmt.Errorf("checking existing attachment: %w", err)
	}
	body, err := readResponseBody(resp)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		return "", nil // treat as "not found"; the upload path will surface real errors
	}
	var wrapped struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return "", nil
	}
	if len(wrapped.Results) > 0 {
		return wrapped.Results[0].ID, nil
	}
	return "", nil
}

// parseConfluenceAttachmentResponse extracts the attachment filename and fileId
// (media id, used for ADF media embeds) from a Confluence attachment API
// response. Handles both the create shape ({"results":[{...}]}) and the update
// shape (a single attachment object).
func parseConfluenceAttachmentResponse(body []byte) (filename, fileID string, err error) {
	type attachment struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		Extensions struct {
			FileID string `json:"fileId"`
		} `json:"extensions"`
	}
	var wrapped struct {
		Results []attachment `json:"results"`
	}
	if e := json.Unmarshal(body, &wrapped); e == nil && len(wrapped.Results) > 0 {
		a := wrapped.Results[0]
		return a.Title, a.Extensions.FileID, nil
	}
	var single attachment
	if e := json.Unmarshal(body, &single); e == nil && (single.Title != "" || single.ID != "") {
		return single.Title, single.Extensions.FileID, nil
	}
	return "", "", fmt.Errorf("could not parse attachment from Confluence response: %s", string(body))
}

// ConfluenceUploadAttachment uploads filePath as an attachment on the given
// page and returns the stored filename and fileId (media id for ADF embeds).
// If an attachment with the same filename already exists it is updated in place
// (Confluence rejects a create with a duplicate filename).
func ConfluenceUploadAttachment(cfg *AtlassianConfig, pageID, filePath string) (filename, fileID string, err error) {
	baseURL := cfg.ConfluenceBaseURL
	if baseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", "", fmt.Errorf("missing Confluence config (CONFLUENCE_BASE_URL or JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validatePageID(pageID); err != nil {
		return "", "", err
	}
	base := strings.TrimRight(baseURL, "/")

	existingID, err := confluenceFindAttachmentID(cfg, base, pageID, filepath.Base(filePath))
	if err != nil {
		return "", "", err
	}

	var apiURL string
	if existingID != "" {
		apiURL = fmt.Sprintf("%s/wiki/rest/api/content/%s/child/attachment/%s/data", base, pageID, existingID)
	} else {
		apiURL = fmt.Sprintf("%s/wiki/rest/api/content/%s/child/attachment", base, pageID)
	}

	return atlassianUploadFile(apiURL, filePath, "Confluence", cfg, parseConfluenceAttachmentResponse)
}

// parseJiraAttachmentResponse extracts the filename and attachment id from a
// Jira attachment API response (a JSON array of attachment objects).
func parseJiraAttachmentResponse(body []byte) (filename, attachmentID string, err error) {
	var arr []struct {
		ID       string `json:"id"`
		Filename string `json:"filename"`
	}
	if e := json.Unmarshal(body, &arr); e == nil && len(arr) > 0 {
		return arr[0].Filename, arr[0].ID, nil
	}
	return "", "", fmt.Errorf("could not parse attachment from Jira response: %s", string(body))
}

// JiraUploadAttachment uploads filePath as an attachment on the given issue and
// returns the stored filename and attachment id. Jira does not dedupe by
// filename — re-uploading the same name creates a new attachment.
func JiraUploadAttachment(cfg *AtlassianConfig, issueKey, filePath string) (filename, attachmentID string, err error) {
	if cfg.JiraBaseURL == "" || cfg.UserEmail == "" || cfg.APIToken == "" {
		return "", "", fmt.Errorf("missing Jira config (JIRA_BASE_URL, JIRA_USER_EMAIL, JIRA_API_TOKEN)")
	}
	if err := validateJiraKey(issueKey); err != nil {
		return "", "", err
	}
	apiURL := fmt.Sprintf("%s/rest/api/3/issue/%s/attachments",
		strings.TrimRight(cfg.JiraBaseURL, "/"), issueKey)

	return atlassianUploadFile(apiURL, filePath, "Jira", cfg, parseJiraAttachmentResponse)
}

// --- ADF text extraction ---

// flattenADF recursively extracts text from an ADF JSON document.
func flattenADF(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}

	var node struct {
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &node); err != nil {
		return ""
	}

	var texts []string
	if node.Text != "" {
		texts = append(texts, node.Text)
	}

	// Recurse into content array
	if len(node.Content) > 0 {
		var children []json.RawMessage
		if err := json.Unmarshal(node.Content, &children); err == nil {
			for _, child := range children {
				if t := flattenADF(child); t != "" {
					texts = append(texts, t)
				}
			}
		}
	}

	return strings.Join(texts, " ")
}
