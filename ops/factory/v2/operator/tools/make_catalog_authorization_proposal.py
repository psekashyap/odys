"""Generate a CATALOG-AUTH-<n> PROPOSAL (integrator tool; it writes a PROPOSAL, never an authorization).

  python3 -I -B make_catalog_authorization_proposal.py --store <store> --n <n> --scenario KEY=BUDGET/COOLDOWN_S [...] \
      --out <store>/proposals/CATALOG-AUTH-<n>.PROPOSED.json
  python3 -I -B make_catalog_authorization_proposal.py --store <store> --check <store>/proposals/CATALOG-AUTH-<n>.PROPOSED.json

The proposal binds, from the store as it is now (read-only): the installed release (releases/CANDIDATE.json revision, id,
file sha256), the committed catalog of that release (ops/factory/v2/catalog/CATALOG-<rev8>.json; catalog.validate must
pass), the lab scope's runtime image (must equal the catalog's), the cluster of the release's unexpired human FACTORY_LAB
authorization (context + kube-system uid), and the adopted policy (path + sha256). Every scenario is named explicitly with
an integer launch budget >= 1 and cooldown >= 0 s. There are no defaults: the operator chooses N and cooldown. Only catalog
entries with status SUPPORTED are accepted. The provider opt-in is never part of it.

The approver, the validity window and the decision text are '<...>' placeholders. operator/60-adopt-catalog-authorization.sh
fills them. Output is deterministic (no timestamp): --check reads the scenarios from the given proposal, regenerates, and
exits 0 only on identical bytes. That way a proposal whose release, catalog, image, cluster or policy is no longer current
is refused. --out is write-once 0444 (O_EXCL).
"""
import argparse
import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.abspath(os.path.join(HERE, '..', '..', '..')))   # ops/factory
from v2 import catalog, common  # noqa: E402

SCEN_RE = re.compile(r'^([A-Za-z0-9-]+)=([0-9]+)/([0-9]+)$')


class Refused(ValueError):
    pass


def proposal(store, n, scenarios):
    if not (isinstance(n, int) and 1 <= n <= 999999):
        raise Refused('--n must be 1..999999')
    cand, cand_sha = catalog.installed(store)
    rev = (cand.get('source') or {}).get('revision')
    why = catalog.validate(rev)
    if why:
        raise Refused('catalog: %s' % '; '.join(why))
    cat = common.read_json(catalog.catalog_path(rev))
    scope = catalog.lab_scope(store) or {}
    img = cat['release']['runtime_image']
    if (scope.get('runtime_image') or {}).get('digest') != img['digest']:
        raise Refused('the lab scope image %s is not the catalog release image %s' % ((scope.get('runtime_image') or {}).get('digest'), img['digest']))
    cluster = None
    for p in sorted(os.listdir(os.path.join(store, 'approved'))):
        if not p.startswith('LAB-RELEASE-%s-' % cand.get('release_id')):
            continue
        r = common.read_json(os.path.join(store, 'approved', p))
        if r.get('operator_is_human') is True and (r.get('release') or {}).get('candidate_sha256') == cand_sha:
            cluster = {'context': (r.get('cluster') or {}).get('context'), 'uid': (r.get('cluster') or {}).get('kube_system_uid')}
    if not cluster or not (cluster['context'] and cluster['uid']):
        raise Refused('no human FACTORY_LAB authorization of the installed release names a cluster context and uid')
    pol = catalog.adopted_policy(store)
    if not pol:
        raise Refused('no adopted policy')
    if not scenarios:
        raise Refused('name at least one --scenario KEY=BUDGET/COOLDOWN_S (no defaults)')
    sc = {}
    for k, (b, c) in sorted(scenarios.items()):
        e = cat['entries'].get(k)
        if not e:
            raise Refused('%s is not a catalog scenario (%s)' % (k, ', '.join(catalog.SCENARIOS)))
        if e['status'] != catalog.SUPPORTED:
            raise Refused('%s is %s on this release (%s): it cannot be authorized' % (k, e['status'], e.get('reason_class')))
        if not (isinstance(b, int) and b >= 1 and isinstance(c, int) and c >= 0):
            raise Refused('%s: launch budget >= 1 and cooldown >= 0 are required' % k)
        sc[k] = {'launch_budget': b, 'cooldown_s': c, 'contract_sha256': e['contract_sha256'],
                 'provider_consent_required': e['provider_consent']['required']}
    doc = {'schema': catalog.AUTH_SCHEMA, 'decision': catalog.AUTH_DECISION, 'authorization_id': 'CATALOG-AUTH-%d' % n,
           'catalog': {'path': os.path.relpath(catalog.catalog_path(rev), catalog.REPO), 'sha256': catalog._sha_file(catalog.catalog_path(rev)),
                       'release_revision': rev},
           'release': {'release_id': cand.get('release_id'), 'revision': rev, 'candidate_sha256': cand_sha},
           'runtime_image': img, 'cluster': cluster,
           'policy': {'path': os.path.relpath(pol, store), 'sha256': catalog._sha_file(pol)},
           'scenarios': sc,
           'approver': '<APPROVER>', 'approver_is_human': True, 'approved_at': '<APPROVED_AT>',
           'valid_from': '<VALID_FROM>', 'valid_until': '<VALID_UNTIL>', 'decision_text': '<DECISION>',
           'recorded_by': '<RECORDED_BY>',
           'prospective': 'budgets count only uses of THIS record (catalog-uses/<its sha256>/); no earlier lift, lane, D-2, '
                          'LAB-SCOPE, release or campaign record is reactivated or re-counted',
           'provider_consent': 'never supplied: F07/F08/F09/QW-1v2 still need --provider-opt-in <operator> per invocation',
           'proposal_note': 'PROPOSAL generated by operator/tools/make_catalog_authorization_proposal.py. NOT adopted. Adoption '
                            'is human-only: ops/factory/v2/operator/60-adopt-catalog-authorization.sh.'}
    return (json.dumps(doc, indent=1, sort_keys=True) + '\n').encode()


