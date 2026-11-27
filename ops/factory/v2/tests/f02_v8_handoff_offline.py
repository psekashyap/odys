"""OFFLINE-ONLY F02 Path B handoff check (V2-F02:E2v8/v1). TEST TOOL: never imported by the CLI, never run on the lab store.

It proves, without any cluster, kubectl or fault, that the planner's F02 Path B inputs reach the executor's OWN Go code
exactly as projected:
  1. a SCRATCH store gets an offline test-fixture lift (LIFT-F02-MTA-1 with the bootstrap amendment and the Path B condition;
     the decision and review files are labelled OFFLINE TEST FIXTURE, are not operator decisions and live only under --scratch).
     This is the only way the hold is passed here, and it never touches ~/factory-store;
  2. the real planner (planner.select over the pinned factory-plan binary, judge_candidate, write_inputs) selects an F02
     world and compiles the ONE sealed options file (rules/f02_path_b.compile_options -> executor_config.f02_v8_options);
  3. factory_episode.prepare (family_inputs.factory_episode_launch with the planner's sha pin, launch_prep) stages the
     exact `arena-gate factory-run E2 ... F-SERVICE-LATENCY` invocation into the scratch run dir;
  4. handoff_check.export_fixture + run_go_handoff: TestFactoryHandoffGeneratedInputs (the executor's own test) over the
     admitted fixture and three refusal fixtures (no options, a tampered sha pin, tampered option bytes, options without a
     screen), plus the read-only report overlay tests/go/f02v8_handoff_report_test.go that logs the v8 scenario the
     executor's code builds; the report is compared with the planner projection.
Python-side refusals are checked too (family_inputs with a wrong sha pin; write_inputs without the adoption).

  python3 -I -B ops/factory/v2/tests/f02_v8_handoff_offline.py --scratch DIR --factory-plan EXE --world-block J \
      --lab-store ~/factory-store --environment ENV.json [--run-go]
--lab-store is READ ONLY: the release candidate, its FACTORY_LAB approval, the ADOPTED policy (+ its ADOPT record) and the
capacity calibration are copied into the scratch store; nothing is written there.
"""
import argparse
import glob
import json
import os
import re
import shlex
import shutil
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import campaign as cm, common, factory_episode as fe, family_inputs as fi, handoff_check as hc_, planner as pl  # noqa: E402
from v2.rules import f02_bootstrap as B, f02_mta1 as F02, f02_path_b as P, lift  # noqa: E402

FIXTURE_HOST = {'mem_total_gib': 31.3, 'mem_available_gib': 28.0, 'balloon_present': True, 'balloon_deflate_on_oom': True,
                'balloon_now_gib': 0.0, 'cpus': 8, 'disk_free_gib': 100.0, 'at': 'offline-fixture-host'}


