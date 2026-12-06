"""Generalization mission acceptance A-J, offline (SYNTHETIC release, policy, environment and runner; no cluster, no fault).

A FACTORY reaches the guarded boundary on a new environment with no Gate-A receipt.
B QUALIFY still enforces its research requirements (receipts, holds).
C a missing build, policy or guard pin refuses; no authorization record is needed.
D an unsupported mechanism, target, parameter or permission refuses.
E the guard-first barrier stays mandatory.
F STOP, cleanup and the single writer stay intact; orphaned descendants are stopped and reported (F1).
G the intended episode, seed, fault and namespace must match the executor's evidence (F3).
H interruptions never invent success (F5).
I no historical GCP path, fixed context or fixed UID is needed.
J no real fault process is launched (every process here is a fake).
Go-side A/B/D/G (the receipt-free FACTORY_EPISODE gate, `arena-gate factory-run`) are arena/cmd/arena-gate/factoryrun_test.go
and arena/internal/fault/registry_factory_test.go.
"""
import json
import os
import signal
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from factory import admission, arena_episode as ae, common, factory_episode as fe, family_inputs as fi, lifecycle  # noqa: E402
from factory import launch_prep as lp, remediation  # noqa: E402
import test_v2_core as core  # noqa: E402
import test_v2_p3_execution as p3  # noqa: E402

EP, SEED, ACT = p3.EP, 7, 'F-BAD-DEPLOY'
WORLD = 'b' * 64
STEP = {'step_id': 'a', 'family': 'F06', 'target': {'selector': {'name': 'svc-001'}}, 'params': {'bad_variant': 1, 'restore_on_recover': 1},
        'start': {'at_s': 0}, 'duration_s': 240, 'cleanup': {'mandatory': True}}
FAULT = {'ref': 'kubernetes/svc-001', 'service': 'svc-001', 'params': {'bad_variant': 1, 'restore_on_recover': 1}}
BAD_BINDING = {'schema': 'arena.f6.bad-deploy.v1', 'good_image': 'registry.local/arena-runtime@sha256:' + 'c' * 64,
               'variants': {'1': {'image': 'registry.local/arena-runtime@sha256:' + 'd' * 64}}}   # SYNTHETIC
BAD_ALLOW = {'deployment': 'svc-002', 'container': 'arena-node', 'image_reference': 'registry.local/arena-runtime@sha256:' + 'd' * 64,
             'image_digest': 'sha256:' + 'd' * 64}   # SYNTHETIC
HISTORICAL = ('day9-ops', 'day9-live-roots', 'kind-arena-day9', 'asia-south1', 'example-owner', 'arena-day9-', '5e5e0004',
              '/usr/local/bin/kubectl', 'nine-family-v1', '2244f550623d')


class FactoryRoute(p3.P3Fixture):
    """Reuses the P3 SYNTHETIC release/policy/environment fixture and its fake runner backend (no inherited tests)."""
    backend = p3.AdmissionAndLifecycleTests.backend

    def setUp(self):
        super().setUp()
        self.profile = core.small_profile()
        self.spec = core.mk_spec(self.e, self.profile, mode=False, steps=[STEP])
        self.targets = os.path.join(self.root, 'targets.json')
        self.write_targets(self.targets, {ACT: dict(FAULT)})
        self.kubectl = os.path.join(self.root, 'kubectl')
        with open(self.kubectl, 'w') as f:
            f.write('#!/bin/sh\nexit 97\n')   # never executed: the backend's kubectl is the read-only fake
        os.chmod(self.kubectl, 0o755)
        self.expected = fi.expected_episode(EP, SEED, [ACT])

    def write_targets(self, path, faults, bad_deploy=True):
        targets = {'kubernetes/svc-001': {'kind': 'kubernetes', 'deployment': 'svc-001',
                                          **({'bad_deploy': BAD_BINDING} if bad_deploy else {})}}
        with open(path, 'w') as f:
            json.dump({'targets': targets, 'episode': {'world': {'seed': 47001, 'regime': 'small_sparse',
                                                                 'arena_image_repository': 'registry.local/arena-runtime',
                                                                 'arena_image_digest': 'sha256:' + 'c' * 64},
                                                       'faults': faults}}, f)

    def factory_plan(self, name='fr', **kw):
        a = dict(store_root=self.store, environment=self.e, spec=self.spec, release=self.release, policy=self.policy,
                 targets_path=self.targets, episode_id=EP, episode_seed=SEED,
                 world_bundle_sha256=WORLD, prometheus_url='http://127.0.0.1:9', run_dir=os.path.join(self.runs, name),
                 kubectl=self.kubectl, min_running_containers=12, bad_deploy_allow=dict(BAD_ALLOW), profile_doc=self.profile)
        a.update(kw)
        return fe.prepare(**a)

    def factory_launch(self, plan):
        return {'plan_path': self.plan_path(plan), 'release': self.release, 'stop_paths': [os.path.join(self.store, 'STOP')]}

    def factory_admit(self, plan, spec=None, **kw):
        spec = spec or self.spec
        a = dict(safety_policy_record=self.policy, safety_store=self.store, launch=self.factory_launch(plan),
                 store=self.root)
        a.update(kw)
        return admission.admit(self.e, self.p, spec, None, mode='FACTORY', **a)

    def factory_run(self, plan, backend, name='lc'):
        fin = {'policy': self.policy, 'policy_store': self.store, 'launch': self.factory_launch(plan)}
        r = lifecycle.Run(self.spec, os.path.join(self.root, name), backend, ae.verdict_for(self.expected), remediation.Policy(),
                          execution_mode='FACTORY', factory_inputs=fin)
        return r.execute(self.e, self.factory_admit(plan))


