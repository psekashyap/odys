"""DQ v4c eligibility (compound phase): c4_training_eligibility_v4.py (8e7bf715, unchanged in tools/day9/dq4) with a repeatable
--expect-actuator forwarded in order to stage_evidence_dq_v4c.py (pinned by DQ_SHA), report schema day8-eng.c3.stage-evidence-dq.v4c
and record schema day8-c4.training-eligibility.v4c (expected_identity.actuator is the list). Everything else is v4's.

Day 9 LW-2 (v4): AUTHORITATIVE-CANDIDATE external training-eligibility verdict for ONE sealed stage
(DIAGNOSTIC/UNQUALIFIED; read-only on evidence). PROPOSED until a human adopts the v4 pins (externaldq.AuthorityV4Proposed).
CHANGES vs v3 (tools/day9/dq3/c4_training_eligibility_v3.py sha256 0cdbf1588951b118ab93e3c397113cbfc2917d8fcba1c2eafc326a16ee994b9e),
and nothing else:
  E4-1 (LW-2) --expect-scenario S is REQUIRED for KIND healthy|fault, passed to the validator (V4-2) and recorded in
              expected_identity.scenario; decide() also requires the validator identity expected_scenario == S and
              requirement ID_SCENARIO explicitly PASS for those kinds (absent is never a pass).
  E4-2        DQ_SHA pins stage_evidence_dq_v4.py; report schema day8-eng.c3.stage-evidence-dq.v4; record schema
              day8-c4.training-eligibility.v4.
v3 header (unchanged):
Day 9 release closure (v3): AUTHORITATIVE-CANDIDATE external training-eligibility verdict for ONE sealed stage
(DIAGNOSTIC/UNQUALIFIED; read-only on evidence). PROPOSED until a human adopts the v3 pins (externaldq.AuthorityV3Proposed).
CHANGES vs v2 (tools/day9/a4/dq/c4_training_eligibility_v2.py sha256 cb6cb09af76bfc7698536449b7719fff04d80131b87e5e0eeda6d61be3e26ca5),
and nothing else (Day 9 defects A4-P1-2/A4-P1-3, M18/M19):
  E3-1 (M18)  --expect-cluster-uid is REQUIRED (no Day 8 cluster default) and is recorded in expected_identity, so a
              re-derivation (c4_corpus_build_v3.py) uses the cluster the verdict was made for, on any cluster.
  E3-2 (M19)  the validator report must carry tool_sha256 equal to the pin (absent was accepted).
  E3-3        an ELIGIBLE episode verdict also needs SEAL, SEAL_PIN and ID_CLUSTER explicitly PASS in the validator report
              (an absent requirement is never a pass).
  E3-4        DQ_SHA pins stage_evidence_dq_v3.py; report schema must be day8-eng.c3.stage-evidence-dq.v3; the verdict
              record schema is day8-c4.training-eligibility.v3; --expect-actuator is recorded when given.
  E3-5        the decision is the pure function decide() (testable without a stage); it applies E3-1..E3-3, so it is
              stricter than v2, never more permissive. A blank (whitespace) expectation never matches (R1-F10).
  E3-6 (D9-025) KIND healthy | fault is accepted as an ARM-ASSERTING episode verdict: the validator runs with that kind
              (it cross-checks the arm against the stage's own launch record) and the record carries kind "episode" and
              arm_kind. v1/v2 returned NOT_APPLICABLE for any kind but episode, so the Day 9 controller (which passes
              healthy/fault, productionrun/d9.go) could never obtain an episode verdict: every slot failed closed to X01.
              Any other KIND is a tool error (exit 1).
Fault qualification, telemetry completeness and training eligibility stay separate outcomes. The embedded arena-gate manifest
verdict is only an INPUT: the external verdict can never be more permissive than it, and an external rejection always wins.
Usage: c4_training_eligibility_v3.py STAGE STAGE_DIR KIND(gate|episode|healthy|fault) OUT.json(new) --dq-tool PATH --seal-file F
       --expect-source REV --expect-gate-sha H --expect-image DIGEST --expect-bundle SHA --expect-episode-id ID
       --expect-cluster-uid UID [--expect-actuator X]
Runs the pinned evidence/DQ validator itself (never trusts a cached DQ result). Exit: 0 ELIGIBLE, 3 INELIGIBLE or NOT_APPLICABLE
(gate), 5 the validator itself demands a HALT (telemetry/evidence/identity/safety), 1 tool/input error."""
import argparse, hashlib, json, os, subprocess, sys, tempfile
DQ_SHA = '31252f088c18e6fa098356012f647bca094428d46ee0ec0cb7e3534b3ca54bb2'
DQ_SCHEMA = 'day8-eng.c3.stage-evidence-dq.v4c'
RECORD_SCHEMA = 'day8-c4.training-eligibility.v4c'
REQUIRED_PASS = ('SEAL', 'SEAL_PIN', 'ID_CLUSTER')
EPISODE_KINDS = ('episode', 'healthy', 'fault')
sha = lambda p: hashlib.sha256(open(p, 'rb').read()).hexdigest()


