"""Regenerate the odysrec contract-revision-2 TEST records and the Go/Python parity manifest.

    python3 -I internal/odysrec/testdata/gen_incident_records.py

Every record is sealed and checked by the contracts' own Python module (contracts/odys_contracts.py). Writes, next to
this file:
  records/synthetic-incident/     a SYNTHETIC incident investigated in three sealed decisions (detection, two scheduled
                              reassessments) with their traces, an odys.decision.sequence.v1 index, per-service bound
                              features and scores at successive 15 s windows, and decisions whose inputs were selected by
                              contracts.select_scores (used scores, rejected scores with reasons). The cited BrainView is
                              the reduced Factory P6 f06 view (itself SYNTHETIC in the public tree); every other value is
                              SYNTHETIC test data. Every instant is derived from that view: A is the first whole second
                              after the view's first Deployment rollout event, and the windows, cutoffs and probes are
                              fixed offsets from A.
  governance/synthetic-incident/  SYNTHETIC odys.governance.verdict.v1 records for those decisions, stamped as
                              factory/common.stamp does (the rollback is REFUSED: APPROVAL_REQUIRED).
  evaluations/synthetic-incident/ SYNTHETIC evaluator-only evaluations of those decisions carrying canary tokens (the browser
                              no-truth checks look for them on both servers).
  python-parity/                accept and refuse cases with the Python verdicts (MANIFEST.json): problems(),
                              score_admission(), select_scores() and sequence_problems().
"""
import copy
import hashlib
import json
import os
import shutil
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..'))
sys.path.insert(0, os.path.join(REPO, 'contracts'))
import odys_contracts as oc  # noqa: E402

EX = os.path.join(REPO, 'contracts', 'examples')
F06 = os.path.join(REPO, 'factory', 'tests', 'fixtures', 'brainview_episodes', 'f06', 'brainview.json')
EP = 'ep-5e0000045e5e5e5e5e5e'
STATE = 'SYNTHETIC'
TAG = 'synthetic-incident'
INC = 'inc-test-0001'


def load(name):
    with open(os.path.join(EX, name)) as fh:
        return json.load(fh)


def sha_file(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


def write(d, name, rec):
    os.makedirs(d, exist_ok=True)
    with open(os.path.join(d, name), 'w') as fh:
        json.dump(rec, fh, indent=1, sort_keys=True)
        fh.write('\n')


def ok(rec):
    p = oc.problems(rec)
    if p:
        raise SystemExit('%s %s: %s' % (rec.get('schema'), rec.get('decision_id') or rec.get('score_id') or '', p))
    return rec


BV = sha_file(F06)
with open(F06) as _fh:
    VIEW = json.load(_fh)
ROLLOUT = min((e['at'] for e in VIEW['kubernetes']['events'] if e['object_kind'] == 'Deployment' and e['reason'] == 'ScalingReplicaSet'),
              key=oc.ts_epoch)
A = int(oc.ts_epoch(ROLLOUT)) + 1


def T(off, frac=''):
    """A + off seconds as RFC 3339 UTC (whole seconds, optional literal fraction digits)."""
    return time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime(A + off)) + ('.' + frac if frac else '') + 'Z'