class A_FactoryWithoutReceipts(FactoryRoute):
    def test_factory_plan_has_no_receipt_and_runs_factory_run(self):
        inputs, plan = self.factory_plan()
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(inputs['admission'], {'gate': 'FACTORY_EPISODE', 'qualification': 'NOT_CLAIMED', 'receipts': 'NOT_USED',
                                               'brain_plane_5s': 'on'}, 'a 5 s profile seals the BRAIN_5S plane by default')
        rd = plan['run_dir']
        exp = plan['guard_first']['original_experiment_argv']
        self.assertEqual(exp, [os.path.join(rd, 'bin/arena-gate'), 'factory-run', 'E2', EP, str(SEED), ACT])
        self.assertEqual(sorted(plan['experiment']['files']), ['targets.json'], 'no receipt, no LAUNCH.json')
        self.assertEqual(plan['experiment']['tools'], {}, 'no launch_v2, no admit-tool admit')
        self.assertEqual(plan['expected_episode'], self.expected)
        rc = common.read_json(os.path.join(rd, 'config', 'RUNNER.json'))
        env = rc['experiment_env']
        cand = common.read_json(self.release['manifest_path'])
        self.assertEqual(env['ARENA_FACTORY_EXPECT_EXECUTABLE_SHA256'], cand['binaries']['arena-gate']['sha256'])
        self.assertEqual(env['ARENA_FACTORY_EXPECT_CLUSTER_UID'], self.e['cluster']['uid'])
        self.assertEqual(env['ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256'], WORLD)
        self.assertEqual(env['ARENA_FACTORY_AUTO_REMEDIATION'], 'false')
        for k in fi.EMPTY_KEYS:
            if k != 'ARENA_DIAGNOSTIC_MINIO_IMAGE':   # FACTORY sets the pinned public substitute (test K)
                self.assertEqual(env[k], '', k)
        self.assertEqual([v for k, v in env.items() if 'RECEIPT' in k and v], [], 'no receipt path is set')
        self.assertEqual([p for p in rc['preflight']['file_sha256'] if 'receipt' in p.lower()], [], 'no receipt is staged')

    def test_factory_admission_and_full_offline_run_without_receipts(self):
        _, plan = self.factory_plan()
        d = self.factory_admit(plan)['mode_decision']
        st = {p['id']: p['status'] for p in d['execution_safety']['prerequisites']}
        self.assertEqual(st, {'safety_policy': 'VERIFIED', 'runtime_guard_binding': 'VERIFIED', 'step_wallclock': 'VERIFIED'})
        self.assertEqual(d['execution_admission'], 'ADMISSIBLE')
        self.assertEqual(d['scientific_qualification'], 'NOT_CLAIMED')
        rec = self.factory_run(plan, self.backend(plan))
        self.assertEqual(rec['outcome'], 'COMPLETE', rec.get('phases'))
        self.assertEqual(rec['verdict']['verdict'], 'VALID_EXECUTION')
        self.assertEqual(rec['episode_result']['result'], 'VALID_EPISODE')
        self.assertEqual(rec['cleanup']['status'], 'CLEAN')
        self.assertEqual([c[0] for c in self.popen_calls], [plan['launch']['runner_argv']], 'only the staged runner is started')


class B_QualifyUnchanged(FactoryRoute):
    def test_qualify_route_still_requires_a_qualified_receipt(self):
        cand = common.read_json(self.release['manifest_path'])
        bad = os.path.join(self.root, ACT + '.json')
        with open(bad, 'w') as f:
            json.dump({'schema': fi.RECEIPT_SCHEMA, 'result': 'FAILED', 'actuator_id': ACT}, f)
        with self.assertRaises(fi.FamilyInputsRefused):
            fi.episode_launch(os.path.join(self.runs, 'q'), cand, ACT, 'E2', 's1', EP, SEED, bad, self.targets, WORLD,
                              self.e['cluster']['uid'], self.e['context'], 'http://x', os.path.join(self.root, 'L.json'))

    def test_qualify_mode_keeps_the_scientific_contract_blocking(self):
        _, plan = self.factory_plan()
        a = admission.admit(self.e, self.p, self.spec, None, mode='QUALIFY')
        self.assertNotEqual(a['mode_decision']['execution_admission'], 'ADMISSIBLE')
        self.assertIn('contract.family', [b['check'] for b in a['mode_decision']['blocking_causes']])


