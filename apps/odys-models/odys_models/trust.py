"""Bundle trust: artifact hashes against SIX-STREAM-INVENTORY.json, research source hashes against
CUSTODY-MANIFEST.tsv, runtime pins against research/ml5/ML2B/manifests/pip-freeze.txt, then load.

Order (each step only after the previous passed): file hashes -> source hashes -> pins -> load. Pickles are
unpickled only after their hash verified, and only by the model venv's interpreter.
"""
import glob
import importlib.metadata
import os
import sys

from . import common
from .inventory import SUPPORT_FILES

PIN_PACKAGES = ('numpy', 'scipy', 'scikit-learn', 'xgboost', 'joblib', 'threadpoolctl', 'pandas')
RESEARCH_SRC = ('research/ml5/ML2A/src', 'research/ml5/ML2B/src', 'research/ml5/ML2C/src', 'research/ml5/ML4/src')


def pinned_versions(path=None):
    out = {}
    with open(path or common.PIP_FREEZE) as fh:
        for line in fh:
            name, sep, ver = line.strip().partition('==')
            if sep:
                out[name.lower()] = ver
    return {p: out.get(p) for p in PIN_PACKAGES}


def installed_versions():
    out = {}
    for p in PIN_PACKAGES:
        try:
            out[p] = importlib.metadata.version(p)
        except importlib.metadata.PackageNotFoundError:
            out[p] = None
    return out


def check_pins(spec, installed=None, pinned=None):
    """{package: version} actually in use, or TrustError(RUNTIME_PIN_MISMATCH)."""
    if not spec.needs_numpy:
        return {}
    installed = installed_versions() if installed is None else installed
    pinned = pinned_versions() if pinned is None else pinned
    bad = ['%s %s (pinned %s)' % (p, installed.get(p) or 'not installed', pinned[p]) for p in PIN_PACKAGES if installed.get(p) != pinned[p]]
    if bad:
        raise common.TrustError('RUNTIME_PIN_MISMATCH', '%s interpreter %s: %s' % (spec.stream_id, sys.executable, '; '.join(bad)))
    return {p: installed[p] for p in PIN_PACKAGES}


def verify_files(spec):
    """{file name: sha256} for every file the stream's adapter reads, or TrustError(ARTIFACT_HASH_MISMATCH)."""
    out = {}
    for name in (spec.scoring_file,) + SUPPORT_FILES[spec.stream_id]:
        ent = spec.file_entry(name)
        path = spec.file_path(name)
        if not os.path.isfile(path):
            raise common.TrustError('ARTIFACT_HASH_MISMATCH', '%s missing' % ent['repo_path'])
        got = common.sha256_file(path)
        if got != ent['sha256']:
            raise common.TrustError('ARTIFACT_HASH_MISMATCH', '%s sha256 %s != inventory %s' % (ent['repo_path'], got[:16], ent['sha256'][:16]))
        if ent['repo_path'] in spec.primary and spec.primary[ent['repo_path']] != got:
            raise common.TrustError('ARTIFACT_HASH_MISMATCH', '%s differs from primary_artifacts' % ent['repo_path'])
        out[name] = got
    return out


_SRC_OK = False


def research_import_path():
    """Verify every research source file the pickled detectors import, then put the trees on sys.path."""
    global _SRC_OK
    if not _SRC_OK:
        n = 0
        for d in RESEARCH_SRC:
            for p in sorted(glob.glob(os.path.join(common.MODEL_ROOT, d, '**', '*.py'), recursive=True)):
                common.verify_custody(p)
                n += 1
        if n == 0:
            raise common.TrustError('BUNDLE_TRUST_FAILED', 'no research source files found')
        for d in RESEARCH_SRC:
            p = os.path.join(common.MODEL_ROOT, d)
            if p not in sys.path:
                sys.path.insert(0, p)
        _SRC_OK = True


class Bundle:
    """A verified, loaded stream: artifact identity, packages and the scorer object (or the failure)."""

    def __init__(self, spec):
        self.spec = spec
        self.ok, self.reason, self.detail = False, None, None
        self.hashes, self.packages, self.scorer = {}, {}, None
        self.artifact_sha256 = None
        try:
            self.hashes = verify_files(spec)
            self.artifact_sha256 = self.hashes[spec.scoring_file]
            if spec.needs_numpy:
                research_import_path()
            self.packages = check_pins(spec)
            from . import models    # numpy-dependent streams import their runtime only here
            self.scorer = models.load(spec)
            self.ok = True
        except common.TrustError as e:
            self.reason, self.detail = e.reason, e.detail
        except Exception as e:      # a load failure after verification is a trust failure, with the exact error
            self.reason, self.detail = 'BUNDLE_TRUST_FAILED', '%s load failed: %s: %s' % (spec.stream_id, type(e).__name__, str(e)[:300])

    @property
    def artifact(self):
        ent = self.spec.file_entry(self.spec.scoring_file)
        return {'path': ent['repo_path'], 'sha256': self.artifact_sha256 or ent['sha256'], 'inventory_sha256': ent['sha256'],
                'hash_verified': bool(self.artifact_sha256 and self.artifact_sha256 == ent['sha256'])}
