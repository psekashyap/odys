"""Golden-vector parity: this runtime's scores vs the recorded Mac scores on the same inputs (evaluator-private).

Inputs, read-only and outside the repository:
  features: DAY9-ML-RICH-FEATURES.csv from the custody release asset (join keys + feature columns only)
  recorded: each candidate's validation-scores.npz, of which ONLY score, status, episode, window_index and service are
            read (np.load(allow_pickle=False); the label member is never accessed)
The block is exactly the recorded rows, in recorded order (the N2 warm-up statistics depend on the block's row set).
Output is aggregate only: n, status agreement, max abs diff, tolerance and hashes. No row, key or value is written.
"""
import hashlib
import json
import math
import os
import re

from . import common, inventory, trust

DEFAULT_CSV = os.path.expanduser('~/odys-research-assets/extracted/DAY9-ML-RICH-V1-v0077-20261107T1950Z/dataset/DAY9-ML-RICH-FEATURES.csv')
RECORDED_KEYS = ('score', 'status', 'episode', 'window_index', 'service')
# fixed before the first run, never widened after a result: float64 numpy paths vs float32 XGBoost output
TOLERANCE = {'M1': ('abs', 1e-9), 'M2': ('abs', 1e-9), 'M3': ('abs_or_rel', 1e-9), 'M4': ('abs', 1e-6)}
STATEMENT = ('Aggregate statistics only. Inputs: custody features CSV (join keys, each stream\'s features_ordered and the three '
             'capability-routing __missing columns the M2/M3 pipelines read) and recorded validation-scores.npz (score, status, '
             'episode, window_index, service members). No label, split, arm or phase member or file was read.')
M5_UNVERIFIED = ('no row-level recorded scores of the fitted D01/D02 models exist in custody (re-checked 2026-11-14: '
                 'M5-REAL-TRAINING-RESULT.json records fitted_scores_checked_exactly = 30119 per detector, a count with no '
                 'score values or score digest): TRAINING-EVIDENCE.json, '
                 'COMPLETION-MANIFEST.json and the fable-diagnostics evidence hold identities, coefficients and counts only, '
                 'and the adapter-v1.3 results/ fixtures are synthetic or parent-model vectors (not this artifact); a digest '
                 'over train-eligible rows would need split membership, which lane B may not read')


def _tol_ok(kind, tol, a, b):
    d = abs(a - b)
    return d <= tol if kind == 'abs' else d <= tol * max(1.0, abs(b))


def load_recorded(spec):
    import numpy as np
    path = spec.file_path('validation-scores.npz')
    sha = common.sha256_file(path)
    if sha != spec.file_entry('validation-scores.npz')['sha256']:
        raise common.TrustError('ARTIFACT_HASH_MISMATCH', 'validation-scores.npz hash differs from the inventory')
    with np.load(path, allow_pickle=False) as z:
        rec = {k: z[k] for k in RECORDED_KEYS}
    return rec, sha


def read_rows(csv_path, keys, columns):
    """{key: [float or nan per column]} for exactly the requested keys."""
    want = set(keys)
    out = {}
    with open(csv_path, newline='') as fh:
        head = fh.readline().rstrip('\r\n').split(',')
        pos = [head.index(c) for c in columns]
        if head[:3] != ['episode_key', 'window_index', 'service']:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'features CSV join columns differ')
        for line in fh:
            c = line.rstrip('\r\n').split(',')
            k = (c[0], int(c[1]), c[2])
            if k in want:
                out[k] = [float(c[p]) if c[p] != '' else math.nan for p in pos]
    return out


def run(csv_path=DEFAULT_CSV, streams=None):
    import numpy as np
    from . import models
    specs = inventory.load()
    csv_sha = common.sha256_file(csv_path)
    want_csv = specs['M1'].raw['training_dataset']['features_csv']['sha256']
    if csv_sha != want_csv:
        raise common.TrustError('ARTIFACT_HASH_MISMATCH', 'features CSV sha %s != inventory %s' % (csv_sha[:16], want_csv[:16]))
    results = {}
    for sid in streams or inventory.STREAM_IDS:
        spec = specs[sid]
        if not spec.needs_numpy:
            results[sid] = {'stream': sid, 'status': 'UNVERIFIED', 'reason': 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'detail': M5_UNVERIFIED,
                            'n': 0, 'max_abs_diff': None, 'tolerance': None, 'artifact_sha256': common.sha256_file(spec.file_path(spec.scoring_file))}
            continue
        b = trust.Bundle(spec)
        if not b.ok:
            results[sid] = {'stream': sid, 'status': 'UNVERIFIED', 'reason': b.reason, 'detail': b.detail, 'n': 0, 'max_abs_diff': None,
                            'tolerance': None, 'artifact_sha256': b.artifact_sha256}
            continue
        rec, rec_sha = load_recorded(spec)
        keys = list(zip(rec['episode'].tolist(), [int(w) for w in rec['window_index'].tolist()], rec['service'].tolist()))
        if len(set(keys)) != len(keys):
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', '%s recorded keys are not unique' % sid)
        from .features import ROUTING
        cols = list(spec.features) + list(ROUTING)
        rows = read_rows(csv_path, keys, cols)
        missing_rows = sum(1 for k in keys if k not in rows)
        M = np.array([rows.get(k, [math.nan] * len(cols)) for k in keys], dtype=np.float64)
        p = len(spec.features)
        blk = models.block(M[:, :p], spec.features, [k[0] for k in keys], [k[1] for k in keys], [k[2] for k in keys], M[:, p:])
        s, st, _ = b.scorer.score(blk)
        rs, rst = rec['score'].astype(np.float64), rec['status'].astype(np.int64)
        st = np.asarray(st, dtype=np.int64)
        status_mismatch = int((st != rst).sum())
        both = (st == 0) & (rst == 0)
        kind, tol = TOLERANCE[sid]
        diffs = np.abs(s[both] - rs[both])
        max_abs = float(diffs.max()) if diffs.size else None
        within = all(_tol_ok(kind, tol, float(x), float(y)) for x, y in zip(s[both], rs[both]))
        nan_ok = bool(np.all(np.isnan(s[st != 0])) and np.all(np.isnan(rs[rst != 0])))
        ok = missing_rows == 0 and status_mismatch == 0 and within and nan_ok and int(both.sum()) > 0
        results[sid] = {
            'stream': sid, 'status': 'PASS' if ok else 'FAIL', 'reason': None if ok else 'GOLDEN_VECTOR_PARITY_FAILED',
            'detail': 'Linux %s scorer vs recorded Mac x86_64 validation scores, same inputs (%d rows)' % (type(b.scorer).__name__, len(keys)),
            'n': len(keys), 'n_scored': int(both.sum()), 'n_missing_input_rows': missing_rows, 'status_mismatches': status_mismatch,
            'status_counts_linux': {models.STATUS_NAMES[int(c)]: int((st == c).sum()) for c in sorted(set(st.tolist()))},
            'max_abs_diff': max_abs, 'tolerance': {'kind': kind, 'value': tol}, 'nan_pattern_equal': nan_ok,
            'artifact_sha256': b.artifact_sha256, 'scoring_file': spec.scoring_file, 'files_sha256': b.hashes,
            'recorded_scores_sha256': rec_sha, 'features_csv_sha256': csv_sha,
            'runtime': {'python': common.python_version(), 'platform': common.platform_id(), 'packages': b.packages}}
    return {'schema': 'odys.models.golden-parity.v1', 'produced_at': common.now_ts(), 'source_git_sha': common.git_sha(),
            'statement': STATEMENT,
            'streams': results}


# ---- M5 (FITTED_FORMULA streams). Acceptance: docs/odys-integration/m5-export/acceptance/ACCEPTANCE.md (a), fixed 2026-11-17
#      before any score was computed. Nothing below may be widened after a result is seen.
TOLERANCE.update({'M5-D01': ('abs', 1e-12), 'M5-D02': ('abs', 1e-12)})
M5_REFERENCE_CLASS = 'TRAINING_HOST_REFERENCE_EXPORT'
M5_EXPORT_SCHEMA = 'odys.m5.reference-score-export.v1'
M5_ADOPTION_SCHEMA = 'odys.m5.authentic-parity-adoption.v1'
M5_ATTEMPT = '3b09a3c9b70afc514d31de978323d480'
M5_EXPORT_FILES = {'M5-D01-REFERENCE-SCORES.jsonl', 'M5-D02-REFERENCE-SCORES.jsonl', 'EXPORT-HEADER.json'}
M5_REF_STATUS = {'OPERATIONAL_SCORE': 'SCORED', 'INELIGIBLE_WINDOW': 'EARLY'}
M5_OUR_STATUS = {'SCORED': 'SCORED', 'NOT_SCORED_WINDOW_BEFORE_7': 'EARLY'}   # any other adapter status has no reference class
# the next two tuples are RUNTIME_KEYS and the keys of PINS in docs/odys-integration/m5-export/m5_reference_export.py
M5_RUNTIME_KEYS = ('python_version', 'platform', 'machine', 'numpy_version', 'numpy_package_sha256', 'python_executable_sha256')
M5_PUBLISHED = ('SHA256SUMS', 'TRAINING-MANIFEST.json', 'M5-D01-FITTED-MODEL.json', 'M5-D01-NORMALIZATION-STATE.json',
                'M5-D01-NORMALIZATION-PROVENANCE.json', 'M5-D02-FITTED-MODEL.json', 'M5-D02-NORMALIZATION-STATE.json',
                'M5-D02-NORMALIZATION-PROVENANCE.json')
