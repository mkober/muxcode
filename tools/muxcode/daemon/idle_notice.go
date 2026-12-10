package daemon

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// pendingNotice is the idle rescue's durable record of one no-answer notice:
// the message itself, under the stable ID it is sent with, and what its
// rescue row and console entry need. It is written before the first send and
// removed once the task's timeout is written (finishIdleRescue).
type pendingNotice struct {
	IdleSecs int64       `json:"idle_secs"`
	Pane     string      `json:"pane"`
	Notice   bus.Message `json:"notice"`
}

// idleNoticeDir holds one pendingNotice per task, named by task ID. It sits
// beside tasks/, not in it: every file there is read as a task.
func idleNoticeDir(session string) string {
	return filepath.Join(bus.BusDir(session), "idle-notices")
}

// writePendingNotice records p for task id, atomically.
func writePendingNotice(session, id string, p pendingNotice) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	dir := idleNoticeDir(session)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), filepath.Join(dir, id))
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
	}
	return werr
}

// readPendingNotice reads task id's record.
func readPendingNotice(session, id string) (pendingNotice, error) {
	var p pendingNotice
	data, err := os.ReadFile(filepath.Join(idleNoticeDir(session), id))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(data, &p)
}

// pendingNoticeIDs lists the tasks holding a record, read once per sweep. A
// directory that cannot be read is an error, never "none pending".
func pendingNoticeIDs(session string) (map[string]bool, error) {
	entries, err := os.ReadDir(idleNoticeDir(session))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			ids[e.Name()] = true
		}
	}
	return ids, nil
}

// clearIdleNotice drops task id's record; one left behind is pruned once the
// task provably left flight (pruneIdleTasks).
func clearIdleNotice(session, id string) {
	_ = os.Remove(filepath.Join(idleNoticeDir(session), id))
}

// noticeAccepted reports whether the bus accepted m: it has a delivery
// status, a row in its recipient's inbox, or a log row. Any one is proof; the
// send writes the inbox first, so a send that failed after it still counts.
//
// The inbox is read under its lock with stranded `.consuming` claims restored
// (bus.MessageQueued): a reader that died mid-read leaves the notice there,
// invisible to a peek, and resending its stable ID would wake the requester
// twice. Any read that fails is an error — "unknown", never "absent".
func noticeAccepted(session string, m bus.Message) (bool, error) {
	_, err := bus.ReadDeliveryStatus(session, m.ID)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if queued, err := bus.MessageQueued(session, m.To, m.ID); err != nil || queued {
		return queued, err
	}
	_, logged, err := bus.LookupMessageByID(session, m.ID)
	return logged, err
}

// idleTaskSettled reports whether task id provably left flight: its file is
// gone, or reads a status other than in-flight. An unreadable file proves
// nothing.
func idleTaskSettled(session, id string) bool {
	t, err := bus.ReadTask(session, id)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && t.Status != bus.TaskInFlight
}
