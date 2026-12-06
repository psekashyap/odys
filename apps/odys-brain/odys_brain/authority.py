"""Earned model authority, as the Brain sees it: one level per stream and model version, nothing else.

The file is MODEL-AUTHORITY.json (contracts odys.model-authority.v1). Two copies exist:
  committed default  apps/odys-models/MODEL-AUTHORITY.json, beside the model manifest: every stream of the current bundle at
                     ADVISE;
  runtime            <work root>/MODEL-AUTHORITY.json, written only by the evaluator after a campaign's scorecards exist.
A campaign reads it ONCE, at its start: pin() copies the runtime file (else the committed default) into the campaign's own
directory, written once and read-only, and every decision of the campaign loads that pinned copy. A later evaluator write
reaches only the next campaign, so the authority never changes mid-campaign and an episode's own scorecard can never affect
its own decision.

pin() takes the runtime file only with the evaluator's provenance, checked exactly as the evaluator's own verified_state
(the evaluator plane, which the Brain never imports: the same check is implemented here, and a parity test in the evaluator's
tests runs both on the same logs): every line of <work root>/MODEL-AUTHORITY-CHANGES.jsonl is a stamped odys.model-authority-change.v1
entry naming a hex authority_after_sha256, the last line is complete, and the levels file's sha256 is the last entry's
authority_after_sha256 (the evaluator appends that entry before it replaces the levels file). With neither file the
committed default is pinned. A hand-written or edited file, a file without its entry or an entry without its file, a
symlink, a torn, unstamped or malformed line anywhere: refused, and the run path then runs every stream SHADOW for the
campaign (shadow()), never the more permissive default. pin_source reads the log and the levels file under a shared flock on
<work root>/MODEL-AUTHORITY.lock, which the evaluator holds exclusively across its append and replace, so a pin never sees
the state between the two; a lock held past LOCK_WAIT_S is refused (SHADOW). An existing pin is returned only when it is a
regular read-only (0444) file with the sha256 the caller expects (the campaign record's).

The loader projects the file to {stream: (model_version, level)}. A file that carries anything else (metrics, scorecards,
change records) is refused: the Brain never reads evaluator output. A stream version the file does not name is SHADOW.

v1 cap: level() is the level the Brain uses, the recorded level at most contracts AUTHORITY_CAP (ADVISE), so a file that
records ACT_LOW never lets a model be the basis of an action; recorded_level() is what the file says (the explanation
names both when they differ).
"""
import fcntl
import hashlib
import json
import os
import re
import stat
import time

from . import guard
from .common import REPO_ROOT, Refused, contracts

DEFAULT_PATH = os.path.join(REPO_ROOT, 'apps', 'odys-models', 'MODEL-AUTHORITY.json')
RUNTIME_NAME = 'MODEL-AUTHORITY.json'
PINNED_NAME = 'MODEL-AUTHORITY.campaign.json'
CHANGES_NAME = 'MODEL-AUTHORITY-CHANGES.jsonl'
CHANGE_SCHEMA = 'odys.model-authority-change.v1'
LOCK_NAME = 'MODEL-AUTHORITY.lock'       # <work root>/: the evaluator holds it exclusively across append+replace
LOCK_WAIT_S = 30.0                       # a pin waits at most this long for an evaluation, then refuses (SHADOW)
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

    def recorded_level(self, stream, model_version):
        """The level the file records for exactly this model version (SHADOW for a version it does not name)."""
        return contracts.authority_level(self.levels, stream, model_version)

    def level(self, stream, model_version):
        """The level the Brain uses: the recorded level capped at contracts.AUTHORITY_CAP (ADVISE in v1)."""
        return contracts.capped_level(self.recorded_level(stream, model_version))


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


def _read_log(log):
    """The bytes of the evaluator's change log (a regular file, no symlink, at most MAX_LOG_BYTES)."""
    real = guard.check(log, 'authority-log')
    try:
        fd = os.open(log, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError as e:
        raise Refused('the model authority change log %s is not readable: %s' % (log, e.strerror))
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode) or st.st_size > MAX_LOG_BYTES:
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
    return b''.join(chunks)


def change_history(raw, log='the change log'):
    """Every entry of the change log bytes, in order, checked exactly as the evaluator checks its history: the last
    line complete, every line a stamped odys.model-authority-change.v1 entry naming a hex authority_after_sha256. Refused
    otherwise (never guessed or skipped)."""
    if raw and not raw.endswith(b'\n'):
        raise Refused('the last line of %s is torn (an interrupted evaluation): refused, never guessed' % log)
    out = []
    for n, line in enumerate(raw.split(b'\n')[:-1], 1):
        try:
            rec = json.loads(line)
        except ValueError:
            rec = None
        if not isinstance(rec, dict) or rec.get('schema') != CHANGE_SCHEMA or rec.get('content_sha256') != contracts.sha256_obj(
                {k: v for k, v in rec.items() if k != 'content_sha256'}) or \
                not SHA_RE.fullmatch(str(rec.get('authority_after_sha256'))):
            raise Refused('%s line %d is not a stamped %s entry with authority_after_sha256' % (log, n, CHANGE_SCHEMA))
        out.append(rec)
    return out


