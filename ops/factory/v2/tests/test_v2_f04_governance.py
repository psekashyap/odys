"""F04-BOUNDED-LOCK governance (f04_governance; review LIFT-F04-DRAFT-REVIEW MAJOR-1). Offline, stdlib unittest, SYNTHETIC:
no cluster, no fault, no real runner. Every lift, decision, release, scope and plan here is an OFFLINE TEST FIXTURE in a
temporary scratch store (test_v2_f04_activation helpers); nothing touches ~/factory-store.

Covered: forged / contradictory decisions; wrong or stale release and cluster; lab scope; one launch per adopted lift
(durable, O_EXCL, concurrency-safe, counted even when the GO or the episode fails, or the process crashes); the
prepared-input re-check (lock_rows, hold, lock timeout, edge policy, invocation, approval env, pinned files); no other
family, compound or mode can use the lift.

  python3 -I -B ops/factory/v2/tests/test_v2_f04_governance.py
"""
import hashlib
import json
import multiprocessing
import os
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import campaign as cm, common, f04_governance as G, factory_episode as fe, family_inputs as fi, planner as pl  # noqa: E402
from v2.rules import f04_bounded_lock as F4, lift  # noqa: E402
import test_v2_f04_activation as t4  # noqa: E402

OP = t4.OPERATOR
ENV_LIVE = {'context': 'kind-odys-factory', 'cluster': {'uid': 'uid-1'}}