def _put(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write(text)
    return path


def offline_fixture_adoption(store):
    """A scratch-store LIFT-F02-MTA-1 adopting the bootstrap amendment and Path B (OFFLINE TEST FIXTURE, like the unit tests)."""
    d = os.path.join(store, 'fixture-inputs')
    dossier = _put(d + '/DOSSIER.md', '# OFFLINE TEST FIXTURE dossier (scratch store only; not the operator dossier)\n')
    decision = _put(d + '/DECISION.md', 'OFFLINE TEST FIXTURE - NOT AN OPERATOR DECISION (scratch store only)\n%s\n%s\n' % (
        B.DECISION_LINE, P.DECISION_LINE))
    dr = lift.draft(F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, os.path.abspath(F02.__file__), dossier, decision,
                    conditions=[B.condition(), P.condition()])
    review = _put(d + '/REVIEW.md', 'VERDICT: NO BLOCKER\nOFFLINE TEST FIXTURE - NOT AN INDEPENDENT REVIEW\ndraft %s\ndossier %s\n'
                  'rule %s\namendment %s\npath-b %s\n' % (dr['content_sha256'], dr['dossier']['sha256'], F02.RULE_SHA256,
                                                         B.RULE_SHA256, P.CONTRACT_SHA256))
    return lift.adopt(dr, review, os.path.join(store, 'approved'))


def scratch_store(scratch, lab_store):
    store = os.path.join(scratch, 'store')
    os.makedirs(os.path.join(store, 'approved'))
    os.makedirs(os.path.join(store, 'reports'))
    os.makedirs(os.path.join(store, 'proposals'))
    os.chmod(store, 0o700)
    for sub, pat in (('reports', '*-POLICY-*.md'), ('proposals', 'POLICY-*.CANDIDATE.json'), ('proposals', 'CAPACITY-*.json')):
        for p in glob.glob(os.path.join(lab_store, sub, pat)):
            shutil.copy2(p, os.path.join(store, sub, os.path.basename(p)))
    for pat in ('approved/POLICY-*.ADOPTED.json', 'approved/ADOPT-*.json', 'approved/GO-ADOPT-*.json', 'approved/LAB-RELEASE-*.json'):
        for p in glob.glob(os.path.join(lab_store, pat)):
            shutil.copy2(p, os.path.join(store, 'approved', os.path.basename(p)))
    for sub in ('releases', 'capacity'):
        shutil.copytree(os.path.join(lab_store, sub), os.path.join(store, sub))
    for n in ('STORE.json',):
        shutil.copy2(os.path.join(lab_store, n), os.path.join(store, n))
    for d in common.read_json(os.path.join(store, 'STORE.json')).get('layout') or ():
        os.makedirs(os.path.join(store, d), exist_ok=True)
        os.chmod(os.path.join(store, d), 0o700)
    return store


def sg_docker(cmd, **kw):
    return subprocess.run(['sg', 'docker', '-c', shlex.join(cmd)], **kw)


def parse_tabs(line, tag):
    i = line.find(tag + '\t')
    if i < 0:
        return None
    return dict(x.split('=', 1) for x in line[i + len(tag) + 1:].split('\t') if '=' in x)


def compare(report, proj, sha):
    """Executor report (V8 / V8_PHASES / STDOUT lines) vs the planner projection: the list of mismatches ([] = equal)."""
    v8 = next((parse_tabs(x, 'V8') for x in report if '\tV8\t' in x or ': V8\t' in x), None)
    ph = next((parse_tabs(x, 'V8_PHASES') for x in report if 'V8_PHASES\t' in x), None)
    st = [x for x in report if 'V2_EXPERIMENT_OPTIONS' in x]
    if not v8 or not ph or not st:
        return ['the executor report lacks the V8 / V8_PHASES / V2_EXPERIMENT_OPTIONS lines']
    bad = []
    want = {'options_sha256': sha, 'scenario_version': str(proj['scenario_version']),
            'front_door': '%s/%g' % (proj['front_door']['kind'], proj['front_door']['v8_rps']), 'onset_s': str(proj['onset_range_s'][0]),
            'onset_jitter_s': str(proj['onset_range_s'][1] - proj['onset_range_s'][0]),
            'onset_range_s': '[%d,%d]' % tuple(proj['onset_range_s']), 'ttl_s': str(proj['ttl_s']),
            'window_s': str(proj['observation_window_s']), 'recovery_observation_s': str(proj['recovery_observation_s']),
            'recovery_grace_s': str(proj['recovery_grace_s']), 'phase_policy_declared': 'true',
            'phase_policy_version': proj['phase_policy']['version'], 'wall_clock_s': str(proj['wall_clock_s']),
            'in_run_context_s': str(proj['in_run_context_s'])}
    for k, v in want.items():
        if v8.get(k) != v:
            bad.append('%s: executor %r, planner %r' % (k, v8.get(k), v))
    for k, v in proj['phase_policy'].items():
        if k != 'version' and ph.get(k) != str(v):
            bad.append('phase %s: executor %r, planner %r' % (k, ph.get(k), v))
    if 'sha256=%s\tscenario_version=8' % sha not in st[0]:
        bad.append('executor stdout %r does not name the planner options sha and scenario_version=8' % st[0])
    return bad


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--scratch', required=True)
    ap.add_argument('--factory-plan', required=True)
    ap.add_argument('--world-block', required=True)
    ap.add_argument('--lab-store', required=True)
    ap.add_argument('--environment', required=True)
    ap.add_argument('--run-go', action='store_true')
    a = ap.parse_args(argv)
    scratch = os.path.abspath(a.scratch)
    if os.path.realpath(scratch).startswith(os.path.realpath(a.lab_store)):
        raise SystemExit('the scratch dir must not be inside the lab store')
    os.makedirs(scratch, exist_ok=False)
    rep = {'tool': 'f02_v8_handoff_offline (OFFLINE TEST TOOL)', 'contract_sha256': P.CONTRACT_SHA256, 'checks': {}}
    store = scratch_store(scratch, a.lab_store)
    env = common.read_json(a.environment)
    block = common.read_json(a.world_block)
    policy = common.read_json(sorted(glob.glob(os.path.join(store, 'approved', 'POLICY-*.ADOPTED.json')))[-1])
    cand_path = os.path.join(store, 'releases', 'CANDIDATE.json')
    cand = common.read_json(cand_path)
    approval = sorted(glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-%s-*.json' % cand['release_id'])))[-1]
    release = {'candidate_path': cand_path, 'approved_root': store, 'approval_rel': os.path.relpath(approval, store),
               'bin_dir': os.path.expanduser('~/factory-release/%s/bin' % cand['release_id']), 'assurance': 'FACTORY_LAB'}

    # Python-side refusal 1: no adoption -> F02 is held and write_inputs refuses
    rep['checks']['held_without_adoption'] = pl.offer_problem('F02', store_root=store)
    offline_fixture_adoption(store)
    rep['checks']['path_b_activation'] = P.activation(os.path.join(store, 'approved'))
    rep['checks']['bootstrap_lane'] = B.status(store, os.path.join(store, 'approved'))['state']
    rep['checks']['offer_after_fixture_adoption'] = pl.offer_problem('F02', store_root=store)

    work = os.path.join(scratch, 'work')
    os.makedirs(work)
    sel = pl.select('F02', a.factory_plan, block, policy, store, env['cluster']['uid'], work, host=dict(FIXTURE_HOST),
                    accept_balloon_risk=True, n=64)
    rep['selection'] = {k: sel[k] for k in ('family', 'campaign_id', 'key', 'seed', 'world_bundle_sha256', 'explanation',
                                            'scenario_identity', 'non_comparable_with')}
    rep['selection']['executor_contract'] = proj = sel['choice']['executor_contract']
    rep['selection']['rejected_first'] = sel['rejected'][:3]
    inputs = pl.write_inputs(sel, block, env, os.path.join(work, 'inputs'), store_root=store)
    rep['inputs'] = {k: inputs[k] for k in ('experiment_options', 'experiment_options_sha256', 'screen_basis', 'scenario_identity',
                                            'non_comparable_with', 'scenario')}
    rep['inputs']['options_verify'] = P.verify_options_file(inputs['experiment_options'], inputs['experiment_options_sha256'])
    spec = common.read_json(inputs['spec'])
    rep['inputs']['spec_identity'] = (spec.get('experiment_id'), spec.get('scenario_identity'), spec.get('non_comparable_with'))

    ep = cm.episode_id(sel['campaign_id'] + '.handoff-check', sel['key'], 1)   # never a live episode id
    rep['episode_id'] = ep
    rep['projected_onset_s'] = P.onset_s(ep, sel['seed'])
    # Python-side refusal 2: a wrong sha pin
    try:
        fe.prepare(store, env, spec, release, policy, inputs['targets'], ep, sel['seed'], sel['world_bundle_sha256'],
                   'http://127.0.0.1:9090', os.path.join(scratch, 'run-badpin'), '/usr/local/bin/kubectl',
                   inputs['min_running_containers'], scenario='E2', experiment_options=inputs['experiment_options'],
                   experiment_options_sha256='0' * 64)
        rep['checks']['python_bad_pin'] = 'NOT REFUSED'
    except fi.FamilyInputsRefused as e:
        rep['checks']['python_bad_pin'] = 'REFUSED: %s' % e
    run_dir = os.path.join(scratch, 'run')
    _, plan = fe.prepare(store, env, spec, release, policy, inputs['targets'], ep, sel['seed'], sel['world_bundle_sha256'],
                         'http://127.0.0.1:9090', run_dir, '/usr/local/bin/kubectl', inputs['min_running_containers'],
                         scenario='E2', experiment_options=inputs['experiment_options'],
                         experiment_options_sha256=inputs['experiment_options_sha256'])
    rep['prepare'] = {'status': plan.get('status'), 'reasons': plan.get('reasons')}
    if plan.get('status') != 'PREPARED':
        print(json.dumps(rep, indent=1, sort_keys=True))
        return 1
    fx = os.path.join(scratch, 'fixtures')
    os.makedirs(fx)
    ok = hc_.export_fixture(plan['run_dir'], os.path.join(fx, 'f02v8-admitted'))
    rep['fixture'] = ok
    base_launch = common.read_json(os.path.join(fx, 'f02v8-admitted', 'launch.json'))
    opts_raw = open(os.path.join(fx, 'f02v8-admitted', 'experiment-options.json'), 'rb').read()

    def variant(name, expect_error, env_patch=None, options_bytes=None, production_error=None):
        d = os.path.join(fx, name)
        os.makedirs(d)
        shutil.copyfile(os.path.join(fx, 'f02v8-admitted', 'targets.json'), os.path.join(d, 'targets.json'))
        L = json.loads(json.dumps(base_launch))
        if options_bytes is not None:
            with open(os.path.join(d, 'experiment-options.json'), 'wb') as f:
                f.write(options_bytes)
            L['env']['ARENA_V2_EXPERIMENT_OPTIONS'] = '/fixtures/%s/experiment-options.json' % name
        L['env'].update(env_patch or {})
        L.update(expect='REFUSED_FACTORY_RUN', expect_error=expect_error, production_expect='REFUSED_FACTORY_RUN',
                 production_expect_error=production_error or expect_error)
        with open(os.path.join(d, 'launch.json'), 'w') as f:
            json.dump(L, f, indent=1, sort_keys=True)

    doc = json.loads(opts_raw)
    tampered = dict(doc, pre_injection_screen=dict(doc['pre_injection_screen'], amplification=1.0))
    noscreen = {k: v for k, v in doc.items() if k != 'pre_injection_screen'}
    import hashlib
    variant('f02v8-refuse-no-options', 'pre-injection traffic screen',
            {'ARENA_V2_EXPERIMENT_OPTIONS': '', 'ARENA_V2_EXPERIMENT_OPTIONS_SHA256': ''})
    variant('f02v8-refuse-tampered-sha', 'experiment options sha256', {'ARENA_V2_EXPERIMENT_OPTIONS_SHA256': 'f' * 64},
            options_bytes=opts_raw)
    variant('f02v8-refuse-tampered-bytes', 'experiment options sha256', options_bytes=common.canonical(tampered))
    variant('f02v8-refuse-no-screen', hc_.HARNESS_TIMEOUT_REFUSAL,
            {'ARENA_V2_EXPERIMENT_OPTIONS_SHA256': hashlib.sha256(common.canonical(noscreen)).hexdigest()},
            options_bytes=common.canonical(noscreen), production_error='F02 needs the pre-injection screen')
    if a.run_go:
        go = hc_.run_go_handoff(fx, sh=sg_docker, report_overlay=hc_.F02V8_REPORT_TEST, cpus=3)
        rep['executor_go'] = go
        rep['comparison_mismatches'] = compare(go['report'], proj, inputs['experiment_options_sha256'])
    with open(os.path.join(scratch, 'F02V8-HANDOFF-OFFLINE.json'), 'x') as f:
        json.dump(rep, f, indent=1, sort_keys=True)
    print(json.dumps(rep, indent=1, sort_keys=True))
    good = (rep['checks']['python_bad_pin'].startswith('REFUSED') and not rep['checks']['path_b_activation']
            and rep['checks']['held_without_adoption'] and not rep['inputs']['options_verify'])
    if a.run_go:
        good = good and rep['executor_go']['returncode'] == 0 and not rep['comparison_mismatches'] and \
            all(v == 'PASS' for v in rep['executor_go']['subtests'].values()) and len(rep['executor_go']['subtests']) == 5 and \
            all(v == 'PASS' for v in rep['executor_go']['production_subtests'].values()) and \
            len(rep['executor_go']['production_subtests']) == 5
    print('F02V8-HANDOFF', 'PASS' if good else 'FAIL')
    return 0 if good else 1


if __name__ == '__main__':
    sys.exit(main())
