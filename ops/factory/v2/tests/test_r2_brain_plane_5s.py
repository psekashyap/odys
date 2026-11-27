"""Dual-cadence R2-1b: the executor's BRAIN_5S control ARENA_BRAIN_PLANE_5S is sealed, never ambient (offline, SYNTHETIC fixtures).

- The guarded backend starts the staged runner WITHOUT an ambient ARENA_BRAIN_PLANE_5S (arena_episode.runner_env); the runner execs
  the experiment with dict(os.environ, **experiment_env), so only the sealed experiment_env (RUNNER.json, under the operator GO's
  config_sha256) can set it. OFF adds no key: an OFF launch env is byte-identical to before the patch.
- ON: `factory campaign --brain-plane-5s on` (default off) writes the plan field brain_plane_5s: true on every episode and the
  matching approval field (the approval pins the plan's sha256 as before); campaign.scope_problems requires both;
  family_inputs.factory_episode_launch(brain_plane_5s=True) writes ARENA_BRAIN_PLANE_5S=on into experiment_env, only on a release
  listed in RELEASE_BRAIN_PLANE_5S (f38adc38, the exact-stage dual-cadence R2 candidate).
"""
import os
import shutil
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import arena_episode as ae, campaign as cm, common, factory_cli as fc, family_inputs as fi, handoff_check as hcheck, planner as pl  # noqa: E402
from v2 import factory_episode as fe, preflight as pfl  # noqa: E402
import json  # noqa: E402
import test_v2_admission_modes as am  # noqa: E402
import test_v2_campaign as tc  # noqa: E402
import test_v2_core as core  # noqa: E402
import test_v2_factory_route as fr  # noqa: E402

KEY = 'ARENA_BRAIN_PLANE_5S'
R2 = 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad'


class Release(unittest.TestCase):
    def test_r2_candidate_is_listed_and_the_rule(self):
        self.assertEqual(fi.RELEASE_BRAIN_PLANE_5S, (R2,))
        self.assertNotIn(KEY, fi.EMPTY_KEYS, 'OFF adds no key: OFF launch envs stay byte-identical')
        self.assertIsNone(fi.brain_plane_5s_problem(False, None))
        self.assertIsNone(fi.brain_plane_5s_problem(True, R2))
        self.assertIn('RELEASE_NOT_INSTALLED', fi.brain_plane_5s_problem(True, '72427b77eb70b2c86df32ba21b2e254eab12db0c'))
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

    def revision(self):
        return common.read_json(self.release['candidate_path'])['source']['revision']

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

    def test_on_needs_a_listed_release_and_a_boolean(self):
        self.assertNotIn(self.revision(), fi.RELEASE_BRAIN_PLANE_5S)
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'RELEASE_NOT_INSTALLED'):
            self.factory_plan('nr', brain_plane_5s=True)
        for i, bad in enumerate(('on', 1, None)):
            with self.assertRaisesRegex(fi.FamilyInputsRefused, 'true or false'):
                self.factory_plan('bad%d' % i, brain_plane_5s=bad)

    def test_on_is_sealed_in_the_runner_config(self):
        _, off = self.factory_plan('off')
        with mock.patch.object(fi, 'RELEASE_BRAIN_PLANE_5S', (self.revision(),)):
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
        with mock.patch.object(fi, 'RELEASE_BRAIN_PLANE_5S', ('a' * 40,)):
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

    def test_unlisted_release_refuses_on_in_the_dry_run(self):
        self.write_plan([dict(self.item('on', 'F01'), brain_plane_5s=True)], {'brain_plane_5s': True})
        rows = {x['key']: x for x in self.campaign().dry_run()['episodes']}
        self.assertTrue(any('RELEASE_NOT_INSTALLED' in p for p in rows['on']['problems']), rows['on']['problems'])

    def test_approved_on_reaches_prepare_and_off_never_passes_it(self):
        self.write_plan([dict(self.item('on', 'F01'), brain_plane_5s=True), self.item('off', 'F03')], {'brain_plane_5s': True})
        with mock.patch.object(fi, 'RELEASE_BRAIN_PLANE_5S', ('a' * 40,)):
            st = self.campaign().run()
        self.assertEqual(self.results(st), {'on': 'PASS', 'off': 'PASS'})
        self.assertEqual(self.brain, [True, None])


