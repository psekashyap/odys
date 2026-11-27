"""Shared helpers: timestamps, hashing and the contracts module (read-only import from contracts/)."""
import calendar
import hashlib
import os
import re
import sys
import time

APP_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
REPO_ROOT = os.path.dirname(os.path.dirname(APP_DIR))
CONTRACTS_DIR = os.path.join(REPO_ROOT, 'contracts')
if CONTRACTS_DIR not in sys.path:
    sys.path.insert(0, CONTRACTS_DIR)
import odys_contracts as contracts  # noqa: E402  (contracts/ is read-only to this lane)

_TS_RE = re.compile(r'(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(\.\d+)?Z')
_BASE_CACHE = {}


class Refused(RuntimeError):
    """The Brain refuses to proceed (bad input hash, forbidden path, invalid record...)."""


def ts(s):
    """RFC 3339 UTC timestamp (any fractional precision) -> float epoch seconds."""
    m = _TS_RE.fullmatch(s)
    if not m:
        raise ValueError('not a UTC timestamp: %r' % (s,))
    base = m.group(1)
    sec = _BASE_CACHE.get(base)
    if sec is None:
        sec = calendar.timegm(time.strptime(base, '%Y-%m-%dT%H:%M:%S'))
        if len(_BASE_CACHE) < 200000:
            _BASE_CACHE[base] = sec
    return sec + (float(m.group(2)) if m.group(2) else 0.0)


def iso(t):
    """Epoch seconds -> RFC 3339 UTC with millisecond precision (deterministic)."""
    ms = int(round(t * 1000))
    return time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(ms // 1000)) + '.%03dZ' % (ms % 1000)


def sha256_bytes(b):
    return hashlib.sha256(b).hexdigest()


def sha256_obj(obj):
    return contracts.sha256_obj(obj)


def r6(x):
    return round(float(x), 6)
