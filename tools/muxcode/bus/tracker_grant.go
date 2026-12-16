package bus

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The run-level tracker grant (MUX-256): one consent, given at a tracker_consent
// gate near launch, authorizes every tracker update a run makes — status
// transitions, description updates, comments — instead of a gate before each.
//
// The grant is the gate's approval made durable. Approving the gate writes a
// grant record in the run's directory and a graph-tracker-grant audit row from
// one clock reading; unlike a gate approval it is not spent, and holds for the
// run's life across loops and later gates. It is re-judged at every tracker
// send (CheckTrackerWriteForMessage): the approver must still hold the gate
// authority, or the run's auto-approval still stand, and the audit row must
// still match. It authorizes tracker writes only — a commit is never released
// by it (checkGraphGatedDispatch passes consent gates over).
//
// A grant names its items — the Jira keys and GitHub issues the gate showed the
// person — and a dispatch naming anything else is refused. Tracker messages
// name issues as issue=#<n>, so a PR number elsewhere in the text is not read
// as one. A defect-issues grant (55-defect-backlog-loop) covers a class
// instead: the tracking issue of whichever defect spec is active.

// TrackerScopeDefectIssues scopes a consent gate to the tracking issue of each
// defect spec a run works, rather than items named at the gate.
const TrackerScopeDefectIssues = "defect-issues"

// trackerGrantEvent is the audit row that corroborates a grant record;
// rotation preserves it (lifecycleAuditEvents).
const trackerGrantEvent = "graph-tracker-grant"

// trackerGrantInheritedEvent is the audit row, written by the daemon, that
// corroborates a child's inherited grant record.
const trackerGrantInheritedEvent = "graph-tracker-grant-inherited"

// trackerNoticeNode is the graph node a tracker notice names: no frozen node
// defines it, so the backstop matches it against the graph's tracker_notice.
const trackerNoticeNode = "~tracker-notice"

// trackerNoticeEvents are the moments a tracker notice is sent for.
var trackerNoticeEvents = []string{"failed", "is waiting for a person"}

// maxGrantInheritance bounds the parent chain a child's grant is followed up.
const maxGrantInheritance = 8

var (
	jiraKeyRe       = regexp.MustCompile(`\b[A-Z][A-Z0-9]+-[0-9]+\b`)
	issueFieldRe    = regexp.MustCompile(`\bissue=#?([0-9]+)\b`)
	storyFieldRe    = regexp.MustCompile(`\b(?:story|stories)=([A-Z][A-Z0-9]+-[0-9]+)\b`)
	trackingIssueRe = regexp.MustCompile(`\*\*Tracking:\*\*[^\n#]*#([0-9]+)`)
	targetFieldRe   = regexp.MustCompile(`\b(story|stories|epic|subtasks|issue)=([A-Za-z0-9#,-]+)`)
	storyFileKeyRe  = regexp.MustCompile(`^([A-Z][A-Z0-9]+-[0-9]+)(?:[-.]|$)`)
	jiraKeyOnlyRe   = regexp.MustCompile(`^[A-Z][A-Z0-9]+-[0-9]+$`)
	issueOnlyRe     = regexp.MustCompile(`^#?([0-9]+)$`)
)

// TrackerGrant is a run's consent to tracker updates. An inherited grant
// (InheritedFrom) is a reference: its authority is the parent's grant, re-judged
// at each send, and holds only while the child's story is the parent's.
type TrackerGrant struct {
	Run           string   `json:"run"`
	Gate          string   `json:"gate"`
	GrantedBy     string   `json:"granted_by"`
	GrantedAt     int64    `json:"granted_at"`
	Scope         string   `json:"scope,omitempty"`
	Story         string   `json:"story,omitempty"`
	Items         []string `json:"items,omitempty"`
	InheritedFrom string   `json:"inherited_from,omitempty"`
}

func trackerGrantPath(session, runID string) string {
	return filepath.Join(filepath.Dir(graphRunPath(session, runID)), "tracker-grant.json")
}

