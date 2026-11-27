"""V2 authorization records (odys.factory.v2.authorization.v1): the grant admission.check_authorization consumes.

A grant never mints authority by itself. `draft()` builds an unadopted record (status DRAFT). `adopt()` is the only way to
reach status ADOPTED, and it requires
  - the operator delegation message at delegation.path to re-hash to delegation.sha256 (else refused);
  - the operator decision quoted verbatim (decision.ref plus the A5 and A6 text);
  - an independent review file whose first line is exactly `VERDICT: NO BLOCKER` and which names the draft's content_sha256
    (the review binds these exact bytes); its path and sha256 are recorded;
  - a valid scope: families, max_cases, max_seeds == max_cases (one seed per episode), max_wallclock_s, and
    remediation_mode == true when purpose is dataset_generation;
then writes <out_dir>/GRANT-<grant_id>.json exactly once, mode 0444.

`load()` re-verifies an adopted grant on every read (stamp, mode 0444, delegation and review re-hash, first line), and
`authorization_for()` projects it, for one case, into the record check_authorization reads: status (INVALID when any check
fails), spec_sha256 of that case, cluster_uid, seeds, consumed_seeds (live, from the seed ledger) and scope. Usage accounting
(`usage`, `check_usage`) reads the seed ledger and refuses anything that would exceed the scope; `claim()` claims a granted
seed through the ledger with max_seeds enforced under the ledger lock.
"""
import os
import re

from . import common

SCHEMA = common.schema('authorization')
REVIEW_FIRST_LINE = 'VERDICT: NO BLOCKER'
PURPOSES = ('dataset_generation', 'qualification', 'brain_validation')
GRANT_ID_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$')


class GrantRefused(RuntimeError):
    pass


def _ref(path):
    return {'path': os.path.abspath(path), 'sha256': common.sha256_file(path)}


def validate_scope(scope, cases, seeds):
    p = []
    for k, t in (('families', list), ('max_cases', int), ('max_seeds', int), ('max_wallclock_s', int),
                 ('remediation_mode', bool), ('purpose', str)):
        if not isinstance(scope.get(k), t) or (t is int and isinstance(scope.get(k), bool)):
            p.append('scope.%s must be %s' % (k, t.__name__))
    if p:
        return p
    if scope['purpose'] not in PURPOSES:
        p.append('scope.purpose %r not in %s' % (scope['purpose'], PURPOSES))
    if not scope['families']:
        p.append('scope.families is empty')
    if scope['max_cases'] < 1 or scope['max_wallclock_s'] < 1:
        p.append('scope.max_cases and max_wallclock_s must be >= 1')
    if scope['max_seeds'] != scope['max_cases']:
        p.append('scope.max_seeds %d != max_cases %d (one seed per episode)' % (scope['max_seeds'], scope['max_cases']))
    if scope['purpose'] == 'dataset_generation' and scope['remediation_mode'] is not True:
        p.append('dataset generation requires remediation_mode true')
    if len(set(seeds)) != len(seeds):
        p.append('seeds are not distinct')
    if len(seeds) > scope['max_seeds']:
        p.append('%d seeds > max_seeds %d' % (len(seeds), scope['max_seeds']))
    if len(cases) > scope['max_cases']:
        p.append('%d cases > max_cases %d' % (len(cases), scope['max_cases']))
    ids = [c.get('case_id') for c in cases]
    if len(set(ids)) != len(ids):
        p.append('case ids are not distinct')
    if sorted(c.get('seed') for c in cases) != sorted(seeds):
        p.append('every case carries exactly one granted seed and every seed belongs to one case')
    for c in cases:
        if not re.match(r'^[0-9a-f]{64}$', str(c.get('spec_sha256'))):
            p.append('case %s: spec_sha256 missing' % c.get('case_id'))
        if not set(c.get('families') or ()) or not set(c['families']) <= set(scope['families']):
            p.append('case %s: families %s not within scope %s' % (c.get('case_id'), c.get('families'), scope['families']))
    return p


