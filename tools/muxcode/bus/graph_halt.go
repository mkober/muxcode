package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// haltHoldReason marks the pending approval of a node whose dispatch a halt
// withdrew, distinguishing it from a wait_human gate and the unverified hold.
const haltHoldReason = "halted"

// haltHold is the pending marker of a halted node. Halted binds the gate — and
// so any approval of it — to the one withdrawn dispatch it was raised for.
// Notice is edit's approval request, built once so a retry re-sends the same
// message id; Notified records that it was delivered. By is who halted, so the
// gate stands on this marker alone once the task file is collected.
type haltHold struct {
	Message  string  `json:"message"`
	Reason   string  `json:"reason"`
	Halted   string  `json:"halted"`
	By       string  `json:"by"`
	Notice   Message `json:"notice"`
	Notified bool    `json:"notified,omitempty"`
}

// haltRetry is the approved retry of a halted node, persisted as
// <node>.retry before anything is published, so each step — request sent,
// task created, node pointed at it — is done once, by the same message id,
// across ticks and daemon restarts. The send comes before the task, as in
// every graph dispatch: the send's duplicate guard refuses a request whose
// own in-flight task already exists. Halted names the withdrawn dispatch it
// answers: a retry left over from an earlier halt of the node is discarded.
type haltRetry struct {
	Halted  string  `json:"halted"`
	Message Message `json:"message"`
	Tasked  bool    `json:"tasked,omitempty"`
	Sent    bool    `json:"sent,omitempty"`
}

// haltParked holds a send node whose dispatch HaltAgent withdrew, and reports
// whether it did; false leaves the node to the ordinary harvest (MUX-243
// Decision 3). A halt neither fails the node nor is refused: the run parks at
// a gate naming the halt and who made it, and edit is sent one graph-approval
// request — retried until delivered. Only an approval of this dispatch's own
// gate counts: one left from an earlier halt of the node (a cleanup that
// failed, a crash after the retry landed) is purged and the gate raised anew.
// An approval that passes gateApprovalHolds retries the node
// (retryHaltedDispatch); the other way out is `graph cancel`. It runs ahead of
// the node's explicit timeout, which would otherwise fail a parked node.
//
// A parked node can outlive its task file — CleanExpiredTasks collects tasks
// an hour after they were sent — so once the gate is raised its pending
// marker alone keeps the node parked; without it the harvest failed the node
// as "task record lost" and the approval had nothing left to retry.
func haltParked(session string, run *GraphRun, n *Node, st *GraphNodeStatus) bool {
	hold, held := readHaltHold(session, run.ID, n.ID)
	task, err := ReadTask(session, st.TaskID)
	var by string
	switch {
	case err == nil && strings.HasPrefix(task.Withdrawn, haltWithdrawnPrefix):
		by = strings.TrimPrefix(task.Withdrawn, haltWithdrawnPrefix)
	case err != nil && held && hold.Reason == haltHoldReason && hold.Halted == st.TaskID:
		task, by = Task{ID: st.TaskID}, hold.By
	default:
		return false
	}
	if data, err := os.ReadFile(graphApprovalPath(session, run.ID, n.ID, "approved")); err == nil && held && hold.Halted == task.ID {
		if gateApprovalHolds(session, run, n.ID, data) {
			retryHaltedDispatch(session, run, n, task, by)
		}
		return true
	}
	raiseHaltGate(session, run, n, task, by, hold, held)
	return true
}

func readHaltHold(session, runID, nodeID string) (haltHold, bool) {
	var hold haltHold
	data, err := os.ReadFile(graphApprovalPath(session, runID, nodeID, "pending"))
	if err != nil || json.Unmarshal(data, &hold) != nil {
		return haltHold{}, false
	}
	return hold, true
}

// raiseHaltGate writes the halted node's pending marker for this dispatch —
// purging any approval left from an earlier one — and delivers edit's
// approval request, retrying an undelivered one on later ticks.
func raiseHaltGate(session string, run *GraphRun, n *Node, task Task, by string, hold haltHold, held bool) {
	pending := graphApprovalPath(session, run.ID, n.ID, "pending")
	if !held || hold.Halted != task.ID {
		if err := purgeStaleApproval(session, run.ID, n.ID); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-gate-purge-failed", fmt.Sprintf("%s: %s: %v", run.ID, n.ID, err))
			return
		}
		msg := fmt.Sprintf("Node %q was halted by %s: its %s dispatch %s to %s was withdrawn", n.ID, by, n.Action, task.ID, n.Role)
		hold = haltHold{
			Message: msg,
			Reason:  haltHoldReason,
			Halted:  task.ID,
			By:      by,
			Notice: NewMessage(graphSender, "edit", "request", "graph-approval",
				fmt.Sprintf("Graph run %s (%s): %s — approve to retry the node: muxcode graph approve %s %s, or stop the run: muxcode graph cancel %s",
					run.ID, runProvenance(run), msg, run.ID, n.ID, run.ID), ""),
		}
		if err := writeHaltJSON(session, run.ID, pending, hold); err != nil {
			LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error", fmt.Sprintf("%s: %s: %v", run.ID, n.ID, err))
			return
		}
		LogLifecycle(session, "warn", "daemon", "graph-halt-hold", fmt.Sprintf("%s: %s parked — %s", run.ID, n.ID, msg))
	}
	if hold.Notified {
		return
	}
	if err := sendOnce(session, hold.Notice); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-halt-notify-failed", fmt.Sprintf("%s: %s: %v — retried next tick", run.ID, n.ID, err))
		return
	}
	hold.Notified = true
	if err := writeHaltJSON(session, run.ID, pending, hold); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-marker-error", fmt.Sprintf("%s: %s: %v", run.ID, n.ID, err))
	}
	_ = Notify(session, "edit")
}