M5_EXPORT_NS, M5_ADOPTION_NS = 'odys-m5-reference-export', 'odys-m5-parity-adoption'
# the separate namespace of the M5_SHADOW_COMPUTATIONAL_PARITY adoption: no golden export or adoption signature verifies in it
M5_SC_NS = 'odys-m5-shadow-computational-adoption'
M5_DIR = os.path.join(common.REPO, 'docs', 'odys-integration', 'm5-export')
M5_WRAPPER = os.path.join(M5_DIR, 'm5_reference_export.py')
M5_ALLOWED_SIGNERS = os.path.join(M5_DIR, 'ALLOWED-SIGNERS')
# THE TRUST ROOT. None = no signature verifies, so no M5 PASS can be produced or honoured. It is set only by a reviewed
# commit, after the operator's key ceremony, to the sha256 of the committed ALLOWED-SIGNERS file.
M5_ALLOWED_SIGNERS_SHA256 = 'abb6571a88b6bb3b826c2dc423e819513c266a1261d5034199ca8eddc45063c2'   # example-owner, namespace odys-m5-shadow-computational-adoption ONLY (2026-11-24)
M5_ADOPTION_FILE = os.path.join(common.APP_DIR, 'parity', 'M5-AUTHENTIC-PARITY-ADOPTION.json')
# THE EXPORT SEAL: the reference export's own SHA256SUMS and its detached signature, copied byte for byte beside the adoption
# record by the activation commit. honoured() re-verifies that signature and reads the score-file hash from those bytes at
# every start. Neither file exists until then.
M5_EXPORT_SEAL = os.path.join(common.APP_DIR, 'parity', 'M5-REFERENCE-EXPORT.SHA256SUMS')
M5_EXPORT_SEAL_SIG = M5_EXPORT_SEAL + '.sig'
M5_INVESTIGATION = os.path.join(M5_DIR, 'acceptance', 'M5-PARITY-INVESTIGATION.json')
# The verifier is this file and nothing else (never a name resolved through PATH); its process gets exactly this environment.
M5_SSH_KEYGEN = '/usr/bin/ssh-keygen'
M5_SSH_ENV = {'PATH': '/usr/bin:/bin', 'LC_ALL': 'C'}
M5_PRINCIPAL = r'[A-Za-z0-9._@-]{1,64}'
M5_KEY_TYPES = ('ssh-ed25519', 'sk-ssh-ed25519@openssh.com', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
                'sk-ecdsa-sha2-nistp256@openssh.com', 'ssh-rsa')
_M5_NS = '(?:%s|%s|%s)' % (re.escape(M5_EXPORT_NS), re.escape(M5_ADOPTION_NS), re.escape(M5_SC_NS))
# the ONLY line an allowed-signers file may hold: <principal> [namespaces="..."] <key type> <base64 key>
M5_SIGNER_LINE = re.compile(r'%s(?: namespaces="%s(?:,%s){0,2}")? (?:%s) [A-Za-z0-9+/]+={0,2}' % (
    M5_PRINCIPAL, _M5_NS, _M5_NS, '|'.join(re.escape(t) for t in M5_KEY_TYPES)))
_M5_EXACT = re.compile(r'-?[0-9]+(?:/[0-9]+)?')


class M5Refused(Exception):
    pass


def _read(path):
    with open(path, 'rb') as fh:
        return fh.read()


def _sha(data):
    return hashlib.sha256(data).hexdigest()


def _hex64(v):
    return isinstance(v, str) and re.fullmatch('[0-9a-f]{64}', v) is not None


def m5_signers_problem(data):
    """Why these allowed-signers bytes may not be used, or None. Every line must be exactly
    `<principal> [namespaces="..."] <key type> <base64 key>`: one literal principal, optionally restricted to the M5
    namespaces, one plain public key. Anything else is refused, because it can widen who is trusted: `cert-authority` lets a
    key that is not in the file sign through a certificate, `*` or a principal list accepts names nobody reviewed, and
    validity dates make the answer depend on the clock. Comments and blank lines are refused too."""
    try:
        lines = data.decode('ascii').split('\n')
    except (AttributeError, UnicodeDecodeError):
        return 'is not ASCII text'
    if lines.pop() != '' or not lines:
        return 'is empty or its last line does not end with a newline'
    for n, line in enumerate(lines, 1):
        if not M5_SIGNER_LINE.fullmatch(line):
            return 'line %d is not `<principal> [namespaces="..."] <key type> <base64 key>`' % n
    return None


def m5_trust_root():
    """(bytes of the pinned allowed-signers file, None), or (None, why no signer is trusted). The file is read once: the bytes
    whose hash equals the pin are the bytes checked here and the bytes the verifier is given."""
    if M5_ALLOWED_SIGNERS_SHA256 is None:
        return None, 'M5_ALLOWED_SIGNERS_SHA256 is None: no signer is trusted'
    try:
        data = _read(M5_ALLOWED_SIGNERS)
    except OSError as e:
        return None, 'the allowed-signers file cannot be read (%s)' % type(e).__name__
    if _sha(data) != M5_ALLOWED_SIGNERS_SHA256:
        return None, 'the allowed-signers file differs from the pinned sha256'
    why = m5_signers_problem(data)
    return (None, 'the allowed-signers file ' + why) if why else (data, None)


