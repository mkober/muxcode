package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Outcomes a graph node records beside success, failure and unknown (MUX-267).
//
// OutcomeNeedsDecision is a spawn worker saying, definitely, that it stopped on
// a question only the user can answer. It is not unknown: unknown means nothing
// proves the outcome, and this is a worker stating one. A template routes it to
// a decision gate; with no live edge the node parks on a decision hold
// (parkOnDecision), so it can never fall through to the success edges.
//
// OutcomeDocsOnly is a review whose must-fix and should-fix findings only a
// change under docs/ can clear. A template routes it to a plan node; a review
// node with no docs-only edge records failure instead (routableReviewOutcome).
const (
	OutcomeNeedsDecision = "needs-decision"
	OutcomeDocsOnly      = "docs-only"
)

// NeedsDecisionToken is the spawn worker's third verdict (decision D1): a whole
// word on its own line, with no EXIT token beside it. A word, not a third exit
// code, because every reader of EXIT=<n> that is not changed reads non-zero as
// failure and would start the fix loop.
const NeedsDecisionToken = "NEEDS-DECISION"

// needsDecisionLineRe matches the token as a line of its own. A mention inside
// prose — the instruction asking for it, a negation, a quotation — is not one.
var needsDecisionLineRe = regexp.MustCompile(`(?m)^[ \t]*` + NeedsDecisionToken + `[ \t]*$`)

// Pending-marker reasons for the holds this file raises. Like
// unverifiedHoldReason they separate a hold from a declared wait_human gate.
const (
	decisionHoldReason        = "needs-decision"
	verdictConflictHoldReason = "verdict-conflict"
)

// replyHeadRunes bounds the head of a worker's reply quoted in a gate or hold
// prompt; the whole reply is in the file the prompt names.
const replyHeadRunes = 600

// parseSpawnVerdict reads a spawn worker's verdict from its reply: needs-decision
// when the NEEDS-DECISION line is present, else the EXIT sentinel's outcome.
// found is false when the reply carries neither. A reply carrying both
// contradicts itself and records unknown, with conflict saying so.
func parseSpawnVerdict(payload string) (outcome string, found bool, conflict string) {
	asks := needsDecisionLineRe.MatchString(payload)
	exit, hasExit := parseExitSentinel(payload)
	switch {
	case asks && hasExit:
		return OutcomeUnknown, true, "the reply carries both " + NeedsDecisionToken + " and an EXIT token"
	case asks:
		return OutcomeNeedsDecision, true, ""
	}
	return exit, hasExit, ""
}

// seedVerdict is what a worker's replies to one seed establish.
type seedVerdict struct {
	Outcome string    // the outcome the node records for this worker
	Found   bool      // the first reply carried a verdict token
	First   Message   // the reply whose verdict stands
	Later   []Message // replies after it
	Note    string    // why the outcome is held when the replies contradict themselves or each other
}

// readSeedVerdict applies "first verdict stands" (MUX-267 Phase 4): the first
// reply to a seed fixes the worker's outcome, a later reply that agrees changes
// nothing, and one that disagrees records unknown, so the node holds for a
// person with both verdicts named.
//
// The bus overwrites a seed's ResponseID on every reply (MarkResponded), so
// reading that alone gave the LAST reply's verdict: a second reply sent before
// the harvest replaced the first, and a worker could turn its own recorded
// verdict around by answering again.
func readSeedVerdict(session, seedID string) seedVerdict {
	replies := seedReplies(session, seedID)
	if len(replies) == 0 {
		return seedVerdict{Outcome: OutcomeUnknown}
	}
	first, found, conflict := parseSpawnVerdict(replies[0].Payload)
	if !found {
		first = OutcomeUnknown
	}
	v := seedVerdict{Outcome: first, Found: found, First: replies[0], Later: replies[1:], Note: conflict}
	for _, r := range v.Later {
		if later, ok := replyVerdict(r); later != first {
			v.Outcome = OutcomeUnknown
			v.Note = fmt.Sprintf("its replies disagree — the first (%s) says %s, a later one (%s) says %s",
				replies[0].ID, describeVerdict(first, found), r.ID, describeVerdict(later, ok))
		}
	}
	return v
}

// describeVerdict names an outcome as a person reads it in a hold prompt.
func describeVerdict(outcome string, found bool) string {
	if !found {
		return "nothing (no verdict token)"
	}
	return outcome
}

// replyVerdict is the outcome one reply states, unknown when it states none.
func replyVerdict(m Message) (string, bool) {
	outcome, found, _ := parseSpawnVerdict(m.Payload)
	if !found {
		return OutcomeUnknown, false
	}
	return outcome, true
}

// replyIndex is the bus log's replies grouped by the request they answer, as
// of one state of the log file.
type replyIndex struct {
	info  os.FileInfo
	byReq map[string][]Message
}

var (
	replyIndexMu sync.Mutex
	replyIndexes = map[string]*replyIndex{}
)

// logReplies returns the bus log's replies by the request they answer. The log
// is read once per change of the file, not once per worker: a harvest reads the
// verdicts of a group several times over (outcome, annotations, records), and
// a tick judges every recorded seed. The returned map is shared — read only.
func logReplies(session string) map[string][]Message {
	path := LogPath(session)
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	replyIndexMu.Lock()
	defer replyIndexMu.Unlock()
	if c := replyIndexes[path]; c != nil && os.SameFile(c.info, info) &&
		c.info.Size() == info.Size() && c.info.ModTime().Equal(info.ModTime()) {
		return c.byReq
	}
	msgs, err := readMessages(path)
	if err != nil {
		return nil
	}
	byReq := map[string][]Message{}
	for _, m := range msgs {
		if m.Type == "response" && m.ReplyTo != "" && m.Payload != "" {
			byReq[m.ReplyTo] = append(byReq[m.ReplyTo], m)
		}
	}
	replyIndexes[path] = &replyIndex{info: info, byReq: byReq}
	return byReq
}

