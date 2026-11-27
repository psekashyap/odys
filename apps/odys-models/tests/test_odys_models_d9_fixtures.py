"""Tests on the Day 9 5 s inference-compatibility fixtures (~/odys-evidence/fixtures-d9-5s-rc/brain).

AUTHORIZATION-GATED. These fixtures are projections of the protected Day 9 raw inputs (apps/odys-models/d9_fixtures.py:
"HISTORICAL TRAINING-SOURCE DATA"), so this file runs nothing unless the operator has established the authority to read
them for this run: ODYS_AUTHORIZED_DAY9_FIXTURES=1. Without it every class is skipped here, and the `odys check` item
`day9-training-source-fixtures` reports NOT RUN (it requires that variable before it looks for any file). It is never a
PASS without that authority. Relocated unchanged from test_odys_models_prefix.py and test_odys_models_rejections.py.

    ODYS_AUTHORIZED_DAY9_FIXTURES=1 ~/odys-venvs/models/bin/python3 -I -B apps/odys-models/tests/test_odys_models_d9_fixtures.py
"""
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
from odys_models import common, inventory, runner  # noqa: E402
from test_odys_models_prefix import PINS_OK, SKIP, PrefixBase  # noqa: E402

AUTH_ENV = 'ODYS_AUTHORIZED_DAY9_FIXTURES'
AUTHORIZED = os.environ.get(AUTH_ENV) == '1'
NOT_AUTHORIZED = 'NOT RUN: reading the Day 9 training-source fixtures needs operator authority (%s=1)' % AUTH_ENV
FIXTURE_DIR = os.path.expanduser('~/odys-evidence/fixtures-d9-5s-rc/brain')     # candidate shape (RC-1..RC-4)
RC_DIR = FIXTURE_DIR
C = common.contracts()


@unittest.skipUnless(AUTHORIZED, NOT_AUTHORIZED)
@unittest.skipUnless(PINS_OK, SKIP)
class TestD9PrefixModels(PrefixBase, unittest.TestCase):
    """Prefix invariance of the real scorers on a Day 9 compatible 5 s fixture."""

    @classmethod
    def setUpClass(cls):
        cls.ctx = runner.Context()
        cls.score_rows = None

    @unittest.skipUnless((AUTHORIZED and os.path.isdir(FIXTURE_DIR)), 'Day 9 5 s fixtures not built on this host')
    def test_score_prefix_real_5s_fixture(self):
        import json
        idx = common.read_json(os.path.join(FIXTURE_DIR, 'BRAIN-INDEX.json'))
        e = [x for x in idx['episodes'] if x['variant'].startswith('compatible')][1]
        with open(os.path.join(FIXTURE_DIR, e['file'])) as fh:
            doc = json.load(fh)
        fobs, fm = self.assert_score_prefix(doc, (0, 7, 8, 12, 16), data_state='REPLAY')
        for sid in ('M1', 'M2', 'M3', 'M4'):
            self.assertTrue(any(k[0] == sid and v[0] == 'SCORED' for k, v in fm.items()), sid)


