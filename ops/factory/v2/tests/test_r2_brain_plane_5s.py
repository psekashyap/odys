"""Dual-cadence R2-1b: the executor's BRAIN_5S control ARENA_BRAIN_PLANE_5S is sealed, never ambient (offline, SYNTHETIC fixtures).

- The guarded backend starts the staged runner WITHOUT an ambient ARENA_BRAIN_PLANE_5S (arena_episode.runner_env); the runner execs
  the experiment with dict(os.environ, **experiment_env), so only the sealed experiment_env (RUNNER.json, under the operator GO's
  config_sha256) can set it. OFF adds no key: an OFF launch env is byte-identical to before the patch.
- ON: a campaign plan field brain_plane_5s: true (campaign.scope_problems requires it to be literal true);
  family_inputs.factory_episode_launch(brain_plane_5s=True) writes ARENA_BRAIN_PLANE_5S=on into experiment_env. The arena-gate of
  this checkout implements the control, so no release list gates it.
"""
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import arena_episode as ae, common, family_inputs as fi  # noqa: E402
import test_v2_campaign as tc  # noqa: E402
import test_v2_factory_route as fr  # noqa: E402

KEY = 'ARENA_BRAIN_PLANE_5S'
R2 = 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad'


class Release(unittest.TestCase):
    def test_r2_candidate_is_listed_and_the_rule(self):
        self.assertFalse(hasattr(fi, 'RELEASE_BRAIN_PLANE_5S'), 'the build of this checkout implements the control')
        self.assertNotIn(KEY, fi.EMPTY_KEYS, 'OFF adds no key: OFF launch envs stay byte-identical')
        self.assertIsNone(fi.brain_plane_5s_problem(False, None))
        self.assertIsNone(fi.brain_plane_5s_problem(True, R2))
        self.assertIsNone(fi.brain_plane_5s_problem(True, '72427b77eb70b2c86df32ba21b2e254eab12db0c'))
        for bad in ('on', 1, None, 'true'):
            self.assertIn('true or false', fi.brain_plane_5s_problem(bad, R2))

    def test_runner_env_drops_only_the_ambient_control(self):
        self.assertEqual(ae.runner_env({KEY: 'on', 'PATH': '/bin', 'ARENA_OTHER': 'x'}), {'PATH': '/bin', 'ARENA_OTHER': 'x'})
        with mock.patch.dict(os.environ, {KEY: 'on'}):
            self.assertNotIn(KEY, ae.runner_env())
            self.assertIn(KEY, os.environ, 'the caller environment itself is not modified')


class FactoryLaunch(fr.FactoryRoute):
    def runner_config(self, plan):
        return common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))

    def test_off_adds_no_key_and_the_runner_starts_without_the_ambient_value(self):
        with mock.patch.dict(os.environ, {KEY: 'on'}):
            inputs, plan = self.factory_plan('amb')
            self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
            self.assertNotIn(KEY, self.runner_config(plan)['experiment_env'])
            self.assertNotIn('brain_plane_5s', inputs['admission'])
            self.factory_run(plan, self.backend(plan))
        argv, kw = self.popen_calls[0]
        self.assertEqual(argv, plan['launch']['runner_argv'])
        self.assertNotIn(KEY, kw['env'], 'the staged runner must not inherit an ambient ARENA_BRAIN_PLANE_5S')
        # what the staged runner hands the experiment: dict(os.environ, **experiment_env)
        self.assertNotIn(KEY, dict(kw['env'], **self.runner_config(plan)['experiment_env']))

    def test_on_needs_a_boolean(self):
        for i, bad in enumerate(('on', 1, None)):
            with self.assertRaisesRegex(fi.FamilyInputsRefused, 'true or false'):
                self.factory_plan('bad%d' % i, brain_plane_5s=bad)

    def test_on_is_sealed_in_the_runner_config(self):
        _, off = self.factory_plan('off')
        inputs, on = self.factory_plan('on', brain_plane_5s=True)
        self.assertEqual(on['status'], 'PREPARED', on.get('reasons'))
        self.assertEqual(self.runner_config(on)['experiment_env'][KEY], 'on')
        self.assertEqual(inputs['admission']['brain_plane_5s'], 'on')
        a, b = dict(self.runner_config(off)['experiment_env']), dict(self.runner_config(on)['experiment_env'])
        self.assertEqual(b.pop(KEY), 'on')
        a.pop('ARENA_QUALIFY_TARGETS'), b.pop('ARENA_QUALIFY_TARGETS')
        self.assertEqual({k: v.replace('/off/', '/x/') for k, v in a.items()}, {k: v.replace('/on/', '/x/') for k, v in b.items()},
                         'ON differs from OFF by exactly the sealed key')


