"""Run one command while holding an exclusive lock on a file, as flock(1) does (stdlib).

    python3 -I -B tools/odys-hold/lock_run.py <lock file> <command> [args...]

For hosts without flock(1) (macOS). The lock is flock(2), the same lock flock(1) takes, so the two forms exclude each
other. It waits for the lock, runs the command with the lock held by this process, and exits with the command's status
(128 + signal when a signal ended it). The lock file must exist: this tool never creates one.
Exit 64: usage, or the lock file cannot be opened.
"""
import fcntl
import os
import subprocess
import sys


def main(argv):
    if len(argv) < 2:
        print('usage: lock_run.py <lock file> <command> [args...]', file=sys.stderr)
        return 64
    try:
        fd = os.open(argv[0], os.O_RDONLY)
    except OSError as e:
        print('lock_run: cannot open the lock file %s: %s' % (argv[0], e), file=sys.stderr)
        return 64
    fcntl.flock(fd, fcntl.LOCK_EX)
    try:
        rc = subprocess.run(argv[1:], pass_fds=()).returncode       # the child does not inherit the lock descriptor
    except FileNotFoundError as e:
        print('lock_run: %s' % e, file=sys.stderr)
        return 127
    finally:
        os.close(fd)
    return rc if rc >= 0 else 128 - rc


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
