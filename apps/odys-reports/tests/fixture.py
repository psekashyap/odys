"""A post-seal output directory laid out as local_env.post_seal writes it, from the committed SYNTHETIC revision-2 records
(apps/odys-mission-control/internal/odysrec/testdata, generated and sealed by gen_incident_records.py with contracts/odys_contracts.py).

    <out>/run/<ep>/brain/sequence.json                 odys.decision.sequence.v1   (Brain plane)
    <out>/run/<ep>/brain/dNNN/decision.json            odys.decision.v2            (Brain plane)
    <out>/run/<ep>/governance-seq/dNNN/VERDICT.json    odys.governance.verdict.v1  (governance)

and, beside them, evaluator files that carry a canary (CANARY), so a test can prove they are never read or repeated:
    <out>/run/<ep>/SCORECARD.json, <out>/run/CAMPAIGN-SCORECARD.json, <out>/run/<ep>/eval/EVALUATION.json,
    <out>/run/<ep>/APPENDED.json, <out>/evidence/evaluator/SCENARIOS.json
"""
import json
import os

TESTS = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(os.path.dirname(TESTS)))
TESTDATA = os.path.join(REPO, 'apps', 'odys-mission-control', 'internal', 'odysrec', 'testdata')
EP = 'ep-5e0000045e5e5e5e5e5e'
CANARY = 'CANARY-EVALUATOR-TRUTH-7f3a'


def _load(*parts):
    with open(os.path.join(TESTDATA, *parts)) as f:
        return json.load(f)


def _dump(path, obj):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        json.dump(obj, f, indent=1, sort_keys=True)


def decisions():
    return [_load('records', 'synthetic-incident', 'dec-test-%d.json' % i) for i in range(3)]


def build(out, verdicts=True, evaluator=True):
    """Write the post-seal layout into `out` (a new directory). Returns `out`."""
    run = os.path.join(out, 'run', EP)
    _dump(os.path.join(run, 'brain', 'sequence.json'), _load('records', 'synthetic-incident', 'sequence-test-0001.json'))
    for i, d in enumerate(decisions()):
        _dump(os.path.join(run, 'brain', 'd%03d' % i, 'decision.json'), d)
        if verdicts:
            _dump(os.path.join(run, 'governance-seq', 'd%03d' % i, 'VERDICT.json'),
                  _load('governance', 'synthetic-incident', 'verdict-%d.json' % i))
    if evaluator:
        truth = {'schema': 'odys.episode-scorecard.v1', 'verdict': CANARY, 'injected_fault': CANARY, 'root_cause': CANARY}
        for p in (os.path.join(run, 'SCORECARD.json'), os.path.join(out, 'run', 'CAMPAIGN-SCORECARD.json'),
                  os.path.join(run, 'eval', 'EVALUATION.json'), os.path.join(run, 'APPENDED.json'),
                  os.path.join(out, 'evidence', 'evaluator', 'SCENARIOS.json')):
            _dump(p, truth)
    return out


LIVE_PATHS = '/home/someone/.local/odys/clusters/c1'     # absolute journal paths a live record names: never reported


def live(out, episode=EP, **over):
    """<out>/live/<ep>/LIVE-LOOP.json as the live loop writes it (odys.live-loop.v1): one LOW restart executed, one HIGH
    rollback denied."""
    rec = {'schema': 'odys.live-loop.v1', 'episode_id': episode, 'namespace': 'arena-' + episode, 'mode': 'auto',
           'campaign_id': 'campaign-x', 'started_at': '2026-11-14T10:09:00Z', 'ended_at': '2026-11-14T10:32:00Z',
           'ended_reason': 'LANE_ENDED', 'governance_state': LIVE_PATHS + '/connector/governance',
           'ledger': {'from_seq': 41, 'to_seq': 57, 'head_sha256_before': '1' * 64, 'head_sha256_after': '2' * 64},
           'connector_state': LIVE_PATHS + '/connector/state', 'intervention_audit_dir': LIVE_PATHS + '/connector/interventions',
           'approvals_root': LIVE_PATHS + '/connector/approvals', 'incident_id': 'inc-live-1',
           'decisions': [{'seq': 3, 'decision_id': 'dec-l3', 'decision_sha256': '3' * 64, 'decision_hash': '4' * 64,
                          'view_sha256': '5' * 64, 'verdict': 'ALLOWED', 'tier': 'LOW', 'executed': True},
                         {'seq': 5, 'decision_id': 'dec-l5', 'decision_sha256': '6' * 64, 'decision_hash': '7' * 64,
                          'view_sha256': '8' * 64, 'verdict': 'PENDING_APPROVAL', 'tier': 'HIGH', 'executed': False}],
           'executions': [{'decision_id': 'dec-l3', 'action': 'restart',
                           'target': {'namespace': 'arena-' + episode, 'workload': {'kind': 'deployment', 'name': 'checkout'}},
                           'pre_intervention_sha256': '9' * 64, 'outcome': 'SUCCEEDED',
                           'started_at': '2026-11-14T10:12:00Z', 'finished_at': '2026-11-14T10:12:04Z'}],
           'approvals': [{'decision_hash': '7' * 64, 'requested_at': '2026-11-14T10:14:00Z', 'answer': 'DENIED',
                          'answered_at': '2026-11-14T10:15:30Z'}]}
    rec.update(over)
    _dump(os.path.join(out, 'live', episode, 'LIVE-LOOP.json'), rec)
    return rec


def grounded(b):
    """A narrative of one report input that passes the strict grounding check: every sentence restates the decision
    record (evidence decision:record) in its own words and cites it."""
    d = b['decision']
    facts = (d['index'], b['episode_ref'], d['outcome']['kind'], d['confidence']['value'])
    said = 'The decision %s of episode %s ended with the outcome %s, with confidence %s [ev:decision:record].' % facts
    when = 'The decision %s was decided at %s [ev:decision:record].' % (d['index'], d['decided_at'])
    body = {'Summary': said, 'Impact': said, 'Timeline': when, 'Likely root cause': said, 'Evidence': said + ' ' + when}
    return '\n\n'.join('## %s\n\n%s' % (s, body[s]) for s in ('Summary', 'Impact', 'Timeline', 'Likely root cause', 'Evidence')) + '\n'