class C_MissingAuthorityRefuses(FactoryRoute):
    def test_missing_build_or_policy_refuses_and_no_authorization_record_is_needed(self):
        _, plan = self.factory_plan()
        no_build = dict(self.release, manifest_path=os.path.join(self.root, 'no-such-BUILD-MANIFEST.json'))
        d = self.factory_admit(plan, launch=dict(self.factory_launch(plan), release=no_build))['mode_decision']
        self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE')
        d = self.factory_admit(plan, safety_policy_record=None)['mode_decision']
        self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE')
        a = admission.admit(self.e, self.p, self.spec, None, mode='FACTORY', safety_policy_record=self.policy,
                            safety_store=self.store, launch=self.factory_launch(plan))
        self.assertNotIn('AUTHORIZATION', a['mode_decision']['blockers_by_category'])
        self.assertEqual(a['mode_decision']['execution_admission'], 'ADMISSIBLE', a['mode_decision']['blocking_causes'])

    def test_modified_guard_refuses_preparation(self):
        g = os.path.join(self.root, 'guard-mod.py')
        with open(fe.tool_sources()['guard'], 'rb') as f, open(g, 'wb') as o:
            o.write(f.read() + b'\n# modified\n')
        orig = fe.tool_sources
        fe.tool_sources = lambda repo=fe.REPO: dict(orig(repo), guard=g)
        try:
            _, plan = self.factory_plan('g')
        finally:
            fe.tool_sources = orig
        self.assertEqual(plan['status'], 'REFUSED')
        self.assertIn('guard_v5_def010.py', ' '.join(plan['reasons']))


class D_UnsupportedRefuses(FactoryRoute):
    def test_unsupported_mechanisms_targets_and_parameters(self):
        cand = common.read_json(self.release['manifest_path'])
        base = dict(run_dir=os.path.join(self.runs, 'd'), candidate=cand, policy=self.policy, actuators=[ACT], scenario='E2',
                    episode_id=EP, episode_seed=SEED, targets_path=self.targets, expected_world_bundle_sha256=WORLD,
                    cluster_uid='u', kube_context='c', prometheus_url='http://x')
        for kw, why in ((dict(actuators=['F-NOPE']), 'F1-F9'),
                        (dict(actuators=['F-PG-LOCK-CONTENTION', 'F-POD-CRASH'], scenario='E3'), 'bounded-lock lane'),
                        (dict(actuators=[ACT, ACT], scenario='E3'), 'distinct'),
                        (dict(scenario='E3'), 'FACTORY offers'), (dict(scenario='E1'), 'FACTORY offers'),
                        (dict(actuators=[ACT, 'F-POD-CRASH'], scenario='E2'), 'FACTORY offers'),
                        (dict(episode_seed=-1), 'seed'), (dict(expected_world_bundle_sha256='x'), 'world bundle'),
                        (dict(cluster_uid=''), 'cluster uid'), (dict(actuators=['F-POD-CRASH']), 'targets name faults')):
            with self.assertRaisesRegex(fi.FamilyInputsRefused, why):
                fi.factory_episode_launch(**dict(base, **kw))
        t = common.read_json(self.targets)
        t['episode']['faults'][ACT]['params'] = {'bad_variant': 'all'}
        p = os.path.join(self.root, 'bad-targets.json')
        with open(p, 'w') as f:
            json.dump(t, f)
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'integer'):
            fi.factory_episode_launch(**dict(base, targets_path=p))

    def test_environment_and_world_preconditions(self):
        t = common.read_json(self.targets)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'kubectl'):
            fe.runner_base(self.e, t, 'kubectl', 12, 5)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'world-derived'):
            fe.runner_base(self.e, t, self.kubectl, 1, 5)
        busy = dict(self.e, namespaces=self.e['namespaces'] + [{'name': 'arena-ep-other', 'role': 'experiment'}])
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'experiment namespaces'):
            fe.runner_base(busy, t, self.kubectl, 12, 5)
        down = dict(self.e, nodes=[dict(self.e['nodes'][0], ready=False)])
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'Ready'):
            fe.runner_base(down, t, self.kubectl, 12, 5)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'bad_deploy_allow'):
            fe.runner_base(self.e, t, self.kubectl, 12, 5, actuators=[ACT])
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'bad_deploy_allow'):
            fe.runner_base(self.e, t, self.kubectl, 12, 5, actuators=[ACT], bad_deploy_allow=dict(BAD_ALLOW, image_digest='sha256:' + 'c' * 64))
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'only for an F-BAD-DEPLOY'):
            fe.runner_base(self.e, t, self.kubectl, 12, 5, actuators=['F-POD-CRASH'], bad_deploy_allow=dict(BAD_ALLOW))
        self.assertEqual(fe.runner_base(self.e, t, self.kubectl, 12, 5, actuators=[ACT], bad_deploy_allow=dict(BAD_ALLOW))['bad_deploy_allow'],
                         BAD_ALLOW)
        del t['episode']['world']['arena_image_digest']
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'image'):
            fe.runner_base(self.e, t, self.kubectl, 12, 5)


