"""Offline tests for the FACTORY-V2 F06 smoke driver (stdlib unittest; no cluster, no docker, no network, no real process).

  python3 -I -B -m unittest discover -s factory/smoke/tests -t factory/smoke

fixtures/template/ holds byte copies of the sealed V1 slot lr-d4-p14/P000002 configuration files the driver templates from. Each
test builds a fake release root, an ADOPTED fake seed domain and a private seed ledger in a temporary V2 root; the module's V2
paths are redirected there. The live executor runs against fake processes, a fake clock and fake read-only cluster answers.
"""
import base64
import fcntl
import hashlib
import io
import json
import os
import re
import signal
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
import f06_smoke as f  # noqa: E402
from factory import seeds  # noqa: E402

TEMPLATE = os.path.join(HERE, 'fixtures', 'template')
REV = '1111111111111111111111111111111111111111'
REPO = 'registry.example.invalid/retired-project/arena-dependencies/arena-runtime'
GOOD = 'sha256:' + 'a' * 64
BAD = REPO + '@sha256:' + 'b' * 64
RECIPE = f.load(os.path.join(TEMPLATE, 'gate-a', 'config', 'QUAL-DRIVER.json'))['bad_deploy']['variants']['1']['recipe_sha256']


def go_blob(version='go1.22.12', rev=REV, modified='false'):
    """A minimal Go >= 1.18 inline build-info blob."""
    def uv(n):
        out = b''
        while True:
            c = n & 0x7f
            n >>= 7
            if n:
                out += bytes([c | 0x80])
            else:
                return out + bytes([c])
    mod = '\npath\tx\nbuild\tvcs=git\nbuild\tvcs.revision=%s\nbuild\tvcs.modified=%s\n' % (rev, modified)
    hdr = b'\xff Go buildinf:' + bytes([8, 2]) + b'\0' * 16
    return b'junk' + hdr + uv(len(version)) + version.encode() + uv(len(mod)) + mod.encode() + b'tail'


def fake_target(seed, eligible=3, milli=348, verdict='ELIGIBLE'):
    targets = [{'service': 'svc-%03d' % (7 + i), 'slot': '', 'expected_rps': 1.5 + i, 'min_caller_timeout_ms': 1000,
                'worst_call_latency_ms': 9} for i in range(eligible)]
    return {'schema': 'arena.v2.smoke-target.v1', 'verdict': verdict, 'world_bundle_sha256': 'c' * 64,
            'materialized_bundle_sha256': 'd' * 64, 'service_count': 21, 'target_milli_rps': milli, 'target_peak_milli_rps': milli,
            'async_provider': 'kafka', 'order': 'production.EligibleTargets order', 'eligible_targets': targets,
            'first_eligible_target': targets[0] if targets else None,
            'gate_a_deploy_args': ['-seed', str(seed), '-episode-id', 'ep-gate'], 'episode_deploy_args': []}


def read_jsonl(path):
    with open(path, 'rb') as fh:
        return [json.loads(x) for x in fh.read().splitlines() if x.strip()]


# The pinned C12 Q01 record (sha256 f.Q01_TOLERANCES_SHA) as a repository fixture. Without it the live executor's `tools`
# step reads the retired ~/day9-ops V1 path, fails closed, and the STOP / SIGINT / timeout tests never reach a step.
Q01_FIXTURE = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'fixtures', 'q01', 'C12.json')
Q01_FIXTURE = os.path.realpath(Q01_FIXTURE)


