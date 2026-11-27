"""OFFLINE-ONLY F04 admission -> GO (single-use consumption) -> lifecycle-gate transition check. TEST TOOL: never imported by
the CLI, never run on the lab store, never starts a runner, never injects a fault (lifecycle.Run.execute is NOT called).

F04-LIVE-2026-11-13-BLOCKED: the GO consumed the lift, then lifecycle.Run._admission_gate re-projected admission without the
F04 lift and refused. This tool drives the REAL production control-plane code on a SCRATCH copy of the store
(f02_v8_handoff_offline.scratch_store: release candidate, FACTORY_LAB authorization, ADOPTED policy, the real installed binaries;
plus an OFFLINE TEST FIXTURE F04 lift for the copied installed release):
  planner.select -> write_inputs -> factory_episode.prepare -> factory_cli.lab_authority -> admission.admit (FACTORY) ->
  admission.lifecycle_projection (pre-GO) -> factory_episode.authorize_runner (use record, seed CONSUMED, OPERATOR-GO) ->
  lifecycle.Run._admission_gate (the exact gate that refused live)
and the negative cases: the original projection without the own-run lift, a second run (pre-GO projection and GO), a forged
use record, and the gate of another run.

  python3 -I -B ops/factory/v2/tests/f04_lifecycle_transition_offline.py --scratch DIR --factory-plan EXE \\
      --lab-store ~/factory-store --environment ENV.json
"""
import argparse
import glob
import json
import os
import shutil
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import (admission, arena_episode, common, f04_governance as G, factory_cli as fc, factory_episode as fe,  # noqa: E402
                family_inputs as fi, lifecycle, planner as pl, preflight, remediation)
from v2 import store as store_mod  # noqa: E402
from v2.rules import f04_bounded_lock as F4, lift  # noqa: E402
import f02_v8_handoff_offline as f02h  # noqa: E402
import test_v2_f04_activation as t4  # noqa: E402