// parseTrackerTargets reads the explicit tracker targets a text names — the
// story=, stories=, epic=, subtasks= and issue= fields of the resolve step's
// reply — and the story= key. It is the one reading of targets shared by the
// grant, the dispatch check and the notice; a value that is not a Jira key
// (or, for issue=, an issue number) is no target. A key mentioned in prose is
// not a target: trackerItemsDenial judges those separately. stories= (an
// epic's loop, MUX-258) sets no story: a grant's Story is the one story a
// child run may inherit it for.
func parseTrackerTargets(text string) (story string, targets []string) {
	add := func(t string) {
		if !slices.Contains(targets, t) {
			targets = append(targets, t)
		}
	}
	for _, m := range targetFieldRe.FindAllStringSubmatch(text, -1) {
		for _, v := range strings.Split(m[2], ",") {
			switch {
			case m[1] == "issue":
				if im := issueOnlyRe.FindStringSubmatch(v); im != nil {
					add("#" + im[1])
				}
			case jiraKeyOnlyRe.MatchString(v):
				add(v)
				if m[1] == "story" && story == "" {
					story = v
				}
			}
		}
	}
	return story, targets
}

func trackerGrantDetail(gr *TrackerGrant) string {
	scope := gr.Scope
	if scope == "" {
		scope = "named items"
	}
	return fmt.Sprintf("Graph run %s tracker grant at gate %q by %s · scope %s · story %s · items %s",
		gr.Run, gr.Gate, gr.GrantedBy, scope, gr.Story, strings.Join(gr.Items, ","))
}

// recordTrackerGrant writes the grant a consent gate's approval gives, with its
// audit row from the same clock reading, and confirms the row reads back — a
// grant that cannot be corroborated is not written as if it held.
func recordTrackerGrant(session string, run *GraphRun, gate *Node, by, prompt string) error {
	story, items := parseTrackerTargets(prompt)
	gr := &TrackerGrant{Run: run.ID, Gate: gate.ID, GrantedBy: by, GrantedAt: time.Now().Unix(),
		Scope: gate.TrackerScope, Story: story, Items: items}
	if err := atomicWriteJSON(trackerGrantPath(session, run.ID), gr); err != nil {
		return err
	}
	if err := writeAuditRow(session, by, trackerGrantEvent, trackerGrantDetail(gr), gr.GrantedAt); err != nil {
		_ = os.Remove(trackerGrantPath(session, run.ID))
		return err
	}
	return nil
}

// trackerGrantAuditRow is the event and source of the audit row that
// corroborates gr: the approver's grant row, or the daemon's inheritance row.
func trackerGrantAuditRow(gr *TrackerGrant) (event, source string) {
	if gr.InheritedFrom != "" {
		return trackerGrantInheritedEvent, "daemon"
	}
	return trackerGrantEvent, gr.GrantedBy
}

func trackerGrantAudited(session string, gr *TrackerGrant) bool {
	event, source := trackerGrantAuditRow(gr)
	return auditRowExists(session, event, source, trackerGrantDetail(gr), gr.GrantedAt)
}

// auditRowExists reports whether the lifecycle log holds exactly this row.
func auditRowExists(session, event, source, detail string, ts int64) bool {
	entries, err := ReadLifecycleLog(session)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Event == event && e.Source == source && e.Detail == detail && e.TS == ts {
			return true
		}
	}
	return false
}

// writeAuditRow logs an audit row at ts and confirms it reads back: evidence a
// later check depends on is never assumed written.
func writeAuditRow(session, source, event, detail string, ts int64) error {
	LogLifecycleAt(session, "info", source, event, detail, ts)
	if !auditRowExists(session, event, source, detail, ts) {
		return fmt.Errorf("the %s audit row could not be recorded", event)
	}
	return nil
}

func readTrackerGrant(session, runID string) (*TrackerGrant, error) {
	data, err := os.ReadFile(trackerGrantPath(session, runID))
	if err != nil {
		return nil, err
	}
	var gr TrackerGrant
	if err := json.Unmarshal(data, &gr); err != nil {
		return nil, err
	}
	return &gr, nil
}

// trackerGrantDenial returns the grant that authorizes run's tracker writes, or
// why none does. An inherited grant resolves to the parent's. Pure: it changes
// nothing, and refuses on anything it cannot read.
func trackerGrantDenial(session string, run *GraphRun) (*TrackerGrant, string) {
	return trackerGrantDenialDepth(session, run, 0)
}