WINDOWS = [(T(15 * i), T(15 * (i + 1))) for i in range(6)]
CUTOFFS = [T(30), T(60), T(90)]
WINDOW_INDEX = int((A - oc.ts_epoch(VIEW['window']['start'])) // 15)   # the 15 s window of the view that starts at A
SERVICES = ['svc-001', 'svc-002']


def features(svc, w, i):
    f = load('features.json')
    f.pop('seal')
    f.update(feature_record_id='fr-test-%s-w%d' % (svc, i), data_state=STATE, subject={'kind': 'SERVICE', 'id': svc})
    f['source'].update(sha256=BV, episode_ref=EP, observed_through=w[1])
    for x in f['features']:
        if not x['missing']:
            x['inputs'] = ['/metrics/0/samples']
    f['window'].update({'from': w[0], 'to': w[1], 'index': WINDOW_INDEX + i})
    return ok(oc.seal(f))


def score(svc, w, i, fr, stream, value=None):
    """M1: the real NOT_SCOREABLE state; M5-D01: a SYNTHETIC score whose value rises for svc-001 after the rollout."""
    s = load('score.not-scoreable.json' if stream == 'M1' else 'score.scored-synthetic.json')
    s.pop('seal')
    s.update(score_id='sc-test-%s-%s-w%d' % (stream.lower().replace('-', ''), svc, i), data_state=STATE,
             feature_record={'content_sha256': fr['seal']['content_sha256'], 'contract_id': fr['feature_contract']['contract_id'],
                             'feature_record_id': fr['feature_record_id']},
             binding={'brainview_sha256': BV, 'episode_ref': EP, 'subject': {'kind': 'SERVICE', 'id': svc},
                      'window': {'from': w[0], 'to': w[1]}, 'observed_through': w[1]})
    if stream != 'M1':
        s['score'] = value
    return ok(oc.seal(s))


def build_inputs():
    feats, scores = [], []
    for svc in SERVICES:
        for i, w in enumerate(WINDOWS):
            fr = features(svc, w, i)
            feats.append(fr)
            scores.append(score(svc, w, i, fr, 'M1'))
            v = round(0.12 + (0.11 * i if svc == 'svc-001' else 0.01 * i), 3)
            scores.append(score(svc, w, i, fr, 'M5-D01', v))
    # offered but never admissible: a revision-1 (unbound) score and one bound to another view
    unbound = load('score.scored-synthetic.json')
    unbound.pop('seal')
    unbound.update(score_id='sc-test-unbound', data_state=STATE,
                   feature_record={'content_sha256': feats[0]['seal']['content_sha256'], 'contract_id': feats[0]['feature_contract']['contract_id'],
                                   'feature_record_id': feats[0]['feature_record_id']})
    unbound = ok(oc.seal(unbound))
    other = copy.deepcopy(scores[1])
    other.pop('seal')
    other['score_id'] = 'sc-test-other-view'
    other['binding']['brainview_sha256'] = 'b' * 64
    other = ok(oc.seal(other))
    return feats, scores, [unbound, other]


H_ERR = {'hypothesis_id': 'h-errors', 'mechanism': 'ERROR_RATE', 'statement': 'svc-001 returns server errors on its own endpoints',
         'suspected_component': 'svc-001'}
H_DEPLOY = {'hypothesis_id': 'h-deploy', 'mechanism': 'BAD_DEPLOY', 'statement': 'the new svc-001 rollout introduced the errors',
            'suspected_component': 'svc-001'}
H_DB = {'hypothesis_id': 'h-db', 'mechanism': 'DB_LOCK_CONTENTION', 'statement': 'datastore d0 slowness causes the errors',
        'suspected_component': 'datastore d0'}


def hyp(base, prior, post, status, sup, con):
    return dict(base, prior=prior, posterior=post, status=status, supporting_evidence_ids=sup, contradicting_evidence_ids=con)


STEPS = [
    {'hyps': [hyp(H_ERR, 0.3, 0.45, 'LEADING', ['ev-1'], []), hyp(H_DEPLOY, 0.3, 0.35, 'UNRESOLVED', ['ev-1'], []),
              hyp(H_DB, 0.3, 0.2, 'UNRESOLVED', [], [])],
     'outcome': {'kind': 'INSUFFICIENT_EVIDENCE', 'refusal_reason': 'errors are observed but no mechanism is supported yet; reassess at the next cutoff',
                 'selected_action_id': None},
     'grade': 'WEAK', 'conf': 0.45, 'actions': {'a-rollback': 'CANDIDATE', 'a-restart': 'CANDIDATE'},
     'summary': 'SYNTHETIC TEST FIXTURE: svc-001 errors detected; the mechanism is not yet supported (no action)'},
    {'hyps': [hyp(H_DEPLOY, 0.35, 0.8, 'LEADING', ['ev-1', 'ev-2', 'ev-3'], []), hyp(H_ERR, 0.45, 0.15, 'SUPPORTED', ['ev-1'], ['ev-2']),
              hyp(H_DB, 0.2, 0.05, 'REFUTED', [], ['ev-4'])],
     'outcome': {'kind': 'RECOMMEND', 'refusal_reason': None, 'selected_action_id': 'a-rollback'},
     'grade': 'MODERATE', 'conf': 0.8, 'actions': {'a-rollback': 'SELECTED', 'a-restart': 'REJECTED'},
     'reasons': [{'text': 'the svc-001 rollout event coincides with the error onset', 'evidence_ids': ['ev-2']},
                 {'text': 'errors originate in svc-001 server spans, not downstream', 'evidence_ids': ['ev-3']}],
     'summary': 'SYNTHETIC TEST FIXTURE: errors began with the svc-001 rollout and stay local to it; recommend rollback (SHADOW, never executed)'},
    {'hyps': [hyp(H_DEPLOY, 0.8, 0.88, 'LEADING', ['ev-1', 'ev-2', 'ev-3', 'ev-5'], []), hyp(H_ERR, 0.15, 0.1, 'SUPPORTED', ['ev-1'], ['ev-2']),
              hyp(H_DB, 0.05, 0.02, 'REFUTED', [], ['ev-4'])],
     'outcome': {'kind': 'RECOMMEND', 'refusal_reason': None, 'selected_action_id': 'a-rollback'},
     'grade': 'MODERATE', 'conf': 0.88, 'actions': {'a-rollback': 'SELECTED', 'a-restart': 'REJECTED'},
     'reasons': [],
     'summary': 'SYNTHETIC TEST FIXTURE: symptoms persist; the rollback recommendation stands (SHADOW, never executed)'},
]


def decision(i, prev, prev_changes, used, rejected, score_ev):
    st = STEPS[i]
    d = load('decision.json')
    d.pop('seal')
    did, tid = 'dec-test-%d' % i, 'tr-test-%d' % i
    cut = CUTOFFS[i]
    decided = cut[:-3] + '%02dZ' % (int(cut[-3:-1]) + 5)
    d.update(decision_id=did, data_state=STATE, data_cutoff=cut, decided_at=decided)
    d['incident'].update(incident_id=INC, episode_ref=EP, opened_at=CUTOFFS[0], trigger_evidence_ids=['ev-1'])
    pointers = {'ev-1': '/metrics/0', 'ev-2': '/kubernetes/events/0', 'ev-3': '/traces/0', 'ev-4': '/metrics/1'}
    for e in d['evidence']:
        e['source_sha256'] = BV
        e['json_pointer'] = pointers[e['evidence_id']]
    if score_ev:
        d['evidence'].append({'evidence_id': 'ev-5', 'kind': 'MODEL_SCORE', 'source_sha256': score_ev, 'json_pointer': '/score',
                              'summary': 'SYNTHETIC M5-D01 score for svc-001 at the latest admitted window'})
    d['hypotheses'] = copy.deepcopy(st['hyps'])
    ev_ids = {e['evidence_id'] for e in d['evidence']}
    for h in d['hypotheses']:
        h['supporting_evidence_ids'] = [x for x in h['supporting_evidence_ids'] if x in ev_ids]
    bundle = d['explanation']['bundle']     # the example's bundle, fitted to this step (no M1/M3/M4 score is used)
    why = 'no M1/M3/M4 score record was admitted at the cutoff'
    bundle['confidence'].update(value=st['conf'], evidence_part=st['conf'], evidence_only_reason=why,
                                contributions=[x for x in bundle['confidence']['contributions'] if x['score_sha256'] is None])
    bundle['model_health'].update(abstaining=0, reason=why)
    bundle['gates'][0]['reason'] = why
    # bundle times sit at or before the cutoff: the view's window start, the first cutoff as onset, the view's rollout
    onset = CUTOFFS[0]
    bundle['evidence_window'] = {'from': VIEW['window']['start'], 'onset': onset, 'to': cut}
    bundle['deploy_risk'].update(rollout_at=ROLLOUT, seconds_before_onset=round(oc.ts_epoch(onset) - oc.ts_epoch(ROLLOUT), 6))
    bundle['evaluation_window'].update({'from': cut, 'to': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(oc.ts_epoch(cut) + 360))})
    d['explanation'] = {'summary': st['summary'],
                        'claims': [{'claim': 'errors began when the new ReplicaSet started', 'evidence_ids': ['ev-1', 'ev-2']},
                                   {'claim': 'the datastore is not involved', 'evidence_ids': ['ev-4']}],
                        'bundle': bundle}
    for a in d['candidate_actions']:
        a['status'] = st['actions'][a['action_id']]
        a['rejection_reason'] = 'a restart keeps the faulty revision' if a['status'] == 'REJECTED' else None
        a['idempotency_key'] = oc.action_key(INC, a['kind'], a['target'])
    picked = next((a for a in d['candidate_actions'] if a['status'] == 'SELECTED'), None)
    if picked is None:      # nothing selected: no rollback needs rollout evidence and no effect is expected
        bundle['gates'][2].update(result='NOT_APPLICABLE', evidence_ids=[], reason='no rollback proposed: no rollout evidence needed')
        bundle['expected_effect'] = {'action_id': None, 'kind': None, 'signals': [],
                                     'effect': 'no action is recommended: no change to the world is expected from this decision'}
    else:
        bundle['expected_effect'].update(action_id=picked['action_id'], kind=picked['kind'])
    if picked is None or picked['kind'] == 'escalate':
        bundle['action_basis'] = {'basis': 'NONE', 'stream_ids': [], 'reason': 'no non-escalate action is selected'}
    d['outcome'] = st['outcome']
    d['confidence'] = {'evidence_grade': st['grade'], 'value': st['conf']}
    d['policy'] = {'policy_id': 'synthetic-test-precheck', 'policy_sha256': 'c' * 64, 'result': 'ALLOWED' if st['outcome']['kind'] == 'RECOMMEND' else 'NOT_EVALUATED',
                   'reasons': ['SYNTHETIC test pre-check'] if st['outcome']['kind'] == 'RECOMMEND' else ['no action proposed']}
    d['expires_at'] = None
    if st['outcome']['kind'] == 'RECOMMEND':
        d['expires_at'] = cut[:-6] + '%02d:%sZ' % (int(cut[-6:-4]) + 10, cut[-3:-1])
    d['inputs'].update(brainview_sha256=BV, feature_record_sha256s=[], score_sha256s=used, rejected_scores=rejected)
    sel = [a['idempotency_key'] for a in d['candidate_actions'] if a['status'] == 'SELECTED']
    lead = [h['hypothesis_id'] for h in d['hypotheses'] if h['status'] == 'LEADING'][0]
    pc = prev_changes or {}
    ch = {'leading_before': pc.get('leading_after'), 'leading_after': lead,
          'diagnosis_changed': i > 0 and pc.get('leading_after') != lead,
          'outcome_before': pc.get('outcome_after'), 'outcome_after': st['outcome']['kind'],
          'action_before': pc.get('action_after'), 'action_after': sel[0] if sel else None, 'reasons': st.get('reasons', [])}
    final = i == len(STEPS) - 1
    d['sequence'] = {'index': i, 'previous_decision_sha256': prev, 'trigger': 'DETECTION' if i == 0 else 'SCHEDULED_REASSESSMENT',
                     'final': final, 'final_reason': 'REASSESSMENT_BUDGET_EXHAUSTED' if final else None, 'changes': ch}
    # the trace: one round per hypothesis update, ending before the decision
    tr = load('investigation-trace.json')
    tr.pop('seal')
    started = cut[:-3] + '%02dZ' % (int(cut[-3:-1]) + 1)
    ended = cut[:-3] + '%02dZ' % (int(cut[-3:-1]) + 4)
    rounds = []
    for k, h in enumerate(d['hypotheses']):
        eids = (h['supporting_evidence_ids'] + h['contradicting_evidence_ids'])[:2] or ['ev-1']
        rounds.append({'round': k + 1, 'started_at': started,
                       'queries': [{'query_id': 'q-%d-%d' % (i, k + 1), 'kind': 'METRIC_RANGE', 'target': h['suspected_component'], 'read_only': True,
                                    'result_sha256': BV, 'result_summary': 'SYNTHETIC test query for %s' % h['hypothesis_id'],
                                    'evidence_ids': eids, 'purpose_hypothesis_ids': [h['hypothesis_id']]}],
                       'hypothesis_updates': [{'hypothesis_id': h['hypothesis_id'], 'prior': h['prior'], 'posterior': h['posterior'],
                                               'evidence_ids': eids, 'reason': 'SYNTHETIC test update'}]})
    tr.update(trace_id=tid, decision_id=did, incident_id=INC, data_state=STATE, started_at=started, ended_at=ended, rounds=rounds,
              termination='CONFIDENT')
    tr['budget'].update(max_rounds=max(3, len(rounds)), max_queries=8)
    tr = ok(oc.seal(tr))
    d['investigation'] = {'trace_id': tid, 'trace_sha256': tr['seal']['content_sha256'], 'rounds': len(rounds), 'queries': len(rounds),
                          'termination': 'CONFIDENT'}
    d = ok(oc.seal(d))
    p = oc.decision_trace_problems(d, tr)
    if p:
        raise SystemExit('decision %d trace: %s' % (i, p))
    return d, tr


