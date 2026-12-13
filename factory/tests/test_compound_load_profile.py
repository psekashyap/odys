"""COMPOUND-LP (offline, SYNTHETIC): a compound whose executor token runs the world's own load-profile plan (E3, E3/v10,
E4/v11: the harness overlays v7 / v13 / v14) is judged at that plan, factory-plan's load_profile_traffic, not at the 10 rps plan
clamped to the world's safe peak. Every ceiling and share is unchanged: a world whose load-profile rate fits them is now
eligible, one whose rate does not is still refused, and single-fault families and the bare E4 keep the clamped plan.
"""
import copy
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from factory import planner as pl, safety_policy  # noqa: E402
import test_zero_friction as zf  # noqa: E402


def dc2_world(lp_milli, episode_milli=1000, http_per_request=30.5):
    """A 15-service world: entry svc-000 -> svc-001 -> svc-002 (a WorldSpec sync edge) and svc-000 -> svc-003 -> svc-004; an
    F03 target on svc-001 and an F01 target on its direct callee svc-002 (the DC-2v2 shape), load profile lp_milli milli-rps."""
    rec = zf.world(41, services=15, rps=lp_milli, episode_milli=episode_milli, http_per_request=http_per_request,
                   facts=[zf.fact('svc-001', 'SERVICE_ERROR'), zf.fact('svc-002')])
    rec['amplification'].update(calls=zf.calls(('svc-000', 'svc-001'), ('svc-001', 'svc-002'), ('svc-000', 'svc-003'),
                                                ('svc-003', 'svc-004')),
                                traffic_entries=['svc-000'], queue_links=[],
                                world_edges=[{'from': 'svc-001', 'to': 'svc-002', 'kind': 'sync'}])
    return rec


class CompoundLoadProfile(zf.Base):
    def setUp(self):
        super().setUp()
        self.calibrate()
        self.lim = safety_policy.effective_limits(self.policy)['limits']

    def judge(self, rec, compound='DC-2v2'):
        return pl.judge_compound(compound, rec, self.policy, self.store, zf.host(60.0))

    def test_the_kept_ceilings(self):
        """The test judges against the adopted policy's ceilings and the planner's unchanged margins."""
        self.assertEqual((self.lim['guard.ceilings.ingress'], self.lim['guard.ceilings.internal'], self.lim['guard.ceilings.cumulative'],
                          self.lim['guard.ceilings.trace']), (3.0, 300, 120000, 320000))
        self.assertEqual((pl.INGRESS_SHARE, pl.TRAFFIC_SHARE, pl.UNVERIFIED_TRAFFIC_SHARE), (2.0 / 3.0, 2.0 / 3.0, 0.5))
        self.assertEqual(pl.LOAD_PROFILE_SCENARIOS, ('E3', 'E3/v10', 'E4/v11'))
        for k in ('IC-1', 'IC-2v2', 'DC-1v2', 'DC-2v2', 'QW-1v2'):
            self.assertIn(pl.COMPOUNDS[k]['scenario'], pl.LOAD_PROFILE_SCENARIOS, k)

    def test_a_compound_world_whose_load_profile_fits_is_now_eligible(self):
        """0.5 rps x 30.5 HTTP/request over the E4/v11 timeline (1520 s) projects 84 k trace spans < 160 000 (50 % of 320 000).
        The same world judged at the clamped 1 rps plan projects 168 k spans and was refused."""
        rec = dc2_world(500)
        ok, why, choice = self.judge(rec)
        self.assertTrue(ok, why)
        self.assertEqual(choice['front_door_rps'], 0.5)
        self.assertEqual([m['front_door_rps'] for m in choice['members']], [0.5, 0.5], 'members are judged at the same plan')
        self.assertLessEqual(choice['traffic']['trace_spans'], self.lim['guard.ceilings.trace'] * pl.UNVERIFIED_TRAFFIC_SHARE)
        self.assertIn("load-profile plan (E4/v11)", pl.front_door_rps(rec, 'E4/v11')[1])
        # before COMPOUND-LP the compound was judged at the episode traffic (10 rps clamped to 1 rps): refused
        clamped = copy.deepcopy(rec)
        clamped['load_profile_traffic'] = dict(rec['load_profile_traffic'], effective_milli_rps=rec['episode_traffic']['effective_milli_rps'])
        ok, why, _ = self.judge(clamped)
        self.assertFalse(ok)
        self.assertIn('trace_spans', why)
        for compound in ('IC-2v2', 'IC-1', 'QW-1v2', 'DC-1v2'):
            self.assertEqual(pl.front_door_rps(rec, pl.COMPOUNDS[compound]['scenario'])[0], 0.5, compound)

    def test_a_compound_world_whose_load_profile_does_not_fit_is_still_refused(self):
        # the cumulative / trace screens at 50 % of the kept ceilings
        ok, why, _ = self.judge(dc2_world(1000))
        self.assertFalse(ok)
        self.assertIn('above 160000 (50% of the guard ceiling)', why)
        # the front door at 2/3 of the 3.0 rps ingress ceiling (a member's own rule), even when the clamped plan is lower
        ok, why, _ = self.judge(dc2_world(2500, episode_milli=1000, http_per_request=2.0))
        self.assertFalse(ok)
        self.assertIn('front door would carry 2.50 rps', why)
        self.assertIn('too close to the 3.0 rps guard ceiling (limit 2.00)', why)
        # a burst plan is judged at its peak
        burst = dc2_world(500)
        burst['load_profile_traffic'].update(kind='BURST', base_milli_rps=500, peak_milli_rps=2400, effective_milli_rps=2400)
        ok, why, _ = self.judge(burst)
        self.assertFalse(ok)
        self.assertIn('front door would carry 2.40 rps', why)

    def test_without_the_load_profile_plan_the_compound_fails_closed(self):
        for lt in (None, {}, {'mechanism': 'load_profile', 'error': 'a compound load-profile plan peaks at 3.750 rps, above the '
                                                                     "guard's 3.0 rps ingress ceiling"}):
            with self.subTest(lt):
                rec = dc2_world(500)
                if lt is None:
                    del rec['load_profile_traffic']
                else:
                    rec['load_profile_traffic'] = lt
                ok, why, _ = self.judge(rec)
                self.assertFalse(ok)
                self.assertIn('executed front-door rate is unknown', why)

    def test_bare_single_faults_drive_the_load_profile_and_the_bare_e4_keeps_the_clamped_plan(self):
        rec = dc2_world(500)
        self.assertEqual(pl.front_door_rps(rec)[0], 1.0, 'the steady rule (F02, E2/v1): max(load profile, 10 rps clamped)')
        self.assertEqual(pl.front_door_rps(rec, 'E4')[0], 1.0, 'the bare E4 runs the tier')
        ok, why, choice = pl.judge_candidate('F03', rec, self.policy, self.store, zf.host(60.0))
        self.assertTrue(ok, why)
        self.assertEqual(choice['front_door_rps'], 0.5, 'the bare E2 runs its backstop overlay of the load-profile plan')


if __name__ == '__main__':
    unittest.main()
