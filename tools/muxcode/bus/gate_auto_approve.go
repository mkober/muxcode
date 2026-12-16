package bus

import (
	"errors"
	"fmt"
	"os"
)

// ActorAutoApprove is the approver recorded on a gate the daemon released
// itself, in a run the user launched with gate auto-approval. No process holds
// this identity: CheckGateApprovalAuthority refuses it on every road, and only
// approvalDenial honours it, through autoApproveDenial.
const ActorAutoApprove = "auto-approve"

// autoApproveGrantEvent is the audit row that corroborates a run's
// auto_approve field; rotation preserves it (lifecycleAuditEvents).
const autoApproveGrantEvent = "graph-auto-approve-granted"

// CreateAutoApprovedGraphRun starts a run whose wait_human gates the daemon
// approves itself, so an unattended loop such as 55-defect-backlog-loop or
// 57-epic-story-loop works through its backlog or epic with nobody at the
// keyboard (user decision, 2026-12-10).
//
// The consent a gate collects is given once, at launch, instead of once per
// gate — which is why only a person may give it, and why it is bound to exactly
// what they launched. The launch is refused unless the verified actor is the
// user, the graph declares auto_approvable, and the user holds the gate
// authority: an empty MUXCODE_GATE_AUTHORITY_ROLES still shuts every gate. A
// gate marked never_auto_approve keeps waiting, because its approval means "I
// fixed this by hand", which the daemon cannot say.
//
// The grant's audit row carries the sha256 of the frozen graph and of the
// intent, so a swapped graph.json or an edited intent voids it. It is written
// and read back before any run file exists: a launch whose grant cannot be
// recorded fails whole rather than starting a run that silently waits on gates
// the user believes are unattended. Each release is audited exactly like a
// person's (graph-gate-approved, by auto-approve) and announced to edit;
// unverified holds on the run are released the same way.
func CreateAutoApprovedGraphRun(session string, g *Graph, template, intent string) (*GraphRun, error) {
	return createGraphRun(session, g, template, intent, true)
}

func autoApproveLaunchDenial(g *Graph, actor string) string {
	switch {
	case !g.AutoApprovable:
		return fmt.Sprintf("graph %q does not allow gate auto-approval — its definition lacks auto_approvable", g.Name)
	case actor != ActorUser:
		return fmt.Sprintf("gate auto-approval is the user's consent given up front: %s may not launch an auto-approved run", DescribeRunCreator(actor))
	}
	if deny := CheckGateApprovalAuthority(ActorUser, nil); deny != "" {
		return "gate auto-approval needs the user to hold the gate authority: " + deny
	}
	return ""
}

// autoApproveGrantDetail binds the grant to the run, its frozen graph bytes
// and its intent.
func autoApproveGrantDetail(run *GraphRun, graphJSON []byte) string {
	return fmt.Sprintf("Graph run %s (%s) launched with gate auto-approval by %s · graph sha256 %s · intent sha256 %s",
		run.ID, run.Template, ActorUser, sha256Hex(graphJSON), sha256Hex([]byte(run.Intent)))
}

// recordAutoApproveGrant writes the grant row and confirms it can be read back.
func recordAutoApproveGrant(session string, run *GraphRun, graphJSON []byte) error {
	LogLifecycleAt(session, "info", ActorUser, autoApproveGrantEvent, autoApproveGrantDetail(run, graphJSON), run.CreatedAt)
	if !autoApproveGrantAudited(session, run, graphJSON) {
		return errors.New("gate auto-approval was not started: its grant could not be recorded in the lifecycle log")
	}
	return nil
}

// autoApproveDenial reports why the daemon may not release node nodeID on run
// itself, or "" when it may.
//
// It is decided at every release, not only at launch: run.json and graph.json
// are ordinary files, so the grant must be corroborated by its audit row — the
// standard approvalHasAudit sets for a person's approval — against the graph
// and intent as they are now; a sealed gate authority narrowed mid-run takes
// the user's consent with it; and a never_auto_approve gate is refused here,
// where every road that consumes a daemon approval meets it.
//
// graphJSON is the frozen-graph snapshot the caller already judged against —
// the commit and tracker backstop passes the bytes it matched the dispatch to,
// so the grant is checked against that same graph and not a second read of a
// file that may have changed in between. nil reads graph.json here.
func autoApproveDenial(session string, run *GraphRun, nodeID string, graphJSON []byte) string {
	switch {
	case !run.AutoApprove:
		return "the run was not launched with gate auto-approval"
	case run.CreatedBy != ActorUser:
		return "an auto-approved run must be launched by the user, and this one was launched by " + DescribeRunCreator(run.CreatedBy)
	case CheckGateApprovalAuthority(ActorUser, nil) != "":
		return "the user no longer holds the gate authority"
	}
	if graphJSON == nil {
		data, err := os.ReadFile(graphDefPath(session, run.ID))
		if err != nil {
			return "the run's frozen graph cannot be read"
		}
		graphJSON = data
	}
	if !autoApproveGrantAudited(session, run, graphJSON) {
		return "no " + autoApproveGrantEvent + " audit event matches this run's graph and intent"
	}
	g, err := ParseGraph(graphJSON)
	if err != nil {
		return "the run's frozen graph cannot be parsed"
	}
	switch n := g.node(nodeID); {
	case n == nil:
		return fmt.Sprintf("node %q is not in the run's frozen graph", nodeID)
	case n.NeverAutoApprove:
		return fmt.Sprintf("gate %q is never_auto_approve — it waits for a person", nodeID)
	}
	return ""
}

func autoApproveGrantAudited(session string, run *GraphRun, graphJSON []byte) bool {
	entries, err := ReadLifecycleLog(session)
	if err != nil {
		return false
	}
	want := autoApproveGrantDetail(run, graphJSON)
	for _, e := range entries {
		if e.Event == autoApproveGrantEvent && e.Source == ActorUser && e.Detail == want && e.TS == run.CreatedAt {
			return true
		}
	}
	return false
}

// autoReleaseGate writes the daemon's approval of a gate or hold when the run
// allows it; the next tick harvests it through the same checks as a person's.
// It returns false — and the caller asks edit for an approval instead — when
// the run does not allow it or the write fails.
func autoReleaseGate(session string, run *GraphRun, nodeID string) bool {
	if autoApproveDenial(session, run, nodeID, nil) != "" {
		return false
	}
	if err := writeGateApproval(session, run.ID, nodeID, ActorAutoApprove); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-auto-approve-failed",
			fmt.Sprintf("%s: %s: %v — asking for a manual approval", run.ID, nodeID, err))
		return false
	}
	return true
}

// holdReleaseAllowed reports whether by may release the unverified hold on
// nodeID: a person, a role the user opted in, or the daemon on an
// auto-approved run.
func holdReleaseAllowed(session string, run *GraphRun, nodeID, by string) bool {
	if by == ActorAutoApprove {
		return autoApproveDenial(session, run, nodeID, nil) == ""
	}
	return by == ActorUser || holdReleaseOptedIn(by)
}