// retryHaltedDispatch re-sends a halted node's dispatch once its gate is
// approved. Every step writes haltRetry before the next, and a failed step
// leaves the approval standing for the next tick, which resumes from the
// recorded step with the same message id — a delivered message is not sent
// again, an existing task is not overwritten. The approval is spent only once
// the node points at the delivered dispatch.
func retryHaltedDispatch(session string, run *GraphRun, n *Node, halted Task, by string) {
	path := graphApprovalPath(session, run.ID, n.ID, "retry")
	fail := func(step string, err error) {
		LogLifecycle(session, "warn", "daemon", "graph-halt-retry-failed", fmt.Sprintf("%s: %s: %s: %v — retried next tick", run.ID, n.ID, step, err))
	}
	var r haltRetry
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &r); err != nil {
			fail("read retry", err)
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fail("read retry", err)
		return
	}
	if r.Halted != halted.ID {
		r = haltRetry{Halted: halted.ID}
	}
	if r.Message.ID == "" {
		if roleReloading(session, n.Role) {
			return
		}
		r.Message = graphSendMessage(session, run, n)
		if err := writeHaltJSON(session, run.ID, path, r); err != nil {
			fail("record retry", err)
			return
		}
	}
	m := r.Message
	if !r.Sent {
		if err := sendOnce(session, m); err != nil {
			fail("send", err)
			return
		}
		r.Sent = true
		if err := writeHaltJSON(session, run.ID, path, r); err != nil {
			fail("record send", err)
			return
		}
	}
	if !r.Tasked {
		if _, err := ReadTask(session, m.ID); errors.Is(err, os.ErrNotExist) {
			if err := CreateTask(session, m, nodeTimeoutSecs(n)); err != nil {
				fail("create task", err)
				return
			}
		} else if err != nil {
			fail("read task", err)
			return
		}
		r.Tasked = true
		if err := writeHaltJSON(session, run.ID, path, r); err != nil {
			fail("record task", err)
			return
		}
	}
	err := MutateNodeStatus(session, run.ID, n.ID, func(s *GraphNodeStatus) {
		if s.TaskID == m.ID {
			return
		}
		s.TaskID, s.StartedAt = m.ID, time.Now().Unix()
		s.Redrives, s.LastRedrive = 0, 0
	})
	if err != nil {
		fail("point node at the retry", err)
		return
	}
	if err := purgeStaleApproval(session, run.ID, n.ID); err != nil {
		LogLifecycle(session, "warn", "daemon", "graph-gate-purge-failed", fmt.Sprintf("%s: %s: %v", run.ID, n.ID, err))
	}
	_ = os.Remove(graphApprovalPath(session, run.ID, n.ID, "pending"))
	_ = os.Remove(path)
	LogLifecycle(session, "info", "daemon", "graph-halt-released", fmt.Sprintf(
		"%s: %s — gate approved after the halt by %s; dispatch %s re-sent as %s", run.ID, n.ID, by, halted.ID, m.ID))
}

// sendOnce sends m unless MessageReached finds it already delivered — in the
// recipient's queue, its delivery status or the session log — so a send that
// was interrupted part-way is never delivered twice. Evidence it cannot read
// is an error and nothing is sent; the caller retries next tick.
func sendOnce(session string, m Message) error {
	reached, err := MessageReached(session, m.To, m.ID)
	if err != nil {
		return fmt.Errorf("delivery evidence for %s unreadable: %w", m.ID, err)
	}
	if reached {
		return nil
	}
	return SendNoCC(session, m)
}

func writeHaltJSON(session, runID, path string, v any) error {
	if err := os.MkdirAll(graphApprovalsDir(session, runID), 0o755); err != nil {
		return err
	}
	return atomicWriteJSON(path, v)
}
