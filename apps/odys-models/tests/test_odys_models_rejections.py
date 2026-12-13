"""Rejection proofs: each wrong input is refused with an exact reason code.

  python3 -I -B -m unittest discover -s apps/odys-models/tests -p 'test_odys_models_rejections.py'

  case                              refused by                               reason
  wrong view                        contracts.score_admission                VIEW_MISMATCH
  wrong episode                     contracts.score_admission                EPISODE_MISMATCH
  wrong service                     contracts.score_admission                SUBJECT_MISMATCH
  future observation                contracts.score_admission                FUTURE_DATA
  unbound score                     contracts.score_admission                UNBOUND
  bad seal                          contracts.score_admission                SEAL_INVALID
  synthetic-to-real substitution    contracts.score_admission                DATA_STATE_INCOMPATIBLE
  missing metric                    the stream (one VIEW record)             MISSING_FEATURES (feature NOT_IN_SOURCE)
  stale timestamp                   the row / the stream                     STALE_SOURCE
  view bytes not the indexed ones   score.py --sha256 / --index              exit != 0, no record written
  (the real-fixture cases on the Day 9 training-source fixtures are in test_training_source_fixtures.py)
"""
import copy
import json
import os
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, HERE)

from odys_models import brainview, common, runner, trust  # noqa: E402
import synthetic  # noqa: E402
from test_odys_models import fake_ctx  # noqa: E402
from test_odys_models_prefix import stub_rows  # noqa: E402
sys.path.append(os.path.join(common.REPO, 'tools', 'check'))
import model_release  # noqa: E402  (what reads the model release skips where it is not installed)

C = common.contracts()
APP = os.path.dirname(HERE)
try:
    import numpy  # noqa: F401
    # the pins are read from the model release (its pip-freeze): without the release they cannot match
    PINS_OK = model_release.installed() and trust.installed_versions() == trust.pinned_versions()
except ImportError:
    PINS_OK = False


def scored(ctx, doc, ref, state):
    orig = runner.score_rows
    runner.score_rows = stub_rows
    try:
        v = brainview.View(None, ref, doc=doc)
        obs = runner.run_view(ctx, None, None, ref, state, view=v, write=False)
    finally:
        runner.score_rows = orig
    return v, [rec for _, rec in obs['_records']]