def sequence(ds):
    sched = {'reassess_every_s': 30, 'max_reassessments': 2, 'horizon_s': 600, 'resolution_rule': 'SYNTHETIC test: symptoms absent for two cutoffs'}
    s = {'schema': 'odys.decision.sequence.v1', 'sequence_id': 'sequence-test-0001', 'data_state': STATE, 'mode': ds[0]['mode'], 'episode_ref': EP,
         'brainview_sha256': BV, 'incident_id': INC,
         'schedule': dict(sched, detection='EVERY_OBSERVED_SAMPLE_INSTANT', policy_sha256=oc.sha256_obj(sched)),
         'decisions': [{'index': d['sequence']['index'], 'decision_id': d['decision_id'], 'decision_sha256': d['seal']['content_sha256'],
                        'trace_sha256': d['investigation']['trace_sha256'], 'data_cutoff': d['data_cutoff'], 'trigger': d['sequence']['trigger'],
                        'outcome': d['outcome']['kind'], 'leading_hypothesis_id': d['sequence']['changes']['leading_after'],
                        'selected_action_key': d['sequence']['changes']['action_after']} for d in ds],
         'final_reason': 'REASSESSMENT_BUDGET_EXHAUSTED', 'brain': ds[0]['brain']}
    s = ok(oc.seal(s))
    if oc.sequence_problems(s, ds):
        raise SystemExit('sequence: %s' % oc.sequence_problems(s, ds))
    return s


