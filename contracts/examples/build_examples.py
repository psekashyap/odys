"""Deterministically (re)build the contract examples in this directory (stdlib only).

    python3 -I contracts/examples/build_examples.py          # writes the *.json examples next to this file
    python3 -I contracts/examples/build_examples.py --check  # exit 1 if a committed example differs

Values are SYNTHETIC unless stated otherwise. The M1 identity, artifact path and hash, the 1 % threshold and the
NOT_SCOREABLE reason in score.not-scoreable.json are the real six-stream state from
research/manifests/SIX-STREAM-INVENTORY.json (no stream is scoreable before Linux golden-vector parity).
"""
import hashlib
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
import odys_contracts as oc  # noqa: E402

REPO = os.path.dirname(os.path.dirname(HERE))


def model_root():
    """Where the model artifacts are read from (the rule of apps/odys-models/odys_models/common.model_root)."""
    env = os.environ.get('ODYS_MODEL_ROOT')
    if env:
        return os.path.abspath(os.path.expanduser(env))
    if os.path.isdir(os.path.join(REPO, 'research', 'manifests')):
        return REPO
    return os.path.abspath(os.path.expanduser('~/.odys/models'))


INVENTORY = os.path.join(model_root(), 'research', 'manifests', 'SIX-STREAM-INVENTORY.json')
GIT_SHA = '0' * 40                                          # synthetic producer revision
SYN_BRAINVIEW = hashlib.sha256(b'odys.contracts.example: synthetic brainview').hexdigest()
POLICY_SHA = hashlib.sha256(b'odys.contracts.example: synthetic policy').hexdigest()
AUTHORITY_SHA = hashlib.sha256(b'odys.contracts.example: synthetic model authority').hexdigest()
CONFIDENCE_RULE = ('confidence = evidence posterior when no healthy M1/M3/M4 model at ADVISE or ACT_LOW scores the leading '
                   'service; else 0.7 x evidence posterior + 0.3 x the share of those counted models scoring it ANOMALOUS '
                   '(SHADOW models are recorded only)')     # = odys_brain.explain.CONFIDENCE_RULE


