"""Evaluator truth stays away from the Brain and the scorers (stdlib).

The Day 9 dataset archive carries labels and splits (its labels file, its grouped splits file and its episode index;
docs/DATASET.md). It is installed under its own root (~/.odys/datasets/day9-v1), never in the model root.
  (a) no module on the Brain path or the scoring path names the dataset root, its manifest or the release module;
  (b) the Brain's input guard refuses any path under the dataset root;
  (c) the scorers' input scan (brainview.View / brainview.scan) refuses an input that carries labels or splits;
  (d) parity reads its inputs from the model root, at the unchanged keys.

  python3 -I -B apps/odys-models/tests/test_truth_isolation.py
"""
import ast
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(HERE)
REPO = os.path.dirname(os.path.dirname(APP))
sys.path.insert(0, APP)
from odys_models import brainview, common, parity, release  # noqa: E402

FORBIDDEN = ('dataset_root', 'DATASET_ROOT', 'odys/datasets', '.odys/datasets', 'dataset-artifacts', 'DATASET_MANIFEST',
             'release-assets', 'RELEASE_ASSETS')


def py_files(d):
    for root, _, files in os.walk(d):
        if '/tests' in root or root.endswith('tests'):
            continue
        for f in files:
            if f.endswith('.py'):
                yield os.path.join(root, f)


def odys_models_imports(path):
    """The odys_models modules `path` imports (from odys_models import x / from . import x / import odys_models.x)."""
    tree = ast.parse(open(path).read())
    out = set()
    for n in ast.walk(tree):
        if isinstance(n, ast.ImportFrom):
            if n.module in ('odys_models', None) or (n.level and n.module is None):
                out |= {a.name for a in n.names}
            elif n.module and n.module.startswith('odys_models.'):
                out.add(n.module.split('.', 1)[1])
            elif n.level and n.module:
                out.add(n.module.split('.')[0])
        elif isinstance(n, ast.Import):
            out |= {a.name.split('.', 1)[1] for a in n.names if a.name.startswith('odys_models.')}
    return out


def scoring_closure():
    """score.py, runner.py and projector.py and every odys_models module they import, transitively."""
    pkg = os.path.join(APP, 'odys_models')
    todo = [os.path.join(APP, 'score.py'), os.path.join(pkg, 'runner.py'), os.path.join(pkg, 'projector.py')]
    seen = set()
    while todo:
        p = todo.pop()
        if p in seen:
            continue
        seen.add(p)
        for m in odys_models_imports(p):
            q = os.path.join(pkg, m + '.py')
            if os.path.isfile(q):
                todo.append(q)
    return seen


class Static(unittest.TestCase):
    def test_the_scoring_path_never_imports_the_release_module_or_names_the_dataset(self):
        mods = scoring_closure()
        self.assertIn(os.path.join(APP, 'odys_models', 'runner.py'), mods)
        self.assertIn(os.path.join(APP, 'odys_models', 'parity.py'), mods)
        for p in sorted(mods):
            self.assertNotEqual(os.path.basename(p), 'release.py', 'the scoring path imports the release module')
            self.assertNotIn('install', odys_models_imports(p), '%s imports the installer' % p)
            text = open(p).read()
            for tok in FORBIDDEN:
                self.assertNotIn(tok, text, '%s names %s' % (os.path.relpath(p, REPO), tok))

    def test_the_brain_path_never_names_the_dataset_or_the_model_release(self):
        files = list(py_files(os.path.join(REPO, 'apps', 'odys-brain')))
        self.assertTrue(files)
        for p in files:
            text = open(p).read()
            self.assertNotIn('odys_models', text, '%s imports the model package' % p)
            for tok in FORBIDDEN:
                self.assertNotIn(tok, text, '%s names %s' % (os.path.relpath(p, REPO), tok))


class BrainGuard(unittest.TestCase):
    """The guard never names the dataset root (Static); it refuses every 'datasets' path component, and release refuses a
    dataset root without one. These tests resolve the actual root, so they fail if the root moves out from under it."""

    def guard(self):
        sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-brain'))
        try:
            from odys_brain import common as bcommon, guard
        finally:
            sys.path.pop(0)
        return bcommon, guard

    def assert_refused_inside(self, root):
        bcommon, guard = self.guard()
        for rel, kind in (('brainview.json', 'brainview'), ('BRAIN-INDEX.json', 'index'), ('x.json', 'score'),
                          ('original/EPISODES.json', 'score'), ('reports/VALIDATION.json', 'score'),
                          ('w/ep-1.brainview.json', 'brainview')):
            with self.assertRaises(bcommon.Refused, msg=(root, rel)):
                guard.check(os.path.join(root, rel), kind)

    def test_the_brain_refuses_every_input_inside_the_default_dataset_root(self):
        from unittest import mock
        with mock.patch.dict(os.environ):
            os.environ.pop(release.DATASET_ROOT_ENV, None)
            self.assert_refused_inside(release.dataset_root())

    def test_the_brain_refuses_every_input_inside_an_overridden_dataset_root(self):
        from unittest import mock
        d = tempfile.mkdtemp(prefix='odys-truth-root-')
        try:
            for root in (os.path.join(d, 'datasets', 'day9-v1'), os.path.join(d, 'srv', 'datasets')):
                with mock.patch.dict(os.environ, {release.DATASET_ROOT_ENV: root}):
                    self.assert_refused_inside(release.dataset_root())
        finally:
            os.rmdir(d)

    def test_a_dataset_root_the_guard_would_not_cover_is_never_used(self):
        from unittest import mock
        bcommon, guard = self.guard()
        d = tempfile.mkdtemp(prefix='odys-truth-root-')
        try:
            root = os.path.join(d, 'odys-truth-v1')
            self.assertEqual(guard.check(os.path.join(root, 'x.json'), 'score'), os.path.realpath(os.path.join(root, 'x.json')))
            with mock.patch.dict(os.environ, {release.DATASET_ROOT_ENV: root}):
                with self.assertRaises(release.Refused):
                    release.dataset_root()
        finally:
            os.rmdir(d)


