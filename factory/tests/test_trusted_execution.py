"""P3 trusted execution path - OFFLINE ONLY.

Covers launch_prep explicit experiments and verify_boundary, admission runtime_guard_binding, the lifecycle FACTORY trusted gate
and arena_episode.GuardedArenaBackend.

Inputs:
- releases, policies and plans: the existing P3A/P2B/P3C fixtures (SYNTHETIC executables, a test-authored GO, a temporary
  adopted-policy store);
- the runner: a FAKE process object that writes SYNTHETIC RESULT / GUARD-RESULT / BARRIER evidence;
- Kubernetes: a FAKE read-only kubectl;
- the clock: fake.
No real process, cluster, Docker or fault is involved. Nothing here is release, runtime or episode evidence.

  python3 -I -B factory/tests/test_trusted_execution.py
"""
import copy
import fcntl
import json
import os
import signal
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from factory import admission, arena_episode as ae, common, family_inputs as fi, launch_prep as lp, lifecycle, remediation  # noqa: E402
import test_core as core  # noqa: E402
import test_admission_modes as am  # noqa: E402
import test_launch_prep as tlp  # noqa: E402

REPO = tlp.REPO
EXP = {'tools': ['launch_episode'], 'files': {'LAUNCH.json': None},
       'argv': ['{interpreter}', '-I', '-B', '{tool:launch_episode}', '{file:LAUNCH.json}'],
       'env': {'PATH': '{bin_dir}:/usr/bin:/bin', 'ARENA_EPISODE_JOURNAL_DIR': '{state}/journal'}}
EP = 'ep-0000000000000000aaaa'   # SYNTHETIC episode the FakeRunner records
FACTS = {'baseline': 'MEASURED', 'injection': 'INJECTED', 'effect': 'OBSERVED', 'recovery': 'RECOVERED'}   # SYNTHETIC


class FakeKubectl:
    """Read-only fake: answers `get namespace <ns> --ignore-not-found -o name`."""
    context = 'ctx'

    def __init__(self, present=False, fail=False):
        self.present, self.fail, self.calls = present, fail, []

    def run(self, *args):
        self.calls.append(args)
        assert args[0] == 'get', 'the backend uses read-only verbs only'
        if self.fail:
            raise common.KubectlError('Unable to connect to the server')
        p = self.present() if callable(self.present) else self.present
        return ('namespace/%s\n' % args[2]) if p else ''