def stamp(r):
    """factory/common.stamp: content_sha256 over the record without it."""
    r = {k: v for k, v in r.items() if k != 'content_sha256'}
    r['content_sha256'] = oc.sha256_obj(r)
    return r


RULES = ['CONTRACT_VALID', 'MODE_ALLOWED', 'DECISION_TTL', 'TARGET_RESOLVABLE', 'ACTION_DEDUP', 'TOKEN_BUCKET_ACTION', 'TOKEN_BUCKET_GLOBAL',
         'BLAST_RADIUS', 'COOLDOWN', 'APPROVAL_REQUIRED']


def verdict(d, seq):
    sel = [a for a in d['candidate_actions'] if a['status'] == 'SELECTED']
    rules, refusals, action = [], [], None
    if sel:
        a = sel[0]
        action = {'action_id': a['action_id'], 'kind': a['kind'], 'target': a['target'], 'blast_radius': a['blast_radius'], 'refused': True}
        for r in RULES:
            if r == 'APPROVAL_REQUIRED':
                why = '%s is approval-required (connector APPROVAL_FLOOR [\'rollback\', \'load_shed\']): no human approval was supplied' % a['kind']
                rules.append({'rule': r, 'result': 'FAIL', 'detail': why, 'values': {'action': a['kind'], 'approval_ref': None}})
                refusals.append({'rule': r, 'detail': why, 'values': {'action': a['kind'], 'approval_ref': None}})
            else:
                rules.append({'rule': r, 'result': 'PASS', 'detail': 'ok', 'values': {}})
    else:
        rules = [{'rule': 'CONTRACT_VALID', 'result': 'PASS', 'detail': 'ok', 'values': {}},
                 {'rule': 'APPROVAL_REQUIRED', 'result': 'NOT_APPLICABLE', 'detail': 'no action is selected', 'values': {}}]
    v = {'schema': 'odys.governance.verdict.v1', 'decision_id': d['decision_id'], 'decision_sha256': d['seal']['content_sha256'],
         'incident_id': INC, 'data_state': STATE, 'result': 'REFUSED' if refusals else 'ALLOWED', 'action': action, 'effective_mode': d['mode'],
         'refusals': refusals, 'rules': rules, 'evaluated_at': d['decided_at'], 'evaluated_at_ts': oc.ts_epoch(d['decided_at']) + 1.5,
         'policy': {'policy_id': 'synthetic-test-governance', 'version': 1, 'config_sha256': 'd' * 64}, 'approval_sha256': None,
         'execution': 'NEVER: C0 is not implemented; OBSERVE/SHADOW only', 'connector_request': None,
         'mission_control': {'odys.policy.evaluation.v1': {'decision_id': d['decision_id'], 'policy_id': 'synthetic-test-governance',
                                                            'rules': [{'rule_id': r['rule'], 'result': r['result']} for r in rules],
                                                            'blast_radius_budget': {'limit': 3, 'used': 0}},
                             'odys.safety.budget.v1': [{'budget_id': 'synthetic-test-governance:services', 'scope': 'blast_radius.services',
                                                        'limit': 3, 'consumed': 0, 'window': {'from_s': 0, 'to_s': 3600}}]}}
    v = stamp(v)
    v['ledger'] = {'seq': seq, 'sha256': oc.sha256_obj({'seq': seq, 'verdict': v['content_sha256']})}
    return v


def build():
    feats, scores, odd = build_inputs()
    offered = scores + odd
    ds, trs, prev, pc = [], [], None, None
    for i, cut in enumerate(CUTOFFS):
        latest, rejected = oc.select_scores(offered, BV, EP, STATE, cut)
        used = [latest[k]['seal']['content_sha256'] for k in sorted(latest)]
        ev = latest.get(('M5-D01', 'SERVICE', 'svc-001'))
        d, tr = decision(i, prev, pc, used, rejected, ev['seal']['content_sha256'] if (ev and i == 2) else None)
        ds.append(d)
        trs.append(tr)
        prev, pc = d['seal']['content_sha256'], d['sequence']['changes']
    return feats, offered, ds, trs, sequence(ds)


CASE_PREFIXES = (('ok-d0', 'ok-first-decision'), ('ok-d1', 'ok-reassessment'), ('ok-d2', 'ok-final-decision'),
                 ('d2-final-', 'final-decision-'), ('d0-', 'first-decision-'), ('d1-', 'reassessment-'), ('d2-', 'final-decision-'),
                 ('seq-', 'sequence-'))


def case_name(name):
    """A parity case name with the decision position spelled out (first decision, reassessment, final decision)."""
    for old, new in CASE_PREFIXES:
        if name == old or (old.endswith('-') and name.startswith(old)):
            return new + name[len(old):]
    return name