func trackerGrantDenialDepth(session string, run *GraphRun, depth int) (*TrackerGrant, string) {
	if depth > maxGrantInheritance {
		return nil, "the tracker grant's parent chain is too deep"
	}
	gr, err := readTrackerGrant(session, run.ID)
	if err != nil {
		return nil, fmt.Sprintf("run %s holds no readable tracker grant", run.ID)
	}
	if gr.Run != run.ID {
		return nil, fmt.Sprintf("the tracker grant in run %s names run %s", run.ID, gr.Run)
	}
	if why := consentGateDenial(session, run, gr); why != "" {
		return nil, why
	}
	if gr.InheritedFrom != "" {
		if run.ParentRun != gr.InheritedFrom {
			return nil, fmt.Sprintf("run %s inherits a tracker grant from %s, which did not start it", run.ID, gr.InheritedFrom)
		}
		parent, err := ReadGraphRun(session, gr.InheritedFrom)
		if err != nil {
			return nil, fmt.Sprintf("parent run %s cannot be read", gr.InheritedFrom)
		}
		if why := parentStartedChild(session, parent, run); why != "" {
			return nil, why
		}
		if !trackerGrantAudited(session, gr) {
			return nil, "no " + trackerGrantInheritedEvent + " audit event matches the run's inherited tracker grant"
		}
		pg, why := trackerGrantDenialDepth(session, parent, depth+1)
		switch {
		case why != "":
			return nil, "the parent's tracker grant does not hold: " + why
		case pg.Story == "" || pg.Story != gr.Story:
			return nil, fmt.Sprintf("run %s works story %q, not the parent's %q", run.ID, gr.Story, pg.Story)
		}
		return pg, ""
	}
	if gr.GrantedBy == ActorAutoApprove {
		if why := autoApproveDenial(session, run, gr.Gate, nil); why != "" {
			return nil, "the run's gate auto-approval no longer stands: " + why
		}
	} else if why := CheckGateApprovalAuthority(gr.GrantedBy, run); why != "" {
		return nil, why
	}
	if !trackerGrantAudited(session, gr) {
		return nil, "no " + trackerGrantEvent + " audit event matches the run's tracker grant"
	}
	return gr, ""
}

// parentStartedChild corroborates a child's parent link from the parent's own
// immutable handoff record (childHandoffDenial), not the child's metadata nor
// the parent node's current task — a loop pass that starts another child does
// not unlink this one.
func parentStartedChild(session string, parent, child *GraphRun) string {
	return childHandoffDenial(session, parent.ID, child.ParentNode, child.ID)
}

// consentGateDenial checks a grant names a tracker_consent gate of the run's
// frozen graph, with the scope that gate declares.
func consentGateDenial(session string, run *GraphRun, gr *TrackerGrant) string {
	data, err := os.ReadFile(graphDefPath(session, run.ID))
	if err != nil {
		return "the run's frozen graph cannot be read"
	}
	g, err := ParseGraph(data)
	if err != nil {
		return "the run's frozen graph cannot be parsed"
	}
	switch n := g.node(gr.Gate); {
	case n == nil || !n.TrackerConsent:
		return fmt.Sprintf("the tracker grant names %q, which is not a tracker_consent gate of run %s", gr.Gate, run.ID)
	case n.TrackerScope != gr.Scope:
		return fmt.Sprintf("the tracker grant's scope %q is not gate %q's", gr.Scope, gr.Gate)
	}
	return ""
}

// trackerItemsDenial reports why payload's tracker targets fall outside gr, or
// "" when they are covered. A write must name at least one explicit target
// (parseTrackerTargets), and every one it names must be granted; a Jira key
// mentioned in prose is refused when it belongs to a project the grant
// touches and is not granted. A defect-issues write must name exactly the
// active defect's tracking issue.
func trackerItemsDenial(session string, gr *TrackerGrant, action, payload string) string {
	_, targets := parseTrackerTargets(payload)
	if gr.Scope == TrackerScopeDefectIssues {
		want := activeDefectIssue(session)
		switch {
		case action != "issue-write":
			return fmt.Sprintf("a %s grant authorizes issue writes only, not %s", TrackerScopeDefectIssues, action)
		case want == "":
			return "the active defect spec names no tracking issue"
		case len(targets) != 1 || targets[0] != want:
			return fmt.Sprintf("it names %s, not exactly the active defect's tracking issue %s", strings.Join(targets, ", "), want)
		}
		return ""
	}
	for _, k := range jiraKeyRe.FindAllString(payload, -1) {
		if !slices.Contains(gr.Items, k) && grantTouchesProject(gr, k) {
			return fmt.Sprintf("it names %s, which the run's tracker grant does not cover (%s)", k, strings.Join(gr.Items, ", "))
		}
	}
	if len(targets) == 0 {
		return "it names no tracker target (story=, stories=, epic=, subtasks= or issue=) for the grant to cover"
	}
	for _, t := range targets {
		if !slices.Contains(gr.Items, t) {
			return fmt.Sprintf("it names %s, which the run's tracker grant does not cover (%s)", t, strings.Join(gr.Items, ", "))
		}
	}
	return ""
}

