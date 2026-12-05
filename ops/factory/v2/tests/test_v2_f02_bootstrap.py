"""F02-MTA-1-BOOTSTRAP-1 (rules/f02_bootstrap.py; no adoption record activates it) and the one-command F02 options finding (planner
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

from v2 import common, executor_config as ec, planner as pl  # noqa: E402
from v2.rules import f02_bootstrap as B, f02_mta1 as F02  # noqa: E402

ARENA = os.path.join(REPO, 'arena')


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

    def test_amendment_leaves_f02_mta1_bytes_alone(self):
        """The F02-MTA-1 rule and module are untouched."""
        self.assertEqual(F02.RULE_SHA256, common.sha256_obj(F02.RULE))
        self.assertNotIn('f02_bootstrap', common.read_text(F02.__file__))


class TestNoActivation(unittest.TestCase):
    def test_the_lane_reads_no_lift_or_decision(self):
        # Rule 4: no adoption record activates the lane; its state comes from its own observation and void records
        self.assertFalse(hasattr(B, 'activation') or hasattr(B, 'DECISION_LINE'))
        with tempfile.TemporaryDirectory() as d:
            st = B.status(d)
            self.assertEqual((st['state'], st['used'], st['remaining']), (B.OPEN, 0, B.RULE['lane']['max_episodes']))
            screen, basis = B.screen(d)
            self.assertEqual(screen['amplification'], B.RULE['screen']['amplification'])
            self.assertTrue(basis.startswith('BOOTSTRAP 1/5'), basis)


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
