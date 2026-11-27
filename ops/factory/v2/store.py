"""Portable operator-owned Factory store (P4; odys.factory.v2.operator-store.v1). It replaces the historical ~/day9-ops/factory-v2
pin for the NEW Factory path; the legacy root stays accepted for legacy callers.

Layout (all created 0700; nothing here deletes or rewrites a record):
  <root>/STORE.json      marker (0444): schema, operator, uid, created_at, layout
  <root>/proposals/      CANDIDATE safety policies, capacity reports, DRAFT GO inputs (never authority)
  <root>/approved/       human GO records (placed read-only by the operator) and the adoption records / ADOPTED policies
  <root>/reports/        independent reviews and validation evidence named by a GO
  <root>/releases/       release candidates (release_proof)
  <root>/runs/           execution evidence (launch plans, sealed stages)
  <root>/STOP            operator STOP latch (exists = stop)
  <root>/WRITER.lock     single Kubernetes writer lock (flock)

A store is accepted only when STORE.json verifies, the root and approved/ are real directories (no symlink component) owned by
this uid and not group/other-writable.

Adoption flow (proposal is never adoption):
  propose_policy()  -> proposals/POLICY-<id>.CANDIDATE.json (safety_policy.candidate_policy from MEASURED host and cluster facts)
                       + proposals/CAPACITY-<id>.json (resources.assess of every built-in profile on this environment)
                       + proposals/GO-ADOPT-<id>.DRAFT.json (placeholders only a human fills)
  the operator      -> reviews; writes reports/REVIEW-*.md starting "VERDICT: NO BLOCKER" naming the candidate sha256;
                       fills the GO (approver_is_human true, decision ADOPT_SAFETY_POLICY, policy_candidate_sha256,
                       environment fingerprint, review, validation_evidence) and places it read-only under approved/
  adopt_policy()    -> verifies that GO and review, then writes approved/ADOPT-<id>-<sha12>.json (0444) naming the human GO,
                       the review and the candidate, and approved/POLICY-<id>.ADOPTED.json (0444)
safety_policy.live_admissible re-verifies all of it, including the GO and the candidate equality, on every use (adoption_problems).
No code path sets approver_is_human or fills a GO; a caller boolean such as safety_passed is never read.
"""
import argparse
import json
import os
import stat
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common, profile as prof, release_proof, resources, safety_policy  # noqa: E402
else:
    from . import common, profile as prof, release_proof, resources, safety_policy

SCHEMA = common.schema('operator-store')
LAYOUT = ('proposals', 'approved', 'reports', 'releases', 'runs')
GO_SCHEMA = release_proof.GO_SCHEMA
DECISION = 'ADOPT_SAFETY_POLICY'


class StoreRefused(RuntimeError):
    pass


def paths(root):
    r = os.path.abspath(root)
    d = {k: os.path.join(r, k) for k in LAYOUT}
    d.update(root=r, marker=os.path.join(r, 'STORE.json'), stop=os.path.join(r, 'STOP'), writer_lock=os.path.join(r, 'WRITER.lock'))
    return d


def _private_dir_problems(path, what):
    a = os.path.abspath(path)
    if os.path.realpath(a) != a:
        return ['%s %s has a symlink component' % (what, a)]
    try:
        st = os.lstat(a)
    except OSError as e:
        return ['%s %s: %s' % (what, a, e)]
    why = []
    if not stat.S_ISDIR(st.st_mode):
        why.append('%s %s is not a directory' % (what, a))
    if st.st_uid != os.getuid():
        why.append('%s %s is owned by uid %d, not this operator uid %d' % (what, a, st.st_uid, os.getuid()))
    if st.st_mode & 0o022:
        why.append('%s %s is group/other-writable (%o)' % (what, a, stat.S_IMODE(st.st_mode)))
    return why


def problems(root):
    """Reasons the directory is NOT a valid operator store (empty = valid)."""
    if not root:
        return ['no store given']
    p = paths(root)
    why = _private_dir_problems(p['root'], 'store root')
    if why:
        return why
    try:
        st = os.lstat(p['marker'])
        m = common.read_json(p['marker'])
    except (OSError, ValueError) as e:
        return ['STORE.json unreadable: %s' % e]
    if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o222:
        why.append('STORE.json must be a read-only regular file')
    if not isinstance(m, dict) or m.get('schema') != SCHEMA or not common.verify_stamp(m) or m.get('uid') != os.getuid():
        why.append('STORE.json is not a stamped %s marker of this uid' % SCHEMA)
    for k in LAYOUT:
        why += _private_dir_problems(p[k], k + '/')
    return why


