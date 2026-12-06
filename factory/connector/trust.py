"""Trust-root file reads for the connector (review M1 / m1): the same owner and mode standard as engine.load_config.

Every operator-trust input (grants_dir and each grant file, the delegation and review a grant names, the contract file,
experiment_runs_dir with EVENTS.jsonl / EVIDENCE-IDENTITY.json / WORLD-PROFILE.json, the episode ledger) is read by opening
with O_NOFOLLOW | O_NONBLOCK, then fstat on the DESCRIPTOR: a regular file, at most max_bytes, owned by the connector's uid, no
group- or world-writable bits; the bytes come from that same descriptor (no lstat-to-open window, a FIFO never blocks).
Directories: a real directory (not a symlink), owned by the connector's uid, not group/world writable.
"""
import json
import os
import stat

MAX_SMALL = 1 << 20


class Untrusted(LookupError):
    pass


def _owner_mode_problems(st, what):
    p = []
    if st.st_uid != os.getuid():
        p.append('%s is not owned by the connector uid' % what)
    if st.st_mode & 0o022:
        p.append('%s is group- or world-writable' % what)
    return p


def dir_problems(path, what='directory'):
    """[] when path is a trusted directory."""
    if not isinstance(path, str) or not os.path.isabs(path):
        return ['%s is not an absolute path' % what]
    try:
        st = os.lstat(path)
    except OSError as e:
        return ['%s unreadable (%s)' % (what, type(e).__name__)]
    if not stat.S_ISDIR(st.st_mode):
        return ['%s is not a directory (symlinks refused)' % what]
    return _owner_mode_problems(st, what)


def read_bytes(path, max_bytes=MAX_SMALL, what='file', owner=True):
    """(bytes, fstat result) of a trusted regular file; raises Untrusted."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | getattr(os, 'O_CLOEXEC', 0))
    except OSError as e:
        raise Untrusted('%s unreadable (%s)' % (what, type(e).__name__))
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise Untrusted('%s is not a regular file' % what)
        if st.st_size > max_bytes:
            raise Untrusted('%s exceeds %d bytes' % (what, max_bytes))
        p = _owner_mode_problems(st, what) if owner else []
        if p:
            raise Untrusted('; '.join(p))
        chunks, n = [], 0
        while True:
            b = os.read(fd, 1 << 16)
            if not b:
                break
            n += len(b)
            if n > max_bytes:
                raise Untrusted('%s exceeds %d bytes' % (what, max_bytes))
            chunks.append(b)
        return b''.join(chunks), st
    finally:
        os.close(fd)


def read_json(path, max_bytes=MAX_SMALL, what='file', owner=True):
    data, _ = read_bytes(path, max_bytes, what, owner)
    try:
        return json.loads(data.decode('utf-8'))
    except (ValueError, UnicodeDecodeError):
        raise Untrusted('%s is not JSON' % what)