def decide(kind, dq, dq_exit, expect):
    """Verdict and reasons from one validator report. expect: source, gate, image, bundle, episode_id, cluster_uid."""
    ids = dq.get('identities') or {}
    req = dq.get('requirements') or {}
    reasons = []
    fails = [k for k, v in req.items() if isinstance(v, dict) and v.get('status') == 'FAIL']
    if fails:
        reasons.append('requirements FAIL: ' + ', '.join(sorted(fails)))
    for k, v in (('validator_exit', dq_exit == 0), ('seal_ok', dq.get('seal_ok') is True), ('evidence_complete', dq.get('evidence_complete') is True),
                 ('telemetry_integrity', dq.get('telemetry_integrity') == 'OK'), ('no_halt', not dq.get('halt'))):
        if not v:
            reasons.append('%s not satisfied (%r)' % (k, {'validator_exit': dq_exit, 'seal_ok': dq.get('seal_ok'), 'evidence_complete': dq.get('evidence_complete'),
                                                            'telemetry_integrity': dq.get('telemetry_integrity'), 'no_halt': dq.get('halt')}[k]))
    if kind not in EPISODE_KINDS:
        return 'NOT_APPLICABLE', reasons
    for k in REQUIRED_PASS:
        st = (req.get(k) or {}).get('status') if isinstance(req.get(k), dict) else None
        if st != 'PASS':
            reasons.append('requirement %s is %r, not PASS (absent is never a pass)' % (k, st))
    for k, want in (('source_revision', expect['source']), ('generator_sha', expect['source']), ('gate_sha256', expect['gate']),
                    ('runtime_image_digest', expect['image']), ('world_bundle_sha256', expect['bundle']), ('episode_id', expect['episode_id']),
                    ('cluster_uid', expect['cluster_uid'])):
        if not (want or '').strip() or ids.get(k) != want:
            reasons.append('identity %s=%r != expected %r' % (k, ids.get(k), want))
    if kind in ('healthy', 'fault'):      # E4-1: the contract scenario is bound for the Day 9 arm kinds
        if not (expect.get('scenario') or '').strip() or ids.get('expected_scenario') != expect.get('scenario'):
            reasons.append('identity expected_scenario=%r != expected %r' % (ids.get('expected_scenario'), expect.get('scenario')))
        st = (req.get('ID_SCENARIO') or {}).get('status') if isinstance(req.get('ID_SCENARIO'), dict) else None
        if st != 'PASS':
            reasons.append('requirement ID_SCENARIO is %r, not PASS (absent is never a pass)' % st)
    if dq.get('trainability') != 'TRAINABLE':
        reasons.append('trainability %r (validator; never upgraded)' % dq.get('trainability'))
    if dq.get('arena_gate_disposition') != 'TRAINABLE':
        reasons.append('embedded arena-gate disposition %r' % dq.get('arena_gate_disposition'))
    verdict = 'ELIGIBLE' if not reasons else 'INELIGIBLE'
    if verdict == 'INELIGIBLE' and dq.get('arena_gate_disposition') == 'TRAINABLE':
        reasons.insert(0, 'EXTERNAL_DQ_REJECTION_OVERRIDES_EMBEDDED_TRAINABLE')
    return verdict, reasons