@unittest.skipUnless(AUTHORIZED, NOT_AUTHORIZED)
@unittest.skipUnless(PINS_OK and (AUTHORIZED and os.path.isdir(FIXTURE_DIR)), 'needs the model venv and the Day 9 5 s fixtures')
class TestFixtures(unittest.TestCase):
    """Compatible 5 s fixture -> valid bound SCORED records; incompatible fixtures and a Factory 15 s view -> honest
    NOT_SCOREABLE with the right reason. A SCORED fixture record proves inference compatibility only."""

    @classmethod
    def setUpClass(cls):
        cls.ctx = runner.Context()
        cls.idx = common.read_json(os.path.join(FIXTURE_DIR, 'BRAIN-INDEX.json'))
        cls.tmp = tempfile.TemporaryDirectory()

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def run_entry(self, e):
        path = os.path.join(FIXTURE_DIR, e['file'])
        self.assertEqual(common.sha256_file(path), e['brainview_sha256'])
        self.assertIn(e['leakage_precheck'], ('PASS', 'PASS_RC4'))
        obs = runner.run_view(self.ctx, path, None, e['episode_id'], e.get('data_state', self.idx['data_state']), write=False)
        return obs, [rec for _, rec in obs['_records']], obs['source']['sha256']

    def entry(self, suffix):
        return [e for e in self.idx['episodes'] if e['episode_id'].endswith(suffix)][0]

    def test_compatible_fixture_scores(self):
        e = [x for x in self.idx['episodes'] if x['variant'].startswith('compatible')][0]
        obs, recs, sha = self.run_entry(e)
        self.assertNotIn('STALE_SOURCE', {r['not_scoreable']['reason'] for r in recs if r['not_scoreable']})
        self.assertEqual(obs['data_state'], 'REPLAY')
        for sid in ('M1', 'M2', 'M3', 'M4'):
            sc = [r for r in recs if r['stream']['stream_id'] == sid and r['status'] == 'SCORED']
            self.assertGreater(len(sc), 50, (sid, obs['streams'][sid]['reasons']))
            for r in sc[::11]:
                self.assertEqual(common.check(r), [])
                self.assertEqual(r['binding']['subject']['kind'], 'SERVICE')
                self.assertEqual(C.score_admission(r, sha, e['episode_id'], 'REPLAY', r['binding']['window']['to']), (None, None))
                self.assertTrue(math.isfinite(r['score']))
        for sid in ('M5-D01', 'M5-D02'):      # adopted SHADOW only: every M5 score names its evidence class, never a verdict
            self.assertNotIn('GOLDEN_VECTOR_PARITY_UNVERIFIED', obs['streams'][sid]['reasons'])
            for r in recs:
                if r['stream']['stream_id'] == sid and r['status'] == 'SCORED':
                    self.assertEqual((r['verdict'], r['parity_evidence']['class']), ('NO_THRESHOLD', 'M5_SHADOW_COMPUTATIONAL_PARITY'))

    def assert_view_abstention(self, suffix, reason, window):
        obs, recs, sha = self.run_entry(self.entry(suffix))
        for sid in inventory.STREAM_IDS:
            vr = [r for r in recs if r['stream']['stream_id'] == sid and r['binding']['subject']['kind'] == 'VIEW']
            self.assertEqual(len(vr), 1, sid)
            self.assertEqual(obs['streams'][sid]['status_counts']['SCORED'], 0, sid)
            self.assertEqual(vr[0]['not_scoreable']['reason'], reason, sid)        # M5 too, now that it is adopted SHADOW only
            self.assertIn(reason, vr[0]['not_scoreable']['detail'])
            self.assertEqual(vr[0]['binding']['subject'], {'kind': 'VIEW', 'id': self.entry(suffix)['episode_id']})
            self.assertEqual(common.parse_ts_ns(vr[0]['binding']['window']['from']), common.parse_ts_ns(self.entry(suffix)['window']['start']) + window * 15 * 10 ** 9)
            self.assertEqual(common.check(vr[0]), [])
            self.assertEqual(C.score_admission(vr[0], sha, self.entry(suffix)['episode_id'], 'REPLAY', vr[0]['binding']['window']['to']), (None, None))

    def test_thinned_15s_fixture_not_scoreable(self):
        self.assert_view_abstention('-15s', 'FEATURE_CADENCE_MISMATCH', 0)     # the real pre-roll point makes the 15 s step measurable at window 0

    def test_no_attempts_fixture_not_scoreable(self):
        self.assert_view_abstention('-noattempts', 'MISSING_FEATURES', 0)


@unittest.skipUnless(AUTHORIZED, NOT_AUTHORIZED)
@unittest.skipUnless(PINS_OK and (AUTHORIZED and os.path.isdir(RC_DIR)), 'needs the model venv and the candidate-shape Day 9 fixtures')
class TestRejectionsOnRealFixtures(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ctx = runner.Context()
        cls.idx = common.read_json(os.path.join(RC_DIR, 'BRAIN-INDEX.json'))

    def run_suffix(self, suffix):
        e = [x for x in self.idx['episodes'] if x['episode_id'].endswith(suffix)][0]
        path = os.path.join(RC_DIR, e['file'])
        self.assertEqual(common.sha256_file(path), e['brainview_sha256'])
        obs = runner.run_view(self.ctx, path, None, e['episode_id'], e['data_state'], write=False)
        return e, obs['source']['sha256'], [rec for _, rec in obs['_records']]

    def test_synthetic_stale_fixture(self):
        e, sha, recs = self.run_suffix('-synthetic-stale')
        self.assertEqual(e['data_state'], 'SYNTHETIC')
        self.assertTrue(all(r['data_state'] == 'SYNTHETIC' for r in recs))
        stale = [r for r in recs if r['not_scoreable'] and r['not_scoreable']['reason'] == 'STALE_SOURCE']
        self.assertTrue(stale)
        self.assertTrue(all('parity_evidence' not in r for r in stale), 'an abstention carries no evidence class')
        sc = [r for r in recs if r['status'] == 'SCORED'][0]
        self.assertEqual(C.score_admission(sc, sha, e['episode_id'], 'REPLAY', sc['binding']['window']['to'])[0], 'DATA_STATE_INCOMPATIBLE')
        self.assertIsNone(C.score_admission(sc, sha, e['episode_id'], 'SYNTHETIC', sc['binding']['window']['to'])[0])

    def test_no_scrape_timestamps_fixture(self):
        _, _, recs = self.run_suffix('-noscrapets')
        self.assertEqual(len(recs), 6)
        self.assertEqual({r['not_scoreable']['reason'] for r in recs if r['stream']['stream_id'][:2] != 'M5'}, {'STALE_SOURCE'})
        self.assertTrue(all('STALE_SOURCE' in r['not_scoreable']['detail'] for r in recs))


if __name__ == '__main__':
    unittest.main()