def parity(feats, offered, ds, trs, seq):
    cases, files = [], {}

    def put(name, rec):
        files[name] = rec
        return name

    def prob(name, rec):
        name = case_name(name)
        cases.append({'kind': 'problems', 'name': name, 'file': put(name + '.json', rec),
                      'schema_valid': not oc.schema_problems(rec, rec['schema']) if rec.get('schema') in oc.RULES else False,
                      'problems': oc.problems(rec)})

    def mut(rec, f, reseal=True):
        r = copy.deepcopy(rec)
        f(r)
        return oc.seal(r) if reseal else r

    sc, fr, d0, d1, d2 = offered[3], feats[1], ds[0], ds[1], ds[2]
    for n, r in (('ok-features', fr), ('ok-score', sc), ('ok-d0', d0), ('ok-d1', d1), ('ok-d2', d2), ('ok-trace', trs[1]), ('ok-sequence', seq),
                 ('ok-unbound', offered[-2])):
        prob(n, r)
    w = sc['binding']['window']
    prob('score-observed-after-window', mut(sc, lambda r: r['binding'].update(observed_through=T(75))))
    prob('score-window-inverted', mut(sc, lambda r: r['binding']['window'].update(to=w['from'])))
    prob('score-observed-within-tolerance', mut(sc, lambda r: r['binding'].update(observed_through=w['to'][:-1] + '.0000005Z')))
    prob('score-observed-beyond-tolerance', mut(sc, lambda r: r['binding'].update(observed_through=w['to'][:-1] + '.000002Z')))
    prob('score-observed-nanosecond', mut(sc, lambda r: r['binding'].update(observed_through=w['to'][:-1] + '.000000999Z')))
    # parity_evidence (added 2026-11-24): a score under M5_SHADOW_COMPUTATIONAL_PARITY, never golden parity
    pe = {'class': 'M5_SHADOW_COMPUTATIONAL_PARITY', 'historical_golden_parity': False, 'scope': 'SHADOW_ONLY',
          'evidence_sha256sums_sha256': 'c9a6e5a3a312fa229d32fb7663d28eb5b0aca9041133fa2eb7d702c5cb780add',
          'reference_package_sha256': 'f8efd3bc5883a65feae9fe8b3c41773c9d1bd3d9a3e1a2493e7a8e0d3c4a8e76',
          'limitations': ['SYNTHETIC test record: synthetic computational agreement only, NOT historical golden-vector parity']}
    prob('score-parity-evidence-ok', mut(sc, lambda r: r.update(parity_evidence=pe)))
    prob('score-parity-evidence-on-m1', mut(sc, lambda r: (r.update(parity_evidence=pe), r['stream'].update(stream_id='M1'))))
    prob('score-parity-evidence-thresholded', mut(sc, lambda r: (r.update(parity_evidence=pe, verdict='NOT_ANOMALOUS'),
                                                                 r['threshold'].update(defined=True, value=99.0))))
    prob('score-parity-evidence-golden-claim', mut(sc, lambda r: r.update(parity_evidence=dict(pe, historical_golden_parity=True))))
    prob('score-parity-evidence-no-limitations', mut(sc, lambda r: r.update(parity_evidence=dict(pe, limitations=[]))))
    prob('score-parity-evidence-not-scoreable', mut(sc, lambda r: r.update(parity_evidence=pe, status='NOT_SCOREABLE', score=None, verdict=None,
                                                                    not_scoreable={'reason': 'STALE_SOURCE', 'detail': 'SYNTHETIC'})))
    prob('score-parity-evidence-other-class', mut(sc, lambda r: r.update(parity_evidence=dict(pe, **{'class': 'GOLDEN_VECTOR_PARITY'}))))
    prob('features-observed-after-window', mut(fr, lambda r: r['source'].update(observed_through='2099-01-01T00:00:00Z')))
    prob('features-observed-tolerance', mut(fr, lambda r: r['source'].update(observed_through=fr['window']['to'][:-1] + '.000001Z')))
    prob('features-bad-subject', mut(fr, lambda r: r.update(subject={'kind': 'POD', 'id': 'x'})))
    prob('d1-idempotency-key', mut(d1, lambda r: r['candidate_actions'][0].update(idempotency_key='e' * 64)))
    prob('d0-expires-set', mut(d0, lambda r: r.update(expires_at=T(2955))))
    prob('d1-expires-null', mut(d1, lambda r: r.update(expires_at=None)))
    prob('d1-expires-before-decided', mut(d1, lambda r: r.update(expires_at=r['decided_at'])))
    prob('d1-no-expires-key', mut(d1, lambda r: r.pop('expires_at')))
    prob('d1-opened-after-cutoff', mut(d1, lambda r: r['incident'].update(opened_at=T(61))))
    prob('d1-no-cutoff', mut(d1, lambda r: r.pop('data_cutoff')))
    prob('d0-prev-set', mut(d0, lambda r: r['sequence'].update(previous_decision_sha256='f' * 64)))
    prob('d1-prev-null', mut(d1, lambda r: r['sequence'].update(previous_decision_sha256=None)))
    prob('d1-trigger-detection', mut(d1, lambda r: r['sequence'].update(trigger='DETECTION')))
    prob('d2-final-no-reason', mut(d2, lambda r: r['sequence'].update(final_reason=None)))
    prob('d1-outcome-after', mut(d1, lambda r: r['sequence']['changes'].update(outcome_after='REFUSE')))
    prob('d1-leading-after', mut(d1, lambda r: r['sequence']['changes'].update(leading_after='h-db')))
    prob('d1-diagnosis-flag', mut(d1, lambda r: r['sequence']['changes'].update(diagnosis_changed=False)))
    prob('d1-action-after', mut(d1, lambda r: r['sequence']['changes'].update(action_after=None)))
    prob('d0-before-state', mut(d0, lambda r: r['sequence']['changes'].update(outcome_before='REFUSE')))
    prob('d1-no-reasons', mut(d1, lambda r: r['sequence']['changes'].update(reasons=[])))
    prob('d1-reason-unknown-evidence', mut(d1, lambda r: r['sequence']['changes']['reasons'][0].update(evidence_ids=['ev-99'])))
    prob('d1-used-and-rejected', mut(d1, lambda r: r['inputs']['rejected_scores'].append(
        {'score_sha256': r['inputs']['score_sha256s'][0], 'reason': 'STALE', 'detail': 'test'})))
    prob('d1-tampered-seal', mut(d1, lambda r: r['confidence'].update(value=0.81), reseal=False))
    # explanation.bundle (optional): evidence, confidence arithmetic, scores, gates
    prob('d1-no-bundle', mut(d1, lambda r: r['explanation'].pop('bundle')))
    prob('d1-bundle-unknown-evidence', mut(d1, lambda r: r['explanation']['bundle']['deploy_risk'].update(evidence_ids=['ev-9', 'ev-10'])))
    prob('d1-bundle-confidence-value', mut(d1, lambda r: r['confidence'].update(value=0.7)))
    prob('d1-bundle-evidence-only-no-reason', mut(d1, lambda r: r['explanation']['bundle']['confidence'].update(evidence_only_reason=None)))

    def fused(r, value, *more):
        b = r['explanation']['bundle']
        c = b['confidence']
        row = {'score_sha256': None, 'verdict': 'ANOMALOUS', 'counted': True, 'weight': 0.15, 'reason': 'healthy',
               'level': 'ADVISE'}
        c.update(basis='EVIDENCE_AND_MODELS', model_part=1.0, model_weight=0.3, evidence_only_reason=None, value=value,
                 contributions=[dict(c['contributions'][0], weight=0.7), dict(row, source='M1', model_version='M1-TEST'),
                                dict(row, source='M3', model_version='M3-TEST')])
        b['model_health'].update(status='CORROBORATES', healthy=2, abstaining=0, counted=2)
        b['authority']['streams'] = [{'stream': 'M1', 'model_version': 'M1-TEST', 'level': 'ADVISE'},
                                     {'stream': 'M3', 'model_version': 'M3-TEST', 'level': 'ADVISE'}]
        r['confidence']['value'] = value
        for f in more:
            f(b)
    prob('d1-bundle-fused-ok', mut(d1, lambda r: fused(r, 0.86)))
    prob('d1-bundle-fused-arithmetic', mut(d1, lambda r: fused(r, 0.9)))
    # the confidence rule: weight pinned by basis, basis tied to the counted models (earned authority), model part from them
    prob('d1-bundle-fused-weight', mut(d1, lambda r: fused(r, 0.86, lambda b: b['confidence'].update(model_weight=1.0))))
    prob('d1-bundle-fused-no-models', mut(d1, lambda r: fused(r, 0.86, lambda b: b['model_health'].update(
        status='NO_MODEL_EVIDENCE', healthy=0, counted=0))))
    prob('d1-bundle-fused-none-counted', mut(d1, lambda r: fused(r, 0.86, lambda b: [
        x.update(counted=False, weight=0.0) for x in b['confidence']['contributions'][1:]])))
    prob('d1-bundle-fused-model-part', mut(d1, lambda r: fused(r, 0.86, lambda b: b['confidence']['contributions'][2].update(
        verdict='NOT_ANOMALOUS'))))
    prob('d1-bundle-fused-status-contradicts', mut(d1, lambda r: fused(r, 0.86, lambda b: b['model_health'].update(
        status='CONTRADICTS'))))
    prob('d1-bundle-fused-one-advise-model', mut(d1, lambda r: fused(r, 0.86, lambda b: (
        b['confidence'].update(contributions=b['confidence']['contributions'][:2]),
        b['confidence']['contributions'][1].update(weight=0.3), b['model_health'].update(healthy=1, counted=1)))))
    prob('d1-bundle-shadow-counted', mut(d1, lambda r: fused(r, 0.86, lambda b: (
        b['confidence']['contributions'][2].update(level='SHADOW'), b['authority']['streams'][1].update(level='SHADOW')))))
    prob('d1-bundle-authority-missing-stream', mut(d1, lambda r: fused(r, 0.86, lambda b: b['authority'].update(
        streams=b['authority']['streams'][:1]))))
    prob('d1-bundle-authority-duplicate', mut(d1, lambda r: r['explanation']['bundle']['authority']['streams'].append(
        dict(r['explanation']['bundle']['authority']['streams'][0]))))
    prob('d1-bundle-evidence-only-weight', mut(d1, lambda r: r['explanation']['bundle']['confidence'].update(model_weight=0.3)))
    prob('d1-bundle-evidence-only-counted', mut(d1, lambda r: r['explanation']['bundle']['confidence']['contributions'].append(
        {'source': 'M4', 'score_sha256': None, 'verdict': 'ANOMALOUS', 'counted': True, 'weight': 0.0, 'reason': 'test',
         'level': 'ADVISE', 'model_version': 'M4-TEST'})))
    # the action basis: rule evidence, or ACT_LOW models for a LOW action only; models never justify a HIGH action
    prob('d1-basis-none-with-action', mut(d1, lambda r: r['explanation']['bundle']['action_basis'].update(basis='NONE')))
    prob('d1-basis-rules-weak-grade', mut(d1, lambda r: r['confidence'].update(evidence_grade='WEAK')))
    prob('d1-basis-model-for-rollback', mut(d1, lambda r: fused(r, 0.86, lambda b: (
        b['confidence']['contributions'][1].update(level='ACT_LOW'), b['authority']['streams'][0].update(level='ACT_LOW'),
        b['action_basis'].update(basis='MODEL_AUTHORITY', stream_ids=['M1'])))))
    prob('d1-basis-streams-without-model', mut(d1, lambda r: r['explanation']['bundle']['action_basis'].update(
        stream_ids=['M1'])))

    def act_low_restart(r, level='ACT_LOW'):
        fused(r, 0.86)
        b = r['explanation']['bundle']
        b['confidence']['contributions'][1].update(level=level)
        b['authority']['streams'][0].update(level=level)
        b['action_basis'] = {'basis': 'MODEL_AUTHORITY', 'stream_ids': ['M1'], 'reason': 'M1 at ACT_LOW scores svc-001 ANOMALOUS'}
        for a in r['candidate_actions']:
            a.update(status='SELECTED' if a['kind'] == 'restart' else 'REJECTED',
                     rejection_reason=None if a['kind'] == 'restart' else 'a rollback needs rule evidence')
        r['outcome']['selected_action_id'] = 'a-restart'
        b['expected_effect'].update(action_id='a-restart', kind='restart')
        b['gates'][2].update(result='NOT_APPLICABLE', evidence_ids=[], reason='no rollback proposed: no rollout evidence needed')
        r['confidence']['evidence_grade'] = 'WEAK'
        r['sequence']['changes']['action_after'] = next(a['idempotency_key'] for a in r['candidate_actions']
                                                        if a['kind'] == 'restart')
    prob('d1-basis-act-low-restart', mut(d1, act_low_restart))
    prob('d1-basis-advise-restart', mut(d1, lambda r: act_low_restart(r, 'ADVISE')))
    # ROLLOUT PASS tied to cited rollout evidence
    prob('d1-bundle-risk-no-evidence', mut(d1, lambda r: r['explanation']['bundle']['deploy_risk'].update(evidence_ids=[], rollout_at=None)))
    prob('d1-bundle-rollout-pass-level-none', mut(d1, lambda r: r['explanation']['bundle']['deploy_risk'].update(
        level='NONE', score=0.0, evidence_ids=[], rollout_at=None, seconds_before_onset=None)))
    prob('d1-bundle-rollout-pass-foreign-evidence', mut(d1, lambda r: r['explanation']['bundle']['gates'][2].update(evidence_ids=['ev-1'])))
    prob('d1-bundle-rollout-pass-no-evidence', mut(d1, lambda r: r['explanation']['bundle']['gates'][2].update(evidence_ids=[])))
    # the expected effect of the SELECTED action, and bundle times within the cutoff
    prob('d1-bundle-effect-not-selected', mut(d1, lambda r: r['explanation']['bundle']['expected_effect'].update(
        action_id='a-restart', kind='restart')))
    prob('d0-bundle-effect-nothing-selected', mut(d0, lambda r: r['explanation']['bundle']['expected_effect'].update(
        action_id='a-rollback', kind='rollback')))
    prob('d1-bundle-rollout-after-cutoff', mut(d1, lambda r: r['explanation']['bundle']['deploy_risk'].update(rollout_at=T(600))))
    prob('d1-bundle-window-after-cutoff', mut(d1, lambda r: r['explanation']['bundle']['evidence_window'].update(
        to=T(600), onset=T(600))))
    prob('d1-bundle-evaluation-not-at-cutoff', mut(d1, lambda r: r['explanation']['bundle']['evaluation_window'].update(
        {'from': T(0)})))
    prob('d1-bundle-windows-unordered', mut(d1, lambda r: (r['explanation']['bundle']['evidence_window'].update({'from': T(300)}),
                                                           r['explanation']['bundle']['evaluation_window'].update(to=r['data_cutoff']))))
    prob('d1-bundle-unused-score', mut(d1, lambda r: r['explanation']['bundle']['confidence']['contributions'].append(
        {'source': 'M1', 'score_sha256': 'b' * 64, 'verdict': 'ANOMALOUS', 'counted': False, 'weight': 0.0, 'reason': 'test'})))
    prob('d1-bundle-duplicate-gate', mut(d1, lambda r: r['explanation']['bundle']['gates'].append(
        copy.deepcopy(r['explanation']['bundle']['gates'][1]))))
    prob('d1-bundle-failed-gates', mut(d1, lambda r: [g.update(result='FAIL') for g in r['explanation']['bundle']['gates']]))
    prob('d1-bundle-rollout-not-passed', mut(d1, lambda r: r['explanation']['bundle']['gates'][2].update(result='NOT_APPLICABLE')))
    prob('d1-bundle-bad-image-id', mut(d1, lambda r: r['explanation']['bundle']['deploy_risk'].update(image_id='sha256:abc')))
    prob('seq-index-gap', mut(seq, lambda r: r['decisions'][1].update(index=5)))
    prob('seq-cutoff-order', mut(seq, lambda r: r['decisions'][2].update(data_cutoff=r['decisions'][1]['data_cutoff'])))
    prob('seq-cutoff-nanosecond', mut(seq, lambda r: r['decisions'][2].update(data_cutoff=r['decisions'][1]['data_cutoff'][:-1] + '.000000001Z')))
    prob('seq-trigger-order', mut(seq, lambda r: r['decisions'][0].update(trigger='SCHEDULED_REASSESSMENT')))
    prob('seq-too-many', mut(seq, lambda r: r['schedule'].update(max_reassessments=1)))
    prob('seq-horizon', mut(seq, lambda r: r['schedule'].update(horizon_s=59.9999995)))
    prob('seq-horizon-beyond', mut(seq, lambda r: r['schedule'].update(horizon_s=59.99)))
    prob('seq-no-incident-final', mut(seq, lambda r: r.update(incident_id=None)))
    prob('seq-no-incident-empty', mut(seq, lambda r: r.update(incident_id=None, final_reason='NO_INCIDENT', decisions=[])))
    prob('seq-incident-empty', mut(seq, lambda r: r.update(decisions=[])))
    prob('seq-tampered', mut(seq, lambda r: r.update(mode='OBSERVE' if r['mode'] == 'SHADOW' else 'SHADOW'), reseal=False))

    # score admission
    def adm(name, rec, cutoff, data_state=STATE, subject=None, view_window=None, max_age_s=None, view=BV, episode=EP):
        reason, detail = oc.score_admission(rec, view, episode, data_state, cutoff, subject=subject, view_window=view_window, max_age_s=max_age_s)
        cases.append({'kind': 'admission', 'name': name, 'file': put('adm-' + name + '.json', rec),
                      'params': {'brainview_sha256': view, 'episode_ref': episode, 'data_state': data_state, 'cutoff': cutoff, 'subject': subject,
                                 'view_window': view_window, 'max_age_s': max_age_s},
                      'reason': reason, 'detail': detail,
                      'detail_exact': reason not in (None, 'SCHEMA_OR_RULES_INVALID')})
    to = w['to']
    adm('admitted', sc, CUTOFFS[1])
    adm('at-cutoff', sc, to)
    adm('future', sc, w['from'])
    adm('future-nanosecond', sc, to[:-1] + '.000000999Z')
    adm('future-within-tolerance', sc, T(29, '9999995'))
    adm('future-just-beyond-tolerance', sc, T(29, '999998'))
    adm('future-beyond-tolerance', mut(sc, lambda r: r['binding']['window'].update(to=to[:-1] + '.000002Z')), to)
    adm('unbound', offered[-2], CUTOFFS[1])
    adm('view-mismatch', offered[-1], CUTOFFS[1])
    adm('episode-mismatch', mut(sc, lambda r: r['binding'].update(episode_ref='ep-other')), CUTOFFS[1])
    # an experimental evidence class is observation only (2026-11-24); a binding problem is still reported first
    adm('experimental-shadow', mut(sc, lambda r: r.update(parity_evidence=pe)), CUTOFFS[1])
    adm('experimental-shadow-wrong-episode', mut(sc, lambda r: (r.update(parity_evidence=pe), r['binding'].update(episode_ref='ep-other'))), CUTOFFS[1])
    adm('subject-mismatch', sc, CUTOFFS[1], subject={'kind': 'SERVICE', 'id': 'svc-002'})
    adm('subject-match', sc, CUTOFFS[1], subject={'kind': 'SERVICE', 'id': 'svc-001'})
    view_end = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(int(oc.ts_epoch(VIEW['window']['end']))))
    adm('outside-view', sc, CUTOFFS[1], view_window={'start': T(20), 'end': view_end})
    adm('inside-view', sc, CUTOFFS[1], view_window={'start': VIEW['window']['start'], 'end': VIEW['window']['end']})
    adm('stale', sc, T(555), max_age_s=60)
    adm('stale-boundary', sc, T(75), max_age_s=60)
    adm('stale-fraction', sc, T(91, '25'), max_age_s=61.2)
    adm('replay-into-synthetic', sc, CUTOFFS[1], data_state='REPLAY')
    adm('synthetic-into-live', sc, CUTOFFS[1], data_state='LIVE')
    adm('artifact-unverified', mut(sc, lambda r: r['artifact'].update(hash_verified=False)), CUTOFFS[1])
    adm('not-scoreable-unverified', mut(offered[2], lambda r: r['artifact'].update(hash_verified=False)), CUTOFFS[1])
    adm('tampered', mut(sc, lambda r: r.update(score=0.99), reseal=False), CUTOFFS[1])
    adm('rebound-after-seal', mut(sc, lambda r: r['binding']['subject'].update(id='svc-002'), reseal=False), CUTOFFS[1])
    adm('rules-invalid', mut(sc, lambda r: r['binding'].update(observed_through=T(75))), CUTOFFS[1])
    adm('schema-invalid', mut(sc, lambda r: r['binding'].pop('observed_through')), CUTOFFS[1])
    adm('not-a-score', d1, CUTOFFS[1])

    # select_scores over everything offered at each cutoff
    for i, cut in enumerate(CUTOFFS):
        latest, rejected = oc.select_scores(offered, BV, EP, STATE, cut)
        cases.append({'kind': 'select', 'name': 'select-d%d' % i, 'files': ['offered-%02d.json' % k for k in range(len(offered))],
                      'params': {'brainview_sha256': BV, 'episode_ref': EP, 'data_state': STATE, 'cutoff': cut},
                      'latest': {'%s|%s|%s' % k: v['score_id'] for k, v in sorted(latest.items())}, 'rejected': rejected})
    for k, r in enumerate(offered):
        put('offered-%02d.json' % k, r)

    # sequence_problems
    def seqcase(name, s, decs):
        names = []
        for k, d in enumerate(decs):
            names.append(put('sequence-decision-%s-%d.json' % (name, k), d))
        cases.append({'kind': 'sequence', 'name': name, 'file': put('sequence-%s.json' % name, s), 'decisions': names,
                      'problems': oc.sequence_problems(s, decs)})
    seqcase('valid', seq, ds)
    seqcase('missing-decision', seq, ds[:2])
    seqcase('swapped', seq, [ds[1], ds[0], ds[2]])
    seqcase('invalid-decision', seq, [ds[0], mut(ds[1], lambda r: r['confidence'].update(value=0.1), reseal=False), ds[2]])
    seqcase('foreign-decision', seq, [ds[0], ds[1], mut(ds[2], lambda r: r['incident'].update(episode_ref='ep-00000000000000000000'))])
    other_seq = mut(seq, lambda r: r.update(final_reason='HORIZON_REACHED'))
    seqcase('final-reason-differs', other_seq, ds)
    entry = mut(seq, lambda r: r['decisions'][1].update(data_cutoff=T(55)))
    seqcase('entry-cutoff-differs', entry, ds)
    no_prev = mut(ds[1], lambda r: r['sequence'].update(previous_decision_sha256='a' * 64))
    seqcase('broken-chain', seq, [ds[0], no_prev, ds[2]])
    return cases, files