class Cli(unittest.TestCase):
    """`factory campaign --brain-plane-5s on|off`: the option, its refusal on an unlisted release, and the two sealed fields."""

    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.store = os.path.join(self.root, 'store')
        os.makedirs(os.path.join(self.store, 'approved'))
        self.e = core.env()
        self.policy = am.adopted_policy(self.e, os.path.join(self.root, 'pstore'))

    def tearDown(self):
        shutil.rmtree(self.root, ignore_errors=True)

    def test_cli_option_default_off_and_choices(self):
        lab = dict(self._lab(R2), context='kind-x', lab_verify={'status': 'VERIFIED'})
        lab['candidate']['release_id'] = 'r'
        seen = []

        def run_suite(*a, **kw):
            seen.append(kw.get('brain_plane_5s'))
            return {'status': 'COMPLETE'}
        with mock.patch.object(fc, 'ensure_docker', lambda argv: None), mock.patch.object(fc, 'lab_context', lambda store: lab), \
                mock.patch.object(fc, 'run_suite', run_suite), mock.patch.object(fc, 'say', lambda m: None):
            self.assertEqual(fc.main(['--store', self.store, 'campaign', '--suite', 'safe']), 0)
            time.sleep(1.1)   # one invocation root per second
            self.assertEqual(fc.main(['--store', self.store, 'campaign', '--suite', 'safe', '--brain-plane-5s', 'on']), 0)
            time.sleep(1.1)
            self.assertEqual(fc.main(['--store', self.store, 'campaign', '--suite', 'safe', '--brain-plane-5s', 'off']), 0)
            with self.assertRaises(SystemExit), mock.patch('sys.stderr'):
                fc.main(['--store', self.store, 'campaign', '--suite', 'safe', '--brain-plane-5s', 'yes'])
        self.assertEqual(seen, [False, True, False])

    def _lab(self, revision):
        return {'store': self.store, 'policy': self.policy, 'policy_path': '/s/approved/POLICY-x.ADOPTED.json',
                'scope_path': os.path.join(self.store, 'approved', 'LAB-SCOPE-3.json'), 'candidate': {'source': {'revision': revision}},
                'release': {'candidate_path': 'c', 'approval_rel': 'approved/LAB-RELEASE-x.json', 'bin_dir': 'b'}}

    def _plan(self, lab, family, work, attempt, accept, log=None, provider_opt_in=None, environment=None):
        os.makedirs(work, exist_ok=True)
        spec = os.path.join(work, 'spec.json')
        common.write_once(spec, {'steps': []})
        act = pl.FAMILIES[family]['actuator']
        return {'episode_id': 'ep-' + family.lower(), 'plan_sha256': 'p' * 64, 'plan_path': os.path.join(work, 'PLAN.json'),
                'preflight': {'verdict': 'VERIFIED', 'checks': []}, 'work': work, 'provider_opt_in': None,
                'environment': dict(self.e, cluster={'uid': 'uid-1'}, context='kind-x'),
                'inputs': {'spec_sha256': 's' * 64, 'spec': spec, 'targets': spec, 'min_running_containers': 20},
                'selection': {'family': family, 'key': family.lower() + '.1', 'seed': 7, 'service_count': 18, 'world_bundle_sha256': 'c' * 64,
                              'explanation': 'eligible', 'choice': {'fact': {}, 'actuator': act, 'params': dict(pl.FAMILIES[family]['params']),
                                                                    'front_door_rps': 1.0, 'traffic': {}, 'capacity': {}}}}

    def _suite(self, name, revision, on):
        ran = {}

        class FakeCampaign:
            def __init__(self, plan_path, approval, cdir, run_fn=None):
                from v2 import campaign as cmp
                cmp.load_plan(plan_path)
                ran['plan'], ran['approval'], ran['plan_sha256'] = common.read_json(plan_path), common.read_json(approval), \
                    common.sha256_file(plan_path)

            def run(self):
                return {'status': 'COMPLETE', 'episodes': []}
        root = os.path.join(self.root, name)
        os.makedirs(root)
        with mock.patch.object(fc, 'plan_episode', self._plan):
            fc.run_suite(self._lab(revision), 'safe', ['odys', 'factory', 'campaign'], True, True, root, log=lambda m: None,
                         campaign_cls=FakeCampaign, only='F05', brain_plane_5s=on)
        return ran

    def test_on_writes_both_sealed_fields_and_off_writes_neither(self):
        on = self._suite('on', R2, True)
        self.assertEqual([i.get('brain_plane_5s') for i in on['plan']['episodes']], [True])
        self.assertIs(on['approval']['brain_plane_5s'], True)
        self.assertEqual(on['approval']['campaign_plan_sha256'], on['plan_sha256'], 'the approval pins the plan sha as before')
        off = self._suite('off', R2, False)
        self.assertNotIn('brain_plane_5s', off['plan']['episodes'][0])
        self.assertNotIn('brain_plane_5s', off['approval'])

    def test_on_is_refused_before_planning_on_an_unlisted_release(self):
        with mock.patch.object(fc, 'plan_episode', side_effect=AssertionError('planned')):
            with self.assertRaisesRegex(fc.FactoryRefused, 'RELEASE_NOT_INSTALLED'):
                fc.run_suite(self._lab('72427b77eb70b2c86df32ba21b2e254eab12db0c'), 'safe', ['odys'], True, True,
                             os.path.join(self.root, 'x'), log=lambda m: None, only='F05', brain_plane_5s=True)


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