// seedReplies returns every reply to a seed, oldest first. The bus log is the
// record of every reply; the delivery status is the fallback for a reply whose
// log line has rotated away, and it names only the latest.
func seedReplies(session, seedID string) []Message {
	if out := logReplies(session)[seedID]; len(out) > 0 {
		return out
	}
	var out []Message
	if ds, err := ReadDeliveryStatus(session, seedID); err == nil && ds.ResponseID != "" {
		if m, found := FindMessageByID(session, ds.ResponseID); found && m.Payload != "" {
			out = append(out, m)
		}
	}
	return out
}

// nodeReplyPath is where a node's full worker reply is kept for the gate or hold
// that quotes its head.
func nodeReplyPath(session, runID, nodeID string) string {
	return filepath.Join(GraphRunDir(session, runID), "replies", nodeID+".md")
}

// writeNodeReply keeps text as the node's reply file and returns its path, or ""
// when it could not be written — the prompt then carries the head alone.
func writeNodeReply(session, runID, nodeID, text string) string {
	path := nodeReplyPath(session, runID, nodeID)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return ""
	}
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		return ""
	}
	return path
}

// replyHead is the head of a reply as a prompt quotes it, marked when cut.
func replyHead(text string) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= replyHeadRunes {
		return text
	}
	return string(runes[:replyHeadRunes]) + " …"
}

// quoteReply is a prompt's account of a worker's reply: its head and the file
// holding all of it.
func quoteReply(session, runID, nodeID, text string) string {
	if strings.TrimSpace(text) == "" {
		return "Its worker's reply is empty."
	}
	where := ""
	if path := writeNodeReply(session, runID, nodeID, text); path != "" {
		where = " (full reply: " + path + ")"
	}
	return fmt.Sprintf("Its worker replied%s: %q", where, replyHead(text))
}

// decisionAnswer is the user's answer to a worker's question, waiting for the
// node's next dispatch.
type decisionAnswer struct {
	Node       string `json:"node"`
	Question   string `json:"question"`
	ReplyFile  string `json:"reply_file,omitempty"`
	Answer     string `json:"answer"`
	AnsweredBy string `json:"answered_by"`
	Via        string `json:"via"` // the gate that took the answer, or "hold"
	At         int64  `json:"at"`
}

func decisionAnswerPath(session, runID, nodeID string) string {
	return filepath.Join(GraphRunDir(session, runID), "decisions", nodeID+".json")
}

func writeDecisionAnswer(session, runID string, a decisionAnswer) error {
	path := decisionAnswerPath(session, runID, a.Node)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return atomicWriteJSON(path, a)
}

// pendingDecisionAnswer reads the answer waiting for a node's next dispatch.
func pendingDecisionAnswer(session, runID, nodeID string) (decisionAnswer, bool) {
	var a decisionAnswer
	data, err := os.ReadFile(decisionAnswerPath(session, runID, nodeID))
	if err != nil || json.Unmarshal(data, &a) != nil || a.Answer == "" {
		return decisionAnswer{}, false
	}
	return a, true
}

// consumeDecisionAnswer removes an answer once its dispatch is sent, so a later
// loop does not hand the worker the same answer twice.
func consumeDecisionAnswer(session string, run *GraphRun, nodeID string) {
	if err := os.Remove(decisionAnswerPath(session, run.ID, nodeID)); err != nil && !os.IsNotExist(err) {
		LogLifecycle(session, "warn", "daemon", "graph-decision-consume-failed",
			fmt.Sprintf("%s: %s: %v", run.ID, nodeID, err))
		return
	}
	LogLifecycle(session, "info", "daemon", "graph-decision-delivered",
		fmt.Sprintf("%s: %s dispatched again with the user's answer", run.ID, nodeID))
}

// decisionAnswerBlock is the text a re-dispatched worker receives with its task.
func decisionAnswerBlock(a decisionAnswer) string {
	return fmt.Sprintf("\n\nTHE USER ANSWERED YOUR QUESTION (given by %s at %s; it is recorded in the active spec under ### Decisions): %s\n"+
		"Carry on from where you stopped, following that answer.", a.AnsweredBy, a.Via, a.Answer)
}

// nodeQuestion is the question a node's worker asked: its recorded output.
func nodeQuestion(session, runID, nodeID string) string {
	st, err := ReadNodeStatus(session, runID, nodeID)
	if err != nil {
		return ""
	}
	return st.Output
}

// decisionGatePrompt adds to a decision gate's prompt the question its asker
// put, quoted with the file holding it, and the command that answers it.
func decisionGatePrompt(session string, run *GraphRun, n *Node, base string) string {
	question := quoteReply(session, run.ID, n.AnswersFor, nodeQuestion(session, run.ID, n.AnswersFor))
	return fmt.Sprintf("%s Node %q stopped on a decision only you can make. %s Answer with: muxcode graph approve %s %s --answer \"<your answer>\" (or --answer-file <path>)",
		base, n.AnswersFor, question, run.ID, n.ID)
}

// pendingMarker is a pending approval marker as written for gates and holds.
//
// A hold raised by raiseHold carries an id, and its notice to edit under that
// id as the message id. An approval names the hold it answers (approvalMatches
// Hold), so one left behind by a release that could not finish clearing never
// releases a later hold of the same node; the notice is delivered until edit's
// bus holds it (deliverHoldNotice).
type pendingMarker struct {
	Message        string `json:"message"`
	Reason         string `json:"reason"`
	AnswerRequired bool   `json:"answer_required"`
	Hold           string `json:"hold,omitempty"`
	Notice         string `json:"notice,omitempty"`
	Visit          int    `json:"visit,omitempty"`
}

