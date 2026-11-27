"""P4 portability, adoption, topology and P3 corrections - OFFLINE ONLY.

Everything here is a deterministic local fixture:
- stores and policies are temporary directories, and the "human" GO and review are TEST-AUTHORED;
- hosts are simulated; executables, receipts, targets and executor records are SYNTHETIC;
- the real launch_v2.py runs once against fake arena-gate / d8lv3-tool scripts.
No cluster, Docker engine or fault is involved. Nothing here is host, release or live evidence.

  python3 -I -B ops/factory/v2/tests/test_v2_p4_portability.py
"""
import copy
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import (arena_episode as ae, common, discovery, doctor, family_inputs as fi, launch_prep as lp, release_proof as rp,  # noqa: E402
                safety_policy, store, topology)
import test_v2_core as core  # noqa: E402
import test_v2_p3_execution as p3  # noqa: E402

REPO = p3.REPO
GI = 1 << 30


def env_with_uid(uid, **kw):
    return discovery.build_environment(core.raw_env(**kw), 'ctx', experiment_namespace_regex=r'^arena-ep-',
                                       extra={'cluster_uid': uid, 'discovered_at': '2026-11-03T00:00:00Z'})


class StoreFixture(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='odys-p4-')
        self.root = os.path.join(self.tmp, 'store')
        store.init(self.root, 'operator (test fixture)')
        self.e = core.env()

    def tearDown(self):
        for d, _, fs in os.walk(self.tmp):
            os.chmod(d, 0o700)
            for f in fs:
                if not os.path.islink(os.path.join(d, f)):
                    os.chmod(os.path.join(d, f), 0o644)
        shutil.rmtree(self.tmp, ignore_errors=True)

    def put(self, rel, text, mode=0o444):
        p = os.path.join(self.root, rel)
        with open(p, 'w') as f:
            f.write(text)
        os.chmod(p, mode)
        return rel, common.sha256_file(p)

    def adopt(self, env=None, edit=None, go_mode=0o444, review_text=None):
        """The full proposal -> TEST-AUTHORED human GO -> adoption flow."""
        prop = store.propose_policy(self.root, env or self.e, {'mem_total_gib': 64, 'disk_total_gib': 200})
        rv, rvs = self.put('reports/REVIEW-policy.md', review_text or 'VERDICT: NO BLOCKER\ncandidate %s\n' % prop['candidate_sha256'])
        ev, evs = self.put('reports/healthy-envelope.json', '{"guard_breaches": 0}')
        go = common.read_json(prop['draft_go'])
        go.pop('_DRAFT_NOTICE')
        go.update(approved_by='operator (test fixture)', approved_at='2026-11-10T00:00:00Z', approver_is_human=True, channel='test')
        go['decisions'].update(decision='ADOPT_SAFETY_POLICY', review={'path': rv, 'sha256': rvs},
                               validation_evidence=[{'path': ev, 'sha256': evs}])
        if edit:
            edit(go)
        gp = os.path.join(self.root, 'approved', 'GO-ADOPT-test.json')
        with open(gp, 'w') as f:
            json.dump(go, f)
        os.chmod(gp, go_mode)
        return prop, 'approved/GO-ADOPT-test.json'


