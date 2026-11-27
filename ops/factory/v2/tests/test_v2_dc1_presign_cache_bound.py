"""DC-1 v2 D-2 pre-sign cache-miss bound (planner.cache_bounded_http_per_request, docs/factory-v2/DC1V2-PRESIGN-CACHE-BOUND.md).

Offline, stdlib unittest. Fixtures (tests/fixtures/dc1_presign_bound/records.json) are REAL: planner records regenerated with the
installed 72427b7 factory-plan from each sealed episode's own world block, and the measured baseline is the release gate's own
baseline_median_internal_rps from the sealed experiment.log (6 F02 Path A episodes and one refused DC-1v2 episode; the
episode ids in the fixture are synthetic).

  python3 -I -B ops/factory/v2/tests/test_v2_dc1_presign_cache_bound.py
"""
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import planner as pl  # noqa: E402

FX = json.load(open(os.path.join(HERE, 'fixtures', 'dc1_presign_bound', 'records.json')))
SCREEN = {'amplification': 6.43, 'stress': 1.25, 'ceiling_rps': 300.0}   # the Path A floors the gate carried (DERIVED n=5)


def proj(b, k):
    return b * SCREEN['amplification'] * k * SCREEN['stress']


class Mirror(unittest.TestCase):
    def test_margin_zero_reproduces_every_real_record(self):
        for r in FX['measured'] + [FX['eligible_candidate']]:
            a = r['amplification']
            with self.subTest(r['key']):
                self.assertAlmostEqual(pl.cache_bounded_http_per_request(a, 0.0), a['http_per_request'], places=9)

    def test_bound_is_never_below_the_expected_rate_and_capped_at_all_miss(self):
        for r in FX['measured']:
            a = r['amplification']
            b = pl.cache_bounded_http_per_request(a)
            self.assertGreaterEqual(b + 1e-9, a['http_per_request'], r['key'])
            self.assertLessEqual(b, pl.cache_bounded_http_per_request(a, 1.0) + 1e-9, r['key'])

    def test_malformed_or_cyclic_records_refuse(self):
        with self.assertRaises(ValueError):
            pl.cache_bounded_http_per_request({})
        cyc = {'http_multiplicity': {'a': 1.0, 'b': 1.0}, 'traffic_entries': ['a'],
               'calls': [{'caller': 'a', 'target': 'b', 'route': False}, {'caller': 'b', 'target': 'a', 'route': False}]}
        with self.assertRaisesRegex(ValueError, 'cycle'):
            pl.cache_bounded_http_per_request(cyc)


class RealEvidence(unittest.TestCase):
    def test_the_bound_covers_every_measured_baseline(self):
        for r in FX['measured']:
            with self.subTest(r['key']):
                self.assertLessEqual(r['measured_baseline_internal_rps'],
                                     r['front_door_rps'] * pl.cache_bounded_http_per_request(r['amplification']))

    def test_the_refused_dc1v2_world_is_now_refused_at_selection(self):
        r = next(x for x in FX['measured'] if x['key'] == 'dc-1v2.12')
        a, rps, k = r['amplification'], r['front_door_rps'], 3
        self.assertLess(proj(rps * a['http_per_request'], k), SCREEN['ceiling_rps'], 'the old pre-sign admitted it (255.6)')
        self.assertGreaterEqual(proj(r['measured_baseline_internal_rps'], k), SCREEN['ceiling_rps'], 'the gate refused (363.6)')
        self.assertGreaterEqual(proj(rps * pl.cache_bounded_http_per_request(a), k), SCREEN['ceiling_rps'], 'the bound refuses')

    def test_an_eligible_world_stays_discoverable(self):
        c = FX['eligible_candidate']
        b = c['front_door_rps'] * pl.cache_bounded_http_per_request(c['amplification'])
        self.assertLess(proj(b, c['retry_bound']), SCREEN['ceiling_rps'], 'dc-1v2.176 (K 3) passes the bounded pre-sign')

    def test_the_margin_covers_the_largest_observed_cache_miss_excess(self):
        # recompute the realized miss excess of the refused world's cache edge (svc-013 -> svc-005) from its fixture is not possible
        # without telemetry; the constant is pinned to the review's recomputation over 21 sealed baselines (max +0.098)
        self.assertGreaterEqual(pl.DC1_CACHE_MISS_MARGIN, pl.DC1_CACHE_MISS_MAX_OBSERVED_EXCESS + 0.05)
        self.assertIn('ep-5e0000495e5e5e5e5e5e', pl.DC1_CACHE_MISS_EVIDENCE)

    def test_more_than_one_cache_aside_target_refuses(self):
        a = {'http_multiplicity': {'a': 1.0, 'b': 0.1, 'c': 0.1}, 'traffic_entries': ['a'],
             'calls': [{'caller': 'a', 'target': 'b', 'route': False}, {'caller': 'a', 'target': 'c', 'route': False}]}
        with self.assertRaisesRegex(ValueError, 'cache-aside targets'):
            pl.cache_bounded_http_per_request(a)
        ps, why = pl.dc1_presign({'amplification': dict(a, http_per_request=1.2, world_edges=[
            {'from': 'a', 'to': 'b', 'kind': 'sync', 'retry_count': 1}, {'from': 'a', 'to': 'c', 'kind': 'sync', 'retry_count': 1}])},
            1.0, 'a', 'b', None)
        self.assertIsNone(ps)
        self.assertIn('no cache-bounded baseline', why)


class PresignRecord(unittest.TestCase):
    def test_presign_carries_the_bound_and_the_expected_rate(self):
        r = next(x for x in FX['measured'] if x['key'] == 'dc-1v2.12')
        ps, why = pl.dc1_presign({'amplification': r['amplification'], 'world_bundle_sha256': 'x'}, r['front_door_rps'],
                                 'svc-001', 'svc-002', None)
        self.assertIsNone(ps)
        self.assertIn('>= ceiling', why, 'dc-1v2.12 is refused by the bounded D-2 pre-sign')


if __name__ == '__main__':
    unittest.main()