class CampaignOption(tc.Fixture):
    def prepare_fn(self, store, env, spec, release, policy, targets, ep, seed, world, prom, run_dir, kubectl, minrc, **kw):
        self.brain = getattr(self, 'brain', []) + [kw.get('brain_plane_5s')]
        return super().prepare_fn(store, env, spec, release, policy, targets, ep, seed, world, prom, run_dir, kubectl, minrc, **kw)

    def rows(self):
        return {x['key']: x for x in self.campaign().dry_run()['episodes']}

    def test_plan_field_needs_the_approval_field(self):
        on = dict(self.item('on', 'F01'), brain_plane_5s=True)
        self.write_plan([on, self.item('off', 'F03')])
        rows = self.rows()
        self.assertTrue(any('approval field brain_plane_5s' in p for p in rows['on']['problems']), rows['on']['problems'])
        self.assertEqual(rows['off']['problems'], [])
        self.write_plan([on], {'brain_plane_5s': True})
        self.assertEqual(self.rows()['on']['problems'], [])

    def test_invalid_values_refused(self):
        for bad in ('on', 1, 'true', False):
            self.write_plan([dict(self.item('x', 'F01'), brain_plane_5s=bad)], {'brain_plane_5s': True})
            self.assertTrue(any('must be true' in p for p in self.rows()['x']['problems']), bad)
        self.write_plan([self.item('y', 'F01')], {'brain_plane_5s': 'on'})
        self.assertTrue(any('approval field brain_plane_5s' in p for p in self.rows()['y']['problems']))

    def test_approved_on_reaches_prepare_and_off_never_passes_it(self):
        self.write_plan([dict(self.item('on', 'F01'), brain_plane_5s=True), self.item('off', 'F03')], {'brain_plane_5s': True})
        st = self.campaign().run()
        self.assertEqual(self.results(st), {'on': 'PASS', 'off': 'PASS'})
        self.assertEqual(self.brain, [True, None])


class RunnerStartedEvent(fr.FactoryRoute):
    """MINOR-2: RUNNER_STARTED names the stripped ambient keys, and records nothing new when none was stripped."""

    def started(self, name, ambient):
        _, plan = self.factory_plan(name)
        be = self.backend(plan)
        with mock.patch.dict(os.environ):
            os.environ.pop(KEY, None)
            if ambient is not None:
                os.environ[KEY] = ambient
            self.factory_run(plan, be, name='lc-' + name)
        return [e for e in be.events if e['kind'] == 'RUNNER_STARTED'][0]['data']

    def test_event(self):
        self.assertEqual(self.started('s1', 'on')['ambient_blanked'], [KEY])
        self.assertEqual(self.started('s2', 'yes')['ambient_blanked'], [KEY], 'an invalid ambient value is named too (never its value)')
        d = self.started('s3', None)
        self.assertNotIn('ambient_blanked', d)
        self.assertEqual(sorted(d), ['argv', 'pid'])
        self.assertEqual(ae.ambient_blanked({KEY: 'x', 'PATH': '/bin'}), [KEY])
        self.assertEqual(ae.ambient_blanked({'PATH': '/bin'}), [])


if __name__ == '__main__':
    unittest.main()