def _file_sha(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


def m1():
    with open(INVENTORY) as fh:
        inv = json.load(fh)
    s = next(x for x in inv['streams'] if x['stream'] == 'M1')
    art = next(a for a in s['primary_artifacts'] if a['repo_path'].endswith('detector.joblib'))
    return s, art, _file_sha(INVENTORY)


def features():
    s, _, _ = m1()
    names = list(s['features_ordered'])
    feats = []
    for n in names:
        if n == 'http_latency_mean_s':
            feats.append({'name': n, 'value': 0.0123, 'missing': False, 'missing_reason': None,
                          'inputs': ['/metrics/3/samples', '/metrics/2/samples']})
        else:
            feats.append({'name': n, 'value': None, 'missing': True, 'missing_reason': 'NOT_IN_SOURCE', 'inputs': []})
    nm = sum(f['missing'] for f in feats)
    return oc.seal({
        'schema': 'odys.model.features.v1', 'feature_record_id': 'fr-example-0001', 'data_state': 'SYNTHETIC',
        'feature_contract': {'contract_id': 'M1-RULES-V2-SC-CORE-N2R.features', 'names': names,
                             'names_sha256': oc.sha256_obj(names), 'n_features': len(names), 'required_interval_s': 5},
        'source': {'schema_version': 'arena.brainview.v1', 'sha256': SYN_BRAINVIEW, 'episode_ref': 'example-episode',
                   'sample_interval_s': 15, 'cadence_ok': False},
        'window': {'index': 7, 'from': '2026-11-14T10:01:45Z', 'to': '2026-11-14T10:02:00Z', 'length_s': 15,
                   'alignment': 'FIXED_GRID_FROM_SOURCE_START'},
        'features': feats,
        'missingness': {'n_missing': nm, 'missing_fraction': nm / len(feats)},
        'data_quality': {'sample_coverage': 1.0, 'max_gap_s': 15, 'source_completeness': 'COMPLETE'},
        'leakage': {'label_aligned': False, 'truth_inputs_read': False, 'window_phase_aligned': False,
                    'scan': {'method': 'truth-token-scan.v1', 'result': 'PASS'}},
        'provenance': {'producer': 'example-feature-builder', 'producer_version': '0', 'source_git_sha': GIT_SHA,
                       'produced_at': '2026-11-14T10:02:01Z'},
    })


def _score_common(fr, status):
    return {'schema': 'odys.model.score.v1', 'mode': 'SHADOW',
            'feature_record': {'feature_record_id': fr['feature_record_id'], 'content_sha256': fr['seal']['content_sha256'],
                               'contract_id': fr['feature_contract']['contract_id']},
            'status': status,
            'runtime': {'started_at': '2026-11-14T10:02:02Z', 'duration_ms': 3.5, 'python': '3.12.3', 'packages': {},
                        'platform': 'linux-x86_64'},
            'data_quality': {'missing_fraction': fr['missingness']['missing_fraction'], 'cadence_ok': fr['source']['cadence_ok']},
            'produced_at': '2026-11-14T10:02:02Z'}


def score_not_scoreable(fr):
    s, art, inv_sha = m1()
    r = _score_common(fr, 'NOT_SCOREABLE')
    r.update({'score_id': 'sc-example-m1-0001', 'data_state': fr['data_state'],
              'stream': {'stream_id': 'M1', 'frozen_candidate_id': s['frozen_candidate_id'], 'kind': 'RULES',
                         'direction': s['direction']},
              'artifact': {'path': art['repo_path'], 'sha256': art['sha256'], 'inventory_sha256': inv_sha, 'hash_verified': True},
              'score': None,
              'not_scoreable': {'reason': 'GOLDEN_VECTOR_PARITY_UNVERIFIED',
                                'detail': 'Mac x86_64 -> Linux reproduction is not verified (SIX-STREAM-INVENTORY shadow_readiness)'},
              'threshold': {'defined': True, 'value': s['thresholds']['0.01']['value'], 'source': '1% grouped 5-fold train-OOF'},
              'verdict': None,
              'contributions': {'supported': False, 'method': None, 'values': []}})
    return oc.seal(r)


def score_scored(fr):
    r = _score_common(fr, 'SCORED')
    r.update({'score_id': 'sc-example-syn-0001', 'data_state': 'SYNTHETIC',
              'stream': {'stream_id': 'M5-D01', 'frozen_candidate_id': 'SYNTHETIC-EXAMPLE', 'kind': 'FITTED_FORMULA',
                         'direction': 'HIGHER_IS_MORE_ANOMALOUS'},
              'artifact': {'path': 'research/ml5/SYNTHETIC-EXAMPLE.json', 'sha256': SYN_BRAINVIEW,
                           'inventory_sha256': SYN_BRAINVIEW, 'hash_verified': True},
              'score': 0.42, 'not_scoreable': None,
              'threshold': {'defined': False, 'value': None, 'source': 'none fitted (M5 streams have no threshold)'},
              'verdict': 'NO_THRESHOLD',
              'contributions': {'supported': True, 'method': 'FORMULA_TERMS',
                                'values': [{'feature': 'http_latency_mean_s', 'contribution': 0.42}]}})
    return oc.seal(r)


EVIDENCE = [
    {'evidence_id': 'ev-1', 'kind': 'METRIC', 'source_sha256': SYN_BRAINVIEW, 'json_pointer': '/metrics/4',
     'summary': 'svc-001 5xx ratio rose from 0.0 to 0.22 after 10:10:44Z'},
    {'evidence_id': 'ev-2', 'kind': 'K8S_STATUS', 'source_sha256': SYN_BRAINVIEW, 'json_pointer': '/kubernetes/events/0',
     'summary': 'Deployment svc-001 scaled a new ReplicaSet at 10:10:44Z'},
    {'evidence_id': 'ev-3', 'kind': 'TRACE', 'source_sha256': SYN_BRAINVIEW, 'json_pointer': '/traces/12',
     'summary': 'errors originate in svc-001 server spans, not in its downstream calls'},
    {'evidence_id': 'ev-4', 'kind': 'METRIC', 'source_sha256': SYN_BRAINVIEW, 'json_pointer': '/metrics/9',
     'summary': 'datastore d0 latency unchanged across the incident'},
]


def trace():
    t = {'schema': 'odys.investigation.trace.v1', 'trace_id': 'tr-example-0001', 'incident_id': 'inc-example-0001',
         'decision_id': 'dec-example-0001', 'data_state': 'SYNTHETIC',
         'budget': {'max_rounds': 3, 'max_queries': 8, 'max_wall_s': 30, 'read_only': True},
         'rounds': [
             {'round': 1, 'started_at': '2026-11-14T10:11:30Z',
              'queries': [{'query_id': 'q-1', 'kind': 'K8S_STATUS', 'target': 'deployment/svc-001', 'read_only': True,
                           'purpose_hypothesis_ids': ['h-deploy'], 'result_sha256': SYN_BRAINVIEW,
                           'result_summary': 'new ReplicaSet at incident onset', 'evidence_ids': ['ev-2']}],
              'hypothesis_updates': [{'hypothesis_id': 'h-deploy', 'prior': 0.4, 'posterior': 0.7,
                                      'reason': 'rollout coincides with onset', 'evidence_ids': ['ev-2']}]},
             {'round': 2, 'started_at': '2026-11-14T10:11:40Z',
              'queries': [{'query_id': 'q-2', 'kind': 'METRIC_RANGE', 'target': 'datastore d0 latency', 'read_only': True,
                           'purpose_hypothesis_ids': ['h-db'], 'result_sha256': SYN_BRAINVIEW,
                           'result_summary': 'no change', 'evidence_ids': ['ev-4']},
                          {'query_id': 'q-3', 'kind': 'TRACE_LOOKUP', 'target': 'svc-001 error spans', 'read_only': True,
                           'purpose_hypothesis_ids': ['h-deploy', 'h-db'], 'result_sha256': SYN_BRAINVIEW,
                           'result_summary': 'errors originate in svc-001', 'evidence_ids': ['ev-3']}],
              'hypothesis_updates': [{'hypothesis_id': 'h-db', 'prior': 0.3, 'posterior': 0.05,
                                      'reason': 'datastore latency flat', 'evidence_ids': ['ev-4']},
                                     {'hypothesis_id': 'h-deploy', 'prior': 0.7, 'posterior': 0.85,
                                      'reason': 'errors are local to svc-001', 'evidence_ids': ['ev-3']}]}],
         'termination': 'CONFIDENT', 'started_at': '2026-11-14T10:11:30Z', 'ended_at': '2026-11-14T10:11:50Z'}
    return oc.seal(t)


def explanation_bundle(sc):
    """The SYNTHETIC explanation bundle of the example decision (its one score, M1, abstains: evidence-only confidence)."""
    abstained = 'abstained: NOT_SCOREABLE (%s)' % sc['not_scoreable']['reason']
    rollout = ('a rollout shortly before the onset; its image is not identified: rollout of svc-001 to revision 7 to an '
               'unidentified image at 2026-11-14T10:10:44.000Z, 16 s before the onset')
    return {
        'evidence_window': {'from': '2026-11-14T10:00:00Z', 'onset': '2026-11-14T10:11:00Z', 'to': '2026-11-14T10:11:45Z'},
        'top_signals': [
            {'label': 'a rollout of svc-001 started within 180s before onset or after it', 'source': 'TELEMETRY', 'weight': 6.0,
             'evidence_ids': ['ev-2'], 'stream_id': None, 'features': []},
            {'label': 'own regression (errors x22 relative to baseline), as a bad rollout would cause', 'source': 'TELEMETRY',
             'weight': 4.0, 'evidence_ids': ['ev-1'], 'stream_id': None, 'features': []}],
        'confidence': {
            'rule': CONFIDENCE_RULE,
            'value': 0.85, 'basis': 'EVIDENCE_ONLY', 'evidence_part': 0.85, 'model_part': None, 'model_weight': 0.0,
            'evidence_only_reason': 'every model abstained (1 M1/M3/M4 records)',
            'contributions': [
                {'source': 'EVIDENCE', 'score_sha256': None, 'verdict': None, 'counted': True, 'weight': 1.0,
                 'reason': 'posterior of the leading hypothesis from Brain-safe telemetry', 'level': None,
                 'model_version': None},
                {'source': 'M1', 'score_sha256': sc['seal']['content_sha256'], 'verdict': None, 'counted': False, 'weight': 0.0,
                 'reason': abstained, 'level': 'ADVISE', 'model_version': sc['stream']['frozen_candidate_id']}]},
        'model_health': {'status': 'NO_MODEL_EVIDENCE', 'healthy': 0, 'abstaining': 1, 'counted': 0,
                         'reason': 'every model abstained (1 M1/M3/M4 records)'},
        'authority': {'file_sha256': AUTHORITY_SHA,
                      'streams': [{'stream': 'M1', 'model_version': sc['stream']['frozen_candidate_id'], 'level': 'ADVISE'}]},
        'action_basis': {'basis': 'RULE_EVIDENCE', 'stream_ids': [],
                         'reason': 'evidence grade MODERATE from Brain-safe telemetry (rule evidence)'},
        'gates': [
            {'gate': 'MODEL_HEALTH', 'result': 'NOT_APPLICABLE', 'reason': 'every model abstained (1 M1/M3/M4 records)',
             'evidence_ids': []},
            {'gate': 'TELEMETRY_HEALTH', 'result': 'PASS', 'reason': 'the newest metric sample of svc-001 is 15 s before the cutoff',
             'evidence_ids': ['ev-1']},
            {'gate': 'ROLLOUT', 'result': 'PASS', 'reason': 'deploy risk MEDIUM: ' + rollout, 'evidence_ids': ['ev-2']}],
        'deploy_risk': {'level': 'MEDIUM', 'score': 0.6, 'basis': 'EVENTS', 'workload': 'svc-001', 'revision': 7, 'image_id': None,
                        'image_change': 'UNIDENTIFIED', 'rollout_at': '2026-11-14T10:10:44Z', 'seconds_before_onset': 16.0,
                        'reason': rollout, 'evidence_ids': ['ev-2']},
        'expected_effect': {'action_id': 'a-rollback', 'kind': 'rollback', 'signals': ['HTTP 5xx ratio svc-001'],
                            'effect': 'rollback deployment/svc-001 addresses BAD_DEPLOY at svc-001; expected: HTTP 5xx ratio '
                                      'svc-001 back inside the baseline band'},
        'evaluation_window': {'from': '2026-11-14T10:11:45Z', 'to': '2026-11-14T10:17:45Z',
                              'rule': 'the expected effect holds when no monitored signal is outside its baseline band at two '
                                      'consecutive reassessment cutoffs (every 30 s) within 360 s of the cutoff'}}


def decision(fr, sc, tr):
    d = {'schema': 'odys.decision.v2', 'decision_id': 'dec-example-0001', 'data_state': 'SYNTHETIC', 'mode': 'SHADOW',
         'brain': {'name': 'example-brain', 'version': '0', 'source_git_sha': GIT_SHA},
         'incident': {'incident_id': 'inc-example-0001', 'episode_ref': 'example-episode',
                      'opened_at': '2026-11-14T10:11:15Z', 'trigger_evidence_ids': ['ev-1']},
         'inputs': {'brainview_sha256': SYN_BRAINVIEW, 'feature_record_sha256s': [fr['seal']['content_sha256']],
                    'score_sha256s': [sc['seal']['content_sha256']], 'truth_accessed': False},
         'evidence': EVIDENCE,
         'hypotheses': [
             {'hypothesis_id': 'h-deploy', 'statement': 'the new svc-001 rollout introduced the errors', 'mechanism': 'BAD_DEPLOY',
              'suspected_component': 'svc-001', 'prior': 0.4, 'posterior': 0.85, 'status': 'LEADING',
              'supporting_evidence_ids': ['ev-1', 'ev-2', 'ev-3'], 'contradicting_evidence_ids': []},
             {'hypothesis_id': 'h-db', 'statement': 'datastore d0 slowness causes the errors', 'mechanism': 'DB_LOCK_CONTENTION',
              'suspected_component': 'datastore d0', 'prior': 0.3, 'posterior': 0.05, 'status': 'REFUTED',
              'supporting_evidence_ids': [], 'contradicting_evidence_ids': ['ev-4']}],
         'investigation': {'trace_id': tr['trace_id'], 'trace_sha256': tr['seal']['content_sha256'], 'rounds': 2, 'queries': 3,
                           'termination': 'CONFIDENT'},
         'candidate_actions': [
             {'action_id': 'a-rollback', 'kind': 'rollback', 'target': 'deployment/svc-001', 'params': {},
              'addresses_hypothesis_ids': ['h-deploy'], 'blast_radius': {'services': 1, 'pods': 1}, 'reversible': True,
              'status': 'SELECTED', 'rejection_reason': None},
             {'action_id': 'a-restart', 'kind': 'restart', 'target': 'deployment/svc-001', 'params': {},
              'addresses_hypothesis_ids': ['h-deploy'], 'blast_radius': {'services': 1, 'pods': 1}, 'reversible': True,
              'status': 'REJECTED', 'rejection_reason': 'a restart keeps the faulty revision'}],
         'outcome': {'kind': 'RECOMMEND', 'selected_action_id': 'a-rollback', 'refusal_reason': None},
         'confidence': {'value': 0.85, 'evidence_grade': 'MODERATE'},
         'policy': {'policy_id': 'example-policy', 'policy_sha256': POLICY_SHA, 'result': 'ALLOWED', 'reasons': []},
         'explanation': {'summary': 'svc-001 errors began with its rollout and stay local to it; recommend rollback (SHADOW, not executed)',
                         'claims': [{'claim': 'errors began when the new ReplicaSet started', 'evidence_ids': ['ev-1', 'ev-2']},
                                    {'claim': 'the datastore is not involved', 'evidence_ids': ['ev-4']}],
                         'bundle': explanation_bundle(sc)},
         'decided_at': '2026-11-14T10:11:55Z'}
    return oc.seal(d)


def build():
    fr = features()
    ns = score_not_scoreable(fr)
    tr = trace()
    return {'features.json': fr, 'score.not-scoreable.json': ns, 'score.scored-synthetic.json': score_scored(fr),
            'investigation-trace.json': tr, 'decision.json': decision(fr, ns, tr)}


def main(argv):
    bad = 0
    for name, rec in build().items():
        p = os.path.join(HERE, name)
        text = json.dumps(rec, indent=1, sort_keys=True) + '\n'
        if '--check' in argv:
            if not os.path.exists(p) or open(p).read() != text:
                print('DIFFERS', name)
                bad = 1
        else:
            with open(p, 'w') as fh:
                fh.write(text)
    return bad


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
