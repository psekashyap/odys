"""Shared helpers for ODYS Factory V2 (stdlib only).

Canonical JSON, content hashing, UTC time, and a bounded read-only kubectl runner. Every V2 record is canonical JSON
(sorted keys, compact separators) so its sha256 is stable across hosts.
"""
import datetime
import errno
import hashlib
import json
import os
import re
import subprocess

SCHEMA_PREFIX = 'odys.factory.v2'
ID_RE = re.compile(r'^[a-z0-9][a-z0-9._-]{0,94}$')


def schema(name, version=1):
    return '%s.%s.v%d' % (SCHEMA_PREFIX, name, version)


def canonical(obj):
    return json.dumps(obj, sort_keys=True, separators=(',', ':'), ensure_ascii=True).encode()


def sha256_obj(obj):
    return hashlib.sha256(canonical(obj)).hexdigest()


def unfilled(x, path='GO'):
    """Paths of draft placeholders ('<...>' strings) left in a record (moved from ops/factory/release)."""
    if isinstance(x, dict):
        return [p for k, v in x.items() for p in unfilled(v, '%s.%s' % (path, k))]
    if isinstance(x, list):
        return [p for i, v in enumerate(x) for p in unfilled(v, '%s[%d]' % (path, i))]
    return [path] if isinstance(x, str) and x.lstrip().startswith('<') else []


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def read_json(path):
    with open(path) as f:
        return json.load(f)


def read_text(path):
    with open(path, encoding='utf-8', errors='replace') as f:
        return f.read()


def utcnow():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def stamp(record, key='content_sha256'):
    """Return a copy of record with key = sha256 of the record without that key."""
    r = {k: v for k, v in record.items() if k != key}
    r[key] = sha256_obj(r)
    return r


def verify_stamp(record, key='content_sha256'):
    return record.get(key) == sha256_obj({k: v for k, v in record.items() if k != key})


class IncompleteWrite(OSError):
    """A record could not be persisted completely. Nothing exists at the final path."""


class AtomicPublishUnavailable(IncompleteWrite):
    """The filesystem cannot publish a complete record atomically and exclusively (no hard links, or a directory that
    cannot be flushed). Nothing exists at the final path: the write is refused, not degraded."""


class NotDurable(OSError):
    """The record IS complete at its final path, but its directory entry could not be flushed to storage: after a power
    loss the record may be absent (never partial). The caller must not treat the write as durable.

    It is not a FileExistsError and not an IncompleteWrite, so no caller mistakes it for "already there" or "nothing
    written". Writing the same path again is refused with FileExistsError, as for any existing record: the writer never
    replaces, repairs or re-flushes a record. `record_path` and `record_sha256` name what is on disk, for the caller or
    an operator to verify and decide."""
    record_path = None
    record_sha256 = None


def write_all(fd, data):
    """Write every byte of data to fd. os.write may write fewer bytes than asked (a full disk, a signal, a pipe): the
    remainder is written, and a write that makes no progress is an error, never a silently short file."""
    view = memoryview(data)
    while view:
        n = os.write(fd, view)
        if n <= 0:
            raise IncompleteWrite(errno.EIO, 'write made no progress with %d byte(s) left' % len(view))
        view = view[n:]


def _sync_directory(directory):
    dfd = os.open(directory, os.O_RDONLY | getattr(os, 'O_DIRECTORY', 0))
    try:
        os.fsync(dfd)
    finally:
        os.close(dfd)


