"""FACTORY execution preflight and evidence roots (offline, SYNTHETIC release/policy/environment; no cluster, no fault).

The four prerequisites that failed the first live F01 attempts (2026-11-11), after the GO, must now be caught before it:
  1 conflicting MinIO image selectors        3 runner process-scan collision (including monitors)
  2 no Docker / image provenance access      4 missing executor evidence roots
and fe.run (direct episodes and campaign episodes) must refuse, with no runner GO and nothing started, unless every
preflight check is VERIFIED. The preflight itself is read-only.
"""
import json
import os
import shutil
import subprocess
import sys
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import common, factory_episode as fe, family_inputs as fi, preflight as pf  # noqa: E402
import test_v2_campaign as tc  # noqa: E402
import test_v2_runner_go as rg  # noqa: E402

REV = 'c' * 40
SCAN = 'arena-gate|arena-factory-production|arena-ctl'


class PFFixture(rg.GoFixture):
    def setUp(self):
        super().setUp()
        self.rd = self.plan['run_dir']
        self.rc = common.read_json(os.path.join(self.rd, 'config', 'RUNNER.json'))

    def rc_with(self, **kw):
        rc = json.loads(json.dumps(self.rc))
        env = kw.pop('env', None)
        if env:
            rc['experiment_env'].update(env)
        rc.update(kw)
        return rc


# ---------------------------------------------------------------- 4. evidence roots
class EvidenceRoots(PFFixture):
    def test_prepare_declares_exactly_the_executor_roots_from_the_runtime_state_dir(self):
        want = [os.path.join(self.rd, 'state', 'run', r) for r in ('world-artifacts', 'telemetry', 'logs', 'proof')]
        self.assertEqual(self.rc['make_dirs'], want)
        self.assertEqual(fe.evidence_root_dirs(self.rd), want)
        env = self.rc['experiment_env']
        self.assertEqual([env[k] for k in fe.EVIDENCE_ROOT_KEYS], want, 'exactly the rendered executor env roots')
        self.assertTrue(all(not os.path.lexists(d) for d in want), 'created by the runner, not by prepare')
        self.assertEqual(pf.check_evidence_roots(self.rc, self.rd, want)['status'], pf.VERIFIED)
        self.assertEqual(common.sha256_file(os.path.join(self.rd, 'config', 'RUNNER.json')), self.plan['runner_config_sha256'])

    def test_missing_conflicting_or_unsafe_roots_refuse(self):
        want = fe.evidence_root_dirs(self.rd)
        cases = {'missing (attempt 4)': self.rc_with(make_dirs=[]),
                 'partial': self.rc_with(make_dirs=want[:2]),
                 'outside the state dir': self.rc_with(make_dirs=want[:3] + ['/tmp/proof']),
                 'not normalised': self.rc_with(make_dirs=want[:3] + [want[3] + '/../proof']),
                 'env disagrees': self.rc_with(env={'ARENA_EPISODE_PROOF_ROOT': '/elsewhere/proof'})}
        for name, rc in cases.items():
            with self.subTest(name):
                self.assertEqual(pf.check_evidence_roots(rc, self.rd, want)['status'], pf.REFUSED)
        os.makedirs(want[1])
        self.assertIn('already exists', pf.check_evidence_roots(self.rc, self.rd, want)['detail'])
        shutil.rmtree(os.path.join(self.rd, 'state', 'run'))
        os.symlink(self.root, os.path.join(self.rd, 'state', 'run'))
        self.assertIn('symlink', pf.check_evidence_roots(self.rc, self.rd, want)['detail'])
        os.unlink(os.path.join(self.rd, 'state', 'run'))
        os.chmod(os.path.join(self.rd, 'state'), 0o755)
        self.assertIn('0700', pf.check_evidence_roots(self.rc, self.rd, want)['detail'])


