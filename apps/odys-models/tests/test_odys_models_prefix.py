"""Contract revision 2: prefix invariance, binding and admission, fixture compatibility (models).

  python3 -I -B -m unittest discover -s apps/odys-models/tests -p 'test_odys_models_prefix.py'                 # stdlib part
  ~/odys-venvs/models/bin/python -I -B -m unittest discover -s apps/odys-models/tests -p 'test_odys_models_prefix.py'

Prefix invariance (P0: a score produced from future telemetry must never influence an earlier decision): for a view
truncated at the end of window W, every feature cell (value, reason), observed_through, and every score record
(status, reason, score, binding) of every window ending at or before W equals the full-view one, and no record of a
later window exists. Compared on values and reasons, not hashes: JSON pointers are positional and records carry
production timestamps.
"""
import glob
import math
import os
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, HERE)
os.environ.setdefault('OMP_NUM_THREADS', '2')

from odys_models import brainview, common, features, inventory, runner, trust  # noqa: E402
import synthetic  # noqa: E402
from test_odys_models import FIXTURES, fake_ctx  # noqa: E402
sys.path.append(os.path.join(common.REPO, 'tools', 'check'))
import model_release  # noqa: E402  (what reads the model release skips where it is not installed)
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

try:
    import numpy  # noqa: F401
    # the pins are read from the model release (its pip-freeze): without the release they cannot match
    PINS_OK = model_release.installed() and trust.installed_versions() == trust.pinned_versions()
except ImportError:
    PINS_OK = False
SKIP = 'needs the pinned model venv (~/odys-venvs/models)'
FACTORY_INDEX = os.path.expanduser('~/odys-evidence/v1/brain/BRAIN-INDEX.json')
C = common.contracts()


def end_of(view, w):
    return view.window(w)[1]


def cell_map(ft, last_w):
    return {(svc, n, w): ft.cells[(svc, n)][w].key() for svc in ft.view.services for n in ft.names for w in ft.windows if w <= last_w}


def record_map(obs, last_w=None):
    """{(stream, subject kind, subject id, window index): (status, reason, score, observed_through)}."""
    out = {}
    for fr, rec in obs['_records']:
        b = rec['binding']
        w = fr['window']['index']
        if last_w is not None and w > last_w:
            continue
        ns = rec['not_scoreable']
        out[(rec['stream']['stream_id'], b['subject']['kind'], b['subject']['id'], w)] = (
            rec['status'], ns and ns['reason'], rec['score'], b['observed_through'], b['window']['to'])
    return out


def stub_rows(ctx, sid, view, ft):
    """A deterministic causal stand-in scorer (stdlib): the score of (svc, w) is a function of that row's cells and of
    windows 1..6 of the same service, like the N2 warm-up of the real pipelines."""
    out = {}
    for svc in view.services:
        warm = [c.value for w in range(1, 7) if w < len(ft.windows) for c in ft.row(svc, ctx.specs[sid].features, w) if c.value is not None]
        base = sum(warm) / len(warm) if warm else 0.0
        for w in ft.windows:
            vals = [c.value for c in ft.row(svc, ctx.specs[sid].features, w) if c.value is not None]
            if w < 7:      # like N2: undefined before window 7, so windows 1..6 are always strictly earlier
                out[(svc, w)] = (float('nan'), 1, None)
            else:
                out[(svc, w)] = ((sum(vals) - base) if vals else float('nan'), 0 if vals else 3, None)
    return out


