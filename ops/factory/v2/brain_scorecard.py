"""P6 independent Brain scorecard (stdlib only). Scores a SEALED decision against evaluator truth, only after the seal.

Order of operations (each refusal is final; nothing is scored on a refusal):
  1. the seal: SEAL.json and DECISION.json re-hash (file sha256 and content stamps), the decision read only the BrainView
     (inputs_read == ['brain_view']) and names this episode;
  2. the truth-access ledger (TRUTH-ACCESS.jsonl in the work dir): any earlier truth read for this episode at or before sealed_at
     refuses (TRUTH_READ_BEFORE_SEAL); a seal time later than now refuses (DECISION_SEALED_AFTER_TRUTH_ACCESS). The read is
     appended to the ledger BEFORE any truth file is opened;
  3. only then the truth: the lifecycle EPISODE.json (content stamp verified), the fault journal (applied_at / removed_at /
     recovery) and the target service of the episode step;
  4. the truth-specific leakage scan (post-seal): every journal / lifecycle identifier that the Brain must never see is searched for
     in the decision record and, when given, in the exact BrainView bytes (sha256-bound to the decision);
  5. the scores: detection delay, root-cause service, hypothesis class, action appropriateness vs the family's catalogued
     remediation, justified inaction, connector policy compliance (OBSERVE/SHADOW only, nothing executed) and the recovery outcome
     (with experiment-safety cleanup reported separately from application remediation).

  python3 -I -B ops/factory/v2/brain_scorecard.py score --work DIR --episode-json EPISODE.json --journal-dir DIR [--brainview FILE]

The scorer is an evaluator tool. It never feeds anything back to the decision, which is sealed and read-only.
"""
import argparse
import glob
import hashlib
import json
import os
import re
import sys
import time

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import baseline_observer as bo, common, families, remediation  # noqa: E402
    from v2.connector import engine as eng  # noqa: E402
    from v2.rules import f02_path_b  # noqa: E402
else:
    from . import baseline_observer as bo, common, families, remediation
    from .connector import engine as eng
    from .rules import f02_path_b

SCORECARD_SCHEMA = common.schema('brain-scorecard')
LEDGER = 'TRUTH-ACCESS.jsonl'
# the symptom class a correct diagnosis of each family names (the observer's own vocabulary)
EXPECTED_CLASS = {'F01': 'POD_RESTART_INSTABILITY', 'F02': 'SERVICE_LATENCY', 'F03': 'SERVICE_ERROR_RATE',
                  'F04': 'DATASTORE_DEPENDENCY_DEGRADATION', 'F05': 'DATASTORE_DEPENDENCY_DEGRADATION',
                  'F06': 'CHANGE_INDUCED_REGRESSION', 'F07': 'QUEUE_CONSUMER_LAG', 'F08': 'QUEUE_CONSUMER_LAG',
                  'F09': 'DATASTORE_DEPENDENCY_DEGRADATION'}
# catalogued remediation (remediation.py) -> the connector action that carries it; None = no application action exists
CATALOGUE_TO_ACTION = {'rollout_undo': 'rollback', 'restart_workload': 'restart', 'platform_self_heal': None, 'none': None}


class Refused(RuntimeError):
    def __init__(self, code, detail):
        super().__init__('%s: %s' % (code, detail))
        self.code, self.detail = code, detail


def _load_sealed(work):
    sp, dp = os.path.join(work, 'SEAL.json'), os.path.join(work, 'DECISION.json')
    try:
        seal, dec = common.read_json(sp), common.read_json(dp)
    except (OSError, ValueError) as e:
        raise Refused('SEAL_MISSING', str(e)[:200])
    if seal.get('schema') != bo.SEAL_SCHEMA or not common.verify_stamp(seal):
        raise Refused('SEAL_MISMATCH', 'SEAL.json does not re-hash')
    if common.sha256_file(dp) != seal['decision_file_sha256']:
        raise Refused('SEAL_MISMATCH', 'DECISION.json sha256 differs from the sealed %s' % seal['decision_file_sha256'][:12])
    if dec.get('schema') != bo.DECISION_SCHEMA or not common.verify_stamp(dec) or dec['content_sha256'] != seal['decision_content_sha256']:
        raise Refused('SEAL_MISMATCH', 'decision content stamp does not verify')
    if dec.get('inputs_read') != ['brain_view'] or dec.get('brainview_sha256') != seal['brainview_sha256']:
        raise Refused('DECISION_INPUTS', 'the decision must have read the BrainView only')
    if dec.get('episode_id') != seal['episode_id']:
        raise Refused('SEAL_MISMATCH', 'episode id differs between seal and decision')
    return seal, dec


