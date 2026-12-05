"""Cost and capacity lane: an estimated resource cost of the local environment, only from operator unit rates and the caps the
local session records. Configured caps, observed usage, the estimate and the missing inputs are kept apart; nothing is billed.
  python3 -I -B ops/factory/v2/tests/test_v2_cost_estimate.py
"""
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import cost_estimate as ce  # noqa: E402

T0 = 1796385600   # 2026-12-04T12:00:00Z
LIMITS = {'cpus': 4, 'memory_gib': 8, 'max_pods': 110, 'min_free_disk_gib': 20}


def status(state='MANAGED', limits=LIMITS, issued=T0, expires=T0 + 8 * 3600):
    iso = lambda t: ce.iso(t)  # noqa: E731
    return {'cluster': {'state': state}, 'limits': limits,
            'session': None if issued is None else {'issued_at': iso(issued), 'expires_at': iso(expires), 'valid': True}}


RATES = {'schema': 'odys.cost-rates.v1', 'currency': 'EUR', 'per_cpu_hour': 0.05, 'per_gib_hour': 0.01, 'warn_at': None}


class CostEstimate(unittest.TestCase):
    def test_without_unit_rates_there_is_no_estimate_only_the_caps_and_what_is_missing(self):
        out = ce.assess(status(), None, T0 + 3600)
        self.assertIsNone(out['estimated_cost'])
        self.assertEqual(out['configured_caps'], {'cpus': 4, 'memory_gib': 8, 'max_pods': 110, 'session_hours': 8.0})
        self.assertEqual(out['missing_inputs'], ['operator unit rates (--cost-rates FILE, odys.cost-rates.v1)'])
        self.assertEqual(out['warnings'], [])

    def test_the_estimate_is_the_caps_times_the_hours_times_the_operator_rates(self):
        out = ce.assess(status(), ce.rates(RATES), T0 + 2 * 3600)
        e = out['estimated_cost']
        self.assertEqual(e['currency'], 'EUR')
        self.assertAlmostEqual(e['so_far'], (4 * 0.05 + 8 * 0.01) * 2)
        self.assertAlmostEqual(e['session_at_caps'], (4 * 0.05 + 8 * 0.01) * 8)
        self.assertIn('upper bound', e['basis'])
        self.assertIn('not a bill', e['basis'])
        self.assertEqual(out['missing_inputs'], [])

    def test_observed_usage_is_only_what_was_observed(self):
        out = ce.assess(status(), ce.rates(RATES), T0 + 1800)
        self.assertEqual(out['observed_usage'], {'cluster_state': 'MANAGED', 'run_hours': 0.5,
                                                 'cpu': 'NOT_OBSERVED', 'memory': 'NOT_OBSERVED'})
        late = ce.assess(status(), ce.rates(RATES), T0 + 20 * 3600)
        self.assertEqual(late['observed_usage']['run_hours'], 8.0, 'never past the session end')

    def test_a_cluster_that_is_not_running_has_no_run_time_and_no_cost_so_far(self):
        out = ce.assess(status(state='ABSENT'), ce.rates(RATES), T0 + 3600)
        self.assertIsNone(out['observed_usage']['run_hours'])
        self.assertIsNone(out['estimated_cost']['so_far'])
        self.assertIsNotNone(out['estimated_cost']['session_at_caps'])

    def test_without_a_local_session_nothing_is_estimated_and_the_caps_are_missing(self):
        out = ce.assess(status(state='ABSENT', limits=None, issued=None), ce.rates(RATES), T0)
        self.assertIsNone(out['estimated_cost'])
        self.assertIsNone(out['configured_caps'])
        self.assertIn('the configured caps of a local session (odys local up)', out['missing_inputs'])

    def test_a_rate_that_is_not_given_is_a_missing_input_not_zero(self):
        r = ce.rates(dict(RATES, per_gib_hour=None))
        out = ce.assess(status(), r, T0 + 3600)
        self.assertIsNone(out['estimated_cost'])
        self.assertEqual(out['missing_inputs'], ['per_gib_hour'])

    def test_a_warning_when_the_session_at_its_caps_reaches_the_operator_threshold(self):
        out = ce.assess(status(), ce.rates(dict(RATES, warn_at=2.0)), T0)
        self.assertEqual(len(out['warnings']), 1)
        self.assertIn('2.24 EUR', out['warnings'][0])
        self.assertEqual(ce.assess(status(), ce.rates(dict(RATES, warn_at=3.0)), T0)['warnings'], [])

    def test_rates_are_exactly_the_contract(self):
        bad = [dict(RATES, schema='odys.cost-rates.v2'), dict(RATES, currency='euro'), dict(RATES, per_cpu_hour=-1),
               dict(RATES, per_cpu_hour=True), dict(RATES, per_cpu_hour='0.05'), dict(RATES, warn_at=0),
               dict(RATES, billing_account='x'), {k: v for k, v in RATES.items() if k != 'warn_at'}, []]
        for b in bad:
            with self.subTest(b), self.assertRaises(ce.CostRefused):
                ce.rates(b)

    def test_rates_are_read_from_a_regular_bounded_file(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 'rates.json')
            with open(p, 'w') as f:
                json.dump(RATES, f)
            self.assertEqual(ce.load_rates(p)['currency'], 'EUR')
            os.symlink(p, os.path.join(d, 'link.json'))
            for path in (os.path.join(d, 'link.json'), d, os.path.join(d, 'missing.json')):
                with self.subTest(path), self.assertRaises(ce.CostRefused):
                    ce.load_rates(path)


if __name__ == '__main__':
    unittest.main()
