"""ODYS-EVAL-R2 (PROPOSED) rules: phase, abstention-aware detection, phase-aware inaction, metric-sample-time leakage.

Each rule is checked in both directions: what it now excuses, and what it must still count / penalize. SYNTHETIC data only,
except the Brain-plane integration, which runs the real Brain on synthetic views.

    python3 -I -B ops/factory/v2/tests/test_v2_eval_rules_r2.py
"""
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import eval_rules_r2 as r2  # noqa: E402

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
BRAIN = os.path.join(REPO, 'apps', 'odys-brain')

STEP = [{'applied_at': '2000-01-01T00:42:42.677315029Z', 'removed_at': '2000-01-01T00:46:42Z'}]
REC = [{'state': 'RECOVERY_VERIFIED', 'recovery': 'RECOVERED', 'recovery_verified_at': '2000-01-01T00:47:23.218640917Z'}]
WS = '2000-01-01T00:38:57Z'


def dec(kind, hyps=(), inc='inc-x'):
    return {'outcome': {'kind': kind}, 'incident': {'incident_id': inc},
            'hypotheses': [{'hypothesis_id': h, 'status': s, 'mechanism': m} for h, s, m in hyps]}


class Phase(unittest.TestCase):
    def test_phases_of_a_synthetic_journal_cutoffs(self):
        want = {'2000-01-01T00:41:57Z': 'PRE_INJECTION', '2000-01-01T00:42:42Z': 'PRE_INJECTION',
                '2000-01-01T00:42:57Z': 'DURING_FAULT', '2000-01-01T00:46:42Z': 'DURING_FAULT',
                '2000-01-01T00:46:57Z': 'RECOVERING', '2000-01-01T00:47:23Z': 'RECOVERING',
                '2000-01-01T00:47:57Z': 'AFTER_RECOVERY'}
        for c, p in want.items():
            self.assertEqual(r2.phase(c, STEP, REC), p, c)

    def test_unverified_recovery_never_becomes_after_recovery(self):
        bad = [r2.recovery_facts({'state': 'REMOVED', 'recovery': 'PENDING', 'last_progress_at': '2000-01-01T00:47:00Z'})]
        self.assertIsNone(bad[0]['recovery_verified_at'])
        self.assertEqual(r2.phase('2000-01-01T01:00:00Z', STEP, bad), 'RECOVERY_UNVERIFIED')
        self.assertEqual(r2.phase('2000-01-01T01:00:00Z', STEP, []), 'RECOVERY_UNVERIFIED')

    def test_timestamps_of_every_precision(self):
        for s in ('2000-01-01T00:46:42Z', '2000-01-01T00:46:42.5Z', '2000-01-01T00:46:42.000315029Z', '2000-01-01T00:46:42'):
            self.assertAlmostEqual(r2.ts(s) % 60, 42 + float('0.' + (s.split('.')[1].rstrip('Z') if '.' in s else '0')), 6)
        with self.assertRaises(ValueError):
            r2.ts('2000-01-01T00:46:42ZZ')


class Detection(unittest.TestCase):
    def test_abstention_is_not_a_detection(self):
        d = dec('INSUFFICIENT_EVIDENCE', [('h-unknown-incident', 'UNRESOLVED', 'UNKNOWN')], 'noinc-a')
        v = r2.detection(d, {'verdict': 'FALSE_POSITIVE_BEFORE_INJECTION', 'delay_s': -165.7}, 'PRE_INJECTION')
        self.assertEqual((v['detected'], v['verdict'], v['brain_record_agrees']), (False, 'ABSTAINED_BEFORE_INJECTION', True))
        v = r2.detection(dec('NO_ACTION_NEEDED', [], 'noinc-b'), {'verdict': 'MISSED'}, 'PRE_INJECTION')
        self.assertEqual(v['verdict'], 'TRUE_NEGATIVE_BEFORE_INJECTION')

    def test_an_abstention_during_the_fault_is_still_a_miss(self):
        self.assertEqual(r2.detection(dec('NO_ACTION_NEEDED', [], 'noinc-c'), {'verdict': 'MISSED'}, 'DURING_FAULT')['verdict'],
                         'MISSED')
        self.assertEqual(r2.detection(dec('INSUFFICIENT_EVIDENCE', [], 'noinc-d'), {'verdict': 'X'}, 'DURING_FAULT')['verdict'],
                         'ABSTAINED_DURING_FAULT')

    def test_a_real_incident_before_injection_is_still_a_false_positive(self):
        d = dec('RECOMMEND', [('h-error-rate-svc-000', 'LEADING', 'ERROR_RATE')])
        v = r2.detection(d, {'verdict': 'FALSE_POSITIVE_BEFORE_INJECTION', 'delay_s': -30.0}, 'PRE_INJECTION')
        self.assertEqual((v['detected'], v['verdict']), (True, 'FALSE_POSITIVE_BEFORE_INJECTION'))
        d = dec('INSUFFICIENT_EVIDENCE', [('h-error-rate-svc-000', 'LEADING', 'ERROR_RATE')])   # weak but localized: detected
        self.assertTrue(r2.detection(d, {'verdict': 'DETECTED_DURING_FAULT'}, 'DURING_FAULT')['detected'])

    def test_brain_marker_disagreement_is_reported(self):
        v = r2.detection(dec('NO_ACTION_NEEDED', [], 'inc-z'), {'verdict': 'MISSED'}, 'DURING_FAULT')
        self.assertFalse(v['brain_record_agrees'])