def draft(grant_id, delegation_path, decision, scope, cases, cluster_uid):
    """cases: [{case_id, seed, c, spec_sha256, families[, skipped]}] (c = the seed's derivation counter; under an L > 1 seed domain
    a case at c > 0 carries skipped = the candidates 0..c-1 with their reasons, which the seed ledger records). decision: {ref, a5, a6} (verbatim operator text)."""
    if not GRANT_ID_RE.match(str(grant_id)):
        raise GrantRefused('grant_id %r' % grant_id)
    if not (decision.get('ref') and decision.get('a5', '').strip() and decision.get('a6', '').strip()):
        raise GrantRefused('the decision must quote the operator decisions A5 and A6 verbatim with a ref')
    if not cluster_uid:
        raise GrantRefused('cluster_uid is required')
    seeds = [c['seed'] for c in cases]
    why = validate_scope(scope, cases, seeds)
    if why:
        raise GrantRefused('; '.join(why))
    return common.stamp({'schema': SCHEMA, 'grant_id': grant_id, 'status': 'DRAFT', 'delegation': _ref(delegation_path),
                         'decision': {'ref': decision['ref'], 'a5': decision['a5'], 'a6': decision['a6']},
                         'scope': scope, 'cases': cases, 'seeds': seeds, 'cluster_uid': cluster_uid, 'consumed_seeds': []})


def _review_problems(review, draft_sha):
    if not os.path.isfile(review['path']):
        return ['review %s missing' % review['path']]
    if common.sha256_file(review['path']) != review['sha256']:
        return ['review %s does not re-hash to %s' % (review['path'], review['sha256'][:12])]
    text = common.read_text(review['path'])
    p = []
    if text.split('\n', 1)[0].rstrip('\r') != REVIEW_FIRST_LINE:
        p.append('review first line is not %r' % REVIEW_FIRST_LINE)
    if draft_sha not in text:
        p.append('review does not name the draft sha256 %s' % draft_sha[:12])
    return p


def _delegation_problems(dlg):
    if not os.path.isfile(dlg['path']):
        return ['delegation message %s missing' % dlg['path']]
    if common.sha256_file(dlg['path']) != dlg['sha256']:
        return ['delegation message %s does not re-hash to %s' % (dlg['path'], dlg['sha256'][:12])]
    return []


def adopt(draft_rec, review_path, out_dir):
    if draft_rec.get('schema') != SCHEMA or draft_rec.get('status') != 'DRAFT' or not common.verify_stamp(draft_rec):
        raise GrantRefused('not an intact DRAFT %s record' % SCHEMA)
    why = _delegation_problems(draft_rec['delegation'])
    why += validate_scope(draft_rec['scope'], draft_rec['cases'], draft_rec['seeds'])
    if review_path in (None, '') or not os.path.isfile(review_path):
        why.append('an independent review file is required')
    else:
        if os.path.abspath(review_path) == draft_rec['delegation']['path']:
            why.append('the review cannot be the delegation message')
        why += _review_problems(_ref(review_path), draft_rec['content_sha256'])
    if why:
        raise GrantRefused('adopt refused: ' + '; '.join(why))
    rec = {k: v for k, v in draft_rec.items() if k != 'content_sha256'}
    rec.update(status='ADOPTED', draft_sha256=draft_rec['content_sha256'], review=_ref(review_path), adopted_at=common.utcnow())
    rec = common.stamp(rec)
    os.makedirs(out_dir, exist_ok=True)
    path = os.path.join(out_dir, 'GRANT-%s.json' % rec['grant_id'])
    try:
        common.write_once(path, rec)
    except FileExistsError:
        raise GrantRefused('%s already exists (write once)' % path)
    return path


def verify(rec, path=None):
    """Every reason an ADOPTED grant does not bind ([] = binds)."""
    p = []
    if rec.get('schema') != SCHEMA or rec.get('status') != 'ADOPTED':
        return ['not an ADOPTED %s record' % SCHEMA]
    if not common.verify_stamp(rec):
        p.append('content_sha256 does not verify (edited)')
    if path is not None and os.stat(path).st_mode & 0o777 != 0o444:
        p.append('%s is not mode 0444' % path)
    p += _delegation_problems(rec.get('delegation') or {'path': '', 'sha256': ''})
    p += _review_problems(rec.get('review') or {'path': '', 'sha256': ''}, rec.get('draft_sha256', ''))
    p += validate_scope(rec['scope'], rec['cases'], rec['seeds'])
    return p