class _SharedLock:
    """A shared flock on <work root>/MODEL-AUTHORITY.lock, waited for at most LOCK_WAIT_S (then Refused)."""

    def __init__(self, work_root):
        self.path, self.fd = os.path.join(work_root, LOCK_NAME), None

    def __enter__(self):
        try:
            self.fd = os.open(self.path, os.O_RDONLY | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o644)
        except OSError as e:
            raise Refused('the model authority lock %s cannot be opened: %s' % (self.path, e.strerror))
        try:
            if not stat.S_ISREG(os.fstat(self.fd).st_mode):
                raise Refused('the model authority lock %s is not a regular file' % self.path)
            deadline = time.monotonic() + LOCK_WAIT_S
            while True:
                try:
                    fcntl.flock(self.fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
                    return self
                except BlockingIOError:
                    if time.monotonic() >= deadline:
                        raise Refused('the model authority evaluator held %s for more than %s s: not pinned' % (self.path,
                                                                                                             LOCK_WAIT_S))
                    time.sleep(0.05)
        except BaseException:
            os.close(self.fd)
            raise

    def __exit__(self, *exc):
        os.close(self.fd)


def verified_runtime(work_root):
    """(path, bytes) of the evaluator's levels file with its provenance checked exactly as the evaluator's verified_state:
    neither file -> None (the committed default); both -> every log line valid (change_history) and the levels file's sha256
    the last entry's authority_after_sha256. Refused otherwise. The caller holds the shared lock."""
    rt, log = os.path.join(work_root, RUNTIME_NAME), os.path.join(work_root, CHANGES_NAME)
    has_rt, has_log = os.path.lexists(rt), os.path.lexists(log)
    if not has_rt and not has_log:
        return None
    hist = change_history(_read_log(log), log) if has_log else []
    if not has_rt or not hist:
        raise Refused('model authority %s and its change log %s must both exist, the log naming it (an interrupted '
                      'evaluation or a hand-placed file): refused' % (rt, log))
    want = hist[-1]['authority_after_sha256']
    raw = _read(rt)
    got = hashlib.sha256(raw).hexdigest()
    if got != want:
        raise Refused('model authority %s has sha256 %s but the evaluator\'s last change entry names %s: not the evaluator\'s '
                      'file (hand-written, edited or an interrupted evaluation)' % (rt, got, want))
    return rt, raw


def pin_source(work_root):
    """(path, bytes) of what a new campaign pins, provenance checked: neither the runtime file nor the change log -> the
    committed default; both -> the runtime file, only while verified_runtime() accepts it. Read under the evaluator's lock
    (shared), so never between an evaluation's append and replace."""
    if not work_root or not os.path.isdir(work_root) or not any(
            os.path.lexists(os.path.join(work_root, n)) for n in (RUNTIME_NAME, CHANGES_NAME, LOCK_NAME)):
        return DEFAULT_PATH, _read(DEFAULT_PATH)
    with _SharedLock(work_root):
        got = verified_runtime(work_root)
    return got if got is not None else (DEFAULT_PATH, _read(DEFAULT_PATH))


def campaign_source(work_root):
    """The file a campaign starts from: the evaluator's runtime file under the work root when present, else the default."""
    if work_root:
        p = os.path.join(work_root, RUNTIME_NAME)
        if os.path.lexists(p):
            return p
    return DEFAULT_PATH


def _existing_pin(out, expect_sha256):
    """The Authority of an existing campaign pin: a regular read-only (0444) file, no symlink, whose sha256 is expect_sha256
    (the campaign record's). Refused otherwise: an existing pin is never trusted on its own."""
    if not expect_sha256:
        raise Refused('the campaign pin %s already exists and no expected sha256 was given: an existing pin is never trusted '
                      'on its own' % out)
    st = os.lstat(out)
    if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) != 0o444:
        raise Refused('the campaign pin %s is not a regular read-only (0444) file' % out)
    a = load(out)
    if a.file_sha256 != expect_sha256:
        raise Refused('the campaign pin %s has sha256 %s, not the expected %s' % (out, a.file_sha256, expect_sha256))
    return a


def pin(work_root, out, expect_sha256=None):
    """Fix the campaign's authority: copy pin_source(work_root) (provenance checked) to `out` once (0444) and return its
    Authority. When `out` exists the campaign is already pinned: that copy is returned only while it is a regular 0444 file
    with sha256 expect_sha256 (the campaign record's), else Refused."""
    if os.path.lexists(out):
        return _existing_pin(out, expect_sha256)
    src, raw = pin_source(work_root)
    a = load(src)
    if hashlib.sha256(raw).hexdigest() != a.file_sha256:
        raise Refused('model authority %s changed while it was pinned' % src)
    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    tmp = '%s.tmp-%d' % (out, os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
    try:
        os.fchmod(fd, 0o444)    # exactly 0444, whatever the umask
        os.write(fd, raw)
        os.fsync(fd)
    finally:
        os.close(fd)
    try:
        os.link(tmp, out)       # exclusive: a racing pin of the same campaign keeps the first copy
    except FileExistsError:
        return _existing_pin(out, a.file_sha256)    # only when the racing pin wrote the same bytes
    finally:
        os.unlink(tmp)
    return _existing_pin(out, a.file_sha256)