class FakeRunner:
    """Stands in for the staged runner process: on start it writes SYNTHETIC evidence; it 'runs' for a few polls."""

    def __init__(self, state, scenario, polls=3):
        self.state, self.scenario, self.left, self.pid, self.returncode = state, scenario, polls, 424242, None
        self.sigint = False

    def _write(self, stopped):
        sc = self.scenario
        barrier = sc.get('barrier', ['WAITING', 'READY', 'EXEC_ATTEMPTED'])
        if barrier is not None:
            with open(os.path.join(self.state, 'BARRIER-EVIDENCE.jsonl'), 'w') as f:
                for st in barrier:
                    f.write(json.dumps({'state': st}) + '\n')
        if sc.get('result', True):
            with open(os.path.join(self.state, 'RESULT.json'), 'w') as f:
                json.dump({'result': 'STOPPED' if stopped else sc.get('runner_result', 'COMPLETE'), 'experiment_exit': 0,
                           'namespace_present_after': sc.get('ns_after', False)}, f)
        if sc.get('executor', True):   # SYNTHETIC records in the arena executor's own layout (run/dataset, run/journal)
            ep = sc.get('episode_id', EP)
            for d in ('run/dataset', 'run/journal/' + ep):
                os.makedirs(os.path.join(self.state, d), exist_ok=True)
            with open(os.path.join(self.state, 'run/dataset', ep + '.json'), 'w') as f:
                json.dump({'episode_id': ep, 'episode_seed': 7, 'episode_state': 'ARCHIVED', 'cleanup_state': 'COMPLETE',
                           'scenario_shape': 'E2', 'decision': {'recovery_class': 'RECOVERED'},
                           'phases': {'baseline': {'criterion': 'ADMITTED', 'stop_reason': 'MINIMUM_EVIDENCE_AND_STABLE', 'consecutive': 3, 'start': '2026-10-31T17:16:41Z', 'end': '2026-10-31T17:18:41Z'},
                                      'faults': [{'fault_id': 'F-BAD-DEPLOY', 'effect': {'criterion': sc.get('effect', 'OBSERVED')},
                                                  'recovery': {'criterion': 'RECOVERED'}}]}}, f)
            with open(os.path.join(self.state, 'run/journal', ep, 'F-BAD-DEPLOY.json'), 'w') as f:
                json.dump({'episode_id': ep, 'fault_id': 'F-BAD-DEPLOY', 'actuation': sc.get('actuation', 'APPLIED'),
                           'applied_at': '2026-10-29T10:14:20Z', 'removed_at': '2026-10-29T10:16:20Z', 'state': 'RECOVERY_VERIFIED'}, f)
        if sc.get('guard', True):
            with open(os.path.join(self.state, 'GUARD-RESULT.json'), 'w') as f:
                json.dump({'outcome': sc.get('guard_outcome', 'EXPERIMENT_EXITED'), 'cleanup_verified': sc.get('cleanup_verified', True)}, f)

    def poll(self):
        if self.returncode is not None:
            return self.returncode
        if self.sigint or (self.left <= 0 and not self.scenario.get('hang')):
            self._write(stopped=self.sigint)
            self.returncode = 1 if self.sigint else 0
            return self.returncode
        self.left -= 1
        return None

    def wait(self):
        if self.returncode is None:
            self.returncode = -9
        return self.returncode


class P3Fixture(unittest.TestCase):
    def setUp(self):
        tlp.LaunchPrepTests.setUp(self)
        self.p = core.small_profile()
        self.global_stop = os.path.join(self.root, 'GLOBAL-STOP')
        self.launch_file = os.path.join(self.root, 'LAUNCH.json')
        with open(self.launch_file, 'w') as f:
            json.dump({'schema': 'day8-live02.launch-v2.v1', 'note': 'SYNTHETIC fixture', 'episode_id': EP, 'episode_seed': 7,
                       'command': ['run', 'E2', 'F-BAD-DEPLOY']}, f)
        self.expected = fi.expected_episode(EP, 7, ['F-BAD-DEPLOY'])
        self.spec = core.mk_spec(self.e, core.small_profile(), mode=False)
        self.tools = dict(tlp.TOOLS, barrier=os.path.join(REPO, 'factory/startup_barrier.py'),
                          launch_episode=os.path.join(REPO, 'tools/runner/launch_episode.py'))
        self.exp = copy.deepcopy(EXP)
        self.exp['files']['LAUNCH.json'] = self.launch_file

    def tearDown(self):
        tlp.LaunchPrepTests.tearDown(self)

    refused = tlp.LaunchPrepTests.refused

    def prep(self, name='run1', **kw):
        kw.setdefault('tool_sources', self.tools)
        kw.setdefault('guarded', True)
        kw.setdefault('experiment', self.exp)
        kw.setdefault('stop_paths', [self.global_stop])
        kw.setdefault('spec', self.spec)
        kw.setdefault('namespace', fi.episode_namespace(EP))
        kw.setdefault('expected', self.expected)
        return tlp.LaunchPrepTests.prep(self, name, **kw)

    def plan_path(self, plan):
        return os.path.join(plan['run_dir'], 'PLAN.json')

    def launch(self, plan):
        return {'plan_path': self.plan_path(plan), 'release': self.release, 'stop_paths': [self.global_stop]}

    def boundary(self, plan, **kw):
        a = dict(release=self.release, policy=self.policy, environment=self.e, policy_store=self.store, stop_paths=[self.global_stop])
        a.update(kw)
        return lp.verify_boundary(self.plan_path(plan), **a)

    def failed(self, bv):
        return {c['id'] for c in bv['checks'] if c['status'] != 'VERIFIED'}


