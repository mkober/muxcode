package daemon

import (
	"strings"
	"testing"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

const (
	cleanVerdict   = "0 must-fix, 0 should-fix, 0 nits\nEXIT=0"
	failingVerdict = "1 must-fix, 0 should-fix, 0 nits\nEXIT=1"
)

// verifyingGraph is 50-spec-to-pr's review shape: update-spec on success, fix
// on failure. buildTestReviewGraph is 30-build-test-review's: nothing verifies.
const (
	verifyingGraph = `{"name":"verifying","start":"review","nodes":[
		{"id":"review","type":"send","role":"review","action":"review","message":"r"},
		{"id":"update-spec","type":"send","role":"plan","action":"verify-spec","message":"v"},
		{"id":"fix","type":"send","role":"edit","action":"fix","message":"f"}],
		"edges":[{"from":"review","to":"update-spec"},{"from":"review","to":"fix","outcome":"failure"}]}`
	buildTestReviewGraph = `{"name":"no-verify","start":"review","nodes":[
		{"id":"review","type":"send","role":"review","action":"review","message":"r"},
		{"id":"fix","type":"send","role":"edit","action":"fix","message":"f"}],
		"edges":[{"from":"review","to":"fix","outcome":"failure"}]}`
)

// graphVerifySession is a scratch session with a spec to verify, its own
// lifecycle log, and the dedup window and consumer guard off.
func graphVerifySession(t *testing.T) (string, *Daemon) {
	t.Helper()
	session, d := specLessSession(t)
	seedRepoSpec(t, session)
	return session, d
}

func specLessSession(t *testing.T) (string, *Daemon) {
	t.Helper()
	t.Setenv("MUXCODE_DEDUP_WINDOW", "0")
	t.Setenv("MUXCODE_CONSUMER_GUARD", "0")
	t.Setenv("MUXCODE_LIFECYCLE_LOG_DIR", t.TempDir())
	session := testSession(t)
	return session, New(session, 5, 2)
}

// seedVerifyRun freezes src as a run in the session and returns its id.
func seedVerifyRun(t *testing.T, session, src string) string {
	t.Helper()
	g, err := bus.ParseGraph([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	run, err := bus.CreateGraphRun(session, g, g.Name, "intent")
	if err != nil {
		t.Fatal(err)
	}
	return run.ID
}

// reviewRequest logs a review request, stamped with a graph run and node when
// run is set, as the executor stamps its dispatch.
func reviewRequest(t *testing.T, session, run string) bus.Message {
	t.Helper()
	req := bus.NewMessage("daemon", "review", "request", "review", "Review the latest changes", "")
	if run != "" {
		req.GraphRun, req.GraphNode = run, "review"
	}
	if err := bus.SendForce(session, req); err != nil {
		t.Fatal(err)
	}
	return req
}

func lifecycleEvents(t *testing.T, session, event string) []string {
	t.Helper()
	rows, err := bus.ReadLifecycleLog(session)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		if r.Event == event {
			out = append(out, r.Detail)
		}
	}
	return out
}

// MUX-219, the Phase 1 pin inverted: a review the graph executor dispatched —
// its request stamped with GraphRun and GraphNode — sends plan no verify-spec
// from the daemon, whatever its verdict, when its run has a verify-spec node
// downstream (MUX-251). One plan-verify-graph-owned row names the run, node and
// verify node, distinct from the "nothing moved" plan-verify-suppressed row;
// the reviewed marker and transition still happen, and the movement marker
// stays unwritten. On run 1794626267 plan verified every phase twice in one
// inbox read.
func TestCheckInboxes_GraphOwnedReviewSendsNoVerifySpec(t *testing.T) {
	for _, tc := range []struct{ name, verdict string }{
		{"clean, routed to update-spec", cleanVerdict},
		{"a should-fix, routed to fix", "0 must-fix, 1 should-fix, 0 nits\nEXIT=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, d := graphVerifySession(t)
			run := seedVerifyRun(t, session, verifyingGraph)
			req := reviewRequest(t, session, run)
			reply := bus.NewMessage("review", "edit", "response", "review", tc.verdict, req.ID)
			seedEditInbox(t, session, reply)

			d.checkInboxes()
			if got := countVerifySpec(t, session); got != 0 {
				t.Errorf("verify-spec sent %d time(s) for a graph-owned review, want 0 — the run verifies it", got)
			}
			rows := lifecycleEvents(t, session, "plan-verify-graph-owned")
			if len(rows) != 1 || !strings.Contains(rows[0], run) || !strings.Contains(rows[0], "node review") ||
				!strings.Contains(rows[0], reply.ID) || !strings.Contains(rows[0], "update-spec") {
				t.Errorf("want one plan-verify-graph-owned row naming the run, node, review and verify node: %q", rows)
			}
			if n := lifecycleEvents(t, session, "plan-verify-suppressed"); len(n) != 0 {
				t.Errorf("the graph suppression wrote the 'nothing moved' row: %q", n)
			}
			if st := bus.ReadWorkflowState(session).State; st != bus.StateReviewed {
				t.Errorf("workflow %s, want reviewed — the transition is unchanged", st)
			}
			if got := bus.ReadReviewedMarker(session); got != reply.ID {
				t.Errorf("reviewed marker %q, want %q", got, reply.ID)
			}
			if m := bus.ReadVerifyMovementMarker(session); m != "" {
				t.Errorf("movement marker %q written for a withheld fire", m)
			}
		})
	}
}

// The task record is a second source: a dispatch whose log line is gone but
// whose task carries the run and node is still graph-owned.
func TestCheckInboxes_GraphOwnedByTaskRecord(t *testing.T) {
	session, d := graphVerifySession(t)
	req := bus.NewMessage("daemon", "review", "request", "review", "Review", "")
	req.GraphRun, req.GraphNode = seedVerifyRun(t, session, verifyingGraph), "review"
	if err := bus.CreateTask(session, req, 600); err != nil {
		t.Fatal(err)
	}
	seedEditInbox(t, session, bus.NewMessage("review", "edit", "response", "review", cleanVerdict, req.ID))
	d.checkInboxes()
	if got := countVerifySpec(t, session); got != 0 {
		t.Errorf("verify-spec sent %d time(s); the task record names a graph run", got)
	}
}

// MUX-251: a review stamped by a run with no verify-spec node downstream — the
// 30-build-test-review shape — is not owned. A passing one sends plan exactly
// one daemon verify-spec with a plan-verify-graph-unowned row and no
// plan-verify-graph-owned row: the 2026-11-20 is-advising-gateway row was this
// review suppressed with nothing verifying it. An unreadable run is not owned
// either, its row naming why.
func TestCheckInboxes_ReviewInRunWithoutVerifyNodeFires(t *testing.T) {
	for _, tc := range []struct{ name, why string }{
		{"no verify node", "no verify-spec node is reachable"},
		{"unreadable run", "unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, d := graphVerifySession(t)
			run := "1796000000-gone-run"
			if tc.name == "no verify node" {
				run = seedVerifyRun(t, session, buildTestReviewGraph)
			}
			req := reviewRequest(t, session, run)
			reply := bus.NewMessage("review", "edit", "response", "review", cleanVerdict, req.ID)
			seedEditInbox(t, session, reply)

			d.checkInboxes()
			if got := countVerifySpec(t, session); got != 1 {
				t.Errorf("verify-spec sent %d time(s), want 1 — nothing in the run verifies this review", got)
			}
			if rows := lifecycleEvents(t, session, "plan-verify-graph-owned"); len(rows) != 0 {
				t.Errorf("plan-verify-graph-owned written for an unowned review: %q", rows)
			}
			rows := lifecycleEvents(t, session, "plan-verify-graph-unowned")
			if len(rows) != 1 || !strings.Contains(rows[0], run) || !strings.Contains(rows[0], reply.ID) || !strings.Contains(rows[0], tc.why) {
				t.Errorf("want one plan-verify-graph-unowned row naming run, review and %q: %q", tc.why, rows)
			}
		})
	}
}