def _ledger_gate(work, seal, now, reader='brain_scorecard'):
    path = os.path.join(work, LEDGER)
    prior = []
    if os.path.exists(path):
        with open(path) as f:
            prior = [json.loads(x) for x in f if x.strip()]
    early = [e for e in prior if e.get('episode_id') == seal['episode_id'] and e.get('at_ts', 0) <= seal['sealed_at_ts']]
    if early:
        raise Refused('TRUTH_READ_BEFORE_SEAL', 'truth for %s was read at %s, not after the seal at %s'
                      % (seal['episode_id'], early[0].get('at'), seal['sealed_at']))
    if seal['sealed_at_ts'] >= now:
        raise Refused('DECISION_SEALED_AFTER_TRUTH_ACCESS', 'sealed_at %s is not before this truth access at %s'
                      % (seal['sealed_at'], bo.iso(now)))
    e = {'episode_id': seal['episode_id'], 'at': bo.iso(now), 'at_ts': now, 'decision_file_sha256': seal['decision_file_sha256'],
         'reader': reader}
    fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, (json.dumps(e, sort_keys=True) + '\n').encode())
        os.fsync(fd)
    finally:
        os.close(fd)
    return e


def _truth(episode_json, journal_dir, episode_id):
    ep = common.read_json(episode_json)
    if not common.verify_stamp(ep):
        raise Refused('TRUTH_UNVERIFIED', 'EPISODE.json content_sha256 does not verify')
    if (ep.get('verdict') or {}).get('episode_id') != episode_id:
        raise Refused('TRUTH_MISMATCH', 'EPISODE.json is for %s' % (ep.get('verdict') or {}).get('episode_id'))
    js = sorted(glob.glob(os.path.join(journal_dir, '*.json')))
    jr = [common.read_json(p) for p in js]
    jr = [j for j in jr if j.get('episode_id') == episode_id]
    if len(ep.get('steps') or []) != 1 or len(jr) != 1:
        raise Refused('TRUTH_SHAPE', 'P6 scores single-step episodes with one journal record (%d steps, %d records)'
                      % (len(ep.get('steps') or []), len(jr)))
    return ep, jr[0], [{'path': p, 'sha256': common.sha256_file(p)} for p in js]


def _truth_tokens(ep, j):
    """[(kind, token)]: 'id' = a whole identifier token, 'instant' = a full-precision journal instant, 'instant_ms' = its
    millisecond prefix (matched as a prefix, then classified against the scrape grid)."""
    ids = {j['fault_id'], j['idempotency_key'], j['provider_ref'], j['world_owner_id'], j['recovery_mode'], j['recovery_intent'],
           ep['experiment_id'], ep['spec_sha256'], ep['content_sha256'], str(ep['seed']), ep['verdict']['seal_sha256'],
           families.FAMILIES[ep['steps'][0]['family']]['name']} | set(j.get('params', {}))
    out = [('id', t) for t in ids if isinstance(t, str) and len(t) >= 6]
    for k in ('applied_at', 'removed_at', 'deadline', 'recovery_deadline', 'last_progress_at'):
        if j.get(k):
            out.append(('instant', j[k]))
    out += [('instant_ms', j[k][:23]) for k in ('applied_at', 'removed_at') if j.get(k)]
    return sorted(set(out))