# ---------------------------------------------------------------- 1. MinIO selectors + executor static admission
class MinIOAndExecutorStatic(PFFixture):
    def test_minio_selector_mirror(self):
        d = fi.DIAGNOSTIC_MINIO_IMAGE
        self.assertEqual(pf.check_minio_env(self.rc, d)['status'], pf.VERIFIED, 'the prepared FACTORY env')
        for name, env in (('both set (attempt 1)', {'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2'}),
                          ('unknown contract', {'ARENA_MINIO_IMAGE_CONTRACT': 'v9', 'ARENA_DIAGNOSTIC_MINIO_IMAGE': ''}),
                          ('unpinned diagnostic', {'ARENA_DIAGNOSTIC_MINIO_IMAGE': 'minio:latest'})):
            with self.subTest(name):
                self.assertEqual(pf.check_minio_env(self.rc_with(env=env), d)['status'], pf.REFUSED)

    def static(self, rc, out=None, code=0, err=''):
        seen = {}

        def sh(argv, env=None, timeout=None):
            seen['argv'], seen['env'] = argv, env
            return code, json.dumps(out) if out is not None else '', err
        auth = os.path.join(self.root, 'authority.json')
        open(auth, 'w').close()
        return pf.check_executor_static(rc, self.rd, fr_ep(self), 'b' * 64, authority=auth, sh=sh), seen

    def test_executor_static_admission_runs_the_staged_release_judge_in_the_exact_env(self):
        good = {'verdict': 'ELIGIBLE', 'world_bundle_sha256': 'b' * 64, 'materialized_bundle_sha256': 'e' * 64}
        r, seen = self.static(self.rc, good)
        self.assertEqual(r['status'], pf.VERIFIED, r)
        self.assertEqual(seen['argv'][0], os.path.join(self.rd, 'bin', 'factory-target'), 'the staged release binary')
        for k, v in self.rc['experiment_env'].items():
            self.assertEqual(seen['env'][k], v, 'the executor process env: %s' % k)
        refused = {'verdict': 'DEPLOY_STATIC_ADMISSION_REFUSED', 'detail': 'resolve deployment profile for generated world: '
                   'ARENA_MINIO_IMAGE_CONTRACT and ARENA_DIAGNOSTIC_MINIO_IMAGE are both set'}
        self.assertEqual(self.static(self.rc, refused)[0]['status'], pf.REFUSED)
        self.assertEqual(self.static(self.rc, dict(good, world_bundle_sha256='0' * 64))[0]['status'], pf.REFUSED)
        self.assertEqual(self.static(self.rc, {'verdict': 'PROFILE_INELIGIBLE'})[0]['status'], pf.NOT_VERIFIED)
        self.assertEqual(self.static(self.rc, None, code=1, err='boom')[0]['status'], pf.NOT_VERIFIED)


def fr_ep(fx):
    return fx.plan['expected_episode']['episode_id']


