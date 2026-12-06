"""Tests for science_policy.py (science-policy.v1, I3): validation, sha pin, no V1 number, the mechanism nominal effects and the MDE rule.

  nice -n 19 python3 -I -B factory/tests/test_v2_science_policy.py
"""
import json
import math
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, science_policy as sp  # noqa: E402
from factory.iface import derivation as idv, validate_any  # noqa: E402

# the V1 / r3 class-B numbers that must not appear as a policy default (r5 R5-3 effect criteria, tolerances, windows, sample minima)
V1_NUMBERS = (0.12, 0.24, 0.21, 0.765, 0.22, 14, 29, 0.005, 0.01, 0.25, 0.1, 2.5, 120, 60, 180, 20, 15, 30, 4)


class TestPolicy(unittest.TestCase):
    def setUp(self):
        self.p = sp.default_policy()

    def test_valid_i3(self):
        self.assertEqual(validate_any(self.p), [])
        self.assertEqual(sp.validate(self.p), [])
        self.assertFalse(self.p['v1_defaults_used'])
        ctl = self.p['family_wise']['controlled']
        self.assertEqual(ctl, sp.CONTROLLED_TEXT)
        self.assertIn('Bonferroni', ctl)
        self.assertIn('intersection-union', ctl)
        self.assertIn('Not claimed', ctl)

    def test_sha_pins_every_constant(self):
        self.assertEqual(sp.policy_sha256(self.p), self.p['content_sha256'])
        self.assertEqual(sp.default_policy()['content_sha256'], self.p['content_sha256'])         # deterministic
        for k in sp.NOTE_KEYS:
            self.assertIn(sp.design_note(k), self.p['notes'])
        self.assertEqual((self.p['attenuation']['value'], self.p['count_assurance']['level'], self.p['telemetry_alpha']),
                         (sp.DESIGN['attenuation'], sp.DESIGN['count_assurance'], sp.DESIGN['telemetry_alpha']))

    def test_no_v1_number_is_a_default(self):
        for fam, per in self.p['minimum_effect'].items():
            for m, e in per.items():
                self.assertEqual(e['form'], 'relative_to_baseline')
                self.assertNotIn(e['value'], V1_NUMBERS, (fam, m))
                self.assertIn(e['provenance'], ('DECLARED', 'MEASURED'))
        for k, v in sp.DESIGN.items():
            self.assertNotIn(v, V1_NUMBERS, k)

    def test_every_family_has_rules(self):
        self.assertEqual(sorted(sp.MDE_RULES), list(sp.FAMILIES))
        self.assertEqual(sorted(self.p['minimum_effect']), list(sp.FAMILIES))

    def test_params(self):
        pp = sp.params(self.p)
        self.assertEqual((pp['alpha_R'], pp['power'], pp['att']), (0.05, 0.8, 0.5))
        self.assertAlmostEqual(pp['k_noise'], 1.959963984540054)