def write_bytes_once(path, data, mode=0o444):
    """Persist data at path exactly once and return the sha256 of the stored bytes.

    Steps, in this order:
      1. the bytes go to a temporary file beside the destination (exclusive, 0600), are written completely, flushed
         (fsync), given their final mode and read back; a difference is an error;
      2. the directory is flushed. A directory that cannot be flushed cannot make a record durable: refused here, before
         anything has the final name;
      3. the final name appears by a hard link of the complete temporary file. link(2) is atomic and exclusive;
      4. the directory is flushed again, and the temporary name is removed.

    What follows from the steps, and is tested (tests/test_v2_record_integrity.py):
    - a reader of the final path sees no file or the complete record, never a part of one, also while other processes
      write, and also when the writer is killed at any point;
    - an existing record, file or symbolic link is never replaced: FileExistsError. Of several concurrent writers of
      one path exactly one succeeds;
    - any failure before step 3 (a short write that cannot be completed, a full disk, an I/O error, a signal, a missing
      permission) leaves nothing at the final path;
    - a filesystem without hard links, or whose directories cannot be flushed, is refused (AtomicPublishUnavailable) with
      nothing at the final path. There is no weaker fallback;
    - a failure of step 4 raises NotDurable: the record is complete and visible, but not known to survive a power loss.

    What is not claimed: that the storage device honours fsync, or that the bytes read back in step 1 came from the
    device rather than from the page cache. A writer that is killed leaves its hidden temporary file
    `.<name>.<pid>.<random>.tmp` behind; it is never read as a record and can be deleted."""
    directory = os.path.dirname(os.path.abspath(path))
    if os.path.lexists(path):
        raise FileExistsError(errno.EEXIST, 'sealed records are written once', path)
    tmp = os.path.join(directory, '.%s.%d.%s.tmp' % (os.path.basename(path), os.getpid(), os.urandom(4).hex()))
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    try:
        try:
            write_all(fd, data)
            os.fsync(fd)
            os.fchmod(fd, mode)
        finally:
            os.close(fd)
        stored = sha256_file(tmp)
        if stored != hashlib.sha256(data).hexdigest() or os.path.getsize(tmp) != len(data):
            raise IncompleteWrite(errno.EIO, 'the stored bytes of %s are not the bytes written' % path)
        try:
            _sync_directory(directory)
        except OSError as e:
            raise AtomicPublishUnavailable(e.errno or errno.EIO, 'the directory of %s cannot be flushed to storage (%s): a record '
                                           'written here could not be made durable, so it is not written' % (path, e.strerror or e))
        try:
            os.link(tmp, path)                 # atomic and exclusive: FileExistsError when the record already exists
        except FileExistsError:
            raise
        except OSError as e:
            if e.errno in _NO_HARD_LINKS:
                raise AtomicPublishUnavailable(e.errno, 'the filesystem of %s has no hard links (%s): a complete record cannot be '
                                               'published atomically there, so it is not written' % (path, e.strerror or e))
            raise
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass
    try:                                       # reached only when the record was published
        _sync_directory(directory)
    except OSError as e:
        err = NotDurable(e.errno or errno.EIO, 'the record %s is complete, but its directory entry could not be flushed (%s)'
                         % (path, e.strerror or e))
        err.record_path, err.record_sha256 = path, stored
        raise err
    return stored


# What link(2) answers where hard links do not exist (FAT, some network and container mounts) or are not permitted.
_NO_HARD_LINKS = (errno.EPERM, errno.ENOTSUP, errno.EOPNOTSUPP, errno.ENOSYS, errno.EMLINK)


def write_once(path, obj, mode=0o444):
    """Write canonical-pretty JSON exactly once (never replaces). The hash returned is that of the stored file."""
    return write_bytes_once(path, (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode(), mode)


# Read-only kubectl verbs. Anything else is refused: V2 discovery/admission never writes to a cluster.
READ_VERBS = ('get', 'version', 'api-resources', 'api-versions', 'auth', 'cluster-info', 'top')


class KubectlError(RuntimeError):
    pass


class Kubectl:
    """Bounded, read-only kubectl runner. `context` is always explicit (never the ambient current-context)."""

    def __init__(self, context, kubectl='kubectl', timeout_s=30, max_bytes=64 << 20, kubeconfig=None):
        if not context:
            raise ValueError('an explicit kube context is required')
        self.context, self.kubectl, self.timeout_s, self.max_bytes = context, kubectl, timeout_s, max_bytes
        self.kubeconfig = kubeconfig

    def run(self, *args):
        if not args or args[0] not in READ_VERBS:
            raise KubectlError('refused: %r is not a read-only kubectl verb' % (args[:1],))
        if args[0] == 'auth' and (len(args) < 2 or args[1] != 'can-i'):
            raise KubectlError('refused: only `auth can-i` is allowed')
        cmd = [self.kubectl, '--context', self.context]
        if self.kubeconfig:
            cmd += ['--kubeconfig', self.kubeconfig]
        cmd += list(args)
        try:
            p = subprocess.run(cmd, capture_output=True, timeout=self.timeout_s)
        except (OSError, subprocess.TimeoutExpired) as e:
            raise KubectlError('%s: %s' % (' '.join(args[:3]), e))
        if len(p.stdout) > self.max_bytes:
            raise KubectlError('%s: output exceeds %d bytes' % (' '.join(args[:3]), self.max_bytes))
        if p.returncode != 0:
            raise KubectlError('%s: rc %d: %s' % (' '.join(args[:3]), p.returncode, p.stderr.decode(errors='replace')[:400]))
        return p.stdout.decode()

    def json(self, *args):
        return json.loads(self.run(*args))


def parse_quantity(q):
    """Kubernetes resource quantity -> float (cores for cpu-like, bytes for memory-like). None stays None."""
    if q is None:
        return None
    s = str(q).strip()
    if not s:
        return None
    suffixes = [('Ki', 1 << 10), ('Mi', 1 << 20), ('Gi', 1 << 30), ('Ti', 1 << 40), ('Pi', 1 << 50), ('Ei', 1 << 60),
                ('n', 1e-9), ('u', 1e-6), ('m', 1e-3), ('k', 1e3), ('K', 1e3), ('M', 1e6), ('G', 1e9), ('T', 1e12),
                ('P', 1e15), ('E', 1e18)]
    for suf, mul in suffixes:
        if s.endswith(suf) and s[:-len(suf)].replace('.', '', 1).lstrip('+-').isdigit():
            return float(s[:-len(suf)]) * mul
    return float(s)