def main():
    feats, offered, ds, trs, seq = build()
    out = os.path.join(HERE, 'records', TAG)
    shutil.rmtree(out, ignore_errors=True)
    for f in feats:
        write(out, f['feature_record_id'] + '.json', f)
    for s in offered:
        write(out, s['score_id'] + '.json', s)
    for d, t in zip(ds, trs):
        write(out, d['decision_id'] + '.json', d)
        write(out, t['trace_id'] + '.json', t)
    write(out, seq['sequence_id'] + '.json', seq)
    gov = os.path.join(HERE, 'governance', TAG)
    shutil.rmtree(gov, ignore_errors=True)
    for k, d in enumerate(ds):
        write(gov, 'verdict-%d.json' % k, verdict(d, k + 1))
    # evaluator-only SYNTHETIC evaluations (odys.decision.evaluation.v1 projection) carrying canary tokens: the
    # browser no-truth checks must find them on the evaluator server and never on the Brain-safe server
    ev = os.path.join(HERE, 'evaluations', TAG)
    shutil.rmtree(ev, ignore_errors=True)
    for k, d in enumerate(ds):
        write(ev, 'evaluation-%d.json' % k, {
            'subject_sha256': d['seal']['content_sha256'],
            'truth_seal': 'sha256:' + hashlib.sha256(('ODYS-CANARY-TRUTH-7d1e-%d' % k).encode()).hexdigest(),
            'verdict': 'SYNTHETIC-TEST:ODYS-CANARY-VERDICT-7d1e',
            'measures': [{'name': 'odys_canary_measure_7d1e', 'value': 1.0}, {'name': 'detection_delay_s', 'value': 15.0 + k}],
            'evaluator_tool_sha256': hashlib.sha256(b'ODYS-CANARY-TOOL-7d1e').hexdigest()})
    cases, files = parity(feats, offered, ds, trs, seq)
    par = os.path.join(HERE, 'python-parity')
    shutil.rmtree(par, ignore_errors=True)
    for name, rec in files.items():
        write(par, name, rec)
    write(par, 'MANIFEST.json', {'note': 'Python verdicts of contracts/odys_contracts.py over SYNTHETIC test records (gen_incident_records.py)',
                                 'cases': cases})
    print('%d records, %d verdicts, %d parity cases' % (len(feats) + len(offered) + 2 * len(ds) + 1, len(ds), len(cases)))


if __name__ == '__main__':
    main()
