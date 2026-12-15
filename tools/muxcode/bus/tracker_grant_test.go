package bus

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// MUX-256 Phase 1: one tracker_consent gate near launch gives the run a grant
// that releases its tracker writes — and nothing else — for the run's life.

const consentPrompt = "Approve tracker updates: TRACKED story=PBP1-5369 epic=PBP1-1 issue=#42"

// consentGraph is consent gate → tracker write j → ordinary gate g2 → commit c
// → tracker write k naming a story outside the grant.
func consentGraph(prompt string) *Graph {
	return &Graph{
		Name:          "consent",
		Start:         "consent",
		TrackerNotice: "The run needs attention: story=PBP1-5369 issue=#42",
		Nodes: []Node{
			{ID: "consent", Type: NodeWaitHuman, TrackerConsent: true, Message: prompt},
			{ID: "j", Type: NodeSend, Role: "plan", Action: "jira-write", Message: "Comment started on story=PBP1-5369 and issue=#42"},
			{ID: "g2", Type: NodeWaitHuman, Message: "approve the commit"},
			{ID: "c", Type: NodeSend, Role: "commit", Action: "commit", Message: "commit it"},
			{ID: "k", Type: NodeSend, Role: "plan", Action: "jira-write", Message: "Transition PBP1-9999 to Done"},
		},
		Edges: []Edge{{From: "consent", To: "j"}, {From: "j", To: "g2"}, {From: "g2", To: "c"}, {From: "c", To: "k"}},
	}
}

// grantedRun creates an agent's consentGraph run and has the user approve its
// consent gate through the executor, so the grant is the real one.
func grantedRun(t *testing.T, prompt string) *GraphRun {
	t.Helper()
	return grantedRunOf(t, consentGraph(prompt))
}

func grantedRunOf(t *testing.T, g *Graph) *GraphRun {
	t.Helper()
	pinActor(t, "auto")
	run := createTestRun(t, g)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "consent"); s != GraphNodeWaiting {
		t.Fatalf("consent state %q, want waiting", s)
	}
	pinActor(t, "")
	if err := ApproveGraphGate(runTestSession, run.ID, "consent"); err != nil {
		t.Fatalf("a person's approval was refused: %v", err)
	}
	step(t, runTestSession, run.ID)
	return run
}

func nodeDispatch(t *testing.T, run *GraphRun, nodeID string) Message {
	t.Helper()
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return graphSendMessage(runTestSession, run, g.node(nodeID))
}

func TestTrackerConsentGrantRecordedAndAudited(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)

	gr, err := readTrackerGrant(runTestSession, run.ID)
	if err != nil {
		t.Fatalf("no grant after the consent gate was approved: %v", err)
	}
	if gr.GrantedBy != ActorUser || gr.Story != "PBP1-5369" || strings.Join(gr.Items, ",") != "PBP1-5369,PBP1-1,#42" {
		t.Errorf("grant = %+v, want the user's, for story PBP1-5369 and items PBP1-5369,PBP1-1,#42", gr)
	}
	if !trackerGrantAudited(runTestSession, gr) {
		t.Error("the grant has no matching graph-tracker-grant audit row")
	}
	msgs, _ := Peek(runTestSession, "plan")
	if len(msgs) != 1 || msgs[0].GraphNode != "j" || msgs[0].Action != "jira-write" {
		t.Errorf("plan inbox = %+v, want the granted jira-write from j", msgs)
	}
}

// Every way a dispatch can fail to be covered by a holding grant is refused;
// the genuine dispatch beside them passes.
func TestTrackerGrantRefusals(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)
	other, err := CreateGraphRun(runTestSession, consentGraph(consentPrompt), "consent", "")
	if err != nil {
		t.Fatal(err)
	}

	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, run, "j")); deny != "" {
		t.Fatalf("the granted dispatch was refused: %q", deny)
	}
	altered := nodeDispatch(t, run, "j")
	altered.Payload = "Comment started on story=PBP1-5369 and close every epic"
	cases := map[string]struct {
		m    Message
		want string
	}{
		"no grant":           {nodeDispatch(t, other, "j"), "holds no readable tracker grant"},
		"item outside grant": {nodeDispatch(t, run, "k"), "does not cover"},
		"payload altered":    {altered, "payload is not what node"},
		"notice not frozen":  {func() Message { m := nodeDispatch(t, run, "j"); m.GraphNode = trackerNoticeNode; return m }(), "not one of the run's recorded tracker notices"},
	}
	for name, tc := range cases {
		if deny := CheckTrackerWriteForMessage(runTestSession, tc.m); !strings.Contains(deny, tc.want) {
			t.Errorf("%s: deny = %q, want one naming %q", name, deny, tc.want)
		}
	}

	data, err := os.ReadFile(trackerGrantPath(runTestSession, run.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trackerGrantPath(runTestSession, other.ID), data, 0644); err != nil {
		t.Fatal(err)
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, other, "j")); !strings.Contains(deny, "names run") {
		t.Errorf("another run's grant copied in: deny = %q", deny)
	}
	forged := strings.Replace(string(data), run.ID, other.ID, 1)
	if err := os.WriteFile(trackerGrantPath(runTestSession, other.ID), []byte(forged), 0644); err != nil {
		t.Fatal(err)
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, other, "j")); !strings.Contains(deny, "audit event") {
		t.Errorf("a hand-written grant with no audit row: deny = %q", deny)
	}
}

// The grant releases tracker writes only: the commit behind the ordinary gate
// is still refused, and a commit standing behind only a consent gate does not
// validate.
func TestTrackerGrantNeverReleasesCommit(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)
	if deny := CheckCommitAuthorityForMessage(runTestSession, nodeDispatch(t, run, "c")); deny == "" {
		t.Error("a tracker grant released a commit")
	}

	g := consentGraph(consentPrompt)
	g.Edges = []Edge{{From: "consent", To: "c"}, {From: "c", To: "j"}, {From: "j", To: "g2"}, {From: "g2", To: "k"}}
	if v := g.Validate(); v.OK() || !strings.Contains(strings.Join(v.Errors, "\n"), "tracker consent never releases a commit") {
		t.Errorf("a commit behind only a consent gate validated: %v", v.Errors)
	}
	if v := consentGraph(consentPrompt).Validate(); !v.OK() {
		t.Errorf("negative control: the commit behind an ordinary gate failed validation: %v", v.Errors)
	}
}