class E_BarrierMandatory(FactoryRoute):
    def test_experiment_only_starts_behind_the_barrier(self):
        _, plan = self.factory_plan()
        self.assertEqual(plan['guard_first']['status'], 'BARRIER_PREPARED')
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        self.assertTrue(rc['experiment_argv'][3].endswith('tools/startup_barrier.py'), rc['experiment_argv'])
        self.assertNotIn('factory-run', rc['experiment_argv'])
        bc = common.read_json(os.path.join(plan['run_dir'], 'config', 'BARRIER.json'))
        self.assertEqual(bc['experiment_argv'][1:], ['factory-run', 'E2', EP, str(SEED), ACT])
        self.assertEqual(lp.verify_boundary(self.plan_path(plan), self.release, self.policy, self.e, self.store,
                                            (os.path.join(self.store, 'STOP'),))['verdict'], 'VERIFIED')


class F_StopWriterAndDescendants(FactoryRoute):
    def test_stop_latch_and_held_writer_lock(self):
        _, plan = self.factory_plan()
        open(os.path.join(self.store, 'STOP'), 'w').close()
        self.assertNotEqual(self.factory_admit(plan)['mode_decision']['execution_admission'], 'ADMISSIBLE')
        os.unlink(os.path.join(self.store, 'STOP'))
        import fcntl
        fd = os.open(os.path.join(self.root, 'WRITER.lock'), os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            rec = self.factory_run(plan, self.backend(plan))
        finally:
            os.close(fd)
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(self.popen_calls, [], 'nothing starts while another writer holds the lock')
        self.assertFalse(rec['experiment_success'])

    def test_orphaned_descendants_are_stopped_and_reported(self):
        _, plan = self.factory_plan()
        alive = {'n': 0}
        sig = []

        def children():
            alive['n'] += 1
            return [] if sig and sig[-1] == signal.SIGKILL else [(31337, '/x/guard_v5_def010.py RUNNER.json', False)]
        be = self.backend(plan, children=children)
        be._killpg = lambda pid, s: sig.append(s)
        rec = self.factory_run(plan, be)
        self.assertIn(signal.SIGTERM, sig)
        self.assertIn(signal.SIGKILL, sig)
        self.assertEqual(rec['cleanup']['status'], 'CLEANUP_UNKNOWN')
        self.assertEqual(rec['cleanup']['stopped_descendants'][0]['pid'], 31337)
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertFalse(rec['experiment_success'])
        self.assertTrue(os.path.exists(os.path.join(plan['run_dir'], 'ESCALATION.json')))

    def test_unkillable_descendant_is_failed_cleanup_and_never_sealed(self):
        _, plan = self.factory_plan()
        be = self.backend(plan, children=lambda: [(4040, 'arena-gate factory-run', False)])
        be._killpg = lambda pid, s: None
        rec = self.factory_run(plan, be)
        self.assertEqual(rec['cleanup']['status'], 'FAILED_CLEANUP')
        self.assertEqual(rec['cleanup']['surviving_descendants'][0]['pid'], 4040)
        self.assertNotEqual(rec['phases']['RECOVERY_EVALUATION']['sealed']['status'], 'OK', 'evidence still changing: not sealed')
        self.assertNotEqual(rec['episode_result']['result'], 'VALID_EPISODE')

    def test_no_subreaper_refuses_before_any_process(self):
        _, plan = self.factory_plan()
        rec = self.factory_run(plan, self.backend(plan, subreaper=lambda: False))
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(self.popen_calls, [])


class G_ExpectedBinding(FactoryRoute):
    def test_namespace_and_argv_must_match_the_expected_episode(self):
        why = fi.expected_binding_problems(self.expected, 'arena-ep-other', ['/b', 'factory-run', 'E2', EP, str(SEED), ACT])
        self.assertTrue(any('namespace' in w for w in why))
        why = fi.expected_binding_problems(self.expected, fi.episode_namespace(EP), ['/b', 'factory-run', 'E2', EP, '8', ACT])
        self.assertTrue(any('seed' in w for w in why))
        self.assertTrue(fi.expected_binding_problems(None, 'x', []))
        self.assertTrue(fi.expected_binding_problems(self.expected, fi.episode_namespace(EP), ['/bin/true']))
        plan = self.prep('g1', namespace='arena-ep-wrong')
        self.assertEqual(plan['status'], 'REFUSED')
        self.assertIn('expected episode binding', ' '.join(plan['reasons']))

    def test_stage_recording_another_episode_is_invalid(self):
        _, plan = self.factory_plan()
        rec = self.factory_run(plan, self.backend(plan, {'episode_id': 'ep-1111111111111111bbbb'}))
        self.assertEqual(rec['verdict']['verdict'], 'INVALID')
        self.assertTrue(any('another episode' in f for f in rec['verdict']['failures']))
        self.assertNotEqual(rec['episode_result']['result'], 'VALID_EPISODE')

    def test_unbound_verdict_is_never_valid(self):
        _, plan = self.factory_plan()
        be = self.backend(plan)
        rec = self.factory_run(plan, be)
        sealed = rec['phases']['RECOVERY_EVALUATION']['sealed']
        self.assertEqual(ae.independent_verdict(sealed, self.expected)['verdict'], 'VALID_EXECUTION')
        self.assertNotEqual(ae.independent_verdict(sealed)['verdict'], 'VALID_EXECUTION')

    def test_plan_without_expected_binding_is_refused_by_the_backend(self):
        plan = self.prep('nb', expected=None)
        self.assertEqual(plan['status'], 'PREPARED')
        with self.assertRaisesRegex(ae.BackendRefused, 'expected_episode'):
            self.backend(plan).baseline(self.spec)


class H_Interruptions(FactoryRoute):
    def _interrupting(self, plan, exc):
        be = self.backend(plan)
        real = be.inject

        def inject(spec, step):
            real(spec, step)
            raise exc
        be.inject = inject
        return be

    def test_keyboard_interrupt_cleans_up_records_and_reraises(self):
        _, plan = self.factory_plan()
        with self.assertRaises(KeyboardInterrupt):
            self.factory_run(plan, self._interrupting(plan, KeyboardInterrupt()), name='ki')
        rec = common.read_json(os.path.join(self.root, 'ki', 'EPISODE.json'))
        self.assertEqual(rec['outcome'], 'INTERRUPTED')
        self.assertIn('cleanup', rec)
        self.assertNotEqual(rec['episode_result']['result'], 'VALID_EPISODE')
        self.assertFalse(rec['experiment_success'])
        self.assertFalse(os.path.exists(os.path.join(self.root, 'ki', 'EPISODE.json.tmp')))

    def test_sigterm_becomes_an_interrupted_record(self):
        _, plan = self.factory_plan()

        def term(*a):
            os.kill(os.getpid(), signal.SIGTERM)
        be = self.backend(plan)
        real = be.observe
        be.observe = lambda spec, tl: (term(), real(spec, tl))[1]
        with self.assertRaises(lifecycle.Terminated):
            self.factory_run(plan, be, name='term')
        rec = common.read_json(os.path.join(self.root, 'term', 'EPISODE.json'))
        self.assertEqual(rec['outcome'], 'INTERRUPTED')
        self.assertFalse(rec['experiment_success'])
        self.assertIs(signal.getsignal(signal.SIGTERM), signal.SIG_DFL)

    def test_truncated_or_missing_records_stay_inconclusive(self):
        _, plan = self.factory_plan()
        rec = self.factory_run(plan, self.backend(plan, {'result': False}))
        self.assertEqual(rec['verdict']['verdict'], 'INCONCLUSIVE')
        self.assertNotEqual(rec['episode_result']['result'], 'VALID_EPISODE')
        _, plan2 = self.factory_plan('fr2')
        rec = self.factory_run(plan2, self.backend(plan2, {'executor': False}), name='lc2')
        self.assertNotEqual(rec['verdict']['verdict'], 'VALID_EXECUTION')


class I_Portability(FactoryRoute):
    def test_no_historical_paths_contexts_or_uids(self):
        _, plan = self.factory_plan()
        blob = ''
        for rel in ('config/RUNNER.json', 'config/BARRIER.json', 'PLAN.json'):
            with open(os.path.join(plan['run_dir'], rel)) as f:
                blob += f.read()
        for marker in HISTORICAL:
            self.assertNotIn(marker, blob, marker)
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        self.assertEqual(rc['kube_context'], self.e['context'])
        self.assertEqual(rc['preflight']['cluster_uid'], self.e['cluster']['uid'])
        self.assertEqual(rc['preflight']['nodes'], len(self.e['nodes']))
        self.assertTrue(rc['preflight']['no_other_arena_processes'])
        self.assertEqual(rc['kubectl'], self.kubectl)


class J_NoRealProcess(FactoryRoute):
    def test_prepare_and_admission_start_no_process(self):
        import subprocess
        orig = subprocess.Popen

        def refuse(argv, *a, **k):
            if any('arena-gate' in str(x) or 'runner.py' in str(x) or 'factory-run' in str(x) for x in argv):
                raise AssertionError('a real Factory process was started: %r' % (argv,))
            return orig(argv, *a, **k)
        subprocess.Popen = refuse
        try:
            _, plan = self.factory_plan()
            self.factory_admit(plan)
        finally:
            subprocess.Popen = orig
        self.assertEqual(plan['status'], 'PREPARED')


def step(sid, fam, svc, params, start=None):
    return {'step_id': sid, 'family': fam, 'target': {'selector': {'name': svc}}, 'params': params,
            'start': start or {'at_s': 0}, 'duration_s': 240, 'cleanup': {'mandatory': True}}


class K_SpecBindingCompoundsProviders(FactoryRoute):
    """Readiness sweep: the executed faults are the admitted spec's; compounds E3/E4; provider opt-in; F06 strict binding;
    the public MinIO substitute; evidence classification kept separate."""

    def test_executed_faults_services_and_params_are_the_specs(self):
        t = common.read_json(self.targets)
        self.assertEqual(fe.spec_route(self.spec, t), ('E2', [ACT]))
        bad = dict(t, episode=dict(t['episode'], faults={ACT: dict(FAULT, service='svc-009')}))
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'targets'):
            fe.spec_route(self.spec, bad)
        bad = dict(t, episode=dict(t['episode'], faults={ACT: dict(FAULT, params={'bad_variant': 2, 'restore_on_recover': 1})}))
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'admission must judge what runs'):
            fe.spec_route(self.spec, bad)
        three = dict(self.spec, steps=[STEP, dict(STEP, step_id='b'), dict(STEP, step_id='c')])
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'one or two steps'):
            fe.spec_route(three, t)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'admission must judge what runs'):
            self.factory_plan('sb', targets_path=self._targets('sb', {ACT: dict(FAULT, params={'bad_variant': 3, 'restore_on_recover': 1})}))

    def _targets(self, name, faults, **kw):
        p = os.path.join(self.root, name + '-targets.json')
        self.write_targets(p, faults, **kw)
        return p

    def _compound_spec(self, steps):
        return core.mk_spec(self.e, core.small_profile(), mode=False, steps=steps)

    def test_independent_compound_e3_prepares_both_faults(self):
        steps = [step('a', 'F03', 'svc-001', {'error_ppm': 500000}), step('b', 'F06', 'svc-002', dict(FAULT['params']))]
        spec = self._compound_spec(steps)
        tp = self._targets('ic', {'F-ERROR-RATE': {'ref': 'workload/svc-001', 'service': 'svc-001', 'params': {'error_ppm': 500000}},
                                  ACT: dict(FAULT, service='svc-002')})
        inputs, plan = self.factory_plan('ic1', spec=spec, targets_path=tp)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(plan['guard_first']['original_experiment_argv'][1:],
                         ['factory-run', 'E3', EP, str(SEED), 'F-ERROR-RATE', ACT])
        self.assertEqual(plan['expected_episode']['faults'], ['F-ERROR-RATE', ACT])

    def test_causal_compound_e4_with_a_provider_needs_no_opt_in(self):
        steps = [step('a', 'F07', 'svc-001', {'partition': -1}),
                 step('b', 'F01', 'svc-001', {'pod_count': 1}, start={'after': {'step': 'a', 'edge': 'start'}, 'delay_s': 60})]
        spec = self._compound_spec(steps)
        tp = self._targets('qw', {'F-KAFKA-CONSUMER-SLOWDOWN': {'ref': 'kafka/svc-001', 'service': 'svc-001',
                                                                'params': {'partition': -1}},
                                  'F-POD-CRASH': {'ref': 'kubernetes/svc-001', 'service': 'svc-001', 'params': {'pod_count': 1}}})
        self.assertEqual(fe.spec_route(spec, common.read_json(tp)), ('E4', ['F-KAFKA-CONSUMER-SLOWDOWN', 'F-POD-CRASH']))
        with self.assertRaises(TypeError):
            self.factory_plan('qw0', spec=spec, targets_path=tp, bad_deploy_allow=None, provider_opt_in='operator.alice')
        inputs, plan = self.factory_plan('qw1', spec=spec, targets_path=tp, bad_deploy_allow=None)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        self.assertNotIn('ARENA_FACTORY_PROVIDER_OPT_IN', rc['experiment_env'], 'no operator name is ever recorded as an opt-in')
        self.assertNotIn('bad_deploy_allow', rc)
        self.assertEqual(plan['guard_first']['original_experiment_argv'][2], 'E4')
        d = self.factory_admit(plan, spec=spec)
        self.assertIn('contract.compound', [x['check'] for x in d['mode_decision']['scientific_findings']])
        self.assertNotIn('contract.compound', [b['check'] for b in d['mode_decision']['blocking_causes']])
        q = admission.admit(self.e, self.p, spec, None, mode='QUALIFY')['mode_decision']
        self.assertIn('contract.compound', [b['check'] for b in q['blocking_causes']], 'QUALIFY keeps the compound evaluator')

    def test_f06_needs_the_strict_bad_deploy_binding(self):
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'strict DEF-010'):
            self.factory_plan('nb6', targets_path=self._targets('nb6', {ACT: dict(FAULT)}, bad_deploy=False))

    def test_public_minio_substitute_matches_the_go_pin_and_evidence_is_not_trainable(self):
        with open(os.path.join(fe.REPO, 'arena/internal/liveworld/deploy_cli.go')) as f:
            src = f.read().replace('" +\n\t\t"', '')
        self.assertIn('DiagnosticMinIOImage = "%s"' % fi.DIAGNOSTIC_MINIO_IMAGE, src)
        _, plan = self.factory_plan()
        rc = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))
        self.assertEqual(rc['experiment_env']['ARENA_DIAGNOSTIC_MINIO_IMAGE'], fi.DIAGNOSTIC_MINIO_IMAGE)
        # liveworld.minIOImageForDeploy refuses the deploy when both MinIO selectors are set (first live F01, 2026-11-11)
        self.assertEqual(rc['experiment_env']['ARENA_MINIO_IMAGE_CONTRACT'], '', 'exactly one MinIO image selector')
        self.assertIn('are both set: a world has exactly one MinIO image contract', src)
        rec = self.factory_run(plan, self.backend(plan))
        self.assertEqual(rec['verdict']['verdict'], 'VALID_EXECUTION')
        self.assertEqual(rec['verdict']['training_eligibility'], 'NOT_ASSESSED')
        self.assertEqual(rec['verdict']['scientific_qualification'], 'NOT_CLAIMED')


    def test_compound_evidence_and_binding_negative_cases(self):
        st = os.path.join(self.root, 'cstate')
        ids = ['F-ERROR-RATE', ACT]
        os.makedirs(os.path.join(st, 'run', 'dataset'))
        os.makedirs(os.path.join(st, 'run', 'journal', EP))
        with open(os.path.join(st, 'run', 'dataset', EP + '.json'), 'w') as f:
            json.dump({'episode_id': EP, 'episode_seed': SEED, 'cleanup_state': 'COMPLETE',
                       'phases': {'baseline': {'criterion': 'ADMITTED', 'stop_reason': 'MINIMUM_EVIDENCE_AND_STABLE', 'consecutive': 3, 'start': '2026-10-31T17:16:41Z', 'end': '2026-10-31T17:18:41Z'},
                                  'faults': [{'fault_id': i, 'effect': {'criterion': 'OBSERVED'}, 'recovery': {'criterion': 'RECOVERED'}}
                                             for i in ids]}}, f)
        with open(os.path.join(st, 'run', 'journal', EP, ACT + '.json'), 'w') as f:   # one member's journal only
            json.dump({'episode_id': EP, 'fault_id': ACT, 'actuation': 'APPLIED', 'applied_at': 't', 'removed_at': 't'}, f)
        exp = fi.expected_episode(EP, SEED, ids)
        ev = ae.executor_evidence(st, exp)
        self.assertNotEqual(ev['injection'], 'INJECTED', 'a missing member journal is never a successful compound')
        self.assertNotEqual(ev['fault_removed'], True)
        self.assertTrue(ae.executor_evidence(st, fi.expected_episode(EP, SEED, [ACT]))['binding_mismatch'])
        ns = fi.episode_namespace(EP)
        self.assertEqual(fi.expected_binding_problems(exp, ns, ['/b', 'factory-run', 'E3', EP, str(SEED)] + ids), [])
        self.assertTrue(fi.expected_binding_problems(exp, ns, ['/b', 'factory-run', 'E3', EP, str(SEED)] + ids[::-1]),
                        'the member order (E4 cause first) is part of the binding')