def main():
    a = argparse.ArgumentParser()
    for x in ('stage', 'stage_dir', 'kind', 'out'):
        a.add_argument(x)
    for x in ('--dq-tool', '--seal-file', '--expect-source', '--expect-gate-sha', '--expect-image', '--expect-bundle', '--expect-episode-id',
              '--expect-cluster-uid'):
        a.add_argument(x, required=True)
    a.add_argument('--expect-actuator', action='append')
    a.add_argument('--expect-compound', choices=('DC-1',))
    a.add_argument('--expect-pair', nargs=2)
    a.add_argument('--expect-scenario')
    g = a.parse_args()
    if g.kind not in ('gate',) + EPISODE_KINDS:
        print('TOOL_ERROR: kind %r is not gate|episode|healthy|fault' % g.kind); sys.exit(1)
    if g.kind in ('healthy', 'fault') and not (g.expect_scenario or '').strip():
        print('TOOL_ERROR: KIND %s needs --expect-scenario (E4-1)' % g.kind); sys.exit(1)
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
        for x in g.expect_actuator or []:
            argv += ['--expect-actuator', x]
        if g.expect_compound:   # v4c: the compound requirements C14_* (contract lane REPORT section 5)
            argv += ['--expect-compound', g.expect_compound] + (['--expect-pair'] + list(g.expect_pair) if g.expect_pair else [])
        if g.expect_scenario:
            argv += ['--expect-scenario', g.expect_scenario]
        p = subprocess.run(argv, capture_output=True, text=True)
        if p.returncode not in (0, 3, 5) or not os.path.isfile(dqo):
            print('TOOL_ERROR: validator exit %d: %s' % (p.returncode, (p.stderr or p.stdout).strip()[-300:])); sys.exit(1)
        dq = json.load(open(dqo)); dq_raw_sha = sha(dqo)
    if dq.get('exit_code') != p.returncode or dq.get('tool_sha256') != DQ_SHA or dq.get('schema') != DQ_SCHEMA:
        print('TOOL_ERROR: validator output inconsistent with its exit code / tool identity / schema'); sys.exit(1)
    expect = {'source': g.expect_source, 'gate': g.expect_gate_sha, 'image': g.expect_image, 'bundle': g.expect_bundle,
              'episode_id': g.expect_episode_id, 'cluster_uid': g.expect_cluster_uid, 'scenario': g.expect_scenario}
    verdict, reasons = decide(g.kind, dq, p.returncode, expect)
    rec = {'schema': RECORD_SCHEMA, 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'authoritative': True, 'stage': g.stage,
           'kind': 'episode' if g.kind in EPISODE_KINDS else g.kind, 'arm_kind': g.kind if g.kind in ('healthy', 'fault') else None,
           'stage_dir': os.path.realpath(g.stage_dir), 'stage_seal_sha256': sha(os.path.join(g.stage_dir, 'SHA256SUMS')) if os.path.isfile(os.path.join(g.stage_dir, 'SHA256SUMS')) else None,
           'outcomes': {'technical_outcome': dq.get('technical_outcome'), 'telemetry_integrity': dq.get('telemetry_integrity'), 'evidence_complete': dq.get('evidence_complete'),
                        'embedded_arena_gate_disposition': dq.get('arena_gate_disposition'), 'validator_trainability': dq.get('trainability')},
           'training_eligibility': verdict, 'reasons': reasons, 'halt': dq.get('halt') or [], 'validator': {'sha256': DQ_SHA, 'exit': p.returncode, 'output_sha256': dq_raw_sha, 'argv': argv[2:]},
           'expected_identity': dict(expect, actuator=g.expect_actuator, compound=g.expect_compound, pair=g.expect_pair),
           'identities': dq.get('identities') or {}}
    json.dump(rec, open(g.out, 'x'), indent=1, sort_keys=True)
    print(json.dumps({'stage': g.stage, 'training_eligibility': verdict, 'validator_exit': p.returncode, 'reasons': reasons[:4]}))
    sys.exit(5 if p.returncode == 5 else (0 if verdict == 'ELIGIBLE' else 3))


if __name__ == '__main__':
    try:
        main()
    except SystemExit:
        raise
    except BaseException as e:
        print('TOOL_ERROR: %r' % e); sys.exit(1)