// gateThenConsentGraph is ordinary gate g1 → consent gate → commit c: the
// commit's releasing gate stands before a consent gate, not right before it.
func gateThenConsentGraph() *Graph {
	return &Graph{
		Name:  "gate-consent",
		Start: "g1",
		Nodes: []Node{
			{ID: "g1", Type: NodeWaitHuman, Message: "approve the commit"},
			{ID: "consent", Type: NodeWaitHuman, TrackerConsent: true, Message: consentPrompt},
			{ID: "c", Type: NodeSend, Role: "commit", Action: "commit", Message: "commit it"},
		},
		Edges: []Edge{{From: "g1", To: "consent"}, {From: "consent", To: "c"}},
	}
}

// A commit behind gate → consent validates, so the ordinary gate's approval
// must release it at the backstop — a consent gate between them does not cut
// the gate's territory — and a retry from the commit re-arms that gate, leaving
// the consent behind it to be reached again rather than opened at once.
// Negative control: the same dispatch before the gate is approved is refused.
func TestOrdinaryGateReleasesCommitAcrossConsentGate(t *testing.T) {
	pinCompiledAuthorities(t)
	g := gateThenConsentGraph()
	if v := g.Validate(); !v.OK() {
		t.Fatalf("gate → consent → commit failed validation: %v", v.Errors)
	}
	pinActor(t, "auto")
	run := createTestRun(t, g)
	step(t, runTestSession, run.ID)
	if deny := CheckCommitAuthorityForMessage(runTestSession, nodeDispatch(t, run, "c")); deny == "" {
		t.Fatal("negative control: the commit was released before its gate was approved")
	}
	pinActor(t, "")
	if err := ApproveGraphGate(runTestSession, run.ID, "g1"); err != nil {
		t.Fatal(err)
	}
	pinActor(t, "auto")
	step(t, runTestSession, run.ID)
	pinActor(t, "")
	if err := ApproveGraphGate(runTestSession, run.ID, "consent"); err != nil {
		t.Fatal(err)
	}
	pinActor(t, "auto")
	step(t, runTestSession, run.ID)
	if deny := CheckCommitAuthorityForMessage(runTestSession, nodeDispatch(t, run, "c")); deny != "" {
		t.Fatalf("the approved gate before a consent gate did not release the commit: %s", deny)
	}

	completeSendNode(t, runTestSession, run.ID, "c", OutcomeFailure)
	step(t, runTestSession, run.ID)
	res, err := RetryGraphRun(runTestSession, run.ID, "c")
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	var rearmed []string
	for _, r := range res.Rearmed {
		rearmed = append(rearmed, r.Gate)
	}
	if !slices.Contains(rearmed, "g1") {
		t.Errorf("retry from the commit re-armed %v, not the gate whose approval releases it", rearmed)
	}
	if s := nodeState(t, runTestSession, run.ID, "g1"); s != GraphNodeReady {
		t.Errorf("g1 %q after retry, want ready", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "consent"); s == GraphNodeReady {
		t.Error("the consent behind the re-armed gate was opened while that gate still waits")
	}
}

// For gate → consent → commit the ordinary gate releases the commit, so it is
// the gate whose text must name it — the consent gate releases no commit.
// Negative control: an ordinary gate that names the commit draws no warning.
func TestGateTextNamesCommitAcrossConsentGate(t *testing.T) {
	g := gateThenConsentGraph()
	g.Nodes[0].Message = "approve the next step"
	warns := strings.Join(g.Validate().Warnings, "\n")
	if !strings.Contains(warns, `gate "g1" releases mutation node "c"`) {
		t.Errorf("the ordinary gate's text was not held to the commit it releases: %s", warns)
	}
	if strings.Contains(warns, `gate "consent" releases mutation node "c"`) {
		t.Errorf("the commit was attributed to the consent gate, which never releases one: %s", warns)
	}
	if warns := gateThenConsentGraph().Validate().Warnings; len(warns) != 0 {
		t.Errorf("negative control: a gate naming its commit drew warnings: %v", warns)
	}
}

// In a graph with tracker consent only the run's grant releases a tracker
// write, so one reachable past an ordinary gate alone does not validate.
// Negative control: the same write behind an ordinary gate in a graph with no
// consent gate keeps the plain gate rule.
func TestTrackerWriteNeedsConsentOnEveryPath(t *testing.T) {
	g := consentGraph(consentPrompt)
	g.Start = "g2"
	g.Edges = []Edge{{From: "g2", To: "j"}, {From: "g2", To: "consent"}, {From: "consent", To: "k"}, {From: "consent", To: "c"}}
	errs := strings.Join(g.Validate().Errors, "\n")
	if !strings.Contains(errs, `node "j" fires a tracker write with a path that crosses no tracker_consent gate`) {
		t.Errorf("a tracker write behind only an ordinary gate validated in a consent graph: %s", errs)
	}
	if strings.Contains(errs, `node "k"`) {
		t.Errorf("the write behind the consent gate was refused: %s", errs)
	}

	plain := &Graph{
		Name:  "plain",
		Start: "g",
		Nodes: []Node{
			{ID: "g", Type: NodeWaitHuman, Message: "approve the jira comment"},
			{ID: "j", Type: NodeSend, Role: "plan", Action: "jira-write", Message: "Comment on story=PBP1-5369"},
		},
		Edges: []Edge{{From: "g", To: "j"}},
	}
	if v := plain.Validate(); !v.OK() {
		t.Errorf("negative control: a gated tracker write in a graph without consent failed validation: %v", v.Errors)
	}
}

// A child run working its parent's story passes its consent gate on the
// parent's grant; a child for another story waits at its own. The parent link
// is corroborated from the parent's own state: a child its parent's graph node
// did not start inherits nothing, an inherited grant with no matching audit
// row is refused, and a same-story child resolving a target outside the
// parent's grant waits for its own consent.
func TestTrackerGrantInheritedOnlyForSameStory(t *testing.T) {
	pinCompiledAuthorities(t)
	pg := consentGraph(consentPrompt)
	pg.Nodes = append(pg.Nodes, Node{ID: "x", Type: NodeGraph, Graph: "30-build-test-review"})
	pg.Edges = append(pg.Edges, Edge{From: "k", To: "x"})
	parent := grantedRunOf(t, pg)

	childOf := func(prompt string, startedByParent bool) *GraphRun {
		id := NewGraphRunID("child")
		started := id
		if !startedByParent {
			started = NewGraphRunID("someone-else")
		}
		if err := recordChildHandoff(runTestSession, parent.ID, "x", started); err != nil {
			t.Fatal(err)
		}
		c, err := createGraphRunAs(runTestSession, consentGraph(prompt), "child", "",
			&GraphRun{ID: id, CreatedBy: ActorUser, Trigger: RunTriggerGraphEdge, TriggerDetail: parent.ID, ParentRun: parent.ID, ParentNode: "x"})
		if err != nil {
			t.Fatal(err)
		}
		step(t, runTestSession, c.ID)
		return c
	}
	child := func(prompt string) *GraphRun { return childOf(prompt, true) }

	if c := childOf(consentPrompt, false); nodeState(t, runTestSession, c.ID, "consent") != GraphNodeWaiting {
		t.Error("a child its parent's node did not start inherited the parent's grant")
	}

	same := child(consentPrompt)
	if s := nodeState(t, runTestSession, same.ID, "consent"); s != GraphNodeDone {
		t.Fatalf("same-story child's consent state %q, want done on the inherited grant", s)
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, same, "j")); deny != "" {
		t.Errorf("same-story child's tracker write refused: %q", deny)
	}
	if next := child(consentPrompt); nodeState(t, runTestSession, next.ID, "consent") != GraphNodeDone {
		t.Error("the next loop pass's child did not inherit")
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, same, "j")); deny != "" {
		t.Errorf("the next pass's child unlinked the first: %q", deny)
	}
	if run, _ := ReadGraphRun(runTestSession, same.ID); run.AutoApprove {
		t.Error("the child inherited auto_approve")
	}
	gr, err := readTrackerGrant(runTestSession, same.ID)
	if err != nil {
		t.Fatal(err)
	}
	gr.GrantedAt++
	if err := atomicWriteJSON(trackerGrantPath(runTestSession, same.ID), gr); err != nil {
		t.Fatal(err)
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, same, "j")); !strings.Contains(deny, "audit event") {
		t.Errorf("an inherited grant with no matching audit row: deny = %q", deny)
	}

	other := child("Approve tracker updates: TRACKED story=PBP1-7777")
	if s := nodeState(t, runTestSession, other.ID, "consent"); s != GraphNodeWaiting {
		t.Errorf("different-story child's consent state %q, want waiting for its own consent", s)
	}
	if _, err := readTrackerGrant(runTestSession, other.ID); err == nil {
		t.Error("a different-story child holds a grant")
	}

	wider := child("Approve tracker updates: TRACKED story=PBP1-5369 epic=PBP1-1 subtasks=PBP1-6000 issue=#42")
	if s := nodeState(t, runTestSession, wider.ID, "consent"); s != GraphNodeWaiting {
		t.Errorf("a same-story child resolving a target its parent never granted: consent %q, want waiting for its own consent", s)
	}
	if _, err := readTrackerGrant(runTestSession, wider.ID); err == nil {
		t.Error("a child whose targets exceed the parent's grant holds a grant")
	}
}

