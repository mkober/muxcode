package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The two ceilings that make tmux refuse new panes (MUX-254). Each fails
// pane creation with its own text in tmux's stderr, and nothing else names
// it: the server's open-file limit, inherited from whatever started it
// (launchd's 256 on macOS), and the machine's pty ceiling
// (kern.tty.ptmx_max, 511 on the Mac where it was found).
const (
	TmuxCeilingFiles = "tmux server's open-file limit"
	TmuxCeilingPTY   = "machine's pty ceiling"
)

// Episode levels, in rank order: a threshold crossing warns before any pane
// fails; a failed pane creation is exhaustion.
const (
	TmuxLevelWarning   = "warning"
	TmuxLevelExhausted = "exhausted"
)

// tmuxEpisodeQuietSecs ends an episode the load reading cannot close — a pty
// ceiling, or an unreadable server — once no failure has renewed it for this
// long.
const tmuxEpisodeQuietSecs int64 = 600

// tmuxProbeTimeout bounds every call the load reading makes: a server at a
// very low limit can wedge, alive and answering no client (MUX-254 Phase 1),
// and the daemon's check must not hang on it.
const tmuxProbeTimeout = 3 * time.Second

// ClassifyTmuxExhaustion names the ceiling a failed tmux command hit, read
// from tmux's own stderr, or "" for any other failure. Only a *TmuxError is
// read: "Too many open files" from muxcode's own file work is not tmux's.
func ClassifyTmuxExhaustion(err error) string {
	var te *TmuxError
	if !errors.As(err, &te) {
		return ""
	}
	switch {
	case strings.Contains(te.Stderr, "Too many open files"):
		return TmuxCeilingFiles
	case strings.Contains(te.Stderr, "Device not configured"):
		return TmuxCeilingPTY
	}
	return ""
}

// NoteTmuxFailure is called with a pane-creating tmux command's error. An
// exhaustion failure (ClassifyTmuxExhaustion) opens or renews the session's
// episode — one row and one alert to edit per episode (ReportTmuxExhaustion)
// — and comes back naming the ceiling; any other error is returned as is.
func NoteTmuxFailure(session string, err error) error {
	ceiling := ClassifyTmuxExhaustion(err)
	if ceiling == "" {
		return err
	}
	ReportTmuxExhaustion(session, ceiling, TmuxLevelExhausted, err.Error(), time.Now().Unix())
	return fmt.Errorf("%s reached — %w", ceiling, err)
}

// TmuxLoad is the tmux server's open descriptors against its soft limit.
type TmuxLoad struct {
	PID   int `json:"pid"`
	Files int `json:"open_files"`
	Limit int `json:"limit"`
}

// Pct is Files as a whole percentage of Limit, 0 when the limit is unknown.
func (l TmuxLoad) Pct() int {
	if l.Limit <= 0 {
		return 0
	}
	return l.Files * 100 / l.Limit
}

func (l TmuxLoad) String() string {
	return fmt.Sprintf("tmux server pid %d holds %d of %d open files (%d%%)", l.PID, l.Files, l.Limit, l.Pct())
}

// TmuxFilesWarnPct is the share of the server's open-file limit at which the
// daemon warns, before any pane fails. MUXCODE_TMUX_FILES_WARN_PCT, 1-100,
// default 85, from the environment, else the shell config files — so diagnose
// and session status run by hand agree with the daemon the launcher started.
func TmuxFilesWarnPct() int {
	v := os.Getenv("MUXCODE_TMUX_FILES_WARN_PCT")
	if v == "" {
		v = GetShellConfig("")["MUXCODE_TMUX_FILES_WARN_PCT"]
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
		return n
	}
	return 85
}

// readTmuxLoadFn is the load reading; tests replace it.
var readTmuxLoadFn = ReadTmuxLoad

