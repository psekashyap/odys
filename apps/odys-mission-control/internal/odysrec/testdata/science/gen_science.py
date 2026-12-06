"""SYNTHETIC episode science records for the labelled Mission Control demo (stdlib; deterministic).

Writes synthetic-incident/synthetic-fixture/EPISODE-SCIENCE-STEP.json and its science/EPISODE-SCIENCE-RECORDS.jsonl in the
shapes of apps/odys-cli/episode_science_step.py and factory/tools/episode_science.py, for the synthetic episode
of records/synthetic-incident. The verdicts are what the real tools give a retrospective episode with no registration and
no healthy control: Q1 VALID, Q2 REFUSE. They describe no real episode. The tool hashes are all-zero on purpose: no
real tool produced these files.

    python3 -I -B gen_science.py        # from this directory
"""
import hashlib
import json
import os

HERE = os.path.dirname(os.path.abspath(__file__))
EP = 'ep-5e0000045e5e5e5e5e5e'
Q1 = ['execution_validity', 'world_started', 'fault_applied', 'fault_effect', 'telemetry_available',
      'observation_window', 'recovery_classified', 'cleanup_and_sealing']
Q2 = [('q1_valid', None), ('causal_timing', 'TIMING_SIDE_CHANNEL_PRESENT'), ('feature_completeness', None),
      ('data_leakage', None), ('healthy_control', 'HEALTHY_CONTROL_UNAVAILABLE'),
      ('randomization_independence', 'RANDOMIZATION_NOT_REGISTERED'), ('dataset_provenance', None),
      ('train_test_separation', 'SPLIT_NOT_ASSIGNED'),
      ('blinding', 'BLINDING_NON_BLIND_RETROSPECTIVE_DATA_STATE_REPLAY'),
      ('qualification_protocol', 'QUALIFY_INSUFFICIENT_EVIDENCE'),
      ('prospective_registration', 'PROSPECTIVE_REGISTRATION_MISSING')]


def crit(cid, reason):
    st = 'PASS' if reason is None else ('FAIL' if reason == 'TIMING_SIDE_CHANNEL_PRESENT' or reason.startswith('BLINDING') else 'MISSING')
    return {'id': cid, 'reason': reason, 'source': 'SYNTHETIC fixture (gen_science.py)', 'status': st, 'value': None}


def main():
    out = os.path.join(HERE, 'synthetic-incident', 'synthetic-fixture')
    os.makedirs(os.path.join(out, 'science'), exist_ok=True)
    q2_reasons = [r for _, r in Q2 if r]
    rec = {'schema': 'odys.factory.v2.episode-science.v1', 'episode_id': EP, 'scenario': 'SYNTHETIC',
           'execution_mode': 'FACTORY', 'q1': {'verdict': 'VALID', 'reasons': [], 'criteria': [crit(c, None) for c in Q1]},
           'q2': {'verdict': 'REFUSE', 'reasons': q2_reasons, 'criteria': [crit(c, r) for c, r in Q2]}}
    line = (json.dumps(rec, sort_keys=True, separators=(', ', ': ')) + '\n').encode()
    with open(os.path.join(out, 'science', 'EPISODE-SCIENCE-RECORDS.jsonl'), 'wb') as f:
        f.write(line)
    step = {'schema': 'odys.post-seal.episode-science-step.v1', 'status': 'OK', 'scope': 'CAMPAIGN', 'error': None,
            'started_at': '2026-01-01T00:00:00Z', 'finished_at': '2026-01-01T00:00:01Z',
            'records_sha256': hashlib.sha256(line).hexdigest(),
            'tools': {'dataset_provider.py': '0' * 64, 'episode_science.py': '0' * 64},
            'episodes': [{'episode_id': EP, 'lifecycle': 'SYNTHETIC', 'q1': 'VALID', 'q1_reasons': [],
                          'q2': 'REFUSE', 'q2_reasons': q2_reasons}]}
    with open(os.path.join(out, 'EPISODE-SCIENCE-STEP.json'), 'w') as f:
        json.dump(step, f, indent=1, sort_keys=True)
        f.write('\n')


if __name__ == '__main__':
    main()
