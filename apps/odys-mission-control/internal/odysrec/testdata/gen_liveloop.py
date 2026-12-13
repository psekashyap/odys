"""Regenerate the live remediation loop TEST FIXTURE (executed live records) for Mission Control.

    python3 -I internal/odysrec/testdata/gen_liveloop.py

Writes liveloop-test-fixture/ next to this file:
  live/<episode-id>/     the per-episode output of the live loop (INTERFACES §5: <post-seal root>/<campaign>/live/<ep>/),
                         in the live observer's layout (apps/odys-cli/live_observer.py): NNNN/OBSERVATION.json
                         (odys.live-observation.v1), each bound by sha256 to a LIVE-OBSERVER.jsonl line, and, once the
                         loop ended, LIVE-LOOP.json (odys.live-loop.v1)
    ep-0a0a0a0a0a0a0a0a0a0a  an ended episode in mode auto: 0001 a LOW restart ALLOWED and executed (governance executed
                         true), 0002 a HIGH rollback waiting for its approval, 0003 a view overtaken before it was processed
    ep-0b0b0b0b0b0b0b0b0b0b  an episode still running (no LIVE-LOOP.json yet): 0001 nothing to do
  connector-state/AUDIT.jsonl  the connector Engine's hash-chained journal (written by the real engine.AuditLog) holding the
                         request and the executed answer of decision 0001 (connector decision id gov:<decision id>,
                         factory/governance.py request_decision_id)

They are TEST FIXTURES written by hand in the producers' shapes: no Brain ran, no cluster was touched and nothing was
executed. They are never a demonstration of a real execution.
"""
import hashlib
import json
import os
import shutil
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..'))
OUT = os.path.join(HERE, 'liveloop-test-fixture')
sys.path.insert(0, REPO)
from factory.connector import engine as eng  # noqa: E402

ENDED, RUNNING = 'ep-0a0a0a0a0a0a0a0a0a0a', 'ep-0b0b0b0b0b0b0b0b0b0b'
T0 = 1800000000  # 2027-01-15T08:00:00Z


def iso(t):
    import time
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


def sha(b):
    return hashlib.sha256(b).hexdigest()


def models():
    return {'rc': 0, 'wall_s': 0.4, 'streams': {'M1': {'status_counts': {'SCORED': 1, 'NOT_SCOREABLE': 0}, 'reasons': {}}}}


def observation(ep, seq, status='OK', brain=None, governance=None, refusal=None):
    end = T0 + 15 * seq
    rec = {'schema': 'odys.live-observation.v1', 'episode_ref': ep, 'seq': seq, 'data_state': 'LIVE',
           'window': {'start': iso(T0), 'end': iso(end)},
           'view': {'file': 'live-%04d.brainview.json' % seq, 'sha256': sha(b'view %s %d' % (ep.encode(), seq))},
           'status': status, 'refusal': refusal,
           'timing': {'started_at': iso(end + 2), 'lag_s': 2.0, 'max_lag_s': 30, 'freshness': 'CURRENT'}}
    if status == 'OK':
        rec['view_used'] = '15s'
        rec['view_5s'] = {'status': 'OFF'}
        rec['models'] = models()
        rec['brain'] = dict({'rc': 0, 'wall_s': 0.3, 'data_state': 'LIVE', 'mode': 'AUTO_RECOVER'}, **brain)
        rec['governance'] = governance
        rec['timing']['finished_at'] = iso(end + 4)
    return rec


def write_episode(ep, recs, loop=None):
    d = os.path.join(OUT, 'live', ep)
    os.makedirs(d)
    lines = []
    for r in recs:
        os.makedirs(os.path.join(d, '%04d' % r['seq']))
        raw = json.dumps(r, indent=1, sort_keys=True).encode()
        with open(os.path.join(d, '%04d' % r['seq'], 'OBSERVATION.json'), 'wb') as f:
            f.write(raw)
        lines.append({'seq': r['seq'], 'status': r['status'], 'observation': '%04d/OBSERVATION.json' % r['seq'],
                      'sha256': sha(raw), 'cadence': None})
    with open(os.path.join(d, 'LIVE-OBSERVER.jsonl'), 'w') as f:
        f.writelines(json.dumps(x, sort_keys=True) + '\n' for x in lines)
    if loop is not None:
        with open(os.path.join(d, 'LIVE-LOOP.json'), 'w') as f:
            json.dump(loop, f, indent=1, sort_keys=True)