class TestMechanism(unittest.TestCase):
    CUM = {0.01: 30.0, 0.02: 60.0, 0.05: 90.0, 0.1: 99.0, math.inf: 100.0}

    def test_full_coverage_is_the_delay(self):
        e = sp.nominal_effect('F02', 'target_http_p95_delta_s', {'latency_ms': {'value': 250}, 'coverage': {'value': 1.0}}, {})
        self.assertAlmostEqual(e['value'], 0.25)

    def test_partial_coverage_mixture(self):
        full = sp.mixture_quantile_shift(self.CUM, 0.95, 0.2, 1.0)
        part = sp.mixture_quantile_shift(self.CUM, 0.95, 0.2, 0.5)
        self.assertAlmostEqual(full, 0.2)
        self.assertGreater(part, 0)
        self.assertLessEqual(part, full + 1e-9)
        tiny = sp.mixture_quantile_shift(self.CUM, 0.95, 0.2, 0.01)
        self.assertLess(tiny, part)

    def test_error_and_queue_rules(self):
        e = sp.nominal_effect('F03', 'target_non2xx_ratio_delta', {'error_fraction': {'value': 0.3}, 'coverage': {'value': 0.5}}, {})
        self.assertAlmostEqual(e['value'], 0.15)
        M = {'queue.rate_lo': 2.0, 'queue.handler_hi': 0.01}
        q7 = sp.nominal_effect('F07', 'slot_queue_depth_growth', {'consumer_concurrency': {'value': 1}}, M, effect_window_s=60)
        self.assertAlmostEqual(q7['value'], 120.0)
        q8 = sp.nominal_effect('F08', 'slot_queue_depth_growth', {'consumer_concurrency': {'value': 1}, 'delay_ms': {'value': 2000}},
                               M, effect_window_s=60)
        self.assertAlmostEqual(q8['net_growth_per_s'], 2.0 - 1 / 2.01)

    def test_missing_parameter_refused(self):
        with self.assertRaises(sp.MechanismError):
            sp.nominal_effect('F02', 'target_http_p95_delta_s', {'coverage': {'value': 1.0}}, {})

    def test_mde_is_the_max_term(self):
        m = sp.mde(0.01, 0.02, 0.05)
        self.assertEqual((m['value'], m['binding']), (0.05, 'policy'))
        m = sp.mde(0.01, 0.2, 0.05)
        self.assertEqual(m['binding'], 'resolution_floor')

    def test_policy_term_forms(self):
        """M-1 re-review: every boundary is relative to the INJECTED nominal effect (F05 / F09 included, never the slot p95); the
        entries are not forced to one value (rho is policy.attenuation); F01 / F03 / F06 / F08 carry their family entries."""
        p = sp.default_policy()
        for fam in ('F05', 'F09'):
            e = sp.entry(p, fam, 'slot_datastore_p95_delta_s')
            self.assertEqual(e['baseline_quantity'], 'mechanism.nominal_effect.slot_datastore_p95_delta_s')
            self.assertIn('full width', e['justification']['formula'])
            self.assertNotIn('half-width', json.dumps(e))
        self.assertAlmostEqual(sp.policy_term(sp.entry(p, 'F05', 'slot_datastore_p95_delta_s'), 0.1, 0.004), 0.05)
        self.assertEqual(sp.entry(p, 'F05', 'target_http_p95_delta_s')['baseline_quantity'],
                         'mechanism.nominal_effect.target_http_p95_delta_s')
        e6 = sp.entry(p, 'F06', 'target_non2xx_ratio_delta')
        self.assertAlmostEqual(sp.policy_term(e6, 1.0, None), 0.5)
        self.assertIsNone(sp.entry(p, 'F04', 'slot_op_rate_ratio'))                # descriptive only under a bounded wait
        self.assertEqual(set(p['minimum_effect']['F04']), {'slot_lock_timeout_rate', 'slot_lock_wait_fraction', 'ns_non2xx_ratio_delta'})
        for fam, m in (('F01', 'caller_visible_error_ratio_delta'), ('F01', 'target_readiness_gap_s'),
                       ('F03', 'binomial_fraction_consistency'), ('F06', 'ns_http_p95_rel_delta'),
                       ('F08', 'slot_queue_consume_rate_ratio')):
            self.assertIsNotNone(sp.entry(p, fam, m), (fam, m))
        self.assertEqual(sp.entry(p, 'F08', 'slot_queue_consume_rate_ratio')['baseline_quantity'],
                         'mechanism.nominal_effect.slot_queue_consume_rate_ratio')
        self.assertEqual(p['attenuation']['value'], 0.5)

    def test_error_fraction_composes_with_baseline(self):
        """The expected non-2xx fraction under injection is p + (1 - p) p0: the nominal delta is p (1 - p0)."""
        e = sp.nominal_effect('F03', 'target_non2xx_ratio_delta', {'error_fraction': {'value': 0.3}, 'coverage': {'value': 1.0}},
                              {'target.p0': 0.1})
        self.assertAlmostEqual(e['value'], 0.3 * 0.9)

    def test_f04_bounded_wait_nominals(self):
        M = {'slot.lock_p0_hi': 0.01, 'slot.rate_lo': 20.0, 'namespace.rate_hi': 60.0}
        mp = {'update_share': {'value': 0.5}}
        self.assertAlmostEqual(sp.nominal_effect('F04', 'slot_lock_timeout_rate', mp, M)['value'], 0.99)
        self.assertAlmostEqual(sp.nominal_effect('F04', 'slot_lock_wait_fraction', mp, M)['value'], 0.495)
        self.assertAlmostEqual(sp.nominal_effect('F04', 'ns_non2xx_ratio_delta', mp, M)['value'], 0.5 * 20 / 60)
        with self.assertRaises(sp.MechanismError):
            sp.nominal_effect('F04', 'ns_non2xx_ratio_delta', {}, M)


if __name__ == '__main__':
    unittest.main()