// grantTouchesProject reports whether item is an issue reference, or a Jira
// key in a project the grant names an item of. A key from another project — a
// spec id in a PR title, say — is not a tracker item of this run, so it is not
// held against the grant; an uncovered key of the story's own project is.
func grantTouchesProject(gr *TrackerGrant, item string) bool {
	project, _, isKey := strings.Cut(item, "-")
	if !isKey || strings.HasPrefix(item, "#") {
		return true
	}
	for _, granted := range gr.Items {
		if p, _, ok := strings.Cut(granted, "-"); ok && p == project {
			return true
		}
	}
	return false
}

// activeDefectIssue returns the active spec's tracking issue as "#<n>", or "".
// The pointer resolves through activeSpecFile's containment check: a spec
// outside the session repo names no issue, so it cannot pick the one a
// defect-issues grant writes to.
func activeDefectIssue(session string) string {
	spec, ok, _, _ := activeSpecFile(session)
	if !ok {
		return ""
	}
	data, err := os.ReadFile(spec)
	if err != nil {
		return ""
	}
	if m := trackingIssueRe.FindSubmatch(data); m != nil {
		return "#" + string(m[1])
	}
	return ""
}

// activeStory returns the Jira key the active doc's filename starts with, or ""
// — ${active_story}, the one story a loop's stage is about (MUX-258), read
// from the doc rather than from a worker's report naming the epic's others.
func activeStory(session string) string {
	spec, ok, _, _ := activeSpecFile(session)
	if !ok {
		return ""
	}
	if m := storyFileKeyRe.FindStringSubmatch(filepath.Base(spec)); m != nil {
		return m[1]
	}
	return ""
}

// activeSubtasks returns the Jira keys the active doc's ## Tracker section
// maps to its phases, comma-joined, or "" — ${active_subtasks}. Named in a
// stage's payload, each is judged by trackerItemsDenial at the send, so a
// reused doc mapping a subtask outside the run's grant refuses the stage.
func activeSubtasks(session string) string {
	spec, ok, _, _ := activeSpecFile(session)
	if !ok {
		return ""
	}
	data, err := os.ReadFile(spec)
	if err != nil {
		return ""
	}
	var keys []string
	inTracker := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "## ") {
			inTracker = strings.TrimSpace(line) == "## Tracker"
			continue
		}
		if !inTracker {
			continue
		}
		for _, k := range jiraKeyRe.FindAllString(line, -1) {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	return strings.Join(keys, ",")
}

// graphHasTrackerConsent reports whether g has a tracker_consent gate.
func graphHasTrackerConsent(g *Graph) bool {
	for i := range g.Nodes {
		if g.Nodes[i].TrackerConsent {
			return true
		}
	}
	return false
}

// trackerWriteUntracked reports whether a tracker-write node is skipped: its
// graph takes tracker consent and the run holds no grant at all — its consent
// gate passed it as untracked — or its grant is scoped to defect issues and the
// active defect has no tracking issue to write to. A grant that exists but no
// longer holds is not skipped: its writes are dispatched and refused at the
// send, so the refusal is seen.
func trackerWriteUntracked(session string, run *GraphRun, g *Graph, n *Node) bool {
	if !gatedTrackerWriteActions[n.Action] || !graphHasTrackerConsent(g) {
		return false
	}
	gr, err := readTrackerGrant(session, run.ID)
	if os.IsNotExist(err) {
		_, uerr := os.Stat(trackerUntrackedPath(session, run.ID))
		return uerr == nil
	}
	return err == nil && gr.Scope == TrackerScopeDefectIssues && activeDefectIssue(session) == ""
}