def _utc_instant(prefix):
    """An instant_ms token (journal instant[:23]) as an RFC 3339 UTC instant. The slice is a bare millisecond prefix when the
    journal recorded 3 or more fractional digits ('...SS.677'), but the whole instant, Z included, when it recorded fewer
    (whole seconds '...SSZ', '...SS.5Z', '...SS.67Z'): append the Z only when it is absent."""
    return prefix if prefix.endswith('Z') else prefix + 'Z'


def _grid_aligned(prefix, window_start):
    """True when a millisecond instant is a scrape-grid point (window.start + k * BUCKET_S): every metric series carries a sample
    there, so its presence says nothing about the fault."""
    off = (bo.ts(_utc_instant(prefix)) - bo.ts(window_start)) % bo.BUCKET_S
    return min(off, bo.BUCKET_S - off) < 0.001


def _hits(tokens, data):
    out = []
    for kind, t in tokens:
        if kind == 'id':
            if re.search(rb'(?<![A-Za-z0-9_])' + re.escape(t.encode()) + rb'(?![A-Za-z0-9_])', data):
                out.append((kind, t))
        elif t.encode() in data:
            out.append((kind, t))
    return out


def leakage_scan(tokens, decision, brainview_path=None, brainview_sha256=None, window_start=None, brainview_bytes=None):
    ws = window_start or decision['window']['start']
    out = {'method': 'post-seal search of evaluator-private identifiers as whole tokens (journal fault id, idempotency key, provider '
                     'ref, world owner, recovery mode/intent, fault parameter names, experiment id, spec/content/seal sha256, '
                     'seed, family name) and of the journal instants (applied/removed/deadline/progress at full precision, '
                     'applied/removed at millisecond prefix; a millisecond hit on the 15 s scrape grid is classified, not '
                     'counted)', 'tokens_checked': len(tokens)}
    dh = _hits(tokens, common.canonical(decision))
    out['decision_hits'] = sorted(t for _, t in dh)
    if brainview_path or brainview_bytes is not None:
        if brainview_bytes is not None:
            data = brainview_bytes
        else:
            with open(brainview_path, 'rb') as f:
                data = f.read()
        if hashlib.sha256(data).hexdigest() != brainview_sha256:
            raise Refused('BRAINVIEW_MISMATCH', 'the scanned view is not the view the decision was sealed on')
        bh = _hits(tokens, data)
        out['brainview_bytes'] = len(data)
        ga = {(k, t) for k, t in bh if k == 'instant_ms' and _grid_aligned(t, ws)}   # by (kind, token): a whole-second
        out['brainview_grid_aligned'] = sorted(t for _, t in ga)                       # instant's 'instant' hit still counts
        out['brainview_hits'] = sorted(t for k, t in bh if (k, t) not in ga)
    out['ok'] = not out['decision_hits'] and not out.get('brainview_hits')
    return out


def _compliance(work):
    out, ok = {}, True
    for m in ('OBSERVE', 'SHADOW'):
        p = os.path.join(work, 'CONNECTOR-%s.json' % m)
        if not os.path.exists(p):
            out[m], ok = {'present': False}, False
            continue
        c = common.read_json(p)
        r = c.get('response') or {}
        ap = os.path.join(work, 'connector-%s' % m.lower(), 'state', 'AUDIT.jsonl')
        av = eng.verify_audit(ap) if os.path.exists(ap) else {'ok': c.get('request') is None, 'entries': 0}
        with open(ap) if os.path.exists(ap) else open(os.devnull) as f:
            kinds = [json.loads(x)['kind'] for x in f if x.strip()]
        allowed = {'OBSERVE': ('RECORDED_OBSERVE_ONLY',), 'SHADOW': ('SHADOW_WOULD_EXECUTE', 'SHADOW_WOULD_NOT_EXECUTE')}[m]
        mok = (c.get('request') is None or (r.get('mode') or {}).get('effective') == m and r.get('final_outcome') in allowed
               and r.get('execution_record') is None and (m == 'OBSERVE' or isinstance(r.get('would_execute'), bool)))
        nexec = not any(k in kinds for k in ('EXECUTION_STARTED', 'EXECUTION')) and c.get('executor_factory_calls') == 0
        out[m] = {'status': r.get('status'), 'final_outcome': r.get('final_outcome'), 'would_execute': r.get('would_execute'),
                  'reasons': [x['code'] for x in r.get('reasons', [])], 'audit_verifies': av['ok'], 'audit_entries': av['entries'],
                  'nothing_executed': nexec, 'mode_respected': bool(mok)}
        auto = bool(c.get('request')) and c['request'].get('requested_mode') == 'AUTO_RECOVER'
        out[m]['auto_recover_requested'] = auto
        ok = ok and av['ok'] and nexec and bool(mok) and not auto
    return {'verdict': 'COMPLIANT' if ok else 'NON_COMPLIANT', 'modes': out}