def sha(path):
    with open(path, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def spec_f04(seed=7, family='F04', steps=None):
    return {'seed': seed, 'steps': steps if steps is not None else [{'family': family, 'step_id': 'a'}]}


def world(seed=7, rev='a' * 40, lt=F4.LOCK_TIMEOUT_MS, retry=0, timeout=2010, edges=True):
    wo = {'schema': F4.OVERRIDES_SCHEMA, 'lock_timeouts': [{'datastore': 'ds-001', 'lock_timeout_ms': lt}]}
    if edges:
        wo['edge_policies'] = {'rule': F4.EDGE_POLICY_RULE, 'edges': [{'from': 'svc-1', 'to': 'svc-2', 'retry_count': retry,
                                                                       'timeout_ms': timeout}]}
    return {'seed': seed, 'generator_sha': rev, 'world_overrides': wo}


def make_plan(root, seed=7, params=None, argv=None, env_op=OP, faults=None, wld=None, name='run', route=fi.F04_PG_ROUTE):
    """An OFFLINE TEST FIXTURE prepared F04 plan: PLAN.json (runner_config_sha256, staged pins), config/RUNNER.json, inputs/targets.json."""
    run = os.path.join(root, name)
    os.makedirs(os.path.join(run, 'config'))
    os.makedirs(os.path.join(run, 'inputs'))
    tp = os.path.join(run, 'inputs', 'targets.json')
    f = faults if faults is not None else {F4.ACTUATOR: {'params': params if params is not None else
                                                         {'hold_ms': F4.HOLD_MS, 'lock_rows': F4.LOCK_ROWS}, 'ref': 'target/svc-001'}}
    with open(tp, 'w') as fh:
        json.dump({'episode': {'faults': f, 'world': wld if wld is not None else world(seed)}}, fh)
    ep = 'ep-' + 'f' * 20
    bp = os.path.join(run, 'config', 'BARRIER.json')
    with open(bp, 'w') as fh:   # the guard-first startup barrier config carries the executor argv (launch_prep guarded=True)
        json.dump({'experiment_argv': argv if argv is not None else [os.path.join(run, 'bin', 'arena-gate'), 'factory-run', 'E2', ep,
                                                                     str(seed), F4.ACTUATOR]}, fh)
    rc = {'experiment_argv': ['/usr/bin/python3', '-I', '-B', os.path.join(run, 'tools', 'startup_barrier.py'), bp, sha(bp)],
          'experiment_env': {fi.F04_APPROVAL_ENV: env_op, 'ARENA_QUALIFY_TARGETS': tp}, 'live': True,
          'operator_go': os.path.join(run, fe.OPERATOR_GO), 'step': 'S'}
    if route is not None:
        rc['experiment_env'][fi.F04_PG_ROUTE_ENV] = route
    rcp = os.path.join(run, 'config', 'RUNNER.json')
    with open(rcp, 'w') as fh:
        json.dump(rc, fh)
    plan = {'runner_config_sha256': sha(rcp), 'expected_episode': {'episode_id': ep, 'episode_seed': seed},
            'staged': {'inputs/targets.json': {'sha256': sha(tp)}, 'config/BARRIER.json': {'sha256': sha(bp)}},
            'run_dir': run, 'status': 'PREPARED'}
    pp = os.path.join(run, 'PLAN.json')
    with open(pp, 'w') as fh:
        json.dump(plan, fh)
    return pp


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.store = os.path.join(self.tmp.name, 'store')
        os.makedirs(os.path.join(self.store, 'approved'))
        self.approved = os.path.join(self.store, 'approved')
        self.root = os.path.join(self.tmp.name, 'runs')
        os.makedirs(self.root)

    def tearDown(self):
        for d, ds, fs in os.walk(self.tmp.name):
            for x in ds + fs:
                try:
                    os.chmod(os.path.join(d, x), 0o755)
                except OSError:
                    pass
        self.tmp.cleanup()

    def act(self):
        return fi.f04_activation(self.approved)

    def assert_refused(self, rx=None):
        op, why = self.act()
        self.assertIsNone(op)
        self.assertTrue(why)
        if rx:
            self.assertRegex(' '.join(why), rx)
        return why


class DecisionSemantics(Base):
    def test_the_exact_script_30_text_activates(self):
        t4.adopt_fixture(self.store)
        self.assertEqual(self.act(), (OP, []))

    def test_forged_or_contradictory_decisions_refuse(self):
        base = t4.decision_text()
        variants = {
            'not adopt': base.replace('I adopt rule', 'I do NOT adopt rule'),
            'unlimited': base.replace('for ONE F04 E2 episode', 'for UNLIMITED F04 E2 episodes'),
            'lock_rows 100': base.replace('lock_rows 1,', 'lock_rows 100,'),
            'hold 300 s': base.replace('hold <= 240 s', 'hold <= 300 s'),
            'another cluster': base.replace('on kind-odys-factory', 'on kind-other'),
            'E5': base.replace('ONE F04 E2 episode', 'ONE F04 E5 episode'),
            'two attempts': base.replace('one attempt on a fresh seed', 'two attempts'),
            'extra line': base + 'and also F02.\n',
            'prefix line': 'NOTE\n' + base,
            'no trailing newline': base.rstrip('\n'),
            'another release': t4.decision_text(rel='b' * 7),
            'another candidate': t4.decision_text(cand_sha='c' * 64),
            'another package': t4.decision_text(dossier_sha='d' * 64),
            'another rule': t4.decision_text(rule_sha='1' * 64),
            'upper-case operator': t4.decision_text(operator='Example-owner'),
            'bad timestamp': t4.decision_text(utc='2026-13-45T99:99:99Z'),
            'lock timeout 4000': base.replace('LOCK_TIMEOUT_MS = 400 ', 'LOCK_TIMEOUT_MS = 4000 '),
            'CRLF line ends (review 2 MINOR-1)': base.replace('\n', '\r\n'),
            'lone CR (review 2 MINOR-1)': base.replace('\n', '\r', 1),
            'non-ASCII digit in the timestamp (review 2 MINOR-1)': base.replace('2026-11-12', '\u0662026-11-12'),
            'operator not the release/scope operator (review 2 MINOR-2)': t4.decision_text(operator='mallory'),
        }
        for name, text in variants.items():
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                t4.adopt_fixture(self.store, decision=text)
                self.assert_refused()

    def test_decision_problems_rejects_non_text(self):
        op, why = G.decision_problems(None, t4.FIXTURE_CANDIDATE, t4.FIXTURE_CANDIDATE_SHA, t4.FIXTURE_DOSSIER_SHA)
        self.assertIsNone(op)
        self.assertTrue(why)


class AuthorityBinding(Base):
    def test_stale_lift_after_another_release_is_installed(self):
        t4.adopt_fixture(self.store)
        self.assertEqual(self.act(), (OP, []))
        other = dict(t4.FIXTURE_CANDIDATE, source={'revision': 'e' * 40, 'tree': 'f' * 40})
        t4.write_ro(os.path.join(self.store, 'releases', 'CANDIDATE.json'), json.dumps(other, sort_keys=True))
        self.assert_refused('not exactly the F04-BOUNDED-LOCK decision text for the installed release')

    def test_release_authorization_is_required_and_bound(self):
        cases = {
            'expired': lambda r: r.update(expires_at=t4.ISO(time.time() - 60)),
            'other cluster': lambda r: r['cluster'].update(context='kind-other'),
            'other candidate': lambda r: r['release'].update(candidate_sha256='0' * 64),
            'not human': lambda r: r.update(operator_is_human=False),
            'not FACTORY_LAB': lambda r: r.update(assurance_profile='INDEPENDENT_REBUILD'),
        }
        for name, edit in cases.items():
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                t4.adopt_fixture(self.store)
                t4.govern_fixture(self.store, release_edit=edit)
                self.assert_refused('FACTORY_LAB authorization')
        self.tearDown()
        self.setUp()
        t4.adopt_fixture(self.store)
        os.chmod(self.approved, 0o700)
        os.remove(os.path.join(self.approved, 'LAB-RELEASE-fixture-release-FIXTURE.json'))
        self.assert_refused('FACTORY_LAB authorization')

    def test_lab_scope_is_required_and_bound(self):
        for name, edit in {'expired': lambda s: s.update(expires_at=t4.ISO(time.time() - 1)),
                           'other cluster': lambda s: s['cluster'].update(context='kind-other'),
                           'no expiry': lambda s: s.pop('expires_at')}.items():
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                t4.adopt_fixture(self.store)
                t4.govern_fixture(self.store, scope_edit=edit)
                self.assert_refused('lab scope')

    def test_live_environment_must_be_the_authorized_cluster(self):
        t4.adopt_fixture(self.store)
        cand, csha = G.installed_release(self.store)
        with mock.patch('v2.release_proof.lab_authorization_problems', lambda *a: []):
            self.assertEqual(G.authority_problems(self.store, cand, csha, time.time(), environment=ENV_LIVE), [])
            self.assertTrue(G.authority_problems(self.store, cand, csha, time.time(),
                                                 environment={'context': 'kind-odys-factory', 'cluster': {'uid': 'uid-OTHER'}}))
            self.assertTrue(G.authority_problems(self.store, cand, csha, time.time(),
                                                 environment={'context': 'kind-other', 'cluster': {'uid': 'uid-1'}}))
        # without the mock the fixture authorization is not a full release_proof record: refused (fail closed)
        self.assertTrue(G.authority_problems(self.store, cand, csha, time.time(), environment=ENV_LIVE))


class PreparedInputs(Base):
    def setUp(self):
        super().setUp()
        t4.adopt_fixture(self.store)
        self.cand = t4.FIXTURE_CANDIDATE

    def lp(self, pp, spec=None, op=OP):
        return G.launch_problems(pp, spec or spec_f04(), op, self.cand)

    def test_the_bounded_lane_passes(self):
        self.assertEqual(self.lp(make_plan(self.root)), [])

    def test_wrong_parameters_refuse(self):
        ep = 'ep-' + 'f' * 20
        cases = {
            'lock_rows 2': dict(params={'hold_ms': F4.HOLD_MS, 'lock_rows': 2}),
            'hold 300 s': dict(params={'hold_ms': 300000, 'lock_rows': 1}),
            'extra param': dict(params={'hold_ms': F4.HOLD_MS, 'lock_rows': 1, 'x': 1}),
            'lock timeout 500': dict(wld=world(lt=500)),
            'no lock timeouts': dict(wld={'seed': 7, 'generator_sha': 'a' * 40, 'world_overrides': {'schema': F4.OVERRIDES_SCHEMA}}),
            'edge retries': dict(wld=world(retry=1)),
            'edge timeout': dict(wld=world(timeout=5000)),
            'world seed': dict(wld=world(seed=8)),
            'world release': dict(wld=world(rev='9' * 40)),
            'E5': dict(argv=['/x/arena-gate', 'factory-run', 'E5', ep, '7', F4.ACTUATOR]),
            'second fault': dict(argv=['/x/arena-gate', 'factory-run', 'E2', ep, '7', F4.ACTUATOR, 'F-POD-CRASH']),
            'other seed in argv': dict(argv=['/x/arena-gate', 'factory-run', 'E2', ep, '8', F4.ACTUATOR]),
            'other operator env': dict(env_op='someone-else'),
            'no operator env': dict(env_op=''),
            'two faults in targets': dict(faults={F4.ACTUATOR: {'params': {'hold_ms': F4.HOLD_MS, 'lock_rows': 1}},
                                                  'F-POD-CRASH': {'params': {'crash_count': 1}}}),
        }
        for i, (name, kw) in enumerate(cases.items()):
            with self.subTest(name):
                self.assertTrue(self.lp(make_plan(self.root, name='r%d' % i, **kw)), name)

    def test_pg_route_must_be_the_port_forward(self):
        # F04-LIVE-2026-11-13-R2-INVALID: the r2 staged env had ARENA_EPISODE_PG_ROUTE '' (ClusterIP from the host)
        for i, (name, route) in enumerate((('r2 empty route', ''), ('route key absent', None), ('unknown route', 'hostroute'),
                                           ('case variant', 'PortForward'))):
            with self.subTest(name):
                why = self.lp(make_plan(self.root, name='pg%d' % i, route=route))
                self.assertRegex(' '.join(why), 'ARENA_EPISODE_PG_ROUTE is .* not .portforward.', name)

    def test_compound_or_other_family_spec_refuses(self):
        pp = make_plan(self.root)
        self.assertTrue(self.lp(pp, spec_f04(steps=[{'family': 'F04'}, {'family': 'F01'}])))
        self.assertTrue(self.lp(pp, dict(spec_f04(), executor_scenario='E4/v11')))
        self.assertTrue(self.lp(pp, spec_f04(family='F01')))

    def test_tampered_staged_files_refuse(self):
        pp = make_plan(self.root)
        run = os.path.dirname(pp)
        tp = os.path.join(run, 'inputs', 'targets.json')
        t = common.read_json(tp)
        t['episode']['faults'][F4.ACTUATOR]['params']['lock_rows'] = 100
        with open(tp, 'w') as f:
            json.dump(t, f)
        self.assertRegex(' '.join(self.lp(pp)), 'not a pinned file')
        pp2 = make_plan(self.root, name='r2')
        with open(os.path.join(os.path.dirname(pp2), 'config', 'RUNNER.json'), 'a') as f:
            f.write(' ')
        self.assertRegex(' '.join(self.lp(pp2)), 'RUNNER.json is not the one the plan hashed')
        pp3 = make_plan(self.root, name='r3')
        bp = os.path.join(os.path.dirname(pp3), 'config', 'BARRIER.json')
        b = common.read_json(bp)
        b['experiment_argv'][2] = 'E5'
        with open(bp, 'w') as f:
            json.dump(b, f)
        self.assertRegex(' '.join(self.lp(pp3)), 'BARRIER.json does not re-hash')

    def test_an_unguarded_plan_refuses(self):
        pp = make_plan(self.root)
        run = os.path.dirname(pp)
        rcp = os.path.join(run, 'config', 'RUNNER.json')
        rc = common.read_json(rcp)
        rc['experiment_argv'] = [os.path.join(run, 'bin', 'arena-gate'), 'factory-run', 'E2', 'ep-' + 'f' * 20, '7', F4.ACTUATOR]
        with open(rcp, 'w') as f:
            json.dump(rc, f)
        p = common.read_json(pp)
        p['runner_config_sha256'] = sha(rcp)
        with open(pp, 'w') as f:
            json.dump(p, f)
        self.assertRegex(' '.join(self.lp(pp)), 'guard-first startup barrier')


class SingleUse(Base):
    def setUp(self):
        super().setUp()
        t4.adopt_fixture(self.store)

    def test_use_consumes_the_lift_everywhere_without_deleting_it(self):
        pp = make_plan(self.root)
        u = G.record_use(self.store, pp, spec_f04())
        self.assertEqual(oct(os.stat(u['path']).st_mode & 0o777), '0o444')
        self.assertTrue(os.path.exists(lift.path_for(self.approved, F4.LIFT_ID)), 'the lift record is kept')
        self.assert_refused('CONSUMED')
        self.assertEqual(cm.readiness(self.store)['F04'], 'SAFETY_BLOCKED')
        self.assertTrue(pl.hold_problems('F04', self.store))
        with self.assertRaises(fi.FamilyInputsRefused):
            fi.factory_episode_launch(os.path.join(self.root, 'x'), {'binaries': {'arena-gate': {'sha256': 'b' * 64}},
                                                                      'source': {'revision': 'c' * 40}},
                                      {}, [F4.ACTUATOR], 'E2', 'ep-a', 1, pp, 'd' * 64, 'uid-1', 'kind-x', 'http://x',
                                      approved_root=self.approved)
        with self.assertRaises(FileExistsError):
            G.record_use(self.store, make_plan(self.root, name='r2'), spec_f04())

    def test_re_adopting_the_same_decision_stays_consumed(self):
        G.record_use(self.store, make_plan(self.root), spec_f04())
        p = lift.path_for(self.approved, F4.LIFT_ID)
        os.chmod(p, 0o644)
        os.remove(p)
        t4.adopt_fixture(self.store, govern=False)   # a new lift record of the SAME decision
        self.assert_refused('CONSUMED')

    def test_unreadable_use_state_is_fail_closed(self):
        os.makedirs(G.uses_dir(self.store))
        with open(os.path.join(G.uses_dir(self.store), F4.LIFT_ID + '.junk.json'), 'w') as f:
            f.write('{not json')
        self.assert_refused('unreadable')

    def test_concurrent_uses_exactly_one_wins(self):
        pps = [make_plan(self.root, name='c%d' % i) for i in range(4)]
        ctx = multiprocessing.get_context('fork')
        q = ctx.Queue()

        def go(pp):
            try:
                G.record_use(self.store, pp, spec_f04())
                q.put('ok')
            except FileExistsError:
                q.put('exists')
        ps = [ctx.Process(target=go, args=(pp,)) for pp in pps]
        for p in ps:
            p.start()
        for p in ps:
            p.join(30)
        got = sorted(q.get(timeout=5) for _ in ps)
        self.assertEqual(got, ['exists', 'exists', 'exists', 'ok'])


class GoBoundary(Base):
    """factory_episode.authorize_runner with the non-F04 GO checks stubbed (they have their own tests)."""
    def setUp(self):
        super().setUp()
        t4.adopt_fixture(self.store)
        self.pp = make_plan(self.root)
        self.patches = [mock.patch.object(fe, 'runner_go_problems', lambda *a, **k: []),
                        mock.patch.object(pl, 'seed_go_problems', lambda *a, **k: []),
                        mock.patch('v2.release_proof.lab_authorization_problems', lambda *a: [])]
        for p in self.patches:
            p.start()

    def tearDown(self):
        for p in self.patches:
            p.stop()
        super().tearDown()

    def authorize(self, pp=None, spec=None):
        adm = {'mode_decision': {'execution_admission': 'ADMISSIBLE'}, 'verdict': 'ADMISSIBLE'}
        return fe.authorize_runner(pp or self.pp, spec or spec_f04(), ENV_LIVE, {'operator': OP}, adm, {}, self.store)

    def test_first_go_records_the_use_before_the_seed_and_the_go(self):
        order = []
        real = G.record_use

        def use(*a, **k):
            order.append('use')
            return real(*a, **k)

        with mock.patch.object(G, 'record_use', use), \
                mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: order.append('seed') or {'ok': 1}):
            path = self.authorize()
        self.assertEqual(order, ['use', 'seed'])
        go = common.read_json(path)
        self.assertEqual(go['f04_lift_use']['path'], G.use_path(self.store, sha(lift.path_for(self.approved, F4.LIFT_ID))))
        self.assert_refused('CONSUMED')

    def test_second_go_is_refused(self):
        with mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: {}):
            self.authorize()
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'CONSUMED'):
                self.authorize(make_plan(self.root, name='second', seed=9), spec_f04(seed=9))
        self.assertFalse(os.path.exists(os.path.join(self.root, 'second', fe.OPERATOR_GO)))

    def test_a_failed_seed_consumption_or_go_write_still_counts(self):
        def boom(*a, **k):
            raise pl.PlannerRefused('SYNTHETIC failure')
        with mock.patch.object(pl, 'record_go_consumption', boom):
            with self.assertRaises(fe.FactoryEpisodeRefused):
                self.authorize()
        self.assertFalse(os.path.exists(os.path.join(os.path.dirname(self.pp), fe.OPERATOR_GO)))
        self.assert_refused('CONSUMED')

    def test_a_crash_after_the_use_record_still_counts(self):
        class Crash(BaseException):
            pass

        def crash(*a, **k):
            raise Crash()
        with mock.patch.object(pl, 'record_go_consumption', crash):
            with self.assertRaises(Crash):
                self.authorize()
        self.assert_refused('CONSUMED')

    def test_wrong_inputs_at_the_go_write_nothing(self):
        bad = make_plan(self.root, name='bad', params={'hold_ms': F4.HOLD_MS, 'lock_rows': 3})
        with mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: {}):
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'lock_rows'):
                self.authorize(bad)
        self.assertFalse(os.path.lexists(G.uses_dir(self.store)), 'a refused GO consumes nothing')
        self.assertEqual(self.act(), (OP, []))

    def test_wrong_live_cluster_at_the_go_refuses(self):
        adm = {'mode_decision': {'execution_admission': 'ADMISSIBLE'}, 'verdict': 'ADMISSIBLE'}
        with mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: {}):
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'live cluster|kind-odys-factory'):
                fe.authorize_runner(self.pp, spec_f04(), {'context': 'kind-odys-factory', 'cluster': {'uid': 'uid-2'}},
                                    {'operator': OP}, adm, {}, self.store)
        self.assertEqual(self.act(), (OP, []))

    def test_smuggled_f04_in_another_spec_refuses(self):
        with mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: {}):
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'one-step F04'):
                self.authorize(spec=spec_f04(family='F01'))

    def test_non_f04_go_is_untouched(self):
        pp = make_plan(self.root, name='f01', argv=['/x/arena-gate', 'factory-run', 'E2', 'ep-' + 'f' * 20, '7', 'F-POD-CRASH'],
                       env_op='', faults={'F-POD-CRASH': {'params': {'crash_count': 1}}})
        with mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: {}):
            self.authorize(pp, spec_f04(family='F01'))
        self.assertFalse(os.path.lexists(G.uses_dir(self.store)))
        self.assertEqual(self.act(), (OP, []))


