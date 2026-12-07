"""Dual-cadence R2-1b: the executor's BRAIN_5S control ARENA_BRAIN_PLANE_5S is sealed, never ambient (offline, SYNTHETIC fixtures).

- The guarded backend starts the staged runner WITHOUT an ambient ARENA_BRAIN_PLANE_5S (arena_episode.runner_env); the runner execs
  the experiment with dict(os.environ, **experiment_env), so only the sealed experiment_env (RUNNER.json, under the operator GO's
  config_sha256) can set it. OFF adds no key: an OFF launch env is byte-identical to before the patch.
- ON: family_inputs.factory_episode_launch(brain_plane_5s=True) writes ARENA_BRAIN_PLANE_5S=on into experiment_env. The arena-gate of
  this checkout implements the control, so no release list gates it.
"""
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
import re  # noqa: E402

from factory import arena_episode as ae, common, executor_config as xc, factory_cli, factory_episode as fe, family_inputs as fi  # noqa: E402
from factory import planner, profile as prof  # noqa: E402
import test_factory_route as fr  # noqa: E402

KEY = 'ARENA_BRAIN_PLANE_5S'
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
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
            inputs, plan = self.factory_plan('amb', brain_plane_5s=False)   # explicit OFF (the default is on for 5 s)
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
        for i, bad in enumerate(('on', 1, 'true')):   # None is the profile default, not a value
            with self.assertRaisesRegex(fi.FamilyInputsRefused, 'true or false'):
                self.factory_plan('bad%d' % i, brain_plane_5s=bad)

    def test_on_is_sealed_in_the_runner_config(self):
        _, off = self.factory_plan('off', brain_plane_5s=False)
        inputs, on = self.factory_plan('on', brain_plane_5s=True)
        self.assertEqual(on['status'], 'PREPARED', on.get('reasons'))
        self.assertEqual(self.runner_config(on)['experiment_env'][KEY], 'on')
        self.assertEqual(inputs['admission']['brain_plane_5s'], 'on')
        a, b = dict(self.runner_config(off)['experiment_env']), dict(self.runner_config(on)['experiment_env'])
        self.assertEqual(b.pop(KEY), 'on')
        a.pop('ARENA_QUALIFY_TARGETS'), b.pop('ARENA_QUALIFY_TARGETS')
        self.assertEqual({k: v.replace('/off/', '/x/') for k, v in a.items()}, {k: v.replace('/on/', '/x/') for k, v in b.items()},
                         'ON differs from OFF by exactly the sealed key')


LIVE_KEYS = ('ARENA_BRAIN_LIVE_DIR', 'ARENA_BRAIN_LIVE_CADENCE_S', 'ODYS_INTERVENTION_AUDIT_DIR')