class StoreAndAdoptionTests(StoreFixture):
    def test_fresh_store_layout(self):
        self.assertEqual(store.problems(self.root), [])
        with self.assertRaises(store.StoreRefused):
            store.init(self.root, 'again')
        os.chmod(os.path.join(self.root, 'approved'), 0o777)
        self.assertTrue(any('group/other-writable' in w for w in store.problems(self.root)))
        os.chmod(os.path.join(self.root, 'approved'), 0o700)
        link = os.path.join(self.tmp, 'store-link')
        os.symlink(self.root, link)
        self.assertTrue(any('symlink' in w for w in store.problems(link)))

    def test_proposal_is_not_adoption(self):
        prop = store.propose_policy(self.root, self.e, {'mem_total_gib': 64})
        cand = common.read_json(prop['candidate'])
        self.assertEqual((cand['status'], cand['adoption']), ('CANDIDATE', None))
        self.assertTrue(rp._unfilled()(common.read_json(prop['draft_go'])), 'the draft GO carries placeholders only a human fills')
        self.assertTrue(safety_policy.live_admissible(cand, self.e, self.root))
        cap = common.read_json(prop['capacity_report'])
        self.assertEqual(cap['schema'], common.schema('capacity-report'))
        self.assertIn(cap['recommended'], cap['feasible'] or [None])

    def test_fresh_environment_adoption(self):
        prop, go = self.adopt()
        adopted, path = store.adopt_policy(self.root, prop['candidate'], go)
        self.assertEqual(adopted['status'], 'ADOPTED')
        self.assertEqual(safety_policy.live_admissible(adopted, self.e, self.root), [])
        rec = common.read_json(os.path.join(self.root, adopted['adoption']['record']))
        self.assertEqual(rec['go']['path'], go)
        self.assertEqual(rec['candidate']['sha256'], prop['candidate_sha256'])
        self.assertNotEqual(os.path.realpath(self.root), os.path.realpath(safety_policy.V2_ROOT), 'no ~/day9-ops dependency')

    def test_go_refusals(self):
        cases = {
            'writable GO': dict(go_mode=0o644),
            'placeholders': dict(edit=lambda g: g.update(approver_is_human='<OPERATOR: true>')),
            'other candidate': dict(edit=lambda g: g['decisions'].update(policy_candidate_sha256='0' * 64)),
            'wrong decision': dict(edit=lambda g: g['decisions'].update(decision='ADOPT_RELEASE')),
            'no evidence': dict(edit=lambda g: g['decisions'].update(validation_evidence=[])),
            'review without NO BLOCKER': dict(review_text='VERDICT: BLOCKER\n'),
            'foreign fingerprint': dict(edit=lambda g: g['decisions'].update(environment=dict(g['decisions']['environment'], cluster_uid='x'))),
            'caller boolean': dict(edit=lambda g: g.update(approver_is_human=False, safety_passed=True)),
        }
        for name, kw in cases.items():
            self.tearDown()
            self.setUp()
            prop, go = self.adopt(**kw)
            with self.assertRaises(store.StoreRefused, msg=name):
                store.adopt_policy(self.root, prop['candidate'], go)

    def test_foreign_stale_and_historical_policies_refused(self):
        prop, go = self.adopt()
        adopted, _ = store.adopt_policy(self.root, prop['candidate'], go)
        other = env_with_uid('uid-other')
        self.assertTrue(any('cluster_uid' in w for w in safety_policy.live_admissible(adopted, other, self.root)), 'wrong cluster UID')
        stale = copy.deepcopy(adopted)
        stale['limits']['guard']['ceilings']['ingress']['value'] = 2.5
        self.assertTrue(safety_policy.live_admissible(stale, self.e, self.root), 'a policy changed after adoption is refused')
        self.assertTrue(any('BY_REFERENCE' in w for w in safety_policy.live_admissible(
            safety_policy.current_environment_policy(), self.e, self.root)), 'the historical r3 approval is never reused')
        os.chmod(os.path.join(self.root, rec_path(adopted)), 0o644)
        self.assertTrue(safety_policy.live_admissible(adopted, self.e, self.root))

    def test_legacy_root_still_accepted_for_legacy_callers(self):
        d = tempfile.mkdtemp(dir=self.tmp)
        with mock.patch.object(safety_policy, 'V2_ROOT', d):
            why = safety_policy.live_admissible(safety_policy.candidate_policy(self.e, {'mem_total_gib': 8}), self.e, d)
        self.assertFalse(any('not a valid operator store' in w for w in why))

    def test_capacity_inadequate_resources(self):
        tiny = env_with_uid('uid-tiny', n_nodes=1)
        for n in tiny['nodes']:
            n['allocatable'].update(cpu=0.5, memory=0.5 * GI)
        cap = store.capacity_report(tiny)
        self.assertEqual(cap['feasible'], [])
        self.assertIsNone(cap['recommended'])
        self.assertIn('more CPU/memory', cap['advice'])
        self.assertTrue(all(r['shortfalls'] for r in cap['profiles']))


def rec_path(adopted):
    return adopted['adoption']['record']


