"""The F04 bounded-lock launch re-check (rules/f04_bounded_lock.launch_problems), run before the runner GO of every episode
that concerns F04 (factory_episode.runner_go_problems). Ported from the removed f04_governance tests without their lift,
decision, authority and operator parts: the staged plan must be exactly the bounded lane (lock_rows 1, hold <= 240 s,
lock_timeout_ms on every datastore, the edge policy, E2 with one fault, the port-forward route, pinned and re-hashed files,
the guard-first barrier). Offline, stdlib unittest, SYNTHETIC plans in temporary directories.

  python3 -I -B factory/tests/test_v2_f04_launch.py
"""
import hashlib
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, factory_episode as fe, family_inputs as fi, planner  # noqa: E402
from factory.rules import f04_bounded_lock as F4  # noqa: E402

EP = 'ep-' + 'f' * 20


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


def make_plan(root, seed=7, params=None, argv=None, faults=None, wld=None, name='run', route=fi.F04_PG_ROUTE):
    """A SYNTHETIC prepared F04 plan: PLAN.json (runner_config_sha256, staged pins), config/RUNNER.json, config/BARRIER.json,
    inputs/targets.json, as launch_prep.prepare(guarded=True) lays them out."""
    run = os.path.join(root, name)
    os.makedirs(os.path.join(run, 'config'))
    os.makedirs(os.path.join(run, 'inputs'))
    tp = os.path.join(run, 'inputs', 'targets.json')
    f = faults if faults is not None else {F4.ACTUATOR: {'params': params if params is not None else
                                                         {'hold_ms': F4.HOLD_MS, 'lock_rows': F4.LOCK_ROWS}, 'ref': 'target/svc-001'}}
    with open(tp, 'w') as fh:
        json.dump({'episode': {'faults': f, 'world': wld if wld is not None else world(seed)}}, fh)
    bp = os.path.join(run, 'config', 'BARRIER.json')
    with open(bp, 'w') as fh:
        json.dump({'experiment_argv': argv if argv is not None else [os.path.join(run, 'bin', 'arena-gate'), 'factory-run', 'E2', EP,
                                                                     str(seed), F4.ACTUATOR]}, fh)
    rc = {'experiment_argv': ['/usr/bin/python3', '-I', '-B', os.path.join(run, 'tools', 'startup_barrier.py'), bp, sha(bp)],
          'experiment_env': {'ARENA_QUALIFY_TARGETS': tp}, 'live': True, 'operator_go': os.path.join(run, fe.OPERATOR_GO), 'step': 'S'}
    if route is not None:
        rc['experiment_env'][fi.F04_PG_ROUTE_ENV] = route
    rcp = os.path.join(run, 'config', 'RUNNER.json')
    with open(rcp, 'w') as fh:
        json.dump(rc, fh)
    plan = {'runner_config_sha256': sha(rcp), 'expected_episode': {'episode_id': EP, 'episode_seed': seed},
            'staged': {'inputs/targets.json': {'sha256': sha(tp)}, 'config/BARRIER.json': {'sha256': sha(bp)}},
            'run_dir': run, 'status': 'PREPARED'}
    pp = os.path.join(run, 'PLAN.json')
    with open(pp, 'w') as fh:
        json.dump(plan, fh)
    return pp


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name
        self.installed = 'a' * 40                       # the build manifest revision of `odys setup` (world(rev=...) default)
        p = mock.patch.object(planner, 'installed_release_revision', lambda store_root=None: self.installed)
        p.start()
        self.addCleanup(p.stop)

    def tearDown(self):
        self.tmp.cleanup()

    def lp(self, pp, spec=None):
        return F4.launch_problems(pp, spec or spec_f04())