// An untracked run passes its consent gate with no grant and skips its tracker
// writes; nothing reaches plan.
func TestUntrackedRunSkipsTrackerWrites(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "auto")
	run := createTestRun(t, consentGraph("Tracker updates: UNTRACKED — no Jira key and no tracking issue"))
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "consent"); s != GraphNodeDone {
		t.Fatalf("untracked consent state %q, want done", s)
	}
	if s := nodeState(t, runTestSession, run.ID, "j"); s != GraphNodeDone {
		t.Errorf("untracked tracker write state %q, want done (skipped)", s)
	}
	if msgs, _ := Peek(runTestSession, "plan"); len(msgs) != 0 {
		t.Errorf("an untracked run sent plan %+v", msgs)
	}
	if _, err := readTrackerGrant(runTestSession, run.ID); err == nil {
		t.Error("an untracked run holds a grant")
	}

	tracked := grantedRun(t, consentPrompt)
	g, err := ReadGraphRunGraph(runTestSession, tracked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(trackerGrantPath(runTestSession, tracked.ID)); err != nil {
		t.Fatal(err)
	}
	if trackerWriteUntracked(runTestSession, tracked, g, g.node("k")) {
		t.Error("a tracked run whose grant went missing was treated as untracked")
	}
}

func noticesToPlan(t *testing.T) int {
	t.Helper()
	msgs, _ := Peek(runTestSession, "plan")
	n := 0
	for _, m := range msgs {
		if m.GraphNode == trackerNoticeNode {
			n++
		}
	}
	return n
}

// The frozen notice is sent once under the grant, and not at all without one.
// Held back behind the run's own in-flight tracker request, it is queued and
// sent by a later tick rather than lost.
func TestTrackerNoticeOnlyUnderGrant(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	sendTrackerNotice(runTestSession, run, g, "failed", "c")
	if n := noticesToPlan(t); n != 0 {
		t.Fatalf("%d notices delivered while j's tracker request was in flight — the guard should have held it", n)
	}
	if queued, _ := pendingNotices(); len(queued) != 1 {
		t.Fatalf("%d notices queued, want the held-back one", len(queued))
	}

	st, err := ReadNodeStatus(runTestSession, run.ID, "j")
	if err != nil {
		t.Fatal(err)
	}
	CompleteTask(runTestSession, st.TaskID, "resp-"+st.TaskID)
	retryTrackerNotices(runTestSession)
	sendTrackerNotice(runTestSession, run, g, "failed", "c")
	if n := noticesToPlan(t); n != 1 {
		t.Errorf("%d notices delivered after the retry, want exactly one", n)
	}
	if queued, _ := pendingNotices(); len(queued) != 0 {
		t.Errorf("%d notices still queued after a successful retry", len(queued))
	}

	if err := TransitionGraphNode(runTestSession, run.ID, "c", GraphNodeReady, nil); err != nil {
		t.Fatal(err)
	}
	sendTrackerNotice(runTestSession, run, g, "failed", "c")
	sendTrackerNotice(runTestSession, run, g, "failed", "c")
	queued, _ := pendingNotices()
	if n := noticesToPlan(t) + len(queued); n != 2 {
		t.Errorf("a second visit to the same node in the same second, replayed, produced %d notices in all, want exactly two", n)
	}

	ungranted, err := CreateGraphRun(runTestSession, consentGraph(consentPrompt), "consent", "")
	if err != nil {
		t.Fatal(err)
	}
	before := noticesToPlan(t)
	sendTrackerNotice(runTestSession, ungranted, g, "failed", "c")
	if n := noticesToPlan(t); n != before {
		t.Error("a run without a grant sent a tracker notice")
	}
}