class HostAndArchitectureTests(unittest.TestCase):
    def checks(self, system, machine='x86_64', proc=True):
        facts, out = doctor._host_checks('/tmp', lambda n: None, lambda a: (1, '', ''), {
            'system': lambda: system, 'machine': lambda: machine, 'cpu_count': lambda: 8, 'meminfo': '/proc/meminfo',
            'disk_usage': lambda p: shutil.disk_usage('/'), 'proc_ok': lambda: proc})
        return {c['id']: c for c in out}

    def test_linux_and_macos_execution_hosts(self):
        self.assertEqual(self.checks('Linux')['execution_host']['status'], 'PASS')
        mac = self.checks('Darwin', 'arm64', proc=False)['execution_host']
        self.assertEqual(mac['status'], 'FAIL')
        self.assertIn('Linux VM', mac['remedy'])
        self.assertEqual(self.checks('Linux', proc=False)['execution_host']['status'], 'FAIL')

    def test_release_and_image_architecture(self):
        d = tempfile.mkdtemp()
        try:
            cp = os.path.join(d, 'c.json')
            with open(cp, 'w') as f:
                json.dump({'toolchain': {'goos': 'linux', 'goarch': 'amd64'}}, f)
            self.assertEqual(doctor._release_platform_check(cp, 'Linux', 'amd64')['status'], 'PASS')
            self.assertEqual(doctor._release_platform_check(cp, 'Linux', 'arm64')['status'], 'FAIL')
            self.assertEqual(doctor._release_platform_check(cp, 'Darwin', 'amd64')['status'], 'FAIL')
        finally:
            shutil.rmtree(d)
        img = json.dumps([{'Id': 'sha256:a', 'Os': 'linux', 'Architecture': 'arm64'}])
        run = lambda a: (0, '{"ServerVersion":"x"}', '') if a[1] == 'info' else (0, img, '')   # noqa: E731
        c = doctor._image_checks(['busybox:1'], '/usr/bin/docker', 'PASS', run, 'amd64')[0]
        self.assertEqual(c['status'], 'FAIL')
        self.assertEqual(doctor._image_checks(['busybox:1'], '/usr/bin/docker', 'PASS', run, 'arm64')[0]['status'], 'PASS')

    def test_elf_and_goarch(self):
        self.assertEqual(rp.elf_goarch(p3.tlp.trp.synthetic_elf('x', 'arm64'))[0], 'arm64')
        self.assertEqual(rp.elf_goarch(p3.tlp.trp.synthetic_elf('x', 'amd64'))[0], 'amd64')
        self.assertIsNotNone(rp.elf_goarch(b'#!/bin/sh\n')[1])
        self.assertEqual((rp.host_goarch('x86_64'), rp.host_goarch('aarch64'), rp.host_goarch('arm64'), rp.host_goarch('ppc64le')),
                         ('amd64', 'arm64', 'arm64', None))


class BoundaryArchitectureTests(p3.P3Fixture):
    def test_wrong_architecture_fails_the_boundary(self):
        plan = self.prep()
        self.assertEqual(self.boundary(plan)['verdict'], 'VERIFIED')
        other = 'arm64' if rp.host_goarch() == 'amd64' else 'amd64'
        with mock.patch.object(rp, 'host_goarch', return_value=other):
            self.assertIn('platform', self.failed(self.boundary(plan)))

    def test_candidate_refuses_wrong_format(self):
        for v in ('a', 'b'):
            self.fx._put(os.path.join(self.fx.work, 'release-' + v), 'arena-gate', b'#!/bin/sh\necho not-elf\n')
        self.fx.write_summary(bins=dict(self.fx.bins, **{'arena-gate': hashlib.sha256(b'#!/bin/sh\necho not-elf\n').hexdigest()}))
        with self.assertRaises(rp.ProofRefused) as e:
            rp.candidate(self.fx.work, 'ODYS-V2-R2', 'release-engineer')
        self.assertIn('linux ELF', str(e.exception))


