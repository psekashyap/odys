"""Input allowlist (rule I, ground-truth blinding). Every Brain input is opened through open_input().

Allowed inputs, by kind:
  brainview  a file named brainview.json or <name>.brainview.json  (arena.brainview.v1, Brain-safe), or
             <name>.brainview-5s.json (the evidence pack's BRAIN_5S view, arena.brainview.v1; SI3 S1)
  index      a file named BRAIN-INDEX.json                          (episode ids and hashes only)
  score      a *.json file inside a score directory given by the caller (odys.model.score.v1; checked after load)
  authority  MODEL-AUTHORITY.json or MODEL-AUTHORITY.<name>.json        (odys.model-authority.v1 levels only; authority.py)
  authority-log  MODEL-AUTHORITY-CHANGES.jsonl  (read by authority.pin() alone: every entry verified, the last entry's
             authority_after_sha256 the provenance of the levels file it pins; never a decision input)
Any path whose components or name belong to the evaluator side is refused, whatever its kind.
"""
import os
import re

from .common import Refused

KINDS = {
    'brainview': re.compile(r'^(?:(?:[A-Za-z0-9][A-Za-z0-9._-]*\.)?brainview|[A-Za-z0-9][A-Za-z0-9._-]*\.brainview-5s)\.json$'),
    'index': re.compile(r'^BRAIN-INDEX\.json$'),
    'score': re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]*\.json$'),
    'authority': re.compile(r'^MODEL-AUTHORITY(?:\.[A-Za-z0-9_-]+)?\.json$'),
    'authority-log': re.compile(r'^MODEL-AUTHORITY-CHANGES\.jsonl$'),
}
# Path components that hold evaluator truth, private research or result documents (never Brain inputs).
FORBIDDEN_DIRS = frozenset(('evaluator', 'journal', 'disclosures', 'dataset', 'datasets', 'manifests', 'day9',
                            'factory-v2', 'odys-research-assets', 'custody', 'c13-sealing', 'lifecycle', 'truth'))
# File names that are evaluator-side whatever directory they sit in.
FORBIDDEN_NAME_RE = re.compile(r'(?i)(^EPISODE\.json$|truth|outcome|SCENARIOS|EVALUATOR|lifecycle|journal|disposition|'
                               r'label|evidence_pack|\.tsv$)')

OPENED = []  # audit trail of every input this process opened (path, kind)


def check(path, kind):
    """The real path if `path` is an allowed input of `kind`; Refused otherwise."""
    if kind not in KINDS:
        raise Refused('unknown input kind %r' % kind)
    real = os.path.realpath(path)
    name = os.path.basename(real)
    parts = set(real.split(os.sep))
    bad = sorted(parts & FORBIDDEN_DIRS)
    if bad:
        raise Refused('input %s is under an evaluator-side directory %s (rule I)' % (path, bad))
    if FORBIDDEN_NAME_RE.search(name):
        raise Refused('input %s has an evaluator-side name (rule I)' % path)
    if not KINDS[kind].match(name):
        raise Refused('input %s is not an allowed %s file name' % (path, kind))
    return real


def open_input(path, kind):
    """Open an allowed Brain input for binary reading (records it in OPENED)."""
    real = check(path, kind)
    fh = open(real, 'rb')
    OPENED.append((real, kind))
    return fh


def read_input(path, kind):
    with open_input(path, kind) as fh:
        return fh.read()


def list_dir(path, kind):
    """Sorted allowed input files of `kind` in a directory (others are skipped and reported)."""
    real = os.path.realpath(path)
    if set(real.split(os.sep)) & FORBIDDEN_DIRS:
        raise Refused('directory %s is evaluator-side (rule I)' % path)
    ok, skipped = [], []
    for n in sorted(os.listdir(real)):
        p = os.path.join(real, n)
        if not os.path.isfile(p):
            continue
        try:
            check(p, kind)
            ok.append(p)
        except Refused as e:
            skipped.append(str(e))
    return ok, skipped
