"""Install the model artifacts from a path into the model root, each file verified against the committed manifest (stdlib).

The model artifacts (frozen detectors, fitted formulas, normalization state, the inventory and custody manifests, the
research source the pickled detectors import, the computational evidence of M5) are private data: they are never in the
repository. What the repository holds is apps/odys-models/model-artifacts.json, the content hash of every file the model
runtime reads, keyed by its repository path. Installing copies each listed file from a source tree laid out like the
private research checkout into the model root (common.MODEL_ROOT, default ~/.odys/models, outside every checkout), and
only when every listed file is present in the source and hashes to the committed value. Any mismatch refuses the whole
install: nothing is copied. A file that is already installed with the right hash is left as it is.

  python3 -I -B apps/odys-models/odys_models/install.py install --from <tree> [--to <model root>]
  python3 -I -B apps/odys-models/odys_models/install.py status [--to <model root>]
  python3 -I -B apps/odys-models/odys_models/install.py manifest --from <tree> [--out FILE]   # on the host that holds them

`manifest` writes the manifest for the files a source tree holds (it is how model-artifacts.json is produced: run it on
the host that holds the artifacts and commit its output). It reads the tree's own SIX-STREAM-INVENTORY.json and
CUSTODY-MANIFEST.tsv and refuses a file whose bytes differ from what those name, so the committed hashes are the custody
hashes. It never copies an artifact.
"""
import csv
import glob
import json
import os
import shutil
import sys
import tempfile

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from odys_models import common  # noqa: E402
else:
    from . import common

SCHEMA = 'odys.models.artifact-manifest.v1'
MANIFEST = os.path.join(common.APP_DIR, 'model-artifacts.json')
INVENTORY_REL = 'research/manifests/SIX-STREAM-INVENTORY.json'
CUSTODY_REL = 'research/manifests/CUSTODY-MANIFEST.tsv'
# custody-tracked research files the runtime reads: the frozen artifacts and runtime pins (ml5), the research source the
# detectors import (ml5/*/src, the M5 adapter), and the pinned feature builder (day9-rich-v0077/code)
CUSTODY_PREFIXES = ('research/manifests/', 'research/ml5/', 'research/datasets/day9-rich-v0077/code/')
# files outside the custody manifest that travel with the artifacts, each hash-checked by the code that reads it
EXTRA_GLOBS = ('docs/odys-integration/m5-export/m5_reference_export.py',
               'docs/odys-integration/m5-export/acceptance/M5-PARITY-INVESTIGATION.json',
               'apps/odys-models/parity/m5-shadow-computational/*')


class Refused(Exception):
    pass


def load_manifest(path=None):
    """{repository path: sha256} of the committed manifest. Refused when it is not one."""
    path = path or MANIFEST
    try:
        m = common.read_json(path)
    except (OSError, ValueError) as e:
        raise Refused('the artifact manifest %s cannot be read (%s)' % (path, type(e).__name__)) from None
    files = m.get('files') if isinstance(m, dict) else None
    if not isinstance(files, dict) or m.get('schema') != SCHEMA:
        raise Refused('%s is not an %s manifest' % (path, SCHEMA))
    for rel, sha in files.items():
        if not _safe_rel(rel) or not (isinstance(sha, str) and len(sha) == 64 and all(c in '0123456789abcdef' for c in sha)):
            raise Refused('manifest entry %r: not a relative path with a sha256' % (rel,))
    return files


def _safe_rel(rel):
    """A relative path inside a tree: no absolute path, no '..', no empty part."""
    if not isinstance(rel, str) or not rel or rel.startswith('/') or '\\' in rel:
        return False
    return all(part not in ('', '.', '..') for part in rel.split('/'))


def _inside(path, root):
    path, root = os.path.realpath(path), os.path.realpath(root)
    return path == root or path.startswith(root + os.sep)


def check_tree(source, files):
    """[(repository path, problem)] of a source tree against the manifest ([] = every listed file is present and right)."""
    problems = []
    for rel in sorted(files):
        p = os.path.join(source, rel)
        if os.path.islink(p) or not os.path.isfile(p):
            problems.append((rel, 'MISSING'))
        elif common.sha256_file(p) != files[rel]:
            problems.append((rel, 'HASH_MISMATCH'))
    return problems


def status(dest=None, manifest=None):
    """The installed state: {'model_root', 'files', 'ok', 'missing', 'mismatched', 'ready'}."""
    dest = dest or common.MODEL_ROOT
    try:
        files = load_manifest(manifest)
    except Refused as e:
        return {'model_root': dest, 'files': 0, 'ok': 0, 'missing': [], 'mismatched': [], 'ready': False, 'refused': str(e)}
    problems = check_tree(dest, files)
    missing = [r for r, why in problems if why == 'MISSING']
    bad = [r for r, why in problems if why == 'HASH_MISMATCH']
    return {'model_root': dest, 'files': len(files), 'ok': len(files) - len(problems), 'missing': missing, 'mismatched': bad,
            'ready': bool(files) and not problems, 'refused': None if files else 'the committed manifest lists no artifact yet'}