class PrefixBase:
    """Shared assertions; `ctx` and `score_rows` are set by the subclasses."""

    def assert_feature_prefix(self, doc, cut_windows, names=None):
        full = brainview.View(None, 'pfx', doc=doc)
        names = names or self.ctx.names
        ft = features.FeatureTable(full, names)
        n_checked = 0
        for W in cut_windows:
            tv = brainview.View(None, 'pfx', doc=doc, cutoff_ns=end_of(full, W))
            self.assertEqual(tv.n_windows, W + 1)
            tft = features.FeatureTable(tv, names)
            got, want = cell_map(tft, W), cell_map(ft, W)
            for k, v in got.items():
                self.assertEqual(v, want[k], ('cutoff window', W, k))
            for k, v in want.items():   # services not yet born at W are absent from the truncated view (no record)
                if k not in got:
                    self.assertFalse(tv.service_born_by(k[0], end_of(full, W) / 1e9), k)
                    self.assertFalse(ft.born(k[0], W), k)
                    if not k[1].endswith('__missing'):
                        self.assertIsNone(v[0], k)
            self.assertEqual(tft.observed_through, ft.observed_through[:W + 1], W)
            self.assertEqual(tft.struct, ft.struct[:W + 1], W)
            n_checked += len(got)
        self.assertGreater(n_checked, 100)
        return ft

    def assert_score_prefix(self, doc, cut_windows, data_state='SYNTHETIC'):
        orig = runner.score_rows
        if self.score_rows is not None:
            runner.score_rows = self.score_rows
        try:
            full = brainview.View(None, 'pfx', doc=doc)
            fobs = runner.run_view(self.ctx, None, None, 'pfx', data_state, view=full, write=False)
            fm = record_map(fobs)
            for W in cut_windows:
                tv = brainview.View(None, 'pfx', doc=doc, cutoff_ns=end_of(full, W))
                tobs = runner.run_view(self.ctx, None, None, 'pfx', data_state, view=tv, write=False)
                tm = record_map(tobs)
                self.assertEqual(tm, record_map(fobs, W), 'cutoff window %d' % W)
                for fr, rec in tobs['_records']:
                    self.assertLessEqual(common.parse_ts_ns(rec['binding']['window']['to']), end_of(full, W))
            return fobs, fm
        finally:
            runner.score_rows = orig


