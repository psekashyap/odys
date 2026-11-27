#!/usr/bin/env python3
"""Verify the public pin ledger of an ODYS export, docs/PUBLIC-IDENTITIES.json (stdlib).

  python3 -I -B tools/check/public_identities.py verify [--repo DIR] [--ledger PATH]

An export differs from the private source in some files (public fixtures, substituted values, and the pins re-made to
match them). The ledger names each such file with its public sha256 and the transformation classes that made it, and
the export's frozen paths with their public Git object ids. These are the identities of the export, NOT those of any
private release. Checked here, each problem on its own line:

  - the schema, and a NOTICE that says the identities are not those of the private release;
  - every listed file is a regular file of the export (not a link, not outside it, not the ledger itself) whose sha256 is
    the listed one, with at least one known class;
  - frozen_paths equal the entries of the export's frozen-paths file exactly (same paths, same object ids; that HEAD
    holds them is `pin_census.py frozen`'s check);
  - every frozen_paths_removed entry has a reason, is absent from the export and is not in the frozen-paths file;
  - the counts the ledger states, for files, frozen paths, removed paths and per class, are the real ones; `added` (files
    the export has and the private source has not) cannot be told from the export alone and is only bounded by `files`.

Exit: 0 the ledger holds | 1 a problem was found | 2 usage error.
"""
import argparse
import hashlib
import json
import os
import re
import stat
import sys

SCHEMA = 'odys.public-identities.v1'
LEDGER = 'docs/PUBLIC-IDENTITIES.json'
CLASSES = ('overlay', 'substitution', 're-pin', 'regenerated', 'export-integrity')
KEYS = {'schema', 'NOTICE', 'frozen_paths_file', 'frozen_paths', 'frozen_paths_removed', 'files', 'counts'}
NOTICE = 'not the identities of the private release'
OID = re.compile(r'^[0-9a-f]{40}$')
SHA = re.compile(r'^[0-9a-f]{64}$')


def safe_rel(p):
    """Whether p is a relative, normalized path that stays inside the export."""
    return isinstance(p, str) and bool(p) and not os.path.isabs(p) and os.path.normpath(p) == p and not p.startswith('..') and '\0' not in p