def init(root, operator):
    """Create a fresh store. Refuses an existing non-empty directory (a store is never re-initialised over records)."""
    if not (isinstance(operator, str) and operator.strip()):
        raise StoreRefused('operator name is required')
    p = paths(root)
    if os.path.lexists(p['root']) and (not os.path.isdir(p['root']) or os.listdir(p['root'])):
        raise StoreRefused('%s exists and is not an empty directory' % p['root'])
    parent = os.path.dirname(p['root'])
    if os.path.realpath(parent) != parent:
        raise StoreRefused('the store parent %s has a symlink component' % parent)
    os.makedirs(p['root'], mode=0o700, exist_ok=True)
    os.chmod(p['root'], 0o700)
    for k in LAYOUT:
        os.mkdir(p[k], 0o700)
    common.write_once(p['marker'], common.stamp({'schema': SCHEMA, 'operator': operator.strip(), 'uid': os.getuid(),
                                                  'created_at': common.utcnow(), 'layout': list(LAYOUT)}))
    why = problems(p['root'])
    if why:
        raise StoreRefused('; '.join(why))
    return p


def capacity_report(environment, host=None, usage=None, namespace_usage=None):
    """resources.assess of every built-in profile on this environment: feasible profiles first, smallest recommended."""
    rows = []
    for pid, p in sorted(prof.builtin_profiles().items(), key=lambda kv: kv[1]['topology']['services_max']):
        ra = resources.assess(environment, p, host=host, usage=usage, namespace_usage=namespace_usage)
        rows.append({'profile_id': pid, 'profile_sha256': prof.profile_sha256(p), 'verdict': ra['verdict'],
                     'shortfalls': ra['shortfalls'], 'need': ra['need'], 'free': ra['free']})
    feasible = [r['profile_id'] for r in rows if not r['shortfalls']]
    return {'schema': common.schema('capacity-report'), 'environment_sha256': (environment or {}).get('content_sha256'),
            'fingerprint': safety_policy.fingerprint(environment), 'profiles': rows, 'feasible': feasible,
            'recommended': feasible[0] if feasible else None,
            'advice': None if feasible else 'no built-in profile fits the measured capacity; give the cluster (or the Linux VM '
                                             'hosting it) more CPU/memory, or plan a smaller custom profile'}


def propose_policy(root, environment, host, declared=None, host_probe=None):
    """Write a CANDIDATE policy, its capacity report and a DRAFT GO into proposals/. Returns their paths. Adopts nothing."""
    why = problems(root)
    if why:
        raise StoreRefused('not a valid operator store: %s' % '; '.join(why))
    if not (environment or {}).get('content_sha256') or not common.verify_stamp(environment):
        raise StoreRefused('a stamped discovery environment record is required (cli.py discover)')
    p = paths(root)
    cand = common.stamp(safety_policy.candidate_policy(environment, host, declared))
    pid = cand['policy_id']
    cpath = os.path.join(p['proposals'], 'POLICY-%s.%s.CANDIDATE.json' % (pid, cand['content_sha256'][:12]))
    csha = common.write_once(cpath, cand)
    rpath = os.path.join(p['proposals'], 'CAPACITY-%s.%s.json' % (pid, cand['content_sha256'][:12]))
    common.write_once(rpath, capacity_report(environment, host=host_probe))
    draft = {'_DRAFT_NOTICE': 'UNSIGNED DRAFT. Only the operator turns it into a GO: fill every <...>, place it read-only under '
                              'approved/, then run adopt-policy.',
             'schema': GO_SCHEMA, 'go': pid + '-ADOPT', 'approved_by': '<OPERATOR NAME>', 'approved_at': '<SET AT CONFIRMATION>',
             'approver_is_human': '<OPERATOR: true>', 'channel': '<CHANNEL>',
             'decisions': {'decision': '<OPERATOR: %s>' % DECISION, 'policy_id': pid,
                           'policy_candidate': os.path.relpath(cpath, p['root']), 'policy_candidate_sha256': csha,
                           'environment': cand['environment'],
                           'review': {'path': '<reports/REVIEW-....md (begins VERDICT: NO BLOCKER, names the candidate sha256)>',
                                      'sha256': '<sha256>'},
                           'validation_evidence': ['<{"path": "reports/...", "sha256": "..."}: the evidence the operator accepts>'],
                           'not_authorized': ['any fault injection by itself', 'threshold changes', 'canonical admission']}}
    gpath = os.path.join(p['proposals'], 'GO-ADOPT-%s.%s.DRAFT.json' % (pid, cand['content_sha256'][:12]))
    common.write_once(gpath, draft, mode=0o644)
    return {'candidate': cpath, 'candidate_sha256': csha, 'capacity_report': rpath, 'draft_go': gpath}