func trackerUntrackedPath(session, runID string) string {
	return filepath.Join(filepath.Dir(graphRunPath(session, runID)), "tracker-untracked.json")
}

// recordUntracked makes a consent gate's untracked decision explicit, so a
// later tracker stage skips only on that decision — a run whose grant record
// went missing is dispatched and refused, not quietly treated as untracked.
func recordUntracked(session string, run *GraphRun, gate *Node, reason string) error {
	return atomicWriteJSON(trackerUntrackedPath(session, run.ID),
		map[string]any{"gate": gate.ID, "reason": reason, "at": time.Now().Unix()})
}

// consentReportCut names the report a consent gate's text would cut at
// maxInterpolatedOutput, or says why the reports cannot be read; "" when the
// gate shows every report whole. A cut item list can end inside a key and
// grant a shorter one, so such a gate is refused, never offered in part.
func consentReportCut(session string, run *GraphRun, gate *Node) string {
	refs := nodeOutputRefRe.FindAllStringSubmatch(nodeMessage(session, gate), -1)
	if len(refs) == 0 {
		return ""
	}
	statuses, err := ReadAllNodeStatuses(session, run.ID)
	if err != nil {
		return fmt.Sprintf("tracker consent refused: the reports it shows cannot be read: %v", err)
	}
	for _, m := range refs {
		if st, ok := statuses[m[1]]; ok && len(st.Output) > maxInterpolatedOutput {
			return fmt.Sprintf("tracker consent refused: node %q's report is %d bytes, past the %d a gate shows — its item list would be granted in part",
				m[1], len(st.Output), maxInterpolatedOutput)
		}
	}
	return ""
}

// trackerConsentPassed says why a consent gate need not wait for a person, or
// "" when it must. An untracked run — its gate names no story=, stories= and no issue=,
// the resolve step having found neither — passes with no grant, so every later
// tracker write is skipped (trackerWriteUntracked); keeping the gate on every
// path keeps the validator's gate rule whole. A child working its parent's
// story passes on the inherited grant.
func trackerConsentPassed(session string, run *GraphRun, gate *Node, prompt string) string {
	if gate.TrackerScope == "" && !storyFieldRe.MatchString(prompt) && !issueFieldRe.MatchString(prompt) {
		reason := "untracked — no story or issue to keep in step, so no tracker consent is needed"
		if err := recordUntracked(session, run, gate, reason); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-tracker-grant-failed",
				fmt.Sprintf("%s: %s: cannot record the untracked decision: %v — the gate waits for a person", run.ID, gate.ID, err))
			return ""
		}
		return reason
	}
	if inheritTrackerGrant(session, run, gate, prompt) {
		return "tracker consent inherited from parent run " + run.ParentRun
	}
	return ""
}

// inheritTrackerGrant gives a child run its parent's grant at its consent gate
// when the child works the parent's story (MUX-256 follow-up decision B), and
// reports whether it did. Nothing else of the parent's is inherited.
//
// Every target the child's gate shows must be one the parent's grant names:
// a child that resolved an item its parent never showed the person — a new
// subtask, another issue — leaves its gate waiting for a consent of its own.
func inheritTrackerGrant(session string, run *GraphRun, gate *Node, prompt string) bool {
	if run.ParentRun == "" {
		return false
	}
	parent, err := ReadGraphRun(session, run.ParentRun)
	if err != nil {
		return false
	}
	pg, why := trackerGrantDenial(session, parent)
	story, targets := parseTrackerTargets(prompt)
	if why != "" || story == "" || story != pg.Story || gate.TrackerScope != pg.Scope {
		return false
	}
	for _, t := range targets {
		if !slices.Contains(pg.Items, t) {
			return false
		}
	}
	if why := parentStartedChild(session, parent, run); why != "" {
		return false
	}
	gr := &TrackerGrant{Run: run.ID, Gate: gate.ID, GrantedBy: pg.GrantedBy, GrantedAt: time.Now().Unix(),
		Scope: pg.Scope, Story: story, Items: pg.Items, InheritedFrom: parent.ID}
	err = atomicWriteJSON(trackerGrantPath(session, run.ID), gr)
	if err == nil {
		if err = writeAuditRow(session, "daemon", trackerGrantInheritedEvent, trackerGrantDetail(gr), gr.GrantedAt); err != nil {
			_ = os.Remove(trackerGrantPath(session, run.ID))
		}
	}
	if err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-tracker-grant-failed",
			fmt.Sprintf("%s: %s: cannot record the inherited grant: %v", run.ID, gate.ID, err))
		return false
	}
	return true
}

