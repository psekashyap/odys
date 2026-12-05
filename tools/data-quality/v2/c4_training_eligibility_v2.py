"""Day 8 c4 (v2): AUTHORITATIVE external training-eligibility verdict for ONE sealed stage (DIAGNOSTIC/UNQUALIFIED; read-only on evidence).
CHANGES vs v1 (c4_training_eligibility.py sha256 880f43ba9b1e4888dec5f2b7917940e8bcb943d87de2d4cc2f30e5d3a7ea51fa), and nothing else:
  * DQ_SHA pins stage_evidence_dq_v2.py (R10) instead of stage_evidence_dq_v1.py (7f982ba4...).
  * the validator report must carry schema day8-eng.c3.stage-evidence-dq.v2 (else TOOL_ERROR).
  * the verdict record schema is day8-c4.training-eligibility.v2 (c4_corpus_build_v2.py reads v1 and v2 records).
Fault qualification, telemetry completeness and training eligibility stay separate outcomes. The embedded arena-gate manifest
verdict is only an INPUT: the external verdict can never be more permissive than it, and an external rejection always wins.
Usage: c4_training_eligibility.py STAGE STAGE_DIR KIND(gate|episode) OUT.json(new) --dq-tool PATH --seal-file F
       --expect-source REV --expect-gate-sha H --expect-image DIGEST --expect-bundle SHA --expect-episode-id ID [--expect-cluster-uid UID]
Runs the pinned evidence/DQ validator itself (never trusts a cached DQ result). Exit: 0 ELIGIBLE, 3 INELIGIBLE or NOT_APPLICABLE
(gate), 5 the validator itself demands a HALT (telemetry/evidence/identity/safety), 1 tool/input error."""
import argparse, hashlib, json, os, subprocess, sys, tempfile
DQ_SHA = '67443e83d3eda029035b680469afce3fbee478c3adedb5d04b5831e97bf8ea84'
DQ_SCHEMA = 'day8-eng.c3.stage-evidence-dq.v2'
sha = lambda p: hashlib.sha256(open(p, 'rb').read()).hexdigest()