def load(path):
    rec = common.read_json(path)
    return rec, verify(rec, path)


def usage(rec, ledger):
    u = ledger.usage(rec['grant_id'])
    s = rec['scope']
    return {'grant_id': rec['grant_id'], 'seeds_claimed': len(u['claimed']), 'seeds_consumed': len(u['consumed']),
            'seeds_retired': len(u['retired']), 'cases_consumed': len(u['consumed']), 'wallclock_s': u['wallclock_s'],
            'max_seeds': s['max_seeds'], 'max_cases': s['max_cases'], 'max_wallclock_s': s['max_wallclock_s'],
            'consumed_seeds': u['consumed'], 'claimed_seeds': u['claimed']}


def check_usage(rec, ledger, add_seeds=0, add_cases=0, add_wallclock_s=0):
    """Refusals if the requested additional usage would exceed the scope ([] = within)."""
    u = usage(rec, ledger)
    p = []
    if u['seeds_claimed'] + add_seeds > u['max_seeds']:
        p.append('seeds %d + %d > max_seeds %d' % (u['seeds_claimed'], add_seeds, u['max_seeds']))
    if u['cases_consumed'] + add_cases > u['max_cases']:
        p.append('cases %d + %d > max_cases %d' % (u['cases_consumed'], add_cases, u['max_cases']))
    if u['wallclock_s'] + add_wallclock_s > u['max_wallclock_s']:
        p.append('wallclock %ds + %ds > max_wallclock_s %d' % (u['wallclock_s'], add_wallclock_s, u['max_wallclock_s']))
    return p


def _case(rec, case_id):
    c = next((c for c in rec['cases'] if c['case_id'] == case_id), None)
    if c is None:
        raise GrantRefused('case %s is not in grant %s' % (case_id, rec['grant_id']))
    return c


def claim(path, ledger, case_id):
    rec, why = load(path)
    if why:
        raise GrantRefused('grant does not bind: ' + '; '.join(why))
    case = _case(rec, case_id)
    over = check_usage(rec, ledger, add_seeds=1)
    if over:
        raise GrantRefused('claim would exceed scope: ' + '; '.join(over))
    kw = {'skipped': case.get('skipped')} if ledger.domain.get('per_partition_limit', 1) > 1 else {}   # L = 1: e6e9d8b call
    return ledger.claim(case['seed'], case_id, rec['grant_id'], c=case.get('c', 0), max_for_grant=rec['scope']['max_seeds'],
                        allowed_seeds=set(rec['seeds']), **kw)


def consume(path, ledger, seed, episode_ref, wallclock_s):
    rec, why = load(path)
    if why:
        raise GrantRefused('grant does not bind: ' + '; '.join(why))
    if seed not in rec['seeds']:
        raise GrantRefused('seed %d is not in grant %s' % (seed, rec['grant_id']))
    over = check_usage(rec, ledger, add_cases=1, add_wallclock_s=wallclock_s)
    if over:
        raise GrantRefused('consume would exceed scope: ' + '; '.join(over))
    return ledger.consume(seed, episode_ref, wallclock_s)


def authorization_for(path, case_id, ledger=None):
    """The record admission.check_authorization consumes for one case. status is INVALID unless the grant verifies."""
    rec, why = load(path)
    case = _case(rec, case_id)
    consumed = usage(rec, ledger)['consumed_seeds'] if ledger is not None else []
    over = check_usage(rec, ledger) if ledger is not None else []
    return {'schema': SCHEMA, 'grant_id': rec['grant_id'], 'status': 'ADOPTED' if not (why or over) else 'INVALID',
            'problems': why + over, 'spec_sha256': case['spec_sha256'], 'cluster_uid': rec['cluster_uid'],
            'seeds': [case['seed']], 'consumed_seeds': consumed, 'case_id': case_id,
            'scope': rec['scope'], 'grant_sha256': rec['content_sha256']}
