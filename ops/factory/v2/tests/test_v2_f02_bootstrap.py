"""F02-MTA-1-BOOTSTRAP-1 (rules/f02_bootstrap.py, PROPOSED and inert) and the one-command F02 options finding (planner
F02_E2_PARITY). Offline, stdlib unittest; writes only under temporary directories; reads the pinned arena source read-only.

  cd ops/factory && python3 -B v2/tests/test_v2_f02_bootstrap.py
"""
import os
import re
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
REPO = os.path.dirname(os.path.dirname(FACTORY))
sys.path.insert(0, FACTORY)

from v2 import common, contract_builder as cb, executor_config as ec, family_inputs as fi, planner as pl  # noqa: E402
from v2.rules import f02_bootstrap as B, f02_mta1 as F02, lift  # noqa: E402

ARENA = os.path.join(REPO, 'arena')


def put(path, text, mode=None):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write(text)
    if mode is not None:
        os.chmod(path, mode)
    return path


def adopt(d, conditions=(), decision_line=B.DECISION_LINE, review_names_amendment=True):
    """An operator-side adoption in a scratch store d (d/approved): what the dossier's section 5 asks the operator to do."""
    dossier = put(d + '/in/DOSSIER.md', '# F02 bootstrap dossier (test copy)\n')
    decision = put(d + '/in/DECISION.md', 'COMMAND CENTER - F02 (test decision)\n%s\n' % (decision_line or ''))
    dr = lift.draft(F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, os.path.abspath(F02.__file__), dossier, decision,
                    conditions=list(conditions))
    review = put(d + '/in/REVIEW.md', 'VERDICT: NO BLOCKER\ndraft %s\ndossier %s\nrule %s\n%s\n' % (
        dr['content_sha256'], dr['dossier']['sha256'], F02.RULE_SHA256, ('amendment ' + B.RULE_SHA256) if review_names_amendment else ''))
    return lift.adopt(dr, review, d + '/approved')


def obs(i, amp, breaching=0, regime='small_sparse', prov='MEASURED'):
    return {'id': i, 'actuator': F02.ACTUATOR, 'stage': 'E2', 'regime': regime, 'amp': cb.num(amp, prov, 'test'),
            'breaching_ticks': breaching, 'ratios': {}}


class TestRule(unittest.TestCase):
    def test_rule_is_the_dossier_scope(self):
        r = B.RULE
        self.assertEqual(B.RULE_SHA256, common.sha256_obj(r))
        self.assertEqual(r['amends'], {'rule_id': 'F02-MTA-1', 'rule_sha256': F02.RULE_SHA256})
        self.assertEqual((r['screen']['amplification'], r['screen']['stress'], r['screen']['ceiling_rps']), (6.43, 1.25, 300.0))
        self.assertEqual(r['screen']['amplification'], F02.RULE['amplification']['a_floor']['value'], 'the raise-only V1 floor')
        self.assertLessEqual(r['screen']['ceiling_rps'], ec.INTERNAL_CEILING_RPS, 'never above the guard internal ceiling')
        self.assertEqual((r['lane']['max_episodes'], r['lane']['regime'], r['lane']['scenario']), (5, 'small_sparse', 'E2'))
        self.assertEqual(r['lane']['params'], pl.FAMILIES['F02']['params'], '100 ms, the planner F02 rung')
        self.assertEqual(r['planner_budget_share'], pl.traffic_share('F02'))
        self.assertEqual(B.DECISION_LINE, 'ADOPT-AMENDMENT: F02-MTA-1-BOOTSTRAP-1 rule_sha256=' + B.RULE_SHA256)

    def test_amendment_leaves_f02_mta1_bytes_alone(self):
        """The F02-MTA-1 rule and module are untouched, so the lift's rule binding is the existing one."""
        self.assertEqual(F02.RULE_SHA256, common.sha256_obj(F02.RULE))
        self.assertNotIn('f02_bootstrap', common.read_text(F02.__file__))


