"""Suite-to-executor handoff check (non-injecting) for a CLI-written campaign plan (odys.factory.v2 handoff-check.v1).

For every item of <run root>/CAMPAIGN-PLAN.json:
  1. the ACTUAL campaign runner's preparation path: campaign.Campaign (load_plan, its environment record) and its
     prepare_fn with Campaign._attempt's exact arguments (the environment-binding check lives there), into
     <out>/prepared/<key>/run; no authority, no approval and no runner GO is written;
  2. every spec binds the campaign plan's environment record;
  3. the real preflight and the FACTORY admission preview on each prepared plan;
  4. the executor's own Go code on the prepared plan's exact executor invocation (BARRIER.json experiment_argv,
     RUNNER.json experiment_env, the generated targets.json): arena/cmd/arena-gate TestFactoryHandoffGeneratedInputs
     (live.LoadConfigFromEnv + runFactoryEpisode up to the read-only cluster identity lookup), in the pinned Go toolchain
     with no network and the repository mounted read-only.
Nothing touches the cluster except preflight's read-only checks. Writes <out>/HANDOFF-CHECK.json; exit 0 only if every
item passes every step.

Usage: handoff_check.py <run root> <out dir> [--fixtures-only]
"""
import json
import os
import shutil
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from v2 import campaign as cm, common, factory_cli as fc, factory_episode as fe, planner, preflight  # noqa: E402

REPO = planner.REPO
GOLANG_IMAGE = planner.GOLANG_IMAGE
MODCACHE = os.path.expanduser('~/factory-work/gomod-build')
SCHEMA = common.schema('handoff-check')
HARNESS_TIMEOUT_REFUSAL = 'exceeds the run timeout 1m0s'


