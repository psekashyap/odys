"""Runner operator GO (offline, SYNTHETIC; no cluster, no fault, no real process).

The release-pinned runner refuses a live step unless <run_dir>/OPERATOR-GO.json names exactly its RUNNER.json hash and step.
factory_episode.prepare declares that path in RUNNER.json; factory_episode.run writes the GO only after FACTORY admission is
ADMISSIBLE and the human episode authorization (or, for a campaign, the human campaign approval) re-verifies. Policy adoption
and release authorization alone never produce it; any refusal writes no GO and starts nothing.
"""
import json
import os
import sys
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import admission, campaign as cm, common, factory_episode as fe  # noqa: E402
import test_v2_admission_modes as am  # noqa: E402
import test_v2_campaign as tc  # noqa: E402
import test_v2_factory_route as fr  # noqa: E402

FUTURE = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 7 * 86400))
PAST = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() - 60))


class GoFixture(fr.FactoryRoute):
    def setUp(self):
        super().setUp()
        _, self.plan = self.factory_plan('go')
        self.assertEqual(self.plan['status'], 'PREPARED', self.plan.get('reasons'))
        self.pp = self.plan_path(self.plan)
        self.go = os.path.join(self.plan['run_dir'], fe.OPERATOR_GO)

    def authz(self, **kw):
        a = dict(am.auth(self.spec), operator='operator.alice (SYNTHETIC)', approved_at='2026-11-11T00:00:00Z')
        a.update(kw)
        return a

    def adm(self, authorization):
        return self.factory_admit(self.plan) if authorization is None else admission.admit(
            self.e, self.p, self.spec, authorization, None, mode='FACTORY', safety_policy_record=self.policy,
            safety_store=self.store, launch=self.factory_launch(self.plan), approved_root=self.root, store=self.root)

    def authorize(self, authorization, adm=None, **kw):
        adm = adm if adm is not None else self.adm(authorization)
        return fe.authorize_runner(self.pp, self.spec, self.e, authorization, adm, self.policy, self.store, **kw)


class PrepareDeclaresTheGo(GoFixture):
    def test_runner_config_declares_the_go_path_inside_the_hashed_config(self):
        rc_path = os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')
        rc = common.read_json(rc_path)
        self.assertIs(rc['live'], True)
        self.assertEqual(rc['operator_go'], self.go)
        self.assertEqual(common.sha256_file(rc_path), self.plan['runner_config_sha256'], 'the declared path is part of the hash')
        self.assertFalse(os.path.lexists(self.go), 'prepare never writes the GO')