// ReadTmuxLoad reads the tmux server's open descriptors and its soft
// open-file limit, or says why it cannot (MUX-254 Phase 1). The pid comes
// from tmux; the count from /proc/<pid>/fd, else lsof; the limit from
// /proc/<pid>/limits, else a run-shell child, which inherits the server's
// limit. The limit is cached per pid: a server's limit does not change, and
// run-shell itself fails at exhaustion.
func ReadTmuxLoad() (TmuxLoad, error) {
	out, err := tmuxProbe("tmux", "display-message", "-p", "#{pid}")
	if err != nil {
		return TmuxLoad{}, fmt.Errorf("server pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || pid <= 0 {
		return TmuxLoad{}, fmt.Errorf("server pid %q", strings.TrimSpace(out))
	}
	load := TmuxLoad{PID: pid}
	if load.Files, err = tmuxServerFiles(pid); err != nil {
		return load, fmt.Errorf("open files of pid %d: %w", pid, err)
	}
	if load.Limit, err = tmuxServerLimit(pid); err != nil {
		return load, fmt.Errorf("open-file limit of pid %d: %w", pid, err)
	}
	return load, nil
}

// tmuxProbe runs one bounded command for the load reading.
var tmuxProbe = func(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s %s: no answer in %s", name, args[0], tmuxProbeTimeout)
	}
	return string(out), err
}

func tmuxServerFiles(pid int) (int, error) {
	if entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err == nil {
		return len(entries), nil
	}
	out, err := tmuxProbe("lsof", "-p", strconv.Itoa(pid), "-F", "f")
	if err != nil {
		return 0, fmt.Errorf("lsof: %w", err)
	}
	return countLsofDescriptors(out), nil
}

// countLsofDescriptors counts lsof -F f's numbered descriptors ("f12"),
// leaving out cwd, txt and the other non-descriptor rows.
func countLsofDescriptors(out string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if len(line) > 1 && line[0] == 'f' {
			if _, err := strconv.Atoi(line[1:]); err == nil {
				n++
			}
		}
	}
	return n
}

var (
	tmuxLimitMu    sync.Mutex
	tmuxLimitByPID = map[int]int{}
)

func tmuxServerLimit(pid int) (int, error) {
	tmuxLimitMu.Lock()
	defer tmuxLimitMu.Unlock()
	if n, ok := tmuxLimitByPID[pid]; ok {
		return n, nil
	}
	n, err := readTmuxServerLimit(pid)
	if err != nil {
		return 0, err
	}
	tmuxLimitByPID[pid] = n
	return n, nil
}

func readTmuxServerLimit(pid int) (int, error) {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/limits", pid)); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if rest, ok := strings.CutPrefix(line, "Max open files"); ok {
					if f := strings.Fields(rest); len(f) > 0 {
						return parseLimit(f[0])
					}
				}
			}
		}
	}
	f, err := os.CreateTemp("", "muxcode-tmux-limit-")
	if err != nil {
		return 0, err
	}
	path := f.Name()
	f.Close()
	defer os.Remove(path)
	if _, err := tmuxProbe("tmux", "run-shell", "ulimit -n > '"+path+"'"); err != nil {
		return 0, fmt.Errorf("run-shell: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return parseLimit(strings.TrimSpace(string(data)))
}

func parseLimit(s string) (int, error) {
	if s == "unlimited" {
		return 0, fmt.Errorf("unlimited")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("limit %q", s)
	}
	return n, nil
}

// TmuxEpisode is one ceiling's open exhaustion episode. A session keeps one
// per ceiling in tmux-exhaustion.json in its bus dir — a consumer-visible
// file, keyed by ceiling, read by diagnose and session status — shared by the
// daemon's check and any process whose tmux call failed: one row and one
// alert per episode, one more only when it escalates from a warning to
// exhaustion. The ceilings are independent: a descriptor warning never
// touches a pty episode.
type TmuxEpisode struct {
	Ceiling string `json:"ceiling"`
	Level   string `json:"level"`
	Since   int64  `json:"since"`
	Last    int64  `json:"last"`
	Detail  string `json:"detail"`
	Alerted bool   `json:"alerted"` // edit's alert for this episode was delivered
}

func tmuxEpisodePath(session string) string {
	return filepath.Join(BusDir(session), "tmux-exhaustion.json")
}

// ReadTmuxEpisodes returns the session's open episodes, ordered by ceiling.
func ReadTmuxEpisodes(session string) []TmuxEpisode {
	eps := readTmuxEpisodeMap(session)
	out := make([]TmuxEpisode, 0, len(eps))
	for _, ep := range eps {
		out = append(out, *ep)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ceiling < out[j].Ceiling })
	return out
}

