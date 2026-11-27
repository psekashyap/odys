"""OFFLINE-ONLY Path A handoff check (V2-F02:E2/v1 and V2-DC-1:F02>F01/v2 behind the af2ad14 run-level pre-injection gate).
TEST TOOL: never imported by the CLI, never run on the lab store.

Without any cluster, kubectl or fault, it shows that the CANDIDATE release's own Go code (TestFactoryHandoffGeneratedInputs of a
scratch af2ad14 source tree) admits the planner's gated inputs up to the environment-binding stop, and refuses the variants:
  1. a SCRATCH store (f02_v8_handoff_offline.scratch_store) whose releases/CANDIDATE.json is a COPY of the Path A candidate
     record (--candidate, ~/factory-work/rc-pathA-CANDIDATE.json); the lab store is only read;
  2. OFFLINE TEST FIXTURE lifts only (test_v2_patha_control_plane.adopt_a / authorize_a; decision and review labelled as
     fixtures); for DC-1 v2, five OFFLINE TEST FIXTURE Path A observations close the scratch lane (the derived A);
  3. the real planner (planner.select over --factory-plan, judge_candidate / judge_compound with the K mirror), write_inputs
     (the sealed gate), factory_episode.prepare (family_inputs, launch_prep) into scratch run dirs;
  4. handoff_check.export_fixture + run_go_handoff with handoff_check.REPO set (in THIS process only) to the scratch af2ad14
     tree: the admitted fixtures plus refusal fixtures (no gate, tampered gate pin, tampered gate bytes, the gate on a wrong
     shape: bare E4, E3/v10, E2 of F01), and the read-only report overlay tests/go/patha_gate_handoff_report_test.go.

  python3 -I -B ops/factory/v2/tests/patha_handoff_offline.py --scratch DIR --factory-plan EXE --af2ad14 SRC \
      --candidate ~/factory-work/rc-pathA-CANDIDATE.json --bin-dir ~/factory-work/rc-pathA-.../release-a \
      --lab-store ~/factory-store --environment ENV.json [--run-go]
"""
import argparse
import glob
import hashlib
import json
import os
import shutil
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import campaign as cm, common, factory_episode as fe, handoff_check as hc_, planner as pl  # noqa: E402
from v2 import admission, contract_builder as cbm, preflight  # noqa: E402
from v2.rules import f02_lane as L, f02_path_a as A  # noqa: E402
import f02_v8_handoff_offline as f02h  # noqa: E402
import test_v2_patha_control_plane as tp  # noqa: E402

REPORT_TEST = os.path.join(HERE, 'go', 'patha_gate_handoff_report_test.go')


def run_go(fx, report):
    def sh(cmd, **kw):
        if report:
            cmd = [c.replace('TestF02V8HandoffReport', 'TestPathAGateHandoffReport') for c in cmd]
        return f02h.sg_docker(cmd, **kw)
    return hc_.run_go_handoff(fx, sh=sh, report_overlay=REPORT_TEST if report else None, cpus=3)


def fixture_observations(store, approved, n=5):
    """OFFLINE TEST FIXTURE observations (scratch store only) that close the scratch Path A lane: amp 2.0 MEASURED-shaped."""
    for i in range(n):
        o = {'id': 'ep-offline-fixture-%02d' % (i + 1), 'stage': 'E2', 'actuator': 'F-SERVICE-LATENCY', 'regime': 'small_sparse',
             'scenario_identity': A.SCENARIO_IDENTITY, 'pre_ticks': 7, 'interval_s': 15.0,
             'B': cbm.num(10.0, 'MEASURED', 'OFFLINE TEST FIXTURE (scratch store only)'),
             'amp': cbm.num(2.0, 'MEASURED', 'OFFLINE TEST FIXTURE (scratch store only)'), 'ratios': {},
             'breaching_ticks': 0, 'fixture': 'OFFLINE TEST FIXTURE - not an observation of any run'}
        L._record_observation_a(store, approved, o)


