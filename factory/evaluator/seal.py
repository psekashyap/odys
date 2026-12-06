"""Stage seal verification (custody SHA256SUMS), independently of the Go custody package.

A sealed stage directory holds a canonical SHA256SUMS ("<64 lower hex>  <relative path>\\n", sorted bytewise, unique, trailing
newline); its own sha256 is the stage's seal pin (the ledger STAGE_SEALED manifest_sha256 / <stage>.SEAL.sha256 / the I9 stage
seal sum). verify_structure() checks the manifest form, the pin, that every listed path exists as a regular file (no symlink) and
that no file exists that is not listed. SealedReader then verifies the CONTENT of every byte the evaluator consumes against the
manifest at read time (a file read is hashed from the same bytes that are parsed: no check-then-use gap). full=True hashes every
listed file as well.
"""
import hashlib
import os
import re
import stat

MANIFEST = 'SHA256SUMS'
_LINE = re.compile(r'^([0-9a-f]{64})  (.+)$')


class SealError(Exception):
    pass


def _valid_rel(p):
    if p.startswith('/') or p != os.path.normpath(p) or p in ('.', '..') or p.startswith('../') or '\\' in p or '\x00' in p:
        return False
    return all(part not in ('', '.', '..') for part in p.split('/'))


def parse_manifest(raw):
    if not raw or not raw.endswith(b'\n'):
        raise SealError('SHA256SUMS is empty or lacks a trailing newline')
    try:
        text = raw.decode('utf-8')
    except UnicodeDecodeError:
        raise SealError('SHA256SUMS is not UTF-8')
    entries = {}
    paths = []
    for i, line in enumerate(text[:-1].split('\n')):
        m = _LINE.match(line)
        if not m:
            raise SealError('SHA256SUMS line %d is not "<sha256>  <path>"' % (i + 1))
        digest, path = m.groups()
        if not _valid_rel(path):
            raise SealError('SHA256SUMS line %d: path %r is not a clean relative path' % (i + 1, path))
        if path in entries:
            raise SealError('SHA256SUMS: duplicate path %r' % path)
        entries[path] = digest
        paths.append(path)
    if [p.encode() for p in paths] != sorted(p.encode() for p in paths):
        raise SealError('SHA256SUMS is not in canonical (bytewise sorted) order')
    return entries


def sha256_bytes(b):
    return hashlib.sha256(b).hexdigest()


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for chunk in iter(lambda: f.read(1 << 20), b''):
            h.update(chunk)
    return h.hexdigest()


def verify_structure(stage_dir, pin=None, full=False):
    """{'ok', 'manifest_sha256', 'files', 'problems'}; never raises for evidence problems."""
    out = {'ok': False, 'manifest_sha256': None, 'files': 0, 'problems': []}
    mpath = os.path.join(stage_dir, MANIFEST)
    try:
        st = os.lstat(mpath)
        if not stat.S_ISREG(st.st_mode):
            raise SealError('SHA256SUMS is not a regular file')
        with open(mpath, 'rb') as f:
            raw = f.read()
        entries = parse_manifest(raw)
    except (OSError, SealError) as e:
        out['problems'].append('SEAL_MANIFEST: %s' % e)
        return out
    out['manifest_sha256'] = sha256_bytes(raw)
    out['files'] = len(entries)
    out['entries'] = entries
    if pin is not None and out['manifest_sha256'] != pin:
        out['problems'].append('SEAL_PIN: SHA256SUMS sha256 %s, pinned %s' % (out['manifest_sha256'], pin))
    present = set()
    for root, dirs, files in os.walk(stage_dir):
        for name in dirs + files:
            full_path = os.path.join(root, name)
            rel = os.path.relpath(full_path, stage_dir)
            st = os.lstat(full_path)
            if stat.S_ISLNK(st.st_mode):
                out['problems'].append('SEAL_SYMLINK: %s' % rel)
            elif stat.S_ISREG(st.st_mode) and rel != MANIFEST:
                present.add(rel)
    for rel in sorted(present - set(entries)):
        out['problems'].append('SEAL_UNLISTED: %s' % rel)
    for rel in sorted(set(entries) - present):
        out['problems'].append('SEAL_MISSING_FILE: %s' % rel)
    if full:
        for rel in sorted(set(entries) & present):
            if sha256_file(os.path.join(stage_dir, rel)) != entries[rel]:
                out['problems'].append('SEAL_CONTENT: %s' % rel)
    out['ok'] = not out['problems']
    return out


class SealedReader(object):
    """read(path) -> bytes for files inside the stage, verified against the manifest; records every file consumed."""

    def __init__(self, stage_dir, entries):
        self.stage = os.path.realpath(stage_dir)
        self.entries = entries
        self.used = {}
        self.violations = []

    def __call__(self, path):
        real = os.path.realpath(path)
        rel = os.path.relpath(real, self.stage)
        with open(real, 'rb') as f:   # OSError (absent file) propagates: the evidence is missing, the caller judges it
            raw = f.read()
        digest = sha256_bytes(raw)
        if rel.startswith('..') or rel not in self.entries:
            self.violations.append('SEAL_UNSEALED_INPUT: %s' % path)
        elif self.entries[rel] != digest:
            self.violations.append('SEAL_CONTENT: %s sha256 %s, sealed %s' % (rel, digest, self.entries[rel]))
        self.used[rel] = digest
        return raw
