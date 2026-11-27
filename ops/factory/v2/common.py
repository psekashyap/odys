"""Shared helpers for ODYS Factory V2 (stdlib only).

Canonical JSON, content hashing, UTC time, and a bounded read-only kubectl runner. Every V2 record is canonical JSON
(sorted keys, compact separators) so its sha256 is stable across hosts.
"""
import datetime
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


def write_once(path, obj, mode=0o444):
    """Write canonical-pretty JSON exactly once (never replaces)."""
    data = (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode()
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        os.write(fd, data)
    finally:
        os.close(fd)
    os.chmod(path, mode)
    return hashlib.sha256(data).hexdigest()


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