// Negative control: the verdict gate is unchanged for an unowned review — a
// failing one in a run with no verify node sends plan nothing and writes
// plan-verify-withheld.
func TestCheckInboxes_FailingReviewInRunWithoutVerifyNodeWithheld(t *testing.T) {
	session, d := graphVerifySession(t)
	req := reviewRequest(t, session, seedVerifyRun(t, session, buildTestReviewGraph))
	reply := bus.NewMessage("review", "edit", "response", "review", failingVerdict, req.ID)
	seedEditInbox(t, session, reply)

	d.checkInboxes()
	if got := countVerifySpec(t, session); got != 0 {
		t.Errorf("verify-spec sent %d time(s) for a failing review, want 0", got)
	}
	if rows := lifecycleEvents(t, session, "plan-verify-withheld"); len(rows) != 1 || !strings.Contains(rows[0], reply.ID) {
		t.Errorf("want one plan-verify-withheld row naming the review: %q", rows)
	}
}

// MUX-251 Decision 5: a passing review with no active spec sends plan nothing
// and writes one plan-verify-skipped row naming it — three stories' reviews
// once returned here silently. Negative control: a failing one writes only
// plan-verify-withheld, since the verdict gate answers first.
func TestNotifyPlanOnReview_NoActiveSpecLogsSkipped(t *testing.T) {
	t.Run("passing", func(t *testing.T) {
		session, d := specLessSession(t)
		reply := bus.NewMessage("review", "edit", "response", "review", cleanVerdict, "")
		seedEditInbox(t, session, reply)
		d.checkInboxes()
		if got := countVerifySpec(t, session); got != 0 {
			t.Errorf("verify-spec sent %d time(s) with no active spec", got)
		}
		rows := lifecycleEvents(t, session, "plan-verify-skipped")
		if len(rows) != 1 || !strings.Contains(rows[0], "no active spec") || !strings.Contains(rows[0], reply.ID) {
			t.Errorf("want one plan-verify-skipped row naming the review and 'no active spec': %q", rows)
		}
	})
	t.Run("failing", func(t *testing.T) {
		session, d := specLessSession(t)
		seedEditInbox(t, session, bus.NewMessage("review", "edit", "response", "review", failingVerdict, ""))
		d.checkInboxes()
		if rows := lifecycleEvents(t, session, "plan-verify-skipped"); len(rows) != 0 {
			t.Errorf("a failing review wrote plan-verify-skipped: %q", rows)
		}
		if rows := lifecycleEvents(t, session, "plan-verify-withheld"); len(rows) != 1 {
			t.Errorf("want one plan-verify-withheld row: %q", rows)
		}
	})
}