class TopologyTests(unittest.TestCase):
    def test_capabilities_come_from_worldgen(self):
        caps = topology.capabilities()
        r = caps['regimes']
        self.assertEqual(sorted(r), ['large_dense', 'large_sparse', 'medium_mixed', 'small_dense', 'small_sparse'])
        self.assertEqual(r['small_sparse']['connectivity'], ['connected'])
        self.assertEqual(r['small_dense']['connectivity'], ['connected', 'disconnected'])
        self.assertEqual(r['large_dense']['bounded_sync_depth'], 6)
        self.assertTrue(all(x['dependency_modes'] == ['mixed'] and x['async_ratio'] > 0 for x in r.values()))
        self.assertEqual(caps['regimes_sha256'], common.sha256_file(os.path.join(REPO, topology.REGIMES_GO)))

    def test_supported_and_unsupported_requests(self):
        caps = topology.capabilities()
        self.assertEqual(topology.select(caps, 'small_sparse', 'connected')['regime'], 'small_sparse')
        self.assertEqual(topology.select(caps, 'large_sparse', 'disconnected')['regime'], 'large_sparse')
        for args in (('medium_mixed', 'connected'), ('small_dense', 'connected'), ('small_dense', 'disconnected'),
                     ('small_sparse', 'any', 'sync_only'), ('large_dense', 'any', 'async_only'), ('huge_mesh',), ('small_sparse', 'ring')):
            with self.assertRaises(topology.TopologyRefused, msg=args):
                topology.select(caps, *args)

    def test_same_seed_same_world_identity(self):
        caps = topology.capabilities()
        rev = subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip()
        a = topology.world_identity(rev, 'small_sparse', 1901000123, caps['regimes_sha256'])
        b = topology.world_identity(rev, 'small_sparse', 1901000123, topology.capabilities(rev)['regimes_sha256'])
        self.assertEqual(a, b)
        self.assertNotEqual(a['identity_sha256'], topology.world_identity(rev, 'small_sparse', 1901000124, caps['regimes_sha256'])['identity_sha256'])
        self.assertNotEqual(a['identity_sha256'], topology.world_identity(rev, 'small_dense', 1901000123, caps['regimes_sha256'])['identity_sha256'])
        with self.assertRaises(topology.TopologyRefused):
            topology.world_identity('HEAD', 'small_sparse', 1, caps['regimes_sha256'])


class EvidenceReaderTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.d)

    def records(self, **over):
        r = p3.FakeRunner(self.d, dict({'barrier': None, 'result': False, 'guard': False}, **over))
        r._write(stopped=False)

    def test_reader_on_executor_layout(self):
        self.records()
        ev = ae.executor_evidence(self.d, {'episode_seed': 7, 'faults': ['F-BAD-DEPLOY']})
        self.assertEqual((ev['baseline'], ev['injection'], ev['effect'], ev['recovery'], ev['fault_removed'], ev['cleanup_state']),
                         ('MEASURED', 'INJECTED', 'OBSERVED', 'RECOVERED', True, 'COMPLETE'))
        self.assertEqual(len(ev['sources']), 2)

    def test_reader_on_the_repository_evaluator_fixture(self):
        st = os.path.join(REPO, 'ops/factory/v2/evaluator/tests/fixtures/synthetic/v4-guard/stage')
        ev = ae.executor_evidence(st)
        self.assertEqual((ev['available'], ev['injection'], ev['effect'], ev['recovery']), (True, 'INJECTED', 'OBSERVED', 'RECOVERED'))

    def test_missing_ambiguous_or_foreign_records_stay_unknown(self):
        self.assertFalse(ae.executor_evidence(self.d)['available'])
        self.records()
        self.assertFalse(ae.executor_evidence(self.d, {'episode_seed': 8})['available'])
        self.assertFalse(ae.executor_evidence(self.d, {'faults': ['F-POD-CRASH']})['available'])
        os.remove(os.path.join(self.d, 'run/journal/ep-0000000000000000aaaa/F-BAD-DEPLOY.json'))
        ev = ae.executor_evidence(self.d)
        self.assertEqual((ev['injection'], ev['fault_removed']), ('UNKNOWN', 'UNKNOWN'))
        shutil.copyfile(os.path.join(self.d, 'run/dataset/ep-0000000000000000aaaa.json'), os.path.join(self.d, 'run/dataset/ep-1.json'))
        self.assertFalse(ae.executor_evidence(self.d)['available'])