def verify_signed_bytes(data, sig, principal, namespace):
    """True only when `sig` is a valid OpenSSH signature of exactly the bytes `data`, in this namespace, by `principal`, whose
    key is listed in the PINNED allowed-signers file. Fails closed: no pin, a changed or widened signers file, a principal
    that is not a plain name, no signature, no verifier at M5_SSH_KEYGEN, a timeout or any non-zero status is False.

    Nothing is read twice. The caller hands over the bytes it will parse; the verifier process gets them on its standard
    input, and gets the signature and the hash-checked signers bytes as private copies in a 0700 temporary directory, so a
    path that changes after a check cannot change what was checked. Nothing written inside a signed file establishes trust."""
    import shutil
    import subprocess
    import tempfile
    if (M5_ALLOWED_SIGNERS_SHA256 is None or not isinstance(principal, str) or not re.fullmatch(M5_PRINCIPAL, principal)
            or namespace not in (M5_EXPORT_NS, M5_ADOPTION_NS, M5_SC_NS) or not isinstance(data, bytes) or not isinstance(sig, bytes) or not sig):
        return False
    tmp = None
    try:
        signers, why = m5_trust_root()
        if why:
            return False
        tmp = tempfile.mkdtemp(prefix='odys-m5-verify-')                  # mode 0700
        copies = {}
        for name, body in (('allowed-signers', signers), ('signature', sig)):
            copies[name] = os.path.join(tmp, name)
            with open(os.open(copies[name], os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'wb') as fh:
                fh.write(body)
        p = subprocess.run([M5_SSH_KEYGEN, '-Y', 'verify', '-f', copies['allowed-signers'], '-I', principal, '-n', namespace,
                            '-s', copies['signature']], input=data, capture_output=True, timeout=30, env=dict(M5_SSH_ENV))
        return p.returncode == 0
    except (OSError, subprocess.SubprocessError):
        return False
    finally:
        if tmp is not None:
            shutil.rmtree(tmp, ignore_errors=True)


def m5_read_signed(path, sig_path=None):
    """(document bytes, detached signature bytes or None), each file read exactly once. The caller verifies THESE bytes and
    parses THESE bytes; neither file is opened again."""
    data = _read(path)
    try:
        sig = _read(sig_path or path + '.sig')
    except OSError:
        sig = None
    return data, sig


def verify_signature(path, principal, namespace):
    """verify_signed_bytes() over the bytes of <path> and of <path>.sig, each read once. Fails closed in the same way; a
    missing or unreadable file is not a signature."""
    if M5_ALLOWED_SIGNERS_SHA256 is None:
        return False
    try:
        data, sig = m5_read_signed(path)
    except OSError:
        return False
    return verify_signed_bytes(data, sig, principal, namespace)


def m5_sums(data):
    """{file name: sha256} from the bytes of an export's SHA256SUMS: exactly the three export files, one `<64 hex>  <name>` line
    each. The one parser for the export being compared (m5_reference) and for the committed export seal (honoured)."""
    try:
        text = data.decode('ascii')
    except UnicodeDecodeError:
        raise M5Refused('SHA256SUMS is not ASCII text') from None
    sums = {}
    for line in text.splitlines():
        h, sep, name = line.partition('  ')
        if not (sep and _hex64(h) and name not in sums):
            raise M5Refused('malformed SHA256SUMS line %r' % line)
        sums[name] = h
    if set(sums) != M5_EXPORT_FILES:
        raise M5Refused('SHA256SUMS must list exactly %s' % sorted(M5_EXPORT_FILES))
    return sums


def m5_exact(text, what):
    """An exact rational score as the adapter writes it (frozen.frac_text: 'p/q', or 'p' when q is 1) as a Fraction. A null,
    a number, a decimal or anything else is refused: never coerced, never a crash."""
    from fractions import Fraction
    if isinstance(text, str) and _M5_EXACT.fullmatch(text):
        try:
            return Fraction(text)
        except ZeroDivisionError:
            pass
    raise M5Refused('%s: %r is not an exact rational score' % (what, text))


def _jsonl(data, what):
    """The JSON value on every line of these bytes. A blank line or a line that is not JSON is refused."""
    try:
        lines = data.decode('utf-8').split('\n')
        if lines[-1] == '':
            lines.pop()
        return [json.loads(line) for line in lines]
    except ValueError:
        raise M5Refused('%s is not a file of JSON lines' % what) from None


def _m5_rows(rows, what):
    """Rows as (episode, window_index, service, status, Fraction or None) in (episode, service, window) order. Refused, not
    coerced: a row of another shape, a window index that is not an integer, a SCORED row without an exact score."""
    out = []
    for r in rows:
        if not (isinstance(r, (list, tuple)) and len(r) == 5 and isinstance(r[0], str) and type(r[1]) is int
                and isinstance(r[2], str) and isinstance(r[3], str)):
            raise M5Refused('%s: a row is not [episode, integer window index, service, status, exact score or null]' % what)
        out.append((r[0], r[1], r[2], r[3], m5_exact(r[4], what) if r[3] == 'SCORED' else None))
    out.sort(key=lambda r: (r[0], r[2], r[1]))
    return out


def m5_training_facts(spec):
    """(training runtime, executor source closure, frozen source trees) from the custody TRAINING-MANIFEST.json, read once and
    hash-checked against the inventory."""
    data = _read(spec.file_path('TRAINING-MANIFEST.json'))
    if _sha(data) != spec.file_entry('TRAINING-MANIFEST.json')['sha256']:
        raise M5Refused('TRAINING-MANIFEST.json in this checkout differs from the inventory')
    man = json.loads(data)
    return ({k: man['runtime'][k] for k in M5_RUNTIME_KEYS}, man['executor']['source_closure_sha256'],
            man['frozen_chain']['frozen_trees'])


def m5_adapter_closure():
    """sha256 over the (sha256, repository path) lines of every adapter v1.3 source file: the code identity of the scorer."""
    import glob
    from . import models
    lines = ['%s  %s\n' % (common.sha256_file(p), common.rel(p))
             for p in sorted(glob.glob(os.path.join(common.REPO, models.M5_ADAPTER, 'odys_m5_adapter_v1_3', '*.py')))]
    if not lines:
        raise M5Refused('adapter v1.3 sources not found')
    return hashlib.sha256(''.join(lines).encode()).hexdigest()


def m5_reference(export_dir, csv_sha, signer, verify=verify_signed_bytes):
    """(rows per stream, provenance) of a training-host reference export.

    ONE thing authenticates the export: the detached signature over its SHA256SUMS by `signer`, a principal of the pinned
    allowed-signers file. It shows who vouches for these bytes and that they are intact. It does not show which machine
    produced them; nothing in a repository can.

    Everything else checked here compares what the export says about itself with records in this checkout: the exact file
    set and every file hash; the runtime keys, the executor source closure and the frozen source trees against the custody
    TRAINING-MANIFEST.json; the wrapper hash against the committed wrapper; the published-artifact hashes against the
    inventory and the files here; the features CSV hash against the CSV scored here; per detector the fitted identity, the
    state hash, the row count and the outcome counts; per row the key types, the exact score and its float rendering. These
    checks catch a wrong, damaged or mislabelled export. They do not authenticate one: an export assembled from repository
    values passes all of them, so without the signature they prove nothing. The row count is checked against the export's
    own header only; that the rows are the rows of the CSV scored here is settled by the comparison (key_mismatches 0).

    Every file is read once: the bytes verified or hashed are the bytes parsed. `verify(data, signature, principal,
    namespace)` is verify_signed_bytes unless a test passes another."""
    def need(ok, why):
        if not ok:
            raise M5Refused(why)

    def as_dict(v):
        return v if isinstance(v, dict) else {}

    sums_bytes, sig = m5_read_signed(os.path.join(export_dir, 'SHA256SUMS'))
    sums = m5_sums(sums_bytes)
    if not verify(sums_bytes, sig, signer, M5_EXPORT_NS):
        root = m5_trust_root()[1]
        raise M5Refused('SHA256SUMS carries no valid signature by a pinned signer (namespace %s)%s' % (M5_EXPORT_NS, '; ' + root if root else ''))
    body = {name: _read(os.path.join(export_dir, name)) for name in sorted(sums)}
    for name, h in sums.items():
        need(_sha(body[name]) == h, 'SHA256SUMS mismatch: %s' % name)
    try:
        hdr = json.loads(body['EXPORT-HEADER.json'])
    except ValueError:
        hdr = None
    need(isinstance(hdr, dict) and hdr.get('schema') == M5_EXPORT_SCHEMA and hdr.get('class') == M5_REFERENCE_CLASS
         and hdr.get('attempt_id') == M5_ATTEMPT, 'not a training-host reference export of attempt %s' % M5_ATTEMPT)
    specs = inventory.load()
    spec = specs['M5-D01']
    want_rt, want_closure, want_trees = m5_training_facts(spec)
    got_rt = as_dict(hdr.get('runtime'))
    diff = {k: (got_rt.get(k), want_rt[k]) for k in M5_RUNTIME_KEYS if got_rt.get(k) != want_rt[k]}
    need(not diff, 'the recorded runtime is not the training runtime: %r' % (diff,))
    need(hdr.get('runtime_matches_training') is True, 'the header contradicts its own runtime record')
    need(hdr.get('executor_source_closure_sha256') == want_closure, 'the executor source closure differs from the training manifest')
    # the wrapper records {tree: {'sha256sums_file_sha256': ..., 'files_verified': n}}; the manifest records {tree: sha256}
    need({k: as_dict(v).get('sha256sums_file_sha256') for k, v in as_dict(hdr.get('frozen_trees')).items()} == want_trees,
         'the frozen source trees differ from the training manifest')
    need(hdr.get('wrapper_sha256') == common.sha256_file(M5_WRAPPER), 'not produced by the wrapper committed in this repository')
    pub = as_dict(hdr.get('published_artifacts_sha256'))
    need(set(pub) == set(M5_PUBLISHED), 'published_artifacts_sha256 does not name exactly the pinned artifacts')
    for name in M5_PUBLISHED:
        want = spec.file_entry(name)['sha256']
        need(pub[name] == want and common.sha256_file(spec.file_path(name)) == want,
             'published artifact %s: the export, the inventory and this checkout do not agree' % name)
    need(hdr.get('features_csv_sha256') == csv_sha == spec.raw['training_dataset']['features_csv']['sha256'],
         'the export, the inventory and the CSV scored here name different feature files')
    rows = {}
    for det in ('D01', 'D02'):
        sid, name = 'M5-' + det, 'M5-%s-REFERENCE-SCORES.jsonl' % det
        fm_bytes = _read(specs[sid].file_path('%s-FITTED-MODEL.json' % sid))
        need(_sha(fm_bytes) == specs[sid].file_entry('%s-FITTED-MODEL.json' % sid)['sha256'],
             '%s: the fitted model in this checkout differs from the inventory' % det)
        fm = json.loads(fm_bytes)
        d = as_dict(as_dict(hdr.get('detectors')).get(det))
        need(d.get('file') == name and d.get('file_sha256') == sums[name], '%s: the header and SHA256SUMS disagree about the score file' % det)
        need(d.get('fitted_model_identity') == fm['fitted_model_identity'] == specs[sid].raw['fitted_model_identity'],
             '%s: the fitted model identity differs' % det)
        need(d.get('state_sha256') == fm['normalization_state']['state_sha256'], '%s: the normalization state differs' % det)
        rr, counts = [], {}
        for r in _jsonl(body[name], name):
            need(isinstance(r, list) and len(r) == 7 and r[3] == det and isinstance(r[4], str) and r[4] in M5_REF_STATUS,
                 '%s: unexpected row shape, detector or outcome class' % det)
            need(isinstance(r[0], str) and type(r[1]) is int and isinstance(r[2], str),
                 '%s: a row key is not (episode, integer window index, service)' % det)
            if r[4] == 'OPERATIONAL_SCORE':
                try:
                    rendered = float(m5_exact(r[5], name)).hex()          # the wrapper wrote float(Fraction(score)).hex()
                except OverflowError:
                    rendered = None
                need(r[6] == rendered, '%s: the float column of a scored row is not its exact score' % det)
            else:
                need(r[5] is None and r[6] is None, '%s: a row that is not scored carries a score' % det)
            rr.append((r[0], r[1], r[2], M5_REF_STATUS[r[4]], r[5]))
            counts[r[4]] = counts.get(r[4], 0) + 1
        need(len({x[:3] for x in rr}) == len(rr) == d.get('rows') == hdr.get('rows_in_csv'), '%s: duplicate keys or row counts that disagree' % det)
        need({k: v for k, v in as_dict(d.get('outcome_counts')).items() if v} == counts, '%s: the recorded outcome counts differ from the rows' % det)
        rows[sid] = rr
    return rows, {'class': M5_REFERENCE_CLASS, 'attempt_id': M5_ATTEMPT, 'signed_by': signer, 'signature_namespace': M5_EXPORT_NS,
                  'allowed_signers_sha256': M5_ALLOWED_SIGNERS_SHA256, 'files_sha256': sums, 'export_sha256sums_sha256': _sha(sums_bytes),
                  'wrapper_sha256': hdr['wrapper_sha256'], 'executor_source_closure_sha256': want_closure, 'training_runtime': want_rt}


def m5_our_rows(bundle, csv_path, csv_sha256=None):
    """Every CSV row through OUR scorer (FormulaArtifact.exact_rows: the adapter bridge that SHADOW inference uses), as exact
    rationals: [(episode, window_index, service, status, 'n/d' or None)]. Rows are read as acceptance/path1_adapter.py reads
    them: no label, split, arm or phase selects a row. Needs the model runtime (the block is a NumPy ArrayBlock).
    The CSV is read once. When csv_sha256 is given, the bytes that are scored must hash to it: the hash the caller checked
    against the inventory (and, for a candidate, against the export)."""
    import csv
    import io
    from . import models
    data = _read(csv_path)
    if csv_sha256 is not None and _sha(data) != csv_sha256:
        raise M5Refused('the features CSV read for scoring is not the file whose hash was checked')
    trust.research_import_path()                 # the ArrayBlock class lives in the custody-verified research sources
    feats = list(bundle.spec.features)
    X, ep, win, svc = [], [], [], []
    with io.TextIOWrapper(io.BytesIO(data), newline='') as fh:      # decoded and split into lines as open(csv_path, newline='') does
        rd = csv.reader(fh)
        head = next(rd)
        if head[:3] != ['episode_key', 'window_index', 'service']:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', 'features CSV join columns differ')
        pos = [head.index(f) for f in feats]
        for r in rd:
            ep.append(r[0])
            win.append(int(r[1]))
            svc.append(r[2])
            X.append([math.nan if r[p] == '' else float(r[p]) for p in pos])
    blk = models.block(X, feats, ep, win, svc, [[math.nan] * 3 for _ in X])
    return [(e, int(w), s, M5_OUR_STATUS.get(st, st), exact) for e, w, s, st, exact in bundle.scorer.exact_rows(blk)]


def m5_digest(rows):
    """(sha256 over the exact scores of the scored rows in (episode, service, window) order, number scored): the digest of
    acceptance/compare.py."""
    from fractions import Fraction
    h, n = hashlib.sha256(), 0
    for r in sorted(rows, key=lambda r: (r[0], r[2], r[1])):
        if r[3] == 'SCORED':
            f = Fraction(r[4])
            h.update(('%s/%s\n' % (f.numerator, f.denominator)).encode())
            n += 1
    return h.hexdigest(), n


def m5_compare(ours, ref, names=('our rows', 'the reference rows')):
    """ACCEPTANCE.md (a)4 over two row lists [(episode, window_index, service, status, 'p/q' or None)]. Aggregates only. A
    malformed row in either list is refused (M5Refused): see _m5_rows."""
    from fractions import Fraction
    a, b = _m5_rows(ours, names[0]), _m5_rows(ref, names[1])
    res = {'rows': len(a), 'reference_rows': len(b), 'key_mismatches': 0, 'status_mismatches': 0, 'n_scored': 0, 'within_tolerance': 0,
           'max_abs_diff': None, 'digest_ours': None, 'digest_reference': None, 'ok': False}
    if len(a) != len(b):
        return dict(res, key_mismatches=abs(len(a) - len(b)))
    tol, maxd, h1, h2 = Fraction(1, 10 ** 12), Fraction(0), hashlib.sha256(), hashlib.sha256()
    for x, y in zip(a, b):
        if x[:3] != y[:3]:
            res['key_mismatches'] += 1
        elif x[3] != y[3]:
            res['status_mismatches'] += 1
        elif y[3] == 'SCORED':
            fa, fb = x[4], y[4]
            maxd = max(maxd, abs(fa - fb))
            res['n_scored'] += 1
            res['within_tolerance'] += abs(fa - fb) <= tol
            h1.update(('%s/%s\n' % (fa.numerator, fa.denominator)).encode())
            h2.update(('%s/%s\n' % (fb.numerator, fb.denominator)).encode())
    res.update(max_abs_diff=float(maxd), digest_ours=h1.hexdigest(), digest_reference=h2.hexdigest())
    res['ok'] = res['key_mismatches'] == 0 and res['status_mismatches'] == 0 and res['n_scored'] > 0 and res['within_tolerance'] == res['n_scored']
    return res


def m5_agreement(csv_path=DEFAULT_CSV, streams=('M5-D01', 'M5-D02')):
    """IMPLEMENTATION AGREEMENT ONLY (ACCEPTANCE.md (b)): the scorer wired into this product, over every row of the custody
    features CSV, against the digest that the two independent Linux paths of 2026-11-17 agreed on. It shows that the wired
    code is that reviewed code path. It is NOT golden parity: nothing the training run recorded is compared, the parity
    record is not touched, and every M5 stream keeps abstaining."""
    specs, csv_sha = inventory.load(), common.sha256_file(csv_path)
    if csv_sha != specs['M1'].raw['training_dataset']['features_csv']['sha256']:
        raise common.TrustError('ARTIFACT_HASH_MISMATCH', 'features CSV differs from the inventory')
    recorded = {c['stream']: c for c in common.read_json(M5_INVESTIGATION)['comparison']}
    out = {'schema': 'odys.models.m5-implementation-agreement.v1', 'result_name': 'IMPLEMENTATION_AGREEMENT_ONLY',
           'statement': 'Not golden parity. No reference recorded by the training run was compared; M5 stays ABSTAIN.',
           'features_csv_sha256': csv_sha, 'adapter_sources_sha256': m5_adapter_closure(), 'source_git_sha': common.git_sha(),
           'produced_at': common.now_ts(), 'streams': {}}
    for sid in streams:
        b = trust.Bundle(specs[sid])
        if not b.ok:
            out['streams'][sid] = {'verdict': 'NOT_RUN', 'reason': b.reason, 'detail': b.detail}
            continue
        rows = m5_our_rows(b, csv_path, csv_sha)
        digest, n = m5_digest(rows)
        counts = {}
        for r in rows:
            counts[r[3]] = counts.get(r[3], 0) + 1
        want = recorded[sid]
        same = (digest == want['scored_exact_score_digest_path1'] == want['scored_exact_score_digest_path2']
                and n == want['n_scored'] and len(rows) == want['rows'])
        out['streams'][sid] = {'verdict': 'IMPLEMENTATION_AGREEMENT' if same else 'IMPLEMENTATION_DISAGREEMENT', 'rows': len(rows),
                               'n_scored': n, 'status_counts': counts, 'scored_exact_score_digest': digest,
                               'recorded_digest': want['scored_exact_score_digest_path1'], 'recorded_rows': want['rows'],
                               'recorded_n_scored': want['n_scored'], 'fitted_model_identity': specs[sid].raw['fitted_model_identity'],
                               'files_sha256': b.hashes}
    return out


def m5_control(path):
    """(rows, sha256 of the file) of a negative control: the row file acceptance/path2_reference.py writes with its
    perturbation argument, one JSON array [episode, window_index, service, status, 'p/q' or null] per line. Read once: the
    hash that goes into the entry is the hash of the bytes compared."""
    data = _read(path)
    rows = [tuple(r) if isinstance(r, list) else r for r in _jsonl(data, 'the negative control')]
    _m5_rows(rows, 'the negative control')
    return rows, _sha(data)


def m5_pass_problems(sid, e):
    """Why the numbers an entry records are not a PASS ([] = they are). This is the PASS rule, fixed before any result:
    ACCEPTANCE.md (a)4 (same rows, same status on every row, every scored row within the pre-fixed tolerance, equal exact
    digests) and (a)5 (a negative control that is a real test: a perturbed model over the same rows, with the same statuses
    and the same scored rows, of which at least one is beyond the tolerance). m5_candidate() says PASS only when this list
    is empty, and honoured() applies it again to whatever a parity record claims: a PASS that contradicts its own numbers,
    or was reached with a control that could not fail, counts for nothing."""
    def count(v):
        return type(v) is int and v >= 0

    kind, tol = TOLERANCE[sid]
    why, n, scored = [], e.get('n'), e.get('n_scored')
    if not (count(n) and count(scored) and 0 < scored <= n):
        why.append('n_scored is not a positive count within n')
    if not (count(e.get('key_mismatches')) and e['key_mismatches'] == 0):
        why.append('key_mismatches is not 0')
    if not (count(e.get('status_mismatches')) and e['status_mismatches'] == 0):
        why.append('status_mismatches is not 0')
    if not (count(scored) and count(e.get('within_tolerance')) and e['within_tolerance'] == scored):
        why.append('within_tolerance is not n_scored')
    digest = e.get('scored_exact_digest') if isinstance(e.get('scored_exact_digest'), dict) else {}
    if not (_hex64(digest.get('ours')) and digest.get('ours') == digest.get('reference')):
        why.append('the exact score digests are not one and the same sha256')
    if e.get('tolerance') != {'kind': kind, 'value': tol}:
        why.append('the tolerance is not the pre-fixed %s %r' % (kind, tol))
    if not (type(e.get('max_abs_diff')) in (int, float) and 0 <= e['max_abs_diff'] <= tol):
        why.append('max_abs_diff is not a number within the tolerance')
    control = e.get('negative_control') if isinstance(e.get('negative_control'), dict) else {}
    if control.get('agrees') is not False:
        why.append('the negative control does not disagree')
    if not (count(control.get('key_mismatches')) and control['key_mismatches'] == 0):
        why.append('the negative control is not over the same rows')
    if not (count(control.get('status_mismatches')) and control['status_mismatches'] == 0):
        why.append('the negative control does not have the same row statuses')
    if not (count(scored) and count(control.get('n_scored')) and control['n_scored'] == scored):
        why.append('the negative control does not cover the same scored rows')
    if not (count(control.get('n_scored')) and count(control.get('within_tolerance')) and control['within_tolerance'] < control['n_scored']):
        why.append('no scored row of the negative control is beyond the tolerance')
    if not _hex64(control.get('sha256')):
        why.append('the sha256 of the negative control file is not recorded')
    return why


def m5_candidate(export_dir, signer, negative_control, csv_path=DEFAULT_CSV, verify=verify_signed_bytes, control_sha256=None):
    """The CANDIDATE record for M5-D01 / M5-D02 from a signed training-host export, in memory; nothing is written.
    negative_control = {stream: rows of a deliberately perturbed model (acceptance/path2_reference.py with its perturbation
    argument)} and control_sha256 = {stream: sha256 of that row file}, both as m5_control() returns them.

    Status per stream, by ACCEPTANCE.md: PASS only when m5_pass_problems() finds nothing. FAIL when our rows do not agree
    with the reference, or when the control AGREES with it ((c): the same check must fail for a perturbed model).
    UNVERIFIED when our rows agree but the control proves nothing: none supplied, no file hash, other rows, other statuses."""
    csv_sha = common.sha256_file(csv_path)
    ref, prov = m5_reference(export_dir, csv_sha, signer, verify)
    specs, closure, results = inventory.load(), m5_adapter_closure(), {}
    for sid in ('M5-D01', 'M5-D02'):
        b = trust.Bundle(specs[sid])
        e = {'stream': sid, 'status': 'UNVERIFIED', 'reason': 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'n': 0, 'max_abs_diff': None,
             'tolerance': None, 'artifact_sha256': b.artifact_sha256}
        if not b.ok:
            results[sid] = dict(e, reason=b.reason, detail=b.detail)
            continue
        if sid not in (negative_control or {}):
            results[sid] = dict(e, detail='no negative control supplied (ACCEPTANCE.md (a)5): parity is not established')
            continue
        c = m5_compare(m5_our_rows(b, csv_path, csv_sha), ref[sid])
        neg = m5_compare(negative_control[sid], ref[sid], ('the negative control', 'the reference rows'))
        kind, tol = TOLERANCE[sid]
        e = dict(
            e, n=c['rows'], n_scored=c['n_scored'], key_mismatches=c['key_mismatches'], status_mismatches=c['status_mismatches'],
            within_tolerance=c['within_tolerance'], max_abs_diff=c['max_abs_diff'], tolerance={'kind': kind, 'value': tol},
            scored_exact_digest={'ours': c['digest_ours'], 'reference': c['digest_reference']},
            negative_control={'agrees': neg['ok'], 'key_mismatches': neg['key_mismatches'], 'status_mismatches': neg['status_mismatches'],
                              'n_scored': neg['n_scored'], 'within_tolerance': neg['within_tolerance'],
                              'sha256': (control_sha256 or {}).get(sid)},
            # exact identity bindings, all re-checked by honoured() at every start
            fitted_model_identity=specs[sid].raw['fitted_model_identity'], files_sha256=b.hashes, adapter_sources_sha256=closure,
            scoring_file=specs[sid].scoring_file, features_csv_sha256=csv_sha,
            recorded_scores_sha256=prov['files_sha256']['%s-REFERENCE-SCORES.jsonl' % sid], reference=prov,
            runtime={'python': common.python_version(), 'platform': common.platform_id(), 'packages': b.packages})
        why = m5_pass_problems(sid, e)
        what = 'Linux FormulaArtifact (adapter v1.3 bridge) vs the signed training-host reference export, all %d CSV rows' % c['rows']
        if not why:
            results[sid] = dict(e, status='PASS', reason=None, detail=what)
        elif not (c['ok'] and c['digest_ours'] == c['digest_reference']) or neg['ok']:
            results[sid] = dict(e, status='FAIL', reason='GOLDEN_VECTOR_PARITY_FAILED', detail='%s: %s' % (what, '; '.join(why)))
        else:
            results[sid] = dict(e, detail='%s: our rows agree, but parity is not established (ACCEPTANCE.md (a)5): %s' % (what, '; '.join(why)))
    return {'schema': 'odys.models.golden-parity.candidate.v1', 'produced_at': common.now_ts(), 'source_git_sha': common.git_sha(),
            'statement': 'CANDIDATE. Aggregates only. No runner honours it: that needs a signed adoption record binding each entry '
                         'and the signed export seal, both committed.',
            'export_sha256sums_sha256': prov['export_sha256sums_sha256'], 'streams': results}


def run_m5(export_dir, signer, out_path, negative_control, csv_path=DEFAULT_CSV, verify=verify_signed_bytes, control_sha256=None):
    """Write the CANDIDATE record of m5_candidate() to a new file. Never writes the committed parity record. A candidate
    unlocks nothing: see honoured()."""
    if os.path.realpath(out_path) == os.path.realpath(common.PARITY_FILE):
        raise M5Refused('the candidate must not be the committed GOLDEN-PARITY.json')
    if os.path.lexists(out_path):
        raise M5Refused('%s exists (write-once)' % out_path)
    rec = m5_candidate(export_dir, signer, negative_control, csv_path, verify, control_sha256)
    with open(out_path, 'x') as fh:
        json.dump(rec, fh, indent=1, sort_keys=True)
    return rec


def m5_adoption(path=None, verify=verify_signed_bytes):
    """The operator's adoption record, or None. It is trusted ONLY through its detached signature by a pinned signer; a
    record that merely claims a human decided is ignored. The record and its signature are read once each: the bytes that
    verify are the bytes parsed."""
    try:
        data, sig = m5_read_signed(path or M5_ADOPTION_FILE)
        ad = json.loads(data)
    except (OSError, ValueError):
        return None
    if not isinstance(ad, dict) or ad.get('schema') != M5_ADOPTION_SCHEMA or ad.get('decision') != 'ADOPT_M5_AUTHENTIC_PARITY':
        return None
    return ad if verify(data, sig, ad.get('decided_by'), M5_ADOPTION_NS) else None


def m5_adoption_differences(path, candidate):
    """For the operator, BEFORE signing: how the adoption record at `path` differs from `candidate`, the record m5_candidate()
    just recomputed from the export ([] = it names that export's SHA256SUMS and, for every stream it adopts, the hash of a
    recomputed PASS entry). The record need not be signed yet. This trusts nothing and unlocks nothing."""
    try:
        ad = json.loads(_read(path))
    except ValueError:
        ad = None
    if not isinstance(ad, dict) or ad.get('schema') != M5_ADOPTION_SCHEMA or ad.get('decision') != 'ADOPT_M5_AUTHENTIC_PARITY':
        raise M5Refused('%s is not an adoption record (schema %s, decision ADOPT_M5_AUTHENTIC_PARITY)' % (path, M5_ADOPTION_SCHEMA))
    if not isinstance(ad.get('decided_by'), str) or not re.fullmatch(M5_PRINCIPAL, ad['decided_by']):
        raise M5Refused('decided_by must be the principal name of the signer in the allowed-signers file')
    diffs = []
    if ad.get('export_sha256sums_sha256') != candidate['export_sha256sums_sha256']:
        diffs.append('export_sha256sums_sha256 is %r; the SHA256SUMS of this export hashes to %s' % (
            ad.get('export_sha256sums_sha256'), candidate['export_sha256sums_sha256']))
    streams = ad.get('streams') if isinstance(ad.get('streams'), dict) else {}
    if not streams:
        diffs.append('the record adopts no stream')
    for sid in sorted(streams):
        e, bound = candidate['streams'].get(sid), streams[sid] if isinstance(streams[sid], dict) else {}
        if e is None:
            diffs.append('%s is not an M5 stream' % sid)
        elif e['status'] != 'PASS':
            diffs.append('%s: the recomputed entry is %s, so there is nothing to adopt' % (sid, e['status']))
        elif bound.get('entry_sha256') != common.contracts().sha256_obj(e):
            diffs.append('%s: entry_sha256 is %r; the recomputed entry hashes to %s' % (sid, bound.get('entry_sha256'), common.contracts().sha256_obj(e)))
    return diffs


def m5_binding_problems(entry, bundle, adoption):
    """Why a formula-stream PASS is not honoured ([] = every link holds). All of these are required, and each is named when it
    fails:
      the operator's signed adoption binds this exact entry;
      the entry is for this stream, these artifact files, this fitted identity and this adapter code;
      the entry and the adoption name the same reference export by the sha256 of its SHA256SUMS;
      that SHA256SUMS is committed (M5_EXPORT_SEAL), hashes to that value, and its detached signature verifies for the
      principal the entry records, in the export namespace, against the pinned signers;
      the score file compared is the one those signed bytes list for this stream;
      the numbers the entry records are a PASS by the fixed rule (m5_pass_problems).
    The seal is read once and verified with verify_signed_bytes; there is no parameter that puts another verifier in its
    place. The runtime equality is checked by honoured() for every stream."""
    if not isinstance(adoption, dict):
        return ['no signed operator adoption record verifies']
    why, sid = [], bundle.spec.stream_id
    if entry.get('stream') != sid:
        why.append('the parity entry is for stream %r, not %s' % (entry.get('stream'), sid))
    streams = adoption.get('streams') if isinstance(adoption.get('streams'), dict) else {}
    bound = streams.get(sid)
    if not isinstance(bound, dict) or bound.get('entry_sha256') != common.contracts().sha256_obj(entry):
        why.append('the adoption record does not bind this exact parity entry')
    if not bundle.hashes or entry.get('files_sha256') != bundle.hashes:
        why.append('the artifact files differ from those parity was established for')
    if entry.get('fitted_model_identity') != bundle.spec.raw.get('fitted_model_identity'):
        why.append('the fitted model identity differs')
    try:
        closure = m5_adapter_closure()
    except (M5Refused, OSError):
        closure = None
    if closure is None or entry.get('adapter_sources_sha256') != closure:
        why.append('the adapter v1.3 sources differ from those parity was established for')
    ref = entry.get('reference') if isinstance(entry.get('reference'), dict) else {}
    if ref.get('class') != M5_REFERENCE_CLASS:
        why.append('the reference is not a training-host reference export')
    named = ref.get('export_sha256sums_sha256')
    if not (_hex64(named) and named == adoption.get('export_sha256sums_sha256')):
        why.append('the entry and the adoption record do not name one and the same export SHA256SUMS sha256')
    try:
        seal, sig = m5_read_signed(M5_EXPORT_SEAL, M5_EXPORT_SEAL_SIG)
    except OSError:
        seal = None
    if seal is None:
        why.append('the export seal is not committed (%s)' % os.path.basename(M5_EXPORT_SEAL))
    else:
        if _sha(seal) != named:
            why.append('the committed export SHA256SUMS is not the one the entry names')
        if not verify_signed_bytes(seal, sig, ref.get('signed_by'), M5_EXPORT_NS):
            why.append('the committed export SHA256SUMS carries no valid signature by the pinned signer the entry records')
        try:
            listed = m5_sums(seal).get('%s-REFERENCE-SCORES.jsonl' % sid)
        except M5Refused:
            listed = None
        if not (_hex64(listed) and listed == entry.get('recorded_scores_sha256')):
            why.append('the score file compared is not the one the signed export lists for this stream')
    return why + ['the recorded numbers are not a PASS: ' + w for w in m5_pass_problems(sid, entry)]


def golden_honoured(entry, bundle, adoption=None):
    """(ok, reason, detail): a PASS counts only for the same artifact bytes and the same runtime. For the formula streams
    (M5) every link of m5_binding_problems() must hold as well: a signed adoption of this exact entry, the committed and
    signed export seal, the score file that seal lists, and numbers that are a PASS by the fixed rule. Each start and each
    score() call checks all of it again."""
    if entry is None:
        return False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'no parity record for this stream'
    if entry['status'] == 'FAIL':
        return False, 'GOLDEN_VECTOR_PARITY_FAILED', 'parity FAIL: max abs diff %s, %s status mismatches' % (entry.get('max_abs_diff'), entry.get('status_mismatches'))
    if entry['status'] != 'PASS':
        return False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', entry.get('detail') or 'parity not established'
    if entry.get('artifact_sha256') != bundle.artifact_sha256:
        return False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'parity PASS was for different artifact bytes'
    rt = entry.get('runtime') or {}
    if rt.get('packages') != bundle.packages or rt.get('platform') != common.platform_id() or rt.get('python') != common.python_version():
        return False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'parity PASS was for runtime %s; this runtime is %s %s %s' % (
            rt, common.python_version(), common.platform_id(), bundle.packages)
    if bundle.spec.kind == 'FITTED_FORMULA':
        why = m5_binding_problems(entry, bundle, adoption if adoption is not None else m5_adoption())
        if why:
            return False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'M5 PASS not honoured: ' + '; '.join(why)
    return True, None, 'PASS n=%d max_abs_diff=%s tol=%s' % (entry['n'], entry['max_abs_diff'], entry['tolerance'])


# ---- M5_SHADOW_COMPUTATIONAL_PARITY: a SEPARATE evidence class, never historical golden-vector parity.
#      Evidence: the Ubuntu verification of 2026-11-24 against the independent synthetic reference package
#      M5-COMPUTATIONAL-REFERENCE-20261123 (184 invented cases, 1,276 rows): the package's own verifier over the adapter v1.3
#      bridge, and the integrated FormulaArtifact wrapper (models.py as of a9318433), both exact, with failing negative
#      controls. It says nothing about the lost training-time outputs, real-data accuracy or thresholds. It can stand in
#      for golden parity ONLY in front of SHADOW scoring of a stream without a threshold, ONLY when golden parity is
#      UNVERIFIED (a recorded golden FAIL is never overridden), and ONLY with a signed operator adoption in its own
#      namespace. Every value below was computed from the verified tree; a change of any of them needs new evidence.
M5_SC_CLASS = 'M5_SHADOW_COMPUTATIONAL_PARITY'
M5_SC_ADOPTION_SCHEMA = 'odys.m5.shadow-computational-adoption.v1'
M5_SC_DECISION = 'ADOPT_M5_SHADOW_COMPUTATIONAL_PARITY'
M5_SC_SCOPE = 'SHADOW_ONLY'
M5_SC_TOL = 1e-12
M5_SC_SOURCE_COMMIT = 'a9318433664b19ebacacda240ac210313c6b8b7b'     # the tree the evidence was produced from
M5_SC_PACKAGE_SHA256 = 'f8efd3bc5883a65feae9fe8b3c41773c9d1bd3d9a3e1a2493e7a8e0d3c4a8e76'
M5_SC_DIR = os.path.join(common.APP_DIR, 'parity', 'm5-shadow-computational')
M5_SC_EVIDENCE_FILES = ('VERIFICATION-RECORD.json', 'm5-computational-ubuntu.json', 'wrapper-result.json', 'wrapper_check.py')
M5_SC_EVIDENCE_SHA256SUMS = 'c9a6e5a3a312fa229d32fb7663d28eb5b0aca9041133fa2eb7d702c5cb780add'
M5_SC_ADOPTION_FILE = os.path.join(common.APP_DIR, 'parity', 'M5-SHADOW-COMPUTATIONAL-ADOPTION.json')
M5_SC_SCORER_FILE = os.path.join(common.APP_DIR, 'odys_models', 'models.py')
M5_SC_SCORER_SHA256 = '14fe68407880c05879a7f2ee4c9b309607e5bffa1ee07aea2b84681cd145ef7a'     # the wrapper that was verified
M5_SC_ADAPTER_CLOSURE = 'd97a00a2d211e98f660be4a514a9ef8e40b18aabd860d63abfb7cfdae0a3b8db'
M5_SC_STREAMS = {
    'M5-D01': {'detector': 'D01', 'fitted_model_identity': 'aee193f862b855749241390372b84510d2c1a5eff201a20043cb5deba765d89a',
               'features_sha256': 'c8b672cdeec4369f3414fa688b0252ab35903c363c66c0bee3ce97a7d3b7281e',
               'files_sha256': {'M5-D01-FITTED-MODEL.json': '02a2050cab35481a0fbf3bf2a0ece3a11963318872afbeaa38d7a693aa62af7d',
                                'M5-D01-FIXED-BASELINE.json': '16053201574694bddad9396d13cd6f88836571b5ed4c2680e7da24be142d3e49',
                                'M5-D01-NORMALIZATION-PROVENANCE.json': '6665d91cc690927cb518a1963f9b2714a6796cf8401a9f5311b1d6c95f743076',
                                'M5-D01-NORMALIZATION-STATE.json': 'f3214689089b613a14ea6edf2e1cc029696f3316b813537cc363669bd0ced754'}},
    'M5-D02': {'detector': 'D02', 'fitted_model_identity': '899910200edb601e61b7774e4344ea19bf3cb01f888dbc574f1336f2c7bd15d8',
               'features_sha256': 'c175edb165ca214bd70bec50a0208ef4462f23aa405c4e3d768e3ee429280bf4',
               'files_sha256': {'M5-D02-FITTED-MODEL.json': 'ca3b6c2e60aca86a9ddce7a657f2f5fe3512c0137ac1dcc55cbf81ba1cfa471e',
                                'M5-D02-FIXED-BASELINE.json': '30a759d12114e9c07306d4273a1e67de8158f35c0d68023bef70d18ae7ad5043',
                                'M5-D02-NORMALIZATION-PROVENANCE.json': '6665d91cc690927cb518a1963f9b2714a6796cf8401a9f5311b1d6c95f743076',
                                'M5-D02-NORMALIZATION-STATE.json': '34957b1d7082b433522c6df366e716a2b46d212fc3fa191eb3360bbdc9964432'}}}
# Replay of evidence recorded BEFORE the shadow adoption (apps/odys-demo/replay_campaign.py --m5-gate recorded): this variable
# can only CLOSE the class (M5 then abstains exactly as it did when the outputs were recorded); no value opens anything.
M5_SC_REPLAY_ENV = 'ODYS_REPLAY_M5_SHADOW_GATE'
M5_SC_REPLAY_CLOSED = 'CLOSED_AS_RECORDED'
M5_SC_POSITIVE = ['quiet_zero', 'saturated_exact_capacity', 'correct_column_permutation', 'row_permutation']
M5_SC_PASS_PREFIX = M5_SC_CLASS + ' (SHADOW scoring only;'      # the start of the one detail a pass of this class returns
# what every score record of this class says about itself (odys.model.score.v1 parity_evidence.limitations)
M5_SC_LIMITATIONS = ['Synthetic computational agreement with an independent reference (184 invented cases); NOT historical golden-vector parity, which remains UNVERIFIED',
                     'No claim about the lost training-time outputs, real-data accuracy, calibration or thresholds; M5 has no threshold',
                     'TRAINING_WINDOW_ALIGNMENT_UNVERIFIED: Factory V2 window 0 is the start of OBSERVING, Day 9 training window 0 the baseline start; their equivalence for the model, and live feature generation, are not established',
                     'SHADOW only: no verdict, decision authority, remediation or production use']


def m5_sc_runtime():
    """The runtime identity in the form the evidence records it (verify.py): it must be the runtime that scores."""
    import platform
    import sys
    try:
        import numpy
        npv = numpy.__version__
    except ImportError:
        npv = None
    return {'machine': platform.machine(), 'numpy': npv, 'platform': sys.platform, 'python': sys.version}


def m5_sc_evidence():
    """({file name: parsed JSON, 'files_sha256': {name: sha256}}, None) for the committed evidence, or (None, why). SHA256SUMS
    is read once, must hash to the pin and list exactly the evidence files; each file is read once and the bytes that hash
    right are the bytes parsed."""
    try:
        sums = _read(os.path.join(M5_SC_DIR, 'SHA256SUMS'))
    except OSError:
        return None, 'the shadow computational evidence is not committed (%s)' % os.path.relpath(M5_SC_DIR, common.APP_DIR)
    if _sha(sums) != M5_SC_EVIDENCE_SHA256SUMS:
        return None, 'the evidence SHA256SUMS is not the pinned one'
    listed = {}
    for line in sums.decode('ascii', 'replace').splitlines():
        h, sep, name = line.partition('  ')
        if not (sep and _hex64(h) and name not in listed):
            return None, 'malformed evidence SHA256SUMS line'
        listed[name] = h
    if set(listed) != set(M5_SC_EVIDENCE_FILES):
        return None, 'the evidence SHA256SUMS does not list exactly %s' % list(M5_SC_EVIDENCE_FILES)
    docs = {}
    for name in M5_SC_EVIDENCE_FILES:
        try:
            data = _read(os.path.join(M5_SC_DIR, name))
        except OSError:
            return None, 'evidence file %s is missing' % name
        if _sha(data) != listed[name]:
            return None, 'evidence file %s differs from its SHA256SUMS line' % name
        if name.endswith('.json'):
            try:
                docs[name] = json.loads(data)
            except ValueError:
                return None, 'evidence file %s is not JSON' % name
            if not isinstance(docs[name], dict):
                return None, 'evidence file %s is not an object' % name
    docs['files_sha256'] = listed
    return docs, None


def _d(x, *path):
    """x[path...], or None as soon as a level is not an object."""
    for k in path:
        x = x.get(k) if isinstance(x, dict) else None
    return x


def m5_sc_pass_problems(sid, docs):
    """Why the committed evidence is not a computational PASS for this stream ([] = it is). The rule is fixed and reads only
    the numbers the evidence records: zero status and exact-score mismatches, every binary64 error within 1e-12, every
    normalization cell equal, the positive controls held, every negative control failed, on this runtime."""
    pin = M5_SC_STREAMS[sid]
    det, ident, why = pin['detector'], pin['fitted_model_identity'], []

    def pos(v):
        return type(v) is int and v > 0

    def zero(v):
        return type(v) is int and v == 0

    def small(v):
        return type(v) in (int, float) and 0 <= v <= M5_SC_TOL

    rec, ver, wr = docs['VERIFICATION-RECORD.json'], docs['m5-computational-ubuntu.json'], docs['wrapper-result.json']
    if rec.get('evidence_class') != M5_SC_CLASS or ver.get('evidence_class') != M5_SC_CLASS:
        why.append('the record or the verifier output does not name the evidence class')
    if any(doc.get('historical_golden_parity') is not False for doc in (rec, ver, wr)):
        why.append('the evidence does not state historical_golden_parity false')
    if _d(rec, 'reference_package', 'sha256') != M5_SC_PACKAGE_SHA256:
        why.append('the evidence is not for the approved reference package')
    if rec.get('source_commit') != M5_SC_SOURCE_COMMIT:
        why.append('the verification record is not for source %s' % M5_SC_SOURCE_COMMIT)
    if _d(rec, 'fitted_model_identities', sid) != ident:
        why.append('the verification record is for another fitted model identity')
    if rec.get('files_sha256') != {n: docs['files_sha256'][n] for n in M5_SC_EVIDENCE_FILES if n != 'VERIFICATION-RECORD.json'}:
        why.append('the verification record does not bind the evidence files beside it')
    live = m5_sc_runtime()
    if rec.get('runtime') != live or ver.get('runtime') != live:
        why.append('the evidence was produced on runtime %s; this runtime is %s' % (ver.get('runtime'), live))
    if not (_hex64(ver.get('feature_order_sha256')) and ver.get('feature_order_sha256') == rec.get('feature_order_sha256')):
        why.append('the verifier output and the record do not name one 68-column feature schema')
    # the supplied verifier, over the adapter v1.3 bridge
    v = _d(ver, 'detectors', det) or {}
    if ver.get('result') != 'M5-COMPUTATIONAL-REFERENCE-READY' or v.get('model_identity') != ident:
        why.append('the verifier did not pass for this fitted model identity')
    if not (zero(v.get('status_mismatches')) and zero(v.get('exact_score_mismatches')) and pos(v.get('scored_rows'))
            and pos(v.get('normalization_cells_checked')) and small(v.get('max_absolute_score_error'))):
        why.append('the verifier comparison is not exact')
    if v.get('positive_controls') != M5_SC_POSITIVE:
        why.append('the verifier positive controls are not the fixed set')
    nc = v.get('negative_controls') or {}
    if not (nc.get('changed_parameter_identity_rejected') is True and pos(nc.get('changed_parameter_rows_beyond_tolerance'))
            and pos(nc.get('misordered_feature_rows_beyond_tolerance'))):
        why.append('a verifier negative control did not fail')
    # the integrated wrapper, over the same vectors
    w = _d(wr, 'detectors', sid) or {}
    ids = w.get('identities') or {}
    if wr.get('result') != 'PASS' or [ids.get(k) for k in ('artifact', 'inventory', 'rebuilt', 'reference_spec')] != [ident] * 4:
        why.append('the wrapper did not pass for this fitted model identity')
    if not (_hex64(ids.get('normalization_state')) and ids.get('normalization_state') == _d(rec, 'normalization_state_sha256', sid)):
        why.append('the normalization state identity is not bound')
    c = w.get('m5_compare') or {}
    if not (c.get('ok') is True and zero(c.get('key_mismatches')) and zero(c.get('status_mismatches')) and pos(c.get('n_scored'))
            and c.get('within_tolerance') == c.get('n_scored') and pos(c.get('rows')) and c.get('rows') == c.get('reference_rows')
            and _hex64(c.get('digest_ours')) and c.get('digest_ours') == c.get('digest_reference') and small(c.get('max_abs_diff'))):
        why.append('the wrapper comparison is not exact')
    if not (zero(w.get('status_mismatches_raw_adapter')) and zero(w.get('exact_score_mismatches')) and zero(w.get('normalization_mismatches'))
            and pos(w.get('normalization_cells_checked')) and small(w.get('max_abs_binary64_error'))):
        why.append('the wrapper statuses, scores or normalization are not exact')
    if w.get('positive_controls') != {'column_permutation_same_result': True, 'row_order_reversed_same_result': True}:
        why.append('a wrapper positive control did not hold')
    n = w.get('negative_controls') or {}
    mis = n.get('misordered_values') or {}
    if not (mis.get('ok') is False and pos(mis.get('beyond_tolerance'))
            and str(n.get('tampered_coefficient_constructor', '')).startswith('REFUSED BUNDLE_TRUST_FAILED')
            and str(n.get('missing_feature_column', '')).startswith('REFUSED')
            and str(n.get('score_gate', '')).startswith('CLOSED')):
        why.append('a wrapper negative control did not fail')
    return why


def m5_sc_entry(bundle):
    """The live binding a shadow computational adoption names by its sha256: this stream, its fitted identity, feature list,
    artifact files, adapter and wrapper code, runtime, evidence and reference package, computed from what would score."""
    try:
        closure = m5_adapter_closure()
    except (M5Refused, OSError):
        closure = None
    try:
        scorer = common.sha256_file(M5_SC_SCORER_FILE)
    except OSError:
        scorer = None
    return {'evidence_class': M5_SC_CLASS, 'scope': M5_SC_SCOPE, 'historical_golden_parity': False, 'stream': bundle.spec.stream_id,
            'fitted_model_identity': bundle.spec.raw.get('fitted_model_identity'),
            'features_sha256': common.contracts().sha256_obj(list(bundle.spec.features)), 'files_sha256': dict(bundle.hashes or {}),
            'adapter_sources_sha256': closure, 'scorer_source_sha256': scorer, 'runtime': m5_sc_runtime(),
            'evidence_sha256sums_sha256': M5_SC_EVIDENCE_SHA256SUMS, 'reference_package_sha256': M5_SC_PACKAGE_SHA256}


def m5_sc_binding_problems(bundle, entry):
    """Why what would score is not what the evidence was produced for ([] = it is)."""
    pin, why = M5_SC_STREAMS[bundle.spec.stream_id], []
    if entry['fitted_model_identity'] != pin['fitted_model_identity']:
        why.append('the fitted model identity is not the frozen identity')
    if entry['features_sha256'] != pin['features_sha256']:
        why.append('the feature schema or order differs')
    if not entry['files_sha256'] or entry['files_sha256'] != pin['files_sha256']:
        why.append('the artifact or normalization files differ from those verified')
    if entry['adapter_sources_sha256'] != M5_SC_ADAPTER_CLOSURE:
        why.append('the adapter v1.3 sources differ from those verified')
    if entry['scorer_source_sha256'] != M5_SC_SCORER_SHA256:
        why.append('the FormulaArtifact wrapper source differs from the one verified')
    if (getattr(bundle.spec, 'threshold', None) or {}).get('defined') is not False:
        why.append('the stream has a threshold: this class admits only scores that cannot carry a verdict')
    return why


def m5_sc_adoption_problems(ad):
    """Why a (signed or still unsigned) record is not a shadow computational adoption by its fields ([] = it is one)."""
    if not isinstance(ad, dict):
        return ['the adoption record is not a JSON object']
    why = []
    if ad.get('schema') != M5_SC_ADOPTION_SCHEMA or ad.get('decision') != M5_SC_DECISION:
        why.append('schema/decision are not %s / %s' % (M5_SC_ADOPTION_SCHEMA, M5_SC_DECISION))
    if ad.get('scope') != M5_SC_SCOPE or ad.get('historical_golden_parity') is not False:
        why.append('the record does not limit itself to scope %s with historical_golden_parity false' % M5_SC_SCOPE)
    if ad.get('evidence_sha256sums_sha256') != M5_SC_EVIDENCE_SHA256SUMS or ad.get('reference_package_sha256') != M5_SC_PACKAGE_SHA256:
        why.append('the record does not name the pinned evidence and reference package')
    if not (isinstance(ad.get('decided_by'), str) and re.fullmatch(M5_PRINCIPAL, ad['decided_by'])):
        why.append('decided_by is not a principal name')
    if not isinstance(ad.get('streams'), dict) or not ad['streams'] or not set(ad['streams']) <= set(M5_SC_STREAMS):
        why.append('the record adopts no stream, or a stream that is not M5-D01/M5-D02')
    return why


def m5_sc_adoption():
    """(the operator's shadow computational adoption, None); (None, None) when no record exists; or (None, why). Trusted only
    through its detached signature by a pinned signer in M5_SC_NS (verify_signed_bytes; no other verifier can be given);
    the record and its signature are read once each and the bytes that verify are the bytes parsed."""
    try:
        data, sig = m5_read_signed(M5_SC_ADOPTION_FILE)
    except OSError:
        return None, None
    try:
        ad = json.loads(data)
    except ValueError:
        return None, 'the adoption record is not JSON'
    why = m5_sc_adoption_problems(ad)
    if why:
        return None, '; '.join(why)
    if not verify_signed_bytes(data, sig, ad['decided_by'], M5_SC_NS):
        return None, 'the adoption record carries no valid %s signature by a pinned signer' % M5_SC_NS
    return ad, None


def m5_sc_adoption_state():
    """One line for operator reports: is the COMMITTED shadow adoption in force, as the gate reads it. Read-only; it decides
    nothing (the gate is honoured())."""
    ad, why = m5_sc_adoption()
    if ad is not None:
        return 'ADOPTED: the committed record verifies for %s; M5 scores in SHADOW only' % ad['decided_by']
    return 'NOT ADOPTED: %s' % (why or 'no signed record is committed')


def m5_shadow_computational(entry, bundle, golden):
    """`golden` (what golden_honoured returned for `entry`) unless this stream may score in SHADOW under
    M5_SHADOW_COMPUTATIONAL_PARITY. Consulted only for a FITTED_FORMULA stream whose golden record has no entry or an entry
    whose status is exactly UNVERIFIED: a golden FAIL, a misspelled status, or a golden PASS that is refused (a contradiction
    the golden gate reports) is never stood in for. With no adoption record the golden result is returned unchanged. Every link is re-checked at every call: signed adoption -> evidence bytes -> PASS rule -> live
    binding -> the adopted entry_sha256. A pass names its class and never claims golden parity."""
    ok, reason, detail = golden
    sid = bundle.spec.stream_id
    if os.environ.get(M5_SC_REPLAY_ENV) == M5_SC_REPLAY_CLOSED:
        return golden                       # a historical-compatibility replay: the gate state the recording had
    if (ok or reason != 'GOLDEN_VECTOR_PARITY_UNVERIFIED' or bundle.spec.kind != 'FITTED_FORMULA' or sid not in M5_SC_STREAMS
            or not (entry is None or (isinstance(entry, dict) and entry.get('status') == 'UNVERIFIED'))):
        return golden
    ad, why = m5_sc_adoption()
    if ad is None and why is None:
        return golden
    problems = [why] if why else []
    if not problems:
        docs, why = m5_sc_evidence()
        problems = [why] if why else m5_sc_pass_problems(sid, docs)
    if not problems:
        entry = m5_sc_entry(bundle)
        problems = m5_sc_binding_problems(bundle, entry)
        if _d(ad, 'streams', sid, 'entry_sha256') != common.contracts().sha256_obj(entry):
            problems.append('the adoption record does not bind this exact entry (%s)' % common.contracts().sha256_obj(entry))
    if problems:
        return False, reason, '%s; %s not honoured: %s' % (detail, M5_SC_CLASS, '; '.join(problems))
    return True, None, ('%s synthetic computational agreement, NOT historical golden-vector parity; '
                        'golden parity remains UNVERIFIED: %s): evidence %s, reference package %s' % (
                            M5_SC_PASS_PREFIX, detail, M5_SC_EVIDENCE_SHA256SUMS[:12], M5_SC_PACKAGE_SHA256[:12]))


def m5_sc_provenance(result):
    """The odys.model.score.v1 parity_evidence of a stream whose gate result `result` (ok, reason, detail) is a pass of
    M5_SHADOW_COMPUTATIONAL_PARITY, or None (every other result, golden passes included). The runner puts it on every SCORED
    record of that stream, so that no consumer can present such a score as golden-verified."""
    ok, _, detail = result
    if not (ok and isinstance(detail, str) and detail.startswith(M5_SC_PASS_PREFIX)):
        return None
    return {'class': M5_SC_CLASS, 'historical_golden_parity': False, 'scope': M5_SC_SCOPE,
            'evidence_sha256sums_sha256': M5_SC_EVIDENCE_SHA256SUMS, 'reference_package_sha256': M5_SC_PACKAGE_SHA256,
            'limitations': list(M5_SC_LIMITATIONS)}


def honoured(entry, bundle, adoption=None):
    """(ok, reason, detail): the parity gate that the runner and FormulaArtifact.require_parity call. golden_honoured() and,
    only for an M5 stream whose golden parity is UNVERIFIED, the separate M5_SHADOW_COMPUTATIONAL_PARITY class. `adoption` is
    the GOLDEN adoption, for tests only; the shadow computational adoption is only ever read from its committed file."""
    golden = golden_honoured(entry, bundle, adoption)
    try:
        return m5_shadow_computational(entry, bundle, golden)
    except Exception as e:      # a check that cannot run is a refusal, never a pass
        ok, reason, detail = golden
        return golden if ok else (False, reason, '%s; %s check failed: %s' % (detail, M5_SC_CLASS, type(e).__name__))


def load_record(path=None):
    path = path or common.PARITY_FILE
    if not os.path.isfile(path):
        return {}
    return common.read_json(path).get('streams', {})