class HandoffCheckStaging(fr.FactoryRoute):
    """MAJOR-1: handoff_check stages exactly the BRAIN_5S choice Campaign._attempt passes: an ON item's staged RUNNER env (and
    the Go fixture it exports) carries ARENA_BRAIN_PLANE_5S=on; an OFF item's carries none."""

    def handoff(self, name, on):
        root, out = os.path.join(self.root, 'hc-' + name), os.path.join(self.root, 'hc-' + name + '-out')
        os.makedirs(root)
        common.write_once(os.path.join(root, 'CAMPAIGN-PLAN.json'), {'placeholder': name})
        spec_path = os.path.join(root, 'spec.json')
        common.write_once(spec_path, self.spec)
        allow = os.path.join(root, 'bad_deploy_allow.json')
        common.write_once(allow, dict(fr.BAD_ALLOW))
        item = {'key': 'k' + name, 'seed': fr.SEED, 'spec': spec_path, 'targets': self.targets, 'world_bundle_sha256': fr.WORLD,
                'min_running_containers': 12, 'bad_deploy_allow': allow, **({'brain_plane_5s': True} if on else {})}
        pol = os.path.join(root, 'policy.json')
        common.write_once(pol, self.policy)
        t = self
        calls = []

        class FakeCampaign:
            def __init__(self, plan_path, approval, cdir):
                self.store, self.environment = t.store, t.e
                self.plan = {'campaign_id': 'camp-hc', 'episodes': [item], 'policy': pol, 'prometheus_url': 'http://127.0.0.1:9',
                             'kubectl': t.kubectl}

            def _release(self):
                return t.release

            def prepare_fn(self, *a, **kw):
                calls.append(kw.get('brain_plane_5s'))
                return fe.prepare(*a, **kw)
        rev = common.read_json(self.release['candidate_path'])['source']['revision']
        with mock.patch.object(hcheck.cm, 'Campaign', FakeCampaign), mock.patch.object(fi, 'RELEASE_BRAIN_PLANE_5S', (rev,)), \
                mock.patch.object(hcheck.fc, 'lab_context', lambda store: {}), \
                mock.patch.object(hcheck.fc, 'admission_preview', lambda *a, **k: {'status': 'VERIFIED', 'detail': ''}), \
                mock.patch.object(hcheck.preflight, 'run_preflight', lambda *a, **k: {'verdict': 'VERIFIED', 'checks': []}), \
                mock.patch('builtins.print'):
            hcheck.main([root, out, '--fixtures-only'])
        rep = common.read_json(os.path.join(out, 'HANDOFF-CHECK.json'))
        self.assertEqual(rep['items'][0]['problems'], [], rep['items'][0])
        rd = os.path.join(out, 'prepared', 'k' + name, 'run')
        rc = common.read_json(os.path.join(rd, 'config', 'RUNNER.json'))
        with open(os.path.join(out, 'fixtures', 'k' + name, 'launch.json')) as f:
            fx = json.load(f)
        return calls, rc['experiment_env'], fx['env']

    def test_on_item_stages_on_and_off_item_stages_none(self):
        calls, staged, fixture = self.handoff('on', True)
        self.assertEqual(calls, [True])
        self.assertEqual(staged[KEY], 'on')
        self.assertEqual(fixture[KEY], 'on', 'the Go handoff fixture carries the ON invocation')
        calls, staged, fixture = self.handoff('off', False)
        self.assertEqual(calls, [None])
        self.assertNotIn(KEY, staged)
        self.assertNotIn(KEY, fixture)

    def test_attempt_and_handoff_share_one_kwarg_rule(self):
        self.assertEqual(cm.brain_plane_5s_kwargs({'brain_plane_5s': True}), {'brain_plane_5s': True})
        for v in (False, 'on', 1, None):
            self.assertEqual(cm.brain_plane_5s_kwargs({'brain_plane_5s': v}), {})
        self.assertEqual(cm.brain_plane_5s_kwargs({}), {})


if __name__ == '__main__':
    unittest.main()