// On an --auto-approve run the daemon's approval of the consent gate records
// the grant, attributed auto-approve and audited, and the run's tracker write
// is released on it; narrowing the gate authority afterwards withdraws the
// auto-approval and the grant with it. Negative control: the same graph
// launched without the flag waits at its consent with no grant.
func TestAutoApprovedConsentRecordsGrant(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "")
	run := createAutoTestRun(t, consentGraph(consentPrompt))
	step(t, runTestSession, run.ID)
	step(t, runTestSession, run.ID)
	if s := nodeState(t, runTestSession, run.ID, "consent"); s != GraphNodeDone {
		t.Fatalf("consent state %q, want done on the daemon's approval", s)
	}
	gr, err := readTrackerGrant(runTestSession, run.ID)
	if err != nil {
		t.Fatalf("no grant after the daemon approved the consent: %v", err)
	}
	if gr.GrantedBy != ActorAutoApprove {
		t.Errorf("grant attributed to %q, want %s", gr.GrantedBy, ActorAutoApprove)
	}
	if !trackerGrantAudited(runTestSession, gr) {
		t.Error("the auto-approved grant has no audit row")
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, run, "j")); deny != "" {
		t.Errorf("a tracker write on the auto-approved grant was refused: %q", deny)
	}

	pinGateAuthorityConfig(t, "")
	if deny := CheckTrackerWriteForMessage(runTestSession, nodeDispatch(t, run, "j")); !strings.Contains(deny, "auto-approval no longer stands") {
		t.Errorf("with the gate authority withdrawn, deny = %q, want the auto-approval refused", deny)
	}

	pinCompiledAuthorities(t)
	plain := createTestRun(t, consentGraph(consentPrompt))
	step(t, runTestSession, plain.ID)
	if s := nodeState(t, runTestSession, plain.ID, "consent"); s != GraphNodeWaiting {
		t.Errorf("a run launched without --auto-approve: consent state %q, want waiting", s)
	}
	if _, err := readTrackerGrant(runTestSession, plain.ID); err == nil {
		t.Error("a run launched without --auto-approve holds a grant before anyone approved")
	}
}

