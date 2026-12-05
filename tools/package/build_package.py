"""Build the downloadable ODYS package from one commit (stdlib + git; deterministic).

The package is `git archive` of a committed tree, never the working tree, so it holds exactly what the commit holds and
nothing local (no evidence, no store, no keys, no node_modules, no venvs, no build output). It leaves out, by path:

  research/   the private research custody (model artifacts, datasets, manifests). Without it the six SHADOW streams
              report NOT_SCOREABLE; DEMO and REPLAY need none of it. Its publication needs a rights review.

The archive is reproducible: git archive fixes every member's mtime to the commit time and the order to the tree's, and
gzip is run without a name or timestamp (-n). Next to it: PACKAGE.json (source commit and tree, exclusions, file count,
archive sha256, the modes and what each needs) and SHA256SUMS.

    python3 -I -B tools/package/build_package.py --out DIR [--rev HEAD]
DIR must not exist inside a Git checkout, a Factory store or sealed evidence (`odys package` judges it). This builds a
local file only; it publishes nothing.
"""
import argparse
import gzip
import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
EXCLUDE = {'research': 'private research custody (model artifacts, datasets): M1-M5 report NOT_SCOREABLE without it; '
                       'DEMO and REPLAY do not need it; publication needs a rights review'}
MODES = {
    'DEMO': 'Mission Control on the labelled synthetic records in this package (odys setup; odys demo). No store, lab, key, research data or network after setup.',
    'REPLAY': 'Replays and Mission Control on sealed Factory evidence you hold (ODYS_FACTORY_STORE and recorded post-seal outputs). Nothing is live.',
    'SHADOW': 'Model scores and Brain decisions computed on sealed views, never acted on. M1-M5 need the private research custody, absent here.',
    'LIVE': 'Bounded episodes on disposable kind clusters that odys creates and owns (odys setup; odys up; odys run). It needs Docker and kind, and reaches no other cluster.',
    'QUALIFIED': 'Only where a record says Q2 ADMIT with a passing qualification protocol. None exists.',
    'NOT QUALIFIED': 'Every episode today: Q2 REFUSE (no prospective registration, healthy control, split or blind evaluation).',
}


def git(*a, binary=False):
    p = subprocess.run(['git', '-C', REPO] + list(a), capture_output=True, check=True)
    return p.stdout if binary else p.stdout.decode().strip()


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--out', required=True)
    ap.add_argument('--rev', default='HEAD')
    a = ap.parse_args(argv)
    commit = git('rev-parse', '--verify', a.rev + '^{commit}')
    tree = git('rev-parse', commit + '^{tree}')
    name = 'odys-%s' % commit[:12]
    paths = ['.'] + [':(exclude)%s' % p for p in sorted(EXCLUDE)]
    tar = git('archive', '--format=tar', '--prefix=%s/' % name, commit, '--', *paths, binary=True)
    members = [m for m in tarfile.open(fileobj=io.BytesIO(tar)).getmembers() if m.isfile()]
    for m in members:
        top = m.name.split('/', 2)[1] if m.name.count('/') >= 1 else ''
        if top in EXCLUDE:
            sys.exit('build_package: %s was not excluded' % m.name)
    buf = io.BytesIO()
    with gzip.GzipFile(filename='', mode='wb', fileobj=buf, compresslevel=9, mtime=0) as gz:
        gz.write(tar)
    data = buf.getvalue()
    out = os.path.abspath(a.out)
    os.makedirs(out, exist_ok=False)
    arc = os.path.join(out, name + '.tar.gz')
    with open(arc, 'wb') as f:
        f.write(data)
    digest = hashlib.sha256(data).hexdigest()
    manifest = {'schema': 'odys.package.v1', 'name': name, 'source_commit': commit, 'source_tree': tree,
                'archive': os.path.basename(arc), 'archive_sha256': digest, 'files': len(members),
                'excluded': EXCLUDE, 'modes': MODES,
                'install': ['tar -xzf %s.tar.gz' % name, 'cd %s' % name, './odys setup', './odys demo'],
                'publication': 'local package only: publishing it is the operator\'s decision (docs/odys-integration/PUBLICATION-CANDIDATE.md)'}
    mp = os.path.join(out, 'PACKAGE.json')
    with open(mp, 'w') as f:
        json.dump(manifest, f, indent=1, sort_keys=True)
        f.write('\n')
    with open(mp, 'rb') as f:
        mh = hashlib.sha256(f.read()).hexdigest()
    with open(os.path.join(out, 'SHA256SUMS'), 'w') as f:
        f.write('%s  %s\n%s  PACKAGE.json\n' % (digest, os.path.basename(arc), mh))
    print('%s  %d files from %s (research/ excluded)\n%s' % (arc, len(members), commit[:12], digest))
    return 0


if __name__ == '__main__':
    sys.exit(main())
