package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// LaunchRecord is what the launcher knew about the agent it exec'd: its pid,
// which syscall.Exec keeps, and the session the launch resumes ("" for a
// fresh one). KillAgent's resume fallback reads it rather than the process's
// argv: ps splits argv on whitespace, so a --append-system-prompt quoting
// `claude --resume <uuid>` is indistinguishable from a real --resume
// (MUX-241).
type LaunchRecord struct {
	PID      int    `json:"pid"`
	ResumeID string `json:"resume_id,omitempty"`
}

func launchRecordPath(session, role string) string {
	return filepath.Join(BusDir(session), "launch", role+".json")
}

// WriteLaunchRecord replaces role's record, atomically.
func WriteLaunchRecord(session, role string, r LaunchRecord) error {
	path := launchRecordPath(session, role)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LaunchResumeID is the session pid's own launch resumed. ok is false unless
// role's record names pid itself — a missing or unreadable record, or one
// left by an earlier instance, proves nothing about pid.
func LaunchResumeID(session, role string, pid int) (id string, ok bool) {
	data, err := os.ReadFile(launchRecordPath(session, role))
	if err != nil {
		return "", false
	}
	var r LaunchRecord
	if json.Unmarshal(data, &r) != nil || r.PID != pid || pid <= 0 {
		return "", false
	}
	if r.ResumeID != "" && !ValidResumeSessionID(r.ResumeID) {
		return "", false
	}
	return r.ResumeID, true
}
