"""OFFLINE-ONLY F04 activation handoff check. TEST TOOL: never imported by the CLI, never run on the lab store.

It proves, without any cluster, kubectl or fault, that a planned F04 world reaches the executor's OWN Go code with the
bounded-lock lane and the approval env once (and only once) the F04-BOUNDED-LOCK lift verifies:
  1. a SCRATCH store copy (f02_v8_handoff_offline.scratch_store: release candidate, FACTORY_LAB approval, ADOPTED policy,
     capacity calibration; plus the seed ledger, so consumed seeds are skipped) - the lab store is only read;
  2. without a lift: planner.offer_problem('F04') is held and family_inputs refuses F-PG-LOCK-CONTENTION;
  3. an OFFLINE TEST FIXTURE lift (decision and review labelled as fixtures, scratch store only) -> f04_activation verifies;
  4. the real planner (planner.select over the release's factory-plan binary, the F04 rule, regeneration with the
     overrides, realized()) selects one F04 world; write_inputs; factory_episode.prepare stages `factory-run E2 ...
     F-PG-LOCK-CONTENTION` with ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL;
  5. handoff_check.export_fixture + run_go_handoff: TestFactoryHandoffGeneratedInputs over the admitted fixture and two
     refusal fixtures (approval env empty; an operator name the executor refuses), plus the read-only report overlay
     tests/go/f04_handoff_report_test.go that logs the executor's own stdout lines.

  python3 -I -B ops/factory/v2/tests/f04_activation_handoff_offline.py --scratch DIR --factory-plan EXE \
      --lab-store ~/factory-store --environment ENV.json [--run-go] [--v2-target EXE]

  --v2-target (F04-GO-REFUSAL-2026-11-13 regression): the preflight's executor_static_admission with that factory-target build
  and the FACTORY admission preview, on the genuine planned bounded-lock world; both must be VERIFIED.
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
from v2 import campaign as cm, common, factory_episode as fe, family_inputs as fi, handoff_check as hc_, planner as pl, preflight  # noqa: E402
from v2.rules import f04_bounded_lock as F4  # noqa: E402
import f02_v8_handoff_offline as f02h  # noqa: E402
import test_v2_f04_activation as t4  # noqa: E402

REPORT_TEST = os.path.join(HERE, 'go', 'f04_handoff_report_test.go')
REFUSAL = 'it runs only on the bounded-lock lane'   # factoryrun.go:156


def run_go(fx, report):
    """run_go_handoff, with the report overlay selected by name instead of the F02 one (the -run pattern is the only change)."""
    def sh(cmd, **kw):
        if report:
            cmd = [c.replace('TestF02V8HandoffReport', 'TestF04HandoffReport') for c in cmd]
        return f02h.sg_docker(cmd, **kw)
    return hc_.run_go_handoff(fx, sh=sh, report_overlay=REPORT_TEST if report else None, cpus=3)


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--scratch', required=True)
    ap.add_argument('--factory-plan', required=True)
    ap.add_argument('--lab-store', required=True)
    ap.add_argument('--environment', required=True)
    ap.add_argument('--run-go', action='store_true')
    ap.add_argument('--v2-target', metavar='EXE',
                    help='also run the preflight executor_static_admission (preflight.check_executor_static) with this factory-target '
                         'build on a shadow copy of the prepared plan (the staged pinned binary is never touched), and the '
                         'FACTORY admission preview (factory_cli.admission_preview); both must be VERIFIED')
    a = ap.parse_args(argv)
    scratch, lab = os.path.abspath(a.scratch), os.path.realpath(a.lab_store)
    if os.path.realpath(scratch).startswith(lab):
        raise SystemExit('the scratch dir must not be inside the lab store')
    os.makedirs(scratch, exist_ok=False)
    rep = {'tool': 'f04_activation_handoff_offline (OFFLINE TEST TOOL)', 'rule_sha256': F4.RULE_SHA256, 'checks': {}}
    store = f02h.scratch_store(scratch, lab)
    if os.path.isfile(os.path.join(lab, 'seeds', 'CONSUMED.jsonl')):
        os.makedirs(os.path.join(store, 'seeds'), exist_ok=True)
        shutil.copy2(os.path.join(lab, 'seeds', 'CONSUMED.jsonl'), os.path.join(store, 'seeds', 'CONSUMED.jsonl'))
    approved = os.path.join(store, 'approved')
    env = common.read_json(a.environment)
    policy = common.read_json(sorted(glob.glob(os.path.join(approved, 'POLICY-*.ADOPTED.json')))[-1])
    cand_path = os.path.join(store, 'releases', 'CANDIDATE.json')
    cand = common.read_json(cand_path)
    approval = sorted(glob.glob(os.path.join(approved, 'LAB-RELEASE-%s-*.json' % cand['release_id'])))[-1]
    release = {'candidate_path': cand_path, 'approved_root': store, 'approval_rel': os.path.relpath(approval, store),
               'bin_dir': os.path.expanduser('~/factory-release/%s/bin' % cand['release_id']), 'assurance': 'FACTORY_LAB'}
    scope = common.read_json(sorted(glob.glob(os.path.join(lab, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime)[-1])
    block = pl.world_block(cand, scope['runtime_image']['repository'], scope['runtime_image']['digest'], preflight.DEFAULT_AUTHORITY)
    rep['release_revision'] = cand['source']['revision']
    rep['planner'] = {'exe': a.factory_plan, 'tree': pl.planner_identity(cand['source']['revision'])}

    # without a lift: held, and family_inputs refuses
    rep['checks']['held_without_lift'] = pl.offer_problem('F04', store_root=store)
    rep['checks']['activation_without_lift'] = fi.f04_activation(approved)[1]
    t4.adopt_fixture(store, keep_release=True)   # OFFLINE TEST FIXTURE lift for the copied installed release (scratch store only)
    fx_op = t4.release_operator(store)   # the fixture decision is signed with the copied authorization's operator (MINOR-2)
    rep['checks']['activation_with_fixture_lift'] = fi.f04_activation(approved)
    rep['checks']['offer_with_fixture_lift'] = pl.offer_problem('F04', store_root=store)
    rep['checks']['campaign_readiness_F04'] = cm.readiness(store)['F04']

    work = os.path.join(scratch, 'work')
    os.makedirs(work)
    sel = pl.select('F04', a.factory_plan, block, policy, store, env['cluster']['uid'], work, host=dict(f02h.FIXTURE_HOST),
                    accept_balloon_risk=True, n=64)
    rep['selection'] = {k: sel[k] for k in ('family', 'campaign_id', 'key', 'seed', 'world_bundle_sha256', 'service_count',
                                            'explanation', 'preview_only', 'held_by')}
    rep['selection']['target'] = sel['choice']['fact']
    rep['selection']['world_overrides'] = sel['choice']['world_overrides']
    rep['selection']['rejected_first'] = sel['rejected'][:3]
    rep['selection']['seed_consumed_in_lab_store'] = sel['seed'] in pl.consumed_seeds(lab)   # read only
    inputs = pl.write_inputs(sel, block, env, os.path.join(work, 'inputs'), store_root=store)
    spec = common.read_json(inputs['spec'])
    ep = cm.episode_id(sel['campaign_id'] + '.handoff-check', sel['key'], 1)   # never a live episode id
    rep['episode_id'] = ep
    run_dir = os.path.join(scratch, 'run')
    _, plan = fe.prepare(store, env, spec, release, policy, inputs['targets'], ep, sel['seed'], sel['world_bundle_sha256'],
                         'http://127.0.0.1:9090', run_dir, '/usr/local/bin/kubectl', inputs['min_running_containers'], scenario='E2')
    rep['prepare'] = {'status': plan.get('status'), 'reasons': plan.get('reasons')}
    if plan.get('status') != 'PREPARED':
        print(json.dumps(rep, indent=1, sort_keys=True))
        return 1
    rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
    rep['staged_env_approval'] = rc['experiment_env'].get(fi.F04_APPROVAL_ENV)
    rep['staged_argv'] = common.read_json(os.path.join(plan['run_dir'], 'config', 'BARRIER.json'))['experiment_argv'][1:]
    fx = os.path.join(scratch, 'fixtures')
    os.makedirs(fx)
    rep['fixture'] = hc_.export_fixture(plan['run_dir'], os.path.join(fx, 'f04-admitted'))
    base = common.read_json(os.path.join(fx, 'f04-admitted', 'launch.json'))
    for name, val in (('f04-refuse-no-approval', ''), ('f04-refuse-bad-operator', 'Not An Operator')):
        d = os.path.join(fx, name)
        os.makedirs(d)
        shutil.copyfile(os.path.join(fx, 'f04-admitted', 'targets.json'), os.path.join(d, 'targets.json'))
        L = json.loads(json.dumps(base))
        L['env'][fi.F04_APPROVAL_ENV] = val
        L.update(expect='REFUSED_FACTORY_RUN', expect_error=REFUSAL)
        with open(os.path.join(d, 'launch.json'), 'w') as f:
            json.dump(L, f, indent=1, sort_keys=True)
    if a.v2_target:
        # F04-GO-REFUSAL-2026-11-13: the two preflight checks that refused the genuine bounded-lock world
        from v2 import factory_cli as fc
        shadow = os.path.join(scratch, 'shadow-run')
        os.makedirs(os.path.join(shadow, 'bin'))
        os.makedirs(os.path.join(shadow, 'inputs'))
        shutil.copy2(a.v2_target, os.path.join(shadow, 'bin', 'factory-target'))
        shutil.copy2(os.path.join(plan['run_dir'], 'inputs', 'targets.json'), os.path.join(shadow, 'inputs', 'targets.json'))
        exp = common.read_json(os.path.join(plan['run_dir'], 'PLAN.json'))['expected_episode']
        rep['executor_static_admission'] = preflight.check_executor_static(rc, shadow, exp['episode_id'], sel['world_bundle_sha256'])
        lab_ = {'store': store, 'policy': policy, 'release': release}
        rep['factory_admission_preview'] = fc.admission_preview(lab_, env, spec, os.path.join(plan['run_dir'], 'PLAN.json'))
    if a.run_go:
        rep['executor_go'] = go = run_go(fx, report=False)
        rep['executor_report'] = rpt = run_go(fx, report=True)
        rep['executor_lines'] = [ln for ln in rpt['log'] if 'f04_handoff_report_test.go' in ln]
    with open(os.path.join(scratch, 'F04-ACTIVATION-HANDOFF-OFFLINE.json'), 'x') as f:
        json.dump(rep, f, indent=1, sort_keys=True)
    print(json.dumps(rep, indent=1, sort_keys=True))
    good = (bool(rep['checks']['held_without_lift']) and bool(rep['checks']['activation_without_lift'])
            and rep['checks']['activation_with_fixture_lift'] == (fx_op, []) and rep['checks']['offer_with_fixture_lift'] is None
            and rep['staged_env_approval'] == fx_op and not rep['selection']['seed_consumed_in_lab_store'])
    if a.v2_target:
        good = good and rep['executor_static_admission']['status'] == 'VERIFIED' and rep['factory_admission_preview']['status'] == 'VERIFIED'
    if a.run_go:
        good = good and go['returncode'] == 0 and go['subtests'] == {
            'f04-admitted': 'PASS', 'f04-refuse-bad-operator': 'PASS', 'f04-refuse-no-approval': 'PASS'}
    print('F04-ACTIVATION-HANDOFF', 'PASS' if good else 'FAIL')
    return 0 if good else 1


if __name__ == '__main__':
    sys.exit(main())