class PreparedInputs(Base):
    def test_the_bounded_lane_passes(self):
        self.assertEqual(self.lp(make_plan(self.root)), [])

    def test_wrong_parameters_refuse(self):
        cases = {
            'lock_rows 2': dict(params={'hold_ms': F4.HOLD_MS, 'lock_rows': 2}),
            'hold 300 s': dict(params={'hold_ms': 300000, 'lock_rows': 1}),
            'extra param': dict(params={'hold_ms': F4.HOLD_MS, 'lock_rows': 1, 'x': 1}),
            'lock timeout 500': dict(wld=world(lt=500)),
            'no lock timeouts': dict(wld={'seed': 7, 'generator_sha': 'a' * 40, 'world_overrides': {'schema': F4.OVERRIDES_SCHEMA}}),
            'edge retries': dict(wld=world(retry=1)),
            'edge timeout': dict(wld=world(timeout=5000)),
            'world seed': dict(wld=world(seed=8)),
            'no build revision': dict(wld=world(rev='')),
            'E5': dict(argv=['/x/arena-gate', 'factory-run', 'E5', EP, '7', F4.ACTUATOR]),
            'second fault': dict(argv=['/x/arena-gate', 'factory-run', 'E2', EP, '7', F4.ACTUATOR, 'F-POD-CRASH']),
            'other seed in argv': dict(argv=['/x/arena-gate', 'factory-run', 'E2', EP, '8', F4.ACTUATOR]),
            'two faults in targets': dict(faults={F4.ACTUATOR: {'params': {'hold_ms': F4.HOLD_MS, 'lock_rows': 1}},
                                                  'F-POD-CRASH': {'params': {'crash_count': 1}}}),
        }
        for i, (name, kw) in enumerate(cases.items()):
            with self.subTest(name):
                self.assertTrue(self.lp(make_plan(self.root, name='r%d' % i, **kw)), name)

    def test_the_staged_world_is_generated_on_the_installed_build_revision(self):
        """world.generator_sha must be the build manifest's revision (planner.installed_release_revision), not just any
        40-hex name: a world staged by another build is refused, and with no installed build nothing is launched."""
        self.assertEqual(self.lp(make_plan(self.root, name='same')), [])
        other = make_plan(self.root, name='other', wld=world(rev='b' * 40))
        self.assertTrue([w for w in self.lp(other) if 'installed build revision' in w], self.lp(other))
        self.installed = None
        self.assertTrue([w for w in self.lp(make_plan(self.root, name='nobuild')) if 'installed build revision' in w])
        self.installed = 'b' * 40
        self.assertEqual(self.lp(other), [])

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
        rc['experiment_argv'] = [os.path.join(run, 'bin', 'arena-gate'), 'factory-run', 'E2', EP, '7', F4.ACTUATOR]
        with open(rcp, 'w') as f:
            json.dump(rc, f)
        p = common.read_json(pp)
        p['runner_config_sha256'] = sha(rcp)
        with open(pp, 'w') as f:
            json.dump(p, f)
        self.assertRegex(' '.join(self.lp(pp)), 'guard-first startup barrier')


class RunnerGo(Base):
    """The re-check is part of the runner GO: an F04 episode, or any plan whose staged invocation names the F04 actuator,
    gets no GO unless it is the bounded lane; other families are untouched."""

    def go_why(self, pp, spec):
        return fe.runner_go_problems(pp, spec, {'cluster': {'uid': 'uid-1'}}, {}, {}, os.path.join(self.root, 'store'))

    def test_a_bad_f04_plan_gets_no_go(self):
        bad = make_plan(self.root, name='bad', params={'hold_ms': 300000, 'lock_rows': 1})
        self.assertTrue([w for w in self.go_why(bad, spec_f04()) if w.startswith('F04: ') and 'params' in w])
        good = make_plan(self.root, name='good')
        self.assertEqual([w for w in self.go_why(good, spec_f04()) if w.startswith('F04')], [])

    def test_the_actuator_smuggled_into_another_family_is_checked(self):
        pp = make_plan(self.root)
        self.assertTrue(F4.is_f04(spec_f04(family='F01'), os.path.dirname(pp)))
        self.assertTrue([w for w in self.go_why(pp, spec_f04(family='F01')) if w.startswith('F04: ')])

    def test_other_families_are_untouched_and_unreadable_counts_as_f04(self):
        pp = make_plan(self.root, argv=['/x/arena-gate', 'factory-run', 'E2', EP, '7', 'F-POD-CRASH'])
        self.assertFalse(F4.is_f04(spec_f04(family='F01'), os.path.dirname(pp)))
        self.assertEqual([w for w in self.go_why(pp, spec_f04(family='F01')) if w.startswith('F04')], [])
        empty = os.path.join(self.root, 'empty')
        os.makedirs(empty)
        self.assertTrue(F4.is_f04(spec_f04(family='F01'), empty))


if __name__ == '__main__':
    unittest.main()