class TestActivation(unittest.TestCase):
    def test_no_lift_is_inert(self):
        with tempfile.TemporaryDirectory() as d:
            st = B.status(d, d + '/approved')
            self.assertEqual(st['state'], B.INERT)
            self.assertIn('no adoption record', st['problems'][0])
            with self.assertRaises(B.LaneRefused):
                B.screen(d, d + '/approved')
            with self.assertRaises(B.LaneRefused):
                B.record(d, d + '/approved', obs('e1', 1.0))
            self.assertFalse(os.path.isdir(os.path.join(d, 'registry')), 'nothing written while inert')

    def test_lift_without_the_amendment_is_inert(self):
        with tempfile.TemporaryDirectory() as d:
            adopt(d)
            self.assertEqual(F02.adoption(d + '/approved')[1], [], 'the F02-MTA-1 lift itself verifies')
            st = B.status(d, d + '/approved')
            self.assertEqual(st['state'], B.INERT)
            self.assertIn('did not adopt the amendment', st['problems'][0])

    def test_decision_review_and_module_bytes_are_required(self):
        with tempfile.TemporaryDirectory() as d:
            adopt(d, conditions=[B.condition()], decision_line='ADOPT-AMENDMENT: something else')
            self.assertTrue(any('exact line' in x for x in B.activation(d + '/approved')))
        with tempfile.TemporaryDirectory() as d:
            adopt(d, conditions=[B.condition()], review_names_amendment=False)
            self.assertTrue(any('review does not name' in x for x in B.activation(d + '/approved')))
        with tempfile.TemporaryDirectory() as d:
            adopt(d, conditions=[dict(B.condition(), rule_sha256='0' * 64)])
            self.assertTrue(any('new review and decision' in x for x in B.activation(d + '/approved')))
        with tempfile.TemporaryDirectory() as d:
            adopt(d, conditions=[B.condition()])
            self.assertEqual(B.activation(d + '/approved'), [])
            other = put(d + '/edited.py', '# edited amendment bytes\n')
            self.assertTrue(any('reviewed bytes' in x for x in B.activation(d + '/approved', module_path=other)))
            os.chmod(d + '/in/DECISION.md', 0o644)
            put(d + '/in/DECISION.md', 'changed\n')
            self.assertEqual(B.status(d, d + '/approved')['state'], B.INERT, 'a changed decision voids the lift')