class EpisodeResultTests(p3.AdmissionAndLifecycleTests):
    """Workflow completion vs episode validity (inherits the P3 fixtures; the P3 tests rerun here too)."""

    def test_episode_result_matrix(self):
        plan = self.prep('m0')
        rec = self.run_(plan, self.backend(plan), name='v')
        self.assertEqual((rec['outcome'], rec['episode_result']['result'], rec['experiment_success']), ('COMPLETE', 'VALID_EPISODE', True))
        plan = self.prep('m1')
        rec = self.run_(plan, self.backend(plan, scenario={'effect': 'NOT_OBSERVED'}), name='n')
        self.assertEqual((rec['episode_result']['result'], rec['experiment_success']), ('VALID_EPISODE', False))
        plan = self.prep('m2')
        rec = self.run_(plan, self.backend(plan, scenario={'effect': 'SOMETHING_ELSE'}), name='u')
        self.assertEqual(rec['episode_result']['result'], 'INCONCLUSIVE_EPISODE')
        self.assertFalse(rec['experiment_success'])
        plan = self.prep('m3')
        rec = self.run_(plan, self.backend(plan, scenario={'executor': False}), name='x')
        self.assertEqual((rec['outcome'], rec['episode_result']['result']), ('COMPLETE', 'INCONCLUSIVE_EPISODE'),
                         'a completed workflow without executor evidence is not a successful episode')
        plan = self.prep('m4')
        rec = self.run_(plan, self.backend(plan, scenario={'actuation': 'FAILED'}), name='f')
        self.assertEqual(rec['episode_result']['result'], 'INVALID_EPISODE')
        plan = self.prep('m5')
        rec = self.run_(plan, self.backend(plan, scenario={'ns_after': True}, kube=p3.FakeKubectl(present=lambda: self.runner is not None)), name='c')
        self.assertEqual((rec['outcome'], rec['experiment_success']), ('FAILED', False))
        rec = self.run_(plan, self.backend(plan), inputs=None, name='r')
        self.assertEqual(rec['episode_result']['result'], 'NOT_RUN')