def main():
    a = argparse.ArgumentParser()
    for x in ('stage', 'stage_dir', 'kind', 'out'):
        a.add_argument(x)
    for x in ('--dq-tool', '--seal-file', '--expect-source', '--expect-gate-sha', '--expect-image', '--expect-bundle', '--expect-episode-id'):
        a.add_argument(x, required=True)
    a.add_argument('--expect-cluster-uid', default='5e5e0006-0000-4000-8000-5e5e00000006')
    a.add_argument('--expect-actuator')
    g = a.parse_args()
    if os.path.exists(g.out):
        print('TOOL_ERROR: %s exists (no cached verdict is ever reused)' % g.out); sys.exit(1)
    if os.path.realpath(g.out).startswith(os.path.realpath(g.stage_dir) + os.sep):
        print('TOOL_ERROR: the verdict is never written into the stage evidence'); sys.exit(1)
    if sha(g.dq_tool) != DQ_SHA:
        print('TOOL_ERROR: evidence/DQ validator is not the pinned tool'); sys.exit(1)
    with tempfile.TemporaryDirectory() as td:
        dqo = os.path.join(td, 'dq.json')
        argv = [sys.executable, '-I', g.dq_tool, g.stage_dir, g.kind, '--seal-file', g.seal_file, '--expect-source', g.expect_source,
                '--expect-gate-sha', g.expect_gate_sha, '--expect-image', g.expect_image, '--expect-cluster-uid', g.expect_cluster_uid, '--out', dqo]
        if g.expect_actuator:
            argv += ['--expect-actuator', g.expect_actuator]
        p = subprocess.run(argv, capture_output=True, text=True)
        if p.returncode not in (0, 3, 5) or not os.path.isfile(dqo):
            print('TOOL_ERROR: validator exit %d: %s' % (p.returncode, (p.stderr or p.stdout).strip()[-300:])); sys.exit(1)
        dq = json.load(open(dqo)); dq_raw_sha = sha(dqo)
    if dq.get('exit_code') != p.returncode or dq.get('tool_sha256') not in (None, DQ_SHA) or dq.get('schema') != DQ_SCHEMA:
        print('TOOL_ERROR: validator output inconsistent with its exit code / tool identity'); sys.exit(1)
    ids = dq.get('identities') or {}
    reasons = []
    fails = [k for k, v in (dq.get('requirements') or {}).items() if isinstance(v, dict) and v.get('status') == 'FAIL']
    if fails:
        reasons.append('requirements FAIL: ' + ', '.join(sorted(fails)))
    for k, v in (('validator_exit', p.returncode == 0), ('seal_ok', dq.get('seal_ok') is True), ('evidence_complete', dq.get('evidence_complete') is True),
                 ('telemetry_integrity', dq.get('telemetry_integrity') == 'OK'), ('no_halt', not dq.get('halt'))):
        if not v:
            reasons.append('%s not satisfied (%r)' % (k, {'validator_exit': p.returncode, 'seal_ok': dq.get('seal_ok'), 'evidence_complete': dq.get('evidence_complete'),
                                                            'telemetry_integrity': dq.get('telemetry_integrity'), 'no_halt': dq.get('halt')}[k]))
    if g.kind == 'episode':
        for k, want in (('source_revision', g.expect_source), ('generator_sha', g.expect_source), ('gate_sha256', g.expect_gate_sha), ('runtime_image_digest', g.expect_image),
                        ('world_bundle_sha256', g.expect_bundle), ('episode_id', g.expect_episode_id), ('cluster_uid', g.expect_cluster_uid)):
            if ids.get(k) != want:
                reasons.append('identity %s=%r != expected %r' % (k, ids.get(k), want))
        if dq.get('trainability') != 'TRAINABLE':
            reasons.append('trainability %r (validator; never upgraded)' % dq.get('trainability'))
        if dq.get('arena_gate_disposition') != 'TRAINABLE':
            reasons.append('embedded arena-gate disposition %r' % dq.get('arena_gate_disposition'))
        verdict = 'ELIGIBLE' if not reasons else 'INELIGIBLE'
        if verdict == 'INELIGIBLE' and dq.get('arena_gate_disposition') == 'TRAINABLE':
            reasons.insert(0, 'EXTERNAL_DQ_REJECTION_OVERRIDES_EMBEDDED_TRAINABLE')
    else:
        verdict = 'NOT_APPLICABLE'
    rec = {'schema': 'day8-c4.training-eligibility.v2', 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'authoritative': True, 'stage': g.stage, 'kind': g.kind,
           'stage_dir': os.path.realpath(g.stage_dir), 'stage_seal_sha256': sha(os.path.join(g.stage_dir, 'SHA256SUMS')) if os.path.isfile(os.path.join(g.stage_dir, 'SHA256SUMS')) else None,
           'outcomes': {'technical_outcome': dq.get('technical_outcome'), 'telemetry_integrity': dq.get('telemetry_integrity'), 'evidence_complete': dq.get('evidence_complete'),
                        'embedded_arena_gate_disposition': dq.get('arena_gate_disposition'), 'validator_trainability': dq.get('trainability')},
           'training_eligibility': verdict, 'reasons': reasons, 'halt': dq.get('halt') or [], 'validator': {'sha256': DQ_SHA, 'exit': p.returncode, 'output_sha256': dq_raw_sha, 'argv': argv[2:]},
           'expected_identity': {'source': g.expect_source, 'gate': g.expect_gate_sha, 'image': g.expect_image, 'bundle': g.expect_bundle, 'episode_id': g.expect_episode_id},
           'identities': ids}
    json.dump(rec, open(g.out, 'x'), indent=1, sort_keys=True)
    print(json.dumps({'stage': g.stage, 'training_eligibility': verdict, 'validator_exit': p.returncode, 'reasons': reasons[:4]}))
    sys.exit(5 if p.returncode == 5 else (0 if verdict == 'ELIGIBLE' else 3))


try:
    main()
except SystemExit:
    raise
except BaseException as e:
    print('TOOL_ERROR: %r' % e); sys.exit(1)