// trackerNoticePayload is the notice for event at nodeID's visit: the graph's
// frozen tracker_notice, interpolated, then the run, event, node and visit —
// distinct visits must not read as one message to the bus's duplicate checks.
func trackerNoticePayload(session string, run *GraphRun, g *Graph, event, nodeID string, visit int) string {
	return interpolateGraphMessage(session, run, g.TrackerNotice, "") +
		fmt.Sprintf("\n\nGraph run %s %s at node %q (visit %d).", run.ID, event, nodeID, visit)
}

// nodeVisit is nodeID's current visit, or 0 when its status cannot be read.
func nodeVisit(session, runID, nodeID string) int {
	if st, err := ReadNodeStatus(session, runID, nodeID); err == nil {
		return st.Visit
	}
	return 0
}

// trackerNoticeEvent is the audit row that corroborates a notice occurrence
// record; rotation preserves it (lifecycleAuditEvents).
const trackerNoticeEvent = "graph-tracker-notice"

// trackerNoticeMaxAge is how long a notice suppressed behind another request
// to plan is retried before it is dropped, with a log row.
const trackerNoticeMaxAge = 3600

// Notice occurrence record states, the record file's extension.
const (
	noticePending = ".pending"
	noticeSent    = ".sent"
	noticeDropped = ".dropped"
)

// trackerNotice is one occurrence of a run's notice — an event at a node's
// visit — and the only state its delivery keeps. It is written, after its
// audit row, before the first send: a daemon that dies before delivering
// leaves it pending for the next tick. Its message id is fixed up front, so a
// resend first asks the session log whether that id already went out.
type trackerNotice struct {
	Run     string `json:"run"`
	Event   string `json:"event"`
	Node    string `json:"node"`
	Visit   int    `json:"visit"`
	MsgID   string `json:"msg_id"`
	Payload string `json:"payload"`
	At      int64  `json:"at"`
}

func trackerNoticeBase(session, runID, event, nodeID string, visit int) string {
	return filepath.Join(filepath.Dir(graphRunPath(session, runID)),
		fmt.Sprintf("tracker-notice-%s-%s-%d", strings.ReplaceAll(event, " ", "-"), nodeID, visit))
}

func trackerNoticeDetail(n *trackerNotice) string {
	return fmt.Sprintf("Graph run %s %s at node %q visit %d: notice %s, payload sha256 %x",
		n.Run, n.Event, n.Node, n.Visit, n.MsgID, sha256.Sum256([]byte(n.Payload)))
}

// trackerNoticeRecords returns runID's occurrence records in every state, or
// every run's pending records when runID is "".
func trackerNoticeRecords(session, runID string) map[string]*trackerNotice {
	pattern := filepath.Join(filepath.Dir(graphRunPath(session, runID)), "tracker-notice-*")
	if runID == "" {
		pattern = filepath.Join(filepath.Dir(filepath.Dir(graphRunPath(session, "x"))), "*", "tracker-notice-*"+noticePending)
	}
	paths, _ := filepath.Glob(pattern)
	records := make(map[string]*trackerNotice, len(paths))
	for _, p := range paths {
		var n trackerNotice
		if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &n) == nil {
			records[p] = &n
		}
	}
	return records
}

// trackerNoticeMatches reports why m is not a notice the run recorded, or ""
// when it carries the id and exact payload of one of the run's occurrence
// records whose audit row corroborates it. Matching the record, not a payload
// rebuilt from the node's current visit, keeps a pending notice valid after
// the node has moved on; its grant and targets are still checked at the send.
func trackerNoticeMatches(session string, d *graphDispatch, m Message) string {
	if d.graph.TrackerNotice == "" {
		return "the run's frozen graph defines no tracker_notice"
	}
	for _, n := range trackerNoticeRecords(session, d.run.ID) {
		if n.Run != d.run.ID || n.MsgID != m.ID || n.Payload != m.Payload {
			continue
		}
		if !auditRowExists(session, trackerNoticeEvent, "daemon", trackerNoticeDetail(n), n.At) {
			return fmt.Sprintf("no %s audit event corroborates the run's notice record %s", trackerNoticeEvent, n.MsgID)
		}
		return ""
	}
	return "the message is not one of the run's recorded tracker notices"
}