class F06ActuatorTests(unittest.TestCase):
    """The receipt dependency is kept and checked; the builder output satisfies the REAL launch_v2.py contract."""

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.gate = b'#!/bin/sh\nprintf "%s\\n" "$@" > "$(dirname "$0")/../state/GATE-ARGV.txt"\n'
        self.admit = None
        self.cand = {'binaries': {'arena-gate': {'sha256': hashlib.sha256(self.gate).hexdigest()}, 'd8lv3-tool': {'sha256': None}},
                     'source': {'revision': 'a' * 40}, 'toolchain': {'go_version': 'go1.22.12'}}
        self.receipt = {'schema': fi.RECEIPT_SCHEMA, 'result': 'QUALIFIED', 'actuator_id': 'F-BAD-DEPLOY',
                        'params': [{'name': 'bad_variant', 'value': 1}, {'name': 'restore_on_recover', 'value': 1}],
                        'qualification_episode_id': 'ep-gate-a', 'target_ref': 'target/ep-gate-a', 'provider_kind': 'kubernetes',
                        'binding': {'build': {'executable_sha256': self.cand['binaries']['arena-gate']['sha256'], 'vcs_revision': 'a' * 40,
                                              'vcs_modified': False}, 'environment': {'kube_context': 'kind-odys', 'cluster_uid': 'uid-1'}}}
        self.targets = {'episode': {'world': {'regime': 'small_sparse', 'seed': 1901000123},
                                    'faults': {'F-BAD-DEPLOY': {'service': 'svc-003', 'slot': '', 'params': {'bad_variant': 1, 'restore_on_recover': 1}}}}}

    def tearDown(self):
        shutil.rmtree(self.d)

    def write(self, name, obj):
        p = os.path.join(self.d, name)
        with open(p, 'w') as f:
            json.dump(obj, f)
        return p

    def build(self, receipt=None, run='run1', **kw):
        a = dict(run_dir=os.path.join(self.d, run), candidate=self.cand, actuator='F-BAD-DEPLOY', scenario='E2', stage_id='factory-e2',
                 episode_id='ep-0000000000000000aaaa', episode_seed=7, receipt_path=self.write('F-BAD-DEPLOY.json', receipt or self.receipt),
                 targets_path=self.write('targets.json', self.targets), expected_world_bundle_sha256='b' * 64, cluster_uid='uid-1',
                 kube_context='kind-odys', prometheus_url='http://127.0.0.1:19092', launch_out=os.path.join(self.d, run + '-LAUNCH.json'))
        a.update(kw)
        return fi.episode_launch(**a)

    def test_receipt_dependency_refusals(self):
        for name, edit in (('not qualified', lambda r: r.update(result='FAILED')),
                           ('other actuator', lambda r: r.update(actuator_id='F-POD-CRASH')),
                           ('other build', lambda r: r['binding']['build'].update(executable_sha256='0' * 64)),
                           ('modified build', lambda r: r['binding']['build'].update(vcs_modified=True)),
                           ('other cluster', lambda r: r['binding']['environment'].update(cluster_uid='uid-other')),
                           ('no schema', lambda r: r.pop('schema')),
                           ('other params', lambda r: r.update(params=[{'name': 'bad_variant', 'value': 2}, {'name': 'restore_on_recover', 'value': 1}]))):
            r = copy.deepcopy(self.receipt)
            edit(r)
            with self.assertRaises(fi.FamilyInputsRefused, msg=name):
                self.build(receipt=r, run='r-' + name.replace(' ', '-'))
            self.assertFalse(os.path.exists(os.path.join(self.d, 'r-%s-LAUNCH.json' % name.replace(' ', '-'))), 'no LAUNCH without a valid receipt')

    def test_builder_output_passes_the_real_launch_v2(self):
        d8 = '#!/bin/sh\necho \'{"result":"ADMITTED","receipts_qualified":["F-BAD-DEPLOY"],"receipts_rejected":[],' \
             '"scenario":{"id":"E2","faults":[{"fault_id":"F-BAD-DEPLOY","service":"svc-003","slot":"","params":' \
             '{"bad_variant":1,"restore_on_recover":1}}]},"world":{"bundle":"%s"}}\'\n' % ('b' * 64)
        self.cand['binaries']['d8lv3-tool']['sha256'] = hashlib.sha256(d8.encode()).hexdigest()
        out = self.build()
        L = out['launch']
        run = out['run_dir']
        for sub in ('bin', 'inputs', 'state'):
            os.makedirs(os.path.join(run, sub))
        for rel, data in (('bin/arena-gate', self.gate), ('bin/d8lv3-tool', d8.encode())):
            with open(os.path.join(run, rel), 'wb') as f:
                f.write(data)
            os.chmod(os.path.join(run, rel), 0o500)
        for name, src in out['experiment']['files'].items():
            if name != 'LAUNCH.json':
                shutil.copyfile(src, os.path.join(run, 'inputs', name))
        self.assertEqual(L['receipts'][0]['source_path'], os.path.join(run, 'inputs', 'F-BAD-DEPLOY.json'))
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(REPO, 'day8eng/regress/cp-prep/tools/launch_v2.py'), out['launch_path']
                            if 'launch_path' in out else os.path.join(self.d, 'run1-LAUNCH.json')], capture_output=True, text=True, timeout=60)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertIn('LAUNCH_V2_ADMITTED', p.stdout)
        with open(os.path.join(run, 'state', 'GATE-ARGV.txt')) as f:
            argv = f.read().split()
        self.assertEqual(argv, ['run', 'E2', os.path.join(run, 'state', 'receipt-bundle'), 'ep-0000000000000000aaaa', '7', 'F-BAD-DEPLOY'])
        self.assertEqual(out['experiment']['env']['ARENA_FACTORY_AUTO_REMEDIATION'], 'false')
        self.assertEqual(out['expected_evidence'], {'episode_id': 'ep-0000000000000000aaaa', 'episode_seed': 7, 'faults': ['F-BAD-DEPLOY'],
                                                   'namespace': 'arena-ep-0000000000000000aaaa'})

    def test_env_keys_match_the_existing_builder(self):
        import re
        src = open(os.path.join(REPO, 'ops/factory/v2/smoke/f06_smoke.py')).read()
        body = src.split('def episode_env(plan):', 1)[1].split('\ndef ', 1)[0]
        smoke = set(re.findall(r"'(ARENA_[A-Z0-9_]+)'", body))
        out = self.build()
        mine = {k for k in out['experiment']['env'] if k.startswith('ARENA_')}
        self.assertEqual(mine - {fi.REMEDIATION_ENV}, smoke)


if __name__ == '__main__':
    unittest.main(verbosity=2)
