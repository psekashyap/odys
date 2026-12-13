"""Evidence-quality rules (post-cycle fix, item 1): robust signal grading, the traffic-drop band, sustained moderate latency,
non-localizing signals, the metric lock-contention signature, the explaining-set grade share, NODATA rounds and the
leader's own onset in the rollout gate. SYNTHETIC data only (no real episode data).

    python3 -I -B apps/odys-brain/tests/test_evidence_quality.py
"""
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
from odys_brain import decide as decide_mod, hypotheses, investigate as inv_mod, queries  # noqa: E402
from odys_brain.common import sha256_bytes  # noqa: E402
from odys_brain.view import BUCKET_S, SUSTAIN_CONFIRM, Signal, View  # noqa: E402

T0 = synth.T0
BASE_LAST = 7          # buckets 0..7 are the baseline (120 s)


def sig(kind, values, key_rest=('svc-000',)):
    """A Signal over consecutive buckets 0..len-1 with the given values (None = no point), assessed."""
    s = Signal((kind,) + tuple(key_rest), {b: v for b, v in enumerate(values) if v is not None}, [0], 0)
    s.times = {b: T0 + BUCKET_S * b for b in range(len(values))}
    s.assess(BASE_LAST, len(values) - 1)
    return s


def view_of(raw):
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


class TestTrafficDropBand(unittest.TestCase):
    def test_quiet_bucket_inside_a_bursty_baseline_is_not_a_collapse(self):
        # a low-rate service whose healthy baseline already holds quiet buckets (and bursts that inflate its mean)
        s = sig('http_rate', [1, 0, 2, 0, 1, 0, 1, 2, 2.6, 3.2, 0, 0, 1.7])
        self.assertFalse(s.confirmed)
        self.assertEqual(s.anomalous, {})

    def test_steady_service_collapse_is_still_detected(self):
        s = sig('http_rate', [4.0, 4.1, 3.9, 4.0, 4.0, 4.1, 3.9, 4.0, 4.0, 0.4, 0.3, 0.4])
        self.assertTrue(s.confirmed)
        self.assertEqual(s.onset_bucket, 9)


class TestSustainedGrade(unittest.TestCase):
    base = [0.0] * 8

    def test_one_isolated_exceedance_is_not_evidence(self):
        s = sig('http_err', self.base + [0, 0.4, 0, 0, 0, 0, 0, 0])
        self.assertEqual(s.grade(8, 15), 'NONE')

    def test_an_exceedance_at_the_end_of_the_range_may_be_starting(self):
        s = sig('http_err', self.base + [0, 0, 0, 0, 0, 0, 0, 0.4])
        self.assertEqual(s.grade(8, 15), 'WEAK')

    def test_sustained_confirmed_run_is_strong(self):
        s = sig('http_err', self.base + [0.4, 0.5, 0.4, 0, 0.5, 0.4])
        self.assertEqual(s.grade(8, 13), 'STRONG')

    def test_a_short_confirmed_burst_long_ago_is_weak_not_strong(self):
        s = sig('http_err', self.base + [0.4, 0.5] + [0.0] * 10)
        self.assertTrue(s.confirmed)
        self.assertEqual(s.grade(8, 19), 'WEAK')


class TestSustainedModerateLatency(unittest.TestCase):
    base = [0.060, 0.061, 0.059, 0.060, 0.062, 0.060, 0.061, 0.059]

    def test_sustained_plus_80_percent_confirms_after_the_sustain_run(self):
        s = sig('http_lat', self.base + [0.108] * 6)
        self.assertTrue(s.confirmed)
        self.assertEqual((s.onset_bucket, s.confirm_bucket), (8, 8 + SUSTAIN_CONFIRM - 1))
        self.assertEqual(sorted(s.anomalous), list(range(8, 14)))

    def test_a_short_moderate_excursion_never_confirms(self):
        s = sig('http_lat', self.base + [0.108] * (SUSTAIN_CONFIRM - 1) + [0.060, 0.108, 0.108])
        self.assertFalse(s.confirmed)
        self.assertEqual(s.anomalous, {})

    def test_a_doubling_still_confirms_in_two_buckets(self):
        s = sig('http_lat', self.base + [0.130, 0.130])
        self.assertEqual((s.onset_bucket, s.confirm_bucket), (8, 9))


class _Det:
    @staticmethod
    def of(signals):
        return {'signals': {s.key: s for s in signals}, 'confirmed': [s for s in signals if s.confirmed], 'events': []}


class TestNonLocalizingSignals(unittest.TestCase):
    def test_traffic_drop_and_inherited_errors_implicate_indirectly(self):
        base = [0.0] * 8
        own = sig('http_err', base + [0.4, 0.4, 0.4], ('svc-001',))
        caller_err = sig('http_err', base + [0.4, 0.4, 0.4], ('svc-000',))
        caller_dn = sig('dn_err', base + [0.4, 0.4, 0.4], ('svc-000', 'c0'))
        drop = sig('http_rate', [4.0] * 8 + [0.4, 0.4, 0.4], ('svc-009',))
        hyps = hypotheses.generate(None, _Det.of([own, caller_err, caller_dn, drop]), {})
        direct = {h['suspected_component']: h['direct'] for h in hyps if h['mechanism'] != 'UNKNOWN'}
        self.assertEqual(direct, {'svc-001': True, 'svc-000': False, 'svc-009': False})