def variant(fx, base, name, expect_error, env_patch=None, argv=None, gate_bytes=None):
    d = os.path.join(fx, name)
    os.makedirs(d)
    shutil.copyfile(os.path.join(fx, base, 'targets.json'), os.path.join(d, 'targets.json'))
    L_ = common.read_json(os.path.join(fx, base, 'launch.json'))
    src = os.path.join(fx, base, 'pre-injection-gate.json')
    if os.path.exists(src):
        if gate_bytes is not None:
            with open(os.path.join(d, 'pre-injection-gate.json'), 'wb') as f:
                f.write(gate_bytes)
        else:
            shutil.copyfile(src, os.path.join(d, 'pre-injection-gate.json'))
        if L_['env'].get('ARENA_FACTORY_PRE_INJECTION_GATE'):
            L_['env']['ARENA_FACTORY_PRE_INJECTION_GATE'] = '/fixtures/%s/pre-injection-gate.json' % name
    L_['env'].update(env_patch or {})
    if argv is not None:
        L_['argv'] = argv
    L_.update(expect='REFUSED_FACTORY_RUN', expect_error=expect_error)
    with open(os.path.join(d, 'launch.json'), 'w') as f:
        json.dump(L_, f, indent=1, sort_keys=True)


def plan_one(name, family, a, store, env, policy, release, block, scratch):
    work = os.path.join(scratch, 'work-' + name)
    os.makedirs(work)
    sel = pl.select(family, a.factory_plan, block, policy, store, env['cluster']['uid'], work, host=dict(f02h.FIXTURE_HOST),
                    accept_balloon_risk=True, n=128)
    inputs = pl.write_inputs(sel, block, env, os.path.join(work, 'inputs'), store_root=store)
    spec = common.read_json(inputs['spec'])
    ep = cm.episode_id(sel['campaign_id'] + '.handoff-check', sel['key'], 1)   # never a live episode id
    _, plan = fe.prepare(store, env, spec, release, policy, inputs['targets'], ep, sel['seed'], sel['world_bundle_sha256'],
                         'http://127.0.0.1:9090', os.path.join(scratch, 'run-' + name), '/usr/local/bin/kubectl',
                         inputs['min_running_containers'], scenario=inputs['scenario'],
                         pre_injection_gate=inputs['pre_injection_gate'], pre_injection_gate_sha256=inputs['pre_injection_gate_sha256'])
    out = {'selection': {k: sel.get(k) for k in ('family', 'campaign_id', 'key', 'seed', 'world_bundle_sha256', 'explanation',
                                                 'scenario_identity', 'executor_scenario', 'non_comparable_with')},
           'rejected_total': sel['rejected_total'], 'rejected_first': sel['rejected'][:3],
           'seed_consumed_in_lab_store': sel['seed'] in pl.consumed_seeds(a.lab_store),
           'inputs': {k: inputs.get(k) for k in ('scenario', 'pre_injection_gate', 'pre_injection_gate_sha256', 'screen_basis',
                                                 'scenario_identity')},
           'spec_identity': (spec.get('experiment_id'), spec.get('scenario_identity'), spec.get('executor_scenario')),
           'dc1_presign': (spec['steps'][0].get('target') or {}).get('dc1_presign'),
           'gate_bytes': open(inputs['pre_injection_gate'], 'rb').read().decode(),
           'episode_id': ep, 'prepare': {'status': plan.get('status'), 'reasons': plan.get('reasons')}}
    if plan.get('status') == 'PREPARED':
        out['staged_argv'] = common.read_json(os.path.join(plan['run_dir'], 'config', 'BARRIER.json'))['experiment_argv'][1:]
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        out['staged_gate_env'] = {k: v for k, v in rc['experiment_env'].items() if 'PRE_INJECTION_GATE' in k}
        out['admission_inputs_causes'] = admission.check_held_family(
            spec['steps'][0], {'F02': []}, None, {'F02': L.admission_inputs(store, spec, common.read_json(os.path.join(
                plan['run_dir'], 'PLAN.json')), env)}, os.path.join(store, 'approved'), mode='FACTORY')
    return out, plan