def sha256(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for block in iter(lambda: f.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def read_listing(path):
    """({path: oid}, [problem]) from a frozen-paths file in the form pin_census.py reads."""
    got, why = {}, []
    with open(path) as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line or line.startswith('#'):
                continue
            parts = line.split(None, 1)
            if len(parts) != 2 or not OID.match(parts[0]):
                why.append('%s:%d is not "<git object id> <path>"' % (path, n))
            elif parts[1] in got:
                why.append('%s:%d lists %s twice' % (path, n, parts[1]))
            else:
                got[parts[1]] = parts[0]
    return got, why


def problems(repo, ledger=LEDGER):
    """([problem], summary) for the ledger of the export at repo."""
    lpath = os.path.join(repo, ledger)
    try:
        with open(lpath) as f:
            led = json.load(f)
    except (OSError, ValueError) as e:
        return ['the ledger %s cannot be read as JSON (%s)' % (ledger, type(e).__name__)], None
    if not isinstance(led, dict):
        return ['the ledger %s is not a JSON object' % ledger], None
    why = []
    if led.get('schema') != SCHEMA:
        why.append('schema is %r, not %s' % (led.get('schema'), SCHEMA))
    if sorted(set(KEYS) - set(led)):
        why.append('missing key(s): %s' % ', '.join(sorted(set(KEYS) - set(led))))
    if sorted(set(led) - set(KEYS)):
        why.append('unknown key(s): %s' % ', '.join(sorted(set(led) - set(KEYS))))
    if not isinstance(led.get('NOTICE'), str) or NOTICE not in led['NOTICE'].lower():
        why.append('the NOTICE does not say that these are %s' % NOTICE)
    files = led.get('files')
    frozen = led.get('frozen_paths')
    removed = led.get('frozen_paths_removed')
    counts = led.get('counts')
    for key, v in (('files', files), ('frozen_paths', frozen), ('frozen_paths_removed', removed), ('counts', counts)):
        if not isinstance(v, dict):
            why.append('%s is not an object' % key)
    if any(not isinstance(v, dict) for v in (files, frozen, removed, counts)):
        return why, None
    root = os.path.realpath(repo)
    per_class = dict.fromkeys(CLASSES, 0)
    for p, rec in sorted(files.items()):
        if not safe_rel(p):
            why.append('files: %r is not a normalized relative path inside the export' % (p,))
            continue
        if p == ledger:
            why.append('files: the ledger lists itself')
            continue
        if not isinstance(rec, dict) or set(rec) != {'sha256', 'classes'}:
            why.append('files: %s is not {"sha256": ..., "classes": [...]}' % p)
            continue
        cls = rec['classes']
        if not isinstance(cls, list) or not cls or len(set(cls)) != len(cls) or any(c not in CLASSES for c in cls):
            why.append('files: %s has classes %r; each file has one or more distinct of %s' % (p, cls, ', '.join(CLASSES)))
        else:
            for c in cls:
                per_class[c] += 1
        full = os.path.join(repo, p)
        try:
            st = os.lstat(full)
        except OSError:
            why.append('files: %s is absent from the export' % p)
            continue
        if not stat.S_ISREG(st.st_mode) or not os.path.realpath(full).startswith(root + os.sep):
            why.append('files: %s is not a regular file inside the export' % p)
            continue
        if not isinstance(rec['sha256'], str) or not SHA.match(rec['sha256']):
            why.append('files: %s has no 64-hex sha256' % p)
        elif sha256(full) != rec['sha256']:
            why.append('files: %s does not have the listed sha256' % p)
    fpf = led.get('frozen_paths_file')
    listing = {}
    if not safe_rel(fpf):
        why.append('frozen_paths_file %r is not a relative path inside the export' % (fpf,))
    else:
        try:
            listing, lwhy = read_listing(os.path.join(repo, fpf))
            why += lwhy
        except OSError as e:
            why.append('the frozen-paths file %s cannot be read (%s)' % (fpf, type(e).__name__))
    for p, oid in sorted(frozen.items()):
        if not isinstance(oid, str) or not OID.match(oid):
            why.append('frozen_paths: %s has no 40-hex git object id' % p)
    if listing or frozen:
        for p in sorted(set(frozen) - set(listing)):
            why.append('frozen_paths: %s is in the ledger but not in %s' % (p, fpf))
        for p in sorted(set(listing) - set(frozen)):
            why.append('frozen_paths: %s is in %s but not in the ledger' % (p, fpf))
        for p in sorted(set(listing) & set(frozen)):
            if listing[p] != frozen[p]:
                why.append('frozen_paths: %s has another object id in the ledger than in %s' % (p, fpf))
    if not frozen:
        why.append('frozen_paths is empty: an export keeps some frozen paths')
    for p, reason in sorted(removed.items()):
        if not safe_rel(p):
            why.append('frozen_paths_removed: %r is not a normalized relative path' % (p,))
            continue
        if not isinstance(reason, str) or not reason.strip():
            why.append('frozen_paths_removed: %s has no reason' % p)
        if os.path.lexists(os.path.join(repo, p)):
            why.append('frozen_paths_removed: %s is present in the export' % p)
        if p in listing or p in frozen:
            why.append('frozen_paths_removed: %s is still a frozen path' % p)
    real = {'files': len(files), 'frozen_paths': len(frozen), 'frozen_paths_removed': len(removed)}
    real.update(per_class)
    for k, v in sorted(counts.items()):
        if k == 'added':
            if not isinstance(v, int) or isinstance(v, bool) or not 0 <= v <= len(files):
                why.append('counts: added is %r, not a number of the %d listed files' % (v, len(files)))
        elif isinstance(v, dict):
            for c, n in sorted(v.items()):
                if c in real and n != real[c]:
                    why.append('counts: %s.%s is %r, the ledger holds %d' % (k, c, n, real[c]))
                elif c not in real:
                    why.append('counts: %s.%s counts nothing this verifier knows' % (k, c))
        elif k not in real:
            why.append('counts: %s counts nothing this verifier knows' % k)
        elif v != real[k]:
            why.append('counts: %s is %r, the ledger holds %d' % (k, v, real[k]))
    return why, real


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    v = sub.add_parser('verify')
    v.add_argument('--repo', default='.')
    v.add_argument('--ledger', default=LEDGER)
    a = ap.parse_args(argv)
    why, real = problems(a.repo, a.ledger)
    for w in why:
        print('PUBLIC IDENTITIES: %s' % w)
    if why:
        print('public identities: %d problem(s)' % len(why))
        return 1
    print('public identities: %d file(s) as listed, %d frozen path(s) equal to the listing, %d removed frozen path(s) absent'
          % (real['files'], real['frozen_paths'], real['frozen_paths_removed']))
    return 0


if __name__ == '__main__':
    sys.exit(main())
