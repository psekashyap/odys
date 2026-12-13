"""Model-runtime tests (skip without the pinned venv).

  ~/odys-venvs/models/bin/python -I -B -m unittest discover -s apps/odys-models/tests -p 'test_*.py'
"""
import json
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

from odys_models import brainview, common, features, inventory, parity, runner, trust  # noqa: E402
import synthetic  # noqa: E402
sys.path.append(os.path.join(common.REPO, 'tools', 'check'))
import model_release  # noqa: E402
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

try:
    import numpy as np
    # the pins are read from the model release (its pip-freeze): without the release they cannot match
    PINS_OK = model_release.installed() and trust.installed_versions() == trust.pinned_versions()
except ImportError:
    np, PINS_OK = None, False
SKIP = 'needs the pinned model venv (~/odys-venvs/models): numpy/scikit-learn/xgboost at the ML2B pins'

# the M5 shadow evidence is recorded under the model root but is not part of the published model release
HAVE_M5_EVIDENCE = os.path.isfile(os.path.join(parity.M5_SC_DIR, 'm5-computational-ubuntu.json'))


def m5_on_evidence_runtime():
    """True where the M5 shadow evidence binds this runtime (the development VM); elsewhere (CI) M5 abstains by design."""
    import json as _json
    with open(os.path.join(parity.M5_SC_DIR, 'm5-computational-ubuntu.json')) as fh:
        return parity.m5_sc_runtime() == _json.load(fh)['runtime']



@unittest.skipUnless(PINS_OK, SKIP)
class TestModelRuntime(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ctx = runner.Context()
        cls.tmp = tempfile.TemporaryDirectory()
        cls.p5 = synthetic.write(os.path.join(cls.tmp.name, 'v5.json'), interval_s=5.0, n_services=3)

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    # the two tests that need golden-vector parity honoured on this runtime (the golden parity record) and the M5 shadow
    # evidence: neither is published
    @lab(HAVE_M5_EVIDENCE)
    @model_release.needs_golden_parity
    def test_bundles_and_parity_honoured_here(self):
        for sid in ('M1', 'M2', 'M3', 'M4'):
            self.assertTrue(self.ctx.bundles[sid].ok, self.ctx.bundles[sid].detail)
            self.assertTrue(self.ctx.parity[sid][0], self.ctx.parity[sid])
        for sid in ('M5-D01', 'M5-D02'):      # SHADOW_ONLY computational evidence: this class only, golden stays unverified
            ok, reason, detail = self.ctx.parity[sid]
            if m5_on_evidence_runtime():
                self.assertEqual((ok, reason), (True, None), detail)
                self.assertTrue(detail.startswith(parity.M5_SC_PASS_PREFIX), detail)
            else:                              # another interpreter build: the runtime binding refuses, fail closed
                self.assertEqual((ok, reason), (False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED'), detail)
                self.assertIn('runtime', detail)
            self.assertEqual(parity.golden_honoured(parity.load_record().get(sid), self.ctx.bundles[sid])[1], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')

    def test_block_carries_no_truth(self):
        from odys_models import models
        b = models.block(np.zeros((2, 3)), ('a', 'b', 'c'), ['e', 'e'], [0, 1], ['s', 's'], np.zeros((2, 3)))
        self.assertEqual(set(b.index), {'episode', 'window_index', 'service'})

    @lab(HAVE_M5_EVIDENCE)
    @model_release.needs_golden_parity
    def test_scored_path_on_synthetic_5s_view(self):
        out = tempfile.mkdtemp(dir=self.tmp.name)
        obs = runner.run_view(self.ctx, self.p5, out, 'synthetic-5s', 'SYNTHETIC')
        self.assertEqual(obs['records']['scores_invalid'], 0)
        recs = []
        for f in sorted(os.listdir(os.path.join(out, 'scores'))):
            with open(os.path.join(out, 'scores', f)) as fh:
                recs.append(json.load(fh))
        by = {}
        for r in recs:
            self.assertEqual(common.check(r), [])
            self.assertEqual(r['data_state'], 'SYNTHETIC')
            by.setdefault(r['stream']['stream_id'], []).append(r)
        for sid, method in (('M1', 'RULE_TERMS'), ('M2', None), ('M3', 'RECONSTRUCTION_ERROR'), ('M4', 'TREE_SHAP')):
            scored = [r for r in by[sid] if r['status'] == 'SCORED']
            self.assertTrue(scored, '%s produced no SCORED record: %s' % (sid, obs['streams'][sid]['reasons']))
            for r in scored:
                self.assertTrue(math.isfinite(r['score']))
                self.assertIn(r['verdict'], ('ANOMALOUS', 'NOT_ANOMALOUS'))
                self.assertEqual(r['contributions']['method'], method)
                self.assertEqual(r['artifact']['hash_verified'], True)
            if sid == 'M3':   # exact decomposition: per-feature terms sum to the score
                for r in scored[:20]:
                    self.assertAlmostEqual(sum(v['contribution'] for v in r['contributions']['values']), r['score'], places=9)
            self.assertEqual(obs['streams'][sid]['score_distribution']['n'], len(scored))
        for sid in ('M5-D01', 'M5-D02'):      # SHADOW scores under M5_SHADOW_COMPUTATIONAL_PARITY, never a verdict
            scored = [r for r in by[sid] if r['status'] == 'SCORED']
            if m5_on_evidence_runtime():
                self.assertTrue(scored, '%s produced no SCORED record: %s' % (sid, obs['streams'][sid]['reasons']))
            else:
                self.assertEqual(scored, [], 'another interpreter build: M5 abstains')
            for r in by[sid]:
                self.assertEqual(r['mode'], 'SHADOW')
                self.assertFalse(r['threshold']['defined'])
                if r['status'] == 'SCORED':
                    self.assertEqual((r['verdict'], r['parity_evidence']['class']), ('NO_THRESHOLD', parity.M5_SC_CLASS))
                else:
                    self.assertNotIn('parity_evidence', r)
        self.assertGreater(obs['disagreement']['n_comparisons'], 0)

    def test_native_m3_m4_equal_pickled_detectors(self):
        """The no-pickle M3/M4 paths reproduce the hash-verified pickled detectors on the same block."""
        import joblib
        from odys_models import models
        view = brainview.View(self.p5)
        ft = features.FeatureTable(view, self.ctx.names)
        for sid in ('M3', 'M4'):
            spec = self.ctx.specs[sid]
            keys = [(s, w) for s in view.services for w in ft.windows]
            X = np.array([[c.value if c.value is not None else np.nan for c in ft.row(s, spec.features, w)] for s, w in keys])
            R = np.array([[c.value if c.value is not None else np.nan for c in ft.row(s, features.ROUTING, w)] for s, w in keys])
            blk = models.block(X, spec.features, ['e'] * len(keys), [w for _, w in keys], [s for s, _ in keys], R)
            s_native, st_native, _ = self.ctx.bundles[sid].scorer.score(blk)
            trust.verify_files(spec)
            path = spec.file_path('detector.joblib')
            self.assertEqual(common.sha256_file(path), spec.file_entry('detector.joblib')['sha256'])
            det = joblib.load(path)
            s_pkl, st_pkl = det.score(blk)
            self.assertTrue(np.array_equal(st_native, st_pkl))
            ok = st_native == 0
            self.assertLess(float(np.max(np.abs(s_native[ok] - s_pkl[ok]))), 1e-9 if sid == 'M3' else 1e-6)


if __name__ == '__main__':
    unittest.main()