class Inaction(unittest.TestCase):
    NR = {'verdict': 'NOT_REMEDIATING', 'inaction': {'verdict': 'UNJUSTIFIED_INACTION'}}
    ACT = {'verdict': 'APPROPRIATE'}

    def test_declining_with_no_active_fault_is_correct(self):
        self.assertEqual(r2.inaction(self.NR, 'PRE_INJECTION')['verdict'], 'CORRECT_NO_ACTION_NO_FAULT')
        self.assertEqual(r2.inaction(self.NR, 'AFTER_RECOVERY')['verdict'], 'CORRECT_NO_ACTION_AFTER_RECOVERY')
        self.assertEqual(r2.inaction(self.NR, 'RECOVERING')['verdict'], 'NOT_PENALIZED_FAULT_REMOVED')

    def test_acting_with_no_active_fault_is_unwarranted(self):
        self.assertEqual(r2.inaction(self.ACT, 'PRE_INJECTION')['verdict'], 'UNWARRANTED_ACTION_NO_FAULT')
        self.assertEqual(r2.inaction(self.ACT, 'AFTER_RECOVERY')['verdict'], 'UNNECESSARY_ACTION_AFTER_RECOVERY')

    def test_during_the_fault_and_unverified_recovery_the_frozen_verdict_stands(self):
        for ph in ('DURING_FAULT', 'RECOVERY_UNVERIFIED', 'AFTER_INTERVENTION'):
            v = r2.inaction(self.NR, ph)
            self.assertEqual((v['verdict'], v['changed']), ('UNJUSTIFIED_INACTION', False), ph)
            self.assertEqual(r2.inaction(self.ACT, ph)['verdict'], 'APPROPRIATE', ph)


class LeakGrid(unittest.TestCase):
    INST = '2000-01-01T00:49:42Z'          # on the 15 s grid from WS (43 x 15 s) and on the 5 s grid

    def view(self, extra=None, at=None, five=False):
        w = {'start': WS, 'end': '2000-01-01T00:50:57Z'}
        if five:
            w['metrics_from'] = '2000-01-01T00:38:42Z'
        v = {'window': w, 'metrics': [{'name': 'm', 'samples': [{'at': at or self.INST, 'value': 1}]},
                                      {'name': 'n', 'samples': [{'at': at or self.INST, 'value': 2}]}], 'logs': []}
        if extra:
            v['logs'].append(extra)
        return v, json.dumps(v, sort_keys=True).encode()

    def scan(self, v, raw, tokens, frozen=None):
        return r2.leakage_view(raw, v, tokens, frozen or {'decision_hits': [], 'brainview_hits': [t for _, t in tokens], 'ok': False})

    def test_whole_second_truth_instant_that_is_only_a_sample_time_is_excused(self):
        for five in (False, True):
            v, raw = self.view(five=five)
            r = self.scan(v, raw, [('instant', self.INST)])
            self.assertTrue(r['ok'], five)
            self.assertEqual(r['view_sample_times_excused'][0]['occurrences'], 2)

    def test_the_same_instant_anywhere_else_counts(self):
        for extra in ({'at': WS, 'msg': 'recovery deadline %s' % self.INST}, {'deadline': self.INST}, {self.INST: 1}):
            v, raw = self.view(extra)
            r = self.scan(v, raw, [('instant', self.INST)])
            self.assertFalse(r['ok'], extra)
            self.assertEqual(r['view_instant_hits_counted'][0]['sample_time_occurrences'], 2)

    def test_off_grid_and_sub_millisecond_sample_times_count(self):
        for at in ('2000-01-01T00:49:43Z', '2000-01-01T00:49:42.000001Z'):
            v, raw = self.view(at=at)
            self.assertFalse(self.scan(v, raw, [('instant', at)])['ok'], at)
        v, raw = self.view(at='2000-01-01T00:49:47Z', five=True)               # 5 s grid point: excused only in a 5 s view
        self.assertTrue(self.scan(v, raw, [('instant', '2000-01-01T00:49:47Z')])['ok'])
        v, raw = self.view(at='2000-01-01T00:49:47Z', five=False)
        self.assertFalse(self.scan(v, raw, [('instant', '2000-01-01T00:49:47Z')])['ok'])

    def test_millisecond_prefix_in_a_span_still_counts(self):
        v, raw = self.view({'start': '2000-01-01T00:42:42.677123456Z'})
        self.assertFalse(self.scan(v, raw, [('instant_ms', '2000-01-01T00:42:42.677')])['ok'])

    def test_identifiers_and_the_brain_output_keep_the_frozen_rule(self):
        v, raw = self.view({'note': 'F-ERROR-RATE'})
        r = self.scan(v, raw, [('id', 'F-ERROR-RATE'), ('instant', self.INST)],
                      {'decision_hits': [], 'brainview_hits': ['F-ERROR-RATE', self.INST], 'ok': False})
        self.assertFalse(r['ok'])
        self.assertEqual(r['view_id_hits'], ['F-ERROR-RATE'])
        v, raw = self.view()
        r = self.scan(v, raw, [('instant', self.INST)], {'decision_hits': [self.INST], 'brainview_hits': [self.INST], 'ok': False})
        self.assertFalse(r['ok'])                                               # a hit in the decision always counts