// pendingStale reports whether a hold's marker outlived the hold: a release
// recorded the hold as consumed (releaseHold), or — for a hold on one pass of
// its node — the node was re-armed since it was raised (its visit moved on;
// TransitionGraphNode increments it on every re-arm). A release whose cleanup
// failed, or a daemon stopped between a re-arm and its cleanup, then leaves
// nothing that answers or hides the node's next question. Markers with no hold
// id predate ids and are never stale.
//
// Only proof retires a hold. A verdict-conflict hold parks the whole run, not
// one pass of its node: routing may re-arm the node in a loop while the
// conflict is still unanswered, so only its recorded release retires it. A
// node status that cannot be read proves nothing either, and the hold stands.
func pendingStale(session, runID, nodeID string, p pendingMarker) bool {
	if p.Hold == "" {
		return false
	}
	if released, err := os.ReadFile(graphApprovalPath(session, runID, nodeID, "released")); err == nil && string(released) == p.Hold {
		return true
	}
	if p.Reason == verdictConflictHoldReason {
		return false
	}
	st, err := ReadNodeStatus(session, runID, nodeID)
	return err == nil && p.Visit != st.Visit
}

// livePending reads a node's pending hold, clearing one that outlived its hold
// (pendingStale) and reporting it as absent.
func livePending(session, runID, nodeID string) (pendingMarker, bool) {
	p, held := readPendingMarker(session, runID, nodeID)
	if !held || !pendingStale(session, runID, nodeID, p) {
		return p, held
	}
	clearHold(session, runID, nodeID)
	LogLifecycle(session, "info", "daemon", "graph-stale-hold-cleared",
		fmt.Sprintf("%s: %s: hold %s outlived its release — cleared", runID, nodeID, p.Hold))
	return pendingMarker{}, false
}

// releaseHold records a hold as consumed, then clears it, reporting whether the
// record is in place. The record is what makes a failed clear inert: a marker
// left behind names a released hold, so it neither hides the node's next
// question nor lets the same approval release it again.
func releaseHold(session, runID, nodeID, hold string) bool {
	if hold != "" {
		if err := os.WriteFile(graphApprovalPath(session, runID, nodeID, "released"), []byte(hold), 0644); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-gate-purge-failed",
				fmt.Sprintf("%s: %s: cannot record hold %s released: %v", runID, nodeID, hold, err))
			return false
		}
	}
	clearHold(session, runID, nodeID)
	return true
}

// gatePendingMarker is a wait_human gate's pending marker; a decision gate's
// says its release needs an answer, and carries a hold id and the notice for
// edit, so a notice that cannot be sent is retried like a hold's
// (retryHoldNotices) — the question is the gate's whole purpose.
//
// An ordinary gate's marker is informational: a write failure is logged and the
// gate waits anyway. A decision gate's marker is what makes it ask — without it
// --answer is refused as asking nothing — so the gate stays ready, retried each
// tick, until the marker is written.
//
// An adopts_tree gate (MUX-268) takes the same road without the answer: its
// approval adopts the files its prompt lists, so the person must see that list
// before the gate can wait — a lost notice would strand the retry on a list
// nobody was shown.
func gatePendingMarker(session string, run *GraphRun, n *Node, prompt, notice string) (any, error) {
	if n.AnswersFor == "" && !n.AdoptsTree {
		return map[string]any{"message": prompt}, nil
	}
	st, err := ReadNodeStatus(session, run.ID, n.ID)
	if err != nil {
		return nil, err
	}
	return pendingMarker{Message: prompt, AnswerRequired: n.AnswersFor != "", Hold: NewMsgID(graphSender),
		Notice: notice, Visit: st.Visit}, nil
}

func readPendingMarker(session, runID, nodeID string) (pendingMarker, bool) {
	data, err := os.ReadFile(graphApprovalPath(session, runID, nodeID, "pending"))
	if err != nil {
		return pendingMarker{}, false
	}
	p, err := parsePendingMarker(data)
	return p, err == nil
}