func readTmuxEpisodeMap(session string) map[string]*TmuxEpisode {
	eps := map[string]*TmuxEpisode{}
	if data, err := os.ReadFile(tmuxEpisodePath(session)); err == nil {
		_ = json.Unmarshal(data, &eps)
	}
	return eps
}

// updateTmuxEpisodes is the one transition on a session's episodes: under an
// exclusive lock on tmux-exhaustion.lock it rereads them, lets fn change the
// map, and writes the result, removing the file when none is left. Every
// open, escalation, renewal and ending goes through it, so two processes
// never both read "no episode" and both alert, and a stale reading never
// overwrites or ends a newer episode (MUX-254 review). The caller emits rows
// and alerts after it returns, on what fn decided under the lock.
func updateTmuxEpisodes(session string, fn func(eps map[string]*TmuxEpisode)) error {
	if err := os.MkdirAll(BusDir(session), 0o755); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(BusDir(session), "tmux-exhaustion.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	eps := readTmuxEpisodeMap(session)
	fn(eps)
	if len(eps) == 0 {
		if err := os.Remove(tmuxEpisodePath(session)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return atomicWriteJSON(tmuxEpisodePath(session), eps)
}

func tmuxLevelRank(level string) int {
	if level == TmuxLevelExhausted {
		return 2
	}
	return 1
}

// ReportTmuxExhaustion opens, escalates or renews the ceiling's episode and
// reports whether it opened or escalated one. Opening or escalating writes
// one lifecycle row (tmux-exhausted or tmux-files-warning) and sends edit one
// event naming the remedies; a renewal — any report at or below the
// episode's level — advances its Last, and retries the alert only if the
// episode's was never delivered (an inbox at its cap). The send runs under
// the episode lock and its outcome is stored with the episode, so an alert
// is delivered at most once per episode and is not lost to a full inbox; a
// failed first send writes a tmux-alert-undelivered row.
func ReportTmuxExhaustion(session, ceiling, level, detail string, now int64) bool {
	opened, undelivered := false, error(nil)
	err := updateTmuxEpisodes(session, func(eps map[string]*TmuxEpisode) {
		ep := eps[ceiling]
		if ep != nil && tmuxLevelRank(ep.Level) >= tmuxLevelRank(level) {
			ep.Last = max(ep.Last, now)
			if !ep.Alerted {
				ep.Alerted = sendTmuxAlert(session, ep) == nil
			}
			return
		}
		since := now
		if ep != nil {
			since = ep.Since
		}
		ep = &TmuxEpisode{Ceiling: ceiling, Level: level, Since: since, Last: now, Detail: detail}
		undelivered = sendTmuxAlert(session, ep)
		ep.Alerted = undelivered == nil
		eps[ceiling] = ep
		opened = true
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: tmux exhaustion episode not recorded: %v\n", err)
	}
	if !opened {
		return false
	}
	event := "tmux-files-warning"
	if level == TmuxLevelExhausted {
		event = "tmux-exhausted"
	}
	LogLifecycle(session, "warn", "tmux", event, fmt.Sprintf("%s: %s", ceiling, detail))
	if undelivered != nil {
		LogLifecycle(session, "warn", "tmux", "tmux-alert-undelivered",
			fmt.Sprintf("%s alert to edit not delivered (%v); retried on the episode's next report", ceiling, undelivered))
	}
	return true
}

// sendTmuxAlert sends edit the episode's alert naming the remedies.
func sendTmuxAlert(session string, ep *TmuxEpisode) error {
	lead := "near the " + ep.Ceiling
	if ep.Level == TmuxLevelExhausted {
		lead = ep.Ceiling + " reached — new panes, windows and workers fail"
	}
	payload := fmt.Sprintf("tmux %s: %s. Remedies: %s", lead, ep.Detail, TmuxCeilingRemedies(ep.Ceiling))
	return Send(session, NewMessage("daemon", "edit", "event", "tmux-exhaustion", payload, ""))
}

// TmuxCeilingRemedies names both ways out of a ceiling: use fewer panes, or
// raise it.
func TmuxCeilingRemedies(ceiling string) string {
	if ceiling == TmuxCeilingPTY {
		return "close muxcode sessions or terminals you no longer need; or raise the ceiling — macOS: sudo sysctl -w kern.tty.ptmx_max=999 (Linux: /proc/sys/kernel/pty/max)"
	}
	return "close muxcode sessions you no longer need (each holds about 30 panes); or raise the limit and restart the tmux server — macOS: sudo launchctl limit maxfiles 65536 unlimited, then tmux kill-server and relaunch (Linux: raise nofile before starting tmux)"
}

// TmuxLoadWatch is the daemon's periodic check of the tmux server's load. At
// or past TmuxFilesWarnPct it opens or renews an open-file warning; below
// it, the open-file episode ends (tmux-load-recovered) unless a failure
// renewed it since the reading. The pty ceiling's episode, and the open-file
// one while the load is unreadable, end only after tmuxEpisodeQuietSecs
// without a new failure: the reading cannot see them recover. An unreadable
// load is logged once until it reads again (tmux-load-unreadable).
type TmuxLoadWatch struct {
	saidUnreadable bool
}

// Check runs one pass; now must be taken before it, so a renewal made after
// the reading (Last >= now) is never ended on it.
func (w *TmuxLoadWatch) Check(session string, now int64) {
	load, err := readTmuxLoadFn()
	readable := err == nil
	if !readable && !w.saidUnreadable {
		LogLifecycle(session, "info", "daemon", "tmux-load-unreadable",
			fmt.Sprintf("cannot tell how near the tmux server is to its open-file limit: %v — exhaustion is still caught when a pane fails", err))
	}
	w.saidUnreadable = !readable
	if readable && load.Pct() >= TmuxFilesWarnPct() {
		ReportTmuxExhaustion(session, TmuxCeilingFiles, TmuxLevelWarning, load.String(), now)
	}
	endTmuxEpisodes(session, func(ep *TmuxEpisode) string {
		if ep.Ceiling == TmuxCeilingFiles && readable {
			if load.Pct() < TmuxFilesWarnPct() && ep.Last < now {
				return load.String()
			}
			return ""
		}
		if now-ep.Last >= tmuxEpisodeQuietSecs {
			return fmt.Sprintf("no new failure for %ds", tmuxEpisodeQuietSecs)
		}
		return ""
	})
}

// endTmuxEpisodes ends, under the episode lock, every episode for which why
// returns a reason, and logs a tmux-load-recovered row for each.
func endTmuxEpisodes(session string, why func(ep *TmuxEpisode) string) {
	var ended []string
	_ = updateTmuxEpisodes(session, func(eps map[string]*TmuxEpisode) {
		for ceiling, ep := range eps {
			if reason := why(ep); reason != "" {
				ended = append(ended, fmt.Sprintf("%s episode (%s, since %s) ended: %s",
					ep.Ceiling, ep.Level, time.Unix(ep.Since, 0).Format("15:04:05"), reason))
				delete(eps, ceiling)
			}
		}
	})
	for _, detail := range ended {
		LogLifecycle(session, "info", "daemon", "tmux-load-recovered", detail)
	}
}

// FormatTmuxServerStatus is the tmux server's load and any open episode, for
// session status and diagnose.
func FormatTmuxServerStatus(session string) string {
	var b strings.Builder
	if load, err := readTmuxLoadFn(); err != nil {
		fmt.Fprintf(&b, "tmux server: load unreadable (%v)\n", err)
	} else {
		fmt.Fprintf(&b, "tmux server: pid %d, %d of %d open files (%d%%, warns at %d%%)\n",
			load.PID, load.Files, load.Limit, load.Pct(), TmuxFilesWarnPct())
		if load.Pct() >= TmuxFilesWarnPct() {
			fmt.Fprintf(&b, "tmux warning: near the %s — %s\n", TmuxCeilingFiles, TmuxCeilingRemedies(TmuxCeilingFiles))
		}
	}
	for _, ep := range ReadTmuxEpisodes(session) {
		fmt.Fprintf(&b, "tmux %s: %s since %s — %s\n", ep.Level, ep.Ceiling,
			time.Unix(ep.Since, 0).Format("15:04:05"), TmuxCeilingRemedies(ep.Ceiling))
	}
	return b.String()
}