// Every tracker write in a builtin template is a send to plan — the only role
// holding the Atlassian and GitHub-issue write authority.
func TestBuiltinTrackerNodesArePlans(t *testing.T) {
	for name, raw := range builtinGraphJSON {
		g, err := ParseGraph([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, n := range g.Nodes {
			if gatedTrackerWriteActions[n.Action] && NormalizeBusRole(n.Role) != "plan" {
				t.Errorf("%s: tracker node %q (%s) goes to %q, not plan", name, n.ID, n.Action, n.Role)
			}
		}
	}
}

// A failed tracker stage never fails the run, even as the template's last
// node: an advisory node whose outcome no edge names ends where it stands and
// the run completes, its error kept in the node. Negative control: the same
// node without the flag fails the run, as any unrouted failure does.
func TestFailedTrackerStageDoesNotFailTheRun(t *testing.T) {
	pinCompiledAuthorities(t)
	for _, tc := range []struct {
		advisory bool
		want     string
	}{{true, GraphRunComplete}, {false, GraphRunFailed}} {
		g := &Graph{
			Name:  "stage",
			Start: "consent",
			Nodes: []Node{
				{ID: "consent", Type: NodeWaitHuman, TrackerConsent: true, Message: consentPrompt},
				{ID: "j", Type: NodeSend, Role: "plan", Action: "jira-write", Advisory: tc.advisory, Message: "Comment merged on story=PBP1-5369"},
			},
			Edges: []Edge{{From: "consent", To: "j"}},
		}
		run := grantedRunOf(t, g)
		completeSendNodeWithReply(t, runTestSession, run.ID, "j", "plan", "HTTP 500: transition refused EXIT=1")
		step(t, runTestSession, run.ID)
		r, err := ReadGraphRun(runTestSession, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.State != tc.want {
			t.Errorf("advisory=%v: a failed last tracker write left the run %q, want %q", tc.advisory, r.State, tc.want)
		}
		if st, err := ReadNodeStatus(runTestSession, run.ID, "j"); err != nil || st.Outcome != OutcomeFailure {
			t.Errorf("advisory=%v: the failed write's node %+v (err %v), want outcome failure — its error stays visible", tc.advisory, st, err)
		}
	}
}

// Every tracker write of a template that keeps a tracker in step is advisory,
// so none of them — a template's last node included — can fail its run.
func TestBuiltinTrackerStagesAreAdvisory(t *testing.T) {
	for name, raw := range builtinGraphJSON {
		g, err := ParseGraph([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !graphHasTrackerConsent(g) {
			continue
		}
		for _, n := range g.Nodes {
			if gatedTrackerWriteActions[n.Action] && !n.Advisory {
				t.Errorf("%s: tracker write %q is not advisory — its failure would fail the run", name, n.ID)
			}
		}
	}
}

// pendingNotices is every run's pending notice records.
func pendingNotices() (map[string]*trackerNotice, error) {
	return trackerNoticeRecords(runTestSession, ""), nil
}

// A notice record that no longer matches its audit row — its payload changed
// after it was recorded — is refused at the send, and a forged record with no
// audit row at all is refused too.
func TestTrackerNoticeRecordMustMatchItsAudit(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	st, err := ReadNodeStatus(runTestSession, run.ID, "j")
	if err != nil {
		t.Fatal(err)
	}
	CompleteTask(runTestSession, st.TaskID, "resp-"+st.TaskID)
	sendTrackerNotice(runTestSession, run, g, "failed", "c")
	records := trackerNoticeRecords(runTestSession, run.ID)
	if len(records) != 1 {
		t.Fatalf("%d notice records, want one", len(records))
	}
	var rec *trackerNotice
	for _, r := range records {
		rec = r
	}
	notice := func(payload string) Message {
		m := NewMessage(graphSender, "plan", "request", "jira-write", payload, "")
		m.ID, m.GraphRun, m.GraphNode = rec.MsgID, run.ID, trackerNoticeNode
		return m
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, notice(rec.Payload)); deny != "" {
		t.Fatalf("the recorded notice was refused: %q", deny)
	}

	changed := *rec
	changed.Payload = "Transition story=PBP1-5369 to Done"
	if err := atomicWriteJSON(trackerNoticeBase(runTestSession, run.ID, "failed", "c", rec.Visit)+noticeSent, &changed); err != nil {
		t.Fatal(err)
	}
	if deny := CheckTrackerWriteForMessage(runTestSession, notice(changed.Payload)); !strings.Contains(deny, "audit event") {
		t.Errorf("a record changed after its audit row: deny = %q, want one naming the audit event", deny)
	}

	forged := trackerNotice{Run: run.ID, Event: "parked", Node: "g2", MsgID: NewMsgID(graphSender), Payload: "Close issue=#42", At: time.Now().Unix()}
	if err := atomicWriteJSON(trackerNoticeBase(runTestSession, run.ID, "parked", "g2", 0)+noticePending, &forged); err != nil {
		t.Fatal(err)
	}
	m := notice(forged.Payload)
	m.ID = forged.MsgID
	if deny := CheckTrackerWriteForMessage(runTestSession, m); deny == "" {
		t.Error("a record with no audit row released a notice")
	}
}

// A notice recorded pending whose send never happened — the daemon died in
// between — is delivered by the next tick, once; a record whose message
// already went out is settled without a second send.
func TestPendingTrackerNoticeSurvivesARestart(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)
	st, err := ReadNodeStatus(runTestSession, run.ID, "j")
	if err != nil {
		t.Fatal(err)
	}
	CompleteTask(runTestSession, st.TaskID, "resp-"+st.TaskID)
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := &trackerNotice{Run: run.ID, Event: "failed", Node: "c", MsgID: NewMsgID(graphSender),
		Payload: trackerNoticePayload(runTestSession, run, g, "failed", "c", 0), At: time.Now().Unix()}
	if err := writeAuditRow(runTestSession, "daemon", trackerNoticeEvent, trackerNoticeDetail(n), n.At); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteJSON(trackerNoticeBase(runTestSession, run.ID, "failed", "c", 0)+noticePending, n); err != nil {
		t.Fatal(err)
	}

	sendTrackerNotice(runTestSession, run, g, "failed", "c")
	if got := noticesToPlan(t); got != 0 {
		t.Fatalf("%d notices sent for an occurrence already recorded", got)
	}
	retryTrackerNotices(runTestSession)
	retryTrackerNotices(runTestSession)
	if got := noticesToPlan(t); got != 1 {
		t.Errorf("%d notices delivered for the pending record, want exactly one", got)
	}
	if pending, _ := pendingNotices(); len(pending) != 0 {
		t.Errorf("%d records still pending after delivery", len(pending))
	}

	if err := atomicWriteJSON(trackerNoticeBase(runTestSession, run.ID, "failed", "c", 0)+noticePending, n); err != nil {
		t.Fatal(err)
	}
	retryTrackerNotices(runTestSession)
	if got := noticesToPlan(t); got != 1 {
		t.Errorf("a pending record whose message already went out was sent again (%d notices)", got)
	}
}

// A send interrupted after the inbox append and before the log append, or a
// notice plan consumed before the log caught up, is settled without a second
// send; a delivery that cannot be determined leaves the record pending.
func TestPendingNoticeIdempotentAtTheInbox(t *testing.T) {
	pinCompiledAuthorities(t)
	run := grantedRun(t, consentPrompt)
	st, err := ReadNodeStatus(runTestSession, run.ID, "j")
	if err != nil {
		t.Fatal(err)
	}
	CompleteTask(runTestSession, st.TaskID, "resp-"+st.TaskID)
	g, err := ReadGraphRunGraph(runTestSession, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	pending := func(visit int) (string, *trackerNotice) {
		t.Helper()
		n := &trackerNotice{Run: run.ID, Event: "failed", Node: "c", Visit: visit, MsgID: NewMsgID(graphSender),
			Payload: trackerNoticePayload(runTestSession, run, g, "failed", "c", visit), At: time.Now().Unix()}
		if err := writeAuditRow(runTestSession, "daemon", trackerNoticeEvent, trackerNoticeDetail(n), n.At); err != nil {
			t.Fatal(err)
		}
		path := trackerNoticeBase(runTestSession, run.ID, "failed", "c", visit) + noticePending
		if err := atomicWriteJSON(path, n); err != nil {
			t.Fatal(err)
		}
		return path, n
	}
	planInbox := InboxPath(runTestSession, WindowForRole("plan"))

	_, inInbox := pending(1)
	m := NewMessage(graphSender, "plan", "request", "jira-write", inInbox.Payload, "")
	m.ID, m.GraphRun, m.GraphNode = inInbox.MsgID, run.ID, trackerNoticeNode
	line, err := EncodeMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(planInbox), 0755); err != nil {
		t.Fatal(err)
	}
	if err := appendToFile(planInbox, append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	retryTrackerNotices(runTestSession)
	if got := noticesToPlan(t); got != 1 {
		t.Errorf("a notice already in plan's inbox, unlogged, was sent again: %d notices queued", got)
	}

	consumedPath, consumed := pending(2)
	WriteReceipt(runTestSession, consumed.MsgID, "plan", ReceiptKindAck)
	retryTrackerNotices(runTestSession)
	if got := noticesToPlan(t); got != 1 {
		t.Errorf("a notice plan already consumed was sent again: %d notices queued", got)
	}
	if _, err := os.Stat(consumedPath); err == nil {
		t.Error("a consumed notice's record is still pending")
	}

	unknownPath, _ := pending(3)
	if err := os.Remove(planInbox); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(planInbox, 0755); err != nil {
		t.Fatal(err)
	}
	retryTrackerNotices(runTestSession)
	if _, err := os.Stat(unknownPath); err != nil {
		t.Error("a notice whose delivery could not be determined was settled")
	}
	if got := noticeFailures(t, run.ID); got != 0 {
		t.Errorf("%d notices dropped while delivery was indeterminate", got)
	}
}

// MessageReached never reads the gap a consume leaves between taking the last
// queue copy and writing its receipt: it waits for the consume's inbox lock.
func TestMessageReachedWaitsOutAConsume(t *testing.T) {
	useTempBusDir(t)
	inbox := InboxPath(runTestSession, WindowForRole("plan"))
	if err := os.MkdirAll(filepath.Dir(inbox), 0755); err != nil {
		t.Fatal(err)
	}
	m := NewMessage(graphSender, "plan", "request", "jira-write", "x", "")
	line, err := EncodeMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := appendToFile(inbox, append(line, '\n')); err != nil {
		t.Fatal(err)
	}

	taken := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- withInboxCapLock(runTestSession, WindowForRole("plan"), func() error {
			if err := os.Remove(inbox); err != nil {
				return err
			}
			close(taken)
			time.Sleep(100 * time.Millisecond)
			WriteReceipt(runTestSession, m.ID, "plan", ReceiptKindAck)
			return nil
		})
	}()
	<-taken
	reached, err := MessageReached(runTestSession, "plan", m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reached {
		t.Error("a message mid-consume — queue copy gone, receipt not yet written — read as never sent")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if reached, err := MessageReached(runTestSession, "plan", NewMsgID(graphSender)); err != nil || reached {
		t.Errorf("a message never sent read as reached (%v, %v)", reached, err)
	}
}

// A read whose receipt cannot be written leaves that message queued, so a
// sender recovering an interrupted send still finds it there; the other
// messages of the same read are consumed as before, and the kept one is
// consumed once its receipt can be written.
func TestFailedReceiptKeepsMessageQueued(t *testing.T) {
	useTempBusDir(t)
	inbox := InboxPath(runTestSession, WindowForRole("plan"))
	if err := os.MkdirAll(filepath.Dir(inbox), 0755); err != nil {
		t.Fatal(err)
	}
	queue := func(payload string) Message {
		t.Helper()
		m := NewMessage(graphSender, "plan", "request", "jira-write", payload, "")
		line, err := EncodeMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := appendToFile(inbox, append(line, '\n')); err != nil {
			t.Fatal(err)
		}
		return m
	}
	ids := func(msgs []Message) []string {
		var out []string
		for _, m := range msgs {
			out = append(out, m.ID)
		}
		return out
	}

	for _, tc := range []struct {
		name    string
		consume func() ([]Message, error)
	}{
		{"Receive", func() ([]Message, error) { return Receive(runTestSession, "plan") }},
		{"ReceiveMatchingFunc", func() ([]Message, error) {
			return ReceiveMatchingFunc(runTestSession, "plan", func(Message) bool { return true })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, blocked := queue("ok"), queue("blocked")
			if err := os.MkdirAll(DeliveryPath(runTestSession, blocked.ID), 0755); err != nil {
				t.Fatal(err)
			}
			got, err := tc.consume()
			if err != nil {
				t.Fatal(err)
			}
			if gotIDs := ids(got); len(gotIDs) != 1 || gotIDs[0] != ok.ID {
				t.Errorf("consumed %v, want only %s", gotIDs, ok.ID)
			}
			left, err := Peek(runTestSession, "plan")
			if err != nil {
				t.Fatal(err)
			}
			if leftIDs := ids(left); len(leftIDs) != 1 || leftIDs[0] != blocked.ID {
				t.Errorf("queue holds %v, want the unreceipted %s", leftIDs, blocked.ID)
			}

			if err := os.Remove(DeliveryPath(runTestSession, blocked.ID)); err != nil {
				t.Fatal(err)
			}
			got, err = tc.consume()
			if err != nil {
				t.Fatal(err)
			}
			if gotIDs := ids(got); len(gotIDs) != 1 || gotIDs[0] != blocked.ID {
				t.Errorf("once its receipt could be written, consumed %v, want %s", gotIDs, blocked.ID)
			}
			if _, read := ReadReceipt(runTestSession, blocked.ID); !read {
				t.Error("the kept message was consumed without a receipt")
			}
		})
	}

	t.Run("ReceiveDeliveredIDs drops an injected batch", func(t *testing.T) {
		injected := queue("injected")
		if err := os.MkdirAll(DeliveryPath(runTestSession, injected.ID), 0755); err != nil {
			t.Fatal(err)
		}
		got, err := ReceiveDeliveredIDs(runTestSession, "plan", map[string]bool{injected.ID: true})
		if err != nil {
			t.Fatal(err)
		}
		if gotIDs := ids(got); len(gotIDs) != 1 || gotIDs[0] != injected.ID {
			t.Errorf("consumed %v, want the injected %s", gotIDs, injected.ID)
		}
		if left, _ := Peek(runTestSession, "plan"); len(left) != 0 {
			t.Errorf("an injected message whose receipt failed was kept for another injection: %v", ids(left))
		}
		if err := os.Remove(DeliveryPath(runTestSession, injected.ID)); err != nil {
			t.Fatal(err)
		}
		if reached, err := MessageReached(runTestSession, "plan", injected.ID); err != nil || !reached {
			t.Errorf("an injected message with no receipt left no trace for a resend check (%v, %v)", reached, err)
		}
	})
}

// noticeFailures counts the run's dropped-notice log rows.
func noticeFailures(t *testing.T, runID string) int {
	t.Helper()
	entries, _ := ReadLifecycleLog(runTestSession)
	n := 0
	for _, e := range entries {
		if e.Event == "graph-tracker-notice-failed" && strings.Contains(e.Detail, runID) {
			n++
		}
	}
	return n
}

// Each visit to a node gets its own notice, whether the node was re-armed by
// `graph retry` or by a loop, and a notice queued on an earlier visit is still
// delivered after the node has moved on.
func TestTrackerNoticeSurvivesRetryAndReentry(t *testing.T) {
	t.Run("graph retry", func(t *testing.T) {
		pinCompiledAuthorities(t)
		run := grantedRun(t, consentPrompt)
		g, err := ReadGraphRunGraph(runTestSession, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		st, err := ReadNodeStatus(runTestSession, run.ID, "j")
		if err != nil {
			t.Fatal(err)
		}
		CompleteTask(runTestSession, st.TaskID, "resp-"+st.TaskID)
		sendTrackerNotice(runTestSession, run, g, "failed", "c")

		run, err = ReadGraphRun(runTestSession, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		run.State = GraphRunFailed
		if err := WriteGraphRun(runTestSession, run); err != nil {
			t.Fatal(err)
		}
		if _, err := RetryGraphRun(runTestSession, run.ID, "c"); err != nil {
			t.Fatal(err)
		}
		sendTrackerNotice(runTestSession, run, g, "failed", "c")
		queued, _ := pendingNotices()
		if n := noticesToPlan(t) + len(queued); n != 2 {
			t.Errorf("a failure before and after graph retry produced %d notices in all, want two", n)
		}
	})

	t.Run("queued across re-entry", func(t *testing.T) {
		pinCompiledAuthorities(t)
		run := grantedRun(t, consentPrompt)
		g, err := ReadGraphRunGraph(runTestSession, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		sendTrackerNotice(runTestSession, run, g, "failed", "c")
		if err := TransitionGraphNode(runTestSession, run.ID, "c", GraphNodeReady, nil); err != nil {
			t.Fatal(err)
		}
		sendTrackerNotice(runTestSession, run, g, "failed", "c")
		if queued, _ := pendingNotices(); len(queued) != 2 {
			t.Fatalf("%d notices queued behind j, want one per visit", len(queued))
		}

		st, err := ReadNodeStatus(runTestSession, run.ID, "j")
		if err != nil {
			t.Fatal(err)
		}
		CompleteTask(runTestSession, st.TaskID, "resp-"+st.TaskID)
		retryTrackerNotices(runTestSession)
		queued, _ := pendingNotices()
		if n := noticesToPlan(t) + len(queued); n != 2 {
			t.Errorf("after the retry %d notices are delivered or still queued, want both visits'", n)
		}
		if n := noticeFailures(t, run.ID); n != 0 {
			t.Errorf("%d queued notices were dropped after the node moved on", n)
		}
	})
}

// A defect-issues grant covers the active defect's tracking issue for issue
// writes, and nothing else.
func TestDefectIssuesGrantCoversActiveTrackingIssue(t *testing.T) {
	useTempBusDir(t)
	if err := os.MkdirAll(BusDir(runTestSession), 0755); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	body := []byte("# MUX-900 Defect\n\n**Tracking:** [#77](https://example/77)\n")
	spec := filepath.Join(repo, "MUX-900-defect.md")
	if err := os.WriteFile(spec, body, 0644); err != nil {
		t.Fatal(err)
	}
	if err := WriteActiveSpec(runTestSession, spec); err != nil {
		t.Fatal(err)
	}
	gr := &TrackerGrant{Scope: TrackerScopeDefectIssues}
	if why := trackerItemsDenial(runTestSession, gr, "issue-write", "Comment the PR on issue=#77"); why != "" {
		t.Errorf("the active defect's issue was refused: %q", why)
	}
	outside := filepath.Join(t.TempDir(), "MUX-900-defect.md")
	if err := os.WriteFile(outside, body, 0644); err != nil {
		t.Fatal(err)
	}
	for _, pointer := range []string{outside, filepath.Join("..", filepath.Base(filepath.Dir(outside)), "MUX-900-defect.md")} {
		if err := WriteActiveSpec(runTestSession, pointer); err != nil {
			t.Fatal(err)
		}
		if why := trackerItemsDenial(runTestSession, gr, "issue-write", "Comment the PR on issue=#77"); why == "" {
			t.Errorf("a spec outside the session repo (%s) picked the grant's issue", pointer)
		}
	}
	if err := WriteActiveSpec(runTestSession, spec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ action, payload string }{
		{"issue-write", "Close issue=#78"},
		{"issue-write", "Comment on the defect's issue"},
		{"issue-write", "Comment on issue=#77 and issue=#78"},
		{"jira-write", "Comment on issue=#77"},
	} {
		if why := trackerItemsDenial(runTestSession, gr, tc.action, tc.payload); why == "" {
			t.Errorf("%s %q was covered by a defect-issues grant", tc.action, tc.payload)
		}
	}
}

// A named-items grant refuses a write that names no explicit target, and one
// whose explicit target is outside it even in a project the grant never
// touches; a key in prose from an untouched project is not held against it.
func TestTrackerWriteMustNameGrantedTargets(t *testing.T) {
	gr := &TrackerGrant{Story: "PBP1-5369", Items: []string{"PBP1-5369", "#42"}}
	for _, tc := range []struct{ payload, want string }{
		{"Comment on story=PBP1-5369; the PR title is MUX-256 Fix", ""},
		{"Comment that work started", "names no tracker target"},
		{"Comment on story=PBP1-5369 and epic=OTHER-9", "OTHER-9"},
		{"Comment on story=PBP1-5369 and the related PBP1-4000 ticket", "PBP1-4000"},
	} {
		got := trackerItemsDenial(runTestSession, gr, "jira-write", tc.payload)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%q: deny = %q, want one naming %q", tc.payload, got, tc.want)
		}
	}
}

// A consent approved while its displayed prompt is unreadable records no
// grant: the approval is discarded and the gate re-shown for a fresh one, so a
// grant never covers items the person did not see.
func TestTrackerConsentApprovalNeedsTheDisplayedPrompt(t *testing.T) {
	pinCompiledAuthorities(t)
	pinActor(t, "auto")
	run := createTestRun(t, consentGraph(consentPrompt))
	step(t, runTestSession, run.ID)
	pinActor(t, "")
	if err := ApproveGraphGate(runTestSession, run.ID, "consent"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(graphApprovalPath(runTestSession, run.ID, "consent", "pending")); err != nil {
		t.Fatal(err)
	}
	step(t, runTestSession, run.ID)
	if _, err := readTrackerGrant(runTestSession, run.ID); err == nil {
		t.Error("a grant was recorded with no displayed prompt to bind it to")
	}
	if s := nodeState(t, runTestSession, run.ID, "consent"); s != GraphNodeWaiting {
		t.Errorf("consent %q, want waiting for a fresh approval", s)
	}
	if _, err := os.Stat(graphApprovalPath(runTestSession, run.ID, "consent", "approved")); err == nil {
		t.Error("the unbound approval was kept")
	}
	if prompt, shown := gatePrompt(runTestSession, run, consentGraph(consentPrompt).node("consent")); !shown || prompt == "" {
		t.Error("the gate was not re-shown")
	}
}

// A defect-issues run skips an issue stage while the active defect has no
// tracking issue, and dispatches it once the defect has one.
func TestDefectIssueStageSkippedWithoutTrackingIssue(t *testing.T) {
	pinCompiledAuthorities(t)
	g, err := ParseGraph([]byte(builtinGraphJSON["55-defect-backlog-loop"]))
	if err != nil {
		t.Fatal(err)
	}
	useTempBusDir(t)
	if err := os.MkdirAll(BusDir(runTestSession), 0755); err != nil {
		t.Fatal(err)
	}
	run := &GraphRun{ID: NewGraphRunID("55-defect-backlog-loop")}
	if err := os.MkdirAll(filepath.Dir(trackerGrantPath(runTestSession, run.ID)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteJSON(trackerGrantPath(runTestSession, run.ID), &TrackerGrant{Run: run.ID, Scope: TrackerScopeDefectIssues}); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	for _, tc := range []struct {
		body string
		skip bool
	}{
		{"# Defect\n", true},
		{"# Defect\n\n**Tracking:** #77\n", false},
	} {
		spec := filepath.Join(repo, "MUX-900-defect.md")
		if err := os.WriteFile(spec, []byte(tc.body), 0644); err != nil {
			t.Fatal(err)
		}
		if err := WriteActiveSpec(runTestSession, spec); err != nil {
			t.Fatal(err)
		}
		if got := trackerWriteUntracked(runTestSession, run, g, g.node("issue-started")); got != tc.skip {
			t.Errorf("spec %q: skipped = %v, want %v", tc.body, got, tc.skip)
		}
	}
}

// A defect notice's payload binds the issue it was built for — the queue keeps
// that payload — so once the loop has moved to another defect, a retry is
// refused, never sent to the new defect's issue.
func TestDefectNoticePayloadBindsItsIssue(t *testing.T) {
	useTempBusDir(t)
	if err := os.MkdirAll(BusDir(runTestSession), 0755); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Setenv("MUXCODE_SESSION_REPO_DIR", repo)
	spec := func(n string) string {
		p := filepath.Join(repo, "MUX-90"+n+"-defect.md")
		if err := os.WriteFile(p, []byte("# Defect\n\n**Tracking:** #"+n+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := WriteActiveSpec(runTestSession, spec("7")); err != nil {
		t.Fatal(err)
	}
	built := interpolateGraphMessage(runTestSession, nil, "Comment issue=${tracking_issue}", "")
	if err := WriteActiveSpec(runTestSession, spec("8")); err != nil {
		t.Fatal(err)
	}
	gr := &TrackerGrant{Scope: TrackerScopeDefectIssues}
	if why := trackerItemsDenial(runTestSession, gr, "issue-write", built); why == "" {
		t.Errorf("a notice built for #7 passed with #8 active: %q", built)
	}
	if why := trackerItemsDenial(runTestSession, gr, "issue-write", interpolateGraphMessage(runTestSession, nil, "Comment issue=${tracking_issue}", "")); why != "" {
		t.Errorf("negative control: the current defect's notice was refused: %q", why)
	}
}

// Every template that works a story end to end takes one tracker consent and
// carries a notice; each of its tracker writes is plan's, under the shared
// stage rules — which forbid closing an epic — and names its items only through
// the resolve step, never ${intent}.
func TestBuiltinStoryTemplatesKeepTrackerInStep(t *testing.T) {
	for text, why := range map[string]string{
		"Never move an epic to a done or closed status":        "forbid closing an epic",
		"no matching transition = comment the intended status": "fall back to a comment when the workflow lacks the status",
		"none to act on = reply nothing to do":                 "skip an item the run does not have, such as an epic-less story's epic",
		"A failed write: report its exact output and carry on": "keep a failed write from stopping the run",
	} {
		if !strings.Contains(trackerStageRules, text) {
			t.Errorf("the stage rules no longer %s", why)
		}
	}
	if !strings.Contains(trackerSubtasksWork, "never a second subtask for a phase that has one") {
		t.Error("the subtasks stage no longer forbids a duplicate subtask on a re-run")
	}
	spec, err := ParseGraph([]byte(builtinGraphJSON["50-spec-to-pr"]))
	if err != nil {
		t.Fatal(err)
	}
	if n := spec.node("tracker-subtasks"); n == nil || !strings.Contains(n.Message, trackerSubtasksWork) {
		t.Error("50-spec-to-pr no longer gives each phase its subtask")
	}
	for _, name := range []string{"10-story-to-spec", "15-story-to-pr", "50-spec-to-pr", "80-pr-review-fix", "90-ci-fix", "110-pr-merge"} {
		g, err := ParseGraph([]byte(builtinGraphJSON[name]))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !graphHasTrackerConsent(g) || g.TrackerNotice == "" {
			t.Errorf("%s: no tracker_consent gate or no tracker_notice", name)
		}
		writes := 0
		for _, n := range g.Nodes {
			if !gatedTrackerWriteActions[n.Action] {
				continue
			}
			writes++
			if NormalizeBusRole(n.Role) != "plan" || !strings.HasPrefix(n.Message, trackerStageRules) || strings.Contains(n.Message, "${intent}") {
				t.Errorf("%s/%s: a tracker write must be plan's, open with the stage rules, and not name ${intent}", name, n.ID)
			}
		}
		if writes == 0 {
			t.Errorf("%s: makes no tracker write", name)
		}
	}
}

// The defect loop asks one launch consent scoped to defect issues (MUX-256
// follow-up decision A) — auto-approvable, so --auto-approve is that consent —
// and every tracker write it makes is plan's issue-write, never Jira.
func TestDefectLoopTakesOneIssueScopedConsent(t *testing.T) {
	g, err := ParseGraph([]byte(builtinGraphJSON["55-defect-backlog-loop"]))
	if err != nil {
		t.Fatal(err)
	}
	gate := g.node(g.Start)
	if gate == nil || !gate.TrackerConsent || gate.TrackerScope != TrackerScopeDefectIssues || gate.NeverAutoApprove {
		t.Fatalf("start = %+v, want an auto-approvable %s tracker consent", gate, TrackerScopeDefectIssues)
	}
	consents, writes := 0, 0
	for _, n := range g.Nodes {
		if n.TrackerConsent {
			consents++
		}
		if !gatedTrackerWriteActions[n.Action] {
			continue
		}
		writes++
		if n.Action != "issue-write" || NormalizeBusRole(n.Role) != "plan" || !strings.HasPrefix(n.Message, defectIssueRules) {
			t.Errorf("%s: %s/%s — the loop's tracker writes are plan's issue-writes under the defect rules", n.ID, n.Role, n.Action)
		}
	}
	if consents != 1 || writes == 0 {
		t.Errorf("%d consents and %d tracker writes, want one consent and at least one write", consents, writes)
	}
}

func TestTrackerConsentValidation(t *testing.T) {
	for name, n := range map[string]Node{
		"consent on a send":     {ID: "x", Type: NodeSend, Role: "build", Action: "build", Message: "m", TrackerConsent: true},
		"scope without consent": {ID: "x", Type: NodeWaitHuman, Message: "m", TrackerScope: TrackerScopeDefectIssues},
		"unknown scope":         {ID: "x", Type: NodeWaitHuman, Message: "m", TrackerConsent: true, TrackerScope: "everything"},
	} {
		g := &Graph{Name: "v", Start: "x", Nodes: []Node{n}}
		if g.Validate().OK() {
			t.Errorf("%s validated", name)
		}
	}
	g := &Graph{Name: "v", Start: "x", TrackerNotice: "n", Nodes: []Node{{ID: "x", Type: NodeWaitHuman, Message: "m"}}}
	if g.Validate().OK() {
		t.Error("a tracker_notice with no consent gate validated")
	}
}