// parsePendingMarker reads the fields every pending marker shares. A halt hold
// (haltHold) keeps its notice as a whole message object, not text: that notice
// is left unread, so its marker still parses and its hold is still listed.
func parsePendingMarker(data []byte) (pendingMarker, error) {
	var raw struct {
		pendingMarker
		Notice json.RawMessage `json:"notice"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return pendingMarker{}, err
	}
	p := raw.pendingMarker
	_ = json.Unmarshal(raw.Notice, &p.Notice)
	return p, nil
}

// approvalAnswer reads the answer and the re-dispatch request an approval
// marker carries.
func approvalAnswer(marker []byte) (answer string, redo bool) {
	var m struct {
		Answer string `json:"answer"`
		Redo   bool   `json:"redo"`
	}
	if json.Unmarshal(marker, &m) != nil {
		return "", false
	}
	return strings.TrimSpace(m.Answer), m.Redo
}

// GateApproval is what an approval carries beyond the release itself.
//
// Answer is the user's answer to a decision gate or hold (decision D2). Redo
// asks for an unverified hold's node to be dispatched again rather than
// accepted (decision D3).
type GateApproval struct {
	Answer string
	Redo   bool
	hold   string // the id of the hold approved, copied from its pending marker
}

// ErrAnswerRequired refuses an approval of a decision gate or hold that
// carries no answer: the release exists to deliver one.
var ErrAnswerRequired = errors.New("this is a decision: give the answer")

// ApproveGraphGateWith is ApproveGraphGate carrying an answer or a re-dispatch.
// The choices are checked against what the pending marker asks for, so an
// answer is never silently dropped and a re-dispatch never accepts work instead.
func ApproveGraphGateWith(session, runID, nodeID string, opt GateApproval) error {
	if _, err := ReadNodeStatus(session, runID, nodeID); err != nil {
		return fmt.Errorf("unknown run/node: %w", err)
	}
	run, err := ReadGraphRun(session, runID)
	if err != nil {
		return fmt.Errorf("unknown run: %w", err)
	}
	opt.Answer = strings.TrimSpace(opt.Answer)
	pending, _ := readPendingMarker(session, runID, nodeID)
	if pendingStale(session, runID, nodeID, pending) {
		pending = pendingMarker{}
	}
	switch {
	case pending.AnswerRequired && opt.Answer == "":
		return fmt.Errorf("%w: %q waits for the user's answer — muxcode graph approve %s %s --answer \"<text>\" or --answer-file <path>",
			ErrAnswerRequired, nodeID, runID, nodeID)
	case opt.Redo && pending.Reason != unverifiedHoldReason:
		return fmt.Errorf("--redo dispatches again a node held on an unverified result; %q is not held that way", nodeID)
	case opt.Answer != "" && !pending.AnswerRequired && !opt.Redo:
		return fmt.Errorf("%q asks no question — --answer applies to a decision gate or hold, or with --redo", nodeID)
	}
	opt.hold = pending.Hold
	actor := BusActorVerified()
	if deny := CheckGateApprovalAuthority(actor, run); deny != "" {
		LogLifecycle(session, "warn", actor, "graph-gate-approval-refused",
			fmt.Sprintf("Graph run %s gate %q: %s", runID, nodeID, deny))
		return errors.New(deny)
	}
	return writeGateApprovalWith(session, runID, nodeID, actor, opt)
}

// writeGateApprovalWith is writeGateApproval carrying an answer or a
// re-dispatch. The answer gets an audit row of its own, so who answered what is
// in the lifecycle log as well as in the marker the daemon consumes.
//
// The row's copy of the answer is scrubbed (ScrubPII): rotation keeps the row,
// and an answer may carry a credential the user typed for the worker. The
// marker keeps the answer as given, since it is what the worker receives.
func writeGateApprovalWith(session, runID, nodeID, actor string, opt GateApproval) error {
	if err := os.MkdirAll(graphApprovalsDir(session, runID), 0755); err != nil {
		return err
	}
	approvedAt := time.Now().Unix()
	announceGraphActionAt(session, actor, "graph-gate-approved",
		fmt.Sprintf("Graph run %s gate %q approved by %s", runID, nodeID, actor), approvedAt)
	if opt.Answer != "" {
		logged, _ := ScrubPII(opt.Answer)
		LogLifecycleAt(session, "info", actor, decisionAnsweredEvent,
			fmt.Sprintf("Graph run %s gate %q answered by %s: %s", runID, nodeID, actor, logged), approvedAt)
	}
	marker := map[string]any{"approved_at": approvedAt, "approved_by": actor}
	if opt.Answer != "" {
		marker["answer"] = opt.Answer
	}
	if opt.Redo {
		marker["redo"] = true
	}
	if opt.hold != "" {
		marker["hold"] = opt.hold
	}
	return atomicWriteJSON(graphApprovalPath(session, runID, nodeID, "approved"), marker)
}

// decisionAnsweredEvent is the audit row holding the user's answer; rotation
// preserves it (lifecycleAuditEvents).
const decisionAnsweredEvent = "graph-gate-answered"

// releaseDecisionGate takes the answer a decision gate's approval carries and
// keeps it for the asker's next dispatch. ok is false when the approval holds
// no answer: the marker is spent and the gate waits for a real one.
func releaseDecisionGate(session string, run *GraphRun, n *Node, marker []byte) (string, bool) {
	answer, _ := approvalAnswer(marker)
	if answer == "" {
		LogLifecycle(session, "warn", "daemon", "graph-decision-unanswered",
			fmt.Sprintf("%s: %s approved with no answer — the gate waits for one", run.ID, n.ID))
		_ = purgeStaleApproval(session, run.ID, n.ID)
		return "", false
	}
	question := nodeQuestion(session, run.ID, n.AnswersFor)
	a := decisionAnswer{Node: n.AnswersFor, Question: replyHead(question), Answer: answer,
		AnsweredBy: approvalGrantedBy(marker), Via: "gate " + n.ID, At: time.Now().Unix()}
	if path := writeNodeReply(session, run.ID, n.AnswersFor, question); path != "" {
		a.ReplyFile = path
	}
	if err := writeDecisionAnswer(session, run.ID, a); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-decision-record-failed",
			fmt.Sprintf("%s: %s: %v — the gate stays shut", run.ID, n.ID, err))
		return "", false
	}
	return decisionRecordText(a), true
}

// decisionRecordText is a decision as the plan node that records it reads it,
// through ${output:<gate>}.
func decisionRecordText(a decisionAnswer) string {
	file := ""
	if a.ReplyFile != "" {
		file = " (the worker's full reply: " + a.ReplyFile + ")"
	}
	return fmt.Sprintf("QUESTION from node %s%s: %s\nANSWER given by %s at %s: %s", a.Node, file, a.Question, a.AnsweredBy, a.Via, a.Answer)
}

// edgeLive reports whether any of a node's matching edges may still fire.
func edgeLive(run *GraphRun, edges []Edge, limits []int) bool {
	for i, e := range edges {
		if !(e.MaxIterations > 0 || e.MaxIterationsFromActiveSpec) || run.EdgeFires[EdgeFireKey(e)] < limits[i] {
			return true
		}
	}
	return false
}

// parkOnDecision holds a node whose worker stopped on a decision and that has
// no live edge for it — none in the template, or a capped one spent (decision
// D4). It waits on a person, never on auto-approval, and its release is an
// answer: the node is dispatched again with it, the run neither advances nor
// fails.
func parkOnDecision(session string, run *GraphRun, g *Graph, nodeID string) {
	pending, held := livePending(session, run.ID, nodeID)
	if data, err := os.ReadFile(graphApprovalPath(session, run.ID, nodeID, "approved")); err == nil {
		if held && approvalMatchesHold(pending, data) {
			releaseDecisionHold(session, run, nodeID, pending.Hold, data)
			return
		}
		if !discardStaleApproval(session, run.ID, nodeID) {
			return
		}
	}
	if held {
		return
	}
	prompt := fmt.Sprintf("Node %q stopped on a decision only you can make, and the run has no gate left to ask it at. %s",
		nodeID, quoteReply(session, run.ID, nodeID, nodeQuestion(session, run.ID, nodeID)))
	notice := fmt.Sprintf("Graph run %s (%s): %s — answer to dispatch it again with the answer: muxcode graph approve %s %s --answer \"<your answer>\" (or --answer-file <path>), or cancel the run",
		run.ID, runProvenance(run), prompt, run.ID, nodeID)
	if !raiseHold(session, run, nodeID, prompt, decisionHoldReason, true, notice) {
		return
	}
	LogLifecycle(session, "warn", "daemon", "graph-decision-hold",
		fmt.Sprintf("%s: %s held — needs a decision, no live edge for it", run.ID, nodeID))
	deliverHoldNotice(session, run.ID, nodeID)
	sendTrackerNotice(session, run, g, trackerNoticeEvents[1], nodeID)
}

// approvalMatchesHold reports whether an approval answers the hold pending now.
// One that names another hold was left by a release that could not finish
// clearing; a hold or approval with no id (a gate, an auto-release, a halt
// hold) is matched by the node alone, as before holds had ids.
func approvalMatchesHold(pending pendingMarker, marker []byte) bool {
	var m struct {
		Hold string `json:"hold"`
	}
	if pending.Hold == "" || json.Unmarshal(marker, &m) != nil || m.Hold == "" {
		return true
	}
	return m.Hold == pending.Hold
}

// discardStaleApproval removes an approval that answers no pending hold,
// reporting whether it is gone.
func discardStaleApproval(session, runID, nodeID string) bool {
	if err := purgeStaleApproval(session, runID, nodeID); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-purge-failed", fmt.Sprintf("%s: %s: %v", runID, nodeID, err))
		return false
	}
	LogLifecycle(session, "warn", "daemon", "graph-stale-approval-discarded",
		fmt.Sprintf("%s: %s: an approval of an earlier hold — it releases nothing now", runID, nodeID))
	return true
}

// clearHold consumes a released hold once the release has taken effect: the
// approval, the pending marker and its delivery record. A part that cannot be
// removed is logged; it is inert, since a later hold has its own id.
func clearHold(session, runID, nodeID string) {
	for _, state := range []string{"approved", "pending", "notified", "notice-failed"} {
		if err := os.Remove(graphApprovalPath(session, runID, nodeID, state)); err != nil && !os.IsNotExist(err) {
			LogLifecycle(session, "warn", "daemon", "graph-gate-purge-failed", fmt.Sprintf("%s: %s %s: %v", runID, nodeID, state, err))
		}
	}
}

// releaseDecisionHold acts on an approval of a decision hold: an authorised,
// audited answer re-arms the node with it; anything else is spent and the hold
// stays. Auto-approval never answers for the user.
//
// The answer is kept and the node re-armed before the approval is consumed: a
// write that fails leaves the approval for the next tick to retry, so the node
// is never dispatched without the answer it was released with.
func releaseDecisionHold(session string, run *GraphRun, nodeID, hold string, marker []byte) {
	by := approvalGrantedBy(marker)
	answer, _ := approvalAnswer(marker)
	deny := ""
	switch {
	case by == ActorAutoApprove:
		deny = "auto-approval never answers a decision"
	case !holdReleaseAllowed(session, run, nodeID, by) || !approvalHasAudit(session, run.ID, nodeID, by, marker):
		deny = "a decision hold needs a person or a role the user opted in (" + GateSelfApprovalKey + "), with an audit row"
	case answer == "":
		deny = "the approval carries no answer"
	}
	if deny != "" {
		if discardStaleApproval(session, run.ID, nodeID) {
			LogLifecycle(session, "warn", "daemon", "graph-decision-unanswered",
				fmt.Sprintf("%s: %s approval by %q refused — %s; the hold stays", run.ID, nodeID, by, deny))
		}
		return
	}
	if !keepAnswer(session, run, nodeID, answer, by, "hold") {
		return
	}
	if err := TransitionGraphNode(session, run.ID, nodeID, GraphNodeReady, nil); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-decision-record-failed",
			fmt.Sprintf("%s: %s: %v — the approval is kept for the next tick", run.ID, nodeID, err))
		return
	}
	releaseHold(session, run.ID, nodeID, hold)
	LogLifecycle(session, "info", "daemon", "graph-decision-answered",
		fmt.Sprintf("%s: %s answered by %s — dispatched again with the answer", run.ID, nodeID, by))
}

// keepAnswer stores a hold's answer for the node's next dispatch, reporting
// whether it is stored. Storing it again on a retry writes the same answer.
func keepAnswer(session string, run *GraphRun, nodeID, answer, by, via string) bool {
	question := nodeQuestion(session, run.ID, nodeID)
	a := decisionAnswer{Node: nodeID, Question: replyHead(question), Answer: answer, AnsweredBy: by, Via: via, At: time.Now().Unix()}
	if path := writeNodeReply(session, run.ID, nodeID, question); path != "" {
		a.ReplyFile = path
	}
	if err := writeDecisionAnswer(session, run.ID, a); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-decision-record-failed",
			fmt.Sprintf("%s: %s: %v — the approval is kept for the next tick", run.ID, nodeID, err))
		return false
	}
	return true
}

// redoHeldNode re-arms a node a person sent back from its unverified hold, with
// an answer for it when the approval carried one, reporting whether it did.
// Nothing is consumed here: the caller clears the hold once this succeeds.
func redoHeldNode(session string, run *GraphRun, nodeID string, marker []byte) bool {
	by := approvalGrantedBy(marker)
	if answer, _ := approvalAnswer(marker); answer != "" && !keepAnswer(session, run, nodeID, answer, by, "hold") {
		return false
	}
	if err := TransitionGraphNode(session, run.ID, nodeID, GraphNodeReady, nil); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-unverified-redo-failed",
			fmt.Sprintf("%s: %s: %v — the approval is kept for the next tick", run.ID, nodeID, err))
		return false
	}
	LogLifecycle(session, "info", "daemon", "graph-unverified-redo",
		fmt.Sprintf("%s: %s sent back by %s — dispatched again instead of accepted", run.ID, nodeID, by))
	return true
}

// raiseHold writes a hold's pending marker under a new hold id, with the
// notice edit is to receive about it, reporting whether it is in place. The
// caller delivers the notice (deliverHoldNotice); a delivery that fails is
// retried every tick (retryHoldNotices), since the marker keeps it.
func raiseHold(session string, run *GraphRun, nodeID, prompt, reason string, answerRequired bool, notice string) bool {
	if err := os.MkdirAll(graphApprovalsDir(session, run.ID), 0755); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error", fmt.Sprintf("%s: %s: %v", run.ID, nodeID, err))
		return false
	}
	st, err := ReadNodeStatus(session, run.ID, nodeID)
	if err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error", fmt.Sprintf("%s: %s: %v", run.ID, nodeID, err))
		return false
	}
	marker := pendingMarker{Message: prompt, Reason: reason, AnswerRequired: answerRequired,
		Hold: NewMsgID(graphSender), Notice: notice, Visit: st.Visit}
	if err := atomicWriteJSON(graphApprovalPath(session, run.ID, nodeID, "pending"), marker); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error", fmt.Sprintf("%s: %s: %v", run.ID, nodeID, err))
		return false
	}
	return true
}

// deliverHoldNotice sends a pending hold's notice to edit under the hold's id,
// once: a hold already released, a notice already recorded as delivered, or
// one edit's bus already holds (MessageReached) is not sent again. A failed
// send stays pending and is logged once per hold.
func deliverHoldNotice(session, runID, nodeID string) {
	p, held := livePending(session, runID, nodeID)
	if !held || p.Hold == "" || p.Notice == "" {
		return
	}
	if _, err := os.Stat(graphApprovalPath(session, runID, nodeID, "approved")); err == nil {
		return
	}
	notified := graphApprovalPath(session, runID, nodeID, "notified")
	if data, err := os.ReadFile(notified); err == nil && string(data) == p.Hold {
		return
	}
	reached, err := MessageReached(session, "edit", p.Hold)
	if err != nil {
		return
	}
	if !reached {
		m := NewMessage(graphSender, "edit", "request", "graph-approval", p.Notice, "")
		m.ID = p.Hold
		if err := SendNoCC(session, m); err != nil {
			failed := graphApprovalPath(session, runID, nodeID, "notice-failed")
			if data, _ := os.ReadFile(failed); string(data) != p.Hold {
				_ = os.WriteFile(failed, []byte(p.Hold), 0644)
				LogLifecycle(session, "warn", "daemon", "graph-hold-notice-failed",
					fmt.Sprintf("%s: %s: %v — retried every tick", runID, nodeID, err))
			}
			return
		}
		_ = Notify(session, "edit")
	}
	if err := os.WriteFile(notified, []byte(p.Hold), 0644); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-hold-notice-failed", fmt.Sprintf("%s: %s: %v", runID, nodeID, err))
	}
}

// retryHoldNotices delivers every pending hold notice of a run.
func retryHoldNotices(session, runID string) {
	entries, err := os.ReadDir(graphApprovalsDir(session, runID))
	if err != nil {
		return
	}
	for _, e := range entries {
		if nodeID, ok := strings.CutSuffix(e.Name(), ".pending"); ok {
			deliverHoldNotice(session, runID, nodeID)
		}
	}
}

// spawnHoldPrompt is the unverified hold's prompt for a spawn or map node: why
// it is held, the head of what its worker said and the file holding all of it,
// and what each choice does (MUX-267 Phase 5). The bare "nothing proves it
// succeeded" hid a worker's question from the person deciding.
func spawnHoldPrompt(session string, run *GraphRun, nodeID string) string {
	return fmt.Sprintf("Node %q finished with no authoritative result — its worker's reply established no verdict. %s Approve to accept it as done and continue (muxcode graph approve %s %s), or to dispatch it again (muxcode graph approve %s %s --redo, with --answer \"<text>\" to answer it)",
		nodeID, quoteReply(session, run.ID, nodeID, nodeQuestion(session, run.ID, nodeID)), run.ID, nodeID, run.ID, nodeID)
}

// ListDecisionHolds returns the nodes of a run parked on a decision hold.
func ListDecisionHolds(session, runID string) []UnverifiedHold {
	return listPendingHolds(session, runID, decisionHoldReason)
}

// ListVerdictConflictHolds returns the nodes whose later reply contradicted the
// verdict their run recorded; the run dispatches nothing while one is pending.
func ListVerdictConflictHolds(session, runID string) []UnverifiedHold {
	return listPendingHolds(session, runID, verdictConflictHoldReason)
}

// ListPersonHolds returns every hold of a run that waits on a person and is not
// a declared gate: unverified, halt, decision and verdict-conflict holds.
func ListPersonHolds(session, runID string) []UnverifiedHold {
	return listPendingHolds(session, runID, unverifiedHoldReason, haltHoldReason, decisionHoldReason, verdictConflictHoldReason)
}

// seedVerdictRecord is a harvested worker's recorded verdict, kept so a reply
// that arrives after the harvest can be checked against it.
//
// Outcome is the verdict of the worker's first reply — the one that stands.
// Seen lists the replies already judged: the first, those that agreed with it
// by the harvest, and each later one once its judgement is durable
// (settleLateReplies). A reply not in Seen is still owed a judgement.
type seedVerdictRecord struct {
	Node    string   `json:"node"`
	Seed    string   `json:"seed"`
	Reply   string   `json:"reply"`
	Outcome string   `json:"outcome"`
	Seen    []string `json:"seen"`
}

func seedVerdictsDir(session, runID string) string {
	return filepath.Join(GraphRunDir(session, runID), "verdicts")
}

func seedVerdictPath(session, runID, seedID string) string {
	return filepath.Join(seedVerdictsDir(session, runID), seedID+".json")
}

// recordSeedVerdicts keeps each answered worker's verdict as the node records
// it, at harvest. It runs before the harvest acts on anything, and an error
// stops the harvest for this tick: a verdict the run acted on with no record
// could be contradicted later with nothing to judge the reply against.
//
// A later reply that disagreed by the harvest is left out of Seen, so it is
// judged like any late one: it raises a verdict-conflict hold, or adds to the
// hold the node's unknown outcome raised.
func recordSeedVerdicts(session string, run *GraphRun, n *Node, taskIDs string) error {
	entries, err := ReadSpawnEntries(session)
	if err != nil {
		return err
	}
	for _, id := range strings.Split(taskIDs, ",") {
		for _, e := range entries {
			if e.SpawnRole != id || e.SeedMsgID == "" {
				continue
			}
			v := readSeedVerdict(session, e.SeedMsgID)
			if v.First.ID == "" {
				continue
			}
			first, _ := replyVerdict(v.First)
			rec := seedVerdictRecord{Node: n.ID, Seed: e.SeedMsgID, Reply: v.First.ID, Outcome: first, Seen: []string{v.First.ID}}
			for _, r := range v.Later {
				if later, _ := replyVerdict(r); later == first {
					rec.Seen = append(rec.Seen, r.ID)
				}
			}
			path := seedVerdictPath(session, run.ID, e.SeedMsgID)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := atomicWriteJSON(path, rec); err != nil {
				return err
			}
		}
	}
	return nil
}

// settleLateReplies judges every reply to a recorded seed that is not yet in
// its record's Seen: one that agrees is logged and ignored
// (graph-reply-after-verdict); one that disagrees parks the run at a hold
// naming both verdicts, and the run dispatches nothing until a person releases
// it (verdictConflictParked).
//
// Judgement is rebuilt each tick from durable state — the record and the bus —
// so nothing is lost to a failed write: a reply is added to Seen only after its
// hold is in place, and a record that cannot be read or updated is judged again
// next tick. unsettled reports a reply still owed a judgement — one whose hold
// could not be raised, or one the delivery status names but the log does not
// hold yet — and the caller dispatches nothing while it is true.
func settleLateReplies(session string, run *GraphRun, g *Graph) (unsettled bool) {
	entries, err := os.ReadDir(seedVerdictsDir(session, run.ID))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	replies := logReplies(session)
	for _, f := range entries {
		path := filepath.Join(seedVerdictsDir(session, run.ID), f.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			unsettled = true
			continue
		}
		var rec seedVerdictRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			if os.Rename(path, path+".corrupt") == nil {
				LogLifecycle(session, "warn", "daemon", "graph-verdict-record-corrupt",
					fmt.Sprintf("%s: %s: %v — set aside, its later replies go unjudged", run.ID, f.Name(), err))
			}
			continue
		}
		if !judgeLateReplies(session, run, g, path, &rec, lateRepliesFor(session, rec, replies[rec.Seed])) {
			unsettled = true
		}
	}
	return unsettled
}

// lateRepliesFor is the replies to rec's seed not yet judged, and whether the
// delivery status names one the log does not hold yet. A reply the status names
// but neither the log nor its archives hold is reported as missing.
func lateRepliesFor(session string, rec seedVerdictRecord, logged []Message) lateReplies {
	seen := make(map[string]bool, len(rec.Seen)+1)
	seen[rec.Reply] = true
	for _, id := range rec.Seen {
		seen[id] = true
	}
	var out lateReplies
	inLog := make(map[string]bool, len(logged))
	for _, m := range logged {
		inLog[m.ID] = true
		if !seen[m.ID] {
			out.replies = append(out.replies, m)
		}
	}
	ds, err := ReadDeliveryStatus(session, rec.Seed)
	if err != nil || ds.ResponseID == "" || seen[ds.ResponseID] || inLog[ds.ResponseID] {
		return out
	}
	if m, found := FindMessageByID(session, ds.ResponseID); found {
		out.replies = append(out.replies, m)
	} else {
		out.missing = true
	}
	return out
}

type lateReplies struct {
	replies []Message
	missing bool
}

// judgeLateReplies judges rec's unjudged replies in order, adding each to Seen
// once its judgement is durable, and reports whether none is left owed.
func judgeLateReplies(session string, run *GraphRun, g *Graph, path string, rec *seedVerdictRecord, late lateReplies) bool {
	for _, reply := range late.replies {
		later, ok := replyVerdict(reply)
		if later == rec.Outcome {
			LogLifecycle(session, "info", "daemon", "graph-reply-after-verdict",
				fmt.Sprintf("%s: %s reply %s agrees with the recorded verdict (%s) — ignored", run.ID, rec.Node, reply.ID, rec.Outcome))
		} else if !parkOnVerdictConflict(session, run, g, *rec, reply, describeVerdict(later, ok)) {
			return false
		}
		rec.Seen = append(rec.Seen, reply.ID)
		if err := atomicWriteJSON(path, rec); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-verdict-record-failed", fmt.Sprintf("%s: %s: %v", run.ID, rec.Seed, err))
			return false
		}
	}
	return !late.missing
}

// parkOnVerdictConflict raises the hold for a later reply that contradicts a
// recorded verdict, reporting whether the hold is in place. The recorded
// outcome is never rewritten — the run may have acted on it — so the hold asks
// a person to confirm it stands before the run dispatches anything else. A node
// already held has the contradiction added to its own hold instead, once, under
// a new hold id: an approval given before the person saw the contradiction
// does not cover it, and edit is told again.
func parkOnVerdictConflict(session string, run *GraphRun, g *Graph, rec seedVerdictRecord, reply Message, later string) bool {
	conflict := fmt.Sprintf("Node %q recorded %s from its worker's first reply (%s), and a later reply (%s) says %s.",
		rec.Node, rec.Outcome, rec.Reply, reply.ID, later)
	if p, held := livePending(session, run.ID, rec.Node); held {
		if strings.Contains(p.Message, reply.ID) {
			return true
		}
		p.Message += " " + conflict
		if p.Hold != "" {
			p.Hold = NewMsgID(graphSender)
			p.Notice += " " + conflict
		}
		if err := atomicWriteJSON(graphApprovalPath(session, run.ID, rec.Node, "pending"), p); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error", fmt.Sprintf("%s: %s: %v", run.ID, rec.Node, err))
			return false
		}
		LogLifecycle(session, "warn", "daemon", "graph-reply-conflict", fmt.Sprintf("%s: %s", run.ID, conflict))
		deliverHoldNotice(session, run.ID, rec.Node)
		return true
	}
	prompt := conflict + " The first verdict stands; the run dispatches nothing more until you approve that (muxcode graph approve " +
		run.ID + " " + rec.Node + "), or cancel the run. " + quoteReply(session, run.ID, rec.Node+"-later", reply.Payload)
	notice := fmt.Sprintf("Graph run %s (%s): %s", run.ID, runProvenance(run), prompt)
	if !raiseHold(session, run, rec.Node, prompt, verdictConflictHoldReason, false, notice) {
		return false
	}
	LogLifecycle(session, "warn", "daemon", "graph-reply-conflict", fmt.Sprintf("%s: %s", run.ID, conflict))
	deliverHoldNotice(session, run.ID, rec.Node)
	sendTrackerNotice(session, run, g, trackerNoticeEvents[1], rec.Node)
	return true
}

// verdictConflictParked reports whether the run is parked on a verdict
// conflict, releasing any hold a person has approved first. It reads every
// pending conflict hold, approved or not — the listing for people hides an
// approved one, and an approval is only a release once it is validated and
// consumed here. A hold whose release cannot be recorded stays parked.
//
// A failed read is never a release: a reply already judged is not judged
// again, so a conflict hold that cannot be read this tick would otherwise let
// the run dispatch past it. Any pending marker the scan cannot read — it may be
// a conflict hold — parks the run until it reads again (conflictHolds).
func verdictConflictParked(session string, run *GraphRun) bool {
	nodes, unreadable := conflictHolds(session, run.ID)
	parked := unreadable
	for _, nodeID := range nodes {
		if !releaseConflictHold(session, run, nodeID) {
			parked = true
		}
	}
	return parked
}

// conflictHolds is the executor's scan of a run's verdict-conflict holds: every
// one with a live pending marker, approved or not, and whether any marker —
// or the directory holding them — could not be read or parsed. Unlike
// listPendingHolds it reports what it could not see instead of leaving it out.
func conflictHolds(session, runID string) (nodes []string, unreadable bool) {
	entries, err := os.ReadDir(graphApprovalsDir(session, runID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		logUnreadableHold(session, runID, "", err)
		return nil, true
	}
	for _, e := range entries {
		nodeID, ok := strings.CutSuffix(e.Name(), ".pending")
		if !ok {
			continue
		}
		data, err := os.ReadFile(graphApprovalPath(session, runID, nodeID, "pending"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var p pendingMarker
		if err == nil {
			p, err = parsePendingMarker(data)
		}
		if err != nil {
			logUnreadableHold(session, runID, nodeID, err)
			unreadable = true
			continue
		}
		if p.Reason == verdictConflictHoldReason && !pendingStale(session, runID, nodeID, p) {
			nodes = append(nodes, nodeID)
		}
	}
	return nodes, unreadable
}

// releaseConflictHold releases one conflict hold if a person's validated,
// audited approval of it is waiting, reporting whether the hold is gone. A
// marker that cannot be read again keeps the run parked; one removed since the
// scan is gone.
func releaseConflictHold(session string, run *GraphRun, nodeID string) bool {
	data, err := os.ReadFile(graphApprovalPath(session, run.ID, nodeID, "pending"))
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	var pending pendingMarker
	if err == nil {
		pending, err = parsePendingMarker(data)
	}
	if err != nil {
		logUnreadableHold(session, run.ID, nodeID, err)
		return false
	}
	if pendingStale(session, run.ID, nodeID, pending) {
		clearHold(session, run.ID, nodeID)
		return true
	}
	approval, err := os.ReadFile(graphApprovalPath(session, run.ID, nodeID, "approved"))
	if err != nil {
		return false
	}
	if !approvalMatchesHold(pending, approval) {
		discardStaleApproval(session, run.ID, nodeID)
		return false
	}
	by := approvalGrantedBy(approval)
	if !holdReleaseAllowed(session, run, nodeID, by) || !approvalHasAudit(session, run.ID, nodeID, by, approval) {
		LogLifecycle(session, "warn", "daemon", "graph-unverified-self-approval",
			fmt.Sprintf("%s: %s verdict-conflict approval by %q refused", run.ID, nodeID, by))
		_ = purgeStaleApproval(session, run.ID, nodeID)
		return false
	}
	if !releaseHold(session, run.ID, nodeID, pending.Hold) {
		return false
	}
	LogLifecycle(session, "info", "daemon", "graph-verdict-conflict-released",
		fmt.Sprintf("%s: %s — %s confirmed the first verdict stands", run.ID, nodeID, by))
	return true
}

var (
	unreadableHoldsMu     sync.Mutex
	unreadableHoldsLogged = map[string]bool{}
)

// logUnreadableHold logs, once per run and node for the daemon's life, a hold
// marker the executor could not read — the run stays parked on it each tick.
func logUnreadableHold(session, runID, nodeID string, err error) {
	key := session + "\x00" + runID + "\x00" + nodeID
	unreadableHoldsMu.Lock()
	seen := unreadableHoldsLogged[key]
	unreadableHoldsLogged[key] = true
	unreadableHoldsMu.Unlock()
	if !seen {
		LogLifecycle(session, "warn", "daemon", "graph-hold-unreadable",
			fmt.Sprintf("%s: %s: %v — the run dispatches nothing until it reads", runID, nodeID, err))
	}
}

// hasOutcomeEdge reports whether the graph routes outcome out of nodeID.
func hasOutcomeEdge(g *Graph, nodeID, outcome string) bool {
	for _, e := range g.Edges {
		if e.From == nodeID && edgeOutcome(e) == outcome {
			return true
		}
	}
	return false
}

// routableReviewOutcome keeps a docs-only review routable everywhere: a review
// node with no docs-only edge records failure, so its fix loop takes the
// findings as before and ${failure_report} still names it.
func routableReviewOutcome(g *Graph, nodeID, outcome string) string {
	if outcome == OutcomeDocsOnly && !hasOutcomeEdge(g, nodeID, OutcomeDocsOnly) {
		return OutcomeFailure
	}
	return outcome
}