class DirectEpisode(GoFixture):
    def test_admitted_human_authorization_writes_the_hash_bound_go_once(self):
        a = self.authz(expires_at=FUTURE)
        path = self.authorize(a)
        self.assertEqual(path, self.go)
        self.assertEqual(oct(os.stat(path).st_mode & 0o777), '0o444')
        go = common.read_json(path)
        rc_path = os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')
        # exactly what the staged runner asserts: config_sha256 == sha256(RUNNER.json) and step == CFG['step']
        self.assertEqual(go['config_sha256'], common.sha256_file(rc_path))
        self.assertEqual(go['step'], common.read_json(rc_path)['step'])
        self.assertEqual(go['seed'], self.spec['seed'])
        self.assertEqual(go['basis'], {'kind': 'EPISODE_AUTHORIZATION'})
        self.assertEqual(go['authorization']['sha256'], common.sha256_obj(a))
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'already exists'):
            self.authorize(a)

    def test_policy_and_release_alone_never_produce_a_go(self):
        draft = self.authz(status='<OPERATOR: ADOPTED>')
        adm = self.adm(draft)
        self.assertNotEqual(adm['mode_decision']['execution_admission'], 'ADMISSIBLE', 'policy + release verified, draft authorization')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'no ADOPTED human episode authorization'):
            self.authorize(draft, adm=adm)
        self.assertFalse(os.path.lexists(self.go))

    def test_every_refusal_writes_no_go(self):
        good = self.authz()
        good_adm = self.adm(good)
        self.assertEqual(good_adm['mode_decision']['execution_admission'], 'ADMISSIBLE', good_adm['mode_decision'].get('blocking_causes'))
        md = good_adm['mode_decision']
        cases = {
            'missing authorization': (None, good_adm, 'no ADOPTED'),
            'not admissible': (good, dict(good_adm, mode_decision=dict(md, execution_admission='AUTHORIZATION_REQUIRED')),
                               'not ADMISSIBLE'),
            'qualify-mode admission': (good, dict(good_adm, mode_decision=dict(md, mode='QUALIFY')), 'not ADMISSIBLE'),
            'unverified execution safety': (good, dict(good_adm, mode_decision=dict(good_adm['mode_decision'],
                                                                                     execution_safety={'verdict': 'NOT_VERIFIED'})),
                                            'not ADMISSIBLE'),
            'another spec': (self.authz(spec_sha256='0' * 64), good_adm, 'another spec'),
            'another cluster': (self.authz(cluster_uid='uid-other'), good_adm, 'another cluster'),
            'seed not granted': (self.authz(seeds=[self.spec['seed'] + 1]), good_adm, 'seed'),
            'seed consumed': (self.authz(consumed_seeds=[self.spec['seed']]), good_adm, 'seed'),
            'no operator': (self.authz(operator='<OPERATOR NAME>'), good_adm, 'human operator'),
            'expired': (self.authz(expires_at=PAST), good_adm, 'expires'),
            'expires inside the episode bound': (self.authz(expires_at=time.strftime(
                '%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 600))), good_adm, 'expires'),
            'unreadable expiry': (self.authz(expires_at='tomorrow'), good_adm, 'unreadable'),
            'admission of another spec': (good, dict(good_adm, spec_sha256='1' * 64), 'another spec'),
            'unknown basis': (good, good_adm, 'unknown GO basis'),
        }
        for name, (a, adm, rx) in cases.items():
            with self.subTest(name):
                kw = {'basis': {'kind': 'SELF_APPROVED'}} if name == 'unknown basis' else {}
                with self.assertRaisesRegex(fe.FactoryEpisodeRefused, rx):
                    fe.authorize_runner(self.pp, self.spec, self.e, a, adm, self.policy, self.store, **kw)
                self.assertFalse(os.path.lexists(self.go), name)

    def test_stop_latch_and_tampered_runner_config_refuse(self):
        good = self.authz()
        adm = self.adm(good)
        stop = os.path.join(self.store, 'STOP')
        open(stop, 'w').close()
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'STOP latch'):
            self.authorize(good, adm=adm)
        os.unlink(stop)
        rc_path = os.path.join(self.plan['run_dir'], 'config', 'RUNNER.json')
        os.chmod(os.path.dirname(rc_path), 0o700)
        os.chmod(rc_path, 0o600)
        with open(rc_path, 'a') as f:
            f.write(' ')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'not the one the plan hashed'):
            self.authorize(good, adm=adm)
        self.assertFalse(os.path.lexists(self.go))


class RunOrdering(GoFixture):
    """fe.run writes the GO before the lifecycle exists, never on refusal, and the lifecycle still refuses inadmissible runs."""

    def run_with(self, authorization):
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
                return orig(*a, **k)
            with mock.patch.object(fe.admission, 'admit', admit):
                rec = fe.run(self.store, self.e, self.p, self.spec, authorization, self.release, self.policy, self.pp,
                             os.path.join(self.root, 'lc'), kubectl=object(),
                             preflight_fn=lambda *a: {'verdict': 'VERIFIED', 'checks': []})
        return rec, seen

    def test_go_exists_before_the_lifecycle_starts(self):
        rec, seen = self.run_with(self.authz())
        self.assertEqual(rec['outcome'], 'COMPLETE')
        self.assertTrue(seen['go_at_lifecycle'])

    def test_inadmissible_writes_no_go_and_the_lifecycle_refuses(self):
        rec, seen = self.run_with(self.authz(status='<OPERATOR: ADOPTED>'))
        self.assertEqual(rec['outcome'], 'REFUSED')
        self.assertFalse(seen['go_at_lifecycle'])
        self.assertFalse(os.path.lexists(self.go))

    def test_admissible_but_unverifiable_authorization_starts_nothing(self):
        with self.assertRaises(fe.FactoryEpisodeRefused):
            self.run_with(self.authz(expires_at=PAST))
        self.assertFalse(os.path.lexists(self.go))
        self.assertNotIn('go_at_lifecycle', self.seen, 'no lifecycle (and so no backend process) was created')


class CampaignBasis(GoFixture):
    def approval(self, **kw):
        plan = os.path.join(self.root, 'CAMPAIGN-PLAN.json')
        if not os.path.exists(plan):
            with open(plan, 'w') as f:
                json.dump({'schema': cm.PLAN_SCHEMA, 'campaign_id': 'camp-go'}, f)
        a = {'schema': cm.APPROVAL_SCHEMA, 'decision': 'APPROVE_CAMPAIGN', 'approver': 'operator.alice (SYNTHETIC)',
             'approver_is_human': True, 'campaign_plan_sha256': cm._sha_file(plan),
             'cluster': {'context': self.e['context'], 'uid': self.e['cluster']['uid']}, 'expires_at': FUTURE,
             'families': ['F06'], 'param_ceilings': {}, 'max_episode_s': 4000}
        a.update(kw)
        d = os.path.join(self.store, 'approved')
        os.makedirs(d, exist_ok=True)
        path = os.path.join(d, 'CAMPAIGN-APPROVAL-%d.json' % len(os.listdir(d)))
        with open(path, 'w') as f:
            json.dump(a, f)
        os.chmod(path, 0o444)
        return {'kind': 'CAMPAIGN_APPROVAL', 'approval_path': path, 'campaign_plan_path': plan}

    def test_verified_campaign_approval_writes_a_go_naming_it(self):
        basis = self.approval()
        path = self.authorize(self.authz(), basis=basis)
        go = common.read_json(path)
        self.assertEqual(go['basis']['kind'], 'CAMPAIGN_APPROVAL')
        self.assertEqual(go['basis']['approval_sha256'], common.sha256_file(basis['approval_path']))

    def test_expired_mismatched_or_unhuman_campaign_approval_refuses(self):
        good = self.authz()
        adm = self.adm(good)
        for name, kw, rx in (('expired', {'expires_at': PAST}, 'expired'),
                             ('another plan', {'campaign_plan_sha256': '0' * 64}, 'binds plan'),
                             ('not human', {'approver_is_human': False}, 'neither a human-filled approval'),
                             ('another cluster', {'cluster': {'context': self.e['context'], 'uid': 'uid-other'}}, 'another cluster')):
            with self.subTest(name):
                with self.assertRaisesRegex(fe.FactoryEpisodeRefused, rx):
                    self.authorize(good, adm=adm, basis=self.approval(**kw))
                self.assertFalse(os.path.lexists(self.go))


class CampaignPassesItsApproval(tc.Fixture):
    def test_every_campaign_episode_runs_with_the_campaign_approval_as_go_basis(self):
        self.write_plan([self.item('k1', 'F01'), self.item('k2', 'F03')])
        self.campaign().run()
        self.assertEqual(self.ran, ['k1', 'k2'])
        self.assertEqual(self.go_bases, [{'kind': 'CAMPAIGN_APPROVAL', 'approval_path': self.approval_path,
                                          'campaign_plan_path': self.plan_path}] * 2)


if __name__ == '__main__':
    unittest.main()