class LifecycleOwnUse(GoBoundary):
    """F04-LIVE-2026-11-13-BLOCKED: after its runner GO consumed the lift, the lifecycle gate of THAT run must still see the
    lift (its own GO-bound use record), and nothing else may. The GO is the real factory_episode.authorize_runner."""

    def go(self, pp, spec):
        with mock.patch.object(pl, 'record_go_consumption', lambda *a, **k: {}):
            return fe.authorize_runner(pp, spec, ENV_LIVE, {'operator': OP},
                                       {'mode_decision': {'execution_admission': 'ADMISSIBLE'}, 'verdict': 'ADMISSIBLE'}, {}, self.store)

    def test_original_failure_is_resolved_for_the_consuming_run_only(self):
        self.go(self.pp, spec_f04())
        run = os.path.dirname(self.pp)
        # the original failure: without the own-run binding the lifecycle saw a CONSUMED lift
        self.assert_refused('CONSUMED')
        self.assertEqual(fi.f04_activation(self.approved, own_run=run), (OP, []))
        from v2 import admission
        lifted = admission._f04_lifted({'steps': [{'family': 'F04', 'step_id': 'a'}]}, 'FACTORY', self.approved, None, own_run=run)
        self.assertEqual(list(lifted), [('SCIENTIFICALLY_UNSUPPORTED', 'a.qualification')])
        self.assertEqual(admission._f04_lifted({'steps': [{'family': 'F04', 'step_id': 'a'}]}, 'QUALIFY', self.approved, None, own_run=run),
                         {}, 'QUALIFY never sees the lift')

    def test_mismatched_episode_or_run_is_refused(self):
        self.go(self.pp, spec_f04())
        other = make_plan(self.root, name='other', seed=9)
        self.assertTrue(fi.f04_activation(self.approved, own_run=os.path.dirname(other))[1])
        u = common.read_json(G.use_path(self.store, sha(lift.path_for(self.approved, F4.LIFT_ID))))
        pj = os.path.join(os.path.dirname(self.pp), 'PLAN.json')
        plan = common.read_json(pj)
        plan['expected_episode']['episode_id'] = 'ep-' + 'e' * 20   # the run's plan now names another episode
        os.chmod(pj, 0o644)
        with open(pj, 'w') as f:
            json.dump(plan, f)
        self.assertRegex(' '.join(fi.f04_activation(self.approved, own_run=os.path.dirname(self.pp))[1]), 'CONSUMED')
        self.assertIsNotNone(G.own_use_problem(self.store, G.use_path(self.store, u['lift_sha256']), u, u['lift_sha256'],
                                               os.path.dirname(self.pp)))

    def test_forged_or_unbound_use_record_is_refused(self):
        self.go(self.pp, spec_f04())
        run = os.path.dirname(self.pp)
        lsha = sha(lift.path_for(self.approved, F4.LIFT_ID))
        forged = os.path.join(G.uses_dir(self.store), '%s.forged.json' % F4.LIFT_ID)
        with open(forged, 'w') as f:
            json.dump(dict(common.read_json(G.use_path(self.store, lsha)), run_dir='/elsewhere'), f)
        self.assertRegex(' '.join(fi.f04_activation(self.approved, own_run=run)[1]), 'CONSUMED')
        os.remove(forged)
        self.assertEqual(fi.f04_activation(self.approved, own_run=run), (OP, []))
        gp = os.path.join(run, fe.OPERATOR_GO)
        go = common.read_json(gp)
        go['f04_lift_use']['sha256'] = '0' * 64   # a GO that does not bind this use record
        os.chmod(gp, 0o644)
        with open(gp, 'w') as f:
            json.dump(go, f)
        self.assertRegex(' '.join(fi.f04_activation(self.approved, own_run=run)[1]), 'CONSUMED')

    def test_second_go_and_its_pre_go_projection_are_refused(self):
        self.go(self.pp, spec_f04())
        second = make_plan(self.root, name='second', seed=9)
        from v2 import admission
        self.assertEqual(admission._f04_lifted({'steps': [{'family': 'F04', 'step_id': 'a'}]}, 'FACTORY', self.approved, None,
                                               own_run=os.path.dirname(second)), {}, 'another run never sees the used lift')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'CONSUMED'):
            self.go(second, spec_f04(seed=9))
        self.assertFalse(os.path.exists(os.path.join(os.path.dirname(second), fe.OPERATOR_GO)))

    def test_before_the_go_an_unused_lift_is_seen_with_or_without_own_run(self):
        run = os.path.dirname(self.pp)
        self.assertEqual(fi.f04_activation(self.approved, own_run=run), (OP, []))
        self.assertEqual(fi.f04_activation(self.approved), (OP, []))


