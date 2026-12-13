"""Candidate shape and the fixed freshness rule (apps/odys-models/odys_models/brainview.py):
one explicit detection per data defect, each with its reason code (SYNTHETIC views, stdlib only).

  python3 -I -B -m unittest discover -s apps/odys-models/tests -p 'test_odys_models_freshness.py'

  defect                                   detected as
  missing series / missing samples         STALE_SOURCE (expected point absent at a window bound); family absent while
                                           its sibling is present: NOT_IN_SOURCE -> stream MISSING_FEATURES
  stale scrape (re-read of an older one)   freshness STALE -> feature STALE_SOURCE -> row NOT_SCOREABLE STALE_SOURCE
  ingestion lag (scrape >= 1 step behind)  freshness STALE -> STALE_SOURCE
  scrape timestamp after the step          freshness STALE -> STALE_SOURCE
  no scrape timestamp at an instant        freshness UNKNOWN -> STALE_SOURCE
  5 s view without the family              every stream: one VIEW NOT_SCOREABLE STALE_SOURCE
  counter reset                            COUNTER_RESET (where the pinned training code returns empty)
  incomplete counter history               INSUFFICIENT_HISTORY (no baseline sample; RC-4 pre-roll supplies one)
  off-grid / mismatched sample timestamp   CADENCE_MISMATCH (never resampled)
  unsupported cadence                      CADENCE_MISMATCH -> FEATURE_CADENCE_MISMATCH
"""
import copy
import os
import sys
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, HERE)

from odys_models import brainview, common, features, inventory, runner  # noqa: E402
import synthetic  # noqa: E402
from test_odys_models import fake_ctx  # noqa: E402
from test_odys_models_prefix import PrefixBase, stub_rows  # noqa: E402
sys.path.append(os.path.join(common.REPO, 'tools', 'check'))
from model_release import needs_model_release  # noqa: E402  (fake_ctx reads the installed inventory)

T0 = common.parse_ts_ns(synthetic.START) / 1e9


def table(doc, ctx):
    v = brainview.View(None, 'fr', doc=doc)
    return v, features.FeatureTable(v, ctx.names)


def reasons(ft, svc, base):
    return [c.reason for c in ft.base[(svc, base)]]


def run(ctx, doc, state='SYNTHETIC'):
    orig = runner.score_rows
    runner.score_rows = stub_rows
    try:
        v = brainview.View(None, 'fr', doc=doc)
        return runner.run_view(ctx, None, None, 'fr', state, view=v, write=False)
    finally:
        runner.score_rows = orig


def edit_scrape(doc, svc, fn):
    """Apply fn(offset_s, t_s, s) -> new s (or None to delete the point) to a service's scrape timestamps."""
    for m in doc['metrics']:
        if m['name'] == 'scrape_timestamp_seconds' and m['service'] == svc:
            out = []
            for x in m['samples']:
                t = common.parse_ts_ns(x['at']) / 1e9
                s = fn(t - T0, t, x['value'])
                if s is not None:
                    out.append({'at': x['at'], 'value': s})
            m['samples'] = out
    return doc