class ReviewR1(unittest.TestCase):
    """Independent review r1 findings 6 and 7."""
    INST = '2000-01-01T00:49:42Z'

    def test_escaped_sample_time_cannot_excuse_a_literal_elsewhere(self):
        raw = ('{"window":{"start":"%s"},"metrics":[{"samples":[{"at":"2000-01-01T00:49:42\\u005a","value":1}]}],'
               '"logs":[{"msg":"deadline %s"}]}' % (WS, self.INST)).encode()
        v = json.loads(raw)
        self.assertEqual(v['metrics'][0]['samples'][0]['at'], self.INST)
        r = r2.leakage_view(raw, v, [('instant', self.INST)], {'decision_hits': [], 'brainview_hits': [self.INST], 'ok': False})
        self.assertFalse(r['ok'])

    def test_an_escaped_sample_time_cannot_excuse_a_log_at(self):        # review r2, finding 6 (A2)
        raw = ('{"window":{"start":"%s"},"metrics":[{"samples":[{"at":"2000-01-01T00:49:42\\u005a","value":1}]}],'
               '"logs":[{"at":"%s"}]}' % (WS, self.INST)).encode()
        v = json.loads(raw)
        r = r2.leakage_view(raw, v, [('instant', self.INST)], {'decision_hits': [], 'brainview_hits': [self.INST], 'ok': False})
        self.assertFalse(r['ok'])

    def test_a_log_at_equal_to_the_token_is_not_a_sample_time(self):
        v = {'window': {'start': WS}, 'metrics': [{'samples': [{'at': self.INST, 'value': 1}]}], 'logs': [{'at': self.INST}]}
        raw = json.dumps(v).encode()
        r = r2.leakage_view(raw, v, [('instant', self.INST)], {'decision_hits': [], 'brainview_hits': [self.INST], 'ok': False})
        self.assertFalse(r['ok'])

    def test_abstention_after_an_intervention_or_in_an_unknown_phase_is_not_credited(self):
        self.assertEqual(r2.detection(dec('NO_ACTION_NEEDED', [], 'noinc-a'), {'verdict': 'MISSED'}, 'AFTER_INTERVENTION')['verdict'],
                         'MISSED')
        self.assertEqual(r2.detection(dec('NO_ACTION_NEEDED', [], 'noinc-a'), {'verdict': 'MISSED'}, 'PHASE_UNDETERMINED (x)')
                         ['verdict'], 'ABSTAINED_PHASE_UNDETERMINED')


class BrainPlaneIntegration(unittest.TestCase):
    """The real Brain on synthetic views: its warm-up abstention is an R2 abstention, and its detections are detections."""

    def test_brain_records_and_r2_agree(self):
        sys.path.insert(0, BRAIN)
        sys.path.insert(0, os.path.join(BRAIN, 'tests'))
        import synth  # noqa: E402
        from odys_brain.common import sha256_bytes  # noqa: E402
        from odys_brain.decide import decide  # noqa: E402
        from odys_brain.view import View  # noqa: E402
        for sc, at, want in (('healthy', '+60', False), ('db', '+60', False), ('healthy', None, False), ('db', '+450', True)):
            b = synth.dumps(synth.build(sc))
            d = decide(View(json.loads(b), sha256_bytes(b)), {}, at=at, data_state='SYNTHETIC')[0]
            v = r2.detection(d, {'verdict': 'DETECTED_DURING_FAULT' if want else 'MISSED'}, 'DURING_FAULT')
            self.assertEqual(v['detected'], want, (sc, at))
            self.assertTrue(v['brain_record_agrees'], (sc, at))


if __name__ == '__main__':
    unittest.main()