# ---------------------------------------------------------------- 2. execution identity
class ExecutionIdentity(PFFixture):
    def fake(self, image=None, inspect_err=None, kind_ok=True, node_images=None, uid=None):
        ref, dig = self.rc['image_reference'], self.rc['image_digest']
        doc = image if image is not None else {'Id': dig, 'RepoDigests': [ref],
                                               'Config': {'Labels': {'org.opencontainers.image.revision': REV,
                                                                     'org.opencontainers.image.source': pf.OCI_SOURCE}}}
        imgs = node_images if node_images is not None else {'n1': [ref], 'n2': [ref]}

        def sh(argv, env=None, timeout=None):
            if argv[:3] == ['docker', 'image', 'inspect']:
                return (1, '', inspect_err) if inspect_err else (0, json.dumps([doc]), '')
            if argv[:3] == ['kind', 'get', 'kubeconfig']:
                return (0, 'apiVersion: v1', '') if kind_ok else (1, '', 'permission denied')
            if argv[:3] == ['kind', 'get', 'nodes']:
                return 0, '\n'.join(imgs), ''
            if argv[:2] == ['docker', 'exec']:
                return 0, '\n'.join(imgs.get(argv[2], [])), ''
            if 'kube-system' in argv:
                return 0, uid or self.e['cluster']['uid'], ''
            raise AssertionError(argv)
        return sh

    def run_checks(self, **kw):
        with mock.patch.object(pf, 'executable_revision', return_value=(kw.pop('rev', REV), kw.pop('modified', 'false'))):
            rc = self.rc_with(kube_context='kind-lab', image_reference=self.rc['image_reference'])
            return {c['id']: c for c in pf.check_execution_identity(rc, self.rd, self.e, sh=self.fake(**kw))}

    def test_verified_identity(self):
        st = {k: v['status'] for k, v in self.run_checks().items()}
        self.assertEqual(st, {'docker_image_provenance': pf.VERIFIED, 'kind_access': pf.VERIFIED, 'cluster_identity': pf.VERIFIED})

    def test_attempt_2_no_docker_access_and_provenance_mismatches_refuse(self):
        r = self.run_checks(inspect_err='permission denied while trying to connect to the docker API')
        self.assertEqual(r['docker_image_provenance']['status'], pf.REFUSED)
        self.assertIn('no Docker access', r['docker_image_provenance']['detail'])
        ref = self.rc['image_reference']
        for name, kw, rx in (('revision', {'rev': 'd' * 40}, 'OCI revision'), ('modified build', {'modified': 'true'}, 'modified'),
                             ('no repo digest', {'image': {'Id': self.rc['image_digest'], 'RepoDigests': [], 'Config': {'Labels': {
                                 'org.opencontainers.image.revision': REV, 'org.opencontainers.image.source': pf.OCI_SOURCE}}}}, 'RepoDigests'),
                             ('foreign source', {'image': {'Id': self.rc['image_digest'], 'RepoDigests': [ref], 'Config': {'Labels': {
                                 'org.opencontainers.image.revision': REV, 'org.opencontainers.image.source': 'https://x'}}}}, 'source')):
            with self.subTest(name):
                c = self.run_checks(**kw)['docker_image_provenance']
                self.assertEqual(c['status'], pf.REFUSED)
                self.assertIn(rx, c['detail'])
        self.assertEqual(self.run_checks(kind_ok=False)['kind_access']['status'], pf.REFUSED)
        self.assertEqual(self.run_checks(node_images={'n1': [ref], 'n2': []})['kind_access']['status'], pf.REFUSED)
        self.assertEqual(self.run_checks(uid='uid-other')['cluster_identity']['status'], pf.REFUSED)

    def test_executable_revision_reads_go_build_info(self):
        p = os.path.join(self.root, 'exe')
        with open(p, 'wb') as f:
            f.write(b'\x00junk\tbuild\tvcs.revision=' + REV.encode() + b'\n\tbuild\tvcs.modified=false\n\x00')
        self.assertEqual(pf.executable_revision(p), (REV, 'false'))


# ---------------------------------------------------------------- 3. process scan
class ProcessScan(PFFixture):
    def test_pattern_is_read_from_the_staged_release_runner(self):
        self.assertEqual(pf.runner_scan_pattern(self.rd), SCAN)

    def test_attempt_3_monitor_collision_is_refused_with_a_real_process(self):
        # a harmless process whose command line names a scanned executable, like the attempt-3 monitor's grep text
        p = subprocess.Popen(['bash', '-c', 'exec -a "monitor grep arena-gate: log" sleep 30'])
        try:
            deadline = time.time() + 5
            r = pf.check_process_scan(self.rd)
            while r['status'] != pf.REFUSED and time.time() < deadline:
                time.sleep(0.1)
                r = pf.check_process_scan(self.rd)
            self.assertEqual(r['status'], pf.REFUSED, r)
            self.assertTrue(any(str(p.pid) in x for x in r['evidence']['processes']))
        finally:
            p.kill()
            p.wait()
        self.assertEqual(pf.check_process_scan(self.rd, sh=lambda a, **k: (1, '', ''))['status'], pf.VERIFIED)
        self.assertEqual(pf.check_process_scan(self.rd, sh=lambda a, **k: (2, '', 'bad'))['status'], pf.NOT_VERIFIED)