@model_release.needs_model_release
class TestRejections(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ctx = fake_ctx()
        cls.v, cls.recs = scored(cls.ctx, synthetic.view(n_services=2), 'ep-a', 'REPLAY')
        cls.rec = [r for r in cls.recs if r['status'] == 'SCORED' and r['binding']['subject']['id'] == 'svc-000'][5]
        cls.to = cls.rec['binding']['window']['to']

    def adm(self, rec=None, sha=None, ep='ep-a', state='REPLAY', cutoff=None, subject=None):
        return C.score_admission(rec or self.rec, sha or self.v.sha256, ep, state, cutoff or self.to, subject=subject)[0]

    def test_accepted_baseline(self):
        self.assertIsNone(self.adm(subject={'kind': 'SERVICE', 'id': 'svc-000'}))

    def test_wrong_view(self):
        other, _ = scored(self.ctx, synthetic.view(n_services=2, seed=8), 'ep-a', 'REPLAY')
        self.assertEqual(self.adm(sha=other.sha256), 'VIEW_MISMATCH')

    def test_wrong_episode(self):
        self.assertEqual(self.adm(ep='ep-b'), 'EPISODE_MISMATCH')

    def test_wrong_service(self):
        self.assertEqual(self.adm(subject={'kind': 'SERVICE', 'id': 'svc-001'}), 'SUBJECT_MISMATCH')
        self.assertEqual(self.adm(subject={'kind': 'VIEW', 'id': 'ep-a'}), 'SUBJECT_MISMATCH')

    def test_future_observation(self):
        early = common.format_ts_ns(common.parse_ts_ns(self.to) - 1_000_000)
        self.assertEqual(self.adm(cutoff=early), 'FUTURE_DATA')
        r = copy.deepcopy(self.rec)        # a record claiming it observed data after its window: invalid by the rules
        r['binding']['observed_through'] = common.format_ts_ns(common.parse_ts_ns(self.to) + 1_000_000_000)
        self.assertEqual(self.adm(rec=C.seal(r)), 'SCHEMA_OR_RULES_INVALID')

    def test_unbound(self):
        r = copy.deepcopy(self.rec)
        del r['binding']
        self.assertEqual(self.adm(rec=C.seal(r)), 'UNBOUND')

    def test_bad_seal(self):
        r = copy.deepcopy(self.rec)
        r['score'] = r['score'] + 1.0
        self.assertEqual(self.adm(rec=r), 'SEAL_INVALID')

    def test_synthetic_to_real_substitution(self):
        sv, srecs = scored(self.ctx, synthetic.view(n_services=2), 'ep-a', 'SYNTHETIC')
        r = [x for x in srecs if x['status'] == 'SCORED'][0]
        self.assertEqual(C.score_admission(r, sv.sha256, 'ep-a', 'REPLAY', r['binding']['window']['to'])[0], 'DATA_STATE_INCOMPATIBLE')
        self.assertEqual(C.score_admission(self.rec, self.v.sha256, 'ep-a', 'LIVE', self.to)[0], 'DATA_STATE_INCOMPATIBLE')

    def test_missing_metric(self):
        _, recs = scored(self.ctx, synthetic.view(n_services=2, attempts=False), 'ep-m', 'REPLAY')
        m1 = [r for r in recs if r['stream']['stream_id'] == 'M1']
        self.assertEqual([(r['binding']['subject']['kind'], r['not_scoreable']['reason']) for r in m1], [('VIEW', 'MISSING_FEATURES')])

    def test_stale_timestamp(self):
        _, recs = scored(self.ctx, synthetic.view(n_services=2, stale_run=('svc-000', 200.0, 215.0)), 'ep-s', 'REPLAY')
        st = {r['not_scoreable']['reason'] for r in recs if r['status'] != 'SCORED' and r['binding']['subject']['id'] == 'svc-000'
              and r['stream']['stream_id'] == 'M4'}
        self.assertIn('STALE_SOURCE', st)
        _, recs = scored(self.ctx, synthetic.view(n_services=2, scrape_ts=False), 'ep-n', 'REPLAY')
        self.assertEqual({r['not_scoreable']['reason'] for r in recs if r['stream']['stream_id'] == 'M2'}, {'STALE_SOURCE'})

    def test_view_bytes_not_indexed(self):
        with tempfile.TemporaryDirectory() as d:
            p = synthetic.write(os.path.join(d, 'v.json'), n_services=1)
            res = subprocess.run([sys.executable, '-I', '-B', os.path.join(APP, 'score.py'), '--brainview', p, '--episode-ref', 'x',
                                  '--sha256', '0' * 64, '--out', os.path.join(d, 'o'), '--no-venv'], capture_output=True, text=True)
            self.assertNotEqual(res.returncode, 0)
            self.assertIn('sha256', res.stderr)
            self.assertFalse(os.path.isdir(os.path.join(d, 'o', 'scores')))
            idx = {'data_state': 'REPLAY', 'episodes': [{'episode_id': 'x', 'file': 'v.json', 'brainview_sha256': '1' * 64, 'leakage_precheck': 'PASS'}]}
            with open(os.path.join(d, 'I.json'), 'w') as fh:
                json.dump(idx, fh)
            res = subprocess.run([sys.executable, '-I', '-B', os.path.join(APP, 'score.py'), '--brainview', p, '--episode-ref', 'x',
                                  '--index', os.path.join(d, 'I.json'), '--out', os.path.join(d, 'o'), '--no-venv'], capture_output=True, text=True)
            self.assertNotEqual(res.returncode, 0)
            self.assertFalse(os.path.isdir(os.path.join(d, 'o', 'scores')))

    def test_missing_research_custody_is_refused_without_records(self):
        import contextlib
        import io
        import score
        from odys_models import common
        with tempfile.TemporaryDirectory() as d:
            p = synthetic.write(os.path.join(d, 'v.json'), n_services=1)
            saved, common.INVENTORY = common.INVENTORY, os.path.join(d, 'absent', 'SIX-STREAM-INVENTORY.json')
            err = io.StringIO()
            try:
                with contextlib.redirect_stderr(err):
                    rc = score.main(['--brainview', p, '--episode-ref', 'x', '--out', os.path.join(d, 'o'), '--no-venv'])
            finally:
                common.INVENTORY = saved
            self.assertEqual(rc, 3)
            self.assertIn('UNAVAILABLE', err.getvalue())
            self.assertFalse(os.path.exists(os.path.join(d, 'o')), 'no record or directory is written')


if __name__ == '__main__':
    unittest.main()
