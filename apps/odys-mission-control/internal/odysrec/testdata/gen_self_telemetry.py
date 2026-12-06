"""Regenerate the odysrec self-telemetry TEST FIXTURE with the real producer (factory/self_observability.py collect).

    python3 -I internal/odysrec/testdata/gen_self_telemetry.py [OUT]

Writes self-telemetry-test-fixture/ next to this file (or OUT): SELF-TELEMETRY.json (odys.self-telemetry.v1) and
odys-self.prom. The input is a small SYNTHETIC run tree built here with fixed values (no pipeline run, no wall clock):
one episode with two sealed-decision stand-ins, their governance verdicts, M1/M3 score records, two incident reports
and one CONFORMANCE.json where the conformance checker writes it (<post-seal>/run/<episode>/), so every panel of
Mission Control has something to show. It is a TEST FIXTURE, never a record of a real run. The output is deterministic: running this twice gives the same bytes.
"""
import json
import os
import shutil
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..'))
sys.path.insert(0, REPO)
from factory import self_observability as so  # noqa: E402

EP = 'ep-0000000000000000f001'


def put(root, rel, obj):
    p = os.path.join(root, rel)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, 'w') as fh:
        json.dump(obj, fh)


def build(ps):
    run = os.path.join(ps, 'run')
    os.makedirs(os.path.join(ps, 'evidence'))
    put(run, 'SUMMARY.brain.json', {'data_state': 'SYNTHETIC', 'episodes': [
        {'episode_id': EP, 'models_rc': 0, 'models_wall_s': 2.5, 'brain_wall_s': 1.4, 'incident_id': 'inc-fixture-0001'}]})
    put(run, EP + '/brain/run.json', {'wall_s': 1.1})
    put(run, EP + '/brain/sequence.json', {'incident_id': 'inc-fixture-0001', 'data_state': 'SYNTHETIC',
                                           'schedule': {'policy_sha256': '2' * 64}})
    for i, (kind, term, rounds, queries) in enumerate([('rollback', 'CONFIDENT', 2, 6), (None, 'NO_FURTHER_QUERIES', 1, 3)]):
        cands = [{'kind': kind, 'status': 'SELECTED'}] if kind else []
        put(run, EP + '/brain/d%03d/decision.json' % i, {'decision_id': 'dec-fixture-%d' % i, 'mode': 'OBSERVE',
                                                         'candidate_actions': cands,
                                                         'investigation': {'rounds': rounds, 'queries': queries, 'termination': term}})
        put(run, EP + '/brain/d%03d/run.json' % i, {'wall_s': 0.25 + 0.1 * i, 'investigation_wall_s': 0.05 + 0.01 * i})
    put(run, EP + '/governance-seq/d000/VERDICT.json', {
        'decision_id': 'dec-fixture-0', 'result': 'REFUSED', 'refusals': [{'rule': 'APPROVAL_REQUIRED'}, {'rule': 'BLAST_RADIUS'}],
        'action': {'kind': 'rollback'}, 'evaluated_at_ts': 1767225600, 'policy': {'policy_sha256': '3' * 64},
        'approval_request': {'decision_hash': '4' * 64},
        'rules': [{'rule': 'TOKEN_BUCKET_ACTION', 'result': 'PASS', 'values': {'bucket': 'action:rollback', 'tokens': 2}},
                  {'rule': 'TOKEN_BUCKET_GLOBAL', 'result': 'PASS', 'values': {'bucket': 'global', 'tokens': 5}},
                  {'rule': 'COOLDOWN', 'result': 'FAIL', 'values': {}}]})
    put(run, EP + '/governance-seq/d001/VERDICT.json', {
        'decision_id': 'dec-fixture-1', 'result': 'ALLOWED', 'refusals': [], 'action': None, 'evaluated_at_ts': 1767225630,
        'policy': {'policy_sha256': '3' * 64}, 'rules': []})
    put(run, '_governance/approvals/%s/REQUEST-0001.json' % ('4' * 64), {
        'requested_at': '2026-01-01T00:00:00Z', 'expires_at': '2026-01-01T00:10:00Z'})
    for sid, scores in (('M1', [0.1, 0.12, 0.11, 0.09, 0.1, 0.13, 0.1, 0.11, 0.6, 0.7]), ('M3', [0.3, 0.31])):
        for w, sc in enumerate(scores):
            put(run, EP + '/models/scores/sc-%s-svc-001-w%02d.json' % (sid, w), {
                'schema': 'odys.model.score.v1', 'status': 'SCORED', 'score': sc, 'stream': {'stream_id': sid,
                                                                                             'frozen_candidate_id': sid + '-FIXTURE'},
                'runtime': {'duration_ms': 3.0 + w % 3}, 'data_quality': {'missing_fraction': 0.0 if w % 4 else 0.25},
                'binding': {'subject': {'kind': 'SERVICE', 'id': 'svc-001'},
                            'window': {'to': '2026-01-01T00:%02d:%02dZ' % (w // 4, (w % 4) * 15)}}})
    put(run, EP + '/models/scores/sc-M4-svc-001-w00.json', {
        'schema': 'odys.model.score.v1', 'status': 'NOT_SCOREABLE', 'score': None, 'stream': {'stream_id': 'M4'},
        'not_scoreable': {'reason': 'INSUFFICIENT_HISTORY'}, 'runtime': {'duration_ms': 1.0},
        'binding': {'subject': {'kind': 'SERVICE', 'id': 'svc-001'}, 'window': {'to': '2026-01-01T00:00:00Z'}}})
    for i, (status, tin, tout, cost) in enumerate([('ACCEPTED', 1200, 300, 0.0081), ('REJECTED', 1100, 250, 0.0071)]):
        put(ps, 'reports/%s/d%03d/INCIDENT-REPORT.json' % (EP, i), {'llm': {
            'status': status, 'input_tokens': tin, 'output_tokens': tout, 'latency_ms': 2100 + 100 * i, 'cost_estimate_usd': cost}})
    put(ps, 'reports/%s/REPORT-STEP.json' % EP, {'status': 'DONE', 'started_at': '2026-01-01T00:20:00Z',
                                                  'finished_at': '2026-01-01T00:20:09Z'})
    put(run, EP + '/CONFORMANCE.json', {'schema': 'odys.conformance.v1', 'episode_id': EP, 'result': 'PASS', 'steps_checked': 7,
                                         'violations': [], 'spec': 'formal/OdysSafety.tla', 'checked_at': '2026-01-01T00:21:00Z'})
    os.makedirs(os.path.join(run, so.TELEMETRY_DIR))
    with open(os.path.join(run, so.TELEMETRY_DIR, so.TIMINGS_FILE), 'w') as fh:
        for stage, sec in (('governance', 0.42), ('evaluation', 1.7)):
            fh.write(json.dumps({'stage': stage, 'seconds': sec, 'end': 1767226000.0, 'episodes': [EP]}, sort_keys=True) + '\n')
    return run


def main():
    out = sys.argv[1] if len(sys.argv) > 1 else os.path.join(HERE, 'self-telemetry-test-fixture')
    tmp = tempfile.mkdtemp(prefix='odys-self-telemetry-fixture-')
    try:
        run = build(os.path.join(tmp, 'post'))
        so._errors[0] = 0
        reg, rec, _ = so.collect([run])
        os.makedirs(out, exist_ok=True)
        with open(os.path.join(out, so.RECORD_FILE), 'w') as fh:
            fh.write(json.dumps(rec, indent=1, sort_keys=True) + '\n')
        with open(os.path.join(out, so.METRICS_FILE), 'w') as fh:
            fh.write(reg.text())
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    print(out)


if __name__ == '__main__':
    main()
