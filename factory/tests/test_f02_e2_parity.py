"""The F02 options finding behind planner.F02_E2_PARITY: any experiment-options file turns an F-SERVICE-LATENCY run into a
version-8 E2 (Path B, V2-F02:E2v8/v1), never the ordinary version-4 E2. Offline, stdlib unittest; reads the arena source
read-only.

  python3 -I -B factory/tests/test_f02_e2_parity.py
"""
import os
import re
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
REPO = FACTORY
sys.path.insert(0, FACTORY)

from factory import common, executor_config as ec  # noqa: E402

ARENA = os.path.join(REPO, 'arena')


@unittest.skipUnless(os.path.isdir(os.path.join(ARENA, 'internal', 'episodeharness')), 'arena source not present')
class TestReleaseE2Parity(unittest.TestCase):
    """The finding behind planner.F02_E2_PARITY, pinned on the release source text (read-only): if any of these lines
    changes, the finding must be re-derived (it may then be resolvable)."""

    def src(self, rel):
        return common.read_text(os.path.join(ARENA, rel))

    def test_options_replace_the_front_door(self):
        gate = self.src('cmd/arena-gate/experiment_options.go')
        self.assertIn('front, err := v2FrontDoor(sc, cfg)', gate)
        self.assertIn('return sc.WithFactoryLoadTraffic(plan)', gate)
        run = self.src('cmd/arena-gate/run.go')
        self.assertIn('episodeSpec(cfg.Episode.World, scenario, episodeID, frun != nil || optionsSHA256 != "")', run)
        self.assertIn('return world.LoadProfileSpec(episodeID), nil', run)
        exp = self.src('internal/episodeharness/experiment_options.go')
        self.assertIn('case !healthyLoadProfileTraffic(p.Traffic) || knownTraffic(p.Traffic):', exp)
        sc = self.src('internal/episodeharness/scenario.go')
        self.assertIn('Traffic           = trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}', sc)

    def test_default_e2_onset_range_is_unreachable(self):
        sc, on = self.src('internal/episodeharness/scenario.go'), self.src('internal/episodeharness/onset.go')
        self.assertIn('schedule(f, 3*time.Minute, 4*time.Minute)', sc)
        # the capture window is the fixed 17 min (INTERFACES-2: 240 + 600 + 180 s); a v4 E2 schedule is still shifted within
        # the 12 min ScheduleHorizon
        m = re.search(r'\n\tObservationWindow += (\d+) \* time\.(Minute|Second)\n', sc)
        self.assertIsNotNone(m, 'episodeharness ObservationWindow')
        self.assertEqual(int(m.group(1)) * (60 if m.group(2) == 'Minute' else 1), 1020)
        self.assertIn('ScheduleHorizon = 12 * time.Minute', on)
        self.assertIn('MinBaselineBeforeOnset = 2 * time.Minute', on)
        self.assertIn('MinRecoveryTailAfterFaults = 2 * time.Minute', on)
        # onset.go onsetBounds for a v4 E2: low = 120 - 180, high = 720 (horizon) - 120 - 60 (recovery observation) - (180 + 240)
        offset, ttl, window, rec_obs = 180, 240, 720, 60
        lo, hi = 120 - offset, window - 120 - rec_obs - (offset + ttl)
        self.assertEqual((offset + lo, offset + hi), (120, 300), 'default E2 onsets span [120 s, 300 s], 181 one-second steps')
        exp = self.src('internal/episodeharness/experiment_options.go')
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
        exp = self.src('internal/episodeharness/experiment_options.go')
        self.assertIn('const ExperimentPhasePolicyVersion = "arena.phase-policy.v2"', exp)
        self.assertIn('if declared && pp.Version != ExperimentPhasePolicyVersion {', exp)
        self.assertIn('case o.Schema == ExperimentOptionsSchemaV2 && o.PhasePolicy == nil:', exp)
        self.assertIn('o.PreInjectionScreen != nil || o.RecoveryAnchor != nil || o.ScrapeIntervalS != 0) && o.Schema != '
                      'ExperimentOptionsSchemaV2', exp, 'the screen exists only under v2')


if __name__ == '__main__':
    unittest.main()
