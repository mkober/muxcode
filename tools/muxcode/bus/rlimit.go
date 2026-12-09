package bus

import "syscall"

// OpenFileLimitTarget is the soft open-file limit muxcode hands to the
// processes it starts. A tmux server holds several descriptors per pane and a
// muxcode session about 30 panes; 65536 leaves room for hundreds of sessions
// without the near-unbounded hard limits some hosts carry (1M+), which slow
// programs that sweep every descriptor up to the limit.
const OpenFileLimitTarget = 65536

// RaiseOpenFileLimit sets this process's soft RLIMIT_NOFILE to
// min(current, OpenFileLimitTarget) and returns the value set.
//
// The point is the children, not this process. A tmux server keeps the limit
// of whatever started it, and macOS shells default to 256 — a server started
// under that runs out of descriptors after a few sessions (MUX-254). Go raises
// its own soft limit to the hard limit at startup but restores the original
// for every child it execs, unless the program calls Setrlimit itself — so the
// call is made even when the current value already looks high. "current" is
// that runtime-raised value, never below the shell's original, and already
// clamped by the runtime to the hard limit and any kernel cap (macOS
// kern.maxfilesperproc) — so the value set is one the kernel has accepted.
func RaiseOpenFileLimit() (uint64, error) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0, err
	}
	if lim.Cur > OpenFileLimitTarget {
		lim.Cur = OpenFileLimitTarget
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0, err
	}
	return lim.Cur, nil
}
