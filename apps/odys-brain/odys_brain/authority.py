"""Earned model authority, as the Brain sees it: one level per stream and model version, nothing else.

The file is MODEL-AUTHORITY.json (contracts odys.model-authority.v1). Two copies exist:
  committed default  apps/odys-models/MODEL-AUTHORITY.json, beside the model manifest: every stream of the current bundle at
                     ADVISE;
  runtime            <work root>/MODEL-AUTHORITY.json, written only by the evaluator after a campaign's scorecards exist.
A campaign reads it ONCE, at its start: pin() copies the runtime file (else the committed default) into the campaign's own
directory, written once and read-only, and every decision of the campaign loads that pinned copy. A later evaluator write
reaches only the next campaign, so the authority never changes mid-campaign and an episode's own scorecard can never affect
its own decision.

pin() takes the runtime file only with the evaluator's provenance: its sha256 must be the authority_after_sha256 of the last
entry of <work root>/MODEL-AUTHORITY-CHANGES.jsonl (the evaluator appends that entry before it replaces the levels file).
With neither file the committed default is pinned. A hand-written or edited file, a file without its entry or an entry
without its file, a symlink, a torn or unstamped last entry: refused, and the run path then runs every stream SHADOW for
the campaign (shadow()), never the more permissive default. That one field is all pin() reads from the log.

The loader projects the file to {stream: (model_version, level)}. A file that carries anything else (metrics, scorecards,
change records) is refused: the Brain never reads evaluator output. A stream version the file does not name is SHADOW.
"""
import hashlib
import json
import os
import re

from . import guard
from .common import REPO_ROOT, Refused, contracts

DEFAULT_PATH = os.path.join(REPO_ROOT, 'apps', 'odys-models', 'MODEL-AUTHORITY.json')
RUNTIME_NAME = 'MODEL-AUTHORITY.json'
PINNED_NAME = 'MODEL-AUTHORITY.campaign.json'
CHANGES_NAME = 'MODEL-AUTHORITY-CHANGES.jsonl'
CHANGE_SCHEMA = 'odys.model-authority-change.v1'
MAX_BYTES = 1 << 20
MAX_LOG_BYTES = 1 << 28
SHA_RE = re.compile(r'^[0-9a-f]{64}$')
# every stream SHADOW: what a campaign runs on when the evaluator's file exists but cannot be pinned (never the default)
SHADOW_DOC = {'schema': contracts.AUTHORITY_SCHEMA, 'statement': 'every model stream SHADOW: the evaluator\'s authority file '
              'could not be pinned for this campaign, so no model raises confidence or acts', 'streams': []}


class Authority:
    """The projected authority: levels {stream: (model_version, level)}, the sha256 of the file bytes, the path read."""

    def __init__(self, levels, file_sha256, source):
        self.levels, self.file_sha256, self.source = dict(levels), file_sha256, source

    def level(self, stream, model_version):
        return contracts.authority_level(self.levels, stream, model_version)


def _read(path):
    real = guard.check(path, 'authority')     # the input allowlist: never an evaluator-side directory or record
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError as e:
        raise Refused('model authority %s is not readable: %s' % (path, e.strerror))
    try:
        if not os.path.isfile(path):
            raise Refused('model authority %s is not a regular file' % path)
        raw = os.read(fd, MAX_BYTES + 1)
    finally:
        os.close(fd)
    if len(raw) > MAX_BYTES:
        raise Refused('model authority %s is larger than %d bytes' % (path, MAX_BYTES))
    guard.OPENED.append((real, 'authority'))
    return raw


def load(path):
    """The Authority of one MODEL-AUTHORITY.json; Refused when it is unreadable or not exactly levels."""
    raw = _read(path)
    try:
        doc = json.loads(raw)
    except ValueError:
        raise Refused('model authority %s is not JSON' % path)
    p = contracts.authority_problems(doc)
    if p:
        raise Refused('model authority %s is refused: %s' % (path, '; '.join(p[:5])))
    return Authority(contracts.authority_levels(doc), hashlib.sha256(raw).hexdigest(), path)


_DEFAULT = None


def default():
    """The committed default (read once per process)."""
    global _DEFAULT
    if _DEFAULT is None:
        _DEFAULT = load(DEFAULT_PATH)
    return _DEFAULT