class ScorerInputScan(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-truth-')

    def tearDown(self):
        for f in os.listdir(self.d):
            os.remove(os.path.join(self.d, f))
        os.rmdir(self.d)

    def write(self, name, text):
        p = os.path.join(self.d, name)
        with open(p, 'w') as fh:
            fh.write(text)
        return p

    def refused(self, path):
        with self.assertRaises(common.TrustError) as cm:
            brainview.View(path)
        self.assertEqual(cm.exception.reason, 'LEAKAGE_CHECK_FAILED')
        return cm.exception.detail

    def test_a_labels_file_is_refused(self):     # the header of the dataset's labels file, with a fake row
        why = self.refused(self.write('labels.csv', 'episode_key,window_index,service,arm,phase,anomaly_label,target_service_flag\n'
                                                     'e,0,a,fault,FAULT,1,1\n'))
        self.assertIn('anomaly_label', why)

    def test_an_episode_index_with_split_arm_and_family_is_refused(self):
        why = self.refused(self.write('index.csv', 'episode_key,group_key,split,arm,family,load_profile\ne,g,test,fault,F1,low\n'))
        self.assertIn('split', why)

    def test_a_splits_file_is_refused(self):
        why = self.refused(self.write('splits.json', json.dumps(
            {'schema': 'arena.d9.local-research-dataset.v1/splits', 'partitions': {'train': [], 'validation': [], 'test': []},
             'episodes': {}, 'rule': 'group split'})))
        self.assertIn('partitions', why)

    def test_a_split_key_inside_a_metric_is_a_scan_problem(self):
        doc = {'schema_version': brainview.SCHEMA, 'window': {'start': '2026-01-01T00:00:00Z', 'end': '2026-01-01T00:01:00Z'},
               'metrics': [{'name': 'http_requests_total', 'service': 'a', 'split': 'test', 'samples': []}]}
        self.assertTrue([p for p in brainview.scan(doc) if 'split' in p], brainview.scan(doc))

    def view(self, **sections):
        doc = {'schema_version': brainview.SCHEMA, 'window': {'start': '2026-01-01T00:00:00Z', 'end': '2026-01-01T00:01:00Z'},
               'metrics': []}
        doc.update(sections)
        return doc

    def test_truth_keys_nested_under_the_other_planes_are_scan_problems(self):
        for section, value, key in (
                ('kubernetes', {'split': 'test'}, 'split'),
                ('kubernetes', {'pods': [{'labels': {'fault_family': 'F01'}}]}, 'fault_family'),
                ('completeness', {'metrics': {'status': 'COMPLETE'}, 'partitions': {'train': []}}, 'partitions'),
                ('logs', [{'event': 'x', 'arm': 'fault', 'anomaly_label': 1}], 'anomaly_label'),
                ('traces', [{'name': 'GET', 'attributes': {'target_service': 'a'}}], 'target_service')):
            problems = brainview.scan(self.view(**{section: value}))
            self.assertTrue([p for p in problems if key in p and p.startswith('/' + section)], (section, problems))

    def test_the_pod_phase_of_the_kubernetes_plane_is_not_a_truth_key(self):
        doc = self.view(kubernetes={'pods': [{'observed_at': '2026-01-01T00:00:30Z', 'workload': 'a', 'pod': 'a-1',
                                              'phase': 'Running', 'containers': []}], 'deployments': [], 'events': []},
                        completeness={p: {'status': 'COMPLETE'} for p in ('logs', 'metrics', 'traces', 'kubernetes')},
                        logs=[{'at': '2026-01-01T00:00:10Z', 'event': 'request', 'service': 'a'}], traces=[])
        self.assertEqual(brainview.scan(doc), [])
        bad = self.view(kubernetes={'deployments': [{'phase': 'FAULT'}]})       # phase anywhere else is still truth-like
        self.assertTrue([p for p in brainview.scan(bad) if 'phase' in p], brainview.scan(bad))

    def test_a_feature_table_without_truth_columns_is_still_not_a_view(self):
        self.refused(self.write('features.csv', 'episode_key,window_index,service,http_rps\ne,0,a,1\n'))


class ParityInputs(unittest.TestCase):
    def test_parity_reads_the_features_csv_and_the_m5_export_from_the_model_root(self):
        self.assertEqual(parity.DEFAULT_CSV, os.path.join(common.MODEL_ROOT, 'apps', 'odys-models', 'parity', 'inputs',
                                                          'DAY9-ML-RICH-FEATURES.csv'))
        self.assertEqual(parity.M5_REFERENCE_EXPORT, os.path.join(common.MODEL_ROOT, 'docs', 'odys-integration', 'm5-export',
                                                                  'M5-REFERENCE-EXPORT'))

    def test_formula_parity_reference_defaults_to_the_installed_export(self):
        import contextlib
        import io
        from unittest import mock
        import formula_parity
        seen = []
        with mock.patch.object(parity, 'run_m5', side_effect=lambda export, *a, **k: seen.append(export) or (_ for _ in ()).throw(
                parity.M5Refused('stop'))), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(formula_parity.main(['reference']), 2)
        self.assertEqual(seen, [parity.M5_REFERENCE_EXPORT])


if __name__ == '__main__':
    unittest.main()
