"""Hold-lift (adoption) records for the held-family V2 rules (odys.factory.v2.hold-lift.v1), stdlib only.

A held family's V2 rule is INERT until <V2 approved root>/LIFT-<lift_id>.json exists and verifies. Nothing here lifts a hold:
`draft()` builds an unadopted record (status DRAFT, never written), and `adopt()` is the operator-side write (write-once, 0444)
that refuses without
  - the operator decision quoted verbatim in a file that re-hashes to decision.sha256 (dossier section 6 text),
  - the dossier the decision names (re-hashed),
  - an independent review whose first line is exactly `VERDICT: NO BLOCKER` and which names the draft's content_sha256, the
    dossier sha256 and the rule sha256 (the review binds these exact bytes),
  - a target directory outside every protected V1 root.
`verify()` re-checks an adopted record on EVERY read: mode 0444, schema/status/ids, content stamp, the rule sha256 and the rule
module bytes it was reviewed on (any later code change voids the lift), and the decision / dossier / review re-hash. Any problem
means the hold stands (the caller reports AUTHORIZATION_REQUIRED with the exact problems).
"""
import os

from .. import common

SCHEMA = common.schema('hold-lift')
H = os.path.expanduser('~')
V2_ROOT = os.path.join(H, 'day9-ops', 'factory-v2')
V2_APPROVED = os.path.join(V2_ROOT, 'approved')
PROTECTED = (os.path.join(H, 'day9-ops', 'nine-family-v1'), os.path.join(H, 'day9-live-roots'))
REVIEW_FIRST_LINE = 'VERDICT: NO BLOCKER'


class LiftRefused(RuntimeError):
    pass


def under(path, root):
    path, root = os.path.realpath(path), os.path.realpath(root)
    return path == root or path.startswith(root + os.sep)


def path_for(approved_root, lift_id):
    return os.path.join(approved_root or V2_APPROVED, 'LIFT-%s.json' % lift_id)


def ref(path):
    return {'path': os.path.abspath(path), 'sha256': common.sha256_file(path)}


def _ref_problems(what, r):
    if not isinstance(r, dict) or not r.get('path') or not r.get('sha256'):
        return ['%s reference {path, sha256} missing' % what]
    if not os.path.isfile(r['path']):
        return ['%s %s missing' % (what, r['path'])]
    if common.sha256_file(r['path']) != r['sha256']:
        return ['%s %s does not re-hash to %s' % (what, r['path'], str(r['sha256'])[:12])]
    return []


def review_problems(review, must_name):
    p = _ref_problems('review', review)
    if p:
        return p
    text = common.read_text(review['path'])
    if text.split('\n', 1)[0].rstrip('\r') != REVIEW_FIRST_LINE:
        p.append('review first line is not %r' % REVIEW_FIRST_LINE)
    for label, sha in must_name:
        if not sha or sha not in text:
            p.append('review does not name the %s sha256 %s' % (label, str(sha)[:12]))
    return p


def draft(lift_id, family, rule_id, rule_sha256, module_path, dossier_path, decision_path, conditions=()):
    rec = {'schema': SCHEMA, 'lift_id': lift_id, 'family': family, 'scope': 'V2', 'status': 'DRAFT',
           'rule': {'rule_id': rule_id, 'rule_sha256': rule_sha256, 'module': ref(module_path)},
           'dossier': ref(dossier_path), 'decision': ref(decision_path), 'conditions': list(conditions),
           'v1_unchanged': 'V1 records and decisions are unchanged; the family stays held / blocked for V1',
           'created_at': common.utcnow()}
    return common.stamp(rec)