def shadow():
    """Every stream SHADOW (no stream named), with the sha256 of the fixed SHADOW_DOC bytes."""
    raw = (json.dumps(SHADOW_DOC, indent=1, sort_keys=True) + '\n').encode()
    return Authority({}, hashlib.sha256(raw).hexdigest(), 'SHADOW')


def _last_change_sha256(log):
    """authority_after_sha256 of the last entry of the evaluator's change log; Refused when torn, unstamped or malformed."""
    real = guard.check(log, 'authority-log')
    try:
        fd = os.open(log, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError as e:
        raise Refused('the model authority change log %s is not readable: %s' % (log, e.strerror))
    try:
        if not os.path.isfile(log) or os.fstat(fd).st_size > MAX_LOG_BYTES:
            raise Refused('the model authority change log %s is not a regular file of at most %d bytes' % (log, MAX_LOG_BYTES))
        chunks = []
        while True:
            b = os.read(fd, 1 << 20)
            if not b:
                break
            chunks.append(b)
    finally:
        os.close(fd)
    guard.OPENED.append((real, 'authority-log'))
    raw = b''.join(chunks)
    if not raw.endswith(b'\n'):
        raise Refused('the last entry of %s is torn or missing (an interrupted evaluation): refused, never guessed' % log)
    try:
        rec = json.loads(raw.rstrip(b'\n').rsplit(b'\n', 1)[-1])
    except ValueError:
        rec = None
    if not isinstance(rec, dict) or rec.get('schema') != CHANGE_SCHEMA or not SHA_RE.fullmatch(
            str(rec.get('authority_after_sha256'))) or rec.get('content_sha256') != contracts.sha256_obj(
            {k: v for k, v in rec.items() if k != 'content_sha256'}):
        raise Refused('the last entry of %s is not a stamped %s entry naming authority_after_sha256' % (log, CHANGE_SCHEMA))
    return rec['authority_after_sha256']


def pin_source(work_root):
    """(path, bytes) of what a new campaign pins, provenance checked: neither the runtime file nor the change log -> the
    committed default; both -> the runtime file, only while its sha256 is the last entry's authority_after_sha256."""
    rt = os.path.join(work_root, RUNTIME_NAME) if work_root else None
    log = os.path.join(work_root, CHANGES_NAME) if work_root else None
    has_rt, has_log = bool(rt and os.path.lexists(rt)), bool(log and os.path.lexists(log))
    if not has_rt and not has_log:
        return DEFAULT_PATH, _read(DEFAULT_PATH)
    if has_rt != has_log:
        raise Refused('model authority %s and its change log %s must both exist (an interrupted evaluation or a hand-placed '
                      'file): refused' % (rt, log))
    want = _last_change_sha256(log)
    raw = _read(rt)
    got = hashlib.sha256(raw).hexdigest()
    if got != want:
        raise Refused('model authority %s has sha256 %s but the evaluator\'s last change entry names %s: not the evaluator\'s '
                      'file (hand-written, edited or an interrupted evaluation)' % (rt, got, want))
    return rt, raw


def campaign_source(work_root):
    """The file a campaign starts from: the evaluator's runtime file under the work root when present, else the default."""
    if work_root:
        p = os.path.join(work_root, RUNTIME_NAME)
        if os.path.lexists(p):
            return p
    return DEFAULT_PATH


def pin(work_root, out):
    """Fix the campaign's authority: copy pin_source(work_root) (provenance checked) to `out` once (0444) and return its
    Authority. When `out` exists the campaign is already pinned and that copy is returned unchanged."""
    if os.path.lexists(out):
        return load(out)
    src, raw = pin_source(work_root)
    a = load(src)
    if hashlib.sha256(raw).hexdigest() != a.file_sha256:
        raise Refused('model authority %s changed while it was pinned' % src)
    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    tmp = '%s.tmp-%d' % (out, os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
    try:
        os.write(fd, raw)
        os.fsync(fd)
    finally:
        os.close(fd)
    try:
        os.link(tmp, out)       # exclusive: a racing pin of the same campaign keeps the first copy
    except FileExistsError:
        pass
    finally:
        os.unlink(tmp)
    return load(out)