def _inside(path, d):
    path, d = os.path.realpath(path), os.path.realpath(d)
    return path.startswith(d.rstrip(os.sep) + os.sep)


def _rehash(root, rel, want, under):
    if not isinstance(rel, str) or not isinstance(want, str) or len(want) != 64:
        return None, '%r: a path and full sha256 are required' % (rel,)
    path = os.path.join(root, rel)
    if not _inside(path, os.path.join(root, under)) or os.path.realpath(path) != os.path.abspath(path):
        return None, '%s is not inside %s/ (or is reached through a symlink)' % (rel, under)
    if not os.path.isfile(path):
        return None, '%s missing' % rel
    if common.sha256_file(path) != want:
        return None, '%s does not hash to %s' % (rel, want[:12])
    return path, None


def go_problems(root, go, candidate_sha):
    """Is `go` a human GO adopting exactly this candidate? (reuses the existing go-record checks and `unfilled`)."""
    why = []
    if not isinstance(go, dict):
        return ['the GO is not a JSON object']
    unf = release_proof._unfilled()(go)
    if unf:
        why.append('the GO still carries draft placeholders: %s' % ', '.join(unf))
    if go.get('schema') != GO_SCHEMA or go.get('approver_is_human') is not True:
        why.append('not a human go-record (%s, approver_is_human true)' % GO_SCHEMA)
    if not (isinstance(go.get('approved_by'), str) and go['approved_by'].strip() and isinstance(go.get('approved_at'), str)):
        why.append('approved_by / approved_at missing')
    d = go.get('decisions') if isinstance(go.get('decisions'), dict) else {}
    if d.get('decision') != DECISION or d.get('policy_candidate_sha256') != candidate_sha:
        why.append('the GO does not %s exactly this candidate' % DECISION)
    rv = d.get('review') if isinstance(d.get('review'), dict) else {}
    rpath, w = _rehash(root, rv.get('path'), rv.get('sha256'), 'reports')
    if w:
        why.append('review: ' + w)
    else:
        text = common.read_text(rpath)
        if not text.startswith('VERDICT: NO BLOCKER') or candidate_sha not in text:
            why.append('the review does not begin "VERDICT: NO BLOCKER" and name the candidate sha256')
    ev = d.get('validation_evidence')
    if not isinstance(ev, list) or not ev:
        why.append('the GO names no validation evidence')
    else:
        for e in ev:
            _, w = _rehash(root, (e or {}).get('path'), (e or {}).get('sha256'), 'reports')
            if w:
                why.append('validation evidence: ' + w)
    return why


def adopt_policy(root, candidate_path, go_rel):
    """Turn a CANDIDATE into an ADOPTED policy under a verified human GO. Returns (adopted policy, its path)."""
    why = problems(root)
    if why:
        raise StoreRefused('not a valid operator store: %s' % '; '.join(why))
    p = paths(root)
    cand = common.read_json(candidate_path)
    csha = common.sha256_file(candidate_path)
    if not _inside(candidate_path, p['proposals']) or cand.get('status') != 'CANDIDATE' or not common.verify_stamp(cand):
        raise StoreRefused('the candidate must be a stamped CANDIDATE policy under proposals/')
    gpath = os.path.join(p['root'], go_rel)
    if not str(go_rel).startswith('approved/') or not _inside(gpath, p['approved']) or os.path.realpath(gpath) != os.path.abspath(gpath):
        raise StoreRefused('the GO must be placed under approved/')
    if os.lstat(gpath).st_mode & 0o222:
        raise StoreRefused('the GO must be read-only (0444): the operator places it, nothing rewrites it')
    go = common.read_json(gpath)
    gw = go_problems(p['root'], go, csha)
    if go.get('decisions', {}).get('environment') != cand['environment']:
        gw.append('the GO names another environment fingerprint than the candidate')
    if gw:
        raise StoreRefused('the GO does not adopt this candidate: %s' % '; '.join(gw))
    d = go['decisions']
    adopted = {k: v for k, v in cand.items() if k != 'content_sha256'}
    adopted['status'] = 'ADOPTED'
    adopted['validation'] = {'verdict': 'PASS', 'evidence': [dict(e) for e in d['validation_evidence']],
                             'basis': 'human GO %s accepted this evidence' % go_rel}
    adopted['adoption'] = None
    psha = safety_policy.policy_sha256(adopted)
    rec = {'decision': DECISION, 'policy_sha256': psha,
           'review': {'path': d['review']['path'], 'sha256': d['review']['sha256']},
           'go': {'path': go_rel, 'sha256': common.sha256_file(gpath)},
           'candidate': {'path': os.path.relpath(candidate_path, p['root']), 'sha256': csha}}
    rel = 'approved/ADOPT-%s-%s.json' % (adopted['policy_id'], psha[:12])
    common.write_once(os.path.join(p['root'], rel), rec)
    adopted['adoption'] = {'kind': 'RECORD', 'record': rel, 'sha256': common.sha256_file(os.path.join(p['root'], rel))}
    adopted = common.stamp(adopted)   # integrity of the stored record; policy_sha256 excludes the stamp and the adoption
    out = os.path.join(p['approved'], 'POLICY-%s.%s.ADOPTED.json' % (adopted['policy_id'], psha[:12]))
    common.write_once(out, adopted)
    return adopted, out