// sendTrackerNotice sends plan the run's tracker notice for event at nodeID,
// once per occurrence — the node's visit, so a later loop pass parking at the
// same gate is a new one, however soon — under the run's grant (MUX-256 follow-up
// decision C). A run without a tracker_notice, or without a grant that holds,
// sends nothing.
//
// Every graph tracker request shares sender, recipient and action, so one in
// flight — this run's or another's — suppresses the notice as a duplicate. A
// failure or a park happens once and is never re-observed, so the occurrence
// is recorded pending before the first send (trackerNotice) and retried each
// tick (retryTrackerNotices) until delivered or too old.
func sendTrackerNotice(session string, run *GraphRun, g *Graph, event, nodeID string) {
	if g.TrackerNotice == "" {
		return
	}
	if _, why := trackerGrantDenial(session, run); why != "" {
		return
	}
	visit := nodeVisit(session, run.ID, nodeID)
	base := trackerNoticeBase(session, run.ID, event, nodeID, visit)
	if seen, _ := filepath.Glob(base + ".*"); len(seen) > 0 {
		return
	}
	n := &trackerNotice{Run: run.ID, Event: event, Node: nodeID, Visit: visit, MsgID: NewMsgID(graphSender),
		Payload: trackerNoticePayload(session, run, g, event, nodeID, visit), At: time.Now().Unix()}
	if err := writeAuditRow(session, "daemon", trackerNoticeEvent, trackerNoticeDetail(n), n.At); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-tracker-notice-failed", fmt.Sprintf("%s: %s %s: %v", run.ID, nodeID, event, err))
		return
	}
	if err := atomicWriteJSON(base+noticePending, n); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-tracker-notice-failed", fmt.Sprintf("%s: %s %s: %v", run.ID, nodeID, event, err))
		return
	}
	deliverTrackerNotice(session, base+noticePending, n)
}

// deliverTrackerNotice sends the pending record at path unless its id already
// reached plan (MessageReached), then settles it: sent, still pending while
// suppressed and young, or dropped with a log row. A record whose delivery
// cannot be determined stays pending, unsent.
func deliverTrackerNotice(session, path string, n *trackerNotice) {
	reached, lerr := MessageReached(session, "plan", n.MsgID)
	if lerr != nil {
		return
	}
	var err error
	if !reached {
		if run, rerr := ReadGraphRun(session, n.Run); rerr != nil {
			err = errors.New("the run cannot be read")
		} else {
			err = trySendTrackerNotice(session, run, n)
		}
	}
	switch {
	case err == nil:
		_ = os.Rename(path, strings.TrimSuffix(path, noticePending)+noticeSent)
	case errors.Is(err, ErrSendSuppressed) && time.Now().Unix()-n.At < trackerNoticeMaxAge:
	default:
		_ = os.Rename(path, strings.TrimSuffix(path, noticePending)+noticeDropped)
		LogLifecycle(session, "warn", "daemon", "graph-tracker-notice-failed",
			fmt.Sprintf("%s: %s %s: %v — dropped", n.Run, n.Node, n.Event, err))
	}
}

// trySendTrackerNotice sends n as the run's notice, under its recorded id,
// under the grant that holds now.
func trySendTrackerNotice(session string, run *GraphRun, n *trackerNotice) error {
	gr, why := trackerGrantDenial(session, run)
	if why != "" {
		return errors.New(why)
	}
	action := "jira-write"
	if gr.Scope == TrackerScopeDefectIssues || !slices.ContainsFunc(gr.Items, jiraKeyRe.MatchString) {
		action = "issue-write"
	}
	m := NewMessage(graphSender, "plan", "request", action, n.Payload, "")
	m.ID = n.MsgID
	m.GraphRun, m.GraphNode = run.ID, trackerNoticeNode
	return SendNoCC(session, m)
}

// retryTrackerNotices delivers every run's pending notice records.
func retryTrackerNotices(session string) {
	for path, n := range trackerNoticeRecords(session, "") {
		deliverTrackerNotice(session, path, n)
	}
}