def main(argv=None):
    ap = argparse.ArgumentParser()
    for a in ('--scratch', '--factory-plan', '--lab-store', '--environment'):
        ap.add_argument(a, required=True)
    a = ap.parse_args(argv)
    scratch, lab_store = os.path.abspath(a.scratch), os.path.realpath(a.lab_store)
    if os.path.realpath(scratch).startswith(lab_store):
        raise SystemExit('the scratch dir must not be inside the lab store')
    os.makedirs(scratch, exist_ok=False)
    rep = {'tool': 'f04_lifecycle_transition_offline (OFFLINE TEST TOOL)', 'checks': {}}
    store = f02h.scratch_store(scratch, lab_store)
    if os.path.isfile(os.path.join(lab_store, 'seeds', 'CONSUMED.jsonl')):
        os.makedirs(os.path.join(store, 'seeds'), exist_ok=True)
        shutil.copy2(os.path.join(lab_store, 'seeds', 'CONSUMED.jsonl'), os.path.join(store, 'seeds', 'CONSUMED.jsonl'))
    approved = os.path.join(store, 'approved')
    env = common.read_json(a.environment)
    policy_path = sorted(glob.glob(os.path.join(approved, 'POLICY-*.ADOPTED.json')))[-1]
    policy = common.read_json(policy_path)
    cand_path = os.path.join(store, 'releases', 'CANDIDATE.json')
    cand = common.read_json(cand_path)
    rel_auth = sorted(glob.glob(os.path.join(approved, 'LAB-RELEASE-%s-*.json' % cand['release_id'])))[-1]
    release = {'candidate_path': cand_path, 'approved_root': store, 'approval_rel': os.path.relpath(rel_auth, store),
               'bin_dir': os.path.expanduser('~/factory-release/%s/bin' % cand['release_id']), 'assurance': 'FACTORY_LAB'}
    scope_real = common.read_json(sorted(glob.glob(os.path.join(lab_store, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime)[-1])
    block = pl.world_block(cand, scope_real['runtime_image']['repository'], scope_real['runtime_image']['digest'], preflight.DEFAULT_AUTHORITY)
    t4.adopt_fixture(store, keep_release=True)   # OFFLINE TEST FIXTURE lift (scratch store only)
    fx_op = t4.release_operator(store)
    rep['checks']['activation_before'] = fi.f04_activation(approved)
    # 1. one real F04 selection and prepared plan
    work = os.path.join(scratch, 'work')
    os.makedirs(work)
    sel = pl.select('F04', a.factory_plan, block, policy, store, env['cluster']['uid'], work, host=dict(f02h.FIXTURE_HOST),
                    accept_balloon_risk=True, n=64)
    inputs = pl.write_inputs(sel, block, env, os.path.join(work, 'inputs'), store_root=store)
    spec = common.read_json(inputs['spec'])
    rep['selection'] = {'key': sel['key'], 'seed': sel['seed'], 'world_bundle_sha256': sel['world_bundle_sha256']}

    def prepared(name, ep):
        _, plan = fe.prepare(store, env, spec, release, policy, inputs['targets'], ep, sel['seed'], sel['world_bundle_sha256'],
                             'http://127.0.0.1:9090', os.path.join(scratch, name), '/usr/local/bin/kubectl',
                             inputs['min_running_containers'], scenario='E2')
        assert plan.get('status') == 'PREPARED', plan.get('reasons')
        return os.path.join(plan['run_dir'], 'PLAN.json'), plan

    pp, plan = prepared('run', 'ep-' + 'a1' * 10)
    # a second prepared run of the same world BEFORE any GO (after the GO, prepare itself refuses: the lift is consumed)
    pp2, _ = prepared('run2', 'ep-' + 'b2' * 10)
    stop = store_mod.paths(store)['stop']
    launch = {'plan_path': pp, 'release': release, 'stop_paths': [stop]}
    lab = {'scope_path': os.path.join(approved, 'LAB-SCOPE-FIXTURE.json'), 'store': store, 'release': release,
           'policy_path': policy_path, 'policy': policy}
    auth = fc.lab_authority(lab, env, inputs['spec_sha256'], sel['seed'], 'OFFLINE TEST lifecycle transition', ['offline-test'],
                            os.path.join(work, 'authorization.json'))
    # 2. FACTORY admission (real) and the pre-GO lifecycle projection (the fix)
    adm = admission.admit(env, fc._profile(), spec, auth, None, mode='FACTORY', safety_policy_record=policy, safety_store=store,
                          launch=launch, approved_root=approved)
    rep['checks']['admission'] = adm['mode_decision']['execution_admission']
    trusted, proj = admission.lifecycle_projection(adm, spec, env, policy, store, launch)
    rep['checks']['pre_go_projection'] = proj['execution_admission']
    # 3. the real GO: use record, seed CONSUMED (scratch store), OPERATOR-GO
    gp = fe.authorize_runner(pp, spec, env, auth, adm, policy, store)
    go = common.read_json(gp)
    rep['checks']['go'] = {'path': gp, 'f04_lift_use': go.get('f04_lift_use'), 'plan_sha256': go.get('plan_sha256')}
    rep['checks']['activation_after_go'] = fi.f04_activation(approved)
    rep['checks']['activation_after_go_own_run'] = fi.f04_activation(approved, own_run=os.path.dirname(pp))

    def gate(plan_path):
        be = arena_episode.GuardedArenaBackend(plan_path, release, policy, env, store, store_mod.paths(store)['writer_lock'],
                                               kubectl=object(), stop_paths=[stop])
        exp = common.read_json(plan_path)['expected_episode']
        r = lifecycle.Run(spec, os.path.join(scratch, 'lc-%s' % exp['episode_id']), be, arena_episode.verdict_for(exp),
                          remediation.Policy(), stop_paths=[stop], execution_mode='FACTORY',
                          factory_inputs={'policy': policy, 'policy_store': store,
                                          'launch': {'plan_path': plan_path, 'release': release, 'stop_paths': [stop]}})
        ok, res = r._admission_gate(env, adm)
        return ok, res.get('reasons')

    # 4. THE transition that refused live: the lifecycle gate of the consuming run
    rep['checks']['lifecycle_gate_own_run'] = gate(pp)
    # negative 1: the original failure, reproduced (the projection without the own-run lift)
    orig = admission._project(adm['causes'], adm['verdict'], 'FACTORY', spec, trusted,
                              admission._f04_lifted(spec, 'FACTORY', approved, launch))
    rep['checks']['original_projection_without_own_run'] = orig['execution_admission']
    # negative 2: the second run (prepared before the GO): after the GO its pre-GO projection, GO and gate all refuse;
    # preparing a third run after the GO is refused outright (family_inputs: the lift is consumed)
    try:
        prepared('run3', 'ep-' + 'c3' * 10)
        rep['checks']['third_prepare_after_go'] = 'PREPARED (BAD)'
    except Exception as e:   # noqa: BLE001
        rep['checks']['third_prepare_after_go'] = 'REFUSED: %s' % str(e)[:160]
    launch2 = {'plan_path': pp2, 'release': release, 'stop_paths': [stop]}
    rep['checks']['second_run_pre_go_projection'] = admission.lifecycle_projection(adm, spec, env, policy, store, launch2)[1]['execution_admission']
    try:
        fe.authorize_runner(pp2, spec, env, auth, adm, policy, store)
        rep['checks']['second_go'] = 'WRITTEN (BAD)'
    except fe.FactoryEpisodeRefused as e:
        rep['checks']['second_go'] = 'REFUSED: %s' % str(e)[:220]
    rep['checks']['lifecycle_gate_other_run'] = gate(pp2)
    # negative 3: a forged use record (same lift, another run) makes even the consuming run's gate refuse
    lsha = common.sha256_file(lift.path_for(approved, F4.LIFT_ID))
    forged = os.path.join(G.uses_dir(store), '%s.forged.json' % F4.LIFT_ID)
    with open(forged, 'w') as f:
        json.dump(dict(common.read_json(G.use_path(store, lsha)), run_dir='/elsewhere', episode_id='ep-forged'), f)
    rep['checks']['lifecycle_gate_with_forged_record'] = gate(pp)
    os.remove(forged)
    rep['checks']['lifecycle_gate_after_forged_removed'] = gate(pp)
    c = rep['checks']
    good = (c['activation_before'] == (fx_op, []) and c['admission'] == 'ADMISSIBLE' and c['pre_go_projection'] == 'ADMISSIBLE'
            and (c['go']['f04_lift_use'] or {}).get('path') and c['activation_after_go'][1]
            and c['activation_after_go_own_run'] == (fx_op, []) and c['lifecycle_gate_own_run'][0] is True
            and c['original_projection_without_own_run'] != 'ADMISSIBLE' and c['second_run_pre_go_projection'] != 'ADMISSIBLE'
            and c['second_go'].startswith('REFUSED') and c['third_prepare_after_go'].startswith('REFUSED') and c['lifecycle_gate_other_run'][0] is False
            and c['lifecycle_gate_with_forged_record'][0] is False and c['lifecycle_gate_after_forged_removed'][0] is True)
    with open(os.path.join(scratch, 'F04-LIFECYCLE-TRANSITION-OFFLINE.json'), 'x') as f:
        json.dump(rep, f, indent=1, sort_keys=True, default=str)
    print(json.dumps(rep, indent=1, sort_keys=True, default=str))
    print('F04-LIFECYCLE-TRANSITION', 'PASS' if good else 'FAIL')
    return 0 if good else 1


if __name__ == '__main__':
    sys.exit(main())