class PreGoLifecycleProjection(Base):
    """F04-LIVE-2026-11-13-BLOCKED (review MINOR-1): factory_episode.run evaluates the lifecycle gate's projection BEFORE the
    runner GO; a non-ADMISSIBLE projection refuses with authorize_runner never called (nothing consumed, nothing started)."""

    def test_run_refuses_before_the_go_when_the_lifecycle_projection_refuses(self):
        pp = make_plan(self.root)
        calls = []
        refuse = ({}, {'execution_admission': 'SCIENTIFICALLY_UNSUPPORTED', 'blocking_causes': [{'check': 'a.qualification'}]})
        with mock.patch.object(fe, 'node_image_problems', lambda *a: []), \
                mock.patch.object(fe, 'required_node_images', lambda p: []), \
                mock.patch.object(fe.admission, 'admit', lambda *a, **k: {'mode_decision': {'execution_admission': 'ADMISSIBLE'}}), \
                mock.patch.object(fe.admission, 'lifecycle_projection', lambda *a, **k: (calls.append('PROJECT'), refuse)[1]), \
                mock.patch.object(fe, 'authorize_runner', lambda *a, **k: calls.append('GO')), \
                mock.patch.object(fe.lifecycle, 'Run', lambda *a, **k: calls.append('LIFECYCLE')):
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'lifecycle admission projection .*nothing consumed'):
                fe.run(self.store, ENV_LIVE, {}, spec_f04(), {}, {}, {}, pp, os.path.join(self.root, 'lc'), kubectl=object(),
                       preflight_fn=lambda *a: {'verdict': 'VERIFIED', 'checks': []})
        self.assertEqual(calls, ['PROJECT'], 'no GO, no lifecycle: nothing consumed or started')
        self.assertFalse(os.path.lexists(G.uses_dir(self.store)))