@model_release.needs_model_release
class TestPrefixStdlib(PrefixBase, unittest.TestCase):
    """Features with the custody research code, scores with a causal stand-in (no model runtime needed)."""

    @classmethod
    def setUpClass(cls):
        cls.ctx = fake_ctx()
        cls.score_rows = staticmethod(stub_rows)

    def test_feature_prefix_synthetic_with_reset_gap_and_late_service(self):
        doc = synthetic.view(interval_s=5.0, n_services=3, reset_s=200.0, gap_s=(400.0, 430.0), late_service_s=100.0)
        ft = self.assert_feature_prefix(doc, (0, 2, 6, 7, 13, 26, 28, 30, 47))
        # the explicit reasons the synthetic events must produce (never a silent zero)
        r = [c.reason for c in ft.base[('svc-000', 'http_rps')]]
        self.assertIn('COUNTER_RESET', r)
        self.assertEqual(r.index('COUNTER_RESET'), 13)          # the restart at 200 s falls in window 13 ((195, 210])
        g = [c.reason for c in ft.base[('svc-001', 'http_rps')]]
        self.assertIn('STALE_SOURCE', g)
        self.assertEqual({w for w, x in enumerate(g) if x == 'STALE_SOURCE'}, {26, 27, 28})
        for n in ('http_rps__std_60s', 'inflight_max__mean_60s', 'http_error_ratio__missing', 'inflight_max'):
            self.assertEqual(ft.cells[('svc-001', n)][27].reason, 'STALE_SOURCE', n)
        flag = ft.cells[('svc-000', 'ds_ops_rps__missing')][13]
        self.assertEqual(flag.value, 0.0)
        late = ft.base[('svc-002', 'http_rps')]
        self.assertFalse(ft.born('svc-002', 5))
        self.assertTrue(ft.born('svc-002', 6))
        self.assertEqual([c.reason for c in late[:6]], ['INSUFFICIENT_HISTORY'] + ['NO_SAMPLES_IN_WINDOW'] * 5)

    def test_feature_prefix_real_15s_fixture(self):
        with open(FIXTURES[0]) as fh:
            import json
            doc = json.load(fh)
        self.assert_feature_prefix(doc, (0, 1, 7, 20))

    def test_score_prefix_synthetic(self):
        doc = synthetic.view(interval_s=5.0, n_services=3, reset_s=200.0, gap_s=(400.0, 430.0), late_service_s=100.0)
        fobs, fm = self.assert_score_prefix(doc, (0, 5, 6, 7, 20, 46))
        self.assertTrue(any(v[0] == 'SCORED' for v in fm.values()))

    def test_score_prefix_15s_view_records(self):
        doc = synthetic.view(interval_s=15.0, n_services=2, offset_s=-0.0002)
        fobs, fm = self.assert_score_prefix(doc, (0, 1, 2, 30))
        views = {k: v for k, v in fm.items() if k[1] == 'VIEW'}
        self.assertEqual(sorted(k[0] for k in views), sorted(inventory.STREAM_IDS))
        self.assertTrue(all(k[3] == 1 for k in views))

    def test_binding_and_admission(self):
        """Scores pass contracts.score_admission only at cutoffs at or after their window end, only for their own view,
        episode and subject; select_scores never returns a record from after the cutoff. A score of the experimental M5
        shadow class meets the same binding checks, and where it would be admitted it is refused as decision evidence
        (EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE)."""
        doc = synthetic.view(interval_s=5.0, n_services=2)
        orig = runner.score_rows
        runner.score_rows = stub_rows
        try:
            v = brainview.View(None, 'bind', doc=doc)
            obs = runner.run_view(self.ctx, None, None, 'bind', 'SYNTHETIC', view=v, write=False)
        finally:
            runner.score_rows = orig
        recs = [rec for _, rec in obs['_records']]
        self.assertTrue(recs)
        sha = v.sha256
        EXP = 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE'
        admitted = lambda r: EXP if r.get('parity_evidence') else None      # noqa: E731
        self.assertTrue(any(r.get('parity_evidence') for r in recs[::7]), 'the sample holds experimental M5 scores')
        self.assertTrue(any(not r.get('parity_evidence') for r in recs[::7]))
        for rec in recs[::7]:
            b = rec['binding']
            to = common.parse_ts_ns(b['window']['to'])
            self.assertEqual(C.score_admission(rec, sha, 'bind', 'SYNTHETIC', b['window']['to'])[0], admitted(rec))
            self.assertEqual(C.score_admission(rec, sha, 'bind', 'SYNTHETIC', common.format_ts_ns(to + 10 ** 9))[0], admitted(rec))
            self.assertEqual(C.score_admission(rec, sha, 'bind', 'SYNTHETIC', common.format_ts_ns(to - 10 ** 6))[0], 'FUTURE_DATA')
            self.assertEqual(C.score_admission(rec, '0' * 64, 'bind', 'SYNTHETIC', b['window']['to'])[0], 'VIEW_MISMATCH')
            self.assertEqual(C.score_admission(rec, sha, 'other', 'SYNTHETIC', b['window']['to'])[0], 'EPISODE_MISMATCH')
            other = {'kind': 'SERVICE', 'id': 'svc-001' if b['subject']['id'] != 'svc-001' else 'svc-000'}
            self.assertEqual(C.score_admission(rec, sha, 'bind', 'SYNTHETIC', b['window']['to'], subject=other)[0], 'SUBJECT_MISMATCH')
            self.assertEqual(C.score_admission(rec, sha, 'bind', 'SYNTHETIC', b['window']['to'], subject=b['subject'])[0], admitted(rec))
            self.assertEqual(C.score_admission(rec, sha, 'bind', 'REPLAY', b['window']['to'])[0], 'DATA_STATE_INCOMPATIBLE')
            self.assertLessEqual(common.parse_ts_ns(b['observed_through']), to)
        cut = common.format_ts_ns(v.window(9)[1])
        latest, rejected = C.select_scores(recs, sha, 'bind', 'SYNTHETIC', cut)
        self.assertTrue(latest)
        for (sid, kind, sub), rec in latest.items():
            self.assertEqual(rec['binding']['subject']['id'], sub)
            self.assertNotIn('parity_evidence', rec, 'an experimental score is never selected as decision evidence')
            if sid in ('M5-D01', 'M5-D02'):
                # its scores are refused, so what is admitted for an M5 subject is an earlier abstention (cited for nothing)
                self.assertEqual(rec['status'], 'NOT_SCOREABLE')
                self.assertLessEqual(common.parse_ts_ns(rec['binding']['window']['to']), v.window(9)[1])
            else:
                self.assertEqual(rec['binding']['window']['to'], cut)
        n_future = sum(1 for r in recs if common.parse_ts_ns(r['binding']['window']['to']) > v.window(9)[1])
        n_exp = sum(1 for r in recs if r.get('parity_evidence') and common.parse_ts_ns(r['binding']['window']['to']) <= v.window(9)[1])
        self.assertGreater(n_exp, 0)
        self.assertEqual(sum(1 for r in rejected if r['reason'] == 'FUTURE_DATA'), n_future)
        self.assertEqual(sum(1 for r in rejected if r['reason'] == EXP), n_exp)
        self.assertEqual(len(rejected), n_future + n_exp)