def main():
    shutil.rmtree(OUT, ignore_errors=True)
    os.makedirs(OUT)
    # the live loop's additions (lane L2): brain.{incident_id, sequence_index, sealed, decided_at, expires_at},
    # governance.{decision_hash, tier, ledger_seq, approval_request, connector, re_governed}
    restart = {'decision_id': 'dec-live-loop-0001', 'decision_sha256': sha(b'decision 1'), 'outcome': 'RECOMMEND',
               'selected_action_id': 'act-restart-checkout', 'leading_hypothesis': 'h-crashloop-checkout',
               'confidence': {'value': 0.82, 'evidence_grade': 'STRONG'}, 'incident_id': 'inc-live-loop-1',
               'sequence_index': 1, 'sealed': True, 'decided_at': iso(T0 + 15), 'expires_at': iso(T0 + 615)}
    rollback = {'decision_id': 'dec-live-loop-0002', 'decision_sha256': sha(b'decision 2'), 'outcome': 'RECOMMEND',
                'selected_action_id': 'act-rollback-checkout', 'leading_hypothesis': 'h-bad-deploy-checkout',
                'confidence': {'value': 0.74, 'evidence_grade': 'MODERATE'}, 'incident_id': 'inc-live-loop-1',
                'sequence_index': 2, 'sealed': True, 'decided_at': iso(T0 + 30), 'expires_at': iso(T0 + 630)}
    executed = {'result': 'ALLOWED', 'disposition': 'ACTION_ALLOWED', 'effective_mode': 'AUTO_RECOVER',
                'action': {'kind': 'restart', 'target': 'deployment/checkout'}, 'refusals': [], 'tier': 'LOW',
                'decision_hash': sha(b'hash 1'), 'ledger_seq': 2, 'approval_request': None, 're_governed': False,
                'connector': {'decision_id': 'gov:dec-live-loop-0001', 'status': 'ACCEPTED'},
                'connector_status': 'ACCEPTED', 'executed': True}
    pending = {'result': 'PENDING_APPROVAL', 'disposition': 'ACTION_REFUSED', 'effective_mode': 'AUTO_RECOVER',
               'action': {'kind': 'rollback', 'target': 'deployment/checkout'}, 'tier': 'HIGH',
               'refusals': [{'rule': 'APPROVAL_REQUIRED', 'detail': 'the approval of a HIGH action is pending (odys approve)'}],
               'decision_hash': sha(b'hash 2'), 'ledger_seq': 3, 're_governed': True, 'connector': None,
               'approval_request': {'decision_hash': sha(b'hash 2'), 'requested_at': iso(T0 + 35), 'expires_at': iso(T0 + 635)},
               'connector_status': None, 'executed': False}
    write_episode(ENDED, [
        observation(ENDED, 1, brain=restart, governance=executed),
        observation(ENDED, 2, brain=rollback, governance=pending),
        observation(ENDED, 3, status='SKIPPED_STALE', refusal='superseded by view 4 before it could be processed'),
    ], loop={
        'schema': 'odys.live-loop.v1', 'episode_id': ENDED, 'namespace': 'arena-' + ENDED, 'mode': 'auto',
        'campaign_id': 'campaign-test-fixture', 'started_at': iso(T0), 'ended_at': iso(T0 + 900),
        'ended_reason': 'LANE_ENDED', 'governance_state': '/fixture/connector/governance',
        'ledger': {'from_seq': 1, 'to_seq': 4, 'head_sha256_before': '0' * 64, 'head_sha256_after': sha(b'head')},
        'connector_state': '/fixture/connector/state', 'intervention_audit_dir': '/fixture/connector/interventions',
        'approvals_root': '/fixture/connector/approvals', 'incident_id': 'inc-live-loop-1',
        'decisions': [
            {'seq': 1, 'decision_id': restart['decision_id'], 'decision_sha256': restart['decision_sha256'],
             'decision_hash': sha(b'hash 1'), 'view_sha256': sha(b'view 1'), 'verdict': 'ALLOWED', 'tier': 'LOW', 'executed': True,
             're_governed': False},
            {'seq': 2, 'decision_id': rollback['decision_id'], 'decision_sha256': rollback['decision_sha256'],
             'decision_hash': sha(b'hash 2'), 'view_sha256': sha(b'view 2'), 'verdict': 'PENDING_APPROVAL', 'tier': 'HIGH',
             'executed': False, 're_governed': True}],
        'executions': [{'decision_id': restart['decision_id'], 'action': 'restart',
                        'target': {'namespace': 'arena-' + ENDED, 'workload': {'kind': 'deployment', 'name': 'checkout'}},
                        'pre_intervention_sha256': sha(b'pre 1'), 'outcome': 'SUCCEEDED', 'started_at': iso(T0 + 20),
                        'finished_at': iso(T0 + 24), 'connector_decision_id': 'gov:' + restart['decision_id'],
                        'connector_status': 'ACCEPTED'}],
        'approvals': [{'decision_hash': sha(b'hash 2'), 'requested_at': iso(T0 + 35), 'answer': 'EXPIRED',
                       'answered_at': iso(T0 + 635), 'expires_at': iso(T0 + 635), 'expired_by': 'REQUEST_TTL'}]})
    write_episode(RUNNING, [observation(RUNNING, 1, brain={'decision_id': 'dec-live-loop-0101', 'decision_sha256': sha(b'decision 3'),
                                                           'outcome': 'NO_ACTION_NEEDED', 'selected_action_id': None},
                                        governance={'result': 'NOT_GOVERNED', 'disposition': 'NO_ACTION', 'effective_mode': 'AUTO_RECOVER',
                                                    'action': None, 'refusals': [], 'connector_status': None, 'executed': False})])

    # the connector journal: the request and executed answer of decision 0001 (governance.request_decision_id)
    os.makedirs(os.path.join(OUT, 'connector-state'))
    log = eng.AuditLog(os.path.join(OUT, 'connector-state', 'AUDIT.jsonl'))
    cid = 'gov:' + restart['decision_id']
    req = {'decision_id': cid, 'requested_mode': 'AUTO_RECOVER', 'action': {'type': 'restart', 'params': {}},
           'correlation': {'experiment_id': ENDED, 'incident_id': 'inc-live-loop-1'},
           'target': {'namespace': 'arena-' + ENDED, 'workload': {'kind': 'deployment', 'name': 'checkout'}}}
    log.append('REQUEST', T0 + 18, decision_id=cid, decision_hash=sha(b'hash 1'), request=req, request_sha256=sha(b'req 1'), valid=True)
    log.append('RESPONSE', T0 + 24, decision_id=cid, indexed=True, response={
        'decision_id': cid, 'decision_hash': sha(b'hash 1'), 'status': 'ACCEPTED', 'final_outcome': None, 'reasons': [],
        'received_at': iso(T0 + 18), 'execution_record': {'ok': True, 'rc': 0, 'timed_out': False},
        'mode': {'configured': 'AUTO_RECOVER', 'requested': 'AUTO_RECOVER', 'effective': 'AUTO_RECOVER', 'config_problems': []},
        'policy': {'tier': 'LOW', 'sha256': sha(b'policy')}})
    for root, dirs, files in os.walk(OUT):  # repository files: readable, not the producers' private modes
        for n in dirs:
            os.chmod(os.path.join(root, n), 0o755)
        for n in files:
            os.chmod(os.path.join(root, n), 0o644)
    print('wrote %s' % OUT)


if __name__ == '__main__':
    main()
