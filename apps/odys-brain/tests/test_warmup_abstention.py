"""Warm-up and abstention: the Brain opens an incident only when the evidence available at the cutoff supports one.

Regression for a live pilot (its first two views): before the view holds its 120 s baseline plus 2
confirmation buckets the Brain must abstain (INSUFFICIENT_EVIDENCE, incident id 'noinc-...', confidence 0, no action) and
never open an incident; once the history exists a healthy view is NO_ACTION_NEEDED and a faulted one is detected as soon
as its signal confirms. Only view contents are used (no labels, scenario ids or truth). SYNTHETIC data only.

    python3 -I -B apps/odys-brain/tests/test_warmup_abstention.py
"""
import copy
import json
import os
import sys
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

import synth  # noqa: E402
from odys_brain.common import contracts, sha256_bytes  # noqa: E402
from odys_brain.decide import decide  # noqa: E402
from odys_brain.view import BASELINE_S, BUCKET_S, CONFIRM, View  # noqa: E402

HISTORY_S = BASELINE_S + BUCKET_S * CONFIRM        # 150 s


def view_of(raw):
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


def run(raw, at):
    d, t, side = decide(view_of(raw), {}, at=at, data_state='SYNTHETIC')
    assert contracts.problems(d) == [] and contracts.problems(t) == [] and contracts.decision_trace_problems(d, t) == []
    return d, side


def is_abstention(test, d, kind):
    test.assertEqual(d['outcome']['kind'], kind)
    test.assertTrue(d['incident']['incident_id'].startswith('noinc-'), d['incident']['incident_id'])
    test.assertEqual(d['candidate_actions'], [])
    test.assertEqual([h['hypothesis_id'] for h in d['hypotheses']], ['h-unknown-incident'])
    test.assertNotIn(d['hypotheses'][0]['status'], ('LEADING', 'SUPPORTED'))


def sparse(raw, keep=1):
    r = copy.deepcopy(raw)
    r['metrics'] = r['metrics'][:keep]
    r['traces'], r['logs'] = [], []
    return r


def no_telemetry(raw):
    r = copy.deepcopy(raw)
    r['metrics'], r['traces'], r['logs'] = [], [], []
    r['kubernetes'] = dict(r.get('kubernetes') or {}, events=[])
    return r


class WarmUp(unittest.TestCase):
    def test_before_history_every_view_abstains_without_an_incident(self):
        for sc in ('healthy', 'db', 'deploy', 'crash'):
            for at in ('+15', '+60', '+120', '+%d' % (HISTORY_S - 1)):
                d, side = run(synth.build(sc), at)
                is_abstention(self, d, 'INSUFFICIENT_EVIDENCE')
                self.assertEqual(d['confidence'], {'value': 0.0, 'evidence_grade': 'INSUFFICIENT'}, (sc, at))
                self.assertIsNone(d['expires_at'])
                self.assertFalse(side['detection']['detected'], (sc, at))

    def test_healthy_view_with_history_needs_no_action(self):
        for at in ('+%d' % HISTORY_S, '+300', '+600', None):
            d, side = run(synth.build('healthy'), at)
            is_abstention(self, d, 'NO_ACTION_NEEDED')
            self.assertFalse(side['detection']['detected'])

    def test_faulted_view_is_detected_once_its_signal_confirms(self):
        fault_s = synth.FAULT_FROM * BUCKET_S                 # 300 s: the synthetic fault's first bucket
        for sc in ('db', 'deploy', 'crash'):
            first = None
            for k in range(0, 13):                            # 5 s steps from the fault start
                d, side = run(synth.build(sc), '+%d' % (fault_s + 5 * k))
                if side['detection']['detected']:
                    first = 5 * k
                    self.assertTrue(d['incident']['incident_id'].startswith('inc-'), sc)
                    break
            self.assertIsNotNone(first, sc)
            self.assertLessEqual(first, BUCKET_S * (CONFIRM + 1), sc)     # no delay beyond the confirmation rule
            d, side = run(synth.build(sc), '+450')
            self.assertTrue(d['incident']['incident_id'].startswith('inc-'), sc)
            self.assertEqual(d['outcome']['kind'], 'RECOMMEND', sc)

    def test_sparse_view_abstains_early_and_opens_nothing_on_healthy_data(self):
        raw = sparse(synth.build('healthy'))
        d, _ = run(raw, '+60')
        is_abstention(self, d, 'INSUFFICIENT_EVIDENCE')
        d, side = run(raw, None)
        self.assertFalse(side['detection']['detected'])
        self.assertTrue(d['incident']['incident_id'].startswith('noinc-'))
        self.assertIn(d['outcome']['kind'], ('NO_ACTION_NEEDED', 'INSUFFICIENT_EVIDENCE'))

    def test_missing_telemetry_never_opens_an_incident(self):
        for sc in ('healthy', 'db'):
            for at in ('+60', '+300', None):
                d, side = run(no_telemetry(synth.build(sc)), at)
                is_abstention(self, d, 'INSUFFICIENT_EVIDENCE')
                self.assertFalse(side['detection']['detected'], (sc, at))

    def test_decision_does_not_depend_on_data_after_the_cutoff(self):
        healthy, db = synth.build('healthy'), synth.build('db')
        for at in ('+60', '+%d' % HISTORY_S, '+290'):            # before the synthetic fault: identical prefixes
            a, _ = run(healthy, at)
            b, _ = run(db, at)
            for k in ('outcome', 'confidence', 'candidate_actions'):
                self.assertEqual(a[k], b[k], (at, k))


if __name__ == '__main__':
    unittest.main()