@model_release.needs_golden_parity
@unittest.skipUnless(PINS_OK, SKIP)
class TestPrefixModels(PrefixBase, unittest.TestCase):
    """The real M1-M4 scorers (golden-vector parity honoured on this runtime: the golden parity record, not published)."""

    @classmethod
    def setUpClass(cls):
        cls.ctx = runner.Context()
        cls.score_rows = None

    def test_score_prefix_synthetic_real_models(self):
        doc = synthetic.view(interval_s=5.0, n_services=3, reset_s=200.0, gap_s=(400.0, 430.0), late_service_s=100.0)
        fobs, fm = self.assert_score_prefix(doc, (0, 6, 7, 8, 20, 46))
        for sid in ('M1', 'M2', 'M3', 'M4'):
            self.assertTrue(any(k[0] == sid and v[0] == 'SCORED' for k, v in fm.items()), sid)


@lab(os.path.isfile(FACTORY_INDEX))
@unittest.skipUnless(PINS_OK, SKIP)
class TestFactoryView(unittest.TestCase):
    """A sealed Factory 15 s view of the evidence pack (~/odys-evidence/v1/brain, the Brain's designated input) -> one honest
    NOT_SCOREABLE VIEW record per stream. The Day 9 training-source fixtures are in test_training_source_fixtures.py."""

    @classmethod
    def setUpClass(cls):
        cls.ctx = runner.Context()

    def test_factory_15s_view_not_scoreable(self):
        idx = common.read_json(FACTORY_INDEX)
        e = min(idx['episodes'], key=lambda x: x['bytes'])
        path = os.path.join(os.path.dirname(FACTORY_INDEX), e['file'])
        self.assertEqual(common.sha256_file(path), e['brainview_sha256'])
        obs = runner.run_view(self.ctx, path, None, e['episode_id'], idx['data_state'], write=False)
        recs = [rec for _, rec in obs['_records']]
        self.assertEqual(obs['source']['sample_interval_s'], 15.0)
        for sid in inventory.STREAM_IDS:
            mine = [r for r in recs if r['stream']['stream_id'] == sid]
            self.assertEqual(len(mine), 1, (sid, obs['streams'][sid]['reasons']))
            self.assertEqual(mine[0]['status'], 'NOT_SCOREABLE')
            self.assertEqual(mine[0]['binding']['subject']['kind'], 'VIEW')
            self.assertIn('MISSING_FEATURES', mine[0]['not_scoreable']['detail'])
            self.assertEqual(common.check(mine[0]), [])


if __name__ == '__main__':
    unittest.main()