# ---------------------------------------------------------------- whole preflight and the shared run path
class WholePreflightAndRun(PFFixture):
    def fake_sh(self, docker_denied=False):
        ref, dig = self.rc['image_reference'], self.rc['image_digest']

        def sh(argv, env=None, timeout=None):
            if argv[0].endswith('factory-target'):
                return 0, json.dumps({'verdict': 'ELIGIBLE', 'world_bundle_sha256': fr.WORLD, 'materialized_bundle_sha256': 'e' * 64}), ''
            if argv[:3] == ['docker', 'image', 'inspect']:
                if docker_denied:
                    return 1, '', 'permission denied'
                return 0, json.dumps([{'Id': dig, 'RepoDigests': [ref], 'Config': {'Labels': {
                    'org.opencontainers.image.revision': REV, 'org.opencontainers.image.source': pf.OCI_SOURCE}}}]), ''
            if argv[:2] == ['pgrep', '-af']:
                return 1, '', ''
            if 'kube-system' in argv:
                return 0, self.e['cluster']['uid'], ''
            if argv[-3:] == ['nodes', '-o', 'json']:
                n = self.rc['preflight']['nodes']
                return 0, json.dumps({'items': [{'metadata': {'name': 'n%d' % i}, 'status': {'conditions': [{'type': 'Ready', 'status': 'True'}]}}
                                                for i in range(n)]}), ''
            if argv[-3:] == ['namespaces', '-o', 'json']:
                return 0, json.dumps({'items': [{'metadata': {'name': x}} for x in self.rc['system_namespaces']]}), ''
            raise AssertionError(argv)
        return sh

    def kube(self):
        imgs = fe.required_node_images(self.plan)
        return fr.L_PreLiveHardening.Kube([fr.L_PreLiveHardening.node('n%d' % i, imgs) for i in range(self.rc['preflight']['nodes'])])

    def preflight(self, **kw):
        auth = os.path.join(self.root, 'authority.json')
        open(auth, 'w').close()
        with mock.patch.object(pf, 'executable_revision', return_value=(REV, 'false')), \
                mock.patch.object(pf, 'resources_mem_available_gib', return_value=1e6), \
                mock.patch.object(pf.os, 'statvfs', return_value=os.statvfs_result((4096, 4096, 10 ** 9, 10 ** 9, 10 ** 9, 0, 0, 0, 0, 255))):
            from v2 import host_capacity as hc
            if not hc.load_calibration(self.store):
                hc.record_calibration(self.store, {'episode_id': 'ep-synthetic', 'services': 10, 'per_service_peak_gib': 0.15,
                                                   'excursions': [{'size_gib': 5.0}]})
            synthetic_host = {'mem_total_gib': 64.0, 'mem_available_gib': 60.0, 'balloon_present': True, 'balloon_now_gib': 0.0,
                              'balloon_deflate_on_oom': True, 'cpus': 8, 'disk_free_gib': 500.0, 'at': 'x'}
            return pf.run_preflight(self.pp, self.release, self.policy, self.e, self.store, authority=auth,
                                    sh=self.fake_sh(**kw), kubectl=self.kube(), host=synthetic_host)

    def test_all_verified_and_read_only(self):
        before = sorted(os.listdir(self.rd))
        rec = self.preflight()
        self.assertEqual(rec['verdict'], pf.VERIFIED, [c for c in rec['checks'] if c['status'] != pf.VERIFIED])
        ids = {c['id'] for c in rec['checks']}
        for want in ('boundary', 'stop_latches', 'writer_lock', 'plan_unused', 'minio_env', 'executor_static_admission',
                     'docker_image_provenance', 'kind_access', 'cluster_identity', 'node_images', 'nodes_ready', 'namespaces',
                     'resource_floors', 'host_capacity', 'evidence_roots', 'process_scan'):
            self.assertIn(want, ids)
        self.assertEqual(sorted(os.listdir(self.rd)), before, 'the preflight writes nothing into the run dir')
        self.assertFalse(os.path.lexists(self.go))

    def test_stop_writer_and_used_plan_refuse(self):
        open(os.path.join(self.store, 'STOP'), 'w').close()
        self.assertEqual(self.preflight()['verdict'], pf.REFUSED)
        os.unlink(os.path.join(self.store, 'STOP'))
        import fcntl
        fd = os.open(os.path.join(self.store, 'WRITER.lock'), os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            c = {c['id']: c for c in self.preflight()['checks']}['writer_lock']
            self.assertEqual(c['status'], pf.REFUSED)
        finally:
            os.close(fd)
        os.makedirs(os.path.join(self.rd, 'state'), exist_ok=True)
        open(os.path.join(self.rd, 'state', 'RUNNER-LEDGER.jsonl'), 'w').close()
        self.assertEqual({c['id']: c for c in self.preflight()['checks']}['plan_unused']['status'], pf.REFUSED)

    def run_fe(self, verdict, basis=None):
        seen = {}

        class FakeRun:
            def __init__(s, *a, **k):
                seen['lifecycle'] = True

            def execute(s, env, adm):
                return {'outcome': 'COMPLETE'}
        fake_pf = lambda *a: {'verdict': verdict, 'checks': [{'id': 'docker_image_provenance', 'status': verdict,  # noqa: E731
                                                                'detail': 'synthetic'}]}
        with mock.patch.object(fe, 'node_image_problems', return_value=[]), \
                mock.patch.object(fe.arena_episode, 'GuardedArenaBackend', lambda *a, **k: object()), \
                mock.patch.object(fe.lifecycle, 'Run', FakeRun):
            orig = fe.admission.admit

            def admit(*a, **k):
                k.update(approved_root=self.root, store=self.root)
                return orig(*a, **k)
            with mock.patch.object(fe.admission, 'admit', admit):
                rec = fe.run(self.store, self.e, self.p, self.spec, self.authz(), self.release, self.policy, self.pp,
                             os.path.join(self.root, 'lc'), kubectl=object(), preflight_fn=fake_pf, go_basis=basis)
        return rec, seen

    def test_run_refuses_before_any_go_unless_every_check_is_verified(self):
        for verdict in (pf.REFUSED, pf.NOT_VERIFIED):
            with self.subTest(verdict):
                with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'execution preflight %s' % verdict):
                    self.run_fe(verdict)
                self.assertFalse(os.path.lexists(self.go), 'no runner GO')
        self.assertTrue(os.path.exists(os.path.join(self.rd, 'PREFLIGHT-1.json')), 'each refusal is recorded')
        rec, seen = self.run_fe(pf.VERIFIED)
        self.assertEqual(rec['outcome'], 'COMPLETE')
        self.assertTrue(os.path.exists(self.go) and seen['lifecycle'])

    def test_campaign_episodes_take_the_same_preflight_gate(self):
        basis = rg.CampaignBasis.approval(self)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'execution preflight REFUSED'):
            self.run_fe(pf.REFUSED, basis=basis)
        self.assertFalse(os.path.lexists(self.go))

    def test_cli_is_reachable_and_read_only(self):
        with mock.patch.object(pf, 'run_preflight', return_value={'verdict': pf.REFUSED, 'checks': []}) as m:
            rc = fe.main(['preflight', '--store', self.store, '--environment', self.env_path(), '--policy', self.policy_path(),
                          '--release-candidate', self.release['candidate_path'], '--release-approval', self.release['approval_rel'],
                          '--bin-dir', self.release['bin_dir'], '--plan', self.pp])
        self.assertEqual(rc, 3)
        self.assertTrue(m.called)

    def env_path(self):
        p = os.path.join(self.root, 'env-cli.json')
        if not os.path.exists(p):
            common.write_once(p, self.e, mode=0o644)
        return p

    def policy_path(self):
        p = os.path.join(self.root, 'policy-cli.json')
        if not os.path.exists(p):
            common.write_once(p, self.policy, mode=0o644)
        return p


class CampaignBlocksOnPreflight(tc.Fixture):
    def test_preflight_refusal_blocks_the_episode_and_the_campaign_continues_safely(self):
        self.write_plan([self.item('k1', 'F01'), self.item('k2', 'F03')])
        self.outcomes['k1'] = fe.FactoryEpisodeRefused('execution preflight REFUSED (no GO written, nothing started): process_scan')
        st = self.campaign().run()
        res = {e['key']: e['result'] for e in st['episodes']}
        self.assertEqual(res['k1'], 'BLOCKED')
        self.assertEqual(self.ran, ['k1', 'k2'], 'a refused-before-start episode is a clean failure, not an unsafe stop')
        self.assertEqual(st['status'], 'COMPLETE')


import test_v2_factory_route as fr  # noqa: E402  (after the classes: only module constants and helpers are used)

if __name__ == '__main__':
    unittest.main()