def install(source, dest=None, manifest=None, log=print):
    """Copy every manifest file from `source` to `dest`, all or nothing. Returns the report; raises Refused."""
    dest = os.path.abspath(os.path.expanduser(dest or common.MODEL_ROOT))
    source = os.path.abspath(os.path.expanduser(source))
    files = load_manifest(manifest)
    if not files:
        raise Refused('the committed manifest %s lists no artifact yet: produce it on the host that holds the artifacts '
                      '(`install.py manifest --from <tree>`) and commit it' % os.path.relpath(manifest or MANIFEST, common.REPO))
    if not os.path.isdir(source):
        raise Refused('%s is not a directory (extract the artifact export first)' % source)
    if _inside(dest, common.REPO):
        raise Refused('the model root %s is inside this checkout: artifacts are never placed where they could be committed' % dest)
    problems = check_tree(source, files)
    if problems:
        for rel, why in problems[:20]:
            log('  %-13s %s' % (why, rel))
        raise Refused('%d of %d artifact files are missing or differ from the committed manifest: nothing was installed' % (
            len(problems), len(files)))
    copied = kept = 0
    for rel in sorted(files):
        target = os.path.join(dest, rel)
        if os.path.isfile(target) and not os.path.islink(target) and common.sha256_file(target) == files[rel]:
            kept += 1
            continue
        os.makedirs(os.path.dirname(target), mode=0o755, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=os.path.dirname(target), prefix='.install-')
        os.close(fd)
        try:
            shutil.copyfile(os.path.join(source, rel), tmp)
            if common.sha256_file(tmp) != files[rel]:        # the bytes written are the bytes checked
                raise Refused('%s changed while it was copied' % rel)
            os.chmod(tmp, 0o444)
            os.replace(tmp, target)
        finally:
            if os.path.exists(tmp):
                os.unlink(tmp)
        copied += 1
    after = status(dest, manifest)
    return {'model_root': dest, 'files': len(files), 'copied': copied, 'already_installed': kept, 'ready': after['ready']}


def _custody(source):
    try:
        with open(os.path.join(source, CUSTODY_REL), newline='') as fh:
            return {r['repo_path']: r['sha256'] for r in csv.DictReader(fh, delimiter='\t')}
    except (OSError, KeyError) as e:
        raise Refused('%s cannot be read from %s (%s)' % (CUSTODY_REL, source, type(e).__name__)) from None


def build_manifest(source):
    """{repository path: sha256} of every file a source tree holds that the runtime reads, each cross-checked against the
    tree's own custody manifest and inventory. Refused on any disagreement."""
    source = os.path.abspath(os.path.expanduser(source))
    custody = _custody(source)
    files = {}
    for rel, sha in custody.items():
        if rel.startswith(CUSTODY_PREFIXES):
            p = os.path.join(source, rel)
            if not os.path.isfile(p):
                raise Refused('%s is in the custody manifest but not in %s' % (rel, source))
            got = common.sha256_file(p)
            if got != sha:
                raise Refused('%s differs from its custody hash' % rel)
            files[rel] = got
    files[CUSTODY_REL] = common.sha256_file(os.path.join(source, CUSTODY_REL))
    inv = common.read_json(os.path.join(source, INVENTORY_REL))
    files[INVENTORY_REL] = common.sha256_file(os.path.join(source, INVENTORY_REL))
    for s in inv.get('streams', []):
        for ent in list((s.get('all_files') or {}).values()) + list(s.get('primary_artifacts') or []):
            rel = ent['repo_path']
            p = os.path.join(source, rel)
            if not os.path.isfile(p) or common.sha256_file(p) != ent['sha256']:
                raise Refused('%s (stream %s) is missing or differs from the inventory' % (rel, s.get('stream')))
            files[rel] = ent['sha256']
    for pattern in EXTRA_GLOBS:
        for p in sorted(glob.glob(os.path.join(source, pattern))):
            if os.path.isfile(p) and not os.path.islink(p):
                files[os.path.relpath(p, source)] = common.sha256_file(p)
    return files


def write_manifest(source, out=None):
    files = build_manifest(source)
    doc = {'schema': SCHEMA,
           'statement': ('Content hashes of the model artifacts the model runtime reads, by repository path. Data hashes only: '
                         'no artifact is in the repository. `odys setup --models <path>` installs exactly these files into '
                         'the model root and refuses any that differ.'),
           'files': dict(sorted(files.items()))}
    text = json.dumps(doc, indent=1, sort_keys=True) + '\n'
    with open(out or MANIFEST, 'w') as fh:
        fh.write(text)
    return doc


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    a1 = sub.add_parser('install')
    a1.add_argument('--from', dest='source', required=True)
    a1.add_argument('--to', dest='dest')
    a2 = sub.add_parser('status')
    a2.add_argument('--to', dest='dest')
    a3 = sub.add_parser('manifest')
    a3.add_argument('--from', dest='source', required=True)
    a3.add_argument('--out')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'install':
            r = install(a.source, a.dest)
            print('installed %d of %d artifact files into %s (%d already there); ready: %s' % (
                r['copied'], r['files'], r['model_root'], r['already_installed'], r['ready']))
            return 0
        if a.cmd == 'status':
            s = status(a.dest)
            print(json.dumps(s, indent=1, sort_keys=True))
            return 0 if s['ready'] else 3
        doc = write_manifest(a.source, a.out)
        print('%d files listed in %s' % (len(doc['files']), a.out or MANIFEST))
        return 0
    except Refused as e:
        print('refused: %s' % e, file=sys.stderr)
        return 2


if __name__ == '__main__':
    sys.exit(main())