class L_PreLiveHardening(FactoryRoute):
    """S10 node images (dynamic, no node names), S12 repeated interrupt during cleanup, F06 strict image binding."""

    class Kube:
        def __init__(self, nodes):
            self.nodes = nodes

        def run(self, *args):
            assert args == ('get', 'nodes', '-o', 'json'), args
            return json.dumps({'items': self.nodes})

    @staticmethod
    def node(name, images, ready='True'):
        return {'metadata': {'name': name}, 'status': {'conditions': [{'type': 'Ready', 'status': ready}],
                                                        'images': [{'names': images}]}}

    def test_node_images_checked_on_every_ready_node(self):
        good = 'registry.local/arena-runtime@sha256:' + 'c' * 64
        ok = self.Kube([self.node('any-name-1', [good]), self.node('x', ['registry.local/arena-runtime:t', good])])
        self.assertEqual(fe.node_image_problems(ok, [good]), [])
        miss = self.Kube([self.node('n1', [good]), self.node('n2', ['registry.local/arena-runtime:t'])])
        self.assertEqual(fe.node_image_problems(miss, [good]), ['node n2 does not hold %s' % good])
        self.assertTrue(fe.node_image_problems(self.Kube([self.node('n1', [good], ready='False')]), [good]))
        self.assertTrue(fe.node_image_problems(self.Kube([]), [good]))
        _, plan = self.factory_plan()
        self.assertEqual(fe.required_node_images(plan), ['registry.local/arena-runtime@sha256:' + 'c' * 64, BAD_ALLOW['image_reference']])
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'runtime images'):
            fe.run(self.store, self.e, self.p, self.spec, self.release, self.policy, self.plan_path(plan),
                   os.path.join(self.root, 'lc-img'), kubectl=self.Kube([self.node('n1', [])]))
        self.assertFalse(os.path.exists(os.path.join(self.root, 'lc-img')), 'nothing started')

    def test_f06_image_binding_must_be_consistent(self):
        t = common.read_json(self.targets)
        img = 'registry.local/arena-runtime@sha256:' + 'c' * 64
        self.assertEqual(fe.bad_deploy_binding_problems(t, img, BAD_ALLOW), [])
        self.assertTrue(fe.bad_deploy_binding_problems(t, 'registry.local/arena-runtime@sha256:' + 'e' * 64, BAD_ALLOW))
        other = dict(BAD_ALLOW, image_reference='registry.local/arena-runtime@sha256:' + 'f' * 64, image_digest='sha256:' + 'f' * 64)
        self.assertTrue(fe.bad_deploy_binding_problems(t, img, other))
        t2 = json.loads(json.dumps(t))
        t2['episode']['faults'][ACT]['params']['bad_variant'] = 2
        self.assertTrue(any('bad_variant' in w for w in fe.bad_deploy_binding_problems(t2, img, BAD_ALLOW)))
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'image binding'):
            self.factory_plan('f6x', bad_deploy_allow=other)

    def test_second_sigint_during_cleanup_is_deferred_until_the_record_exists(self):
        _, plan = self.factory_plan()
        be = self.backend(plan)
        real_inj, real_clean = be.inject, be.cleanup

        def inject(spec, step):
            real_inj(spec, step)
            raise KeyboardInterrupt()

        def cleanup(spec):
            os.kill(os.getpid(), signal.SIGINT)    # the operator presses Ctrl-C again during cleanup
            return real_clean(spec)
        be.inject, be.cleanup = inject, cleanup
        with self.assertRaises(KeyboardInterrupt):
            self.factory_run(plan, be, name='twice')
        rec = common.read_json(os.path.join(self.root, 'twice', 'EPISODE.json'))
        self.assertEqual(rec['outcome'], 'INTERRUPTED')
        self.assertEqual(rec['cleanup']['status'], 'CLEAN', 'cleanup completed despite the second interrupt')
        self.assertIs(signal.getsignal(signal.SIGINT), signal.default_int_handler)


    def test_f02_needs_sealed_screen_options_and_stages_them(self):
        cand = common.read_json(self.release['manifest_path'])
        t = self._targets_f02()
        kw = dict(run_dir=os.path.join(self.runs, 'f2'), candidate=cand, policy=self.policy, actuators=['F-SERVICE-LATENCY'],
                  scenario='E2', episode_id=EP, episode_seed=SEED, targets_path=t, expected_world_bundle_sha256=WORLD,
                  cluster_uid='u', kube_context='c', prometheus_url='http://x')
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'pre-injection traffic screen'):
            fi.factory_episode_launch(**kw)
        opts = os.path.join(self.root, 'options.json')
        with open(opts, 'w') as f:
            json.dump({'schema': 'SYNTHETIC', 'pre_injection_screen': {'metric': 'internal_http_rps'}}, f)
        out = fi.factory_episode_launch(experiment_options=opts, **kw)
        self.assertEqual(out['experiment']['files']['experiment-options.json'], opts)
        self.assertEqual(out['experiment']['env']['ARENA_V2_EXPERIMENT_OPTIONS'], '{file:experiment-options.json}')
        self.assertEqual(out['experiment']['env']['ARENA_V2_EXPERIMENT_OPTIONS_SHA256'], common.sha256_file(opts))

    def _targets_f02(self):
        p = os.path.join(self.root, 'f02-targets.json')
        with open(p, 'w') as f:
            json.dump({'episode': {'faults': {'F-SERVICE-LATENCY': {'ref': 'w/svc-001', 'service': 'svc-001', 'params': {'latency_ms': 200}}}}}, f)
        return p


if __name__ == '__main__':
    unittest.main()