class Env(unittest.TestCase):
    """A temporary V2 root: a fake release, an ADOPTED v2-fo1 domain for REV, a private seed ledger."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = os.path.realpath(self.tmp.name)
        self.v2 = os.path.join(root, 'factory-v2')
        self.smoke = os.path.join(self.v2, 'smoke')
        self.rel = os.path.join(self.v2, 'release', 'fake')
        bin_dir = os.path.join(self.rel, 'out-a', 'bin')
        os.makedirs(bin_dir)
        os.makedirs(os.path.join(self.rel, 'bad-deploy'))
        shas = {}
        for b in f.V2_BINARIES + f.PLAN_TOOLS:
            p = os.path.join(bin_dir, b)
            with open(p, 'wb') as fh:
                fh.write(go_blob() + b.encode())
            shas[b] = f.sha_file(p)
        with open(os.path.join(self.rel, 'out-a', 'SHA256-bin.txt'), 'w') as fh:
            for b, h in shas.items():
                fh.write('%s  %s\n' % (h, b))
        iv = os.path.join(self.rel, 'bad-deploy', 'IMAGE-VERIFY.json')
        with open(iv, 'w') as fh:
            fh.write('{"verdict": "PASS"}')
        with open(os.path.join(self.rel, 'bad-deploy', 'NODES-VERIFY.json'), 'w') as fh:
            fh.write('{"verdict": "PASS"}')
        man = {'rev': REV, 'binaries_sha256': shas,
               'runtime_image': {'id': GOOD, 'ref': REPO + '@' + GOOD, 'revision_label': REV, 'labels': {'org.opencontainers.image.revision': REV}},
               'bad_deploy_image': {'ref': BAD, 'revision_label': REV, 'recipe_sha256': RECIPE, 'image_verify_sha256': f.sha_file(iv)}}
        raw = json.dumps(man).encode()
        with open(os.path.join(self.rel, 'RELEASE-MANIFEST.json'), 'wb') as fh:
            fh.write(raw)
        with open(os.path.join(self.rel, 'RELEASE-MANIFEST.json.sha256'), 'w') as fh:
            fh.write('%s  RELEASE-MANIFEST.json\n' % hashlib.sha256(raw).hexdigest())
        self.domain = dict(seeds.candidate_domain(generator_sha256=REV), status='ADOPTED')
        self.domain_path = os.path.join(self.v2, 'SEED-DOMAIN-v2-fo1.json')
        with open(self.domain_path, 'w') as fh:
            json.dump(self.domain, fh)
        self.ledger = seeds.Ledger(self.v2, self.domain, {'ranges': [], 'seeds': {}})
        self.v1stops = os.path.join(root, 'v1')
        os.makedirs(self.v1stops)
        self.patches = [mock.patch.object(f, 'V2_ROOT', self.v2), mock.patch.object(f, 'SMOKE_ROOT', self.smoke),
                        mock.patch.object(f, 'V2_STOP', os.path.join(self.v2, 'STOP')), mock.patch.object(f, 'V2_LOCK', os.path.join(self.v2, 'WRITER.lock')),
                        mock.patch.object(f, 'V1_STOP_PATHS', (os.path.join(self.v1stops, 'STOP'),)),
                        mock.patch.object(f, 'V1_STOP_GLOB', os.path.join(self.v1stops, '*', 'control', 'STOP')),
                        mock.patch.object(f, 'Q01_TOLERANCES', Q01_FIXTURE)]
        for p in self.patches:
            p.start()
        self.calls = []

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    def runner(self, fn=None):
        def run(argv, stdin, env):
            seed = int(argv[argv.index('-seed') + 1])
            self.calls.append((argv, json.loads(stdin), env))
            return 0, json.dumps(fn(seed) if fn else fake_target(seed)), ''
        return run

    def build(self, fn=None, domain_path='default'):
        return f.build_plan(release_root=self.rel, domain_path=self.domain_path if domain_path == 'default' else domain_path, now='2026-11-03T00:00:00Z',
                            template=TEMPLATE, target_runner=self.runner(fn), ledger=self.ledger)


class TestPureHelpers(unittest.TestCase):
    def test_seed_domain(self):
        for ok in (1901000000, 1918999999):
            self.assertEqual(f.check_seed(ok), ok)
        for bad in (1900999999, 1919000000, 1885251172, '1901000000', None):
            with self.assertRaises(f.Refused):
                f.check_seed(bad)

    def test_smoke_ids(self):
        a = f.smoke_ids('lr-d4-fo-p00', 1901000000, REV)
        self.assertEqual(a, f.smoke_ids('lr-d4-fo-p00', 1901000000, REV))
        self.assertEqual(a[0], 'lr-d4-fo-p00')
        self.assertTrue(all(re.match(r'^ep-[0-9a-f]{20}$', x) for x in a[1:]))
        self.assertNotEqual(a[1], a[2])
        self.assertNotEqual(a[1], f.smoke_ids('lr-d4-fo-p01', 1901000000, REV)[1])

    def test_changed_fields(self):
        rows = f.changed_fields('x', {'a': 1, 'b': {'c': [1, 2]}, 'd': 1}, {'a': 1, 'b': {'c': [1, 3]}, 'e': 2})
        self.assertEqual([(r['field'], r['v1'], r['v2']) for r in rows], [('b.c', [1, 2], [1, 3]), ('d', 1, '<absent>'), ('e', '<absent>', 2)])

    def test_go_build_info(self):
        with tempfile.NamedTemporaryFile() as fh:
            fh.write(go_blob(rev=REV, modified='true'))
            fh.flush()
            self.assertEqual(f.go_build_info(fh.name), {'go_version': 'go1.22.12', 'vcs': 'git', 'vcs.revision': REV, 'vcs.modified': 'true'})

    def test_proc_locks(self):
        with tempfile.NamedTemporaryFile() as fh:
            st = os.stat(fh.name)
            key = '%02x:%02x:%d' % (os.major(st.st_dev), os.minor(st.st_dev), st.st_ino)
            text = '1: FLOCK  ADVISORY  WRITE 4242 %s 0 EOF\n2: POSIX  ADVISORY  READ 7 00:01:5 0 EOF\n3: -> FLOCK ADVISORY WRITE 99 %s 0 EOF\n' % (key, key)
            self.assertEqual(f.proc_locks_holders(fh.name, text), [4242, 99])
        self.assertEqual(f.proc_locks_holders('/nonexistent/WRITER.lock', ''), [])

    def test_arena_processes(self):
        with tempfile.TemporaryDirectory() as d:
            for pid, argv in (('10', ['/x/bin/arena-gate', 'run', 'E2']), ('11', ['/usr/bin/python3', 'runner.py']),
                              ('12', ['/x/arena-factory-production', 'd9-run']), ('13', ['/x/arena-ctl', 'deploy'])):
                os.makedirs(os.path.join(d, pid))
                with open(os.path.join(d, pid, 'cmdline'), 'wb') as fh:
                    fh.write(b'\0'.join(a.encode() for a in argv) + b'\0')
            self.assertEqual(sorted(x.split()[1] for x in f.arena_processes(d, self_pid=13)), ['10', '12'])

    def test_host_memory(self):
        self.assertEqual(f.host_memory('MemAvailable: 100 kB\nBalloon: 5 kB\n'), (5, 100))
        self.assertEqual(f.host_memory('MemAvailable: 100 kB\n'), (0, 100))

    def test_guard_write_path(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.object(f, 'V2_ROOT', d):
            f.guard_write_path(os.path.join(d, 'smoke', 'x.json'))
            with self.assertRaises(f.Refused):
                f.guard_write_path('/tmp/elsewhere.json')


class TestPlan(Env):
    def test_seed_is_derived_claimed_and_ids_from_the_case(self):
        b = self.build()
        p = b['plan']
        sr = p['seed_record']
        self.assertEqual((sr['partition'], sr['case_id'], sr['c']), (0, 'lr-d4-fo-p00', 0))
        self.assertEqual(p['seed'], seeds.derive_seed(self.domain, 0, 0))
        self.assertEqual(p['smoke_id'], 'lr-d4-fo-p00')
        self.assertEqual(p['episode']['episode_id'], f.smoke_ids('lr-d4-fo-p00', p['seed'], REV)[1])
        self.assertEqual(p['blockers'], [])
        self.assertEqual(self.ledger.states(), {})  # building never claims
        f.write_plan(b, self.ledger)
        st = self.ledger.states()
        self.assertEqual(st[p['seed']]['state'], 'CLAIMED')
        self.assertEqual(st[p['seed']]['grant_id'], f.SEED_GRANT)
        plan, _ = f.load_plan(p['episode']['smoke_dir'])
        self.assertIn('claim', plan['seed_record'])
        self.assertEqual(self.build()['plan']['seed_record']['case_id'], 'lr-d4-fo-p01')  # the next plan: the next partition

    def test_ineligible_and_ceiling_candidates_advance_c_and_are_recorded(self):
        s0, s1, s2 = (seeds.derive_seed(self.domain, 0, c) for c in range(3))

        def fn(seed):
            if seed == s0:
                return fake_target(seed, verdict='PROFILE_INELIGIBLE', eligible=0)
            if seed == s1:
                return fake_target(seed, milli=4860)
            return fake_target(seed)
        p = self.build(fn)['plan']
        sk = p['seed_record']['skipped_candidates']
        self.assertEqual([(x['c'], x['seed']) for x in sk], [(0, s0), (1, s1)])
        self.assertTrue(sk[0]['reason'].startswith('NOT_ELIGIBLE'))
        self.assertTrue(sk[1]['reason'].startswith('GUARD_CEILING'))
        self.assertEqual((p['seed'], p['seed_record']['c']), (s2, 2))

    def test_no_eligible_candidate_refuses(self):
        with self.assertRaises(f.Refused):
            self.build(lambda seed: fake_target(seed, eligible=0))

    def test_our_own_tools_are_measured_not_pinned(self):
        # Rule 6: every stage tool is this repository's source; the plan records the bytes it staged.
        self.assertEqual({k: v[1] for k, v in f.TOOLCHAIN.items()}, {k: None for k in f.TOOLCHAIN})
        tc = self.build()['plan']['toolchain']
        for name, (rel, _) in f.TOOLCHAIN.items():
            self.assertEqual(tc[name]['sha256'], f.sha_file(os.path.join(f.REPO, rel)), name)
        pinned = dict(f.TOOLCHAIN, runner=(f.TOOLCHAIN['runner'][0], '0' * 64))
        with mock.patch.object(f, 'TOOLCHAIN', pinned), self.assertRaisesRegex(f.Refused, 'not the pinned'):
            self.build()  # a pinned tool still refuses a mismatch
        # the post-run check tools too: measured and recorded, never compared with a sha in source; the freshness POLICY
        # record is data and keeps its hash
        self.assertFalse(hasattr(f, 'CHECK_TOOL_PINS'))
        ct = self.build()['plan']['checks_toolchain']
        for name, rel in f.CHECK_TOOLS.items():
            self.assertEqual(ct[name]['sha256'], f.sha_file(os.path.join(f.REPO, rel)), name)
        with mock.patch.object(f, 'FRESHNESS_POLICY_SHA', '0' * 64), self.assertRaisesRegex(f.Refused, 'FRESHNESS-POLICY-V1'):
            self.build()

    def test_candidate_domain_is_a_blocker_and_never_claims(self):
        b = self.build(domain_path=None)
        self.assertTrue(any('not ADOPTED' in x for x in b['plan']['blockers']))
        with self.assertRaises(f.Refused):
            f.write_plan(b, self.ledger)
        self.assertEqual(self.ledger.states(), {})

    def test_domain_for_another_revision_refuses(self):
        d = dict(self.domain, selector=dict(self.domain['selector'], generator_sha256='2' * 40))
        with open(self.domain_path, 'w') as fh:
            json.dump(d, fh)
        with self.assertRaises(f.Refused):
            self.build()

    def test_release_tool_mismatch_refuses(self):
        with open(os.path.join(self.rel, 'out-a', 'bin', 'factory-target'), 'ab') as fh:
            fh.write(b'x')
        with self.assertRaises(f.Refused):
            self.build()

    def test_plan_fields_are_one_consistent_identity_and_conformance(self):
        b = self.build()
        p = b['plan']
        e = p['episode']
        files = {k[len(e['smoke_dir']) + 1:]: json.loads(v) for k, v in b['files'].items()}
        q = files['episodes/S000001/gate-a/config/QUAL-DRIVER.json']
        self.assertEqual(q['candidate_revision'], REV)
        self.assertEqual(q['bad_deploy']['variants']['1']['source_revision'], REV)
        self.assertEqual(q['target_deployment'], 'svc-007')
        self.assertEqual(q['arena_gate'], os.path.join(self.rel, 'out-a', 'bin', 'arena-gate'))
        self.assertEqual(q['image_digest'], GOOD)
        rc = files['episodes/S000001/gate-a/config/RUNNER.json']
        self.assertEqual(rc['experiment_env'][f.REMEDIATION_ENV], '')
        self.assertEqual(p['q01_tolerances']['sha256'], f.Q01_TOLERANCES_SHA)
        checks = {r['check']: r for r in p['conformance']}
        for want in ('seed', 'Gate-A (in-slot, fresh, world-bound)', 'guard (Gate-A stage)', 'guard (episode stage)',
                     'freshness C-1 (episode stage)', 'freshness C-2 (completed stages)', 'trace collection (episode stage)',
                     'Q01 (C12 v2 record, F06 binding)', 'DQ v4 stage evidence', 'DQ v4 training eligibility', 'no executor remediation',
                     'cleanup', 'custody (seals)', 'independent evaluation AGREE', 'FO-ADMIT-0 export separation', 'F07/F08 queue admission'):
            self.assertIn(want, checks)
        self.assertIn('-tolerances %s' % p['q01_tolerances']['path'], checks['Q01 (C12 v2 record, F06 binding)']['command'])
        # The Python connector is the only executor: the episode runs no remediation and nothing checks one.
        self.assertNotIn('R-REM-1 (1a/1b/1f + mode)', checks)
        self.assertEqual(p['factory_auto_remediation'], 'false')
        self.assertNotIn('remediation_catalogue_digest', p)
        self.assertNotIn('remediation_check', p['checks_toolchain'])
        self.assertTrue(checks['independent evaluation AGREE']['status'].startswith('NOT RUNNABLE'))
        self.assertIn('FAULT_ONLY_EVALUATION', checks['FO-ADMIT-0 export separation']['record_sha256'])

    def test_steps_and_handlers_agree(self):
        p = self.build()['plan']
        ids = [s[0] for s in f.steps(p)]
        self.assertEqual(len(ids), len(set(ids)))
        self.assertNotIn('remediation-check', ids)  # no R-REM-1 check: no executor remediation (nor in the family cases)
        self.assertEqual(set(ids), set(f.LiveRun.HANDLERS))
        self.assertFalse(hasattr(f, 'remediation_argv') or hasattr(f.LiveRun, 'h_remediation') or hasattr(f, 'REMEDIATION_CATALOGUE_DIGEST'))
        self.assertNotIn('remediation_check', f.CHECK_TOOLS)
        for sid, name in f.LiveRun.HANDLERS.items():
            self.assertTrue(name is None or hasattr(f.LiveRun, name), sid)

    def test_dry_run_prints_everything_and_writes_nothing(self):
        p = self.build()['plan']
        before = sorted(os.walk(self.v2))
        out = io.StringIO()
        f.print_steps(p, 'deadbeef', out)
        self.assertEqual(before, sorted(os.walk(self.v2)))
        text = out.getvalue()
        for unwanted in ('ARENA_FACTORY_AUTO_REMEDIATION=true', 'remediation_check.py', 'rollout_undo SUCCEEDED'):
            self.assertNotIn(unwanted, text)
        for want in ('## CONFORMANCE', 'ARENA_FACTORY_AUTO_REMEDIATION=', 'ARENA_FACTORY_V4_CONTEXT=', 'scrape_freshness.py assess',
                     'trace_check.py', 'quiescence-eval -stage-dir', 'stage_evidence_quality.py', 'SEED-LEDGER CONSUME',
                     'case lr-d4-fo-p00', 'episode-inspect --brain-safe'):
            self.assertIn(want, text)


class FakeProc:
    def __init__(self, run, argv, stdout):
        self.run, self.argv, self.stdout = run, argv, stdout
        self.pid = 10000 + len(run.procs)
        self.rc, self.polls, self.sigint, self.sigint_polls = 0, 0, False, 0
        self.life, self.ignore_sigint, self.on_poll = 1, False, None  # life: polls until exit (None: until signalled)
        run.procs.append(self)
        run.behave(self)

    def poll(self):
        if self.sigint and not self.ignore_sigint:
            return 130
        self.polls += 1
        if self.on_poll:
            self.on_poll(self)
        if self.life is None or self.polls <= self.life:
            return None
        return self.rc


class TestLiveExecutor(Env):
    def setUp(self):
        self._lh = f.StopWatch.lock_holders
        f.StopWatch.lock_holders = staticmethod(lambda path: [])  # the live V1 lock is not part of these fakes
        self.addCleanup(setattr, f.StopWatch, 'lock_holders', self._lh)
        super().setUp()
        self.b = self.build()
        f.write_plan(self.b, self.ledger)
        self.plan, self.plan_sha = f.load_plan(self.b['plan']['episode']['smoke_dir'])
        self.t = 1_800_000_000.0
        self.procs, self.signals, self.overrides = [], [], {}

    def now(self):
        return self.t

    def sleep(self, x):
        self.t += x

    def killpg(self, pgid, sig):
        self.signals.append((pgid, sig))
        for p in self.procs:
            if p.pid == pgid:
                p.sigint = True

    def popen(self, argv, cwd=None, env=None, stdout=None, stderr=None, start_new_session=False):
        assert start_new_session
        return FakeProc(self, argv, stdout)

    def wjson(self, path, obj):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w') as fh:
            json.dump(obj, fh)

    def stage_files(self, stage, episode=False):
        p, e = self.plan, self.plan['episode']
        self.wjson(os.path.join(stage, 'state', 'RESULT.json'), {'result': 'COMPLETE', 'guard': {'outcome': 'EXPERIMENT_EXITED', 'cleanup_verified': True},
                                                                 'namespace_present_after': False, 'aborted': False})
        self.wjson(os.path.join(stage, 'state', 'PIDS.json'), {'runner': 1, 'guard': 0})
        self.wjson(os.path.join(stage, 'state', 'GUARD-RESULT.json'), {'outcome': 'EXPERIMENT_EXITED', 'cleanup_verified': True})
        with open(os.path.join(stage, 'state', 'GUARD-LEDGER.jsonl'), 'w') as fh:
            fh.write(json.dumps({'stage': 'TICK'}) + '\n' + json.dumps({'stage': 'GUARD_FINISHED'}) + '\n')
        if not episode:
            self.wjson(os.path.join(stage, 'receipts', 'F-BAD-DEPLOY.json'), {
                'result': 'QUALIFIED', 'actuator_id': 'F-BAD-DEPLOY', 'target_ref': 'target/' + e['gate_a_episode_id'], 'provider_kind': 'kubernetes',
                'qualification_episode_id': 'gatea-x', 'params': [{'name': 'bad_variant', 'value': 1}, {'name': 'restore_on_recover', 'value': 1}],
                'binding': {'build': {'executable_sha256': p['binaries']['arena-gate']['sha256'], 'vcs_revision': REV, 'vcs_modified': False},
                            'environment': {'kube_context': f.KUBE_CONTEXT, 'cluster_uid': p['cluster']['cluster_uid']}}})
            return
        man = {'decision': {'recovery_class': 'RECOVERED'}, 'phases': {'faults': [{'recovery': {'criterion': 'RECOVERED'}}]}}
        if self.overrides.get('executor_remediation'):
            man['remediation'] = {'factory_auto_remediation': True, 'faults': [{
                'fault_id': 'F-BAD-DEPLOY', 'decision': {'action': 'rollout_undo', 'execute': True}, 'outcome': 'SUCCEEDED',
                'record': {'rc': 0, 'namespace': e['namespace'], 'target': p['target']['service']}}]}
        self.wjson(f.manifest_path(p), man)
        self.wjson(os.path.join(stage, 'run', 'journal', e['episode_id'], 'F-BAD-DEPLOY.json'), {'state': 'RECOVERY_VERIFIED', 'recovery': 'RECOVERED'})
        world = base64.b64encode(json.dumps({'queues': [{'name': 'q'}]}).encode()).decode()
        self.wjson(os.path.join(stage, 'run', 'world-artifacts', 'worlds', 'materialized-x.json'), {'WorldFiles': {'world.json': world}})

    def behave(self, proc):
        a, e = proc.argv, self.plan['episode']
        key = None
        if len(a) > 2 and a[-2].endswith('/gate-a/config/RUNNER.json'):
            key = 'gate-a.runner'
        elif len(a) > 2 and a[-2].endswith('/S000001/config/RUNNER.json'):
            key = 'episode.runner'
        if key == 'gate-a.runner':
            self.stage_files(e['gate_a_dir'])
        elif key == 'episode.runner':
            self.stage_files(e['stage_dir'], episode=True)
        elif a[0].endswith('/stage-seal'):
            d = a[1]
            with open(os.path.join(d, 'SHA256SUMS'), 'w') as fh:
                fh.write('x  y\n')
            with open(d + '.SEAL.sha256', 'w') as fh:
                fh.write(f.sha_file(os.path.join(d, 'SHA256SUMS')) + '\n')
        elif a[0].endswith('/quiescence-eval'):
            proc.stdout.write(json.dumps({'outcome': 'PASS'}).encode())
            self.q01_argv = a
        elif hasattr(proc.stdout, 'write') and proc.stdout.mode.startswith('x'):
            proc.stdout.write(b'{}')
        hook = self.overrides.get(key) if key else None
        if hook:
            hook(proc)

    def run_cmd(self, argv, timeout=60):
        if 'namespaces' in argv:
            return 0, self.overrides.get('namespaces', 'default kube-system'), ''
        if 'pv' in argv:
            return 0, json.dumps({'items': self.overrides.get('pvs', [])}), ''
        return 1, '', 'unexpected'

    def live(self):
        return f.LiveRun(self.plan, self.plan_sha, popen=self.popen, run_cmd=self.run_cmd, now=self.now,
                         sleep=self.sleep, killpg=self.killpg, alive=lambda pid: False, preflight=lambda plan, **kw: [('X', True, '')],
                         procs=lambda: [], ledger=self.ledger)

    def events(self):
        path = os.path.join(self.plan['episode']['smoke_dir'], 'SMOKE-LEDGER.jsonl')
        ok, n = f.verify_smoke_ledger(path)
        self.assertTrue(ok, 'smoke ledger chain broken at %d' % n)
        return read_jsonl(path)

    def test_complete_run(self):
        with mock.patch.object(f, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'COMPLETE', rec['reasons'])
        imp.assert_called_once()
        ev = self.events()
        names = [(x['event'], x['step']) for x in ev]
        self.assertIn(('GATE_A_VERDICT', 'gate-a.verdict'), names)
        self.assertIn(('SEED_CONSUMED', 'seed.consume'), names)
        self.assertEqual(self.ledger.states()[self.plan['seed']]['state'], 'CONSUMED')
        gap = [x for x in ev if x['event'] == 'GAP_ELAPSED'][0]['data']['elapsed_s']
        self.assertGreaterEqual(gap, f.GATE_A_GAP_S)
        self.assertIn(self.plan['q01_tolerances']['path'], self.q01_argv)
        self.assertIn('-queues-declared', self.q01_argv)
        starts = [x for x in ev if x['event'] == 'START']
        self.assertTrue(starts and all('env_keys' in x['data'] and 'argv' in x['data'] for x in starts))
        self.assertTrue(all(x['data'].get('rc') is not None for x in ev if x['event'] == 'END'))
        self.assertEqual(self.signals, [])
        self.assertTrue(os.path.isfile(os.path.join(self.plan['episode']['evaluator_private'], 'external-dq', 'STAGE-SEAL.sha256')))
        er = f.load(os.path.join(self.plan['episode']['stage_dir'], 'config', 'RUNNER.json'))
        self.assertEqual(er['experiment_env'][f.REMEDIATION_ENV], '')
        self.assertEqual(f.load(os.path.join(self.plan['episode']['smoke_dir'], 'SMOKE-RESULT.json'))['outcome'], 'COMPLETE')
        self.assertFalse(os.path.exists(f.V2_STOP))

    def test_stop_mid_step_sends_one_sigint_and_skips_the_rest(self):
        def hook(proc):
            proc.life = None

            def on_poll(p):
                if p.polls == 3:
                    with open(f.V2_STOP, 'w') as fh:
                        fh.write('{}')
            proc.on_poll = on_poll
        self.overrides['gate-a.runner'] = hook
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(len(self.signals), 1)
        self.assertEqual(self.signals[0][1], signal.SIGINT)
        ev = self.events()
        self.assertTrue(any(x['event'] == 'SIGINT' and 'STOP' in x['data']['reason'] for x in ev))
        skipped = {x['step'] for x in ev if x['event'] == 'SKIPPED'}
        self.assertTrue({'episode.runner', 'seed.consume', 'gap'} <= skipped)
        self.assertTrue(any(x['event'] == 'CLEANUP_VERIFICATION' for x in ev))
        self.assertEqual(self.ledger.states()[self.plan['seed']]['state'], 'CLAIMED')  # never consumed without an E2

    def test_stop_during_the_gap(self):
        orig = self.sleep

        def sleep(x):
            orig(x)
            if os.path.exists(os.path.join(self.plan['episode']['stage_dir'], 'credentials', 'F-BAD-DEPLOY.json')) and not os.path.exists(f.V2_STOP):
                with open(f.V2_STOP, 'w') as fh:
                    fh.write('{}')
        self.sleep = sleep
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('STOP' in r for r in rec['reasons']))
        self.assertFalse(any('S000001/config/RUNNER.json' in ' '.join(p.argv) for p in self.procs))

    def test_dispositions(self):
        d = f.disposition_of
        self.assertEqual(d([]), 'PASS')
        self.assertEqual(d(['preflight-1: BALLOON']), 'INADMISSIBLE')
        self.assertEqual(d(['episode.runner: STOP V2 STOP']), 'INTERRUPTED')
        self.assertEqual(d(['gate-a.verdict: NOT QUALIFIED']), 'GATE_A_NOT_QUALIFIED')
        self.assertEqual(d(['q01: Q01 REJECT']), 'REJECT')
        self.assertEqual(d(['q01: REJECT', 'cleanup: namespace left']), 'INVALID')

    def test_v1_lock_holder_or_stop_removal_stops(self):
        sw = f.StopWatch()
        self.assertIsNone(sw.reason())
        f.StopWatch.lock_holders = staticmethod(lambda path: [4242])
        self.assertIn('single-writer', sw.reason())
        f.StopWatch.lock_holders = staticmethod(lambda path: [])
        sw.base = dict(sw.base, **{'/nonexistent/STOP-was-present': (1, 0, 1)})
        self.assertIn('disappeared', sw.reason())

    def test_new_v1_stop_stops_but_a_preexisting_one_does_not(self):
        with open(f.V1_STOP_PATHS[0], 'w') as fh:
            fh.write('frozen')
        with mock.patch.object(f, 'import_smoke', return_value='x'):
            self.assertEqual(self.live().execute()['outcome'], 'COMPLETE')
        w = f.StopWatch()
        self.assertIsNone(w.reason())
        os.makedirs(os.path.join(self.v1stops, 'lr-x', 'control'))
        with open(os.path.join(self.v1stops, 'lr-x', 'control', 'STOP'), 'w') as fh:
            fh.write('{}')
        self.assertIn('V1 STOP', w.reason())

    def test_timeout_sends_one_sigint(self):
        self.overrides['episode.runner'] = lambda proc: setattr(proc, 'life', None)
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(len(self.signals), 1)
        ev = self.events()
        sig = [x for x in ev if x['event'] == 'SIGINT'][0]
        self.assertEqual(sig['step'], 'episode.runner')
        self.assertIn('TIMEOUT', sig['data']['reason'])
        end = [x for x in ev if x['event'] == 'END' and x['step'] == 'episode.runner'][0]
        self.assertGreater(end['data']['seconds'], f.STEP_TIMEOUT_S['episode'])
        self.assertIn('dq', {x['step'] for x in ev if x['event'] == 'SKIPPED'})
        self.assertTrue(any(x['event'] == 'CLEANUP_VERIFICATION' for x in ev))

    def test_teardown_bound_exceeded_is_recorded_never_sigkilled(self):
        def hook(proc):
            proc.life, proc.ignore_sigint = None, True
        self.overrides['gate-a.runner'] = hook
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual([s for _, s in self.signals], [signal.SIGINT])
        ev = self.events()
        tb = [x for x in ev if x['event'] == 'TEARDOWN_BOUND_EXCEEDED']
        self.assertEqual(len(tb), 1)
        self.assertGreaterEqual(tb[0]['data']['waited_s'], f.RUNNER_TEARDOWN_S)

    def test_failed_result_check_fails_the_smoke_keeps_evidence_no_import(self):
        # An episode in which an executor remediated is not this smoke: the Python connector is the only executor.
        self.overrides['executor_remediation'] = True
        with mock.patch.object(f, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('executor remediation' in r for r in rec['reasons']))
        imp.assert_not_called()
        ev = self.events()
        ran = {x['step'] for x in ev if x['event'] == 'STEP'}
        self.assertTrue({'episode.seal', 'dq', 'q01', 'cleanup'} <= ran)
        self.assertIn('import', {x['step'] for x in ev if x['event'] == 'SKIPPED'})

    def test_cleanup_failure_fails_the_smoke(self):
        self.overrides['namespaces'] = 'default arena-ep-0000'
        self.overrides['pvs'] = [{'metadata': {'name': 'pv1'}, 'spec': {'claimRef': {'namespace': 'arena-ep-0000'}}}]
        with mock.patch.object(f, 'import_smoke', return_value='x'):
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('namespaces left' in r for r in rec['reasons']))
        self.assertTrue(any('persistent volumes' in r for r in rec['reasons']))

    def test_lock_held_refuses_before_anything(self):
        import signal
        handlers = {s: signal.getsignal(s) for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)}
        fd = os.open(f.V2_LOCK, os.O_RDWR | os.O_CREAT)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            with self.assertRaises(f.Refused):
                self.live().execute()
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)
        self.assertFalse(os.path.exists(os.path.join(self.plan['episode']['smoke_dir'], 'SMOKE-LEDGER.jsonl')))
        self.assertEqual(self.procs, [])
        self.assertEqual({s: signal.getsignal(s) for s in handlers}, handlers, 'the refusal leaves no signal handler of the driver')

    def test_never_retried(self):
        self.overrides['gate-a.runner'] = lambda proc: setattr(proc, 'rc', 1)
        self.assertEqual(self.live().execute()['outcome'], 'FAILED')
        n = len(self.procs)
        with self.assertRaises(f.Refused):
            self.live().execute()
        self.assertEqual(len(self.procs), n)

    def test_q01_record_swap_refuses(self):
        other = os.path.join(self.v2, 'other-tolerances.json')
        with open(other, 'w') as fh:
            fh.write('{}')
        self.plan['q01_tolerances'] = dict(self.plan['q01_tolerances'], path=other)
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('Q01 record' in r for r in rec['reasons']))
        self.assertEqual(self.procs, [])

    def test_missing_q01_record_fails_closed_before_any_step(self):
        # The historical failure mode on a host without the V1 root: the tools step fails closed, nothing is launched,
        # no signal is sent and the seed is not consumed.
        self.plan['q01_tolerances'] = dict(self.plan['q01_tolerances'], path=os.path.join(self.v2, 'absent', 'Q01.json'))
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any(r.startswith('tools:') for r in rec['reasons']), rec['reasons'])
        self.assertEqual((self.procs, self.signals), ([], []))
        self.assertNotEqual(self.ledger.states().get(self.plan['seed'], {}).get('state'), 'CONSUMED')

    def test_tool_changed_after_plan_refuses(self):
        with open(self.plan['binaries']['arena-gate']['path'], 'ab') as fh:
            fh.write(b'tampered')
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(self.procs, [])

    def test_gap_bound(self):
        r = self.live()
        r.L = mock.Mock()
        r.stops = mock.Mock(reason=lambda: None)
        r.ctx['gate_a_verdict_at'] = self.t - f.GATE_A_GAP_MAX_S - 1
        with self.assertRaises(f.StepFailed):
            r.h_gap('gap')
        r.ctx['gate_a_verdict_at'] = self.t
        r.h_gap('gap')
        self.assertGreaterEqual(self.t - r.ctx['gate_a_verdict_at'], f.GATE_A_GAP_S)


class TestGateAndCli(Env):
    def test_live_gate_reads_no_approval_record(self):
        p = self.build()['plan']
        sha = 'ab' * 32
        # Rule 4: no authorization file and no named operator. The gate: a written plan, no blockers, the tools as planned and a
        # passing preflight (which compares the observed cluster uid with the plan's owned cluster).
        self.assertFalse(hasattr(f, 'verify_authorization') or hasattr(f, 'AUTH_SCHEMA'))
        args = mock.Mock(plan=os.path.join(self.v2, 'plan'))
        ok, bad = (lambda plan: [('X', True, '')]), (lambda plan: [('X', False, 'no')])
        with mock.patch.object(f, 'verify_tools', return_value=[]):
            with self.assertRaises(f.Refused):
                f.live_gate(args, p, sha, preflight=bad)
            self.assertIsNone(f.live_gate(args, p, sha, preflight=ok))
            with self.assertRaisesRegex(f.Refused, 'written plan'):
                f.live_gate(mock.Mock(plan=None), p, sha, preflight=ok)
            with self.assertRaisesRegex(f.Refused, 'blockers'):
                f.live_gate(args, dict(p, blockers=['b']), sha, preflight=ok)
        go = f.gate_a_go(p, 'cd' * 32)
        self.assertEqual(go['config_sha256'], 'cd' * 32)
        for k in ('operator', 'authorization_sha256'):
            self.assertNotIn(k, go)
        with self.assertRaises(TypeError):
            f.gate_a_go(p, sha, 'P Operator', 'cd' * 32)   # no operator or authorization argument

    def test_preflight_memory_balloon_and_own_lock(self):
        p = self.build()['plan']

        def run_cmd(argv, timeout=60):
            return 1, '', 'offline'
        res = {n: ok for n, ok, _ in f.preflight_checks(p, run_cmd=run_cmd, proc_locks=lambda path: [], procs=lambda: [],
                                                         meminfo='MemAvailable: %d kB\nBalloon: 0 kB\n' % (51 * 2 ** 20))}
        self.assertTrue(res['BALLOON == 0'])
        self.assertTrue(res['MEM_AVAILABLE >= 50 GiB'])
        self.assertTrue(res['SEED DOMAIN ADOPTED'])
        self.assertTrue(res['Q01 RECORD PIN (C12 v2)'])
        self.assertFalse(res['NODES_READY == 3'])  # kubectl offline in this fake: fails closed
        self.assertIn('NO_GIT_LOCK_IN_PROTECTED_REPOS', res)
        self.assertTrue(res['PLAN TOOL factory-target (plan == release == file)'])
        res = {n: ok for n, ok, _ in f.preflight_checks(p, run_cmd=run_cmd, proc_locks=lambda path: [os.getpid()], procs=lambda: [],
                                                         own_pids=(os.getpid(),), meminfo='MemAvailable: %d kB\nBalloon: 12 kB\n' % (40 * 2 ** 20))}
        self.assertFalse(res['BALLOON == 0'])
        self.assertFalse(res['MEM_AVAILABLE >= 50 GiB'])
        self.assertTrue(res['V2_WRITER_LOCK_FREE'])  # the executor's own lock
        self.assertFalse(res['V1_WRITER_LOCK_NOT_HELD'])
        with self.assertRaises(f.Refused):
            f.preflight_checks(p, mem_floor_gib=30)

    def test_stop_and_import_lock(self):
        out = io.StringIO()
        f.stop(mock.Mock(dry_run=True, reason='t'), out)
        self.assertFalse(os.path.exists(f.V2_STOP))
        f.stop(mock.Mock(dry_run=False, reason='t'), out)
        self.assertEqual(f.load(f.V2_STOP)['reason'], 't')
        self.assertIn('polls', out.getvalue())
        p = self.build()['plan']
        fd = os.open(f.V2_LOCK, os.O_RDWR | os.O_CREAT)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            with self.assertRaises(f.Refused):
                f.import_smoke(p, self.v2)
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)

    def test_cli_refusals(self):
        out = io.StringIO()
        self.assertEqual(f.main(['plan', '--plan', '/x'], out), 3)
        self.assertEqual(f.main(['preflight', '--plan', '/nonexistent', '--mem-floor-gib', '10'], out), 3)
        self.assertIn('upward only', out.getvalue())


if __name__ == '__main__':
    unittest.main()