def main(argv=None):
    ap = argparse.ArgumentParser(prog='make_catalog_authorization_proposal')
    ap.add_argument('--store', required=True)
    ap.add_argument('--n', type=int)
    ap.add_argument('--scenario', action='append', default=[], metavar='KEY=BUDGET/COOLDOWN_S')
    g = ap.add_mutually_exclusive_group(required=True)
    g.add_argument('--out')
    g.add_argument('--check')
    a = ap.parse_args(argv)
    try:
        if a.check:
            got = open(a.check, 'rb').read()
            p = json.loads(got)
            n = int(re.match(r'^CATALOG-AUTH-([0-9]+)$', p.get('authorization_id', '')).group(1))
            sc = {k: (v.get('launch_budget'), v.get('cooldown_s')) for k, v in (p.get('scenarios') or {}).items()}
            data = proposal(os.path.abspath(a.store), n, sc)
            if got != data:
                raise Refused('%s is not the generated proposal for the store as it is now (sha256 %s, generated %s)' % (
                    a.check, hashlib.sha256(got).hexdigest(), hashlib.sha256(data).hexdigest()))
            print('proposal bytes verified: sha256 %s' % hashlib.sha256(data).hexdigest())
            return 0
        sc = {}
        for s in a.scenario:
            m = SCEN_RE.match(s)
            if not m or m.group(1) in sc:
                raise Refused('--scenario %r: KEY=BUDGET/COOLDOWN_S, each key once' % s)
            sc[m.group(1)] = (int(m.group(2)), int(m.group(3)))
        data = proposal(os.path.abspath(a.store), a.n, sc)
        try:
            fd = os.open(a.out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
        except FileExistsError:
            raise Refused('%s already exists: a proposal is written once and never overwritten' % a.out)
        try:
            os.write(fd, data)
        finally:
            os.close(fd)
        print('wrote %s sha256 %s' % (a.out, hashlib.sha256(data).hexdigest()))
        return 0
    except (OSError, ValueError, KeyError, AttributeError, TypeError, Refused, catalog.CatalogRefused) as e:
        print('refused: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
