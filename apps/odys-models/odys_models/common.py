"""Paths, hashing, timestamps, the shared contracts module and custody verification (stdlib only)."""
import csv
import datetime
import hashlib
import importlib.util
import json
import os
import platform
import subprocess
import sys

sys.dont_write_bytecode = True

APP_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
REPO = os.path.dirname(os.path.dirname(APP_DIR))
MODEL_ROOT_ENV = 'ODYS_MODEL_ROOT'
DEFAULT_MODEL_ROOT = '~/.odys/models'


def model_root():
    """The directory the model artifacts are read from. It is laid out like the private research checkout: the files are
    at their repository paths (research/..., apps/odys-models/parity/..., docs/odys-integration/m5-export/...), so every
    path an inventory, custody manifest or parity record names resolves under it unchanged.

    $ODYS_MODEL_ROOT when set; else this checkout when it holds research/ (the private research tree); else
    ~/.odys/models, where `odys setup --models <path>` installs the hash-verified artifacts (outside the repository, so
    no model artifact can be committed)."""
    env = os.environ.get(MODEL_ROOT_ENV)
    if env:
        return os.path.abspath(os.path.expanduser(env))
    if os.path.isdir(os.path.join(REPO, 'research', 'manifests')):
        return REPO
    return os.path.abspath(os.path.expanduser(DEFAULT_MODEL_ROOT))


MODEL_ROOT = model_root()
INVENTORY = os.path.join(MODEL_ROOT, 'research', 'manifests', 'SIX-STREAM-INVENTORY.json')
CUSTODY_MANIFEST = os.path.join(MODEL_ROOT, 'research', 'manifests', 'CUSTODY-MANIFEST.tsv')
PIP_FREEZE = os.path.join(MODEL_ROOT, 'research', 'ml5', 'ML2B', 'manifests', 'pip-freeze.txt')
CONTRACTS_PY = os.path.join(REPO, 'contracts', 'odys_contracts.py')
# regenerated on the host that scores (parity.py): a PASS counts only for the runtime it was established in
PARITY_DIR = os.path.join(MODEL_ROOT, 'apps', 'odys-models', 'parity')
PARITY_FILE = os.path.join(PARITY_DIR, 'GOLDEN-PARITY.json')
DEFAULT_VENV_PYTHON = os.path.expanduser('~/odys-venvs/models/bin/python')


class TrustError(Exception):
    """A verification failure with a contract reason code."""

    def __init__(self, reason, detail):
        super().__init__('%s: %s' % (reason, detail))
        self.reason, self.detail = reason, detail


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as fh:
        for block in iter(lambda: fh.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def rel(path):
    """A model-root file's repository path (the key of the custody manifest and the inventory)."""
    return os.path.relpath(os.path.abspath(path), MODEL_ROOT)


_CUSTODY = None


def custody_hashes():
    """{repo_path: sha256} of every Git-tracked research file (CUSTODY-MANIFEST.tsv)."""
    global _CUSTODY
    if _CUSTODY is None:
        with open(CUSTODY_MANIFEST, newline='') as fh:
            _CUSTODY = {r['repo_path']: r['sha256'] for r in csv.DictReader(fh, delimiter='\t')}
    return _CUSTODY


def verify_custody(path):
    """Raise TrustError unless a research file's bytes equal its custody-manifest hash."""
    rp = rel(path)
    want = custody_hashes().get(rp)
    if want is None:
        raise TrustError('BUNDLE_TRUST_FAILED', '%s is not in CUSTODY-MANIFEST.tsv' % rp)
    got = sha256_file(path)
    if got != want:
        raise TrustError('BUNDLE_TRUST_FAILED', '%s sha256 %s != custody %s' % (rp, got[:16], want[:16]))
    return got


def load_module(name, path, verify=True):
    """Import one file as a module after verifying its custody hash; never writes bytecode."""
    if verify:
        verify_custody(path)
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


_CONTRACTS = None


def contracts():
    """The shared contracts module (validation, canonical JSON, seal). Read-only use."""
    global _CONTRACTS
    if _CONTRACTS is None:
        _CONTRACTS = load_module('odys_contracts', CONTRACTS_PY, verify=False)
    return _CONTRACTS


def seal(record):
    return contracts().seal(record)


def check(record):
    """Problems of one record under the shared contracts (empty list = valid)."""
    return contracts().problems(record)


# ---------------------------------------------------------------- timestamps (integer nanoseconds, UTC)
def parse_ts_ns(s):
    base, _, frac = s.rstrip('Z').partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc)
    ns = int(t.timestamp()) * 1_000_000_000
    if frac:
        ns += int((frac + '000000000')[:9])
    return ns


def format_ts_ns(ns):
    sec, frac = divmod(ns, 1_000_000_000)
    base = datetime.datetime.fromtimestamp(sec, tz=datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S')
    return base + ('.%09dZ' % frac if frac else 'Z')


def now_ts():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


# ---------------------------------------------------------------- runtime identity
def git_sha():
    try:
        out = subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True, timeout=10)
        sha = out.stdout.strip()
        if len(sha) == 40:
            return sha
    except (OSError, subprocess.SubprocessError):
        pass
    return '0' * 40


def platform_id():
    return '%s-%s' % (sys.platform, platform.machine())


def python_version():
    return platform.python_version()


def read_json(path):
    with open(path) as fh:
        return json.load(fh)