@needs_model_release
class TestFreshnessRule(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ctx = fake_ctx()

    def test_clean_view_all_fresh(self):
        v, ft = table(synthetic.view(n_services=2), self.ctx)
        self.assertEqual({st for d in v.fresh.values() for st in d.values()}, {'FRESH'})
        self.assertNotIn('STALE_SOURCE', reasons(ft, 'svc-000', 'http_rps'))

    def test_stale_scrape(self):
        doc = synthetic.view(n_services=2, stale_run=('svc-000', 200.0, 215.0))
        v, ft = table(doc, self.ctx)
        self.assertEqual(v.freshness('svc-000', T0 + 204.5), 'STALE')
        self.assertEqual(v.freshness('svc-001', T0 + 204.5), 'FRESH')
        r = reasons(ft, 'svc-000', 'http_rps')
        self.assertEqual({w for w, x in enumerate(r) if x == 'STALE_SOURCE'}, {13, 14})      # (195, 210], (210, 225]
        self.assertNotIn('STALE_SOURCE', reasons(ft, 'svc-001', 'http_rps'))
        obs = run(self.ctx, doc)
        rows = [rec for fr, rec in obs['_records'] if rec['binding']['subject'] == {'kind': 'SERVICE', 'id': 'svc-000'}
                and rec['stream']['stream_id'] == 'M3' and fr['window']['index'] == 14]
        self.assertEqual(rows[0]['not_scoreable']['reason'], 'STALE_SOURCE')

    def test_ingestion_lag(self):
        doc = synthetic.view(n_services=2, lag_run=('svc-001', 300.0, 305.0))
        v, ft = table(doc, self.ctx)
        self.assertEqual(v.freshness('svc-001', T0 + 299.5), 'FRESH')
        lagged = [t for t, st in v.fresh['svc-001'].items() if st == 'STALE']
        self.assertEqual(len(lagged), 1)
        self.assertIn('STALE_SOURCE', reasons(ft, 'svc-001', 'inflight_max'))

    def test_scrape_timestamp_after_the_step(self):
        doc = edit_scrape(synthetic.view(n_services=2), 'svc-000', lambda off, t, s: t + 0.5 if 100 < off < 105 else s)
        v, ft = table(doc, self.ctx)
        self.assertEqual(v.freshness('svc-000', T0 + 104.5), 'STALE')
        self.assertEqual(reasons(ft, 'svc-000', 'http_rps')[6], 'STALE_SOURCE')

    def test_unknown_instant(self):
        doc = edit_scrape(synthetic.view(n_services=2), 'svc-000', lambda off, t, s: None if 100 < off < 105 else s)
        v, ft = table(doc, self.ctx)
        self.assertEqual(v.freshness('svc-000', T0 + 104.5), 'UNKNOWN')
        self.assertEqual(reasons(ft, 'svc-000', 'http_rps')[6], 'STALE_SOURCE')
        self.assertEqual(reasons(ft, 'svc-000', 'http_rps')[5], None)

    def test_rule_boundaries(self):
        """FRESH iff t - D < s <= t + 0.001 and s strictly increasing."""
        for s_off, want in ((-4.999, 'FRESH'), (-5.0, 'STALE'), (0.001, 'FRESH'), (0.0015, 'STALE')):
            doc = edit_scrape(synthetic.view(n_services=1), 'svc-000', lambda off, t, s: round(t + s_off, 4) if 100 < off < 105 else s)
            v = brainview.View(None, 'b', doc=doc)
            self.assertEqual(v.freshness('svc-000', T0 + 104.5), want, s_off)

    def test_5s_view_without_the_family(self):
        obs = run(self.ctx, synthetic.view(n_services=2, scrape_ts=False))
        for sid in inventory.STREAM_IDS:
            recs = [rec for _, rec in obs['_records'] if rec['stream']['stream_id'] == sid]
            self.assertEqual(len(recs), 1, sid)
            self.assertEqual(recs[0]['binding']['subject']['kind'], 'VIEW')
            self.assertEqual(recs[0]['not_scoreable']['reason'], 'STALE_SOURCE', sid)
        fr = [f for f, _ in obs['_records']][0]
        self.assertEqual({f['missing_reason'] for f in fr['features']}, {'STALE_SOURCE'})
        self.assertEqual(len(fr['features']), len(self.ctx.specs['M1'].features))
        # a 15 s view without it is not judged by the 5 s rule (it is cadence-blocked anyway)
        obs = run(self.ctx, synthetic.view(n_services=2, scrape_ts=False, interval_s=15.0, offset_s=-0.0002))
        self.assertEqual({rec['not_scoreable']['reason'] for _, rec in obs['_records'] if rec['binding']['subject']['kind'] == 'VIEW'},
                         {'FEATURE_CADENCE_MISMATCH'})


@needs_model_release
class TestDefects(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ctx = fake_ctx()

    def test_missing_series_and_samples(self):
        doc = synthetic.view(n_services=2, gap_s=(400.0, 430.0))
        _, ft = table(doc, self.ctx)
        self.assertEqual({w for w, x in enumerate(reasons(ft, 'svc-001', 'http_rps')) if x == 'STALE_SOURCE'}, {26, 27, 28})
        doc = synthetic.view(n_services=2)
        doc['metrics'] = [m for m in doc['metrics'] if not (m['name'] == 'inflight_requests' and m['service'] == 'svc-001')]
        _, ft = table(doc, self.ctx)
        self.assertEqual(set(reasons(ft, 'svc-001', 'inflight_max')), {'NO_SAMPLES_IN_WINDOW'})   # the service has no such series
        obs = run(self.ctx, synthetic.view(n_services=2, attempts=False))
        self.assertEqual([rec['not_scoreable']['reason'] for _, rec in obs['_records'] if rec['stream']['stream_id'] == 'M1'], ['MISSING_FEATURES'])

    def test_counter_reset(self):
        _, ft = table(synthetic.view(n_services=2, reset_s=200.0), self.ctx)
        self.assertEqual(reasons(ft, 'svc-000', 'http_rps')[13], 'COUNTER_RESET')
        self.assertEqual(ft.cells[('svc-000', 'http_error_ratio__missing')][13].value, 1.0)   # the training flag semantics

    def test_incomplete_counter_history_and_preroll(self):
        _, ft = table(synthetic.view(n_services=2), self.ctx)
        self.assertEqual(reasons(ft, 'svc-000', 'http_rps')[0], 'INSUFFICIENT_HISTORY')     # no sample at or before the start
        doc = synthetic.view(n_services=2, preroll_s=15.0)
        v, ft = table(doc, self.ctx)
        self.assertEqual(v.coverage_start_ns, common.parse_ts_ns(synthetic.START) - 15 * 10 ** 9)
        self.assertIsNotNone(ft.base[('svc-000', 'http_rps')][0].value)                    # RC-4: window 0 has its history
        self.assertEqual(v.n_windows, 48)                                                   # no window before start
        # one service missing from the pre-roll: no baseline for its first window
        for m in doc['metrics']:
            if m.get('service') == 'svc-001':
                m['samples'] = [x for x in m['samples'] if common.parse_ts_ns(x['at']) >= common.parse_ts_ns(synthetic.START)]
        _, ft = table(doc, self.ctx)
        self.assertEqual(reasons(ft, 'svc-001', 'http_rps')[0], 'INSUFFICIENT_HISTORY')
        self.assertIsNotNone(ft.base[('svc-001', 'http_rps')][1].value)
        self.assertIsNotNone(ft.base[('svc-000', 'http_rps')][0].value)
        obs = run(self.ctx, doc)
        self.assertTrue(all(common.parse_ts_ns(fr['window']['from']) >= common.parse_ts_ns(synthetic.START) for fr, _ in obs['_records']))

    def test_preroll_shape_rules(self):
        doc = synthetic.view(n_services=1, preroll_s=15.0)
        self.assertEqual(brainview.scan(doc), [])
        bad = copy.deepcopy(doc)
        bad['window']['metrics_from'] = common.format_ts_ns(common.parse_ts_ns(synthetic.START) - 20 * 10 ** 9)
        self.assertTrue(any('metrics_from' in p for p in brainview.scan(bad)))
        bad = copy.deepcopy(doc)
        del bad['window']['metrics_from']
        self.assertTrue(any('outside' in p for p in brainview.scan(bad)))                  # pre-roll samples need metrics_from

    def test_off_grid_timestamp(self):
        doc = synthetic.view(n_services=2)
        m = [x for x in doc['metrics'] if x['name'] == 'http_requests_total' and x['service'] == 'svc-000'][0]
        m['samples'][40]['at'] = common.format_ts_ns(common.parse_ts_ns(m['samples'][40]['at']) + 1_300_000_000)   # 1.3 s late
        v, ft = table(doc, self.ctx)
        self.assertTrue(v.off_lattice)
        r = reasons(ft, 'svc-000', 'http_rps')
        self.assertEqual(r[13], 'CADENCE_MISMATCH')
        self.assertNotEqual(r[30], 'CADENCE_MISMATCH')
        self.assertNotIn('CADENCE_MISMATCH', reasons(ft, 'svc-001', 'http_rps'))

    def test_unsupported_cadence(self):
        _, ft = table(synthetic.view(n_services=1, interval_s=10.0), self.ctx)
        self.assertIn('CADENCE_MISMATCH', reasons(ft, 'svc-000', 'inflight_max'))
        self.assertNotIn('CADENCE_MISMATCH', reasons(ft, 'svc-000', 'http_rps'))
        obs = run(self.ctx, synthetic.view(n_services=1, interval_s=15.0, offset_s=-0.0002))
        self.assertIn('FEATURE_CADENCE_MISMATCH', {rec['not_scoreable']['reason'] for _, rec in obs['_records'] if rec['not_scoreable']})


@needs_model_release
class TestPrefixWithFreshnessAndPreroll(PrefixBase, unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ctx = fake_ctx()
        cls.score_rows = staticmethod(stub_rows)

    def test_prefix_preroll_stale_lag(self):
        doc = synthetic.view(n_services=3, preroll_s=15.0, stale_run=('svc-000', 200.0, 215.0), lag_run=('svc-002', 300.0, 305.0),
                             reset_s=400.0)
        self.assert_feature_prefix(doc, (0, 1, 13, 14, 20, 47))
        self.assert_score_prefix(doc, (0, 7, 13, 14, 20, 46))


if __name__ == '__main__':
    unittest.main()