def adopt(draft_rec, review_path, approved_root):
    """Operator-side adoption (never run by an agent on the live root): write-once 0444 LIFT-<id>.json under approved_root."""
    if draft_rec.get('schema') != SCHEMA or draft_rec.get('status') != 'DRAFT' or not common.verify_stamp(draft_rec):
        raise LiftRefused('not an intact DRAFT %s record' % SCHEMA)
    if any(under(approved_root, p) for p in PROTECTED):
        raise LiftRefused('refusing to write a V2 lift under a protected V1 root (%s)' % approved_root)
    why = _ref_problems('decision', draft_rec['decision']) + _ref_problems('dossier', draft_rec['dossier'])
    why += _ref_problems('rule module', draft_rec['rule']['module'])
    if not review_path or not os.path.isfile(review_path):
        why.append('an independent review file is required')
    else:
        if os.path.abspath(review_path) in (draft_rec['decision']['path'], draft_rec['dossier']['path']):
            why.append('the review cannot be the decision or the dossier')
        why += review_problems(ref(review_path), (('draft', draft_rec['content_sha256']), ('dossier', draft_rec['dossier']['sha256']),
                                                  ('rule', draft_rec['rule']['rule_sha256'])))
    if why:
        raise LiftRefused('adopt refused: ' + '; '.join(why))
    rec = {k: v for k, v in draft_rec.items() if k != 'content_sha256'}
    rec.update(status='ADOPTED', draft_sha256=draft_rec['content_sha256'], review=ref(review_path), adopted_at=common.utcnow())
    rec = common.stamp(rec)
    os.makedirs(approved_root, exist_ok=True)
    path = path_for(approved_root, rec['lift_id'])
    try:
        common.write_once(path, rec)
    except FileExistsError:
        raise LiftRefused('%s already exists (write once)' % path)
    return path


def verify(approved_root, lift_id, family, rule_id, rule_sha256, module_path):
    """(record or None, problems). problems == [] means the lift binds; otherwise the hold stands."""
    path = path_for(approved_root, lift_id)
    if any(under(path, p) for p in PROTECTED):
        return None, ['%s lies under a protected V1 root: a V2 lift is only read from the V2 root' % path]
    if not os.path.isfile(path):
        return None, ['no adoption record %s (the hold stands until the operator decision of the dossier, an independent review '
                      'with VERDICT: NO BLOCKER and a write-once 0444 lift record exist)' % path]
    try:
        rec = common.read_json(path)
    except (OSError, ValueError) as e:
        return None, ['%s is unreadable: %s' % (path, e)]
    p = []
    if os.stat(path).st_mode & 0o777 != 0o444:
        p.append('%s is not mode 0444' % path)
    if not isinstance(rec, dict) or rec.get('schema') != SCHEMA or rec.get('status') != 'ADOPTED':
        return rec, p + ['%s is not an ADOPTED %s record' % (path, SCHEMA)]
    if not common.verify_stamp(rec):
        p.append('content_sha256 does not verify (edited)')
    if rec.get('lift_id') != lift_id or rec.get('family') != family or rec.get('scope') != 'V2':
        p.append('record is for lift %r family %r scope %r, not %s %s V2' % (rec.get('lift_id'), rec.get('family'), rec.get('scope'),
                                                                          lift_id, family))
    rule = rec.get('rule') or {}
    if rule.get('rule_id') != rule_id or rule.get('rule_sha256') != rule_sha256:
        p.append('record adopts rule %r %s, the installed rule is %s %s (a rule change needs a new review and decision)' % (
            rule.get('rule_id'), str(rule.get('rule_sha256'))[:12], rule_id, rule_sha256[:12]))
    mod = rule.get('module') or {}
    if not os.path.isfile(module_path) or common.sha256_file(module_path) != mod.get('sha256'):
        p.append('the rule module %s is not the reviewed bytes %s' % (module_path, str(mod.get('sha256'))[:12]))
    p += _ref_problems('decision', rec.get('decision'))
    p += _ref_problems('dossier', rec.get('dossier'))
    p += review_problems(rec.get('review'), (('draft', rec.get('draft_sha256')), ('dossier', (rec.get('dossier') or {}).get('sha256')),
                                             ('rule', rule_sha256)))
    return rec, p
