#!/usr/bin/env python3
"""Agent stand-in for integration scripts (MUX-262).

muxcode refuses to type into a pane whose foreground process is a shell, so a
bash stub or a ❯-prompt shell no longer passes for an agent. This stand-in is
the pane's foreground process instead; tmux reports it as python, never a shell.

  agent-standin.py run CMD [ARG...]
      Run CMD as a child in this process's group with the terminal inherited,
      and exit with its status. tmux names the group leader, so the pane reads
      as python while a bash stub does the work. CMD must not take the terminal
      for itself — an interactive shell would, so run a script, not `bash -i`.

  agent-standin.py echo [--log FILE] [--each CMD] [--prompt TEXT]
      Draw TEXT (default "❯ "), then for every line typed: append it to FILE,
      echo it, run `sh -c CMD` with the line in MUXCODE_STANDIN_LINE, and draw
      the prompt again. Stops at end of input.
"""

import os
import subprocess
import sys


def run(argv):
    if not argv:
        sys.exit("agent-standin.py run: no command")
    sys.exit(subprocess.call(argv))


def echo(argv):
    log, each, prompt = None, None, "❯ "
    while argv:
        flag = argv.pop(0)
        if flag in ("--log", "--each", "--prompt") and argv:
            value = argv.pop(0)
            if flag == "--log":
                log = value
            elif flag == "--each":
                each = value
            else:
                prompt = value
        else:
            sys.exit("agent-standin.py echo: unknown argument " + flag)
    sys.stdout.write(prompt)
    sys.stdout.flush()
    for line in sys.stdin:
        line = line.rstrip("\r\n")
        if log:
            with open(log, "a") as f:
                f.write(line + "\n")
        sys.stdout.write(line + "\n")
        sys.stdout.flush()
        if each:
            subprocess.call(["sh", "-c", each], env=dict(os.environ, MUXCODE_STANDIN_LINE=line))
        sys.stdout.write(prompt)
        sys.stdout.flush()


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ("run", "echo"):
        sys.exit(__doc__)
    {"run": run, "echo": echo}[sys.argv[1]](sys.argv[2:])


if __name__ == "__main__":
    main()
