"""Earned model authority, as the Brain sees it: one level per stream and model version, nothing else.

The file is MODEL-AUTHORITY.json (contracts odys.model-authority.v1). Two copies exist:
  committed default  apps/odys-models/MODEL-AUTHORITY.json, beside the model manifest: every stream of the current bundle at
                     ADVISE;
  runtime            <work root>/MODEL-AUTHORITY.json, written only by the evaluator after a campaign's scorecards exist.
A campaign reads it ONCE, at its start: pin() copies the runtime file (else the committed default) into the campaign's own
directory, written once and read-only, and every decision of the campaign loads that pinned copy. A later evaluator write
reaches only the next campaign, so the authority never changes mid-campaign and an episode's own scorecard can never affect
its own decision.

The loader projects the file to {stream: (model_version, level)}. A file that carries anything else (metrics, scorecards,
change records) is refused: the Brain never reads evaluator output. A stream version the file does not name is SHADOW.
"""
import hashlib
import json
import os

from . import guard
from .common import REPO_ROOT, Refused, contracts

DEFAULT_PATH = os.path.join(REPO_ROOT, 'apps', 'odys-models', 'MODEL-AUTHORITY.json')
RUNTIME_NAME = 'MODEL-AUTHORITY.json'
PINNED_NAME = 'MODEL-AUTHORITY.campaign.json'
MAX_BYTES = 1 << 20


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


def campaign_source(work_root):
    """The file a campaign starts from: the evaluator's runtime file under the work root when present, else the default."""
    if work_root:
        p = os.path.join(work_root, RUNTIME_NAME)
        if os.path.lexists(p):
            return p
    return DEFAULT_PATH


def pin(work_root, out):
    """Fix the campaign's authority: copy campaign_source(work_root) to `out` once (0444) and return its Authority. When
    `out` exists the campaign is already pinned and that copy is returned unchanged."""
    if os.path.lexists(out):
        return load(out)
    src = campaign_source(work_root)
    a = load(src)
    raw = _read(src)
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