class ExplicitExperimentTests(P3Fixture):
    def test_explicit_experiment_is_fully_staged_and_pinned(self):
        plan = self.prep()
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        rd = plan['run_dir']
        rc = common.read_json(os.path.join(rd, 'config', 'RUNNER.json'))
        bc = common.read_json(os.path.join(rd, 'config', 'BARRIER.json'))
        interp = plan['launch']['interpreter']['realpath']
        self.assertEqual(bc['experiment_argv'], [interp, '-I', '-B', os.path.join(rd, 'tools/launch_episode.py'), os.path.join(rd, 'inputs/LAUNCH.json')])
        self.assertEqual(plan['launch']['experiment_argv_unstaged'], [])
        cand = common.read_json(self.release['manifest_path'])
        self.assertEqual(plan['experiment']['tools']['launch_episode']['sha256'], cand['tools']['launch_episode']['sha256'])
        self.assertEqual(plan['experiment']['files']['LAUNCH.json']['sha256'], common.sha256_file(self.launch_file))
        self.assertEqual(rc['experiment_env']['PATH'], os.path.join(rd, 'bin') + ':/usr/bin:/bin')
        self.assertIn(self.global_stop, bc['stop_paths'])
        self.assertIn(os.path.join(rd, 'STOP'), bc['stop_paths'])
        self.assertEqual(rc['preflight']['file_sha256'][os.path.join(rd, 'tools/launch_episode.py')], cand['tools']['launch_episode']['sha256'])
        self.assertEqual(lp.verify_staged(plan), [])

    def test_explicit_experiment_refusals(self):
        bad = os.path.join(self.root, 'launch_v2-mod.py')
        with open(self.tools['launch_episode'], 'rb') as f, open(bad, 'wb') as g:
            g.write(f.read() + b'# modified\n')
        cases = [
            (dict(tool_sources=dict(self.tools, launch_episode=bad)), 'trusted pin'),
            (dict(experiment=dict(self.exp, tools=['curl'])), 'not a stage tool of the build'),
            (dict(experiment=dict(self.exp, tools=['runner'])), 'not a stage tool of the build'),
            (dict(experiment=dict(self.exp, argv=['{interpreter}', '/usr/bin/curl'])), 'name only staged files'),
            (dict(experiment=dict(self.exp, argv=['/usr/bin/env', '{tool:launch_episode}'])), 'staged executable'),
            (dict(experiment=dict(self.exp, argv=['{interpreter}', '{tool:nope}'])), 'unknown or unstaged token'),
            (dict(experiment=dict(self.exp, env={'X': '{secret}'})), 'unknown or unstaged token'),
            (dict(stop_paths=['relative/STOP']), 'absolute'),
        ]
        for i, (kw, why) in enumerate(cases):
            self.refused(self.prep('r%d' % i, **kw), why, name='r%d' % i)