class TestExplainingShare(unittest.TestCase):
    def hyp(self, mech, svc, direct=True):
        c = ('service', svc)
        return {'hypothesis_id': hypotheses.hid(mech, c), 'mechanism': mech, 'component': c, 'direct': direct,
                'suspected_component': svc}

    def test_upstream_and_unrelated_rivals_are_set_aside_callees_are_not(self):
        lead = self.hyp('BAD_DEPLOY', 'svc-001')
        rivals = [self.hyp('ERROR_RATE', 'svc-001'), self.hyp('ERROR_RATE', 'svc-000'), self.hyp('ERROR_RATE', 'svc-002'),
                  self.hyp('ERROR_RATE', 'svc-010')]
        unk = {'hypothesis_id': 'h-unknown-incident', 'mechanism': 'UNKNOWN', 'component': ('incident',)}
        hyps = [lead] + rivals + [unk]
        state = dict(zip([h['hypothesis_id'] for h in hyps], [0.5, 0.1, 0.15, 0.1, 0.1, 0.05]))
        edges = {'svc-000': {'svc-001': 0}, 'svc-001': {'svc-002': 1}}   # svc-000 -> svc-001 -> svc-002; svc-010 apart
        share, aside = decide_mod.explaining_share(lead, hyps, state, edges, {'confirmed': []})
        self.assertEqual(aside, sorted(['h-error-rate-svc-000', 'h-error-rate-svc-010']))
        self.assertAlmostEqual(share, 0.5 / (0.5 + 0.1 + 0.1 + 0.05), places=5)

    def test_indirect_leader_or_unobserved_callees_set_nothing_aside(self):
        lead = self.hyp('POD_CRASH', 'svc-006', direct=False)
        other = self.hyp('ERROR_RATE', 'svc-000')
        state = {lead['hypothesis_id']: 0.3, other['hypothesis_id']: 0.7}
        self.assertEqual(decide_mod.explaining_share(lead, [lead, other], state, {}, {'confirmed': []}), (0.3, []))
        lead2 = self.hyp('ERROR_RATE', 'svc-000')
        dn = sig('dn_err', [0.0] * 8 + [0.4, 0.4], ('svc-000', 'c0'))
        st2 = {lead2['hypothesis_id']: 0.4, lead['hypothesis_id']: 0.6}
        self.assertEqual(decide_mod.explaining_share(lead2, [lead2, lead], st2, {}, {'confirmed': [dn]}), (0.4, []))


class TestMetricLockSignature(unittest.TestCase):
    def test_write_failures_in_op_counters_carry_the_signature_once(self):
        v = view_of(synth.build('db'))
        t = T0 + 450.0
        from odys_brain.view import detect
        det = detect(v, t)
        comp = ('datastore', 'svc-001', 'd0', 'postgres')
        h = {'hypothesis_id': hypotheses.hid('DB_LOCK_CONTENTION', comp), 'mechanism': 'DB_LOCK_CONTENTION',
             'component': comp, 'suspected_component': hypotheses.comp_name(comp), 'callers': []}
        ctx = {'t': t, 'onset': det['onset'], 'signals': det['signals'], 'post_lo_b': v.bucket(det['onset']) + 1,
               'post_hi_b': v.bucket(t), 'hyps': [h]}
        res = queries.metric_range(v, ctx, 'datastore:svc-001/d0/postgres')
        reasons = [r for _, r, _ in res.effects[h['hypothesis_id']]]
        self.assertIn(queries.LOCK_SIGNATURE, reasons)
        logs = queries.log_search(v, ctx, 'service:svc-001')       # the same fact is not weighed twice
        self.assertNotIn(queries.LOCK_SIGNATURE, [r for _, r, _ in logs.effects.get(h['hypothesis_id'], [])])

    def test_no_op_labelled_counters_no_metric_signature(self):
        v = view_of(synth.build('healthy'))
        ctx = {'t': T0 + 450.0, 'onset': T0 + 300.0, 'signals': v.signals(T0 + 450.0)}
        self.assertFalse((queries.lock_signature(v, ctx, 'svc-001', 'd0', 'postgres') or {}).get('signature'))


class TestNodataRound(unittest.TestCase):
    def test_a_nodata_round_after_informative_rounds_voids_nothing(self):
        hs = [{'hypothesis_id': 'h-a', 'mechanism': 'ERROR_RATE', 'component': ('service', 'svc-a'), 'callers': [],
               'prior': 0.5},
              {'hypothesis_id': 'h-unknown-incident', 'mechanism': 'UNKNOWN', 'component': ('incident',), 'callers': [],
               'prior': 0.5}]
        calls = []

        class R(queries.Result):
            pass

        def fake_run(view, ctx, kind, target):
            calls.append(kind)
            r = R(kind, target)
            r.nodata = len(calls) > 3           # the first round informs, the later ones find no data
            if not r.nodata:
                k = r.ev('METRIC', '/metrics/0', 'x')
                r.effect(hs[0], 2.0, 'support', [k])
            return r
        real = inv_mod.queries.run
        inv_mod.queries.run = fake_run
        try:
            from odys_brain.investigate import Evidence, investigate
            out = investigate(None, {'t': T0, 'scores': [], 'offered': 0}, hs, Evidence('0' * 64))
        finally:
            inv_mod.queries.run = real
        self.assertNotEqual(out['termination'], 'INSUFFICIENT_EVIDENCE')
        self.assertGreater(out['state']['h-a'], 0.5)


if __name__ == '__main__':
    unittest.main()
