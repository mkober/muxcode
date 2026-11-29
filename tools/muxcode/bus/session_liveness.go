package bus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// renamedStateFile records, in a session's bus dir, the name its daemon last
// reported it renamed to. It is on disk rather than in the daemon so a daemon
// restarted while the session is renamed — a crash, an upgrade-daemons re-exec
// — neither alerts edit a second time for the same rename nor forgets to
// re-wake what queued once it is renamed back.
const renamedStateFile = "session-renamed"

// ReadRenamedState returns the name session was last reported renamed to, or
// "" when no rename is outstanding.
func ReadRenamedState(session string) string {
	data, err := os.ReadFile(filepath.Join(BusDir(session), renamedStateFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// WriteRenamedState records session as renamed to renamedTo; "" clears it.
func WriteRenamedState(session, renamedTo string) error {
	path := filepath.Join(BusDir(session), renamedStateFile)
	if renamedTo == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(path, []byte(renamedTo+"\n"), 0644)
}

// SessionLiveness is one answer to "is this session there?" — the question the
// monitor, every inbox listener, Notify, deliver and upgrade-daemons each asked
// in their own spelling, by bare name, before MUX-231. A session is named by
// tmux exactly (Present), or found by its recorded session id under another
// name after `tmux rename-session` (RenamedTo), or neither (Gone). A tmux that
// cannot be asked is none of these: positive absence only, so a tmux blip no
// longer ends the monitor.
type SessionLiveness struct {
	Present   bool
	RenamedTo string
	Gone      bool
}

// CheckSession asks tmux once (list-sessions) where session is. Renamed means
// the session id recorded in its bus dir's tmux.socket (MUX-184) is listed on
// that same server under a new name. With no id to go on — a record written
// before MUX-184, none at all, or one naming another server — the exact name
// is all there is, so a rename then reads as Gone, as every caller read it
// before MUX-231.
func CheckSession(session string) SessionLiveness {
	view, err := reaperTmuxView()
	if err != nil {
		return SessionLiveness{}
	}
	if view.names[session] {
		return SessionLiveness{Present: true}
	}
	if recorded, id, err := readTmuxRecord(BusDir(session)); err == nil && id != "" && samePath(recorded, view.socket) && view.ids[id] {
		return SessionLiveness{RenamedTo: view.idNames[id]}
	}
	return SessionLiveness{Gone: true}
}

// sessionNotGone is upgrade-daemons' orphan test: a renamed session's daemon is
// not an orphan, so it is cycled, never killed without relaunch.
func sessionNotGone(session string) bool {
	return !CheckSession(session).Gone
}

// RenameRemedy is the command that puts a renamed session back under the name
// its panes, bus directory and pane targets all still carry.
func RenameRemedy(session, renamedTo string) string {
	return fmt.Sprintf("tmux rename-session -t %s %s", tmuxExact(renamedTo), session)
}

// tmuxExact is a session name in tmux's exact-match target form. A bare name
// is also resolved by prefix, so a closed `mux` beside a live `muxcode` read as
// live (observed on tmux 3.8, MUX-231).
func tmuxExact(session string) string {
	return "=" + session
}