class BoundaryTests(P3Fixture):
    def test_valid_boundary(self):
        plan = self.prep()
        bv = self.boundary(plan)
        self.assertEqual(bv['verdict'], 'VERIFIED', bv['checks'])
        self.assertEqual(bv['spec_sha256'], core.specmod.spec_sha256(self.spec))
        self.assertEqual(bv['execution_status'], 'NOT_EXECUTION_VERIFIED')

    def test_boundary_refusals(self):
        plan = self.prep()
        open(self.global_stop, 'w').close()
        self.assertEqual(self.failed(self.boundary(plan)), {'stop'})
        os.remove(self.global_stop)
        with mock.patch.object(lp, 'measure_interpreter', return_value={'realpath': '/usr/bin/other', 'sha256': '0' * 64}):
            self.assertEqual(self.failed(self.boundary(plan)), {'interpreter'})
        self.assertIn('guard_config_and_policy', self.failed(self.boundary(plan, policy=am.default_policy(tamper=lambda p: p.update(invariants=[])))))
        self.assertIn('environment', self.failed(self.boundary(plan, environment=core.env(n_nodes=3))))
        with open(os.path.join(self.release['bin_dir'], 'arena-gate'), 'ab') as f:
            f.write(b'x')
        self.assertIn('build', self.failed(self.boundary(plan)))

    def test_staged_file_changed(self):
        plan = self.prep()
        p = os.path.join(plan['run_dir'], 'inputs', 'LAUNCH.json')
        os.chmod(os.path.dirname(p), 0o700)
        os.chmod(p, 0o600)
        with open(p, 'a') as f:
            f.write(' ')
        self.assertIn('staged', self.failed(self.boundary(plan)))

    def test_unguarded_or_implicit_plans_never_pass(self):
        for i, kw in enumerate((dict(guarded=False), dict(experiment=None, expected=None))):
            plan = self.prep('u%d' % i, **kw)
            self.assertEqual(plan['status'], 'PREPARED')
            self.assertIn('guarded_explicit', self.failed(self.boundary(plan)))

    def test_plan_unreadable_or_moved(self):
        self.assertEqual(lp.verify_boundary(os.path.join(self.root, 'none.json'), self.release, self.policy, self.e, self.store)['verdict'],
                         'NOT_VERIFIED')
        plan = self.prep()
        moved = os.path.join(self.root, 'PLAN-copy.json')
        with open(self.plan_path(plan), 'rb') as f, open(moved, 'wb') as g:
            g.write(f.read())
        self.assertEqual(lp.verify_boundary(moved, self.release, self.policy, self.e, self.store)['verdict'], 'FAILED')