class LiveLaneSeal(fr.FactoryRoute):
    """INTERFACES §5: the live lane (ARENA_BRAIN_LIVE_DIR, its fixed 15 s cadence) and the executor's intervention audit
    directory (ODYS_INTERVENTION_AUDIT_DIR) reach the executor only through the sealed experiment_env, when the caller passes
    them; never from the ambient environment of the guarded runner."""

    def env_of(self, plan):
        return common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))['experiment_env']

    def test_not_passed_adds_no_key(self):
        _, plan = self.factory_plan('none')
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual([k for k in LIVE_KEYS if k in self.env_of(plan)], [])

    def test_passed_values_are_sealed_with_the_fixed_cadence(self):
        lane, audit = os.path.join(self.root, 'home', 'live-lane'), os.path.join(self.root, 'home', 'connector', 'interventions')
        inputs, plan = self.factory_plan('live', brain_live_dir=lane, intervention_audit_dir=audit)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        env = self.env_of(plan)
        self.assertEqual((env['ARENA_BRAIN_LIVE_DIR'], env['ARENA_BRAIN_LIVE_CADENCE_S'], env['ODYS_INTERVENTION_AUDIT_DIR']),
                         (lane, '15', audit))
        self.assertEqual(fi.BRAIN_LIVE_CADENCE_S, 15)
        self.assertEqual(inputs['admission']['live_lane'], {'dir': lane, 'cadence_s': 15, 'intervention_audit_dir': audit})
        self.assertEqual(env[fi.REMEDIATION_ENV], 'false', 'the Factory itself never remediates')

    def test_each_is_independent(self):
        lane = os.path.join(self.root, 'lane')
        _, plan = self.factory_plan('lane-only', brain_live_dir=lane)
        env = self.env_of(plan)
        self.assertEqual((env['ARENA_BRAIN_LIVE_DIR'], env['ARENA_BRAIN_LIVE_CADENCE_S']), (lane, '15'))
        self.assertNotIn('ODYS_INTERVENTION_AUDIT_DIR', env)
        _, plan = self.factory_plan('audit-only', intervention_audit_dir=lane)
        env = self.env_of(plan)
        self.assertEqual([k for k in LIVE_KEYS if k in env], ['ODYS_INTERVENTION_AUDIT_DIR'])

    def test_a_path_that_is_not_plain_and_absolute_is_refused(self):
        for i, bad in enumerate(('relative/lane', '/a/../b', '/a/{state}/b', '/a/b\n', '', '/a//b', '/a/b/')):
            for kw in ('brain_live_dir', 'intervention_audit_dir'):
                with self.assertRaises(fi.FamilyInputsRefused, msg=(kw, bad)):
                    self.factory_plan('bad-%s-%d' % (kw, i), **{kw: bad})

    def test_runner_env_blanks_every_ambient_live_key(self):
        amb = {k: '/ambient' for k in LIVE_KEYS}
        self.assertEqual(ae.runner_env(dict(amb, PATH='/bin')), {'PATH': '/bin'})
        self.assertEqual(ae.ambient_blanked(dict(amb, PATH='/bin')), list(LIVE_KEYS))
        for k in LIVE_KEYS + (KEY,):
            self.assertIn(k, ae.AMBIENT_BLANKED)

    def test_the_staged_runner_never_inherits_an_ambient_lane(self):
        lane = os.path.join(self.root, 'sealed-lane')
        with mock.patch.dict(os.environ, {k: '/ambient' for k in LIVE_KEYS}):
            _, plan = self.factory_plan('amb-live', brain_live_dir=lane)
            self.factory_run(plan, self.backend(plan), name='lc-amb-live')
        _, kw = self.popen_calls[0]
        self.assertEqual([k for k in LIVE_KEYS if k in kw['env']], [])
        got = dict(kw['env'], **self.env_of(plan))      # what the runner hands the experiment
        self.assertEqual(got['ARENA_BRAIN_LIVE_DIR'], lane)
        self.assertNotIn('ODYS_INTERVENTION_AUDIT_DIR', got)


class RunPathDefault(unittest.TestCase):
    """One rule for every route: the BRAIN_5S plane is on when the profile scrapes at least as often as the plane's step."""

    def test_every_run_profile_turns_the_plane_on(self):
        b = prof.builtin_profiles()
        for name, (pid, _) in planner.RUN_PROFILES.items():
            self.assertIs(fi.brain_plane_5s_for(b[pid]), True, name)

    def test_a_coarser_scrape_than_the_plane_step_keeps_it_off(self):
        for si, want in ((xc.RUNTIME_SCRAPE_INTERVAL_S, True), (xc.RUNTIME_SCRAPE_INTERVAL_S + 1, False), (1, True)):
            self.assertIs(fi.brain_plane_5s_for({'telemetry': {'scrape_interval_s': si}}), want, si)

    def test_factory_cli_has_no_rule_of_its_own(self):
        self.assertFalse(hasattr(factory_cli, 'brain_plane_5s'), 'the default lives in factory_episode.prepare for every route')

    def test_the_plane_step_is_the_deployed_scrape_interval(self):
        with open(os.path.join(REPO, 'arena', 'internal', 'liveenv', 'dual_cadence.go')) as f:
            self.assertRegex(f.read(), r'BrainMetricStep = %d \* time.Second' % xc.RUNTIME_SCRAPE_INTERVAL_S)