def export_fixture(run_dir, fx_dir, expect='ADMITTED', expect_error='', container_root='/fixtures'):
    """The prepared plan's exact executor invocation as a Go handoff fixture (targets.json + launch.json)."""
    rc = common.read_json(os.path.join(run_dir, 'config', 'RUNNER.json'))
    bar = common.read_json(os.path.join(run_dir, 'config', 'BARRIER.json'))
    argv = list(bar['experiment_argv'])
    if os.path.basename(argv[0]) != 'arena-gate' or argv[1] != 'factory-run':
        raise ValueError('%s: the staged experiment is not a factory-run invocation: %s' % (run_dir, argv[:2]))
    env = dict(rc['experiment_env'])
    os.makedirs(fx_dir, exist_ok=False)
    shutil.copyfile(env['ARENA_QUALIFY_TARGETS'], os.path.join(fx_dir, 'targets.json'))
    env['ARENA_QUALIFY_TARGETS'] = 'targets.json'   # replaced by the test with the fixture's absolute path
    if env.get('ARENA_V2_EXPERIMENT_OPTIONS'):
        # F02 (Path B): the sealed options travel byte for byte; the env names the copy where run_go_handoff mounts it
        # (/fixtures/<key>/), and the sha pin is unchanged, so the executor re-verifies exactly the staged bytes
        shutil.copyfile(env['ARENA_V2_EXPERIMENT_OPTIONS'], os.path.join(fx_dir, 'experiment-options.json'))
        env['ARENA_V2_EXPERIMENT_OPTIONS'] = '%s/%s/experiment-options.json' % (container_root, os.path.basename(fx_dir))
    if env.get('ARENA_FACTORY_PRE_INJECTION_GATE'):
        # F02 Path A / DC-1 v2: the sealed run-level gate travels byte for byte like the options (same pin; the executor
        # re-verifies exactly the staged bytes). The gate adds no experiment budget, so no harness-timeout substitution applies.
        shutil.copyfile(env['ARENA_FACTORY_PRE_INJECTION_GATE'], os.path.join(fx_dir, 'pre-injection-gate.json'))
        env['ARENA_FACTORY_PRE_INJECTION_GATE'] = '%s/%s/pre-injection-gate.json' % (container_root, os.path.basename(fx_dir))
    acts = argv[5:]
    doc = {'argv': argv[1:], 'env': env, 'expect': expect, 'expect_error': expect_error, 'actuators': acts, 'source_run_dir': run_dir}
    if env.get('ARENA_V2_EXPERIMENT_OPTIONS'):
        # TestFactoryHandoffGeneratedInputs runs under the test deps' 1-minute run timeout (main_test.go gateBDeps), so an
        # optioned run is refused there by checkExperimentRun before anything else; the production-timeout replay
        # (F02V8_REPORT_TEST, main.go 45 min) carries the real expectation
        doc.update(production_expect=expect, production_expect_error=expect_error)
        if expect == 'ADMITTED':
            doc.update(expect='REFUSED_FACTORY_RUN', expect_error=HARNESS_TIMEOUT_REFUSAL)
    with open(os.path.join(fx_dir, 'launch.json'), 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
    return {'fixture': fx_dir, 'argv': argv[1:], 'actuators': acts, 'optioned': bool(env.get('ARENA_V2_EXPERIMENT_OPTIONS')),
            'gated': bool(env.get('ARENA_FACTORY_PRE_INJECTION_GATE'))}


F02V8_REPORT_TEST = os.path.join(HERE, 'tests', 'go', 'f02v8_handoff_report_test.go')


def run_go_handoff(fixtures_dir, sh=subprocess.run, report_overlay=None, cpus=None):
    """The executor's own Go code over the fixtures (pinned toolchain, --network none, repository read-only).
    report_overlay: an extra read-only *_test.go copied into the container's throw-away copy of arena/cmd/arena-gate (the
    F02 Path B report, F02V8_REPORT_TEST); it only logs what the executor's own code builds. cpus: a CPU cap (shared host)."""
    mounts, extra, run = [], '', 'TestFactoryHandoffGeneratedInputs'
    if report_overlay:
        mounts = ['-v', '%s:/overlay/%s:ro' % (os.path.abspath(report_overlay), os.path.basename(report_overlay))]
        extra = 'cp /overlay/%s cmd/arena-gate/ && ' % os.path.basename(report_overlay)
        run = 'TestFactoryHandoffGeneratedInputs|TestF02V8HandoffReport'
    lim = ['--cpus', str(cpus), '-e', 'GOMAXPROCS=%d' % int(cpus)] if cpus else []
    cmd = ['docker', 'run', '--rm', '--network', 'none', '--read-only', '--memory', '6g', '--tmpfs', '/tmp:rw,exec,size=8g'] + lim + [
           '--user', '%d:%d' % (os.getuid(), os.getgid()), '-e', 'HOME=/tmp', '-e', 'GOCACHE=/tmp/gc', '-e', 'GOTOOLCHAIN=local',
           '-e', 'CGO_ENABLED=0', '-e', 'GOFLAGS=-mod=readonly', '-e', 'GOMODCACHE=/gomod', '-e', 'GOPROXY=off',
           '-e', 'FACTORY_HANDOFF_FIXTURES=/fixtures', '-v', '%s:/repo:ro' % REPO, '-v', '%s:/gomod:ro' % MODCACHE,
           '-v', '%s:/fixtures:ro' % os.path.abspath(fixtures_dir)] + mounts + [GOLANG_IMAGE, 'bash', '-c',
           'mkdir /tmp/r && cd /repo && tar --exclude=.git -cf - arena | tar -xf - -C /tmp/r && cd /tmp/r/arena && ' + extra +
           "go test -count=1 -v -run '%s' ./cmd/arena-gate/" % run]
    p = sh(cmd, capture_output=True, text=True, timeout=1800)
    lines = [ln for ln in (p.stdout + p.stderr).splitlines() if ln.startswith(('--- ', 'ok ', 'FAIL', 'PASS', '    '))]
    sub, prod = {}, {}
    for ln in lines:
        s = ln.strip()
        if s.startswith(('--- PASS: TestFactoryHandoffGeneratedInputs/', '--- FAIL: TestFactoryHandoffGeneratedInputs/')):
            sub[s.split('/')[1].split(' ')[0]] = 'PASS' if s.startswith('--- PASS') else 'FAIL'
        if s.startswith(('--- PASS: TestF02V8HandoffReport/', '--- FAIL: TestF02V8HandoffReport/', '--- SKIP: TestF02V8HandoffReport/')):
            prod[s.split('/')[1].split(' ')[0]] = s.split(':')[0][4:]
    return {'returncode': p.returncode, 'subtests': sub, 'production_subtests': prod, 'log': lines[-60:],
            'report': [ln.strip() for ln in lines if 'f02v8_handoff_report_test.go' in ln or 'TestF02V8HandoffReport' in ln]}


def main(argv):
    root, out = argv[0], argv[1]
    os.makedirs(out, exist_ok=False)
    plan_path = os.path.join(root, 'CAMPAIGN-PLAN.json')
    c = cm.Campaign(plan_path, os.path.join(out, 'NO-APPROVAL-WRITTEN.json'), os.path.join(out, 'campaign'))   # load_plan
    env_sha = c.environment['content_sha256']
    lab = fc.lab_context(c.store)
    policy = common.read_json(c.plan['policy'])
    rep = {'schema': SCHEMA, 'plan': plan_path, 'campaign_id': c.plan['campaign_id'], 'plan_sha256': common.sha256_file(plan_path),
           'campaign_environment_sha256': env_sha, 'items': [], 'ok': True}
    fixtures = os.path.join(out, 'fixtures')
    os.makedirs(fixtures)
    for item in c.plan['episodes']:
        r = {'key': item['key'], 'seed': item['seed'], 'scenario': item.get('scenario'), 'problems': []}
        spec, targets = common.read_json(item['spec']), common.read_json(item['targets'])
        r['spec_environment_sha256'] = spec['environment']['environment_sha256']
        if r['spec_environment_sha256'] != env_sha:
            r['problems'].append('the spec binds environment %s, the campaign plan %s' % (r['spec_environment_sha256'][:16], env_sha[:16]))
        try:
            r['route'] = list(fe.spec_route(spec, targets, item.get('scenario')))
            ep = cm.episode_id(c.plan['campaign_id'] + '.handoff-check', item['key'], 1)   # never a live episode id
            run_dir = os.path.join(out, 'prepared', item['key'], 'run')
            os.makedirs(os.path.dirname(run_dir))
            _, plan = c.prepare_fn(c.store, c.environment, spec, c._release(), policy, item['targets'], ep, item['seed'],
                                   item['world_bundle_sha256'], c.plan['prometheus_url'], run_dir, c.plan['kubectl'],
                                   item['min_running_containers'], scenario=item.get('scenario'),
                                   prometheus_portforward=fe._portforward(c.plan['prometheus_url']) if c.plan.get('prometheus_portforward') else None,
                                   bad_deploy_allow=common.read_json(item['bad_deploy_allow']) if item.get('bad_deploy_allow') else None,
                                   provider_opt_in=item.get('provider_opt_in'), experiment_options=item.get('experiment_options'),
                                   experiment_options_sha256=item.get('experiment_options_sha256'), **cm.gate_kwargs(item),
                                   **cm.brain_plane_5s_kwargs(item))   # the same BRAIN_5S choice as Campaign._attempt
            r['prepare'] = plan.get('status')
            if plan.get('status') != 'PREPARED':
                r['problems'].append('prepare %s: %s' % (plan.get('status'), plan.get('reasons')))
            else:
                pp = os.path.join(plan['run_dir'], 'PLAN.json')
                pf = preflight.run_preflight(pp, c._release(), policy, c.environment, c.store, accept_balloon_risk=True)
                adm = fc.admission_preview(lab, c.environment, spec, pp)
                r['preflight'], r['admission_preview'] = pf['verdict'], adm['status']
                r['preflight_not_verified'] = [(x['id'], x['status'], x['detail'][:200]) for x in pf['checks'] if x['status'] != 'VERIFIED']
                if pf['verdict'] != 'VERIFIED':
                    r['problems'].append('preflight %s' % pf['verdict'])
                if adm['status'] != 'VERIFIED':
                    r['problems'].append('admission preview: %s' % adm['detail'][:200])
                if os.path.lexists(os.path.join(plan['run_dir'], fe.OPERATOR_GO)):
                    r['problems'].append('a runner GO exists (must never happen here)')
                r['fixture'] = export_fixture(plan['run_dir'], os.path.join(fixtures, item['key']))
        except Exception as e:   # noqa: BLE001 - any failure is a handoff failure
            r['problems'].append('%s: %s' % (type(e).__name__, e))
        rep['items'].append(r)
    if '--fixtures-only' not in argv:
        optioned = any((r.get('fixture') or {}).get('optioned') for r in rep['items'])
        go = run_go_handoff(fixtures, report_overlay=F02V8_REPORT_TEST if optioned else None)
        rep['executor_go'] = go
        for r in rep['items']:
            v = go['subtests'].get(r['key'])
            if (r.get('fixture') or {}).get('optioned') and v == 'PASS':
                v = go['production_subtests'].get(r['key'])   # the production-timeout replay decides an optioned item
            r['executor'] = v or 'NOT_RUN'
            if v != 'PASS':
                r['problems'].append('executor handoff %s' % (v or 'not run'))
        if go['returncode'] != 0 and not any(r['problems'] for r in rep['items']):
            rep['items'][0]['problems'].append('go test exit %d' % go['returncode'])
    rep['ok'] = all(not r['problems'] for r in rep['items'])
    common.write_once(os.path.join(out, 'HANDOFF-CHECK.json'), rep, mode=0o444)
    for r in rep['items']:
        print(json.dumps({k: r.get(k) for k in ('key', 'seed', 'scenario', 'route', 'prepare', 'preflight', 'admission_preview',
                                                 'executor', 'problems')}), flush=True)
    print('HANDOFF', 'PASS' if rep['ok'] else 'FAIL', env_sha[:16])
    return 0 if rep['ok'] else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