class TestLane(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name
        self.ap = self.d + '/approved'
        adopt(self.d, conditions=[B.condition()])

    def tearDown(self):
        self.tmp.cleanup()

    def test_open_lane_screen_is_canonical_and_bounded(self):
        st = B.status(self.d, self.ap)
        self.assertEqual((st['state'], st['used'], st['remaining']), (B.OPEN, 0, 5))
        s, basis = B.screen(self.d, self.ap)
        self.assertEqual(s, {'metric': 'internal_http_rps', 'amplification': 6.43, 'stress': 1.25, 'ceiling_rps': 300.0})
        self.assertEqual(ec.encode(s), ec.encode(B.screen(self.d, self.ap)[0]), 'byte-stable')
        self.assertEqual(ec.encode(s), b'{"amplification":6.43,"ceiling_rps":300.0,"metric":"internal_http_rps","stress":1.25}')
        self.assertIn('BOOTSTRAP 1/5', basis)

    def test_screen_bounds_refuse(self):
        good = {'amplification': 6.43, 'stress': 1.25, 'ceiling_rps': 300.0}
        self.assertEqual(B.check_screen(good, 6.43)['amplification'], 6.43)
        for bad in ({'stress': 1.2}, {'stress': 0.9}, {'ceiling_rps': 301.0}, {'ceiling_rps': 0}, {'amplification': 6.42},
                    {'amplification': 0.5}, {'amplification': 1001.0}, {'amplification': True}):
            with self.assertRaises(B.LaneRefused, msg=bad):
                B.check_screen(dict(good, **bad), 6.43)
        with self.assertRaises(B.LaneRefused):
            B.check_screen({'amplification': 6.43, 'stress': 1.25}, 6.43)   # missing ceiling: refused, never defaulted

    def test_five_clean_episodes_close_the_lane_and_the_ordinary_rule_derives(self):
        for i, a in enumerate((1.0, 1.9, 6.43, 1.2, 1.04), 1):
            st = B.record(self.d, self.ap, obs('ep-%d' % i, a))
            self.assertFalse(st['void'])
            self.assertEqual(st['used'], i)
        self.assertEqual(st['state'], B.CLOSED)
        with self.assertRaises(B.LaneRefused):
            B.record(self.d, self.ap, obs('ep-6', 1.0))
        s, basis = B.screen(self.d, self.ap)
        self.assertEqual((s['amplification'], s['stress'], s['ceiling_rps']), (6.43, 1.25, 300.0))
        self.assertTrue(basis.startswith('DERIVED n=5'), basis)
        files = sorted(os.listdir(os.path.join(self.d, 'registry', 'f02-mta1', 'bootstrap')))
        self.assertEqual(len(files), 5)
        self.assertTrue(all(os.stat(os.path.join(self.d, 'registry', 'f02-mta1', 'bootstrap', f)).st_mode & 0o777 == 0o444 for f in files))

    def _assert_void(self):
        st = B.status(self.d, self.ap)
        self.assertEqual(st['state'], B.VOID)
        self.assertEqual(len(F02.voids(self.d)), 1)
        c = F02.admission_causes({'step_id': 'a'}, {'prediction': {}}, store=self.d)
        self.assertEqual(c[0][0], 'AUTHORIZATION_REQUIRED', 'the hold is re-imposed')
        with self.assertRaises(B.LaneRefused):
            B.screen(self.d, self.ap)
        with self.assertRaises(B.LaneRefused):
            B.record(self.d, self.ap, obs('ep-next', 1.0))

    def test_amp_above_the_floor_voids(self):
        B.record(self.d, self.ap, obs('ep-1', 2.0))
        st = B.record(self.d, self.ap, obs('ep-2', 6.44))
        self.assertTrue(st['void'] and st['void_record'])
        self._assert_void()

    def test_breaching_tick_voids(self):
        st = B.record(self.d, self.ap, obs('ep-1', 1.0, breaching=1))
        self.assertTrue(st['void'])
        self._assert_void()

    def test_observation_refusals(self):
        for o in (obs('x', 1.0, regime='small_dense'), obs('x', 1.0, prov='ESTIMATE'), dict(obs('x', 1.0), stage='E3'),
                  {k: v for k, v in obs('x', 1.0).items() if k != 'breaching_ticks'}, dict(obs('x', 1.0), actuator='F-ERROR-RATE')):
            with self.assertRaises(B.LaneRefused):
                B.record(self.d, self.ap, o)
        B.record(self.d, self.ap, obs('x', 1.0))
        with self.assertRaises(B.LaneRefused):
            B.record(self.d, self.ap, obs('x', 1.0))   # recorded once

    def test_edited_lane_record_fails_closed(self):
        B.record(self.d, self.ap, obs('ep-1', 1.0))
        d = os.path.join(self.d, 'registry', 'f02-mta1', 'bootstrap')
        p = os.path.join(d, os.listdir(d)[0])
        os.chmod(p, 0o644)
        put(p, common.read_text(p).replace('"value": 1.0', '"value": 0.5'))
        self.assertEqual(B.status(self.d, self.ap)['state'], B.VOID)
        with self.assertRaises(B.LaneRefused):
            B.screen(self.d, self.ap)


class TestOneCommandStaysHeld(unittest.TestCase):
    def test_f02_is_refused_even_with_the_lift_and_amendment(self):
        with tempfile.TemporaryDirectory() as d:
            self.assertIn('RELEASE_CHANGE_REQUIRED', ' '.join(pl.hold_problems('F02', d)))
            adopt(d, conditions=[B.condition()])
            self.assertEqual(B.status(d, d + '/approved')['state'], B.OPEN)
            hp = pl.hold_problems('F02', d)
            self.assertTrue(hp and all('lift verifies, but' in x for x in hp), hp)
            self.assertTrue(any('RELEASE_CHANGE_REQUIRED' in x and 'v2FrontDoor' in x for x in hp), hp)
            self.assertIn('is held', pl.offer_problem('F02', store_root=d))
        self.assertIn('F-SERVICE-LATENCY (F02) runs only behind', common.read_text(fi.__file__),
                      'family_inputs still refuses F02 without sealed options')


@unittest.skipUnless(os.path.isdir(os.path.join(ARENA, 'internal', 'episodeharness')), 'arena source not present')
class TestReleaseE2Parity(unittest.TestCase):
    """The finding behind planner.F02_E2_PARITY, pinned on the release source text (read-only): if any of these lines
    changes, the finding must be re-derived (it may then be resolvable)."""

    def src(self, rel):
        return common.read_text(os.path.join(ARENA, rel))

    def test_options_replace_the_front_door(self):
        gate = self.src('cmd/arena-gate/experiment_v2.go')
        self.assertIn('front, err := v2FrontDoor(sc, cfg)', gate)
        self.assertIn('return sc.WithFactoryLoadTraffic(plan)', gate)
        run = self.src('cmd/arena-gate/run.go')
        self.assertIn('episodeSpec(cfg.Episode.World, scenario, episodeID, frun != nil || optionsSHA256 != "")', run)
        self.assertIn('return world.LoadProfileSpec(episodeID), nil', run)
        exp = self.src('internal/episodeharness/experiment_v2.go')
        self.assertIn('case !healthyLoadProfileTraffic(p.Traffic) || knownTraffic(p.Traffic):', exp)
        sc = self.src('internal/episodeharness/scenario.go')
        self.assertIn('Traffic           = trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}', sc)

    def test_default_e2_onset_range_is_unreachable(self):
        sc, on = self.src('internal/episodeharness/scenario.go'), self.src('internal/episodeharness/onset.go')
        self.assertIn('schedule(f, 3*time.Minute, 4*time.Minute)', sc)
        self.assertIn('ObservationWindow = 12 * time.Minute', sc)
        self.assertIn('MinBaselineBeforeOnset = 2 * time.Minute', on)
        self.assertIn('MinRecoveryTailAfterFaults = 2 * time.Minute', on)
        # onset.go onsetBounds for a v4 E2: low = 120 - 180, high = 720 - 120 - 60 (recovery observation) - (180 + 240)
        offset, ttl, window, rec_obs = 180, 240, 720, 60
        lo, hi = 120 - offset, window - 120 - rec_obs - (offset + ttl)
        self.assertEqual((offset + lo, offset + hi), (120, 300), 'default E2 onsets span [120 s, 300 s], 181 one-second steps')
        exp = self.src('internal/episodeharness/experiment_v2.go')
        self.assertIn('case onset < baseline+MinOnsetAfterBaseline:', exp)
        self.assertIn('MinExperimentBaseline = MinBaselineBeforeOnset', exp)
        self.assertEqual(ec.MIN_BASELINE_S + ec.MIN_ONSET_AFTER_BASELINE_S, 180, 'an options onset is never below 180 s')
        with self.assertRaises(ec.ExecutorConfigError):
            ec._timing({'observation_window_s': 720, 'baseline_s': 120, 'faults': [{'onset_s': 120, 'ttl_s': 240}],
                        'onset_jitter_s': 180, 'recovery_observation_s': 60, 'recovery_grace_s': 180})

    def test_phase_values_reproducible_but_not_the_version(self):
        ad = self.src('internal/episodeharness/adaptive.go')
        m = re.search(r'var DefaultPhasePolicy = PhasePolicy\{(.*?)\n\}', ad, re.S)
        self.assertIsNotNone(m)
        go = dict(re.findall(r'(\w+):\s+([^,\n]+),', m.group(1)))
        dur = lambda s: {'time.Minute': 60, '5 * time.Minute': 300, '2 * time.Minute': 120}.get(s) or int(s.split(' ')[0])  # noqa: E731
        want = {'baseline_consecutive': int(go['BaselineConsecutive']), 'baseline_poll_s': dur(go['BaselinePoll']),
                'baseline_timeout_s': dur(go['BaselineTimeout']), 'healthy_min_observation_s': dur(go['HealthyMinObservation']),
                'effect_min_evidence_s': dur(go['EffectMinEvidence']), 'effect_consecutive': int(go['EffectConsecutive']),
                'effect_poll_s': dur(go['EffectPoll']), 'recovery_min_evidence_s': dur(go['RecoveryMinEvidence']),
                'recovery_consecutive': int(go['RecoveryConsecutive']), 'recovery_poll_s': dur(go['RecoveryPoll'])}
        self.assertEqual(want, ec.DEFAULT_PHASE_POLICY)
        self.assertEqual((want['effect_min_evidence_s'], want['effect_consecutive'], want['effect_poll_s']), (60, 2, 15))
        t = ec._timing({'observation_window_s': 720, 'baseline_s': 120, 'faults': [{'onset_s': 180, 'ttl_s': 240}],
                        'onset_jitter_s': 120, 'recovery_observation_s': 60, 'recovery_grace_s': 180})
        self.assertEqual(ec._phase_policy(dict(ec.DEFAULT_PHASE_POLICY), t), ec.DEFAULT_PHASE_POLICY, 'the values close')
        self.assertIn('const PhasePolicyVersion = "arena.phase-policy.v1"', ad)
        exp = self.src('internal/episodeharness/experiment_v2.go')
        self.assertIn('const ExperimentPhasePolicyVersion = "arena.phase-policy.v2"', exp)
        self.assertIn('if declared && pp.Version != ExperimentPhasePolicyVersion {', exp)
        self.assertIn('case o.Schema == ExperimentOptionsSchemaV2 && o.PhasePolicy == nil:', exp)
        self.assertIn('o.PreInjectionScreen != nil || o.RecoveryAnchor != nil || o.ScrapeIntervalS != 0) && o.Schema != '
                      'ExperimentOptionsSchemaV2', exp, 'the screen exists only under v2')


if __name__ == '__main__':
    unittest.main()