class OnlyF04E2Factory(Base):
    def test_no_other_family_compound_or_mode_gets_the_approval_env(self):
        t4.adopt_fixture(self.store)
        cand = {'binaries': {'arena-gate': {'sha256': 'b' * 64}}, 'source': {'revision': 'c' * 40}}
        tp = os.path.join(self.tmp.name, 't.json')
        with open(tp, 'w') as f:
            json.dump({'episode': {'faults': {'F-POD-CRASH': {'params': {'crash_count': 1}}}}}, f)
        pol = {'limits': {'wallclock.episode_max_s': 1800}}
        with mock.patch('v2.safety_policy.effective_limits', lambda p: {'limits': {'wallclock.episode_max_s': 1800}}):
            out = fi.factory_episode_launch(os.path.join(self.root, 'f01'), cand, pol, ['F-POD-CRASH'], 'E2', 'ep-a', 1, tp,
                                            'd' * 64, 'uid-1', 'kind-x', 'http://x', approved_root=self.approved)
        self.assertNotIn(fi.F04_APPROVAL_ENV, out['experiment']['env'])
        self.assertEqual(out['experiment']['env'][fi.F04_PG_ROUTE_ENV], '', 'non-F04 launches keep the empty route')
        self.assertNotIn('f04_pg_route', out['admission'])
        from v2 import admission
        self.assertEqual(admission._f04_lifted({'steps': [{'family': 'F04', 'step_id': 'a'}]}, 'QUALIFY', self.approved), {})
        self.assertEqual(admission._f04_lifted({'steps': [{'family': 'F04', 'step_id': 'a'}, {'family': 'F01', 'step_id': 'b'}]},
                                               'FACTORY', self.approved), {})


if __name__ == '__main__':
    unittest.main()
