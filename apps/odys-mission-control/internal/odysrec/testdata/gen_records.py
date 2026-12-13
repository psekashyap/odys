"""Regenerate the odysrec TEST record sets (sealed and checked by the contracts' own Python sealer and checker).

    python3 -I internal/odysrec/testdata/gen_records.py

Writes, next to this file:
  records/bound-synthetic/   SYNTHETIC features, scores, trace and decision whose source is the reduced Factory P6 f06
                             BrainView (factory/tests/fixtures/brainview_episodes/f06/brainview.json, itself SYNTHETIC in the public
                             tree), with evidence pointers into it. Every value other than the cited BrainView is synthetic
                             test data; the feature window is the 15 s from the view's first Deployment rollout event.
  records/bound-replay/      the same records claiming REPLAY (to test REPLAY derivation from the hash binding). They are
                             TEST FIXTURES: the decision text says so, and they are never part of a demonstration.
  records/invalid/           records the reader must refuse: a sealed rule violation, a sealed reserved data state, an
                             evaluator record carrying the canary token, and an unknown schema.
All are derived from contracts/examples/*.json.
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
CANARY = 'ODYS-CANARY-EVAL-7f3a91c2'


def load(name):
    with open(os.path.join(EX, name)) as fh:
        return json.load(fh)


def sha_file(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


def check(rec, trace=None):
    p = oc.problems(rec)
    if not p and trace is not None:
        p = oc.decision_trace_problems(rec, trace)
    if p:
        raise SystemExit('%s: %s' % (rec.get('schema'), p))


def write(d, name, rec):
    os.makedirs(d, exist_ok=True)
    with open(os.path.join(d, name), 'w') as fh:
        json.dump(rec, fh, indent=1, sort_keys=True)
        fh.write('\n')


def build(state, tag):
    bv = sha_file(F06)
    feats = load('features.json')
    feats.update(feature_record_id='fr-test-%s-0001' % tag, data_state=state)
    feats['source'].update(sha256=bv, episode_ref='ep-5e0000045e5e5e5e5e5e')
    for f in feats['features']:
        if not f['missing']:
            f['inputs'] = ['/metrics/0/samples', '/metrics/1/samples']
    with open(F06) as fh:
        view = json.load(fh)
    roll = int(min(oc.ts_epoch(e['at']) for e in view['kubernetes']['events']
                   if e['object_kind'] == 'Deployment' and e['reason'] == 'ScalingReplicaSet'))
    iso = lambda t: time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))  # noqa: E731
    feats['window'].update({'from': iso(roll), 'to': iso(roll + 15), 'index': int((roll - oc.ts_epoch(view['window']['start'])) // 15)})
    feats = oc.seal(feats)
    check(feats)
    fref = {'content_sha256': feats['seal']['content_sha256'], 'contract_id': feats['feature_contract']['contract_id'],
            'feature_record_id': feats['feature_record_id']}

    m1 = load('score.not-scoreable.json')
    m1.update(score_id='sc-test-%s-m1' % tag, data_state=state, feature_record=fref)
    m1 = oc.seal(m1)
    check(m1)
    m5 = load('score.scored-synthetic.json')
    m5.update(score_id='sc-test-%s-m5d01' % tag, data_state=state, feature_record=fref)
    m5 = oc.seal(m5)
    check(m5)
    # two thresholded SCORED streams on one window that disagree (SYNTHETIC values)
    m2 = copy.deepcopy(m5)
    m2.pop('seal')
    m2.update(score_id='sc-test-%s-m2' % tag, score=0.9, verdict='ANOMALOUS',
              threshold={'defined': True, 'source': 'synthetic test threshold', 'value': 0.5})
    m2['stream'].update(stream_id='M2', kind='ISOLATION_FOREST', frozen_candidate_id='SYNTHETIC-TEST-M2')
    m2['contributions'] = {'method': None, 'supported': False, 'values': []}
    m2 = oc.seal(m2)
    check(m2)
    m3 = copy.deepcopy(m2)
    m3.pop('seal')
    m3.update(score_id='sc-test-%s-m3' % tag, score=0.1, verdict='NOT_ANOMALOUS')
    m3['stream'].update(stream_id='M3', kind='AUTOENCODER', frozen_candidate_id='SYNTHETIC-TEST-M3')
    m3 = oc.seal(m3)
    check(m3)

    dec = load('decision.json')
    tr = load('investigation-trace.json')
    did, tid, iid = 'dec-test-%s-0001' % tag, 'tr-test-%s-0001' % tag, 'inc-test-%s-0001' % tag
    tr.update(trace_id=tid, decision_id=did, incident_id=iid, data_state=state)
    for rnd in tr['rounds']:
        for q in rnd['queries']:
            q['result_sha256'] = bv
    tr = oc.seal(tr)
    check(tr)
    pointers = {'ev-1': '/metrics/0', 'ev-2': '/kubernetes/events/0', 'ev-3': '/traces/0', 'ev-4': '/metrics/999'}
    for e in dec['evidence']:
        e['source_sha256'] = bv
        e['json_pointer'] = pointers[e['evidence_id']]
    dec['evidence'].append({'evidence_id': 'ev-5', 'kind': 'MODEL_SCORE', 'source_sha256': m1['seal']['content_sha256'],
                            'json_pointer': '/not_scoreable/reason', 'summary': 'M1 is not scoreable (parity unverified)'})
    dec['evidence'].append({'evidence_id': 'ev-6', 'kind': 'METRIC', 'source_sha256': bv, 'json_pointer': '/metrics',
                            'summary': 'every metric series (too large to excerpt)'})
    dec.update(decision_id=did, data_state=state)
    dec['incident'].update(incident_id=iid, episode_ref='ep-5e0000045e5e5e5e5e5e')
    dec['inputs'].update(brainview_sha256=bv, feature_record_sha256s=[feats['seal']['content_sha256']],
                         score_sha256s=[m1['seal']['content_sha256'], m5['seal']['content_sha256'], m2['seal']['content_sha256'],
                                        m3['seal']['content_sha256']])
    dec['investigation'].update(trace_id=tid, trace_sha256=tr['seal']['content_sha256'])
    dec['explanation']['summary'] = 'TEST FIXTURE (%s): ' % tag + dec['explanation']['summary']
    dec = oc.seal(dec)
    check(dec, tr)
    return {'features.json': feats, 'score-m1.json': m1, 'score-m5d01.json': m5, 'score-m2.json': m2, 'score-m3.json': m3,
            'trace.json': tr, 'decision.json': dec}


def main():
    out = os.path.join(HERE, 'records')
    shutil.rmtree(out, ignore_errors=True)
    for state, tag in (('SYNTHETIC', 'bound-synthetic'), ('REPLAY', 'bound-replay')):
        for name, rec in build(state, tag).items():
            write(os.path.join(out, tag), name, rec)
    inv = os.path.join(out, 'invalid')
    dec = load('decision.json')
    dec.pop('seal')
    dec.update(decision_id='dec-test-invalid-two-leading')
    dec['hypotheses'][1]['status'] = 'LEADING'
    dec = oc.seal(dec)
    assert oc.problems(dec), 'rule violation expected'
    write(inv, 'rules-two-leading.json', dec)
    live = load('features.json')
    live.pop('seal')
    live.update(feature_record_id='fr-test-invalid-reserved', data_state='LIVE')
    live = oc.seal(live)
    write(inv, 'reserved-state.json', live)
    write(inv, CANARY + '-evaluation.json', {
        'subject_sha256': dec['seal']['content_sha256'], 'truth_seal': 'sha256:' + hashlib.sha256(CANARY.encode()).hexdigest(),
        'verdict': CANARY, 'measures': [{'name': CANARY, 'value': 1}], 'evaluator_tool_sha256': '0' * 64})
    write(inv, 'unknown-schema.json', {'schema': 'odys.something.v9', 'note': 'not a contract'})


if __name__ == '__main__':
    main()
