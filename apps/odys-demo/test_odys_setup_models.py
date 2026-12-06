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

    def test_the_flag_alone_downloads_the_release_and_a_path_installs_a_local_copy(self):
        calls = []
        with mock.patch.object(odys_setup, 'prepare_web', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_go', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_models', side_effect=lambda log: calls.append('runtime') or True), \
                mock.patch.object(odys_setup, 'download_release', side_effect=lambda log: calls.append('release') or True), \
                mock.patch.object(odys_setup, 'install_model_artifacts', side_effect=lambda p, log: calls.append(p) or True), \
                contextlib.redirect_stdout(io.StringIO()):
            odys_setup.main(['--models', '--json'])
            self.assertEqual(calls, ['runtime', 'release'])
            odys_setup.main(['--models', self.src, '--json'])
            self.assertEqual(calls, ['runtime', 'release', 'runtime', self.src])
            odys_setup.main(['--json'])
            self.assertEqual(len(calls), 4)

    def test_an_unpublished_release_is_not_downloaded_and_is_not_a_failure(self):
        release = odys_setup._release()
        log = []
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')), \
                mock.patch.object(install, 'MANIFEST', os.path.join(common.APP_DIR, 'model-artifacts.json')):   # the committed ones
            self.assertTrue(odys_setup.download_release(log.append))
        lines = [x for x in log if 'not downloaded' in x]
        self.assertEqual(len(lines), 2, log)                       # one line per asset
        self.assertTrue(any(x.strip().startswith('model bundle:') for x in lines) and any(x.strip().startswith('dataset:') for x in lines), lines)
        self.assertTrue(all("release manifest unpublished; hashes come from the owner's packaging run" in x for x in lines), lines)
        self.assertFalse([x for x in log if 'REFUSED' in x], log)
        self.assertFalse(os.path.exists(self.root))

    def test_setup_with_the_flag_alone_reports_its_steps_ok_while_the_release_is_unpublished(self):
        release = odys_setup._release()
        out = io.StringIO()
        with mock.patch.object(odys_setup, 'prepare_web', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_go', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_models', return_value=True), \
                mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')), \
                mock.patch.object(install, 'MANIFEST', os.path.join(common.APP_DIR, 'model-artifacts.json')), \
                contextlib.redirect_stdout(out):
            rc = odys_setup.main(['--models', '--json'])
        self.assertTrue(json.loads(out.getvalue())['steps_ok'])
        self.assertNotEqual(rc, 1)

    def test_a_published_release_that_fails_its_check_is_a_failure(self):
        release = odys_setup._release()
        with open(self.manifest) as fh:
            doc = json.load(fh)
        doc['release'] = {'status': 'published', 'asset': 'odys-models-v1.0.0.tar.gz', 'sha256': 'a' * 64, 'size': 3}   # test fixture only

        def fake_fetch(base, asset, into, size, log):
            p = os.path.join(into, asset)
            with open(p, 'wb') as fh:
                fh.write(b'abc')                                   # the committed size, other bytes
            return p
        with open(self.manifest, 'w') as fh:
            json.dump(doc, fh)
        log = []
        with mock.patch.object(release, 'fetch', side_effect=fake_fetch), \
                mock.patch.object(release, 'DATASET_MANIFEST', self.manifest), \
                mock.patch.object(release, 'dataset_root', return_value=os.path.join(self.d, 'dataset')):
            self.assertFalse(odys_setup.download_release(log.append))
        self.assertTrue(any(x.strip().startswith('model bundle: REFUSED') and 'sha256' in x for x in log), log)

    def test_a_model_root_that_is_this_checkout_is_not_downloaded_into(self):
        release = odys_setup._release()
        calls, log = [], []
        with mock.patch.object(common, 'MODEL_ROOT', common.REPO), \
                mock.patch.object(release, 'download_and_install', side_effect=lambda m, d, log: calls.append(d) or
                                  {'copied': 0, 'files': 0, 'model_root': d, 'already_installed': 0, 'ready': True}):
            self.assertTrue(odys_setup.download_release(log.append))
        self.assertEqual(calls, [release.dataset_root()])          # the dataset step still runs
        self.assertTrue(any(x.strip().startswith('model bundle: not downloaded') and 'checkout' in x for x in log), log)

    def test_one_asset_failing_does_not_skip_the_other(self):
        release = odys_setup._release()
        calls, log = [], []

        def fake(m, d, log):
            calls.append(m)
            raise release.Refused('downloading x failed (PermissionError: denied): nothing was installed')
        with mock.patch.object(release, 'download_and_install', side_effect=fake):
            self.assertFalse(odys_setup.download_release(log.append))
        self.assertEqual(calls, [install.MANIFEST, release.DATASET_MANIFEST])
        self.assertTrue(any(x.strip().startswith('model bundle: REFUSED') for x in log) and
                        any(x.strip().startswith('dataset: REFUSED') for x in log), log)

    def test_an_os_error_while_installing_a_directory_is_reported_not_raised(self):
        log = []
        with mock.patch.object(install, 'install', side_effect=PermissionError(13, 'Permission denied')):
            self.assertFalse(odys_setup.install_model_artifacts(self.src, log.append))
        self.assertTrue(any('REFUSED' in x and 'PermissionError' in x for x in log), log)

    def test_a_local_archive_is_refused_while_the_release_is_unpublished(self):
        archive = os.path.join(self.d, 'odys-models-v1.0.0.tar.gz')
        with open(archive, 'wb') as fh:
            fh.write(b'not checked')
        log = []
        with mock.patch.object(install, 'MANIFEST', os.path.join(common.APP_DIR, 'model-artifacts.json')):
            self.assertFalse(odys_setup.install_model_artifacts(archive, log.append))
        self.assertTrue(any('REFUSED' in x and 'unpublished' in x for x in log), log)

    def test_a_local_copy_of_the_release_asset_is_verified_and_installed(self):
        import tarfile
        archive = os.path.join(self.d, 'odys-models-v1.0.0.tar.gz')
        with tarfile.open(archive, 'w:gz') as t:
            for rel in self.files:
                t.add(os.path.join(self.src, rel), arcname=rel)
        with open(archive, 'rb') as fh:
            b = fh.read()
        with open(self.manifest) as fh:
            doc = json.load(fh)
        doc['release'] = {'status': 'published', 'asset': os.path.basename(archive), 'sha256': hashlib.sha256(b).hexdigest(), 'size': len(b)}
        with open(self.manifest, 'w') as fh:
            json.dump(doc, fh)                                     # a test manifest over test files, never the committed one
        log = []
        self.assertTrue(odys_setup.install_model_artifacts(archive, log.append), log)
        self.assertTrue(self.shadow()['ready'])
        with open(archive, 'ab') as fh:
            fh.write(b'x')
        log = []
        self.assertFalse(odys_setup.install_model_artifacts(archive, log.append))
        self.assertTrue(any('REFUSED' in x and 'size' in x for x in log), log)

    def test_no_signature_tool_is_a_prerequisite(self):
        self.assertNotIn('ssh-keygen', [r['tool'] for r in odys_setup.prerequisites([])])


if __name__ == '__main__':
    unittest.main()
