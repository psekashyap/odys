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

    def fake_release(self, models=None, dataset=None, init=None):
        """A stand-in for release.Release that records where each asset would go."""
        calls = []
        test = self

        def report(dest):
            return {'copied': 1, 'files': 1, 'model_root': dest, 'already_installed': 0, 'ready': True}

        class Fake:
            def __init__(self, url=None, log=print, release_path=None):
                if init:
                    raise init

            def models(self, dest):
                calls.append(('models', dest))
                if models:
                    raise models
                return report(dest)

            def dataset(self, dest, model_root):
                calls.append(('dataset', dest, model_root))
                if dataset:
                    raise dataset
                return report(dest)
        del test
        return Fake, calls

    def test_the_release_installs_the_models_into_the_model_root_and_the_dataset_into_its_own_root(self):
        release = odys_setup._release()
        Fake, calls = self.fake_release()
        log = []
        with mock.patch.object(release, 'Release', Fake):
            self.assertTrue(odys_setup.download_release(log.append))
        self.assertEqual(calls, [('models', self.root), ('dataset', release.dataset_root(), self.root)])
        self.assertTrue(any('release assets from https://github.com/psekashyap/odys/releases/download/data-v1' in x for x in log), log)

    def test_an_unpublished_release_is_not_downloaded_and_is_not_a_failure(self):
        release = odys_setup._release()
        Fake, calls = self.fake_release(init=release.Unpublished('the release data-v1 is unpublished: nothing is downloaded'))
        log = []
        with mock.patch.object(release, 'Release', Fake):
            self.assertTrue(odys_setup.download_release(log.append))
        lines = [x for x in log if 'not downloaded' in x]
        self.assertEqual(len(lines), 2, log)                       # one line per asset
        self.assertTrue(any(x.strip().startswith('model bundle:') for x in lines) and any(x.strip().startswith('dataset:') for x in lines), lines)
        self.assertFalse([x for x in log if 'REFUSED' in x], log)
        self.assertEqual(calls, [])

    def test_setup_with_the_flag_alone_reports_its_steps_ok_while_the_release_is_unpublished(self):
        release = odys_setup._release()
        Fake, _ = self.fake_release(init=release.Unpublished('unpublished'))
        out = io.StringIO()
        with mock.patch.object(odys_setup, 'prepare_web', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_go', return_value=True), \
                mock.patch.object(odys_setup, 'prepare_models', return_value=True), \
                mock.patch.object(release, 'Release', Fake), \
                contextlib.redirect_stdout(out):
            rc = odys_setup.main(['--models', '--json'])
        self.assertTrue(json.loads(out.getvalue())['steps_ok'])
        self.assertNotEqual(rc, 1)

    def test_a_release_that_cannot_be_read_fails_both_steps(self):
        release = odys_setup._release()
        Fake, calls = self.fake_release(init=release.Refused('the release URL names a tag that starts with "-": refused'))
        log = []
        with mock.patch.object(release, 'Release', Fake):
            self.assertFalse(odys_setup.download_release(log.append))
        self.assertTrue(any(x.strip().startswith('model bundle: REFUSED') for x in log) and
                        any(x.strip().startswith('dataset: REFUSED') for x in log), log)

    def test_one_asset_failing_does_not_skip_the_other(self):
        release = odys_setup._release()
        Fake, calls = self.fake_release(models=release.Refused('odys-models-v1.tar.gz: sha256 differs from the committed value'))
        log = []
        with mock.patch.object(release, 'Release', Fake):
            self.assertFalse(odys_setup.download_release(log.append))
        self.assertEqual([c[0] for c in calls], ['models', 'dataset'])
        self.assertTrue(any(x.strip().startswith('model bundle: REFUSED') and 'sha256' in x for x in log), log)
        self.assertTrue(any(x.strip().startswith('dataset:') and 'installed into' in x for x in log), log)

    def test_a_model_root_that_is_this_checkout_is_not_downloaded_into(self):
        release = odys_setup._release()
        Fake, calls = self.fake_release()
        log = []
        with mock.patch.object(common, 'MODEL_ROOT', common.REPO), mock.patch.object(release, 'Release', Fake):
            self.assertTrue(odys_setup.download_release(log.append))
        self.assertEqual([c[0] for c in calls], ['dataset'])       # the dataset step still runs
        self.assertTrue(any(x.strip().startswith('model bundle: not downloaded') and 'checkout' in x for x in log), log)

    def test_an_os_error_while_installing_a_directory_is_reported_not_raised(self):
        log = []
        with mock.patch.object(install, 'install', side_effect=PermissionError(13, 'Permission denied')):
            self.assertFalse(odys_setup.install_model_artifacts(self.src, log.append))
        self.assertTrue(any('REFUSED' in x and 'PermissionError' in x for x in log), log)

    def test_a_directory_install_never_goes_around_the_dataset_root(self):
        release = odys_setup._release()
        log = []
        with mock.patch.dict(os.environ, {release.DATASET_ROOT_ENV: os.path.join(self.root, 'datasets', 'day9-v1')}):
            self.assertFalse(odys_setup.install_model_artifacts(self.src, log.append))
        self.assertTrue(any('REFUSED' in x and 'overlap' in x for x in log), log)
        self.assertFalse(os.path.exists(self.root))

    def test_a_local_file_that_is_not_the_release_asset_is_refused(self):
        archive = os.path.join(self.d, 'odys-models-v1.tar.gz')
        with open(archive, 'wb') as fh:
            fh.write(b'not the asset')
        log = []
        self.assertFalse(odys_setup.install_model_artifacts(archive, log.append))      # the committed release values
        self.assertTrue(any('REFUSED' in x and 'size' in x for x in log), log)
        self.assertTrue(os.path.isfile(archive))

    def test_a_local_copy_of_the_release_asset_is_verified_and_installed(self):
        import tarfile
        release = odys_setup._release()
        archive = os.path.join(self.d, 'odys-models-v1.tar.gz')
        with tarfile.open(archive, 'w:gz') as t:
            for rel in self.files:
                t.add(os.path.join(self.src, rel), arcname='odys-models-v1/' + rel)
        with open(archive, 'rb') as fh:
            b = fh.read()
        fx = os.path.join(self.d, 'fixtures')                      # test manifests over test files, never the committed ones
        os.makedirs(fx)
        shutil.copy(self.manifest, os.path.join(fx, 'model-artifacts.json'))
        with open(os.path.join(fx, 'dataset-artifacts.json'), 'w') as fh:
            json.dump({'schema': install.DATASET_SCHEMA, 'files': {}, 'release': {'asset': 'd.tar.gz', 'size': 1, 'sha256': 'a' * 64,
                                                                                 'top_dir': 'd'}}, fh)
        with open(os.path.join(fx, 'release-assets.json'), 'w') as fh:
            json.dump({'schema': release.SCHEMA, 'repository': 'psekashyap/odys', 'tag': 'data-v1', 'status': 'published-pending',
                       'assets': {'models': {'name': 'odys-models-v1.tar.gz', 'size': len(b), 'sha256': hashlib.sha256(b).hexdigest(),
                                             'top_dir': 'odys-models-v1', 'files': 'model-artifacts.json', 'extras': {}},
                                  'sums': {'name': 'SHA256SUMS', 'size': 1, 'sha256': 'b' * 64},
                                  'dataset': {'manifest': 'dataset-artifacts.json'}}}, fh)
        log = []
        with mock.patch.object(release, 'RELEASE_ASSETS', os.path.join(fx, 'release-assets.json')):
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