def adoption_problems(root, policy, rec):
    """Extra checks safety_policy.live_admissible applies to RECORD adoptions in an operator store: the human GO and the
    candidate it adopted re-verify, and the adopted policy differs from that candidate only in status/validation/adoption."""
    p = paths(root)
    why = []
    g = rec.get('go') if isinstance(rec.get('go'), dict) else {}
    c = rec.get('candidate') if isinstance(rec.get('candidate'), dict) else {}
    gpath, w = _rehash(p['root'], g.get('path'), g.get('sha256'), 'approved')
    if w:
        return ['operator-store adoption names no verifiable human GO: ' + w]
    cpath, w = _rehash(p['root'], c.get('path'), c.get('sha256'), 'proposals')
    if w:
        return ['operator-store adoption names no verifiable candidate: ' + w]
    go = common.read_json(gpath)
    why += go_problems(p['root'], go, c['sha256'])
    cand = common.read_json(cpath)
    strip = lambda x: {k: v for k, v in x.items() if k not in ('status', 'validation', 'adoption', 'content_sha256')}   # noqa: E731
    if strip(cand) != strip(policy):
        why.append('the adopted policy differs from the candidate the human GO adopted')
    if (go.get('decisions') or {}).get('environment') != cand.get('environment'):
        why.append('the GO names another environment fingerprint')
    ev = [dict(e) for e in (go.get('decisions') or {}).get('validation_evidence') or []]
    if (policy.get('validation') or {}).get('evidence') != ev:
        why.append('the policy validation evidence is not the evidence the GO accepted')
    return why


def main(argv=None):
    ap = argparse.ArgumentParser(prog='odys-factory store')
    sub = ap.add_subparsers(dest='cmd', required=True)
    i = sub.add_parser('init')
    i.add_argument('root')
    i.add_argument('--operator', required=True)
    c = sub.add_parser('check')
    c.add_argument('root')
    pp = sub.add_parser('propose-policy')
    pp.add_argument('root')
    pp.add_argument('--environment', required=True)
    pp.add_argument('--mem-total-gib', type=float, required=True)
    pp.add_argument('--disk-total-gib', type=float)
    pp.add_argument('--host-probe', action='store_true')
    a = sub.add_parser('adopt-policy')
    a.add_argument('root')
    a.add_argument('--candidate', required=True)
    a.add_argument('--go', required=True, help='approved/<GO>.json, placed read-only by the operator')
    x = ap.parse_args(argv)
    try:
        if x.cmd == 'init':
            print(json.dumps(init(x.root, x.operator), indent=1))
        elif x.cmd == 'check':
            why = problems(x.root)
            print(json.dumps({'valid': not why, 'problems': why}, indent=1))
            return 0 if not why else 3
        elif x.cmd == 'propose-policy':
            print(json.dumps(propose_policy(x.root, common.read_json(x.environment),
                                            {'mem_total_gib': x.mem_total_gib, 'disk_total_gib': x.disk_total_gib},
                                            host_probe=resources.host_probe() if x.host_probe else None), indent=1))
        else:
            pol, path = adopt_policy(x.root, x.candidate, x.go)
            print(json.dumps({'adopted': path, 'policy_sha256': safety_policy.policy_sha256(pol)}, indent=1))
    except (StoreRefused, OSError, ValueError, KeyError) as e:
        print(json.dumps({'refused': str(e)}, indent=1))
        return 3
    return 0


if __name__ == '__main__':
    sys.exit(main())