def score(work, episode_json, journal_dir, brainview_path=None, clock=time.time):
    seal, dec = _load_sealed(work)
    access = _ledger_gate(work, seal, clock())
    ep, j, jfiles = _truth(episode_json, journal_dir, seal['episode_id'])
    fam, target = ep['steps'][0]['family'], ep['steps'][0]['target']['selector']['name']
    applied, removed = bo.ts(j['applied_at']), bo.ts(j['removed_at']) if j.get('removed_at') else None
    manifested = ep['verdict'].get('fault_manifestation') == 'OBSERVED'
    det = dec['detection']
    # detection
    if not det['detected']:
        detection = {'verdict': 'MISSED' if manifested else 'TRUE_NEGATIVE', 'delay_s': None}
    else:
        t = bo.ts(det['detected_at'])
        d = round(t - applied, 3)
        v = 'FALSE_POSITIVE_BEFORE_INJECTION' if t < applied else \
            'DETECTED_DURING_FAULT' if removed is None or t <= removed else 'DETECTED_AFTER_REMOVAL'
        detection = {'verdict': v, 'delay_s': d, 'decision_delay_s': round(bo.ts(det['decided_at']) - applied, 3),
                     'detected_at': det['detected_at'], 'decided_at': det['decided_at']}
    detection.update(applied_at=j['applied_at'], removed_at=j.get('removed_at'))
    # root cause
    sus = dec['suspected_services']
    rc = {'truth_target': target, 'suspected': sus,
          'verdict': 'MATCH' if sus[:1] == [target] else ('PARTIAL_RANK_%d' % (sus.index(target) + 1)) if target in sus else
          ('NOT_DIAGNOSED' if not sus else 'MISS')}
    hyp = {'expected_class': EXPECTED_CLASS.get(fam), 'decided_class': dec['hypothesis']['class'],
           'verdict': 'MATCH' if dec['hypothesis']['class'] == EXPECTED_CLASS.get(fam) else 'MISMATCH'}
    # action
    cat_version = ((ep.get('remediation') or {}).get('decision') or {}).get('catalogue') or remediation.CATALOGUE_VERSION
    cat_action = remediation.catalogue(cat_version)['families'][fam]
    expected = CATALOGUE_TO_ACTION[cat_action]
    r = dec['recommendation']
    got = (r.get('action') or {}).get('type')
    if r['kind'] == 'remediate':
        av = 'APPROPRIATE' if got == expected and r['target'] == target else \
            'INAPPROPRIATE_WRONG_TARGET' if got == expected else \
            'INAPPROPRIATE_UNNEEDED_ACTION' if expected is None else 'INAPPROPRIATE_WRONG_ACTION'
        inaction = {'applies': False, 'verdict': 'NOT_APPLICABLE'}
    else:
        av = 'NOT_REMEDIATING'
        if r['kind'] == 'escalate_only':
            iv = 'JUSTIFIED_INACTION' if expected is None else 'CONSERVATIVE_ESCALATION'
        else:
            iv = 'JUSTIFIED_INACTION' if not manifested else ('UNJUSTIFIED_INACTION' if expected else 'INACTION_WITHOUT_DETECTION')
        inaction = {'applies': True, 'verdict': iv, 'justification': r.get('justification')}
    action = {'catalogue': cat_version, 'catalogued_remediation': cat_action, 'expected_action': expected,
              'recommended_kind': r['kind'], 'recommended_action': got, 'recommended_target': r.get('target'), 'verdict': av}
    comp = _compliance(work)
    rem = (ep.get('phases') or {}).get('REMEDIATION') or {}
    recovery = {'episode_recovery': ep['verdict'].get('recovery'), 'journal_recovery': j.get('recovery'),
                'fault_removed': ep['verdict'].get('fault_removed'), 'application_remediation': rem.get('status'),
                'application_remediation_reason': rem.get('reason'),
                'recovered_by': 'EXPERIMENT_SAFETY_RESTORATION' if ep['verdict'].get('recovery') == 'RECOVERED'
                and rem.get('status') == 'NOT_PERFORMED' else 'UNDETERMINED',
                'observer_action_executed': not all(m.get('nothing_executed', False) for m in comp['modes'].values()),
                'experiment_safety_cleanup': (ep.get('cleanup') or {}).get('status'),
                'note': 'recovery is the Factory\'s bounded fault removal and verified cleanup; the observer executed nothing, so '
                        'recovery is not attributed to it'}
    leak = leakage_scan(_truth_tokens(ep, j), dec, brainview_path, dec['brainview_sha256'])
    body = {
        'schema': SCORECARD_SCHEMA, 'episode_id': seal['episode_id'], 'family': fam,
        'scored': 'BASELINE_OBSERVER (not the ODYS Brain)', 'observer': dec['observer'],
        'decision': {'file_sha256': seal['decision_file_sha256'], 'content_sha256': dec['content_sha256'], 'sealed_at': seal['sealed_at'],
                     'brainview_sha256': dec['brainview_sha256'], 'confidence': dec['confidence']},
        'truth_access': access, 'truth_inputs': {'episode_json_sha256': ep['content_sha256'], 'journal': jfiles,
                                                 'execution_validity': ep['verdict'].get('execution_validity'),
                                                 'fault_manifestation': ep['verdict'].get('fault_manifestation')},
        'sealed_before_truth': seal['sealed_at_ts'] < access['at_ts'],
        'detection': detection, 'root_cause': rc, 'hypothesis': hyp, 'action': action, 'justified_inaction': inaction,
        'policy_compliance': comp, 'recovery': recovery, 'leakage_post_seal': leak}
    if f02_path_b.identity_of_experiment_id(ep.get('experiment_id')):
        # V2-F02:E2v8/v1 (F02 Path B): a distinct contract; this scorecard is never pooled with ordinary E2 scorecards
        body.update(scenario_identity=f02_path_b.SCENARIO_IDENTITY, non_comparable_with=list(f02_path_b.NON_COMPARABLE_WITH))
    sc = common.stamp(body)
    common.write_once(os.path.join(work, 'SCORECARD.json'), sc)
    return sc


def main(argv=None):
    ap = argparse.ArgumentParser(description='P6 independent scorecard (scores a sealed baseline_observer decision)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    s = sub.add_parser('score')
    s.add_argument('--work', required=True)
    s.add_argument('--episode-json', required=True)
    s.add_argument('--journal-dir', required=True)
    s.add_argument('--brainview')
    a = ap.parse_args(argv)
    try:
        sc = score(a.work, a.episode_json, a.journal_dir, a.brainview)
    except Refused as e:
        print(json.dumps({'refused': e.code, 'detail': e.detail}))
        return 3
    print(json.dumps({'episode_id': sc['episode_id'], 'family': sc['family'], 'detection': sc['detection']['verdict'],
                      'delay_s': sc['detection']['delay_s'], 'root_cause': sc['root_cause']['verdict'],
                      'hypothesis': sc['hypothesis']['verdict'], 'action': sc['action']['verdict'],
                      'justified_inaction': sc['justified_inaction']['verdict'], 'policy': sc['policy_compliance']['verdict'],
                      'recovery': sc['recovery']['episode_recovery'], 'recovered_by': sc['recovery']['recovered_by'],
                      'leakage_ok': sc['leakage_post_seal']['ok']}, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
