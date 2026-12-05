"""`odys setup --models [PATH]`: the model runtime, the hash-verified artifact install and the SHADOW readiness (stdlib).

  python3 -I -B apps/odys-demo/test_odys_setup_models.py
"""
import contextlib
import hashlib
import io
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import odys_setup  # noqa: E402

install, common = odys_setup._models()


class Models(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-setup-models-')
        self.src = os.path.join(self.d, 'export')
        self.root = os.path.join(self.d, 'models')
        self.files = {'research/manifests/SIX-STREAM-INVENTORY.json': b'{"streams": []}',
                      'research/manifests/CUSTODY-MANIFEST.tsv': b'repo_path\tsha256\n'}
        for rel, b in self.files.items():
            os.makedirs(os.path.dirname(os.path.join(self.src, rel)), exist_ok=True)
            with open(os.path.join(self.src, rel), 'wb') as fh:
                fh.write(b)
        self.manifest = os.path.join(self.d, 'model-artifacts.json')
        with open(self.manifest, 'w') as fh:
            json.dump({'schema': install.SCHEMA, 'files': {r: hashlib.sha256(b).hexdigest() for r, b in self.files.items()}}, fh)
        self.patches = [mock.patch.object(install, 'MANIFEST', self.manifest),
                        mock.patch.object(common, 'MODEL_ROOT', self.root),
                        mock.patch.object(common, 'INVENTORY', os.path.join(self.root, 'research/manifests/SIX-STREAM-INVENTORY.json')),
                        mock.patch.object(common, 'CUSTODY_MANIFEST', os.path.join(self.root, 'research/manifests/CUSTODY-MANIFEST.tsv')),
                        mock.patch.object(common, 'PARITY_FILE', os.path.join(self.root, 'apps/odys-models/parity/GOLDEN-PARITY.json'))]
        for p in self.patches:
            p.start()

    def tearDown(self):
        for p in self.patches:
            p.stop()
        for root, dirs, files in os.walk(self.d):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.d)

    def shadow(self, runtime=True):
        tools = [{'tool': 'model runtime', 'found': '/x/python' if runtime else None}]
        return {r['mode']: r for r in odys_setup.readiness(tools)}['SHADOW']

    def test_shadow_needs_the_installed_artifacts_and_says_how(self):
        row = self.shadow()
        self.assertFalse(row['ready'])
        self.assertIn('odys setup --models <path>', row['detail'])
        self.assertIn('NOT_SCOREABLE', row['detail'])

    def test_install_from_a_path_then_shadow_is_ready_and_names_missing_parity(self):
        log = []
        self.assertTrue(odys_setup.install_model_artifacts(self.src, log.append))
        self.assertTrue(any('2 of 2 files installed' in x for x in log), log)
        self.assertTrue(any('GOLDEN_VECTOR_PARITY_UNVERIFIED' in x for x in log), log)
        row = self.shadow()
        self.assertTrue(row['ready'])
        self.assertIn('never acting', row['detail'])
        self.assertIn('golden parity is not recorded', row['detail'])
        self.assertFalse(self.shadow(runtime=False)['ready'])

    def test_files_that_merely_exist_are_installed_not_verified_and_not_ready(self):
        self.assertTrue(odys_setup.install_model_artifacts(self.src, lambda *_: None))
        p = os.path.join(self.root, 'research/manifests/CUSTODY-MANIFEST.tsv')
        os.chmod(p, 0o600)
        with open(p, 'ab') as fh:                       # present, but no longer the committed bytes
            fh.write(b'x\ty\n')
        row = self.shadow()
        self.assertFalse(row['ready'])
        self.assertIn('installed, not verified', row['detail'])
        self.assertIn('CUSTODY-MANIFEST.tsv', row['detail'])

    def test_a_mismatch_is_refused_and_reported(self):
        with open(os.path.join(self.src, 'research/manifests/CUSTODY-MANIFEST.tsv'), 'ab') as fh:
            fh.write(b'x\ty\n')
        log = []
        self.assertFalse(odys_setup.install_model_artifacts(self.src, log.append))
        self.assertTrue(any('REFUSED' in x and 'nothing was installed' in x for x in log), log)
        self.assertFalse(os.path.exists(self.root))
        self.assertFalse(self.shadow()['ready'])

    def test_the_flag_alone_prepares_the_runtime_and_a_path_also_installs(self):
        calls = []
        with mock.patch.object(odys_setup, 'prepare_web', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_go', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_models', side_effect=lambda log: calls.append('runtime') or True), \
                mock.patch.object(odys_setup, 'install_model_artifacts', side_effect=lambda p, log: calls.append(p) or True), \
                contextlib.redirect_stdout(io.StringIO()):
            odys_setup.main(['--models', '--json'])
            self.assertEqual(calls, ['runtime'])
            odys_setup.main(['--models', self.src, '--json'])
            self.assertEqual(calls, ['runtime', 'runtime', self.src])
            odys_setup.main(['--json'])
            self.assertEqual(len(calls), 3)

    def test_no_signature_tool_is_a_prerequisite(self):
        self.assertNotIn('ssh-keygen', [r['tool'] for r in odys_setup.prerequisites([])])


if __name__ == '__main__':
    unittest.main()