class DirectRouteDefault(fr.FactoryRoute):
    """factory_episode.prepare (the direct `factory-episode prepare` route and factory_cli alike) derives the plane from the
    profile the spec binds; an explicit argument overrides it; a profile it cannot resolve is refused, never guessed."""

    def env_of(self, plan):
        return common.read_json(os.path.join(plan['run_dir'], 'config', 'RUNNER.json'))['experiment_env']

    def builtin_spec(self):
        return fr.core.mk_spec(self.e, prof.builtin_profiles()['small-sparse'], mode=False, steps=[fr.STEP])

    def test_a_builtin_profile_spec_gets_the_plane_without_an_argument(self):
        inputs, plan = self.factory_plan('bi', spec=self.builtin_spec(), profile_doc=None)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(self.env_of(plan)[KEY], 'on')
        self.assertEqual(inputs['admission']['brain_plane_5s'], 'on')

    def test_the_bound_profile_document_decides(self):
        inputs, plan = self.factory_plan('doc')            # the fixture's own (non built-in) profile, passed as the document
        self.assertEqual(self.env_of(plan)[KEY], 'on')
        coarse = dict(self.profile, telemetry=dict(self.profile['telemetry'], scrape_interval_s=xc.RUNTIME_SCRAPE_INTERVAL_S + 5))
        spec = fr.core.mk_spec(self.e, coarse, mode=False, steps=[fr.STEP])
        _, plan = self.factory_plan('coarse', spec=spec, profile_doc=coarse)
        self.assertNotIn(KEY, self.env_of(plan))

    def test_an_explicit_argument_overrides_the_default(self):
        _, plan = self.factory_plan('off', spec=self.builtin_spec(), profile_doc=None, brain_plane_5s=False)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertNotIn(KEY, self.env_of(plan))

    def test_an_unresolvable_or_mismatching_profile_is_refused(self):
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'not a built-in profile'):
            self.factory_plan('unres', profile_doc=None)    # the fixture spec binds a modified small-sparse
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'does not hash to the spec'):
            self.factory_plan('mis', spec=self.builtin_spec(), profile_doc=self.profile)

    def test_the_direct_cli_route_reaches_the_default(self):
        got = []

        def prepare(*a, **kw):
            got.append(kw)
            return {'route': 'FACTORY', 'admission': {}}, {'status': 'REFUSED', 'reasons': ['stop here']}
        argv = ['prepare', '--store', self.store, '--environment', 'e.json', '--spec', 's.json', '--targets', self.targets,
                '--world-bundle-sha256', fr.WORLD, '--min-running-containers', '12', '--episode-id', fr.EP, '--seed', '7',
                '--prometheus-url', 'http://127.0.0.1:9', '--kubectl', self.kubectl, '--run-dir', os.path.join(self.runs, 'cli')]
        with mock.patch.object(fe, 'prepare', prepare), mock.patch.object(fe.common, 'read_json', lambda p: {}), \
                mock.patch.object(fe.safety_policy, 'load', lambda p: {}), mock.patch.object(fe, '_release', lambda a: {}), \
                mock.patch('sys.stdout'):
            fe.main(argv)
            fe.main(argv + ['--profile', 'small-sparse'])
        self.assertNotIn('brain_plane_5s', got[0], 'the CLI leaves the plane to the default of prepare')
        self.assertIsNone(got[0]['profile_doc'])
        self.assertEqual(got[1]['profile_doc'], prof.builtin_profiles()['small-sparse'])


class ScrapeCadence(unittest.TestCase):
    """The static live-world Prometheus config cannot drift from the profiles' scrape_interval_s without a failure."""

    def test_every_profile_equals_the_deployed_global_scrape_interval(self):
        with open(os.path.join(REPO, 'infra', 'arena-observability', 'configmap.yaml')) as f:
            cm = f.read()
        m = re.search(r'\n    global:\n      scrape_interval: (\d+)s\n', cm)
        self.assertIsNotNone(m, 'the configmap has no global scrape_interval in seconds')
        self.assertEqual(len(re.findall(r'scrape_interval:', cm)), 1, 'a per-job scrape_interval would override the global one')
        deployed = int(m.group(1))
        self.assertEqual(deployed, xc.RUNTIME_SCRAPE_INTERVAL_S)
        profiles = prof.builtin_profiles()
        for name, (pid, _) in planner.RUN_PROFILES.items():
            self.assertEqual(profiles[pid]['telemetry']['scrape_interval_s'], deployed, name)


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