def main(argv=None):
    ap = argparse.ArgumentParser()
    for k in ('--scratch', '--factory-plan', '--af2ad14', '--candidate', '--bin-dir', '--lab-store', '--environment'):
        ap.add_argument(k, required=True)
    ap.add_argument('--run-go', action='store_true')
    a = ap.parse_args(argv)
    scratch, lab = os.path.abspath(a.scratch), os.path.realpath(a.lab_store)
    if os.path.realpath(scratch).startswith(lab):
        raise SystemExit('the scratch dir must not be inside the lab store')
    os.makedirs(scratch, exist_ok=False)
    rep = {'tool': 'patha_handoff_offline (OFFLINE TEST TOOL)', 'contract_sha256': A.CONTRACT_SHA256,
           'dc1_contract_sha256': A.DC1_CONTRACT_SHA256, 'lane_a_control_sha256': L.CONTROL_A_SHA256, 'checks': {}}
    store = f02h.scratch_store(scratch, lab)
    if os.path.isfile(os.path.join(lab, 'seeds', 'CONSUMED.jsonl')):
        os.makedirs(os.path.join(store, 'seeds'), exist_ok=True)
        shutil.copy2(os.path.join(lab, 'seeds', 'CONSUMED.jsonl'), os.path.join(store, 'seeds', 'CONSUMED.jsonl'))
    cand_path = os.path.join(store, 'releases', 'CANDIDATE.json')
    os.chmod(cand_path, 0o644)
    shutil.copyfile(a.candidate, cand_path)   # the scratch store's installed release is a COPY of the Path A candidate record
    rep['candidate_sha256'] = common.sha256_file(cand_path)
    approved = os.path.join(store, 'approved')
    env = common.read_json(a.environment)
    policy = common.read_json(sorted(glob.glob(os.path.join(approved, 'POLICY-*.ADOPTED.json')))[-1])
    cand = common.read_json(cand_path)
    # the candidate is NOT authorized: the scratch store gets an OFFLINE TEST FIXTURE lab-release record (scratch only, labelled,
    # never copied anywhere) so that the real launch_prep path can stage the plan; it authorizes nothing
    import time
    fx_rel = {'schema': 'odys.factory.v2.release-lab-authorization.v1', 'allowed_modes': ['FACTORY'], 'assurance_profile': 'FACTORY_LAB',
              'authorized_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
              'expires_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 7200)),
              'cluster': {'context': env['context'], 'kube_system_uid': env['cluster']['uid']}, 'decision': 'AUTHORIZE_LAB_RELEASE',
              'operator': 'offline-test-fixture', 'operator_is_human': True,
              # the verifier requires its exact text; this record is still only an OFFLINE TEST FIXTURE (see the key below)
              'reduced_assurance_acknowledgment': __import__('v2.release_proof', fromlist=['x']).LAB_ACK,
              'offline_test_fixture': 'OFFLINE TEST FIXTURE - NOT AN AUTHORIZATION: written by patha_handoff_offline into a scratch '
                                      'store only; no human authorized this candidate',
              'release': {'binaries': {n: b['sha256'] for n, b in cand['binaries'].items()}, 'candidate_sha256': rep['candidate_sha256'],
                          'release_id': cand['release_id'], 'source_revision': cand['source']['revision'],
                          'source_tree': cand['source']['tree']}}
    common.write_once(os.path.join(approved, 'LAB-RELEASE-%s-OFFLINE-TEST-FIXTURE.json' % cand['release_id']), fx_rel, mode=0o444)
    approvals = sorted(glob.glob(os.path.join(approved, 'LAB-RELEASE-%s-*.json' % cand['release_id'])))
    rep['release_approval_in_scratch'] = approvals[-1] if approvals else None
    release = {'candidate_path': cand_path, 'approved_root': store,
               'approval_rel': os.path.relpath(approvals[-1], store) if approvals else 'approved/NO-LAB-RELEASE-FOR-%s.json' % cand['release_id'],
               'bin_dir': os.path.abspath(a.bin_dir), 'assurance': 'FACTORY_LAB'}
    block = pl.world_block(cand, 'localhost/arena-runtime', A.RUNTIME_IMAGE.split('@', 1)[1], preflight.DEFAULT_AUTHORITY)
    rep['world_block'] = block

    rep['checks']['offer_F02_before'] = pl.offer_problem('F02', store_root=store)
    rep['checks']['offer_DC1v2_before'] = pl.offer_problem('DC-1v2', store_root=store)
    tp.adopt_a(store, dc1=True)       # OFFLINE TEST FIXTURE lift (scratch store only)
    tp.authorize_a(store, env['cluster']['uid'])
    rep['checks']['path_a_activation'] = A.activation(approved)
    rep['checks']['dc1_activation'] = A.dc1_activation(approved)
    rep['checks']['offer_F02_after'] = pl.offer_problem('F02', store_root=store)
    rep['checks']['offer_DC1v2_lane_open'] = pl.offer_problem('DC-1v2', store_root=store)

    rep['f02'], plan_a = plan_one('f02', 'F02', a, store, env, policy, release, block, scratch)
    fixture_observations(store, approved)   # OFFLINE TEST FIXTURE: closes the scratch lane for DC-1 v2 (derived A)
    rep['checks']['offer_DC1v2_lane_closed'] = pl.offer_problem('DC-1v2', store_root=store)
    rep['dc1'], plan_d = plan_one('dc1', 'DC-1v2', a, store, env, policy, release, block, scratch)

    fx = os.path.join(scratch, 'fixtures')
    os.makedirs(fx)
    for name, plan in (('patha-f02-admitted', plan_a), ('patha-dc1v2-admitted', plan_d)):
        if plan.get('status') == 'PREPARED':
            rep.setdefault('fixtures', {})[name] = hc_.export_fixture(plan['run_dir'], os.path.join(fx, name))
    if 'patha-f02-admitted' in rep.get('fixtures', {}):
        b = 'patha-f02-admitted'
        good = open(os.path.join(fx, b, 'pre-injection-gate.json'), 'rb').read()
        argv0 = common.read_json(os.path.join(fx, b, 'launch.json'))['argv']
        variant(fx, b, 'patha-refuse-no-gate', 'runs only behind the measured pre-injection traffic screen',
                {'ARENA_FACTORY_PRE_INJECTION_GATE': '', 'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256': ''})
        variant(fx, b, 'patha-refuse-tampered-pin', 'pre-injection gate sha256', {'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256': 'f' * 64})
        bad = good.replace(b'6.43', b'6.44')
        variant(fx, b, 'patha-refuse-tampered-bytes', 'pre-injection gate sha256', gate_bytes=bad)
        floor = good.replace(b'"amplification":6.43', b'"amplification":2.0')
        variant(fx, b, 'patha-refuse-below-floor', 'raise-only floors', {'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256':
                                                                         hashlib.sha256(floor).hexdigest()}, gate_bytes=floor)
        variant(fx, b, 'patha-refuse-e2-f01', 'the pre-injection gate applies only to', argv=argv0[:4] + ['F-POD-CRASH'])
    if 'patha-dc1v2-admitted' in rep.get('fixtures', {}):
        b = 'patha-dc1v2-admitted'
        argv1 = common.read_json(os.path.join(fx, b, 'launch.json'))['argv']
        variant(fx, b, 'patha-refuse-bare-e4', 'the pre-injection gate applies only to', argv=[argv1[0], 'E4'] + argv1[2:])
        variant(fx, b, 'patha-refuse-e3v10', 'the pre-injection gate applies only to', argv=[argv1[0], 'E3/v10'] + argv1[2:])
        variant(fx, b, 'patha-refuse-dc1-no-gate', 'runs only behind the measured pre-injection traffic screen',
                {'ARENA_FACTORY_PRE_INJECTION_GATE': '', 'ARENA_FACTORY_PRE_INJECTION_GATE_SHA256': ''})
    if a.run_go:
        hc_.REPO = os.path.abspath(a.af2ad14)   # this process only: the candidate source, never handoff_check's default
        rep['go_repo'] = hc_.REPO
        rep['executor_go'] = go = run_go(fx, report=False)
        rep['executor_report'] = rpt = run_go(fx, report=True)
        rep['executor_lines'] = [ln for ln in rpt['log'] if 'patha_gate_handoff_report_test.go' in ln]
    with open(os.path.join(scratch, 'PATHA-HANDOFF-OFFLINE.json'), 'x') as f:
        json.dump(rep, f, indent=1, sort_keys=True, default=str)
    print(json.dumps({k: rep[k] for k in rep if k not in ('executor_report',)}, indent=1, sort_keys=True, default=str))
    good = rep['f02']['prepare']['status'] == 'PREPARED' and rep['dc1']['prepare']['status'] == 'PREPARED'
    if a.run_go:
        good = good and go['returncode'] == 0 and len(go['subtests']) == 10 and all(v == 'PASS' for v in go['subtests'].values())
    print('PATHA-HANDOFF', 'PASS' if good else 'FAIL')
    return 0 if good else 1


if __name__ == '__main__':
    sys.exit(main())
