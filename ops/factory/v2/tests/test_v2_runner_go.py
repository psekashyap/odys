"""Runner GO (offline, SYNTHETIC; no cluster, no fault, no real process).

The staged runner refuses a live step unless <run_dir>/OPERATOR-GO.json names exactly its RUNNER.json hash and step.
factory_episode.prepare declares that path in RUNNER.json; factory_episode.run writes the GO mechanically, only after FACTORY
admission is ADMISSIBLE with VERIFIED execution safety on a cluster ODYS created. It is not an approval and needs no
authorization record; any refusal writes no GO and starts nothing.
"""
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import admission, common, factory_episode as fe  # noqa: E402
import test_v2_factory_route as fr  # noqa: E402


class GoFixture(fr.FactoryRoute):
    def setUp(self):
        super().setUp()
        _, self.plan = self.factory_plan('go')
        self.assertEqual(self.plan['status'], 'PREPARED', self.plan.get('reasons'))
        self.pp = self.plan_path(self.plan)
        self.go = os.path.join(self.plan['run_dir'], fe.OPERATOR_GO)

    def adm(self):
        return admission.admit(self.e, self.p, self.spec, None, mode='FACTORY', safety_policy_record=self.policy,
                               safety_store=self.store, launch=self.factory_launch(self.plan), approved_root=self.root,
                               store=self.root)

    def authorize(self, adm=None):
        return fe.authorize_runner(self.pp, self.spec, self.e, adm if adm is not None else self.adm(), self.policy, self.store)


class PrepareDeclaresTheGo(GoFixture):
    def test_runner_config_declares_the_go_path_inside_the_hashed_config(self):
        rc_path = os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')
        rc = common.read_json(rc_path)
        self.assertIs(rc['live'], True)
        self.assertEqual(rc['operator_go'], self.go)
        self.assertEqual(common.sha256_file(rc_path), self.plan['runner_config_sha256'], 'the declared path is part of the hash')
        self.assertFalse(os.path.lexists(self.go), 'prepare never writes the GO')


class DirectEpisode(GoFixture):
    def test_an_admitted_episode_writes_the_hash_bound_go_once(self):
        path = self.authorize()
        self.assertEqual(path, self.go)
        self.assertEqual(oct(os.stat(path).st_mode & 0o777), '0o444')
        go = common.read_json(path)
        rc_path = os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')
        # exactly what the staged runner asserts: config_sha256 == sha256(RUNNER.json) and step == CFG['step']
        self.assertEqual(go['config_sha256'], common.sha256_file(rc_path))
        self.assertEqual(go['step'], common.read_json(rc_path)['step'])
        self.assertEqual(go['seed'], self.spec['seed'])
        self.assertEqual(go['basis'], {'kind': 'OWNED_CLUSTER'})
        self.assertNotIn('authorization', go, 'no authorization record is read or named')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'already exists'):
            self.authorize()

    def test_every_refusal_writes_no_go(self):
        good = self.adm()
        md = good['mode_decision']
        self.assertEqual(md['execution_admission'], 'ADMISSIBLE', md.get('blocking_causes'))
        cases = {
            'not admissible': (dict(good, mode_decision=dict(md, execution_admission='INADMISSIBLE')), 'not ADMISSIBLE'),
            'qualify-mode admission': (dict(good, mode_decision=dict(md, mode='QUALIFY')), 'not ADMISSIBLE'),
            'unverified execution safety': (dict(good, mode_decision=dict(md, execution_safety={'verdict': 'NOT_VERIFIED'})),
                                            'not ADMISSIBLE'),
            'admission of another spec': (dict(good, spec_sha256='1' * 64), 'another spec'),
            'no admission': ({}, 'not ADMISSIBLE'),
        }
        for name, (adm, rx) in cases.items():
            with self.subTest(name):
                with self.assertRaisesRegex(fe.FactoryEpisodeRefused, rx):
                    fe.authorize_runner(self.pp, self.spec, self.e, adm, self.policy, self.store)
                self.assertFalse(os.path.lexists(self.go), name)
        other = dict(self.e, cluster=dict(self.e['cluster'], uid='uid-other'))
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'another spec, cluster or seed'):
            fe.authorize_runner(self.pp, self.spec, other, good, self.policy, self.store)
        self.assertFalse(os.path.lexists(self.go))

    def test_stop_latch_and_tampered_runner_config_refuse(self):
        adm = self.adm()
        stop = os.path.join(self.store, 'STOP')
        open(stop, 'w').close()
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'STOP latch'):
            self.authorize(adm)
        os.unlink(stop)
        rc_path = os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')
        os.chmod(os.path.dirname(rc_path), 0o700)
        os.chmod(rc_path, 0o600)
        with open(rc_path, 'a') as f:
            f.write(' ')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'not the one the plan hashed'):
            self.authorize(adm)
        self.assertFalse(os.path.lexists(self.go))


class RunOrdering(GoFixture):
    """fe.run writes the GO before the lifecycle exists, never on refusal, and the lifecycle still refuses inadmissible runs."""

    def run_with(self, admit_patch=None, preflight='VERIFIED'):
        seen = self.seen = {}

        class FakeRun:
            def __init__(s, *a, **k):
                seen['go_at_lifecycle'] = os.path.lexists(self.go)

            def execute(s, env, adm):
                ok = adm['mode_decision']['execution_admission'] == 'ADMISSIBLE'
                return {'outcome': 'COMPLETE' if ok else 'REFUSED'}

        with mock.patch.object(fe, 'node_image_problems', return_value=[]), \
                mock.patch.object(fe.arena_episode, 'GuardedArenaBackend', lambda *a, **k: object()), \
                mock.patch.object(fe.lifecycle, 'Run', FakeRun):
            orig = admission.admit

            def admit(*a, **k):
                k.update(approved_root=self.root, store=self.root)
                r = orig(*a, **k)
                return admit_patch(r) if admit_patch else r
            with mock.patch.object(fe.admission, 'admit', admit):
                rec = fe.run(self.store, self.e, self.p, self.spec, self.release, self.policy, self.pp,
                             os.path.join(self.root, 'lc'), kubectl=object(),
                             preflight_fn=lambda *a: {'verdict': preflight, 'checks': [] if preflight == 'VERIFIED' else
                                                      [{'id': 'x', 'status': 'FAILED', 'detail': 'synthetic'}]})
        return rec, seen

    def test_go_exists_before_the_lifecycle_starts(self):
        rec, seen = self.run_with()
        self.assertEqual(rec['outcome'], 'COMPLETE')
        self.assertTrue(seen['go_at_lifecycle'])

    def test_inadmissible_writes_no_go_and_the_lifecycle_refuses(self):
        def inadmissible(r):
            return dict(r, mode_decision=dict(r['mode_decision'], execution_admission='INADMISSIBLE'))
        rec, seen = self.run_with(inadmissible)
        self.assertEqual(rec['outcome'], 'REFUSED')
        self.assertFalse(seen['go_at_lifecycle'])
        self.assertFalse(os.path.lexists(self.go))

    def test_a_failed_preflight_starts_nothing(self):
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'execution preflight'):
            self.run_with(preflight='FAILED')
        self.assertFalse(os.path.lexists(self.go))
        self.assertNotIn('go_at_lifecycle', self.seen, 'no lifecycle (and so no backend process) was created')


if __name__ == '__main__':
    unittest.main()