class AdmissionAndLifecycleTests(P3Fixture):
    def admit(self, plan, **kw):
        a = dict(safety_policy_record=self.policy, safety_store=self.store, launch=self.launch(plan), store=self.root)
        a.update(kw)
        return admission.admit(self.e, self.p, self.spec, None, mode='FACTORY', **a)

    def backend(self, plan, scenario=None, kube=None, **kw):
        state = os.path.join(plan['run_dir'], 'state')
        clock = {'t': 0.0}
        self.runner = None

        def popen(argv, **k):
            self.popen_calls.append((argv, k))
            self.runner = FakeRunner(state, scenario or {})
            return self.runner

        def kill(pid, sig):
            self.signals.append(sig)
            if sig == signal.SIGINT and self.runner:
                self.runner.sigint = True

        def sleep(s):
            clock['t'] += s
            if kw.get('stop_after') is not None and clock['t'] >= kw['stop_after']:
                open(self.global_stop, 'w').close()

        self.popen_calls, self.signals = [], []
        self.kube = kube or FakeKubectl(present=lambda: self.runner is not None and self.runner.returncode is None)
        return ae.GuardedArenaBackend(self.plan_path(plan), self.release, self.policy, self.e, self.store,
                                      os.path.join(self.root, 'WRITER.lock'), kubectl=self.kube, stop_paths=[self.global_stop],
                                      **({'evidence_reader': kw['reader']} if 'reader' in kw else {}), popen=popen,
                                      clock=lambda: clock['t'], sleep=sleep, kill=kill, killpg=lambda pid, sig: self.signals.append(('pg', sig)),
                                      subreaper=kw.get('subreaper', lambda: True), children=kw.get('children', lambda: []),
                                      reap=lambda pid: None, world_access=kw.get('world_access'))

    def run_(self, plan, backend, adm=None, inputs='auto', name='lc'):
        fi = {'policy': self.policy, 'policy_store': self.store, 'launch': self.launch(plan)} if inputs == 'auto' else inputs
        r = lifecycle.Run(self.spec, os.path.join(self.root, name), backend, ae.verdict_for(self.expected), remediation.Policy(),
                          execution_mode='FACTORY', factory_inputs=fi)
        return r.execute(self.e, adm or self.admit(plan))

    def test_admission_runtime_guard_binding(self):
        plan = self.prep()
        a = self.admit(plan)
        st = {p['id']: p['status'] for p in a['mode_decision']['execution_safety']['prerequisites']}
        self.assertEqual(st, {'safety_policy': 'VERIFIED', 'runtime_guard_binding': 'VERIFIED', 'step_wallclock': 'VERIFIED'})
        self.assertEqual(a['mode_decision']['execution_admission'], 'ADMISSIBLE')
        self.assertEqual([f['check'] for f in a['mode_decision']['scientific_findings']], ['contract.family'])
        self.assertEqual(a['verdict'], 'SCIENTIFICALLY_UNSUPPORTED', 'legacy verdict unchanged')
        b = self.admit(plan, launch=None)
        self.assertEqual(b['mode_decision']['execution_admission'], 'INADMISSIBLE')
        other = core.mk_spec(self.e, core.small_profile(), mode=False, seed=9)
        es = admission.execution_safety(other, self.e, self.policy, self.store, self.launch(plan))
        self.assertEqual({p['id']: p['status'] for p in es['prerequisites']}['runtime_guard_binding'], 'FAILED')

    def test_full_factory_run_offline(self):
        plan = self.prep()
        be = self.backend(plan)
        rec = self.run_(plan, be)
        self.assertEqual(rec['outcome'], 'COMPLETE', (rec.get('admission_gate'), rec.get('phases')))
        self.assertEqual(rec['admission_gate']['trusted_execution_safety'], 'VERIFIED')
        self.assertEqual(len(self.popen_calls), 1)
        argv, kw = self.popen_calls[0]
        self.assertEqual(argv, plan['launch']['runner_argv'])
        self.assertTrue(kw['start_new_session'])
        self.assertEqual(rec['verdict']['verdict'], 'VALID_EXECUTION')
        self.assertEqual(rec['verdict']['fault_manifestation'], 'OBSERVED')
        self.assertEqual(rec['cleanup']['status'], 'CLEAN')
        self.assertEqual(rec['phases']['FAULT_INJECTION']['status'], 'OK')
        self.assertEqual(rec['remediation']['result']['status'], 'NOT_PERFORMED')
        self.assertTrue(all(c[0] == 'get' for c in self.kube.calls))
        self.assertEqual(self.signals, [])

    class WorldAccess:
        """local_env.WorldRbac's interface: poll(namespace) -> event or None, teardown(namespace) -> {status}."""

        def __init__(self, teardown_status='VERIFIED', poll_raises=False):
            self.polls, self.teardowns, self.status, self.raises = [], [], teardown_status, poll_raises

        def poll(self, ns):
            self.polls.append(ns)
            if self.raises:
                raise RuntimeError('kubectl vanished')
            return {'event': 'WORLD_RBAC_APPLIED', 'namespace': ns, 'postgres_pod': 'db-1'} if len(self.polls) == 1 else None

        def teardown(self, ns):
            self.teardowns.append(ns)
            return {'status': self.status, 'reason': 'test', 'remaining': [] if self.status == 'VERIFIED' else ['role/x']}

    def test_the_world_rbac_is_granted_while_the_runner_runs_and_removed_in_a_verified_cleanup(self):
        plan = self.prep()
        wa = self.WorldAccess()
        be = self.backend(plan, world_access=wa)
        rec = self.run_(plan, be)
        self.assertEqual(rec['cleanup']['status'], 'CLEAN')
        self.assertTrue(wa.polls and set(wa.polls) == {be.namespace}, 'polled on the supervision loop, for the episode namespace')
        self.assertEqual(wa.teardowns, [be.namespace], 'removed once, at cleanup')
        self.assertEqual(rec['cleanup']['world_rbac']['status'], 'VERIFIED')
        summary = common.read_json(os.path.join(plan['run_dir'], 'state', 'STAGE-SUMMARY.json'))
        self.assertIn('WORLD_RBAC_APPLIED', [e['kind'] for e in summary['backend_events']], 'the grant is sealed evidence')

    def test_a_postgres_restart_during_the_episode_is_regranted_on_the_run_path(self):
        """The run path with the real local_env.WorldRbac on the FactoryHost fake (a Factory-topology local cluster):
        PostgreSQL is a Deployment, so a restart gives its pod a new name. The supervision loop re-grants exec for the new
        pod; between the restart and the re-grant the executor cannot exec into the new pod and the Engine's world record
        still names the old (gone) one, so terminate_db_connections is refused, never widened; the cleanup removes the
        world RBAC, VERIFIED."""
        import test_local_env as tle
        from factory import local_env as le
        from factory.connector import engine
        fx = tle.FactoryBase('setUp')
        fx.setUp()
        self.addCleanup(fx.tearDown)
        fx.up_factory()
        fx.host.now = tle.NOW + 30
        plan = self.prep()
        ns = fi.episode_namespace(EP)
        c = fx.host.clusters['odys-local']
        worlds = os.path.join(fx.home, 'connector', 'worlds')
        old, new, pod = 'orders-db-7c9f8d6b5-x2k4q', 'orders-db-7c9f8d6b5-new01', tle.LocalEnv.pod

        def can_exec(pod):
            return fx.host._can_i(c, ['create', 'pods/' + pod, '--subresource=exec', '-n', ns, '--as', le.EXECUTOR_SUBJECT])[1].strip()

        def bound():
            return ((engine.world_binding(worlds, ns) or {}).get('postgres') or {}).get('pod')
        seen, turn = [], [0]

        def world_step():                 # the world as the runner's executor shapes it, one supervision turn at a time
            turn[0] += 1
            if turn[0] == 1:
                tle.LocalEnv.world(fx, ns=ns, pods=[pod('checkout-5d8f-abcde', 'checkout', postgres=False), pod(old, 'orders-db')])
            elif turn[0] == 3:            # the PostgreSQL pod is restarted by its Deployment: a new name
                c['world_pods'][ns] = [pod('checkout-5d8f-abcde', 'checkout', postgres=False), pod(new, 'orders-db')]
                seen.append(('restarted', can_exec(new), can_exec(old), bound()))
            elif turn[0] == 4:
                seen.append(('regranted', can_exec(new), can_exec(old), bound()))
        wa = le.WorldRbac(fx.home, sh=fx.host, interval_s=0, env={}, apply_kw={'now': tle.NOW + 30, 'which': tle.all_tools})
        be = self.backend(plan, world_access=wa)
        made = be._popen

        def popen(argv, **k):
            r = made(argv, **k)
            r.left, inner = 5, r.poll
            r.poll = lambda: (world_step(), inner())[1]
            return r
        be._popen = popen
        rec = self.run_(plan, be)
        self.assertEqual(seen, [('restarted', 'no', 'yes', old), ('regranted', 'yes', 'no', new)],
                         'between the restart and the re-grant: no exec on the new pod, the Engine bound to the gone one')
        applied = [e['data']['postgres_pod'] for e in be.events if e['kind'] == 'WORLD_RBAC_APPLIED']
        self.assertEqual(applied, [old, new], 'granted once the world exists, re-granted for the replacement pod only')
        self.assertEqual((rec['cleanup']['status'], rec['cleanup']['world_rbac']['status']), ('CLEAN', 'VERIFIED'))
        self.assertEqual([r for gns, r in c.get('grants', []) if gns == ns], [], 'the cleanup removed every grant in the world')
        self.assertIsNone(engine.world_binding(worlds, ns), 'and the world record the Engine reads')

    def test_an_unverified_world_rbac_removal_is_not_a_clean_cleanup(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, world_access=self.WorldAccess('NOT_VERIFIED', poll_raises=True)))
        self.assertEqual(rec['cleanup']['status'], 'CLEANUP_UNKNOWN')
        self.assertEqual(rec['cleanup']['world_rbac']['remaining'], ['role/x'])
        self.assertTrue(os.path.isfile(rec['cleanup']['escalation']))

    def test_no_runner_no_world_rbac(self):
        plan = self.prep()
        wa = self.WorldAccess()
        self.run_(plan, self.backend(plan, kube=FakeKubectl(present=True), world_access=wa))
        self.assertEqual((wa.polls, wa.teardowns), ([], []), 'nothing started: nothing granted, nothing to remove')

    def test_factory_refusals_start_nothing(self):
        plan = self.prep()
        be = self.backend(plan)
        self.assertEqual(self.run_(plan, be, inputs=None, name='a')['outcome'], 'REFUSED')
        self.assertEqual(self.run_(plan, core.FakeBackend(), name='b')['outcome'], 'REFUSED', 'no unguarded fallback')
        self.assertEqual(self.run_(plan, be, adm=self.admit(plan, launch=None), name='c')['outcome'], 'REFUSED')
        forged = copy.deepcopy(self.admit(plan, launch=None))
        md = forged['mode_decision']
        md.update(execution_admission='ADMISSIBLE', blocking_causes=[], execution_safety={'verdict': 'VERIFIED', 'prerequisites': [
            {'id': k, 'status': 'VERIFIED'} for k in admission.EXECUTION_SAFETY_PREREQUISITES]})
        rec = self.run_(plan, be, adm=common.stamp({k: v for k, v in forged.items() if k != 'content_sha256'}),
                        inputs={'policy': self.policy, 'policy_store': self.store, 'launch': None}, name='d')
        self.assertEqual(rec['outcome'], 'REFUSED', 'a forged VERIFIED record without a verifiable launch never runs')
        open(self.global_stop, 'w').close()
        self.assertEqual(self.run_(plan, be, name='e')['outcome'], 'REFUSED')
        self.assertEqual(self.popen_calls, [])

    def test_writer_lock_held(self):
        plan = self.prep()
        fd = os.open(os.path.join(self.root, 'WRITER.lock'), os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            rec = self.run_(plan, self.backend(plan))
        finally:
            os.close(fd)
        self.assertEqual((rec['outcome'], rec['cleanup']['status']), ('FAILED', 'NOT_STARTED'))
        self.assertEqual(self.popen_calls, [], 'no second writer starts')
        self.assertFalse(os.path.lexists(os.path.join(self.root, ae.WRITER_HOLDER)), 'a lock it did not take names no holder')

    def test_writer_holder_names_this_run_while_the_lock_is_held(self):
        """INTERFACES §3: right after the backend takes WRITER.lock it writes WRITER-HOLDER.json (0600, atomic) naming its own
        pid, episode, namespace and run dir; the record is gone once the lock is released."""
        plan = self.prep()
        be = self.backend(plan)
        seen = []
        popen = be._popen

        def popen_and_look(argv, **k):
            path = os.path.join(self.root, ae.WRITER_HOLDER)
            seen.append((common.read_json(path), os.stat(path).st_mode & 0o777))
            return popen(argv, **k)
        be._popen = popen_and_look
        rec = self.run_(plan, be)
        self.assertEqual(rec['outcome'], 'COMPLETE', rec.get('phases'))
        (doc, mode), = seen
        self.assertEqual(mode, 0o600)
        self.assertEqual(doc['schema'], 'odys.factory.writer-holder.v1')
        self.assertEqual((doc['pid'], doc['episode_id'], doc['namespace'], doc['run_dir']),
                         (os.getpid(), EP, 'arena-' + EP, plan['run_dir']))
        self.assertRegex(doc['acquired_at'], r'^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$')
        self.assertFalse(os.path.lexists(os.path.join(self.root, ae.WRITER_HOLDER)), 'removed at release')
        self.assertEqual([n for n in os.listdir(self.root) if n.startswith(ae.WRITER_HOLDER)], [], 'no temporary left behind')

    def test_a_stale_holder_record_is_replaced(self):
        plan = self.prep()
        path = os.path.join(self.root, ae.WRITER_HOLDER)
        with open(path, 'w') as f:
            json.dump({'schema': ae.WRITER_HOLDER_SCHEMA, 'pid': 1, 'episode_id': 'ep-old', 'namespace': 'arena-ep-old'}, f)
        be = self.backend(plan)
        seen = []
        popen = be._popen
        be._popen = lambda argv, **k: (seen.append(common.read_json(path)), popen(argv, **k))[1]
        self.run_(plan, be)
        self.assertEqual(seen[0]['episode_id'], EP)
        self.assertFalse(os.path.lexists(path))

    def test_namespace_already_present(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, kube=FakeKubectl(present=True)))
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertEqual(self.popen_calls, [])

    def test_stop_during_run_sends_one_sigint(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, scenario={'hang': True}, stop_after=5))
        self.assertEqual(self.signals.count(signal.SIGINT), 1)
        self.assertEqual(rec['phases']['BASELINE']['stage']['runner_result'], 'STOPPED')
        self.assertNotEqual(rec['verdict'].get('verdict'), 'VALID_EXECUTION')

    def test_monitor_loss_is_invalid(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, scenario={'runner_result': 'STOPPED', 'guard_outcome': 'GUARD_LOST', 'cleanup_verified': False}))
        self.assertEqual(rec['verdict']['execution_validity'], 'INVALID')
        self.assertEqual(rec['outcome'], 'FAILED', 'an unverified cleanup is never a COMPLETE run')
        self.assertEqual(rec['cleanup']['status'], 'CLEANUP_UNKNOWN')

    def test_failed_cleanup_is_escalated(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, scenario={'ns_after': True}, kube=FakeKubectl(present=lambda: self.runner is not None)))
        self.assertEqual((rec['outcome'], rec['cleanup']['status']), ('FAILED', 'FAILED_CLEANUP'))
        esc = common.read_json(rec['cleanup']['escalation'])
        self.assertIn('backend never deletes', esc['action_required'])

    def test_missing_evidence_is_not_invented(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, scenario={'barrier': None, 'result': False, 'guard': False, 'executor': False}))
        self.assertEqual(rec['phases']['FAULT_INJECTION']['steps']['a']['status'], 'UNKNOWN')
        self.assertEqual(rec['phases']['RECOVERY_EVALUATION']['sealed']['status'], 'NOT_SEALED')
        self.assertEqual(rec['verdict']['verdict'], 'INCONCLUSIVE')
        self.assertEqual(rec['outcome'], 'FAILED')

    def test_barrier_refused_means_not_injected(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan, scenario={'barrier': ['WAITING', 'REFUSED'], 'runner_result': 'STOPPED'}))
        self.assertEqual(rec['phases']['FAULT_INJECTION']['steps']['a']['status'], 'NOT_INJECTED')
        self.assertEqual(rec['verdict']['execution_validity'], 'INVALID')

    def test_wall_bound_stops_the_runner(self):
        plan = self.prep()
        th = common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))['thresholds']
        be = self.backend(plan, scenario={'hang': True})
        be._sleep = lambda s, _c=be._clock: None
        t = {'v': 0.0}
        be._clock = lambda: t.__setitem__('v', t['v'] + th['wall_clock_s']) or t['v']
        self.run_(plan, be)
        self.assertIn(signal.SIGINT, self.signals)

    def test_remediation_requires_separate_authorization(self):
        self.spec = core.mk_spec(self.e, core.small_profile(), mode=True)
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan))
        self.assertIn(rec['outcome'], ('REFUSED', 'FAILED'))
        self.assertEqual(self.popen_calls, [])

    def test_tampered_seal_is_invalid(self):
        plan = self.prep()
        rec = self.run_(plan, self.backend(plan))
        sealed = rec['evidence']['sealed']
        p = os.path.join(sealed['stage_dir'], 'RESULT.json')
        with open(p, 'a') as f:
            f.write(' ')
        self.assertEqual(ae.independent_verdict(sealed)['verdict'], 'INVALID')


if __name__ == '__main__':
    unittest.main(verbosity=2)