// Negative controls: a hand-delegated review — its request unstamped, or a
// reply naming no request at all — fires exactly one verify-spec, as before;
// and one following a graph-owned review still fires, since the withheld fire
// left the movement marker unwritten. Ownership is the request's stamp, not
// whether some run exists: a run parked on a gate does not silence the review
// edit requested by hand.
func TestCheckInboxes_HandDelegatedReviewStillFires(t *testing.T) {
	t.Run("unstamped request", func(t *testing.T) {
		session, d := graphVerifySession(t)
		req := reviewRequest(t, session, "")
		seedEditInbox(t, session, bus.NewMessage("review", "edit", "response", "review", cleanVerdict, req.ID))
		d.checkInboxes()
		if got := countVerifySpec(t, session); got != 1 {
			t.Errorf("verify-spec sent %d time(s), want 1", got)
		}
		if rows := lifecycleEvents(t, session, "plan-verify-graph-unowned"); len(rows) != 0 {
			t.Errorf("an unstamped review wrote plan-verify-graph-unowned: %q", rows)
		}
	})
	t.Run("no reply-to", func(t *testing.T) {
		session, d := graphVerifySession(t)
		seedEditInbox(t, session, bus.NewMessage("review", "edit", "response", "review", cleanVerdict, ""))
		d.checkInboxes()
		if got := countVerifySpec(t, session); got != 1 {
			t.Errorf("verify-spec sent %d time(s), want 1", got)
		}
	})
	t.Run("after a graph-owned review", func(t *testing.T) {
		session, d := graphVerifySession(t)
		owned := reviewRequest(t, session, seedVerifyRun(t, session, verifyingGraph))
		seedEditInbox(t, session, bus.NewMessage("review", "edit", "response", "review", cleanVerdict, owned.ID))
		d.checkInboxes()
		if got := countVerifySpec(t, session); got != 0 {
			t.Fatalf("fixture: the graph-owned review fired %d", got)
		}
		hand := reviewRequest(t, session, "")
		seedEditInbox(t, session, bus.NewMessage("review", "edit", "response", "review", cleanVerdict+" (by hand)", hand.ID))
		d.checkInboxes()
		if got := countVerifySpec(t, session); got != 1 {
			t.Errorf("a hand review after a graph-owned one fired %d verify-spec, want 1", got)
		}
	})
}
